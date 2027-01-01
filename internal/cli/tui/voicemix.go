package tui

import (
	"context"
	"sync"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// How loud voice plays each person (issue #3752), by the web page's rule
// (web/src/voice/volumes.ts): someone blocked is silent; everyone else plays
// at the volume saved for them on the server (conch voice mute, or another
// client), else at full. A block is never saved, so lifting it leaves what was
// saved. The block list and the saved volumes are read before a join, so that
// the helper has them before the first sound; a change of the block list
// reaches a running helper. The terminal has no way to hear someone blocked
// for one session, as the web page's volume control does.

const (
	// voiceUnblockedWarning is shown in the voice strip while somebody
	// blocked may be heard: the list could not be read, or conch-voice is too
	// old to be told (it has no set_volumes).
	voiceUnblockedWarning = "blocked people can be heard"
	// voiceReadWait bounds the reads before a join: a slow server never keeps
	// anyone out of voice.
	voiceReadWait = 2 * time.Second
)

// voicePrefsAPI reads the saved volumes, apart from API so that a client
// without it plays everyone not blocked at full volume.
type voicePrefsAPI interface {
	VoicePreferences(context.Context) (schema.VoicePreferencesV1, error)
}

// voiceMix is shared by the model, which hears of block changes, and the
// commands that join, which read before joining.
type voiceMix struct {
	mu sync.Mutex
	// blocked is the list. unread is set when a join could not read it and
	// none is held. changes counts the model's updates, so that a read made
	// for a join never replaces a newer one.
	blocked map[int64]bool
	unread  bool
	changes int
	// saved is the server's volumes other than full, as last read.
	saved map[int64]int
}

// setBlocked takes the model's block list and tells ctl, if there is one.
func (x *voiceMix) setBlocked(blocked map[int64]bool, ctl voiceController) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if blocked == nil {
		blocked = map[int64]bool{}
	}
	x.blocked, x.unread = blocked, false
	x.changes++
	if ctl != nil {
		ctl.SetVolumes(x.volumesLocked())
	}
}

// setUnread notes that the model could not read the list.
func (x *voiceMix) setUnread() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.unread = x.blocked == nil
}

// prepare reads the block list and the saved volumes and gives ctl the result.
// What cannot be read stays as it was.
func (x *voiceMix) prepare(ctx context.Context, api API, ctl voiceController) {
	ctx, cancel := context.WithTimeout(ctx, voiceReadWait)
	defer cancel()
	x.mu.Lock()
	changes := x.changes
	x.mu.Unlock()
	var blocked map[int64]bool
	var read bool
	if blocks, ok := api.(blockAPI); ok {
		list, err := blocks.ListBlocks(ctx)
		if noBlockList(err) {
			blocked = map[int64]bool{}
		}
		if err == nil {
			blocked = make(map[int64]bool, len(list.Blocks))
			for _, b := range list.Blocks {
				blocked[b.PrincipalID] = true
			}
		}
		read = err == nil || noBlockList(err)
	} else {
		read = true
	}
	var saved map[int64]int
	if prefs, ok := api.(voicePrefsAPI); ok {
		if doc, err := prefs.VoicePreferences(ctx); err == nil {
			saved = make(map[int64]int, len(doc.Volumes))
			for _, v := range doc.Volumes {
				saved[v.PrincipalID] = v.VolumePercent
			}
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	switch {
	case x.changes != changes:
		// The model has said something newer.
	case read:
		x.blocked, x.unread = blocked, false
	case x.blocked == nil:
		x.unread = true
	}
	if saved != nil {
		x.saved = saved
	}
	ctl.SetVolumes(x.volumesLocked())
}

// volumesLocked is who plays at other than full volume.
func (x *voiceMix) volumesLocked() map[int64]int {
	out := make(map[int64]int, len(x.saved)+len(x.blocked))
	for id, percent := range x.saved {
		if percent != schema.MaxVoiceVolumePercent {
			out[id] = percent
		}
	}
	for id := range x.blocked {
		out[id] = 0
	}
	return out
}

// reset forgets one account's list and volumes.
func (x *voiceMix) reset() {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.blocked, x.saved, x.unread = nil, nil, false
	x.changes++
}

// voiceBlockWarning is the warning the strip shows of the voice running, or "".
func (m Model) voiceBlockWarning() string {
	st := m.vc.status
	if m.vc.owner == nil || !m.vc.voiceActive() || st.Protocol == "" {
		return ""
	}
	mix := &m.vc.owner.mix
	mix.mu.Lock()
	defer mix.mu.Unlock()
	if mix.unread || (len(mix.blocked) > 0 && st.Protocol != schema.VoiceControlSchemaV6) {
		return voiceUnblockedWarning
	}
	return ""
}

// voiceBlocks hands the block list to voice.
func (m Model) voiceBlocks(blocked map[int64]bool) {
	if m.vc.owner == nil {
		return
	}
	ctl, _, _ := m.vc.owner.current()
	m.vc.owner.mix.setBlocked(blocked, ctl)
}
