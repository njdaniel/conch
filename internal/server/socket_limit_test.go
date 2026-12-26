package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/pkg/schema"
)

// The per-credential cap on open WebSockets (issue #309). Every socket read
// has a deadline. A socket ending is seen by the server a moment after the
// client ends it, so a test that wants the count back polls it against a
// deadline (waitSockets) instead of sleeping a guessed time.

// socketRoutes are the six routes the cap spans, as paths on channel alpha.
// The occupancy socket (issue #596) names no channel: it is the caller's
// across every channel they are in.
var socketRoutes = []struct {
	name string
	path string
}{
	{"v0", "/v0/ws?channel=alpha"},
	{"v1", "/v1/ws?channel=alpha"},
	{"v2", "/v2/ws?channel=alpha"},
	{"events", "/v1/events/ws?channel=alpha"},
	{"voice", "/v1/voice/ws?channel=alpha"},
	{"voice occupancy", "/v1/voice/occupancy/ws"},
}

// perChannel reports whether a socket route of socketRoutes is opened on one
// channel, and so is refused to a non-member and closed by a removal.
func perChannel(path string) bool { return strings.HasSuffix(path, "?channel=alpha") }

func capDial(base, path, token string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return capDialContext(ctx, base, path, token)
}

func capDialContext(ctx context.Context, base, path, token string) (*websocket.Conn, *http.Response, error) {
	var hdr http.Header
	if token != "" {
		hdr = http.Header{"Authorization": {"Bearer " + token}}
	}
	return websocket.Dial(ctx, base+path, &websocket.DialOptions{HTTPHeader: hdr}) //nolint:bodyclose // closed by the caller when refused
}

// capOpen dials and fails the test unless the upgrade succeeds. The socket
// is closed with the test.
func capOpen(t *testing.T, base, path, token string) *websocket.Conn {
	t.Helper()
	conn, resp, err := capDial(base, path, token)
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
			_ = resp.Body.Close()
		}
		t.Fatalf("dial %s = %v (status %d)", path, err, status)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	go drainCapSocket(conn)
	return conn
}

// Reading lets the client respond to keepalive pings and close frames.
func drainCapSocket(conn *websocket.Conn) {
	for {
		if _, _, err := conn.Read(context.Background()); err != nil {
			return
		}
	}
}

// capRefused dials and fails the test unless the upgrade is refused with
// the status and error code, and returns nothing upgraded.
func capRefused(t *testing.T, base, path, token string, status int, code string) {
	t.Helper()
	conn, resp, err := capDial(base, path, token)
	if err == nil {
		_ = conn.CloseNow()
		t.Fatalf("dial %s: upgraded, want %d %s", path, status, code)
	}
	if err := checkCapRefusal(resp, err, status, code); err != nil {
		t.Fatalf("dial %s: %v", path, err)
	}
}

func checkCapRefusal(resp *http.Response, dialErr error, status int, code string) error {
	if resp == nil {
		return fmt.Errorf("no response: %w", dialErr)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != status {
		return fmt.Errorf("status = %d, want %d", resp.StatusCode, status)
	}
	var e schema.Error
	if err := json.NewDecoder(resp.Body).Decode(&e); err != nil {
		return fmt.Errorf("decode error body: %w", err)
	}
	if e.Code != code {
		return fmt.Errorf("code = %q, want %q", e.Code, code)
	}
	return nil
}

// waitSockets waits until the credential's count is want, failing at a
// deadline.
func waitSockets(t *testing.T, srv *Server, credID int64, want int) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for srv.sockets.count(credID) != want {
		select {
		case <-deadline.C:
			t.Fatalf("socket count = %d, want %d", srv.sockets.count(credID), want)
		case <-tick.C:
		}
	}
}

func TestSocketCounter(t *testing.T) {
	tests := []struct {
		name string
		do   func(c *socketCounter) (granted []bool)
		want []bool
		open map[int64]int
	}{
		{
			"refuses at the cap and counts nothing for the refusal",
			func(c *socketCounter) []bool {
				var got []bool
				for i := 0; i <= maxSocketsPerCredential; i++ {
					got = append(got, c.acquire(1))
				}
				return got[maxSocketsPerCredential-1:]
			},
			[]bool{true, false},
			map[int64]int{1: maxSocketsPerCredential},
		},
		{
			"release at the cap lets one more in",
			func(c *socketCounter) []bool {
				for i := 0; i < maxSocketsPerCredential; i++ {
					c.acquire(1)
				}
				c.release(1)
				return []bool{c.acquire(1), c.acquire(1)}
			},
			[]bool{true, false},
			map[int64]int{1: maxSocketsPerCredential},
		},
		{
			"credentials count apart",
			func(c *socketCounter) []bool {
				for i := 0; i < maxSocketsPerCredential; i++ {
					c.acquire(1)
				}
				return []bool{c.acquire(2)}
			},
			[]bool{true},
			map[int64]int{1: maxSocketsPerCredential, 2: 1},
		},
		{
			"a credential at zero is deleted",
			func(c *socketCounter) []bool {
				c.acquire(1)
				c.acquire(2)
				c.release(1)
				c.release(2)
				return nil
			},
			nil,
			map[int64]int{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c socketCounter
			got := tt.do(&c)
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
			if len(c.open) != len(tt.open) {
				t.Fatalf("open = %v, want %v", c.open, tt.open)
			}
			for k, v := range tt.open {
				if c.open[k] != v {
					t.Fatalf("open = %v, want %v", c.open, tt.open)
				}
			}
		})
	}
}

// Many acquires released together on one gate never get past the cap. The
// HTTP-level TestSocketCapConcurrent rarely catches a check-then-take race in
// the counter; this test does, chiefly under -race (#3045).
func TestSocketCounterConcurrentAcquire(t *testing.T) {
	const credentialID int64 = 1
	const attempts = 4 * maxSocketsPerCredential
	var counter socketCounter
	start := make(chan struct{})
	results := make(chan bool, attempts)
	var ready sync.WaitGroup
	ready.Add(attempts)
	for range attempts {
		go func() {
			ready.Done()
			<-start
			results <- counter.acquire(credentialID)
		}()
	}
	ready.Wait()
	close(start)

	// Keep every successful acquisition open until all attempts finish.
	granted := 0
	for range attempts {
		if <-results {
			granted++
		}
	}
	if granted != maxSocketsPerCredential {
		t.Errorf("acquire granted %d of %d attempts, want %d", granted, attempts, maxSocketsPerCredential)
	}
	if got := counter.count(credentialID); got != granted {
		t.Errorf("count after acquire = %d, want %d", got, granted)
	}
	for range granted {
		counter.release(credentialID)
	}
	if got := counter.count(credentialID); got != 0 {
		t.Errorf("count after release = %d, want 0", got)
	}
}

// The cap holds across the six routes together, whichever route the 33rd
// arrives on: the other 32 are a mix of all six.
func TestSocketCapAcrossRoutes(t *testing.T) {
	for _, tt := range socketRoutes {
		t.Run(tt.name, func(t *testing.T) {
			f := newMemberFixture(t)
			base := wsTestServer(t, f.srv)
			credID, tok := f.newCred(t, f.alice.ID)

			conns := make([]*websocket.Conn, 0, maxSocketsPerCredential)
			for i := 0; i < maxSocketsPerCredential; i++ {
				conns = append(conns, capOpen(t, base, socketRoutes[i%len(socketRoutes)].path, tok))
			}
			waitSockets(t, f.srv, credID, maxSocketsPerCredential)

			capRefused(t, base, tt.path, tok, http.StatusTooManyRequests, schema.ErrorCodeTooManySockets)
			if n := f.srv.sockets.count(credID); n != maxSocketsPerCredential {
				t.Fatalf("a refusal changed the count to %d", n)
			}

			// Another credential of the same principal has its own 32.
			_, otherTok := f.newCred(t, f.alice.ID)
			capOpen(t, base, tt.path, otherTok)

			// Closing one lets the next upgrade through.
			if err := conns[0].CloseNow(); err != nil {
				t.Logf("close: %v", err)
			}
			waitSockets(t, f.srv, credID, maxSocketsPerCredential-1)
			capOpen(t, base, tt.path, tok)
			waitSockets(t, f.srv, credID, maxSocketsPerCredential)
			capRefused(t, base, tt.path, tok, http.StatusTooManyRequests, schema.ErrorCodeTooManySockets)
		})
	}
}

// A socket opened with a ticket counts against the credential that asked for
// the ticket.
func TestSocketCapCountsTicketSockets(t *testing.T) {
	f := newTicketFixture(t)
	base := wsTestServer(t, f.srv)
	credID, tok := f.newCred(t, f.alice.ID)
	for i := 0; i < maxSocketsPerCredential; i++ {
		capOpen(t, base, "/v2/ws?channel=alpha&ticket="+f.ticketFor(t, tok), "")
	}
	waitSockets(t, f.srv, credID, maxSocketsPerCredential)
	capRefused(t, base, "/v2/ws?channel=alpha&ticket="+f.ticketFor(t, tok), "", http.StatusTooManyRequests, schema.ErrorCodeTooManySockets)
	capRefused(t, base, "/v1/events/ws?channel=alpha", tok, http.StatusTooManyRequests, schema.ErrorCodeTooManySockets)
}

// Concurrent upgrades across all socket routes share one cap.
func TestSocketCapConcurrent(t *testing.T) {
	f := newMemberFixture(t)
	base := wsTestServer(t, f.srv)
	credID, tok := f.newCred(t, f.alice.ID)
	const tries = 96

	// Bound the burst of SQLite lookups during the handshakes. Start each
	// dial's deadline once it can run.
	inFlight := make(chan struct{}, 24)
	opened := make(chan *websocket.Conn, tries)
	var wg sync.WaitGroup
	for i := 0; i < tries; i++ {
		inFlight <- struct{}{}
		wg.Go(func() {
			defer func() { <-inFlight }()
			path := socketRoutes[i%len(socketRoutes)].path
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			conn, resp, err := capDialContext(ctx, base, path, tok)
			if err == nil {
				go drainCapSocket(conn)
				opened <- conn
				return
			}
			if err := checkCapRefusal(resp, err, http.StatusTooManyRequests, schema.ErrorCodeTooManySockets); err != nil {
				t.Errorf("dial %s: %v", path, err)
			}
		})
	}
	wg.Wait()
	close(opened)
	t.Cleanup(func() {
		for conn := range opened {
			_ = conn.CloseNow()
		}
		waitSockets(t, f.srv, credID, 0)
	})
	if accepted := len(opened); accepted != maxSocketsPerCredential {
		t.Fatalf("accepted %d of %d dials, want %d", accepted, tries, maxSocketsPerCredential)
	}
	waitSockets(t, f.srv, credID, maxSocketsPerCredential)
}

// No count leaks: after every way a counted socket can end, and after an
// upgrade that fails once counted, the count is back where it was.
func TestSocketCountDoesNotLeak(t *testing.T) {
	type env struct {
		f      *memberFixture
		base   string
		credID int64
		token  string
	}
	ends := []struct {
		name string
		// run opens a socket on path, ends it and returns once it is ended
		// from the client's side.
		run func(t *testing.T, e env, path string)
	}{
		{"peer close", func(t *testing.T, e env, path string) {
			conn := capOpen(t, e.base, path, e.token)
			_ = conn.Close(websocket.StatusNormalClosure, "")
		}},
		{"peer drop", func(t *testing.T, e env, path string) {
			conn := capOpen(t, e.base, path, e.token)
			_ = conn.CloseNow()
		}},
		{"removed from the channel", func(t *testing.T, e env, path string) {
			capOpen(t, e.base, path, e.token)
			waitSockets(t, e.f.srv, e.credID, 1)
			if rec := e.f.do(t, "DELETE", fmt.Sprintf("/v1/channels/alpha/members/%d", e.f.alice.ID), e.f.rootTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("remove member = %d %s", rec.Code, rec.Body)
			}
		}},
		{"credential revoked", func(t *testing.T, e env, path string) {
			capOpen(t, e.base, path, e.token)
			waitSockets(t, e.f.srv, e.credID, 1)
			if rec := e.f.do(t, "DELETE", fmt.Sprintf("/v1/credentials/%d", e.credID), e.f.rootTok, ""); rec.Code != http.StatusNoContent {
				t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
			}
		}},
		{"shutdown", func(t *testing.T, e env, path string) {
			capOpen(t, e.base, path, e.token)
			waitSockets(t, e.f.srv, e.credID, 1)
			e.f.srv.hub.Close()
			e.f.srv.voice.closeAll()
			e.f.srv.events.closeAll()
		}},
	}
	for _, route := range socketRoutes {
		for _, end := range ends {
			if end.name == "removed from the channel" && !perChannel(route.path) {
				continue // a removal takes a row out of the occupancy socket and keeps it open
			}
			t.Run(route.name+"/"+end.name, func(t *testing.T) {
				f := newMemberFixture(t)
				f.srv.credRecheckInterval = 10 * time.Millisecond
				credID, tok := f.newCred(t, f.alice.ID)
				e := env{f: f, base: wsTestServer(t, f.srv), token: tok, credID: credID}
				end.run(t, e, route.path)
				waitSockets(t, f.srv, e.credID, 0)
				if n := len(f.srv.sockets.open); n != 0 {
					t.Fatalf("counter map holds %d entries after the socket ended", n)
				}
			})
		}
	}
}

// The refusals that come before the count, and the accept that fails after
// it, leave the count where it was; a 404 for a non-member stays a 404 even
// when the credential is at the cap.
func TestSocketRefusalsDoNotLeakOrCount(t *testing.T) {
	for _, route := range socketRoutes {
		t.Run(route.name, func(t *testing.T) {
			f := newMemberFixture(t)
			base := wsTestServer(t, f.srv)
			credID, tok := f.newCred(t, f.alice.ID)
			carolID, carolTok := f.newCred(t, f.carol.ID)

			// Accept fails (no upgrade headers) once counted.
			req, err := http.NewRequest(http.MethodGet, "http"+base[len("ws"):]+route.path, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusSwitchingProtocols || resp.StatusCode < 400 {
				t.Fatalf("a plain GET got %d, want an accept failure", resp.StatusCode)
			}
			waitSockets(t, f.srv, credID, 0)
			if !perChannel(route.path) {
				return // no channel to refuse; voice_occupancy_test.go has its refusals
			}

			// A non-member is 404 whatever else; the same with a channel
			// that does not exist, and neither is counted.
			path := route.path[:len(route.path)-len("alpha")]
			capRefused(t, base, path+"nosuch", carolTok, http.StatusNotFound, "channel_not_found")
			capRefused(t, base, route.path, carolTok, http.StatusNotFound, "channel_not_found")
			if n := f.srv.sockets.count(carolID); n != 0 {
				t.Fatalf("a refused upgrade left a count of %d", n)
			}

			// At the cap, a non-member still gets the 404 and not a 429.
			for i := 0; i < maxSocketsPerCredential; i++ {
				f.srv.sockets.acquire(carolID)
			}
			capRefused(t, base, route.path, carolTok, http.StatusNotFound, "channel_not_found")
			if n := f.srv.sockets.count(carolID); n != maxSocketsPerCredential {
				t.Fatalf("count = %d after a 404 at the cap", n)
			}
		})
	}
}

// With authentication off there is no credential, so nothing is counted and
// there is no cap.
func TestSocketCapAuthOff(t *testing.T) {
	srv := newTestServer(t)
	createTestChannelAndPrincipal(t, srv)
	base := wsTestServer(t, srv)
	for i := 0; i < maxSocketsPerCredential+8; i++ {
		capOpen(t, base, []string{"/v0/ws?channel=general", "/v1/ws?channel=general", "/v2/ws?channel=general"}[i%3], "")
	}
	if n := len(srv.sockets.open); n != 0 {
		t.Fatalf("counted %d credentials with authentication off", n)
	}
}

// The person stream limits how fast one credential connects (issue #2917):
// a burst of personConnectLimit.burst, then one per refill, refused past it
// with 429 rate_limited and Retry-After, before any upgrade. The bucket is the
// credential's, not the principal's.
func TestPersonStreamConnectRateLimit(t *testing.T) {
	f := newPersonFixture(t)
	base := wsTestServer(t, f.srv)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	f.srv.now = func() time.Time { return time.Unix(0, clock.Load()) }

	// Another sign-in of Alice's, her own like the fixture's.
	secondID, secondTok := f.newCred(t, f.alice.ID)
	markSelfMade(t, f.srv, secondID)

	burst := personConnectLimit.burst
	refill := personConnectLimit.window / time.Duration(burst)
	if burst >= maxSocketsPerCredential {
		t.Fatalf("burst %d is not under the open-socket cap %d: this test would measure the cap", burst, maxSocketsPerCredential)
	}
	for _, tt := range []struct {
		name           string
		token          string
		connects       int
		advance        time.Duration
		wantRetryAfter string
	}{
		{name: "initial burst", token: f.aliceTok, connects: burst},
		{name: "burst exhausted", token: f.aliceTok, connects: 2, wantRetryAfter: "2"},
		{name: "another credential of Alice's", token: secondTok, connects: 1},
		{name: "another principal", token: f.bobTok, connects: 1},
		{name: "one connect refilled", token: f.aliceTok, connects: 1, advance: refill},
		{name: "refilled connect spent", token: f.aliceTok, connects: 1, wantRetryAfter: "2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			clock.Add(int64(tt.advance))
			for i := range tt.connects {
				conn, resp, err := capDial(base, personPath, tt.token)
				if tt.wantRetryAfter == "" {
					if err != nil {
						status := 0
						if resp != nil {
							status = resp.StatusCode
							_ = resp.Body.Close()
						}
						t.Fatalf("connect %d = %v (status %d), want an upgrade", i+1, err, status)
					}
					// Closed at once: the limit is on connects, not on
					// sockets held open.
					_ = conn.CloseNow()
					continue
				}
				if err == nil {
					_ = conn.CloseNow()
					t.Fatalf("connect %d upgraded, want 429", i+1)
				}
				if resp != nil {
					if got := resp.Header.Get("Retry-After"); got != tt.wantRetryAfter {
						t.Errorf("Retry-After = %q, want %q", got, tt.wantRetryAfter)
					}
				}
				if err := checkCapRefusal(resp, err, http.StatusTooManyRequests, schema.ErrorCodeRateLimited); err != nil {
					t.Fatalf("connect %d: %v", i+1, err)
				}
			}
		})
	}
}

// markSelfMade records a credential as its principal's own sign-in, as
// newPersonFixture does for the fixture's.
func markSelfMade(t *testing.T, srv *Server, credID int64) {
	t.Helper()
	path, ok := testDBPaths.Load(srv)
	if !ok {
		t.Fatal("no database path for the test server")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec("UPDATE credentials SET self_made = 1 WHERE id = ?", credID); err != nil {
		t.Fatal(err)
	}
}
