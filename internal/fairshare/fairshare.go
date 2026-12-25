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
// The per-cell admission of internal/cellhost (#3285) applies the same rule
// with its own busy-time rank and its route-class borrowing limit woven into
// its scheduler; it predates this package and keeps its own copy (§10.3.7).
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
	// call back into the pool.
	Rank func(ShareKey) float64
	// Clock is the pool's time. Nil is the real clock.
	Clock Clock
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
	clock   Clock

	mu   sync.Mutex
	keys map[ShareKey]*keyState
	held int    // slots held across every key
	seq  uint64 // grant and arrival counter, for the round robin and FIFO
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
	k       *keyState
	seq     uint64
	done    chan struct{} // closed when granted or refused
	granted bool
	refused bool
	stop    func() bool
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
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w, err := p.enqueue(key)
	if err != nil {
		return nil, err
	}
	return p.await(ctx, w)
}

// enqueue is Acquire's arrival: the request is granted at once, queued with
// its longest wait running, or refused.
func (p *Pool) enqueue(key ShareKey) (*waiter, error) {
	if key.IsZero() {
		return nil, errZeroKey
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	k := p.keyLocked(key)
	w, ok := p.arriveLocked(k, now, p.queueBoundLocked(k, now))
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
			p.releaser(k)()
		}
		return nil, ctx.Err()
	}
	if w.refused {
		return nil, ErrBusy
	}
	return p.releaser(k), nil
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
	w, ok := p.arriveLocked(k, now, 1)
	if !ok || !w.granted {
		if ok {
			p.removeLocked(w)
		}
		k.refused = now
		return nil, false
	}
	return p.releaser(k), true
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
// never trimmed (decision Q17).
func (p *Pool) arriveLocked(k *keyState, now time.Time, bound int) (*waiter, bool) {
	// A pool with no queue still grants a free slot at once, so its bound
	// is one place, held only for the grant below.
	if p.queued == 0 {
		bound = 1
	}
	if len(k.waiters) >= bound {
		return nil, false
	}
	p.seq++
	w := &waiter{k: k, seq: p.seq, done: make(chan struct{}), stop: func() bool { return false }}
	k.waiters = append(k.waiters, w)
	p.dispatchLocked(now)
	if !w.granted && p.queued == 0 {
		p.removeLocked(w)
		return nil, false
	}
	return w, true
}

// releaser is the release function of one slot of k.
func (p *Pool) releaser(k *keyState) func() {
	var once sync.Once
	return func() { once.Do(func() { p.release(k) }) }
}

func (p *Pool) release(k *keyState) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.clock.Now()
	k.holding--
	p.held--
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
	active = max(1, active)
	share = ceilDiv(p.running, active)
	borrow = max(share, p.running-(active-1))
	queue = max(1, ceilDiv(p.queued, active))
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
		k := p.pickLocked(now)
		if k == nil {
			break
		}
		w := k.waiters[0]
		k.waiters = k.waiters[1:]
		w.stop()
		w.granted = true
		k.holding++
		p.held++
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

// pickLocked is the key whose head waiter gets the next free slot, or nil:
// tier 1, keys under s; then tier 2, keys under the borrowing cap. Within a
// tier by rank, then the key granted least recently, then the oldest head
// waiter.
func (p *Pool) pickLocked(now time.Time) *keyState {
	share, borrow, _ := p.params(p.activeCountLocked(nil, now))
	for _, limit := range [2]int{share, borrow} {
		var best *keyState
		bestRank := math.Inf(1)
		for _, k := range p.keys {
			if len(k.waiters) == 0 || k.holding >= limit {
				continue
			}
			r := 0.0
			if p.rank != nil {
				r = p.rank(k.key)
			}
			if best == nil || r < bestRank ||
				(r == bestRank && (k.lastGrant < best.lastGrant ||
					(k.lastGrant == best.lastGrant && k.waiters[0].seq < best.waiters[0].seq))) {
				best, bestRank = k, r
			}
		}
		if best != nil {
			return best
		}
	}
	return nil
}
