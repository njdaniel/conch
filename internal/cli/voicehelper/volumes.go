package voicehelper

import (
	"context"
	"maps"
	"slices"

	"github.com/njdaniel/conch/pkg/schema"
)

// How loud each person is played (set_volumes, v6). The owner says it for
// everyone at once; a helper is written only what differs from what it has
// acknowledged, and a person no longer named is written back at full volume, so
// that nobody stays silent after an unblock. Nothing here is logged: who is
// turned down is private to the person.

// SetVolumes is how loud every person is played from now on, in percent by
// principal id: 0 is silence, and who is not in it is played as sent. It does
// not wait: it holds for the running helper, if that speaks v6, and for every
// later one, whose Join returns only once that helper has them. An older
// helper is told nothing and plays everyone (Status.Protocol says which).
func (s *Supervisor) SetVolumes(volumes map[int64]int) {
	want := make(map[int64]int64, len(volumes))
	for id, percent := range volumes {
		if id >= 1 && id <= schema.VoiceControlMaxID && percent >= 0 && percent < schema.MaxVoiceVolumePercent {
			want[id] = int64(percent)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if maps.Equal(s.volumes, want) {
		return
	}
	s.volumes = want
	if r := s.cur; r != nil && r.ready {
		s.startVolumesLocked(r)
	}
}

// startVolumesLocked writes, without waiting, what r's helper does not have.
func (s *Supervisor) startVolumesLocked(r *run) {
	if !isV6(r.version) || r.stopping || r.broken {
		return
	}
	// A failure ends or has ended the helper, which its status says.
	go func() { _ = s.syncVolumes(context.Background(), r, false) }()
}

// syncVolumes writes set_volumes until r's helper has what SetVolumes last
// said. The first of a session is written even with nobody to name: the helper
// waits for it.
func (s *Supervisor) syncVolumes(ctx context.Context, r *run, first bool) error {
	r.volMu.Lock()
	defer r.volMu.Unlock()
	for due := first; ; due = false {
		s.mu.Lock()
		want := s.volumes
		s.mu.Unlock()
		changed := volumeChanges(r.sent, want)
		if len(changed) == 0 && !due {
			return nil
		}
		for {
			n := min(len(changed), schema.VoiceControlMaxVolumesPerLine)
			line, rest := changed[:n], changed[n:]
			err := s.exchange(ctx, r, schema.VoiceControlCommandKind(schema.VoiceControlCommandV6SetVolumes),
				func(id int64) schema.VoiceControlMessage { return setVolumesMsg(id, line, len(rest) > 0) })
			if err != nil {
				return err
			}
			if r.sent == nil {
				r.sent = make(map[int64]int64)
			}
			for _, v := range line {
				if v.VolumePercent == schema.MaxVoiceVolumePercent {
					delete(r.sent, v.PrincipalID)
				} else {
					r.sent[v.PrincipalID] = v.VolumePercent
				}
			}
			if changed = rest; len(changed) == 0 {
				break
			}
		}
	}
}

// volumeChanges is what to write to a helper that has sent to make it have
// want, in id order; never nil, as the line needs a list.
func volumeChanges(sent, want map[int64]int64) []schema.VoiceControlVolumeV6 {
	changed := []schema.VoiceControlVolumeV6{}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if have, ok := sent[id]; !ok || have != want[id] {
			changed = append(changed, schema.VoiceControlVolumeV6{PrincipalID: id, VolumePercent: want[id]})
		}
	}
	for _, id := range slices.Sorted(maps.Keys(sent)) {
		if _, ok := want[id]; !ok {
			changed = append(changed, schema.VoiceControlVolumeV6{PrincipalID: id, VolumePercent: schema.MaxVoiceVolumePercent})
		}
	}
	return changed
}
