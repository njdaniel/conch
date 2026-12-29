package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	var req schema.CreateChannelRequest
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// A phone keyboard adds a trailing space; the name is what is between.
	req.Name = strings.TrimSpace(req.Name)
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	// The creator is the channel's first member. With auth off, or when the
	// admin door dispatches the action for an agent, the channel starts with
	// no members: the door's action never makes its agent a member. A human
	// at the door acts for themself and is a member, as on the route.
	caller, authed := callerFrom(ctx)
	var creatorID int64
	if _, dispatched := dispatchedHere(r); authed && (!dispatched || caller.Kind != store.PrincipalAgent) {
		creatorID = caller.ID
	}
	channel, err := s.store.CreateChannelAs(ctx, auditActor(ctx), req.Name, creatorID)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	if errors.Is(err, store.ErrDuplicate) {
		writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
		return
	}
	if errors.Is(err, store.ErrNameInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "channels: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// The creator's other tabs list the new channel (issue #1027).
	s.events.notifyChannelsChanged(creatorID)
	if creatorID != 0 {
		s.directoryMembershipChanged(ctx, channel.ID, creatorID)
	}
	writeJSON(w, http.StatusCreated, schema.CreateChannelResponse{Channel: channelFromStore(channel)})
}

// The daily bound on a member's tries at creating a channel (issue #981,
// community model §5): creating is the rename limiter's pattern, as a
// collision is an existence oracle on private names. The creations
// themselves are bounded by channels_per_day of the limits block, which the
// store reads under its write lock (Permissions V2 B6, store/limits.go). A
// holder of manage_channels is bounded by neither.
const createAttemptsPerDay = 30

// handleCreateChannelV1 serves POST /v1/channels (issue #981, ADR-013
// decision 2): a community member makes a public or private channel and is
// its only member and its manager (O9). Guests are refused before the
// handler runs (membersOnly); the store decides membership and the create
// permission again under its write lock. Every collision is the one 409
// channel_exists, recorded without the name and counted against the
// caller's attempts.
//
// An agent creates on channels.create_owned (issue #3152): the manifest gate
// first (agentMemberGrantAllowed, 403 forbidden without it, before the name
// is looked at), then the store's own standing (its sponsor's ceiling, the
// member cell) and the member's limits. It is the channel's only member and
// not its manager, and the answer says manages=false.
//
// None of the admin door's catalog dispatches this route. The gate passes a
// dispatched agent (ownAgentCall), but the store still decides any agent
// caller by its member-like grant and its sponsor's ceiling, so adding the
// route to the catalog would change what the door's action does: decide
// that in the PR that adds it.
func (s *Server) handleCreateChannelV1(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// An agent's gate before the body is read (issue #3152).
	if !s.agentMemberGrantAllowed(w, r, schema.CapabilityChannelsCreateOwned) {
		return
	}
	var req schema.CreateChannelRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// A phone keyboard adds a trailing space; the name is what is between.
	req.Name = strings.TrimSpace(req.Name)
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, authed := callerFrom(ctx)
	if !authed {
		// --auth off: no member to make the manager; the channel is the
		// system's, as POST /v0/channels makes it.
		s.handleCreateChannelUnowned(w, r, req)
		return
	}
	create := store.ChannelCreate{
		CallerID:   caller.ID,
		Name:       req.Name,
		Visibility: req.Visibility,
		Attempts:   createAttemptsPerDay,
	}
	channel, err := s.store.CreateChannelV1(ctx, create, s.now())
	if errors.Is(err, store.ErrDuplicate) {
		err = s.store.RecordChannelCreateRefused(context.WithoutCancel(ctx), create, s.now())
		if err == nil {
			writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
			return
		}
	}
	// The lifetime cap (issue #3157) is recorded as a collision is, against
	// the caller's daily tries: once those are spent the answer is the 429
	// below and nothing more is written.
	if capped := (*store.ChannelCapError)(nil); errors.As(err, &capped) {
		err = s.store.RecordChannelCapRefused(context.WithoutCancel(ctx), create, capped, s.now())
		if err == nil {
			writeChannelCapError(w, capped)
			return
		}
	}
	if caller.Kind == store.PrincipalAgent && s.writeAgentMemberGrantRefusal(w, r, err, caller.ID, schema.CapabilityChannelsCreateOwned, 0) {
		return
	}
	var limited *store.RenameLimitedError
	var denied *store.ChannelCreatePermissionError
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotCommunityMember):
		s.denyForbidden(w, r, caller, "forbidden", "only a member of the community may create a channel")
		return
	case errors.As(err, &denied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "you may not create a "+string(req.Visibility)+" channel", refusedPermission(caller, denied.Perm))
		return
	case errors.As(err, &limited):
		s.writeChannelCreateLimitError(ctx, w, limited)
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	default:
		// An unreadable channels_per_day or channels_per_member lands here:
		// the creation is refused (fail closed).
		slog.ErrorContext(ctx, "channels: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	s.events.notifyChannelsChanged(caller.ID)
	s.directoryMembershipChanged(ctx, channel.ID, caller.ID)
	writeJSON(w, http.StatusCreated, schema.CreateChannelResponseV1{Channel: channelDoc(channel)})
}

// handleCreateChannelUnowned is POST /v1/channels with no caller (--auth
// off): the channel has no member, as POST /v0/channels makes it, with the
// visibility asked for.
func (s *Server) handleCreateChannelUnowned(w http.ResponseWriter, r *http.Request, req schema.CreateChannelRequestV1) {
	ctx := r.Context()
	channel, err := s.store.CreateUnownedChannel(ctx, auditActor(ctx), req.Name, req.Visibility)
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	case err != nil:
		slog.ErrorContext(ctx, "channels: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusCreated, schema.CreateChannelResponseV1{Channel: channelFromStore(channel)})
}

// writeChannelCapError is the lifetime cap's refusal (issue #3157): 409
// channel_cap_reached with the cap and the count. It has no Retry-After:
// waiting does not cure it, and archiving a channel refunds nothing.
func writeChannelCapError(w http.ResponseWriter, capped *store.ChannelCapError) {
	message := fmt.Sprintf("you have created %d channels, archived ones included, and this server allows each member at most %d", capped.Count, capped.Cap)
	if capped.Cap == 0 {
		message = fmt.Sprintf("this server allows each member to create no channels: the cap is 0, and you have created %d", capped.Count)
	}
	writeError(w, http.StatusConflict, schema.ErrorCodeChannelCapReached, message)
}

func (s *Server) writeChannelCreateLimitError(ctx context.Context, w http.ResponseWriter, limited *store.RenameLimitedError) {
	seconds := max(1, int(math.Ceil(limited.Until.Sub(s.now()).Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	message := fmt.Sprintf("you may try to create channels at most %d times a day", createAttemptsPerDay)
	// channels_per_day through its one read (store/limits.go), for the
	// message only: the refusal stands whatever it reads.
	if perDay, err := s.store.ChannelsPerDay(ctx); err == nil {
		message = fmt.Sprintf("you may create channels at most %d times, and try at most %d times, a day", perDay, createAttemptsPerDay)
	}
	writeJSON(w, http.StatusTooManyRequests, schema.Error{
		Code:              schema.ErrorCodeRateLimited,
		Message:           message,
		RetryAfterSeconds: seconds,
	})
}

// handleChannelSettings serves PUT /v1/channels/{id}/settings (issue #981,
// ADR-013 O5): an operator holding manage_channels changes a channel's
// visibility and default mark. The route class refuses every non-operator
// with one 403 before anything is looked up, and a restricted operator is
// refused here before the id is read, so no answer to either says whether
// a channel exists. Turning private keeps every member; unmarking the last
// default channel while open sign-up is on turns sign-up off. The optional
// posting mode is audited and published with the other channel settings.
func (s *Server) handleChannelSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	var actorID int64
	if authed {
		allowed, ok := s.canOrFail(w, r, caller, schema.PermManageChannels)
		if !ok {
			return
		}
		if !allowed {
			s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "changing a channel's settings needs manage_channels", refusedPermission(caller, schema.PermManageChannels))
			return
		}
		actorID = caller.ID
	}
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	var req schema.ChannelSettingsRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if req.Posting != nil && caller.Kind == store.PrincipalAgent {
		dispatch, ok := dispatchedHere(r)
		if !ok || dispatch.action != schema.AdminActionSetChannelPosting || dispatch.approvalID == 0 {
			writeError(w, http.StatusForbidden, errForbidden.Code, "An approved set_channel_posting action is required.")
			return
		}
	}

	res, err := s.store.ChannelSettings(ctx, auditActor(ctx), actorID, id, store.ChannelSettingsChange{Visibility: req.Visibility, Default: req.Default, Archived: req.Archived, Posting: req.Posting,
		TemporaryRoomLobby: req.TemporaryRoomLobby, TemporaryRoomTemplate: req.TemporaryRoomTemplate}, s.now())
	var room *store.TemporaryRoomError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManageChannelsRequired):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, "changing a channel's settings needs manage_channels", refusedPermission(caller, schema.PermManageChannels))
		return
	case errors.Is(err, store.ErrChannelSettingsConflict):
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelSettingsConflict, "a default channel must be public: unmark it to make it private, or make it public to mark it")
		return
	case errors.Is(err, store.ErrChannelArchiveDefault):
		// Decision 4 (issue #844): a default channel is never archived, so
		// archiving cannot turn open sign-up off as a side effect.
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelArchiveDefault, "a default channel cannot be archived: stop it being a default channel first")
		return
	case errors.As(err, &room) && errors.Is(err, store.ErrTemporaryRoomQuota):
		writeError(w, http.StatusConflict, schema.ErrorCodeTemporaryRoomQuota, room.Reason)
		return
	case errors.As(err, &room):
		writeError(w, http.StatusConflict, schema.ErrorCodeTemporaryRoomNotAllowed, room.Reason)
		return
	case err != nil:
		slog.ErrorContext(ctx, "channels: settings failed", "channel", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if res.Changed && req.Archived != nil && *req.Archived && res.Channel.Archived() {
		// Archived by this request (the store's archived guard now refuses
		// every write in the channel): voice in progress ends before the
		// answer (issue #844, decision 7). Restore starts nothing.
		s.voiceChannelArchived(ctx, id)
	}
	if res.Changed {
		// Every open events socket of the channel is sent the channel as it
		// now is, and its members' channel lists carry the new fields.
		s.events.notifyChannel(id, eventRef{kind: eventChannel, id: id})
		s.channelRenamedLists(ctx, id)
	}
	if res.Changed {
		// The implicit grant of the agent that created the channel follows
		// its sponsor's create permission for the visibility it has now
		// (issue #3152): its subscriptions are checked again. Any change,
		// not only a visibility request: marking a private channel default
		// makes it public too (setDefaultChannelTx).
		s.ownedChannelCeilingMoved(ctx, id)
	}
	resp := schema.ChannelSettingsResponseV1{Channel: channelFromStore(res.Channel), OpenSignupTurnedOff: res.OpenSignupTurnedOff}
	// Marking a channel default while members cannot see the directory is
	// allowed, and says what it does to it (design §13.7, O14a): everyone in
	// a default channel sees everyone else in it.
	if req.Default != nil && *req.Default && res.Channel.IsDefault {
		// The change is made; a warning is a help, so a failed read logs and
		// the answer goes without it.
		if doc, err := s.store.Permissions(ctx); err != nil {
			slog.ErrorContext(ctx, "channels: read the permissions for the warning failed", "channel", id, "error", err)
		} else if !memberCell(doc.Rows, schema.PermSeeMemberDirectory) {
			resp.Warnings = []schema.PermissionsWarning{schema.PermissionsWarningDefaultChannelExposesMembers}
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// channelDoc is channelFromStore with the caller's manager grant.
func channelDoc(channel store.Channel) schema.ChannelV0 {
	doc := channelFromStore(channel)
	doc.Manages = channel.Manages
	return doc
}

// The refusals every channel name write shares (issue #727). A channel name
// is unique by how it reads, as a principal's is, so a name that differs
// from another channel's only by case or look-alike characters is taken.
const (
	channelExistsMessage        = "a channel with this name, or one that looks the same, already exists"
	channelNameInvisibleMessage = "schema: channel name must have a character a reader can see"
	channelNameStaleMessage     = "the channel is no longer called that: it was renamed meanwhile; list the channels and try again"
)

// handleRenameChannel serves PUT /v1/channels/{id}/name (issues #727, #791).
// An owner, and an operator holding manage_channels, are unlimited (the
// store decides the standing, ADR-014 design §7.2.1); a channel manager,
// a restricted operator included, has the same rename and attempt
// bounds as a principal self-rename. The route class hides an unknown or
// non-member channel before the body is read. A duplicate-name refusal is
// audited without either name and counts toward the manager's attempt limit.
func (s *Server) handleRenameChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	var req schema.RenameChannelRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// A phone keyboard adds a trailing space; the name is what is between.
	req.Name = strings.TrimSpace(req.Name)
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
	res, err := s.store.RenameChannel(ctx, auditActor(ctx), id, req.From, req.Name, s.now(), opt)
	var limited *store.RenameLimitedError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManagerRefused):
		s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or channel manager required", refusedPermission(caller, schema.PermManageChannels))
		return
	case errors.Is(err, store.ErrChannelNameStale):
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelNameStale, channelNameStaleMessage)
		return
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", channelNameInvisibleMessage)
		return
	case errors.Is(err, store.ErrDuplicate):
		if authed {
			if rerr := s.store.RecordChannelRenameRefused(context.WithoutCancel(ctx), caller.ID, id, opt.Limits, s.now()); rerr != nil {
				switch {
				case errors.As(rerr, &limited):
					s.writeChannelRenameLimitError(w, limited)
				case errors.Is(rerr, store.ErrNotFound):
					writeChannelNotFound(w)
				case errors.Is(rerr, store.ErrManagerRefused):
					s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or channel manager required", refusedPermission(caller, schema.PermManageChannels))
				default:
					slog.ErrorContext(ctx, "channels: audit refused rename failed", "channel", id, "error", rerr)
					writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
				}
				return
			}
		}
		writeError(w, http.StatusConflict, "channel_exists", channelExistsMessage)
		return
	case errors.As(err, &limited):
		s.writeChannelRenameLimitError(w, limited)
		return
	case err != nil:
		slog.ErrorContext(ctx, "channels: rename failed", "channel", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if res.Changed {
		// Every open events socket of the channel is sent the channel as it
		// now is. The message and voice sockets are bound to the id and need
		// nothing; no socket is closed.
		s.events.notifyChannel(id, eventRef{kind: eventChannel, id: id})
		s.channelRenamedLists(ctx, id)
	}
	writeJSON(w, http.StatusOK, schema.RenameChannelResponseV1{Channel: channelFromStore(res.Channel)})
}

// handleSetChannelTopic serves PUT /v1/channels/{id}/topic (issue #1503,
// docs/design/channel-topic.md §3). The route class (accessChannelManager)
// hides an unknown or non-member channel before the body is read and
// refuses a member who does not manage the channel; the store decides the
// standing again in the write transaction. There is no precondition and no
// attempt limit, and an archived channel takes the write. The same string
// is a 200 that writes, audits and sends nothing.
func (s *Server) handleSetChannelTopic(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "channel")
	if !ok {
		return
	}
	var req schema.SetChannelTopicRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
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
	res, err := s.store.SetChannelTopic(ctx, auditActor(ctx), caller.ID, id, req.Topic, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeChannelNotFound(w)
		return
	case errors.Is(err, store.ErrManagerRefused):
		s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or channel manager required", refusedPermission(caller, schema.PermManageChannels))
		return
	case err != nil:
		slog.ErrorContext(ctx, "channels: set topic failed", "channel", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if res.Changed {
		// Every open events socket of the channel is sent the channel as it
		// now is, and its human members' lists are told to re-read.
		s.events.notifyChannel(id, eventRef{kind: eventChannel, id: id})
		s.channelRenamedLists(ctx, id)
	}
	writeJSON(w, http.StatusOK, schema.SetChannelTopicResponseV1{Channel: channelFromStore(res.Channel)})
}

// channelRenamedLists tells every human member of a renamed channel that
// their channel list changed (issue #1027, membership-live.md §2): the name
// is in it. The members are read after the commit, so each one told can read
// the new name. A failed read is logged and does not fail the rename; the
// member's next re-read of the list catches up.
func (s *Server) channelRenamedLists(ctx context.Context, channelID int64) {
	members, err := s.store.ListChannelMembersBare(ctx, channelID)
	if err != nil {
		slog.ErrorContext(ctx, "channels: list members after rename failed", "channel", channelID, "error", err)
		return
	}
	ids := make([]int64, 0, len(members))
	for _, m := range members {
		if m.Kind == store.PrincipalHuman {
			ids = append(ids, m.PrincipalID)
		}
	}
	s.events.notifyChannelsChanged(ids...)
}

func (s *Server) writeChannelRenameLimitError(w http.ResponseWriter, limited *store.RenameLimitedError) {
	seconds := max(1, int(math.Ceil(limited.Until.Sub(s.now()).Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	writeJSON(w, http.StatusTooManyRequests, schema.Error{
		Code:              schema.ErrorCodeRateLimited,
		Message:           fmt.Sprintf("you may rename channels at most %d times, and try at most %d times, a day", renamesPerDay, renameAttemptsPerDay),
		RetryAfterSeconds: seconds,
	})
}

func (s *Server) handleListChannels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// With a caller, only the caller's channels (operators included); with no
	// caller (AuthOff), every channel as before.
	var channels []store.Channel
	var err error
	if caller, ok := callerFrom(ctx); ok {
		channels, err = s.store.ListChannelsForPrincipal(ctx, caller.ID)
	} else {
		channels, err = s.store.ListChannels(ctx)
	}
	if err != nil {
		slog.ErrorContext(ctx, "channels: list failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	resp := schema.ListChannelsResponse{Channels: make([]schema.ChannelV0, 0, len(channels))}
	for _, ch := range channels {
		resp.Channels = append(resp.Channels, channelDoc(ch))
	}
	writeJSON(w, http.StatusOK, resp)
}

// archivedAtWire is a channel's archive time as the wire carries it: nil while
// the channel is live, so archived_at is omitted (issue #844).
func archivedAtWire(channel store.Channel) *schema.Timestamp {
	if !channel.Archived() {
		return nil
	}
	ts := schema.NewTimestamp(channel.ArchivedAt)
	return &ts
}

func channelFromStore(channel store.Channel) schema.ChannelV0 {
	var archivedAt *time.Time
	if channel.Archived() {
		at := channel.ArchivedAt.UTC()
		archivedAt = &at
	}
	return schema.ChannelV0{
		ArchivedAt: archivedAt,
		ID:         channel.ID,
		Name:       channel.Name,
		// The wire timestamp is always UTC; store values carry the server's
		// local zone.
		CreatedAt:  channel.CreatedAt.UTC(),
		Visibility: channel.Visibility,
		Default:    channel.IsDefault,
		Topic:      channel.Topic,
		Posting:    channel.Posting,

		Temporary:             channel.Temporary,
		LobbyID:               channel.LobbyID,
		RoomOwnerID:           channel.RoomOwnerID,
		Capacity:              channel.Capacity,
		TemporaryRoomLobby:    channel.TemporaryRoomLobby,
		TemporaryRoomTemplate: channel.TemporaryRoomTemplate,
	}
}
