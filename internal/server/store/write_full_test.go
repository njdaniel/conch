package store

import (
	"context"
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
