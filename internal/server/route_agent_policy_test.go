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

// TestAgentRefusalOnlyFromTheTable pins that agents are refused by wrapper in
// one place only (issue #3145): the humansOnly wrappers are gone, routes.go
// wraps no handler in a refusal, and refuseAgentCaller is called only by the
// route builder and the preview step.
func TestAgentRefusalOnlyFromTheTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := regexp.MustCompile(`\bhumansOnly\w*\(`)
	call := regexp.MustCompile(`\brefuseAgentCaller\(`)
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
		// The definition does not count as a call.
		uses := len(call.FindAllStringIndex(text, -1)) - strings.Count(text, "func (s *Server) refuseAgentCaller(")
		if uses > 0 {
			callers[name] = true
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
	for _, banned := range []string{"humansOnly", "refuseAgentCaller"} {
		if strings.Contains(string(routes), banned) {
			t.Errorf("routes.go mentions %s: a route's agent refusal is its declared policy, not a wrapper", banned)
		}
	}
}
