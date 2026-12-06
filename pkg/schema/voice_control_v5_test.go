package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// voiceControlV5Dir is the fixture directory for v5's share-sound selection
// (issue #2557).
const voiceControlV5Dir = "voice-control-v5"

// voiceControlV5Hello is the hello of a helper that offers v1 to v5.
const voiceControlV5Hello = "event-hello-v1-to-v5.json"

func readVoiceControlV5Fixture(t voiceControlReporter, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", voiceControlV5Dir, filepath.FromSlash(name))) // #nosec G304 -- a fixture name from this package's own tables
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// voiceControlV5Golden is every v5 shape of its own, with its type. The
// carried start is checked by TestVoiceControlV5CarriesV4.
var voiceControlV5Golden = []struct {
	file  string
	event bool
	new   func() any
}{
	{file: "command-set-share-audio-window.json", new: func() any { return new(VoiceControlSetShareAudioV5) }},
	{file: "command-set-share-audio-app.json", new: func() any { return new(VoiceControlSetShareAudioV5) }},
	{file: "command-set-share-audio-application.json", new: func() any { return new(VoiceControlSetShareAudioV5) }},
	{file: "command-set-share-audio-system.json", new: func() any { return new(VoiceControlSetShareAudioV5) }},
	{file: "command-set-share-audio-stop.json", new: func() any { return new(VoiceControlSetShareAudioV5) }},
	{file: "event-state-share-audio-off.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-app.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-app-silent.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-system.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-no-match.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-ambiguous.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-nothing-playing.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
	{file: "event-state-share-audio-unavailable.json", event: true, new: func() any { return new(VoiceControlStateV5) }},
}

func TestVoiceControlV5GoldenFixtures(t *testing.T) {
	for _, tt := range voiceControlV5Golden {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, voiceControlV5Dir+"/"+tt.file, tt.new)
			compact := compactVoiceControlFixture(t, readVoiceControlV5Fixture(t, tt.file))
			var msg VoiceControlMessage
			if tt.event {
				ev, err := ParseVoiceControlEventV5(compact)
				if err != nil || ev.State == nil {
					t.Fatalf("the owner's reader refuses it: %v", err)
				}
				msg = ev.State
			} else {
				cmd, err := ParseVoiceControlCommandV5(compact)
				if err != nil || cmd.SetShareAudio == nil {
					t.Fatalf("the helper's reader refuses it: %v", err)
				}
				msg = cmd.SetShareAudio
			}
			line, err := MarshalVoiceControlLine(msg)
			if err != nil {
				t.Fatal(err)
			}
			if want := append(compact, '\n'); !bytes.Equal(line, want) {
				t.Errorf("written as\n%s\nwant\n%s", line, want)
			}
		})
	}
}

// TestVoiceControlV5CarriesV4: every v4 message but set_share_audio and state
// is read in v5 by the v4 rules, under v5's name.
func TestVoiceControlV5CarriesV4(t *testing.T) {
	start := strings.ReplaceAll(string(readVoiceControlV4Fixture(t, "command-start-channel.json")), VoiceControlSchemaV4, VoiceControlSchemaV5)
	if string(readVoiceControlV5Fixture(t, "command-start-channel.json")) != start {
		t.Error("command-start-channel.json is not v4's start with the schema name changed")
	}
	cmd, err := ParseVoiceControlCommandV5(compactVoiceControlFixture(t, []byte(start)))
	if err != nil || cmd.Carried.Start == nil || cmd.Kind() != VoiceControlCommandV4Start || cmd.ID() != 1 {
		t.Fatalf("the v5 start is not read as v4's: %+v %v", cmd, err)
	}
	for _, name := range []string{"command-start-call.json", "command-set-diagnostics.json", "command-get-call-quality.json", "command-set-mute.json", "command-set-share-audio-mute.json"} {
		line := bytes.ReplaceAll(compactVoiceControlFixture(t, readVoiceControlV4Fixture(t, name)), []byte(VoiceControlSchemaV4), []byte(VoiceControlSchemaV5))
		cmd, err := ParseVoiceControlCommandV5(line)
		if err != nil || cmd.SetShareAudio != nil || cmd.Kind() == "" {
			t.Errorf("%s in v5: %+v %v", name, cmd, err)
		}
	}
	for _, name := range []string{"event-ack.json", "event-levels.json", "event-gate-event.json", "event-call-quality.json", "event-protocol-error.json"} {
		line := bytes.ReplaceAll(compactVoiceControlFixture(t, readVoiceControlV4Fixture(t, name)), []byte(VoiceControlSchemaV4), []byte(VoiceControlSchemaV5))
		ev, err := ParseVoiceControlEventV5(line)
		if err != nil || ev.State != nil || ev.Carried.message() == nil {
			t.Errorf("%s in v5: %+v %v", name, ev, err)
		}
	}
	unknown := []byte(`{"schema":"conch.voice_control.v5","kind":"later_event","seq":3}`)
	if ev, err := ParseVoiceControlEventV5(unknown); err != nil || ev.Carried.Unknown != "later_event" {
		t.Errorf("an unknown v5 event is not skipped: %+v %v", ev, err)
	}
}

// TestVoiceControlV5StatesAreV4s: a v5 state is a v4 state with the schema
// renamed and the three v5 fields added at the end, and nothing else.
func TestVoiceControlV5StatesAreV4s(t *testing.T) {
	for _, g := range voiceControlV5Golden {
		if !g.event {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(readVoiceControlV5Fixture(t, g.file), &fields); err != nil {
			t.Fatal(err)
		}
		delete(fields, "share_audio_selection")
		delete(fields, "share_audio_app")
		delete(fields, "share_audio_apps")
		fields["schema"] = json.RawMessage(`"` + VoiceControlSchemaV4 + `"`)
		line, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseVoiceControlEventV4(line); err != nil {
			t.Errorf("%s without its v5 fields is not a v4 state: %v", g.file, err)
		}
	}
}

func loadVoiceControlV5Cases(t *testing.T) []voiceControlCase {
	t.Helper()
	var doc struct {
		Cases []voiceControlCase `json:"cases"`
	}
	if err := json.Unmarshal(readVoiceControlV5Fixture(t, "cases.json"), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("cases.json: no cases")
	}
	return doc.Cases
}

func checkVoiceControlV5Case(t *testing.T, c voiceControlCase, line []byte) {
	t.Helper()
	var kind string
	var err error
	var skipped bool
	switch c.Direction {
	case "command":
		var cmd VoiceControlCommandV5
		cmd, err = ParseVoiceControlCommandV5(line)
		kind = string(cmd.Kind())
	case "event":
		var ev VoiceControlEventV5
		ev, err = ParseVoiceControlEventV5(line)
		switch {
		case ev.State != nil:
			kind = string(VoiceControlEventV4State)
		case ev.Carried.Unknown != "":
			kind, skipped = string(ev.Carried.Unknown), err == nil
		default:
			kind = string(ev.Carried.kind())
		}
	default:
		t.Fatalf("direction %q is neither command nor event", c.Direction)
	}
	if skipped && c.Want.Result != "skip" {
		t.Fatalf("skipped as an unknown kind %q, want %s", kind, c.Want.Result)
	}
	switch c.Want.Result {
	case "accept", "skip":
		if err != nil {
			t.Fatalf("refused: %v", err)
		}
		if kind != c.Want.Kind {
			t.Errorf("read as %q, want %q", kind, c.Want.Kind)
		}
	case "refuse":
		var vcErr *VoiceControlError
		if !errors.As(err, &vcErr) {
			t.Fatalf("accepted as %q (error %v), want refused with %s", kind, err, c.Want.Code)
		}
		if string(vcErr.Code) != c.Want.Code || vcErr.ID != c.Want.ID {
			t.Errorf("refused with %s (id %d): %v; want %s (id %d)", vcErr.Code, vcErr.ID, err, c.Want.Code, c.Want.ID)
		}
		if len(line) > 0 && strings.Contains(err.Error(), string(line)) {
			t.Errorf("the error repeats the line: %v", err)
		}
	default:
		t.Fatalf("want.result %q is not accept, refuse or skip", c.Want.Result)
	}
}

// TestVoiceControlV5Cases runs the v5 conformance cases.
func TestVoiceControlV5Cases(t *testing.T) {
	names := map[string]bool{}
	for _, c := range loadVoiceControlV5Cases(t) {
		key := c.Direction + ": " + c.Name
		if names[key] {
			t.Errorf("case %q appears twice", key)
		}
		names[key] = true
		t.Run(key, func(t *testing.T) {
			checkVoiceControlV5Case(t, c, c.line(t))
		})
	}
}

// TestVoiceControlV5IsV4 runs every conformance case of v4 against the v5
// readers under v5's name. A v4 state with share_audio on is not a v5 state
// (v5 says what the sound is); those cases gain the selection system and an
// empty list. Cases about another version's line are
// TestVoiceControlV5ReadersKeepVersionsApart's.
func TestVoiceControlV5IsV4(t *testing.T) {
	tried := 0
	for _, c := range loadVoiceControlV4Cases(t) {
		line := c.line(t)
		if c.Want.Result == "refuse" && c.Want.Code == "unknown_schema" {
			continue
		}
		line = bytes.ReplaceAll(line, []byte(VoiceControlSchemaV4), []byte(VoiceControlSchemaV5))
		if fields, err := decodeVoiceControlObject(line); err == nil && c.Direction == "event" {
			if kind, _ := fieldString(fields, "kind"); kind == "state" {
				if on, _ := fieldString(fields, "share_audio"); on == "on" {
					line = append(bytes.TrimSuffix(bytes.TrimSpace(line), []byte("}")),
						[]byte(`,"share_audio_selection":"system","share_audio_apps":[]}`)...)
				}
			}
		}
		tried++
		t.Run(c.Direction+": "+c.Name, func(t *testing.T) {
			checkVoiceControlV5Case(t, c, line)
		})
	}
	if tried < 20 {
		t.Errorf("only %d cases of v4 were tried in v5", tried)
	}
}

// TestVoiceControlV5ReadersKeepVersionsApart: a v5 line read by an older
// reader is unknown_schema, an older line read by the v5 readers is, and a
// hello in v5 is invalid. So v4 keeps working exactly as it does.
func TestVoiceControlV5ReadersKeepVersionsApart(t *testing.T) {
	cmd := func(version string) []byte {
		return []byte(`{"schema":"` + version + `","kind":"get_state","id":1}`)
	}
	ev := func(version string) []byte {
		return []byte(`{"schema":"` + version + `","kind":"protocol_error","seq":2,"code":"malformed"}`)
	}
	wantSchema := func(t *testing.T, err error) {
		t.Helper()
		var vcErr *VoiceControlError
		if !errors.As(err, &vcErr) || vcErr.Code != VoiceControlErrorUnknownSchema {
			t.Errorf("got %v, want unknown_schema", err)
		}
	}
	for _, other := range []string{VoiceControlSchemaV1, VoiceControlSchemaV2, VoiceControlSchemaV3, VoiceControlSchemaV4} {
		_, err := ParseVoiceControlCommandV5(cmd(other))
		wantSchema(t, err)
		_, err = ParseVoiceControlEventV5(ev(other))
		wantSchema(t, err)
	}
	_, err := ParseVoiceControlCommandV4(cmd(VoiceControlSchemaV5))
	wantSchema(t, err)
	_, err = ParseVoiceControlEventV4(ev(VoiceControlSchemaV5))
	wantSchema(t, err)
	_, err = ParseVoiceControlCommandV3(cmd(VoiceControlSchemaV5))
	wantSchema(t, err)
	hello := []byte(`{"schema":"` + VoiceControlSchemaV5 + `","kind":"hello","seq":1,"versions":["` + VoiceControlSchemaV5 + `"],"helper_version":"0.5.0"}`)
	var vcErr *VoiceControlError
	if _, err := ParseVoiceControlEventV5(hello); !errors.As(err, &vcErr) || vcErr.Code != VoiceControlErrorInvalid {
		t.Errorf("a hello in v5: %v, want invalid", err)
	}
}

// TestVoiceControlV5Hello: the hello that offers v5 is a well-formed v1 hello
// offering every version.
func TestVoiceControlV5Hello(t *testing.T) {
	ev, err := ParseVoiceControlEvent(compactVoiceControlFixture(t, readVoiceControlV5Fixture(t, voiceControlV5Hello)))
	if err != nil || ev.Hello == nil {
		t.Fatalf("the hello is refused: %v", err)
	}
	for _, v := range []string{VoiceControlSchemaV1, VoiceControlSchemaV2, VoiceControlSchemaV3, VoiceControlSchemaV4, VoiceControlSchemaV5} {
		if !ev.Hello.Offers(v) {
			t.Errorf("the hello does not offer %s", v)
		}
	}
}

// TestVoiceControlV5Labels pins the label rule shared by a window title and an
// application name.
func TestVoiceControlV5Labels(t *testing.T) {
	for _, tt := range []struct {
		label string
		want  bool
	}{
		{"Firefox", true},
		{"Big Buck Bunny — Mozilla Firefox", true},
		{"日本語のタイトル", true},
		{"", false},
		{" Firefox", false},
		{"Firefox ", false},
		{"Fire\nfox", false},
		{"Fire\x7ffox", false},
		{"Fire\u202efox", false},
		{"Fire\u2067fox", false},
		{strings.Repeat("a", VoiceControlMaxShareAudioAppBytes), true},
		{strings.Repeat("a", VoiceControlMaxShareAudioAppBytes+1), false},
	} {
		if got := validVoiceControlShareAudioLabel(tt.label, VoiceControlMaxShareAudioAppBytes); got != tt.want {
			t.Errorf("%q: %v, want %v", tt.label, got, tt.want)
		}
	}
}

// TestVoiceControlStateV5FitsALine: the longest list of the longest names,
// each byte written as a two-byte escape, still fits in one line.
func TestVoiceControlStateV5FitsALine(t *testing.T) {
	var fixture VoiceControlStateV5
	if err := json.Unmarshal(readVoiceControlV5Fixture(t, "event-state-share-audio-app.json"), &fixture); err != nil {
		t.Fatal(err)
	}
	apps := make([]string, VoiceControlMaxShareAudioApps)
	for i := range apps {
		apps[i] = strings.Repeat(`"`, VoiceControlMaxShareAudioAppBytes-2) + string(rune('A'+i/10)) + string(rune('a'+i%10))
	}
	fixture.ShareAudioApps = &apps
	fixture.ShareAudioApp = strings.Repeat(`\`, VoiceControlMaxShareAudioAppBytes)
	reason := VoiceControlReason("")
	fixture.Reason = reason
	if _, err := MarshalVoiceControlLine(fixture); err != nil {
		t.Fatalf("the longest state does not fit: %v", err)
	}
}

// TestVoiceControlV5FixturesAreAllClaimed: every file in the directory is read.
func TestVoiceControlV5FixturesAreAllClaimed(t *testing.T) {
	claimed := map[string]bool{"cases.json": true, "command-start-channel.json": true, voiceControlV5Hello: true}
	for _, g := range voiceControlV5Golden {
		claimed[g.file] = true
	}
	for _, f := range fixtureFilesUnder(t, voiceControlV5Dir) {
		if !claimed[f] {
			t.Errorf("testdata/%s/%s is read by no test", voiceControlV5Dir, f)
		}
	}
}
