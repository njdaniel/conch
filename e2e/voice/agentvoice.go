package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/njdaniel/conch/e2e/fixtures"
	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/e2e/internal/routetable"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// An agent in voice (Permissions V2 B4, issue #3248;
// docs/design/permissions-v2/03-design.md §5.2, §5.5 and §11 B4): the agent
// that `conchd agent fixture --voice-channel` provisions, against a real
// conchd and the pinned LiveKit, in a channel with people.
//
// No server lets an agent into voice yet: agentVoiceReady
// (internal/server/agent_voice.go) is a constant and false, and nothing
// configures it. So the scenario has two arms on one data directory:
//
//   - the stop: the ordinary conchd, the one every other scenario runs,
//     refuses the agent on every voice route;
//   - the rest: a conchd built for this scenario alone, from the same source
//     but for that one line (stopOverlay), lets the same agent in with the
//     same credential and the same grants. That binary is written into this
//     run's temporary folder and removed with it.
//
// Same-machine loopback only: nothing here says anything about media to a VM
// or over a LAN. Tones and files stand for microphones, lk's demo video for a
// camera and a screen: no sound device, no PipeWire, no keyboard.

const (
	agentVoiceChannel = "agent-voice"
	// stopFile and stopLine are the constant that keeps agents out of voice.
	stopFile = "internal/server/agent_voice.go"
	stopName = "agentVoiceReady"
	stopLine = "const agentVoiceReady = false"
	stopAjar = "const agentVoiceReady = true"
	stopDeny = "agents_no_voice"
	// openVersion is what the opened conchd says it is, so that a leftover of
	// a killed run cannot pass for an ordinary one.
	openVersion = "agent-voice-test"
	stopRoute   = "DELETE /v1/channels/{channel}/voice/participants/{principal_id}"
)

// stopOverlay writes into dir a copy of repo's stopFile in which stopLine says
// true, and the `go build -overlay` file that puts it in the original's place.
// The repository is not touched. gone means that the package no longer has the
// constant at all, so that an ordinary build is the one to test. Anything
// else, the line missing or there twice while the package still names the
// constant, is an error: the scenario must not run on a conchd nobody
// understands.
func stopOverlay(repo, dir string) (overlay string, gone bool, err error) {
	path := filepath.Join(repo, filepath.FromSlash(stopFile))
	src, err := os.ReadFile(path) // #nosec G304 -- the repository this run is in
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	lines := strings.Split(string(src), "\n")
	found := 0
	for i, line := range lines {
		if line == stopLine {
			lines[i] = stopAjar
			found++
		}
	}
	if found != 1 {
		named, err := packageNames(filepath.Dir(path), stopName)
		if err != nil {
			return "", false, err
		}
		if found == 0 && !named {
			return "", true, nil
		}
		return "", false, fmt.Errorf("%s has the line %q %d times, want exactly once, or no %s in the package at all", stopFile, stopLine, found, stopName)
	}
	changed := filepath.Join(dir, "agent_voice.go")
	if err := os.WriteFile(changed, []byte(strings.Join(lines, "\n")), 0o600); err != nil { // #nosec G703 -- dir is this run's own temporary folder
		return "", false, err
	}
	doc, err := json.Marshal(map[string]map[string]string{"Replace": {path: changed}})
	if err != nil {
		return "", false, err
	}
	overlay = filepath.Join(dir, "overlay.json")
	return overlay, false, os.WriteFile(overlay, doc, 0o600)
}

// packageNames reports whether the code of a Go file of dir, tests and
// comments aside, names ident.
func packageNames(dir, ident string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		return false, err
	}
	named := false
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.SkipObjectResolution)
		if err != nil {
			return false, err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == ident {
				named = true
			}
			return !named
		})
	}
	return named, nil
}

// buildAgentVoiceConchd builds the conchd of this scenario into the run's
// temporary folder and checks that `conchd version` tells it from an ordinary
// one. gone is stopOverlay's; the build is then an ordinary one.
func (h *harness) buildAgentVoiceConchd() (bin string, gone bool, err error) {
	dir, err := h.mkdir("agent-voice-build-")
	if err != nil {
		return "", false, err
	}
	overlay, gone, err := stopOverlay(h.repo, dir)
	if err != nil {
		return "", false, err
	}
	bin = filepath.Join(dir, "conchd")
	args := []string{"build", "-o", bin}
	if !gone {
		args = append(args, "-overlay", overlay, "-ldflags", "-X main.version="+openVersion)
	}
	cmd := lkit.GroupCommand(stopCtx, "go", append(args, "./cmd/conchd")...)
	cmd.Dir = h.repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", false, fmt.Errorf("go build -overlay ./cmd/conchd: %w\n%s", err, out)
	}
	for path, open := range map[string]bool{bin: !gone, h.bin.conchd: false} {
		out, err := lkit.GroupCommand(stopCtx, path, "version").CombinedOutput()
		if err != nil {
			return "", false, fmt.Errorf("conchd version: %w\n%s", err, out)
		}
		if strings.Contains(string(out), openVersion) != open {
			return "", false, fmt.Errorf("conchd version of a conchd that is opened=%v says %q; only an opened one is %s", open, strings.TrimSpace(string(out)), openVersion)
		}
	}
	return bin, gone, nil
}

// voiceFixture runs `conchd agent fixture --voice-channel` against d's data
// directory and returns the agent, having checked that the server holds the
// checked-in voice manifest with a grant in that channel and nothing else.
func (h *harness) voiceFixture(d *conchdProc, channelID int64) (*person, error) {
	dir, err := h.mkdir("agent-fixture-")
	if err != nil {
		return nil, err
	}
	credential := filepath.Join(dir, "credential")
	cmd := lkit.GroupCommand(stopCtx, h.bin.conchd, "agent", "fixture", "--data", d.dataDir,
		"--voice-channel", fmt.Sprint(channelID), "--credential-file", credential)
	cmd.Env = append(cleanEnv(), "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("conchd agent fixture: %w\n%s", err, h.redact(string(out)))
	}
	raw, err := os.ReadFile(credential) // #nosec G304 -- a path under this program's temp dir
	if err != nil {
		return nil, err
	}
	tok := strings.TrimSpace(string(raw))
	h.secret("the fixture agent's credential", tok)
	if err := h.scan("what conchd agent fixture printed", string(out)); err != nil {
		return nil, err
	}
	a := &person{token: tok, d: d, api: d.as(tok), agent: true}
	var who schema.WhoAmIResponseV1
	if err := a.api.call(http.MethodGet, "/v1/whoami", nil, &who); err != nil {
		return nil, err
	}
	if who.Kind != schema.PrincipalAgent {
		return nil, fmt.Errorf("the fixture's credential is a %s's, want an agent's", who.Kind)
	}
	a.id, a.name = who.ID, who.Name

	want, err := voiceManifest(channelID, schema.ChannelPermissionVoiceListen, schema.ChannelPermissionVoiceTalk)
	if err != nil {
		return nil, err
	}
	var got schema.GetAgentManifestResponseV1
	if err := d.operator.call(http.MethodGet, fmt.Sprintf("/v1/principals/%d/manifest", a.id), nil, &got); err != nil {
		return nil, err
	}
	m := got.Manifest
	held := schema.PutAgentManifestRequestV1{DisplayName: m.DisplayName, Tier: m.Tier, Capabilities: m.Capabilities, Channels: m.Channels}
	if !reflect.DeepEqual(held, want) || len(m.RateLimits) != 0 || len(m.Permissions) != 0 || m.Admin != nil {
		return nil, fmt.Errorf("the server holds the manifest %+v, want the checked-in %+v", m, want)
	}
	return a, nil
}

// voiceManifest is the checked-in voice manifest, granting read, post and
// voice in the one channel.
func voiceManifest(channelID int64, voice ...schema.ChannelPermission) (schema.PutAgentManifestRequestV1, error) {
	var m schema.PutAgentManifestRequestV1
	dec := json.NewDecoder(bytes.NewReader(fixtures.FixtureAgentVoiceManifest))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, fmt.Errorf("the checked-in voice manifest: %w", err)
	}
	m.Channels = []schema.ChannelGrant{{ChannelID: channelID,
		Permissions: append([]schema.ChannelPermission{schema.ChannelPermissionRead, schema.ChannelPermissionPost}, voice...)}}
	return m, nil
}

// agentVoice is the scenario.
func (l *live) agentVoice(ctx context.Context) error {
	h := l.h
	d, err := h.startConchdEnv("agentvoice", settingsOf(l.srv), livekit.EnvRoomPrefix+"=conchagentv-")
	if err != nil {
		return err
	}
	defer d.stop()
	chID, err := d.createChannel(agentVoiceChannel)
	if err != nil {
		return err
	}
	// rotations, expectRotation and the audit counts read l.d.
	on := *l
	on.d = d
	s := &agentScene{live: &on, chID: chID}
	for name, p := range map[string]**person{"av-ann": &s.ann, "av-bea": &s.bea, "av-cy": &s.cy} {
		if *p, err = h.newPersonWith(d, name, personOpts{noCLI: name != "av-ann"}, agentVoiceChannel); err != nil {
			return err
		}
	}
	if s.agent, err = h.voiceFixture(d, chID); err != nil {
		return err
	}
	h.say("ok   agent voice: conchd agent fixture --voice-channel made the agent, and the server holds exactly the checked-in voice manifest")

	bin, gone, err := h.buildAgentVoiceConchd()
	if err != nil {
		return err
	}
	if gone {
		h.say("ok   agent voice: %s is gone from %s, so the ordinary conchd is the one tested and there is no stop to check", stopName, filepath.Dir(stopFile))
	} else if err := s.stopHolds(); err != nil {
		return fmt.Errorf("the ordinary conchd: %w", err)
	}
	d.bin = bin
	if err := d.restart(); err != nil {
		return err
	}
	for _, arm := range []struct {
		name string
		fn   func(context.Context) error
	}{
		{"media", s.media},
		{"own marks", s.ownMarks},
		{"narrowed", s.narrowed},
	} {
		if err := arm.fn(ctx); err != nil {
			return fmt.Errorf("%s: %w", arm.name, err)
		}
	}
	return d.scanAudit("agentvoice")
}

// agentScene is the state of the scenario: the agent, and three people in the
// same channel.
type agentScene struct {
	*live
	chID         int64
	agent        *person
	ann, bea, cy *person
}

func (s *agentScene) path(suffix string) string {
	return "/v1/channels/" + agentVoiceChannel + "/voice" + suffix
}

// stopHolds is the ordinary conchd's arm: the agent, which holds voice.join
// and both voice grants in the channel, is refused on every voice route the
// route table has, 403 forbidden and audited agents_no_voice, while a person
// of the same channel is let in.
func (s *agentScene) stopHolds() error {
	probes := map[string]struct {
		path string
		body any
	}{
		"POST /v1/channels/{channel}/voice/session":           {s.path("/session"), nil},
		"GET /v1/channels/{channel}/voice/session":            {s.path("/session?join=fixture-join-0001"), nil},
		"GET /v1/channels/{channel}/voice":                    {s.path(""), nil},
		"POST /v1/channels/{channel}/voice/share":             {s.path("/share"), nil},
		"DELETE /v1/channels/{channel}/voice/share":           {s.path("/share"), nil},
		"POST /v1/channels/{channel}/voice/camera":            {s.path("/camera"), nil},
		"DELETE /v1/channels/{channel}/voice/camera":          {s.path("/camera"), nil},
		"POST /v1/channels/{channel}/voice/companion":         {s.path("/companion"), schema.VoiceCompanionRequestV1{Publish: schema.VoiceCompanionPublishScreen, Subscribe: true}},
		"DELETE /v1/channels/{channel}/voice/companion":       {s.path("/companion"), nil},
		"PUT /v1/channels/{channel}/voice/companion/audio":    {s.path("/companion/audio"), schema.VoiceCompanionAudioRequestV1{Scope: schema.VoiceShareAudioScopeApplication}},
		"DELETE /v1/channels/{channel}/voice/companion/audio": {s.path("/companion/audio"), nil},
		"POST /v1/channels/{channel}/voice/transmit":          {s.path("/transmit"), schema.VoiceTransmitReportV1{State: schema.VoiceTransmitStateStarted}},
		"PUT /v1/channels/{channel}/voice/presence-state":     {s.path("/presence-state"), schema.VoicePresenceStateV1{ParticipantSID: "PA_x", Revision: 1}},
		"GET /v1/voice/ws":                                    {"/v1/voice/ws?channel=" + url.QueryEscape(agentVoiceChannel), nil},
		"GET /v1/voice/occupancy":                             {"/v1/voice/occupancy", nil},
		"GET /v1/voice/occupancy/ws":                          {"/v1/voice/occupancy/ws", nil},
		"GET /v1/voice/preferences":                           {"/v1/voice/preferences", nil},
		"PUT /v1/voice/preferences":                           {"/v1/voice/preferences", schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{}}},
	}
	mute := s.path(fmt.Sprintf("/participants/%d/mute", s.ann.id))
	managers := map[string]string{
		"PUT /v1/channels/{channel}/voice/participants/{principal_id}/mute":    mute,
		"DELETE /v1/channels/{channel}/voice/participants/{principal_id}/mute": mute,
		"GET /v1/channels/{channel}/voice/mutes":                               s.path("/mutes"),
	}
	table, err := routetable.Read(s.h.repo)
	if err != nil {
		return err
	}
	asked, mutes := 0, 0
	for _, r := range table {
		// Removing somebody else from voice is a manager's, and never was an
		// agent's; the stop has nothing to do with it.
		if !strings.Contains(r.Text+"/", "/voice/") || r.Text == stopRoute {
			continue
		}
		// So is muting somebody for everyone (#2631): the agent is refused
		// there as on every manager's route, not for the stop's reason.
		if path, ok := managers[r.Text]; ok {
			status, data, err := s.agent.api.do(r.Method, path, nil)
			if err != nil {
				return err
			}
			var e schema.Error
			_ = json.Unmarshal(data, &e)
			if status != http.StatusForbidden || e.Code != "forbidden" {
				return fmt.Errorf("%s answered the agent %d %q, want 403 forbidden: it is a manager's", r.Text, status, e.Code)
			}
			mutes++
			continue
		}
		p, ok := probes[r.Text]
		if !ok {
			return fmt.Errorf("%s is a voice route this check does not ask", r.Text)
		}
		status, data, err := s.agent.api.do(r.Method, p.path, p.body)
		if err != nil {
			return err
		}
		var e schema.Error
		_ = json.Unmarshal(data, &e)
		if status != http.StatusForbidden || e.Code != "forbidden" {
			return fmt.Errorf("%s answered the agent %d %q, want 403 forbidden: a conchd nobody opened lets an agent into voice", r.Text, status, e.Code)
		}
		if err := s.denied(r.Text); err != nil {
			return err
		}
		asked++
	}
	if asked != len(probes) {
		return fmt.Errorf("asked %d voice routes, want all %d", asked, len(probes))
	}
	if mutes != len(managers) {
		return fmt.Errorf("asked %d of the managers' mute routes, want all %d", mutes, len(managers))
	}
	// Control: voice itself works on this server, for a person.
	if _, err := s.h.session(s.ann, agentVoiceChannel); err != nil {
		return fmt.Errorf("control: %w", err)
	}
	s.h.say("ok   agent voice, the stop: the ordinary conchd refused the agent on each of %d voice routes, 403 forbidden and audited %s, with voice.join, voice_listen and voice_talk in its manifest; a person of the channel was let in", asked, stopDeny)
	return nil
}

// denied requires an access_denied row of the agent for the route, with the
// stop's reason.
func (s *agentScene) denied(route string) error {
	rows, err := s.d.auditRows("access_denied")
	if err != nil {
		return err
	}
	actor := fmt.Sprintf("principal:%d", s.agent.id)
	for _, e := range rows {
		if e.Actor == actor && e.Subject == route && strings.HasSuffix(e.Detail, "reason="+stopDeny) {
			return nil
		}
	}
	return fmt.Errorf("%s: no access_denied row of the agent with reason=%s", route, stopDeny)
}

// joinLK joins as p with lk, subscribed to everything, with silence for a
// microphone and the demo video as a camera that waits for its claim.
func (s *agentScene) joinLK(p *person) (*lkit.Headless, *trackFilter, string, error) {
	sess, err := s.h.session(p, agentVoiceChannel)
	if err != nil {
		return nil, nil, "", err
	}
	room := sess.Rooms[0].Room
	f := newTrackFilter(true, sources(map[string]uint64{"demo": lkSourceCamera}))
	hl, err := s.h.startLK(s.lkBin, strings.TrimPrefix(s.srv.WSURL, "ws://"), sess.Rooms[0].Token, f.Filter,
		"--auto-subscribe", "--publish-demo", "--publish", s.ogg)
	if err != nil {
		return nil, nil, "", err
	}
	if err := s.lkWaitHas(p.name, room, identity(p.id), hl); err != nil {
		return nil, nil, "", err
	}
	select {
	case <-f.Held():
	case <-time.After(30 * time.Second):
		return nil, nil, "", fmt.Errorf("%s's lk did not try to publish its camera within 30 s", p.name)
	}
	return hl, f, room, nil
}

// showCamera claims p's camera on the route a browser uses, once conchd has
// seen p's connection, and lets the waiting lk publish it.
func (s *agentScene) showCamera(p *person, hl *lkit.Headless, f *trackFilter, room string) error {
	if err := s.cameraOnceSeen(p); err != nil {
		return err
	}
	if err := waitFor("LiveKit to let "+p.name+" publish a camera", 20*time.Second, func() (bool, string) {
		_, part, saw := s.lkHasIdentity(room, identity(p.id))
		return checkPublishPermission(part.Permission, false, true) == nil, saw
	}); err != nil {
		return err
	}
	f.Release()
	return waitForOrFail("LiveKit to list "+p.name+"'s camera", 45*time.Second, func() (bool, string, error) {
		_, part, saw := s.lkHasIdentity(room, identity(p.id))
		_, cam := lkTrack(part, "CAMERA", lkSourceCamera)
		if !cam && hl.Exited() {
			return false, "", errors.New("lk exited: " + hl.Tail())
		}
		return cam, saw, nil
	})
}

// cameraOnceSeen claims p's camera, retried while conchd has not seen p's
// connection yet.
func (s *agentScene) cameraOnceSeen(p *person) error {
	return waitForOrFail(p.name+"'s camera claim", 20*time.Second, func() (bool, string, error) {
		_, status, code, err := claimCamera(p, agentVoiceChannel, "")
		if err != nil {
			return false, "", err
		}
		if status == http.StatusConflict && code == schema.ErrorCodeVoiceNoSession {
			return false, code, nil
		}
		if status != http.StatusOK {
			return false, "", fmt.Errorf("status %d code %q", status, code)
		}
		return true, "", nil
	})
}

// receives waits until lk, joined as who, was given each of the sources of
// the participant from.
func receives(who string, hl *lkit.Headless, from string, want ...string) error {
	return waitForOrFail(who+" to receive "+strings.Join(want, " and ")+" from "+from, 45*time.Second, func() (bool, string, error) {
		got := hl.LogLines("track subscribed", `"participant": "`+from+`"`)
		each := make([]string, len(want))
		for i, w := range want {
			each[i] = `"source": "` + w + `",`
		}
		if lkit.ContainsAll(got, each...) {
			return true, "", nil
		}
		if hl.Exited() {
			return false, "", errors.New("lk exited: " + hl.Tail())
		}
		return false, fmt.Sprintf("%d subscriptions of it", len(got)), nil
	})
}

// hears waits for listener to hear each tone of want, then checks two whole
// seconds of what it plays: those tones, each from its own speaker, and
// nobody else.
func hears(what string, listener *voiceClient, want map[string]int) error {
	if err := playbackReady(listener, what, time.Now(), want); err != nil {
		return err
	}
	from := time.Now()
	to, err := listener.waitStats(2, from)
	if err != nil {
		return err
	}
	return listener.heard(what, from, to, 2, want)
}

// speaks holds talker's key while listener is checked to hear it.
func speaks(what string, talker, listener *voiceClient) error {
	asked := time.Now()
	if err := talker.say("down"); err != nil {
		return err
	}
	if _, err := talker.wait("transmitting after down", 15*time.Second, asked, transmittingIs(true)); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := hears(what, listener, map[string]int{identity(talker.who.id): talker.tone}); err != nil {
		return err
	}
	asked = time.Now()
	if err := talker.say("up"); err != nil {
		return err
	}
	_, err := talker.wait("not transmitting after up", 15*time.Second, asked, transmittingIs(false))
	return err
}

// screenLabel is how conch-voice's stats write p's companion's identity
// (playback.go): '.' becomes '?'.
func screenLabel(p *person) string { return identity(p.id) + "?screen" }

// talkers starts conch-voice as ann and as the agent, each with a tone of its
// own for a microphone.
func (s *agentScene) talkers() (ann, agent *voiceClient, err error) {
	if s.agent.cli, err = s.h.newConchUser(s.d.baseURL, s.agent.token); err != nil {
		return nil, nil, err
	}
	start := func(p *person, tone int) *voiceClient {
		if err != nil {
			return nil
		}
		started := time.Now()
		var c *voiceClient
		if c, err = s.startVoiceClient(p, agentVoiceChannel, fmt.Sprintf("tone:%d", tone), tone); err != nil {
			return nil
		}
		if _, err = c.wait("connected", 60*time.Second, started, connectionConnected); err != nil {
			return nil
		}
		_, err = c.wait("ready to talk", 30*time.Second, started, readyToTalk)
		return c
	}
	ann, agent = start(s.ann, toneAnn), start(s.agent, toneBen)
	return ann, agent, err
}

// media: the agent and people talk to each other and see each other's camera
// and share, and the agent is marked while it is there.
func (s *agentScene) media(ctx context.Context) error {
	h := s.h
	dir, err := h.mkdir("agent-voice-")
	if err != nil {
		return err
	}
	shareAudio := filepath.Join(dir, "share-audio.ogg")
	if err := writePlaybackTone(shareAudio, 300); err != nil {
		return err
	}
	beaLK, beaGate, room, err := s.joinLK(s.bea)
	if err != nil {
		return err
	}
	defer beaLK.Stop()
	if err := s.showCamera(s.bea, beaLK, beaGate, room); err != nil {
		return err
	}

	var annVoice, agentVoice *voiceClient
	if s.voiceBin == "" {
		h.say("SKIP agent voice, tones: %s", s.voiceSkip)
	} else {
		if annVoice, agentVoice, err = s.talkers(); err != nil {
			return err
		}
		if err := speaks("the agent talking", agentVoice, annVoice); err != nil {
			return err
		}
		if err := speaks("a person talking", annVoice, agentVoice); err != nil {
			return err
		}
		h.say("ok   agent voice: the agent joined and talked, and a person heard its tone (%d Hz); a person talked, and the agent heard theirs (%d Hz)", toneBen, toneAnn)
	}
	beaShare, _, _, err := s.publishPlaybackShare(s.bea, agentVoiceChannel, room, shareAudio)
	if err != nil {
		return err
	}
	defer beaShare.Stop()
	if agentVoice != nil {
		if err := hears("a person's share", agentVoice, map[string]int{screenLabel(s.bea): toneShare}); err != nil {
			return err
		}
		if err := stopPlaybackVoice(ctx, agentVoice); err != nil {
			return err
		}
	}

	// The agent again, on lk, which is given video as well.
	agentLK, agentGate, agentRoom, err := s.joinLK(s.agent)
	if err != nil {
		return err
	}
	defer agentLK.Stop()
	if agentRoom != room {
		return errors.New("the agent was given another room than the people")
	}
	// The camera first: while it waits, the relay passes nothing of lk's on,
	// so nothing would be subscribed, and lk gives up after ten seconds.
	if err := s.showCamera(s.agent, agentLK, agentGate, room); err != nil {
		return err
	}
	if err := receives("the agent", agentLK, identity(s.bea.id), "MICROPHONE", "CAMERA"); err != nil {
		return err
	}
	if err := receives("the agent", agentLK, identity(s.bea.id)+".screen", "SCREEN_SHARE", "SCREEN_SHARE_AUDIO"); err != nil {
		return err
	}
	h.say("ok   agent voice: the agent was given a person's microphone, camera, share and the share's sound (tone checked: %v)", agentVoice != nil)

	if err := receives("a person", beaLK, identity(s.agent.id), "MICROPHONE", "CAMERA"); err != nil {
		return err
	}
	// One share at a time, so that the tone ann hears next is the agent's.
	if err := s.bea.api.call(http.MethodDelete, s.path("/share"), nil, nil); err != nil {
		return err
	}
	beaShare.Stop()
	agentShare, _, _, err := s.publishPlaybackShare(s.agent, agentVoiceChannel, room, shareAudio)
	if err != nil {
		return err
	}
	defer agentShare.Stop()
	if err := receives("a person", beaLK, identity(s.agent.id)+".screen", "SCREEN_SHARE", "SCREEN_SHARE_AUDIO"); err != nil {
		return err
	}
	if annVoice != nil {
		if err := hears("the agent's share", annVoice, map[string]int{screenLabel(s.agent): toneShare}); err != nil {
			return err
		}
	}
	h.say("ok   agent voice: the agent claimed a camera and a share on the claim routes and published both; a person was given the camera, the share and its sound (tone checked: %v)", annVoice != nil)

	if err := s.isMarked(ctx, room); err != nil {
		return err
	}
	// It lets go on the routes it claimed on. A camera left claimed would be
	// granted to its next connection at once.
	if err := s.agent.api.call(http.MethodDelete, s.path("/share"), nil, nil); err != nil {
		return err
	}
	if err := stopCamera(s.agent.api, agentVoiceChannel, ""); err != nil {
		return err
	}
	// Gone before the next arm, which counts what is told of its connection.
	agentShare.Leave()
	agentLK.Leave()
	if err := s.lkWaitGone("the agent", room, identity(s.agent.id), 30*time.Second); err != nil {
		return err
	}
	if annVoice != nil {
		return stopPlaybackVoice(ctx, annVoice)
	}
	return nil
}

// isMarked checks the marks of an agent (03-design.md §5.2) while the agent
// and its companion are connected beside bea: LiveKit's own account, what
// another participant is told, and the channel's member list.
func (s *agentScene) isMarked(ctx context.Context, room string) error {
	sess, err := s.h.session(s.cy, agentVoiceChannel)
	if err != nil {
		return err
	}
	watcher, err := s.kaDial(ctx, "a person who looks", sess.Rooms[0].Token)
	if err != nil {
		return err
	}
	defer watcher.Close()
	for _, c := range []struct {
		who  *person
		name string
	}{
		{s.agent, identity(s.agent.id)},
		{s.agent, identity(s.agent.id) + ".screen"},
		{s.bea, identity(s.bea.id)},
	} {
		want := c.who.marks()
		api, n, err := s.lkParticipant(room, c.name)
		if err != nil {
			return err
		}
		if n != 1 || api.Name != want.name || !sameAttrs(api.Attributes, want.attributes) {
			return fmt.Errorf("LiveKit lists %s %d times, with name %q and attributes %v; want once, %q and %v", c.name, n, api.Name, api.Attributes, want.name, want.attributes)
		}
		var told participantInfo
		if err := waitFor("a participant to be told of "+c.name, 15*time.Second, func() (bool, string) {
			p, ok := watcher.latest(c.name)
			told = p
			return ok, "not told yet"
		}); err != nil {
			return err
		}
		if told.Name != want.name || !sameAttrs(told.Attributes, want.attributes) {
			return fmt.Errorf("a participant was told that %s is %q with attributes %v, want %q and %v", c.name, told.Name, told.Attributes, want.name, want.attributes)
		}
	}
	var doc schema.ListChannelMembersResponseV1
	if err := s.ann.api.call(http.MethodGet, "/v1/channels/"+agentVoiceChannel+"/members", nil, &doc); err != nil {
		return err
	}
	kinds := map[int64]schema.PrincipalKind{}
	for _, m := range doc.Members {
		kinds[m.PrincipalID] = m.Kind
	}
	if kinds[s.agent.id] != schema.PrincipalAgent || kinds[s.bea.id] != schema.PrincipalHuman {
		return fmt.Errorf("the member list says kind %q of the agent and %q of a person", kinds[s.agent.id], kinds[s.bea.id])
	}
	marks := s.agent.marks()
	s.h.say("ok   agent voice: the agent and its companion are named %q with attributes %v in LiveKit's list and in what another participant is told, the member list says kind=agent, and a person has no mark", marks.name, marks.attributes)
	return nil
}

// dial connects p, signalling only, on a session it asks conchd for.
func (s *agentScene) dial(ctx context.Context, p *person) (*markConn, schema.VoiceRoomGrant, error) {
	sess, err := s.h.session(p, agentVoiceChannel)
	if err != nil {
		return nil, schema.VoiceRoomGrant{}, err
	}
	c, err := s.kaDial(ctx, p.name, sess.Rooms[0].Token)
	return c, sess.Rooms[0], err
}

// ownMarks: with the tokens conchd issues it, the agent cannot change what
// marks it (KA2), and its second connection takes the first one's place
// (KA3).
func (s *agentScene) ownMarks(ctx context.Context) error {
	watcher, _, err := s.dial(ctx, s.cy)
	if err != nil {
		return err
	}
	defer watcher.Close()
	first, grant, err := s.dial(ctx, s.agent)
	if err != nil {
		return err
	}
	defer first.Close()
	claims, err := decodeLKClaims(grant.Token)
	if err != nil {
		return err
	}
	id := identity(s.agent.id)
	// The barrier is conchd's own: a camera claim has LiveKit change what the
	// connection may publish.
	refused, told, err := s.keepsItsMarks(ctx, marked{conn: first, room: grant.Room, identity: id, metadata: claims.Metadata, tokenMarks: s.agent.marks()}, watcher, func() error {
		return s.cameraOnceSeen(s.agent)
	})
	if err != nil {
		return err
	}
	if err := s.ownMarksAtConnect(ctx, grant.Token, http.StatusUnauthorized); err != nil {
		return err
	}
	s.h.say("ok   agent voice: LiveKit refused the agent's own changes of %s, and to connect with marks of its own; nothing had changed in any of the %d times a participant was told of it", strings.Join(refused, ", "), told)

	second, leave, took, err := s.replaces(grant.Room, id, first, func() (*markConn, error) {
		c, g, err := s.dial(ctx, s.agent)
		if err == nil && g.Room != grant.Room {
			c.Close()
			return nil, errors.New("the second session names another room")
		}
		return c, err
	})
	if err != nil {
		return err
	}
	defer second.Close()
	s.h.say("ok   agent voice: the agent's second connection replaced its first, which was told to leave (reason %d, DUPLICATE_IDENTITY) and closed within %s", leave.reason, took.Round(time.Millisecond))
	return stopCamera(s.agent.api, agentVoiceChannel, "")
}

// putManifest writes the fixture's manifest with only these voice grants, as
// the owner.
func (s *agentScene) putManifest(voice ...schema.ChannelPermission) error {
	m, err := voiceManifest(s.chID, voice...)
	if err != nil {
		return err
	}
	return s.d.operator.call(http.MethodPut, fmt.Sprintf("/v1/principals/%d/manifest", s.agent.id), m, nil)
}

// hold connects the agent, and its companion and its viewer when with is set,
// and returns every token it then has for the room: conchd's, and those
// LiveKit sent on each connection.
func (s *agentScene) hold(ctx context.Context, with bool) ([]heldTokens, string, error) {
	h := s.h
	conn, grant, err := s.dial(ctx, s.agent)
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()
	refreshed := func(who string, c *markConn) (heldTokens, error) {
		err := waitFor(who+": LiveKit's own token", 30*time.Second, func() (bool, string) { return len(c.refreshes()) >= 1, "none yet" })
		hd := heldTokens{who: who + " (LiveKit's)"}
		for _, r := range c.refreshes() {
			hd.tokens = append(hd.tokens, r.token)
		}
		return hd, err
	}
	hd, err := refreshed("the agent", conn)
	if err != nil {
		return nil, "", err
	}
	all := []heldTokens{{who: "the agent (conchd's)", tokens: []string{grant.Token}}, hd}
	if !with {
		return all, grant.Room, nil
	}
	for who, publish := range map[string]schema.VoiceCompanionPublish{"its companion": schema.VoiceCompanionPublishScreen, "its viewer": schema.VoiceCompanionPublishNone} {
		resp, err := h.mustCompanion(s.agent, schema.VoiceCompanionRequestV1{Publish: publish, Subscribe: true}, agentVoiceChannel)
		if err != nil {
			return nil, "", err
		}
		c, err := s.kaDial(ctx, who, resp.Token)
		if err != nil {
			return nil, "", err
		}
		hd, err := refreshed(who, c)
		c.Close()
		if err != nil {
			return nil, "", err
		}
		all = append(all, heldTokens{who: who + " (conchd's)", tokens: []string{resp.Token}}, hd)
	}
	return all, grant.Room, nil
}

// loses runs narrow, a change of the agent's manifest, and requires the room
// to rotate for it and none of the tokens held for the old room to admit to
// anything, with a person already in the new one. It returns how many.
func (s *agentScene) loses(ctx context.Context, what string, all []heldTokens, oldRoom string, narrow func() error) (int, error) {
	n, err := s.tokensAdmitted(ctx, all)
	if err != nil {
		return 0, err
	}
	before, err := s.rotations()
	if err != nil {
		return 0, err
	}
	if err := narrow(); err != nil {
		return 0, err
	}
	if err := s.expectRotation(what, before, fmt.Sprintf("channel:%d", s.chID), store.VoiceRotateAgentManifest, 30*time.Second); err != nil {
		return 0, err
	}
	inNew, grant, err := s.dial(ctx, s.cy)
	if err != nil {
		return 0, err
	}
	defer inNew.Close()
	if grant.Room == oldRoom {
		return 0, errors.New("a person was given the old room after the rotation")
	}
	refused, err := s.tokensRefused(ctx, all, grant.Room, inNew)
	if err != nil {
		return 0, err
	}
	// Refused for the room and not for its age: an expired token would show
	// nothing.
	for answer := range refused {
		if !strings.Contains(answer, "requested room does not exist") {
			return 0, fmt.Errorf("a token held for the old room was refused with %s, want because the room is gone", answer)
		}
	}
	return n, nil
}

// narrowed: each loss of a voice grant from the agent's manifest rotates the
// room, and nothing it held gets it into the new one (KA4).
func (s *agentScene) narrowed(ctx context.Context) error {
	all, room, err := s.hold(ctx, true)
	if err != nil {
		return err
	}
	n, err := s.loses(ctx, "voice_talk taken from the agent", all, room, func() error {
		return s.putManifest(schema.ChannelPermissionVoiceListen)
	})
	if err != nil {
		return err
	}
	s.h.say("ok   agent voice: taking voice_talk from the agent's manifest rotated the room (reason=%s); %d tokens it held, conchd's and LiveKit's own, each admitted before and none after", store.VoiceRotateAgentManifest, n)

	// Listening is what it has left, in the new room.
	all, room, err = s.hold(ctx, false)
	if err != nil {
		return err
	}
	if claims, err := decodeLKClaims(all[0].tokens[0]); err != nil {
		return err
	} else if claims.Video["canPublish"] != false || claims.Video["canSubscribe"] != true {
		return fmt.Errorf("the agent's session without voice_talk: canPublish=%v canSubscribe=%v, want false and true", claims.Video["canPublish"], claims.Video["canSubscribe"])
	}
	if err := expectRefusal("a camera without voice_talk", s.agent.api, http.MethodPost, s.path("/camera"), http.StatusForbidden, "forbidden"); err != nil {
		return err
	}
	n, err = s.loses(ctx, "voice_listen taken from the agent", all, room, func() error { return s.putManifest() })
	if err != nil {
		return err
	}
	if err := expectRefusal("a session without a voice grant", s.agent.api, http.MethodPost, s.path("/session"), http.StatusForbidden, "forbidden"); err != nil {
		return err
	}
	s.h.say("ok   agent voice: it could then listen and not publish; taking voice_listen as well rotated the room again, %d more tokens were refused, and conchd gave it no session", n)
	return nil
}
