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

	"github.com/njdaniel/conch/internal/fairshare"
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
	// webClientPerSlot sizes the web client's own limit: this many /app/
	// responses under way for each slot of B, so 32 on a 2-vCPU host.
	webClientPerSlot = 2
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
// It is the fair-share pool's clock, so one fake moves both.
type clock = fairshare.Clock

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func (realClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// admission is one host's scheduler. Its state is per (host, cell): it is
// built by New, held by the Host, and nothing of it is package-level.
//
// The fair-share rule itself (shares, queue bounds, the borrowing cap, the
// grant tiers and their order, FIFO, no trimming) is one fairshare.Pool,
// keyed by cell (#3301): admission adds only what is its own, the busy-time
// rank and the CPU-share borrowing limit (a fairshare.Policy, §10.3.4,
// decision Q16) and the route-class limit (Request.NoBorrow, decision Q15b).
type admission struct {
	clock   clock
	running int           // T = B
	queued  int           // Q, the host queue total
	maxWait time.Duration // the longest wait in a queue
	alpha   float64       // the EWMA's weight per tick
	// deadlines are the slot deadlines per route class (Q15a); a copy per
	// host, so a test can shorten its own.
	deadlines map[routeClass]slotDeadlines
	// routes classifies a request by the cells' route table.
	routes *routeClassifier

	// pool holds the slots, the queues and the activity of every cell.
	pool *fairshare.Pool
	// web is the web client's own limit (issue #3420): the /app/ responses
	// under way across the host, each cell under its own key. A request
	// takes a place here before it queues for a slot, and gives the slot
	// back as its response begins (slotWriter.Write), so a client that does
	// not read holds a place of this limit and never a slot.
	web *fairshare.Pool
	// byID is each cell's share, by cell id; fixed after New.
	byID map[CellID]*cellShare
	// byKey is each cell's share, by its pool key; fixed after New.
	byKey map[fairshare.ShareKey]*cellShare

	// mu guards the busy-time accounting and the release functions. The
	// pool calls admission's policy with its own lock held, and the policy
	// takes mu: so mu is never held while calling the pool.
	mu       sync.Mutex
	cells    []*cellShare // spec order; fixed after New
	held     int          // slots held across the host, the pool's, as holding
	lastTick time.Time    // the end of the last whole tick
}

// cellShare is one cell's part of the scheduler. Guarded by admission.mu,
// except key (fixed) and fan, a channel.
type cellShare struct {
	key fairshare.ShareKey
	// holding is the request slots held now: the pool's count, followed
	// through the policy's Changed in the same critical section, for the
	// busy time.
	holding int
	// fanHolding is the fan-out tokens held now; their time counts toward
	// the cell's busy time with the slots' (§10.3.4).
	fanHolding int
	t          time.Time // when acc was last brought up to date
	acc        float64   // slot-nanoseconds since the last tick
	busy       float64   // the EWMA of slots held on average
	// releases give back the pool slots the cell holds for bounded work, and
	// unboundedReleases those it holds for unbounded work, which the pool
	// counts apart (fairshare.Request.NoBorrow); any one gives back one slot
	// of its kind.
	releases, unboundedReleases []func()
	// fan is the cell's fan-out tokens (§10.3.6).
	fan chan struct{}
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
		alpha:     math.Pow(0.5, float64(busyTick)/float64(busyHalfLife)),
		deadlines: defaultDeadlines(),
		routes:    newRouteClassifier(),
		byID:      make(map[CellID]*cellShare, len(ids)),
		byKey:     make(map[fairshare.ShareKey]*cellShare, len(ids)),
	}
	a.pool = fairshare.New("admission", fairshare.Options{
		Running:      running,
		Queued:       queued,
		MaxWait:      maxWait,
		ActiveWindow: activeWindow,
		Policy:       policy{a},
		Clock:        clk,
	})
	a.web = fairshare.New("web client", fairshare.Options{
		Running:      webClientPerSlot * running,
		Queued:       queued,
		MaxWait:      maxWait,
		ActiveWindow: activeWindow,
		Clock:        clk,
	})
	now := clk.Now()
	a.lastTick = now
	tokens := max(1, procs/2)
	for _, id := range ids {
		c := &cellShare{key: fairshare.Community(string(id)), t: now, fan: make(chan struct{}, tokens)}
		a.cells = append(a.cells, c)
		a.byID[id] = c
		a.byKey[c.key] = c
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

// params are the share s, the borrowing cap and the per-cell queue bound at
// A active cells (§10.4.1, §10.4.2): the pool's own figures.
func (a *admission) params(active int) (share, borrow, queue int) {
	return fairshare.Params(a.running, a.queued, active)
}

// cpuShareLocked is c's busy-time share over the active cells: busy_c / Σ
// busy, 0 when the sum is 0 (§10.3.4). a.mu is held, and the pool's lock,
// for v.
func (a *admission) cpuShareLocked(c *cellShare, v fairshare.View) float64 {
	var sum float64
	for _, o := range a.cells {
		if o == c || v.IsActive(o.key) {
			sum += o.busy
		}
	}
	if sum <= 0 {
		return 0
	}
	return c.busy / sum
}

// policy is admission's part of the pool's rule. The pool calls it with its
// lock held; each method takes a.mu and brings the busy time up to the
// decision's time first.
type policy struct{ a *admission }

var _ fairshare.Policy = policy{}

// Rank orders waiting cells: max(0, share_c − 1/A). Every cell at or under
// its share ranks 0, and those over it go after, the largest last.
func (p policy) Rank(key fairshare.ShareKey, v fairshare.View) float64 {
	c := p.a.byKey[key]
	if c == nil {
		return 0
	}
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	p.a.advanceLocked(v.Now())
	active := max(1, v.Active())
	return max(0, p.a.cpuShareLocked(c, v)-1/float64(active))
}

// MayBorrow is decision Q16: a cell over its CPU share, 1/A, while another
// cell is active may not borrow. (Q15b, bounded work only, is each
// request's NoBorrow.) A key that is no cell's never borrows: fail closed.
func (p policy) MayBorrow(key fairshare.ShareKey, v fairshare.View) bool {
	c := p.a.byKey[key]
	if c == nil {
		return false
	}
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	p.a.advanceLocked(v.Now())
	active := v.Active()
	return active <= 1 || p.a.cpuShareLocked(c, v) <= 1/float64(active)
}

// Changed follows the cell's held slots for its busy time: the time up to
// now is integrated at the old count.
func (p policy) Changed(key fairshare.ShareKey, delta int, now time.Time) {
	c := p.a.byKey[key]
	if c == nil {
		return
	}
	p.a.mu.Lock()
	defer p.a.mu.Unlock()
	p.a.advanceLocked(now)
	c.holding += delta
	p.a.held += delta
}

// acquire waits for a slot for one request of c, per §10.4.2. bounded is
// the route's time class: only bounded work borrows above the share
// (decision Q15b). It returns errAdmissionBusy when c's queue is full or the
// longest wait passes, and ctx's error when ctx ends first. Either way the
// request's work has not run. Any other refusal of the pool is
// errAdmissionBusy too: fail closed.
//
// Unbounded work never holds the host's last slot (issue #3420): the pool
// leaves one of its slots to bounded work, whichever cells hold the rest.
func (a *admission) acquire(ctx context.Context, c *cellShare, bounded bool) error {
	rel, err := a.pool.AcquireRequest(ctx, c.key, fairshare.Request{NoBorrow: !bounded})
	if err != nil {
		return refusal(err)
	}
	a.mu.Lock()
	held := c.releasesOf(bounded)
	*held = append(*held, rel)
	a.mu.Unlock()
	return nil
}

// refusal is a pool's error as acquire reports it.
func refusal(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errAdmissionBusy
}

// webPlace waits for one of the web client's places under c, as acquire
// does for a slot; release gives it back.
func (a *admission) webPlace(ctx context.Context, c *cellShare) (release func(), err error) {
	release, err = a.web.Acquire(ctx, c.key)
	if err != nil {
		return nil, refusal(err)
	}
	return release, nil
}

// releasesOf is the release functions of c's slots of one time class.
func (c *cellShare) releasesOf(bounded bool) *[]func() {
	if bounded {
		return &c.releases
	}
	return &c.unboundedReleases
}

// release gives back a slot c holds for work of the time class, and hands
// it on.
func (a *admission) release(c *cellShare, bounded bool) {
	a.mu.Lock()
	held := c.releasesOf(bounded)
	n := len(*held)
	if n == 0 {
		a.mu.Unlock()
		return
	}
	rel := (*held)[n-1]
	(*held)[n-1] = nil
	*held = (*held)[:n-1]
	a.mu.Unlock()
	rel() // outside a.mu: the pool calls the policy, which takes it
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
// handshake) or by the first byte of a web client response, whose slow
// reader the web client's own limit bounds.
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
		s.a.release(s.c, s.bounded)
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
