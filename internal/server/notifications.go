package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Notification preferences and the pending feed (issue #1713, Mobile M11-A;
// docs/design/mobile-notifications.md §4.3, §6.1-§6.3, §9.2). This is the O1
// path: it needs no push transport and no flag, and sends nothing anywhere. A
// client reads and writes its sign-in's preferences, and when it is opened
// fetches what it would have been told about.
//
//	GET /v1/notifications/preferences
//	PUT /v1/notifications/preferences
//	GET /v1/notifications/pending?after=<message id>
//	GET /v2/notifications/pending?after=<opaque cursor>
//
// The preferences are the calling credential's own: no id is in the path, so
// no caller can name another's. The feed reads messages only through
// the store's pending-feed methods, which apply the visibility predicate and
// the reader's live membership, and for DMs check credential provenance.
// This file reads no message row (TestMessageReadsStayInTheVisibilityFunction holds it to
// that), and so a member learns nothing of what is said where they are not.
//
// The routes are for people with a full credential: an agent is refused with
// 403 human_required (as read state), a guest with 403 guest_not_allowed
// (membersOnly, in routes.go), a setup-scope credential by the
// authentication layer (these routes are not in setupScopeRoutes), and a
// request with no credential is 401. They are not previewable and not in the
// admin catalog. Reads and writes are rate limited per credential and per
// principal (notification_limits.go), before the store is touched. Nothing
// here logs a token, a preference's value or a message's text.

// notificationCaller is the check every notification route starts with: a
// verified human with a credential. With authentication off there is no
// credential to hold preferences, and the answer is read state's.
func notificationCaller(w http.ResponseWriter, r *http.Request) (store.Principal, int64, bool) {
	caller, ok := callerFrom(r.Context())
	if !ok {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeReadStateRequireAuth, "notifications require authentication")
		return store.Principal{}, 0, false
	}
	if caller.Kind != store.PrincipalHuman {
		writeError(w, http.StatusForbidden, schema.ErrorCodeHumanRequired, "notifications are for human principals only")
		return store.Principal{}, 0, false
	}
	credentialID, ok := credentialIDFrom(r.Context())
	if !ok {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeReadStateRequireAuth, "notifications require authentication")
		return store.Principal{}, 0, false
	}
	return caller, credentialID, true
}

// handleGetNotificationPreferences serves GET /v1/notifications/preferences:
// the calling credential's preferences, or the defaults when it has written
// none.
func (s *Server) handleGetNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	_, credentialID, ok := notificationCaller(w, r)
	if !ok || !s.takeNotificationReadToken(w, credentialID) {
		return
	}
	prefs, err := s.store.GetNotificationPreferences(r.Context(), credentialID)
	if err != nil {
		slog.ErrorContext(r.Context(), "notifications: read preferences failed", "credential", credentialID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// handlePutNotificationPreferences serves PUT /v1/notifications/preferences:
// the body replaces the whole object, and the answer is what is stored,
// normalised. A body that is not valid is 400 with nothing stored. The
// refusal of an unknown policy does not repeat the value.
func (s *Server) handlePutNotificationPreferences(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	var req schema.PutNotificationPreferencesRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// Validate, then store: the store normalises (deduplicates and orders
	// muted) and writes. A missing or null muted fails Validate, as a
	// missing policy does.
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	// Spent after the body is known to be valid, so a malformed request
	// spends nothing; still before the store is touched.
	if !s.takeNotificationWriteToken(w, caller.ID) {
		return
	}
	prefs, err := s.store.PutNotificationPreferences(ctx, credentialID, schema.NotificationPreferencesV1(req), s.now())
	if errors.Is(err, store.ErrNotFound) {
		// The credential was revoked between authentication and the write.
		writeError(w, http.StatusUnauthorized, "unauthenticated", "authentication required")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "notifications: write preferences failed", "credential", credentialID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// handleListPendingNotifications serves GET /v1/notifications/pending: one
// page of what is new for the calling credential's reader, computed now by
// the predicates the message routes use. The only parameter is after; the
// feed takes no registration id, and the credential scopes it (§4.3).
func (s *Server) handleListPendingNotifications(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	after, err := pendingAfter(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if !s.takeNotificationReadToken(w, credentialID) {
		return
	}
	s.touchPendingFetch(r, credentialID)
	// The reader is built here, in the call, as the guard test requires.
	page, err := s.store.ListPendingNotifications(ctx, readerFor(r, apiV2), credentialID, after)
	if err != nil {
		slog.ErrorContext(ctx, "notifications: pending feed failed", "credential", credentialID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, page)
}

// handleListPendingNotificationsV2 shares the v1 feed's rate limit and
// registration freshness. It gives DMs their own context and cursor position.
func (s *Server) handleListPendingNotificationsV2(w http.ResponseWriter, r *http.Request) {
	_, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	values := query["after"]
	var cursor string
	if len(values) == 1 {
		cursor = values[0]
	}
	after, valid := s.parsePendingCursor(credentialID, cursor)
	if err != nil || len(query) > 1 || len(values) > 1 || (len(query) == 1 && len(values) == 0) || !valid {
		writeError(w, http.StatusBadRequest, "invalid_request", "after must be a pending-notification cursor")
		return
	}
	if !s.takeNotificationReadToken(w, credentialID) {
		return
	}
	page, position, err := s.store.ListPendingNotificationsV2(r.Context(), readerFor(r, apiV2), credentialID, after, s.now())
	if errors.Is(err, store.ErrCredentialNotFound) {
		writeUnauthenticated(w)
		return
	}
	if err != nil {
		slog.ErrorContext(r.Context(), "notifications: pending feed failed", "credential", credentialID, "error", err)
		writeInternalError(w)
		return
	}
	s.touchPendingFetch(r, credentialID)
	page.Cursor = cursor
	if position != after {
		page.Cursor = s.pendingCursor(credentialID, position)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, page)
}

func (s *Server) touchPendingFetch(r *http.Request, credentialID int64) {
	ctx := r.Context()
	// This credential has just read its feed: its registrations are not
	// stale (design §5.8). The update is best effort: a failure is logged,
	// with no target in it, and the feed is answered all the same.
	if err := s.store.TouchPushFetch(ctx, credentialID, s.now()); err != nil {
		slog.WarnContext(ctx, "notifications: could not record the fetch", "credential", credentialID, "error", err)
	}
}

// newPendingCursorKey generates a process-local key for notification cursors.
func newPendingCursorKey() []byte {
	key := make([]byte, sha256.Size)
	if _, err := rand.Read(key); err != nil {
		panic(fmt.Sprintf("notifications: cursor key: %v", err))
	}
	return key
}

// The cursor key signs positions for a single credential. Like a cursor
// from another sign-in, one issued before a server restart is refused and
// the client can start a fresh walk.
func (s *Server) pendingCursorMAC(credentialID int64, position []byte) []byte {
	mac := hmac.New(sha256.New, s.pendingCursorKey)
	mac.Write([]byte("pending-notifications-v2\x00"))
	mac.Write(append(strconv.AppendInt(nil, credentialID, 10), ':'))
	mac.Write(position)
	return mac.Sum(nil)
}

// pendingCursor signs a position as "at:conversation:message", or, for a
// missed call (issue #2240), "at:conversation:c<call id>": a call's message
// part is always math.MaxInt64 and is not written, which keeps the cursor
// within schema.MaxDMCursorBytes.
func (s *Server) pendingCursor(credentialID int64, position store.PendingNotificationPosition) string {
	last := strconv.FormatInt(position.MessageID, 10)
	if position.CallID != "" {
		last = "c" + position.CallID
	}
	raw := []byte(strconv.FormatInt(position.At, 10) + ":" + strconv.FormatInt(position.ConversationID, 10) + ":" + last)
	return base64.RawURLEncoding.EncodeToString(append(raw, s.pendingCursorMAC(credentialID, raw)...))
}

func (s *Server) parsePendingCursor(credentialID int64, cursor string) (store.PendingNotificationPosition, bool) {
	if cursor == "" {
		return store.PendingNotificationPosition{At: math.MinInt64}, true
	}
	if !schemaCursorOK(cursor) {
		return store.PendingNotificationPosition{}, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	end := len(raw) - sha256.Size
	if err != nil || end <= 0 || !hmac.Equal(raw[end:], s.pendingCursorMAC(credentialID, raw[:end])) {
		return store.PendingNotificationPosition{}, false
	}
	parts := strings.Split(string(raw[:end]), ":")
	if len(parts) != 3 {
		return store.PendingNotificationPosition{}, false
	}
	at, errAt := strconv.ParseInt(parts[0], 10, 64)
	conversation, errConversation := strconv.ParseInt(parts[1], 10, 64)
	if call, ok := strings.CutPrefix(parts[2], "c"); ok {
		// The server signed it, so the id is one it issued; it is still
		// held to the attempt id's shape.
		return store.PendingNotificationPosition{At: at, ConversationID: conversation, MessageID: math.MaxInt64, CallID: call},
			errAt == nil && errConversation == nil && conversation > 0 && len(call) >= schema.MinPrivateCallIDBytes && schemaCursorOK(call)
	}
	message, errMessage := strconv.ParseInt(parts[2], 10, 64)
	return store.PendingNotificationPosition{At: at, ConversationID: conversation, MessageID: message},
		errAt == nil && errConversation == nil && errMessage == nil
}

// pendingAfter reads the feed's one parameter: after, optional, a
// non-negative integer, given at most once. Any other parameter is refused,
// so a client that sends a registration id learns it is not wanted.
func pendingAfter(r *http.Request) (int64, error) {
	query := r.URL.Query()
	for name := range query {
		if name != "after" {
			return 0, errors.New("the only query parameter is after")
		}
	}
	values := query["after"]
	switch len(values) {
	case 0:
		return 0, nil
	case 1:
		after, err := strconv.ParseInt(values[0], 10, 64)
		if err != nil || after < 0 {
			return 0, errors.New("after must be a non-negative integer")
		}
		return after, nil
	default:
		return 0, errors.New("after must be given once")
	}
}

// Channel notification settings (issue #1831; pkg/schema
// notification_channel.go): a level per channel and a mute that ends on its
// own, for the calling credential, on routes of their own so that PUT
// /v1/notifications/preferences keeps its replace rule and a client that
// knows only that route never erases them.
//
//	GET    /v1/notifications/channels
//	GET    /v1/notifications/channels/{channel_id}
//	PATCH  /v1/notifications/channels/{channel_id}
//	DELETE /v1/notifications/channels/{channel_id}
//
// The caller rule is notificationCaller's. A channel the caller is not a
// member of now, and one that does not exist, are the same channel_not_found
// for GET and PATCH (writeChannelNotFound), so the routes tell nothing about
// a channel the caller cannot read. DELETE is 204 for any channel id: it can
// only return the caller's own settings to the defaults, and its answer does
// not depend on the channel. Reads spend the notification read bucket;
// writes the channel settings' own (notification_limits.go).

// notificationChannel resolves the path's channel_id to a channel the caller
// is a member of now, or writes the response and reports false: 400 for an id
// that is not a positive integer, the uniform channel_not_found for an
// unknown channel or one the caller is not in, 500 for a store failure.
func (s *Server) notificationChannel(w http.ResponseWriter, r *http.Request, caller store.Principal) (int64, bool) {
	ctx := r.Context()
	channelID, ok := pathID(w, r, "channel_id", "channel")
	if !ok {
		return 0, false
	}
	// One lookup answers an unknown channel and one the caller is not in (or
	// is banned from) alike, so neither the answer nor its timing tells them
	// apart.
	member, err := s.store.IsChannelMember(ctx, channelID, caller.ID)
	if err != nil {
		slog.ErrorContext(ctx, "notifications: check membership failed", "error", err)
		writeInternalError(w)
		return 0, false
	}
	if !member {
		writeChannelNotFound(w)
		return 0, false
	}
	return channelID, true
}

// handleListChannelNotifications serves GET /v1/notifications/channels: the
// settings of the caller's credential that are not the defaults now, for the
// channels the caller is a member of now.
func (s *Server) handleListChannelNotifications(w http.ResponseWriter, r *http.Request) {
	caller, credentialID, ok := notificationCaller(w, r)
	if !ok || !s.takeNotificationReadToken(w, credentialID) {
		return
	}
	channels, err := s.store.ListChannelNotifications(r.Context(), credentialID, caller.ID, s.now())
	if err != nil {
		slog.ErrorContext(r.Context(), "notifications: list channel settings failed", "credential", credentialID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.ListChannelNotificationsResponseV1{Channels: channels, Limit: schema.MaxChannelNotificationSettings})
}

// handleGetChannelNotifications serves GET
// /v1/notifications/channels/{channel_id}: the caller's credential's settings
// for a channel the caller is in, the defaults when it has none.
func (s *Server) handleGetChannelNotifications(w http.ResponseWriter, r *http.Request) {
	caller, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	channelID, ok := s.notificationChannel(w, r, caller)
	if !ok || !s.takeNotificationReadToken(w, credentialID) {
		return
	}
	got, err := s.store.GetChannelNotifications(r.Context(), credentialID, channelID, s.now())
	if err != nil {
		slog.ErrorContext(r.Context(), "notifications: read channel settings failed", "credential", credentialID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// handlePatchChannelNotifications serves PATCH
// /v1/notifications/channels/{channel_id}: the fields sent change, the rest
// are kept, and a mute's length runs from the server's clock now. The answer
// is the settings as stored. A body that is not valid is 400 with nothing
// stored, and does not repeat the value refused.
func (s *Server) handlePatchChannelNotifications(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	channelID, ok := s.notificationChannel(w, r, caller)
	if !ok {
		return
	}
	var req schema.PatchChannelNotificationsRequestV1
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
	if !s.takeChannelSettingsWriteToken(w, caller.ID) {
		return
	}
	got, err := s.store.PatchChannelNotifications(ctx, credentialID, channelID, req, s.now())
	switch {
	case errors.Is(err, store.ErrNotFound):
		// The credential was revoked between authentication and the write.
		writeUnauthenticated(w)
		return
	case errors.Is(err, store.ErrChannelNotificationsLimit):
		writeError(w, http.StatusConflict, schema.ErrorCodeChannelNotificationsLimitReached,
			"this sign-in already holds notification settings for 1000 channels; clear some first")
		return
	case err != nil:
		slog.ErrorContext(ctx, "notifications: write channel settings failed", "credential", credentialID, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, got)
}

// handleDeleteChannelNotifications serves DELETE
// /v1/notifications/channels/{channel_id}: the caller's credential's settings
// for that channel return to the defaults. 204 whether or not there were any,
// and for a channel the caller cannot read: the answer tells nothing.
func (s *Server) handleDeleteChannelNotifications(w http.ResponseWriter, r *http.Request) {
	caller, credentialID, ok := notificationCaller(w, r)
	if !ok {
		return
	}
	channelID, ok := pathID(w, r, "channel_id", "channel")
	if !ok || !s.takeChannelSettingsWriteToken(w, caller.ID) {
		return
	}
	if err := s.store.DeleteChannelNotifications(r.Context(), credentialID, channelID); err != nil {
		slog.ErrorContext(r.Context(), "notifications: clear channel settings failed", "credential", credentialID, "error", err)
		writeInternalError(w)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
