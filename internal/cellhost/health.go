package cellhost

// Health is the operator's view of the host, and only the operator's: a
// cell's state and quarantine reason are never sent to a client (§10.2.5),
// and a cell's own /healthz is unchanged.
//
// The Go API is Status (host.go) and the helpers below. The loopback-only
// GET /cellhost/health route belongs to the test daemon of #3282, which
// serves it over Status; its wire shape comes from pkg/schema there, so
// this package hand-rolls none.

// Active reports whether every cell is active.
func (h *Host) Active() bool {
	for _, c := range h.cells {
		if c.status().State != StateActive {
			return false
		}
	}
	return true
}

// CellStatus reports one cell, and false for an id the host was not built
// with.
func (h *Host) CellStatus(id CellID) (Status, bool) {
	c, ok := h.byID[id]
	if !ok {
		return Status{}, false
	}
	return c.status(), true
}

// Settled reports whether no cell is loading or stopping: every cell's
// last transition has ended.
func (h *Host) Settled() bool {
	for _, c := range h.cells {
		switch c.status().State {
		case StateLoading, StateStopping:
			return false
		}
	}
	return true
}
