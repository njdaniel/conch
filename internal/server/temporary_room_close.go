package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Closing temporary rooms (Permissions V2 B3g, issue #3236;
// docs/design/permissions-v2/03-design.md §6.2). The store closes a room, in
// one transaction (closeTemporaryRoomTx). This file is what decides that one
// is empty, what is ended after the commit, the two routes, and the purge.
//
// The voice poller is what knows who is in a room, so it keeps the timers. It
// keeps one roomWatch for each live temporary room and none for any other
// channel: every hook in voice_presence.go does nothing for a channel that has
// no watch.

// roomArrivalTime is the least time a room is kept after a person was given a
// voice session for it, or made it, however short the grace period: they have
// yet to connect. An agent's session does not count (noteSession).
const roomArrivalTime = 15 * time.Second

// defaultRoomPurgeInterval is how often closed rooms are looked at for the end
// of their retention.
const defaultRoomPurgeInterval = 10 * time.Minute

// roomPurgePause is the wait between two parts of a purge, in which a write
// that waits for the database gets its turn: SQLite looks again at least every
// 100 ms.
const roomPurgePause = 200 * time.Millisecond

// roomWatch is what the poller knows of one live temporary room. The poller's
// mu guards it.
type roomWatch struct {
	// emptySince is since when nobody who keeps the room was in it: the start
	// of the first look that found it so. Zero when somebody is in it, or
	// when it is not known who is.
	emptySince time.Time
	// arrived is when somebody was last on their way in (roomArrivalTime).
	arrived time.Time
	// gen counts what speaks against an empty room: somebody seen, somebody
	// arriving, a look that failed. A close decided under one gen is not made
	// under another.
	gen uint64
	// closing is open while a close is being committed. A voice session waits
	// for it, and then finds the room closed or not.
	closing chan struct{}
	// tenure is about the room's owner (temporary_room_owner.go).
	tenure roomTenure
}

// disturbed forgets that the room was empty.
func (w *roomWatch) disturbed() {
	w.gen++
	w.emptySince = time.Time{}
}

// polledLocked reports whether a pass polls r: it is in use, or it is a
// temporary room's, which is watched until it closes.
func (p *voicePoller) polledLocked(r *voiceRoomState, now time.Time) bool {
	return r.inUse(now) || p.watches[r.channelID] != nil
}

// watchRoom starts watching a room just made by a request. Its maker is on
// their way in, also when a sweep saw the room first and watches it already.
func (p *voicePoller) watchRoom(channelID int64) {
	if p.s.lk == nil {
		return
	}
	now := p.now()
	p.mu.Lock()
	idle := !p.anyInUseLocked(now)
	if p.watches[channelID] == nil {
		p.watches[channelID] = &roomWatch{}
	}
	p.roomArrivalLocked(channelID, now)
	p.mu.Unlock()
	p.wakeIfIdle(idle)
}

// unwatchRoom forgets a room that closed.
func (p *voicePoller) unwatchRoom(channelID int64) {
	p.mu.Lock()
	delete(p.watches, channelID)
	p.mu.Unlock()
}

// roomArrivalLocked notes a voice session issued to a person for channelID.
func (p *voicePoller) roomArrivalLocked(channelID int64, now time.Time) {
	if w := p.watches[channelID]; w != nil {
		w.disturbed()
		w.arrived = now
	}
}

// roomsUnknownLocked forgets every timer: LiveKit did not answer, so nobody
// knows who is in any room, and that is not the same as nobody.
func (p *voicePoller) roomsUnknownLocked() {
	for _, w := range p.watches {
		w.disturbed()
	}
}

// awaitRoomClose waits for a close of channelID that is being committed. The
// session path calls it after noteSession and before it asks again whether the
// caller may be in the channel: a session noted before the close stops it
// (closeEmptyRoom), and one noted during it learns here how it ended.
func (p *voicePoller) awaitRoomClose(ctx context.Context, channelID int64) {
	p.mu.Lock()
	var closing chan struct{}
	if w := p.watches[channelID]; w != nil {
		closing = w.closing
	}
	p.mu.Unlock()
	if closing == nil {
		return
	}
	select {
	case <-closing:
	case <-ctx.Done():
	}
}

// roomLook starts a look at who is in channelID, before LiveKit is asked. ok
// is false when the channel is no watched room, and the look is then nothing.
func (p *voicePoller) roomLook(channelID int64) (look roomLook, ok bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.watches[channelID]
	if w == nil {
		return roomLook{}, false
	}
	return roomLook{channelID: channelID, at: p.now(), gen: w.gen}, true
}

type roomLook struct {
	channelID int64
	at        time.Time
	gen       uint64
}

// roomLooked ends a look with LiveKit's answer. Only a whole answer that names
// nobody who keeps the room starts its timer, and only when nothing spoke
// against it meanwhile. An error, LiveKit's or the store's, stops the timer.
func (p *voicePoller) roomLooked(ctx context.Context, look roomLook, identities []string, err error) {
	held := true
	if err == nil {
		if held, err = p.holdsRoom(ctx, identities); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: could not tell whether a room is empty; it is kept", "channel", look.channelID, "error", err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.watches[look.channelID]
	switch {
	case w == nil:
	case err != nil || held:
		w.disturbed()
	case w.gen == look.gen && w.emptySince.IsZero():
		w.emptySince = look.at
	}
}

// holdsRoom reports whether anyone of identities, LiveKit's participants of a
// room, keeps it open (Store.HoldsTemporaryRoomOpen). An identity this server
// did not sign keeps it too, until the pass removed it.
func (p *voicePoller) holdsRoom(ctx context.Context, identities []string) (bool, error) {
	ids := make([]int64, 0, len(identities))
	for _, identity := range identities {
		id, _, ok := parseVoiceParticipant(identity)
		if !ok {
			return true, nil
		}
		ids = append(ids, id)
	}
	return p.heldOpen(ctx, ids)
}

// readRoomsAtStart reads, once, the rooms that are live from before this start:
// before the listener accepts (start), so that no room somebody just made is
// among them. When that fails each sweep tries again before it asks LiveKit.
// Until it succeeds nothing is reconciled.
func (p *voicePoller) readRoomsAtStart(ctx context.Context) {
	if p.startRead {
		return
	}
	ids, err := p.liveRooms(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: could not read the rooms open at start; the next sweep tries again", "error", err)
		}
		return
	}
	p.startRooms, p.startRead = ids, true
}

// sweepTemporaryRooms runs in a sweep, after LiveKit's list and the stored
// rooms were read. It watches the live rooms and no others, and, on the first
// sweep that comes this far, closes the rooms left over from before the start
// that LiveKit does not have (reason reconciled): whoever was in one is gone
// with it. A room LiveKit still has is watched like any other, so an occupied
// one stays open, and an empty one gets a new grace period.
func (p *voicePoller) sweepTemporaryRooms(ctx context.Context, stored []store.VoiceRoom, inLiveKit map[string]struct{}) {
	p.mu.Lock()
	before := make([]int64, 0, len(p.watches))
	for id := range p.watches {
		before = append(before, id)
	}
	p.mu.Unlock()
	live, err := p.liveRooms(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: could not read the open rooms; the next sweep tries again", "error", err)
		}
		return
	}
	p.mu.Lock()
	sessions := map[int64]time.Time{}
	for _, r := range p.rooms {
		if r.lastPerson.After(sessions[r.channelID]) {
			sessions[r.channelID] = r.lastPerson
		}
	}
	for _, id := range live {
		if p.watches[id] == nil {
			// Somebody may have asked for voice in it before this sweep.
			p.watches[id] = &roomWatch{arrived: sessions[id]}
		}
	}
	// Only a room watched before the read: one made since is not in it.
	for _, id := range before {
		if !slices.Contains(live, id) {
			delete(p.watches, id)
		}
	}
	p.mu.Unlock()
	if !p.startRead || len(p.startRooms) == 0 {
		return
	}
	left := p.startRooms
	p.startRooms = nil
	listed := map[int64]bool{}
	for _, sr := range stored {
		if _, ok := inLiveKit[sr.RoomName]; ok {
			listed[sr.ChannelID] = true
		}
	}
	for _, id := range left {
		p.mu.Lock()
		w := p.watches[id]
		gone := w != nil && !listed[id] && w.arrived.IsZero()
		var gen uint64
		if gone {
			gen = w.gen
		}
		p.mu.Unlock()
		if gone {
			p.closeEmptyRoom(ctx, id, schema.TemporaryRoomCloseReconciled, time.Time{}, gen)
		}
	}
}

// closeEmptyRooms closes the watched rooms that were empty for the grace
// period. It runs after each pass, and does nothing while LiveKit is not
// answering.
func (p *voicePoller) closeEmptyRooms(ctx context.Context) {
	if p.s.lk == nil {
		return
	}
	type candidate struct {
		id      int64
		empty   time.Time
		arrived time.Time
		gen     uint64
	}
	now := p.now()
	var due []candidate
	p.mu.Lock()
	if len(p.watches) == 0 || p.down || !p.contacted {
		p.mu.Unlock()
		return
	}
	polled := map[int64]bool{}
	for _, r := range p.rooms {
		polled[r.channelID] = true
	}
	for id, w := range p.watches {
		if w.emptySince.IsZero() && !polled[id] {
			// Nobody ever asked for voice in it, so there is no room in
			// LiveKit for a pass to look at.
			w.emptySince = now
		}
		if !w.emptySince.IsZero() && now.Sub(w.emptySince) >= schema.MinTemporaryRoomGraceSeconds*time.Second {
			due = append(due, candidate{id, w.emptySince, w.arrived, w.gen})
		}
	}
	p.mu.Unlock()
	if len(due) == 0 {
		return
	}
	settings, err := p.s.store.TemporaryRoomSettings(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: could not read the grace period; no room is closed", "error", err)
		}
		return
	}
	grace := time.Duration(settings.GraceSeconds) * time.Second
	for _, c := range due {
		if now.Sub(c.empty) >= grace && now.Sub(c.arrived) >= roomArrivalTime {
			p.closeEmptyRoom(ctx, c.id, schema.TemporaryRoomCloseEmpty, c.empty, c.gen)
		}
	}
}

// closeEmptyRoom closes channelID, which nobody was in since since, unless
// that is no longer so. LiveKit is asked once more, for every voice room of
// the channel, and anything but an answer that names nobody keeps the room.
// Then the store closes it, and under its write lock asks still: a session
// issued since the timer was read stops the close, and one issued later waits
// for it (awaitRoomClose). So a join and a close never both win. A room that is
// kept starts a new grace period.
func (p *voicePoller) closeEmptyRoom(ctx context.Context, channelID int64, reason schema.TemporaryRoomCloseReason, since time.Time, gen uint64) {
	keep := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if w := p.watches[channelID]; w != nil {
			w.disturbed()
		}
	}
	rooms, err := p.channelRooms(ctx, channelID)
	for _, room := range rooms {
		if err != nil {
			break
		}
		var parts []livekit.Participant
		if parts, err = p.s.lk.ListParticipants(ctx, room.RoomName); err != nil {
			break
		}
		var held bool
		if held, err = p.holdsRoom(ctx, participantIdentities(parts)); held {
			keep()
			return
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.WarnContext(ctx, "temporary rooms: could not confirm that a room is empty; it is kept", "channel", channelID, "error", err)
		}
		keep()
		return
	}
	var closing chan struct{}
	closed, ok, err := p.s.store.CloseEmptyTemporaryRoom(ctx, channelID, reason, since, p.now(), func() bool {
		p.mu.Lock()
		w := p.watches[channelID]
		agreed := w != nil && w.gen == gen
		if agreed {
			closing = make(chan struct{})
			w.closing = closing
		}
		p.mu.Unlock()
		if agreed && p.roomCloseSeam != nil {
			p.roomCloseSeam()
		}
		return agreed
	})
	if err == nil {
		p.unwatchRoom(channelID)
	} else {
		p.mu.Lock()
		if w := p.watches[channelID]; w != nil {
			w.closing = nil
			w.disturbed()
		}
		p.mu.Unlock()
	}
	if closing != nil {
		close(closing)
	}
	switch {
	case errors.Is(err, store.ErrTemporaryRoomInUse):
	case err != nil:
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: closing an empty room failed; it is tried again", "channel", channelID, "error", err)
		}
	case ok:
		p.s.temporaryRoomsClosed(ctx, []store.ClosedTemporaryRoom{closed})
		slog.InfoContext(ctx, "temporary rooms: closed", "channel", channelID, "reason", reason)
	}
}

// participantIdentities is the identity of each of parts.
func participantIdentities(parts []livekit.Participant) []string {
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		out = append(out, part.Identity)
	}
	return out
}

// temporaryRoomsClosed ends what is live of rooms the store closed, whichever
// trigger closed them. It runs after the commit and cannot undo it:
//
//  1. each member's sockets on the channel are dropped, presence and
//     occupancy included, as a removed member's are;
//  2. shares and cameras end through their stop paths, reason access_lost;
//  3. the voice rooms, retired in the closing transaction, are forgotten by
//     the poller and deleted in LiveKit, which disconnects everyone in them;
//  4. the people who were in are told that their channel list, and who they
//     may see in the member directory, changed.
//
// When LiveKit does not answer, its sweep finishes step 3: it deletes a
// retired room for as long as LiveKit lists it (runSweep, deleteRooms). The
// calls are bounded together, however many rooms there are, and the caller
// cannot cancel them.
func (s *Server) temporaryRoomsClosed(ctx context.Context, closed []store.ClosedTemporaryRoom) {
	if len(closed) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), voiceEvictTimeout)
	defer cancel()
	var members []int64
	for _, room := range closed {
		s.voice.unwatchRoom(room.ChannelID)
		for _, id := range room.Members {
			s.hub.DropPrincipal(room.ChannelID, id)
			s.events.dropPrincipal(room.ChannelID, id)
			s.voice.dropPrincipal(room.ChannelID, id)
			s.voice.occupancyChannelLost(room.ChannelID, id)
			if !slices.Contains(members, id) {
				members = append(members, id)
			}
		}
	}
	if s.lk != nil {
		var retired []store.VoiceRoom
		for _, room := range closed {
			for _, pid := range s.voice.channelClaimants(room.ChannelID) {
				s.voice.endSharesOf(ctx, pid, room.ChannelID, voiceShareStopAccessLost)
				s.voice.endCamerasOf(ctx, pid, room.ChannelID, voiceCameraStopAccessLost)
			}
			for _, vr := range room.VoiceRooms {
				s.voice.retireRoom(ctx, vr)
				retired = append(retired, vr)
			}
		}
		s.voice.deleteRooms(ctx, retired)
	}
	for _, id := range members {
		// A sponsor's agents lose a grant the ceiling now suspends.
		s.ceilingMoved(ctx, id)
		s.events.notifyChannelsChanged(id)
	}
	// Who may know whom rests on the channels they share. Nobody is left in
	// these, so the audience cannot be read from them as after one removal
	// (directoryMembershipChanged): it is everyone who was in.
	s.events.notifyDirectoryChanged(false, members...)
	s.person.publishCallResnapshot(false, members...)
}

// handleEndTemporaryRoom serves DELETE /v1/temporary-rooms/{id}: the room's
// owner, a manager of the lobby it was started from or a holder of
// manage_channels ends it now (03 §6.3). The route class hides a room from
// everyone who is not in it and may not end it; the store decides the standing
// again in the closing transaction. A room that is closed already is answered
// 204 too, and nothing is written.
func (s *Server) handleEndTemporaryRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	caller, _ := callerFrom(ctx)
	closed, ok, err := s.store.EndTemporaryRoom(ctx, auditActor(ctx), caller.ID, id, s.now())
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManagerRefused):
		s.denyForbiddenFor(w, r, caller, errForbidden.Code, "only the room's owner, a manager of its lobby or a holder of manage_channels may end it", refusedPermission(caller, schema.PermManageChannels))
		return
	default:
		slog.ErrorContext(ctx, "temporary rooms: end failed", "channel", id, "error", err)
		writeInternalError(w)
		return
	}
	if ok {
		s.temporaryRoomsClosed(ctx, []store.ClosedTemporaryRoom{closed})
		if s.lk != nil {
			s.voice.waitRunningClaims()
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleReadTemporaryRoom serves GET /v1/temporary-rooms/{id}/messages, the
// one read of a closed room's messages (decision D-B3-4): for a holder of
// manage_channels or of read_audit_log, for as long as they are kept, each
// read audited temporary_room_read. It pages as GET /v2/channels/{channel}/messages
// does and changes nothing.
func (s *Server) handleReadTemporaryRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if !authed {
		// --auth off: the read must name its reader.
		writeUnauthenticated(w)
		return
	}
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	page, ok := messageOrder(w, r)
	if !ok {
		return
	}
	parsedLimit, err := nonNegativeQueryInt64(r, "limit", defaultMessageLimit)
	if err != nil || parsedLimit == 0 || parsedLimit > maxMessageLimit {
		writeError(w, http.StatusBadRequest, "invalid_request", "limit must be between 1 and 100")
		return
	}
	msgs, more, err := s.store.ReadClosedTemporaryRoom(ctx, caller.ID, id, page, int(parsedLimit), s.now())
	var denied *store.PermissionError
	var refused *store.TemporaryRoomError
	switch {
	case err == nil:
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "only a holder of manage_channels or read_audit_log may read a closed temporary room", denied.Permission)
		return
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.As(err, &refused):
		writeTemporaryRoomError(w, refused)
		return
	default:
		slog.ErrorContext(ctx, "temporary rooms: read a closed room failed", "channel", id, "error", err)
		writeInternalError(w)
		return
	}
	out := schema.ListMessagesResponseV2{Messages: make([]schema.MessageV2, len(msgs))}
	for i, m := range msgs {
		out.Messages[i] = messageV2FromStore(m)
	}
	// As the ordinary list: a newest-first reader pages back by the smallest
	// id it holds.
	if more && !page.NewestFirst {
		out.NextAfter = msgs[len(msgs)-1].ID
	}
	writeJSON(w, http.StatusOK, out)
}

// purgeTemporaryRooms deletes what is left of the rooms whose retention is
// over, a part at a time.
func (s *Server) purgeTemporaryRooms(ctx context.Context) {
	for s.purgeRoomsPart(ctx) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(roomPurgePause):
		}
	}
}

// purgeRoomsPart purges one part: the messages in the store, then the files'
// bytes, as an expired pending upload's go. It takes the blob lock for all of
// it, as sweepUploads does, so no upload of the same bytes comes between. It
// reports whether more is left.
func (s *Server) purgeRoomsPart(ctx context.Context) (more bool) {
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	hashes, rooms, more, err := s.store.PurgeTemporaryRooms(ctx, s.now())
	if err != nil && ctx.Err() == nil {
		slog.ErrorContext(ctx, "temporary rooms: purge failed for some rooms; the next pass tries again", "error", err)
	}
	if rooms == 0 {
		return more
	}
	removed := 0
	if len(hashes) > 0 && s.filesDir() != "" {
		free, err := s.store.UnreferencedBlobs(ctx, hashes)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "temporary rooms: find unreferenced bytes failed", "error", err)
			}
			return more
		}
		removed = s.removeBlobs(ctx, free)
	}
	slog.InfoContext(ctx, "temporary rooms: purged", "rooms", rooms, "blobs_removed", removed)
	return more
}

// startRoomPurger runs purgeTemporaryRooms at once and on its interval until
// ctx ends, and returns the stop that waits for it.
func (s *Server) startRoomPurger(ctx context.Context) (stop func()) {
	interval := s.roomPurgeInterval
	if interval <= 0 {
		interval = defaultRoomPurgeInterval
	}
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			s.purgeTemporaryRooms(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
	return func() {
		cancel()
		wg.Wait()
	}
}
