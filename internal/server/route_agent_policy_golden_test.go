package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// routeAgentGoldenPath is the recorded answer of every route to the three
// callers of TestRouteAgentPolicyGolden. It was generated on main before the
// route table declared an agent policy (issue #3145), so the test proves the
// declaration changed nothing. Regenerate it only for a change that means to
// change an answer: CONCH_UPDATE_AGENT_GOLDEN=1 go test -run
// TestRouteAgentPolicyGolden ./internal/server.
var routeAgentGoldenPath = filepath.Join("testdata", "route-agent-policy-golden.json")

// routeAnswer is what one caller got from one route: the status, the error
// code and message when the body is a schema.Error, and every access_denied
// audit row the request wrote (subject and detail).
type routeAnswer struct {
	Status  int      `json:"status"`
	Code    string   `json:"code,omitempty"`
	Message string   `json:"message,omitempty"`
	Denied  []string `json:"denied,omitempty"`
}

// routeAnswers is one route's three answers.
type routeAnswers struct {
	// AgentNoManifest is an agent in "general" with no manifest.
	AgentNoManifest routeAnswer `json:"agent_no_manifest"`
	// AgentManifest is the fixture agent: every capability (the member-like
	// ones included), and read and post in "general", which it belongs to.
	AgentManifest routeAnswer `json:"agent_manifest"`
	// Human is alice, a human member of "general".
	Human routeAnswer `json:"human"`
}

// TestRouteAgentPolicyGolden calls every route of the table, each on a fresh
// fixture, as an agent without a manifest, as an agent with a broad manifest
// in a channel it belongs to, and as a human member, and compares the answers
// with the recorded ones (issue #3145). The agent-without-manifest call comes
// first, so nothing an earlier caller did on the route changes its answer.
func TestRouteAgentPolicyGolden(t *testing.T) {
	patterns := make([]string, 0, len(routeExpectations))
	for p := range routeExpectations {
		patterns = append(patterns, p)
	}
	sort.Strings(patterns)

	got := make(map[string]routeAnswers, len(patterns))
	for _, pattern := range patterns {
		exp := routeExpectations[pattern]
		f := newAuthFixture(t, AuthRequired)
		ctx := context.Background()
		bare, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalAgent, "bare")
		if err != nil {
			t.Fatalf("CreatePrincipal bare: %v", err)
		}
		_, bareTok, err := f.srv.store.CreateCredential(ctx, "system", bare.ID, "test", nil)
		if err != nil {
			t.Fatalf("CreateCredential bare: %v", err)
		}
		general, err := f.srv.store.ChannelByName(ctx, "general")
		if err != nil {
			t.Fatalf("ChannelByName: %v", err)
		}
		if _, err := f.srv.store.AddChannelMember(ctx, "system", general.ID, bare.ID, 0); err != nil {
			t.Fatalf("AddChannelMember bare: %v", err)
		}
		// The fixture agent holds every capability here, the member-like
		// ones of issue #3152 included, so the golden records what the
		// manifest grants on their routes.
		setAgentManifest(t, f.srv, f.bot.ID, schema.Capabilities(), general.ID)
		call := func(token string) routeAnswer {
			before := len(f.audit(t))
			rec := f.do(t, routeMethod(pattern), exp.path, token, exp.body)
			a := routeAnswer{Status: rec.Code}
			var e schema.Error
			if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") &&
				json.Unmarshal(rec.Body.Bytes(), &e) == nil {
				a.Code, a.Message = e.Code, e.Message
			}
			// ListAuditEvents is oldest first: the rows after before are
			// this request's.
			for _, ev := range f.audit(t)[before:] {
				if ev.Action == "access_denied" {
					a.Denied = append(a.Denied, ev.Subject+" "+ev.Detail)
				}
			}
			return a
		}
		got[pattern] = routeAnswers{
			AgentNoManifest: call(bareTok),
			AgentManifest:   call(f.botTok),
			Human:           call(f.aliceTok),
		}
	}

	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if os.Getenv("CONCH_UPDATE_AGENT_GOLDEN") == "1" {
		if err := os.WriteFile(routeAgentGoldenPath, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(routeAgentGoldenPath) // #nosec G304 -- a fixed testdata path
	if err != nil {
		t.Fatalf("read %s: %v", routeAgentGoldenPath, err)
	}
	if bytes.Equal(encoded, want) {
		return
	}
	var recorded map[string]routeAnswers
	if err := json.Unmarshal(want, &recorded); err != nil {
		t.Fatalf("decode %s: %v", routeAgentGoldenPath, err)
	}
	for _, pattern := range patterns {
		w, ok := recorded[pattern]
		if !ok {
			t.Errorf("route %q has no recorded answers in %s", pattern, routeAgentGoldenPath)
			continue
		}
		g := got[pattern]
		for _, c := range []struct {
			who       string
			got, want routeAnswer
		}{
			{"agent without manifest", g.AgentNoManifest, w.AgentNoManifest},
			{"agent with manifest", g.AgentManifest, w.AgentManifest},
			{"human member", g.Human, w.Human},
		} {
			gj, _ := json.Marshal(c.got)
			wj, _ := json.Marshal(c.want)
			if !bytes.Equal(gj, wj) {
				t.Errorf("route %q, %s: got %s, recorded %s", pattern, c.who, gj, wj)
			}
		}
	}
	for pattern := range recorded {
		if _, ok := got[pattern]; !ok {
			t.Errorf("%s records route %q, which the table does not have", routeAgentGoldenPath, pattern)
		}
	}
}

// goldenBlindSpots are the routes declared agentRefusedElsewhere whose
// handler refusal the golden requests never reach: the password,
// recovery-code, reauth, TOTP and own-passkey routes answer https_required first (the
// test server is plain HTTP), and the voice socket answers 400 to a request
// without its version and channel. Their declarations are pinned by
// TestRouteTable alone until a later PR lets the golden pass the HTTPS gate
// and send the socket a valid request.
var goldenBlindSpots = map[string]bool{
	"POST /v1/password/mine":            true,
	"PUT /v1/password/mine":             true,
	"GET /v1/password/recovery/codes":   true,
	"POST /v1/password/recovery/codes":  true,
	"POST /v1/reauth":                   true,
	"POST /v1/totp/enroll":              true,
	"POST /v1/totp/confirm":             true,
	"POST /v1/totp/remove":              true,
	"POST /v1/passkeys/register/begin":  true,
	"POST /v1/passkeys/register/finish": true,
	"GET /v1/passkeys/mine":             true,
	"PUT /v1/passkeys/mine/{id}":        true,
	"DELETE /v1/passkeys/mine/{id}":     true,
	"GET /v1/voice/ws":                  true,
}

// TestRefusedElsewhereMatchesGolden holds every route the table declares
// agentRefusedElsewhere to the recorded answers (issue #3145): both agents,
// with a manifest and without, get 403 with the declared reason, either as
// the access_denied row's reason or as the error code. A route falsely
// declared refused elsewhere fails here, whatever its class.
func TestRefusedElsewhereMatchesGolden(t *testing.T) {
	raw, err := os.ReadFile(routeAgentGoldenPath) // #nosec G304 -- a fixed testdata path
	if err != nil {
		t.Fatal(err)
	}
	var recorded map[string]routeAnswers
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired})
	checked := 0
	for _, rt := range srv.routes {
		if rt.agent.kind != agentRefusedElsewhere {
			if goldenBlindSpots[rt.pattern] {
				t.Errorf("goldenBlindSpots names %q, which is not declared refused elsewhere", rt.pattern)
			}
			continue
		}
		if goldenBlindSpots[rt.pattern] {
			continue
		}
		answers, ok := recorded[rt.pattern]
		if !ok {
			t.Errorf("route %q has no recorded answers", rt.pattern)
			continue
		}
		checked++
		for _, c := range []struct {
			who string
			a   routeAnswer
		}{{"agent without manifest", answers.AgentNoManifest}, {"agent with manifest", answers.AgentManifest}} {
			matched := c.a.Code == rt.agent.reason
			for _, row := range c.a.Denied {
				matched = matched || strings.HasSuffix(row, "reason="+rt.agent.reason)
			}
			if c.a.Status != http.StatusForbidden || !matched {
				t.Errorf("route %q is declared refused elsewhere (%s), but the %s was answered %d %s, audited %v",
					rt.pattern, rt.agent.reason, c.who, c.a.Status, c.a.Code, c.a.Denied)
			}
		}
	}
	if checked == 0 {
		t.Error("no route declared refused elsewhere was checked")
	}
}
