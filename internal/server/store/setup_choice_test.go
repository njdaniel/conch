package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// The setup choice and the freeze of existing servers (Permissions V2 B1,
// issue #2674, docs/design/permissions-v2/03-design.md §4.1, §4.2, §9 row
// B1, and the B1 criteria 1 to 4 and 6).

// The principals the freeze tests seed, one of each kind whose answers
// could differ: an owner, an operator, an operator whose voice is braked,
// a member, a member whose invites are braked, a member whose voice is
// braked, a disabled member and a hidden one.
const freezePeople = `INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, disabled_at, hidden_at, created_at) VALUES
	(1, 'human', 'owner', 'owner', 'owner', 'operator', 1, 1, 0, NULL, NULL, 1),
	(2, 'human', 'operator-1', 'operator-1', 'operator-1', 'operator', 0, 1, 1, NULL, NULL, 2),
	(3, 'human', 'operator-2', 'operator-2', 'operator-2', 'operator', 0, 0, 1, NULL, NULL, 3),
	(4, 'human', 'member-1', 'member-1', 'member-1', 'member', 0, 1, 1, NULL, NULL, 4),
	(5, 'human', 'member-2', 'member-2', 'member-2', 'member', 0, 1, 0, NULL, NULL, 5),
	(6, 'human', 'member-3', 'member-3', 'member-3', 'member', 0, 0, 1, NULL, NULL, 6),
	(7, 'human', 'member-4', 'member-4', 'member-4', 'member', 0, 1, 1, 7, NULL, 7),
	(8, 'human', 'member-5', 'member-5', 'member-5', 'member', 0, 1, 1, 8, 9, 8)`

// freezeAgentsAndGuest seeds an agent with no manifest, an AI administrator
// (an agent whose manifest grants the five agent-grantable permissions) and
// a guest on a live visit (schema 43 and later).
var freezeAgentsAndGuest = []string{
	`INSERT INTO principals (id, kind, name, name_key, name_skel, role, owner, voice_allowed, may_invite, created_at) VALUES
		(9, 'agent', 'bot', 'bot', 'bot', 'member', 0, 1, 0, 9),
		(10, 'agent', 'ai-admin', 'ai-admin', 'ai-admin', 'member', 0, 1, 0, 10),
		(11, 'human', 'guest-1', 'guest-1', 'guest-1', 'member', 0, 1, 0, 11)`,
	`INSERT INTO agent_manifests (principal_id, display_name, tier, capabilities, channels, rate_limits, permissions, admin, created_at, updated_at)
		VALUES (10, 'ai-admin', 'A', '["messages.read","admin.act"]', '[]', '[]',
			'["manage_members","manage_channels","make_member_links","change_server_settings","read_audit_log"]',
			'{"approval_channel_id":1}', 10, 10)`,
	`INSERT INTO guest_visits (principal_id, handle, origin, state, started_at, expires_at, idle_ms)
		VALUES (11, 'guest-1', 'address', 'active', 11, 99999999999999, 3600000)`,
}

// personalCells is what PUT /v1/permissions with the personal preset
// stores on a server at the defaults: the member cells it turns off.
const personalCells = `INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
	('member', 'create_public_channels', 0, 20), ('member', 'create_private_channels', 0, 20),
	('member', 'make_member_links', 0, 20), ('member', 'see_member_directory', 0, 20)`

// storeAtVersion opens the database at path with migrations applied up to
// and including version v only: a server of an older build, on which the
// store's reads that predate v work as they did.
func storeAtVersion(t *testing.T, path string, v int) *Store {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{db: db, avatarAttemptSlot: make(chan struct{}, 1), writeTurn: newWriteTurn(), writeTurnWait: writeTurnWait}
	advanceStore(t, s, v)
	return s
}

// advanceStore applies the migrations past s's version up to and including v.
func advanceStore(t *testing.T, s *Store, v int) {
	t.Helper()
	ctx := context.Background()
	var cur int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&cur); err != nil {
		t.Fatal(err)
	}
	for i := cur; i < v; i++ {
		if err := s.applyMigration(ctx, i); err != nil {
			t.Fatalf("migration %d: %v", i+1, err)
		}
	}
}

// permissionAnswers is every answer the freeze must keep: for each
// principal id, each permission of the catalog, asked as a direct request
// and as one the admin door dispatched (an AI administrator's grant counts
// only there), and each cell of the document as it reads.
type permissionAnswers struct {
	held  map[string]bool
	cells map[permissionCell]bool
}

// A database from before migration 82 has no agent sponsors, and its
// answers are read by the rule of its time (heldBeforeSponsors).
func readPermissionAnswers(t *testing.T, s *Store, ids []int64) permissionAnswers {
	t.Helper()
	out := permissionAnswers{held: map[string]bool{}, cells: map[permissionCell]bool{}}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	for _, dispatched := range []bool{false, true} {
		ctx := context.Background()
		if dispatched {
			ctx = WithAdminDispatch(ctx)
		}
		for _, id := range ids {
			for _, perm := range schema.Permissions {
				ok, err := permittedTx(ctx, s.db, id, perm)
				if version < agentSponsorsMigrationNumber {
					ok, err = heldBeforeSponsors(ctx, s, id, perm)
				}
				if err != nil {
					t.Fatalf("permittedTx(%d, %s): %v", id, perm, err)
				}
				out.held[strconv.FormatBool(dispatched)+"/"+strconv.FormatInt(id, 10)+"/"+string(perm)] = ok
			}
		}
	}
	d, err := readPermissionDocTx(context.Background(), s.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, perm := range schema.Permissions {
		for _, r := range permissionColumns {
			out.cells[permissionCell{r, perm}] = d.cell(r, perm)
		}
	}
	return out
}

// frozenRow is one role_permissions row as stored, with when.
type frozenRow struct {
	granted   int
	updatedAt int64
}

func frozenRows(t *testing.T, s *Store) map[permissionCell]frozenRow {
	t.Helper()
	rows, err := s.db.Query("SELECT role, permission, granted, updated_at FROM role_permissions")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	out := map[permissionCell]frozenRow{}
	for rows.Next() {
		var role, perm string
		var r frozenRow
		if err := rows.Scan(&role, &perm, &r.granted, &r.updatedAt); err != nil {
			t.Fatal(err)
		}
		out[permissionCell{schema.PermissionRole(role), schema.Permission(perm)}] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// auditRowsOf returns s's audit rows with action, in id order. It reads the
// columns every schema has, not through ListAuditEvents, so it
// serves the migration tests of a store held before migration 80 (the
// sponsor column, issue #3149).
func auditRowsOf(t *testing.T, s *Store, action string) []AuditEvent {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, actor, action, subject, detail, created_at FROM audit_events
		WHERE action = ? ORDER BY id`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []AuditEvent
	for rows.Next() {
		var e AuditEvent
		var at int64
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.Subject, &e.Detail, &at); err != nil {
			t.Fatal(err)
		}
		e.CreatedAt = time.UnixMilli(at)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestFreezeMigration (B1 criteria 1 and 2): on a database from the schema
// before, with history, migration 69 changes no principal's answer to any
// permission, and no cell's value; stores every configurable cell as it
// read; records existing; writes one permissions_frozen row listing the
// cells; and keeps the revision. Reopening changes nothing more.
func TestFreezeMigration(t *testing.T) {
	people := []int64{1, 2, 3, 4, 5, 6, 7, 8}
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	for _, tt := range []struct {
		name string
		// at is the schema version the seed is written at; the database is
		// then brought to setupChoiceMigration-1 before the answers are read.
		at   int
		seed []string
		ids  []int64
	}{
		{"all defaults", setupChoiceMigration - 1, []string{freezePeople}, people},
		{"custom cells", setupChoiceMigration - 1, []string{freezePeople,
			`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
				('member', 'create_public_channels', 0, 20), ('member', 'make_member_links', 0, 20),
				('operator', 'change_server_settings', 1, 20), ('operator', 'read_audit_log', 1, 20),
				('member', 'share_screen', 0, 20), ('operator', 'act_as_members', 0, 20)`,
			`INSERT INTO server_settings (key, value, updated_at) VALUES ('permissions_revision', '4', 20)`,
		}, people},
		{"personal applied", setupChoiceMigration - 1, []string{freezePeople, personalCells,
			`INSERT INTO server_settings (key, value, updated_at) VALUES ('permissions_revision', '2', 20)`,
		}, people},
		{"group applied", setupChoiceMigration - 1, []string{freezePeople, personalCells,
			`UPDATE role_permissions SET granted = 1, updated_at = 21`,
			`INSERT INTO server_settings (key, value, updated_at) VALUES ('permissions_revision', '3', 21)`,
		}, people},
		// Migration 44 stores the camera cells off on its way to 68.
		{"a server from before migration 44", cameraDefaultMigration - 1, []string{freezePeople}, people},
		{"an AI administrator and a guest", setupChoiceMigration - 1, append([]string{freezePeople}, freezeAgentsAndGuest...), everyone},
		// History but no principal: an audit row from before migration 44,
		// which therefore stores the camera off too, and a setting alone.
		{"history but no principal, from before migration 44", cameraDefaultMigration - 1, []string{
			`INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES ('system', 'server_started', 'server', '', 1)`,
		}, nil},
		{"history but no principal, a setting alone", setupChoiceMigration - 1, []string{
			`INSERT INTO server_settings (key, value, updated_at) VALUES ('server_name', 'conch.example', 1)`,
		}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "conch.db")
			old := storeAtVersion(t, path, tt.at)
			for _, stmt := range tt.seed {
				if _, err := old.db.Exec(stmt); err != nil {
					t.Fatalf("seed %q: %v", stmt, err)
				}
			}
			advanceStore(t, old, setupChoiceMigration-1)
			before := readPermissionAnswers(t, old, tt.ids)
			beforeRows := frozenRows(t, old)
			beforeRev, beforeRevAt, err := readPermissionsRevisionTx(ctx, old.db)
			if err != nil {
				t.Fatal(err)
			}
			beforeAudit := countRows(t, old, "audit_events")
			if slices.Contains(tt.ids, 10) {
				// The AI administrator's manifest is valid, or the case
				// would prove nothing about it.
				if ok, err := heldBeforeSponsors(WithAdminDispatch(ctx), old, 10, schema.PermManageMembers); err != nil || !ok {
					t.Fatalf("the AI administrator holds manage_members under the door = %v, %v; want true", ok, err)
				}
			}
			if err := old.db.Close(); err != nil {
				t.Fatal(err)
			}

			s := openTestStoreAt(t, path)
			check := func(pass int) {
				t.Helper()
				after := readPermissionAnswers(t, s, tt.ids)
				for k, want := range before.held {
					if got := after.held[k]; got != want {
						t.Errorf("pass %d: %s (dispatched/principal/permission) = %v after the freeze, %v before", pass, k, got, want)
					}
				}
				if !reflect.DeepEqual(after.cells, before.cells) {
					t.Errorf("pass %d: cells after = %v,\nbefore = %v", pass, after.cells, before.cells)
				}
				// Every configurable cell is stored, at the value it read;
				// a row that was stored is kept exactly.
				rows := frozenRows(t, s)
				if len(rows) != len(freezeB1Snapshot) {
					t.Errorf("pass %d: %d role_permissions rows, want %d", pass, len(rows), len(freezeB1Snapshot))
				}
				wantDetail := []string{"revision=" + strconv.FormatInt(beforeRev, 10)}
				for _, c := range freezeB1Snapshot {
					cell := permissionCell{schema.PermissionRole(c.role), schema.Permission(c.permission)}
					row, ok := rows[cell]
					if !ok || (row.granted == 1) != before.cells[cell] {
						t.Errorf("pass %d: stored %s.%s = %+v (%v), want %v", pass, c.role, c.permission, row, ok, before.cells[cell])
					}
					if was, ok := beforeRows[cell]; ok && was != row {
						t.Errorf("pass %d: %s.%s was stored as %+v, now %+v; want it kept", pass, c.role, c.permission, was, row)
					}
					wantDetail = append(wantDetail, c.role+"."+c.permission+"="+strconv.FormatBool(before.cells[cell]))
				}
				rev, revAt, err := readPermissionsRevisionTx(ctx, s.db)
				if err != nil || rev != beforeRev || !revAt.Equal(beforeRevAt) {
					t.Errorf("pass %d: revision %d at %v, %v; want %d at %v, unchanged", pass, rev, revAt, err, beforeRev, beforeRevAt)
				}
				choice, err := s.SetupChoice(ctx)
				if err != nil || choice.Choice != schema.SetupChoiceExisting || choice.ChosenBy != 0 || choice.ChosenAt.IsZero() {
					t.Errorf("pass %d: setup choice = %+v, %v; want existing, chosen by nobody, frozen at a time", pass, choice, err)
				}
				frozen := auditRowsOf(t, s, schema.AuditActionPermissionsFrozen)
				if len(frozen) != 1 || frozen[0].Actor != "system" || frozen[0].Subject != "server" ||
					frozen[0].Detail != strings.Join(wantDetail, ";") {
					t.Errorf("pass %d: permissions_frozen rows = %+v,\nwant one with %q", pass, frozen, strings.Join(wantDetail, ";"))
				}
				// No cell changed, so no permissions_changed: the freeze is
				// the one audit row the migration adds. Opening also runs
				// the later migrations, and the sponsor backfill (82)
				// writes its own row on a server with agents.
				backfilled := len(auditRowsOf(t, s, schema.AuditActionAgentSponsorsBackfilled))
				if n := countRows(t, s, "audit_events"); n != beforeAudit+1+backfilled {
					t.Errorf("pass %d: %d audit rows, want %d and the freeze", pass, n, beforeAudit)
				}
				if changed := auditRowsOf(t, s, AuditPermissionsChanged); len(changed) != 0 {
					t.Errorf("pass %d: permissions_changed rows %+v, want none", pass, changed)
				}
				doc, err := s.Permissions(ctx)
				if err != nil || doc.SetupChoice != schema.SetupChoiceExisting || doc.Revision != beforeRev {
					t.Errorf("pass %d: document setup choice %q, revision %d, %v; want existing, %d", pass, doc.SetupChoice, doc.Revision, err, beforeRev)
				}
			}
			check(1)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s = openTestStoreAt(t, path)
			check(2)
		})
	}
}

// TestFreshDatabaseStaysPending (B1 criterion 4): a database without
// history records pending, stores no cell and runs the defaults, for the
// people who arrive after it.
func TestFreshDatabaseStaysPending(t *testing.T) {
	ctx := context.Background()
	s := openFreshTestStore(t)
	choice, err := s.SetupChoice(ctx)
	if err != nil || choice != (SetupChoiceRecord{Choice: schema.SetupChoicePending}) {
		t.Fatalf("setup choice = %+v, %v; want pending, chosen by nobody, never", choice, err)
	}
	if n := countRows(t, s, "role_permissions"); n != 0 {
		t.Errorf("%d role_permissions rows, want none", n)
	}
	if n := countRows(t, s, "audit_events"); n != 0 {
		t.Errorf("%d audit rows, want none", n)
	}
	owner, _, _, err := s.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	op, err := s.CreatePrincipal(ctx, PrincipalHuman, "opal")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetRole(ctx, principalActor(owner.ID), owner.ID, op.ID, RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	member, err := s.CreatePrincipal(ctx, PrincipalHuman, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE principals SET may_invite = 1 WHERE id = ?`, member.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   int64
		role schema.PermissionRole
	}{{op.ID, schema.PermissionRoleOperator}, {member.ID, schema.PermissionRoleMember}} {
		for _, perm := range schema.Permissions {
			want := perm.Default(c.role)
			if fixed, v := perm.Fixed(c.role); fixed {
				want = v
			}
			for _, req := range perm.Requires() {
				want = want && req.Default(c.role)
			}
			if got, err := s.Permitted(ctx, c.id, perm); err != nil || got != want {
				t.Errorf("%s holds %s = %v, %v; want the default %v", c.role, perm, got, err, want)
			}
		}
	}
	doc, err := s.Permissions(ctx)
	if err != nil || doc.SetupChoice != schema.SetupChoicePending || doc.Preset != "" || doc.Revision != 1 {
		t.Errorf("document = setup choice %q, preset %q, revision %d, %v; want pending, none, 1", doc.SetupChoice, doc.Preset, doc.Revision, err)
	}
	// Still nothing stored: people arriving is not a choice.
	if n := countRows(t, s, "role_permissions"); n != 0 {
		t.Errorf("%d role_permissions rows after people arrived, want none", n)
	}
	if choice, err := s.SetupChoice(ctx); err != nil || choice.Choice != schema.SetupChoicePending {
		t.Errorf("setup choice after people arrived = %+v, %v; want pending", choice, err)
	}
}

// freezeFixtureFile is the hand-written fixture the literal snapshot is
// pinned against: not generated, and not computed by this binary.
const freezeFixtureFile = "../../../pkg/schema/testdata/permissions-freeze-b1.json"

// TestFreezeSnapshotIsLiteral (B1 criterion 3): the migration's table
// equals the checked-in fixture, cell for cell and in order.
func TestFreezeSnapshotIsLiteral(t *testing.T) {
	raw, err := os.ReadFile(freezeFixtureFile)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Migration   int      `json:"migration"`
		Permissions []string `json:"permissions"`
		Cells       []struct {
			Permission string `json:"permission"`
			Role       string `json:"role"`
			Granted    bool   `json:"granted"`
		} `json:"cells"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&fixture); err != nil {
		t.Fatalf("decode %s: %v", freezeFixtureFile, err)
	}
	if fixture.Migration != setupChoiceMigration {
		t.Errorf("fixture migration = %d, want %d", fixture.Migration, setupChoiceMigration)
	}
	if len(fixture.Permissions) != 12 {
		t.Errorf("fixture names %d permissions, want the twelve of B1", len(fixture.Permissions))
	}
	got := make([]freezeCell, 0, len(fixture.Cells))
	for _, c := range fixture.Cells {
		if !slices.Contains(fixture.Permissions, c.Permission) {
			t.Errorf("fixture cell %s.%s names a permission it does not list", c.Role, c.Permission)
		}
		got = append(got, freezeCell{role: c.Role, permission: c.Permission, granted: c.Granted})
	}
	if !reflect.DeepEqual(got, freezeB1Snapshot) {
		t.Errorf("freezeB1Snapshot = %+v,\nfixture = %+v", freezeB1Snapshot, got)
	}
	if auditPermissionsFrozen != schema.AuditActionPermissionsFrozen {
		t.Errorf("auditPermissionsFrozen = %q, schema says %q", auditPermissionsFrozen, schema.AuditActionPermissionsFrozen)
	}
	if n := slices.Index(MigrationNames(), "setup_choice") + 1; n != setupChoiceMigration {
		t.Errorf("setup_choice is migration %d, setupChoiceMigration says %d", n, setupChoiceMigration)
	}
}

// TestFreezeMigrationSourceIsLiteral (B1 criterion 3): the migration's file
// reads nothing a later binary may change. It imports nothing from
// pkg/schema, and names neither the catalog, its defaults, its fixed cells
// or presets, nor a store helper built on them.
func TestFreezeMigrationSourceIsLiteral(t *testing.T) {
	const file = "setup_choice_migration.go"
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, imp := range f.Imports {
		if strings.Contains(imp.Path.Value, "pkg/schema") {
			t.Errorf("%s imports %s; the freeze must carry its own literals", file, imp.Path.Value)
		}
	}
	banned := map[string]bool{
		"Permissions": true, "Default": true, "Fixed": true, "Requires": true, "OperatorOnly": true,
		"Vocabularies": true, "presets": true, "matchedPreset": true,
		"permissionDoc": true, "readPermissionDocTx": true, "principalHolds": true,
		"presetCells": true, "permissionsDocumentTx": true, "permittedTx": true, "cellChanges": true,
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && banned[id.Name] {
			t.Errorf("%s names %s; the freeze must not read the catalog or its defaults", file, id.Name)
		}
		return true
	})
}

// setChoice stores choice as the row would hold it, past the store's own
// write, for the tests that flip it.
func setChoice(t *testing.T, s *Store, choice schema.SetupChoice, by int64) {
	t.Helper()
	var chosenBy, chosenAt any
	switch choice {
	case schema.SetupChoiceOpen, schema.SetupChoiceRestricted:
		chosenBy, chosenAt = by, int64(100)
	case schema.SetupChoiceExisting:
		chosenAt = int64(100)
	}
	if _, err := s.db.Exec(`UPDATE setup_choice SET choice = ?, chosen_by = ?, chosen_at = ? WHERE id = 1`,
		string(choice), chosenBy, chosenAt); err != nil {
		t.Fatalf("set the choice %s: %v", choice, err)
	}
}

// TestSetupChoiceDecidesNothing (B1 criterion 6): no authorization check
// reads setup_choice. Flipping it through all four values, on a frozen
// server and on a pending one, changes no answer of permittedTx for any
// principal, permission or context, and no cell.
func TestSetupChoiceDecidesNothing(t *testing.T) {
	everyone := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	frozen, _ := migrateTo(t, setupChoiceMigration-1, append([]string{freezePeople,
		`INSERT INTO role_permissions (role, permission, granted, updated_at) VALUES
			('member', 'see_member_directory', 0, 20), ('operator', 'read_audit_log', 1, 20)`,
	}, freezeAgentsAndGuest...))
	t.Cleanup(func() { _ = frozen.Close() })
	pending := openTestStore(t)
	for _, stmt := range append([]string{freezePeople}, freezeAgentsAndGuest...) {
		if _, err := pending.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name  string
		s     *Store
		start schema.SetupChoice
	}{
		{"a frozen server", frozen, schema.SetupChoiceExisting},
		{"a pending server", pending, schema.SetupChoicePending},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if c, err := tt.s.SetupChoice(context.Background()); err != nil || c.Choice != tt.start {
				t.Fatalf("setup choice = %+v, %v; want %s", c, err, tt.start)
			}
			want := readPermissionAnswers(t, tt.s, everyone)
			for _, choice := range []schema.SetupChoice{
				schema.SetupChoicePending, schema.SetupChoiceOpen, schema.SetupChoiceRestricted, schema.SetupChoiceExisting,
			} {
				setChoice(t, tt.s, choice, 1)
				got := readPermissionAnswers(t, tt.s, everyone)
				if !reflect.DeepEqual(got, want) {
					for k, v := range want.held {
						if got.held[k] != v {
							t.Errorf("setup choice %s: %s (dispatched/principal/permission) = %v, want %v", choice, k, got.held[k], v)
						}
					}
					if !reflect.DeepEqual(got.cells, want.cells) {
						t.Errorf("setup choice %s: cells = %v, want %v", choice, got.cells, want.cells)
					}
				}
				doc, err := tt.s.Permissions(context.Background())
				if err != nil || doc.SetupChoice != choice {
					t.Errorf("document setup choice = %q, %v; want %s, reported as stored", doc.SetupChoice, err, choice)
				}
			}
		})
	}
}

// recordChoice runs recordSetupChoiceTx in its own IMMEDIATE transaction,
// as B1b's route will inside its own.
func recordChoice(s *Store, choice schema.SetupChoice, by int64, now time.Time) error {
	return s.withImmediateTx(context.Background(), func(tx execer) error {
		return recordSetupChoiceTx(context.Background(), tx, choice, by, now)
	})
}

// TestRecordSetupChoice: the store's write records an owner's choice only
// while the choice is pending, once, and refuses what an owner cannot
// choose. It writes nothing else.
func TestRecordSetupChoice(t *testing.T) {
	at := time.Date(2026, 12, 9, 9, 0, 0, 123456789, time.UTC)
	for _, tt := range []struct {
		name    string
		start   schema.SetupChoice
		choice  schema.SetupChoice
		by      int64
		wantErr error
		want    SetupChoiceRecord
	}{
		{"open on a pending server", schema.SetupChoicePending, schema.SetupChoiceOpen, 1, nil,
			SetupChoiceRecord{Choice: schema.SetupChoiceOpen, ChosenBy: 1, ChosenAt: at.Truncate(time.Millisecond)}},
		{"restricted on a pending server", schema.SetupChoicePending, schema.SetupChoiceRestricted, 2, nil,
			SetupChoiceRecord{Choice: schema.SetupChoiceRestricted, ChosenBy: 2, ChosenAt: at.Truncate(time.Millisecond)}},
		{"a server already open", schema.SetupChoiceOpen, schema.SetupChoiceRestricted, 1, ErrSetupAlreadyChosen,
			SetupChoiceRecord{Choice: schema.SetupChoiceOpen, ChosenBy: 1, ChosenAt: time.UnixMilli(100)}},
		{"a server already restricted", schema.SetupChoiceRestricted, schema.SetupChoiceRestricted, 1, ErrSetupAlreadyChosen,
			SetupChoiceRecord{Choice: schema.SetupChoiceRestricted, ChosenBy: 1, ChosenAt: time.UnixMilli(100)}},
		{"a frozen server", schema.SetupChoiceExisting, schema.SetupChoiceOpen, 1, ErrSetupAlreadyChosen,
			SetupChoiceRecord{Choice: schema.SetupChoiceExisting, ChosenAt: time.UnixMilli(100)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			if _, err := s.db.Exec(freezePeople); err != nil {
				t.Fatal(err)
			}
			setChoice(t, s, tt.start, 1)
			if err := recordChoice(s, tt.choice, tt.by, at); !errors.Is(err, tt.wantErr) {
				t.Fatalf("record %s = %v, want %v", tt.choice, err, tt.wantErr)
			}
			got, err := s.SetupChoice(context.Background())
			if err != nil || got.Choice != tt.want.Choice || got.ChosenBy != tt.want.ChosenBy || !got.ChosenAt.Equal(tt.want.ChosenAt) {
				t.Errorf("setup choice = %+v, %v; want %+v", got, err, tt.want)
			}
			if n := countRows(t, s, "role_permissions") + countRows(t, s, "audit_events"); n != 0 {
				t.Errorf("%d cell and audit rows, want none: recording the choice writes nothing else", n)
			}
		})
	}
	for _, tt := range []struct {
		name   string
		choice schema.SetupChoice
		by     int64
	}{
		{"pending is not a choice", schema.SetupChoicePending, 1},
		{"existing is the migration's", schema.SetupChoiceExisting, 1},
		{"an unknown choice", "private", 1},
		{"nobody chose", schema.SetupChoiceOpen, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := openTestStore(t)
			if _, err := s.db.Exec(freezePeople); err != nil {
				t.Fatal(err)
			}
			if err := recordChoice(s, tt.choice, tt.by, at); err == nil || errors.Is(err, ErrSetupAlreadyChosen) {
				t.Fatalf("record %q by %d = %v, want a refusal of the arguments", tt.choice, tt.by, err)
			}
			if got, err := s.SetupChoice(context.Background()); err != nil || got.Choice != schema.SetupChoicePending {
				t.Errorf("setup choice = %+v, %v; want pending, unchanged", got, err)
			}
		})
	}
}

// Two writes racing on a pending server (open and open, open and
// restricted): exactly one records its choice, the other is refused.
func TestRecordSetupChoiceRace(t *testing.T) {
	for _, pair := range [][2]schema.SetupChoice{
		{schema.SetupChoiceOpen, schema.SetupChoiceOpen},
		{schema.SetupChoiceOpen, schema.SetupChoiceRestricted},
	} {
		t.Run(string(pair[0])+"/"+string(pair[1]), func(t *testing.T) {
			for round := range 5 {
				s := openTestStore(t)
				if _, err := s.db.Exec(freezePeople); err != nil {
					t.Fatal(err)
				}
				var wg sync.WaitGroup
				errs := make([]error, 2)
				start := make(chan struct{})
				for i, choice := range pair {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						errs[i] = recordChoice(s, choice, int64(i+1), time.Now())
					}()
				}
				close(start)
				wg.Wait()
				won := -1
				for i, err := range errs {
					switch {
					case err == nil && won == -1:
						won = i
					case errors.Is(err, ErrSetupAlreadyChosen):
					default:
						t.Fatalf("round %d: write %d = %v", round, i, err)
					}
				}
				if won == -1 {
					t.Fatalf("round %d: both writes refused", round)
				}
				got, err := s.SetupChoice(context.Background())
				if err != nil || got.Choice != pair[won] || got.ChosenBy != int64(won+1) {
					t.Errorf("round %d: setup choice = %+v, %v; want write %d's", round, got, err, won)
				}
			}
		})
	}
}

// A database whose setup_choice row was removed by hand is not guessed at:
// the read fails, and the write is refused, writing nothing.
func TestSetupChoiceMissingRow(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec(freezePeople); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM setup_choice`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.SetupChoice(context.Background()); err == nil {
		t.Errorf("setup choice = %+v, want an error for the missing row", got)
	}
	if err := recordChoice(s, schema.SetupChoiceOpen, 1, time.Now()); !errors.Is(err, ErrSetupAlreadyChosen) {
		t.Errorf("record on a missing row = %v, want ErrSetupAlreadyChosen", err)
	}
	if n := countRows(t, s, "setup_choice"); n != 0 {
		t.Errorf("%d setup_choice rows, want none written", n)
	}
}
