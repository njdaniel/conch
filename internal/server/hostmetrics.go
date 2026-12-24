package server

import (
	"net/http"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Host metrics (multi-community P2-10, issue #3287; design 08 section 8.7).
//
// A cell host serves one metrics endpoint for the process. Its output is the
// host's own registry (the Go and process collectors, once, and the cell
// host's collector of cell state and sizes) gathered together with each
// cell's registry, whose every series carries community=<opaque id>: never
// the slug or the name (T19). Single mode builds none of this: Config.Host is
// nil, each Server keeps its own registry and /metrics is unchanged.
//
// The endpoint is the operator's, on a loopback listener the host's caller
// binds. No cell serves /metrics (it is no route), so no cell's endpoint can
// show another cell's series, or its own.

// communityLabel is the label that carries a cell's opaque id.
const communityLabel = "community"

// hostMetrics is the host's one registry and what each cell put in it.
type hostMetrics struct {
	reg *prometheus.Registry
	// mu guards cells.
	mu sync.Mutex
	// cells is, by opaque id, what a running cell put in reg.
	cells map[string]*cellSeries
}

// cellSeries is one running cell's place in the host registry.
type cellSeries struct {
	undo func()
	live *cellLive
}

// cellLive says whether a cell's Server is still running, for the collectors
// that read its store. A scrape reads under the read lock; dropCell takes the
// write lock, so it returns only once no scrape is reading the store, and
// the cell may then close it.
type cellLive struct {
	mu   sync.RWMutex
	gone bool
}

func newHostMetrics() *hostMetrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return &hostMetrics{reg: reg, cells: map[string]*cellSeries{}}
}

// register puts cs in the registry labelled community=id, in place of any
// the same id registered before (a cell started again, or one whose open
// failed after its Server was built), under live, the cell's liveness, which
// the caller makes first so its collectors hold it before any scrape.
func (m *hostMetrics) register(id string, live *cellLive, cs ...prometheus.Collector) {
	w := prometheus.WrapRegistererWith(prometheus.Labels{communityLabel: id}, m.reg)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropLocked(id)
	w.MustRegister(cs...)
	m.cells[id] = &cellSeries{live: live, undo: func() {
		for _, c := range cs {
			w.Unregister(c)
		}
	}}
}

func (m *hostMetrics) dropCell(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.dropLocked(id)
}

func (m *hostMetrics) dropLocked(id string) {
	cs := m.cells[id]
	if cs == nil {
		return
	}
	delete(m.cells, id)
	cs.undo()
	cs.live.mu.Lock()
	cs.live.gone = true
	cs.live.mu.Unlock()
}

// Registerer is where the cell host registers the collectors that belong to
// the host and no cell (cell state, database and WAL size). It is nil for
// services that carry no host registry.
func (h *HostServices) Registerer() prometheus.Registerer {
	if h == nil || h.metrics == nil {
		return nil
	}
	return h.metrics.reg
}

// ForCell is the services one cell's Server is built over: the host's, with
// its metrics labelled community=id, where id is the cell's opaque id. A
// later ForCell of the same id replaces the series of the earlier (a cell
// that is started again). Everything else in it is the host's own.
func (h *HostServices) ForCell(id string) *HostServices {
	cp := *h
	cp.community = id
	return &cp
}

// ReleaseCell drops the series of the cell id: its Server has stopped and
// its store is closed, so a scrape no longer reads them.
func (h *HostServices) ReleaseCell(id string) {
	if h != nil && h.metrics != nil {
		h.metrics.dropCell(id)
	}
}

// MetricsHandler serves GET /metrics for the whole host and nothing else,
// under the same bounds as a Server's metrics listener. The caller binds it
// on a loopback address (ValidateMetricsListen).
func (h *HostServices) MetricsHandler() http.Handler {
	if h == nil || h.metrics == nil {
		return http.NotFoundHandler()
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(h.metrics.reg, promhttp.HandlerOpts{
		ErrorLog:            metricsErrorLog{},
		ErrorHandling:       promhttp.ContinueOnError,
		MaxRequestsInFlight: metricsMaxScrapes,
		Timeout:             metricsScrapeTimeout,
	}))
	return permissionsPolicyMiddleware(mux)
}
