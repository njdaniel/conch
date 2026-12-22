package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// agentsServer is a fake conchd for conch admin agents: the principal list
// (one page) and PUT /v1/principals/{id}/sponsor, recording each PUT.
func agentsServer(t *testing.T, putStatus int, puts *[]string) *httptest.Server {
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
			_ = json.NewEncoder(w).Encode(schema.PutAgentSponsorResponseV1{Principal: schema.PrincipalAdminV1{
				ID: 3, Kind: schema.PrincipalAgent, Name: "builder", Role: schema.RoleMember, SponsorID: &op,
			}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	return ts
}

// TestAdminAgents is the CLI half of #3148's parity: the listing names each
// agent's sponsor, and the move is one PUT of the ids the names resolve to.
func TestAdminAgents(t *testing.T) {
	for _, tt := range []struct {
		name      string
		args      []string
		putStatus int
		wantPuts  []string
		wantOut   string
		wantErr   string
	}{
		{name: "list names the sponsors", args: []string{"agents", "list"},
			wantOut: "5 active sponsor opal helper\n4 active sponsor - orphan\n3 active sponsor root builder\n"},
		{name: "sponsor by names", args: []string{"agents", "sponsor", "builder", "opal"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantOut: "agent 3 builder is now sponsored by opal\n"},
		{name: "sponsor by ids", args: []string{"agents", "sponsor", "3", "2"}, putStatus: http.StatusOK,
			wantPuts: []string{`/v1/principals/3/sponsor {"sponsor_id":2}`}, wantOut: "agent 3 builder is now sponsored by 2\n"},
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
			ts := agentsServer(t, tt.putStatus, &puts)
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
