package cli

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// whyAnswer answers GET /v1/permissions/why with a well-formed chain for the
// question asked, as the server would.
func whyAnswer(t *testing.T, w http.ResponseWriter, r *http.Request, about int64) {
	t.Helper()
	q := r.URL.Query()
	resp := schema.PermissionWhyResponseV1{Action: schema.PermissionWhyAction(q.Get("action")), Principal: about}
	if c := q.Get("channel"); c != "" {
		resp.Channel = 2
		resp.Chain = []schema.PermissionWhyLinkV1{{Kind: schema.PermissionWhyLinkChannelMembership, Holds: false, Detail: "is not a member of this channel"}}
	} else {
		resp.Allowed = true
		resp.Chain = []schema.PermissionWhyLinkV1{{Kind: schema.PermissionWhyLinkRoleCell, Holds: true, Detail: "the member column of use_voice is on"}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// Both forms ask GET /v1/permissions/why (CLAUDE.md rule 4): admin why names
// the principal, why does not, and --channel resolves a name to its id
// through the caller's channel list.
func TestWhyAsksTheRoute(t *testing.T) {
	tests := []struct {
		name      string
		args      []string
		about     int64
		wantQuery url.Values
		wantOut   []string
	}{
		{"admin why by id", []string{"admin", "why", "7", "use_voice"}, 7,
			url.Values{"action": {"use_voice"}, "principal": {"7"}},
			[]string{"use_voice for principal 7: allowed", "  yes role_cell: the member column of use_voice is on"}},
		{"admin why in a channel by name", []string{"admin", "why", "7", "read", "--channel", "ops"}, 7,
			url.Values{"action": {"read"}, "principal": {"7"}, "channel": {"2"}},
			[]string{"read in channel 2 for principal 7: not allowed", "  no channel_membership: is not a member of this channel"}},
		{"why about yourself", []string{"why", "use_voice"}, 4,
			url.Values{"action": {"use_voice"}},
			[]string{"use_voice for principal 4: allowed"}},
		{"why in a channel by id", []string{"why", "post", "--channel", "2"}, 4,
			url.Values{"action": {"post"}, "channel": {"2"}},
			[]string{"post in channel 2 for principal 4: not allowed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var asked url.Values
			srv, _ := previewTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/permissions/why":
					asked = r.URL.Query()
					whyAnswer(t, w, r, tt.about)
				case "GET /v1/channels":
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(channelPreviewFixture())
				default:
					http.NotFound(w, r)
				}
			})
			stdout, _, err := runPreviewTest(t, srv, tt.args...)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if asked.Encode() != tt.wantQuery.Encode() {
				t.Errorf("query = %q, want %q", asked.Encode(), tt.wantQuery.Encode())
			}
			for _, line := range tt.wantOut {
				if !strings.Contains(stdout, line+"\n") {
					t.Errorf("output %q lacks %q", stdout, line)
				}
			}
		})
	}
}

// An action outside the vocabulary, a DM or call act among them, is refused
// before any request is sent; so is an answer about another question.
func TestWhyRefuses(t *testing.T) {
	for _, tt := range []struct {
		name   string
		args   []string
		errHas string
	}{
		{"a DM act", []string{"why", "send_dm"}, "unknown action"},
		{"a call act", []string{"admin", "why", "7", "start_call"}, "unknown action"},
		{"no action", []string{"why"}, "expected <action>"},
		{"an answer about someone else", []string{"admin", "why", "8", "use_voice"}, "not for the question asked"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv, rec := previewTestServer(t, func(w http.ResponseWriter, r *http.Request) { whyAnswer(t, w, r, 7) })
			_, _, err := runPreviewTest(t, srv, tt.args...)
			if err == nil || !strings.Contains(err.Error(), tt.errHas) {
				t.Fatalf("error = %v, want one containing %q", err, tt.errHas)
			}
			if strings.Contains(tt.errHas, "unknown") || strings.Contains(tt.errHas, "expected") {
				if n := len(rec.got()); n != 0 {
					t.Errorf("%d requests sent, want none", n)
				}
			}
		})
	}
}
