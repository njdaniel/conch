package fairshare

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The pool's tests (design 10-p2-cells.md §10.4, issue #3284). Most run on a
// fake clock and drive the pool through enqueue and release, which are
// Acquire's own arrival and release, without goroutines: time passes only
// when the test says, and a refusal after the longest wait happens exactly
// at it. The tests through Acquire run under -race in make check.

// fakeClock is a clock whose time moves only by Advance.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if t.stopped || t.fired {
			return false
		}
		t.stopped = true
		return true
	}
}

// Advance moves the time on by d and runs every timer that came due.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	for _, t := range c.timers {
		if !t.stopped && !t.fired && !t.at.After(c.now) {
			t.fired = true
			due = append(due, t)
		}
	}
	c.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

// harness is a pool under test on a fake clock.
type harness struct {
	t   *testing.T
	p   *Pool
	clk *fakeClock
}

func newHarness(t *testing.T, running, queued int, maxWait time.Duration) *harness {
	t.Helper()
	clk := newFakeClock()
	return &harness{t: t, clk: clk, p: New("test", Options{Running: running, Queued: queued, MaxWait: maxWait, Clock: clk})}
}

func key(i int) ShareKey { return Community(fmt.Sprintf("c%02d", i)) }

// arrive enqueues one request under k: nil and ErrBusy when refused.
func (h *harness) arrive(k ShareKey) (*waiter, error) {
	h.t.Helper()
	return h.p.enqueue(k)
}

// mustArrive is arrive that the test expects to be accepted.
func (h *harness) mustArrive(k ShareKey) *waiter {
	h.t.Helper()
	w, err := h.arrive(k)
	if err != nil {
		h.t.Fatalf("arrival under %s refused: %v", k, err)
	}
	return w
}

// release gives back one slot held by k.
func (h *harness) release(k ShareKey) {
	h.t.Helper()
	h.p.mu.Lock()
	ks := h.p.keys[k]
	h.p.mu.Unlock()
	if ks == nil || ks.holding == 0 {
		h.t.Fatalf("release under %s, which holds nothing", k)
	}
	h.p.release(&waiter{k: ks})
}

func (h *harness) holding(k ShareKey) int {
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	if ks := h.p.keys[k]; ks != nil {
		return ks.holding
	}
	return 0
}

func (h *harness) waiting(k ShareKey) int {
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	if ks := h.p.keys[k]; ks != nil {
		return len(ks.waiters)
	}
	return 0
}

func (h *harness) held() int {
	h.p.mu.Lock()
	defer h.p.mu.Unlock()
	return h.p.held
}

// The share, the borrowing cap and the per-key queue bound of §10.4.1 and
// §10.4.2, with the worked examples of §10.4.3 and §10.4.4.
func TestParams(t *testing.T) {
	tests := []struct {
		running, queued, active int
		share, borrow, queueKey int
	}{
		{2, 8, 1, 2, 2, 8},  // the hash pool alone: exactly today
		{2, 8, 2, 1, 1, 4},  // §10.4.3, N = 2
		{2, 8, 10, 1, 1, 1}, // §10.4.3, N = 10
		{32, 64, 1, 32, 32, 64},
		{32, 64, 2, 16, 31, 32},
		{32, 64, 10, 4, 23, 7}, // §10.4.4
		{16, 32, 10, 2, 7, 4},  // §10.4.4, the droplet
	}
	for _, tc := range tests {
		t.Run(fmt.Sprintf("T%d/Q%d/A%d", tc.running, tc.queued, tc.active), func(t *testing.T) {
			p := New("test", Options{Running: tc.running, Queued: tc.queued, MaxWait: time.Second})
			s, b, q := p.params(tc.active)
			if s != tc.share || b != tc.borrow || q != tc.queueKey {
				t.Errorf("params = share %d, borrow %d, queue %d; want %d, %d, %d", s, b, q, tc.share, tc.borrow, tc.queueKey)
			}
		})
	}
}

// With one key the pool is a plain bounded pool: T running, Q queued, the
// rest refused at once, a waiter refused exactly at MaxWait, FIFO.
func TestOneKeyIsABoundedPool(t *testing.T) {
	for _, tc := range []struct{ running, queued int }{{2, 8}, {32, 64}} {
		t.Run(fmt.Sprintf("T%d", tc.running), func(t *testing.T) {
			h := newHarness(t, tc.running, tc.queued, 5*time.Second)
			k := key(0)
			for i := 0; i < tc.running; i++ {
				if w := h.mustArrive(k); !w.granted {
					t.Fatalf("arrival %d with a slot free was not granted", i)
				}
			}
			var queued []*waiter
			for i := 0; i < tc.queued; i++ {
				w := h.mustArrive(k)
				if w.granted {
					t.Fatalf("arrival %d past the running slots was granted", i)
				}
				queued = append(queued, w)
			}
			if _, err := h.arrive(k); !errors.Is(err, ErrBusy) {
				t.Fatalf("arrival past the queue = %v, want ErrBusy", err)
			}
			// FIFO: each release goes to the oldest waiter.
			h.release(k)
			if !queued[0].granted || queued[1].granted {
				t.Errorf("a release did not go to the oldest waiter")
			}
			h.clk.Advance(5*time.Second - time.Nanosecond)
			if queued[1].refused {
				t.Fatal("a waiter refused before MaxWait")
			}
			h.clk.Advance(time.Nanosecond)
			for i, w := range queued[1:] {
				if !w.refused {
					t.Errorf("waiter %d not refused at MaxWait", i+1)
				}
			}
			if got := h.held(); got != tc.running {
				t.Errorf("held = %d, want %d", got, tc.running)
			}
		})
	}
}

// A flooding key gets its own share and queue and is refused past them; a
// quiet key's request, started during the flood, is never refused and is
// granted ahead of the flooder's queue, within one release when a slot is
// held by the flooder (§10.4.3's table).
func TestFlooderAndQuietKeys(t *testing.T) {
	tests := []struct {
		name            string
		running, queued int
		keys            int // the flooder and keys−1 quiet ones
	}{
		{"hash pool N=2", 2, 8, 2},
		{"hash pool N=10", 2, 8, 10},
		{"budget 32 N=2", 32, 64, 2},
		{"budget 32 N=10", 32, 64, 10},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.running, tc.queued, 5*time.Second)
			flood := key(0)
			// Every quiet key has signed in recently, so all are active.
			for i := 1; i < tc.keys; i++ {
				h.mustArrive(key(i))
				h.release(key(i))
			}
			_, borrow, queue := h.p.params(tc.keys)
			// The flood: far more than the flooder's share and queue.
			refused := 0
			for i := 0; i < 10*(tc.running+tc.queued); i++ {
				if _, err := h.arrive(flood); errors.Is(err, ErrBusy) {
					refused++
				}
			}
			// Nobody else waits yet, so the flooder may borrow, but only up
			// to keeping one slot free for each other active key.
			if got := h.holding(flood); got > borrow {
				t.Errorf("the flooder holds %d, above its borrowing cap %d", got, borrow)
			}
			if got := h.waiting(flood); got != queue {
				t.Errorf("the flooder queues %d, want its bound %d", got, queue)
			}
			if refused == 0 {
				t.Error("the flooder's excess was not refused")
			}
			// Each quiet key's sign-in during the flood.
			var quiet []*waiter
			for i := 1; i < tc.keys; i++ {
				w, err := h.arrive(key(i))
				if err != nil {
					t.Fatalf("quiet key %d refused during the flood: %v", i, err)
				}
				quiet = append(quiet, w)
			}
			// Each release is one hash finishing. A quiet waiter goes ahead
			// of the flooder's queue, so the i-th needs at most i + 1
			// releases: its own place among the quiet waiters, plus one hash.
			for releases := 0; ; releases++ {
				pending := 0
				for i, w := range quiet {
					if w.refused {
						t.Fatalf("quiet key %d refused", i+1)
					}
					if !w.granted {
						pending++
						if bound := i + 1; releases > bound {
							t.Fatalf("quiet waiter %d still waiting after %d releases, bound %d", i+1, releases, bound)
						}
					}
				}
				if pending == 0 {
					break
				}
				// A hash ends: the flooder's if it holds one, else a quiet one.
				if h.holding(flood) > 0 {
					h.release(flood)
				} else {
					for i := 1; i < tc.keys; i++ {
						if h.holding(key(i)) > 0 {
							h.release(key(i))
							break
						}
					}
				}
			}
			if h.held() > tc.running {
				t.Errorf("held = %d, above T = %d", h.held(), tc.running)
			}
		})
	}
}

// While two or more keys wait, no key holds every running slot, and with
// ten keys at most T run at once across them all (the memory bound).
func TestNoKeyHoldsEverySlotWhileOthersWait(t *testing.T) {
	for _, n := range []int{2, 10} {
		t.Run(fmt.Sprintf("N%d", n), func(t *testing.T) {
			h := newHarness(t, 2, 8, time.Hour)
			// Every key has signed in within W, so all are active. (A key
			// alone may borrow both; there is no preemption when others
			// arrive, §10.4.2.)
			for i := 0; i < n; i++ {
				h.mustArrive(key(i))
				h.release(key(i))
			}
			for i := 0; i < n; i++ {
				for j := 0; j < 3; j++ {
					_, _ = h.arrive(key(i))
				}
			}
			for step := 0; step < 200; step++ {
				if h.held() > 2 {
					t.Fatalf("held = %d, above 2", h.held())
				}
				for i := 0; i < n; i++ {
					if h.holding(key(i)) == 2 {
						t.Fatalf("step %d: key %d holds both slots while others wait", step, i)
					}
				}
				// One holder finishes and asks again.
				for i := 0; i < n; i++ {
					k := key((i + step) % n)
					if h.holding(k) > 0 {
						h.release(k)
						_, _ = h.arrive(k)
						break
					}
				}
			}
		})
	}
}

// Work-conserving: a key alone may borrow every slot once the others have
// been idle for W; while another key was active within W it keeps one slot
// free for it.
func TestLendingWhenOthersIdle(t *testing.T) {
	tests := []struct {
		name     string
		running  int
		idle     time.Duration // since the other keys last released
		others   int
		wantHeld int
	}{
		{"T2 others idle past W", 2, DefaultActiveWindow, 1, 2},
		{"T2 other active within W", 2, DefaultActiveWindow - time.Second, 1, 1},
		{"T32 nine others idle past W", 32, DefaultActiveWindow, 9, 32},
		{"T32 nine others within W", 32, time.Second, 9, 23},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, tc.running, 2*tc.running, time.Hour)
			for i := 1; i <= tc.others; i++ {
				h.mustArrive(key(i))
				h.release(key(i))
			}
			h.clk.Advance(tc.idle)
			for i := 0; i < tc.running; i++ {
				_, _ = h.arrive(key(0))
			}
			if got := h.holding(key(0)); got != tc.wantHeld {
				t.Errorf("the busy key holds %d, want %d", got, tc.wantHeld)
			}
		})
	}
}

// No starvation over 10,000 synthetic acquisitions: ten keys, one flooding,
// nine each with one sign-in at a time. A quiet waiter is never refused and
// sees at most A − 1 grants to other keys before its own.
func TestNoStarvation(t *testing.T) {
	for _, running := range []int{2, 32} {
		t.Run(fmt.Sprintf("T%d", running), func(t *testing.T) {
			const n = 10
			h := newHarness(t, running, 4*running, time.Hour)
			rng := rand.New(rand.NewPCG(1, 2))
			type pending struct {
				w      *waiter
				others int
			}
			quiet := make(map[int]*pending) // a quiet key's one outstanding request
			holding := make([]int, n)       // what the test released from
			grants := 0
			// record notes w's grant and counts it against the others' waits.
			record := func(owner int) {
				grants++
				holding[owner]++
				for i, q := range quiet {
					if i != owner && q != nil && !q.w.granted {
						q.others++
						if q.others > n-1 {
							t.Fatalf("quiet key %d waited through %d grants to others", i, q.others)
						}
					}
				}
			}
			// sweep finds the grants made since the last look.
			flood := []*waiter{}
			sweep := func() {
				for i := 1; i < n; i++ {
					if q := quiet[i]; q != nil && q.w.granted && holding[i] == 0 {
						record(i)
					}
				}
				live := flood[:0]
				for _, w := range flood {
					if w.granted {
						record(0)
					} else {
						live = append(live, w)
					}
				}
				flood = live
			}
			for grants < 10_000 {
				switch r := rng.IntN(10); {
				case r < 5: // the flood
					if w, err := h.arrive(key(0)); err == nil {
						if w.granted {
							record(0)
						} else {
							flood = append(flood, w)
						}
					}
				case r < 7: // a quiet sign-in
					i := 1 + rng.IntN(n-1)
					if quiet[i] != nil {
						continue
					}
					w, err := h.arrive(key(i))
					if err != nil {
						t.Fatalf("quiet key %d refused: %v", i, err)
					}
					quiet[i] = &pending{w: w}
					if w.granted {
						record(i)
					}
				default: // a hash ends
					var holders []int
					for i, c := range holding {
						if c > 0 {
							holders = append(holders, i)
						}
					}
					if len(holders) == 0 {
						continue
					}
					i := holders[rng.IntN(len(holders))]
					holding[i]--
					if i != 0 {
						delete(quiet, i)
					}
					h.release(key(i))
					sweep()
				}
				if h.held() > running {
					t.Fatalf("held = %d, above T = %d", h.held(), running)
				}
			}
		})
	}
}

// A waiter whose ctx ends leaves the queue, its place is free again, and it
// never holds a slot.
func TestContextCancelledWhileQueued(t *testing.T) {
	p := New("test", Options{Running: 1, Queued: 1, MaxWait: time.Hour})
	k := Community("alpha")
	release, err := p.Acquire(context.Background(), k)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		rel, err := p.Acquire(ctx, k)
		if rel != nil {
			rel()
		}
		errc <- err
	}()
	waitFor(t, func() bool { p.mu.Lock(); defer p.mu.Unlock(); return len(p.keys[k].waiters) == 1 })
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled wait = %v, want context.Canceled", err)
	}
	p.mu.Lock()
	waiting := len(p.keys[k].waiters)
	p.mu.Unlock()
	if waiting != 0 {
		t.Errorf("%d still waiting after the cancellation", waiting)
	}
	release()
	release() // a second call does nothing
	p.mu.Lock()
	held := p.held
	p.mu.Unlock()
	if held != 0 {
		t.Errorf("held = %d after every release, want 0", held)
	}
}

// TryAcquire grants only what the rule grants at once, and never jumps a
// key's own queue.
func TestTryAcquire(t *testing.T) {
	h := newHarness(t, 2, 4, time.Hour)
	a, b := key(1), key(2)
	rel, ok := h.p.TryAcquire(a)
	if !ok {
		t.Fatal("a free pool refused TryAcquire")
	}
	h.mustArrive(a) // a borrows the second slot: b is not active yet
	if _, ok := h.p.TryAcquire(a); ok {
		t.Error("TryAcquire granted with every slot held")
	}
	h.mustArrive(a) // queued
	rel()
	if _, ok := h.p.TryAcquire(a); ok {
		t.Error("TryAcquire jumped the key's own queue")
	}
	h.release(a)
	if _, ok := h.p.TryAcquire(b); !ok {
		t.Error("b refused a slot it is under its share for")
	}
}

// A key that only ever asks with TryAcquire, and is refused, still counts
// toward A for the window W: a flooder that took every slot first is held
// to its share once the refused key has asked, and the refused key gets the
// next slot freed (#3286 security review: without this, the flooder retook
// each freed slot and the refused key, never counted, starved). Past W with
// no new ask, the refused key is forgotten and the flooder may borrow again.
func TestTryAcquireRefusalCountsAsActive(t *testing.T) {
	h := newHarness(t, 2, 0, time.Hour)
	alpha, bravo := key(1), key(2)
	r1, ok1 := h.p.TryAcquire(alpha)
	r2, ok2 := h.p.TryAcquire(alpha)
	if !ok1 || !ok2 {
		t.Fatal("alpha, alone, did not get both slots")
	}
	if _, ok := h.p.TryAcquire(bravo); ok {
		t.Fatal("bravo got a slot with none free")
	}
	h.clk.Advance(DefaultActiveWindow / 4)
	r1() // one of alpha's requests ends, and alpha asks again at once
	if rel, ok := h.p.TryAcquire(alpha); ok {
		rel()
		t.Fatal("alpha retook the freed slot while bravo, refused, waits to retry")
	}
	rb, ok := h.p.TryAcquire(bravo) // bravo's retry
	if !ok {
		t.Fatal("bravo refused the slot alpha was held off")
	}
	rb()
	r2()
	// bravo stops asking: past W it no longer holds alpha to a share.
	h.clk.Advance(DefaultActiveWindow + time.Second)
	ra1, ok1 := h.p.TryAcquire(alpha)
	ra2, ok2 := h.p.TryAcquire(alpha)
	if !ok1 || !ok2 {
		t.Error("alpha, alone again past W, could not borrow both slots")
	}
	for _, rel := range []func(){ra1, ra2} {
		if rel != nil {
			rel()
		}
	}
	if _, kept := h.p.keys[bravo]; kept {
		t.Error("bravo, refused and idle past W, is still kept: the pool's keys would grow")
	}
}

// The zero key is refused: a caller that forgot its key must not share one
// with every other such caller.
func TestZeroKeyRefused(t *testing.T) {
	p := New("test", Options{Running: 2, Queued: 8, MaxWait: time.Second})
	if _, err := p.Acquire(context.Background(), ShareKey{}); err == nil {
		t.Error("Acquire accepted the zero key")
	}
	if _, ok := p.TryAcquire(Community("")); ok {
		t.Error("TryAcquire accepted the zero key")
	}
}

// Keys are explicit: two keys a caller builds for itself get separate
// shares, and the key kinds never collide.
func TestKeysAreDistinct(t *testing.T) {
	if x := "x"; Community("x") == Unattributed() || Community("x") == Community("y") || Community("x") != Community(x) {
		t.Fatal("keys compare wrongly")
	}
	h := newHarness(t, 2, 8, time.Hour)
	h.mustArrive(Community("x"))
	h.mustArrive(Community("x"))
	w := h.mustArrive(Unattributed())
	h.release(Community("x"))
	if !w.granted {
		t.Error("a second key got no slot from the first one's release")
	}
}

// Rank orders a tier: the higher-ranked key is served last.
func TestRankOrdersATier(t *testing.T) {
	clk := newFakeClock()
	last := Community("last")
	p := New("test", Options{Running: 1, Queued: 8, MaxWait: time.Hour, Clock: clk,
		Rank: func(k ShareKey) float64 {
			if k == last {
				return 1
			}
			return 0
		}})
	h := &harness{t: t, p: p, clk: clk}
	h.mustArrive(Community("holder"))
	wl := h.mustArrive(last)
	wf := h.mustArrive(Community("first"))
	h.release(Community("holder"))
	if !wf.granted || wl.granted {
		t.Error("the lower-ranked key was not served first")
	}
}

// A key idle for W is forgotten, so the pool's memory follows its active
// keys.
func TestIdleKeysForgotten(t *testing.T) {
	h := newHarness(t, 2, 8, time.Hour)
	for i := 0; i < 100; i++ {
		h.mustArrive(key(i % 50))
		h.release(key(i % 50))
	}
	h.clk.Advance(DefaultActiveWindow)
	h.mustArrive(key(0))
	h.p.mu.Lock()
	n := len(h.p.keys)
	h.p.mu.Unlock()
	if n != 1 {
		t.Errorf("%d keys kept after W, want 1", n)
	}
}

// Under real goroutines and the race detector: never more than T at once.
func TestConcurrentBound(t *testing.T) {
	p := New("test", Options{Running: 2, Queued: 8, MaxWait: 5 * time.Second})
	var running, most atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Go(func() {
			rel, err := p.Acquire(context.Background(), key(i%10))
			if err != nil {
				return
			}
			defer rel()
			n := running.Add(1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
		})
	}
	wg.Wait()
	if got := most.Load(); got < 1 || got > 2 {
		t.Errorf("at most %d ran at once, want 1 to 2", got)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(time.Millisecond)
	}
}

// testPolicy is a Policy whose answers a test sets, and which follows each
// key's held slots through Changed.
type testPolicy struct {
	rank    map[ShareKey]float64
	noLoan  map[ShareKey]bool
	changed map[ShareKey]int
	sawA    int
}

func newTestPolicy() *testPolicy {
	return &testPolicy{rank: map[ShareKey]float64{}, noLoan: map[ShareKey]bool{}, changed: map[ShareKey]int{}}
}

func (tp *testPolicy) Rank(k ShareKey, v View) float64 { tp.sawA = v.Active(); return tp.rank[k] }

func (tp *testPolicy) MayBorrow(k ShareKey, v View) bool {
	if !v.IsActive(k) {
		panic("MayBorrow asked about a key the pool does not count active")
	}
	return !tp.noLoan[k]
}

func (tp *testPolicy) Changed(k ShareKey, delta int, _ time.Time) { tp.changed[k] += delta }

// The hooks admission needs (#3301): a request with NoBorrow, and a key the
// Policy will not lend to, are held to the share s while slots are free;
// the Policy's Rank orders a tier in place of Options.Rank; and Changed
// follows every grant and release, a grant given back as its ctx ended
// among them.
func TestPolicyHooks(t *testing.T) {
	alpha, bravo := key(1), key(2)
	tests := []struct {
		name string
		run  func(t *testing.T, h *harness, tp *testPolicy)
	}{
		{"NoBorrow is held to s", func(t *testing.T, h *harness, _ *testPolicy) {
			h.mustArrive(bravo)
			h.release(bravo) // bravo active: A = 2, s = 2, cap 3
			for i := 0; i < 2; i++ {
				if w, err := h.p.enqueueRequest(alpha, Request{NoBorrow: true}); err != nil || !w.granted {
					t.Fatalf("NoBorrow request %d under s: granted %v, err %v", i+1, w != nil && w.granted, err)
				}
			}
			if w, err := h.p.enqueueRequest(alpha, Request{NoBorrow: true}); err != nil || w.granted {
				t.Fatalf("NoBorrow request above s with slots free: granted %v, err %v; want queued", w != nil && w.granted, err)
			}
			if w := h.mustArrive(bravo); !w.granted {
				t.Error("bravo was not granted behind alpha's held-back request")
			}
		}},
		{"a borrowing request borrows", func(t *testing.T, h *harness, _ *testPolicy) {
			h.mustArrive(bravo)
			h.release(bravo)
			for i := 0; i < 3; i++ {
				if w := h.mustArrive(alpha); !w.granted {
					t.Fatalf("request %d up to the cap of 3: not granted", i+1)
				}
			}
		}},
		{"MayBorrow false is held to s", func(t *testing.T, h *harness, tp *testPolicy) {
			tp.noLoan[alpha] = true
			h.mustArrive(bravo)
			h.release(bravo)
			h.mustArrive(alpha)
			h.mustArrive(alpha)
			if w := h.mustArrive(alpha); w.granted {
				t.Fatal("a key the policy holds to s borrowed")
			}
			if h.holding(alpha) != 2 || h.held() != 2 {
				t.Errorf("alpha holds %d, host %d; want 2 and 2", h.holding(alpha), h.held())
			}
		}},
		{"Policy.Rank orders a tier", func(t *testing.T, h *harness, tp *testPolicy) {
			tp.rank[alpha] = 1
			holder := key(3)
			for i := 0; i < 4; i++ {
				h.mustArrive(holder)
			}
			wa := h.mustArrive(alpha)
			wb := h.mustArrive(bravo)
			h.release(holder)
			if !wb.granted || wa.granted {
				t.Error("the lower-ranked key was not served first")
			}
			if tp.sawA != 3 {
				t.Errorf("Rank saw A = %d, want 3", tp.sawA)
			}
		}},
		{"Changed follows the slots", func(t *testing.T, h *harness, tp *testPolicy) {
			rel, err := h.p.Acquire(context.Background(), alpha)
			if err != nil {
				t.Fatal(err)
			}
			h.mustArrive(bravo)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err := h.p.AcquireRequest(ctx, alpha, Request{}); err == nil {
				t.Fatal("a cancelled ctx was granted")
			}
			if tp.changed[alpha] != 1 || tp.changed[bravo] != 1 {
				t.Fatalf("Changed counts %v, want 1 each", tp.changed)
			}
			rel()
			rel()
			h.release(bravo)
			if tp.changed[alpha] != 0 || tp.changed[bravo] != 0 {
				t.Errorf("Changed counts %v after every release, want 0", tp.changed)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clk := newFakeClock()
			tp := newTestPolicy()
			h := &harness{t: t, clk: clk, p: New("test", Options{Running: 4, Queued: 8, MaxWait: time.Hour, Clock: clk, Policy: tp})}
			tt.run(t, h, tp)
		})
	}
}

// Memory stays bounded under many keys (#3301, a DoS boundary): a refusal
// keeps its key for W and no longer, a key refused again and again keeps
// one fixed-size state, and a flood of distinct keys is forgotten once W
// has passed.
func TestManyKeysBoundedMemory(t *testing.T) {
	h := newHarness(t, 2, 0, time.Hour) // no queue: every refusal is at once
	holder := key(0)
	r1, _ := h.p.TryAcquire(holder)
	r2, _ := h.p.TryAcquire(holder)
	if r1 == nil || r2 == nil {
		t.Fatal("the holder did not get both slots")
	}
	keys := func() int { h.p.mu.Lock(); defer h.p.mu.Unlock(); return len(h.p.keys) }

	repeat := Community("repeat")
	for i := 0; i < 1_000; i++ {
		if _, ok := h.p.TryAcquire(repeat); ok {
			t.Fatal("a slot with none free")
		}
	}
	h.p.mu.Lock()
	ks := h.p.keys[repeat]
	waiters := len(ks.waiters)
	h.p.mu.Unlock()
	if n := keys(); n != 2 || waiters != 0 {
		t.Fatalf("after 1 000 refusals of one key: %d keys, %d waiters; want 2 and 0", n, waiters)
	}

	const many = 2_000
	for i := 0; i < many; i++ {
		if _, ok := h.p.TryAcquire(Community(fmt.Sprintf("flood-%d", i))); ok {
			t.Fatal("a slot with none free")
		}
	}
	if n := keys(); n > many+2 {
		t.Fatalf("%d keys after %d distinct refusals, want at most %d", n, many, many+2)
	}
	h.clk.Advance(DefaultActiveWindow)
	r1()
	if n := keys(); n != 1 {
		t.Errorf("%d keys kept past W, want 1 (the holder)", n)
	}
	r2()
}

// NoBorrow requests never hold a pool's last slot between them, whatever
// their keys (issue #3420): it stays for other work, which passes a NoBorrow
// waiter of its own key that only this holds back. A pool of one has no slot
// to keep.
func TestNoBorrowLeavesTheLastSlot(t *testing.T) {
	unbounded := Request{NoBorrow: true}
	ask := func(t *testing.T, h *harness, k int, req Request) *waiter {
		t.Helper()
		w, err := h.p.enqueueRequest(key(k), req)
		if err != nil {
			t.Fatal(err)
		}
		return w
	}
	for _, tt := range []struct{ running, keys, want int }{{4, 4, 3}, {4, 1, 3}, {2, 2, 1}, {1, 1, 1}} {
		t.Run(fmt.Sprintf("T%d, %d keys", tt.running, tt.keys), func(t *testing.T) {
			h := newHarness(t, tt.running, 32, time.Minute)
			var granted []*waiter
			for i := range 2 * tt.running {
				if w := ask(t, h, i%tt.keys, unbounded); w.granted {
					granted = append(granted, w)
				}
			}
			if len(granted) != tt.want {
				t.Fatalf("%d NoBorrow requests run in a pool of %d, want %d", len(granted), tt.running, tt.want)
			}
			if tt.running == 1 {
				return
			}
			bounded := ask(t, h, tt.keys-1, Request{}) // a key under its share
			if !bounded.granted {
				t.Fatal("a bounded request behind them did not get the last slot")
			}
			h.p.releaser(bounded)()
			if h.held() != tt.want {
				t.Errorf("%d held once the bounded request ended, want %d: the last slot went to a NoBorrow one", h.held(), tt.want)
			}
			h.p.releaser(granted[0])()
			if h.held() != tt.want {
				t.Errorf("%d held after one of them ended, want %d: a waiter takes its place", h.held(), tt.want)
			}
		})
	}
}

// The slot kept from NoBorrow requests is there for the others even when
// NoBorrow ones have filled their key's queue; and once it is taken, a full
// queue refuses, and the slot goes to whoever waited first.
func TestNoBorrowQueueDoesNotShutOutTheLastSlot(t *testing.T) {
	h := newHarness(t, 16, 32, time.Minute)
	alpha, bravo := key(0), key(1)
	for i := range 15 + 32 {
		if w, err := h.p.enqueueRequest(alpha, Request{NoBorrow: true}); err != nil || w.granted != (i < 15) {
			t.Fatalf("NoBorrow request %d: %v, err %v", i, w, err)
		}
	}
	if _, err := h.p.enqueueRequest(alpha, Request{NoBorrow: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a NoBorrow request past the queue = %v, want ErrBusy", err)
	}
	last, err := h.p.enqueueRequest(alpha, Request{})
	if err != nil || !last.granted {
		t.Fatalf("a bounded request with a slot free and the queue full: err %v, want it granted", err)
	}
	waits := h.mustArrive(bravo)
	if _, err := h.p.enqueueRequest(alpha, Request{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("a bounded request past the queue with no slot free = %v, want ErrBusy", err)
	}
	if n := h.waiting(alpha); n != 32 {
		t.Errorf("%d waiting after the refusal, want 32", n)
	}
	h.p.releaser(last)()
	if !waits.granted {
		t.Error("the freed slot did not go to the request that waited for it")
	}
}
