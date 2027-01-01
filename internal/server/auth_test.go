package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// authFixture is a server with an operator ("root", id 1), two members
// ("alice" human, "bot" agent) and a channel "general", each principal holding
// one credential.
type authFixture struct {
	srv      *Server
	root     store.Principal
	alice    store.Principal
	bot      store.Principal
	rootTok  string
	aliceTok string
	botTok   string
}

func newAuthFixture(t *testing.T, mode AuthMode) *authFixture {
	t.Helper()
	return newAuthFixtureWithConfig(t, Config{AuthMode: mode})
}

// newAuthFixtureWithConfig is newAuthFixture with the server's whole Config,
// for a test that needs more than the auth mode (an ntfy server, say).
func newAuthFixtureWithConfig(t *testing.T, cfg Config) *authFixture {
	t.Helper()
	srv := newTestServerWithConfig(t, cfg)
	ctx := context.Background()
	root, _, rootTok, err := srv.store.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatalf("BootstrapOperator: %v", err)
	}
	f := &authFixture{srv: srv, root: root, rootTok: rootTok}
	mk := func(kind store.PrincipalKind, name string) (store.Principal, string) {
		p, err := srv.store.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatalf("CreatePrincipal %s: %v", name, err)
		}
		_, tok, err := srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatalf("CreateCredential %s: %v", name, err)
		}
		return p, tok
	}
	f.alice, f.aliceTok = mk(store.PrincipalHuman, "alice")
	f.bot, f.botTok = mk(store.PrincipalAgent, "bot")
	// A fourth principal that belongs to nothing, for membership routes.
	if _, err := srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "ghost"); err != nil {
		t.Fatalf("CreatePrincipal ghost: %v", err)
	}
	general, err := srv.store.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}
	// Since issue #90 a new channel has no members; the route matrix below
	// treats "general" as the channel every fixture caller may use.
	for _, p := range []store.Principal{root, f.alice, f.bot} {
		if _, err := srv.store.AddChannelMember(ctx, "system", general.ID, p.ID, 0); err != nil {
			t.Fatalf("AddChannelMember %s: %v", p.Name, err)
		}
	}
	// Since issue #79 an agent also needs a manifest; the fixture agent may do
	// everything in "general".
	setAgentManifest(t, srv, f.bot.ID, nil, general.ID)
	return f
}

func (f *authFixture) do(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *authFixture) audit(t *testing.T) []store.AuditEvent {
	t.Helper()
	events, err := f.srv.store.ListAuditEvents(context.Background(), 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// routeClass is the independently stated expectation for one route, used to
// check the route table rather than derive from it.
type routeClass string

const (
	classExempt routeClass = "exempt"
	classAuth   routeClass = "auth"
	classOp     routeClass = "operator"
	classSelf   routeClass = "operator-or-self"
	// classOwner routes need an operator holding the owner mark, and
	// classManager routes an operator or a manager of the channel (issue #790).
	classOwner   routeClass = "owner"
	classManager routeClass = "channel-manager"
	// classPerm routes need a permission (ADR-014, issue #1015), named in
	// routePermissions, pinned as the class is.
	classPerm routeClass = "permission"
)

// routePermissions is the permission each classPerm route needs (design
// §7.2): manage_members, act_as_members and manage_channels for the
// operator routes, change_server_settings for the joining settings and the
// permissions PUT, read_audit_log for the audit export.
var routePermissions = map[string]schema.Permission{
	"POST /v0/principals":                                             schema.PermManageMembers,
	"PUT /v1/principals/{id}/manifest":                                schema.PermManageMembers,
	"GET /v1/agents/settings":                                         schema.PermManageMembers,
	"PUT /v1/agents/settings":                                         schema.PermChangeServerSettings,
	"PUT /v1/principals/{id}/bot-profile":                             schema.PermManageMembers,
	"GET /v1/principals/{id}/bot-profile":                             schema.PermManageMembers,
	"GET /v1/principals/{id}/credentials":                             schema.PermManageMembers,
	"DELETE /v1/credentials/{credential_id}":                          schema.PermManageMembers,
	"POST /v1/principals/{id}/disable":                                schema.PermManageMembers,
	"POST /v1/principals/{id}/enable":                                 schema.PermManageMembers,
	"POST /v1/principals/{id}/hide":                                   schema.PermManageMembers,
	"POST /v1/principals/hide":                                        schema.PermManageMembers,
	"GET /v1/principals":                                              schema.PermManageMembers,
	"GET /v1/badges":                                                  schema.PermManageMembers,
	"POST /v1/badges":                                                 schema.PermManageMembers,
	"PUT /v1/badges/{id}":                                             schema.PermManageMembers,
	"DELETE /v1/badges/{id}":                                          schema.PermManageMembers,
	"PUT /v1/principals/{id}/badges/{badge_id}":                       schema.PermManageMembers,
	"GET /v1/hooks":                                                   schema.PermManageMembers,
	"DELETE /v1/hooks/{id}":                                           schema.PermManageMembers,
	"GET /v1/guests":                                                  schema.PermManageMembers,
	"POST /v1/guests/{id}/end":                                        schema.PermManageMembers,
	"POST /v1/guests/end":                                             schema.PermManageMembers,
	"POST /v1/guests/{id}/conversion-permit":                          schema.PermManageMembers,
	"GET /v1/invites/{id}/principals":                                 schema.PermManageMembers,
	"POST /v1/invites/{id}/disable-joiners":                           schema.PermManageMembers,
	"POST /v1/principals/{id}/disable-invitees":                       schema.PermManageMembers,
	"PUT /v1/principals/{id}/invite-permission":                       schema.PermManageMembers,
	"PUT /v1/principals/{id}/voice-permission":                        schema.PermManageMembers,
	"PUT /v1/principals/{id}/dm-permission":                           schema.PermManageMembers,
	"PUT /v1/invites/settings":                                        schema.PermManageMembers,
	"DELETE /v1/sign-in-links/{id}":                                   schema.PermManageMembers,
	"POST /v1/principals/{id}/credentials":                            schema.PermActAsMembers,
	"POST /v1/credentials/{credential_id}/rotate":                     schema.PermActAsMembers,
	"POST /v1/credentials/{credential_id}/renew":                      schema.PermActAsMembers,
	"POST /v1/hooks":                                                  schema.PermActAsMembers,
	"POST /v1/principals/{id}/sign-in-links":                          schema.PermActAsMembers,
	"GET /v1/password/recovery/requests":                              schema.PermActAsMembers,
	"POST /v1/password/recovery/requests/{id}/issue":                  schema.PermActAsMembers,
	"GET /v1/principals/{id}/passkeys":                                schema.PermActAsMembers,
	"DELETE /v1/passkeys/{id}":                                        schema.PermActAsMembers,
	"DELETE /v1/password/recovery/requests/{id}":                      schema.PermActAsMembers,
	"PUT /v1/password/recovery/instructions":                          schema.PermChangeServerSettings,
	"POST /v0/channels":                                               schema.PermManageChannels,
	"PUT /v1/channels/{id}/settings":                                  schema.PermManageChannels,
	"POST /v1/channels/{channel}/nets":                                schema.PermManageChannels,
	"DELETE /v1/channels/{channel}/nets/{net}":                        schema.PermManageChannels,
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":    schema.PermManageChannels,
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}": schema.PermManageChannels,
	"PUT /v1/join/settings":                                           schema.PermChangeServerSettings,
	"PUT /v1/dms/settings":                                            schema.PermChangeServerSettings,
	"PUT /v1/temporary-rooms/settings":                                schema.PermChangeServerSettings,
	"PUT /v1/translation/settings":                                    schema.PermChangeServerSettings,
	"PUT /v1/permissions":                                             schema.PermChangeServerSettings,
	"GET /v1/audit":                                                   schema.PermReadAuditLog,
	"GET /v1/audit/permissions":                                       schema.PermReadAuditLog,
}

// authTestPushBody is a valid Web Push registration request, for the route
// table: the endpoint is never looked up, as push is off.
const authTestPushBody = `{"transport":"webpush","platform":"web","app":"https://app.example","endpoint":"https://push.example/x","p256dh":"BGcgk_hM5FumxxG6GMUm7aSR_ccjoEV9Par_u_xOGOW2Yhl_pplE_MS0Nq75kpvAP0RoZwEi-1HPIqR4w4tUGcE","auth":"UjWbXUnDSgTzOXcC2Bq_Xg"}`

// isPushPeopleRoute reports whether pattern is a push registration route,
// which is for people alone; the config is for anyone signed in.
func isPushPeopleRoute(pattern string) bool {
	return strings.Contains(pattern, "/v1/push/") && !strings.HasSuffix(pattern, "/v1/push/config")
}

// routeExpectation pins, per route pattern: its class, the request to send,
// and the status an authorized caller gets (the same status AuthOff gives).
type routeExpectation struct {
	class routeClass
	path  string
	body  string
	// allowed is the status an authorized caller gets, which is also what the
	// route returns with AuthOff (whoami excepted: it needs a caller).
	allowed int
}

// routePreviewable is the independently stated list of the routes that admit
// the Conch-Preview-As header (issue #1515, design §4.3): five reads, and no
// other. TestRouteTable pins route.previewable against it, and
// TestPreviewableRoutesAreReads holds the same list.
var routePreviewable = map[string]bool{
	"GET /v1/preview":                    true,
	"GET /v1/channels":                   true,
	"GET /v1/directory/channels":         true,
	"GET /v1/directory/members":          true,
	"GET /v1/channels/{channel}/members": true,
}

// routeAgentRefusals is the independently stated agent refusal of every
// route the table refuses agents on (issue #3145, design
// docs/design/permissions-v2/03-design.md §3.5): the error code, the
// access_denied reason and the message, word for word what the humansOnly
// wrappers and the channel-manager class answered before the table declared
// them. TestRouteTable pins route.agent against it.
var routeAgentRefusals = map[string]agentRefusal{
	"GET /v2/files/{id}/meta":                      {"forbidden", "agents_no_files", "agents cannot use files"},
	"GET /v2/files/{id}":                           {"forbidden", "agents_no_files", "agents cannot use files"},
	"POST /v1/approvals":                           {"forbidden", "agents_use_mcp", "agents use the MCP endpoint for approvals"},
	"GET /v1/approvals":                            {"forbidden", "agents_use_mcp", "agents use the MCP endpoint for approvals"},
	"GET /v1/approvals/{id}":                       {"forbidden", "agents_use_mcp", "agents use the MCP endpoint for approvals"},
	"POST /v1/approvals/{id}/decisions":            {"forbidden", "agents_use_mcp", "agents use the MCP endpoint for approvals"},
	"GET /v1/badges":                               {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"POST /v1/badges":                              {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"PUT /v1/badges/{id}":                          {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"DELETE /v1/badges/{id}":                       {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"PUT /v1/principals/{id}/badges/{badge_id}":    {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"DELETE /v1/principals/{id}/badges/{badge_id}": {"forbidden", "agents_use_mcp", "agents cannot make, give or take off badges"},
	"GET /v1/principals/{id}/avatar":               {"agents_no_avatar", "agents_no_avatar", "agents have no avatar: they cannot set, remove or fetch one"},
	"PUT /v1/principals/{id}/avatar":               {"agents_no_avatar", "agents_no_avatar", "agents have no avatar: they cannot set, remove or fetch one"},
	"DELETE /v1/principals/{id}/avatar":            {"agents_no_avatar", "agents_no_avatar", "agents have no avatar: they cannot set, remove or fetch one"},
	// An agent never reads or sets a sponsor (issue #3148).
	"PUT /v1/principals/{id}/sponsor": {"forbidden", "agents_no_sponsor", "agents cannot read or set a sponsor"},
	// An agent never asks who can and why (issue #3251).
	"GET /v1/permissions/why": {"forbidden", "agents_no_why", "agents cannot ask who can and why"},
	// An agent never reads or changes agent scope requests or settings
	// (issue #3151; ADR-010 amendment item 5).
	"GET /v1/agents/settings":                   {"forbidden", "agents_no_scope_requests", "agents cannot read or change agent scope requests or settings"},
	"PUT /v1/agents/settings":                   {"forbidden", "agents_no_scope_requests", "agents cannot read or change agent scope requests or settings"},
	"GET /v1/agents/scope-requests":             {"forbidden", "agents_no_scope_requests", "agents cannot read or change agent scope requests or settings"},
	"POST /v1/agents/scope-requests/{id}/apply": {"forbidden", "agents_no_scope_requests", "agents cannot read or change agent scope requests or settings"},
	// The channel-manager class (every classManager route) refused agents
	// itself before #3145; the table refuses them now, in the same place.
	"PUT /v1/channels/{id}/name":                                                           {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"PUT /v1/channels/{id}/topic":                                                          {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v1/temporary-rooms/{id}":                                                      {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"PUT /v1/temporary-rooms/{id}":                                                         {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"POST /v1/channels/{lobby}/temporary-rooms":                                            {"forbidden", "agents_use_mcp", "agents cannot make temporary rooms"},
	"POST /v1/channels/{channel}/members":                                                  {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v1/channels/{channel}/members/{principal_id}":                                 {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}":                      {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":                    {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute":                 {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"GET /v1/channels/{channel}/voice/mutes":                                               {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"GET /v1/channels/{channel}/bans":                                                      {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"PUT /v1/channels/{channel}/bans/{principal_id}":                                       {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"GET /v1/channels/{channel}/bot-policy":                                                {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"PUT /v1/channels/{channel}/bot-policy":                                                {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v1/channels/{channel}/bans/{principal_id}":                                    {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v2/channels/{channel}/messages/{message_id}":                                  {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}": {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}":          {"forbidden", "agents_use_mcp", "agents cannot administer channels"},
}

// routeAgentManifest names every route declared agentManifest: the agent's
// manifest decides, by a scoped grant the handler checks or by the admin
// grant the door dispatches the route with.
var routeAgentManifest = map[string]bool{
	// The routes of the member-like agent grants (issue #3152; ADR-010
	// amendment item 5: "the routes an agent uses for the member-like
	// grants of item 7 are agent: manifest"). Each refused every agent
	// before.
	"POST /v1/channels":                                 true,
	"GET /v1/directory/channels":                        true,
	"POST /v1/channels/{channel}/join":                  true,
	"POST /v1/channels/{channel}/leave":                 true,
	"GET /v1/directory/members":                         true,
	"PUT /v1/channels/{channel}/members/{principal_id}": true,
	// Voice (issue #3242): the voice grants of the manifest, and nothing
	// while agentVoiceReady is false (TestAgentVoiceIsStopped). A room's join
	// goes by the lobby's (issue #3249), and until then its handler gives the
	// refusal the table gave (TestAgentRoomJoinIsStopped).
	"DELETE /v1/channels/{channel}/voice/camera":                            true,
	"DELETE /v1/channels/{channel}/voice/companion":                         true,
	"DELETE /v1/channels/{channel}/voice/companion/audio":                   true,
	"DELETE /v1/channels/{channel}/voice/share":                             true,
	"GET /v1/channels/{channel}/voice":                                      true,
	"GET /v1/voice/occupancy":                                               true,
	"GET /v1/voice/occupancy/ws":                                            true,
	"GET /v1/voice/preferences":                                             true,
	"GET /v1/voice/ws":                                                      true,
	"POST /v1/channels/{channel}/voice/camera":                              true,
	"POST /v1/channels/{channel}/voice/companion":                           true,
	"POST /v1/channels/{channel}/voice/session":                             true,
	"POST /v1/temporary-rooms/{id}/join":                                    true,
	"POST /v1/channels/{channel}/voice/share":                               true,
	"POST /v1/channels/{channel}/voice/transmit":                            true,
	"PUT /v1/channels/{channel}/voice/companion/audio":                      true,
	"PUT /v1/channels/{channel}/voice/presence-state":                       true,
	"PUT /v1/voice/preferences":                                             true,
	"/mcp":                                                                  true,
	"DELETE /v1/credentials/{credential_id}":                                true,
	"DELETE /v1/hooks/{id}":                                                 true,
	"DELETE /v1/invites/{id}":                                               true,
	"DELETE /v1/sessions/{id}":                                              true,
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}": true,
	"GET /v0/channels/{channel}/messages":                                   true,
	"GET /v0/ws":                                                            true,
	"GET /v1/admin/actions":                                                 true,
	"GET /v1/audit":                                                         true,
	"GET /v1/audit/permissions":                                             true,
	"GET /v1/channels/{channel}/authors":                                    true,
	"GET /v1/channels/{channel}/notices":                                    true,
	"GET /v1/channels/{channel}/members":                                    true,
	"GET /v1/channels/{channel}/messages":                                   true,
	"GET /v1/channels/{channel}/nets":                                       true,
	"GET /v1/events/ws":                                                     true,
	"GET /v1/hooks":                                                         true,
	"GET /v1/interventions/{id}":                                            true,
	"GET /v1/join/settings":                                                 true,
	"GET /v1/password/recovery/requests":                                    true,
	"GET /v1/permissions":                                                   true,
	"GET /v1/principals":                                                    true,
	"GET /v1/principals/{id}/credentials":                                   true,
	"GET /v1/reports":                                                       true,
	"GET /v1/reports/{id}":                                                  true,
	"GET /v1/runs":                                                          true,
	"GET /v1/runs/{id}":                                                     true,
	"GET /v1/runs/{id}/activity":                                            true,
	"GET /v1/runs/{id}/interventions":                                       true,
	"GET /v1/sessions":                                                      true,
	"GET /v1/sessions/{id}/interventions":                                   true,
	"GET /v1/ws":                                                            true,
	"GET /v2/channels/{channel}/messages":                                   true,
	"GET /v2/channels/{channel}/messages/search":                            true,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions":            true,
	"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":    true,
	"GET /v2/channels/{channel}/reactions":                                  true,
	"GET /v2/invites":                                                       true,
	"GET /v2/invites/{id}/joiners":                                          true,
	"GET /v2/ws":                                                            true,
	"POST /v0/channels":                                                     true,
	"POST /v0/channels/{channel}/messages":                                  true,
	"POST /v0/principals":                                                   true,
	"POST /v1/admin/actions":                                                true,
	"POST /v1/admin/actions/{approval_id}/run":                              true,
	"POST /v1/channels/{channel}/messages":                                  true,
	"POST /v1/interventions/{id}/ack":                                       true,
	"POST /v1/invites/{id}/disable-joiners":                                 true,
	"POST /v1/password/recovery/requests/{id}/issue":                        true,
	"POST /v1/principals/{id}/credentials/revoke-all":                       true,
	"POST /v1/principals/{id}/disable":                                      true,
	"POST /v1/principals/{id}/disable-invitees":                             true,
	"POST /v1/principals/{id}/enable":                                       true,
	"POST /v1/principals/{id}/hide":                                         true,
	"POST /v1/runs/{id}/activity":                                           true,
	"POST /v1/runs/{id}/state":                                              true,
	"POST /v1/sessions":                                                     true,
	"POST /v1/sessions/{id}/heartbeat":                                      true,
	"POST /v1/sessions/{id}/runs":                                           true,
	"POST /v2/channels/{channel}/files":                                     true,
	"POST /v2/channels/{channel}/messages":                                  true,
	"POST /v2/channels/{channel}/translations":                              true,
	"POST /v2/invites":                                                      true,
	"PUT /v1/channels/{id}/settings":                                        true,
	"PUT /v1/invites/settings":                                              true,
	"PUT /v1/join/settings":                                                 true,
	"PUT /v1/permissions":                                                   true,
	"PUT /v1/principals/{id}/invite-permission":                             true,
	"PUT /v1/principals/{id}/name":                                          true,
	"PUT /v1/principals/{id}/voice-permission":                              true,
	"PUT /v1/reports/{id}":                                                  true,
	"PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":    true,
}

// routeAgentElsewhere is a route that refuses every agent today, but not by
// the table: where, and the access_denied reason (or the error code, when
// the refusal is not audited). The table declares these
// agentRefusedElsewhere and lets the request through to that refusal
// unchanged (issue #3145).
type routeAgentElsewhere struct {
	by     agentRefuser
	reason string
}

// routeAgentRefusedElsewhere names every route declared
// agentRefusedElsewhere, with where it refuses agents and why.
var routeAgentRefusedElsewhere = map[string]routeAgentElsewhere{
	// By class: an operator, owner or permission route the admin door does
	// not dispatch. No agent holds the class.
	"DELETE /v1/channels/{channel}/nets/{net}":                        {refusedByClass, "forbidden"},
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}": {refusedByClass, "forbidden"},
	"DELETE /v1/password/recovery/requests/{id}":                      {refusedByClass, "forbidden"},
	"DELETE /v1/passkeys/{id}":                                        {refusedByClass, "forbidden"},
	"GET /v1/principals/{id}/passkeys":                                {refusedByClass, "forbidden"},
	"DELETE /v1/sign-in-links/{id}":                                   {refusedByClass, "forbidden"},
	"GET /v1/dms/settings":                                            {refusedByClass, "forbidden"},
	"GET /v1/temporary-rooms/settings":                                {refusedByClass, "forbidden"},
	"GET /v1/temporary-rooms/{id}/messages":                           {refusedByClass, "forbidden"},
	"GET /v1/guests":                                                  {refusedByClass, "forbidden"},
	"GET /v1/invites/settings":                                        {refusedByClass, "forbidden"},
	"GET /v1/invites/{id}/principals":                                 {refusedByClass, "forbidden"},
	"POST /v1/channels/{channel}/nets":                                {refusedByClass, "forbidden"},
	"POST /v1/credentials/{credential_id}/renew":                      {refusedByClass, "forbidden"},
	"POST /v1/credentials/{credential_id}/rotate":                     {refusedByClass, "forbidden"},
	"POST /v1/guests/end":                                             {refusedByClass, "forbidden"},
	"POST /v1/guests/{id}/conversion-permit":                          {refusedByClass, "forbidden"},
	"POST /v1/guests/{id}/end":                                        {refusedByClass, "forbidden"},
	"POST /v1/hooks":                                                  {refusedByClass, "forbidden"},
	"POST /v1/principals/hide":                                        {refusedByClass, "forbidden"},
	"POST /v1/principals/{id}/credentials":                            {refusedByClass, "forbidden"},
	"POST /v1/principals/{id}/issued/revoke-all":                      {refusedByClass, "forbidden"},
	"POST /v1/principals/{id}/sign-in-links":                          {refusedByClass, "forbidden"},
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":    {refusedByClass, "forbidden"},
	"PUT /v1/dms/settings":                                            {refusedByClass, "forbidden"},
	"PUT /v1/temporary-rooms/settings":                                {refusedByClass, "forbidden"},
	"PUT /v1/password/recovery/instructions":                          {refusedByClass, "forbidden"},
	"PUT /v1/permissions/setup":                                       {refusedByClass, "forbidden"},
	"PUT /v1/principals/{id}/dm-permission":                           {refusedByClass, "forbidden"},
	"PUT /v1/principals/{id}/manifest":                                {refusedByClass, "forbidden"},
	"PUT /v1/principals/{id}/bot-profile":                             {refusedByClass, "forbidden"},
	"GET /v1/principals/{id}/bot-profile":                             {refusedByClass, "forbidden"},
	"PUT /v1/principals/{id}/role":                                    {refusedByClass, "forbidden"},
	"PUT /v1/translation/settings":                                    {refusedByClass, "forbidden"},
	// By guard: requireDMCredential, on a person's own DMs, calls and
	// stream (selfMadeCredentialRoutes; ADR-017 decision 14).
	"DELETE /v1/dms/{conversation}/messages/{message}": {refusedByGuard, "agents_use_mcp"},
	"GET /v1/calls/current":                            {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms":                                      {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/preferences":                          {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/snapshot":                             {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}":                       {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/calls":                 {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/changes":               {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/files/{file}":          {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/files/{file}/content":  {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/messages":              {refusedByGuard, "agents_use_mcp"},
	"GET /v1/dms/{conversation}/search":                {refusedByGuard, "agents_use_mcp"},
	"GET /v1/events/person/ws":                         {refusedByGuard, "agents_use_mcp"},
	"PATCH /v1/dms/{conversation}/messages/{message}":  {refusedByGuard, "agents_use_mcp"},
	"POST /v1/calls/{call}/accept":                     {refusedByGuard, "agents_use_mcp"},
	"POST /v1/calls/{call}/cancel":                     {refusedByGuard, "agents_use_mcp"},
	"POST /v1/calls/{call}/decline":                    {refusedByGuard, "agents_use_mcp"},
	"POST /v1/calls/{call}/hangup":                     {refusedByGuard, "agents_use_mcp"},
	"POST /v1/calls/{call}/session":                    {refusedByGuard, "agents_use_mcp"},
	"POST /v1/dms":                                     {refusedByGuard, "agents_use_mcp"},
	"POST /v1/dms/{conversation}/calls":                {refusedByGuard, "agents_use_mcp"},
	"POST /v1/dms/{conversation}/files":                {refusedByGuard, "agents_use_mcp"},
	"POST /v1/dms/{conversation}/messages":             {refusedByGuard, "agents_use_mcp"},
	"PUT /v1/dms/preferences":                          {refusedByGuard, "agents_use_mcp"},
	"PUT /v1/dms/{conversation}/read-state":            {refusedByGuard, "agents_use_mcp"},
	"PUT /v1/dms/{conversation}/state":                 {refusedByGuard, "agents_use_mcp"},
	// By the handler: invites, reports,
	// join, own sign-in links, own-message delete, and the routes that
	// answer human_required.
	// The password, recovery-code, reauth and TOTP routes refuse an agent
	// in passwordCaller, audited human_required.
	"POST /v1/password/mine":           {refusedByHandler, "human_required"},
	"PUT /v1/password/mine":            {refusedByHandler, "human_required"},
	"GET /v1/password/recovery/codes":  {refusedByHandler, "human_required"},
	"POST /v1/password/recovery/codes": {refusedByHandler, "human_required"},
	"POST /v1/reauth":                  {refusedByHandler, "human_required"},
	"POST /v1/totp/enroll":             {refusedByHandler, "human_required"},
	"POST /v1/totp/confirm":            {refusedByHandler, "human_required"},
	"POST /v1/totp/remove":             {refusedByHandler, "human_required"},
	// The passkey routes on the caller's own passkeys refuse an agent in
	// passkeyCaller, after passwordRoute, as passwordCaller does (#3084).
	"POST /v1/passkeys/register/begin":                           {refusedByHandler, "human_required"},
	"POST /v1/passkeys/register/finish":                          {refusedByHandler, "human_required"},
	"GET /v1/passkeys/mine":                                      {refusedByHandler, "human_required"},
	"PUT /v1/passkeys/mine/{id}":                                 {refusedByHandler, "human_required"},
	"DELETE /v1/passkeys/mine/{id}":                              {refusedByHandler, "human_required"},
	"DELETE /v1/blocks/{principal_id}":                           {refusedByHandler, "human_required"},
	"DELETE /v1/notifications/channels/{channel_id}":             {refusedByHandler, "human_required"},
	"DELETE /v1/push/registrations/{id}":                         {refusedByHandler, "human_required"},
	"DELETE /v1/sign-in-links/mine/{id}":                         {refusedByHandler, "human_required"},
	"DELETE /v2/channels/{channel}/messages/{message_id}/own":    {refusedByHandler, "forbidden"},
	"GET /v1/blocks":                                             {refusedByHandler, "human_required"},
	"GET /v1/invites":                                            {refusedByHandler, "agents_no_invites"},
	"GET /v1/notifications/channels":                             {refusedByHandler, "human_required"},
	"GET /v1/notifications/channels/{channel_id}":                {refusedByHandler, "human_required"},
	"GET /v1/notifications/pending":                              {refusedByHandler, "human_required"},
	"GET /v1/notifications/preferences":                          {refusedByHandler, "human_required"},
	"GET /v1/push/registrations/mine":                            {refusedByHandler, "human_required"},
	"GET /v1/read-state":                                         {refusedByHandler, "human_required"},
	"GET /v1/sign-in-links/mine":                                 {refusedByHandler, "human_required"},
	"GET /v2/channels/{channel}/messages/{message_id}/revisions": {refusedByHandler, "human_required"},
	"GET /v2/invites/requests":                                   {refusedByHandler, "agents_no_invites"},
	"GET /v2/notifications/pending":                              {refusedByHandler, "human_required"},
	"PATCH /v1/notifications/channels/{channel_id}":              {refusedByHandler, "human_required"},
	"POST /v1/push/registrations":                                {refusedByHandler, "human_required"},
	"POST /v1/reports":                                           {refusedByHandler, "agents_no_reports"},
	"POST /v1/runs/{id}/interventions":                           {refusedByHandler, "human_required"},
	"POST /v1/sign-in-links/mine":                                {refusedByHandler, "human_required"},
	"POST /v2/invites/requests":                                  {refusedByHandler, "agents_no_invites"},
	"POST /v2/invites/requests/{id}/claim":                       {refusedByHandler, "agents_no_invites"},
	"PUT /v1/blocks/{principal_id}":                              {refusedByHandler, "human_required"},
	"PUT /v1/channels/{channel}/read-state":                      {refusedByHandler, "human_required"},
	"PUT /v1/notifications/preferences":                          {refusedByHandler, "human_required"},
	"PUT /v1/push/registrations/{id}":                            {refusedByHandler, "human_required"},
	"PUT /v2/channels/{channel}/messages/{message_id}/body":      {refusedByHandler, "human_required"},
}

// routeAgentAllowed names every route declared agentAllowed: the class and
// the handler admit an agent (exempt routes, an agent's own credentials and
// notices, whoami, the channel list, and routes that refuse it for some
// other reason first, such as https_required). A route is in exactly one of
// routeAgentRefusals, routeAgentManifest, routeAgentRefusedElsewhere and
// this: none defaults to allowed.
var routeAgentAllowed = map[string]bool{
	"GET /.well-known/webauthn":              true,
	"DELETE /v1/credentials/current":         true,
	"DELETE /v1/credentials/mine/{id}":       true,
	"DELETE /v1/notices/mine/{id}":           true,
	"GET /get-conch":                         true,
	"GET /get-conch/style.css":               true,
	"GET /healthz":                           true,
	"GET /v1/channels":                       true,
	"GET /v1/credentials/mine":               true,
	"GET /v1/join":                           true,
	"GET /v1/notices/mine":                   true,
	"GET /v1/password/recovery/instructions": true,
	"GET /v1/preview":                        true,
	"GET /v1/principals/{id}/manifest":       true,
	"GET /v1/bots/me":                        true,
	"GET /v1/bots/{id}":                      true,
	"GET /v2/channels/{channel}/messages/{message_id}/context": true,
	"GET /v1/push/config":                     true,
	"GET /v1/translation/preferences":         true,
	"GET /v1/translation/settings":            true,
	"GET /v1/whoami":                          true,
	"POST /v1/guest/convert":                  true,
	"POST /v1/guest/end":                      true,
	"POST /v1/hooks/{token}":                  true,
	"POST /v1/invites":                        true,
	"POST /v1/invites/preview":                true,
	"POST /v1/invites/redeem":                 true,
	"POST /v1/invites/redeem-guest":           true,
	"POST /v1/join/account":                   true,
	"POST /v1/join/guest":                     true,
	"POST /v1/login":                          true,
	"POST /v1/login/totp":                     true,
	"POST /v1/password/recovery/codes/redeem": true,
	"POST /v1/password/recovery/requests":     true,
	"POST /v1/password/reset":                 true,
	"POST /v1/setup/redeem":                   true,
	"POST /v1/sign-in-links/preview":          true,
	"POST /v1/sign-in-links/redeem":           true,
	"POST /v1/ws-tickets":                     true,
	"POST /v2/invites/preview":                true,
	"POST /v2/invites/redeem":                 true,
	"PUT /v1/translation/preferences":         true,
}

// routeExpectations must name every pattern in the route table. {id} is the
// operator's principal id (1) so operator-or-self is exercised from a member.
var routeExpectations = map[string]routeExpectation{
	// The download page is available before sign-in and on headless servers.
	"GET /get-conch":           {classExempt, "/get-conch", "", 200},
	"GET /get-conch/style.css": {classExempt, "/get-conch/style.css", "", 200},

	"GET /healthz":   {classExempt, "/healthz", "", 200},
	"GET /v0/ws":     {classAuth, "/v0/ws", "", 400},
	"GET /v1/ws":     {classAuth, "/v1/ws", "", 400},
	"GET /v2/ws":     {classAuth, "/v2/ws", "", 400},
	"GET /v1/whoami": {classAuth, "/v1/whoami", "", 200},
	// Private calls are credential-bound member routes. The sample
	// conversation and attempt do not exist in this fixture.
	"POST /v1/dms/{conversation}/calls": {classAuth, "/v1/dms/42/calls", `{"action_id":"invite"}`, 404},
	"GET /v1/dms/{conversation}/calls":  {classAuth, "/v1/dms/42/calls", "", 404},
	"GET /v1/calls/current":             {classAuth, "/v1/calls/current", "", 200},
	"POST /v1/calls/{call}/accept":      {classAuth, "/v1/calls/abcdefghijklmnopqrstuv/accept", `{"action_id":"accept","revision":1}`, 404},
	"POST /v1/calls/{call}/decline":     {classAuth, "/v1/calls/abcdefghijklmnopqrstuv/decline", `{"action_id":"decline","revision":1}`, 404},
	"POST /v1/calls/{call}/cancel":      {classAuth, "/v1/calls/abcdefghijklmnopqrstuv/cancel", `{"action_id":"cancel","revision":1}`, 404},
	"POST /v1/calls/{call}/hangup":      {classAuth, "/v1/calls/abcdefghijklmnopqrstuv/hangup", `{"action_id":"hangup","revision":1}`, 404},
	"POST /v1/calls/{call}/session":     {classAuth, "/v1/calls/abcdefghijklmnopqrstuv/session", "", 404},
	// Preview as member (issue #1515). Without the header it answers 400
	// "preview target required"; the status is the same with AuthOff.
	"GET /v1/preview": {classAuth, "/v1/preview", "", 400},
	// Who can, and why (issue #3251): without an action it is 400 for
	// everyone, as preview without its header, and writes nothing.
	"GET /v1/permissions/why": {classAuth, "/v1/permissions/why", "", 400},
	"POST /v0/channels":       {classPerm, "/v0/channels", `{}`, 400},
	// The permissions document (issue #1015): any operator reads it; a PUT
	// of nothing is refused as malformed.
	"GET /v1/permissions": {classOp, "/v1/permissions", "", 200},
	// The admin door (issue #1330): anyone reads the catalog as it applies
	// to them; an empty submit names no action; nobody but the requesting
	// agent runs an approval.
	"GET /v1/admin/actions":                    {classAuth, "/v1/admin/actions", "", 200},
	"POST /v1/admin/actions":                   {classAuth, "/v1/admin/actions", `{}`, 400},
	"POST /v1/admin/actions/{approval_id}/run": {classAuth, "/v1/admin/actions/1/run", "", 404},
	"PUT /v1/permissions":                      {classPerm, "/v1/permissions", `{}`, 400},
	"GET /v1/channels":                         {classAuth, "/v1/channels", "", 200},
	// Member channel creation and channel settings (issue #981).
	"POST /v1/channels":              {classAuth, "/v1/channels", `{}`, 400},
	"PUT /v1/channels/{id}/settings": {classPerm, "/v1/channels/9999/settings", `{}`, 400},
	// The channel directory, self-join and leave (issue #982). Join and
	// leave name a channel that does not exist, so they change nothing.
	"GET /v1/directory/channels":        {classAuth, "/v1/directory/channels", "", 200},
	"POST /v1/channels/{channel}/join":  {classAuth, "/v1/channels/never-made/join", "", 404},
	"POST /v1/channels/{channel}/leave": {classAuth, "/v1/channels/never-made/leave", "", 404},
	// Both membership writes are no-ops in the fixture (alice is already a
	// member; ghost, id 4, is not), so they change nothing and audit nothing.
	"GET /v1/channels/{channel}/members":                                   {classAuth, "/v1/channels/general/members", "", 200},
	"GET /v1/channels/{channel}/authors":                                   {classAuth, "/v1/channels/general/authors?ids=2", "", 200},
	"GET /v1/channels/{channel}/notices":                                   {classAuth, "/v1/channels/general/notices", "", 200},
	"PUT /v1/channels/{channel}/members/{principal_id}":                    {classManager, "/v1/channels/general/members/2", "", 204},
	"DELETE /v1/channels/{channel}/members/{principal_id}":                 {classManager, "/v1/channels/general/members/4", "", 204},
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}":      {classManager, "/v1/channels/general/voice/participants/4", "", 204},
	"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":    {classManager, "/v1/channels/general/voice/participants/9999/mute", "", 404},
	"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute": {classManager, "/v1/channels/general/voice/participants/9999/mute", "", 404},
	"GET /v1/channels/{channel}/voice/mutes":                               {classManager, "/v1/channels/general/voice/mutes", "", 200},
	// Bans (issue #851). An unknown principal cannot be banned (404) and
	// lifting an absent ban is a no-op, so the sweep writes nothing.
	"GET /v1/channels/{channel}/bans":                   {classManager, "/v1/channels/general/bans", "", 200},
	"PUT /v1/channels/{channel}/bans/{principal_id}":    {classManager, "/v1/channels/general/bans/9999", "", 404},
	"DELETE /v1/channels/{channel}/bans/{principal_id}": {classManager, "/v1/channels/general/bans/9999", "", 204},
	// Adding a member by name (issue #790): an empty body is a 400 before
	// anyone is looked up.
	"POST /v1/channels/{channel}/members": {classManager, "/v1/channels/general/members", `{}`, 400},
	// Nets (issue #115). The net-addressed routes use a net that does not
	// exist, so they change and audit nothing.
	"POST /v1/channels/{channel}/nets":                                {classPerm, "/v1/channels/general/nets", `{}`, 400},
	"GET /v1/channels/{channel}/nets":                                 {classAuth, "/v1/channels/general/nets", "", 200},
	"DELETE /v1/channels/{channel}/nets/{net}":                        {classPerm, "/v1/channels/general/nets/nosuch", "", 404},
	"PUT /v1/channels/{channel}/nets/{net}/members/{principal_id}":    {classPerm, "/v1/channels/general/nets/nosuch/members/2", `{"role":"member"}`, 404},
	"DELETE /v1/channels/{channel}/nets/{net}/members/{principal_id}": {classPerm, "/v1/channels/general/nets/nosuch/members/2", "", 404},
	"POST /v0/principals":                                             {classPerm, "/v0/principals", `{}`, 400},
	"POST /v0/channels/{channel}/messages":                            {classAuth, "/v0/channels/general/messages", `{}`, 400},
	"GET /v0/channels/{channel}/messages":                             {classAuth, "/v0/channels/general/messages", "", 200},
	"POST /v1/channels/{channel}/messages":                            {classAuth, "/v1/channels/general/messages", `{}`, 400},
	"GET /v1/channels/{channel}/messages":                             {classAuth, "/v1/channels/general/messages", "", 200},
	"POST /v2/channels/{channel}/messages":                            {classAuth, "/v2/channels/general/messages", `{}`, 400},
	"GET /v2/channels/{channel}/messages":                             {classAuth, "/v2/channels/general/messages", "", 200},
	"GET /v2/channels/{channel}/messages/search":                      {classAuth, "/v2/channels/general/messages/search?q=hi", "", 200},
	// Files (issue #23). The fixture leaves uploads disabled, so a member is
	// refused with 403 uploads_disabled; AuthOff gets 400 and an agent 403
	// (special-cased below). The file routes use an id that does not exist.
	"POST /v2/channels/{channel}/files": {classAuth, "/v2/channels/general/files?filename=a.txt", "x", 403},
	"GET /v2/files/{id}/meta":           {classAuth, "/v2/files/9999/meta", "", 404},
	"GET /v2/files/{id}":                {classAuth, "/v2/files/9999", "", 404},
	// Voice (issue #126). The fixture does not configure voice, so a member
	// gets 503 voice_not_configured; AuthOff gets 400 and an agent 403 (both
	// special-cased below).
	"POST /v1/channels/{channel}/voice/session": {classAuth, "/v1/channels/general/voice/session", "", 503},
	// Transmit reports (issue #135) check the caller as a session does, by
	// the same code: 503 for a member here, 400 under AuthOff, 403 for an
	// agent. The body is not read before those answers.
	"POST /v1/channels/{channel}/voice/transmit": {classAuth, "/v1/channels/general/voice/transmit", `{"state":"started"}`, 503},
	// Presence state uses the same caller checks as transmit.
	"PUT /v1/channels/{channel}/voice/presence-state": {classAuth, "/v1/channels/general/voice/presence-state", `{"participant_sid":"PA_mic","revision":1}`, 503},
	// Screen share (issue #443): checked as the routes above, so 503 for a
	// member here, 400 under AuthOff, 403 for an agent. Stopping lets an
	// operator through member or not, and the fixture's operator gets the same
	// 503 a member does.
	"POST /v1/channels/{channel}/voice/share":   {classAuth, "/v1/channels/general/voice/share", "", 503},
	"DELETE /v1/channels/{channel}/voice/share": {classAuth, "/v1/channels/general/voice/share", "", 503},
	// Camera (ADR-015, issue #1241): checked as the share routes, so 503 for
	// a member here, 400 under AuthOff, 403 for an agent.
	"POST /v1/channels/{channel}/voice/camera":   {classAuth, "/v1/channels/general/voice/camera", "", 503},
	"DELETE /v1/channels/{channel}/voice/camera": {classAuth, "/v1/channels/general/voice/camera", "", 503},
	// Companion and viewer participants (issue #933): checked as the session
	// route is, so 503 for a member here, 400 under AuthOff, 403 for an agent.
	"POST /v1/channels/{channel}/voice/companion":   {classAuth, "/v1/channels/general/voice/companion", `{"publish":"screen","subscribe":true}`, 503},
	"DELETE /v1/channels/{channel}/voice/companion": {classAuth, "/v1/channels/general/voice/companion", "", 503},
	// The companion's share audio (issue #898): checked as the companion
	// route is.
	"PUT /v1/channels/{channel}/voice/companion/audio":    {classAuth, "/v1/channels/general/voice/companion/audio", `{"scope":"application"}`, 503},
	"DELETE /v1/channels/{channel}/voice/companion/audio": {classAuth, "/v1/channels/general/voice/companion/audio", "", 503},
	// Voice presence (issue #127). Not configured is a valid snapshot, so a
	// member gets 200; AuthOff gets 400 and an agent 403 on the snapshot (both
	// special-cased below). The socket needs a channel parameter, so every
	// caller who passes authentication gets 400 before anything else.
	"GET /v1/channels/{channel}/voice": {classAuth, "/v1/channels/general/voice", "", 200},
	"GET /v1/voice/ws":                 {classAuth, "/v1/voice/ws", "", 400},
	// Voice occupancy (issue #596). Not configured is a valid document, so a
	// person with voice gets 200; the socket takes no parameter, so a plain
	// GET gets as far as the upgrade and is refused there with 426. AuthOff
	// gets 400 and an agent 403 on both (special-cased below).
	"GET /v1/voice/occupancy":    {classAuth, "/v1/voice/occupancy", "", 200},
	"GET /v1/voice/occupancy/ws": {classAuth, "/v1/voice/occupancy/ws", "", 426},
	// Personal voice preferences (issue #2630): the caller's own document.
	// An empty one is the default, and a PUT of it answers it back.
	"GET /v1/voice/preferences": {classAuth, "/v1/voice/preferences", "", 200},
	"PUT /v1/voice/preferences": {classAuth, "/v1/voice/preferences", `{"volumes":[]}`, 200},
	// The events socket (issue #269) needs a channel parameter too, so every
	// caller who passes authentication gets 400 (AuthOff: sessions_require_auth).
	"GET /v1/events/ws": {classAuth, "/v1/events/ws", "", 400},
	// The per-person events socket (issue #2040) takes no parameter, so a
	// person gets as far as the upgrade and is refused there with 426; an
	// agent gets 403 forbidden, a guest 403 guest_not_allowed and
	// AuthOff 400 before it (special-cased).
	"GET /v1/events/person/ws": {classAuth, "/v1/events/person/ws", "", 426},
	// Local direct messages (issue #2019): the operator's bootstrap credential
	// is its own, so it reaches the handlers: it opens a conversation with
	// alice (principal 2) and finds no conversation 1 to read or change.
	"POST /v1/dms":                                     {classAuth, "/v1/dms", `{"peer_id":2}`, 200},
	"GET /v1/dms":                                      {classAuth, "/v1/dms", "", 200},
	"GET /v1/dms/preferences":                          {classAuth, "/v1/dms/preferences", "", 200},
	"PUT /v1/dms/preferences":                          {classAuth, "/v1/dms/preferences", `{"accept":"everyone"}`, 200},
	"GET /v1/dms/settings":                             {classOp, "/v1/dms/settings", "", 200},
	"GET /v1/temporary-rooms/settings":                 {classOp, "/v1/temporary-rooms/settings", "", 200},
	"PUT /v1/dms/settings":                             {classPerm, "/v1/dms/settings", `{"dms_enabled":true}`, 200},
	"PUT /v1/temporary-rooms/settings":                 {classPerm, "/v1/temporary-rooms/settings", `{"grace_seconds":60}`, 200},
	"GET /v1/dms/snapshot":                             {classAuth, "/v1/dms/snapshot", "", 200},
	"GET /v1/dms/{conversation}":                       {classAuth, "/v1/dms/1", "", 404},
	"GET /v1/dms/{conversation}/changes":               {classAuth, "/v1/dms/1/changes", "", 404},
	"PUT /v1/dms/{conversation}/read-state":            {classAuth, "/v1/dms/1/read-state", `{"last_read_id":1}`, 404},
	"PUT /v1/dms/{conversation}/state":                 {classAuth, "/v1/dms/1/state", `{"state":"open"}`, 404},
	"GET /v1/dms/{conversation}/messages":              {classAuth, "/v1/dms/1/messages", "", 404},
	"GET /v1/dms/{conversation}/search":                {classAuth, "/v1/dms/1/search?q=hello", "", 404},
	"POST /v1/dms/{conversation}/messages":             {classAuth, "/v1/dms/1/messages", `{"body":"hello","client_nonce":"test"}`, 404},
	"PATCH /v1/dms/{conversation}/messages/{message}":  {classAuth, "/v1/dms/1/messages/1", `{"body":"changed"}`, 404},
	"DELETE /v1/dms/{conversation}/messages/{message}": {classAuth, "/v1/dms/1/messages/1", "", 404},
	"POST /v1/dms/{conversation}/files":                {classAuth, "/v1/dms/1/files?filename=a.png", "bytes", 404},
	"GET /v1/dms/{conversation}/files/{file}":          {classAuth, "/v1/dms/1/files/1", "", 404},
	"GET /v1/dms/{conversation}/files/{file}/content":  {classAuth, "/v1/dms/1/files/1/content", "", 404},
	// Sessions (issue #265). Chosen to change and audit nothing: an empty
	// create is a 400 (a client is required), the session routes use an id
	// that does not exist, and the list reads a channel every fixture caller
	// is in. AuthOff gets 400 sessions_require_auth on all four (special-cased
	// below).
	"POST /v1/sessions":                {classAuth, "/v1/sessions", `{}`, 400},
	"POST /v1/sessions/{id}/heartbeat": {classAuth, "/v1/sessions/9999/heartbeat", "", 404},
	"DELETE /v1/sessions/{id}":         {classAuth, "/v1/sessions/9999", "", 404},
	"GET /v1/sessions":                 {classAuth, "/v1/sessions?channel=general", "", 200},
	// Runs (issue #266). Chosen to change and audit nothing: every route that
	// names a run or a session uses an id that does not exist, and the list
	// reads a channel every fixture caller is in. Starting a run is for agents
	// only, so a human (the member and the operator) gets 403 agent_required
	// and the fixture agent 404 session_not_found (special-cased below).
	// AuthOff gets 400 sessions_require_auth on all six (special-cased below).
	"POST /v1/sessions/{id}/runs": {classAuth, "/v1/sessions/9999/runs", `{}`, 403},
	"POST /v1/runs/{id}/state":    {classAuth, "/v1/runs/9999/state", `{}`, 404},
	"POST /v1/runs/{id}/activity": {classAuth, "/v1/runs/9999/activity", `{}`, 404},
	"GET /v1/runs/{id}":           {classAuth, "/v1/runs/9999", "", 404},
	"GET /v1/runs":                {classAuth, "/v1/runs?channel=general", "", 200},
	"GET /v1/runs/{id}/activity":  {classAuth, "/v1/runs/9999/activity", "", 404},
	// Interventions (issue #287). Chosen to change and audit nothing: every
	// route names a run, an intervention or a session that does not exist.
	// Asking is for humans, so an agent gets 403 human_required (special-cased
	// below); the poll is an own-session call, so a human and the fixture
	// agent both get 404 session_not_found. AuthOff gets 400
	// sessions_require_auth on all five (special-cased below).
	"POST /v1/runs/{id}/interventions":    {classAuth, "/v1/runs/9999/interventions", `{"kind":"cancel"}`, 404},
	"GET /v1/runs/{id}/interventions":     {classAuth, "/v1/runs/9999/interventions", "", 404},
	"GET /v1/interventions/{id}":          {classAuth, "/v1/interventions/9999", "", 404},
	"GET /v1/sessions/{id}/interventions": {classAuth, "/v1/sessions/9999/interventions?state=requested", "", 404},
	"POST /v1/interventions/{id}/ack":     {classAuth, "/v1/interventions/9999/ack", `{"state":"applied"}`, 404},
	// Read state (issue #351): people only, so an agent gets 403 on both and
	// AuthOff 400 read_state_require_auth (both special-cased below). A mark of
	// 0 writes nothing.
	"GET /v1/read-state":                    {classAuth, "/v1/read-state", "", 200},
	"PUT /v1/channels/{channel}/read-state": {classAuth, "/v1/channels/general/read-state", `{"last_read_id":0}`, 200},
	// Notification preferences and the pending feed (issue #1713): people
	// only, so an agent gets 403 on all three and AuthOff 400
	// read_state_require_auth (both special-cased below).
	"GET /v1/notifications/preferences": {classAuth, "/v1/notifications/preferences", "", 200},
	"PUT /v1/notifications/preferences": {classAuth, "/v1/notifications/preferences", `{"policy":"off","muted":[]}`, 200},
	"GET /v1/notifications/pending":     {classAuth, "/v1/notifications/pending", "", 200},
	"GET /v2/notifications/pending":     {classAuth, "/v2/notifications/pending", "", 200},
	// Channel notification settings (issue #1831): the same people-only
	// rule; channel 1 is the fixture's general.
	"GET /v1/notifications/channels":                 {classAuth, "/v1/notifications/channels", "", 200},
	"GET /v1/notifications/channels/{channel_id}":    {classAuth, "/v1/notifications/channels/1", "", 200},
	"PATCH /v1/notifications/channels/{channel_id}":  {classAuth, "/v1/notifications/channels/1", `{"level":"all"}`, 200},
	"DELETE /v1/notifications/channels/{channel_id}": {classAuth, "/v1/notifications/channels/1", "", 204},
	// Personal blocks (issue #1832): principal 3 is the fixture's bot.
	"GET /v1/blocks":                   {classAuth, "/v1/blocks", "", 200},
	"PUT /v1/blocks/{principal_id}":    {classAuth, "/v1/blocks/3", "", 200},
	"DELETE /v1/blocks/{principal_id}": {classAuth, "/v1/blocks/3", "", 204},
	// Push registrations (issue #1714): the config is for any signed-in
	// caller; the rest are for people, so an agent gets 403 and AuthOff 400
	// (special-cased below). With no push flag the server answers a POST or a
	// PUT 409 push_not_configured, and a DELETE of an id it does not hold 404.
	"GET /v1/push/config":                {classAuth, "/v1/push/config", "", 200},
	"POST /v1/push/registrations":        {classAuth, "/v1/push/registrations", authTestPushBody, 409},
	"GET /v1/push/registrations/mine":    {classAuth, "/v1/push/registrations/mine", "", 200},
	"PUT /v1/push/registrations/{id}":    {classAuth, "/v1/push/registrations/none", authTestPushBody, 409},
	"DELETE /v1/push/registrations/{id}": {classAuth, "/v1/push/registrations/none", "", 404},
	// Reactions (issue #765): message 9999 does not exist, so an authorized
	// caller gets message_not_found; an agent is refused only at the two
	// moderation routes (humans only), and AuthOff gets 400
	// reactions_require_auth on all seven (special-cased below).
	"PUT /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                   {classAuth, "/v2/channels/general/messages/9999/reactions/%F0%9F%91%8D", "", 404},
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                {classAuth, "/v2/channels/general/messages/9999/reactions/%F0%9F%91%8D", "", 404},
	"GET /v2/channels/{channel}/messages/{message_id}/reactions":                           {classAuth, "/v2/channels/general/messages/9999/reactions", "", 404},
	"GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}":                   {classAuth, "/v2/channels/general/messages/9999/reactions/%F0%9F%91%8D", "", 404},
	"GET /v2/channels/{channel}/reactions":                                                 {classAuth, "/v2/channels/general/reactions?messages=9999", "", 200},
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}/{principal_id}": {classManager, "/v2/channels/general/messages/9999/reactions/%F0%9F%91%8D/2", "", 404},
	"DELETE /v2/channels/{channel}/messages/{message_id}/reactors/{principal_id}":          {classManager, "/v2/channels/general/messages/9999/reactors/2", "", 404},
	"DELETE /v2/channels/{channel}/messages/{message_id}":                                  {classManager, "/v2/channels/general/messages/9999", "", 404},
	"DELETE /v2/channels/{channel}/messages/{message_id}/own":                              {classAuth, "/v2/channels/general/messages/9999/own", "", 404},
	"PUT /v2/channels/{channel}/messages/{message_id}/body":                                {classAuth, "/v2/channels/general/messages/9999/body", `{"body":"x"}`, 404},
	"GET /v2/channels/{channel}/messages/{message_id}/revisions":                           {classAuth, "/v2/channels/general/messages/9999/revisions", "", 404},
	"PUT /v1/principals/{id}/manifest":                                                     {classPerm, "/v1/principals/1/manifest", `{}`, 400},
	"GET /v1/principals/{id}/manifest":                                                     {classSelf, "/v1/principals/1/manifest", "", 404},
	// Bot profiles (issue #2925): principal 3 is the fixture's agent, with
	// no profile; an empty body has no enabled, so it is refused.
	"PUT /v1/principals/{id}/bot-profile": {classPerm, "/v1/principals/3/bot-profile", `{}`, 400},
	"GET /v1/principals/{id}/bot-profile": {classPerm, "/v1/principals/3/bot-profile", "", 404},
	"GET /v1/bots/me":                     {classAuth, "/v1/bots/me", "", 404},
	"GET /v1/bots/{id}":                   {classAuth, "/v1/bots/3", "", 404},
	// The read contract (issue #2926): the channel bot policy is the
	// channel-manager class; the context route answers a server bot only,
	// and refuses every other caller before any lookup.
	// #general is private, so self_hosted_only is its default: the PUT
	// changes, and audits, nothing.
	"GET /v1/channels/{channel}/bot-policy":                    {classManager, "/v1/channels/general/bot-policy", "", 200},
	"PUT /v1/channels/{channel}/bot-policy":                    {classManager, "/v1/channels/general/bot-policy", `{"bots":"self_hosted_only"}`, 200},
	"GET /v2/channels/{channel}/messages/{message_id}/context": {classAuth, "/v2/channels/general/messages/1/context?revision=1", "", 403},
	"PUT /v1/principals/{id}/name":                             {classSelf, "/v1/principals/1/name", `{}`, 400},
	// Avatars (issue #2596): the operator (principal 1) asks about its own,
	// which it has none of: an empty body is not a picture, removing nothing
	// is a 204, and reading nothing is the one 404.
	"PUT /v1/principals/{id}/avatar":    {classSelf, "/v1/principals/1/avatar", "", 400},
	"DELETE /v1/principals/{id}/avatar": {classSelf, "/v1/principals/1/avatar", "", 204},
	"GET /v1/principals/{id}/avatar":    {classAuth, "/v1/principals/1/avatar", "", 404},
	// Profile badges (issue #3790): none exists, so an empty body is a 400 and
	// every id a 404, and taking off one's own that is not worn is a 204.
	"GET /v1/badges":                               {classPerm, "/v1/badges", "", 200},
	"POST /v1/badges":                              {classPerm, "/v1/badges", `{}`, 400},
	"PUT /v1/badges/{id}":                          {classPerm, "/v1/badges/9999", `{"name":"Artist","icon":"brush","colour":"cyan"}`, 404},
	"DELETE /v1/badges/{id}":                       {classPerm, "/v1/badges/9999", "", 404},
	"PUT /v1/principals/{id}/badges/{badge_id}":    {classPerm, "/v1/principals/1/badges/9999", "", 404},
	"DELETE /v1/principals/{id}/badges/{badge_id}": {classSelf, "/v1/principals/1/badges/9999", "", 204},
	"POST /v1/principals/{id}/credentials":         {classPerm, "/v1/principals/1/credentials", `{}`, 400},
	"GET /v1/principals/{id}/credentials":          {classPerm, "/v1/principals/1/credentials", "", 200},
	"POST /v1/credentials/{credential_id}/rotate":  {classPerm, "/v1/credentials/9999/rotate", "", 404},
	"POST /v1/credentials/{credential_id}/renew":   {classPerm, "/v1/credentials/9999/renew", `{"expires_at":"2100-01-01T00:00:00.000Z"}`, 404},
	"DELETE /v1/credentials/{credential_id}":       {classPerm, "/v1/credentials/9999", "", 404},
	// Signing out (issue #439) revokes the caller's own credential, so the
	// role matrix sends it from a fixture of its own (special-cased below).
	// The fixture's operator holds the only operator credential: 409. AuthOff
	// has no credential to revoke: 401, as whoami.
	"DELETE /v1/credentials/current": {classAuth, "/v1/credentials/current", "", 409},
	// Your sign-ins (issue #496): any caller lists its own, and ending one
	// names a credential that does not exist, so it changes and audits
	// nothing. AuthOff has no caller whose they could be: 401 on both, as
	// whoami (special-cased below).
	"GET /v1/credentials/mine":         {classAuth, "/v1/credentials/mine", "", 200},
	"DELETE /v1/credentials/mine/{id}": {classAuth, "/v1/credentials/mine/9999", "", 404},
	// End visit (issue #705): nobody in the fixture is a guest, so every
	// caller is 403 not_a_guest; AuthOff is 403 accounts_require_auth.
	"POST /v1/guest/end": {classAuth, "/v1/guest/end", "", 403},
	// Unknown principal / already-enabled ghost: no-ops that write no audit
	// event, so the AuthOff audit count below is unaffected.
	"POST /v1/principals/{id}/disable":                {classPerm, "/v1/principals/9999/disable", "", 404},
	"POST /v1/principals/{id}/enable":                 {classPerm, "/v1/principals/4/enable", "", 204},
	"POST /v1/principals/{id}/credentials/revoke-all": {classSelf, "/v1/principals/9999/credentials/revoke-all", "", 404},
	"POST /v1/hooks":                                  {classPerm, "/v1/hooks", `{}`, 400},
	"GET /v1/hooks":                                   {classPerm, "/v1/hooks", "", 200},
	"DELETE /v1/hooks/{id}":                           {classPerm, "/v1/hooks/9999", "", 404},
	"POST /v1/hooks/{token}":                          {classExempt, "/v1/hooks/nope", `{}`, 404},
	"POST /v1/approvals":                              {classAuth, "/v1/approvals", `{}`, 400},
	"GET /v1/approvals":                               {classAuth, "/v1/approvals", "", 200},
	// The community's member list (issue #983): any member; an agent is refused.
	"GET /v1/directory/members":         {classAuth, "/v1/directory/members", "", 200},
	"GET /v1/approvals/{id}":            {classAuth, "/v1/approvals/9999", "", 404},
	"POST /v1/approvals/{id}/decisions": {classAuth, "/v1/approvals/1/decisions", `{}`, 400},
	"/mcp":                              {classExempt, "/mcp", `{}`, 401},
	// limit=0 is a 400 before anything is exported or recorded, so the AuthOff
	// audit count below is unaffected by a route that audits every success.
	"GET /v1/audit": {classPerm, "/v1/audit?limit=0", "", 400},
	// The permission audit view (issue #3253) writes nothing; limit=0 is its
	// 400 too.
	"GET /v1/audit/permissions": {classPerm, "/v1/audit/permissions?limit=0", "", 400},
	// A ticket is for a credential: AuthOff gets 400 tickets_require_auth
	// (special-cased below). Issuing one writes no audit row.
	"POST /v1/ws-tickets": {classAuth, "/v1/ws-tickets", "", 201},
	// Invites (issue #437). Chosen to change and audit nothing: an empty
	// create is a 400, the close names an invite that does not exist, and
	// preview sends no code, which is the invite_invalid 404 before
	// anything is looked up or audited. The v1 redeem makes no account
	// whatever it is sent (#713): 409 password_required, for every caller
	// and under AuthOff alike. People only: an agent gets 403 and AuthOff
	// 401 on the three authenticated routes (both special-cased below).
	// POST /v1/invites answers every authenticated caller 409
	// invite_kind_retired, before it reads the body (issues #990, #1134).
	// Member links (v2): an empty create is a 400, the list is
	// the caller's own, preview sends no code, and the joiners of an invite
	// that does not exist are a 404 for a person and for an agent alike (no
	// route refuses an agent by name: that would say which ids exist).
	"POST /v1/invites":             {classAuth, "/v1/invites", `{}`, 409},
	"GET /v1/invites":              {classAuth, "/v1/invites", "", 200},
	"DELETE /v1/invites/{id}":      {classAuth, "/v1/invites/9999", "", 404},
	"POST /v1/invites/preview":     {classExempt, "/v1/invites/preview", `{}`, 404},
	"POST /v1/invites/redeem":      {classExempt, "/v1/invites/redeem", `{}`, 409},
	"POST /v2/invites":             {classAuth, "/v2/invites", `{}`, 400},
	"GET /v2/invites":              {classAuth, "/v2/invites", "", 200},
	"POST /v2/invites/preview":     {classExempt, "/v2/invites/preview", `{}`, 404},
	"GET /v2/invites/{id}/joiners": {classAuth, "/v2/invites/9999/joiners", "", 404},
	// Member link requests (issue #2949): this fixture names no
	// link-request channel, so a request is 409 link_requests_off before
	// anything is written; the list is the caller's own; a claim of a
	// request that does not exist is 404. People only, as the other invite
	// routes (isInviteRoute).
	"POST /v2/invites/requests":            {classAuth, "/v2/invites/requests", `{}`, 409},
	"GET /v2/invites/requests":             {classAuth, "/v2/invites/requests", "", 200},
	"POST /v2/invites/requests/{id}/claim": {classAuth, "/v2/invites/requests/9999/claim", "", 404},
	// Agent scope re-approval (issue #3151): the settings read and write
	// (an empty body is a 400 before anything is read); the list is the
	// caller's own, or all for manage_members; an apply of a request that
	// does not exist is 404.
	"GET /v1/agents/settings":                   {classPerm, "/v1/agents/settings", "", 200},
	"PUT /v1/agents/settings":                   {classPerm, "/v1/agents/settings", `{}`, 400},
	"GET /v1/agents/scope-requests":             {classAuth, "/v1/agents/scope-requests", "", 200},
	"POST /v1/agents/scope-requests/{id}/apply": {classAuth, "/v1/agents/scope-requests/9999/apply", "", 404},
	// Guest entry (issue #710). The front door is open to anyone. Join as
	// guest and the guest redemption answer a bearer token, so they are 403
	// https_required to this fixture's plain HTTP from a test address before
	// anything is read; AuthOff, 403 accounts_require_auth (special-cased
	// below).
	"GET /v1/join":                  {classExempt, "/v1/join", "", 200},
	"POST /v1/join/guest":           {classExempt, "/v1/join/guest", `{}`, 403},
	"POST /v1/invites/redeem-guest": {classExempt, "/v1/invites/redeem-guest", `{}`, 403},
	// Accounts (issue #711) take a password: Create an account from the bare
	// address and from a visit are 403 for every caller before anything is
	// read, https_required to this fixture's plain HTTP and
	// accounts_require_auth under AuthOff. The operator's conversion permit
	// names a principal that does not exist: 404 not_a_guest, nothing
	// audited; AuthOff is 403 accounts_require_auth (special-cased below).
	"POST /v1/join/account":                  {classExempt, "/v1/join/account", `{}`, 403},
	"POST /v1/guest/convert":                 {classAuth, "/v1/guest/convert", `{}`, 403},
	"POST /v1/guests/{id}/conversion-permit": {classPerm, "/v1/guests/9999/conversion-permit", `{}`, 404},
	// The operator's guest routes (issue #710). A settings change with no
	// field and a bulk end with no dry_run are 400s before anything is
	// written; the per-id end names a principal that does not exist. AuthOff
	// is 403 accounts_require_auth (special-cased below).
	"GET /v1/join/settings":    {classOp, "/v1/join/settings", "", 200},
	"PUT /v1/join/settings":    {classPerm, "/v1/join/settings", `{}`, 400},
	"GET /v1/guests":           {classPerm, "/v1/guests", "", 200},
	"POST /v1/guests/{id}/end": {classPerm, "/v1/guests/9999/end", "", 404},
	"POST /v1/guests/end":      {classPerm, "/v1/guests/end", `{}`, 400},
	// The v2 redeem and the sign-in take a password (issue #707), so they
	// answer 403 before reading anything: https_required to this fixture's
	// plain HTTP from a test address, and accounts_require_auth under AuthOff.
	"POST /v2/invites/redeem": {classExempt, "/v2/invites/redeem", `{}`, 403},
	"POST /v1/login":          {classExempt, "/v1/login", `{}`, 403},
	// The password routes (issue #708) take a password too: the same 403
	// for every caller, before anything is read.
	"POST /v1/password/mine":                         {classAuth, "/v1/password/mine", `{}`, 403},
	"PUT /v1/password/mine":                          {classAuth, "/v1/password/mine", `{}`, 403},
	"POST /v1/password/reset":                        {classExempt, "/v1/password/reset", `{}`, 403},
	"GET /v1/password/recovery/codes":                {classAuth, "/v1/password/recovery/codes", "", 403},
	"POST /v1/password/recovery/codes":               {classAuth, "/v1/password/recovery/codes", "", 403},
	"POST /v1/password/recovery/codes/redeem":        {classExempt, "/v1/password/recovery/codes/redeem", `{}`, 403},
	"POST /v1/password/recovery/requests":            {classExempt, "/v1/password/recovery/requests", `{"name":"alice"}`, 403},
	"GET /v1/password/recovery/instructions":         {classExempt, "/v1/password/recovery/instructions", "", 200},
	"GET /v1/password/recovery/requests":             {classPerm, "/v1/password/recovery/requests", "", 200},
	"POST /v1/password/recovery/requests/{id}/issue": {classPerm, "/v1/password/recovery/requests/9999/issue", "", 404},
	"DELETE /v1/password/recovery/requests/{id}":     {classPerm, "/v1/password/recovery/requests/9999", "", 404},
	"PUT /v1/password/recovery/instructions":         {classPerm, "/v1/password/recovery/instructions", `{"instructions":""}`, 204},
	"POST /v1/reauth":                                {classAuth, "/v1/reauth", `{}`, 403},
	// Passkeys (issue #3084) check what a password route checks first: 403
	// https_required to this fixture's plain HTTP, for every caller, before
	// anything is read. /.well-known/webauthn is 404 to everyone, always.
	"POST /v1/passkeys/register/begin":  {classAuth, "/v1/passkeys/register/begin", "", 403},
	"POST /v1/passkeys/register/finish": {classAuth, "/v1/passkeys/register/finish", `{}`, 403},
	"GET /v1/passkeys/mine":             {classAuth, "/v1/passkeys/mine", "", 403},
	"PUT /v1/passkeys/mine/{id}":        {classAuth, "/v1/passkeys/mine/9999", `{"label":"x"}`, 403},
	"DELETE /v1/passkeys/mine/{id}":     {classAuth, "/v1/passkeys/mine/9999", "", 403},
	"GET /v1/principals/{id}/passkeys":  {classPerm, "/v1/principals/9999/passkeys", "", 403},
	"DELETE /v1/passkeys/{id}":          {classPerm, "/v1/passkeys/9999", "", 403},
	"GET /.well-known/webauthn":         {classExempt, "/.well-known/webauthn", "", 404},
	// Operator administration of invites (issue #438). Each names an invite
	// or a principal that does not exist, or sets the pause switch to the
	// value it has, so it changes and audits nothing. Like the routes above,
	// AuthOff gets 401 (special-cased below).
	"GET /v1/invites/{id}/principals":           {classPerm, "/v1/invites/9999/principals", "", 404},
	"POST /v1/invites/{id}/disable-joiners":     {classPerm, "/v1/invites/9999/disable-joiners", `{"dry_run":true}`, 404},
	"POST /v1/principals/{id}/disable-invitees": {classPerm, "/v1/principals/9999/disable-invitees", `{"dry_run":true}`, 404},
	"PUT /v1/principals/{id}/invite-permission": {classPerm, "/v1/principals/9999/invite-permission", `{"may_invite":false}`, 404},
	"PUT /v1/principals/{id}/voice-permission":  {classPerm, "/v1/principals/9999/voice-permission", `{"voice_allowed":false}`, 404},
	"PUT /v1/principals/{id}/dm-permission":     {classPerm, "/v1/principals/9999/dm-permission", `{"dm_allowed":false}`, 404},
	"GET /v1/invites/settings":                  {classOp, "/v1/invites/settings", "", 200},
	"PUT /v1/invites/settings":                  {classPerm, "/v1/invites/settings", `{"paused":false}`, 200},
	// Sign-in links (issue #493). The create names a principal that does not
	// exist, and preview and redeem send no code, which is the
	// sign_in_link_invalid 404 before anything is looked up or audited.
	// AuthOff gets 401 on the create and the close (special-cased below).
	"POST /v1/principals/{id}/sign-in-links": {classPerm, "/v1/principals/9999/sign-in-links", `{}`, 404},
	"POST /v1/sign-in-links/preview":         {classExempt, "/v1/sign-in-links/preview", `{}`, 404},
	"POST /v1/sign-in-links/redeem":          {classExempt, "/v1/sign-in-links/redeem", `{}`, 404},
	// Closing one names a link that does not exist: 404, nothing audited.
	"DELETE /v1/sign-in-links/{id}": {classPerm, "/v1/sign-in-links/9999", "", 404},
	// Problem reports (issue #446). An empty report is a 400 before anything
	// is stored or audited; the operator routes name a report that does not
	// exist. Sending one is for people: an agent gets 403 and AuthOff 401
	// (both special-cased below).
	"POST /v1/reports":     {classAuth, "/v1/reports", `{}`, 400},
	"GET /v1/reports":      {classOp, "/v1/reports", "", 200},
	"GET /v1/reports/{id}": {classOp, "/v1/reports/9999", "", 404},
	"PUT /v1/reports/{id}": {classOp, "/v1/reports/9999", `{"state":"filed","issue":"https://example.com/issues/1"}`, 404},
	// Operator administration of principals (issue #445). The hide names a
	// principal that does not exist, the bulk hide selects nobody (a 400
	// before anything is read), and the list only reads. The bulk hide, like
	// the bulk disables, needs a caller to leave out: AuthOff gets 401
	// (special-cased below).
	"POST /v1/principals/{id}/hide": {classPerm, "/v1/principals/9999/hide", "", 404},
	"POST /v1/principals/hide":      {classPerm, "/v1/principals/hide", `{"dry_run":true}`, 400},
	"GET /v1/principals":            {classPerm, "/v1/principals", "", 200},
	// Device links (issue #712): a member's own. The member gets 403
	// reauth_required (no proof on the fixture's credential), an empty
	// list, and 404 for a link that does not exist; agents and operators are
	// refused, and AuthOff is 403 accounts_require_auth (special-cased below).
	"POST /v1/sign-in-links/mine":        {classAuth, "/v1/sign-in-links/mine", `{}`, 403},
	"GET /v1/sign-in-links/mine":         {classAuth, "/v1/sign-in-links/mine", "", 200},
	"DELETE /v1/sign-in-links/mine/{id}": {classAuth, "/v1/sign-in-links/mine/9999", "", 404},
	// Account notices (issue #2042): the caller's own; a credential without notices sees none.
	"GET /v1/notices/mine":         {classAuth, "/v1/notices/mine", "", 200},
	"DELETE /v1/notices/mine/{id}": {classAuth, "/v1/notices/mine/9999", "", 404},
	// Operator sign-in and setup (issue #709) take a code or a token, so
	// every caller gets the 403 of the password routes before anything is
	// read: https_required to this fixture's plain HTTP, and
	// accounts_require_auth under AuthOff.
	"POST /v1/login/totp":   {classExempt, "/v1/login/totp", `{}`, 403},
	"POST /v1/setup/redeem": {classExempt, "/v1/setup/redeem", `{}`, 403},
	"POST /v1/totp/enroll":  {classAuth, "/v1/totp/enroll", "", 403},
	"POST /v1/totp/confirm": {classAuth, "/v1/totp/confirm", `{}`, 403},
	"POST /v1/totp/remove":  {classAuth, "/v1/totp/remove", `{}`, 403},

	// Renaming a channel (issues #727, #791): the manager class resolves the
	// id before the body, so an unknown channel is 404 and changes nothing.
	"PUT /v1/channels/{id}/name":  {classManager, "/v1/channels/9999/name", `{}`, 404},
	"PUT /v1/channels/{id}/topic": {classManager, "/v1/channels/9999/topic", `{"topic":5}`, 404},
	// The temporary-room routes (issue #3234): the room is looked up by its
	// id before the body, and the server makes no room yet.
	"DELETE /v1/temporary-rooms/{id}":           {classManager, "/v1/temporary-rooms/9999", "", 404},
	"GET /v1/temporary-rooms/{id}/messages":     {classOp, "/v1/temporary-rooms/9999/messages", "", 404},
	"PUT /v1/temporary-rooms/{id}":              {classManager, "/v1/temporary-rooms/9999", `{"capacity":4}`, 404},
	"POST /v1/channels/{lobby}/temporary-rooms": {classAuth, "/v1/channels/general/temporary-rooms", `{}`, 409},
	"POST /v1/temporary-rooms/{id}/join":        {classAuth, "/v1/temporary-rooms/9999/join", "", 404},

	// Changing a role or the owner mark (issue #790): an empty body is a 400
	// before the target is looked up.
	"PUT /v1/principals/{id}/role": {classOwner, "/v1/principals/1/role", `{}`, 400},
	// Moving an agent's sponsor (issue #3148): an empty body is a 400
	// before the target is looked up.
	"PUT /v1/principals/{id}/sponsor": {classOwner, "/v1/principals/1/sponsor", `{}`, 400},
	// Revoking everything a principal issued to others (issue #1024): an
	// unknown principal is a 404 for the owner.
	"POST /v1/principals/{id}/issued/revoke-all": {classOwner, "/v1/principals/9999/issued/revoke-all", "", 404},
	// The setup choice (issue #2675): an empty body is a 400 before the
	// store is asked, so it changes nothing.
	"PUT /v1/permissions/setup": {classOwner, "/v1/permissions/setup", `{}`, 400},
	// Chat translation (issue #2836): with no provider configured, as in
	// this fixture, every route is 404 translation_unavailable once the
	// caller is admitted.
	"POST /v2/channels/{channel}/translations": {classAuth, "/v2/channels/general/translations", `{}`, 404},
	"GET /v1/translation/preferences":          {classAuth, "/v1/translation/preferences", "", 404},
	"PUT /v1/translation/preferences":          {classAuth, "/v1/translation/preferences", `{}`, 404},
	"GET /v1/translation/settings":             {classAuth, "/v1/translation/settings", "", 404},
	"PUT /v1/translation/settings":             {classPerm, "/v1/translation/settings", `{}`, 404},
}

// isDeviceLinkRoute reports whether pattern is one of a member's own device
// link routes (issue #712), which refuse agents and operators.
func isDeviceLinkRoute(pattern string) bool {
	switch pattern {
	case "POST /v1/sign-in-links/mine", "GET /v1/sign-in-links/mine", "DELETE /v1/sign-in-links/mine/{id}":
		return true
	}
	return false
}

// isFileRoute reports whether pattern is one of the file routes (issue #23),
// which are humans-only and never anonymous.
func isFileRoute(pattern string) bool {
	return strings.Contains(pattern, "/v2/files/") || strings.HasSuffix(pattern, "/files")
}

// isInviteRoute reports whether pattern is one of the authenticated invite
// routes (issues #437 and #438); preview and redeem are exempt and not among
// them.
func isInviteRoute(pattern string) bool {
	switch pattern {
	case "POST /v1/invites", "GET /v1/invites", "DELETE /v1/invites/{id}",
		"POST /v2/invites", "GET /v2/invites",
		"POST /v2/invites/requests", "GET /v2/invites/requests", "POST /v2/invites/requests/{id}/claim",
		"GET /v1/invites/{id}/principals", "POST /v1/invites/{id}/disable-joiners",
		"POST /v1/principals/{id}/disable-invitees", "PUT /v1/principals/{id}/invite-permission",
		"GET /v1/invites/settings", "PUT /v1/invites/settings",
		// Making a sign-in link (issue #493) starts as the invite routes do.
		"POST /v1/principals/{id}/sign-in-links", "DELETE /v1/sign-in-links/{id}":
		return true
	}
	return false
}

// isGuestPolicyRoute reports whether pattern is one of issue #710's routes
// that answer accounts_require_auth with authentication off: every one but
// the front door; and issue #711's conversion permit, an operator guest
// route as they are.
func isGuestPolicyRoute(pattern string) bool {
	switch pattern {
	case "POST /v1/join/guest", "POST /v1/invites/redeem-guest", "GET /v1/join/settings", "PUT /v1/join/settings",
		"GET /v1/guests", "POST /v1/guests/{id}/end", "POST /v1/guests/end", "POST /v1/guests/{id}/conversion-permit":
		return true
	}
	return false
}

func routeMethod(pattern string) string {
	if method, _, ok := strings.Cut(pattern, " "); ok {
		return method
	}
	return http.MethodPost
}

// TestRouteTable ties the route table to the expectations above and to the mux
// registration, so a route added without an authentication decision fails.
func TestRouteTable(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)

	var got []string
	for _, rt := range f.srv.routes {
		got = append(got, rt.pattern)
		exp, ok := routeExpectations[rt.pattern]
		if !ok {
			t.Errorf("route %q has no entry in routeExpectations: decide its authentication class", rt.pattern)
			continue
		}
		want := map[routeClass]access{classExempt: accessExempt, classAuth: accessAuthenticated, classOp: accessOperator, classSelf: accessOperatorOrSelf, classOwner: accessOwner, classManager: accessChannelManager, classPerm: accessPermission}[exp.class]
		if rt.access != want {
			t.Errorf("route %q access = %d, expectation says %s", rt.pattern, rt.access, exp.class)
		}
		// A permission route's permission is pinned like its class; every
		// other route names none.
		perm, isPerm := routePermissions[rt.pattern]
		if isPerm != (exp.class == classPerm) {
			t.Errorf("route %q: class %s, but routePermissions %s it", rt.pattern, exp.class, map[bool]string{true: "names", false: "does not name"}[isPerm])
		}
		if rt.perm != perm {
			t.Errorf("route %q needs %q, expectation says %q", rt.pattern, rt.perm, perm)
		}
		if rt.previewable != routePreviewable[rt.pattern] {
			t.Errorf("route %q previewable = %t, expectation says %t", rt.pattern, rt.previewable, routePreviewable[rt.pattern])
		}
		// The agent and break-glass decisions (issue #3145) are declared on
		// every route and pinned like the class.
		var wantAgent agentPolicy
		named := 0
		if refusal, ok := routeAgentRefusals[rt.pattern]; ok {
			wantAgent = agentPolicy{kind: agentRefused, refusal: refusal}
			named++
		}
		if routeAgentManifest[rt.pattern] {
			wantAgent = agentPolicy{kind: agentManifest}
			named++
		}
		if e, ok := routeAgentRefusedElsewhere[rt.pattern]; ok {
			wantAgent = agentPolicy{kind: agentRefusedElsewhere, by: e.by, reason: e.reason}
			named++
		}
		if routeAgentAllowed[rt.pattern] {
			wantAgent = agentPolicy{kind: agentAllowed}
			named++
		}
		switch {
		case rt.agent.kind == agentUndeclared:
			t.Errorf("route %q declares no agent policy: decide allowed, manifest, refused or refused elsewhere", rt.pattern)
		case named != 1:
			t.Errorf("route %q is named in %d of the agent expectation maps, want exactly 1: no route defaults to allowed", rt.pattern, named)
		case rt.agent != wantAgent:
			t.Errorf("route %q agent policy = %+v, expectation says %+v", rt.pattern, rt.agent, wantAgent)
		}
		// Where a route says agents are refused, the refusal must be able
		// to happen there.
		switch {
		case rt.agent.kind == agentRefused && rt.access == accessExempt:
			t.Errorf("route %q is exempt, so it has no caller to refuse: agentRefused cannot apply", rt.pattern)
		case rt.agent.kind == agentRefusedElsewhere && rt.agent.by == refusedByClass:
			if rt.access != accessOperator && rt.access != accessOwner && rt.access != accessPermission {
				t.Errorf("route %q is refused by class, but its class %d admits agents", rt.pattern, rt.access)
			}
			if adminCatalogPatterns[rt.pattern] {
				t.Errorf("route %q is refused by class, but the admin door dispatches it to an agent's grant", rt.pattern)
			}
		case rt.agent.kind == agentRefusedElsewhere && rt.agent.by == refusedByGuard:
			policy, ok := selfMadeCredentialRoutes[rt.pattern]
			if !ok || policy == translationConsentOwn || rt.access != accessAuthenticated {
				t.Errorf("route %q is refused by guard, but requireDMCredential does not refuse agents on it first", rt.pattern)
			}
		case rt.agent.kind == agentRefusedElsewhere && rt.agent.by == refusedByHandler:
			if rt.access != accessAuthenticated {
				t.Errorf("route %q is refused by its handler, but its class %d decides first", rt.pattern, rt.access)
			}
		case rt.agent.kind == agentRefusedElsewhere:
			t.Errorf("route %q is refused elsewhere without saying where", rt.pattern)
		}
		switch rt.breakGlass {
		case breakGlassUndeclared:
			t.Errorf("route %q declares no break-glass policy", rt.pattern)
		case breakGlassRefused:
		default:
			t.Errorf("route %q break-glass policy = %d, want refused: no route admits break-glass before multi-community P4", rt.pattern, rt.breakGlass)
		}
		// The temporary-room decision (issue #3232) is declared on every
		// route that takes a channel, and pinned the same way.
		checkRoomPolicy(t, rt)
		// The channel-manager class no longer refuses agents itself, so
		// every route of it must be refused by the table, but for the one
		// an agent adds a same-sponsor agent on (issue #3152), whose class
		// hands an agent's own call to the handler.
		if rt.access == accessChannelManager && rt.agent.kind != agentRefused &&
			(rt.pattern != "PUT /v1/channels/{channel}/members/{principal_id}" || rt.agent.kind != agentManifest) {
			t.Errorf("channel-manager route %q must refuse agents in the table", rt.pattern)
		}
		// A route the admin door dispatches is reached by an agent's admin
		// grant: it is never declared plainly allowed.
		if adminCatalogPatterns[rt.pattern] && rt.agent.kind == agentAllowed {
			t.Errorf("route %q is in the admin catalog, so its agent policy is manifest or refused, not allowed", rt.pattern)
		}
	}
	for p := range routeAgentRefusals {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routeAgentRefusals names %q, which routeExpectations does not", p)
		}
	}
	for _, m := range []map[string]bool{routeAgentManifest, routeAgentAllowed} {
		for p := range m {
			if _, ok := routeExpectations[p]; !ok {
				t.Errorf("an agent expectation map names %q, which routeExpectations does not", p)
			}
		}
	}
	for p := range routeAgentRefusedElsewhere {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routeAgentRefusedElsewhere names %q, which routeExpectations does not", p)
		}
	}
	for p := range routeRoomPolicies {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routeRoomPolicies names %q, which routeExpectations does not", p)
		}
	}
	for p := range routeChannelByOtherID {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routeChannelByOtherID names %q, which routeExpectations does not", p)
		}
	}
	for p := range routeNoChannel {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routeNoChannel names %q, which routeExpectations does not", p)
		}
	}
	for p := range routePermissions {
		if _, ok := routeExpectations[p]; !ok {
			t.Errorf("routePermissions names %q, which routeExpectations does not", p)
		}
	}
	var want []string
	for p := range routeExpectations {
		want = append(want, p)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("route table and routeExpectations differ\ntable:\n%s\nexpectations:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// Nothing may register on the mux except through the table.
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(src), "mux.Handle"); n != 1 {
		t.Errorf("server.go has %d mux.Handle* calls, want exactly 1 (the loop over the route table)", n)
	}
	if n := strings.Count(string(src), "http.NewServeMux"); n != 1 {
		t.Errorf("server.go has %d http.NewServeMux calls, want 1", n)
	}
}

// TestRoutesRequireAuth walks the real route table under AuthRequired: every
// route not on the explicit exempt list answers 401 without a credential.
func TestRoutesRequireAuth(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	exemptList := map[string]bool{"GET /healthz": true, "POST /v1/hooks/{token}": true, "/mcp": true,
		"GET /get-conch": true, "GET /get-conch/style.css": true,
		"POST /v1/invites/preview": true, "POST /v1/invites/redeem": true, "POST /v2/invites/redeem": true,
		"POST /v2/invites/preview": true,
		"GET /v1/join":             true, "POST /v1/join/guest": true, "POST /v1/invites/redeem-guest": true, "POST /v1/join/account": true,
		"POST /v1/login": true, "POST /v1/password/reset": true, "POST /v1/password/recovery/codes/redeem": true,
		"POST /v1/password/recovery/requests": true, "GET /v1/password/recovery/instructions": true,
		"POST /v1/sign-in-links/preview": true, "POST /v1/sign-in-links/redeem": true,
		"POST /v1/login/totp": true, "POST /v1/setup/redeem": true, "GET /.well-known/webauthn": true}

	for _, rt := range f.srv.routes {
		exp, ok := routeExpectations[rt.pattern]
		if !ok {
			t.Errorf("route %q has no request in routeExpectations", rt.pattern)
			continue
		}
		t.Run(rt.pattern, func(t *testing.T) {
			rec := f.do(t, routeMethod(rt.pattern), exp.path, "", exp.body)
			if exemptList[rt.pattern] {
				if rec.Header().Get("WWW-Authenticate") == `Bearer realm="conch"` {
					t.Errorf("exempt route answered with the conch 401: %d %s", rec.Code, rec.Body)
				}
				if rec.Code != exp.allowed {
					t.Errorf("exempt route status = %d, want %d", rec.Code, exp.allowed)
				}
				return
			}
			assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
			if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="conch"` {
				t.Errorf("WWW-Authenticate = %q", got)
			}
		})
	}

	// Unmatched paths and methods are not exempt either: they fail closed.
	for _, c := range []struct{ method, path string }{
		{"GET", "/v1/nope"}, {"DELETE", "/healthz"}, {"GET", "/"}, {"GET", "/v0/../v1/whoami"},
	} {
		rec := f.do(t, c.method, c.path, "", "")
		assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
	}
}

// TestRoleMatrix sends each route as operator, member and nobody under
// AuthRequired and checks the status of each.
func TestRoleMatrix(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, rt := range f.srv.routes {
		exp := routeExpectations[rt.pattern]
		if exp.class == classExempt {
			continue
		}
		t.Run(rt.pattern, func(t *testing.T) {
			method := routeMethod(rt.pattern)
			memberWant := exp.allowed
			if exp.class == classOp || exp.class == classSelf || exp.class == classOwner || exp.class == classManager || exp.class == classPerm {
				memberWant = http.StatusForbidden
			}
			if rt.pattern == "PUT /v1/channels/{id}/name" || rt.pattern == "PUT /v1/channels/{id}/topic" || strings.HasSuffix(rt.pattern, " /v1/temporary-rooms/{id}") {
				memberWant = exp.allowed // a non-member cannot discover the channel id
			}
			// Nobody makes v1 invites (issue #1134): the route answers
			// 409 invite_kind_retired to every authenticated caller, agents
			// and operators included, before reading the body.
			inviteRetired := rt.pattern == "POST /v1/invites"
			if inviteRetired {
				memberWant = http.StatusConflict
			}
			// The approval REST routes are the human surface: an agent
			// credential is refused there and uses MCP instead (issue #79).
			agentWant := memberWant
			if rt.pattern == "PUT /v1/channels/{id}/name" || rt.pattern == "PUT /v1/channels/{id}/topic" ||
				strings.HasSuffix(rt.pattern, " /v1/temporary-rooms/{id}") || rt.pattern == "POST /v1/channels/{lobby}/temporary-rooms" ||
				rt.pattern == "POST /v1/temporary-rooms/{id}/join" {
				agentWant = http.StatusForbidden // kind is refused before channel lookup
			}
			// Agents have no avatar (issue #2596): refused before anything.
			if isAvatarRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			if rt.pattern == "GET /v1/directory/members" || strings.Contains(rt.pattern, "/v1/approvals") || strings.Contains(rt.pattern, "/voice/session") || strings.Contains(rt.pattern, "/voice/transmit") || strings.Contains(rt.pattern, "/voice/presence-state") || strings.Contains(rt.pattern, "/voice/share") || strings.Contains(rt.pattern, "/voice/camera") || strings.Contains(rt.pattern, "/voice/companion") || rt.pattern == "GET /v1/channels/{channel}/voice" || strings.Contains(rt.pattern, "/v1/voice/occupancy") || strings.Contains(rt.pattern, "/v1/voice/preferences") || isFileRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			// Runs are started by agents only (issue #266): the humans get the
			// 403 above, the agent gets as far as the session, which does not
			// exist.
			if rt.pattern == "POST /v1/sessions/{id}/runs" {
				agentWant = http.StatusNotFound
			}
			// Interventions are requested by humans only (issue #287): an
			// agent is refused before any run is looked at.
			if rt.pattern == "POST /v1/runs/{id}/interventions" {
				agentWant = http.StatusForbidden
			}
			// These routes are for people. Agents are refused before any lookup.
			if strings.HasSuffix(rt.pattern, "/read-state") || strings.Contains(rt.pattern, "/v1/notifications/") ||
				strings.Contains(rt.pattern, "/v2/notifications/") || strings.Contains(rt.pattern, "/v1/blocks") || isPushPeopleRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			if isPrivateCallRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			// The moderation routes of reactions (issue #765) administer a
			// channel: an agent is refused by the class, before any lookup.
			if exp.class == classManager && isReactionRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			// Invites are for people (issue #437), and so are problem
			// reports (issue #446) and message edits (issue #845: message
			// 9999 does not exist, so a person gets message_not_found, and an
			// agent is refused before any lookup).
			if rt.pattern == "DELETE /v2/channels/{channel}/messages/{message_id}/own" {
				agentWant = http.StatusForbidden
			}
			if (isInviteRoute(rt.pattern) && !inviteRetired) || rt.pattern == "POST /v1/reports" || rt.pattern == "POST /v1/channels" || isSelfMembershipRoute(rt.pattern) || isMessageEditRoute(rt.pattern) {
				agentWant = http.StatusForbidden
			}
			// Agent scope requests and settings (issue #3151) are refused
			// to agents by the table, before anything is read.
			if strings.HasPrefix(exp.path, "/v1/agents/") {
				agentWant = http.StatusForbidden
			}
			// So is who-can-and-why (issue #3251).
			if rt.pattern == "GET /v1/permissions/why" {
				agentWant = http.StatusForbidden
			}
			// The admin door (issue #1330): an agent with no grant is refused
			// at the door; an empty submit is malformed before any caller is
			// looked at.
			if rt.pattern == "GET /v1/admin/actions" || rt.pattern == "POST /v1/admin/actions/{approval_id}/run" {
				agentWant = http.StatusForbidden
			}
			// The per-person stream (issue #2040) is a person's own and is in
			// selfMadeCredentialRoutes: this fixture's credentials are minted
			// by "system", which the store records as made by another, so the
			// member (alice) is refused 403 own_sign_in_required before the
			// upgrade; the owner's bootstrap credential is their own, and
			// reaches the upgrade check (426). A self-made credential opening it is covered by
			// TestPersonStreamWhoMayOpen and TestSelfMadeCredentialRoutesRefuseOthers.
			var personStreamRefused bool
			if rt.pattern == "GET /v1/events/person/ws" || strings.Contains(rt.pattern, " /v1/dms") {
				// Every DM route is in selfMadeCredentialRoutes.
				agentWant, personStreamRefused = http.StatusForbidden, true
			}
			// Signing out (issue #439) succeeds for any member and revokes
			// the credential it was sent with, so it runs on a fixture of its
			// own and the other routes' callers stay signed in.
			g := f
			if rt.pattern == "DELETE /v1/credentials/current" {
				memberWant, agentWant = http.StatusNoContent, http.StatusNoContent
				g = newAuthFixture(t, AuthRequired)
			}
			// Device links (issue #712) are a member's own: an agent and an
			// operator are refused before anything is read.
			operatorWant := exp.allowed
			if isDeviceLinkRoute(rt.pattern) {
				agentWant, operatorWant = http.StatusForbidden, http.StatusForbidden
			}
			// The call routes (issue #2030) are in selfMadeCredentialRoutes
			// too: this fixture's member credential, minted by "system", is
			// refused the same way, by the one guard and before any handler.
			if personStreamRefused || isPrivateCallRoute(rt.pattern) {
				memberWant = http.StatusForbidden
			}
			// The voice preferences handler needs a self-made sign-in too.
			if exp.path == voicePreferencesPath {
				memberWant = http.StatusForbidden
			}
			// So does a person's translation consent (issue #2836); an
			// agent keeps it, so the bot still reaches the handler.
			if rt.pattern == "PUT /v1/translation/preferences" {
				memberWant = http.StatusForbidden
			}
			cases := []struct {
				who   string
				token string
				want  int
			}{
				{"unauthenticated", "", http.StatusUnauthorized},
				{"member human", g.aliceTok, memberWant},
				{"member agent", g.botTok, agentWant},
				{"operator", g.rootTok, operatorWant},
			}
			for _, c := range cases {
				rec := g.do(t, method, exp.path, c.token, exp.body)
				if rec.Code != c.want {
					t.Errorf("%s: status = %d, want %d; body %s", c.who, rec.Code, c.want, rec.Body)
				}
			}
		})
	}
}

// isAvatarRoute reports whether pattern is one of the three avatar routes
// (issue #2596).
func isAvatarRoute(pattern string) bool {
	return strings.HasSuffix(pattern, " /v1/principals/{id}/avatar")
}

// isReactionRoute reports whether pattern is one of the seven reaction routes
// (issue #765).
func isReactionRoute(pattern string) bool {
	return strings.Contains(pattern, "/v2/channels/{channel}/") && (strings.Contains(pattern, "/reactions") || strings.Contains(pattern, "/reactors"))
}

// isMessageEditRoute reports whether pattern is one of the two message edit
// routes (issue #845).
func isMessageEditRoute(pattern string) bool {
	return pattern == "PUT /v2/channels/{channel}/messages/{message_id}/body" ||
		pattern == "GET /v2/channels/{channel}/messages/{message_id}/revisions"
}

func isPrivateCallRoute(pattern string) bool {
	return strings.Contains(pattern, " /v1/calls/") || strings.HasSuffix(pattern, " /v1/dms/{conversation}/calls")
}

// TestAuthOffUnchanged runs the route table with AuthOff and no credential:
// the statuses are what the handlers gave before authentication existed, no
// route reads a credential, and no role check applies.
func TestAuthOffUnchanged(t *testing.T) {
	for _, mode := range []AuthMode{AuthOff} {
		f := newAuthFixture(t, mode)
		for _, rt := range f.srv.routes {
			exp := routeExpectations[rt.pattern]
			t.Run(fmt.Sprintf("%q/%s", mode, rt.pattern), func(t *testing.T) {
				want := exp.allowed
				if rt.pattern == "GET /v1/whoami" || rt.pattern == "DELETE /v1/credentials/current" ||
					rt.pattern == "GET /v1/credentials/mine" || rt.pattern == "DELETE /v1/credentials/mine/{id}" {
					want = http.StatusUnauthorized // no caller to report, nor a credential of its own to list or revoke
				}
				if strings.Contains(rt.pattern, "/voice/session") || strings.Contains(rt.pattern, "/voice/transmit") || strings.Contains(rt.pattern, "/voice/presence-state") || strings.Contains(rt.pattern, "/voice/share") || strings.Contains(rt.pattern, "/voice/camera") || strings.Contains(rt.pattern, "/voice/companion") || rt.pattern == "GET /v1/channels/{channel}/voice" || strings.Contains(rt.pattern, "/v1/voice/occupancy") || strings.Contains(rt.pattern, "/v1/voice/preferences") {
					want = http.StatusBadRequest // voice_requires_auth: voice is never anonymous
				}
				if rt.pattern == "PUT /v1/channels/{id}/name" || rt.pattern == "PUT /v1/channels/{id}/topic" {
					want = http.StatusBadRequest // AuthOff skips the guard and reaches body validation
				}
				if isFileRoute(rt.pattern) {
					want = http.StatusBadRequest // files_require_auth: files are never anonymous
				}
				if strings.Contains(rt.pattern, "/v1/sessions") || strings.Contains(rt.pattern, "/v1/runs") || strings.Contains(rt.pattern, "/v1/interventions") {
					want = http.StatusBadRequest // sessions_require_auth: a session, and so a run, is bound to a credential
				}
				if strings.HasSuffix(rt.pattern, "/read-state") || strings.Contains(rt.pattern, "/v1/notifications/") ||
					strings.Contains(rt.pattern, "/v2/notifications/") || strings.Contains(rt.pattern, "/v1/blocks") || isPushPeopleRoute(rt.pattern) {
					want = http.StatusBadRequest // read_state_require_auth: these routes require a signed-in person
				}
				if isReactionRoute(rt.pattern) {
					want = http.StatusBadRequest // reactions_require_auth: a reaction belongs to a principal
				}
				if isPrivateCallRoute(rt.pattern) {
					want = http.StatusBadRequest // dm_require_auth: a private call is bound to a credential
				}
				if rt.pattern == "POST /v1/ws-tickets" {
					want = http.StatusBadRequest // tickets_require_auth: a ticket is bound to a credential
				}
				if isMessageEditRoute(rt.pattern) {
					want = http.StatusBadRequest // message_edit_requires_auth: no one to be the author
				}
				if isInviteRoute(rt.pattern) || rt.pattern == "GET /v2/invites/{id}/joiners" {
					want = http.StatusUnauthorized // like whoami: no one to make or own an invite
				}
				if rt.pattern == "POST /v1/invites" {
					want = http.StatusConflict // retired for everyone, before any caller is looked at (issue #1134)
				}
				if rt.pattern == "POST /v1/reports" {
					want = http.StatusUnauthorized // like whoami: no one to say who reported
				}
				if isAvatarRoute(rt.pattern) {
					want = http.StatusUnauthorized // like whoami: no one whose picture it is
				}
				if rt.pattern == "POST /v1/principals/hide" {
					want = http.StatusUnauthorized // like the bulk disables: no caller to leave out
				}
				if strings.HasPrefix(rt.pattern, "GET /v1/admin/actions") || strings.HasPrefix(rt.pattern, "POST /v1/admin/actions") {
					want = http.StatusUnauthorized // like whoami: no one to administer as
				}
				if exp.class == classPerm && strings.Contains(rt.pattern, " /v1/password/recovery/") {
					want = http.StatusUnauthorized // recovery queue and settings require a caller
				}
				if rt.pattern == "GET /v1/temporary-rooms/{id}/messages" {
					want = http.StatusUnauthorized // no reader to name in the audit row (issue #3236)
				}
				if rt.pattern == "POST /v1/channels/{lobby}/temporary-rooms" {
					want = http.StatusBadRequest // voice_requires_auth: no one to own the room (issue #3234)
				}
				if rt.pattern == "POST /v1/temporary-rooms/{id}/join" {
					want = http.StatusBadRequest // invalid_request: no one to join (issue #3235)
				}
				if strings.HasSuffix(rt.pattern, " /v1/temporary-rooms/settings") {
					want = http.StatusUnauthorized // like whoami: no operator to read or change them (issue #3233)
				}
				if isGuestPolicyRoute(rt.pattern) {
					want = http.StatusForbidden // accounts_require_auth: no guest exists, nor anyone to admit one (design §7.4)
				}
				if rt.pattern == "DELETE /v2/channels/{channel}/messages/{message_id}/own" {
					want = http.StatusForbidden
				}
				if isDeviceLinkRoute(rt.pattern) {
					want = http.StatusForbidden // accounts_require_auth: no account to add a device to
				}
				if rt.pattern == "GET /v1/events/person/ws" || strings.Contains(rt.pattern, " /v1/dms") ||
					rt.pattern == "PUT /v1/principals/{id}/dm-permission" {
					want = http.StatusBadRequest // dm_require_auth: these routes require an authenticated person.
				}
				rec := f.do(t, routeMethod(rt.pattern), exp.path, "", exp.body)
				if rec.Code != want {
					t.Errorf("status = %d, want %d; body %s", rec.Code, want, rec.Body)
				}
				// A garbage credential is not read at all under AuthOff.
				rec = f.do(t, routeMethod(rt.pattern), exp.path, "not-a-credential", exp.body)
				if rec.Code != want {
					t.Errorf("with garbage credential: status = %d, want %d", rec.Code, want)
				}
			})
		}
		// Bootstrap writes 3 audit events (principal_created among them,
		// issue #445), alice's and bot's credentials 1 each, the fixture's
		// three member_added events, and the fixture agent's
		// manifest_created; no request may add to that (in particular no
		// access_denied). The one exception is the voice-only removal (issue
		// #850): an authorized request writes voice_participant_kicked even when
		// it removes nobody (design §3.3), and the sweep authorizes it twice,
		// once with no credential and once with a garbage one, both
		// unconstrained under AuthOff. Voice is not configured here, so
		// nothing is removed and no voice_participant_removed row follows.
		if n := len(f.audit(t)); n != 11 {
			t.Errorf("mode %q: audit events = %d, want 11", mode, n)
		}
		if n := countAction(f.audit(t), store.AuditVoiceParticipantKicked); n != 2 {
			t.Errorf("mode %q: voice_participant_kicked events = %d, want 2", mode, n)
		}
	}
}

func TestParseAuthMode(t *testing.T) {
	tests := []struct {
		in      string
		want    AuthMode
		wantErr bool
	}{
		{"off", AuthOff, false},
		{"required", AuthRequired, false},
		{"", "", true},
		{"on", "", true},
		{"Required", "", true},
		{"true", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := ParseAuthMode(tt.in)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("ParseAuthMode(%q) = %q, %v", tt.in, got, err)
			}
		})
	}
}

// An unrecognized mode that bypasses ParseAuthMode must not open the server.
func TestUnknownAuthModeFailsClosed(t *testing.T) {
	f := newAuthFixture(t, AuthMode("bogus"))
	assertErrorBody(t, f.do(t, "GET", "/v1/channels", "", ""), http.StatusUnauthorized, "unauthenticated")
}

func TestCredentialFailureModes(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()

	revoked, revokedTok := mustCredential(t, f, f.alice.ID, nil)
	if err := f.srv.store.RevokeCredential(ctx, "system", revoked.ID); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(150 * time.Millisecond)
	_, expiredTok := mustCredential(t, f, f.alice.ID, &soon)
	time.Sleep(300 * time.Millisecond)
	unknownTok := schema.CredentialTokenPrefix + strings.Repeat("A", 43)

	tests := []struct {
		name   string
		header string
		url    string
		cookie string
	}{
		{"missing header", "", "/v1/whoami", ""},
		{"wrong scheme", "Basic " + f.aliceTok, "/v1/whoami", ""},
		{"token without scheme", f.aliceTok, "/v1/whoami", ""},
		{"empty bearer", "Bearer ", "/v1/whoami", ""},
		{"malformed token", "Bearer hello", "/v1/whoami", ""},
		{"truncated token", "Bearer " + f.aliceTok[:20], "/v1/whoami", ""},
		{"padded token", "Bearer " + f.aliceTok + " x", "/v1/whoami", ""},
		{"unknown token", "Bearer " + unknownTok, "/v1/whoami", ""},
		{"expired token", "Bearer " + expiredTok, "/v1/whoami", ""},
		{"revoked token", "Bearer " + revokedTok, "/v1/whoami", ""},
		{"valid token in query only", "", "/v1/whoami?token=" + f.aliceTok + "&access_token=" + f.aliceTok, ""},
		{"valid token in cookie only", "", "/v1/whoami", "conch_token=" + f.aliceTok},
	}
	var first string
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", tt.url, nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			if tt.cookie != "" {
				req.Header.Set("Cookie", tt.cookie)
			}
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, req)
			assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
			if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="conch"` {
				t.Errorf("WWW-Authenticate = %q", got)
			}
			if first == "" {
				first = rec.Body.String()
			} else if rec.Body.String() != first {
				t.Errorf("body differs from the first failure mode:\n got %s\nwant %s", rec.Body, first)
			}
		})
	}

	// The valid token works in the header, with any scheme case.
	for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
		req := httptest.NewRequest("GET", "/v1/whoami", nil)
		req.Header.Set("Authorization", scheme+" "+f.aliceTok)
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("scheme %q: status = %d", scheme, rec.Code)
		}
	}
	if n := countAction(f.audit(t), "access_denied"); n != 0 {
		t.Errorf("401s wrote %d access_denied audit events, want 0", n)
	}
}

// TestMiddlewareNeverAnswersAuthFailed pins that the authentication
// middleware answers a dead credential on every authenticated route with
// unauthenticated, never auth_failed (#814). Several authenticated routes
// (the password change, the re-authentication, the second factor) answer
// 401 auth_failed for a wrong secret, and the browser and the CLI tell that
// from "signed out" by the code alone: the check is sound only while no
// credential failure ever carries auth_failed.
func TestMiddlewareNeverAnswersAuthFailed(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	ctx := context.Background()

	revoked, revokedTok := mustCredential(t, f, f.alice.ID, nil)
	if err := f.srv.store.RevokeCredential(ctx, "system", revoked.ID); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().Add(150 * time.Millisecond)
	_, expiredTok := mustCredential(t, f, f.alice.ID, &soon)
	// A generation bump ends every credential of the principal's, so the
	// stale one belongs to a principal of its own; it is not revoked.
	carol, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "carol")
	if err != nil {
		t.Fatal(err)
	}
	_, staleTok := mustCredential(t, f, carol.ID, nil)
	if _, err := f.srv.store.BumpAuthGeneration(ctx, "system", carol.ID, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A disabled principal's credential, likewise of a principal of its own.
	dave, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "dave")
	if err != nil {
		t.Fatal(err)
	}
	_, disabledTok := mustCredential(t, f, dave.ID, nil)
	if _, err := f.srv.store.DisablePrincipal(ctx, "system", dave.ID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	creds := []struct {
		name   string
		header string
		query  string
		ticket bool // only on a route that accepts ?ticket=
	}{
		{"no credential", "", "", false},
		{"an expired credential", "Bearer " + expiredTok, "", false},
		{"a revoked credential", "Bearer " + revokedTok, "", false},
		{"a credential of a past generation", "Bearer " + staleTok, "", false},
		{"a disabled principal's credential", "Bearer " + disabledTok, "", false},
		{"a wrong scheme", "Basic " + f.aliceTok, "", false},
		{"an empty bearer", "Bearer ", "", false},
		{"an unknown ticket", "", "ticket=" + strings.Repeat("A", 43), true},
	}
	routes := 0
	for _, rt := range f.srv.routes {
		if rt.access == accessExempt {
			continue
		}
		routes++
		exp := routeExpectations[rt.pattern]
		for _, c := range creds {
			if c.ticket && !rt.acceptsTicket {
				continue
			}
			t.Run(rt.pattern+"/"+c.name, func(t *testing.T) {
				path := exp.path
				if c.query != "" {
					sep := "?"
					if strings.Contains(path, "?") {
						sep = "&"
					}
					path += sep + c.query
				}
				req := httptest.NewRequest(routeMethod(rt.pattern), path, strings.NewReader(exp.body))
				if c.header != "" {
					req.Header.Set("Authorization", c.header)
				}
				rec := httptest.NewRecorder()
				f.srv.Handler().ServeHTTP(rec, req)
				if rec.Code == http.StatusUnauthorized && decodeBody[schema.Error](t, rec).Code == schema.ErrorCodeAuthFailed {
					t.Fatalf("%s was answered %s, the code for a wrong secret: %s", c.name, schema.ErrorCodeAuthFailed, rec.Body)
				}
				assertErrorBody(t, rec, http.StatusUnauthorized, "unauthenticated")
				if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="conch"` {
					t.Errorf("WWW-Authenticate = %q", got)
				}
			})
		}
	}
	if routes == 0 {
		t.Fatal("no authenticated route in the table")
	}
}

func mustCredential(t *testing.T, f *authFixture, principalID int64, exp *time.Time) (schema.CredentialV1, string) {
	t.Helper()
	c, tok, err := f.srv.store.CreateCredential(context.Background(), "system", principalID, "extra", exp)
	if err != nil {
		t.Fatal(err)
	}
	return c, tok
}

func countAction(events []store.AuditEvent, action string) int {
	n := 0
	for _, e := range events {
		if e.Action == action {
			n++
		}
	}
	return n
}

func TestMiddlewarePassesResolvedPrincipal(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	tests := []struct {
		name  string
		token string
		want  store.Principal
	}{
		{"operator", f.rootTok, f.root},
		{"member human", f.aliceTok, f.alice},
		{"member agent", f.botTok, f.bot},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got store.Principal
			var seen bool
			marker := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got, seen = callerFrom(r.Context())
			})
			req := httptest.NewRequest("GET", "/v1/whoami", nil)
			req.Header.Set("Authorization", "Bearer "+tt.token)
			f.srv.authMiddleware(marker).ServeHTTP(httptest.NewRecorder(), req)
			if !seen || got.ID != tt.want.ID || got.Role != tt.want.Role || got.Kind != tt.want.Kind {
				t.Errorf("principal = %+v (seen %v), want %+v", got, seen, tt.want)
			}
		})
	}
}

// A database failure while resolving a credential is a 500, never an
// authenticated request, and the downstream handler is not reached.
func TestResolveStoreFailureIs500(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	if err := f.srv.store.Close(); err != nil {
		t.Fatal(err)
	}
	reached := false
	marker := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })
	req := httptest.NewRequest("GET", "/v1/whoami", nil)
	req.Header.Set("Authorization", "Bearer "+f.aliceTok) // well-formed, so it reaches the database
	rec := httptest.NewRecorder()
	f.srv.authMiddleware(marker).ServeHTTP(rec, req)
	assertErrorBody(t, rec, http.StatusInternalServerError, "internal_error")
	if reached {
		t.Error("handler reached after a store failure")
	}
	if rec.Header().Get("WWW-Authenticate") != "" {
		t.Error("a 500 must not look like a credential rejection")
	}
}

func TestAuthorBinding(t *testing.T) {
	tests := []struct {
		name   string
		body   func(f *authFixture) string
		status int
		code   string
		author func(f *authFixture) int64
	}{
		{"absent", func(*authFixture) string { return `{"body":"hi"}` }, 201, "", func(f *authFixture) int64 { return f.alice.ID }},
		{"zero", func(*authFixture) string { return `{"author_id":0,"body":"hi"}` }, 201, "", func(f *authFixture) int64 { return f.alice.ID }},
		{"matching", func(f *authFixture) string { return fmt.Sprintf(`{"author_id":%d,"body":"hi"}`, f.alice.ID) }, 201, "", func(f *authFixture) int64 { return f.alice.ID }},
		{"mismatched", func(f *authFixture) string { return fmt.Sprintf(`{"author_id":%d,"body":"hi"}`, f.root.ID) }, 403, "author_mismatch", nil},
		{"negative", func(*authFixture) string { return `{"author_id":-1,"body":"hi"}` }, 403, "author_mismatch", nil},
	}
	for _, version := range []string{"v0", "v1"} {
		for _, tt := range tests {
			t.Run(version+"/"+tt.name, func(t *testing.T) {
				f := newAuthFixture(t, AuthRequired)
				rec := f.do(t, "POST", "/"+version+"/channels/general/messages", f.aliceTok, tt.body(f))
				if tt.code != "" {
					assertErrorBody(t, rec, tt.status, tt.code)
					msgs, err := f.srv.store.ListVisibleMessages(context.Background(), 1, store.ChannelWideOnly, 0, 10)
					if err != nil || len(msgs) != 0 {
						t.Errorf("mismatched post stored %d messages (%v)", len(msgs), err)
					}
					var denied []store.AuditEvent
					for _, e := range f.audit(t) {
						if e.Action == "access_denied" {
							denied = append(denied, e)
						}
					}
					wantSubject := "POST /" + version + "/channels/{channel}/messages"
					if len(denied) != 1 || denied[0].Actor != fmt.Sprintf("principal:%d", f.alice.ID) ||
						denied[0].Subject != wantSubject || denied[0].Detail != "author_mismatch" {
						t.Errorf("denial audit = %+v, want one event for alice on %q", denied, wantSubject)
					}
					return
				}
				if rec.Code != tt.status {
					t.Fatalf("status = %d, want %d; body %s", rec.Code, tt.status, rec.Body)
				}
				var author int64
				if version == "v0" {
					author = decodeBody[schema.PostMessageResponse](t, rec).Message.AuthorID
				} else {
					author = decodeBody[schema.PostMessageResponseV1](t, rec).Message.AuthorID
				}
				if author != tt.author(f) {
					t.Errorf("stored author = %d, want %d", author, tt.author(f))
				}
			})
		}
	}
}

// Under AuthOff the author is still taken from the body, as before.
func TestAuthorFromBodyWhenAuthOff(t *testing.T) {
	f := newAuthFixture(t, AuthOff)
	rec := f.do(t, "POST", "/v0/channels/general/messages", "", fmt.Sprintf(`{"author_id":%d,"body":"hi"}`, f.bot.ID))
	if rec.Code != 201 || decodeBody[schema.PostMessageResponse](t, rec).Message.AuthorID != f.bot.ID {
		t.Errorf("status %d body %s", rec.Code, rec.Body)
	}
	assertErrorBody(t, f.do(t, "POST", "/v0/channels/general/messages", "", `{"body":"hi"}`), 400, "invalid_request")
}

func TestWhoAmI(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	tests := []struct {
		name  string
		token string
		want  schema.WhoAmIResponseV1
	}{
		// An operator may always invite (issue #437); a member may not until
		// granted the right, and an agent never. People hold voice unless an
		// invite withheld it; an agent never does (issue #468). Each is
		// classed (issue #705); a guest's case is in guests_test.go. People
		// are told how they are authenticated (issue #708): neither has a
		// password yet, so neither has finished setting up.
		// Each is told what it holds (ADR-014 design §8.3, issue #1015):
		// every permission for an owner, the member column with alice's
		// may_invite brake applied for alice, none for an agent; and always
		// the document's revision.
		// The owner's bootstrap credential is the only self-made human
		// credential in this fixture, so it alone advertises DM access.
		{"operator", f.rootTok, schema.WhoAmIResponseV1{ID: f.root.ID, Kind: schema.PrincipalHuman, Name: "root", Role: schema.RoleOperator, ServerVersion: "v1.2.3-test", MayInvite: true, VoiceAllowed: boolPtr(true), IdentityClass: schema.IdentityOperator,
			Auth: &schema.AuthStateV1{Scope: schema.CredentialScopeFull}, Owner: true, // the bootstrap operator is the owner (issue #790)
			Permissions: schema.Permissions, PermissionsRevision: 1, Capabilities: &schema.WhoAmICapabilitiesV1{DM: true}}},
		{"member human", f.aliceTok, schema.WhoAmIResponseV1{ID: f.alice.ID, Kind: schema.PrincipalHuman, Name: "alice", Role: schema.RoleMember, ServerVersion: "v1.2.3-test", VoiceAllowed: boolPtr(true), IdentityClass: schema.IdentityMember,
			Auth:        &schema.AuthStateV1{Scope: schema.CredentialScopeFull},
			Permissions: []schema.Permission{schema.PermCreatePublicChannels, schema.PermCreatePrivateChannels, schema.PermSeeMemberDirectory, schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera}, PermissionsRevision: 1}},
		{"member agent", f.botTok, schema.WhoAmIResponseV1{ID: f.bot.ID, Kind: schema.PrincipalAgent, Name: "bot", Role: schema.RoleMember, ServerVersion: "v1.2.3-test", VoiceAllowed: boolPtr(false), IdentityClass: schema.IdentityAgent,
			PermissionsRevision: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, "GET", "/v1/whoami", tt.token, "")
			if rec.Code != 200 {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := decodeBody[schema.WhoAmIResponseV1](t, rec); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("whoami = %s, want %s", rec.Body, inviteJSON(t, tt.want))
			}
		})
	}
}

// TestVersionAgrees checks that /healthz and whoami report the one version the
// server was configured with (issue #425).
func TestVersionAgrees(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	tests := []struct {
		name, path, token string
		version           func(t *testing.T, rec *httptest.ResponseRecorder) string
	}{
		{"healthz", "/healthz", "", func(t *testing.T, rec *httptest.ResponseRecorder) string {
			return decodeBody[schema.Health](t, rec).Version
		}},
		{"whoami", "/v1/whoami", f.aliceTok, func(t *testing.T, rec *httptest.ResponseRecorder) string {
			return decodeBody[schema.WhoAmIResponseV1](t, rec).ServerVersion
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, "GET", tt.path, tt.token, "")
			if rec.Code != 200 {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := tt.version(t, rec); got != "v1.2.3-test" {
				t.Errorf("version = %q, want v1.2.3-test", got)
			}
		})
	}
}

// TestOperatorOnlyRoutesDeny checks each operator-only route actually denies a
// member with the forbidden error and records the denial, and that nothing was
// changed by the denied request.
func TestOperatorOnlyRoutesDeny(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, rt := range f.srv.routes {
		exp := routeExpectations[rt.pattern]
		if exp.class != classOp && exp.class != classSelf && exp.class != classPerm {
			continue
		}
		t.Run(rt.pattern, func(t *testing.T) {
			before := countAction(f.audit(t), "access_denied")
			rec := f.do(t, routeMethod(rt.pattern), exp.path, f.aliceTok, exp.body)
			assertErrorBody(t, rec, http.StatusForbidden, "forbidden")
			// A member's answer on a permission route is the one it got
			// before ADR-014, byte for byte (design §7.2): no permission named,
			// and the old message.
			if exp.class == classPerm {
				want := `{"code":"forbidden","message":"operator role required"}`
				if rt.pattern == "PUT /v1/join/settings" || rt.pattern == "GET /v1/audit" {
					want = `{"code":"forbidden","message":"owner required"}`
				}
				if got := strings.TrimSpace(rec.Body.String()); got != want {
					t.Errorf("a member's answer = %s, want %s", got, want)
				}
			}
			var last store.AuditEvent
			for _, e := range f.audit(t) {
				if e.Action == "access_denied" {
					last = e
				}
			}
			if countAction(f.audit(t), "access_denied") != before+1 {
				t.Fatalf("access_denied events did not grow by one")
			}
			if last.Actor != fmt.Sprintf("principal:%d", f.alice.ID) || last.Subject != rt.pattern || last.Detail != "forbidden" {
				t.Errorf("audit = %+v, want actor alice, subject %q, detail forbidden", last, rt.pattern)
			}
		})
	}
	// A denied member cannot have minted anything.
	creds, err := f.srv.store.ListCredentials(context.Background(), f.root.ID)
	if err != nil || len(creds) != 1 {
		t.Errorf("operator credentials = %d (%v), want the one bootstrap credential", len(creds), err)
	}
}

func TestManifestOperatorOrSelf(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	other, err := f.srv.store.CreatePrincipal(context.Background(), store.PrincipalAgent, "other")
	if err != nil {
		t.Fatal(err)
	}
	_, otherTok, err := f.srv.store.CreateCredential(context.Background(), "system", other.ID, "t", nil)
	if err != nil {
		t.Fatal(err)
	}
	put := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.bot.ID), f.rootTok,
		`{"display_name":"Bot","tier":"A","capabilities":[],"channels":[],"rate_limits":[]}`)
	if put.Code != 201 && put.Code != 200 {
		t.Fatalf("operator PUT manifest = %d %s", put.Code, put.Body)
	}
	path := fmt.Sprintf("/v1/principals/%d/manifest", f.bot.ID)
	tests := []struct {
		name   string
		token  string
		path   string
		status int
	}{
		{"operator reads agent's", f.rootTok, path, 200},
		{"agent reads own", f.botTok, path, 200},
		{"other agent denied", otherTok, path, 403},
		{"other agent denied unknown id", otherTok, "/v1/principals/9999/manifest", 403},
		{"human member denied", f.aliceTok, path, 403},
		{"agent cannot write own", f.botTok, path, 403},
		{"unauthenticated", "", path, 401},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			method := "GET"
			if strings.HasPrefix(tt.name, "agent cannot write") {
				method = "PUT"
			}
			rec := f.do(t, method, tt.path, tt.token, `{}`)
			if rec.Code != tt.status {
				t.Errorf("status = %d, want %d; body %s", rec.Code, tt.status, rec.Body)
			}
		})
	}
}

func TestCreatePrincipalAlwaysMember(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, body := range []string{
		`{"kind":"human","name":"carol"}`,
	} {
		rec := f.do(t, "POST", "/v0/principals", f.rootTok, body)
		if rec.Code != 201 {
			t.Fatalf("status = %d %s", rec.Code, rec.Body)
		}
		var raw map[string]map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if _, ok := raw["principal"]["role"]; ok {
			t.Error("PrincipalV0 wire shape gained a role field")
		}
		p, err := f.srv.store.PrincipalByID(context.Background(), decodeBody[schema.CreatePrincipalResponse](t, rec).Principal.ID)
		if err != nil || p.Role != store.RoleMember {
			t.Errorf("role = %q (%v), want member", p.Role, err)
		}
	}
	// A client-supplied role is an unknown field and is rejected.
	assertErrorBody(t, f.do(t, "POST", "/v0/principals", f.rootTok, `{"kind":"human","name":"dave","role":"operator"}`), 400, "invalid_request")
}

// Webhook ingest authenticates with its URL token only; an Authorization
// header on it is neither required nor interpreted.
func TestHookIngestExemptUnderRequired(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	rec := f.do(t, "POST", "/v1/hooks", f.rootTok, fmt.Sprintf(`{"channel":"general","principal":%d}`, f.bot.ID))
	if rec.Code != 201 {
		t.Fatalf("create hook = %d %s", rec.Code, rec.Body)
	}
	hook := decodeBody[schema.CreateHookResponse](t, rec).Token
	for _, bearer := range []string{"", f.aliceTok} {
		rec := f.do(t, "POST", "/v1/hooks/"+hook, bearer, `{"body":"from hook"}`)
		if rec.Code != 201 {
			t.Fatalf("ingest (bearer %v) = %d %s", bearer != "", rec.Code, rec.Body)
		}
		if got := decodeBody[schema.PostMessageResponseV1](t, rec).Message.AuthorID; got != f.bot.ID {
			t.Errorf("hook author = %d, want the hook's principal %d", got, f.bot.ID)
		}
	}
}

func TestWebSocketAuth(t *testing.T) {
	for _, version := range []string{"v0", "v1"} {
		t.Run(version, func(t *testing.T) {
			f := newAuthFixture(t, AuthRequired)
			base := wsTestServer(t, f.srv)
			url := base + "/" + version + "/ws?channel=general"
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			for _, tc := range []struct {
				name   string
				header http.Header
				url    string
			}{
				{"no credential", nil, url},
				{"bad credential", http.Header{"Authorization": {"Bearer nope"}}, url},
				{"token in query", nil, url + "&token=" + f.aliceTok},
			} {
				conn, resp, err := websocket.Dial(ctx, tc.url, &websocket.DialOptions{HTTPHeader: tc.header})
				if err == nil {
					_ = conn.CloseNow()
					t.Fatalf("%s: upgrade succeeded", tc.name)
				}
				if resp == nil || resp.StatusCode != http.StatusUnauthorized {
					t.Fatalf("%s: response = %v (%v), want 401", tc.name, resp, err)
				}
				if got := resp.Header.Get("WWW-Authenticate"); got != `Bearer realm="conch"` {
					t.Errorf("%s: WWW-Authenticate = %q", tc.name, got)
				}
				_ = resp.Body.Close()
			}

			// With a credential the upgrade succeeds and messages flow.
			conn, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{ //nolint:bodyclose // upgraded
				HTTPHeader: http.Header{"Authorization": {"Bearer " + f.aliceTok}},
			})
			if err != nil {
				t.Fatalf("authenticated dial: %v", err)
			}
			defer func() { _ = conn.CloseNow() }()
			httpBase := "http" + strings.TrimPrefix(base, "ws")
			req, _ := http.NewRequestWithContext(ctx, "POST", httpBase+"/"+version+"/channels/general/messages", strings.NewReader(`{"body":"hello"}`))
			req.Header.Set("Authorization", "Bearer "+f.aliceTok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != 201 {
				t.Fatalf("post status = %d", resp.StatusCode)
			}
			var m schema.MessageV0
			if err := wsjson.Read(ctx, conn, &m); err != nil {
				t.Fatalf("read: %v", err)
			}
			if m.Body != "hello" || m.AuthorID != f.alice.ID {
				t.Errorf("message = %+v", m)
			}
		})
	}
}

// syncBuffer collects slog output for the redaction test; slog handlers
// serialize writes, and the test reads only after requests complete.
type syncBuffer struct {
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) { return b.buf.Write(p) }

// TestNoTokenLeaks drives failures and successes and asserts no token (or any
// 20+ character piece of one) appears in logs, response bodies, response
// headers other than a create response's own body, or audit events.
func TestNoTokenLeaks(t *testing.T) {
	var logs syncBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	f := newAuthFixture(t, AuthRequired)
	unknown := schema.CredentialTokenPrefix + strings.Repeat("Z", 43)
	secrets := []string{f.rootTok, f.aliceTok, f.botTok, unknown, "tokenlike-garbage-value"}

	var responses []string
	record := func(rec *httptest.ResponseRecorder) {
		responses = append(responses, rec.Body.String())
		for k, v := range rec.Header() {
			responses = append(responses, k+": "+strings.Join(v, ","))
		}
	}
	for _, c := range []struct{ method, path, token, body string }{
		{"GET", "/v1/whoami", unknown, ""},
		{"GET", "/v1/whoami", "tokenlike-garbage-value", ""},
		{"GET", "/v1/whoami", "", ""},
		{"POST", "/v0/channels", f.aliceTok, `{"name":"x"}`},
		{"POST", "/v1/principals/1/credentials", f.aliceTok, `{"label":"x"}`},
		{"GET", "/v1/principals/1/manifest", f.botTok, ""},
		{"POST", "/v1/channels/general/messages", f.aliceTok, fmt.Sprintf(`{"author_id":%d,"body":"x"}`, f.root.ID)},
		{"GET", "/v1/whoami", f.aliceTok, ""},
		{"POST", "/v1/hooks/" + f.aliceTok, f.aliceTok, `{}`},
	} {
		record(f.do(t, c.method, c.path, c.token, c.body))
	}
	// A store failure path too.
	_ = f.srv.store.Close() // deliberately breaking the store
	record(f.do(t, "GET", "/v1/whoami", f.aliceTok, ""))

	haystacks := map[string]string{"logs": logs.buf.String(), "responses": strings.Join(responses, "\n")}
	// Audit events are covered by TestNoTokenInAuditEvents.
	for name, hay := range haystacks {
		for _, s := range secrets {
			if strings.Contains(hay, s) {
				t.Errorf("%s contain a token", name)
			}
			for i := 0; i+20 <= len(s) && len(s) > 20; i += 10 {
				if strings.Contains(hay, s[i:i+20]) {
					t.Errorf("%s contain a fragment of a token", name)
				}
			}
		}
	}
}

// TestNoTokenInAuditEvents reads the audit log after denials and failures.
func TestNoTokenInAuditEvents(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	f.do(t, "POST", "/v0/channels", f.aliceTok, `{"name":"x"}`)
	f.do(t, "POST", "/v1/channels/general/messages", f.aliceTok, fmt.Sprintf(`{"author_id":%d,"body":"x"}`, f.root.ID))
	f.do(t, "GET", "/v1/whoami", "conch_"+strings.Repeat("Q", 43), "")
	var all strings.Builder
	for _, e := range f.audit(t) {
		fmt.Fprintf(&all, "%s|%s|%s|%s\n", e.Actor, e.Action, e.Subject, e.Detail)
	}
	for _, s := range []string{f.rootTok, f.aliceTok, f.botTok, "QQQQQQQQQQ", hashOf(f.aliceTok)} {
		if strings.Contains(all.String(), s) {
			t.Errorf("audit log contains secret material %.8s...", s)
		}
	}
}

func hashOf(token string) string { return sha256Hex(token) }

// Requests that try to reach a protected handler through path or method
// tricks must all get the standard 401 under AuthRequired. This pins the
// middleware's exemption lookup to the mux's own matching.
func TestMuxEdgeCasesRequireAuth(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	for _, c := range []struct{ method, target string }{
		{"GET", "//v1/whoami"},
		{"GET", "/v1//whoami"},
		{"GET", "/v1%2Fwhoami"},
		{"GET", "/healthz/../v1/whoami"},
		{"GET", "/mcp/../v1/whoami"},
		{"GET", "/v1/whoami/"},
		{"GET", "/mcp/"},
		{"GET", "/mcp/v1/whoami"},
		{"GET", "/healthz/"},
		{"HEAD", "/v1/whoami"},
		{"OPTIONS", "/v1/channels"},
		{"POST", "/healthz"},
		{"GET", "/v1/whoami?token=anything"},
		{"GET", "/v1/whoami?access_token=anything"},
	} {
		t.Run(c.method+" "+c.target, func(t *testing.T) {
			rec := f.do(t, c.method, c.target, "", "")
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401 (body %s)", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("WWW-Authenticate"); got != `Bearer realm="conch"` {
				t.Errorf("WWW-Authenticate = %q", got)
			}
		})
	}
}

// Running without authentication is a deliberate, loud choice: the server
// says so once at startup, and says nothing of the kind when it is required —
// which is also what an unset mode means.
func TestAuthOffWarnsAtStartup(t *testing.T) {
	for _, tt := range []struct {
		mode AuthMode
		want int
	}{{AuthOff, 1}, {"", 0}, {AuthRequired, 0}} {
		logs := captureLogs(t)
		newTestServerWithConfig(t, Config{AuthMode: tt.mode})
		if got := strings.Count(logs.buf.String(), "authentication is OFF"); got != tt.want {
			t.Errorf("mode %q: warnings logged = %d, want %d", tt.mode, got, tt.want)
		}
	}
}

// A Config that never set AuthMode requires credentials (issue #92): the
// zero value must not be an open server, and neither may a mode nobody
// recognises. Only an explicit AuthOff opens it.
func TestUnsetAuthModeRequiresCredentials(t *testing.T) {
	for _, tt := range []struct {
		mode AuthMode
		want int
	}{
		{"", http.StatusUnauthorized},
		{"Off", http.StatusUnauthorized},
		{"none", http.StatusUnauthorized},
		{AuthRequired, http.StatusUnauthorized},
		{AuthOff, http.StatusOK},
	} {
		t.Run(fmt.Sprintf("%q", tt.mode), func(t *testing.T) {
			srv := newTestServerWithConfig(t, Config{AuthMode: tt.mode})
			rec := httptest.NewRecorder()
			srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/channels", nil))
			if rec.Code != tt.want {
				t.Errorf("GET /v1/channels with no credential = %d, want %d", rec.Code, tt.want)
			}
		})
	}
}

// isSelfMembershipRoute: the channel directory, self-join and leave are a
// community member's (issue #982); an agent is refused before any lookup.
func isSelfMembershipRoute(pattern string) bool {
	switch pattern {
	case "GET /v1/directory/channels", "POST /v1/channels/{channel}/join", "POST /v1/channels/{channel}/leave":
		return true
	}
	return false
}
