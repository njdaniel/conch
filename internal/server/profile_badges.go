package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Profile badges (issue #3790, docs/design/profile-badges.md §6, §8). A holder
// of manage_members makes badges and gives them to people and agents; a person
// takes off any they wear. A badge gives no rights, so nothing here asks for a
// password again. The list of badges is for managers alone: a badge's name can
// be private, and everyone else learns of one only from a member row that
// carries it. Agents wear badges and are refused every one of these routes.

// writeBadgeError answers a store refusal of a badge write.
func (s *Server) writeBadgeError(w http.ResponseWriter, r *http.Request, err error) {
	ctx := r.Context()
	caller, _ := callerFrom(ctx)
	var denied *store.PermissionError
	var reserved *store.BadgeNameReservedError
	switch {
	// The permission went between the route's check and the write.
	case errors.As(err, &denied), errors.Is(err, store.ErrManageMembersRequired):
		s.denyBadges(w, r, caller)
	case errors.Is(err, store.ErrOwnerProtected):
		s.denyForbidden(w, r, caller, "forbidden", "only an owner may act on an owner")
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
	case errors.Is(err, store.ErrBadgeNotFound):
		writeError(w, http.StatusNotFound, schema.ErrorCodeBadgeNotFound, "badge not found")
	case errors.Is(err, store.ErrBadgeNameTaken):
		writeError(w, http.StatusConflict, schema.ErrorCodeBadgeNameTaken, "another badge has this name, or one that looks the same")
	case errors.As(err, &reserved):
		writeError(w, http.StatusBadRequest, schema.ErrorCodeBadgeNameReserved,
			fmt.Sprintf("this name reads as %q, and a badge must not look like a role on the server; choose another", reserved.Word))
	case errors.Is(err, store.ErrNameInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", "a badge name must have a character a reader can see")
	case errors.Is(err, store.ErrTooManyWorn):
		writeError(w, http.StatusConflict, schema.ErrorCodeTooManyBadges,
			fmt.Sprintf("one person can wear at most %d badges; take one off first", schema.MaxProfileBadgesPerPrincipal))
	case errors.Is(err, store.ErrTooManyBadges):
		writeError(w, http.StatusConflict, schema.ErrorCodeTooManyBadges,
			fmt.Sprintf("a server holds at most %d badges; delete one first", schema.MaxProfileBadges))
	default:
		slog.ErrorContext(ctx, "badges: write failed", "error", err)
		writeInternalError(w)
	}
}

// denyBadges refuses a caller without manage_members: an operator, who could
// hold it, is told permission_denied naming it; a member, who cannot,
// forbidden, as denyAvatarRemoval.
func (s *Server) denyBadges(w http.ResponseWriter, r *http.Request, caller store.Principal) {
	if named := refusedPermission(caller, schema.PermManageMembers); named != "" {
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied,
			fmt.Sprintf("badges need the %s permission, which you do not hold on this server", named), named)
		return
	}
	s.denyForbidden(w, r, caller, "forbidden", "only an operator may do this; you may take off your own badges")
}

// badgeWearersChanged tells the clients that show a badge that it changed for
// everyone who wears it: the two signals a picture sends. Only a viewer who may
// know a wearer hears the directory's.
func (s *Server) badgeWearersChanged(watch store.BadgeWatch) {
	if !watch.Worn {
		return
	}
	s.events.notifyRosters()
	s.events.notifyDirectoryChanged(watch.Everyone, watch.IDs...)
}

// badgeWornChanged is the same after one wearer's badges changed.
func (s *Server) badgeWornChanged(ctx context.Context, principalID int64) {
	s.events.notifyRosters()
	s.directoryPrincipalChanged(ctx, principalID, nil)
}

// handleListProfileBadges serves GET /v1/badges: every badge, and how many
// hold each.
func (s *Server) handleListProfileBadges(w http.ResponseWriter, r *http.Request) {
	badges, err := s.store.ListProfileBadges(r.Context())
	if err != nil {
		slog.ErrorContext(r.Context(), "badges: list failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.ListProfileBadgesResponseV1{Badges: badges})
}

// decodeBadgeRequest reads the body of a create or a change. It answers the
// request when the body is not one.
func decodeBadgeRequest(w http.ResponseWriter, r *http.Request) (schema.ProfileBadgeRequestV1, bool) {
	var req schema.ProfileBadgeRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return req, false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return req, false
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return req, false
	}
	return req, true
}

// handleCreateProfileBadge serves POST /v1/badges.
func (s *Server) handleCreateProfileBadge(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeBadgeRequest(w, r)
	if !ok {
		return
	}
	badge, err := s.store.CreateProfileBadge(r.Context(), auditActor(r.Context()), req, s.now())
	if err != nil {
		s.writeBadgeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, badge)
}

// handleChangeProfileBadge serves PUT /v1/badges/{id}.
func (s *Server) handleChangeProfileBadge(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", "badge")
	if !ok {
		return
	}
	req, ok := decodeBadgeRequest(w, r)
	if !ok {
		return
	}
	badge, watch, changed, err := s.store.ChangeProfileBadge(r.Context(), auditActor(r.Context()), id, req, s.now())
	if err != nil {
		s.writeBadgeError(w, r, err)
		return
	}
	if changed {
		s.badgeWearersChanged(watch)
	}
	writeJSON(w, http.StatusOK, badge)
}

// handleDeleteProfileBadge serves DELETE /v1/badges/{id}, which takes the
// badge off everyone.
func (s *Server) handleDeleteProfileBadge(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r, "id", "badge")
	if !ok {
		return
	}
	watch, err := s.store.DeleteProfileBadge(r.Context(), auditActor(r.Context()), id, s.now())
	if err != nil {
		s.writeBadgeError(w, r, err)
		return
	}
	s.badgeWearersChanged(watch)
	w.WriteHeader(http.StatusNoContent)
}

// shownMember is m with the badges a member list shows it wearing, for the
// answer of an add or a join that has been written. When they can't be read the
// answer goes without: the write is done, and a 500 would say that it is not.
func (s *Server) shownMember(ctx context.Context, m store.ChannelMember) store.ChannelMember {
	worn, err := s.store.WornBadges(ctx, m.PrincipalID)
	if err != nil {
		slog.WarnContext(ctx, "badges: answering a member without them", "principal", m.PrincipalID, "error", err)
		return m
	}
	m.Badges = worn
	return m
}

// badgePath reads the two ids of /v1/principals/{id}/badges/{badge_id}.
func badgePath(w http.ResponseWriter, r *http.Request) (principalID, badgeID int64, ok bool) {
	if principalID, ok = pathID(w, r, "id", "principal"); !ok {
		return 0, 0, false
	}
	badgeID, ok = pathID(w, r, "badge_id", "badge")
	return principalID, badgeID, ok
}

// handleGiveProfileBadge serves PUT /v1/principals/{id}/badges/{badge_id}.
// Giving a badge that is worn already is a 204 with no audit row and no signal.
func (s *Server) handleGiveProfileBadge(w http.ResponseWriter, r *http.Request) {
	principalID, badgeID, ok := badgePath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	caller, _ := callerFrom(ctx)
	visible, err := s.store.GiveProfileBadge(ctx, auditActor(ctx), caller.ID, principalID, badgeID, s.now())
	if err != nil {
		s.writeBadgeError(w, r, err)
		return
	}
	if visible {
		s.badgeWornChanged(ctx, principalID)
	}
	w.WriteHeader(http.StatusNoContent)
}

// handleRemoveProfileBadge serves DELETE /v1/principals/{id}/badges/{badge_id}:
// a person takes off their own, and a holder of manage_members anyone's but an
// owner's (unless an owner). Who may is decided before the wearer or the badge
// is looked at, so a refused caller learns nothing of either, and a person who
// takes off a badge they do not wear gets the same 204 whether or not there is
// such a badge. The store decides it again under its write lock.
func (s *Server) handleRemoveProfileBadge(w http.ResponseWriter, r *http.Request) {
	principalID, badgeID, ok := badgePath(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	caller, authed := callerFrom(ctx)
	if authed && caller.ID != principalID {
		allowed, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
		if !ok {
			return
		}
		if !allowed {
			s.denyBadges(w, r, caller)
			return
		}
	}
	visible, err := s.store.RemoveProfileBadge(ctx, auditActor(ctx), caller.ID, principalID, badgeID, s.now())
	if err != nil {
		s.writeBadgeError(w, r, err)
		return
	}
	if visible {
		s.badgeWornChanged(ctx, principalID)
	}
	w.WriteHeader(http.StatusNoContent)
}
