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
// principal and carries nothing about other members. The shapes are
// additive REST bodies with no schema-name field, versioned by the V1 type
// suffix, as the sign-in link shapes are.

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
)

// Valid reports whether k is a recognized kind.
func (k AccountNoticeKind) Valid() bool {
	switch k {
	case AccountNoticeKindPasswordSetByLink, AccountNoticeKindOperatorSignInKept, AccountNoticeKindRecoveryRequested, AccountNoticeKindPasswordResetWithRecoveryCode,
		AccountNoticeKindPasskeyAdded, AccountNoticeKindPasskeyRemoved,
		AccountNoticeKindTwoFactorRemoved, AccountNoticeKindTwoFactorEnrolled:
		return true
	default:
		return false
	}
}

// AccountNoticeV1 is one notice of the caller's own. ID is what
// DELETE /v1/notices/mine/{id} dismisses. ByName is the name the principal
// who made the link had when the notice was written (empty for a recovery
// request notice). At is when the password was set, the kept sign-in was
// made or the recovery request arrived. DeviceName is present for a kept
// sign-in notice, and is the passkey's label on a passkey notice.
type AccountNoticeV1 struct {
	ID         int64             `json:"id"`
	Kind       AccountNoticeKind `json:"kind"`
	ByName     string            `json:"by_name"`
	At         Timestamp         `json:"at"`
	DeviceName string            `json:"device_name,omitempty"`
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
