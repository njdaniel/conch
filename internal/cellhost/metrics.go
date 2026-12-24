package cellhost

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"github.com/prometheus/client_golang/prometheus"
)

// Host metrics (multi-community P2-10, issue #3287; design 08 section 8.7,
// 09 section 9.3 item 7).
//
// The host has one metrics registry (server.HostServices), with the Go and
// process collectors registered once. Each cell's Server registers its
// series in it with community=<opaque id> (server.HostServices.ForCell), and
// this file adds the series that belong to the host's view of a cell:
//
//	conch_cell_state{community, state}       1 for the cell's state, 0 for the rest
//	conch_cell_db_size_bytes{community}      conch.db
//	conch_cell_wal_size_bytes{community}     conch.db-wal (0 when there is none)
//
// The label value is the CellID, never the slug or a name (T19), and the
// state and size are read at scrape time, so a transition is in the next
// scrape. MetricsHandler serves them; the host's caller binds it on a
// loopback listener (server.ValidateMetricsListen). The series are the
// operator's: no cell serves /metrics, so no cell's endpoint shows them.

// metricsStates is every State, in lifecycle order.
var metricsStates = []State{StateLoading, StateActive, StateQuarantined, StateStopping, StateStopped}

// MetricsHandler serves GET /metrics for the whole host: every cell's series
// and the host's own. It answers nothing else.
func (h *Host) MetricsHandler() http.Handler { return h.services.MetricsHandler() }

// cellCollector reports each cell's state and database sizes at scrape time.
type cellCollector struct {
	h              *Host
	state, db, wal *prometheus.Desc
}

func newCellCollector(h *Host) *cellCollector {
	return &cellCollector{
		h: h,
		state: prometheus.NewDesc("conch_cell_state",
			"1 for the state a cell is in, 0 for each other state.", []string{"community", "state"}, nil),
		db: prometheus.NewDesc("conch_cell_db_size_bytes",
			"Size of a cell's database file.", []string{"community"}, nil),
		wal: prometheus.NewDesc("conch_cell_wal_size_bytes",
			"Size of a cell's write-ahead log, 0 when it has none.", []string{"community"}, nil),
	}
}

func (c *cellCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.state
	ch <- c.db
	ch <- c.wal
}

func (c *cellCollector) Collect(ch chan<- prometheus.Metric) {
	for _, cl := range c.h.cells {
		id := string(cl.spec.ID)
		cur := cl.status().State
		for _, st := range metricsStates {
			v := 0.0
			if st == cur {
				v = 1
			}
			ch <- prometheus.MustNewConstMetric(c.state, prometheus.GaugeValue, v, id, string(st))
		}
		// A file that cannot be read leaves its series out of this scrape,
		// an honest gap where a zero would say the file is empty. A WAL that
		// does not exist is a checkpointed database: 0.
		db := filepath.Join(cl.spec.Dir, "conch.db")
		fi, err := os.Stat(db)
		if err != nil {
			continue
		}
		ch <- prometheus.MustNewConstMetric(c.db, prometheus.GaugeValue, float64(fi.Size()), id)
		switch fi, err := os.Stat(db + "-wal"); {
		case err == nil:
			ch <- prometheus.MustNewConstMetric(c.wal, prometheus.GaugeValue, float64(fi.Size()), id)
		case errors.Is(err, os.ErrNotExist):
			ch <- prometheus.MustNewConstMetric(c.wal, prometheus.GaugeValue, 0, id)
		}
	}
}
