package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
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

// TestAgentVoiceGrantsStillRefused holds B4b to "no behaviour": an agent
// whose manifest holds voice.join, and voice_listen and voice_talk on the
// channel it is a member of, is still refused on every voice route with
// agents_no_voice, as an ungranted agent is, until the routes take the
// agent branch (#3241, #3242). The routes are exactly those the route
// table records as refusing agents with agents_no_voice.
func TestAgentVoiceGrantsStillRefused(t *testing.T) {
	var patterns []string
	for pattern, r := range routeAgentRefusedElsewhere {
		if r.reason == denyAgentVoice {
			patterns = append(patterns, pattern)
		}
	}
	sort.Strings(patterns)
	if len(patterns) == 0 {
		t.Fatal("the route table records no route refusing agents with agents_no_voice")
	}
	f := newAuthFixture(t, AuthRequired)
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
