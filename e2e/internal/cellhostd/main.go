// Command cellhostd is the test-only daemon over internal/cellhost: one process
// serving N communities as cells at /c/<slug>/ on one loopback listener
// (multi-community P2, issue #3282; design
// docs/design/multi-community/10-p2-cells.md, decision Q1).
//
// It is Setup C of the benchmark harness (e2e/bench) and the host the P2
// end-to-end tests drive. It is not reachable from cmd/conchd: conchd has no
// flag that builds a cell host, and nothing in the conchd binary imports this
// package.
//
// Input: flags. Output: two lines on stdout once every cell is active, which
// the driver reads to find the listeners:
//
//	front ADDR
//	admin ADDR
//
// It owns the data directories it makes under --dir (one per cell, each with
// its own conch.db, as a standalone conchd's data directory), the two
// listeners and the cell host. A cell's directory is named by the cell's id,
// never by its slug (see cellDir), and nothing cellhostd writes to stderr
// names a slug (T19, issue #3323). A cell that fails to open is quarantined by
// the host; cellhostd then exits non-zero rather than serve a partial set.
//
// Seeding: with --seed (the default) each cell's operator is made before the
// host opens the cell, as bootstrap-operator makes one, and the admin
// listener's GET benchwire.CommunitiesPath hands the operators' credentials to
// the driver. The admin listener is loopback only and is the only place a
// credential is ever served. Every other request, including a member's
// sign-in, is the cell's own, at /c/<slug>/v1/....
//
// There is no GET /cellhost/health here: its wire shape is not in pkg/schema
// yet, and a shape is added through the schema-change process, not here.
//
// Usage:
//
//	cellhostd --dir DIR [--cells N] [--slugs A,B,...] [--listen ADDR] [--admin-listen ADDR]
//	          [--seed=true] [--admission on|off] [--livekit-url URL --livekit-api-url URL]
//
// The LiveKit key and secret come from CONCHD_LIVEKIT_API_KEY and
// CONCHD_LIVEKIT_API_SECRET, as for conchd.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/bench/benchwire"
	"github.com/njdaniel/conch/internal/cellhost"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cellhostd:", err)
		os.Exit(1)
	}
}

// options are the parsed flags.
type options struct {
	dir         string
	cells       int
	slugs       []string // one per cell
	listen      string
	adminListen string
	seed        bool
	admission   string
	lkURL       string
	lkAPIURL    string
}

func parseFlags(args []string) (options, error) {
	var (
		o     options
		slugs string
	)
	fs := flag.NewFlagSet("cellhostd", flag.ContinueOnError)
	fs.StringVar(&o.dir, "dir", "", "data directory: one subdirectory per cell")
	fs.IntVar(&o.cells, "cells", 2, "number of communities, served at /c/<slug>/ each")
	fs.StringVar(&slugs, "slugs", "", "the communities' slugs, comma-separated, one per cell (default c00,c01,...)")
	fs.StringVar(&o.listen, "listen", "127.0.0.1:0", "front listener (loopback only)")
	fs.StringVar(&o.adminListen, "admin-listen", "127.0.0.1:0", "admin listener for seeding (loopback only)")
	fs.BoolVar(&o.seed, "seed", true, "make each cell's operator and serve the communities route on the admin listener")
	fs.StringVar(&o.admission, "admission", "off", "per-cell admission (#3285), on or off; off hands requests straight to the cells, for the B-3 comparison")
	fs.StringVar(&o.lkURL, "livekit-url", "", "LiveKit URL given to clients (voice off when empty)")
	fs.StringVar(&o.lkAPIURL, "livekit-api-url", "", "LiveKit API URL the cells call")
	// TODO(#3284): the hash-pool share flags (per-community share of the
	// shared Argon2id pool) are added here when it merges.
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch {
	case o.dir == "":
		return o, errors.New("--dir is required")
	case o.cells < 1 || o.cells > 99:
		return o, errors.New("--cells must be from 1 to 99")
	}
	if slugs != "" {
		o.slugs = strings.Split(slugs, ",")
		if len(o.slugs) != o.cells {
			return o, fmt.Errorf("--slugs names %d communities, and --cells %d", len(o.slugs), o.cells)
		}
	} else {
		for i := range o.cells {
			o.slugs = append(o.slugs, fmt.Sprintf("c%02d", i))
		}
	}
	switch o.admission {
	case "off", "on":
	default:
		return o, fmt.Errorf("--admission %q: want on or off", o.admission)
	}
	if err := loopbackOnly("--listen", o.listen); err != nil {
		return o, err
	}
	return o, loopbackOnly("--admin-listen", o.adminListen)
}

// loopbackOnly refuses an address whose host is not a literal loopback IP or
// a name is refused, "localhost" included. An empty host (":8080") binds every interface and is refused.
func loopbackOnly(flagName, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%s %q: %w", flagName, addr, err)
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%s %q is not a loopback address", flagName, addr)
	}
	return nil
}

// hostOptions is the host's options for the parsed flags. The zero value of
// cellhost.Options has admission on, so off must be asked for.
func hostOptions(o options) cellhost.Options {
	return cellhost.Options{Admission: cellhost.AdmissionOptions{Disabled: o.admission != "on"}}
}

func run(ctx context.Context, args []string, stdout io.Writer) error {
	o, err := parseFlags(args)
	if err != nil {
		return err
	}
	var lk livekit.Config
	if o.lkURL != "" {
		lk, err = livekit.ParseConfig(o.lkURL, o.lkAPIURL, os.Getenv("CONCHD_LIVEKIT_API_KEY"), os.Getenv("CONCHD_LIVEKIT_API_SECRET"))
		if err != nil {
			return err
		}
	}

	var (
		specs []cellhost.CellSpec
		coms  []benchwire.Community
	)
	for i, slug := range o.slugs {
		id := cellhost.CellID(fmt.Sprintf("c-%02d", i))
		dir := cellDir(o.dir, id)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		com := benchwire.Community{ID: string(id), Slug: slug}
		if o.seed {
			if com.OperatorID, com.OperatorToken, err = bootstrap(ctx, dir); err != nil {
				return fmt.Errorf("seed cell %s: %w", id, err)
			}
		}
		coms = append(coms, com)
		specs = append(specs, cellhost.CellSpec{
			ID: id, Slug: slug, Dir: dir,
			Config: server.Config{
				AuthMode: server.AuthRequired, Version: "cellhostd",
				LiveKit: lk, MaxUploadBytes: server.DefaultMaxUploadBytes,
			},
		})
	}
	host, err := cellhost.New(specs, hostOptions(o))
	if err != nil {
		return err
	}

	fl, err := net.Listen("tcp", o.listen)
	if err != nil {
		return err
	}
	defer func() { _ = fl.Close() }()
	al, err := net.Listen("tcp", o.adminListen)
	if err != nil {
		return err
	}
	defer func() { _ = al.Close() }()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	hostDone := make(chan error, 1)
	go func() { hostDone <- host.Run(runCtx) }()

	// Run has no ready signal: wait until every cell is active or
	// quarantined (before Run starts they are stopped), then refuse to serve
	// a partial set.
	for !opened(host) {
		select {
		case <-ctx.Done():
			cancel()
			return errors.Join(ctx.Err(), <-hostDone)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !host.Active() {
		// Read before the stop: that makes a quarantined cell a stopped one.
		failed := notActive(host.Status())
		cancel()
		return errors.Join(failed, <-hostDone)
	}

	admin := http.NewServeMux()
	admin.HandleFunc("GET "+benchwire.CommunitiesPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(benchwire.Communities{Communities: coms})
	})
	fsrv := &http.Server{Handler: host.Handler(), ReadHeaderTimeout: 10 * time.Second}
	asrv := &http.Server{Handler: admin, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = fsrv.Serve(fl) }()
	go func() { _ = asrv.Serve(al) }()
	// The driver reads these two lines to find the listeners.
	_, _ = fmt.Fprintf(stdout, "front %s\nadmin %s\n", fl.Addr(), al.Addr())

	select {
	case <-ctx.Done():
	case err := <-hostDone:
		hostDone <- err
	}
	sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer scancel()
	_ = fsrv.Shutdown(sctx)
	_ = asrv.Shutdown(sctx)
	cancel()
	return <-hostDone
}

// cellDir is the data directory of the cell id under dir. It is named by the
// cell's id, never by its slug: a cell's open error and several of the store's
// log lines name the path, and logs carry ids only (T19). Renaming a slug then
// moves nothing either, and no text a person chose is ever part of a path.
func cellDir(dir string, id cellhost.CellID) string {
	return filepath.Join(dir, string(id))
}

// notActive says which cells are not active, each by its id: the error ends
// on stderr, and a Status holds the slug too.
func notActive(cells []cellhost.Status) error {
	var bad []string
	for _, s := range cells {
		if s.State != cellhost.StateActive {
			bad = append(bad, fmt.Sprintf("%s is %s (%s)", s.ID, s.State, s.Reason))
		}
	}
	return fmt.Errorf("not every cell became active: %s", strings.Join(bad, ", "))
}

// opened is true once every cell's first open has ended, in either state.
func opened(h *cellhost.Host) bool {
	for _, s := range h.Status() {
		if s.State != cellhost.StateActive && s.State != cellhost.StateQuarantined {
			return false
		}
	}
	return true
}

// bootstrap makes the cell's operator as conchd bootstrap-operator does, in a
// store of its own that is closed before the host opens the cell, and returns
// the operator's id and credential. It runs before the host so the host's
// open sequence (migrate, gate check) is the only one that serves the cell.
// It makes no voice room; the host gives the cell its room prefix, from its id.
func bootstrap(ctx context.Context, dir string) (int64, string, error) {
	st, err := store.OpenWithOptions(ctx, filepath.Join(dir, "conch.db"), store.DefaultCellOpenOptions)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = st.Close() }()
	res, err := st.BootstrapOperatorWith(ctx, "bench-op", store.BootstrapOptions{})
	if err != nil {
		return 0, "", err
	}
	return res.Principal.ID, res.Token, nil
}
