package cellhost

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/njdaniel/conch/internal/server/livekit"
)

// Tests of the host's metrics (issue #3287).

// metricIDs are the cells' opaque ids. None contains a slug or a name.
var metricIDs = map[string]CellID{"alpha": "c-3f9a01", "bravo": "c-b27d44", "gone": "c-91e0c8"}

// metricsFixture is a host of alpha and bravo (active) and "gone", whose
// directory does not exist, so it is quarantined; and its scrape function.
func metricsFixture(t *testing.T, tune ...func(*CellSpec)) (*testHost, func() string) {
	t.Helper()
	mk := func(slug string) CellSpec {
		var dir string
		if slug == "gone" {
			dir = filepath.Join(t.TempDir(), "missing")
		} else {
			dir = seedCell(t, seed{slug: slug, person: "who-" + slug, message: "hello"}).dir
		}
		spec := specOf(slug, dir)
		spec.ID = metricIDs[slug]
		for _, f := range tune {
			f(&spec)
		}
		return spec
	}
	specs := []CellSpec{mk("alpha"), mk("bravo"), mk("gone")}
	h := runHost(t, specs, Options{})
	ms := httptest.NewServer(h.MetricsHandler())
	t.Cleanup(ms.Close)
	scrape := func() string {
		resp, err := http.Get(ms.URL + "/metrics")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("scrape = %d, %v", resp.StatusCode, err)
		}
		return string(b)
	}
	return h, scrape
}

var seriesLine = regexp.MustCompile(`^([a-z_]+)(?:\{(.*)\})? (\S+)$`)

// seriesValue is the value of the series name with labels containing every
// want (a `k="v"` string), and false when there is none.
func seriesValue(t *testing.T, body, name string, want ...string) (float64, bool) {
	t.Helper()
	for _, line := range strings.Split(body, "\n") {
		m := seriesLine.FindStringSubmatch(line)
		if m == nil || m[1] != name {
			continue
		}
		ok := true
		for _, w := range want {
			ok = ok && strings.Contains(m[2], w)
		}
		if ok {
			v, err := strconv.ParseFloat(m[3], 64)
			if err != nil {
				t.Fatalf("%q: %v", line, err)
			}
			return v, true
		}
	}
	return 0, false
}

func stateIs(t *testing.T, body string, id CellID, state State) bool {
	t.Helper()
	v, ok := seriesValue(t, body, "conch_cell_state", `community="`+string(id)+`"`, `state="`+string(state)+`"`)
	if !ok {
		t.Fatalf("no conch_cell_state for %s %s in:\n%s", id, state, body)
	}
	return v == 1
}

// TestHostMetricsLabelsAndT19: every conch_* series carries a community,
// every community is one of the cells' opaque ids, no slug or name appears
// anywhere in the output (T19), and the Go and process families appear once.
func TestHostMetricsLabelsAndT19(t *testing.T) {
	h, scrape := metricsFixture(t)
	for _, slug := range []string{"alpha", "bravo"} {
		if got := h.call(t, "GET", "/c/"+slug+"/healthz", "", nil); got.status != http.StatusOK {
			t.Fatalf("%s healthz = %d", slug, got.status)
		}
	}
	body := scrape()

	ids := map[string]bool{}
	for _, id := range metricIDs {
		ids[string(id)] = true
	}
	community := regexp.MustCompile(`community="([^"]*)"`)
	conch := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "#") || !strings.HasPrefix(line, "conch_") {
			continue
		}
		conch++
		m := community.FindStringSubmatch(line)
		if m == nil || !ids[m[1]] {
			t.Errorf("series without a known community id: %s", line)
		}
	}
	if conch == 0 {
		t.Fatal("no conch_ series")
	}
	// Both running cells counted their own healthz, apart.
	for _, id := range []CellID{metricIDs["alpha"], metricIDs["bravo"]} {
		if v, ok := seriesValue(t, body, "conch_http_requests_total", `community="`+string(id)+`"`, `route="GET /healthz"`); !ok || v != 1 {
			t.Errorf("cell %s healthz count = %v, %v; want 1", id, v, ok)
		}
	}
	// T19: nothing that names a community, in any series, help or label.
	for _, name := range []string{"alpha", "bravo", "gone", "who-", "hello", "/c/"} {
		if strings.Contains(body, name) {
			t.Errorf("the output contains %q", name)
		}
	}
	for _, fam := range []string{"go_goroutines", "process_cpu_seconds_total"} {
		if n := strings.Count(body, "\n# TYPE "+fam+" "); n != 1 {
			t.Errorf("# TYPE %s appears %d times, want 1", fam, n)
		}
		if n := len(regexp.MustCompile(`(?m)^`+fam+` `).FindAllString(body, -1)); n != 1 {
			t.Errorf("%s has %d series, want 1", fam, n)
		}
	}
}

// TestHostMetricsStateGauge: conch_cell_state follows the cell's state in
// the very next scrape: active, stopped, active again; and a quarantined
// cell (the quarantine fixture's missing directory) reads quarantined.
func TestHostMetricsStateGauge(t *testing.T) {
	h, scrape := metricsFixture(t)
	alpha, gone := metricIDs["alpha"], metricIDs["gone"]
	steps := []struct {
		name string
		act  func(t *testing.T)
		want map[CellID]State
	}{
		{"as started", func(t *testing.T) {},
			map[CellID]State{alpha: StateActive, metricIDs["bravo"]: StateActive, gone: StateQuarantined}},
		{"stopped", func(t *testing.T) {
			if err := h.Stop(context.Background(), alpha); err != nil {
				t.Fatal(err)
			}
		}, map[CellID]State{alpha: StateStopped, metricIDs["bravo"]: StateActive, gone: StateQuarantined}},
		{"started again", func(t *testing.T) {
			if err := h.Start(context.Background(), alpha); err != nil {
				t.Fatal(err)
			}
		}, map[CellID]State{alpha: StateActive, metricIDs["bravo"]: StateActive, gone: StateQuarantined}},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			s.act(t)
			body := scrape()
			for id, want := range s.want {
				for _, st := range metricsStates {
					if got := stateIs(t, body, id, st); got != (st == want) {
						t.Errorf("cell %s: state %s = %v, want it %v", id, st, got, st == want)
					}
				}
			}
		})
	}
}

// TestHostMetricsStoppedCellKeepsNoSeries: a stopped cell's Server series
// are gone (its store is closed), its state and sizes remain, and a restart
// registers again without a duplicate.
func TestHostMetricsStoppedCellKeepsNoSeries(t *testing.T) {
	h, scrape := metricsFixture(t)
	alpha := metricIDs["alpha"]
	label := `community="` + string(alpha) + `"`
	if _, ok := seriesValue(t, scrape(), "conch_build_info", label); !ok {
		t.Fatal("a running cell has no build info")
	}
	if err := h.Stop(context.Background(), alpha); err != nil {
		t.Fatal(err)
	}
	body := scrape()
	if _, ok := seriesValue(t, body, "conch_build_info", label); ok {
		t.Error("a stopped cell still exports its server's series")
	}
	if _, ok := seriesValue(t, body, "conch_cell_db_size_bytes", label); !ok {
		t.Error("a stopped cell has no database size")
	}
	if err := h.Start(context.Background(), alpha); err != nil {
		t.Fatal(err)
	}
	if _, ok := seriesValue(t, scrape(), "conch_build_info", label); !ok {
		t.Error("a restarted cell has no build info")
	}
}

// TestHostMetricsSizes: the database size is conch.db's, per cell, read at
// scrape time; the WAL size is conch.db-wal's, 0 when there is none; and a
// cell with no database has no size series.
func TestHostMetricsSizes(t *testing.T) {
	h, scrape := metricsFixture(t)
	body := scrape()
	for _, c := range h.cells {
		label := `community="` + string(c.spec.ID) + `"`
		db, hasDB := seriesValue(t, body, "conch_cell_db_size_bytes", label)
		wal, hasWAL := seriesValue(t, body, "conch_cell_wal_size_bytes", label)
		fi, err := os.Stat(filepath.Join(c.spec.Dir, "conch.db"))
		if err != nil {
			if hasDB || hasWAL {
				t.Errorf("%s has no database but has sizes (%v, %v)", c.spec.ID, db, wal)
			}
			continue
		}
		if !hasDB || db <= 0 || db > float64(fi.Size()) {
			t.Errorf("%s: database size = %v, %v; the file is %d bytes now", c.spec.ID, db, hasDB, fi.Size())
		}
		walFile, walErr := os.Stat(filepath.Join(c.spec.Dir, "conch.db-wal"))
		switch {
		case !hasWAL:
			t.Errorf("%s: no WAL size", c.spec.ID)
		case walErr != nil && wal != 0:
			t.Errorf("%s: WAL size %v with no WAL file", c.spec.ID, wal)
		case walErr == nil && wal > float64(walFile.Size()):
			t.Errorf("%s: WAL size %v exceeds the file's %d", c.spec.ID, wal, walFile.Size())
		}
	}
}

// TestHostMetricsNoCellServesThem: /metrics is no route of a cell, so no
// cell's endpoint shows its own series or a peer's; and the metrics handler
// serves nothing else.
func TestHostMetricsNoCellServesThem(t *testing.T) {
	h, _ := metricsFixture(t)
	for _, path := range []string{"/c/alpha/metrics", "/c/bravo/metrics", "/metrics", "/c/alpha/healthz?x=/metrics"} {
		got := h.call(t, "GET", path, "", nil)
		if strings.Contains(got.body, "conch_") || strings.Contains(got.body, "community") {
			t.Errorf("GET %s answered with metrics: %q", path, got.body)
		}
	}
	ms := httptest.NewServer(h.MetricsHandler())
	defer ms.Close()
	for _, path := range []string{"/", "/healthz", "/c/alpha/healthz", "/metrics/x"} {
		resp, err := http.Get(ms.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("metrics listener GET %s = %d, want 404", path, resp.StatusCode)
		}
	}
}

// TestNewRefusesIDWithSlug: the id is the metrics label, so one that equals
// or contains its cell's slug, in any case, is refused (T19).
func TestNewRefusesIDWithSlug(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, id, slug string
		refused        bool
	}{
		{"equal", "alpha", "alpha", true},
		{"contains", "id-alpha", "alpha", true},
		{"contains, other case", "ID-ALPHA-1", "alpha", true},
		{"prefix of the id", "alpha-7", "alpha", true},
		{"opaque", "c-3f9a01", "alpha", false},
		{"another cell's slug is not this one's", "c-bravo", "alpha", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := New([]CellSpec{{ID: CellID(tt.id), Slug: tt.slug, Dir: dir}}, Options{})
			if (err != nil) != tt.refused {
				t.Fatalf("New = %v, want refused %v", err, tt.refused)
			}
		})
	}
}

// TestHostMetricsScrapeWhileStopping: scrapes running while a cell stops and
// starts neither panic nor race, log no warning for the cell's closed store,
// and leave the stopped cell no Server series.
func TestHostMetricsScrapeWhileStopping(t *testing.T) {
	for _, tc := range []struct {
		name string
		tune []func(*CellSpec)
	}{
		{"no voice", nil},
		// With voice configured, New builds the LiveKit client after the
		// metrics: a scrape of a cell's collectors before New's end would
		// read it half-set (the collectors are published last, issue #3287).
		// The API address is never dialled by a scrape.
		{"voice configured", []func(*CellSpec){func(c *CellSpec) {
			lk, err := livekit.ParseConfig("ws://voice.test:7880", "http://127.0.0.1:9", "devkey-not-real", "voice-secret-not-real-0123456789")
			if err != nil {
				t.Fatal(err)
			}
			c.Config.LiveKit = lk
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) { scrapeWhileStopping(t, tc.tune...) })
	}
}

func scrapeWhileStopping(t *testing.T, tune ...func(*CellSpec)) {
	h, scrape := metricsFixture(t, tune...)
	alpha := metricIDs["alpha"]
	label := `community="` + string(alpha) + `"`

	// One scraper beside the test's own: the handler serves two at once.
	// The scraper never fails the test from its goroutine; a scrape it
	// loses (a refused connection at the end) is not the point.
	ms := httptest.NewServer(h.MetricsHandler())
	t.Cleanup(ms.Close)
	stopScraping := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopScraping:
				return
			default:
			}
			if resp, err := http.Get(ms.URL + "/metrics"); err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}
	}()
	for range 3 {
		if err := h.Stop(context.Background(), alpha); err != nil {
			t.Error(err)
			break
		}
		if _, ok := seriesValue(t, scrape(), "conch_build_info", label); ok {
			t.Error("a stopped cell still has Server series")
		}
		if err := h.Start(context.Background(), alpha); err != nil {
			t.Error(err)
			break
		}
	}
	close(stopScraping)
	wg.Wait()
	if err := h.Stop(context.Background(), alpha); err != nil {
		t.Fatal(err)
	}
	if _, ok := seriesValue(t, scrape(), "conch_build_info", label); ok {
		t.Error("a stopped cell still has Server series")
	}
	if lines := h.logs.lines("metrics: count online principals failed"); len(lines) != 0 {
		t.Errorf("scrapes warned about a closed store: %q", lines)
	}
}
