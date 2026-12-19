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
// principal and carries nothing about other members; the two agent notices
// also name the agent they are about (AgentName), to the owners and to that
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

	// The two agent notices (Permissions V2 B5, issue #3146;
	// docs/design/permissions-v2/03-design.md §5.3 items 1 and 2). Like a
	// recovery request's, each alerts someone to a thing that waits for
	// them, and no principal made it: ByName is empty. AgentName says which
	// agent. Why is on the surfaces that person already reads: the principal
	// list, the agent's manifest answer and the audit log.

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
)

// Valid reports whether k is a recognized kind.
func (k AccountNoticeKind) Valid() bool {
	switch k {
	case AccountNoticeKindPasswordSetByLink, AccountNoticeKindOperatorSignInKept, AccountNoticeKindRecoveryRequested, AccountNoticeKindPasswordResetWithRecoveryCode,
		AccountNoticeKindAgentPausedSponsorLost, AccountNoticeKindAgentGrantsOverCeiling:
		return true
	default:
		return false
	}
}

// AccountNoticeV1 is one notice of the caller's own. ID is what
// DELETE /v1/notices/mine/{id} dismisses. ByName is the name the principal
// who made the link had when the notice was written (empty for a recovery
// request notice and for the two agent notices). At is when the password was
// set, the kept sign-in was made, the recovery request arrived, the agent was
// paused or its grants went over the ceiling. DeviceName is present for a
// kept sign-in notice.
//
// AgentName is the name the agent had when the notice was written, as ByName
// is the name the link's maker had: a later rename does not change it. The
// server fills it on the two agent notices
// (AccountNoticeKindAgentPausedSponsorLost and
// AccountNoticeKindAgentGrantsOverCeiling) when the notice is about one
// agent, and on no other kind. It is a name to show, not a reference: the
// notice carries no id. Those notices go to the enabled owners and to the
// agent's own sponsor, who can each name the agent already, so the field
// tells nobody of an agent they could not see. The field is optional on the
// wire: a client shows an agent notice that has none by its kind alone and
// does not refuse it. A notice that covers several agents at once, if a
// server writes one, reads that way: it names none. Additive.
type AccountNoticeV1 struct {
	ID         int64             `json:"id"`
	Kind       AccountNoticeKind `json:"kind"`
	ByName     string            `json:"by_name"`
	At         Timestamp         `json:"at"`
	DeviceName string            `json:"device_name,omitempty"`
	AgentName  string            `json:"agent_name,omitempty"`
}

// Validate reports whether the notice is well-formed.
func (n AccountNoticeV1) Validate() error {
	if n.ID <= 0 {
		return fmt.Errorf("schema: account notice id must be positive")
	}
	if !n.Kind.Valid() {
		return fmt.Errorf("schema: account notice kind must be one of: %s", strings.Join(Vocabularies["AccountNoticeKind"], ", "))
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
