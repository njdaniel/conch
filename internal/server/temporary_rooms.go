package server

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The temporary-room settings routes (Permissions V2 B3d, issue #3233;
// docs/design/permissions-v2/03-design.md §6.2): the feature switch and the
// grace period. The four quotas are limits of the permissions document
// (limits.go), and a lobby is marked through the channel settings route. No
// route makes a room yet (issue #3234).

// handleGetTemporaryRoomSettings serves GET /v1/temporary-rooms/settings,
// which any operator may read, as the joining settings. With authentication
// off there is no operator, and it is refused.
func (s *Server) handleGetTemporaryRoomSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if _, ok := callerFrom(ctx); !ok {
		writeUnauthenticated(w)
		return
	}
	out, err := s.store.TemporaryRoomSettings(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "temporary rooms: read settings failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, out)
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
		writeJSON(w, http.StatusOK, out)
	}
}
