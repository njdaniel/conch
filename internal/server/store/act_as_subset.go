package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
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
//     migration step). A voice grant added does the same, but keeps what
//     somebody who could hold it made (revokeVoiceForeignAccessTx, issue
//     #3241).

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
//
// Everyone who stands behind the credential the actor acts with is asked the
// same (issue #3415), as CredentialMayUseAgentGrant asks it at use: what is
// made here would be of no use to the agent otherwise. A credential whose
// makers cannot be told covers nothing.
func issuerCoversTargetTx(ctx context.Context, tx execer, actor string, targetID int64) error {
	issuer := issuerOf(actor)
	if issuer == 0 || issuer == targetID {
		return nil
	}
	need, err := agentGrantTx(ctx, tx, targetID)
	if err != nil || len(need) == 0 {
		return err
	}
	switch missing, ok, err := principalCoversTx(ctx, tx, issuer, need); {
	case err != nil:
		return err
	case !ok:
		return &PermissionError{Err: ErrPermissionDenied, Permission: missing,
			Reason: fmt.Sprintf("this agent holds %s, which you don't hold yourself, so you can't issue it a credential", missing)}
	}
	makers, err := actingMakersTx(ctx, tx, issuer)
	if err != nil {
		return err
	}
	missing := need[0]
	covered, err := makers.every(func(id int64) (ok bool, err error) {
		if id == targetID {
			return true, nil
		}
		var m schema.Permission
		if m, ok, err = principalCoversTx(ctx, tx, id, need); err == nil && !ok {
			missing = m
		}
		return ok, err
	})
	if err != nil {
		return err
	}
	if !covered {
		return &PermissionError{Err: ErrPermissionDenied, Permission: missing,
			Reason: fmt.Sprintf("this agent holds %s, which whoever made your sign-in for you doesn't hold; sign in yourself to issue it a credential", missing)}
	}
	return nil
}

// principalCoversTx reports whether principal id holds every permission of
// need now, and the first it does not.
func principalCoversTx(ctx context.Context, tx execer, id int64, need []schema.Permission) (missing schema.Permission, ok bool, err error) {
	have, err := effectivePermissionsTx(ctx, tx, id)
	if err != nil {
		return "", false, err
	}
	for _, p := range need {
		if !slices.Contains(have, p) {
			return p, false, nil
		}
	}
	return "", true, nil
}

// CredentialMayUseAgentGrant reports whether the agent's manifest grant may
// run on credentialID now, the check the admin door makes before it
// dispatches anything on an agent's authority (issue #2286, design 03
// section 3.6 point 2). It holds when the credential belongs to the agent
// and, for everyone but the agent who stands behind it (its issuer, whoever
// made the credential that one acted with, and so on; issue #3415), one of
// these is true:
//   - they are an owner now;
//   - they hold every permission the manifest grants, now.
//
// The last covers a grant widened after the credential was made and an
// issuer who lost a permission since. Nobody stands behind a credential the
// agent's own provisioning made (self-made, or issued by the agent) or the
// host issued (no issuer on record). Anything else, including an unknown
// credential, answers false: it fails closed.
func (s *Store) CredentialMayUseAgentGrant(ctx context.Context, credentialID, agentID int64) (bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return false, fmt.Errorf("store: credential authority: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var (
		owner    int64
		selfMade bool
	)
	switch err := tx.QueryRowContext(ctx,
		"SELECT principal_id, self_made FROM credentials WHERE id = ?", credentialID,
	).Scan(&owner, &selfMade); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: credential authority: read: %w", err)
	}
	if owner != agentID {
		return false, nil
	}
	if selfMade {
		return true, nil
	}
	makers, err := credentialMakersTx(ctx, tx, credentialID, agentID)
	if err != nil {
		return false, fmt.Errorf("store: credential authority: %w", err)
	}
	need, err := agentGrantTx(ctx, tx, agentID)
	if err != nil {
		return false, err
	}
	return makers.every(func(id int64) (bool, error) {
		if owner, err := ownerMarkTx(ctx, tx, id); err != nil || owner {
			return owner, err
		}
		_, ok, err := principalCoversTx(ctx, tx, id, need)
		return ok, err
	})
}

// ownerMarkTx reports whether principal id has the owner mark now. It is the
// test of the revocation conditions above, which leave a disabled owner's
// credentials alone.
func ownerMarkTx(ctx context.Context, tx execer, id int64) (bool, error) {
	var owner bool
	switch err := tx.QueryRowContext(ctx, "SELECT owner FROM principals WHERE id = ?", id).Scan(&owner); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: read owner mark of principal %d: %w", id, err)
	}
	return owner, nil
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
// provisioning, the host or an owner made is left alone, unless somebody who
// is neither the agent nor an owner stands further behind it (issue #3415):
// an owner's request made with a credential an operator had made for them.
func revokeForeignIssuedAccessTx(ctx context.Context, tx execer, actor string, agentID int64, reason string, now time.Time, ended *[]EndedRun) (credIDs []int64, hooks int, err error) {
	seen := chainSteps{}
	isOwner := func(id int64) (bool, error) { return ownerMarkTx(ctx, tx, id) }
	creds, err := foreignBehindTx(ctx, tx, "SELECT id FROM credentials WHERE principal_id = ? AND revoked_at IS NULL AND made_with > 0", agentID,
		func(id int64) (credentialMakers, error) { return credentialMakersSeenTx(ctx, tx, seen, id, agentID) }, isOwner)
	if err != nil {
		return nil, 0, err
	}
	hookIDs, err := foreignBehindTx(ctx, tx, "SELECT id FROM hooks WHERE principal_id = ? AND revoked_at IS NULL AND made_with > 0", agentID,
		func(id int64) (credentialMakers, error) { return hookMakersTx(ctx, tx, seen, id) }, isOwner)
	if err != nil {
		return nil, 0, err
	}
	return revokeAgentAccessWhereTx(ctx, tx, actor, agentID,
		foreignIssuedCredentialSQL+orIDs(creds), foreignIssuedHookSQL+orIDs(hookIDs), reason, now, ended)
}

// revokeAgentAccessWhereTx revokes an agent's live credentials and hooks that
// match the two conditions, which are constant SQL and ids.
func revokeAgentAccessWhereTx(ctx context.Context, tx execer, actor string, agentID int64, credWhere, hookWhere, reason string, now time.Time, ended *[]EndedRun) (credIDs []int64, hooks int, err error) {
	if credIDs, err = revokeCredentialsWhereTx(ctx, tx, actor, agentID, 0, credWhere, reason, SessionEndedByRevocation, now, ended); err != nil {
		return nil, 0, err
	}
	if hooks, err = revokePrincipalHooksWhereTx(ctx, tx, actor, agentID, hookWhere, reason, now); err != nil {
		return nil, 0, err
	}
	return credIDs, hooks, nil
}

// foreignBehindTx returns the rows of agentID that query lists behind which
// somebody stands for whom mayStand answers false, or whose makers cannot be
// told.
func foreignBehindTx(ctx context.Context, tx execer, query string, agentID int64, makersOf func(id int64) (credentialMakers, error), mayStand func(id int64) (bool, error)) ([]int64, error) {
	rows, err := tx.QueryContext(ctx, query, agentID)
	if err != nil {
		return nil, fmt.Errorf("store: list what stands on others' credentials: %w", err)
	}
	var ids, out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("store: list what stands on others' credentials: %w", err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, fmt.Errorf("store: list what stands on others' credentials: %w", err)
	}
	for _, id := range ids {
		makers, err := makersOf(id)
		if err != nil {
			return nil, err
		}
		all, err := makers.every(mayStand)
		if err != nil {
			return nil, err
		}
		if !all {
			out = append(out, id)
		}
	}
	return out, nil
}

// orIDs adds the rows with these ids to a condition.
func orIDs(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = strconv.FormatInt(id, 10)
	}
	return " OR id IN (" + strings.Join(list, ", ") + ")"
}

// agentAccessSweepMigration is the schema version whose step revokes, once,
// the foreign-issued access of agents that hold admin Permissions. It adds no
// table or column.
const agentAccessSweepMigration = 60

// sweepForeignIssuedAgentAccess is migration 60's Go step (issue #2286, design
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
		// The conditions alone: this runs before made_with exists.
		credIDs, hooks, err := revokeAgentAccessWhereTx(ctx, tx, "system", id, foreignIssuedCredentialSQL, foreignIssuedHookSQL, "issued by an operator to an agent with admin permissions (issue #2286)", now, &ended)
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
