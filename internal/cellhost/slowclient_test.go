package cellhost

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"
)

// Clients that never finish their half of a request (issue #3420). Every
// deadline here is the test's, so none waits for a real one.

// rawConn sends head and body to h's listener by hand and returns the
// connection, from which nothing has been read.
func rawConn(t *testing.T, h *testHost, head, body string) net.Conn {
	t.Helper()
	u, err := url.Parse(h.url)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.(*net.TCPConn).SetReadBuffer(4096)
	if _, err := io.WriteString(conn, head+"\r\nHost: "+u.Host+"\r\n\r\n"+body); err != nil {
		t.Fatal(err)
	}
	return conn
}

// webHeld is the web client places held across the host.
func webHeld(h *Host) (n int) {
	for _, u := range h.admission.web.Usage(h.shareKey(idOf("alpha")), h.shareKey(idOf("bravo"))) {
		n += u.Holding
	}
	return n
}

// TestWebClientSlowReaders: clients with no account that ask for /app/ files
// and never read them hold the web client's own places and no admission slot,
// so both communities' API answers; what is over the places is refused; and
// at the write deadline the places come back, though the clients read
// nothing still.
func TestWebClientSlowReaders(t *testing.T) {
	const slots = 2 // of the host: 4 web client places
	// Larger than the sockets' buffers, and not compressible.
	big := make([]byte, 24<<20)
	rnd := rand.NewChaCha8([32]byte{})
	_, _ = rnd.Read(big)
	web := fstest.MapFS{
		"index.html":     {Data: []byte("<!doctype html><title>page</title>")},
		"assets/big.bin": {Data: big},
	}
	run := func(t *testing.T, write time.Duration) (*testHost, []seededCell) {
		w := newWorld(t)
		specs := []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)}
		for i := range specs {
			specs[i].Config.WebFS = web
		}
		h := runHostWith(t, specs, Options{Admission: AdmissionOptions{InFlight: slots}}, hooks{}, func(h *Host) {
			h.admission.deadlines[classWebClient] = slotDeadlines{body: time.Second, write: write}
		})
		for range webClientPerSlot * slots {
			rawConn(t, h, "GET /c/alpha/app/assets/big.bin HTTP/1.1", "")
		}
		return h, w
	}
	t.Run("they hold no slot", func(t *testing.T) {
		h, w := run(t, time.Hour)
		waitFor(t, "every web client place is held and no slot", func() bool {
			return webHeld(h.Host) == webClientPerSlot*slots && heldOf(h.Host) == 0
		})
		for _, c := range w[:2] {
			if got := h.call(t, "GET", "/c/"+c.slug+"/v1/whoami", c.token, nil); got.status != http.StatusOK {
				t.Errorf("%s's API beside the slow readers = %d %s, want 200", c.slug, got.status, got.body)
			}
		}
		got := h.call(t, "GET", "/c/alpha/app/", "", nil)
		if got.status != http.StatusServiceUnavailable || got.body != string(busyBody) {
			t.Errorf("a page past the places = %d %s, want the 503 server_busy", got.status, got.body)
		}
	})
	t.Run("the write deadline ends them", func(t *testing.T) {
		h, _ := run(t, 100*time.Millisecond)
		waitFor(t, "the slow readers' places come back", func() bool { return webHeld(h.Host) == 0 })
		if got := h.call(t, "GET", "/c/alpha/app/", "", nil); got.status != http.StatusOK {
			t.Errorf("a page after them = %d %s, want 200", got.status, got.body)
		}
	})
}

// TestStopCutsOffSlowClients: a client that trickles its body, or never reads
// its answer, does not hold Stop open past StopTimeout, with one cell or
// several, with admission or without, and whatever deadline the handler sets.
func TestStopCutsOffSlowClients(t *testing.T) {
	const upload = "POST /c/alpha/v2/channels/general/files?filename=a.txt HTTP/1.1\r\nContent-Type: text/plain\r\nContent-Length: 100000\r\nAuthorization: Bearer "
	neverRead := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1<<20)
		for {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	})
	// A handler that reads on, moving its own deadline after every byte, as
	// the MCP and avatar routes set theirs.
	ownDeadline := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		buf := make([]byte, 1)
		for {
			if err := rc.SetReadDeadline(time.Now().Add(time.Hour)); err != nil {
				t.Errorf("SetReadDeadline: %v", err)
			}
			if _, err := r.Body.Read(buf); err != nil {
				return
			}
		}
	})
	for _, client := range []struct {
		name    string
		handler http.Handler // nil: the cell's own
	}{{"trickles its body", nil}, {"trickles to a handler with its own deadline", ownDeadline}, {"never reads", neverRead}} {
		for _, host := range []struct {
			name  string
			cells int
			opts  Options
		}{
			{"one cell", 1, Options{}},
			{"two cells, admission off", 2, Options{Admission: AdmissionOptions{Disabled: true}}},
			{"two cells", 2, Options{}},
		} {
			t.Run(client.name+", "+host.name, func(t *testing.T) {
				w := newWorld(t)
				var specs []CellSpec
				for _, c := range w[:host.cells] {
					specs = append(specs, specOf(c.slug, c.dir))
				}
				host.opts.StopTimeout = 20 * time.Millisecond
				h := runHostWith(t, specs, host.opts, hooks{}, func(h *Host) {
					if h.admission != nil { // its deadlines must not be what ends it
						for c := range h.admission.deadlines {
							h.admission.deadlines[c] = slotDeadlines{body: time.Hour, write: time.Hour}
						}
					}
				})
				if client.handler != nil {
					swapHandler(h, idOf("alpha"), client.handler)
				}
				conn := rawConn(t, h, upload+w[0].token, "a")
				done := make(chan struct{})
				defer close(done)
				go func() {
					for {
						select {
						case <-done:
							return
						case <-time.After(5 * time.Millisecond):
							if _, err := io.WriteString(conn, "a"); err != nil {
								return
							}
						}
					}
				}()
				a := h.byID[idOf("alpha")]
				waitFor(t, "the request is in flight", func() bool {
					a.mu.Lock()
					defer a.mu.Unlock()
					return a.inflight == 1
				})
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := h.Stop(ctx, idOf("alpha")); err != nil {
					t.Fatalf("Stop with a slow client = %v", err)
				}
				if s := h.state(t, idOf("alpha")); s.State != StateStopped {
					t.Errorf("alpha = %s, want stopped", s.State)
				}
				if err := h.Start(ctx, idOf("alpha")); err != nil {
					t.Errorf("Start after it: %v", err)
				}
			})
		}
	}
}

// TestSlotWriterCutOff: once cut off a request's deadlines stay past, and a
// hijacked connection is never touched: it is its socket's.
func TestSlotWriterCutOff(t *testing.T) {
	for _, hijack := range []bool{false, true} {
		rec := &deadlineRecorder{}
		sw := &slotWriter{ResponseWriter: rec}
		if hijack {
			conn, _, err := sw.Hijack()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
		}
		sw.cutOff()
		if err := errors.Join(sw.SetReadDeadline(time.Time{}), sw.SetWriteDeadline(time.Time{})); err != nil {
			t.Fatal(err)
		}
		want := longPast
		if hijack {
			want = time.Time{}
		}
		if !rec.read.Equal(want) || !rec.write.Equal(want) {
			t.Errorf("hijacked %v: deadlines %v, %v; want %v", hijack, rec.read, rec.write, want)
		}
	}
}

// deadlineRecorder is a ResponseWriter that keeps the deadlines set on it.
type deadlineRecorder struct {
	http.ResponseWriter
	read, write time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error  { d.read = t; return nil }
func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error { d.write = t; return nil }
func (d *deadlineRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, _ := net.Pipe()
	return conn, nil, nil
}

// answersThenWaits is a handler whose answer goes out whole, and which then
// works on until its request's context ends or gate opens.
func answersThenWaits(gate <-chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4")
		_, _ = io.WriteString(w, "done")
		_ = http.NewResponseController(w).Flush()
		select {
		case <-r.Context().Done():
		case <-gate:
		}
	})
}

// TestStopEndsTheCutConnection: a request that a stop cuts off after its
// answer went out whole takes its connection with it. Kept alive, the
// connection would carry the next request, to another community, with a
// context that has ended already.
func TestStopEndsTheCutConnection(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("admission off %v", off), func(t *testing.T) {
			w := newWorld(t)
			h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
				Options{StopTimeout: 20 * time.Millisecond, Admission: AdmissionOptions{Disabled: off}})
			swapHandler(h, idOf("alpha"), answersThenWaits(nil))
			var ran atomic.Int64
			swapHandler(h, idOf("bravo"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ran.Add(1)
				if err := r.Context().Err(); err != nil {
					t.Errorf("bravo's request began with its context ended: %v", err)
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			conn := rawConn(t, h, "GET /c/alpha/x HTTP/1.1", "")
			br := bufio.NewReader(conn)
			resp, err := http.ReadResponse(br, nil)
			if err != nil {
				t.Fatal(err)
			}
			if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "done" {
				t.Fatalf("alpha's answer = %q, %v", b, err)
			}
			_ = resp.Body.Close()
			if err := h.Stop(context.Background(), idOf("alpha")); err != nil {
				t.Fatal(err)
			}
			// The connection is closed or closing: the write may fail, and
			// no answer may come.
			_, _ = io.WriteString(conn, "POST /c/bravo/y HTTP/1.1\r\nHost: cell\r\nContent-Length: 1\r\n\r\na")
			if resp, err := http.ReadResponse(br, nil); err == nil {
				_ = resp.Body.Close()
				t.Errorf("the cut connection answered bravo's request %d", resp.StatusCode)
			}
			if n := ran.Load(); n != 0 {
				t.Errorf("bravo's handler ran %d times on the cut connection", n)
			}
			if got := h.call(t, "GET", "/c/bravo/y", "", nil); got.status != http.StatusNoContent {
				t.Errorf("bravo on its own connection = %d", got.status)
			}
		})
	}
}

// TestStopEndsOnlyItsStream: over HTTP/2, which a TLS listener would speak,
// cutting off one community's request leaves another's stream on the same
// connection running, and the connection good for more.
func TestStopEndsOnlyItsStream(t *testing.T) {
	for _, off := range []bool{false, true} {
		t.Run(fmt.Sprintf("admission off %v", off), func(t *testing.T) {
			w := newWorld(t)
			h := runHost(t, []CellSpec{specOf(w[0].slug, w[0].dir), specOf(w[1].slug, w[1].dir)},
				Options{StopTimeout: 20 * time.Millisecond, Admission: AdmissionOptions{Disabled: off}})
			ts := httptest.NewUnstartedServer(h.Handler())
			ts.EnableHTTP2 = true
			var conns atomic.Int64
			ts.Config.ConnState = func(_ net.Conn, s http.ConnState) {
				if s == http.StateNew {
					conns.Add(1)
				}
			}
			ts.StartTLS()
			t.Cleanup(ts.Close)
			get := func(slug string) *http.Response {
				t.Helper()
				resp, err := ts.Client().Get(ts.URL + "/c/" + slug + "/x")
				if err != nil {
					t.Fatalf("%s: %v", slug, err)
				}
				if resp.ProtoMajor != 2 {
					t.Fatalf("%s answered over %s, want HTTP/2", slug, resp.Proto)
				}
				return resp
			}
			gate := make(chan struct{})
			bravoEnded := make(chan error, 1)
			swapHandler(h, idOf("alpha"), answersThenWaits(nil))
			swapHandler(h, idOf("bravo"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				answersThenWaits(gate).ServeHTTP(w, r)
				bravoEnded <- r.Context().Err()
			}))
			alpha, bravo := get("alpha"), get("bravo")
			defer func() { _ = alpha.Body.Close() }()
			defer func() { _ = bravo.Body.Close() }()
			if err := h.Stop(context.Background(), idOf("alpha")); err != nil {
				t.Fatal(err)
			}
			again := get("bravo")
			defer func() { _ = again.Body.Close() }()
			select {
			case err := <-bravoEnded:
				t.Fatalf("a stream of bravo's ended with alpha's: %v", err)
			default:
			}
			close(gate)
			for range 2 {
				if err := <-bravoEnded; err != nil {
					t.Errorf("a stream of bravo's ended with %v", err)
				}
			}
			if n := conns.Load(); n != 1 {
				t.Errorf("%d connections, want everything on one", n)
			}
		})
	}
}
