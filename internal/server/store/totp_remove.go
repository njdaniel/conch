package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Turning two-factor off (ADR-012 amendment "Two-factor is each operator's
// choice", item 4, as issue #3093 scopes it): an enrolled operator removes
// their own authenticator with the password and a current code in the
// request. It is refused where the host requires an authenticator.

// AuditTOTPRemoved is an operator removing their own authenticator: detail
// the credential that removed it and how many other sign-ins it revoked. It
// carries no secret, code, password or token.
const AuditTOTPRemoved = "totp_removed"

// removedTOTPRevokedReason is the reason of the credential_revoked rows of
// the sign-ins a removal ends.
const removedTOTPRevokedReason = "two-factor removed"

// ErrTOTPRequiredByHost is a removal on a server whose host requires an
// authenticator (CONCHD_OPERATOR_TOTP=required): the host's rule wins.
var ErrTOTPRequiredByHost = errors.New("store: this server requires an operator's second factor")

// TOTPRemoval is a removal of the caller's own authenticator: the password
// verification it rests on (verified outside the transaction, as a
// re-authentication's is), the credential the request came with, and the
// check of the current code.
type TOTPRemoval struct {
	Login        LoginIssue
	CredentialID int64
	Check        TOTPCheck
	// RPID is the passkey RP ID the server runs with (empty when passkeys
	// are off), which decides which passkeys are usable.
	RPID string
}

// TOTPRemoved is what a removal did: Revoked are the operator's other
// sign-ins it revoked, so the caller drops their sockets.
type TOTPRemoved struct {
	Revoked []int64
	// PasskeysRemoved are the operator's two_factor passkeys and their
	// chains, removed with the authenticator (issue #3084).
	PasskeysRemoved []int64
}

// RemoveTOTP removes the caller's own confirmed authenticator, in one
// IMMEDIATE transaction that first re-checks everything the route relied on:
//
//   - the password verification, as a sign-in's is re-checked
//     (recheckLoginTx, for an operator; ErrLoginStale if anything changed);
//   - the credential the request came with: live, the caller's, of full
//     scope (ErrLoginStale otherwise);
//   - the stored flag allows password-only (ErrTOTPRequiredByHost: a
//     required server keeps every operator's authenticator);
//   - an authenticator is confirmed (ErrTOTPNotEnrolled);
//   - check accepts a current, unused code of it, whose step is recorded
//     (ErrSecondFactorWrong otherwise, writing nothing; a nil check is
//     ErrSecondFactorRequired).
//
// Then it removes the authenticator and invalidates the recovery codes;
// revokes every other sign-in of the operator (a renewable, idle-bounded or
// kept credential, signInSessionSQL), each audited credential_revoked with
// reason "two-factor removed" and its sessions ended, while the caller's
// own stays signed in and script credentials are left as they are; clears
// the recent-auth proof of every credential of the operator; spends the
// operator's pending logins; writes the in-app notice; and audits
// totp_removed with the count revoked. A two_factor passkey was registered
// on a proof the authenticator made (ADR-025 decision 5), so every one of
// the operator's goes with it, each with its chain, revoking what it minted
// and clearing what it proved: one passkey_removed audit row with the
// count, and one notice (issue #3084). An operator who enrolled a passkey
// needs a factor whatever the setting (operatorFactorRequiredTx): when
// the TOTP and those passkeys would leave them none usable, no
// setup-registered passkey of the RP ID surviving, it is
// ErrPasskeyLastFactor and nothing changes. No authentication generation moves:
// that would end the caller's sign-in too.
func (s *Store) RemoveTOTP(ctx context.Context, actor string, in TOTPRemoval, now time.Time) (TOTPRemoved, error) {
	now = now.Truncate(time.Millisecond)
	var (
		out  TOTPRemoved
		runs []EndedRun
	)
	principalID := in.Login.PrincipalID
	err := s.withImmediateTx(ctx, func(tx execer) error {
		out, runs = TOTPRemoved{}, nil
		if _, err := recheckLoginTx(ctx, tx, in.Login, RoleOperator, now); err != nil {
			return err
		}
		cred, err := callerCredentialTx(ctx, tx, principalID, in.CredentialID, now)
		if err != nil {
			return err
		}
		if cred.scope != schema.CredentialScopeFull {
			return ErrLoginStale
		}
		if allowed, err := storedPasswordOnlyTx(ctx, tx); err != nil {
			return err
		} else if !allowed {
			return ErrTOTPRequiredByHost
		}
		if enrolled, err := totpEnrolledTx(ctx, tx, principalID); err != nil {
			return err
		} else if !enrolled {
			return ErrTOTPNotEnrolled
		}
		if in.Check == nil {
			return ErrSecondFactorRequired
		}
		if err := consumeTOTPTx(ctx, tx, principalID, in.Check); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM totp WHERE principal_id = ?", principalID); err != nil {
			return fmt.Errorf("store: remove totp: %w", err)
		}
		if err := invalidateRecoveryCodesTx(ctx, tx, principalID); err != nil {
			return err
		}
		live, roots, ids, err := twoFactorPasskeyChainTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		required, err := operatorFactorRequiredTx(ctx, tx, principalID)
		if err != nil {
			return err
		}
		if required && !usableAfter(live, ids, false, in.RPID) {
			// The transaction rolls back: the TOTP and the recovery codes
			// stay, and the step consumed stays unspent.
			return ErrPasskeyLastFactor
		}
		if err := removePasskeysSummarizedTx(ctx, tx, actor, principalID, ids, roots, PasskeyRemovedTOTP, now, &runs); err != nil {
			return err
		}
		out.PasskeysRemoved = ids
		if out.Revoked, err = revokeCredentialsWhereTx(ctx, tx, actor, principalID, in.CredentialID, signInSessionSQL,
			removedTOTPRevokedReason, SessionEndedByRevocation, now, &runs); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			clearRecentAuthSQL+" WHERE principal_id = ? AND recent_auth_until IS NOT NULL", principalID); err != nil {
			return fmt.Errorf("store: remove totp: clear proofs: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE pending_logins SET spent_at = ? WHERE principal_id = ? AND spent_at IS NULL", now.UnixMilli(), principalID); err != nil {
			return fmt.Errorf("store: remove totp: spend pending logins: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO account_notices (principal_id, kind, by_name, at) VALUES (?, ?, '', ?)",
			principalID, string(schema.AccountNoticeKindTwoFactorRemoved), now.UnixMilli()); err != nil {
			return fmt.Errorf("store: remove totp: notice: %w", err)
		}
		return appendAuditEventTx(ctx, tx, actor, AuditTOTPRemoved, principalActor(principalID),
			fmt.Sprintf("credential=%d sign_ins_revoked=%d", in.CredentialID, len(out.Revoked)), now)
	})
	if err != nil {
		return TOTPRemoved{}, err
	}
	s.announceRunsEnded(runs)
	return out, nil
}
