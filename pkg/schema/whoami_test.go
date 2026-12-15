package schema

import (
	"encoding/json"
	"testing"
)

func TestWhoAmIGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"whoami-response-v1.json", func() any { return new(WhoAmIResponseV1) }},
		// Voice and the remaining allowance (issue #468).
		{"whoami-response-v1-inviter.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-allowance-used.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-no-voice.json", func() any { return new(WhoAmIResponseV1) }},
		{"revoke-all-credentials-response-v1.json", func() any { return new(RevokeAllCredentialsResponseV1) }},
		// The identity class, a guest's visit and the authentication state
		// (ADR-009, issue #704).
		{"whoami-response-v1-guest.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-member-auth.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-setup.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-operator-auth.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-owner.json", func() any { return new(WhoAmIResponseV1) }},
		// A server in temporary mode says so (ADR-011, issue #865); every
		// fixture above is a normal-mode answer and omits the field.
		{"whoami-response-v1-temporary.json", func() any { return new(WhoAmIResponseV1) }},
		{"whoami-response-v1-dm-capability.json", func() any { return new(WhoAmIResponseV1) }},
		// A server with a translation provider and its switch on (issue #2837).
		{"whoami-response-v1-translation-capability.json", func() any { return new(WhoAmIResponseV1) }},
		// The caller's own avatar (issue #974).
		{"whoami-response-v1-avatar.json", func() any { return new(WhoAmIResponseV1) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

func TestWhoAmIResponseV1Keys(t *testing.T) {
	raw, err := json.Marshal(WhoAmIResponseV1{ID: 2, Kind: PrincipalAgent, Name: "bot", Role: RoleMember})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "kind", "name", "role"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("missing key %q in %s", k, raw)
		}
	}
	if len(keys) != 4 {
		t.Errorf("keys = %v, want exactly id, kind, name, role", keys)
	}
}

func TestWhoAmIResponseV1ServerVersionKey(t *testing.T) {
	raw, err := json.Marshal(WhoAmIResponseV1{ID: 2, Kind: PrincipalAgent, Name: "bot", Role: RoleMember, ServerVersion: "v0.1.0-alpha.1"})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if keys["server_version"] != "v0.1.0-alpha.1" || len(keys) != 5 {
		t.Errorf("keys = %v, want the four old keys and server_version", keys)
	}
}

// TestWhoAmIResponseV1VoiceAndAllowanceKeys checks that false and 0 are sent
// when the server sets them, since each means something there (issue #468),
// and that both keys are absent when it does not.
func TestWhoAmIResponseV1VoiceAndAllowanceKeys(t *testing.T) {
	no, zero := false, int64(0)
	tests := []struct {
		name string
		resp WhoAmIResponseV1
		want map[string]any
	}{
		{"neither set", WhoAmIResponseV1{}, map[string]any{}},
		{"voice withheld", WhoAmIResponseV1{VoiceAllowed: &no}, map[string]any{"voice_allowed": false}},
		{"allowance used up", WhoAmIResponseV1{InvitesRemaining: &zero}, map[string]any{"invites_remaining": float64(0)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(tt.resp)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]any
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"voice_allowed", "invites_remaining"} {
				got, has := keys[k]
				want, wantHas := tt.want[k]
				if has != wantHas || got != want {
					t.Errorf("%s = %v (present %v), want %v (present %v) in %s", k, got, has, want, wantHas, raw)
				}
			}
		})
	}
}

func TestWhoAmIResponseV1OwnerKey(t *testing.T) {
	tests := []struct {
		name      string
		owner     bool
		wantKey   bool
		wantValue any
	}{
		{"omitted when false", false, false, nil},
		{"present when true", true, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(WhoAmIResponseV1{ID: 1, Kind: PrincipalHuman, Name: "nick", Role: RoleOperator, Owner: tt.owner})
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]any
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			got, has := keys["owner"]
			if has != tt.wantKey || got != tt.wantValue {
				t.Errorf("owner = %v (present %v), want %v (present %v) in %s", got, has, tt.wantValue, tt.wantKey, raw)
			}
		})
	}
}

// TestWhoAmIResponseV1ServerMode checks the wire rule of ADR-011 item 2.3
// (issue #865): a normal-mode answer omits server_mode, a temporary-mode
// answer carries "temporary", and nothing else is a mode on the wire,
// "normal" included.
func TestWhoAmIResponseV1ServerMode(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    ServerMode
		wantKey bool
		wantErr bool
	}{
		{"absent is normal mode", `{"id":1,"kind":"human","name":"nick","role":"operator"}`, "", false, false},
		{"empty is normal mode", `{"id":1,"kind":"human","name":"nick","role":"operator","server_mode":""}`, "", false, false},
		{"temporary", `{"id":1,"kind":"human","name":"nick","role":"operator","server_mode":"temporary"}`, ServerModeTemporary, true, false},
		{"normal is never sent", `{"id":1,"kind":"human","name":"nick","role":"operator","server_mode":"normal"}`, "normal", true, true},
		{"unknown mode", `{"id":1,"kind":"human","name":"nick","role":"operator","server_mode":"ephemeral"}`, "ephemeral", true, true},
		{"wrong case", `{"id":1,"kind":"human","name":"nick","role":"operator","server_mode":"Temporary"}`, "Temporary", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resp WhoAmIResponseV1
			if err := json.Unmarshal([]byte(tt.raw), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.ServerMode != tt.want {
				t.Errorf("ServerMode = %q, want %q", resp.ServerMode, tt.want)
			}
			if err := resp.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, want error %v", err, tt.wantErr)
			}
			raw, err := json.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]any
			if err := json.Unmarshal(raw, &keys); err != nil {
				t.Fatal(err)
			}
			if _, has := keys["server_mode"]; has != tt.wantKey {
				t.Errorf("server_mode present = %v, want %v in %s", has, tt.wantKey, raw)
			}
		})
	}
}
