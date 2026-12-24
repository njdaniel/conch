package server

import (
	"flag"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
)

// Tests of the host's metrics (issue #3287): single mode is unchanged, and a
// Server built over a cell's services labels every series with its id.

var updateMetricsGolden = flag.Bool("update-metrics-golden", false, "rewrite testdata/metrics_single.golden")

// metricsShape is every conch_* series name with its sorted label names, one
// per line: the shape of /metrics with the values masked.
func metricsShape(t *testing.T, srv *Server) string {
	t.Helper()
	seen := map[string]bool{}
	for _, s := range gatherMetrics(t, srv) {
		if !strings.HasPrefix(s.name, "conch_") {
			continue
		}
		var names []string
		for n := range s.labels {
			names = append(names, n)
		}
		sort.Strings(names)
		seen[s.name+"{"+strings.Join(names, ",")+"}"] = true
	}
	lines := make([]string, 0, len(seen))
	for l := range seen {
		lines = append(lines, l)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n") + "\n"
}

// TestMetricsSingleModeGolden: with no host, /metrics keeps its names and
// label sets: no community label, the Go and process collectors in the
// Server's own registry.
func TestMetricsSingleModeGolden(t *testing.T) {
	f := newAuthFixture(t, AuthRequired)
	f.do(t, http.MethodGet, "/healthz", "", "")
	f.do(t, http.MethodGet, "/v1/whoami", "", "")
	got := metricsShape(t, f.srv)
	const golden = "testdata/metrics_single.golden"
	if *updateMetricsGolden {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("single-mode series changed (rerun with -update-metrics-golden if intended):\n got:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, communityLabel) {
		t.Errorf("single mode has a community label:\n%s", got)
	}
	names := map[string]bool{}
	for _, s := range gatherMetrics(t, f.srv) {
		names[s.name] = true
	}
	for _, n := range []string{"go_goroutines", "process_cpu_seconds_total"} {
		if !names[n] {
			t.Errorf("single mode has no %s", n)
		}
	}
}

// TestHostServicesMetrics: two Servers over one host's services share one
// registry, each series carries its server's community, the Go and process
// collectors appear once, and a released id leaves nothing behind and can
// register again.
func TestHostServicesMetrics(t *testing.T) {
	host := NewHostServices()
	a := newAuthFixtureWithConfig(t, Config{AuthMode: AuthRequired, Host: host.ForCell("cid-a")})
	_ = newAuthFixtureWithConfig(t, Config{AuthMode: AuthRequired, Host: host.ForCell("cid-b")})
	a.do(t, http.MethodGet, "/healthz", "", "")

	count := func(name string, labels ...string) (n int) {
		for _, s := range gatherMetrics(t, a.srv) {
			if s.name != name {
				continue
			}
			ok := true
			for i := 0; i+1 < len(labels); i += 2 {
				ok = ok && s.labels[labels[i]] == labels[i+1]
			}
			if ok {
				n++
			}
		}
		return n
	}
	if got := metricValue(t, a.srv, "conch_http_requests_total", "community", "cid-a", "route", "GET /healthz", "code", "2xx"); got != 1 {
		t.Errorf("cell a's healthz count = %v, want 1", got)
	}
	if got := count("conch_http_requests_total", "community", "cid-b"); got != 0 {
		t.Errorf("cell b has %d request series for a request to cell a", got)
	}
	for _, s := range gatherMetrics(t, a.srv) {
		if strings.HasPrefix(s.name, "conch_") && s.labels["community"] == "" {
			t.Errorf("series %s %v has no community", s.name, s.labels)
		}
	}
	if n := count("go_goroutines"); n != 1 {
		t.Errorf("go_goroutines series = %d, want 1", n)
	}
	host.ReleaseCell("cid-a")
	if n := count("conch_build_info", "community", "cid-a"); n != 0 {
		t.Errorf("a released cell left %d series", n)
	}
	if n := count("conch_build_info", "community", "cid-b"); n != 1 {
		t.Errorf("a peer lost its series: %d", n)
	}
	_ = newAuthFixtureWithConfig(t, Config{AuthMode: AuthRequired, Host: host.ForCell("cid-a")})
	if n := count("conch_build_info", "community", "cid-a"); n != 1 {
		t.Errorf("a cell started again has %d build_info series, want 1", n)
	}
}
