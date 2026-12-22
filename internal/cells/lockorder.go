package cells

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// The lock-order rule (slice 2, item 7):
//
//	A cell transaction may read instance.db. An instance transaction never
//	calls into a cell, for a read or a write, and a cell transaction never
//	writes instance.db.
//
// So the only nesting is cell ⊃ instance-read. Under WAL an instance read
// takes no lock that an instance writer waits on, so no cycle can form: a
// cell writer may wait on another cell writer of the same cell, and an
// instance writer on another instance writer, but never one on the other.
//
// It is enforced at run time through the context: Instance.tx marks the
// context, and every Cell entry point refuses a marked context with
// ErrLockOrder; Cell.tx marks it the other way, and every instance write
// refuses inside it. A violation is a programming error, so it fails closed
// (the write does not happen) and the tests assert it.

// ErrLockOrder is a call that breaks the lock-order rule.
var ErrLockOrder = errors.New("cells: lock order violated")

type instanceTxKey struct{}

type cellTxKey struct{}

// execer is what a step's SQL needs: a *sql.DB or a *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// cellCallAllowed refuses any call into a cell from inside an instance
// transaction.
func cellCallAllowed(ctx context.Context) error {
	if ctx.Value(instanceTxKey{}) != nil {
		return fmt.Errorf("%w: a cell called inside an instance transaction", ErrLockOrder)
	}
	return nil
}

// instanceWriteAllowed refuses an instance write from inside a cell
// transaction. Instance reads are allowed there.
func instanceWriteAllowed(ctx context.Context) error {
	if ctx.Value(cellTxKey{}) != nil {
		return fmt.Errorf("%w: an instance write inside a cell transaction", ErrLockOrder)
	}
	return nil
}

// tx runs fn in one instance.db write transaction (BEGIN IMMEDIATE through
// the DSN). fn's context is marked, so it cannot call into a cell. A panic
// in fn (an injected kill) rolls back, as a dead process's transaction does.
func (in *Instance) tx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if err := instanceWriteAllowed(ctx); err != nil {
		return err
	}
	tx, err := in.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("cells: instance tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(context.WithValue(ctx, instanceTxKey{}, true), tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("cells: instance commit: %w", err)
	}
	return nil
}

// tx runs fn in one write transaction on the cell's database. fn may read
// instance.db (through Instance read methods) but not write it.
func (c *Cell) tx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if err := cellCallAllowed(ctx); err != nil {
		return err
	}
	tx, err := c.side.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("cells: cell tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(context.WithValue(ctx, cellTxKey{}, true), tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("cells: cell commit: %w", err)
	}
	return nil
}
