package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Voice-only participant removal (docs/design/moderation.md §4, issue #850).
//
// DELETE /v1/channels/{channel}/voice/participants/{principal_id} is in the
// accessChannelManager class: the guard admits an owner, an operator holding
// manage_channels, or a manager of this channel who is a member, and answers
// the uniform 404 for a channel the caller may not administer, before the
// target is read. The target is an identity, never looked up: an unknown id,
// an agent and a person who is not in voice all answer 204, so the response
// reveals only the caller's standing. In a temporary room (issue #3234) a
// manager of the room's lobby passes too, and the room's owner, or such a
// manager, is refused a member who holds manage_channels or is an owner (403).
// Membership, credentials, the voice grant
// and history are not touched; no room is rotated.

// handleVoiceParticipantRemove serves the route above.
func (s *Server) handleVoiceParticipantRemove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	targetID, ok := pathID(w, r, "principal_id", "principal")
	if !ok {
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		logStoreErr(ctx, "voice: find channel failed", err)
		writeInternalError(w)
		return
	}
	if !channelIDMatches(w, r, channel.ID) {
		return
	}
	var callerID int64
	if caller, ok := callerFrom(ctx); ok {
		callerID = caller.ID
	}
	// The standing is read again before anything is done: a grant revoked
	// after the guard is met here (design §3.1, §4.1).
	if err := s.store.CheckVoiceModerator(ctx, channel.ID, callerID, targetID); s.writeMemberError(w, r, err) {
		return
	}
	kickErr := s.voiceParticipantKick(ctx, channel.ID, targetID)
	result := "completed"
	if kickErr != nil {
		result = "failed"
		slog.ErrorContext(ctx, "voice: removing a participant failed; the moderator may retry", "channel", channel.ID, "principal", targetID, "error", kickErr)
	}
	// One row per authorized request, whatever came of it. Neither a room
	// name nor anything LiveKit said is in it.
	_, auditErr := s.store.AppendAuditEvent(context.WithoutCancel(ctx), auditActor(ctx), store.AuditVoiceParticipantKicked,
		fmt.Sprintf("channel:%d", channel.ID), fmt.Sprintf("principal=%d result=%s", targetID, result))
	if kickErr != nil {
		if auditErr != nil {
			slog.ErrorContext(ctx, "voice: audit write failed", "action", store.AuditVoiceParticipantKicked, "error", auditErr)
		}
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodeVoiceUnavailable, "voice is temporarily unavailable; the participant may not have been removed, retry")
		return
	}
	if auditErr != nil {
		// Fail closed on the record: the removal happened and is idempotent,
		// so a retry is safe.
		slog.ErrorContext(ctx, "voice: audit write failed", "action", store.AuditVoiceParticipantKicked, "error", auditErr)
		writeInternalError(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// voiceParticipantKick removes principalID from voice in channelID and no
// further, and reports whether every current room of the channel was cleared.
//
//  1. Their presence sockets in the channel close, saying they were removed
//     from voice and not from the channel (close 1008, text
//     schema.SocketCloseVoiceRemoved); message, events and occupancy sockets
//     stay.
//  2. They leave presence in every current room of the channel and whatever
//     the transmit rule had open for them is closed, before LiveKit is asked.
//  3. LiveKit is asked to remove p<id> (and its companion and viewer) from
//     every current room, net rooms included, bounded by voiceEvictTimeout. No
//     room is rotated: they remain entitled and the others stay connected.
//
// With LiveKit unconfigured there is no media participant, and the result is
// nil. A failed room list or removal is an error; the caller answers 503.
func (s *Server) voiceParticipantKick(ctx context.Context, channelID, principalID int64) error {
	s.voice.kickPrincipal(channelID, principalID)
	if s.lk == nil {
		return nil
	}
	// A caller who hangs up must not cancel a security action.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	rooms, err := s.voice.channelRooms(ctx, channelID)
	if err != nil {
		// Presence cannot be settled for rooms that are not known. Say so.
		return fmt.Errorf("list rooms: %w", err)
	}
	type forgotten struct {
		was voiceSeen
		ok  bool
	}
	gone := make([]forgotten, len(rooms))
	for i, room := range rooms {
		gone[i].was, gone[i].ok = s.voice.forget(ctx, room.RoomName, principalID)
	}
	// A share or camera claim of theirs in flight is waited for and ended.
	s.voice.endSharesOf(ctx, principalID, channelID, voiceShareStopAccessLost)
	s.voice.endCamerasOf(ctx, principalID, channelID, voiceCameraStopAccessLost)
	identity := voiceIdentity(principalID)
	errs := make([]error, len(rooms))
	var wg sync.WaitGroup
	sem := make(chan struct{}, voicePollConcurrency)
	for i, room := range rooms {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			errs[i] = s.voice.evictForgotten(ctx, room, principalID, identity, voiceReasonModeratorKick, gone[i].was, gone[i].ok)
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Muting a person in voice for everyone (docs/design/moderation.md §12, issue
// #3607).
//
// PUT and DELETE .../voice/participants/{principal_id}/mute and GET
// .../voice/mutes are for whoever may remove somebody from voice, by the same
// guard and, under the write lock, the same standing. Whether somebody is
// muted is a row in the store (store/voice_mutes.go). Everything conchd tells
// LiveKit about a microphone is worked out from that row at the moment it is
// said: every permission it writes (setPublishPermission) and every join token
// (voiceGrantOnce). So a mute outlives a connection, a token and a restart, and
// no other code has to know about it.
//
// How long somebody can still be heard after the row is committed (§12.4):
//
//   - the route itself closes the microphone in LiveKit before it answers;
//   - somebody who joins, or joins again, with a token from before the mute,
//     and somebody whose microphone the route could not close, until the next
//     pass over the room, at most voicePassGapMax and the pass itself later
//     (repairMutes). While LiveKit doesn't answer the passes back off, up to
//     voiceBackoffMax, so after an outage it can take that long. A client made to keep such a token can do that again on
//     every connection. This is accepted: the room is not rotated, not for an
//     agent either, because that would cut everybody off at every mute. The
//     ban is for whoever does it.
//
// The microphone is all that is muted: a camera, a screen share and the
// share's sound go on.

// voiceMuteSeen is what conchd last read of one person's mute, for presence. at
// is the room's count (voiceRoomState.seq) when a permission was written by it,
// 0 when a pass read it: a pass that began before that write read something
// older and leaves it.
type voiceMuteSeen struct {
	muted bool
	at    uint64
}

// handleVoiceMute serves PUT .../voice/participants/{principal_id}/mute.
func (s *Server) handleVoiceMute(w http.ResponseWriter, r *http.Request) {
	s.serveVoiceMute(w, r, s.store.MuteInVoice, false)
}

// handleVoiceUnmute serves DELETE .../voice/participants/{principal_id}/mute.
func (s *Server) handleVoiceUnmute(w http.ResponseWriter, r *http.Request) {
	s.serveVoiceMute(w, r, s.store.UnmuteInVoice, true)
}

// serveVoiceMute saves the change and then has LiveKit follow it, also when it
// changed nothing, so that repeating a request finishes one that a crash cut
// short. The answer is 204 once the row is as asked, whatever LiveKit said:
// the passes bring it about.
func (s *Server) serveVoiceMute(w http.ResponseWriter, r *http.Request, write func(ctx context.Context, actor string, channelID, principalID, actorID int64) (bool, error), lift bool) {
	ctx := r.Context()
	targetID, ok := pathID(w, r, "principal_id", "principal")
	if !ok {
		return
	}
	channel, callerID, ok := s.voiceModerated(w, r)
	if !ok {
		return
	}
	changed, err := write(ctx, auditActor(ctx), channel.ID, targetID, callerID)
	if s.writeMemberError(w, r, err) {
		return
	}
	slog.DebugContext(ctx, "voice: a moderator's mute was saved", "channel", channel.ID, "principal", targetID, "changed", changed)
	s.voice.applyVoiceMute(ctx, channel.ID, targetID, lift)
	w.WriteHeader(http.StatusNoContent)
}

// voiceModerated is the channel a voice moderation names and the caller's id, 0
// with authentication off. It writes the refusal and returns false when there
// is no such channel, and when the name is another channel's than the
// request's channel_id (issue #3736): a mute never lands in the channel that
// took the name.
func (s *Server) voiceModerated(w http.ResponseWriter, r *http.Request) (store.Channel, int64, bool) {
	ctx := r.Context()
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return store.Channel{}, 0, false
	}
	if err != nil {
		logStoreErr(ctx, "voice: find channel failed", err)
		writeInternalError(w)
		return store.Channel{}, 0, false
	}
	if !channelIDMatches(w, r, channel.ID) {
		return store.Channel{}, 0, false
	}
	caller, _ := callerFrom(ctx)
	return channel, caller.ID, true
}

// handleListVoiceMutes serves GET /v1/channels/{channel}/voice/mutes: one page
// of the channel's members who are muted for everyone, by whom and since when.
// ?after=<principal_id> continues after a page's next_after.
func (s *Server) handleListVoiceMutes(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	after, err := nonNegativeQueryInt64(r, "after", 0)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "after must be a non-negative integer")
		return
	}
	channel, callerID, ok := s.voiceModerated(w, r)
	if !ok {
		return
	}
	mutes, more, err := s.store.ListVoiceMutes(ctx, channel.ID, callerID, after, schema.MaxChannelVoiceMutesPage)
	if s.writeMemberError(w, r, err) {
		return
	}
	out := schema.ListChannelVoiceMutesResponseV1{Mutes: make([]schema.ChannelVoiceMuteV1, 0, len(mutes))}
	for _, m := range mutes {
		out.Mutes = append(out.Mutes, schema.ChannelVoiceMuteV1{
			PrincipalID: m.PrincipalID, Name: m.Name, CreatedBy: m.CreatedBy, CreatedAt: schema.NewTimestamp(m.CreatedAt),
		})
	}
	if more {
		out.NextAfter = mutes[len(mutes)-1].PrincipalID
	}
	writeJSON(w, http.StatusOK, out)
}

// applyVoiceMute writes principalID's permission in channelID's room again,
// after a mute of theirs was saved or lifted. It takes the room's claims, so a
// claim or a withdrawal that is running is finished first, and what it wrote is
// replaced: whatever that one read of the mute, this one reads what is saved
// now. A failure is logged and left to the next pass.
//
// After a lift it gives nothing to somebody who has no right to be in the
// room, or of whom that cannot be read: the passes decide about them.
//
// A room the poller does not hold has nobody in it, or conchd has just started
// and the first pass over it does this.
func (p *voicePoller) applyVoiceMute(ctx context.Context, channelID, principalID int64, lift bool) {
	if p.s.lk == nil {
		return
	}
	// A moderator who hangs up must not cancel this.
	ctx = context.WithoutCancel(ctx)
	may := true
	if lift {
		rctx, cancel := context.WithTimeout(ctx, voiceEvictTimeout)
		_, lost, err := p.entitle(rctx, voiceIdentity(principalID), channelID)
		cancel()
		if err != nil {
			slog.ErrorContext(ctx, "voice: entitlement check after a lifted mute failed; passes retry", "channel", channelID, "principal", principalID, "error", err)
		}
		may = err == nil && lost == ""
	}
	p.mu.Lock()
	var rooms []*voiceRoomState
	for _, r := range p.rooms {
		// A lifted mute gives nothing in a room where not everybody may
		// publish: who may there isn't known here.
		if r.channelID == channelID && (r.publishes || !lift) {
			rooms = append(rooms, r)
		}
	}
	p.mu.Unlock()
	for _, r := range rooms {
		r.claims.Lock()
		if !may || !p.writeMicrophone(ctx, r, principalID) {
			p.markRoom(r)
		}
		r.claims.Unlock()
	}
}

// writeMicrophone writes principalID's permission in r as it should be now: the
// microphone by their mute, and the share and the camera they hold. It reports
// false when that failed and a pass must try again. The caller holds r's claims
// and knows that they may be in the room, or that they are muted.
func (p *voicePoller) writeMicrophone(ctx context.Context, r *voiceRoomState, principalID int64) bool {
	ctx, cancel := context.WithTimeout(ctx, voiceEvictTimeout)
	defer cancel()
	p.mu.Lock()
	gone, share := r.retired, p.shareHeldLocked(r, principalID)
	p.mu.Unlock()
	if gone {
		return true
	}
	// Every member may publish in a channel-wide room (r.publishes); what
	// LiveKit lists says nothing of that once somebody was muted. In any other
	// room this only takes a microphone away.
	if _, err := p.setPublishPermission(ctx, r, principalID, voiceRolePerson, publishInput{canPublish: r.publishes, share: share}); err != nil {
		slog.WarnContext(ctx, "voice: setting a microphone by a moderator's mute failed; passes retry", "channel", r.channelID, "principal", principalID, "error", err)
		return false
	}
	return true
}

// repairMutes is a pass's part in the mutes: whoever LiveKit lists with a
// microphone against their mute, or without one and not muted, has their
// permission written again (§12.3). That covers a token from before the mute
// or the lift, a restart, a call to LiveKit that failed and one it answered
// late. What the pass read only finds them: the write reads the mute itself.
// seen is who the pass found entitled; agents is the agents listed, or unknown.
// It reports whether the next pass must look at the room whatever its state.
func (p *voicePoller) repairMutes(ctx context.Context, r *voiceRoomState, seen map[int64]livekit.Participant, fold voiceFold, agents []int64, agentsUnknown bool) (again bool) {
	if !fold.mutesKnown || ctx.Err() != nil {
		return false
	}
	var wrong []int64
	for _, part := range fold.listed {
		pid, role, ok := parseVoiceParticipant(part.Identity)
		if !ok || role != voiceRolePerson {
			continue
		}
		if slices.Contains(fold.mutes, pid) {
			// Also when LiveKit does not say what they may publish.
			if part.MicrophoneGranted || part.MicrophonePublished || !part.PermissionKnown {
				wrong = append(wrong, pid)
			}
			continue
		}
		// Only where everybody may publish: a net's monitor is without a
		// microphone by right.
		if _, entitled := seen[pid]; !r.publishes || !entitled || !fold.direct[pid] || !part.PermissionKnown || part.MicrophoneGranted {
			continue
		}
		if agentsUnknown || slices.Contains(agents, pid) {
			// An agent may have been let in only to listen.
			switch terms, err := p.s.permissionTerms(ctx, r.channelID, pid); {
			case err != nil:
				slog.ErrorContext(ctx, "voice: read what a participant may do failed; the next pass retries", "channel", r.channelID, "principal", pid, "error", err)
				again = true
				continue
			case !terms.talk:
				continue
			}
		}
		wrong = append(wrong, pid)
	}
	if len(wrong) == 0 {
		return again
	}
	r.claims.Lock()
	defer r.claims.Unlock()
	for _, pid := range wrong {
		slog.DebugContext(ctx, "voice: a microphone does not match its mute; setting it again", "channel", r.channelID, "principal", pid)
		if !p.writeMicrophone(ctx, r, pid) {
			again = true
		}
	}
	return again
}

// noteMuteLocked remembers what was read of principalID's mute when a
// permission of theirs was written, for presence, and tells the channel when
// that is new. The caller holds p.mu.
func (p *voicePoller) noteMuteLocked(r *voiceRoomState, principalID int64, muted bool) {
	was := r.mutes[principalID].muted
	if r.mutes == nil {
		r.mutes = map[int64]voiceMuteSeen{}
	}
	r.seq++
	r.mutes[principalID] = voiceMuteSeen{muted: muted, at: r.seq}
	if was != muted {
		p.notifyLocked(r.channelID)
	}
}

// foldMutesLocked is noteMuteLocked for a whole pass: it takes over what the
// pass read, except for anybody whose permission was written since the pass
// began, and reports whether that changes what presence shows of next. The
// caller holds p.mu.
func (p *voicePoller) foldMutesLocked(r *voiceRoomState, fold voiceFold, next map[int64]voiceSeen, since uint64) (changed bool) {
	if !fold.mutesKnown {
		return false
	}
	mutes := make(map[int64]voiceMuteSeen, len(fold.mutes))
	for _, pid := range fold.mutes {
		mutes[pid] = voiceMuteSeen{muted: true}
	}
	for pid, m := range r.mutes {
		if m.at > since {
			mutes[pid] = m
		}
	}
	for pid := range next {
		changed = changed || r.mutes[pid].muted != mutes[pid].muted
	}
	r.mutes = mutes
	return changed
}
