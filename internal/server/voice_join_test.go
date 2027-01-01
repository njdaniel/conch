package server

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Tests of issue #3879 (docs/design/voice-control-plane.md §4): which of a
// person's devices is theirs in voice. What LiveKit does with two connections
// of one person is the browser test's (web/e2e).

const (
	oldJoin   = "fixture-join-old-01"
	newJoin   = "fixture-join-new-01"
	thirdJoin = "fixture-join-3rd-01"
	joinPath  = "/v1/channels/ops/voice/session"
)

// joinAs is a session request of who's: a press of Join, or a rejoin.
func (f *presenceFixture) joinAs(t *testing.T, who, join string, rejoin bool) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodPost, joinPath, f.tokens[who], fmt.Sprintf(`{"join_id":%q,"rejoin":%t}`, join, rejoin))
}

// ask is the question whether join is ann's current one.
func (f *presenceFixture) ask(t *testing.T, join string) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodGet, joinPath+"?join="+join, f.tokens["ann"], "")
}

// joinAnswer is "204", or the status and the code of a refusal.
func joinAnswer(t *testing.T, res wireResult) string {
	t.Helper()
	if res.status < 300 {
		return fmt.Sprint(res.status)
	}
	return fmt.Sprintf("%d %s", res.status, errCode(t, res.body))
}

const (
	replaced409 = "409 " + schema.ErrorCodeVoiceSessionReplaced
	unknown404  = "404 " + schema.ErrorCodeVoiceSessionUnknown
)

// joinStep is one thing a device of ann's asks, and the answer it gets.
type joinStep struct{ do, want string }

func (f *presenceFixture) runJoins(t *testing.T, steps []joinStep) {
	t.Helper()
	joins := map[string]string{"old": oldJoin, "new": newJoin, "third": thirdJoin}
	for i, s := range steps {
		who, what, _ := strings.Cut(s.do, " ")
		var got string
		switch what {
		case "presses":
			got = joinAnswer(t, f.joinAs(t, "ann", joins[who], false))
		case "rejoins":
			got = joinAnswer(t, f.joinAs(t, "ann", joins[who], true))
		case "asks":
			got = joinAnswer(t, f.ask(t, joins[who]))
		case "without a join": // an older page, conch-voice, a phone
			got = joinAnswer(t, f.session(t, "ann", "ops"))
		case "rotates":
			f.rotateOnly(t)
		case "restarts":
			f.srv.voice.mu.Lock()
			f.srv.voice.currentJoins = make(voiceJoins)
			f.srv.voice.mu.Unlock()
		default:
			t.Fatalf("no step %q", s.do)
		}
		if got != s.want {
			t.Fatalf("step %d, %s: %s, want %s", i+1, s.do, got, s.want)
		}
	}
}

// TestVoiceJoinOrders: the join last pressed is the current one, in any order,
// and nothing but a press changes that.
func TestVoiceJoinOrders(t *testing.T) {
	tests := []struct {
		name  string
		steps []joinStep
	}{
		{"one device alone", []joinStep{{"old presses", "200"}, {"old asks", "204"}, {"old rejoins", "200"}, {"old asks", "204"}}},
		{"the old one asks after the press on the new one", []joinStep{
			{"old presses", "200"}, {"new presses", "200"}, {"old asks", replaced409}, {"old rejoins", replaced409}, {"new asks", "204"}, {"new rejoins", "200"},
		}},
		{"the old one asks before it, and comes back after", []joinStep{
			{"old presses", "200"}, {"old asks", "204"}, {"old rejoins", "200"}, {"new presses", "200"}, {"old rejoins", replaced409}, {"old asks", replaced409}, {"new asks", "204"},
		}},
		{"back to the old one, by a new press there", []joinStep{
			{"old presses", "200"}, {"new presses", "200"}, {"third presses", "200"}, {"new asks", replaced409}, {"new rejoins", replaced409}, {"third rejoins", "200"}, {"old rejoins", replaced409},
		}},
		{"a press whose answer was lost is asked again", []joinStep{{"old presses", "200"}, {"new presses", "200"}, {"new presses", "200"}, {"old asks", replaced409}}},
		// The room is renewed: everyone asks for a session without a press.
		{"a rotation with the old one offline", []joinStep{
			{"old presses", "200"}, {"new presses", "200"}, {"conchd rotates", ""}, {"new rejoins", "200"}, {"old rejoins", replaced409}, {"old asks", replaced409}, {"new asks", "204"},
		}},
		{"a rotation that the old one answers first", []joinStep{
			{"old presses", "200"}, {"new presses", "200"}, {"conchd rotates", ""}, {"old rejoins", replaced409}, {"new rejoins", "200"}, {"new asks", "204"},
		}},
		// Older pages, conch-voice and the phone apps name no join.
		{"an older page, then a new one", []joinStep{{"older without a join", "200"}, {"new presses", "200"}, {"new asks", "204"}, {"new rejoins", "200"}}},
		{"a new page, then an older one", []joinStep{{"new presses", "200"}, {"older without a join", "200"}, {"new asks", unknown404}}},
		{"an older page that retries beside a new one", []joinStep{{"older without a join", "200"}, {"new presses", "200"}, {"older without a join", "200"}, {"new asks", unknown404}}},
		{"a page in voice after conch-voice came and went, in a renewed room", []joinStep{
			{"new presses", "200"}, {"helper without a join", "200"}, {"conchd rotates", ""}, {"new rejoins", "200"}, {"new asks", "204"},
		}},
		// The memory is conchd's alone.
		{"conchd restarts", []joinStep{{"old presses", "200"}, {"conchd restarts", ""}, {"old asks", unknown404}, {"old rejoins", "200"}, {"old asks", "204"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newShareFixture(t)
			f.runJoins(t, tt.steps)
		})
	}
}

// TestVoiceJoinOfNoSession: a press whose session isn't issued, here because
// its audit row can't be written, leaves the join before it current. Otherwise
// the device in voice would stop for one that never got in.
func TestVoiceJoinOfNoSession(t *testing.T) {
	for _, tt := range []struct {
		name   string
		before []joinStep
		after  []joinStep
	}{
		{"another join before", []joinStep{{"old presses", "200"}}, []joinStep{{"old asks", "204"}, {"new asks", replaced409}}},
		{"none before", nil, []joinStep{{"old asks", unknown404}, {"new asks", unknown404}}},
		{"the same join before", []joinStep{{"new presses", "200"}}, []joinStep{{"new asks", "204"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newShareFixture(t)
			f.runJoins(t, tt.before)
			path, ok := testDBPaths.Load(f.srv)
			if !ok {
				t.Fatal("the fixture's database path is not recorded")
			}
			db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.Exec(`CREATE TRIGGER join_audit_fails BEFORE INSERT ON audit_events
				WHEN NEW.action = 'voice_session_issued' BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
				t.Fatal(err)
			}
			if res := f.joinAs(t, "ann", newJoin, false); res.status != http.StatusInternalServerError {
				t.Fatalf("the press: %d %s, want 500", res.status, res.body)
			}
			f.runJoins(t, tt.after)
			if _, err := db.Exec(`DROP TRIGGER join_audit_fails`); err != nil {
				t.Fatal(err)
			}
			f.runJoins(t, []joinStep{{"new presses", "200"}, {"new asks", "204"}})
		})
	}
}

// TestVoiceJoinUndo: what has changed since is left as it is.
func TestVoiceJoinUndo(t *testing.T) {
	press := func(join string) schema.VoiceSessionRequestV1 { return schema.VoiceSessionRequestV1{JoinID: join} }
	key := voiceShareEndKey{channelID: 1, principalID: 2}
	for _, tt := range []struct {
		name  string
		since func(p *voicePoller)
		want  string
	}{
		{"nothing since", func(*voicePoller) {}, oldJoin},
		{"a third press since", func(p *voicePoller) { p.admitJoin(1, 2, press(thirdJoin)) }, thirdJoin},
		{"access lost since", func(p *voicePoller) { p.forgetJoins(1, 2) }, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := &voicePoller{currentJoins: make(voiceJoins)}
			p.admitJoin(1, 2, press(oldJoin))
			undo, ok := p.admitJoin(1, 2, press(newJoin))
			if !ok {
				t.Fatal("the press was refused")
			}
			tt.since(p)
			undo()
			if got := p.currentJoins[key]; got != tt.want {
				t.Fatalf("current join %q, want %q", got, tt.want)
			}
		})
	}
}

// TestVoiceJoinIsOnesOwn: another person's join, and one in another channel,
// is nothing to this one.
func TestVoiceJoinIsOnesOwn(t *testing.T) {
	f, _ := newShareFixture(t)
	f.runJoins(t, []joinStep{{"old presses", "200"}})
	if res := f.joinAs(t, "ann2", newJoin, false); res.status != http.StatusOK {
		t.Fatalf("ann2 joins: %d %s", res.status, res.body)
	}
	if res := f.callREST(t, http.MethodPost, "/v1/channels/ops2/voice/session", f.tokens["ann"], fmt.Sprintf(`{"join_id":%q}`, thirdJoin)); res.status != http.StatusOK {
		t.Fatalf("ann joins ops2: %d %s", res.status, res.body)
	}
	f.runJoins(t, []joinStep{{"old asks", "204"}, {"new asks", replaced409}})
}

// TestVoiceRejoinRefusedEarly: a device left behind gets no token, no row and
// nothing from LiveKit; and a press that lands while a rejoin is at LiveKit
// still wins.
func TestVoiceRejoinRefusedEarly(t *testing.T) {
	f, _ := newShareFixture(t)
	f.runJoins(t, []joinStep{{"old presses", "200"}, {"new presses", "200"}})
	created := 0
	f.lk.setOnCreate(func(string) { created++ })
	before := len(f.audit(t))
	res := f.joinAs(t, "ann", oldJoin, true)
	if got := joinAnswer(t, res); got != replaced409 || strings.Contains(res.body, "token") {
		t.Fatalf("the old one rejoins: %s %s", got, res.body)
	}
	if created != 0 || len(f.audit(t)) != before {
		t.Errorf("%d rooms asked of LiveKit and %d rows, want none", created, len(f.audit(t))-before)
	}

	f, _ = newShareFixture(t)
	f.runJoins(t, []joinStep{{"old presses", "200"}})
	pressed := false
	f.lk.setOnCreate(func(string) {
		if !pressed {
			pressed = true
			f.srv.voice.admitJoin(f.ops.ID, f.ids["ann"], schema.VoiceSessionRequestV1{JoinID: newJoin})
		}
	})
	before = len(f.audits(t, store.AuditVoiceSessionIssued))
	res = f.joinAs(t, "ann", oldJoin, true)
	if got := joinAnswer(t, res); !pressed || got != replaced409 || strings.Contains(res.body, "token") {
		t.Errorf("a rejoin overtaken at LiveKit: pressed %v, %s %s", pressed, got, res.body)
	}
	if got := len(f.audits(t, store.AuditVoiceSessionIssued)); got != before {
		t.Errorf("%d session rows, want %d", got, before)
	}
}

// TestVoiceJoinMemory: a join is remembered for as long as the person's place
// in the channel lasts, whether or not they are in voice, and no longer.
func TestVoiceJoinMemory(t *testing.T) {
	rest := func(want int, method, path string, body string) func(t *testing.T, f *presenceFixture) {
		return func(t *testing.T, f *presenceFixture) {
			path := strings.ReplaceAll(path, "{ann}", fmt.Sprint(f.ids["ann"]))
			if res := f.callREST(t, method, path, f.rootTok, body); res.status != want {
				t.Fatalf("%s %s: %d %s, want %d", method, path, res.status, res.body, want)
			}
		}
	}
	tests := []struct {
		name string
		do   func(t *testing.T, f *presenceFixture)
		kept bool
	}{
		{"she leaves voice", func(t *testing.T, f *presenceFixture) {
			f.lk.drop(f.room(t, f.ops), f.identity("ann"))
			f.passGone(t, 60_000)
		}, true},
		{"the room is renewed", func(t *testing.T, f *presenceFixture) { f.rotateOnly(t) }, true},
		{"a moderator removes her from voice", rest(http.StatusNoContent, http.MethodDelete, "/v1/channels/ops/voice/participants/{ann}", ""), true},
		{"her voice is taken away", func(t *testing.T, f *presenceFixture) { f.brake(t, "ann") }, true},
		{"she is removed from the channel", rest(http.StatusNoContent, http.MethodDelete, "/v1/channels/ops/members/{ann}", ""), false},
		{"she is banned from the channel", func(t *testing.T, f *presenceFixture) {
			res := f.callREST(t, http.MethodPut, fmt.Sprintf("/v1/channels/ops/bans/%d", f.ids["ann"]), f.rootTok, "")
			if res.status >= 300 {
				t.Fatalf("ban: %d %s", res.status, res.body)
			}
		}, false},
		{"she is disabled", func(t *testing.T, f *presenceFixture) {
			f.srv.principalDisabled(context.Background(), f.ids["ann"])
		}, false},
		{"the channel is archived", func(t *testing.T, f *presenceFixture) {
			if res := f.putArchived(t, true); res.status != http.StatusOK {
				t.Fatalf("archive: %d %s", res.status, res.body)
			}
		}, false},
		{"the channel was a temporary room and is closed", func(t *testing.T, f *presenceFixture) {
			f.srv.temporaryRoomsClosed(context.Background(), []store.ClosedTemporaryRoom{{ChannelID: f.ops.ID}})
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newShareFixture(t)
			f.srv.voice.admitJoin(f.ops2.ID, f.ids["ann2"], schema.VoiceSessionRequestV1{JoinID: thirdJoin})
			f.runJoins(t, []joinStep{{"old presses", "200"}, {"new presses", "200"}})
			tt.do(t, f)
			f.srv.voice.mu.Lock()
			defer f.srv.voice.mu.Unlock()
			if got := f.srv.voice.currentJoins[voiceShareEndKey{channelID: f.ops.ID, principalID: f.ids["ann"]}] == newJoin; got != tt.kept {
				t.Errorf("her join is remembered: %v, want %v", got, tt.kept)
			}
			if f.srv.voice.currentJoins[voiceShareEndKey{channelID: f.ops2.ID, principalID: f.ids["ann2"]}] != thirdJoin {
				t.Error("another person's join in another channel is gone")
			}
		})
	}
}

// TestVoiceClaimFromJoin: a camera or a share is claimed from a device the
// person has left behind in no case, continued in doubt in no case either, and
// started in doubt when they press for it.
func TestVoiceClaimFromJoin(t *testing.T) {
	kinds := []struct {
		name, path, stale string
		name2             func(startedAt string) (query, body string)
	}{
		{"camera", "/v1/channels/ops/voice/camera", schema.ErrorCodeVoiceCameraStale, func(at string) (string, string) { return "&started_at=" + at, "" }},
		{"share", "/v1/channels/ops/voice/share", schema.ErrorCodeVoiceShareStale, func(at string) (string, string) { return "", fmt.Sprintf(`{"started_at":%q}`, at) }},
	}
	states := []struct {
		name           string
		steps          []joinStep
		presses, named bool
	}{
		{"her join is current", []joinStep{{"old presses", "200"}}, true, true},
		{"she has joined on another device", []joinStep{{"old presses", "200"}, {"new presses", "200"}}, false, false},
		{"conchd has restarted", []joinStep{{"old presses", "200"}, {"conchd restarts", ""}}, true, false},
		{"she has joined with conch-voice", []joinStep{{"old presses", "200"}, {"helper without a join", "200"}}, true, false},
	}
	for _, k := range kinds {
		for _, st := range states {
			t.Run(k.name+"/"+st.name, func(t *testing.T) {
				f, _ := newCameraFixture(t)
				f.at(1_000)
				f.runJoins(t, st.steps)
				check := func(what, query, body string, want bool) {
					t.Helper()
					res := f.callREST(t, http.MethodPost, k.path+"?join="+oldJoin+query, f.tokens["ann"], body)
					wantCode := "200"
					if !want {
						wantCode = "409 " + k.stale
					}
					if got := joinAnswer(t, res); got != wantCode {
						t.Fatalf("%s: %s %s, want %s", what, got, res.body, wantCode)
					}
				}
				check("a press", "", "", st.presses)
				if !st.presses {
					if len(f.shareRows(t))+len(f.cameraRows(t)) != 0 || f.cameraGrants("ann") != 0 || f.screenGrants("ann") != 0 {
						t.Error("a refused claim wrote a row or asked LiveKit for a source")
					}
				}
				// What she holds, however it was started, continued by name.
				res := f.callREST(t, http.MethodPost, k.path, f.tokens["ann"], "")
				if res.status != http.StatusOK {
					t.Fatalf("a claim that names no join: %d %s", res.status, res.body)
				}
				_, at, _ := strings.Cut(res.body, `"started_at":"`)
				at, _, _ = strings.Cut(at, `"`)
				query, body := k.name2(at)
				check("one continued", query, body, st.named)
			})
		}
	}
}

// TestVoiceJoinQuestionBound: ten questions at once and one a second, each
// person their own; and the bound is no other route's.
func TestVoiceJoinQuestionBound(t *testing.T) {
	f, _ := newShareFixture(t)
	f.at(1_000)
	f.runJoins(t, []joinStep{{"old presses", "200"}})
	for i := range voiceJoinBurst {
		if got := joinAnswer(t, f.ask(t, oldJoin)); got != "204" {
			t.Fatalf("question %d: %s, want 204", i+1, got)
		}
	}
	res := f.ask(t, oldJoin)
	if got := joinAnswer(t, res); got != "429 "+schema.ErrorCodeRateLimited {
		t.Fatalf("one more: %s", got)
	}
	if res := f.callREST(t, http.MethodGet, joinPath+"?join="+oldJoin, f.tokens["ann2"], ""); joinAnswer(t, res) != unknown404 {
		t.Errorf("another person's question: %d %s", res.status, res.body)
	}
	if res := f.joinAs(t, "ann", oldJoin, true); res.status != http.StatusOK {
		t.Errorf("a rejoin after the bound: %d %s", res.status, res.body)
	}
	f.at(2_000)
	if got := joinAnswer(t, f.ask(t, oldJoin)); got != "204" {
		t.Errorf("a second later: %s, want 204", got)
	}
}

// TestVoiceJoinMalformed: refused, without a join made or repeated.
func TestVoiceJoinMalformed(t *testing.T) {
	f, _ := newCameraFixture(t)
	f.runJoins(t, []joinStep{{"old presses", "200"}})
	tests := []struct {
		name, method, path, body string
		want                     int
	}{
		{"a short join_id", http.MethodPost, joinPath, `{"join_id":"fixture"}`, 400},
		{"a rejoin of nothing", http.MethodPost, joinPath, `{"rejoin":true}`, 400},
		{"an unknown field", http.MethodPost, joinPath, `{"join_id":"fixture-join-bad-1","device":"fixture"}`, 400},
		{"no JSON", http.MethodPost, joinPath, `fixture`, 400},
		{"too much", http.MethodPost, joinPath, `{"join_id":"` + strings.Repeat("fixture", 1000) + `"}`, 413},
		{"a question about nothing", http.MethodGet, joinPath, "", 400},
		{"a question about no join", http.MethodGet, joinPath + "?join=", "", 400},
		{"a question twice", http.MethodGet, joinPath + "?join=" + oldJoin + "&join=" + newJoin, "", 400},
		{"a question with a bad join", http.MethodGet, joinPath + "?join=fixture%20join%20bad%201", "", 400},
		{"a camera from a bad join", http.MethodPost, "/v1/channels/ops/voice/camera?join=fixture", "", 400},
		{"a share from a bad join", http.MethodPost, "/v1/channels/ops/voice/share?join=fixture", "", 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := f.callREST(t, tt.method, tt.path, f.tokens["ann"], tt.body)
			if res.status != tt.want || strings.Contains(res.body, "fixture") {
				t.Errorf("%d %s, want %d and nothing repeated", res.status, res.body, tt.want)
			}
		})
	}
	f.runJoins(t, []joinStep{{"old asks", "204"}})
}

// TestVoiceJoinIsToldToNobody: no join is in a log line, an audit row, an
// answer or a presence document.
func TestVoiceJoinIsToldToNobody(t *testing.T) {
	f, _ := newCameraFixture(t)
	logs := captureLogsLocked(t)
	f.at(1_000)
	var said []string
	say := func(res wireResult) { said = append(said, res.body) }
	say(f.joinAs(t, "ann", oldJoin, false))
	say(f.joinAs(t, "ann", newJoin, false))
	say(f.joinAs(t, "ann", oldJoin, true))
	for range voiceJoinBurst + 2 {
		say(f.ask(t, oldJoin))
	}
	say(f.camera(t, http.MethodPost, "ann", "ops", "join="+oldJoin))
	say(f.camera(t, http.MethodPost, "ann", "ops", "join="+newJoin))
	say(f.callREST(t, http.MethodPost, "/v1/channels/ops/voice/share?join="+newJoin, f.tokens["ann"], ""))
	for _, who := range []string{"ann", "ann2"} {
		say(f.callREST(t, http.MethodGet, "/v1/channels/ops/voice?schema=conch.voice_presence.v3", f.tokens[who], ""))
	}
	f.sweep(t)
	for _, e := range f.audit(t) {
		said = append(said, e.Actor+" "+e.Subject+" "+e.Detail+" "+e.Sponsor)
	}
	said = append(said, logs.String())
	if !strings.Contains(logs.String(), "session issued") || !strings.Contains(logs.String(), "over the bound") || !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, `"participants"`) }) {
		t.Fatal("nothing was logged or shown: the test looks at nothing")
	}
	for _, s := range said {
		if strings.Contains(s, "fixture-join") {
			t.Errorf("a join is told: %s", s)
		}
	}
}
