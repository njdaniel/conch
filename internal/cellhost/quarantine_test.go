package cellhost

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
)

// breakage is one way a cell's open fails, and how an operator fixes it.
type breakage struct {
	name string
	// spec makes the failing cell's spec; the healthy seed s gives it a
	// world to damage.
	spec func(t *testing.T) (CellSpec, func(t *testing.T))
	// wantErr is in the quarantine's log line.
	wantErr string
	skip    func() string
}

// breakages are the table of quarantine causes (issue #3281's required
// tests): a corrupt conch.db, a migration that fails, a side table that
// refers to approvals with no gate (spike report §5 item 2), a missing
// directory, one the host may not read, and a path that is not a directory.
func breakages() []breakage {
	seeded := func(t *testing.T, slug string, damage func(t *testing.T, dir string), fix func(t *testing.T, dir string)) (CellSpec, func(t *testing.T)) {
		c := seedCell(t, seed{slug: slug, person: "owner", message: slug + " message"})
		damage(t, c.dir)
		return specOf(slug, c.dir), func(t *testing.T) { fix(t, c.dir) }
	}
	return []breakage{
		{name: "corrupt", wantErr: "not a database", spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			return seeded(t, "corrupt", func(t *testing.T, dir string) {
				for _, suffix := range []string{"-wal", "-shm"} {
					_ = os.Remove(filepath.Join(dir, "conch.db"+suffix))
				}
				junk := bytes.Repeat([]byte("this is not a sqlite database. "), 512)
				if err := os.WriteFile(filepath.Join(dir, "conch.db"), junk, 0o600); err != nil {
					t.Fatal(err)
				}
			}, func(t *testing.T, dir string) {
				// The operator restores the database: here, an empty one.
				placeTemplate(t, dir)
			})
		}},
		{name: "migration", wantErr: "apply migration 1", spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			var version int
			return seeded(t, "migration", func(t *testing.T, dir string) {
				// Back at version 0, migration 1 runs again over tables it
				// already made, and fails.
				version = schemaVersion(t, dir)
				execSQL(t, dir, "PRAGMA user_version = 0")
			}, func(t *testing.T, dir string) {
				execSQL(t, dir, "PRAGMA user_version = "+strconv.Itoa(version))
			})
		}},
		{name: "gate", wantErr: "refer to approvals", spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			return seeded(t, "gate", func(t *testing.T, dir string) {
				execSQL(t, dir, "CREATE TABLE cell_side_links (id INTEGER PRIMARY KEY, approval_id INTEGER REFERENCES approvals (id))")
			}, func(t *testing.T, dir string) {
				execSQL(t, dir, "DROP TABLE cell_side_links")
			})
		}},
		{name: "missing", wantErr: "no such file or directory", spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			dir := filepath.Join(t.TempDir(), "missing")
			return specOf("missing", dir), func(t *testing.T) {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				placeTemplate(t, dir)
			}
		}},
		{name: "denied", wantErr: "permission denied", skip: skipAsRoot, spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			return seeded(t, "denied", func(t *testing.T, dir string) {
				if err := os.Chmod(dir, 0); err != nil {
					t.Fatal(err)
				}
				// TempDir's cleanup must be able to remove it.
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) // #nosec G302 -- a directory needs its search bit
			}, func(t *testing.T, dir string) {
				if err := os.Chmod(dir, 0o700); err != nil { // #nosec G302 -- a directory needs its search bit
					t.Fatal(err)
				}
			})
		}},
		{name: "notdir", wantErr: "is not a directory", spec: func(t *testing.T) (CellSpec, func(t *testing.T)) {
			path := filepath.Join(t.TempDir(), "notdir")
			if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return specOf("notdir", path), func(t *testing.T) {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
				placeTemplate(t, path)
			}
		}},
	}
}

func skipAsRoot() string {
	if os.Geteuid() == 0 {
		return "root ignores directory permissions"
	}
	return ""
}

func (h *testHost) checkStartupQuarantineLog(t *testing.T, id CellID, details ...string) {
	t.Helper()
	// runHost waits for the cell states to settle. The startup opens
	// release their slots after logging, so wait for them before counting.
	waitFor(t, "startup opens to finish", func() bool { return len(h.openSlots) == 0 })
	lines := h.logs.lines("cell quarantined", "cell="+string(id)+" ")
	if len(lines) != 1 {
		t.Fatalf("quarantine log lines for %s = %q, want exactly one", id, lines)
	}
	for _, detail := range details {
		if !strings.Contains(lines[0], detail) {
			t.Errorf("log line %q: want %q", lines[0], detail)
		}
	}
}

// TestQuarantineAtStartup: one host, one healthy cell and one cell per
// breakage. The healthy cell serves; each broken cell is quarantined with
// its reason in exactly one log line; Start without a fix leaves it
// quarantined; once it is fixed on disk, Start brings it up, and its peers
// are never restarted.
func TestQuarantineAtStartup(t *testing.T) {
	healthy := seedCell(t, worldSeeds[0])
	specs := []CellSpec{specOf(healthy.slug, healthy.dir)}
	var cases []breakage
	fixes := map[CellID]func(t *testing.T){}
	for _, b := range breakages() {
		if b.skip != nil {
			if why := b.skip(); why != "" {
				t.Logf("%s: skipped: %s", b.name, why)
				continue
			}
		}
		spec, fix := b.spec(t)
		specs = append(specs, spec)
		fixes[spec.ID] = fix
		cases = append(cases, b)
	}
	h := runHost(t, specs, Options{OpenConcurrency: 3})

	if got := h.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusOK {
		t.Fatalf("the healthy cell's /healthz = %d %s, want 200", got.status, got.body)
	}
	healthySince := h.state(t, specs[0].ID).Since

	for i, b := range cases {
		spec := specs[i+1]
		t.Run(b.name, func(t *testing.T) {
			s := h.state(t, spec.ID)
			if s.State != StateQuarantined || s.Reason != ReasonStoreOpen {
				t.Fatalf("status = %s (%s), want quarantined (%s)", s.State, s.Reason, ReasonStoreOpen)
			}
			h.checkStartupQuarantineLog(t, spec.ID, "reason="+string(ReasonStoreOpen), b.wantErr)
			if got := h.call(t, "GET", "/c/"+spec.Slug+"/healthz", "", nil); got.status != http.StatusNotFound {
				t.Errorf("a quarantined cell's /healthz = %d, want the host's 404", got.status)
			}

			// No way around the open: Start reruns it, and it fails again.
			if err := h.Start(context.Background(), spec.ID); err == nil {
				t.Fatal("Start on a cell still broken succeeded")
			}
			if s := h.state(t, spec.ID); s.State != StateQuarantined {
				t.Fatalf("after a failed Start: %s, want quarantined", s.State)
			}

			fixes[spec.ID](t)
			if err := h.Start(context.Background(), spec.ID); err != nil {
				t.Fatalf("Start after the fix: %v", err)
			}
			if s := h.state(t, spec.ID); s.State != StateActive || s.Reason != "" {
				t.Fatalf("after the fix: %s (%q), want active", s.State, s.Reason)
			}
			if got := h.call(t, "GET", "/c/"+spec.Slug+"/healthz", "", nil); got.status != http.StatusOK {
				t.Errorf("the fixed cell's /healthz = %d %s, want 200", got.status, got.body)
			}
		})
	}
	if s := h.state(t, specs[0].ID); s.State != StateActive || !s.Since.Equal(healthySince) {
		t.Errorf("the healthy cell is %s since %v, want active since %v: a peer's Start touched it", s.State, s.Since, healthySince)
	}
}

// TestNoQuarantineOverride: the only way out of quarantine is Start, which
// runs the whole open. The host has no option, spec field or method that
// could skip a step; this pins the API, so adding one fails here first.
func TestNoQuarantineOverride(t *testing.T) {
	fields := func(v any) []string {
		var out []string
		ty := reflect.TypeOf(v)
		for i := 0; i < ty.NumField(); i++ {
			out = append(out, ty.Field(i).Name)
		}
		sort.Strings(out)
		return out
	}
	var methods []string
	ty := reflect.TypeOf(&Host{})
	for i := 0; i < ty.NumMethod(); i++ {
		methods = append(methods, ty.Method(i).Name)
	}
	sort.Strings(methods)
	tests := []struct {
		what      string
		got, want []string
	}{
		{"Options fields", fields(Options{}), []string{"Admission", "FairShareDisabled", "Now", "OpenConcurrency", "StopTimeout"}},
		{"CellSpec fields", fields(CellSpec{}), []string{"Config", "Dir", "ID", "LegacyRooms", "Slug"}},
		{"Host methods", methods, []string{"Active", "CellStatus", "Handler", "MetricsHandler", "Run", "Settled", "Start", "Status", "Stop"}},
	}
	for _, tt := range tests {
		if !reflect.DeepEqual(tt.got, tt.want) {
			t.Errorf("%s = %v, want %v; a new one must not bring a cell up without a passing open, and this list changes with the design (10-p2-cells.md §10.2.2)", tt.what, tt.got, tt.want)
		}
	}
}

// TestRefusalsAreIdentical: an unknown slug and a cell that is loading,
// quarantined, stopping or stopped get the same answer, byte for byte, as do
// the malformed and outside paths, so the host is no existence or health
// oracle (§10.2.5).
func TestRefusalsAreIdentical(t *testing.T) {
	cells := map[string]seededCell{}
	for _, s := range []seed{
		{slug: "alpha", person: "ann", message: "a"},
		{slug: "quar", person: "quinn", message: "q"},
		{slug: "stopped", person: "sam", message: "s"},
		{slug: "stopping", person: "stu", message: "s"},
		{slug: "loading", person: "lou", message: "l"},
	} {
		cells[s.slug] = seedCell(t, s)
	}
	execSQL(t, cells["quar"].dir, "CREATE TABLE cell_side_links (id INTEGER PRIMARY KEY, approval_id INTEGER REFERENCES approvals (id))")
	var specs []CellSpec
	for _, slug := range []string{"alpha", "quar", "stopped", "stopping", "loading"} {
		specs = append(specs, specOf(slug, cells[slug].dir))
	}
	release := make(chan struct{})
	k := hooks{at: func(p point, id CellID, _ *store.Store) error {
		if p == pointStoreOpened && id == idOf("loading") {
			<-release
		}
		return nil
	}}
	h, _ := newHost(t, specs, Options{OpenConcurrency: 8, StopTimeout: time.Minute}, k)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(func() {
		srv.Close()
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	t.Cleanup(func() { close(release) })
	th := &testHost{Host: h, url: srv.URL}
	waitFor(t, "alpha, quar and stopping settle", func() bool {
		return th.state(t, idOf("alpha")).State == StateActive && th.state(t, idOf("quar")).State == StateQuarantined &&
			th.state(t, idOf("stopping")).State == StateActive && th.state(t, idOf("stopped")).State == StateActive
	})
	if err := h.Stop(context.Background(), idOf("stopped")); err != nil {
		t.Fatal(err)
	}
	// stopping: an upload whose body never ends holds a request in flight,
	// so the cell stays stopping (decision Q17) for as long as the test.
	body, bodyW := io.Pipe()
	uploadDone := make(chan struct{})
	go func() {
		defer close(uploadDone)
		req, _ := http.NewRequest("POST", srv.URL+"/c/stopping/v2/channels/general/files?filename=a.txt", body)
		req.Header.Set("Authorization", "Bearer "+cells["stopping"].token)
		req.Header.Set("Content-Type", "text/plain")
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	if _, err := bodyW.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	stopping := h.byID[idOf("stopping")]
	waitFor(t, "the upload is in flight", func() bool {
		stopping.mu.Lock()
		defer stopping.mu.Unlock()
		return stopping.inflight > 0
	})
	stopDone := make(chan error, 1)
	go func() { stopDone <- h.Stop(context.Background(), idOf("stopping")) }()
	waitFor(t, "stopping is stopping", func() bool { return th.state(t, idOf("stopping")).State == StateStopping })
	t.Cleanup(func() {
		_ = bodyW.CloseWithError(errors.New("test over"))
		<-uploadDone
		if err := <-stopDone; err != nil {
			t.Errorf("Stop: %v", err)
		}
	})
	for slug, want := range map[string]State{"quar": StateQuarantined, "stopped": StateStopped, "stopping": StateStopping, "loading": StateLoading} {
		if got := th.state(t, idOf(slug)).State; got != want {
			t.Fatalf("%s is %s, want %s", slug, got, want)
		}
	}

	// The active cell's own Permissions-Policy is the one the refusal
	// copies from internal/server.
	if got := th.call(t, "GET", "/c/alpha/healthz", "", nil); got.status != http.StatusOK || got.header.Get("Permissions-Policy") != denyPermissionsPolicy {
		t.Fatalf("alpha /healthz = %d with Permissions-Policy %q, want 200 with %q", got.status, got.header.Get("Permissions-Policy"), denyPermissionsPolicy)
	}

	type probe struct {
		method, path, token string
		hdr                 map[string]string
		body                string
	}
	ws := map[string]string{"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==", "Sec-WebSocket-Version": "13"}
	preflight := map[string]string{"Origin": "https://elsewhere.example", "Access-Control-Request-Method": "POST", "Access-Control-Request-Headers": "authorization"}
	probes := []probe{
		{method: "GET", path: "/c/zulu/healthz"},
		{method: "GET", path: "/c/zulu/v1/channels", token: cells["alpha"].token},
		{method: "GET", path: "/c/quar/healthz"},
		{method: "GET", path: "/c/quar/v1/channels", token: cells["quar"].token},
		{method: "GET", path: "/c/stopped/healthz"},
		{method: "POST", path: "/c/stopped/v1/channels/general/messages", token: cells["stopped"].token},
		{method: "GET", path: "/c/stopping/healthz"},
		{method: "GET", path: "/c/stopping/v1/channels", token: cells["stopping"].token},
		{method: "GET", path: "/c/loading/healthz"},
		{method: "GET", path: "/c/loading/v1/channels", token: cells["loading"].token},
		{method: "GET", path: "/c/alpha"},
		{method: "GET", path: "/c/"},
		{method: "GET", path: "/c//healthz"},
		{method: "GET", path: "/c/al%70ha/healthz"},
		{method: "GET", path: "/c/ALPHA/healthz"},
		{method: "GET", path: "/c/al%2Fpha/healthz"},
		{method: "GET", path: "/c/alpha%2Fhealthz"},
		{method: "GET", path: "/c/alpha%2F/healthz"},
		{method: "GET", path: "/"},
		{method: "GET", path: "/healthz"},
		{method: "GET", path: "/v1/channels", token: cells["alpha"].token},
		{method: "DELETE", path: "/c/quar/v1/channels/general", token: cells["quar"].token},
		{method: "HEAD", path: "/c/zulu/healthz"},
		{method: "HEAD", path: "/c/quar/healthz"},
		{method: "HEAD", path: "/c/stopping/healthz"},
		{method: "OPTIONS", path: "/c/zulu/v1/channels", hdr: preflight},
		{method: "OPTIONS", path: "/c/stopped/v1/channels", hdr: preflight},
		{method: "OPTIONS", path: "/c/loading/v1/channels", hdr: preflight},
		{method: "GET", path: "/c/zulu/v2/ws?channel=general", token: cells["alpha"].token, hdr: ws},
		{method: "GET", path: "/c/quar/v2/ws?channel=general", token: cells["quar"].token, hdr: ws},
		{method: "GET", path: "/c/stopping/v2/ws?channel=general", token: cells["stopping"].token, hdr: ws},
		{method: "POST", path: "/c/zulu/v1/channels/general/messages", token: cells["alpha"].token, body: `{"body":"hello"}`},
		{method: "POST", path: "/c/quar/v1/channels/general/messages", token: cells["quar"].token, body: `{"body":"hello"}`},
		{method: "POST", path: "/c/loading/v2/channels/general/files?filename=a.txt", token: cells["loading"].token, body: strings.Repeat("x", 4096)},
	}
	head := "HTTP/1.1 404 Not Found\r\nContent-Length: " + strconv.Itoa(len(notFoundBody)) + "\r\nContent-Type: application/json\r\nPermissions-Policy: " + denyPermissionsPolicy + "\r\n\r\n"
	want := head + string(notFoundBody)
	if string(notFoundBody) != "{\"code\":\"not_found\",\"message\":\"not found\"}\n" {
		t.Fatalf("refusal body = %q", notFoundBody)
	}
	toRaw := func(p probe) rawRequest {
		hdr := map[string]string{}
		for k, v := range p.hdr {
			hdr[k] = v
		}
		if p.token != "" {
			hdr["Authorization"] = "Bearer " + p.token
		}
		return rawRequest{method: p.method, path: p.path, hdr: hdr, body: p.body}
	}
	for _, p := range probes {
		// Through the handler: status, every header and the body.
		req := httptest.NewRequest(p.method, p.path, strings.NewReader(p.body))
		for k, v := range toRaw(p).hdr {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.Handler().ServeHTTP(rec, req)
		wantHdr := map[string][]string{"Content-Type": {"application/json"}, "Permissions-Policy": {denyPermissionsPolicy}}
		if rec.Code != http.StatusNotFound || !reflect.DeepEqual(map[string][]string(rec.Header()), wantHdr) || rec.Body.String() != string(notFoundBody) {
			t.Errorf("%s %s (handler) = %d %v %q, want the one refusal", p.method, p.path, rec.Code, rec.Header(), rec.Body)
		}
		// Over the wire: the whole response, Date aside. A HEAD answer has
		// the same status and headers and, as HTTP says, no body.
		w := want
		if p.method == "HEAD" {
			w = head
		}
		if got := rawExchange(t, srv.URL, toRaw(p))[0]; got != w {
			t.Errorf("%s %s (wire) =\n%q\nwant\n%q", p.method, p.path, got, w)
		}
	}
	// Several requests on one kept-alive connection, mixing an unknown slug,
	// a quarantined cell, a body and a stopped cell: each answer the same.
	keep := []rawRequest{
		toRaw(probes[0]),
		toRaw(probe{method: "POST", path: "/c/quar/v1/channels/general/messages", token: cells["quar"].token, body: `{"body":"hi"}`}),
		toRaw(probes[4]),
	}
	for i, got := range rawExchange(t, srv.URL, keep...) {
		if got != want {
			t.Errorf("keep-alive request %d (%s %s) =\n%q\nwant\n%q", i, keep[i].method, keep[i].path, got, want)
		}
	}
}

// rawRequest is one request written by hand, so nothing a client library
// adds or normalizes hides a difference.
type rawRequest struct {
	method, path string
	hdr          map[string]string
	body         string
}

// rawExchange sends reqs, in order, on one fresh connection (kept alive
// until the last) and returns each response as sent, its Date and
// Connection headers removed.
func rawExchange(t *testing.T, base string, reqs ...rawRequest) []string {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReader(conn)
	var out []string
	for i, r := range reqs {
		var b strings.Builder
		b.WriteString(r.method + " " + r.path + " HTTP/1.1\r\nHost: x\r\n")
		if _, set := r.hdr["Connection"]; !set && i == len(reqs)-1 {
			b.WriteString("Connection: close\r\n")
		}
		keys := make([]string, 0, len(r.hdr))
		for k := range r.hdr {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			b.WriteString(k + ": " + r.hdr[k] + "\r\n")
		}
		if r.body != "" {
			b.WriteString("Content-Length: " + strconv.Itoa(len(r.body)) + "\r\n")
		}
		b.WriteString("\r\n" + r.body)
		if _, err := conn.Write([]byte(b.String())); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(br, &http.Request{Method: r.method})
		if err != nil {
			t.Fatalf("request %d (%s %s): %v", i, r.method, r.path, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		resp.Header.Del("Date")
		resp.Header.Del("Connection")
		resp.Close = false
		dump, err := httputil.DumpResponse(resp, true)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(dump))
	}
	return out
}
