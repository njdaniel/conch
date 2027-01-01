package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// An agent that loses voice while it is connected (issue #3243), over the
// scripted LiveKit, with the stop opened as in agent_voice_test.go.

// rotations is the reason of every rotation so far, in order.
func (f *presenceFixture) rotations(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range f.audits(t, store.AuditVoiceRoomRotated) {
		out = append(out, strings.TrimPrefix(e.Detail, "reason="))
	}
	return out
}

// requireRotations requires exactly these rotations, before and after two
// passes and two sweeps more.
func (f *presenceFixture) requireRotations(t *testing.T, when string, want ...string) {
	t.Helper()
	if got := f.rotations(t); !slices.Equal(got, want) {
		t.Errorf("%s: rotations %q, want %q", when, got, want)
	}
	for range 2 {
		f.clock.Advance(testPassGap)
		f.srv.voice.runPass(context.Background())
		f.clock.Advance(voiceSweepInterval)
		f.srv.voice.runSweep(context.Background())
	}
	if got := f.rotations(t); !slices.Equal(got, want) {
		t.Errorf("%s, and four looks later: rotations %q, want %q", when, got, want)
	}
}

// withMaker is newAgentVoiceFixture where robo's credential was made by oper,
// an operator in ops who does not sponsor robo.
func withMaker(t *testing.T, perms ...schema.ChannelPermission) (*presenceFixture, string) {
	t.Helper()
	f, room := newAgentVoiceFixture(t, perms...)
	f.addPerson(t, "oper", true)
	f.madeBy(t, f.ids["oper"], 0)
	return f, room
}

// must sends a request as the owner and requires a 2xx.
func (f *presenceFixture) must(t *testing.T, method, path string, body any) {
	t.Helper()
	raw := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	if res := f.callREST(t, method, path, f.rootTok, raw); res.status/100 != 2 {
		t.Fatalf("%s %s: %d %s", method, path, res.status, res.body)
	}
}

// sponsoredBy makes who robo's sponsor, and a member of ops by the channel's
// own rules, as a sponsor's ceiling asks.
func (f *presenceFixture) sponsoredBy(t *testing.T, who string) {
	t.Helper()
	legacyExec(t, f.srv, "UPDATE channel_members SET via = 'invite' WHERE principal_id = ?", f.ids[who])
	legacyExec(t, f.srv, "UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", f.ids[who], f.ids["robo"])
}

// cellsOff is the request that turns use_voice, and what needs it, off in the
// members' column.
func (f *presenceFixture) cellsOff(t *testing.T, perms ...schema.Permission) schema.PutPermissionsRequestV1 {
	t.Helper()
	req := schema.PutPermissionsRequestV1{Revision: f.revision(t)}
	for _, p := range perms {
		req.Changes = append(req.Changes, schema.PermissionChangeV1{Permission: p, Role: schema.PermissionRoleMember, Granted: false})
	}
	return req
}

var allMedia = []schema.Permission{schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera}

// TestEveryRevokingRouteRotatesAtOnce: each route that takes voice from an
// agent, or from somebody behind its credential, rotates the room once,
// before it answers, and the next passes and sweeps find nothing more to do.
// The old name is gone for good and people get into the new room.
func TestEveryRevokingRouteRotatesAtOnce(t *testing.T) {
	path := func(f *presenceFixture, who, rest string) string {
		return fmt.Sprintf("/v1/principals/%d%s", f.ids[who], rest)
	}
	for _, tt := range []struct {
		name   string
		before func(t *testing.T, f *presenceFixture)
		route  func(t *testing.T, f *presenceFixture)
		reason string
		// left: a session is still issued, with less in it.
		left bool
		// away: nobody is connected, and the agent holds a token.
		away bool
		// enters is who asks for a session after it; ann when empty.
		enters string
	}{
		{name: "the manifest without voice", reason: "agent_manifest", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", path(f, "robo", "/manifest"), f.voiceManifest())
		}},
		{name: "the manifest without voice.join", reason: "agent_manifest", route: func(t *testing.T, f *presenceFixture) {
			req := f.voiceManifest(vListen, vTalk)
			req.Capabilities = req.Capabilities[:1]
			f.must(t, "PUT", path(f, "robo", "/manifest"), req)
		}},
		{name: "the manifest without voice_talk", reason: "agent_manifest", left: true, route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", path(f, "robo", "/manifest"), f.voiceManifest(vListen))
		}},
		{name: "the manifest without voice_listen", reason: "agent_manifest", left: true, route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", path(f, "robo", "/manifest"), f.voiceManifest(vTalk))
		}},
		{name: "the agent's switch", reason: "agent_brake", route: func(t *testing.T, f *presenceFixture) { f.putVoice(t, f.ids["robo"], false) }},
		{name: "the members' cell", reason: "agent_brake", enters: "oper", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", "/v1/permissions", f.cellsOff(t, allMedia...))
		}},
		{name: "the members' cell, the agent not connected", reason: "agent_brake", enters: "oper", away: true, route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", "/v1/permissions", f.cellsOff(t, allMedia...))
		}},
		{name: "the agent's switch, the agent not connected", reason: "agent_brake", away: true, route: func(t *testing.T, f *presenceFixture) {
			f.putVoice(t, f.ids["robo"], false)
		}},
		{name: "the agent disabled", reason: "principal_disabled", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "POST", path(f, "robo", "/disable"), nil)
		}},
		{name: "the maker disabled", reason: "agent_issuer", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "POST", path(f, "oper", "/disable"), nil)
		}},
		{name: "the maker's switch", reason: "agent_issuer", route: func(t *testing.T, f *presenceFixture) { f.putVoice(t, f.ids["oper"], false) }},
		{name: "the maker out of the channel", reason: "agent_issuer", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.ids["oper"]), nil)
		}},
		{name: "the maker leaves the channel", reason: "agent_issuer", route: func(t *testing.T, f *presenceFixture) {
			if res := f.callREST(t, "POST", "/v1/channels/ops/leave", f.tokens["oper"], ""); res.status/100 != 2 {
				t.Fatalf("leave: %d %s", res.status, res.body)
			}
		}},
		{name: "the maker banned from the channel", reason: "agent_issuer", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", fmt.Sprintf("/v1/channels/ops/bans/%d", f.ids["oper"]), nil)
		}},
		{name: "the maker's owner mark", reason: "agent_issuer", before: func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE principals SET owner = 1 WHERE id = ?", f.ids["oper"])
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE principal_id = ?", f.ids["oper"])
		}, route: func(t *testing.T, f *presenceFixture) {
			no := false
			f.must(t, "PUT", path(f, "oper", "/role"), schema.RoleChangeRequestV1{Role: schema.RoleOperator, Owner: &no})
		}},
		{name: "the agent out of the channel", reason: "member_removed", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.ids["robo"]), nil)
		}},
		{name: "the credential revoked", reason: "credential_revoked", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "DELETE", fmt.Sprintf("/v1/credentials/%d", f.credID(t, "robo")), nil)
		}},
		{name: "every credential revoked", reason: "credential_revoked", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "POST", path(f, "robo", "/credentials/revoke-all"), nil)
		}},
		{name: "the sponsor's owner mark", reason: "agent_manifest", before: func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE principals SET owner = 1 WHERE id = ?", f.ids["oper"])
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE principal_id = ?", f.ids["oper"])
			f.madeBy(t, f.root.ID, 0)
			f.sponsoredBy(t, "oper")
		}, route: func(t *testing.T, f *presenceFixture) {
			no := false
			f.must(t, "PUT", path(f, "oper", "/role"), schema.RoleChangeRequestV1{Role: schema.RoleOperator, Owner: &no})
		}},
		{name: "the sponsor out of the channel", reason: "agent_manifest", before: func(t *testing.T, f *presenceFixture) {
			f.madeBy(t, f.root.ID, 0)
			f.sponsoredBy(t, "oper")
		}, route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "DELETE", fmt.Sprintf("/v1/channels/ops/members/%d", f.ids["oper"]), nil)
		}},
		{name: "the sponsor's switch", reason: "agent_manifest", before: func(t *testing.T, f *presenceFixture) {
			f.madeBy(t, f.root.ID, 0)
			f.sponsoredBy(t, "oper")
		}, route: func(t *testing.T, f *presenceFixture) { f.putVoice(t, f.ids["oper"], false) }},
		{name: "the sponsor leaves the channel", reason: "agent_manifest", before: func(t *testing.T, f *presenceFixture) {
			f.madeBy(t, f.root.ID, 0)
			f.sponsoredBy(t, "oper")
		}, route: func(t *testing.T, f *presenceFixture) {
			if res := f.callREST(t, "POST", "/v1/channels/ops/leave", f.tokens["oper"], ""); res.status/100 != 2 {
				t.Fatalf("leave: %d %s", res.status, res.body)
			}
		}},
		{name: "the sponsor no operator any more", reason: "principal_disabled", before: func(t *testing.T, f *presenceFixture) {
			f.sponsoredBy(t, "oper")
		}, route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", path(f, "oper", "/role"), schema.RoleChangeRequestV1{Role: schema.RoleMember})
		}},
		{name: "another sponsor", reason: "credential_revoked", route: func(t *testing.T, f *presenceFixture) {
			f.must(t, "PUT", path(f, "robo", "/sponsor"), schema.PutAgentSponsorRequestV1{SponsorID: f.ids["oper"]})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := withMaker(t, vListen, vTalk)
			if tt.before != nil {
				tt.before(t, f)
			}
			f.at(200)
			f.pass(t)
			f.requireRotations(t, "before")
			if !f.lk.in(room, f.identity("robo")) {
				t.Fatal("an agent with voice was put out")
			}
			if tt.away {
				for _, who := range []string{"robo", "ann", "ann2"} {
					f.lk.drop(room, f.identity(who))
				}
				f.clock.Advance(voiceSessionRecent)
				f.pass(t)
			}
			tt.route(t, f)
			next := f.room(t, f.ops)
			if next == room {
				t.Error("the room is the same when the route has answered")
			}
			if f.lk.has(room) || f.lk.callsFor("DeleteRoom", room) != 1 {
				t.Errorf("the old room was deleted %d times", f.lk.callsFor("DeleteRoom", room))
			}
			f.requireRotations(t, "the loss", tt.reason)
			if got := decodeSession(t, f.session(t, cmp.Or(tt.enters, "ann"), "ops")).Rooms[0].Room; got != next {
				t.Error("a person is not let into the new room")
			}
			res := f.session(t, "robo", "ops")
			if tt.left {
				decodeSession(t, res)
			} else if res.status == http.StatusOK {
				t.Errorf("the agent got another session: %s", res.body)
			}
			f.requireRotations(t, "both have asked again", tt.reason)
		})
	}
}

// TestPassesJudgeAgents: an agent with voice stays through every pass, and
// one that loses any of what the routes ask is put out by the next pass, with
// its companion and its viewer, however it lost it: every change here is made
// underneath the routes. The room is then rotated, once.
func TestPassesJudgeAgents(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name    string
		lose    func(t *testing.T, f *presenceFixture)
		removed string // the reason in voice_participant_removed
		rotated string
	}{
		{name: "nothing lost", lose: func(*testing.T, *presenceFixture) {}},
		{"the grant removed", func(t *testing.T, f *presenceFixture) { f.grantVoice(t) }, "agent_manifest", "agent_manifest"},
		{"the sponsor's ceiling, with the manifest as it was", func(t *testing.T, f *presenceFixture) {
			f.addPerson(t, "spon", true)
			f.sponsoredBy(t, "spon")
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE principal_id = ?", f.ids["spon"])
		}, "agent_manifest", "agent_manifest"},
		{"the switch off", func(t *testing.T, f *presenceFixture) { f.brake(t, "robo") }, "agent_brake", "agent_brake"},
		{"the members' cell off", func(t *testing.T, f *presenceFixture) {
			f.setCells(t, allMedia, schema.PermissionRoleMember)
		}, "agent_brake", "agent_brake"},
		{"disabled", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.DisablePrincipal(ctx, "system", f.ids["robo"]); err != nil {
				t.Fatal(err)
			}
		}, voiceReasonDisabled, "principal_disabled"},
		{"the issuer's voice off", func(t *testing.T, f *presenceFixture) { f.brake(t, "oper") }, "agent_issuer", "agent_issuer"},
		{"the issuer out of the channel", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["oper"]); err != nil {
				t.Fatal(err)
			}
		}, "agent_issuer", "agent_issuer"},
		{"its credential revoked underneath", func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE credentials SET revoked_at = 1 WHERE principal_id = ?", f.ids["robo"])
		}, "credential_revoked", "credential_revoked"},
		{"its credential run out", func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE credentials SET expires_at = 1 WHERE principal_id = ?", f.ids["robo"])
		}, "credential_revoked", "credential_expired"},
		{"removed from the channel", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["robo"]); err != nil {
				t.Fatal(err)
			}
		}, voiceReasonNotMember, "member_removed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := withMaker(t, vListen, vTalk)
			f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"),
				fakeParticipant{identity: f.screenID("robo"), joinedMs: 4_000, listenOnly: true},
				fakeParticipant{identity: f.viewID("robo"), joinedMs: 4_100, listenOnly: true})
			f.at(200)
			f.pass(t)
			if got := f.who(t, f.ops); got != "ann,robo" {
				t.Fatalf("in voice: %s", got)
			}
			tt.lose(t, f)
			f.at(700)
			f.pass(t)
			if tt.removed == "" {
				if got := f.who(t, f.ops); got != "ann,robo" || len(f.removedRows(t)) != 0 {
					t.Errorf("in voice: %s; removed %q", got, f.removedRows(t))
				}
				f.requireRotations(t, "nothing lost")
				return
			}
			// People lose voice with the cell too, for a reason of theirs.
			rows := slices.DeleteFunc(f.audits(t, store.AuditVoiceParticipantRemoved), func(e store.AuditEvent) bool {
				return strings.Contains(e.Detail, voiceReasonVoiceOff)
			})
			if len(rows) != 3 {
				t.Errorf("%d removals, want the agent, its companion and its viewer: %+v", len(rows), rows)
			}
			for _, e := range rows {
				if !strings.Contains(e.Detail, fmt.Sprintf("principal=%d reason=%s", f.ids["robo"], tt.removed)) {
					t.Errorf("removal row %q, want reason %s", e.Detail, tt.removed)
				}
			}
			if f.room(t, f.ops) == room || f.lk.has(room) {
				t.Error("the room was not rotated by the pass")
			}
			f.requireRotations(t, "the loss", tt.rotated)
		})
	}
	t.Run("a session nobody issued", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t)
		f.grantVoice(t, vListen, vTalk)
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000})
		f.at(200)
		f.pass(t)
		if got := f.removedRows(t); f.lk.in(room, f.identity("robo")) || len(got) != 1 || !strings.Contains(got[0], voiceReasonNoSession) {
			t.Errorf("removed %q", got)
		}
		f.requireRotations(t, "no holder to rotate for")
	})
	t.Run("the stop closed", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.srv.agentVoice = false
		f.at(200)
		f.pass(t)
		if f.lk.in(room, f.identity("robo")) {
			t.Error("an agent stayed in voice on a server that lets none in")
		}
	})
}

// TestHalfALoss: an agent that loses one of the two halves loses its room,
// once, whichever of its connections had the half; one that never used it
// keeps the room, and so does one that is given a half. After a restart,
// with nothing remembered, what LiveKit lists is enough.
func TestHalfALoss(t *testing.T) {
	agent := func(f *presenceFixture) fakeParticipant {
		return fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000}
	}
	for _, tt := range []struct {
		name string
		had  []schema.ChannelPermission
		left []schema.ChannelPermission
		// lists is what LiveKit lists of the agent; nil is its own
		// connection with what it had.
		lists   func(f *presenceFixture) []fakeParticipant
		restart bool
		want    []string
	}{
		{name: "talk", had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vListen}, want: []string{"agent_manifest"}},
		{name: "listen", had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vTalk}, want: []string{"agent_manifest"}},
		{name: "talk, after a restart", restart: true, had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vListen}, want: []string{"agent_manifest"}},
		{name: "listen, after a restart, held by a viewer", restart: true, had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vTalk},
			lists: func(f *presenceFixture) []fakeParticipant {
				own := agent(f)
				own.noSubscribe = true
				return []fakeParticipant{own, {identity: f.viewID("robo"), joinedMs: 3_100, listenOnly: true}}
			}, want: []string{"agent_manifest"}},
		{name: "listen, after a restart, held by a companion", restart: true, had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vTalk},
			lists: func(f *presenceFixture) []fakeParticipant {
				own := agent(f)
				own.noSubscribe = true
				return []fakeParticipant{own, {identity: f.screenID("robo"), joinedMs: 3_100, listenOnly: true}}
			}, want: []string{"agent_manifest"}},
		{name: "talk, not connected any more", had: []schema.ChannelPermission{vListen, vTalk}, left: []schema.ChannelPermission{vListen},
			lists: func(*presenceFixture) []fakeParticipant { return nil }, want: []string{"agent_manifest"}},
		{name: "a half gained", had: []schema.ChannelPermission{vListen}, left: []schema.ChannelPermission{vListen, vTalk}},
		{name: "nothing", had: []schema.ChannelPermission{vTalk}, left: []schema.ChannelPermission{vTalk}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, tt.had...)
			if tt.lists != nil {
				f.lk.setRoom(room, append([]fakeParticipant{mustParticipant(t, f, room, "ann")}, tt.lists(f)...)...)
			}
			f.at(200)
			f.pass(t)
			f.requireRotations(t, "before")
			if tt.restart {
				f.restart()
			}
			f.grantVoice(t, tt.left...) // underneath the routes
			f.at(200_000)
			f.sweep(t) // finds the room in LiveKit, and who holds it
			f.at(200_500)
			f.pass(t)
			f.requireRotations(t, "the loss", tt.want...)
			if (f.room(t, f.ops) == room) != (tt.want == nil) {
				t.Error("the room is not the one it should be")
			}
			if tt.want == nil {
				return
			}
			// It comes back with what it has, and stays.
			g := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]
			f.lk.setRoom(g.Room, fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000,
				listenOnly: !g.CanPublish, noSubscribe: !slices.Contains(tt.left, vListen)})
			f.at(400_000)
			f.pass(t)
			f.requireRotations(t, "the agent is back", tt.want...)
			if !f.lk.in(g.Room, f.identity("robo")) {
				t.Error("the agent was put out of the new room")
			}
		})
	}
	// A pass's permission write gives an agent what its grant is then, which
	// is more than its token said: that half can be lost as well.
	t.Run("a half given by a permission write", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen)
		f.grantVoice(t, vListen, vTalk)
		stored, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := f.srv.voice.roomNamed(stored.RoomName)
		if _, err := f.srv.voice.setPublishPermission(context.Background(), r, f.ids["robo"], voiceRolePerson, publishInput{canPublish: true}); err != nil {
			t.Fatal(err)
		}
		f.grantVoice(t, vListen)
		f.sweep(t)
		f.requireRotations(t, "the loss", "agent_manifest")
	})
}

// TestNoRotationLoop: what LiveKit answers late, wrongly or not at all never
// rotates a room twice for one loss.
func TestNoRotationLoop(t *testing.T) {
	look := func(f *presenceFixture, times int) {
		for range times {
			f.clock.Advance(testPassGap)
			f.srv.voice.runPass(context.Background())
			f.clock.Advance(voiceSweepInterval)
			f.srv.voice.runSweep(context.Background())
		}
	}
	t.Run("LiveKit is down", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		f.lk.setListStatus(http.StatusServiceUnavailable)
		f.lk.setDeleteStatus(http.StatusServiceUnavailable)
		f.lk.setRemoveStatus(http.StatusServiceUnavailable)
		f.grantVoice(t)
		look(f, 5)
		if got := f.rotations(t); !slices.Equal(got, []string{"agent_manifest"}) {
			t.Fatalf("rotations %q while LiveKit is down", got)
		}
		f.lk.setListStatus(0)
		f.lk.setDeleteStatus(0)
		f.lk.setRemoveStatus(0)
		look(f, 3)
		if f.lk.has(room) {
			t.Error("the old room was not deleted once LiveKit was back")
		}
		f.requireRotations(t, "LiveKit is back", "agent_manifest")
	})
	t.Run("the agent is still listed in the old room", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		f.lk.setKeepAfterRemove(true)
		f.lk.setDeleteStatus(http.StatusInternalServerError)
		f.grantVoice(t, vListen)
		f.srv.agentVoiceMoved(context.Background())
		next := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Room
		f.lk.setRoom(next, fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000, listenOnly: true})
		look(f, 5)
		if !f.lk.in(room, f.identity("robo")) {
			t.Fatal("the fixture's old room is gone")
		}
		if got := f.room(t, f.ops); got != next {
			t.Error("the room was rotated again")
		}
		f.requireRotations(t, "the old room is listed", "agent_manifest")
	})
	t.Run("a pass that began before the loss", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		hold := make(chan struct{})
		f.lk.setHoldList(hold)
		var wg sync.WaitGroup
		wg.Go(func() { f.srv.voice.runPass(context.Background()) })
		<-f.lk.entered
		f.grantVoice(t, vListen)
		f.srv.agentVoiceMoved(context.Background())
		f.lk.setHoldList(nil)
		close(hold)
		wg.Wait()
		f.requireRotations(t, "its list is of the old room", "agent_manifest")
	})
	t.Run("LiveKit lists more than was given in the new room", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		f.grantVoice(t, vListen)
		f.srv.agentVoiceMoved(context.Background())
		for range 4 {
			next := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Room
			// Never signed: a list that is wrong, over and over.
			f.lk.setRoom(next, mustParticipantOrNew(f, next, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000})
			look(f, 1)
			if f.lk.in(next, f.identity("robo")) {
				t.Error("the agent was left in the room")
			}
			if !f.lk.in(next, f.identity("ann")) {
				t.Error("a person lost the room")
			}
		}
		f.requireRotations(t, "the list was wrong four times", "agent_manifest")
	})
	t.Run("two agents at once", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.addAgent(t, "robo2", vListen, vTalk)
		decodeSession(t, f.session(t, "robo2", "ops"))
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"), fakeParticipant{identity: f.identity("robo2"), joinedMs: 3_500})
		f.at(200)
		f.pass(t)
		var wg sync.WaitGroup
		for _, who := range []string{"robo", "robo2"} {
			wg.Go(func() {
				body, err := json.Marshal(f.voiceManifest())
				if err != nil {
					t.Error(err)
				}
				f.callREST(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.ids[who]), f.rootTok, string(body))
			})
		}
		wg.Go(func() { f.srv.voice.runPass(context.Background()) })
		wg.Go(func() { f.srv.voice.runSweep(context.Background()) })
		wg.Wait()
		f.requireRotations(t, "both", "agent_manifest")
	})
	t.Run("a loss during a rotation", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.addAgent(t, "robo2", vListen, vTalk)
		decodeSession(t, f.session(t, "robo2", "ops"))
		f.at(200)
		f.pass(t)
		var once sync.Once
		f.lk.config(func(l *scriptedLiveKit) {
			l.onDelete = func(name string) {
				if name != room {
					return
				}
				once.Do(func() {
					// Still in the old room only: that room is gone.
					legacyExec(t, f.srv, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.ids["robo2"])
					f.srv.agentVoiceMoved(context.Background())
				})
			}
		})
		f.grantVoice(t)
		f.srv.agentVoiceMoved(context.Background())
		f.requireRotations(t, "the other was in the old room", "agent_manifest")

		// And one who is already in the next room: that one goes, once.
		legacyExec(t, f.srv, "UPDATE principals SET voice_allowed = 1 WHERE id = ?", f.ids["robo2"])
		f.grantVoice(t, vListen)
		room = decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Room
		once = sync.Once{}
		f.lk.config(func(l *scriptedLiveKit) {
			l.onDelete = func(string) {
				once.Do(func() {
					decodeSession(t, f.session(t, "robo2", "ops"))
					legacyExec(t, f.srv, "UPDATE principals SET voice_allowed = 0 WHERE id = ?", f.ids["robo2"])
					f.srv.agentVoiceMoved(context.Background())
				})
			}
		})
		f.grantVoice(t)
		f.srv.agentVoiceMoved(context.Background())
		f.requireRotations(t, "the other was in the new room", "agent_manifest", "agent_manifest", "agent_brake")
	})
	t.Run("the store cannot be read", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		real := f.srv.voice.invalid
		f.srv.voice.invalid = func(context.Context, time.Time) ([]store.VoiceViolation, error) {
			return nil, fmt.Errorf("the disk is away")
		}
		f.grantVoice(t)
		look(f, 3)
		f.requireRotations(t, "nothing could be decided")
		f.srv.voice.invalid = real
		f.sweep(t)
		f.requireRotations(t, "the store is back", "agent_manifest")
	})
}

// unreadable makes robo's manifest a row that cannot be read, and returns what
// mends it.
func (f *presenceFixture) unreadable(t *testing.T) (mend func()) {
	t.Helper()
	legacyExec(t, f.srv, "UPDATE agent_manifests SET created_at = 'x' || created_at WHERE principal_id = ?", f.ids["robo"])
	return func() {
		legacyExec(t, f.srv, "UPDATE agent_manifests SET created_at = CAST(substr(created_at, 2) AS INTEGER) WHERE principal_id = ?", f.ids["robo"])
	}
}

// TestUnreadableAgentHidesNobody: an agent whose row cannot be read keeps its
// own room as it is, and does not keep a removed member of another channel in
// theirs, whether the hook or the sweep looks and also when the look ends at
// its time limit. The sweep comes back soon, and judges the agent once it can.
func TestUnreadableAgentHidesNobody(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		look func(t *testing.T, f *presenceFixture)
		// late: the old room is left in LiveKit to the next sweep.
		late bool
	}{
		{name: "the hook", look: func(t *testing.T, f *presenceFixture) {
			f.must(t, "DELETE", fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["ann"]), nil)
		}},
		{name: "the sweep", look: func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops2.ID, f.ids["ann"]); err != nil {
				t.Fatal(err)
			}
			f.sweep(t)
		}},
		{name: "a caller whose time ran out during the check", late: true, look: func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops2.ID, f.ids["ann"]); err != nil {
				t.Fatal(err)
			}
			over, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
			defer cancel()
			real := f.srv.voice.invalid
			f.srv.voice.invalid = func(ctx context.Context, at time.Time) ([]store.VoiceViolation, error) {
				return real(context.WithoutCancel(ctx), at) // it ran out after this much was read
			}
			defer func() { f.srv.voice.invalid = real }()
			if _, err := f.srv.voice.rotateInvalid(over); err == nil {
				t.Error("the agent that could not be judged is not reported")
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			theirs := decodeSession(t, f.session(t, "ann", "ops2")).Rooms[0].Room
			f.lk.setRoom(theirs, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
			f.at(200)
			f.pass(t)
			mend := f.unreadable(t)
			start := f.clock.Now()
			tt.look(t, f)
			if got := f.rotations(t); !slices.Equal(got, []string{"member_removed"}) {
				t.Errorf("rotations %q, want the removed member's alone", got)
			}
			if f.room(t, f.ops2) == theirs || f.lk.has(theirs) != tt.late {
				t.Errorf("the removed member's room: rotated %v, still in LiveKit %v", f.room(t, f.ops2) != theirs, f.lk.has(theirs))
			}
			if f.room(t, f.ops) != room || !f.lk.in(room, f.identity("ann2")) {
				t.Error("the room of the agent that could not be judged was touched")
			}
			f.srv.voice.mu.Lock()
			next := f.srv.voice.nextSweep
			f.srv.voice.mu.Unlock()
			if want := start.Add(voiceSweepRetry); next.After(want) {
				t.Errorf("the next sweep is %v away, want %v", next.Sub(start), voiceSweepRetry)
			}

			// It lost voice meanwhile, and can be read again.
			mend()
			f.grantVoice(t)
			f.clock.Advance(voiceSweepRetry)
			f.sweep(t)
			if f.lk.has(theirs) {
				t.Error("the removed member's old room is still in LiveKit after the next sweep")
			}
			f.requireRotations(t, "the agent can be judged", "member_removed", "agent_manifest")
		})
	}
	t.Run("a caller that was cancelled", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["ann"]); err != nil {
			t.Fatal(err)
		}
		real := f.srv.voice.invalid
		f.srv.voice.invalid = func(ctx context.Context, at time.Time) ([]store.VoiceViolation, error) {
			return real(context.WithoutCancel(ctx), at)
		}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		if done, err := f.srv.voice.rotateInvalid(gone); err == nil || len(done) != 0 {
			t.Errorf("rotated %d rooms, %v; want nothing done at shutdown", len(done), err)
		}
	})
	t.Run("a camera in its room", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		mend := f.unreadable(t)
		if res := f.camera(t, "POST", "ann", "ops", ""); res.status/100 == 2 {
			t.Errorf("a camera was granted in a room whose holders could not be read: %d %s", res.status, res.body)
		}
		mend()
		if res := f.camera(t, "POST", "ann", "ops", ""); res.status != http.StatusOK {
			t.Errorf("a camera once they can be: %d %s", res.status, res.body)
		}
	})
}

// TestFailedHolderCheckWaitsInBackOff: while LiveKit is in back-off, a holder
// check that fails, for one agent or altogether, is tried again about once a
// second and not at every wake of the loop, and once the read works again the
// retry rotates a removed person's room, LiveKit or not.
func TestFailedHolderCheckWaitsInBackOff(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		// spoil makes the check fail; mend ends that.
		spoil func(t *testing.T, f *presenceFixture) (mend func())
		// blind: the failing check finds nobody else either.
		blind bool
	}{
		{name: "one unreadable agent", spoil: func(t *testing.T, f *presenceFixture) func() { return f.unreadable(t) }},
		{name: "nothing can be read", blind: true, spoil: func(_ *testing.T, f *presenceFixture) func() {
			real := f.srv.voice.invalid
			f.srv.voice.invalid = func(context.Context, time.Time) ([]store.VoiceViolation, error) {
				return nil, fmt.Errorf("the disk is away")
			}
			return func() { f.srv.voice.invalid = real }
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, vListen, vTalk)
			theirs := decodeSession(t, f.session(t, "ann", "ops2")).Rooms[0].Room
			p := f.srv.voice
			f.at(200)
			f.pass(t)
			mend := tt.spoil(t, f)
			checks := 0
			failing := p.invalid
			p.invalid = func(ctx context.Context, at time.Time) ([]store.VoiceViolation, error) {
				checks++
				return failing(ctx, at)
			}
			// run is the loop for d of the fixture's clock: a tick at once for
			// a wake, and else after the delay it would have waited.
			run := func(d time.Duration) {
				t.Helper()
				for end := f.clock.Now().Add(d); f.clock.Now().Before(end); {
					select {
					case <-p.wakeLoop:
					default:
						f.clock.Advance(min(p.nextDelay(), end.Sub(f.clock.Now())))
					}
					p.tick(ctx)
					if checks > 100 {
						t.Fatal("over 100 holder checks: the loop does not wait between them")
					}
				}
			}
			f.lk.setListStatus(http.StatusServiceUnavailable)
			f.clock.Advance(voiceSweepInterval)
			run(5 * time.Second)
			if checks < 2 || checks > 7 {
				t.Errorf("%d holder checks in 5 s, want about one a second at most", checks)
			}

			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops2.ID, f.ids["ann"]); err != nil {
				t.Fatal(err)
			}
			if tt.blind {
				run(5 * time.Second)
				if f.room(t, f.ops2) != theirs {
					t.Error("rotated although nothing could be read")
				}
			}
			p.invalid = func(ctx context.Context, at time.Time) ([]store.VoiceViolation, error) {
				return f.srv.invalidVoiceRooms(ctx, at)
			}
			mend()
			// LiveKit is still down, so its back-off has the last word on when.
			run(voiceBackoffMax + voiceSweepRetry)
			if f.room(t, f.ops2) == theirs {
				t.Error("the retry did not rotate the removed person's room")
			}
			if got := f.rotations(t); !slices.Equal(got, []string{"member_removed"}) {
				t.Errorf("rotations %q, want one", got)
			}
		})
	}
}

func mustParticipantOrNew(f *presenceFixture, room, who string) fakeParticipant {
	if p, ok := f.lk.participant(room, f.identity(who)); ok {
		return p
	}
	return fakeParticipant{identity: f.identity(who), joinedMs: 1_000, published: true, muted: true}
}

// addAgent adds an agent to ops with perms there, and its credential.
func (f *presenceFixture) addAgent(t *testing.T, name string, perms ...schema.ChannelPermission) {
	t.Helper()
	ctx := context.Background()
	p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalAgent, name)
	if err != nil {
		t.Fatal(err)
	}
	ensureTestSponsor(t, f.srv, p.ID)
	_, tok, err := f.srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops.ID, p.ID, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", p.ID, f.voiceManifest(perms...)); err != nil {
		t.Fatal(err)
	}
	f.ids[name], f.tokens[name] = p.ID, tok
}

// TestPeopleNoticeNothing is the other half of the issue: a room of people is
// asked of LiveKit exactly what it was before agents were judged, request by
// request, whether the stop is open or not, and a person who loses voice is
// put out and rotates nothing, also with an agent in the room.
func TestPeopleNoticeNothing(t *testing.T) {
	// What the code asked before agents were judged (#3242), by this same test.
	want := []string{
		"ListParticipants", "ListParticipants", "ListRooms",
		"RemoveParticipant ann2", "RemoveParticipant ann2.screen", "RemoveParticipant ann2.view", "ListParticipants",
		"ListParticipants", "RemoveParticipant ann", "ListRooms",
	}
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop open %v", open), func(t *testing.T) {
			f, room := newCameraFixture(t)
			f.srv.agentVoice = open
			from := len(f.lk.calls())
			f.at(500)
			f.pass(t)
			f.at(1000)
			f.pass(t)
			f.sweep(t)
			f.putVoice(t, f.ids["ann2"], false) // by the route
			f.at(1500)
			f.pass(t)
			f.brake(t, "ann") // and underneath it
			f.at(2000)
			f.pass(t)
			f.clock.Advance(voiceSweepInterval)
			f.sweep(t)
			names := map[string]string{}
			for name := range f.ids {
				names[f.identity(name)] = name
			}
			var got []string
			for _, c := range f.lk.calls()[from:] {
				who := ""
				if c.identity != "" {
					base, suffix, dotted := strings.Cut(c.identity, ".")
					who = " " + names[base]
					if dotted {
						who += "." + suffix
					}
				}
				got = append(got, c.method+who)
			}
			if !slices.Equal(got, want) {
				t.Errorf("asked of LiveKit:\n got %q\nwant %q", got, want)
			}
			if f.room(t, f.ops) != room || len(f.rotations(t)) != 0 {
				t.Error("a person's loss of voice rotated the room")
			}
		})
	}
	t.Run("with an agent in the room", func(t *testing.T) {
		f, room := withMaker(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		f.putVoice(t, f.ids["ann"], false)
		f.brake(t, "ann2")
		f.at(700)
		f.pass(t)
		if got := f.who(t, f.ops); got != "robo" {
			t.Errorf("in voice: %s, want the agent alone", got)
		}
		f.requireRotations(t, "two people lost voice")
		if f.room(t, f.ops) != room {
			t.Error("the room is another")
		}
	})
}

// TestAgentKeepsWhatItHolds: the hooks and the passes that ask about a share,
// a camera or voice ask an agent's own rule, so a change to something else
// ends nothing of an agent's, and one that takes a right from members takes
// it from the agent, whose room is then rotated (issue #3573;
// TestAgentLosesShareOrCamera has the rest).
func TestAgentKeepsWhatItHolds(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.at(200)
	f.pass(t)
	if res := f.claimShare(t, "robo", "ops"); res.status != http.StatusOK {
		t.Fatalf("share: %d %s", res.status, res.body)
	}
	if res := f.camera(t, "POST", "robo", "ops", ""); res.status != http.StatusOK {
		t.Fatalf("camera: %d %s", res.status, res.body)
	}
	f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.screen, p.camera = true, true })
	held := func(when string, share, camera bool) {
		t.Helper()
		f.clock.Advance(testPassGap)
		f.pass(t)
		p, in := f.lk.participant(room, f.identity("robo"))
		if !in || p.shareGranted != share || p.cameraGranted != camera {
			t.Errorf("%s: in the room %v, share %v, camera %v; want share %v and camera %v", when, in, p.shareGranted, p.cameraGranted, share, camera)
		}
	}
	held("nothing changed", true, true)
	f.srv.voiceWithheld(context.Background()) // as after any cell of use_voice
	f.srv.endWithheldShares(context.Background())
	f.srv.endWithheldCameras(context.Background())
	f.srv.endShareIfWithheld(context.Background(), f.ids["robo"])
	f.srv.endCameraIfWithheld(context.Background(), f.ids["robo"])
	held("the hooks asked", true, true)
	f.requireRotations(t, "nothing lost")
	f.must(t, "PUT", "/v1/permissions", f.cellsOff(t, schema.PermUseCamera))
	if f.lk.has(room) {
		t.Error("the agent's room outlived its right to a camera")
	}
	f.requireRotations(t, "no cameras for members", "agent_brake")
}

// TestAgentWatchersClose: an agent's presence and occupancy sockets end with
// its voice, at the hook, and a person's do not.
func TestAgentWatchersClose(t *testing.T) {
	for _, configured := range []bool{true, false} {
		t.Run(fmt.Sprintf("LiveKit configured %v", configured), func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, vListen, vTalk)
			req := f.voiceManifest(vListen, vTalk)
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.ops2.ID, Permissions: []schema.ChannelPermission{vListen}})
			f.putManifest(t, req)
			if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, f.ids["robo"], 0); err != nil {
				t.Fatal(err)
			}
			if !configured {
				f.srv.lk = nil
			}
			p := f.srv.voice
			sub := func(who string, ch store.Channel) *voiceSub { return p.subscribe(ch.ID, f.ids[who], f.credID(t, who)) }
			ann, ops, ops2 := sub("ann", f.ops), sub("robo", f.ops), sub("robo", f.ops2)
			occ := p.subscribeOccupancy(f.ids["robo"], f.credID(t, "robo"))
			occ.setChannels([]int64{f.ops.ID, f.ops2.ID}, occ.generation())
			state := func(when string, wantOps, wantOps2 bool, channels ...int64) {
				t.Helper()
				p.mu.Lock()
				defer p.mu.Unlock()
				if ann.gone || ops.gone == wantOps || ops2.gone == wantOps2 || occ.gone != (len(channels) == 0) {
					t.Errorf("%s: closed: ann %v, ops %v, ops2 %v, occupancy %v", when, ann.gone, ops.gone, ops2.gone, occ.gone)
				}
				if len(channels) != 0 && !slices.Equal(occ.channels, channels) {
					t.Errorf("%s: occupancy of %v, want %v", when, occ.channels, channels)
				}
			}
			f.srv.agentVoiceMoved(context.Background())
			state("nothing lost", true, true, f.ops.ID, f.ops2.ID)
			req.Channels = req.Channels[1:]
			f.must(t, "PUT", fmt.Sprintf("/v1/principals/%d/manifest", f.ids["robo"]), req)
			state("one channel lost", false, true, f.ops2.ID)
			f.putVoice(t, f.ids["robo"], false)
			state("all lost", false, false)
		})
	}
}

// TestWhoAmIVoiceOfAnAgent: voice_allowed says for an agent what the voice
// routes would answer it, with the credential it asks with.
func TestWhoAmIVoiceOfAnAgent(t *testing.T) {
	for _, tt := range []struct {
		name   string
		perms  []schema.ChannelPermission
		change func(t *testing.T, f *presenceFixture)
		want   bool
	}{
		{name: "both halves", perms: []schema.ChannelPermission{vListen, vTalk}, want: true},
		{name: "one half", perms: []schema.ChannelPermission{vTalk}, want: true},
		{name: "no grant"},
		{name: "the stop closed", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(_ *testing.T, f *presenceFixture) { f.srv.agentVoice = false }},
		{name: "its switch off", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) { f.brake(t, "robo") }},
		{name: "members have no voice", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			f.setCells(t, allMedia, schema.PermissionRoleMember)
		}},
		{name: "its maker is not in the channel", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) { f.madeBy(t, f.ids["bob"], 0) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, tt.perms...)
			if tt.change != nil {
				tt.change(t, f)
			}
			res := f.callREST(t, "GET", "/v1/whoami", f.tokens["robo"], "")
			var who schema.WhoAmIResponseV1
			if err := json.Unmarshal([]byte(res.body), &who); err != nil || res.status != http.StatusOK {
				t.Fatalf("%d %s", res.status, res.body)
			}
			if who.VoiceAllowed == nil || *who.VoiceAllowed != tt.want {
				t.Errorf("voice_allowed = %v, want %v", who.VoiceAllowed, tt.want)
			}
			if route := f.session(t, "robo", "ops").status == http.StatusOK; route != tt.want {
				t.Errorf("the session route admits the agent: %v, want %v", route, tt.want)
			}
		})
	}
}

// TestAgentGiven is the memory of what agents were given.
func TestAgentGiven(t *testing.T) {
	listen, talk := store.VoiceGiven{Listen: true}, store.VoiceGiven{Talk: true}
	both := store.VoiceGiven{Listen: true, Talk: true}
	var g agentGiven
	is := func(want map[store.VoiceHold]store.VoiceGiven) {
		t.Helper()
		if got := g.all(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("remembered %v, want %v", got, want)
		}
	}
	if !g.listed(5, 1, 7, listen) {
		t.Error("a list was refused of a room whose beginning nobody saw")
	}
	g.add(5, 1, 7, talk)
	g.add(3, 2, 7, talk)
	is(map[store.VoiceHold]store.VoiceGiven{{RoomID: 5, PrincipalID: 7}: both, {RoomID: 3, PrincipalID: 7}: talk})
	g.add(6, 1, 7, listen) // a session in the next room, before the rotation says so
	g.begin(store.VoiceRoom{ID: 6, ChannelID: 1})
	g.add(5, 1, 7, both) // the old room, late
	if !g.listed(5, 1, 7, both) {
		t.Error("a late list of an old room is not a wrong one")
	}
	is(map[store.VoiceHold]store.VoiceGiven{{RoomID: 6, PrincipalID: 7}: listen, {RoomID: 3, PrincipalID: 7}: talk})
	source := store.VoiceGiven{Listen: true, Share: true}
	if g.listed(6, 1, 7, source) || g.listed(6, 1, 7, store.VoiceGiven{Camera: true}) {
		t.Error("a source that was never given in a room seen from its beginning was believed")
	}
	if got := g.of(6, 1, 7); got != listen || g.of(5, 1, 7) != (store.VoiceGiven{}) || g.of(6, 1, 9) != (store.VoiceGiven{}) {
		t.Errorf("of the present room %+v, of the one before %+v", got, g.of(5, 1, 7))
	}
	if g.listed(6, 1, 7, both) || g.listed(6, 1, 8, listen) {
		t.Error("a half that was never given in a room seen from its beginning was believed")
	}
	if !g.listed(6, 1, 7, listen) {
		t.Error("what was given was not believed")
	}
	is(map[store.VoiceHold]store.VoiceGiven{{RoomID: 6, PrincipalID: 7}: listen, {RoomID: 3, PrincipalID: 7}: talk})
}

// TestAudienceWithinTwice: a token is cut by what the caller held when the
// request began and by what it holds when it is signed, so no half can appear
// in between that nobody noted.
func TestAudienceWithinTwice(t *testing.T) {
	whole := voiceAudience{canPublish: true, label: "channel:publish"}
	listen, talk, both := voiceTerms{listen: true}, voiceTerms{talk: true}, voiceTerms{listen: true, talk: true}
	for _, tt := range []struct {
		first, second voiceTerms
		want          store.VoiceGiven
		label         string
	}{
		{both, both, store.VoiceGiven{Listen: true, Talk: true}, "channel:publish"},
		{both, talk, store.VoiceGiven{Talk: true}, "channel:talk_only"},
		{listen, both, store.VoiceGiven{Listen: true}, "channel:listen"},
		{talk, both, store.VoiceGiven{Talk: true}, "channel:talk_only"},
		{talk, listen, store.VoiceGiven{}, ""},
		{listen, talk, store.VoiceGiven{}, ""},
	} {
		a, err := whole.within(tt.first)
		if err != nil {
			t.Fatal(err)
		}
		a, err = a.within(tt.second)
		if (err != nil) != (tt.label == "") || (err == nil && (a.gives() != tt.want || a.label != tt.label)) {
			t.Errorf("%+v then %+v: %+v %q, %v; want %+v %q", tt.first, tt.second, a.gives(), a.label, err, tt.want, tt.label)
		}
	}
	screen := voiceAudience{companion: &livekit.CompanionJoin{PublishScreen: true}}
	if got := screen.gives(); got != (store.VoiceGiven{Talk: true, Share: true}) {
		t.Errorf("a companion that only publishes gives %+v", got)
	}
}
