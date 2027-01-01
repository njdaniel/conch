package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3236 (Permissions V2 B3g): how a temporary room closes.

// closeFixture is a presenceFixture that makes rooms: ops2 is a lobby with ann
// and ann2 in it, and an empty room is kept for a minute. Its clock starts a
// second ahead of the real one, by which the store dates a membership.
type closeFixture struct {
	*presenceFixture
	p *voicePoller
}

const testGrace = time.Minute

func newCloseFixture(t *testing.T) *closeFixture {
	t.Helper()
	f := &closeFixture{presenceFixture: newPresenceFixture(t, presenceOpts{auth: AuthRequired})}
	f.p = f.srv.voice
	f.clock.Set(time.Now().Add(time.Second))
	f.srv.makesRooms = true
	openForRooms(t, f.authFixture, f.ops2)
	if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, f.ids["ann2"], 0); err != nil {
		t.Fatal(err)
	}
	return f
}

// start has who make a room, with the others in it.
func (f *closeFixture) start(t *testing.T, who, name string, others ...string) store.Channel {
	t.Helper()
	var in []store.Principal
	for _, o := range others {
		in = append(in, store.Principal{ID: f.ids[o]})
	}
	doc := startRoom(t, f.authFixture, f.tokens[who], "ops2", fmt.Sprintf(`{"name":%q}`, name), in...)
	ch, err := f.srv.store.ChannelByID(context.Background(), doc.ID)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// session asks for a voice session in ch as who and returns the room to join.
func (f *closeFixture) session(t *testing.T, who string, ch store.Channel) (room string, code int) {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/v1/channels/"+ch.Name+"/voice/session", f.tokens[who], "")
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		return "", rec.Code
	}
	return decodeBody[schema.VoiceSessionResponseV1](t, rec).Rooms[0].Room, rec.Code
}

// connect puts who in ch's voice as a client would.
func (f *closeFixture) connect(t *testing.T, who string, ch store.Channel) string {
	t.Helper()
	room, code := f.session(t, who, ch)
	if room == "" {
		t.Fatalf("voice session for %s = %d", who, code)
	}
	f.lk.setRoom(room, fakeParticipant{identity: f.identity(who), joinedMs: 1_000})
	return room
}

// after moves the clock by d and runs one turn of the loop.
func (f *closeFixture) after(d time.Duration) {
	f.clock.Advance(d)
	f.p.tick(context.Background())
}

func (f *closeFixture) open(t *testing.T, ch store.Channel) bool {
	t.Helper()
	got, err := f.srv.store.ChannelByID(context.Background(), ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	return !got.Archived()
}

// closings is the reason of each close of ch in the audit trail.
func (f *closeFixture) closings(t *testing.T, ch store.Channel) []string {
	t.Helper()
	out := []string{}
	for _, ev := range f.auditOf(t, schema.AuditActionTemporaryRoomClosed) {
		if ev.Subject == fmt.Sprintf("channel:%d", ch.ID) {
			reason, _, _ := strings.Cut(strings.TrimPrefix(ev.Detail, "reason="), " ")
			out = append(out, reason)
		}
	}
	return out
}

// wantClosed checks that ch closed once, for reason, and that nothing is left
// of it: no member, no live voice room, and no room in LiveKit.
func (f *closeFixture) wantClosed(t *testing.T, ch store.Channel, reason schema.TemporaryRoomCloseReason, rooms ...string) {
	t.Helper()
	if f.open(t, ch) {
		t.Fatalf("room %d is open, want it closed (%s)", ch.ID, reason)
	}
	if got := f.closings(t, ch); !slices.Equal(got, []string{string(reason)}) {
		t.Errorf("closes in the trail = %q, want one %s", got, reason)
	}
	members, err := f.srv.store.ListChannelMembers(context.Background(), ch.ID)
	if err != nil || len(members) != 0 {
		t.Errorf("members left = %v, %v", members, err)
	}
	live, err := f.srv.store.VoiceRoomsForChannel(context.Background(), ch.ID)
	if err != nil || len(live) != 0 {
		t.Errorf("live voice rooms left = %v, %v", live, err)
	}
	for _, room := range rooms {
		if f.lk.has(room) {
			t.Errorf("LiveKit still has %s", room)
		}
	}
	f.p.mu.Lock()
	defer f.p.mu.Unlock()
	if f.p.watches[ch.ID] != nil {
		t.Error("a closed room is still watched")
	}
}

// TestTemporaryRoomEmptyClose: a room closes once, when nobody was in it for
// the whole grace period.
func TestTemporaryRoomEmptyClose(t *testing.T) {
	t.Run("everyone left", func(t *testing.T) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den", "ann2")
		room := f.connect(t, "ann", ch)
		for range 10 {
			f.after(testGrace)
		}
		if !f.open(t, ch) {
			t.Fatal("an occupied room closed")
		}
		f.lk.setRoom(room)
		f.after(time.Second) // seen empty
		f.after(testGrace - time.Millisecond)
		if !f.open(t, ch) {
			t.Fatal("the room closed before its grace period")
		}
		f.after(time.Millisecond)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
		for range 3 {
			f.after(testGrace)
		}
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
	t.Run("somebody came back in time", func(t *testing.T) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den")
		room := f.connect(t, "ann", ch)
		f.after(time.Second)
		f.lk.setRoom(room)
		f.after(time.Second)
		f.after(testGrace / 2)
		f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 2_000})
		f.after(time.Second)
		f.lk.setRoom(room)
		f.after(time.Second)
		f.after(testGrace - time.Second)
		if !f.open(t, ch) {
			t.Fatal("the grace period did not start again")
		}
		f.after(time.Second)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
	t.Run("nobody ever connected", func(t *testing.T) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den")
		f.after(0)
		f.after(testGrace - time.Second)
		if !f.open(t, ch) {
			t.Fatal("closed too early")
		}
		f.after(time.Second)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty)
	})
	t.Run("only agents", func(t *testing.T) {
		f := newCloseFixture(t)
		// LiveKit is slow to let the agent go, so every look finds it.
		f.lk.setKeepAfterRemove(true)
		ch := f.start(t, "ann", "den")
		room := f.connect(t, "ann", ch)
		f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 1_000})
		f.after(time.Second)
		f.after(testGrace)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
	t.Run("somebody joined the channel and is on their way", func(t *testing.T) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den")
		f.after(0)
		// The store dates the join a second after the room was seen empty.
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", ch.ID, f.ids["ann2"], 0); err != nil {
			t.Fatal(err)
		}
		if _, err := openTestDB(t, f.srv).Exec("UPDATE channel_members SET created_at = ? WHERE channel_id = ? AND principal_id = ?",
			f.clock.Now().Add(time.Second).UnixMilli(), ch.ID, f.ids["ann2"]); err != nil {
			t.Fatal(err)
		}
		f.after(testGrace)
		if !f.open(t, ch) {
			t.Fatal("the room closed on a person who had just joined")
		}
		f.after(time.Second) // a new period starts
		f.after(testGrace)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty)
	})
	t.Run("a grace period shorter than an arrival", func(t *testing.T) {
		f := newCloseFixture(t)
		one := int64(1)
		if _, err := f.srv.store.PutTemporaryRoomSettings(context.Background(), "system", f.root.ID, schema.PutTemporaryRoomSettingsRequestV1{GraceSeconds: &one}, time.Now()); err != nil {
			t.Fatal(err)
		}
		ch := f.start(t, "ann", "den")
		f.after(0)
		f.after(5 * time.Second)
		room, _ := f.session(t, "ann", ch)
		f.after(time.Second)
		f.after(roomArrivalTime - 2*time.Second)
		if !f.open(t, ch) {
			t.Fatal("the room closed on somebody who was given a session and is connecting")
		}
		f.after(time.Second)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
}

// TestTemporaryRoomLastLook: a token in hand lets somebody back in without a
// word to conchd, so the closing pass asks LiveKit once more, and keeps the
// room both for whoever it finds and when it gets no answer.
func TestTemporaryRoomLastLook(t *testing.T) {
	for _, tt := range []struct {
		name string
		late func(f *closeFixture, room string)
		open bool
	}{
		{"still empty", func(*closeFixture, string) {}, false},
		{"back with the old token", func(f *closeFixture, room string) {
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 2_000})
		}, true},
		{"no answer", func(f *closeFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{room: true} })
		}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCloseFixture(t)
			ch := f.start(t, "ann", "den")
			room := f.connect(t, "ann", ch)
			f.after(time.Second)
			f.lk.setRoom(room)
			f.after(time.Second) // seen empty
			f.clock.Advance(testGrace)
			tt.late(f, room) // after the pass that would have seen it
			f.p.closeEmptyRooms(context.Background())
			if f.open(t, ch) != tt.open {
				t.Fatalf("open = %t, want %t", !tt.open, tt.open)
			}
			if !tt.open {
				return
			}
			f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil })
			f.lk.setRoom(room)
			f.after(time.Second)
			if !f.open(t, ch) {
				t.Error("the grace period did not start again")
			}
		})
	}
}

// TestTemporaryRoomUnknownIsNotEmpty: whatever goes wrong while asking who is
// in a room, the room stays open, and its grace period starts again once the
// answer is whole.
func TestTemporaryRoomUnknownIsNotEmpty(t *testing.T) {
	boom := errors.New("boom")
	for _, tt := range []struct {
		name       string
		fail, mend func(f *closeFixture, room string)
	}{
		{"LiveKit does not answer",
			func(f *closeFixture, _ string) { f.lk.setListStatus(http.StatusInternalServerError) },
			func(f *closeFixture, _ string) { f.lk.setListStatus(0) }},
		{"LiveKit answers for another room only",
			func(f *closeFixture, room string) {
				f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{room: true} })
			},
			func(f *closeFixture, _ string) { f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil }) }},
		{"the store cannot say who is a person",
			func(f *closeFixture, _ string) {
				f.p.heldOpen = func(context.Context, []int64) (bool, error) { return false, boom }
			},
			func(f *closeFixture, _ string) { f.p.heldOpen = f.srv.store.HoldsTemporaryRoomOpen }},
		{"the store cannot name the channel's rooms",
			func(f *closeFixture, _ string) {
				f.p.channelRooms = func(context.Context, int64) ([]store.VoiceRoom, error) { return nil, boom }
			},
			func(f *closeFixture, _ string) { f.p.channelRooms = f.srv.store.VoiceRoomsForChannel }},
		{"somebody whose name LiveKit garbles",
			func(f *closeFixture, room string) {
				f.lk.setKeepAfterRemove(true)
				f.lk.setRoom(room, fakeParticipant{identity: "somebody", joinedMs: 1_000})
			},
			func(f *closeFixture, room string) { f.lk.setRoom(room) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newCloseFixture(t)
			ch := f.start(t, "ann", "den")
			room := f.connect(t, "ann", ch)
			// An ordinary room in use, which LiveKit goes on answering for.
			f.lk.setRoom(f.inUse(t, f.ops), fakeParticipant{identity: f.identity("ann2"), joinedMs: 1_000})
			f.after(time.Second)
			f.lk.setRoom(room)
			f.after(time.Second)
			f.after(testGrace / 2)
			tt.fail(f, room)
			for range 5 {
				f.after(testGrace)
			}
			if !f.open(t, ch) || len(f.closings(t, ch)) != 0 {
				t.Fatal("the room closed although nobody knew who was in it")
			}
			tt.mend(f, room)
			f.after(testGrace) // the first whole answer
			f.after(testGrace - time.Second)
			if !f.open(t, ch) {
				t.Fatal("the grace period did not start again")
			}
			f.after(time.Second)
			f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
		})
	}
}

// TestTemporaryRoomCloseHalfway: a close whose transaction fails leaves the
// room as it was, with everyone in it, and another close is made later.
func TestTemporaryRoomCloseHalfway(t *testing.T) {
	f := newCloseFixture(t)
	ch := f.start(t, "ann", "den", "ann2")
	db := openTestDB(t, f.srv)
	if _, err := db.Exec(`CREATE TRIGGER fail_close BEFORE UPDATE OF archived_at ON channels BEGIN SELECT RAISE(ABORT, 'made to fail'); END`); err != nil {
		t.Fatal(err)
	}
	room := f.connect(t, "ann", ch)
	f.lk.setRoom(room)
	f.after(time.Second)
	f.after(testGrace)
	members, err := f.srv.store.ListChannelMembers(context.Background(), ch.ID)
	if !f.open(t, ch) || len(f.closings(t, ch)) != 0 || err != nil || len(members) != 2 || !f.lk.has(room) {
		t.Fatalf("half a close: open %t, trail %q, members %d, LiveKit's room %t", f.open(t, ch), f.closings(t, ch), len(members), f.lk.has(room))
	}
	if _, code := f.session(t, "ann", ch); code >= 300 {
		t.Errorf("a session after a failed close = %d", code)
	}
	if _, err := db.Exec("DROP TRIGGER fail_close"); err != nil {
		t.Fatal(err)
	}
	f.after(time.Second)
	f.after(testGrace)
	f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
}

// TestOrdinaryChannelsAreNotWatched: a temporary room beside it changes
// nothing for an ordinary channel. It is polled when it was before, and never
// closed, however long it is empty.
func TestOrdinaryChannelsAreNotWatched(t *testing.T) {
	f := newCloseFixture(t)
	room := f.inUse(t, f.ops)
	f.lk.setRoom(room)
	ch := f.start(t, "ann", "den")
	f.after(time.Second)
	f.after(time.Second)
	polled := f.lk.callsFor("ListParticipants", room)
	if polled == 0 {
		t.Fatal("the ordinary room was not polled while its session was recent")
	}
	// Past the last session, an empty ordinary room is asked about only when
	// a sweep finds it in LiveKit, as before.
	f.after(voiceSessionRecent)
	polled = f.lk.callsFor("ListParticipants", room)
	for range 20 {
		f.after(testPassGap)
	}
	if got := f.lk.callsFor("ListParticipants", room); got != polled {
		t.Errorf("an idle ordinary room was polled %d more times", got-polled)
	}
	for range 5 {
		f.after(schema.MaxTemporaryRoomGraceSeconds * time.Second)
	}
	f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty)
	if !f.open(t, f.ops) || !f.lk.has(room) || f.lk.callsFor("DeleteRoom", room) != 0 {
		t.Error("the ordinary channel lost its room")
	}
	if len(f.p.watches) != 0 || f.p.anyInUse() {
		t.Errorf("with no room left the loop does not sleep: %d watches", len(f.p.watches))
	}
}

// TestOrdinarySessionWakesBesideAnEmptyRoom: a temporary room that is only
// watched does not make the first person into an ordinary channel wait for the
// next pass; one that is in use does, as any room in use does, because no
// request may choose when a pass over somebody else's room runs.
func TestOrdinarySessionWakesBesideAnEmptyRoom(t *testing.T) {
	for _, inUse := range []bool{false, true} {
		t.Run(fmt.Sprintf("room in use %t", inUse), func(t *testing.T) {
			f := newCloseFixture(t)
			ch := f.start(t, "ann", "den")
			if inUse {
				f.connect(t, "ann", ch)
			}
			f.after(time.Second)
			select {
			case <-f.p.wakeLoop:
			default:
			}
			if _, code := f.session(t, "ann2", f.ops); code >= 300 {
				t.Fatalf("session = %d", code)
			}
			if woke := len(f.p.wakeLoop) == 1; woke == inUse {
				t.Errorf("the loop was woken: %t, want %t", woke, !inUse)
			}
			for len(f.p.wakeLoop) > 0 {
				<-f.p.wakeLoop
			}
			// Once somebody is on their way in, no further request wakes it.
			if _, code := f.session(t, "ann2", f.ops); code >= 300 || len(f.p.wakeLoop) != 0 {
				t.Errorf("a second session = %d, wakes %d", code, len(f.p.wakeLoop))
			}
		})
	}
}

// TestTemporaryRoomJoinVersusClose: a session and a close of an empty room end
// with one of them having won.
func TestTemporaryRoomJoinVersusClose(t *testing.T) {
	// ready is a room whose next turn closes it.
	ready := func(t *testing.T) (*closeFixture, store.Channel, string) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den", "ann2")
		room := f.connect(t, "ann", ch)
		f.lk.setRoom(room)
		f.after(time.Second)
		f.clock.Advance(testGrace)
		return f, ch, room
	}
	t.Run("a session noted before the commit keeps the room", func(t *testing.T) {
		f, ch, _ := ready(t)
		rooms := f.p.channelRooms
		var code int
		f.p.channelRooms = func(ctx context.Context, id int64) ([]store.VoiceRoom, error) {
			// After the timer was read, before the store is asked.
			f.p.channelRooms = rooms
			_, code = f.session(t, "ann2", ch)
			return rooms(ctx, id)
		}
		f.p.closeEmptyRooms(context.Background())
		if !f.open(t, ch) || code >= 300 || len(f.closings(t, ch)) != 0 {
			t.Fatalf("open %t, session %d, trail %q; want the session to win", f.open(t, ch), code, f.closings(t, ch))
		}
	})
	// Asked under the store's write lock, after the poller agreed to the
	// close. ann asked for a session before, so she has a holder row and no
	// write of hers waits for the commit: only awaitRoomClose keeps a token
	// from her. A share and a camera carry no token and wait on their audit
	// row, after which the store is read again (roomRotatedUnder); LiveKit
	// lists her for those, as when her client comes back just then.
	for _, tt := range []struct {
		name, who, path, body string
		back                  bool // LiveKit lists ann again
		code                  int
		error                 string
	}{
		{name: "a first session", who: "ann2", path: "session", code: http.StatusNotFound, error: "channel_not_found"},
		{name: "another session", who: "ann", path: "session", code: http.StatusNotFound, error: "channel_not_found"},
		{name: "a companion", who: "ann", path: "companion", body: `{"publish":"none","subscribe":true}`, code: http.StatusNotFound, error: "channel_not_found"},
		{name: "a share", who: "ann", path: "share", back: true, code: http.StatusConflict, error: schema.ErrorCodeVoiceNoSession},
		{name: "a camera", who: "ann", path: "camera", back: true, code: http.StatusConflict, error: schema.ErrorCodeVoiceNoSession},
	} {
		t.Run(tt.name+" asked during the commit is refused", func(t *testing.T) {
			f, ch, room := ready(t)
			asked := make(chan *httptest.ResponseRecorder, 1)
			f.p.roomCloseSeam = func() {
				if tt.back {
					f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
				}
				go func() {
					asked <- f.do(t, http.MethodPost, "/v1/channels/"+ch.Name+"/voice/"+tt.path, f.tokens[tt.who], tt.body)
				}()
				// Let the request reach the poller; it cannot be answered
				// before the commit.
				select {
				case rec := <-asked:
					t.Errorf("answered %d during the close", rec.Code)
					asked <- rec
				case <-time.After(150 * time.Millisecond):
				}
			}
			f.p.closeEmptyRooms(context.Background())
			rec := <-asked
			// The body is not printed: a wrong answer carries a token.
			if strings.Contains(rec.Body.String(), `"token"`) {
				t.Error("a token for a closed room was handed out")
			}
			if rec.Code != tt.code || errCodeIfAny(t, rec.Body.String()) != tt.error {
				t.Errorf("in a closing room = %d, want %d %s", rec.Code, tt.code, tt.error)
			}
			f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
		})
	}
	t.Run("at once", func(t *testing.T) {
		won := map[bool]int{}
		for i := range 12 {
			f, ch, room := ready(t)
			var wg sync.WaitGroup
			start := make(chan struct{})
			var code int
			wg.Go(func() { <-start; _, code = f.session(t, "ann2", ch) })
			wg.Go(func() {
				<-start
				// A session asks a few things first: later rounds let it
				// win too.
				time.Sleep(time.Duration(i) * 500 * time.Microsecond)
				f.p.closeEmptyRooms(context.Background())
			})
			close(start)
			wg.Wait()
			open := f.open(t, ch)
			if open != (code < 300) {
				t.Fatalf("open %t with session %d: want exactly one to win", open, code)
			}
			if !open {
				f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
			}
			won[open]++
		}
		t.Logf("the session won %d times, the close %d", won[true], won[false])
	})
	t.Run("an end and an empty close at once", func(t *testing.T) {
		for range 6 {
			f, ch, room := ready(t)
			var wg sync.WaitGroup
			start := make(chan struct{})
			wg.Go(func() {
				<-start
				if rec := f.do(t, http.MethodDelete, putRoomPath(ch.ID), f.rootTok, ""); rec.Code != http.StatusNoContent {
					t.Errorf("end = %d %s", rec.Code, rec.Body)
				}
			})
			wg.Go(func() { <-start; f.p.closeEmptyRooms(context.Background()) })
			close(start)
			wg.Wait()
			got := f.closings(t, ch)
			if len(got) != 1 {
				t.Fatalf("closes in the trail = %q, want one", got)
			}
			f.wantClosed(t, ch, schema.TemporaryRoomCloseReason(got[0]), room)
		}
	})
}

// TestTemporaryRoomReconcile: what a start makes of the rooms that were live
// before it.
func TestTemporaryRoomReconcile(t *testing.T) {
	t.Run("the rooms open at start are read before the loop", func(t *testing.T) {
		f := newCloseFixture(t)
		ch := f.start(t, "ann", "den")
		var first atomic.Pointer[string]
		f.p.liveRooms = func(ctx context.Context) ([]int64, error) {
			stack := string(debug.Stack())
			first.CompareAndSwap(nil, &stack)
			return f.srv.store.LiveTemporaryRooms(ctx)
		}
		f.p.start(context.Background())()
		if got := first.Load(); got == nil || strings.Contains(*got, "voicePoller).loop") {
			t.Error("a room made once the listener accepts could be taken for one from before the start")
		}
		if !f.p.startRead || !f.open(t, ch) {
			t.Error("the rooms were not read, or one was closed")
		}
	})
	t.Run("a sweep watches a room before its maker's request is over", func(t *testing.T) {
		f := newCloseFixture(t)
		one := int64(1)
		if _, err := f.srv.store.PutTemporaryRoomSettings(context.Background(), "system", f.root.ID, schema.PutTemporaryRoomSettingsRequestV1{GraceSeconds: &one}, time.Now()); err != nil {
			t.Fatal(err)
		}
		f.p.readRoomsAtStart(context.Background())
		ch, err := f.srv.store.CreateTemporaryRoom(context.Background(), f.ids["ann"], "ops2", true, schema.CreateTemporaryRoomRequestV1{Name: "den"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		f.after(0) // the sweep
		f.p.watchRoom(ch.ID)
		f.after(2 * time.Second)
		f.after(2 * time.Second)
		if !f.open(t, ch) {
			t.Fatal("the room closed before its maker could arrive")
		}
		f.after(roomArrivalTime)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty)
	})
	// left is a room from before the start: the store has it and the poller
	// never heard of it.
	left := func(t *testing.T, f *closeFixture, who, name string) (store.Channel, string) {
		t.Helper()
		ch, err := f.srv.store.CreateTemporaryRoom(context.Background(), f.ids[who], "ops2", true, schema.CreateTemporaryRoomRequestV1{Name: name}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return ch, f.holder(t, who, ch).RoomName
	}
	one := func(t *testing.T) (*closeFixture, store.Channel, string) {
		f := newCloseFixture(t)
		ch, room := left(t, f, "ann", "den")
		return f, ch, room
	}
	t.Run("an occupied room stays open", func(t *testing.T) {
		f, ch, room := one(t)
		f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
		for range 5 {
			f.after(testGrace)
		}
		if !f.open(t, ch) || len(f.closings(t, ch)) != 0 {
			t.Fatal("a restart closed an occupied room")
		}
		f.lk.setRoom(room)
		f.after(time.Second)
		f.after(testGrace)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
	t.Run("a room LiveKit does not have is closed once", func(t *testing.T) {
		f, ch, _ := one(t)
		f.after(0)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseReconciled)
		for range 5 {
			f.after(testGrace)
		}
		f.wantClosed(t, ch, schema.TemporaryRoomCloseReconciled)
	})
	t.Run("an empty room LiveKit still has gets its grace period", func(t *testing.T) {
		f, ch, room := one(t)
		f.lk.setRoom(room)
		f.after(0)
		f.after(testGrace - time.Second)
		if !f.open(t, ch) {
			t.Fatal("closed at once")
		}
		f.after(time.Second)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseEmpty, room)
	})
	t.Run("LiveKit does not answer at the start", func(t *testing.T) {
		f, ch, room := one(t)
		gone, _ := left(t, f, "ann2", "gone")
		f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
		f.lk.setListStatus(http.StatusInternalServerError)
		for range 5 {
			f.after(testGrace)
		}
		if !f.open(t, ch) || !f.open(t, gone) {
			t.Fatal("a room was closed on no answer")
		}
		f.lk.setListStatus(0)
		f.after(testGrace)
		f.wantClosed(t, gone, schema.TemporaryRoomCloseReconciled)
		if !f.open(t, ch) {
			t.Fatal("an occupied room closed")
		}
	})
	t.Run("the store cannot say which rooms are live", func(t *testing.T) {
		f, ch, _ := one(t)
		f.p.liveRooms = func(context.Context) ([]int64, error) { return nil, errors.New("boom") }
		f.after(0)
		if !f.open(t, ch) {
			t.Fatal("closed")
		}
		f.p.liveRooms = f.srv.store.LiveTemporaryRooms
		f.after(testGrace)
		f.wantClosed(t, ch, schema.TemporaryRoomCloseReconciled)
	})
	t.Run("somebody asks for voice before the first sweep is over", func(t *testing.T) {
		f, ch, _ := one(t)
		var once sync.Once
		// LiveKit's list is taken by now, without the session's room.
		stored := f.p.storedRooms
		f.p.storedRooms = func(ctx context.Context) ([]store.VoiceRoom, error) {
			once.Do(func() {
				if _, code := f.session(t, "ann", ch); code >= 300 {
					t.Errorf("session = %d", code)
				}
			})
			return stored(ctx)
		}
		f.after(0)
		if !f.open(t, ch) || len(f.closings(t, ch)) != 0 {
			t.Fatal("the room closed under a person who was joining")
		}
	})
	t.Run("a room made after the start is not one", func(t *testing.T) {
		f := newCloseFixture(t)
		f.p.readRoomsAtStart(context.Background())
		ch := f.start(t, "ann", "den")
		f.after(0)
		if !f.open(t, ch) {
			t.Fatal("a new room was reconciled away")
		}
	})
}

// TestTemporaryRoomCloseLiveKitDown: LiveKit failing to delete the room takes
// nothing back and repeats nothing; the sweep finishes it.
func TestTemporaryRoomCloseLiveKitDown(t *testing.T) {
	f := newCloseFixture(t)
	ch := f.start(t, "ann", "den", "ann2")
	room := f.connect(t, "ann", ch)
	f.after(time.Second)
	f.lk.setDeleteStatus(http.StatusInternalServerError)
	if rec := f.do(t, http.MethodDelete, putRoomPath(ch.ID), f.tokens["ann"], ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	f.wantClosed(t, ch, schema.TemporaryRoomCloseEnded)
	if !f.lk.in(room, f.identity("ann")) {
		t.Fatal("the fake let ann go: the test shows nothing")
	}
	if _, code := f.session(t, "ann", ch); code < 400 {
		t.Errorf("a session in a closed room = %d", code)
	}
	f.lk.setDeleteStatus(0)
	f.after(voiceSweepRetry)
	f.wantClosed(t, ch, schema.TemporaryRoomCloseEnded, room)
}

// TestTemporaryRoomsOffRoute: switching the feature off over REST ends every
// room, its LiveKit room and its members' sockets, and is not refused.
func TestTemporaryRoomsOffRoute(t *testing.T) {
	f := newCloseFixture(t)
	bob := f.ids["bob"]
	if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, bob, 0); err != nil {
		t.Fatal(err)
	}
	chs, rooms := []store.Channel{}, []string{}
	for _, who := range []string{"ann", "ann2", "bob"} {
		ch := f.start(t, who, "room-of-"+who)
		chs, rooms = append(chs, ch), append(rooms, f.connect(t, who, ch))
	}
	rec := f.do(t, http.MethodPut, "/v1/temporary-rooms/settings", f.rootTok, `{"enabled":false}`)
	if rec.Code != http.StatusOK || decodeBody[schema.TemporaryRoomSettingsV1](t, rec).Enabled {
		t.Fatalf("off = %d %s", rec.Code, rec.Body)
	}
	for i, ch := range chs {
		f.wantClosed(t, ch, schema.TemporaryRoomCloseFeatureOff, rooms[i])
	}
	if rec := f.do(t, http.MethodPost, createRoomPath("ops2"), f.tokens["ann"], `{}`); rec.Code != http.StatusConflict {
		t.Errorf("a new room with the feature off = %d %s", rec.Code, rec.Body)
	}
}

// TestRoomsLeftWithoutLiveKit: rooms that are open when a server comes back
// without LiveKit. Nothing closes them by itself, since nobody can tell that
// they are empty. Ending one and turning the feature off close them, as with
// LiveKit, and no new one is started.
func TestRoomsLeftWithoutLiveKit(t *testing.T) {
	f := newRoomRouteFixture(t)
	f.srv.lk = nil // what a start without the LiveKit settings leaves
	ctx := context.Background()
	open := func(id int64) bool {
		t.Helper()
		ch, err := f.srv.store.ChannelByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return !ch.Archived()
	}
	old := func(who store.Principal, name string) int64 {
		t.Helper()
		ch, err := f.srv.store.CreateTemporaryRoom(ctx, who.ID, f.pubJoined.Name, true, schema.CreateTemporaryRoomRequestV1{Name: name}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return ch.ID
	}
	den, loft, attic := old(f.member, "den"), old(f.carol, "loft"), old(f.root, "attic")
	clock := newTestClock()
	f.srv.voice.now = clock.Now
	for range 3 {
		clock.Set(clock.Now().Add(2 * schema.MaxTemporaryRoomGraceSeconds * time.Second))
		f.srv.voice.tick(ctx)
	}
	if !open(den) || !open(loft) || !open(attic) {
		t.Fatal("a room closed by itself, and nobody can know that it is empty")
	}
	for who, id := range map[string]int64{f.memberTok: den, f.member2Tok: loft} { // its owner; the lobby's manager
		if rec := f.do(t, http.MethodDelete, putRoomPath(id), who, ""); rec.Code != http.StatusNoContent || open(id) {
			t.Errorf("end room %d = %d %s, open %t", id, rec.Code, rec.Body, open(id))
		}
	}
	if !open(attic) {
		t.Error("another room was closed too")
	}
	assertErrorBody(t, f.do(t, http.MethodPost, createRoomPath(f.pubJoined.Name), f.memberTok, `{}`), http.StatusServiceUnavailable, schema.ErrorCodeVoiceNotConfigured)
	if rec := f.do(t, http.MethodPut, "/v1/temporary-rooms/settings", f.rootTok, `{"enabled":false}`); rec.Code != http.StatusOK || open(attic) {
		t.Errorf("off = %d %s, open %t", rec.Code, rec.Body, open(attic))
	}
}

// TestEndTemporaryRoomRoute: who may end a room over REST, what everyone else
// is told, and that a second time changes nothing.
func TestEndTemporaryRoomRoute(t *testing.T) {
	for _, tt := range []struct {
		name   string
		token  func(f *roomRouteFixture) string
		path   func(f *roomRouteFixture, room int64) int64
		status int
		code   string
	}{
		{name: "the room's owner", token: func(f *roomRouteFixture) string { return f.memberTok }, status: 204},
		{name: "a lobby manager who is not in it", token: func(f *roomRouteFixture) string { return f.member2Tok }, status: 204},
		{name: "a holder of manage_channels who is not in it", token: func(f *roomRouteFixture) string { return f.rootTok }, status: 204},
		{name: "a member of the room", token: func(f *roomRouteFixture) string { return f.carolTok }, status: 403, code: "forbidden"},
		{name: "a member of the lobby only", token: func(f *roomRouteFixture) string { return f.guestTok }, status: 404, code: "channel_not_found"},
		{name: "an agent", token: func(f *roomRouteFixture) string { return f.agTok }, status: 403, code: "forbidden"},
		{name: "nobody", token: func(*roomRouteFixture) string { return "" }, status: 401, code: "unauthenticated"},
		{name: "an ordinary channel", token: func(f *roomRouteFixture) string { return f.rootTok }, path: func(f *roomRouteFixture, _ int64) int64 { return f.pubJoined.ID }, status: 404, code: "channel_not_found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol)
			id := room.ID
			if tt.path != nil {
				id = tt.path(f, id)
			}
			for n := range 2 {
				rec := f.do(t, http.MethodDelete, putRoomPath(id), tt.token(f), "")
				if tt.code != "" {
					assertErrorBody(t, rec, tt.status, tt.code)
					continue
				}
				// Once closed, its owner is a stranger to it; the other two
				// still may, and it is still closed.
				want := tt.status
				if n == 1 && tt.name == "the room's owner" {
					want = http.StatusNotFound
				}
				if rec.Code != want {
					t.Fatalf("request %d = %d %s, want %d", n+1, rec.Code, rec.Body, want)
				}
			}
			var archived, left int
			if err := openTestDB(t, f.srv).QueryRow("SELECT archived_at IS NOT NULL, (SELECT count(*) FROM channel_members WHERE channel_id = channels.id) FROM channels WHERE id = ?", room.ID).Scan(&archived, &left); err != nil {
				t.Fatal(err)
			}
			closed := 0
			if tt.status == http.StatusNoContent {
				closed = 1
			}
			if rows := f.auditOf(t, "temporary_room_closed"); len(rows) != closed || archived != closed || (left == 0) != (closed == 1) {
				t.Errorf("closed %d times (archived %d, %d members left), want %d: %+v", len(rows), archived, left, closed, rows)
			}
		})
	}
}

// TestLobbyWithLiveRoomsRoute: a lobby with a live room keeps its mark, its
// visibility and its life, each refused 409 temporary_rooms_live, until the
// room has ended; and a room is neither archived nor opened by the channel
// settings.
func TestLobbyWithLiveRoomsRoute(t *testing.T) {
	settings := func(id int64) string { return fmt.Sprintf("/v1/channels/%d/settings", id) }
	for name, body := range map[string]string{
		"private":  `{"visibility":"private"}`,
		"archived": `{"archived":true}`,
		"unmarked": `{"temporary_room_lobby":false}`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRoomRouteFixture(t)
			room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`)
			assertErrorBody(t, f.do(t, http.MethodPut, settings(f.pubJoined.ID), f.rootTok, body), http.StatusConflict, schema.ErrorCodeTemporaryRoomsLive)
			for _, archived := range []string{`{"archived":true}`, `{"archived":false}`} {
				assertErrorBody(t, f.do(t, http.MethodPut, settings(room.ID), f.rootTok, archived), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
			}
			if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("end = %d %s", rec.Code, rec.Body)
			}
			if rec := f.do(t, http.MethodPut, settings(f.pubJoined.ID), f.rootTok, body); rec.Code != http.StatusOK {
				t.Errorf("after the room ended = %d %s", rec.Code, rec.Body)
			}
			assertErrorBody(t, f.do(t, http.MethodPut, settings(room.ID), f.rootTok, `{"archived":false}`), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
		})
	}
}

// uploadToRoom puts a file in room as tok. The channel is an ordinary one for
// the moment of the upload, so the test stands whether or not a room takes
// files.
func (f *roomRouteFixture) uploadToRoom(t *testing.T, room schema.ChannelV0, tok, content string) int64 {
	t.Helper()
	mark := func(temporary int) {
		if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET temporary = ? WHERE id = ?", temporary, room.ID); err != nil {
			t.Fatal(err)
		}
	}
	mark(0)
	defer mark(1)
	return f.upload(t, room.Name, tok, content)
}

func (f *roomRouteFixture) upload(t *testing.T, channel, tok, content string) int64 {
	t.Helper()
	rec := f.do(t, http.MethodPost, uploadPath(channel, "note.txt"), tok, content)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.FileV1](t, rec).ID
}

func (f *roomRouteFixture) post(t *testing.T, channel, tok, body string) int64 {
	t.Helper()
	rec := f.do(t, http.MethodPost, "/v2/channels/"+channel+"/messages", tok, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("post = %d %s", rec.Code, rec.Body)
	}
	return decodeBody[schema.PostMessageResponseV2](t, rec).Message.ID
}

// TestClosedRoomIsReadOnlyByModerators: once a room is closed no route that
// reads messages answers anyone about it, the server's owner included, but the
// one that is for it; that one answers two permissions and records each read.
func TestClosedRoomIsReadOnlyByModerators(t *testing.T) {
	f := newRoomRouteFixture(t)
	f.srv.cfg.DataDir, f.srv.cfg.MaxUploadBytes = t.TempDir(), testUploadLimit
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol, f.root)
	file := f.uploadToRoom(t, room, f.carolTok, "pineapple file")
	first := f.post(t, "den", f.carolTok, attachBody("pineapple one", "", file))
	reply := f.post(t, "den", f.memberTok, fmt.Sprintf(`{"body":"pineapple two","thread_root_id":%d}`, first))
	if rec := f.do(t, http.MethodPut, fmt.Sprintf("/v2/channels/den/messages/%d/reactions/%s", first, url.PathEscape("\U0001F44D")), f.memberTok, ""); rec.Code/100 != 2 {
		t.Fatalf("react = %d %s", rec.Code, rec.Body)
	}

	// A whisper stays with the two it was between: the server's owner was in
	// the room and still never reads it (ADR-005).
	f.post(t, "den", f.carolTok, fmt.Sprintf(`{"body":"pineapple secret","audience":{"kind":"principals","principal_ids":[%d]}}`, f.member.ID))

	closedPath := putRoomPath(room.ID) + "/messages"
	assertErrorBody(t, f.do(t, http.MethodGet, closedPath, f.rootTok, ""), http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed)
	base := fmt.Sprintf("/v2/channels/den/messages/%d", first)
	reads := []string{
		"/v0/channels/den/messages", "/v1/channels/den/messages", "/v2/channels/den/messages", "/v2/channels/den/messages?order=desc",
		fmt.Sprintf("/v2/channels/den/messages?thread=%d", first), "/v2/channels/den/messages/search?q=pineapple",
		base + "/reactions", base + "/reactions/" + url.PathEscape("\U0001F44D"), fmt.Sprintf("/v2/channels/den/reactions?messages=%d", first),
		fmt.Sprintf("/v1/channels/den/authors?ids=%d", f.member.ID), "/v1/channels/den/members",
		fmt.Sprintf("/v2/files/%d", file), fmt.Sprintf("/v2/files/%d/meta", file),
	}
	for _, path := range reads {
		if rec := f.do(t, http.MethodGet, path, f.carolTok, ""); rec.Code != http.StatusOK {
			t.Fatalf("GET %s in a live room = %d %s: the test would show nothing", path, rec.Code, rec.Body)
		}
	}
	if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	for who, tok := range map[string]string{"its owner": f.memberTok, "who was in it": f.carolTok, "the server's owner": f.rootTok, "an operator": f.opTok, "a lobby manager": f.member2Tok, "an agent": f.agTok} {
		for _, path := range reads {
			rec := f.do(t, http.MethodGet, path, tok, "")
			// An operator is told of the channel, which has no member and no
			// author any more.
			none := rec.Body.String() == "{\"members\":[]}\n" || rec.Body.String() == "{\"authors\":[]}\n"
			if (rec.Code == http.StatusOK && !none) || strings.Contains(rec.Body.String(), "pineapple") {
				t.Errorf("%s: GET %s of a closed room = %d %s", who, path, rec.Code, rec.Body)
			}
		}
		for _, path := range []string{"/v1/read-state", "/v2/notifications/pending", "/v1/notifications/pending", "/v1/notifications/channels", "/v1/channels", "/v1/directory/channels", "/v1/runs", "/v1/audit"} {
			if rec := f.do(t, http.MethodGet, path, tok, ""); strings.Contains(rec.Body.String(), "pineapple") {
				t.Errorf("%s: GET %s shows a closed room's message: %s", who, path, rec.Body)
			}
		}
	}

	for _, who := range []struct {
		name, tok string
		status    int
		code      string
	}{
		{"its owner", f.memberTok, 403, "forbidden"},
		{"who was in it", f.carolTok, 403, "forbidden"},
		{"a lobby manager", f.member2Tok, 403, "forbidden"},
		{"a guest", f.guestTok, 403, "forbidden"},
		{"an agent", f.agTok, 403, "forbidden"},
		{"nobody", "", 401, "unauthenticated"},
	} {
		assertErrorBody(t, f.do(t, http.MethodGet, closedPath, who.tok, ""), who.status, who.code)
	}
	if rows := f.auditOf(t, "temporary_room_read"); len(rows) != 0 {
		t.Fatalf("refused reads are recorded as reads: %+v", rows)
	}
	get := func(query string) schema.ListMessagesResponseV2 {
		t.Helper()
		rec := f.do(t, http.MethodGet, closedPath+query, f.rootTok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d %s", closedPath, query, rec.Code, rec.Body)
		}
		return decodeBody[schema.ListMessagesResponseV2](t, rec)
	}
	page := get("?limit=1")
	if len(page.Messages) != 1 || page.Messages[0].Body != "pineapple one" || page.NextAfter != first {
		t.Errorf("the first page = %+v", page)
	}
	if page = get(fmt.Sprintf("?after=%d", first)); len(page.Messages) != 1 || page.Messages[0].ID != reply || page.NextAfter != 0 {
		t.Errorf("the second page = %+v", page)
	}
	if page = get("?order=desc&limit=1"); len(page.Messages) != 1 || page.Messages[0].ID != reply {
		t.Errorf("newest first = %+v", page)
	}
	rows := f.auditOf(t, "temporary_room_read")
	if len(rows) != 3 || rows[0].Actor != principalActorOf(f.root.ID) || rows[0].Subject != fmt.Sprintf("channel:%d", room.ID) || strings.Contains(fmt.Sprint(rows), "pineapple") {
		t.Errorf("three reads are on the record as %+v", rows)
	}
	for _, query := range []string{"?limit=0", "?limit=101", "?after=x"} {
		assertErrorBody(t, f.do(t, http.MethodGet, closedPath+query, f.rootTok, ""), http.StatusBadRequest, "invalid_request")
	}

	// An operator holds manage_channels by default; without both permissions
	// the store refuses, and with read_audit_log alone it does not.
	setOperatorCell := func(perm schema.Permission, granted bool) {
		t.Helper()
		doc, err := f.srv.store.Permissions(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.srv.store.PutPermissions(context.Background(), principalActorOf(f.root.ID), f.root.ID, schema.PutPermissionsRequestV1{
			Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: perm, Role: schema.PermissionRoleOperator, Granted: granted}}}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	setOperatorCell(schema.PermManageChannels, false)
	assertErrorBody(t, f.do(t, http.MethodGet, closedPath, f.opTok, ""), http.StatusForbidden, schema.ErrorCodePermissionDenied)
	setOperatorCell(schema.PermReadAuditLog, true)
	if rec := f.do(t, http.MethodGet, closedPath, f.opTok, ""); rec.Code != http.StatusOK {
		t.Errorf("a holder of read_audit_log = %d %s", rec.Code, rec.Body)
	}
}

// TestPurgeTemporaryRoomFiles: seven days after a room closed its messages go
// and so do its files' bytes on disk, but not bytes a file elsewhere shares,
// nor anything a day too early.
func TestPurgeTemporaryRoomFiles(t *testing.T) {
	f := newRoomRouteFixture(t)
	dir := t.TempDir()
	f.srv.cfg.DataDir, f.srv.cfg.MaxUploadBytes = dir, testUploadLimit
	ctx := context.Background()
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`, f.carol)
	// The uploads first: a channel with messages does not become a room.
	files := []int64{f.uploadToRoom(t, room, f.carolTok, "only here"), f.uploadToRoom(t, room, f.carolTok, "also elsewhere")}
	for _, file := range files {
		f.post(t, "den", f.carolTok, attachBody("see", "", file))
	}
	kept := f.upload(t, "town-square", f.carolTok, "also elsewhere")
	f.post(t, "town-square", f.carolTok, attachBody("see", "", kept))
	if n := blobCount(t, dir); n != 2 {
		t.Fatalf("%d blobs on disk, want 2", n)
	}
	purge := func(after time.Duration) {
		at := time.Now().Add(after)
		f.srv.now = func() time.Time { return at }
		f.srv.purgeTemporaryRooms(ctx)
	}
	messages := func() (n int) {
		if err := openTestDB(t, f.srv).QueryRow("SELECT count(*) FROM messages WHERE channel_id = ? AND body <> ''", room.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	purge(30 * 24 * time.Hour)
	if n := messages(); n != 2 {
		t.Fatalf("a live room has %d messages after a purge, want 2", n)
	}
	f.srv.now = time.Now
	if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	purge(store.TemporaryRoomRetention - time.Hour)
	if n, b := messages(), blobCount(t, dir); n != 2 || b != 2 {
		t.Fatalf("an hour early: %d messages and %d blobs, want 2 and 2", n, b)
	}
	purge(store.TemporaryRoomRetention + time.Hour)
	if n, b := messages(), blobCount(t, dir); n != 0 || b != 1 {
		t.Errorf("after seven days: %d messages and %d blobs, want 0 and 1", n, b)
	}
	if rec := f.do(t, http.MethodGet, fmt.Sprintf("/v2/files/%d", kept), f.carolTok, ""); rec.Code != http.StatusOK || rec.Body.String() != "also elsewhere" {
		t.Errorf("the lobby's file = %d %s", rec.Code, rec.Body)
	}
	if rows := f.auditOf(t, "temporary_room_purged"); len(rows) != 1 || len(f.auditOf(t, "temporary_room_closed")) != 1 {
		t.Errorf("the audit trail has %d purges: %+v", len(rows), rows)
	}
	if _, err := f.srv.store.ChannelByName(ctx, "den"); err != nil {
		t.Errorf("the channel row: %v", err)
	}
	purge(store.TemporaryRoomRetention + 2*time.Hour)
	if rows := f.auditOf(t, "temporary_room_purged"); len(rows) != 1 {
		t.Errorf("a second purge is on the record: %+v", rows)
	}
}

// TestPurgeRunsToTheEnd: a room with more messages than one transaction takes
// is purged whole in one run of the purger.
func TestPurgeRunsToTheEnd(t *testing.T) {
	f := newRoomRouteFixture(t)
	room := startRoom(t, f.authFixture, f.memberTok, f.pubJoined.Name, `{"name":"den"}`)
	db := openTestDB(t, f.srv)
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 600)
		INSERT INTO messages (channel_id, author_id, body, created_at) SELECT ?, ?, 'm' || i, 1 FROM n`, room.ID, f.member.ID); err != nil {
		t.Fatal(err)
	}
	if rec := f.do(t, http.MethodDelete, putRoomPath(room.ID), f.memberTok, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("end = %d %s", rec.Code, rec.Body)
	}
	at := time.Now().Add(store.TemporaryRoomRetention + time.Hour)
	f.srv.now = func() time.Time { return at }
	f.srv.purgeTemporaryRooms(context.Background())
	var left int
	if err := db.QueryRow("SELECT count(*) FROM messages WHERE channel_id = ? AND body <> ''", room.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d messages are left, %v", left, err)
	}
}
