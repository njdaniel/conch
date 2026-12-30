package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3249 (Permissions V2 B4): an agent in a temporary room, by the
// lobby's grants (03 §6.4 and §6.9; ADR-014 A3 and A4).

// agentRoomFixture is a roomFixture with an agent of the owner's in the lobby
// and a room of alice's, "den". cred is the agent's, made by opr, an operator
// in the lobby who is no owner.
type agentRoomFixture struct {
	*roomFixture
	bot  Principal
	den  Channel
	cred int64
	// caps is what grant gives beside voice.join and the channel.
	caps []schema.Capability
}

var bothVoice = []schema.ChannelPermission{schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk}

// newAgentRoomFixture gives the agent both halves of voice in the lobby.
func newAgentRoomFixture(t *testing.T) *agentRoomFixture {
	t.Helper()
	f := &agentRoomFixture{roomFixture: newRoomFixture(t)}
	f.bot = f.agent()
	f.must(f.s.AddChannelMember(f.ctx, "system", f.lobby.ID, f.bot.ID, 0))
	f.grant(f.lobby.ID, bothVoice...)
	f.den = f.room(f.alice, "den")
	f.cred = f.credBy(f.opr)
	return f
}

// grant gives the agent voice.join and perms on one channel, and nothing else.
func (f *agentRoomFixture) grant(channelID int64, perms ...schema.ChannelPermission) {
	f.t.Helper()
	req := withVoiceJoin(voiceReq(channelID, perms...))
	req.Capabilities = append(req.Capabilities, f.caps...)
	if _, _, err := f.s.PutAgentManifest(f.ctx, "system", f.bot.ID, req); err != nil {
		f.t.Fatal(err)
	}
}

// grantOnRoom has the stored manifest name the room itself, which no write
// lets it.
func (f *agentRoomFixture) grantOnRoom() {
	f.t.Helper()
	req := withVoiceJoin(voiceReq(f.den.ID, bothVoice...))
	if _, _, err := f.s.PutAgentManifest(f.ctx, "system", f.bot.ID, req); !refusesRoom(err, f.den) {
		f.t.Fatalf("a manifest that names a room = %v, want it refused", err)
	}
	f.grant(f.general.ID, bothVoice...)
	f.exec("UPDATE agent_manifests SET channels = replace(channels, ?, ?) WHERE principal_id = ?",
		fmt.Sprintf(`"channel_id":%d`, f.general.ID), fmt.Sprintf(`"channel_id":%d`, f.den.ID), f.bot.ID)
	m, err := f.s.AgentManifestByPrincipal(f.ctx, f.bot.ID)
	if err != nil || !m.AllowsChannel(f.den.ID, schema.ChannelPermissionVoiceTalk) {
		f.t.Fatalf("the manifest does not name the room: %+v, %v", m, err)
	}
}

// credBy is a credential of the agent's that maker made.
func (f *agentRoomFixture) credBy(maker Principal) int64 {
	f.t.Helper()
	c, _, err := f.s.CreateCredential(f.ctx, "system", f.bot.ID, "bot", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec("UPDATE credentials SET issued_by = ?, made_with = 0 WHERE id = ?", maker.ID, c.ID)
	return c.ID
}

// sponsoredBy makes p the agent's sponsor, in the lobby by its own rules, as a
// sponsor's ceiling asks.
func (f *agentRoomFixture) sponsoredBy(p Principal) {
	f.t.Helper()
	f.exec("UPDATE channel_members SET via = 'invite' WHERE channel_id = ? AND principal_id = ?", f.lobby.ID, p.ID)
	f.exec("UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", p.ID, f.bot.ID)
}

func (f *agentRoomFixture) join() (SelfJoin, error) {
	return f.s.JoinTemporaryRoomAsAgent(f.ctx, f.den.ID, f.bot.ID, f.cred, false, f.now)
}

// add has by put the agent in the den: opr by manage_channels, alice as the
// room's owner.
func (f *agentRoomFixture) add(by Principal) error {
	no := false
	canDecide := &no
	if by.ID == f.alice.ID {
		canDecide = nil // not a room owner's to say
	}
	_, err := f.s.PutChannelMember(f.ctx, principalActor(by.ID), f.den.ID, f.bot.ID, by.ID, canDecide)
	return err
}

// voice is what the voice rule gives the agent in the den.
func (f *agentRoomFixture) voice() AgentVoice {
	f.t.Helper()
	v, err := f.s.AgentVoiceIn(f.ctx, f.bot.ID, f.den.ID, f.cred)
	if err != nil {
		f.t.Fatal(err)
	}
	return v
}

// TestAgentVoiceInARoom is the matrix of the issue: the agent's grant × the
// room's access × how it came in. Its voice in a room is the lobby's grant and
// nothing else, and an invite-only room is one a holder of manage_channels
// puts it in.
func TestAgentVoiceInARoom(t *testing.T) {
	const listen, talk = schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk
	for _, g := range []struct {
		name         string
		set          func(f *agentRoomFixture)
		listen, talk bool
	}{
		{"both on the lobby", func(*agentRoomFixture) {}, true, true},
		{"listen on the lobby", func(f *agentRoomFixture) { f.grant(f.lobby.ID, listen) }, true, false},
		{"talk on the lobby", func(f *agentRoomFixture) { f.grant(f.lobby.ID, talk) }, false, true},
		{"on the room itself", (*agentRoomFixture).grantOnRoom, false, false},
		{"on another channel", func(f *agentRoomFixture) { f.grant(f.general.ID, bothVoice...) }, false, false},
		{"none", func(f *agentRoomFixture) { f.grant(f.lobby.ID) }, false, false},
	} {
		granted := g.listen || g.talk
		check := func(t *testing.T, f *agentRoomFixture, in bool) {
			t.Helper()
			v := f.voice()
			if v.Listen != (in && g.listen) || v.Talk != (in && g.talk) {
				t.Errorf("voice in the room = %+v, want listen %v and talk %v", v, in && g.listen, in && g.talk)
			}
			wantLoss := VoiceRotateAgentManifest
			if in && granted {
				wantLoss = ""
			}
			if v.Loss != wantLoss {
				t.Errorf("loss = %q, want %q", v.Loss, wantLoss)
			}
			ids, _, err := f.s.AgentVoiceChannels(f.ctx, f.bot.ID, f.cred)
			if err != nil || slices.Contains(ids, f.den.ID) != (in && granted) {
				t.Errorf("channels with voice = %v, %v; the room among them: want %v", ids, err, in && granted)
			}
			// What a permission may say does not ask how it came in.
			agent, l, k, err := f.s.AgentVoiceGrants(f.ctx, f.bot.ID, f.den.ID)
			if err != nil || !agent || l != g.listen || k != g.talk {
				t.Errorf("grants = %v, listen %v, talk %v, %v; want the lobby's, %v and %v", agent, l, k, err, g.listen, g.talk)
			}
		}
		t.Run(g.name+"/member-visible/joins", func(t *testing.T) {
			f := newAgentRoomFixture(t)
			g.set(f)
			_, err := f.join()
			if granted && err != nil || !granted && !errors.Is(err, ErrNotFound) {
				t.Fatalf("join = %v, want in: %v", err, granted)
			}
			if !granted {
				// In it all the same, as with a grant taken away since.
				f.exec("INSERT INTO channel_members (channel_id, principal_id, added_by, created_at, via) VALUES (?, ?, ?, 1, 'self_join')", f.den.ID, f.bot.ID, f.bot.ID)
			}
			check(t, f, true)
			// Everybody stays when the room becomes invite-only (03 §6.4). The
			// agent stays without voice: nobody who may let one in did.
			f.mustAccess(f.den, invitedRoom)
			if !f.in(f.den.ID, f.bot) {
				t.Error("the switch took the agent out")
			}
			check(t, f, false)
			f.mustAccess(f.den, visibleRoom)
			check(t, f, true)
		})
		for _, access := range []schema.TemporaryRoomAccess{visibleRoom, invitedRoom} {
			t.Run(g.name+"/"+string(access)+"/added by the room's owner", func(t *testing.T) {
				f := newAgentRoomFixture(t)
				g.set(f)
				if access == invitedRoom {
					f.mustAccess(f.den, access)
				}
				if err := f.add(f.alice); !refusesRoom(err, f.den) || f.in(f.den.ID, f.bot) {
					t.Fatalf("an add by the room's owner = %v, in the room %v", err, f.in(f.den.ID, f.bot))
				}
				check(t, f, false)
			})
		}
		t.Run(g.name+"/member-visible/added by a holder of manage_channels", func(t *testing.T) {
			f := newAgentRoomFixture(t)
			g.set(f)
			if err := f.add(f.opr); !refusesRoom(err, f.den) || f.in(f.den.ID, f.bot) {
				t.Fatalf("an add to a member-visible room = %v", err)
			}
			check(t, f, false)
		})
		t.Run(g.name+"/invite-only/added by a holder of manage_channels", func(t *testing.T) {
			f := newAgentRoomFixture(t)
			g.set(f)
			f.mustAccess(f.den, invitedRoom)
			if _, err := f.join(); !errors.Is(err, ErrNotFound) {
				t.Fatalf("a join of an invite-only room = %v", err)
			}
			if err := f.add(f.opr); err != nil {
				t.Fatal(err)
			}
			check(t, f, true)
			f.mustAccess(f.den, visibleRoom)
			check(t, f, true)
		})
	}
}

// TestJoinTemporaryRoomAsAgent: each check of an agent's join. Without voice
// by the lobby there is no room for it, whatever is missing; with it, it is
// told what a person is. A refused join writes nothing.
func TestJoinTemporaryRoomAsAgent(t *testing.T) {
	noVoice := func(err error) bool {
		var p *PermissionError
		return errors.As(err, &p) && errors.Is(err, ErrPermissionDenied) && p.Permission == schema.PermUseVoice
	}
	notFound := isErr(ErrNotFound)
	for _, tt := range []struct {
		name  string
		setup func(f *agentRoomFixture)
		want  func(error) bool // admitted when nil
		again bool
	}{
		{name: "by the lobby's grants"},
		{name: "in it already", again: true, setup: func(f *agentRoomFixture) { f.must(f.join()) }},
		{name: "a maker who is not in the lobby", want: notFound, setup: func(f *agentRoomFixture) { f.cred = f.credBy(f.person("dee")) }},
		{name: "a maker who is in the room and not in the lobby", want: notFound, setup: func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.opr.ID))
			f.must(f.s.AddChannelMember(f.ctx, "system", f.den.ID, f.opr.ID, 0))
		}},
		{name: "a maker without use_voice", want: notFound, setup: func(f *agentRoomFixture) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.opr.ID, false))
		}},
		{name: "a maker banned from the room", want: notFound, setup: func(f *agentRoomFixture) { f.ban(f.den.ID, f.opr.ID) }},
		{name: "a sponsor banned from the room", want: notFound, setup: func(f *agentRoomFixture) {
			f.cred = f.credBy(f.bot)
			f.sponsoredBy(f.opr)
			f.ban(f.den.ID, f.opr.ID)
		}},
		{name: "a sponsor who is no owner", setup: func(f *agentRoomFixture) { f.sponsoredBy(f.opr) }},
		{name: "somebody unknown behind it", want: notFound, setup: func(f *agentRoomFixture) {
			f.exec("UPDATE credentials SET made_with = NULL WHERE id = ?", f.cred)
		}},
		{name: "a credential that is not its own", want: notFound, setup: func(f *agentRoomFixture) {
			c, _, err := f.s.CreateCredential(f.ctx, "system", f.opr.ID, "opr", nil)
			f.must(c, err)
			f.cred = c.ID
		}},
		{name: "not in the lobby", want: notFound, setup: func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.bot.ID))
		}},
		{name: "banned from the lobby", want: notFound, setup: func(f *agentRoomFixture) { f.ban(f.lobby.ID, f.bot.ID) }},
		{name: "disabled", want: notFound, setup: func(f *agentRoomFixture) {
			f.must(f.s.DisablePrincipal(f.ctx, "system", f.bot.ID))
		}},
		{name: "a closed room", want: notFound, setup: func(f *agentRoomFixture) { f.close(f.den) }},
		{name: "no room", want: notFound, setup: func(f *agentRoomFixture) { f.den.ID = 99999 }},
		{name: "an ordinary channel", want: notFound, setup: func(f *agentRoomFixture) { f.den.ID = f.general.ID }},
		{name: "a full room it has no voice in", want: notFound, setup: func(f *agentRoomFixture) {
			f.grant(f.lobby.ID)
			f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", f.den.ID)
		}},

		{name: "banned from the room", want: isErr(ErrChannelNotJoinable), setup: func(f *agentRoomFixture) { f.ban(f.den.ID, f.bot.ID) }},
		{name: "its own switch off", want: noVoice, setup: func(f *agentRoomFixture) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bot.ID, false))
		}},
		{name: "members do not hold use_voice", want: noVoice, setup: func(f *agentRoomFixture) {
			f.cred = f.credBy(f.op) // an owner, who holds it all the same
			for _, p := range []schema.Permission{schema.PermShareScreen, schema.PermUseCamera, schema.PermCreateTemporaryRooms, schema.PermUseVoice} {
				f.setCell(schema.PermissionRoleMember, p, false)
			}
		}},
		{name: "a full room", want: isErr(ErrRoomFull), setup: func(f *agentRoomFixture) {
			f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", f.den.ID)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			if tt.setup != nil {
				tt.setup(f)
			}
			before, state := countRows(t, f.s, "audit_events"), f.written()
			got, err := f.join()
			if tt.want != nil {
				if !tt.want(err) || f.in(f.den.ID, f.bot) && tt.name != "an ordinary channel" {
					t.Fatalf("join = %+v, %v", got, err)
				}
				if after := f.written(); after != state {
					t.Errorf("a refused join wrote: %s, before %s", after, state)
				}
				return
			}
			if err != nil || got.Added == tt.again || got.Channel.ID != f.den.ID || got.Member.PrincipalID != f.bot.ID {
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
			var addedBy sql.NullInt64
			if err := f.s.db.QueryRow("SELECT can_decide, manages, via, added_by FROM channel_members WHERE channel_id = ? AND principal_id = ?", f.den.ID, f.bot.ID).Scan(&decides, &manages, &via, &addedBy); err != nil {
				t.Fatal(err)
			}
			if decides != 0 || manages != 0 || via != string(schema.ChannelMembershipViaSelfJoin) || addedBy.Int64 != f.bot.ID {
				t.Errorf("the row: decides %d, manages %d, via %s, added by %v", decides, manages, via, addedBy)
			}
			want := []string{principalActor(f.bot.ID) + " " + AuditMemberAdded + " " + memberDetail(f.bot.ID)}
			if rows := f.auditOf(f.den.ID, before); !slices.Equal(rows, want) {
				t.Errorf("audit = %q, want %q", rows, want)
			}
		})
	}
}

// TestAgentHoldersInARoom: what takes the agent's voice in a room makes the
// room's voice room invalid, and what it is judged by is the lobby.
func TestAgentHoldersInARoom(t *testing.T) {
	for _, tt := range []struct {
		name string
		end  func(f *agentRoomFixture)
		want string
	}{
		{"in good standing", func(*agentRoomFixture) {}, ""},
		{"no grant on the lobby any more", func(f *agentRoomFixture) { f.grant(f.lobby.ID) }, VoiceRotateAgentManifest},
		{"out of the lobby", func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.bot.ID))
		}, VoiceRotateAgentManifest},
		{"out of the room", func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.den.ID, f.bot.ID))
		}, VoiceRotateMemberRemoved},
		{"banned from the lobby", func(f *agentRoomFixture) { f.ban(f.lobby.ID, f.bot.ID) }, VoiceRotateMemberRemoved},
		{"the maker out of the lobby", func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.opr.ID))
		}, VoiceRotateAgentIssuer},
		{"the maker banned from the room", func(f *agentRoomFixture) { f.ban(f.den.ID, f.opr.ID) }, VoiceRotateAgentIssuer},
		{"the sponsor banned from the room", func(f *agentRoomFixture) {
			f.sponsoredBy(f.opr)
			f.exec("UPDATE credentials SET issued_by = ? WHERE id = ?", f.bot.ID, f.cred)
			f.ban(f.den.ID, f.opr.ID)
		}, VoiceRotateAgentManifest},
		{"its switch off", func(f *agentRoomFixture) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bot.ID, false))
		}, VoiceRotateAgentBrake},
		{"the room invite-only", func(f *agentRoomFixture) { f.mustAccess(f.den, invitedRoom) }, VoiceRotateAgentManifest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			f.must(f.join())
			room, err := f.s.ChannelVoiceRoom(f.ctx, f.den.ID)
			f.must(room, err)
			f.must(nil, f.s.RecordVoiceHolder(f.ctx, room.ID, f.bot.ID, f.cred))
			if v, err := f.s.InvalidVoiceRooms(f.ctx, time.Now()); err != nil || len(v) != 0 {
				t.Fatalf("before: %+v, %v; want a valid room", v, err)
			}
			tt.end(f)
			got, err := f.s.InvalidVoiceRooms(f.ctx, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tt.want == "" && len(got) != 0:
				t.Errorf("invalid = %+v, want none", got)
			case tt.want != "" && (len(got) != 1 || got[0].Room.ID != room.ID || got[0].Reason != tt.want):
				t.Errorf("invalid = %+v, want the den's, %s", got, tt.want)
			}
		})
	}
}

// TestChannelDirectoryForAgentRooms: the channel directory lists a temporary
// room to an agent that is in it or could join it, and to no other. What the
// join answers is asked of the join itself, so the two cannot drift apart: only
// a full room is listed and refused. Without a credential for voice, which is a
// server that lets no agent into it, only the rooms the agent is in are listed.
func TestChannelDirectoryForAgentRooms(t *testing.T) {
	for _, tt := range []struct {
		name   string
		setup  func(f *agentRoomFixture)
		listed bool // the den is
		in     bool // the agent is in it
	}{
		{name: "it could join", listed: true},
		{name: "a full room", listed: true, setup: func(f *agentRoomFixture) { f.exec("UPDATE channels SET capacity = 1 WHERE id = ?", f.den.ID) }},
		{name: "it is in the room", listed: true, in: true, setup: func(f *agentRoomFixture) { f.must(f.join()) }},
		{name: "in the room, its voice lost since", listed: true, in: true, setup: func(f *agentRoomFixture) {
			f.must(f.join())
			f.grant(f.lobby.ID)
		}},
		{name: "in the room, invite-only since", listed: true, in: true, setup: func(f *agentRoomFixture) {
			f.must(f.join())
			f.mustAccess(f.den, invitedRoom)
		}},
		{name: "not in the lobby", setup: func(f *agentRoomFixture) {
			f.must(f.s.RemoveChannelMember(f.ctx, "system", f.lobby.ID, f.bot.ID))
		}},
		{name: "no grant on the lobby", setup: func(f *agentRoomFixture) { f.grant(f.lobby.ID) }},
		{name: "a grant on another channel", setup: func(f *agentRoomFixture) { f.grant(f.general.ID, bothVoice...) }},
		{name: "a grant on the room itself", setup: (*agentRoomFixture).grantOnRoom},
		{name: "a maker who is not in the lobby", setup: func(f *agentRoomFixture) { f.cred = f.credBy(f.person("dee")) }},
		{name: "somebody unknown behind it", setup: func(f *agentRoomFixture) {
			f.exec("UPDATE credentials SET made_with = NULL WHERE id = ?", f.cred)
		}},
		{name: "banned from the lobby", setup: func(f *agentRoomFixture) { f.ban(f.lobby.ID, f.bot.ID) }},
		{name: "banned from the room", setup: func(f *agentRoomFixture) { f.ban(f.den.ID, f.bot.ID) }},
		{name: "its switch off", setup: func(f *agentRoomFixture) {
			f.must(f.s.SetVoiceAllowed(f.ctx, "system", 0, f.bot.ID, false))
		}},
		{name: "an invite-only room", setup: func(f *agentRoomFixture) { f.mustAccess(f.den, invitedRoom) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			f.caps = []schema.Capability{schema.CapabilityChannelsJoinPublic}
			f.grant(f.lobby.ID, bothVoice...)
			if tt.setup != nil {
				tt.setup(f)
			}
			// The den is the last channel there is, so an answer without it ends
			// at a room left out.
			people, err := f.s.ChannelDirectory(f.ctx, f.mgr.ID, false)
			f.must(people, err)
			for _, voice := range []bool{true, false} {
				var cred int64
				if voice {
					cred = f.cred
				}
				got, err := f.s.ChannelDirectoryForAgent(f.ctx, f.bot.ID, cred)
				if err != nil {
					t.Fatal(err)
				}
				var others int
				var den *ChannelListing
				for i, l := range got {
					if l.ID == f.den.ID {
						den = &got[i]
					} else {
						others++
					}
				}
				if want := tt.listed && (voice || tt.in); (den != nil) != want {
					t.Errorf("agents let into voice %v: the den listed %v, want %v", voice, den != nil, want)
				}
				if den != nil && den.Joined != tt.in {
					t.Errorf("joined = %v, want %v", den.Joined, tt.in)
				}
				var public int
				for _, l := range people {
					if !l.Temporary {
						public++
					}
				}
				if others != public {
					t.Errorf("%d other channels listed, want every one a member is, %d", others, public)
				}
			}
			_, err = f.join()
			if admitted := err == nil || errors.Is(err, ErrRoomFull); !tt.in && admitted != tt.listed {
				t.Errorf("listed %v, and its join answers %v", tt.listed, err)
			}
		})
	}
}
