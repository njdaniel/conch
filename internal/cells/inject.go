package cells

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Crash injection (I-42). Every write of a §4.5 row runs through a step
// helper that names a point. "p" is during the write (the transaction has
// done its work but not committed) and "p+" is after it committed, before
// the next step. The tests drive an Injector over every point a row reaches.
//
// In fail mode the point returns errInjected: the transaction rolls back (or
// the operation returns after a commit) and the process goes on. In kill
// mode it panics with crashSignal: deferred rollbacks run, exactly what a
// dead process's uncommitted transaction amounts to under SQLite's atomic
// commit, and the test abandons the process state (router memory, cell
// jobs, open handles) and reopens the files.

// CrashMode is how an injected point fails.
type CrashMode int

// The crash modes.
const (
	CrashFail CrashMode = iota + 1
	CrashKill
)

func (m CrashMode) String() string {
	if m == CrashKill {
		return "kill"
	}
	return "fail"
}

// errInjected is an injected failure (fail mode).
var errInjected = errors.New("cells: injected failure")

// crashSignal is the panic value of an injected kill.
type crashSignal struct{ point string }

// Injector fails one named point, or records every point it is shown.
type Injector struct {
	mu     sync.Mutex
	record bool
	points []string
	point  string
	mode   CrashMode
	hit    bool
}

// Recorder returns an injector that fails nothing and records the points.
func Recorder() *Injector { return &Injector{record: true} }

// FailAt returns an injector that fails point in mode.
func FailAt(point string, mode CrashMode) *Injector { return &Injector{point: point, mode: mode} }

// Points returns the recorded points, in order.
func (k *Injector) Points() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]string(nil), k.points...)
}

// Hit reports whether the injector's point was reached.
func (k *Injector) Hit() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.hit
}

func (k *Injector) at(p string) error {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	if k.record {
		k.points = append(k.points, p)
		k.mu.Unlock()
		return nil
	}
	if k.hit || p != k.point {
		k.mu.Unlock()
		return nil
	}
	k.hit = true
	mode := k.mode
	k.mu.Unlock()
	if mode == CrashKill {
		panic(crashSignal{p})
	}
	return errInjected
}

// SetInjector installs (or, with nil, removes) the router's injector.
func (rt *Router) SetInjector(k *Injector) { rt.inject.Store(k) }

func (rt *Router) at(p string) error { return rt.inject.Load().at(p) }

// instStep is one instance.db write of a row: fn in one instance
// transaction, the point inside it, the point+"+" after the commit.
func (rt *Router) instStep(ctx context.Context, point string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if err := rt.inst.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		return rt.at(point)
	}); err != nil {
		return err
	}
	return rt.at(point + "+")
}

// cellStep is one cell write of a row, in one cell transaction.
func (rt *Router) cellStep(ctx context.Context, c *Cell, point string, fn func(ctx context.Context, tx *sql.Tx) error) error {
	if err := c.tx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if err := fn(ctx, tx); err != nil {
			return err
		}
		return rt.at(point)
	}); err != nil {
		return err
	}
	return rt.at(point + "+")
}

// callStep is a step that calls one atomic store method (its own
// transaction). The point runs just before the call: a crash then leaves
// the file as a kill during the store's uncommitted transaction would.
func (rt *Router) callStep(point string, fn func() error) error {
	if err := rt.at(point); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	return rt.at(point + "+")
}
