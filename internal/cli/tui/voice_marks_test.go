package tui

import (
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

// An agent in voice is marked "[agent]" from the member list's kind, in the
// roster, the sharers sentence and the people pane (issue #3245).
func TestVoiceMarksAgents(t *testing.T) {
	const human, agent = 5, 9
	tests := []struct {
		name     string
		bot      string // the agent's name in the member list
		humanIs  string // the human's name in the member list
		sharing  []int64
		width    int
		wantLine string
		wantPane []string // substrings of the people pane, in order of its lines
		paneCols int
	}{
		{
			name: "one human and one agent", bot: "bot", humanIs: "bob", width: 80, paneCols: 40,
			wantLine: "voice: 5 bob  9 bot [agent]",
			wantPane: []string{"bob", "bot [agent]"},
		},
		{
			name: "an agent sharing", bot: "bot", humanIs: "bob", sharing: []int64{agent}, width: 200, paneCols: 60,
			wantLine: "voice: 5 bob  9 bot [agent] · bot [agent] is sharing a screen",
			wantPane: []string{"bob", "bot [agent]", "bot [agent] is sharing a screen"},
		},
		{
			name: "a name cannot pose as the badge", bot: "bot", humanIs: "[agent]", width: 80, paneCols: 40,
			wantLine: `voice: 5 \[agent]  9 bot [agent]`,
			wantPane: []string{`\[agent]`, "bot [agent]"},
		},
		{
			name: "a long agent name gives way to the badge", bot: "a-very-long-agent-name", humanIs: "bob", width: 80, paneCols: 20,
			wantLine: "voice: 5 bob  9 a-very-long-agent-name [agent]",
			wantPane: []string{"bob", "… [agent]"},
		},
		{
			name: "no room for an entry counts it, unmarked", bot: "bot", humanIs: "bob", width: 22, paneCols: 40,
			wantLine: "voice: 5 bob  +1",
			wantPane: []string{"bob", "bot [agent]"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := voiceModelFor(t)
			m.userName = ""
			m.members["general"] = map[int64]schema.ChannelMemberV1{
				human: {PrincipalID: human, Name: tt.humanIs, Kind: schema.PrincipalHuman},
				agent: {PrincipalID: agent, Name: tt.bot, Kind: schema.PrincipalAgent},
			}
			people := []schema.VoiceParticipantV2{person(human, false), person(agent, false)}
			for i := range people {
				for _, id := range tt.sharing {
					if people[i].PrincipalID == id {
						people[i].Sharing = true
					}
				}
			}
			m, _ = update(m, voicePresenceReceived{gen: m.voice.gen, doc: presence(true, true, people...)})
			if got := m.voiceLine(tt.width); got != tt.wantLine {
				t.Errorf("voice line = %q, want %q", got, tt.wantLine)
			}
			lines := m.voicePeople(tt.paneCols)
			if len(lines) != len(tt.wantPane)+1 {
				t.Fatalf("pane = %q, want a head and %d lines", lines, len(tt.wantPane))
			}
			for i, want := range tt.wantPane {
				if got := lines[i+1]; !strings.Contains(got, want) {
					t.Errorf("pane line %d = %q, want it to contain %q", i+1, got, want)
				}
				if got := cellWidth(lines[i+1]); got > tt.paneCols {
					t.Errorf("pane line %d is %d cells, want at most %d", i+1, got, tt.paneCols)
				}
			}
			if strings.Contains(lines[1], " [agent]") {
				t.Errorf("the human is marked: %q", lines[1])
			}
		})
	}
}
