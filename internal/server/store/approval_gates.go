package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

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
	// parties, when set, names the principals who, like the approval's
	// requester (a party at every gate, approvalPartiesTx), may not decide
	// an approval a row links unless an owner, and whose act-as credentials
	// decide nothing (agent scope requests: the writer, everyone behind the
	// writer's credential and the agent's sponsor; ADR-010 amendment item
	// 4). found is false when no row links approvalID.
	parties func(ctx context.Context, tx execer, approvalID int64) (ids []int64, found bool, err error)
}

// approvalGates is the registry. A phase that adds a kind of approval whose
// resolution makes the server act adds its gate table here in the same
// change (member link requests in B2b, issue #2949; agent scope requests in
// B5g, issue #3151), and a row for it in TestGatedApprovalSelfDecisionRefused.
var approvalGates = []approvalGate{
	{table: "admin_actions", column: "approval_id", permission: adminActionGatePermission},
	{table: "member_link_requests", column: "approval_id", permission: memberLinkRequestGatePermission},
	{table: "agent_scope_requests", column: "approval_id", permission: agentScopeRequestGatePermission, parties: agentScopeRequestPartiesTx},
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

// approvalPartiesTx is the parties to a gated approval, each once: its
// requester, whatever the gate (issue #3162), and whoever else a registered
// gate names (approvalGate.parties). None of them decides it, and no
// credential one of them stands behind does, unless that party is an owner.
func (s *Store) approvalPartiesTx(ctx context.Context, tx execer, a Approval) ([]int64, error) {
	out := []int64{a.RequesterID}
	for _, g := range approvalGates {
		if g.parties == nil {
			continue
		}
		ids, found, err := g.parties(ctx, tx, a.ID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		for _, id := range ids {
			if id > 0 && !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	return out, nil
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
//
// A foreign key into approval_decisions or approval_resolutions is a link
// too: a row keyed on an approval's decision or resolution hangs off that
// approval as surely as one keyed on the approval, so a consequence table
// keyed on a resolution cannot pass as ordinary. The first half also gives
// the referenced table and column (the column empty for the primary key),
// which the decision-time check follows back to the approval.
//
// Columns are read with pragma_table_xinfo, not pragma_table_info, which
// omits generated columns. The referenced tables are approvals and every
// table on the allowlist, derived from it, so an allowlisted table cannot be
// a back door to an approval.
var approvalLinksSQL = `SELECT m.name, f."from", lower(f."table"), coalesce(f."to", '') FROM sqlite_master m, pragma_foreign_key_list(m.name) f
 WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'
   AND lower(f."table") IN (` + approvalReferencedTables() + `)
UNION
SELECT m.name, c.name, '', '' FROM sqlite_master m, pragma_table_xinfo(m.name) c
 WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'
   AND (lower(c.name) = 'approval_id' OR lower(c.name) LIKE '%\_approval\_id' ESCAPE '\')
ORDER BY 1, 2, 3, 4`

// approvalReferencedTables is the SQL list of the tables a foreign key into
// which is an approval link: approvals and the allowlisted tables, as
// lower-case string literals in a fixed order.
func approvalReferencedTables() string {
	tables := []string{"approvals"}
	for l := range nonGatingApprovalLinks {
		if t := strings.ToLower(l.Table); !slices.Contains(tables, t) {
			tables = append(tables, t)
		}
	}
	sort.Strings(tables[1:])
	quoted := make([]string, len(tables))
	for i, t := range tables {
		quoted[i] = "'" + strings.ReplaceAll(t, "'", "''") + "'"
	}
	return strings.Join(quoted, ", ")
}

// linkRef is how an approval link was found: a foreign key into a table
// among approvals and the allowlisted tables, with the referenced column
// ("" for the primary key), or, with table "", by the column's name.
type linkRef struct {
	table  string
	column string
}

// approvalLinksTx reads every approval link in the schema q sees, once per
// table and column, in table and column order.
func approvalLinksTx(ctx context.Context, q execer) ([]approvalLink, error) {
	links, _, err := scanApprovalLinksTx(ctx, q)
	return links, err
}

// scanApprovalLinksTx is approvalLinksTx, also giving how each link was
// found (every foreign key, and the name match if there is one).
func scanApprovalLinksTx(ctx context.Context, q execer) ([]approvalLink, map[approvalLink][]linkRef, error) {
	rows, err := q.QueryContext(ctx, approvalLinksSQL)
	if err != nil {
		return nil, nil, fmt.Errorf("store: list approval links: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var links []approvalLink
	refs := map[approvalLink][]linkRef{}
	for rows.Next() {
		var l approvalLink
		var r linkRef
		if err := rows.Scan(&l.Table, &l.Column, &r.table, &r.column); err != nil {
			return nil, nil, fmt.Errorf("store: list approval links: %w", err)
		}
		if _, seen := refs[l]; !seen {
			links = append(links, l)
		}
		refs[l] = append(refs[l], r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: list approval links: %w", err)
	}
	return links, refs, nil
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
			if g.matches(l) {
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

func (g approvalGate) matches(l approvalLink) bool {
	return strings.EqualFold(g.table, l.Table) && strings.EqualFold(g.column, l.Column)
}

// staleApprovalGates returns the registered gates whose table and column are
// not an approval link of the schema: a gate table renamed or dropped, or a
// misspelt column. Such a gate is refused, never read: SQLite takes an
// unknown double-quoted name for a string literal, so reading it would
// answer "not linked" and let a gated approval pass as ordinary.
func staleApprovalGates(links []approvalLink, gates []approvalGate) []approvalGate {
	var out []approvalGate
	for _, g := range gates {
		if !slices.ContainsFunc(links, g.matches) {
			out = append(out, g)
		}
	}
	return out
}

// CheckApprovalGateCoverage is the startup self-check (§3.9, "an
// unregistered table is found at start"): it runs the structural test's
// query against the live schema and refuses, naming each table, if any
// approval link is neither registered nor allowlisted, or if a registered
// gate is not an approval link of the schema. Open runs it after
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
	var problems []string
	if uncovered := uncoveredApprovalLinks(links, gates); len(uncovered) > 0 {
		names := make([]string, len(uncovered))
		for i, l := range uncovered {
			names[i] = l.String()
		}
		sort.Strings(names)
		problems = append(problems, fmt.Sprintf("%s refer to approvals but are neither a registered approval gate nor on the non-gating allowlist; an unregistered link would let a gated approval be decided as ordinary",
			strings.Join(names, ", ")))
	}
	if stale := staleApprovalGates(links, gates); len(stale) > 0 {
		names := make([]string, len(stale))
		for i, g := range stale {
			names[i] = g.table + "." + g.column
		}
		problems = append(problems, fmt.Sprintf("registered approval gates %s are not approval links of the schema; a gate that cannot be read would let its approvals be decided as ordinary",
			strings.Join(names, ", ")))
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("store: refusing to start (approval_gates.go): %s", strings.Join(problems, "; "))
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
	links, refs, err := scanApprovalLinksTx(ctx, tx)
	if err != nil {
		return "", true, err
	}
	for _, l := range uncoveredApprovalLinks(links, gates) {
		linked, err := approvalLinkedFromTx(ctx, tx, l, refs[l], approvalID)
		if err != nil {
			return "", true, err
		}
		if linked {
			return "", true, &unregisteredGateError{approvalID: approvalID, link: l}
		}
	}
	// A registered gate that is not a link of this schema cannot be read
	// (staleApprovalGates): refuse rather than call it unlinked.
	if stale := staleApprovalGates(links, gates); len(stale) > 0 {
		return "", true, fmt.Errorf("store: approval %d: registered gate %s.%s is not an approval link of the schema: %w",
			approvalID, stale[0].table, stale[0].column, ErrDecisionNeedsPermission)
	}

	var hit []approvalGate
	for _, g := range gates {
		l := approvalLink{Table: g.table, Column: g.column}
		linked, err := approvalLinkedFromTx(ctx, tx, l, nil, approvalID)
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

// approvalLinkedFromTx reports whether link l holds approvalID, given how
// it was found (refs; none for a registered gate's own column). The column
// is compared with the approval's id directly when it was found by name,
// by a foreign key into approvals, or by one into approval_resolutions,
// whose key is the approval id: so an open approval, which has no
// resolution row yet, is still found. Only a foreign key into
// approval_decisions holds another key (the referenced column, or the
// rowid its INTEGER PRIMARY KEY aliases), and it is followed to that row's
// approval_id. A link found more than one way is checked every way. The
// names come from the registry or the schema catalogue, never from a
// client, and are quoted as identifiers; every one has been checked against
// the scanned schema.
func approvalLinkedFromTx(ctx context.Context, tx execer, l approvalLink, refs []linkRef, approvalID int64) (bool, error) {
	var queries []string
	direct := len(refs) == 0
	for _, r := range refs {
		if r.table != "approval_decisions" {
			direct = true
			continue
		}
		key := "rowid"
		if r.column != "" {
			key = quoteIdent(r.column)
		}
		queries = append(queries, "SELECT 1 FROM "+quoteIdent(l.Table)+" x JOIN "+quoteIdent(r.table)+" r ON r."+key+" = x."+quoteIdent(l.Column)+
			" WHERE r.approval_id = ? LIMIT 1")
	}
	if direct {
		queries = append([]string{"SELECT 1 FROM " + quoteIdent(l.Table) + " WHERE " + quoteIdent(l.Column) + " = ? LIMIT 1"}, queries...)
	}
	for _, q := range queries {
		var one int
		err := tx.QueryRowContext(ctx, q, approvalID).Scan(&one)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			continue
		case err != nil:
			return false, fmt.Errorf("store: read %s of approval %d: %w", l, approvalID, err)
		}
		return true, nil
	}
	return false, nil
}

// quoteIdent quotes an SQL identifier.
func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

// auditUnregisteredGate writes the approval_gate_unregistered row for a
// decision refused by an *unregisteredGateError, after the deciding
// transaction has rolled back (an audit row written inside it would roll
// back with it). The row is written at most once per decider, approval and
// link: the insert and the check for an earlier matching row are one
// statement, so repeated attempts cannot flood the log. It returns err
// unchanged for any other error, and err joined with a failure to write the
// row, which still refuses and is logged, since the caller answers 403 and
// logs nothing.
func (s *Store) auditUnregisteredGate(ctx context.Context, principalID int64, err error) error {
	var ue *unregisteredGateError
	if !errors.As(err, &ue) {
		return err
	}
	actor, subject := principalActor(principalID), approvalSubject(ue.approvalID)
	detail := fmt.Sprintf("table=%s column=%s", ue.link.Table, ue.link.Column)
	actx := context.WithoutCancel(ctx)
	if aerr := s.writeInTurn(actx, func(db execer) error {
		_, _, err := insertAuditEvent(actx, db, auditRow{
			actor: actor, action: AuditApprovalGateUnregistered, subject: subject, detail: detail,
			at: time.Now(), once: true,
		})
		return err
	}); aerr != nil {
		slog.ErrorContext(ctx, "store: could not audit a decision refused for an unregistered approval gate",
			"approval_id", ue.approvalID, "table", ue.link.Table, "column", ue.link.Column, "error", aerr)
		return errors.Join(err, fmt.Errorf("store: append audit event %q: %w", AuditApprovalGateUnregistered, aerr))
	}
	return err
}
