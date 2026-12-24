package schema

import (
	"fmt"
	"strings"
)

// Account notices (issue #2042, child of #2013; Nick's decision B of
// 2026-11-19). A notice is something the server tells a member about their
// own account the next time they sign in with a sign-in of their own. The
// first kind says a password was set or reset through a link
// another principal made: act_as_members lets an operator make an
// enrolment or reset link for a member, and whoever opens it chooses the
// password, so the member is told, with the name of the principal who made
// the link and when it was used. A notice never names anyone but that
// principal and carries nothing about other members; the agent notices name
// the agent they are about instead (AgentName), to the owners and to that
// agent's sponsor. The shapes are additive REST bodies with no schema-name
// field, versioned by the V1 type suffix, as the sign-in link shapes are.

// ErrorCodeNoticeNotFound (HTTP 404): DELETE /v1/notices/mine/{id} named no
// notice of the caller's. Another member's notice, an id never issued and a
// caller who may not read notices all get it, so it says nothing of whether
// the id exists.
const ErrorCodeNoticeNotFound = "notice_not_found"

// AccountNoticeKind is what an account notice says. Clients show a kind
// they do not know by its name rather than refusing the list.
type AccountNoticeKind string

const (
	// AccountNoticeKindPasswordSetByLink: the member's password was set or
	// reset through an enrolment or reset link made by another principal
	// (ByName). The audit log records it too (password_set, password_reset).
	AccountNoticeKindPasswordSetByLink AccountNoticeKind = "password_set_by_link"
	// AccountNoticeKindOperatorSignInKept: a kept operator sign-in was made
	// for DeviceName after password and TOTP verification.
	AccountNoticeKindOperatorSignInKept AccountNoticeKind = "operator_sign_in_kept"

	// AccountNoticeKindRecoveryRequested alerts an operator to the queue.
	// ByName is empty. The request details are on the protected queue.
	AccountNoticeKindRecoveryRequested AccountNoticeKind = "recovery_requested"

	// AccountNoticeKindPasswordResetWithRecoveryCode records self-service recovery.
	AccountNoticeKindPasswordResetWithRecoveryCode AccountNoticeKind = "password_reset_with_recovery_code"

	// The three agent notices (Permissions V2 B5, issue #3146;
	// docs/design/permissions-v2/03-design.md §5.3 items 1 and 2). Like a
	// recovery request's, each alerts someone to a thing that waits for
	// them, and no principal made it: ByName is empty, and so is DeviceName.
	// AgentName says which agent. Why is on the surfaces that person already
	// reads: the principal list, the agent's manifest answer and the audit
	// log.

	// AccountNoticeKindAgentPausedSponsorLost tells an owner that an agent
	// was paused (disabled) because its sponsor was disabled, removed or
	// demoted: the owner reassigns the agent or retires it. Written to
	// every enabled owner. The audit log records the pause under the same
	// name (AuditActionAgentPausedSponsorLost).
	AccountNoticeKindAgentPausedSponsorLost AccountNoticeKind = "agent_paused_sponsor_lost"
	// AccountNoticeKindAgentGrantsOverCeiling tells every enabled owner,
	// and the agent's sponsor, that some of an agent's grants are above the
	// sponsor's ceiling and are suspended (SuspendedGrantV1). The agent is
	// not paused: its other grants keep working.
	AccountNoticeKindAgentGrantsOverCeiling AccountNoticeKind = "agent_grants_over_ceiling"
	// AccountNoticeKindAgentSponsorReassigned tells every enabled owner that
	// the upgrade moved an agent to another sponsor, an owner, because the
	// agent's grants were already above the ceiling of the sponsor the
	// backfill gave it (issue #3150, decision D-B5-2). The upgrade suspends
	// no grant and pauses no agent, so the notice is how the owners learn of
	// the move. One notice for each agent moved, naming it (AgentName). The
	// audit log records each move under the same name
	// (AuditActionAgentSponsorReassigned).
	AccountNoticeKindAgentSponsorReassigned AccountNoticeKind = "agent_sponsor_reassigned"

	// AccountNoticeKindPasskeyAdded: a passkey was registered on the
	// account (ADR-025 decision 5, docs/design/passkeys.md §7.1).
	// DeviceName is the passkey's label and ByName the label of the
	// sign-in it was added from (empty when that sign-in had none).
	AccountNoticeKindPasskeyAdded AccountNoticeKind = "passkey_added"
	// AccountNoticeKindPasskeyRemoved: a passkey of the account was removed
	// (by its holder, by an operator or owner, by a password change, a
	// sign-out everywhere, a reset, a promotion, a host recovery, a
	// two-factor removal or a restore). DeviceName is the passkey's label;
	// ByName names the principal who removed it when that was someone else,
	// and is empty otherwise. A two-factor removal and a restore leave one
	// notice per holder, whose DeviceName is empty when it stands for
	// several passkeys.
	AccountNoticeKindPasskeyRemoved AccountNoticeKind = "passkey_removed"

	// AccountNoticeKindTwoFactorRemoved: the operator removed their own
	// authenticator (POST /v1/totp/remove; ADR-012 amendment "Two-factor is
	// each operator's choice", item 4), which ended every other sign-in.
	// ByName is empty. Additive.
	AccountNoticeKindTwoFactorRemoved AccountNoticeKind = "two_factor_removed"

	// AccountNoticeKindTwoFactorEnrolled: the operator enrolled an
	// authenticator from a sign-in session (POST /v1/totp/confirm with the
	// password; ADR-012 amendment "Operators sign in like members", item
	// 3), which ended every other sign-in. ByName is empty. Additive.
	AccountNoticeKindTwoFactorEnrolled AccountNoticeKind = "two_factor_enrolled"

	// AccountNoticeKindOperatorJoinedByStanding (Permissions V2 B6c, issue
	// #3158; ADR-014 amendment of 2026-12-19, B6-G;
	// docs/design/permissions-v2/03-design.md §3.7) tells a manager of a
	// private channel that a membership of it was written on operator
	// standing (manage_channels), not by the channel's own manager: an
	// operator, an owner or a granted agent (the AI-admin door) added
	// themselves or someone else. ByName is whoever made the add,
	// MemberName who was added (the same name for a self-add), ChannelName
	// the channel, and IssuerName, when present, the principal who issued
	// the credential the add was made with (an act-as credential). It goes
	// to every enabled manager of the channel other than the actor and the
	// person added; a channel with none sends it to every enabled owner
	// other than the actor. The audit log records the same add under
	// AuditActionChannelJoinedByOperatorStanding. Additive.
	AccountNoticeKindOperatorJoinedByStanding AccountNoticeKind = "operator_joined_by_standing"

	// AccountNoticeKindOperatorGrantedManagesByStanding (Permissions V2 B6c
	// follow-up, issue #3208; ADR-014 amendment of 2026-12-19, B6-G) tells a
	// manager of a private channel that an existing member of it was made a
	// manager on operator standing (manage_channels), not by the channel's
	// own manager. ByName is whoever made the grant, MemberName the member
	// made a manager, ChannelName the channel, and IssuerName, when present,
	// the principal who issued the credential the grant was made with (an
	// act-as credential). It goes to the same recipients as
	// AccountNoticeKindOperatorJoinedByStanding: every enabled manager of the
	// channel other than the actor and the member granted, or, with none,
	// every enabled owner other than the actor. The audit log records the
	// grant under AuditActionChannelManagesGrantedByOperatorStanding.
	// Additive.
	AccountNoticeKindOperatorGrantedManagesByStanding AccountNoticeKind = "operator_granted_manages_by_standing"
)

// AuditActionChannelJoinedByOperatorStanding (issue #3158) records a
// membership of a private channel written on operator standing, beside the
// add's own member_added row, so a permission audit view can filter it:
// actor the principal who made the add, subject the channel
// (channel:<id>), detail "principal=<added id> standing=operator_standing",
// then " issuer=<id>" when the add was made with a credential another
// principal issued (0 when that issuer is not on record).
const AuditActionChannelJoinedByOperatorStanding = "channel_joined_by_operator_standing"

// AuditActionChannelManagesGrantedByOperatorStanding (issue #3208) records a
// manager grant on an existing member of a private channel made on operator
// standing, beside the grant's own member_manage_granted row: actor the
// principal who made the grant, subject the channel (channel:<id>), detail
// "principal=<granted id> standing=operator_standing", then " issuer=<id>"
// when the grant was made with a credential another principal issued (0
// when that issuer is not on record).
const AuditActionChannelManagesGrantedByOperatorStanding = "channel_manages_granted_by_operator_standing"

// Valid reports whether k is a recognized kind.
func (k AccountNoticeKind) Valid() bool {
	switch k {
	case AccountNoticeKindPasswordSetByLink, AccountNoticeKindOperatorSignInKept, AccountNoticeKindRecoveryRequested, AccountNoticeKindPasswordResetWithRecoveryCode,
		AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling, AccountNoticeKindAgentSponsorReassigned,
		AccountNoticeKindPasskeyAdded, AccountNoticeKindPasskeyRemoved,
		AccountNoticeKindTwoFactorRemoved, AccountNoticeKindTwoFactorEnrolled, AccountNoticeKindOperatorJoinedByStanding,
		AccountNoticeKindOperatorGrantedManagesByStanding:
		return true
	default:
		return false
	}
}

// aboutAgent reports whether k is one of the agent notices, the kinds that
// may name an agent (AccountNoticeV1.AgentName) and name nobody else. It
// lists them, so a kind added later carries no agent's name until it is
// listed here.
func (k AccountNoticeKind) aboutAgent() bool {
	switch k {
	case AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling, AccountNoticeKindAgentSponsorReassigned:
		return true
	default:
		return false
	}
}

// aboutChannel reports whether k is a notice about a channel's membership,
// the kinds that may name a channel, the member added or granted and a
// credential's issuer (ChannelName, MemberName, IssuerName). It lists them,
// so a kind added later names no channel until it is listed here.
func (k AccountNoticeKind) aboutChannel() bool {
	return k == AccountNoticeKindOperatorJoinedByStanding || k == AccountNoticeKindOperatorGrantedManagesByStanding
}

// AccountNoticeV1 is one notice of the caller's own. ID is what
// DELETE /v1/notices/mine/{id} dismisses. ByName is the name the principal
// who made the link had when the notice was written (empty for a recovery
// request notice and for the three agent notices). At is when the password
// was set, the kept sign-in was made, the recovery request arrived, the agent
// was paused, its grants went over the ceiling or it was moved to another
// sponsor. DeviceName is present for a kept sign-in notice, and is the
// passkey's label on a passkey notice.
//
// AgentName is the name the agent had when the notice was written, as ByName
// is the name the link's maker had: a later rename does not change it. The
// server fills it on the three agent notices
// (AccountNoticeKindAgentPausedSponsorLost,
// AccountNoticeKindAgentGrantsOverCeiling and
// AccountNoticeKindAgentSponsorReassigned), each of which is about one
// agent, and on no other kind: Validate refuses it anywhere else. It is a
// name to show, not a reference: the notice carries no id. Those notices go
// to the enabled owners, and the ceiling's to the agent's own sponsor as
// well. Each of them can name the agent already, so the field tells nobody
// of an agent they could not see. The field is optional on the wire: a
// client shows an agent notice that has none by its kind alone and does not
// refuse it. Additive.
type AccountNoticeV1 struct {
	ID         int64             `json:"id"`
	Kind       AccountNoticeKind `json:"kind"`
	ByName     string            `json:"by_name"`
	At         Timestamp         `json:"at"`
	DeviceName string            `json:"device_name,omitempty"`
	AgentName  string            `json:"agent_name,omitempty"`
	// ChannelName, MemberName and IssuerName are carried by the channel
	// membership notices (AccountNoticeKindOperatorJoinedByStanding and
	// AccountNoticeKindOperatorGrantedManagesByStanding) alone, each the
	// name it had when the notice was written: the channel, the person added
	// or made a manager, and the issuer of an act-as credential the write
	// was made with (absent for a credential of the actor's own). The notice goes
	// only to the channel's managers, or to the owners, each of whom can
	// already see the channel and its members. Optional on the wire.
	// Additive (issue #3158).
	ChannelName string `json:"channel_name,omitempty"`
	MemberName  string `json:"member_name,omitempty"`
	IssuerName  string `json:"issuer_name,omitempty"`
}

// Validate reports whether the notice is well-formed: a positive id, a known
// kind, and names only where the kind has them. An agent's name is carried by
// the agent notices alone, so no other kind can be made to name an agent to
// whoever it is written for. An agent notice names its agent and nobody
// else: its by_name and device_name are empty, since no principal made it
// and no device is in it.
func (n AccountNoticeV1) Validate() error {
	if n.ID <= 0 {
		return fmt.Errorf("schema: account notice id must be positive")
	}
	if !n.Kind.Valid() {
		return fmt.Errorf("schema: account notice kind must be one of: %s", strings.Join(Vocabularies["AccountNoticeKind"], ", "))
	}
	switch {
	case !n.Kind.aboutAgent() && n.AgentName != "":
		return fmt.Errorf("schema: account notice %d of kind %q must not carry agent_name: only an agent notice names an agent", n.ID, n.Kind)
	case n.Kind.aboutAgent() && n.ByName != "":
		return fmt.Errorf("schema: account notice %d of kind %q must not carry by_name: an agent notice names its agent alone", n.ID, n.Kind)
	case n.Kind.aboutAgent() && n.DeviceName != "":
		return fmt.Errorf("schema: account notice %d of kind %q must not carry device_name: an agent notice names its agent alone", n.ID, n.Kind)
	case !n.Kind.aboutChannel() && (n.ChannelName != "" || n.MemberName != "" || n.IssuerName != ""):
		return fmt.Errorf("schema: account notice %d of kind %q must not carry channel_name, member_name or issuer_name: only a channel membership notice names them", n.ID, n.Kind)
	case n.Kind.aboutChannel() && n.DeviceName != "":
		return fmt.Errorf("schema: account notice %d of kind %q must not carry device_name", n.ID, n.Kind)
	}
	return nil
}

// ListAccountNoticesResponseV1 is the response to GET /v1/notices/mine: the
// caller's own notices that they have not dismissed, newest first. Another
// member's notices are never in it, and a sign-in that someone else made for
// the caller (an operator's credential or link) gets an empty list.
// Producers must send an empty slice, not nil.
type ListAccountNoticesResponseV1 struct {
	Notices []AccountNoticeV1 `json:"notices"`
}
