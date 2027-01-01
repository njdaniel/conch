package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Access to a temporary room over REST (Permissions V2 B3f, issue #3235;
// docs/design/permissions-v2/03-design.md §6.4 and §6.9). A room is joined by
// its own route, below. It is added to, left and banned from by the channel
// routes, and switched between member-visible and invite-only by PUT
// /v1/temporary-rooms/{id}; the store makes the room's checks for each
// (store/temporary_room_access.go).

// handleJoinTemporaryRoom serves POST /v1/temporary-rooms/{id}/join: a person
// joins a member-visible room themselves (201, or 200 with their membership
// unchanged when they are in it already). The body and the answer are those of
// POST /v1/channels/{channel}/join, confirm_operator_standing included.
//
// What a refusal tells whom: an invite-only room, a closed one, an ordinary
// channel and an id nobody uses are one 404 channel_not_found. The rest is said
// of a member-visible room only, which every person of the community sees
// listed: 403 channel_not_joinable to someone banned from the room or its
// lobby, or who may not join the lobby (which of them is not said), 403
// permission_denied to someone who does not hold use_voice, and 409 room_full.
// Guests are refused by membersOnly, before any room is looked up, and so is
// every agent while agents are not let into voice (agentRoomJoinAdmitted).
// Once they are, an agent joins by the lobby's grants (issue #3249): the 404 is
// also for a room whose lobby gives it no voice, and only one that has voice
// there is told the rest.
func (s *Server) handleJoinTemporaryRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	agent := authed && caller.Kind == store.PrincipalAgent
	var credID int64
	if agent {
		var ok bool
		if credID, ok = s.agentRoomJoinAdmitted(w, r, caller); !ok {
			return
		}
	}
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	if !authed {
		// Authentication off: there is nobody to make a member.
		writeError(w, http.StatusBadRequest, "invalid_request", "joining a room needs a signed-in member")
		return
	}
	req, ok := decodeOptionalJoinBody(w, r)
	if !ok {
		return
	}
	var res store.SelfJoin
	var err error
	if agent {
		res, err = s.store.JoinTemporaryRoomAsAgent(ctx, id, caller.ID, credID, req.ConfirmOperatorStanding, s.now())
	} else {
		res, err = s.store.JoinTemporaryRoom(ctx, id, caller.ID, req.ConfirmOperatorStanding, s.now())
	}
	var denied *store.PermissionError
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		if agent {
			s.auditAgentNoRoom(r, caller)
		}
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrChannelNotJoinable):
		s.denyForbidden(w, r, caller, schema.ErrorCodeChannelNotJoinable, "you may not join this room")
		return
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "you may not use voice on this server", denied.Permission)
		return
	case errors.Is(err, store.ErrRoomFull):
		writeRoomFull(w)
		return
	case errors.Is(err, store.ErrOperatorJoinNeedsConfirmation):
		// As for an ordinary channel opened by operator standing (issue
		// #3220).
		writeError(w, http.StatusConflict, schema.ErrorCodeOperatorJoinNeedsConfirmation,
			"this server uses the Private member profile: this room was opened by operator standing, so joining it by operator standing needs confirm_operator_standing, and the room's owner is told")
		return
	default:
		slog.ErrorContext(ctx, "temporary rooms: join failed", "channel", id, "error", err)
		writeInternalError(w)
		return
	}
	status := http.StatusOK
	if res.Added {
		status = http.StatusCreated
		s.events.notifyChannelRoster(id)
		s.events.notifyChannelsChanged(caller.ID)
		s.directoryMembershipChanged(ctx, id, caller.ID)
	}
	writeJSON(w, status, schema.JoinChannelResponseV1{Channel: channelDoc(res.Channel), Member: memberDoc(s.shownMember(ctx, res.Member), &caller, false)})
}

// writeRoomFull is the 409 of a join of, or an add to, a full room.
func writeRoomFull(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeRoomFull, "the temporary room is full")
}

// refuseRoom is writeTemporaryRoomError with the refusal audited, as the route
// table's own refusal of a room is (auditRoomRefusal), when it is of an act on
// one room (03 §6.9). Every write that can name a room answers through it.
func (s *Server) refuseRoom(w http.ResponseWriter, r *http.Request, refused *store.TemporaryRoomError) {
	if refused.RoomID != 0 && errors.Is(refused, store.ErrTemporaryRoomNotAllowed) {
		s.auditRoomRefusal(r.Context(), routeSubject(r), refused.RoomID)
	}
	writeTemporaryRoomError(w, refused)
}

// memberGone is what follows the removal of principalID from channelID once it
// is committed, as DELETE .../members does: no subscription outlives the
// membership, the roster is told, and voice lets them go before the answer.
// removed is whether there was a membership to end.
func (s *Server) memberGone(ctx context.Context, channelID, principalID int64, removed bool) {
	s.hub.DropPrincipal(channelID, principalID)
	s.events.dropPrincipal(channelID, principalID)
	s.ceilingMoved(ctx, principalID)
	s.events.notifyChannelRoster(channelID)
	if removed {
		s.events.notifyChannelsChanged(principalID)
		s.directoryMembershipChanged(ctx, channelID, principalID)
	}
	s.voiceMemberRemoved(ctx, channelID, principalID)
}
