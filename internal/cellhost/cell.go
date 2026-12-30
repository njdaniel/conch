package cellhost

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

// cell is one community the host runs: its spec and its place in the
// lifecycle. Every transition of one cell is made under its mu, and the
// state alone decides which transition may begin, so the transitions of a
// cell are serialized and a peer's are never touched.
type cell struct {
	h    *Host
	spec CellSpec

	mu     sync.Mutex
	state  State
	reason Reason
	since  time.Time
	// changed is closed, and replaced, on every change of state.
	changed chan struct{}
	// handler is the cell's Server.Handler while it is active.
	handler http.Handler
	// inflight counts the requests dispatch has handed the cell and that
	// have not returned. idle, when not nil, is closed when it falls to 0.
	inflight int
	idle     chan struct{}
	// writers are the ResponseWriters of the requests in flight, for a stop
	// to cut off those still running past StopTimeout.
	writers map[*slotWriter]struct{}
	// st, cancelRun and runDone are the open cell's store, the cancel of
	// its Run's context and the close of its Run's return; set from active
	// until stopped.
	st        *store.Store
	cancelRun context.CancelFunc
	runDone   chan struct{}
	// stopDone is closed when the stop under way ends; nil unless stopping.
	stopDone chan struct{}
	// failure is why Run ended by itself, when that began the stop: the
	// stop then ends in quarantine (reason run_failed), not in stopped.
	failure error
}

func newCell(h *Host, spec CellSpec, now time.Time) *cell {
	return &cell{h: h, spec: spec, state: StateStopped, since: now, changed: make(chan struct{})}
}

// setLocked moves the cell to state. c.mu is held.
func (c *cell) setLocked(state State, reason Reason) {
	c.state = state
	c.reason = reason
	c.since = c.h.opts.Now()
	close(c.changed)
	c.changed = make(chan struct{})
}

// beginLoad marks the cell loading for Run's first open.
func (c *cell) beginLoad() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setLocked(StateLoading, "")
}

// tryBeginLoad marks a stopped or quarantined cell loading, for Start, and
// reports whether it did.
func (c *cell) tryBeginLoad() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != StateStopped && c.state != StateQuarantined {
		return false
	}
	c.setLocked(StateLoading, "")
	return true
}

// status is the cell's Status.
func (c *cell) status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := Status{ID: c.spec.ID, Slug: c.spec.Slug, State: c.state, Since: c.since}
	if c.state == StateQuarantined {
		st.Reason = c.reason
	}
	return st
}

// quarantine records a failed open: the cell is quarantined with reason, in
// one log line naming the cell, the reason and the error.
func (c *cell) quarantine(reason Reason, err error) {
	c.mu.Lock()
	c.setLocked(StateQuarantined, reason)
	c.mu.Unlock()
	c.h.log.Warn("cellhost: cell quarantined", "cell", string(c.spec.ID), "reason", string(reason), "error", err)
}

// load runs the open of a cell already marked loading, in one of the host's
// open slots, and quarantines the cell if the open fails.
func (h *Host) load(ctx context.Context, c *cell) error {
	select {
	case h.openSlots <- struct{}{}:
	case <-ctx.Done():
		err := fmt.Errorf("cellhost: open cancelled: %w", ctx.Err())
		c.quarantine(ReasonStart, err)
		return err
	}
	defer func() { <-h.openSlots }()
	if reason, err := c.open(ctx); err != nil {
		c.quarantine(reason, err)
		return err
	}
	return nil
}

// open is the open sequence of §10.2.3, in its one order: the store, prepared
// for serving as conchd prepares its own (server.PrepareStore), server.New,
// then Run, whose ready makes the cell active. A step that fails closes
// whatever had opened and returns its reason; nothing reaches the cell's
// handler before it is active. A test kill (errKilled) leaves the store open, as a dead process
// leaves its files, and the test reopens them with a fresh host.
func (c *cell) open(ctx context.Context) (Reason, error) {
	h := c.h
	if err := checkDir(c.spec.Dir); err != nil {
		return ReasonStoreOpen, err
	}
	cfg := c.spec.Config
	cfg.DataDir = c.spec.Dir
	// Every room the cell names from here on is under its own prefix, from
	// its opaque id (rooms.go, issue #3288).
	prefix, ok := h.roomPrefix(c.spec.ID)
	if !ok {
		prefix = store.DefaultVoiceRoomPrefix
	}
	log := h.log.With("cell", string(c.spec.ID))
	// Steps 1 to 3: open, migrate, gate check, and all else that conchd does
	// to a store before it serves it, by the same function (issue #3420).
	st, restored, err := server.PrepareStore(ctx, cfg, server.PrepareOptions{
		Caller:          "cell " + string(c.spec.ID),
		Open:            store.DefaultCellOpenOptions,
		VoiceRoomPrefix: prefix,
		Opened: func(ctx context.Context, st *store.Store) error {
			if !cfg.Push.WebPush || cfg.Push.VAPID == nil {
				return nil
			}
			return server.RecordPushKey(ctx, st, cfg.Push.VAPID, time.Now(), log)
		},
		Log: log,
	})
	closeStore := func(err error) {
		if errors.Is(err, errKilled) {
			return
		}
		h.services.ReleaseCell(string(c.spec.ID))
		if cerr := st.Close(); cerr != nil {
			h.log.Error("cellhost: close the store of a cell that failed to open", "cell", string(c.spec.ID), "error", cerr)
		}
	}
	if err != nil {
		if st != nil {
			closeStore(err)
		}
		return ReasonStoreOpen, fmt.Errorf("cellhost: open the store: %w", err)
	}
	if err := h.hooks.point(pointStoreOpened, c.spec.ID, st); err != nil {
		closeStore(err)
		return ReasonStoreOpen, err
	}

	// Step 4: the server, over this cell's store and directory alone.
	// Its series carry its opaque id (metrics.go); the host serves the one
	// metrics endpoint, so a cell's own MetricsListen is left to refuse.
	cfg.Host = h.services.ForCell(string(c.spec.ID))
	cfg.ShareKey = h.shareKey(c.spec.ID)
	srv, err := newServer(cfg, st)
	if err != nil {
		closeStore(err)
		return ReasonStart, err
	}
	if restored {
		srv.ClearRestoredVoice(ctx, log)
	}
	if err := h.hooks.point(pointServerBuilt, c.spec.ID, st); err != nil {
		closeStore(err)
		return ReasonStart, err
	}

	// Steps 5 and 6, inside Run: rehydrate this cell's approvals (its own
	// manager over its own store, notifying through its own Config.Ntfy),
	// then the jobs; ready follows both, so no request reaches the cell
	// before its timers are armed. A rehydrate failure is ReasonRehydrate.
	// The manager is closed when Run ends, on this cell's stop alone; the
	// next Start builds a new Server and so a new manager (decision Q9:
	// overdue timers fire then). Run's context is the host's values without
	// its cancellation: only this cell's stop cancels it.
	runCtx, cancel := context.WithCancel(h.base)
	ready := make(chan struct{})
	var readyErr error // written before ready is closed
	runDone := make(chan struct{})
	var runErr error // written before runDone is closed
	h.goRun(func() {
		defer close(runDone)
		runErr = runServer(runCtx, srv, func() {
			readyErr = h.hooks.point(pointRunReady, c.spec.ID, st)
			close(ready)
		})
	})
	select {
	case <-ready:
	case <-runDone:
	case <-ctx.Done():
	}
	isReady := false
	select {
	case <-ready:
		isReady = true
	default:
	}
	if !isReady || readyErr != nil {
		// Whether Run had already ended, read before this open cancels it:
		// otherwise every failure would look like Run's own.
		ranOut := isClosed(runDone)
		cancel()
		<-runDone
		reason := ReasonStart
		switch {
		case isReady:
			err = readyErr
		case errors.Is(runErr, server.ErrRehydrate):
			// Whether or not Run had ended before this open was cancelled:
			// a rehydrate that failed (on the cancellation too) is the
			// approvals' failure, and the reason says so.
			reason = ReasonRehydrate
			err = fmt.Errorf("cellhost: run: %w", runErr)
		case ranOut && runErr != nil:
			err = fmt.Errorf("cellhost: run: %w", runErr)
		case ranOut:
			err = errors.New("cellhost: run returned before it was ready")
		default:
			err = fmt.Errorf("cellhost: open cancelled: %w", ctx.Err())
		}
		closeStore(err)
		return reason, err
	}

	// Step 7: active. Dispatch hands it requests from here on.
	c.mu.Lock()
	c.handler = srv.Handler()
	c.st = st
	c.cancelRun = cancel
	c.runDone = runDone
	c.setLocked(StateActive, "")
	c.mu.Unlock()
	h.goRun(func() {
		<-runDone
		c.runEnded(runErr)
	})
	return "", nil
}

// checkDir refuses a data directory that is missing or is not a directory.
func checkDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("cellhost: data directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("cellhost: data directory %s is not a directory", dir)
	}
	return nil
}

// newServer is server.New, with a panic (a route wiring bug, say) turned
// into the cell's start failure rather than the host's.
func newServer(cfg server.Config, st *store.Store) (srv *server.Server, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("cellhost: server.New panicked: %v", p)
		}
	}()
	return server.New(cfg, st), nil
}

// runServer is Server.Run, with a panic on Run's own goroutine turned into
// the cell's failure.
func runServer(ctx context.Context, srv *server.Server, ready func()) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("cellhost: Run panicked: %v", p)
		}
	}()
	return srv.Run(ctx, ready)
}

func isClosed(ch chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// runEnded is told when the cell's Run has returned. Unless a stop began it,
// that is a failure: the cell stops, and ends quarantined.
func (c *cell) runEnded(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != StateActive {
		return // the stop under way cancelled Run
	}
	if err == nil {
		err = errors.New("cellhost: run returned before it was stopped")
	}
	c.failure = err
	c.beginStopLocked()
}

// beginStopLocked moves an active cell to stopping and starts its drain.
// c.mu is held. It returns the channel closed when the stop ends.
func (c *cell) beginStopLocked() chan struct{} {
	c.stopDone = make(chan struct{})
	c.setLocked(StateStopping, "")
	c.h.goRun(c.drain)
	return c.stopDone
}

// drain is the stopping state: new requests are already refused; those in
// flight get StopTimeout to return; then Run is cancelled, which closes the
// cell's sockets and stops its jobs; then the connections of the requests
// still in flight are cut off, so a client that trickles its body or never
// reads its answer cannot hold the stop open, whatever admission's deadlines
// are and with no admission at all (issue #3420); then the cell waits for its
// last request to return (decision Q17: never stopped while one is in flight, so
// a next Start never runs beside it), closes its store, and is stopped, or
// quarantined if Run had failed.
func (c *cell) drain() {
	timer := time.NewTimer(c.h.opts.StopTimeout)
	select {
	case <-c.idleCh():
	case <-timer.C:
	}
	timer.Stop()
	c.mu.Lock()
	cancel, runDone, st := c.cancelRun, c.runDone, c.st
	c.mu.Unlock()
	cancel()
	<-runDone
	c.cutInFlight()
	<-c.idleCh()
	c.h.services.ReleaseCell(string(c.spec.ID))
	// A test kill here is a process that died mid-stop, its Run (and so its
	// approval timers) gone and its store left open.
	var closeErr error
	if !errors.Is(c.h.hooks.point(pointStopDrained, c.spec.ID, st), errKilled) {
		closeErr = st.Close()
	}

	c.mu.Lock()
	c.handler, c.st, c.cancelRun, c.runDone = nil, nil, nil, nil
	failure := c.failure
	c.failure = nil
	if failure != nil {
		c.setLocked(StateQuarantined, ReasonRun)
	} else {
		c.setLocked(StateStopped, "")
	}
	close(c.stopDone)
	c.stopDone = nil
	c.mu.Unlock()

	if failure != nil {
		c.h.log.Warn("cellhost: cell quarantined", "cell", string(c.spec.ID), "reason", string(ReasonRun), "error", errors.Join(failure, closeErr))
	} else if closeErr != nil {
		c.h.log.Error("cellhost: close the store of a stopped cell", "cell", string(c.spec.ID), "error", closeErr)
	}
}

// idleCh returns a channel that is closed once no request is in flight.
func (c *cell) idleCh() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inflight == 0 {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if c.idle == nil {
		c.idle = make(chan struct{})
	}
	return c.idle
}

// cutInFlight cuts off every request in flight. A request is in writers
// only until its handler returns, so its connection is never touched after.
func (c *cell) cutInFlight() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for sw := range c.writers {
		sw.cutOff()
	}
}

// acquire hands dispatch the cell's handler and counts the request in
// flight, answered through sw, if and only if the cell is active.
func (c *cell) acquire(sw *slotWriter) (http.Handler, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state != StateActive {
		return nil, false
	}
	c.inflight++
	if c.writers == nil {
		c.writers = make(map[*slotWriter]struct{})
	}
	c.writers[sw] = struct{}{}
	return c.handler, true
}

// release ends a request acquire counted.
func (c *cell) release(sw *slotWriter) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.writers, sw)
	c.inflight--
	if c.inflight == 0 && c.idle != nil {
		close(c.idle)
		c.idle = nil
	}
}

// stop is Host.Stop for this cell.
func (c *cell) stop(ctx context.Context) error {
	for {
		c.mu.Lock()
		var wait chan struct{}
		switch c.state {
		case StateQuarantined, StateStopped:
			c.mu.Unlock()
			return nil
		case StateLoading:
			// Wait for the open to settle, then look again.
			wait = c.changed
		case StateActive:
			wait = c.beginStopLocked()
		case StateStopping:
			wait = c.stopDone
		}
		c.mu.Unlock()
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// stopForShutdown stops the cell for the host's shutdown, then moves a
// quarantined cell to stopped: with the host gone, nothing of it is open.
func (c *cell) stopForShutdown() {
	_ = c.stop(context.Background())
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == StateQuarantined {
		c.setLocked(StateStopped, "")
	}
}

// point is a crash-test kill point of the open sequence.
type point int

// The kill points: after the store is open, after server.New, inside Run's
// start (in its ready, once the approvals are rehydrated and every job runs,
// and before the cell is active), and in a stop once Run has returned and
// before the store is closed.
const (
	pointStoreOpened point = iota + 1
	pointServerBuilt
	pointRunReady
	pointStopDrained
)

// errKilled is what a test's hook returns to kill the open at a point: the
// open is abandoned as a dead process abandons it, its store left open.
var errKilled = errors.New("cellhost: killed at a test kill point")

// hooks are the test-only kill points. The zero value, the only one outside
// this package's tests, does nothing.
type hooks struct {
	at func(p point, id CellID, st *store.Store) error
}

func (k hooks) point(p point, id CellID, st *store.Store) error {
	if k.at == nil {
		return nil
	}
	return k.at(p, id, st)
}
