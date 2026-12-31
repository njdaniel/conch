package cellhost

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
)

func TestNewRefusesBadSpecs(t *testing.T) {
	good := func(id, slug string) CellSpec { return CellSpec{ID: CellID(id), Slug: slug, Dir: "/nowhere/" + slug} }
	tests := []struct {
		name  string
		specs []CellSpec
		opts  Options
		want  string
	}{
		{"no id", []CellSpec{{Slug: "a", Dir: "/d"}}, Options{}, "has no id"},
		{"empty slug", []CellSpec{{ID: "x", Dir: "/d"}}, Options{}, "slug"},
		{"upper-case slug", []CellSpec{good("x", "Alpha")}, Options{}, "slug"},
		{"slug with a slash", []CellSpec{good("x", "a/b")}, Options{}, "slug"},
		{"slug with a percent", []CellSpec{good("x", "a%62")}, Options{}, "slug"},
		{"slug with a leading hyphen", []CellSpec{good("x", "-a")}, Options{}, "slug"},
		{"slug too long", []CellSpec{good("x", strings.Repeat("a", 64))}, Options{}, "slug"},
		{"no directory", []CellSpec{{ID: "x", Slug: "a"}}, Options{}, "no directory"},
		{"duplicate id", []CellSpec{good("x", "a"), good("x", "b")}, Options{}, "given twice"},
		{"duplicate slug", []CellSpec{good("x", "a"), good("y", "a")}, Options{}, "same slug"},
		{"negative concurrency", []CellSpec{good("x", "a")}, Options{OpenConcurrency: -1}, "negative"},
		{"negative stop timeout", []CellSpec{good("x", "a")}, Options{StopTimeout: -1}, "negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New(tt.specs, tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New = %v, want an error containing %q", err, tt.want)
			}
		})
	}
	// The caller logs New's error, and logs carry ids only (T19, issue
	// #3323): a refusal over a slug does not quote it.
	for _, tt := range []struct {
		name  string
		specs []CellSpec
	}{
		{"invalid slug", []CellSpec{{ID: "x", Slug: "Wombat", Dir: "/d"}}},
		{"duplicate slug", []CellSpec{{ID: "x", Slug: "wombat", Dir: "/d"}, {ID: "y", Slug: "wombat", Dir: "/e"}}},
		{"id containing the slug", []CellSpec{{ID: "c-wombat", Slug: "wombat", Dir: "/d"}}},
	} {
		t.Run("no slug in the error: "+tt.name, func(t *testing.T) {
			_, err := New(tt.specs, Options{})
			if err == nil || strings.Contains(strings.ToLower(err.Error()), "wombat") {
				t.Fatalf("New = %v, want an error without the slug", err)
			}
		})
	}
	// One directory under two cells: by the same path, by an unclean one,
	// through a symlink, and (not yet existing) by its cleaned path.
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "later")
	for _, pair := range []struct{ name, a, b string }{
		{"same path", dir, dir},
		{"unclean path", dir, dir + "/./"},
		{"through a symlink", dir, link},
		{"missing, unclean", missing, missing + "/x/.."},
	} {
		t.Run("same directory: "+pair.name, func(t *testing.T) {
			_, err := New([]CellSpec{{ID: "x", Slug: "a", Dir: pair.a}, {ID: "y", Slug: "b", Dir: pair.b}}, Options{})
			if err == nil || !strings.Contains(err.Error(), "same directory") {
				t.Fatalf("New = %v, want the same directory refused", err)
			}
		})
	}
	h, err := New([]CellSpec{good("x", "a-1"), good("y", "b")}, Options{})
	if err != nil {
		t.Fatalf("New with good specs: %v", err)
	}
	if h.opts.OpenConcurrency != 2 || h.opts.StopTimeout != 10*time.Second {
		t.Errorf("defaults = %d, %v; want 2, 10s", h.opts.OpenConcurrency, h.opts.StopTimeout)
	}
}

// TestLifecycleTransitions walks every transition of §10.2.3 the API can
// reach, and every refusal: the state after each step, and that a peer is
// never touched.
func TestLifecycleTransitions(t *testing.T) {
	w := newWorld(t)
	specs := []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}
	h, _ := newHost(t, specs, Options{StopTimeout: 100 * time.Millisecond}, hooks{})
	alpha, bravo := specs[0].ID, specs[1].ID
	ctx := context.Background()

	// Before Run every cell is stopped, and Start is refused.
	if !allIn(h, StateStopped) {
		t.Fatalf("before Run: %v, want every cell stopped", h.Status())
	}
	if err := h.Start(ctx, alpha); !errors.Is(err, ErrNotRunning) {
		t.Fatalf("Start before Run = %v, want ErrNotRunning", err)
	}

	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- h.Run(runCtx) }()
	waitFor(t, "every cell is active", h.Active)
	if err := h.Run(runCtx); err == nil {
		t.Error("a second Run succeeded")
	}
	bravoSince := statusOf(t, h, bravo).Since

	steps := []struct {
		name string
		do   func() error
		want error
		then State
	}{
		{"Start an active cell", func() error { return h.Start(ctx, alpha) }, ErrBusy, StateActive},
		{"Start an unknown cell", func() error { return h.Start(ctx, "nope") }, ErrUnknownCell, StateActive},
		{"Stop an unknown cell", func() error { return h.Stop(ctx, "nope") }, ErrUnknownCell, StateActive},
		{"Stop: active to stopped", func() error { return h.Stop(ctx, alpha) }, nil, StateStopped},
		{"Stop a stopped cell does nothing", func() error { return h.Stop(ctx, alpha) }, nil, StateStopped},
		{"Start: stopped to active", func() error { return h.Start(ctx, alpha) }, nil, StateActive},
		{"Stop again", func() error { return h.Stop(ctx, alpha) }, nil, StateStopped},
		{"Start again", func() error { return h.Start(ctx, alpha) }, nil, StateActive},
	}
	for _, s := range steps {
		if err := s.do(); !errors.Is(err, s.want) {
			t.Fatalf("%s: err = %v, want %v", s.name, err, s.want)
		}
		if got := statusOf(t, h, alpha); got.State != s.then {
			t.Fatalf("%s: alpha is %s, want %s", s.name, got.State, s.then)
		}
	}
	if got := statusOf(t, h, bravo); got.State != StateActive || !got.Since.Equal(bravoSince) {
		t.Errorf("bravo is %s since %v, want untouched (active since %v)", got.State, got.Since, bravoSince)
	}

	// Host shutdown: every cell stopped, Run returns nil, Start refused.
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !allIn(h, StateStopped) {
		t.Errorf("after Run: %v, want every cell stopped", h.Status())
	}
	if err := h.Start(ctx, alpha); !errors.Is(err, ErrNotRunning) {
		t.Errorf("Start after Run = %v, want ErrNotRunning", err)
	}
}

func statusOf(t *testing.T, h *Host, id CellID) Status {
	t.Helper()
	s, ok := h.CellStatus(id)
	if !ok {
		t.Fatalf("no cell %s", id)
	}
	return s
}

// TestStartFailsBeforeReady: a Run that fails before ready (here, a metrics
// address, which Run refuses) quarantines the cell with start_failed, its
// store closed, and its peer serves.
func TestStartFailsBeforeReady(t *testing.T) {
	w := newWorld(t)
	bad := specOf(w[0].slug, w[0].dir)
	bad.Config.MetricsListen = "127.0.0.1:0"
	h := runHost(t, []CellSpec{bad, specOf(w[1].slug, w[1].dir)}, Options{})
	if s := h.state(t, bad.ID); s.State != StateQuarantined || s.Reason != ReasonStart {
		t.Fatalf("alpha = %s (%s), want quarantined (%s)", s.State, s.Reason, ReasonStart)
	}
	h.checkStartupQuarantineLog(t, bad.ID, "reason=start_failed", "metrics")
	if got := h.call(t, "GET", "/c/bravo/healthz", "", nil); got.status != http.StatusOK {
		t.Errorf("bravo /healthz = %d, want 200", got.status)
	}
	// Start reruns the whole open, which fails the same way.
	if err := h.Start(context.Background(), bad.ID); err == nil {
		t.Error("Start with the same metrics address succeeded")
	}
}

// TestRunFailureQuarantines: Run returning by itself after ready is a
// failure: the cell drains, stops and ends quarantined with run_failed.
func TestRunFailureQuarantines(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}, Options{StopTimeout: 50 * time.Millisecond})
	// What the monitor does when Run returns an error on its own.
	h.byID[idOf("alpha")].runEnded(errors.New("disk on fire"))
	waitFor(t, "alpha is quarantined", func() bool { return h.state(t, idOf("alpha")).State == StateQuarantined })
	if s := h.state(t, idOf("alpha")); s.Reason != ReasonRun {
		t.Errorf("reason = %s, want %s", s.Reason, ReasonRun)
	}
	// The state is set before the line is logged (cell.go's run-failure
	// path), so wait for the line too, then check there is exactly one.
	quarantineLines := func() []string {
		return h.logs.lines("cell quarantined", "cell="+string(idOf("alpha"))+" ", "reason=run_failed", "disk on fire")
	}
	waitFor(t, "alpha's quarantine is logged", func() bool { return len(quarantineLines()) > 0 })
	if lines := quarantineLines(); len(lines) != 1 {
		t.Errorf("quarantine log lines = %q, want one", lines)
	}
	if err := h.Start(context.Background(), idOf("alpha")); err != nil {
		t.Fatalf("Start out of run_failed: %v", err)
	}
	if got := h.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusOK {
		t.Errorf("alpha /healthz after Start = %d", got.status)
	}
}

// wsURL is the WebSocket URL of path on the host.
func (h *testHost) wsURL(path string) string { return "ws" + strings.TrimPrefix(h.url, "http") + path }

func dialCell(t *testing.T, h *testHost, path, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, h.wsURL(path), &websocket.DialOptions{ //nolint:bodyclose // upgraded
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// readsBody waits for a frame on conn holding want.
func readsBody(t *testing.T, conn *websocket.Conn, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %q: %v", want, err)
		}
		if strings.Contains(string(raw), want) {
			return
		}
	}
}

// TestStopEndsSocketsAndJobsPeersServe: Stop(alpha) closes alpha's sockets,
// ends its Run and closes its store, while bravo's socket keeps receiving;
// Start(alpha) restores it, with its data.
func TestStopEndsSocketsAndJobsPeersServe(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}, Options{StopTimeout: 100 * time.Millisecond})
	sa := dialCell(t, h, "/c/alpha/v2/ws?channel=general", w[0].token)
	sb := dialCell(t, h, "/c/bravo/v2/ws?channel=general", w[1].token)
	a := h.byID[idOf("alpha")]
	a.mu.Lock()
	runDone := a.runDone
	a.mu.Unlock()

	if err := h.Stop(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	if !isClosed(runDone) {
		t.Error("alpha is stopped but its Run has not returned")
	}
	a.mu.Lock()
	if a.st != nil || a.handler != nil || a.inflight != 0 {
		t.Errorf("stopped alpha still holds a store %v, handler %v or %d requests", a.st != nil, a.handler != nil, a.inflight)
	}
	a.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := sa.Read(ctx); err == nil {
		t.Error("alpha's socket is still open after Stop")
	}
	if got := h.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusNotFound {
		t.Errorf("stopped alpha /healthz = %d, want 404", got.status)
	}

	postMessage(t, h, "bravo", w[1].token, "bravo goes on")
	readsBody(t, sb, "bravo goes on")

	if err := h.Start(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	sa = dialCell(t, h, "/c/alpha/v2/ws?channel=general", w[0].token)
	postMessage(t, h, "alpha", w[0].token, "alpha is back")
	readsBody(t, sa, "alpha is back")
	if got := h.call(t, "GET", "/c/alpha/v1/channels/general/messages", w[0].token, nil); !strings.Contains(got.body, w[0].message) {
		t.Errorf("alpha's history after Start = %d %s, want its first message", got.status, got.body)
	}
}

func postMessage(t *testing.T, h *testHost, slug, token, body string) {
	t.Helper()
	got := h.call(t, "POST", "/c/"+slug+"/v1/channels/general/messages", token, strings.NewReader(fmt.Sprintf(`{"body":%q}`, body)))
	if got.status != http.StatusCreated {
		t.Fatalf("post to %s = %d %s", slug, got.status, got.body)
	}
}

// TestStoppedOnlyAtZeroInFlight (decision Q17): a request still in flight
// after StopTimeout keeps the cell stopping, with Start refused, until it
// returns; only then is the cell stopped.
func TestStoppedOnlyAtZeroInFlight(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir)}, Options{StopTimeout: 20 * time.Millisecond})
	// The server's own work, which cutting the client off does not end
	// (TestStopCutsOffSlowClients has the client's).
	gate := make(chan struct{})
	swapHandler(h, idOf("alpha"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-gate
		w.WriteHeader(http.StatusNoContent)
	}))
	workDone := make(chan struct{})
	go func() {
		defer close(workDone)
		// The connection was cut off: whether an answer arrives is not pinned.
		if resp, err := http.Get(h.url + "/c/alpha/healthz"); err == nil { // #nosec G107 -- the test's own listener
			_ = resp.Body.Close()
		}
	}()
	a := h.byID[idOf("alpha")]
	waitFor(t, "the request is in flight", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.inflight == 1
	})
	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(context.Background(), idOf("alpha")) }()
	waitFor(t, "alpha's Run is cancelled", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.runDone != nil && isClosed(a.runDone)
	})
	// Well past StopTimeout, Run has returned, and the request is in flight.
	time.Sleep(100 * time.Millisecond)
	if s := h.state(t, idOf("alpha")); s.State != StateStopping {
		t.Fatalf("alpha = %s with a request in flight, want stopping", s.State)
	}
	if err := h.Start(context.Background(), idOf("alpha")); !errors.Is(err, ErrBusy) {
		t.Fatalf("Start while stopping = %v, want ErrBusy", err)
	}
	select {
	case err := <-stopped:
		t.Fatalf("Stop returned %v with a request in flight", err)
	default:
	}
	close(gate)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if s := h.state(t, idOf("alpha")); s.State != StateStopped {
		t.Fatalf("alpha = %s, want stopped", s.State)
	}
	<-workDone
	if err := h.Start(context.Background(), idOf("alpha")); err != nil {
		t.Fatalf("Start once stopped: %v", err)
	}
}

// TestStopWaitsForLoading: Stop on a loading cell waits for the open to
// settle, then stops it; a Stop whose ctx ends first returns ctx's error.
func TestStopWaitsForLoading(t *testing.T) {
	w := newWorld(t)
	release := make(chan struct{})
	k := hooks{at: func(p point, id CellID, _ *store.Store) error {
		if p == pointServerBuilt && id == idOf("alpha") {
			<-release
		}
		return nil
	}}
	h, _ := newHost(t, []CellSpec{specOf(w[0].slug, w[0].dir)}, Options{}, k)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, "alpha is loading", func() bool { return statusOf(t, h, idOf("alpha")).State == StateLoading })
	short, cancelShort := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelShort()
	if err := h.Stop(short, idOf("alpha")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop with a short ctx = %v, want DeadlineExceeded", err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- h.Stop(context.Background(), idOf("alpha")) }()
	close(release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if s := statusOf(t, h, idOf("alpha")); s.State != StateStopped {
		t.Fatalf("alpha = %s, want stopped", s.State)
	}
}

// TestPanicInOneCell: a handler panic in alpha is recovered per request by
// net/http, as in single mode; bravo's concurrent requests all succeed, and
// alpha's in-flight count comes back to zero so it still stops promptly.
func TestPanicInOneCell(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}, Options{StopTimeout: time.Minute})
	a := h.byID[idOf("alpha")]
	a.mu.Lock()
	real := a.handler
	a.handler = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("cell handler bug") })
	a.mu.Unlock()

	var wg sync.WaitGroup
	var bravoBad, alphaAnswered atomic.Int64
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("GET", h.url+"/c/alpha/healthz", nil)
			if resp, err := http.DefaultClient.Do(req); err == nil {
				_ = resp.Body.Close()
				alphaAnswered.Add(1)
			}
		}()
		go func() {
			defer wg.Done()
			req, _ := http.NewRequest("GET", h.url+"/c/bravo/v1/channels/general/messages", nil)
			req.Header.Set("Authorization", "Bearer "+w[1].token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				bravoBad.Add(1)
				return
			}
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), w[1].message) {
				bravoBad.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := bravoBad.Load(); n != 0 {
		t.Errorf("%d of bravo's 20 requests failed beside alpha's panics", n)
	}
	if n := alphaAnswered.Load(); n != 0 {
		t.Errorf("%d of alpha's panicking requests got an answer, want the connection dropped", n)
	}
	if s := h.state(t, idOf("alpha")); s.State != StateActive {
		t.Errorf("a handler panic changed alpha's state to %s", s.State)
	}
	a.mu.Lock()
	inflight := a.inflight
	a.handler = real
	a.mu.Unlock()
	if inflight != 0 {
		t.Fatalf("alpha has %d requests in flight after its panics, want 0", inflight)
	}
	start := time.Now()
	if err := h.Stop(context.Background(), idOf("alpha")); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 30*time.Second {
		t.Errorf("Stop took %v: a panicked request was still counted in flight", d)
	}
}

// TestSlowOpenDoesNotHoldPeers is B-12's functional half, deterministically:
// with one cell held in its open (a slow migration, say), every other cell
// opens through the remaining slot and is active while it is still loading.
func TestSlowOpenDoesNotHoldPeers(t *testing.T) {
	release := make(chan struct{})
	k := hooks{at: func(p point, id CellID, _ *store.Store) error {
		if p == pointStoreOpened && id == idOf("big") {
			<-release
		}
		return nil
	}}
	specs := []CellSpec{specOf("big", newCellDir(t, "big"))}
	for i := 0; i < 9; i++ {
		slug := "small" + strconv.Itoa(i)
		specs = append(specs, specOf(slug, newCellDir(t, slug)))
	}
	h, _ := newHost(t, specs, Options{OpenConcurrency: 2}, k)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	defer close(release)
	waitFor(t, "every small cell is active", func() bool {
		for _, s := range h.Status()[1:] {
			if s.State != StateActive {
				return false
			}
		}
		return true
	})
	if s := statusOf(t, h, idOf("big")); s.State != StateLoading {
		t.Fatalf("big = %s, want still loading", s.State)
	}
}

// TestBigCellDoesNotDelaySmallCells: ten cells, one holding a million
// messages, all become active; the times are logged, not asserted (B-12, 08
// §8.5). No migration of today's schema grows with the message count, so a
// million-message store at the current version opens in tens of
// milliseconds and its order against the small cells says nothing. The
// ordering half (no small cell waits for a slow open) is pinned by
// TestSlowOpenDoesNotHoldPeers, which holds the big cell's open.
func TestBigCellDoesNotDelaySmallCells(t *testing.T) {
	if testing.Short() {
		t.Skip("generates a million messages")
	}
	if raceEnabled {
		t.Skip("a million messages under the race detector take minutes")
	}
	big := seedCell(t, seed{slug: "big", person: "bob", message: "first"})
	genStart := time.Now()
	execSQL(t, big.dir,
		`WITH RECURSIVE n(i) AS (SELECT 2 UNION ALL SELECT i + 1 FROM n WHERE i < 1000000)
		 INSERT INTO messages (id, channel_id, author_id, body, created_at)
		 SELECT i, 1, 1, 'message ' || i, 1700000000000 + i FROM n`)
	t.Logf("generated 1,000,000 messages in %v", time.Since(genStart))

	specs := []CellSpec{specOf("big", big.dir)}
	for i := 0; i < 9; i++ {
		slug := "small" + strconv.Itoa(i)
		specs = append(specs, specOf(slug, newCellDir(t, slug)))
	}
	h, _ := newHost(t, specs, Options{}, hooks{})
	activeAt := make([]time.Time, len(specs))
	start := time.Now()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitFor(t, "every cell is active", func() bool {
		for i, s := range h.Status() {
			if s.State == StateActive && activeAt[i].IsZero() {
				activeAt[i] = time.Now()
			}
		}
		return h.Active()
	})
	var lastSmall time.Duration
	for i := 1; i < len(specs); i++ {
		lastSmall = max(lastSmall, activeAt[i].Sub(start))
	}
	t.Logf("big cell active after %v; last small cell after %v", activeAt[0].Sub(start), lastSmall)
	req := httptest.NewRequest("GET", "/c/big/v1/channels/general/messages", nil)
	req.Header.Set("Authorization", "Bearer "+big.token)
	rec := httptest.NewRecorder()
	h.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("the big cell's history = %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestCrashAtKillPoints: an open killed after store.Open, after server.New
// or inside Run's start never served a request; a fresh host on the same
// directories then starts the cell cleanly, with its data.
func TestCrashAtKillPoints(t *testing.T) {
	for _, kp := range []struct {
		name  string
		point point
	}{
		{"after store.Open", pointStoreOpened},
		{"after server.New", pointServerBuilt},
		{"inside Run's start", pointRunReady},
	} {
		t.Run(kp.name, func(t *testing.T) {
			w := newWorld(t)
			specs := []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}
			var first *Host
			var refused atomic.Bool
			k := hooks{at: func(p point, id CellID, st *store.Store) error {
				if p != kp.point || id != idOf("alpha") {
					return nil
				}
				// The dead process's handle: closed only when the test ends.
				t.Cleanup(func() { _ = st.Close() })
				rec := httptest.NewRecorder()
				first.Handler().ServeHTTP(rec, httptest.NewRequest("GET", "/c/alpha/healthz", nil))
				refused.Store(rec.Code == http.StatusNotFound && rec.Body.String() == string(notFoundBody))
				return errKilled
			}}
			h := runHostWith(t, specs, Options{}, k, func(h *Host) { first = h })
			if !refused.Load() {
				t.Fatal("at the kill point the host did not refuse the cell's requests")
			}
			if s := h.state(t, idOf("alpha")); s.State == StateActive {
				t.Fatal("a killed open became active")
			}
			if got := h.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusNotFound {
				t.Fatalf("the killed cell answered %d", got.status)
			}
			h.stop() // the process is gone

			fresh := runHost(t, specs, Options{})
			if s := fresh.state(t, idOf("alpha")); s.State != StateActive {
				t.Fatalf("after the crash alpha = %s (%s), want active", s.State, s.Reason)
			}
			got := fresh.call(t, "GET", "/c/alpha/v1/channels/general/messages", w[0].token, nil)
			if got.status != http.StatusOK || !strings.Contains(got.body, w[0].message) {
				t.Errorf("alpha after the crash = %d %s, want its first message", got.status, got.body)
			}
		})
	}
}

// TestCollidingWorldIsolation: the P2 forms of I-1, I-4 and I-10. Ann's
// alpha bearer means nothing in bravo; general in each cell holds only its
// own message; file 1 in each cell is that cell's bytes.
func TestCollidingWorldIsolation(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}, Options{})
	ann, ben := w[0].token, w[1].token

	if got := h.call(t, "GET", "/c/bravo/v1/channels/general/messages", ann, nil); got.status != http.StatusUnauthorized {
		t.Errorf("Ann's alpha bearer in bravo = %d %s, want 401", got.status, got.body)
	}
	if got := h.call(t, "GET", "/c/alpha/v1/channels/general/messages", ben, nil); got.status != http.StatusUnauthorized {
		t.Errorf("Ben's bravo bearer in alpha = %d %s, want 401", got.status, got.body)
	}
	for _, c := range []struct {
		slug, token, own, other string
	}{
		{"alpha", ann, w[0].message, w[1].message},
		{"bravo", ben, w[1].message, w[0].message},
	} {
		got := h.call(t, "GET", "/c/"+c.slug+"/v1/channels/general/messages", c.token, nil)
		if got.status != http.StatusOK || !strings.Contains(got.body, c.own) || strings.Contains(got.body, c.other) {
			t.Errorf("%s general = %d %s, want only %q", c.slug, got.status, got.body, c.own)
		}
	}
	for _, c := range []seededCell{w[0], w[1]} {
		got := h.call(t, "POST", "/c/"+c.slug+"/v2/channels/general/files?filename=f.txt", c.token, strings.NewReader(c.file))
		if got.status != http.StatusCreated {
			t.Fatalf("upload to %s = %d %s", c.slug, got.status, got.body)
		}
		if !strings.Contains(got.body, `"id":1`) {
			t.Fatalf("upload to %s = %s, want file id 1 (colliding)", c.slug, got.body)
		}
	}
	for _, c := range []seededCell{w[0], w[1]} {
		got := h.call(t, "GET", "/c/"+c.slug+"/v2/files/1", c.token, nil)
		if got.status != http.StatusOK || got.body != c.file {
			t.Errorf("%s file 1 = %d %q, want %q", c.slug, got.status, got.body, c.file)
		}
	}
}

// TestNoSQLInPackage: the host has no SQL of its own, so internal/server's
// visibility guard (issue #116) never needs to know it. No file here imports
// database/sql but the one test fixture that damages databases on disk.
func TestNoSQLInPackage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		parsed, err := parser.ParseFile(fset, f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			if (path == "database/sql" || strings.HasPrefix(path, "database/sql/") || strings.HasPrefix(path, "modernc.org/sqlite")) && f != sqlFixtureFile {
				t.Errorf("%s imports %s", f, path)
			}
		}
	}
	if _, err := os.Stat(sqlFixtureFile); err != nil {
		t.Errorf("the SQL fixture %s moved: %v", sqlFixtureFile, err)
	}
}
