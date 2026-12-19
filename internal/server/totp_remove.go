package server

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// passwordFailureViaRemoveTOTP names POST /v1/totp/remove in login_failed
// rows.
const passwordFailureViaRemoveTOTP = "totp_remove"

// handleRemoveTOTP serves POST /v1/totp/remove (ADR-012 amendment
// "Two-factor is each operator's choice", item 4, as issue #3093 scopes
// it): an enrolled operator turns their own authenticator off with their
// current password and a current code in the request. The order is a
// re-authentication's: the caller, the body, a server that requires the
// authenticator refused at once (403), the credential (a full-scope one of
// theirs), the password (presentedPassword, in the name's window), then the
// store, which re-checks the password's verification, the credential, the
// stored flag and the enrolment, and checks the code in the transaction
// that removes the authenticator, revokes every other sign-in of the
// operator, clears their proofs, writes the notice and audits it. The
// sign-in that made the request stays signed in.
func (s *Server) handleRemoveTOTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, ok := s.passwordCaller(w, r)
	if !ok {
		return
	}
	if !isOperator(caller) {
		writeError(w, http.StatusForbidden, "forbidden", "only an operator has an authenticator to remove")
		return
	}
	var req schema.RemoveTOTPRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if req.Validate() != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the password or code is malformed")
		return
	}
	if !s.cfg.passwordOnlyAllowed() {
		writeTOTPRequiredByHost(w)
		return
	}
	subj, ok := s.passwordSubject(w, r, caller, credID)
	if !ok {
		return
	}
	switch {
	case subj.Scope != schema.CredentialScopeFull:
		writeSetupScopeRefused(w)
		return
	case subj.Record == "":
		writePasswordNotSet(w)
		return
	}
	verified, key, ok := s.presentedPassword(w, r, caller, subj, req.Password, passwordFailureViaRemoveTOTP)
	if !ok {
		return
	}
	if s.beforePasswordWrite != nil {
		s.beforePasswordWrite()
	}
	res, err := s.store.RemoveTOTP(ctx, auditActor(ctx), store.TOTPRemoval{
		Login: store.LoginIssue{
			PrincipalID: caller.ID, AuthGeneration: subj.AuthGeneration, Record: subj.Record, Rehash: verified.rehash,
		},
		CredentialID: credID,
		Check:        s.totpCheck(caller.ID, req.Code),
		RPID:         s.cfg.Passkeys.RPID,
	}, s.now())
	if errors.Is(err, store.ErrSecondFactorWrong) {
		s.secondFactorFailed(w, r, key, loginReasonWrongCode, passwordFailureViaRemoveTOTP)
		return
	}
	s.logins.nameCancelled(key, s.now())
	switch {
	case totpUnavailable(err):
		logTOTPUnavailable(ctx, caller.ID, err)
		writeTOTPKeyMissing(w)
	case errors.Is(err, store.ErrTOTPRequiredByHost):
		writeTOTPRequiredByHost(w)
	case errors.Is(err, store.ErrPasskeyLastFactor):
		writePasskeyLastFactor(w)
	case errors.Is(err, store.ErrTOTPNotEnrolled):
		writeError(w, http.StatusConflict, schema.ErrorCodeTOTPNotEnrolled, "you have no authenticator to remove")
	case errors.Is(err, store.ErrLoginStale), errors.Is(err, store.ErrPrincipalDisabled), errors.Is(err, store.ErrPrincipalHidden),
		errors.Is(err, store.ErrPrincipalNotFound):
		// The credential or the account changed while the password was
		// verified (issue #814).
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(ctx, "totp: remove the authenticator failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	default:
		for _, id := range res.Revoked {
			s.credentialRevoked(ctx, id)
		}
		if len(res.PasskeysRemoved) > 0 {
			// The two_factor passkeys went with the authenticator, and what
			// they minted with them (issue #3084).
			s.passkeysRemoved(r, caller.ID)
		}
		slog.InfoContext(ctx, "totp: authenticator removed", "principal", caller.ID, "credential", credID, "sign_ins_revoked", len(res.Revoked))
		writeJSON(w, http.StatusOK, schema.RemoveTOTPResponseV1{Revoked: len(res.Revoked)})
	}
}

// writeTOTPRequiredByHost answers a removal on a server whose host requires
// an operator's authenticator.
func writeTOTPRequiredByHost(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, "forbidden",
		"this server requires an authenticator for every operator (CONCHD_OPERATOR_TOTP=required); only the host can change that")
}
