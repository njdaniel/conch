package server

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/webauthn"
	"github.com/njdaniel/conch/pkg/schema"
)

// Passkey routes (ADR-025, docs/design/passkeys.md §9.4; issue #3084, PK3):
// registration, and the holder's and an administrator's management. None
// signs anyone in or makes a proof (PK4, PK5). Every route checks what
// passwordRoute checks first, so none runs where the client address would
// be a proxy's, then that passkeys are on (503 passkeys_unavailable
// otherwise). No MCP tool and no AI-admin action reaches any of them
// (ADR-025 decision 7): an agent is refused by the store.

// passkeyFinishBodyMaxBytes bounds a registration's finish: an attestation
// object and client data of up to schema.MaxPasskeyInputBytes each, in
// base64url, and the envelope.
const passkeyFinishBodyMaxBytes = 64 << 10

// passkeyAlgorithms are the COSE algorithms offered, in order of
// preference (design §8.1).
var passkeyAlgorithms = []webauthn.Algorithm{webauthn.ES256, webauthn.EdDSA, webauthn.RS256}

// passkeysOn reports whether passkeys are on: an RP ID is configured and
// authentication is on.
func (s *Server) passkeysOn() bool {
	return s.cfg.authRequired() && s.cfg.Passkeys.On() && s.passkeyCeremonies != nil
}

// passkeyRoute is what every passkey route checks first: passwordRoute,
// then that passkeys are on.
func (s *Server) passkeyRoute(w http.ResponseWriter, r *http.Request) bool {
	if !s.passwordRoute(w, r) {
		return false
	}
	if !s.passkeysOn() {
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodePasskeysUnavailable,
			"passkeys are off on this server: its host has set no passkey RP ID")
		return false
	}
	return true
}

// passkeyCaller is the authenticated person and the credential the request
// came with; false when the response is written.
func (s *Server) passkeyCaller(w http.ResponseWriter, r *http.Request) (store.Principal, store.RequestCredential, bool) {
	caller, ok := callerFrom(r.Context())
	cred, hasCred := requestCredentialFrom(r.Context())
	if !ok || !hasCred {
		writeUnauthenticated(w)
		return store.Principal{}, store.RequestCredential{}, false
	}
	// Passkeys are for people (ADR-025 decision 7): refused here as
	// passwordCaller refuses, so the route table's declaration
	// (agentsRefusedByHandler human_required) holds for every passkey route,
	// not only for those whose store call refuses an agent.
	switch {
	case caller.Kind != store.PrincipalHuman:
		s.denyForbidden(w, r, caller, schema.ErrorCodeHumanRequired, "passkeys are for people")
		return store.Principal{}, store.RequestCredential{}, false
	case caller.IsGuest():
		writeError(w, http.StatusForbidden, schema.ErrorCodeGuestNotAllowed, "a guest has no password, so no passkey; create an account instead")
		return store.Principal{}, store.RequestCredential{}, false
	}
	return caller, cred, true
}

// writePasskeyStoreError answers the store's refusals that every passkey
// route shares, and reports whether it wrote one.
func (s *Server) writePasskeyStoreError(w http.ResponseWriter, r *http.Request, caller store.Principal, err error, what string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, store.ErrReauthRequired):
		s.denyRecentAuth(w, r, caller)
	case errors.Is(err, store.ErrPasskeyNotAllowed):
		s.denyForbidden(w, r, caller, "forbidden",
			"this sign-in may not do this with passkeys: it needs a full sign-in you made yourself, and an operator also a confirmed second factor")
	case errors.Is(err, store.ErrPasskeyNotFound):
		writeError(w, http.StatusNotFound, "not_found", "passkey not found")
	case errors.Is(err, store.ErrPasskeyLastFactor):
		writePasskeyLastFactor(w)
	case errors.Is(err, store.ErrLastOperator):
		writeError(w, http.StatusConflict, "last_operator",
			"this would leave no owner able to sign in; to remove a lost or stolen passkey of the last owner, run conchd operator recover on the host")
	case errors.Is(err, store.ErrLoginStale), errors.Is(err, store.ErrCredentialNotFound):
		writeUnauthenticated(w)
	default:
		slog.ErrorContext(r.Context(), "passkeys: "+what+" failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
	}
	return true
}

// registrationSubject binds a registration ceremony to the principal and
// the credential that began it (design §8.4): a finish on another sign-in,
// even the same person's, is refused.
func registrationSubject(principalID, credentialID int64) string {
	return strconv.FormatInt(principalID, 10) + ":" + strconv.FormatInt(credentialID, 10)
}

// handleBeginPasskeyRegistration serves POST /v1/passkeys/register/begin: a
// full sign-in session the person made themself, holding a standing proof
// (an operator's two-factor), begins a registration (design §9.4). The
// store decides who may; the ceremony is capped per person and per address.
func (s *Server) handleBeginPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, cred, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	if !drainEmptyBody(w, r) {
		return
	}
	start, err := s.store.BeginPasskeyRegistration(ctx, caller.ID, cred.ID, s.cfg.Passkeys.RPID, s.now())
	if errors.Is(err, store.ErrPasskeyLimit) {
		writeError(w, http.StatusConflict, "conflict",
			fmt.Sprintf("an account holds at most %d passkeys: remove one first", store.MaxPasskeysPerPrincipal))
		return
	}
	if s.writePasskeyStoreError(w, r, caller, err, "begin registration") {
		return
	}
	addr := limitKey(clientAddr(r, s.cfg.TrustedProxies))
	var ch webauthn.Challenge
	allowed, err := s.passkeyCaps.begin(caller.ID, addr, s.now(), func() (string, time.Time, error) {
		var err error
		ch, err = s.passkeyCeremonies.BeginRegistration(registrationSubject(caller.ID, cred.ID), passkeyAlgorithms, false)
		return ch.ID, ch.Expires, err
	})
	switch {
	case !allowed, err != nil:
		// A full verifier and a cap reached are the same answer: try later.
		writeRateLimited(w, &rateLimitedError{retryAfter: webauthn.ChallengeLifetime})
		return
	}
	opts := schema.PasskeyCreationOptionsV1{
		RP: schema.PasskeyRelyingPartyV1{ID: s.cfg.Passkeys.RPID, Name: s.serverName()},
		User: schema.PasskeyUserV1{
			ID: base64.RawURLEncoding.EncodeToString(start.UserHandle), Name: caller.Name, DisplayName: caller.Name,
		},
		Challenge: base64.RawURLEncoding.EncodeToString(ch.Challenge),
		Timeout:   schema.PasskeyCeremonyTimeoutMillis,
		AuthenticatorSelection: schema.PasskeyAuthenticatorSelectionV1{
			ResidentKey: schema.PasskeyResidentKeyPreferred, UserVerification: schema.PasskeyUserVerificationPreferred,
		},
		Attestation: schema.PasskeyAttestationNone,
	}
	for _, a := range passkeyAlgorithms {
		opts.PubKeyCredParams = append(opts.PubKeyCredParams, schema.PasskeyCredentialParameterV1{Type: schema.PasskeyCredentialTypePublicKey, Alg: int64(a)})
	}
	for _, k := range start.Existing {
		if k.RPID != s.cfg.Passkeys.RPID {
			continue
		}
		opts.ExcludeCredentials = append(opts.ExcludeCredentials, schema.PasskeyCredentialDescriptorV1{
			Type: schema.PasskeyCredentialTypePublicKey, ID: base64.RawURLEncoding.EncodeToString(k.CredentialID), Transports: k.Transports,
		})
	}
	out := schema.BeginPasskeyResponseV1{Ceremony: ch.ID, CreationOptions: &opts}
	if err := out.Validate(); err != nil {
		s.passkeyCaps.finish(ch.ID)
		slog.ErrorContext(ctx, "passkeys: the creation options do not validate", "error", err)
		writeInternalError(w)
		return
	}
	writeSecretJSON(w, http.StatusOK, out)
}

// handleFinishPasskeyRegistration serves POST /v1/passkeys/register/finish:
// the browser's credential for a ceremony this sign-in began. The verifier
// checks it (one answer, 401 passkey_invalid, for every failed check, a
// credential id already stored for anyone included), and the store decides
// again who may register, and how, in the transaction that stores it.
func (s *Server) handleFinishPasskeyRegistration(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, cred, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	var req schema.FinishPasskeyRegistrationRequestV1
	if !decodeBoundedBody(w, r, &req, passkeyFinishBodyMaxBytes) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.passkeyCaps.finish(req.Ceremony)
	// Validate has checked each is canonical base64url.
	rawID, _ := base64.RawURLEncoding.DecodeString(req.Credential.RawID)
	clientData, _ := base64.RawURLEncoding.DecodeString(req.Credential.Response.ClientDataJSON)
	attestation, _ := base64.RawURLEncoding.DecodeString(req.Credential.Response.AttestationObject)
	reg, err := s.passkeyCeremonies.FinishRegistration(req.Ceremony, registrationSubject(caller.ID, cred.ID),
		webauthn.RegistrationResponse{RawID: rawID, ClientDataJSON: clientData, AttestationObject: attestation})
	if err != nil {
		writePasskeyInvalid(w)
		return
	}
	aaguid := reg.AAGUID()
	k, err := s.store.RegisterPasskey(ctx, auditActor(ctx), store.PasskeyRegistration{
		PrincipalID: caller.ID, CredentialID: cred.ID, RPID: s.cfg.Passkeys.RPID, Label: req.Label,
		CredentialIDBytes: reg.CredentialID(), PublicKey: reg.PublicKey(), Algorithm: int64(reg.Algorithm()),
		SignCount: reg.SignCount(), AAGUID: aaguid, UserVerified: reg.UserVerified(),
		BackupEligible: reg.BackupEligible(), BackedUp: reg.BackedUp(), Transports: req.Credential.Response.Transports,
	}, s.now())
	switch {
	case errors.Is(err, store.ErrPasskeyCredentialTaken):
		slog.InfoContext(ctx, "passkeys: a registration named a credential id already stored", "principal", caller.ID)
		writePasskeyInvalid(w)
		return
	case errors.Is(err, store.ErrPasskeyLimit):
		writeError(w, http.StatusConflict, "conflict",
			fmt.Sprintf("an account holds at most %d passkeys: remove one first", store.MaxPasskeysPerPrincipal))
		return
	}
	if s.writePasskeyStoreError(w, r, caller, err, "register") {
		return
	}
	slog.InfoContext(ctx, "passkeys: registered", "principal", caller.ID, "passkey", k.ID, "registered_with", k.RegisteredWith)
	writeJSON(w, http.StatusCreated, k.Wire(s.cfg.Passkeys.RPID))
}

// writePasskeyLastFactor is the 409 for a change that would leave an
// operator no usable second factor: a passkey removal, or a TOTP removal
// that takes the two_factor passkeys with it.
func writePasskeyLastFactor(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodePasskeyLastFactor,
		"this would leave you no usable second factor; to remove a lost or stolen passkey, ask an owner to remove it, or run conchd operator recover on the host")
}

func writePasskeyInvalid(w http.ResponseWriter) {
	writeError(w, http.StatusUnauthorized, schema.ErrorCodePasskeyInvalid, "the passkey could not be verified; start again")
}

// handleListOwnPasskeys serves GET /v1/passkeys/mine: the caller's live
// passkeys, usable or not.
func (s *Server) handleListOwnPasskeys(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, _, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	list, err := s.store.ListPasskeys(r.Context(), caller.ID)
	if s.writePasskeyStoreError(w, r, caller, err, "list") {
		return
	}
	s.writePasskeyList(w, list)
}

func (s *Server) writePasskeyList(w http.ResponseWriter, list []store.Passkey) {
	out := schema.ListPasskeysResponseV1{Passkeys: make([]schema.PasskeyV1, 0, len(list))}
	for _, k := range list {
		out.Passkeys = append(out.Passkeys, k.Wire(s.cfg.Passkeys.RPID))
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRenameOwnPasskey serves PUT /v1/passkeys/mine/{id}: the caller
// renames one of their own passkeys; another's is 404.
func (s *Server) handleRenameOwnPasskey(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, _, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "passkey")
	if !ok {
		return
	}
	var req schema.RenamePasskeyRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	err := s.store.RenamePasskey(ctx, auditActor(ctx), caller.ID, id, req.Label, s.now())
	if s.writePasskeyStoreError(w, r, caller, err, "rename") {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRemoveOwnPasskey serves DELETE /v1/passkeys/mine/{id}: the caller
// removes one of their own passkeys, with every passkey registered under it
// and what each made, on a standing proof. An operator left with no usable
// second factor after the chain gets 409 passkey_last_factor, under either
// policy (design §3.2, P1).
func (s *Server) handleRemoveOwnPasskey(w http.ResponseWriter, r *http.Request) {
	s.removePasskey(w, r, true)
}

// handleRemovePrincipalPasskey serves DELETE /v1/passkeys/{id}: an
// operator with act_as_members removes a member's passkey, an owner an
// operator's or an owner's (design §4, §9.4), on a standing proof. In
// recentAuthRoutes; audited and noticed by the store. The caller's own
// passkey is not named here: it is removed through the own route.
func (s *Server) handleRemovePrincipalPasskey(w http.ResponseWriter, r *http.Request) {
	s.removePasskey(w, r, false)
}

func (s *Server) removePasskey(w http.ResponseWriter, r *http.Request, own bool) {
	ctx := r.Context()
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, cred, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "passkey")
	if !ok {
		return
	}
	res, err := s.store.RemovePasskey(ctx, auditActor(ctx), store.PasskeyRemoval{
		ActorID: caller.ID, CredentialID: cred.ID, PasskeyID: id, Own: own, RPID: s.cfg.Passkeys.RPID,
	}, s.now())
	if s.writePasskeyStoreError(w, r, caller, err, "remove") {
		return
	}
	// The credentials the passkeys minted are revoked: their sockets and
	// media go with them, as after any revocation.
	s.passkeysRemoved(r, res.PrincipalID)
	slog.InfoContext(ctx, "passkeys: removed", "principal", res.PrincipalID, "by", caller.ID, "removed", len(res.Removed))
	writeJSON(w, http.StatusOK, schema.PasskeysRemovedV1{Removed: res.Removed})
}

// passkeysRemoved drops what a removal revoked from the live connections:
// every socket of the principal is re-checked against the store.
func (s *Server) passkeysRemoved(r *http.Request, principalID int64) {
	s.hub.DropPrincipalAll(principalID)
	s.events.dropPrincipalAll(principalID)
	s.person.dropPrincipalAll(principalID)
	s.events.notifyRosters()
	s.voicePrincipalLostAccess(r.Context(), principalID, voiceReasonCredsRevoked)
}

// handleListPrincipalPasskeys serves GET /v1/principals/{id}/passkeys: an
// operator with act_as_members reads a member's passkeys, an owner an
// operator's or an owner's (design §9.4), on a standing proof. Anyone else,
// and an unknown principal, is 404.
func (s *Server) handleListPrincipalPasskeys(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyRoute(w, r) {
		return
	}
	caller, cred, ok := s.passkeyCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	list, err := s.store.PrincipalPasskeys(r.Context(), caller.ID, cred.ID, id, s.now())
	if errors.Is(err, store.ErrPrincipalNotFound) {
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	}
	if s.writePasskeyStoreError(w, r, caller, err, "list another's") {
		return
	}
	s.writePasskeyList(w, list)
}

// handleWellKnownWebAuthn serves GET /.well-known/webauthn: always 404,
// passkeys on or off (design §6.2). Related Origin Requests are not
// supported, so no other handler may ever serve a related-origins document
// here.
func handleWellKnownWebAuthn(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "not_found", "not found")
}

// drainEmptyBody refuses a body on a route that takes none.
func drainEmptyBody(w http.ResponseWriter, r *http.Request) bool {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, inviteBodyMaxBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body is too large or unreadable")
		return false
	}
	if t := bytes.TrimSpace(raw); len(t) != 0 && !bytes.Equal(t, []byte("{}")) {
		writeError(w, http.StatusBadRequest, "invalid_request", "this request takes no body")
		return false
	}
	return true
}
