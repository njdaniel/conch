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

// voiceControlV6Dir is the fixture directory for v6's set_volumes (issue
// #3576).
const voiceControlV6Dir = "voice-control-v6"

// voiceControlV6Hello is the hello of a helper that offers v1 to v6.
const voiceControlV6Hello = "event-hello-v1-to-v6.json"

func readVoiceControlV6Fixture(t voiceControlReporter, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", voiceControlV6Dir, filepath.FromSlash(name))) // #nosec G304 -- a fixture name from this package's own tables
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// voiceControlV6Golden is the golden fixtures of set_volumes, v6's one shape
// of its own.
var voiceControlV6Golden = []string{
	"command-set-volumes.json", "command-set-volumes-more.json", "command-set-volumes-none.json",
}

func TestVoiceControlV6GoldenFixtures(t *testing.T) {
	for _, file := range voiceControlV6Golden {
		t.Run(file, func(t *testing.T) {
			assertGoldenFixture(t, voiceControlV6Dir+"/"+file, func() any { return new(VoiceControlSetVolumesV6) })
			compact := compactVoiceControlFixture(t, readVoiceControlV6Fixture(t, file))
			cmd, err := ParseVoiceControlCommandV6(compact)
			if err != nil || cmd.SetVolumes == nil {
				t.Fatalf("the helper's reader refuses it: %v", err)
			}
			line, err := MarshalVoiceControlLine(cmd.SetVolumes)
			if err != nil {
				t.Fatal(err)
			}
			if want := append(compact, '\n'); !bytes.Equal(line, want) {
				t.Errorf("written as\n%s\nwant\n%s", line, want)
			}
		})
	}
}

// checkVoiceControlV6Case runs one case through the v6 readers.
func checkVoiceControlV6Case(t *testing.T, c voiceControlCase, line []byte) {
	t.Helper()
	var kind string
	var err error
	var skipped bool
	switch c.Direction {
	case "command":
		var cmd VoiceControlCommandV6
		cmd, err = ParseVoiceControlCommandV6(line)
		kind = cmd.Kind()
	case "event":
		var ev VoiceControlEventV5
		ev, err = ParseVoiceControlEventV6(line)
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
	if skipped != (c.Want.Result == "skip") {
		t.Fatalf("skipped as an unknown kind: %v (%q), want %s", skipped, kind, c.Want.Result)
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

// TestVoiceControlV6Cases runs the v6 conformance cases. The Rust reader and
// the desktop owner run the same file.
func TestVoiceControlV6Cases(t *testing.T) {
	var doc struct {
		Cases []voiceControlCase `json:"cases"`
	}
	if err := json.Unmarshal(readVoiceControlV6Fixture(t, "cases.json"), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("cases.json: no cases")
	}
	names := map[string]bool{}
	for _, c := range doc.Cases {
		key := c.Direction + ": " + c.Name
		if names[key] {
			t.Errorf("case %q appears twice", key)
		}
		names[key] = true
		t.Run(key, func(t *testing.T) {
			checkVoiceControlV6Case(t, c, c.line(t))
		})
	}
}

// TestVoiceControlV6IsV5 runs every conformance case of v5, and every golden
// message of it, against the v6 readers under v6's name.
func TestVoiceControlV6IsV5(t *testing.T) {
	rename := func(line []byte) []byte {
		return bytes.ReplaceAll(line, []byte(VoiceControlSchemaV5), []byte(VoiceControlSchemaV6))
	}
	tried := 0
	for _, c := range loadVoiceControlV5Cases(t) {
		if c.Want.Result == "refuse" && c.Want.Code == "unknown_schema" {
			continue
		}
		tried++
		t.Run(c.Direction+": "+c.Name, func(t *testing.T) {
			checkVoiceControlV6Case(t, c, rename(c.line(t)))
		})
	}
	if tried < 20 {
		t.Errorf("only %d cases of v5 were tried in v6", tried)
	}
	for _, g := range voiceControlV5Golden {
		line := rename(compactVoiceControlFixture(t, readVoiceControlV5Fixture(t, g.file)))
		if g.event {
			if ev, err := ParseVoiceControlEventV6(line); err != nil || ev.State == nil {
				t.Errorf("%s in v6: %+v %v", g.file, ev, err)
			}
		} else if cmd, err := ParseVoiceControlCommandV6(line); err != nil || cmd.Carried.SetShareAudio == nil || cmd.ID() == 0 {
			t.Errorf("%s in v6: %+v %v", g.file, cmd, err)
		}
	}
	start := rename(readVoiceControlV5Fixture(t, "command-start-channel.json"))
	if !bytes.Equal(readVoiceControlV6Fixture(t, "command-start-channel.json"), start) {
		t.Error("command-start-channel.json is not v5's start with the schema name changed")
	}
	cmd, err := ParseVoiceControlCommandV6(compactVoiceControlFixture(t, start))
	if err != nil || cmd.Carried.Carried.Start == nil || cmd.Kind() != "start" || cmd.ID() != 1 {
		t.Errorf("the v6 start is not read as v4's: %+v %v", cmd, err)
	}
}

// TestVoiceControlV6ReadersKeepVersionsApart: a v6 line read by an older
// reader is unknown_schema, and an older line read by the v6 readers is. So
// v5 keeps working exactly as it does.
func TestVoiceControlV6ReadersKeepVersionsApart(t *testing.T) {
	cmd := func(version string) []byte {
		return []byte(`{"schema":"` + version + `","kind":"get_state","id":1}`)
	}
	ev := func(version string) []byte {
		return []byte(`{"schema":"` + version + `","kind":"protocol_error","seq":2,"code":"malformed"}`)
	}
	wantSchema := func(what string, err error) {
		t.Helper()
		var vcErr *VoiceControlError
		if !errors.As(err, &vcErr) || vcErr.Code != VoiceControlErrorUnknownSchema {
			t.Errorf("%s: got %v, want unknown_schema", what, err)
		}
	}
	for _, other := range []string{VoiceControlSchemaV1, VoiceControlSchemaV2, VoiceControlSchemaV3, VoiceControlSchemaV4, VoiceControlSchemaV5} {
		_, err := ParseVoiceControlCommandV6(cmd(other))
		wantSchema(other+" command in v6", err)
		_, err = ParseVoiceControlEventV6(ev(other))
		wantSchema(other+" event in v6", err)
	}
	_, err := ParseVoiceControlCommandV5(cmd(VoiceControlSchemaV6))
	wantSchema("v6 command in v5", err)
	_, err = ParseVoiceControlEventV5(ev(VoiceControlSchemaV6))
	wantSchema("v6 event in v5", err)
	_, err = ParseVoiceControlCommandV4(cmd(VoiceControlSchemaV6))
	wantSchema("v6 command in v4", err)
}

// TestVoiceControlV6Hello: the hello that offers v6 is a well-formed v1 hello
// offering every version.
func TestVoiceControlV6Hello(t *testing.T) {
	ev, err := ParseVoiceControlEvent(compactVoiceControlFixture(t, readVoiceControlV6Fixture(t, voiceControlV6Hello)))
	if err != nil || ev.Hello == nil {
		t.Fatalf("the hello is refused: %v", err)
	}
	for _, v := range []string{VoiceControlSchemaV1, VoiceControlSchemaV2, VoiceControlSchemaV3, VoiceControlSchemaV4, VoiceControlSchemaV5, VoiceControlSchemaV6} {
		if !ev.Hello.Offers(v) {
			t.Errorf("the hello does not offer %s", v)
		}
	}
}

// TestVoiceControlSetVolumesV6FitsALine: the longest list a set_volumes may
// carry fits in one line whatever the ids are, and every person the server
// keeps a volume for fits in the commands an owner may have unanswered at
// once.
func TestVoiceControlSetVolumesV6FitsALine(t *testing.T) {
	c := VoiceControlSetVolumesV6{Schema: VoiceControlSchemaV6, Kind: VoiceControlCommandV6SetVolumes, ID: VoiceControlMaxID, More: false}
	for i := range VoiceControlMaxVolumesPerLine {
		c.Volumes = append(c.Volumes, VoiceControlVolumeV6{PrincipalID: VoiceControlMaxID - int64(i), VolumePercent: MaxVoiceVolumePercent})
	}
	if _, err := MarshalVoiceControlLine(c); err != nil {
		t.Fatalf("the longest set_volumes does not fit: %v", err)
	}
	if VoiceControlMaxVolumesPerLine*VoiceControlMaxInFlight < MaxVoiceVolumes {
		t.Errorf("%d people on a line and %d lines unanswered do not hold %d", VoiceControlMaxVolumesPerLine, VoiceControlMaxInFlight, MaxVoiceVolumes)
	}
	c.Volumes = append(c.Volumes, VoiceControlVolumeV6{PrincipalID: 1})
	if c.Validate() == nil {
		t.Error("a list past the bound is accepted")
	}
	c.Volumes = nil
	if c.Validate() == nil {
		t.Error("a set_volumes without a list is accepted")
	}
}

// TestVoiceControlSetVolumesV6ErrorsNameNobody: a refusal says which entry is
// wrong and never whose it is or how far they were turned down.
func TestVoiceControlSetVolumesV6ErrorsNameNobody(t *testing.T) {
	for _, volumes := range []string{
		`[{"principal_id":48151,"volume_percent":62342}]`,
		`[{"principal_id":48151,"volume_percent":"62342"}]`,
		`[{"principal_id":48151,"volume_percent":23},{"principal_id":48151,"volume_percent":42}]`,
		`[{"principal_id":-48151,"volume_percent":23}]`,
	} {
		_, err := ParseVoiceControlCommandV6([]byte(`{"schema":"` + VoiceControlSchemaV6 + `","kind":"set_volumes","id":2,"volumes":` + volumes + `,"more":false}`))
		if err == nil {
			t.Errorf("%s is accepted", volumes)
			continue
		}
		for _, private := range []string{"48151", "62342", "23", "42"} {
			if strings.Contains(err.Error(), private) {
				t.Errorf("the error %q names %s", err, private)
			}
		}
	}
}

// TestVoiceControlV6FixturesAreAllClaimed: every file in the directory is read.
func TestVoiceControlV6FixturesAreAllClaimed(t *testing.T) {
	claimed := map[string]bool{"cases.json": true, "command-start-channel.json": true, voiceControlV6Hello: true}
	for _, file := range voiceControlV6Golden {
		claimed[file] = true
	}
	for _, f := range fixtureFilesUnder(t, voiceControlV6Dir) {
		if !claimed[f] {
			t.Errorf("testdata/%s/%s is read by no test", voiceControlV6Dir, f)
		}
	}
}
