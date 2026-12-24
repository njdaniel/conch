package cellhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The colliding-id world (issue #3281, reused by #3282 and #3289): cells
// alpha and bravo, each seeded the same way, so every id collides. Principal
// 1 is Ann in alpha and Ben in bravo; channel 1 is general in both; message
// 1 and approval 1 exist in both, and file 1 once a test uploads it. Each id
// means something different in each cell, so a lookup that crossed cells
// would be seen.

// seed is what one cell of the world holds.
type seed struct {
	slug    string
	person  string // principal 1, the cell's operator
	message string // message 1's body
	file    string // file 1's bytes, once uploaded
}

var worldSeeds = []seed{
	{slug: "alpha", person: "ann", message: "alpha's first message", file: "alpha's file"},
	{slug: "bravo", person: "ben", message: "bravo's first message", file: "bravo's file"},
}

// seededCell is one cell's directory and its principal 1's bearer token.
type seededCell struct {
	seed
	dir   string
	token string
}

// templateDB is a migrated, empty conch.db that each test cell starts from,
// so that a test pays for the migrations once (TestMain), not per cell.
var templateDB string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	dir, err := os.MkdirTemp("", "cellhost-template-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	templateDB = filepath.Join(dir, "conch.db")
	st, err := store.Open(context.Background(), templateDB)
	if err != nil {
		panic(err)
	}
	// Close checkpoints the write-ahead log, so the one file is the whole
	// database.
	if err := st.Close(); err != nil {
		panic(err)
	}
	return m.Run()
}

// placeTemplate puts a copy of the empty migrated database in dir.
func placeTemplate(t *testing.T, dir string) {
	t.Helper()
	b, err := os.ReadFile(templateDB) // #nosec G304 -- the test's own template
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "conch.db"), b, 0o600); err != nil { // #nosec G703 -- a test temp directory
		t.Fatal(err)
	}
}

// newCellDir makes a data directory for a cell, holding an empty migrated
// database.
func newCellDir(t *testing.T, slug string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), slug)
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	placeTemplate(t, dir)
	return dir
}

// seedCell makes a cell directory holding s's principal 1, general (channel
// 1), message 1 and approval 1, and fails unless each got id 1.
func seedCell(t *testing.T, s seed) seededCell {
	t.Helper()
	dir := newCellDir(t, s.slug)
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "conch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}()
	p, _, tok, err := st.BootstrapOperator(ctx, s.person)
	if err != nil {
		t.Fatalf("BootstrapOperator %s: %v", s.person, err)
	}
	ch, err := st.CreateChannel(ctx, "general")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
		t.Fatal(err)
	}
	msg, err := st.InsertMessage(ctx, ch.ID, p.ID, s.message)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateApproval(ctx, store.ApprovalParams{
		RequesterID: p.ID, ChannelID: ch.ID, Title: s.slug + " deploy", Body: "now",
		Options: []schema.Option{
			{ID: "approve", Label: "Approve", Kind: schema.OptionKindApprove},
			{ID: "reject", Label: "Reject", Kind: schema.OptionKindReject},
		},
		Deadline: time.Now().Add(time.Hour), Quorum: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	for what, id := range map[string]int64{"principal": p.ID, "channel": ch.ID, "message": msg.ID, "approval": a.ID} {
		if id != 1 {
			t.Fatalf("%s: %s id is %d; the world needs colliding ids of 1", s.slug, what, id)
		}
	}
	return seededCell{seed: s, dir: dir, token: tok}
}

// newWorld seeds alpha and bravo.
func newWorld(t *testing.T) []seededCell {
	t.Helper()
	var w []seededCell
	for _, s := range worldSeeds {
		w = append(w, seedCell(t, s))
	}
	return w
}

// cellConfig is the server settings every test cell gets.
func cellConfig() server.Config {
	return server.Config{AuthMode: server.AuthRequired, Version: "cellhost-test", MaxUploadBytes: 1 << 20}
}

// idOf is the opaque id a test gives the cell of slug: it never contains the
// slug (New refuses one that does, issue #3287), and is stable for it.
func idOf(slug string) CellID {
	sum := sha256.Sum256([]byte(slug))
	return CellID("c-" + hex.EncodeToString(sum[:4]))
}

// specOf is the spec of a cell in dir.
func specOf(slug, dir string) CellSpec {
	return CellSpec{ID: idOf(slug), Slug: slug, Dir: dir, Config: cellConfig()}
}

// logBuffer collects a host's log lines.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

// lines returns the lines that contain every one of subs.
func (b *logBuffer) lines(subs ...string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []string
	for _, l := range strings.Split(b.buf.String(), "\n") {
		ok := l != ""
		for _, s := range subs {
			ok = ok && strings.Contains(l, s)
		}
		if ok {
			out = append(out, l)
		}
	}
	return out
}

// testHost is a running Host under test, served on a loopback listener.
type testHost struct {
	*Host
	url  string
	logs *logBuffer
	stop func()
}

// newHost builds a host over specs, with its log captured and k as its
// kill points, without running it.
func newHost(t *testing.T, specs []CellSpec, opts Options, k hooks) (*Host, *logBuffer) {
	t.Helper()
	h, err := New(specs, opts)
	if err != nil {
		t.Fatal(err)
	}
	logs := &logBuffer{}
	h.log = slog.New(slog.NewTextHandler(logs, nil))
	h.hooks = k
	return h, logs
}

// runHost runs a host over specs until the test ends and waits until every
// cell has settled (loaded or quarantined). stop ends it early, and fails
// the test unless Run returns nil with every cell stopped.
func runHost(t *testing.T, specs []CellSpec, opts Options) *testHost {
	t.Helper()
	return runHostWith(t, specs, opts, hooks{}, nil)
}

// runHostWith is runHost, with built (when not nil) given the host before
// it runs.
func runHostWith(t *testing.T, specs []CellSpec, opts Options, k hooks, built func(*Host)) *testHost {
	t.Helper()
	h, logs := newHost(t, specs, opts, k)
	if built != nil {
		built(h)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	srv := httptest.NewServer(h.Handler())
	var once sync.Once
	stop := func() {
		once.Do(func() {
			srv.Close()
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("Run: %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Error("Run did not return after its context ended")
				return
			}
			for _, s := range h.Status() {
				if s.State != StateStopped {
					t.Errorf("after Run: cell %s is %s, want stopped", s.ID, s.State)
				}
			}
		})
	}
	t.Cleanup(stop)
	waitFor(t, "every cell settles", func() bool { return settledAfterRun(h.Status()) })
	return &testHost{Host: h, url: srv.URL, logs: logs, stop: stop}
}

// settledAfterRun reports whether one snapshot of the cells shows Run's
// first opens all settled: none loading or stopping, and not all still
// stopped as before Run. One snapshot, because two could straddle Run's
// marking every cell loading.
func settledAfterRun(statuses []Status) bool {
	stopped := 0
	for _, s := range statuses {
		switch s.State {
		case StateLoading, StateStopping:
			return false
		case StateStopped:
			stopped++
		}
	}
	return stopped < len(statuses)
}

// allIn reports whether every cell of h is in state.
func allIn(h *Host, state State) bool {
	for _, s := range h.Status() {
		if s.State != state {
			return false
		}
	}
	return true
}

// waitFor polls cond until it holds, failing the test after 20 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// state is one cell's current state.
func (h *testHost) state(t *testing.T, id CellID) Status {
	t.Helper()
	s, ok := h.CellStatus(id)
	if !ok {
		t.Fatalf("no cell %s", id)
	}
	return s
}

// response is what a client saw.
type response struct {
	status int
	header http.Header
	body   string
}

// call sends one request through the host's listener.
func (h *testHost) call(t *testing.T, method, path, token string, body io.Reader) response {
	t.Helper()
	req, err := http.NewRequest(method, h.url+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response{status: resp.StatusCode, header: resp.Header, body: string(b)}
}
