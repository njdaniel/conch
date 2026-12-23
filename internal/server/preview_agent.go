package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Preview of an agent (Permissions V2 B7a-3, issue #3252; permissions-v2
// 03-design.md §5.6, decision D-B7-5; docs/design/permission-preview.md
// §13). An enabled agent that is not hidden may be the target of
// Conch-Preview-As. The caller rule is preview's own (previewTarget): an
// agent's sponsor gains no right to preview it, and an AI administrator is
// previewed by an owner only. The five previewable reads answer as the
// agent would be answered, and GET /v1/preview carries the agent block.
//
// Like every preview it is read-only and grants nothing: under preview an
// agent's rate-limit budget is not spent (spendAgentBudget) and a refusal of
// the agent's grant is audited with the administrator as actor
// (auditAgentDenial). The permission check itself (permittedTx) is not
// changed; the agent's permissions are read beside it (store.AgentPreview).

// previewAIAdminRefusal is the message of the owner-only refusal.
const previewAIAdminRefusal = "only an owner may preview an AI administrator"

// previewAgentOwnerOnly reports whether caller, who is not an owner, names
// an agent target that is an AI administrator (its manifest lists an
// operator permission): only an owner previews one. An owner, a person
// target and an agent with no permission listed are not refused.
func (s *Server) previewAgentOwnerOnly(ctx context.Context, caller, target store.Principal) (bool, error) {
	if caller.IsOwner() || target.Kind != store.PrincipalAgent {
		return false, nil
	}
	return s.store.AgentListsPermissions(ctx, target.ID)
}

// handlePreviewAgent is handlePreview for an agent target: its standing, its
// permissions as the permission check answers them where its grant is
// authority, whoami's brakes (false for an agent), and the agent block,
// redacted to what the administrator may see.
func (s *Server) handlePreviewAgent(w http.ResponseWriter, r *http.Request, pv previewContext) {
	ctx := r.Context()
	fail := func(err error, what string) {
		slog.ErrorContext(ctx, "preview: "+what+" failed", "principal", pv.Actor.ID, "preview_as", pv.Target.ID, "error", err)
		writeInternalError(w)
	}
	target := pv.Target
	ap, err := s.store.AgentPreview(ctx, target.ID)
	if err != nil {
		fail(err, "read agent")
		return
	}
	// The owner-only rule again, on the snapshot the block is read from:
	// previewTarget's check is an earlier read, and a manifest write that
	// made the agent an AI administrator in between must not be shown to a
	// non-owner. A stored manifest that does not decode fails closed.
	if !pv.Actor.IsOwner() && (len(ap.Manifest.Permissions) > 0 || ap.InvalidManifest) {
		s.denyForbiddenAudited(w, r, pv.Actor.ID, "forbidden", previewAIAdminRefusal, "", fmt.Sprintf("preview_as=%d", target.ID))
		return
	}
	block, err := s.previewAgentBlock(ctx, pv.Actor, target, ap)
	if err != nil {
		fail(err, "build agent block")
		return
	}
	resp := schema.PreviewResponseV1{
		ID:                  target.ID,
		Kind:                schema.PrincipalKind(target.Kind),
		Name:                target.Name,
		Role:                schema.PrincipalRole(target.Role),
		Owner:               target.IsOwner(),
		Permissions:         ap.Permissions,
		PermissionsRevision: ap.Revision,
		// As whoami answers an agent: it makes no member link of its own,
		// and every voice route refuses it.
		MayInvite:    false,
		VoiceAllowed: voiceAllowed(target),
		Agent:        &block,
	}
	if err := resp.Validate(); err != nil {
		fail(err, "validate answer")
		return
	}
	// Audit first, and fail closed, as for a person's preview.
	if _, err := s.store.AppendAuditEvent(ctx, auditActor(ctx), AuditPreviewViewed, fmt.Sprintf("principal:%d", target.ID), ""); err != nil {
		fail(err, "audit")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// previewAgentBlock is the agent block for actor: the stored manifest's
// capabilities, permissions and the channel grants in channels actor may
// see (the others counted), the brakes, the sponsor, and the suspended
// grants for an owner or the agent's sponsor only, as the manifest answers
// show them (manifestSuspendedFor).
func (s *Server) previewAgentBlock(ctx context.Context, actor, target store.Principal, ap store.AgentPreview) (schema.PreviewAgentV1, error) {
	block := schema.PreviewAgentV1{
		Manifest:     ap.HasManifest,
		Capabilities: ap.Manifest.Capabilities,
		Permissions:  ap.Manifest.Permissions,
		Brakes:       schema.PreviewAgentBrakesV1{VoiceAllowed: voiceAllowed(target)},
	}
	visible, err := s.previewVisibleChannels(ctx, actor)
	if err != nil {
		return schema.PreviewAgentV1{}, err
	}
	for _, g := range ap.Manifest.Channels {
		if visible[g.ChannelID] {
			block.ChannelGrants = append(block.ChannelGrants, g)
		} else {
			block.HiddenChannelGrants++
		}
	}
	// The sponsor is shown without a check of its own. That is safe only
	// because every preview caller holds manage_members, which already reads
	// sponsor_id in the operator's principal list (PrincipalAdminV1). If the
	// caller rule is ever loosened, this must be gated as well.
	if ap.SponsorFound {
		block.Sponsor = &schema.PreviewSponsorV1{PrincipalID: ap.SponsorID, Name: ap.SponsorName}
	}
	// The same test as the manifest answers' (manifestSuspendedFor): an
	// owner, or the agent's sponsor by IsAgentSponsor.
	seesSuspended := actor.IsOwner()
	if !seesSuspended && actor.Kind == store.PrincipalHuman {
		if seesSuspended, err = s.store.IsAgentSponsor(ctx, target.ID, actor.ID); err != nil {
			return schema.PreviewAgentV1{}, err
		}
	}
	if seesSuspended {
		for _, g := range ap.Suspended {
			if g.ChannelID != 0 && !visible[g.ChannelID] {
				continue
			}
			block.Suspended = append(block.Suspended, g)
		}
	}
	return block, nil
}

// previewVisibleChannels is the set of channels actor may see: its own
// channel directory, the ?scope=all listing for a holder of manage_channels
// (which a preview's caller holds) and the member view otherwise.
func (s *Server) previewVisibleChannels(ctx context.Context, actor store.Principal) (map[int64]bool, error) {
	all, err := s.can(ctx, actor, schema.PermManageChannels)
	if err != nil {
		return nil, err
	}
	listing, err := s.store.ChannelDirectory(ctx, actor.ID, all)
	if err != nil {
		return nil, err
	}
	visible := make(map[int64]bool, len(listing))
	for _, l := range listing {
		visible[l.ID] = true
	}
	return visible, nil
}
