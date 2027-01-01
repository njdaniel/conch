package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Agent authorization (issue #79, ADR-000 D10, docs/design/agent-manifest.md).
//
// An agent may act only where two independent gates both allow it:
//
//  1. Channel membership (issue #90) — the visibility boundary for every
//     principal. An agent that is not a member of a channel is told the
//     channel (or approval) does not exist, exactly as for an unknown one.
//  2. Its capability manifest (issue #77) — a further restriction on agents.
//     The manifest must grant the capability, and grant the needed permission
//     in that channel. A member refused by its manifest gets "forbidden".
//
// Everything here fails closed: no manifest, an invalid stored manifest, a
// tool with no capability mapping, or a store error all deny. Every denial is
// audited (actor, capability, target, reason) and none of it ever touches
// credential material.
//
// This is the only place the policy lives. The MCP tools reach channels and
// approvals only through agentScope, and the REST/WebSocket handlers call
// agentManifestCheck for agent callers, so no path acts for an agent
// principal without passing through it.

// Denial reasons recorded in the audit log.
const (
	denyUnmappedTool      = "unmapped_tool"
	denyNoManifest        = "no_manifest"
	denyInvalidManifest   = "invalid_manifest"
	denyCapability        = "capability_not_granted"
	denyNotMember         = "not_a_member"
	denyChannelPermission = "channel_permission_not_granted"
	// denyAudienceGrant is a scoped post without the grant for that kind of
	// audience: post_net, whisper or whisper_agent (issue #117). It is its own
	// reason so the audit log tells "may not post here" from "may post here,
	// but not to that audience".
	denyAudienceGrant = "audience_not_granted"
	// denyNetMonitorOnly and denyNetNotOn are an agent's scoped post refused
	// by the net's roster rather than by its manifest (issue #149): it only
	// monitors the net, or it is not on it. "Not on it" also covers a net
	// that is archived or does not exist: the store does not tell these
	// apart, on purpose, and neither does the audit row, which carries no
	// net id (an agent walking net ids must not fill the log with numbers of
	// its choosing).
	denyNetMonitorOnly    = "net_monitor_only"
	denyNetNotOn          = "net_not_on"
	denyAgentOnHumanRoute = "agents_use_mcp"
	denyAgentVoice        = "agents_no_voice"
	// The reasons agents_no_channel_create (issue #981), agents_no_directory
	// and agents_no_leave (issue #982) were the refusals of channel creation,
	// the channel directory and leaving, before an agent could hold the
	// member-like grants of issue #3152. Audit rows written before then still
	// carry them; an agent without the grant is now refused
	// capability_not_granted.
)

var (
	errForbidden       = &schema.Error{Code: "forbidden", Message: "the agent's manifest does not permit this"}
	errChannelNotFound = &schema.Error{Code: "channel_not_found", Message: "channel not found"}
	errApprovalMissing = &schema.Error{Code: "approval_not_found", Message: "approval not found"}
	errInternal        = &schema.Error{Code: "internal_error", Message: "internal server error"}
	// errChannelArchived is the answer of every write the store's archived
	// guard refuses (issue #844). It is said only after the caller's
	// standing in the channel is known: to anyone else the channel is
	// errChannelNotFound.
	errChannelArchived = &schema.Error{Code: schema.ErrorCodeChannelArchived, Message: "the channel is archived: restore it to post, react, upload, join, call, or start an approval, a run or an intervention in it"}
	errUnauthenticated = &schema.Error{Code: "unauthenticated", Message: "the credential is no longer valid"}
)

// auditAgentDenial records one denied agent action. A failure to write the
// audit row is logged; the action stays denied either way.
func (s *Server) auditAgentDenial(ctx context.Context, principalID int64, subject string, capability schema.Capability, channelID int64, reason string) {
	target := "none"
	if channelID > 0 {
		target = fmt.Sprintf("channel:%d", channelID)
	}
	named := string(capability)
	if named == "" {
		named = "n/a"
	}
	detail := fmt.Sprintf("capability=%s target=%s reason=%s", named, target, reason)
	// Under preview of an agent (issue #3252) the refusal is the
	// administrator's read, not the agent's act: the actor is the
	// administrator and the agent is named in the detail, as denyForbiddenFor
	// does for a person's preview.
	if pv, ok := previewFrom(ctx); ok {
		principalID = pv.Actor.ID
		detail += fmt.Sprintf(" preview_as=%d", pv.Target.ID)
	}
	// The caller may already be gone; the denial must still be recorded.
	actx := context.WithoutCancel(ctx)
	// Repeated identical denials from one principal are thinned out; the
	// first of each kind is written at once (issue #80, denialCoalescer).
	write, count := s.denials.admit(principalID, subject+"|"+detail, s.now())
	if !write {
		return
	}
	detail = denialDetail(detail, count)
	if _, err := s.store.AppendAuditEvent(actx, fmt.Sprintf("principal:%d", principalID), "access_denied", subject, detail); err != nil {
		slog.ErrorContext(actx, "authz: audit access_denied failed", "principal", principalID, "error", err)
	}
}

// agentManifest loads the agent's manifest for an act of the agent. It
// returns a denial reason when the agent's sponsor is not eligible now
// (sponsor_ceiling, issue #3148: read with the manifest, whatever it grants
// and whether or not the sponsor's loss paused the agent), when there is no
// manifest, or when the stored one is invalid; and an error only for a store
// failure (which callers must also treat as a denial).
//
// The manifest it returns is the one the agent may use now: every grant its
// sponsor's ceiling suspends is removed (issue #3150), so a gate that asks
// it refuses a suspended grant as one the manifest lacks.
func (s *Server) agentManifest(ctx context.Context, principalID int64) (schema.AgentManifestV1, string, error) {
	m, _, reason, err := s.agentManifestCeiling(ctx, principalID)
	return m, reason, err
}

// agentManifestCeiling is agentManifest that also returns the grants the
// ceiling suspends now, read in the same snapshot, so a gate can audit the
// refusal of one as sponsor_ceiling (ceilingReason).
func (s *Server) agentManifestCeiling(ctx context.Context, principalID int64) (schema.AgentManifestV1, []schema.SuspendedGrantV1, string, error) {
	m, suspended, sponsorOK, err := s.store.AgentManifestForActCeiling(ctx, principalID)
	if s.afterAgentGate != nil && err == nil && sponsorOK {
		s.afterAgentGate(principalID)
	}
	switch {
	case err == nil && !sponsorOK:
		return schema.AgentManifestV1{}, nil, schema.AccessDeniedReasonSponsorCeiling, nil
	case err == nil:
		return m, suspended, "", nil
	case errors.Is(err, store.ErrNotFound):
		return schema.AgentManifestV1{}, nil, denyNoManifest, nil
	case errors.Is(err, store.ErrInvalidManifest):
		return schema.AgentManifestV1{}, nil, denyInvalidManifest, nil
	default:
		return schema.AgentManifestV1{}, nil, "", err
	}
}

// ceilingReason is the access_denied reason of a channel grant the gate
// refused: sponsor_ceiling when the stored manifest grants permission in
// channelID and the ceiling suspends it (issue #3150), else fallback.
func ceilingReason(suspended []schema.SuspendedGrantV1, channelID int64, permission schema.ChannelPermission, fallback string) string {
	for _, g := range suspended {
		if g.ChannelID == channelID && g.ChannelPermission == permission {
			return schema.AccessDeniedReasonSponsorCeiling
		}
	}
	return fallback
}

// agentManifestCheck is the manifest gate alone: does the agent's manifest
// grant capability, and permission in channel channelID? Denials are audited
// under subject. A store failure is reported as an error and is not an allow.
// The channel is required: a caller with no channel to name is refused rather
// than checked on capability alone.
//
// It also returns the manifest it decided on, so the caller can spend the rate
// limit from the same read (issue #80). Every caller does: a check that is not
// followed by spendAgentBudget is a way round the agent's limit.
func (s *Server) agentManifestCheck(ctx context.Context, principalID int64, subject string, capability schema.Capability, channelID int64, permission schema.ChannelPermission) (schema.AgentManifestV1, bool, error) {
	m, suspended, reason, err := s.agentManifestCeiling(ctx, principalID)
	if err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	switch {
	case reason != "":
	case !m.Allows(capability):
		reason = denyCapability
	case channelID <= 0 || !m.AllowsChannel(channelID, permission):
		reason = denyChannelPermission
		if isAudiencePermission(permission) {
			reason = denyAudienceGrant
		}
		reason = ceilingReason(suspended, channelID, permission, reason)
	}
	if reason != "" {
		s.auditAgentDenial(ctx, principalID, subject, capability, channelID, reason)
		return schema.AgentManifestV1{}, false, nil
	}
	return m, true, nil
}

// agentSelfCheck is the manifest gate for a call about the agent's own
// session: does the manifest grant capability? It checks the capability and
// nothing else. No channel is involved, so it must not be mistaken for a
// weaker agentManifestCheck: that one refuses a call that names no channel, on
// purpose, and still does (issue #265, decision D9).
//
// Because it asks so little, it may be called only for calls that act on the
// caller's own session and reach nothing of anyone else's; that is pinned by
// TestAgentSelfCheckCallers, which fails if any function but the named ones
// calls it. Denials are audited under subject like agentManifestCheck's, and a
// store failure is an error, not an allow. It returns the manifest it decided
// on, and its caller must go on to spend the capability's budget with
// spendAgentBudget, as every other check's caller does.
func (s *Server) agentSelfCheck(ctx context.Context, principalID int64, subject string, capability schema.Capability) (schema.AgentManifestV1, bool, error) {
	m, reason, err := s.agentManifest(ctx, principalID)
	if err != nil {
		return schema.AgentManifestV1{}, false, err
	}
	if reason == "" && !m.Allows(capability) {
		reason = denyCapability
	}
	if reason != "" {
		s.auditAgentDenial(ctx, principalID, subject, capability, 0, reason)
		return schema.AgentManifestV1{}, false, nil
	}
	return m, true, nil
}

// agentSelfAllowed applies agentSelfCheck and the rate limit to a REST request
// made with an agent's credential, for the session routes. It reports true for
// callers that are not agents. When it reports false it has written the
// response.
func (s *Server) agentSelfAllowed(w http.ResponseWriter, r *http.Request, capability schema.Capability) bool {
	caller, ok := callerFrom(r.Context())
	if !ok || caller.Kind != store.PrincipalAgent {
		return true
	}
	subject := r.Pattern
	if subject == "" {
		subject = "<unmatched>"
	}
	m, allowed, err := s.agentSelfCheck(r.Context(), caller.ID, subject, capability)
	if err != nil {
		slog.ErrorContext(r.Context(), "authz: load manifest failed", "principal", caller.ID, "error", err)
		writeError(w, http.StatusInternalServerError, errInternal.Code, errInternal.Message)
		return false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, errForbidden.Code, errForbidden.Message)
		return false
	}
	// Last, so only a call the gate allowed uses budget (issue #80).
	if limited := s.spendAgentBudget(r.Context(), caller.ID, subject, m, capability); limited != nil {
		writeRateLimited(w, limited)
		return false
	}
	return true
}

// agentMemberGrantAllowed is the manifest gate of a member-like route (issue
// #3152; ADR-010 amendment item 7): an agent caller's manifest, with what its
// sponsor's ceiling suspends removed, must grant capability, one of
// channels.create_owned, channels.join_public and directory.read. It asks
// no channel: each of those routes names its channel, or none, and the store
// decides the channel, the ceiling's row for it and the member's own rules
// again in the act's transaction (store/agent_member_grants.go), so this
// gate is never the only check. A refusal is 403 forbidden, audited with
// capability_not_granted, or sponsor_ceiling when the stored manifest grants
// the capability and the ceiling suspends it. Last, the capability's
// rate-limit budget is spent (issue #80). It reports true for a caller that
// is not an agent, or is one the admin door dispatched (that call is the
// door's, decided by the agent's admin grant; ownAgentCall), and when it
// reports false it has written the response.
func (s *Server) agentMemberGrantAllowed(w http.ResponseWriter, r *http.Request, capability schema.Capability) bool {
	caller, ok := ownAgentCall(r)
	if !ok {
		return true
	}
	ctx := r.Context()
	subject := routeSubject(r)
	m, suspended, reason, err := s.agentManifestCeiling(ctx, caller.ID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: load manifest failed", "principal", caller.ID, "error", err)
		writeError(w, http.StatusInternalServerError, errInternal.Code, errInternal.Message)
		return false
	}
	if reason == "" && !m.Allows(capability) {
		reason = denyCapability
		if slices.ContainsFunc(suspended, func(g schema.SuspendedGrantV1) bool { return g.Capability == capability }) {
			reason = schema.AccessDeniedReasonSponsorCeiling
		}
	}
	if reason != "" {
		s.auditAgentDenial(ctx, caller.ID, subject, capability, 0, reason)
		writeError(w, http.StatusForbidden, errForbidden.Code, errForbidden.Message)
		return false
	}
	if limited := s.spendAgentBudget(ctx, caller.ID, subject, m, capability); limited != nil {
		writeRateLimited(w, limited)
		return false
	}
	return true
}

// agentLeaveAllowed is the manifest gate of a leave. An agent in the temporary
// room it names needs only a manifest to act by: it holds a place there, so
// neither a grant nor a spent rate limit keeps it in. For every other channel,
// one that does not exist and a room it is not in included, the gate is
// channels.join_public's, whose answer does not depend on the channel. The
// store decides again in the leave's transaction (agentMayLeaveTx). When it
// reports false it has written the response.
func (s *Server) agentLeaveAllowed(w http.ResponseWriter, r *http.Request) bool {
	caller, ok := ownAgentCall(r)
	if !ok {
		return true
	}
	ctx := r.Context()
	inRoom := false
	channel, err := s.store.ChannelByName(ctx, r.PathValue("channel"))
	if err == nil && channel.Temporary {
		inRoom, err = s.store.IsChannelMember(ctx, channel.ID, caller.ID)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		logStoreErr(ctx, "channels: find the room an agent leaves failed", err)
		writeInternalError(w)
		return false
	}
	if !inRoom {
		return s.agentMemberGrantAllowed(w, r, schema.CapabilityChannelsJoinPublic)
	}
	_, reason, err := s.agentManifest(ctx, caller.ID)
	if err != nil {
		logStoreErr(ctx, "channels: load the manifest of an agent that leaves failed", err)
		writeInternalError(w)
		return false
	}
	if reason != "" {
		s.auditAgentDenial(ctx, caller.ID, routeSubject(r), "", channel.ID, reason)
		writeError(w, http.StatusForbidden, errForbidden.Code, errForbidden.Message)
		return false
	}
	return true
}

// ownAgentCall reports the caller when it is an agent calling on its own
// credential, not through the admin door (issue #3152): a dispatched call
// (dispatchedHere) is the door's, decided by the agent's admin grant, and a
// member-like route answers it as it did before there were member-like
// grants.
func ownAgentCall(r *http.Request) (store.Principal, bool) {
	caller, ok := callerFrom(r.Context())
	if !ok || caller.Kind != store.PrincipalAgent {
		return store.Principal{}, false
	}
	if _, dispatched := dispatchedHere(r); dispatched {
		return store.Principal{}, false
	}
	return caller, true
}

// writeAgentMemberGrantRefusal answers a member-like act the store refused
// for the agent's grant inside its own transaction (issue #3152):
// store.ErrAgentGrantMissing is 403 forbidden audited capability_not_granted,
// and store.ErrAgentMayNotAct (the sponsor, the agent's own disable, or the
// ceiling: ErrAgentOverCeiling) is writeAgentActRefusal's. It reports
// whether it wrote a response.
func (s *Server) writeAgentMemberGrantRefusal(w http.ResponseWriter, r *http.Request, err error, principalID int64, capability schema.Capability, channelID int64) bool {
	if errors.Is(err, store.ErrAgentGrantMissing) {
		s.auditAgentDenial(r.Context(), principalID, routeSubject(r), capability, channelID, denyCapability)
		writeError(w, http.StatusForbidden, errForbidden.Code, errForbidden.Message)
		return true
	}
	return s.writeAgentActRefusal(w, r, err, principalID, capability, channelID)
}

// isAudiencePermission reports whether permission grants an audience for a
// scoped post rather than access to the channel as a whole.
func isAudiencePermission(permission schema.ChannelPermission) bool {
	switch permission {
	case schema.ChannelPermissionPostNet, schema.ChannelPermissionWhisper, schema.ChannelPermissionWhisperAgent:
		return true
	default:
		return false
	}
}

// agentScope authorizes one MCP tool call for one agent. It is created by the
// tool wrapper after the tool's capability has been checked, and it is the
// only way a tool reaches a channel or an approval: the lookups below return
// grantedChannel and grantedApproval values, and reading or writing content
// is a method on those, so a tool body never touches the store.
type agentScope struct {
	s          *Server
	identity   mcpIdentity
	subject    string // "mcp:<tool>", the audit subject
	tool       string
	capability schema.Capability
	manifest   schema.AgentManifestV1
	// suspended is what the ceiling suspended when manifest was read (issue
	// #3150): a refusal of one of these is audited sponsor_ceiling.
	suspended []schema.SuspendedGrantV1
	// spent says this call has already used its rate-limit budget. A scope is
	// one tool call, and await_decision looks the approval up on every poll;
	// the call is one use, not one per poll.
	spent            bool
	hasInlineUploads bool
	// bot is true when the agent is a profiled bot, enabled, on a tool its
	// disposition (botToolDispositions) opens; the tool then serves it as a
	// bot (bound writes, cancel-only interventions).
	bot bool
}

// newAgentScope checks the capability gate for tool: the tool must be mapped
// to a capability and the agent's manifest must grant it. It returns a
// *schema.Error to hand back to the caller when the call is refused.
func (s *Server) newAgentScope(ctx context.Context, identity mcpIdentity, tool string) (*agentScope, *schema.Error) {
	a := &agentScope{s: s, identity: identity, subject: "mcp:" + tool, tool: tool}
	capability, ok := schema.MCPToolCapability(tool)
	if !ok {
		// A tool registered without a capability mapping has no access.
		s.auditAgentDenial(ctx, identity.principalID, a.subject, "", 0, denyUnmappedTool)
		return nil, errForbidden
	}
	a.capability = capability
	if serr := a.botGate(ctx); serr != nil {
		return nil, serr
	}
	if serr := a.loadManifest(ctx); serr != nil {
		return nil, serr
	}
	return a, nil
}

// botGate applies the disposition table to a profiled bot on an MCP tool
// (issue #2926, server-chatbots.md §2.2(1)): a disabled bot is refused every
// tool with bot_disabled, a tool its row refuses answers bot_route, each
// audited; a tool its row opens marks the scope a bot's. A store failure
// refuses (fail closed).
func (a *agentScope) botGate(ctx context.Context) *schema.Error {
	bot, err := a.s.store.BotStatus(ctx, a.identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: read bot status failed", "principal", a.identity.principalID, "error", err)
		return errInternal
	}
	a.bot = false
	var refusal *schema.Error
	switch {
	case !bot.Profiled:
		return nil
	case !bot.Enabled:
		refusal = errBotDisabled
	case botToolDispositions[a.tool] == botRefuse:
		refusal = errBotRoute
	default:
		a.bot = true
		return nil
	}
	a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, 0, refusal.Code)
	return refusal
}

// loadManifest reads the agent's manifest afresh and applies the capability
// gate to it.
func (a *agentScope) loadManifest(ctx context.Context) *schema.Error {
	m, suspended, reason, err := a.s.agentManifestCeiling(ctx, a.identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: load manifest failed", "principal", a.identity.principalID, "error", err)
		return errInternal
	}
	if reason == "" && !m.Allows(a.capability) {
		reason = denyCapability
	}
	if reason != "" {
		a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, 0, reason)
		return errForbidden
	}
	a.manifest, a.suspended = m, suspended
	return nil
}

// refresh re-establishes everything a scope decided when it was created, for
// a tool that runs long enough for it to change (await_decision calls it on
// every poll): the credential or principal must still be usable, and the
// manifest, read again, must still grant the capability. Channel membership
// and the per-channel permission are re-checked by the next lookup.
func (a *agentScope) refresh(ctx context.Context) *schema.Error {
	live, err := a.s.mcpStillAuthenticated(ctx, a.identity)
	if err != nil {
		slog.ErrorContext(ctx, "authz: re-check credential failed", "principal", a.identity.principalID, "error", err)
		return errInternal
	}
	if !live {
		return errUnauthenticated
	}
	// A profile attached or disabled while the tool waits ends it too.
	if serr := a.botGate(ctx); serr != nil {
		return serr
	}
	return a.loadManifest(ctx)
}

// channel applies both remaining gates to one channel: membership first (a
// non-member learns nothing), then the manifest's per-channel permission.
func (a *agentScope) channel(ctx context.Context, channel store.Channel, permission schema.ChannelPermission, notFound *schema.Error) *schema.Error {
	member, err := a.s.store.IsChannelMember(ctx, channel.ID, a.identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: check membership failed", "principal", a.identity.principalID, "error", err)
		return errInternal
	}
	if !member {
		a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, channel.ID, denyNotMember)
		return notFound
	}
	if !a.manifest.AllowsChannel(channel.ID, permission) {
		a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, channel.ID,
			ceilingReason(a.suspended, channel.ID, permission, denyChannelPermission))
		return errForbidden
	}
	return a.spend(ctx)
}

// spend uses one of the call's budget once both gates have allowed it, so a
// refused call never costs anything (issue #80).
func (a *agentScope) spend(ctx context.Context) *schema.Error {
	if a.spent {
		return nil
	}
	if limited := a.s.spendAgentBudget(ctx, a.identity.principalID, a.subject, a.manifest, a.capability); limited != nil {
		return limited.schemaError()
	}
	a.spent = true
	return nil
}

// grantedChannel is a channel the agent has been authorized to use with one
// permission. It exists only as the result of a scope lookup.
type grantedChannel struct {
	scope   *agentScope
	channel store.Channel
	// audience is set only by channelForAudience: the audience the agent was
	// authorized to address. insertScopedMessage posts to exactly it.
	audience *schema.Audience
}

// insertMessage stores a message in the channel, authored by the agent. With
// uploads (issue #1798) the message brings its files with it: they are
// recorded and attached in the same transaction, and payload is nil.
func (g *grantedChannel) insertMessage(ctx context.Context, body string, payload *schema.Payload, uploads *pendingUploads) (store.Message, error) {
	var msg store.Message
	var err error
	if uploads != nil {
		msg, err = g.scope.s.store.InsertMessageWithUploads(ctx, g.channel.ID, g.scope.identity.principalID, body, uploads.forStore(ctx), store.PostingAuthenticated)
	} else {
		msg, err = g.scope.s.store.InsertMessageV1(ctx, g.channel.ID, g.scope.identity.principalID, body, payload, store.PostingAuthenticated)
	}
	if errors.Is(err, store.ErrNotChannelMember) {
		// Removed from the channel since the scope's lookup. The announcement
		// and upload guards both check membership in the insert transaction.
		return store.Message{}, errMembershipRefused
	}
	if errors.Is(err, store.ErrFileAttachment) {
		// A refusal of the post, not a failure of the store; the tools tell
		// the two apart by this error, without reaching into the store
		// themselves (issue #240).
		return store.Message{}, errAttachmentRefused
	}
	if errors.Is(err, store.ErrUploadQuota) {
		return store.Message{}, errUploadQuotaRefused
	}
	if errors.Is(err, store.ErrReservedPayload) {
		return store.Message{}, errReservedPayloadRefused
	}
	if errors.Is(err, store.ErrChannelAnnouncementOnly) {
		return store.Message{}, errAnnouncementRefused
	}
	if g.scope.s.agentActRefusal(ctx, err, g.scope.identity.principalID, g.scope.subject, schema.CapabilityMessagesPost, g.channel.ID) != nil {
		// Refused in the insert's own transaction (issue #3148).
		return store.Message{}, errAgentActRefused
	}
	if errors.Is(err, store.ErrChannelArchived) {
		// The store's archived guard (issue #844): said by the same tools
		// without reaching into the store themselves.
		return store.Message{}, errArchivedRefused
	}
	if err == nil {
		// A grant is only ever an agent's.
		g.scope.s.metrics.messagePosted(store.PrincipalAgent)
		g.scope.s.events.notifyReadState(g.channel.ID, g.scope.identity.principalID)
		g.scope.s.messageCommitted(g.channel.ID, msg.ID, g.scope.identity.principalID)
	}
	return msg, err
}

// attachRefusal decides whether the agent may attach the files payload names
// to a post in this channel: agentAttachRefusal, for the two ways of
// post_message that hold a grantedChannel (channel-wide and scoped). It
// returns nil for a payload that names no files.
func (g *grantedChannel) attachRefusal(ctx context.Context, payload *schema.Payload) *schema.Error {
	return g.scope.s.agentAttachRefusal(ctx, g.scope.identity.principalID, g.scope.subject, g.channel, payload)
}

// errArchivedRefused is the error insertMessage and createApproval give for a
// write to an archived channel (issues #844 and #1296). Nothing was stored.
var errArchivedRefused = errors.New("server: channel is archived")

// errRoomApprovalRefused is the error createApproval gives for a temporary
// room (issue #3234). Nothing was stored.
var errRoomApprovalRefused = errors.New("server: a temporary room is no approval channel")

// errReservedPayloadRefused is insertMessage's error for a payload schema only
// the server may author (issue #1345). Nothing was stored.
var errReservedPayloadRefused = errors.New("server: reserved payload schema")

// errAttachmentRefused is insertMessage's error for a post whose file
// attachment cannot be honoured: a file the agent names must be one it
// uploaded itself to this channel (which takes the grant of issue #1798) and
// has not yet attached. Nothing was stored.
var errAttachmentRefused = errors.New("server: file attachment refused")

// errUploadQuotaRefused is insertMessage's error for uploads that would pass
// the agent's total storage cap (#2323). Nothing was stored.
var errUploadQuotaRefused = errors.New("server: upload quota exceeded")

// errMembershipRefused is insertMessage's error for an agent that stopped
// being a member of the channel between the scope's lookup and the insert.
// Nothing was stored.
var errMembershipRefused = errors.New("server: no longer a channel member")

// listMessages reads one page of the channel's messages as the agent: the
// channel-wide ones, and the scoped ones it is a recipient of. The MCP tools
// speak the v2 envelope (issue #117), so they can be given a message with an
// audience; the visibility function decides which.
func (g *grantedChannel) listMessages(ctx context.Context, after int64, limit int) ([]store.Message, error) {
	return g.scope.s.store.ListVisibleMessages(ctx, g.channel.ID, g.scope.reader(), after, limit)
}

// insertScopedMessage stores a message for the audience this grant was
// authorized for, and returns it with the recipients resolved at post time,
// for fan-out. The author is the agent and the audience is the grant's: a tool
// body cannot post as another principal or widen the audience after the check.
// The refusals are computed by storeScopedPost, the same function the REST
// post uses.
//
// With uploads (issue #1798) the message brings its files with it, as in
// insertMessage.
func (g *grantedChannel) insertScopedMessage(ctx context.Context, body string, payload *schema.Payload, uploads *pendingUploads) (schema.MessageV2, []int64, *schema.Error) {
	if g.audience == nil {
		slog.ErrorContext(ctx, "authz: scoped insert on a grant without an audience")
		return schema.MessageV2{}, nil, errInternal
	}
	return g.scope.s.storeScopedPost(ctx, store.ScopedPost{
		ChannelID: g.channel.ID, AuthorID: g.scope.identity.principalID, Body: body, Payload: payload, Audience: *g.audience,
		Uploads: uploads.forStore(ctx), Origin: store.PostingAuthenticated,
	}, g.scope.subject)
}

// createApproval raises an approval in the channel on the agent's behalf. The
// requester and the channel come from the grant, never from req, so a tool
// body cannot raise an approval as another principal or in a channel it was
// not granted.
func (g *grantedChannel) createApproval(ctx context.Context, req schema.CreateApprovalRequestV1, deadline time.Time) (store.Approval, error) {
	quorum := req.Quorum
	if quorum == 0 {
		quorum = 1
	}
	a, err := g.scope.s.approvals.Create(ctx, store.ApprovalParams{
		RequesterID: g.scope.identity.principalID,
		ChannelID:   g.channel.ID,
		Title:       req.Title,
		Body:        req.Body,
		Payload:     req.Payload,
		Options:     req.Options,
		Deadline:    deadline,
		Quorum:      quorum,
		Escalation:  req.EscalationTarget,
		Origin:      store.PostingAuthenticated,
	})
	if errors.Is(err, store.ErrChannelArchived) {
		// The channel was archived (issue #1296): nothing was written and
		// nobody was told.
		return store.Approval{}, errArchivedRefused
	}
	if errors.Is(err, store.ErrTemporaryRoomNotAllowed) {
		return store.Approval{}, errRoomApprovalRefused
	}
	if errors.Is(err, store.ErrNotChannelMember) {
		return store.Approval{}, errMembershipRefused
	}
	if errors.Is(err, store.ErrChannelAnnouncementOnly) {
		return store.Approval{}, errAnnouncementRefused
	}
	if g.scope.s.agentActRefusal(ctx, err, g.scope.identity.principalID, g.scope.subject, schema.CapabilityApprovalsRequest, g.channel.ID) != nil {
		// Refused in the approval's own transaction (issue #3148).
		return store.Approval{}, errAgentActRefused
	}
	return a, err
}

// grantedApproval is an approval the agent has been authorized to observe.
type grantedApproval struct {
	scope    *agentScope
	approval store.Approval
}

// state returns the approval's state as of the lookup.
func (g *grantedApproval) state() schema.ApprovalState { return g.approval.State }

// resolution reads the approval's resolution event.
func (g *grantedApproval) resolution(ctx context.Context) (schema.ApprovalResolutionV1, error) {
	return g.scope.s.store.ResolutionByApprovalID(ctx, g.approval.ID)
}

// namedChannel resolves a tool's channel without exposing whether it exists.
// An inline upload keeps the file-specific denial audit on a missing name.
func (a *agentScope) namedChannel(ctx context.Context, name string) (store.Channel, *schema.Error) {
	channel, err := a.s.store.ChannelByName(ctx, name)
	if errors.Is(err, store.ErrNotFound) {
		if a.hasInlineUploads {
			a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, schema.CapabilityFilesUpload, 0, denyNotMember)
		}
		return store.Channel{}, errChannelNotFound
	}
	if err != nil {
		logStoreErr(ctx, "authz: find channel failed", err)
		return store.Channel{}, errInternal
	}
	return channel, nil
}

// channelByName resolves a channel the agent may use with permission. An
// unknown channel and a channel the agent is not a member of are the same
// answer.
func (a *agentScope) channelByName(ctx context.Context, name string, permission schema.ChannelPermission) (*grantedChannel, *schema.Error) {
	channel, serr := a.namedChannel(ctx, name)
	if serr != nil {
		return nil, serr
	}
	if serr := a.channel(ctx, channel, permission, errChannelNotFound); serr != nil {
		return nil, serr
	}
	return &grantedChannel{scope: a, channel: channel}, nil
}

// reader is the visibility reader for this agent: its authenticated identity,
// which is the only thing a scope is ever built from, on a protocol that can
// express an audience. MCP always authenticates, so there is always one.
func (a *agentScope) reader() store.Reader {
	return store.Reader{PrincipalID: a.identity.principalID, Scoped: true}
}

// channelForAudience resolves the channel named name for a post addressed to
// aud, which must already be normalized. The order matches the REST post: an
// unknown channel and one the agent is not a member of are the same answer;
// then the agent's manifest must grant that kind of audience there
// (authorizeScopedPost, the one policy function); the net itself is resolved
// later, with the agent's seat, by the store. The capability for the tool was
// checked when the scope was made.
func (a *agentScope) channelForAudience(ctx context.Context, name string, aud schema.Audience) (*grantedChannel, *schema.Error) {
	channel, serr := a.namedChannel(ctx, name)
	if serr != nil {
		return nil, serr
	}
	member, err := a.s.store.IsChannelMember(ctx, channel.ID, a.identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: check membership failed", "error", err)
		return nil, errInternal
	}
	if !member {
		a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, channel.ID, denyNotMember)
		return nil, errChannelNotFound
	}
	// An MCP identity is always an agent (authenticateMCP admits no other
	// kind), so the manifest rules always apply here; nothing a store row says
	// can turn them off.
	agent := store.Principal{ID: a.identity.principalID, Kind: store.PrincipalAgent}
	allowed, err := a.s.authorizeScopedPost(ctx, agent, a.subject, channel.ID, aud)
	var limited *rateLimitedError
	if errors.As(err, &limited) {
		return nil, limited.schemaError()
	}
	if err != nil {
		slog.ErrorContext(ctx, "authz: authorize scoped post failed", "error", err)
		return nil, errInternal
	}
	if !allowed {
		return nil, errForbidden
	}
	return &grantedChannel{scope: a, channel: channel, audience: &aud}, nil
}

// memberChannel resolves the channel named name for an agent that is a member
// of it, deciding nothing about its manifest: a reply's grant depends on its
// root's audience, which is not known yet. An unknown channel and one the
// agent is not a member of are the same answer.
func (a *agentScope) memberChannel(ctx context.Context, name string) (*replyChannel, *schema.Error) {
	channel, serr := a.namedChannel(ctx, name)
	if serr != nil {
		return nil, serr
	}
	member, err := a.s.store.IsChannelMember(ctx, channel.ID, a.identity.principalID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: check membership failed", "error", err)
		return nil, errInternal
	}
	if !member {
		a.s.auditAgentDenial(ctx, a.identity.principalID, a.subject, a.capability, channel.ID, denyNotMember)
		return nil, errChannelNotFound
	}
	return &replyChannel{scope: a, channel: channel}, nil
}

// replyChannel is a channel the agent is a member of and nothing more: its
// manifest has not been consulted. It is deliberately not a grantedChannel and
// exposes only the two operations a reply needs, so that no tool can read or
// post through a lookup that was never authorized. postReplyMCP decides the
// manifest from the root's audience, between replyRoot and insertReply.
type replyChannel struct {
	scope   *agentScope
	channel store.Channel
}

// replyRoot reads the root of a reply as the agent. An unseen, missing,
// other-channel or reply root is store.ErrThreadNotFound.
func (g *replyChannel) replyRoot(ctx context.Context, rootID int64) (store.Message, error) {
	return g.scope.s.store.ReplyRootMessage(ctx, g.channel.ID, g.scope.reader(), rootID)
}

// insertReply stores the agent's reply to rootID and returns it with the
// recipients resolved at post time. The author is the agent. With uploads
// (issue #1798) the reply brings its files with it, as in insertMessage.
func (g *replyChannel) insertReply(ctx context.Context, rootID int64, body string, payload *schema.Payload, uploads *pendingUploads) (store.Message, []int64, error) {
	return g.scope.s.store.InsertReplyMessage(ctx, store.ReplyPost{
		ChannelID: g.channel.ID, AuthorID: g.scope.identity.principalID, RootID: rootID, Body: body, Payload: payload,
		Uploads: uploads.forStore(ctx),
	}, g.scope.reader())
}

// channelByID is channelByName for a channel id.
func (a *agentScope) channelByID(ctx context.Context, id int64, permission schema.ChannelPermission) (*grantedChannel, *schema.Error) {
	channel, err := a.s.store.ChannelByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errChannelNotFound
	}
	if err != nil {
		logStoreErr(ctx, "authz: find channel failed", err)
		return nil, errInternal
	}
	if serr := a.channel(ctx, channel, permission, errChannelNotFound); serr != nil {
		return nil, serr
	}
	return &grantedChannel{scope: a, channel: channel}, nil
}

// approval resolves an approval the agent may observe: it must be a member of
// the approval's channel and its manifest must grant permission there. An
// unknown approval and one in a channel the agent is not in are the same
// answer. Being the requester grants nothing by itself: membership is the
// boundary, so an agent removed from a channel can no longer watch the
// approvals it raised there.
func (a *agentScope) approval(ctx context.Context, id int64, permission schema.ChannelPermission) (*grantedApproval, *schema.Error) {
	approval, err := a.s.store.ApprovalByID(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, errApprovalMissing
	}
	if err != nil {
		slog.ErrorContext(ctx, "authz: find approval failed", "error", err)
		return nil, errInternal
	}
	channel, err := a.s.store.ChannelByID(ctx, approval.ChannelID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: find approval channel failed", "error", err)
		return nil, errInternal
	}
	if serr := a.channel(ctx, channel, permission, errApprovalMissing); serr != nil {
		return nil, serr
	}
	return &grantedApproval{scope: a, approval: approval}, nil
}

// auditAgentNonMember records a membership refusal for a REST or WebSocket
// request made with an agent's credential, so that an agent probing channels
// it is not in leaves the same trace there as it does over MCP. It does
// nothing for other callers.
func (s *Server) auditAgentNonMember(r *http.Request, capability schema.Capability, channelID int64) {
	caller, ok := callerFrom(r.Context())
	if !ok || caller.Kind != store.PrincipalAgent {
		return
	}
	subject := r.Pattern
	if subject == "" {
		subject = "<unmatched>"
	}
	s.auditAgentDenial(r.Context(), caller.ID, subject, capability, channelID, denyNotMember)
}

// agentCallerAllowed applies the manifest gate to a REST or WebSocket request
// made with an agent's credential, after membership has already been checked.
// It reports true for callers that are not agents (and when there is no
// caller). When it reports false it has written the response.
func (s *Server) agentCallerAllowed(w http.ResponseWriter, r *http.Request, capability schema.Capability, channelID int64, permission schema.ChannelPermission) bool {
	caller, ok := callerFrom(r.Context())
	if !ok || caller.Kind != store.PrincipalAgent {
		return true
	}
	subject := r.Pattern
	if subject == "" {
		subject = "<unmatched>"
	}
	m, allowed, err := s.agentManifestCheck(r.Context(), caller.ID, subject, capability, channelID, permission)
	if err != nil {
		slog.ErrorContext(r.Context(), "authz: load manifest failed", "principal", caller.ID, "error", err)
		writeError(w, http.StatusInternalServerError, errInternal.Code, errInternal.Message)
		return false
	}
	if !allowed {
		writeError(w, http.StatusForbidden, errForbidden.Code, errForbidden.Message)
		return false
	}
	// Last, so only a call every gate allowed uses budget (issue #80).
	if limited := s.spendAgentBudget(r.Context(), caller.ID, subject, m, capability); limited != nil {
		writeRateLimited(w, limited)
		return false
	}
	return true
}

// authorizeScopedPost decides whether caller may post a message with audience
// aud, already normalized, in channelID. It is the one place the policy lives,
// so the MCP tools can reuse it (issue #117).
//
// Only agents are restricted: a human who is a member of the channel may post
// to a net they are on or whisper to channel members, and the store enforces
// those rules. An agent needs the matching grant in the channel: post_net for
// a net; whisper for a whisper; and, when any target other than the agent
// itself is an agent, whisper_agent as well. The channel permission "post"
// grants none of these, because the permissions are independent. Every
// refusal is audited once under subject, and a refusal never reaches the
// store. A store failure is an error and not an allow.
func (s *Server) authorizeScopedPost(ctx context.Context, caller store.Principal, subject string, channelID int64, aud schema.Audience) (bool, error) {
	if caller.Kind != store.PrincipalAgent {
		return true, nil
	}
	m, allowed, err := s.authorizeScopedPostGates(ctx, caller, subject, channelID, aud)
	if err != nil || !allowed {
		return false, err
	}
	// Once, and last: a post that any gate refused costs no budget, and the
	// manifest checks above are one post, not several uses (issue #80). The
	// rate limit is returned as the error, a *rateLimitedError, for callers to
	// answer 429.
	if limited := s.spendAgentBudget(ctx, caller.ID, subject, m, schema.CapabilityMessagesPost); limited != nil {
		return false, limited
	}
	return true, nil
}

// authorizeScopedPostGates is the manifest and roster part of
// authorizeScopedPost, for an agent caller. It returns the manifest it decided
// on.
func (s *Server) authorizeScopedPostGates(ctx context.Context, caller store.Principal, subject string, channelID int64, aud schema.Audience) (schema.AgentManifestV1, bool, error) {
	needed := schema.ChannelPermissionPostNet
	if aud.Kind == schema.AudienceKindPrincipals {
		needed = schema.ChannelPermissionWhisper
	}
	m, allowed, err := s.agentManifestCheck(ctx, caller.ID, subject, schema.CapabilityMessagesPost, channelID, needed)
	if err != nil || !allowed {
		return schema.AgentManifestV1{}, false, err
	}
	if aud.Kind != schema.AudienceKindPrincipals {
		return m, true, nil
	}
	for _, id := range aud.PrincipalIDs {
		if id == caller.ID {
			continue
		}
		// Only a current member of the channel can be a whisper target, and
		// the store refuses any other with one answer, invalid_audience. So a
		// target who is not a member is left to the store, whatever kind of
		// principal it is. Looking at its kind first would answer "forbidden"
		// for an agent and "invalid audience" for a human or an unknown id,
		// and so tell the caller which principal ids exist and which are
		// agents, for principals it shares no channel with.
		member, err := s.store.IsChannelMember(ctx, channelID, id)
		if err != nil {
			return schema.AgentManifestV1{}, false, err
		}
		if !member {
			continue
		}
		target, err := s.store.PrincipalByID(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return schema.AgentManifestV1{}, false, err
		}
		if target.Kind == store.PrincipalAgent {
			return s.agentManifestCheck(ctx, caller.ID, subject, schema.CapabilityMessagesPost, channelID, schema.ChannelPermissionWhisperAgent)
		}
	}
	return m, true, nil
}

// agentReadAllowed reports whether manifest m lets an agent read channelID.
func agentReadAllowed(m schema.AgentManifestV1, channelID int64) bool {
	return m.Allows(schema.CapabilityMessagesRead) && m.AllowsChannel(channelID, schema.ChannelPermissionRead)
}

// dropAgentSubscriptionsRevokedBy closes the agent's live WebSocket
// subscriptions on every channel that manifest m no longer lets it read. It is
// called after a manifest is written. If the agent's channels cannot be
// listed, every subscription it holds is closed instead (fail closed); a
// client that reconnects is checked against the new manifest.
func (s *Server) dropAgentSubscriptionsRevokedBy(ctx context.Context, agentID int64, m schema.AgentManifestV1) {
	channels, err := s.store.ListChannelsForPrincipal(context.WithoutCancel(ctx), agentID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: list agent channels failed; closing all its subscriptions", "principal", agentID, "error", err)
		s.hub.DropPrincipalAll(agentID)
		s.events.dropPrincipalAll(agentID)
		return
	}
	for _, c := range channels {
		if !agentReadAllowed(m, c.ID) {
			s.hub.DropPrincipal(c.ID, agentID)
			s.events.dropPrincipal(c.ID, agentID)
		}
	}
}

// ceilingMoved closes the subscriptions the ceiling no longer lets the agents
// of sponsorID read (issue #3150), after a committed change to that sponsor's
// memberships or role. With sponsorID 0 it checks every agent that has a
// sponsor row (store.SponsoredAgents), after a committed change to the
// permission cells (permissionsWritten), which can move every sponsor's
// ceiling. Each agent's manifest is read as at use: its suspended grants
// removed and the implicit grant of each channel it created added only while
// that is within the ceiling (issue #3152). It runs after the commit, never inside a
// transaction; a failure to list closes nothing and is logged, and the next
// event delivery re-checks (agentMayNoLongerRead).
func (s *Server) ceilingMoved(ctx context.Context, sponsorID int64) {
	ctx = context.WithoutCancel(ctx)
	agents, err := s.store.SponsoredAgents(ctx, sponsorID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: list sponsored agents failed", "sponsor", sponsorID, "error", err)
		return
	}
	for _, id := range agents {
		s.agentCeilingMoved(ctx, id)
	}
}

// agentCeilingMoved is ceilingMoved for one agent, after a committed change
// to that agent's own ceiling: its sponsor was moved (issue #3150). It
// closes the subscriptions its manifest, read as at use, no longer lets it
// read. An agent that may not act now, or whose manifest cannot be read,
// keeps no channel subscription (fail closed); a client that reconnects is
// checked again.
func (s *Server) agentCeilingMoved(ctx context.Context, agentID int64) {
	ctx = context.WithoutCancel(ctx)
	m, reason, err := s.agentManifest(ctx, agentID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: read agent manifest failed; closing its subscriptions", "principal", agentID, "error", err)
	}
	if err != nil || reason != "" {
		m = schema.AgentManifestV1{}
	}
	s.dropAgentSubscriptionsRevokedBy(ctx, agentID, m)
}

// ownedChannelCeilingMoved is agentCeilingMoved for the agent that created
// channelID, if one did (issue #3152), after a committed change to the
// channel that can move its implicit grant there: its visibility. A failure
// to read the creator closes nothing and is logged; the next event delivery
// re-checks (agentMayNoLongerRead).
func (s *Server) ownedChannelCeilingMoved(ctx context.Context, channelID int64) {
	ctx = context.WithoutCancel(ctx)
	agentID, found, err := s.store.ChannelCreatorAgent(ctx, channelID)
	if err != nil {
		slog.ErrorContext(ctx, "authz: read the agent that created a channel failed", "channel", channelID, "error", err)
		return
	}
	if found {
		s.agentCeilingMoved(ctx, agentID)
	}
}

// agentMayNoLongerRead reports whether principalID is an agent whose manifest
// does not (or no longer) let it read channelID. It only chooses a WebSocket
// close reason, so any error answers false and nothing is audited.
func (s *Server) agentMayNoLongerRead(ctx context.Context, principalID, channelID int64) bool {
	p, err := s.store.PrincipalByID(ctx, principalID)
	if err != nil || p.Kind != store.PrincipalAgent {
		return false
	}
	m, reason, err := s.agentManifest(ctx, principalID)
	if err != nil {
		return false
	}
	return reason != "" || !agentReadAllowed(m, channelID)
}

// membersOnly refuses a guest caller (issue #706, design §4.3): a guest reads
// and posts in the channels it was admitted to and does nothing else that
// members do. It gets 403 guest_not_allowed, audited as access_denied, before
// the handler looks at anything, whatever the page shows. Approvals are among
// these routes: a guest neither requests, reads nor decides one, so no
// approval object can reveal the channel's history before the guest's
// admission. With no caller (AuthOff) or anyone but an active guest the
// handler runs unchanged.
func (s *Server) membersOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if caller, ok := callerFrom(r.Context()); ok && caller.IsGuest() {
			s.denyForbidden(w, r, caller, schema.ErrorCodeGuestNotAllowed, "a guest cannot do this; it can read and post in the channels it was admitted to")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// logAgentsWithoutManifest says, once at startup, how many agent principals
// have no manifest. Upgrading is deny-by-default, so those agents can do
// nothing until an operator writes one.
func (s *Server) logAgentsWithoutManifest(ctx context.Context) {
	n, err := s.store.CountAgentsWithoutManifest(ctx)
	if err != nil {
		slog.ErrorContext(ctx, "authz: count agents without a manifest failed", "error", err)
		return
	}
	if n > 0 {
		slog.Warn("authz: agent principals without a manifest can do nothing until one is written with PUT /v1/principals/{id}/manifest", "agents", n)
	}
}

// postReplyMCP is postReply (messages.go) for an agent, with the same order of
// checks: channel membership (the unknown-channel answer); whether the agent
// can see the root, where unknown, other-channel, a reply and not-visible all
// give errThreadNotFound; only then the manifest, decided from the root's
// audience (a channel-wide root needs the post permission, a net or whisper
// root its own grant). The store judges the root's visibility again inside the
// insert transaction.
func (s *Server) postReplyMCP(ctx context.Context, scope *agentScope, channelName string, rootID int64, body string, payload *schema.Payload, attachments []mcpAttachmentInput) (schema.PostMessageResponseV2, *schema.Error) {
	authorID := scope.identity.principalID
	granted, serr := scope.memberChannel(ctx, channelName)
	if serr != nil {
		return schema.PostMessageResponseV2{}, serr
	}
	root, err := granted.replyRoot(ctx, rootID)
	if errors.Is(err, store.ErrThreadNotFound) {
		return schema.PostMessageResponseV2{}, errThreadNotFound
	}
	if err != nil {
		slog.ErrorContext(ctx, "mcp: find thread root failed", "error", err)
		return schema.PostMessageResponseV2{}, errInternal
	}
	// A removed root takes no new reply (moderation.md §10.1, Q3), as on the
	// REST route: refused before the manifest or a rate-limit charge.
	if root.Removed {
		return schema.PostMessageResponseV2{}, errThreadNotFound
	}
	if root.Audience == nil {
		if serr := scope.channel(ctx, granted.channel, schema.ChannelPermissionPost, errChannelNotFound); serr != nil {
			return schema.PostMessageResponseV2{}, serr
		}
	} else {
		agent := store.Principal{ID: authorID, Kind: store.PrincipalAgent}
		allowed, err := s.authorizeScopedPost(ctx, agent, scope.subject, granted.channel.ID, root.Audience.Normalize(authorID))
		var limited *rateLimitedError
		if errors.As(err, &limited) {
			return schema.PostMessageResponseV2{}, limited.schemaError()
		}
		if err != nil {
			slog.ErrorContext(ctx, "mcp: authorize reply failed", "error", err)
			return schema.PostMessageResponseV2{}, errInternal
		}
		if !allowed {
			return schema.PostMessageResponseV2{}, errForbidden
		}
	}
	uploads, serr := scope.prepareUploads(ctx, granted.channel, attachments)
	if serr != nil {
		return schema.PostMessageResponseV2{}, serr
	}
	defer uploads.finish()
	// As on the REST reply: files the agent uploaded earlier take the grant
	// to upload, now (agentAttachRefusal).
	if serr := s.agentAttachRefusal(ctx, authorID, scope.subject, granted.channel, payload); serr != nil {
		return schema.PostMessageResponseV2{}, serr
	}
	stored, recipients, err := granted.insertReply(ctx, rootID, body, payload, uploads)
	if serr := s.scopedPostRefusal(ctx, err, granted.channel.ID, authorID, scope.subject); serr != nil {
		return schema.PostMessageResponseV2{}, serr
	}
	s.metrics.messagePosted(store.PrincipalAgent)
	message := messageV2FromStore(stored)
	// Persist-then-broadcast, as for the REST reply.
	if stored.Audience != nil {
		s.hub.BroadcastMessageV2(ctx, message, recipients)
	} else {
		messageV0 := messageV0FromStore(stored)
		s.hub.BroadcastMessage(ctx, messageV0)
		s.hub.BroadcastReply(ctx, messageV1FromStore(stored), message)
		s.broadcaster.BroadcastMessage(ctx, messageV0)
	}
	s.events.notifyReadState(granted.channel.ID, authorID)
	s.messageCommitted(granted.channel.ID, stored.ID, authorID)
	return schema.PostMessageResponseV2{Message: message}, nil
}
