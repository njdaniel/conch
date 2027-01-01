package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// holds gives f.agent both halves of voice in c, records a session of its in
// c's room under a credential that maker made (0: the host), and returns the
// room and the credential.
func (f *scopeFixture) holds(t *testing.T, maker int64) (VoiceRoom, int64) {
	t.Helper()
	ctx := context.Background()
	cred := f.voiceAgent(t, withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)))
	if maker != 0 {
		cred = f.madeBy(t, maker, 0, f.agent.ID)
	}
	room, err := f.s.ChannelVoiceRoom(ctx, f.c.ID)
	mustDo(t, err)
	mustDo(t, f.s.RecordVoiceHolder(ctx, room.ID, f.agent.ID, cred))
	return room, cred
}

// TestAgentHolders is the holder rule for an agent (issue #3243): everything
// that ends a person's holding ends an agent's, for the same reason, and what
// the routes ask of an agent beside is asked here, each with a reason of its
// own. A route's answer is on every row: the two never disagree.
func TestAgentHolders(t *testing.T) {
	ctx := context.Background()
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	put := func(t *testing.T, f *scopeFixture, req schema.PutAgentManifestRequestV1) {
		_, _, err := f.s.PutAgentManifest(ctx, "system", f.agent.ID, req)
		mustDo(t, err)
	}
	both := VoiceGiven{Listen: true, Talk: true}
	shared, filmed := both.Or(VoiceGiven{Share: true}), both.Or(VoiceGiven{Camera: true})
	off := func(perms ...schema.Permission) func(*testing.T, *scopeFixture, int64) {
		return func(t *testing.T, f *scopeFixture, _ int64) {
			for _, p := range perms {
				f.setCell(t, schema.PermissionRoleMember, p, false)
			}
		}
	}
	for _, tt := range []struct {
		name string
		// made: xena, an operator in the channel, made the credential, not
		// the host.
		made bool
		end  func(t *testing.T, f *scopeFixture, cred int64)
		// given is what the agent was given, both halves when nil; never
		// says that nobody knows.
		given *VoiceGiven
		never bool
		want  string
		// half: a route still lets the agent in, with what is left.
		half bool
	}{
		{name: "in good standing", end: func(*testing.T, *scopeFixture, int64) {}},
		{name: "in good standing, its credential made by a person", made: true, end: func(*testing.T, *scopeFixture, int64) {}},
		{name: "disabled", want: VoiceRotatePrincipalDisabled, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.DisablePrincipal(ctx, "system", f.agent.ID)
			mustDo(t, err)
		}},
		{name: "removed from the channel", want: VoiceRotateMemberRemoved, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.agent.ID)
			mustDo(t, err)
		}},
		{name: "its credential revoked", want: VoiceRotateRevoked, end: func(t *testing.T, f *scopeFixture, cred int64) {
			mustDo(t, f.s.RevokeCredential(ctx, "system", cred))
		}},
		{name: "no voice.join", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, voiceReq(f.c.ID, listen, talk))
		}},
		{name: "no grant in the channel", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, withVoiceJoin(voiceReq(f.d.ID, listen, talk)))
		}},
		{name: "a sponsor who may not sponsor", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.mustExec(t, "UPDATE principals SET role = 'member' WHERE id = ?", f.op.ID)
		}},
		{name: "the sponsor out of the channel", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.op.ID)
			mustDo(t, err)
		}},
		{name: "a temporary room", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) { f.makeTemporary(t, f.c.ID) }},
		{name: "no voice_talk any more", want: VoiceRotateAgentManifest, half: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, withVoiceJoin(voiceReq(f.c.ID, listen)))
		}},
		{name: "no voice_listen any more", want: VoiceRotateAgentManifest, half: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, withVoiceJoin(voiceReq(f.c.ID, talk)))
		}},
		{name: "a half it was never given", given: &VoiceGiven{Listen: true}, half: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, withVoiceJoin(voiceReq(f.c.ID, listen)))
		}},
		{name: "a half, and nobody knows what it was given", never: true, half: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			put(t, f, withVoiceJoin(voiceReq(f.c.ID, listen)))
		}},
		{name: "no share_screen any more", given: &shared, want: VoiceRotateAgentBrake, half: true, end: off(schema.PermShareScreen)},
		{name: "no use_camera any more", given: &filmed, want: VoiceRotateAgentBrake, half: true, end: off(schema.PermUseCamera)},
		{name: "no share_screen, and it was given a camera", given: &filmed, half: true, end: off(schema.PermShareScreen)},
		{name: "no use_camera, and it was given a share", given: &shared, half: true, end: off(schema.PermUseCamera)},
		{name: "neither, and it was given neither", half: true, end: off(schema.PermShareScreen, schema.PermUseCamera)},
		{name: "neither, and nobody knows what it was given", never: true, half: true, end: off(schema.PermShareScreen, schema.PermUseCamera)},
		{name: "no share_screen and no voice_talk", given: &shared, want: VoiceRotateAgentManifest, half: true, end: func(t *testing.T, f *scopeFixture, cred int64) {
			off(schema.PermShareScreen)(t, f, cred)
			put(t, f, withVoiceJoin(voiceReq(f.c.ID, listen)))
		}},
		{name: "a share given and its switch off", given: &shared, want: VoiceRotateAgentBrake, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.agent.ID)
		}},
		{name: "its own switch off", want: VoiceRotateAgentBrake, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.agent.ID)
		}},
		{name: "the members' cell off", want: VoiceRotateAgentBrake, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.setCell(t, schema.PermissionRoleMember, schema.PermUseVoice, false)
		}},
		{name: "the maker's switch off", made: true, want: VoiceRotateAgentIssuer, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE name = 'xena'")
		}},
		{name: "the sponsor's switch off", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.SetVoiceAllowed(ctx, "system", 0, f.op.ID, false)
			mustDo(t, err)
		}},
		{name: "the sponsor without use_voice", want: VoiceRotateAgentManifest, end: func(t *testing.T, f *scopeFixture, _ int64) {
			f.setCell(t, schema.PermissionRoleOperator, schema.PermUseVoice, false)
		}},
		{name: "somebody unknown behind it", want: VoiceRotateAgentIssuer, end: func(t *testing.T, f *scopeFixture, cred int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", cred)
		}},
		{name: "somebody further back without voice", want: VoiceRotateAgentIssuer, end: func(t *testing.T, f *scopeFixture, cred int64) {
			f.mustExec(t, "UPDATE credentials SET issued_by = ?, made_with = ? WHERE id = ?",
				f.owner2.ID, f.madeBy(t, f.op2.ID, 0, f.owner2.ID), cred)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			maker := int64(0)
			if tt.made {
				maker = f.operator(t, "xena").ID
				_, err := f.s.AddChannelMember(ctx, "system", f.c.ID, maker, 0)
				mustDo(t, err)
			}
			room, cred := f.holds(t, maker)
			hold := VoiceHold{RoomID: room.ID, PrincipalID: f.agent.ID}
			given := map[VoiceHold]VoiceGiven{hold: both}
			if tt.given != nil {
				given[hold] = *tt.given
			}
			if tt.never {
				given = nil
			}
			if v, err := f.s.InvalidVoiceRoomsGiven(ctx, time.Now(), given); err != nil || len(v) != 0 {
				t.Fatalf("before: %+v, %v; want a valid room", v, err)
			}
			tt.end(t, f, cred)
			got, err := f.s.InvalidVoiceRoomsGiven(ctx, time.Now(), given)
			mustDo(t, err)
			var want []VoiceViolation
			if tt.want != "" {
				want = []VoiceViolation{{Room: room, Reason: tt.want}}
			}
			if !slices.EqualFunc(got, want, func(a, b VoiceViolation) bool {
				return a.Room.ID == b.Room.ID && a.Room.RoomName == b.Room.RoomName && a.Reason == b.Reason
			}) {
				t.Errorf("invalid = %+v, want %+v", got, want)
			}

			// What a route says: AgentVoiceIn, for a live credential.
			v, err := f.s.AgentVoiceIn(ctx, f.agent.ID, f.c.ID, cred)
			mustDo(t, err)
			live, err := f.s.CredentialLive(ctx, cred)
			mustDo(t, err)
			admitted := live && v.Any() && v.Held
			if want := tt.want == "" || tt.half; admitted != want || (live && (v.Loss == "") != want) {
				t.Errorf("a route admits the agent: %v (%+v), want %v", admitted, v, want)
			}
			whole, err := f.s.VoiceRoomHasInvalidHolder(ctx, room.ID, time.Now())
			mustDo(t, err)
			if want := tt.want != "" && !tt.half; whole != want {
				t.Errorf("the room has an invalid holder by the store alone: %v, want %v", whole, want)
			}
			if !live { // a pass asks that too, where a route's caller did
				v = AgentVoice{Loss: VoiceRotateRevoked}
			}
			if held, found, err := f.s.AgentVoiceHeld(ctx, f.agent.ID, f.c.ID); err != nil || !found || held.Loss != v.Loss || held.Listen != v.Listen || held.Talk != v.Talk || held.Share != v.Share || held.Camera != v.Camera {
				t.Errorf("held = %+v, %v, %v; want what the route reads, %+v", held, found, err, v)
			}
		})
	}
}

// TestAgentHoldersAmongPeople: the rule about agents touches no person. A
// person who loses voice holds the room as before, a person's reason stands
// before an agent's, and every invalid room is returned once.
func TestAgentHoldersAmongPeople(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	room, _ := f.holds(t, 0)
	xena := f.operator(t, "xena")
	_, err := f.s.AddChannelMember(ctx, "system", f.c.ID, xena.ID, 0)
	mustDo(t, err)
	person := f.hostCred(t, xena.ID)
	mustDo(t, f.s.RecordVoiceHolder(ctx, room.ID, xena.ID, person))
	other, err := f.s.ChannelVoiceRoom(ctx, f.d.ID)
	mustDo(t, err)
	_, err = f.s.AddChannelMember(ctx, "system", f.d.ID, f.agent.ID, 0)
	mustDo(t, err)
	mustDo(t, f.s.RecordVoiceHolder(ctx, other.ID, f.agent.ID, f.hostCred(t, f.agent.ID)))
	reasons := func(want ...string) {
		t.Helper()
		got, err := f.s.InvalidVoiceRooms(ctx, time.Now())
		mustDo(t, err)
		var rs []string
		for i, v := range got {
			rs = append(rs, v.Reason)
			if i > 0 && got[i-1].Room.ID >= v.Room.ID {
				t.Errorf("rooms out of order or twice: %+v", got)
			}
		}
		if !slices.Equal(rs, want) {
			t.Errorf("reasons %q, want %q", rs, want)
		}
	}
	// The agent has no grant in the second channel.
	reasons(VoiceRotateAgentManifest)
	f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", xena.ID)
	reasons(VoiceRotateAgentManifest)
	f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.agent.ID)
	reasons(VoiceRotateAgentBrake, VoiceRotateAgentManifest)
	mustDo(t, f.s.RevokeCredential(ctx, "system", person))
	reasons(VoiceRotateRevoked, VoiceRotateAgentManifest)
	agents, err := f.s.AgentsAmong(ctx, []int64{xena.ID, f.agent.ID, 1 << 40, f.agent.ID})
	if err != nil || !slices.Equal(agents, []int64{f.agent.ID}) {
		t.Errorf("agents = %v, %v", agents, err)
	}
	if _, found, err := f.s.AgentVoiceHeld(ctx, xena.ID, f.d.ID); err != nil || found {
		t.Errorf("a session was found where there is none: %v, %v", found, err)
	}
	if _, err := f.s.VoiceRoomHasInvalidHolder(ctx, 0, time.Now()); err == nil {
		t.Error("room id 0 asked about every room")
	}
}

// TestUnreadableAgentHolder: an agent that cannot be judged is an error and
// hides no other holder, before it or after it, and nobody takes the error for
// an answer.
func TestUnreadableAgentHolder(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	room, _ := f.holds(t, 0) // first in the order of rooms
	other, err := f.s.ChannelVoiceRoom(ctx, f.d.ID)
	mustDo(t, err)
	second, err := f.s.CreatePrincipal(ctx, PrincipalAgent, "second") // with no grant at all
	mustDo(t, err)
	_, err = f.s.AddChannelMember(ctx, "system", f.d.ID, second.ID, 0)
	mustDo(t, err)
	mustDo(t, f.s.RecordVoiceHolder(ctx, other.ID, second.ID, f.hostCred(t, second.ID)))
	f.mustExec(t, "UPDATE agent_manifests SET created_at = 'x' WHERE principal_id = ?", f.agent.ID)

	got, err := f.s.InvalidVoiceRooms(ctx, time.Now())
	if err == nil || len(got) != 1 || got[0].Room.ID != other.ID || got[0].Reason != VoiceRotateAgentManifest {
		t.Errorf("invalid = %+v, %v; want the other agent's room and an error", got, err)
	}
	if invalid, err := f.s.VoiceRoomHasInvalidHolder(ctx, room.ID, time.Now()); err == nil || invalid {
		t.Errorf("the room has an invalid holder: %v, %v; want an error alone", invalid, err)
	}
	if _, _, rotated, err := f.s.RotateExpiredVoiceRoom(ctx, room.ID, time.Now()); err == nil || rotated {
		t.Errorf("checked rotation with nobody known to be invalid: %v, %v; want an error alone", rotated, err)
	}

	// A person in the same room whose credential ran out is enough.
	cred := f.hostCred(t, f.op.ID)
	mustDo(t, f.s.RecordVoiceHolder(ctx, room.ID, f.op.ID, cred))
	f.mustExec(t, "UPDATE credentials SET expires_at = 1 WHERE id = ?", cred)
	if invalid, err := f.s.VoiceRoomHasInvalidHolder(ctx, room.ID, time.Now()); err != nil || !invalid {
		t.Errorf("a room with a holder known to be invalid: %v, %v", invalid, err)
	}
	if _, reason, rotated, err := f.s.RotateExpiredVoiceRoom(ctx, room.ID, time.Now()); err != nil || !rotated || reason != VoiceRotateExpired {
		t.Errorf("checked rotation: %v, %q, %v; want it rotated as expired", rotated, reason, err)
	}
}

// TestAgentVoiceIssuers: everybody but the agent who made a credential that a
// session of the agent in this room came with, each once; not the makers of
// its other credentials, and nobody of another agent's sessions.
func TestAgentVoiceIssuers(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	room, _ := f.holds(t, 0)
	require := func(when string, want ...int64) {
		t.Helper()
		got, err := f.s.AgentVoiceIssuers(ctx, f.agent.ID, room.ID)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v; want %v", when, got, err, want)
		}
	}
	hold := func(id, cred int64) int64 {
		mustDo(t, f.s.RecordVoiceHolder(ctx, room.ID, id, cred))
		return cred
	}
	require("the host")
	if got, err := f.s.AgentVoiceIssuers(ctx, f.agent.ID, room.ID+1); err == nil {
		t.Errorf("a room it has no session in: %v, want an error", got)
	}
	hold(f.agent.ID, f.madeBy(t, f.agent.ID, 0, f.agent.ID))
	require("and itself")
	hold(f.agent.ID, f.madeBy(t, f.op2.ID, 0, f.agent.ID))
	require("and an operator", f.op2.ID)
	hold(f.agent.ID, f.madeBy(t, f.op.ID, 0, f.agent.ID))
	hold(f.agent.ID, f.madeBy(t, f.op2.ID, 0, f.agent.ID))
	want := []int64{f.op.ID, f.op2.ID}
	slices.Sort(want)
	require("and another, and the first again", want...)
	f.madeBy(t, f.owner2.ID, 0, f.agent.ID)
	hold(f.op.ID, f.madeBy(t, f.owner2.ID, 0, f.op.ID))
	other, err := f.s.ChannelVoiceRoom(ctx, f.d.ID)
	mustDo(t, err)
	mustDo(t, f.s.RecordVoiceHolder(ctx, other.ID, f.agent.ID, f.madeBy(t, f.owner2.ID, 0, f.agent.ID)))
	require("an owner's, for no session, for somebody else's, and in another room", want...)
	old := hold(f.agent.ID, f.madeBy(t, f.owner2.ID, 0, f.agent.ID))
	f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", old)
	if got, err := f.s.AgentVoiceIssuers(ctx, f.agent.ID, room.ID); err == nil {
		t.Errorf("one whose makers are not on record: %v, want an error", got)
	}
}
