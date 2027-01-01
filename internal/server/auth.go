package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Authentication for the REST and WebSocket surface (issue #89, ADR-003).
//
// Under AuthRequired one middleware wraps the whole mux: every route that is
// not explicitly exempt in the route table must present a live bearer
// credential in the Authorization header, and the principal it resolves to is
// carried in the request context. Nothing here ever logs, audits, or echoes a
// token. Under AuthOff none of this runs and handlers behave as they did
// before: no credential is read and no principal is in the context.

// AuthMode selects whether REST and WebSocket requests must authenticate.
type AuthMode string

const (
	// AuthOff leaves REST and WebSocket open to anyone who can reach the
	// port. It must be chosen explicitly; it is never a default.
	AuthOff AuthMode = "off"
	// AuthRequired requires a bearer credential on every non-exempt route.
	// It is what an unset mode means.
	AuthRequired AuthMode = "required"
)

// ParseAuthMode validates a --auth / CONCHD_AUTH value. Anything other than
// "off" or "required" is an error.
func ParseAuthMode(s string) (AuthMode, error) {
	switch m := AuthMode(s); m {
	case AuthOff, AuthRequired:
		return m, nil
	}
	return "", fmt.Errorf("invalid auth mode %q, want %q or %q", s, AuthOff, AuthRequired)
}

// authRequired reports whether cfg demands authentication. It fails closed:
// only an explicit "off" disables it, so an unset mode (a zero-value Config)
// and an unrecognized one that slipped past ParseAuthMode both require
// credentials (issue #92).
func (c Config) authRequired() bool {
	return c.AuthMode != AuthOff
}

// access is the authorization class of a route under AuthRequired. The zero
// value is accessAuthenticated, so a route added without a decision still
// requires a credential and is never accidentally open.
type access int

const (
	// accessAuthenticated: any valid credential, human or agent, any role.
	accessAuthenticated access = iota
	// accessOperator: valid credential whose principal has the operator role.
	accessOperator
	// accessOwner: valid credential whose principal is an operator holding the
	// owner mark (issue #790, ADR-010 §3.1, §5.2).
	accessOwner
	// accessChannelManager: valid human credential whose principal is an
	// operator or a member of the channel addressed by {channel} or {id}
	// holding manages = 1 (issues #790, #791, ADR-010 §3.2, §5.2).
	accessChannelManager
	// accessOperatorOrSelf: authenticated; the handler additionally requires
	// manage_members or that the caller is the principal named in the path.
	accessOperatorOrSelf
	// accessPermission: valid credential whose principal holds the route's
	// permission (route.perm) by can() (ADR-014, docs/design/admin-roles.md
	// §7.2). An owner always does; an agent never does. A caller whose role
	// cannot hold it (a member or an agent: rows 7-11 are fixed off for
	// them) gets the answer the route gave before ADR-014, byte for byte
	// (403 forbidden, route.memberRefusal); an operator without it gets 403
	// permission_denied naming it.
	accessPermission
	// accessExempt: the middleware does not authenticate the route. Only
	// routes that carry their own authentication (or none by design) may use it.
	accessExempt
)

// route is one entry of the server's route table, the single source of truth
// for both mux registration and the authentication policy.
type route struct {
	pattern string
	access  access
	handler http.Handler
	// acceptsTicket opts the route in to ?ticket= authentication (issue
	// #270). It is false unless a route says otherwise, and on a route that
	// is false the parameter is never read.
	acceptsTicket bool
	// perm is the permission an accessPermission route needs (needs); unset
	// on every other class.
	perm schema.Permission
	// memberRefusal is the message an accessPermission route gives a caller
	// whose role cannot hold perm: what it said before ADR-014, when the
	// route was an operator route ("operator role required", the default)
	// or an owner route ("owner required").
	memberRefusal string
	// previewable admits the Conch-Preview-As header (issue #1515, design
	// docs/design/permission-preview.md §4.3). Off for every route but the
	// short list of reads TestPreviewableRoutesAreReads pins.
	previewable bool
	// agent is the route's decision for an agent caller, and breakGlass its
	// decision for a break-glass caller (route_agent_policy.go, issue
	// #3145). Both are set on every route by policy; TestRouteTable fails a
	// route that leaves either unset.
	agent      agentPolicy
	breakGlass breakGlassPolicy
	// roomPolicy is the route's decision for a temporary room
	// (route_room_policy.go, issue #3232), set by room on every route that
	// takes a channel.
	roomPolicy roomPolicy
}

// asPreviewable marks rt as one of the reads an administrator may make as a
// member, with the header. It is the whole of preview's read-only argument:
// a route without it answers the header 403 preview_read_only. (A Go struct
// cannot have a field and a method of one name, so the builder is not
// called previewable.)
func (rt route) asPreviewable() route {
	rt.previewable = true
	return rt
}

// needs makes rt an accessPermission route needing perm. It is a method on
// the rt(...) value so that routes.go still lists every route as rt("...",
// the form the end-to-end checks read it in.
func (rt route) needs(perm schema.Permission) route {
	rt.access = accessPermission
	rt.perm = perm
	if rt.memberRefusal == "" {
		rt.memberRefusal = "operator role required"
	}
	return rt
}

// wasOwnerRoute keeps the member answer of a route that was accessOwner
// before ADR-014 ("owner required"), so that it does not change.
func (rt route) wasOwnerRoute() route {
	rt.memberRefusal = "owner required"
	return rt
}

type callerKey struct{}

// withCaller returns ctx carrying the authenticated principal.
func withCaller(ctx context.Context, p store.Principal) context.Context {
	return context.WithValue(ctx, callerKey{}, p)
}

// callerFrom returns the authenticated principal, if any. It reports false
// under AuthOff and on exempt routes.
func callerFrom(ctx context.Context) (store.Principal, bool) {
	p, ok := ctx.Value(callerKey{}).(store.Principal)
	return p, ok
}

type credentialIDKey struct{}

// withCredentialID returns ctx carrying the id of the credential the request
// authenticated with, so later code can re-check that one credential without
// a second token lookup. The token itself is never stored in the context.
// The store is given the same id (store.WithActingCredential), so a
// membership write judges an add made with a credential someone else issued
// as the issuer's as well (issue #3147).
func withCredentialID(ctx context.Context, id int64) context.Context {
	return context.WithValue(store.WithActingCredential(ctx, id), credentialIDKey{}, id)
}

// credentialIDFrom returns the authenticating credential's id. It reports
// false under AuthOff and on exempt routes.
func credentialIDFrom(ctx context.Context) (int64, bool) {
	id, ok := ctx.Value(credentialIDKey{}).(int64)
	return id, ok
}

// auditActor is the audit actor for an administrative write made in ctx: the
// authenticated caller as "principal:<id>", or "system" when there is no
// caller (AuthOff).
func auditActor(ctx context.Context) string {
	// Under preview the caller in ctx is the member being read as; the
	// audit actor is always the administrator who asked (design §4.2).
	if pv, ok := previewFrom(ctx); ok {
		return fmt.Sprintf("principal:%d", pv.Actor.ID)
	}
	if caller, ok := callerFrom(ctx); ok {
		return fmt.Sprintf("principal:%d", caller.ID)
	}
	return "system"
}

func isOperator(p store.Principal) bool { return p.Role == store.RoleOperator }

// can is the one handler question about an actor's authority (ADR-014,
// docs/design/admin-roles.md §7.1): whether caller holds perm now, by the
// permissions document, read per request. A handler decides which branch to
// take with it; the write behind that branch asks the store again inside its
// own transaction (ADR-010 D7), so a document change racing the request
// cannot pass on this answer.
func (s *Server) can(ctx context.Context, caller store.Principal, perm schema.Permission) (bool, error) {
	return s.store.Permitted(ctx, caller.ID, perm)
}

// canOrFail is can for a handler: on a store error it logs, writes 500 and
// answers ok = false, and the handler returns.
func (s *Server) canOrFail(w http.ResponseWriter, r *http.Request, caller store.Principal, perm schema.Permission) (allowed, ok bool) {
	allowed, err := s.can(r.Context(), caller, perm)
	if err != nil {
		slog.ErrorContext(r.Context(), "auth: permission check failed", append(principalAttrs(r.Context(), caller.ID), "permission", perm, "error", err)...)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return false, false
	}
	return allowed, true
}

// channelSight says which channel names caller may read in an operator
// answer (ADR-014 design §7.3, SF-1): every channel's when all is true (a
// holder of manage_channels), and otherwise only those of the channels in
// mine, the ones caller is in. The answers that list channels filter by it
// and count what they leave out.
type channelSight struct {
	all       bool
	mine      map[int64]bool
	mineNames map[string]bool
}

func (c channelSight) sees(channelID int64) bool { return c.all || c.mine[channelID] }

// seesName is sees for an answer that names channels by name only (the
// joining settings' open_channels). Channel names are unique.
func (c channelSight) seesName(name string) bool { return c.all || c.mineNames[name] }

// channelSightFor reads caller's channelSight.
func (s *Server) channelSightFor(ctx context.Context, caller store.Principal) (channelSight, error) {
	all, err := s.can(ctx, caller, schema.PermManageChannels)
	if err != nil || all {
		return channelSight{all: all}, err
	}
	chans, err := s.store.ListChannelsForPrincipal(ctx, caller.ID)
	if err != nil {
		return channelSight{}, err
	}
	sight := channelSight{mine: make(map[int64]bool, len(chans)), mineNames: make(map[string]bool, len(chans))}
	for _, c := range chans {
		sight.mine[c.ID] = true
		sight.mineNames[c.Name] = true
	}
	return sight, nil
}

// refusedPermission is the permission a refusal names (design §7.4, §8.5):
// perm when caller's role could hold it, so that holding it would have
// changed the answer, and "" when its cell is fixed off for that role (a
// member is never told of an operator permission). Under the default
// document no operator is refused for want of a permission it could hold,
// so no answer that existed before ADR-014 changes.
func refusedPermission(caller store.Principal, perm schema.Permission) schema.Permission {
	if fixed, _ := perm.Fixed(store.PermissionRoleOf(caller)); fixed {
		return ""
	}
	return perm
}

func isOwner(p store.Principal) bool { return p.IsOwner() }

// ownerProtected refuses a non-owner operator acting on an owner principal
// (issue #790, ADR-010 §3.1, §4.1): when there is an authenticated caller who
// is not an owner and targetID belongs to an owner, it writes 403 forbidden
// (auditing access_denied) and returns true. An unknown targetID returns false
// so the handler's normal 404 path answers.
func (s *Server) ownerProtected(w http.ResponseWriter, r *http.Request, targetID int64) bool {
	caller, authed := callerFrom(r.Context())
	if !authed || isOwner(caller) {
		return false
	}
	target, err := s.store.PrincipalByID(r.Context(), targetID)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "auth: find principal failed", "principal", targetID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return true
	}
	if !target.IsOwner() {
		return false
	}
	s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
	return true
}

// writeUnauthenticated writes the single 401 response used for every
// credential failure, so a client cannot tell a missing credential from a
// malformed, unknown, expired or revoked one.
func writeUnauthenticated(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="conch"`)
	writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
}

// bearerToken extracts the token from an Authorization header of the form
// "Bearer <token>". It is the only credential transport: query parameters and
// cookies are never consulted.
func bearerToken(r *http.Request) (string, bool) {
	const scheme = "bearer "
	raw := r.Header.Get("Authorization")
	if len(raw) <= len(scheme) || !strings.EqualFold(raw[:len(scheme)], scheme) {
		return "", false
	}
	return raw[len(scheme):], true
}

// authMiddleware authenticates every request that is not routed to an exempt
// route. The mux is consulted for the matched pattern, using the same matching
// the mux itself applies on dispatch, so the exemption cannot diverge from the
// handler that actually runs. Unmatched requests (404/405) are not exempt.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pattern := s.mux.Handler(r)
		rt, matched := s.routeByPattern[pattern]
		if matched && rt.access == accessExempt {
			next.ServeHTTP(w, r)
			return
		}
		token, ok := bearerToken(r)
		if !ok {
			// A ticket stands in for a bearer only where the route asks for
			// it, and only when the request carries no Authorization header
			// at all: a header, even a bad one, is the credential, and a
			// ticket sent with it is neither read nor spent.
			if matched && rt.acceptsTicket && len(r.Header.Values("Authorization")) == 0 && r.URL.Query().Has("ticket") {
				principal, credentialID, redeemed := s.redeemWSTicket(w, r)
				if !redeemed {
					s.metrics.authFailed("invalid_ticket")
					return
				}
				next.ServeHTTP(w, r.WithContext(withCredentialID(withCaller(r.Context(), principal), credentialID)))
				return
			}
			s.metrics.authFailed("missing_credential")
			writeUnauthenticated(w)
			return
		}
		// A wake read is not the person's use: it resolves under every bound
		// but moves no clock (issue #2876).
		wakeRead := matched && wakeReadRoutes[pattern]
		resolve := s.store.ResolveRequestCredential
		if wakeRead {
			resolve = s.store.ResolveRequestCredentialWithoutRenewal
		}
		principal, cred, err := resolve(r.Context(), token)
		switch {
		case errors.Is(err, store.ErrCredentialInvalid):
			s.metrics.authFailed("invalid_credential")
			writeUnauthenticated(w)
			return
		case err != nil:
			// Fail closed: a broken store never authenticates anyone. The
			// error is wrapped by the store and never contains the token.
			slog.ErrorContext(r.Context(), "auth: resolve credential failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		// A setup-scoped credential reaches the routes that finish setup and
		// nothing else (design §5.3, review F6), checked here once, beside
		// expiry, so no route can forget it. A scope this code does not
		// know reaches nothing.
		if cred.Scope != schema.CredentialScopeFull && (cred.Scope != schema.CredentialScopeSetup || !matched || !setupScopeRoutes[pattern]) {
			writeSetupScopeRefused(w)
			return
		}
		// One that set the password where password-only is allowed keeps only the
		// authenticator routes and its own end (ADR-011 item 2.1), so it can
		// no longer replace the password.
		if cred.SetupTOTPOnly && (!matched || !setupTOTPOnlyRoutes[pattern]) {
			writeSetupScopeRefused(w)
			return
		}
		// A REST request moves an idle-bounded, non-kept credential's idle
		// expiry (a guest's, an operator's browser session). Opening a socket
		// does not, and nothing on an open socket does (issue #705, review
		// F5), so a stolen guest or browser token kept alive by a ping loop
		// still runs out. That exemption is only this call: a socket opened
		// with a bearer still renews a kept or renewable credential inside
		// ResolveRequestCredential. A wake read moves neither (issue #2876).
		if cred.IdleBounded && !cred.Kept && !isSocketRoute(pattern) && !wakeRead {
			s.store.NoteGuestUse(r.Context(), cred.ID)
		}
		ctx := withRequestCredential(withCredentialID(withCaller(r.Context(), principal), cred.ID), cred)
		// The body may arrive long after this: what it asks for is done only
		// if the credential is still live then (issue #3426).
		w, r, done := s.withLiveCredentialBody(w, r.WithContext(ctx), cred)
		next.ServeHTTP(w, r)
		done()
	})
}

// wakeReadRoutes are the reads a push wake makes a phone do by itself, with
// nobody at it (docs/design/mobile-notifications.md, Q5; issue #2876): the
// pending feed, and the current call. Anyone who can DM, ring or post to a
// person can cause one, so a request to these routes never counts as use: it
// moves no credential's idle or renewal clock, while every bound is still
// enforced. It is decided by the route, not by anything the client sends, so
// no request can opt another route out of renewal, and a client that forgets
// a marker cannot keep a lost phone's sign-in alive. A person who opens the
// app reaches other routes (whoami, the channel list), and those renew.
var wakeReadRoutes = map[string]bool{
	"GET /v1/notifications/pending": true,
	"GET /v2/notifications/pending": true,
	"GET /v1/calls/current":         true,
}

// isSocketRoute reports whether pattern is a WebSocket route: every one of
// them ends in /ws (routes.go).
func isSocketRoute(pattern string) bool { return strings.HasSuffix(pattern, "/ws") }

// guard returns the handler to register for rt. Under AuthOff it is the bare
// handler with the route's temporary-room decision (applyRoomPolicy), which
// is innermost in every mode. Under AuthRequired operator, owner and
// channel-manager routes are wrapped with their class check, and the routes of
// the re-authentication class (recentAuthRoutes) with the recent-auth gate
// inside it, so a caller without the role, mark or grant is told so before
// anything about a proof (issue #790, ADR-010 §5.2, §5.3).
func (s *Server) guard(rt route) http.Handler {
	handler := s.applyRoomPolicy(rt)
	if !s.cfg.authRequired() {
		return handler
	}
	if rule := recentAuthRoutes[rt.pattern]; rule != reauthNone {
		handler = s.recentAuthGate(rule, handler)
	}
	// A person's own DMs, calls and stream refuse a credential made by
	// another (issue #2042), before any proof is asked for: such a
	// credential cannot give one that would help.
	if guestPolicy, ok := selfMadeCredentialRoutes[rt.pattern]; ok {
		handler = s.requireDMCredential(handler, guestPolicy)
	}
	switch rt.access {
	case accessOperator:
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caller, ok := callerFrom(r.Context())
			if !ok {
				// The middleware always sets a caller on non-exempt routes; its
				// absence is a wiring bug, which must deny rather than allow.
				writeUnauthenticated(w)
				return
			}
			// The fixed operator rights (design §4.2): the reports and the
			// settings reads, and reading the permissions document. The admin
			// door's dispatch of this route admits an agent holding the
			// catalog's permission for it (ai-administrators §3.3, §3.4).
			if !isOperator(caller) {
				if d, dispatched := dispatchedHere(r); dispatched && caller.Kind == store.PrincipalAgent {
					allowed, ok := s.canOrFail(w, r, caller, d.permission)
					if !ok {
						return
					}
					if allowed {
						handler.ServeHTTP(w, r)
						return
					}
				}
				s.denyForbidden(w, r, caller, "forbidden", "operator role required")
				return
			}
			handler.ServeHTTP(w, r)
		})
	case accessPermission:
		perm, memberRefusal := rt.perm, rt.memberRefusal
		if !perm.Valid() {
			// A permission route that names no permission is a wiring bug
			// (TestRouteTable pins every one): it refuses everyone.
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeInternalError(w)
			})
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caller, ok := callerFrom(r.Context())
			if !ok {
				writeUnauthenticated(w)
				return
			}
			// An agent is refused first, as it always was, unless the admin
			// door dispatched this very route (ai-administrators §3.4 point 2);
			// a dispatched agent is then judged by can() like anyone, its grant
			// read as authority.
			required := perm
			if caller.Kind == store.PrincipalAgent {
				d, dispatched := dispatchedHere(r)
				if !dispatched {
					s.denyForbidden(w, r, caller, "forbidden", memberRefusal)
					return
				}
				// Recovery actions may use an agent's narrower grant only
				// after an operator holding the route's permission approves.
				if e := adminCatalogByAction[d.action]; e.pattern == r.Pattern && e.decisionPermission == perm && d.permission == e.permission && d.approvalID > 0 {
					required = e.permission
				}
			}
			allowed, ok := s.canOrFail(w, r, caller, required)
			if !ok {
				return
			}
			if !allowed {
				// A member or an agent cannot hold rows 7-11, so it is told
				// what the route always told it; an operator is told which
				// permission it lacks.
				if named := refusedPermission(caller, perm); named != "" {
					s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied,
						fmt.Sprintf("this needs the %s permission, which you do not hold on this server", named), named)
					return
				}
				s.denyForbidden(w, r, caller, "forbidden", memberRefusal)
				return
			}
			handler.ServeHTTP(w, r)
		})
	case accessOwner:
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caller, ok := callerFrom(r.Context())
			if !ok {
				writeUnauthenticated(w)
				return
			}
			if !isOwner(caller) {
				s.denyForbidden(w, r, caller, "forbidden", "owner required")
				return
			}
			handler.ServeHTTP(w, r)
		})
	case accessChannelManager:
		// An agent is refused before this by the route's declared policy
		// (refuseAgentsChannelAdmin), unless the door dispatched it. On the
		// one channel-manager route whose policy is agentsManifest (PUT
		// .../members/{principal_id}, issue #3152) an agent's own call is not
		// a manager's: it goes to the handler, which takes it down the
		// owned-channel path and asks its manifest first. An agent never
		// holds manager standing, so no other answer of this class is its.
		agentToHandler := rt.agent.kind == agentManifest
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caller, ok := callerFrom(r.Context())
			if !ok {
				writeUnauthenticated(w)
				return
			}
			if _, dispatched := dispatchedHere(r); agentToHandler && !dispatched && caller.Kind == store.PrincipalAgent {
				handler.ServeHTTP(w, r)
				return
			}
			var channel store.Channel
			var err error
			if name := r.PathValue("channel"); name != "" {
				channel, err = s.store.ChannelByName(r.Context(), name)
			} else {
				id, ok := pathID(w, r, "id", "channel")
				if !ok {
					return
				}
				channel, err = s.store.ChannelByID(r.Context(), id)
			}
			if errors.Is(err, store.ErrNotFound) {
				writeChannelNotFound(w)
				return
			}
			if err != nil {
				logStoreErr(r.Context(), "auth: find channel failed", err)
				writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
				return
			}
			if dispatchedChannelChanged(r, channel.ID) {
				writeTargetChanged(w)
				return
			}
			// The operator branch is a holder of manage_channels (design §7.2):
			// an operator without it is a member here, so a channel it is
			// not in is the uniform 404 and one it does not manage a 403, as
			// for any member, never an answer that tells the two apart.
			manageAll, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
			if !ok {
				return
			}
			if !manageAll {
				member, err := s.store.IsChannelMember(r.Context(), channel.ID, caller.ID)
				if err != nil {
					slog.ErrorContext(r.Context(), "auth: check channel membership failed", "error", err)
					writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
					return
				}
				// A manager of the lobby a temporary room was made from is
				// let through on the routes whose room policy says so
				// (03-design.md §6.5, §6.7), in the room or not, on some only
				// while the room has no owner; the store decides it again.
				if rt.roomPolicy.admitsLobbyManagers(channel) {
					lobby, ok := s.managesRoomLobby(w, r, channel, caller)
					if !ok {
						return
					}
					if lobby {
						handler.ServeHTTP(w, r)
						return
					}
				}
				if !member {
					writeChannelNotFound(w)
					return
				}
				manages, err := s.store.ManagesChannel(r.Context(), channel.ID, caller.ID)
				if err != nil {
					slog.ErrorContext(r.Context(), "auth: check channel manager failed", "error", err)
					writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
					return
				}
				if !manages {
					s.denyForbidden(w, r, caller, "forbidden", "operator role or channel manager required")
					return
				}
			}
			handler.ServeHTTP(w, r)
		})
	default:
		return handler
	}
}

// guarded is guard with the route's agent decision (applyAgentPolicy) and
// the preview step (design §4.2) around it: the request is authenticated,
// then, whenever Conch-Preview-As is present, the step runs; then an agent a
// route refuses is refused, before the class check, as the channel-manager
// class and the humansOnly wrappers refused it before the table declared it
// (issue #3145). Under AuthOff the header is refused and there is no caller
// to decide on.
func (s *Server) guarded(rt route) http.Handler {
	// The handler of a route that changes an input of the bot frame gate runs
	// inside the bot gate generation, around everything it commits
	// (botGateInputRoutes, issue #2926), in every auth mode. The class check
	// and the other steps of guard write no such input and come first, so a
	// request they refuse holds no bot up and its body is not read (issue
	// #3691).
	if in, ok := botGateInputRoutes[rt.pattern]; ok {
		rt.handler = s.botGateInputStep(in, rt)
	}
	inner := s.guard(rt)
	if !s.cfg.authRequired() {
		return s.previewNeedsAuth(inner)
	}
	inner = s.applyAgentPolicy(rt, inner)
	// A profiled bot meets its disposition before the agent decision and the
	// class check (botRouteDispositions, bot_contract.go, issue #2926).
	inner = s.applyBotPolicy(rt, inner)
	switch {
	case rt.pattern == "/mcp":
		// The one inert case: /mcp admits agents only and never reads the
		// header (design §4.3).
		return inner
	case rt.access == accessExempt:
		return s.previewRefusedExempt(inner)
	default:
		return s.previewStep(rt, inner)
	}
}

// denyForbidden writes a 403 with the given error code and appends an
// access_denied audit event: actor principal:<id>, subject the route pattern,
// detail the error code. The event carries no request content or credential
// material. If the audit write fails the request is still denied.
func (s *Server) denyForbidden(w http.ResponseWriter, r *http.Request, caller store.Principal, code, message string) {
	s.denyForbiddenFor(w, r, caller, code, message, "")
}

// denyForbiddenFor is denyForbidden for a refusal decided on a permission
// (ADR-014, design §7.4, §8.5): a non-empty perm is named in the answer's
// permission field and in the audit detail as "permission=<name>". An empty
// perm gives denyForbidden's answer and audit row, byte for byte.
func (s *Server) denyForbiddenFor(w http.ResponseWriter, r *http.Request, caller store.Principal, code, message string, perm schema.Permission) {
	// Under preview the caller is the member being read as and the actor is
	// the administrator (design §4.2); the target is named in the detail.
	actor, extra := caller.ID, ""
	if pv, ok := previewFrom(r.Context()); ok {
		actor, extra = pv.Actor.ID, fmt.Sprintf("preview_as=%d", pv.Target.ID)
	}
	s.denyForbiddenAudited(w, r, actor, code, message, perm, extra)
}

// denyForbiddenAudited is denyForbiddenFor with the actor named and an
// extra detail word (preview_as=<id>), for the preview step, which refuses
// before the caller is swapped.
func (s *Server) denyForbiddenAudited(w http.ResponseWriter, r *http.Request, actorID int64, code, message string, perm schema.Permission, extra string) {
	// The client may already be gone; the denial must still be recorded.
	ctx := context.WithoutCancel(r.Context())
	// The mux sets r.Pattern on every dispatched request. Never fall back to
	// the request path: it is attacker-controlled and must not reach the
	// audit log.
	subject := r.Pattern
	if subject == "" {
		subject = "<unmatched>"
	}
	detail := code
	if perm != "" {
		detail += " permission=" + string(perm)
	}
	// The thinning key leaves the preview target out, so varying the id of a
	// refused request cannot defeat the coalescer and grow the log.
	key := subject + "|" + detail
	if extra != "" {
		detail += " " + extra
	}
	body := schema.Error{Code: code, Message: message, Permission: perm}
	// Repeated identical denials from one principal are thinned out, so a
	// caller cannot grow the audit log with every refused request; the first
	// of each kind is written at once (issue #80, denialCoalescer).
	write, count := s.denials.admit(actorID, key, s.now())
	if !write {
		writeJSON(w, http.StatusForbidden, body)
		return
	}
	if _, err := s.store.AppendAuditEvent(ctx, fmt.Sprintf("principal:%d", actorID), "access_denied", subject, denialDetail(detail, count)); err != nil {
		slog.ErrorContext(ctx, "auth: audit access_denied failed", "principal", actorID, "error", err)
	}
	writeJSON(w, http.StatusForbidden, body)
}

// bindAuthor enforces author binding on a message post. Without a caller
// (AuthOff, or the exempt webhook ingest route) it does nothing. With one, an
// absent or zero author_id becomes the caller; the caller's own id is accepted;
// anything else is a 403 author_mismatch. It reports whether the request may
// proceed.
func (s *Server) bindAuthor(w http.ResponseWriter, r *http.Request, authorID *int64) bool {
	return s.bindCallerID(w, r, authorID, "author_mismatch", "author_id does not match the authenticated principal")
}

// bindCallerID binds an identity field of a request body to the authenticated
// caller. Without a caller (AuthOff, or an exempt route) it does nothing, so
// the body is trusted as before. With one, an absent or zero id becomes the
// caller's; the caller's own id is accepted; anything else is a 403 with the
// given error code, audited. It reports whether the request may proceed. Call
// it before validating the body, because validation rejects a zero id.
func (s *Server) bindCallerID(w http.ResponseWriter, r *http.Request, id *int64, code, message string) bool {
	caller, ok := callerFrom(r.Context())
	if !ok {
		return true
	}
	switch *id {
	case 0:
		*id = caller.ID
	case caller.ID:
	default:
		s.denyForbidden(w, r, caller, code, message)
		return false
	}
	return true
}

// handleWhoAmI serves GET /v1/whoami. It advertises capabilities.dm when the
// credential passes the gate for DMs and private calls, and
// capabilities.translation when a translation provider is configured and the
// server's switch is on (issue #2837, chat-translation design §4.5): a client
// asks for the translation settings only then. Without a caller it answers
// 401.
func (s *Server) handleWhoAmI(w http.ResponseWriter, r *http.Request) {
	caller, ok := callerFrom(r.Context())
	if !ok {
		writeUnauthenticated(w)
		return
	}
	// What the caller holds now (design §8.3): may_invite and voice_allowed
	// are the effective answers, role AND brake, read from the same list.
	perms, revision, err := s.store.EffectivePermissions(r.Context(), caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "whoami: read permissions failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	voice, err := s.whoamiVoice(r.Context(), caller, perms)
	if err != nil {
		slog.ErrorContext(r.Context(), "whoami: read an agent's voice failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	invites := slices.Contains(perms, schema.PermMakeMemberLinks)
	resp := schema.WhoAmIResponseV1{
		ID:            caller.ID,
		Kind:          schema.PrincipalKind(caller.Kind),
		Name:          caller.Name,
		Role:          schema.PrincipalRole(caller.Role),
		Owner:         caller.IsOwner(),
		ServerVersion: s.cfg.Version,
		MayInvite:     invites,
		VoiceAllowed:  &voice,
		// The caller's own list, never the matrix (O10): a member learns
		// what they may do, not how the server is set.
		Permissions:         perms,
		PermissionsRevision: revision,
	}
	var caps schema.WhoAmICapabilitiesV1
	if refusal, err := s.dmCredentialRefusal(r.Context()); refusal == "" && err == nil {
		caps.DM = true
	}
	// Translation (issue #2837): a provider configured and the switch on, so
	// a client with none never asks for the settings that would answer 404.
	caps.Translation = s.translationOn(r.Context())
	if caps != (schema.WhoAmICapabilitiesV1{}) {
		resp.Capabilities = &caps
	}
	// ADR-011 item 2.3: everyone is told, absent in normal mode.
	if s.cfg.temporary() {
		resp.ServerMode = schema.ServerModeTemporary
	}
	// What the caller is, and a guest's visit (issue #705). Only with
	// authentication on, where there is a caller to classify.
	if err := s.guestWhoAmI(r.Context(), caller, &resp); err != nil {
		slog.ErrorContext(r.Context(), "whoami: read guest visit failed", "principal", caller.ID, "error", err)
		writeInternalError(w)
		return
	}
	// The caller's own picture (issue #2596): a person's, never a guest's
	// or an agent's.
	if caller.Kind == store.PrincipalHuman && !caller.IsGuest() {
		sha, err := s.store.AvatarHash(r.Context(), caller.ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "whoami: read avatar failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		resp.AvatarSHA256 = sha
	}
	// How the caller is authenticated, and whether setup is complete
	// (issue #708).
	if credID, ok := credentialIDFrom(r.Context()); ok {
		if err := s.authWhoAmI(r.Context(), caller, credID, &resp); err != nil {
			slog.ErrorContext(r.Context(), "whoami: read authentication state failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
	}
	// Only a person with an allowance is told what is left of it (issue
	// #468): operators have none, and nobody else may invite.
	// A holder of manage_members has no allowance, and is told no count
	// (ADR-014 design §7.3, N1); anyone else who may invite, a restricted
	// operator included, is told what is left.
	unbounded := slices.Contains(perms, schema.PermManageMembers)
	if resp.MayInvite && !unbounded {
		ctx := r.Context()
		n, err := s.store.InvitesRemaining(ctx, caller.ID, s.now())
		if errors.Is(err, store.ErrLimitUnreadable) {
			// An unreadable allowance refuses every member link (fail
			// closed, store/limits.go), so none are left: whoami still
			// answers, and only the link routes refuse.
			slog.ErrorContext(ctx, "whoami: member link allowance unreadable, reporting none left", "principal", caller.ID, "error", err)
			n, err = 0, nil
		}
		if err != nil {
			slog.ErrorContext(ctx, "whoami: count invites remaining failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		remaining := int64(n)
		resp.InvitesRemaining = &remaining
	}
	writeJSON(w, http.StatusOK, resp)
}

// voiceAllowed is the brake half of what whoami says about voice (issue
// #468): what the person's access grants, and false for an agent, whose
// answer is whoamiVoice's.
// whoami ANDs it with use_voice (design §8.3); may_invite is
// make_member_links, read from the same effective list.
func voiceAllowed(p store.Principal) bool {
	return p.Kind == store.PrincipalHuman && p.VoiceAllowed
}
