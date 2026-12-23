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

// TestAdminMemberAddConfirm: `conch admin member add --confirm` sends
// confirm_operator_standing on every form of the add, and without it the
// requests are the ones they have always been (issue #3160). A server that
// asks for the confirmation is answered in words that name --confirm.
func TestAdminMemberAddConfirm(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		refuse     bool // the server answers 409 operator_join_needs_confirmation
		wantMethod string
		wantPath   string
		wantBody   string // "" is no body
		wantStdout string
		wantErr    string
	}{
		{name: "by id", args: []string{"nook", "7"},
			wantMethod: http.MethodPut, wantPath: "/v1/channels/nook/members/7", wantStdout: "added 7 to nook\n"},
		{name: "by id confirmed", args: []string{"nook", "7", "--confirm"},
			wantMethod: http.MethodPut, wantPath: "/v1/channels/nook/members/7", wantBody: `{"confirm_operator_standing":true}`, wantStdout: "added 7 to nook\n"},
		{name: "by id without the right, confirmed", args: []string{"nook", "7", "--no-decide", "--confirm"},
			wantMethod: http.MethodPut, wantPath: "/v1/channels/nook/members/7", wantBody: `{"can_decide":false,"confirm_operator_standing":true}`,
			wantStdout: "added 7 to nook, without the right to decide its approvals\n"},
		{name: "by name", args: []string{"nook", "--name", "opal"},
			wantMethod: http.MethodPost, wantPath: "/v1/channels/nook/members", wantBody: `{"name":"opal"}`, wantStdout: "added 7 to nook\n"},
		{name: "by name confirmed", args: []string{"nook", "--name", "opal", "--confirm"},
			wantMethod: http.MethodPost, wantPath: "/v1/channels/nook/members", wantBody: `{"name":"opal","confirm_operator_standing":true}`, wantStdout: "added 7 to nook\n"},
		{name: "refused by id", args: []string{"nook", "7"}, refuse: true,
			wantMethod: http.MethodPut, wantPath: "/v1/channels/nook/members/7", wantErr: "Run it again with --confirm"},
		{name: "refused by name", args: []string{"nook", "--name", "opal"}, refuse: true,
			wantMethod: http.MethodPost, wantPath: "/v1/channels/nook/members", wantBody: `{"name":"opal"}`, wantErr: "Run it again with --confirm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var gotMethod, gotPath, gotBody string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				gotMethod, gotPath, gotBody = r.Method, r.URL.Path, strings.TrimSpace(string(raw))
				w.Header().Set("Content-Type", "application/json")
				if tt.refuse {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeOperatorJoinNeedsConfirmation, Message: "needs confirmation"})
					return
				}
				if r.Method == http.MethodPut {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(schema.ChannelMemberV1{PrincipalID: 7, Name: "opal", Kind: schema.PrincipalHuman})
			}))
			t.Cleanup(ts.Close)
			t.Setenv("CONCH_TOKEN", "conch_"+strings.Repeat("a", 43))
			stdout, stderr, err := runCLI(t, "", append([]string{"admin", "member", "add"}, append(tt.args, "--server", ts.URL)...)...)
			if gotMethod != tt.wantMethod || gotPath != tt.wantPath || gotBody != tt.wantBody {
				t.Errorf("request = %s %s %q, want %s %s %q", gotMethod, gotPath, gotBody, tt.wantMethod, tt.wantPath, tt.wantBody)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error()+stderr, tt.wantErr) {
					t.Fatalf("err = %v, stderr %q; want %q", err, stderr, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, stderr %q", err, stderr)
			}
			if stdout != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
		})
	}
}

// TestChannelsJoinConfirm: `conch channels join --confirm` sends
// confirm_operator_standing, and without it the request is the bodiless POST
// it has always been (issue #3220). A server that asks for the confirmation is
// answered in words that name --confirm.
func TestChannelsJoinConfirm(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		refuse   bool
		wantBody string // "" is no body
		wantErr  string
	}{
		{name: "unconfirmed", args: []string{"nook"}},
		{name: "confirmed", args: []string{"nook", "--confirm"}, wantBody: `{"confirm_operator_standing":true}`},
		{name: "refused", args: []string{"nook"}, refuse: true, wantErr: "Run it again with --confirm"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			var gotMethod, gotPath, gotBody string
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				gotMethod, gotPath, gotBody = r.Method, r.URL.Path, strings.TrimSpace(string(raw))
				w.Header().Set("Content-Type", "application/json")
				if tt.refuse {
					w.WriteHeader(http.StatusConflict)
					_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodeOperatorJoinNeedsConfirmation, Message: "needs confirmation"})
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"channel":{"id":3,"name":"nook","created_at":"2026-12-23T00:00:00Z","visibility":"public"},"member":{"principal_id":7,"created_at":"2026-12-23T00:00:00Z","kind":"human","can_decide":false,"manages":false}}`)
			}))
			t.Cleanup(ts.Close)
			t.Setenv("CONCH_TOKEN", "conch_"+strings.Repeat("a", 43))
			stdout, stderr, err := runCLI(t, "", append([]string{"channels", "join"}, append(tt.args, "--server", ts.URL)...)...)
			if gotMethod != http.MethodPost || gotPath != "/v1/channels/nook/join" || gotBody != tt.wantBody {
				t.Errorf("request = %s %s %q, want POST /v1/channels/nook/join %q", gotMethod, gotPath, gotBody, tt.wantBody)
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error()+stderr, tt.wantErr) {
					t.Fatalf("err = %v, stderr %q; want %q", err, stderr, tt.wantErr)
				}
				if !IsServerCode(err, schema.ErrorCodeOperatorJoinNeedsConfirmation) {
					t.Errorf("err = %v, want the server's code underneath", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v, stderr %q", err, stderr)
			}
			if stdout != "you are in channel nook\n" {
				t.Errorf("stdout = %q", stdout)
			}
		})
	}
}
