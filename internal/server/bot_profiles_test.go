package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Server chatbots, SB2 (issue #2925; server-chatbots.md §2.1, §2.2(3), §2.5).

// botTestPersona is a persona no audit row may hold.
const botTestPersona = "Keeps the lighthouse rota; ask it who is on watch."

// botFixture is an authFixture (root the owner; alice a member; bot an
// unprofiled agent; all three in #general) plus: helper, an agent in
// #general with a manifest the server bot rules admit and a credential; op,
// a non-owner operator in no channel; a guest admitted to #general; and
// stranger, a member who shares no channel with anyone.
type botFixture struct {
	*authFixture
	general     store.Channel
	helper      store.Principal
	helperTok   string
	op          store.Principal
	opTok       string
	guestTok    string
	strangerTok string
}

func newBotFixture(t *testing.T) *botFixture {
	t.Helper()
	ctx := context.Background()
	f := &botFixture{authFixture: newAuthFixture(t, AuthRequired)}
	var err error
	if f.general, err = f.srv.store.ChannelByName(ctx, "general"); err != nil {
		t.Fatal(err)
	}
	mk := func(kind store.PrincipalKind, name string) (store.Principal, string) {
		p, err := f.srv.store.CreatePrincipal(ctx, kind, name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		return p, tok
	}
	f.helper, f.helperTok = mk(store.PrincipalAgent, "helper")
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.general.ID, f.helper.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.helper.ID, botTestManifest(f.general.ID)); err != nil {
		t.Fatal(err)
	}
	f.op, f.opTok = mk(store.PrincipalHuman, "op")
	no := false
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, f.op.ID, store.RoleOperator, &no); err != nil {
		t.Fatal(err)
	}
	_, f.strangerTok = mk(store.PrincipalHuman, "stranger")
	g, err := f.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "visitor", Origin: schema.GuestOriginAddress,
		Channels: []int64{f.general.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	f.guestTok = g.Token
	return f
}

// botTestManifest admits every server bot capability in the channels, each
// write capability limited to its cap per minute.
func botTestManifest(channelIDs ...int64) schema.PutAgentManifestRequestV1 {
	req := schema.PutAgentManifestRequestV1{
		DisplayName: "helper",
		Tier:        schema.AgentTierC,
		Capabilities: []schema.Capability{
			schema.CapabilityMessagesRead, schema.CapabilityMessagesPost,
			schema.CapabilitySessionsManage, schema.CapabilityRunsManage,
		},
		RateLimits: []schema.RateLimit{
			{Capability: schema.CapabilityMessagesPost, Max: 20, WindowSeconds: 60},
			{Capability: schema.CapabilityRunsManage, Max: 120, WindowSeconds: 60},
			{Capability: schema.CapabilitySessionsManage, Max: 30, WindowSeconds: 60},
		},
	}
	for _, id := range channelIDs {
		req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: id,
			Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}})
	}
	return req
}

func botTestProfile(enabled bool) schema.PutBotProfileRequestV1 {
	return schema.PutBotProfileRequestV1{
		Enabled:          enabled,
		Persona:          botTestPersona,
		ProviderAdapter:  schema.BotAdapterOllama,
		ProviderEndpoint: "http://127.0.0.1:11434",
		ProviderLocality: schema.BotLocalitySelfHosted,
		Model:            "llama3.1:8b",
	}
}

// profile writes helper's profile through the store, as the host.
func (f *botFixture) profile(t *testing.T, enabled bool) schema.BotProfileV1 {
	t.Helper()
	res, err := f.srv.store.PutBotProfile(context.Background(), "system", f.helper.ID, botTestProfile(enabled), f.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	return res.Profile
}

// putProfile is PUT /v1/principals/{id}/bot-profile as the owner.
func (f *botFixture) putProfile(t *testing.T, id int64, req any) *httptest.ResponseRecorder {
	t.Helper()
	return f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/bot-profile", id), f.rootTok, inviteJSON(t, req))
}

func botErrCode(rec *httptest.ResponseRecorder) string {
	var e schema.Error
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Code
}

// The route-authz matrix of the four bot routes: the owner, a holder of
// manage_members, a member, the bot itself, another agent, a guest and no
// credential at all.
func TestBotRouteAuthzMatrix(t *testing.T) {
	f := newBotFixture(t)
	f.profile(t, true)
	profilePath := fmt.Sprintf("/v1/principals/%d/bot-profile", f.helper.ID)
	botPath := fmt.Sprintf("/v1/bots/%d", f.helper.ID)
	callers := []struct {
		name, token string
	}{
		{"owner", f.rootTok},
		{"manage_members", f.opTok},
		{"member", f.aliceTok},
		{"the bot", f.helperTok},
		{"another agent", f.botTok},
		{"guest", f.guestTok},
		{"unauthenticated", ""},
	}
	type want struct {
		status int
		code   string
	}
	routes := []struct {
		method, path string
		body         string
		want         map[string]want
	}{
		{http.MethodPut, profilePath, inviteJSON(t, botTestProfile(true)), map[string]want{
			"owner": {200, ""}, "manage_members": {200, ""}, "member": {403, "forbidden"},
			"the bot": {403, schema.ErrorCodeBotRoute}, "another agent": {403, "forbidden"},
			"guest": {403, "forbidden"}, "unauthenticated": {401, "unauthenticated"},
		}},
		{http.MethodGet, profilePath, "", map[string]want{
			"owner": {200, ""}, "manage_members": {200, ""}, "member": {403, "forbidden"},
			"the bot": {403, schema.ErrorCodeBotRoute}, "another agent": {403, "forbidden"},
			"guest": {403, "forbidden"}, "unauthenticated": {401, "unauthenticated"},
		}},
		// The disclosure: whoever shares a channel with the bot. op is in no
		// channel, so it is told what an unknown id is told.
		{http.MethodGet, botPath, "", map[string]want{
			"owner": {200, ""}, "manage_members": {404, "bot_not_found"}, "member": {200, ""},
			"the bot": {403, schema.ErrorCodeBotRoute}, "another agent": {200, ""},
			"guest": {200, ""}, "unauthenticated": {401, "unauthenticated"},
		}},
		{http.MethodGet, "/v1/bots/me", "", map[string]want{
			"owner": {404, "bot_not_found"}, "manage_members": {404, "bot_not_found"}, "member": {404, "bot_not_found"},
			"the bot": {200, ""}, "another agent": {404, "bot_not_found"},
			"guest": {404, "bot_not_found"}, "unauthenticated": {401, "unauthenticated"},
		}},
		// No route deletes a profile (an unmatched request still needs a
		// credential first).
		{http.MethodDelete, profilePath, "", map[string]want{
			"owner": {405, ""}, "manage_members": {405, ""}, "member": {405, ""},
			"the bot": {405, ""}, "another agent": {405, ""}, "guest": {405, ""}, "unauthenticated": {401, "unauthenticated"},
		}},
	}
	for _, rt := range routes {
		for _, c := range callers {
			t.Run(rt.method+" "+rt.path+" "+c.name, func(t *testing.T) {
				rec := f.do(t, rt.method, rt.path, c.token, rt.body)
				w := rt.want[c.name]
				if rec.Code != w.status || (w.code != "" && botErrCode(rec) != w.code) {
					t.Fatalf("= %d %s, want %d %s", rec.Code, rec.Body, w.status, w.code)
				}
			})
		}
	}

	// A 404 of the disclosure is byte for byte the same for an id that is
	// no principal, an agent with no profile, a bot elsewhere and a
	// malformed id.
	elsewhere, err := f.srv.store.CreatePrincipal(context.Background(), store.PrincipalAgent, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.PutBotProfile(context.Background(), "system", elsewhere.ID, botTestProfile(true), f.srv.now()); err != nil {
		t.Fatal(err)
	}
	unknown := f.do(t, http.MethodGet, "/v1/bots/99999", f.aliceTok, "")
	for _, path := range []string{fmt.Sprintf("/v1/bots/%d", f.bot.ID), fmt.Sprintf("/v1/bots/%d", elsewhere.ID), "/v1/bots/x1"} {
		rec := f.do(t, http.MethodGet, path, f.aliceTok, "")
		if rec.Code != unknown.Code || !bytes.Equal(rec.Body.Bytes(), unknown.Body.Bytes()) {
			t.Errorf("%s = %d %s, want the unknown id's %d %s", path, rec.Code, rec.Body, unknown.Code, unknown.Body)
		}
	}
}

// GET /v1/bots/me answers the bot's profile and its eligible channels: a
// member there, and granted read, with the default policy before SB3.
func TestBotsMe(t *testing.T) {
	f := newBotFixture(t)
	want := f.profile(t, true)
	rec := f.do(t, http.MethodGet, "/v1/bots/me", f.helperTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("= %d %s", rec.Code, rec.Body)
	}
	got := decodeBody[schema.BotsMeResponseV1](t, rec)
	if err := got.Validate(); err != nil {
		t.Fatalf("answer is invalid: %v", err)
	}
	if got.Profile.Revision != want.Revision || got.Profile.ProviderID != want.ProviderID || got.Profile.Persona != botTestPersona {
		t.Errorf("profile %+v, want %+v", got.Profile, want)
	}
	if len(got.Channels) != 1 || got.Channels[0].ID != f.general.ID || got.Channels[0].Name != "general" || got.Channels[0].AlwaysOn || got.Channels[0].OptIn {
		t.Fatalf("channels %+v", got.Channels)
	}
}

// PUT is a full replacement: it derives provider_id, counts revisions, bumps
// disclosure_version on a disclosed change, refuses a non-agent, and audits
// changed field names, never the persona.
func TestPutBotProfileRoute(t *testing.T) {
	f := newBotFixture(t)
	path := fmt.Sprintf("/v1/principals/%d/bot-profile", f.helper.ID)
	steps := []struct {
		name        string
		req         func() schema.PutBotProfileRequestV1
		status      int
		revision    int64
		disclosures int64
	}{
		{"attach", func() schema.PutBotProfileRequestV1 { return botTestProfile(true) }, http.StatusCreated, 1, 1},
		{"replace, nothing disclosed changes", func() schema.PutBotProfileRequestV1 {
			r := botTestProfile(true)
			r.ReplyToAgents = true
			return r
		}, http.StatusOK, 2, 1},
		{"a full replacement resets what it omits", func() schema.PutBotProfileRequestV1 { return botTestProfile(true) }, http.StatusOK, 3, 1},
		{"the model changes", func() schema.PutBotProfileRequestV1 {
			r := botTestProfile(true)
			r.Model = "qwen2.5"
			return r
		}, http.StatusOK, 4, 2},
	}
	for _, st := range steps {
		rec := f.do(t, http.MethodPut, path, f.rootTok, inviteJSON(t, st.req()))
		if rec.Code != st.status {
			t.Fatalf("%s = %d %s", st.name, rec.Code, rec.Body)
		}
		got := decodeBody[schema.BotProfileV1](t, rec)
		if err := got.Validate(); err != nil {
			t.Fatalf("%s: answer invalid: %v", st.name, err)
		}
		if got.Revision != st.revision || got.DisclosureVersion != st.disclosures {
			t.Errorf("%s: revision %d disclosure %d, want %d %d", st.name, got.Revision, got.DisclosureVersion, st.revision, st.disclosures)
		}
		if got.ProviderID != schema.BotProviderID(got.ProviderAdapter, got.ProviderLocality, got.ProviderEndpoint) {
			t.Errorf("%s: provider_id %q not derived", st.name, got.ProviderID)
		}
	}

	refusals := []struct {
		name   string
		id     int64
		body   string
		status int
		code   string
	}{
		{"a person", f.alice.ID, inviteJSON(t, botTestProfile(true)), http.StatusConflict, "principal_not_agent"},
		{"an unknown principal", 99999, inviteJSON(t, botTestProfile(true)), http.StatusNotFound, "principal_not_found"},
		{"no enabled", f.helper.ID, `{"provider_adapter":"ollama","provider_endpoint":"http://127.0.0.1/","provider_locality":"self_hosted","model":"m"}`, http.StatusBadRequest, "invalid_request"},
		{"a key in the endpoint", f.helper.ID, `{"enabled":true,"provider_adapter":"ollama","provider_endpoint":"http://127.0.0.1/?key=secret","provider_locality":"self_hosted","model":"m"}`, http.StatusBadRequest, "invalid_request"},
		{"server fields are not the caller's", f.helper.ID, `{"enabled":true,"provider_adapter":"ollama","provider_endpoint":"http://127.0.0.1/","provider_locality":"self_hosted","model":"m","revision":99}`, http.StatusOK, ""},
	}
	for _, rf := range refusals {
		rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/bot-profile", rf.id), f.rootTok, rf.body)
		if rec.Code != rf.status || (rf.code != "" && botErrCode(rec) != rf.code) {
			t.Errorf("%s = %d %s, want %d %s", rf.name, rec.Code, rec.Body, rf.status, rf.code)
		}
		if strings.Contains(rec.Body.String(), "secret") {
			t.Errorf("%s: the answer echoes the endpoint's query", rf.name)
		}
		if rf.status == http.StatusOK {
			if got := decodeBody[schema.BotProfileV1](t, rec); got.Revision != 5 {
				t.Errorf("%s: revision %d, want the server's 5", rf.name, got.Revision)
			}
		}
	}

	var created, replaced int
	for _, e := range f.audit(t) {
		if strings.Contains(e.Detail, botTestPersona) || strings.Contains(e.Detail, "secret") {
			t.Errorf("audit row %s holds request text: %q", e.Action, e.Detail)
		}
		switch e.Action {
		case schema.AuditActionBotProfileCreated:
			created++
			if !strings.Contains(e.Detail, "persona") || e.Actor != fmt.Sprintf("principal:%d", f.root.ID) {
				t.Errorf("created row %+v", e)
			}
		case schema.AuditActionBotProfileReplaced:
			replaced++
		}
	}
	if created != 1 || replaced != 4 {
		t.Errorf("audit rows created %d replaced %d, want 1 and 4", created, replaced)
	}
}

// Joint validation in both write orders, through the routes: a manifest
// that breaks the server bot rules refuses the profile written after it, and
// a profiled bot's manifest write that breaks them is refused, storing
// nothing. Both answer 400 bot_manifest_policy.
func TestBotManifestPolicyBothWriteOrders(t *testing.T) {
	type edit func(*schema.PutAgentManifestRequestV1)
	setLimit := func(c schema.Capability, maxUses, window int) edit {
		return func(r *schema.PutAgentManifestRequestV1) {
			for i := range r.RateLimits {
				if r.RateLimits[i].Capability == c {
					r.RateLimits[i].Max, r.RateLimits[i].WindowSeconds = maxUses, window
				}
			}
		}
	}
	tests := []struct {
		name string
		edit edit
	}{
		{"loosened limit", setLimit(schema.CapabilityMessagesPost, 21, 60)},
		{"dropped limit", func(r *schema.PutAgentManifestRequestV1) { r.RateLimits = r.RateLimits[1:] }},
		{"1 s window", setLimit(schema.CapabilityMessagesPost, 1, 1)},
		{"3600 s window", setLimit(schema.CapabilitySessionsManage, 30, 3600)},
		{"manifest replacement without limits", func(r *schema.PutAgentManifestRequestV1) {
			*r = schema.PutAgentManifestRequestV1{DisplayName: r.DisplayName, Tier: r.Tier, Capabilities: r.Capabilities, Channels: r.Channels}
		}},
		{"a forbidden capability", func(r *schema.PutAgentManifestRequestV1) {
			r.Capabilities = append(r.Capabilities, schema.CapabilityFilesUpload)
		}},
		{"a forbidden grant", func(r *schema.PutAgentManifestRequestV1) {
			r.Channels[0].Permissions = append(r.Channels[0].Permissions, schema.ChannelPermissionWhisperAgent)
		}},
	}
	manifestPath := func(f *botFixture) string { return fmt.Sprintf("/v1/principals/%d/manifest", f.helper.ID) }
	for _, tt := range tests {
		t.Run("manifest first: "+tt.name, func(t *testing.T) {
			f := newBotFixture(t)
			m := botTestManifest(f.general.ID)
			tt.edit(&m)
			if rec := f.do(t, http.MethodPut, manifestPath(f), f.rootTok, inviteJSON(t, m)); rec.Code != http.StatusOK {
				t.Fatalf("an unprofiled agent's manifest = %d %s", rec.Code, rec.Body)
			}
			rec := f.putProfile(t, f.helper.ID, botTestProfile(true))
			if rec.Code != http.StatusBadRequest || botErrCode(rec) != schema.ErrorCodeBotManifestPolicy {
				t.Fatalf("profile = %d %s, want 400 bot_manifest_policy", rec.Code, rec.Body)
			}
			if st, err := f.srv.store.BotStatus(context.Background(), f.helper.ID); err != nil || st.Profiled {
				t.Fatalf("the refused profile was stored: %+v %v", st, err)
			}
		})
		t.Run("profile first: "+tt.name, func(t *testing.T) {
			f := newBotFixture(t)
			if rec := f.putProfile(t, f.helper.ID, botTestProfile(true)); rec.Code != http.StatusCreated {
				t.Fatalf("profile = %d %s", rec.Code, rec.Body)
			}
			before, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.helper.ID)
			if err != nil {
				t.Fatal(err)
			}
			m := botTestManifest(f.general.ID)
			tt.edit(&m)
			rec := f.do(t, http.MethodPut, manifestPath(f), f.rootTok, inviteJSON(t, m))
			if rec.Code != http.StatusBadRequest || botErrCode(rec) != schema.ErrorCodeBotManifestPolicy {
				t.Fatalf("manifest = %d %s, want 400 bot_manifest_policy", rec.Code, rec.Body)
			}
			after, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.helper.ID)
			if err != nil || !after.UpdatedAt.Time().Equal(before.UpdatedAt.Time()) {
				t.Fatalf("the refused manifest was stored: %v", err)
			}
		})
	}
	t.Run("a compliant manifest after the profile", func(t *testing.T) {
		f := newBotFixture(t)
		f.profile(t, true)
		m := botTestManifest(f.general.ID)
		m.RateLimits[0].Max = 5
		if rec := f.do(t, http.MethodPut, manifestPath(f), f.rootTok, inviteJSON(t, m)); rec.Code != http.StatusOK {
			t.Fatalf("a tighter manifest = %d %s", rec.Code, rec.Body)
		}
	})
}

// Deny-all, walking the registries: with SB2 alone a profiled bot is
// refused on every registered route but GET /v1/bots/me, and on every
// registered MCP tool, with bot_route, audited; a disabled one on all of
// them, GET /v1/bots/me included, with bot_disabled.
func TestBotDenyAllWalksTheRegistries(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
		code    string
	}{
		{"enabled", true, schema.ErrorCodeBotRoute},
		{"disabled", false, schema.ErrorCodeBotDisabled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotFixture(t)
			f.profile(t, tt.enabled)
			walked := 0
			for _, rt := range f.srv.routes {
				if rt.access == accessExempt {
					// No credential is read there (the MCP tools are walked
					// below; hook ingest has its own test).
					continue
				}
				exp, ok := routeExpectations[rt.pattern]
				if !ok {
					t.Fatalf("%s has no routeExpectations entry", rt.pattern)
				}
				walked++
				rec := f.do(t, routeMethod(rt.pattern), exp.path, f.helperTok, exp.body)
				if botAllowedRoutes[rt.pattern] && tt.enabled {
					if rec.Code != http.StatusOK {
						t.Errorf("%s = %d %s, want 200", rt.pattern, rec.Code, rec.Body)
					}
					continue
				}
				if rec.Code != http.StatusForbidden || botErrCode(rec) != tt.code {
					t.Errorf("%s = %d %s, want 403 %s", rt.pattern, rec.Code, rec.Body, tt.code)
				}
			}
			if walked < 100 {
				t.Fatalf("walked only %d routes", walked)
			}
			denied := map[string]bool{}
			for _, e := range f.audit(t) {
				if e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", f.helper.ID) && strings.Contains(e.Detail, "reason="+tt.code) {
					denied[e.Subject] = true
				}
			}
			for _, rt := range f.srv.routes {
				open := rt.access == accessExempt || (botAllowedRoutes[rt.pattern] && tt.enabled)
				if !open && !denied[rt.pattern] {
					t.Errorf("%s: the refusal was not audited", rt.pattern)
				}
			}

			// The MCP tools, as registered: tools/list is not a tool, and
			// answers; every tool it lists refuses at its guard.
			var listed struct {
				Result struct {
					Tools []struct {
						Name string `json:"name"`
					} `json:"tools"`
				} `json:"result"`
			}
			if err := json.Unmarshal(mcpRPC(t, f.srv, f.helperTok, "tools/list", nil), &listed); err != nil {
				t.Fatal(err)
			}
			if len(listed.Result.Tools) != len(schema.MCPToolCapabilities()) {
				t.Fatalf("tools/list lists %d tools, the capability table %d", len(listed.Result.Tools), len(schema.MCPToolCapabilities()))
			}
			identity := mcpIdentity{principalID: f.helper.ID}
			for _, tool := range listed.Result.Tools {
				scope, serr := f.srv.newAgentScope(context.Background(), identity, tool.Name)
				if scope != nil || serr == nil || serr.Code != tt.code {
					t.Errorf("tool %s: scope %v, refusal %+v, want %s", tool.Name, scope != nil, serr, tt.code)
				}
			}
			// And one call end to end, through the SDK.
			out, err := mcpCallOutcome(f.srv, f.helperTok, "read_channel", map[string]any{"channel": "general"})
			if err != nil {
				t.Fatal(err)
			}
			if out.result() != tt.code {
				t.Fatalf("read_channel over /mcp = %s, want %s", out.result(), tt.code)
			}
		})
	}
}

// Hook ingest as a profiled principal answers hook_not_found, checked before
// the 429 and body-validation branches, for a hook made before the profile;
// and the store refuses the insert itself, the second check.
func TestBotHookIngest(t *testing.T) {
	f := newBotFixture(t)
	ctx := context.Background()
	const token = "hook-token-for-the-bot-0123456789abcdef"
	if _, err := f.srv.store.CreateHook(ctx, "system", token, f.general.ID, f.helper.ID); err != nil {
		t.Fatal(err)
	}
	ingest := func(contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/hooks/"+token, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, req)
		return rec
	}
	unknown := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/hooks/no-such-token", strings.NewReader(`{"body":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, req)
		return rec
	}()

	// Before the profile the hook works, up to the agent's limit: 20 posts a
	// minute, then 429; and an invalid body is 400.
	for i := range 20 {
		if rec := ingest("text/plain", fmt.Sprintf("post %d", i)); rec.Code != http.StatusCreated {
			t.Fatalf("post %d before the profile = %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := ingest("text/plain", "over"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("over the limit before the profile = %d %s, want 429", rec.Code, rec.Body)
	}
	if rec := ingest("application/json", `{"nope":`); rec.Code != http.StatusTooManyRequests && rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid body before the profile = %d %s", rec.Code, rec.Body)
	}

	f.profile(t, true)
	count, err := f.srv.store.CountMessages(ctx, f.general.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, contentType, body string
	}{
		{"over the limit", "text/plain", "over"},
		{"an invalid body", "application/json", `{"nope":`},
		{"a valid body", "application/json", `{"body":"hello"}`},
	} {
		rec := ingest(tt.contentType, tt.body)
		if rec.Code != unknown.Code || !bytes.Equal(rec.Body.Bytes(), unknown.Body.Bytes()) {
			t.Errorf("%s as a profiled bot = %d %s, want the unknown token's %d %s", tt.name, rec.Code, rec.Body, unknown.Code, unknown.Body)
		}
	}
	if after, _ := f.srv.store.CountMessages(ctx, f.general.ID); after != count {
		t.Fatalf("messages %d -> %d: a refused hook post was stored", count, after)
	}

	// The second check: the route's first one passed (the profile was
	// written between it and the insert), and the insert refuses.
	if _, err := f.srv.store.InsertMessageV1(ctx, f.general.ID, f.helper.ID, "raced", nil, store.PostingWebhook); !errors.Is(err, store.ErrHookBotProfiled) {
		t.Fatalf("insert = %v, want ErrHookBotProfiled", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/hooks/"+token, strings.NewReader("raced"))
	req.SetPathValue("channel", "general")
	if _, ok := f.srv.storeAndBroadcastMessage(rec, req, f.helper.ID, "raced", nil, store.PostingWebhook); ok || rec.Code != unknown.Code ||
		!bytes.Equal(rec.Body.Bytes(), unknown.Body.Bytes()) {
		t.Fatalf("the insert's refusal = %d %s, want the unknown token's", rec.Code, rec.Body)
	}
}

// dialBot opens a socket as token and fails the test if it is refused.
func dialBot(t *testing.T, url, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("dial %s: %v", url, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// waitClosed reads conn until the server closes it, failing after a few
// seconds.
func waitClosed(t *testing.T, name string, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := conn.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatalf("%s socket still open after the profile write", name)
			}
			return
		}
	}
}

// Attaching a profile, and disabling, drop every socket the principal holds
// (v0, v1, v2, events) within the request: when the PUT answers, the hub
// holds none of them, and each client sees its socket close.
func TestBotProfileWriteDropsSockets(t *testing.T) {
	for _, tt := range []struct {
		name    string
		enabled bool
	}{
		{"attach", true},
		{"disable", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newBotFixture(t)
			base := wsTestServer(t, f.srv)
			socks := map[string]*websocket.Conn{
				"v0":     dialBot(t, base+"/v0/ws?channel=general", f.helperTok),
				"v1":     dialBot(t, base+"/v1/ws?channel=general", f.helperTok),
				"v2":     dialBot(t, base+"/v2/ws?channel=general", f.helperTok),
				"events": dialBot(t, base+"/v1/events/ws?channel=general", f.helperTok),
			}
			before := f.srv.bots.snapshot()
			rec := f.putProfile(t, f.helper.ID, botTestProfile(tt.enabled))
			if rec.Code != http.StatusCreated {
				t.Fatalf("PUT = %d %s", rec.Code, rec.Body)
			}
			// Within the request: nothing is left to drop.
			if n := f.srv.hub.DropPrincipalAll(f.helper.ID); n != 0 {
				t.Fatalf("%d message subscriptions outlived the request", n)
			}
			if f.srv.bots.current(before) {
				t.Fatal("a stamp taken before the write still holds after it")
			}
			for name, conn := range socks {
				waitClosed(t, name, conn)
			}
			// And a reconnect is refused.
			want := schema.ErrorCodeBotRoute
			if !tt.enabled {
				want = schema.ErrorCodeBotDisabled
			}
			if rec := f.do(t, http.MethodGet, "/v2/ws?channel=general", f.helperTok, ""); rec.Code != http.StatusForbidden || botErrCode(rec) != want {
				t.Fatalf("reconnect = %d %s, want 403 %s", rec.Code, rec.Body, want)
			}
		})
	}
}

// Every socket kind checks the profile after its hub subscription is
// registered: an upgrade that passed the route's check before a profile was
// attached is refused at admission, and leaves no subscription behind.
func TestBotSocketAdmissionAfterSubscribe(t *testing.T) {
	f := newBotFixture(t)
	f.profile(t, true)
	credID := func() int64 {
		creds, err := f.srv.store.ListCredentials(context.Background(), f.helper.ID)
		if err != nil || len(creds) == 0 {
			t.Fatalf("ListCredentials: %v", err)
		}
		return creds[0].ID
	}()
	for _, tt := range []struct {
		name    string
		path    string
		handler http.HandlerFunc
	}{
		{"v0", "/v0/ws?channel=general", f.srv.handleWS},
		{"v1", "/v1/ws?channel=general", f.srv.handleWSV1},
		{"v2", "/v2/ws?channel=general", f.srv.handleWSV2},
		{"events", "/v1/events/ws?channel=general", f.srv.handleEventsWS},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// The handler alone, past the route's gate, as a request that
			// was let through before the profile was written.
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			req = req.WithContext(withCredentialID(withCaller(req.Context(), f.helper), credID))
			rec := httptest.NewRecorder()
			tt.handler(rec, req)
			if rec.Code != http.StatusForbidden || botErrCode(rec) != schema.ErrorCodeBotRoute {
				t.Fatalf("= %d %s, want 403 bot_route", rec.Code, rec.Body)
			}
			if n := f.srv.hub.DropPrincipalAll(f.helper.ID); n != 0 {
				t.Fatalf("the refused socket left %d subscriptions", n)
			}
		})
	}
}

// A profiled bot's session fields come from the server and its profile, and
// a disabled bot gets none: the shared create path behind REST and MCP.
func TestBotSessionFieldsFromTheServer(t *testing.T) {
	f := newBotFixture(t)
	creds, err := f.srv.store.ListCredentials(context.Background(), f.helper.ID)
	if err != nil || len(creds) == 0 {
		t.Fatalf("ListCredentials: %v", err)
	}
	call := sessionCall{caller: f.helper, credentialID: creds[0].ID, actor: fmt.Sprintf("principal:%d", f.helper.ID),
		reader: store.Reader{PrincipalID: f.helper.ID, Scoped: true}}
	asked := schema.CreateSessionRequestV1{Client: "my-client", Runtime: "my-runtime", Model: "my-model", Host: "my-host.local"}

	f.profile(t, true)
	doc, cerr := f.srv.createSession(context.Background(), call, asked)
	if cerr != nil {
		t.Fatalf("createSession: %+v", cerr)
	}
	if doc.Client != store.BotSessionClient || doc.Runtime != string(schema.BotAdapterOllama) || doc.Model != "llama3.1:8b" || doc.Host != "" {
		t.Fatalf("session %q %q %q %q, want the server's", doc.Client, doc.Runtime, doc.Model, doc.Host)
	}

	f.profile(t, false)
	if _, cerr := f.srv.createSession(context.Background(), call, asked); cerr == nil || cerr.status != http.StatusForbidden || cerr.err.Code != schema.ErrorCodeBotDisabled {
		t.Fatalf("a disabled bot's session = %+v, want 403 bot_disabled", cerr)
	}
}

func TestBotGateGeneration(t *testing.T) {
	tests := []struct {
		name string
		run  func(g *botGate) bool // whether the stamp is current at the end
	}{
		{"no change", func(g *botGate) bool { return g.current(g.snapshot()) }},
		{"a stamp from before a change", func(g *botGate) bool {
			st := g.snapshot()
			g.begin()()
			return g.current(st)
		}},
		{"a stamp taken during a change", func(g *botGate) bool {
			end := g.begin()
			st := g.snapshot()
			end()
			return g.current(st)
		}},
		{"a stable stamp, then a change begins", func(g *botGate) bool {
			st := g.snapshot()
			defer g.begin()()
			return g.current(st)
		}},
		{"overlapping changes", func(g *botGate) bool {
			a := g.begin()
			b := g.begin()
			a()
			st := g.snapshot()
			b()
			return g.current(st)
		}},
		{"a stamp after both overlapping changes end", func(g *botGate) bool {
			a := g.begin()
			b := g.begin()
			b()
			a()
			return g.current(g.snapshot())
		}},
		{"ending twice counts once", func(g *botGate) bool {
			end := g.begin()
			end()
			end()
			return g.current(g.snapshot())
		}},
	}
	want := map[string]bool{"no change": true, "a stamp after both overlapping changes end": true, "ending twice counts once": true}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var g botGate
			if got := tt.run(&g); got != want[tt.name] {
				t.Fatalf("current = %v, want %v", got, want[tt.name])
			}
		})
	}
}
