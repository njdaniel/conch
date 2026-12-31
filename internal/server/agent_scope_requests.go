package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Agent scope re-approval on the REST API (Permissions V2 B5g, issue #3151;
// ADR-010 amendment of 2026-12-19, item 4). A manifest write that widens an
// agent's manifest, by anyone but an owner or the host, is held: the PUT
// answers 202 with the request, raised as a gated approval in the server's
// agent-scope approval channel, and notified as any approval is. A holder of
// manage_members who is neither a requester nor the agent's sponsor decides
// it (an owner may, whoever they are), and the requester or a holder of
// manage_members then applies it once. The store
// (store/agent_scope_requests.go) holds every rule; these handlers map its
// answers to statuses and codes.
//
// There is no MCP tool: writing a manifest is a person's act, and parity
// holds through REST (and the CLI, a client of it). Every route here is
// agent: refused and break_glass: refused, and none is in the admin door's
// catalog. Nothing here logs, audits or echoes a credential or token.

// denyAgentScope is the access_denied reason of an agent refused these
// routes (amendment item 5: every route it adds for agent-scope settings
// and scope requests is agent: refused).
const denyAgentScope = "agents_no_scope_requests"

// refuseAgentsScope is the agent policy of the agent-scope routes.
var refuseAgentsScope = agentsRefused(denyAgentScope, "agents cannot read or change agent scope requests or settings")

// agentScopeApprovalTTL is how long a scope request's approval waits for a
// decision before it escalates; it expires after as long again. The design
// names no deadline; three days, as for member link requests, is the choice
// made here.
const agentScopeApprovalTTL = 72 * time.Hour

func writeAgentScopeRequestsOff(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, schema.ErrorCodeAgentScopeRequestsOff,
		"widening an agent's manifest needs an approval, and this server names no agent-scope approval channel; nothing was written")
}

func writeAgentScopeRequestStale(w http.ResponseWriter, reason schema.AgentScopeVoidReason) {
	writeError(w, http.StatusConflict, schema.ErrorCodeAgentScopeRequestStale,
		"the request was voided ("+string(reason)+"): nothing was applied; write the manifest again")
}

// agentScopeVoiceNote is the card's one line about voice, there when a voice
// grant is among what the agent would gain (issue #3247).
const agentScopeVoiceNote = "Voice: with voice_listen the agent hears and sees everything in the channel's voice, cameras and screen shares too, and may keep it. " +
	"With voice_talk it speaks there and can show a camera and a screen share. On a lobby, both also cover the temporary rooms started from it."

// composeAgentScopeApproval writes a scope request's approval title and body
// from what the request's transaction read (store.AgentScopeRequestFacts).
// Every line is the server's; names, which people chose, are quoted, so none
// can add a line. Each added element is listed, so a decider sees what the
// agent would gain, and the card never carries a credential or token.
func composeAgentScopeApproval(at time.Time) func(store.AgentScopeRequestFacts) (string, string) {
	return func(f store.AgentScopeRequestFacts) (string, string) {
		title := fmt.Sprintf("Widen agent %q's access", f.AgentName)
		var sb strings.Builder
		fmt.Fprintf(&sb, "Requested by %q (#%d) at %s", f.WriterName, f.WriterID, at.UTC().Format(time.RFC3339))
		if f.ViaIssuerName != "" {
			fmt.Fprintf(&sb, ", with a credential %q issued", f.ViaIssuerName)
		}
		sb.WriteString(".\n")
		fmt.Fprintf(&sb, "Agent:   %q (#%d)", f.AgentName, f.AgentID)
		if f.First {
			sb.WriteString(", its first manifest")
		}
		sb.WriteString(".\n")
		fmt.Fprintf(&sb, "Sponsor: %q (#%d).\n", f.SponsorName, f.SponsorID)
		if slices.ContainsFunc(f.Added, store.ScopeElement.Voice) {
			// Before the list, which a notification may cut short.
			sb.WriteString(agentScopeVoiceNote + "\n")
		}
		sb.WriteString("It would gain:\n")
		for _, e := range f.Added {
			fmt.Fprintf(&sb, "  - %s\n", e.Text)
		}
		fmt.Fprintf(&sb, "Neither the requester nor the sponsor may decide this unless an owner. If approved, it is applied once, "+
			"from this request, and only while the agent's manifest and sponsor are unchanged and within the sponsor's ceiling.")
		return title, sb.String()
	}
}

// holdManifestWrite raises the request of a held write (the store answered
// ErrAgentScopeRequestNeeded) and answers 202 with it. The request's
// transaction runs every rule of the write again; a write that is no longer
// held, or whose base moved meanwhile, is answered stale and the writer
// writes again.
func (s *Server) holdManifestWrite(w http.ResponseWriter, r *http.Request, caller store.Principal, agentID int64, req schema.PutAgentManifestRequestV1) {
	ctx := r.Context()
	channel, on, err := s.store.AgentScopeChannel(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "scope requests: read channel failed", "error", err)
		writeInternalError(w)
		return
	}
	if !on {
		writeAgentScopeRequestsOff(w)
		return
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	created, err := s.approvals.Create(ctx, store.ApprovalParams{
		RequesterID: caller.ID,
		ChannelID:   channel,
		// Placeholders: the store composes both under the write lock, from
		// what it reads there (composeAgentScopeApproval).
		Title: "Agent scope request",
		Body:  "Agent scope request",
		Options: []schema.Option{
			{ID: store.AgentScopeApproveOption, Label: "Approve the access", Kind: schema.OptionKindApprove},
			{ID: store.AgentScopeRefuseOption, Label: "Refuse", Kind: schema.OptionKindReject},
		},
		Deadline: now.Add(agentScopeApprovalTTL),
		Quorum:   1,
		Origin:   store.PostingAuthenticated,
		AgentScopeRequest: &store.AgentScopeRequestParams{
			AgentID: agentID,
			Request: req,
			Compose: composeAgentScopeApproval(now),
		},
	})
	switch {
	case errors.Is(err, store.ErrAgentScopeChannelChanged):
		writeAgentScopeRequestsOff(w)
		return
	case errors.Is(err, store.ErrAgentScopeRequestNotNeeded):
		writeAgentScopeRequestStale(w, schema.AgentScopeVoidStale)
		return
	case errors.Is(err, store.ErrChannelArchived):
		writeError(w, http.StatusConflict, errChannelArchived.Code, "the agent-scope approval channel is archived")
		return
	case errors.Is(err, approvals.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request", "the scope request is not valid")
		return
	case s.writeManifestRefusal(w, r, caller, err):
		return
	}
	out, err := s.store.AgentScopeRequestByApproval(ctx, created.ID)
	if err != nil {
		slog.ErrorContext(ctx, "scope requests: read back failed", "approval", created.ID, "error", err)
		writeInternalError(w)
		return
	}
	slog.InfoContext(ctx, "scope requests: requested", "principal", caller.ID, "agent", agentID, "request", out.ID, "approval", created.ID)
	current, err := s.store.AgentManifestByPrincipal(ctx, agentID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		// A first manifest: the agent has none, which grants nothing.
		current = schema.AgentManifestV1{
			Schema: schema.AgentManifestSchemaV1, PrincipalID: agentID, DisplayName: req.DisplayName, Tier: req.Tier,
			CreatedAt: out.CreatedAt, UpdatedAt: out.CreatedAt,
		}
	case err != nil:
		slog.ErrorContext(ctx, "scope requests: read manifest failed", "principal", agentID, "error", err)
		writeInternalError(w)
		return
	}
	suspended, ok := s.manifestSuspendedFor(w, r, agentID)
	if !ok {
		return
	}
	writeJSON(w, http.StatusAccepted, schema.PutAgentManifestResponseV1{Manifest: current, Suspended: suspended, ScopeRequest: &out})
}

// handleGetAgentSettings serves GET /v1/agents/settings (manage_members):
// which channel held writes are raised in.
func (s *Server) handleGetAgentSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, err := s.store.AgentSettings(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "agent settings: read failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// handlePutAgentSettings serves PUT /v1/agents/settings
// (change_server_settings, recent authentication): names the agent-scope
// approval channel, or none. The store asks the permission and the
// writer's humanity again under the write lock.
func (s *Server) handlePutAgentSettings(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	caller, _ := callerFrom(ctx)
	var req schema.PutAgentSettingsRequestV1
	if !decodeBoundedBody(w, r, &req, 4<<10) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	st, err := s.store.PutAgentSettings(ctx, auditActor(ctx), req)
	if s.refuseLostPermission(w, r, caller, err) {
		return
	}
	var refused *store.JoinSettingsError
	var lacking *store.DeciderLacksManageMembersError
	var denied *store.PermissionError
	var room *store.TemporaryRoomError
	switch {
	case errors.As(err, &room):
		// A temporary room is no approval channel (issue #3234).
		s.refuseRoom(w, r, room)
	case errors.As(err, &lacking):
		// The #2307 check: whoever decides a scope request decides what an
		// agent may do, so each decider there must hold manage_members.
		names := make([]string, len(lacking.Principals))
		for i, p := range lacking.Principals {
			names[i] = p.Name
		}
		writeError(w, http.StatusConflict, "decider_lacks_manage_members",
			"the agent-scope approval channel has deciders who do not hold manage_members: "+strings.Join(names, ", ")+"; remove their can_decide there or grant them the permission")
	case errors.As(err, &refused) && errors.Is(err, store.ErrJoinPolicyConflict):
		writeError(w, http.StatusConflict, schema.ErrorCodeJoinPolicyConflict, refused.Reason)
	case errors.As(err, &refused):
		writeError(w, http.StatusBadRequest, "invalid_request", refused.Reason)
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
	case errors.Is(err, store.ErrManifestActorNotHuman):
		writeError(w, http.StatusForbidden, "forbidden", "only a person names the agent-scope approval channel")
	case err != nil:
		slog.ErrorContext(ctx, "agent settings: write failed", "error", err)
		writeInternalError(w)
	default:
		writeJSON(w, http.StatusOK, st)
	}
}

// handleListAgentScopeRequests serves GET /v1/agents/scope-requests: the
// caller's own requests, or every request for a holder of manage_members,
// newest first.
func (s *Server) handleListAgentScopeRequests(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var requester int64
	if caller, authed := callerFrom(ctx); authed {
		everyone, ok := s.canOrFail(w, r, caller, schema.PermManageMembers)
		if !ok {
			return
		}
		if !everyone {
			requester = caller.ID
		}
	}
	list, err := s.store.ListAgentScopeRequests(ctx, requester)
	if err != nil {
		slog.ErrorContext(ctx, "scope requests: list failed", "error", err)
		writeInternalError(w)
		return
	}
	_, on, err := s.store.AgentScopeChannel(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "scope requests: read channel failed", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, schema.AgentScopeRequestListV1{Requests: list, RequestsOn: on})
}

// handleApplyAgentScopeRequest serves POST
// /v1/agents/scope-requests/{id}/apply: the requester or a holder of
// manage_members applies an approved request, once. What is written is the
// stored request, never the body (there is none). The answer is the request
// as it now is.
func (s *Server) handleApplyAgentScopeRequest(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := pathID(w, r, "id", "scope request")
	if !ok {
		return
	}
	caller, authed := callerFrom(ctx)
	var callerID int64
	if authed {
		callerID = caller.ID
	}
	res, err := s.store.ApplyAgentScopeRequest(ctx, auditActor(ctx), callerID, id)
	var voided *store.AgentScopeRequestVoidedError
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, schema.ErrorCodeAgentScopeRequestNotFound, "scope request not found")
	case errors.Is(err, store.ErrApprovalNotApproved):
		writeError(w, http.StatusConflict, schema.ErrorCodeApprovalNotApproved, "the request is not approved: nothing is applied")
	case errors.Is(err, store.ErrApprovalAlreadyRun):
		writeError(w, http.StatusConflict, schema.ErrorCodeApprovalAlreadyRun, "this request was already applied")
	case errors.As(err, &voided):
		writeAgentScopeRequestStale(w, voided.Reason)
	case errors.Is(err, store.ErrAgentScopeAuthorityLost):
		s.denyForbidden(w, r, caller, "forbidden", "the approval no longer stands: write the manifest again")
	case err != nil:
		// The write's own refusals (a bot's policy, a channel gone), and
		// anything else as a 500, logged.
		s.writeManifestRefusal(w, r, caller, err)
	default:
		slog.InfoContext(ctx, "scope requests: applied", "principal", callerID, "request", id, "agent", res.Request.AgentID)
		s.afterManifestWrite(ctx, res.Request.AgentID, res.Manifest, res.Revoked)
		writeJSON(w, http.StatusOK, res.Request)
	}
}
