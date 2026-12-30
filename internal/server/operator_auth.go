package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Operator sign-in, the second factor and offline setup (issue #709,
// docs/design/guests-and-accounts.md §5.3, §7.2):
//
//   - POST /v1/login/totp completes the challenge an operator's password
//     earned at POST /v1/login with a TOTP code, from the address it was
//     issued to, and answers the operator's browser session: twelve hours,
//     an hour idle. A wrong code counts in the name's failure window with
//     wrong passwords (review F2), and against the challenge, which is spent
//     at its fifth.
//   - POST /v1/setup/redeem spends a setup token that conchd made on the host
//     (bootstrap or recovery) for a fifteen-minute credential of scope setup,
//     which the authentication middleware lets reach only whoami, the
//     password enrolment and the two TOTP routes (review F6).
//   - POST /v1/totp/enroll and POST /v1/totp/confirm, on that credential and
//     no other (review F7), make a secret, show it once, and confirm it with
//     a code.
//   - The recent-auth gate: a browser session of an operator needs a proof
//     of password and code no older than ten minutes for every route of the
//     re-authentication class (recentAuthRoutes, routes.go; review F8). A
//     script credential is outside it (the S15 boundary). An operator's
//     limited member link needs none (issue #2830): the gate defers that one
//     route to its handler, which decides on the body.
//
// Every route here takes a code or a token, so each checks what
// passwordRoute checks first: authentication on, HTTPS or loopback. Nothing
// here logs or audits a secret, a code, a challenge or a token; a secret
// appears once, in the enrolment's response, sent no-store.

// Reasons of a login_failed row beside the sign-in's (login.go).
const (
	loginReasonWrongCode     = "wrong_code"
	loginReasonMissingCode   = "missing_code"
	loginReasonWrongAddress  = "wrong_address"
	loginReasonChallengeGone = "challenge_invalid"
	// passwordFailureViaConfirm names, in a login_failed row, a wrong code
	// presented to confirm an enrolment.
	passwordFailureViaConfirm = "totp_confirm"
)

// auditSetupTokenRefused records, thinned as the other code refusals are,
// that a well-formed setup token redeemed nothing.
const auditSetupTokenRefused = "setup_token_redeem_refused"

// totpUnavailable reports whether err is a TOTP check that could not run:
// no key, or a key that does not open the stored secret. It fails closed.
func totpUnavailable(err error) bool {
	return errors.Is(err, errTOTPKeyMissing) || errors.Is(err, errTOTPUnsealable)
}

// logTOTPUnavailable says, once per occurrence, why an operator's code could
// not be checked. It names the principal and never the secret or the code.
func logTOTPUnavailable(ctx context.Context, principalID int64, err error) {
	slog.ErrorContext(ctx, "totp: an operator's code cannot be checked: the server's TOTP key (CONCHD_TOTP_KEY) is missing or is not the key the second factor was enrolled under; restore the key, or recover the operator with conchd operator recover",
		"principal", principalID, "error", err)
}

// totpCheck is the store's check of code for principalID, at the server's
// clock: it opens the sealed secret with the host key, matches the code
// within the window after the last accepted step, and forgets the secret.
func (s *Server) totpCheck(principalID int64, code string) store.TOTPCheck {
	return func(sealed []byte, lastStep int64) (int64, error) {
		secret, err := s.cfg.TOTPKey.openTOTP(principalID, sealed)
		if err != nil {
			return 0, err
		}
		defer clear(secret)
		step, ok := matchTOTP(secret, code, s.now(), lastStep)
		if !ok {
			return 0, store.ErrSecondFactorWrong
		}
		return step, nil
	}
}

// handleLoginTOTP serves POST /v1/login/totp. The order is the sign-in's: the
// transport check, the address budget before the body is read, a malformed
// body a 400 that says nothing about any account; then the challenge, which
// names the account whose window the attempt counts in; that window, 429 at
// once when spent; and the store, which checks the code in the transaction
// that records it and issues the session.
func (s *Server) handleLoginTOTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passwordRoute(w, r) {
		return
	}
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.logins.takeAddress(addr, s.now()); !ok {
		s.refuseLoginRateLimited(w, r, limit, retry, addr)
		return
	}
	var req schema.TOTPLoginRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if req.Validate() != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the challenge, code or device name is malformed")
		return
	}
	hash := store.HashChallenge(req.Challenge)
	pending, err := s.store.PendingLoginOf(ctx, hash, s.now())
	switch {
	case errors.Is(err, store.ErrChallengeInvalid):
		// A challenge that names nobody has no window to count in; the
		// address's budget keeps the attempt.
		s.auditLoginFailed(r, fmt.Sprintf("name_key=%q reason=%s", loginReasonUnknown, loginReasonChallengeGone),
			loginReasonChallengeGone+"|"+loginReasonUnknown)
		writeAuthFailed(w)
		return
	case err != nil:
		s.logins.refundAddress(addr, s.now())
		slog.ErrorContext(ctx, "login: read the challenge failed", "error", err)
		writeInternalError(w)
		return
	}
	key := names.KeysOf(pending.Name).Folded
	if limit, ok, retry := s.logins.takeName(key, s.now()); !ok {
		s.refuseLoginRateLimited(w, r, limit, retry, addr)
		return
	}
	sameAddress := s.pendingAddressMatches(pending.AddressKey, addr)
	issued, err := s.store.CompleteTOTPLogin(ctx, store.TOTPLogin{
		ChallengeHash: hash, AddressMatches: sameAddress, Check: s.totpCheck(pending.PrincipalID, req.Code),
		Keep:              s.keepSignIn(req.Client, req.Keep, req.DeviceName),
		DisableKeepSignIn: s.cfg.DisableOperatorKeepSignIn,
	}, s.now())
	switch {
	case errors.Is(err, store.ErrSecondFactorWrong):
		reason := loginReasonWrongCode
		if !sameAddress {
			reason = loginReasonWrongAddress
		}
		s.loginFailed(w, r, key, true, reason)
	case errors.Is(err, store.ErrChallengeInvalid):
		s.loginFailed(w, r, key, true, loginReasonChallengeGone)
	case errors.Is(err, store.ErrLoginStale):
		s.loginFailed(w, r, key, true, loginReasonStale)
	case totpUnavailable(err):
		// No code was looked at: nothing is counted, and the answer is the
		// one for a code that does not work.
		s.logins.nameCancelled(key, s.now())
		s.logins.refundAddress(addr, s.now())
		logTOTPUnavailable(ctx, pending.PrincipalID, err)
		writeAuthFailed(w)
	case err != nil:
		s.logins.nameCancelled(key, s.now())
		s.logins.refundAddress(addr, s.now())
		slog.ErrorContext(ctx, "login: complete the sign-in failed", "principal", pending.PrincipalID, "error", err)
		writeInternalError(w)
	default:
		s.logins.nameSucceeded(key, s.now())
		s.logins.refundAddress(addr, s.now())
		slog.InfoContext(ctx, "login: operator signed in", "principal", issued.Principal.ID, "credential", issued.Credential.ID)
		principal := principalFromStore(issued.Principal)
		if issued.Credential.Kept == nil {
			kept := false
			issued.Credential.Kept = &kept
		}
		writeSecretJSON(w, http.StatusOK, schema.LoginResponseV1{
			Next: schema.LoginNextSignedIn, Principal: &principal, Credential: &issued.Credential, Token: issued.Token,
		})
	}
}

// secondFactorMissing answers an operator's change or re-authentication that
// came without a TOTP code: a failure like any other, counted in the name's
// window (review F2), and answered before any password work.
func (s *Server) secondFactorMissing(w http.ResponseWriter, r *http.Request, caller store.Principal, via string) {
	key := names.KeysOf(caller.Name).Folded
	if limit, ok, retry := s.logins.takeName(key, s.now()); !ok {
		s.refuseLoginRateLimited(w, r, limit, retry, clientAddr(r, s.cfg.TrustedProxies))
		return
	}
	s.secondFactorFailed(w, r, key, loginReasonMissingCode, via)
}

// secondFactorFailed settles a reserved attempt as a failure in the name's
// window, audits login_failed with via, and answers auth_failed.
func (s *Server) secondFactorFailed(w http.ResponseWriter, r *http.Request, key, reason, via string) {
	s.logins.nameFailed(key, s.now())
	s.auditLoginFailed(r, fmt.Sprintf("name_key=%q reason=%s via=%s", key, reason, via), reason+"|"+via+"|"+key)
	writeSecondFactorRequired(w)
}

// writeSecondFactorRequired is the answer to an operator's change or
// re-authentication whose code is missing, wrong, replayed or cannot be
// checked: the one auth_failed.
func writeSecondFactorRequired(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, schema.ErrorCodeAuthFailed,
		"the password or code is not right; an operator proves a password with a current TOTP code as well")
}

// setupCaller is the start of the TOTP routes: what passwordCaller checks,
// then an operator's setup-scoped credential, or a full sign-in session of
// theirs where the host does not require the authenticator (its confirmation
// carries the password). On anything else the answer is 403 setup_on_host. It returns what
// the store knew of the caller.
func (s *Server) setupCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, store.PasswordSubject, bool) {
	caller, credID, ok := s.passwordCaller(w, r)
	if !ok {
		return store.Principal{}, 0, store.PasswordSubject{}, false
	}
	subj, ok := s.passwordSubject(w, r, caller, credID)
	if !ok {
		return store.Principal{}, 0, store.PasswordSubject{}, false
	}
	switch {
	case !isOperator(caller):
		writeSetupOnHost(w)
		return store.Principal{}, 0, store.PasswordSubject{}, false
	case subj.Scope == schema.CredentialScopeSetup:
		return caller, credID, subj, true
	case subj.Scope != schema.CredentialScopeFull || !subj.Session:
		writeSetupOnHost(w)
		return store.Principal{}, 0, store.PasswordSubject{}, false
	case !s.operatorsAsMembers(r.Context()):
		// A full sign-in session enrols only where the host does not
		// require the authenticator (ADR-012 amendment "Operators sign in
		// like members", item 3); its confirmation carries the password,
		// and the store checks the flag again in the transaction that
		// writes. Where it is required, setup stays on the host's token.
		writeSetupOnHost(w)
		return store.Principal{}, 0, store.PasswordSubject{}, false
	}
	return caller, credID, subj, true
}

func writeSetupOnHost(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, schema.ErrorCodeSetupOnHost,
		"an operator's second factor is set up through a setup token made on the host (conchd operator), not on this credential")
}

func writeTOTPAlreadyEnrolled(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeTOTPAlreadyEnrolled,
		"this operator already has a second factor; only recovery on the host replaces it")
}

// writeTOTPKeyMissing answers an enrolment the server cannot seal or check:
// it was started without a TOTP key, or with one that does not open what is
// stored. It fails closed and says what to fix.
func writeTOTPKeyMissing(w http.ResponseWriter) {
	writeError(w, http.StatusInternalServerError, "internal_error",
		"this server cannot keep a second factor: its TOTP key (CONCHD_TOTP_KEY) is not set or is not the right one")
}

// handleEnrollTOTP serves POST /v1/totp/enroll, on a setup-scoped credential
// or, where operators sign in as members do, a full sign-in session
// (issue #3093; setupCaller):
// a fresh secret, sealed under the host key and kept pending, and shown in
// this response and never again. A second enrolment replaces a pending one.
func (s *Server) handleEnrollTOTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, subj, ok := s.setupCaller(w, r)
	if !ok {
		return
	}
	if subj.TOTPEnrolled {
		writeTOTPAlreadyEnrolled(w)
		return
	}
	if s.cfg.TOTPKey == nil {
		logTOTPUnavailable(ctx, caller.ID, errTOTPKeyMissing)
		writeTOTPKeyMissing(w)
		return
	}
	secret, err := newTOTPSecret()
	if err != nil {
		slog.ErrorContext(ctx, "totp: make a secret failed", "error", err)
		writeInternalError(w)
		return
	}
	defer clear(secret)
	sealed, err := s.cfg.TOTPKey.sealTOTP(caller.ID, secret)
	if err != nil {
		slog.ErrorContext(ctx, "totp: seal the secret failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	switch err := s.store.BeginTOTPEnrollment(ctx, caller.ID, credID, sealed, s.now()); {
	case errors.Is(err, store.ErrTOTPAlreadyEnrolled):
		writeTOTPAlreadyEnrolled(w)
	case errors.Is(err, store.ErrSetupOnHost):
		writeSetupOnHost(w)
	case errors.Is(err, store.ErrLoginStale), errors.Is(err, store.ErrPrincipalDisabled), errors.Is(err, store.ErrPrincipalHidden),
		errors.Is(err, store.ErrPrincipalNotFound):
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(ctx, "totp: record the enrolment failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	default:
		slog.InfoContext(ctx, "totp: enrolment started", "principal", caller.ID)
		writeSecretJSON(w, http.StatusOK, totpEnrollment(secret, totpAccount(caller.Name, r.Host)))
	}
}

// handleConfirmTOTP serves POST /v1/totp/confirm, on the credential the
// enrolment allows (setupCaller): a code from the pending secret makes it
// the operator's second factor. A wrong code counts in the name's window,
// as every factor's failure does. On a setup-scoped credential with a
// password already set, setup is complete and the setup credential ends.
// From a full sign-in session (issue #3093) the request carries the
// operator's current password as well, verified as a password change's is
// (presentedPassword); the store re-checks it, revokes the operator's other
// sign-ins, keeps this one and writes the in-app notice.
func (s *Server) handleConfirmTOTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credID, subj, ok := s.setupCaller(w, r)
	if !ok {
		return
	}
	var req schema.ConfirmTOTPRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if req.Validate() != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the code or password is malformed")
		return
	}
	in := store.TOTPConfirmation{PrincipalID: caller.ID, CredentialID: credID, Check: s.totpCheck(caller.ID, req.Code)}
	var key string
	if subj.Scope == schema.CredentialScopeFull {
		switch {
		case req.Password == "":
			writeError(w, http.StatusBadRequest, "invalid_request", "enrolling from a sign-in needs your current password in the request")
			return
		case subj.Record == "":
			writePasswordNotSet(w)
			return
		}
		verified, k, ok := s.presentedPassword(w, r, caller, subj, req.Password, passwordFailureViaConfirm)
		if !ok {
			return
		}
		key = k
		in.Login = &store.LoginIssue{PrincipalID: caller.ID, AuthGeneration: subj.AuthGeneration, Record: subj.Record, Rehash: verified.rehash}
	} else {
		key = names.KeysOf(caller.Name).Folded
		if limit, ok, retry := s.logins.takeName(key, s.now()); !ok {
			s.refuseLoginRateLimited(w, r, limit, retry, clientAddr(r, s.cfg.TrustedProxies))
			return
		}
	}
	res, err := s.store.ConfirmTOTP(ctx, auditActor(ctx), in, s.now())
	if !errors.Is(err, store.ErrSecondFactorWrong) {
		// Only a wrong code is a failure; anything else spends nothing.
		s.logins.nameCancelled(key, s.now())
	}
	switch {
	case errors.Is(err, store.ErrSecondFactorWrong):
		s.logins.nameFailed(key, s.now())
		s.auditLoginFailed(r, fmt.Sprintf("name_key=%q reason=%s via=%s", key, loginReasonWrongCode, passwordFailureViaConfirm),
			loginReasonWrongCode+"|"+passwordFailureViaConfirm+"|"+key)
		writeError(w, http.StatusUnauthorized, schema.ErrorCodeAuthFailed, "the code is not right; check the authenticator's clock and try the next code")
	case errors.Is(err, store.ErrTOTPNotEnrolled):
		writeError(w, http.StatusConflict, schema.ErrorCodeTOTPNotEnrolled, "no second factor is waiting to be confirmed; enrol first")
	case errors.Is(err, store.ErrTOTPAlreadyEnrolled):
		writeTOTPAlreadyEnrolled(w)
	case errors.Is(err, store.ErrSetupOnHost):
		writeSetupOnHost(w)
	case errors.Is(err, store.ErrPasswordRequired):
		writeError(w, http.StatusBadRequest, "invalid_request", "enrolling from a sign-in needs your current password in the request")
	case totpUnavailable(err):
		logTOTPUnavailable(ctx, caller.ID, err)
		writeTOTPKeyMissing(w)
	case errors.Is(err, store.ErrLoginStale), errors.Is(err, store.ErrPrincipalDisabled), errors.Is(err, store.ErrPrincipalHidden),
		errors.Is(err, store.ErrPrincipalNotFound):
		writeUnauthenticated(w)
	case err != nil:
		slog.ErrorContext(ctx, "totp: confirm the enrolment failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	default:
		if res.SetupEnded != 0 {
			s.credentialRevoked(ctx, res.SetupEnded)
		}
		for _, id := range res.Revoked {
			s.credentialRevoked(ctx, id)
		}
		slog.InfoContext(ctx, "totp: enrolled", "principal", caller.ID, "setup_complete", res.SetupEnded != 0, "sign_ins_revoked", len(res.Revoked))
		w.WriteHeader(http.StatusNoContent)
	}
}

// handleRedeemSetupToken serves POST /v1/setup/redeem, exempt from
// authentication: the setup token a host command printed, for a setup-scoped
// credential. The order is the reset's: the transport check; the per-address
// limit before the body is read; a malformed token the same 404 as any that
// does not work; the server-wide limit, given back if the store refuses; and
// the store, which spends the token in the transaction that issues the
// credential. The per-address limit is its own (setupLimiter).
func (s *Server) handleRedeemSetupToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passwordRoute(w, r) {
		return
	}
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.setupLimits.take(addr, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	var req schema.RedeemSetupTokenRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if req.Validate() != nil {
		writeSetupTokenInvalid(w)
		return
	}
	if limit, ok, retry := s.inviteLimits.takeGlobal(s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	res, err := s.store.RedeemSetupToken(ctx, store.HashSetupToken(req.Token), s.now())
	if err != nil {
		s.inviteLimits.refundGlobal(s.now())
	}
	switch {
	case errors.Is(err, store.ErrSetupTokenInvalid):
		s.auditCodeRefused(r, auditSetupTokenRefused, schema.ErrorCodeSetupTokenInvalid)
		writeSetupTokenInvalid(w)
	case err != nil:
		// The store's errors carry no token or hash.
		slog.ErrorContext(ctx, "setup: redeem the token failed", "error", err)
		writeInternalError(w)
	default:
		slog.InfoContext(ctx, "setup: token redeemed", "principal", res.Principal.ID, "credential", res.Credential.ID)
		writeSecretJSON(w, http.StatusCreated, schema.RedeemSetupTokenResponseV1{
			Principal:  principalFromStore(res.Principal),
			Credential: res.Credential,
			Token:      res.Token,
			Auth: schema.AuthStateV1{
				Scope:        schema.CredentialScopeSetup,
				PasswordSet:  res.PasswordSet,
				TOTPEnrolled: res.TOTPEnrolled,
				ExpiresAt:    res.Credential.ExpiresAt,
			},
		})
	}
}

// setupLimiter is the per-address limit of POST /v1/setup/redeem: invite
// redemption's policy (design §7.2), ten tries in ten minutes from one
// address, success or not, in a bucket of its own, so a setup token is not
// refused because the same address redeemed invites, nor the other way
// round. A setup token is 256 random bits; the limit bounds the work, not the
// odds of a guess. Like the invite limits it is in memory only, and the
// test-only relaxed limits raise it (Config.TestRelaxInviteLimits).
//
// Under a cell host (design 10-p2-cells.md §10.4.6, issues #3312, #3420) the
// buckets are the host's, one per address whatever the number of communities
// it tries, and every try that passes also spends one of the host's setup
// attempts, setupPerServer, under the cell's Config.ShareKey: N cells never
// take more tries than that between them, and a flood in one takes only its
// share. What a refused token gives back is the other limit, the community's
// share of the redemptions (inviteLimits.takeGlobal); a try is never given
// back, so a refund buys no more guesses.
type setupLimiter struct {
	limit  inviteLimit
	byAddr *addressBuckets
	// host is the host's setup attempts, or nil in single mode, which has
	// no such total; key is the share this cell's tries are charged to.
	host *fairshare.Rate
	key  fairshare.ShareKey
}

// setupPerServer is the host's setup attempts: every setup try, success or
// not, across a host's cells. It bounds the work and the guesses, and is ten
// times the redemptions that may succeed (issue #3420): one address has ten
// tries at once on the whole host, so two have 20, which at the redemptions'
// own 20 a minute was all of it. Single mode has no such total (the setup
// redemption's successes spend the redeem limit).
//
// setupFloor is the least of them a community may have while the host is not
// busy (fairshare.RateOptions.Floor): what three addresses can spend, so two
// never use it up, however many communities are active.
var (
	setupPerServer = inviteLimit{"setup_redeem_per_server", 10 * defaultRedeemGlobal, defaultRedeemGlobalWindow}
	setupFloor     = 3 * defaultRedeemPerAddress
)

func newSetupLimiter(cfg Config) *setupLimiter {
	l := inviteLimit{"setup_redeem_per_address", defaultRedeemPerAddress, defaultAddressWindow}
	if cfg.TestRelaxInviteLimits {
		l.burst = testRelaxedBurst
	}
	sl := &setupLimiter{limit: l, byAddr: &addressBuckets{}, host: cfg.Host.setupRate(), key: cfg.ShareKey}
	if b := cfg.Host.hostBudgetsOf(); b != nil {
		sl.byAddr = &b.setupAddrs
	}
	return sl
}

// take spends one of addr's tries and, under a cell host, one of the host's
// setup attempts. A refusal by the host, the zero key's included, is a refusal
// (fail closed), and gives addr's try back: the host's flood is not the
// address's.
func (l *setupLimiter) take(addr netip.Addr, now time.Time) (inviteLimit, bool, time.Duration) {
	l.byAddr.mu.Lock()
	defer l.byAddr.mu.Unlock()
	b := l.byAddr.bucket(l.limit, limitKey(addr), overflowKey(addr), now)
	if ok, retry := b.take(l.limit, now); !ok || l.host == nil {
		return l.limit, ok, retry
	}
	if ok, retry := l.host.Take(l.key, now); !ok {
		b.refund(l.limit, now)
		return setupPerServer, false, retry
	}
	return l.limit, true, 0
}

func writeSetupTokenInvalid(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, schema.ErrorCodeSetupTokenInvalid,
		"this setup token is not valid: it may be mistyped, used, expired or replaced; make a new one on the host")
}

// reauthRule is whether a route is in the re-authentication class (design
// §5.3, review F8) and how: always; only when an operator acts on someone
// other than themself (an operator-or-self route, such as signing everyone
// out); or only when the caller is an operator (a route anyone may use but
// that, from an operator, creates what the class covers, such as an invite,
// which makes principals; a member's use is unaffected); or for anyone but
// an owner (ADR-014 design §7.2: the audit export, which an owner read
// without a proof before ADR-014 and still does); or as reauthOperators,
// except that the gate cannot tell from the path what the body asks for, so
// it hands the decision to the handler (reauthOperatorsUnlessLimited, below).
type reauthRule int

const (
	reauthNone reauthRule = iota
	reauthAlways
	reauthOnOthers
	reauthOperators
	reauthNonOwners
	// reauthOperatorsUnlessLimited is reauthOperators for a route whose
	// handler lets an operator's ordinary session with no proof make a
	// limited thing (issue #2830: POST /v2/invites, a limited member link);
	// a kept sign-in is never deferred to (ADR-012 step-up amendment, item
	// 1). Where the gate would refuse, it passes the request on marked
	// proofDeferred instead, and the handler holds the decoded request to
	// the limit itself, answering reauth_required for anything else. It
	// fails closed: the gate defers only on a route of proofDeferringRoutes,
	// whose handler is known to read the mark, and refuses as
	// reauthOperators anywhere else.
	reauthOperatorsUnlessLimited
)

// proofDeferringRoutes are the routes whose handler reads proofDeferred and
// refuses what needs a proof (handleCreateMemberLink). A route carries
// reauthOperatorsUnlessLimited only if it is here (TestRecentAuthClass).
var proofDeferringRoutes = map[string]bool{
	"POST /v2/invites": true,
}

type proofDeferredKey struct{}

// proofDeferred reports whether the recent-auth gate passed this request on
// without a proof, under reauthOperatorsUnlessLimited: the handler must then
// make only what needs none, and refuse the rest with denyRecentAuth.
func proofDeferred(ctx context.Context) bool {
	v, ok := ctx.Value(proofDeferredKey{}).(bool)
	return ok && v
}

type requestCredentialKey struct{}

// withRequestCredential returns ctx carrying what the middleware learned of
// the credential the request came with; never its token.
func withRequestCredential(ctx context.Context, c store.RequestCredential) context.Context {
	return context.WithValue(ctx, requestCredentialKey{}, c)
}

// requestCredentialFrom returns it; false under AuthOff, on exempt routes and
// for a ticket-authenticated socket.
func requestCredentialFrom(ctx context.Context) (store.RequestCredential, bool) {
	c, ok := ctx.Value(requestCredentialKey{}).(store.RequestCredential)
	return c, ok
}

// recentAuthGate wraps a route of the re-authentication class: a browser
// session must hold a recent-auth proof that has not run out, else 403
// reauth_required, audited as a denial; the client proves it with POST
// /v1/reauth and repeats the request. A script credential passes: it is
// outside the class by the S15 boundary (design §7.2), and cannot make a
// proof of its own (POST /v1/reauth refuses it). Anything the gate cannot
// read fails closed.
//
// A kept sign-in (desktop or Android) has none of the exemptions an ordinary
// session has on the routes that name them (ADR-012 step-up amendment,
// items 1 and 2): an owner's audit export needs a proof, and an operator's
// member link, limited or not, is never deferred to the handler. Which
// ordinary sessions keep #2830's deferral (the browser's alone, by the
// amendment) needs the client a session was made by, which the server does
// not yet learn; until it does, every ordinary operator session keeps it.
//
// A write the proof admitted slides the proof once it has answered 2xx
// (store.SlideRecentAuth): a read (GET, HEAD, OPTIONS), a refusal or a
// failure does not, and nor does a request admitted without the proof.
func (s *Server) recentAuthGate(rule reauthRule, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := callerFrom(r.Context())
		cred, hasCred := requestCredentialFrom(r.Context())
		if !ok || !hasCred {
			writeUnauthenticated(w)
			return
		}
		// Where password-only is allowed no route of the class asks anyone,
		// member or operator, for a recent-auth proof (ADR-012 amendment
		// "Operators sign in like members", issue #3093): authorization
		// (roles, delegated rights, decider rules) is the handler's, as
		// ever. A server that requires the authenticator keeps today's
		// class; one whose settings cannot be read keeps it too.
		if s.operatorsAsMembers(r.Context()) {
			next.ServeHTTP(w, r)
			return
		}
		switch rule {
		case reauthOnOthers:
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if !isOperator(caller) || (err == nil && id == caller.ID) {
				next.ServeHTTP(w, r)
				return
			}
		case reauthOperators, reauthOperatorsUnlessLimited:
			if !isOperator(caller) {
				next.ServeHTTP(w, r)
				return
			}
		case reauthNonOwners:
			if isOwner(caller) && !cred.Kept {
				next.ServeHTTP(w, r)
				return
			}
		}
		// An agent never signs in: whatever bounds its credential carries (an
		// AI administrator's is renewable), it is a script's and passes, as
		// every script credential does (ai-administrators §3.4 point 4). The
		// class check before this gate admits an agent only through the admin
		// door's dispatch; its compensating control is the approval gate.
		if !cred.Session || caller.Kind == store.PrincipalAgent {
			next.ServeHTTP(w, r)
			return
		}
		if cred.RecentAuthUntil != nil && s.now().Before(*cred.RecentAuthUntil) {
			// A read never slides the proof (step-up amendment, item 3):
			// GET /v1/audit is in the class, but exporting is not using the
			// proof to change anything.
			if safeMethod(r.Method) {
				next.ServeHTTP(w, r)
				return
			}
			sw := &statusWriter{ResponseWriter: w}
			next.ServeHTTP(sw, r)
			if sw.status >= 200 && sw.status < 300 {
				// The answer is written: the client may be gone, but the use
				// it made of the proof stands.
				if err := s.store.SlideRecentAuth(context.WithoutCancel(r.Context()), cred.ID, s.now()); err != nil {
					slog.WarnContext(r.Context(), "reauth: slide the proof failed; it ends at its earlier time", "credential", cred.ID, "error", err)
				}
			}
			return
		}
		// An operator's ordinary session with no proof, on a route whose
		// handler decides from the body (issue #2830): passed on, marked. A
		// kept sign-in is never deferred to (step-up amendment, item 1).
		if rule == reauthOperatorsUnlessLimited && proofDeferringRoutes[r.Pattern] && !cred.Kept {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proofDeferredKey{}, true)))
			return
		}
		s.denyRecentAuth(w, r, caller)
	})
}

// operatorsAsMembers reports whether operators sign in, stay signed in and
// prove themselves as members do here (issue #3093): password-only is
// allowed by the configuration and by the flag the store recorded at start.
// Either saying no, or a store that cannot be read, is no: the stricter
// rule.
func (s *Server) operatorsAsMembers(ctx context.Context) bool {
	if !s.cfg.passwordOnlyAllowed() {
		return false
	}
	_, stored, err := s.store.StoredMode(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "auth: read the stored operator TOTP setting failed; asking for a proof", "error", err)
		return false
	}
	return stored
}

// safeMethod reports whether method is a read: one that changes nothing, and
// so never slides a recent-auth proof.
func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	return false
}

func (s *Server) denyRecentAuth(w http.ResponseWriter, r *http.Request, caller store.Principal) {
	s.denyForbidden(w, r, caller, schema.ErrorCodeReauthRequired,
		"this action needs a recent proof of your password and code: re-authenticate with POST /v1/reauth and try again")
}

// pendingLoginSweepInterval is how often spent and expired challenges are
// deleted.
const pendingLoginSweepInterval = time.Minute

// startPendingLoginSweeper deletes spent and expired pending logins every
// pendingLoginSweepInterval until ctx ends or stop is called; stop waits for
// it.
func (s *Server) startPendingLoginSweeper(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(pendingLoginSweepInterval)
		defer ticker.Stop()
		for {
			if _, err := s.store.SweepPendingLogins(ctx, s.now()); err != nil && ctx.Err() == nil {
				slog.WarnContext(ctx, "login: sweep spent challenges failed; the next pass tries again", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		wg.Wait()
	}
}

// checkTOTPKey says at start what operators' browser sign-in can do with the
// TOTP key this server has: none is a warning (no operator can enrol or sign
// in with a code), and a key that does not open a stored second factor is an
// error that names the fix. Neither stops the server: messaging and
// approvals do not depend on it, and the TOTP routes fail closed.
func (s *Server) checkTOTPKey(ctx context.Context) {
	if !s.cfg.authRequired() {
		return
	}
	id, sealed, found, err := s.store.AnyConfirmedTOTP(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "totp: read a stored second factor failed", "error", err)
		return
	}
	switch {
	case s.cfg.TOTPKey == nil && found:
		slog.ErrorContext(ctx, "totp: no TOTP key (CONCHD_TOTP_KEY) is set, but operators have a second factor: none of them can sign in with a password until the key is restored (docs/deploy.md)")
	case s.cfg.TOTPKey == nil:
		slog.InfoContext(ctx, "totp: no TOTP key (CONCHD_TOTP_KEY) is set: operators cannot enrol a second factor or sign in with a password; script credentials work as before")
	case found:
		secret, err := s.cfg.TOTPKey.openTOTP(id, sealed)
		if err != nil {
			slog.ErrorContext(ctx, "totp: the TOTP key (CONCHD_TOTP_KEY) does not open the stored second factor: it is not the key that was used; restore the right key, or recover each operator with conchd operator recover",
				"principal", id)
			return
		}
		clear(secret)
	}
}
