package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/bench/benchwire"
	"github.com/njdaniel/conch/e2e/internal/lkit"
	"github.com/njdaniel/conch/pkg/schema"
)

// proc is one server process of a run.
type proc struct {
	name string
	cmd  *exec.Cmd
	done chan struct{}
	log  string
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

func (p *proc) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// start runs bin under the run's slice, in a process group of its own
// (lkit.GroupStart), its output to logPath.
func startProc(sl *slice, name, logPath string, env []string, bin string, args ...string) (*proc, error) {
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- under the run's own directory
	if err != nil {
		return nil, err
	}
	cmdBin, cmdArgs := sl.wrap(bin, args...)
	cmd := lkit.GroupStart(cmdBin, cmdArgs...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, err
	}
	p := &proc{name: name, cmd: cmd, done: make(chan struct{}), log: logPath}
	go func() { _ = cmd.Wait(); _ = logFile.Close(); close(p.done) }()
	return p, nil
}

// stop asks the group to end, then kills it after five seconds.
func (p *proc) stop() {
	if p.exited() {
		return
	}
	_ = syscall.Kill(-p.pid(), syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		_ = lkit.KillGroup(p.cmd)
		<-p.done
	}
}

// cleanEnv is the environment without anything that changes who conchd is or
// which LiveKit it talks to, as e2e/voice's cleanEnv.
func cleanEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CONCH_") || strings.HasPrefix(kv, "CONCHD_") || strings.HasPrefix(kv, "LIVEKIT_") ||
			strings.HasPrefix(kv, "XDG_") || strings.HasPrefix(kv, "HOME=") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_DATA_HOME="+filepath.Join(home, "data"))
}

func freeAddr() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String(), nil
}

func waitHealthy(ctx context.Context, url string, p *proc) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if p.exited() {
			return fmt.Errorf("%s exited at start; see %s", p.name, p.log)
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url+"/healthz", nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return fmt.Errorf("%s did not answer /healthz in 60 s; see %s", p.name, p.log)
}

// voiceSettings is a LiveKit both setups are given, or nil for no voice.
type voiceSettings struct {
	url, apiURL, key, secret string
}

// target is one setup: A (N conchd) or C (one cellhostd with N cells).
type target interface {
	setupName() string
	// start runs the server processes and returns one community per
	// community, with its operator's credential and API base.
	start(ctx context.Context) ([]*community, error)
	// issue gives principal id of c a credential and a password, the way an
	// operator would.
	issue(ctx context.Context, c *community, id int64, name, password string) (string, error)
	// signIn and signOut are the measured sign-in and sign-out.
	signIn(ctx context.Context, c *community, name, password string) (string, error)
	signOut(ctx context.Context, c *community, token string) error
	procs() []*proc
	stop()
}

// ---------------------------------------------------------------- setup A

type setupA struct {
	conchd string
	dir    string
	n      int
	sl     *slice
	voice  *voiceSettings
	ps     []*proc
}

func (a *setupA) setupName() string { return "A" }
func (a *setupA) procs() []*proc    { return a.ps }

func (a *setupA) start(ctx context.Context) ([]*community, error) {
	var out []*community
	for i := 0; i < a.n; i++ {
		name := fmt.Sprintf("c%02d", i)
		root := filepath.Join(a.dir, "a-"+name)
		data, home := filepath.Join(root, "data"), filepath.Join(root, "home")
		for _, d := range []string{data, home} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				return nil, err
			}
		}
		env := cleanEnv(home)
		boot := exec.CommandContext(ctx, a.conchd, "bootstrap-operator", "--data", data, "--name", "bench-op") // #nosec G204 -- the conchd this run built
		boot.Env = env
		tokOut, err := boot.Output()
		if err != nil {
			return nil, fmt.Errorf("%s bootstrap-operator: %w", name, err)
		}
		addr, err := freeAddr()
		if err != nil {
			return nil, err
		}
		args := []string{"serve", "--data", data, "--listen", addr}
		if a.voice != nil {
			args = append(args, "--livekit-url", a.voice.url, "--livekit-api-url", a.voice.apiURL)
			env = append(env, "CONCHD_LIVEKIT_API_KEY="+a.voice.key, "CONCHD_LIVEKIT_API_SECRET="+a.voice.secret,
				"CONCHD_LIVEKIT_ROOM_PREFIX=a"+name+"-")
		}
		p, err := startProc(a.sl, "conchd-"+name, filepath.Join(root, "conchd.log"), env, a.conchd, args...)
		if err != nil {
			return nil, err
		}
		a.ps = append(a.ps, p)
		base := "http://" + addr
		if err := waitHealthy(ctx, base, p); err != nil {
			return nil, err
		}
		out = append(out, &community{name: name, base: base, op: &member{name: "bench-op", token: strings.TrimSpace(string(tokOut))}})
	}
	return out, nil
}

func (a *setupA) issue(ctx context.Context, c *community, id int64, name, password string) (string, error) {
	return issueMember(ctx, c, id, name, password)
}

// issueMember gives principal id of c a password and a credential the way an
// operator and a person would, through the community's own API: a credential
// to enrol with, an operator's sign-in link for the enrolment proof, the
// password, then a sign-in. Setups A and C do it the same way, against
// conchd's /v1 and a cell's /c/<slug>/v1.
func issueMember(ctx context.Context, c *community, id int64, name, password string) (string, error) {
	var cred schema.CreateCredentialResponseV1
	if err := call(ctx, c.base, c.op.token, http.MethodPost, fmt.Sprintf("/v1/principals/%d/credentials", id),
		schema.CreateCredentialRequestV1{Label: name}, &cred, http.StatusCreated, http.StatusOK); err != nil {
		return "", fmt.Errorf("issue credential: %w", err)
	}
	// A member's first password needs an enrolment proof: an operator's
	// sign-in link made for them.
	var link schema.CreateSignInLinkResponseV1
	if err := call(ctx, c.base, c.op.token, http.MethodPost, fmt.Sprintf("/v1/principals/%d/sign-in-links", id),
		schema.CreateSignInLinkRequestV1{Purpose: schema.SignInLinkPurposeEnrollment}, &link, http.StatusCreated, http.StatusOK); err != nil {
		return "", fmt.Errorf("sign-in link: %w", err)
	}
	// Seeding is set-up, not the measured sign-in: it waits for a hash slot
	// however long that takes, rather than failing on the pool's queue cap
	// or its five-second wait (spike #3206 section 10.6: ten communities
	// seeding at once on a loaded host otherwise got a 503).
	if err := retryBusy(ctx, func() error {
		return call(ctx, c.base, cred.Token, http.MethodPost, "/v1/password/mine",
			schema.SetPasswordRequestV1{Password: password, Proof: link.Code}, nil, http.StatusOK, http.StatusNoContent, http.StatusCreated)
	}); err != nil {
		return "", fmt.Errorf("set password: %w", err)
	}
	// Setting the password ends the credential it was set with (a new auth
	// generation), so the member signs in, as a person would.
	var tok string
	err := retryBusy(ctx, func() error {
		var err error
		tok, err = signInAPI(ctx, c, "/v1/login", name, password)
		return err
	})
	return tok, err
}

// retryBusy repeats f while it answers 503 or 429, until ctx ends or two
// minutes pass.
func retryBusy(ctx context.Context, f func() error) error {
	deadline := time.Now().Add(2 * time.Minute)
	for {
		err := f()
		var se *statusError
		if err == nil || !errors.As(err, &se) || (se.status != http.StatusServiceUnavailable && se.status != http.StatusTooManyRequests) || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// signInAPI is POST path (a /v1/login of the community) as one person.
func signInAPI(ctx context.Context, c *community, path, name, password string) (string, error) {
	var resp schema.LoginResponseV1
	if err := call(ctx, c.base, "", http.MethodPost, path, schema.LoginRequestV1{Name: name, Password: password}, &resp, http.StatusOK); err != nil {
		return "", err
	}
	if resp.Next != schema.LoginNextSignedIn || resp.Token == "" {
		return "", fmt.Errorf("login: next %q", resp.Next)
	}
	return resp.Token, nil
}

func (a *setupA) signIn(ctx context.Context, c *community, name, password string) (string, error) {
	return signInAPI(ctx, c, "/v1/login", name, password)
}

func (a *setupA) signOut(ctx context.Context, c *community, token string) error {
	return call(ctx, c.base, token, http.MethodDelete, "/v1/credentials/current", nil, nil, http.StatusNoContent, http.StatusOK)
}

func (a *setupA) stop() {
	var wg sync.WaitGroup
	for _, p := range a.ps {
		wg.Add(1)
		go func() { defer wg.Done(); p.stop() }()
	}
	wg.Wait()
}

// ---------------------------------------------------------------- setup C

// setupC is one cellhostd (the production cell host, internal/cellhost) with
// N cells. Sign-in and sign-out are each cell's own: POST /c/<slug>/v1/login
// and DELETE /c/<slug>/v1/credentials/current, which draw on the host's hash
// pool once #3284 merges. There is no instance sign-in in P2 (#3290).
type setupC struct {
	cellhostd string
	dir       string
	n         int
	sl        *slice
	voice     *voiceSettings
	// TODO(#3285): admission on|off, passed to cellhostd's --admission.
	// TODO(#3284): the hash-pool share flags, passed through likewise.
	ps    []*proc
	front string
	admin string
}

func (c *setupC) setupName() string { return "C" }
func (c *setupC) procs() []*proc    { return c.ps }

func (c *setupC) start(ctx context.Context) ([]*community, error) {
	root, home := filepath.Join(c.dir, "c", "data"), filepath.Join(c.dir, "c", "home")
	for _, d := range []string{root, home} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	addr, err := freeAddr()
	if err != nil {
		return nil, err
	}
	env := cleanEnv(home)
	args := []string{"--dir", root, "--listen", addr, "--admin-listen", "127.0.0.1:0", "--cells", fmt.Sprint(c.n)}
	if c.voice != nil {
		args = append(args, "--livekit-url", c.voice.url, "--livekit-api-url", c.voice.apiURL)
		env = append(env, "CONCHD_LIVEKIT_API_KEY="+c.voice.key, "CONCHD_LIVEKIT_API_SECRET="+c.voice.secret)
	}
	logPath := filepath.Join(c.dir, "c", "cellhostd.log")
	p, err := startProc(c.sl, "cellhostd", logPath, env, c.cellhostd, args...)
	if err != nil {
		return nil, err
	}
	c.ps = append(c.ps, p)
	c.front = "http://" + addr
	if c.admin, err = waitAdmin(ctx, logPath, p); err != nil {
		return nil, err
	}
	var list benchwire.Communities
	if err := call(ctx, c.admin, "", http.MethodGet, benchwire.CommunitiesPath, nil, &list, http.StatusOK); err != nil {
		return nil, err
	}
	var out []*community
	for _, com := range list.Communities {
		out = append(out, &community{name: com.Slug, id: com.ID, base: c.front + "/c/" + com.Slug,
			op: &member{name: "bench-op", token: com.OperatorToken, id: com.OperatorID}})
	}
	return out, nil
}

// waitAdmin reads cellhostd's log for the admin listener's address, which it
// prints once every cell is active.
func waitAdmin(ctx context.Context, logPath string, p *proc) (string, error) {
	deadline := time.Now().Add(120 * time.Second)
	for time.Now().Before(deadline) {
		if p.exited() {
			return "", fmt.Errorf("cellhostd exited at start; see %s", logPath)
		}
		if f, err := os.Open(logPath); err == nil { // #nosec G304 -- the run's own log
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if rest, ok := strings.CutPrefix(sc.Text(), "admin "); ok {
					_ = f.Close()
					return "http://" + strings.TrimSpace(rest), nil
				}
			}
			_ = f.Close()
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return "", errors.New("cellhostd did not report its listeners in 120 s")
}

func (c *setupC) issue(ctx context.Context, com *community, id int64, name, password string) (string, error) {
	return issueMember(ctx, com, id, name, password)
}

func (c *setupC) signIn(ctx context.Context, com *community, name, password string) (string, error) {
	return signInAPI(ctx, com, "/v1/login", name, password)
}

func (c *setupC) signOut(ctx context.Context, com *community, token string) error {
	return call(ctx, com.base, token, http.MethodDelete, "/v1/credentials/current", nil, nil, http.StatusNoContent, http.StatusOK)
}

func (c *setupC) stop() {
	for _, p := range c.ps {
		p.stop()
	}
}
