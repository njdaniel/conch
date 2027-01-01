package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3235 (Permissions V2 B3f): who gets into a temporary room, how its
// access changes, what a ban does to it, and the writes that refuse one.

// person makes a member of the community who is in no channel but the default
// ones.
func (f *roomFixture) person(name string) Principal {
	f.t.Helper()
	p, err := f.s.CreatePrincipal(f.ctx, PrincipalHuman, name)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// agent makes agent "bot", which the community's owner sponsors.
func (f *roomFixture) agent() Principal {
	f.t.Helper()
	a, err := f.s.CreateAgentSponsoredAs(f.ctx, "system", "bot", f.op.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return a
}

func (f *roomFixture) ban(channelID, principalID int64) BanResult {
	f.t.Helper()
	res, err := f.s.BanChannelMember(f.ctx, principalActor(f.op.ID), channelID, principalID, f.op.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

func (f *roomFixture) access(caller Principal, room Channel, to schema.TemporaryRoomAccess) (TemporaryRoomUpdate, error) {
	return f.s.UpdateTemporaryRoom(f.ctx, principalActor(caller.ID), room.ID, schema.PutTemporaryRoomRequestV1{Access: &to}, f.now,
		ChannelRenameOptions{CallerID: caller.ID, Limits: RenameLimits{Renames: 5, Attempts: 5}})
}

func (f *roomFixture) mustAccess(room Channel, to schema.TemporaryRoomAccess) TemporaryRoomUpdate {
	f.t.Helper()
	res, err := f.access(f.alice, room, to)
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

// in reports whether p has a membership row in the channel, live or not.
func (f *roomFixture) in(channelID int64, p Principal) bool {
	f.t.Helper()
	var n int
	if err := f.s.db.QueryRow("SELECT COUNT(*) FROM channel_members WHERE channel_id = ? AND principal_id = ?", channelID, p.ID).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n > 0
}

// written is what a refused write must leave as it was.
func (f *roomFixture) written() string {
	f.t.Helper()
	var out []string
	for _, table := range []string{"channels", "channel_members", "channel_bans", "audit_events", "invites", "invite_channels", "hooks", "nets", "files", "agent_manifests", "server_settings"} {
		out = append(out, fmt.Sprintf("%s=%d", table, countRows(f.t, f.s, table)))
	}
	return strings.Join(out, " ")
}

// makeGuest gives p an open guest visit, as a server that still had guests
// left them.
func (f *roomFixture) makeGuest(p Principal) {
	f.exec(`INSERT INTO guest_visits (principal_id, handle, origin, state, started_at, expires_at, idle_ms) VALUES (?, 'gus', 'address', 'active', ?, ?, 60000)`,
		p.ID, f.now.UnixMilli(), f.now.Add(time.Hour).UnixMilli())
}

func isErr(want error) func(error) bool {
	return func(err error) bool { return errors.Is(err, want) }
}

// refusesRoom reports whether err is the room's own refusal, naming the room,
// so that the server audits it.
func refusesRoom(err error, room Channel) bool {
	var refused *TemporaryRoomError
	return errors.As(err, &refused) && errors.Is(err, ErrTemporaryRoomNotAllowed) && refused.RoomID == room.ID
}

const visibleRoom, invitedRoom = schema.TemporaryRoomMemberVisible, schema.TemporaryRoomInviteOnly

// TestJoinTemporaryRoom is each check of a join and the order they are decided
// in. A refused join writes nothing; an admitted one writes an ordinary
// member's row with the provenance of a self-join.
func TestJoinTemporaryRoom(t *testing.T) {
	noVoice := func(err error) bool {
		var p *PermissionError
		return errors.As(err, &p) && errors.Is(err, ErrPermissionDenied) && p.Permission == schema.PermUseVoice
	}
	one := int64(1)
	for _, tt := range []struct {
		name  string
		setup func(f *roomFixture, room Channel)
		as    func(f *roomFixture) Principal // bob, a member of the lobby, when nil
		id    func(f *roomFixture, room Channel) int64
		want  func(error) bool // admitted when nil
		again bool             // already in it: nothing is written
	}{
		{name: "a member of the lobby"},
		{name: "a member who is not in the public lobby", as: func(f *roomFixture) Principal { return f.person("dee") }},
		{name: "a lobby manager, as anyone", as: func(f *roomFixture) Principal { return f.mgr }},
		{name: "someone in the room", again: true, setup: func(f *roomFixture, room Channel) {
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, f.bob.ID, 0))
		}},
		{name: "someone in the room, now invite-only and full", again: true, setup: func(f *roomFixture, room Channel) {
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, f.bob.ID, 0))
			f.exec("UPDATE channels SET visibility = 'private', capacity = 1 WHERE id = ?", room.ID)
		}},

		{name: "banned from the lobby", setup: func(f *roomFixture, _ Channel) { f.ban(f.lobby.ID, f.bob.ID) }, want: isErr(ErrChannelNotJoinable)},
		{name: "banned from the room", setup: func(f *roomFixture, room Channel) { f.ban(room.ID, f.bob.ID) }, want: isErr(ErrChannelNotJoinable)},
		{name: "not in a private lobby", as: func(f *roomFixture) Principal { return f.person("dee") }, setup: func(f *roomFixture, _ Channel) {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", f.lobby.ID)
		}, want: isErr(ErrChannelNotJoinable)},
		{name: "in a private lobby", setup: func(f *roomFixture, _ Channel) {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", f.lobby.ID)
		}},
		{name: "not in an archived lobby", as: func(f *roomFixture) Principal { return f.person("dee") }, setup: func(f *roomFixture, _ Channel) {
			f.exec("UPDATE channels SET archived_at = 5 WHERE id = ?", f.lobby.ID)
		}, want: isErr(ErrChannelNotJoinable)},
		{name: "members do not hold use_voice", setup: func(f *roomFixture, _ Channel) {
			// What needs use_voice goes with it.
			for _, p := range []schema.Permission{schema.PermShareScreen, schema.PermUseCamera, schema.PermCreateTemporaryRooms, schema.PermUseVoice} {
				f.setCell(schema.PermissionRoleMember, p, false)
			}
		}, want: noVoice},
		{name: "stopped from using voice", setup: func(f *roomFixture, _ Channel) { f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bob.ID, false)) }, want: noVoice},
		{name: "a full room", setup: func(f *roomFixture, room Channel) {
			f.exec("UPDATE channels SET capacity = ? WHERE id = ?", one, room.ID)
		}, want: isErr(ErrRoomFull)},
		{name: "a ban is said before a full room", setup: func(f *roomFixture, room Channel) {
			f.ban(room.ID, f.bob.ID)
			f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", room.ID)
		}, want: isErr(ErrChannelNotJoinable)},

		{name: "an invite-only room", setup: func(f *roomFixture, room Channel) { f.mustAccess(room, invitedRoom) }, want: isErr(ErrNotFound)},
		{name: "an invite-only room, by the community's owner", as: func(f *roomFixture) Principal { return f.op }, setup: func(f *roomFixture, room Channel) { f.mustAccess(room, invitedRoom) }, want: isErr(ErrNotFound)},
		{name: "an invite-only room, by a lobby manager", as: func(f *roomFixture) Principal { return f.mgr }, setup: func(f *roomFixture, room Channel) { f.mustAccess(room, invitedRoom) }, want: isErr(ErrNotFound)},
		{name: "an invite-only room says nothing of a ban", setup: func(f *roomFixture, room Channel) {
			f.ban(room.ID, f.bob.ID)
			f.mustAccess(room, invitedRoom)
		}, want: isErr(ErrNotFound)},
		{name: "a closed room", setup: func(f *roomFixture, room Channel) { f.close(room) }, want: isErr(ErrNotFound)},
		{name: "a closed room, by a member of it", setup: func(f *roomFixture, room Channel) {
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, f.bob.ID, 0))
			f.close(room)
		}, want: isErr(ErrNotFound)},
		{name: "an ordinary public channel", id: func(f *roomFixture, _ Channel) int64 { return f.general.ID }, want: isErr(ErrNotFound)},
		{name: "no channel", id: func(*roomFixture, Channel) int64 { return 99999 }, want: isErr(ErrNotFound)},
		{name: "a guest", setup: func(f *roomFixture, _ Channel) {
			f.makeGuest(f.bob)
		}, want: isErr(ErrChannelNotJoinable)},
		{name: "an agent", as: func(f *roomFixture) Principal { return f.agent() }, want: isErr(ErrChannelNotJoinable)},
		{name: "a disabled member", setup: func(f *roomFixture, _ Channel) {
			f.exec("UPDATE principals SET disabled_at = 5 WHERE id = ?", f.bob.ID)
		}, want: isErr(ErrChannelNotJoinable)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den")
			who, id := f.bob, room.ID
			if tt.as != nil {
				who = tt.as(f)
			}
			if tt.setup != nil {
				tt.setup(f, room)
			}
			if tt.id != nil {
				id = tt.id(f, room)
			}
			before, state := countRows(t, f.s, "audit_events"), f.written()
			got, err := f.s.JoinTemporaryRoom(f.ctx, id, who.ID, false, f.now)
			if tt.want != nil {
				if !tt.want(err) {
					t.Fatalf("join = %+v, %v", got, err)
				}
				if after := f.written(); after != state {
					t.Errorf("a refused join wrote: %s, before %s", after, state)
				}
				return
			}
			if err != nil || got.Added == tt.again || got.Channel.ID != room.ID || got.Member.PrincipalID != who.ID || !f.in(room.ID, who) {
				t.Fatalf("join = %+v, %v; want added %v", got, err, !tt.again)
			}
			if tt.again {
				if after := f.written(); after != state {
					t.Errorf("a second join wrote: %s, before %s", after, state)
				}
				return
			}
			var decides, manages int
			var via string
			if err := f.s.db.QueryRow("SELECT can_decide, manages, via FROM channel_members WHERE channel_id = ? AND principal_id = ?", room.ID, who.ID).Scan(&decides, &manages, &via); err != nil {
				t.Fatal(err)
			}
			if decides != 0 || manages != 0 || via != string(schema.ChannelMembershipViaSelfJoin) {
				t.Errorf("row: can_decide %d, manages %d, via %q; want 0, 0, self_join", decides, manages, via)
			}
			want := []string{fmt.Sprintf("%s member_added principal=%d", principalActor(who.ID), who.ID)}
			if audit := f.auditOf(room.ID, before); !slices.Equal(audit, want) {
				t.Errorf("audit = %q, want %q", audit, want)
			}
		})
	}
}

// TestAddToTemporaryRoom is who adds whom to a room, member-visible and
// invite-only, through both writes that add a member. The room's owner adds
// people they may know and is told no more than ErrNotAddable otherwise; a
// holder of manage_channels adds whom a private channel admits; the lobby's
// manager adds nobody while the room has an owner (ADR-014 A3).
func TestAddToTemporaryRoom(t *testing.T) {
	type pick = func(f *roomFixture) Principal
	owner := func(f *roomFixture) Principal { return f.alice }
	operator := func(f *roomFixture) Principal { return f.opr }
	lobbyMgr := func(f *roomFixture) Principal { return f.mgr }
	bob := func(f *roomFixture) Principal { return f.bob }
	bot := func(f *roomFixture) Principal { return f.agent() }
	knownBot := func(f *roomFixture) Principal {
		b := f.agent()
		f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, b.ID, 0))
		return b
	}
	guest := func(f *roomFixture) Principal {
		g := f.person("gus")
		f.makeGuest(g)
		return g
	}
	stranger := func(f *roomFixture) Principal {
		// In no channel with alice, and not in the directory.
		f.setCell(schema.PermissionRoleMember, schema.PermSeeMemberDirectory, false)
		return f.person("stranger")
	}
	room := func(err error) bool { return errors.Is(err, ErrTemporaryRoomNotAllowed) }
	put, post := "PUT", "POST"
	for _, tt := range []struct {
		name   string
		actor  pick
		target pick
		access schema.TemporaryRoomAccess // both when ""
		setup  func(f *roomFixture, room Channel)
		want   func(error) bool // added when nil
		// write is the one write the row is about, both when "": adding by
		// name or id (POST) refuses every agent and guest, in any channel.
		write string
	}{
		{name: "the owner adds a member", actor: owner, target: bob},
		{name: "the owner adds a member who is not in the lobby", actor: owner, target: func(f *roomFixture) Principal { return f.person("dee") }},
		{name: "the owner adds someone they may not know", actor: owner, target: stranger, want: isErr(ErrNotAddable)},
		{name: "the owner adds an agent they may know", actor: owner, target: knownBot, want: room},
		{name: "the owner adds an agent they may not know", actor: owner, target: func(f *roomFixture) Principal {
			f.setCell(schema.PermissionRoleMember, schema.PermSeeMemberDirectory, false)
			return f.agent()
		}, want: isErr(ErrNotAddable)},
		{name: "the owner adds an operator", actor: owner, target: operator, want: isErr(ErrNotAddable)},
		{name: "the owner adds the community's owner", actor: owner, target: func(f *roomFixture) Principal { return f.op }, want: isErr(ErrNotAddable)},
		{name: "the owner adds a guest", actor: owner, target: guest, want: isErr(ErrNotAddable)},
		{name: "the owner adds someone banned from the lobby", actor: owner, target: bob, setup: func(f *roomFixture, _ Channel) { f.ban(f.lobby.ID, f.bob.ID) }, want: isErr(ErrNotAddable)},
		{name: "the owner adds someone banned from the room", actor: owner, target: bob, setup: func(f *roomFixture, room Channel) { f.ban(room.ID, f.bob.ID) }, want: isErr(ErrNotAddable)},
		{name: "the owner adds someone stopped from using voice", actor: owner, target: bob, setup: func(f *roomFixture, _ Channel) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bob.ID, false))
		}, want: isErr(ErrNotAddable)},
		{name: "the owner adds to a full room", actor: owner, target: bob, setup: func(f *roomFixture, room Channel) {
			f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", room.ID)
		}, want: isErr(ErrRoomFull)},
		// A closed room has no owner (issue #3236).
		{name: "who owned a closed room adds to it", actor: owner, target: bob, setup: func(f *roomFixture, room Channel) { f.close(room) }, want: isErr(ErrManagerRefused)},

		{name: "an operator adds a member", actor: operator, target: bob},
		{name: "an operator adds themselves", actor: operator, target: operator},
		{name: "an operator adds to a closed room", actor: operator, target: bob, setup: func(f *roomFixture, room Channel) { f.close(room) }, want: isErr(ErrChannelArchived)},
		{name: "an operator adds an agent to an invite-only room", actor: operator, target: bot, access: invitedRoom, write: put},
		{name: "an operator adds an agent to a member-visible room", actor: operator, target: bot, access: visibleRoom, want: room, write: put},
		{name: "an operator adds an agent, by the write that takes members only", actor: operator, target: bot, want: isErr(ErrNotAddable), write: post},
		{name: "an operator adds a guest", actor: operator, target: guest, want: func(err error) bool {
			return errors.Is(err, ErrTemporaryRoomNotAllowed) && strings.Contains(err.Error(), "a guest cannot be in")
		}, write: put},
		{name: "an operator adds a guest, by the write that takes members only", actor: operator, target: guest, want: isErr(ErrNotAddable), write: post},
		{name: "an operator adds someone banned from the lobby", actor: operator, target: bob, setup: func(f *roomFixture, _ Channel) { f.ban(f.lobby.ID, f.bob.ID) }, want: isErr(ErrNotAddable)},
		{name: "an operator adds someone banned from the room", actor: operator, target: bob, setup: func(f *roomFixture, room Channel) { f.ban(room.ID, f.bob.ID) }, want: isErr(ErrNotAddable)},
		{name: "an operator adds someone stopped from using voice", actor: operator, target: bob, setup: func(f *roomFixture, _ Channel) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bob.ID, false))
		}, want: room},
		{name: "an operator adds to a full room", actor: operator, target: bob, setup: func(f *roomFixture, room Channel) {
			f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", room.ID)
		}, want: isErr(ErrRoomFull)},

		{name: "an operator without manage_channels adds a member", actor: operator, target: bob, setup: func(f *roomFixture, _ Channel) {
			f.setCell(schema.PermissionRoleOperator, schema.PermManageChannels, false)
		}, want: isErr(ErrManagerRefused)},
		{name: "a lobby manager adds a member", actor: lobbyMgr, target: bob, want: isErr(ErrManagerRefused)},
		{name: "a lobby manager adds themselves", actor: lobbyMgr, target: lobbyMgr, want: isErr(ErrManagerRefused)},
		{name: "a lobby manager in the room adds a member", actor: lobbyMgr, target: bob, setup: func(f *roomFixture, room Channel) {
			f.must(f.s.AddChannelMember(f.ctx, "system", room.ID, f.mgr.ID, 0))
		}, want: isErr(ErrManagerRefused)},
		{name: "a member of the room adds a member", actor: func(f *roomFixture) Principal { return f.person("dee") }, target: bob, want: isErr(ErrManagerRefused)},
	} {
		for _, access := range []schema.TemporaryRoomAccess{visibleRoom, invitedRoom} {
			if tt.access != "" && tt.access != access {
				continue
			}
			for _, write := range []struct {
				name string
				add  func(f *roomFixture, room Channel, actor, target Principal) error
			}{
				{put, func(f *roomFixture, room Channel, actor, target Principal) error {
					_, err := f.s.PutChannelMember(f.ctx, principalActor(actor.ID), room.ID, target.ID, actor.ID, nil)
					return err
				}},
				{post, func(f *roomFixture, room Channel, actor, target Principal) error {
					_, _, err := f.s.AddChannelMemberIfAbsent(f.ctx, principalActor(actor.ID), room.ID, actor.ID, MemberTarget{ID: target.ID}, nil, false)
					return err
				}},
			} {
				if tt.write != "" && tt.write != write.name {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/%s", tt.name, access, write.name), func(t *testing.T) {
					f := newRoomFixture(t)
					room := f.room(f.alice, "den")
					actor, target := tt.actor(f), tt.target(f)
					if tt.setup != nil {
						tt.setup(f, room)
					}
					f.exec("UPDATE channels SET visibility = ? WHERE id = ?", map[schema.TemporaryRoomAccess]string{visibleRoom: "public", invitedRoom: "private"}[access], room.ID)
					state := f.written()
					err := write.add(f, room, actor, target)
					if tt.want == nil {
						if err != nil || !f.in(room.ID, target) {
							t.Fatalf("add = %v, in the room %v", err, f.in(room.ID, target))
						}
						return
					}
					if !tt.want(err) {
						t.Fatalf("add = %v", err)
					}
					if after := f.written(); after != state {
						t.Errorf("a refused add wrote: %s, before %s", after, state)
					}
				})
			}
		}
	}
}

// TestDoorAddsNobodyToATemporaryRoom: an agent with manage_channels, acting
// through the AI-admin door, adds to an ordinary channel and not to a room, by
// either write.
func TestDoorAddsNobodyToATemporaryRoom(t *testing.T) {
	door := WithAdminDispatch(context.Background())
	for _, visibility := range []schema.ChannelVisibility{schema.ChannelPublic, schema.ChannelPrivate} {
		f := newAIAdminFixture(t)
		f.put(t, f.ownerA, schema.PermManageChannels)
		mark := func(temporary int) {
			t.Helper()
			if _, err := f.s.db.Exec("UPDATE channels SET temporary = ?, visibility = ?, lobby_id = ?, room_owner_id = ?, capacity = 25 WHERE id = ?", temporary, string(visibility), f.admin.ID, f.op.ID, f.ops.ID); err != nil {
				t.Fatal(err)
			}
		}
		adds := []func(p Principal) error{
			func(p Principal) error {
				_, err := f.s.PutChannelMember(door, principalActor(f.agent.ID), f.ops.ID, p.ID, f.agent.ID, nil)
				return err
			},
			func(p Principal) error {
				_, _, err := f.s.AddChannelMemberIfAbsent(door, principalActor(f.agent.ID), f.ops.ID, f.agent.ID, MemberTarget{ID: p.ID}, nil, false)
				return err
			},
		}
		for i, add := range adds {
			who := []Principal{f.alice, f.op}[i]
			mark(1)
			var refused *TemporaryRoomError
			if err := add(who); !errors.As(err, &refused) || refused.RoomID != f.ops.ID {
				t.Errorf("%s, write %d: to a room = %v, want its refusal", visibility, i, err)
			}
			mark(0)
			if err := add(who); err != nil {
				t.Errorf("%s, write %d: to an ordinary channel = %v", visibility, i, err)
			}
		}
	}
}

// TestSwitchRoomAccess is a room's life across both switches: who stays, who
// may join after, whom the switch back takes out, what is audited, and that a
// lobby manager switches neither kind.
func TestSwitchRoomAccess(t *testing.T) {
	f := newRoomFixture(t)
	dee, eve := f.person("dee"), f.person("eve")
	room := f.room(f.alice, "den", f.bob, dee, eve)
	alice, op := principalActor(f.alice.ID), principalActor(f.op.ID)

	refused := func(why string, who Principal, to schema.TemporaryRoomAccess) {
		t.Helper()
		state := f.written()
		if _, err := f.access(who, room, to); !errors.Is(err, ErrManagerRefused) || f.written() != state {
			t.Errorf("%s = %v, wrote %v; want ErrManagerRefused and nothing written", why, err, f.written() != state)
		}
	}
	refused("a lobby manager closes the door", f.mgr, invitedRoom)
	refused("a member of the room closes the door", f.bob, invitedRoom)

	from := countRows(t, f.s, "audit_events")
	if res := f.mustAccess(room, visibleRoom); res.Changed || countRows(t, f.s, "audit_events") != from {
		t.Error("a switch to what the room is wrote something")
	}
	res := f.mustAccess(room, invitedRoom)
	if !res.Changed || len(res.Removed) != 0 || res.Room.Visibility != schema.ChannelPrivate {
		t.Fatalf("to invite-only = %+v", res)
	}
	for _, p := range []Principal{f.alice, f.bob, dee, eve} {
		if !f.in(room.ID, p) {
			t.Errorf("%s did not stay", p.Name)
		}
	}
	if want := []string{fmt.Sprintf("%s temporary_room_access_changed from=member_visible to=invite_only actor=%s", alice, alice)}; !slices.Equal(f.auditOf(room.ID, from), want) {
		t.Errorf("audit = %q, want %q", f.auditOf(room.ID, from), want)
	}
	if _, err := f.s.JoinTemporaryRoom(f.ctx, room.ID, f.mgr.ID, false, f.now); !errors.Is(err, ErrNotFound) {
		t.Errorf("a join after the switch = %v, want ErrNotFound", err)
	}
	refused("a lobby manager opens the door", f.mgr, visibleRoom)

	// Rows that outlived a ban, as a ban this server did not clean up after
	// would leave them: dee's on the lobby, eve's on the room. bob is banned
	// from another lobby's channel, which bars nothing here.
	for _, b := range []struct{ ch, who int64 }{{f.lobby.ID, dee.ID}, {room.ID, eve.ID}, {f.general.ID, f.bob.ID}} {
		f.exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 5)", b.ch, b.who, f.op.ID)
	}
	from = countRows(t, f.s, "audit_events")
	res, err := f.access(f.op, room, visibleRoom)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{dee.ID, eve.ID}; !res.Changed || !slices.Equal(res.Removed, want) || res.Room.Visibility != schema.ChannelPublic {
		t.Fatalf("to member-visible = %+v, want %v removed", res, want)
	}
	if f.in(room.ID, dee) || f.in(room.ID, eve) || !f.in(room.ID, f.alice) || !f.in(room.ID, f.bob) {
		t.Error("the switch took out others than the two banned")
	}
	want := []string{
		fmt.Sprintf("%s temporary_room_access_changed from=invite_only to=member_visible actor=%s", op, op),
		fmt.Sprintf("%s member_removed principal=%d", op, dee.ID),
		fmt.Sprintf("%s member_removed principal=%d", op, eve.ID),
	}
	if got := f.auditOf(room.ID, from); !slices.Equal(got, want) {
		t.Errorf("audit = %q, want %q", got, want)
	}
	if _, err := f.s.JoinTemporaryRoom(f.ctx, room.ID, dee.ID, false, f.now); !errors.Is(err, ErrChannelNotJoinable) {
		t.Errorf("dee joins again = %v, want ErrChannelNotJoinable", err)
	}
	f.must(f.s.JoinTemporaryRoom(f.ctx, room.ID, f.mgr.ID, false, f.now))
}

// TestLobbyBanReachesItsRooms: a ban from the lobby takes the person out of
// each room started from it, whoever owns it, and out of nothing else; a ban
// from a room leaves the lobby and the other rooms alone.
func TestLobbyBanReachesItsRooms(t *testing.T) {
	setup := func(t *testing.T) (f *roomFixture, den, loft, attic Channel) {
		f = newRoomFixture(t)
		f.owned(f.s, 5)
		yes := true
		den, loft = f.room(f.alice, "den", f.bob), f.room(f.bob, "loft", f.alice)
		f.must(f.s.ChannelSettings(f.ctx, principalActor(f.op.ID), f.op.ID, f.general.ID, ChannelSettingsChange{TemporaryRoomLobby: &yes}, f.now))
		attic, err := f.s.CreateTemporaryRoom(f.ctx, f.alice.ID, "general", true, schema.CreateTemporaryRoomRequestV1{Name: "attic"}, f.now)
		if err != nil {
			t.Fatal(err)
		}
		f.must(f.s.AddChannelMember(f.ctx, "system", attic.ID, f.bob.ID, 0))
		return f, den, loft, attic
	}
	t.Run("the lobby", func(t *testing.T) {
		f, den, loft, attic := setup(t)
		// A manager bans nobody who decides approvals in the channel.
		f.exec("UPDATE channel_members SET can_decide = 0 WHERE channel_id = ?", f.lobby.ID)
		from := countRows(t, f.s, "audit_events")
		res, err := f.s.BanChannelMember(f.ctx, principalActor(f.mgr.ID), f.lobby.ID, f.bob.ID, f.mgr.ID)
		if err != nil || !res.Changed || !res.Cleaned || !slices.Equal(res.Rooms, []int64{den.ID, loft.ID}) {
			t.Fatalf("ban = %+v, %v; want rooms %d and %d", res, err, den.ID, loft.ID)
		}
		if f.in(f.lobby.ID, f.bob) || f.in(den.ID, f.bob) || f.in(loft.ID, f.bob) || !f.in(attic.ID, f.bob) || !f.in(f.general.ID, f.bob) {
			t.Error("bob should be out of the lobby and its two rooms, and in the rest")
		}
		if !f.in(den.ID, f.alice) || !f.in(loft.ID, f.alice) {
			t.Error("alice was taken out too")
		}
		if want := []string{fmt.Sprintf("%s member_removed principal=%d", principalActor(f.mgr.ID), f.bob.ID)}; !slices.Equal(f.auditOf(den.ID, from), want) {
			t.Errorf("den's audit = %q, want %q", f.auditOf(den.ID, from), want)
		}
		// bob owns loft no more (issue #3237): nobody is in its voice to have it.
		f.wantOwner(loft, Principal{})
		if manages, err := f.s.ManagesChannel(f.ctx, loft.ID, f.bob.ID); err != nil || manages {
			t.Errorf("a banned owner manages the room = %v, %v", manages, err)
		}
		if again := f.ban(f.lobby.ID, f.bob.ID); again.Changed || len(again.Rooms) != 0 {
			t.Errorf("the ban again = %+v, want nothing", again)
		}
		// The room bans nobody: with the lobby's ban lifted, bob joins again.
		f.must(f.s.UnbanChannelMember(f.ctx, principalActor(f.op.ID), f.lobby.ID, f.bob.ID, f.op.ID))
		f.must(f.s.JoinTemporaryRoom(f.ctx, den.ID, f.bob.ID, false, f.now))
	})
	t.Run("a repeated ban cleans a row that outlived it", func(t *testing.T) {
		f, den, _, _ := setup(t)
		f.exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, ?, 5)", f.lobby.ID, f.bob.ID, f.op.ID)
		if res := f.ban(f.lobby.ID, f.bob.ID); res.Changed || len(res.Rooms) != 2 || f.in(den.ID, f.bob) {
			t.Errorf("ban = %+v, bob in den %v", res, f.in(den.ID, f.bob))
		}
	})
	t.Run("a room", func(t *testing.T) {
		f, den, loft, _ := setup(t)
		res, err := f.s.BanChannelMember(f.ctx, principalActor(f.alice.ID), den.ID, f.bob.ID, f.alice.ID)
		if err != nil || len(res.Rooms) != 0 {
			t.Fatalf("ban = %+v, %v", res, err)
		}
		if f.in(den.ID, f.bob) || !f.in(loft.ID, f.bob) || !f.in(f.lobby.ID, f.bob) {
			t.Error("bob should be out of den alone")
		}
	})
}

// TestTemporaryRoomOwnerLiftsBans: a room's owner sees and lifts the
// bans they made, and not one a holder of manage_channels made, as a manager
// of an ordinary channel does.
func TestTemporaryRoomOwnerLiftsBans(t *testing.T) {
	f := newRoomFixture(t)
	dee := f.person("dee")
	room := f.room(f.alice, "den", f.bob, dee)
	f.must(f.s.BanChannelMember(f.ctx, principalActor(f.alice.ID), room.ID, f.bob.ID, f.alice.ID))
	f.ban(room.ID, dee.ID)
	lift := func(p Principal) error {
		_, err := f.s.UnbanChannelMember(f.ctx, principalActor(f.alice.ID), room.ID, p.ID, f.alice.ID)
		return err
	}
	if err := lift(f.bob); err != nil {
		t.Errorf("alice lifts her own ban = %v", err)
	}
	if err := lift(dee); !errors.Is(err, ErrManagerRefused) {
		t.Errorf("alice lifts an operator's ban = %v, want ErrManagerRefused", err)
	}
	if f.in(room.ID, f.bob) {
		t.Error("lifting a ban put bob back")
	}
}

// TestLeaveTemporaryRoom: anyone leaves a room, its last member too: an empty
// room is closed (issue #3236), not kept by whom it traps.
func TestLeaveTemporaryRoom(t *testing.T) {
	for _, access := range []schema.TemporaryRoomAccess{visibleRoom, invitedRoom} {
		t.Run(string(access), func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den", f.bob)
			if access == invitedRoom {
				f.mustAccess(room, access)
			}
			for _, p := range []Principal{f.bob, f.alice} {
				if err := f.s.LeaveChannel(f.ctx, room.ID, p.ID, f.now); err != nil || f.in(room.ID, p) {
					t.Errorf("%s leaves = %v", p.Name, err)
				}
			}
			if manages, err := f.s.ManagesChannel(f.ctx, room.ID, f.alice.ID); err != nil || manages {
				t.Errorf("an owner who left manages the room = %v, %v", manages, err)
			}
		})
	}
}

// TestWritesRefuseATemporaryRoom is 03 §6.9's explicit refusals at the store:
// every write that can name a room is ErrTemporaryRoomNotAllowed with the
// room's id, whether the room is member-visible or invite-only, and writes
// nothing. The same write naming an ordinary channel goes through, so the room
// is why.
func TestWritesRefuseATemporaryRoom(t *testing.T) {
	yes := true
	public, private := schema.ChannelPublic, schema.ChannelPrivate
	op := func(f *roomFixture) string { return principalActor(f.op.ID) }
	settings := func(req ChannelSettingsChange) func(*roomFixture, Channel) error {
		return func(f *roomFixture, ch Channel) error {
			_, err := f.s.ChannelSettings(f.ctx, op(f), f.op.ID, ch.ID, req, f.now)
			return err
		}
	}
	for _, tt := range []struct {
		name string
		do   func(f *roomFixture, ch Channel) error
		// visibleOnly: an invite-only room is refused before, as any
		// private channel is.
		visibleOnly bool
	}{
		{name: "an ordinary join", visibleOnly: true, do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.JoinChannel(f.ctx, ch.ID, f.person("joiner").ID, f.now)
			return err
		}},
		{name: "a member link's landing channel", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.CreateMemberLink(f.ctx, op(f), f.op.ID, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{ch.Name}}, InviteOptions{}, f.now)
			return err
		}},
		{name: "a legacy invite's channel", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.CreateInvite(f.ctx, op(f), f.op.ID, schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{ch.Name}}, InviteOptions{}, f.now)
			return err
		}},
		{name: "the settings' visibility", do: settings(ChannelSettingsChange{Visibility: &private})},
		{name: "the settings' visibility, public", do: settings(ChannelSettingsChange{Visibility: &public})},
		{name: "the settings' default", do: func(f *roomFixture, ch Channel) error {
			if !ch.Temporary {
				return settings(ChannelSettingsChange{Visibility: &public, Default: &yes})(f, ch)
			}
			return settings(ChannelSettingsChange{Default: &yes})(f, ch)
		}},
		{name: "open_channels", do: func(f *roomFixture, ch Channel) error {
			names := []string{ch.Name}
			_, err := f.s.PutJoinSettings(f.ctx, op(f), f.op.ID, schema.PutJoinSettingsRequestV1{OpenChannels: &names})
			return err
		}},
		{name: "setDefaultChannelTx", do: func(f *roomFixture, ch Channel) error {
			return f.s.withImmediateTx(f.ctx, func(tx execer) error {
				_, err := setDefaultChannelTx(f.ctx, tx, ch.ID, true, f.op.ID)
				return err
			})
		}},
		{name: "a manifest's grant", do: func(f *roomFixture, ch Channel) error {
			_, _, err := f.s.PutAgentManifest(f.ctx, op(f), f.agent().ID, grantReq(rw(ch.ID)))
			return err
		}},
		{name: "a hook", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.CreateHook(f.ctx, op(f), "tok", ch.ID, f.op.ID)
			return err
		}},
		{name: "a net", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.CreateNet(f.ctx, op(f), ch.ID, "alpha", f.op.ID)
			return err
		}},
		{name: "a bot policy", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.PutChannelBotPolicy(f.ctx, op(f), ch.ID, schema.PutChannelBotPolicyRequestV1{Bots: schema.ChannelBotsOff}, f.now)
			return err
		}},
		{name: "an upload", do: func(f *roomFixture, ch Channel) error {
			_, err := f.s.InsertFile(f.ctx, NewFile{Origin: PostingAuthenticated, ChannelID: ch.ID, UploaderID: f.op.ID, Filename: "a.txt", MediaType: "text/plain", Size: 1, SHA256: strings.Repeat("a", 64)})
			return err
		}},
	} {
		for _, access := range []schema.TemporaryRoomAccess{visibleRoom, invitedRoom} {
			if tt.visibleOnly && access == invitedRoom {
				continue
			}
			t.Run(tt.name+"/"+string(access), func(t *testing.T) {
				f := newRoomFixture(t)
				room := f.room(f.alice, "den", f.op)
				if access == invitedRoom {
					f.mustAccess(room, access)
				}
				tables := func() string {
					// Not the audit trail: some cases make a person or an agent.
					return fmt.Sprintf("%+v members=%d invites=%d hooks=%d nets=%d files=%d manifests=%d settings=%d", f.mustChannel(room.ID), countRows(t, f.s, fmt.Sprintf("channel_members WHERE channel_id = %d", room.ID)),
						countRows(t, f.s, "invites"), countRows(t, f.s, "hooks"), countRows(t, f.s, "nets"), countRows(t, f.s, "files"), countRows(t, f.s, "agent_manifests"), countRows(t, f.s, "server_settings"))
				}
				before := tables()
				if err := tt.do(f, room); !refusesRoom(err, room) {
					t.Fatalf("on the room = %v, want ErrTemporaryRoomNotAllowed on it", err)
				}
				if after := tables(); after != before {
					t.Errorf("the refusal wrote:\n%s\n%s", before, after)
				}
			})
		}
		t.Run(tt.name+"/an ordinary channel", func(t *testing.T) {
			f := newRoomFixture(t)
			f.must(f.s.AddChannelMember(f.ctx, "system", f.general.ID, f.op.ID, 0))
			if err := tt.do(f, f.mustChannel(f.general.ID)); err != nil {
				t.Errorf("on an ordinary channel = %v", err)
			}
		})
	}
}

// TestStoredLinksRefuseATemporaryRoom: a link or legacy invite that names a
// room all the same, written here straight to the database, admits nobody: the
// redemption and the preview are refused, no account is made and no use is
// spent. A closed room is an archived channel, and is only left out.
func TestStoredLinksRefuseATemporaryRoom(t *testing.T) {
	for _, tt := range []struct {
		name   string
		create func(f *roomFixture, channel string) string
	}{
		{"a member link", func(f *roomFixture, channel string) string {
			resp, err := f.s.CreateMemberLink(f.ctx, principalActor(f.op.ID), f.op.ID, schema.CreateInviteRequestV2{Kind: schema.InviteKindMember, LandingChannels: []string{"general", channel}}, InviteOptions{}, f.now)
			if err != nil {
				f.t.Fatal(err)
			}
			return resp.Code
		}},
		{"a legacy invite", func(f *roomFixture, channel string) string {
			resp, err := f.s.CreateInvite(f.ctx, principalActor(f.op.ID), f.op.ID, schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{"general", channel}}, InviteOptions{}, f.now)
			if err != nil {
				f.t.Fatal(err)
			}
			return resp.Code
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			room := f.room(f.alice, "den", f.op)
			code := HashInviteCode(tt.create(f, "lobby"))
			f.exec("UPDATE invite_channels SET channel_id = ? WHERE channel_id = ?", room.ID, f.lobby.ID)
			uses := func() (n int) {
				if err := f.s.db.QueryRow("SELECT uses FROM invites WHERE code_hash = ?", code).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			state, was, people := f.written(), uses(), countRows(t, f.s, "principals")
			if _, err := f.s.RedeemInvite(f.ctx, code, "newcomer", f.now); !refusesRoom(err, room) {
				t.Errorf("redeem = %v, want the room's refusal", err)
			}
			if err := f.s.CheckInviteForAccount(f.ctx, code, f.now); !refusesRoom(err, room) {
				t.Errorf("check = %v, want the room's refusal", err)
			}
			if f.written() != state || uses() != was || countRows(t, f.s, "principals") != people {
				t.Error("a refused redemption wrote something")
			}
			f.close(room)
			got, err := f.s.RedeemInvite(f.ctx, code, "newcomer", f.now)
			if err != nil {
				t.Fatalf("redeem with the room closed = %v", err)
			}
			if f.in(room.ID, got.Principal) || !f.in(f.general.ID, got.Principal) {
				t.Error("the newcomer should be in general and not in the closed room")
			}
		})
	}
}

// TestDisabledMemberHoldsNoPlace: a member who is disabled keeps their row in
// the room and leaves their place to someone else, for a join and for an add.
// Enabled again, they are still in the room, which is then over its capacity:
// that takes nobody out and lets nobody in.
func TestDisabledMemberHoldsNoPlace(t *testing.T) {
	for _, tt := range []struct {
		name string
		come func(f *roomFixture, room Channel, p Principal) error
	}{
		{"a join", func(f *roomFixture, room Channel, p Principal) error {
			_, err := f.s.JoinTemporaryRoom(f.ctx, room.ID, p.ID, false, f.now)
			return err
		}},
		{"an add", func(f *roomFixture, room Channel, p Principal) error {
			_, err := f.s.PutChannelMember(f.ctx, principalActor(f.alice.ID), room.ID, p.ID, f.alice.ID, nil)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newRoomFixture(t)
			dee, eve, fay := f.person("dee"), f.person("eve"), f.person("fay")
			for _, p := range []Principal{dee, eve, fay} {
				f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, p.ID, 0))
			}
			room := f.room(f.alice, "den", dee)
			f.exec("UPDATE channels SET capacity = 2 WHERE id = ?", room.ID)
			if err := tt.come(f, room, eve); !errors.Is(err, ErrRoomFull) {
				t.Fatalf("into the full room = %v, want ErrRoomFull", err)
			}
			f.exec("UPDATE principals SET disabled_at = 5 WHERE id = ?", dee.ID)
			if err := tt.come(f, room, eve); err != nil {
				t.Fatalf("into the disabled member's place = %v", err)
			}
			if err := tt.come(f, room, fay); !errors.Is(err, ErrRoomFull) {
				t.Errorf("into the room, full again = %v, want ErrRoomFull", err)
			}
			f.exec("UPDATE principals SET disabled_at = NULL WHERE id = ?", dee.ID)
			for _, p := range []Principal{f.alice, dee, eve} {
				if !f.in(room.ID, p) {
					t.Errorf("%s is out of the room", p.Name)
				}
			}
			if err := tt.come(f, room, fay); !errors.Is(err, ErrRoomFull) {
				t.Errorf("into the room over its capacity = %v, want ErrRoomFull", err)
			}
		})
	}
}

// TestAppliedScopeRequestRefusesARoom: an agent's wider manifest is raised on
// an ordinary channel and approved; the channel is a room by the time it is
// applied. The write refuses it: the manifest stays as it was, and the same
// request applied to the ordinary channel goes through.
func TestAppliedScopeRequestRefusesARoom(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	approval := f.raise(t, ctx, f.op, grantReq(rw(f.c.ID)))
	if err := f.decide(t, approval, f.op2.ID, AgentScopeApproveOption); err != nil {
		t.Fatal(err)
	}
	req := f.requestOf(t, approval)
	mark := func(temporary int) {
		t.Helper()
		if _, err := f.s.db.Exec("UPDATE channels SET temporary = ?, lobby_id = ?, room_owner_id = ? WHERE id = ?", temporary, f.d.ID, f.op.ID, f.c.ID); err != nil {
			t.Fatal(err)
		}
	}
	mark(1)
	var refused *TemporaryRoomError
	if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID); !errors.As(err, &refused) || refused.RoomID != f.c.ID {
		t.Fatalf("apply on a room = %v, want its refusal", err)
	}
	if m, had := f.manifestOf(t); had {
		t.Errorf("the refused apply wrote %+v", m)
	}
	if _, _, err := f.s.PutAgentManifest(ctx, f.ownerA, f.agent.ID, grantReq(rw(f.c.ID))); !errors.As(err, &refused) {
		t.Errorf("the owner's direct write = %v, want the refusal", err)
	}
	mark(0)
	if _, err := f.s.ApplyAgentScopeRequest(ctx, principalActor(f.op.ID), f.op.ID, req.ID); err != nil {
		t.Errorf("apply on the ordinary channel = %v", err)
	}
}

// TestTemporaryRoomAccessRaces settles each pair of writes that meet, from two
// connections to one database: whatever the order, nobody ends in a room that
// the state left behind does not admit them to.
func TestTemporaryRoomAccessRaces(t *testing.T) {
	const tries = 12
	race := func(t *testing.T, stores [2]*Store, acts ...func(s *Store) error) []error {
		t.Helper()
		errs := make([]error, len(acts))
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i, act := range acts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = act(stores[i%2])
			}()
		}
		close(start)
		wg.Wait()
		return errs
	}
	setup := func(t *testing.T) (*roomFixture, [2]*Store, []Principal) {
		path := newTestDBPath(t)
		f := newRoomFixtureAt(t, path)
		other := openTestStoreAt(t, path)
		var people []Principal
		for i := range tries {
			people = append(people, f.person(fmt.Sprintf("racer-%d", i)))
		}
		return f, [2]*Store{f.s, other}, people
	}
	ctx := context.Background()

	t.Run("the last places", func(t *testing.T) {
		f, stores, people := setup(t)
		room := f.room(f.alice, "den")
		f.exec("UPDATE channels SET capacity = 3 WHERE id = ?", room.ID)
		var acts []func(*Store) error
		for i, p := range people {
			if i%3 == 0 { // by the owner's add, which counts the same places
				acts = append(acts, func(s *Store) error {
					_, err := s.PutChannelMember(ctx, principalActor(f.alice.ID), room.ID, p.ID, f.alice.ID, nil)
					return err
				})
				continue
			}
			acts = append(acts, func(s *Store) error {
				_, err := s.JoinTemporaryRoom(ctx, room.ID, p.ID, false, time.Now())
				return err
			})
		}
		won := 0
		for i, err := range race(t, stores, acts...) {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, ErrRoomFull):
				t.Errorf("try %d = %v, want ErrRoomFull", i, err)
			}
		}
		if members := countRows(t, f.s, fmt.Sprintf("channel_members WHERE channel_id = %d", room.ID)); won != 2 || members != 3 {
			t.Errorf("%d got in and %d are in the room, want 2 and 3", won, members)
		}
	})

	t.Run("joins and the switch to invite-only", func(t *testing.T) {
		f, stores, people := setup(t)
		for i, p := range people {
			f.now = f.now.Add(2 * time.Hour) // past the hour's creations
			room := f.room(f.alice, fmt.Sprintf("den %d", i))
			errs := race(t, stores,
				func(s *Store) error {
					_, err := s.JoinTemporaryRoom(ctx, room.ID, p.ID, false, f.now)
					return err
				},
				func(s *Store) error {
					to := invitedRoom
					_, err := s.UpdateTemporaryRoom(ctx, principalActor(f.alice.ID), room.ID, schema.PutTemporaryRoomRequestV1{Access: &to}, f.now, ChannelRenameOptions{CallerID: f.alice.ID})
					return err
				})
			if errs[1] != nil {
				t.Fatalf("switch = %v", errs[1])
			}
			if errs[0] != nil && !errors.Is(errs[0], ErrNotFound) {
				t.Errorf("join = %v", errs[0])
			}
			// The trail says which came first: an admission after the switch
			// is the fault.
			switched := false
			for _, line := range f.auditOf(room.ID, 0) {
				switched = switched || strings.Contains(line, "temporary_room_access_changed")
				if switched && strings.HasPrefix(line, principalActor(p.ID)+" member_added") {
					t.Errorf("a join was admitted after the switch: %q", f.auditOf(room.ID, 0))
				}
			}
			if f.in(room.ID, p) != (errs[0] == nil) {
				t.Errorf("join = %v, in the room %v", errs[0], f.in(room.ID, p))
			}
			f.close(room)
		}
	})

	t.Run("joins, adds and a ban", func(t *testing.T) {
		f, stores, people := setup(t)
		room := f.room(f.alice, "den")
		for i, p := range people {
			ch := []int64{f.lobby.ID, room.ID}[i%2]
			for _, err := range race(t, stores,
				func(s *Store) error {
					if i%4 < 2 {
						_, err := s.JoinTemporaryRoom(ctx, room.ID, p.ID, false, time.Now())
						return err
					}
					_, err := s.PutChannelMember(ctx, principalActor(f.alice.ID), room.ID, p.ID, f.alice.ID, nil)
					return err
				},
				func(s *Store) error {
					_, err := s.BanChannelMember(ctx, principalActor(f.op.ID), ch, p.ID, f.op.ID)
					return err
				}) {
				if err != nil && !errors.Is(err, ErrChannelNotJoinable) && !errors.Is(err, ErrNotAddable) {
					t.Errorf("racer %d = %v", i, err)
				}
			}
			if f.in(room.ID, p) {
				t.Errorf("racer %d is banned and in the room", i)
			}
		}
	})

	t.Run("a ban and the switch back", func(t *testing.T) {
		f, stores, people := setup(t)
		room := f.room(f.alice, "den")
		for i, p := range people {
			f.exec("UPDATE channels SET visibility = 'private' WHERE id = ?", room.ID)
			f.must(f.s.AddChannelMember(ctx, "system", room.ID, p.ID, 0))
			for _, err := range race(t, stores,
				func(s *Store) error {
					_, err := s.BanChannelMember(ctx, principalActor(f.op.ID), f.lobby.ID, p.ID, f.op.ID)
					return err
				},
				func(s *Store) error {
					to := visibleRoom
					_, err := s.UpdateTemporaryRoom(ctx, principalActor(f.alice.ID), room.ID, schema.PutTemporaryRoomRequestV1{Access: &to}, time.Now(), ChannelRenameOptions{CallerID: f.alice.ID})
					return err
				}) {
				if err != nil {
					t.Fatalf("racer %d = %v", i, err)
				}
			}
			if f.in(room.ID, p) {
				t.Errorf("racer %d is banned from the lobby and in a member-visible room", i)
			}
		}
	})
}
