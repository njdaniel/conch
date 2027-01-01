package server

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Typing signals (issue #1829). The one rule: nobody outside a draft's
// audience may learn that the draft exists. Every table below holds people
// and agents alike.

func (f *scopedFixture) postTyping(t *testing.T, who, body string) wireResult {
	t.Helper()
	return f.callREST(t, "POST", "/v2/channels/ops/typing", f.p(who).token, body)
}

func (f *scopedFixture) mustType(t *testing.T, who, body string) {
	t.Helper()
	if res := f.postTyping(t, who, body); res != (wireResult{status: http.StatusNoContent}) {
		t.Fatalf("%s typing %s = %+v, want an empty 204", who, body, res)
	}
}

// fullAgent adds axel, an agent that may read and post anywhere in ops.
func (f *scopedFixture) fullAgent(t *testing.T) {
	t.Helper()
	const name = "axel"
	f.add(t, name, store.PrincipalAgent, true)
	f.manifest(t, name, nil, schema.ChannelPermissionRead, schema.ChannelPermissionPost, schema.ChannelPermissionPostNet,
		schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent)
}

// typingWatch is one events socket of ops for each of some principals.
type typingWatch struct {
	f     *scopedFixture
	conns map[string]*eventsClient
}

func (f *scopedFixture) watchTyping(t *testing.T, names ...string) *typingWatch {
	t.Helper()
	w := &typingWatch{f: f, conns: map[string]*eventsClient{}}
	for _, name := range names {
		w.conns[name] = dialEvents(t, f.base, "/v1/events/ws?channel=ops", f.p(name).token)
	}
	w.since(t)
	return w
}

// since returns every frame each socket was sent since the last call. A
// channel frame is owed to every socket twice, one after the other has
// arrived: what the server had queued for a socket before the first is
// written before the second.
func (w *typingWatch) since(t *testing.T) map[string][]eventFrame {
	t.Helper()
	got := map[string][]eventFrame{}
	for range 2 {
		w.f.srv.events.notifyChannel(w.f.ops.ID, eventRef{kind: eventChannel, id: w.f.ops.ID})
		for name, conn := range w.conns {
			frames := conn.until("a channel frame", func(fr eventFrame) bool { return fr.schema == schema.ChannelSchemaV1 })
			got[name] = append(got[name], frames[:len(frames)-1]...)
		}
	}
	return got
}

// wantTyping fails unless exactly the named sockets were sent one typing
// frame, as want makes it, and no socket was sent anything else at all.
func (w *typingWatch) wantTyping(t *testing.T, to []string, want func(schema.TypingV1) error) {
	t.Helper()
	for name, frames := range w.since(t) {
		if !slices.Contains(to, name) {
			if len(frames) != 0 {
				t.Errorf("%s is outside the audience and was sent %v", name, frames)
			}
			continue
		}
		if len(frames) != 1 || frames[0].schema != schema.TypingSchemaV1 {
			t.Errorf("%s was sent %v, want one typing frame", name, frames)
			continue
		}
		if err := want(frames[0].typing); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func typingFrom(author, channel, root int64) func(schema.TypingV1) error {
	return func(got schema.TypingV1) error {
		left := got.ExpiresInMS
		got.ExpiresInMS = 0
		want := schema.TypingV1{Schema: schema.TypingSchemaV1, ChannelID: channel, PrincipalID: author, ThreadRootID: root}
		if got != want || left <= 0 || left > typingExpiry.Milliseconds() {
			return fmt.Errorf("frame %+v expiring in %d ms, want %+v within %v", got, left, want, typingExpiry)
		}
		return nil
	}
}

func typingStopped(author, channel, root int64) func(schema.TypingV1) error {
	return func(got schema.TypingV1) error {
		want := schema.TypingV1{Schema: schema.TypingSchemaV1, ChannelID: channel, PrincipalID: author, ThreadRootID: root}
		if got != want {
			return fmt.Errorf("frame %+v, want %+v", got, want)
		}
		return nil
	}
}

// Each draft is shown to those who would be sent it as a message, and nobody
// else is sent a frame of any kind.
func TestTypingReachesExactlyTheAudience(t *testing.T) {
	f := newScopedFixture(t)
	f.fullAgent(t)
	f.seat(t, "net1", "axel", schema.NetRoleMember)
	wideRoot := f.mustPost(t, "olga", `{"body":"root"}`)
	whisperRoot := f.mustPost(t, "ann", `{"body":"root",`+whisperAudience(f.p("olga").ID, f.p("aria").ID)+`}`)
	netRoot := f.mustPost(t, "ann", `{"body":"root",`+netAudience(f.net1.ID)+`}`)
	// wes joins the net after the root, and dina leaves it: neither is sent a
	// reply to the root, so neither hears of one being written.
	f.seat(t, "net1", "wes", schema.NetRoleMember)
	if _, err := f.srv.store.RemoveNetMember(context.Background(), "system", f.ops.ID, "net1", f.p("dina").ID); err != nil {
		t.Fatal(err)
	}
	everyone := []string{"ann", "nina", "mona", "wes", "olga", "dina", "aria", "axel"}
	but := func(who string) []string {
		return slices.DeleteFunc(slices.Clone(everyone), func(n string) bool { return n == who })
	}
	w := f.watchTyping(t, everyone...)

	thread := func(root int64) string { return fmt.Sprintf(`"thread_root_id":%d`, root) }
	tests := []struct {
		name, who, body string
		root            int64
		to              []string
	}{
		{"a person, to the channel", "ann", "", 0, but("ann")},
		{"an agent, to the channel", "axel", "", 0, but("axel")},
		{"a person, to a net", "ann", netAudience(f.net1.ID), 0, []string{"nina", "mona", "aria", "axel", "wes"}},
		{"an agent, to a net", "axel", netAudience(f.net1.ID), 0, []string{"ann", "nina", "mona", "aria", "wes"}},
		{"a person, to another net", "nina", netAudience(f.net2.ID), 0, []string{"wes"}},
		{"a person whispers to a person", "ann", whisperAudience(f.p("olga").ID), 0, []string{"olga"}},
		{"a person whispers to an agent", "ann", whisperAudience(f.p("aria").ID), 0, []string{"aria"}},
		{"an agent whispers to a person", "axel", whisperAudience(f.p("olga").ID), 0, []string{"olga"}},
		{"an agent whispers to an agent and a person", "axel", whisperAudience(f.p("aria").ID, f.p("wes").ID), 0, []string{"aria", "wes"}},
		{"a person, in a channel thread", "ann", thread(wideRoot), wideRoot, but("ann")},
		{"an agent, in a channel thread", "axel", thread(wideRoot), wideRoot, but("axel")},
		{"in a whisper's thread", "olga", thread(whisperRoot), whisperRoot, []string{"ann", "aria"}},
		{"in a net's thread", "nina", thread(netRoot), netRoot, []string{"ann", "mona", "aria", "axel"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			author := f.p(tt.who).ID
			f.mustType(t, tt.who, "{"+tt.body+"}")
			w.wantTyping(t, tt.to, typingFrom(author, f.ops.ID, tt.root))
			stopped := `{"stopped":true}`
			if tt.body != "" {
				stopped = "{" + tt.body + `,"stopped":true}`
			}
			f.mustType(t, tt.who, stopped)
			w.wantTyping(t, tt.to, typingStopped(author, f.ops.ID, tt.root))
		})
	}
	if seen := f.rec.seen(); !slices.Equal(seen, []int64{wideRoot}) {
		t.Errorf("the Broadcaster was handed %v, want the one channel-wide post", seen)
	}
}

// A signal nobody hears and one that is told to the whole net answer the same.
func TestTypingAnswerSaysNothing(t *testing.T) {
	f := newScopedFixture(t)
	headers := func(body string) string {
		rec := f.do(t, "POST", "/v2/channels/ops/typing", f.p("ann").token, body)
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("%s = %d %s", body, rec.Code, rec.Body)
		}
		h := rec.Header().Clone()
		h.Del(schema.RequestIDHeader) // random in every answer
		return fmt.Sprint(h)
	}
	whisper := "{" + whisperAudience(f.p("olga").ID) + "}"
	alone := headers(whisper) // nobody has a socket open
	if dropped := headers(whisper); dropped != alone {
		t.Errorf("a dropped signal answers %s, an accepted one %s", dropped, alone)
	}
	f.watchTyping(t, "ann", "olga", "nina")
	if heard := headers("{" + whisperAudience(f.p("nina").ID) + "}"); heard != alone {
		t.Errorf("a signal somebody was told of answers %s, one nobody was %s", heard, alone)
	}
	if never := headers(`{"stopped":true}`); never != alone {
		t.Errorf("a stop of nothing answers %s, want %s", never, alone)
	}
}

// Whatever refuses the post refuses the signal, in the same words. A person's
// refusal writes nothing; an agent's is audited as the post's is.
func TestTypingRefusedAsThePost(t *testing.T) {
	f := newScopedFixture(t)
	ctx := context.Background()
	f.fullAgent(t)
	f.add(t, "reader", store.PrincipalAgent, true)
	f.manifest(t, "reader", nil, schema.ChannelPermissionRead)
	wideRoot := f.mustPost(t, "ann", `{"body":"x"}`)
	whisperRoot := f.mustPost(t, "ann", `{"body":"x",`+whisperAudience(f.p("olga").ID)+`}`)
	reply := f.mustPost(t, "ann", fmt.Sprintf(`{"body":"x","thread_root_id":%d}`, f.mustPost(t, "ann", `{"body":"x"}`)))
	removed := f.mustPost(t, "ann", `{"body":"x"}`)
	if _, err := f.srv.store.RemoveMessage(ctx, f.ops.ID, store.Reader{Scoped: true, PrincipalID: f.root.ID}, removed, "system", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	guest, err := f.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "Pat", Origin: schema.GuestOriginAddress,
		Channels: []int64{f.ops.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	f.people["guest"] = &person{Principal: guest.Principal, token: guest.Token}
	db := openTestDB(t, f.srv)
	exec := func(query string) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, f.ops.ID); err != nil {
			t.Fatal(err)
		}
	}
	thread := func(id int64) string { return fmt.Sprintf(`"thread_root_id":%d`, id) }

	type attempt struct {
		name, who, body string
		status          int
		// ownAudit: the post writes a row that the signal, a person's, does not.
		ownAudit bool
	}
	run := func(t *testing.T, channel string, tests []attempt) {
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				post := `{"body":"x"}`
				if tt.body != "" {
					post = `{"body":"x",` + tt.body + `}`
				}
				rows := func() int { return len(f.audit(t)) }
				before := rows()
				want := f.callREST(t, "POST", "/v2/channels/"+channel+"/messages", f.p(tt.who).token, post)
				posted := rows()
				got := f.callREST(t, "POST", "/v2/channels/"+channel+"/typing", f.p(tt.who).token, "{"+tt.body+"}")
				signalled := rows()
				if got != want || got.status != tt.status {
					t.Errorf("typing = %+v\npost   = %+v\nwant both %d", got, want, tt.status)
				}
				agent := f.p(tt.who).Kind == store.PrincipalAgent
				switch wrote := signalled - posted; {
				case !agent && wrote != 0:
					t.Errorf("a person's refused signal wrote %d audit rows", wrote)
				case agent && wrote != posted-before:
					t.Errorf("the agent's refused signal wrote %d audit rows, its post %d", wrote, posted-before)
				case !agent && !tt.ownAudit && posted != before:
					t.Errorf("the refused post wrote %d audit rows; the table says none", posted-before)
				}
			})
		}
	}

	run(t, "ops", []attempt{
		{name: "not in the channel", who: "nora", status: 404},
		{name: "an agent not in the channel", who: "nomad", status: 404},
		{name: "not in the channel, a whisper", who: "nora", body: whisperAudience(f.p("wes").ID), status: 404},
		{name: "not in the channel, a net", who: "nora", body: netAudience(f.net1.ID), status: 404},
		{name: "not in the channel, a thread", who: "nora", body: thread(reply), status: 404},
		{name: "not on the net", who: "olga", body: netAudience(f.net1.ID), status: 404},
		{name: "an agent not on the net", who: "axel", body: netAudience(f.net1.ID), status: 404},
		{name: "no such net", who: "olga", body: netAudience(9999), status: 404},
		{name: "a monitor of the net", who: "mona", body: netAudience(f.net1.ID), status: 403},
		{name: "a whisper to an outsider", who: "olga", body: whisperAudience(f.p("nora").ID), status: 400},
		{name: "a whisper to nobody there is", who: "axel", body: whisperAudience(99999), status: 400},
		{name: "a whisper to oneself", who: "olga", body: whisperAudience(f.p("olga").ID), status: 400},
		{name: "an unknown audience", who: "olga", body: `"audience":{"kind":"channel"}`, status: 400},
		{name: "a thread and an audience", who: "ann", body: thread(whisperRoot) + "," + netAudience(f.net1.ID), status: 400},
		{name: "a thread of a whisper scoped away", who: "nina", body: thread(whisperRoot), status: 404},
		{name: "an agent, a thread of a whisper scoped away", who: "axel", body: thread(whisperRoot), status: 404},
		{name: "a thread nobody started", who: "nina", body: thread(ghostID), status: 404},
		{name: "a reply as the root", who: "ann", body: thread(reply), status: 404},
		{name: "a removed root", who: "ann", body: thread(removed), status: 404},
		{name: "a guest whispers", who: "guest", body: whisperAudience(f.p("ann").ID), status: 403, ownAudit: true},
		{name: "a guest, a thread from before the visit", who: "guest", body: thread(whisperRoot), status: 404},
		{name: "an agent that may only read", who: "reader", status: 403},
		{name: "an agent that may only read, a thread", who: "reader", body: thread(wideRoot), status: 403},
		{name: "an agent without the net grant", who: "aria", body: netAudience(f.net1.ID), status: 403},
		{name: "an agent without the whisper grant", who: "aria", body: whisperAudience(f.p("ann").ID), status: 403},
	})
	run(t, "nosuch", []attempt{
		{name: "no such channel", who: "ann", status: 404},
		{name: "no such channel, an agent", who: "axel", body: whisperAudience(f.p("ann").ID), status: 404},
	})
	exec("UPDATE channels SET posting = 'managers' WHERE id = ?")
	run(t, "ops", []attempt{
		{name: "announcement only", who: "ann", status: 403},
		{name: "announcement only, a net", who: "ann", body: netAudience(f.net1.ID), status: 403},
	})
	exec("UPDATE channels SET posting = 'everyone', archived_at = 1 WHERE id = ?")
	run(t, "ops", []attempt{
		{name: "archived", who: "ann", status: 409},
		{name: "archived, an agent", who: "axel", status: 409},
		{name: "archived, a whisper", who: "ann", body: whisperAudience(f.p("olga").ID), status: 409},
	})
}

// With authentication off nobody is known to be writing.
func TestTypingAuthOff(t *testing.T) {
	srv := newTestServer(t)
	f := &authFixture{srv: srv}
	if _, err := srv.store.CreateChannel(context.Background(), "ops"); err != nil {
		t.Fatal(err)
	}
	got := f.callREST(t, "POST", "/v2/channels/ops/typing", "", `{}`)
	if got.status != http.StatusBadRequest || errCode(t, got.body) != schema.ErrorCodeTypingRequiresAuth {
		t.Errorf("got %+v, want 400 %s", got, schema.ErrorCodeTypingRequiresAuth)
	}
}

// Accepted signals leave the whole database as it was, and no trace in the
// writer's problem report.
func TestTypingStoresNothing(t *testing.T) {
	f := newScopedFixture(t)
	f.fullAgent(t)
	root := f.mustPost(t, "ann", `{"body":"x",`+whisperAudience(f.p("axel").ID)+`}`)
	w := f.watchTyping(t, "ann", "olga", "axel")
	before := dumpAllTables(t, f.srv)
	for _, who := range []string{"ann", "axel"} {
		other := map[string]string{"ann": "axel", "axel": "ann"}[who]
		for _, body := range []string{"{}", "{" + whisperAudience(f.p(other).ID) + "}", fmt.Sprintf(`{"thread_root_id":%d}`, root), `{"stopped":true}`} {
			f.mustType(t, who, body)
		}
	}
	if frames := w.since(t); len(frames["olga"]) == 0 {
		t.Fatal("olga was told nothing, so the signals were not accepted")
	}
	after := dumpAllTables(t, f.srv)
	if !reflect.DeepEqual(before, after) {
		for i := range before {
			if before[i] != after[i] {
				t.Errorf("a typing signal changed the database:\n%s\nwas\n%s", after[i], before[i])
			}
		}
	}
	for _, who := range []string{"ann", "axel"} {
		for _, r := range f.srv.diag.snapshot(f.p(who).ID).Requests {
			if strings.Contains(r.Route, "typing") {
				t.Errorf("%s's problem report names %+v", who, r)
			}
		}
	}
	// A refused one is an error a report may need.
	f.postTyping(t, "olga", "{"+netAudience(f.net1.ID)+"}")
	if got := f.srv.diag.snapshot(f.p("olga").ID).Requests; len(got) == 0 || got[len(got)-1].Route != typingRoute {
		t.Errorf("olga's report lacks the refused signal: %+v", got)
	}
}

// typingRoute is spelled twice, here and in the route table.
func TestTypingRouteName(t *testing.T) {
	if _, ok := routeExpectations[typingRoute]; !ok {
		t.Errorf("%q is not a route", typingRoute)
	}
}

func TestTypingLimiter(t *testing.T) {
	start := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	wide := store.TypingDraft{ChannelID: 1, AuthorID: 7}
	whisper := func(ids ...int64) store.TypingDraft {
		return store.TypingDraft{ChannelID: 1, AuthorID: 7, Audience: &schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: ids}}
	}
	net := store.TypingDraft{ChannelID: 1, AuthorID: 7, Audience: &schema.Audience{Kind: schema.AudienceKindNet, NetID: 1}}
	type step struct {
		at      time.Duration
		cred    int64
		draft   store.TypingDraft
		stopped bool
		want    bool
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{"one in the interval", []step{
			{0, 1, wide, false, true}, {time.Second, 1, wide, false, false}, {typingMinInterval - 1, 1, wide, false, false},
			{typingMinInterval, 1, wide, false, true}, {typingMinInterval + time.Second, 1, wide, false, false}}},
		{"each draft has its own", []step{
			{0, 1, wide, false, true}, {0, 1, net, false, true}, {0, 1, whisper(2, 7), false, true}, {0, 1, whisper(3, 7), false, true},
			{0, 1, store.TypingDraft{ChannelID: 1, AuthorID: 7, ThreadRootID: 5}, false, true},
			{0, 1, store.TypingDraft{ChannelID: 2, AuthorID: 7}, false, true}, {0, 1, whisper(2, 7), false, false}}},
		{"each credential has its own", []step{{0, 1, wide, false, true}, {0, 2, wide, false, true}}},
		{"a stop goes on once", []step{
			{0, 1, wide, true, false}, {0, 1, wide, false, true}, {1, 1, wide, true, true}, {2, 1, wide, true, false}}},
		{"a stop does not buy another start", []step{
			{0, 1, wide, false, true}, {1, 1, wide, true, true}, {2, 1, wide, false, false}, {3, 1, wide, true, false},
			{typingMinInterval, 1, wide, false, true}}},
		{"a stop after the expiry says nothing new", []step{{0, 1, wide, false, true}, {typingExpiry, 1, wide, true, false}}},
		{"a stop is for its own draft", []step{{0, 1, wide, false, true}, {0, 1, whisper(2, 7), true, false}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := newTypingLimiter()
			for i, s := range tt.steps {
				if got := l.take(s.cred, s.draft, s.stopped, start.Add(s.at)); got != s.want {
					t.Errorf("step %d (%+v) = %v, want %v", i, s, got, s.want)
				}
			}
		})
	}

	t.Run("bounded", func(t *testing.T) {
		l := newTypingLimiter()
		taken := 0
		// Another credential's signal, so that the sweeps are out of step with
		// this one's.
		l.take(2, wide, false, start.Add(-time.Second))
		for i := range int64(100) {
			if l.take(1, whisper(i+10, 7), false, start) {
				taken++
			}
		}
		if taken != maxTypingDrafts {
			t.Errorf("%d drafts at once were accepted, want %d", taken, maxTypingDrafts)
		}
		// Once they have run out they are forgotten, and make room, though the
		// last sweep was a moment before.
		l.take(2, wide, false, start.Add(typingExpiry-time.Second))
		if l.take(1, wide, false, start.Add(typingExpiry-1)) {
			t.Error("a draft past the limit was accepted before the others ran out")
		}
		if !l.take(1, wide, false, start.Add(typingExpiry)) || len(l.drafts[1]) != 1 {
			t.Errorf("after the expiry the credential holds %v", l.drafts[1])
		}
		if l.take(2, wide, false, start.Add(3*typingExpiry)); len(l.drafts) != 1 {
			t.Errorf("credentials that stopped are still held: %v", l.drafts)
		}
	})
}

// The interval over HTTP: extra signals are answered as the first and tell
// nobody anything.
func TestTypingRateLimitIsQuiet(t *testing.T) {
	f := newScopedFixture(t)
	f.fullAgent(t)
	var clock atomic.Int64
	start := time.Now()
	f.srv.now = func() time.Time { return start.Add(time.Duration(clock.Load())) }
	w := f.watchTyping(t, "olga")
	for _, who := range []string{"ann", "axel"} {
		t.Run(who, func(t *testing.T) {
			clock.Add(int64(time.Minute))
			from := typingFrom(f.p(who).ID, f.ops.ID, 0)
			f.mustType(t, who, "{}")
			w.wantTyping(t, []string{"olga"}, from)
			for range 5 {
				f.mustType(t, who, "{}")
			}
			w.wantTyping(t, nil, from)
			clock.Add(int64(typingMinInterval))
			f.mustType(t, who, "{}")
			w.wantTyping(t, []string{"olga"}, from)
		})
	}
}

// Who is told is decided when the frame goes, not when the signal came: what
// changes in between is seen, whoever the reader and the author are.
func TestTypingCheckedAgainWhenSent(t *testing.T) {
	ctx := context.Background()
	type change func(t *testing.T, f *scopedFixture, root int64)
	leaveNet := func(who string) change {
		return func(t *testing.T, f *scopedFixture, _ int64) {
			if _, err := f.srv.store.RemoveNetMember(ctx, "system", f.ops.ID, "net1", f.p(who).ID); err != nil {
				t.Error(err)
			}
		}
	}
	sql := func(query string) change {
		return func(t *testing.T, f *scopedFixture, _ int64) {
			if _, err := openTestDB(t, f.srv).ExecContext(ctx, query, f.ops.ID); err != nil {
				t.Error(err)
			}
		}
	}
	onNet := func(f *scopedFixture, _ int64) string { return "{" + netAudience(f.net1.ID) + "}" }
	wide := func(*scopedFixture, int64) string { return "{}" }
	inThread := func(_ *scopedFixture, root int64) string { return fmt.Sprintf(`{"thread_root_id":%d}`, root) }
	tests := []struct {
		name, author, reader string
		body                 func(*scopedFixture, int64) string
		change               change
		sent                 bool
	}{
		{"nothing changed", "ann", "nina", onNet, func(*testing.T, *scopedFixture, int64) {}, true},
		{"nothing changed, in a thread", "ann", "nina", inThread, func(*testing.T, *scopedFixture, int64) {}, true},
		{"the reader left the net", "ann", "nina", onNet, leaveNet("nina"), false},
		{"an agent left the net", "ann", "aria", onNet, leaveNet("aria"), false},
		{"the author left the net", "ann", "nina", onNet, leaveNet("ann"), false},
		{"an agent author left the net", "axel", "nina", onNet, leaveNet("axel"), false},
		{"the author left the channel", "ann", "nina", wide, func(t *testing.T, f *scopedFixture, _ int64) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.p("ann").ID); err != nil {
				t.Error(err)
			}
		}, false},
		{"the author was disabled", "ann", "nina", wide, func(t *testing.T, f *scopedFixture, _ int64) {
			if _, err := openTestDB(t, f.srv).ExecContext(ctx, "UPDATE principals SET disabled_at = 1 WHERE id = ?", f.p("ann").ID); err != nil {
				t.Error(err)
			}
		}, false},
		{"the reader was disabled", "ann", "nina", wide, func(t *testing.T, f *scopedFixture, _ int64) {
			if _, err := openTestDB(t, f.srv).ExecContext(ctx, "UPDATE principals SET disabled_at = 1 WHERE id = ?", f.p("nina").ID); err != nil {
				t.Error(err)
			}
		}, false},
		{"the channel was archived", "ann", "nina", wide, sql("UPDATE channels SET archived_at = 1 WHERE id = ?"), false},
		{"the channel became announcement only", "ann", "nina", wide, sql("UPDATE channels SET posting = 'managers' WHERE id = ?"), false},
		{"the thread's root was removed", "ann", "nina", inThread, func(t *testing.T, f *scopedFixture, root int64) {
			if _, err := f.srv.store.RemoveMessage(ctx, f.ops.ID, store.Reader{Scoped: true, PrincipalID: f.root.ID}, root, "system", 0, time.Now()); err != nil {
				t.Error(err)
			}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopedFixture(t)
			f.fullAgent(t)
			f.seat(t, "net1", "axel", schema.NetRoleMember)
			root := f.mustPost(t, "ann", `{"body":"x"}`)
			var once sync.Once
			f.srv.typingBeforeRead = func() { once.Do(func() { tt.change(t, f, root) }) }
			w := f.watchTyping(t, tt.reader)
			f.mustType(t, tt.author, tt.body(f, root))
			// Read by hand: a removed root is a frame of its own, to a
			// person's socket.
			var typing []schema.TypingV1
			for _, fr := range w.since(t)[tt.reader] {
				if fr.schema == schema.TypingSchemaV1 {
					typing = append(typing, fr.typing)
				}
			}
			if (len(typing) == 1) != tt.sent || len(typing) > 1 {
				t.Errorf("%s was sent %+v, want sent = %v", tt.reader, typing, tt.sent)
			}
		})
	}
}

// A signal that ran out while a socket was busy is not sent; one that has
// time left says how much.
func TestTypingExpiresInTheQueue(t *testing.T) {
	for _, tt := range []struct {
		name string
		wait time.Duration
		want int64
	}{
		{"in time", 5 * time.Second, (typingExpiry - 5*time.Second).Milliseconds()},
		{"too late", typingExpiry, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopedFixture(t)
			var clock atomic.Int64
			start := time.Now()
			f.srv.now = func() time.Time { return start.Add(time.Duration(clock.Load())) }
			f.srv.typingBeforeRead = func() { clock.Store(int64(tt.wait)) }
			w := f.watchTyping(t, "nina")
			f.mustType(t, "ann", "{}")
			to := []string{"nina"}
			if tt.want == 0 {
				to = nil
			}
			w.wantTyping(t, to, func(got schema.TypingV1) error {
				if got.ExpiresInMS != tt.want {
					return fmt.Errorf("expires in %d ms, want %d", got.ExpiresInMS, tt.want)
				}
				return nil
			})
		})
	}
}

// Guests send and receive like members, within their history bound.
func TestTypingGuests(t *testing.T) {
	w := newBoundWorld(t)
	watch := w.watchTyping(t, "guest", "olga")
	thread := func(id int64) string { return fmt.Sprintf(`{"thread_root_id":%d}`, id) }
	guest, ann := w.p("guest").ID, w.p("ann").ID
	for _, tt := range []struct {
		name, who, body string
		root, author    int64
		to              []string
	}{
		{"a member, to the channel", "ann", "{}", 0, ann, []string{"guest", "olga"}},
		{"a member, in a new thread", "ann", thread(w.postRoot), w.postRoot, ann, []string{"guest", "olga"}},
		{"a member, in a thread from before the visit", "ann", thread(w.preRoot), w.preRoot, ann, []string{"olga"}},
		{"a member whispers to the guest", "ann", "{" + whisperAudience(guest) + "}", 0, ann, []string{"guest"}},
		{"the guest, to the channel", "guest", "{}", 0, guest, []string{"olga"}},
		{"the guest, in a new thread", "guest", thread(w.postRoot), w.postRoot, guest, []string{"olga"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w.mustType(t, tt.who, tt.body)
			watch.wantTyping(t, tt.to, typingFrom(tt.author, w.ops.ID, tt.root))
		})
	}

	// A guest with no bound sees no message, new ones included.
	if _, err := openTestDB(t, w.srv).ExecContext(context.Background(),
		"UPDATE channel_members SET history_after = NULL WHERE channel_id = ? AND principal_id = ?", w.ops.ID, guest); err != nil {
		t.Fatal(err)
	}
	w.mustType(t, "nina", "{}")
	watch.wantTyping(t, []string{"olga"}, typingFrom(w.p("nina").ID, w.ops.ID, 0))
}

// A block changes nothing the server says, to either side, as for a message:
// the blocker's own client is what does not show it.
func TestTypingBlocksChangeNothing(t *testing.T) {
	f := newScopedFixture(t)
	w := f.watchTyping(t, "ann", "olga")
	free := f.postTyping(t, "ann", "{}")
	w.wantTyping(t, []string{"olga"}, typingFrom(f.p("ann").ID, f.ops.ID, 0))
	if res := f.callREST(t, "PUT", blockPath(f.p("ann").ID), f.p("olga").token, ""); res.status != http.StatusCreated && res.status != http.StatusOK {
		t.Fatalf("block: %+v", res)
	}
	w.since(t)
	// Another draft, so the interval does not hide it.
	blocked := f.postTyping(t, "ann", "{"+whisperAudience(f.p("olga").ID)+"}")
	if blocked != free {
		t.Errorf("a blocked sender is answered %+v, before the block %+v", blocked, free)
	}
	toBlocker := map[string][]eventFrame{}
	for name, frames := range w.since(t) {
		for _, fr := range frames {
			if fr.schema == schema.TypingSchemaV1 {
				toBlocker[name] = append(toBlocker[name], fr)
			}
		}
	}
	if len(toBlocker["olga"]) != 1 || len(toBlocker["ann"]) != 0 {
		t.Errorf("sent %v, want one frame to olga", toBlocker)
	}
	f.mustType(t, "olga", "{}")
	w.wantTyping(t, []string{"ann"}, typingFrom(f.p("olga").ID, f.ops.ID, 0))
}

// The hub wakes no socket outside the audience, coalesces a sender's signals,
// and drops typing, never the socket, when a socket is too slow.
func TestTypingQueue(t *testing.T) {
	h := newEventsHub()
	const channel = int64(1)
	open := func(channelID, principalID int64, human bool) *eventsSub {
		sub := h.subscribeKind(channelID, principalID, principalID, human)
		<-sub.wake // the first roster's
		return sub
	}
	woken := func(sub *eventsSub) bool {
		select {
		case <-sub.wake:
			return true
		default:
			return false
		}
	}
	author, inside, agent := open(channel, 1, true), open(channel, 2, true), open(channel, 3, false)
	outside, elsewhere := open(channel, 4, true), open(2, 2, true)
	sig := typingSignal{draft: store.TypingDraft{ChannelID: channel, AuthorID: 1}}

	h.notifyTyping(sig, []int64{1, 2, 3}, true)
	for name, tt := range map[string]struct {
		sub  *eventsSub
		want bool
	}{"the author": {author, false}, "in the audience": {inside, true}, "an agent in it": {agent, true},
		"outside it": {outside, false}, "in it, on another channel": {elsewhere, false}} {
		if got := woken(tt.sub); got != tt.want || (len(tt.sub.typing) == 1) != tt.want {
			t.Errorf("%s: woken %v with %v, want %v", name, got, tt.sub.typing, tt.want)
		}
	}
	// A net or whisper that resolved to nobody is not the whole channel.
	h.notifyTyping(sig, nil, true)
	if woken(outside) || len(outside.typing) != 0 {
		t.Error("a scoped signal with no recipients went to the channel")
	}
	stop := sig
	stop.stopped = true
	h.notifyTyping(stop, []int64{2}, true)
	if owed := inside.takeTyping(); len(owed) != 1 || !owed[0].stopped {
		t.Errorf("owed %+v, want only the last", owed)
	}
	for id := range int64(100) {
		h.notifyTyping(typingSignal{draft: store.TypingDraft{ChannelID: channel, AuthorID: 1000 + id}}, nil, false)
	}
	if n := len(inside.typing); n != maxTypingOwed || inside.gone || len(inside.refs) != 0 {
		t.Errorf("a slow socket is owed %d typing and %d refs (dropped: %v), want %d and none", n, len(inside.refs), inside.gone, maxTypingOwed)
	}
	h.closeAll()
	if owed := inside.takeTyping(); owed != nil {
		t.Errorf("a dropped socket is still owed %v", owed)
	}
}
