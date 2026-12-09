package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// The approval gate registry (issue #2672; permissions-v2 03-design §3.9,
// invariant I9: approval gates fail closed).
//
// An approval is gated when its resolution makes the server act with
// authority its requester lacks; a gate table is a table whose rows link an
// approval to the consequence it authorizes. The registry below is the one
// place that says which tables those are and which permission each one's
// rows need of a decider. Everything else that refers to an approval is
// either on the short non-gating allowlist, with a reason, or refused: at
// startup (CheckApprovalGateCoverage, from Open) and again at decision time
// (requiredDecisionPermissionTx), so a gap in the registry never lets an
// approval be treated as ordinary.

// AuditApprovalGateUnregistered records a decision refused because its
// approval is linked from a table that is neither a registered gate nor on
// the non-gating allowlist (§3.9 (e)). Its detail names the table and
// column. It is written after the deciding transaction rolls back, so the
// refusal leaves a trace that the rollback cannot erase.
const AuditApprovalGateUnregistered = "approval_gate_unregistered"

// approvalGate is one gate table: the table, the column holding the id of
// the approval it gates, and the permission a decider must hold now to
// decide an approval one of its rows links (clause (b)). permission reads
// the gate's own row for approvalID; it returns an error wrapping
// ErrDecisionNeedsPermission when it cannot name a valid permission, so an
// unresolvable gate fails closed.
type approvalGate struct {
	table      string
	column     string
	permission func(ctx context.Context, s *Store, tx execer, approvalID int64) (schema.Permission, error)
}

// approvalGates is the registry. A phase that adds a kind of approval whose
// resolution makes the server act adds its gate table here in the same
// change (member link requests in B2b, agent scope requests in B5), and a
// row for it in TestGatedApprovalSelfDecisionRefused.
var approvalGates = []approvalGate{
	{table: "admin_actions", column: "approval_id", permission: adminActionGatePermission},
}

// nonGatingApprovalLinks is the allowlist: tables that refer to an approval
// without authorizing anything by it. Keep it short, and give each entry its
// reason.
var nonGatingApprovalLinks = map[approvalLink]string{
	{Table: "approval_decisions", Column: "approval_id"}:   "the votes cast on an approval; a vote authorizes nothing until the approval resolves, and resolving is what the gate governs",
	{Table: "approval_resolutions", Column: "approval_id"}: "the record of how an approval resolved; written by resolution, it is an outcome and grants nothing",
}

// ApprovalGateTables returns the registered gate tables, in registry order,
// for the tests outside this package that must cover every gate.
func ApprovalGateTables() []string {
	tables := make([]string, len(approvalGates))
	for i, g := range approvalGates {
		tables[i] = g.table
	}
	return tables
}

// adminActionGatePermission is the admin_actions entry: the decision
// permission of the gated catalog action, as the server's catalog gives it
// (adminCatalogEntry.operatorPermission, registered through
// OnAdminActionPermission), not a fixed permission. No resolver, or an
// action it cannot map, fails closed.
func adminActionGatePermission(ctx context.Context, s *Store, tx execer, approvalID int64) (schema.Permission, error) {
	var action string
	if err := tx.QueryRowContext(ctx, "SELECT action FROM admin_actions WHERE approval_id = ?", approvalID).Scan(&action); err != nil {
		return "", fmt.Errorf("store: read gated action of approval %d: %w", approvalID, err)
	}
	if s.adminActionPermission == nil {
		return "", fmt.Errorf("store: approval %d gates %q, whose permission is not registered: %w", approvalID, action, ErrDecisionNeedsPermission)
	}
	perm, ok := s.adminActionPermission(action)
	if !ok || !perm.Valid() {
		return "", fmt.Errorf("store: approval %d gates unknown action %q: %w", approvalID, action, ErrDecisionNeedsPermission)
	}
	return perm, nil
}

// approvalLink is one column of the schema that can hold an approval's id:
// a column with a foreign key to approvals, or one named approval_id or
// ending in _approval_id, with or without a foreign key.
type approvalLink struct {
	Table  string
	Column string
}

func (l approvalLink) String() string { return l.Table + "." + l.Column }

// approvalLinksSQL lists every approval link in the live schema. It is the
// structural test's query (TestEveryApprovalLinkIsAGate), run again by the
// startup self-check and at decision time. SQLite's internal tables are
// skipped; the approvals table itself has no link column.
const approvalLinksSQL = `SELECT m.name, f."from" FROM sqlite_master m, pragma_foreign_key_list(m.name) f
 WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\' AND lower(f."table") = 'approvals'
UNION
SELECT m.name, c.name FROM sqlite_master m, pragma_table_info(m.name) c
 WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'
   AND (lower(c.name) = 'approval_id' OR lower(c.name) LIKE '%\_approval\_id' ESCAPE '\')
ORDER BY 1, 2`

// approvalLinksTx reads every approval link in the schema q sees.
func approvalLinksTx(ctx context.Context, q execer) ([]approvalLink, error) {
	rows, err := q.QueryContext(ctx, approvalLinksSQL)
	if err != nil {
		return nil, fmt.Errorf("store: list approval links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var links []approvalLink
	for rows.Next() {
		var l approvalLink
		if err := rows.Scan(&l.Table, &l.Column); err != nil {
			return nil, fmt.Errorf("store: list approval links: %w", err)
		}
		links = append(links, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list approval links: %w", err)
	}
	return links, nil
}

// uncoveredApprovalLinks returns the links that are neither a registered
// gate's column nor on the allowlist. A link matches by table and column
// both, so a second approval column added to a gate table is uncovered too.
func uncoveredApprovalLinks(links []approvalLink, gates []approvalGate) []approvalLink {
	var out []approvalLink
	for _, l := range links {
		if _, ok := nonGatingApprovalLinks[l]; ok {
			continue
		}
		registered := false
		for _, g := range gates {
			if strings.EqualFold(g.table, l.Table) && strings.EqualFold(g.column, l.Column) {
				registered = true
				break
			}
		}
		if !registered {
			out = append(out, l)
		}
	}
	return out
}

// CheckApprovalGateCoverage is the startup self-check (§3.9, "an
// unregistered table is found at start"): it runs the structural test's
// query against the live schema and refuses, naming each table, if any
// approval link is neither registered nor allowlisted. Open runs it after
// migrations, so a build that forgot the registry cannot run against a
// database that has the table.
func (s *Store) CheckApprovalGateCoverage(ctx context.Context) error {
	return checkApprovalGateCoverage(ctx, s.db, approvalGates)
}

func checkApprovalGateCoverage(ctx context.Context, q execer, gates []approvalGate) error {
	links, err := approvalLinksTx(ctx, q)
	if err != nil {
		return err
	}
	uncovered := uncoveredApprovalLinks(links, gates)
	if len(uncovered) == 0 {
		return nil
	}
	names := make([]string, len(uncovered))
	for i, l := range uncovered {
		names[i] = l.String()
	}
	sort.Strings(names)
	return fmt.Errorf("store: refusing to start: %s refer to approvals but are neither a registered approval gate nor on the non-gating allowlist (approval_gates.go); an unregistered link would let a gated approval be decided as ordinary",
		strings.Join(names, ", "))
}

// unregisteredGateError is the decision-time refusal of an approval linked
// from a table outside the registry and the allowlist. It wraps
// ErrDecisionNeedsPermission, so the API refuses it as any missing
// permission, and carries the link so castDecision can audit it after the
// rollback.
type unregisteredGateError struct {
	approvalID int64
	link       approvalLink
}

func (e *unregisteredGateError) Error() string {
	return fmt.Sprintf("store: approval %d is linked from %s, which is not a registered approval gate: %v", e.approvalID, e.link, ErrDecisionNeedsPermission)
}

func (e *unregisteredGateError) Unwrap() error { return ErrDecisionNeedsPermission }

// requiredDecisionPermissionTx returns the permission a decider must hold to
// decide approvalID, and whether the approval is gated (§3.9). It walks the
// whole registry on every call:
//
//   - a link from a table outside the registry and the allowlist: refused
//     (an *unregisteredGateError, wrapping ErrDecisionNeedsPermission);
//   - no gate row: ordinary;
//   - exactly one gate row: that gate's permission, or ErrDecisionNeedsPermission
//     if it cannot be resolved;
//   - rows in more than one gate table: ErrDecisionNeedsPermission.
//
// Every refusal answers gated = true, though callers stop at the error.
func (s *Store) requiredDecisionPermissionTx(ctx context.Context, tx execer, approvalID int64) (schema.Permission, bool, error) {
	return s.resolveApprovalGateTx(ctx, tx, approvalGates, approvalID)
}

func (s *Store) resolveApprovalGateTx(ctx context.Context, tx execer, gates []approvalGate, approvalID int64) (schema.Permission, bool, error) {
	// The second line (§3.9): re-scan the schema in the deciding
	// transaction rather than trust a list cached at Open. The startup
	// check has already refused every unregistered link the binary opened
	// with, so this line exists only for a link that appeared after it (a
	// table created on the live database by another process or tool), which
	// a cached list could never contain; re-scanning is what makes this line,
	// and its test, mean anything. It costs one read of the schema
	// catalogue per decision, at the rate humans decide, inside the
	// transaction that already holds the write lock, so the schema it reads
	// is the one the decision commits against.
	links, err := approvalLinksTx(ctx, tx)
	if err != nil {
		return "", true, err
	}
	for _, l := range uncoveredApprovalLinks(links, gates) {
		linked, err := approvalLinkedFromTx(ctx, tx, l.Table, l.Column, approvalID)
		if err != nil {
			return "", true, err
		}
		if linked {
			return "", true, &unregisteredGateError{approvalID: approvalID, link: l}
		}
	}

	var hit []approvalGate
	for _, g := range gates {
		linked, err := approvalLinkedFromTx(ctx, tx, g.table, g.column, approvalID)
		if err != nil {
			return "", true, err
		}
		if linked {
			hit = append(hit, g)
		}
	}
	switch len(hit) {
	case 0:
		return "", false, nil
	case 1:
		perm, err := hit[0].permission(ctx, s, tx, approvalID)
		if err != nil {
			return "", true, err
		}
		if !perm.Valid() {
			return "", true, fmt.Errorf("store: approval %d gate %s names no valid permission: %w", approvalID, hit[0].table, ErrDecisionNeedsPermission)
		}
		return perm, true, nil
	default:
		tables := make([]string, len(hit))
		for i, g := range hit {
			tables[i] = g.table
		}
		return "", true, fmt.Errorf("store: approval %d is linked from more than one gate (%s): %w", approvalID, strings.Join(tables, ", "), ErrDecisionNeedsPermission)
	}
}

// approvalLinkedFromTx reports whether table.column holds approvalID. The
// names come from the registry or the schema catalogue, never from a
// client, and are quoted as identifiers.
func approvalLinkedFromTx(ctx context.Context, tx execer, table, column string, approvalID int64) (bool, error) {
	var one int
	err := tx.QueryRowContext(ctx,
		"SELECT 1 FROM "+quoteIdent(table)+" WHERE "+quoteIdent(column)+" = ? LIMIT 1", approvalID).Scan(&one)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("store: read %s.%s of approval %d: %w", table, column, approvalID, err)
	}
	return true, nil
}

// quoteIdent quotes an SQL identifier.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// auditUnregisteredGate writes the approval_gate_unregistered row for a
// decision refused by an *unregisteredGateError, after the deciding
// transaction has rolled back (an audit row written inside it would roll
// back with it). It returns err unchanged for any other error, and err
// joined with a failure to write the row, which still refuses.
func (s *Store) auditUnregisteredGate(ctx context.Context, principalID int64, err error) error {
	var ue *unregisteredGateError
	if !errors.As(err, &ue) {
		return err
	}
	if _, aerr := s.AppendAuditEvent(context.WithoutCancel(ctx), principalActor(principalID), AuditApprovalGateUnregistered,
		approvalSubject(ue.approvalID), fmt.Sprintf("table=%s column=%s", ue.link.Table, ue.link.Column)); aerr != nil {
		return errors.Join(err, aerr)
	}
	return err
}
