package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestChannelMembersVia: a member list carries via (issue #3147) on every
// row, the agent's included, exactly when the viewer is a person shown roles:
// an operator, and a manager of the channel. A plain member and an agent see
// none, not even their own. alice makes nook, so she manages it and her row
// is added; she adds carol (added); root adds the agent on standing
// (operator_standing).
func TestChannelMembersVia(t *testing.T) {
	f := newMemberFixture(t)
	ctx := context.Background()
	if rec := f.do(t, http.MethodPost, "/v1/channels", f.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	nook, err := f.srv.store.ChannelByName(ctx, "nook")
	if err != nil {
		t.Fatal(err)
	}
	for _, add := range []struct {
		token string
		id    int64
	}{{f.aliceTok, f.carol.ID}, {f.rootTok, f.bot.ID}} {
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", add.id), add.token, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("add %d = %d %s", add.id, rec.Code, rec.Body)
		}
	}
	setAgentManifest(t, f.srv, f.bot.ID, nil, f.general.ID, f.alpha.ID, nook.ID)
	stored := map[int64]schema.ChannelMembershipVia{
		f.alice.ID: schema.ChannelMembershipViaAdded,
		f.carol.ID: schema.ChannelMembershipViaAdded,
		f.bot.ID:   schema.ChannelMembershipViaOperatorStanding,
	}
	tests := []struct {
		name   string
		token  string
		hasVia bool
	}{
		{"operator, not a member", f.rootTok, true},
		{"manager", f.aliceTok, true},
		{"plain member", f.carolTok, false},
		{"agent member", f.botTok, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, http.MethodGet, "/v1/channels/nook/members", tt.token, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("list = %d %s", rec.Code, rec.Body)
			}
			resp := decodeBody[schema.ListChannelMembersResponseV1](t, rec)
			if len(resp.Members) != len(stored) {
				t.Fatalf("members = %+v, want %d", resp.Members, len(stored))
			}
			for _, m := range resp.Members {
				want := schema.ChannelMembershipVia("")
				if tt.hasVia {
					want = stored[m.PrincipalID]
				}
				if m.Via != want {
					t.Errorf("member %d via = %q, want %q", m.PrincipalID, m.Via, want)
				}
				// via is present exactly when role is, on a person's row.
				if m.Kind == schema.PrincipalHuman && (m.Role != "") != (m.Via != "") {
					t.Errorf("member %d role %q but via %q", m.PrincipalID, m.Role, m.Via)
				}
			}
			// Absent means absent from the wire, not an empty string.
			var raw struct {
				Members []map[string]json.RawMessage `json:"members"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			for _, m := range raw.Members {
				if _, ok := m["via"]; ok != tt.hasVia {
					t.Errorf("via key present = %t, want %t: %v", ok, tt.hasVia, m)
				}
			}
		})
	}
}
