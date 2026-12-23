// Command cellsd is setup C of the multi-community P1 benchmarks (issue
// #3206): one process serving N communities as the spike's in-process cells
// (internal/cells) behind its router, on one listener.
//
// It exists because the spike is a package with tests and no binary. It adds
// only what a benchmark needs and the spike has not built yet:
//   - start-up: N cells, each with an operator made as bootstrap-operator
//     makes one, linked to an instance account holding an instance credential;
//   - an instance sign-in (benchwire.SignInPath) that does the work conchd's
//     POST /v1/login does for a member: a per-name success limit, Argon2id at
//     conchd's production parameters in a pool of two, and one credential
//     write, here to instance.db;
//   - an admin listener, used only to seed accounts before a run.
//
// Every other request goes to the spike's Router unchanged: authentication
// against instance.db, the shadow credential, then the cell's unmodified
// internal/server handler. With --jobs each cell also runs its server's real
// background jobs (Cell.Serve), as a standalone conchd does.
//
// Usage:
//
//	cellsd --data DIR --listen ADDR --admin-listen ADDR --communities N [--jobs] [--livekit-url URL --livekit-api-url URL]
//
// The LiveKit key and secret come from CONCHD_LIVEKIT_API_KEY and
// CONCHD_LIVEKIT_API_SECRET, as for conchd.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/njdaniel/conch/e2e/bench/benchwire"
	"github.com/njdaniel/conch/internal/cells"
	"github.com/njdaniel/conch/internal/server"
	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// conchd's production Argon2id parameters and hash pool
// (internal/server/password.go: productionArgon2, hashPoolRunning,
// hashPoolQueued, hashPoolMaxWait), copied so that a sign-in costs here what
// it costs in conchd.
const (
	argonMemoryKiB = 64 * 1024
	argonTime      = 3
	argonThreads   = 1
	argonKeyLen    = 32
	argonSaltLen   = 16

	hashRunning = 2
	hashQueued  = 8
	hashMaxWait = 5 * time.Second

	// conchd's per-name success limit (login.go: defaultLoginSuccessesPerName
	// in defaultLoginSuccessWindow).
	successesPerName = 30
	successWindow    = time.Hour
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "cellsd:", err)
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("cellsd", flag.ContinueOnError)
	dataDir := fs.String("data", "", "data directory (instance.db and communities/)")
	listen := fs.String("listen", "127.0.0.1:0", "front listener: the router and the instance sign-in")
	adminListen := fs.String("admin-listen", "127.0.0.1:0", "admin listener for seeding (loopback only)")
	n := fs.Int("communities", 2, "number of communities")
	jobs := fs.Bool("jobs", true, "run each cell's real background jobs (Cell.Serve)")
	lkURL := fs.String("livekit-url", "", "LiveKit URL given to clients (voice off when empty)")
	lkAPIURL := fs.String("livekit-api-url", "", "LiveKit API URL conchd calls")
	if err := fs.Parse(os.Args[1:]); err != nil {
		return err
	}
	if *dataDir == "" || *n < 1 {
		return errors.New("--data and --communities >= 1 are required")
	}
	if err := loopbackOnly(*adminListen); err != nil {
		return err
	}
	var lk livekit.Config
	if *lkURL != "" {
		var err error
		lk, err = livekit.ParseConfig(*lkURL, *lkAPIURL, os.Getenv("CONCHD_LIVEKIT_API_KEY"), os.Getenv("CONCHD_LIVEKIT_API_SECRET"))
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	inst, err := cells.OpenInstance(ctx, filepath.Join(*dataDir, "instance.db"))
	if err != nil {
		return err
	}
	defer func() { _ = inst.Close() }()

	d := &daemon{inst: inst, accounts: map[string]*account{}, pool: make(chan struct{}, hashRunning)}
	var all []*cells.Cell
	for i := 0; i < *n; i++ {
		id, slug := fmt.Sprintf("c-%02d", i), fmt.Sprintf("c%02d", i)
		c, err := cells.OpenCellConfig(ctx, id, slug, filepath.Join(*dataDir, "communities", slug), func(cfg *server.Config) {
			cfg.LiveKit = lk
			cfg.MaxUploadBytes = server.DefaultMaxUploadBytes
		})
		if err != nil {
			return err
		}
		defer func() { _ = c.Close() }()
		// Every cell shares one LiveKit: each names its rooms with a prefix
		// of its own, as a second conchd on one LiveKit must.
		if err := c.Store.SetVoiceRoomPrefix(slug + "-"); err != nil {
			return err
		}
		if err := inst.RegisterCommunity(ctx, id, slug, i == 0); err != nil {
			return err
		}
		res, err := c.Store.BootstrapOperatorWith(ctx, "bench-op", store.BootstrapOptions{})
		if err != nil {
			return fmt.Errorf("bootstrap %s: %w", slug, err)
		}
		tok, err := d.link(ctx, c, res.Principal.ID, "op-"+slug, "")
		if err != nil {
			return err
		}
		d.communities = append(d.communities, benchwire.Community{ID: id, Slug: slug, OperatorID: res.Principal.ID, OperatorToken: tok})
		d.cells = append(d.cells, c)
		all = append(all, c)
	}
	d.router = cells.NewRouter(inst, all...)
	if err := d.router.Start(ctx); err != nil {
		return err
	}

	var wg sync.WaitGroup
	if *jobs {
		for _, c := range all {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := c.Serve(ctx); err != nil {
					slog.Error("cellsd: cell serve", "cell", c.Slug, "error", err)
				}
			}()
		}
	}

	front := http.NewServeMux()
	front.HandleFunc("POST "+benchwire.SignInPath, d.signIn)
	front.Handle("/", d.router)
	admin := http.NewServeMux()
	admin.HandleFunc("GET "+benchwire.CommunitiesPath, d.listCommunities)
	admin.HandleFunc("POST "+benchwire.LinkPath, d.linkRoute)

	fl, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	al, err := net.Listen("tcp", *adminListen)
	if err != nil {
		return err
	}
	fsrv := &http.Server{Handler: front, ReadHeaderTimeout: 10 * time.Second}
	asrv := &http.Server{Handler: admin, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = fsrv.Serve(fl) }()
	go func() { _ = asrv.Serve(al) }()
	// The driver reads these two lines to find the listeners.
	fmt.Printf("front %s\nadmin %s\n", fl.Addr(), al.Addr())

	<-ctx.Done()
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = fsrv.Shutdown(sctx)
	_ = asrv.Shutdown(sctx)
	wg.Wait()
	return nil
}

func loopbackOnly(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("--admin-listen %s is not loopback", addr)
	}
	return nil
}

type account struct {
	id        int64
	salt      []byte
	hash      []byte
	mu        sync.Mutex
	successes []time.Time
}

type daemon struct {
	inst        *cells.Instance
	router      *cells.Router
	cells       []*cells.Cell
	communities []benchwire.Community

	mu       sync.Mutex
	accounts map[string]*account
	waiting  int
	pool     chan struct{}
}

// link makes an account, the cell's half of a link and then the instance's
// (the order of the §4.5 join row), and an instance credential.
func (d *daemon) link(ctx context.Context, c *cells.Cell, principalID int64, name, password string) (string, error) {
	a, err := d.inst.CreateAccount(ctx, name)
	if err != nil {
		return "", err
	}
	ref := make([]byte, 32)
	if _, err := rand.Read(ref); err != nil {
		return "", err
	}
	if err := c.SetLinkRef(ctx, principalID, ref); err != nil {
		return "", err
	}
	if err := d.inst.PutLink(ctx, cells.Link{AccountID: a.ID, CommunityID: c.ID, PrincipalID: principalID, Ref: ref, State: "live"}); err != nil {
		return "", err
	}
	_, tok, err := d.inst.IssueCredential(ctx, a.ID, "instance", nil)
	if err != nil {
		return "", err
	}
	acct := &account{id: a.ID}
	if password != "" {
		acct.salt = make([]byte, argonSaltLen)
		if _, err := rand.Read(acct.salt); err != nil {
			return "", err
		}
		// Seeding is set-up, not the measured sign-in: it waits for a slot
		// in the pool however long that takes, rather than meeting the
		// sign-in's queue cap and five-second wait. Ten communities seeding
		// at once on a loaded host otherwise got errBusy, a 500 (#3206).
		select {
		case d.pool <- struct{}{}:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		acct.hash = argonKey(password, acct.salt)
		<-d.pool
	}
	d.mu.Lock()
	d.accounts[name] = acct
	d.mu.Unlock()
	return tok, nil
}

func argonKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
}

var errBusy = errors.New("password work is at capacity")

// hashed runs fn in the hash pool, as conchd's hashPool does: two at a time,
// eight waiting, none waiting longer than five seconds.
func (d *daemon) hashed(ctx context.Context, fn func()) error {
	d.mu.Lock()
	if d.waiting >= hashQueued {
		d.mu.Unlock()
		return errBusy
	}
	d.waiting++
	d.mu.Unlock()
	t := time.NewTimer(hashMaxWait)
	defer t.Stop()
	var err error
	select {
	case d.pool <- struct{}{}:
	case <-t.C:
		err = errBusy
	case <-ctx.Done():
		err = ctx.Err()
	}
	d.mu.Lock()
	d.waiting--
	d.mu.Unlock()
	if err != nil {
		return err
	}
	defer func() { <-d.pool }()
	fn()
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, msg string) {
	writeJSON(w, status, schema.Error{Code: code, Message: msg})
}

var dummySalt = []byte("cellsd-dummy-salt")

func (d *daemon) signIn(w http.ResponseWriter, r *http.Request) {
	var req schema.LoginRequestV1
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || req.Name == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	d.mu.Lock()
	a := d.accounts[req.Name]
	d.mu.Unlock()
	if a != nil {
		a.mu.Lock()
		now := time.Now()
		kept := a.successes[:0]
		for _, t := range a.successes {
			if now.Sub(t) < successWindow {
				kept = append(kept, t)
			}
		}
		a.successes = kept
		limited := len(kept) >= successesPerName
		a.mu.Unlock()
		if limited {
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusTooManyRequests, schema.ErrorCodeRateLimited, "too many sign-ins")
			return
		}
	}
	ok := false
	err := d.hashed(r.Context(), func() {
		if a == nil || a.hash == nil {
			_ = argonKey(req.Password, dummySalt)
			return
		}
		ok = subtle.ConstantTimeCompare(argonKey(req.Password, a.salt), a.hash) == 1
	})
	if errors.Is(err, errBusy) {
		w.Header().Set("Retry-After", "1")
		writeErr(w, http.StatusServiceUnavailable, "busy", "try again")
		return
	}
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "busy", "try again")
		return
	}
	if !ok {
		writeErr(w, http.StatusUnauthorized, "invalid_credentials", "name or password is wrong")
		return
	}
	_, tok, err := d.inst.IssueCredential(r.Context(), a.id, "instance", nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "internal error")
		return
	}
	a.mu.Lock()
	a.successes = append(a.successes, time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, schema.LoginResponseV1{Next: schema.LoginNextSignedIn, Token: tok})
}

func (d *daemon) listCommunities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, benchwire.Communities{Communities: d.communities})
}

func (d *daemon) linkRoute(w http.ResponseWriter, r *http.Request) {
	var req benchwire.LinkRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	var cell *cells.Cell
	for _, c := range d.cells {
		if c.ID == req.CommunityID {
			cell = c
		}
	}
	if cell == nil || req.PrincipalID <= 0 || strings.TrimSpace(req.Name) == "" {
		writeErr(w, http.StatusBadRequest, "invalid_request", "unknown community, principal or name")
		return
	}
	tok, err := d.link(r.Context(), cell, req.PrincipalID, req.Name, req.Password)
	if err != nil {
		slog.Error("cellsd: link", "community", req.CommunityID, "name", req.Name, "error", err)
		writeErr(w, http.StatusInternalServerError, "internal", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, benchwire.LinkResponse{Token: tok})
}
