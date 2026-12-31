package store

import (
	"context"
	"errors"
	"log/slog"
)

// WritesFull reports whether a write failed for want of space and no later
// committed change or successful health probe has shown space again.
func (s *Store) WritesFull() bool { return s.writesFull.Load() }

// noteWriteResult learns from one finished write: err is its error, and wrote
// says that it changed something. The log gets one line when the state begins
// and one when it ends.
func (s *Store) noteWriteResult(err error, wrote bool) {
	switch {
	case isWriteFullErr(err):
		if s.writesFull.CompareAndSwap(false, true) {
			slog.Error("store: database writes need space", "error", err)
		}
	case err == nil && wrote:
		if s.writesFull.CompareAndSwap(true, false) {
			slog.Info("store: database writes have space again")
		}
	}
}

// totalChanges reads SQLite's per-connection change counter. Comparing it
// around a successful write distinguishes a real change from an empty
// transaction or an UPDATE that matched no rows.
func totalChanges(ctx context.Context, db execer) (int64, error) {
	var n int64
	err := db.QueryRowContext(ctx, "SELECT total_changes()").Scan(&n)
	return n, err
}

var errWriteProbeTakenBack = errors.New("store: health write probe taken back")

// ProbeWrite proves that the database can allocate more space, then rolls
// back its multi-page test row. It does nothing when WritesFull is false.
func (s *Store) ProbeWrite(ctx context.Context) error {
	if !s.WritesFull() {
		return nil
	}
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if !s.WritesFull() {
			return errWriteProbeTakenBack
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO server_settings (key, value, updated_at)
			VALUES ('healthz_write_probe', zeroblob(16384), 0)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`)
		if err != nil {
			return err
		}
		return errWriteProbeTakenBack
	})
	if errors.Is(err, errWriteProbeTakenBack) {
		// withImmediateTx has rolled the row back (or discarded a connection
		// whose rollback failed), so success here leaves no table content.
		s.noteWriteResult(nil, true)
		return nil
	}
	return err
}
