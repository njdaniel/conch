package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Voice occupancy (issue #596, docs/design/voice-occupancy.md): the read, its
// socket, and what the poller wakes them for. The fixture is the presence
// fixture (voice_presence_fake_test.go); joinWithoutVoiceP adds a member of
// ops whose voice permission was turned off.

// joinWithoutVoiceP adds "vic", a member of ops through an operator's invite
// whose voice an operator then turned off (issue #984), to a presence fixture.
func (f *presenceFixture) joinWithoutVoiceP(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	inv, err := f.srv.store.CreateInvite(ctx, "system", f.root.ID,
		schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{"ops"}}, store.InviteOptions{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	joined, err := f.srv.store.RedeemInvite(ctx, store.HashInviteCode(inv.Code), "vic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Every member who joins has voice (issue #986): an operator takes it
	// away from vic with the per-person switch (issue #984).
	if _, err := f.srv.store.SetVoiceAllowed(ctx, "system", f.root.ID, joined.Principal.ID, false); err != nil {
		t.Fatal(err)
	}
	if p, err := f.srv.store.PrincipalByID(ctx, joined.Principal.ID); err != nil || p.VoiceAllowed {
		t.Fatalf("vic = %+v, %v; want no voice", p, err)
	}
	f.tokens["vic"], f.ids["vic"] = joined.Token, joined.Principal.ID
}

// occ renders a document as the test reads it: "x" not configured, "-"
// unavailable, else "name:count" per channel in order, comma-separated ("" for
// no channels).
func (f *presenceFixture) occ(doc schema.VoiceOccupancyV1) string {
	switch {
	case !doc.Configured:
		return "x"
	case !doc.Available:
		return "-"
	}
	names := map[int64]string{f.ops.ID: "ops", f.ops2.ID: "ops2"}
	var out []string
	for _, c := range doc.Channels {
		n, ok := names[c.ChannelID]
		if !ok {
			n = fmt.Sprintf("channel%d", c.ChannelID)
		}
		out = append(out, fmt.Sprintf("%s:%d", n, c.InVoice))
	}
	return strings.Join(out, ",")
}

// occWho renders who a document says is in each channel (issue #1103):
// "ops:ann+ann2,ops2:" with the people by name, ascending by id, and
// nothing after the colon for nobody; "x" and "-" as occ.
func (f *presenceFixture) occWho(doc schema.VoiceOccupancyV1) string {
	switch {
	case !doc.Configured:
		return "x"
	case !doc.Available:
		return "-"
	}
	channels := map[int64]string{f.ops.ID: "ops", f.ops2.ID: "ops2"}
	people := map[int64]string{}
	for name, id := range f.ids {
		people[id] = name
	}
	var out []string
	for _, c := range doc.Channels {
		var names []string
		for _, id := range c.PrincipalIDs {
			n, ok := people[id]
			if !ok {
				n = fmt.Sprintf("principal%d", id)
			}
			names = append(names, n)
		}
		out = append(out, fmt.Sprintf("%s:%s", channels[c.ChannelID], strings.Join(names, "+")))
	}
	return strings.Join(out, ",")
}

// statesWho fails unless every row of an available document states who is
// there (issue #1103): conchd always writes principal_ids, as [] for nobody;
// Validate has already checked that it is exactly in_voice ids, ascending.
func statesWho(t *testing.T, doc schema.VoiceOccupancyV1, raw string) {
	t.Helper()
	for _, c := range doc.Channels {
		if c.PrincipalIDs == nil {
			t.Fatalf("channel %d states no principal_ids: %s", c.ChannelID, raw)
		}
	}
}

// getOccupancy reads GET /v1/voice/occupancy as who.
func (f *presenceFixture) getOccupancy(t *testing.T, who string) (wireResult, schema.VoiceOccupancyV1) {
	t.Helper()
	res := f.callREST(t, http.MethodGet, "/v1/voice/occupancy", f.tokens[who], "")
	var doc schema.VoiceOccupancyV1
	if res.status != http.StatusOK {
		return res, doc
	}
	dec := json.NewDecoder(strings.NewReader(res.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("document does not validate: %v; %s", err, res.body)
	}
	statesWho(t, doc, res.body)
	return res, doc
}

// live makes the poller contact LiveKit, with ann and ann2 in ops's room and
// nobody in ops2's, and returns the two room names.
func (f *presenceFixture) live(t *testing.T) (ops, ops2 string) {
	t.Helper()
	ops, ops2 = f.inUse(t, f.ops), f.inUse(t, f.ops2)
	f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000}, fakeParticipant{identity: f.identity("ann2"), joinedMs: 2_000})
	f.lk.setRoom(ops2)
	f.pass(t)
	return ops, ops2
}

// TestVoiceOccupancyEndpoint: the read, by caller. A channel the caller is not
// a member of is absent, never a zero; operators get no exemption; agents and
// people without voice are refused and audited; nothing reads LiveKit.
func TestVoiceOccupancyEndpoint(t *testing.T) {
	tests := []struct {
		name       string
		opts       presenceOpts
		who        string
		wantStatus int
		wantCode   string
		want       string // the document, as occ renders it
		wantDenied int
	}{
		{"member of both channels, one with people", presenceOpts{auth: AuthRequired}, "ann", 200, "", "ops:2,ops2:0", 0},
		{"member of one channel: the other is absent", presenceOpts{auth: AuthRequired}, "ann2", 200, "", "ops:2", 0},
		{"member of nothing", presenceOpts{auth: AuthRequired}, "bob", 200, "", "", 0},
		{"operator who is a member of nothing", presenceOpts{auth: AuthRequired}, "root", 200, "", "", 0},
		{"agent member", presenceOpts{auth: AuthRequired}, "robo", 403, "forbidden", "", 1},
		{"member without voice", presenceOpts{auth: AuthRequired}, "vic", 403, schema.ErrorCodeVoiceNotAllowed, "", 1},
		{"disabled", presenceOpts{auth: AuthRequired}, "dora", 401, "unauthenticated", "", 0},
		{"unauthenticated", presenceOpts{auth: AuthRequired}, "", 401, "unauthenticated", "", 0},
		{"auth off", presenceOpts{auth: AuthOff}, "", 400, schema.ErrorCodeVoiceRequiresAuth, "", 0},
		{"not configured, member", presenceOpts{auth: AuthRequired, unconfigured: true}, "ann", 200, "", "x", 0},
		{"not configured, agent", presenceOpts{auth: AuthRequired, unconfigured: true}, "robo", 403, "forbidden", "", 1},
		{"not configured, member without voice", presenceOpts{auth: AuthRequired, unconfigured: true}, "vic", 403, schema.ErrorCodeVoiceNotAllowed, "", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, tt.opts)
			if tt.opts.auth == AuthRequired {
				f.joinWithoutVoiceP(t)
			}
			if !tt.opts.unconfigured {
				f.live(t)
			}
			calls := len(f.lk.calls())
			denied := len(f.audits(t, "access_denied"))
			res, doc := f.getOccupancy(t, tt.who)
			if res.status != tt.wantStatus {
				t.Fatalf("status = %d, want %d; body %s", res.status, tt.wantStatus, res.body)
			}
			if tt.wantCode != "" && errCode(t, res.body) != tt.wantCode {
				t.Errorf("code = %s, want %s", errCode(t, res.body), tt.wantCode)
			}
			if got := len(f.audits(t, "access_denied")) - denied; got != tt.wantDenied {
				t.Errorf("access_denied events = %d, want %d", got, tt.wantDenied)
			}
			if got := len(f.lk.calls()) - calls; got != 0 {
				t.Errorf("reading occupancy made %d LiveKit calls", got)
			}
			if tt.wantStatus != 200 {
				return
			}
			if got := f.occ(doc); got != tt.want {
				t.Errorf("document = %q, want %q", got, tt.want)
			}
		})
	}

	t.Run("an agent's refusal is audited as a voice refusal and names no channel", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		f.callREST(t, http.MethodGet, "/v1/voice/occupancy", f.tokens["robo"], "")
		var found bool
		for _, e := range f.audits(t, "access_denied") {
			if e.Actor == f.actor("robo") && e.Subject == "GET /v1/voice/occupancy" {
				found = true
				if !strings.Contains(e.Detail, "target=none") || !strings.Contains(e.Detail, "reason="+denyAgentVoice) {
					t.Errorf("detail = %q, want target=none reason=%s", e.Detail, denyAgentVoice)
				}
			}
		}
		if !found {
			t.Error("no access_denied row for the agent")
		}
	})
}

// TestVoiceOccupancyCountsAsPresence: a count is what the channel's presence
// lists: the viewer counted, nobody in a room that could not be read, nothing
// at all during an outage, and never a room with an audience (a net's), which
// the poller does not track or ask LiveKit about.
func TestVoiceOccupancyCountsAsPresence(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	ops, ops2 := f.live(t)
	read := func() string {
		t.Helper()
		_, doc := f.getOccupancy(t, "ann")
		return f.occ(doc)
	}
	if got := read(); got != "ops:2,ops2:0" {
		t.Fatalf("start = %q", got)
	}
	if n := len(f.snap(t, f.ops).Rooms[0].Participants); n != 2 {
		t.Fatalf("presence lists %d, the count says 2", n)
	}

	// A net's room in ops, with people LiveKit lists: not counted.
	net := store.VoiceRoom{ID: 999, ChannelID: f.ops.ID, NetID: 3, RoomName: ops + "-net"}
	f.srv.voice.noteSession(net, false)
	f.lk.setRoom(net.RoomName, fakeParticipant{identity: f.identity("ann2"), joinedMs: 3_000}, fakeParticipant{identity: f.identity("bob"), joinedMs: 3_000})
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read(); got != "ops:2,ops2:0" {
		t.Errorf("with a net room in use = %q, want it not counted", got)
	}
	if n := f.lk.callsFor("ListParticipants", net.RoomName); n != 0 {
		t.Errorf("the net room was read %d times", n)
	}

	// ann joins ops2 too: one person in two channels counts in each.
	f.lk.setRoom(ops2, fakeParticipant{identity: f.identity("ann"), joinedMs: 4_000})
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read(); got != "ops:2,ops2:1" {
		t.Errorf("after ann joins ops2 = %q", got)
	}

	// A room that cannot be read shows nobody until it is read again.
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{ops: true} })
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read(); got != "ops:0,ops2:1" {
		t.Errorf("with ops unreadable = %q", got)
	}
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil })
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read(); got != "ops:2,ops2:1" {
		t.Errorf("once readable again = %q", got)
	}

	// An outage reports no counts at all.
	f.lk.setListStatus(http.StatusServiceUnavailable)
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read(); got != "-" {
		t.Errorf("during an outage = %q, want unavailable with no channels", got)
	}
}

// TestVoiceOccupancyNamesWhoPresenceLists (issue #1103): a row's
// principal_ids are exactly the people the channel's presence lists in its
// channel-wide room, ascending, the viewer among them; a net's room names
// nobody to anyone; a channel the reader is not in is absent, people and
// all; a room that cannot be read, or an outage, names nobody.
func TestVoiceOccupancyNamesWhoPresenceLists(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	ops, ops2 := f.live(t)
	read := func(who string) string {
		t.Helper()
		_, doc := f.getOccupancy(t, who)
		return f.occWho(doc)
	}
	if got := read("ann"); got != "ops:ann+ann2,ops2:" {
		t.Fatalf("start = %q", got)
	}
	// ann2 is in ops alone: ops2 is absent, not nobody.
	if got := read("ann2"); got != "ops:ann+ann2" {
		t.Errorf("as ann2 = %q", got)
	}
	// The ids are presence's, in order.
	var fromPresence []int64
	for _, p := range f.snap(t, f.ops).Rooms[0].Participants {
		fromPresence = append(fromPresence, p.PrincipalID)
	}
	slices.Sort(fromPresence)
	if _, doc := f.getOccupancy(t, "ann"); !slices.Equal(doc.Channels[0].PrincipalIDs, fromPresence) {
		t.Errorf("principal_ids = %v, presence lists %v", doc.Channels[0].PrincipalIDs, fromPresence)
	}

	// A net's room in ops with ann2 and bob in it: neither is named for it,
	// and ann2, already in the channel-wide room, is named once.
	net := store.VoiceRoom{ID: 999, ChannelID: f.ops.ID, NetID: 3, RoomName: ops + "-net"}
	f.srv.voice.noteSession(net, false)
	f.lk.setRoom(net.RoomName, fakeParticipant{identity: f.identity("ann2"), joinedMs: 3_000}, fakeParticipant{identity: f.identity("bob"), joinedMs: 3_000})
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read("ann"); got != "ops:ann+ann2,ops2:" {
		t.Errorf("with a net room in use = %q, want its people unnamed", got)
	}

	// One person in two channels is named in each.
	f.lk.setRoom(ops2, fakeParticipant{identity: f.identity("ann"), joinedMs: 4_000})
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read("ann"); got != "ops:ann+ann2,ops2:ann" {
		t.Errorf("after ann joins ops2 = %q", got)
	}

	// A room that cannot be read names nobody until it is read again.
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{ops: true} })
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read("ann"); got != "ops:,ops2:ann" {
		t.Errorf("with ops unreadable = %q", got)
	}
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil })
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read("ann"); got != "ops:ann+ann2,ops2:ann" {
		t.Errorf("once readable again = %q", got)
	}

	// An outage names nobody at all.
	f.lk.setListStatus(http.StatusServiceUnavailable)
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := read("ann"); got != "-" {
		t.Errorf("during an outage = %q", got)
	}
}

// dialOccupancy opens the occupancy socket as token.
func dialOccupancy(t *testing.T, base, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hdr := http.Header{}
	if token != "" {
		hdr.Set("Authorization", "Bearer "+token)
	}
	conn, resp, err := websocket.Dial(ctx, base+"/v1/voice/occupancy/ws", &websocket.DialOptions{HTTPHeader: hdr}) //nolint:bodyclose // closed below
	if err == nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	} else if resp != nil {
		_ = resp.Body.Close()
	}
	return conn, resp, err
}

func readOccupancy(t *testing.T, conn *websocket.Conn) schema.VoiceOccupancyV1 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var doc schema.VoiceOccupancyV1
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if err := doc.Validate(); err != nil {
		t.Fatalf("frame does not validate: %v; %s", err, raw)
	}
	statesWho(t, doc, string(raw))
	return doc
}

// TestVoiceOccupancySocketStreams: a document on connect, a new one for every
// change to a count, and none for anything else. A frame sent for a change
// that moves no count (a transmit flip, a reconnection) would be read in
// place of the next step's, so each step's frame is exactly its own.
func TestVoiceOccupancySocketStreams(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	ops, ops2 := f.inUse(t, f.ops), f.inUse(t, f.ops2)
	base := wsTestServer(t, f.srv)
	conn, _, err := dialOccupancy(t, base, f.tokens["ann"])
	if err != nil {
		t.Fatal(err)
	}
	if got := f.occ(readOccupancy(t, conn)); got != "-" {
		t.Fatalf("on connect, before LiveKit has answered: %q", got)
	}
	// Each step's frame: the counts (occ) and who (occWho, issue #1103).
	steps := []struct {
		name   string
		script func()
		want   string
		who    string
	}{
		{"first contact", func() {}, "ops:0,ops2:0", "ops:,ops2:"},
		{"nothing changed, then ann2 joins ops", func() {
			f.pass(t)
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann2"), joinedMs: 1_000, published: true, muted: true})
		}, "ops:1,ops2:0", "ops:ann2,ops2:"},
		{"she talks, then ann joins ops2", func() {
			f.lk.update(ops, f.identity("ann2"), func(p *fakeParticipant) { p.muted = false })
			f.pass(t)
			f.lk.setRoom(ops2, fakeParticipant{identity: f.identity("ann"), joinedMs: 2_000})
		}, "ops:1,ops2:1", "ops:ann2,ops2:ann"},
		{"ann2 reconnects, then ann joins ops", func() {
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann2"), joinedMs: 5_000, published: true})
			f.pass(t)
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann2"), joinedMs: 5_000, published: true}, fakeParticipant{identity: f.identity("ann"), joinedMs: 6_000})
		}, "ops:2,ops2:1", "ops:ann+ann2,ops2:ann"},
		{"ops cannot be read", func() { f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{ops: true} }) }, "ops:0,ops2:1", "ops:,ops2:ann"},
		{"ops is read again", func() { f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil }) }, "ops:2,ops2:1", "ops:ann+ann2,ops2:ann"},
		{"ann2 leaves", func() {
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann"), joinedMs: 6_000})
		}, "ops:1,ops2:1", "ops:ann,ops2:ann"},
		// A swap in one pass (issue #1103): the count stays and the people
		// change, which is a frame of its own.
		{"ann leaves and ann2 comes back in one pass", func() {
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann2"), joinedMs: 7_000})
		}, "ops:1,ops2:1", "ops:ann2,ops2:ann"},
	}
	for _, st := range steps {
		st.script()
		f.clock.Advance(testPassGap)
		f.pass(t)
		doc := readOccupancy(t, conn)
		if got := f.occ(doc); got != st.want {
			t.Errorf("%s: frame = %q, want %q", st.name, got, st.want)
		}
		if got := f.occWho(doc); got != st.who {
			t.Errorf("%s: frame names %q, want %q", st.name, got, st.who)
		}
	}
	// An outage is a change too, and carries no counts; so is the recovery,
	// which shows the rooms once they are read.
	f.lk.setListStatus(http.StatusInternalServerError)
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := f.occ(readOccupancy(t, conn)); got != "-" {
		t.Fatalf("outage frame: %q", got)
	}
	f.lk.setListStatus(0)
	f.clock.Advance(time.Minute)
	f.pass(t)
	if got := f.occ(readOccupancy(t, conn)); got != "ops:1,ops2:1" {
		t.Errorf("recovery frame: %q", got)
	}
}

// TestVoiceOccupancyWakesOnPeopleOnly: the poller wakes an occupancy
// subscriber when a room's people change (a count, or a swap at the same
// count) and for nothing else. A transmit flip wakes the channel's presence
// subscribers and not the occupancy ones.
func TestVoiceOccupancyWakesOnPeopleOnly(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	ops, _ := f.live(t)
	occ := f.srv.voice.subscribeOccupancy(f.ids["ann"], 0)
	defer occ.cancel()
	pres := f.srv.voice.subscribe(f.ops.ID, f.ids["ann"], 0)
	defer pres.cancel()
	drain := func() {
		for _, c := range []chan struct{}{occ.wake, pres.wake} {
			select {
			case <-c:
			default:
			}
		}
	}
	tests := []struct {
		name              string
		script            func()
		wantOcc, wantPres bool
	}{
		{"ann2 talks", func() { f.lk.update(ops, f.identity("ann2"), func(p *fakeParticipant) { p.published = true }) }, false, true},
		{"ann2 stops", func() { f.lk.update(ops, f.identity("ann2"), func(p *fakeParticipant) { p.muted = true }) }, false, true},
		{"nothing changes", func() {}, false, false},
		{"ann2 reconnects", func() {
			f.lk.update(ops, f.identity("ann2"), func(p *fakeParticipant) { p.joinedMs = 9_000 })
		}, false, true},
		{"ann2 leaves", func() { f.lk.drop(ops, f.identity("ann2")) }, true, true},
		{"ann2 comes back", func() {
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000}, fakeParticipant{identity: f.identity("ann2"), joinedMs: 10_000})
		}, true, true},
		// The count stays at one and the person changes (issue #1103).
		{"ann2 leaves and bob takes her place in one pass", func() {
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
			f.clock.Advance(testPassGap)
			f.pass(t)
			drain()
			f.lk.setRoom(ops, fakeParticipant{identity: f.identity("ann2"), joinedMs: 11_000})
		}, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			drain()
			tt.script()
			f.clock.Advance(testPassGap)
			f.pass(t)
			if got := len(occ.wake) == 1; got != tt.wantOcc {
				t.Errorf("occupancy woken = %v, want %v", got, tt.wantOcc)
			}
			if got := len(pres.wake) == 1; got != tt.wantPres {
				t.Errorf("presence woken = %v, want %v", got, tt.wantPres)
			}
		})
	}
	// Nothing an occupancy subscriber does wakes the poller's loop or calls
	// LiveKit: a subscription and a read change neither.
	// The loop is not running here; a wake-up the fixture's sessions queued
	// is taken off first.
	select {
	case <-f.srv.voice.wakeLoop:
	default:
	}
	calls := len(f.lk.calls())
	sub := f.srv.voice.subscribeOccupancy(f.ids["ann2"], 0)
	defer sub.cancel()
	f.getOccupancy(t, "ann2")
	if len(f.srv.voice.wakeLoop) != 0 {
		t.Error("an occupancy subscriber woke the poller's loop")
	}
	if got := len(f.lk.calls()) - calls; got != 0 {
		t.Errorf("an occupancy subscriber made %d LiveKit calls", got)
	}
}

// TestVoiceOccupancySlowSubscriberNeverBlocks: a subscriber that never reads
// does not hold up the poller, however many counts change.
func TestVoiceOccupancySlowSubscriberNeverBlocks(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	room := f.inUse(t, f.ops)
	sub := f.srv.voice.subscribeOccupancy(f.ids["ann"], 0)
	defer sub.cancel()
	for i := range 200 {
		if i%2 == 0 {
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann2"), joinedMs: int64(1_000 + i)})
		} else {
			f.lk.setRoom(room)
		}
		f.pass(t)
	}
	if len(sub.wake) != 1 {
		t.Errorf("pending wake-ups = %d, want them collapsed into one", len(sub.wake))
	}
}

// TestVoiceOccupancySocketRemovalDropsTheRow: a member removed from a channel
// keeps the socket and loses that channel's row; the row is gone from the
// subscription before the removal is answered, and the next frame has none.
// Being added shows at the next re-check.
func TestVoiceOccupancySocketRemovalDropsTheRow(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	// Short, so that being added shows soon; set before any socket opens.
	f.srv.credRecheckInterval = 20 * time.Millisecond
	f.live(t)
	base := wsTestServer(t, f.srv)
	conn, _, err := dialOccupancy(t, base, f.tokens["ann"])
	if err != nil {
		t.Fatal(err)
	}
	if got := f.occ(readOccupancy(t, conn)); got != "ops:2,ops2:0" {
		t.Fatalf("on connect: %q", got)
	}
	if rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["ann"]), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("remove = %d %s", rec.Code, rec.Body)
	}
	// Before the next frame is read: the hook ran before the answer.
	f.srv.voice.mu.Lock()
	for sub := range f.srv.voice.occSubs {
		if sub.principalID == f.ids["ann"] && slices.Contains(sub.channels, f.ops2.ID) {
			t.Error("the removal was answered with ops2 still in ann's occupancy")
		}
	}
	f.srv.voice.mu.Unlock()
	if got := f.occ(readOccupancy(t, conn)); got != "ops:2" {
		t.Errorf("after the removal: %q, want ops2 absent", got)
	}
	// Still open: a change reaches it.
	f.lk.drop(f.room(t, f.ops), f.identity("ann2"))
	f.clock.Advance(testPassGap)
	f.pass(t)
	if got := f.occ(readOccupancy(t, conn)); got != "ops:1" {
		t.Errorf("after ann2 leaves: %q", got)
	}

	// Added: the next re-check reads the channels again.
	conn2, _, err := dialOccupancy(t, base, f.tokens["ann2"])
	if err != nil {
		t.Fatal(err)
	}
	if got := f.occ(readOccupancy(t, conn2)); got != "ops:1" {
		t.Fatalf("ann2 on connect: %q", got)
	}
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["ann2"]), f.rootTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("add = %d %s", rec.Code, rec.Body)
	}
	if got := f.occ(readOccupancy(t, conn2)); got != "ops:1,ops2:0" {
		t.Errorf("after ann2 is added to ops2: %q", got)
	}
}

// TestVoiceOccupancyReadDoesNotUndoARemoval: a read of the channels that
// began before a removal is not applied after it.
func TestVoiceOccupancyReadDoesNotUndoARemoval(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	sub := f.srv.voice.subscribeOccupancy(f.ids["ann"], 0)
	defer sub.cancel()
	if !sub.setChannels([]int64{f.ops.ID, f.ops2.ID}, sub.generation()) {
		t.Fatal("first set refused")
	}
	since := sub.generation()
	// The read returns both channels; the removal lands before it is applied.
	f.srv.voice.occupancyChannelLost(f.ops2.ID, f.ids["ann"])
	if sub.setChannels([]int64{f.ops.ID, f.ops2.ID}, since) {
		t.Fatal("a read from before the removal was applied")
	}
	if err := f.srv.loadOccupancyChannels(context.Background(), sub); err != nil {
		t.Fatal(err)
	}
	f.srv.voice.mu.Lock()
	got := slices.Clone(sub.channels)
	f.srv.voice.mu.Unlock()
	if !slices.Equal(got, []int64{f.ops.ID, f.ops2.ID}) {
		// The store still has ann in ops2 (only the hook ran): a fresh read
		// is the truth.
		t.Errorf("after a fresh read: %v", got)
	}
	// The removal of one viewer leaves another's subscription alone.
	other := f.srv.voice.subscribeOccupancy(f.ids["ann2"], 0)
	defer other.cancel()
	if !other.setChannels([]int64{f.ops.ID}, other.generation()) {
		t.Fatal("set refused")
	}
	before := other.generation()
	f.srv.voice.occupancyChannelLost(f.ops.ID, f.ids["ann"])
	if other.generation() != before || len(other.wake) != 0 {
		t.Error("ann's removal touched ann2's subscription")
	}
}

// TestVoiceOccupancySocketClosedOnLoss: the socket is closed, before the
// response is written, when its principal is disabled or hidden, signs out
// everywhere, or the credential it was opened with is revoked; someone else's
// socket is untouched.
func TestVoiceOccupancySocketClosedOnLoss(t *testing.T) {
	tests := []struct {
		name   string
		method string
		// path is the operator's request; cred is the credential ann's
		// socket was opened with.
		path func(f *presenceFixture, cred int64) string
	}{
		{"disabled", "POST", func(f *presenceFixture, _ int64) string {
			return fmt.Sprintf("/v1/principals/%d/disable", f.ids["ann"])
		}},
		{"hidden", "POST", func(f *presenceFixture, _ int64) string { return fmt.Sprintf("/v1/principals/%d/hide", f.ids["ann"]) }},
		{"all credentials revoked", "POST", func(f *presenceFixture, _ int64) string {
			return fmt.Sprintf("/v1/principals/%d/credentials/revoke-all", f.ids["ann"])
		}},
		{"the credential revoked", "DELETE", func(_ *presenceFixture, cred int64) string { return fmt.Sprintf("/v1/credentials/%d", cred) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			f.srv.credRecheckInterval = time.Hour // the hooks close it, not the re-check
			f.live(t)
			base := wsTestServer(t, f.srv)
			annConn, _, err := dialOccupancy(t, base, f.tokens["ann"])
			if err != nil {
				t.Fatal(err)
			}
			readOccupancy(t, annConn)
			ann2Conn, _, err := dialOccupancy(t, base, f.tokens["ann2"])
			if err != nil {
				t.Fatal(err)
			}
			readOccupancy(t, ann2Conn)
			annCred := f.credID(t, "ann")

			if code := f.doOrdered(t, tt.method, tt.path(f, annCred), f.rootTok); code != 204 && code != 200 {
				t.Fatalf("status = %d", code)
			}
			// Dropped before the answer: no occupancy subscription of ann's
			// is left once the request returned.
			f.srv.voice.mu.Lock()
			for sub := range f.srv.voice.occSubs {
				if sub.principalID == f.ids["ann"] && sub.credentialID == annCred {
					t.Error("ann's occupancy subscription outlived the request")
				}
			}
			f.srv.voice.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, raw, err := annConn.Read(ctx)
			if err == nil {
				t.Fatalf("ann's socket sent a frame after the loss: %s", raw)
			}
			closeErrContains(t, err, websocket.StatusPolicyViolation, reasonRevoked)
			// ann2's is untouched: a change still reaches it.
			f.lk.drop(f.room(t, f.ops), f.identity("ann"))
			f.clock.Advance(testPassGap)
			f.pass(t)
			if got := f.occ(readOccupancy(t, ann2Conn)); got != "ops:1" {
				t.Errorf("ann2 frame: %q", got)
			}
		})
	}

	t.Run("shutdown", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		base := wsTestServer(t, f.srv)
		conn, _, err := dialOccupancy(t, base, f.tokens["ann"])
		if err != nil {
			t.Fatal(err)
		}
		readOccupancy(t, conn)
		f.srv.voice.closeAll()
		if code := expectClosed(t, conn); code != websocket.StatusGoingAway {
			t.Errorf("close status = %d, want going away", code)
		}
		if sub := f.srv.voice.subscribeOccupancy(f.ids["ann"], 0); !sub.gone {
			t.Error("a subscription after shutdown was not dropped")
		}
	})
}

// TestVoiceOccupancySocketRefusals: refusals before the upgrade, as on the
// presence socket. An agent and a person without voice are refused and
// audited; nothing refused is counted against the credential's sockets.
func TestVoiceOccupancySocketRefusals(t *testing.T) {
	tests := []struct {
		name       string
		opts       presenceOpts
		who        string
		wantStatus int
		wantCode   string
		wantDenied int
	}{
		{"agent member", presenceOpts{auth: AuthRequired}, "robo", 403, "forbidden", 1},
		{"member without voice", presenceOpts{auth: AuthRequired}, "vic", 403, schema.ErrorCodeVoiceNotAllowed, 1},
		{"not configured, member without voice", presenceOpts{auth: AuthRequired, unconfigured: true}, "vic", 403, schema.ErrorCodeVoiceNotAllowed, 1},
		{"disabled", presenceOpts{auth: AuthRequired}, "dora", 401, "unauthenticated", 0},
		{"unauthenticated", presenceOpts{auth: AuthRequired}, "", 401, "unauthenticated", 0},
		{"auth off", presenceOpts{auth: AuthOff}, "", 400, schema.ErrorCodeVoiceRequiresAuth, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, tt.opts)
			if tt.opts.auth == AuthRequired {
				f.joinWithoutVoiceP(t)
			}
			base := wsTestServer(t, f.srv)
			denied := len(f.audits(t, "access_denied"))
			_, resp, err := dialOccupancy(t, base, f.tokens[tt.who])
			if err == nil || resp == nil {
				t.Fatalf("dial succeeded, want %d", tt.wantStatus)
			}
			if resp.StatusCode != tt.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tt.wantStatus)
			}
			if got := len(f.audits(t, "access_denied")) - denied; got != tt.wantDenied {
				t.Errorf("access_denied events = %d, want %d", got, tt.wantDenied)
			}
			if tt.who != "" && tt.who != "dora" {
				if n := f.srv.sockets.count(f.credID(t, tt.who)); n != 0 {
					t.Errorf("a refused upgrade left a count of %d", n)
				}
			}
			f.srv.voice.mu.Lock()
			n := len(f.srv.voice.occSubs)
			f.srv.voice.mu.Unlock()
			if n != 0 {
				t.Errorf("a refused upgrade left %d occupancy subscriptions", n)
			}
		})
	}
}

// TestVoiceOccupancyNotConfigured: with voice not configured the socket
// carries one document, which says so, and the read the same.
func TestVoiceOccupancyNotConfigured(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired, unconfigured: true})
	base := wsTestServer(t, f.srv)
	conn, _, err := dialOccupancy(t, base, f.tokens["ann"])
	if err != nil {
		t.Fatal(err)
	}
	if got := f.occ(readOccupancy(t, conn)); got != "x" {
		t.Errorf("frame = %q, want not configured", got)
	}
	if _, doc := f.getOccupancy(t, "ann"); f.occ(doc) != "x" {
		t.Errorf("read = %q, want not configured", f.occ(doc))
	}
}

// occSharing renders who a document says is sharing a screen in each channel
// (issue #2555), as occWho renders who is there: "ops:ann+ann2,ops2:".
func (f *presenceFixture) occSharing(doc schema.VoiceOccupancyV1) string {
	channels := map[int64]string{f.ops.ID: "ops", f.ops2.ID: "ops2"}
	people := map[int64]string{}
	for name, id := range f.ids {
		people[id] = name
	}
	var out []string
	for _, c := range doc.Channels {
		var names []string
		for _, id := range c.SharingPrincipalIDs {
			name, ok := people[id]
			if !ok {
				name = fmt.Sprintf("principal%d", id)
			}
			names = append(names, name)
		}
		out = append(out, fmt.Sprintf("%s:%s", channels[c.ChannelID], strings.Join(names, "+")))
	}
	return strings.Join(out, ",")
}

// addWatcher adds "cal", a member of ops who holds voice and is not in its
// call: someone looking at the channel list.
func (f *presenceFixture) addWatcher(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, "cal")
	if err != nil {
		t.Fatal(err)
	}
	_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops.ID, p.ID, 0); err != nil {
		t.Fatal(err)
	}
	f.tokens["cal"], f.ids["cal"] = tok, p.ID
}

// TestVoiceOccupancyShowsWhoIsSharing (issue #2555): a row says who of its
// people is sharing a screen, exactly as the channel's presence marks them,
// to a member who is not in the call as much as to one who is. A share
// starting or ending wakes the occupancy subscribers and sends a frame on the
// socket; a transmit flip still wakes none of them. Nobody sharing leaves
// the field out, so the row is what it was before it.
func TestVoiceOccupancyShowsWhoIsSharing(t *testing.T) {
	f, room := newShareFixture(t)
	base := wsTestServer(t, f.srv)
	f.addWatcher(t)
	conn, _, err := dialOccupancy(t, base, f.tokens["cal"])
	if err != nil {
		t.Fatal(err)
	}
	if got := f.occSharing(readOccupancy(t, conn)); got != "ops:" {
		t.Fatalf("on connect: sharing %q, want nobody", got)
	}
	occ := f.srv.voice.subscribeOccupancy(f.ids["cal"], 0)
	defer occ.cancel()
	drain := func() {
		select {
		case <-occ.wake:
		default:
		}
	}
	tests := []struct {
		name    string
		script  func()
		wake    bool
		sharing string
	}{
		{"ann starts sharing", func() { f.mustClaim(t, "ann") }, true, "ops:ann"},
		{"ann2 starts sharing too", func() { f.mustClaim(t, "ann2") }, true, "ops:ann+ann2"},
		{"ann claims again, keeping her share", func() { f.mustClaim(t, "ann") }, false, "ops:ann+ann2"},
		{"ann2 talks", func() {
			f.lk.update(room, f.identity("ann2"), func(p *fakeParticipant) { p.muted = false })
			f.clock.Advance(testPassGap)
			f.pass(t)
		}, false, "ops:ann+ann2"},
		{"ann stops sharing", func() { f.mustStop(t, "ann") }, true, "ops:ann2"},
		{"a moderator stops ann2's share", func() { f.mustStopOf(t, "ann2") }, true, "ops:"},
		{"nothing changes", func() {}, false, "ops:"},
	}
	for _, tt := range tests {
		drain()
		tt.script()
		if got := len(occ.wake) == 1; got != tt.wake {
			t.Errorf("%s: occupancy woken = %v, want %v", tt.name, got, tt.wake)
		}
		for _, who := range []string{"cal", "ann2"} {
			_, doc := f.getOccupancy(t, who)
			if got := f.occSharing(doc); got != tt.sharing {
				t.Errorf("%s: %s reads sharing %q, want %q", tt.name, who, got, tt.sharing)
			}
			// What presence marks sharing, the same reader, the same names.
			if got, want := strings.Join(f.sharers(f.presenceV2(t, who)), "+"), strings.TrimPrefix(tt.sharing, "ops:"); got != want {
				t.Errorf("%s: %s's presence shows sharing %q, occupancy %q", tt.name, who, got, want)
			}
		}
		if tt.wake {
			if got := f.occSharing(readOccupancy(t, conn)); got != tt.sharing {
				t.Errorf("%s: socket frame shows sharing %q, want %q", tt.name, got, tt.sharing)
			}
		}
	}
	// Nobody sharing: the field is left out of every row.
	res, _ := f.getOccupancy(t, "cal")
	if strings.Contains(res.body, "sharing_principal_ids") {
		t.Errorf("nobody sharing, the document states sharing_principal_ids: %s", res.body)
	}
}

// newOccupancySharingFixture puts the same two people in both rooms so
// leaking a share from ops into ops2 would still pass document validation.
// Bob can see only ops2. Cal can see both without joining either call.
func newOccupancySharingFixture(t *testing.T) (*presenceFixture, string, string) {
	t.Helper()
	f, ops := newShareFixture(t)
	f.addWatcher(t)
	for _, who := range []string{"ann2", "bob", "cal"} {
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, f.ids[who], 0); err != nil {
			t.Fatal(err)
		}
	}
	ops2 := f.inUse(t, f.ops2)
	f.lk.setRoom(ops2,
		fakeParticipant{identity: f.identity("ann"), joinedMs: 3_000},
		fakeParticipant{identity: f.identity("ann2"), joinedMs: 4_000})
	f.clock.Advance(testPassGap)
	f.pass(t)
	return f, ops, ops2
}

// TestVoiceOccupancyHidesSharingFromNonAdmittedReaders (issue #2588): while
// two people share in ops, a reader without access to ops sees only ops2
// with no sharers, or gets an HTTP refusal if they cannot read occupancy.
func TestVoiceOccupancyHidesSharingFromNonAdmittedReaders(t *testing.T) {
	tests := []struct {
		name, who    string
		method, path string // optional change to the reader's membership in ops
		wantStatus   int
		wantCode     string
	}{
		{"non-member", "bob", "", "", http.StatusOK, ""},
		{"banned member", "cal", http.MethodPut, "bans", http.StatusOK, ""},
		{"removed member", "cal", http.MethodDelete, "members", http.StatusOK, ""},
		{"agent", "robo", "", "", http.StatusForbidden, "forbidden"},
		{"member without use_voice", "vic", "", "", http.StatusForbidden, schema.ErrorCodeVoiceNotAllowed},
		{"anonymous", "", "", "", http.StatusUnauthorized, "unauthenticated"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _, _ := newOccupancySharingFixture(t)
			if tt.who == "vic" {
				f.joinWithoutVoiceP(t)
			}
			f.mustClaim(t, "ann")
			f.mustClaim(t, "ann2")
			if tt.method != "" {
				path := fmt.Sprintf("/v1/channels/ops/%s/%d", tt.path, f.ids[tt.who])
				if rec := f.do(t, tt.method, path, f.rootTok, ""); rec.Code != http.StatusNoContent {
					t.Fatalf("%s %s = %d %s", tt.method, path, rec.Code, rec.Body)
				}
			}
			if got := f.sharers(f.presenceV2(t, "ann")); !slices.Equal(got, []string{"ann", "ann2"}) {
				t.Fatalf("ops sharers = %v, want ann and ann2", got)
			}

			base := wsTestServer(t, f.srv)
			res, doc := f.getOccupancy(t, tt.who)
			if tt.wantStatus != http.StatusOK {
				refusals := []struct {
					transport string
					response  wireResult
				}{
					{"REST", res},
					{"socket upgrade", callWS(t, base, "/v1/voice/occupancy/ws", f.tokens[tt.who])},
				}
				for _, refusal := range refusals {
					got := refusal.response
					if got.status != tt.wantStatus {
						t.Errorf("%s status = %d, want %d; body %s", refusal.transport, got.status, tt.wantStatus, got.body)
						continue
					}
					// Decode only the error schema, so any occupancy fields fail.
					var body schema.Error
					strict(t, got.body, &body)
					if body.Code != tt.wantCode {
						t.Errorf("%s code = %q, want %q", refusal.transport, body.Code, tt.wantCode)
					}
				}
				return
			}

			if res.status != http.StatusOK {
				t.Fatalf("REST status = %d, want 200; body %s", res.status, res.body)
			}
			if who, sharing := f.occWho(doc), f.occSharing(doc); who != "ops2:ann+ann2" || sharing != "ops2:" {
				t.Errorf("REST shows people %q and sharing %q, want ops2 with ann and ann2 and no sharers", who, sharing)
			}
			conn, _, err := dialOccupancy(t, base, f.tokens[tt.who])
			if err != nil {
				t.Fatal(err)
			}
			doc = readOccupancy(t, conn)
			if who, sharing := f.occWho(doc), f.occSharing(doc); who != "ops2:ann+ann2" || sharing != "ops2:" {
				t.Errorf("socket shows people %q and sharing %q, want ops2 with ann and ann2 and no sharers", who, sharing)
			}
		})
	}
}

// occupancyResponseRecorder observes the subscription when the response
// starts, while the membership handler is still running.
type occupancyResponseRecorder struct {
	*httptest.ResponseRecorder
	beforeHeader func()
}

func (r *occupancyResponseRecorder) WriteHeader(code int) {
	r.beforeHeader()
	r.ResponseRecorder.WriteHeader(code)
}

// TestVoiceOccupancySocketHidesSharingAfterMembershipLoss (issue #2588):
// removal and banning drop ops before answering and keep the socket open
// for ops2. A later share in ops must send it nothing about ops.
func TestVoiceOccupancySocketHidesSharingAfterMembershipLoss(t *testing.T) {
	for _, tt := range []struct {
		name, method, path string
	}{
		{"removed", http.MethodDelete, "members"},
		{"banned", http.MethodPut, "bans"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, ops, ops2 := newOccupancySharingFixture(t)
			f.srv.credRecheckInterval = time.Hour // only the membership hook can drop the row during the request
			base := wsTestServer(t, f.srv)
			conn, _, err := dialOccupancy(t, base, f.tokens["cal"])
			if err != nil {
				t.Fatal(err)
			}
			if got := f.occ(readOccupancy(t, conn)); got != "ops:2,ops2:2" {
				t.Fatalf("initial socket rows = %q, want both channels", got)
			}

			path := fmt.Sprintf("/v1/channels/ops/%s/%d", tt.path, f.ids["cal"])
			req := httptest.NewRequest(tt.method, path, nil)
			req.Header.Set("Authorization", "Bearer "+f.rootTok)
			rec := &occupancyResponseRecorder{
				ResponseRecorder: httptest.NewRecorder(),
				beforeHeader: func() {
					p := f.srv.voice
					p.mu.Lock()
					defer p.mu.Unlock()
					for sub := range p.occSubs {
						if sub.principalID == f.ids["cal"] {
							if !slices.Equal(sub.channels, []int64{f.ops2.ID}) {
								t.Errorf("subscription at response = %v, want only ops2", sub.channels)
							}
							return
						}
					}
					t.Error("cal's subscription was gone when the response started")
				},
			}
			f.srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusNoContent {
				t.Fatalf("%s %s = %d %s", tt.method, path, rec.Code, rec.Body)
			}
			doc := readOccupancy(t, conn)
			if who, sharing := f.occWho(doc), f.occSharing(doc); who != "ops2:ann+ann2" || sharing != "ops2:" {
				t.Fatalf("after membership loss, socket shows people %q and sharing %q, want only ops2 with no sharers", who, sharing)
			}

			f.mustClaim(t, "ann")
			f.publish(ops, "ann", true, true)
			// The next frame must be the visible departure, with no sharers.
			// Any earlier frame about the share would be read in its place.
			f.lk.drop(ops2, f.identity("ann2"))
			f.clock.Advance(testPassGap)
			f.pass(t)
			if got := f.sharers(f.presenceV2(t, "ann")); !slices.Equal(got, []string{"ann"}) {
				t.Fatalf("ops sharers = %v, want ann", got)
			}
			doc = readOccupancy(t, conn)
			if who, sharing := f.occWho(doc), f.occSharing(doc); who != "ops2:ann" || sharing != "ops2:" {
				t.Errorf("after the hidden share and visible departure, socket shows people %q and sharing %q, want only ann in ops2 with no sharers", who, sharing)
			}
		})
	}
}

// TestVoiceOccupancySharerWhoLeaves (issue #2555): a sharer who leaves the
// room is gone from the row, share and all, in the frame that says they left.
func TestVoiceOccupancySharerWhoLeaves(t *testing.T) {
	f, room := newShareFixture(t)
	f.addWatcher(t)
	base := wsTestServer(t, f.srv)
	conn, _, err := dialOccupancy(t, base, f.tokens["cal"])
	if err != nil {
		t.Fatal(err)
	}
	readOccupancy(t, conn)
	f.mustClaim(t, "ann")
	if got := f.occSharing(readOccupancy(t, conn)); got != "ops:ann" {
		t.Fatalf("after ann's claim: sharing %q", got)
	}
	f.lk.drop(room, f.identity("ann"))
	f.clock.Advance(testPassGap)
	f.pass(t)
	doc := readOccupancy(t, conn)
	if got, who := f.occSharing(doc), f.occWho(doc); got != "ops:" || who != "ops:ann2" {
		t.Errorf("after ann leaves: in voice %q sharing %q, want ops:ann2 and nobody sharing", who, got)
	}
}
