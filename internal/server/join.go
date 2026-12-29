package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/names"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Guest entry (issue #710, ADR-009 D1, docs/design/guests-and-accounts.md §2,
// §7.2): the front door, joining as a guest from the bare address or through
// an invite, the operator's joining settings, the guest list and End all
// guest visits. The store (store/guest_policy.go) holds the policy and checks
// it again in the transaction that starts a visit; these handlers add what
// only HTTP has: rate limits, body limits and the client address.
//
// The two entry routes are exempt from authentication and mint a credential,
// so they answer only over HTTPS or loopback (https_required otherwise, as
// the password and code routes do). Like invite redemption they spend a per-address token before the body is
// read, and the server-wide redemption token before the store is asked, so
// they share #437's buckets: a flood of guests costs the same as a flood of
// invite redemptions. Nothing here logs, audits or echoes a code, a label or
// a token, and the client address stays in memory (clientaddr.go).
//
// Create an account from the bare address (POST /v1/join/account, issue
// #711) is here too. It takes a password, so it answers only over HTTPS or
// loopback (passwordRoute); it spends the same buckets, and the name-probe
// allowance when the name turns out taken; and it hashes, in the anonymous
// pool, only after every check that costs nothing. The front door offers
// what these routes allow, by the store's predicates (AddressJoinOptions).

// DefaultServerName is the server's label when the operator names none
// (--server-name): what the front door shows, and a name no guest label and
// no permanent principal may take (issue #760).
const DefaultServerName = "conch"

// MaxServerNameLength bounds --server-name, in characters.
const MaxServerNameLength = 64

// joinSettingsBodyMaxBytes bounds PUT /v1/join/settings: MaxOpenChannels
// names of the longest channel name, escaped, fit with room to spare.
const joinSettingsBodyMaxBytes = 64 << 10

// ValidateServerName reports whether name is acceptable as --server-name:
// what the schema allows a display name, at most MaxServerNameLength
// characters, and not in a reserved namespace (issue #798). The server's name
// is reserved as a permanent name (#760), but a hide writes hidden-<id>
// without that check and the store gives guests their handles, so a server
// named in either namespace could share its name with a principal.
func ValidateServerName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("server name must not be blank")
	}
	if err := schema.ValidateDisplayName("server name", name, MaxServerNameLength); err != nil {
		return err
	}
	// The guest error is ErrNameReserved too, so it is asked about first.
	switch err := store.ReservedNamespace(names.KeysOf(name)); {
	case errors.Is(err, store.ErrGuestNameReserved):
		return errors.New("server name: names beginning with " + schema.ReservedGuestNameKeyPrefix + ", or with a look-alike of it, are reserved for guests")
	case err != nil:
		return errors.New("server name: names beginning with " + schema.HiddenPrincipalNamePrefix + ", or with a look-alike of it, are reserved for hidden accounts")
	}
	return nil
}

// serverName is the label the front door shows.
func (s *Server) serverName() string {
	if s.cfg.ServerName != "" {
		return s.cfg.ServerName
	}
	return DefaultServerName
}

// logServerNameHolders warns, once at start, about the permanent principals
// that hold the server's name (issue #760): names taken before it was
// reserved, or before --server-name changed to them. They are kept, and keep
// working; an operator may rename them. Ids only, as for the other name
// warnings: the names are in the database.
func (s *Server) logServerNameHolders(ctx context.Context) {
	ids, err := s.store.ServerNameHolders(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "join: find holders of the server's name failed", "error", err)
		return
	}
	if len(ids) > 0 {
		slog.WarnContext(ctx, "join: some existing principals hold the server's name, or one that looks the same; they are kept as they are, the name is refused to everyone else, and an operator may rename them",
			"principals", ids)
	}
}

// guestAddressBook remembers which address each visit this process admitted
// came from, for the per-address cap (review F13). It holds the address in
// limitKey's form, in memory only, like the rate limiter: a restart forgets
// it, so a restart lets each address start its cap afresh, the same trade
// the buckets make. The server-wide cap is in the database and is not
// affected.
type guestAddressBook struct {
	// admit is held across the per-address count and the commit, so two
	// admissions from one address cannot both count the place the other is
	// taking.
	admit sync.Mutex
	mu    sync.Mutex
	byKey map[string]map[int64]struct{}
	keyOf map[int64]string
}

// peers returns the visits admitted from key.
func (b *guestAddressBook) peers(key string) []int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int64, 0, len(b.byKey[key]))
	for id := range b.byKey[key] {
		out = append(out, id)
	}
	return out
}

func (b *guestAddressBook) add(key string, id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.byKey == nil {
		b.byKey, b.keyOf = map[string]map[int64]struct{}{}, map[int64]string{}
	}
	if b.byKey[key] == nil {
		b.byKey[key] = map[int64]struct{}{}
	}
	b.byKey[key][id] = struct{}{}
	b.keyOf[id] = key
}

// forget drops a visit that ended.
func (b *guestAddressBook) forget(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key, ok := b.keyOf[id]
	if !ok {
		return
	}
	delete(b.keyOf, id)
	delete(b.byKey[key], id)
	if len(b.byKey[key]) == 0 {
		delete(b.byKey, key)
	}
}

// soleAddress returns the visits of the one address every remembered visit
// came from, and false when they came from more than one, or there are none.
func (b *guestAddressBook) soleAddress() ([]int64, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.byKey) != 1 {
		return nil, false
	}
	for _, ids := range b.byKey {
		out := make([]int64, 0, len(ids))
		for id := range ids {
			out = append(out, id)
		}
		return out, true
	}
	return nil, false
}

// admitGuest starts a visit from the address key with admit, which the store
// runs in one transaction under every cap: the per-address cap counts the
// live visits among the peers it is given.
func (s *Server) admitGuest(key string, admit func(peers []int64) (store.AdmittedGuest, error)) (store.AdmittedGuest, error) {
	s.guestAddrs.admit.Lock()
	defer s.guestAddrs.admit.Unlock()
	g, err := admit(s.guestAddrs.peers(key))
	if err == nil {
		s.guestAddrs.add(key, g.Principal.ID)
	}
	return g, err
}

// guestsRemoved is the owner's decision of 2026-10-30 (issue #1005): guests
// are removed for now, turned off and hidden but not deleted. No route
// starts a visit (403 guests_disabled), none makes an entry point that
// admits one (409 join_policy_conflict), and no front door or preview
// offers one; the store turns off any stored setting that admitted guests
// when it is opened. What a visit already live needs stays: End visit, the
// operators' end, the guest list and conversion. A later issue brings guests
// back on top of ADR-013.
const guestsRemoved = true

func writeGuestsDisabled(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, schema.ErrorCodeGuestsDisabled, "guests cannot join here now")
}

// writeGuestsRemoved answers a route that would start a visit: guests are
// removed for now (issue #1005). Nothing about the request is read first, so
// the answer says nothing about a code, a label or the policy.
func writeGuestsRemoved(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, schema.ErrorCodeGuestsDisabled, "guests are turned off on this server for now")
}

// writeGuestsFull is 429 with no Retry-After: visits end on their own, at no
// time the server can promise.
func writeGuestsFull(w http.ResponseWriter) {
	writeError(w, http.StatusTooManyRequests, schema.ErrorCodeGuestsFull, "no more guests can join right now; try again later")
}

// handleJoinInfo serves GET /v1/join, exempt from authentication: the bare
// address's front door. It says what the address offers now, the server's
// label and the bounds a visit would have, and nothing else: no channel, no
// person, no count. It spends a preview token, as an invite preview does.
func (s *Server) handleJoinInfo(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.inviteLimits.takeAddress(false, addr, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	set, _, err := s.store.JoinSettings(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "join: read the joining policy failed", "error", err)
		writeInternalError(w)
		return
	}
	info := schema.JoinInfoV1{
		ServerName: s.serverName(),
		// POST /v1/login answers whenever authentication is on (#707); with
		// it off there is no account to sign in to (design §7.4).
		PasswordLogin:        s.cfg.authRequired(),
		GuestIdleSeconds:     set.GuestIdleSeconds,
		GuestAbsoluteSeconds: set.GuestAbsoluteSeconds,
		Passkeys:             s.passkeysOn(),
	}
	// With authentication off there is no identity to join as (design
	// §7.4): the address offers nothing and no voice. With it on, the
	// address offers an account while open sign-up is on and not paused,
	// never a guest, and voice always (ADR-013, issue #987).
	if s.cfg.authRequired() {
		info.Join = store.AddressJoinOptions(set)
		info.Voice = true
	}
	writeJSON(w, http.StatusOK, info)
}

// handleJoinGuest serves POST /v1/join/guest, exempt from authentication.
// The bare address never admits a guest (ADR-013, issue #987): it answers
// 403 guests_disabled always, whatever guests_enabled says and before the
// body is read, and starts no visit. Guests, when they return, come through
// guest links (#1004), not this route.
func (s *Server) handleJoinGuest(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusForbidden, schema.ErrorCodeGuestsDisabled, "the server's address admits no guests")
}

// handleRedeemInviteGuest serves POST /v1/invites/redeem-guest, exempt from
// authentication: Join as guest through an invite. It is redemption's order
// and limits: a malformed code is the same 404 as any invalid one, a bad
// label a 400 that says nothing about the code.
//
// Guests are removed for now (issue #1005): it answers 403 guests_disabled
// before the body is read, so it says nothing about any code, and neither
// starts a visit nor spends a use.
func (s *Server) handleRedeemInviteGuest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if guestsRemoved {
		writeGuestsRemoved(w)
		return
	}
	if !s.cfg.authRequired() {
		writeAccountsRequireAuth(w)
		return
	}
	// It takes a code, as every anonymous code route does, over HTTPS or
	// loopback only (design §7.2), and its answer is a bearer token.
	if !secureTransport(r, s.cfg.TrustedProxies) {
		writeGuestHTTPSRequired(w)
		return
	}
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.inviteLimits.takeAddress(true, addr, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	var req schema.RedeemInviteGuestRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if schema.ValidateInviteCode(req.Code) != nil {
		writeInviteInvalid(w)
		return
	}
	if req.Validate() != nil {
		writeGuestLabelInvalid(w)
		return
	}
	if limit, ok, retry := s.inviteLimits.takeGlobal(s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	g, err := s.admitGuest(limitKey(addr), func(peers []int64) (store.AdmittedGuest, error) {
		return s.store.RedeemInviteGuest(ctx, store.HashInviteCode(req.Code),
			store.GuestEntry{Label: req.Label, ServerName: s.serverName(), AddressPeers: peers}, s.now())
	})
	if err != nil {
		s.inviteLimits.refundGlobal(s.now())
	}
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		// The link names a temporary room (issue #3235). Said only to the
		// holder of a good code.
		s.refuseRoom(w, r, room)
	case errors.Is(err, store.ErrInviteInvalid):
		s.auditRedeemRefused(r, schema.ErrorCodeInviteInvalid)
		writeInviteInvalid(w)
	case errors.Is(err, store.ErrInvitesPaused):
		writeInvitesPaused(w)
	case errors.Is(err, store.ErrGuestsDisabled):
		writeGuestsDisabled(w)
	case errors.Is(err, store.ErrGuestsFull):
		writeGuestsFull(w)
	case errors.Is(err, store.ErrGuestLabelInvalid):
		writeGuestLabelInvalid(w)
	case err != nil:
		slog.ErrorContext(ctx, "join: guest visit through an invite failed", "error", err)
		writeInternalError(w)
	default:
		s.writeGuestJoined(ctx, w, g)
	}
}

// handleJoinAccount serves POST /v1/join/account, exempt from
// authentication: Create an account from the bare address, name and
// password together (issue #711, design §3.1). The order is part of the
// contract, and every check that costs nothing comes before the hash: the
// transport (passwordRoute); the per-address limit before the body is read;
// a bad name or password a 400; the policy (403 joining_closed or
// joining_paused); the name-probe allowance and the name (409
// principal_exists, which spends a probe); then the hash, in the anonymous
// pool and outside any transaction; the server-wide limit last, given back
// when the store refuses. The store reads the policy, the open channels and
// the name again in the transaction that makes the account, and makes it
// with its password, or nothing.
func (s *Server) handleJoinAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.passwordRoute(w, r) {
		return
	}
	addr := clientAddr(r, s.cfg.TrustedProxies)
	if limit, ok, retry := s.inviteLimits.takeAddress(true, addr, s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	var req schema.JoinAccountRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	// The schema's messages name the rule broken, never the name or the
	// password sent.
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	password, ok := s.accountPassword(w, req.Password, req.Name)
	if !ok {
		return
	}
	switch err := s.store.CheckJoinAccount(ctx); {
	case err != nil && s.writeJoinAccountRefused(w, err):
		return
	case err != nil:
		slog.ErrorContext(ctx, "join: account policy check failed", "error", err)
		writeInternalError(w)
		return
	}
	if !s.nameIsFree(w, r, addr, 0, req.Name) {
		return
	}
	record, err := s.passwords.hashIn(ctx, s.passwords.anonymous, password)
	if err != nil {
		writeHashFailed(w, r, err)
		return
	}
	// The hash has run: the write and what follows finish even if the
	// caller has gone, so the work is never done for nothing.
	ctx = context.WithoutCancel(ctx)
	if limit, ok, retry := s.inviteLimits.takeGlobal(s.now()); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, 0, addr)
		return
	}
	if s.beforePasswordWrite != nil {
		s.beforePasswordWrite()
	}
	acct, err := s.store.JoinAsAccount(ctx, req.Name, record, s.now())
	if err != nil {
		s.inviteLimits.refundGlobal(s.now())
		if errors.Is(err, store.ErrDuplicate) {
			s.logins.spendNameProbe(addr, s.now())
		}
		if !s.writeJoinAccountRefused(w, err) {
			slog.ErrorContext(ctx, "join: account failed", "error", err)
			writeInternalError(w)
		}
		return
	}
	for _, ch := range acct.Channels {
		s.events.notifyChannelRoster(ch.ID)
	}
	// A new principal has no socket open yet; this covers a later route
	// that adds an existing one (issue #1027).
	s.events.notifyChannelsChanged(acct.Principal.ID)
	// A new member, in the default channels they joined (design §13.6).
	s.directoryPrincipalChanged(ctx, acct.Principal.ID, nil)
	slog.InfoContext(ctx, "join: account created", "principal", acct.Principal.ID)
	writeSecretJSON(w, http.StatusCreated, schema.JoinAccountResponseV1{
		Principal:  principalFromStore(acct.Principal),
		Credential: acct.Credential,
		Token:      acct.Token,
		Channels:   acct.Channels,
	})
}

// writeJoinAccountRefused answers a refusal of an account from the bare
// address, or of a conversion, that the store gave for the policy or the
// name, and reports whether err was one.
func (s *Server) writeJoinAccountRefused(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, store.ErrJoiningClosed):
		writeError(w, http.StatusForbidden, schema.ErrorCodeJoiningClosed, "accounts cannot be made here now")
	case errors.Is(err, store.ErrJoiningPaused):
		writeError(w, http.StatusForbidden, schema.ErrorCodeJoiningPaused, "joining is paused on this server")
	case errors.Is(err, store.ErrNameReserved):
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, nameReservedMessageFor(err))
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, schema.ErrorCodePrincipalExists, "that name is taken; choose another")
	case errors.Is(err, store.ErrNameInvalid):
		// A name of nothing a reader can see (issue #441).
		writeError(w, http.StatusBadRequest, "invalid_request", "the name is not acceptable")
	default:
		return false
	}
	return true
}

// nameIsFree is the name check the routes that make an account with a
// password make before they hash (issue #711): the name-probe allowance
// (design §8: five answers of principal_exists an hour), then whether name
// could be claimed by self now. A taken or reserved name spends a probe and
// is answered 409 principal_exists. The allowance is addr's for an anonymous
// caller (self 0), shared with the invite redemption; a guest converting
// (self its principal) spends its own and the one the conversions from its
// address share (peekConversionNameProbe), so that an anonymous caller
// behind the same address cannot spend it and cycling guests gains nothing. It writes the answer and reports false when
// the request stops here.
func (s *Server) nameIsFree(w http.ResponseWriter, r *http.Request, addr netip.Addr, self int64, name string) bool {
	peek := func() (inviteLimit, bool, time.Duration) { return s.logins.peekNameProbe(addr, s.now()) }
	spend := func() { s.logins.spendNameProbe(addr, s.now()) }
	if self != 0 {
		peek = func() (inviteLimit, bool, time.Duration) {
			return s.logins.peekConversionNameProbe(self, addr, s.now())
		}
		spend = func() { s.logins.spendConversionNameProbe(self, addr, s.now()) }
	}
	if limit, ok, retry := peek(); !ok {
		s.refuseInviteRateLimited(w, r, limit, retry, self, addr)
		return false
	}
	err := s.store.CheckNameFree(r.Context(), name, self)
	if err == nil {
		return true
	}
	if errors.Is(err, store.ErrDuplicate) {
		spend()
	}
	if !s.writeJoinAccountRefused(w, err) {
		slog.ErrorContext(r.Context(), "join: name check failed", "error", err)
		writeInternalError(w)
	}
	return false
}

func writeGuestHTTPSRequired(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, schema.ErrorCodeHTTPSRequired,
		"a guest visit starts only over HTTPS; behind a reverse proxy, name it with --trusted-proxies")
}

func writeGuestLabelInvalid(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "invalid_request", "the label is not acceptable")
}

// writeGuestJoined answers a visit that started: the principal, the visit,
// its one credential and its token, no-store, and the channels it joined.
// Joining starts no voice: the guest asks for a voice session as anyone
// does, so no microphone opens as a side effect (design §3.1).
func (s *Server) writeGuestJoined(ctx context.Context, w http.ResponseWriter, g store.AdmittedGuest) {
	for _, ch := range g.Channels {
		s.events.notifyChannelRoster(ch.ID)
	}
	s.events.notifyChannelsChanged(g.Principal.ID)
	slog.InfoContext(ctx, "join: guest visit started", "principal", g.Principal.ID, "origin", string(g.Visit.Origin))
	writeSecretJSON(w, http.StatusCreated, schema.JoinGuestResponseV1{
		Principal:  principalFromStore(g.Principal),
		Guest:      s.guestV1(ctx, g.Visit),
		Credential: g.Credential,
		Token:      g.Token,
		Channels:   g.Channels,
	})
}

// operatorGuestCaller is the check the operator guest routes start with:
// with authentication off there is no guest and no operator (design §7.4).
// The route table has already refused anyone who is not an operator.
func (s *Server) operatorGuestCaller(w http.ResponseWriter, r *http.Request) (store.Principal, bool) {
	if !s.cfg.authRequired() {
		writeAccountsRequireAuth(w)
		return store.Principal{}, false
	}
	caller, ok := callerFrom(r.Context())
	if !ok {
		writeUnauthenticated(w)
		return store.Principal{}, false
	}
	return caller, true
}

// joinSettingsResponse is the answer of both settings routes, as caller
// sees it: without manage_channels, open_channels lists only the channels
// caller is in and counts the rest in other_open_channels (ADR-014 design
// §7.3, SF-1).
func (s *Server) joinSettingsResponse(ctx context.Context, caller store.Principal, st store.JoinState) (schema.JoinSettingsResponseV1, error) {
	sight, err := s.channelSightFor(ctx, caller)
	if err != nil {
		return schema.JoinSettingsResponseV1{}, err
	}
	// Whether any channel is a default channel is told before the list is
	// cut to what caller sees: the warning is about the server.
	noDefault := len(st.DefaultChannels) == 0
	defaults := make([]schema.InviteChannelV1, 0, len(st.DefaultChannels))
	for _, c := range st.DefaultChannels {
		if sight.all || sight.seesName(c.Name) {
			defaults = append(defaults, c)
		}
	}
	if !sight.all {
		shown := make([]string, 0, len(st.Settings.OpenChannels))
		for _, name := range st.Settings.OpenChannels {
			if sight.seesName(name) {
				shown = append(shown, name)
				continue
			}
			st.Settings.OtherOpenChannels++
		}
		st.Settings.OpenChannels = shown
	}
	out := schema.JoinSettingsResponseV1{Settings: st.Settings, ServerName: s.serverName(), LiveGuests: int64(st.LiveGuests),
		Warnings: []schema.JoinWarning{}, DefaultChannels: defaults}
	if noDefault {
		// A member link or open sign-up would make a member who is in
		// nothing (ADR-013, issue #987).
		out.Warnings = append(out.Warnings, schema.JoinWarningNoDefaultChannel)
	}
	if !st.Settings.GuestsEnabled && st.LiveGuests > 0 {
		out.Warnings = append(out.Warnings, schema.JoinWarningLiveGuestsRemain)
	}
	if st.Settings.GuestsEnabled && len(s.cfg.TrustedProxies) == 0 {
		out.Warnings = append(out.Warnings, schema.JoinWarningTrustedProxyUnset)
	}
	if st.LiveGuests >= 2 {
		if ids, ok := s.guestAddrs.soleAddress(); ok {
			if n, err := s.store.LiveGuestsAmong(ctx, ids); err == nil && n == st.LiveGuests {
				out.Warnings = append(out.Warnings, schema.JoinWarningOneAddress)
			}
		}
	}
	if st.ReservedNames > 0 {
		out.Warnings = append(out.Warnings, schema.JoinWarningReservedNamesInUse)
	}
	if st.ServerNameHolders > 0 {
		out.Warnings = append(out.Warnings, schema.JoinWarningServerNameInUse)
	}
	if !openSignupOn(st.Settings) {
		// Invite-only, but members can still make member links (Permissions
		// V2 B1, design §4.3). Told here, to the authenticated reader of the
		// settings, and never in GET /v1/join (handleJoinInfo): no fact
		// derived from a cell reaches an unauthenticated reader.
		doc, err := s.store.Permissions(ctx)
		if err != nil {
			return schema.JoinSettingsResponseV1{}, err
		}
		if memberCell(doc.Rows, schema.PermMakeMemberLinks) {
			out.Warnings = append(out.Warnings, schema.JoinWarningMembersCanInvite)
		}
	}
	return out, nil
}

// writeJoinSettings answers either settings route with st as caller sees it.
func (s *Server) writeJoinSettings(w http.ResponseWriter, r *http.Request, caller store.Principal, st store.JoinState) {
	out, err := s.joinSettingsResponse(r.Context(), caller, st)
	if err != nil {
		slog.ErrorContext(r.Context(), "join: build the settings answer failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleGetJoinSettings serves GET /v1/join/settings: the joining policy,
// the live visits and the warnings that apply.
func (s *Server) handleGetJoinSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.operatorGuestCaller(w, r)
	if !ok {
		return
	}
	st, err := s.store.JoinState(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "join: read settings failed", "error", err)
		writeInternalError(w)
		return
	}
	s.writeJoinSettings(w, r, caller, st)
}

// handlePutJoinSettings serves PUT /v1/join/settings: an operator changes
// the joining policy. The store applies, checks and audits it in one
// transaction. Turning guests off ends no visit; the answer says how many
// remain and warns, and End all guest visits ends them.
func (s *Server) handlePutJoinSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.operatorGuestCaller(w, r)
	if !ok {
		return
	}
	var req schema.PutJoinSettingsRequestV1
	if !decodeBoundedBody(w, r, &req, joinSettingsBodyMaxBytes) {
		return
	}
	// Guests are removed for now (issue #1005): the store refuses
	// guests_enabled true and the guest modes as a conflict, 409.
	s.authorityWriteGap()
	st, err := s.store.PutJoinSettings(ctx, auditActor(ctx), caller.ID, req)
	var refused *store.JoinSettingsError
	var denied *store.PermissionError
	var lacking *store.DeciderLacksManageMembersError
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		// A temporary room is no approval channel (issue #3234), and no
		// default one (issue #3235).
		s.refuseRoom(w, r, room)
	case errors.As(err, &lacking):
		// The link-request channel (issue #2949) has a decider who could not
		// make the link themselves: the #2307 check. The names are shown to
		// the writer, who is in the channel or holds manage_channels.
		names := make([]string, len(lacking.Principals))
		for i, p := range lacking.Principals {
			names[i] = p.Name
		}
		writeError(w, http.StatusConflict, "decider_lacks_manage_members",
			"the link-request channel has deciders who do not hold manage_members: "+strings.Join(names, ", ")+"; remove their can_decide there or grant them the permission")
	case errors.As(err, &refused) && errors.Is(err, store.ErrJoinPolicyConflict):
		writeError(w, http.StatusConflict, schema.ErrorCodeJoinPolicyConflict, refused.Reason)
	case errors.As(err, &refused):
		writeError(w, http.StatusBadRequest, "invalid_request", refused.Reason)
	case errors.Is(err, store.ErrChannelSettingsConflict):
		// A private channel named in open_channels: a default channel must
		// be public, and listing one no longer makes it so (issue #987).
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelSettingsConflict, "an open channel must be public: make it public first, or leave it out")
	case errors.Is(err, store.ErrChannelArchiveDefault):
		// An archived channel is never a default channel (issue #844): an
		// open_channels entry naming one is refused, and nothing changes.
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelArchiveDefault, "an archived channel cannot be a default channel: restore it first")
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		// The resulting state admits people to a channel the writer is not
		// in, and it lacks manage_channels (ADR-014 design §7.3).
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
	case err != nil:
		slog.ErrorContext(ctx, "join: write settings failed", "error", err)
		writeInternalError(w)
	default:
		slog.InfoContext(ctx, "join: settings changed", "principal", caller.ID,
			"guests_enabled", st.Settings.GuestsEnabled, "open_joining", string(st.Settings.OpenJoining), "live_guests", st.LiveGuests)
		// A channel listed in open_channels is a default channel, which
		// setDefaultChannelTx makes public: the implicit grant of the agent
		// that created it follows the new visibility (issue #3152), so its
		// subscriptions are checked again before the answer.
		for _, name := range st.Settings.OpenChannels {
			ch, err := s.store.ChannelByName(ctx, name)
			if err != nil {
				slog.ErrorContext(ctx, "join: read an open channel failed", "error", err)
				continue
			}
			s.ownedChannelCeilingMoved(ctx, ch.ID)
		}
		s.writeJoinSettings(w, r, caller, st)
	}
}

// handleListGuests serves GET /v1/guests: one page of visits, newest first,
// by ?state= (default active), ?origin=, ?before= and ?limit=.
func (s *Server) handleListGuests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, ok := s.operatorGuestCaller(w, r); !ok {
		return
	}
	q := r.URL.Query()
	f := store.GuestFilter{State: schema.GuestStateActive, Limit: schema.DefaultListGuestsLimit}
	if v := q.Get("state"); v != "" {
		if !schema.GuestState(v).Valid() {
			writeError(w, http.StatusBadRequest, "invalid_request", "state must be one of: "+strings.Join(schema.Vocabularies["GuestState"], ", "))
			return
		}
		f.State = schema.GuestState(v)
	}
	if v := q.Get("origin"); v != "" {
		if !schema.GuestOrigin(v).Valid() {
			writeError(w, http.StatusBadRequest, "invalid_request", "origin must be one of: "+strings.Join(schema.Vocabularies["GuestOrigin"], ", "))
			return
		}
		f.Origin = schema.GuestOrigin(v)
	}
	if v := q.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_request", "before must be a positive integer")
			return
		}
		f.Before = n
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > schema.MaxListGuestsLimit {
			writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("limit must be between 1 and %d", schema.MaxListGuestsLimit))
			return
		}
		f.Limit = n
	}
	visits, more, err := s.store.ListGuests(ctx, f)
	if err != nil {
		slog.ErrorContext(ctx, "join: list guests failed", "error", err)
		writeInternalError(w)
		return
	}
	out := schema.ListGuestsResponseV1{Guests: make([]schema.GuestAdminV1, 0, len(visits))}
	for _, v := range visits {
		out.Guests = append(out.Guests, v.Admin())
	}
	if more && len(visits) > 0 {
		out.NextBefore = visits[len(visits)-1].PrincipalID
	}
	writeJSON(w, http.StatusOK, out)
}

// handleEndGuest serves POST /v1/guests/{id}/end: an operator ends one
// visit, as End visit does, with reason operator. A principal that never
// was a guest is 404 not_a_guest; a visit already ended or converted is 409
// guest_ended.
func (s *Server) handleEndGuest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.operatorGuestCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	// The operator's client may go; the end must still finish.
	s.authorityWriteGap()
	v, err := s.store.EndGuestVisit(context.WithoutCancel(ctx), auditActor(ctx), id, schema.GuestEndOperator)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	switch {
	case errors.Is(err, store.ErrNotAGuest):
		writeError(w, http.StatusNotFound, schema.ErrorCodeNotAGuest, "no guest visit has that id")
	case errors.Is(err, store.ErrGuestEnded):
		writeError(w, http.StatusConflict, schema.ErrorCodeGuestEnded, "the visit has already ended")
	case err != nil:
		slog.ErrorContext(ctx, "join: end guest failed", "principal", id, "error", err)
		writeInternalError(w)
	default:
		writeJSON(w, http.StatusOK, schema.EndGuestResponseV1{Guest: v.Admin()})
	}
}

// handleEndGuests serves POST /v1/guests/end: End all guest visits, or those
// of one origin or invite. dry_run is required: true lists whom it would
// end, false ends them, at most schema.MaxEndGuests a call, and says how
// many more there are. Converted members are never selected.
func (s *Server) handleEndGuests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := s.operatorGuestCaller(w, r)
	if !ok {
		return
	}
	var req schema.EndGuestsRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", strings.TrimPrefix(err.Error(), "schema: "))
		return
	}
	sel := store.GuestSelector{Origin: req.Origin, InviteID: req.InviteID}
	dry := *req.DryRun
	// Not cut short by a dropped connection: half of the visits ended, unseen,
	// is the outcome this route exists to avoid.
	refs, remaining, err := s.store.EndGuests(context.WithoutCancel(ctx), auditActor(ctx), sel, schema.MaxEndGuests, dry)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "join: end guests failed", "dry_run", dry, "error", err)
		writeInternalError(w)
		return
	}
	out := schema.EndGuestsResponseV1{DryRun: dry, Count: len(refs), Guests: make([]schema.GuestRefV1, 0, len(refs)), Remaining: remaining}
	for _, g := range refs {
		out.Guests = append(out.Guests, schema.GuestRefV1{ID: g.ID, Handle: g.Handle})
	}
	if !dry {
		slog.InfoContext(ctx, "join: guest visits ended", "count", len(refs), "remaining", remaining)
	}
	writeJSON(w, http.StatusOK, out)
}
