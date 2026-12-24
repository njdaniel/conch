package cellhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/pkg/schema"
)

// Per-cell admission (design docs/design/multi-community/10-p2-cells.md
// §10.3, issue #3285): a request share over a host in-flight budget, a CPU
// share by busy-time accounting, and a per-cell fan-out bound.
//
// Stated plainly, as the design does: the Go scheduler and the GC stay
// shared, and admission cannot isolate them. Go cannot account CPU per
// goroutine, so the CPU share is a proxy, the wall time each cell holds
// slots. Admission bounds how much of the host one cell's requests can hold
// at once, and in which order the cells get the slots that free; it does
// not bound what an admitted request costs.

// AdmissionOptions configure admission. The zero value is the defaults of
// §10.3.1.
type AdmissionOptions struct {
	// Disabled turns admission off: dispatch hands requests straight to
	// the cells, as #3281 did (cellhostd --admission off, for #3290's
	// comparison).
	Disabled bool
	// InFlight is B, the host's in-flight budget. Zero means
	// 8 × GOMAXPROCS, at least 8.
	InFlight int
	// Queued is the host's queue total. Zero means 2 × B.
	Queued int
	// MaxWait is the longest a request waits in its cell's queue before it
	// is refused. Zero means 2 s.
	MaxWait time.Duration
}

const (
	defaultMaxWait = 2 * time.Second
	// retryAfterSeconds is the refusal's Retry-After.
	retryAfterSeconds = 1
	// activeWindow is W: a cell that released a slot this recently still
	// counts as active (§10.4.1).
	activeWindow = 10 * time.Second
	// busyTick and busyHalfLife are the EWMA of busy time (§10.3.4).
	busyTick     = 250 * time.Millisecond
	busyHalfLife = 2 * time.Second
)

// errAdmissionBusy is the scheduler's refusal: the cell's queue is full, or
// its longest wait passed.
var errAdmissionBusy = errors.New("cellhost: admission at capacity")

// busyBody is the one refusal body (§10.3.5): the existing server_busy error,
// the same bytes whichever cell is refused and whichever is flooding. It
// names no community.
var busyBody = encodeBusy()

func encodeBusy() []byte {
	var b bytes.Buffer
	// Encoding a struct of two strings and an int cannot fail.
	_ = json.NewEncoder(&b).Encode(schema.Error{
		Code:              schema.ErrorCodeServerBusy,
		Message:           "the server is busy; retry shortly",
		RetryAfterSeconds: retryAfterSeconds,
	})
	return b.Bytes()
}

// writeBusy writes the refusal: 503, Retry-After: 1, no Conch-Community.
func writeBusy(w http.ResponseWriter) {
	hdr := w.Header()
	hdr.Set("Content-Type", "application/json")
	hdr.Set("Permissions-Policy", denyPermissionsPolicy)
	hdr.Set("Retry-After", strconv.Itoa(retryAfterSeconds))
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write(busyBody)
}

// clock is admission's time: real in a host, fake in the scheduler's tests.
type clock interface {
	Now() time.Time
	// AfterFunc calls f once d has passed, unless stop is called first;
	// stop reports whether it prevented the call.
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// admission is one host's scheduler. Its state is per (host, cell): it is
// built by New, held by the Host, and nothing of it is package-level.
type admission struct {
	clock   clock
	running int           // T = B
	queued  int           // Q, the host queue total
	maxWait time.Duration // the longest wait in a queue
	window  time.Duration // W
	alpha   float64       // the EWMA's weight per tick
	// deadlines are the slot deadlines per route class (Q15a); a copy per
	// host, so a test can shorten its own.
	deadlines map[routeClass]slotDeadlines
	// routes classifies a request by the cells' route table.
	routes *routeClassifier

	// byID is each cell's share, by cell id; fixed after New.
	byID map[CellID]*cellShare

	mu       sync.Mutex
	cells    []*cellShare // spec order; fixed after New
	held     int          // slots held across the host
	lastTick time.Time    // the end of the last whole tick
	rr       int          // the cell the round robin looks at first
}

// cellShare is one cell's part of the scheduler. Guarded by admission.mu,
// except fan, a channel.
type cellShare struct {
	idx     int
	holding int // request slots held now
	// fanHolding is the fan-out tokens held now; their time counts toward
	// the cell's busy time with the slots' (§10.3.4).
	fanHolding int
	t          time.Time // when acc was last brought up to date
	acc        float64   // slot-nanoseconds since the last tick
	busy       float64   // the EWMA of slots held on average
	released   time.Time // the last release; zero if none
	waiters    []*waiter // FIFO
	// fan is the cell's fan-out tokens (§10.3.6).
	fan chan struct{}
}

// waiter is one queued request.
type waiter struct {
	c       *cellShare
	bounded bool
	done    chan struct{} // closed when granted or refused
	granted bool
	refused bool
	stop    func() bool // the longest wait's timer
}

// newAdmission is the scheduler for the cells ids, or nil when there is none: the
// host has one cell (a pass-through, §10.1), or admission is disabled.
func newAdmission(ids []CellID, opts AdmissionOptions, clk clock) *admission {
	if opts.Disabled || len(ids) <= 1 {
		return nil
	}
	procs := runtime.GOMAXPROCS(0)
	running := opts.InFlight
	if running <= 0 {
		running = max(8, 8*procs)
	}
	queued := opts.Queued
	if queued <= 0 {
		queued = 2 * running
	}
	maxWait := opts.MaxWait
	if maxWait <= 0 {
		maxWait = defaultMaxWait
	}
	a := &admission{
		clock:     clk,
		running:   running,
		queued:    queued,
		maxWait:   maxWait,
		window:    activeWindow,
		alpha:     math.Pow(0.5, float64(busyTick)/float64(busyHalfLife)),
		deadlines: defaultDeadlines(),
		routes:    newRouteClassifier(),
		byID:      make(map[CellID]*cellShare, len(ids)),
	}
	now := clk.Now()
	a.lastTick = now
	tokens := max(1, procs/2)
	for i, id := range ids {
		c := &cellShare{idx: i, t: now, fan: make(chan struct{}, tokens)}
		a.cells = append(a.cells, c)
		a.byID[id] = c
	}
	return a
}

// slots is what the cell's busy time integrates.
func (c *cellShare) slots() float64 { return float64(c.holding + c.fanHolding) }

// advanceLocked brings every cell's busy time up to now: the exact integral
// of slots held, folded into the EWMA at each 250 ms tick. a.mu is held.
func (a *admission) advanceLocked(now time.Time) {
	if now.Before(a.lastTick) {
		return // a clock that went back: nothing is integrated
	}
	elapsed := now.Sub(a.lastTick)
	if k := int64(elapsed / busyTick); k > 0 {
		end := a.lastTick.Add(busyTick)
		for _, c := range a.cells {
			c.acc += c.slots() * float64(end.Sub(c.t))
			c.busy = a.alpha*c.busy + (1-a.alpha)*c.acc/float64(busyTick)
			c.acc = 0
			c.t = end
		}
		a.lastTick = end
		// The remaining whole ticks saw no change, so each folded in the
		// cell's constant slots.
		if rest := k - 1; rest > 0 {
			w := math.Pow(a.alpha, float64(rest))
			for _, c := range a.cells {
				c.busy = w*c.busy + (1-w)*c.slots()
			}
			a.lastTick = a.lastTick.Add(time.Duration(rest) * busyTick)
			for _, c := range a.cells {
				c.t = a.lastTick
			}
		}
	}
	for _, c := range a.cells {
		if now.After(c.t) {
			c.acc += c.slots() * float64(now.Sub(c.t))
			c.t = now
		}
	}
}

// activeLocked reports whether c counts toward A at now (§10.4.1).
func (a *admission) activeLocked(c *cellShare, now time.Time) bool {
	return c.holding > 0 || len(c.waiters) > 0 ||
		(!c.released.IsZero() && now.Sub(c.released) < a.window)
}

// activeCountLocked is A, with asking counted whether or not it is active.
func (a *admission) activeCountLocked(asking *cellShare, now time.Time) int {
	n := 0
	for _, c := range a.cells {
		if c == asking || a.activeLocked(c, now) {
			n++
		}
	}
	return n
}

// params are the share s, the borrowing cap and the per-cell queue bound at
// A active cells (§10.4.1, §10.4.2).
func (a *admission) params(active int) (share, borrow, queue int) {
	active = max(1, active)
	share = ceilDiv(a.running, active)
	borrow = max(share, a.running-(active-1))
	queue = max(1, ceilDiv(a.queued, active))
	return share, borrow, queue
}

func ceilDiv(x, y int) int { return (x + y - 1) / y }

// cpuShareLocked is c's busy-time share over the active cells: busy_c / Σ
// busy, 0 when the sum is 0 (§10.3.4).
func (a *admission) cpuShareLocked(c *cellShare, now time.Time) float64 {
	var sum float64
	for _, o := range a.cells {
		if o == c || a.activeLocked(o, now) {
			sum += o.busy
		}
	}
	if sum <= 0 {
		return 0
	}
	return c.busy / sum
}

// overShareLocked reports whether c is over its CPU share, 1/A, while
// another cell is active (decision Q16): then it may not borrow.
func (a *admission) overShareLocked(c *cellShare, active int, now time.Time) bool {
	return active > 1 && a.cpuShareLocked(c, now) > 1/float64(active)
}

// rankLocked orders waiting cells: max(0, share_c − 1/A). Every cell at or
// under its share ranks 0, and those over it go after, the largest last.
func (a *admission) rankLocked(c *cellShare, active int, now time.Time) float64 {
	return max(0, a.cpuShareLocked(c, now)-1/float64(max(1, active)))
}

// mayBorrowLocked reports whether a request of c may take a slot above the
// share s: only bounded work (Q15b), and never a cell over its CPU share
// while another is active (Q16).
func (a *admission) mayBorrowLocked(c *cellShare, bounded bool, active int, now time.Time) bool {
	return bounded && !a.overShareLocked(c, active, now)
}

// acquire waits for a slot for one request of c, per §10.4.2. bounded is
// the route's time class. It returns errAdmissionBusy when c's queue is full
// or the longest wait passes, and ctx's error when ctx ends first. Either
// way the request's work has not run.
//
// An arrival joins its cell's FIFO and the grant runs at once: it is granted
// then if a slot is free and the rules of dispatchLocked give it one, which
// is the arrival rule of §10.4.2 (a slot free, the cell under its cap, no
// one ahead of it in its own queue).
func (a *admission) acquire(ctx context.Context, c *cellShare, bounded bool) error {
	a.mu.Lock()
	now := a.clock.Now()
	a.advanceLocked(now)
	_, _, queue := a.params(a.activeCountLocked(c, now))
	// Only new arrivals meet the bound: waiters already queued when A rose
	// are never trimmed (decision Q17).
	if len(c.waiters) >= queue {
		a.mu.Unlock()
		return errAdmissionBusy
	}
	w := &waiter{c: c, bounded: bounded, done: make(chan struct{}), stop: func() bool { return false }}
	c.waiters = append(c.waiters, w)
	a.dispatchLocked(now)
	if w.granted {
		a.mu.Unlock()
		return nil
	}
	w.stop = a.clock.AfterFunc(a.maxWait, func() { a.expire(w) })
	a.mu.Unlock()

	select {
	case <-w.done:
	case <-ctx.Done():
		a.mu.Lock()
		granted := w.granted
		if !granted && !w.refused {
			a.removeLocked(w)
			w.refused = true
			w.stop()
			now := a.clock.Now()
			a.advanceLocked(now)
			a.dispatchLocked(now)
		}
		a.mu.Unlock()
		if granted {
			a.release(c)
		}
		return ctx.Err()
	}
	if w.refused {
		return errAdmissionBusy
	}
	return nil
}

// expire refuses w when its longest wait passes before a grant.
func (a *admission) expire(w *waiter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if w.granted || w.refused {
		return
	}
	a.removeLocked(w)
	w.refused = true
	close(w.done)
	now := a.clock.Now()
	a.advanceLocked(now)
	a.dispatchLocked(now)
}

// removeLocked takes w out of its cell's queue.
func (a *admission) removeLocked(w *waiter) {
	q := w.c.waiters
	for i, o := range q {
		if o == w {
			w.c.waiters = append(q[:i:i], q[i+1:]...)
			return
		}
	}
}

// grantLocked gives c a slot.
func (a *admission) grantLocked(c *cellShare) {
	c.holding++
	a.held++
	a.rr = (c.idx + 1) % len(a.cells)
}

// release gives back a slot of c and hands it on.
func (a *admission) release(c *cellShare) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.clock.Now()
	a.advanceLocked(now)
	c.holding--
	a.held--
	c.released = now
	a.dispatchLocked(now)
}

// dispatchLocked grants free slots to waiters, in the two tiers of §10.4.2:
// first cells holding fewer than s, then cells that may borrow, below their
// borrowing cap. Within a tier, by rank, then round robin.
func (a *admission) dispatchLocked(now time.Time) {
	for a.held < a.running {
		c := a.pickLocked(now)
		if c == nil {
			return
		}
		w := c.waiters[0]
		c.waiters = c.waiters[1:]
		w.stop()
		w.granted = true
		a.grantLocked(c)
		close(w.done)
	}
}

// pickLocked is the cell whose head waiter gets the next free slot, or nil.
func (a *admission) pickLocked(now time.Time) *cellShare {
	active := a.activeCountLocked(nil, now)
	share, borrow, _ := a.params(active)
	for tier := 1; tier <= 2; tier++ {
		var best *cellShare
		bestRank := math.Inf(1)
		n := len(a.cells)
		for i := 0; i < n; i++ {
			c := a.cells[(a.rr+i)%n]
			if len(c.waiters) == 0 {
				continue
			}
			switch tier {
			case 1:
				if c.holding >= share {
					continue
				}
			case 2:
				if c.holding >= borrow || !a.mayBorrowLocked(c, c.waiters[0].bounded, active, now) {
					continue
				}
			}
			if r := a.rankLocked(c, active, now); r < bestRank {
				best, bestRank = c, r
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// fanOut takes one of c's fan-out tokens, counting its time toward c's busy
// time until it is given back.
func (a *admission) fanOut(ctx context.Context, c *cellShare) (func(), bool) {
	select {
	case c.fan <- struct{}{}:
	case <-ctx.Done():
		return nil, false
	}
	a.mu.Lock()
	a.advanceLocked(a.clock.Now())
	c.fanHolding++
	a.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			a.advanceLocked(a.clock.Now())
			c.fanHolding--
			a.mu.Unlock()
			<-c.fan
		})
	}, true
}

// slot is one admitted request's hold, and the server.Admission its
// handlers find in their context. The slot is held from the grant until the
// handler returns, except while Park waits, and is given back at once by a
// successful Hijack (an upgraded socket holds a slot only for its
// handshake).
type slot struct {
	a       *admission
	c       *cellShare
	bounded bool

	mu   sync.Mutex
	held bool
}

var _ server.Admission = (*slot)(nil)

// give gives the slot back if it is held, and reports whether it was.
func (s *slot) give() bool {
	s.mu.Lock()
	held := s.held
	s.held = false
	s.mu.Unlock()
	if held {
		s.a.release(s.c)
	}
	return held
}

// Park is server.Admission's: the slot is given back while wait runs, and
// queued for again under the same cell, with the same time class.
func (s *slot) Park(ctx context.Context, wait func(context.Context) error) error {
	if !s.give() {
		return wait(ctx)
	}
	werr := wait(ctx)
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.a.acquire(ctx, s.c, s.bounded); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if werr != nil {
			return werr
		}
		return server.ErrParkBusy
	}
	s.mu.Lock()
	s.held = true
	s.mu.Unlock()
	return werr
}

// FanOut is server.Admission's.
func (s *slot) FanOut(ctx context.Context) (func(), bool) {
	return s.a.fanOut(ctx, s.c)
}
