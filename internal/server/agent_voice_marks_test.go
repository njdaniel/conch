package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// How an agent's connections are marked, and what a pass does with one that
// is marked otherwise (issue #3244), over the scripted LiveKit.

// tokenMarks is the name and the attributes token gives its holder, and
// whether it lets the holder change them.
func tokenMarks(t *testing.T, token string) (marks fakeMarks, mayChange any) {
	t.Helper()
	claims := decodeVoiceJWT(t, token, voiceTestSecret)
	marks.name, _ = claims["name"].(string)
	if attrs, ok := claims["attributes"].(map[string]any); ok {
		marks.attributes = map[string]string{}
		for k, v := range attrs {
			marks.attributes[k], _ = v.(string)
		}
	}
	return marks, claims["video"].(map[string]any)["canUpdateOwnMetadata"]
}

// threeTokens is a session token, a companion's and a viewer's of who in ops.
func (f *presenceFixture) threeTokens(t *testing.T, who string) map[string]string {
	t.Helper()
	return map[string]string{
		"session": decodeSession(t, f.session(t, who, "ops")).Rooms[0].Token,
		"screen":  decodeCompanion(t, f.companion(t, who, "ops", companionPublish)).Token,
		"view":    decodeCompanion(t, f.companion(t, who, "ops", companionViewerBody)).Token,
	}
}

// rename gives who another name, by the route.
func (f *presenceFixture) rename(t *testing.T, who, name string) {
	t.Helper()
	f.must(t, "PUT", fmt.Sprintf("/v1/principals/%d/name", f.ids[who]), schema.RenamePrincipalRequestV1{Name: name})
}

// TestTokenMarks: each of an agent's three tokens names it by its present
// name after the prefix, and says what it is and which one; a person's have
// none of it, whatever they are called. Nobody's lets them change it.
func TestTokenMarks(t *testing.T) {
	long := strings.Repeat("\U0001d49c", schema.MaxPrincipalNameLength) // 400 bytes
	for _, tt := range []struct {
		name, called string // robo's name; its own when empty
		want         string
	}{
		{"its name", "", "[agent] robo"},
		{"a name with the prefix", "[agent] robo", "[agent] [agent] robo"},
		{"a person's name", "Ann Example", "[agent] Ann Example"},
		{"characters JSON and HTML care about", `<b>"x"\&`, `[agent] <b>"x"\&`},
		{"right to left, with marks", "\u200fרובוט\u200d", "[agent] \u200fרובוט\u200d"},
		{"longer than LiveKit admits", long, "[agent] " + long[:248]},
		{"cut in the middle of a character", "a" + long[4:], "[agent] a" + long[:244]},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, vListen, vTalk)
			if tt.called != "" {
				f.rename(t, "robo", tt.called)
			}
			// The manifest has a display name of its own, which is not it.
			req := f.voiceManifest(vListen, vTalk)
			req.DisplayName = "somebody else"
			f.putManifest(t, req)
			f.at(200)
			f.pass(t)
			for kind, token := range f.threeTokens(t, "robo") {
				marks, mayChange := tokenMarks(t, token)
				if marks.name != tt.want || mayChange != false {
					t.Errorf("%s: name %q, may change it %v; want %q and false", kind, marks.name, mayChange, tt.want)
				}
				if want := map[string]string{"conch.kind": "agent", "conch.principal": fmt.Sprint(f.ids["robo"])}; !maps.Equal(marks.attributes, want) {
					t.Errorf("%s: attributes %v, want %v", kind, marks.attributes, want)
				}
				if len(marks.name) > livekit.MaxNameBytes || !utf8.ValidString(marks.name) {
					t.Errorf("%s: a name of %d bytes, valid UTF-8 %v", kind, len(marks.name), utf8.ValidString(marks.name))
				}
			}
		})
	}
	t.Run("a person", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.rename(t, "ann", "[agent] ann")
		f.at(200)
		f.pass(t)
		for kind, token := range f.threeTokens(t, "ann") {
			if marks, mayChange := tokenMarks(t, token); marks.name != "" || marks.attributes != nil || mayChange != false {
				t.Errorf("%s: marks %+v, may change them %v; want none and false", kind, marks, mayChange)
			}
		}
	})
	t.Run("renamed while LiveKit is asked", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setOnCreate(func(string) { legacyExec(t, f.srv, "UPDATE principals SET name = 'late' WHERE id = ?", f.ids["robo"]) })
		marks, _ := tokenMarks(t, decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Token)
		if marks.name != "[agent] late" {
			t.Errorf("name %q, want the one the store has when the token is signed", marks.name)
		}
	})
	t.Run("the store cannot say", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		robo, err := f.srv.store.PrincipalByID(context.Background(), f.ids["robo"])
		if err != nil {
			t.Fatal(err)
		}
		gone, cancel := context.WithCancel(context.Background())
		cancel()
		if name, attributes, err := f.srv.voiceMarks(gone, robo); err == nil || name != "" || attributes != nil {
			t.Errorf("marks %q %v, %v; want an error, so that nothing is signed", name, attributes, err)
		}
	})
}

// wrongMarks is every way a connection of robo's can be listed otherwise than
// conchd marks it.
func wrongMarks(f *presenceFixture) map[string]*fakeMarks {
	id := f.ids["robo"]
	with := func(change func(*fakeMarks)) *fakeMarks {
		m := marksFor(id, "robo")
		change(m)
		return m
	}
	return map[string]*fakeMarks{
		"no marks, as on a token from before them": {},
		"no name":                     with(func(m *fakeMarks) { m.name = "" }),
		"its name without the prefix": with(func(m *fakeMarks) { m.name = "robo" }),
		"a person's name":             with(func(m *fakeMarks) { m.name = "ann" }),
		"the prefix elsewhere":        with(func(m *fakeMarks) { m.name = "ann [agent] " }),
		"another prefix":              with(func(m *fakeMarks) { m.name = "[Agent] robo" }),
		"a human":                     with(func(m *fakeMarks) { m.attributes["conch.kind"] = "human" }),
		"no kind":                     with(func(m *fakeMarks) { delete(m.attributes, "conch.kind") }),
		"another principal":           with(func(m *fakeMarks) { m.attributes["conch.principal"] = fmt.Sprint(f.ids["ann"]) }),
		"no principal":                with(func(m *fakeMarks) { delete(m.attributes, "conch.principal") }),
	}
}

// TestMarkMismatch: a pass puts out the connection of an agent that is marked
// otherwise, whichever of its three it is, and only that one. The agent has
// lost nothing, so no room is rotated, and it may come back.
func TestMarkMismatch(t *testing.T) {
	names := slices.Sorted(maps.Keys(wrongMarks(&presenceFixture{})))
	for _, role := range []voiceRole{voiceRolePerson, voiceRoleScreen, voiceRoleView} {
		for _, name := range names {
			t.Run(role.label()+"/"+name, func(t *testing.T) {
				f, room := newAgentVoiceFixture(t, vListen, vTalk)
				bad := voiceParticipantIdentity(f.ids["robo"], role)
				parts := []fakeParticipant{mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"),
					{identity: f.screenID("robo"), joinedMs: 4_000, noSubscribe: true},
					{identity: f.viewID("robo"), joinedMs: 4_100, listenOnly: true}}
				f.lk.setRoom(room, parts...)
				f.at(200)
				f.pass(t)
				if got := f.removedRows(t); len(got) != 0 {
					t.Fatalf("removed %q while the marks were right", got)
				}
				f.lk.update(room, bad, func(p *fakeParticipant) { p.marks = wrongMarks(f)[name] })
				f.at(700)
				f.pass(t)
				for _, p := range parts {
					if got := f.lk.in(room, p.identity); got != (p.identity != bad) {
						t.Errorf("%s in the room: %v", p.identity, got)
					}
				}
				which := ""
				if role != voiceRolePerson {
					which = " participant=" + role.label()
				}
				want := []string{fmt.Sprintf("channel=%d audience=channel principal=%d reason=identity_mismatch%s source=observed", f.ops.ID, f.ids["robo"], which)}
				if got := f.removedRows(t); !slices.Equal(got, want) {
					t.Errorf("removal rows %q, want %q", got, want)
				}
				f.requireRotations(t, "marked otherwise")

				// Back on a token of conchd's, and left alone.
				token := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]
				marks, _ := tokenMarks(t, token.Token)
				f.lk.setRoom(token.Room, mustParticipantOrNew(f, room, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: 9_000, marks: &marks})
				f.at(100_000)
				f.pass(t)
				if token.Room != room || !f.lk.in(room, f.identity("robo")) || f.who(t, f.ops) != "ann,robo" {
					t.Errorf("the agent could not come back: in voice %s", f.who(t, f.ops))
				}
			})
		}
	}
}

// TestMarkMismatchAlone: a companion or a viewer of an agent's that is marked
// otherwise is put out also when it is all LiveKit lists of the room, with no
// p<id> beside it to tell the pass that this is an agent.
func TestMarkMismatchAlone(t *testing.T) {
	for _, tt := range []struct {
		name string
		role voiceRole
		part fakeParticipant
	}{
		{"session", voiceRolePerson, fakeParticipant{joinedMs: 4_000}},
		{"companion", voiceRoleScreen, fakeParticipant{joinedMs: 4_000, noSubscribe: true}},
		{"viewer", voiceRoleView, fakeParticipant{joinedMs: 4_000, listenOnly: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			tt.part.identity = voiceParticipantIdentity(f.ids["robo"], tt.role)
			f.lk.setRoom(room, tt.part)
			f.at(200)
			f.pass(t)
			if got := f.removedRows(t); len(got) != 0 || !f.lk.in(room, tt.part.identity) {
				t.Fatalf("removed %q while the marks were right", got)
			}
			f.lk.update(room, tt.part.identity, func(p *fakeParticipant) { p.marks = &fakeMarks{} })
			f.at(700)
			f.pass(t)
			if got := f.removedRows(t); len(got) != 1 || !strings.Contains(got[0], "reason="+voiceReasonIdentityMismatch) || f.lk.in(room, tt.part.identity) {
				t.Errorf("removal rows %q, still in the room: %v; want it removed as a mismatch", got, f.lk.in(room, tt.part.identity))
			}
			f.requireRotations(t, "marked otherwise, alone")
		})
	}
}

// TestNobodyIsJudgedWhileAgentsAreUnknown: when the read that tells agents from
// people fails, and only that one, a pass puts nobody out, a person or an
// agent, and has the room polled again; the pass after the store is back puts
// out the agent that is marked otherwise.
func TestNobodyIsJudgedWhileAgentsAreUnknown(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	parts := []fakeParticipant{mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "ann2"),
		{identity: f.screenID("ann"), joinedMs: 4_000, noSubscribe: true}, {identity: f.viewID("ann"), joinedMs: 4_100, listenOnly: true},
		{identity: f.identity("robo"), joinedMs: 3_000, marks: &fakeMarks{}}}
	f.lk.setRoom(room, parts...)
	marked := func() bool {
		f.srv.voice.mu.Lock()
		defer f.srv.voice.mu.Unlock()
		return f.srv.voice.rooms[room].marked
	}
	real, asked := f.srv.voice.agentsAmong, 0
	f.srv.voice.agentsAmong = func(context.Context, []int64) ([]int64, error) {
		asked++
		return nil, errors.New("store unavailable")
	}
	for i := range 3 {
		f.clock.Advance(testPassGap)
		f.pass(t)
		for _, p := range parts {
			if !f.lk.in(room, p.identity) {
				t.Errorf("pass %d: %s was put out because the store could not be read", i, p.identity)
			}
		}
		if got := f.removedRows(t); len(got) != 0 || f.who(t, f.ops) != "ann,ann2,robo" || asked != i+1 {
			t.Fatalf("pass %d: in voice %s, removed %q, the store asked %d times", i, f.who(t, f.ops), got, asked)
		}
		if !marked() {
			t.Errorf("pass %d: the room is not marked to be polled again", i)
		}
	}
	f.srv.voice.agentsAmong = real
	f.clock.Advance(testPassGap)
	f.pass(t)
	for _, p := range parts {
		if got, want := f.lk.in(room, p.identity), p.identity != f.identity("robo"); got != want {
			t.Errorf("the store is back: %s in the room %v, want %v", p.identity, got, want)
		}
	}
	if got := f.removedRows(t); len(got) != 1 || !strings.Contains(got[0], fmt.Sprintf("principal=%d reason=%s", f.ids["robo"], voiceReasonIdentityMismatch)) {
		t.Errorf("the store is back: removal rows %q, want the agent's", got)
	}
	f.clock.Advance(testPassGap)
	f.pass(t)
	if marked() || f.who(t, f.ops) != "ann,ann2" {
		t.Errorf("a good pass later: marked %v, in voice %s", marked(), f.who(t, f.ops))
	}
	f.requireRotations(t, "agents unknown for a while")
}

// TestMarksOfARenamedAgent: a connection keeps the name it was given while the
// agent is renamed, again and again, and also after a restart, when nothing is
// remembered; the next session has the new name.
func TestMarksOfARenamedAgent(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	given, _ := tokenMarks(t, decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Token)
	f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.marks = &given })
	stays := func(when string) {
		t.Helper()
		f.clock.Advance(voiceSweepInterval)
		f.sweep(t)
		f.clock.Advance(testPassGap)
		f.pass(t)
		if got := f.removedRows(t); !f.lk.in(room, f.identity("robo")) || len(got) != 0 {
			t.Errorf("%s: the agent was put out: %q", when, got)
		}
	}
	stays("as it joined")
	f.rename(t, "robo", "Ann Example")
	stays("renamed to a person's name")
	f.rename(t, "robo", "robo3")
	stays("renamed again")
	f.restart()
	f.at(200_000)
	stays("after a restart")
	next, _ := tokenMarks(t, decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Token)
	if given.name != "[agent] robo" || next.name != "[agent] robo3" || !maps.Equal(given.attributes, next.attributes) {
		t.Errorf("the sessions are marked %+v and %+v", given, next)
	}
	f.requireRotations(t, "a rename")
}

// TestPeopleAreNeverJudgedByMarks: whatever LiveKit lists of a person, their
// companion and their viewer, no pass puts them out for it, on a server that
// lets agents in and on one that does not, with an agent beside them or not.
func TestPeopleAreNeverJudgedByMarks(t *testing.T) {
	for _, open := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop open %v", open), func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.srv.agentVoice = open
			all := wrongMarks(f)
			all["an agent's"] = marksFor(f.ids["robo"], "robo")
			all["an agent's, of the person"] = marksFor(f.ids["ann"], "ann")
			all["a name alone"] = &fakeMarks{name: "[agent] ann"}
			f.at(200)
			for name, marks := range all {
				parts := []fakeParticipant{
					{identity: f.identity("ann"), joinedMs: 1_000, marks: marks},
					{identity: f.screenID("ann"), joinedMs: 1_100, noSubscribe: true, marks: marks},
					{identity: f.viewID("ann"), joinedMs: 1_200, listenOnly: true, marks: marks},
				}
				want := "ann"
				if open {
					parts, want = append(parts, fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000}), "ann,robo"
				}
				f.lk.setRoom(room, parts...)
				for range 3 {
					f.clock.Advance(testPassGap)
					f.pass(t)
				}
				if got := f.removedRows(t); len(got) != 0 || f.who(t, f.ops) != want {
					t.Errorf("%s: in voice %s, removed %q", name, f.who(t, f.ops), got)
				}
			}
			f.requireRotations(t, "people, marked anyhow")
		})
	}
}

// TestMismatchDoesNotLoop: a list that stays wrong rotates nothing, and puts
// out only the connection it is wrong about.
func TestMismatchDoesNotLoop(t *testing.T) {
	t.Run("the same connection, still listed", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.lk.setKeepAfterRemove(true)
		f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.marks = &fakeMarks{} })
		f.at(200)
		for range 8 { // 4 seconds
			f.pass(t)
			if got := f.who(t, f.ops); got != "ann,ann2" {
				t.Fatalf("in voice: %s", got)
			}
			f.clock.Advance(testPassGap)
		}
		if got := f.removedRows(t); len(got) != 1 {
			t.Errorf("%d removal rows for one connection: %q", len(got), got)
		}
		f.requireRotations(t, "listed again and again")
	})
	t.Run("another connection each time", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		for i := range 5 {
			f.lk.setRoom(room, mustParticipantOrNew(f, room, "ann"), fakeParticipant{identity: f.identity("robo"), joinedMs: int64(5_000 + i), marks: &fakeMarks{}})
			f.clock.Advance(testPassGap)
			f.pass(t)
			if f.lk.in(room, f.identity("robo")) || !f.lk.in(room, f.identity("ann")) || f.who(t, f.ops) != "ann" {
				t.Errorf("time %d: in voice %s", i, f.who(t, f.ops))
			}
		}
		if got := f.removedRows(t); len(got) != 5 {
			t.Errorf("%d removal rows for five connections", len(got))
		}
		f.requireRotations(t, "five wrong connections")
		if f.room(t, f.ops) != room {
			t.Error("the people were moved")
		}
	})
	t.Run("LiveKit does not remove it", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.at(200)
		f.pass(t)
		f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.marks = &fakeMarks{} })
		f.lk.setRemoveStatus(http.StatusServiceUnavailable)
		f.at(700)
		f.pass(t)
		if got := f.removedRows(t); len(got) != 0 || f.who(t, f.ops) != "ann,ann2" {
			t.Errorf("in voice %s, removed %q; want it hidden and nothing recorded", f.who(t, f.ops), got)
		}
		f.lk.setRemoveStatus(0)
		f.at(1200)
		f.pass(t)
		if got := f.removedRows(t); len(got) != 1 || f.lk.in(room, f.identity("robo")) {
			t.Errorf("the next pass did not try again: %q", got)
		}
	})
}

// TestMismatchIsNoLoss: an agent put out for its marks has left, and nothing
// more: its share ends as left, at the second look (voiceShareHandoffGrace), as
// for anyone who is not in the room. One that has lost voice as well has lost
// voice, and its room is rotated.
func TestMismatchIsNoLoss(t *testing.T) {
	for _, tt := range []struct {
		name            string
		lose            bool
		removed, ended  string
		rotated         []string
		sessionAnswered int
	}{
		{"marks alone", false, voiceReasonIdentityMismatch, "left", nil, http.StatusOK},
		{"marks and the grant", true, store.VoiceRotateAgentManifest, "access_lost", []string{store.VoiceRotateAgentManifest}, http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.at(200)
			f.pass(t)
			if res := f.claimShare(t, "robo", "ops"); res.status != http.StatusOK {
				t.Fatalf("share: %d %s", res.status, res.body)
			}
			f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.screen, p.marks = true, &fakeMarks{} })
			if tt.lose {
				f.grantVoice(t) // underneath the routes
			}
			f.at(700)
			f.pass(t)
			if got := f.removedRows(t); len(got) != 1 || !strings.Contains(got[0], "reason="+tt.removed+" ") {
				t.Errorf("removal rows %q, want one with %s", got, tt.removed)
			}
			if !tt.lose {
				if rows := f.audits(t, store.AuditVoiceShareStopped); len(rows) != 0 {
					t.Errorf("the share ended at the first look: %+v", rows)
				}
				f.at(700 + int(voiceShareHandoffGrace.Milliseconds()))
				f.pass(t)
			}
			rows := f.audits(t, store.AuditVoiceShareStopped)
			if len(rows) != 1 || !strings.Contains(rows[0].Detail, "reason="+tt.ended) {
				t.Errorf("the share's end: %+v, want one with %s", rows, tt.ended)
			}
			f.requireRotations(t, tt.name, tt.rotated...)
			if res := f.session(t, "robo", "ops"); res.status != tt.sessionAnswered {
				t.Errorf("another session: %d %s, want %d", res.status, res.body, tt.sessionAnswered)
			}
		})
	}
}

// TestPermissionWritesCarryNoMarks: every UpdateParticipant conchd sends for
// an agent through a share, a camera and a companion's share, granted, taken
// back by the agent and withdrawn by a pass, has exactly a room, an identity
// and a permission in it. LiveKit then leaves the marks as they were.
func TestPermissionWritesCarryNoMarks(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "robo"),
		fakeParticipant{identity: f.screenID("robo"), joinedMs: 4_000, noSubscribe: true})
	f.at(200)
	f.pass(t)
	for _, start := range []string{"/share", "/camera"} {
		for _, method := range []string{"POST", "DELETE", "POST"} {
			if res := f.callREST(t, method, "/v1/channels/ops/voice"+start, f.tokens["robo"], ""); res.status/100 != 2 {
				t.Fatalf("%s %s: %d %s", method, start, res.status, res.body)
			}
		}
	}
	f.lk.update(room, f.identity("robo"), func(p *fakeParticipant) { p.screen, p.camera = true, true })
	f.setCells(t, []schema.Permission{schema.PermShareScreen, schema.PermUseCamera}, schema.PermissionRoleMember)
	f.at(700)
	f.pass(t)
	updates := append(f.lk.updatesFor(f.identity("robo")), f.lk.updatesFor(f.screenID("robo"))...)
	if len(updates) < 8 || len(f.lk.updatesFor(f.screenID("robo"))) == 0 {
		t.Fatalf("only %d permission writes: %+v", len(updates), updates)
	}
	for _, u := range updates {
		var body map[string]json.RawMessage
		if err := json.Unmarshal([]byte(u.body), &body); err != nil {
			t.Fatal(err)
		}
		if got := slices.Sorted(maps.Keys(body)); !slices.Equal(got, []string{"identity", "permission", "room"}) {
			t.Errorf("a permission write carries %v", got)
		}
		if !strings.Contains(u.body, `"can_update_metadata":false`) {
			t.Errorf("a permission write lets the agent change its marks: %s", u.body)
		}
	}
	if got := f.removedRows(t); len(got) != 0 {
		t.Errorf("removed %q", got)
	}
}
