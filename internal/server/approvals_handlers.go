package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// writeApprovalChannelNotFound is the single response for an approval aimed at
// a channel that does not exist and at one the caller is not a member of, so
// that membership is never revealed (issue #92).
func writeApprovalChannelNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusBadRequest, "channel_not_found", "channel not found")
}

// writeApprovalNotFound is the single response for an unknown approval id and
// for an approval in a channel the caller is not a member of.
func writeApprovalNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "approval_not_found", "approval not found")
}

// handleCreateApproval serves POST /v1/approvals: a principal raises a new
// approval, which is persisted pending with its approval_created audit event,
// notified, and armed with its deadline timer.
//
// With an authenticated caller (issue #92) the requester is the caller — a
// requester_id naming anyone else is refused — and the caller must be a member
// of the target channel. The audit actor is therefore the authenticated
// principal. With no caller (AuthOff) the body supplies the requester ID.
// Announcement channels require a requester with posting rights.
func (s *Server) handleCreateApproval(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req schema.CreateApprovalRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// Bind before validation: Validate rejects a zero requester_id, but an
	// authenticated caller may omit it.
	if !s.bindCallerID(w, r, &req.RequesterID, "requester_mismatch", "requester_id does not match the authenticated principal") {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if adminPayloadAuthored(req.Payload) {
		writeError(w, http.StatusBadRequest, "invalid_request", errAdminPayloadAuthored)
		return
	}

	if _, err := s.store.PrincipalByID(ctx, req.RequesterID); errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "requester_not_found", "requester not found")
		return
	} else if err != nil {
		slog.ErrorContext(ctx, "approvals: find requester failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if _, err := s.store.ChannelByID(ctx, req.ChannelID); errors.Is(err, store.ErrNotFound) {
		writeApprovalChannelNotFound(w)
		return
	} else if err != nil {
		logStoreErr(ctx, "approvals: find channel failed", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// An approval renders in its channel, so raising one needs membership. A
	// non-member gets the unknown-channel answer.
	if member, err := s.callerIsMember(r, req.ChannelID); err != nil {
		slog.ErrorContext(ctx, "approvals: check membership failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	} else if !member {
		writeApprovalChannelNotFound(w)
		return
	}

	quorum := req.Quorum
	if quorum == 0 {
		quorum = 1
	}
	created, err := s.approvals.Create(ctx, store.ApprovalParams{
		RequesterID: req.RequesterID,
		ChannelID:   req.ChannelID,
		Title:       req.Title,
		Body:        req.Body,
		Payload:     req.Payload,
		Options:     req.Options,
		Deadline:    req.Deadline.Time(),
		Quorum:      quorum,
		Escalation:  req.EscalationTarget,
		Origin:      requestPostingOrigin(r),
	})
	if errors.Is(err, approvals.ErrInvalid) {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if errors.Is(err, store.ErrChannelArchived) {
		// Nothing was written and nobody was told (issue #1296).
		writeError(w, http.StatusConflict, errChannelArchived.Code, errChannelArchived.Message)
		return
	}
	if room := (*store.TemporaryRoomError)(nil); errors.As(err, &room) {
		// Nobody decides approvals in a temporary room (issue #3234).
		writeTemporaryRoomError(w, room)
		return
	}
	if errors.Is(err, store.ErrNotChannelMember) {
		writeApprovalChannelNotFound(w)
		return
	}
	if errors.Is(err, store.ErrChannelAnnouncementOnly) {
		writeError(w, http.StatusForbidden, errChannelAnnouncementOnly.Code, errChannelAnnouncementOnly.Message)
		return
	}
	if s.writeAgentActRefusal(w, r, err, req.RequesterID, schema.CapabilityApprovalsRequest, req.ChannelID) {
		// Refused in the approval's own transaction (issue #3148): agents
		// are refused this route, so only a requester named under
		// --auth=off reaches it.
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "approvals: create failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusCreated, schema.CreateApprovalResponseV1{Approval: created.ToSchema()})
}

// handleListOpenApprovals serves GET /v1/approvals: the approvals still open
// for decisions (pending or escalated) — the parity base for
// `conch approvals list` (issue #16). With an authenticated caller it lists
// only approvals in channels the caller is a member of (issue #92); with no
// caller, every open approval as before.
func (s *Server) handleListOpenApprovals(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	open, err := s.store.ListOpenApprovals(ctx)
	var readOnly []int64
	if err != nil {
		slog.ErrorContext(ctx, "approvals: list open failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if caller, ok := callerFrom(ctx); ok {
		channels, err := s.store.ListChannelsForPrincipal(ctx, caller.ID)
		if err != nil {
			slog.ErrorContext(ctx, "approvals: list caller channels failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		mine := make(map[int64]bool, len(channels))
		for _, c := range channels {
			mine[c.ID] = true
		}
		visible := open[:0:0]
		for _, a := range open {
			if mine[a.ChannelID] {
				visible = append(visible, a)
			}
		}
		open = visible
		// Approvals the caller may see but not decide are marked, so a
		// client can show them read-only (issue #450).
		deciding, err := s.store.DecidingChannels(ctx, caller.ID)
		if err != nil {
			slog.ErrorContext(ctx, "approvals: list deciding channels failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		for _, a := range open {
			if !deciding[a.ChannelID] {
				readOnly = append(readOnly, a.ID)
			}
		}
	}
	list := make([]schema.ApprovalV1, len(open))
	for i, a := range open {
		list[i] = a.ToSchema()
	}
	writeJSON(w, http.StatusOK, schema.ListApprovalsResponseV1{Approvals: list, ReadOnly: readOnly})
}

// handleGetApproval serves GET /v1/approvals/{id}: one approval in any state,
// with its resolution once terminal — the REST equivalent of MCP's
// check_decision (issue #65). With an authenticated caller (issue #92) the
// caller must be a member of the approval's channel; an approval elsewhere
// gets the unknown-id answer, so approval ids cannot be probed. With no caller
// (AuthOff) any approval is readable, as the open list is.
func (s *Server) handleGetApproval(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	approvalID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || approvalID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "approval id must be a positive integer")
		return
	}
	approval, err := s.store.ApprovalByID(ctx, approvalID)
	if errors.Is(err, store.ErrNotFound) {
		writeApprovalNotFound(w)
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "approvals: find approval failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if member, err := s.callerIsMember(r, approval.ChannelID); err != nil {
		slog.ErrorContext(ctx, "approvals: check membership failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	} else if !member {
		writeApprovalNotFound(w)
		return
	}

	resp := schema.GetApprovalResponseV1{Approval: approval.ToSchema()}
	if approval.State.IsTerminal() {
		resolution, err := s.store.ResolutionByApprovalID(ctx, approvalID)
		if err != nil {
			slog.ErrorContext(ctx, "approvals: read resolution failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		resp.Resolution = &resolution
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleCastDecision serves POST /v1/approvals/{id}/decisions: a human
// principal casts a decision with its required reason. Decisions are cast
// only by humans (approval-object.md §3); an agent principal is refused.
//
// With an authenticated caller (issue #92) the decider is the caller — a
// principal_id naming anyone else is refused — and the caller must be a member
// of the approval's channel; an approval elsewhere looks like one that does
// not exist. The audit actor is therefore the authenticated principal. With
// no caller (AuthOff) the body is trusted as before.
func (s *Server) handleCastDecision(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	approvalID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || approvalID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "approval id must be a positive integer")
		return
	}
	var req schema.CastDecisionRequestV1
	if err := decodeJSONBody(w, r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds the maximum size")
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	// Bind before validation: Validate rejects a zero principal_id, but an
	// authenticated caller may omit it.
	if !s.bindCallerID(w, r, &req.PrincipalID, "principal_mismatch", "principal_id does not match the authenticated principal") {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	principal, err := s.store.PrincipalByID(ctx, req.PrincipalID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "principal_not_found", "principal not found")
		return
	}
	if err != nil {
		slog.ErrorContext(ctx, "approvals: find principal failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if principal.Kind != store.PrincipalHuman {
		writeError(w, http.StatusForbidden, "human_required", "decisions are cast by human principals only")
		return
	}

	// With a caller, the decider must be a member of the approval's channel.
	// An unknown approval and one in a channel the caller is not in get the
	// same answer, so approval ids cannot be probed.
	if caller, ok := callerFrom(ctx); ok {
		target, err := s.store.ApprovalByID(ctx, approvalID)
		if errors.Is(err, store.ErrNotFound) {
			writeApprovalNotFound(w)
			return
		}
		if err != nil {
			slog.ErrorContext(ctx, "approvals: find approval failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		if member, err := s.callerIsMember(r, target.ChannelID); err != nil {
			slog.ErrorContext(ctx, "approvals: check membership failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		} else if !member {
			writeApprovalNotFound(w)
			return
		}
		// A member must also hold the right to decide this channel's
		// approvals (issue #450): someone who joined through an invite can
		// see an approval but not decide it. The refusal is audited.
		if can, err := s.store.CanDecideApprovals(ctx, target.ChannelID, req.PrincipalID); err != nil {
			slog.ErrorContext(ctx, "approvals: check decide right failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		} else if !can {
			s.denyForbidden(w, r, caller, schema.ErrorCodeDecisionNotPermitted, "you may see this approval but not decide it; an operator can grant you the right")
			return
		}
	}

	// With a caller the store checks membership and the right again in the
	// transaction that writes the decision, and counts toward quorum only
	// the decisions of members who hold the right now (issue #453): the check
	// above answers early, this one cannot be raced by a revoke.
	if s.beforeDecide != nil {
		s.beforeDecide()
	}
	decide := s.approvals.Decide
	caller, authed := callerFrom(ctx)
	if authed {
		decide = s.approvals.DecideAsMember
		// The deciding transaction checks the credential's provenance (issue
		// #2287) and, for a kept sign-in, the recent-auth proof every decision
		// needs (issue #2855).
		credID, ok := credentialIDFrom(ctx)
		if !ok {
			writeUnauthenticated(w)
			return
		}
		ctx = store.WithDecidingCredential(ctx, credID, s.now)
	}
	decision, resolution, err := decide(ctx, approvalID, req.PrincipalID, req.OptionID, req.Reason)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeApprovalNotFound(w)
		return
	case errors.Is(err, store.ErrNoDecideRight):
		s.denyForbidden(w, r, caller, schema.ErrorCodeDecisionNotPermitted, "you may see this approval but not decide it; an operator can grant you the right")
		return
	case errors.Is(err, store.ErrDecisionNeedsPermission):
		s.denyForbidden(w, r, caller, schema.ErrorCodeDecisionNotPermitted, "this approval gates an action you may not take yourself; only someone who holds its permission can decide it")
		return
	case errors.Is(err, store.ErrReauthRequired):
		s.denyRecentAuth(w, r, caller)
		return
	case errors.Is(err, store.ErrSelfDecision):
		s.denyForbidden(w, r, caller, schema.ErrorCodeDecisionNotPermitted, "you requested this approval, so someone else must decide it")
		return
	case errors.Is(err, store.ErrActAsDecision):
		s.denyForbidden(w, r, caller, schema.ErrorCodeDecisionNotPermitted, "this sign-in was made for you by someone who could not approve this action; sign in yourself to decide it")
		return
	case errors.Is(err, store.ErrCredentialNotFound), errors.Is(err, store.ErrCredentialInvalid):
		// The deciding credential is not the decider's, read by id in the
		// deciding transaction (the gated path's provenance check refuses
		// the same case), or it was revoked or expired since the request
		// began (issue #3426): the request's authentication does not stand.
		writeUnauthenticated(w)
		return
	case errors.Is(err, store.ErrTerminalApproval):
		writeError(w, http.StatusConflict, "approval_terminal", "approval is already resolved or expired")
		return
	case errors.Is(err, store.ErrUnknownOption):
		writeError(w, http.StatusBadRequest, "unknown_option", "option is not among the approval's options")
		return
	case errors.Is(err, store.ErrDuplicateDecision):
		writeError(w, http.StatusConflict, "duplicate_decision", "principal already decided this approval")
		return
	case err != nil:
		slog.ErrorContext(ctx, "approvals: cast decision failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}

	// The decision is committed. Reading the state back for the response
	// does not depend on the caller still being there: on the request
	// context a hang-up here was logged as a store failure (issue #158).
	after, err := s.store.ApprovalByID(context.WithoutCancel(ctx), approvalID)
	if err != nil {
		slog.ErrorContext(ctx, "approvals: read state after decision failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	writeJSON(w, http.StatusOK, schema.CastDecisionResponseV1{
		Decision:   decision,
		State:      after.State,
		Resolution: resolution,
	})
}
