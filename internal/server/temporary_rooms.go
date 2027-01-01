package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The temporary-room routes (Permissions V2 B3;
// docs/design/permissions-v2/03-design.md §6): the feature switch and the
// grace period (issue #3233), and making a room and changing its name,
// capacity (issue #3234) and access (issue #3235, temporary_room_access.go).
// Closing one is temporary_room_close.go's (issue #3236), and who owns it
// temporary_room_owner.go's (issue #3237). The four quotas are limits of the
// permissions document (limits.go), and a lobby is marked through the channel
// settings route.

// temporaryRoomCreationReady says whether this server makes rooms at all. A
// room can be joined (issue #3235), closed (issue #3236) and passed on (issue
// #3237), each by its own checks. It stays false until the rest is in:
//
//   - a closed room frees its name (issue #3720);
//   - a voice session's answer says which channel it is for (issue #3721), and
//     no client connects to another channel that took the name of the one it
//     was in (issue #3722) or shows a new room the state of an old one of the
//     same name (issue #3723);
//   - everybody has an Android app that accepts a field it does not know (issue
//     #3798);
//   - Nick decided whether a lobby's manager may find out, by muting, who is in
//     an invite-only room (issue #3649).
//
// Lifting it is Nick's own decision, in a pull request of its own that removes
// this constant, with Server.makesRooms, and makes the texts true that say
// rooms are not available yet. Nothing else removes it on the way.
//
// While it is false, POST /v1/channels/{lobby}/temporary-rooms answers 409
// temporary_rooms_off, whatever the settings say, and writes nothing. It is a
// constant and not a flag, so no configuration opens it.
const temporaryRoomCreationReady = false

// handleGetTemporaryRoomSettings serves GET /v1/temporary-rooms/settings,
// which any operator may read, as the joining settings. With authentication
// off there is no operator, and it is refused.
func (s *Server) handleGetTemporaryRoomSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		writeUnauthenticated(w)
		return
	}
	out, err := s.store.TemporaryRoomSettings(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "temporary rooms: read settings failed", "error", err)
		writeInternalError(w)
		return
	}
	s.answerTemporaryRoomSettings(ctx, w, caller, out)
}

// answerTemporaryRoomSettings writes settings with what they do on this
// server (issue #3258): available while it makes rooms at all, and then, to a
// holder of change_server_settings, who may switch the feature off, how many
// rooms that would close. Any other operator is not told the number. A server
// that makes no room says neither, as one from before the fields. A number
// that cannot be read is left out: the settings, or the write just made, are
// still the answer.
func (s *Server) answerTemporaryRoomSettings(ctx context.Context, w http.ResponseWriter, caller store.Principal, out schema.TemporaryRoomSettingsV1) {
	if s.makesRooms {
		out.Available = true
		holds, err := s.can(ctx, caller, schema.PermChangeServerSettings)
		var open int64
		if err == nil && holds {
			open, err = s.temporaryRoomsOpen(ctx)
		}
		switch {
		case err != nil:
			slog.ErrorContext(ctx, "temporary rooms: count the open rooms failed", "error", err)
		case holds:
			out.RoomsOpen = &open
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// temporaryRoomsOpen is how many temporary rooms are open now: the rooms that
// switching the feature off would close. The callers decide who is told.
func (s *Server) temporaryRoomsOpen(ctx context.Context) (int64, error) {
	ids, err := s.store.LiveTemporaryRooms(ctx)
	return int64(len(ids)), err
}

// handlePutTemporaryRoomSettings serves PUT /v1/temporary-rooms/settings: a
// holder of change_server_settings changes enabled, grace_seconds or both.
// The store asks the permission again and audits the change in the write's
// transaction. A grace_seconds above the host's ceiling is 400.
func (s *Server) handlePutTemporaryRoomSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, ok := callerFrom(ctx)
	if !ok {
		writeUnauthenticated(w)
		return
	}
	var req schema.PutTemporaryRoomSettingsRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "the body must be the settings to change: enabled, grace_seconds or both")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	s.authorityWriteGap()
	out, err := s.store.PutTemporaryRoomSettings(ctx, auditActor(ctx), caller.ID, req, s.now())
	var denied *store.PermissionError
	switch {
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
	case err != nil:
		slog.ErrorContext(ctx, "temporary rooms: write settings failed", "error", err)
		writeInternalError(w)
	default:
		if len(out.Closed) > 0 {
			// Switched off: every room closed with the switch.
			s.temporaryRoomsClosed(ctx, out.Closed)
			if s.lk != nil {
				s.voice.waitRunningClaims()
			}
		}
		s.answerTemporaryRoomSettings(ctx, w, caller, out.Settings)
	}
}

// handleCreateTemporaryRoom serves POST /v1/channels/{lobby}/temporary-rooms
// (decision D-B3-3): a member who holds create_temporary_rooms makes a room
// from a lobby they are in, and owns it. The store decides everything in the
// creating transaction (CreateTemporaryRoom) and this maps its answers. A
// lobby that is none, private, archived or one the caller is not in or is
// banned from is the uniform 404 of a private channel. Agents are refused by
// the route's policy and guests by membersOnly.
func (s *Server) handleCreateTemporaryRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if !authed {
		// --auth off: there is no person to own a room.
		writeError(w, http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth, "a temporary room needs an authenticated person to own it")
		return
	}
	req, ok := decodeRoomBody[schema.CreateTemporaryRoomRequestV1](w, r, "name, access and capacity")
	if !ok {
		return
	}
	// A phone keyboard adds a trailing space. A name of spaces only is no
	// request for the default name, so Validate refuses it as it came.
	if name := strings.TrimSpace(req.Name); name != "" {
		req.Name = name
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.makesRooms {
		writeError(w, http.StatusConflict, schema.ErrorCodeTemporaryRoomsOff, "this version of the server cannot make temporary rooms yet")
		return
	}
	room, err := s.store.CreateTemporaryRoom(ctx, caller.ID, r.PathValue("lobby"), s.lk != nil, req, s.now())
	var refused *store.TemporaryRoomError
	var denied *store.PermissionError
	var badName *store.TemporaryRoomNameError
	switch {
	case err == nil:
	case errors.Is(err, store.ErrTemporaryRoomsOff):
		writeError(w, http.StatusConflict, schema.ErrorCodeTemporaryRoomsOff, "temporary rooms are off in this community")
		return
	case errors.Is(err, store.ErrNotCommunityMember):
		s.denyForbidden(w, r, caller, errForbidden.Code, "only a member of the community may start a temporary room")
		return
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "you may not start a temporary room", denied.Permission)
		return
	case errors.Is(err, store.ErrRoomWithoutVoice):
		writeError(w, http.StatusServiceUnavailable, schema.ErrorCodeVoiceNotConfigured, "voice is not configured on this server")
		return
	case errors.As(err, &refused):
		writeTemporaryRoomError(w, refused)
		return
	case errors.As(err, &badName):
		writeError(w, http.StatusBadRequest, "invalid_request", "the lobby's room name does not work with your name: give the room a name")
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
		return
	default:
		// Settings or a limit that cannot be read land here: no room.
		slog.ErrorContext(ctx, "temporary rooms: create failed", "error", err)
		writeInternalError(w)
		return
	}
	s.voice.watchRoom(room.ID)
	s.voice.roomSession(room.ID, caller.ID)
	s.events.notifyChannelsChanged(caller.ID)
	s.directoryMembershipChanged(ctx, room.ID, caller.ID)
	writeJSON(w, http.StatusCreated, schema.CreateChannelResponseV1{Channel: channelDoc(room)})
}

// handlePutTemporaryRoom serves PUT /v1/temporary-rooms/{id}: the room's owner
// or a holder of manage_channels renames a live room, sets its capacity or
// switches it between member-visible and invite-only (03 §6.4, §6.5). A switch
// to member-visible takes out whoever a ban bars, media included. The route
// class hides a room the caller is not in and refuses anyone who does not
// manage it; the store decides the standing again in the write. An id that is
// an ordinary channel is the 404 of none. The rename is that of any channel,
// with its bounds.
func (s *Server) handlePutTemporaryRoom(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	req, ok := decodeRoomBody[schema.PutTemporaryRoomRequestV1](w, r, "name, access and capacity")
	if !ok {
		return
	}
	if req.Name != nil {
		name := strings.TrimSpace(*req.Name)
		req.Name = &name
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, authed := callerFrom(ctx)
	if !s.takeChannelWriteToken(w, caller.ID, id) {
		return
	}
	var opt store.ChannelRenameOptions
	if authed {
		opt = store.ChannelRenameOptions{CallerID: caller.ID, Limits: store.RenameLimits{Renames: renamesPerDay, Attempts: renameAttemptsPerDay}}
	}
	res, err := s.store.UpdateTemporaryRoom(ctx, auditActor(ctx), id, req, s.now(), opt)
	if errors.Is(err, store.ErrDuplicate) {
		// A refused try counts, as on PUT /v1/channels/{id}/name.
		if rerr := s.store.RecordChannelRenameRefused(context.WithoutCancel(ctx), opt.CallerID, id, opt.Limits, s.now()); rerr != nil {
			err = rerr
		}
	}
	var refused *store.TemporaryRoomError
	var limited *store.RenameLimitedError
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManagerRefused):
		s.denyForbiddenFor(w, r, caller, errForbidden.Code, "only the room's owner or a holder of manage_channels may change it", refusedPermission(caller, schema.PermManageChannels))
		return
	case errors.Is(err, store.ErrChannelArchived):
		writeError(w, http.StatusConflict, errChannelArchived.Code, "the temporary room is closed")
		return
	case errors.As(err, &refused):
		writeTemporaryRoomError(w, refused)
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
		return
	case errors.As(err, &limited):
		s.writeChannelRenameLimitError(w, limited)
		return
	default:
		slog.ErrorContext(ctx, "temporary rooms: change failed", "channel", id, "error", err)
		writeInternalError(w)
		return
	}
	for _, gone := range res.Removed {
		s.memberGone(ctx, id, gone, true)
	}
	if req.Access != nil && res.Changed {
		s.roomAccessSwitched(ctx)
	}
	if res.Changed {
		// As a rename: the room's sockets are sent the channel, and its
		// members' lists are told to re-read.
		s.events.notifyChannel(id, eventRef{kind: eventChannel, id: id})
		s.channelRenamedLists(ctx, id)
	}
	writeJSON(w, http.StatusOK, schema.ChannelSettingsResponseV1{Channel: channelFromStore(res.Room)})
}

// roomAccessSwitched runs after a room's access was switched, before the answer:
// an agent that joined the room itself has no voice in it once it is
// invite-only (issue #3249). It is a function of its own for
// TestEveryWriterOfAnAgentsVoiceHasItsHook, which the route's other hook,
// memberGone, would satisfy without this one.
func (s *Server) roomAccessSwitched(ctx context.Context) {
	s.agentVoiceMoved(ctx)
}

// decodeRoomBody reads a room request's body, one JSON object of T's fields,
// which fields names for the refusal; for anything else (null included, which
// names nothing) it writes the refusal and ok is false.
func decodeRoomBody[T any](w http.ResponseWriter, r *http.Request, fields string) (req T, ok bool) {
	var body *T
	err := decodeJSONBody(w, r, &body)
	if err == nil && body != nil {
		return *body, true
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
		return req, false
	}
	writeError(w, http.StatusBadRequest, "invalid_request", "request body must be one JSON object with only "+fields)
	return req, false
}

// writeTemporaryRoomError is the 409 of a refused lobby, template or room
// write: temporary_room_quota for a limit, temporary_rooms_live for a lobby
// with a live room, temporary_room_not_allowed for the rest.
func writeTemporaryRoomError(w http.ResponseWriter, refused *store.TemporaryRoomError) {
	code := schema.ErrorCodeTemporaryRoomNotAllowed
	switch {
	case errors.Is(refused, store.ErrTemporaryRoomQuota):
		code = schema.ErrorCodeTemporaryRoomQuota
	case errors.Is(refused, store.ErrTemporaryRoomsLive):
		code = schema.ErrorCodeTemporaryRoomsLive
	}
	writeError(w, http.StatusConflict, code, refused.Reason)
}

// managesRoomLobby reports whether caller manages the lobby room was made
// from, for a route that admits a lobby's managers
// (roomPolicy.admitsLobbyManagers). It is
// false for a channel that is no temporary room. When the read fails it writes
// the 500 and ok is false.
func (s *Server) managesRoomLobby(w http.ResponseWriter, r *http.Request, room store.Channel, caller store.Principal) (manages, ok bool) {
	if !s.isTemporaryRoom(room) || room.LobbyID == 0 {
		return false, true
	}
	manages, err := s.store.ManagesChannel(r.Context(), room.LobbyID, caller.ID)
	if err != nil {
		slog.ErrorContext(r.Context(), "auth: check lobby manager failed", "error", err)
		writeInternalError(w)
		return false, false
	}
	return manages, true
}
