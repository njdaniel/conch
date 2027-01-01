package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3237 (Permissions V2 B3h): who owns a temporary room after its
// creation.

// voices is who the test says is in the voice of each room, as the server's
// voice poller would. It is safe for use by the races.
type voices struct {
	mu   sync.Mutex
	in   map[int64][]RoomParticipant
	told []RoomOwnerChange // what the store announced
}

// voicesOf makes one the presence and the audience of stores.
func voicesOf(stores ...*Store) *voices {
	v := &voices{in: map[int64][]RoomParticipant{}}
	for _, s := range stores {
		s.OnRoomPresence(func(id int64) []RoomParticipant {
			v.mu.Lock()
			defer v.mu.Unlock()
			return v.in[id]
		})
		s.OnRoomOwnersChanged(func(moved []RoomOwnerChange) {
			v.mu.Lock()
			defer v.mu.Unlock()
			v.told = append(v.told, moved...)
		})
	}
	return v
}

// joined puts people in room's voice, in the order they are named, a minute
// apart.
func (v *voices) joined(room Channel, people ...Principal) {
	v.mu.Lock()
	defer v.mu.Unlock()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	v.in[room.ID] = nil
	for i, p := range people {
		v.in[room.ID] = append(v.in[room.ID], RoomParticipant{PrincipalID: p.ID, JoinedAt: at.Add(time.Duration(i) * time.Minute)})
	}
}

// inRoom puts the person named name in the lobby and room.
func (f *roomFixture) inRoom(room Channel, name string) Principal {
	f.t.Helper()
	p := f.person(name)
	f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, p.ID, 0))
	f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, p.ID, 0))
	return p
}

// ownerChanges is the audited changes of room's owner, oldest first.
func (f *roomFixture) ownerChanges(room Channel) []string {
	f.t.Helper()
	out := []string{}
	for _, line := range f.auditOf(room.ID, 0) {
		if actor, detail, ok := strings.Cut(line, " "+schema.AuditActionTemporaryRoomOwnerChanged+" "); ok {
			out = append(out, actor+" "+detail)
		}
	}
	return out
}

// wantOwner checks that room is to's (nobody's when to is zero) and that to is
// the only manager in it, who decides nothing.
func (f *roomFixture) wantOwner(room Channel, to Principal) {
	f.t.Helper()
	if got := f.mustChannel(room.ID).RoomOwnerID; got != to.ID {
		f.t.Errorf("room %d is %d's, want %d's", room.ID, got, to.ID)
	}
	want := []int64{}
	if to.ID != 0 {
		want = append(want, to.ID)
	}
	managers, err := queryIDs(f.ctx, f.s.db, "SELECT principal_id FROM channel_members WHERE channel_id = ? AND manages = 1", room.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	if !slices.Equal(append([]int64{}, managers...), want) {
		f.t.Errorf("the managers of room %d are %v, want %v", room.ID, managers, want)
	}
	if n := f.count("SELECT COUNT(*) FROM channel_members WHERE can_decide = 1 AND channel_id = ?", room.ID); n != 0 {
		f.t.Errorf("%d people decide approvals in room %d", n, room.ID)
	}
}

func away() bool { return true }

// TestPassOnTemporaryRoom is the list of who may own a room (03 §6.5, item 2),
// one row for each condition: the candidate is in the room before sam, who may,
// and is passed over.
func TestPassOnTemporaryRoom(t *testing.T) {
	for _, tt := range []struct {
		name string
		// candidate is in the voice before sam; sam alone when nil.
		candidate func(f *roomFixture, room Channel) Principal
		wins      bool // the candidate gets it
	}{
		{name: "one who may", wins: true, candidate: func(f *roomFixture, room Channel) Principal { return f.inRoom(room, "cat") }},
		{name: "an operator who may", wins: true, candidate: func(f *roomFixture, room Channel) Principal {
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, f.opr.ID, 0))
			return f.opr
		}},
		{name: "an agent", candidate: func(f *roomFixture, room Channel) Principal {
			a := f.agent()
			f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, a.ID, 0))
			f.exec("INSERT INTO channel_members (channel_id, principal_id, created_at, can_decide) VALUES (?, ?, 0, 0)", room.ID, a.ID)
			return a
		}},
		{name: "a guest", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "gus")
			f.makeGuest(p)
			return p
		}},
		{name: "a hidden person", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "hid")
			f.exec("UPDATE principals SET hidden_at = 1, disabled_at = 1 WHERE id = ?", p.ID)
			return p
		}},
		{name: "a disabled person", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "dis")
			f.exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", p.ID)
			return p
		}},
		{name: "someone banned from the lobby", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "ban")
			f.exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 0)", f.lobby.ID, p.ID, f.op.ID)
			return p
		}},
		{name: "someone banned from the room", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "ban")
			f.exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 0)", room.ID, p.ID, f.op.ID)
			return p
		}},
		{name: "someone outside the lobby", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.person("out")
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, p.ID, 0))
			return p
		}},
		{name: "someone connected who is out of the room", candidate: func(f *roomFixture, _ Channel) Principal { return f.bob }},
		{name: "someone stopped from using voice", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "mute")
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, p.ID, false))
			return p
		}},
		{name: "a role without create_temporary_rooms", candidate: func(f *roomFixture, room Channel) Principal {
			// Only operators can hold it while members do not, so the owner and
			// the one who may are operators.
			f.must(f.s.SetRole(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, RoleOperator, nil))
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, false)
			p := f.inRoom(room, "mem")
			f.must(f.s.SetRole(f.ctx, principalActor(f.op.ID), f.op.ID, f.sam(), RoleOperator, nil))
			return p
		}},
		{name: "someone at the quota", candidate: func(f *roomFixture, room Channel) Principal {
			p := f.inRoom(room, "full")
			f.room(p, "their own")
			return p
		}},
		{name: "an id nobody has", candidate: func(*roomFixture, Channel) Principal { return Principal{ID: 9999} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			v := voicesOf(f.s)
			room := f.room(f.alice, "den")
			want := f.inRoom(room, "sam")
			c := tt.candidate(f, room)
			if tt.wins {
				want = c
			}
			v.joined(room, c, Principal{ID: f.sam()})
			v.told = nil
			change, ok, err := f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.alice.ID, f.now, away)
			if err != nil || !ok {
				t.Fatalf("pass on = %+v, %t, %v", change, ok, err)
			}
			if want := (RoomOwnerChange{ChannelID: room.ID, From: f.alice.ID, To: want.ID, Reason: schema.TemporaryRoomOwnerLeft}); change != want {
				t.Errorf("change = %+v, want %+v", change, want)
			}
			f.wantOwner(room, want)
			if got, want := f.ownerChanges(room), []string{fmt.Sprintf("system from=principal:%d to=principal:%d reason=owner_left", f.alice.ID, want.ID)}; !slices.Equal(got, want) {
				t.Errorf("audited %q, want %q", got, want)
			}
			// The former owner stays, as anyone else in it.
			if !f.in(room.ID, f.alice) {
				t.Error("the former owner is out of the room")
			}
			if len(v.told) != 0 {
				t.Errorf("the store announced %+v, which its caller has already", v.told)
			}
		})
	}
	t.Run("nobody who may", func(t *testing.T) {
		f := newRoomFixture(t)
		v := voicesOf(f.s)
		room := f.room(f.alice, "den")
		v.joined(room, f.bob)
		change, ok, err := f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.alice.ID, f.now, away)
		if err != nil || !ok || change.To != 0 || change.Reason != schema.TemporaryRoomOwnerNoneEligible {
			t.Fatalf("pass on = %+v, %t, %v", change, ok, err)
		}
		f.wantOwner(room, Principal{})
		if got, want := f.ownerChanges(room), []string{fmt.Sprintf("system from=principal:%d to=none reason=none_eligible", f.alice.ID)}; !slices.Equal(got, want) {
			t.Errorf("audited %q, want %q", got, want)
		}
	})
	t.Run("left alone", func(t *testing.T) {
		f := newRoomFixture(t)
		v := voicesOf(f.s)
		room := f.room(f.alice, "den")
		sam := f.inRoom(room, "sam")
		v.joined(room, sam)
		for name, call := range map[string]func() (RoomOwnerChange, bool, error){
			"the owner is back": func() (RoomOwnerChange, bool, error) {
				return f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.alice.ID, f.now, func() bool { return false })
			},
			"another owner": func() (RoomOwnerChange, bool, error) {
				return f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.bob.ID, f.now, away)
			},
			"no owner named": func() (RoomOwnerChange, bool, error) {
				return f.s.PassOnTemporaryRoom(f.ctx, room.ID, 0, f.now, away)
			},
			"no room": func() (RoomOwnerChange, bool, error) {
				return f.s.PassOnTemporaryRoom(f.ctx, 9999, f.alice.ID, f.now, away)
			},
			"an ordinary channel": func() (RoomOwnerChange, bool, error) {
				return f.s.PassOnTemporaryRoom(f.ctx, f.lobby.ID, f.alice.ID, f.now, away)
			},
			"a room that has one, to fill": func() (RoomOwnerChange, bool, error) {
				return f.s.FillTemporaryRoomOwner(f.ctx, room.ID, f.now)
			},
		} {
			if change, ok, err := call(); ok || err != nil {
				t.Errorf("%s: %+v, %t, %v; want nothing done", name, change, ok, err)
			}
		}
		f.wantOwner(room, f.alice)
		f.close(room)
		if change, ok, err := f.s.PassOnTemporaryRoom(f.ctx, room.ID, f.alice.ID, f.now, away); ok || err != nil {
			t.Errorf("a closed room: %+v, %t, %v", change, ok, err)
		}
		if got := f.ownerChanges(room); len(got) != 0 {
			t.Errorf("audited %q", got)
		}
	})
}

// sam is the id of the person called sam.
func (f *roomFixture) sam() int64 {
	f.t.Helper()
	return int64(f.count("SELECT id FROM principals WHERE name = 'sam'"))
}

// TestRoomParticipantOrder: LiveKit's join times order the people, a missing
// one comes last, and a time conchd took itself is never one of them
// (docs/design/permissions-v2/03-design.md §6.5, "one clock").
func TestRoomParticipantOrder(t *testing.T) {
	at := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC) // far from the server's now
	for _, tt := range []struct {
		name string
		in   []RoomParticipant
		want []int64
	}{
		{"by time", []RoomParticipant{{3, at.Add(2 * time.Second)}, {1, at.Add(time.Second)}, {2, at}}, []int64{2, 1, 3}},
		{"none last", []RoomParticipant{{1, time.Time{}}, {2, at.Add(50 * 365 * 24 * time.Hour)}, {3, at}}, []int64{3, 2, 1}},
		{"none at all", []RoomParticipant{{3, time.Time{}}, {1, time.Time{}}, {2, time.Time{}}}, []int64{1, 2, 3}},
		{"the same time", []RoomParticipant{{9, at}, {4, at}}, []int64{4, 9}},
		{"nobody", nil, []int64{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &Store{}
			given := slices.Clone(tt.in)
			s.OnRoomPresence(func(int64) []RoomParticipant { return tt.in })
			got := []int64{}
			for _, p := range s.connected(1) {
				got = append(got, p.PrincipalID)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("order = %v, want %v", got, tt.want)
			}
			if !slices.Equal(tt.in, given) {
				t.Error("the presence's own slice was sorted")
			}
		})
	}
	if got := (&Store{}).connected(1); got != nil {
		t.Errorf("without a presence %v are connected", got)
	}
}

// A downgrade is one write that takes what an owner needs from alice, who owns
// a room.
type downgrade struct {
	name   string
	setup  func(f *roomFixture, room Channel)
	do     func(f *roomFixture, room Channel) error
	reason schema.TemporaryRoomOwnerChangeReason
	stays  bool // alice is still in the room
	all    bool // the write takes it from everyone, sam too
}

func downgrades() []downgrade {
	const left, lost, banned = schema.TemporaryRoomOwnerLeft, schema.TemporaryRoomOwnerIneligible, schema.TemporaryRoomOwnerBanned
	cells := func(role schema.PermissionRole, perms ...schema.Permission) func(f *roomFixture, _ Channel) error {
		return func(f *roomFixture, _ Channel) error {
			doc, err := f.s.Permissions(f.ctx)
			if err != nil {
				return err
			}
			var changes []schema.PermissionChangeV1
			for _, p := range perms {
				changes = append(changes, schema.PermissionChangeV1{Permission: p, Role: role})
			}
			_, err = f.s.PutPermissions(f.ctx, principalActor(f.op.ID), f.op.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Changes: changes}, f.now)
			return err
		}
	}
	// Whatever needs use_voice goes with it.
	withVoice := []schema.Permission{schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera, schema.PermCreateTemporaryRooms}
	return []downgrade{
		{name: "the member cell of create_temporary_rooms", do: cells(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms), reason: lost, stays: true, all: true},
		{name: "the member cell of use_voice", do: cells(schema.PermissionRoleMember, withVoice...), reason: lost, stays: true, all: true},
		{name: "the operator cell of create_temporary_rooms", setup: func(f *roomFixture, _ Channel) {
			// Members hold none while operators do not, so theirs goes first.
			f.must(f.s.SetRole(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, RoleOperator, nil))
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, false)
		}, do: cells(schema.PermissionRoleOperator, schema.PermCreateTemporaryRooms), reason: lost, stays: true, all: true},
		{name: "a member profile", do: func(f *roomFixture, _ Channel) error {
			doc, err := f.s.Permissions(f.ctx)
			if err != nil {
				return err
			}
			_, err = f.s.PutPermissions(f.ctx, principalActor(f.op.ID), f.op.ID, schema.PutPermissionsRequestV1{Revision: doc.Revision, Profile: schema.ProfilePrivate}, f.now)
			return err
		}, reason: lost, stays: true, all: true},
		// No choice takes either permission today (asB6), so alice loses
		// use_voice beside it: what is shown is that the choice settles.
		{name: "the setup choice", setup: func(f *roomFixture, _ Channel) {
			f.exec("UPDATE setup_choice SET choice = 'pending', chosen_by = NULL, chosen_at = NULL")
		}, do: func(f *roomFixture, _ Channel) error {
			f.exec("UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.alice.ID)
			doc, err := f.s.Permissions(f.ctx)
			if err != nil {
				return err
			}
			_, err = f.s.ChooseSetup(f.ctx, f.op.ID, schema.PermissionsSetupRequestV1{Revision: doc.Revision, Choice: schema.SetupChoiceRestricted}, f.now)
			return err
		}, reason: lost, stays: true},
		{name: "the voice brake", do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.SetVoiceAllowed(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, false)
			return err
		}, reason: lost, stays: true},
		{name: "a demotion", setup: func(f *roomFixture, _ Channel) {
			f.must(f.s.SetRole(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, RoleOperator, nil))
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, false)
		}, do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.SetRole(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, RoleMember, nil)
			return err
		}, reason: lost, stays: true, all: true},
		{name: "a disable", do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.DisablePrincipal(f.ctx, principalActor(f.op.ID), f.alice.ID)
			return err
		}, reason: lost, stays: true},
		{name: "a hide", do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.HidePrincipal(f.ctx, principalActor(f.op.ID), f.alice.ID, HideOptions{})
			return err
		}, reason: lost},
		{name: "a ban from the lobby", do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.alice.ID, f.op.ID)
			return err
		}, reason: banned},
		{name: "a ban from the room", do: func(f *roomFixture, room Channel) error {
			_, err := f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), room.ID, f.alice.ID, f.op.ID)
			return err
		}, reason: banned},
		{name: "removal from the lobby", do: func(f *roomFixture, _ Channel) error {
			_, err := f.s.RemoveChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.alice.ID, f.op.ID)
			return err
		}, reason: lost, stays: true},
		{name: "leaving the lobby", do: func(f *roomFixture, _ Channel) error {
			return f.s.LeaveChannel(f.ctx, f.lobby.ID, f.alice.ID, f.now)
		}, reason: lost, stays: true},
		{name: "removal from the room", do: func(f *roomFixture, room Channel) error {
			_, err := f.s.RemoveChannelMember(f.ctx, principalActor(f.op.ID), room.ID, f.alice.ID, f.op.ID)
			return err
		}, reason: left},
		{name: "leaving the room", do: func(f *roomFixture, room Channel) error {
			return f.s.LeaveChannel(f.ctx, room.ID, f.alice.ID, f.now)
		}, reason: left},
	}
}

// TestRoomOwnerDowngrades: each write that takes from the owner what an owner
// needs passes the room on at once (03 §6.5, "Downgrades"), to the person
// connected longest who may have it, or to nobody. The owner is connected and
// answers, so no grace period is in it.
func TestRoomOwnerDowngrades(t *testing.T) {
	for _, tt := range downgrades() {
		start := func(t *testing.T) (*roomFixture, *voices, Channel, Principal) {
			f := newRoomFixture(t)
			v := voicesOf(f.s)
			if tt.setup != nil {
				tt.setup(f, Channel{})
			}
			room := f.room(f.alice, "den")
			// opr is an operator, whose permissions no row takes but one, and
			// sam a member.
			sam := f.inRoom(room, "sam")
			v.joined(room, f.alice, sam)
			return f, v, room, sam
		}
		t.Run(tt.name, func(t *testing.T) {
			f, v, room, sam := start(t)
			if err := tt.do(f, room); err != nil {
				t.Fatal(err)
			}
			want, detail := sam, fmt.Sprintf("from=principal:%d to=principal:%d reason=%s", f.alice.ID, sam.ID, tt.reason)
			if tt.all {
				want, detail = Principal{}, fmt.Sprintf("from=principal:%d to=none reason=none_eligible", f.alice.ID)
			}
			f.wantOwner(room, want)
			if got := f.ownerChanges(room); !slices.Equal(got, []string{"system " + detail}) {
				t.Errorf("audited %q, want %q", got, detail)
			}
			if f.in(room.ID, f.alice) != tt.stays {
				t.Errorf("the former owner is in the room: %t, want %t", !tt.stays, tt.stays)
			}
			if len(v.told) != 1 || v.told[0].From != f.alice.ID || v.told[0].To != want.ID || v.told[0].ChannelID != room.ID {
				t.Errorf("announced %+v, want the one change", v.told)
			}
		})
		// One transaction: a room that cannot be passed on stops the write.
		t.Run(tt.name+"/in one transaction", func(t *testing.T) {
			f, v, room, _ := start(t)
			f.exec(`CREATE TRIGGER fail_owner BEFORE INSERT ON audit_events WHEN NEW.action = 'temporary_room_owner_changed'
				BEGIN SELECT RAISE(ABORT, 'no owner change'); END`)
			before := f.written() + memberDump(t, f.s)
			if err := tt.do(f, room); err == nil || !strings.Contains(err.Error(), "no owner change") {
				t.Fatalf("err = %v, want the failed change of owner's", err)
			}
			if after := f.written() + memberDump(t, f.s); after != before {
				t.Errorf("something was written:\n%s\nbefore\n%s", after, before)
			}
			f.wantOwner(room, f.alice)
			if len(v.told) != 0 {
				t.Errorf("announced %+v", v.told)
			}
		})
		t.Run(tt.name+"/LiveKit silent", func(t *testing.T) {
			f, v, room, _ := start(t)
			v.joined(room) // nobody is known to be connected
			if err := tt.do(f, room); err != nil {
				t.Fatal(err)
			}
			f.wantOwner(room, Principal{})
		})
	}
	// What takes nothing an owner needs passes nothing on.
	t.Run("other writes", func(t *testing.T) {
		f := newRoomFixture(t)
		v := voicesOf(f.s)
		room := f.room(f.alice, "den")
		sam := f.inRoom(room, "sam")
		v.joined(room, sam)
		f.setCell(schema.PermissionRoleMember, schema.PermShareScreen, false)
		f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, sam.ID, false))
		f.ban(f.lobby.ID, f.bob.ID)
		f.must(f.s.DisablePrincipal(f.ctx, principalActor(f.op.ID), f.bob.ID))
		// The quota bounds one more room, and takes none.
		f.owned(f.s, 0)
		f.setCell(schema.PermissionRoleMember, schema.PermUseCamera, false)
		f.wantOwner(room, f.alice)
		if len(v.told) != 0 || len(f.ownerChanges(room)) != 0 {
			t.Errorf("announced %+v, audited %q", v.told, f.ownerChanges(room))
		}
	})
	t.Run("a dry run", func(t *testing.T) {
		f := newRoomFixture(t)
		v := voicesOf(f.s)
		room := f.room(f.alice, "den")
		doc, err := f.s.Permissions(f.ctx)
		f.must(doc, err)
		f.must(f.s.PutPermissionsDry(f.ctx, principalActor(f.op.ID), f.op.ID, schema.PutPermissionsRequestV1{
			Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: schema.PermCreateTemporaryRooms, Role: schema.PermissionRoleMember}}}, f.now))
		_, _, err = f.s.SetVoiceAllowedDry(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, false)
		f.must(nil, err)
		f.wantOwner(room, f.alice)
		if len(v.told) != 0 {
			t.Errorf("announced %+v", v.told)
		}
	})
}

// TestLobbyBanPassesOnEveryRoom: a ban from the lobby takes every room the
// person owns there, each to somebody under the quota.
func TestLobbyBanPassesOnEveryRoom(t *testing.T) {
	f := newRoomFixture(t)
	v := voicesOf(f.s)
	f.owned(f.s, 2)
	one, two := f.room(f.alice, "one"), f.room(f.alice, "two")
	f.owned(f.s, 1)
	sam := f.inRoom(one, "sam")
	f.must(f.s.AddChannelMember(f.ctx, "system", two.ID, sam.ID, 0))
	tia := f.inRoom(two, "tia")
	v.joined(one, f.alice, sam)
	v.joined(two, f.alice, sam, tia)
	res := f.ban(f.lobby.ID, f.alice.ID)
	if !slices.Equal(res.Rooms, []int64{one.ID, two.ID}) {
		t.Errorf("rooms = %v", res.Rooms)
	}
	f.wantOwner(one, sam)
	f.wantOwner(two, tia) // sam is at the quota with the first
	if len(v.told) != 2 {
		t.Errorf("announced %+v, want two changes", v.told)
	}
}

// TestFillTemporaryRoomOwner: a room without an owner goes to the first person
// in it who may have it, and never back to who had it last by itself.
func TestFillTemporaryRoomOwner(t *testing.T) {
	f := newRoomFixture(t)
	v := voicesOf(f.s)
	room := f.room(f.alice, "den")
	fill := func(want Principal) {
		t.Helper()
		before := len(f.auditOf(room.ID, 0))
		change, ok, err := f.s.FillTemporaryRoomOwner(f.ctx, room.ID, f.now)
		if err != nil || ok != (want.ID != 0) || change.To != want.ID {
			t.Fatalf("fill = %+v, %t, %v; want %d", change, ok, err, want.ID)
		}
		f.wantOwner(room, want)
		if wrote := len(f.auditOf(room.ID, 0)) > before; wrote != ok {
			t.Errorf("wrote to the trail: %t, want %t", wrote, ok)
		}
	}
	f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.alice.ID, false))
	f.wantOwner(room, Principal{})
	fill(Principal{}) // nobody is there

	// alice may use voice again and is back: the room does not return to her.
	f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.alice.ID, true))
	v.joined(room, f.alice)
	fill(Principal{})
	// Somebody who may not is no owner; when they may, they are.
	sam := f.inRoom(room, "sam")
	f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, sam.ID, false))
	v.joined(room, f.alice, sam)
	fill(Principal{})
	f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, sam.ID, true))
	fill(sam)
	if got := f.ownerChanges(room); got[len(got)-1] != fmt.Sprintf("system from=none to=principal:%d reason=filled", sam.ID) {
		t.Errorf("audited %q", got)
	}
	// alice is an ordinary participant, and so is an ordinary candidate once
	// another person had the room.
	f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, sam.ID, false))
	f.wantOwner(room, f.alice)
	if got := f.ownerChanges(room); got[len(got)-1] != fmt.Sprintf("system from=principal:%d to=principal:%d reason=owner_ineligible", sam.ID, f.alice.ID) {
		t.Errorf("audited %q", got)
	}
}

// TestReassignTemporaryRoom is PUT /v1/temporary-rooms/{id}/owner at the
// store: who may say who owns a room, and that they get no further than the
// rules of any other change.
func TestReassignTemporaryRoom(t *testing.T) {
	type pick = func(f *roomFixture, sam Principal) int64
	id := func(p func(f *roomFixture) Principal) pick {
		return func(f *roomFixture, _ Principal) int64 { return p(f).ID }
	}
	alice, bob := id(func(f *roomFixture) Principal { return f.alice }), id(func(f *roomFixture) Principal { return f.bob })
	opr, mgr := id(func(f *roomFixture) Principal { return f.opr }), id(func(f *roomFixture) Principal { return f.mgr })
	sam := func(_ *roomFixture, sam Principal) int64 { return sam.ID }
	refused, not := isErr(ErrManagerRefused), isErr(ErrTemporaryRoomNotAllowed)
	for _, tt := range []struct {
		name      string
		actor, to pick
		setup     func(f *roomFixture, v *voices, room Channel, sam Principal)
		want      func(error) bool // reassigned when nil
		same      bool             // nothing to write
	}{
		{name: "a holder of manage_channels", actor: opr, to: sam},
		{name: "a manager of the lobby who is not in the room", actor: mgr, to: sam},
		{name: "a manager of the lobby, with no owner", actor: mgr, to: sam, setup: func(f *roomFixture, v *voices, _ Channel, _ Principal) {
			v.in = map[int64][]RoomParticipant{}
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.alice.ID, false))
		}},
		{name: "back to the first owner", actor: mgr, to: alice, setup: func(f *roomFixture, _ *voices, room Channel, sam Principal) {
			_, _, err := f.s.ReassignTemporaryRoom(f.ctx, "system", 0, room.ID, sam.ID, f.now)
			f.must(nil, err)
		}},
		{name: "who owns it already", actor: mgr, to: alice, same: true},
		{name: "the room's owner", actor: alice, to: sam, want: refused},
		{name: "a person in the room, for themselves", actor: sam, to: sam, want: refused},
		{name: "a stranger", actor: bob, to: sam, want: refused},
		{name: "an operator without manage_channels", actor: opr, to: sam, want: refused, setup: func(f *roomFixture, _ *voices, _ Channel, _ Principal) {
			f.setCell(schema.PermissionRoleOperator, schema.PermManageChannels, false)
		}},
		{name: "a manager of the lobby, for themselves outside the room", actor: mgr, to: mgr, want: not},
		{name: "someone in the room and not in its voice", actor: mgr, to: sam, want: not, setup: func(_ *roomFixture, v *voices, room Channel, _ Principal) { v.joined(room) }},
		{name: "someone in its voice who may not", actor: mgr, to: sam, want: not, setup: func(f *roomFixture, _ *voices, _ Channel, sam Principal) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, sam.ID, false))
		}},
		{name: "someone over the quota", actor: opr, to: sam, want: not, setup: func(f *roomFixture, _ *voices, _ Channel, sam Principal) { f.room(sam, "another") }},
		{name: "nobody", actor: opr, to: func(*roomFixture, Principal) int64 { return 0 }, want: not},
		{name: "an id nobody has", actor: opr, to: func(*roomFixture, Principal) int64 { return 9999 }, want: not},
		{name: "a closed room", actor: opr, to: sam, want: isErr(ErrChannelArchived), setup: func(f *roomFixture, _ *voices, room Channel, _ Principal) { f.close(room) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			v := voicesOf(f.s)
			room := f.room(f.alice, "den")
			who := f.inRoom(room, "sam")
			v.joined(room, f.alice, who)
			if tt.setup != nil {
				tt.setup(f, v, room, who)
				if len(v.in) == 0 {
					v.joined(room, f.alice, who)
				}
			}
			from, before := f.mustChannel(room.ID).RoomOwnerID, f.written()
			actor, to := tt.actor(f, who), tt.to(f, who)
			change, changed, err := f.s.ReassignTemporaryRoom(f.ctx, principalActor(actor), actor, room.ID, to, f.now)
			if tt.want != nil || tt.same {
				if tt.same && err != nil || !tt.same && !tt.want(err) || changed {
					t.Fatalf("reassign = %+v, %t, %v", change, changed, err)
				}
				if after := f.written(); after != before {
					t.Errorf("it wrote %s, before %s", after, before)
				}
				return
			}
			if err != nil || !changed || change != (RoomOwnerChange{room.ID, from, to, schema.TemporaryRoomOwnerReassigned}) {
				t.Fatalf("reassign = %+v, %t, %v", change, changed, err)
			}
			f.wantOwner(room, Principal{ID: to})
			got := f.ownerChanges(room)
			if want := fmt.Sprintf("principal:%d from=%s to=principal:%d reason=reassigned", actor, roomOwnerName(from), to); got[len(got)-1] != want {
				t.Errorf("audited %q, want %q last", got, want)
			}
		})
	}
	t.Run("an ordinary channel", func(t *testing.T) {
		f := newRoomFixture(t)
		if _, _, err := f.s.ReassignTemporaryRoom(f.ctx, "system", f.op.ID, f.lobby.ID, f.bob.ID, f.now); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("an agent that manages the lobby", func(t *testing.T) {
		f := newRoomFixture(t)
		v := voicesOf(f.s)
		room, bot := f.room(f.alice, "den"), f.agent()
		who := f.inRoom(room, "sam")
		v.joined(room, who)
		f.exec("INSERT INTO channel_members (channel_id, principal_id, created_at, manages) VALUES (?, ?, 0, 1)", f.lobby.ID, bot.ID)
		if _, _, err := f.s.ReassignTemporaryRoom(f.ctx, principalActor(bot.ID), bot.ID, room.ID, who.ID, f.now); !errors.Is(err, ErrManagerRefused) {
			t.Errorf("err = %v", err)
		}
	})
}

// TestOwnerlessRoomManagers: while a room has no owner the managers of its
// lobby manage it, and get no way into it, for themselves or for anyone
// (ADR-014 A3; 03 §6.7). With an owner, they manage nothing there.
func TestOwnerlessRoomManagers(t *testing.T) {
	name := "attic"
	three := int64(3)
	open, shut := visibleRoom, invitedRoom
	update := func(req schema.PutTemporaryRoomRequestV1) func(f *roomFixture, room Channel, by Principal) error {
		return func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.UpdateTemporaryRoom(f.ctx, principalActor(by.ID), room.ID, req, f.now, ChannelRenameOptions{CallerID: by.ID})
			return err
		}
	}
	for _, tt := range []struct {
		name string
		do   func(f *roomFixture, room Channel, by Principal) error
		// lets is whether the act lets somebody in; those the lobby's
		// managers may never do.
		lets bool
	}{
		{name: "renames it", do: update(schema.PutTemporaryRoomRequestV1{Name: &name})},
		{name: "sets its capacity", do: update(schema.PutTemporaryRoomRequestV1{Capacity: &three})},
		{name: "makes it invite-only", do: update(schema.PutTemporaryRoomRequestV1{Access: &shut})},
		{name: "opens it", lets: true, do: func(f *roomFixture, room Channel, by Principal) error {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", room.ID)
			return update(schema.PutTemporaryRoomRequestV1{Access: &open})(f, room, by)
		}},
		{name: "opens it, with a capacity they may set", lets: true, do: func(f *roomFixture, room Channel, by Principal) error {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", room.ID)
			return update(schema.PutTemporaryRoomRequestV1{Access: &open, Capacity: &three})(f, room, by)
		}},
		{name: "adds a person", lets: true, do: func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.PutChannelMember(f.ctx, principalActor(by.ID), room.ID, f.bob.ID, by.ID, nil)
			return err
		}},
		{name: "adds a person by name", lets: true, do: func(f *roomFixture, room Channel, by Principal) error {
			_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(by.ID), room.ID, by.ID, MemberTarget{ID: f.bob.ID}, nil, false)
			return err
		}},
		{name: "adds themselves", lets: true, do: func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.PutChannelMember(f.ctx, principalActor(by.ID), room.ID, by.ID, by.ID, nil)
			return err
		}},
		{name: "removes a person", do: func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.RemoveChannelMember(f.ctx, principalActor(by.ID), room.ID, f.sam(), by.ID)
			return err
		}},
		{name: "bans a person", do: func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.BanChannelMember(f.ctx, principalActor(by.ID), room.ID, f.sam(), by.ID)
			return err
		}},
		{name: "lifts a ban a manager made", do: func(f *roomFixture, room Channel, by Principal) error {
			f.exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 0)", room.ID, f.bob.ID, by.ID)
			_, err := f.s.UnbanChannelMember(f.ctx, principalActor(by.ID), room.ID, f.bob.ID, by.ID)
			return err
		}},
		{name: "lists the bans", do: func(f *roomFixture, room Channel, by Principal) error {
			_, err := f.s.ListChannelBans(f.ctx, room.ID, by.ID)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, by := range []struct {
				name      string
				who       func(f *roomFixture) Principal
				ownerless bool
				may       bool
			}{
				{"a lobby manager, no owner", func(f *roomFixture) Principal { return f.mgr }, true, !tt.lets},
				{"a lobby manager, an owner", func(f *roomFixture) Principal { return f.mgr }, false, false},
				{"a holder of manage_channels, no owner", func(f *roomFixture) Principal { return f.opr }, true, true},
				{"another member of the lobby, no owner", func(f *roomFixture) Principal { return f.person("dee") }, true, false},
			} {
				t.Run(by.name, func(t *testing.T) {
					f := newRoomFixture(t)
					room := f.room(f.alice, "den")
					f.inRoom(room, "sam")
					if by.ownerless {
						f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.alice.ID, false))
						f.wantOwner(room, Principal{})
					}
					who := by.who(f)
					err := tt.do(f, room, who)
					if by.may && err != nil || !by.may && !errors.Is(err, ErrManagerRefused) && !errors.Is(err, ErrNotMember) {
						t.Errorf("err = %v, allowed %t", err, by.may)
					}
					if !by.may && f.in(room.ID, who) {
						t.Error("they are in the room")
					}
				})
			}
		})
	}
	t.Run("a closed room", func(t *testing.T) {
		f := newRoomFixture(t)
		room := f.room(f.alice, "den")
		f.close(room)
		if _, err := f.s.ListChannelBans(f.ctx, room.ID, f.mgr.ID); !errors.Is(err, ErrManagerRefused) {
			t.Errorf("the bans of a closed room, for a lobby manager: %v", err)
		}
	})
}

// TestRoomOwnerRaces settles each pair of writes that meet, from two
// connections to one database: whatever the order, the room is with one person
// who may own it, or with nobody, and nobody is over the quota.
func TestRoomOwnerRaces(t *testing.T) {
	const tries = 25
	ctx := context.Background()
	meet := func(t *testing.T, acts ...func() error) {
		t.Helper()
		errs := make([]error, len(acts))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, act := range acts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = act()
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("act %d = %v", i, err)
			}
		}
	}
	setup := func(t *testing.T) (*roomFixture, *Store, *voices) {
		path := newTestDBPath(t)
		f := newRoomFixtureAt(t, path)
		other := openTestStoreAt(t, path)
		f.exec("UPDATE permission_limits SET value = 100 WHERE name = ?", schema.LimitTemporaryRoomCreationsPerHour)
		return f, other, voicesOf(f.s, other)
	}
	pass := func(s *Store, room Channel, from Principal, now time.Time) func() error {
		return func() error {
			_, _, err := s.PassOnTemporaryRoom(ctx, room.ID, from.ID, now, away)
			return err
		}
	}

	// The chosen person leaves, is banned, or loses the permission.
	for _, tt := range []struct {
		name string
		act  func(f *roomFixture, s *Store, room Channel, sam Principal) error
	}{
		{"the chosen one leaves", func(f *roomFixture, s *Store, room Channel, sam Principal) error {
			return s.LeaveChannel(ctx, room.ID, sam.ID, f.now)
		}},
		{"the chosen one is banned", func(f *roomFixture, s *Store, _ Channel, sam Principal) error {
			_, err := s.BanChannelMember(ctx, "system", f.lobby.ID, sam.ID, f.op.ID)
			return err
		}},
		{"the chosen one is stopped", func(_ *roomFixture, s *Store, _ Channel, sam Principal) error {
			_, err := s.SetVoiceAllowed(ctx, "system", 0, sam.ID, false)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, other, v := setup(t)
			for i := range tries {
				f.now = f.now.Add(2 * time.Hour)
				room := f.room(f.alice, fmt.Sprintf("den %d", i))
				sam, tia := f.inRoom(room, fmt.Sprintf("sam-%d", i)), f.inRoom(room, fmt.Sprintf("tia-%d", i))
				v.joined(room, sam, tia)
				meet(t, pass(f.s, room, f.alice, f.now), func() error { return tt.act(f, other, room, sam) })
				f.wantOwner(room, tia)
				f.close(room)
			}
		})
	}
	t.Run("the cell is taken", func(t *testing.T) {
		f, other, v := setup(t)
		for i := range tries {
			f.now = f.now.Add(2 * time.Hour)
			room := f.room(f.alice, fmt.Sprintf("den %d", i))
			v.joined(room, f.inRoom(room, fmt.Sprintf("sam-%d", i)))
			doc, err := f.s.Permissions(ctx)
			f.must(doc, err)
			meet(t, pass(f.s, room, f.alice, f.now), func() error {
				_, err := other.PutPermissions(ctx, principalActor(f.op.ID), f.op.ID, schema.PutPermissionsRequestV1{
					Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: schema.PermCreateTemporaryRooms, Role: schema.PermissionRoleMember}}}, f.now)
				return err
			})
			f.wantOwner(room, Principal{})
			f.close(room)
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, true)
		}
	})
	// The owner comes back: before the commit they keep the room, after it
	// they do not get it back.
	t.Run("the owner returns", func(t *testing.T) {
		f, other, v := setup(t)
		for i := range tries {
			f.now = f.now.Add(2 * time.Hour)
			room := f.room(f.alice, fmt.Sprintf("den %d", i))
			sam := f.inRoom(room, fmt.Sprintf("sam-%d", i))
			v.joined(room, sam)
			var back, asked sync.Mutex // back guards returned
			returned, stayed := false, false
			_ = asked.TryLock()
			meet(t, func() error {
				_, ok, err := other.PassOnTemporaryRoom(ctx, room.ID, f.alice.ID, f.now, func() bool {
					back.Lock()
					defer back.Unlock()
					return !returned
				})
				stayed = !ok
				return err
			}, func() error {
				back.Lock()
				returned = true
				back.Unlock()
				v.joined(room, sam, f.alice)
				return nil
			})
			if stayed {
				f.wantOwner(room, f.alice)
			} else {
				f.wantOwner(room, sam)
				if _, ok, err := f.s.PassOnTemporaryRoom(ctx, room.ID, f.alice.ID, f.now, away); ok || err != nil {
					t.Errorf("passed on twice: %t, %v", ok, err)
				}
			}
			f.close(room)
		}
	})
	// Two rooms pass on to the same person, who may own one.
	t.Run("one place under the quota", func(t *testing.T) {
		f, other, v := setup(t)
		for i := range tries {
			f.now = f.now.Add(2 * time.Hour)
			one, two := f.room(f.alice, fmt.Sprintf("one %d", i)), f.room(f.bob, fmt.Sprintf("two %d", i))
			sam := f.inRoom(one, fmt.Sprintf("sam-%d", i))
			f.must(f.s.AddChannelMember(ctx, "system", two.ID, sam.ID, 0))
			v.joined(one, sam)
			v.joined(two, sam)
			meet(t, pass(f.s, one, f.alice, f.now), pass(other, two, f.bob, f.now))
			owners := []int64{f.mustChannel(one.ID).RoomOwnerID, f.mustChannel(two.ID).RoomOwnerID}
			slices.Sort(owners)
			if !slices.Equal(owners, []int64{0, sam.ID}) {
				t.Errorf("the owners are %v, want sam (%d) once and nobody", owners, sam.ID)
			}
			f.close(one)
			f.close(two)
		}
	})
	t.Run("the room ends", func(t *testing.T) {
		f, other, v := setup(t)
		for i := range tries {
			f.now = f.now.Add(2 * time.Hour)
			room := f.room(f.alice, fmt.Sprintf("den %d", i))
			sam := f.inRoom(room, fmt.Sprintf("sam-%d", i))
			v.joined(room, sam)
			before := len(f.ownerChanges(room))
			meet(t, pass(f.s, room, f.alice, f.now), func() error {
				_, _, err := other.EndTemporaryRoom(ctx, principalActor(f.op.ID), f.op.ID, room.ID, f.now)
				return err
			})
			if ch := f.mustChannel(room.ID); !ch.Archived() || ch.RoomOwnerID != 0 {
				t.Errorf("the room is %+v, want it closed and nobody's", ch)
			}
			// A change of owner is never after the close in the trail.
			closed := false
			for _, line := range f.auditOf(room.ID, 0) {
				if closed && strings.Contains(line, schema.AuditActionTemporaryRoomOwnerChanged) {
					t.Errorf("a closed room was passed on: %q", line)
				}
				closed = closed || strings.Contains(line, schema.AuditActionTemporaryRoomClosed)
			}
			if n := len(f.ownerChanges(room)) - before; n > 1 {
				t.Errorf("%d changes of owner", n)
			}
		}
	})
}

// BenchmarkCellTakesEveryRoom is the longest a write holds the lock for the
// owners of rooms: the member cell of create_temporary_rooms goes, every room
// is owned by a member, and everyone in it is asked before the one who may.
// ms/settle is what the change of owners adds to the write.
func BenchmarkCellTakesEveryRoom(b *testing.B) {
	for _, size := range []struct{ rooms, people int }{{20, 25}, {100, 25}, {200, 100}} {
		b.Run(fmt.Sprintf("%d rooms of %d", size.rooms, size.people), func(b *testing.B) {
			ctx := context.Background()
			s, err := Open(ctx, filepath.Join(b.TempDir(), "conch.db"))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = s.Close() })
			exec := func(query string, args ...any) {
				b.Helper()
				if _, err := s.db.ExecContext(ctx, query, args...); err != nil {
					b.Fatal(err)
				}
			}
			if _, _, _, err := s.BootstrapOperator(ctx, "root"); err != nil {
				b.Fatal(err)
			}
			lobby, err := s.CreateChannel(ctx, "lounge")
			if err != nil {
				b.Fatal(err)
			}
			v := voicesOf(s)
			var rooms []Channel
			for r := range size.rooms {
				ch, err := s.CreateChannel(ctx, fmt.Sprintf("room %d", r))
				if err != nil {
					b.Fatal(err)
				}
				in := make([]Principal, size.people)
				for i := range in {
					if in[i], err = s.CreatePrincipal(ctx, PrincipalHuman, fmt.Sprintf("p-%d-%d", r, i)); err != nil {
						b.Fatal(err)
					}
					exec("INSERT INTO channel_members (channel_id, principal_id, created_at, can_decide, manages) VALUES (?, ?, 0, 0, 0), (?, ?, 0, 0, ?)",
						lobby.ID, in[i].ID, ch.ID, in[i].ID, i == 0)
				}
				// The last to be asked is an operator, who keeps the permission.
				exec("UPDATE principals SET role = 'operator' WHERE id = ?", in[len(in)-1].ID)
				exec("UPDATE channels SET visibility = 'public', temporary = 1, lobby_id = ?, room_owner_id = ? WHERE id = ?", lobby.ID, in[0].ID, ch.ID)
				v.joined(ch, in...)
				rooms = append(rooms, ch)
			}
			undo := errors.New("undo")
			var took time.Duration
			for b.Loop() {
				err := s.withImmediateTx(ctx, func(tx execer) error {
					if err := s.settleManyForTest(ctx, tx, &took, len(rooms)); err != nil {
						return err
					}
					return undo
				})
				if !errors.Is(err, undo) {
					b.Fatal(err)
				}
			}
			b.ReportMetric(float64(took.Microseconds())/1000/float64(b.N), "ms/settle")
		})
	}
}

// settleManyForTest settles after the cell is taken, and adds the time to took.
func (s *Store) settleManyForTest(ctx context.Context, tx execer, took *time.Duration, want int) error {
	if _, err := tx.ExecContext(ctx, "UPDATE role_permissions SET granted = 0 WHERE role = 'member' AND permission = ?", schema.PermCreateTemporaryRooms); err != nil {
		return err
	}
	var moved []RoomOwnerChange
	start := time.Now()
	err := s.settleRoomOwnersTx(ctx, tx, &moved, start)
	*took += time.Since(start)
	if err == nil && (len(moved) != want || slices.ContainsFunc(moved, func(c RoomOwnerChange) bool { return c.To == 0 })) {
		err = fmt.Errorf("%d rooms moved, want %d, each to somebody", len(moved), want)
	}
	return err
}

// roomOwnerFacts are the writes of what an owner of a temporary room needs, or
// of who owns it.
var roomOwnerFacts = regexp.MustCompile(`(?i)` + strings.Join([]string{
	"UPDATE\\s+principals(?:\\s+AS\\s+\\w+)?\\s+SET\\s[^\"`]*?\\b(?:role|owner|kind|disabled_at|hidden_at|voice_allowed)\\s*=",
	"(?:INSERT\\s+(?:OR\\s+\\w+\\s+)?INTO|REPLACE\\s+INTO|UPDATE|DELETE\\s+FROM)\\s+role_permissions",
	"DELETE\\s+FROM\\s+(?:channel_members|principals)\\b",
	"(?:INSERT\\s+(?:OR\\s+\\w+\\s+)?INTO|UPDATE)\\s+channel_bans",
	"UPDATE\\s+channels\\s+SET\\s[^\"`]*?\\b(?:room_owner_id|lobby_id)\\s*=",
}, "|"))

// settlesOwners marks a function that calls settleRoomOwnersTx, or
// roomOwnerBannedTx, itself.
const settlesOwners = "settles"

// roomOwnerWriters is every function that writes one of roomOwnerFacts, and
// every function that calls one of those writers inside a transaction it does
// not end, up to the one that owns the transaction. Each says who settles the
// ownership: settlesOwners, or in words why nothing is to be settled.
//
// A new writer, or a new caller, fails TestRoomOwnerFactWriters until it is
// added here. Before you add it: if it can take from a person their account,
// their role, use_voice, create_temporary_rooms or their place in a lobby or a
// room, call Store.settleRoomOwnersTx at the end of the same transaction,
// announce the changes after the commit, and give it a row in downgrades.
var roomOwnerWriters = map[string]string{
	// The writers.
	"voice_permission.go setVoiceAllowedTx":                 "its caller",
	"roles.go setRoleTx":                                    "its caller",
	"disable.go disablePrincipalTx":                         "its callers",
	"profiles.go writeMemberCellsTx":                        "its callers' callers",
	"permissions.go putPermissionsTx":                       "its caller",
	"members.go removeChannelMemberTx":                      "its callers",
	"hide.go HidePrincipal":                                 settlesOwners,
	"bans.go BanChannelMember":                              "lobbyBanRoomsTx",
	"disable.go EnablePrincipal":                            "gives an account back",
	"temporary_room_owner.go setRoomOwnerTx":                "is the change itself",
	"temporary_room_lifecycle.go closeTemporaryRoomTx":      "a closed room has no owner, and removes its own members only",
	"permissions.go initializePermissions":                  "the first document of a database; its rows are the defaults",
	"setup_choice_migration.go freezePermissions":           "a migration that keeps what the server has",
	"camera_default.go pinCameraOff":                        "a migration, of use_camera",
	"temporary_rooms_default.go pinTemporaryRoomsWithVoice": "a migration from before any room",
	"store.go ?":                             "migrations from before any room",
	"temporary_rooms.go CreateTemporaryRoom": "makes the room, and its owner",
	"community.go migrateToCommunity":        "a migration from before any room",

	// The callers.
	"voice_permission.go setVoiceAllowed":         settlesOwners,
	"roles.go SetRole":                            settlesOwners,
	"disable.go DisablePrincipal":                 settlesOwners,
	"sponsors.go pauseAgentsOfLostSponsorTx":      "disables agents, which own no room",
	"profiles.go putProfileTx":                    "putPermissions, through putPermissionsTx",
	"setup_choice.go chooseSetupTx":               "its callers",
	"setup_choice.go ChooseSetup":                 settlesOwners,
	"roles.go BootstrapOperatorWith":              settlesOwners,
	"permissions.go putPermissions":               settlesOwners,
	"members.go RemoveChannelMember":              settlesOwners,
	"channels_self.go LeaveChannel":               settlesOwners,
	"bans.go cleanMembershipTx":                   "its callers",
	"hide.go removeAllMembershipsTx":              "its callers",
	"bans.go UnbanChannelMember":                  "clears what is left of someone banned, who owns nothing there",
	"temporary_room_access.go banFromRoomTx":      settlesOwners,
	"temporary_room_access.go lobbyBanRoomsTx":    settlesOwners,
	"temporary_room_access.go switchRoomAccessTx": "banFromRoomTx",
	"guests.go endGuestVisitTx":                   "a guest owns no room",
	"temporary_rooms.go UpdateTemporaryRoom":      "switchRoomAccessTx, and announces",
}

// roomOwnerWritersEnd are the writers whose callers have nothing to decide: a
// closed room has no owner, the change of owner is the change itself, and
// guests and agents own no room.
var roomOwnerWritersEnd = []string{"closeTemporaryRoomTx", "setRoomOwnerTx", "endGuestVisitTx", "pauseAgentsOfLostSponsorTx"}

// TestRoomOwnerFactWriters is the guard of item 6 of issue #3237, in the
// manner of TestChannelStateWriters: a write that can take a room from its
// owner is not added without a decision on who gets the room.
//
// It reads the text of the statements, so it doesn't see one whose table or
// column name is put together from pieces, or comes in as an argument, nor a
// write by a trigger or a foreign key. Whoever writes such a one must think of
// settleRoomOwnersTx without its help.
func TestRoomOwnerFactWriters(t *testing.T) {
	type function struct{ file, name, body string }
	var functions []function
	head := regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)`)
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path) //nolint:gosec // G304: a path the walk of this module found
			if err != nil {
				return err
			}
			at := head.FindAllSubmatchIndex(src, -1)
			// What stands before the first function: constants and variables.
			first := len(src)
			if len(at) > 0 {
				first = at[0][0]
			}
			functions = append(functions, function{filepath.Base(path), "?", string(src[:first])})
			for i, loc := range at {
				end := len(src)
				if i+1 < len(at) {
					end = at[i+1][0]
				}
				functions = append(functions, function{filepath.Base(path), string(src[loc[2]:loc[3]]), string(src[loc[0]:end])})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// The writers, then whoever calls a function that ends in Tx and is in
	// the list already, which runs in its caller's transaction.
	got := map[string]string{}
	var spread []string
	add := func(f function) {
		key := f.file + " " + f.name
		if _, seen := got[key]; seen {
			return
		}
		got[key] = ""
		if regexp.MustCompile(`settleRoomOwnersTx\(|roomOwnerBannedTx\(`).MatchString(f.body) {
			got[key] = settlesOwners
		}
		if strings.HasSuffix(f.name, "Tx") {
			spread = append(spread, f.name)
		}
	}
	for _, f := range functions {
		if roomOwnerFacts.MatchString(f.body) {
			add(f)
		}
	}
	for len(spread) > 0 {
		call := regexp.MustCompile(`\b` + spread[0] + `\(`)
		callee := spread[0]
		spread = spread[1:]
		if slices.Contains(roomOwnerWritersEnd, callee) {
			continue
		}
		for _, f := range functions {
			if f.name != callee && call.MatchString(stripComments(f.body)) {
				add(f)
			}
		}
	}
	want := map[string]string{}
	for key, why := range roomOwnerWriters {
		if why != settlesOwners {
			why = ""
		}
		want[key] = why
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("%s can take a temporary room's owner what an owner needs, or calls what does, and roomOwnerWriters says nothing of it", key)
		} else if want[key] == settlesOwners && got[key] != settlesOwners {
			t.Errorf("%s is listed as settling who owns a room, and does not call settleRoomOwnersTx", key)
		}
	}
	for key := range want {
		if _, ok := got[key]; !ok {
			t.Errorf("roomOwnerWriters names %s, which writes none of the facts now: take it out", key)
		}
	}
}

// stripComments takes the line comments out of src.
func stripComments(src string) string {
	return regexp.MustCompile(`(?m)//.*$`).ReplaceAllString(src, "")
}
