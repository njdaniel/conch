package tui

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/cli"
	"github.com/njdaniel/conch/pkg/schema"
)

// mixAPI is a block list and the saved volumes.
type mixAPI struct {
	*blocksAPI
	saved    map[int64]int
	savedErr error
	// during runs while the block list is being read.
	during func()
}

func (a mixAPI) ListBlocks(ctx context.Context) (schema.ListBlocksResponseV1, error) {
	list, err := a.blocksAPI.ListBlocks(ctx)
	if a.during != nil {
		a.during()
	}
	return list, err
}

func (a mixAPI) VoicePreferences(context.Context) (schema.VoicePreferencesV1, error) {
	doc := schema.VoicePreferencesV1{Volumes: []schema.VoiceVolumeV1{}}
	for id, percent := range a.saved {
		doc.Volumes = append(doc.Volumes, schema.VoiceVolumeV1{PrincipalID: id, VolumePercent: percent})
	}
	return doc, a.savedErr
}

func (f *fakeVoice) lastVolumes() map[int64]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.volumes) == 0 {
		return nil
	}
	return f.volumes[len(f.volumes)-1]
}

// TestVoiceVolumesAtJoin: the helper is given who is blocked and what is saved
// before it is asked to join, and again before a retry.
func TestVoiceVolumesAtJoin(t *testing.T) {
	failedRead := []blocksLoaded{{err: errors.New("boom")}}
	tests := []struct {
		name string
		api  mixAPI
		// held is the list the model already has, if any.
		held       []int64
		command    string
		want       map[int64]int
		wantUnread bool
	}{
		{name: "blocked and saved", command: "/voice join",
			api:  mixAPI{blocksAPI: &blocksAPI{answers: []blocksLoaded{blockList(7, 8)}}, saved: map[int64]int{5: 40, 7: 90, 9: 100}},
			want: map[int64]int{5: 40, 7: 0, 8: 0}},
		{name: "before a retry", command: "/voice retry",
			api:  mixAPI{blocksAPI: &blocksAPI{answers: []blocksLoaded{blockList(7)}}},
			want: map[int64]int{7: 0}},
		{name: "a list that cannot be read", command: "/voice join", wantUnread: true,
			api:  mixAPI{blocksAPI: &blocksAPI{answers: failedRead}, saved: map[int64]int{5: 40}},
			want: map[int64]int{5: 40}},
		{name: "a failed read keeps the list held", command: "/voice join", held: []int64{7},
			api:  mixAPI{blocksAPI: &blocksAPI{answers: failedRead}},
			want: map[int64]int{7: 0}},
		{name: "saved volumes that cannot be read", command: "/voice join",
			api:  mixAPI{blocksAPI: &blocksAPI{answers: []blocksLoaded{blockList(7)}}, saved: map[int64]int{5: 40}, savedErr: errors.New("boom")},
			want: map[int64]int{7: 0}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, fake, _ := voiceTestModel(t)
			m.api = tt.api
			if tt.held != nil {
				m, _ = update(m, blockList(tt.held...))
			}
			if tt.command == "/voice retry" {
				m = withHelper(t, m, failed("general", "internal_error"))
			}
			// Join and Retry are recorded after the volumes, or not at all.
			fake.before = func() {
				if got := fake.lastVolumes(); !maps.Equal(got, tt.want) {
					t.Errorf("at the join: volumes %v, want %v", got, tt.want)
				}
			}
			_, cmd := submitText(t, m, tt.command)
			drain(cmd)
			if got := fake.lastVolumes(); !maps.Equal(got, tt.want) {
				t.Errorf("volumes %v, want %v", got, tt.want)
			}
			if unread := m.vc.owner.mix.unread; unread != tt.wantUnread {
				t.Errorf("list unread %v, want %v", unread, tt.wantUnread)
			}
		})
	}
}

// TestVoiceVolumesFollowBlocks: a block and an unblock reach the helper, and
// lifting one leaves what was saved.
func TestVoiceVolumesFollowBlocks(t *testing.T) {
	m, fake, _ := voiceTestModel(t)
	m = withHelper(t, m, connected("general"))
	m.vc.owner.mix.saved = map[int64]int{7: 30}
	for _, step := range []struct {
		blocked []int64
		want    map[int64]int
	}{
		{blocked: []int64{7, 8}, want: map[int64]int{7: 0, 8: 0}},
		{want: map[int64]int{7: 30}},
	} {
		m, _ = update(m, blockList(step.blocked...))
		if got := fake.lastVolumes(); !maps.Equal(got, step.want) {
			t.Errorf("blocked %v: volumes %v, want %v", step.blocked, got, step.want)
		}
	}
}

// TestVoiceReadDoesNotReplaceANewerList: a change that arrives while a join is
// reading stands.
func TestVoiceReadDoesNotReplaceANewerList(t *testing.T) {
	m, fake, _ := voiceTestModel(t)
	mix := &m.vc.owner.mix
	m.api = mixAPI{blocksAPI: &blocksAPI{}, during: func() { mix.setBlocked(map[int64]bool{7: true}, nil) }}
	_, cmd := submitText(t, m, "/voice join")
	drain(cmd)
	if got := fake.lastVolumes(); !maps.Equal(got, map[int64]int{7: 0}) {
		t.Errorf("volumes %v", got)
	}
}

// TestVoiceBlockWarning: the voice line says when somebody blocked may be
// heard, and says nothing when they cannot.
func TestVoiceBlockWarning(t *testing.T) {
	v2, v6 := schema.VoiceControlSchemaV2, schema.VoiceControlSchemaV6
	tests := []struct {
		name     string
		protocol string
		answer   blocksLoaded
		want     bool
	}{
		{name: "a helper that takes volumes", protocol: v6, answer: blockList(7)},
		{name: "an older helper", protocol: v2, answer: blockList(7), want: true},
		{name: "an older helper, nobody blocked", protocol: v2, answer: blockList()},
		{name: "a list that cannot be read", protocol: v6, answer: blocksLoaded{err: errors.New("boom")}, want: true},
		{name: "a server with no list for this caller", protocol: v2, answer: blocksLoaded{err: &cli.ServerError{Status: 403, Code: schema.ErrorCodeHumanRequired}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, _, _ := voiceTestModel(t)
			st := connected("general")
			st.Protocol = tt.protocol
			m = withHelper(t, m, st)
			m, _ = update(m, tt.answer)
			line := m.voiceSelf()
			if got := strings.Contains(line, voiceUnblockedWarning); got != tt.want {
				t.Errorf("%q: warned %v, want %v", line, got, tt.want)
			}
			// What the microphone is doing still leads the line.
			if !strings.HasPrefix(line, "voice: #general · mic on") {
				t.Errorf("line %q", line)
			}
		})
	}
}

// TestVoiceStatusPageV6: the talk mode and speakers are said for a v6 helper
// as for a v2 one.
func TestVoiceStatusPageV6(t *testing.T) {
	m, _, _ := voiceTestModel(t)
	st := connected("general")
	st.Protocol, st.TalkMode, st.Playback = schema.VoiceControlSchemaV6, schema.VoiceControlTalkModeOpen, schema.VoiceControlPlaybackOn
	m = withHelper(t, m, st)
	page := strings.Join(m.voiceStatusLines(200), "\n")
	for _, want := range []string{"talk mode", "speakers"} {
		if !strings.Contains(page, want) {
			t.Errorf("no %q in:\n%s", want, page)
		}
	}
}
