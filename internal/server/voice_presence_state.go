package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// A separate per-principal budget leaves transmit reports their full allowance.
const (
	voicePresenceStateBurst     = 6
	voicePresenceStatePerSecond = 2
	voicePresenceWakeInterval   = 250 * time.Millisecond
)

var (
	errVoicePresenceStateStale   = errors.New("voice: presence state revision already applied or superseded")
	errVoicePresenceNoConnection = errors.New("voice: presence update has no matching connection")
	errVoicePresenceUnobserved   = errors.New("voice: presence update needs a fresh observation of the connection")
)

// handleVoicePresenceState replaces the caller's mute and deafen controls
// for their observed microphone connection.
func (s *Server) handleVoicePresenceState(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	channel, caller, ok := s.voiceSessionCaller(w, r)
	if !ok {
		return
	}
	allowed, audit, suppressed, at := s.voice.presenceUpdates.takeWithBudget(caller.ID, s.voice.now, voicePresenceStateBurst, time.Second/voicePresenceStatePerSecond)
	if !allowed {
		if audit {
			slog.WarnContext(ctx, "voice: presence state updates over the bound are being refused", "principal", caller.ID, "channel", channel.ID, "suppressed", suppressed)
			s.voice.writeEvents(ctx, voiceEvent{
				actor: fmt.Sprintf("principal:%d", caller.ID), action: store.AuditVoicePresenceStateRateLimited, channelID: channel.ID,
				detail: fmt.Sprintf("channel=%d burst=%d per_second=%d window_seconds=%d suppressed=%d",
					channel.ID, voicePresenceStateBurst, voicePresenceStatePerSecond, int(voiceReportRefusalWindow/time.Second), suppressed),
				at: at,
			})
		}
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited, "too many voice presence state updates")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, voiceReportMaxBytes)
	state, err := schema.DecodeVoicePresenceStateV1(r.Body)
	if err != nil {
		writeVoiceBodyError(w, err, "request body must contain participant_sid, a positive revision and optional muted and deafened booleans")
		return
	}
	credID, ok := credentialIDFrom(ctx)
	if !ok {
		writeVoiceNoSession(w)
		return
	}
	room, held, err := s.voiceHeldRoom(ctx, channel.ID, caller.ID, credID)
	if err != nil {
		slog.ErrorContext(ctx, "voice: holder check for a presence state update failed", "channel", channel.ID, "error", err)
		writeInternalError(w)
		return
	}
	if !held {
		writeVoiceNoSession(w)
		return
	}
	identity := voiceIdentity(caller.ID)
	owner := s.lk.PresenceOwner(room.RoomName, identity, credID)
	current, err := s.voice.setPresenceState(ctx, room, caller.ID, owner, state)
	switch {
	case errors.Is(err, errVoicePresenceStateStale):
		writeJSON(w, http.StatusConflict, schema.Error{
			Code: schema.ErrorCodeVoicePresenceStateStale, Message: "voice presence state revision already applied or superseded",
			CurrentRevision: current,
		})
	case errors.Is(err, errVoicePresenceUnobserved):
		// The SDK can be connected before the next presence pass, especially
		// on a fast rejoin while the cached participant still has the old SID.
		// Ask LiveKit whether this exact connection is up. Only the poller
		// applies controls, so a confirmed connection can retry without a
		// conflict while the roster catches up.
		part, found, lookupErr := s.lk.GetParticipant(ctx, room.RoomName, identity)
		if lookupErr == nil && found && part.SID == state.ParticipantSID && part.Metadata == owner {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		writeVoiceNoSession(w)
	case err != nil:
		writeVoiceNoSession(w)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

type voicePresenceWake struct {
	timer   *time.Timer
	pending bool
}

// The first control change wakes the channel immediately. Further changes
// share one trailing wake so subscribers see the latest state after a burst.
func (p *voicePoller) notifyPresenceStateLocked(channelID int64) {
	if wake := p.presenceWakes[channelID]; wake != nil {
		wake.pending = true
		return
	}
	if p.presenceWakes == nil {
		p.presenceWakes = make(map[int64]*voicePresenceWake)
	}
	wake := &voicePresenceWake{}
	p.presenceWakes[channelID] = wake
	p.notifyLocked(channelID)
	wake.timer = time.AfterFunc(voicePresenceWakeInterval, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.closed || !wake.pending {
			delete(p.presenceWakes, channelID)
			return
		}
		wake.pending = false
		p.notifyLocked(channelID)
		wake.timer.Reset(voicePresenceWakeInterval)
	})
}
