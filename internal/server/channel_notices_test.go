package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Channel notices (issue #3189, SB3a; server-chatbots.md §2.5): the four
// server-written notices, each in its change's transaction; what a notice is
// not (a message anyone edits, removes, reacts to, replies to, or a bot's
// trigger); and who reads them.

// noticeDB opens the fixture's database underneath the store, for the
// statements a test makes directly.
func noticeDB(t *testing.T, srv *Server) *sql.DB {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("the fixture's database path is not recorded")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// allNotices is every notice of channelID after after, read with no reader
// (as with authentication off).
func (w *botWorld) allNotices(t *testing.T, channelID, after int64) []schema.ChannelNoticeV1 {
	t.Helper()
	page, err := w.srv.store.ListChannelNotices(context.Background(), channelID, store.Reader{}, after, schema.MaxChannelNoticesPage)
	if err != nil {
		t.Fatal(err)
	}
	return page.Notices
}

// lastNoticeID is the newest notice id of #general.
func (w *botWorld) lastNoticeID(t *testing.T) int64 {
	t.Helper()
	id, err := w.srv.store.LatestChannelNoticeID(context.Background(), w.general.ID)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func noticeKinds(ns []schema.ChannelNoticeV1) map[schema.ChannelNoticeKind]int {
	out := map[schema.ChannelNoticeKind]int{}
	for _, n := range ns {
		out[n.Kind]++
	}
	return out
}

// newBot makes name an agent with the server bot manifest for #general and an
// enabled, self-hosted profile, in no channel: making it a bot writes no
// notice.
func (w *botWorld) newBot(t *testing.T, name string) store.Principal {
	t.Helper()
	ctx := context.Background()
	p, err := w.srv.store.CreatePrincipal(ctx, store.PrincipalAgent, name)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.srv.store.PutAgentManifest(ctx, "system", p.ID, botTestManifest(w.general.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.store.PutBotProfile(ctx, "system", p.ID, botTestProfile(true), w.srv.now()); err != nil {
		t.Fatal(err)
	}
	return p
}

// hostedOptIn makes helper a hosted bot and opts #general in to it.
func (w *botWorld) hostedOptIn(t *testing.T) {
	t.Helper()
	hosted := botTestProfile(true)
	hosted.ProviderLocality = schema.BotLocalityHosted
	hosted.ProviderEndpoint = "https://api.example.com"
	hosted.ProviderRetention = "kept 30 days"
	res, err := w.srv.store.PutBotProfile(context.Background(), "system", w.helper.ID, hosted, w.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"bots":"any","hosted_opt_ins":[{"bot_id":%d,"provider_id":%q}]}`, w.helper.ID, res.Profile.ProviderID)
	if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, body); rec.Code != http.StatusOK {
		t.Fatalf("opt in = %d %s", rec.Code, rec.Body)
	}
}

// noticeEvent is one of the four changes that write a notice, made through
// the REST route a person uses.
type noticeEvent struct {
	name string
	// setup runs before the notices are counted.
	setup func(t *testing.T, w *botWorld)
	act   func(t *testing.T, w *botWorld) int
	// audit is the action of the audit row written beside the notice.
	audit string
	// want counts the notices the act writes in #general, by kind.
	want map[schema.ChannelNoticeKind]int
	// changed reports whether the act's change is in the store.
	changed func(t *testing.T, w *botWorld) bool
}

func noticeEvents() []noticeEvent {
	ctx := context.Background()
	var scribe store.Principal
	model := func(t *testing.T, w *botWorld) bool {
		p, err := w.srv.store.BotProfile(ctx, w.helper.ID)
		if err != nil {
			t.Fatal(err)
		}
		return p.Model == "llama3.2:3b"
	}
	return []noticeEvent{
		{
			name:  "a profiled bot joins",
			setup: func(t *testing.T, w *botWorld) { scribe = w.newBot(t, "scribe") },
			act: func(t *testing.T, w *botWorld) int {
				return w.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/general/members/%d", scribe.ID), w.rootTok, "").Code
			},
			audit: store.AuditMemberAdded,
			want:  map[schema.ChannelNoticeKind]int{schema.ChannelNoticeBotJoined: 1},
			changed: func(t *testing.T, w *botWorld) bool {
				in, err := w.srv.store.IsChannelMember(ctx, w.general.ID, scribe.ID)
				if err != nil {
					t.Fatal(err)
				}
				return in
			},
		},
		{
			name: "a bot's disclosure changes",
			act: func(t *testing.T, w *botWorld) int {
				req := botTestProfile(true)
				req.Model = "llama3.2:3b"
				return w.putProfile(t, w.helper.ID, req).Code
			},
			audit:   schema.AuditActionBotProfileReplaced,
			want:    map[schema.ChannelNoticeKind]int{schema.ChannelNoticeBotDisclosureChanged: 1},
			changed: model,
		},
		{
			name: "the channel bot policy changes",
			act: func(t *testing.T, w *botWorld) int {
				return w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"off"}`).Code
			},
			audit: schema.AuditActionBotChannelPolicyChanged,
			want:  map[schema.ChannelNoticeKind]int{schema.ChannelNoticeBotPolicyChanged: 1},
			changed: func(t *testing.T, w *botWorld) bool {
				p, err := w.srv.store.ChannelBotPolicy(ctx, w.general.ID)
				if err != nil {
					t.Fatal(err)
				}
				return p.Bots == schema.ChannelBotsOff
			},
		},
		{
			// A new endpoint is a new provider_id, which voids the opt-in,
			// and a disclosed field, which moves disclosure_version: one
			// notice of each.
			name:  "a provider_id change voids a hosted opt-in",
			setup: func(t *testing.T, w *botWorld) { w.hostedOptIn(t) },
			act: func(t *testing.T, w *botWorld) int {
				req := botTestProfile(true)
				req.ProviderLocality = schema.BotLocalityHosted
				req.ProviderEndpoint = "https://api.example.org"
				req.ProviderRetention = "kept 30 days"
				return w.putProfile(t, w.helper.ID, req).Code
			},
			audit: schema.AuditActionBotProfileReplaced,
			want: map[schema.ChannelNoticeKind]int{
				schema.ChannelNoticeBotOptInVoided:       1,
				schema.ChannelNoticeBotDisclosureChanged: 1,
			},
			changed: func(t *testing.T, w *botWorld) bool {
				p, err := w.srv.store.ChannelBotPolicy(ctx, w.general.ID)
				if err != nil {
					t.Fatal(err)
				}
				return len(p.HostedOptIns) == 0
			},
		},
	}
}

// Each of the four changes writes exactly its notice in the channel, beside
// its audit row; the notice is well-formed, names the bot and reads as its
// body says. A request that changes nothing writes none.
func TestChannelNoticesPostedPerEvent(t *testing.T) {
	for _, ev := range noticeEvents() {
		t.Run(ev.name, func(t *testing.T) {
			w := newBotWorld(t)
			if ev.setup != nil {
				ev.setup(t, w)
			}
			before := w.lastNoticeID(t)
			audits := countAction(w.audit(t), ev.audit)
			if code := ev.act(t, w); code/100 != 2 {
				t.Fatalf("act = %d", code)
			}
			got := w.allNotices(t, w.general.ID, before)
			if kinds := noticeKinds(got); fmt.Sprint(kinds) != fmt.Sprint(ev.want) {
				t.Fatalf("notices %v, want %v", kinds, ev.want)
			}
			if n := countAction(w.audit(t), ev.audit) - audits; n < 1 {
				t.Errorf("%d new %s audit rows, want at least 1", n, ev.audit)
			}
			for _, n := range got {
				if err := n.Validate(); err != nil {
					t.Errorf("notice %+v: %v", n, err)
				}
				if n.ChannelID != w.general.ID {
					t.Errorf("notice in channel %d, want #general", n.ChannelID)
				}
				if n.Kind != schema.ChannelNoticeBotPolicyChanged && !strings.Contains(n.Body, "helper") && !strings.Contains(n.Body, "scribe") {
					t.Errorf("notice body %q names no bot", n.Body)
				}
			}
			if !ev.changed(t, w) {
				t.Error("the change is not in the store")
			}
		})
	}
	t.Run("changes that disclose nothing new write nothing", func(t *testing.T) {
		w := newBotWorld(t)
		before := w.lastNoticeID(t)
		// The trigger is not disclosed; the policy restated is no change.
		req := botTestProfile(true)
		req.Trigger = schema.BotTriggerAll
		if rec := w.putProfile(t, w.helper.ID, req); rec.Code != http.StatusOK {
			t.Fatalf("put profile = %d %s", rec.Code, rec.Body)
		}
		for i := 0; i < 2; i++ {
			if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"any"}`); rec.Code != http.StatusOK {
				t.Fatalf("put policy = %d %s", rec.Code, rec.Body)
			}
		}
		if got := noticeKinds(w.allNotices(t, w.general.ID, before)); fmt.Sprint(got) != fmt.Sprint(map[schema.ChannelNoticeKind]int{schema.ChannelNoticeBotPolicyChanged: 1}) {
			t.Errorf("notices %v, want the one policy change", got)
		}
		// An agent with no profile joining is no bot joining.
		other, err := w.srv.store.CreatePrincipal(context.Background(), store.PrincipalAgent, "plainagent")
		if err != nil {
			t.Fatal(err)
		}
		mid := w.lastNoticeID(t)
		if _, err := w.srv.store.AddChannelMember(context.Background(), "system", w.general.ID, other.ID, 0); err != nil {
			t.Fatal(err)
		}
		if got := w.allNotices(t, w.general.ID, mid); len(got) != 0 {
			t.Errorf("an unprofiled agent's join wrote %+v", got)
		}
	})
	t.Run("attaching a profile to an agent already in the channel", func(t *testing.T) {
		// newBotFixture leaves helper an agent in #general with no profile.
		f := newBotFixture(t)
		w := &botWorld{botFixture: f}
		f.profile(t, true)
		got := w.allNotices(t, f.general.ID, 0)
		if len(got) != 1 || got[0].Kind != schema.ChannelNoticeBotJoined || got[0].BotID != f.helper.ID || got[0].DisclosureVersion != 1 {
			t.Fatalf("notices %+v, want one bot_joined for helper at disclosure 1", got)
		}
	})
}

// A change that rolls back leaves no notice, and a notice that cannot be
// written rolls its change back: each is in the other's transaction, with
// the audit row.
func TestChannelNoticesRollBackWithTheirChange(t *testing.T) {
	for _, ev := range noticeEvents() {
		for _, fail := range []struct {
			name, trigger string
		}{
			{"the audit row fails", failOnAudit("inject_notice_audit", ev.audit)},
			{"the notice fails", `CREATE TRIGGER inject_notice_write BEFORE INSERT ON channel_notices
				BEGIN SELECT RAISE(ABORT, 'injected failure'); END`},
		} {
			t.Run(ev.name+", "+fail.name, func(t *testing.T) {
				w := newBotWorld(t)
				if ev.setup != nil {
					ev.setup(t, w)
				}
				before := w.lastNoticeID(t)
				audits := countAction(w.audit(t), ev.audit)
				name := strings.Fields(fail.trigger)[2]
				injectFailure(t, w.srv, name, fail.trigger)
				if code := ev.act(t, w); code/100 == 2 {
					t.Fatalf("act = %d, want a failure", code)
				}
				if got := w.allNotices(t, w.general.ID, before); len(got) != 0 {
					t.Errorf("notices %+v after a rollback, want none", got)
				}
				if n := countAction(w.audit(t), ev.audit) - audits; n != 0 {
					t.Errorf("%d new %s audit rows after a rollback", n, ev.audit)
				}
				if ev.changed(t, w) {
					t.Error("the change was stored")
				}
			})
		}
	}
}

// A notice is no message: no route that edits, removes, reacts to or
// replies to a message reaches it, whoever asks (the owner included), and
// the store refuses to change or delete one.
func TestChannelNoticesAreNotMessages(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	db := noticeDB(t, w.srv)
	// Write notices until one has an id that no message has, so each
	// route is asked about a notice and nothing else.
	var maxMessage int64
	if err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(id), 0) FROM messages").Scan(&maxMessage); err != nil {
		t.Fatal(err)
	}
	policies := []string{`{"bots":"off"}`, `{"bots":"any"}`}
	for i := 0; w.lastNoticeID(t) <= maxMessage; i++ {
		if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, policies[i%2]); rec.Code != http.StatusOK {
			t.Fatalf("put policy = %d %s", rec.Code, rec.Body)
		}
	}
	id := w.lastNoticeID(t)
	path := fmt.Sprintf("/v2/channels/general/messages/%d", id)
	for _, tt := range []struct {
		name, method, path, body string
	}{
		{"edit", http.MethodPut, path + "/body", `{"body":"rewritten"}`},
		{"moderator removal", http.MethodDelete, path, ""},
		{"author removal", http.MethodDelete, path + "/own", ""},
		{"reaction", http.MethodPut, path + "/reactions/%F0%9F%91%8D", ""},
		{"reactions read", http.MethodGet, path + "/reactions", ""},
		{"revisions", http.MethodGet, path + "/revisions", ""},
		{"thread reply", http.MethodPost, "/v2/channels/general/messages", fmt.Sprintf(`{"body":"a reply","thread_root_id":%d}`, id)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, tok := range []string{w.rootTok, w.aliceTok} {
				if rec := w.do(t, tt.method, tt.path, tok, tt.body); rec.Code/100 == 2 {
					t.Errorf("%s %s = %d %s, want a refusal", tt.method, tt.path, rec.Code, rec.Body)
				}
			}
		})
	}
	var replies int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM messages WHERE thread_root_id = ?", id).Scan(&replies); err != nil {
		t.Fatal(err)
	}
	if replies != 0 {
		t.Errorf("%d messages reply to notice %d", replies, id)
	}
	for _, stmt := range []string{
		"UPDATE channel_notices SET bots = 'any' WHERE id = ?",
		"UPDATE channel_notices SET created_at = created_at + 1 WHERE id = ?",
		"DELETE FROM channel_notices WHERE id = ?",
	} {
		if _, err := db.ExecContext(ctx, stmt, id); err == nil || !strings.Contains(err.Error(), "channel notice") {
			t.Errorf("%s = %v, want the store's refusal", stmt, err)
		}
	}
	if got := w.allNotices(t, w.general.ID, id-1); len(got) != 1 || got[0].ID != id {
		t.Errorf("notice %d after the refused writes = %+v", id, got)
	}
}

// A notice never reaches a profiled bot as a trigger (extending SB3's frame
// gate tests): with the bot listening to every channel-wide message
// (trigger all, always_on), a bot joining, a disclosure change and the bot's
// own join notice send it nothing; only the real message after them is a
// frame, and its context holds no notice. The bot is refused the notices
// route, and the events socket stays refused (TestBotStreamAdmission).
func TestChannelNoticesNeverReachABot(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	all := botTestProfile(true)
	all.Trigger = schema.BotTriggerAll
	if _, err := w.srv.store.PutBotProfile(ctx, "system", w.helper.ID, all, w.srv.now()); err != nil {
		t.Fatal(err)
	}
	if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"any","always_on":true}`); rec.Code != http.StatusOK {
		t.Fatalf("put policy = %d %s", rec.Code, rec.Body)
	}
	rev, err := w.srv.store.BotProfile(ctx, w.helper.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.rev = rev.Revision
	w.srv.botSweepInterval = 30 * time.Millisecond
	base := wsTestServer(t, w.srv)
	frames := w.botSocket(t, base)
	time.Sleep(50 * time.Millisecond) // the socket is admitted

	before := w.lastNoticeID(t)
	scribe := w.newBot(t, "scribe")
	if rec := w.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/general/members/%d", scribe.ID), w.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("add scribe = %d %s", rec.Code, rec.Body)
	}
	if got := w.allNotices(t, w.general.ID, before); len(got) != 1 {
		t.Fatalf("notices %+v, want scribe's join", got)
	}
	marker := w.post(t, w.aliceTok, schema.PostMessageRequestV2{Body: "after the notice"})

	got := collect(frames, 300*time.Millisecond)
	if ids := frameIDs(got); len(ids) != 1 || ids[marker.ID] != 1 {
		t.Errorf("bot frames %v, want only the message %d", ids, marker.ID)
	}
	for _, m := range got {
		if strings.Contains(m.Body, "server bot") {
			t.Errorf("a notice's text reached the bot: %+v", m)
		}
	}
	rec := w.context(t, marker.ID, fmt.Sprintf("limit=50&revision=%d", w.rev))
	if rec.Code != http.StatusOK {
		t.Fatalf("context = %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "server bot") || strings.Contains(rec.Body.String(), schema.ChannelNoticeSchemaV1) {
		t.Errorf("the context holds a notice: %s", rec.Body)
	}
	assertErrorBody(t, w.do(t, http.MethodGet, "/v1/channels/general/notices", w.helperTok, ""), http.StatusForbidden, schema.ErrorCodeBotRoute)
}

// Notices are the channel's live members': a member reads them, a
// non-member (a stranger, an operator in no channel) is told the channel is
// not found, and a member held to a history bound (a guest) reads only those
// written since it joined. Pages run oldest first.
func TestChannelNoticesVisibility(t *testing.T) {
	w := newBotWorld(t)
	ctx := context.Background()
	read := func(tok, query string) (*schema.ListChannelNoticesResponseV1, int) {
		rec := w.do(t, http.MethodGet, "/v1/channels/general/notices"+query, tok, "")
		if rec.Code != http.StatusOK {
			return nil, rec.Code
		}
		var out schema.ListChannelNoticesResponseV1
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if err := out.Validate(); err != nil {
			t.Fatalf("page %s: %v", rec.Body, err)
		}
		return &out, rec.Code
	}
	// helper's join (newBotWorld) is the first notice.
	page, code := read(w.aliceTok, "")
	if page == nil || len(page.Notices) != 1 || page.Notices[0].Kind != schema.ChannelNoticeBotJoined {
		t.Fatalf("alice reads %+v (%d), want helper's join", page, code)
	}
	for _, tt := range []struct {
		name, tok string
	}{{"stranger", w.strangerTok}, {"operator in no channel", w.opTok}} {
		if _, code := read(tt.tok, ""); code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", tt.name, code)
		}
	}
	if _, code := read("", ""); code != http.StatusUnauthorized {
		t.Errorf("no credential = %d, want 401", code)
	}

	// A guest admitted now reads none of the notices written before it.
	time.Sleep(5 * time.Millisecond)
	g, err := w.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "latecomer", Origin: schema.GuestOriginAddress,
		Channels: []int64{w.general.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if page, code := read(g.Token, ""); page == nil || len(page.Notices) != 0 {
		t.Fatalf("a new guest reads %+v (%d), want no earlier notice", page, code)
	}
	if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"off"}`); rec.Code != http.StatusOK {
		t.Fatalf("put policy = %d %s", rec.Code, rec.Body)
	}
	if page, _ := read(g.Token, ""); page == nil || len(page.Notices) != 1 || page.Notices[0].Kind != schema.ChannelNoticeBotPolicyChanged {
		t.Errorf("the guest reads %+v, want the policy change made after it joined", page)
	}

	// Paging: limit 1 gives next_after, oldest first.
	page, _ = read(w.aliceTok, "?limit=1")
	if page == nil || len(page.Notices) != 1 || page.NextAfter != page.Notices[0].ID {
		t.Fatalf("first page %+v", page)
	}
	next, _ := read(w.aliceTok, fmt.Sprintf("?limit=1&after=%d", page.NextAfter))
	if next == nil || len(next.Notices) != 1 || next.Notices[0].ID <= page.Notices[0].ID || next.Notices[0].Kind != schema.ChannelNoticeBotPolicyChanged {
		t.Fatalf("second page %+v", next)
	}
	for _, q := range []string{"?limit=0", "?limit=201", "?limit=x", "?after=-1"} {
		assertErrorBody(t, w.do(t, http.MethodGet, "/v1/channels/general/notices"+q, w.aliceTok, ""), http.StatusBadRequest, "invalid_request")
	}
}

// The events socket sends each new notice of its channel once, as
// conch.channel_notice.v1, and none written before it opened.
func TestChannelNoticesOnEventsSocket(t *testing.T) {
	w := newBotWorld(t)
	base := wsTestServer(t, w.srv)
	conn := dialBot(t, base+"/v1/events/ws?channel=general", w.aliceTok)
	notices := make(chan schema.ChannelNoticeV1, 16)
	go func() {
		defer close(notices)
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var head struct {
				Schema string `json:"schema"`
			}
			if json.Unmarshal(data, &head) != nil || head.Schema != schema.ChannelNoticeSchemaV1 {
				continue
			}
			var n schema.ChannelNoticeV1
			if err := json.Unmarshal(data, &n); err != nil {
				t.Errorf("decode notice %s: %v", data, err)
				continue
			}
			notices <- n
		}
	}()
	wait := func(want schema.ChannelNoticeKind) schema.ChannelNoticeV1 {
		t.Helper()
		select {
		case n := <-notices:
			if n.Kind != want || n.Validate() != nil {
				t.Fatalf("notice %+v, want a valid %s", n, want)
			}
			return n
		case <-time.After(5 * time.Second):
			t.Fatalf("no %s notice on the events socket", want)
		}
		return schema.ChannelNoticeV1{}
	}
	if rec := w.do(t, http.MethodPut, "/v1/channels/general/bot-policy", w.rootTok, `{"bots":"off"}`); rec.Code != http.StatusOK {
		t.Fatalf("put policy = %d %s", rec.Code, rec.Body)
	}
	policy := wait(schema.ChannelNoticeBotPolicyChanged)
	scribe := w.newBot(t, "scribe")
	if rec := w.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/general/members/%d", scribe.ID), w.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("add scribe = %d %s", rec.Code, rec.Body)
	}
	joined := wait(schema.ChannelNoticeBotJoined)
	if joined.BotID != scribe.ID || joined.ID <= policy.ID {
		t.Errorf("join notice %+v after %+v", joined, policy)
	}
	select {
	case n := <-notices:
		t.Errorf("an extra notice %+v (helper's join, before the socket, must not be sent)", n)
	case <-time.After(200 * time.Millisecond):
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
}
