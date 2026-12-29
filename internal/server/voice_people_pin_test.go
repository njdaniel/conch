package server

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// voicePeopleGoldenPath is what every voice route answers a person, recorded
// at 69193e1a, before agents had a branch in them (issue #3242): the status,
// the body, the claims of every token as signed (their JSON, in order), the
// requests that reached LiveKit, with the permission each UpdateParticipant
// carried, and the audit rows. It opens no socket. A person's voice must
// not change with that branch, so a difference here is a fault, not a reason
// to record again. Only a change that means to change a person's voice
// regenerates it: CONCH_UPDATE_VOICE_GOLDEN=1 go test -run
// TestVoiceAnswersForPeopleArePinned ./internal/server.
const voicePeopleGoldenPath = "testdata/voice-people-golden.txt"

// voicePin is one line-by-line transcript of requests made on a fixture.
type voicePin struct {
	t   *testing.T
	f   *presenceFixture
	out *strings.Builder
}

var (
	pinToken  = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.([A-Za-z0-9_-]+)\.[A-Za-z0-9_-]+`)
	pinRoom   = regexp.MustCompile(`conch-[a-z2-7]{26}`)
	pinTime   = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z`)
	pinNumber = regexp.MustCompile(`"(nbf|exp)":\d+`)
	pinRandom = regexp.MustCompile(`"(jti|metadata|epoch|snapshot_id)":"[^"]+"`)
)

// pinned is s with each token replaced by its claims and everything random or
// taken from the wall clock replaced by its name.
func pinned(t *testing.T, s string) string {
	t.Helper()
	s = pinToken.ReplaceAllStringFunc(s, func(tok string) string {
		raw, err := base64.RawURLEncoding.DecodeString(pinToken.FindStringSubmatch(tok)[1])
		if err != nil {
			t.Fatalf("decode token claims: %v", err)
		}
		return "<" + string(raw) + ">"
	})
	s = pinRoom.ReplaceAllString(s, "ROOM")
	s = pinTime.ReplaceAllString(s, "TIME")
	s = pinNumber.ReplaceAllString(s, `"$1":N`)
	return pinRandom.ReplaceAllString(s, `"$1":"R"`)
}

// do sends one request as who and records the answer, the LiveKit requests
// it made and the audit rows it wrote.
func (p voicePin) do(who, method, path, body string) {
	p.t.Helper()
	p.f.lk.mu.Lock()
	calls, updates := len(p.f.lk.log), len(p.f.lk.updates)
	p.f.lk.mu.Unlock()
	rows := len(p.f.audit(p.t))
	rec := p.f.do(p.t, method, path, p.f.tokens[who], body)
	fmt.Fprintf(p.out, "%s %s %s %s\n  %d %s\n", who, method, path, body, rec.Code, strings.TrimSpace(pinned(p.t, rec.Body.String())))
	p.f.lk.mu.Lock()
	for _, c := range p.f.lk.log[calls:] {
		fmt.Fprintf(p.out, "  livekit %s %s", c.method, c.identity)
		if c.method == "UpdateParticipant" {
			// The fake records the call and its permission together.
			u := p.f.lk.updates[updates]
			updates++
			fmt.Fprintf(p.out, " publish=%v subscribe=%v sources=%v", u.canPublish, u.canSubscribe, u.sources)
		}
		fmt.Fprintln(p.out)
	}
	p.f.lk.mu.Unlock()
	for _, e := range p.f.audit(p.t)[rows:] {
		fmt.Fprintf(p.out, "  audit %s %s %s %s\n", e.Actor, e.Action, e.Subject, pinned(p.t, e.Detail))
	}
}

// every sends one request to each voice route a member of ops may call.
func (p voicePin) every(who string) {
	p.t.Helper()
	const ops = "/v1/channels/ops/voice"
	for _, r := range [][3]string{
		{http.MethodPost, ops + "/session", ""},
		{http.MethodGet, ops, ""},
		{http.MethodGet, "/v1/voice/occupancy", ""},
		{http.MethodPost, ops + "/share", ""},
		{http.MethodPost, ops + "/camera", ""},
		{http.MethodPost, ops + "/companion", companionViewerBody},
		{http.MethodPost, ops + "/companion", companionScreen},
		{http.MethodPost, ops + "/companion", companionPublish},
		{http.MethodPost, ops + "/companion", `{"publish":"none","subscribe":false}`},
		{http.MethodPost, ops + "/companion", `{`},
		{http.MethodPut, ops + "/companion/audio", `{"scope":"system_excluding_call"}`},
		{http.MethodDelete, ops + "/companion/audio", ""},
		{http.MethodDelete, ops + "/companion", ""},
		{http.MethodPost, ops + "/transmit", `{"state":"started"}`},
		{http.MethodPost, ops + "/transmit", `{"state":"stopped"}`},
		{http.MethodPut, ops + "/presence-state", `{"participant_sid":"PA_mic","revision":1}`},
		{http.MethodDelete, ops + "/camera", ""},
		{http.MethodDelete, ops + "/share", ""},
		{http.MethodGet, "/v1/voice/preferences", ""},
		{http.MethodPut, "/v1/voice/preferences", `{}`},
	} {
		p.do(who, r[0], r[1], r[2])
	}
}

// TestVoiceAnswersForPeopleArePinned walks every voice route as people of
// each kind and compares the whole transcript with the recorded one: on a
// server that lets no agent into voice, as New makes it, and on one that
// does.
func TestVoiceAnswersForPeopleArePinned(t *testing.T) {
	for _, agents := range []bool{false, true} {
		t.Run(fmt.Sprintf("agents let in %v", agents), func(t *testing.T) { voicePeoplePinned(t, agents) })
	}
}

func voicePeoplePinned(t *testing.T, agents bool) {
	var out strings.Builder
	media := []schema.Permission{schema.PermShareScreen, schema.PermUseCamera}
	scenarios := []struct {
		name string
		run  func(t *testing.T) voicePin
		who  []string
	}{
		{"in voice", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			return voicePin{t, f, &out}
		}, []string{"ann", "bob", "root", "dora", ""}},
		{"not in voice yet", func(t *testing.T) voicePin {
			return voicePin{t, newPresenceFixture(t, presenceOpts{auth: AuthRequired}), &out}
		}, []string{"ann"}},
		{"voice braked", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			f.brake(t, "ann")
			return voicePin{t, f, &out}
		}, []string{"ann"}},
		{"cells off", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			f.setCells(t, append(media, schema.PermUseVoice), schema.PermissionRoleMember)
			return voicePin{t, f, &out}
		}, []string{"ann"}},
		{"share and camera cells off", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			f.setCells(t, media, schema.PermissionRoleMember)
			return voicePin{t, f, &out}
		}, []string{"ann"}},
		{"not configured", func(t *testing.T) voicePin {
			return voicePin{t, newPresenceFixture(t, presenceOpts{auth: AuthRequired, unconfigured: true}), &out}
		}, []string{"ann", "bob"}},
		{"auth off", func(t *testing.T) voicePin {
			return voicePin{t, newPresenceFixture(t, presenceOpts{auth: AuthOff}), &out}
		}, []string{""}},
		{"archived", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			if res := f.putArchived(t, true); res.status != http.StatusOK {
				t.Fatalf("archive = %d %s", res.status, res.body)
			}
			return voicePin{t, f, &out}
		}, []string{"ann"}},
		{"livekit down", func(t *testing.T) voicePin {
			f, _ := newCameraFixture(t)
			f.lk.mu.Lock()
			f.lk.createStatus, f.lk.updateStatus, f.lk.listStatus, f.lk.getStatus = 500, 500, 500, 500
			f.lk.mu.Unlock()
			return voicePin{t, f, &out}
		}, []string{"ann"}},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			fmt.Fprintf(&out, "== %s\n", sc.name)
			p := sc.run(t)
			p.f.srv.agentVoice = agents
			for _, who := range sc.who {
				p.every(who)
			}
		})
	}
	if os.Getenv("CONCH_UPDATE_VOICE_GOLDEN") == "1" && !agents {
		if err := os.WriteFile(voicePeopleGoldenPath, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(voicePeopleGoldenPath)
	if err != nil {
		t.Fatal(err)
	}
	got, want := strings.Split(out.String(), "\n"), strings.Split(string(raw), "\n")
	for i := range max(len(got), len(want)) {
		g, w := "", ""
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			t.Fatalf("a person's voice changed at line %d of %s:\n got %s\nwant %s", i+1, voicePeopleGoldenPath, g, w)
		}
	}
}
