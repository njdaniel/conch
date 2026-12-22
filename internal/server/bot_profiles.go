package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Server chatbots, slice SB2 (issue #2925, epic #2915; ADR-023,
// docs/design/server-chatbots.md §2.1, §2.2(3) and §2.5; threat model T5, T6
// and T13): the bot profile routes, the server-wide bot gate generation, the
// hub drop, and deny-all.
//
// Deny-all. Until SB3 opens the disposition table of design §2.2(1), a
// principal with a bot profile (a profiled bot) is refused on every route and
// every MCP tool with bot_route, and a disabled one with bot_disabled, each
// audited as access_denied. The one exception is GET /v1/bots/me
// (botAllowedRoutes), which returns the bot's own profile and channel list
// and no channel content: it is how a worker learns it is a bot at all
// (design §2.1). The refusal is applied at each identity-resolving dispatch
// point: the REST route builder (applyBotPolicy), the MCP tool guard
// (newAgentScope), hook ingest (handleIngestHook and the store's insert), and
// every socket's admission, after its hub subscription is registered
// (botSocketRefusal).

// botAllowedRoutes are the routes a profiled, enabled bot may use while SB2's
// deny-all stands. TestBotDenyAllWalksTheRegistries pins it.
var botAllowedRoutes = map[string]bool{
	"GET /v1/bots/me": true,
}

// botGate is the server-wide bot gate state of design §2.2(3): a generation
// and a count of changes in flight, updated together under one mutex (a
// seqlock). A change brackets its transaction with begin and the function
// begin returns; a frame gate (SB3) takes a snapshot before its store read
// and sends only while current says its stamp still holds. The zero value is
// ready to use.
type botGate struct {
	mu       sync.Mutex
	gen      uint64
	inFlight int
}

// botGateStamp is what a frame gate read before its store read: the
// generation, and whether no change was in flight then.
type botGateStamp struct {
	gen    uint64
	stable bool
}

// begin marks a change in flight: it bumps the generation and counts the
// change, before the change's transaction runs. The function it returns,
// which the caller defers, bumps the generation again and uncounts it, after
// the transaction commits or rolls back. So a frame gated before or during
// the change can never be sent (its stamp is old or unstable), and only
// frames gated afterwards, against committed state, pass.
func (g *botGate) begin() func() {
	g.mu.Lock()
	g.gen++
	g.inFlight++
	g.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			g.gen++
			g.inFlight--
			g.mu.Unlock()
		})
	}
}

// snapshot is the gate's read, taken before its store read.
func (g *botGate) snapshot() botGateStamp {
	g.mu.Lock()
	defer g.mu.Unlock()
	return botGateStamp{gen: g.gen, stable: g.inFlight == 0}
}

// current is the send check: the stamp was stable, no change has begun
// since, and none is in flight now.
func (g *botGate) current(st botGateStamp) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return st.stable && st.gen == g.gen && g.inFlight == 0
}

// dropBotSubscriptions closes every socket a bot holds, on every channel and
// of every kind (v0, v1, v2, events), after a profile write commits (design
// §2.2(3)): attaching a profile, changing it, or disabling it. A reconnect
// meets admission (botSocketRefusal), which refuses a profiled bot until SB3.
// The write may have ended the bot's sessions, so rosters are told.
func (s *Server) dropBotSubscriptions(id int64) {
	s.hub.DropPrincipalAll(id)
	s.events.dropPrincipalAll(id)
	s.person.dropPrincipalAll(id)
	s.events.notifyRosters()
}

// botRefusal is the refusal a principal gets for being a profiled bot on an
// entry point that refuses one (deny-all): bot_disabled when its profile is
// disabled, bot_route when it is enabled and allowed is false, and nil
// otherwise. A store failure is an error, and callers refuse on it (fail
// closed).
func (s *Server) botRefusal(ctx context.Context, principalID int64, allowed bool) (*schema.Error, error) {
	bot, err := s.store.BotStatus(ctx, principalID)
	if err != nil {
		return nil, err
	}
	switch {
	case !bot.Profiled:
		return nil, nil
	case !bot.Enabled:
		return &schema.Error{Code: schema.ErrorCodeBotDisabled, Message: "this bot is disabled"}, nil
	case !allowed:
		return &schema.Error{Code: schema.ErrorCodeBotRoute, Message: "this route is not open to a server bot"}, nil
	}
	return nil, nil
}

// applyBotPolicy wraps a route's handler with deny-all for profiled bots. It
// runs after authentication, so the caller is known; with no caller (AuthOff
// or an exempt route) or a caller who is not an agent it does nothing. A
// refusal is 403, audited as access_denied with the reason.
func (s *Server) applyBotPolicy(rt route, next http.Handler) http.Handler {
	allowed := botAllowedRoutes[rt.pattern]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := callerFrom(r.Context())
		if !ok || caller.Kind != store.PrincipalAgent {
			next.ServeHTTP(w, r)
			return
		}
		refusal, err := s.botRefusal(r.Context(), caller.ID, allowed)
		if err != nil {
			slog.ErrorContext(r.Context(), "bots: read bot status failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		if refusal != nil {
			s.refuseBot(w, r, caller.ID, refusal)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// refuseBot writes refusal as a 403, audited as access_denied with its code
// as the reason (TM T13).
func (s *Server) refuseBot(w http.ResponseWriter, r *http.Request, principalID int64, refusal *schema.Error) {
	subject := r.Pattern
	if subject == "" {
		subject = "<unmatched>"
	}
	s.auditAgentDenial(r.Context(), principalID, subject, "", 0, refusal.Code)
	writeError(w, http.StatusForbidden, refusal.Code, refusal.Message)
}

// botSocketRefused is a socket's admission check for profiled bots (design
// §2.2(3), "Admission"), called after the socket's hub subscription is
// registered: an upgrade racing a profile write is then either closed by
// dropBotSubscriptions or refused here. Until SB3 every socket kind refuses
// a profiled bot. It reports whether it wrote a refusal.
func (s *Server) botSocketRefused(w http.ResponseWriter, r *http.Request, principalID int64) bool {
	if principalID <= 0 {
		return false
	}
	refusal, err := s.botRefusal(r.Context(), principalID, false)
	if err != nil {
		slog.ErrorContext(r.Context(), "bots: read bot status failed", "principal", principalID, "error", err)
		writeInternalError(w)
		return true
	}
	if refusal != nil {
		s.refuseBot(w, r, principalID, refusal)
		return true
	}
	return false
}

// handlePutBotProfile serves PUT /v1/principals/{id}/bot-profile
// (manage_members, with recent re-auth): a full replacement of an agent's bot
// profile. The write runs inside the bot gate generation and drops the bot's
// sockets after it commits, whatever it changed (design §2.2(3)).
func (s *Server) handlePutBotProfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	var req schema.PutBotProfileRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be a bot profile with enabled set")
		return
	}
	// The validation errors name the field and the rule, never the value.
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, _ := callerFrom(ctx)
	res, err := s.putBotProfileGated(ctx, id, req)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	var policy *store.BotManifestPolicyError
	switch {
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case errors.Is(err, store.ErrPrincipalNotAgent):
		writeError(w, http.StatusConflict, "principal_not_agent", "principal is not an agent: only an agent can be a server bot")
		return
	case errors.As(err, &policy):
		writeError(w, http.StatusBadRequest, schema.ErrorCodeBotManifestPolicy, "the agent's manifest breaks the server bot rules: "+policy.Reason)
		return
	case errors.Is(err, store.ErrManifestActorNotHuman):
		writeError(w, http.StatusForbidden, "forbidden", "only a person writes a bot profile")
		return
	case err != nil:
		slog.ErrorContext(ctx, "bots: put profile failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	s.dropBotSubscriptions(id)
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, res.Profile)
}

// putBotProfileGated is the store write inside the bot gate generation: the
// change is counted in flight before the transaction begins, and ended, by a
// defer, after it commits or rolls back (design §2.2(3)).
func (s *Server) putBotProfileGated(ctx context.Context, id int64, req schema.PutBotProfileRequestV1) (store.BotProfileWrite, error) {
	defer s.bots.begin()()
	return s.store.PutBotProfile(ctx, auditActor(ctx), id, req, s.now())
}

// handleGetBotProfile serves GET /v1/principals/{id}/bot-profile
// (manage_members).
func (s *Server) handleGetBotProfile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	profile, err := s.store.BotProfile(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "bot_profile_not_found", "this principal has no bot profile")
		return
	case err != nil:
		slog.ErrorContext(ctx, "bots: read profile failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, profile)
}

// writeBotNotFound is the one answer of GET /v1/bots/{id} for an id that is
// not a bot the caller shares a channel with, byte for byte the same for an
// unknown id, a principal with no profile and a bot elsewhere.
func writeBotNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "bot_not_found", "bot not found")
}

// handleGetBot serves GET /v1/bots/{id}, the public disclosure (design §2.1,
// §2.5): the bot's profile, to anyone who shares a channel with it.
func (s *Server) handleGetBot(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		// A malformed id is no bot either: the same answer as an unknown one.
		writeBotNotFound(w)
		return
	}
	// Who may see it is decided before the profile is read, so an answer
	// never depends on whether a profile exists for an id the caller cannot
	// see. With no caller (AuthOff) every profile is public, as every other
	// read is.
	if caller, authed := callerFrom(ctx); authed {
		shares, err := s.store.BotSharesChannel(ctx, id, caller.ID)
		if err != nil {
			slog.ErrorContext(ctx, "bots: check shared channel failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		if !shares {
			writeBotNotFound(w)
			return
		}
	}
	profile, err := s.store.BotProfile(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeBotNotFound(w)
		return
	case err != nil:
		slog.ErrorContext(ctx, "bots: read profile failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, profile)
}

// handleGetBotsMe serves GET /v1/bots/me on a bot's own credential: its
// profile and its eligible channels with their policy (design §2.1). A
// caller with no profile is told it is not a bot; a disabled bot never gets
// here (applyBotPolicy refuses it with bot_disabled).
func (s *Server) handleGetBotsMe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		// No caller (AuthOff) is nobody, and so no bot.
		writeBotNotFound(w)
		return
	}
	profile, err := s.store.BotProfile(ctx, caller.ID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeBotNotFound(w)
		return
	case err != nil:
		slog.ErrorContext(ctx, "bots: read own profile failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	channels, err := s.store.BotChannels(ctx, caller.ID)
	if err != nil {
		slog.ErrorContext(ctx, "bots: list channels failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.BotsMeResponseV1{Profile: profile, Channels: channels})
}
