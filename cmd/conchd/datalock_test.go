//go:build unix

package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/approvals"
	"github.com/njdaniel/conch/internal/server/push"
	"github.com/njdaniel/conch/internal/server/store"
)

// The test binary stands in for conchd when this is set, so that a test can
// run real servers as processes of their own and kill them.
const (
	helperEnv     = "CONCHD_TEST_HELPER"
	helperWaitEnv = "CONCHD_TEST_LOCK_WAIT"
)

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "" {
		os.Exit(m.Run())
	}
	if wait, err := time.ParseDuration(os.Getenv(helperWaitEnv)); err == nil {
		dataLockWait = wait
	}
	main()
	os.Exit(0)
}

// syncBuffer collects a child's output while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type serveProc struct {
	cmd            *exec.Cmd
	stdout, stderr *syncBuffer
	done           chan struct{}
	err            error // set before done is closed
}

// startServe starts `conchd serve` on dir as a process of its own, waiting at
// most wait for the directory's lock. env are settings on top of an
// otherwise unconfigured server.
func startServe(t *testing.T, dir, listen string, wait time.Duration, env ...string) *serveProc {
	t.Helper()
	p := &serveProc{stdout: &syncBuffer{}, stderr: &syncBuffer{}, done: make(chan struct{})}
	p.cmd = exec.Command(os.Args[0], "serve", "--data", dir, "--listen", listen, "--no-web") // #nosec G204 G702 -- this test binary
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "CONCHD_") {
			p.cmd.Env = append(p.cmd.Env, kv)
		}
	}
	p.cmd.Env = append(p.cmd.Env, helperEnv+"=1", helperWaitEnv+"="+wait.String())
	p.cmd.Env = append(p.cmd.Env, env...)
	p.cmd.Stdout, p.cmd.Stderr = p.stdout, p.stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() { _ = p.cmd.Process.Kill(); <-p.done })
	return p
}

// waitFor waits until the child has written want to out.
func (p *serveProc) waitFor(t *testing.T, out *syncBuffer, want string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(out.String(), want) {
		select {
		case <-p.done:
			if strings.Contains(out.String(), want) {
				return
			}
			t.Fatalf("conchd exited (%v) without printing %q\nstdout: %s\nstderr: %s", p.err, want, p.stdout, p.stderr)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("conchd never printed %q\nstdout: %s\nstderr: %s", want, p.stdout, p.stderr)
		}
	}
}

// listening waits until the child serves and returns its address.
func (p *serveProc) listening(t *testing.T) string {
	t.Helper()
	const mark = " listening on "
	p.waitFor(t, p.stdout, " (data ")
	_, rest, _ := strings.Cut(p.stdout.String(), mark)
	addr, _, _ := strings.Cut(rest, " ")
	return addr
}

func (p *serveProc) exit(t *testing.T) error {
	t.Helper()
	select {
	case <-p.done:
		return p.err
	case <-time.After(30 * time.Second):
		t.Fatalf("conchd did not exit\nstdout: %s\nstderr: %s", p.stdout, p.stderr)
		return nil
	}
}

func healthy(t *testing.T, addr string) {
	t.Helper()
	res, err := http.Get("http://" + addr + "/healthz") // #nosec G107 -- this test's own server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d", res.StatusCode)
	}
}

func openStartStateDB(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func waitForApprovalsStarted(t *testing.T, dir string) {
	t.Helper()
	db := openStartStateDB(t, dir)
	defer func() { _ = db.Close() }()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var started bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM audit_events WHERE action = ?)`,
			approvals.AuditApprovalsStarted).Scan(&started)
		if err != nil {
			t.Fatalf("waiting for %q in the audit log: %v", approvals.AuditApprovalsStarted, err)
		}
		if started {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for %q in the audit log", approvals.AuditApprovalsStarted)
		case <-ticker.C:
		}
	}
}

// startState is what a start writes and a refused start must leave alone:
// the stored mode row and the audit log.
func startState(t *testing.T, dir string) string {
	t.Helper()
	db := openStartStateDB(t, dir)
	defer func() { _ = db.Close() }()
	var got string
	if err := db.QueryRow(`SELECT
		(SELECT mode || ':' || password_only || ':' || keep_operator_signin || ':' || updated_at FROM server_mode) || ' audit=' ||
		(SELECT COUNT(*) || ':' || COALESCE(MAX(id), 0) FROM audit_events)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func TestSecondServeIsRefused(t *testing.T) {
	tests := []struct {
		name     string
		sameAddr bool // the mistake of the issue: the first one's port too
		env      []string
	}{
		{"other settings and the same port", true, []string{"CONCHD_MODE=temporary"}},
		{"another port", false, []string{"CONCHD_MODE=temporary"}},
		{"a push key to make", false, []string{"CONCHD_PUSH_WEBPUSH=true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			first := startServe(t, dir, "127.0.0.1:0", 0)
			addr := first.listening(t)
			// The server can print that it is listening before it writes this row.
			waitForApprovalsStarted(t, dir)
			before := startState(t, dir)

			listen := "127.0.0.1:0"
			if tt.sameAddr {
				listen = addr
			}
			second := startServe(t, dir, listen, 200*time.Millisecond, tt.env...)
			var exit *exec.ExitError
			if err := second.exit(t); !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("second serve = %v, want exit 1\nstderr: %s", err, second.stderr)
			}
			want := "conchd: serve: another conchd is using the data directory " + dir + "\n"
			if !strings.HasSuffix(second.stderr.String(), want) {
				t.Errorf("stderr = %q, want it to end %q", second.stderr, want)
			}
			if after := startState(t, dir); after != before {
				t.Errorf("start state changed: %q, want %q", after, before)
			}
			if _, err := os.Lstat(filepath.Join(dir, push.KeyFileName)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the refused serve left a push key: %v", err)
			}
			healthy(t, addr)
		})
	}
}

func TestServeStartsAfterTheFirstIsGone(t *testing.T) {
	tests := []struct {
		name    string
		signal  syscall.Signal
		overlap bool // the second starts while the first still runs
	}{
		{"killed, then started", syscall.SIGKILL, false},
		{"restart overlap", syscall.SIGTERM, true},
		{"killed while the second waits", syscall.SIGKILL, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			first := startServe(t, dir, "127.0.0.1:0", 0)
			first.listening(t)

			var second *serveProc
			if tt.overlap {
				second = startServe(t, dir, "127.0.0.1:0", time.Minute)
				second.waitFor(t, second.stderr, "waiting for it to stop")
				if strings.Contains(second.stdout.String(), "listening on") {
					t.Fatalf("the second served beside the first: %s", second.stdout)
				}
			}
			if err := first.cmd.Process.Signal(tt.signal); err != nil {
				t.Fatal(err)
			}
			_ = first.exit(t)
			if !tt.overlap {
				// No waiting: the lock went with the process.
				second = startServe(t, dir, "127.0.0.1:0", 0)
			}
			healthy(t, second.listening(t))
		})
	}
}

// A start that waited looks for an unfinished restore once the directory is
// its own, not as it was before the wait.
func TestServeChecksForARestoreAfterWaiting(t *testing.T) {
	dir := t.TempDir()
	first := startServe(t, dir, "127.0.0.1:0", 0)
	first.listening(t)
	second := startServe(t, dir, "127.0.0.1:0", time.Minute)
	second.waitFor(t, second.stderr, "waiting for it to stop")
	if err := os.WriteFile(filepath.Join(dir, restorePendingFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := first.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = first.exit(t)
	second.waitFor(t, second.stderr, "run: conchd restore --data")
	if err := second.exit(t); err == nil || strings.Contains(second.stdout.String(), "listening on") {
		t.Fatalf("the second served an unfinished restore: %v\nstdout: %s", err, second.stdout)
	}
}

// A lock that cannot be taken for another reason than a second server is a
// warning: the server starts, as it did before there was a lock.
func TestServeStartsWithoutAUsableLock(t *testing.T) {
	tests := []struct {
		name  string
		plant func(path string) error
	}{
		{"a directory at the name", func(path string) error { return os.Mkdir(path, 0o700) }},
		{"a link at the name", func(path string) error { return os.Symlink(path+".target", path) }},
		{"a pipe at the name", func(path string) error { return syscall.Mkfifo(path, 0o600) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, dataLockName)
			if err := tt.plant(path); err != nil {
				t.Fatal(err)
			}
			p := startServe(t, dir, "127.0.0.1:0", 0)
			healthy(t, p.listening(t))
			p.waitFor(t, p.stderr, "could not lock the data directory")
			if _, err := os.Lstat(path + ".target"); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the lock followed the link: %v", err)
			}
		})
	}
}

// Every other subcommand works on a directory that is being served.
func TestSubcommandsOnALiveDirectory(t *testing.T) {
	w := newAIWorld(t, true)
	t.Setenv("CONCHD_AUTH", "")
	if _, err := w.st.CreateChannel(context.Background(), "ops"); err != nil {
		t.Fatal(err)
	}
	live := startServe(t, w.dir, "127.0.0.1:0", 0)
	addr := live.listening(t)
	if _, err := tryDataLock(filepath.Join(w.dir, dataLockName)); !errors.Is(err, errDataLockHeld) {
		t.Fatalf("tryDataLock beside a running server = %v, want it held", err)
	}

	id := strconv.FormatInt(w.root.ID, 10)
	var aiID int64
	tests := []struct {
		name string
		args func() []string
		want string // a part of the refusal; "" means it succeeds
	}{
		{"version", func() []string { return []string{"version"} }, ""},
		{"bootstrap-operator", func() []string { return []string{"bootstrap-operator", "--data", w.dir, "--name", "other"} }, "already exists"},
		{"operator bootstrap", func() []string { return []string{"operator", "bootstrap", "--data", w.dir, "other"} }, "already exists"},
		{"ai-admin create", func() []string {
			return []string{"ai-admin", "create", "--data", w.dir, "--origin", aiOrigin, "--channel", "ops", "robo"}
		}, ""},
		{"ai-admin revoke", func() []string {
			ps, err := w.st.ListPrincipals(context.Background(), store.PrincipalFilter{Kind: store.PrincipalAgent, Limit: 10}, time.Now())
			if err != nil || len(ps) != 1 {
				t.Fatalf("agents = %v, %v", ps, err)
			}
			aiID = ps[0].ID
			return []string{"ai-admin", "revoke", "--data", w.dir, strconv.FormatInt(aiID, 10)}
		}, ""},
		{"agent fixture", func() []string { return []string{"agent", "fixture", "--data", w.dir, "--channels", "ops"} }, ""},
		{"operator recover", func() []string { return []string{"operator", "recover", "--data", w.dir, id} }, ""},
		{"operator setup", func() []string { return []string{"operator", "setup", "--data", w.dir, id} }, ""},
		// Last: it signs everyone out.
		{"restore --force", func() []string { return []string{"restore", "--data", w.dir, "--force"} }, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(tt.args())
			switch {
			case tt.want == "" && err != nil:
				t.Fatal(err)
			case tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)):
				t.Fatalf("got %v, want a refusal naming %q", err, tt.want)
			}
			healthy(t, addr)
		})
	}
}
