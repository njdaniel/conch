package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Dual-identity audit (Permissions V2 B5e, issue #3149; ADR-010 amendment
// of 2026-12-19; docs/design/permissions-v2/03-design.md §5.0). An audit row
// whose actor is an agent also names the agent's sponsor, the human
// accountable for the act, in audit_events.sponsor as "principal:<id>"
// (schema.AuditEventV1.Sponsor). The value is the sponsor at the moment of
// the write, read by the inserting statement itself, so it is in the act's
// own transaction whenever the row is, and a later reassignment rewrites no
// history. A row whose actor is not an agent never carries one, nor does a
// row written before migration 83. The one row that brings its sponsor along is
// one that could not be written when it happened (AppendAuditEventLate): the
// sponsor is then the one of that moment.
//
// insertAuditEvent is the only code that writes audit_events
// (TestAuditInsertsGoThroughOneHelper fails on any other INSERT).

// auditSponsorMigrationNumber is the schema version auditSponsorMigration
// produces.
const auditSponsorMigrationNumber = 83

// auditSponsorMigration is migration 83 (issue #3149): the nullable sponsor
// column. Adding a column is not an UPDATE, so the append-only triggers of
// migration 1 are untouched; every existing row reads NULL, no sponsor.
var auditSponsorMigration = []string{
	`ALTER TABLE audit_events ADD COLUMN sponsor TEXT`,
}

// auditSponsorSQL is the sponsor of the agent whose id is ?6, as an audit
// row names it, or NULL when ?6 is NULL, names no agent or names an agent
// with no sponsor row. Constant SQL, never built from input.
const auditSponsorSQL = `(SELECT 'principal:' || s.sponsor_id FROM agent_sponsors s
	JOIN principals a ON a.id = s.agent_id
	WHERE s.agent_id = ?6 AND a.kind = 'agent')`

// insertAuditSQL writes one row; insertAuditOnceSQL writes it only when no
// row with the same actor, action, subject and detail exists, in the same
// statement, so repeated attempts cannot flood the log.
const (
	insertAuditSQL = `INSERT INTO audit_events (actor, action, subject, detail, created_at, sponsor)
	SELECT ?1, ?2, ?3, ?4, ?5, ` + auditSponsorSQL + `
	RETURNING id, sponsor`
	insertAuditOnceSQL = `INSERT INTO audit_events (actor, action, subject, detail, created_at, sponsor)
	SELECT ?1, ?2, ?3, ?4, ?5, ` + auditSponsorSQL + `
	WHERE NOT EXISTS (SELECT 1 FROM audit_events WHERE action = ?2 AND actor = ?1 AND subject = ?3 AND detail = ?4)
	RETURNING id, sponsor`
	// insertAuditLateSQL names principal ?7 as the sponsor, if ?6 is an agent.
	insertAuditLateSQL = `INSERT INTO audit_events (actor, action, subject, detail, created_at, sponsor)
	SELECT ?1, ?2, ?3, ?4, ?5, (SELECT 'principal:' || CAST(?7 AS INTEGER) FROM principals WHERE id = ?6 AND kind = 'agent')
	RETURNING id, sponsor`
)

// legacyInsertAuditSQL is the row as audit_events held it before migration
// 83, for a migration step that runs before it: it has no sponsor column, and
// before migration 79 no agent_sponsors either. No agent acts in a migration.
const legacyInsertAuditSQL = `INSERT INTO audit_events (actor, action, subject, detail, created_at)
	VALUES (?1, ?2, ?3, ?4, ?5) RETURNING id, NULL`

// migrationNumberKey carries, in the context of a migration step, the number
// of the migration it belongs to (migrationStepsByNumber).
type migrationNumberKey struct{}

func withMigrationNumber(ctx context.Context, n int) context.Context {
	return context.WithValue(ctx, migrationNumberKey{}, n)
}

// beforeAuditSponsor reports whether ctx is a step of a migration that runs
// before the sponsor column exists.
func beforeAuditSponsor(ctx context.Context) bool {
	n, ok := ctx.Value(migrationNumberKey{}).(int)
	return ok && n < auditSponsorMigrationNumber
}

// auditRow is one audit row to write. once asks for insertAuditOnceSQL.
// lateSponsor is the principal who was the agent's sponsor when the act
// happened, for a row written later; 0 is a row whose sponsor is read as it is
// written, as every other's is.
type auditRow struct {
	actor, action, subject, detail string
	at                             time.Time
	once                           bool
	lateSponsor                    int64
}

// insertAuditEvent writes row through q, a transaction or the database, and
// returns the row as written, sponsor included. written is false only for a
// once row that already existed, when nothing was written.
func insertAuditEvent(ctx context.Context, q execer, row auditRow) (ev AuditEvent, written bool, err error) {
	stmt := insertAuditSQL
	switch {
	case beforeAuditSponsor(ctx):
		if row.once {
			// No migration step writes a once row; refuse rather than
			// write one without its check.
			return AuditEvent{}, false, fmt.Errorf("store: append audit event %q: a once row in a migration before %d", row.action, auditSponsorMigrationNumber)
		}
		stmt = legacyInsertAuditSQL
	case row.once:
		stmt = insertAuditOnceSQL
	case row.lateSponsor != 0:
		stmt = insertAuditLateSQL
	}
	args := []any{row.actor, row.action, row.subject, row.detail, row.at.UnixMilli()}
	if stmt != legacyInsertAuditSQL {
		var agent any // NULL: the actor names no principal, so no sponsor
		if id, ok := auditActorPrincipal(row.actor); ok {
			agent = id
		}
		args = append(args, agent)
	}
	if stmt == insertAuditLateSQL {
		args = append(args, row.lateSponsor)
	}
	var id int64
	var sponsor sql.NullString
	switch err := q.QueryRowContext(ctx, stmt, args...).Scan(&id, &sponsor); {
	case row.once && errors.Is(err, sql.ErrNoRows):
		return AuditEvent{}, false, nil
	case err != nil:
		return AuditEvent{}, false, fmt.Errorf("store: append audit event %q: %w", row.action, err)
	}
	return AuditEvent{
		ID: id, Actor: row.actor, Action: row.action, Subject: row.subject, Detail: row.detail,
		CreatedAt: row.at, Sponsor: sponsor.String,
	}, true, nil
}

// auditActorPrincipal returns the id an actor "principal:<id>" names, in the
// plain decimal form the server writes. Any other actor ("system", a
// non-canonical spelling) names no principal and so carries no sponsor.
func auditActorPrincipal(actor string) (int64, bool) {
	digits, ok := strings.CutPrefix(actor, "principal:")
	if !ok || digits == "" || digits[0] == '0' || digits[0] == '+' || digits[0] == '-' {
		return 0, false
	}
	id, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != digits {
		return 0, false
	}
	return id, true
}
