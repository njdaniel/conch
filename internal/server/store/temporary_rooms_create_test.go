package store

import (
	"context"
	"errors"
	"fmt"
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

// Issue #3234 (Permissions V2 B3e): making a temporary room, and what its
// owner may and may not do.

// roomFixture is an inviteFixture whose feature is on, whose channel "lobby"
// is a lobby with alice, bob, the owner root, an operator and a lobby manager
// in it, and whose members hold create_temporary_rooms.
type roomFixture struct {
	*inviteFixture
	opr, mgr Principal
}

func newRoomFixture(t *testing.T) *roomFixture {
	t.Helper()
	return newRoomFixtureAt(t, newTestDBPath(t))
}

func newRoomFixtureAt(t *testing.T, path string) *roomFixture {
	t.Helper()
	f := &roomFixture{inviteFixture: newInviteFixtureAt(t, path)}
	owner := principalActor(f.op.ID)
	yes := true
	f.must(f.s.PutTemporaryRoomSettings(f.ctx, owner, f.op.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &yes}, f.now))
	f.must(f.s.ChannelSettings(f.ctx, owner, f.op.ID, f.lobby.ID, ChannelSettingsChange{TemporaryRoomLobby: &yes}, f.now))
	f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, true)
	for _, p := range []struct {
		dst  *Principal
		name string
	}{{&f.opr, "opr"}, {&f.mgr, "mgr"}} {
		made, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, p.name)
		if err != nil {
			t.Fatal(err)
		}
		*p.dst = made
	}
	f.must(f.s.SetRole(f.ctx, owner, f.op.ID, f.opr.ID, RoleOperator, nil))
	for _, p := range []Principal{f.op, f.alice, f.bob, f.opr, f.mgr} {
		f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, p.ID, 0))
	}
	f.must(f.s.SetChannelMemberManages(f.ctx, owner, f.lobby.ID, f.mgr.ID, true))
	return f
}

// must fails the test when a set-up call did; its other value is not needed.
func (f *roomFixture) must(_ any, err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *roomFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.ExecContext(f.ctx, query, args...); err != nil {
		f.t.Fatalf("%s: %v", query, err)
	}
}

// setCell sets one cell of the permissions document, as the owner.
func (f *roomFixture) setCell(role schema.PermissionRole, perm schema.Permission, granted bool) {
	f.t.Helper()
	doc, err := f.s.Permissions(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	f.must(f.s.PutPermissions(f.ctx, principalActor(f.op.ID), f.op.ID, schema.PutPermissionsRequestV1{
		Revision: doc.Revision, Changes: []schema.PermissionChangeV1{{Permission: perm, Role: role, Granted: granted}}}, f.now))
}

// create makes a room from the lobby as p, now.
func (f *roomFixture) create(p Principal, req schema.CreateTemporaryRoomRequestV1) (Channel, error) {
	return f.s.CreateTemporaryRoom(f.ctx, p.ID, f.lobby.Name, true, req, f.now)
}

// room makes a room of p's, named name, and adds the others to it as a
// joiner's row would be written.
func (f *roomFixture) room(p Principal, name string, others ...Principal) Channel {
	f.t.Helper()
	room, err := f.create(p, schema.CreateTemporaryRoomRequestV1{Name: name})
	if err != nil {
		f.t.Fatalf("create %s: %v", name, err)
	}
	for _, o := range others {
		f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, o.ID, 0))
	}
	return room
}

// owned lets one person own n rooms at once on s: the community's limit, and
// the host's ceiling over it.
func (f *roomFixture) owned(s *Store, n int) {
	f.t.Helper()
	s.SetLimitCeilings(LimitCeilings{schema.LimitTemporaryRoomsOwnedPerPerson: BoundOf(int64(n))})
	f.storeLimit(schema.LimitTemporaryRoomsOwnedPerPerson, n)
}

// close ends a room as the owner of the server.
func (f *roomFixture) close(room Channel) {
	f.t.Helper()
	if _, ok, err := f.s.EndTemporaryRoom(f.ctx, principalActor(f.op.ID), f.op.ID, room.ID, f.now); err != nil || !ok {
		f.t.Fatalf("close room %d: %t, %v", room.ID, ok, err)
	}
}

// roomState is everything a creation writes, so a refused one can be shown to
// have written none of it but the hour's count.
func (f *roomFixture) roomState() []any {
	return []any{countRows(f.t, f.s, "channels"), countRows(f.t, f.s, "channel_members"),
		countRows(f.t, f.s, "audit_events"), countRows(f.t, f.s, "temporary_room_creations")}
}

// auditOf is each audit row of the channel written since from, as "actor
// action detail".
func (f *roomFixture) auditOf(id int64, from int) []string {
	f.t.Helper()
	events, err := f.s.ListAuditEvents(f.ctx, 0, 1000)
	if err != nil {
		f.t.Fatal(err)
	}
	var out []string
	for _, e := range events[from:] {
		if e.Subject == channelSubject(id) {
			out = append(out, e.Actor+" "+e.Action+" "+e.Detail)
		}
	}
	return out
}

// quotaRefusal reports whether err refuses a room by limit, named in words.
func quotaRefusal(err error, limit schema.PermissionLimit) bool {
	var refused *TemporaryRoomError
	return errors.As(err, &refused) && errors.Is(err, ErrTemporaryRoomQuota) && strings.HasPrefix(refused.Reason, string(limit)+" is ")
}

// TestCreateTemporaryRoom: what one creation writes, all of it, for a request
// that names everything and for one that names nothing, with and without a
// template.
func TestCreateTemporaryRoom(t *testing.T) {
	four, nine := int64(4), int64(9)
	invited, visible := schema.TemporaryRoomInviteOnly, schema.TemporaryRoomMemberVisible
	for _, tt := range []struct {
		name string
		tmpl *schema.TemporaryRoomTemplateV1
		req  schema.CreateTemporaryRoomRequestV1
		want Channel
	}{
		{"nothing named, no template", nil, schema.CreateTemporaryRoomRequestV1{},
			Channel{Name: "alice's room", Visibility: schema.ChannelPublic, Capacity: 25}},
		{"nothing named, a template", &schema.TemporaryRoomTemplateV1{NamePattern: "Squad {owner}", DefaultAccess: invited, DefaultCapacity: &four}, schema.CreateTemporaryRoomRequestV1{},
			Channel{Name: "Squad alice", Visibility: schema.ChannelPrivate, Capacity: 4}},
		{"everything named, over the template", &schema.TemporaryRoomTemplateV1{NamePattern: "Squad {owner}", DefaultAccess: invited, DefaultCapacity: &four}, schema.CreateTemporaryRoomRequestV1{Name: "den", Access: visible, Capacity: &nine},
			Channel{Name: "den", Visibility: schema.ChannelPublic, Capacity: 9}},
		{"by invitation", nil, schema.CreateTemporaryRoomRequestV1{Access: invited},
			Channel{Name: "alice's room", Visibility: schema.ChannelPrivate, Capacity: 25}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			if tt.tmpl != nil {
				f.must(f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, f.lobby.ID, ChannelSettingsChange{TemporaryRoomTemplate: tt.tmpl}, f.now))
			}
			before := countRows(t, f.s, "audit_events")
			room, err := f.create(f.alice, tt.req)
			if err != nil {
				t.Fatal(err)
			}
			if !room.Temporary || room.LobbyID != f.lobby.ID || room.RoomOwnerID != f.alice.ID || room.Name != tt.want.Name ||
				room.Visibility != tt.want.Visibility || room.Capacity != tt.want.Capacity || room.TemporaryRoomLobby || room.IsDefault || !room.Manages {
				t.Errorf("room = %+v, want %+v of the lobby and alice", room, tt.want)
			}
			stored, err := f.s.ChannelByID(f.ctx, room.ID)
			if err != nil || stored.Name != room.Name || stored.Capacity != room.Capacity || !stored.Temporary {
				t.Errorf("stored = %+v, %v", stored, err)
			}
			if got := tableDump(t, f.s, fmt.Sprintf("SELECT principal_id || '', can_decide || '|' || manages || '|' || via || '|' || added_by FROM channel_members WHERE channel_id = %d", room.ID)); strings.Count(got, "\n") != 1 {
				t.Errorf("members = %v, want alice alone", got)
			}
			var decides, manages int
			var via string
			if err := f.s.db.QueryRow("SELECT can_decide, manages, via FROM channel_members WHERE channel_id = ? AND principal_id = ?", room.ID, f.alice.ID).Scan(&decides, &manages, &via); err != nil {
				t.Fatal(err)
			}
			if decides != 0 || manages != 1 || !schema.ChannelMembershipVia(via).Ordinary() {
				t.Errorf("alice's row: can_decide %d, manages %d, via %q; want 0, 1 and an ordinary one", decides, manages, via)
			}
			alice := principalActor(f.alice.ID)
			access := schema.TemporaryRoomMemberVisible
			if tt.want.Visibility == schema.ChannelPrivate {
				access = invited
			}
			want := []string{
				fmt.Sprintf("%s temporary_room_created lobby=%d owner=%s access=%s capacity=%d name=%q", alice, f.lobby.ID, alice, access, tt.want.Capacity, tt.want.Name),
				fmt.Sprintf("%s member_added principal=%d can_decide=0", alice, f.alice.ID),
				fmt.Sprintf("%s member_manage_granted principal=%d", alice, f.alice.ID),
			}
			if got := f.auditOf(room.ID, before); !slices.Equal(got, want) {
				t.Errorf("audit = %q, want %q", got, want)
			}
			if n := countRows(t, f.s, "temporary_room_creations"); n != 1 {
				t.Errorf("%d creations counted, want 1", n)
			}
		})
	}
}

// TestCreateTemporaryRoomRefusals is the store's refusals, in the order the
// transaction decides them, each writing nothing. The two first cases of a
// pair (off and not a member, say) show which refusal wins.
func TestCreateTemporaryRoomRefusals(t *testing.T) {
	thirty := int64(30)
	perm := func(err error, want schema.Permission) bool {
		var p *PermissionError
		return errors.As(err, &p) && errors.Is(err, ErrPermissionDenied) && p.Permission == want
	}
	is := func(want error) func(error) bool { return func(err error) bool { return errors.Is(err, want) } }
	for _, tt := range []struct {
		name  string
		setup func(f *roomFixture)
		as    func(f *roomFixture) int64 // alice when nil
		lobby string                     // "lobby" when ""
		req   schema.CreateTemporaryRoomRequestV1
		want  func(error) bool
	}{
		{name: "the feature is off", setup: func(f *roomFixture) { f.exec("UPDATE temporary_room_settings SET enabled = 0") }, want: is(ErrTemporaryRoomsOff)},
		{name: "the feature is off, for a caller with nothing else either", setup: func(f *roomFixture) { f.exec("UPDATE temporary_room_settings SET enabled = 0") },
			as: func(*roomFixture) int64 { return 0 }, want: is(ErrTemporaryRoomsOff)},
		{name: "the settings row is gone", setup: func(f *roomFixture) { f.exec("DELETE FROM temporary_room_settings") }, want: func(err error) bool { return err != nil && !errors.Is(err, ErrTemporaryRoomsOff) }},
		{name: "nobody", as: func(*roomFixture) int64 { return 0 }, want: is(ErrNotCommunityMember)},
		{name: "a disabled person", setup: func(f *roomFixture) { f.exec("UPDATE principals SET disabled_at = 1 WHERE id = ?", f.alice.ID) }, want: is(ErrNotCommunityMember)},
		{name: "an agent in the lobby", as: func(f *roomFixture) int64 {
			bot, err := f.s.CreatePrincipal(f.ctx, PrincipalAgent, "bot")
			f.must(bot, err)
			f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, bot.ID, 0))
			return bot.ID
		}, want: is(ErrNotCommunityMember)},
		{name: "no such channel", lobby: "nowhere", want: is(ErrNotFound)},
		{name: "a channel that is no lobby", lobby: "general", want: is(ErrNotFound)},
		{name: "the mark was cleared", setup: func(f *roomFixture) {
			f.exec("UPDATE channels SET temporary_room_lobby = 0 WHERE id = ?", f.lobby.ID)
		}, want: is(ErrNotFound)},
		{name: "a marked channel turned private", setup: func(f *roomFixture) {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", f.lobby.ID)
		}, want: is(ErrNotFound)},
		{name: "a marked channel that was archived", setup: func(f *roomFixture) {
			f.exec("UPDATE channels SET archived_at = 5 WHERE id = ?", f.lobby.ID)
		}, want: is(ErrNotFound)},
		{name: "a marked channel that is itself a room", setup: func(f *roomFixture) {
			f.exec("UPDATE channels SET temporary = 1 WHERE id = ?", f.lobby.ID)
		}, want: is(ErrNotFound)},
		{name: "not in the lobby", setup: func(f *roomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.alice.ID))
		}, want: is(ErrNotFound)},
		{name: "banned from the lobby", setup: func(f *roomFixture) {
			f.must(f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.alice.ID, f.op.ID))
		}, want: is(ErrNotFound)},
		{name: "banned from the lobby, a membership row left behind", setup: func(f *roomFixture) {
			f.must(f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.alice.ID, f.op.ID))
			f.exec("INSERT INTO channel_members (channel_id, principal_id, created_at) VALUES (?, ?, 1)", f.lobby.ID, f.alice.ID)
		}, want: is(ErrNotFound)},
		{name: "an operator who is not in the lobby", setup: func(f *roomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.opr.ID))
		}, as: func(f *roomFixture) int64 { return f.opr.ID }, want: is(ErrNotFound)},
		{name: "without create_temporary_rooms", setup: func(f *roomFixture) {
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, false)
		}, want: func(err error) bool { return perm(err, schema.PermCreateTemporaryRooms) }},
		{name: "a lobby manager without it", setup: func(f *roomFixture) {
			f.setCell(schema.PermissionRoleMember, schema.PermCreateTemporaryRooms, false)
		}, as: func(f *roomFixture) int64 { return f.mgr.ID }, want: func(err error) bool { return perm(err, schema.PermCreateTemporaryRooms) }},
		{name: "without use_voice", setup: func(f *roomFixture) {
			f.exec("INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES ('member', 'use_voice', 0, 0) ON CONFLICT DO UPDATE SET granted = 0")
		}, want: func(err error) bool { return perm(err, schema.PermCreateTemporaryRooms) }},
		{name: "stopped from using voice", setup: func(f *roomFixture) {
			f.must(f.s.SetVoiceAllowed(f.ctx, principalActor(f.op.ID), f.op.ID, f.alice.ID, false))
		}, want: func(err error) bool { return perm(err, schema.PermCreateTemporaryRooms) }},
		{name: "a second room", setup: func(f *roomFixture) { f.room(f.alice, "first") }, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomsOwnedPerPerson) }},
		{name: "one too many in the hour", setup: func(f *roomFixture) {
			f.storeLimit(schema.LimitTemporaryRoomCreationsPerHour, 1)
			f.close(f.room(f.alice, "first"))
		}, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomCreationsPerHour) }},
		{name: "one too many in the community", setup: func(f *roomFixture) {
			f.storeLimit(schema.LimitTemporaryRoomsAtOnce, 1)
			f.room(f.bob, "bobs")
		}, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomsAtOnce) }},
		{name: "the community's quota holds the owner too", setup: func(f *roomFixture) {
			f.storeLimit(schema.LimitTemporaryRoomsAtOnce, 1)
			f.room(f.bob, "bobs")
		}, as: func(f *roomFixture) int64 { return f.op.ID }, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomsAtOnce) }},
		{name: "a capacity over the limit", req: schema.CreateTemporaryRoomRequestV1{Capacity: &thirty}, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomMaxCapacity) }},
		{name: "a template capacity over a limit lowered since", setup: func(f *roomFixture) {
			twenty := int64(20)
			f.must(f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, f.lobby.ID, ChannelSettingsChange{TemporaryRoomTemplate: &schema.TemporaryRoomTemplateV1{DefaultCapacity: &twenty}}, f.now))
			f.storeLimit(schema.LimitTemporaryRoomMaxCapacity, 10)
		}, want: func(err error) bool { return quotaRefusal(err, schema.LimitTemporaryRoomMaxCapacity) }},
		{name: "a limit that cannot be read", setup: func(f *roomFixture) {
			f.storeLimit(schema.LimitTemporaryRoomsOwnedPerPerson, "lots")
		}, want: is(ErrLimitUnreadable)},
		{name: "a pattern too long with the owner's name in it", setup: func(f *roomFixture) {
			f.exec("UPDATE channels SET room_name_pattern = ? WHERE id = ?", strings.Repeat("a", schema.MaxChannelNameLength-len("{owner}"))+"{owner}{owner}", f.lobby.ID)
		}, want: func(err error) bool {
			var bad *TemporaryRoomNameError
			return errors.As(err, &bad)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			if tt.setup != nil {
				tt.setup(f)
			}
			id, lobby := f.alice.ID, tt.lobby
			if tt.as != nil {
				id = tt.as(f)
			}
			if lobby == "" {
				lobby = f.lobby.Name
			}
			before := f.roomState()
			if _, err := f.s.CreateTemporaryRoom(f.ctx, id, lobby, true, tt.req, f.now); !tt.want(err) {
				t.Errorf("create = %v", err)
			}
			if after := f.roomState(); !slices.Equal(after, before) {
				t.Errorf("a refused creation wrote: channels, members, audit, creations %v -> %v", before, after)
			}
		})
	}
}

// TestTemporaryRoomNames: a name asked for that is taken is refused, and
// counted, so that nobody can ask the server for the names of its private
// channels without end; a pattern's gets a number.
func TestTemporaryRoomNames(t *testing.T) {
	f := newRoomFixture(t)
	f.storeLimit(schema.LimitTemporaryRoomCreationsPerHour, 3)
	before := f.roomState()
	for range 2 {
		if _, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{Name: f.priv.Name}); !errors.Is(err, ErrDuplicate) {
			t.Fatalf("a taken name = %v, want ErrDuplicate", err)
		}
	}
	after := f.roomState()
	if !slices.Equal(after[:3], before[:3]) || after[3] != 2 {
		t.Errorf("channels, members, audit, creations: %v -> %v; want only two creations counted", before, after)
	}
	f.exec("DELETE FROM temporary_room_creations")
	f.close(f.room(f.alice, ""))
	second := f.room(f.alice, "")
	if second.Name != "alice's room 2" {
		t.Errorf("the second room is %q, want a number after the first's name", second.Name)
	}
	f.close(second)
	if _, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{Name: f.priv.Name}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("the third = %v, want ErrDuplicate", err)
	}
	if _, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{Name: "free"}); !quotaRefusal(err, schema.LimitTemporaryRoomCreationsPerHour) {
		t.Errorf("after three = %v, want the hour's quota", err)
	}
}

// TestTemporaryRoomQuotaBoundaries: each limit admits exactly its number, a
// closed room gives its place back, the hour passes, and a creation counts
// against neither channel quota.
func TestTemporaryRoomQuotaBoundaries(t *testing.T) {
	t.Run("owned", func(t *testing.T) {
		f := newRoomFixture(t)
		f.owned(f.s, 2)
		first := f.room(f.alice, "one")
		f.room(f.alice, "two")
		if _, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{Name: "three"}); !quotaRefusal(err, schema.LimitTemporaryRoomsOwnedPerPerson) {
			t.Fatalf("the third = %v", err)
		}
		f.room(f.bob, "bobs") // another person's count
		f.close(first)
		f.room(f.alice, "three")
	})
	t.Run("per hour", func(t *testing.T) {
		f := newRoomFixture(t)
		for i := range int(schema.DefaultTemporaryRoomCreationsPerHour) {
			f.close(f.room(f.alice, fmt.Sprintf("room %d", i)))
		}
		start := f.now
		f.now = start.Add(time.Hour - time.Millisecond)
		if _, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{}); !quotaRefusal(err, schema.LimitTemporaryRoomCreationsPerHour) {
			t.Fatalf("the seventh in the hour = %v", err)
		}
		f.now = start.Add(time.Hour)
		f.room(f.alice, "the next hour")
		if n := countRows(t, f.s, "temporary_room_creations"); n != 1 {
			t.Errorf("%d creations kept, want only the last hour's", n)
		}
	})
	t.Run("at once", func(t *testing.T) {
		f := newRoomFixture(t)
		f.storeLimit(schema.LimitTemporaryRoomsAtOnce, 2)
		first := f.room(f.alice, "one")
		f.room(f.bob, "two")
		if _, err := f.create(f.mgr, schema.CreateTemporaryRoomRequestV1{}); !quotaRefusal(err, schema.LimitTemporaryRoomsAtOnce) {
			t.Fatalf("the third = %v", err)
		}
		f.close(first)
		f.room(f.mgr, "three")
	})
	t.Run("capacity", func(t *testing.T) {
		f := newRoomFixture(t)
		at := schema.DefaultTemporaryRoomMaxCapacity
		if room, err := f.create(f.alice, schema.CreateTemporaryRoomRequestV1{Capacity: &at}); err != nil || room.Capacity != at {
			t.Errorf("at the limit = %+v, %v", room, err)
		}
	})
	t.Run("not a channel creation", func(t *testing.T) {
		f := newRoomFixture(t)
		f.storeLimit(schema.LimitChannelsPerDay, 1)
		f.storeLimit(schema.LimitChannelsPerMember, 1)
		f.room(f.alice, "a room")
		if _, err := f.s.CreateChannelV1(f.ctx, ChannelCreate{CallerID: f.alice.ID, Name: "a channel", Visibility: schema.ChannelPublic, Attempts: 5}, f.now); err != nil {
			t.Errorf("alice's one channel after a room = %v, want made", err)
		}
	})
}

// TestTemporaryRoomQuotaRaces (run with -race): many creations at once make
// exactly as many rooms as the limit admits, over two connection pools on one
// database, for the person's quota, the community's and the hour's. The count
// is inside the creating IMMEDIATE transaction.
func TestTemporaryRoomQuotaRaces(t *testing.T) {
	const tries = 12
	for _, tt := range []struct {
		name  string
		limit schema.PermissionLimit
		// owned is how many rooms one person may own, 1 when 0.
		owned int
		// who asks in the i-th try.
		who func(f *roomFixture, people []Principal, i int) int64
	}{
		{"one person's rooms", schema.LimitTemporaryRoomsOwnedPerPerson, 0,
			func(f *roomFixture, _ []Principal, _ int) int64 { return f.alice.ID }},
		{"the community's rooms", schema.LimitTemporaryRoomsAtOnce, 0,
			func(_ *roomFixture, people []Principal, i int) int64 { return people[i].ID }},
		{"one person's hour", schema.LimitTemporaryRoomCreationsPerHour, 100,
			func(f *roomFixture, _ []Principal, _ int) int64 { return f.alice.ID }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := newTestDBPath(t)
			f := newRoomFixtureAt(t, path)
			other := openTestStoreAt(t, path)
			f.storeLimit(tt.limit, 1)
			if tt.owned > 0 {
				f.owned(f.s, tt.owned)
				f.owned(other, tt.owned)
			}
			var people []Principal
			for i := range tries {
				p, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, fmt.Sprintf("racer-%d", i))
				if err != nil {
					t.Fatal(err)
				}
				f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, p.ID, 0))
				people = append(people, p)
			}
			errs := make([]error, tries)
			start := make(chan struct{})
			var wg sync.WaitGroup
			for i := range tries {
				s, id := []*Store{f.s, other}[i%2], tt.who(f, people, i)
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					_, errs[i] = s.CreateTemporaryRoom(context.Background(), id, f.lobby.Name, true, schema.CreateTemporaryRoomRequestV1{Name: fmt.Sprintf("race %d", i)}, f.now)
				}()
			}
			close(start)
			wg.Wait()
			won := 0
			for i, err := range errs {
				switch {
				case err == nil:
					won++
				case !quotaRefusal(err, tt.limit):
					t.Errorf("try %d = %v, want %s", i, err, tt.limit)
				}
			}
			var rooms int
			if err := f.s.db.QueryRow("SELECT COUNT(*) FROM channels WHERE temporary = 1").Scan(&rooms); err != nil {
				t.Fatal(err)
			}
			if won != 1 || rooms != 1 {
				t.Errorf("%d creations won and %d rooms exist, want exactly one", won, rooms)
			}
		})
	}
}

// TestUpdateTemporaryRoom: who changes a room's name and capacity, how far,
// and what it writes.
func TestUpdateTemporaryRoom(t *testing.T) {
	name, private := "den", "private"
	eight, twentyFive, over := int64(8), int64(25), int64(26)
	invited, visible := schema.TemporaryRoomInviteOnly, schema.TemporaryRoomMemberVisible
	for _, tt := range []struct {
		name  string
		setup func(f *roomFixture, room Channel)
		as    func(f *roomFixture) int64
		id    func(f *roomFixture, room Channel) int64
		req   schema.PutTemporaryRoomRequestV1
		want  error
		quota bool
		audit []string // the actions and details, when it passes
	}{
		{name: "the owner renames", req: schema.PutTemporaryRoomRequestV1{Name: &name}, audit: []string{`channel_renamed from="a room" to="den" limited=1`}},
		{name: "the owner sets the capacity", req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, audit: []string{"channel_settings_changed capacity=25->8"}},
		{name: "both", req: schema.PutTemporaryRoomRequestV1{Name: &name, Capacity: &eight}, audit: []string{"channel_settings_changed capacity=25->8", `channel_renamed from="a room" to="den" limited=1`}},
		{name: "the same capacity, and the same access", req: schema.PutTemporaryRoomRequestV1{Capacity: &twentyFive, Access: &visible}},
		{name: "over the limit", req: schema.PutTemporaryRoomRequestV1{Capacity: &over}, want: ErrTemporaryRoomQuota, quota: true},
		{name: "over the limit, by the community's owner", as: func(f *roomFixture) int64 { return f.op.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &over}, want: ErrTemporaryRoomQuota, quota: true},
		{name: "a refused capacity keeps the name", req: schema.PutTemporaryRoomRequestV1{Name: &name, Capacity: &over}, want: ErrTemporaryRoomQuota, quota: true},
		{name: "a taken name keeps the capacity", req: schema.PutTemporaryRoomRequestV1{Name: &private, Capacity: &eight}, want: ErrDuplicate},
		{name: "another access", req: schema.PutTemporaryRoomRequestV1{Access: &invited}, audit: []string{"temporary_room_access_changed from=member_visible to=invite_only actor=%alice"}},
		{name: "a member of the room", as: func(f *roomFixture) int64 { return f.bob.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrManagerRefused},
		{name: "a lobby manager", as: func(f *roomFixture) int64 { return f.mgr.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrManagerRefused},
		{name: "an operator", as: func(f *roomFixture) int64 { return f.opr.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, audit: []string{"channel_settings_changed capacity=25->8"}},
		{name: "a former owner whose manager grant is still there", setup: func(f *roomFixture, room Channel) {
			f.exec("UPDATE channels SET room_owner_id = ? WHERE id = ?", f.bob.ID, room.ID)
		}, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrManagerRefused},
		{name: "a closed room", setup: func(f *roomFixture, room Channel) { f.close(room) }, as: func(f *roomFixture) int64 { return f.op.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrChannelArchived},
		{name: "a closed room, by who owned it", setup: func(f *roomFixture, room Channel) { f.close(room) }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrManagerRefused},
		{name: "an ordinary channel", id: func(f *roomFixture, _ Channel) int64 { return f.general.ID }, as: func(f *roomFixture) int64 { return f.op.ID }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrNotFound},
		{name: "no channel", id: func(*roomFixture, Channel) int64 { return 99999 }, req: schema.PutTemporaryRoomRequestV1{Capacity: &eight}, want: ErrNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "a room", f.bob)
			if tt.setup != nil {
				tt.setup(f, room)
			}
			caller, id := f.alice.ID, room.ID
			if tt.as != nil {
				caller = tt.as(f)
			}
			if tt.id != nil {
				id = tt.id(f, room)
			}
			before, was := countRows(t, f.s, "audit_events"), f.mustChannel(room.ID)
			got, err := f.s.UpdateTemporaryRoom(f.ctx, principalActor(caller), id, tt.req, f.now, ChannelRenameOptions{CallerID: caller, Limits: RenameLimits{Renames: 5, Attempts: 5}})
			now := f.mustChannel(room.ID)
			if tt.want != nil {
				if !errors.Is(err, tt.want) || (tt.quota && !quotaRefusal(err, schema.LimitTemporaryRoomMaxCapacity)) {
					t.Fatalf("update = %v, want %v", err, tt.want)
				}
				if now.Name != was.Name || now.Capacity != was.Capacity || now.Visibility != was.Visibility || countRows(t, f.s, "audit_events") != before {
					t.Errorf("a refused change wrote %+v -> %+v", was, now)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want []string
			for _, a := range tt.audit {
				want = append(want, principalActor(caller)+" "+strings.ReplaceAll(a, "%alice", principalActor(f.alice.ID)))
			}
			if audit := f.auditOf(room.ID, before); !slices.Equal(audit, want) {
				t.Errorf("audit = %q, want %q", audit, want)
			}
			if got.Changed != (len(tt.audit) > 0) || got.Room.Name != now.Name || got.Room.Capacity != now.Capacity {
				t.Errorf("answer = %+v, stored %+v", got, now)
			}
		})
	}
}

func (f *roomFixture) mustChannel(id int64) Channel {
	f.t.Helper()
	ch, err := f.s.ChannelByID(f.ctx, id)
	if err != nil {
		f.t.Fatal(err)
	}
	return ch
}

// TestTemporaryRoomOwnerCannot is the "can't" rows of 03-design.md §6.5 at the
// store, with the room's owner as the actor of each. The allowed rows beside
// them (a plain member of the room) show that the owner's standing is there at
// all.
func TestTemporaryRoomOwnerCannot(t *testing.T) {
	yes, no := true, false
	public, private := schema.ChannelPublic, schema.ChannelPrivate
	notAllowed := func(err error) bool { return errors.Is(err, ErrTemporaryRoomNotAllowed) }
	refused := func(err error) bool { return errors.Is(err, ErrManagerRefused) }
	denied := func(err error) bool {
		return errors.Is(err, ErrPermissionDenied) || errors.Is(err, ErrManageChannelsRequired)
	}
	ok := func(err error) bool { return err == nil }
	type act func(f *roomFixture, room Channel, actor string) error
	settings := func(id func(f *roomFixture, room Channel) int64, req ChannelSettingsChange) act {
		return func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.ChannelSettings(f.ctx, actor, f.alice.ID, id(f, room), req, f.now)
			return err
		}
	}
	itself := func(_ *roomFixture, room Channel) int64 { return room.ID }
	lobby := func(f *roomFixture, _ Channel) int64 { return f.lobby.ID }
	general := func(f *roomFixture, _ Channel) int64 { return f.general.ID }
	other := func(f *roomFixture, _ Channel) int64 {
		ch, err := f.s.ChannelByName(f.ctx, "bobs room")
		f.must(ch, err)
		return ch.ID
	}
	remove := func(id func(f *roomFixture, room Channel) int64, target func(f *roomFixture) int64) act {
		return func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.RemoveChannelMember(f.ctx, actor, id(f, room), target(f), f.alice.ID)
			return err
		}
	}
	ban := func(id func(f *roomFixture, room Channel) int64, target func(f *roomFixture) int64) act {
		return func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.BanChannelMember(f.ctx, actor, id(f, room), target(f), f.alice.ID)
			return err
		}
	}
	voice := func(id func(f *roomFixture, room Channel) int64, target func(f *roomFixture) int64) act {
		return func(f *roomFixture, room Channel, _ string) error {
			return f.s.CheckVoiceModerator(f.ctx, id(f, room), f.alice.ID, target(f))
		}
	}
	add := func(decide, manage *bool) act {
		return func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.PutChannelMember(f.ctx, actor, room.ID, f.bob.ID, f.alice.ID, decide, manage)
			return err
		}
	}
	bob := func(f *roomFixture) int64 { return f.bob.ID }
	opr := func(f *roomFixture) int64 { return f.opr.ID }
	root := func(f *roomFixture) int64 { return f.op.ID }
	for _, tt := range []struct {
		name string
		do   act
		want func(error) bool
	}{
		{"make the room default", settings(itself, ChannelSettingsChange{Default: &yes}), denied},
		{"archive the room", settings(itself, ChannelSettingsChange{Archived: &yes}), denied},
		{"change the room's visibility", settings(itself, ChannelSettingsChange{Visibility: &private}), denied},
		{"mark the room as a lobby", settings(itself, ChannelSettingsChange{TemporaryRoomLobby: &yes}), denied},
		{"clear the lobby's mark", settings(lobby, ChannelSettingsChange{TemporaryRoomLobby: &no}), denied},
		{"change the lobby's template", settings(lobby, ChannelSettingsChange{TemporaryRoomTemplate: &schema.TemporaryRoomTemplateV1{NamePattern: "mine"}}), denied},
		{"open a permanent channel", settings(general, ChannelSettingsChange{Visibility: &public, Default: &yes}), denied},
		{"change the feature", func(f *roomFixture, _ Channel, actor string) error {
			_, err := f.s.PutTemporaryRoomSettings(f.ctx, actor, f.alice.ID, schema.PutTemporaryRoomSettingsRequestV1{Enabled: &no}, f.now)
			return err
		}, denied},

		{"let a member decide", func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.SetChannelMemberCanDecide(f.ctx, actor, room.ID, f.bob.ID, true, f.alice.ID)
			return err
		}, func(err error) bool { return refused(err) || notAllowed(err) }},
		{"make a member a manager", func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.SetChannelMemberManages(f.ctx, actor, room.ID, f.bob.ID, true, f.alice.ID)
			return err
		}, func(err error) bool { return refused(err) || notAllowed(err) }},
		{"add a member who decides", add(&yes, nil), func(err error) bool { return refused(err) || notAllowed(err) }},
		{"add a member who manages", add(nil, &yes), func(err error) bool { return refused(err) || notAllowed(err) }},
		{"give up their own manager grant", func(f *roomFixture, room Channel, actor string) error {
			_, err := f.s.SetChannelMemberManages(f.ctx, actor, room.ID, f.alice.ID, false, f.alice.ID)
			return err
		}, func(err error) bool { return refused(err) || notAllowed(err) }},

		{"remove a member", remove(itself, bob), ok},
		{"remove a holder of manage_channels", remove(itself, opr), refused},
		{"remove an owner", remove(itself, root), refused},
		{"ban a member", ban(itself, bob), ok},
		{"ban a holder of manage_channels", ban(itself, opr), refused},
		{"ban an owner", ban(itself, root), refused},
		{"stop a member's voice", voice(itself, bob), ok},
		{"stop the voice of a holder of manage_channels", voice(itself, opr), refused},
		{"stop an owner's voice", voice(itself, root), refused},

		{"remove a member of the lobby", remove(lobby, bob), refused},
		{"ban a member of the lobby", ban(lobby, bob), refused},
		{"stop a voice in the lobby", voice(lobby, bob), refused},
		{"remove a member of another room", remove(other, bob), refused},
		{"ban a member of another room", ban(other, bob), refused},
		{"stop a voice in another room", voice(other, bob), refused},
		{"remove a member of a permanent channel", remove(general, bob), refused},
		{"rename the lobby", func(f *roomFixture, _ Channel, actor string) error {
			_, err := f.s.RenameChannel(f.ctx, actor, f.lobby.ID, "", "mine", f.now, ChannelRenameOptions{CallerID: f.alice.ID, Limits: RenameLimits{Renames: 5, Attempts: 5}})
			return err
		}, refused},
		{"change another room", func(f *roomFixture, room Channel, actor string) error {
			nine := int64(9)
			_, err := f.s.UpdateTemporaryRoom(f.ctx, actor, other(f, room), schema.PutTemporaryRoomRequestV1{Capacity: &nine}, f.now, ChannelRenameOptions{CallerID: f.alice.ID})
			return err
		}, refused},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "a room", f.bob, f.opr, f.op)
			f.room(f.bob, "bobs room", f.alice, f.mgr)
			before := memberDump(t, f.s)
			err := tt.do(f, room, principalActor(f.alice.ID))
			if !tt.want(err) {
				t.Fatalf("err = %v", err)
			}
			if err != nil && memberDump(t, f.s) != before {
				t.Error("a refused act changed a membership")
			}
		})
	}
}

// memberDump is every membership row and what it allows.
func memberDump(t *testing.T, s *Store) string {
	t.Helper()
	return tableDump(t, s, "SELECT channel_id || ':' || principal_id, can_decide || '|' || manages FROM channel_members ORDER BY channel_id, principal_id")
}

// TestNobodyDecidesInATemporaryRoom: the community's owner and the host cannot
// give can_decide or a second manager in a room either, and a plain add gives
// neither, though an operator's add in an ordinary channel lets the person
// decide.
func TestNobodyDecidesInATemporaryRoom(t *testing.T) {
	yes := true
	for _, by := range []string{"the owner", "the host"} {
		t.Run(by, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "a room", f.bob)
			actor, id := "system", int64(0)
			if by == "the owner" {
				actor, id = principalActor(f.op.ID), f.op.ID
			}
			for name, err := range map[string]error{
				"can_decide": func() error {
					_, err := f.s.SetChannelMemberCanDecide(f.ctx, actor, room.ID, f.bob.ID, true, id)
					return err
				}(),
				"manages": func() error {
					_, err := f.s.SetChannelMemberManages(f.ctx, actor, room.ID, f.bob.ID, true, id)
					return err
				}(),
				"an add with can_decide": func() error {
					_, err := f.s.PutChannelMember(f.ctx, actor, room.ID, f.mgr.ID, id, &yes)
					return err
				}(),
			} {
				if !errors.Is(err, ErrTemporaryRoomNotAllowed) {
					t.Errorf("%s = %v, want ErrTemporaryRoomNotAllowed", name, err)
				}
			}
			f.must(f.s.PutChannelMember(f.ctx, actor, room.ID, f.mgr.ID, id, nil))
			var deciders int
			if err := f.s.db.QueryRow("SELECT COUNT(*) FROM channel_members WHERE channel_id = ? AND can_decide = 1", room.ID).Scan(&deciders); err != nil || deciders != 0 {
				t.Errorf("%d members decide in the room, %v; want none", deciders, err)
			}
		})
	}
}

// TestRoomOwnershipIsNoPermission: for every permission of the catalog,
// permittedTx answers the same for a person who owns a room, for the same
// person when they own none, and for the person the room passes to. It reads no
// room, and neither does the gate's count.
func TestRoomOwnershipIsNoPermission(t *testing.T) {
	f := newRoomFixture(t)
	answers := func(who Principal) string {
		var out []string
		for _, perm := range schema.Permissions {
			held, err := f.s.Permitted(f.ctx, who.ID, perm)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, fmt.Sprintf("%s=%v", perm, held))
		}
		return strings.Join(out, " ")
	}
	alice, bob := answers(f.alice), answers(f.bob)
	room := f.room(f.alice, "a room", f.bob)
	for _, step := range []struct {
		name string
		do   func()
	}{
		{"alice owns the room", func() {}},
		{"the room is by invitation", func() { f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", room.ID) }},
		{"the room passes to bob", func() {
			f.exec("UPDATE channels SET room_owner_id = ? WHERE id = ?", f.bob.ID, room.ID)
			f.exec("UPDATE channel_members SET manages = 1 WHERE channel_id = ? AND principal_id = ?", room.ID, f.bob.ID)
		}},
		{"the room is closed", func() { f.close(room) }},
	} {
		step.do()
		if got := answers(f.alice); got != alice {
			t.Errorf("%s: alice holds %s, want %s", step.name, got, alice)
		}
		if got := answers(f.bob); got != bob {
			t.Errorf("%s: bob holds %s, want %s", step.name, got, bob)
		}
	}
	src, err := os.ReadFile("permissions.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"room_owner_id", "RoomOwnerID", "managesSQL", "memberActorStandingTx"} {
		if strings.Contains(string(src), word) {
			t.Errorf("permissions.go names %s: no permission answer may read a room or a channel manager grant", word)
		}
	}
}

// TestRoomOwnerCountsForNoGate: with a decision of a room owner on record, the
// gate's count of holders is zero, and one of the community's owner beside it
// is one.
func TestRoomOwnerCountsForNoGate(t *testing.T) {
	f := newRoomFixture(t)
	f.room(f.alice, "a room")
	ch, err := f.s.CreateChannel(f.ctx, "decisions")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	for _, p := range []Principal{f.alice, f.op, f.bob} {
		f.must(f.s.PutChannelMember(f.ctx, "system", ch.ID, p.ID, 0, &yes))
	}
	a, err := f.s.CreateApproval(f.ctx, ApprovalParams{RequesterID: f.bob.ID, ChannelID: ch.ID, Title: "t", Body: "b", Quorum: 2,
		Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: f.now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		n := 0
		if err := f.s.withImmediateTx(f.ctx, func(tx execer) error {
			var err error
			n, err = f.s.countHoldersTx(f.ctx, tx, a.ID, "yes", schema.PermManageMembers)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	decide := func(p Principal) {
		f.exec("INSERT INTO approval_decisions (approval_id, principal_id, option_id, reason, created_at) VALUES (?, ?, 'yes', 'x', 1)", a.ID, p.ID)
	}
	decide(f.alice)
	if n := count(); n != 0 {
		t.Errorf("a room owner counts for the gate: %d", n)
	}
	decide(f.op)
	if n := count(); n != 1 {
		t.Errorf("with the community's owner = %d, want 1", n)
	}
}

// TestTemporaryRoomManagerColumn: a manager grant in a room is standing for the
// room's owner alone, whatever the column says, in every answer that reads it;
// ownership without the grant is none either.
func TestTemporaryRoomManagerColumn(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "a room", f.bob)
	f.exec("UPDATE channel_members SET manages = 1 WHERE channel_id = ? AND principal_id = ?", room.ID, f.bob.ID)
	manages := func(p Principal) bool {
		t.Helper()
		got, err := f.s.ManagesChannel(f.ctx, room.ID, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		listed, err := f.s.ListChannelsForPrincipal(f.ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, ch := range listed {
			if ch.ID == room.ID && ch.Manages != got {
				t.Errorf("%s: the channel list says manages %v, the check says %v", p.Name, ch.Manages, got)
			}
		}
		return got
	}
	if !manages(f.alice) || manages(f.bob) {
		t.Error("in a room, manages is not the owner's alone")
	}
	f.exec("UPDATE channel_members SET manages = 0 WHERE channel_id = ? AND principal_id = ?", room.ID, f.alice.ID)
	if manages(f.alice) {
		t.Error("ownership without the manager grant is standing")
	}
}

// managesRead finds a statement that reads the manages column of a membership.
var managesRead = regexp.MustCompile(`\b(?:m|cm|mm|channel_members)\.manages\b|\bmanages = 1\b|SELECT[^"` + "`" + `]*\bmanages\b`)

// TestManagesIsReadInOnePlace: the store reads channel_members.manages through
// managesSQL, which knows a temporary room's owner. A new reader of the bare
// column would count a manager grant left behind in a room.
func TestManagesIsReadInOnePlace(t *testing.T) {
	// setManagesTx compares the column it is about to write, and is refused
	// for a room before (refuseRoomRightsTx). The migration ran before any
	// room.
	allowed := map[string]string{
		"members.go":         "setManagesTx",
		"temporary_rooms.go": "managesSQL",
		"membership_via.go":  "backfillMembershipVia",
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fn := regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)`)
	seen := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file) //nolint:gosec // G304: this package's own sources
		if err != nil {
			t.Fatal(err)
		}
		for _, loc := range managesRead.FindAllIndex(src, -1) {
			line := string(src[strings.LastIndexByte(string(src[:loc[0]]), '\n')+1 : loc[1]])
			if strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			in := "?"
			if all := fn.FindAllSubmatch(src[:loc[0]], -1); len(all) > 0 {
				in = string(all[len(all)-1][1])
			}
			seen[file+" "+in] = true
			if allowed[file] != in {
				t.Errorf("%s %s reads the manages column itself (%s): use managesSQL", file, in, strings.TrimSpace(line))
			}
		}
	}
	for file, in := range allowed {
		if !seen[file+" "+in] {
			t.Errorf("%s %s no longer reads the column: correct this test", file, in)
		}
	}
}

// TestLobbyManagerStopsVoiceOnly: a manager of a room's lobby passes the voice
// check there without being in the room, and nothing else of the room's.
func TestLobbyManagerStopsVoiceOnly(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "a room", f.bob, f.opr)
	if err := f.s.CheckVoiceModerator(f.ctx, room.ID, f.mgr.ID, f.bob.ID); err != nil {
		t.Errorf("a lobby manager stopping bob = %v", err)
	}
	if err := f.s.CheckVoiceModerator(f.ctx, room.ID, f.mgr.ID, f.opr.ID); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("a lobby manager stopping an operator = %v, want ErrManagerRefused", err)
	}
	if err := f.s.CheckVoiceModerator(f.ctx, room.ID, f.bob.ID, f.alice.ID); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("a plain member of both = %v, want ErrManagerRefused", err)
	}
	if _, err := f.s.RemoveChannelMember(f.ctx, principalActor(f.mgr.ID), room.ID, f.bob.ID, f.mgr.ID); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("a lobby manager removing bob = %v, want ErrManagerRefused", err)
	}
	if got, err := f.s.ManagesChannel(f.ctx, room.ID, f.mgr.ID); err != nil || got {
		t.Errorf("a lobby manager manages the room = %v, %v", got, err)
	}
}

// TestTemporaryRoomIsNoApprovalChannel: the three settings that name an
// approval channel refuse a room, as does an approval raised in one, and
// nothing is stored.
func TestTemporaryRoomIsNoApprovalChannel(t *testing.T) {
	f := newRoomFixture(t)
	room := f.room(f.alice, "a room", f.op)
	bot, err := f.s.CreatePrincipal(f.ctx, PrincipalAgent, "helper")
	if err != nil {
		t.Fatal(err)
	}
	owner := principalActor(f.op.ID)
	for _, tt := range []struct {
		name string
		do   func(id int64) error
	}{
		{"link requests", func(id int64) error {
			_, err := f.s.PutJoinSettings(f.ctx, owner, f.op.ID, schema.PutJoinSettingsRequestV1{LinkRequestChannelID: &id})
			return err
		}},
		{"agent scope", func(id int64) error {
			_, err := f.s.PutAgentSettings(f.ctx, owner, schema.PutAgentSettingsRequestV1{ScopeRequestChannelID: &id})
			return err
		}},
		{"an AI administrator's manifest", func(id int64) error {
			_, _, err := f.s.PutAgentManifest(f.ctx, "system", bot.ID, schema.PutAgentManifestRequestV1{
				DisplayName: "helper", Tier: schema.AgentTierA, Capabilities: []schema.Capability{schema.CapabilityAdminAct, schema.CapabilityMessagesRead},
				Channels:    []schema.ChannelGrant{{ChannelID: id, Permissions: []schema.ChannelPermission{schema.ChannelPermissionRead}}},
				Permissions: []schema.Permission{schema.PermManageMembers}, Admin: &schema.AgentAdminV1{ApprovalChannelID: id}})
			return err
		}},
		{"an ordinary approval", func(id int64) error {
			_, err := f.s.CreateApproval(f.ctx, ApprovalParams{RequesterID: f.op.ID, ChannelID: id, Title: "t", Body: "b", Quorum: 1,
				Options: []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}}, Deadline: f.now.Add(time.Hour)})
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := []any{countRows(t, f.s, "approvals"), countRows(t, f.s, "agent_manifests"), countRows(t, f.s, "audit_events")}
			if err := tt.do(room.ID); !errors.Is(err, ErrTemporaryRoomNotAllowed) {
				t.Errorf("a room = %v, want ErrTemporaryRoomNotAllowed", err)
			}
			if after := []any{countRows(t, f.s, "approvals"), countRows(t, f.s, "agent_manifests"), countRows(t, f.s, "audit_events")}; !slices.Equal(after, before) {
				t.Errorf("a refusal wrote %v -> %v", before, after)
			}
			// The same act with an ordinary channel the owner decides in.
			ch, err := f.s.CreateChannelAs(f.ctx, owner, strings.ReplaceAll(tt.name, " ", "-"), f.op.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := tt.do(ch.ID); err != nil {
				t.Errorf("an ordinary channel = %v", err)
			}
		})
	}
}
