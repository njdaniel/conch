package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// stopTailAtFirstRetry stops a tail as Ctrl+C would when it first waits to
// reconnect, for tests whose fake server ends the stream after what it sends.
func stopTailAtFirstRetry(t *testing.T) {
	t.Helper()
	old := tailWait
	tailWait = func(context.Context, time.Duration) error { return context.Canceled }
	t.Cleanup(func() { tailWait = old })
}

// tailGuard bounds every wait of these tests; it is never waited out by one
// that passes.
const tailGuard = 20 * time.Second

// watched is a buffer a test can wait on for text written by the tail.
type watched struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	wrote chan struct{}
}

func newWatched() *watched { return &watched{wrote: make(chan struct{}, 1)} }

func (w *watched) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	w.mu.Unlock()
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return n, err
}

func (w *watched) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *watched) waitFor(t *testing.T, want string) {
	t.Helper()
	guard := time.After(tailGuard)
	for !strings.Contains(w.String(), want) {
		select {
		case <-w.wrote:
		case <-guard:
			t.Fatalf("no %q in %q", want, w.String())
		}
	}
}

func receiveWithin[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(tailGuard):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// tailWorld is a real conchd on a fixed address that a test can stop and
// start again, with one channel, its operator and one member who tails it.
type tailWorld struct {
	t               *testing.T
	st              *store.Store
	addr, url       string
	stopServer      func()
	channel         store.Channel
	root, ann       store.Principal
	rootTok, annTok string
	annCredentialID int64
}

func newTailWorld(t *testing.T) *tailWorld {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	w := &tailWorld{t: t, st: st, addr: "127.0.0.1:0"}
	boot, err := st.BootstrapOperatorWith(ctx, "root", store.BootstrapOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w.root, w.rootTok = boot.Principal, boot.Token
	if w.channel, err = st.CreateChannel(ctx, "ops"); err != nil {
		t.Fatal(err)
	}
	if w.ann, err = st.CreatePrincipal(ctx, store.PrincipalHuman, "ann"); err != nil {
		t.Fatal(err)
	}
	cred, token, err := st.CreateCredential(ctx, "system", w.ann.ID, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.annCredentialID, w.annTok = cred.ID, token
	for _, p := range []store.Principal{w.root, w.ann} {
		if _, err := st.AddChannelMember(ctx, "system", w.channel.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	w.start()
	t.Cleanup(func() { w.stopServer() })
	return w
}

func (w *tailWorld) start() {
	w.t.Helper()
	srv := server.New(server.Config{AuthMode: server.AuthRequired, DataDir: w.t.TempDir(), Listen: w.addr, Version: "test"}, w.st)
	if err := srv.Listen(); err != nil {
		w.t.Fatal(err)
	}
	w.addr, w.url = srv.Addr(), "http://"+srv.Addr()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ctx) }()
	var once sync.Once
	w.stopServer = func() {
		once.Do(func() {
			cancel()
			if err := <-served; err != nil {
				w.t.Errorf("Serve: %v", err)
			}
			// A kept-alive connection to this server must not carry the
			// first request to the one started after it.
			http.DefaultTransport.(*http.Transport).CloseIdleConnections()
		})
	}
}

func (w *tailWorld) operator() *Client {
	w.t.Helper()
	c, err := NewClient(w.url, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return c.WithToken(w.rootTok)
}

// post sends body to the running server; stored writes it while it is down.
func (w *tailWorld) post(body string) {
	w.t.Helper()
	if _, err := w.operator().PostMessageV2(context.Background(), "ops", 0, body, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *tailWorld) stored(body string) {
	w.t.Helper()
	if _, err := w.st.InsertMessage(context.Background(), w.channel.ID, w.root.ID, body); err != nil {
		w.t.Fatal(err)
	}
}

// runningTail is `conch tail ops` as ann, with its waits held for the test.
type runningTail struct {
	stdout, stderr *watched
	opened         chan struct{}
	waits          chan time.Duration
	release        chan struct{}
	done           chan error
	interrupt      context.CancelFunc
}

func startRunningTail(t *testing.T, url, token string) *runningTail {
	t.Helper()
	isolateConfig(t)
	t.Setenv("CONCH_TOKEN", token)
	ctx, cancel := context.WithCancel(context.Background())
	rt := &runningTail{
		stdout: newWatched(), stderr: newWatched(),
		opened: make(chan struct{}, 8), waits: make(chan time.Duration),
		release: make(chan struct{}), done: make(chan error, 1), interrupt: cancel,
	}
	oldWait, oldOpened := tailWait, tailOpened
	tailOpened = func() { rt.opened <- struct{}{} }
	tailWait = func(ctx context.Context, d time.Duration) error {
		select {
		case rt.waits <- d:
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-rt.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		rt.done <- runTail(ctx, []string{"--server", url, "ops"}, rt.stdout, rt.stderr)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
		tailWait, tailOpened = oldWait, oldOpened
	})
	return rt
}

// bodies are the message bodies of the lines on stdout, in order.
func (rt *runningTail) bodies(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(rt.stdout.String(), "\n"), "\n") {
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 {
			t.Fatalf("not a message line: %q", line)
		}
		out = append(out, fields[2])
	}
	return out
}

// stop interrupts the tail, which must exit 0.
func (rt *runningTail) stop(t *testing.T) {
	t.Helper()
	rt.interrupt()
	if err := receiveWithin(t, rt.done, "the tail to stop"); err != nil {
		t.Fatalf("interrupted tail: %v", err)
	}
}

func TestTailResumesAfterAServerRestart(t *testing.T) {
	many := make([]string, 250) // more than two replay pages
	for i := range many {
		many[i] = fmt.Sprintf("missed %d", i)
	}
	tests := []struct {
		name   string
		before []string // posted while the first connection is open
		while  []string // written while the server is down
	}{
		{name: "between two messages", before: []string{"one"}, while: []string{"two"}},
		{name: "before the first message", while: []string{"two"}},
		{name: "more missed than a page", before: []string{"one"}, while: many},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newTailWorld(t)
			w.stored("older than the tail")
			rt := startRunningTail(t, w.url, w.annTok)
			receiveWithin(t, rt.opened, "the first connection")
			for _, body := range tt.before {
				w.post(body)
				rt.stdout.waitFor(t, " "+body+"\n")
			}
			w.stopServer()
			if d := receiveWithin(t, rt.waits, "the first wait"); d != MinResubscribeDelay {
				t.Errorf("first wait = %v", d)
			}
			// One attempt while the server is still down.
			rt.release <- struct{}{}
			if d := receiveWithin(t, rt.waits, "the second wait"); d != 2*MinResubscribeDelay {
				t.Errorf("second wait = %v", d)
			}
			for _, body := range tt.while {
				w.stored(body)
			}
			w.start()
			rt.release <- struct{}{}
			receiveWithin(t, rt.opened, "the second connection")
			w.post("live again")
			rt.stdout.waitFor(t, " live again\n")
			rt.stop(t)

			want := slices.Concat(tt.before, tt.while, []string{"live again"})
			if got := rt.bodies(t); !slices.Equal(got, want) {
				t.Errorf("printed %q, want %q", got, want)
			}
			const notes = "conch: server shutting down; reconnecting\nconch: reconnected\n"
			if got := rt.stderr.String(); got != notes {
				t.Errorf("stderr = %q, want %q", got, notes)
			}
		})
	}
}

// A sign-in or a membership that ends while the tail runs ends it with the one
// line its error is, and nothing about reconnecting.
func TestTailStopsWhenItMayNoLongerRead(t *testing.T) {
	ctx := context.Background()
	revoke := func(w *tailWorld) error { return w.operator().RevokeCredential(ctx, w.annCredentialID) }
	remove := func(w *tailWorld) error { return w.operator().RemoveChannelMember(ctx, "ops", w.ann.ID) }
	tests := []struct {
		name        string
		end         func(*tailWorld) error
		whileAway   bool // the server is down when it happens
		wantErr     string
		wantSignOut bool
	}{
		{name: "credential revoked", end: revoke, wantErr: "not logged in to ", wantSignOut: true},
		{name: "member removed", end: remove, wantErr: "server error channel_not_found"},
		{name: "credential revoked while away", end: revoke, whileAway: true, wantErr: "not logged in to ", wantSignOut: true},
		{name: "member removed while away", end: remove, whileAway: true, wantErr: "server error channel_not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newTailWorld(t)
			rt := startRunningTail(t, w.url, w.annTok)
			receiveWithin(t, rt.opened, "the first connection")
			wantStderr := ""
			if tt.whileAway {
				w.stopServer()
				receiveWithin(t, rt.waits, "the wait")
				w.start()
				wantStderr = "conch: server shutting down; reconnecting\n"
			}
			if err := tt.end(w); err != nil {
				t.Fatal(err)
			}
			if !tt.whileAway {
				receiveWithin(t, rt.waits, "the wait")
			}
			rt.release <- struct{}{}
			err := receiveWithin(t, rt.done, "the tail to end")
			if err == nil || !strings.Contains(err.Error(), "tail of ops stopped: ") || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if errors.Is(err, ErrUnauthenticated) != tt.wantSignOut {
				t.Errorf("errors.Is(ErrUnauthenticated) = %v", !tt.wantSignOut)
			}
			if strings.Contains(err.Error(), "\n") || strings.Contains(err.Error(), w.annTok) {
				t.Errorf("error is not one line without the token: %q", err)
			}
			if got := rt.stderr.String(); got != wantStderr {
				t.Errorf("stderr = %q, want %q", got, wantStderr)
			}
		})
	}
}

// A reconnect stays with the channel the tail started on: when the name has
// gone elsewhere while it was away, it stops and prints nothing of the other.
func TestTailStopsWhenTheChannelWasRenamed(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		history bool // the channel had a message when the tail started
		reuse   bool // another channel takes the old name
		wantErr string
	}{
		{name: "renamed", history: true, wantErr: "the channel is gone or was renamed"},
		{name: "name reused", history: true, reuse: true, wantErr: "the name now belongs to another channel"},
		{name: "name reused, nothing said before", reuse: true, wantErr: "the name now belongs to another channel"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newTailWorld(t)
			if tt.history {
				w.stored("older than the tail")
			}
			rt := startRunningTail(t, w.url, w.annTok)
			receiveWithin(t, rt.opened, "the first connection")
			w.stopServer()
			receiveWithin(t, rt.waits, "the wait")
			if _, err := w.st.RenameChannel(ctx, "system", w.channel.ID, "ops", "old-ops", time.Now()); err != nil {
				t.Fatal(err)
			}
			if tt.reuse {
				other, err := w.st.CreateChannel(ctx, "ops")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := w.st.AddChannelMember(ctx, "system", other.ID, w.ann.ID, 0); err != nil {
					t.Fatal(err)
				}
				if _, err := w.st.InsertMessage(ctx, other.ID, w.ann.ID, "another channel"); err != nil {
					t.Fatal(err)
				}
			}
			w.start()
			rt.release <- struct{}{}
			err := receiveWithin(t, rt.done, "the tail to end")
			if err == nil || !strings.HasPrefix(err.Error(), "tail of ops stopped: "+tt.wantErr) || strings.Contains(err.Error(), "\n") {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if got := rt.stdout.String(); got != "" {
				t.Errorf("stdout = %q, want nothing", got)
			}
		})
	}
}

// A server that predates channel_id ignores it, and the tail goes on as it
// would have without.
func TestTailReconnectsToAServerThatIgnoresTheChannelID(t *testing.T) {
	isolateConfig(t)
	var mu sync.Mutex
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/channels" {
			_ = json.NewEncoder(w).Encode(schema.ListChannelsResponse{Channels: []schema.ChannelV0{{ID: 7, Name: "general"}}})
			return
		}
		if r.URL.Path != "/v2/ws" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		queries = append(queries, r.URL.Query())
		n := len(queries)
		mu.Unlock()
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = wsjson.Write(r.Context(), conn, schema.MessageV2{Schema: schema.MessageSchemaV2, ID: int64(n), Body: fmt.Sprintf("m%d", n)})
		_ = conn.Close(websocket.StatusGoingAway, "bye")
	}))
	t.Cleanup(srv.Close)
	waits := 0
	old := tailWait
	tailWait = func(context.Context, time.Duration) error {
		if waits++; waits > 1 {
			return context.Canceled
		}
		return nil
	}
	t.Cleanup(func() { tailWait = old })

	stdout, _, err := runCLI(t, "", "tail", "--server", srv.URL, "general")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(stdout, "\n") != 2 || !strings.Contains(stdout, " m1\n") || !strings.Contains(stdout, " m2\n") {
		t.Errorf("stdout = %q", stdout)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 2 || queries[0].Has(schema.ChannelIDParam) || queries[1].Get(schema.ChannelIDParam) != "7" {
		t.Errorf("socket queries = %v", queries)
	}
}

// droppingFake serves a message socket that closes as soon as it opens, and
// after that answers every attempt with again.
func droppingFake(t *testing.T, again http.HandlerFunc, first ...int64) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	sockets := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/ws" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		sockets++
		n := sockets
		mu.Unlock()
		if n > 1 {
			again(w, r)
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for _, id := range first {
			_ = wsjson.Write(r.Context(), conn, schema.MessageV2{Schema: schema.MessageSchemaV2, ID: id, Body: "x"})
		}
		_ = conn.Close(websocket.StatusInternalError, "gone")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestTailGivesUp(t *testing.T) {
	tests := []struct {
		name        string
		again       http.HandlerFunc
		dialTimeout time.Duration
	}{
		{name: "a proxy says the server is away", again: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}},
		{name: "a proxy's own not found", again: http.NotFound},
		{name: "asked to slow down", again: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"rate_limited","message":"slow down"}`))
		}},
		{name: "the server never answers", dialTimeout: 10 * time.Millisecond,
			again: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateConfig(t)
			fake := droppingFake(t, tt.again)
			var waits []time.Duration
			oldWait, oldTimeout := tailWait, tailDialTimeout
			tailWait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			if tt.dialTimeout > 0 {
				tailDialTimeout = tt.dialTimeout
			}
			t.Cleanup(func() { tailWait, tailDialTimeout = oldWait, oldTimeout })

			stdout, stderr, err := runCLI(t, "", "tail", "--server", fake.URL, "general")
			want := "tail of general stopped: gave up after 25 attempts to reconnect"
			if err == nil || err.Error() != want {
				t.Fatalf("err = %v, want %q", err, want)
			}
			if stdout != "" || stderr != "conch: connection lost; reconnecting\n" {
				t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
			}
			head := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}
			if len(waits) != tailMaxAttempts || !slices.Equal(waits[:5], head) {
				t.Fatalf("waits = %v", waits)
			}
			for _, d := range waits[5:] {
				if d != MaxResubscribeDelay {
					t.Fatalf("waits = %v", waits)
				}
			}
		})
	}
}
