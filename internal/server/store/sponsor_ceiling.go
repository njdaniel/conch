package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The agent grant ceiling (Permissions V2 B5f, issue #3150; ADR-010
// amendment of 2026-12-19, items 2 and 3; docs/design/permissions-v2/
// 03-design.md §5.0 and §5.3 items 2 and 5; 04-multi-community.md §5.3). An
// agent's grants never exceed what its sponsor (sponsors.go) could do now.
// For an agent whose sponsor is an owner, eligible now, the ceiling is
// everything grantable. For any other sponsor each element of the manifest is
// within the ceiling when the sponsor, now:
//
//   - a channel grant (channel C, one ChannelPermission): is a member of C by
//     an ordinary path (schema.ChannelMembershipVia.Ordinary), unbanned, and,
//     for any permission but read, could make the same write in C as a person
//     (C's posting rule, checkPostingStanding). channelGrantWithinCeilingTx;
//   - a voice grant (voice_listen or voice_talk in C, issue #3247): is in C as
//     above and holds use_voice (voiceGrantWithinCeilingTx). The posting rule
//     is not asked: voice is no post, for a person either. The camera and the
//     screen share of a voice_talk have rows of their own: the sponsor holds
//     use_camera, or share_screen (mediaWithinCeilingTx). Without it that use
//     alone is suspended and the microphone keeps working;
//   - a catalog permission (the manifest's Permissions): holds it now, by
//     permittedTx, so a turned-off cell counts. permissionWithinCeilingTx;
//   - a capability: holds a channel grant it applies to within the ceiling.
//     A capability with no in-ceiling channel grant does nothing, so it is
//     never suspended on its own, and nor are admin.act and the Admin block:
//     an AI administrator's door does only what its in-ceiling Permissions
//     let it. At write, a sponsor who is not an owner delegates only the
//     channel-scoped capabilities, the member-like ones and voice.join
//     (capabilityDelegable).
//   - voice.join (issue #3247): holds use_voice. Like a channel-scoped
//     capability it does nothing without a channel's voice grant, and it is
//     added only beside one within the ceiling (checkManifestCeilingTx).
//   - a member-like capability (issue #3152, agent_member_grants.go): it
//     acts without a channel grant, so it has a row of its own and is
//     suspended on its own (capabilityWithinCeilingTx):
//     channels.create_owned while the sponsor holds create_public_channels
//     or create_private_channels, channels.join_public while the sponsor is
//     eligible (a non-guest human who could self-join), directory.read
//     while the sponsor holds see_member_directory. Each act asks again of
//     the channel it names (ownedChannelWithinCeilingTx, agentJoinCeilingTx).
//
// Each kind has one function, so the multi-community mode extends them
// rather than adding a second implementation (04 §6 rule 3).
//
// The ceiling is held at three moments:
//
//   - At write (checkManifestCeilingTx, from PutAgentManifestRevoking):
//     only an owner, the agent's sponsor or the host widens a manifest
//     (ErrManifestWidenNotPermitted for anyone else, before the ceiling is
//     read), and an element a write adds above the ceiling is refused
//     (*DelegationExceedsSponsorError), whoever writes.
//   - At use: the server's gate reads the manifest with its suspended
//     elements removed, in one snapshot with the sponsor
//     (AgentManifestForActCeiling); permittedTx's agent branch drops a
//     suspended permission (withAgentGrantTx); and a channel write
//     re-reads the channel's ceiling inside its own transaction
//     (agentMayActInChannelTx), so a sponsor removed between the gate and
//     the write is seen.
//   - On change (reconcileAgentCeilingTx and its callers): a change to a
//     sponsor's role, channel memberships, voice switch or the permission
//     cells records
//     the agent's newly suspended and restored grants in
//     agent_grant_suspensions, audited agent_grant_suspended and
//     agent_grant_restored, and tells every enabled owner and the sponsor
//     by an agent_grants_over_ceiling notice, all in the change's
//     transaction. The table is the record the notices are diffed against,
//     never what the at-use check reads: the ceiling is always worked out
//     from the live rows.

var (
	// ErrManifestWidenNotPermitted: a manifest write that widens the agent's
	// manifest by someone who is neither an owner, the agent's sponsor nor
	// the host (ADR-010 amendment item 3, "who writes"). Anyone else who
	// holds manage_members may narrow a manifest and nothing more. HTTP 403
	// forbidden, answered before the ceiling is read, so the refusal says
	// nothing of what the sponsor holds. Nothing was written.
	ErrManifestWidenNotPermitted = errors.New("store: only an owner or the agent's sponsor widens its manifest")
	// ErrAgentOverCeiling: an agent's channel write refused inside its own
	// transaction (agentMayActInChannelTx) because its grant in that channel
	// is above its sponsor's ceiling now. It matches ErrAgentMayNotAct, so
	// the server audits it access_denied reason=sponsor_ceiling as it does
	// ErrAgentSponsorIneligible. Nothing was written.
	ErrAgentOverCeiling = fmt.Errorf("%w: the grant is above its sponsor's ceiling", ErrAgentMayNotAct)
)

// DelegationExceedsSponsorError is a manifest write that adds an element
// above the agent's sponsor's ceiling, or a capability a sponsor who is not
// an owner may not delegate (schema.ErrorCodeDelegationExceedsSponsor, HTTP
// 409). Grant names the element as the writer gave it; its Reason is always
// empty, so the answer never says why (the schema's rule: not whether the
// sponsor is outside the channel, in it on standing, or lacks a permission).
type DelegationExceedsSponsorError struct {
	Grant schema.SuspendedGrantV1
}

func (e *DelegationExceedsSponsorError) Error() string {
	return "store: the agent's sponsor may not delegate " + e.Element()
}

// Element names the refused element for the error's message: a capability,
// "channel <id> <permission>", or a permission.
func (e *DelegationExceedsSponsorError) Element() string {
	g := e.Grant
	switch {
	case g.Capability != "":
		return "capability " + string(g.Capability)
	case g.ChannelID != 0:
		return fmt.Sprintf("channel %d permission %s", g.ChannelID, g.ChannelPermission)
	default:
		return "permission " + string(g.Permission)
	}
}

// sponsorDelegableCapabilities is what a sponsor who is not an owner may
// delegate (ADR-010 amendment item 3): the channel-scoped capabilities, the
// three member-like capabilities of item 7 (issue #3152) and voice.join (issue
// #3247), each of which but the first kind is also held to its own ceiling row
// (capabilityWithinCeilingTx). A
// capability added later is not delegable until this list names it, and
// admin.act never is.
var sponsorDelegableCapabilities = []schema.Capability{
	schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
	schema.CapabilityApprovalsRequest, schema.CapabilityApprovalsAwait, schema.CapabilityApprovalsCheck,
	schema.CapabilitySessionsManage, schema.CapabilityRunsManage, schema.CapabilityFilesUpload,
	schema.CapabilityChannelsCreateOwned, schema.CapabilityChannelsJoinPublic, schema.CapabilityDirectoryRead,
	schema.CapabilityVoiceJoin,
}

// ceilingSponsor is the sponsor an agent's grants are held to, read inside
// a transaction.
type ceilingSponsor struct {
	id int64
	// found: the agent has a sponsor row.
	found bool
	// eligible: the sponsor may sponsor now (sponsorEligibleSQL).
	eligible bool
	// owner: eligible and an owner now, so the ceiling is everything.
	owner bool
}

// unbounded reports whether the ceiling holds everything: the sponsor is an
// eligible owner.
func (c ceilingSponsor) unbounded() bool { return c.found && c.eligible && c.owner }

// agentCeilingSponsorTx reads agentID's sponsor for the ceiling. An agent
// with no sponsor row answers found false; such an agent is refused at use
// whatever its grants (agentSponsorEligibleTx).
func agentCeilingSponsorTx(ctx context.Context, tx execer, agentID int64) (ceilingSponsor, error) {
	var c ceilingSponsor
	err := tx.QueryRowContext(ctx,
		`SELECT s.sponsor_id,
		        EXISTS (SELECT 1 FROM principals p WHERE p.id = s.sponsor_id AND `+sponsorEligibleSQL+`),
		        COALESCE((SELECT p.owner FROM principals p WHERE p.id = s.sponsor_id), 0)
		 FROM agent_sponsors s WHERE s.agent_id = ?`, agentID).Scan(&c.id, &c.eligible, &c.owner)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ceilingSponsor{}, nil
	case err != nil:
		return ceilingSponsor{}, fmt.Errorf("store: read the ceiling sponsor of agent %d: %w", agentID, err)
	}
	c.found = true
	c.owner = c.owner && c.eligible
	return c, nil
}

// channelGrantWithinCeilingTx reports whether permission perm in channelID
// is within sp's ceiling now, and the reason when it is not. A sponsor that
// is missing or not eligible holds nothing (fail closed). A channel id that
// names no channel answers as one the sponsor is not in. A voice grant is
// answered by its own row, voiceGrantWithinCeilingTx.
func channelGrantWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, channelID int64, perm schema.ChannelPermission) (bool, schema.SuspendedGrantReason, error) {
	if isVoiceChannelPermission(perm) {
		return voiceGrantWithinCeilingTx(ctx, tx, sp, channelID)
	}
	if sp.unbounded() {
		return true, "", nil
	}
	if in, reason, err := sponsorInChannelTx(ctx, tx, sp, channelID); err != nil || !in {
		return false, reason, err
	}
	if perm == schema.ChannelPermissionRead {
		return true, "", nil
	}
	// Any other channel permission is a write there: the sponsor must be
	// able to make it as a person, under the channel's posting rule.
	var mode schema.ChannelPosting
	switch err := tx.QueryRowContext(ctx, "SELECT posting FROM channels WHERE id = ?", channelID).Scan(&mode); {
	case errors.Is(err, sql.ErrNoRows):
		return false, schema.SuspendedGrantSponsorNotMember, nil
	case err != nil:
		return false, "", fmt.Errorf("store: read posting policy of channel %d: %w", channelID, err)
	}
	switch err := checkPostingStanding(ctx, tx, channelID, mode, sp.id, PostingAuthenticated); {
	case err == nil:
		return true, "", nil
	case errors.Is(err, ErrNotChannelMember):
		return false, schema.SuspendedGrantSponsorNotMember, nil
	case errors.Is(err, ErrChannelAnnouncementOnly):
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	default:
		return false, "", err
	}
}

// voiceGrantWithinCeilingTx is the row of a voice grant, voice_listen or
// voice_talk in channelID (issue #3247): sp is in the channel by an ordinary
// path and holds use_voice now, the same for both halves. An owner has no
// ceiling; a missing or ineligible sponsor holds nothing (fail closed).
func voiceGrantWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, channelID int64) (bool, schema.SuspendedGrantReason, error) {
	if sp.unbounded() {
		return true, "", nil
	}
	if in, reason, err := sponsorInChannelTx(ctx, tx, sp, channelID); err != nil || !in {
		return false, reason, err
	}
	return mediaWithinCeilingTx(ctx, tx, sp, schema.PermUseVoice)
}

// roomWithinCeilingTx is the ceiling's part about temporary room roomID (issue
// #3247), beside the voice grants on its lobby, which have rows of their own: sp
// is not banned from the room, and could be in it by the room's own rules now.
// That is anybody of the lobby's while the room is member-visible by its own
// rules. In any other room, an invite-only one or one made member-visible on
// manage_channels standing, sp must be in it, by an ordinary path. Otherwise an
// operator could put an agent of theirs where they may not listen themselves:
// manage_channels adds an agent to an invite-only room, and opens it for one
// to join. An owner has no ceiling.
func roomWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, roomID int64) (bool, error) {
	if sp.unbounded() {
		return true, nil
	}
	if ok, err := agentJoinCeilingTx(ctx, tx, sp, roomID); err != nil || !ok {
		return false, err
	}
	if open, err := publicByOwnRulesTx(ctx, tx, roomID); err != nil || open {
		return open, err
	}
	in, _, err := sponsorInChannelTx(ctx, tx, sp, roomID)
	return in, err
}

// mediaWithinCeilingTx is the row of one media permission (issue #3247): sp
// holds perm, which must be use_voice, use_camera or share_screen, now, by
// permittedTx, so its cell, its voice switch and what perm requires count.
// The reason names what is missing. An owner has no ceiling; a missing or
// ineligible sponsor, and any other permission, answer false.
func mediaWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, perm schema.Permission) (bool, schema.SuspendedGrantReason, error) {
	var lacks schema.SuspendedGrantReason
	switch perm {
	case schema.PermUseVoice:
		lacks = schema.SuspendedGrantSponsorLacksUseVoice
	case schema.PermUseCamera:
		lacks = schema.SuspendedGrantSponsorLacksUseCamera
	case schema.PermShareScreen:
		lacks = schema.SuspendedGrantSponsorLacksShareScreen
	default:
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	if sp.unbounded() {
		return true, "", nil
	}
	if !sp.found || !sp.eligible {
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	ok, err := permittedTx(ctx, tx, sp.id, perm)
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, lacks, nil
	}
	return true, "", nil
}

// suspendsOneUse reports whether r suspends one use of a voice_talk, its
// camera or its screen share, and not the grant: the agent keeps the
// microphone (docs/design/agent-manifest.md §12).
func suspendsOneUse(r schema.SuspendedGrantReason) bool {
	return r == schema.SuspendedGrantSponsorLacksUseCamera || r == schema.SuspendedGrantSponsorLacksShareScreen
}

// sponsorInChannelTx is the part of a channel grant's row that every channel
// permission shares: sp may sponsor now and is a member of channelID by an
// ordinary path. It is not for an owner, who has no ceiling.
func sponsorInChannelTx(ctx context.Context, tx execer, sp ceilingSponsor, channelID int64) (bool, schema.SuspendedGrantReason, error) {
	if !sp.found || !sp.eligible {
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	var via schema.ChannelMembershipVia
	switch err := tx.QueryRowContext(ctx,
		`SELECT m.via FROM `+liveMembers+` m WHERE m.channel_id = ? AND m.principal_id = ?`,
		channelID, sp.id).Scan(&via); {
	case errors.Is(err, sql.ErrNoRows):
		return false, schema.SuspendedGrantSponsorNotMember, nil
	case err != nil:
		return false, "", fmt.Errorf("store: read sponsor %d's membership of channel %d: %w", sp.id, channelID, err)
	}
	if !via.Ordinary() {
		return false, schema.SuspendedGrantSponsorMembershipByOperatorStanding, nil
	}
	return true, "", nil
}

// permissionWithinCeilingTx reports whether catalog permission perm, listed
// in the agent's Permissions, is within sp's ceiling now: the sponsor is an
// owner, or holds perm by permittedTx (its role's cell, brakes and
// requirements included).
func permissionWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, perm schema.Permission) (bool, schema.SuspendedGrantReason, error) {
	if sp.unbounded() {
		return true, "", nil
	}
	if !sp.found || !sp.eligible {
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	ok, err := permittedTx(ctx, tx, sp.id, perm)
	if err != nil {
		return false, "", err
	}
	if !ok {
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	return true, "", nil
}

// capabilityDelegable is the capability row of the ceiling for a write by a
// sponsor who is not an owner: c is one of sponsorDelegableCapabilities. At
// use a channel-scoped capability is never suspended on its own: it is
// within the ceiling while it has an in-ceiling channel grant to apply to,
// and one with none does nothing, so the channel grant's suspension is what
// refuses it. The member-like capabilities of #3152 act without a channel
// grant and have their own rows (capabilityWithinCeilingTx), and so has
// voice.join, for the reason it gives.
func capabilityDelegable(c schema.Capability) bool {
	return slices.Contains(sponsorDelegableCapabilities, c)
}

// capabilityWithinCeilingTx is the row of a member-like capability (issue
// #3152, agent_member_grants.go): whether capability c is within sp's
// ceiling now, and the reason when it is not. voice.join has one too (issue
// #3247). Any other capability answers
// true: it is never suspended on its own (capabilityDelegable). A sponsor
// that is missing or not eligible holds nothing (fail closed); an owner has
// no ceiling.
//
//   - channels.create_owned: the sponsor holds create_public_channels or
//     create_private_channels now (permittedTx). Each creation and each use
//     of an owned channel asks the one its visibility needs
//     (ownedChannelWithinCeilingTx).
//   - channels.join_public: the sponsor is eligible, so a non-guest human
//     who could self-join. Each join asks again of its channel
//     (agentJoinCeilingTx).
//   - directory.read: the sponsor holds see_member_directory now. The view
//     itself is the sponsor's (ListDirectoryForAgent).
//   - voice.join: the sponsor holds use_voice now. Without it no channel's
//     voice grant is within the ceiling either. A sponsor who holds it and is
//     in none of the agent's voice channels suspends those grants, not this.
func capabilityWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, c schema.Capability) (bool, schema.SuspendedGrantReason, error) {
	if c == schema.CapabilityVoiceJoin {
		return mediaWithinCeilingTx(ctx, tx, sp, schema.PermUseVoice)
	}
	if !isMemberLike(c) || sp.unbounded() {
		return true, "", nil
	}
	if !sp.found || !sp.eligible {
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	var perms []schema.Permission
	switch c {
	case schema.CapabilityChannelsCreateOwned:
		perms = []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels}
	case schema.CapabilityChannelsJoinPublic:
		return true, "", nil
	case schema.CapabilityDirectoryRead:
		perms = []schema.Permission{schema.PermSeeMemberDirectory}
	default:
		return false, schema.SuspendedGrantSponsorLacksPermission, nil
	}
	for _, p := range perms {
		ok, err := permittedTx(ctx, tx, sp.id, p)
		if err != nil {
			return false, "", err
		}
		if ok {
			return true, "", nil
		}
	}
	return false, schema.SuspendedGrantSponsorLacksPermission, nil
}

// ownedChannelWithinCeilingTx is channels.create_owned's row for one
// channel of visibility v, at its creation and at each use of the creator's
// implicit grant: sp holds the permission creating such a channel needs
// (create_public_channels or create_private_channels) now. An owner has no
// ceiling; a missing or ineligible sponsor holds nothing.
func ownedChannelWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, v schema.ChannelVisibility) (bool, error) {
	if sp.unbounded() {
		return true, nil
	}
	if !sp.found || !sp.eligible {
		return false, nil
	}
	return permittedTx(ctx, tx, sp.id, channelCreatePermission(v))
}

// suspendedGrantsTx lists the elements of manifest m, agentID's, that its
// sponsor's ceiling suspends now, read inside tx: one entry per channel
// permission, per catalog permission and per member-like capability or
// voice.join, in the manifest's order. A voice_talk has up to two more, for
// the camera and the screen share, each asked whatever suspends the grant
// itself, so that each is recorded and lifted for its own reason. An agent
// whose sponsor is an owner, or is missing or not eligible, lists none: the
// first has no ceiling, and the others are refused everything at use
// (agentSponsorEligibleTx), which is reported as the pause, not as
// suspensions.
func suspendedGrantsTx(ctx context.Context, tx execer, agentID int64, m schema.AgentManifestV1) ([]schema.SuspendedGrantV1, error) {
	sp, err := agentCeilingSponsorTx(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	if !sp.found || !sp.eligible || sp.owner {
		return nil, nil
	}
	var out []schema.SuspendedGrantV1
	for _, g := range m.Channels {
		for _, perm := range g.Permissions {
			ok, reason, err := channelGrantWithinCeilingTx(ctx, tx, sp, g.ChannelID, perm)
			if err != nil {
				return nil, err
			}
			if !ok {
				out = append(out, schema.SuspendedGrantV1{ChannelID: g.ChannelID, ChannelPermission: perm, Reason: reason})
			}
			if perm != schema.ChannelPermissionVoiceTalk {
				continue
			}
			for _, use := range []schema.Permission{schema.PermUseCamera, schema.PermShareScreen} {
				ok, reason, err := mediaWithinCeilingTx(ctx, tx, sp, use)
				if err != nil {
					return nil, err
				}
				if !ok {
					out = append(out, schema.SuspendedGrantV1{ChannelID: g.ChannelID, ChannelPermission: perm, Reason: reason})
				}
			}
		}
	}
	for _, perm := range m.Permissions {
		ok, reason, err := permissionWithinCeilingTx(ctx, tx, sp, perm)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, schema.SuspendedGrantV1{Permission: perm, Reason: reason})
		}
	}
	for _, c := range m.Capabilities {
		ok, reason, err := capabilityWithinCeilingTx(ctx, tx, sp, c)
		if err != nil {
			return nil, err
		}
		if !ok {
			out = append(out, schema.SuspendedGrantV1{Capability: c, Reason: reason})
		}
	}
	return out, nil
}

// withoutSuspended returns m with every suspended element removed: what the
// agent may use now. A channel entry left with no permission is dropped.
// Admin is kept: it does nothing without a Permissions entry, and the door
// asks the permission (permittedTx) as well. So is a voice_talk of which only
// the camera or the screen share is suspended: the manifest cannot say that,
// and the voice rule asks it (agentMediaTx).
func withoutSuspended(m schema.AgentManifestV1, suspended []schema.SuspendedGrantV1) schema.AgentManifestV1 {
	if len(suspended) == 0 {
		return m
	}
	out := m
	out.Capabilities = slices.DeleteFunc(slices.Clone(m.Capabilities), func(c schema.Capability) bool {
		return slices.ContainsFunc(suspended, func(g schema.SuspendedGrantV1) bool { return g.Capability == c })
	})
	out.Permissions = slices.DeleteFunc(slices.Clone(m.Permissions), func(p schema.Permission) bool {
		return slices.ContainsFunc(suspended, func(g schema.SuspendedGrantV1) bool { return g.Permission == p })
	})
	out.Channels = nil
	for _, g := range m.Channels {
		perms := slices.DeleteFunc(slices.Clone(g.Permissions), func(p schema.ChannelPermission) bool {
			return slices.ContainsFunc(suspended, func(s schema.SuspendedGrantV1) bool {
				return s.ChannelID == g.ChannelID && s.ChannelPermission == p && !suspendsOneUse(s.Reason)
			})
		})
		if len(perms) > 0 {
			out.Channels = append(out.Channels, schema.ChannelGrant{ChannelID: g.ChannelID, Permissions: perms})
		}
	}
	out.Capabilities = emptyToNil(out.Capabilities)
	out.Permissions = emptyToNil(out.Permissions)
	return out
}

// AgentManifestForActCeiling is AgentManifestForAct that also returns the
// grants the ceiling suspends now, read in the same snapshot; m is the
// manifest with them removed, and with the implicit read and post of each
// channel the agent created and may use now added (withOwnedChannelGrantsTx,
// issue #3152). The server's gate uses the list to audit a refusal of a
// suspended grant as sponsor_ceiling rather than as a grant the manifest
// lacks.
func (s *Store) AgentManifestForActCeiling(ctx context.Context, principalID int64) (m schema.AgentManifestV1, suspended []schema.SuspendedGrantV1, sponsorEligible bool, err error) {
	err = s.withReadTx(ctx, func(tx execer) error {
		var rerr error
		if m, rerr = agentManifestTx(ctx, tx, principalID); rerr != nil {
			return rerr
		}
		if sponsorEligible, rerr = agentSponsorEligibleTx(ctx, tx, principalID); rerr != nil || !sponsorEligible {
			return rerr
		}
		if suspended, rerr = suspendedGrantsTx(ctx, tx, principalID, m); rerr != nil {
			return rerr
		}
		stored := m
		if m, rerr = withOwnedChannelGrantsTx(ctx, tx, principalID, withoutSuspended(m, suspended)); rerr != nil {
			return rerr
		}
		// The implicit grant of an owned channel the ceiling withholds is
		// listed too (issue #3152), so the gate's refusal there is audited
		// sponsor_ceiling as a suspended explicit grant's is. It is not one
		// of suspendedGrantsTx's: the stored manifest never held it, so no
		// suspension is recorded or noticed for it.
		withheld, rerr := withheldOwnedChannelGrantsTx(ctx, tx, principalID, stored, m)
		suspended = append(suspended, withheld...)
		return rerr
	})
	if err != nil || !sponsorEligible {
		return schema.AgentManifestV1{}, nil, false, err
	}
	return m, suspended, true, nil
}

// agentManifestWithinCeilingTx is AgentManifestForActCeiling inside tx: the
// manifest agentID may use now, its suspended grants removed and its owned
// channels' implicit grant added. An agent
// whose sponsor may not sponsor it now answers an empty manifest, which
// allows nothing (fail closed). agentManifestTx's errors are returned as
// they are.
func agentManifestWithinCeilingTx(ctx context.Context, tx execer, agentID int64) (schema.AgentManifestV1, error) {
	m, err := agentManifestTx(ctx, tx, agentID)
	if err != nil {
		return schema.AgentManifestV1{}, err
	}
	eligible, err := agentSponsorEligibleTx(ctx, tx, agentID)
	if err != nil || !eligible {
		return schema.AgentManifestV1{}, err
	}
	suspended, err := suspendedGrantsTx(ctx, tx, agentID, m)
	if err != nil {
		return schema.AgentManifestV1{}, err
	}
	return withOwnedChannelGrantsTx(ctx, tx, agentID, withoutSuspended(m, suspended))
}

// AgentSuspendedGrants lists the grants of agentID's stored manifest that
// its sponsor's ceiling suspends now, for the manifest answers
// (GetAgentManifestResponseV1.Suspended). An agent with no manifest, or one
// whose row does not decode, lists none.
func (s *Store) AgentSuspendedGrants(ctx context.Context, agentID int64) ([]schema.SuspendedGrantV1, error) {
	var out []schema.SuspendedGrantV1
	err := s.withReadTx(ctx, func(tx execer) error {
		m, err := agentManifestTx(ctx, tx, agentID)
		switch {
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
			return nil
		case err != nil:
			return err
		}
		out, err = suspendedGrantsTx(ctx, tx, agentID, m)
		return err
	})
	return out, err
}

// AgentPermissionOverCeiling reports whether agentID's manifest lists perm
// and its sponsor's ceiling suspends it now: the admin door's way to audit a
// refused permission as sponsor_ceiling.
func (s *Store) AgentPermissionOverCeiling(ctx context.Context, agentID int64, perm schema.Permission) (bool, error) {
	suspended, err := s.AgentSuspendedGrants(ctx, agentID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(suspended, func(g schema.SuspendedGrantV1) bool { return g.Permission == perm }), nil
}

// IsAgentSponsor reports whether principalID is agentID's sponsor now (the
// row, eligible or not). The server shows the manifest answers' suspended
// list to an owner and to the sponsor only.
func (s *Store) IsAgentSponsor(ctx context.Context, agentID, principalID int64) (bool, error) {
	sponsor, found, err := s.AgentSponsor(ctx, agentID)
	return err == nil && found && sponsor == principalID, err
}

// agentMayActInChannelTx is agentMayActTx for a write in channelID: the
// agent may act now, and its grant in channelID is within its sponsor's
// ceiling, read inside the write's own transaction (ErrAgentOverCeiling).
// The ceiling of a channel write is the post row's: an ordinary membership
// and the posting rule; or, in a channel the agent created, its implicit
// grant's (ownedChannelInCeilingTx, issue #3152). A person passes. An agent
// with no sponsor row is refused by the gate, as agentMayActTx says, and
// passes here. It is agentMayWriteInChannelTx for a write that needs post.
func agentMayActInChannelTx(ctx context.Context, tx execer, principalID, channelID int64) error {
	return agentMayWriteInChannelTx(ctx, tx, principalID, channelID, schema.ChannelPermissionPost)
}

// agentMayWriteInChannelTx is agentMayActInChannelTx for a write that needs
// permission in channelID. The explicit grant's ceiling is the post row's
// whatever the write, as agentMayActInChannelTx says; the implicit grant of
// a channel the agent created passes only a write its read and post cover
// (ownedChannelGrant, issue #3152): a net post, a whisper or an upload is
// never one, and needs an explicit grant within the ceiling.
func agentMayWriteInChannelTx(ctx context.Context, tx execer, principalID, channelID int64, permission schema.ChannelPermission) error {
	if err := agentMayActTx(ctx, tx, principalID); err != nil {
		return err
	}
	sp, err := agentCeilingSponsorTx(ctx, tx, principalID)
	if err != nil || !sp.found {
		return err
	}
	ok, _, err := channelGrantWithinCeilingTx(ctx, tx, sp, channelID, schema.ChannelPermissionPost)
	if err != nil {
		return err
	}
	if !ok && slices.Contains(ownedChannelGrant, permission) {
		if ok, err = ownedChannelInCeilingTx(ctx, tx, principalID, channelID); err != nil {
			return err
		}
	}
	if !ok {
		return ErrAgentOverCeiling
	}
	return nil
}

// manifestWidens reports whether writing req over prev (nil: no manifest
// stored) lets the agent do anything prev does not (ADR-010 amendment item
// 4, "what counts as widening"): an added capability, channel permission or
// catalog permission, a changed Admin block, a rate limit removed or
// loosened, or a changed tier, which the server does not classify. A
// changed display name alone does not widen.
func manifestWidens(prev *schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) bool {
	var was schema.AgentManifestV1
	if prev != nil {
		was = *prev
	}
	if prev != nil && req.Tier != was.Tier {
		return true
	}
	for _, c := range req.Capabilities {
		if !was.Allows(c) {
			return true
		}
	}
	for _, g := range req.Channels {
		for _, p := range g.Permissions {
			if !was.AllowsChannel(g.ChannelID, p) {
				return true
			}
		}
	}
	if widens(was.Permissions, req.Permissions) {
		return true
	}
	if req.Admin != nil && (was.Admin == nil || !adminEqual(*was.Admin, *req.Admin)) {
		return true
	}
	for _, old := range was.RateLimits {
		l, ok := findRateLimit(req.RateLimits, old.Capability)
		if !ok || l.Max > old.Max || l.WindowSeconds < old.WindowSeconds {
			return true
		}
	}
	return false
}

func findRateLimit(limits []schema.RateLimit, c schema.Capability) (schema.RateLimit, bool) {
	for _, l := range limits {
		if l.Capability == c {
			return l, true
		}
	}
	return schema.RateLimit{}, false
}

// adminEqual compares two Admin blocks by their stored encoding.
func adminEqual(a, b schema.AgentAdminV1) bool {
	return fmt.Sprintf("%+v", a) == fmt.Sprintf("%+v", b)
}

// checkManifestCeilingTx is the at-write rule (PutAgentManifestRevoking),
// inside the write's transaction, after the existing owner, person and
// manage_members rules and before any channel is looked up:
//
//  1. Who widens: a writer that is neither the host ("system"), an owner now
//     nor the agent's sponsor is refused any widening write
//     (ErrManifestWidenNotPermitted) before the ceiling is read. Its
//     narrowing writes go on.
//  2. What may be added: each element the write adds (one not in prev) must
//     be within the sponsor's ceiling now, or the write is refused with a
//     *DelegationExceedsSponsorError naming it, whoever writes: a channel
//     grant, a catalog permission, a member-like capability and voice.join by
//     their rows, and voice.join only beside a voice grant that is within
//     the ceiling too. A sponsor who is not an owner may add only
//     sponsorDelegableCapabilities. A camera or a screen share the sponsor
//     may not publish refuses no voice_talk: that use is suspended. Elements
//     prev already holds are not asked again: a suspended one stays
//     suspended until the sponsor regains it or a narrowing write drops it.
//
// An agent with no sponsor row is held only to rule 1: it is refused
// everything at use until an owner reassigns it, and its grants are then
// held to the new sponsor's ceiling at use.
func checkManifestCeilingTx(ctx context.Context, tx execer, actor string, agentID int64, prev *schema.AgentManifestV1, req schema.PutAgentManifestRequestV1) error {
	sp, err := agentCeilingSponsorTx(ctx, tx, agentID)
	if err != nil {
		return err
	}
	host := actor == systemActor
	owner, err := actorIsOwnerTx(ctx, tx, actor)
	if err != nil {
		return err
	}
	writerID, _ := principalOfActor(actor)
	sponsorWrites := sp.found && writerID != 0 && writerID == sp.id
	if !host && !owner && !sponsorWrites {
		if manifestWidens(prev, req) {
			return ErrManifestWidenNotPermitted
		}
		return nil
	}
	if !sp.found {
		return nil
	}
	var was schema.AgentManifestV1
	if prev != nil {
		was = *prev
	}
	for _, c := range req.Capabilities {
		if was.Allows(c) {
			continue
		}
		if !host && !owner && !capabilityDelegable(c) {
			return &DelegationExceedsSponsorError{Grant: schema.SuspendedGrantV1{Capability: c}}
		}
		// A member-like capability's own row, whoever writes (issue
		// #3152), as a channel grant's is below.
		ok, _, err := capabilityWithinCeilingTx(ctx, tx, sp, c)
		if err != nil {
			return err
		}
		if !ok {
			return &DelegationExceedsSponsorError{Grant: schema.SuspendedGrantV1{Capability: c}}
		}
	}
	for _, g := range req.Channels {
		for _, p := range g.Permissions {
			if was.AllowsChannel(g.ChannelID, p) {
				continue
			}
			ok, _, err := channelGrantWithinCeilingTx(ctx, tx, sp, g.ChannelID, p)
			if err != nil {
				return err
			}
			if !ok {
				return &DelegationExceedsSponsorError{Grant: schema.SuspendedGrantV1{ChannelID: g.ChannelID, ChannelPermission: p}}
			}
		}
	}
	// After the channels, so that a refusal names the channel when there is
	// one to name.
	if !sp.unbounded() && slices.Contains(req.Capabilities, schema.CapabilityVoiceJoin) && !was.Allows(schema.CapabilityVoiceJoin) {
		ok, err := anyVoiceGrantWithinCeilingTx(ctx, tx, sp, req)
		if err != nil {
			return err
		}
		if !ok {
			return &DelegationExceedsSponsorError{Grant: schema.SuspendedGrantV1{Capability: schema.CapabilityVoiceJoin}}
		}
	}
	for _, p := range req.Permissions {
		if slices.Contains(was.Permissions, p) {
			continue
		}
		ok, _, err := permissionWithinCeilingTx(ctx, tx, sp, p)
		if err != nil {
			return err
		}
		if !ok {
			return &DelegationExceedsSponsorError{Grant: schema.SuspendedGrantV1{Permission: p}}
		}
	}
	return nil
}

// anyVoiceGrantWithinCeilingTx reports whether req gives voice in a channel
// where sp's ceiling allows it now.
func anyVoiceGrantWithinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, req schema.PutAgentManifestRequestV1) (bool, error) {
	for _, id := range voiceGrantChannels(req) {
		if ok, _, err := voiceGrantWithinCeilingTx(ctx, tx, sp, id); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// agentGrantSuspensionsMigrationNumber is the schema version
// agentGrantSuspensionsMigration produces.
const agentGrantSuspensionsMigrationNumber = 87

// agentGrantSuspensionsMigration is migration 87 (issue #3150): the record of
// each agent's grants that its sponsor's ceiling suspends, as the last
// change saw them. It is what reconcileAgentCeilingTx diffs against to write
// agent_grant_suspended and agent_grant_restored once each; nothing decides
// access by it. grant_key is suspensionKey's spelling. Its Go step is
// reassignOverCeilingAgents (D-B5-2).
var agentGrantSuspensionsMigration = []string{
	`CREATE TABLE agent_grant_suspensions (
	agent_id  INTEGER NOT NULL REFERENCES principals (id),
	grant_key TEXT    NOT NULL,
	reason    TEXT    NOT NULL,
	since     INTEGER NOT NULL,
	PRIMARY KEY (agent_id, grant_key)
) WITHOUT ROWID`,
}

// suspensionKey spells one suspended grant for agent_grant_suspensions and
// the audit details: "channel:<id>/<permission>", "permission:<name>" or
// "capability:<name>". The camera and the screen share of a voice_talk are
// spelled "channel:<id>/voice_talk/camera" and ".../screen_share", so that each
// has a record of its own, beside the grant's and each other's.
func suspensionKey(g schema.SuspendedGrantV1) string {
	switch {
	case g.ChannelID != 0:
		key := "channel:" + strconv.FormatInt(g.ChannelID, 10) + "/" + string(g.ChannelPermission)
		switch g.Reason {
		case schema.SuspendedGrantSponsorLacksUseCamera:
			key += "/camera"
		case schema.SuspendedGrantSponsorLacksShareScreen:
			key += "/screen_share"
		}
		return key
	case g.Permission != "":
		return "permission:" + string(g.Permission)
	default:
		return "capability:" + string(g.Capability)
	}
}

// reconcileAgentCeilingTx brings agentID's record of suspended grants up to
// date after a change the caller has written in tx (the on-change rule). A
// grant newly above the ceiling is recorded and audited
// agent_grant_suspended (grant, reason, sponsor); one that is within it
// again and still in the manifest is audited agent_grant_restored; one the
// manifest no longer lists is forgotten without a row. When anything was
// newly suspended, every enabled owner and the sponsor (once, if not an
// owner) get one agent_grants_over_ceiling notice naming the agent.
//
// An agent whose sponsor is missing or not eligible is left as it is: it is
// refused everything at use, and the pause (pauseAgentsOfLostSponsorTx) is
// what reports it.
func reconcileAgentCeilingTx(ctx context.Context, tx execer, actor string, agentID int64, now time.Time) error {
	sp, err := agentCeilingSponsorTx(ctx, tx, agentID)
	if err != nil {
		return err
	}
	if !sp.found || !sp.eligible {
		return nil
	}
	m, err := agentManifestTx(ctx, tx, agentID)
	var current []schema.SuspendedGrantV1
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		m = schema.AgentManifestV1{}
	case err != nil:
		return err
	default:
		if current, err = suspendedGrantsTx(ctx, tx, agentID, m); err != nil {
			return err
		}
	}
	stored := map[string]bool{}
	rows, err := tx.QueryContext(ctx, "SELECT grant_key FROM agent_grant_suspensions WHERE agent_id = ?", agentID)
	if err != nil {
		return fmt.Errorf("store: read suspended grants of agent %d: %w", agentID, err)
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: read suspended grants of agent %d: %w", agentID, err)
		}
		stored[k] = true
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: read suspended grants of agent %d: %w", agentID, err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: read suspended grants of agent %d: %w", agentID, err)
	}
	subject, sponsorA := principalActor(agentID), principalActor(sp.id)
	newly := false
	now = now.Truncate(time.Millisecond)
	for _, g := range current {
		k := suspensionKey(g)
		if stored[k] {
			delete(stored, k)
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO agent_grant_suspensions (agent_id, grant_key, reason, since) VALUES (?, ?, ?, ?)",
			agentID, k, string(g.Reason), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: record suspended grant of agent %d: %w", agentID, err)
		}
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentGrantSuspended, subject,
			"grant="+k+" reason="+string(g.Reason)+" sponsor="+sponsorA, now); err != nil {
			return err
		}
		newly = true
	}
	// What is left in stored is no longer suspended, in key order so the
	// trail reads the same every time.
	restored := make([]string, 0, len(stored))
	for k := range stored {
		restored = append(restored, k)
	}
	slices.SortFunc(restored, func(a, b string) int {
		return cmp.Or(manifestKeyOrder(m, a)-manifestKeyOrder(m, b), strings.Compare(a, b))
	})
	for _, k := range restored {
		if _, err := tx.ExecContext(ctx,
			"DELETE FROM agent_grant_suspensions WHERE agent_id = ? AND grant_key = ?", agentID, k); err != nil {
			return fmt.Errorf("store: clear suspended grant of agent %d: %w", agentID, err)
		}
		if !manifestListsKey(m, k) {
			continue
		}
		if err := appendAuditEventTx(ctx, tx, actor, schema.AuditActionAgentGrantRestored, subject,
			"grant="+k+" sponsor="+sponsorA, now); err != nil {
			return err
		}
	}
	if !newly {
		return nil
	}
	var name string
	if err := tx.QueryRowContext(ctx, "SELECT name FROM principals WHERE id = ?", agentID).Scan(&name); err != nil {
		return fmt.Errorf("store: read agent %d's name: %w", agentID, err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO account_notices (principal_id, kind, by_name, at, agent_name)
		 SELECT p.id, ?, '', ?, ? FROM principals p
		 WHERE (p.owner = 1 OR p.id = ?) AND `+sponsorEligibleSQL,
		string(schema.AccountNoticeKindAgentGrantsOverCeiling), now.UnixMilli(), name, sp.id); err != nil {
		return fmt.Errorf("store: notify of agent %d's suspended grants: %w", agentID, err)
	}
	return nil
}

// manifestKeyOrder is the position of grant key k in m's order (channel
// grants, then permissions, then capabilities), or past the end when m no
// longer lists it, so restored grants are audited in the order suspended
// ones are. The uses of one voice_talk have its position.
func manifestKeyOrder(m schema.AgentManifestV1, k string) int {
	k = grantOfKey(k)
	i := 0
	for _, g := range m.Channels {
		for _, p := range g.Permissions {
			if suspensionKey(schema.SuspendedGrantV1{ChannelID: g.ChannelID, ChannelPermission: p}) == k {
				return i
			}
			i++
		}
	}
	for _, p := range m.Permissions {
		if suspensionKey(schema.SuspendedGrantV1{Permission: p}) == k {
			return i
		}
		i++
	}
	for _, c := range m.Capabilities {
		if suspensionKey(schema.SuspendedGrantV1{Capability: c}) == k {
			return i
		}
		i++
	}
	return i
}

// grantOfKey is key k without the use of a voice_talk it may name: the key of
// the grant itself (suspensionKey).
func grantOfKey(k string) string {
	if parts := strings.SplitN(k, "/", 3); len(parts) == 3 && strings.HasPrefix(k, "channel:") {
		return parts[0] + "/" + parts[1]
	}
	return k
}

// manifestListsKey reports whether m still lists the grant key k names.
func manifestListsKey(m schema.AgentManifestV1, k string) bool {
	k = grantOfKey(k)
	switch {
	case strings.HasPrefix(k, "channel:"):
		rest := strings.TrimPrefix(k, "channel:")
		idText, perm, ok := strings.Cut(rest, "/")
		id, err := strconv.ParseInt(idText, 10, 64)
		return ok && err == nil && m.AllowsChannel(id, schema.ChannelPermission(perm))
	case strings.HasPrefix(k, "permission:"):
		return slices.Contains(m.Permissions, schema.Permission(strings.TrimPrefix(k, "permission:")))
	case strings.HasPrefix(k, "capability:"):
		return m.Allows(schema.Capability(strings.TrimPrefix(k, "capability:")))
	}
	return false
}

// reconcileSponsorCeilingTx is reconcileAgentCeilingTx for every agent
// principalID sponsors, after a change to principalID (its role, a channel
// membership, its voice switch). Anyone who sponsors nothing costs one query.
func reconcileSponsorCeilingTx(ctx context.Context, tx execer, actor string, principalID int64, now time.Time) error {
	return reconcileAgentsWhereTx(ctx, tx, actor, "sponsor_id = ?", now, principalID)
}

// reconcileAllCeilingsTx is reconcileAgentCeilingTx for every sponsored
// agent, after a change that can move any sponsor's ceiling: the permission
// cells (PUT /v1/permissions, the setup choice).
func reconcileAllCeilingsTx(ctx context.Context, tx execer, actor string, now time.Time) error {
	return reconcileAgentsWhereTx(ctx, tx, actor, "1 = 1", now)
}

// reconcileAgentsWhereTx reconciles the agents of agent_sponsors matching
// where, a constant condition, in id order.
//
// An older migration's step that removes members (migration 40 ends the
// active visits) runs before agent_sponsors and agent_grant_suspensions
// exist: with no record table there is no ceiling to reconcile yet, and the
// upgrade's own step (reassignOverCeilingAgents) settles it.
func reconcileAgentsWhereTx(ctx context.Context, tx execer, actor, where string, now time.Time, args ...any) error {
	if ok, err := tableExistsTx(ctx, tx, "agent_grant_suspensions"); err != nil || !ok {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT agent_id FROM agent_sponsors WHERE "+where+" ORDER BY agent_id", args...)
	if err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: list sponsored agents: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: list sponsored agents: %w", err)
	}
	for _, id := range ids {
		if err := reconcileAgentCeilingTx(ctx, tx, actor, id, now); err != nil {
			return err
		}
	}
	return nil
}

// reassignOverCeilingAgents is migration 87's Go step, decision D-B5-2 (ADR-010
// amendment item 1; 03 §9 row B5, "an upgrade never silently changes who
// can do what"). Each agent with any element above its backfilled sponsor's
// ceiling is moved to the lowest-id eligible owner, whose ceiling is
// everything, with one agent_sponsor_reassigned row each (detail from, to
// and reason=upgrade_over_ceiling) and one agent_sponsor_reassigned notice
// per agent to every enabled owner, naming it. No grant is suspended and no
// agent paused, so no permittedTx or agent-scope answer changes.
//
// A server with no eligible owner leaves such an agent with its sponsor: no
// one could take it. Its over-ceiling grants are then suspended at use, the
// one case where the upgrade narrows, and only where nobody can sponsor at
// the ceiling the agent already had.
func reassignOverCeilingAgents(ctx context.Context, tx *sql.Tx) error {
	owner, haveOwner, err := lowestEligibleOwnerTx(ctx, tx)
	if err != nil || !haveOwner {
		return err
	}
	type move struct {
		agent, from int64
		name        string
	}
	var moves []move
	rows, err := tx.QueryContext(ctx,
		`SELECT s.agent_id, s.sponsor_id, a.name FROM agent_sponsors s JOIN principals a ON a.id = s.agent_id
		 WHERE s.sponsor_id <> ? AND s.agent_id <> ? ORDER BY s.agent_id`, owner, owner)
	if err != nil {
		return fmt.Errorf("store: upgrade ceiling: list agents: %w", err)
	}
	for rows.Next() {
		var m move
		if err := rows.Scan(&m.agent, &m.from, &m.name); err != nil {
			_ = rows.Close()
			return fmt.Errorf("store: upgrade ceiling: %w", err)
		}
		moves = append(moves, m)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("store: upgrade ceiling: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store: upgrade ceiling: %w", err)
	}
	now := time.Now().Truncate(time.Millisecond)
	for _, mv := range moves {
		m, err := agentManifestTx(ctx, tx, mv.agent)
		switch {
		case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
			continue
		case err != nil:
			return err
		}
		over, err := suspendedGrantsTx(ctx, tx, mv.agent, m)
		if err != nil {
			return err
		}
		if len(over) == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE agent_sponsors SET sponsor_id = ?, set_by = ?, set_at = ? WHERE agent_id = ?",
			owner, migrationActor, now.UnixMilli(), mv.agent); err != nil {
			return fmt.Errorf("store: upgrade ceiling: reassign agent %d: %w", mv.agent, err)
		}
		if err := appendAuditEventTx(ctx, tx, migrationActor, schema.AuditActionAgentSponsorReassigned, principalActor(mv.agent),
			"from="+principalActor(mv.from)+" to="+principalActor(owner)+" reason=upgrade_over_ceiling", now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO account_notices (principal_id, kind, by_name, at, agent_name)
			 SELECT p.id, ?, '', ?, ? FROM principals p WHERE p.owner = 1 AND `+sponsorEligibleSQL,
			string(schema.AccountNoticeKindAgentSponsorReassigned), now.UnixMilli(), mv.name); err != nil {
			return fmt.Errorf("store: upgrade ceiling: notify owners of agent %d: %w", mv.agent, err)
		}
	}
	return nil
}

// SponsoredAgents lists the agents sponsorID sponsors, in id order, or every
// sponsored agent when sponsorID is 0. The server reads it after a change
// that moved a ceiling, to close the subscriptions a suspended read grant no
// longer permits.
func (s *Store) SponsoredAgents(ctx context.Context, sponsorID int64) ([]int64, error) {
	query, args := "SELECT agent_id FROM agent_sponsors ORDER BY agent_id", []any{}
	if sponsorID != 0 {
		query, args = "SELECT agent_id FROM agent_sponsors WHERE sponsor_id = ? ORDER BY agent_id", []any{sponsorID}
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list sponsored agents: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: list sponsored agents: %w", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list sponsored agents: %w", err)
	}
	return out, nil
}
