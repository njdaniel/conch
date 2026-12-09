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

// The freeze of existing servers (Permissions V2 B1, issue #2674,
// docs/design/permissions-v2/03-design.md §4.2 and §9 row B1).
//
// This file is the migration alone, and it is held to one rule: it never
// reads the permission catalog, its defaults or its fixed cells from code
// that a later binary may change (schema.Permissions, Permission.Default,
// Permission.Fixed, the presets, or the store helpers built on them). It
// carries its own literal table, freezeB1Snapshot, which a test pins against
// the hand-written fixture pkg/schema/testdata/permissions-freeze-b1.json,
// and a source test checks this file imports nothing from pkg/schema. So
// what the migration writes is what the defaults were when B1 shipped,
// whatever a later build says.

// setupChoiceMigration is the schema version that adds the setup_choice
// table and freezes a server with history (issue #2674).
const setupChoiceMigration = 69

// auditPermissionsFrozen is schema.AuditActionPermissionsFrozen, written out
// here because this file does not import pkg/schema; a test checks the two
// agree.
const auditPermissionsFrozen = "permissions_frozen"

// setupChoiceTableStatements create the one-row setup_choice table (design
// §4.1, "Stored state"). The row says how the server's permissions began.
// No authorization check reads it: the cells stay authoritative.
//
//   - choice is pending, open, restricted or existing.
//   - chosen_by is the owner who chose open or restricted, and NULL for
//     pending and existing (no person chose those).
//   - chosen_at is when the choice was made or the server was frozen, and
//     NULL while pending.
var setupChoiceTableStatements = []string{
	`CREATE TABLE setup_choice (
	id        INTEGER PRIMARY KEY CHECK (id = 1),
	choice    TEXT    NOT NULL CHECK (choice IN ('pending', 'open', 'restricted', 'existing')),
	chosen_by INTEGER REFERENCES principals (id),
	chosen_at INTEGER,
	CHECK ((choice = 'pending') = (chosen_at IS NULL)),
	CHECK ((choice IN ('open', 'restricted')) = (chosen_by IS NOT NULL))
)`,
}

// freezeCell is one configurable cell of the permissions document and its
// default when B1 shipped.
type freezeCell struct {
	role       string
	permission string
	granted    bool
}

// freezeB1Snapshot is every configurable cell of the twelve permissions B1
// knows, with its default then, in catalog order, member before operator.
// Fixed cells (the member cell of the five operator-only permissions, and
// the operator cell of see_member_directory) are decided in code and never
// stored, so they are not here. These are literals on purpose: never edit
// them, and never replace them with a call into the catalog.
var freezeB1Snapshot = []freezeCell{
	{"member", "create_public_channels", true},
	{"operator", "create_public_channels", true},
	{"member", "create_private_channels", true},
	{"operator", "create_private_channels", true},
	{"member", "make_member_links", true},
	{"operator", "make_member_links", true},
	{"member", "see_member_directory", true},
	{"member", "use_voice", true},
	{"operator", "use_voice", true},
	{"member", "share_screen", true},
	{"operator", "share_screen", true},
	{"operator", "manage_members", true},
	{"operator", "act_as_members", true},
	{"operator", "manage_channels", true},
	{"operator", "change_server_settings", false},
	{"operator", "read_audit_log", false},
	{"member", "use_camera", true},
	{"operator", "use_camera", true},
}

// freezePermissions is the Go step of migration 69. On a database with
// history, by the test migrations 39 and 44 use (any principal, any audit
// row or any server setting), it:
//
//  1. stores an explicit role_permissions row for every cell of
//     freezeB1Snapshot that has none, at the snapshot's value, which is the
//     value the cell reads now. A cell that already has a row keeps it as it
//     is, so every cell reads after the migration exactly what it read
//     before;
//  2. records the setup choice existing, frozen now, chosen by nobody;
//  3. appends one permissions_frozen audit row, actor system, subject
//     server, detail revision=<n> (the revision, unchanged) then each cell
//     of the snapshot as <role>.<permission>=<value>, joined by ";".
//
// It does not move the revision and sends no event, because no cell's value
// changes. A database without history records pending and writes no cell:
// its cells read the defaults, the open choice, until the owner answers.
//
// An older binary refuses the migrated database (migrate, store.go), so a
// rollback restores the pre-upgrade backup (docs/deploy.md). The rows it
// writes equal what that older binary computed.
func freezePermissions(ctx context.Context, tx *sql.Tx) error {
	var history bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM principals) OR EXISTS (SELECT 1 FROM audit_events)
		     OR EXISTS (SELECT 1 FROM server_settings)`).Scan(&history); err != nil {
		return fmt.Errorf("read whether the database is new: %w", err)
	}
	if !history {
		if _, err := tx.ExecContext(ctx, `INSERT INTO setup_choice (id, choice) VALUES (1, 'pending')`); err != nil {
			return fmt.Errorf("record the setup choice pending: %w", err)
		}
		return nil
	}

	now := credentialNow().Truncate(time.Millisecond).UnixMilli()
	// The revision is read only to be recorded: it stays as it is. An absent
	// row reads 1, as readPermissionsRevisionTx reads it.
	revision := "1"
	switch err := tx.QueryRowContext(ctx,
		`SELECT value FROM server_settings WHERE key = 'permissions_revision'`).Scan(&revision); {
	case err == nil, errors.Is(err, sql.ErrNoRows):
	default:
		return fmt.Errorf("read the permissions revision: %w", err)
	}

	detail := make([]string, 0, len(freezeB1Snapshot)+1)
	detail = append(detail, "revision="+revision)
	for _, c := range freezeB1Snapshot {
		value := c.granted
		var stored int
		switch err := tx.QueryRowContext(ctx,
			`SELECT granted FROM role_permissions WHERE role = ? AND permission = ?`, c.role, c.permission).Scan(&stored); {
		case err == nil:
			// A stored row is what the cell reads, and it is kept as it is.
			value = stored == 1
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES (?, ?, ?, ?)`,
				c.role, c.permission, boolInt(c.granted), now); err != nil {
				return fmt.Errorf("freeze %s.%s: %w", c.role, c.permission, err)
			}
		default:
			return fmt.Errorf("read %s.%s: %w", c.role, c.permission, err)
		}
		detail = append(detail, c.role+"."+c.permission+"="+strconv.FormatBool(value))
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO setup_choice (id, choice, chosen_at) VALUES (1, 'existing', ?)`, now); err != nil {
		return fmt.Errorf("record the setup choice existing: %w", err)
	}
	return appendAuditEventTx(ctx, tx, systemActor, auditPermissionsFrozen, "server", strings.Join(detail, ";"), time.UnixMilli(now))
}
