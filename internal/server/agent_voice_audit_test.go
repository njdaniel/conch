package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// What the audit log says of an agent in voice (issue #3246), over the
// scripted LiveKit, with the stop opened as in agent_voice_test.go.

// stays is the rows of who in voice from row from on: voice_joined, voice_left
// and voice_participant_removed, each with what its detail has beyond the
// parts every such row has. It requires those parts, and of a row of an agent
// that it names its sponsor, of any other that it names none.
func (f *presenceFixture) stays(t *testing.T, who string, from int) []string {
	t.Helper()
	p, err := f.srv.store.PrincipalByID(context.Background(), f.ids[who])
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range f.audit(t)[from:] {
		channel, _ := strings.CutPrefix(e.Subject, "channel:")
		base := "channel=" + channel + " audience=channel"
		switch {
		case (e.Action == store.AuditVoiceJoined || e.Action == store.AuditVoiceLeft) && e.Actor == f.actor(who):
			more, ok := strings.CutPrefix(e.Detail, base+" source=observed")
			if !ok {
				t.Errorf("%s of %s: detail %q", e.Action, who, e.Detail)
			}
			if (e.Sponsor != "") != (p.Kind == store.PrincipalAgent) {
				t.Errorf("%s of %s: sponsor %q", e.Action, who, e.Sponsor)
			}
			out = append(out, strings.TrimPrefix(e.Action, "voice_")+more)
		case e.Action == store.AuditVoiceParticipantRemoved && strings.Contains(e.Detail, fmt.Sprintf(" principal=%d ", f.ids[who])):
			more, _ := strings.CutPrefix(e.Detail, fmt.Sprintf("%s principal=%d ", base, f.ids[who]))
			out = append(out, "removed "+strings.TrimSuffix(more, " source=observed"))
		}
	}
	return out
}

func (f *presenceFixture) requireStays(t *testing.T, when, who string, from int, want ...string) {
	t.Helper()
	if got := f.stays(t, who, from); !slices.Equal(got, want) {
		t.Errorf("%s: rows of %s\n got %q\nwant %q", when, who, got, want)
	}
}

// requireNoSecrets scans every audit row there is for what none may carry: a
// token, the API secret, and the name of any room.
func (f *presenceFixture) requireNoSecrets(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	banned := []string{"eyJ", voiceTestSecret, voiceTestKey}
	for _, tok := range f.tokens {
		banned = append(banned, tok)
	}
	for _, list := range []func(context.Context) ([]store.VoiceRoom, error){f.srv.store.ListVoiceRooms, f.srv.store.ListRetiredVoiceRooms} {
		rooms, err := list(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rooms {
			banned = append(banned, r.RoomName)
		}
	}
	for _, e := range f.audit(t) {
		for _, b := range banned {
			if strings.Contains(e.Actor+" "+e.Subject+" "+e.Detail+" "+e.Sponsor, b) {
				t.Errorf("audit row %s holds a secret or a room name: %q", e.Action, e.Detail)
			}
		}
	}
}

// look is one pass half a second after the last.
func (f *presenceFixture) look(t *testing.T) {
	t.Helper()
	f.clock.Advance(testPassGap)
	f.pass(t)
}

// joinedRow is an agent's voice_joined for a connection LiveKit dates ms after
// 1970, as stays gives it.
func joinedRow(ms int64) string {
	return "joined joined_at=" + time.UnixMilli(ms).UTC().Format("2006-01-02T15:04:05.000Z")
}

// TestAgentJoinsAndLeaves: the rows of an agent follow what the passes see, and
// are the ones a person gets for the same, row by row, but that an agent's
// voice_joined says more, and that an agent's viewer and its own connection are
// two joins. The person's are pinned to the letter.
func TestAgentJoinsAndLeaves(t *testing.T) {
	type list func(f *presenceFixture, who string) []fakeParticipant
	own := func(ms int64) list {
		return func(f *presenceFixture, who string) []fakeParticipant {
			return []fakeParticipant{{identity: f.identity(who), joinedMs: ms}}
		}
	}
	view := func(ms int64) list {
		return func(f *presenceFixture, who string) []fakeParticipant {
			return []fakeParticipant{{identity: f.viewID(who), joinedMs: ms, listenOnly: true}}
		}
	}
	both := func(a, b list) list {
		return func(f *presenceFixture, who string) []fakeParticipant { return append(a(f, who), b(f, who)...) }
	}
	none := func(*presenceFixture, string) []fakeParticipant { return nil }
	for _, tt := range []struct {
		name string
		// lists is what LiveKit lists of them at each look; before is done
		// ahead of the last.
		lists  []list
		before func(t *testing.T, f *presenceFixture, who string)
		agent  []string
		person []string
	}{
		{name: "a token never used", lists: []list{none, none}},
		{name: "joins and stays", lists: []list{none, own(3_000), own(3_000), own(3_000)}, agent: []string{joinedRow(3_000)}, person: []string{"joined"}},
		{name: "joins and leaves", lists: []list{own(3_007), none, none}, agent: []string{joinedRow(3_007), "left"}, person: []string{"joined", "left"}},
		{name: "another connection in its place between two looks", lists: []list{own(3_000), own(9_000), none},
			agent: []string{joinedRow(3_000), "left", joinedRow(9_000), "left"}, person: []string{"joined", "left", "joined", "left"}},
		{name: "LiveKit gives no time", lists: []list{own(0), own(0), none}, agent: []string{"joined joined_at=unknown", "left"}, person: []string{"joined", "left"}},
		{name: "LiveKit gives the time later", lists: []list{own(0), own(3_000)}, agent: []string{"joined joined_at=unknown"}, person: []string{"joined"}},
		{name: "a viewer alone, then its own connection", lists: []list{view(4_000), both(view(4_000), own(5_000)), own(5_000), none},
			agent: []string{joinedRow(4_000) + " participant=view", "left", joinedRow(5_000), "left"}, person: []string{"joined", "left"}},
		{name: "its own connection, then its viewer alone", lists: []list{own(4_000), both(view(5_000), own(4_000)), view(5_000), view(5_000), none},
			agent: []string{joinedRow(4_000), "left", joinedRow(5_000) + " participant=view", "left"}, person: []string{"joined", "left"}},
		{name: "a viewer in place of its own connection, from the same moment", lists: []list{own(4_000), view(4_000)},
			agent: []string{joinedRow(4_000), "left", joinedRow(4_000) + " participant=view"}, person: []string{"joined"}},
		{name: "put out by a pass", lists: []list{own(3_000), own(3_000), none},
			before: func(t *testing.T, f *presenceFixture, who string) { f.brake(t, who) },
			agent:  []string{joinedRow(3_000), "removed reason=agent_brake", "left"}, person: []string{"joined", "removed reason=voice_not_allowed", "left"}},
		{name: "put out by the pass that first sees it", lists: []list{own(3_000)},
			before: func(t *testing.T, f *presenceFixture, who string) { f.brake(t, who) },
			agent:  []string{"removed reason=agent_brake"}, person: []string{"removed reason=voice_not_allowed"}},
	} {
		for _, who := range []string{"robo", "ann"} {
			t.Run(tt.name+"/"+who, func(t *testing.T) {
				f, room := newAgentVoiceFixture(t, vListen, vTalk)
				f.lk.setRoom(room)
				f.look(t)
				from := len(f.audit(t))
				for i, l := range tt.lists {
					if tt.before != nil && f.lk.in(room, f.identity(who)) || tt.before != nil && len(tt.lists) == 1 {
						tt.before(t, f, who)
					}
					f.lk.setRoom(room, l(f, who)...)
					f.look(t)
					if i == 0 && who == "ann" && tt.person == nil && len(f.audit(t)) != from {
						t.Errorf("rows for nobody: %+v", f.audit(t)[from:])
					}
				}
				want := tt.agent
				if who == "ann" {
					want = tt.person
				}
				f.requireStays(t, "after it all", who, from, want...)
				f.requireNoSecrets(t)
			})
		}
	}
	t.Run("the room rotated", func(t *testing.T) {
		// By the hook, before a pass: there is no removal by name, for an
		// agent as for a person whose room is rotated.
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		f.putVoice(t, f.ids["robo"], false)
		f.requireStays(t, "rotated", "robo", from, "left")
		f.requireStays(t, "rotated", "ann", from, "left")
		f.requireRotations(t, "the switch", "agent_brake")
		f.requireNoSecrets(t)
	})
}

// TestAgentJoinNamesWhoStandsBehind: voice_joined names the issuer that
// voice_session_issued names, and nobody for the agent itself and the host.
// LiveKit does not say which session a connection came with, so an agent with
// sessions of two makers has both named. The row is written when the store
// cannot say, and when it cannot tell the agents.
func TestAgentJoinNamesWhoStandsBehind(t *testing.T) {
	for _, tt := range []struct {
		name   string
		makers []string // of each session's credential; "" is the host
		change func(f *presenceFixture)
		want   string
	}{
		{name: "the host", makers: []string{""}},
		{name: "itself", makers: []string{"robo"}},
		{name: "an owner", makers: []string{"root"}, want: " issuer=root"},
		{name: "an operator", makers: []string{"oper"}, want: " issuer=oper"},
		{name: "itself and an operator", makers: []string{"robo", "oper"}, want: " issuer=oper"},
		{name: "two others", makers: []string{"oper", "root", "oper"}, want: " issuer=root issuer=oper"},
		{name: "the store cannot say", makers: []string{"oper"}, want: " issuer=unknown", change: func(f *presenceFixture) {
			f.srv.voice.voiceIssuers = func(context.Context, int64, int64) ([]int64, error) { return nil, errors.New("store unavailable") }
		}},
		{name: "the agents cannot be told", makers: []string{"oper"}, want: " issuer=oper", change: func(f *presenceFixture) {
			f.srv.voice.agentsAmong = func(context.Context, []int64) ([]int64, error) { return nil, errors.New("store unavailable") }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t)
			f.grantVoice(t, vListen, vTalk)
			f.addPerson(t, "oper", true)
			for i, maker := range tt.makers {
				if i != 0 {
					_, tok, err := f.srv.store.CreateCredential(context.Background(), "system", f.ids["robo"], fmt.Sprint(i), nil)
					if err != nil {
						t.Fatal(err)
					}
					f.tokens["robo"] = tok
				}
				if maker != "" {
					f.madeBy(t, f.ids[maker], 0)
				}
				decodeSession(t, f.session(t, "robo", "ops"))
			}
			if tt.change != nil {
				tt.change(f)
			}
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000}, fakeParticipant{identity: f.identity("ann2"), joinedMs: 3_100}, fakeParticipant{identity: f.identity("oper"), joinedMs: 3_200})
			from := len(f.audit(t))
			f.look(t)
			f.look(t)
			// Another connection is another row, and says it again.
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.joinedMs = 7_000 })
			f.look(t)
			want := tt.want
			for _, who := range []string{"root", "oper"} {
				want = strings.ReplaceAll(want, "issuer="+who, fmt.Sprintf("issuer=%d", f.ids[who]))
			}
			f.requireStays(t, "seen", "robo", from, joinedRow(3_000)+want, "left", joinedRow(7_000)+want)
			f.requireStays(t, "a newcomer who is a person", "oper", from, "joined")
			f.requireStays(t, "a person's connection replaced", "ann2", from, "left", "joined")
			f.requireNoSecrets(t)
		})
	}
	t.Run("nobody's kind can be read", func(t *testing.T) {
		// Nothing is written of a newcomer that might be an agent, until it
		// can be told; who is known keeps their place.
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"))
		f.look(t)
		from := len(f.audit(t))
		real := f.srv.voice.agentsAmong
		f.srv.voice.agentsAmong = func(context.Context, []int64) ([]int64, error) {
			legacyExec(t, f.srv, "ALTER TABLE principals RENAME TO principals_away")
			return nil, errors.New("store unavailable")
		}
		entitle := f.srv.voice.entitle
		f.srv.voice.entitle = func(_ context.Context, identity string, _ int64) (int64, string, error) {
			id, _, _ := parseVoiceParticipant(identity)
			return id, "", nil
		}
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000})
		f.look(t)
		legacyExec(t, f.srv, "ALTER TABLE principals_away RENAME TO principals")
		f.srv.voice.agentsAmong, f.srv.voice.entitle = real, entitle
		if got := f.who(t, f.ops); got != "ann" {
			t.Errorf("in voice while nobody can be told: %s", got)
		}
		f.requireStays(t, "unknown", "robo", from)
		f.look(t)
		f.requireStays(t, "told again", "robo", from, joinedRow(3_000))
		f.requireStays(t, "told again", "ann", from)
	})
}

// TestAgentAcrossARestart: the first pass that lists the room after a restart
// brings the log and the room together, once: a second restart right after
// writes nothing more.
func TestAgentAcrossARestart(t *testing.T) {
	ctx := context.Background()
	const lost = "left reason=unobserved_restart"
	robo := func(f *presenceFixture, ms int64) fakeParticipant {
		return fakeParticipant{identity: f.identity("robo"), joinedMs: ms}
	}
	view := func(f *presenceFixture, ms int64) fakeParticipant {
		return fakeParticipant{identity: f.viewID("robo"), joinedMs: ms, listenOnly: true}
	}
	for _, tt := range []struct {
		name string
		// had is what LiveKit listed before the restart; nil is the agent's
		// own connection.
		had func(f *presenceFixture) []fakeParticipant
		// down is what happens while the server is down.
		down func(t *testing.T, f *presenceFixture, room string)
		want []string
		// noRoom says that the channel has no room then.
		noRoom bool
		// again is what a second restart writes, when it isn't nothing.
		again []string
	}{
		{name: "still connected", down: func(*testing.T, *presenceFixture, string) {}},
		{name: "gone, the room still there", down: func(_ *testing.T, f *presenceFixture, room string) { f.lk.setRoom(room) }, want: []string{lost}},
		{name: "gone, and LiveKit closed the room", down: func(_ *testing.T, f *presenceFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) { delete(l.rooms, room) })
		}, want: []string{lost}},
		{name: "another connection", down: func(_ *testing.T, f *presenceFixture, room string) { f.lk.setRoom(room, robo(f, 3_001)) },
			want: []string{lost, joinedRow(3_001)}},
		{name: "a connection LiveKit gives no time for", had: func(f *presenceFixture) []fakeParticipant { return []fakeParticipant{robo(f, 0)} },
			down: func(*testing.T, *presenceFixture, string) {},
			// Nothing says it is the same one, at any restart.
			want: []string{lost, "joined joined_at=unknown"}, again: []string{lost, "joined joined_at=unknown"}},
		{name: "the time is not given any more", down: func(_ *testing.T, f *presenceFixture, room string) { f.lk.setRoom(room, robo(f, 0)) },
			want: []string{lost, "joined joined_at=unknown"}, again: []string{lost, "joined joined_at=unknown"}},
		{name: "its viewer, from the same moment", down: func(_ *testing.T, f *presenceFixture, room string) { f.lk.setRoom(room, view(f, 3_000)) },
			want: []string{lost, joinedRow(3_000) + " participant=view"}},
		{name: "only its companion", down: func(_ *testing.T, f *presenceFixture, room string) {
			f.lk.setRoom(room, fakeParticipant{identity: f.screenID("robo"), joinedMs: 3_000, noSubscribe: true})
		}, want: []string{lost}},
		{name: "its viewer is still there, and now itself too", had: func(f *presenceFixture) []fakeParticipant { return []fakeParticipant{view(f, 3_000)} },
			down: func(_ *testing.T, f *presenceFixture, room string) {
				f.lk.setRoom(room, view(f, 3_000), robo(f, 5_000))
			}, want: []string{"left", joinedRow(5_000)}}, // the viewer is still there, and no longer what stands for it
		{name: "the room rotated", down: func(t *testing.T, f *presenceFixture, _ string) {
			if _, ok, err := f.srv.store.RotateVoiceRoom(ctx, f.holder(t, "robo", f.ops).ID, store.VoiceRotateRevoked); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}, want: []string{lost}},
		{name: "the room rotated, and the agent back in the new one", down: func(t *testing.T, f *presenceFixture, _ string) {
			if _, ok, err := f.srv.store.RotateVoiceRoom(ctx, f.holder(t, "robo", f.ops).ID, store.VoiceRotateRevoked); err != nil || !ok {
				t.Fatal(ok, err)
			}
			f.lk.setRoom(f.holder(t, "robo", f.ops).RoomName, robo(f, 8_000))
		}, want: []string{lost, joinedRow(8_000)}},
		{name: "the room retired, and none in its place", down: func(t *testing.T, f *presenceFixture, _ string) {
			legacyExec(t, f.srv, "DELETE FROM voice_room_holders")
			legacyExec(t, f.srv, "UPDATE voice_rooms SET retired_at = 1")
		}, noRoom: true, want: []string{lost}},
		{name: "disabled, and still connected", down: func(t *testing.T, f *presenceFixture, _ string) {
			if _, err := f.srv.store.DisablePrincipal(ctx, "system", f.ids["robo"]); err != nil {
				t.Fatal(err)
			}
		}, want: []string{lost}}, // its room is rotated before a pass looks
		{name: "hidden", down: func(t *testing.T, f *presenceFixture, _ string) {
			legacyExec(t, f.srv, "UPDATE principals SET disabled_at = 1, hidden_at = 1 WHERE id = ?", f.ids["robo"])
		}, want: []string{lost}},
		{name: "marked by somebody else, and still connected", down: func(_ *testing.T, f *presenceFixture, room string) {
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.marks = &fakeMarks{} })
		}, want: []string{"removed reason=identity_mismatch", "left"}}, // seen, and put out
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			parts := []fakeParticipant{robo(f, 3_000)}
			if tt.had != nil {
				parts = tt.had(f)
			}
			f.lk.setRoom(room, append(parts, mustParticipant(t, f, room, "ann"))...)
			f.look(t)
			from := len(f.audit(t))
			tt.down(t, f, room)
			// LiveKit does not answer at first, then lists its rooms and not
			// who is in them: nothing is known, and nothing is written.
			f.restart()
			f.lk.setListStatus(http.StatusInternalServerError)
			f.sweep(t)
			f.requireStays(t, "LiveKit unreachable", "robo", from)
			f.lk.setListStatus(0)
			if !tt.noRoom {
				unread := map[string]bool{f.room(t, f.ops): true}
				f.lk.config(func(l *scriptedLiveKit) { l.listFail = unread })
				f.clock.Advance(time.Minute)
				f.sweep(t)
				f.pass(t)
				f.requireStays(t, "the room cannot be read", "robo", from)
				if rows := f.audits(t, store.AuditVoiceEnforcementUnavailable); len(rows) != 2 {
					t.Errorf("%d outages in the log, want LiveKit's and the room's", len(rows))
				}
			}
			f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil })
			f.clock.Advance(time.Minute)
			f.sweep(t)
			f.pass(t)
			f.look(t)
			f.requireStays(t, "after the restart", "robo", from, tt.want...)

			from = len(f.audit(t))
			f.restart()
			f.sweep(t)
			f.look(t)
			f.sweep(t)
			f.look(t)
			f.requireStays(t, "after a second restart", "robo", from, tt.again...)
			f.requireNoSecrets(t)
		})
	}
}

// TestRestartOfPeople: nothing of this is a person's. Their rows after a
// restart are what they were: a second voice_joined for one still connected,
// and none for one who left meanwhile.
func TestRestartOfPeople(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.look(t)
	from := len(f.audit(t))
	f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"))
	f.restart()
	f.sweep(t)
	f.look(t)
	f.requireStays(t, "still connected", "ann", from, "joined")
	f.requireStays(t, "gone", "ann2", from)
	f.requireStays(t, "the agent", "robo", from)
}

// TestRestartWithTwoChannels: each channel is settled by its own room, also
// when the other's cannot be read, and an agent has its place in each.
func TestRestartWithTwoChannels(t *testing.T) {
	ctx := context.Background()
	f, ops := newAgentVoiceFixture(t, vListen, vTalk)
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops2.ID, f.ids["robo"], 0); err != nil {
		t.Fatal(err)
	}
	m := f.voiceManifest(vListen, vTalk)
	m.Channels = append(m.Channels, schema.ChannelGrant{ChannelID: f.ops2.ID, Permissions: m.Channels[0].Permissions})
	f.putManifest(t, m)
	decodeSession(t, f.session(t, "robo", "ops2"))
	ops2 := f.room(t, f.ops2)
	f.lk.setRoom(ops2, fakeParticipant{identity: f.identity("robo"), joinedMs: 4_000})
	f.look(t)
	from := len(f.audit(t))
	f.lk.setRoom(ops)

	f.restart()
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = map[string]bool{ops: true} })
	f.sweep(t)
	f.look(t)
	f.requireStays(t, "ops cannot be read", "robo", from)
	f.lk.config(func(l *scriptedLiveKit) { l.listFail = nil })
	f.look(t)
	f.requireStays(t, "both read", "robo", from, "left reason=unobserved_restart")
	if rows := f.audits(t, store.AuditVoiceLeft); rows[len(rows)-1].Subject != fmt.Sprintf("channel:%d", f.ops.ID) {
		t.Errorf("left %s, want ops", rows[len(rows)-1].Subject)
	}
	f.lk.setRoom(ops2)
	f.look(t)
	f.requireStays(t, "gone from the other", "robo", from, "left reason=unobserved_restart", "left")
}

// TestRestartAfterALostRow: what the log has when the server stopped between
// something it saw and the row about it, or when the row could not be written.
// A failed write is logged, as one of a person's is, and the poller goes on.
func TestRestartAfterALostRow(t *testing.T) {
	for _, tt := range []struct {
		name, lost string
		want       []string
	}{
		{"the join", store.AuditVoiceJoined, []string{joinedRow(3_000)}},
		{"the leave", store.AuditVoiceLeft, []string{joinedRow(3_000), "left reason=unobserved_restart"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			from := len(f.audit(t))
			write := f.srv.voice.appendAuditNow
			f.srv.voice.appendAuditNow = func(ctx context.Context, actor, action, subject, detail string) (store.AuditEvent, error) {
				if action == tt.lost {
					return store.AuditEvent{}, errors.New("disk full")
				}
				return write(ctx, actor, action, subject, detail)
			}
			f.look(t)
			if tt.lost == store.AuditVoiceLeft {
				f.lk.setRoom(room)
				f.look(t)
			}
			if !strings.Contains(f.logs.buf.String(), "voice: audit write failed") {
				t.Error("the lost row is not in the server's log")
			}
			f.restart()
			f.sweep(t)
			f.look(t)
			f.requireStays(t, "after the restart", "robo", from, tt.want...)
		})
	}
}

// TestRestartWaitsForWhatItCannotRead: an agent whose place the store cannot
// say is settled by the pass that can. When the log itself cannot be read the
// passes go on, so the agent is shown, at the price of a second row for the
// same connection, and nothing is written twice once it can.
func TestRestartWaitsForWhatItCannotRead(t *testing.T) {
	const lost = "left reason=unobserved_restart"
	t.Run("the agent's place", func(t *testing.T) {
		for _, stays := range []bool{true, false} {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.look(t)
			from := len(f.audit(t))
			f.restart()
			real := f.srv.voice.entitle
			f.srv.voice.entitle = func(_ context.Context, identity string, _ int64) (int64, string, error) {
				id, _, _ := parseVoiceParticipant(identity)
				return id, "", errors.New("store unavailable")
			}
			f.sweep(t)
			f.look(t)
			f.requireStays(t, "undecided", "robo", from)
			f.srv.voice.entitle = real
			var want []string
			if !stays {
				f.lk.setRoom(room)
				want = []string{lost}
			}
			f.look(t)
			f.requireStays(t, fmt.Sprintf("decided, stays %v", stays), "robo", from, want...)
		}
	})
	t.Run("the log", func(t *testing.T) {
		// leaves: it goes between the sweep that reads the log and the next
		// pass, which had it in the room and saw it go.
		for _, tt := range []struct{ stays, leaves bool }{{stays: true}, {stays: true, leaves: true}, {}} {
			stays := tt.stays
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.look(t)
			from := len(f.audit(t))
			f.restart()
			real, asked := f.srv.voice.openVoiceJoins, 0
			f.srv.voice.openVoiceJoins = func(context.Context, int64) ([]store.OpenVoiceJoin, error) {
				asked++
				return nil, errors.New("store unavailable")
			}
			want := []string{joinedRow(3_000)}
			if !stays {
				f.lk.setRoom(room)
				want = nil
			}
			f.sweep(t)
			f.look(t)
			f.requireStays(t, "the log cannot be read", "robo", from, want...)
			if stays && !strings.Contains(f.who(t, f.ops), "robo") {
				t.Error("an agent in the room is not shown")
			}
			if next := f.srv.voice.nextDelay(); next > voiceSweepRetry {
				t.Errorf("the next sweep is %v away", next)
			}
			f.srv.voice.openVoiceJoins = real
			f.clock.Advance(voiceSweepRetry)
			f.sweep(t)
			if tt.leaves {
				f.lk.setRoom(room)
				want = append(want, "left")
			}
			f.look(t)
			f.sweep(t)
			f.look(t)
			if !stays {
				want = []string{lost}
			}
			f.requireStays(t, fmt.Sprintf("the log is back, %+v", tt), "robo", from, want...)
			if asked != 1 {
				t.Errorf("the log was asked for %d times", asked)
			}
		}
	})
	t.Run("once, and not while no agent is let in", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		asked := 0
		f.srv.voice.openVoiceJoins = func(context.Context, int64) ([]store.OpenVoiceJoin, error) {
			asked++
			return nil, nil
		}
		f.srv.agentVoice = false
		f.sweep(t)
		if asked != 0 {
			t.Error("the log was read on a server that lets no agent in")
		}
		f.srv.agentVoice = true
		f.sweep(t)
		f.sweep(t)
		if asked != 1 {
			t.Errorf("the log was read %d times", asked)
		}
	})
}

// TestTheReadOfTheLogDoesNotHoldThePollerUp: the poller, which looks after
// people too, waits for the log no longer than its limit, tries again ever
// later, and then leaves it until the next start, saying so. The passes go on.
func TestTheReadOfTheLogDoesNotHoldThePollerUp(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.look(t)
	f.lk.setRoom(room, mustParticipant(t, f, room, "ann"))
	from := len(f.audit(t))
	f.restart()
	real := f.srv.voice.openVoiceJoins
	start := f.clock.Now()
	var asked []time.Duration
	f.srv.voice.hookReadTimeout = 10 * time.Millisecond
	f.srv.voice.openVoiceJoins = func(ctx context.Context, _ int64) ([]store.OpenVoiceJoin, error) {
		asked = append(asked, f.clock.Now().Sub(start))
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(20 * time.Second):
			t.Error("the read has no limit")
			return nil, errors.New("stalled")
		}
	}
	for range 200 {
		f.sweep(t)
		if len(asked) < openJoinsTries && f.srv.voice.nextSweep.After(start.Add([]time.Duration{1, 6, 31}[len(asked)-1]*time.Second)) {
			t.Fatalf("after %v the next sweep is at %v", asked, f.srv.voice.nextSweep.Sub(start))
		}
		f.clock.Advance(voiceSweepRetry)
	}
	if want := []time.Duration{0, time.Second, 6 * time.Second, 31 * time.Second}; !slices.Equal(asked, want) {
		t.Errorf("the log was asked for at %v, want %v", asked, want)
	}
	if n := strings.Count(f.logs.buf.String(), "voice: gave up reading which agents"); n != 1 {
		t.Errorf("giving up was logged %d times", n)
	}
	f.look(t)
	if got := f.who(t, f.ops); got != "ann" {
		t.Errorf("in voice: %s", got)
	}
	f.requireStays(t, "given up", "robo", from)
	// The next start makes up for it.
	f.restart()
	f.srv.voice.openVoiceJoins = real
	f.sweep(t)
	f.look(t)
	f.requireStays(t, "the next start", "robo", from, "left reason=unobserved_restart")
}

// TestAgentRowsAreWrittenLater: a voice_joined or voice_left of an agent that
// could not be written is written by the next pass that can, once, before
// anything newer about it, and with the time the server saw it. A person's is
// lost, as it always was.
func TestAgentRowsAreWrittenLater(t *testing.T) {
	// broken makes every write of an audit row by the poller fail, but for
	// those that ok lets through.
	broken := func(f *presenceFixture, ok func(action, actor string) bool) (mend func()) {
		p := f.srv.voice
		now, at, late := p.appendAuditNow, p.appendAudit, p.appendAuditLate
		p.appendAuditNow = func(ctx context.Context, actor, action, subject, detail string) (store.AuditEvent, error) {
			if ok != nil && ok(action, actor) {
				return now(ctx, actor, action, subject, detail)
			}
			return store.AuditEvent{}, errors.New("disk full")
		}
		p.appendAudit = func(context.Context, string, string, string, string, time.Time) (store.AuditEvent, error) {
			return store.AuditEvent{}, errors.New("disk full")
		}
		p.appendAuditLate = func(context.Context, string, string, string, string, time.Time, int64) (store.AuditEvent, error) {
			return store.AuditEvent{}, errors.New("disk full")
		}
		return func() { p.appendAuditNow, p.appendAudit, p.appendAuditLate = now, at, late }
	}
	// settle is a pass by when whatever waits is due.
	settle := func(t *testing.T, f *presenceFixture) {
		t.Helper()
		f.clock.Advance(voiceSweepInterval)
		f.pass(t)
	}
	in := func(f *presenceFixture, ms int64) []fakeParticipant {
		if ms == 0 {
			return nil
		}
		return []fakeParticipant{{identity: f.identity("robo"), joinedMs: ms}, {identity: f.identity("ann"), joinedMs: ms}}
	}
	for _, tt := range []struct {
		name string
		// during is what LiveKit lists at each look while no row can be
		// written, after at the looks from then on; 0 is an empty room.
		during, after []int64
		agent, person []string
		// seen is the look, from 1, at which each of the agent's rows was seen.
		seen []int
	}{
		{name: "the join, and it stays", during: []int64{3_000, 3_000, 3_000}, after: []int64{3_000, 3_000},
			agent: []string{joinedRow(3_000)}, seen: []int{1}},
		{name: "the join, and it leaves later", during: []int64{3_000}, after: []int64{0},
			agent: []string{joinedRow(3_000), "left"}, person: []string{"left"}, seen: []int{1, 2}},
		{name: "in and out and in", during: []int64{3_000, 0, 5_000, 6_000}, after: []int64{7_000},
			agent:  []string{joinedRow(3_000), "left", joinedRow(5_000), "left", joinedRow(6_000), "left", joinedRow(7_000)},
			person: []string{"left", "joined"}, seen: []int{1, 2, 3, 4, 4, 5, 5}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.lk.setRoom(room)
			f.look(t)
			from := len(f.audit(t))
			begin := f.clock.Now()
			mend := broken(f, nil)
			for _, ms := range tt.during {
				f.lk.setRoom(room, in(f, ms)...)
				f.look(t)
			}
			f.requireStays(t, "while nothing can be written", "robo", from)
			mend()
			for _, ms := range tt.after {
				f.lk.setRoom(room, in(f, ms)...)
				f.look(t)
			}
			settle(t, f)
			f.look(t)
			f.requireStays(t, "written", "robo", from, tt.agent...)
			f.requireStays(t, "written", "ann", from, tt.person...)
			// All of them waited, and carry the time of their look.
			i := 0
			for _, e := range f.audit(t)[from:] {
				if e.Actor != f.actor("robo") {
					continue
				}
				if want := begin.Add(time.Duration(tt.seen[i]) * testPassGap); !e.CreatedAt.Equal(want) {
					t.Errorf("row %d is timed %v, want %v", i, e.CreatedAt, want)
				}
				i++
			}
			f.requireNoSecrets(t)
		})
	}

	t.Run("behind an older one", func(t *testing.T) {
		// The join cannot be written and the leave could: it waits its turn.
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		from := len(f.audit(t))
		mend := broken(f, func(action, _ string) bool { return action == store.AuditVoiceLeft })
		f.look(t)
		f.lk.setRoom(room)
		f.look(t)
		f.requireStays(t, "the join waits", "robo", from)
		mend()
		settle(t, f)
		f.requireStays(t, "both", "robo", from, joinedRow(3_000), "left")
	})

	t.Run("whatever LiveKit does, and with nobody in voice", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		f.clock.Advance(voiceSessionRecent)
		f.sweep(t)
		from := len(f.audit(t))
		mend := broken(f, nil)
		f.lk.setRoom(room)
		f.look(t)
		// The loop sleeps until the row is due, no longer and no less.
		p := f.srv.voice
		if p.anyInUse() || p.nextDelay() != voiceSweepRetry {
			t.Errorf("in use %v; the next pass is %v away", p.anyInUse(), p.nextDelay())
		}
		f.clock.Advance(voiceSweepRetry)
		f.pass(t)
		if d := p.nextDelay(); d != 5*voiceSweepRetry {
			t.Errorf("after another failure the next pass is %v away", d)
		}
		mend()
		f.lk.setListStatus(http.StatusInternalServerError)
		f.clock.Advance(time.Minute)
		p.runSweep(context.Background())
		f.requireStays(t, "before the pass", "robo", from)
		p.runPass(context.Background()) // in backoff: it asks LiveKit nothing
		f.requireStays(t, "written", "robo", from, "left")
		if !p.rowsAt.IsZero() {
			t.Error("nothing waits, and a pass is still due for it")
		}
	})

	t.Run("without holding the passes up", func(t *testing.T) {
		// A write that fails can take as long as SQLite waits for a lock. The
		// rows that wait are tried ever less often, and after the pass has
		// put out whom it has to.
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setRoom(room, mustParticipant(t, f, room, "robo"), mustParticipant(t, f, room, "ann"))
		broken(f, nil)
		p := f.srv.voice
		f.look(t)
		failed := f.clock.Now()
		var tried []time.Duration
		p.appendAuditLate = func(context.Context, string, string, string, string, time.Time, int64) (store.AuditEvent, error) {
			tried = append(tried, f.clock.Now().Sub(failed))
			if len(tried) == 1 && f.lk.in(room, f.identity("ann")) {
				t.Error("somebody who has to go waits for the audit log")
			}
			return store.AuditEvent{}, errors.New("database is locked")
		}
		f.clock.Advance(voiceSweepRetry - testPassGap)
		f.brake(t, "ann")
		for f.clock.Now().Sub(failed) < 100*time.Second {
			f.look(t)
		}
		if want := []time.Duration{time.Second, 6 * time.Second, 31 * time.Second, 61 * time.Second, 91 * time.Second}; !slices.Equal(tried, want) {
			t.Errorf("tried at %v, want %v", tried, want)
		}
	})

	t.Run("with the sponsor it had", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setRoom(room, mustParticipant(t, f, room, "robo"))
		f.addPerson(t, "oper", true)
		was, _, err := f.srv.store.AgentSponsor(context.Background(), f.ids["robo"])
		if err != nil || was == f.ids["oper"] {
			t.Fatal(was, err)
		}
		mend := broken(f, nil)
		f.look(t)
		legacyExec(t, f.srv, "UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", f.ids["oper"], f.ids["robo"])
		mend()
		settle(t, f)
		f.lk.setRoom(room)
		f.look(t)
		of := func(action string) (rows []store.AuditEvent) {
			for _, e := range f.audits(t, action) {
				if e.Actor == f.actor("robo") {
					rows = append(rows, e)
				}
			}
			return rows
		}
		joined, left := of(store.AuditVoiceJoined), of(store.AuditVoiceLeft)
		if len(joined) != 1 || joined[0].Sponsor != fmt.Sprintf("principal:%d", was) {
			t.Errorf("the join that waited: %+v, want sponsor %d", joined, was)
		}
		if len(left) != 1 || left[0].Sponsor != f.actor("oper") {
			t.Errorf("the leave after it: %+v, want sponsor %d", left, f.ids["oper"])
		}
	})

	t.Run("the log is read while a leave waits", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		f.restart()
		p := f.srv.voice
		read := p.openVoiceJoins
		p.openVoiceJoins = func(context.Context, int64) ([]store.OpenVoiceJoin, error) {
			return nil, errors.New("store unavailable")
		}
		f.sweep(t)
		f.look(t)
		mend := broken(f, nil)
		f.lk.setRoom(room)
		f.look(t)
		p.openVoiceJoins = read
		f.clock.Advance(voiceSweepRetry)
		f.sweep(t) // the log still has it in voice
		mend()
		settle(t, f)
		f.look(t)
		f.requireStays(t, "one leave", "robo", from, joinedRow(3_000), "left")
	})

	t.Run("no more than there is room for", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setRoom(room)
		f.look(t)
		other := voicePlace{f.ops2.ID, f.ids["robo"]}
		from := len(f.audit(t))
		mend := broken(f, nil)
		p := f.srv.voice
		p.unwritten.order.Lock()
		p.writeStay(context.Background(), stayRow(store.AuditVoiceJoined, other, " joined_at=unknown"))
		p.unwritten.order.Unlock()
		const joins = 60 // and as many leaves but one: 119 rows
		for i := range int64(joins) {
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 1_000 + i})
			f.look(t)
		}
		logs := f.logs.buf.String()
		if n := strings.Count(logs, "the oldest will be missing from the audit log"); n != 2*joins-1-agentRowsKept {
			t.Errorf("%d rows logged as dropped, want %d", n, 2*joins-1-agentRowsKept)
		}
		if !strings.Contains(logs, "joined_at=1970-01-01T00:00:01.000Z") {
			t.Error("the dropped row is not in the server's log")
		}
		mend()
		settle(t, f)
		rows := f.stays(t, "robo", from)
		if len(rows) != 1+agentRowsKept || rows[0] != "joined joined_at=unknown" || rows[len(rows)-1] != joinedRow(1_000+joins-1) {
			t.Errorf("%d rows, from %q to %q", len(rows), rows[0], rows[len(rows)-1])
		}
		if !strings.Contains(agentVoiceAuditBound, fmt.Sprintf("up to %d for each agent", agentRowsKept)) {
			t.Errorf("the bound does not say %d", agentRowsKept)
		}
	})
}

// TestAgentThatCannotBeRemoved: an agent that has to go and is still there is
// in voice in the log until it is gone, whoever wanted it out and in whatever
// way that failed. Presence stops showing it at once, as it does a person, of
// whom the log says then that they left.
func TestAgentThatCannotBeRemoved(t *testing.T) {
	ctx := context.Background()
	const mismatch = "removed reason=identity_mismatch"
	mark := func(f *presenceFixture, room string) {
		f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.marks = &fakeMarks{} })
	}
	refuse := func(f *presenceFixture, room string, on bool) {
		f.lk.config(func(l *scriptedLiveKit) { l.removeFail = map[string]bool{room: on} })
	}
	for _, tt := range []struct {
		name string
		// first says that no pass has seen it before it has to go.
		first bool
		// out has it put out, and LiveKit refuses.
		out  func(t *testing.T, f *presenceFixture, room string)
		held []string
		// then lets it go in the end; the passes and sweeps after that are
		// the test's.
		then func(t *testing.T, f *presenceFixture, room string)
		want []string
	}{
		{name: "by a pass", out: func(_ *testing.T, f *presenceFixture, room string) { mark(f, room); refuse(f, room, true) },
			then: func(_ *testing.T, f *presenceFixture, room string) { refuse(f, room, false) }, want: []string{mismatch, "left"}},
		{name: "by the pass that first sees it", first: true, out: func(_ *testing.T, f *presenceFixture, room string) { mark(f, room); refuse(f, room, true) },
			held: []string{joinedRow(3_000)},
			then: func(_ *testing.T, f *presenceFixture, room string) { refuse(f, room, false) }, want: []string{joinedRow(3_000), mismatch, "left"}},
		{name: "by a pass, and it leaves by itself", first: true, out: func(_ *testing.T, f *presenceFixture, room string) { mark(f, room); refuse(f, room, true) },
			held: []string{joinedRow(3_000)},
			then: func(_ *testing.T, f *presenceFixture, room string) { f.lk.setRoom(room) }, want: []string{joinedRow(3_000), "left"}},
		{name: "by a pass, and it connects again meanwhile", out: func(t *testing.T, f *presenceFixture, room string) {
			mark(f, room)
			refuse(f, room, true)
			f.look(t)
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.joinedMs = 8_000 })
		}, held: []string{"left", joinedRow(8_000)},
			then: func(_ *testing.T, f *presenceFixture, room string) { refuse(f, room, false) }, want: []string{"left", joinedRow(8_000), mismatch, "left"}},
		{name: "by a hook", out: func(_ *testing.T, f *presenceFixture, room string) {
			refuse(f, room, true)
			stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
			if err != nil {
				t.Fatal(err)
			}
			mark(f, room) // so that the passes want it out too
			f.srv.voice.evict(ctx, []store.VoiceRoom{stored}, f.ids["robo"], "test")
		}, then: func(_ *testing.T, f *presenceFixture, room string) { refuse(f, room, false) }, want: []string{mismatch, "left"}},
		{name: "by a hook that cannot read the rooms", out: func(_ *testing.T, f *presenceFixture, room string) {
			refuse(f, room, true)
			mark(f, room)
			f.srv.voice.forgetEverywhere(ctx, f.ids["robo"])
		}, then: func(_ *testing.T, f *presenceFixture, room string) { refuse(f, room, false) }, want: []string{mismatch, "left"}},
		{name: "with its room, which LiveKit does not delete", out: func(t *testing.T, f *presenceFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = map[string]bool{room: true} })
			f.putVoice(t, f.ids["robo"], false)
		}, then: func(_ *testing.T, f *presenceFixture, _ string) {
			f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = nil })
		}, want: []string{"left"}},
		{name: "with its room, which LiveKit then closes by itself", out: func(t *testing.T, f *presenceFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = map[string]bool{room: true} })
			f.putVoice(t, f.ids["robo"], false)
		}, then: func(_ *testing.T, f *presenceFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) { delete(l.rooms, room) })
		}, want: []string{"left"}},
		{name: "with its room, and by name", first: true, out: func(t *testing.T, f *presenceFixture, room string) {
			f.lk.config(func(l *scriptedLiveKit) {
				l.deleteFail, l.removeFail = map[string]bool{room: true}, map[string]bool{room: true}
			})
			f.brake(t, "robo")
		}, held: []string{joinedRow(3_000)},
			then: func(_ *testing.T, f *presenceFixture, _ string) {
				f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = nil })
			},
			want: []string{joinedRow(3_000), "left"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			if !tt.first {
				f.look(t)
			}
			from := len(f.audit(t))
			if tt.first {
				from = 0
			}
			tt.out(t, f, room)
			for range 2 {
				f.look(t)
				f.clock.Advance(voiceSweepInterval)
				f.sweep(t)
			}
			f.requireStays(t, "still connected", "robo", from, tt.held...)
			if got := f.who(t, f.ops); strings.Contains(got, "robo") {
				t.Errorf("presence shows %s", got)
			}
			tt.then(t, f, room)
			for range 2 {
				f.look(t)
				f.clock.Advance(voiceSweepInterval)
				f.sweep(t)
			}
			f.requireStays(t, "gone", "robo", from, tt.want...)
			f.requireNoSecrets(t)
		})
	}

	t.Run("a person", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		refuse(f, room, true)
		f.brake(t, "ann")
		f.look(t)
		f.look(t)
		f.requireStays(t, "still connected", "ann", from, "left")
		refuse(f, room, false)
		f.look(t)
		f.requireStays(t, "gone", "ann", from, "left", "removed reason=voice_not_allowed")
	})

	t.Run("a hook that removes it", func(t *testing.T) {
		// At once, and once, also when presence had not shown it for a while.
		for _, shown := range []bool{true, false} {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.look(t)
			from := len(f.audit(t))
			if !shown {
				mark(f, room)
				refuse(f, room, true)
				f.look(t)
				refuse(f, room, false)
			}
			stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.srv.voice.evict(ctx, []store.VoiceRoom{stored}, f.ids["robo"], "test")
			f.requireStays(t, fmt.Sprintf("shown %v", shown), "robo", from, "removed reason=test", "left")
			f.look(t)
			f.look(t)
			f.requireStays(t, fmt.Sprintf("shown %v, later", shown), "robo", from, "removed reason=test", "left")
		}
	})

	t.Run("a hook that is overtaken", func(t *testing.T) {
		// While LiveKit removes one connection a pass sees the next. The hook
		// closes only the stay it found.
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		once := false
		f.lk.config(func(l *scriptedLiveKit) {
			l.keepAfterRemove = true
			l.onRemove = func(_, identity string) {
				if identity == f.identity("robo") && !once {
					once = true
					f.lk.update(room, identity, func(p *fakeParticipant) { p.joinedMs = 9_000 })
					f.look(t)
				}
			}
		})
		stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
		if err != nil {
			t.Fatal(err)
		}
		f.srv.voice.evict(ctx, []store.VoiceRoom{stored}, f.ids["robo"], "test")
		f.look(t)
		f.requireStays(t, "overtaken", "robo", from, "left", joinedRow(9_000), "removed reason=test")
	})

	t.Run("a hook during a pass", func(t *testing.T) {
		// The pass was listed the agent before the hook removed it.
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
		if err != nil {
			t.Fatal(err)
		}
		real := f.srv.voice.entitle
		f.srv.voice.entitle = func(ctx context.Context, identity string, channelID int64) (int64, string, error) {
			id, reason, err := real(ctx, identity, channelID)
			if identity == f.identity("robo") {
				f.srv.voice.evict(ctx, []store.VoiceRoom{stored}, id, "test")
			}
			return id, reason, err
		}
		f.look(t)
		f.srv.voice.entitle = real
		f.look(t)
		f.look(t)
		f.requireStays(t, "removed", "robo", from, "removed reason=test", "left")
	})

	t.Run("a pass over the old room after the new one's", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		f.rotateInStoreOnly(t)
		decodeSession(t, f.session(t, "robo", "ops"))
		p, next := f.srv.voice, f.room(t, f.ops)
		f.lk.setRoom(next, fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000})
		for _, name := range []string{next, room, next, room} {
			// Whichever the session route forgot is made anew, as it was.
			r := p.roomNamed(name)
			if r == nil {
				t.Fatalf("the poller does not have room %q", name)
			}
			if err := p.pollRoom(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
		f.requireStays(t, "in both", "robo", from, "left", joinedRow(9_000))
	})

	t.Run("its viewer", func(t *testing.T) {
		// Its own connection goes and the viewer cannot be removed.
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		f.lk.setRoom(room, fakeParticipant{identity: f.viewID("robo"), joinedMs: 4_000, listenOnly: true, marks: &fakeMarks{}},
			fakeParticipant{identity: f.screenID("robo"), joinedMs: 4_000, noSubscribe: true, marks: &fakeMarks{}})
		refuse(f, room, true)
		f.look(t)
		f.look(t)
		f.requireStays(t, "the viewer", "robo", from, "left", joinedRow(4_000)+" participant=view")
		f.lk.setRoom(room, fakeParticipant{identity: f.screenID("robo"), joinedMs: 4_000, noSubscribe: true, marks: &fakeMarks{}})
		f.look(t)
		f.requireStays(t, "only the companion", "robo", from, "left", joinedRow(4_000)+" participant=view", "left")
	})

	t.Run("in the new room before the old one is gone", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.look(t)
		from := len(f.audit(t))
		f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = map[string]bool{room: true} })
		f.putVoice(t, f.ids["robo"], false)
		f.putVoice(t, f.ids["robo"], true)
		decodeSession(t, f.session(t, "robo", "ops"))
		// LiveKit gives no time: that it is another connection, the room says.
		f.lk.setRoom(f.room(t, f.ops), fakeParticipant{identity: f.identity("robo")})
		f.look(t)
		f.requireStays(t, "in both", "robo", from, "left", "joined joined_at=unknown")
		f.lk.config(func(l *scriptedLiveKit) { l.deleteFail = nil })
		f.sweep(t)
		f.look(t)
		f.requireStays(t, "moved", "robo", from, "left", "joined joined_at=unknown")
	})

	t.Run("nobody known to stand behind it", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		legacyExec(t, f.srv, "DELETE FROM voice_room_holders WHERE principal_id = ?", f.ids["robo"])
		refuse(f, room, true)
		f.look(t)
		f.look(t)
		f.requireStays(t, "no session", "robo", 0, joinedRow(3_000)+" issuer=unknown")
	})
}

// TestAgentTransmissionEndsBeforeItsLeave: when an agent's viewer takes over
// from the connection that was transmitting, the transmission ends first.
func TestAgentTransmissionEndsBeforeItsLeave(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000, published: true})
	for range 4 {
		f.look(t)
	}
	f.lk.setRoom(room, fakeParticipant{identity: f.viewID("robo"), joinedMs: 4_000, listenOnly: true})
	f.look(t)
	var got []string
	for _, e := range f.audit(t) {
		if e.Actor == f.actor("robo") && (strings.HasPrefix(e.Action, "voice_transmit") || e.Action == store.AuditVoiceJoined || e.Action == store.AuditVoiceLeft) {
			got = append(got, e.Action)
		}
	}
	want := []string{store.AuditVoiceJoined, store.AuditVoiceTransmitUnreported, store.AuditVoiceTransmitStopped, store.AuditVoiceLeft, store.AuditVoiceJoined}
	if !slices.Equal(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// TestPeopleDoNotWaitForAgentsRows: the one lock that keeps the rows of agents
// in order is taken by a pass only over a room with an agent, and held for no
// row after the last join or leave of one; and by a hook only for an agent.
func TestPeopleDoNotWaitForAgentsRows(t *testing.T) {
	ctx := context.Background()
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	p := f.srv.voice
	free := map[string][]bool{}
	write := p.appendAuditNow
	p.appendAuditNow = func(ctx context.Context, actor, action, subject, detail string) (store.AuditEvent, error) {
		ok := p.unwritten.order.TryLock()
		if ok {
			p.unwritten.order.Unlock()
		}
		free[actor] = append(free[actor], ok)
		return write(ctx, actor, action, subject, detail)
	}
	f.lk.setRoom(room, mustParticipant(t, f, room, "robo"))
	f.look(t)
	delete(free, f.actor("ann")) // her leave, in the pass that saw the agent
	f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000}, fakeParticipant{identity: f.identity("ann"), joinedMs: 4_000})
	f.look(t)
	if !slices.Equal(free[f.actor("robo")], []bool{false}) || !slices.Equal(free[f.actor("ann")], []bool{true}) {
		t.Errorf("the lock was free for the agent's row %v, for the person's %v", free[f.actor("robo")], free[f.actor("ann")])
	}

	f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 4_000})
	f.look(t)
	if !slices.Equal(free[f.actor("robo")], []bool{false, false}) {
		t.Errorf("the lock was free for the agent's rows %v", free[f.actor("robo")])
	}
	p.appendAuditNow = write
	stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
	if err != nil {
		t.Fatal(err)
	}
	p.unwritten.order.Lock() // somebody's row takes its time
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.nextDelay()
		p.runPass(ctx)
		p.evict(ctx, []store.VoiceRoom{stored}, f.ids["ann"], "test")
		p.deleteRooms(ctx, []store.VoiceRoom{stored})
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("people wait for an agent's row")
	}
	p.unwritten.order.Unlock()
	<-done
}

// TestAgentViewerThenItself: the row of the connection that takes over from a
// viewer names who stands behind the agent by then, and a restart finds that
// connection in the log.
func TestAgentViewerThenItself(t *testing.T) {
	f, room := newAgentVoiceFixture(t)
	f.grantVoice(t, vListen, vTalk)
	f.addPerson(t, "oper", true)
	f.madeBy(t, f.ids["oper"], 0)
	decodeSession(t, f.session(t, "robo", "ops"))
	from := len(f.audit(t))
	f.lk.setRoom(room, fakeParticipant{identity: f.viewID("robo"), joinedMs: 4_000, listenOnly: true})
	f.look(t)
	_, tok, err := f.srv.store.CreateCredential(context.Background(), "system", f.ids["robo"], "second", nil)
	if err != nil {
		t.Fatal(err)
	}
	f.tokens["robo"] = tok
	f.madeBy(t, f.ids["root"], 0)
	decodeSession(t, f.session(t, "robo", "ops"))
	f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: 5_000})
	f.look(t)
	want := []string{
		joinedRow(4_000) + fmt.Sprintf(" participant=view issuer=%d", f.ids["oper"]), "left",
		joinedRow(5_000) + fmt.Sprintf(" issuer=%d issuer=%d", min(f.ids["root"], f.ids["oper"]), max(f.ids["root"], f.ids["oper"])),
	}
	f.requireStays(t, "taken over", "robo", from, want...)
	f.restart()
	f.sweep(t)
	f.look(t)
	f.requireStays(t, "after a restart", "robo", from, want...)
}

// TestRestartShowsTheAgent: an agent that is there after a restart writes no
// row, and whoever watches the channel is still told that it is there.
func TestRestartShowsTheAgent(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.lk.setRoom(room, mustParticipant(t, f, room, "robo"))
	f.look(t)
	f.restart()
	f.sweep(t)
	sub := f.srv.voice.subscribe(f.ops.ID, f.ids["ann"], 0)
	defer sub.cancel()
	select {
	case <-sub.wake:
	default:
	}
	f.look(t)
	select {
	case <-sub.wake:
	default:
		t.Error("nobody was told")
	}
	if got := f.who(t, f.ops); got != "robo" {
		t.Errorf("in voice: %s", got)
	}
}

// TestAgentRowsKeepLiveKitsClock: whatever conchd's clock says, the time in an
// agent's row is LiveKit's, and one LiveKit does not give is unknown. Two
// connections are the same only by a time both have.
func TestAgentRowsKeepLiveKitsClock(t *testing.T) {
	for _, conchd := range []time.Time{time.UnixMilli(0), time.Date(2040, 2, 3, 4, 5, 6, 0, time.UTC)} {
		for _, ms := range []int64{0, 1_798_556_238_055} {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.clock.Set(conchd)
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("robo"), joinedMs: ms})
			from := len(f.audit(t))
			f.pass(t)
			want := "joined joined_at=unknown"
			if ms != 0 {
				want = "joined joined_at=2026-12-29T14:57:18.055Z"
			}
			f.requireStays(t, fmt.Sprintf("conchd at %v", conchd), "robo", from, want)
		}
	}
	at := time.UnixMilli(1_798_556_238_055)
	for _, tt := range []struct {
		name     string
		row      agentConn
		identity string
		listed   time.Time
		same     bool
	}{
		{"the same time", agentConn{"p7", at}, "p7", at, true},
		{"the same time in another zone", agentConn{"p7", at.In(time.FixedZone("", 3600))}, "p7", at.UTC(), true},
		{"a millisecond later", agentConn{"p7", at}, "p7", at.Add(time.Millisecond), false},
		{"another agent", agentConn{"p7", at}, "p71", at, false},
		{"its viewer", agentConn{"p7", at}, "p7.view", at, false},
		{"a viewer's row", agentConn{"p7.view", at}, "p7.view", at, true},
		{"a viewer's row and itself", agentConn{"p7.view", at}, "p7", at, false},
		{"no time in the row", agentConn{"p7", time.Time{}}, "p7", at, false},
		{"no time listed", agentConn{"p7", at}, "p7", time.Time{}, false},
		{"no time at all", agentConn{"p7", time.Time{}}, "p7", time.Time{}, false},
	} {
		row := "channel=1 audience=channel source=observed" + tt.row.detail() + " issuer=9"
		if got := parseAgentConn(7, row).is(livekit.Participant{Identity: tt.identity, JoinedAt: tt.listed}); got != tt.same {
			t.Errorf("%s: %q is it %v, want %v", tt.name, row, got, tt.same)
		}
	}
}

// TestAgentSharesAndCamerasNameIt: the rows of an agent's share and camera
// have the agent as their actor, with its sponsor.
func TestAgentSharesAndCamerasNameIt(t *testing.T) {
	f, _ := newAgentVoiceFixture(t, vListen, vTalk)
	f.look(t)
	for _, r := range agentRoutes() {
		switch r.name {
		case "share", "share stop", "camera", "camera stop":
			if res := f.call(t, "robo", r); res.status/100 != 2 {
				t.Fatalf("%s: %d %s", r.name, res.status, res.body)
			}
		}
	}
	for _, action := range []string{store.AuditVoiceShareStarted, store.AuditVoiceShareStopped, store.AuditVoiceCameraStarted, store.AuditVoiceCameraStopped} {
		rows := f.audits(t, action)
		if len(rows) != 1 || rows[0].Actor != f.actor("robo") || rows[0].Sponsor == "" {
			t.Errorf("%s: %+v, want one by the agent with its sponsor", action, rows)
		}
	}
	f.requireNoSecrets(t)
}

// TestAgentVoiceAuditBoundIsStated: the manual says what the rows cannot show
// in the words of agentVoiceAuditBound, and so does the help of the permission
// audit view's agents category once agents are let into voice. Whoever takes
// agentVoiceReady away adds it there (schema.PermissionAuditAgentsHelp).
func TestAgentVoiceAuditBoundIsStated(t *testing.T) {
	manual, err := os.ReadFile("../../docs/manual.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manual), agentVoiceAuditBound) {
		t.Errorf("docs/manual.md does not have: %s", agentVoiceAuditBound)
	}
	if agentVoiceReady && !strings.Contains(schema.PermissionAuditAgentsHelp, agentVoiceAuditBound) {
		t.Errorf("schema.PermissionAuditAgentsHelp does not have: %s", agentVoiceAuditBound)
	}
}
