package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Agent sponsors (Permissions V2 B5d, issue #3148; ADR-010 amendment of
// 2026-12-19, item 1). The rules live in the store (store/sponsors.go); this
// file is the owner's reassignment route and what follows a sponsor's loss
// once the store has committed it. Nothing here reads, logs or audits a
// token.

// denyAgentSponsor is the access_denied reason of an agent refused the
// sponsor route: an agent never reads or sets a sponsor (amendment item 5,
// "Every route this amendment adds for sponsors ... is agent: refused").
const denyAgentSponsor = "agents_no_sponsor"

// refuseAgentsSponsor is the sponsor route's agent policy.
var refuseAgentsSponsor = agentsRefused(denyAgentSponsor, "agents cannot read or set a sponsor")

// sponsorNotEligibleMessage is the one message of a 409 sponsor_not_eligible,
// whichever rule failed, so the answer says no more than "not this one"
// (schema.ErrorCodeSponsorNotEligible).
const sponsorNotEligibleMessage = "that principal may not sponsor this agent: a sponsor is an enabled operator or owner of this server who is a person"

// handlePutAgentSponsor serves PUT /v1/principals/{id}/sponsor (owner only,
// recent authentication; issue #3148 rule 5): an owner moves agent {id} to
// the eligible principal the body names. The store reads the caller's owner
// mark again inside the write, so an owner demoted since the route guard is
// refused. Under --auth off there is no caller and the system acts, as on
// the other owner routes. The answer is PutAgentSponsorResponseV1.
func (s *Server) handlePutAgentSponsor(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "principal")
	if !ok {
		return
	}
	var req schema.PutAgentSponsorRequestV1
	if !decodeInviteBody(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	caller, authed := callerFrom(ctx)
	var actorID int64
	if authed {
		actorID = caller.ID
	}
	adm, err := s.store.SetAgentSponsor(ctx, auditActor(ctx), actorID, id, req.SponsorID)
	switch {
	case errors.Is(err, store.ErrNotOwner):
		s.denyForbidden(w, r, caller, "forbidden", "owner required")
		return
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case errors.Is(err, store.ErrNotAnAgent):
		writeError(w, http.StatusBadRequest, "invalid_request", "only an agent has a sponsor")
		return
	case errors.Is(err, store.ErrSponsorNotEligible):
		writeError(w, http.StatusConflict, schema.ErrorCodeSponsorNotEligible, sponsorNotEligibleMessage)
		return
	case err != nil:
		slog.ErrorContext(ctx, "principals: set sponsor failed", "principal", id, "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.PutAgentSponsorResponseV1{Principal: adm})
}

// sponsorsForCaller returns rows as the caller of r may read them: an agent,
// or a request the admin door dispatched for one, reads no sponsor (issue
// #3148; amendment item 5: no agent reads or sets a sponsor), so sponsor_id
// is cleared from every row, as the door's listing already leaves out
// external_ref. Anyone else reads the rows unchanged.
func (s *Server) sponsorsForCaller(r *http.Request, rows ...schema.PrincipalAdminV1) []schema.PrincipalAdminV1 {
	caller, authed := callerFrom(r.Context())
	if _, dispatched := dispatchedHere(r); !dispatched && (!authed || caller.Kind != store.PrincipalAgent) {
		return rows
	}
	for i := range rows {
		rows[i].SponsorID = nil
	}
	return rows
}

// agentsPaused is the store's OnAgentsPaused function: the agents a
// committed sponsor loss paused (disabled) are dropped as any disabled
// principal is, sockets closed and voice left (principalDisabled), and the
// directory told. It runs after the commit, never inside a transaction.
func (s *Server) agentsPaused(ids []int64) {
	ctx := context.Background()
	for _, id := range ids {
		s.principalDisabled(ctx, id)
		s.directoryPrincipalChanged(ctx, id, nil)
	}
}
