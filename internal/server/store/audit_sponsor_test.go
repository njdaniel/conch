package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Dual-identity audit in the store (issue #3149): insertAuditEvent names the
// agent actor's sponsor as it is when the row is written, and nothing else
// writes audit_events.

// auditInsert matches a statement that writes audit_events, however spaced
// or cased: INSERT, INSERT OR <x>, REPLACE.
var auditInsert = regexp.MustCompile(`(?is)\b(insert(\s+or\s+\w+)?|replace)\s+into\s+["'\x60\[]?audit_events\b`)

// TestAuditInsertsGoThroughOneHelper fails on any statement that writes
// audit_events in the module's non-test Go code outside audit.go, so every
// row goes through insertAuditEvent and its sponsor.
func TestAuditInsertsGoThroughOneHelper(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("the module root %s has no go.mod: %v", root, err)
	}
	helper := filepath.Join(root, "internal", "server", "store", "audit.go")
	var scanned int
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "target", "web", "desktop", "voice", "spikes":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // G304: a path the walk of this module found
		if err != nil {
			return err
		}
		scanned++
		if path == helper {
			return nil
		}
		for _, loc := range auditInsert.FindAllIndex(src, -1) {
			line := 1 + strings.Count(string(src[:loc[0]]), "\n")
			rel, _ := filepath.Rel(root, path)
			t.Errorf("%s:%d writes audit_events directly; use insertAuditEvent (issue #3149)", rel, line)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned < 100 {
		t.Fatalf("scanned only %d files: the walk did not cover the module", scanned)
	}
	// The pattern itself, so a test that finds nothing finds nothing because
	// there is nothing.
	for _, s := range []string{
		"INSERT INTO audit_events (actor)", "insert  into\n audit_events", `INSERT OR IGNORE INTO "audit_events"`,
		"REPLACE INTO audit_events",
	} {
		if !auditInsert.MatchString(s) {
			t.Errorf("the pattern misses %q", s)
		}
	}
	if auditInsert.MatchString("SELECT 1 FROM audit_events") || auditInsert.MatchString("INSERT INTO audit_events_archive") {
		t.Error("the pattern matches a statement that does not write audit_events")
	}
}

// TestAuditRowSponsor is the rule over actors: an agent's row names its
// sponsor; a person's, the system's, an agent with no sponsor row, and an
// actor that only looks like a principal name none.
func TestAuditRowSponsor(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	agent := f.agentOf(t, "agent-a", f.op.ID)
	// An agent with no sponsor row (its row is never removed by the store;
	// this is the backfill's "no owner" case).
	bare := f.agentOf(t, "agent-bare", f.op.ID)
	if _, err := f.s.db.Exec("DELETE FROM agent_sponsors WHERE agent_id = ?", bare.ID); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, actor, want string
	}{
		{"an agent", principalActor(agent.ID), principalActor(f.op.ID)},
		{"a person", principalActor(f.op.ID), ""},
		{"an owner", f.ownerA, ""},
		{"the system", "system", ""},
		{"no actor", "", ""},
		{"an agent with no sponsor row", principalActor(bare.ID), ""},
		{"an id with no principal", "principal:99999", ""},
		{"a leading zero", fmt.Sprintf("principal:0%d", agent.ID), ""},
		{"a sign", fmt.Sprintf("principal:+%d", agent.ID), ""},
		{"trailing text", fmt.Sprintf("principal:%d ", agent.ID), ""},
		{"another prefix", fmt.Sprintf("session:%d", agent.ID), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ev, err := f.s.AppendAuditEvent(ctx, tt.actor, "test_act", "x", "")
			if err != nil {
				t.Fatal(err)
			}
			if ev.Sponsor != tt.want {
				t.Errorf("written sponsor = %q, want %q", ev.Sponsor, tt.want)
			}
			if got := auditRowByID(t, f.s, ev.ID); got.Sponsor != tt.want || got.Actor != tt.actor {
				t.Errorf("stored row = %+v, want actor %q sponsor %q", got, tt.actor, tt.want)
			}
		})
	}
}

// TestAuditSponsorIsTheOneAtTheAct: reassigning the sponsor leaves earlier
// rows naming the first; rows after name the second; and a row written in
// the act's transaction reads the sponsor of that transaction.
func TestAuditSponsorIsTheOneAtTheAct(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	agent := f.agentOf(t, "agent-a", f.op.ID)
	actor := principalActor(agent.ID)
	before, err := f.s.AppendAuditEvent(ctx, actor, "test_act", "before", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetAgentSponsor(ctx, f.ownerA, f.owner.ID, agent.ID, f.op2.ID); err != nil {
		t.Fatal(err)
	}
	after, err := f.s.AppendAuditEvent(ctx, actor, "test_act", "after", "")
	if err != nil {
		t.Fatal(err)
	}
	if got := auditRowByID(t, f.s, before.ID).Sponsor; got != principalActor(f.op.ID) {
		t.Errorf("the row before the move names %q, want the first sponsor %q", got, principalActor(f.op.ID))
	}
	if got := auditRowByID(t, f.s, after.ID).Sponsor; got != principalActor(f.op2.ID) {
		t.Errorf("the row after the move names %q, want the second sponsor %q", got, principalActor(f.op2.ID))
	}

	// In one transaction: the sponsor moved inside it is the one its row
	// names, and a rolled-back move is not.
	err = f.s.withImmediateTx(ctx, func(tx execer) error {
		if _, err := tx.ExecContext(ctx, "UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", f.op.ID, agent.ID); err != nil {
			return err
		}
		return appendAuditEventTx(ctx, tx, actor, "test_act", "in-tx", "", time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
	errRollback := errors.New("roll back")
	err = f.s.withImmediateTx(ctx, func(tx execer) error {
		if _, err := tx.ExecContext(ctx, "UPDATE agent_sponsors SET sponsor_id = ? WHERE agent_id = ?", f.op2.ID, agent.ID); err != nil {
			return err
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("rolled-back transaction = %v", err)
	}
	if _, err := f.s.AppendAuditEvent(ctx, actor, "test_act", "last", ""); err != nil {
		t.Fatal(err)
	}
	for subject, want := range map[string]int64{"in-tx": f.op.ID, "last": f.op.ID} {
		var got string
		if err := f.s.db.QueryRow("SELECT COALESCE(sponsor, '') FROM audit_events WHERE subject = ?", subject).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != principalActor(want) {
			t.Errorf("row %s names %q, want %q", subject, got, principalActor(want))
		}
	}
	// Earlier rows were never rewritten.
	if got := auditRowByID(t, f.s, before.ID).Sponsor; got != principalActor(f.op.ID) {
		t.Errorf("the first row now names %q", got)
	}
}

// TestAuditOnceRowSponsor: the once statement (approval_gate_unregistered)
// names the sponsor too, and still writes one row.
func TestAuditOnceRowSponsor(t *testing.T) {
	ctx := context.Background()
	f := newSponsorFixture(t)
	agent := f.agentOf(t, "agent-a", f.op.ID)
	row := auditRow{actor: principalActor(agent.ID), action: "test_once", subject: "approval:1", detail: "d", at: time.Now(), once: true}
	ev, written, err := insertAuditEvent(ctx, f.s.db, row)
	if err != nil || !written || ev.Sponsor != principalActor(f.op.ID) {
		t.Fatalf("first once row = %+v, %v, %v; want written naming %s", ev, written, err, principalActor(f.op.ID))
	}
	if _, written, err := insertAuditEvent(ctx, f.s.db, row); err != nil || written {
		t.Fatalf("second once row: written %v, %v; want nothing written", written, err)
	}
	if n := len(auditRowsOf(t, f.s, "test_once")); n != 1 {
		t.Errorf("once rows = %d, want 1", n)
	}
}

// TestAuditSponsorMigration: rows from before migration 83 read with no
// sponsor, and the column is the only change.
func TestAuditSponsorMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "conch.db")
	s := storeAtVersion(t, path, auditSponsorMigrationNumber-1)
	if _, err := s.db.Exec(`INSERT INTO audit_events (actor, action, subject, detail, created_at) VALUES ('principal:1', 'old_act', 'x', '', 1)`); err != nil {
		t.Fatal(err)
	}
	advanceStore(t, s, auditSponsorMigrationNumber)
	events, err := s.ListAuditEvents(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, e := range events {
		if e.Action == "old_act" {
			found = true
			if e.Sponsor != "" {
				t.Errorf("an old row reads sponsor %q, want none", e.Sponsor)
			}
		}
	}
	if !found {
		t.Fatal("the old row is gone")
	}
	// Still append-only.
	if _, err := s.db.Exec("UPDATE audit_events SET sponsor = 'principal:2'"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("an update of the sponsor = %v, want the append-only refusal", err)
	}
}

func auditRowByID(t *testing.T, s *Store, id int64) AuditEvent {
	t.Helper()
	events, err := s.ListAuditEvents(context.Background(), id-1, 1)
	if err != nil || len(events) != 1 || events[0].ID != id {
		t.Fatalf("audit row %d = %+v, %v", id, events, err)
	}
	return events[0]
}

// TestAppendAuditEventLate: a row written later names the sponsor of the moment
// it is about, if its actor is an agent, and else none.
func TestAppendAuditEventLate(t *testing.T) {
	ctx := context.Background()
	f := newScopeFixture(t)
	now, _, err := f.s.AgentSponsor(ctx, f.agent.ID)
	mustDo(t, err)
	if now == f.op2.ID {
		t.Fatal("the fixture's agent has the sponsor this test calls the old one")
	}
	at := time.UnixMilli(1_798_556_238_055)
	for _, tt := range []struct {
		name    string
		actor   string
		sponsor int64
		want    string
	}{
		{"an agent", fmt.Sprintf("principal:%d", f.agent.ID), f.op2.ID, fmt.Sprintf("principal:%d", f.op2.ID)},
		{"an agent, unknown then", fmt.Sprintf("principal:%d", f.agent.ID), 0, fmt.Sprintf("principal:%d", now)},
		{"a person", fmt.Sprintf("principal:%d", f.op.ID), f.op2.ID, ""},
		{"the system", "system", f.op2.ID, ""},
	} {
		ev, err := f.s.AppendAuditEventLate(ctx, tt.actor, "late", tt.name, "d", at, tt.sponsor)
		mustDo(t, err)
		got, err := f.s.LastAuditEvent(ctx, "late")
		mustDo(t, err)
		if ev.Sponsor != tt.want || got.Sponsor != tt.want || got.Subject != tt.name || !got.CreatedAt.Equal(at) {
			t.Errorf("%s: returned sponsor %q, stored %+v, want sponsor %q", tt.name, ev.Sponsor, got, tt.want)
		}
	}
}
