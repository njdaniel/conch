package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func (s *Server) recoveryCodeCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, bool) {
	caller, credID, ok := s.passwordCaller(w, r)
	if !ok {
		return caller, credID, false
	}
	self, err := s.requestCredentialSelfMade(r.Context())
	switch {
	case errors.Is(err, errNoRequestCredential), errors.Is(err, store.ErrCredentialNotFound):
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(r.Context(), "recovery codes: read credential provenance failed", "error", err)
		writeInternalError(w)
	case !self:
		s.refuseCredentialMadeByAnother(w, r, caller)
	default:
		return caller, credID, true
	}
	return caller, credID, false
}

func (s *Server) handleRecoveryCodeStatus(w http.ResponseWriter, r *http.Request) {
	caller, _, ok := s.recoveryCodeCaller(w, r)
	if !ok {
		return
	}
	out, err := s.store.RecoveryCodeStatus(r.Context(), caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "recovery codes: read status failed", "error", err)
		writeInternalError(w)
		return
	}
	writeSecretJSON(w, http.StatusOK, out)
}

func (s *Server) handleGenerateRecoveryCodes(w http.ResponseWriter, r *http.Request) {
	caller, credID, ok := s.recoveryCodeCaller(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	out, err := s.store.GenerateRecoveryCodes(ctx, caller.ID, credID, s.now())
	switch {
	case errors.Is(err, store.ErrNotASession):
		writeNotASession(w)
	case errors.Is(err, store.ErrRecoveryCodeSignIn):
		s.refuseCredentialMadeByAnother(w, r, caller)
	case errors.Is(err, store.ErrReauthRequired):
		s.denyForbidden(w, r, caller, schema.ErrorCodeReauthRequired, "confirm your sign-in to generate recovery codes")
	case errors.Is(err, store.ErrLoginStale), errors.Is(err, store.ErrPrincipalDisabled),
		errors.Is(err, store.ErrPrincipalHidden), errors.Is(err, store.ErrPrincipalNotFound):
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(ctx, "recovery codes: generate failed", "error", err)
		writeInternalError(w)
	default:
		writeSecretJSON(w, http.StatusOK, out)
	}
}

// handleRedeemRecoveryCode shares the reset link's redemption budgets. The
// address token is spent on every attempt and the server-wide token is
// taken after verifying the factors and refunded if the reset fails.
func (s *Server) handleRedeemRecoveryCode(w http.ResponseWriter, r *http.Request) {
	if !s.passwordRoute(w, r) {
		return
	}
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.inviteLimits.takeAddress(true, addr, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	ctx := r.Context()
	var req schema.RedeemRecoveryCodeRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	// Apply the sign-in name validation before folding or reserving a bucket.
	if (schema.RequestPasswordRecoveryV1{Name: req.Name}).Validate() != nil {
		s.refuseRecoveryCode(w, r, loginReasonUnknown)
		return
	}
	key := names.KeysOf(req.Name).Folded
	if limit, ok, retry := s.logins.takeNameFailure(key, s.now()); !ok {
		s.refuseLoginRateLimited(w, r, limit, retry, addr)
		return
	}
	var factorRefused bool
	defer func() {
		if !factorRefused {
			s.logins.refundNameFailure(key, s.now())
		}
	}()
	if !req.ValidFactor() {
		factorRefused = true
		s.refuseRecoveryCode(w, r, key)
		return
	}
	in := store.RecoveryCodeReset{Name: req.Name, Code: req.Code}
	if req.TOTP != "" {
		in.SecondFactor = func(principalID int64) store.TOTPCheck {
			return s.totpCheck(principalID, req.TOTP)
		}
	}
	// Unknown names and wrong codes take the same lookup path. Verify all
	// required factors before hashing so invalid attempts cost no Argon2 work.
	target, err := s.store.CheckRecoveryCode(ctx, in)
	if err != nil {
		factorRefused = s.writeRecoveryCodeResetError(w, r, key, err)
		return
	}
	password, ok := newPassword(w, req.Password, target.Name)
	if !ok {
		return
	}
	in.PasswordPolicy = func(name string) error { return checkPasswordPolicy(password, name) }
	in.Record, err = s.passwords.hashIn(ctx, s.passwords.anonymous, password)
	if err != nil {
		writeHashFailed(w, r, err)
		return
	}
	if limit, ok, retry := s.inviteLimits.takeGlobal(s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	if s.beforePasswordWrite != nil {
		s.beforePasswordWrite()
	}
	res, err := s.store.ResetPasswordWithRecoveryCode(ctx, in, s.now())
	if err != nil {
		s.inviteLimits.refundGlobal(s.now())
		factorRefused = s.writeRecoveryCodeResetError(w, r, key, err)
		return
	}
	s.passwordUpdated(ctx, res)
	writePasswordUpdated(w, res)
}

// writeRecoveryCodeResetError reports whether the failure spends a name token.
func (s *Server) writeRecoveryCodeResetError(w http.ResponseWriter, r *http.Request, key string, err error) bool {
	switch {
	case errors.Is(err, store.ErrRecoveryCodeInvalid), errors.Is(err, store.ErrSecondFactorWrong),
		errors.Is(err, store.ErrSecondFactorRequired), errors.Is(err, store.ErrLoginStale), totpUnavailable(err):
		s.refuseRecoveryCode(w, r, key)
		return true
	case errors.Is(err, errPasswordUnacceptable):
		writeError(w, http.StatusBadRequest, schema.ErrorCodePasswordUnacceptable,
			"that password is too common or contains your name; choose another")
	default:
		slog.ErrorContext(r.Context(), "passwords: recovery code reset failed", "error", err)
		writeInternalError(w)
	}
	return false
}

func (s *Server) refuseRecoveryCode(w http.ResponseWriter, r *http.Request, key string) {
	detail := fmt.Sprintf("reason=%s name_key=%q", schema.ErrorCodeRecoveryCodeInvalid, key)
	s.auditCodeRefusedDetail(r, &s.logins.audits, auditPasswordResetRefused, detail)
	writeError(w, http.StatusNotFound, schema.ErrorCodeRecoveryCodeInvalid, "the recovery details are invalid")
}
