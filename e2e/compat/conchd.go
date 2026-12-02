package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// channel is the channel every smoke posts in.
const channel = "compat"

// server is one running conchd on its own data directory.
type server struct {
	version string // the version it was asked to be
	dir     string
	data    string
	url     string
	op      string // the operator's token, from bootstrap-operator
	cmd     *exec.Cmd
	done    chan struct{}
	log     string
}

// person is an account made through a member link, so its credential is its
// own sign-in: direct messages refuse a credential an operator issued.
type person struct {
	name  string
	id    int64
	token string
}

// bootstrap makes a new data directory under dir with an operator, using the
// given conchd: the database is that release's own.
func bootstrap(ctx context.Context, bin, dir string) (data, op string, err error) {
	data = filepath.Join(dir, "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return "", "", err
	}
	cmd := exec.CommandContext(ctx, bin, "bootstrap-operator", "--data", data, "--name", "compat-operator") // #nosec G204 -- a verified release or this checkout's build
	cmd.Env = cleanEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("bootstrap-operator: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	op = strings.TrimSpace(string(out))
	if op == "" || strings.ContainsAny(op, " \n") {
		return "", "", errors.New("bootstrap-operator must print the token alone on stdout")
	}
	return data, op, nil
}

// startServer runs conchd serve on data until stop, and waits for /healthz.
func startServer(ctx context.Context, bin, version, dir, data, op string) (*server, error) {
	addr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	logPath := filepath.Join(dir, "conchd-"+safeName(version)+".log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) // #nosec G304 -- under this run's directory
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, "serve", "--data", data, "--listen", addr, "--no-web") // #nosec G204 -- a verified release or this checkout's build
	cmd.Env = cleanEnv()
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	s := &server{version: version, dir: dir, data: data, url: "http://" + addr, op: op, cmd: cmd, done: make(chan struct{}), log: logPath}
	go func() { _ = cmd.Wait(); _ = logFile.Close(); close(s.done) }()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if _, err := s.health(ctx); err == nil {
			return s, nil
		}
		select {
		case <-s.done:
			return nil, fmt.Errorf("conchd %s exited before answering /healthz; its log ends: %s", version, logTail(logPath, op))
		case <-ctx.Done():
			s.stop()
			return nil, ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			s.stop()
			return nil, fmt.Errorf("conchd %s did not answer /healthz in 20s; its log ends: %s", version, logTail(logPath, op))
		}
	}
}

func (s *server) stop() {
	if s == nil || s.cmd.Process == nil {
		return
	}
	select {
	case <-s.done:
		return
	default:
	}
	_ = s.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-s.done:
	case <-time.After(10 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
}

// logTail is the end of a conchd log for an error message, with the
// operator token taken out: the run's directory is gone by the time anyone
// reads the evidence.
func logTail(path, op string) string {
	data, err := os.ReadFile(path) // #nosec G304 -- under this run's directory
	if err != nil {
		return "(no log: " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	text := strings.Join(lines, " / ")
	if op != "" {
		text = strings.ReplaceAll(text, op, "[operator token]")
	}
	return text
}

// routeMissing reports whether conchd has no handler at all for method and
// path: its router's own 404 or 405, a plain-text body, where a handler that
// exists answers in JSON (a refusal, or an unknown conversation). It is the
// only evidence the matrix accepts that a release lacks an endpoint.
func (s *server) routeMissing(ctx context.Context, token, method, path string) (bool, string) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var body io.Reader
	if method != http.MethodGet {
		body = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, body)
	if err != nil {
		return false, err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req) // #nosec G107 -- this run's own conchd on 127.0.0.1
	if err != nil {
		return false, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return isRouterMiss(resp.StatusCode, data), fmt.Sprintf("%s %s answers %d %s", method, path, resp.StatusCode, oneLine(string(data)))
}

// isRouterMiss is the router's answer for a route with no handler: 404 or
// 405 with a body that is not a JSON document.
func isRouterMiss(status int, body []byte) bool {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		return false
	}
	return !json.Valid(bytes.TrimSpace(body))
}

// health is /healthz as the server states it.
func (s *server) health(ctx context.Context) (schema.Health, error) {
	var h schema.Health
	err := s.call(ctx, "", http.MethodGet, "/healthz", nil, &h)
	return h, err
}

func (s *server) call(ctx context.Context, token, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.url+path, rd)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req) // #nosec G107 -- this run's own conchd on 127.0.0.1
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: status %d: %s", method, path, resp.StatusCode, oneLine(string(data)))
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// populate makes the smoke's channel and two people, ann and bob, through the
// server's own REST API, so no client under test has a hand in the set-up.
func (s *server) populate(ctx context.Context) (ann, bob person, err error) {
	var ch schema.CreateChannelResponse
	if err := s.call(ctx, s.op, http.MethodPost, "/v0/channels", schema.CreateChannelRequest{Name: channel}, &ch); err != nil {
		return person{}, person{}, fmt.Errorf("create channel: %w", err)
	}
	if ann, err = s.join(ctx, "ann"); err != nil {
		return person{}, person{}, err
	}
	if bob, err = s.join(ctx, "bob"); err != nil {
		return person{}, person{}, err
	}
	return ann, bob, nil
}

func (s *server) join(ctx context.Context, name string) (person, error) {
	var link schema.CreateInviteResponseV2
	if err := s.call(ctx, s.op, http.MethodPost, "/v2/invites", schema.CreateInviteRequestV2{
		Kind: schema.InviteKindMember, LandingChannels: []string{channel},
	}, &link); err != nil {
		return person{}, fmt.Errorf("member link for %s: %w", name, err)
	}
	var joined schema.RedeemInviteResponseV1
	if err := s.call(ctx, "", http.MethodPost, "/v2/invites/redeem", schema.RedeemInviteRequestV2{
		Code: link.Code, Name: name, Password: "compat matrix password " + name,
	}, &joined); err != nil {
		return person{}, fmt.Errorf("join %s: %w", name, err)
	}
	return person{name: name, id: joined.Principal.ID, token: joined.Token}, nil
}

// client is one conch CLI binary, run with a home of its own.
type client struct {
	bin, version, home string
}

// run runs the CLI as one person, with --server inserted after the command
// words (none when srv is nil), and returns stdout, stderr and the error.
func (c client) run(ctx context.Context, p person, srv *server, words []string, args ...string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	argv := append([]string{}, words...)
	if srv != nil {
		argv = append(argv, "--server", srv.url)
	}
	argv = append(argv, args...)
	cmd := exec.CommandContext(ctx, c.bin, argv...) // #nosec G204 -- a verified release or this checkout's build
	cmd.Env = c.env(p)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (c client) env(p person) []string {
	return append(cleanEnv(),
		"HOME="+c.home,
		"XDG_CONFIG_HOME="+filepath.Join(c.home, ".config"),
		"CONCH_CONFIG_DIR="+filepath.Join(c.home, "config"),
		"CONCH_TOKEN="+p.token)
}

// tail is a running conch tail; seen reports whether text has appeared.
type tail struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	mu     sync.Mutex
	out    bytes.Buffer
	done   chan struct{}
}

func (c client) startTail(ctx context.Context, p person, srv *server) (*tail, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	t := &tail{cancel: cancel, done: make(chan struct{})}
	t.cmd = exec.CommandContext(ctx, c.bin, "tail", "--server", srv.url, channel) // #nosec G204 -- a verified release or this checkout's build
	t.cmd.Env = c.env(p)
	t.cmd.Stdout = lockedWriter{t}
	t.cmd.Stderr = lockedWriter{t}
	if err := t.cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	go func() { _ = t.cmd.Wait(); close(t.done) }()
	return t, nil
}

type lockedWriter struct{ t *tail }

func (w lockedWriter) Write(b []byte) (int, error) {
	w.t.mu.Lock()
	defer w.t.mu.Unlock()
	return w.t.out.Write(b)
}

func (t *tail) text() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out.String()
}

func (t *tail) stop() {
	t.cancel()
	<-t.done
}

// waitFor polls t for want until the timeout.
func (t *tail) waitFor(want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if strings.Contains(t.text(), want) {
			return true
		}
		select {
		case <-t.done:
			return strings.Contains(t.text(), want)
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

// cleanEnv is this process's environment without anything that would tell
// conchd or conch who they are or where their state lives.
func cleanEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CONCH_") || strings.HasPrefix(kv, "CONCHD_") ||
			strings.HasPrefix(kv, "XDG_") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String(), nil
}

func safeName(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			return r
		}
		return '_'
	}, s)
}
