package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Who owns a temporary room after its creation (Permissions V2 B3h, issue
// #3237; docs/design/permissions-v2/03-design.md §6.5). The store decides who
// may own a room and writes it, in one transaction
// (store/temporary_room_owner.go). This file is what the store cannot know:
// who is connected, and for how long an owner has been away. It also has the
// route that says who owns a room, and what is sent after a change.
//
// Only an answer of LiveKit's counts. While it does not answer, or a room was
// not looked at yet, nobody is known to be in the room and nobody is known to
// be out of it: no owner is found away, and no room is given to anyone.

// roomFillRetry is how often a room without an owner is offered again to the
// same people: one of them may have been allowed it since. When somebody comes
// or goes it is offered at the next pass.
const roomFillRetry = 5 * time.Second

// roomTenure is what the poller knows about the owner of one watched room. The
// poller's mu guards it.
type roomTenure struct {
	// owner is who owned the room at the last look, 0 for nobody.
	owner int64
	// away is since when a pass did not see owner in the room; zero when they
	// are in it, or when it is not known who is.
	away time.Time
	// sessions is when each person was last given a voice session for the
	// room: they are on their way in (roomArrivalTime).
	sessions map[int64]time.Time
	// offered is who was in the room when it was last offered, and offeredAt
	// when.
	offered   []int64
	offeredAt time.Time
}

// connectedLocked is who is in the voice of channelID as the last pass saw it,
// with LiveKit's own time of each connection. Agents are left out: one never
// owns a room, and a room with only agents in it is empty (03 §6.4), so nobody
// stayed whom it could pass on to. known is false when who is there is not
// known: LiveKit is not answering, or a voice room of the channel was not read
// since it was made or since it last failed.
func (p *voicePoller) connectedLocked(channelID int64) (in []store.RoomParticipant, known bool) {
	if !p.contacted || p.down {
		return nil, false
	}
	for _, r := range p.rooms {
		if r.channelID != channelID {
			continue
		}
		if !r.polled || r.stale {
			return nil, false
		}
		known = true
		for id, seen := range r.participants {
			if seen.agent {
				continue
			}
			in = append(in, store.RoomParticipant{PrincipalID: id, JoinedAt: seen.reportedJoin})
		}
	}
	return in, known
}

// roomPresence is the store's OnRoomPresence function. The store calls it
// under its write lock, so it takes the poller's mu and nothing else, and no
// code that holds mu writes to the store.
func (p *voicePoller) roomPresence(channelID int64) []store.RoomParticipant {
	p.mu.Lock()
	defer p.mu.Unlock()
	in, _ := p.connectedLocked(channelID)
	return in
}

// roomSession notes that principalID is about to be given a voice session for
// channelID. Called before the token is signed, so that an owner who comes
// back keeps the room: PassOnTemporaryRoom asks for this under the write lock.
func (p *voicePoller) roomSession(channelID, principalID int64) {
	now := p.now()
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.watches[channelID]
	if w == nil {
		return
	}
	for id, at := range w.tenure.sessions {
		if now.Sub(at) >= roomArrivalTime {
			delete(w.tenure.sessions, id)
		}
	}
	if w.tenure.sessions == nil {
		w.tenure.sessions = map[int64]time.Time{}
	}
	w.tenure.sessions[principalID] = now
}

// containsPerson reports whether id is one of in.
func containsPerson(in []store.RoomParticipant, id int64) bool {
	return slices.ContainsFunc(in, func(p store.RoomParticipant) bool { return p.PrincipalID == id })
}

// passOnRooms runs after each pass, once the empty rooms are closed. It passes
// on the rooms whose owner was away for the grace period while others stayed,
// and offers the rooms without an owner to who is in them.
func (p *voicePoller) passOnRooms(ctx context.Context) {
	if p.s.lk == nil {
		return
	}
	var ids []int64
	p.mu.Lock()
	for id, w := range p.watches {
		if _, known := p.connectedLocked(id); known {
			ids = append(ids, id)
		} else {
			// Nobody knows who is in it, which is not the owner being away.
			w.tenure.away = time.Time{}
		}
	}
	p.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	owners, err := p.roomOwners(ctx, ids)
	if err != nil {
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: could not read the owners; no room is passed on", "error", err)
		}
		return
	}
	type absence struct {
		id, owner int64
		away      time.Time
		session   time.Time
	}
	now := p.now()
	var due []absence
	var offer []int64
	p.mu.Lock()
	for _, id := range ids {
		w := p.watches[id]
		owner, live := owners[id]
		in, known := p.connectedLocked(id)
		if w == nil || !live {
			continue
		}
		t := &w.tenure
		if t.owner != owner {
			t.owner, t.away = owner, time.Time{}
		}
		switch {
		case !known || owner != 0 && containsPerson(in, owner):
			t.away = time.Time{}
		case owner != 0:
			if t.away.IsZero() {
				t.away = now
			}
			// Alone away: the room is empty and closes, or fills up first.
			if len(in) > 0 && now.Sub(t.away) >= schema.MinTemporaryRoomGraceSeconds*time.Second && now.Sub(t.sessions[owner]) >= roomArrivalTime {
				due = append(due, absence{id, owner, t.away, t.sessions[owner]})
			}
		case len(in) > 0:
			people := make([]int64, 0, len(in))
			for _, c := range in {
				people = append(people, c.PrincipalID)
			}
			slices.Sort(people)
			if !slices.Equal(people, t.offered) || now.Sub(t.offeredAt) >= roomFillRetry {
				t.offered, t.offeredAt = people, now
				offer = append(offer, id)
			}
		}
	}
	p.mu.Unlock()
	var changed []store.RoomOwnerChange
	if len(due) > 0 {
		settings, err := p.s.store.TemporaryRoomSettings(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.ErrorContext(ctx, "temporary rooms: could not read the grace period; no room is passed on", "error", err)
			}
			due = nil
		}
		grace := time.Duration(settings.GraceSeconds) * time.Second
		for _, a := range due {
			if now.Sub(a.away) < grace {
				continue
			}
			change, ok, err := p.s.store.PassOnTemporaryRoom(ctx, a.id, a.owner, p.now(), func() bool {
				if p.passOnSeam != nil {
					p.passOnSeam()
				}
				p.mu.Lock()
				defer p.mu.Unlock()
				w := p.watches[a.id]
				in, known := p.connectedLocked(a.id)
				// Both again: the owner may be back, and the last other person
				// may have gone, which leaves an empty room to its owner.
				return w != nil && known && len(in) > 0 && !containsPerson(in, a.owner) && w.tenure.sessions[a.owner].Equal(a.session)
			})
			changed = p.ownerMoved(ctx, changed, a.id, change, ok, err)
		}
	}
	for _, id := range offer {
		change, ok, err := p.s.store.FillTemporaryRoomOwner(ctx, id, p.now())
		changed = p.ownerMoved(ctx, changed, id, change, ok, err)
	}
	p.s.roomOwnersChanged(changed)
}

// ownerMoved adds change to changed when it was made. A failure is logged, and
// the next pass tries again.
func (p *voicePoller) ownerMoved(ctx context.Context, changed []store.RoomOwnerChange, id int64, change store.RoomOwnerChange, ok bool, err error) []store.RoomOwnerChange {
	switch {
	case err != nil:
		if ctx.Err() == nil {
			slog.ErrorContext(ctx, "temporary rooms: changing the owner failed; it is tried again", "channel", id, "error", err)
		}
	case ok:
		slog.InfoContext(ctx, "temporary rooms: owner changed", "channel", id, "from", change.From, "to", change.To, "reason", change.Reason)
		return append(changed, change)
	}
	return changed
}

// roomOwnersChanged tells everyone concerned about committed changes of owner,
// with the frames a channel already has (decision D-B3-6): the room's sockets
// are sent the channel, which names its owner, and its roster; the channel
// lists of its members, and of a former owner who is out of it, are to be read
// again, since they say who manages it. It is the store's OnRoomOwnersChanged
// function, for the changes that came with another write.
func (s *Server) roomOwnersChanged(moved []store.RoomOwnerChange) {
	ctx := context.Background()
	for _, m := range moved {
		s.events.notifyChannel(m.ChannelID, eventRef{kind: eventChannel, id: m.ChannelID})
		s.events.notifyChannelRoster(m.ChannelID)
		s.channelRenamedLists(ctx, m.ChannelID)
		if m.From != 0 {
			s.events.notifyChannelsChanged(m.From)
		}
	}
}

// handlePutTemporaryRoomOwner serves PUT /v1/temporary-rooms/{id}/owner: a
// holder of manage_channels or a manager of the lobby makes somebody in the
// room its owner (03 §6.5). The room's own owner may not. The store decides the
// caller's standing and the person's eligibility in the writing transaction.
// Whoever may not own the room now, an id that is nobody's included, is the one
// 409 temporary_room_not_allowed. A person who owns it already is answered 204
// too, and nothing is written.
func (s *Server) handlePutTemporaryRoomOwner(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	req, ok := decodeRoomBody[schema.PutTemporaryRoomOwnerRequestV1](w, r, "principal_id")
	if !ok {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, _ := callerFrom(ctx)
	if !s.takeChannelWriteToken(w, caller.ID, id) {
		return
	}
	change, changed, err := s.store.ReassignTemporaryRoom(ctx, auditActor(ctx), caller.ID, id, req.PrincipalID, s.now())
	var refused *store.TemporaryRoomError
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManagerRefused):
		s.denyForbiddenFor(w, r, caller, errForbidden.Code, "only a manager of the room's lobby or a holder of manage_channels may say who owns it", refusedPermission(caller, schema.PermManageChannels))
		return
	case errors.Is(err, store.ErrChannelArchived):
		writeError(w, http.StatusConflict, errChannelArchived.Code, "the temporary room is closed")
		return
	case errors.As(err, &refused):
		writeTemporaryRoomError(w, refused)
		return
	default:
		slog.ErrorContext(ctx, "temporary rooms: change of owner failed", "channel", id, "error", err)
		writeInternalError(w)
		return
	}
	if changed {
		s.roomOwnersChanged([]store.RoomOwnerChange{change})
	}
	w.WriteHeader(http.StatusNoContent)
}
