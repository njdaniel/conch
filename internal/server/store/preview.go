package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/njdaniel/conch/pkg/schema"
)

// previewableAgentSQL is the agent half of IsPreviewTarget, as a condition on
// a principals row aliased p: an agent that is enabled and not hidden, the
// agents the member directory lists. A paused agent is disabled, so it is
// not one.
const previewableAgentSQL = `p.kind = 'agent' AND p.disabled_at IS NULL AND p.hidden_at IS NULL`

// IsPreviewTarget reports whether principalID may be read as under preview
// (issue #1515; agents from issue #3252, permissions-v2 03 §5.6): a member of
// the community (memberPredicateSQL) or an agent that is enabled and not
// hidden. An unknown id is neither. It is a read, used by preview to decide
// who may be read as; it grants nothing, and the caller rule is the
// server's.
func (s *Store) IsPreviewTarget(ctx context.Context, principalID int64) (bool, error) {
	var ok bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals p WHERE p.id = ? AND ((`+memberPredicateSQL+`) OR (`+previewableAgentSQL+`)))`,
		principalID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("store: is preview target: %w", err)
	}
	return ok, nil
}

// AgentListsPermissions reports whether agentID's stored manifest lists any
// operator permission: whether it is an AI administrator, whom only an owner
// may preview (issue #3252). An agent with no manifest lists none. A stored
// manifest that does not decode answers true, so the owner-only rule fails
// closed.
func (s *Store) AgentListsPermissions(ctx context.Context, agentID int64) (bool, error) {
	m, err := agentManifestTx(ctx, s.db, agentID)
	switch {
	case errors.Is(err, ErrNotFound):
		return false, nil
	case errors.Is(err, ErrInvalidManifest):
		return true, nil
	case err != nil:
		return false, err
	}
	return len(m.Permissions) > 0, nil
}

// AgentPreview is what the preview of an agent reads of it (issue #3252,
// D-B7-5), in one snapshot: its stored manifest, the grants its sponsor's
// ceiling suspends now, its sponsor, and what it holds of the catalog.
type AgentPreview struct {
	// Manifest is the stored manifest; HasManifest is false when there is
	// none or the stored row does not decode, and Manifest is then empty.
	Manifest    schema.AgentManifestV1
	HasManifest bool
	// InvalidManifest is true when a stored manifest exists but does not
	// decode: the owner-only rule treats it as an AI administrator's.
	InvalidManifest bool
	// Suspended is suspendedGrantsTx's list for Manifest.
	Suspended []schema.SuspendedGrantV1
	// SponsorID and SponsorName name the sponsor row's person; SponsorFound
	// is false when the agent has none.
	SponsorID    int64
	SponsorName  string
	SponsorFound bool
	// Permissions is what the permission check answers for the agent where
	// its grant is authority (withAgentGrantTx, the admin door's answer):
	// the manifest's agent-grantable permissions within its sponsor's
	// ceiling, nothing when the sponsor is not eligible, in catalog order.
	// It is computed here, read-only; permittedTx is not changed.
	Permissions []schema.Permission
	// Revision is the permissions document's revision.
	Revision int64
}

// AgentPreview reads agentID's AgentPreview. ErrPrincipalNotAgent: agentID
// is not an agent; ErrNotFound: no such principal.
func (s *Store) AgentPreview(ctx context.Context, agentID int64) (AgentPreview, error) {
	var out AgentPreview
	err := s.withReadTx(ctx, func(tx execer) error {
		p, found, err := queryPrincipal(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if !found {
			return ErrNotFound
		}
		if p.Kind != PrincipalAgent {
			return ErrPrincipalNotAgent
		}
		m, err := agentManifestTx(ctx, tx, agentID)
		switch {
		case errors.Is(err, ErrNotFound):
		case errors.Is(err, ErrInvalidManifest):
			out.InvalidManifest = true
		case err != nil:
			return err
		default:
			out.Manifest, out.HasManifest = m, true
			if out.Suspended, err = suspendedGrantsTx(ctx, tx, agentID, m); err != nil {
				return err
			}
		}
		sponsorID, _, sponsored, err := agentSponsorTx(ctx, tx, agentID)
		if err != nil {
			return err
		}
		if sponsored {
			sp, found, err := queryPrincipal(ctx, tx, sponsorID)
			if err != nil {
				return err
			}
			out.SponsorID, out.SponsorFound = sponsorID, true
			if found {
				out.SponsorName = sp.Name
			}
		}
		granted, err := withAgentGrantTx(ctx, tx, p)
		if err != nil {
			return err
		}
		d, err := readPermissionDocTx(ctx, tx)
		if err != nil {
			return err
		}
		out.Permissions = []schema.Permission{}
		for _, perm := range schema.Permissions {
			if principalHolds(granted, d, perm) {
				out.Permissions = append(out.Permissions, perm)
			}
		}
		out.Revision, _, err = readPermissionsRevisionTx(ctx, tx)
		return err
	})
	if err != nil {
		return AgentPreview{}, err
	}
	return out, nil
}
