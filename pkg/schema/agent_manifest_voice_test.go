package schema

import (
	"strings"
	"testing"
)

// The voice grants (Permissions V2 B4, issue #3240; design §5.2 "Grants"):
// the thirteenth capability and the seventh and eighth channel permissions,
// additive, so no version bump. voice.join has no MCP tool; the two channel
// permissions are independent of each other and of everything else; and no
// manifest published before them grants either.
func TestVoiceGrantVocabulary(t *testing.T) {
	if CapabilityVoiceJoin != "voice.join" || !CapabilityVoiceJoin.Valid() {
		t.Fatalf("CapabilityVoiceJoin = %q, Valid() = %v", CapabilityVoiceJoin, CapabilityVoiceJoin.Valid())
	}
	if all := Capabilities(); len(all) != 13 || all[12] != CapabilityVoiceJoin {
		t.Errorf("Capabilities() = %v, want voice.join thirteenth and last", all)
	}
	if ChannelPermissionVoiceListen != "voice_listen" || ChannelPermissionVoiceTalk != "voice_talk" {
		t.Fatalf("voice channel permissions = %q, %q", ChannelPermissionVoiceListen, ChannelPermissionVoiceTalk)
	}
	all := ChannelPermissions()
	if len(all) != 8 || all[6] != ChannelPermissionVoiceListen || all[7] != ChannelPermissionVoiceTalk {
		t.Errorf("ChannelPermissions() = %v, want voice_listen then voice_talk, seventh and eighth", all)
	}
	for _, p := range []ChannelPermission{ChannelPermissionVoiceListen, ChannelPermissionVoiceTalk} {
		if !p.Valid() {
			t.Errorf("channel permission %q should be valid", p)
		}
	}

	// No tool needs voice.join: agents call the REST voice routes.
	for tool, c := range MCPToolCapabilities() {
		if c == CapabilityVoiceJoin {
			t.Errorf("tool %q maps to voice.join; voice has no MCP tool", tool)
		}
	}
	for _, tool := range []string{"join_voice", "voice_join", "voice.join"} {
		if c, ok := MCPToolCapability(tool); ok {
			t.Errorf("MCPToolCapability(%q) = %q, true; want no mapping", tool, c)
		}
	}

	for _, c := range []Capability{"voice", "voice.*", "voice.talk", "voice.listen", "voice_join", "VOICE.JOIN", "voice.join ", "calls.join"} {
		if c.Valid() {
			t.Errorf("capability %q should be invalid", c)
		}
	}
	for _, p := range []ChannelPermission{"voice", "listen", "talk", "voice-listen", "VOICE_TALK", "voice_talk ", "voice_camera", "voice_share", "voice.join"} {
		if p.Valid() {
			t.Errorf("channel permission %q should be invalid", p)
		}
	}
}

// Each voice manifest fixture grants exactly what it says: voice.join, read,
// and its voice grants in channel 7, and nothing in another channel. No
// voice grant implies the other, and none implies a message grant.
func TestVoiceManifestFixtures(t *testing.T) {
	tests := []struct {
		file         string
		listen, talk bool
	}{
		{"agent-manifest-v1-voice-listen.json", true, false},
		{"agent-manifest-v1-voice-talk.json", false, true},
		{"agent-manifest-v1-voice.json", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			var m AgentManifestV1
			readFixture(t, tt.file, &m)
			if err := m.Validate(); err != nil {
				t.Fatalf("Validate() = %v", err)
			}
			if !m.Allows(CapabilityVoiceJoin) {
				t.Error("the fixture does not allow voice.join")
			}
			if got := m.AllowsChannel(7, ChannelPermissionVoiceListen); got != tt.listen {
				t.Errorf("AllowsChannel(7, voice_listen) = %v, want %v", got, tt.listen)
			}
			if got := m.AllowsChannel(7, ChannelPermissionVoiceTalk); got != tt.talk {
				t.Errorf("AllowsChannel(7, voice_talk) = %v, want %v", got, tt.talk)
			}
			for _, p := range []ChannelPermission{ChannelPermissionPost, ChannelPermissionPostNet, ChannelPermissionWhisper, ChannelPermissionWhisperAgent, ChannelPermissionAttach} {
				if m.AllowsChannel(7, p) {
					t.Errorf("a voice grant implied %q", p)
				}
			}
			for _, p := range ChannelPermissions() {
				if m.AllowsChannel(9, p) {
					t.Errorf("the fixture grants %q in channel 9, which it does not name", p)
				}
			}
		})
	}

	// Every manifest fixture published before B4 grants no voice, so an
	// upgrade gives no agent voice.
	for _, file := range []string{
		"agent-manifest-v1.json", "agent-manifest-v1-deny-all.json", "agent-manifest-v1-nets.json",
		"agent-manifest-v1-sessions.json", "agent-manifest-v1-admin.json", "agent-manifest-v1-files.json",
		"agent-manifest-v1-member-grants.json",
	} {
		var old AgentManifestV1
		readFixture(t, file, &old)
		if old.Allows(CapabilityVoiceJoin) {
			t.Errorf("%s allows voice.join", file)
		}
		for _, g := range old.Channels {
			for _, p := range []ChannelPermission{ChannelPermissionVoiceListen, ChannelPermissionVoiceTalk} {
				if old.AllowsChannel(g.ChannelID, p) {
					t.Errorf("%s grants %q in channel %d", file, p, g.ChannelID)
				}
			}
		}
	}
}

// A manifest and its PUT body accept the voice grants under the same rules
// as every other grant: any one alone, both together, a rate limit on
// voice.join, and never twice.
func TestVoiceManifestValidate(t *testing.T) {
	voice := func(perms ...ChannelPermission) func(*AgentManifestV1) {
		return func(m *AgentManifestV1) {
			m.Capabilities = append(m.Capabilities, CapabilityVoiceJoin)
			m.Channels = []ChannelGrant{{ChannelID: 7, Permissions: perms}}
		}
	}
	tests := []struct {
		name    string
		mutate  func(*AgentManifestV1)
		wantErr string
	}{
		{name: "voice_listen alone", mutate: voice(ChannelPermissionVoiceListen)},
		{name: "voice_talk alone", mutate: voice(ChannelPermissionVoiceTalk)},
		{name: "both", mutate: voice(ChannelPermissionVoiceListen, ChannelPermissionVoiceTalk)},
		{name: "beside read and post", mutate: voice(ChannelPermissionRead, ChannelPermissionPost, ChannelPermissionVoiceTalk)},
		// The schema checks shape, not use: either half alone is a manifest
		// that grants no voice, and the server decides that, not Validate.
		{name: "voice.join and no voice grant", mutate: func(m *AgentManifestV1) { m.Capabilities = append(m.Capabilities, CapabilityVoiceJoin) }},
		{name: "a voice grant and no voice.join", mutate: func(m *AgentManifestV1) {
			m.Channels = []ChannelGrant{{ChannelID: 7, Permissions: []ChannelPermission{ChannelPermissionVoiceListen}}}
		}},
		{name: "a rate limit on voice.join", mutate: func(m *AgentManifestV1) {
			voice(ChannelPermissionVoiceListen)(m)
			m.RateLimits = append(m.RateLimits, RateLimit{Capability: CapabilityVoiceJoin, Max: 10, WindowSeconds: 60})
		}},

		{name: "voice.join twice", mutate: func(m *AgentManifestV1) {
			m.Capabilities = append(m.Capabilities, CapabilityVoiceJoin, CapabilityVoiceJoin)
		}, wantErr: `lists capability "voice.join" more than once`},
		{name: "voice_talk twice", mutate: voice(ChannelPermissionVoiceTalk, ChannelPermissionVoiceTalk), wantErr: `lists permission "voice_talk" more than once`},
		{name: "an unknown voice permission", mutate: voice("voice_camera"), wantErr: `channel permission "voice_camera" is not one of read, post, post_net, whisper, whisper_agent, attach, voice_listen, voice_talk`},
		{name: "an unknown voice capability", mutate: func(m *AgentManifestV1) {
			m.Capabilities = append(m.Capabilities, "voice.talk")
		}, wantErr: `capability "voice.talk" is not a known capability`},
		{name: "a rate limit on voice.join twice", mutate: func(m *AgentManifestV1) {
			m.RateLimits = append(m.RateLimits,
				RateLimit{Capability: CapabilityVoiceJoin, Max: 10, WindowSeconds: 60},
				RateLimit{Capability: CapabilityVoiceJoin, Max: 5, WindowSeconds: 60})
		}, wantErr: `rate limit for "voice.join" more than once`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validAgentManifest()
			tt.mutate(&m)
			req := PutAgentManifestRequestV1{
				DisplayName: m.DisplayName, Tier: m.Tier, Capabilities: m.Capabilities,
				Channels: m.Channels, RateLimits: m.RateLimits,
			}
			for name, err := range map[string]error{"manifest": m.Validate(), "request": req.Validate()} {
				switch {
				case tt.wantErr == "" && err != nil:
					t.Errorf("%s Validate() = %v, want nil", name, err)
				case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
					t.Errorf("%s Validate() = %v, want an error containing %q", name, err, tt.wantErr)
				}
			}
		})
	}
}
