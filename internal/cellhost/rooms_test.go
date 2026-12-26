package cellhost

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

// The shared room poller and its sweep gate (issue #3288), with a fake
// LiveKit shared by every cell. No real LiveKit is needed.

// fakeLK is LiveKit's room service as one host's cells share it: rooms and
// who is in them, and every call it was asked, in order.
type fakeLK struct {
	*httptest.Server
	mu    sync.Mutex
	rooms map[string][]string // room -> identities
	log   []lkCall
}

// lkCall is one request the fake received.
type lkCall struct{ method, room, identity string }

func newFakeLK(t *testing.T) *fakeLK {
	t.Helper()
	f := &fakeLK{rooms: map[string][]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLK) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var req struct {
		Name     string `json:"name"`
		Room     string `json:"room"`
		Identity string `json:"identity"`
	}
	_ = json.Unmarshal(raw, &req)
	method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	room := req.Room
	if method == "CreateRoom" {
		room = req.Name
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, lkCall{method, room, req.Identity})
	notFound := map[string]any{"code": "not_found", "msg": "does not exist"}
	switch method {
	case "ListRooms":
		rooms := []map[string]any{}
		for name := range f.rooms {
			rooms = append(rooms, map[string]any{"name": name})
		}
		writeLK(w, http.StatusOK, map[string]any{"rooms": rooms})
	case "CreateRoom":
		if _, ok := f.rooms[room]; !ok {
			f.rooms[room] = nil
		}
		writeLK(w, http.StatusOK, map[string]any{"name": room})
	case "ListParticipants":
		parts := []map[string]any{}
		for _, id := range f.rooms[room] {
			parts = append(parts, map[string]any{
				"identity": id, "joined_at_ms": "1000",
				"permission": map[string]any{"can_subscribe": true, "can_publish": true, "can_publish_sources": []string{"MICROPHONE"}},
			})
		}
		writeLK(w, http.StatusOK, map[string]any{"participants": parts})
	case "RemoveParticipant":
		ids := f.rooms[room]
		if !slices.Contains(ids, req.Identity) {
			writeLK(w, http.StatusNotFound, notFound)
			return
		}
		f.rooms[room] = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return id == req.Identity })
		writeLK(w, http.StatusOK, map[string]any{})
	case "DeleteRoom":
		if _, ok := f.rooms[room]; !ok {
			writeLK(w, http.StatusNotFound, notFound)
			return
		}
		delete(f.rooms, room)
		writeLK(w, http.StatusOK, map[string]any{})
	default:
		writeLK(w, http.StatusOK, map[string]any{"identity": req.Identity})
	}
}

func writeLK(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeLK) setRoom(name string, identities ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rooms[name] = identities
}

func (f *fakeLK) has(name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.rooms[name]
	return ok
}

func (f *fakeLK) in(room, identity string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.rooms[room], identity)
}

// calls is the log's calls of method, by room.
func (f *fakeLK) calls(method string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.log {
		if c.method == method {
			out = append(out, c.room)
		}
	}
	return out
}

// voiceLK is the LiveKit settings of a cell on f.
func voiceLK(t *testing.T, f *fakeLK) livekit.Config {
	t.Helper()
	lk, err := livekit.ParseConfig("ws://voice.test:7880", f.URL, "devkey-not-real", "voice-secret-not-real-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	return lk
}

// roomName is a room of prefix's exact shape, every random character c.
func roomName(prefix string, c byte) string { return prefix + strings.Repeat(string(c), 26) }

// prefixOf is cell id's room prefix.
func prefixOf(t *testing.T, id CellID) string {
	t.Helper()
	p, err := store.CellVoiceRoomPrefix(string(id))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// voiceCell is a seeded cell whose general channel has its voice room,
// named under the cell's prefix as the host names it.
type voiceCell struct {
	seededCell
	id   CellID
	room string
}

// seedVoiceCell seeds s's cell, gives general its voice room, and puts the
// room in f with identities in it.
func seedVoiceCell(t *testing.T, f *fakeLK, s seed, id CellID, identities ...string) voiceCell {
	t.Helper()
	c := seedCell(t, s)
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(c.dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	if err := st.SetVoiceRoomPrefix(prefixOf(t, id)); err != nil {
		t.Fatal(err)
	}
	room, err := st.ChannelVoiceRoom(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.setRoom(room.RoomName, identities...)
	return voiceCell{seededCell: c, id: id, room: room.RoomName}
}

// specFor is v's spec, with voice on f.
func specFor(t *testing.T, f *fakeLK, v voiceCell) CellSpec {
	t.Helper()
	spec := CellSpec{ID: v.id, Slug: v.slug, Dir: v.dir, Config: cellConfig()}
	spec.Config.LiveKit = voiceLK(t, f)
	return spec
}

// waitLong is waitFor with the 2 minutes a cell's first sweep and pass may
// take under -race on a loaded machine. It waits on the event, polling.
func waitLong(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// frozen is a host clock that does not move, so a listing stays fresh and
// only an explicit poll lists again.
func frozen() time.Time { return time.Date(2026, 12, 25, 6, 0, 0, 0, time.UTC) }

// waitPolled waits until each room has been asked for its participants: the
// cell that holds it has run its first sweep (which marks the room) and a
// pass.
func waitPolled(t *testing.T, f *fakeLK, rooms ...string) {
	t.Helper()
	for _, room := range rooms {
		waitLong(t, "a cell polls its room", func() bool { return slices.Contains(f.calls("ListParticipants"), room) })
	}
}

var voiceSeeds = []seed{
	{slug: "alpha", person: "ann", message: "alpha's first message"},
	{slug: "bravo", person: "ben", message: "bravo's first message"},
	{slug: "charlie", person: "cat", message: "charlie's first message"},
}

// TestHostRoomPollAndSweepGate: a host of three cells on one LiveKit
// holding each cell's room, a legacy-shaped room and a room of a prefix no
// cell has. One ListRooms serves every cell's sweep; each cell is fed only
// its own room; the orphan-sweep gate is shut while any cell is not active
// and open once all are; and no poll deletes anything.
func TestHostRoomPollAndSweepGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		// shut takes charlie out of active, before (true) or after the
		// host runs; open brings it back.
		shut func(t *testing.T, spec *CellSpec, k *hooks) (after func(*testHost), open func(*testHost))
	}{
		{"quarantined", func(t *testing.T, spec *CellSpec, _ *hooks) (func(*testHost), func(*testHost)) {
			hidden := spec.Dir + ".hidden"
			if err := os.Rename(spec.Dir, hidden); err != nil {
				t.Fatal(err)
			}
			return func(h *testHost) {
					if got := h.state(t, spec.ID).State; got != StateQuarantined {
						t.Fatalf("charlie is %s, want quarantined", got)
					}
				}, func(h *testHost) {
					if err := os.Rename(hidden, spec.Dir); err != nil {
						t.Fatal(err)
					}
					if err := h.Start(context.Background(), spec.ID); err != nil {
						t.Fatal(err)
					}
				}
		}},
		{"stopped", func(t *testing.T, spec *CellSpec, _ *hooks) (func(*testHost), func(*testHost)) {
			return func(h *testHost) {
					if err := h.Stop(context.Background(), spec.ID); err != nil {
						t.Fatal(err)
					}
				}, func(h *testHost) {
					if err := h.Start(context.Background(), spec.ID); err != nil {
						t.Fatal(err)
					}
				}
		}},
		{"loading", func(t *testing.T, spec *CellSpec, k *hooks) (func(*testHost), func(*testHost)) {
			release := make(chan struct{})
			var once sync.Once
			id := spec.ID
			k.at = func(p point, cid CellID, _ *store.Store) error {
				if p == pointRunReady && cid == id {
					<-release
				}
				return nil
			}
			return func(h *testHost) {
					waitLong(t, "charlie is loading", func() bool { return h.state(t, id).State == StateLoading })
				}, func(h *testHost) {
					once.Do(func() { close(release) })
				}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeLK(t)
			var cells []voiceCell
			var specs []CellSpec
			for _, s := range voiceSeeds {
				v := seedVoiceCell(t, f, s, idOf(s.slug))
				cells = append(cells, v)
				specs = append(specs, specFor(t, f, v))
			}
			legacy := roomName(store.DefaultVoiceRoomPrefix, 'a')
			unknown := roomName("conch-gone-", 'a')
			f.setRoom(legacy)
			f.setRoom(unknown)

			var k hooks
			after, open := tc.shut(t, &specs[2], &k)
			var h *testHost
			if k.at != nil {
				// The loading row: Run's settle wait would wait for
				// charlie, so the host is run without it.
				hh, logs := newHost(t, specs, Options{Now: frozen}, k)
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- hh.Run(ctx) }()
				t.Cleanup(func() {
					open(nil)
					cancel()
					<-done
				})
				h = &testHost{Host: hh, logs: logs}
				waitLong(t, "alpha and bravo are active", func() bool {
					return h.state(t, cells[0].id).State == StateActive && h.state(t, cells[1].id).State == StateActive
				})
			} else {
				h = runHost(t, specs, Options{Now: frozen})
			}
			waitPolled(t, f, cells[0].room, cells[1].room)
			if tc.name == "stopped" {
				waitPolled(t, f, cells[2].room)
			}
			// Every cell's first sweep shared one listing.
			if got := len(f.calls("ListRooms")); got != 1 {
				t.Errorf("ListRooms calls = %d for every cell's first sweep, want 1", got)
			}
			after(h)

			// Each cell is fed only its own room, from the same listing.
			ctx := context.Background()
			for _, v := range cells {
				rooms, err := h.rooms.Rooms(ctx, string(v.id))
				if err != nil {
					t.Fatal(err)
				}
				if len(rooms) != 1 || rooms[0].Name != v.room {
					t.Errorf("%s is fed %v, want its own room alone", v.slug, rooms)
				}
			}
			if _, err := h.rooms.Rooms(ctx, "c-unknown"); err == nil {
				t.Error("an unknown cell was fed rooms")
			}
			if got := len(f.calls("ListRooms")); got != 1 {
				t.Errorf("ListRooms calls = %d after feeding every cell, want still 1", got)
			}

			// Charlie is not active: the gate of every orphan sweep is shut.
			if h.rooms.MaySweep() {
				t.Error("MaySweep with charlie not active")
			}
			if err := h.rooms.poll(ctx); err != nil {
				t.Errorf("poll with charlie %s: %v", tc.name, err)
			}

			open(h)
			waitLong(t, "charlie is active", func() bool { return h.state(t, cells[2].id).State == StateActive })
			waitPolled(t, f, cells[2].room)
			if !h.rooms.MaySweep() {
				t.Error("MaySweep is false with every cell active")
			}
			for range 3 {
				if err := h.rooms.poll(ctx); err != nil {
					t.Errorf("poll with every cell active: %v", err)
				}
			}
			// The host deletes nothing itself: not the unknown-prefix room
			// (it may be another server's), not the legacy one.
			if got := f.calls("DeleteRoom"); len(got) != 0 {
				t.Errorf("DeleteRoom calls = %q, want none", got)
			}
			for _, room := range []string{cells[0].room, cells[1].room, cells[2].room, legacy, unknown} {
				if !f.has(room) {
					t.Errorf("room %s was deleted", room)
				}
			}
		})
	}
}

// TestHostRoomFeedNestedPrefixes: cells whose prefixes share a leading
// substring (conch-ab- and conch-abc-) never see each other's rooms, and
// with both active no sweep deletes either's.
func TestHostRoomFeedNestedPrefixes(t *testing.T) {
	f := newFakeLK(t)
	ab := seedVoiceCell(t, f, voiceSeeds[0], "ab")
	abc := seedVoiceCell(t, f, voiceSeeds[1], "abc")
	if !strings.HasPrefix(ab.room, "conch-ab-") || !strings.HasPrefix(abc.room, "conch-abc-") {
		t.Fatalf("rooms %s and %s are not under their cells' prefixes", ab.room, abc.room)
	}
	h := runHost(t, []CellSpec{specFor(t, f, ab), specFor(t, f, abc)}, Options{Now: frozen})
	waitPolled(t, f, ab.room, abc.room)
	ctx := context.Background()
	for _, tt := range []struct {
		cell voiceCell
		want string
	}{{ab, ab.room}, {abc, abc.room}} {
		rooms, err := h.rooms.Rooms(ctx, string(tt.cell.id))
		if err != nil {
			t.Fatal(err)
		}
		if len(rooms) != 1 || rooms[0].Name != tt.want {
			t.Errorf("%s is fed %v, want %s alone", tt.cell.id, rooms, tt.want)
		}
	}
	if err := h.rooms.poll(ctx); err != nil {
		t.Errorf("poll: %v", err)
	}
	if got := f.calls("DeleteRoom"); len(got) != 0 {
		t.Errorf("DeleteRoom calls = %q, want none", got)
	}
}

// TestHostRoomSweepCrash: a host that dies between a poll's listing and any
// sweep's deletion leaves nothing to undo. A host started again over the
// same cells and LiveKit deletes no room of a known cell, nor the
// unknown-prefix room, and its polls converge with nothing deleted.
func TestHostRoomSweepCrash(t *testing.T) {
	f := newFakeLK(t)
	var cells []voiceCell
	var specs []CellSpec
	for _, s := range voiceSeeds[:2] {
		v := seedVoiceCell(t, f, s, idOf(s.slug))
		cells = append(cells, v)
		specs = append(specs, specFor(t, f, v))
	}
	unknown := roomName("conch-gone-", 'b')
	f.setRoom(unknown)
	ctx := context.Background()

	first := runHost(t, specs, Options{Now: frozen})
	waitPolled(t, f, cells[0].room, cells[1].room)
	if err := first.rooms.poll(ctx); err != nil {
		t.Fatal(err)
	}
	first.stop() // gone after its listing, before anything else

	// Counted before the restart: its cells poll their rooms as they open,
	// which may be before runHost returns.
	before := len(f.calls("ListParticipants"))
	second := runHost(t, specs, Options{Now: frozen})
	waitLong(t, "the restarted cells poll their rooms", func() bool {
		n := 0
		for _, room := range f.calls("ListParticipants")[before:] {
			if room == cells[0].room || room == cells[1].room {
				n++
			}
		}
		return n >= 2
	})
	for range 2 {
		if err := second.rooms.poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.calls("DeleteRoom"); len(got) != 0 {
		t.Errorf("DeleteRoom calls = %q across the crash and restart, want none", got)
	}
	for _, room := range []string{cells[0].room, cells[1].room, unknown} {
		if !f.has(room) {
			t.Errorf("room %s was deleted", room)
		}
	}
}

// TestHostRoomLegacyRooms: the default community's cell (LegacyRooms) is
// also fed the rooms of the exact legacy shape, so its first sweep deletes
// its retired legacy room from its rows; its live legacy room stays, and so
// does a legacy-shaped room its store does not hold (a single-mode server's).
// No other cell is fed a legacy room.
func TestHostRoomLegacyRooms(t *testing.T) {
	f := newFakeLK(t)
	alpha := seedCell(t, voiceSeeds[0])
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(alpha.dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	old, err := st.ChannelVoiceRoom(ctx, 1) // the legacy prefix: the store's default
	if err != nil {
		t.Fatal(err)
	}
	live, _, err := st.RotateVoiceRoom(ctx, old.ID, store.VoiceRotateChannelArchived)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	foreign := roomName(store.DefaultVoiceRoomPrefix, 'a')
	for _, name := range []string{old.RoomName, live.RoomName, foreign} {
		if !store.IsVoiceRoomName(store.DefaultVoiceRoomPrefix, name) {
			t.Fatalf("%s is not legacy-shaped", name)
		}
		f.setRoom(name)
	}
	bravo := seedVoiceCell(t, f, voiceSeeds[1], idOf("bravo"))
	aspec := specOf(alpha.slug, alpha.dir)
	aspec.Config.LiveKit = voiceLK(t, f)
	aspec.LegacyRooms = true
	h := runHost(t, []CellSpec{aspec, specFor(t, f, bravo)}, Options{Now: frozen})

	waitLong(t, "alpha deletes its retired legacy room", func() bool { return !f.has(old.RoomName) })
	waitPolled(t, f, live.RoomName, bravo.room)
	if got := f.calls("DeleteRoom"); !slices.Equal(got, []string{old.RoomName}) {
		t.Errorf("DeleteRoom calls = %q, want alpha's retired legacy room alone", got)
	}
	for _, room := range []string{live.RoomName, foreign} {
		if !f.has(room) {
			t.Errorf("legacy room %s was deleted", room)
		}
	}
	for _, tt := range []struct {
		id   CellID
		want []string
	}{
		{aspec.ID, []string{live.RoomName, foreign}},
		{bravo.id, []string{bravo.room}},
	} {
		rooms, err := h.rooms.Rooms(ctx, string(tt.id))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rooms {
			got = append(got, r.Name)
		}
		slices.Sort(got)
		want := slices.Sorted(slices.Values(tt.want))
		// The shared listing may predate the deletion: compare what is left.
		got = slices.DeleteFunc(got, func(n string) bool { return n == old.RoomName })
		if !slices.Equal(got, want) {
			t.Errorf("%s is fed %q, want %q", tt.id, got, want)
		}
	}
}

// TestHostRoomKickOwnCellOnly: a room-kick by bravo's operator acts on
// bravo's rooms alone (I-12, P2 form). Principal 1 is in general's room in
// both cells, as p1 on the one LiveKit; bravo's kick of 1 removes p1 from
// bravo's room and asks nothing of alpha's.
func TestHostRoomKickOwnCellOnly(t *testing.T) {
	f := newFakeLK(t)
	alpha := seedVoiceCell(t, f, voiceSeeds[0], idOf("alpha"), "p1")
	bravo := seedVoiceCell(t, f, voiceSeeds[1], idOf("bravo"), "p1")
	h := runHost(t, []CellSpec{specFor(t, f, alpha), specFor(t, f, bravo)}, Options{Now: frozen})
	waitPolled(t, f, alpha.room, bravo.room)

	got := h.call(t, "DELETE", "/c/bravo/v1/channels/general/voice/participants/1", bravo.token, nil)
	if got.status != http.StatusNoContent {
		t.Fatalf("kick = %d %s, want 204", got.status, got.body)
	}
	if f.in(bravo.room, "p1") {
		t.Error("p1 is still in bravo's room")
	}
	if !f.in(alpha.room, "p1") {
		t.Error("bravo's kick removed p1 from alpha's room")
	}
	for _, room := range f.calls("RemoveParticipant") {
		if room != bravo.room {
			t.Errorf("RemoveParticipant asked of room %s, not bravo's", room)
		}
	}
	if got := f.calls("DeleteRoom"); len(got) != 0 {
		t.Errorf("DeleteRoom calls = %q, want none", got)
	}
}

// TestNewRoomPollerRefuses: a host with voice refuses cells on two
// LiveKits, and a cell id that makes no valid room prefix.
func TestNewRoomPollerRefuses(t *testing.T) {
	f, g := newFakeLK(t), newFakeLK(t)
	dir := t.TempDir()
	for _, tc := range []struct {
		name  string
		specs []CellSpec
		want  string
	}{
		{"two LiveKits", []CellSpec{
			{ID: "x", Slug: "a", Dir: filepath.Join(dir, "a"), Config: cellConfigLK(t, f)},
			{ID: "y", Slug: "b", Dir: filepath.Join(dir, "b"), Config: cellConfigLK(t, g)},
		}, "different LiveKits"},
		{"two cells claim the legacy rooms", []CellSpec{
			{ID: "x", Slug: "a", Dir: filepath.Join(dir, "a"), Config: cellConfigLK(t, f), LegacyRooms: true},
			{ID: "y", Slug: "b", Dir: filepath.Join(dir, "b"), Config: cellConfigLK(t, f), LegacyRooms: true},
		}, "legacy rooms"},
		{"an id that makes no prefix", []CellSpec{
			{ID: "X", Slug: "a", Dir: filepath.Join(dir, "a"), Config: cellConfigLK(t, f)},
		}, "room prefix"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.specs, Options{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("New = %v, want an error about %q", err, tc.want)
			}
		})
	}
}

func cellConfigLK(t *testing.T, f *fakeLK) (c server.Config) {
	t.Helper()
	c = cellConfig()
	c.LiveKit = voiceLK(t, f)
	return c
}

// TestHostNamesRoomsUnderCellPrefix: a room a cell creates through the host
// is named under that cell's own prefix, conch-<opaque id>-, never the
// slug's and never the legacy shape, so no peer's sweep can take it for its
// own.
func TestHostNamesRoomsUnderCellPrefix(t *testing.T) {
	f := newFakeLK(t)
	var specs []CellSpec
	var cells []seededCell
	for _, s := range voiceSeeds[:2] {
		c := seedCell(t, s)
		cells = append(cells, c)
		spec := specOf(s.slug, c.dir)
		spec.Config.LiveKit = voiceLK(t, f)
		specs = append(specs, spec)
	}
	h := runHost(t, specs, Options{Now: frozen})
	for i, c := range cells {
		t.Run(c.slug, func(t *testing.T) {
			got := h.call(t, "POST", "/c/"+c.slug+"/v1/channels/general/voice/session", c.token, strings.NewReader("{}"))
			if got.status != http.StatusOK {
				t.Fatalf("voice session = %d %s, want 200", got.status, got.body)
			}
			created := f.calls("CreateRoom")
			if len(created) != i+1 {
				t.Fatalf("CreateRoom calls = %q, want one more", created)
			}
			room := created[i]
			if !store.IsVoiceRoomName(prefixOf(t, specs[i].ID), room) {
				t.Errorf("%s named its room %q, not under %s", c.slug, room, prefixOf(t, specs[i].ID))
			}
		})
	}
}

// TestHostRoomForeignRoomsKept: a LiveKit shared with a single-mode conchd
// whose prefix is conch-staging- and with another cell host (whose cell is
// conch-<other id>-) holds rooms of both. However many polls run, with every
// cell active, neither is deleted, and no cell is fed either (#3288's
// security review: the host deletes no room outside its cells' prefixes).
func TestHostRoomForeignRoomsKept(t *testing.T) {
	f := newFakeLK(t)
	var cells []voiceCell
	var specs []CellSpec
	for _, s := range voiceSeeds[:2] {
		v := seedVoiceCell(t, f, s, idOf(s.slug))
		cells = append(cells, v)
		specs = append(specs, specFor(t, f, v))
	}
	foreign := map[string]string{
		roomName("conch-staging-", 'a'):   "a single-mode server's room",
		roomName("conch-c-0ther1d-", 'a'): "another host's cell's room",
	}
	for name := range foreign {
		f.setRoom(name, "p1")
	}
	h := runHost(t, specs, Options{Now: frozen})
	waitPolled(t, f, cells[0].room, cells[1].room)
	ctx := context.Background()
	for range 3 {
		if err := h.rooms.poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for name, what := range foreign {
		if !f.has(name) || slices.Contains(f.calls("DeleteRoom"), name) {
			t.Errorf("%s was deleted", what)
		}
		if slices.Contains(f.calls("ListParticipants"), name) {
			t.Errorf("a cell polled %s", what)
		}
	}
	for _, v := range cells {
		rooms, err := h.rooms.Rooms(ctx, string(v.id))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rooms {
			if what, ok := foreign[r.Name]; ok {
				t.Errorf("%s is fed %s", v.slug, what)
			}
		}
	}
}
