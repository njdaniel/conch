package schema

import (
	"errors"
	"fmt"
)

// Agent sponsors and the grant ceiling (Permissions V2 B5, issue #3146;
// docs/design/permissions-v2/03-design.md §5.0 and §5.3, and
// 04-multi-community.md §5.3). Every agent has one human sponsor, the person
// accountable for it, and an agent's grants never exceed what its sponsor
// could do now. A grant above that ceiling is suspended on its own, and the
// agent keeps the rest; an agent whose sponsor is lost is paused, which is
// the existing disable.
//
// This file holds the phase's shared contracts, which land before the
// behaviour that fills them: the reassignment body and its answer, the
// suspended-grant entry of the manifest answers, and the error codes, audit
// actions and denial reason the later issues write. The sponsor itself is
// carried by PrincipalAdminV1.SponsorID and, on an agent's audit rows, by
// AuditEventV1.Sponsor; the provenance of a membership, which the ceiling
// reads, is ChannelMembershipVia. All of it is additive: REST bodies with no
// schema-name field, versioned by the V1 type suffix, and optional fields on
// published shapes.

// Error codes of sponsors and the grant ceiling (ErrorV0.Code).
const (
	// ErrorCodeSponsorNotEligible (HTTP 409): the principal named as an
	// agent's sponsor may not be one. A sponsor is an enabled, non-guest
	// human principal of this server who is an owner or an operator now.
	// The answer is the same whichever of those fails, so it says no more
	// than "not this one". A sponsor_id that names no principal answers
	// exactly this, status, code and message, and so does one that names a
	// break-glass principal, which is never a sponsor: neither can be told
	// from an ordinary principal who may not sponsor, so the answer shows
	// neither which ids exist nor which principal is the instance layer's.
	// It is also the answer to enabling a paused agent whose own sponsor is
	// no longer eligible: an owner reassigns the agent first. Nothing was
	// written.
	ErrorCodeSponsorNotEligible = "sponsor_not_eligible"
	// ErrorCodeDelegationExceedsSponsor (HTTP 409): a manifest write asks
	// for more than the agent's sponsor may delegate (design §5.3 item 5):
	// a channel grant where the sponsor is not a member by an ordinary path
	// (ChannelMembershipVia.Ordinary), or a grant for something the sponsor
	// does not hold now. Nothing was written.
	//
	// It is answered only to a writer who may widen this agent's manifest:
	// an owner, or the agent's own sponsor. Anyone else who asks for more is
	// refused first, with the existing 403 forbidden, before the ceiling is
	// read, so the code never tells a third party what a sponsor holds or
	// which channels they are in. To those two it is refused whoever
	// writes, an owner included: the ceiling bounds what may be asked of
	// this agent, not who may ask.
	//
	// The message names the grant as the writer gave it and gives no
	// reason: not whether the sponsor is outside the channel, is in it by a
	// path that does not count, or lacks a permission. A channel id that
	// names no channel answers exactly as one the sponsor is not in, so the
	// answer does not show which channels exist.
	ErrorCodeDelegationExceedsSponsor = "delegation_exceeds_sponsor"
)

// Audit actions of sponsors and the grant ceiling (AuditEventV1.Action). In
// each the subject is the agent, except the backfill's, which covers every
// agent at once. None is an agent's own act: the sponsor each concerns is in
// its detail, not in AuditEventV1.Sponsor.
const (
	// AuditActionAgentSponsorSet: an agent was given its sponsor when the
	// agent was made. Detail names the sponsor.
	AuditActionAgentSponsorSet = "agent_sponsor_set"
	// AuditActionAgentSponsorReassigned: an agent was moved to another
	// sponsor, which only an owner does. Detail names the sponsor before and
	// after. The upgrade that moves an agent whose grants are over its
	// backfilled sponsor's ceiling to an owner writes it too, and says so in
	// the detail; the owners are then told by a notice of the same name
	// (AccountNoticeKindAgentSponsorReassigned).
	AuditActionAgentSponsorReassigned = "agent_sponsor_reassigned"
	// AuditActionAgentSponsorsBackfilled is written once, by the migration
	// that gives every existing agent a sponsor. Detail lists each agent
	// with the sponsor it got. No agent gains or loses a grant by it, and
	// none is paused.
	AuditActionAgentSponsorsBackfilled = "agent_sponsors_backfilled"
	// AuditActionAgentPausedSponsorLost: an agent was paused (disabled)
	// because its sponsor was disabled, removed or demoted, in the
	// transaction of that change. Detail names the sponsor and the cause.
	// Owners are told by a notice of the same name
	// (AccountNoticeKindAgentPausedSponsorLost).
	AuditActionAgentPausedSponsorLost = "agent_paused_sponsor_lost"
	// AuditActionAgentGrantSuspended: one of an agent's grants went above
	// its sponsor's ceiling and is suspended on its own. Detail names the
	// grant and the reason (SuspendedGrantReason).
	AuditActionAgentGrantSuspended = "agent_grant_suspended"
	// AuditActionAgentGrantRestored: a suspended grant is within the ceiling
	// again and works. Detail names the grant.
	AuditActionAgentGrantRestored = "agent_grant_restored"
)

// AccessDeniedReasonSponsorCeiling is the reason an access_denied audit row
// gives when an agent's act is refused at use by its sponsor's ceiling: the
// sponsor is no longer eligible, or no longer holds what the grant being
// used needs (design §5.3 item 2: the ceiling is held "again at use", inside
// the act's transaction). The row's detail carries it as
// reason=sponsor_ceiling, where the server's own reasons go
// (capability_not_granted, not_a_member and the rest). Those are the
// server's alone; this one is declared here because two packages write it,
// the server's agent check and the store's permission check, and they must
// spell it alike.
const AccessDeniedReasonSponsorCeiling = "sponsor_ceiling"

// PutAgentSponsorRequestV1 is the body of PUT /v1/principals/{id}/sponsor: an
// owner moves the agent {id} to another sponsor. Only an owner may, with
// recent authentication; an operator, a member, an agent and the sponsor
// itself are refused. SponsorID names the new sponsor, who must be eligible
// (ErrorCodeSponsorNotEligible). There is no body that clears a sponsor: an
// agent always has one. The answer is PutAgentSponsorResponseV1.
type PutAgentSponsorRequestV1 struct {
	SponsorID int64 `json:"sponsor_id"`
}

// Validate reports whether the request names a principal: a positive id.
// Whether that principal may sponsor is for the store to decide, inside the
// write.
func (r PutAgentSponsorRequestV1) Validate() error {
	if r.SponsorID <= 0 {
		return fmt.Errorf("schema: sponsor_id must be a positive principal id, got %d", r.SponsorID)
	}
	return nil
}

// PutAgentSponsorResponseV1 is the answer to PUT /v1/principals/{id}/sponsor:
// the agent as it now is, with the sponsor it was moved to in
// Principal.SponsorID. It is the operator's record of the agent and nothing
// more, as HidePrincipalResponseV1 answers a hide, so the owner who made the
// change reads back what the principal list will show, including whether the
// agent is still paused (DisabledAt).
type PutAgentSponsorResponseV1 struct {
	Principal PrincipalAdminV1 `json:"principal"`
}

// SuspendedGrantReason is why one of an agent's grants is suspended: what
// its sponsor lacks now. Closed and client-tolerant: the server writes
// exactly these values, and a client shows one it does not know by its name.
type SuspendedGrantReason string

const (
	// SuspendedGrantSponsorLacksPermission: the sponsor does not hold now
	// what the grant needs of a person: a permission, or the right to do
	// the same act in that channel. It is the one reason a permission's
	// entry gives: the sponsor does not hold that permission.
	SuspendedGrantSponsorLacksPermission SuspendedGrantReason = "sponsor_lacks_permission"
	// SuspendedGrantSponsorNotMember: a channel grant, and the sponsor is
	// not a member of that channel now.
	SuspendedGrantSponsorNotMember SuspendedGrantReason = "sponsor_not_member"
	// SuspendedGrantSponsorMembershipByOperatorStanding: a channel grant,
	// and the sponsor is in that channel only by operator standing
	// (ChannelMembershipViaOperatorStanding), which never counts toward a
	// ceiling.
	SuspendedGrantSponsorMembershipByOperatorStanding SuspendedGrantReason = "sponsor_membership_by_operator_standing"

	// The voice reasons (Permissions V2 B4, issue #3240; design §5.3 item
	// 1, "Voice and media no wider than the sponsor's own"). Each names the
	// media permission the sponsor does not hold now, so the owner's list
	// says which, where sponsor_lacks_permission would not. They are given
	// only on a voice grant's entry, never on a permission's.

	// SuspendedGrantSponsorLacksUseVoice: the sponsor does not hold
	// use_voice now. Given on the capability voice.join, or on a channel's
	// voice_listen or voice_talk; the agent cannot use voice there at all.
	SuspendedGrantSponsorLacksUseVoice SuspendedGrantReason = "sponsor_lacks_use_voice"
	// SuspendedGrantSponsorLacksUseCamera: the sponsor does not hold
	// use_camera now. Given on a channel's voice_talk only, and it suspends
	// only the camera that grant would let the agent publish: its
	// microphone, and its screen share where that is not suspended too,
	// keep working.
	SuspendedGrantSponsorLacksUseCamera SuspendedGrantReason = "sponsor_lacks_use_camera"
	// SuspendedGrantSponsorLacksShareScreen: the sponsor does not hold
	// share_screen now. Given on a channel's voice_talk only, and it
	// suspends only the screen share (with its audio) that grant would let
	// the agent publish, as sponsor_lacks_use_camera does for the camera.
	SuspendedGrantSponsorLacksShareScreen SuspendedGrantReason = "sponsor_lacks_share_screen"
)

// Valid reports whether r is a recognized reason.
func (r SuspendedGrantReason) Valid() bool {
	switch r {
	case SuspendedGrantSponsorLacksPermission, SuspendedGrantSponsorNotMember,
		SuspendedGrantSponsorMembershipByOperatorStanding,
		SuspendedGrantSponsorLacksUseVoice, SuspendedGrantSponsorLacksUseCamera, SuspendedGrantSponsorLacksShareScreen:
		return true
	default:
		return false
	}
}

// SuspendedGrantV1 is one grant of an agent's manifest that its sponsor's
// ceiling suspends now, and why (design §5.3 item 2). The manifest still
// lists the grant and the agent cannot use it; every other grant of the
// agent keeps working. It works again, with no write, once the sponsor holds
// what it needs, and it is gone for good when a narrowing write drops the
// grant. The manifest answers carry the list
// (GetAgentManifestResponseV1.Suspended), which says who is shown it.
//
// An entry names exactly one grant, in one of three forms:
//   - a capability: Capability alone;
//   - a channel grant: ChannelID and ChannelPermission together, one
//     permission in one channel. A channel with two suspended permissions has
//     two entries;
//   - a permission: Permission alone, one of the manifest's Permissions (the
//     operator permissions an AI administrator holds), which the sponsor does
//     not hold now. Two suspended permissions are two entries.
//
// A later server may name a kind of grant this version does not know. A
// reader that finds none of these forms in an entry shows the entry by its
// reason; it does not refuse the answer. Validate is the producer's check,
// not a reader's.
type SuspendedGrantV1 struct {
	// Capability is the suspended capability. Omitted on the other forms'
	// entries.
	Capability Capability `json:"capability,omitempty"`
	// ChannelID and ChannelPermission name a suspended channel grant. Both
	// are omitted on the other forms' entries.
	ChannelID         int64             `json:"channel_id,omitempty"`
	ChannelPermission ChannelPermission `json:"channel_permission,omitempty"`
	// Permission is the suspended permission, a name of the closed catalog
	// (Permissions) that the manifest's Permissions lists. Omitted on the
	// other forms' entries. It is not a channel permission: one of those is
	// named by ChannelPermission, with its channel.
	Permission Permission `json:"permission,omitempty"`
	// Reason is why the ceiling suspends the grant.
	Reason SuspendedGrantReason `json:"reason"`
}

// Validate reports whether the entry is one a server may send: exactly one
// form, a known capability, channel permission or catalog permission, a
// positive channel, and a known reason. The two membership reasons are about
// a channel, so they are refused on a capability's entry and on a
// permission's. The voice reasons are about a voice grant: sponsor_lacks_use_voice
// is given on voice.join, voice_listen or voice_talk, and the camera and
// screen-share reasons on voice_talk only, since only it publishes.
func (g SuspendedGrantV1) Validate() error {
	channel := g.ChannelID != 0 || g.ChannelPermission != ""
	forms := 0
	for _, named := range []bool{g.Capability != "", channel, g.Permission != ""} {
		if named {
			forms++
		}
	}
	switch {
	case forms > 1:
		return errors.New("schema: suspended grant names more than one of a capability, a channel grant and a permission; an entry names one grant")
	case forms == 0:
		return errors.New("schema: suspended grant names nothing: give a capability, a channel_id with a channel_permission, or a permission")
	case g.Capability != "" && !g.Capability.Valid():
		return fmt.Errorf("schema: suspended grant capability %q is not a known capability", g.Capability)
	case channel && g.ChannelID <= 0:
		return fmt.Errorf("schema: suspended grant channel_id must be positive, got %d", g.ChannelID)
	case channel && g.ChannelPermission == "":
		return fmt.Errorf("schema: suspended grant for channel %d names no channel_permission", g.ChannelID)
	case channel && !g.ChannelPermission.Valid():
		return fmt.Errorf("schema: suspended grant channel_permission %q is not one of %s", g.ChannelPermission, channelPermissionNames())
	case g.Permission != "" && !g.Permission.Valid():
		return fmt.Errorf("schema: suspended grant permission %q is not in the catalog", g.Permission)
	}
	if !g.Reason.Valid() {
		return fmt.Errorf("schema: suspended grant reason %q is not a known reason", g.Reason)
	}
	if !channel && (g.Reason == SuspendedGrantSponsorNotMember || g.Reason == SuspendedGrantSponsorMembershipByOperatorStanding) {
		return fmt.Errorf("schema: suspended grant reason %q is about a channel, and the entry names no channel grant", g.Reason)
	}
	voiceGrant := g.Capability == CapabilityVoiceJoin ||
		g.ChannelPermission == ChannelPermissionVoiceListen || g.ChannelPermission == ChannelPermissionVoiceTalk
	switch g.Reason {
	case SuspendedGrantSponsorLacksUseVoice:
		if !voiceGrant {
			return fmt.Errorf("schema: suspended grant reason %q is about voice, and the entry names no voice grant (voice.join, voice_listen or voice_talk)", g.Reason)
		}
	case SuspendedGrantSponsorLacksUseCamera, SuspendedGrantSponsorLacksShareScreen:
		if g.ChannelPermission != ChannelPermissionVoiceTalk {
			return fmt.Errorf("schema: suspended grant reason %q is about publishing, and the entry names no voice_talk channel grant", g.Reason)
		}
	}
	return nil
}
