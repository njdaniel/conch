package server

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The room feed of a cell host (issue #3288). With Config.Host nil, or a
// host without a feed, a Server's sweep lists LiveKit itself exactly as
// before; under a host's feed it never lists LiveKit, takes the host's
// listing, and deletes no orphan while the host's sweep gate is shut.

// fakeRoomFeed is a host's room feed as a test scripts it.
type fakeRoomFeed struct {
	mu    sync.Mutex
	rooms []livekit.Room
	err   error
	may   bool
	asked []string
}

func (f *fakeRoomFeed) Rooms(_ context.Context, community string) ([]livekit.Room, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, community)
	if f.err != nil {
		return nil, f.err
	}
	return slices.Clone(f.rooms), nil
}

func (f *fakeRoomFeed) MaySweep() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.may
}

func (f *fakeRoomFeed) askedBy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

// sweepWorld is the rooms of one sweep test: a live room and a retired one
// of the store's, an orphan of its exact shape, and rooms it must never
// delete.
type sweepWorld struct {
	live, retired, orphan string
	never                 map[string]string // name -> what it is
}

// newSweepWorld gives f's store prefix and builds the world in its store
// and in its scripted LiveKit. others are rooms of other shapes, by what
// they are.
func newSweepWorld(t *testing.T, f *presenceFixture, prefix string, others map[string]string) sweepWorld {
	t.Helper()
	ctx := context.Background()
	if err := f.srv.store.SetVoiceRoomPrefix(prefix); err != nil {
		t.Fatal(err)
	}
	old := f.holder(t, "ann", f.ops)
	if _, ok, err := f.srv.store.RotateVoiceRoom(ctx, old.ID, store.VoiceRotateMemberRemoved); err != nil || !ok {
		t.Fatalf("rotate: %v %v", ok, err)
	}
	w := sweepWorld{live: f.room(t, f.ops), retired: old.RoomName, orphan: roomOf(prefix, 'a'), never: others}
	for _, name := range []string{w.live, w.retired, w.orphan} {
		f.lk.setRoom(name)
	}
	for name := range others {
		f.lk.setRoom(name)
	}
	return w
}

// label names room in a call log by what it is in w.
func (w sweepWorld) label(room string) string {
	switch room {
	case "":
		return ""
	case w.live:
		return "live"
	case w.retired:
		return "retired"
	case w.orphan:
		return "orphan"
	}
	if what, ok := w.never[room]; ok {
		return what
	}
	return "unknown room"
}

// sortedLog is f's LiveKit call log as "method room" lines, sorted: the
// sweep deletes in parallel, so only the set of calls is fixed.
func sortedLog(f *presenceFixture, w sweepWorld) []string {
	var out []string
	for _, c := range f.lk.calls() {
		out = append(out, strings.TrimSpace(c.method+" "+w.label(c.room)))
	}
	slices.Sort(out)
	return out
}

// TestVoiceSweepSingleModeUnchanged: without a host's room feed the sweep's
// LiveKit calls are exactly today's: one ListRooms, then the deletion of the
// retired room and of the orphan of this instance's exact shape, and of
// nothing else. Config.Host set without a feed is the same as nil.
func TestVoiceSweepSingleModeUnchanged(t *testing.T) {
	others := map[string]string{
		roomOf("beta-", 'a'):    "another instance's room",
		roomOf("alpha-2-", 'a'): "a nested prefix's room",
	}
	want := []string{"DeleteRoom orphan", "DeleteRoom retired", "ListRooms"}
	for _, tc := range []struct {
		name string
		host func() *HostServices
	}{
		{"Config.Host nil", func() *HostServices { return nil }},
		{"a host without a room feed", func() *HostServices { return NewHostServices().ForCell("cella") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired, host: tc.host()})
			w := newSweepWorld(t, f, "alpha-", others)
			f.sweep(t)
			if got := sortedLog(f, w); !slices.Equal(got, want) {
				t.Errorf("LiveKit calls = %q, want %q", got, want)
			}
			for name, what := range others {
				if !f.lk.has(name) {
					t.Errorf("%s was deleted", what)
				}
			}
		})
	}
}

// TestVoiceSweepFromHostFeed: under a host's feed the sweep never calls
// ListRooms itself; it asks the feed, as its own community, and works over
// the feed's listing. The retired room is deleted whether or not the gate is
// open; the orphan only while it is; and a room of another shape that the
// feed hands it all the same (a cell's, a nested prefix's, a legacy one) is
// never deleted. A feed that fails is LiveKit failing: nothing is deleted
// and voice is unavailable.
func TestVoiceSweepFromHostFeed(t *testing.T) {
	const prefix = "conch-cella-"
	others := map[string]string{
		roomOf("conch-cellb-", 'a'):   "another cell's room",
		roomOf("conch-cella-2-", 'a'): "a nested prefix's room",
		roomOf("conch-", 'a'):         "a legacy-shaped room",
	}
	for _, tc := range []struct {
		name    string
		may     bool
		err     error
		deleted []string
	}{
		{"gate open", true, nil, []string{"DeleteRoom orphan", "DeleteRoom retired"}},
		{"gate shut", false, nil, []string{"DeleteRoom retired"}},
		{"feed fails", true, errors.New("livekit: unavailable"), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			feed := &fakeRoomFeed{may: tc.may, err: tc.err}
			host := NewHostServices()
			host.SetRoomFeed(feed)
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired, host: host.ForCell("cella")})
			w := newSweepWorld(t, f, prefix, others)
			for _, name := range []string{w.live, w.retired, w.orphan} {
				feed.rooms = append(feed.rooms, livekit.Room{Name: name})
			}
			for name := range others {
				feed.rooms = append(feed.rooms, livekit.Room{Name: name})
			}
			f.sweep(t)
			if got := sortedLog(f, w); !slices.Equal(got, tc.deleted) {
				t.Errorf("LiveKit calls = %q, want %q (no ListRooms of its own)", got, tc.deleted)
			}
			if got := feed.askedBy(); !slices.Equal(got, []string{"cella"}) {
				t.Errorf("feed asked by %q, want once by cella", got)
			}
			for name, what := range others {
				if !f.lk.has(name) {
					t.Errorf("%s was deleted", what)
				}
			}
			wantHealth := schema.HealthVoiceOK
			if tc.err != nil {
				wantHealth = schema.HealthVoiceUnavailable
			}
			if got := f.srv.voice.health(); got != wantHealth {
				t.Errorf("voice health = %s, want %s", got, wantHealth)
			}
		})
	}
}
