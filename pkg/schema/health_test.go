package schema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHealthOperatorsAsMembers pins operators_as_members (issue #3093): the
// golden fixtures hold both shapes, and the field is omitted when false, so
// a server that requires an operator's authenticator answers as servers
// before the field did.
func TestHealthOperatorsAsMembers(t *testing.T) {
	tests := []struct {
		file string
		want bool
	}{
		{"health-v1.json", false},
		{"health-v1-operators-as-members.json", true},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, func() any { return new(Health) })
			raw, err := os.ReadFile(filepath.Join("testdata", tt.file)) // #nosec G304 -- fixture name from this test's table
			if err != nil {
				t.Fatal(err)
			}
			var h Health
			if err := json.Unmarshal(raw, &h); err != nil {
				t.Fatal(err)
			}
			if h.OperatorsAsMembers != tt.want || h.Validate() != nil {
				t.Errorf("%s: operators_as_members = %t, valid %v; want %t", tt.file, h.OperatorsAsMembers, h.Validate(), tt.want)
			}
		})
	}
	raw, err := json.Marshal(Health{Status: HealthOK, Version: "v1", DB: HealthOK, Voice: HealthVoiceNotConfigured})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "operators_as_members") {
		t.Errorf("false operators_as_members is on the wire: %s", raw)
	}
}

// TestHealthServerMode checks the wire rule of ADR-011 item 2.3 (issue #865)
// on /healthz: normal mode omits server_mode, so the answer every existing
// server gives is unchanged; temporary mode says "temporary"; and nothing
// else is a mode on the wire, "normal" included. The golden fixtures pin
// operators_as_members only, so the mode's bytes are checked here.
func TestHealthServerMode(t *testing.T) {
	tests := []struct {
		name    string
		mode    ServerMode
		want    string
		wantErr bool
	}{
		{"normal mode omits the field", "", `{"status":"ok","version":"v1","db":"ok","voice":"not_configured"}`, false},
		{"temporary", ServerModeTemporary, `{"status":"ok","version":"v1","db":"ok","voice":"not_configured","server_mode":"temporary"}`, false},
		{"normal is never sent", "normal", `{"status":"ok","version":"v1","db":"ok","voice":"not_configured","server_mode":"normal"}`, true},
		{"unknown mode", "ephemeral", `{"status":"ok","version":"v1","db":"ok","voice":"not_configured","server_mode":"ephemeral"}`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := Health{Status: HealthOK, Version: "v1", DB: HealthOK, Voice: HealthVoiceNotConfigured, ServerMode: tt.mode}
			if err := h.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, want error %v", err, tt.wantErr)
			}
			raw, err := json.Marshal(h)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tt.want {
				t.Errorf("health = %s, want %s", raw, tt.want)
			}
			var back Health
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatal(err)
			}
			if back != h {
				t.Errorf("round trip = %+v, want %+v", back, h)
			}
		})
	}
}

// TestServerModeValid pins the vocabulary: only "temporary" is a mode on the
// wire. The empty value is the field's absence, which the carrying struct's
// Validate accepts and Valid does not.
func TestServerModeValid(t *testing.T) {
	tests := []struct {
		mode ServerMode
		want bool
	}{
		{ServerModeTemporary, true},
		{"", false},
		{"normal", false},
		{"Temporary", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			if got := tt.mode.Valid(); got != tt.want {
				t.Errorf("ServerMode(%q).Valid() = %v, want %v", tt.mode, got, tt.want)
			}
		})
	}
}
