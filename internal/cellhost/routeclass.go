package cellhost

import (
	"net/http"
	"time"
)

// The route-class table of §10.3.2 (issue #3285). Every route a cell serves
// has one class, which says how it holds an admission slot, whether it may
// borrow above its cell's share (decision Q15b: only bounded work does), and
// the deadlines its slot carries (decision Q15a). TestRouteClassTable fails
// on a route of the server's table that is not here, and on a row here that
// is not a route.

// routeClass is a route's admission class.
type routeClass int

const (
	// classBounded is ordinary work whose time the server sets: it holds a
	// slot for the whole request and may borrow.
	classBounded routeClass = iota + 1
	// classUpload holds a slot for the whole request, its body read
	// included, and never borrows: its time is the client's.
	classUpload
	// classLongRead holds a slot for the whole request, its response write
	// included, and never borrows.
	classLongRead
	// classUpgrade is a socket: it holds a slot only until its handshake
	// hijacks the connection.
	classUpgrade
	// classLongWait is the MCP endpoint, where await_decision gives its
	// slot back between polls (server.Admission.Park). It never borrows:
	// a large body is read for up to two minutes.
	classLongWait
	// classWebClient is the web client's files, which anyone may ask for
	// without an account (issue #3420). It never borrows, holds its slot
	// only until its response begins, and has a limit of its own
	// (admission.web) for the rest: its time is the client's.
	classWebClient
)

// String is the class's name in the design's table.
func (c routeClass) String() string {
	switch c {
	case classBounded:
		return "request/bounded"
	case classUpload:
		return "request/unbounded (upload)"
	case classLongRead:
		return "request/unbounded (long read)"
	case classUpgrade:
		return "upgrade"
	case classLongWait:
		return "long_wait"
	case classWebClient:
		return "request/unbounded (web client)"
	}
	return "unclassified"
}

// bounded reports whether the class's time is the server's, so that it may
// borrow a slot above its cell's share (Q15b).
func (c routeClass) bounded() bool { return c == classBounded }

// slotDeadlines are the connection deadlines set when a slot is granted to
// a request that is not hijacked (Q15a), each counted from the grant. body
// bounds the request body's read; it is cleared once the body is read, so it
// never ends a request that is merely slow to answer. write bounds the
// response.
type slotDeadlines struct {
	body  time.Duration
	write time.Duration
}

// defaultDeadlines is the table of Q15a. The body read is 10 s but for
// uploads; the large /mcp body keeps its own 2 minutes (mcp_auth.go sets
// it, after this). The write deadlines leave room for the class's work:
// an upload's body, a long read's response, await_decision's 60 s cap.
//
// The web client's is a file at a time, for anyone, so it is the shortest a
// slow phone allows (§10.3.8): the first load is 0.6 MB compressed, which
// 60 s carries at 10 KB/s (80 kbit/s), and 2.3 MB when no gzip worker is
// free, at 38 KB/s (310 kbit/s).
func defaultDeadlines() map[routeClass]slotDeadlines {
	return map[routeClass]slotDeadlines{
		classBounded:   {body: 10 * time.Second, write: 30 * time.Second},
		classUpload:    {body: 2 * time.Minute, write: 3 * time.Minute},
		classLongRead:  {body: 10 * time.Second, write: 5 * time.Minute},
		classUpgrade:   {body: 10 * time.Second, write: 10 * time.Second},
		classLongWait:  {body: 10 * time.Second, write: 4 * time.Minute},
		classWebClient: {body: 10 * time.Second, write: time.Minute},
	}
}

// routeClassifier finds a request's route by the same patterns the cell's
// mux matches, before the cell runs any code.
type routeClassifier struct {
	mux *http.ServeMux
}

func newRouteClassifier() *routeClassifier {
	mux := http.NewServeMux()
	for pattern := range routeClasses {
		mux.Handle(pattern, http.NotFoundHandler())
	}
	return &routeClassifier{mux: mux}
}

// classify is r's class. A request that matches no route (the cell answers
// it 404 or 405 at once) is bounded work.
func (rc *routeClassifier) classify(r *http.Request) routeClass {
	_, pattern := rc.mux.Handler(r)
	if c, ok := routeClasses[pattern]; ok {
		return c
	}
	return classBounded
}

// routeClasses is every route's class, by the pattern of the server's route
// table (internal/server routes.go and static.go).
var routeClasses = map[string]routeClass{
	// upgraded sockets: a slot only for the handshake
	"GET /v0/ws":                 classUpgrade,
	"GET /v1/events/person/ws":   classUpgrade,
	"GET /v1/events/ws":          classUpgrade,
	"GET /v1/voice/occupancy/ws": classUpgrade,
	"GET /v1/voice/ws":           classUpgrade,
	"GET /v1/ws":                 classUpgrade,
	"GET /v2/ws":                 classUpgrade,
	// the MCP endpoint: await_decision parks between polls; large bodies read for up to 2 minutes, so it never borrows
	"/mcp": classLongWait,
	// uploads: the body read is the client's pace
	"POST /v1/dms/{conversation}/files": classUpload,
	"POST /v2/channels/{channel}/files": classUpload,
	"PUT /v1/principals/{id}/avatar":    classUpload,
	// the web client's files: anyone's, under a limit of their own
	"GET /app/": classWebClient,
	// long reads: history pages, search, audit, file and avatar downloads
	"GET /v0/channels/{channel}/messages":             classLongRead,
	"GET /v1/audit":                                   classLongRead,
	"GET /v1/audit/permissions":                       classLongRead,
	"GET /v1/channels/{channel}/messages":             classLongRead,
	"GET /v1/dms/{conversation}/files/{file}/content": classLongRead,
	"GET /v1/dms/{conversation}/messages":             classLongRead,
	"GET /v1/dms/{conversation}/search":               classLongRead,
	"GET /v1/principals/{id}/avatar":                  classLongRead,
	"GET /v2/channels/{channel}/messages":             classLongRead,
	"GET /v2/channels/{channel}/messages/search":      classLongRead,
	"GET /v2/files/{id}":                              classLongRead,
	// Every other route: bounded work, its time set by the server, not the client.
	"DELETE /v1/badges/{id}":                                                               classBounded,
	"DELETE /v1/blocks/{principal_id}":                                                     classBounded,
	"DELETE /v1/channels/{channel}/bans/{principal_id}":                                    classBounded,
	"DELETE /v1/channels/{channel}/members/{principal_id}":                                 classBounded,
	"DELETE /v1/channels/{channel}/nets/{net}":                                             classBounded,
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}":                      classBounded,
	"DELETE /v1/channels/{channel}/voice/camera":                                           classBounded,
	"DELETE /v1/channels/{channel}/voice/companion":                                        classBounded,
	"DELETE /v1/channels/{channel}/voice/companion/audio":                                  classBounded,
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}":                      classBounded,
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute":                 classBounded,
	"DELETE /v1/channels/{channel}/voice/share":                                            classBounded,
	"DELETE /v1/credentials/current":                                                       classBounded,
	"DELETE /v1/credentials/mine/{id}":                                                     classBounded,
	"DELETE /v1/credentials/{credential_id}":                                               classBounded,
	"DELETE /v1/dms/{conversation}/messages/{message}":                                     classBounded,
	"DELETE /v1/hooks/{id}":                                                                classBounded,
	"DELETE /v1/invites/{id}":                                                              classBounded,
	"DELETE /v1/notices/mine/{id}":                                                         classBounded,
	"DELETE /v1/notifications/channels/{channel_id}":                                       classBounded,
	"DELETE /v1/password/recovery/requests/{id}":                                           classBounded,
	"DELETE /v1/principals/{id}/avatar":                                                    classBounded,
	"DELETE /v1/principals/{id}/badges/{badge_id}":                                         classBounded,
	"DELETE /v1/push/registrations/{id}":                                                   classBounded,
	"DELETE /v1/sessions/{id}":                                                             classBounded,
	"DELETE /v1/sign-in-links/mine/{id}":                                                   classBounded,
	"DELETE /v1/sign-in-links/{id}":                                                        classBounded,
	"DELETE /v2/channels/{channel}/messages/{message_id}":                                  classBounded,
	"DELETE /v2/channels/{channel}/messages/{message_id}/own":                              classBounded,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                classBounded,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}": classBounded,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}":          classBounded,
	"GET /get-conch":                                             classBounded,
	"GET /get-conch/style.css":                                   classBounded,
	"GET /healthz":                                               classBounded,
	"GET /v1/admin/actions":                                      classBounded,
	"GET /v1/agents/scope-requests":                              classBounded,
	"GET /v1/agents/settings":                                    classBounded,
	"GET /v1/approvals":                                          classBounded,
	"GET /v1/approvals/{id}":                                     classBounded,
	"GET /v1/badges":                                             classBounded,
	"GET /v1/blocks":                                             classBounded,
	"GET /v1/bots/me":                                            classBounded,
	"GET /v1/bots/{id}":                                          classBounded,
	"GET /v1/calls/current":                                      classBounded,
	"GET /v1/channels":                                           classBounded,
	"GET /v1/channels/{channel}/authors":                         classBounded,
	"GET /v1/channels/{channel}/bans":                            classBounded,
	"GET /v1/channels/{channel}/bot-policy":                      classBounded,
	"GET /v1/channels/{channel}/members":                         classBounded,
	"GET /v1/channels/{channel}/nets":                            classBounded,
	"GET /v1/channels/{channel}/notices":                         classBounded,
	"GET /v1/channels/{channel}/voice":                           classBounded,
	"GET /v1/channels/{channel}/voice/mutes":                     classBounded,
	"GET /v1/credentials/mine":                                   classBounded,
	"GET /v1/directory/channels":                                 classBounded,
	"GET /v1/directory/members":                                  classBounded,
	"GET /v1/dms":                                                classBounded,
	"GET /v1/dms/preferences":                                    classBounded,
	"GET /v1/dms/settings":                                       classBounded,
	"GET /v1/dms/snapshot":                                       classBounded,
	"GET /v1/dms/{conversation}":                                 classBounded,
	"GET /v1/dms/{conversation}/calls":                           classBounded,
	"GET /v1/dms/{conversation}/changes":                         classBounded,
	"GET /v1/dms/{conversation}/files/{file}":                    classBounded,
	"GET /v1/guests":                                             classBounded,
	"GET /v1/hooks":                                              classBounded,
	"GET /v1/interventions/{id}":                                 classBounded,
	"GET /v1/invites":                                            classBounded,
	"GET /v1/invites/settings":                                   classBounded,
	"GET /v1/invites/{id}/principals":                            classBounded,
	"GET /v1/join":                                               classBounded,
	"GET /v1/join/settings":                                      classBounded,
	"GET /v1/notices/mine":                                       classBounded,
	"GET /v1/notifications/channels":                             classBounded,
	"GET /v1/notifications/channels/{channel_id}":                classBounded,
	"GET /v1/notifications/pending":                              classBounded,
	"GET /v1/notifications/preferences":                          classBounded,
	"GET /v1/password/recovery/codes":                            classBounded,
	"GET /v1/password/recovery/instructions":                     classBounded,
	"GET /v1/password/recovery/requests":                         classBounded,
	"GET /v1/permissions":                                        classBounded,
	"GET /v1/permissions/why":                                    classBounded,
	"GET /v1/preview":                                            classBounded,
	"GET /v1/principals":                                         classBounded,
	"GET /v1/principals/{id}/bot-profile":                        classBounded,
	"GET /v1/principals/{id}/credentials":                        classBounded,
	"GET /v1/principals/{id}/manifest":                           classBounded,
	"GET /v1/push/config":                                        classBounded,
	"GET /v1/push/registrations/mine":                            classBounded,
	"GET /v1/read-state":                                         classBounded,
	"GET /v1/reports":                                            classBounded,
	"GET /v1/reports/{id}":                                       classBounded,
	"GET /v1/runs":                                               classBounded,
	"GET /v1/runs/{id}":                                          classBounded,
	"GET /v1/runs/{id}/activity":                                 classBounded,
	"GET /v1/runs/{id}/interventions":                            classBounded,
	"GET /v1/sessions":                                           classBounded,
	"GET /v1/sessions/{id}/interventions":                        classBounded,
	"GET /v1/sign-in-links/mine":                                 classBounded,
	"GET /v1/temporary-rooms/settings":                           classBounded,
	"GET /v1/translation/preferences":                            classBounded,
	"GET /v1/translation/settings":                               classBounded,
	"GET /v1/voice/occupancy":                                    classBounded,
	"GET /v1/voice/preferences":                                  classBounded,
	"GET /v1/whoami":                                             classBounded,
	"GET /v2/channels/{channel}/messages/{message_id}/context":   classBounded,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions": classBounded,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": classBounded,
	"GET /v2/channels/{channel}/messages/{message_id}/revisions":         classBounded,
	"GET /v2/channels/{channel}/reactions":                               classBounded,
	"GET /v2/files/{id}/meta":                                            classBounded,
	"GET /v2/invites":                                                    classBounded,
	"GET /v2/invites/requests":                                           classBounded,
	"GET /v2/invites/{id}/joiners":                                       classBounded,
	"GET /v2/notifications/pending":                                      classBounded,
	"GET /{$}":                                                           classBounded,
	"PATCH /v1/dms/{conversation}/messages/{message}":                    classBounded,
	"PATCH /v1/notifications/channels/{channel_id}":                      classBounded,
	"POST /v0/channels":                                                  classBounded,
	"POST /v0/channels/{channel}/messages":                               classBounded,
	"POST /v0/principals":                                                classBounded,
	"POST /v1/admin/actions":                                             classBounded,
	"POST /v1/admin/actions/{approval_id}/run":                           classBounded,
	"POST /v1/agents/scope-requests/{id}/apply":                          classBounded,
	"POST /v1/approvals":                                                 classBounded,
	"POST /v1/approvals/{id}/decisions":                                  classBounded,
	"POST /v1/badges":                                                    classBounded,
	"POST /v1/calls/{call}/accept":                                       classBounded,
	"POST /v1/calls/{call}/cancel":                                       classBounded,
	"POST /v1/calls/{call}/decline":                                      classBounded,
	"POST /v1/calls/{call}/hangup":                                       classBounded,
	"POST /v1/calls/{call}/session":                                      classBounded,
	"POST /v1/channels":                                                  classBounded,
	"POST /v1/channels/{lobby}/temporary-rooms":                          classBounded,
	"POST /v1/channels/{channel}/join":                                   classBounded,
	"POST /v1/channels/{channel}/leave":                                  classBounded,
	"POST /v1/channels/{channel}/members":                                classBounded,
	"POST /v1/channels/{channel}/messages":                               classBounded,
	"POST /v1/channels/{channel}/nets":                                   classBounded,
	"POST /v1/channels/{channel}/voice/camera":                           classBounded,
	"POST /v1/channels/{channel}/voice/companion":                        classBounded,
	"POST /v1/channels/{channel}/voice/session":                          classBounded,
	"POST /v1/channels/{channel}/voice/share":                            classBounded,
	"POST /v1/channels/{channel}/voice/transmit":                         classBounded,
	"POST /v1/credentials/{credential_id}/renew":                         classBounded,
	"POST /v1/credentials/{credential_id}/rotate":                        classBounded,
	"POST /v1/dms":                                                       classBounded,
	"POST /v1/dms/{conversation}/calls":                                  classBounded,
	"POST /v1/dms/{conversation}/messages":                               classBounded,
	"POST /v1/guest/convert":                                             classBounded,
	"POST /v1/guest/end":                                                 classBounded,
	"POST /v1/guests/end":                                                classBounded,
	"POST /v1/guests/{id}/conversion-permit":                             classBounded,
	"POST /v1/guests/{id}/end":                                           classBounded,
	"POST /v1/hooks":                                                     classBounded,
	"POST /v1/hooks/{token}":                                             classBounded,
	"POST /v1/interventions/{id}/ack":                                    classBounded,
	"POST /v1/invites":                                                   classBounded,
	"POST /v1/invites/preview":                                           classBounded,
	"POST /v1/invites/redeem":                                            classBounded,
	"POST /v1/invites/redeem-guest":                                      classBounded,
	"POST /v1/invites/{id}/disable-joiners":                              classBounded,
	"POST /v1/join/account":                                              classBounded,
	"POST /v1/join/guest":                                                classBounded,
	"POST /v1/login":                                                     classBounded,
	"POST /v1/login/totp":                                                classBounded,
	"POST /v1/password/mine":                                             classBounded,
	"POST /v1/password/recovery/codes":                                   classBounded,
	"POST /v1/password/recovery/codes/redeem":                            classBounded,
	"POST /v1/password/recovery/requests":                                classBounded,
	"POST /v1/password/recovery/requests/{id}/issue":                     classBounded,
	"POST /v1/password/reset":                                            classBounded,
	"POST /v1/principals/hide":                                           classBounded,
	"POST /v1/principals/{id}/credentials":                               classBounded,
	"POST /v1/principals/{id}/credentials/revoke-all":                    classBounded,
	"POST /v1/principals/{id}/disable":                                   classBounded,
	"POST /v1/principals/{id}/disable-invitees":                          classBounded,
	"POST /v1/principals/{id}/enable":                                    classBounded,
	"POST /v1/principals/{id}/hide":                                      classBounded,
	"POST /v1/principals/{id}/issued/revoke-all":                         classBounded,
	"POST /v1/principals/{id}/sign-in-links":                             classBounded,
	"POST /v1/push/registrations":                                        classBounded,
	"POST /v1/reauth":                                                    classBounded,
	"POST /v1/reports":                                                   classBounded,
	"POST /v1/runs/{id}/activity":                                        classBounded,
	"POST /v1/runs/{id}/interventions":                                   classBounded,
	"POST /v1/runs/{id}/state":                                           classBounded,
	"POST /v1/sessions":                                                  classBounded,
	"POST /v1/sessions/{id}/heartbeat":                                   classBounded,
	"POST /v1/sessions/{id}/runs":                                        classBounded,
	"POST /v1/setup/redeem":                                              classBounded,
	"POST /v1/sign-in-links/mine":                                        classBounded,
	"POST /v1/sign-in-links/preview":                                     classBounded,
	"POST /v1/sign-in-links/redeem":                                      classBounded,
	"POST /v1/temporary-rooms/{id}/join":                                 classBounded,
	"POST /v1/totp/confirm":                                              classBounded,
	"POST /v1/totp/enroll":                                               classBounded,
	"POST /v1/totp/remove":                                               classBounded,
	"POST /v1/ws-tickets":                                                classBounded,
	"POST /v2/channels/{channel}/messages":                               classBounded,
	"POST /v2/channels/{channel}/translations":                           classBounded,
	"POST /v2/invites":                                                   classBounded,
	"POST /v2/invites/preview":                                           classBounded,
	"POST /v2/invites/redeem":                                            classBounded,
	"POST /v2/invites/requests":                                          classBounded,
	"POST /v2/invites/requests/{id}/claim":                               classBounded,
	"PUT /v1/agents/settings":                                            classBounded,
	"PUT /v1/badges/{id}":                                                classBounded,
	"PUT /v1/blocks/{principal_id}":                                      classBounded,
	"PUT /v1/channels/{channel}/bans/{principal_id}":                     classBounded,
	"PUT /v1/channels/{channel}/bot-policy":                              classBounded,
	"PUT /v1/channels/{channel}/members/{principal_id}":                  classBounded,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":       classBounded,
	"PUT /v1/channels/{channel}/read-state":                              classBounded,
	"PUT /v1/channels/{channel}/voice/companion/audio":                   classBounded,
	"PUT /v1/channels/{channel}/voice/presence-state":                    classBounded,
	"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":  classBounded,
	"PUT /v1/channels/{id}/name":                                         classBounded,
	"PUT /v1/channels/{id}/settings":                                     classBounded,
	"PUT /v1/channels/{id}/topic":                                        classBounded,
	"PUT /v1/dms/preferences":                                            classBounded,
	"PUT /v1/dms/settings":                                               classBounded,
	"PUT /v1/dms/{conversation}/read-state":                              classBounded,
	"PUT /v1/dms/{conversation}/state":                                   classBounded,
	"PUT /v1/invites/settings":                                           classBounded,
	"PUT /v1/join/settings":                                              classBounded,
	"PUT /v1/notifications/preferences":                                  classBounded,
	"PUT /v1/password/mine":                                              classBounded,
	"PUT /v1/password/recovery/instructions":                             classBounded,
	"PUT /v1/permissions":                                                classBounded,
	"PUT /v1/permissions/setup":                                          classBounded,
	"PUT /v1/principals/{id}/badges/{badge_id}":                          classBounded,
	"PUT /v1/principals/{id}/bot-profile":                                classBounded,
	"PUT /v1/principals/{id}/dm-permission":                              classBounded,
	"PUT /v1/principals/{id}/invite-permission":                          classBounded,
	"PUT /v1/principals/{id}/manifest":                                   classBounded,
	"PUT /v1/principals/{id}/name":                                       classBounded,
	"PUT /v1/principals/{id}/role":                                       classBounded,
	"PUT /v1/principals/{id}/sponsor":                                    classBounded,
	"PUT /v1/principals/{id}/voice-permission":                           classBounded,
	"PUT /v1/push/registrations/{id}":                                    classBounded,
	"PUT /v1/reports/{id}":                                               classBounded,
	"PUT /v1/temporary-rooms/settings":                                   classBounded,
	"PUT /v1/temporary-rooms/{id}":                                       classBounded,
	"DELETE /v1/temporary-rooms/{id}":                                    classBounded,
	"GET /v1/temporary-rooms/{id}/messages":                              classBounded,
	"PUT /v1/translation/preferences":                                    classBounded,
	"PUT /v1/translation/settings":                                       classBounded,
	"PUT /v1/voice/preferences":                                          classBounded,
	"PUT /v2/channels/{channel}/messages/{message_id}/body":              classBounded,
	"PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": classBounded,
	// The passkey routes (issue #3084): bounded, like the credential and
	// two-factor routes.
	"DELETE /v1/passkeys/mine/{id}":     classBounded,
	"DELETE /v1/passkeys/{id}":          classBounded,
	"GET /.well-known/webauthn":         classBounded,
	"GET /v1/passkeys/mine":             classBounded,
	"GET /v1/principals/{id}/passkeys":  classBounded,
	"POST /v1/passkeys/register/begin":  classBounded,
	"POST /v1/passkeys/register/finish": classBounded,
	"PUT /v1/passkeys/mine/{id}":        classBounded,
}
