package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func yes() bool { return true }

// settings writes the temporary-room settings as the owner of the server.
func (f *roomFixture) settings(req schema.PutTemporaryRoomSettingsRequestV1) TemporaryRoomSettingsChange {
	f.t.Helper()
	got, err := f.s.PutTemporaryRoomSettings(f.ctx, principalActor(f.op.ID), f.op.ID, req, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	return got
}

// closings is each temporary_room_closed row of the trail, oldest first.
func (f *roomFixture) closings() []string {
	f.t.Helper()
	var out []string
	for _, e := range f.audit() {
		if e.Action == schema.AuditActionTemporaryRoomClosed {
			out = append(out, e.Actor+" "+e.Subject+" "+e.Detail)
		}
	}
	return out
}

// voiceRoom gives room a live voice room that p holds a token for.
func (f *roomFixture) voiceRoom(room Channel, p Principal) VoiceRoom {
	f.t.Helper()
	vr, err := f.s.ChannelVoiceRoom(f.ctx, room.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	cred, _, err := f.s.CreateCredential(f.ctx, "system", p.ID, "test", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.must(nil, f.s.RecordVoiceHolder(f.ctx, vr.ID, p.ID, cred.ID))
	return vr
}

// TestCloseTemporaryRoom: what a close leaves behind, whoever asked for it.
func TestCloseTemporaryRoom(t *testing.T) {
	for _, tt := range []struct {
		name   string
		close  func(f *roomFixture, room Channel) (ClosedTemporaryRoom, bool, error)
		actor  func(f *roomFixture) string
		reason schema.TemporaryRoomCloseReason
	}{
		{"its owner ends it", func(f *roomFixture, room Channel) (ClosedTemporaryRoom, bool, error) {
			return f.s.EndTemporaryRoom(f.ctx, principalActor(f.alice.ID), f.alice.ID, room.ID, f.now)
		}, func(f *roomFixture) string { return principalActor(f.alice.ID) }, schema.TemporaryRoomCloseEnded},
		{"a manager of its lobby ends it", func(f *roomFixture, room Channel) (ClosedTemporaryRoom, bool, error) {
			return f.s.EndTemporaryRoom(f.ctx, principalActor(f.mgr.ID), f.mgr.ID, room.ID, f.now)
		}, func(f *roomFixture) string { return principalActor(f.mgr.ID) }, schema.TemporaryRoomCloseEnded},
		{"it is empty", func(f *roomFixture, room Channel) (ClosedTemporaryRoom, bool, error) {
			return f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseEmpty, time.Now().Add(time.Hour), f.now, yes)
		}, func(*roomFixture) string { return "system" }, schema.TemporaryRoomCloseEmpty},
		{"it is left over from before a restart", func(f *roomFixture, room Channel) (ClosedTemporaryRoom, bool, error) {
			return f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseReconciled, time.Time{}, f.now, yes)
		}, func(*roomFixture) string { return "system" }, schema.TemporaryRoomCloseReconciled},
		{"the feature is switched off", func(f *roomFixture, _ Channel) (ClosedTemporaryRoom, bool, error) {
			no := false
			got, err := f.s.PutTemporaryRoomSettings(f.ctx, principalActor(f.op.ID), f.op.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &no}, f.now)
			if err != nil || len(got.Closed) != 1 {
				return ClosedTemporaryRoom{}, false, fmt.Errorf("closed %d rooms: %w", len(got.Closed), err)
			}
			return got.Closed[0], true, nil
		}, func(f *roomFixture) string { return principalActor(f.op.ID) }, schema.TemporaryRoomCloseFeatureOff},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den", f.bob)
			vr := f.voiceRoom(room, f.bob)
			f.must(f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, "hello"))
			messages, before := countRows(t, f.s, "messages"), countRows(t, f.s, "audit_events")

			closed, ok, err := tt.close(f, room)
			if err != nil || !ok {
				t.Fatalf("close = %t, %v", ok, err)
			}
			if closed.ChannelID != room.ID || !slices.Equal(closed.Members, []int64{f.alice.ID, f.bob.ID}) ||
				len(closed.VoiceRooms) != 1 || closed.VoiceRooms[0].ID != vr.ID || closed.VoiceRooms[0].RetiredAt.IsZero() {
				t.Errorf("closed = %+v, want room %d, alice and bob, and its voice room retired", closed, room.ID)
			}
			got := f.mustChannel(room.ID)
			if !got.Archived() || !got.ArchivedAt.Equal(f.now.Truncate(time.Second)) || got.RoomOwnerID != 0 || !got.Temporary || got.LobbyID != f.lobby.ID {
				t.Errorf("the closed room = %+v", got)
			}
			for what, n := range map[string]int{
				"memberships":      f.count("SELECT COUNT(*) FROM channel_members WHERE channel_id = ?", room.ID),
				"live voice rooms": f.count("SELECT COUNT(*) FROM voice_rooms WHERE channel_id = ? AND retired_at IS NULL", room.ID),
				"token holders":    f.count("SELECT COUNT(*) FROM voice_room_holders WHERE room_id = ?", vr.ID),
			} {
				if n != 0 {
					t.Errorf("%d %s left", n, what)
				}
			}
			if n := countRows(t, f.s, "messages"); n != messages {
				t.Errorf("messages = %d, want the %d there were", n, messages)
			}
			actor := tt.actor(f)
			want := []string{
				fmt.Sprintf("%s member_removed principal:%d", actor, f.alice.ID),
				fmt.Sprintf("%s member_removed principal:%d", actor, f.bob.ID),
				fmt.Sprintf("%s temporary_room_closed reason=%s lobby=%d members=2", actor, tt.reason, f.lobby.ID),
			}
			audit := f.auditOf(room.ID, before)
			if len(audit) != 3 || audit[2] != want[2] || !strings.HasPrefix(audit[0], actor+" member_removed ") || !strings.HasPrefix(audit[1], actor+" member_removed ") {
				t.Errorf("audit = %q, want like %q", audit, want)
			}

			// Nobody has standing in it, whoever they were in it.
			if _, err := f.s.ChannelVoiceRoom(f.ctx, room.ID); !errors.Is(err, ErrChannelArchived) {
				t.Errorf("a voice room for a closed room = %v, want ErrChannelArchived", err)
			}
			if _, err := f.s.AddChannelMember(f.ctx, "system", room.ID, f.bob.ID, 0); !errors.Is(err, ErrChannelArchived) {
				t.Errorf("join a closed room = %v, want ErrChannelArchived", err)
			}

			// Asked again, by any trigger, nothing is written.
			rows := countRows(t, f.s, "audit_events")
			for name, again := range map[string]func() (ClosedTemporaryRoom, bool, error){
				"end": func() (ClosedTemporaryRoom, bool, error) {
					return f.s.EndTemporaryRoom(f.ctx, "system", f.alice.ID, room.ID, f.now)
				},
				"empty": func() (ClosedTemporaryRoom, bool, error) {
					return f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseEmpty, f.now, f.now, yes)
				},
			} {
				if got, ok, err := again(); err != nil || ok || !reflect.DeepEqual(got, ClosedTemporaryRoom{}) {
					t.Errorf("%s on a closed room = %+v, %t, %v; want nothing done", name, got, ok, err)
				}
			}
			if n := countRows(t, f.s, "audit_events"); n != rows {
				t.Errorf("closing a closed room wrote %d audit rows", n-rows)
			}
		})
	}
}

// TestEndTemporaryRoomStanding: who may end a room.
func TestEndTemporaryRoomStanding(t *testing.T) {
	for _, tt := range []struct {
		name string
		who  func(f *roomFixture) int64
		id   func(f *roomFixture, room Channel) int64
		want error
	}{
		{name: "the owner", who: func(f *roomFixture) int64 { return f.alice.ID }},
		{name: "a lobby manager", who: func(f *roomFixture) int64 { return f.mgr.ID }},
		{name: "a holder of manage_channels", who: func(f *roomFixture) int64 { return f.opr.ID }},
		{name: "a member of the room", who: func(f *roomFixture) int64 { return f.bob.ID }, want: ErrManagerRefused},
		{name: "somebody else", who: func(f *roomFixture) int64 {
			p, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, "carol")
			f.must(p, err)
			return p.ID
		}, want: ErrManagerRefused},
		{name: "an ordinary channel", who: func(f *roomFixture) int64 { return f.op.ID }, id: func(f *roomFixture, _ Channel) int64 { return f.lobby.ID }, want: ErrNotFound},
		{name: "no channel", who: func(f *roomFixture) int64 { return f.op.ID }, id: func(*roomFixture, Channel) int64 { return 99999 }, want: ErrNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den", f.bob)
			id := room.ID
			if tt.id != nil {
				id = tt.id(f, room)
			}
			who := tt.who(f)
			before := countRows(t, f.s, "audit_events")
			_, ok, err := f.s.EndTemporaryRoom(f.ctx, principalActor(who), who, id, f.now)
			if !errors.Is(err, tt.want) || ok != (tt.want == nil) {
				t.Fatalf("end = %t, %v; want %v", ok, err, tt.want)
			}
			if tt.want != nil && (countRows(t, f.s, "audit_events") != before || f.mustChannel(room.ID).Archived()) {
				t.Error("a refused end wrote something")
			}
		})
	}
}

// TestCloseEmptyTemporaryRoomInUse: a person who joined since the room was
// seen empty keeps it, as does the caller's own memory of an arrival; an
// agent does not.
func TestCloseEmptyTemporaryRoomInUse(t *testing.T) {
	for _, tt := range []struct {
		name  string
		kind  PrincipalKind
		since time.Duration // against the join
		still bool
		want  error
	}{
		{"a person joined after", PrincipalHuman, -time.Second, true, ErrTemporaryRoomInUse},
		{"a person joined before", PrincipalHuman, time.Second, true, nil},
		{"an agent joined after", PrincipalAgent, -time.Second, true, nil},
		{"somebody is arriving", PrincipalHuman, time.Second, false, ErrTemporaryRoomInUse},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den")
			f.exec("UPDATE channel_members SET created_at = 1 WHERE channel_id = ?", room.ID)
			p, err := f.s.CreatePrincipal(f.ctx, tt.kind, "newcomer")
			f.must(p, err)
			joined := f.now
			f.exec("INSERT INTO channel_members (channel_id, principal_id, created_at) VALUES (?, ?, ?)", room.ID, p.ID, joined.UnixMilli())
			before := countRows(t, f.s, "audit_events")
			_, ok, err := f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseEmpty, joined.Add(tt.since), f.now, func() bool { return tt.still })
			if !errors.Is(err, tt.want) || ok != (tt.want == nil) || f.mustChannel(room.ID).Archived() != (tt.want == nil) {
				t.Fatalf("close = %t, %v; want %v", ok, err, tt.want)
			}
			if tt.want != nil && countRows(t, f.s, "audit_events") != before {
				t.Error("a room that stays open was audited")
			}
		})
	}
}

// TestHoldsTemporaryRoomOpen: a room with only agents is empty; anyone else,
// and an id nobody knows, keeps it.
func TestHoldsTemporaryRoomOpen(t *testing.T) {
	f := newRoomFixture(t)
	agent, err := f.s.CreatePrincipal(f.ctx, PrincipalAgent, "helper")
	f.must(agent, err)
	agent2, err := f.s.CreatePrincipal(f.ctx, PrincipalAgent, "helper2")
	f.must(agent2, err)
	for _, tt := range []struct {
		name string
		ids  []int64
		want bool
	}{
		{"nobody", nil, false},
		{"one agent", []int64{agent.ID}, false},
		{"two agents", []int64{agent.ID, agent2.ID}, false},
		{"a person", []int64{f.alice.ID}, true},
		{"a person among agents", []int64{agent.ID, f.alice.ID, agent2.ID}, true},
		{"an unknown id", []int64{agent.ID, 99999}, true},
	} {
		if got, err := f.s.HoldsTemporaryRoomOpen(f.ctx, tt.ids); err != nil || got != tt.want {
			t.Errorf("%s: open = %t, %v; want %t", tt.name, got, err, tt.want)
		}
	}
}

// TestTemporaryRoomCloseRaces: a room is closed once in the trail, whatever
// races with the close, and nobody is left in it.
func TestTemporaryRoomCloseRaces(t *testing.T) {
	f := newRoomFixture(t)
	f.owned(f.s, 1000)
	f.storeLimit(schema.LimitTemporaryRoomCreationsPerHour, 1000)
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitTemporaryRoomsOwnedPerPerson: BoundOf(1000), schema.LimitTemporaryRoomCreationsPerHour: BoundOf(1000)})
	end := func(who Principal) func(Channel) (bool, error) {
		return func(room Channel) (bool, error) {
			_, ok, err := f.s.EndTemporaryRoom(f.ctx, principalActor(who.ID), who.ID, room.ID, f.now)
			return ok, err
		}
	}
	empty := func(since time.Time) func(Channel) (bool, error) {
		return func(room Channel) (bool, error) {
			_, ok, err := f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseEmpty, since, f.now, yes)
			return ok, err
		}
	}
	leave := func(who Principal) func(Channel) (bool, error) {
		return func(room Channel) (bool, error) {
			_, err := f.s.RemoveChannelMember(f.ctx, principalActor(who.ID), room.ID, who.ID)
			return false, err
		}
	}
	join := func(room Channel) (bool, error) {
		_, err := f.s.AddChannelMember(f.ctx, "system", room.ID, f.mgr.ID, 0)
		return false, err
	}
	for _, tt := range []struct {
		name string
		acts []func(Channel) (bool, error)
	}{
		{"two ends", []func(Channel) (bool, error){end(f.alice), end(f.op)}},
		{"an end and an empty close", []func(Channel) (bool, error){end(f.alice), empty(time.Now().Add(time.Hour))}},
		{"an end and concurrent leaves", []func(Channel) (bool, error){end(f.op), leave(f.bob), leave(f.alice)}},
		{"an end and a join", []func(Channel) (bool, error){end(f.alice), join}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for i := range 15 {
				room := f.room(f.alice, fmt.Sprintf("race %s %d", strings.ReplaceAll(tt.name, " ", ""), i), f.bob)
				var wg sync.WaitGroup
				start := make(chan struct{})
				oks, errs := make([]bool, len(tt.acts)), make([]error, len(tt.acts))
				for j, act := range tt.acts {
					wg.Go(func() { <-start; oks[j], errs[j] = act(room) })
				}
				close(start)
				wg.Wait()
				closes := 0
				for j := range oks {
					if oks[j] {
						closes++
					}
					if err := errs[j]; err != nil && !errors.Is(err, ErrChannelArchived) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNotChannelMember) {
						t.Errorf("act %d: %v", j, err)
					}
				}
				var rows int
				for _, row := range f.auditOf(room.ID, 0) {
					if strings.Contains(row, " temporary_room_closed ") {
						rows++
					}
				}
				left := f.count("SELECT COUNT(*) FROM channel_members WHERE channel_id = ?", room.ID)
				if closes != 1 || rows != 1 || left != 0 || !f.mustChannel(room.ID).Archived() {
					t.Fatalf("round %d: %d calls closed it, %d rows, %d members left, archived %t; want 1, 1, 0, true",
						i, closes, rows, left, f.mustChannel(room.ID).Archived())
				}
			}
		})
	}
}

// TestJoinRacesEmptyClose: a join and the close of an empty room, at once, end
// with one of them having won, never both: a closed room has no member, and an
// open one still has the person who joined.
func TestJoinRacesEmptyClose(t *testing.T) {
	f := newRoomFixture(t)
	f.s.SetLimitCeilings(LimitCeilings{schema.LimitTemporaryRoomsOwnedPerPerson: BoundOf(1000), schema.LimitTemporaryRoomCreationsPerHour: BoundOf(1000)})
	f.storeLimit(schema.LimitTemporaryRoomsOwnedPerPerson, 1000)
	f.storeLimit(schema.LimitTemporaryRoomCreationsPerHour, 1000)
	joins, closes := 0, 0
	for i := range 40 {
		room := f.room(f.alice, fmt.Sprintf("race %d", i))
		// Everyone who is in was in before the room emptied.
		f.exec("UPDATE channel_members SET created_at = 1 WHERE channel_id = ?", room.ID)
		since := time.Now().Add(-time.Millisecond)
		var joinErr, closeErr error
		var closed bool
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Go(func() { <-start; _, joinErr = f.s.AddChannelMember(f.ctx, "system", room.ID, f.bob.ID, 0) })
		wg.Go(func() {
			<-start
			// The join reads before it writes: later rounds let it
			// win too.
			time.Sleep(time.Duration(i) * 25 * time.Microsecond)
			_, closed, closeErr = f.s.CloseEmptyTemporaryRoom(f.ctx, room.ID, schema.TemporaryRoomCloseEmpty, since, f.now, yes)
		})
		close(start)
		wg.Wait()
		in := f.count("SELECT COUNT(*) FROM channel_members WHERE channel_id = ? AND principal_id = ?", room.ID, f.bob.ID) == 1
		open := !f.mustChannel(room.ID).Archived()
		switch {
		case closed && closeErr == nil && errors.Is(joinErr, ErrChannelArchived) && !in && !open:
			closes++
		case !closed && errors.Is(closeErr, ErrTemporaryRoomInUse) && joinErr == nil && in && open:
			joins++
			f.close(room)
		default:
			t.Fatalf("round %d: join %v, close %t %v, in %t, open %t: want exactly one of them", i, joinErr, closed, closeErr, in, open)
		}
	}
	t.Logf("the join won %d times, the close %d", joins, closes)
}

// TestFeatureOffClosesRooms: switching the feature off closes every live room
// in the transaction of the switch, or neither happens.
func TestFeatureOffClosesRooms(t *testing.T) {
	setUp := func(t *testing.T) (*roomFixture, []Channel) {
		f := newRoomFixture(t)
		return f, []Channel{f.room(f.alice, "one", f.bob), f.room(f.bob, "two"), f.room(f.mgr, "three", f.alice)}
	}
	no := false
	off := schema.PutTemporaryRoomSettingsRequestV1{Enabled: &no}

	t.Run("three rooms", func(t *testing.T) {
		f, rooms := setUp(t)
		got := f.settings(off)
		if got.Settings.Enabled || len(got.Closed) != 3 {
			t.Fatalf("off = %+v, want 3 rooms closed", got)
		}
		var want []string
		for i, room := range rooms {
			if got.Closed[i].ChannelID != room.ID || !f.mustChannel(room.ID).Archived() {
				t.Errorf("room %d is not closed", room.ID)
			}
			want = append(want, fmt.Sprintf("%s channel:%d reason=feature_off lobby=%d members=%d", principalActor(f.op.ID), room.ID, f.lobby.ID, len(got.Closed[i].Members)))
		}
		if audit := f.closings(); !slices.Equal(audit, want) {
			t.Errorf("audit = %q, want %q", audit, want)
		}
		if n := f.count("SELECT COUNT(*) FROM channel_members m JOIN channels c ON c.id = m.channel_id WHERE c.temporary = 1"); n != 0 {
			t.Errorf("%d members left in rooms", n)
		}
		before := countRows(t, f.s, "audit_events")
		if again := f.settings(off); len(again.Closed) != 0 || countRows(t, f.s, "audit_events") != before {
			t.Errorf("off again = %+v, want nothing written", again)
		}
	})
	t.Run("a room that cannot close takes the switch back", func(t *testing.T) {
		f, rooms := setUp(t)
		f.exec(fmt.Sprintf(`CREATE TRIGGER fail_third BEFORE UPDATE OF archived_at ON channels WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'made to fail'); END`, rooms[2].ID))
		before := countRows(t, f.s, "audit_events")
		if _, err := f.s.PutTemporaryRoomSettings(f.ctx, "system", f.op.ID, off, f.now); err == nil {
			t.Fatal("the switch succeeded")
		}
		cur, err := f.s.TemporaryRoomSettings(f.ctx)
		if err != nil || !cur.Enabled || countRows(t, f.s, "audit_events") != before {
			t.Errorf("settings %+v, %v and %d new audit rows; want all taken back", cur, err, countRows(t, f.s, "audit_events")-before)
		}
		for _, room := range rooms {
			if f.mustChannel(room.ID).Archived() {
				t.Errorf("room %d was closed by a failed switch", room.ID)
			}
		}
	})
	t.Run("another setting closes nothing", func(t *testing.T) {
		f, _ := setUp(t)
		grace := int64(120)
		if got := f.settings(schema.PutTemporaryRoomSettingsRequestV1{GraceSeconds: &grace}); len(got.Closed) != 0 {
			t.Errorf("a new grace period closed %+v", got.Closed)
		}
	})
}

// TestLobbyWithLiveRooms: a lobby is protected while a room started from it is
// live, for each change that would end its mark, and free once it closed.
func TestLobbyWithLiveRooms(t *testing.T) {
	on, off, private := true, false, schema.ChannelPrivate
	for _, tt := range []struct {
		name string
		req  ChannelSettingsChange
	}{
		{"private", ChannelSettingsChange{Visibility: &private}},
		{"archive", ChannelSettingsChange{Archived: &on}},
		{"unmark", ChannelSettingsChange{TemporaryRoomLobby: &off}},
		{"private and marked", ChannelSettingsChange{Visibility: &private, TemporaryRoomLobby: &off}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den")
			change := func() error {
				_, err := f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, f.lobby.ID, tt.req, f.now)
				return err
			}
			was, before := f.mustChannel(f.lobby.ID), countRows(t, f.s, "audit_events")
			var refused *TemporaryRoomError
			if err := change(); !errors.Is(err, ErrTemporaryRoomsLive) || !errors.As(err, &refused) {
				t.Fatalf("with a live room = %v, want ErrTemporaryRoomsLive", err)
			}
			if now := f.mustChannel(f.lobby.ID); !reflect.DeepEqual(now, was) || countRows(t, f.s, "audit_events") != before {
				t.Errorf("a refused change wrote %+v -> %+v", was, now)
			}
			f.close(room)
			if err := change(); err != nil {
				t.Fatalf("after the room closed: %v", err)
			}
			if f.mustChannel(f.lobby.ID).TemporaryRoomLobby {
				t.Error("the lobby is still one")
			}
		})
	}
	t.Run("a change that keeps the mark", func(t *testing.T) {
		f := newRoomFixture(t)
		f.room(f.alice, "den")
		f.must(f.s.ChannelSettings(f.ctx, "system", f.op.ID, f.lobby.ID, ChannelSettingsChange{TemporaryRoomTemplate: &schema.TemporaryRoomTemplateV1{NamePattern: "x {owner}"}}, f.now))
	})
}

// TestTemporaryRoomArchivedSetting: a room is neither archived nor restored by
// the channel's settings, live or closed, by the owner of the server; and no
// statement opens a closed one.
func TestTemporaryRoomArchivedSetting(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "den")
	for _, state := range []string{"live", "closed"} {
		for _, archived := range []bool{true, false} {
			before := countRows(t, f.s, "audit_events")
			_, err := f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, room.ID, ChannelSettingsChange{Archived: &archived}, f.now)
			if !errors.Is(err, ErrTemporaryRoomNotAllowed) {
				t.Errorf("archived:%t on a %s room = %v, want ErrTemporaryRoomNotAllowed", archived, state, err)
			}
			if f.mustChannel(room.ID).Archived() != (state == "closed") || countRows(t, f.s, "audit_events") != before {
				t.Errorf("archived:%t on a %s room changed it", archived, state)
			}
		}
		if state == "live" {
			f.close(room)
		}
	}
	for _, stmt := range []string{
		"UPDATE channels SET archived_at = NULL WHERE id = ?",
		"UPDATE channels SET temporary = 0 WHERE id = ?",
	} {
		if _, err := f.s.db.Exec(stmt, room.ID); err == nil || !strings.Contains(err.Error(), "stays closed") {
			t.Errorf("%s = %v, want the trigger's refusal", stmt, err)
		}
	}
}

// chat fills a room with one of everything a message can carry: text, an
// edited and a removed message, a thread, a reaction and a file. It returns
// the ids of the messages, oldest first, and the file.
func (f *roomFixture) chat(room Channel) (ids []int64, file File) {
	f.t.Helper()
	file = f.roomFile(room, "a.txt")
	reader := Reader{PrincipalID: f.alice.ID, Scoped: true}
	post := func(body string) int64 {
		m, err := f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, body)
		if err != nil {
			f.t.Fatal(err)
		}
		ids = append(ids, m.ID)
		return m.ID
	}
	root := post("pineapple root")
	edited := post("pineapple typo")
	f.must(f.s.EditOwnMessage(f.ctx, room.ID, reader, edited, "pineapple fixed", time.Now))
	removed := post("pineapple regret")
	f.must(f.s.RemoveOwnMessage(f.ctx, room.ID, reader, removed, principalActor(f.alice.ID), f.now))
	reply, _, err := f.s.InsertReplyMessage(f.ctx, ReplyPost{ChannelID: room.ID, AuthorID: f.alice.ID, RootID: root, Body: "pineapple reply"}, reader)
	f.must(reply, err)
	ids = append(ids, reply.ID)
	f.must(f.s.SetReaction(f.ctx, room.ID, reader, root, "\U0001F44D", time.Now))
	with, err := f.s.InsertMessageV1(f.ctx, room.ID, f.alice.ID, "pineapple file", &schema.Payload{
		Schema: schema.FileAttachmentV1Name, Data: []byte(fmt.Sprintf(`{"file_ids":[%d]}`, file.ID))})
	f.must(with, err)
	return append(ids, with.ID), file
}

// roomFile puts a file in a room that has no message yet. A room takes no files
// (issue #3235), and one that had some must still hide and purge them, so it
// is an ordinary channel for the moment of the upload.
func (f *roomFixture) roomFile(room Channel, name string) File {
	f.t.Helper()
	f.exec("UPDATE channels SET temporary = 0 WHERE id = ?", room.ID)
	file, err := f.s.InsertFile(f.ctx, NewFile{ChannelID: room.ID, UploaderID: f.alice.ID, Filename: name, MediaType: "text/plain", Size: 3, SHA256: fmt.Sprintf("%064x", room.ID)})
	f.must(file, err)
	f.exec("UPDATE channels SET temporary = 1 WHERE id = ?", room.ID)
	return file
}

// visibleIn is what p sees of the room by every read of messages the store
// has, by name; a read that finds something is in it.
func (f *roomFixture) visibleIn(room Channel, p Principal, ids []int64, file File) []string {
	f.t.Helper()
	var out []string
	saw := func(name string, some bool, err error) {
		if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrThreadNotFound) && !errors.Is(err, ErrNotChannelMember) && !errors.Is(err, ErrMessageNotFound) && !errors.Is(err, ErrChannelArchived) {
			f.t.Fatalf("%s: %v", name, err)
		}
		if err == nil && some {
			out = append(out, name)
		}
	}
	for _, scoped := range []bool{false, true} {
		r := Reader{PrincipalID: p.ID, Scoped: scoped}
		tag := fmt.Sprintf(" scoped=%t", scoped)
		list, err := f.s.ListVisibleMessages(f.ctx, room.ID, r, 0, 100)
		saw("list"+tag, len(list) > 0, err)
		newest, err := f.s.ListVisibleMessagesPage(f.ctx, room.ID, r, MessagePage{NewestFirst: true}, 100)
		saw("newest first"+tag, len(newest) > 0, err)
		n, err := f.s.CountVisibleMessagesAfter(f.ctx, room.ID, r, 0, 100)
		saw("count"+tag, n > 0, err)
		n, err = f.s.CountVisibleUnreadMessagesAfter(f.ctx, room.ID, r, 0, 100)
		saw("unread"+tag, n > 0, err)
		id, err := f.s.newestVisibleMessageID(f.ctx, room.ID, r)
		saw("newest"+tag, id > 0, err)
		found, err := f.s.SearchVisibleMessages(f.ctx, room.ID, r, []string{"pineapple"}, 0, 100)
		saw("search"+tag, len(found) > 0, err)
		thread, err := f.s.ListThreadMessages(f.ctx, room.ID, r, ids[0], 0, 100)
		saw("thread"+tag, len(thread) > 0, err)
		authors, err := f.s.ListChannelAuthors(f.ctx, room.ID, r, nil)
		saw("authors"+tag, slices.ContainsFunc(authors, func(a ChannelAuthor) bool { return a.PrincipalID == f.alice.ID }) && p.ID != f.alice.ID, err)
		_, err = f.s.FileVisibleTo(f.ctx, file.ID, r)
		saw("file"+tag, true, err)
		sums, err := f.s.ReactionSummariesOf(f.ctx, room.ID, r, ids, time.Now)
		saw("reactions"+tag, len(sums) > 0, err)
		who, err := f.s.ListReactorsOf(f.ctx, room.ID, r, ids[0], "\U0001F44D", 0, 10)
		saw("reactors"+tag, len(who.Reactors) > 0, err)
		src, err := f.s.TranslationSources(f.ctx, room.ID, r, ids)
		saw("translation"+tag, len(src) > 0, err)
		_, err = f.s.EditOwnMessage(f.ctx, room.ID, r, ids[0], "pineapple root!", time.Now)
		saw("edit"+tag, true, err)
	}
	return out
}

// TestClosedRoomMessagesAreHidden: every read of messages shows a live room's
// to its member and a closed room's to nobody, even with a membership row that
// should not be there, so that no read rests on the row alone.
func TestClosedRoomMessagesAreHidden(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "den", f.bob)
	ids, file := f.chat(room)
	live := f.visibleIn(room, f.alice, ids, file)
	// The newer reads are for a scoped reader only, and nobody has unread
	// messages of their own or is another author to themselves.
	if len(live) != 18 {
		t.Fatalf("alice sees a live room by %d reads: %q", len(live), live)
	}
	f.close(room)
	for _, p := range []Principal{f.alice, f.bob, f.op} {
		if got := f.visibleIn(room, p, ids, file); len(got) > 0 {
			t.Errorf("%s sees a closed room by %q", p.Name, got)
		}
	}
	f.exec("INSERT INTO channel_members (channel_id, principal_id, created_at) VALUES (?, ?, 1), (?, ?, 1), (?, ?, 1)",
		room.ID, f.alice.ID, room.ID, f.bob.ID, room.ID, f.op.ID)
	for _, p := range []Principal{f.alice, f.bob, f.op} {
		if got := f.visibleIn(room, p, ids, file); len(got) > 0 {
			t.Errorf("%s, with a row left over, sees a closed room by %q", p.Name, got)
		}
	}
}

// TestReadClosedTemporaryRoom: who reads a closed room's messages, and that
// each read is on the record.
func TestReadClosedTemporaryRoom(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(f *roomFixture)
		who   func(f *roomFixture) int64
		room  func(f *roomFixture, closed Channel) int64
		want  string // the permission in the audit row
		err   error
		perm  bool // refused for a permission
	}{
		{name: "the owner of the server", who: func(f *roomFixture) int64 { return f.op.ID }, want: "manage_channels"},
		{name: "an operator", who: func(f *roomFixture) int64 { return f.opr.ID }, want: "manage_channels"},
		{name: "a holder of read_audit_log alone", setup: func(f *roomFixture) {
			f.setCell(schema.PermissionRoleOperator, schema.PermManageChannels, false)
			f.setCell(schema.PermissionRoleOperator, schema.PermReadAuditLog, true)
		}, who: func(f *roomFixture) int64 { return f.opr.ID }, want: "read_audit_log"},
		{name: "an operator with neither", setup: func(f *roomFixture) {
			f.setCell(schema.PermissionRoleOperator, schema.PermManageChannels, false)
			f.setCell(schema.PermissionRoleOperator, schema.PermReadAuditLog, false)
		}, who: func(f *roomFixture) int64 { return f.opr.ID }, perm: true},
		{name: "who owned the room", who: func(f *roomFixture) int64 { return f.alice.ID }, perm: true},
		{name: "who was in it", who: func(f *roomFixture) int64 { return f.bob.ID }, perm: true},
		{name: "a lobby manager", who: func(f *roomFixture) int64 { return f.mgr.ID }, perm: true},
		{name: "nobody", who: func(*roomFixture) int64 { return 0 }, perm: true},
		{name: "a live room", who: func(f *roomFixture) int64 { return f.op.ID }, room: func(f *roomFixture, _ Channel) int64 { return f.room(f.bob, "live").ID }, err: ErrTemporaryRoomNotAllowed},
		{name: "an ordinary channel", who: func(f *roomFixture) int64 { return f.op.ID }, room: func(f *roomFixture, _ Channel) int64 { return f.lobby.ID }, err: ErrNotFound},
		{name: "no channel", who: func(f *roomFixture) int64 { return f.op.ID }, room: func(*roomFixture, Channel) int64 { return 99999 }, err: ErrNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den", f.bob)
			ids, _ := f.chat(room)
			f.close(room)
			if tt.setup != nil {
				tt.setup(f)
			}
			id := room.ID
			if tt.room != nil {
				id = tt.room(f, room)
			}
			who, before := tt.who(f), countRows(t, f.s, "audit_events")
			got, _, err := f.s.ReadClosedTemporaryRoom(f.ctx, who, id, MessagePage{}, 100, f.now)
			var denied *PermissionError
			if tt.perm || tt.err != nil {
				if (tt.perm && !errors.As(err, &denied)) || (tt.err != nil && !errors.Is(err, tt.err)) || got != nil {
					t.Fatalf("read = %d messages, %v", len(got), err)
				}
				if countRows(t, f.s, "audit_events") != before {
					t.Error("a refused read was audited as a read")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var read []int64
			for _, m := range got {
				read = append(read, m.ID)
			}
			if !slices.Equal(read, ids) || got[1].Body != "pineapple fixed" || !got[2].Removed {
				t.Errorf("read %v %+v, want %v, the edited text and a tombstone", read, got, ids)
			}
			want := []string{fmt.Sprintf("%s temporary_room_read permission=%s messages=%d after=0 before=0", principalActor(who), tt.want, len(ids))}
			if audit := f.auditOf(room.ID, before); !slices.Equal(audit, want) {
				t.Errorf("audit = %q, want %q", audit, want)
			}
		})
	}
	t.Run("pages", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den")
		ids, _ := f.chat(room)
		f.close(room)
		for _, p := range []struct {
			page MessagePage
			want []int64
			more bool
		}{
			{MessagePage{}, ids[:2], true},
			{MessagePage{After: ids[2]}, ids[3:], false},
			{MessagePage{NewestFirst: true}, []int64{ids[4], ids[3]}, true},
			{MessagePage{NewestFirst: true, Before: ids[1]}, ids[:1], false},
		} {
			got, more, err := f.s.ReadClosedTemporaryRoom(f.ctx, f.op.ID, room.ID, p.page, 2, f.now)
			var read []int64
			for _, m := range got {
				read = append(read, m.ID)
			}
			if err != nil || !slices.Equal(read, p.want) || more != p.more {
				t.Errorf("%+v = %v, more %t, %v; want %v, %t", p.page, read, more, err, p.want, p.more)
			}
		}
	})
	t.Run("a whisper stays between its people", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den", f.bob)
		f.must(f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, "open"))
		_, _, err := f.s.InsertScopedMessage(f.ctx, ScopedPost{ChannelID: room.ID, AuthorID: f.alice.ID, Body: "between us",
			Audience: schema.Audience{Kind: schema.AudienceKindPrincipals, PrincipalIDs: []int64{f.bob.ID}}})
		f.must(nil, err)
		f.close(room)
		got, _, err := f.s.ReadClosedTemporaryRoom(f.ctx, f.op.ID, room.ID, MessagePage{}, 100, f.now)
		if err != nil || len(got) != 1 || got[0].Body != "open" {
			t.Errorf("read = %+v, %v; want the open message alone", got, err)
		}
	})
}

// messageRows counts what is left of the messages ids in every table that
// holds something of a message.
func (f *roomFixture) messageRows(ids []int64) map[string]int {
	in := strings.Trim(strings.Join(strings.Fields(fmt.Sprint(ids)), ","), "[]")
	out := map[string]int{}
	for table, col := range map[string]string{
		"messages": "id", "message_reactions": "message_id", "message_revisions": "message_id", "message_removals": "message_id",
		"message_recipients": "message_id", "message_guest_attribution": "message_id", "files": "message_id",
	} {
		if n := f.count(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE %s IN (%s)", table, col, in)); n > 0 {
			out[table] = n
		}
	}
	if n := f.count("SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'pineapple'"); n > 0 {
		out["search"] = n
	}
	return out
}

// TestPurgeTemporaryRooms: a closed room's messages go after the retention,
// all of them and nothing else.
func TestPurgeTemporaryRooms(t *testing.T) {
	purge := func(f *roomFixture, at time.Time) ([]string, int) {
		f.t.Helper()
		hashes, n, more, err := f.s.PurgeTemporaryRooms(f.ctx, at)
		if err != nil || more {
			f.t.Fatalf("purge: more %t, %v", more, err)
		}
		// The search index agrees with what is left of the messages.
		f.exec("INSERT INTO messages_fts (messages_fts, rank) VALUES ('integrity-check', 1)")
		return hashes, n
	}
	purges := func(f *roomFixture, room Channel) []string {
		var out []string
		for _, row := range f.auditOf(room.ID, 0) {
			if strings.Contains(row, " temporary_room_purged ") {
				out = append(out, row)
			}
		}
		return out
	}

	t.Run("after seven days", func(t *testing.T) {
		f := newRoomFixture(t)
		room, live := f.room(f.alice, "den"), f.room(f.bob, "live")
		ids, file := f.chat(room)
		inLive, err := f.s.InsertMessage(f.ctx, live.ID, f.bob.ID, "still here")
		f.must(inLive, err)
		ordinary, err := f.s.InsertMessage(f.ctx, f.lobby.ID, f.bob.ID, "ordinary")
		f.must(ordinary, err)
		// An ordinary archived channel is no temporary room and keeps its
		// messages for good.
		archived := true
		f.must(f.s.InsertMessage(f.ctx, f.general.ID, f.alice.ID, "old"))
		f.exec("UPDATE channels SET is_default = 0 WHERE id = ?", f.general.ID)
		f.must(f.s.ChannelSettings(f.ctx, "system", f.op.ID, f.general.ID, ChannelSettingsChange{Archived: &archived}, f.now))
		f.close(room)
		audit := countRows(t, f.s, "audit_events")

		if hashes, n := purge(f, f.now.Add(TemporaryRoomRetention-2*time.Second)); n != 0 || len(hashes) != 0 || countRows(t, f.s, "audit_events") != audit {
			t.Fatalf("before seven days purged %d rooms, %q", n, hashes)
		}
		if got := f.messageRows(ids); got["messages"] != len(ids) {
			t.Fatalf("before seven days %v is left", got)
		}
		hashes, n := purge(f, f.now.Add(TemporaryRoomRetention))
		if n != 1 || !slices.Equal(hashes, []string{file.SHA256}) {
			t.Fatalf("purge = %d rooms, %q; want 1 and the file's hash", n, hashes)
		}
		if got := f.messageRows(ids); len(got) != 0 {
			t.Errorf("left of the messages: %v", got)
		}
		if want := []string{"system temporary_room_purged messages=5 files=1 runs=0 kept=0"}; !slices.Equal(purges(f, room), want) {
			t.Errorf("audit = %q, want %q", purges(f, room), want)
		}
		if countRows(t, f.s, "audit_events") != audit+1 {
			t.Error("the purge touched other audit rows")
		}
		if got := f.mustChannel(room.ID); !got.Archived() || got.Name != "den" {
			t.Errorf("the room's own row = %+v", got)
		}
		for _, id := range []int64{inLive.ID, ordinary.ID} {
			if f.count("SELECT COUNT(*) FROM messages WHERE id = ?", id) != 1 {
				t.Errorf("message %d of another channel was purged", id)
			}
		}
		if f.count("SELECT COUNT(*) FROM messages WHERE channel_id = ?", f.general.ID) != 1 {
			t.Error("an ordinary archived channel was purged")
		}
		if got, _, err := f.s.ReadClosedTemporaryRoom(f.ctx, f.op.ID, room.ID, MessagePage{}, 100, f.now); err != nil || len(got) != 0 {
			t.Errorf("a purged room reads %d messages, %v", len(got), err)
		}
		if _, n := purge(f, f.now.Add(2*TemporaryRoomRetention)); n != 0 || len(purges(f, room)) != 1 {
			t.Errorf("a second purge did %d rooms and wrote %q", n, purges(f, room))
		}
	})

	// SQLite gives the id of a deleted newest row to the next one.
	t.Run("the newest message of the server", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den")
		reader := Reader{PrincipalID: f.alice.ID, Scoped: true}
		root, err := f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, "pineapple root")
		f.must(root, err)
		reply, _, err := f.s.InsertReplyMessage(f.ctx, ReplyPost{ChannelID: room.ID, AuthorID: f.alice.ID, RootID: root.ID, Body: "pineapple reply"}, reader)
		f.must(reply, err)
		f.close(room)
		at := f.now.Add(TemporaryRoomRetention)
		purge(f, at)
		if left := f.messageRows([]int64{root.ID, reply.ID}); !reflect.DeepEqual(left, map[string]int{"messages": 2}) {
			t.Errorf("left = %v, want two emptied rows", left)
		}
		if f.count("SELECT COUNT(*) FROM messages WHERE channel_id = ? AND (body <> '' OR payload_json IS NOT NULL)", room.ID) != 0 {
			t.Error("a purged message kept its content")
		}
		if got, _, err := f.s.ReadClosedTemporaryRoom(f.ctx, f.op.ID, room.ID, MessagePage{}, 100, f.now); err != nil || len(got) != 0 {
			t.Errorf("a purged room reads %+v, %v", got, err)
		}
		purge(f, at)
		next, err := f.s.InsertMessage(f.ctx, f.lobby.ID, f.alice.ID, "later")
		if err != nil || next.ID <= reply.ID {
			t.Fatalf("the next message is %d, %v; want an id after %d", next.ID, err, reply.ID)
		}
		purge(f, at)
		if n := f.count("SELECT COUNT(*) FROM messages WHERE channel_id = ?", room.ID); n != 0 {
			t.Errorf("%d emptied rows are left", n)
		}
		if want := []string{"system temporary_room_purged messages=2 files=0 runs=0 kept=0"}; !slices.Equal(purges(f, room), want) {
			t.Errorf("audit = %q, want %q", purges(f, room), want)
		}
	})

	t.Run("a message under an open report", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den")
		ids, file := f.chat(room)
		f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.bob.ID, "later"))
		f.close(room)
		// The reply and the message with the file.
		held := []int64{ids[3], ids[4]}
		f.s.reportedMessages = func(_ context.Context, _ execer, channelID int64) ([]int64, error) {
			if channelID != room.ID {
				t.Errorf("asked for the reports of channel %d", channelID)
			}
			return held, nil
		}
		at := f.now.Add(TemporaryRoomRetention)
		if hashes, n := purge(f, at); n != 1 || len(hashes) != 0 {
			t.Fatalf("purge = %d rooms, %q; want no file gone", n, hashes)
		}
		read := func() []int64 {
			t.Helper()
			got, _, err := f.s.ReadClosedTemporaryRoom(f.ctx, f.op.ID, room.ID, MessagePage{}, 100, f.now)
			f.must(got, err)
			var out []int64
			for _, m := range got {
				if m.Body == "" {
					t.Errorf("kept message %d has no text", m.ID)
				}
				out = append(out, m.ID)
			}
			return out
		}
		if got, want := read(), []int64{ids[0], ids[3], ids[4]}; !slices.Equal(got, want) {
			t.Fatalf("kept %v, want the reported messages and the root of the thread: %v", got, want)
		}
		if n := f.count("SELECT COUNT(*) FROM files WHERE id = ?", file.ID); n != 1 {
			t.Error("the file of a reported message is gone")
		}
		held = nil // resolved
		if hashes, n := purge(f, at); n != 1 || !slices.Equal(hashes, []string{file.SHA256}) || len(read()) != 0 {
			t.Errorf("once resolved: %d rooms, %q, %v left", n, hashes, read())
		}
		want := []string{"system temporary_room_purged messages=2 files=0 runs=0 kept=3", "system temporary_room_purged messages=3 files=1 runs=0 kept=0"}
		if !slices.Equal(purges(f, room), want) {
			t.Errorf("audit = %q, want %q", purges(f, room), want)
		}
	})

	t.Run("reports that cannot be read keep everything, and stop no other room", func(t *testing.T) {
		f := newRoomFixture(t)
		room, other := f.room(f.alice, "den"), f.room(f.bob, "other")
		ids, _ := f.chat(room)
		m, err := f.s.InsertMessage(f.ctx, other.ID, f.bob.ID, "x")
		f.must(m, err)
		f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.bob.ID, "later"))
		f.close(room)
		f.close(other)
		boom := errors.New("boom")
		f.s.reportedMessages = func(_ context.Context, _ execer, channelID int64) ([]int64, error) {
			if channelID == room.ID {
				return nil, boom
			}
			return nil, nil
		}
		_, n, _, err := f.s.PurgeTemporaryRooms(f.ctx, f.now.Add(TemporaryRoomRetention))
		if !errors.Is(err, boom) || n != 1 {
			t.Fatalf("purge = %d rooms, %v; want the other room and the error", n, err)
		}
		if f.messageRows(ids)["messages"] != len(ids) || f.count("SELECT COUNT(*) FROM messages WHERE id = ?", m.ID) != 0 {
			t.Error("the wrong room was purged")
		}
	})
}

// TestMessagesArePermanentOutsideClosedRooms: migration 95 lets go of a closed
// room's messages and of no others.
func TestMessagesArePermanentOutsideClosedRooms(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "den")
	ids, _ := f.chat(room)
	stmts := []struct {
		query string
		id    int64
	}{
		{"DELETE FROM message_removals WHERE message_id = ?", ids[2]},
		{"DELETE FROM message_revisions WHERE message_id = ?", ids[1]},
		{"UPDATE messages SET payload_schema = NULL, payload_json = NULL WHERE id = ?", ids[4]},
	}
	// refused runs each statement and takes it back.
	run := func(query string, id int64) error {
		tx, err := f.s.db.BeginTx(f.ctx, &sql.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		res, err := tx.Exec(query, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			t.Fatalf("%s touched %d rows, %v", query, n, err)
		}
		return nil
	}
	for _, s := range stmts {
		if err := run(s.query, s.id); err == nil {
			t.Errorf("in a live room, %s was allowed", s.query)
		}
	}
	f.close(room)
	for _, s := range stmts {
		if err := run(s.query, s.id); err != nil {
			t.Errorf("in a closed room, %s: %v", s.query, err)
		}
	}
	for _, query := range []string{
		"UPDATE messages SET payload_json = '{}' WHERE id = ?",
		"UPDATE messages SET author_id = author_id + 1 WHERE id = ?",
	} {
		if err := run(query, ids[4]); err == nil {
			t.Errorf("in a closed room, %s was allowed", query)
		}
	}
}

// run starts a run in ch, with text everywhere a run holds any, by raw rows: a
// room admits no agent yet.
func (f *roomFixture) run(ch Channel, messageID int64, text string) int64 {
	f.t.Helper()
	agent, err := f.s.CreatePrincipal(f.ctx, PrincipalAgent, "agent-of-"+ch.Name)
	f.must(agent, err)
	cred, _, err := f.s.CreateCredential(f.ctx, "system", agent.ID, "t", nil)
	f.must(cred, err)
	sess, err := f.s.CreateSession(f.ctx, principalActor(agent.ID), SessionParams{PrincipalID: agent.ID, CredentialID: cred.ID, Client: "adapter"}, f.now)
	f.must(sess, err)
	var ref any
	if messageID != 0 {
		ref = messageID
	}
	res, err := f.s.db.Exec("INSERT INTO runs (session_id, principal_id, channel_id, message_id, state, task, link, started_at, ended_at, outcome) VALUES (?, ?, ?, ?, 'failed', ?, ?, 1, 2, ?)",
		sess.ID, agent.ID, ch.ID, ref, "task "+text, "https://example.com/"+text, "outcome "+text)
	f.must(res, err)
	id, err := res.LastInsertId()
	f.must(id, err)
	f.exec("INSERT INTO run_activity (run_id, kind, summary, outcome, data, at) VALUES (?, 'tool', ?, ?, ?, 1)", id, "summary "+text, "done "+text, []byte("data "+text))
	f.exec("INSERT INTO interventions (run_id, kind, body, state, requested_by, requested_at, answered_at, reason) VALUES (?, 'message', ?, 'failed', ?, 1, 2, ?)", id, "please "+text, f.alice.ID, "because "+text)
	return id
}

// onDisk reports which of words are in the database file or its WAL once the
// WAL is written back.
func (f *roomFixture) onDisk(path string, words ...string) []string {
	f.t.Helper()
	var busy, logged, moved int
	if err := f.s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logged, &moved); err != nil || busy != 0 {
		f.t.Fatalf("checkpoint: busy %d, %v", busy, err)
	}
	var found []string
	for _, file := range []string{path, path + "-wal"} {
		data, err := os.ReadFile(file) // #nosec G304 -- this test's own database
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			f.t.Fatal(err)
		}
		for _, w := range words {
			if bytes.Contains(data, []byte(w)) && !slices.Contains(found, w) {
				found = append(found, w)
			}
		}
	}
	return found
}

// TestPurgedTextLeavesTheFile: after a purge and a checkpoint no word of the
// room is anywhere in the database file: not in the messages, their earlier
// versions or the runs, and not in the search index, which only marks a word
// deleted unless its secure-delete option is on. That holds for words indexed
// before the option was on too. The control is another channel's word.
func TestPurgedTextLeavesTheFile(t *testing.T) {
	// Each starts with a letter of its own: the index stores a term without
	// the start it shares with its neighbour.
	const posted, edited, typed, last, kept = "wexlorbit", "quimbazole", "jyntrofex", "voxhumbert", "zanthicorp"
	room := []string{posted, edited, typed, last, "gribnatz", "unfurlewd"}
	for _, tt := range []struct {
		name   string
		before bool // the words are indexed before the option is on
		newest bool // the room has the newest message of the server
	}{
		{name: "indexed with the option"},
		{name: "indexed before the option", before: true},
		{name: "the newest message of the server", newest: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := newTestDBPath(t)
			f := newRoomFixtureAt(t, path)
			if on := f.count("SELECT v FROM messages_fts_config WHERE k = 'secure-delete'"); on != 1 {
				t.Fatalf("secure-delete = %d, want 1", on)
			}
			if tt.before {
				f.exec("INSERT INTO messages_fts (messages_fts, rank) VALUES ('secure-delete', 0)")
			}
			den, reader := f.room(f.alice, "den"), Reader{PrincipalID: f.alice.ID, Scoped: true}
			f.roomFile(den, "gribnatz.txt")
			f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.alice.ID, kept))
			first, err := f.s.InsertMessage(f.ctx, den.ID, f.alice.ID, "the "+posted)
			f.must(first, err)
			if tt.before {
				f.exec("INSERT INTO messages_fts (messages_fts, rank) VALUES ('secure-delete', 1)")
			}
			second, err := f.s.InsertMessage(f.ctx, den.ID, f.alice.ID, typed)
			f.must(second, err)
			f.must(f.s.EditOwnMessage(f.ctx, den.ID, reader, second.ID, edited, time.Now))
			f.run(den, first.ID, "unfurlewd")
			f.must(f.s.InsertMessage(f.ctx, den.ID, f.alice.ID, last))
			if !tt.newest {
				f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.alice.ID, "later"))
			}
			f.close(den)
			if got := f.onDisk(path, room...); len(got) != len(room) {
				t.Fatalf("before the purge only %q of %q are in the file: the test shows little", got, room)
			}
			if _, n, more, err := f.s.PurgeTemporaryRooms(f.ctx, f.now.Add(TemporaryRoomRetention)); n != 1 || more || err != nil {
				t.Fatalf("purge = %d rooms, more %t, %v", n, more, err)
			}
			if got := f.onDisk(path, room...); len(got) != 0 {
				t.Errorf("still in the file after the purge: %q", got)
			}
			if got := f.onDisk(path, kept); len(got) != 1 {
				t.Error("the other channel's word is gone")
			}
			f.exec("INSERT INTO messages_fts (messages_fts, rank) VALUES ('integrity-check', 1)")
		})
	}
}

// TestPurgeTakesTheTextOfRuns: a run started in the room keeps its row and
// loses its text, also when it is all that is left of the room; a run
// elsewhere keeps everything.
func TestPurgeTakesTheTextOfRuns(t *testing.T) {
	f := newRoomFixture(t)
	room, runOnly := f.room(f.alice, "den"), f.room(f.bob, "quiet")
	m, err := f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, "do it")
	f.must(m, err)
	f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.alice.ID, "later"))
	runs := []int64{f.run(room, m.ID, "secret"), f.run(runOnly, 0, "secret"), f.run(f.lobby, 0, "secret")}
	f.close(room)
	f.close(runOnly)
	at := f.now.Add(TemporaryRoomRetention)
	if _, n, _, err := f.s.PurgeTemporaryRooms(f.ctx, at); n != 2 || err != nil {
		t.Fatalf("purge = %d rooms, %v; want 2", n, err)
	}
	for i, id := range runs {
		var text string
		f.must(nil, f.s.db.QueryRow(`SELECT r.task || r.link || r.outcome || a.summary || a.outcome || COALESCE(CAST(a.data AS TEXT), '') || v.body || v.reason
			FROM runs r JOIN run_activity a ON a.run_id = r.id JOIN interventions v ON v.run_id = r.id WHERE r.id = ?`, id).Scan(&text))
		if got := strings.Count(text, "secret"); (i < 2 && got != 0) || (i == 2 && got != 8) {
			t.Errorf("run %d after the purge: %q", i, text)
		}
	}
	for _, row := range f.auditOf(runOnly.ID, 0) {
		if strings.Contains(row, "temporary_room_purged") && !strings.HasSuffix(row, "messages=0 files=0 runs=1 kept=0") {
			t.Errorf("audit = %q", row)
		}
	}
	if _, n, _, err := f.s.PurgeTemporaryRooms(f.ctx, at); n != 0 || err != nil {
		t.Errorf("a second purge = %d rooms, %v", n, err)
	}
}

// TestPurgeInParts: a long chat goes in transactions of at most
// roomPurgeBatch messages, newest first, so that a thread's root goes after
// its replies.
func TestPurgeInParts(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "den")
	root, err := f.s.InsertMessage(f.ctx, room.ID, f.alice.ID, "root")
	f.must(root, err)
	f.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
		INSERT INTO messages (channel_id, author_id, body, created_at, thread_root_id) SELECT ?, ?, 'reply ' || i, 1, ? FROM n`,
		2*roomPurgeBatch, room.ID, f.alice.ID, root.ID)
	// The root is not kept for being answered by the server's newest message.
	f.must(f.s.InsertMessage(f.ctx, f.lobby.ID, f.alice.ID, "later"))
	f.close(room)
	left := func() int {
		return f.count("SELECT COUNT(*) FROM messages WHERE channel_id = ? AND body <> ''", room.ID)
	}
	at := f.now.Add(TemporaryRoomRetention)
	for part, want := range []int{roomPurgeBatch + 1, 1, 0} {
		_, n, more, err := f.s.PurgeTemporaryRooms(f.ctx, at)
		if n != 1 || err != nil || more != (want > 0) || left() != want {
			t.Fatalf("part %d: %d rooms, more %t, %v, %d messages left; want %d", part+1, n, more, err, left(), want)
		}
	}
	if _, n, more, err := f.s.PurgeTemporaryRooms(f.ctx, at); n != 0 || more || err != nil {
		t.Errorf("once done: %d rooms, more %t, %v", n, more, err)
	}
	f.exec("INSERT INTO messages_fts (messages_fts, rank) VALUES ('integrity-check', 1)")
}

// TestNoRoomFromAChannelWithMessages: an ordinary channel's history never
// comes in reach of the purge, whatever writes the column.
func TestNoRoomFromAChannelWithMessages(t *testing.T) {
	f := newRoomFixture(t)
	f.must(f.s.InsertMessage(f.ctx, f.general.ID, f.alice.ID, "history"))
	f.exec("UPDATE channels SET is_default = 0")
	mark := func(id int64) error {
		_, err := f.s.db.Exec("UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = 8 WHERE id = ?", f.lobby.ID, f.alice.ID, id)
		return err
	}
	if err := mark(f.general.ID); err == nil || !strings.Contains(err.Error(), "with messages") {
		t.Errorf("a channel with a message became a room: %v", err)
	}
	empty, err := f.s.CreateChannel(f.ctx, "empty")
	f.must(empty, err)
	if err := mark(empty.ID); err != nil {
		t.Errorf("a channel without messages: %v", err)
	}
}
