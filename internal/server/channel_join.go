package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Issue #982 (community model I3b, design §2.6 rows 3 and 4, §5): the
// channel directory, and a member joining and leaving channels themselves.

// handleChannelDirectory serves GET /v1/directory/channels. A member sees
// every public channel and the private channels they are in, each with
// joined, default, visibility and (when joined) manages, and no counts and
// no names of members. ?scope=all, for a holder of manage_channels (R4),
// lists every channel with its member count and its managers (issue
// #1202), so an operator can find a channel nobody can reach, and the
// console reads one list rather than every channel's members; it reads no
// channel's content. Guests are refused before the handler runs. An agent
// lists it on channels.join_public (issue #3152), as a member sees it:
// public channels and the private ones it is in, never ?scope=all. Of the
// temporary rooms it gets those it is in and those it could join by the lobby's
// grants (issue #3664), and while agents are not let into voice only the first.
func (s *Server) handleChannelDirectory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var all bool
	switch scope := r.URL.Query().Get("scope"); scope {
	case "":
	case "all":
		all = true
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "scope must be all, or left out")
		return
	}
	caller, authed := callerFrom(ctx)
	var viewerID int64
	if _, own := ownAgentCall(r); own {
		if !s.agentMemberGrantAllowed(w, r, schema.CapabilityChannelsJoinPublic) {
			return
		}
		if all {
			// A member-like grant gives a member's view and no more.
			s.denyForbidden(w, r, caller, "forbidden", "listing every channel needs manage_channels")
			return
		}
		// 0 while no agent is let into voice: no room is then one to join.
		voiceCredID, _ := s.agentVoiceCredential(r, caller)
		listing, err := s.store.ChannelDirectoryForAgent(ctx, caller.ID, voiceCredID)
		if s.writeAgentMemberGrantRefusal(w, r, err, caller.ID, schema.CapabilityChannelsJoinPublic, 0) {
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "directory: list channels failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		writeJSON(w, http.StatusOK, channelDirectoryResponse(listing, false))
		return
	}
	if authed {
		viewerID = caller.ID
		if all {
			allowed, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
			if !ok {
				return
			}
			if !allowed {
				// A member is refused as the operator routes refuse one; a
				// restricted operator is told which permission it lacks.
				perm := refusedPermission(caller, schema.PermManageChannels)
				code := "forbidden"
				if perm != "" {
					code = schema.ErrorCodePermissionDenied
				}
				s.denyForbiddenFor(w, r, caller, code, "listing every channel needs manage_channels", perm)
				return
			}
		}
	}
	// With authentication off there is no viewer to hold a membership, and
	// nothing is withheld: every channel, counted only on ?scope=all.
	listing, err := s.store.ChannelDirectory(ctx, viewerID, all || !authed)
	if err != nil {
		slog.ErrorContext(ctx, "directory: list channels failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, channelDirectoryResponse(listing, all))
}

// channelDirectoryResponse is the channel directory's answer for listing;
// all is the ?scope=all listing, which carries counts and managers.
func channelDirectoryResponse(listing []store.ChannelListing, all bool) schema.ChannelDirectoryResponseV1 {
	resp := schema.ChannelDirectoryResponseV1{Channels: make([]schema.ChannelListingV1, 0, len(listing))}
	for _, l := range listing {
		row := schema.ChannelListingV1{
			ID:         l.ID,
			Name:       l.Name,
			CreatedAt:  schema.NewTimestamp(l.CreatedAt),
			Visibility: l.Visibility,
			Default:    l.IsDefault,
			Joined:     l.Joined,
			Manages:    l.Joined && l.Manages,
			ArchivedAt: archivedAtWire(l.Channel),
			Topic:      l.Topic,
			Posting:    l.Posting,

			Temporary:          l.Temporary,
			LobbyID:            l.LobbyID,
			RoomOwnerID:        l.RoomOwnerID,
			Capacity:           l.Capacity,
			TemporaryRoomLobby: l.TemporaryRoomLobby,
		}
		if all {
			n := l.Members
			row.Members = &n
			// Who manages the channel (issue #1202): an array on every
			// scope=all row, empty when nobody does; never on the member view.
			row.Managers = make([]schema.ChannelAuthorV1, 0, len(l.Managers))
			for _, m := range l.Managers {
				row.Managers = append(row.Managers, schema.ChannelAuthorV1{PrincipalID: m.ID, Name: m.Name, Kind: schema.PrincipalKind(m.Kind)})
			}
		}
		resp.Channels = append(resp.Channels, row)
	}
	return resp
}

// handleJoinChannel serves POST /v1/channels/{channel}/join: a member joins
// a public channel themselves, with can_decide = 0 and no history bound
// (ADR-013 O12), or gets their membership back unchanged if they are in it
// already (200; a new membership is 201). A guest is refused with one 403
// channel_not_joinable before the channel is looked up, so the refusal says
// nothing of which channels exist; a private channel the caller is not in is
// the same 404 channel_not_found as one that never existed.
//
// The body is empty or a JoinChannelRequestV1 (issue #3220). An operator's
// own join on standing of a channel public only on standing is announced to
// its managers and audited, and on a Private-profile server is 409
// operator_join_needs_confirmation without confirm_operator_standing, with
// nothing written (store.JoinChannelConfirmed).
//
// An agent joins on channels.join_public (issue #3152): without it, 403
// forbidden before the channel is looked up; with it, the store decides the
// rest (its sponsor's ceiling for the channel, a member's rules) in the
// join's transaction. Joining gives it no read or post: those still need
// the channel grant.
//
// None of the admin door's catalog dispatches this route. The gate passes a
// dispatched agent (ownAgentCall), but the store still decides any agent
// caller by its member-like grant and its sponsor's ceiling, so adding the
// route to the catalog would change what the door's action does: decide
// that in the PR that adds it.
func (s *Server) handleJoinChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if authed && caller.Kind == store.PrincipalAgent {
		if !s.agentMemberGrantAllowed(w, r, schema.CapabilityChannelsJoinPublic) {
			return
		}
	} else if authed && (caller.Kind != store.PrincipalHuman || caller.IsGuest()) {
		s.denyForbidden(w, r, caller, schema.ErrorCodeChannelNotJoinable, "only a member of the community may join a channel")
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "channels: find channel to join failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if !authed {
		// Authentication off: there is nobody to make a member.
		writeError(w, http.StatusBadRequest, "invalid_request", "joining a channel needs a signed-in member")
		return
	}
	req, ok := decodeOptionalJoinBody(w, r)
	if !ok {
		return
	}
	res, err := s.store.JoinChannelConfirmed(ctx, channel.ID, caller.ID, req.ConfirmOperatorStanding, s.now())
	if caller.Kind == store.PrincipalAgent && s.writeAgentMemberGrantRefusal(w, r, err, caller.ID, schema.CapabilityChannelsJoinPublic, channel.ID) {
		return
	}
	var room *store.TemporaryRoomError
	switch {
	case err == nil:
	case errors.As(err, &room):
		// A temporary room took the name since the route table looked
		// (issue #3235).
		s.refuseRoom(w, r, room)
		return
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrChannelNotJoinable):
		s.denyForbidden(w, r, caller, schema.ErrorCodeChannelNotJoinable, "you may not join this channel")
		return
	case errors.Is(err, store.ErrChannelArchived):
		// The store's archived guard (issue #844), after the private
		// channel's uniform not-found.
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
		return
	case errors.Is(err, store.ErrOperatorJoinNeedsConfirmation):
		// The Private profile's operator-join confirmation (issues #3160,
		// #3220): the caller's own join on standing of a channel public
		// only on standing. Said only to a caller who may join it, after
		// the private channel's uniform not-found. Nothing was written.
		writeError(w, http.StatusConflict, schema.ErrorCodeOperatorJoinNeedsConfirmation,
			"this server uses the Private member profile: this channel was made public by operator standing, so joining it by operator standing needs confirm_operator_standing, and the channel's managers are told")
		return
	default:
		slog.ErrorContext(ctx, "channels: join failed", "channel", channel.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	status := http.StatusOK
	if res.Added {
		status = http.StatusCreated
		// The new member's sessions join the channel's roster, and their
		// own channel list gained the channel (issue #1027).
		s.events.notifyChannelRoster(channel.ID)
		s.events.notifyChannelsChanged(caller.ID)
		s.directoryMembershipChanged(ctx, channel.ID, caller.ID)
	}
	writeJSON(w, status, schema.JoinChannelResponseV1{
		Channel: channelDoc(res.Channel),
		Member:  memberDoc(s.shownMember(ctx, res.Member), &caller, false),
	})
}

// handleLeaveChannel serves POST /v1/channels/{channel}/leave: any member
// of the channel leaves it, managers and operators included, losing a
// manager grant with the membership. The last member of a private channel
// may not (409 channel_last_member), except of a temporary room; the last member of a public channel,
// and a member of a default channel, may. A channel the caller is not in is
// the one 404 channel_not_found, whether it exists or not. Guests are refused
// before the handler runs: a guest ends its visit instead.
//
// An agent leaves on channels.join_public (issue #3152), and only a channel
// it joined or made (403 forbidden for one a person put it in, which is that
// person's to change). A temporary room it is in it always may leave (issue
// #3662), without that grant and its rate limit: agentLeaveAllowed.
//
// None of the admin door's catalog dispatches this route. The gate passes a
// dispatched agent (ownAgentCall), but the store still decides any agent
// caller by its member-like grant and its sponsor's ceiling, so adding the
// route to the catalog would change what the door's action does: decide
// that in the PR that adds it.
func (s *Server) handleLeaveChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if !s.agentLeaveAllowed(w, r) {
		return
	}
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if errors.Is(err, store.ErrNotFound) {
		writeChannelNotFound(w)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "channels: find channel to leave failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if !authed {
		// Authentication off: there is nobody whose membership to end.
		writeError(w, http.StatusBadRequest, "invalid_request", "leaving a channel needs a signed-in member")
		return
	}
	// The caller's own id for the channel (issue #3736) is compared only for
	// a member of it: anyone else gets the store's not-found below, which
	// does not say that a channel they may not see holds the name now.
	member, err := s.callerIsMember(r, channel.ID)
	if err != nil {
		slog.ErrorContext(ctx, "channels: check membership to leave failed", "error", err)
		writeInternalError(w)
		return
	}
	if member && !channelIDMatches(w, r, channel.ID) {
		return
	}
	err = s.store.LeaveChannel(ctx, channel.ID, caller.ID, s.now())
	if caller.Kind == store.PrincipalAgent && s.writeAgentMemberGrantRefusal(w, r, err, caller.ID, schema.CapabilityChannelsJoinPublic, channel.ID) {
		return
	}
	switch {
	case err == nil:
	case errors.Is(err, store.ErrAgentNotOwnMembership):
		s.denyForbidden(w, r, caller, "forbidden", "an agent leaves only a channel it joined or made; whoever added it removes it")
		return
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrChannelLastMember):
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelLastMember, "you are the last member of this private channel: someone else must be added before you leave")
		return
	default:
		slog.ErrorContext(ctx, "channels: leave failed", "channel", channel.ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// What a removal does after it commits (handleDeleteChannelMember): no
	// subscription outlives the membership, the roster and the leaver's
	// other sockets are told, and voice lets them go before the answer.
	s.hub.DropPrincipal(channel.ID, caller.ID)
	s.events.dropPrincipal(channel.ID, caller.ID)
	s.ceilingMoved(ctx, caller.ID)
	s.events.notifyChannelRoster(channel.ID)
	s.events.notifyChannelsChanged(caller.ID)
	s.directoryMembershipChanged(ctx, channel.ID, caller.ID)
	s.voiceMemberRemoved(ctx, channel.ID, caller.ID)
	w.WriteHeader(http.StatusNoContent)
}

// maxJoinBodyBytes bounds POST .../join's optional body.
const maxJoinBodyBytes = 1 << 10

// decodeOptionalJoinBody reads POST .../join's body, which may be empty (the
// request as it has always been made) or a JoinChannelRequestV1 (issue
// #3220). It writes a 400 and returns false for anything else.
func decodeOptionalJoinBody(w http.ResponseWriter, r *http.Request) (schema.JoinChannelRequestV1, bool) {
	var req schema.JoinChannelRequestV1
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJoinBodyBytes))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body is too large or unreadable")
		return req, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return req, true
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var extra any
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || decoder.Decode(&req) != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be one JSON object with only confirm_operator_standing")
		return req, false
	}
	return req, true
}
