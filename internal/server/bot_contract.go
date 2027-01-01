package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The profiled-bot read contract, slice SB3 (issue #2926, epic #2915;
// ADR-023, docs/design/server-chatbots.md §2.2 parts 1 to 5, §2.4 and §2.5;
// threat model T1, T9 and T11). It replaces SB2's deny-all with the
// disposition table:
//
//   - Entry points (§2.2(1)): every registered route and MCP tool has a row
//     in botRouteDispositions or botToolDispositions, applied to the acting
//     principal at each dispatch point: the REST authorization step
//     (applyBotPolicy), the MCP tool guard (agentScope.botGate) and hook
//     ingest (hooks.go and the store's insert).
//   - Frames (§2.2(2), §2.4): bot_ws.go.
//   - The cutoff (§2.2(3)): the bot gate generation (botGate in
//     bot_profiles.go) brackets every change to an input of the gate, through
//     botGateInputRoutes here and the profile and policy writes.
//   - Context (§2.2(4)): handleGetBotContext, decided by store.BotContext.
//   - Writes (§2.2(5)): postBotReply, and the run paths in runs.go, each
//     revalidated by the store inside its write transaction.
//
// Hosted delivery stays closed (bot_hosted_unavailable) until SB10.

// botDisposition is one row of the disposition table (design §2.2(1)).
type botDisposition int

const (
	// botRefuse: refused with bot_route, audited. The zero value, so a
	// pattern with no row is refused (and the structural test fails).
	botRefuse botDisposition = iota
	// botAllow: returns no channel content, or only gated content.
	botAllow
	// botBound: a write, revalidated against its trigger in its write
	// transaction.
	botBound
	// botCancelOnly: interventions, of which a bot is shown only the cancels
	// on its own runs, as schema.BotInterventionV1.
	botCancelOnly
	// botPerTool: /mcp, whose own guard applies botToolDispositions to each
	// tool call.
	botPerTool
)

func (d botDisposition) String() string {
	switch d {
	case botAllow:
		return "bot_allow"
	case botBound:
		return "bot_bound"
	case botCancelOnly:
		return "cancel_only"
	case botPerTool:
		return "per_tool"
	default:
		return "bot_refuse"
	}
}

// botRouteDispositions is the disposition of every registered route
// (TestBotDispositionsCoverEveryEntryPoint walks the route table against it).
// Phase 1 (design §2.2(1)): the socket, the context route, GET /v1/bots/me
// and the session routes are allowed; the v2 post and the run reports are
// bound; the intervention poll and ack are cancel-only; everything else is
// refused. An exempt route reads no credential, so its row never acts, but
// it has one: hook ingest refuses a profiled bot itself.
var botRouteDispositions = map[string]botDisposition{
	"/mcp":                             botPerTool,
	"DELETE /v1/blocks/{principal_id}": botRefuse,
	"DELETE /v1/channels/{channel}/bans/{principal_id}":                                    botRefuse,
	"DELETE /v1/channels/{channel}/members/{principal_id}":                                 botRefuse,
	"DELETE /v1/channels/{channel}/nets/{net}":                                             botRefuse,
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}":                      botRefuse,
	"DELETE /v1/channels/{channel}/voice/camera":                                           botRefuse,
	"DELETE /v1/channels/{channel}/voice/companion":                                        botRefuse,
	"DELETE /v1/channels/{channel}/voice/companion/audio":                                  botRefuse,
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}":                      botRefuse,
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute":                 botRefuse,
	"DELETE /v1/channels/{channel}/voice/share":                                            botRefuse,
	"DELETE /v1/credentials/current":                                                       botRefuse,
	"DELETE /v1/credentials/mine/{id}":                                                     botRefuse,
	"DELETE /v1/credentials/{credential_id}":                                               botRefuse,
	"DELETE /v1/dms/{conversation}/messages/{message}":                                     botRefuse,
	"DELETE /v1/hooks/{id}":                                                                botRefuse,
	"DELETE /v1/invites/{id}":                                                              botRefuse,
	"DELETE /v1/notices/mine/{id}":                                                         botRefuse,
	"DELETE /v1/notifications/channels/{channel_id}":                                       botRefuse,
	"DELETE /v1/password/recovery/requests/{id}":                                           botRefuse,
	"DELETE /v1/principals/{id}/avatar":                                                    botRefuse,
	"DELETE /v1/push/registrations/{id}":                                                   botRefuse,
	"DELETE /v1/sessions/{id}":                                                             botAllow,
	"DELETE /v1/sign-in-links/mine/{id}":                                                   botRefuse,
	"DELETE /v1/sign-in-links/{id}":                                                        botRefuse,
	"DELETE /v2/channels/{channel}/messages/{message_id}":                                  botRefuse,
	"DELETE /v2/channels/{channel}/messages/{message_id}/own":                              botRefuse,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                botRefuse,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}": botRefuse,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}":          botRefuse,
	"GET /app/":                                                  botRefuse,
	"GET /get-conch":                                             botRefuse,
	"GET /get-conch/style.css":                                   botRefuse,
	"GET /healthz":                                               botRefuse,
	"GET /v0/channels/{channel}/messages":                        botRefuse,
	"GET /v0/ws":                                                 botRefuse,
	"GET /v1/admin/actions":                                      botRefuse,
	"GET /v1/approvals":                                          botRefuse,
	"GET /v1/approvals/{id}":                                     botRefuse,
	"GET /v1/permissions/why":                                    botRefuse,
	"GET /v1/audit":                                              botRefuse,
	"GET /v1/audit/permissions":                                  botRefuse,
	"GET /v1/blocks":                                             botRefuse,
	"GET /v1/bots/me":                                            botAllow,
	"GET /v1/bots/{id}":                                          botRefuse,
	"GET /v1/calls/current":                                      botRefuse,
	"GET /v1/channels":                                           botRefuse,
	"GET /v1/channels/{channel}/authors":                         botRefuse,
	"GET /v1/channels/{channel}/notices":                         botRefuse,
	"GET /v1/channels/{channel}/bans":                            botRefuse,
	"GET /v1/channels/{channel}/bot-policy":                      botRefuse,
	"GET /v1/channels/{channel}/members":                         botRefuse,
	"GET /v1/channels/{channel}/messages":                        botRefuse,
	"GET /v1/channels/{channel}/nets":                            botRefuse,
	"GET /v1/channels/{channel}/voice":                           botRefuse,
	"GET /v1/channels/{channel}/voice/mutes":                     botRefuse,
	"GET /v1/credentials/mine":                                   botRefuse,
	"GET /v1/directory/channels":                                 botRefuse,
	"GET /v1/directory/members":                                  botRefuse,
	"GET /v1/dms":                                                botRefuse,
	"GET /v1/dms/preferences":                                    botRefuse,
	"GET /v1/dms/settings":                                       botRefuse,
	"GET /v1/dms/snapshot":                                       botRefuse,
	"GET /v1/dms/{conversation}":                                 botRefuse,
	"GET /v1/dms/{conversation}/calls":                           botRefuse,
	"GET /v1/dms/{conversation}/changes":                         botRefuse,
	"GET /v1/dms/{conversation}/files/{file}":                    botRefuse,
	"GET /v1/dms/{conversation}/files/{file}/content":            botRefuse,
	"GET /v1/dms/{conversation}/messages":                        botRefuse,
	"GET /v1/dms/{conversation}/search":                          botRefuse,
	"GET /v1/events/person/ws":                                   botRefuse,
	"GET /v1/events/ws":                                          botRefuse,
	"GET /v1/guests":                                             botRefuse,
	"GET /v1/hooks":                                              botRefuse,
	"GET /v1/interventions/{id}":                                 botRefuse,
	"GET /v1/invites":                                            botRefuse,
	"GET /v1/invites/settings":                                   botRefuse,
	"GET /v1/invites/{id}/principals":                            botRefuse,
	"GET /v1/join":                                               botRefuse,
	"GET /v1/join/settings":                                      botRefuse,
	"GET /v1/notices/mine":                                       botRefuse,
	"GET /v1/notifications/channels":                             botRefuse,
	"GET /v1/notifications/channels/{channel_id}":                botRefuse,
	"GET /v1/notifications/pending":                              botRefuse,
	"GET /v1/notifications/preferences":                          botRefuse,
	"GET /v1/password/recovery/codes":                            botRefuse,
	"GET /v1/password/recovery/instructions":                     botRefuse,
	"GET /v1/password/recovery/requests":                         botRefuse,
	"GET /v1/permissions":                                        botRefuse,
	"GET /v1/preview":                                            botRefuse,
	"GET /v1/principals":                                         botRefuse,
	"GET /v1/principals/{id}/avatar":                             botRefuse,
	"GET /v1/principals/{id}/bot-profile":                        botRefuse,
	"GET /v1/principals/{id}/credentials":                        botRefuse,
	"GET /v1/principals/{id}/manifest":                           botRefuse,
	"GET /v1/push/config":                                        botRefuse,
	"GET /v1/push/registrations/mine":                            botRefuse,
	"GET /v1/read-state":                                         botRefuse,
	"GET /v1/reports":                                            botRefuse,
	"GET /v1/reports/{id}":                                       botRefuse,
	"GET /v1/runs":                                               botRefuse,
	"GET /v1/runs/{id}":                                          botRefuse,
	"GET /v1/runs/{id}/activity":                                 botRefuse,
	"GET /v1/runs/{id}/interventions":                            botRefuse,
	"GET /v1/sessions":                                           botRefuse,
	"GET /v1/sessions/{id}/interventions":                        botCancelOnly,
	"GET /v1/sign-in-links/mine":                                 botRefuse,
	"GET /v1/temporary-rooms/settings":                           botRefuse,
	"GET /v1/translation/preferences":                            botRefuse,
	"GET /v1/translation/settings":                               botRefuse,
	"GET /v1/voice/occupancy":                                    botRefuse,
	"GET /v1/voice/occupancy/ws":                                 botRefuse,
	"GET /v1/voice/preferences":                                  botRefuse,
	"GET /v1/voice/ws":                                           botRefuse,
	"GET /v1/whoami":                                             botRefuse,
	"GET /v1/ws":                                                 botRefuse,
	"GET /v2/channels/{channel}/messages":                        botRefuse,
	"GET /v2/channels/{channel}/messages/search":                 botRefuse,
	"GET /v2/channels/{channel}/messages/{message_id}/context":   botAllow,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions": botRefuse,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": botRefuse,
	"GET /v2/channels/{channel}/messages/{message_id}/revisions":         botRefuse,
	"GET /v2/channels/{channel}/reactions":                               botRefuse,
	"GET /v2/files/{id}":                                                 botRefuse,
	"GET /v2/files/{id}/meta":                                            botRefuse,
	"GET /v2/invites":                                                    botRefuse,
	"GET /v2/invites/requests":                                           botRefuse,
	"GET /v2/invites/{id}/joiners":                                       botRefuse,
	"GET /v2/notifications/pending":                                      botRefuse,
	"GET /v2/ws":                                                         botAllow,
	"GET /{$}":                                                           botRefuse,
	"PATCH /v1/dms/{conversation}/messages/{message}":                    botRefuse,
	"PATCH /v1/notifications/channels/{channel_id}":                      botRefuse,
	"POST /v0/channels":                                                  botRefuse,
	"POST /v0/channels/{channel}/messages":                               botRefuse,
	"POST /v0/principals":                                                botRefuse,
	"POST /v1/admin/actions":                                             botRefuse,
	"POST /v1/admin/actions/{approval_id}/run":                           botRefuse,
	"POST /v1/approvals":                                                 botRefuse,
	"POST /v1/approvals/{id}/decisions":                                  botRefuse,
	"POST /v1/calls/{call}/accept":                                       botRefuse,
	"POST /v1/calls/{call}/cancel":                                       botRefuse,
	"POST /v1/calls/{call}/decline":                                      botRefuse,
	"POST /v1/calls/{call}/hangup":                                       botRefuse,
	"POST /v1/calls/{call}/session":                                      botRefuse,
	"POST /v1/channels":                                                  botRefuse,
	"POST /v1/channels/{lobby}/temporary-rooms":                          botRefuse,
	"POST /v1/channels/{channel}/join":                                   botRefuse,
	"POST /v1/channels/{channel}/leave":                                  botRefuse,
	"POST /v1/channels/{channel}/members":                                botRefuse,
	"POST /v1/channels/{channel}/messages":                               botRefuse,
	"POST /v1/channels/{channel}/nets":                                   botRefuse,
	"POST /v1/channels/{channel}/voice/camera":                           botRefuse,
	"POST /v1/channels/{channel}/voice/companion":                        botRefuse,
	"POST /v1/channels/{channel}/voice/session":                          botRefuse,
	"POST /v1/channels/{channel}/voice/share":                            botRefuse,
	"POST /v1/channels/{channel}/voice/transmit":                         botRefuse,
	"POST /v1/credentials/{credential_id}/renew":                         botRefuse,
	"POST /v1/credentials/{credential_id}/rotate":                        botRefuse,
	"POST /v1/dms":                                                       botRefuse,
	"POST /v1/dms/{conversation}/calls":                                  botRefuse,
	"POST /v1/dms/{conversation}/files":                                  botRefuse,
	"POST /v1/dms/{conversation}/messages":                               botRefuse,
	"POST /v1/guest/convert":                                             botRefuse,
	"POST /v1/guest/end":                                                 botRefuse,
	"POST /v1/guests/end":                                                botRefuse,
	"POST /v1/guests/{id}/conversion-permit":                             botRefuse,
	"POST /v1/guests/{id}/end":                                           botRefuse,
	"POST /v1/hooks":                                                     botRefuse,
	"POST /v1/hooks/{token}":                                             botRefuse,
	"POST /v1/interventions/{id}/ack":                                    botCancelOnly,
	"POST /v1/invites":                                                   botRefuse,
	"POST /v1/invites/preview":                                           botRefuse,
	"POST /v1/invites/redeem":                                            botRefuse,
	"POST /v1/invites/redeem-guest":                                      botRefuse,
	"POST /v1/invites/{id}/disable-joiners":                              botRefuse,
	"POST /v1/join/account":                                              botRefuse,
	"POST /v1/join/guest":                                                botRefuse,
	"POST /v1/login":                                                     botRefuse,
	"POST /v1/login/totp":                                                botRefuse,
	"POST /v1/password/mine":                                             botRefuse,
	"POST /v1/password/recovery/codes":                                   botRefuse,
	"POST /v1/password/recovery/codes/redeem":                            botRefuse,
	"POST /v1/password/recovery/requests":                                botRefuse,
	"POST /v1/password/recovery/requests/{id}/issue":                     botRefuse,
	"POST /v1/password/reset":                                            botRefuse,
	"POST /v1/principals/hide":                                           botRefuse,
	"POST /v1/principals/{id}/credentials":                               botRefuse,
	"POST /v1/principals/{id}/credentials/revoke-all":                    botRefuse,
	"POST /v1/principals/{id}/disable":                                   botRefuse,
	"POST /v1/principals/{id}/disable-invitees":                          botRefuse,
	"POST /v1/principals/{id}/enable":                                    botRefuse,
	"POST /v1/principals/{id}/hide":                                      botRefuse,
	"POST /v1/principals/{id}/issued/revoke-all":                         botRefuse,
	"POST /v1/principals/{id}/sign-in-links":                             botRefuse,
	"POST /v1/push/registrations":                                        botRefuse,
	"POST /v1/reauth":                                                    botRefuse,
	"POST /v1/reports":                                                   botRefuse,
	"POST /v1/runs/{id}/activity":                                        botBound,
	"POST /v1/runs/{id}/interventions":                                   botRefuse,
	"POST /v1/runs/{id}/state":                                           botBound,
	"POST /v1/sessions":                                                  botAllow,
	"POST /v1/sessions/{id}/heartbeat":                                   botAllow,
	"POST /v1/sessions/{id}/runs":                                        botBound,
	"POST /v1/setup/redeem":                                              botRefuse,
	"POST /v1/sign-in-links/mine":                                        botRefuse,
	"POST /v1/sign-in-links/preview":                                     botRefuse,
	"POST /v1/sign-in-links/redeem":                                      botRefuse,
	"POST /v1/temporary-rooms/{id}/join":                                 botRefuse,
	"POST /v1/totp/confirm":                                              botRefuse,
	"POST /v1/totp/enroll":                                               botRefuse,
	"POST /v1/totp/remove":                                               botRefuse,
	"POST /v1/ws-tickets":                                                botRefuse,
	"POST /v2/channels/{channel}/files":                                  botRefuse,
	"POST /v2/channels/{channel}/messages":                               botBound,
	"POST /v2/channels/{channel}/translations":                           botRefuse,
	"POST /v2/channels/{channel}/typing":                                 botRefuse,
	"POST /v2/invites":                                                   botRefuse,
	"POST /v2/invites/preview":                                           botRefuse,
	"POST /v2/invites/redeem":                                            botRefuse,
	"POST /v2/invites/requests":                                          botRefuse,
	"POST /v2/invites/requests/{id}/claim":                               botRefuse,
	// Agent scope re-approval (issue #3151) is refused to every agent by
	// the table; a bot is no exception.
	"GET /v1/agents/settings":                                            botRefuse,
	"PUT /v1/agents/settings":                                            botRefuse,
	"GET /v1/agents/scope-requests":                                      botRefuse,
	"POST /v1/agents/scope-requests/{id}/apply":                          botRefuse,
	"PUT /v1/blocks/{principal_id}":                                      botRefuse,
	"PUT /v1/channels/{channel}/bans/{principal_id}":                     botRefuse,
	"PUT /v1/channels/{channel}/bot-policy":                              botRefuse,
	"PUT /v1/channels/{channel}/members/{principal_id}":                  botRefuse,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":       botRefuse,
	"PUT /v1/channels/{channel}/read-state":                              botRefuse,
	"PUT /v1/channels/{channel}/voice/companion/audio":                   botRefuse,
	"PUT /v1/channels/{channel}/voice/presence-state":                    botRefuse,
	"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":  botRefuse,
	"PUT /v1/channels/{id}/name":                                         botRefuse,
	"PUT /v1/channels/{id}/settings":                                     botRefuse,
	"PUT /v1/channels/{id}/topic":                                        botRefuse,
	"PUT /v1/dms/preferences":                                            botRefuse,
	"PUT /v1/dms/settings":                                               botRefuse,
	"PUT /v1/dms/{conversation}/read-state":                              botRefuse,
	"PUT /v1/dms/{conversation}/state":                                   botRefuse,
	"PUT /v1/invites/settings":                                           botRefuse,
	"PUT /v1/join/settings":                                              botRefuse,
	"PUT /v1/notifications/preferences":                                  botRefuse,
	"PUT /v1/password/mine":                                              botRefuse,
	"PUT /v1/password/recovery/instructions":                             botRefuse,
	"PUT /v1/permissions":                                                botRefuse,
	"PUT /v1/permissions/setup":                                          botRefuse,
	"PUT /v1/principals/{id}/avatar":                                     botRefuse,
	"PUT /v1/principals/{id}/bot-profile":                                botRefuse,
	"PUT /v1/principals/{id}/dm-permission":                              botRefuse,
	"PUT /v1/principals/{id}/invite-permission":                          botRefuse,
	"PUT /v1/principals/{id}/manifest":                                   botRefuse,
	"PUT /v1/principals/{id}/name":                                       botRefuse,
	"PUT /v1/principals/{id}/role":                                       botRefuse,
	"PUT /v1/principals/{id}/sponsor":                                    botRefuse,
	"PUT /v1/principals/{id}/voice-permission":                           botRefuse,
	"PUT /v1/push/registrations/{id}":                                    botRefuse,
	"PUT /v1/reports/{id}":                                               botRefuse,
	"PUT /v1/temporary-rooms/settings":                                   botRefuse,
	"PUT /v1/temporary-rooms/{id}":                                       botRefuse,
	"DELETE /v1/temporary-rooms/{id}":                                    botRefuse,
	"GET /v1/temporary-rooms/{id}/messages":                              botRefuse,
	"PUT /v1/translation/preferences":                                    botRefuse,
	"PUT /v1/translation/settings":                                       botRefuse,
	"PUT /v1/voice/preferences":                                          botRefuse,
	"PUT /v2/channels/{channel}/messages/{message_id}/body":              botRefuse,
	"PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": botRefuse,
	// The passkey routes (issue #3084): a bot holds no passkey and manages
	// none, as it holds no password or second factor.
	"DELETE /v1/passkeys/mine/{id}":     botRefuse,
	"DELETE /v1/passkeys/{id}":          botRefuse,
	"GET /.well-known/webauthn":         botRefuse,
	"GET /v1/passkeys/mine":             botRefuse,
	"GET /v1/principals/{id}/passkeys":  botRefuse,
	"POST /v1/passkeys/register/begin":  botRefuse,
	"POST /v1/passkeys/register/finish": botRefuse,
	"PUT /v1/passkeys/mine/{id}":        botRefuse,
}

// botToolDispositions is the disposition of every registered MCP tool
// (TestBotDispositionsCoverEveryEntryPoint walks tools/list against it).
var botToolDispositions = map[string]botDisposition{
	"register_session":       botAllow,
	"heartbeat":              botAllow,
	"end_session":            botAllow,
	"post_message":           botBound,
	"start_run":              botBound,
	"update_run":             botBound,
	"post_activity":          botBound,
	"poll_interventions":     botCancelOnly,
	"ack_intervention":       botCancelOnly,
	"read_channel":           botRefuse,
	"request_approval":       botRefuse,
	"await_decision":         botRefuse,
	"check_decision":         botRefuse,
	"set_reaction":           botRefuse,
	"remove_reaction":        botRefuse,
	"read_reactions":         botRefuse,
	"list_reactors":          botRefuse,
	"describe_admin_actions": botRefuse,
	"submit_admin_action":    botRefuse,
	"run_approved_action":    botRefuse,
}

// botCallerKey carries, on a request a profiled bot makes through a route its
// disposition opens, that disposition: handlers that serve a bot differently
// (the post, the socket, the runs and interventions) read it.
type botCallerKey struct{}

// withBotCaller marks ctx as a profiled, enabled bot's request on a route of
// disposition d.
func withBotCaller(ctx context.Context, d botDisposition) context.Context {
	return context.WithValue(ctx, botCallerKey{}, d)
}

// botCallerFrom reports whether the request is a profiled bot's, and on a
// route of which disposition.
func botCallerFrom(ctx context.Context) (botDisposition, bool) {
	d, ok := ctx.Value(botCallerKey{}).(botDisposition)
	return d, ok
}

// applyBotPolicy applies the disposition table to a profiled bot on a REST
// route (design §2.2(1)). It runs after authentication, so the caller is
// known; with no caller (AuthOff, an exempt route) or one who is not an
// agent it does nothing. A disabled bot is refused everything with
// bot_disabled, a refused route answers bot_route, each 403 and audited as
// access_denied with the reason. A route that serves the bot is told so
// through the context (botCallerFrom). A store failure refuses (fail closed).
func (s *Server) applyBotPolicy(rt route, next http.Handler) http.Handler {
	disposition := botRouteDispositions[rt.pattern]
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caller, ok := callerFrom(r.Context())
		if !ok || caller.Kind != store.PrincipalAgent {
			next.ServeHTTP(w, r)
			return
		}
		bot, err := s.store.BotStatus(r.Context(), caller.ID)
		if err != nil {
			slog.ErrorContext(r.Context(), "bots: read bot status failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		switch {
		case !bot.Profiled:
			next.ServeHTTP(w, r)
		case !bot.Enabled:
			s.refuseBot(w, r, caller.ID, errBotDisabled)
		case disposition == botRefuse:
			s.refuseBot(w, r, caller.ID, errBotRoute)
		default:
			next.ServeHTTP(w, r.WithContext(withBotCaller(r.Context(), disposition)))
		}
	})
}

var (
	errBotDisabled = &schema.Error{Code: schema.ErrorCodeBotDisabled, Message: "this bot is disabled"}
	errBotRoute    = &schema.Error{Code: schema.ErrorCodeBotRoute, Message: "this route is not open to a server bot"}
)

// botGateInput is how a route that changes an input of the frame gate
// (design §2.2(3)) runs inside the bot gate generation.
type botGateInput int

const (
	// botInputAlways: every request is a change.
	botInputAlways botGateInput = iota + 1
	// botInputWithBots: a request is a change only while some principal has a
	// bot profile. An edit, a removal or a rename changes an input of the
	// gate (a root's text, a trigger's existence, the name a mention
	// matches) for profiled bots only, so with no profiled bot on the server
	// it costs nothing.
	botInputWithBots
)

// botGateInputRoutes are the routes that commit a change to an input of the
// frame gate (design §2.2(3)): the channel turned private or archived, a
// member removed or banned, a principal disabled or hidden, a manifest
// written, a credential revoked or rotated, a message edited (a root's
// mention) or removed, a principal renamed (the mention rule matches the
// bot's current name), and what lowers the ceiling of a bot's sponsor (issue
// #3417): the sponsor moved, leaving or removed from the channel, its role
// changed, or disabled, alone or in bulk. guarded runs the handler of each
// inside the bot gate generation, so a frame gated before or during the change
// is never sent. The profile and the channel bot policy writes run their own store
// write inside it (putBotProfileGated, handlePutChannelBotPolicy).
// TestBotGateInputRoutes pins the list against the route table.
var botGateInputRoutes = map[string]botGateInput{
	"PUT /v1/channels/{id}/settings":                          botInputAlways,
	"DELETE /v1/channels/{channel}/members/{principal_id}":    botInputAlways,
	"PUT /v1/channels/{channel}/bans/{principal_id}":          botInputAlways,
	"POST /v1/principals/{id}/disable":                        botInputAlways,
	"POST /v1/principals/{id}/hide":                           botInputAlways,
	"POST /v1/principals/hide":                                botInputAlways,
	"PUT /v1/principals/{id}/manifest":                        botInputAlways,
	"PUT /v1/principals/{id}/sponsor":                         botInputAlways,
	"DELETE /v1/credentials/{credential_id}":                  botInputAlways,
	"DELETE /v1/credentials/current":                          botInputAlways,
	"DELETE /v1/credentials/mine/{id}":                        botInputAlways,
	"POST /v1/credentials/{credential_id}/rotate":             botInputAlways,
	"POST /v1/principals/{id}/credentials/revoke-all":         botInputAlways,
	"POST /v1/principals/{id}/issued/revoke-all":              botInputAlways,
	"PUT /v2/channels/{channel}/messages/{message_id}/body":   botInputWithBots,
	"DELETE /v2/channels/{channel}/messages/{message_id}":     botInputWithBots,
	"DELETE /v2/channels/{channel}/messages/{message_id}/own": botInputWithBots,
	"PUT /v1/principals/{id}/name":                            botInputWithBots,
	"POST /v1/channels/{channel}/leave":                       botInputWithBots, // the sponsor's leave suspends its bots' grants there (issue #3417)
	"PUT /v1/principals/{id}/role":                            botInputAlways,   // the owner mark or operator role a sponsor's ceiling rests on (issue #3417)
	"POST /v1/invites/{id}/disable-joiners":                   botInputAlways,   // disables principals in bulk, a bot or its sponsor among them (issue #3417)
	"POST /v1/principals/{id}/disable-invitees":               botInputAlways,   // as disable-joiners (issue #3417)
	"POST /v1/agents/scope-requests/{id}/apply":               botInputAlways,   // a scope request's apply writes the manifest (issue #3151)
}

const (
	// defaultBotGateBodyTimeout is how long the body of a request to a gate
	// input route may take to arrive (issue #3691). No bot waits for it; the
	// limit is so that none of these requests is held open for good.
	defaultBotGateBodyTimeout = 30 * time.Second
	// botGateUnusedBodyBytes bounds what is read, and thrown away, of a body
	// sent to a gate input route that takes none. It is what net/http itself
	// reads of a body its handler left, before it closes the connection.
	botGateUnusedBodyBytes = 256 << 10
)

// botGateBodyLimit is the most bytes the handler of a gate input route reads
// of its request body: the limit it decodes with. It is 0 for a handler that
// reads none. A handler that reads more than is said here gets an error, or an
// empty body where this says 0, never a wait inside the generation.
// TestBotGateBodyLimits pins each one against the handler's own.
func botGateBodyLimit(pattern string) int64 {
	switch pattern {
	case "PUT /v1/channels/{id}/settings",
		"PUT /v1/principals/{id}/manifest",
		"PUT /v1/principals/{id}/name",
		"PUT /v2/channels/{channel}/messages/{message_id}/body":
		return maxMessageBodyBytes
	case "POST /v1/principals/hide",
		"PUT /v1/principals/{id}/sponsor",
		"PUT /v1/principals/{id}/role",
		"POST /v1/invites/{id}/disable-joiners",
		"POST /v1/principals/{id}/disable-invitees":
		return inviteBodyMaxBytes
	case "POST /v1/principals/{id}/credentials/revoke-all":
		return revokeAllBodyMaxBytes
	}
	return 0
}

// botGateInputStep runs rt's handler inside the bot gate generation: counted
// in flight before the handler's transaction, and ended, by a defer, after it
// commits or rolls back, whatever the handler answers.
//
// While a generation is open no bot gets a frame, so it must not wait for the
// client (issue #3691). The request body is read first, in full, and the
// handler is given what arrived. Its answer is collected, and written once the
// generation has ended. The generation does not end at the handler's first
// write instead: that would rest on no handler writing before it commits.
//
// The handler cannot reach the connection through the writer it gets, so a
// route that streams its answer cannot be a gate input route. Whether bots
// exist is asked after the body is in, because a profile may be attached while
// it arrives.
func (s *Server) botGateInputStep(in botGateInput, rt route) http.Handler {
	limit := botGateBodyLimit(rt.pattern)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.readBotGateBody(w, r, limit) {
			return
		}
		if in == botInputWithBots {
			any, err := s.store.AnyBotProfiles(r.Context())
			if err != nil {
				// Fail closed: count it as a change.
				slog.ErrorContext(r.Context(), "bots: read whether bots exist failed", "error", err)
				any = true
			}
			if !any {
				rt.handler.ServeHTTP(w, r)
				return
			}
		}
		answer := newDispatchRecorder()
		func() {
			// A panic ends the generation too, and goes on as it was: nothing
			// is written.
			defer s.bots.begin()()
			rt.handler.ServeHTTP(answer, r)
		}()
		maps.Copy(w.Header(), answer.header)
		if answer.status != 0 {
			w.WriteHeader(answer.status)
		}
		if answer.body.Len() > 0 {
			_, _ = w.Write(answer.body.Bytes())
		}
	})
}

// readBotGateBody reads the body of a request to a gate input route, at most
// limit bytes of it, and leaves it in r.Body for the handler, which decodes
// and answers as it always did. A body over the limit is given to the handler
// with one byte too many, so the refusal is the handler's own. For a handler
// that reads no body (limit 0) what was sent is thrown away: net/http would
// otherwise read it when the handler answers, inside the generation.
//
// A body that breaks off, or takes longer than the time limit, is answered
// here with a 400, and the handler does not run: what it would do rests on a
// credential last checked when the last bytes came (issue #3426). If the
// credential had ended by then the answer is a 401 (credentialBodyWriter).
//
// It reports whether the handler may run. Once the body has been read to its
// end the time limit is over. Otherwise it stays: net/http reads on to the end
// of a body before or after it sends the answer, and then clears the deadline
// before it waits for the connection's next request.
func (s *Server) readBotGateBody(w http.ResponseWriter, r *http.Request, limit int64) bool {
	if r.Body == nil || r.Body == http.NoBody {
		return true
	}
	timeout := s.botGateBodyTimeout
	if timeout == 0 {
		timeout = defaultBotGateBodyTimeout
	}
	// Not every ResponseWriter can set a deadline (a test's cannot, nor the
	// admin door's, whose body is in memory); a real connection can, and that
	// is the one a slow sender is on.
	rc := http.NewResponseController(w)
	timed := rc.SetReadDeadline(time.Now().Add(timeout)) == nil

	var raw []byte
	var err error
	over := false
	if limit > 0 {
		raw, err = io.ReadAll(io.LimitReader(r.Body, limit+1))
		over = int64(len(raw)) > limit
	} else {
		var n int64
		n, err = io.Copy(io.Discard, io.LimitReader(r.Body, botGateUnusedBodyBytes+1))
		over = n > botGateUnusedBodyBytes
	}
	if err != nil {
		w.Header().Set("Connection", "close")
		writeError(w, http.StatusBadRequest, "invalid_request", "request body could not be read")
		return false
	}
	body := &botGateBody{Closer: r.Body, data: bytes.NewReader(raw), end: io.EOF}
	r.Body = body
	if over {
		body.end = &http.MaxBytesError{Limit: limit}
		if limit == 0 {
			// As net/http does with more than this left unread.
			w.Header().Set("Connection", "close")
		}
		return true
	}
	if timed {
		_ = rc.SetReadDeadline(time.Time{})
	}
	return true
}

// botGateBody is a request body that has arrived: the bytes, then end.
type botGateBody struct {
	io.Closer
	data *bytes.Reader
	end  error
}

func (b *botGateBody) Read(p []byte) (int, error) {
	if b.data.Len() == 0 {
		return 0, b.end
	}
	return b.data.Read(p)
}

// botRefusalFor turns a store refusal of the bot contract into its answer and
// its audit reason, or reports false for an error that is not one. The
// reasons are TM T13's codes; a policy that turned the bot away is answered
// bot_not_invoked, as design §2.2(4) answers it at the context route, and
// audited bot_policy_off.
func botRefusalFor(err error) (cerr *callError, reason string, ok bool) {
	switch {
	case errors.Is(err, store.ErrBotDisabled):
		return refuseWith(http.StatusForbidden, errBotDisabled), schema.ErrorCodeBotDisabled, true
	case errors.Is(err, store.ErrBotHostedUnavailable):
		return refuse(http.StatusForbidden, schema.ErrorCodeBotHostedUnavailable, "hosted bots receive nothing on this server yet"), schema.ErrorCodeBotHostedUnavailable, true
	case errors.Is(err, store.ErrBotPolicyOff):
		return refuse(http.StatusConflict, schema.ErrorCodeBotNotInvoked, "the trigger no longer invokes this bot"), schema.ErrorCodeBotPolicyOff, true
	case errors.Is(err, store.ErrBotNotInvoked):
		return refuse(http.StatusConflict, schema.ErrorCodeBotNotInvoked, "the trigger no longer invokes this bot"), schema.ErrorCodeBotNotInvoked, true
	case errors.Is(err, store.ErrBotTriggerNotFound):
		return refuseWith(http.StatusNotFound, errMessageNotFound), schema.ErrorCodeMessageNotFound, true
	case errors.Is(err, store.ErrNotChannelMember):
		return callChannelMissing, denyNotMember, true
	case errors.Is(err, store.ErrBotReadSuspended): // before ErrBotNoReadGrant, which it matches
		return callForbidden, schema.AccessDeniedReasonSponsorCeiling, true
	case errors.Is(err, store.ErrBotNoReadGrant), errors.Is(err, store.ErrBotNoWriteGrant):
		return callForbidden, denyChannelPermission, true
	case errors.Is(err, store.ErrBotInvokerGone):
		return refuse(http.StatusConflict, schema.ErrorCodeBotInvokerGone, "the trigger's author has left or can no longer see it"), schema.ErrorCodeBotInvokerGone, true
	case errors.Is(err, store.ErrBotProfileChanged):
		return refuse(http.StatusConflict, schema.ErrorCodeBotProfileChanged, "bot_revision is not the profile's current revision"), schema.ErrorCodeBotProfileChanged, true
	case errors.Is(err, store.ErrBotAlreadyReplied):
		return refuse(http.StatusConflict, schema.ErrorCodeBotAlreadyReplied, "this bot already answered this trigger"), schema.ErrorCodeBotAlreadyReplied, true
	case errors.Is(err, store.ErrBotAudience):
		return refuse(http.StatusConflict, schema.ErrorCodeBotAudience, "a server bot replies in its trigger's thread, to the trigger's readers"), schema.ErrorCodeBotAudience, true
	case errors.Is(err, store.ErrBotUnbound):
		return errBotUnbound, schema.ErrorCodeBotRoute, true
	}
	return nil, "", false
}

// errBotUnbound is a profiled bot's write that names no trigger, or another
// agent's that names one.
var errBotUnbound = refuse(http.StatusBadRequest, "invalid_request",
	"a server bot's write answers its trigger: in_reply_to (message_id on a run) and bot_revision come together, from server bots only")

// botRefused answers err when it is a refusal of the bot contract, audited as
// access_denied for the bot with its reason (TM T13), and reports whether it
// was.
func (s *Server) botRefused(ctx context.Context, botID int64, subject string, capability schema.Capability, channelID int64, err error) (*callError, bool) {
	cerr, reason, ok := botRefusalFor(err)
	if !ok {
		return nil, false
	}
	s.auditAgentDenial(ctx, botID, subject, capability, channelID, reason)
	return cerr, true
}

// botTriggerPermission is the channel permission a reply to trigger needs:
// post for a channel-wide trigger, whisper for a whisper.
func botTriggerPermission(trigger store.Message) schema.ChannelPermission {
	if trigger.Audience != nil {
		return schema.ChannelPermissionWhisper
	}
	return schema.ChannelPermissionPost
}

// botPost is one bound post of a profiled bot, from either front: the v2 REST
// post or MCP post_message.
type botPost struct {
	botID   int64
	subject string
	channel string
	req     schema.PostMessageRequestV2
}

// postBotReply is a profiled bot's post (design §2.2(5)), shared by the REST
// route and MCP post_message so the two answer alike. The request must name
// its trigger (in_reply_to) and the profile revision, and choose no audience
// or payload: a bot's reply is text, and takes its trigger's thread and
// readers. The trigger is read first through the frame gate, to learn which
// permission the reply needs (post, or whisper for a whisper trigger), which
// the manifest must grant and which spends messages.post; then the store
// decides everything again in the write transaction and stores the reply or
// nothing.
func (s *Server) postBotReply(ctx context.Context, p botPost) (schema.MessageV2, *callError) {
	req := p.req
	if req.InReplyTo <= 0 || req.BotRevision <= 0 {
		s.auditAgentDenial(ctx, p.botID, p.subject, schema.CapabilityMessagesPost, 0, schema.ErrorCodeBotRoute)
		return schema.MessageV2{}, errBotUnbound
	}
	if req.Audience != nil {
		return schema.MessageV2{}, refuse(http.StatusConflict, schema.ErrorCodeBotAudience, "a server bot's reply takes its trigger's audience and names none")
	}
	if req.Payload != nil {
		return schema.MessageV2{}, refuse(http.StatusBadRequest, "invalid_request", "a server bot's reply is text: it carries no payload")
	}
	if strings.TrimSpace(req.Body) == "" {
		return schema.MessageV2{}, refuse(http.StatusBadRequest, "invalid_request", "body must not be empty")
	}
	channel, err := s.store.ChannelByName(ctx, p.channel)
	if errors.Is(err, store.ErrNotFound) {
		return schema.MessageV2{}, callChannelMissing
	}
	if err != nil {
		logStoreErr(ctx, "bots: find channel failed", err)
		return schema.MessageV2{}, callInternal
	}
	trigger, err := s.store.BotFrame(ctx, p.botID, channel.ID, req.InReplyTo)
	if cerr, refused := s.botRefused(ctx, p.botID, p.subject, schema.CapabilityMessagesPost, channel.ID, err); refused {
		return schema.MessageV2{}, cerr
	}
	if err != nil {
		slog.ErrorContext(ctx, "bots: read trigger failed", "principal", p.botID, "error", err)
		return schema.MessageV2{}, callInternal
	}
	m, allowed, err := s.agentManifestCheck(ctx, p.botID, p.subject, schema.CapabilityMessagesPost, channel.ID, botTriggerPermission(trigger))
	if err != nil {
		slog.ErrorContext(ctx, "bots: load manifest failed", "principal", p.botID, "error", err)
		return schema.MessageV2{}, callInternal
	}
	if !allowed {
		return schema.MessageV2{}, callForbidden
	}
	if limited := s.spendAgentBudget(ctx, p.botID, p.subject, m, schema.CapabilityMessagesPost); limited != nil {
		return schema.MessageV2{}, &callError{limited: limited}
	}
	if h := s.botHooks.beforeReply; h != nil {
		h(req.InReplyTo)
	}
	stored, recipients, err := s.store.InsertBotReply(ctx, store.BotReply{
		BotID: p.botID, ChannelID: channel.ID, TriggerID: req.InReplyTo, Revision: req.BotRevision,
		ThreadRootID: req.ThreadRootID, Body: req.Body,
	})
	if cerr, refused := s.botRefused(ctx, p.botID, p.subject, schema.CapabilityMessagesPost, channel.ID, err); refused {
		return schema.MessageV2{}, cerr
	}
	if err != nil {
		if serr := s.scopedPostRefusal(ctx, err, channel.ID, p.botID, p.subject); serr != nil {
			return schema.MessageV2{}, refuseWith(scopedPostStatus(serr.Code), serr)
		}
		return schema.MessageV2{}, callInternal
	}
	s.metrics.messagePosted(store.PrincipalAgent)
	message := messageV2FromStore(stored)
	// Persist-then-broadcast, as for any reply (postReply): a whisper reply
	// to its recipients' v2 sockets only, a channel-wide one as a reply.
	if stored.Audience != nil {
		s.hub.BroadcastMessageV2(ctx, message, recipients)
	} else {
		messageV0 := messageV0FromStore(stored)
		s.hub.BroadcastMessage(ctx, messageV0)
		s.hub.BroadcastReply(ctx, messageV1FromStore(stored), message)
		s.broadcaster.BroadcastMessage(ctx, messageV0)
	}
	s.events.notifyReadState(channel.ID, p.botID)
	s.messageCommitted(channel.ID, stored.ID, p.botID)
	return message, nil
}

// handleBotPostV2 is POST /v2/channels/{channel}/messages for a profiled bot
// (bot_bound): postBotReply.
func (s *Server) handleBotPostV2(w http.ResponseWriter, r *http.Request, req schema.PostMessageRequestV2) {
	caller, _ := callerFrom(r.Context())
	if req.AuthorID != 0 && req.AuthorID != caller.ID {
		writeError(w, http.StatusForbidden, errForbidden.Code, "author_id must be the caller")
		return
	}
	req.AuthorID = caller.ID
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	message, cerr := s.postBotReply(r.Context(), botPost{botID: caller.ID, subject: r.Pattern, channel: r.PathValue("channel"), req: req})
	if cerr != nil {
		writeCallError(w, cerr)
		return
	}
	writeJSON(w, http.StatusCreated, schema.PostMessageResponseV2{Message: message})
}

// botContextAttempts bounds how often the context route reads again when a
// change to the gate's inputs was in flight during its read (design §2.2(3):
// the generation gates the context route too).
const botContextAttempts = 3

// handleGetBotContext serves GET
// /v2/channels/{channel}/messages/{message_id}/context?limit=N&revision=R
// (design §2.2(4)): what a profiled bot may read to answer one trigger. It is
// bot-only: anyone else is refused before anything is looked up. The store
// decides it all in one read transaction (store.BotContext); the answer is
// checked against the schema's validator before it is sent. 404 for a channel
// that does not exist or the bot is not in, the same for both, and for a
// trigger that is gone; 409 bot_not_invoked, bot_invoker_gone or
// bot_profile_changed as design §2.2(4) lists; 403 forbidden for a member
// bot that may not read the channel, bot_disabled or bot_hosted_unavailable.
// A 200 always holds the trigger.
func (s *Server) handleGetBotContext(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if _, bot := botCallerFrom(ctx); !authed || !bot {
		writeError(w, http.StatusForbidden, errForbidden.Code, "this route is for server bots only")
		return
	}
	triggerID, err := strconv.ParseInt(r.PathValue("message_id"), 10, 64)
	if err != nil || triggerID <= 0 {
		writeError(w, http.StatusNotFound, errMessageNotFound.Code, errMessageNotFound.Message)
		return
	}
	revision, err := strconv.ParseInt(r.URL.Query().Get("revision"), 10, 64)
	if err != nil || revision <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "revision must be the bot profile's revision, a positive integer")
		return
	}
	limit := 0
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > schema.MaxBotContextMessages {
			writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 0 and 50")
			return
		}
		limit = n
		if n == 0 {
			limit = -1
		}
	}
	// Membership before the manifest (issue #3417): a channel the bot is not
	// in answers as one that does not exist.
	channel, ok := s.channelForCaller(w, r, r.PathValue("channel"), schema.CapabilityMessagesRead, schema.ChannelPermissionRead)
	if !ok {
		return
	}
	var res store.BotContextResult
	stable := false
	for attempt := 0; attempt < botContextAttempts && !stable; attempt++ {
		stamp := s.bots.snapshot()
		res, err = s.store.BotContext(ctx, caller.ID, channel.ID, triggerID, revision, limit, s.now())
		if cerr, refused := s.botRefused(ctx, caller.ID, r.Pattern, schema.CapabilityMessagesRead, channel.ID, err); refused {
			writeCallError(w, cerr)
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "bots: read context failed", "principal", caller.ID, "error", err)
			writeInternalError(w)
			return
		}
		stable = s.bots.current(stamp)
	}
	if !stable {
		// A change to the gate's inputs was in flight at every read: the
		// answer may be the state from before it, so none is given.
		s.auditAgentDenial(ctx, caller.ID, r.Pattern, schema.CapabilityMessagesRead, channel.ID, schema.ErrorCodeBotNotInvoked)
		writeError(w, http.StatusConflict, schema.ErrorCodeBotNotInvoked, "the bot's gate changed during the read; fetch the context again")
		return
	}
	doc := schema.MessageContextV1{Schema: schema.MessageContextSchemaV1, Trigger: messageV2FromStore(res.Trigger),
		Messages: make([]schema.MessageV2, 0, len(res.Messages)), Authors: res.Authors}
	for _, m := range res.Messages {
		doc.Messages = append(doc.Messages, messageV2FromStore(m))
	}
	if err := doc.Validate(); err != nil {
		// Fail closed: a context the schema refuses is never sent.
		slog.ErrorContext(ctx, "bots: built an invalid context", "principal", caller.ID, "trigger", triggerID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// handleGetChannelBotPolicy serves GET /v1/channels/{channel}/bot-policy (a
// channel manager, or manage_channels; the route class checks): the policy as
// stored, or its defaults.
func (s *Server) handleGetChannelBotPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "bots: find channel failed", err)
		writeInternalError(w)
		return
	}
	policy, err := s.store.ChannelBotPolicy(ctx, channel.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "bots: read channel bot policy failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

// handlePutChannelBotPolicy serves PUT /v1/channels/{channel}/bot-policy (a
// channel manager, or manage_channels; design §2.5): a full replacement of
// the channel's bot policy, always_on and hosted opt-ins. It is its own
// route; the general settings route stays manage_channels-only. The write
// runs inside the bot gate generation, is audited
// bot_channel_policy_changed, and drops the channel's bots' sockets after it
// commits.
func (s *Server) handlePutChannelBotPolicy(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "bots: find channel failed", err)
		writeInternalError(w)
		return
	}
	var req schema.PutChannelBotPolicyRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be a channel bot policy with bots set")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	res, err := s.putChannelBotPolicyGated(ctx, channel.ID, req)
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		s.refuseRoom(w, r, room)
		return
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrBotOptInNotBot):
		writeError(w, http.StatusBadRequest, "invalid_request", "every hosted opt-in must name a server bot")
		return
	case err != nil:
		slog.ErrorContext(ctx, "bots: put channel bot policy failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	// A change wrote its notice in the channel (server-chatbots.md §2.5,
	// issue #3189), beside its audit row; the channel's events sockets send
	// it.
	if res.Changed {
		s.events.notifyNotices(channel.ID)
	}
	for _, id := range res.Bots {
		s.dropBotSubscriptions(id)
	}
	writeJSON(w, http.StatusOK, schema.PutChannelBotPolicyResponseV1{Policy: res.Policy})
}

// putChannelBotPolicyGated is the store write inside the bot gate generation
// (design §2.2(3)).
func (s *Server) putChannelBotPolicyGated(ctx context.Context, channelID int64, req schema.PutChannelBotPolicyRequestV1) (store.ChannelBotPolicyWrite, error) {
	defer s.bots.begin()()
	return s.store.PutChannelBotPolicy(ctx, auditActor(ctx), channelID, req, s.now())
}

// botInterventionDoc is doc as a profiled bot is shown it (cancel-only,
// design §2.2(1)): the projection, checked. Any kind but cancel is never
// shown: the callers have refused it already (store.ListSessionCancels,
// answerableIntervention), so one here is a server fault.
func botInterventionDoc(ctx context.Context, doc schema.InterventionV1) (schema.BotInterventionV1, *callError) {
	out, ok := schema.BotInterventionFrom(doc)
	if !ok {
		slog.ErrorContext(ctx, "bots: a non-cancel intervention reached a bot", "intervention", doc.ID)
		return schema.BotInterventionV1{}, callInternal
	}
	if err := out.Validate(); err != nil {
		slog.ErrorContext(ctx, "bots: built an invalid bot intervention", "intervention", doc.ID, "error", err)
		return schema.BotInterventionV1{}, callInternal
	}
	return out, nil
}

// botInterventionList is resp as a profiled bot is shown it, projected and
// checked.
func botInterventionList(ctx context.Context, resp schema.ListInterventionsResponseV1) (schema.ListBotInterventionsResponseV1, *callError) {
	out := schema.ListBotInterventionsResponseV1{Interventions: make([]schema.BotInterventionV1, 0, len(resp.Interventions))}
	for _, doc := range resp.Interventions {
		b, cerr := botInterventionDoc(ctx, doc)
		if cerr != nil {
			return schema.ListBotInterventionsResponseV1{}, cerr
		}
		out.Interventions = append(out.Interventions, b)
	}
	if err := out.Validate(); err != nil {
		slog.ErrorContext(ctx, "bots: built an invalid bot intervention list", "error", err)
		return schema.ListBotInterventionsResponseV1{}, callInternal
	}
	return out, nil
}

// interventionListFor is the list document the call is answered with: the
// full one, or for a bot its projection.
func interventionListFor(ctx context.Context, call sessionCall, list []store.Intervention) (any, int, *callError) {
	resp, cerr := checkedInterventionList(ctx, list)
	if cerr != nil {
		return nil, 0, cerr
	}
	if !call.bot {
		return resp, len(resp.Interventions), nil
	}
	b, cerr := botInterventionList(ctx, resp)
	if cerr != nil {
		return nil, 0, cerr
	}
	return b, len(b.Interventions), nil
}

// interventionDocFor is the intervention document the call is answered with:
// the full one, or for a bot its projection.
func interventionDocFor(ctx context.Context, call sessionCall, doc schema.InterventionV1) (any, *callError) {
	if !call.bot {
		return doc, nil
	}
	b, cerr := botInterventionDoc(ctx, doc)
	if cerr != nil {
		return nil, cerr
	}
	return b, nil
}
