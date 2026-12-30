package store

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// mediaPerms are the three permissions of voice.
var mediaPerms = []schema.Permission{schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera}

// setCell writes one stored cell of the permissions document.
func (f *scopeFixture) setCell(t *testing.T, role schema.PermissionRole, perm schema.Permission, on bool) {
	t.Helper()
	f.mustExec(t, `INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES (?, ?, ?, 0)
		ON CONFLICT (role, permission) DO UPDATE SET granted = excluded.granted`, string(role), string(perm), on)
}

// TestAgentMediaHeldIsAMembers is the parity of issue #3242: over every
// setting of the member column's three cells and of the voice switch, an
// agent holds each act exactly when a member with the same switch does. The
// operator column is on throughout (a member never holds what operators do
// not), and the agent is an operator in half of the rows, so an answer read
// from there differs.
func TestAgentMediaHeldIsAMembers(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	person, err := f.s.CreatePrincipal(ctx, PrincipalHuman, "person")
	mustDo(t, err)
	held, refused := 0, 0
	for cells := range 1 << len(mediaPerms) {
		for i, perm := range mediaPerms {
			f.setCell(t, schema.PermissionRoleMember, perm, cells&(1<<i) != 0)
			f.setCell(t, schema.PermissionRoleOperator, perm, true)
		}
		for _, allowed := range []bool{true, false} {
			for _, role := range []Role{RoleMember, RoleOperator} {
				f.mustExec(t, "UPDATE principals SET voice_allowed = ? WHERE id IN (?, ?)", allowed, person.ID, f.agent.ID)
				f.mustExec(t, "UPDATE principals SET role = ? WHERE id = ?", string(role), f.agent.ID)
				for _, perm := range mediaPerms {
					want, err := f.s.Permitted(ctx, person.ID, perm)
					mustDo(t, err)
					got, err := f.s.AgentMediaHeld(ctx, f.agent.ID, perm)
					mustDo(t, err)
					if got != want {
						t.Errorf("cells %03b, voice allowed %v, agent a %s: agent %v, member %v on %s", cells, allowed, role, got, want, perm)
					}
					if want {
						held++
					} else {
						refused++
					}
					if ok, err := f.s.Permitted(ctx, f.agent.ID, perm); err != nil || ok {
						t.Errorf("permittedTx says an agent holds %s (%v), which is not its to say", perm, err)
					}
				}
			}
		}
	}
	if held == 0 || refused == 0 {
		t.Fatalf("the table never varied: %d held, %d refused", held, refused)
	}
}

// TestAgentMediaHeldRefuses: anything but an agent in good standing and one
// of the three permissions is a no.
func TestAgentMediaHeldRefuses(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	if ok, err := f.s.AgentMediaHeld(ctx, f.agent.ID, schema.PermUseVoice); err != nil || !ok {
		t.Fatalf("the fixture's agent holds use_voice = %v, %v, want yes", ok, err)
	}
	check := func(name string, id int64, perm schema.Permission) {
		t.Helper()
		if ok, err := f.s.AgentMediaHeld(ctx, id, perm); err != nil || ok {
			t.Errorf("%s: held = %v, %v, want no", name, ok, err)
		}
	}
	check("a person", f.op.ID, schema.PermUseVoice)
	check("an owner", f.owner.ID, schema.PermUseVoice)
	check("nobody", 1<<40, schema.PermUseVoice)
	for _, perm := range schema.Permissions {
		if !slices.Contains(mediaPerms, perm) {
			check("another permission", f.agent.ID, perm)
		}
	}
	f.mustExec(t, "UPDATE principals SET hidden_at = 1, disabled_at = 1 WHERE id = ?", f.agent.ID)
	check("a hidden agent", f.agent.ID, schema.PermUseVoice)
	f.mustExec(t, "UPDATE principals SET hidden_at = NULL, disabled_at = 1 WHERE id = ?", f.agent.ID)
	check("a disabled agent", f.agent.ID, schema.PermUseVoice)
}

// hostCred makes a credential for target on the host.
func (f *scopeFixture) hostCred(t *testing.T, target int64) int64 {
	t.Helper()
	c, _, err := f.s.CreateCredential(context.Background(), "system", target, "host", nil)
	mustDo(t, err)
	return c.ID
}

// madeBy is a credential of target's that maker made with the credential with
// (0: a sign-in of their own), as the row records it; the rules on who may
// make one for whom are not this file's subject.
func (f *scopeFixture) madeBy(t *testing.T, maker, with, target int64) int64 {
	t.Helper()
	id := f.hostCred(t, target)
	f.mustExec(t, "UPDATE credentials SET issued_by = ?, made_with = ? WHERE id = ?", maker, with, id)
	return id
}

// voiceAgent gives f.agent the manifest req and a place in channel c, and
// returns a credential the host made for it.
func (f *scopeFixture) voiceAgent(t *testing.T, req schema.PutAgentManifestRequestV1) int64 {
	t.Helper()
	ctx := context.Background()
	_, _, err := f.s.PutAgentManifest(ctx, "system", f.agent.ID, req)
	mustDo(t, err)
	if in, err := f.s.IsChannelMember(ctx, f.c.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	} else if !in {
		_, err := f.s.AddChannelMember(ctx, "system", f.c.ID, f.agent.ID, 0)
		mustDo(t, err)
	}
	return f.hostCred(t, f.agent.ID)
}

// TestAgentVoiceInGrants: what a manifest gives in a channel, and what takes
// all of it away.
func TestAgentVoiceInGrants(t *testing.T) {
	ctx := context.Background()
	listen, talk := schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	both := func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
		return withVoiceJoin(voiceReq(f.c.ID, listen, talk))
	}
	for _, tt := range []struct {
		name         string
		req          func(f *scopeFixture) schema.PutAgentManifestRequestV1
		after        func(t *testing.T, f *scopeFixture)
		listen, talk bool
	}{
		{name: "both", req: both, listen: true, talk: true},
		{name: "listen only", listen: true, req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
			return withVoiceJoin(voiceReq(f.c.ID, listen))
		}},
		{name: "talk only", talk: true, req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
			return withVoiceJoin(voiceReq(f.c.ID, talk))
		}},
		{name: "neither", req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return withVoiceJoin(voiceReq(f.c.ID)) }},
		{name: "no voice.join", req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 { return voiceReq(f.c.ID, listen, talk) }},
		{name: "granted in another channel", req: func(f *scopeFixture) schema.PutAgentManifestRequestV1 {
			return withVoiceJoin(voiceReq(f.d.ID, listen, talk))
		}},
		{name: "not a member", req: both, after: func(t *testing.T, f *scopeFixture) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.agent.ID)
			mustDo(t, err)
		}},
		{name: "a temporary room", req: both, after: func(t *testing.T, f *scopeFixture) { f.makeTemporary(t, f.c.ID) }},
		{name: "disabled", req: both, after: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "UPDATE principals SET disabled_at = 1 WHERE id = ?", f.agent.ID)
		}},
		{name: "a sponsor who may not sponsor", req: both, after: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "UPDATE principals SET disabled_at = 1 WHERE id = ?", f.op.ID)
		}},
		{name: "a manifest that does not decode", req: both, after: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "UPDATE agent_manifests SET capabilities = 'x' WHERE principal_id = ?", f.agent.ID)
		}},
		{name: "no manifest", req: both, after: func(t *testing.T, f *scopeFixture) {
			f.mustExec(t, "DELETE FROM agent_manifests WHERE principal_id = ?", f.agent.ID)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			cred := f.voiceAgent(t, tt.req(f))
			if tt.after != nil {
				tt.after(t, f)
			}
			v, err := f.s.AgentVoiceIn(ctx, f.agent.ID, f.c.ID, cred)
			mustDo(t, err)
			if v.Listen != tt.listen || v.Talk != tt.talk || v.MakersUnknown || v.Issuer != 0 {
				t.Errorf("voice in the channel = %+v, want listen %v and talk %v", v, tt.listen, tt.talk)
			}
			if v.Any() != v.Manifest.Allows(schema.CapabilityVoiceJoin) {
				t.Errorf("voice %v with manifest %+v: the manifest goes with a yes and only with one", v.Any(), v.Manifest)
			}
			ids, anywhere, err := f.s.AgentVoiceChannels(ctx, f.agent.ID, cred)
			mustDo(t, err)
			var want []int64
			if tt.listen || tt.talk {
				want = []int64{f.c.ID}
			}
			if !slices.Equal(ids, want) || anywhere.Listen != tt.listen || anywhere.Talk != tt.talk {
				t.Errorf("channels = %v, anywhere %+v, want %v", ids, anywhere, want)
			}
		})
	}
}

// makeTemporary turns a channel into a temporary room underneath the store.
func (f *scopeFixture) makeTemporary(t *testing.T, channelID int64) {
	t.Helper()
	f.mustExec(t, "UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = 5 WHERE id = ?", f.standing.ID, f.op.ID, channelID)
}

// TestAgentVoiceInMakers is the issuer rule of issue #3242, whose security
// review replaced "the issuer" with everyone behind the credential: each must
// be the agent, the host, an owner, or hold use_voice now and be a member of
// the channel. A step that was never recorded is nobody's word for it.
func TestAgentVoiceInMakers(t *testing.T) {
	ctx := context.Background()
	type made struct{ cred, issuer int64 }
	by := func(who func(f *scopeFixture) int64) func(t *testing.T, f *scopeFixture) made {
		return func(t *testing.T, f *scopeFixture) made {
			return made{f.madeBy(t, who(f), 0, f.agent.ID), who(f)}
		}
	}
	sponsor := func(f *scopeFixture) int64 { return f.op.ID }
	outsider := func(f *scopeFixture) int64 { return f.op2.ID }
	for _, tt := range []struct {
		name    string
		make    func(t *testing.T, f *scopeFixture) made
		after   func(t *testing.T, f *scopeFixture, cred int64)
		ok      bool
		unknown bool
	}{
		{name: "the host", ok: true, make: func(t *testing.T, f *scopeFixture) made { return made{f.hostCred(t, f.agent.ID), 0} }},
		{name: "the agent itself", ok: true, make: func(t *testing.T, f *scopeFixture) made {
			return made{f.madeBy(t, f.agent.ID, f.hostCred(t, f.agent.ID), f.agent.ID), 0}
		}},
		{name: "an owner outside the channel", ok: true, make: by(func(f *scopeFixture) int64 { return f.owner2.ID })},
		{name: "an operator with voice, in the channel", ok: true, make: by(sponsor)},
		{name: "an operator with voice, not in the channel", make: by(outsider)},
		{name: "an operator whose voice is switched off", make: by(sponsor), after: func(t *testing.T, f *scopeFixture, _ int64) {
			f.mustExec(t, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.op.ID)
		}},
		{name: "an operator whose role has no use_voice", make: by(sponsor), after: func(t *testing.T, f *scopeFixture, _ int64) {
			f.setCell(t, schema.PermissionRoleOperator, schema.PermUseVoice, false)
		}},
		{name: "somebody who has left the channel", make: by(sponsor), after: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.op.ID)
			mustDo(t, err)
		}},
		{name: "an owner now disabled", make: by(func(f *scopeFixture) int64 { return f.owner2.ID }), after: func(t *testing.T, f *scopeFixture, cred int64) {
			// Disabling them ends their own access, not what they made for an
			// agent somebody else sponsors: the maker's rule is all there is.
			_, err := f.s.DisablePrincipal(ctx, "system", f.owner2.ID)
			mustDo(t, err)
			if live, err := f.s.CredentialLive(ctx, cred); err != nil || !live {
				t.Fatalf("the credential is live = %v, %v; want it left standing by the disable", live, err)
			}
		}},
		{name: "another agent", make: by(func(f *scopeFixture) int64 { return f.aiAdminFixture.agent.ID })},
		// The first review's case: the nearest maker may, and somebody
		// behind them may not.
		{name: "an owner on a credential an outsider made", make: func(t *testing.T, f *scopeFixture) made {
			return made{f.madeBy(t, f.owner2.ID, f.madeBy(t, f.op2.ID, 0, f.owner2.ID), f.agent.ID), f.owner2.ID}
		}},
		{name: "an owner on a credential a member with voice made", ok: true, make: func(t *testing.T, f *scopeFixture) made {
			return made{f.madeBy(t, f.owner2.ID, f.madeBy(t, f.op.ID, 0, f.owner2.ID), f.agent.ID), f.owner2.ID}
		}},
		{name: "the agent on a credential an outsider made", make: func(t *testing.T, f *scopeFixture) made {
			return made{f.madeBy(t, f.agent.ID, f.madeBy(t, f.op2.ID, 0, f.agent.ID), f.agent.ID), f.op2.ID}
		}},
		{name: "from before makers were recorded, by the host", unknown: true, make: func(t *testing.T, f *scopeFixture) made {
			return made{f.hostCred(t, f.agent.ID), 0}
		}, after: func(t *testing.T, f *scopeFixture, cred int64) {
			f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", cred)
		}},
		{name: "from before makers were recorded, by an owner", unknown: true, make: by(func(f *scopeFixture) int64 { return f.owner.ID }),
			after: func(t *testing.T, f *scopeFixture, cred int64) {
				f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", cred)
			}},
		{name: "made with one from before", unknown: true, make: func(t *testing.T, f *scopeFixture) made {
			old := f.madeBy(t, f.op.ID, 0, f.owner2.ID)
			f.mustExec(t, "UPDATE credentials SET made_with = NULL WHERE id = ?", old)
			return made{f.madeBy(t, f.owner2.ID, old, f.agent.ID), f.owner2.ID}
		}},
		{name: "somebody else's credential", unknown: true, make: func(t *testing.T, f *scopeFixture) made {
			return made{f.hostCred(t, f.op.ID), 0}
		}},
		{name: "no such credential", unknown: true, make: func(*testing.T, *scopeFixture) made { return made{1 << 40, 0} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			f.voiceAgent(t, withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)))
			m := tt.make(t, f)
			if tt.after != nil {
				tt.after(t, f, m.cred)
			}
			v, err := f.s.AgentVoiceIn(ctx, f.agent.ID, f.c.ID, m.cred)
			mustDo(t, err)
			if v.Listen != tt.ok || v.Talk != tt.ok || v.MakersUnknown != tt.unknown {
				t.Fatalf("voice = %+v, want %v, makers unknown %v", v, tt.ok, tt.unknown)
			}
			if tt.ok && v.Issuer != m.issuer {
				t.Errorf("issuer = %d, want %d", v.Issuer, m.issuer)
			}
			ids, anywhere, err := f.s.AgentVoiceChannels(ctx, f.agent.ID, m.cred)
			mustDo(t, err)
			if (len(ids) == 1) != tt.ok || anywhere.Any() != tt.ok || anywhere.MakersUnknown != tt.unknown {
				t.Errorf("channels = %v, anywhere = %+v, want %v and makers unknown %v", ids, anywhere, tt.ok, tt.unknown)
			}
		})
	}
}

// TestAgentVoiceChannelsByMaker: an agent granted voice in two channels is
// told of the one its credential's maker is a member of.
func TestAgentVoiceChannelsByMaker(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	req := withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen))
	req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.d.ID, Permissions: []schema.ChannelPermission{schema.ChannelPermissionVoiceTalk}})
	f.voiceAgent(t, req)
	_, err := f.s.AddChannelMember(ctx, "system", f.d.ID, f.agent.ID, 0)
	mustDo(t, err)
	_, err = f.s.AddChannelMember(ctx, "system", f.c.ID, f.op2.ID, 0)
	mustDo(t, err)
	for _, tt := range []struct {
		maker int64
		want  []int64
	}{{0, []int64{f.c.ID, f.d.ID}}, {f.op2.ID, []int64{f.c.ID}}} {
		cred := f.hostCred(t, f.agent.ID)
		if tt.maker != 0 {
			cred = f.madeBy(t, tt.maker, 0, f.agent.ID)
		}
		ids, _, err := f.s.AgentVoiceChannels(ctx, f.agent.ID, cred)
		mustDo(t, err)
		if !reflect.DeepEqual(ids, tt.want) {
			t.Errorf("made by %d: channels = %v, want %v", tt.maker, ids, tt.want)
		}
	}
}

// TestInvalidHolderButAgents: an agent holding a session does not make the
// room invalid by being one, and everything that ends a person's holding
// ends an agent's. The rotation's own query still takes it for invalid
// (#3243).
func TestInvalidHolderButAgents(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		end  func(t *testing.T, f *scopeFixture, cred int64)
		want bool
	}{
		{name: "an agent in good standing", end: func(*testing.T, *scopeFixture, int64) {}},
		{name: "its credential revoked", want: true, end: func(t *testing.T, f *scopeFixture, cred int64) {
			mustDo(t, f.s.RevokeCredential(ctx, "system", cred))
		}},
		{name: "removed from the channel", want: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.RemoveChannelMember(ctx, "system", f.c.ID, f.agent.ID)
			mustDo(t, err)
		}},
		{name: "disabled", want: true, end: func(t *testing.T, f *scopeFixture, _ int64) {
			_, err := f.s.DisablePrincipal(ctx, "system", f.agent.ID)
			mustDo(t, err)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newScopeFixture(t)
			cred := f.voiceAgent(t, withVoiceJoin(voiceReq(f.c.ID, schema.ChannelPermissionVoiceListen)))
			room, err := f.s.ChannelVoiceRoom(ctx, f.c.ID)
			mustDo(t, err)
			mustDo(t, f.s.RecordVoiceHolder(ctx, room.ID, f.agent.ID, cred))
			tt.end(t, f, cred)
			got, err := f.s.VoiceRoomHasInvalidHolderButAgents(ctx, room.ID, time.Now())
			mustDo(t, err)
			if got != tt.want {
				t.Errorf("invalid = %v, want %v", got, tt.want)
			}
			if today, err := f.s.VoiceRoomHasInvalidHolder(ctx, room.ID, time.Now()); err != nil || !today {
				t.Errorf("the rotation's query says %v, %v: if an agent is valid there now, #3243 has landed", today, err)
			}
		})
	}
	f := newScopeFixture(t)
	if _, err := f.s.VoiceRoomHasInvalidHolderButAgents(ctx, 0, time.Now()); err == nil {
		t.Error("room id 0 asked about every room")
	}
}
