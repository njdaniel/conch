//go:build linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestAdminPrincipalAvatarRemoveInteractiveManageMembersOnly(t *testing.T) {
	const principalName = "Alice\x1b[31m\r\nEve"
	tests := []struct {
		name        string
		answer      string
		wantDeletes int32
		wantErr     bool
	}{
		{name: "confirmed", answer: "y\n", wantDeletes: 1},
		{name: "declined", answer: "n\n", wantErr: true},
		{name: "default is no", answer: "\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			t.Setenv("CONCH_TOKEN", fakeToken)
			var deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/principals":
					if got := r.URL.Query().Get("limit"); got != "200" {
						t.Errorf("limit = %q, want 200", got)
					}
					_ = json.NewEncoder(w).Encode(schema.ListPrincipalsResponseV1{Principals: []schema.PrincipalAdminV1{
						{ID: 8, Kind: schema.PrincipalHuman, Name: "not the target", Role: schema.RoleMember},
						{ID: 7, Kind: schema.PrincipalHuman, Name: principalName, Role: schema.RoleMember},
					}})
				case r.Method == http.MethodGet && r.URL.Path == "/v1/preview":
					t.Error("preview was requested without manage_channels")
					w.WriteHeader(http.StatusForbidden)
					_ = json.NewEncoder(w).Encode(schema.Error{Code: schema.ErrorCodePermissionDenied, Permission: schema.PermManageChannels})
				case r.Method == http.MethodDelete && r.URL.Path == "/v1/principals/7/avatar":
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			master, slave := openPTY(t)
			if _, err := master.WriteString(tt.answer); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			err := RunWithStdin(context.Background(), []string{"admin", "principal", "avatar-remove", "7", "--server", srv.URL}, slave, &stdout, &stderr, "vtest")
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "not confirmed") {
					t.Fatalf("error = %v, want cancellation", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if deletes.Load() != tt.wantDeletes {
				t.Errorf("deletes=%d, want %d", deletes.Load(), tt.wantDeletes)
			}
			prompt := stderr.String()
			if !strings.Contains(prompt, `Alice\x1b[31m\r\nEve (principal 7)`) || !strings.Contains(prompt, "picture for everyone") || !strings.Contains(prompt, "[y/N]") {
				t.Errorf("prompt = %q, want the escaped principal and consequence", prompt)
			}
			if strings.Contains(prompt, "\x1b") || strings.Contains(prompt, principalName) {
				t.Errorf("prompt contains terminal control characters: %q", prompt)
			}
		})
	}
}
