package server

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// manifestPrincipalID parses the {id} path value, writing a 400 and returning
// false when it is not a positive integer.
func manifestPrincipalID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "principal id must be a positive integer")
		return 0, false
	}
	return id, true
}

func (s *Server) handlePutManifest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := manifestPrincipalID(w, r)
	if !ok {
		return
	}
	var req schema.PutAgentManifestRequestV1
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
		writeError(w, http.StatusBadRequest, "invalid_manifest", err.Error())
		return
	}
	// Without manage_channels a manifest grants only channels the caller is
	// in (ADR-014 design §7.3), and an id that is no channel gets the answer
	// a channel it is not in gets, so channel ids cannot be enumerated (the
	// security review of #1015).
	if caller, authed := callerFrom(ctx); authed && len(req.Channels) > 0 {
		sight, err := s.channelSightFor(ctx, caller)
		if err != nil {
			slog.ErrorContext(ctx, "manifests: read channel sight failed", "principal", caller.ID, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return
		}
		for _, g := range req.Channels {
			if !sight.sees(g.ChannelID) {
				s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied,
					"a manifest granting a channel you are not in needs the manage_channels permission",
					refusedPermission(caller, schema.PermManageChannels))
				return
			}
		}
	}

	manifest, created, revoked, err := s.store.PutAgentManifestRevoking(ctx, auditActor(ctx), id, req)
	caller, _ := callerFrom(ctx)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	var noChannel *store.ChannelNotFoundError
	var lacking *store.DeciderLacksManageMembersError
	var botPolicy *store.BotManifestPolicyError
	var exceeds *store.DelegationExceedsSponsorError
	switch {
	case errors.Is(err, store.ErrManifestWidenNotPermitted):
		// Only an owner, the agent's sponsor or the host widens (issue
		// #3150; ADR-010 amendment item 3). Refused before the ceiling is
		// read, so this says nothing of what the sponsor holds.
		s.denyForbiddenFor(w, r, caller, "forbidden",
			"only an owner or the agent's sponsor may widen its manifest; you may narrow it", "")
		return
	case errors.As(err, &exceeds):
		// Said only to an owner, the sponsor or the host, who may widen:
		// the element as the writer gave it, and no reason.
		writeError(w, http.StatusConflict, schema.ErrorCodeDelegationExceedsSponsor,
			"the agent's sponsor may not delegate "+exceeds.Element()+"; nothing was written")
		return
	case errors.As(err, &botPolicy):
		// A profiled bot's manifest is held to the server bot rules
		// (issue #2925, server-chatbots.md §2.1), so it cannot loosen
		// what its profile was written against.
		writeError(w, http.StatusBadRequest, schema.ErrorCodeBotManifestPolicy, "a server bot's manifest breaks the server bot rules: "+botPolicy.Reason)
		return
	case errors.Is(err, store.ErrPrincipalNotFound):
		writeError(w, http.StatusNotFound, "principal_not_found", "principal not found")
		return
	case errors.Is(err, store.ErrPrincipalNotAgent):
		writeError(w, http.StatusConflict, "principal_not_agent", "principal is not an agent")
		return
	case errors.As(err, &noChannel):
		writeError(w, http.StatusBadRequest, "channel_not_found", "channel "+strconv.FormatInt(noChannel.ChannelID, 10)+" not found")
		return
	case errors.As(err, &lacking):
		// G06: the names are people's own, shown to the person writing the
		// manifest, who is an operator or the host.
		names := make([]string, len(lacking.Principals))
		for i, p := range lacking.Principals {
			names[i] = p.Name
		}
		writeError(w, http.StatusConflict, "decider_lacks_manage_members",
			"the approval channel has deciders who do not hold manage_members: "+strings.Join(names, ", ")+"; remove their can_decide there or grant them the permission")
		return
	case errors.Is(err, store.ErrNotOwner):
		// Granting an agent permissions is an owner's act (issue #1326).
		writeError(w, http.StatusForbidden, "forbidden", "owner required: only an owner grants an agent permissions")
		return
	case errors.Is(err, store.ErrManifestActorNotHuman):
		writeError(w, http.StatusForbidden, "forbidden", "only a person writes an agent's manifest")
		return
	case errors.Is(err, store.ErrAdminChannelNotGranted):
		writeError(w, http.StatusBadRequest, "invalid_manifest", "the admin approval channel must be one of the manifest's channels, granted read")
		return
	case err != nil:
		slog.ErrorContext(ctx, "manifests: put failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	// A WebSocket subscription was authorized against the manifest as it was
	// when the socket opened; close the ones the new manifest no longer
	// permits, or a revoked read grant would keep streaming (issue #79).
	s.dropAgentSubscriptionsRevokedBy(ctx, id, manifest)
	// A widened grant revoked the credentials that stood on someone else's
	// authority (issue #2286): their sockets close at once, as for any revoke.
	for _, credID := range revoked {
		s.credentialRevoked(ctx, credID)
	}
	// The sponsor's ceiling may have dropped a grant the write kept, or a
	// read grant it suspends: close those sockets too (issue #3150).
	if m, reason, err := s.agentManifest(ctx, id); err == nil && reason == "" {
		s.dropAgentSubscriptionsRevokedBy(ctx, id, m)
	}
	suspended, ok := s.manifestSuspendedFor(w, r, id)
	if !ok {
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, schema.PutAgentManifestResponseV1{Manifest: manifest, Suspended: suspended})
}

// manifestSuspendedFor is the suspended list of a manifest answer (issue
// #3150; GetAgentManifestResponseV1.Suspended): the grants of agentID that
// its sponsor's ceiling suspends now, for an owner or the agent's own
// sponsor (and the host, with authentication off), and nil for any other
// reader, the agent itself included: a reason is a fact about the sponsor.
// A store failure writes a 500 and reports false.
func (s *Server) manifestSuspendedFor(w http.ResponseWriter, r *http.Request, agentID int64) ([]schema.SuspendedGrantV1, bool) {
	ctx := r.Context()
	if caller, authed := callerFrom(ctx); authed && !caller.IsOwner() {
		if caller.Kind != store.PrincipalHuman {
			return nil, true
		}
		sponsor, err := s.store.IsAgentSponsor(ctx, agentID, caller.ID)
		if err != nil {
			slog.ErrorContext(ctx, "manifests: read sponsor failed", "principal", agentID, "error", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
			return nil, false
		}
		if !sponsor {
			return nil, true
		}
	}
	suspended, err := s.store.AgentSuspendedGrants(ctx, agentID)
	if err != nil {
		slog.ErrorContext(ctx, "manifests: read suspended grants failed", "principal", agentID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return nil, false
	}
	return suspended, true
}

func (s *Server) handleGetManifest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := manifestPrincipalID(w, r)
	if !ok {
		return
	}
	// Operators and the agent the manifest belongs to only. Checked before any
	// lookup so a forbidden caller cannot probe which manifests exist.
	// Someone else's needs manage_members (ADR-014 design §7.2).
	if caller, authed := callerFrom(ctx); authed && caller.ID != id {
		allowed, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
		if !ok {
			return
		}
		if !allowed {
			s.denyForbiddenFor(w, r, caller, "forbidden", "operator role or the manifest's own agent required",
				refusedPermission(caller, schema.PermManageMembers))
			return
		}
	}
	manifest, err := s.store.AgentManifestByPrincipal(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "manifest_not_found", "manifest not found")
		return
	}
	if err != nil {
		// Includes a stored row that fails validation: never served (fail closed).
		slog.ErrorContext(ctx, "manifests: read failed", "principal", id, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	suspended, ok := s.manifestSuspendedFor(w, r, id)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, schema.GetAgentManifestResponseV1{Manifest: manifest, Suspended: suspended})
}
