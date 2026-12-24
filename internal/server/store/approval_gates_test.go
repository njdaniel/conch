package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// TestEveryApprovalLinkIsAGate is the structural test of issue #2672
// (permissions-v2 03-design §3.9): every table with a foreign key to
// approvals(id), and every column named approval_id or ending in
// _approval_id with or without one, is a registered gate or on the
// non-gating allowlist. The negative cases add a link of each kind to a test
// schema and require it to be caught.
func TestEveryApprovalLinkIsAGate(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		ddl  []string
		want []string // uncovered links, table.column
	}{
		{name: "today's schema is covered"},
		{
			name: "a table with a foreign key to approvals",
			ddl:  []string{`CREATE TABLE rogue_requests (id INTEGER PRIMARY KEY, request INTEGER REFERENCES approvals (id))`},
			want: []string{"rogue_requests.request"},
		},
		{
			name: "a bare foo_approval_id column with no foreign key",
			ddl:  []string{`ALTER TABLE channels ADD COLUMN foo_approval_id INTEGER`},
			want: []string{"channels.foo_approval_id"},
		},
		{
			name: "a bare approval_id column with no foreign key",
			ddl:  []string{`CREATE TABLE rogue_links (id INTEGER PRIMARY KEY, approval_id INTEGER)`},
			want: []string{"rogue_links.approval_id"},
		},
		{
			name: "a second approval column on a registered gate table",
			ddl:  []string{`ALTER TABLE admin_actions ADD COLUMN other_approval_id INTEGER`},
			want: []string{"admin_actions.other_approval_id"},
		},
		{
			name: "a second approval column on an allowlisted table",
			ddl:  []string{`ALTER TABLE approval_decisions ADD COLUMN Prior_Approval_ID INTEGER`},
			want: []string{"approval_decisions.Prior_Approval_ID"},
		},
		{
			// pragma_table_info omits generated columns; the scan reads
			// pragma_table_xinfo.
			name: "generated approval columns, virtual and stored",
			ddl: []string{`CREATE TABLE gen_links (id INTEGER PRIMARY KEY, raw INTEGER,
				foo_approval_id INTEGER GENERATED ALWAYS AS (raw) VIRTUAL,
				approval_id INTEGER GENERATED ALWAYS AS (raw) STORED)`},
			want: []string{"gen_links.approval_id", "gen_links.foo_approval_id"},
		},
		{
			name: "a foreign key into approval_resolutions",
			ddl:  []string{`CREATE TABLE resolution_effects (id INTEGER PRIMARY KEY, resolution INTEGER REFERENCES approval_resolutions (approval_id))`},
			want: []string{"resolution_effects.resolution"},
		},
		{
			name: "a foreign key into approval_decisions",
			ddl:  []string{`CREATE TABLE decision_effects (id INTEGER PRIMARY KEY, decision INTEGER REFERENCES approval_decisions)`},
			want: []string{"decision_effects.decision"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			for _, stmt := range tc.ddl {
				if _, err := s.db.ExecContext(ctx, stmt); err != nil {
					t.Fatalf("%s: %v", stmt, err)
				}
			}
			links, err := approvalLinksTx(ctx, s.db)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, l := range uncoveredApprovalLinks(links, approvalGates) {
				got = append(got, l.String())
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("uncovered approval links = %v, want %v", got, tc.want)
			}
			if tc.ddl == nil {
				// Today's schema has exactly the five known links.
				wantLinks := []approvalLink{
					{Table: "admin_actions", Column: "approval_id"},
					{Table: "agent_scope_requests", Column: "approval_id"},
					{Table: "approval_decisions", Column: "approval_id"},
					{Table: "approval_resolutions", Column: "approval_id"},
					{Table: "member_link_requests", Column: "approval_id"},
				}
				if !slices.Equal(links, wantLinks) {
					t.Errorf("approval links of today's schema = %v, want %v", links, wantLinks)
				}
				// Every registered gate and every allowlist entry is a real
				// link of today's schema, and each allowlist entry says why.
				for _, g := range approvalGates {
					if !slices.Contains(links, approvalLink{Table: g.table, Column: g.column}) {
						t.Errorf("registered gate %s.%s is not an approval link of the schema", g.table, g.column)
					}
				}
				for l, reason := range nonGatingApprovalLinks {
					if !slices.Contains(links, l) {
						t.Errorf("allowlisted %s is not an approval link of the schema", l)
					}
					if strings.TrimSpace(reason) == "" {
						t.Errorf("allowlisted %s gives no reason", l)
					}
				}
			}
		})
	}
}

// TestAgentScopeRequestGateRegistered (issue #3151): agent_scope_requests is
// a registered gate, so the structural scan and the startup check pass with
// it, and both fail, naming it, when the registry leaves it out.
func TestAgentScopeRequestGateRegistered(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	links, err := approvalLinksTx(ctx, s.db)
	if err != nil {
		t.Fatal(err)
	}
	without := slices.DeleteFunc(slices.Clone(approvalGates), func(g approvalGate) bool { return g.table == "agent_scope_requests" })
	if len(without) != len(approvalGates)-1 {
		t.Fatalf("agent_scope_requests is not in the registry: %v", ApprovalGateTables())
	}
	for _, tt := range []struct {
		name    string
		gates   []approvalGate
		wantErr bool
	}{
		{"registered", approvalGates, false},
		{"left out of the registry", without, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, l := range uncoveredApprovalLinks(links, tt.gates) {
				got = append(got, l.String())
			}
			want := []string(nil)
			if tt.wantErr {
				want = []string{"agent_scope_requests.approval_id"}
			}
			if !slices.Equal(got, want) {
				t.Errorf("uncovered = %v, want %v", got, want)
			}
			err := checkApprovalGateCoverage(ctx, s.db, tt.gates)
			if (err != nil) != tt.wantErr || (err != nil && !strings.Contains(err.Error(), "agent_scope_requests.approval_id")) {
				t.Errorf("startup check = %v, want error %v naming the table", err, tt.wantErr)
			}
		})
	}
	// The gate resolves to manage_members, and it names parties.
	for _, g := range approvalGates {
		if g.table != "agent_scope_requests" {
			continue
		}
		if perm, err := g.permission(ctx, s, s.db, 1); err != nil || perm != schema.PermManageMembers {
			t.Errorf("permission = %q, %v; want manage_members", perm, err)
		}
		if g.parties == nil {
			t.Error("the gate names no parties: its sponsor clause would not run")
		}
	}
}

// TestApprovalGateStartupSelfCheck: Open refuses a database whose schema has
// an approval link outside the registry and the allowlist, and names the
// table; today's schema opens.
func TestApprovalGateStartupSelfCheck(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		ddl     string
		wantErr string // "" opens
	}{
		{name: "today's schema opens"},
		{name: "an unregistered table with a foreign key", ddl: `CREATE TABLE rogue_requests (id INTEGER PRIMARY KEY, request INTEGER REFERENCES approvals (id))`, wantErr: "rogue_requests.request"},
		{name: "an unregistered approval_id column", ddl: `ALTER TABLE channels ADD COLUMN foo_approval_id INTEGER`, wantErr: "channels.foo_approval_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conch.db")
			s, err := Open(ctx, path)
			if err != nil {
				t.Fatalf("first Open: %v", err)
			}
			if tc.ddl != "" {
				if _, err := s.db.ExecContext(ctx, tc.ddl); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(ctx, path)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("reopen: %v", err)
				}
				_ = s.Close()
				return
			}
			if err == nil {
				_ = s.Close()
				t.Fatal("reopen succeeded; want refused")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("reopen error = %v; want it to name %s", err, tc.wantErr)
			}
		})
	}
}

// ordinaryApproval raises an approval in f.admin that gates nothing,
// requested by the human requester.
func (f *aiAdminFixture) ordinaryApproval(t *testing.T, requester int64) Approval {
	t.Helper()
	now := time.Now()
	a, err := f.s.CreateApproval(context.Background(), ApprovalParams{
		RequesterID: requester, ChannelID: f.admin.ID, Title: "t", Body: "b",
		Options:  []schema.Option{{ID: "yes", Label: "Yes", Kind: schema.OptionKindApprove}, {ID: "no", Label: "No", Kind: schema.OptionKindReject}},
		Deadline: now.Add(time.Hour), GraceDeadline: now.Add(2 * time.Hour), Quorum: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestApprovalGateResolution covers the registry walk of
// requiredDecisionPermissionTx (issue #2672): ordinary stays ordinary, one
// gate gives its permission, and every case it cannot resolve to exactly
// one permission is refused, never treated as ordinary.
func TestApprovalGateResolution(t *testing.T) {
	ctx := context.Background()
	secondGate := approvalGate{table: "second_gate", column: "approval_id",
		permission: func(context.Context, *Store, execer, int64) (schema.Permission, error) {
			return schema.PermManageMembers, nil
		}}
	badGate := approvalGate{table: "second_gate", column: "approval_id",
		permission: func(context.Context, *Store, execer, int64) (schema.Permission, error) {
			return "no_such_permission", nil
		}}
	cases := []struct {
		name      string
		gated     bool                                  // raise a gated (admin_actions) approval, not an ordinary one
		setup     func(t *testing.T, f *aiAdminFixture) // before resolving
		linkSec   bool                                  // also link the approval from second_gate
		gates     []approvalGate                        // nil: the registry
		wantPerm  schema.Permission
		wantGated bool
		wantErr   error
	}{
		{name: "no gate row is ordinary"},
		{name: "an admin_actions row gives its action's permission", gated: true, wantPerm: schema.PermManageMembers, wantGated: true},
		{
			name: "no resolver registered", gated: true, wantGated: true, wantErr: ErrDecisionNeedsPermission,
			setup: func(_ *testing.T, f *aiAdminFixture) { f.s.adminActionPermission = nil },
		},
		{
			name: "an unmapped action", gated: true, wantGated: true, wantErr: ErrDecisionNeedsPermission,
			setup: func(_ *testing.T, f *aiAdminFixture) {
				f.s.OnAdminActionPermission(func(string) (schema.Permission, bool) { return "", false })
			},
		},
		{
			name: "a resolver naming no valid permission", gated: true, wantGated: true, wantErr: ErrDecisionNeedsPermission,
			setup: func(_ *testing.T, f *aiAdminFixture) {
				f.s.OnAdminActionPermission(func(string) (schema.Permission, bool) { return "no_such_permission", true })
			},
		},
		{name: "linked from two gate tables", gated: true, linkSec: true, gates: append(slices.Clone(approvalGates), secondGate), wantGated: true, wantErr: ErrDecisionNeedsPermission},
		{name: "a gate naming no valid permission", linkSec: true, gates: append(slices.Clone(approvalGates), badGate), wantGated: true, wantErr: ErrDecisionNeedsPermission},
		{name: "the second gate alone gives its permission", linkSec: true, gates: append(slices.Clone(approvalGates), secondGate), wantPerm: schema.PermManageMembers, wantGated: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			if _, err := f.s.db.ExecContext(ctx, `CREATE TABLE second_gate (approval_id INTEGER PRIMARY KEY REFERENCES approvals (id))`); err != nil {
				t.Fatal(err)
			}
			var a Approval
			if tc.gated {
				a = f.gatedApproval(t, f.agent.ID, 1)
			} else {
				a = f.ordinaryApproval(t, f.op.ID)
			}
			if tc.linkSec {
				if _, err := f.s.db.ExecContext(ctx, "INSERT INTO second_gate (approval_id) VALUES (?)", a.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, f)
			}
			gates := tc.gates
			if gates == nil {
				// The registry plus second_gate's table, so the unregistered
				// scan does not refuse every case here: that line has its own
				// test.
				gates = append(slices.Clone(approvalGates), approvalGate{table: "second_gate", column: "approval_id"})
			}
			var perm schema.Permission
			var gated bool
			err := f.s.withImmediateTx(ctx, func(tx execer) error {
				var err error
				perm, gated, err = f.s.resolveApprovalGateTx(ctx, tx, gates, a.ID)
				return err
			})
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("err = %v", err)
			}
			if perm != tc.wantPerm || gated != tc.wantGated {
				t.Errorf("perm, gated = %q, %v; want %q, %v", perm, gated, tc.wantPerm, tc.wantGated)
			}
		})
	}
}

// TestApprovalGateRegistryKeepsDecisions pins that the registry changed no
// existing decision (issue #2672): an ordinary approval is decided by its
// own requester and by any can_decide holder, as on main, and a gated one
// keeps the #2287 rules through the registry.
func TestApprovalGateRegistryKeepsDecisions(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		decide  func(t *testing.T, f *aiAdminFixture) (bool, error) // resolved, err
		wantErr error
	}{
		{name: "the requester decides their own ordinary approval", decide: func(t *testing.T, f *aiAdminFixture) (bool, error) {
			f.seatDecider(t, f.alice.ID)
			a := f.ordinaryApproval(t, f.alice.ID)
			_, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.alice.ID, "yes", "mine")
			return res != nil, err
		}},
		{name: "a member without any catalog permission decides an ordinary approval", decide: func(t *testing.T, f *aiAdminFixture) (bool, error) {
			f.seatDecider(t, f.alice.ID)
			a := f.ordinaryApproval(t, f.op.ID)
			_, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.alice.ID, "yes", "ok")
			return res != nil, err
		}},
		{name: "a gated approval still needs its permission", wantErr: ErrDecisionNeedsPermission, decide: func(t *testing.T, f *aiAdminFixture) (bool, error) {
			f.seatDecider(t, f.alice.ID)
			a := f.gatedApproval(t, f.agent.ID, 1)
			_, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.alice.ID, "run", "x")
			return res != nil, err
		}},
		{name: "a gated approval resolves for a holder", decide: func(t *testing.T, f *aiAdminFixture) (bool, error) {
			f.seatDecider(t, f.op.ID)
			a := f.gatedApproval(t, f.agent.ID, 1)
			_, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), a.ID, f.op.ID, "run", "x")
			return res != nil, err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			resolved, err := tc.decide(t, f)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("err = %v, want %v", err, tc.wantErr)
				}
				return
			}
			if err != nil || !resolved {
				t.Fatalf("resolved = %v, err = %v; want resolved", resolved, err)
			}
			var n int
			if err := f.s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_events WHERE action = ?", AuditApprovalGateUnregistered).Scan(&n); err != nil || n != 0 {
				t.Errorf("%s rows = %d, %v; want none", AuditApprovalGateUnregistered, n, err)
			}
		})
	}
}

// TestApprovalGateDecisionTimeFallback is the second line of §3.9: a table
// that links an approval, created after the store opened (so the startup
// check never saw it), makes a decision on that approval refuse with
// ErrDecisionNeedsPermission and write exactly one
// approval_gate_unregistered row naming the table. An approval it does not
// link decides as before.
func TestApprovalGateDecisionTimeFallback(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name   string
		ddl    string
		link   string // inserts a row linking approval ?
		detail string
	}{
		{
			name:   "a table with a foreign key",
			ddl:    `CREATE TABLE rogue_requests (id INTEGER PRIMARY KEY, request INTEGER REFERENCES approvals (id))`,
			link:   `INSERT INTO rogue_requests (request) VALUES (?)`,
			detail: "table=rogue_requests column=request",
		},
		{
			name:   "a bare _approval_id column",
			ddl:    `CREATE TABLE rogue_links (id INTEGER PRIMARY KEY, foo_approval_id INTEGER)`,
			link:   `INSERT INTO rogue_links (foo_approval_id) VALUES (?)`,
			detail: "table=rogue_links column=foo_approval_id",
		},
		{
			name:   "a stored generated approval_id column",
			ddl:    `CREATE TABLE gen_links (id INTEGER PRIMARY KEY, raw INTEGER, approval_id INTEGER GENERATED ALWAYS AS (raw) STORED)`,
			link:   `INSERT INTO gen_links (raw) VALUES (?)`,
			detail: "table=gen_links column=approval_id",
		},
		// A foreign key into approval_resolutions holds the approval's id:
		// an open approval has no resolution row, so the effect row is
		// written with foreign keys off, and must still be found.
		{
			name:   "a foreign key into approval_resolutions, no resolution row",
			ddl:    `CREATE TABLE resolution_effects (id INTEGER PRIMARY KEY, resolution INTEGER REFERENCES approval_resolutions (approval_id))`,
			link:   `PRAGMA foreign_keys = OFF; INSERT INTO resolution_effects (resolution) VALUES (?1); PRAGMA foreign_keys = ON`,
			detail: "table=resolution_effects column=resolution",
		},
		{
			name:   "an approval_id foreign key into approval_resolutions, no resolution row",
			ddl:    `CREATE TABLE resolution_effects (id INTEGER PRIMARY KEY, approval_id INTEGER REFERENCES approval_resolutions (approval_id))`,
			link:   `PRAGMA foreign_keys = OFF; INSERT INTO resolution_effects (approval_id) VALUES (?1); PRAGMA foreign_keys = ON`,
			detail: "table=resolution_effects column=approval_id",
		},
		{
			name:   "a foo_approval_id foreign key into approval_resolutions, no resolution row",
			ddl:    `CREATE TABLE resolution_effects (id INTEGER PRIMARY KEY, foo_approval_id INTEGER REFERENCES approval_resolutions (approval_id))`,
			link:   `PRAGMA foreign_keys = OFF; INSERT INTO resolution_effects (foo_approval_id) VALUES (?1); PRAGMA foreign_keys = ON`,
			detail: "table=resolution_effects column=foo_approval_id",
		},
		{
			name: "a foreign key into approval_decisions",
			ddl:  `CREATE TABLE decision_effects (id INTEGER PRIMARY KEY, decision INTEGER REFERENCES approval_decisions)`,
			link: `INSERT INTO approval_decisions (id, approval_id, principal_id, option_id, reason, created_at)
				SELECT 900, ?1, requester_id, 'no', 'r', 0 FROM approvals WHERE id = ?1;
				INSERT INTO decision_effects (decision) VALUES (900)`,
			detail: "table=decision_effects column=decision",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			f.seatDecider(t, f.owner.ID)
			linked := f.ordinaryApproval(t, f.op.ID)
			unlinked := f.ordinaryApproval(t, f.op.ID)
			if _, err := f.s.db.ExecContext(ctx, tc.ddl); err != nil {
				t.Fatal(err)
			}
			if _, err := f.s.db.ExecContext(ctx, tc.link, linked.ID); err != nil {
				t.Fatal(err)
			}

			// Even the owner is refused: an unregistered gate names no
			// permission anyone could hold. Repeated attempts write one row.
			for range 3 {
				if _, _, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), linked.ID, f.owner.ID, "yes", "x"); !errors.Is(err, ErrDecisionNeedsPermission) {
					t.Fatalf("decision on the linked approval: err = %v, want ErrDecisionNeedsPermission", err)
				}
			}
			if a, err := f.s.ApprovalByID(ctx, linked.ID); err != nil || a.State != schema.ApprovalStatePending {
				t.Fatalf("linked approval = %+v, %v; want pending", a, err)
			}
			rows, err := f.s.db.QueryContext(ctx, "SELECT actor, subject, detail FROM audit_events WHERE action = ?", AuditApprovalGateUnregistered)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for rows.Next() {
				var actor, subject, detail string
				if err := rows.Scan(&actor, &subject, &detail); err != nil {
					t.Fatal(err)
				}
				got = append(got, actor+" "+subject+" "+detail)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			_ = rows.Close()
			want := []string{principalActor(f.owner.ID) + " " + approvalSubject(linked.ID) + " " + tc.detail}
			if !slices.Equal(got, want) {
				t.Errorf("%s rows = %q, want %q", AuditApprovalGateUnregistered, got, want)
			}
			var decisions int
			if err := f.s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM audit_events WHERE action = ? AND subject = ?",
				AuditDecisionCast, approvalSubject(linked.ID)).Scan(&decisions); err != nil || decisions != 0 {
				t.Errorf("decision_cast rows for the refused decision = %d, %v; want none", decisions, err)
			}

			if _, res, err := f.s.CastMemberDecision(withoutDecidingCredential(ctx), unlinked.ID, f.owner.ID, "yes", "x"); err != nil || res == nil {
				t.Fatalf("decision on an approval the table does not link: res = %v, err = %v; want resolved", res, err)
			}
		})
	}
}

// TestUnregisteredGateErrorIsNeedsPermission pins the wire mapping: the
// refusal is ErrDecisionNeedsPermission to every caller.
func TestUnregisteredGateErrorIsNeedsPermission(t *testing.T) {
	err := error(&unregisteredGateError{approvalID: 7, link: approvalLink{Table: "t", Column: "c"}})
	if !errors.Is(err, ErrDecisionNeedsPermission) {
		t.Fatalf("%v is not ErrDecisionNeedsPermission", err)
	}
	if !strings.Contains(err.Error(), "t.c") {
		t.Errorf("%v does not name the link", err)
	}
}

// TestApprovalGateStaleRegistryEntry: a registered gate whose table or
// column is not an approval link of the schema is refused at startup, naming
// it, and at decision time, never read as "not linked" (SQLite would take
// an unknown double-quoted column for a string literal).
func TestApprovalGateStaleRegistryEntry(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		gate approvalGate
	}{
		{name: "a column that does not exist", gate: approvalGate{table: "admin_actions", column: "gated_approval_id"}},
		{name: "a missing table", gate: approvalGate{table: "no_such_gate", column: "approval_id"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAIAdminFixture(t)
			gates := append(slices.Clone(approvalGates), tc.gate)
			if err := checkApprovalGateCoverage(ctx, f.s.db, approvalGates); err != nil {
				t.Fatalf("the registry itself: %v", err)
			}
			err := checkApprovalGateCoverage(ctx, f.s.db, gates)
			if err == nil || !strings.Contains(err.Error(), tc.gate.table+"."+tc.gate.column) {
				t.Errorf("startup check = %v; want refused, naming %s.%s", err, tc.gate.table, tc.gate.column)
			}
			a := f.ordinaryApproval(t, f.op.ID)
			err = f.s.withImmediateTx(ctx, func(tx execer) error {
				_, _, err := f.s.resolveApprovalGateTx(ctx, tx, gates, a.ID)
				return err
			})
			if !errors.Is(err, ErrDecisionNeedsPermission) {
				t.Errorf("decision-time resolution = %v, want ErrDecisionNeedsPermission", err)
			}
		})
	}
}
