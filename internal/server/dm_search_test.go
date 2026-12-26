package server

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// TestDMSearchAnswersAsTheList pins the privacy contract of GET
// /v1/dms/{conversation}/search (issue #2024): every caller who may not read
// a conversation gets, byte for byte, the answer GET .../messages gives, so
// search cannot tell an outsider whether a conversation exists.
func TestDMSearchAnswersAsTheList(t *testing.T) {
	f := newDMFixture(t)
	a, b, c, d := f.join(t), f.join(t), f.join(t), f.join(t)
	ctx := t.Context()
	conv := f.mustOpen(t, a, b.p.ID)
	blocked := f.mustOpen(t, a, c.p.ID)
	hidden := f.mustOpen(t, b, c.p.ID)
	for _, m := range []struct {
		conv, author int64
	}{{conv.ID, a.p.ID}, {blocked.ID, a.p.ID}, {hidden.ID, b.p.ID}} {
		if _, _, err := f.srv.store.InsertDMMessage(ctx, store.DMPost{
			ConversationID: m.conv, AuthorID: m.author, Body: "secret word", ClientNonce: "seed",
		}, f.srv.now()); err != nil {
			t.Fatal(err)
		}
	}
	_, actAs, err := f.srv.store.CreateCredential(ctx, "principal:"+strconv.FormatInt(f.root.ID, 10), a.p.ID, "act as", nil)
	if err != nil {
		t.Fatal(err)
	}
	guest := newGuest(t, f.srv, "Pat", time.Hour, 2*time.Hour)
	if _, _, err := f.srv.store.PutBlock(ctx, c.p.ID, a.p.ID, false, f.srv.now()); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/dms/%d/state", hidden.ID), c.tok, `{"state":"hidden"}`); rec.Code != http.StatusOK {
		t.Fatalf("hide: %d %s", rec.Code, rec.Body)
	}
	if _, err := f.srv.store.DisablePrincipal(ctx, "system", d.p.ID); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name, token string
		conv        int64
		wantStatus  int
	}{
		{"participant", a.tok, conv.ID, http.StatusOK},
		{"peer", b.tok, conv.ID, http.StatusOK},
		{"outsider", c.tok, conv.ID, http.StatusNotFound},
		{"outsider, no such conversation", c.tok, 999, http.StatusNotFound},
		{"unrelated operator", f.rootTok, conv.ID, http.StatusNotFound},
		{"act as a participant", actAs, conv.ID, http.StatusForbidden},
		{"agent", f.botTok, conv.ID, http.StatusForbidden},
		{"guest", guest.Token, conv.ID, http.StatusForbidden},
		{"disabled principal", d.tok, conv.ID, http.StatusUnauthorized},
		{"anonymous", "", conv.ID, http.StatusUnauthorized},
		{"blocked pair", a.tok, blocked.ID, http.StatusOK},
		{"blocking peer", c.tok, blocked.ID, http.StatusOK},
		{"hidden by the viewer", c.tok, hidden.ID, http.StatusOK},
	} {
		t.Run(tt.name, func(t *testing.T) {
			list := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/messages", tt.conv), tt.token, "")
			search := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/search?q=secret", tt.conv), tt.token, "")
			if list.Code != tt.wantStatus {
				t.Fatalf("list = %d %s, want %d", list.Code, list.Body, tt.wantStatus)
			}
			if search.Code != list.Code {
				t.Fatalf("search = %d %s, list = %d %s", search.Code, search.Body, list.Code, list.Body)
			}
			if list.Code >= 400 {
				if search.Body.String() != list.Body.String() {
					t.Errorf("search body %q, list body %q: refusals must match byte for byte", search.Body, list.Body)
				}
				return
			}
			var page schema.SearchDMMessagesResponseV1
			dmDecode(t, search, &page)
			if err := page.Validate(); err != nil {
				t.Fatal(err)
			}
			if len(page.Messages) != 1 || page.Messages[0].ConversationID != tt.conv {
				t.Errorf("search = %s, want the one match in conversation %d", search.Body, tt.conv)
			}
		})
	}
}

// TestDMSearchResults pins what a participant finds: matches of one
// conversation only, newest first, never a removed message, pages that do not
// overlap, channel search's parameter errors, no audit row, and no DM in
// channel search.
func TestDMSearchResults(t *testing.T) {
	f := newDMFixture(t)
	a, b, c := f.join(t), f.join(t), f.join(t)
	ctx := t.Context()
	conv := f.mustOpen(t, a, b.p.ID)
	other := f.mustOpen(t, a, c.p.ID)
	sent := 0
	post := func(convID int64, who dmMember, body string) schema.DMMessageV1 {
		t.Helper()
		sent++
		rec := f.do(t, http.MethodPost, fmt.Sprintf("/v1/dms/%d/messages", convID), who.tok,
			fmt.Sprintf(`{"body":%q,"client_nonce":"n%d"}`, body, sent))
		if rec.Code != http.StatusCreated {
			t.Fatalf("send: %d %s", rec.Code, rec.Body)
		}
		var out schema.PostDMMessageResponseV1
		dmDecode(t, rec, &out)
		return out.Message
	}
	// The same words in a channel and in two conversations that share A.
	if rec := f.do(t, http.MethodPost, "/v1/channels/general/messages", a.tok, `{"body":"harbor lights one"}`); rec.Code != http.StatusCreated {
		t.Fatalf("channel post: %d %s", rec.Code, rec.Body)
	}
	first := post(conv.ID, a, "harbor lights one")
	second := post(conv.ID, b, "harbor lights two")
	removed := post(conv.ID, a, "harbor lights removed")
	third := post(conv.ID, b, "harbor lights three")
	post(conv.ID, a, "unrelated text")
	elsewhere := post(other.ID, a, "harbor lights one")
	if rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/dms/%d/messages/%d", conv.ID, removed.ID), a.tok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}

	search := func(t *testing.T, who dmMember, convID int64, query string) schema.SearchDMMessagesResponseV1 {
		t.Helper()
		rec := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/search?%s", convID, query), who.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("search %s: %d %s", query, rec.Code, rec.Body)
		}
		var page schema.SearchDMMessagesResponseV1
		dmDecode(t, rec, &page)
		if err := page.Validate(); err != nil {
			t.Fatal(err)
		}
		return page
	}
	ids := func(page schema.SearchDMMessagesResponseV1) []int64 {
		out := make([]int64, len(page.Messages))
		for i, m := range page.Messages {
			out[i] = m.ID
		}
		return out
	}

	before, err := f.srv.store.ListAuditEvents(ctx, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		who   dmMember
		conv  int64
		query string
		want  []int64
		next  int64
	}{
		{"author", a, conv.ID, "q=harbor+lights", []int64{third.ID, second.ID, first.ID}, 0},
		{"peer", b, conv.ID, "q=harbor", []int64{third.ID, second.ID, first.ID}, 0},
		{"every word", b, conv.ID, "q=lights+two", []int64{second.ID}, 0},
		{"removed never matches", a, conv.ID, "q=removed", []int64{}, 0},
		{"no match", a, conv.ID, "q=absent", []int64{}, 0},
		{"other conversation", c, other.ID, "q=harbor", []int64{elsewhere.ID}, 0},
		{"first page", a, conv.ID, "q=harbor&limit=2", []int64{third.ID, second.ID}, second.ID},
		{"second page", a, conv.ID, fmt.Sprintf("q=harbor&limit=2&before=%d", second.ID), []int64{first.ID}, 0},
		{"exact page", a, conv.ID, "q=harbor&limit=3", []int64{third.ID, second.ID, first.ID}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			page := search(t, tt.who, tt.conv, tt.query)
			if got := ids(page); !slices.Equal(got, tt.want) || page.NextBefore != tt.next {
				t.Errorf("ids %v next_before %d, want %v next_before %d", got, page.NextBefore, tt.want, tt.next)
			}
			for _, m := range page.Messages {
				if m.ConversationID != tt.conv || m.Removed {
					t.Errorf("result outside the conversation or removed: %+v", m)
				}
			}
		})
	}
	after, err := f.srv.store.ListAuditEvents(ctx, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("search wrote %d audit rows: %+v", len(after)-len(before), after[len(before):])
	}

	t.Run("parameter errors match channel search", func(t *testing.T) {
		for _, query := range []string{"", "q=", "q=+++", "q=x&before=-1",
			"q=x&before=abc", "q=x&limit=0", "q=x&limit=101", "q=x&limit=abc",
			"q=" + strings.Repeat("q", maxSearchQueryBytes+1)} {
			channel := f.do(t, http.MethodGet, "/v2/channels/general/messages/search?"+query, a.tok, "")
			dm := f.do(t, http.MethodGet, fmt.Sprintf("/v1/dms/%d/search?%s", conv.ID, query), a.tok, "")
			if channel.Code != http.StatusBadRequest || dm.Code != channel.Code || dm.Body.String() != channel.Body.String() {
				t.Errorf("%q: dm %d %s, channel %d %s", query, dm.Code, dm.Body, channel.Code, channel.Body)
			}
		}
	})

	t.Run("channel search finds no DM", func(t *testing.T) {
		rec := f.do(t, http.MethodGet, "/v2/channels/general/messages/search?q=harbor+lights", a.tok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("channel search: %d %s", rec.Code, rec.Body)
		}
		var page schema.SearchMessagesResponseV2
		dmDecode(t, rec, &page)
		if len(page.Messages) != 1 || page.Messages[0].Body != "harbor lights one" {
			t.Errorf("channel search = %s, want the channel message alone", rec.Body)
		}
	})
}
