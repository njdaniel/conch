package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// agentsServer is a fake conchd for conch admin agents: the principal list
// (one page) and PUT /v1/principals/{id}/sponsor, recording each PUT. The PUT's
// answer counts live credentials still live.
func agentsServer(t *testing.T, putStatus, live int, puts *[]string) *httptest.Server {
	t.Helper()
	root, op := int64(1), int64(2)
	list := schema.ListPrincipalsResponseV1{Principals: []schema.PrincipalAdminV1{
		{ID: 5, Kind: schema.PrincipalAgent, Name: "helper", Role: schema.RoleMember, SponsorID: &op},
		{ID: 4, Kind: schema.PrincipalAgent, Name: "orphan", Role: schema.RoleMember},
		{ID: 3, Kind: schema.PrincipalAgent, Name: "builder", Role: schema.RoleMember, SponsorID: &root},
		{ID: 2, Kind: schema.PrincipalHuman, Name: "opal", Role: schema.RoleOperator},
		{ID: 1, Kind: schema.PrincipalHuman, Name: "root", Role: schema.RoleOperator, Owner: true},
	}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/principals":
			_ = json.NewEncoder(w).Encode(list)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/sponsor"):
			body, _ := io.ReadAll(r.Body)
			*puts = append(*puts, r.URL.Path+" "+string(body))
			if putStatus != http.StatusOK {
				w.WriteHeader(putStatus)
				_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeSponsorNotEligible, Message: "not this one"})
				return
			}
			for _, p := range list.Principals {
				if r.URL.Path == fmt.Sprintf("/v1/principals/%d/sponsor", p.ID) {
					p.SponsorID, p.LiveCredentials = &op, live
					_ = json.NewEncoder(w).Encode(schema.PutAgentSponsorResponseV1{Principal: p})
				}
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestAdminAgents is the CLI half of #3148's parity: the listing names each
// agent's sponsor, and the move is one PUT of the ids the names resolve to.
// A move says that the agent needs a new credential (issue #3416).
func TestAdminAgents(t *testing.T) {
	const movedNote = "its earlier credentials and hooks no longer work: give it a new credential with conch admin credential issue 3 --label <label>, and make its hooks again\n"
	for _, tt := range []struct {
		name      string
		args      []string
		putStatus int
		live      int // live_credentials in the PUT's answer
		wantPuts  []string
		wantOut   string
		wantErr   string
	}{
		{name: "list names the sponsors", args: []string{"agents", "list"},
			wantOut: "5 active sponsor opal helper\n4 active sponsor - orphan\n3 active sponsor root builder\n"},
		{name: "sponsor by names", args: []string{"agents", "sponsor", "builder", "opal"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantOut: "agent 3 builder is now sponsored by opal\n" + movedNote},
		{name: "sponsor by ids", args: []string{"agents", "sponsor", "3", "2"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantOut: "agent 3 builder is now sponsored by 2\n" + movedNote},
		{name: "an older server that ends nothing", args: []string{"agents", "sponsor", "builder", "opal"}, putStatus: http.StatusOK, live: 2,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantOut: "agent 3 builder is now sponsored by opal\n" +
				"WARNING: this server did not end the agent's earlier access: 2 of its old credentials still work, and so do its hooks. Revoke them: conch admin credential list 3, then conch admin credential revoke <credential-id>; conch admin hook list, then conch admin hook revoke <hook-id>\n"},
		{name: "to the sponsor it has", args: []string{"agents", "sponsor", "helper", "opal"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/5/sponsor {"sponsor_id":2}`}, wantOut: "agent 5 helper is already sponsored by opal; nothing changed\n"},
		{name: "a first sponsor", args: []string{"agents", "sponsor", "orphan", "opal"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/4/sponsor {"sponsor_id":2}`}, wantOut: "agent 4 orphan is now sponsored by opal\n"},
		{name: "a person is no agent", args: []string{"agents", "sponsor", "opal", "root"},
			wantErr: `no agent is named "opal"`},
		{name: "an agent is no sponsor", args: []string{"agents", "sponsor", "builder", "helper"},
			wantErr: `no human is named "helper"`},
		{name: "the server refuses", args: []string{"agents", "sponsor", "builder", "opal"}, putStatus: http.StatusConflict,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantErr: schema.ErrorCodeSponsorNotEligible},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var puts []string
			ts := agentsServer(t, tt.putStatus, tt.live, &puts)
			t.Setenv("CONCH_TOKEN", "conch_"+strings.Repeat("A", 43))
			stdout, _, err := runCLI(t, "", append(append([]string{"admin"}, tt.args...), "--server", ts.URL)...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tt.wantOut != "" && stdout != tt.wantOut {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantOut)
			}
			if strings.Join(puts, "|") != strings.Join(tt.wantPuts, "|") {
				t.Errorf("PUTs = %q, want %q", puts, tt.wantPuts)
			}
		})
	}
}

// scopeServer is a fake conchd for the agent scope commands (issue #3151),
// recording each request it is sent.
func scopeServer(t *testing.T, seen *[]string) *httptest.Server {
	t.Helper()
	ch := int64(11)
	req := schema.AgentScopeRequestV1{ID: 7, ApprovalID: 40, AgentID: 5, AgentName: "helper", RequestedBy: 2, RequestedByName: "opal",
		SponsorID: 2, ChannelID: ch, State: schema.AgentScopeRequestApproved}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		*seen = append(*seen, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/scope-requests":
			voided := req
			voided.ID, voided.State, voided.VoidReason = 6, schema.AgentScopeRequestVoided, schema.AgentScopeVoidStale
			_ = json.NewEncoder(w).Encode(schema.AgentScopeRequestListV1{Requests: []schema.AgentScopeRequestV1{req, voided}, RequestsOn: true})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/scope-requests/7/apply":
			applied := req
			applied.State = schema.AgentScopeRequestApplied
			_ = json.NewEncoder(w).Encode(applied)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/agents/scope-requests/8/apply":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeAgentScopeRequestStale, Message: "voided"})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/agents/settings":
			_ = json.NewEncoder(w).Encode(schema.AgentSettingsV1{ScopeRequestChannelID: &ch})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/agents/settings":
			var in schema.PutAgentSettingsRequestV1
			_ = json.Unmarshal(body, &in)
			out := schema.AgentSettingsV1{}
			if in.ScopeRequestChannelID != nil && *in.ScopeRequestChannelID != 0 {
				out.ScopeRequestChannelID = in.ScopeRequestChannelID
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/principals/5/manifest":
			w.WriteHeader(http.StatusAccepted)
			pending := req
			pending.State = schema.AgentScopeRequestPending
			_ = json.NewEncoder(w).Encode(schema.PutAgentManifestResponseV1{
				Manifest: schema.AgentManifestV1{PrincipalID: 5}, ScopeRequest: &pending})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestAdminAgentsScope is the CLI half of #3151's parity: each command is
// one call of the public API, and a held manifest write says it wrote
// nothing.
func TestAdminAgentsScope(t *testing.T) {
	manifest := `{"display_name":"helper","tier":"A","capabilities":["messages.read"]}`
	for _, tt := range []struct {
		name     string
		args     []string
		stdin    string
		wantSeen []string
		wantOut  string
		wantErr  string
	}{
		{name: "requests", args: []string{"agents", "requests"}, wantSeen: []string{"GET /v1/agents/scope-requests"},
			wantOut: "7 approved agent 5 helper by opal approval 40\n6 voided (stale) agent 5 helper by opal approval 40\n"},
		{name: "apply", args: []string{"agents", "apply", "7"}, wantSeen: []string{"POST /v1/agents/scope-requests/7/apply"},
			wantOut: "applied scope request 7: agent 5 helper has its new manifest\n"},
		{name: "apply refused", args: []string{"agents", "apply", "8"}, wantSeen: []string{"POST /v1/agents/scope-requests/8/apply"},
			wantErr: schema.ErrorCodeAgentScopeRequestStale},
		{name: "settings", args: []string{"agents", "settings"}, wantSeen: []string{"GET /v1/agents/settings"},
			wantOut: "agent scope requests: decided in channel 11\n"},
		{name: "scope-channel names one", args: []string{"agents", "scope-channel", "11"},
			wantSeen: []string{`PUT /v1/agents/settings {"scope_request_channel_id":11}`}, wantOut: "agent scope requests are decided in channel 11\n"},
		{name: "scope-channel none", args: []string{"agents", "scope-channel", "none"},
			wantSeen: []string{`PUT /v1/agents/settings {"scope_request_channel_id":0}`}, wantOut: "agent scope requests are off: an operator's widening is now refused\n"},
		{name: "scope-channel refuses a name", args: []string{"agents", "scope-channel", "general"}, wantErr: "not a channel id or none"},
		{name: "a held manifest write", args: []string{"manifest", "put", "5"}, stdin: manifest,
			wantSeen: []string{"PUT /v1/principals/5/manifest " + manifest},
			wantOut:  "held for approval: scope request 7 (approval 40) for principal 5; nothing was written yet; once approved, apply it with conch admin agents apply 7\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var seen []string
			ts := scopeServer(t, &seen)
			t.Setenv("CONCH_TOKEN", "conch_"+strings.Repeat("A", 43))
			stdout, _, err := runCLI(t, tt.stdin, append(append([]string{"admin"}, tt.args...), "--server", ts.URL)...)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if tt.wantOut != "" && stdout != tt.wantOut {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantOut)
			}
			if strings.Join(seen, "|") != strings.Join(tt.wantSeen, "|") {
				t.Errorf("requests = %q, want %q", seen, tt.wantSeen)
			}
		})
	}
}
