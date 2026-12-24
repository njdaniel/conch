package server

// defaultGzipWorkers is how many static-file compressions one Server runs at
// once when its host shares no pool (static.go).
const defaultGzipWorkers = 2

// HostServices is what one process hosting several Servers (cells, ADR-024
// Decision 5; docs/design/multi-community/02-alternatives.md §2.8) shares
// among them. Config.Host nil, conchd's single mode, means each Server
// builds every one of these for itself, exactly as it always has.
//
// Every field is nil-able, and nil means "this Server builds its own". The
// fields are unexported so that only this package decides a shared budget's
// capacity: a host gets one from NewHostServices and hands the same pointer
// to each Server it builds. Each instance budget and shared service joins
// this struct with the issue that wires it (#3284, #3286, #3287, #3288).
type HostServices struct {
	// gzWorkers bounds the static-file compressions running at once across
	// every Server holding this host (static.go). Its capacity is the bound.
	// A nil one gives each Server a pool of defaultGzipWorkers.
	gzWorkers chan struct{}
}

// NewHostServices builds the services a host shares among its Servers, each
// at the capacity one Server has on its own today. Pass the one result as
// Config.Host of every Server in the process.
func NewHostServices() *HostServices {
	return &HostServices{gzWorkers: make(chan struct{}, defaultGzipWorkers)}
}

// gzipWorkers is the compression pool a Server built over h uses: the
// host's, or a pool of its own.
func (h *HostServices) gzipWorkers() chan struct{} {
	if h != nil && h.gzWorkers != nil {
		return h.gzWorkers
	}
	return make(chan struct{}, defaultGzipWorkers)
}
