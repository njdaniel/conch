package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const roomRefusalText = "this cannot be done in a temporary room"

var (
	expectRoomAllowed   = roomPolicy{kind: roomAllowed}
	expectRoomPath      = roomPolicy{kind: roomPath}
	expectRoomInRequest = roomPolicy{kind: roomInRequest}
	expectRoomRefused   = roomPolicy{kind: roomRefused, message: roomRefusalText}
)

// routeRoomPolicies is the independently stated temporary-room decision of
// every route that takes a channel (issue #3232, design
// docs/design/permissions-v2/03-design.md §6.5, §6.8 and §6.9), in its path,
// its query or its body. TestRouteTable pins the table against it. A route
// on which the design is silent is refused; changing one to allowed is an
// authorization decision.
var routeRoomPolicies = map[string]roomPolicy{
	"GET /v0/ws":                                                                           expectRoomAllowed,
	"GET /v1/ws":                                                                           expectRoomAllowed,
	"GET /v2/ws":                                                                           expectRoomAllowed,
	"GET /v1/events/ws":                                                                    expectRoomAllowed,
	"POST /v1/channels/{channel}/join":                                                     {kind: roomRefused, message: "a temporary room cannot be joined as an ordinary channel"},
	"POST /v1/channels/{channel}/leave":                                                    expectRoomPath,
	"PUT /v1/channels/{id}/settings":                                                       expectRoomPath,
	"PUT /v1/channels/{id}/name":                                                           expectRoomPath,
	"PUT /v1/channels/{id}/topic":                                                          expectRoomRefused,
	"POST /v0/channels/{channel}/messages":                                                 expectRoomAllowed,
	"GET /v0/channels/{channel}/messages":                                                  expectRoomAllowed,
	"POST /v1/channels/{channel}/messages":                                                 expectRoomAllowed,
	"GET /v1/channels/{channel}/messages":                                                  expectRoomAllowed,
	"POST /v2/channels/{channel}/messages":                                                 expectRoomAllowed,
	"GET /v2/channels/{channel}/messages":                                                  expectRoomAllowed,
	"GET /v2/channels/{channel}/messages/search":                                           expectRoomAllowed,
	"POST /v2/channels/{channel}/files":                                                    expectRoomRefused,
	"GET /v1/channels/{channel}/members":                                                   expectRoomAllowed,
	"GET /v1/channels/{channel}/authors":                                                   expectRoomAllowed,
	"GET /v1/channels/{channel}/notices":                                                   expectRoomRefused,
	"POST /v1/channels/{channel}/members":                                                  expectRoomPath,
	"PUT /v1/channels/{channel}/members/{principal_id}":                                    expectRoomPath,
	"DELETE /v1/channels/{channel}/members/{principal_id}":                                 expectRoomPath,
	"GET /v1/channels/{channel}/bans":                                                      expectRoomPath,
	"PUT /v1/channels/{channel}/bans/{principal_id}":                                       expectRoomPath,
	"DELETE /v1/channels/{channel}/bans/{principal_id}":                                    expectRoomPath,
	"POST /v1/channels/{channel}/nets":                                                     {kind: roomRefused, message: "a temporary room cannot have nets"},
	"GET /v1/channels/{channel}/nets":                                                      {kind: roomRefused, message: "a temporary room cannot have nets"},
	"DELETE /v1/channels/{channel}/nets/{net}":                                             {kind: roomRefused, message: "a temporary room cannot have nets"},
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":                         {kind: roomRefused, message: "a temporary room cannot have nets"},
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}":                      {kind: roomRefused, message: "a temporary room cannot have nets"},
	"POST /v1/channels/{channel}/voice/session":                                            expectRoomPath,
	"POST /v1/channels/{channel}/voice/transmit":                                           expectRoomPath,
	"PUT /v1/channels/{channel}/voice/presence-state":                                      expectRoomPath,
	"POST /v1/channels/{channel}/voice/share":                                              expectRoomPath,
	"DELETE /v1/channels/{channel}/voice/share":                                            expectRoomPath,
	"POST /v1/channels/{channel}/voice/camera":                                             expectRoomPath,
	"DELETE /v1/channels/{channel}/voice/camera":                                           expectRoomPath,
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}":                      {kind: roomPath, lobbyManagers: true},
	"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":                    {kind: roomPath, lobbyManagers: true},
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute":                 {kind: roomPath, lobbyManagers: true},
	"GET /v1/channels/{channel}/voice/mutes":                                               {kind: roomPath, lobbyManagers: true},
	"POST /v1/channels/{channel}/voice/companion":                                          expectRoomPath,
	"DELETE /v1/channels/{channel}/voice/companion":                                        expectRoomPath,
	"PUT /v1/channels/{channel}/voice/companion/audio":                                     expectRoomPath,
	"DELETE /v1/channels/{channel}/voice/companion/audio":                                  expectRoomPath,
	"GET /v1/channels/{channel}/voice":                                                     expectRoomPath,
	"GET /v1/voice/ws":                                                                     expectRoomPath,
	"GET /v1/sessions":                                                                     {kind: roomRefused, message: roomRefusalText, query: roomQueryName},
	"GET /v1/runs":                                                                         {kind: roomRefused, message: roomRefusalText, query: roomQueryName},
	"GET /v1/permissions/why":                                                              {kind: roomRefused, message: roomRefusalText, query: roomQueryID},
	"POST /v1/sessions/{id}/runs":                                                          expectRoomInRequest,
	"PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                   expectRoomAllowed,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                expectRoomAllowed,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions":                           expectRoomAllowed,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                   expectRoomAllowed,
	"GET /v2/channels/{channel}/reactions":                                                 expectRoomAllowed,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}": expectRoomRefused,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}":          expectRoomRefused,
	"PUT /v2/channels/{channel}/messages/{message_id}/body":                                expectRoomAllowed,
	"GET /v2/channels/{channel}/messages/{message_id}/revisions":                           expectRoomRefused,
	"DELETE /v2/channels/{channel}/messages/{message_id}":                                  expectRoomPath,
	"DELETE /v2/channels/{channel}/messages/{message_id}/own":                              expectRoomAllowed,
	"POST /v1/channels/{lobby}/temporary-rooms":                                            expectRoomPath,
	"PUT /v1/temporary-rooms/{id}":                                                         expectRoomPath,
	"POST /v1/temporary-rooms/{id}/join":                                                   expectRoomPath,
	"DELETE /v1/temporary-rooms/{id}":                                                      {kind: roomPath, lobbyManagers: true},
	"GET /v1/temporary-rooms/{id}/messages":                                                expectRoomPath,
	"GET /v1/notifications/channels/{channel_id}":                                          expectRoomRefused,
	"PATCH /v1/notifications/channels/{channel_id}":                                        expectRoomRefused,
	"DELETE /v1/notifications/channels/{channel_id}":                                       expectRoomRefused,
	"POST /v2/channels/{channel}/translations":                                             expectRoomRefused,
	"PUT /v1/channels/{channel}/read-state":                                                expectRoomRefused,
	"GET /v1/channels/{channel}/bot-policy":                                                expectRoomRefused,
	"PUT /v1/channels/{channel}/bot-policy":                                                expectRoomRefused,
	"GET /v2/channels/{channel}/messages/{message_id}/context":                             expectRoomRefused,
	"PUT /v1/principals/{id}/manifest":                                                     expectRoomInRequest,
	"PUT /v1/agents/settings":                                                              expectRoomInRequest,
	"POST /v1/admin/actions":                                                               expectRoomInRequest,
	"POST /v1/hooks":                                                                       expectRoomInRequest,
	"POST /v2/invites":                                                                     expectRoomInRequest,
	"PUT /v1/join/settings":                                                                expectRoomInRequest,
	"POST /v1/approvals":                                                                   expectRoomInRequest,
	"/mcp":                                                                                 expectRoomInRequest,
	"POST /v1/agents/scope-requests/{id}/apply":                                            expectRoomInRequest,
	"PUT /v1/notifications/preferences":                                                    expectRoomInRequest,
	"POST /v2/invites/redeem":                                                              expectRoomInRequest,
}

// routeChannelByOtherID names every route that names no channel but reaches
// one through something else that belongs to it, which the value says. The
// design asks a decision only of a route that takes a channel id (03 §6.9),
// so these declare none. What stands for them is the room's refusal where
// the thing is made or bound to the channel, and the thing's own checks.
var routeChannelByOtherID = map[string]string{
	"GET /v1/approvals/{id}":                   "approval",
	"POST /v1/approvals/{id}/decisions":        "approval",
	"POST /v1/admin/actions/{approval_id}/run": "approval, whose stored action the door dispatches through the action's own route",
	"GET /v2/files/{id}":                       "file",
	"GET /v2/files/{id}/meta":                  "file",
	"DELETE /v1/hooks/{id}":                    "hook",
	"POST /v1/hooks/{token}":                   "hook",
	"GET /v1/runs/{id}":                        "run",
	"GET /v1/runs/{id}/activity":               "run",
	"POST /v1/runs/{id}/activity":              "run",
	"POST /v1/runs/{id}/state":                 "run",
	"GET /v1/runs/{id}/interventions":          "run",
	"POST /v1/runs/{id}/interventions":         "run",
	"GET /v1/interventions/{id}":               "intervention",
	"POST /v1/interventions/{id}/ack":          "intervention",
	"GET /v1/sessions/{id}/interventions":      "session",
	"POST /v1/invites/redeem-guest":            "invite",
	"POST /v1/join/account":                    "joining settings",
	"POST /v1/join/guest":                      "joining settings",
	"POST /v2/invites/requests":                "joining settings (the link-request channel)",
}

// routeNoChannel names every route that neither names a channel nor reaches
// one through another id, so that a new route that takes one in its query or
// its body, which its pattern does not show, cannot be added without a
// decision. Some answer with the channels the caller may see (the lists, the
// person's own read state); none lets the request choose one. A route is in
// exactly one of routeRoomPolicies, routeChannelByOtherID and this.
var routeNoChannel = map[string]bool{
	"GET /.well-known/webauthn":                        true,
	"GET /get-conch":                                   true,
	"GET /get-conch/style.css":                         true,
	"GET /healthz":                                     true,
	"POST /v0/channels":                                true,
	"POST /v0/principals":                              true,
	"GET /v1/admin/actions":                            true,
	"GET /v1/agents/scope-requests":                    true,
	"GET /v1/agents/settings":                          true,
	"GET /v1/approvals":                                true,
	"GET /v1/audit":                                    true,
	"GET /v1/audit/permissions":                        true,
	"GET /v1/blocks":                                   true,
	"DELETE /v1/blocks/{principal_id}":                 true,
	"PUT /v1/blocks/{principal_id}":                    true,
	"GET /v1/bots/me":                                  true,
	"GET /v1/bots/{id}":                                true,
	"GET /v1/calls/current":                            true,
	"POST /v1/calls/{call}/accept":                     true,
	"POST /v1/calls/{call}/cancel":                     true,
	"POST /v1/calls/{call}/decline":                    true,
	"POST /v1/calls/{call}/hangup":                     true,
	"POST /v1/calls/{call}/session":                    true,
	"GET /v1/channels":                                 true,
	"POST /v1/channels":                                true,
	"DELETE /v1/credentials/current":                   true,
	"GET /v1/credentials/mine":                         true,
	"DELETE /v1/credentials/mine/{id}":                 true,
	"DELETE /v1/credentials/{credential_id}":           true,
	"POST /v1/credentials/{credential_id}/renew":       true,
	"POST /v1/credentials/{credential_id}/rotate":      true,
	"GET /v1/directory/channels":                       true,
	"GET /v1/directory/members":                        true,
	"GET /v1/dms":                                      true,
	"POST /v1/dms":                                     true,
	"GET /v1/dms/preferences":                          true,
	"PUT /v1/dms/preferences":                          true,
	"GET /v1/dms/settings":                             true,
	"PUT /v1/dms/settings":                             true,
	"GET /v1/dms/snapshot":                             true,
	"GET /v1/dms/{conversation}":                       true,
	"GET /v1/dms/{conversation}/calls":                 true,
	"POST /v1/dms/{conversation}/calls":                true,
	"GET /v1/dms/{conversation}/changes":               true,
	"POST /v1/dms/{conversation}/files":                true,
	"GET /v1/dms/{conversation}/files/{file}":          true,
	"GET /v1/dms/{conversation}/files/{file}/content":  true,
	"GET /v1/dms/{conversation}/messages":              true,
	"POST /v1/dms/{conversation}/messages":             true,
	"DELETE /v1/dms/{conversation}/messages/{message}": true,
	"PATCH /v1/dms/{conversation}/messages/{message}":  true,
	"PUT /v1/dms/{conversation}/read-state":            true,
	"GET /v1/dms/{conversation}/search":                true,
	"PUT /v1/dms/{conversation}/state":                 true,
	"GET /v1/events/person/ws":                         true,
	"POST /v1/guest/convert":                           true,
	"POST /v1/guest/end":                               true,
	"GET /v1/guests":                                   true,
	"POST /v1/guests/end":                              true,
	"POST /v1/guests/{id}/conversion-permit":           true,
	"POST /v1/guests/{id}/end":                         true,
	"GET /v1/hooks":                                    true,
	"GET /v1/invites":                                  true,
	"POST /v1/invites":                                 true,
	"POST /v1/invites/preview":                         true,
	"POST /v1/invites/redeem":                          true,
	"GET /v1/invites/settings":                         true,
	"PUT /v1/invites/settings":                         true,
	"DELETE /v1/invites/{id}":                          true,
	"POST /v1/invites/{id}/disable-joiners":            true,
	"GET /v1/invites/{id}/principals":                  true,
	"GET /v1/join":                                     true,
	"GET /v1/join/settings":                            true,
	"POST /v1/login":                                   true,
	"POST /v1/login/totp":                              true,
	"GET /v1/notices/mine":                             true,
	"DELETE /v1/notices/mine/{id}":                     true,
	"GET /v1/notifications/channels":                   true,
	"GET /v1/notifications/pending":                    true,
	"GET /v1/notifications/preferences":                true,
	"GET /v1/passkeys/mine":                            true,
	"DELETE /v1/passkeys/mine/{id}":                    true,
	"PUT /v1/passkeys/mine/{id}":                       true,
	"POST /v1/passkeys/register/begin":                 true,
	"POST /v1/passkeys/register/finish":                true,
	"DELETE /v1/passkeys/{id}":                         true,
	"POST /v1/password/mine":                           true,
	"PUT /v1/password/mine":                            true,
	"GET /v1/password/recovery/codes":                  true,
	"POST /v1/password/recovery/codes":                 true,
	"POST /v1/password/recovery/codes/redeem":          true,
	"GET /v1/password/recovery/instructions":           true,
	"PUT /v1/password/recovery/instructions":           true,
	"GET /v1/password/recovery/requests":               true,
	"POST /v1/password/recovery/requests":              true,
	"DELETE /v1/password/recovery/requests/{id}":       true,
	"POST /v1/password/recovery/requests/{id}/issue":   true,
	"POST /v1/password/reset":                          true,
	"GET /v1/permissions":                              true,
	"PUT /v1/permissions":                              true,
	"PUT /v1/permissions/setup":                        true,
	"GET /v1/preview":                                  true,
	"GET /v1/principals":                               true,
	"POST /v1/principals/hide":                         true,
	"GET /v1/badges":                                   true,
	"POST /v1/badges":                                  true,
	"PUT /v1/badges/{id}":                              true,
	"DELETE /v1/badges/{id}":                           true,
	"PUT /v1/principals/{id}/badges/{badge_id}":        true,
	"DELETE /v1/principals/{id}/badges/{badge_id}":     true,
	"DELETE /v1/principals/{id}/avatar":                true,
	"GET /v1/principals/{id}/avatar":                   true,
	"PUT /v1/principals/{id}/avatar":                   true,
	"GET /v1/principals/{id}/bot-profile":              true,
	"PUT /v1/principals/{id}/bot-profile":              true,
	"GET /v1/principals/{id}/credentials":              true,
	"POST /v1/principals/{id}/credentials":             true,
	"POST /v1/principals/{id}/credentials/revoke-all":  true,
	"POST /v1/principals/{id}/disable":                 true,
	"POST /v1/principals/{id}/disable-invitees":        true,
	"PUT /v1/principals/{id}/dm-permission":            true,
	"POST /v1/principals/{id}/enable":                  true,
	"POST /v1/principals/{id}/hide":                    true,
	"PUT /v1/principals/{id}/invite-permission":        true,
	"POST /v1/principals/{id}/issued/revoke-all":       true,
	"GET /v1/principals/{id}/manifest":                 true,
	"PUT /v1/principals/{id}/name":                     true,
	"GET /v1/principals/{id}/passkeys":                 true,
	"PUT /v1/principals/{id}/role":                     true,
	"POST /v1/principals/{id}/sign-in-links":           true,
	"PUT /v1/principals/{id}/sponsor":                  true,
	"PUT /v1/principals/{id}/voice-permission":         true,
	"GET /v1/push/config":                              true,
	"POST /v1/push/registrations":                      true,
	"GET /v1/push/registrations/mine":                  true,
	"DELETE /v1/push/registrations/{id}":               true,
	"PUT /v1/push/registrations/{id}":                  true,
	"GET /v1/read-state":                               true,
	"POST /v1/reauth":                                  true,
	"GET /v1/reports":                                  true,
	"POST /v1/reports":                                 true,
	"GET /v1/reports/{id}":                             true,
	"PUT /v1/reports/{id}":                             true,
	"POST /v1/sessions":                                true,
	"DELETE /v1/sessions/{id}":                         true,
	"POST /v1/sessions/{id}/heartbeat":                 true,
	"POST /v1/setup/redeem":                            true,
	"GET /v1/sign-in-links/mine":                       true,
	"POST /v1/sign-in-links/mine":                      true,
	"DELETE /v1/sign-in-links/mine/{id}":               true,
	"POST /v1/sign-in-links/preview":                   true,
	"POST /v1/sign-in-links/redeem":                    true,
	"DELETE /v1/sign-in-links/{id}":                    true,
	"POST /v1/totp/confirm":                            true,
	"POST /v1/totp/enroll":                             true,
	"POST /v1/totp/remove":                             true,
	"GET /v1/temporary-rooms/settings":                 true,
	"PUT /v1/temporary-rooms/settings":                 true,
	"GET /v1/translation/preferences":                  true,
	"PUT /v1/translation/preferences":                  true,
	"GET /v1/translation/settings":                     true,
	"PUT /v1/translation/settings":                     true,
	"GET /v1/voice/occupancy":                          true,
	"GET /v1/voice/occupancy/ws":                       true,
	"GET /v1/voice/preferences":                        true,
	"PUT /v1/voice/preferences":                        true,
	"GET /v1/whoami":                                   true,
	"POST /v1/ws-tickets":                              true,
	"GET /v2/invites":                                  true,
	"POST /v2/invites/preview":                         true,
	"GET /v2/invites/requests":                         true,
	"POST /v2/invites/requests/{id}/claim":             true,
	"GET /v2/invites/{id}/joiners":                     true,
	"GET /v2/notifications/pending":                    true,
}

// checkRoomPolicy is TestRouteTable's check of one route's temporary-room
// decision.
func checkRoomPolicy(t *testing.T, rt route) {
	t.Helper()
	want, listed := routeRoomPolicies[rt.pattern]
	_, inPath := pathChannelParam(rt.pattern)
	named := 0
	for _, in := range []bool{listed, routeChannelByOtherID[rt.pattern] != "", routeNoChannel[rt.pattern]} {
		if in {
			named++
		}
	}
	switch {
	case named == 0:
		t.Errorf("route %q has no temporary-room expectation: decide allowed, room path, refused or in request (routeRoomPolicies), or list it as reaching a channel through another id (routeChannelByOtherID) or taking none (routeNoChannel)", rt.pattern)
	case named > 1:
		t.Errorf("route %q is in %d of routeRoomPolicies, routeChannelByOtherID and routeNoChannel, want exactly 1", rt.pattern, named)
	case inPath && !listed:
		t.Errorf("route %q takes a channel in its path and is not in routeRoomPolicies", rt.pattern)
	case listed && rt.roomPolicy.kind == roomUndeclared:
		t.Errorf("route %q takes a channel and declares no temporary-room policy", rt.pattern)
	case rt.roomPolicy != want:
		t.Errorf("route %q temporary-room policy = %+v, expectation says %+v", rt.pattern, rt.roomPolicy, want)
	}
}

// panics reports whether f panics.
func panics(f func()) (panicked bool) {
	defer func() { panicked = recover() != nil }()
	f()
	return false
}

// TestMustDeclareRoomPolicy pins which routes New refuses to build a server
// with (issue #3232).
func TestMustDeclareRoomPolicy(t *testing.T) {
	cases := []struct {
		name      string
		pattern   string
		policy    roomPolicy
		wantPanic bool
	}{
		{"channel by name, undeclared", "GET /v1/channels/{channel}/x", roomPolicy{}, true},
		{"channel by id, undeclared", "PUT /v1/channels/{id}/x", roomPolicy{}, true},
		{"channel deeper in the path, undeclared", "GET /v1/notifications/channels/{channel_id}", roomPolicy{}, true},
		{"channel last in the path, undeclared", "DELETE /v1/channels/{id}", roomPolicy{}, true},
		{"lobby, undeclared", "POST /v1/channels/{lobby}/temporary-rooms", roomPolicy{}, true},
		{"room, undeclared", "PUT /v1/temporary-rooms/{id}", roomPolicy{}, true},
		{"room, declared", "PUT /v1/temporary-rooms/{id}", roomsByPath, false},
		{"channel, allowed", "GET /v1/channels/{channel}/x", roomsAllowed, false},
		{"channel, refused", "GET /v1/channels/{channel}/x", roomsRefused, false},
		{"channel in the path, left to the body", "GET /v1/channels/{channel}/x", roomsInRequest, true},
		{"channel in the path, refused by the query", "GET /v1/channels/{channel}/x", roomsRefusedQuery, true},
		{"no channel, undeclared", "GET /v1/channels", roomPolicy{}, false},
		{"room settings, undeclared", "PUT /v1/temporary-rooms/settings", roomPolicy{}, false},
		{"no channel in the path, refused", "POST /v1/x", roomsRefused, true},
		{"no channel in the path, refused by the query", "GET /v1/x", roomsRefusedQuery, false},
		{"room owner, undeclared", "PUT /v1/temporary-rooms/{id}/owner", roomPolicy{}, true},
		{"room owner, allowed", "PUT /v1/temporary-rooms/{id}/owner", roomsAllowed, true},
		{"room owner, plain room path", "PUT /v1/temporary-rooms/{id}/owner", roomsByPath, true},
		{"room owner, oversight", "PUT /v1/temporary-rooms/{id}/owner", roomsByOversight, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rt := route{pattern: c.pattern, handler: http.NotFoundHandler()}.policy(agentsAllowed, breakGlassRefused).room(c.policy)
			if got := panics(func() { mustDeclarePolicy(rt) }); got != c.wantPanic {
				t.Errorf("panicked = %t, want %t", got, c.wantPanic)
			}
		})
	}
}

// makeRoom has the server take the channel for a temporary room, so that a
// test can put any fixture's channel through the table's refusals. The tests
// of a stored room are TestTemporaryRoomStoredRow and
// TestTemporaryRoomColumnIsRead.
func makeRoom(f *authFixture, id int64) {
	f.srv.isTemporaryRoom = func(ch store.Channel) bool { return ch.ID == id }
}

// roomRequest is routeExpectations' request for pattern, naming channel where
// the expectation names "general". One that names it by id names 1, which is
// general's.
func roomRequest(t *testing.T, pattern, channel string) (method, target, body string) {
	t.Helper()
	exp, ok := routeExpectations[pattern]
	if !ok {
		t.Fatalf("%s has no routeExpectations entry", pattern)
	}
	target = strings.ReplaceAll(exp.path, "general", channel)
	switch pattern {
	// These expectations name no channel that exists.
	case "GET /v1/permissions/why":
		target += "?action=post&channel=1"
	case "POST /v1/channels/{channel}/join", "POST /v1/channels/{channel}/leave":
		target = strings.Replace(strings.TrimPrefix(pattern, "POST "), "{channel}", channel, 1)
	case "PUT /v1/channels/{id}/topic":
		target = "/v1/channels/1/topic"
	}
	return routeMethod(pattern), target, exp.body
}

// roomDenials is the access_denied rows of the trail that carry the reason
// temporary_room_not_allowed, as "actor subject detail".
func roomDenials(t *testing.T, f *authFixture) []string {
	t.Helper()
	var out []string
	for _, ev := range f.audit(t) {
		if ev.Action == "access_denied" && strings.Contains(ev.Detail, schema.ErrorCodeTemporaryRoomNotAllowed) {
			out = append(out, ev.Actor+" "+ev.Subject+" "+ev.Detail)
		}
	}
	return out
}

// TestTemporaryRoomRefusals calls every route of the table that refuses
// rooms, on a channel stubbed as one, under both auth modes: 409
// temporary_room_not_allowed with the route's message, before the handler,
// and one access_denied row with the reason (issue #3232). The same request
// on the same channel when it is not a room is not that answer.
func TestTemporaryRoomRefusals(t *testing.T) {
	refused := 0
	for _, mode := range []AuthMode{AuthRequired, AuthOff} {
		for pattern, want := range routeRoomPolicies {
			if want.kind != roomRefused {
				continue
			}
			refused++
			t.Run(string(mode)+"/"+pattern, func(t *testing.T) {
				f := newAuthFixture(t, mode)
				general, err := f.srv.store.ChannelByName(context.Background(), "general")
				if err != nil {
					t.Fatal(err)
				}
				method, target, body := roomRequest(t, pattern, "general")
				token := func() string { return f.rootTok }
				actor := "principal:" + itoa(f.root.ID)
				if mode == AuthOff {
					token = func() string { return "" }
					actor = "anonymous"
				}
				if rec := f.do(t, method, target, token(), body); strings.Contains(rec.Body.String(), schema.ErrorCodeTemporaryRoomNotAllowed) {
					t.Fatalf("on an ordinary channel = %d %s, want no temporary-room refusal", rec.Code, rec.Body)
				}
				f = newAuthFixture(t, mode)
				makeRoom(f, general.ID)
				rec := f.do(t, method, target, token(), body)
				assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
				if !strings.Contains(rec.Body.String(), want.message) {
					t.Errorf("body %s, want the message %q", rec.Body, want.message)
				}
				row := actor + " " + pattern + " capability=n/a target=channel:" + itoa(general.ID) + " reason=temporary_room_not_allowed"
				if got := roomDenials(t, f); len(got) != 1 || got[0] != row {
					t.Errorf("audited %q, want [%q]", got, row)
				}
			})
		}
	}
	if refused == 0 {
		t.Error("no route refuses temporary rooms")
	}
}

// TestTemporaryRoomNotRefused calls every other route that takes a channel
// on one stubbed as a room: the table refuses none of them, and the answer is
// the one an ordinary channel gets: what room_path checks beyond that is about
// a room of the channels table, which the stub is not. The sockets need a real connection, so
// their plain request compares the answer to one without it.
func TestTemporaryRoomNotRefused(t *testing.T) {
	for pattern, want := range routeRoomPolicies {
		if want.kind == roomRefused {
			continue
		}
		t.Run(pattern, func(t *testing.T) {
			answer := func(room bool) int {
				f := newAuthFixture(t, AuthRequired)
				general, err := f.srv.store.ChannelByName(context.Background(), "general")
				if err != nil {
					t.Fatal(err)
				}
				if room {
					makeRoom(f, general.ID)
				}
				method, target, body := roomRequest(t, pattern, "general")
				return f.do(t, method, target, f.rootTok, body).Code
			}
			if ordinary, room := answer(false), answer(true); room != ordinary {
				t.Errorf("status on a room = %d, on an ordinary channel %d", room, ordinary)
			}
		})
	}
}

// TestTemporaryRoomRefusalHidesRoom pins that the refusal tells nobody of a
// room they may not know of (03 §6.4: an invite-only room's existence answers
// as a private channel's): for each caller and each refused route open to
// them, the answer on the room is byte for byte the one for a channel that
// does not exist, and no refusal is audited. A caller who may know of it gets
// the 409.
func TestTemporaryRoomRefusalHidesRoom(t *testing.T) {
	const roomName, noName = "hidden-room", "no-such-room"
	type caller struct {
		name  string
		token func(*authFixture) string
		// sees is whether the caller may know of an invite-only room, a
		// member-visible one and a closed (archived) member-visible one.
		private, public, closed bool
	}
	callers := []caller{
		{"member of the community", func(f *authFixture) string { return f.aliceTok }, false, true, false},
		{"agent with every capability", func(f *authFixture) string { return f.botTok }, false, false, false},
		{"operator", func(f *authFixture) string { return f.rootTok }, true, true, true},
	}
	rooms := []struct {
		name       string
		visibility schema.ChannelVisibility
		archived   bool
		sees       func(caller) bool
	}{
		{"invite-only", schema.ChannelPrivate, false, func(c caller) bool { return c.private }},
		{"member-visible", schema.ChannelPublic, false, func(c caller) bool { return c.public }},
		{"closed", schema.ChannelPublic, true, func(c caller) bool { return c.closed }},
	}
	for pattern, want := range routeRoomPolicies {
		// The operator classes refuse the others before the room is looked
		// up; the refusal by the class is not this test's.
		if want.kind != roomRefused || routeExpectations[pattern].class != classAuth {
			continue
		}
		param, ok := refusedChannelParam(route{pattern: pattern, roomPolicy: want})
		if !ok {
			t.Fatalf("%s: no channel parameter", pattern)
		}
		for _, room := range rooms {
			for _, c := range callers {
				t.Run(pattern+"/"+room.name+"/"+c.name, func(t *testing.T) {
					f := newAuthFixture(t, AuthRequired)
					ctx := context.Background()
					setAgentManifest(t, f.srv, f.bot.ID, schema.Capabilities())
					ch, err := f.srv.store.CreateChannel(ctx, roomName)
					if err != nil {
						t.Fatal(err)
					}
					visibility, archived := room.visibility, room.archived
					if _, err := f.srv.store.ChannelSettings(ctx, "system", f.root.ID, ch.ID, store.ChannelSettingsChange{Visibility: &visibility, Archived: &archived}, f.srv.now()); err != nil {
						t.Fatalf("ChannelSettings: %v", err)
					}
					makeRoom(f, ch.ID)
					on := func(name, id string) *httptest.ResponseRecorder {
						method, target, body := roomRequest(t, pattern, name)
						if param.byID {
							target = withChannelID(t, pattern, target, param, id)
						}
						return f.do(t, method, target, c.token(f), body)
					}
					got := on(roomName, itoa(ch.ID))
					if room.sees(c) {
						if got.Code == http.StatusConflict {
							assertErrorBody(t, got, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
							return
						}
						// An agent or a class refused before the room is.
						t.Fatalf("answer = %d %s, want the refusal", got.Code, got.Body)
					}
					none := on(noName, "424242")
					// GET /v1/permissions/why repeats the id it was asked
					// about; nothing else of the two answers may differ.
					gotBody := strings.ReplaceAll(got.Body.String(), itoa(ch.ID), "ID")
					noneBody := strings.ReplaceAll(strings.ReplaceAll(none.Body.String(), "424242", "ID"), itoa(ch.ID), "ID")
					if got.Code != none.Code || gotBody != noneBody {
						t.Errorf("on a room the caller may not know of = %d %s\non no channel = %d %s", got.Code, got.Body, none.Code, none.Body)
					}
					if rows := roomDenials(t, f); len(rows) != 0 {
						t.Errorf("audited %q, want no temporary-room refusal", rows)
					}
				})
			}
		}
	}
}

// withChannelID puts id where target names its channel by id.
func withChannelID(t *testing.T, pattern, target string, param channelParam, id string) string {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	if param.query {
		q := u.Query()
		q.Set(param.name, id)
		u.RawQuery = q.Encode()
		return u.String()
	}
	_, path, _ := strings.Cut(pattern, " ")
	want, have := strings.Split(path, "/"), strings.Split(u.Path, "/")
	for i, segment := range want {
		if segment == "{"+param.name+"}" {
			have[i] = id
		}
	}
	u.Path = strings.Join(have, "/")
	return u.String()
}

// TestTemporaryRoomRefusalOrder pins what is answered before the room's
// refusal: the route's class and its agent decision (issue #3232).
func TestTemporaryRoomRefusalOrder(t *testing.T) {
	cases := []struct {
		name, method, path, body string
		token                    func(*authFixture) string
		status                   int
		code                     string
	}{
		{"a member on a permission route", "POST", "/v1/channels/general/nets", `{"name":"x"}`, func(f *authFixture) string { return f.aliceTok }, http.StatusForbidden, "forbidden"},
		{"a member on a manager route", "GET", "/v1/channels/general/bans", "", func(f *authFixture) string { return f.aliceTok }, http.StatusForbidden, "forbidden"},
		{"an agent on a manager route", "GET", "/v1/channels/general/bot-policy", "", func(f *authFixture) string { return f.botTok }, http.StatusForbidden, "forbidden"},
		{"an operator on a manager route", "GET", "/v1/channels/general/bot-policy", "", func(f *authFixture) string { return f.rootTok }, http.StatusConflict, "temporary_room_not_allowed"},
		{"a member joining", "POST", "/v1/channels/general/join", "", func(f *authFixture) string { return f.aliceTok }, http.StatusConflict, "temporary_room_not_allowed"},
		{"no credential", "POST", "/v1/channels/general/join", "", func(*authFixture) string { return "" }, http.StatusUnauthorized, "unauthenticated"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			general, err := f.srv.store.ChannelByName(context.Background(), "general")
			if err != nil {
				t.Fatal(err)
			}
			makeRoom(f, general.ID)
			assertErrorBody(t, f.do(t, c.method, c.path, c.token(f), c.body), c.status, c.code)
		})
	}
}

// TestTemporaryRoomRefusalFailsClosed pins that a refused route never reaches
// its handler when the room question cannot be answered: no decision on a
// route that takes a channel, a refusal with no channel to look at, and a
// store that does not answer.
func TestTemporaryRoomRefusalFailsClosed(t *testing.T) {
	cases := []struct {
		name       string
		rt         route
		closeStore bool
	}{
		{"undeclared", route{pattern: "GET /v1/channels/{channel}/x"}, false},
		{"unknown kind", route{pattern: "GET /v1/channels/{channel}/x", roomPolicy: roomPolicy{kind: roomInRequest + 1}}, false},
		{"refused, channel nowhere", route{pattern: "GET /v1/channels/{channel}/x", roomPolicy: roomsRefusedQuery}, false},
		{"refused, store closed", route{pattern: "GET /v1/channels/{channel}/x", roomPolicy: roomsRefused}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := newTestServer(t)
			if c.closeStore {
				if err := srv.store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			c.rt.handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the handler ran") })
			mux := http.NewServeMux()
			mux.Handle(c.rt.pattern, srv.applyRoomPolicy(c.rt))
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/channels/general/x", nil))
			assertErrorBody(t, rec, http.StatusInternalServerError, "internal_error")
		})
	}
}

// TestTemporaryRoomColumnIsRead is what makes the refusals real: a channel
// marked in the channels table's temporary column (issue #3233) must be a room
// to channelIsTemporaryRoom, or every refusal of the route table stays
// unreachable while rooms exist.
func TestTemporaryRoomColumnIsRead(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	db := openTestDB(t, f.srv)
	var columns int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('channels') WHERE name = 'temporary'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	read := func() bool {
		ch, err := f.srv.store.ChannelByName(context.Background(), "general")
		if err != nil {
			t.Fatal(err)
		}
		return f.srv.isTemporaryRoom(ch)
	}
	if read() {
		t.Error("an ordinary channel is taken for a temporary room")
	}
	if columns == 0 {
		return
	}
	if _, err := db.Exec(`UPDATE channels SET temporary = 1 WHERE name = 'general'`); err != nil {
		t.Fatalf("mark general as a room: %v", err)
	}
	if !read() {
		t.Error("channels.temporary exists and channelIsTemporaryRoom (route_room_policy.go) does not read it: load it into store.Channel and return it there")
	}
}

// storeRoom makes a channel that is a temporary room in the channels table
// (issue #3233), started from lobby and owned by owner, who is its member and
// manager. It writes the columns instead of starting a room, so that a test
// needs no feature switch and may put the room in any state.
func storeRoom(t *testing.T, f *channelV1Fixture, name string, lobby store.Channel, owner int64) store.Channel {
	t.Helper()
	ctx := context.Background()
	ch, err := f.srv.store.CreateChannel(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := f.srv.store.PutChannelMember(ctx, "principal:"+itoa(f.root.ID), ch.ID, owner, f.root.ID, nil, &yes); err != nil {
		t.Fatal(err)
	}
	if _, err := openTestDB(t, f.srv).Exec(`UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = 8 WHERE id = ?`, lobby.ID, owner, ch.ID); err != nil {
		t.Fatal(err)
	}
	if ch, err = f.srv.store.ChannelByID(ctx, ch.ID); err != nil || !ch.Temporary || ch.Visibility != schema.ChannelPrivate {
		t.Fatalf("stored room = %+v, %v; want an invite-only temporary room", ch, err)
	}
	return ch
}

// TestTemporaryRoomStoredRow asks one route of each kind of policy about a
// room that is a real row of the channels table, not the stub of makeRoom:
// an invite-only one, by its owner, by an operator holding manage_channels,
// and by an outsider, whose answer is byte for byte the one for a channel
// that does not exist.
func TestTemporaryRoomStoredRow(t *testing.T) {
	const roomName, noName = "stored-room", "no-such-room"
	owner := func(f *channelV1Fixture) string { return f.member2Tok }
	operator := func(f *channelV1Fixture) string { return f.opTok }
	outsider := func(f *channelV1Fixture) string { return f.memberTok }
	for _, tt := range []struct {
		name, pattern string
		kind          roomPolicyKind
		// The answers of the room's owner and of the operator, who is not in
		// it: a refused route gives both the refusal, the others what a
		// private channel gives.
		owner, operator int
	}{
		{"refused", "POST /v1/channels/{channel}/join", roomRefused, http.StatusConflict, http.StatusConflict},
		{"room path", "GET /v1/channels/{channel}/voice", roomPath, http.StatusOK, http.StatusNotFound},
		{"allowed", "GET /v1/channels/{channel}/members", roomAllowed, http.StatusOK, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := routeRoomPolicies[tt.pattern].kind; got != tt.kind {
				t.Fatalf("%s is of kind %d, want %d", tt.pattern, got, tt.kind)
			}
			ask := func(t *testing.T, f *channelV1Fixture, token, name string) *httptest.ResponseRecorder {
				method, path, _ := strings.Cut(tt.pattern, " ")
				return f.do(t, method, strings.Replace(path, "{channel}", name, 1), token, "")
			}
			for _, c := range []struct {
				name   string
				token  func(*channelV1Fixture) string
				status int
			}{{"owner", owner, tt.owner}, {"operator", operator, tt.operator}} {
				t.Run(c.name, func(t *testing.T) {
					f := newChannelV1Fixture(t)
					room := storeRoom(t, f, roomName, f.pubJoined, f.member2.ID)
					rec := ask(t, f, c.token(f), roomName)
					if tt.kind == roomRefused {
						assertErrorBody(t, rec, c.status, schema.ErrorCodeTemporaryRoomNotAllowed)
						if rows := roomDenials(t, f.authFixture); len(rows) != 1 || !strings.Contains(rows[0], "target=channel:"+itoa(room.ID)+" ") {
							t.Errorf("audited %q, want one refusal on the room", rows)
						}
					} else if rec.Code != c.status {
						t.Errorf("answer = %d %s, want %d", rec.Code, rec.Body, c.status)
					}
				})
			}
			t.Run("outsider", func(t *testing.T) {
				f := newChannelV1Fixture(t)
				storeRoom(t, f, roomName, f.pubJoined, f.member2.ID)
				got, none := ask(t, f, outsider(f), roomName), ask(t, f, outsider(f), noName)
				assertErrorBody(t, none, http.StatusNotFound, "channel_not_found")
				if got.Code != none.Code || got.Body.String() != none.Body.String() {
					t.Errorf("on a room the caller is not in = %d %s\non no channel = %d %s", got.Code, got.Body, none.Code, none.Body)
				}
				if rows := roomDenials(t, f.authFixture); len(rows) != 0 {
					t.Errorf("audited %q, want no temporary-room refusal", rows)
				}
			})
		})
	}
}

// TestTemporaryRoomUnreadableColumn: a channel whose temporary column holds
// neither 0 nor 1 is not taken for an ordinary one. The read fails, and a
// refused route answers 500 and never reaches its handler.
func TestTemporaryRoomUnreadableColumn(t *testing.T) {
	f := newChannelV1Fixture(t)
	db := openTestDB(t, f.srv)
	db.SetMaxOpenConns(1) // the pragma is the connection's
	for _, stmt := range []string{`PRAGMA ignore_check_constraints = ON`, `UPDATE channels SET temporary = 7 WHERE name = 'back-porch'`} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	assertErrorBody(t, f.do(t, http.MethodPost, "/v1/channels/back-porch/join", f.memberTok, ""), http.StatusInternalServerError, "internal_error")
	members, err := f.srv.store.ListChannelMembers(context.Background(), f.pubOther.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.PrincipalID == f.member.ID {
			t.Error("the join was written")
		}
	}
}
