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
// the other owner routes. A move from one sponsor to another ends every
// credential and hook the agent had (issue #3416). The answer is
// PutAgentSponsorResponseV1, whose live_credentials is then 0: the agent needs
// a new credential.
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
	adm, revoked, err := s.store.SetAgentSponsorRevoking(ctx, auditActor(ctx), actorID, id, req.SponsorID)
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
	// The move ended every credential the agent had (issue #3416): their
	// sockets close at once, as for any revoke, before the ceiling's drop
	// below could close them with another reason.
	for _, credID := range revoked {
		s.credentialRevoked(ctx, credID)
	}
	// The new sponsor's ceiling may suspend a read grant: its live
	// subscriptions close now, as every other narrowing trigger's do. The
	// loop above has closed the sockets of every credential the move ended;
	// what is left for this one is a socket whose credential was ended
	// before the move by another process (a conchd command on the host),
	// which this server would else notice only at its next re-check.
	s.agentCeilingMoved(ctx, id)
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

// denyAgentDisabled is the access_denied reason of a write refused in its
// transaction because the agent was disabled after the gate let it through
// (store.ErrAgentDisabled). A sponsor's loss pauses its agents by disabling
// them, so this is the reason a write racing that pause is told.
const denyAgentDisabled = "agent_disabled"

// agentActRefusal answers a write the store refused inside its own
// transaction because the agent may not act now (store.ErrAgentMayNotAct,
// agentMayActTx; issue #3148 and its security review, S1). The refusal is
// audited as access_denied under subject (reason=sponsor_ceiling, or
// agent_disabled) and answered as the gate answers: 403 forbidden, nothing
// stored. It returns nil for any other error, which the caller maps as
// before.
func (s *Server) agentActRefusal(ctx context.Context, err error, principalID int64, subject string, capability schema.Capability, channelID int64) *schema.Error {
	if !errors.Is(err, store.ErrAgentMayNotAct) {
		return nil
	}
	reason := schema.AccessDeniedReasonSponsorCeiling
	if errors.Is(err, store.ErrAgentDisabled) {
		reason = denyAgentDisabled
	}
	if subject == "" {
		subject = "<unmatched>"
	}
	s.auditAgentDenial(ctx, principalID, subject, capability, channelID, reason)
	return errForbidden
}

// writeAgentActRefusal is agentActRefusal for a REST handler: it writes the
// 403 and reports true when err was that refusal. The subject is the route
// pattern.
func (s *Server) writeAgentActRefusal(w http.ResponseWriter, r *http.Request, err error, principalID int64, capability schema.Capability, channelID int64) bool {
	serr := s.agentActRefusal(r.Context(), err, principalID, routeSubject(r), capability, channelID)
	if serr == nil {
		return false
	}
	writeError(w, http.StatusForbidden, serr.Code, serr.Message)
	return true
}
