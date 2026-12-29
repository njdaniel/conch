// Package fairshare is the fair-share slot pool of the multi-community design
// (docs/design/multi-community/10-p2-cells.md §10.4 and §10.5, issue #3284).
//
// Input: callers asking for one of a pool's T running slots, each under an
// explicit ShareKey. Output: a slot (and the function that gives it back),
// or a refusal, ErrBusy, when the key's queue is full or its wait runs out.
// It owns the slots, the per-key FIFOs and the per-key activity; nothing of
// it is package-level, so every pool is its own. Rate (rate.go, issue #3286)
// applies the same share to a host token bucket, for budgets counted per
// window rather than held.
//
// The rule, §10.4: a key is active while it holds a slot, waits, or released
// one or was refused one within the activity window W. Counting a refusal
// keeps a key that only ever asks with TryAcquire (or meets a full queue)
// in A between its retries, so a key holding every slot is held to its
// share and the refused key gets the next one freed (#3286 review). With A active keys, a key's share is
// s = ceil(T / A) and its queue bound max(1, ceil(Q / A)). While another key
// waits a key may hold up to s; otherwise it may borrow up to
// max(s, T − (A − 1)), so while two or more keys are active none holds every
// slot (for T ≥ 2). A freed slot goes first to keys under s, then to keys
// under their borrowing cap; within a tier by rank, then to the key granted
// least recently. With one key the pool is a plain bounded pool of T running
// and Q queued: exactly the per-server pools it replaces.
//
// The per-cell admission of internal/cellhost (#3285) is a pool too (#3301):
// its busy-time rank and its CPU-share borrowing limit (decision Q16) are a
// Policy, and its unbounded routes ask with Request.NoBorrow (decision Q15b).
// One copy of the rule serves every caller.
package fairshare

import (
	"context"
	"errors"
	"math"
	"sync"
	"time"
)

// ShareKey is what a fair share is counted by. It is opaque: callers build
// it only with the constructors below, so P3 can add a kind without changing
// any pool. The key is an argument of every call, never a property of the
// caller: nothing ties a pool to a cell.
type ShareKey struct {
	kind byte
	id   string
}

const (
	kindCommunity    byte = 1
	kindUnattributed byte = 2
)

// Community is the key of one community, by its opaque id (never its slug,
// so a rename does not move a share). The P2 key of every cell-local
// budget. An empty id gives the zero key, which no pool accepts.
func Community(id string) ShareKey {
	if id == "" {
		return ShareKey{}
	}
	return ShareKey{kind: kindCommunity, id: id}
}

// Unattributed is reserved for P3's instance sign-in (decision Q10).
// Nothing in P2 builds it.
func Unattributed() ShareKey { return ShareKey{kind: kindUnattributed} }

// IsZero reports whether k is the zero key, built by no constructor.
func (k ShareKey) IsZero() bool { return k.kind == 0 }

// String names the key for a test failure. It is never logged with
// anything secret, and the id is a community's opaque id.
func (k ShareKey) String() string {
	switch k.kind {
	case kindCommunity:
		return "community:" + k.id
	case kindUnattributed:
		return "unattributed"
	}
	return "zero"
}

// ErrBusy is a refusal: the key's queue was full, or its wait passed the
// pool's longest. Either way the caller's work has not run.
var ErrBusy = errors.New("fairshare: at capacity")

// errZeroKey refuses the zero key: a caller that forgot its key must not
// silently share one with every other such caller.
var errZeroKey = errors.New("fairshare: no share key")

// Clock is a pool's time: real by default, fake in tests.
type Clock interface {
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

// DefaultActiveWindow is W, §10.4.1.
const DefaultActiveWindow = 10 * time.Second

// Options configure a pool. Fields join as the budgets that need them do
// (instance quotas are P4's).
type Options struct {
	// Running is T, the slots held at once across every key. At least 1.
	Running int
	// Queued is Q, the host queue total the per-key bound divides. Zero
	// means no queue: a request that cannot be granted at once is refused.
	Queued int
	// MaxWait is the longest a request waits before it is refused. Zero
	// means no waiting, as Queued zero does.
	MaxWait time.Duration
	// ActiveWindow is W. Zero means DefaultActiveWindow.
	ActiveWindow time.Duration
	// Rank orders keys within a grant tier, lowest first. Nil is 0 for
	// every key. It is called with the pool's lock held, so it must not
	// call back into the pool. A Policy's Rank takes its place.
	Rank func(ShareKey) float64
	// Policy is what a caller adds to the rule (admission's busy-time rank
	// and its borrowing limit). Nil adds nothing.
	Policy Policy
	// Clock is the pool's time. Nil is the real clock.
	Clock Clock
}

// Policy is a caller's part of the rule, for a pool whose order and
// borrowing depend on state the caller keeps (admission's busy time,
// §10.3.4). Every method is called with the pool's lock held: it must not
// call back into the pool, and any lock it takes must never be held by
// its caller while that caller calls the pool.
type Policy interface {
	// Rank orders keys within a grant tier, lowest first.
	Rank(key ShareKey, v View) float64
	// MayBorrow reports whether key may take a slot above its share s
	// now; false holds it to s (decision Q16). A Request's NoBorrow holds
	// a request to s whatever this answers.
	MayBorrow(key ShareKey, v View) bool
	// Changed is called as the slots key holds change by delta (+1 at a
	// grant, -1 at a release), at now, before the pool's own count moves.
	Changed(key ShareKey, delta int, now time.Time)
}

// View is the pool's state as a Policy sees it during one call; it is not
// valid after the call returns.
type View struct {
	p      *Pool
	now    time.Time
	active int
}

// Now is the pool's time of the decision.
func (v View) Now() time.Time { return v.now }

// Active is A, the number of active keys (§10.4.1).
func (v View) Active() int { return v.active }

// IsActive reports whether key counts toward A now.
func (v View) IsActive(key ShareKey) bool {
	k := v.p.keys[key]
	return k != nil && v.p.activeLocked(k, v.now)
}

// Request is one request's part in the rule beyond its key.
type Request struct {
	// NoBorrow holds the request to its key's share s: it never takes a
	// slot above it (admission's unbounded routes, decision Q15b). While
	// it is its key's head waiter, the key's later requests wait behind
	// it (FIFO).
	//
	// NoBorrow requests also never hold a pool's last slot between them,
	// whatever their keys (issue #3420): of a pool of T >= 2 they hold at
	// most T - 1, so work whose time its client sets always leaves a slot
	// for work whose time the server sets. A NoBorrow request held back by
	// that alone lets its key's first other request pass it.
	NoBorrow bool
}

// Pool is one fair-share budget. Build it with New; it is safe for
// concurrent use.
type Pool struct {
	name    string
	running int
	queued  int
	maxWait time.Duration
	window  time.Duration
	rank    func(ShareKey) float64
	policy  Policy
	clock   Clock

	mu   sync.Mutex
	keys map[ShareKey]*keyState
	held int // slots held across every key
	// noBorrowHeld is how many of held are NoBorrow requests'.
	noBorrowHeld int
	seq          uint64 // grant and arrival counter, for the round robin and FIFO
}

// keyState is one key's part of a pool. Guarded by Pool.mu.
type keyState struct {
	key      ShareKey
	holding  int
	waiters  []*waiter // FIFO
	released time.Time // the last release; zero if none
	refused  time.Time // the last refused request; zero if none
	// lastGrant orders the round robin: the key granted least recently
	// goes first. Zero for a key never granted, which then goes first.
	lastGrant uint64
}

type waiter struct {
	k        *keyState
	seq      uint64
	noBorrow bool
	done     chan struct{} // closed when granted or refused
	granted  bool
	refused  bool
	stop     func() bool
}

// New builds a pool. name is for the caller's messages; the pool logs
// nothing.
func New(name string, opts Options) *Pool {
	p := &Pool{
		name:    name,
		running: max(1, opts.Running),
		queued:  max(0, opts.Queued),
		maxWait: max(0, opts.MaxWait),
		window:  opts.ActiveWindow,
		rank:    opts.Rank,
		policy:  opts.Policy,
		clock:   opts.Clock,
		keys:    make(map[ShareKey]*keyState),
	}
	if p.window <= 0 {
		p.window = DefaultActiveWindow
	}
	if p.clock == nil {
		p.clock = realClock{}
	}
	if p.maxWait == 0 {
		p.queued = 0
	}
	return p
}

// Name is the name the pool was built with.
func (p *Pool) Name() string { return p.name }

// Running is T.
func (p *Pool) Running() int { return p.running }

// Queued is Q.
func (p *Pool) Queued() int { return p.queued }

// MaxWait is the longest wait.
func (p *Pool) MaxWait() time.Duration { return p.maxWait }

// KeyUsage is what one key holds and has waiting.
type KeyUsage struct{ Holding, Waiting int }

// Usage reports what each of keys holds and has waiting, in one snapshot,
// for tests and metrics.
func (p *Pool) Usage(keys ...ShareKey) []KeyUsage {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]KeyUsage, len(keys))
	for i, key := range keys {
		if k := p.keys[key]; k != nil {
			out[i] = KeyUsage{Holding: k.holding, Waiting: len(k.waiters)}
		}
	}
	return out
}

// Acquire waits for a slot under key, per §10.4. It returns ErrBusy when the
// key's queue is full or the longest wait passes, and ctx's error when ctx
// ends first; the caller's work has not run in either case. release gives
// the slot back; calling it more than once does nothing more.
func (p *Pool) Acquire(ctx context.Context, key ShareKey) (release func(), err error) {
	return p.AcquireRequest(ctx, key, Request{})
}

// AcquireRequest is Acquire for a request with its own part in the rule.
func (p *Pool) AcquireRequest(ctx context.Context, key ShareKey, req Request) (release func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := p.enqueueRequest(key, req)
	if err != nil {
		return nil, err
	}
	return p.await(ctx, w)
}

// enqueue is Acquire's arrival: the request is granted at once, queued with
// its longest wait running, or refused.
func (p *Pool) enqueue(key ShareKey) (*waiter, error) {
	return p.enqueueRequest(key, Request{})
}

func (p *Pool) enqueueRequest(key ShareKey, req Request) (*waiter, error) {
	if key.IsZero() {
		return nil, errZeroKey
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	k := p.keyLocked(key)
	w, ok := p.arriveLocked(k, now, p.queueBoundLocked(k, now), req)
	if !ok {
		k.refused = now
		return nil, ErrBusy
	}
	if !w.granted {
		w.stop = p.clock.AfterFunc(p.maxWait, func() { p.expire(w) })
	}
	return w, nil
}

// await waits for w's grant or refusal, or for ctx to end.
func (p *Pool) await(ctx context.Context, w *waiter) (func(), error) {
	k := w.k
	select {
	case <-w.done:
	case <-ctx.Done():
		p.mu.Lock()
		granted := w.granted
		if !granted && !w.refused {
			p.removeLocked(w)
			w.refused = true
			w.stop()
			now := p.clock.Now()
			p.dispatchLocked(now)
			p.pruneLocked(k, now)
		}
		p.mu.Unlock()
		if granted {
			// Granted as ctx ended: the slot goes straight back.
			p.releaser(w)()
		}
		return nil, ctx.Err()
	}
	if w.refused {
		return nil, ErrBusy
	}
	return p.releaser(w), nil
}

// TryAcquire takes a slot under key only if the rule grants one at once.
func (p *Pool) TryAcquire(key ShareKey) (release func(), ok bool) {
	if key.IsZero() {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	k := p.keyLocked(key)
	w, ok := p.arriveLocked(k, now, 1, Request{})
	if !ok || !w.granted {
		if ok {
			p.removeLocked(w)
		}
		k.refused = now
		return nil, false
	}
	return p.releaser(w), true
}

// keyLocked is key's state, made on first use.
func (p *Pool) keyLocked(key ShareKey) *keyState {
	k := p.keys[key]
	if k == nil {
		k = &keyState{key: key}
		p.keys[key] = k
	}
	return k
}

// queueBoundLocked is k's queue bound now, with k counted as active.
func (p *Pool) queueBoundLocked(k *keyState, now time.Time) int {
	_, _, queue := p.params(p.activeCountLocked(k, now))
	return queue
}

// arriveLocked queues a waiter for k when its queue is under bound, and runs
// the grant at once: it is granted then if a slot is free and the rule gives
// it one. ok is false when k's queue was full.
//
// Only new arrivals meet the bound: waiters already queued when A rose are
// never trimmed (decision Q17). A full queue does not refuse a request the
// pool has kept its last slot for (Request.NoBorrow): it is granted at once
// if the rule gives it that slot, behind any earlier such waiter, and is
// refused if not.
func (p *Pool) arriveLocked(k *keyState, now time.Time, bound int, req Request) (*waiter, bool) {
	// A pool with no queue still grants a free slot at once, so its bound
	// is one place, held only for the grant below.
	if p.queued == 0 {
		bound = 1
	}
	full := len(k.waiters) >= bound
	if full && (req.NoBorrow || !p.noBorrowFullLocked()) {
		return nil, false
	}
	p.seq++
	w := &waiter{k: k, seq: p.seq, noBorrow: req.NoBorrow, done: make(chan struct{}), stop: func() bool { return false }}
	k.waiters = append(k.waiters, w)
	p.dispatchLocked(now)
	if !w.granted && (full || p.queued == 0) {
		p.removeLocked(w)
		return nil, false
	}
	return w, true
}

// releaser is the release function of the slot w was granted.
func (p *Pool) releaser(w *waiter) func() {
	var once sync.Once
	return func() { once.Do(func() { p.release(w) }) }
}

func (p *Pool) release(w *waiter) {
	k := w.k
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	if p.policy != nil {
		p.policy.Changed(k.key, -1, now)
	}
	k.holding--
	p.held--
	if w.noBorrow {
		p.noBorrowHeld--
	}
	k.released = now
	p.dispatchLocked(now)
}

// expire refuses w when its longest wait passes before a grant.
func (p *Pool) expire(w *waiter) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w.granted || w.refused {
		return
	}
	p.removeLocked(w)
	w.refused = true
	close(w.done)
	now := p.clock.Now()
	p.dispatchLocked(now)
	p.pruneLocked(w.k, now)
}

func (p *Pool) removeLocked(w *waiter) {
	q := w.k.waiters
	for i, o := range q {
		if o == w {
			w.k.waiters = append(q[:i:i], q[i+1:]...)
			return
		}
	}
}

// activeLocked reports whether k counts toward A at now (§10.4.1).
func (p *Pool) activeLocked(k *keyState, now time.Time) bool {
	return k.holding > 0 || len(k.waiters) > 0 ||
		(!k.released.IsZero() && now.Sub(k.released) < p.window) ||
		(!k.refused.IsZero() && now.Sub(k.refused) < p.window)
}

// activeCountLocked is A, with asking counted whether or not it is active.
func (p *Pool) activeCountLocked(asking *keyState, now time.Time) int {
	n := 0
	for _, k := range p.keys {
		if k == asking || p.activeLocked(k, now) {
			n++
		}
	}
	return n
}

// params are the share s, the borrowing cap and the per-key queue bound at
// A active keys (§10.4.1, §10.4.2).
func (p *Pool) params(active int) (share, borrow, queue int) {
	return Params(p.running, p.queued, active)
}

// Params are the share s, the borrowing cap and the per-key queue bound of
// a pool of running slots and a host queue of queued at active keys
// (§10.4.1, §10.4.2): s = ceil(T / A), the cap max(s, T − (A − 1)) and the
// bound max(1, ceil(Q / A)). An active below 1 counts as 1.
func Params(running, queued, active int) (share, borrow, queue int) {
	active = max(1, active)
	share = ceilDiv(running, active)
	borrow = max(share, running-(active-1))
	queue = max(1, ceilDiv(queued, active))
	return share, borrow, queue
}

func ceilDiv(x, y int) int { return (x + y - 1) / y }

// pruneLocked forgets k once it is no longer active, so a pool's memory is
// bounded by its active keys. A key forgotten loses only its place in the
// round robin, which a key idle for W no longer needs.
func (p *Pool) pruneLocked(k *keyState, now time.Time) {
	if !p.activeLocked(k, now) {
		delete(p.keys, k.key)
	}
}

// dispatchLocked grants free slots to waiters, in the two tiers of §10.4.2.
func (p *Pool) dispatchLocked(now time.Time) {
	for p.held < p.running {
		w := p.pickLocked(now)
		if w == nil {
			break
		}
		k := w.k
		p.removeLocked(w)
		w.stop()
		w.granted = true
		if p.policy != nil {
			p.policy.Changed(k.key, +1, now)
		}
		k.holding++
		p.held++
		if w.noBorrow {
			p.noBorrowHeld++
		}
		p.seq++
		k.lastGrant = p.seq
		close(w.done)
	}
	// Forget keys gone idle, so the map holds only active keys. The keys
	// are few (one per community in P2), and this runs at each change.
	for key, k := range p.keys {
		if !p.activeLocked(k, now) {
			delete(p.keys, key)
		}
	}
}

// pickLocked is the waiter that gets the next free slot, or nil: of each key,
// its next waiter (nextLocked); of the keys, tier 1, those under s; then tier
// 2, those under the borrowing cap whose next waiter may borrow. Within a
// tier by rank, then the key granted least recently, then the oldest waiter.
func (p *Pool) pickLocked(now time.Time) *waiter {
	active := p.activeCountLocked(nil, now)
	v := View{p: p, now: now, active: active}
	share, borrow, _ := p.params(active)
	for tier, limit := range [2]int{share, borrow} {
		var best *waiter
		bestRank := math.Inf(1)
		for _, k := range p.keys {
			w := p.nextLocked(k)
			if w == nil || k.holding >= limit {
				continue
			}
			if tier == 1 && k.holding >= share && !p.mayBorrowLocked(w, v) {
				continue
			}
			r := 0.0
			switch {
			case p.policy != nil:
				r = p.policy.Rank(k.key, v)
			case p.rank != nil:
				r = p.rank(k.key)
			}
			if best == nil || r < bestRank ||
				(r == bestRank && (k.lastGrant < best.k.lastGrant ||
					(k.lastGrant == best.k.lastGrant && w.seq < best.seq))) {
				best, bestRank = w, r
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}

// nextLocked is the waiter of k that a free slot would go to: the head of
// its queue, or, while NoBorrow requests hold every slot they may (all but
// the pool's last), the first that is not one. Nil when k has none.
func (p *Pool) nextLocked(k *keyState) *waiter {
	full := p.noBorrowFullLocked()
	for _, w := range k.waiters {
		if !w.noBorrow || !full {
			return w
		}
	}
	return nil
}

// noBorrowFullLocked reports whether NoBorrow requests hold every slot they
// may between them: all but the pool's last, of a pool of two or more.
func (p *Pool) noBorrowFullLocked() bool {
	return p.running > 1 && p.noBorrowHeld >= p.running-1
}

// mayBorrowLocked reports whether w may take a slot above its key's share:
// not a NoBorrow request, and not of a key its Policy holds to s.
func (p *Pool) mayBorrowLocked(w *waiter, v View) bool {
	if w.noBorrow {
		return false
	}
	return p.policy == nil || p.policy.MayBorrow(w.k.key, v)
}
