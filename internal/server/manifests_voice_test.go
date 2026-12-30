package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestManifestGoldenResponseVoice is the manifest echo for the voice grants
// (Permissions V2 B4b, issue #3240): an owner's PUT of the voice request
// fixture is accepted, and the PUT and GET answers both carry voice.join,
// voice_listen and voice_talk exactly as the schema fixture does, modulo the
// server-assigned timestamps. The store keeps the new values as written.
func TestManifestGoldenResponseVoice(t *testing.T) {
	srv := newTestServer(t)
	f := manifestFixture{srv: srv}
	ctx := context.Background()
	for i := 1; i <= 9; i++ {
		if _, err := srv.store.CreateChannel(ctx, fmt.Sprintf("c%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct {
		kind store.PrincipalKind
		name string
	}{{store.PrincipalHuman, "h1"}, {store.PrincipalHuman, "h2"}, {store.PrincipalAgent, "voice-helper"}} {
		if _, err := srv.store.CreatePrincipal(ctx, p.kind, p.name); err != nil {
			t.Fatal(err)
		}
	}
	reqBody, err := os.ReadFile("../../pkg/schema/testdata/put-agent-manifest-request-v1-voice.json")
	if err != nil {
		t.Fatal(err)
	}
	golden, err := os.ReadFile("../../pkg/schema/testdata/get-agent-manifest-response-v1-voice.json")
	if err != nil {
		t.Fatal(err)
	}
	normalise := func(t *testing.T, raw []byte) string {
		t.Helper()
		fixtureTimes := timestampFields.FindAll(bytes.ReplaceAll(golden, []byte(": "), []byte(":")), -1)
		i := 0
		body := timestampFields.ReplaceAllFunc(raw, func([]byte) []byte {
			defer func() { i++ }()
			return fixtureTimes[i]
		})
		var pretty bytes.Buffer
		if err := json.Indent(&pretty, body, "", "  "); err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(pretty.String())
	}

	put := f.do(t, http.MethodPut, f.manifestPath(3), string(reqBody))
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT status = %d; body = %s", put.Code, put.Body.String())
	}
	// The PUT answer is the stored manifest; with no sponsor ceiling in
	// this fixture it lists nothing suspended, so it is the GET answer's
	// bytes.
	if got, want := normalise(t, put.Body.Bytes()), strings.TrimSpace(string(golden)); got != want {
		t.Errorf("PUT response differs from fixture\n got: %s\nwant: %s", got, want)
	}
	get := f.do(t, http.MethodGet, f.manifestPath(3), "")
	if get.Code != http.StatusOK {
		t.Fatalf("GET status = %d", get.Code)
	}
	if got, want := normalise(t, get.Body.Bytes()), strings.TrimSpace(string(golden)); got != want {
		t.Errorf("GET response differs from fixture\n got: %s\nwant: %s", got, want)
	}
}

// TestAgentVoiceIsStopped holds the stop of issue #3242: on a server as New
// makes it, an agent whose manifest holds voice.join, and voice_listen and
// voice_talk on the channel it is a member of, is refused on every voice
// route with agents_no_voice, as an ungranted agent is. Agents get in when
// #3243 (taking out of voice an agent that lost it), #3244 (LiveKit marks)
// and #3245 (the clients' marks) have landed and agentVoiceReady goes, and
// only then does this test change.
func TestAgentVoiceIsStopped(t *testing.T) {
	if agentVoiceReady {
		t.Fatal("agentVoiceReady is true: #3243, #3244 and #3245 must have landed first")
	}
	patterns := voiceRoutesForAgents(t)
	f := newAuthFixture(t, AuthRequired)
	if f.srv.agentVoice {
		t.Fatal("New lets agents into voice")
	}
	ctx := context.Background()
	general, err := f.srv.store.ChannelByName(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	req := schema.PutAgentManifestRequestV1{
		DisplayName: "voice agent", Tier: schema.AgentTierC,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityVoiceJoin},
		Channels: []schema.ChannelGrant{{ChannelID: general.ID, Permissions: []schema.ChannelPermission{
			schema.ChannelPermissionRead, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk,
		}}},
	}
	stored, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.bot.ID, req)
	if err != nil {
		t.Fatalf("PutAgentManifest: %v", err)
	}
	ensureTestSponsor(t, f.srv, f.bot.ID)
	if !stored.Allows(schema.CapabilityVoiceJoin) ||
		!stored.AllowsChannel(general.ID, schema.ChannelPermissionVoiceListen) ||
		!stored.AllowsChannel(general.ID, schema.ChannelPermissionVoiceTalk) {
		t.Fatalf("stored manifest = %+v, want the voice grants kept", stored)
	}
	for _, pattern := range patterns {
		t.Run(pattern, func(t *testing.T) {
			exp, ok := routeExpectations[pattern]
			if !ok {
				t.Fatalf("route %q has no expectation", pattern)
			}
			path := exp.path
			if pattern == "GET /v1/voice/ws" {
				// The presence socket's channel is a query parameter; the
				// route table's path omits it, so it would answer 400
				// before the agent is looked at.
				path += "?channel=general"
			}
			rec := f.do(t, routeMethod(pattern), path, f.botTok, exp.body)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body = %s", rec.Code, rec.Body.String())
			}
			var e schema.Error
			if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Code == "" {
				t.Fatalf("body = %s, want a schema.Error", rec.Body.String())
			}
			if e.Code != errForbidden.Code {
				t.Errorf("code = %q, want %q", e.Code, errForbidden.Code)
			}
			if !auditHasDenial(t, f, denyAgentVoice) {
				t.Errorf("the newest access_denied row does not name %q", denyAgentVoice)
			}
		})
	}
}

// voiceRoutesForAgents is every voice route an agent's manifest decides, as
// the route table declares them, sorted: the ones agentVoiceNeeds names and
// the four that name no channel. It fails when the two disagree.
func voiceRoutesForAgents(t *testing.T) []string {
	t.Helper()
	want := []string{
		"GET /v1/voice/occupancy", "GET /v1/voice/occupancy/ws",
		"GET /v1/voice/preferences", "PUT /v1/voice/preferences",
	}
	for pattern := range agentVoiceNeeds {
		want = append(want, pattern)
	}
	sort.Strings(want)
	var got []string
	for pattern := range routeAgentManifest {
		if strings.Contains(pattern, "/voice/") || strings.HasSuffix(pattern, "/voice") {
			got = append(got, pattern)
		}
	}
	sort.Strings(got)
	if !slices.Equal(got, want) {
		t.Fatalf("the voice routes an agent's manifest decides are\n%v, and those with a need are\n%v", got, want)
	}
	return got
}

// auditHasDenial reports whether the newest access_denied row's detail
// names reason.
func auditHasDenial(t *testing.T, f *authFixture, reason string) bool {
	t.Helper()
	events := f.audit(t)
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Action == "access_denied" {
			return strings.Contains(events[i].Detail, reason)
		}
	}
	return false
}

// TestManifestVoiceGrantWriters is who may write an agent's voice grants over
// REST (issue #3241; 03-design.md §5.2 "Who grants"): writer by change, the
// answer and its code. Only an owner adds one; anybody else who may write the
// manifest is refused 409 delegation_exceeds_sponsor, naming the grant and
// nothing of the sponsor, with no approval raised; each of them removes one
// at once. Authentication off is the host.
func TestManifestVoiceGrantWriters(t *testing.T) {
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	manifest := func(ch schema.ChannelV0, join bool, perms ...schema.ChannelPermission) schema.PutAgentManifestRequestV1 {
		req := schema.PutAgentManifestRequestV1{
			DisplayName: "scout", Tier: schema.AgentTierA,
			Capabilities: []schema.Capability{schema.CapabilityMessagesRead},
			Channels: []schema.ChannelGrant{{ChannelID: ch.ID,
				Permissions: append([]schema.ChannelPermission{schema.ChannelPermissionRead}, perms...)}},
		}
		if join {
			req.Capabilities = append(req.Capabilities, schema.CapabilityVoiceJoin)
		}
		return req
	}
	type change struct {
		name     string
		was, req schema.PutAgentManifestRequestV1
		// names is the grant a refusal names; "" for a removal.
		names string
	}
	changes := func(c schema.ChannelV0) []change {
		in := fmt.Sprintf("channel %d permission ", c.ID)
		return []change{
			{"add listen", manifest(c, false), manifest(c, false, listen), in + "voice_listen"},
			{"add talk", manifest(c, true, listen), manifest(c, true, listen, talk), in + "voice_talk"},
			{"add voice.join", manifest(c, false, listen), manifest(c, true, listen), "capability voice.join"},
			{"swap", manifest(c, false, listen), manifest(c, false, talk), in + "voice_talk"},
			{"remove listen", manifest(c, true, listen, talk), manifest(c, true, talk), ""},
			{"remove talk", manifest(c, true, listen, talk), manifest(c, true, listen), ""},
			{"remove voice.join", manifest(c, true, listen, talk), manifest(c, false, listen, talk), ""},
		}
	}
	for _, w := range []struct {
		name  string
		token func(f *scopeChain) string
		adds  bool
		// never: refused every write, 403 forbidden.
		never bool
	}{
		{name: "owner", token: func(f *scopeChain) string { return f.rootTok }, adds: true},
		{name: "sponsor", token: func(f *scopeChain) string { return f.sponsorTok }},
		{name: "manage_members holder", token: func(f *scopeChain) string { return f.ritaTok }},
		{name: "AI administrator", token: func(f *scopeChain) string { return f.agentTok }, never: true},
	} {
		t.Run(w.name, func(t *testing.T) {
			f := newScopeChain(t)
			ctx := context.Background()
			for _, c := range changes(f.c) {
				if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.scout.ID, c.was); err != nil {
					t.Fatal(err)
				}
				before, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID)
				if err != nil {
					t.Fatal(err)
				}
				rec := f.put(t, w.token(f), c.req)
				after, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID)
				if err != nil {
					t.Fatal(err)
				}
				switch {
				case w.never:
					assertErrorBody(t, rec, http.StatusForbidden, errForbidden.Code)
				case c.names != "" && !w.adds:
					assertErrorBody(t, rec, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor)
					if msg := decodeBody[schema.Error](t, rec).Message; !strings.Contains(msg, "("+c.names+")") || strings.Contains(msg, "sponsor") {
						t.Errorf("%s: message %q, want it to name %q and not the sponsor", c.name, msg, c.names)
					}
				default:
					if rec.Code != http.StatusOK || !reflect.DeepEqual(after.Channels, c.req.Channels) || !reflect.DeepEqual(after.Capabilities, c.req.Capabilities) {
						t.Errorf("%s = %d %s, stored %+v; want applied", c.name, rec.Code, rec.Body, after)
					}
					continue
				}
				if !reflect.DeepEqual(after, before) {
					t.Errorf("%s: a refused write changed the manifest: %+v -> %+v", c.name, before, after)
				}
			}
			refused := 0
			for _, e := range f.audit(t) {
				if e.Action == "access_denied" && e.Subject == "PUT /v1/principals/{id}/manifest" &&
					e.Detail == "delegation_exceeds_sponsor reason=voice_owner_only" {
					refused++
				}
				if e.Action == store.AuditApprovalCreated || e.Action == schema.AuditActionAgentScopeRequested {
					t.Errorf("an approval was raised: %+v", e)
				}
			}
			want := 0
			if !w.adds && !w.never {
				want = 4 // the changes that add
			}
			if refused != want {
				t.Errorf("%d access_denied rows for the owner-only refusal, want %d: one a refused request", refused, want)
			}
		})
	}
	t.Run("host, authentication off", func(t *testing.T) {
		srv := newTestServer(t)
		ctx := context.Background()
		c, err := srv.store.CreateChannel(ctx, "c")
		if err != nil {
			t.Fatal(err)
		}
		bot, err := srv.store.CreatePrincipal(ctx, store.PrincipalAgent, "scout")
		if err != nil {
			t.Fatal(err)
		}
		f := manifestFixture{srv: srv}
		for _, ch := range changes(schema.ChannelV0{ID: c.ID}) {
			for _, req := range []schema.PutAgentManifestRequestV1{ch.was, ch.req} {
				body, err := json.Marshal(req)
				if err != nil {
					t.Fatal(err)
				}
				if rec := f.do(t, http.MethodPut, f.manifestPath(bot.ID), string(body)); rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
					t.Errorf("%s = %d %s, want applied", ch.name, rec.Code, rec.Body)
				}
			}
		}
	})
}

// TestManifestVoiceGrantSpellings: a voice grant has one spelling, so none
// gets past the rule under another name: a wildcard, a differently written
// name, a channel listed twice are no manifest at all, and a JSON key written
// in another case or twice is read as the rule reads it.
func TestManifestVoiceGrantSpellings(t *testing.T) {
	f := newScopeChain(t)
	id := f.c.ID
	body := func(caps, channels string) string {
		return `{"display_name":"scout","tier":"A","capabilities":` + caps + `,"channels":` + channels + `}`
	}
	grant := func(ch, perms string) string { return `[{"channel_id":` + ch + `,"permissions":` + perms + `}]` }
	c := fmt.Sprint(id)
	for _, tt := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"every channel", body(`[]`, grant(`"*"`, `["voice_talk"]`)), http.StatusBadRequest, "invalid_request"},
		{"channel zero", body(`[]`, grant(`0`, `["voice_talk"]`)), http.StatusBadRequest, "invalid_manifest"},
		{"every permission", body(`[]`, grant(c, `["*"]`)), http.StatusBadRequest, "invalid_manifest"},
		{"every voice permission", body(`[]`, grant(c, `["voice_*"]`)), http.StatusBadRequest, "invalid_manifest"},
		{"every capability", body(`["*"]`, `[]`), http.StatusBadRequest, "invalid_manifest"},
		{"another case", body(`["Voice.Join"]`, `[]`), http.StatusBadRequest, "invalid_manifest"},
		{"a space", body(`[]`, grant(c, `["voice_talk "]`)), http.StatusBadRequest, "invalid_manifest"},
		{"the channel twice", body(`[]`, `[{"channel_id":`+c+`,"permissions":["read"]},{"channel_id":`+c+`,"permissions":["voice_talk"]}]`), http.StatusBadRequest, "invalid_manifest"},
		{"an escaped name", body(`["voice\u002ejoin"]`, `[]`), http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor},
		{"a key in another case", `{"display_name":"scout","tier":"A","CAPABILITIES":["voice.join"]}`, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor},
		{"a key twice", `{"display_name":"scout","tier":"A","capabilities":[],"capabilities":["voice.join"]}`, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.scout.ID), f.sponsorTok, tt.body)
			assertErrorBody(t, rec, tt.status, tt.code)
			if _, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.scout.ID); !errors.Is(err, store.ErrNotFound) {
				t.Errorf("a refused write stored a manifest (%v)", err)
			}
		})
	}
}

// TestManifestVoiceGrantEndsForeignCredentials is the rule over REST: once
// the owner has given the agent voice, a credential made by an operator
// outside the channel no longer signs in, and one made by an operator in it,
// who could hold voice there, still does.
func TestManifestVoiceGrantEndsForeignCredentials(t *testing.T) {
	f := newScopeChain(t)
	if rec := f.put(t, f.rootTok, f.manifest(f.c)); rec.Code != http.StatusCreated {
		t.Fatalf("the owner's write = %d %s", rec.Code, rec.Body)
	}
	mint := func(tok string) string {
		t.Helper()
		rec := f.do(t, "POST", fmt.Sprintf("/v1/principals/%d/credentials", f.scout.ID), tok, `{"label":"x"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("mint = %d %s", rec.Code, rec.Body)
		}
		return decodeBody[schema.CreateCredentialResponseV1](t, rec).Token
	}
	inside, outside := mint(f.sponsorTok), mint(f.ritaTok)
	req := f.manifest(f.c)
	req.Channels[0].Permissions = append(req.Channels[0].Permissions, schema.ChannelPermissionVoiceListen)
	if rec := f.put(t, f.rootTok, req); rec.Code != http.StatusOK {
		t.Fatalf("the owner gives voice = %d %s", rec.Code, rec.Body)
	}
	for _, tt := range []struct {
		name, tok string
		want      int
	}{
		{"made by the sponsor, in the channel", inside, http.StatusOK},
		{"made by an operator outside it", outside, http.StatusUnauthorized},
	} {
		if rec := f.do(t, "GET", "/v1/whoami", tt.tok, ""); rec.Code != tt.want {
			t.Errorf("%s: whoami = %d %s, want %d", tt.name, rec.Code, rec.Body, tt.want)
		}
	}
}

// TestNoAdminActionWritesAManifest: the AI administrator's door has no action
// that writes a manifest, so it is no way round the owner's rule.
func TestNoAdminActionWritesAManifest(t *testing.T) {
	for pattern := range adminCatalogPatterns {
		if strings.Contains(pattern, "/manifest") || strings.Contains(pattern, "/v1/agents/") {
			t.Errorf("the door dispatches %s", pattern)
		}
	}
}
