package cellhost

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

// Admission through the host's dispatch, over real cells and a real
// listener (issue #3285).

// heldOf is the slots held across the host now.
func heldOf(h *Host) int {
	h.admission.mu.Lock()
	defer h.admission.mu.Unlock()
	return h.admission.held
}

// swapHandler replaces cell id's handler, for the rest of the test.
func swapHandler(h *testHost, id CellID, handler http.Handler) {
	c := h.byID[id]
	c.mu.Lock()
	c.handler = handler
	c.mu.Unlock()
}

// blocker is a cell handler that holds every request until opened.
type blocker struct {
	entered atomic.Int64
	gate    chan struct{}
	once    sync.Once
}

func newBlocker(t *testing.T) *blocker {
	b := &blocker{gate: make(chan struct{})}
	t.Cleanup(b.open)
	return b
}

func (b *blocker) open() { b.once.Do(func() { close(b.gate) }) }

func (b *blocker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.entered.Add(1)
	select {
	case <-b.gate:
	case <-r.Context().Done():
	}
	w.WriteHeader(http.StatusNoContent)
}

// fire sends n concurrent GETs of path and returns their responses once all
// have ended.
func fire(t *testing.T, h *testHost, n int, path string) (wait func() []response) {
	t.Helper()
	out := make([]response, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(h.url + path) // #nosec G107 -- the test's own listener
			if err != nil {
				t.Errorf("GET %s: %v", path, err)
				return
			}
			defer func() { _ = resp.Body.Close() }()
			b, _ := io.ReadAll(resp.Body)
			out[i] = response{status: resp.StatusCode, header: resp.Header, body: string(b)}
		}()
	}
	return func() []response { wg.Wait(); return out }
}

func statuses(rs []response) map[int]int {
	m := map[int]int{}
	for _, r := range rs {
		m[r.status]++
	}
	return m
}

// TestRouteClassTable: every route of the server's table has exactly one
// admission class, and every row of the table is a route (§10.3.2); the
// classes the design names are pinned: sockets are upgrades, /mcp is the
// long wait, uploads and long reads are unbounded and never borrow.
func TestRouteClassTable(t *testing.T) {
	dir := newCellDir(t, "routes")
	st, err := store.Open(context.Background(), filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := cellConfig()
	cfg.DataDir = dir
	// With a web client, so its routes are in the table too.
	cfg.WebFS = fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}}
	patterns := server.New(cfg, st).RoutePatterns()

	served := map[string]bool{}
	for _, p := range patterns {
		served[p] = true
		if _, ok := routeClasses[p]; !ok {
			t.Errorf("route %q has no admission class: add it to routeClasses (routeclass.go)", p)
		}
	}
	var extra []string
	for p := range routeClasses {
		if !served[p] {
			extra = append(extra, p)
		}
	}
	sort.Strings(extra)
	if len(extra) > 0 {
		t.Errorf("routeClasses rows that are not routes: %q", extra)
	}

	want := map[routeClass][]string{
		classUpgrade: {"GET /v0/ws", "GET /v1/events/person/ws", "GET /v1/events/ws", "GET /v1/voice/occupancy/ws",
			"GET /v1/voice/ws", "GET /v1/ws", "GET /v2/ws"},
		classLongWait:  {"/mcp"},
		classWebClient: {"GET /app/"},
		classUpload:    {"POST /v1/dms/{conversation}/files", "POST /v2/channels/{channel}/files", "PUT /v1/principals/{id}/avatar"},
	}
	for class, pats := range want {
		var got []string
		for p, c := range routeClasses {
			if c == class {
				got = append(got, p)
			}
		}
		sort.Strings(got)
		if !reflect.DeepEqual(got, pats) {
			t.Errorf("%s routes = %q, want %q", class, got, pats)
		}
	}
	for _, p := range []string{"GET /v2/files/{id}", "GET /v1/dms/{conversation}/files/{file}/content",
		"GET /v2/channels/{channel}/messages", "GET /v2/channels/{channel}/messages/search", "GET /v1/audit"} {
		if routeClasses[p] != classLongRead {
			t.Errorf("%s is %s, want a long read", p, routeClasses[p])
		}
	}
	for c := classBounded; c <= classWebClient; c++ {
		if c.bounded() != (c == classBounded) {
			t.Errorf("%s bounded = %v", c, c.bounded())
		}
		if d := defaultDeadlines()[c]; d.body <= 0 || d.write <= 0 {
			t.Errorf("%s has no deadlines: %+v", c, d)
		}
	}

	rc := newRouteClassifier()
	for _, tt := range []struct {
		method, path string
		want         routeClass
	}{
		{"GET", "/v2/ws", classUpgrade},
		{"GET", "/v1/events/ws", classUpgrade},
		{"POST", "/mcp", classLongWait},
		{"POST", "/v2/channels/general/files", classUpload},
		{"GET", "/v2/files/7", classLongRead},
		{"HEAD", "/v2/files/7", classLongRead},
		{"GET", "/app/assets/index.js", classWebClient},
		{"POST", "/v1/channels/general/messages", classBounded},
		{"GET", "/v1/whoami", classBounded},
		{"GET", "/no/such/route", classBounded},
		{"DELETE", "/v2/ws", classBounded}, // the cell answers 405 at once
	} {
		r, _ := http.NewRequest(tt.method, "http://cell"+tt.path, nil)
		if got := rc.classify(r); got != tt.want {
			t.Errorf("%s %s = %s, want %s", tt.method, tt.path, got, tt.want)
		}
	}
}

// TestAdmissionOneCellIdentical: a host with one cell answers exactly as with
// admission off (§10.1): the same status, headers and bytes over a sample
// of routes, a refusal and a write among them.
func TestAdmissionOneCellIdentical(t *testing.T) {
	w := newWorld(t)
	paths := []struct{ method, path, body string }{
		{"GET", "/c/alpha/healthz", ""},
		{"GET", "/c/alpha/v1/whoami", ""},
		{"GET", "/c/alpha/v1/channels", ""},
		{"GET", "/c/alpha/v1/channels/general/messages", ""},
		{"GET", "/c/alpha/v1/approvals/1", ""},
		{"GET", "/c/alpha/v1/no-such-route", ""},
		{"DELETE", "/c/alpha/v2/ws", ""},
		{"POST", "/c/alpha/v1/channels/nosuch/messages", `{"body":"x"}`},
		{"GET", "/c/bravo/v1/whoami", ""},
	}
	run := func(opts AdmissionOptions) []string {
		h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir)}, Options{Admission: opts})
		defer h.stop()
		if h.admission != nil {
			t.Fatalf("a one-cell host built admission (%+v)", opts)
		}
		var out []string
		for _, p := range paths {
			var body io.Reader
			if p.body != "" {
				body = strings.NewReader(p.body)
			}
			r := h.call(t, p.method, p.path, w[0].token, body)
			hdr := r.header.Clone()
			hdr.Del("Date")
			hdr.Del("X-Request-Id")
			out = append(out, fmt.Sprintf("%s %s: %d %v %s", p.method, p.path, r.status, hdr, r.body))
		}
		return out
	}
	on := run(AdmissionOptions{InFlight: 1, Queued: 1})
	off := run(AdmissionOptions{Disabled: true})
	for i := range on {
		if on[i] != off[i] {
			t.Errorf("admission on and off differ:\n on: %s\noff: %s", on[i], off[i])
		}
	}
}

// TestAdmissionOnAndOff: with admission off a host hands every request to
// its cell, as #3281 did (today's behaviour, for #3290's comparison); with it
// on, the same burst over the budget queues and is refused.
func TestAdmissionOnAndOff(t *testing.T) {
	tests := []struct {
		name         string
		opts         AdmissionOptions
		wantEntered  int64
		wantStatuses map[int]int
	}{
		{"off", AdmissionOptions{Disabled: true, InFlight: 1, Queued: 1}, 4, map[int]int{http.StatusNoContent: 4}},
		// Alpha alone: a share of 1, a queue of 1, the rest refused; the
		// queued one is refused after its wait, since the slot is held.
		{"on", AdmissionOptions{InFlight: 1, Queued: 1, MaxWait: 100 * time.Millisecond}, 1,
			map[int]int{http.StatusNoContent: 1, http.StatusServiceUnavailable: 3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}, Options{Admission: tt.opts})
			b := newBlocker(t)
			swapHandler(h, idOf("alpha"), b)
			wait := fire(t, h, 4, "/c/alpha/healthz")
			waitFor(t, "requests to reach alpha", func() bool { return b.entered.Load() >= tt.wantEntered })
			time.Sleep(300 * time.Millisecond) // past MaxWait: nothing more gets in
			if got := b.entered.Load(); got != tt.wantEntered {
				t.Errorf("requests in alpha's handler = %d, want %d", got, tt.wantEntered)
			}
			b.open()
			if got := statuses(wait()); !reflect.DeepEqual(got, tt.wantStatuses) {
				t.Errorf("statuses = %v, want %v", got, tt.wantStatuses)
			}
		})
	}
}

// TestAdmissionRefusalsIdentical: the 503 is the existing server_busy error
// with Retry-After: 1, and its bytes are the same whichever cell is refused
// and whichever is flooding. It names no community and carries no
// Conch-Community.
func TestAdmissionRefusalsIdentical(t *testing.T) {
	refusal := func(flooder, victim int) response {
		w := newWorld(t)
		h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
			Options{Admission: AdmissionOptions{InFlight: 2, Queued: 2, MaxWait: 50 * time.Millisecond}})
		defer h.stop()
		bf, bv := newBlocker(t), newBlocker(t)
		swapHandler(h, idOf(w[flooder].slug), bf)
		swapHandler(h, idOf(w[victim].slug), bv)
		floodWait := fire(t, h, 10, "/c/"+w[flooder].slug+"/healthz")
		waitFor(t, "the flood to hold the host", func() bool { return heldOf(h.Host) == 2 })
		victimWait := fire(t, h, 4, "/c/"+w[victim].slug+"/healthz")
		got := victimWait()
		bf.open()
		bv.open()
		floodWait()
		for _, r := range got {
			if r.status == http.StatusServiceUnavailable {
				return r
			}
		}
		t.Fatalf("%s was never refused while %s flooded: %v", w[victim].slug, w[flooder].slug, statuses(got))
		return response{}
	}
	a, b := refusal(0, 1), refusal(1, 0)
	for _, r := range []response{a, b} {
		if r.body != string(busyBody) {
			t.Errorf("refusal body = %q, want %q", r.body, busyBody)
		}
		if r.body != `{"code":"server_busy","message":"the server is busy; retry shortly","retry_after_seconds":1}`+"\n" {
			t.Errorf("refusal body = %q, not the design's", r.body)
		}
		if r.header.Get("Retry-After") != "1" || r.header.Get("Content-Type") != "application/json" {
			t.Errorf("refusal headers = %v", r.header)
		}
		if _, ok := r.header["Conch-Community"]; ok {
			t.Error("a refusal carries Conch-Community")
		}
		if strings.Contains(r.body, "alpha") || strings.Contains(r.body, "bravo") {
			t.Error("a refusal names a community")
		}
	}
	ha, hb := a.header.Clone(), b.header.Clone()
	ha.Del("Date")
	hb.Del("Date")
	if a.status != b.status || a.body != b.body || !reflect.DeepEqual(ha, hb) {
		t.Errorf("refusals differ by which cell floods:\n%d %v %q\n%d %v %q", a.status, ha, a.body, b.status, hb, b.body)
	}
}

// TestAdmissionSocketsHoldNoSlot: an upgraded socket holds its slot only
// until its handshake hijacks the connection. With 100 sockets open in
// alpha, the budget is untouched: bravo is admitted to its full share, and
// alpha's own requests too.
func TestAdmissionSocketsHoldNoSlot(t *testing.T) {
	w := newWorld(t)
	// Four credentials for alpha's Ann: a credential may hold 32 sockets.
	tokens := []string{w[0].token}
	st, err := store.Open(context.Background(), filepath.Join(w[0].dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		_, tok, err := st.CreateCredential(context.Background(), "system", 1, fmt.Sprintf("socket-%d", i), nil)
		if err != nil {
			t.Fatal(err)
		}
		tokens = append(tokens, tok)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 4, Queued: 8}})
	paths := []string{"/c/alpha/v2/ws?channel=general", "/c/alpha/v1/events/ws?channel=general"}
	for i := 0; i < 100; i++ {
		dialCell(t, h, paths[i%2], tokens[i%4])
	}
	// The dial returns when the client reads the 101, which coder/websocket
	// writes before it hijacks the connection, so the last socket's slot can
	// still be on its way back. Wait for it: a socket that kept its slot
	// past the handshake would hold it forever and fail here.
	waitFor(t, "every socket's slot is given back", func() bool { return heldOf(h.Host) == 0 })
	if got := h.call(t, "GET", "/c/alpha/v1/whoami", w[0].token, nil); got.status != http.StatusOK {
		t.Errorf("alpha's request beside its sockets: %d", got.status)
	}
	b := newBlocker(t)
	swapHandler(h, idOf("bravo"), b)
	wait := fire(t, h, 2, "/c/bravo/healthz") // bravo's share: ceil(4/2)
	waitFor(t, "bravo's full share", func() bool { return b.entered.Load() == 2 })
	b.open()
	if got := statuses(wait()); got[http.StatusNoContent] != 2 {
		t.Errorf("bravo: %v", got)
	}
}

// TestAdmissionHijackGivesTheSlotBack: during the handshake the socket holds
// its slot, and the Hijack that hands the connection over gives it back.
func TestAdmissionHijackGivesTheSlotBack(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 4}})
	var before, after atomic.Int64
	before.Store(-1)
	after.Store(-1)
	swapHandler(h, idOf("alpha"), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		before.Store(int64(heldOf(h.Host)))
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack through the host's writer: %v", err)
			return
		}
		after.Store(int64(heldOf(h.Host)))
		_, _ = brw.WriteString("HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
		_ = brw.Flush()
		_ = conn.Close()
	}))
	resp, err := http.Get(h.url + "/c/alpha/v2/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if before.Load() != 1 || after.Load() != 0 {
		t.Errorf("slots held before the hijack %d, after %d; want 1 and 0", before.Load(), after.Load())
	}
}

// TestAdmissionFloodQuietDelivered is I-23's functional form (the latency
// form is #3290): alpha floods posts from 64 goroutines; bravo posts in the
// meantime. Every bravo post is admitted, and every one reaches bravo's
// socket. Whatever alpha is refused is the one server_busy refusal.
func TestAdmissionFloodQuietDelivered(t *testing.T) {
	w := newWorld(t)
	h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 8, Queued: 16}})
	sock := dialCell(t, h, "/c/bravo/v2/ws?channel=general", w[1].token)

	stop := make(chan struct{})
	var stopOnce sync.Once
	stopFlood := func() { stopOnce.Do(func() { close(stop) }) }
	var flood sync.WaitGroup
	// Stopped before the host is, whatever ends the test.
	t.Cleanup(func() { stopFlood(); flood.Wait() })
	var alphaStatus sync.Map
	var badRefusal atomic.Int64
	for i := 0; i < 64; i++ {
		flood.Add(1)
		go func() {
			defer flood.Done()
			for k := 0; ; k++ {
				select {
				case <-stop:
					return
				default:
				}
				req, _ := http.NewRequest("POST", h.url+"/c/alpha/v1/channels/general/messages", strings.NewReader(`{"body":"flood"}`))
				req.Header.Set("Authorization", "Bearer "+w[0].token)
				req.Header.Set("Content-Type", "application/json")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					return // the host is gone: the test has ended
				}
				b, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				n, _ := alphaStatus.LoadOrStore(resp.StatusCode, new(atomic.Int64))
				n.(*atomic.Int64).Add(1)
				if resp.StatusCode == http.StatusServiceUnavailable && string(b) != string(busyBody) {
					badRefusal.Add(1)
				}
			}
		}()
	}
	const posts = 5
	for i := 0; i < posts; i++ {
		time.Sleep(200 * time.Millisecond)
		got := h.call(t, "POST", "/c/bravo/v1/channels/general/messages", w[1].token,
			strings.NewReader(fmt.Sprintf(`{"body":"bravo post %d"}`, i)))
		if got.status != http.StatusCreated {
			t.Errorf("bravo post %d during alpha's flood: %d %s", i, got.status, got.body)
		}
	}
	stopFlood()
	flood.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seen := map[string]bool{}
	for len(seen) < posts {
		_, raw, err := sock.Read(ctx)
		if err != nil {
			t.Fatalf("bravo's socket got %d of %d posts: %v", len(seen), posts, err)
		}
		for i := 0; i < posts; i++ {
			if s := fmt.Sprintf("bravo post %d", i); strings.Contains(string(raw), s) {
				seen[s] = true
			}
		}
	}
	if n := badRefusal.Load(); n != 0 {
		t.Errorf("%d of alpha's 503s were not the server_busy refusal", n)
	}
	summary := map[any]int64{}
	alphaStatus.Range(func(k, v any) bool { summary[k] = v.(*atomic.Int64).Load(); return true })
	t.Logf("alpha's flood: statuses %v", summary)
	if heldOf(h.Host) != 0 {
		t.Errorf("held after the flood = %d", heldOf(h.Host))
	}
}

// TestAdmissionSlowBodyCannotPinASlot (decision Q15a): a client trickling a
// body holds its slot only until the body deadline, then its request fails
// and the slot is free, while the client is still sending.
func TestAdmissionSlowBodyCannotPinASlot(t *testing.T) {
	w := newWorld(t)
	const deadline = 300 * time.Millisecond
	h := runHostWith(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
		Options{Admission: AdmissionOptions{InFlight: 4}}, hooks{}, func(h *Host) {
			h.admission.deadlines[classBounded] = slotDeadlines{body: deadline, write: 30 * time.Second}
		})
	u, err := url.Parse(h.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	head := "POST /c/alpha/v1/channels/general/messages HTTP/1.1\r\nHost: " + u.Host +
		"\r\nAuthorization: Bearer " + w[0].token + "\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n{"
	if _, err := io.WriteString(conn, head); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	trickled := make(chan struct{})
	go func() {
		defer close(trickled)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if _, err := io.WriteString(conn, " "); err != nil {
					return
				}
			}
		}
	}()
	waitFor(t, "the slow request to be admitted", func() bool { return heldOf(h.Host) == 1 })
	start := time.Now()
	waitFor(t, "the slot to be given back", func() bool { return heldOf(h.Host) == 0 })
	if held := time.Since(start); held > deadline+2*time.Second {
		t.Errorf("the trickled body held its slot %s, past its %s deadline", held, deadline)
	}
	select {
	case <-trickled:
		// The server may have closed the connection already; that is a
		// failed request too.
	default:
		// Still trickling, and the slot is free.
	}
	close(stop)
	<-trickled
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode < 400 {
			t.Errorf("the trickled request answered %d, want a failure", resp.StatusCode)
		}
	}
	if got := h.call(t, "GET", "/c/alpha/v1/whoami", w[0].token, nil); got.status != http.StatusOK {
		t.Errorf("alpha after the slow body: %d", got.status)
	}
}
