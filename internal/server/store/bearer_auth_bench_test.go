package store_test

import (
	"database/sql"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/store"
)

var bearerAuthIdleCap = flag.Int("bearer-auth-idle-cap", 0, "override the SQLite idle cap in the bearer auth benchmarks (0 uses the store default)")

func BenchmarkBearerAuthBurst(b *testing.B) {
	for _, size := range []int{32, 96, 256} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			st, handler, token := newBearerAuthBenchmark(b)

			// Seed the pool with one burst before measuring repeated bursts.
			batch := make([]time.Duration, size)
			beforeWarmup := st.DBStatsForTest()
			bearerAuthBurst(b, handler, token, batch)
			before := st.DBStatsForTest()
			var latencies []time.Duration
			for b.Loop() {
				bearerAuthBurst(b, handler, token, batch)
				latencies = append(latencies, batch...)
			}
			after := st.DBStatsForTest()
			bursts := float64(b.N)
			slices.Sort(latencies)
			b.ReportMetric(float64(latencies[(len(latencies)*50+99)/100-1].Nanoseconds()), "p50-ns")
			b.ReportMetric(float64(latencies[(len(latencies)*99+99)/100-1].Nanoseconds()), "p99-ns")
			b.ReportMetric(float64(after.OpenConnections), "open-conns")
			b.ReportMetric(float64(after.MaxOpenConnections), "max-open-conns")
			b.ReportMetric(float64(after.Idle-before.Idle), "idle-delta")
			b.ReportMetric(float64(after.MaxIdleClosed-before.MaxIdleClosed)/bursts, "max-idle-closed/burst")
			b.ReportMetric(float64(after.MaxIdleTimeClosed-before.MaxIdleTimeClosed)/bursts, "max-idle-time-closed/burst")
			b.ReportMetric(float64(after.MaxLifetimeClosed-before.MaxLifetimeClosed)/bursts, "max-lifetime-closed/burst")
			b.ReportMetric(float64(openedConnections(before, after))/bursts, "opened-conns/burst")
			b.ReportMetric(float64(openedConnections(beforeWarmup, before)), "warmup-opened-conns")
		})
	}
}

// BenchmarkBearerAuthBurstMemory samples the whole process on Linux. Run each
// idle cap in a fresh process with -run='^$' -bench='^BenchmarkBearerAuthBurstMemory$'
// -benchtime=1x -args -bearer-auth-idle-cap=<cap> so earlier bursts cannot affect RSS.
func BenchmarkBearerAuthBurstMemory(b *testing.B) {
	if runtime.GOOS != "linux" {
		b.Skip("VmRSS requires Linux /proc/self/status")
	}
	st, handler, token := newBearerAuthBenchmark(b)
	bearerAuthBurst(b, handler, token, make([]time.Duration, 96))
	time.Sleep(5 * time.Second)
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	b.ReportMetric(float64(mem.HeapInuse), "heap-inuse-B")
	b.ReportMetric(float64(processRSS(b)), "rss-B")
	b.ReportMetric(float64(st.DBStatsForTest().OpenConnections), "open-conns")
	b.ReportMetric(0, "ns/op")
}

func processRSS(b *testing.B) uint64 {
	b.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		b.Fatal(err)
	}
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			kib, err := strconv.ParseUint(strings.TrimSpace(strings.TrimSuffix(value, "kB")), 10, 64)
			if err != nil {
				b.Fatalf("parse VmRSS %q: %v", value, err)
			}
			return kib * 1024
		}
	}
	b.Fatal("/proc/self/status has no VmRSS field")
	return 0
}

func newBearerAuthBenchmark(b *testing.B) (*store.Store, http.Handler, string) {
	b.Helper()
	st, err := store.Open(b.Context(), filepath.Join(b.TempDir(), "conch.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := st.Close(); err != nil {
			b.Error(err)
		}
	})
	if *bearerAuthIdleCap != 0 {
		st.SetMaxIdleConnsForTest(*bearerAuthIdleCap)
	}
	_, _, token, err := st.BootstrapOperator(b.Context(), "root")
	if err != nil {
		b.Fatal(err)
	}
	handler := server.New(server.Config{AuthMode: server.AuthRequired, DataDir: b.TempDir()}, st).Handler()
	return st, handler, token
}

// At the end of a successful read burst, new connections either remain open
// or were closed under a pool limit.
func openedConnections(before, after sql.DBStats) int64 {
	return int64(after.OpenConnections-before.OpenConnections) +
		(after.MaxIdleClosed - before.MaxIdleClosed) +
		(after.MaxIdleTimeClosed - before.MaxIdleTimeClosed) +
		(after.MaxLifetimeClosed - before.MaxLifetimeClosed)
}

func bearerAuthBurst(b *testing.B, handler http.Handler, token string, latencies []time.Duration) {
	var ready, done sync.WaitGroup
	ready.Add(len(latencies))
	start := make(chan struct{})
	var releasedAt time.Time
	for i := range latencies {
		done.Go(func() {
			req := httptest.NewRequest(http.MethodGet, "/v1/whoami", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			rec := httptest.NewRecorder()
			ready.Done()
			<-start
			handler.ServeHTTP(rec, req)
			latencies[i] = time.Since(releasedAt)
			if rec.Code != http.StatusOK {
				b.Errorf("GET /v1/whoami: status %d, want %d", rec.Code, http.StatusOK)
			}
		})
	}
	ready.Wait()
	releasedAt = time.Now()
	close(start)
	done.Wait()
}
