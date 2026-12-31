package cellhost

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/fairshare"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
)

// CellID is a community's opaque, stable id. It is never the slug, so a
// rename would not move a cell's share or its metrics series.
type CellID string

// CellSpec is one cell the host runs. It is test-only configuration in P2.
type CellSpec struct {
	ID CellID
	// Slug is the /c/<slug>/ path segment, compared byte for byte: 1 to 63
	// lowercase ASCII letters, digits and inner hyphens.
	Slug string
	// Dir is the cell's data directory (conch.db, files/). It must exist:
	// the host creates nothing, and a missing directory quarantines the
	// cell. Name it by ID, never by Slug: open errors, which the host
	// logs, hold the path (T19).
	Dir string
	// LegacyRooms marks the default community's cell: besides the rooms of
	// its own prefix it is fed the rooms of the exact legacy shape
	// ("conch-" and the random part) it named as a single-mode conchd, so
	// that its retired ones are still deleted (issue #3288). At most one
	// cell of a host may set it.
	LegacyRooms bool
	// Config is the cell's server settings. The host sets Config.Host to the
	// services it shares and Config.DataDir to Dir, whatever they held.
	Config server.Config
}

// Options configure a Host. The zero value is the defaults.
type Options struct {
	// OpenConcurrency is how many cells are opened at once. Zero means 2.
	OpenConcurrency int
	// StopTimeout is how long a stopping cell's requests may drain before
	// its Run is cancelled, which closes its sockets. Zero means 10 s.
	StopTimeout time.Duration
	// Admission is per-cell admission (§10.3, issue #3285); the zero value
	// is on, at the defaults. A host with one cell has none: it is a
	// pass-through (§10.1).
	Admission AdmissionOptions
	// FairShareDisabled charges every cell's work to one key in the host's
	// fair-share budgets (the password-hash pools, issue #3284; #3286's
	// budgets when they join): each budget is then one host pool with no
	// share per cell, as the spike's B-3 ran (for cellhostd's comparison
	// runs, #3290). The host totals, and so the memory bound, hold either
	// way. The zero value is the fair share of §10.4: each cell under its
	// own key.
	FairShareDisabled bool
	// Now is the clock of Status.Since. Nil means time.Now.
	Now func() time.Time
}

const (
	defaultOpenConcurrency = 2
	defaultStopTimeout     = 10 * time.Second
)

// State is a cell's place in the lifecycle of the design's §10.2.3.
type State string

// The cell states.
const (
	StateLoading     State = "loading"
	StateActive      State = "active"
	StateQuarantined State = "quarantined"
	StateStopping    State = "stopping"
	StateStopped     State = "stopped"
)

// Reason says why a cell is quarantined. It is logged and reported by
// Status, never sent to a client.
type Reason string

// The quarantine reasons.
const (
	// ReasonStoreOpen: the data directory is not usable, holds a restore
	// that conchd restore has not finished, or the store could not be
	// opened, migrated, checked for approval gates or prepared for serving
	// (server.PrepareStore; the logged error names which).
	ReasonStoreOpen Reason = "store_open_failed"
	// ReasonStart: server.New or Server.Run failed before the cell was
	// ready, or the open was cancelled before it was.
	ReasonStart Reason = "start_failed"
	// ReasonRehydrate: Server.Run could not rehydrate the cell's approval
	// timers from its store (#3283). No timer of the cell is armed.
	ReasonRehydrate Reason = "rehydrate_failed"
	// ReasonRun: Server.Run returned after the cell was ready, with an
	// error or without being stopped.
	ReasonRun Reason = "run_failed"
)

// Status is one cell's state, for the operator only.
type Status struct {
	ID     CellID
	Slug   string
	State  State
	Reason Reason // set only in StateQuarantined
	Since  time.Time
}

// Errors of the lifecycle calls.
var (
	// ErrUnknownCell is the answer of Start and Stop for an id the host
	// was not built with.
	ErrUnknownCell = errors.New("cellhost: unknown cell")
	// ErrNotRunning is Start's answer before Run has begun or after it
	// has begun to stop.
	ErrNotRunning = errors.New("cellhost: the host is not running")
	// ErrBusy is Start's answer for a cell that is loading, active or
	// stopping. A stopping cell refuses until it is stopped, which is only
	// once its last request has returned (decision Q17).
	ErrBusy = errors.New("cellhost: the cell is not stopped or quarantined")
)

// Host runs a fixed set of cells in one process. Build it with New and run
// it with Run; serve Handler on a listener of the caller's.
type Host struct {
	cells    []*cell // spec order; fixed after New
	byID     map[CellID]*cell
	bySlug   map[string]*cell
	services *server.HostServices
	opts     Options
	// openSlots bounds the opens running at once (Options.OpenConcurrency).
	openSlots chan struct{}
	// log is where quarantines and lifecycle failures are reported.
	log *slog.Logger
	// hooks are the crash-test kill points; all nil outside the tests.
	hooks hooks
	// admission is the per-cell admission of §10.3, built in New; nil when
	// it is disabled or the host has one cell.
	admission *admission
	// rooms is the one LiveKit room poller of every cell and the gate of
	// every orphan sweep (rooms.go, issue #3288); nil when no cell has
	// voice.
	rooms *roomPoller

	// mu guards base, running and closing.
	mu sync.Mutex
	// base is Run's context with its cancellation removed: the parent, for
	// values only, of every cell's Run. A cell's Run is cancelled by its own
	// stop, never by the host's context directly, so a host shutdown drains
	// each cell as Stop does.
	base    context.Context
	running bool
	closing bool
	// wg counts the goroutines the host started (opens, cell runs and their
	// monitors, drains), so none outlives Run.
	wg sync.WaitGroup
}

// New checks the specs (non-empty unique ids, valid unique slugs, non-empty
// directories) and builds the host's shared services. It opens nothing.
func New(specs []CellSpec, opts Options) (*Host, error) {
	if opts.OpenConcurrency < 0 || opts.StopTimeout < 0 ||
		opts.Admission.InFlight < 0 || opts.Admission.Queued < 0 || opts.Admission.MaxWait < 0 {
		return nil, errors.New("cellhost: negative option")
	}
	if opts.OpenConcurrency == 0 {
		opts.OpenConcurrency = defaultOpenConcurrency
	}
	if opts.StopTimeout == 0 {
		opts.StopTimeout = defaultStopTimeout
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	h := &Host{
		byID:      make(map[CellID]*cell, len(specs)),
		bySlug:    make(map[string]*cell, len(specs)),
		services:  server.NewHostServices(),
		opts:      opts,
		openSlots: make(chan struct{}, opts.OpenConcurrency),
		log:       slog.Default(),
	}
	now := opts.Now()
	dirs := make(map[string]CellID, len(specs))
	for i, spec := range specs {
		// The caller logs these errors, so they name a cell by its id (or
		// its place), never by its slug (T19, issue #3323).
		switch {
		case spec.ID == "":
			return nil, fmt.Errorf("cellhost: cell %d has no id", i)
		case !validSlug(spec.Slug):
			return nil, fmt.Errorf("cellhost: cell %s: its slug is not 1 to 63 lowercase letters, digits and inner hyphens", spec.ID)
		case spec.Dir == "":
			return nil, fmt.Errorf("cellhost: cell %s has no directory", spec.ID)
		case strings.Contains(strings.ToLower(string(spec.ID)), strings.ToLower(spec.Slug)):
			// The id is the metrics label (T19): it must never carry the slug.
			return nil, fmt.Errorf("cellhost: cell %d: its id contains its slug", i)
		}
		if _, dup := h.byID[spec.ID]; dup {
			return nil, fmt.Errorf("cellhost: cell id %s is given twice", spec.ID)
		}
		if other, dup := h.bySlug[spec.Slug]; dup {
			return nil, fmt.Errorf("cellhost: cells %s and %s have the same slug", other.spec.ID, spec.ID)
		}
		// Two cells over one directory would be two stores over one
		// database: refused, through symlinks too.
		dir, err := canonicalDir(spec.Dir)
		if err != nil {
			return nil, fmt.Errorf("cellhost: cell %s: %w", spec.ID, err)
		}
		if other, dup := dirs[dir]; dup {
			return nil, fmt.Errorf("cellhost: cells %s and %s have the same directory", other, spec.ID)
		}
		dirs[dir] = spec.ID
		c := newCell(h, spec, now)
		h.cells = append(h.cells, c)
		h.byID[spec.ID] = c
		h.bySlug[spec.Slug] = c
	}
	ids := make([]CellID, 0, len(specs))
	for _, c := range h.cells {
		ids = append(ids, c.spec.ID)
	}
	h.admission = newAdmission(ids, opts.Admission, realClock{})
	lk, err := sharedLiveKit(specs)
	if err != nil {
		return nil, err
	}
	if lk.Configured() {
		client, err := livekit.New(lk)
		if err != nil {
			return nil, fmt.Errorf("cellhost: %w", err)
		}
		if h.rooms, err = newRoomPoller(h, client); err != nil {
			return nil, err
		}
		// Before any ForCell, so every cell's Server lists through it.
		h.services.SetRoomFeed(h.rooms)
	}
	h.services.Registerer().MustRegister(newCellCollector(h))
	return h, nil
}

// unsharedKey is the one key every cell is charged to when
// Options.FairShareDisabled is set.
var unsharedKey = fairshare.Community("cellhost/unshared")

// shareKey is the key cell id's work is charged to in the host's fair-share
// budgets (§10.5): the community's own, by its opaque id, never its slug.
func (h *Host) shareKey(id CellID) fairshare.ShareKey {
	if h.opts.FairShareDisabled {
		return unsharedKey
	}
	return fairshare.Community(string(id))
}

// canonicalDir is dir made absolute and cleaned, with its symlinks
// resolved when it exists. A directory that does not exist yet (its cell
// will be quarantined until it does) is compared by its cleaned path.
func canonicalDir(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("directory %s: %w", dir, err)
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	}
	return abs, nil
}

// validSlug reports whether s is a slug the dispatch can match byte for
// byte: no byte of it is ever percent-encoded in a path.
func validSlug(s string) bool {
	if len(s) == 0 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < 'a' || b > 'z') && (b < '0' || b > '9') && b != '-' {
			return false
		}
	}
	return true
}

// Run opens every cell (at most OpenConcurrency at once), serves them until
// ctx ends, then stops every cell and returns once all are stopped and every
// goroutine the host started has returned. A cell that fails to open is
// quarantined and its peers go on; Run itself fails only when the host
// cannot run at all (it is already running or has run).
func (h *Host) Run(ctx context.Context) error {
	h.mu.Lock()
	if h.running || h.closing {
		h.mu.Unlock()
		return errors.New("cellhost: Run called twice")
	}
	h.running = true
	h.base = context.WithoutCancel(ctx)
	for _, c := range h.cells {
		c.beginLoad()
	}
	h.mu.Unlock()

	for _, c := range h.cells {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			_ = h.load(ctx, c)
		}()
	}
	if h.rooms != nil {
		h.wg.Add(1)
		go func() {
			defer h.wg.Done()
			h.rooms.loop(ctx)
		}()
	}

	<-ctx.Done()

	h.mu.Lock()
	h.closing = true
	h.mu.Unlock()
	// Every cell stops at once, each through its own drain, and a cell that
	// is still loading is stopped once its open has settled.
	var stops sync.WaitGroup
	for _, c := range h.cells {
		stops.Add(1)
		go func() {
			defer stops.Done()
			c.stopForShutdown()
		}()
	}
	stops.Wait()
	h.wg.Wait()
	return nil
}

// Start opens a stopped or quarantined cell again, through the whole
// sequence of §10.2.3. It is the only way out of quarantine. It returns the
// open's error, with the cell then quarantined; ErrBusy for a cell that is
// loading, active or stopping, changing nothing; ErrNotRunning outside Run.
func (h *Host) Start(ctx context.Context, id CellID) error {
	c, ok := h.byID[id]
	if !ok {
		return ErrUnknownCell
	}
	h.mu.Lock()
	if !h.running || h.closing {
		h.mu.Unlock()
		return ErrNotRunning
	}
	if !c.tryBeginLoad() {
		h.mu.Unlock()
		return ErrBusy
	}
	// Counted under mu, so a shutdown that begins after this point waits
	// for this open as it does for its own.
	h.wg.Add(1)
	h.mu.Unlock()
	defer h.wg.Done()
	return h.load(ctx, c)
}

// Stop drains and stops one cell, leaving its peers serving. New requests to
// it are refused at once; after StopTimeout its Run is cancelled, which
// closes its sockets; it is stopped once its last request has returned and
// its store is closed. Stop on a stopped or quarantined cell does nothing,
// and on a loading cell it waits for the open to settle first. If ctx ends
// first Stop returns ctx's error and the stop goes on without it.
func (h *Host) Stop(ctx context.Context, id CellID) error {
	c, ok := h.byID[id]
	if !ok {
		return ErrUnknownCell
	}
	return c.stop(ctx)
}

// Status reports every cell, in spec order.
func (h *Host) Status() []Status {
	out := make([]Status, 0, len(h.cells))
	for _, c := range h.cells {
		out = append(out, c.status())
	}
	return out
}

// goRun starts f on a goroutine the host waits for before Run returns.
func (h *Host) goRun(f func()) {
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		f()
	}()
}
