package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// SQLite lets one connection write at a time, and its busy handler is not a
// queue: a waiting writer looks again every 100 ms or so, and whoever asks at
// the right moment gets the lock. With a few writers that never pause, one of
// them could lose every time for the whole busy timeout and be refused while
// thousands of other writes went through (issue #3629).
//
// So the writers of one Store stand in line here first, and only the one
// whose turn it is asks SQLite for the lock. SQLite's busy timeout still
// decides against writers that are not in this line: another process with the
// same file open.
//
// Reads never stand in line: in WAL mode they do not wait for a writer.

// writeTurnWait is the longest a write waits for its turn. The line is fair
// and a write takes milliseconds, so a wait this long means that something is
// stuck, and an error is better than a growing pile of waiting requests. It
// also ends a write to the Store made by mistake inside one of its own write
// transactions, which would otherwise wait for itself for ever.
const writeTurnWait = 5 * time.Second

// errWriteTurnTimeout is the cause of a write refused by the line, not by
// SQLite (whose own refusal says "database is locked").
var errWriteTurnTimeout = errors.New("store: write queue: no turn in time, another write of this server has not ended")

// isWriteBusyErr reports whether err is a write refused only because others
// were writing: by the line, or by SQLite after its busy timeout. Nothing was
// written, and the same write may succeed later.
func isWriteBusyErr(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.Is(err, errWriteTurnTimeout) ||
		// The low byte is the primary code; Code carries the extended one.
		errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_BUSY
}

// isWriteFullErr reports whether SQLite refused a write for want of space.
func isWriteFullErr(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == sqlite3.SQLITE_FULL
}

// newWriteTurn makes the line of a new Store.
func newWriteTurn() chan struct{} { return make(chan struct{}, 1) }

// takeWriteTurn waits for the caller's turn to write and returns the function
// that ends it, which the caller must defer. A caller that gives up, because
// ctx ends or after writeTurnWait, leaves the line and holds nothing.
//
// The turn is the one place in a buffered channel. Go serves blocked senders
// in the order they came, and hands a freed place to the first of them, so
// nobody can step in between.
func (s *Store) takeWriteTurn(ctx context.Context) (done func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("store: write queue: %w", err)
	}
	timer := time.NewTimer(s.writeTurnWait)
	defer timer.Stop()
	select {
	case s.writeTurn <- struct{}{}:
		return func() { <-s.writeTurn }, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("store: write queue: %w", ctx.Err())
	case <-timer.C:
		return nil, errWriteTurnTimeout
	}
}

// withImmediateTx runs fn inside BEGIN IMMEDIATE … COMMIT when the caller's
// turn to write has come (takeWriteTurn). immediateTxInTurn says what holds
// for the transaction. fn must not call a method of the Store that writes: it
// would wait for its own turn to end, and fail after writeTurnWait.
func (s *Store) withImmediateTx(ctx context.Context, fn func(tx execer) error) error {
	// Before the connection, so that those in line hold none.
	done, err := s.takeWriteTurn(ctx)
	if err != nil {
		return err
	}
	defer done()
	track := s.WritesFull()
	var before int64
	wrote := false
	err = s.immediateTxInTurn(ctx, func(tx execer) error {
		if track {
			var err error
			before, err = totalChanges(ctx, tx)
			track = err == nil
		}
		if err := fn(tx); err != nil {
			return err
		}
		if track {
			after, err := totalChanges(ctx, tx)
			wrote = err == nil && after > before
		}
		return nil
	})
	s.noteWriteResult(err, wrote)
	return err
}

// writeInTurn runs fn, one plain write outside a transaction, when the
// caller's turn has come. Every write that is not in withImmediateTx goes
// through here (TestWritesStandInLine).
func (s *Store) writeInTurn(ctx context.Context, fn func(db execer) error) error {
	done, err := s.takeWriteTurn(ctx)
	if err != nil {
		return err
	}
	defer done()
	if !s.WritesFull() {
		err = fn(s.db)
		s.noteWriteResult(err, false)
		return err
	}
	conn, err := s.db.Conn(ctx)
	if err != nil {
		s.noteWriteResult(err, false)
		return err
	}
	defer func() { _ = conn.Close() }()
	before, beforeErr := totalChanges(ctx, conn)
	err = fn(conn)
	wrote := false
	if err == nil && beforeErr == nil {
		after, afterErr := totalChanges(ctx, conn)
		wrote = afterErr == nil && after > before
	}
	s.noteWriteResult(err, wrote)
	return err
}

// execWrite is writeInTurn for a single statement that returns no row.
func (s *Store) execWrite(ctx context.Context, query string, args ...any) (res sql.Result, err error) {
	err = s.writeInTurn(ctx, func(db execer) error {
		res, err = db.ExecContext(ctx, query, args...)
		return err
	})
	return res, err
}
