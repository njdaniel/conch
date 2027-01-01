package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #3249 (Permissions V2 B4): an agent in a temporary room, by the
// lobby's grants, over REST, MCP and the scripted LiveKit. Both stops
// (agentVoiceReady, temporaryRoomCreationReady) are opened here as in the
// tests of each; TestAgentVoiceIsStopped and TestNoRoomBeforeItCanBeClosed
// hold them for a real server.

// agentRoomFixture is a closeFixture with robo in the lobby ops2 and granted
// both halves of voice there, and oper, an operator in the lobby, who made
// robo's credential and is not its sponsor.
type agentRoomFixture struct{ *closeFixture }

func newAgentRoomFixture(t *testing.T) *agentRoomFixture {
	t.Helper()
	f := &agentRoomFixture{newCloseFixture(t)}
	f.admitAgents()
	f.srv.now = f.clock.Now
	f.addPerson(t, "oper", true)
	for _, who := range []string{"oper", "robo"} {
		if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, f.ids[who], 0); err != nil {
			t.Fatal(err)
		}
	}
	f.grantIn(t, f.ops2.ID, vListen, vTalk)
	f.madeBy(t, f.ids["oper"], 0)
	return f
}

// grantIn gives robo voice.join and perms on one channel, and no other voice.
func (f *agentRoomFixture) grantIn(t *testing.T, channelID int64, perms ...schema.ChannelPermission) {
	t.Helper()
	req := f.voiceManifest(perms...)
	req.Channels[0].ChannelID = channelID
	f.putManifest(t, req)
}

// plant writes a grant of robo's on ch, a room, past every check: the stored
// manifest names it where it named ops.
func (f *agentRoomFixture) plant(t *testing.T, ch store.Channel, caps []schema.Capability, perms ...schema.ChannelPermission) {
	t.Helper()
	req := f.voiceManifest()
	req.Capabilities = append(req.Capabilities, caps...)
	req.Channels[0].Permissions = perms
	f.putManifest(t, req)
	legacyExec(t, f.srv, "UPDATE agent_manifests SET channels = replace(channels, ?, ?) WHERE principal_id = ?",
		fmt.Sprintf(`"channel_id":%d`, f.ops.ID), fmt.Sprintf(`"channel_id":%d`, ch.ID), f.ids["robo"])
	m, err := f.srv.store.AgentManifestByPrincipal(context.Background(), f.ids["robo"])
	if err != nil || !m.AllowsChannel(ch.ID, perms[0]) {
		t.Fatalf("the manifest does not name the room: %+v, %v", m, err)
	}
}

func (f *agentRoomFixture) join(t *testing.T, id int64) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodPost, joinRoomPath(id), f.tokens["robo"], "")
}

func (f *agentRoomFixture) mustJoin(t *testing.T, ch store.Channel) {
	t.Helper()
	if res := f.join(t, ch.ID); res.status != http.StatusOK && res.status != http.StatusCreated {
		t.Fatalf("robo's join = %d %s", res.status, res.body)
	}
}

// inside reports whether robo is in ch.
func (f *agentRoomFixture) inside(t *testing.T, ch store.Channel) bool {
	t.Helper()
	in, err := f.srv.store.IsChannelMember(context.Background(), ch.ID, f.ids["robo"])
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// denials is the detail of each refusal of robo in the trail.
func (f *agentRoomFixture) denials(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, e := range f.audits(t, "access_denied") {
		if e.Actor == f.actor("robo") {
			out = append(out, e.Detail)
		}
	}
	return out
}

// TestAgentJoinsARoomRoute: every answer of the join route to an agent. What
// gives it no voice by the lobby is the answer and the audit row of no room at
// all; only an agent with voice there is told more.
func TestAgentJoinsARoomRoute(t *testing.T) {
	const none = "capability=voice.join target=none reason=agents_no_voice"
	for _, tt := range []struct {
		name   string
		setup  func(t *testing.T, f *agentRoomFixture, room store.Channel)
		status int
		code   string // "" for the 404 of no room
	}{
		{"by the lobby's grants", nil, 201, "ok"},
		{"in it already", func(t *testing.T, f *agentRoomFixture, room store.Channel) { f.mustJoin(t, room) }, 200, "ok"},
		{"no grant on the lobby", func(t *testing.T, f *agentRoomFixture, _ store.Channel) { f.grantIn(t, f.ops.ID, vListen, vTalk) }, 404, ""},
		{"a grant on the room itself", func(t *testing.T, f *agentRoomFixture, room store.Channel) { f.plant(t, room, nil, vListen, vTalk) }, 404, ""},
		{"not in the lobby", func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["robo"]), nil)
		}, 404, ""},
		{"a maker who is not in the lobby", func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["oper"]), nil)
		}, 404, ""},
		{"an invite-only room", func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodPut, putRoomPath(room.ID), map[string]any{"access": "invite_only"})
		}, 404, ""},
		{"a closed room", func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodDelete, putRoomPath(room.ID), nil)
		}, 404, ""},
		{"banned from the room", func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/bans/%d", room.Name, f.ids["robo"]), nil)
		}, 403, schema.ErrorCodeChannelNotJoinable},
		{"its switch off", func(t *testing.T, f *agentRoomFixture, _ store.Channel) { f.brake(t, "robo") }, 403, schema.ErrorCodePermissionDenied},
		{"a full room", func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			legacyExec(t, f.srv, "UPDATE channels SET capacity = 1 WHERE id = ?", room.ID)
		}, 409, schema.ErrorCodeRoomFull},
		{"no voice.join in the manifest", func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			req := f.voiceManifest()
			req.Capabilities = []schema.Capability{schema.CapabilityMessagesRead}
			f.putManifest(t, req)
		}, 403, "forbidden"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			room := f.start(t, "ann", "den")
			if tt.setup != nil {
				tt.setup(t, f, room)
			}
			before := len(f.denials(t))
			res := f.join(t, room.ID)
			if res.status != tt.status {
				t.Fatalf("join = %d %s, want %d", res.status, res.body, tt.status)
			}
			if in := f.inside(t, room); in != (tt.code == "ok") {
				t.Errorf("robo in the room: %v", in)
			}
			switch tt.code {
			case "ok":
				if rows := f.denials(t); len(rows) != before {
					t.Errorf("denials of a join let through: %q", rows[before:])
				}
			case "":
				if rows := f.denials(t)[before:]; !slices.Equal(rows, []string{none}) {
					t.Errorf("denials = %q, want %q", rows, none)
				}
				f.clock.Advance(2 * time.Hour) // past any coalescing
				before = len(f.denials(t))
				ghost := f.join(t, 987654)
				if ghost != res || errCode(t, res.body) != errChannelNotFound.Code {
					t.Errorf("the room = %+v, no room = %+v; want the same 404", res, ghost)
				}
				if rows := f.denials(t)[before:]; len(rows) != 1 || !strings.HasPrefix(rows[0], none) {
					t.Errorf("denials for no room = %q, want %q", rows, none)
				}
			default:
				if got := errCode(t, res.body); got != tt.code {
					t.Errorf("code = %s, want %s", got, tt.code)
				}
			}
		})
	}
}

// TestAgentRoomJoinIsStopped: while agents are not let into voice the route
// refuses one as it always has, before it reads the path or the body, whatever
// the lobby grants, and says nothing of the room.
func TestAgentRoomJoinIsStopped(t *testing.T) {
	f := newAgentRoomFixture(t)
	room := f.start(t, "ann", "den")
	f.srv.agentVoice = agentVoiceReady
	var answers []wireResult
	for _, path := range []string{joinRoomPath(room.ID), joinRoomPath(987654), "/v1/temporary-rooms/none/join"} {
		f.clock.Advance(2 * time.Hour)
		before := len(f.denials(t))
		answers = append(answers, f.callREST(t, http.MethodPost, path, f.tokens["robo"], "{"))
		if rows := f.denials(t)[before:]; len(rows) != 1 || !strings.HasPrefix(rows[0], "capability=n/a target=none reason=agents_use_mcp") {
			t.Errorf("%s: denials = %q", path, rows)
		}
	}
	for _, res := range answers {
		if res.status != http.StatusForbidden || errCode(t, res.body) != "forbidden" || !strings.Contains(res.body, "agents cannot join temporary rooms") || res != answers[0] {
			t.Errorf("join = %+v, want the 403 of every agent, and %+v", res, answers[0])
		}
	}
	if f.inside(t, room) {
		t.Error("robo is in the room")
	}
}

// TestAgentRoomJoinBudget: a join spends the manifest's budget of voice.join,
// for a room and for none alike.
func TestAgentRoomJoinBudget(t *testing.T) {
	f := newAgentRoomFixture(t)
	room := f.start(t, "ann", "den")
	req := f.voiceManifest(vListen)
	req.Channels[0].ChannelID = f.ops2.ID
	req.RateLimits = []schema.RateLimit{{Capability: schema.CapabilityVoiceJoin, Max: 2, WindowSeconds: 60}}
	f.putManifest(t, req)
	for i, want := range []int{404, 404, 429} {
		if res := f.join(t, 987654); res.status != want {
			t.Fatalf("join %d of no room = %d %s, want %d", i, res.status, res.body, want)
		}
	}
	if res := f.join(t, room.ID); res.status != http.StatusTooManyRequests || f.inside(t, room) {
		t.Errorf("a join past the budget = %d %s", res.status, res.body)
	}
	f.clock.Advance(time.Minute)
	f.mustJoin(t, room)
}

// TestWhoAddsAnAgentToARoom: only a holder of manage_channels, and only to an
// invite-only room; and what the agent then has is the lobby's grant.
func TestWhoAddsAnAgentToARoom(t *testing.T) {
	for _, access := range []string{"member_visible", "invite_only"} {
		for _, by := range []string{"ann", "oper"} {
			t.Run(access+"/"+by, func(t *testing.T) {
				f := newAgentRoomFixture(t)
				room := f.start(t, "ann", "den")
				if access == "invite_only" {
					f.must(t, http.MethodPut, putRoomPath(room.ID), map[string]any{"access": access})
				}
				body := ""
				if by == "oper" {
					body = `{"can_decide":false}`
				}
				res := f.callREST(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", room.Name, f.ids["robo"]), f.tokens[by], body)
				let := by == "oper" && access == "invite_only"
				if let != (res.status/100 == 2) || f.inside(t, room) != let {
					t.Fatalf("add = %d %s, want it let through: %v", res.status, res.body, let)
				}
				if !let {
					if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeTemporaryRoomNotAllowed {
						t.Errorf("add = %d %s", res.status, res.body)
					}
					return
				}
				if _, code := f.session(t, "robo", room); code != http.StatusOK {
					t.Errorf("a session with the lobby's grant = %d", code)
				}
				f.grantIn(t, f.ops.ID, vListen, vTalk)
				if _, code := f.session(t, "robo", room); code != http.StatusForbidden {
					t.Errorf("a session without the lobby's grant = %d, want 403", code)
				}
			})
		}
	}
}

// TestAgentInARoomIsMarkedAndAudited: in a room an agent is what it is in any
// channel: its token carries the marks and the two halves the lobby grants,
// presence lists it, the trail has its join and its leave on the room, and
// occupancy tells it of the room.
func TestAgentInARoomIsMarkedAndAudited(t *testing.T) {
	f := newAgentRoomFixture(t)
	f.grantIn(t, f.ops2.ID, vListen)
	den := f.start(t, "ann", "den")
	f.mustJoin(t, den)
	from := len(f.audit(t))
	granted := decodeSession(t, f.presenceFixture.session(t, "robo", den.Name)).Rooms[0]
	claims := decodeVoiceJWT(t, granted.Token, voiceTestSecret)
	marks := marksFor(f.ids["robo"], "robo")
	attrs, _ := claims["attributes"].(map[string]any)
	video, _ := claims["video"].(map[string]any)
	if claims["name"] != marks.name || attrs["conch.kind"] != "agent" || attrs["conch.principal"] != fmt.Sprint(f.ids["robo"]) {
		t.Errorf("the token has no marks: name %v, attributes %v", claims["name"], attrs)
	}
	if video["canPublish"] != false || video["canSubscribe"] != true {
		t.Errorf("the token's grant = %v, want the lobby's voice_listen alone", video)
	}
	f.lk.setRoom(granted.Room, fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000, listenOnly: true})
	f.look(t)
	if got := fmt.Sprint(f.who(t, den)); !strings.Contains(got, "robo") {
		t.Errorf("presence = %s, want robo", got)
	}
	if res, doc := f.getOccupancy(t, "robo"); res.status != http.StatusOK || !slices.ContainsFunc(doc.Channels, func(c schema.VoiceChannelOccupancy) bool { return c.ChannelID == den.ID && c.InVoice == 1 }) {
		t.Errorf("occupancy = %d %s, want the room with one in it", res.status, res.body)
	}
	f.lk.setRoom(granted.Room)
	f.look(t)
	got := f.stays(t, "robo", from)
	if len(got) != 2 || got[0] != joinedRow(3_000)+fmt.Sprintf(" issuer=%d", f.ids["oper"]) || !strings.HasPrefix(got[1], "left") {
		t.Errorf("rows = %q, want a join and a leave", got)
	}
	for _, e := range f.audit(t)[from:] {
		if (e.Action == store.AuditVoiceJoined || e.Action == store.AuditVoiceLeft) && e.Subject != fmt.Sprintf("channel:%d", den.ID) {
			t.Errorf("%s on %s, want the room", e.Action, e.Subject)
		}
	}
	f.requireNoSecrets(t)
}

// TestAgentLosesARoom: an agent in a room's voice loses it with what the lobby
// gave it, by the hook of the route that took it and, when no route did, by
// the next sweep. The room is rotated once and the agent gets no session.
func TestAgentLosesARoom(t *testing.T) {
	member := func(channel, who string) func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
		return func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/%s/members/%d", channel, f.ids[who]), nil)
		}
	}
	for _, tt := range []struct {
		name   string
		byPass bool // written underneath the server: the sweep finds it
		lose   func(t *testing.T, f *agentRoomFixture, room store.Channel)
		want   string
	}{
		{"out of the lobby", false, member("ops2", "robo"), store.VoiceRotateAgentManifest},
		{"out of the lobby, unseen", true, func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE channel_id = ? AND principal_id = ?", f.ops2.ID, f.ids["robo"])
		}, store.VoiceRotateAgentManifest},
		{"the lobby's grant", false, func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			req := f.voiceManifest()
			req.Channels[0].ChannelID = f.ops2.ID
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", f.ids["robo"]), req)
		}, store.VoiceRotateAgentManifest},
		{"the lobby's grant, unseen", true, func(t *testing.T, f *agentRoomFixture, _ store.Channel) { f.grantIn(t, f.ops2.ID) }, store.VoiceRotateAgentManifest},
		{"the maker out of the lobby", false, member("ops2", "oper"), store.VoiceRotateAgentIssuer},
		{"the maker out of the lobby, unseen", true, func(t *testing.T, f *agentRoomFixture, _ store.Channel) {
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE channel_id = ? AND principal_id = ?", f.ops2.ID, f.ids["oper"])
		}, store.VoiceRotateAgentIssuer},
		{"the maker banned from the room", false, func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/bans/%d", room.Name, f.ids["oper"]), nil)
		}, store.VoiceRotateAgentIssuer},
		{"the sponsor banned from the room", false, func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			// Somebody else than the maker, so that the sponsor is the reason.
			f.addPerson(t, "sponsor", true)
			if _, err := f.srv.store.AddChannelMember(context.Background(), "system", f.ops2.ID, f.ids["sponsor"], 0); err != nil {
				t.Fatal(err)
			}
			f.sponsoredBy(t, "sponsor")
			f.requireRotations(t, "under the new sponsor")
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/bans/%d", room.Name, f.ids["sponsor"]), nil)
		}, store.VoiceRotateAgentManifest},
		{"the room made invite-only", false, func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			if res := f.callREST(t, http.MethodPut, putRoomPath(room.ID), f.tokens["ann"], `{"access":"invite_only"}`); res.status != http.StatusOK {
				t.Fatalf("switch = %d %s", res.status, res.body)
			}
		}, store.VoiceRotateAgentManifest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			den := f.start(t, "ann", "den")
			f.mustJoin(t, den)
			room := f.connect(t, "robo", den)
			f.look(t)
			f.requireRotations(t, "in good standing")
			tt.lose(t, f, den)
			if tt.byPass {
				if got := f.rotations(t); len(got) != 0 {
					t.Fatalf("rotated before a sweep: %q", got)
				}
				f.sweep(t)
			}
			f.requireRotations(t, "after the loss", tt.want)
			if f.lk.in(room, f.identity("robo")) {
				t.Error("robo is still in the old room")
			}
			if _, code := f.session(t, "robo", den); code/100 == 2 {
				t.Errorf("robo got a new session: %d", code)
			}
		})
	}
}

// operJoins has oper join room, which is member-visible, as a member does.
func (f *agentRoomFixture) operJoins(t *testing.T, room store.Channel) {
	t.Helper()
	if res := f.callREST(t, http.MethodPost, joinRoomPath(room.ID), f.tokens["oper"], ""); res.status/100 != 2 {
		t.Fatalf("oper's join = %d %s", res.status, res.body)
	}
}

// inviteOnlyWithSponsor is a room of ann's that oper, robo's sponsor from here
// on, joined before it became invite-only, with robo added by oper.
func (f *agentRoomFixture) inviteOnlyWithSponsor(t *testing.T) store.Channel {
	t.Helper()
	f.sponsoredBy(t, "oper")
	f.madeBy(t, f.root.ID, 0) // so that oper counts as the sponsor alone
	den := f.start(t, "ann", "den")
	f.operJoins(t, den)
	f.invite(t, den)
	f.addRobo(t, den, "oper", http.StatusNoContent)
	return den
}

// TestSponsorOutOfARoomEndsItsAgentsVoice (issue #3247): an operator's agent is
// in an invite-only room's voice while the operator is in the room. When they
// leave it, or are taken out, the room is rotated once before the answer, with
// the agent talking and its camera claimed; the pass finds what no route did.
func TestSponsorOutOfARoomEndsItsAgentsVoice(t *testing.T) {
	for _, tt := range []struct {
		name   string
		unseen bool
		out    func(t *testing.T, f *agentRoomFixture, den store.Channel)
	}{
		{"leaves", false, func(t *testing.T, f *agentRoomFixture, den store.Channel) {
			if res := f.callREST(t, http.MethodPost, "/v1/channels/"+den.Name+"/leave", f.tokens["oper"], ""); res.status/100 != 2 {
				t.Fatalf("leave = %d %s", res.status, res.body)
			}
		}},
		// By the community's owner: a room's owner removes no operator.
		{"removed", false, func(t *testing.T, f *agentRoomFixture, den store.Channel) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/%s/members/%d", den.Name, f.ids["oper"]), nil)
		}},
		{"banned from the room", false, func(t *testing.T, f *agentRoomFixture, den store.Channel) {
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/bans/%d", den.Name, f.ids["oper"]), nil)
		}},
		{"unseen", true, func(t *testing.T, f *agentRoomFixture, den store.Channel) {
			legacyExec(t, f.srv, "DELETE FROM channel_members WHERE channel_id = ? AND principal_id = ?", den.ID, f.ids["oper"])
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			den := f.inviteOnlyWithSponsor(t)
			room := f.connect(t, "robo", den)
			f.look(t)
			accepted(t, "camera", f.camera(t, http.MethodPost, "robo", den.Name, ""))
			f.requireRotations(t, "with the sponsor in the room")
			tt.out(t, f, den)
			if tt.unseen {
				f.look(t)
			}
			if f.lk.has(room) || f.lk.in(room, f.identity("robo")) {
				t.Error("robo is still in the old room")
			}
			f.requireRotations(t, "after it", store.VoiceRotateAgentManifest)
			if _, code := f.session(t, "robo", den); code != http.StatusForbidden {
				t.Errorf("robo's next session = %d, want 403", code)
			}
		})
	}
}

// TestSponsorBringsNoAgentIntoARoomOnStanding (issue #3247): an operator who is
// in the lobby and not in ann's invite-only room gets no voice there for their
// own agent, neither by adding it nor by making the room member-visible. Once
// ann opened the room and the operator joined it, the agent has it.
func TestSponsorBringsNoAgentIntoARoomOnStanding(t *testing.T) {
	setup := func(t *testing.T) (*agentRoomFixture, store.Channel) {
		f := newAgentRoomFixture(t)
		f.sponsoredBy(t, "oper")
		f.listing(t, f.ops2.ID, vListen, vTalk)
		den := f.start(t, "ann", "den")
		f.invite(t, den)
		return f, den
	}
	t.Run("adds it", func(t *testing.T) {
		f, den := setup(t)
		f.addRobo(t, den, "oper", http.StatusNoContent)
		if _, code := f.session(t, "robo", den); code != http.StatusForbidden {
			t.Errorf("robo's session = %d, want 403", code)
		}
		if res := f.callREST(t, http.MethodPut, putRoomPath(den.ID), f.tokens["ann"], `{"access":"member_visible"}`); res.status != http.StatusOK {
			t.Fatalf("ann opens the room = %d %s", res.status, res.body)
		}
		f.operJoins(t, den)
		f.invite(t, den)
		if _, code := f.session(t, "robo", den); code != http.StatusOK {
			t.Errorf("robo's session with oper in the room = %d", code)
		}
	})
	t.Run("opens the room", func(t *testing.T) {
		f, den := setup(t)
		if res := f.callREST(t, http.MethodPut, putRoomPath(den.ID), f.tokens["oper"], `{"access":"member_visible"}`); res.status != http.StatusOK {
			t.Fatalf("switch = %d %s", res.status, res.body)
		}
		if res := f.callREST(t, http.MethodGet, "/v1/directory/channels", f.tokens["robo"], ""); res.status != http.StatusOK || strings.Contains(res.body, `"name":"den"`) {
			t.Errorf("robo's directory = %d %s, want it without the room", res.status, res.body)
		}
		if res := f.join(t, den.ID); res.status != http.StatusNotFound || f.inside(t, den) {
			t.Errorf("robo's join = %d %s, want 404", res.status, res.body)
		}
	})
}

// TestOnlyAgentsLeftInARoom: agents keep no room open, however often one asks
// for a session or joins (03 §6.4). A person who is on the way still does.
func TestOnlyAgentsLeftInARoom(t *testing.T) {
	for _, who := range []string{"robo", "ann"} {
		t.Run(who+" asks for sessions", func(t *testing.T) {
			f := newAgentRoomFixture(t)
			den := f.start(t, "ann", "den")
			f.mustJoin(t, den)
			room := f.connect(t, "ann", den)
			robo := fakeParticipant{identity: f.identity("robo"), joinedMs: 1_000}
			f.lk.setRoom(room, robo, fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000})
			f.after(time.Second)
			f.after(testGrace)
			if !f.open(t, den) {
				t.Fatal("a room with a person in it closed")
			}
			f.lk.setRoom(room, robo)
			f.after(time.Second) // seen without a person
			for range 4 {
				f.after(testGrace/4 - time.Second)
				if _, code := f.session(t, who, den); code != http.StatusOK {
					t.Fatalf("session = %d", code)
				}
				f.after(time.Second)
			}
			if who == "ann" {
				if !f.open(t, den) {
					t.Fatal("the room closed on a person who was on the way")
				}
				return
			}
			f.wantClosed(t, den, schema.TemporaryRoomCloseEmpty, room)
			f.requireRotations(t, "closed")
		})
	}
}

// TestAgentAsksWhileRoomsAreReconciled: at the first sweep after a start a room
// that LiveKit no longer has is closed, also when an agent asks for its voice
// meanwhile. A person who asks keeps it.
func TestAgentAsksWhileRoomsAreReconciled(t *testing.T) {
	for _, who := range []string{"robo", "ann"} {
		t.Run(who, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			// From before the start: the poller never heard of it.
			den, err := f.srv.store.CreateTemporaryRoom(context.Background(), f.ids["ann"], "ops2", schema.CreateTemporaryRoomRequestV1{Name: "den"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			f.mustJoin(t, den)
			stored, asked := f.p.storedRooms, false
			f.p.storedRooms = func(ctx context.Context) ([]store.VoiceRoom, error) {
				if !asked { // LiveKit's list is taken by now
					asked = true
					if _, code := f.session(t, who, den); code != http.StatusOK {
						t.Errorf("session = %d", code)
					}
				}
				return stored(ctx)
			}
			f.after(0)
			if who == "ann" {
				if !f.open(t, den) {
					t.Fatal("the room closed under a person who was joining")
				}
				return
			}
			f.wantClosed(t, den, schema.TemporaryRoomCloseReconciled)
		})
	}
}

// TestClosingARoomWithAnAgentInIt: a room that closes takes the agent's
// session with it in the same transaction, so the close needs no check of its
// own for an agent (agentVoiceHooks): no holder is left, nothing is rotated,
// and its token's room is gone from LiveKit.
func TestClosingARoomWithAnAgentInIt(t *testing.T) {
	f := newAgentRoomFixture(t)
	den := f.start(t, "ann", "den")
	f.mustJoin(t, den)
	conn, _, err := dialVoice(t, wsTestServer(t, f.srv), den.Name, f.tokens["robo"])
	if err != nil {
		t.Fatal(err)
	}
	readPresence(t, conn)
	room := f.connect(t, "robo", den)
	holders := func() (n int) {
		t.Helper()
		if err := openTestDB(t, f.srv).QueryRow("SELECT COUNT(*) FROM voice_room_holders WHERE principal_id = ?", f.ids["robo"]).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if holders() != 1 {
		t.Fatalf("%d holders before the close, want robo", holders())
	}
	if res := f.callREST(t, http.MethodDelete, putRoomPath(den.ID), f.tokens["ann"], ""); res.status/100 != 2 {
		t.Fatalf("end = %d %s", res.status, res.body)
	}
	if holders() != 0 {
		t.Error("robo still holds the closed room")
	}
	if ce := expectCloseError(t, conn); ce.Reason == "" {
		t.Error("robo's socket closed without a reason")
	}
	f.wantClosed(t, den, schema.TemporaryRoomCloseEnded, room)
	f.requireRotations(t, "closed")
	if _, code := f.session(t, "robo", den); code/100 == 2 {
		t.Errorf("robo got a session in a closed room: %d", code)
	}
}

// TestAgentToolsInARoom: the MCP tools that name a channel in the body do not
// pass the route table, and give a room the answer their REST route gives. To
// an agent outside, a room and no room are the same.
func TestAgentToolsInARoom(t *testing.T) {
	f := newAgentRoomFixture(t)
	den := f.start(t, "ann", "den")
	msg, err := f.srv.store.InsertMessage(context.Background(), den.ID, f.ids["ann"], "hello")
	if err != nil {
		t.Fatal(err)
	}
	caps := []schema.Capability{schema.CapabilityMessagesPost, schema.CapabilitySessionsManage, schema.CapabilityRunsManage, schema.CapabilityFilesUpload}
	all := []schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost, schema.ChannelPermissionAttach}
	f.plant(t, den, caps, all...)
	sess := mcpTool(t, f.srv, f.tokens["robo"], "register_session", map[string]any{"client": "adapter"})
	var session schema.SessionV1
	decodeMCP(t, sess.out, &session)

	refused, missing := schema.ErrorCodeTemporaryRoomNotAllowed, errChannelNotFound.Code
	picture := []map[string]any{attachment("shot.png", schema.MediaTypePNG, pngOfSize(64, 'a'))}
	tools := []struct {
		name, tool string
		args       map[string]any
		member     string // the answer to a member with a planted grant
	}{
		{"start_run", "start_run", map[string]any{"session_id": session.ID, "task": "t"}, missing},
		{"post_message with uploads", "post_message", map[string]any{"body": "x", "attachments": picture}, refused},
		{"post_message", "post_message", map[string]any{"body": "x"}, "ok"},
		{"read_channel", "read_channel", map[string]any{}, "ok"},
		{"read_reactions", "read_reactions", map[string]any{"message_ids": []int64{msg.ID}}, "ok"},
		{"list_reactors", "list_reactors", map[string]any{"message_id": msg.ID, "emoji": "👍"}, "ok"},
		{"set_reaction", "set_reaction", map[string]any{"message_id": msg.ID, "emoji": "👍"}, "ok"},
		{"remove_reaction", "remove_reaction", map[string]any{"message_id": msg.ID, "emoji": "👍"}, "ok"},
	}
	call := func(tool string, args map[string]any, channel string) string {
		t.Helper()
		args["channel"] = channel
		return mcpTool(t, f.srv, f.tokens["robo"], tool, args).code
	}
	for _, tt := range tools {
		if room, ghost := call(tt.tool, tt.args, den.Name), call(tt.tool, tt.args, "never-made"); room != missing || ghost != missing {
			t.Errorf("%s from outside = %s, and for no channel %s; want %s", tt.name, room, ghost, missing)
		}
	}
	f.must(t, http.MethodPut, putRoomPath(den.ID), map[string]any{"access": "invite_only"})
	f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", den.Name, f.ids["robo"]), map[string]any{"can_decide": false})
	for _, tt := range tools {
		if got := call(tt.tool, tt.args, den.Name); got != tt.member {
			t.Errorf("%s in the room = %s, want %s", tt.name, got, tt.member)
		}
	}
	// The same over REST, where a run and an upload have routes.
	if res := f.callREST(t, http.MethodPost, fmt.Sprintf("/v1/sessions/%d/runs", session.ID), f.tokens["robo"], fmt.Sprintf(`{"channel":%q,"task":"t"}`, den.Name)); res.status != http.StatusNotFound || errCode(t, res.body) != missing {
		t.Errorf("a run over REST = %d %s", res.status, res.body)
	}
	var runs, files int
	if err := openTestDB(t, f.srv).QueryRow("SELECT (SELECT COUNT(*) FROM runs), (SELECT COUNT(*) FROM files)").Scan(&runs, &files); err != nil || runs != 0 || files != 0 {
		t.Errorf("%d runs and %d files stored, %v", runs, files, err)
	}
	rows := strings.Join(f.denials(t), "\n")
	for _, c := range []schema.Capability{schema.CapabilityRunsManage, schema.CapabilityFilesUpload} {
		if want := fmt.Sprintf("capability=%s target=channel:%d reason=%s", c, den.ID, refused); !strings.Contains(rows, want) {
			t.Errorf("no row %q in\n%s", want, rows)
		}
	}
	// Without a planted grant, which is every manifest there is, being in the
	// room by the lobby's grants gives an agent voice and no word in the chat.
	req := f.voiceManifest(vListen, vTalk)
	req.Capabilities = append(req.Capabilities, caps...)
	req.Channels[0].ChannelID = f.ops2.ID
	req.Channels[0].Permissions = append(req.Channels[0].Permissions, all[1:]...)
	f.putManifest(t, req)
	for _, tt := range tools {
		want := "forbidden"
		if tt.tool == "start_run" {
			want = missing
		}
		if got := call(tt.tool, tt.args, den.Name); got != want {
			t.Errorf("%s with the lobby's grants = %s, want %s", tt.name, got, want)
		}
	}
}

// TestAgentDirectoryOfRooms: over REST an agent is listed the rooms it is in
// and those it could join (issue #3664). Any other changes no byte of the
// answer it had before the room was made. A person's list has the room.
func TestAgentDirectoryOfRooms(t *testing.T) {
	const list = "/v1/directory/channels"
	stop := func(_ *testing.T, f *agentRoomFixture, _ store.Channel) { f.srv.agentVoice = agentVoiceReady }
	for _, tt := range []struct {
		name string
		// before is done ahead of the room, after once it is there.
		before func(t *testing.T, f *agentRoomFixture)
		after  func(t *testing.T, f *agentRoomFixture, room store.Channel)
		listed bool
		joined bool
	}{
		{name: "by the lobby's grants", listed: true},
		{name: "in it", listed: true, joined: true, after: func(t *testing.T, f *agentRoomFixture, room store.Channel) { f.mustJoin(t, room) }},
		{name: "in it, while agents are not let into voice", listed: true, joined: true, after: func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.mustJoin(t, room)
			stop(t, f, room)
		}},
		{name: "while agents are not let into voice", after: stop},
		{name: "outside the lobby", before: func(t *testing.T, f *agentRoomFixture) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["robo"]), nil)
		}},
		{name: "no grant on the lobby", before: func(t *testing.T, f *agentRoomFixture) { f.listing(t, f.ops.ID, vListen, vTalk) }},
		{name: "a maker who is not in the lobby", before: func(t *testing.T, f *agentRoomFixture) {
			f.must(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops2/members/%d", f.ids["oper"]), nil)
		}},
		{name: "banned from the room", after: func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/bans/%d", room.Name, f.ids["robo"]), nil)
		}},
		{name: "an invite-only room", after: func(t *testing.T, f *agentRoomFixture, room store.Channel) {
			f.must(t, http.MethodPut, putRoomPath(room.ID), map[string]any{"access": "invite_only"})
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			f.listing(t, f.ops2.ID, vListen, vTalk)
			if tt.before != nil {
				tt.before(t, f)
			}
			before := f.callREST(t, http.MethodGet, list, f.tokens["robo"], "")
			room := f.start(t, "ann", "den")
			if tt.after != nil {
				tt.after(t, f, room)
			}
			got := f.callREST(t, http.MethodGet, list, f.tokens["robo"], "")
			if before.status != http.StatusOK || got.status != http.StatusOK {
				t.Fatalf("directory = %+v, then %+v", before, got)
			}
			if !tt.listed {
				if got != before {
					t.Errorf("a room left out shows:\n%+v\nbefore there was one:\n%+v", got, before)
				}
				return
			}
			var doc schema.ChannelDirectoryResponseV1
			if err := json.Unmarshal([]byte(got.body), &doc); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(doc.Channels, func(c schema.ChannelListingV1) bool { return c.ID == room.ID })
			if i < 0 || doc.Channels[i].Joined != tt.joined || doc.Channels[i].LobbyID != f.ops2.ID {
				t.Errorf("the room is not listed as it is: %s", got.body)
			}
		})
	}
	t.Run("a person", func(t *testing.T) {
		f := newAgentRoomFixture(t)
		f.srv.agentVoice = agentVoiceReady
		f.start(t, "ann", "den")
		f.addPerson(t, "carol", false) // not in the lobby, which is public
		if res := f.callREST(t, http.MethodGet, list, f.tokens["carol"], ""); !strings.Contains(res.body, `"name":"den"`) {
			t.Errorf("a person's directory has no room: %+v", res)
		}
	})
}

// listing is grantIn with channels.join_public, which the directory asks.
func (f *agentRoomFixture) listing(t *testing.T, channelID int64, perms ...schema.ChannelPermission) {
	t.Helper()
	req := f.voiceManifest(perms...)
	req.Capabilities = append(req.Capabilities, schema.CapabilityChannelsJoinPublic)
	req.Channels[0].ChannelID = channelID
	f.putManifest(t, req)
}

// leave is robo's POST .../leave of the channel named name.
func (f *agentRoomFixture) leave(t *testing.T, name string) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodPost, "/v1/channels/"+name+"/leave", f.tokens["robo"], "")
}

// TestAgentLeavesARoomRoute: an agent leaves the room it is in without
// channels.join_public, whoever put it there. Its voice there has ended when
// it is answered, and the trail says that it left by itself (issue #3662).
func TestAgentLeavesARoomRoute(t *testing.T) {
	joinPublic := func(limits ...schema.RateLimit) func(t *testing.T, f *agentRoomFixture) {
		return func(t *testing.T, f *agentRoomFixture) {
			req := f.voiceManifest(vListen, vTalk)
			req.Channels[0].ChannelID = f.ops2.ID
			req.Capabilities = append(req.Capabilities, schema.CapabilityChannelsJoinPublic)
			req.RateLimits = limits
			f.putManifest(t, req)
		}
	}
	for _, tt := range []struct {
		name  string
		grant func(t *testing.T, f *agentRoomFixture)
		added bool // by oper, to an invite-only room
		then  func(t *testing.T, f *agentRoomFixture)
	}{
		{name: "joined, without the grant"},
		{name: "joined, with the grant", grant: joinPublic()},
		{name: "added, without the grant", added: true},
		{name: "added, with the grant", added: true, grant: joinPublic()},
		{name: "the grant's rate limit spent", grant: joinPublic(schema.RateLimit{Capability: schema.CapabilityChannelsJoinPublic, Max: 1, WindowSeconds: 60}), then: func(t *testing.T, f *agentRoomFixture) {
			for _, want := range []int{404, 429} {
				if res := f.leave(t, "never-made"); res.status != want {
					t.Fatalf("leave of no channel = %d %s, want %d", res.status, res.body, want)
				}
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			if tt.grant != nil {
				tt.grant(t, f)
			}
			den := f.start(t, "ann", "den")
			if tt.added {
				f.invite(t, den)
				f.addRobo(t, den, "oper", http.StatusNoContent)
			} else {
				f.mustJoin(t, den)
			}
			room := f.connect(t, "robo", den)
			f.look(t)
			if tt.then != nil {
				tt.then(t, f)
			}
			from := len(f.audit(t))
			if res := f.leave(t, den.Name); res.status != http.StatusNoContent {
				t.Fatalf("leave = %d %s", res.status, res.body)
			}
			// Nothing has run since the answer: no sweep, no pass.
			if f.lk.in(room, f.identity("robo")) {
				t.Error("robo is still in the voice of the room it left")
			}
			if f.inside(t, den) {
				t.Error("robo is still in the room")
			}
			var left []string
			for _, e := range f.audit(t)[from:] {
				if e.Action == store.AuditMemberRemoved {
					left = append(left, e.Actor+" "+e.Subject+" "+e.Detail)
				}
			}
			if want := fmt.Sprintf("%s channel:%d principal=%d", f.actor("robo"), den.ID, f.ids["robo"]); !slices.Equal(left, []string{want}) {
				t.Errorf("rows = %q, want %q", left, want)
			}
			if _, code := f.session(t, "robo", den); code/100 == 2 {
				t.Errorf("robo got a session after it left: %d", code)
			}
		})
	}
}

// TestAgentLeavesNothingItIsNotIn: to an agent outside it a room is no channel,
// in the answer and in the trail, with channels.join_public and without. An
// agent with no manifest does not leave the room it is in either.
func TestAgentLeavesNothingItIsNotIn(t *testing.T) {
	for _, tt := range []struct {
		name   string
		caps   []schema.Capability
		status int
	}{
		{"with the grant", []schema.Capability{schema.CapabilityChannelsJoinPublic}, http.StatusNotFound},
		{"without", nil, http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newAgentRoomFixture(t)
			req := f.voiceManifest(vListen, vTalk)
			req.Channels[0].ChannelID = f.ops2.ID
			req.Capabilities = append(req.Capabilities, tt.caps...)
			f.putManifest(t, req)
			open := f.start(t, "ann", "den")
			closed := f.start(t, "oper", "loft")
			if res := f.callREST(t, http.MethodPut, putRoomPath(closed.ID), f.tokens["oper"], `{"access":"invite_only"}`); res.status != http.StatusOK {
				t.Fatalf("switch = %d %s", res.status, res.body)
			}
			none := f.leave(t, "never-made")
			if none.status != tt.status {
				t.Fatalf("leave of no channel = %d %s, want %d", none.status, none.body, tt.status)
			}
			rows := f.denials(t)
			for _, room := range []store.Channel{open, closed} {
				if got := f.leave(t, room.Name); got != none {
					t.Errorf("leave of %s = %+v, want the answer of no channel, %+v", room.Name, got, none)
				}
			}
			if got := slices.Compact(f.denials(t)); !slices.Equal(got, rows) {
				t.Errorf("the trail tells them apart: %q, then %q", rows, got)
			}
		})
	}
	t.Run("no manifest", func(t *testing.T) {
		f := newAgentRoomFixture(t)
		den := f.start(t, "ann", "den")
		f.mustJoin(t, den)
		legacyExec(t, f.srv, "DELETE FROM agent_manifests WHERE principal_id = ?", f.ids["robo"])
		if res := f.leave(t, den.Name); res.status != http.StatusForbidden || !f.inside(t, den) {
			t.Errorf("leave = %d %s, in the room %v; want 403 and nothing written", res.status, res.body, f.inside(t, den))
		}
		if got, want := f.denials(t), []string{fmt.Sprintf("capability=n/a target=channel:%d reason=%s", den.ID, denyNoManifest)}; !slices.Equal(got, want) {
			t.Errorf("denials = %q, want %q", got, want)
		}
	})
}

// TestAddingASelfJoinedAgentGivesItVoice: an agent that joined a room itself
// has no voice there once it is invite-only, until a holder of manage_channels
// adds it. The room's owner does not get it there.
func TestAddingASelfJoinedAgentGivesItVoice(t *testing.T) {
	f := newAgentRoomFixture(t)
	den := f.start(t, "ann", "den")
	f.mustJoin(t, den)
	f.invite(t, den)
	voice := func(when string, want int) {
		t.Helper()
		if _, code := f.session(t, "robo", den); code != want {
			t.Errorf("robo's session %s = %d, want %d", when, code, want)
		}
	}
	voice("after the switch", http.StatusForbidden)
	f.addRobo(t, den, "ann", http.StatusConflict)
	voice("after the room's owner tried", http.StatusForbidden)
	from := len(f.audit(t))
	f.addRobo(t, den, "oper", http.StatusNoContent)
	voice("after the add", http.StatusOK)
	f.addRobo(t, den, "oper", http.StatusNoContent) // a second one changes nothing
	added := 0
	for _, e := range f.audit(t)[from:] {
		if e.Action == store.AuditMemberAdded && e.Actor == f.actor("oper") && e.Subject == fmt.Sprintf("channel:%d", den.ID) {
			added++
		}
	}
	if added != 1 {
		t.Errorf("%d member_added rows of oper's, want 1", added)
	}
}

// invite makes ann's room invite-only.
func (f *agentRoomFixture) invite(t *testing.T, room store.Channel) {
	t.Helper()
	if res := f.callREST(t, http.MethodPut, putRoomPath(room.ID), f.tokens["ann"], `{"access":"invite_only"}`); res.status != http.StatusOK {
		t.Fatalf("switch = %d %s", res.status, res.body)
	}
}

// addRobo has by add robo to room, answered want.
func (f *agentRoomFixture) addRobo(t *testing.T, room store.Channel, by string, want int) {
	t.Helper()
	body := `{"can_decide":false}`
	if by == "ann" {
		body = "" // not a room owner's to say
	}
	if res := f.callREST(t, http.MethodPut, fmt.Sprintf("/v1/channels/%s/members/%d", room.Name, f.ids["robo"]), f.tokens[by], body); res.status != want {
		t.Fatalf("%s adds robo = %d %s, want %d", by, res.status, res.body, want)
	}
}
