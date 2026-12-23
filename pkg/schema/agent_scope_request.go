package schema

import (
	"errors"
	"fmt"
)

// Agent scope re-approval (Permissions V2 B5g, issue #3151; ADR-010
// amendment of 2026-12-19, item 4; docs/design/permissions-v2/03-design.md
// §5.0 "Scope re-approval", §5.3 item 3 and §3.9, invariant I9). A manifest
// write that widens an agent's manifest (an added capability or channel
// permission, a rate limit removed or loosened, anything the server cannot
// classify) does not apply when anyone but an owner or the host writes it.
// It is held, and the write raises a gated approval in the server's
// agent-scope approval channel (AgentSettingsV1): the PUT answers 202 with
// the request in PutAgentManifestResponseV1.ScopeRequest. A holder of
// manage_members who is neither a requester nor the agent's sponsor decides
// it (an owner may, whoever they are), and after an approved decision the
// requester or a holder of manage_members applies it once, from the stored
// row (POST /v1/agents/scope-requests/{id}/apply). A narrowing write applies
// at once.
//
// These are additive REST bodies with no schema-name field, versioned by the
// V1 type suffix, like the member link request shapes. The approval wire
// shapes don't change.

// Error codes of agent scope requests (HTTP 409 unless said). An apply that
// cannot run is answered with the admin door's codes where they mean the
// same thing for a one-shot apply: approval_not_approved and
// approval_already_run.
const (
	// ErrorCodeAgentScopeRequestsOff: a widening manifest write that would be
	// held, on a server that names no agent-scope approval channel. Nothing
	// was written and no request was raised. An owner's widening, and a
	// narrowing write by anyone, still apply.
	ErrorCodeAgentScopeRequestsOff = "agent_scope_requests_off"
	// ErrorCodeAgentScopeRequestStale: the request was voided and nothing
	// applies. Its void_reason says why: the manifest or the sponsor changed
	// since it was raised, the agent was paused, or what it adds is above
	// the sponsor's ceiling now. The writer writes the manifest again. The
	// answer to a held write whose base changed while it was being raised is
	// this code too.
	ErrorCodeAgentScopeRequestStale = "agent_scope_request_stale"
	// ErrorCodeAgentScopeRequestNotFound (HTTP 404): no request the caller
	// may see has this id. A request the caller may not see is answered the
	// same, so ids are not probed.
	ErrorCodeAgentScopeRequestNotFound = "agent_scope_request_not_found"
)

// Audit actions of agent scope requests. None carries a credential, a token
// or a code.
const (
	// AuditActionAgentScopeRequested: actor the requester (the writer),
	// subject the approval, detail the request's id, its agent, its sponsor
	// and the elements it adds.
	AuditActionAgentScopeRequested = "agent_scope_requested"
	// AuditActionAgentScopeApplied: a widening was applied. Subject the
	// agent. For a held write, actor the principal who applied it and
	// detail the request, its approval and its approver. For an owner's own
	// widening, which applies directly (decision D-B5-3 (a)), actor the
	// owner and detail direct=owner. The host's widening applies directly
	// too (D-B5-3 (c)) and writes no such row: its manifest_created or
	// manifest_replaced row is the record.
	AuditActionAgentScopeApplied = "agent_scope_applied"
	// AuditActionAgentScopeVoided: an open request was voided and will never
	// apply. Subject the agent, detail the request and the reason
	// (AgentScopeVoidReason).
	AuditActionAgentScopeVoided = "agent_scope_voided"
	// AuditActionAgentScopeChannelSet: actor the writer of the agent
	// settings, subject "server", detail the channel before and after (none
	// for no channel).
	AuditActionAgentScopeChannelSet = "agent_scope_channel_set"
)

// AgentScopeRequestState is where a request is. The vocabulary is closed and
// client-tolerant: a client shows a value it does not know by its value.
type AgentScopeRequestState string

const (
	// AgentScopeRequestPending: the approval awaits a decision (pending or
	// escalated).
	AgentScopeRequestPending AgentScopeRequestState = "pending"
	// AgentScopeRequestApproved: approved and not applied yet; the requester
	// or a holder of manage_members may apply it.
	AgentScopeRequestApproved AgentScopeRequestState = "approved"
	// AgentScopeRequestRefused: the approval resolved with any outcome but
	// approved. Nothing applies.
	AgentScopeRequestRefused AgentScopeRequestState = "refused"
	// AgentScopeRequestExpired: the approval expired undecided. Nothing
	// applies.
	AgentScopeRequestExpired AgentScopeRequestState = "expired"
	// AgentScopeRequestApplied: the stored manifest was written; AppliedAt
	// says when.
	AgentScopeRequestApplied AgentScopeRequestState = "applied"
	// AgentScopeRequestVoided: the request will never apply; VoidReason
	// says why.
	AgentScopeRequestVoided AgentScopeRequestState = "voided"
)

// Valid reports whether s is a recognized request state.
func (s AgentScopeRequestState) Valid() bool {
	switch s {
	case AgentScopeRequestPending, AgentScopeRequestApproved, AgentScopeRequestRefused,
		AgentScopeRequestExpired, AgentScopeRequestApplied, AgentScopeRequestVoided:
		return true
	default:
		return false
	}
}

// AgentScopeVoidReason is why a request was voided. Closed and
// client-tolerant.
type AgentScopeVoidReason string

const (
	// AgentScopeVoidStale: the agent's manifest changed after the request
	// was raised (another write applied, a narrowing one included), so the
	// request no longer describes a change of what is stored.
	AgentScopeVoidStale AgentScopeVoidReason = "stale"
	// AgentScopeVoidSponsorChanged: the agent was moved to another sponsor
	// after the request was raised.
	AgentScopeVoidSponsorChanged AgentScopeVoidReason = "sponsor_changed"
	// AgentScopeVoidPaused: the agent was paused or disabled.
	AgentScopeVoidPaused AgentScopeVoidReason = "paused"
	// AgentScopeVoidOverCeiling: at apply, an element the request adds is
	// above the sponsor's ceiling now, or the sponsor may not sponsor now.
	AgentScopeVoidOverCeiling AgentScopeVoidReason = "over_ceiling"
)

// Valid reports whether r is a recognized void reason.
func (r AgentScopeVoidReason) Valid() bool {
	switch r {
	case AgentScopeVoidStale, AgentScopeVoidSponsorChanged, AgentScopeVoidPaused, AgentScopeVoidOverCeiling:
		return true
	default:
		return false
	}
}

// AgentScopeRequestV1 is one held widening (GET /v1/agents/scope-requests,
// PutAgentManifestResponseV1.ScopeRequest, and the apply's answer). Manifest
// is the proposed manifest exactly as the writer sent it and the server
// stored it; the apply writes it and nothing else. ChannelID is the
// agent-scope approval channel the approval was raised in. RequestedBy is the
// human who wrote the change; SponsorID the agent's sponsor when it was
// raised. Neither may decide it unless an owner, nor may anyone deciding with
// a credential either of them issued.
type AgentScopeRequestV1 struct {
	ID              int64                     `json:"id"`
	ApprovalID      int64                     `json:"approval_id"`
	AgentID         int64                     `json:"agent_id"`
	AgentName       string                    `json:"agent_name"`
	RequestedBy     int64                     `json:"requested_by"`
	RequestedByName string                    `json:"requested_by_name"`
	SponsorID       int64                     `json:"sponsor_id"`
	ChannelID       int64                     `json:"channel_id"`
	Manifest        PutAgentManifestRequestV1 `json:"manifest"`
	State           AgentScopeRequestState    `json:"state"`
	CreatedAt       Timestamp                 `json:"created_at"`
	AppliedAt       *Timestamp                `json:"applied_at,omitempty"`
	VoidedAt        *Timestamp                `json:"voided_at,omitempty"`
	VoidReason      AgentScopeVoidReason      `json:"void_reason,omitempty"`
}

// Validate reports whether the request is well formed: positive ids, a
// valid manifest and state, and a void reason exactly when it is voided.
func (r AgentScopeRequestV1) Validate() error {
	if r.ID <= 0 || r.ApprovalID <= 0 || r.AgentID <= 0 || r.RequestedBy <= 0 || r.SponsorID <= 0 || r.ChannelID <= 0 {
		return errors.New("schema: agent scope request ids must be positive")
	}
	if err := r.Manifest.Validate(); err != nil {
		return fmt.Errorf("schema: agent scope request manifest: %w", err)
	}
	if !r.State.Valid() {
		return fmt.Errorf("schema: agent scope request state %q is not valid", r.State)
	}
	if (r.State == AgentScopeRequestVoided) != (r.VoidReason != "") {
		return errors.New("schema: an agent scope request has a void reason exactly when it is voided")
	}
	if r.VoidReason != "" && !r.VoidReason.Valid() {
		return fmt.Errorf("schema: agent scope request void reason %q is not valid", r.VoidReason)
	}
	return nil
}

// AgentScopeRequestListV1 is the answer to GET /v1/agents/scope-requests:
// the caller's own requests, or every request for a holder of
// manage_members, newest first. RequestsOn says whether the server names an
// agent-scope approval channel now.
type AgentScopeRequestListV1 struct {
	Requests   []AgentScopeRequestV1 `json:"requests"`
	RequestsOn bool                  `json:"requests_on"`
}

// AgentSettingsV1 is the answer to GET and PUT /v1/agents/settings.
// ScopeRequestChannelID names the agent-scope approval channel, where
// widening manifest writes raise their requests; absent when none is named,
// and then such writes are refused (ErrorCodeAgentScopeRequestsOff).
type AgentSettingsV1 struct {
	ScopeRequestChannelID *int64 `json:"scope_request_channel_id,omitempty"`
}

// PutAgentSettingsRequestV1 is the body of PUT /v1/agents/settings, an
// owner's or a human change_server_settings holder's. ScopeRequestChannelID
// is required: a channel id names the channel, 0 names none. Naming one is
// refused (409 decider_lacks_manage_members) while a member who may decide
// approvals there lacks manage_members.
type PutAgentSettingsRequestV1 struct {
	ScopeRequestChannelID *int64 `json:"scope_request_channel_id,omitempty"`
}

// Validate reports whether the request names a channel id or 0.
func (r PutAgentSettingsRequestV1) Validate() error {
	if r.ScopeRequestChannelID == nil {
		return errors.New("schema: scope_request_channel_id is required (0 names no channel)")
	}
	if *r.ScopeRequestChannelID < 0 {
		return fmt.Errorf("schema: scope_request_channel_id must be a channel id or 0, got %d", *r.ScopeRequestChannelID)
	}
	return nil
}
