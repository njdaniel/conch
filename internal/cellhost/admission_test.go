package cellhost

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server"
)

// The scheduler's tests (design 10-p2-cells.md §10.3 and §10.4, issue
// #3285). Each runs on a fake clock: time passes only when the test says, and
// a refusal after the longest wait happens exactly at it.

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

// Advance moves the time on by d and runs every timer that came due, in the
// order they were set.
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

// sched is a scheduler under test.
type sched struct {
	t   *testing.T
	a   *admission
	clk *fakeClock
}

func newSched(t *testing.T, cells, running, queued int) *sched {
	t.Helper()
	ids := make([]CellID, cells)
	for i := range ids {
		ids[i] = CellID(fmt.Sprintf("c%d", i))
	}
	clk := newFakeClock()
	a := newAdmission(ids, AdmissionOptions{InFlight: running, Queued: queued}, clk)
	if a == nil {
		t.Fatalf("no admission for %d cells", cells)
	}
	return &sched{t: t, a: a, clk: clk}
}

func (s *sched) cell(i int) *cellShare { return s.a.cells[i] }

// state is cell i's held slots and waiters now, from the fair-share pool
// that holds them (#3301).
func (s *sched) state(i int) (holding, waiting int) {
	u := s.a.pool.Usage(s.cell(i).key)[0]
	return u.Holding, u.Waiting
}

func (s *sched) held() int {
	s.a.mu.Lock()
	defer s.a.mu.Unlock()
	return s.a.held
}

// ask is one acquire under way.
type ask struct {
	done   chan error
	cancel context.CancelFunc
}

// outcome is what an ask came to, as far as the test can see it at once.
type outcome int

const (
	granted outcome = iota + 1
	queued
	refused
)

// ask starts an acquire for cell i and returns once it has been granted,
// refused or queued.
func (s *sched) ask(i int, bounded bool) (*ask, outcome) {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.t.Cleanup(cancel)
	_, before := s.state(i)
	r := &ask{done: make(chan error, 1), cancel: cancel}
	go func() { r.done <- s.a.acquire(ctx, s.cell(i), bounded) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-r.done:
			r.done <- err // keep it for result
			if err == nil {
				return r, granted
			}
			return r, refused
		default:
		}
		if _, w := s.state(i); w > before {
			return r, queued
		}
		if time.Now().After(deadline) {
			s.t.Fatal("an acquire neither returned nor queued")
		}
		runtime.Gosched()
	}
}

// result waits for the ask's end.
func (r *ask) result(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		r.done <- err
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("an acquire did not end")
		return nil
	}
}

// hold makes cell i take n slots, each granted at once.
func (s *sched) hold(i, n int) {
	s.t.Helper()
	for k := 0; k < n; k++ {
		if _, got := s.ask(i, true); got != granted {
			s.t.Fatalf("cell %d's slot %d: %v, want granted", i, k+1, got)
		}
	}
}

// touch makes cell i active: one request, released at once.
func (s *sched) touch(i int) {
	s.t.Helper()
	s.hold(i, 1)
	s.a.release(s.cell(i), true)
}

func (s *sched) release(i, n int) {
	for k := 0; k < n; k++ {
		s.a.release(s.cell(i), true)
	}
}

// TestAdmissionPassThrough: a host with one cell, or with admission
// disabled, has no admission at all (§10.1): dispatch hands every request
// straight to the cell, so there is nothing to queue or refuse.
func TestAdmissionPassThrough(t *testing.T) {
	tests := []struct {
		name  string
		cells int
		opts  AdmissionOptions
		want  bool
	}{
		{"one cell", 1, AdmissionOptions{}, false},
		{"one cell, a tiny budget", 1, AdmissionOptions{InFlight: 1, Queued: 1}, false},
		{"two cells, disabled", 2, AdmissionOptions{Disabled: true}, false},
		{"two cells", 2, AdmissionOptions{}, true},
		{"ten cells", 10, AdmissionOptions{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var specs []CellSpec
			for i := 0; i < tt.cells; i++ {
				slug := fmt.Sprintf("c%d", i)
				specs = append(specs, CellSpec{ID: idOf(slug), Slug: slug, Dir: t.TempDir()})
			}
			h, err := New(specs, Options{Admission: tt.opts})
			if err != nil {
				t.Fatal(err)
			}
			if got := h.admission != nil; got != tt.want {
				t.Errorf("admission built = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAdmissionSizes: B = 8 × GOMAXPROCS (at least 8), a host queue of 2B
// and a 2 s wait by default (§10.3.1), and the share, borrowing cap and
// per-cell queue of §10.4 at each A, the worked examples of §10.4.4 among
// them.
func TestAdmissionSizes(t *testing.T) {
	a := newAdmission([]CellID{"a", "b"}, AdmissionOptions{}, newFakeClock())
	wantB := max(8, 8*runtime.GOMAXPROCS(0))
	if a.running != wantB || a.queued != 2*wantB || a.maxWait != 2*time.Second {
		t.Errorf("defaults: B %d, queue %d, wait %s; want %d, %d, 2s", a.running, a.queued, a.maxWait, wantB, 2*wantB)
	}
	if want := max(1, runtime.GOMAXPROCS(0)/2); cap(a.cells[0].fan) != want {
		t.Errorf("fan-out tokens per cell = %d, want %d", cap(a.cells[0].fan), want)
	}
	tests := []struct {
		running, queued, active int
		share, borrow, queue    int
	}{
		{32, 64, 10, 4, 23, 7}, // §10.4.4, a 4-vCPU host
		{16, 32, 10, 2, 7, 4},  // the droplet
		{16, 32, 1, 16, 16, 32},
		{16, 32, 2, 8, 15, 16},
		{2, 8, 10, 1, 1, 1}, // the hash pool's shape: never below one
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("T=%d,Q=%d,A=%d", tt.running, tt.queued, tt.active), func(t *testing.T) {
			a := &admission{running: tt.running, queued: tt.queued}
			s, b, q := a.params(tt.active)
			if s != tt.share || b != tt.borrow || q != tt.queue {
				t.Errorf("share %d, borrow %d, queue %d; want %d, %d, %d", s, b, q, tt.share, tt.borrow, tt.queue)
			}
		})
	}
}

// TestAdmissionFlooderAndQuietCells is the issue's scheduler criterion: with
// two to ten cells, a flooder asking for ten times its share, and every
// other cell asking once, each quiet request is admitted at once, and the
// flooder's excess queues up to its bound, the rest refused at once, and the
// queued refused after the longest wait.
func TestAdmissionFlooderAndQuietCells(t *testing.T) {
	for _, n := range []int{2, 3, 5, 10} {
		t.Run(fmt.Sprintf("%d cells", n), func(t *testing.T) {
			s := newSched(t, n, 16, 32)
			for i := 1; i < n; i++ {
				s.touch(i)
			}
			share, borrow, queue := s.a.params(n)
			var asks []*ask
			counts := map[outcome]int{}
			for k := 0; k < 10*share; k++ {
				r, got := s.ask(0, true)
				asks = append(asks, r)
				counts[got]++
			}
			// Nobody waits and the flooder is not over its CPU share yet,
			// so it borrows, but never past one slot free per other cell.
			if counts[granted] != borrow || counts[queued] != queue || counts[refused] != 10*share-borrow-queue {
				t.Fatalf("flooder: %v; want %d granted, %d queued, the other %d refused", counts, borrow, queue, 10*share-borrow-queue)
			}
			s.clk.Advance(time.Second) // the flooder's slots are its busy time now
			for i := 1; i < n; i++ {
				if _, got := s.ask(i, true); got != granted {
					t.Fatalf("quiet cell %d's request: %v, want granted at once", i, got)
				}
			}
			for i := 1; i < n; i++ {
				s.release(i, 1)
			}
			// A freed slot never goes to the flooder above its share.
			if h, w := s.state(0); h != borrow || w != queue {
				t.Fatalf("flooder holds %d with %d waiting, want %d and %d", h, w, borrow, queue)
			}
			s.clk.Advance(time.Second) // 2 s since the flooder queued
			for k, r := range asks[borrow : borrow+queue] {
				if err := r.result(t); !errors.Is(err, errAdmissionBusy) {
					t.Errorf("queued flood request %d: %v, want refused after the longest wait", k, err)
				}
			}
		})
	}
}

// TestAdmissionNextSlotGoesToTheQuietCell: when the host is full, the next
// freed slot goes to a waiting cell under its share, ahead of a flooder that
// queued first: a quiet request waits at most one slot-turn.
func TestAdmissionNextSlotGoesToTheQuietCell(t *testing.T) {
	s := newSched(t, 2, 4, 16)
	s.touch(1)
	s.hold(0, 3) // the borrowing cap at A = 2: max(2, 4-1)
	s.hold(1, 1)
	flood1, _ := s.ask(0, true)
	flood2, _ := s.ask(0, true)
	quiet, got := s.ask(1, true)
	if got != queued {
		t.Fatalf("quiet request on a full host: %v, want queued", got)
	}
	s.release(0, 1)
	if err := quiet.result(t); err != nil {
		t.Fatalf("quiet request after one release: %v, want granted", err)
	}
	if h, w := s.state(0); h != 2 || w != 2 {
		t.Errorf("flooder holds %d with %d waiting, want 2 and 2", h, w)
	}
	_ = flood1
	_ = flood2
}

// TestAdmissionBusyTimeOrder: a cell whose slots were held for more than its
// 1/N of the time is admitted after the cells that waited with it, even when
// it queued first (§10.3.4).
func TestAdmissionBusyTimeOrder(t *testing.T) {
	s := newSched(t, 3, 6, 12) // s = 2, borrowing cap 4
	x, y, z := 0, 1, 2
	s.touch(y)
	s.touch(z)
	s.hold(x, 2)
	s.clk.Advance(2 * time.Second) // x held 2 slots for 2 s; y and z none
	s.release(x, 1)
	s.hold(y, 1)
	s.hold(z, 4) // z borrows; the host is full
	if got := s.held(); got != 6 {
		t.Fatalf("held = %d, want the whole budget", got)
	}
	ax, gx := s.ask(x, true)
	ay, gy := s.ask(y, true)
	if gx != queued || gy != queued {
		t.Fatalf("x %v, y %v; want both queued", gx, gy)
	}
	s.release(z, 1)
	if err := ay.result(t); err != nil {
		t.Fatalf("y: %v, want the first freed slot", err)
	}
	if _, w := s.state(x); w != 1 {
		t.Fatalf("x was admitted before y, though its busy share is above 1/3")
	}
	s.release(z, 1)
	if err := ax.result(t); err != nil {
		t.Fatalf("x: %v, want the second freed slot", err)
	}
}

// TestAdmissionRoundRobin: cells under their share and of equal rank take
// freed slots in turn, and no waiting cell is passed over (no starvation).
func TestAdmissionRoundRobin(t *testing.T) {
	s := newSched(t, 4, 4, 32)
	s.hold(0, 4) // alone, so it may borrow every slot
	var order []int
	var asks [4]*ask
	for i := 1; i < 4; i++ {
		r, got := s.ask(i, true)
		if got != queued {
			t.Fatalf("cell %d: %v, want queued on a full host", i, got)
		}
		asks[i] = r
	}
	for k := 0; k < 3; k++ {
		s.release(0, 1)
		for i := 1; i < 4; i++ {
			if h, _ := s.state(i); h == 1 && !contains(order, i) {
				order = append(order, i)
			}
		}
	}
	if fmt.Sprint(order) != "[1 2 3]" {
		t.Errorf("grant order = %v, want [1 2 3]", order)
	}
	for i := 1; i < 4; i++ {
		if err := asks[i].result(t); err != nil {
			t.Errorf("cell %d: %v", i, err)
		}
	}
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// TestAdmissionBindingCap is decision Q16, with Q15b: a cell over its CPU
// share holds at most s slots while another cell has been active within W,
// whether or not anyone waits; only a bounded request of a cell within its
// share, or alone, borrows above s.
func TestAdmissionBindingCap(t *testing.T) {
	const share = 4 // T = 8 over two cells
	tests := []struct {
		name string
		// setup runs on a fresh scheduler and leaves cell 0 holding share
		// slots, with any other state the case needs.
		setup   func(s *sched)
		bounded bool
		want    outcome
	}{
		{
			name: "over its share while another cell is active: held to s",
			setup: func(s *sched) {
				s.touch(1)
				s.hold(0, share)
				s.clk.Advance(time.Second)
			},
			bounded: true, want: queued,
		},
		{
			name: "over its share, the other cell idle past W: borrows",
			setup: func(s *sched) {
				s.touch(1)
				s.clk.Advance(activeWindow)
				s.hold(0, share)
				s.clk.Advance(time.Second)
			},
			bounded: true, want: granted,
		},
		{
			name: "within its share: borrows",
			setup: func(s *sched) {
				s.hold(1, share)
				s.hold(0, share)
				s.clk.Advance(time.Second)
				s.release(1, share)
			},
			bounded: true, want: granted,
		},
		{
			name: "within its share, unbounded: never borrows",
			setup: func(s *sched) {
				s.hold(1, share)
				s.hold(0, share)
				s.clk.Advance(time.Second)
				s.release(1, share)
			},
			bounded: false, want: queued,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSched(t, 2, 2*share, 16)
			tt.setup(s)
			r, got := s.ask(0, tt.bounded)
			if got != tt.want {
				t.Fatalf("a request above s: %v, want %v", got, tt.want)
			}
			if tt.want == queued {
				// Slots are free and nobody else waits, and still it is
				// held to s, until its wait ends in a refusal.
				if h, _ := s.state(0); h != share || s.held() != share {
					t.Fatalf("cell 0 holds %d (host %d), want %d", h, s.held(), share)
				}
				s.clk.Advance(2 * time.Second)
				if err := r.result(t); !errors.Is(err, errAdmissionBusy) {
					t.Fatalf("held-back request: %v, want refused after the longest wait", err)
				}
			}
		})
	}
}

// TestAdmissionUnboundedUnderShare: an upload or a long read is admitted up
// to the cell's share like any request; it only never borrows above it.
func TestAdmissionUnboundedUnderShare(t *testing.T) {
	s := newSched(t, 2, 8, 16)
	s.touch(1)
	for k := 0; k < 4; k++ {
		if _, got := s.ask(0, false); got != granted {
			t.Fatalf("unbounded request %d under s: %v, want granted", k+1, got)
		}
	}
	if _, got := s.ask(0, false); got != queued {
		t.Fatalf("unbounded request above s: %v, want queued", got)
	}
}

// TestAdmissionQueueAndRefusal: the per-cell queue bound refuses at once;
// a waiter is refused exactly at the longest wait; a cancelled waiter leaves
// the queue; a request granted as it was cancelled gives its slot back.
func TestAdmissionQueueAndRefusal(t *testing.T) {
	t.Run("queue full: refused at once", func(t *testing.T) {
		s := newSched(t, 2, 2, 4) // A = 1 at first: share 2, queue 4
		s.hold(0, 2)
		for k := 0; k < 4; k++ {
			if _, got := s.ask(0, true); got != queued {
				t.Fatalf("waiter %d: %v, want queued", k+1, got)
			}
		}
		if _, got := s.ask(0, true); got != refused {
			t.Fatalf("past the queue bound: %v, want refused at once", got)
		}
	})
	t.Run("refused exactly at the longest wait", func(t *testing.T) {
		s := newSched(t, 2, 1, 4)
		s.hold(0, 1)
		r, _ := s.ask(0, true)
		s.clk.Advance(2*time.Second - time.Millisecond)
		select {
		case err := <-r.done:
			t.Fatalf("refused early: %v", err)
		default:
		}
		s.clk.Advance(time.Millisecond)
		if err := r.result(t); !errors.Is(err, errAdmissionBusy) {
			t.Fatalf("at 2 s: %v, want errAdmissionBusy", err)
		}
		if _, w := s.state(0); w != 0 {
			t.Errorf("waiters after the refusal = %d", w)
		}
	})
	t.Run("cancelled while waiting", func(t *testing.T) {
		s := newSched(t, 2, 1, 4)
		s.hold(0, 1)
		r, _ := s.ask(0, true)
		r.cancel()
		if err := r.result(t); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled waiter: %v, want context.Canceled", err)
		}
		if _, w := s.state(0); w != 0 {
			t.Errorf("waiters after the cancel = %d", w)
		}
		s.release(0, 1)
		if s.held() != 0 {
			t.Errorf("held = %d after the only holder released", s.held())
		}
	})
	t.Run("granted as it was cancelled: the slot comes back", func(t *testing.T) {
		s := newSched(t, 2, 1, 4)
		s.hold(0, 1)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.a.acquire(ctx, s.cell(0), true) }()
		for {
			if _, w := s.state(0); w == 1 {
				break
			}
			runtime.Gosched()
		}
		// Grant and cancel together: whichever the waiter sees, the slot
		// is either its own or back in the budget, never lost.
		s.a.mu.Lock()
		cancel()
		s.a.mu.Unlock()
		s.release(0, 1)
		err := <-done
		if err == nil {
			s.release(0, 1)
		}
		if s.held() != 0 {
			t.Errorf("held = %d, want 0: a slot was lost (err %v)", s.held(), err)
		}
	})
}

// TestAdmissionWaitersNotTrimmed (decision Q17): when A rises, waiters
// queued above the new per-cell bound stay; only new arrivals meet it.
func TestAdmissionWaitersNotTrimmed(t *testing.T) {
	s := newSched(t, 3, 2, 8)
	s.hold(0, 2)
	var asks []*ask
	for k := 0; k < 8; k++ { // the bound at A = 1
		r, got := s.ask(0, true)
		if got != queued {
			t.Fatalf("waiter %d: %v", k+1, got)
		}
		asks = append(asks, r)
	}
	if _, got := s.ask(1, true); got != queued { // A = 2 now: bound 4
		t.Fatalf("cell 1: %v, want queued", got)
	}
	if _, w := s.state(0); w != 8 {
		t.Fatalf("cell 0's waiters = %d after A rose, want all 8 kept", w)
	}
	if _, got := s.ask(0, true); got != refused {
		t.Fatalf("a new arrival above the new bound: %v, want refused", got)
	}
	s.clk.Advance(2 * time.Second)
	for _, r := range asks {
		if err := r.result(t); !errors.Is(err, errAdmissionBusy) {
			t.Errorf("kept waiter: %v, want refused at its own wait's end", err)
		}
	}
}

// TestAdmissionBusyAccounting: busy time is the integral of slots held,
// folded into an EWMA with a 2 s half-life on 250 ms ticks; a long idle gap
// in one step gives what tick-by-tick would; fan-out tokens count with
// slots.
func TestAdmissionBusyAccounting(t *testing.T) {
	busy := func(s *sched, i int) float64 {
		s.a.mu.Lock()
		defer s.a.mu.Unlock()
		s.a.advanceLocked(s.clk.Now())
		return s.cell(i).busy
	}
	approx := func(got, want float64) bool { return math.Abs(got-want) < 1e-9 }

	s := newSched(t, 2, 8, 16)
	s.hold(0, 1)
	s.clk.Advance(2 * time.Second)
	if got := busy(s, 0); !approx(got, 0.5) {
		t.Errorf("one slot for one half-life: busy %v, want 0.5", got)
	}
	s.release(0, 1)
	s.clk.Advance(2 * time.Second)
	if got := busy(s, 0); !approx(got, 0.25) {
		t.Errorf("then idle for a half-life: busy %v, want 0.25", got)
	}

	// The same 10 s, in one step and in ticks.
	one, ticks := newSched(t, 2, 8, 16), newSched(t, 2, 8, 16)
	for _, x := range []*sched{one, ticks} {
		x.hold(0, 3)
		x.clk.Advance(100 * time.Millisecond)
	}
	one.clk.Advance(10 * time.Second)
	for k := 0; k < 40; k++ {
		ticks.clk.Advance(busyTick)
		_ = busy(ticks, 0)
	}
	if a, b := busy(one, 0), busy(ticks, 0); !approx(a, b) {
		t.Errorf("busy after 10 s in one step %v, in ticks %v", a, b)
	}

	// A fan-out token is busy time too.
	f := newSched(t, 2, 8, 16)
	release, ok := f.a.fanOut(context.Background(), f.cell(1))
	if !ok {
		t.Fatal("no fan-out token")
	}
	f.clk.Advance(2 * time.Second)
	release()
	if got := busy(f, 1); !approx(got, 0.5) {
		t.Errorf("one fan-out token for a half-life: busy %v, want 0.5", got)
	}
}

// TestAdmissionFanOutTokens: each cell has its own max(1, GOMAXPROCS/2)
// tokens; a writer waits for one while they are all held, or ends with its
// context; one cell holding all of its own leaves another's free.
func TestAdmissionFanOutTokens(t *testing.T) {
	s := newSched(t, 2, 8, 16)
	n := cap(s.cell(0).fan)
	var releases []func()
	for k := 0; k < n; k++ {
		r, ok := s.a.fanOut(context.Background(), s.cell(0))
		if !ok {
			t.Fatal("token refused while free")
		}
		releases = append(releases, r)
	}
	if r, ok := s.a.fanOut(context.Background(), s.cell(1)); !ok {
		t.Fatal("another cell's token is taken by cell 0's writers")
	} else {
		r()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, ok := s.a.fanOut(ctx, s.cell(0)); ok {
		t.Fatal("a token past the bound")
	}
	got := make(chan bool, 1)
	go func() {
		r, ok := s.a.fanOut(context.Background(), s.cell(0))
		if ok {
			r()
		}
		got <- ok
	}()
	releases[0]()
	releases[0]() // a second call gives nothing back twice
	if !<-got {
		t.Fatal("the waiting writer did not get the freed token")
	}
	for _, r := range releases[1:] {
		r()
	}
	if len(s.cell(0).fan) != 0 {
		t.Errorf("tokens still held: %d", len(s.cell(0).fan))
	}
}

// TestAdmissionPark: Park gives the slot back while it waits and takes one
// again under the same cell; refused on the way back it answers ErrParkBusy
// and holds nothing.
func TestAdmissionPark(t *testing.T) {
	t.Run("gives back and comes back", func(t *testing.T) {
		s := newSched(t, 2, 1, 4)
		s.hold(0, 1)
		sl := &slot{a: s.a, c: s.cell(0), bounded: true, held: true}
		var during int
		err := sl.Park(context.Background(), func(context.Context) error {
			during = s.held()
			return nil
		})
		if err != nil || during != 0 || s.held() != 1 {
			t.Fatalf("Park: %v, held during %d, after %d; want nil, 0, 1", err, during, s.held())
		}
		sl.give()
		if s.held() != 0 {
			t.Errorf("held after give = %d", s.held())
		}
	})
	t.Run("refused on the way back", func(t *testing.T) {
		s := newSched(t, 2, 1, 2) // A = 2: a queue of 1 per cell
		s.touch(1)
		s.hold(0, 1)
		sl := &slot{a: s.a, c: s.cell(0), bounded: true, held: true}
		err := sl.Park(context.Background(), func(context.Context) error {
			s.hold(1, 1) // the freed slot goes to another cell
			if _, got := s.ask(0, true); got != queued {
				t.Errorf("filler: %v, want queued", got)
			}
			return nil
		})
		if !errors.Is(err, server.ErrParkBusy) {
			t.Fatalf("Park on a full queue: %v, want ErrParkBusy", err)
		}
		if h, _ := s.state(0); h != 0 {
			t.Errorf("cell 0 holds %d after a refused Park, want 0", h)
		}
		if sl.give() {
			t.Error("a refused Park left the slot marked held")
		}
	})
	t.Run("not held: waits directly", func(t *testing.T) {
		s := newSched(t, 2, 1, 2)
		sl := &slot{a: s.a, c: s.cell(0), bounded: true}
		ran := false
		if err := sl.Park(context.Background(), func(context.Context) error { ran = true; return nil }); err != nil || !ran {
			t.Fatalf("Park without a slot: %v, ran %v", err, ran)
		}
		if s.held() != 0 {
			t.Errorf("held = %d", s.held())
		}
	})
}

// The fair-share rule has one copy, internal/fairshare, and admission draws
// on it (#3301). These tests run the worked examples of §10.4 against both
// callers, and pin admission's DoS boundary on the shared primitive: a
// flooding cell takes no more than its share from a quiet one, every
// refusal is the one server_busy answer, byte for byte.

// fairCaller is one caller of the fair-share rule under test, by key index.
type fairCaller interface {
	ask(i int) (*ask, outcome)
	release(i int)
	state(i int) (holding, waiting int)
	advance(d time.Duration)
}

// admissionCaller is the scheduler, every request bounded.
type admissionCaller struct{ s *sched }

func (c admissionCaller) ask(i int) (*ask, outcome)          { return c.s.ask(i, true) }
func (c admissionCaller) release(i int)                      { c.s.release(i, 1) }
func (c admissionCaller) state(i int) (holding, waiting int) { return c.s.state(i) }
func (c admissionCaller) advance(d time.Duration)            { c.s.clk.Advance(d) }

// poolCaller is a bare fairshare.Pool, as the hash pools use it.
type poolCaller struct {
	t   *testing.T
	p   *fairshare.Pool
	clk *fakeClock

	mu   sync.Mutex
	rels map[int][]func()
}

func newPoolCaller(t *testing.T, running, queued int) *poolCaller {
	clk := newFakeClock()
	return &poolCaller{t: t, clk: clk, rels: map[int][]func(){},
		p: fairshare.New("test", fairshare.Options{Running: running, Queued: queued, MaxWait: defaultMaxWait, ActiveWindow: activeWindow, Clock: clk})}
}

func poolKey(i int) fairshare.ShareKey { return fairshare.Community(fmt.Sprintf("c%d", i)) }

func (c *poolCaller) state(i int) (holding, waiting int) {
	u := c.p.Usage(poolKey(i))[0]
	return u.Holding, u.Waiting
}

func (c *poolCaller) ask(i int) (*ask, outcome) {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c.t.Cleanup(cancel)
	_, before := c.state(i)
	r := &ask{done: make(chan error, 1), cancel: cancel}
	go func() {
		rel, err := c.p.Acquire(ctx, poolKey(i))
		if err == nil {
			c.mu.Lock()
			c.rels[i] = append(c.rels[i], rel)
			c.mu.Unlock()
		}
		r.done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-r.done:
			r.done <- err
			if err == nil {
				return r, granted
			}
			return r, refused
		default:
		}
		if _, w := c.state(i); w > before {
			return r, queued
		}
		if time.Now().After(deadline) {
			c.t.Fatal("an acquire neither returned nor queued")
		}
		runtime.Gosched()
	}
}

func (c *poolCaller) release(i int) {
	c.mu.Lock()
	rs := c.rels[i]
	if len(rs) == 0 {
		c.mu.Unlock()
		c.t.Fatalf("release under key %d, which holds nothing", i)
	}
	rel := rs[len(rs)-1]
	c.rels[i] = rs[:len(rs)-1]
	c.mu.Unlock()
	rel()
}

func (c *poolCaller) advance(d time.Duration) { c.clk.Advance(d) }

// TestFairShareWorkedExamplesBothCallers is the issue's required test: the
// worked examples of §10.4.3 (the hash pool, 2 running, 8 queued) and
// §10.4.4 (a budget of 32, and the droplet's 16), run against a bare
// fairshare.Pool and against admission. With every key active, a flooder
// gets exactly the borrowing cap and its queue bound and is refused the
// rest at once; the quiet keys take the slots left free at once; and while
// a quiet key waits, no freed slot goes to the flooder.
func TestFairShareWorkedExamplesBothCallers(t *testing.T) {
	tests := []struct {
		name                       string
		running, queued, n         int
		share, borrow, queuePerKey int // the design's figures
	}{
		{"10.4.3 N=1", 2, 8, 1, 2, 2, 8},
		{"10.4.3 N=2", 2, 8, 2, 1, 1, 4},
		{"10.4.3 N=10", 2, 8, 10, 1, 1, 1},
		{"10.4.4 T=32 N=10", 32, 64, 10, 4, 23, 7},
		{"10.4.4 droplet N=10", 16, 32, 10, 2, 7, 4},
		{"droplet N=2", 16, 32, 2, 8, 15, 16},
	}
	callers := []struct {
		name string
		new  func(t *testing.T, running, queued, n int) fairCaller
	}{
		{"fairshare.Pool", func(t *testing.T, running, queued, _ int) fairCaller {
			return newPoolCaller(t, running, queued)
		}},
		{"admission", func(t *testing.T, running, queued, n int) fairCaller {
			// admission needs two cells to exist; at N = 1 the second never asks.
			return admissionCaller{newSched(t, max(2, n), running, queued)}
		}},
	}
	for _, tt := range tests {
		for _, cl := range callers {
			t.Run(tt.name+"/"+cl.name, func(t *testing.T) {
				if s, b, q := fairshare.Params(tt.running, tt.queued, tt.n); s != tt.share || b != tt.borrow || q != tt.queuePerKey {
					t.Fatalf("Params = %d, %d, %d; the design says %d, %d, %d", s, b, q, tt.share, tt.borrow, tt.queuePerKey)
				}
				c := cl.new(t, tt.running, tt.queued, tt.n)
				for i := 1; i < tt.n; i++ { // every quiet key active
					if _, got := c.ask(i); got != granted {
						t.Fatalf("quiet key %d's first request: %v", i, got)
					}
					c.release(i)
				}
				const excess = 5
				counts := map[outcome]int{}
				for k := 0; k < tt.borrow+tt.queuePerKey+excess; k++ {
					_, got := c.ask(0)
					counts[got]++
				}
				if counts[granted] != tt.borrow || counts[queued] != tt.queuePerKey || counts[refused] != excess {
					t.Fatalf("flooder: %v; want %d granted, %d queued, %d refused", counts, tt.borrow, tt.queuePerKey, excess)
				}
				free := tt.running - tt.borrow
				var waiting, holders []int
				asks := map[int]*ask{}
				for i := 1; i < tt.n; i++ {
					r, got := c.ask(i)
					asks[i] = r
					switch {
					case free > 0 && got == granted:
						free--
						holders = append(holders, i)
					case free == 0 && got == queued:
						waiting = append(waiting, i)
					default:
						t.Fatalf("quiet key %d with %d slots free: %v", i, free, got)
					}
				}
				// Free slots one by one, the flooder's first: each goes to a
				// waiting quiet key, never to the flooder, until none waits.
				for len(waiting) > 0 {
					fh, fw := c.state(0)
					if fh > 0 {
						c.release(0)
						fh--
					} else {
						c.release(holders[0])
						holders = holders[1:]
					}
					if h, w := c.state(0); h != fh || w != fw {
						t.Fatalf("a freed slot went to the flooder (holds %d, waits %d) while quiet keys wait", h, w)
					}
					next := waiting[0]
					waiting = waiting[1:]
					if h, _ := c.state(next); h != 1 {
						t.Fatalf("quiet key %d did not get the freed slot", next)
					}
					if err := asks[next].result(t); err != nil {
						t.Fatalf("quiet key %d: %v", next, err)
					}
					holders = append(holders, next)
				}
				c.advance(defaultMaxWait) // the flooder's waiters are refused
				if _, w := c.state(0); w != 0 {
					t.Errorf("the flooder still has %d waiting after the longest wait", w)
				}
			})
		}
	}
}

// TestAdmissionFloodHeldToShare (a DoS boundary): once a flooding cell's
// busy time puts it over its CPU share, it holds at most its share s while
// the quiet cells are active, however long it keeps asking, and each quiet
// cell's request is admitted at once, every round.
func TestAdmissionFloodHeldToShare(t *testing.T) {
	for _, n := range []int{2, 3, 10} {
		t.Run(fmt.Sprintf("%d cells", n), func(t *testing.T) {
			const running, queued = 16, 32
			s := newSched(t, n, running, queued)
			share, borrow, _ := s.a.params(n)
			for i := 1; i < n; i++ {
				s.touch(i)
			}
			for k := 0; k < borrow; k++ {
				s.ask(0, true)
			}
			s.clk.Advance(time.Second) // its slots are its busy time now
			for k := 0; k < borrow-share; k++ {
				s.release(0, 1)
			}
			for round := 0; round < 40; round++ {
				// The flooder asks again and again; each of its requests
				// ends and it asks once more.
				for k := 0; k < 3; k++ {
					s.ask(0, true)
				}
				if h, _ := s.state(0); h > share {
					t.Fatalf("round %d: the flooder holds %d, above its share %d", round, h, share)
				}
				for i := 1; i < n; i++ {
					if _, got := s.ask(i, true); got != granted {
						t.Fatalf("round %d: quiet cell %d's request %v, want admitted at once", round, i, got)
					}
				}
				for i := 1; i < n; i++ {
					s.release(i, 1)
				}
				if h, _ := s.state(0); h > 0 {
					s.release(0, 1)
				}
				s.clk.Advance(busyTick)
			}
		})
	}
}

// TestAdmissionRefusalUnchanged: every way the pool can refuse (a full
// queue, the longest wait, a key no pool accepts) is errAdmissionBusy, and
// errAdmissionBusy is written as exactly one answer, byte for byte the
// server_busy refusal of §10.3.5: the scheduler's move onto the pool
// changed no refusal.
func TestAdmissionRefusalUnchanged(t *testing.T) {
	tests := []struct {
		name   string
		refuse func(t *testing.T, s *sched) error
	}{
		{"queue full", func(t *testing.T, s *sched) error {
			s.hold(0, 1)
			s.ask(0, true) // A = 1: the whole host queue, 2 places
			s.ask(0, true)
			r, got := s.ask(0, true)
			if got != refused {
				t.Fatalf("past the bound: %v", got)
			}
			return r.result(t)
		}},
		{"longest wait", func(t *testing.T, s *sched) error {
			s.hold(0, 1)
			r, got := s.ask(0, true)
			if got != queued {
				t.Fatalf("waiter: %v", got)
			}
			s.clk.Advance(defaultMaxWait)
			return r.result(t)
		}},
		{"no key: fail closed", func(t *testing.T, s *sched) error {
			return s.a.acquire(context.Background(), &cellShare{}, true)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newSched(t, 2, 1, 2)
			if err := tt.refuse(t, s); !errors.Is(err, errAdmissionBusy) {
				t.Fatalf("refusal: %v, want errAdmissionBusy", err)
			}
			rec := httptest.NewRecorder()
			writeBusy(rec)
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status %d, want 503", rec.Code)
			}
			want := http.Header{
				"Content-Type":       {"application/json"},
				"Permissions-Policy": {denyPermissionsPolicy},
				"Retry-After":        {"1"},
			}
			if fmt.Sprint(rec.Header()) != fmt.Sprint(want) {
				t.Errorf("headers %v, want exactly %v", rec.Header(), want)
			}
			if got := rec.Body.String(); got != `{"code":"server_busy","message":"the server is busy; retry shortly","retry_after_seconds":1}`+"\n" {
				t.Errorf("body %q, not the server_busy refusal", got)
			}
		})
	}
}
