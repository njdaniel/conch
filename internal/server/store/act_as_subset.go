package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The subset rule for act-as and agents (issue #2286, Permissions V2 design
// 03 section 3.6, invariant I4): a credential, hook or sign-in link made for
// another principal never yields more authority than its issuer holds. An AI
// administrator's authority is its manifest's Permissions, so the rule bites
// on agent targets; a member's authority is the member's own, which act_as
// members already reaches. It is enforced in three places:
//
//   - at issue and at rotation (issuerCoversTargetTx), inside the issuing
//     transaction;
//   - at use, in the admin door (CredentialMayUseAgentGrant);
//   - when the agent's Permissions widen (revokeForeignIssuedAccessTx), and
//     once for what already exists (sweepForeignIssuedAgentAccess, a
//     migration step).

// AuditAgentAccessRevoked is the audit action of the one-time sweep's summary
// row for an agent: how many credentials and hooks it ended, never which
// secrets.
const AuditAgentAccessRevoked = "agent_access_revoked"

// foreignIssuedCredentialSQL selects the credentials of an agent that neither
// its own provisioning (issued_by the agent, or self_made), the host
// (issued_by NULL: bootstrap, the CLI, an unrecorded issuer) nor a current
// owner made: the ones that stand only on the issuer's authority. The columns
// are credentials'; the string is constant.
//
//nolint:gosec // G101: SQL over the credentials table, no secret.
const foreignIssuedCredentialSQL = `issued_by IS NOT NULL AND issued_by <> principal_id AND self_made = 0
	AND NOT EXISTS (SELECT 1 FROM principals i WHERE i.id = credentials.issued_by AND i.owner = 1)`

// foreignIssuedHookSQL is foreignIssuedCredentialSQL for hooks, which have no
// self_made column.
const foreignIssuedHookSQL = `issued_by IS NOT NULL AND issued_by <> principal_id
	AND NOT EXISTS (SELECT 1 FROM principals i WHERE i.id = hooks.issued_by AND i.owner = 1)`

// agentGrantTx reads the permissions an agent's manifest grants, in the
// manifest's order. An agent with no manifest, or one that does not decode,
// holds nothing (as withAgentGrantTx), and a principal that is not an agent
// has none to exercise.
func agentGrantTx(ctx context.Context, tx execer, principalID int64) ([]schema.Permission, error) {
	var kind string
	switch err := tx.QueryRowContext(ctx, "SELECT kind FROM principals WHERE id = ?", principalID).Scan(&kind); {
	case errors.Is(err, sql.ErrNoRows):
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("store: agent grant: read principal: %w", err)
	}
	if PrincipalKind(kind) != PrincipalAgent {
		return nil, nil
	}
	m, err := agentManifestTx(ctx, tx, principalID)
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrInvalidManifest):
		return nil, nil
	case err != nil:
		return nil, err
	}
	var out []schema.Permission
	for _, p := range m.Permissions {
		if m.HoldsPermission(p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// issuerCoversTargetTx is the subset rule at issue and at rotation: it
// refuses, with a *PermissionError wrapping ErrPermissionDenied that names
// the first missing permission, an actor who is a principal other than the
// target and does not hold every permission the target can exercise now.
// The actor's permissions are read here, inside the issuing transaction, so
// a permission removed a moment ago is not honoured. The host (an actor that
// is no principal) and a principal issuing to itself are exempt; an owner
// holds everything, so passes by the same test. Reading the actor outside the
// admin door's context means an agent issuer counts for nothing, as it does
// everywhere else.
func issuerCoversTargetTx(ctx context.Context, tx execer, actor string, targetID int64) error {
	issuer := issuerOf(actor)
	if issuer == 0 || issuer == targetID {
		return nil
	}
	need, err := agentGrantTx(ctx, tx, targetID)
	if err != nil || len(need) == 0 {
		return err
	}
	have, err := effectivePermissionsTx(ctx, tx, issuer)
	if err != nil {
		return err
	}
	held := make(map[schema.Permission]bool, len(have))
	for _, p := range have {
		held[p] = true
	}
	for _, p := range need {
		if !held[p] {
			return &PermissionError{Err: ErrPermissionDenied, Permission: p,
				Reason: fmt.Sprintf("this agent holds %s, which you don't hold yourself, so you can't issue it a credential", p)}
		}
	}
	return nil
}

// CredentialMayUseAgentGrant reports whether the agent's manifest grant may
// run on credentialID now, the check the admin door makes before it
// dispatches anything on an agent's authority (issue #2286, design 03
// section 3.6 point 2). It holds when the credential belongs to the agent
// and one of these is true:
//   - the agent's own provisioning made it (self-made, or issued by the
//     agent);
//   - the host issued it (no issuer on record);
//   - an owner issued it, and still is one;
//   - its issuer holds every permission the manifest grants, now.
//
// The last covers a grant widened after the credential was made and an
// issuer who lost a permission since. Anything else, including an unknown
// credential, answers false: it fails closed.
func (s *Store) CredentialMayUseAgentGrant(ctx context.Context, credentialID, agentID int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("store: credential authority: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		owner    int64
		issuedBy sql.NullInt64
		selfMade bool
	)
	switch err := tx.QueryRowContext(ctx,
		"SELECT principal_id, issued_by, self_made FROM credentials WHERE id = ?", credentialID,
	).Scan(&owner, &issuedBy, &selfMade); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: credential authority: read: %w", err)
	}
	if owner != agentID {
		return false, nil
	}
	if selfMade || !issuedBy.Valid || issuedBy.Int64 == agentID {
		return true, nil
	}
	var issuerOwner bool
	switch err := tx.QueryRowContext(ctx, "SELECT owner FROM principals WHERE id = ?", issuedBy.Int64).Scan(&issuerOwner); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: credential authority: read issuer: %w", err)
	}
	if issuerOwner {
		return true, nil
	}
	err = issuerCoversTargetTx(ctx, tx, principalActor(issuedBy.Int64), agentID)
	var denied *PermissionError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &denied):
		return false, nil
	default:
		return false, err
	}
}

// widens reports whether next lists a permission that prev does not.
func widens(prev, next []schema.Permission) bool {
	had := make(map[schema.Permission]bool, len(prev))
	for _, p := range prev {
		had[p] = true
	}
	for _, p := range next {
		if !had[p] {
			return true
		}
	}
	return false
}

// decodePermissions reads the permissions column of agent_manifests. A column
// that does not decode counts as empty: the next write replaces it.
func decodePermissions(raw string) []schema.Permission {
	var out []schema.Permission
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil
	}
	return out
}

// revokeForeignIssuedAccessTx revokes the live credentials and hooks of an
// agent that stand on someone else's authority (foreignIssuedCredentialSQL,
// foreignIssuedHookSQL), one credential_revoked or hook_revoked row each, as
// setting the owner mark revokes (issue #788, ADR-010 D1). What the agent's
// provisioning, the host or an owner made is left alone.
func revokeForeignIssuedAccessTx(ctx context.Context, tx execer, actor string, agentID int64, reason string, now time.Time, ended *[]EndedRun) (credIDs []int64, hooks int, err error) {
	if credIDs, err = revokeCredentialsWhereTx(ctx, tx, actor, agentID, 0, foreignIssuedCredentialSQL, reason, SessionEndedByRevocation, now, ended); err != nil {
		return nil, 0, err
	}
	if hooks, err = revokePrincipalHooksWhereTx(ctx, tx, actor, agentID, foreignIssuedHookSQL, reason, now); err != nil {
		return nil, 0, err
	}
	return credIDs, hooks, nil
}

// agentAccessSweepMigration is the schema version whose step revokes, once,
// the foreign-issued access of agents that hold admin Permissions. It adds no
// table or column.
const agentAccessSweepMigration = 59

// sweepForeignIssuedAgentAccess is migration 59's Go step (issue #2286, design
// 03 section 3.6 point 3): for each agent whose manifest lists Permissions it
// revokes the credentials and hooks an operator issued, each audited
// (credential_revoked and hook_revoked, actor system) with a summary row
// (AuditAgentAccessRevoked) the owner reads in the audit trail. No token or
// hash is read. A server with no such agent writes nothing. The owner
// re-issues what is still wanted.
func sweepForeignIssuedAgentAccess(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT principal_id FROM agent_manifests WHERE permissions <> '[]' AND permissions <> '' ORDER BY principal_id")
	if err != nil {
		return fmt.Errorf("sweep agent access: list agents: %w", err)
	}
	var agents []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("sweep agent access: scan: %w", err)
		}
		agents = append(agents, id)
	}
	err = rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sweep agent access: list agents: %w", err)
	}
	now := credentialNow().Truncate(time.Millisecond)
	for _, id := range agents {
		var ended []EndedRun
		credIDs, hooks, err := revokeForeignIssuedAccessTx(ctx, tx, "system", id, "issued by an operator to an agent with admin permissions (issue #2286)", now, &ended)
		if err != nil {
			return fmt.Errorf("sweep agent access: agent %d: %w", id, err)
		}
		creds := len(credIDs)
		if creds+hooks == 0 {
			continue
		}
		if err := appendAuditEventTx(ctx, tx, "system", AuditAgentAccessRevoked, principalActor(id),
			fmt.Sprintf("credentials=%d hooks=%d reason=swept (issue #2286)", creds, hooks), now); err != nil {
			return err
		}
	}
	return nil
}
