package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
)

// TestApplyAgentPolicy drives the route builder's agent decision directly
// (issue #3145): what each kind does with an agent, a human and no caller,
// and that a refused route still lets the admin door's dispatch of that very
// route through, while an undeclared one fails closed even then. Each case
// runs with both break-glass decisions and must answer the same: nothing
// reads that decision before multi-community P4.
func TestApplyAgentPolicy(t *testing.T) {
	const pattern = "GET /v1/policy-probe"
	refusal := agentRefusal{code: "forbidden", reason: "agents_probe", message: "agents cannot probe"}
	agent := store.Principal{ID: 7, Kind: store.PrincipalAgent}
	human := store.Principal{ID: 8, Kind: store.PrincipalHuman}
	cases := []struct {
		name       string
		policy     agentPolicy
		caller     *store.Principal
		dispatched string // the pattern the door dispatched, if any
		wantStatus int
		wantCode   string
		wantDenial string
	}{
		{"allowed agent", agentsAllowed, &agent, "", http.StatusNoContent, "", ""},
		{"manifest agent", agentsManifest, &agent, "", http.StatusNoContent, "", ""},
		// Refused elsewhere passes through: the class, guard or handler
		// refuses, not the table.
		{"refused by class agent", agentsRefusedByClass, &agent, "", http.StatusNoContent, "", ""},
		{"refused by guard agent", agentsRefusedByDMGuard, &agent, "", http.StatusNoContent, "", ""},
		{"refused by handler agent", agentsRefusedByHandler(denyAgentVoice), &agent, "", http.StatusNoContent, "", ""},
		{"refused agent", agentPolicy{kind: agentRefused, refusal: refusal}, &agent, "", http.StatusForbidden, "forbidden", "capability=n/a target=none reason=agents_probe"},
		{"refused human", agentPolicy{kind: agentRefused, refusal: refusal}, &human, "", http.StatusNoContent, "", ""},
		{"refused no caller", agentPolicy{kind: agentRefused, refusal: refusal}, nil, "", http.StatusNoContent, "", ""},
		{"refused agent dispatched here", agentPolicy{kind: agentRefused, refusal: refusal}, &agent, pattern, http.StatusNoContent, "", ""},
		{"refused agent dispatched elsewhere", agentPolicy{kind: agentRefused, refusal: refusal}, &agent, "GET /v1/other", http.StatusForbidden, "forbidden", "capability=n/a target=none reason=agents_probe"},
		{"refused with own code", agentsRefusedWithCode("agents_no_avatar", "agents_no_avatar", "no"), &agent, "", http.StatusForbidden, "agents_no_avatar", "capability=n/a target=none reason=agents_no_avatar"},
		{"undeclared agent", agentPolicy{}, &agent, "", http.StatusInternalServerError, "internal_error", ""},
		{"undeclared agent dispatched here", agentPolicy{}, &agent, pattern, http.StatusInternalServerError, "internal_error", ""},
		{"undeclared human", agentPolicy{}, &human, "", http.StatusNoContent, "", ""},
	}
	for _, c := range cases {
		for _, breakGlass := range []breakGlassPolicy{breakGlassRefused, breakGlassAllowed} {
			t.Run(fmt.Sprintf("%s/break-glass %d", c.name, breakGlass), func(t *testing.T) {
				srv := newTestServer(t)
				rt := route{pattern: pattern, handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				})}.policy(c.policy, breakGlass)
				h := srv.applyAgentPolicy(rt, rt.handler)
				mux := http.NewServeMux()
				mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					ctx := r.Context()
					if c.caller != nil {
						ctx = withCaller(ctx, *c.caller)
					}
					if c.dispatched != "" {
						ctx = withAdminDispatch(ctx, adminDispatch{pattern: c.dispatched})
					}
					h.ServeHTTP(w, r.WithContext(ctx))
				}))
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/policy-probe", nil))
				if rec.Code != c.wantStatus {
					t.Fatalf("status = %d, want %d; body %s", rec.Code, c.wantStatus, rec.Body)
				}
				if c.wantCode != "" {
					assertErrorBody(t, rec, c.wantStatus, c.wantCode)
				}
				events, err := srv.store.ListAuditEvents(context.Background(), 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				var denials []string
				for _, ev := range events {
					if ev.Action == "access_denied" {
						denials = append(denials, ev.Subject+" "+ev.Detail)
					}
				}
				switch {
				case c.wantDenial == "" && len(denials) != 0:
					t.Errorf("audited %v, want no access_denied", denials)
				case c.wantDenial != "" && (len(denials) != 1 || denials[0] != pattern+" "+c.wantDenial):
					t.Errorf("audited %v, want [%s %s]", denials, pattern, c.wantDenial)
				}
			})
		}
	}
}

// agentDenialFiles is every file of the package that writes an agent's
// access_denied row (auditAgentDenial), each for a reason the file names.
// A new file refusing agents in its own way fails
// TestAgentRefusalOnlyFromTheTable: declare the route's policy in the table
// instead, or, if the refusal needs request data, add the file here and
// declare the route agentManifest or agentRefusedElsewhere (issue #3145).
var agentDenialFiles = map[string]string{
	"admin_handlers.go":     "the admin door: no grant, a lesser issuer, a static token",
	"agent_uploads.go":      "the upload grant (files.upload in the channel)",
	"authz.go":              "the manifest gates and auditAgentDenial itself",
	"bot_contract.go":       "a profiled bot's dispositions and bound writes (bot_route, bot_disabled and the contract's refusals; issue #2926)",
	"bot_profiles.go":       "a profiled bot refused (bot_route, bot_disabled; issue #2925)",
	"hooks.go":              "a hook whose agent is not a member",
	"invites.go":            "invites are for people (agents_no_invites)",
	"messages.go":           "the post gates",
	"provenance.go":         "requireDMCredential (agents_use_mcp)",
	"reactions.go":          "reaction membership",
	"reports.go":            "problem reports are for people (agents_no_reports)",
	"route_agent_policy.go": "the table's refusal (refuseAgentCaller)",
	"runs.go":               "the runs gate",
	"sponsors.go":           "an act its own write transaction refused (agentActRefusal: sponsor_ceiling, agent_disabled; issue #3148)",
	"voice.go":              "voice, before B4 (agents_no_voice)",
	"voice_occupancy.go":    "voice occupancy, before B4 (agents_no_voice)",
	"voice_preferences.go":  "voice preferences, before B4 (agents_no_voice)",
}

// TestAgentRefusalOnlyFromTheTable pins where agents are refused (issue
// #3145): no humansOnly wrapper exists, the set of files that audit an agent
// denial is agentDenialFiles,
// refuseAgentCaller is called only by the route builder and the preview
// step, and routes.go wraps no handler in a refusal.
func TestAgentRefusalOnlyFromTheTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := regexp.MustCompile(`\bhumansOnly\w*\(`)
	audit := regexp.MustCompile(`\bauditAgentDenial\(`)
	call := regexp.MustCompile(`\brefuseAgentCaller\(`)
	auditors := map[string]bool{}
	callers := map[string]bool{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name) // #nosec G304 -- a file of this package
		if err != nil {
			t.Fatal(err)
		}
		text := string(src)
		if wrapper.MatchString(text) {
			t.Errorf("%s calls or defines a humansOnly wrapper: declare the route's agent policy in the table", name)
		}
		if audit.MatchString(text) {
			auditors[name] = true
		}
		// The definition does not count as a call.
		uses := len(call.FindAllStringIndex(text, -1)) - strings.Count(text, "func (s *Server) refuseAgentCaller(")
		if uses > 0 {
			callers[name] = true
		}
	}
	for name := range auditors {
		if _, ok := agentDenialFiles[name]; !ok {
			t.Errorf("%s audits an agent denial and is not in agentDenialFiles: declare the route's agent policy in the table", name)
		}
	}
	for name := range agentDenialFiles {
		if !auditors[name] {
			t.Errorf("agentDenialFiles names %s, which no longer audits an agent denial: remove it", name)
		}
	}
	for name := range callers {
		if name != "route_agent_policy.go" && name != "preview.go" {
			t.Errorf("%s calls refuseAgentCaller: only the route builder (route_agent_policy.go) and the preview step (preview.go) may", name)
		}
	}
	if !callers["route_agent_policy.go"] {
		t.Error("the route builder no longer calls refuseAgentCaller")
	}
	routes, err := os.ReadFile("routes.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"humansOnly", "refuseAgentCaller", "auditAgentDenial"} {
		if strings.Contains(string(routes), banned) {
			t.Errorf("routes.go mentions %s: a route's agent refusal is its declared policy, not a wrapper", banned)
		}
	}
}

// TestMustDeclarePolicy pins that New refuses a route with either decision
// unset (issue #3145), and that the routes it does build, the web routes
// included and under either auth mode, all declare both.
func TestMustDeclarePolicy(t *testing.T) {
	cases := []struct {
		name      string
		rt        route
		wantPanic bool
	}{
		{"both declared", route{pattern: "GET /x"}.policy(agentsAllowed, breakGlassRefused), false},
		{"no agent decision", route{pattern: "GET /x", breakGlass: breakGlassRefused}, true},
		{"no break-glass decision", route{pattern: "GET /x", agent: agentsAllowed}, true},
		{"neither", route{pattern: "GET /x"}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			defer func() {
				if got := recover() != nil; got != c.wantPanic {
					t.Errorf("panicked = %t, want %t", got, c.wantPanic)
				}
			}()
			mustDeclarePolicy(c.rt)
		})
	}
	for _, mode := range []AuthMode{AuthRequired, AuthOff} {
		srv := newTestServerWithConfig(t, Config{AuthMode: mode, WebFS: webFSFixture()})
		web := 0
		for _, rt := range srv.routes {
			if rt.pattern == "GET /app/" || rt.pattern == "GET /{$}" {
				web++
				if rt.agent != agentsAllowed || rt.breakGlass != breakGlassRefused {
					t.Errorf("%s: web route %q policy = %+v / %d, want allowed / refused", mode, rt.pattern, rt.agent, rt.breakGlass)
				}
			}
		}
		if web != 2 {
			t.Errorf("%s: %d web routes, want 2", mode, web)
		}
	}
}
