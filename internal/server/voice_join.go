package server

import (
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Which device of a person's is theirs in voice (issue #3879,
// docs/design/voice-control-plane.md §4, "Moving voice to another device").
//
// LiveKit keeps the connection that joined last, and an SDK's own reconnect
// counts as a join, so the order of the connections doesn't say which device
// the person chose last. conchd does: a page names each press of Join
// (schema.VoiceSessionRequestV1), and the last one given a session is the
// person's current join in the channel.
//
// A join's name is never logged, never in an audit row and never in an answer.

// The bound on asking whether a join is current, per principal. A page asks
// once for each connection made anew without a press, and again every few
// seconds while it has no answer; the SDK's own waits keep a connection that
// flaps from starting over once a second for long, and ten in a row are spare.
const (
	voiceJoinBurst     = 10
	voiceJoinPerSecond = 1
)

// voiceJoins is the current join of each person in each channel, by name,
// under voicePoller.mu. A missing entry is "not known": conchd has restarted,
// or the last session went to a client that names none.
//
// It outlives the person's leaving and the room, or a device that was offline
// meanwhile would come back by itself. It is bounded by one name for each
// membership: an entry goes when the person leaves, is removed or banned from
// the channel or is disabled, and when the channel is archived or closed.
type voiceJoins map[voiceShareEndKey]string

// replaced reports whether another join than this one is known to be current.
func (j voiceJoins) replaced(key voiceShareEndKey, join string) bool {
	current, known := j[key]
	return known && current != join
}

// refuses reports whether a camera's or a share's claim from join is stale.
// One the person pressed for (named false) is refused only when another join
// is current. One that continues an earlier claim is refused in doubt as well.
// A claim that names no join is from a client without them, or from the
// desktop's screen companion, and is not judged here.
func (j voiceJoins) refuses(key voiceShareEndKey, join string, named bool) bool {
	if join == "" {
		return false
	}
	current, known := j[key]
	if named {
		return !known || current != join
	}
	return known && current != join
}

// joinReplaced reports whether the person has another join since.
func (p *voicePoller) joinReplaced(channelID, principalID int64, join string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.currentJoins.replaced(voiceShareEndKey{channelID: channelID, principalID: principalID}, join)
}

// admitJoin makes the request's join the person's current one in the channel,
// and reports whether it may have a session: a rejoin may not while another
// join is current. A request that names no join leaves none known. undo is for
// a session that is not issued after all: it puts the join before it back,
// unless something has changed since, or the device it left would stop for one
// that never got in.
func (p *voicePoller) admitJoin(channelID, principalID int64, req schema.VoiceSessionRequestV1) (undo func(), ok bool) {
	key := voiceShareEndKey{channelID: channelID, principalID: principalID}
	p.mu.Lock()
	defer p.mu.Unlock()
	if req.JoinID == "" {
		// Not put back: a join that isn't known stops no device.
		delete(p.currentJoins, key)
		return func() {}, true
	}
	if req.Rejoin && p.currentJoins.replaced(key, req.JoinID) {
		return func() {}, false
	}
	before, known := p.currentJoins[key]
	p.currentJoins[key] = req.JoinID
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		switch {
		case p.currentJoins[key] != req.JoinID:
		case known:
			p.currentJoins[key] = before
		default:
			delete(p.currentJoins, key)
		}
	}, true
}

// forgetJoins drops the joins of a principal (0: of everybody) in a channel
// (0: in every one).
func (p *voicePoller) forgetJoins(channelID, principalID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if channelID != 0 && principalID != 0 {
		delete(p.currentJoins, voiceShareEndKey{channelID: channelID, principalID: principalID})
		return
	}
	for key := range p.currentJoins {
		if (channelID == 0 || key.channelID == channelID) && (principalID == 0 || key.principalID == principalID) {
			delete(p.currentJoins, key)
		}
	}
}

// writeVoiceSessionReplaced answers a request whose join is no longer the
// person's current one. It names no device.
func writeVoiceSessionReplaced(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeVoiceSessionReplaced, "you joined voice on another device")
}

// voiceJoinParam reads the join a request names (schema.VoiceJoinParam): ""
// when it names none. A malformed or repeated one is answered 400 and ok is
// false.
func voiceJoinParam(w http.ResponseWriter, q url.Values) (join string, ok bool) {
	values, named := q[schema.VoiceJoinParam]
	if !named {
		return "", true
	}
	if len(values) != 1 || schema.ValidateVoiceJoin(values[0]) != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "join must be the join_id of your session, given once")
		return "", false
	}
	return values[0], true
}

// handleVoiceSessionCurrent serves GET
// /v1/channels/{channel}/voice/session?join=…: whether that join is still the
// caller's current one in the channel. 204 says it is, 409
// voice_session_replaced that they have joined again since, and 404
// voice_session_unknown that conchd can't tell. It changes nothing and is no
// session. The checks of the caller come first and are a session's.
func (s *Server) handleVoiceSessionCurrent(w http.ResponseWriter, r *http.Request) {
	channel, caller, ok := s.voiceSessionCaller(w, r)
	if !ok {
		return
	}
	join, ok := voiceJoinParam(w, r.URL.Query())
	if !ok {
		return
	}
	if join == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "join must be the join_id of your session, given once")
		return
	}
	allowed, first, suppressed, _ := s.voice.joinQuestions.takeWithBudget(caller.ID, s.voice.now, voiceJoinBurst, time.Second/voiceJoinPerSecond)
	if !allowed {
		if first {
			slog.WarnContext(r.Context(), "voice: questions for the current join over the bound are being refused", "principal", caller.ID, "channel", channel.ID, "suppressed", suppressed)
		}
		writeRateLimited(w, &rateLimitedError{retryAfter: time.Second / voiceJoinPerSecond})
		return
	}
	s.voice.mu.Lock()
	current, known := s.voice.currentJoins[voiceShareEndKey{channelID: channel.ID, principalID: caller.ID}]
	s.voice.mu.Unlock()
	// The answer changes with the next press of Join.
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case !known:
		writeError(w, http.StatusNotFound, schema.ErrorCodeVoiceSessionUnknown, "no voice session to compare with")
	case current != join:
		writeVoiceSessionReplaced(w)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
