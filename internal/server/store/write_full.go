package store

import (
	"context"
	"log/slog"
	"time"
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

const writeProbeKey = "healthz_write_probe"

// ProbeWrite writes one small row and deletes it again, to learn whether the
// database has space again. It does nothing when WritesFull is false.
//
// The row is committed, not rolled back: in WAL mode the pages of a
// transaction stay in memory until its commit, so a row that is taken back
// proves nothing about the disk. A row that could not be deleted is
// overwritten and deleted by the next probe; nothing reads it.
func (s *Store) ProbeWrite(ctx context.Context) error {
	err := s.withImmediateTx(ctx, func(tx execer) error {
		if !s.WritesFull() {
			return nil
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO server_settings (key, value, updated_at)
			VALUES (?, zeroblob(16384), 0)
			ON CONFLICT (key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`, writeProbeKey)
		return err
	})
	if err != nil {
		return err
	}
	// Also when the caller has left by now.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	_, err = s.execWrite(ctx, "DELETE FROM server_settings WHERE key = ?", writeProbeKey)
	return err
}
