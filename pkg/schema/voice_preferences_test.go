package schema

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestVoicePreferencesGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"voice-preferences-v1.json", func() any { return new(VoicePreferencesV1) }},
		{"voice-preferences-v1-default.json", func() any { return new(VoicePreferencesV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// Every fixture is a document the schema accepts, and the default fixture is
// DefaultVoicePreferences.
func TestVoicePreferencesFixturesValidate(t *testing.T) {
	for _, file := range []string{"voice-preferences-v1.json", "voice-preferences-v1-default.json"} {
		var p VoicePreferencesV1
		decodeFixture(t, file, &p)
		if err := p.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", file, err)
		}
	}
	var def VoicePreferencesV1
	decodeFixture(t, "voice-preferences-v1-default.json", &def)
	if !reflect.DeepEqual(def, DefaultVoicePreferences()) {
		t.Errorf("voice-preferences-v1-default.json = %+v, want DefaultVoicePreferences %+v", def, DefaultVoicePreferences())
	}
	// The other fixture shows each kind of entry: a mute, a mute that
	// remembers what to return to, and a volume turned down.
	var p VoicePreferencesV1
	decodeFixture(t, "voice-preferences-v1.json", &p)
	want := []VoiceVolumeV1{
		{PrincipalID: 3, VolumePercent: 0},
		{PrincipalID: 7, VolumePercent: 0, UnmutePercent: 60},
		{PrincipalID: 12, VolumePercent: 35},
	}
	if !reflect.DeepEqual(p.Volumes, want) {
		t.Errorf("voice-preferences-v1.json volumes = %+v, want %+v", p.Volumes, want)
	}
}

func TestVoiceVolumeV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		volume  VoiceVolumeV1
		wantErr string
	}{
		{"turned down", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 35}, ""},
		{"muted", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0}, ""},
		{"muted, remembering a volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0, UnmutePercent: 60}, ""},
		{"muted, remembering full volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0, UnmutePercent: MaxVoiceVolumePercent}, ""},
		{"full volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: MaxVoiceVolumePercent}, ""},
		{"one percent", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 1}, ""},
		{"largest safe id", VoiceVolumeV1{PrincipalID: 1<<53 - 1, VolumePercent: 35}, ""},
		{"unsafe id", VoiceVolumeV1{PrincipalID: 1 << 53, VolumePercent: 35}, "principal_id must be at most"},
		{"no id", VoiceVolumeV1{VolumePercent: 35}, "principal_id must be positive"},
		{"negative id", VoiceVolumeV1{PrincipalID: -1, VolumePercent: 35}, "principal_id must be positive"},
		{"negative volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: -1}, "volume_percent must be between 0 and 100"},
		{"over full volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 101}, "volume_percent must be between 0 and 100"},
		{"negative unmute volume", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0, UnmutePercent: -1}, "unmute_percent must be between 1 and 100"},
		{"unmute volume over full", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0, UnmutePercent: 101}, "unmute_percent must be between 1 and 100"},
		{"unmute volume on an entry that is not muted", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 35, UnmutePercent: 60}, "belongs to a muted entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.volume.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestVoiceVolumeV1Muted(t *testing.T) {
	tests := []struct {
		name   string
		volume VoiceVolumeV1
		want   bool
	}{
		{"zero is muted", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0}, true},
		{"zero with a volume to return to is muted", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 0, UnmutePercent: 60}, true},
		{"one percent is not", VoiceVolumeV1{PrincipalID: 3, VolumePercent: 1}, false},
		{"full volume is not", VoiceVolumeV1{PrincipalID: 3, VolumePercent: MaxVoiceVolumePercent}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.volume.Muted(); got != tt.want {
				t.Errorf("Muted = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestVoicePreferencesV1Validate(t *testing.T) {
	full := make([]VoiceVolumeV1, MaxVoiceVolumes)
	for i := range full {
		full[i] = VoiceVolumeV1{PrincipalID: int64(i + 1), VolumePercent: 0}
	}
	over := append(append([]VoiceVolumeV1{}, full...), VoiceVolumeV1{PrincipalID: int64(MaxVoiceVolumes + 1), VolumePercent: 0})
	tests := []struct {
		name    string
		prefs   VoicePreferencesV1
		wantErr string
	}{
		{"default", DefaultVoicePreferences(), ""},
		{"some entries, in no order", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 12, VolumePercent: 35}, {PrincipalID: 3, VolumePercent: 0}}}, ""},
		{"exactly the limit", VoicePreferencesV1{Volumes: full}, ""},
		{"null list", VoicePreferencesV1{}, "must be a list"},
		{"over the limit", VoicePreferencesV1{Volumes: over}, "over the limit 500"},
		{"an invalid entry", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 35}, {PrincipalID: 4, VolumePercent: 101}}}, "volumes[1]: schema: voice volume volume_percent"},
		{"a participant twice", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 3, VolumePercent: 35}, {PrincipalID: 3, VolumePercent: 0}}}, "volumes[1]: principal 3 is listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.prefs.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

// The wire names are pinned: a muted entry with nothing to return to carries
// no unmute_percent, an empty document encodes its list as [] and never null,
// and a body that leaves the list out fails Validate, so it is not read as
// "clear everything".
func TestVoicePreferencesV1Wire(t *testing.T) {
	tests := []struct {
		name  string
		prefs VoicePreferencesV1
		want  string
	}{
		{"default", DefaultVoicePreferences(), `{"volumes":[]}`},
		{"a mute", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 3}}}, `{"volumes":[{"principal_id":3,"volume_percent":0}]}`},
		{"a mute remembering a volume", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 7, UnmutePercent: 60}}}, `{"volumes":[{"principal_id":7,"volume_percent":0,"unmute_percent":60}]}`},
		{"turned down", VoicePreferencesV1{Volumes: []VoiceVolumeV1{{PrincipalID: 12, VolumePercent: 35}}}, `{"volumes":[{"principal_id":12,"volume_percent":35}]}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := json.Marshal(tt.prefs)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("Marshal = %s, want %s", got, tt.want)
			}
		})
	}
	for _, body := range []string{`{}`, `{"volumes":null}`} {
		var p VoicePreferencesV1
		if err := json.Unmarshal([]byte(body), &p); err != nil {
			t.Fatalf("Unmarshal %s: %v", body, err)
		}
		if err := p.Validate(); err == nil || !strings.Contains(err.Error(), "must be a list") {
			t.Errorf("%s: Validate = %v, want the missing list refused", body, err)
		}
	}
}
