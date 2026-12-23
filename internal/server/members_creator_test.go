package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestChannelMembersCreator: a member list marks the person who made the
// channel (issue #3257, D-B7-7) to the viewers shown via and role: an
// operator who holds manage_channels, and a manager of the channel. A plain
// member and an agent never receive the field. alice makes nook and adds
// carol; only alice is the creator.
func TestChannelMembersCreator(t *testing.T) {
	f := newMemberFixture(t)
	if rec := f.do(t, http.MethodPost, "/v1/channels", f.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	for _, id := range []int64{f.carol.ID, f.bot.ID} {
		tok := f.aliceTok
		if id == f.bot.ID {
			tok = f.rootTok
		}
		if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", id), tok, ""); rec.Code != http.StatusNoContent {
			t.Fatalf("add %d = %d %s", id, rec.Code, rec.Body)
		}
	}
	nook, err := f.srv.store.ChannelByName(context.Background(), "nook")
	if err != nil {
		t.Fatal(err)
	}
	setAgentManifest(t, f.srv, f.bot.ID, nil, f.general.ID, f.alpha.ID, nook.ID)
	guest, err := f.srv.store.CreateGuest(context.Background(), "system", store.NewGuest{Label: "Pat", Origin: schema.GuestOriginAddress,
		Channels: []int64{nook.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name        string
		token       string
		shownTo     bool
		wantCreator int64
	}{
		{"manage_channels holder, not a member", f.rootTok, true, f.alice.ID},
		{"manager, the creator", f.aliceTok, true, f.alice.ID},
		{"plain member", f.carolTok, false, 0},
		{"agent member", f.botTok, false, 0},
		{"guest member", guest.Token, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := f.do(t, http.MethodGet, "/v1/channels/nook/members", tt.token, "")
			if rec.Code != http.StatusOK {
				t.Fatalf("list = %d %s", rec.Code, rec.Body)
			}
			resp := decodeBody[schema.ListChannelMembersResponseV1](t, rec)
			for _, m := range resp.Members {
				if want := tt.shownTo && m.PrincipalID == tt.wantCreator; m.Creator != want {
					t.Errorf("member %d creator = %v, want %v", m.PrincipalID, m.Creator, want)
				}
			}
			if !tt.shownTo {
				var raw struct {
					Members []map[string]json.RawMessage `json:"members"`
				}
				if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
					t.Fatal(err)
				}
				for _, m := range raw.Members {
					if _, ok := m["creator"]; ok {
						t.Errorf("row %s carries creator for a viewer not shown it", m["principal_id"])
					}
				}
			}
		})
	}
	// A manager may still take the creator's can_decide away; the marker
	// stays (it is provenance) but the web shows the note only with
	// can_decide.
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/nook/members/%d", f.alice.ID), f.rootTok, `{"can_decide":false}`); rec.Code != http.StatusNoContent {
		t.Fatalf("remove can_decide = %d %s", rec.Code, rec.Body)
	}
	resp := decodeBody[schema.ListChannelMembersResponseV1](t, f.do(t, http.MethodGet, "/v1/channels/nook/members", f.rootTok, ""))
	for _, m := range resp.Members {
		if m.PrincipalID == f.alice.ID && (!m.Creator || m.CanDecide == nil || *m.CanDecide) {
			t.Errorf("alice = %+v, want creator with can_decide false", m)
		}
	}
	// A channel with no creation record names no creator: the default
	// channel predates the audit rows.
	resp = decodeBody[schema.ListChannelMembersResponseV1](t, f.do(t, http.MethodGet, "/v1/channels/general/members", f.rootTok, ""))
	for _, m := range resp.Members {
		if m.Creator {
			t.Errorf("general member %d marked creator without a creation record", m.PrincipalID)
		}
	}
}

// TestChannelCreatorCache: the cached creator answers as the scan does, for a
// channel with a creation record and one without, and the second read is the
// cache's.
func TestChannelCreatorCache(t *testing.T) {
	f := newMemberFixture(t)
	if rec := f.do(t, http.MethodPost, "/v1/channels", f.aliceTok, createChannelV1Body("nook", schema.ChannelPrivate)); rec.Code != http.StatusCreated {
		t.Fatalf("create nook = %d %s", rec.Code, rec.Body)
	}
	nook, err := f.srv.store.ChannelByName(context.Background(), "nook")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name string
		id   int64
		want int64
	}{
		{"made with a record", nook.ID, f.alice.ID},
		{"no record", f.general.ID, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, pass := range []string{"scan", "cache"} {
				got, err := f.srv.store.ChannelCreator(context.Background(), tt.id)
				if err != nil || got != tt.want {
					t.Errorf("%s: creator = %d, %v; want %d", pass, got, err, tt.want)
				}
			}
		})
	}
}
