package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3857: a presence document says available: true only when conchd knows
// who is in the channel's room. "Available, and nobody there" ends a screen
// share in the browser, so it must not be said of a room nobody has read yet.

// presenceVersions is every version of the presence document.
var presenceVersions = []string{schema.VoicePresenceSchemaV1, schema.VoicePresenceSchemaV2, schema.VoicePresenceSchemaV3}

// unreadDoc is what every version of a presence document has in common.
type unreadDoc struct {
	Schema    string `json:"schema"`
	Available bool   `json:"available"`
	Rooms     []struct {
		Participants []struct {
			PrincipalID int64 `json:"principal_id"`
			Sharing     bool  `json:"sharing"`
		} `json:"participants"`
	} `json:"rooms"`
	CameraEnded *schema.VoiceCameraEnded `json:"camera_ended"`
}

// says puts a document in one word or two: "unavailable", "nobody", or how
// many people it shows, with "sharing" when one of them is.
func (d unreadDoc) says() string {
	n, sharing := 0, ""
	for _, r := range d.Rooms {
		n += len(r.Participants)
		for _, p := range r.Participants {
			if p.Sharing {
				sharing = ", sharing"
			}
		}
	}
	switch {
	case !d.Available && n == 0:
		return "unavailable"
	case !d.Available:
		return "unavailable with people"
	case n == 0:
		return "nobody"
	}
	return string(rune('0'+n)) + " there" + sharing
}

func (f *presenceFixture) saysOf(t *testing.T, ch store.Channel) string {
	t.Helper()
	raw, err := json.Marshal(f.snap(t, ch))
	if err != nil {
		t.Fatal(err)
	}
	var d unreadDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d.says()
}

// unreadSocket is an open presence socket of ann's in ops.
type unreadSocket struct {
	f    *presenceFixture
	conn *websocket.Conn
	ver  string
	ends int64
}

func (f *presenceFixture) unreadSocket(t *testing.T, version string) *unreadSocket {
	t.Helper()
	conn, _, err := dialVoice(t, wsTestServer(t, f.srv), "ops&"+schema.VoicePresenceSchemaParam+"="+version, f.tokens["ann"])
	if err != nil {
		t.Fatal(err)
	}
	return &unreadSocket{f: f, conn: conn, ver: version}
}

func (s *unreadSocket) next(t *testing.T) unreadDoc {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, raw, err := s.conn.Read(ctx)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var d unreadDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if d.Schema != s.ver {
		t.Fatalf("frame is a %s, want %s", d.Schema, s.ver)
	}
	return d
}

// require reads the next frame.
func (s *unreadSocket) require(t *testing.T, when, want string) {
	t.Helper()
	if got := s.next(t).says(); got != want {
		t.Fatalf("%s: the next document says %q, want %q", when, got, want)
	}
}

// requireNow requires that whatever the socket was sent up to this moment says
// want. It proves that without waiting for a frame that must not come: it
// gives the reader something new to be told (a camera claim of theirs that
// ended, which an unavailable document carries too) and reads up to that.
func (s *unreadSocket) requireNow(t *testing.T, when, want string) {
	t.Helper()
	s.ends++
	at := schema.NewTimestamp(time.Unix(s.ends, 0))
	p := s.f.srv.voice
	p.mu.Lock()
	p.cameraEnded[voiceShareEndKey{channelID: s.f.ops.ID, principalID: s.f.ids["ann"]}] = schema.VoiceCameraEnded{StartedAt: at, EndedAt: at, Reason: schema.VoiceCameraEndIdle}
	p.mu.Unlock()
	p.notify(s.f.ops.ID)
	for {
		d := s.next(t)
		if got := d.says(); got != want {
			t.Fatalf("%s: a document says %q, want %q", when, got, want)
		}
		if d.CameraEnded != nil && d.CameraEnded.StartedAt.Time().Equal(at.Time()) {
			return
		}
	}
}

// tickHeld runs one turn of the poller's loop and calls during while the turn
// waits for LiveKit to say who is in a room: after the sweep, before the pass
// has read anything.
func (f *presenceFixture) tickHeld(t *testing.T, during func()) {
	t.Helper()
	hold, done := make(chan struct{}), make(chan struct{})
	f.lk.setHoldList(hold)
	go func() {
		defer close(done)
		f.srv.voice.tick(context.Background())
	}()
	release := func() {
		f.lk.setHoldList(nil)
		close(hold)
		<-done
	}
	select {
	case <-f.lk.entered:
	case <-time.After(10 * time.Second):
		release()
		t.Fatal("the turn asked for nobody's room")
	}
	defer release()
	during()
}

// A sweep is due at the very moment LiveKit answers again. The sharer's socket
// goes from "unavailable" to the real document, with nothing between, while
// /healthz and a channel nobody is in say at once that voice works.
func TestVoicePresenceAfterAnOutageWaitsForTheRoom(t *testing.T) {
	for _, version := range presenceVersions {
		t.Run(version, func(t *testing.T) {
			f, room := newShareFixture(t)
			f.room(t, f.ops2)
			f.mustClaim(t, "ann")
			f.publish(room, "ann", true, true)
			f.srv.voice.tick(context.Background())
			s := f.unreadSocket(t, version)
			s.require(t, "before", "2 there, sharing")

			f.lk.setListStatus(http.StatusServiceUnavailable)
			f.clock.Advance(testPassGap)
			f.pass(t)
			s.require(t, "the outage", "unavailable")

			f.lk.setListStatus(0)
			f.clock.Advance(voiceSweepInterval)
			f.tickHeld(t, func() {
				if got := f.srv.voice.health(); got != schema.HealthVoiceOK {
					t.Errorf("health = %q, want ok: LiveKit answered", got)
				}
				if got := f.saysOf(t, f.ops2); got != "nobody" {
					t.Errorf("a channel nobody is in says %q, want %q", got, "nobody")
				}
				s.requireNow(t, "LiveKit answers, the room is not read", "unavailable")
			})
			s.require(t, "the room is read", "2 there, sharing")
		})
	}
}

// LiveKit answers for one room and not for another: the channel of the other
// is not available until its room is read again, and no longer than
// voiceUnreadHold. Nobody is kept from joining meanwhile.
func TestVoicePresenceOneFailedRoomPoll(t *testing.T) {
	f, room := newShareFixture(t)
	f.lk.setRoom(f.inUse(t, f.ops2), fakeParticipant{identity: f.identity("ann"), joinedMs: 3_000})
	f.mustClaim(t, "ann")
	f.publish(room, "ann", true, true)
	f.pass(t)
	s := f.unreadSocket(t, schema.VoicePresenceSchemaV3)
	s.require(t, "before", "2 there, sharing")
	fails := func(on bool) {
		f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{room: on} })
	}

	fails(true)
	f.pass(t)
	s.require(t, "one failed poll", "unavailable")
	if got := f.saysOf(t, f.ops2); got != "1 there" {
		t.Errorf("the other channel says %q, want %q", got, "1 there")
	}
	if res := f.session(t, "ann2", "ops"); res.status != http.StatusOK {
		t.Errorf("a session while the room is unread: %d %s, want 200", res.status, res.body)
	}
	fails(false)
	f.clock.Advance(testPassGap)
	f.pass(t)
	s.requireNow(t, "read again", "2 there, sharing")

	// It stays unreadable: after voiceUnreadHold the channel is available,
	// with nobody, and the pass that finds so tells the socket.
	fails(true)
	f.pass(t)
	s.requireNow(t, "failed again", "unavailable")
	f.clock.Advance(voiceUnreadHold - time.Millisecond)
	f.pass(t)
	s.requireNow(t, "just before the limit", "unavailable")
	f.clock.Advance(time.Millisecond)
	f.pass(t)
	s.require(t, "at the limit", "nobody")
	fails(false)
	f.pass(t)
	s.require(t, "read at last", "2 there, sharing")
}

// conchd starts while people are in a room: nothing is known of the room until
// the first pass has read it, and the channel says so. A channel without a
// room in LiveKit, or that never had one, is available at once.
func TestVoicePresenceAtStartWaitsForTheRoom(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	f.lk.setRoom(f.room(t, f.ops), fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
	f.room(t, f.ops2)
	never, err := f.srv.store.CreateChannel(context.Background(), "never")
	if err != nil {
		t.Fatal(err)
	}
	s := f.unreadSocket(t, schema.VoicePresenceSchemaV3)
	s.require(t, "before the first contact", "unavailable")
	f.tickHeld(t, func() {
		if got := f.srv.voice.health(); got != schema.HealthVoiceOK {
			t.Errorf("health = %q, want ok: LiveKit answered", got)
		}
		for _, ch := range []store.Channel{f.ops2, never} {
			if got := f.saysOf(t, ch); got != "nobody" {
				t.Errorf("%s says %q, want %q", ch.Name, got, "nobody")
			}
		}
		s.requireNow(t, "the first sweep is answered, the room is not read", "unavailable")
	})
	s.require(t, "the room is read", "1 there")
}

// Nothing holds a channel back once LiveKit answers and there is nothing left
// to read: one turn of the loop after an outage says "nobody" for each of
// these, and not "unavailable" for ever.
func TestVoicePresenceRoomsThatCannotHoldAChannelBack(t *testing.T) {
	ctx := context.Background()
	joined := func(t *testing.T, f *presenceFixture) string {
		room := f.inUse(t, f.ops)
		f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
		return room
	}
	forget := func(f *presenceFixture, room string) {
		f.lk.config(func(l *scriptedLiveKit) { delete(l.rooms, room) })
	}
	tests := []struct {
		name string
		// before the outage, which a pass sees; then during it.
		before func(t *testing.T, f *presenceFixture) string
		during func(t *testing.T, f *presenceFixture, room string)
	}{
		{"LiveKit forgot a room with somebody in it", joined,
			func(_ *testing.T, f *presenceFixture, room string) { forget(f, room) }},
		{"a room that was idle", func(t *testing.T, f *presenceFixture) string {
			room := f.inUse(t, f.ops)
			f.pass(t)
			f.clock.Advance(voiceSessionRecent)
			f.inUse(t, f.ops2) // so that the outage is noticed by a pass
			return room
		}, func(*testing.T, *presenceFixture, string) {}},
		{"a session nobody used, no longer recent when LiveKit is back", func(t *testing.T, f *presenceFixture) string {
			return f.inUse(t, f.ops)
		}, func(_ *testing.T, f *presenceFixture, _ string) { f.clock.Advance(voiceSessionRecent) }},
		{"the room was replaced during the outage", func(t *testing.T, f *presenceFixture) string {
			f.holder(t, "ann", f.ops)
			return joined(t, f)
		}, func(t *testing.T, f *presenceFixture, _ string) {
			if _, err := f.srv.store.RevokeAllCredentials(ctx, "system", f.ids["ann"]); err != nil {
				t.Fatal(err)
			}
			f.srv.voicePrincipalLostAccess(ctx, f.ids["ann"], voiceReasonCredsRevoked)
			f.inUse(t, f.ops) // the new room, beside the retired one
		}},
		{"the channel was renamed", joined, func(t *testing.T, f *presenceFixture, room string) {
			f.renameChannel(t, f.ops.ID, "ops", "operations")
			forget(f, room)
		}},
		{"the stored rooms cannot be read", joined, func(_ *testing.T, f *presenceFixture, room string) {
			forget(f, room)
			f.srv.voice.storedRooms = func(context.Context) ([]store.VoiceRoom, error) { return nil, errors.New("injected store failure") }
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			room := tt.before(t, f)
			f.srv.voice.tick(ctx)
			f.lk.setListStatus(http.StatusServiceUnavailable)
			f.clock.Advance(testPassGap)
			f.pass(t)
			if got := f.saysOf(t, f.ops); got != "unavailable" {
				t.Fatalf("during the outage: %q", got)
			}
			tt.during(t, f, room)
			f.lk.setListStatus(0)
			f.clock.Advance(voiceSweepInterval)
			f.srv.voice.tick(ctx)
			if got := f.saysOf(t, f.ops); got != "nobody" {
				t.Errorf("one turn after LiveKit is back: %q, want %q", got, "nobody")
			}
		})
	}
}
