package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Member-like agent grants (Permissions V2 B5h, issue #3152; ADR-010
// amendment of 2026-12-19, item 7, and decision D-B5-1; docs/design/
// permissions-v2/03-design.md §5.4; docs/design/agent-manifest.md §11). Three
// manifest capabilities let an agent do what a member does, and nothing a
// manager does:
//
//   - channels.create_owned: create a channel, public or private, where a
//     member may (the member cell of create_public_channels or
//     create_private_channels is on) and its sponsor may (holds the same
//     permission now). The agent is the channel's creator, recorded in
//     agent_owned_channels, and its only member, with can_decide and
//     manages off: no ban, no message removal, no adding a person. It reads
//     and posts there while it holds the capability within its sponsor's
//     ceiling (withOwnedChannelGrantsTx), with no channel grant written, so
//     no one's ceiling is raised. It may add only agents that have the same
//     sponsor (AddAgentToOwnedChannel). Its creations count against the
//     server's limits as a member's do (channelCapTx, channels_per_day).
//   - channels.join_public: list the channel directory, join a public
//     channel itself and leave a channel it joined or made. Joining gives
//     nothing on its own: reading and posting still need the channel grant,
//     whose own ceiling row (channelGrantWithinCeilingTx) is unchanged.
//   - directory.read: the member directory as its sponsor's may-know view,
//     never more than the member cell of see_member_directory allows
//     (ListDirectoryForAgent).
//
// Every rule is decided here, in the act's own transaction: the capability,
// read from the manifest with its suspended grants removed
// (agentManifestWithinCeilingTx), the sponsor's ceiling
// (capabilityWithinCeilingTx, ownedChannelWithinCeilingTx) and the rules a
// member is held to. The server's gate asks the capability first, so the
// common refusal costs no transaction, but nothing depends on it.

// ErrAgentGrantMissing: an agent asked for a member-like act its manifest
// does not grant now (the capability is absent, or the manifest is missing
// or invalid). HTTP 403 forbidden, audited capability_not_granted. A
// capability the ceiling suspends is ErrAgentOverCeiling instead. Nothing was
// written.
var ErrAgentGrantMissing = errors.New("store: the agent's manifest does not grant this")

// ErrAgentNotOwnMembership: an agent asked to leave a channel it did not
// join or make itself. A membership a person gave an agent is that person's
// to end (ADR-010 decision 3). HTTP 403 forbidden. Nothing was written.
var ErrAgentNotOwnMembership = errors.New("store: an agent leaves only a channel it joined or made")

// memberLikeCapabilities are the capabilities of item 7, each with a row of
// its own in the ceiling (capabilityWithinCeilingTx).
var memberLikeCapabilities = []schema.Capability{
	schema.CapabilityChannelsCreateOwned, schema.CapabilityChannelsJoinPublic, schema.CapabilityDirectoryRead,
}

// isMemberLike reports whether c is one of memberLikeCapabilities.
func isMemberLike(c schema.Capability) bool {
	return slices.Contains(memberLikeCapabilities, c)
}

// agentOwnedChannelsMigration (issue #3152) records which agent created each
// channel an agent created: the one fact the owned channel's read and post
// rest on. A row is written once, at the creation, and never changed; it
// gives nothing by itself (withOwnedChannelGrantsTx also asks the
// capability, the ceiling and a live membership). The migration writes no
// row: no agent created a channel before it.
var agentOwnedChannelsMigration = []string{
	`CREATE TABLE agent_owned_channels (
	channel_id INTEGER PRIMARY KEY REFERENCES channels (id),
	agent_id   INTEGER NOT NULL REFERENCES principals (id)
)`,
	`CREATE INDEX agent_owned_channels_by_agent ON agent_owned_channels (agent_id)`,
}

// agentMemberGrantTx is the at-use check of a member-like act by agentID,
// inside the act's transaction: the agent may act now (agentMayActTx), and
// its manifest, with what the ceiling suspends removed, grants c. A
// capability the stored manifest grants and the ceiling suspends is
// ErrAgentOverCeiling; one it does not grant, or a manifest that is missing
// or invalid, is ErrAgentGrantMissing. It returns the sponsor the ceiling
// read, for the act's own rows.
func agentMemberGrantTx(ctx context.Context, tx execer, agentID int64, c schema.Capability) (ceilingSponsor, error) {
	if err := agentMayActTx(ctx, tx, agentID); err != nil {
		return ceilingSponsor{}, err
	}
	m, err := agentManifestWithinCeilingTx(ctx, tx, agentID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return ceilingSponsor{}, ErrAgentGrantMissing
	case err != nil:
		return ceilingSponsor{}, err
	}
	sp, err := agentCeilingSponsorTx(ctx, tx, agentID)
	if err != nil {
		return ceilingSponsor{}, err
	}
	if !m.Allows(c) {
		// Fail closed whatever the cause; say the ceiling only when the
		// stored manifest grants it and the sponsor is eligible.
		stored, err := agentManifestTx(ctx, tx, agentID)
		if err == nil && stored.Allows(c) && sp.found && sp.eligible {
			return ceilingSponsor{}, ErrAgentOverCeiling
		}
		return ceilingSponsor{}, ErrAgentGrantMissing
	}
	if !sp.found || !sp.eligible {
		// agentManifestWithinCeilingTx answers an empty manifest for such an
		// agent, so this is not reached; refuse all the same.
		return ceilingSponsor{}, ErrAgentSponsorIneligible
	}
	return sp, nil
}

// agentCreateStandingTx is channelCreatorStandingTx for an agent: it holds
// channels.create_owned within the ceiling; its sponsor holds the
// permission creating a channel of visibility v needs now
// (ErrAgentOverCeiling otherwise, asked first, as every ceiling row is); and
// the member cell of that permission is on (an agent is held to a member's
// rule, as a person of the member role is: ChannelCreatePermissionError
// otherwise), whoever its sponsor is. An agent is always capped: it never
// holds manage_channels for a creation of its own.
func agentCreateStandingTx(ctx context.Context, tx execer, agentID int64, v schema.ChannelVisibility) error {
	sp, err := agentMemberGrantTx(ctx, tx, agentID, schema.CapabilityChannelsCreateOwned)
	if err != nil {
		return err
	}
	ok, err := ownedChannelWithinCeilingTx(ctx, tx, sp, v)
	if err != nil {
		return err
	}
	if !ok {
		return ErrAgentOverCeiling
	}
	perm := channelCreatePermission(v)
	doc, err := readPermissionDocTx(ctx, tx)
	if err != nil {
		return err
	}
	if !doc.roleHolds(schema.PermissionRoleMember, perm) {
		return &ChannelCreatePermissionError{Perm: perm}
	}
	return nil
}

// addAgentChannelCreatorTx is addChannelCreatorTx for an agent creator: its
// row has can_decide = 0 and manages = 0 (the amendment's "its row has
// manages and can_decide off"), its via is decided as any creator's
// (membershipViaTx), and the channel is recorded as the agent's in
// agent_owned_channels. Audited member_added with can_decide=0, and no
// member_manage_granted.
func addAgentChannelCreatorTx(ctx context.Context, tx execer, actor string, channelID, agentID int64, now time.Time) error {
	via, err := membershipViaTx(ctx, tx, pathCreator, channelID, agentID)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, manages_ordinary, via) VALUES (?, ?, ?, ?, 0, 0, 0, ?)",
		channelID, agentID, agentID, now.UnixMilli(), string(via)); err != nil {
		return fmt.Errorf("store: add agent creator %d to channel %d: %w", agentID, channelID, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO agent_owned_channels (channel_id, agent_id) VALUES (?, ?)", channelID, agentID); err != nil {
		return fmt.Errorf("store: record agent %d's channel %d: %w", agentID, channelID, err)
	}
	return appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), memberDetail(agentID)+" can_decide=0", now)
}

// ownedChannelsTx lists the channels agentID created and is still a live
// member of, with their visibility now, in id order.
func ownedChannelsTx(ctx context.Context, tx execer, agentID int64) (ids []int64, visibility []schema.ChannelVisibility, err error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT o.channel_id, c.visibility FROM agent_owned_channels o
		 JOIN channels c ON c.id = o.channel_id
		 JOIN `+liveMembers+` m ON m.channel_id = o.channel_id AND m.principal_id = o.agent_id
		 WHERE o.agent_id = ? ORDER BY o.channel_id`, agentID)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list agent %d's channels: %w", agentID, err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			return nil, nil, fmt.Errorf("store: list agent %d's channels: %w", agentID, err)
		}
		ids = append(ids, id)
		visibility = append(visibility, schema.ChannelVisibility(v))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: list agent %d's channels: %w", agentID, err)
	}
	return ids, visibility, nil
}

// ownedChannelGrant is the access an agent has in a channel it created: read
// and post, and nothing else (no net, whisper or attach).
var ownedChannelGrant = []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}

// inCeilingOwnedChannelsTx lists the channels whose implicit grant agentID
// may use now, given m, its manifest with the ceiling's suspensions removed:
// none unless m grants channels.create_owned; otherwise each channel it
// created and is a live member of whose current visibility's create
// permission its sponsor holds now (ownedChannelWithinCeilingTx).
func inCeilingOwnedChannelsTx(ctx context.Context, tx execer, agentID int64, m schema.AgentManifestV1) ([]int64, error) {
	if !m.Allows(schema.CapabilityChannelsCreateOwned) {
		return nil, nil
	}
	sp, err := agentCeilingSponsorTx(ctx, tx, agentID)
	if err != nil || !sp.found || !sp.eligible {
		return nil, err
	}
	ids, vis, err := ownedChannelsTx(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	var out []int64
	for i, id := range ids {
		ok, err := ownedChannelWithinCeilingTx(ctx, tx, sp, vis[i])
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// withOwnedChannelGrantsTx returns m, agentID's manifest with the ceiling's
// suspensions removed, with read and post added in each channel
// inCeilingOwnedChannelsTx lists. The stored manifest is not changed: the
// grant is implicit, held while the capability is, and gone the moment it is
// not. The capabilities messages.read and messages.post are still needed to
// use it, as in any channel (agent-manifest.md §4).
func withOwnedChannelGrantsTx(ctx context.Context, tx execer, agentID int64, m schema.AgentManifestV1) (schema.AgentManifestV1, error) {
	owned, err := inCeilingOwnedChannelsTx(ctx, tx, agentID, m)
	if err != nil || len(owned) == 0 {
		return m, err
	}
	out := m
	out.Channels = make([]schema.ChannelGrant, 0, len(m.Channels)+len(owned))
	for _, g := range m.Channels {
		out.Channels = append(out.Channels, schema.ChannelGrant{ChannelID: g.ChannelID, Permissions: slices.Clone(g.Permissions)})
	}
	for _, id := range owned {
		i := slices.IndexFunc(out.Channels, func(g schema.ChannelGrant) bool { return g.ChannelID == id })
		if i < 0 {
			out.Channels = append(out.Channels, schema.ChannelGrant{ChannelID: id, Permissions: slices.Clone(ownedChannelGrant)})
			continue
		}
		for _, p := range ownedChannelGrant {
			if !slices.Contains(out.Channels[i].Permissions, p) {
				out.Channels[i].Permissions = append(out.Channels[i].Permissions, p)
			}
		}
	}
	return out, nil
}

// withheldOwnedChannelGrantsTx lists, as suspended grants, the implicit read
// and post of each channel agentID owns that stored (its stored manifest)
// would give it and usable (the manifest it may use now) does not: the
// sponsor's ceiling withholds them, by suspending channels.create_owned or
// by the sponsor's losing the create permission of the channel's
// visibility. A stored manifest without the capability withholds nothing:
// it never gave the grant.
func withheldOwnedChannelGrantsTx(ctx context.Context, tx execer, agentID int64, stored, usable schema.AgentManifestV1) ([]schema.SuspendedGrantV1, error) {
	if !stored.Allows(schema.CapabilityChannelsCreateOwned) {
		return nil, nil
	}
	ids, _, err := ownedChannelsTx(ctx, tx, agentID)
	if err != nil {
		return nil, err
	}
	var out []schema.SuspendedGrantV1
	for _, id := range ids {
		for _, p := range ownedChannelGrant {
			if !usable.AllowsChannel(id, p) {
				out = append(out, schema.SuspendedGrantV1{ChannelID: id, ChannelPermission: p})
			}
		}
	}
	return out, nil
}

// ownedChannelInCeilingTx reports whether agentID may use its implicit grant
// in channelID now: the write-side check agentMayActInChannelTx makes for a
// channel whose explicit grant is above the ceiling.
func ownedChannelInCeilingTx(ctx context.Context, tx execer, agentID, channelID int64) (bool, error) {
	m, err := agentManifestTx(ctx, tx, agentID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return false, nil
	case err != nil:
		return false, err
	}
	suspended, err := suspendedGrantsTx(ctx, tx, agentID, m)
	if err != nil {
		return false, err
	}
	owned, err := inCeilingOwnedChannelsTx(ctx, tx, agentID, withoutSuspended(m, suspended))
	if err != nil {
		return false, err
	}
	return slices.Contains(owned, channelID), nil
}

// agentJoinCeilingTx is the per-channel row of channels.join_public's
// ceiling, at the join: the sponsor could self-join channelID now. An
// eligible sponsor is a non-guest human, so this asks only that the sponsor
// is not banned from the channel; the channel's own rules (public, not
// archived, the agent not banned) are the join's, asked of the agent as of
// anyone. An owner sponsor has no ceiling.
func agentJoinCeilingTx(ctx context.Context, tx execer, sp ceilingSponsor, channelID int64) (bool, error) {
	if sp.unbounded() {
		return true, nil
	}
	if !sp.found || !sp.eligible {
		return false, nil
	}
	banned, err := channelBannedTx(ctx, tx, channelID, sp.id)
	if err != nil {
		return false, err
	}
	return !banned, nil
}

// agentMadeMembershipTx reports whether agentID's membership of channelID was
// made by the agent itself (added_by is the agent: a self-join, or the
// creator's row of a channel it created), and whether the channel is one it
// created.
func agentMadeMembershipTx(ctx context.Context, tx execer, channelID, agentID int64) (made, owned bool, err error) {
	var addedBy sql.NullInt64
	switch err := tx.QueryRowContext(ctx,
		"SELECT added_by FROM channel_members WHERE channel_id = ? AND principal_id = ?", channelID, agentID).Scan(&addedBy); {
	case errors.Is(err, sql.ErrNoRows):
		return false, false, nil
	case err != nil:
		return false, false, fmt.Errorf("store: read who added %d to channel %d: %w", agentID, channelID, err)
	}
	if err := tx.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM agent_owned_channels WHERE channel_id = ? AND agent_id = ?)", channelID, agentID).Scan(&owned); err != nil {
		return false, false, fmt.Errorf("store: read the creator of channel %d: %w", channelID, err)
	}
	return addedBy.Valid && addedBy.Int64 == agentID, owned, nil
}

// AddAgentToOwnedChannel is an agent adding another agent to a channel it
// created (PUT /v1/channels/{channel}/members/{principal_id} with an agent's
// credential; ADR-010 amendment item 7, "it may add only agents that have
// the same sponsor"). In one IMMEDIATE transaction:
//
//  1. agentID holds channels.create_owned within the ceiling
//     (agentMemberGrantTx: ErrAgentGrantMissing, ErrAgentOverCeiling,
//     ErrAgentMayNotAct).
//  2. channelID is one it created and is a live member of: ErrNotFound when
//     it is not in the channel (the uniform answer for one it may not see),
//     ErrManagerRefused when it is in it but did not create it.
//  3. Its sponsor holds the create permission of the channel's visibility
//     now (ErrAgentOverCeiling), and the channel is not archived.
//  4. targetID is an enabled, listed agent other than agentID with the same
//     sponsor, and is not banned from the channel: ErrNotAddable for every
//     other target, a person included, without telling which.
//
// The member is added with can_decide = 0 and manages = 0, its via decided as
// any add's (an agent never adds by the channel's own rules, so
// operator_standing), audited member_added with the agent as actor. The new
// member reads and posts there only by its own manifest's channel grant,
// held to its own ceiling: the implicit grant is the creator's alone. It
// returns added = false, writing nothing, for a target already in the
// channel.
func (s *Store) AddAgentToOwnedChannel(ctx context.Context, channelID, agentID, targetID int64, now time.Time) (added bool, err error) {
	now = now.Truncate(time.Millisecond)
	actor := principalActor(agentID)
	err = s.withImmediateTx(ctx, func(tx execer) error {
		added = false
		sp, err := agentMemberGrantTx(ctx, tx, agentID, schema.CapabilityChannelsCreateOwned)
		if err != nil {
			return err
		}
		in, err := isChannelMemberTx(ctx, tx, channelID, agentID)
		if err != nil {
			return err
		}
		if !in {
			return fmt.Errorf("store: channel %d: %w", channelID, ErrNotFound)
		}
		var visibility string
		switch err := tx.QueryRowContext(ctx,
			`SELECT c.visibility FROM agent_owned_channels o JOIN channels c ON c.id = o.channel_id
			 WHERE o.channel_id = ? AND o.agent_id = ?`, channelID, agentID).Scan(&visibility); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrManagerRefused
		case err != nil:
			return fmt.Errorf("store: read agent %d's channel %d: %w", agentID, channelID, err)
		}
		ok, err := ownedChannelWithinCeilingTx(ctx, tx, sp, schema.ChannelVisibility(visibility))
		if err != nil {
			return err
		}
		if !ok {
			return ErrAgentOverCeiling
		}
		if err := channelNotArchivedTx(ctx, tx, channelID); err != nil {
			return err
		}
		// Both reads run whatever the first answers, so a person, a ghost
		// id and another sponsor's agent cost the same (the timing rule of
		// checkManagerAddTargetTx).
		target, found, err := queryPrincipal(ctx, tx, targetID)
		if err != nil {
			return err
		}
		targetSponsor, _, sponsored, err := agentSponsorTx(ctx, tx, targetID)
		if err != nil {
			return err
		}
		addable := found && target.Kind == PrincipalAgent && target.DisabledAt == nil && target.HiddenAt == nil &&
			targetID != agentID && sponsored && targetSponsor == sp.id
		if !addable {
			return ErrNotAddable
		}
		if err := refuseBannedTx(ctx, tx, channelID, targetID); err != nil {
			return err
		}
		via, err := membershipViaTx(ctx, tx, pathAdd, channelID, agentID)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx,
			`INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, can_decide, manages, via) VALUES (?, ?, ?, ?, 0, 0, ?)
			 ON CONFLICT (channel_id, principal_id) DO NOTHING`,
			channelID, targetID, agentID, now.UnixMilli(), string(via))
		if err != nil {
			return fmt.Errorf("store: add agent %d to channel %d: %w", targetID, channelID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("store: add agent %d to channel %d: %w", targetID, channelID, err)
		}
		if n == 0 {
			return nil
		}
		added = true
		return appendAuditEventTx(ctx, tx, actor, AuditMemberAdded, channelSubject(channelID), memberDetail(targetID)+" can_decide=0", now)
	})
	if err != nil {
		return false, err
	}
	return added, nil
}

// ChannelCreatorAgent reports the agent that created channelID (its row of
// agent_owned_channels), if an agent did: the server checks that agent's
// subscriptions again after the channel's visibility changes.
func (s *Store) ChannelCreatorAgent(ctx context.Context, channelID int64) (agentID int64, found bool, err error) {
	switch err := s.db.QueryRowContext(ctx, "SELECT agent_id FROM agent_owned_channels WHERE channel_id = ?", channelID).Scan(&agentID); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("store: read the agent that created channel %d: %w", channelID, err)
	}
	return agentID, true, nil
}

// AgentOwnsChannel reports whether agentID created channelID (the row of
// agent_owned_channels), for the server's answers and the tests.
func (s *Store) AgentOwnsChannel(ctx context.Context, channelID, agentID int64) (bool, error) {
	var owned bool
	if err := s.db.QueryRowContext(ctx,
		"SELECT EXISTS (SELECT 1 FROM agent_owned_channels WHERE channel_id = ? AND agent_id = ?)", channelID, agentID).Scan(&owned); err != nil {
		return false, fmt.Errorf("store: read the creator of channel %d: %w", channelID, err)
	}
	return owned, nil
}
