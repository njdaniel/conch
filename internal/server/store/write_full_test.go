package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func limitStorePages(t *testing.T, s *txStore, extra int) {
	t.Helper()
	var pages int
	if err := s.db.QueryRow("PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(fmt.Sprintf("PRAGMA max_page_count = %d", pages+extra)); err != nil {
		t.Fatal(err)
	}
}

func requireSQLiteFull(t *testing.T, err error) {
	t.Helper()
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != sqlite3.SQLITE_FULL {
		t.Fatalf("write error = %v, want SQLITE_FULL", err)
	}
}

func TestWriteFullLoggedOnceAndRecoveredByRealWrite(t *testing.T) {
	for _, kind := range []string{"plain", "transaction"} {
		t.Run(kind, func(t *testing.T) {
			s := openTxStore(t, 1)
			ctx := context.Background()
			limitStorePages(t, s, 0)
			logs := captureLogs(t)
			_, err := s.AppendAuditEvent(ctx, "tx-test", "full", "", strings.Repeat("x", 16*1024))
			requireSQLiteFull(t, err)
			_, err = s.AppendAuditEvent(ctx, "tx-test", "full-again", "", strings.Repeat("x", 16*1024))
			requireSQLiteFull(t, err)
			if got := strings.Count(logs.String(), "store: database writes need space"); got != 1 {
				t.Fatalf("full-disk start log lines = %d, want 1:\n%s", got, logs)
			}
			if !strings.Contains(logs.String(), "database or disk is full") {
				t.Errorf("the full-disk log does not name the reason:\n%s", logs)
			}

			limitStorePages(t, s, 100)
			if err := s.withImmediateTx(ctx, func(execer) error { return nil }); err != nil {
				t.Fatalf("empty transaction: %v", err)
			}
			if _, err := s.execWrite(ctx, "UPDATE server_settings SET value = value WHERE 0"); err != nil {
				t.Fatalf("zero-row write: %v", err)
			}
			if got := strings.Count(logs.String(), "store: database writes have space again"); got != 0 {
				t.Fatalf("a write that changed nothing ended the full-disk state %d times", got)
			}

			switch kind {
			case "plain":
				_, err = s.AppendAuditEvent(ctx, "tx-test", "recovered", "", "")
			case "transaction":
				err = s.withImmediateTx(ctx, func(tx execer) error { return insertMarker(ctx, tx, "recovered") })
			}
			if err != nil {
				t.Fatalf("real %s write after space was freed: %v", kind, err)
			}
			if got := strings.Count(logs.String(), "store: database writes have space again"); got != 1 {
				t.Errorf("full-disk recovery log lines = %d, want 1:\n%s", got, logs)
			}
			if kind == "plain" {
				_, err = s.AppendAuditEvent(ctx, "tx-test", "still-recovered", "", "")
			} else {
				err = s.withImmediateTx(ctx, func(tx execer) error { return insertMarker(ctx, tx, "still-recovered") })
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(logs.String(), "store: database writes have space again"); got != 1 {
				t.Errorf("later successful writes logged recovery again: %d lines", got)
			}
		})
	}
}

// TestProbeWriteReachesTheDisk: a row that is only rolled back stays in memory
// in WAL mode and would succeed on a full disk, so the probe must commit. A
// commit is what moves another connection's data_version.
func TestProbeWriteReachesTheDisk(t *testing.T) {
	s := openTxStore(t, 1)
	ctx := t.Context()
	other, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	other.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = other.Close() })
	version := func() (v int64) {
		t.Helper()
		if err := other.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	before := version()
	if err := s.ProbeWrite(ctx); err != nil {
		t.Fatal(err)
	}
	if version() != before {
		t.Error("a store that is not full made a test write")
	}

	s.writesFull.Store(true)
	if err := s.ProbeWrite(ctx); err != nil {
		t.Fatal(err)
	}
	if version() == before {
		t.Error("the test write was not committed, so it says nothing about the disk")
	}
	if s.WritesFull() {
		t.Error("a test write that succeeded left the store full")
	}
	var left int
	if err := other.QueryRowContext(ctx, "SELECT count(*) FROM server_settings WHERE key = ?", writeProbeKey).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d test rows left behind, error %v", left, err)
	}
}

// TestReactionNotesAFullStore: reactions take their turn on their own, and
// must set the full state and end it too.
func TestReactionNotesAFullStore(t *testing.T) {
	f := newAudienceFixture(t)
	ctx := t.Context()
	id := f.wide(t, f.alice, "react to this")
	f.s.db.SetMaxOpenConns(1)
	exec := func(q string) {
		t.Helper()
		if _, err := f.s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	// A reaction that needs new pages.
	exec(`CREATE TRIGGER large_reaction AFTER INSERT ON message_reactions
		BEGIN INSERT INTO server_settings (key, value, updated_at) VALUES ('large', zeroblob(1048576), 0); END`)
	var pages int
	if err := f.s.db.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		t.Fatal(err)
	}
	react := func() error {
		_, err := f.s.SetReaction(ctx, f.ch.ID, rdr(f.bob), id, rkey(t, "👍"), reactionNow)
		return err
	}
	exec(fmt.Sprintf("PRAGMA max_page_count = %d", pages))
	requireSQLiteFull(t, react())
	if !f.s.WritesFull() {
		t.Error("a reaction refused for want of space did not set the full state")
	}
	exec(fmt.Sprintf("PRAGMA max_page_count = %d", pages+1000))
	if err := react(); err != nil {
		t.Fatal(err)
	}
	if f.s.WritesFull() {
		t.Error("a reaction that was stored did not end the full state")
	}
}
