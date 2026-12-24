package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/pkg/schema"
)

// stopCtx is cancelled by the first SIGINT or SIGTERM. Every child and every
// wait watches it, so a signal unwinds the run through its normal exit path
// and teardown runs once, after nothing is in flight.
var stopCtx, stopCancel = context.WithCancel(context.Background())

var errInterrupted = errors.New("interrupted by a signal")

// harness is the state of one run: its output, the secrets that must never be
// printed, the requests it made, and what to tear down.
type harness struct {
	repo   string
	tmp    string
	conchd string // the binary this run built
	// commit and dirty are what git says the checkout is at; stamp is the
	// version the binary was built with (build).
	commit, stamp string
	dirty         bool
	kit           *lkit.Kit

	mu      sync.Mutex
	secrets map[string]string
	// private are values redacted from what the run prints but not searched
	// for in logs: a room name, which lk prints by design.
	private map[string]bool
	calls   map[string]bool // "METHOD /path" of every request made
	logs    []namedFile
	cleanup []func()
}

type namedFile struct{ what, path string }

func newHarness() (*harness, error) {
	repo, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(repo, "go.mod")); err != nil {
		return nil, errors.New("run this from the module root: go run ./e2e/isolation")
	}
	tmp, err := os.MkdirTemp("", "isolation-check-")
	if err != nil {
		return nil, err
	}
	h := &harness{repo: repo, tmp: tmp, secrets: map[string]string{}, private: map[string]bool{}, calls: map[string]bool{}}
	h.kit = lkit.New(kitHost{h}, stopCtx, "isolation-check")
	return h, nil
}

func (h *harness) say(format string, args ...any) {
	fmt.Println(h.redact(fmt.Sprintf(format, args...)))
}

func (h *harness) secret(label, value string) {
	if value == "" {
		return
	}
	h.mu.Lock()
	h.secrets[value] = label
	h.mu.Unlock()
}

// hide registers a value that is redacted from the run's output but may
// appear in a log.
func (h *harness) hide(label, value string) {
	if value == "" {
		return
	}
	h.mu.Lock()
	h.secrets[value] = label
	h.private[value] = true
	h.mu.Unlock()
}

// redact replaces every secret in s, and anything shaped like a JWT.
func (h *harness) redact(s string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for v, label := range h.secrets {
		s = strings.ReplaceAll(s, v, "["+label+" redacted]")
	}
	return lkit.JWT.ReplaceAllString(s, "[jwt redacted]")
}

func (h *harness) mkdir(prefix string) (string, error) { return os.MkdirTemp(h.tmp, prefix) }

func (h *harness) onCleanup(f func()) {
	h.mu.Lock()
	h.cleanup = append(h.cleanup, f)
	h.mu.Unlock()
}

// teardown runs every cleanup, last registered first, and removes the temp tree.
func (h *harness) teardown() {
	h.mu.Lock()
	fs := h.cleanup
	h.cleanup = nil
	h.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		func() {
			defer func() {
				if r := recover(); r != nil {
					fmt.Fprintln(os.Stderr, "isolation-check: a clean-up step panicked:", h.redact(fmt.Sprint(r)))
				}
			}()
			fs[i]()
		}()
	}
	_ = os.RemoveAll(h.tmp)
}

// called records a request, for the check that the run used the public
// routes only.
func (h *harness) called(method, path string) {
	h.mu.Lock()
	h.calls[method+" "+strings.SplitN(path, "?", 2)[0]] = true
	h.mu.Unlock()
}

func (h *harness) allCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.calls))
	for c := range h.calls {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// kitHost is the harness as the LiveKit kit sees it.
type kitHost struct{ h *harness }

func (k kitHost) Mkdir(prefix string) (string, error) { return k.h.mkdir(prefix) }
func (k kitHost) OnCleanup(f func())                  { k.h.onCleanup(f) }
func (k kitHost) Secret(label, value string)          { k.h.secret(label, value) }
func (k kitHost) Say(format string, args ...any)      { k.h.say(format, args...) }
func (k kitHost) Redact(s string) string              { return k.h.redact(s) }
func (k kitHost) Log(what, path string) {
	k.h.mu.Lock()
	k.h.logs = append(k.h.logs, namedFile{what, path})
	k.h.mu.Unlock()
}

// Match the wire forms as well as the registered values, so the scan also
// catches an unregistered value such as a guessed recovery code.
// Check the specific prefixes before the shorter bearer form.
var logSecretPatterns = []struct {
	label   string
	pattern *regexp.Regexp
}{
	{"a recovery code", logSecretPattern(schema.RecoveryCodePrefix, schema.RecoveryCodeBytes)},
	{"a sign-in or reset link secret", logSecretPattern(schema.SignInLinkCodePrefix, schema.SignInLinkCodeRandomBytes)},
	{"a setup token", logSecretPattern(schema.SetupTokenPrefix, schema.SetupTokenRandomBytes)},
	{"a WebSocket ticket", logSecretPattern(schema.WSTicketPrefix, schema.WSTicketRandomBytes)},
	{"an invite code", logSecretPattern(schema.InviteCodePrefix, schema.InviteCodeRandomBytes)},
	{"a pending login challenge", logSecretPattern(schema.PendingLoginPrefix, schema.PendingLoginRandomBytes)},
	{"a bearer token", logSecretPattern(schema.CredentialTokenPrefix, schema.CredentialTokenRandomBytes)},
}

func logSecretPattern(prefix string, payloadBytes int) *regexp.Regexp {
	// Match the fixed-length base64url payload with zero unused bits in its
	// final character. Text can touch either end, as in value%3D<token>_suffix.
	// A longer identifier with a canonical token substring still counts as a leak.
	// A fabricated probe value must end on a canonical character too (all of
	// today's end in A or Q), or this scan cannot see it echoed.
	lastChars := "A-Za-z0-9_-"
	switch payloadBytes % 3 {
	case 1: // 16-byte recovery codes leave four unused bits.
		lastChars = "AQgw"
	case 2: // 32-byte tokens leave two unused bits.
		lastChars = "AEIMQUYcgkosw048"
	}
	return regexp.MustCompile(fmt.Sprintf(`%s[A-Za-z0-9_-]{%d}[%s]`, regexp.QuoteMeta(prefix), base64.RawURLEncoding.EncodedLen(payloadBytes)-1, lastChars))
}

// scanLogs checks that no credential, ticket, token, recovery code or reset
// link secret of the run is in a log the run kept: conchd's and lk's.
func (h *harness) scanLogs() error {
	h.mu.Lock()
	logs := append([]namedFile(nil), h.logs...)
	h.mu.Unlock()
	for _, l := range logs {
		data, err := os.ReadFile(l.path) // #nosec G304 -- a path under this run's temp dir
		if err != nil {
			return fmt.Errorf("read %s: %w", l.what, err)
		}
		if err := h.scanLog(l.what, data); err != nil {
			return err
		}
	}
	return nil
}

func (h *harness) scanLog(what string, data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for v, label := range h.secrets {
		if !h.private[v] && bytes.Contains(data, []byte(v)) {
			return fmt.Errorf("secret leak: %s appears in %s", label, what)
		}
	}
	for _, secret := range logSecretPatterns {
		if secret.pattern.Match(data) {
			return fmt.Errorf("secret leak: %s appears in %s", secret.label, what)
		}
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// waitFor polls fn every 20 ms until it reports true, the deadline passes or
// the run is stopped. fn describes what it saw, for the timeout message.
func waitFor(what string, within time.Duration, fn func() (bool, string)) error {
	deadline := time.Now().Add(within)
	last := "nothing observed"
	for {
		ok, saw := fn()
		if ok {
			return nil
		}
		if saw != "" {
			last = saw
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out after %s waiting for %s (last saw: %s)", within, what, last)
		}
		select {
		case <-stopCtx.Done():
			return fmt.Errorf("waiting for %s: %w", what, errInterrupted)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// ------------------------------------------------------------------- conchd

func (h *harness) build() error {
	dir, err := h.mkdir("bin-")
	if err != nil {
		return err
	}
	h.conchd = filepath.Join(dir, "conchd")
	// The binary is stamped with the commit git says this checkout is at,
	// as make build stamps it: Go's own stamping reads the repository's main
	// checkout when this one is a git worktree (#813), and would name the
	// wrong commit.
	h.commit, h.dirty = gitHead(h.repo)
	args := []string{"build", "-o", h.conchd}
	if h.commit != "" {
		h.stamp = "dev-" + h.commit[:min(12, len(h.commit))]
		if h.dirty {
			h.stamp += "-dirty"
		}
		args = append(args, "-ldflags", "-X main.version="+h.stamp)
	}
	cmd := lkit.GroupCommand(stopCtx, "go", append(args, "./cmd/conchd")...)
	cmd.Dir = h.repo
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go build ./cmd/conchd: %w\n%s", err, out)
	}
	return nil
}

// cleanEnv is the caller's environment without anything that would change who
// conchd is or which LiveKit it talks to. CONCHD_MODE and
// CONCHD_OPERATOR_TOTP alone are kept, so the whole run can be made against a
// temporary server (CONCHD_MODE=temporary go run ./e2e/isolation, ADR-011)
// or one whose operators may sign in with a password alone
// (CONCHD_OPERATOR_TOTP=optional, ADR-012): the approval chain and every
// isolation row must hold there unchanged. recordBuild says which ran.
//
// With neither set, the run pins CONCHD_OPERATOR_TOTP=required: conchd's own
// default is optional since issue #3093, and the default run checks the
// strict operator rules (bounded sessions, codes, step-up), as
// passwordOnlyAllowed assumes.
func cleanEnv() []string {
	var env []string
	if !temporaryMode() && os.Getenv("CONCHD_OPERATOR_TOTP") == "" {
		env = append(env, "CONCHD_OPERATOR_TOTP=required")
	}
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CONCHD_MODE=") || strings.HasPrefix(kv, "CONCHD_OPERATOR_TOTP=") {
			if kv != "CONCHD_OPERATOR_TOTP=" {
				env = append(env, kv)
			}
			continue
		}
		if strings.HasPrefix(kv, "CONCH_") || strings.HasPrefix(kv, "CONCHD_") ||
			strings.HasPrefix(kv, "LIVEKIT_") || strings.HasPrefix(kv, "XDG_") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	return env
}

type conchdProc struct {
	cmd     *exec.Cmd
	baseURL string
	op      api
	done    chan struct{}
	// dataDir and env are the server's, for the host commands the operator
	// runs beside it (conchd operator setup and recover, issue #709).
	dataDir string
	env     []string
	// ntfy records the approval notifications conchd sends, so a row can
	// assert the request → notify → resolve chain (issue #860).
	ntfy *ntfyRecorder
}

// ntfyRecorder is an ntfy server on loopback that keeps the title of every
// notification published to it.
type ntfyRecorder struct {
	srv    *httptest.Server
	mu     sync.Mutex
	titles []string
}

func newNtfyRecorder() *ntfyRecorder {
	n := &ntfyRecorder{}
	n.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n.mu.Lock()
		n.titles = append(n.titles, r.Header.Get("Title"))
		n.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	return n
}

// mentioning is how many notifications so far have a title containing s.
func (n *ntfyRecorder) mentioning(s string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, t := range n.titles {
		if strings.Contains(t, s) {
			c++
		}
	}
	return c
}

// trustedProxy is the proxy conchd is told to believe: loopback, where this
// run's requests come from. A request that names a client address in
// X-Forwarded-For (api.addr) is then that client's, as it would be behind
// the deployment's reverse proxy, and spends that address's allowances, not
// the one every other request of the run shares. A request with no such
// header is loopback's own, as before.
const trustedProxy = "127.0.0.1/32"

// startConchd bootstraps an operator into a fresh data directory and serves
// it, configured for srv when there is one.
func (h *harness) startConchd(srv *lkit.Server, envOverrides ...string) (*conchdProc, error) {
	root, err := h.mkdir("conchd-")
	if err != nil {
		return nil, err
	}
	dataDir, home := filepath.Join(root, "data"), filepath.Join(root, "home")
	for _, d := range []string{dataDir, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	// The host key the operator's second factor is sealed under (issue
	// #709): random for each run, in the environment only, as in production.
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	totpKey := base64.StdEncoding.EncodeToString(key)
	h.secret("the server's TOTP key", totpKey)
	env := append(cleanEnv(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"CONCHD_TOTP_KEY="+totpKey)
	env = append(env, envOverrides...)
	boot := lkit.GroupCommand(stopCtx, h.conchd, "bootstrap-operator", "--data", dataDir, "--name", "isolation-operator")
	boot.Env = env
	out, err := boot.Output()
	if err != nil {
		return nil, fmt.Errorf("bootstrap-operator: %w", err)
	}
	opToken := strings.TrimSpace(string(out))
	if opToken == "" || strings.ContainsAny(opToken, " \n") {
		return nil, fmt.Errorf("bootstrap-operator must print the token alone, got %d bytes", len(out))
	}
	h.secret("the operator's credential", opToken)
	addr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	ntfy := newNtfyRecorder()
	h.onCleanup(ntfy.srv.Close)
	args := []string{"serve", "--data", dataDir, "--listen", addr, "--trusted-proxies", trustedProxy,
		"--ntfy-server", ntfy.srv.URL, "--ntfy-topic", "isolation-approvals", "--ntfy-urgent-topic", "isolation-urgent",
		// Web Push on, so the registration routes answer as they do in
		// use (issue #1714). The rows register at a public IP literal: the
		// address check needs no lookup, and nothing is ever sent there.
		"--push-webpush"}
	if srv != nil {
		args = append(args, "--livekit-url", srv.WSURL)
		env = append(env, "CONCHD_LIVEKIT_API_KEY="+srv.Key, "CONCHD_LIVEKIT_API_SECRET="+srv.Secret)
	}
	logPath := filepath.Join(root, "conchd.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- a path under this run's temp dir
	if err != nil {
		return nil, err
	}
	cmd := lkit.GroupStart(h.conchd, args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	p := &conchdProc{cmd: cmd, baseURL: "http://" + addr, done: make(chan struct{}), dataDir: dataDir, env: env, ntfy: ntfy}
	p.op = api{h: h, base: p.baseURL, token: opToken, who: "the operator"}
	go func() { _ = cmd.Wait(); _ = logFile.Close(); close(p.done) }()
	h.onCleanup(func() {
		_ = lkit.KillGroup(cmd)
		<-p.done
	})
	h.mu.Lock()
	h.logs = append(h.logs, namedFile{"conchd's log", logPath})
	h.mu.Unlock()
	return p, waitFor("conchd to answer /healthz", 20*time.Second, func() (bool, string) {
		resp, err := http.Get(p.baseURL + "/healthz") // #nosec G107 -- this run's own conchd
		if err != nil {
			return false, err.Error()
		}
		_ = resp.Body.Close()
		return resp.StatusCode == http.StatusOK, fmt.Sprintf("status %d", resp.StatusCode)
	})
}

// gitHead is the commit git says repo is at, and whether its tree has
// changes beyond it; "" when it is not a git checkout.
func gitHead(repo string) (string, bool) {
	out, err := exec.CommandContext(stopCtx, "git", "-C", repo, "rev-parse", "HEAD").Output() // #nosec G204 -- constant command on this run's repository
	if err != nil {
		return "", false
	}
	st, err := exec.CommandContext(stopCtx, "git", "-C", repo, "status", "--porcelain").Output() // #nosec G204 -- as above
	return strings.TrimSpace(string(out)), err == nil && len(bytes.TrimSpace(st)) > 0
}

// recordBuild says what the run tested (issue #717: the evidence names its
// build): the commit git says the checkout is at, and whether its tree had
// changes beyond it; the version the running conchd reports, which must be
// the one the build stamped (anything else fails the run); the Go that
// built it; and the command.
func (h *harness) recordBuild(d *conchdProc) error {
	var health schema.Health
	if err := (api{h: h, base: d.baseURL, who: "anyone"}).call(http.MethodGet, "/healthz", nil, &health); err != nil {
		return err
	}
	if (health.ServerMode == schema.ServerModeTemporary) != temporaryMode() {
		return fmt.Errorf("conchd reports server mode %s, but this run was asked for %q", serverMode(health), os.Getenv("CONCHD_MODE"))
	}
	commit, reports := "unknown (not a git checkout)", "conchd reports "+health.Version
	if h.commit != "" {
		commit = h.commit
		if h.dirty {
			commit += ", with uncommitted changes"
		}
		// The run stamped this binary itself: another version means the
		// server under test is not the one it built.
		if health.Version != h.stamp {
			return fmt.Errorf("conchd reports version %s, not %s, the version this run stamped it with: the server under test is not the binary the run built", health.Version, h.stamp)
		}
		reports += ", the version the build stamped from it"
	}
	h.say("ok   build: git HEAD %s; %s; built with %s by go build ./cmd/conchd; run as go run ./e2e/isolation (CI %v); server mode %s; password-only operators %s",
		commit, reports, runtime.Version(), inCI(), serverMode(health), map[bool]string{true: "allowed", false: "not allowed"}[passwordOnlyAllowed()])
	return nil
}

// temporaryMode reports whether this run's conchd is a temporary server:
// CONCHD_MODE is the one variable cleanEnv passes through, so conchd sees
// what this process sees, and recordBuild checks /healthz agrees.
func temporaryMode() bool { return os.Getenv("CONCHD_MODE") == "temporary" }

// passwordOnlyAllowed reports whether this run's conchd lets an operator
// with no authenticator sign in with a password alone (ADR-012 item 2): a
// temporary server, or CONCHD_OPERATOR_TOTP=optional, both passed through
// by cleanEnv.
func passwordOnlyAllowed() bool {
	return temporaryMode() || os.Getenv("CONCHD_OPERATOR_TOTP") == "optional"
}

// serverMode is the mode /healthz reported: normal when it says none.
func serverMode(h schema.Health) string {
	if h.ServerMode == "" {
		return "normal"
	}
	return string(h.ServerMode)
}

// hostCommand runs a conchd host command on the server's data directory, as
// the operator would on the host, beside the running server, and returns
// what it printed on stdout. Its stderr, which says what it did, is in the
// error when it fails.
func (p *conchdProc) hostCommand(h *harness, command string, flags ...string) (string, error) {
	args := append([]string{"operator", command}, flags...)
	cmd := lkit.GroupCommand(stopCtx, h.conchd, args...)
	cmd.Env = p.env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	token := strings.TrimSpace(string(out))
	if err == nil {
		h.secret("a setup token", token)
	}
	if leak := h.scanLog("conchd operator "+command+" stderr", stderr.Bytes()); leak != nil {
		return "", leak
	}
	if err != nil {
		return "", fmt.Errorf("conchd %s: %w: %s", strings.Join(args, " "), err, h.redact(lkit.Truncate(stderr.String(), 400)))
	}
	return token, nil
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String(), nil
}

// --------------------------------------------------------------------- REST

// api is a REST client acting as one principal (or as nobody, with no token).
type api struct {
	h           *harness
	base, token string
	who         string
	// addr is the client address the request comes from, through the
	// trusted proxy (X-Forwarded-For, with X-Forwarded-Proto https, which
	// the routes that take a password or mint a credential require of a
	// forwarded request); "" is loopback, as every request of the run that
	// predates guests is.
	addr string
}

// forwarded sets the proxy's headers for a request from addr.
func forwarded(hdr http.Header, addr string) {
	if addr == "" {
		return
	}
	hdr.Set("X-Forwarded-For", addr)
	hdr.Set("X-Forwarded-Proto", "https")
}

var httpClient = &http.Client{Timeout: 20 * time.Second}

// send makes one request with a raw body and returns the status and body.
func (a api) send(method, path, contentType string, body []byte) (int, []byte, error) {
	status, data, _, err := a.request(method, path, contentType, body)
	return status, data, err
}

// request is send, with the response's headers.
func (a api) request(method, path, contentType string, body []byte) (int, []byte, http.Header, error) {
	return a.requestWith(method, path, contentType, body, nil)
}

// requestWith is request with headers set after the client's own: a value
// replaces the header, an empty one removes it (a forwarded request without
// its protocol, say).
func (a api) requestWith(method, path, contentType string, body []byte, headers map[string]string) (int, []byte, http.Header, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(stopCtx, method, a.base+path, reader) // #nosec G107 -- this run's own conchd
	if err != nil {
		return 0, nil, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if a.token != "" {
		req.Header.Set("Authorization", "Bearer "+a.token)
	}
	forwarded(req.Header, a.addr)
	for k, v := range headers {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	a.h.called(method, req.URL.Path)
	resp, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, nil, lkit.UnwrapURLError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	return resp.StatusCode, data, resp.Header, err
}

// do makes one request with a JSON body (none when body is nil).
func (a api) do(method, path string, body any) (int, []byte, error) {
	if body == nil {
		return a.send(method, path, "", nil)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	return a.send(method, path, "application/json", encoded)
}

// call makes a request that must succeed and decodes its answer into out.
func (a api) call(method, path string, body, out any) error {
	status, data, err := a.do(method, path, body)
	if err != nil {
		return fmt.Errorf("%s %s as %s: %w", method, path, a.who, err)
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("%s %s as %s: status %d: %s", method, path, a.who, status, a.h.redact(lkit.Truncate(string(data), 300)))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// ticket asks for a socket ticket for this credential.
func (a api) ticket() (string, error) {
	var t schema.WSTicketV1
	if err := a.call(http.MethodPost, "/v1/ws-tickets", nil, &t); err != nil {
		return "", err
	}
	a.h.secret("a socket ticket", t.Ticket)
	return t.Ticket, nil
}
