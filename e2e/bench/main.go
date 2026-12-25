// Command bench is the multi-community benchmark harness (issues #3206 and
// #3282, docs/design/multi-community/08-benchmarks-ops.md), ported from the
// P1 spike: setup A, N standalone conchd processes, against setup C, the
// production cell host (internal/cellhost) behind the test-only daemon
// e2e/internal/cellhostd with N cells, under the same load and the same
// cgroup limits.
//
// Input: a setup, a community count, a scenario (idle, chat, mixed, noisy)
// and limits. Output: one JSON result per run (latency percentiles per
// operation and per community, errors, time to first failure, RSS and CPU
// per server process) and a short markdown summary. It owns the server
// processes it starts, their temporary data directories and the systemd user
// slice that holds them; all are removed at the end.
//
//	bench run --setup A|C --communities N --scenario S --duration D --out DIR [limits]
//	bench smoke --out DIR        both setups, small, about a minute: proves the harness
//	bench summarize FILE.json... markdown summary of results
//
// A run under --quiet-host follows the quiet-host protocol (quiet.go): it
// does not start unless the host's load is below 1.0, samples that load every
// 15 s for the whole run, and is void if it goes over 2.0. Exit status 3 is a
// void run and 4 a host that was not quiet; e2e/bench/run.sh repeats both.
//
// Run from the repository root. e2e/bench/run.sh runs the B-1, B-3, B-10 and
// B-11 matrix with the droplet's limits.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/njdaniel/conch/e2e/internal/lkit"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(ctx, os.Args[2:])
	case "smoke":
		err = cmdSmoke(ctx, os.Args[2:])
	case "summarize":
		err = cmdSummarize(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		switch {
		case errors.Is(err, errVoid):
			os.Exit(3)
		case errors.Is(err, errQuietGate):
			os.Exit(4)
		}
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: bench run|smoke|summarize [flags]; see e2e/bench/main.go")
	os.Exit(2)
}

// runConfig is everything one run needs.
type runConfig struct {
	setup       string
	communities int
	mix         Mix
	duration    time.Duration
	warmup      time.Duration
	sample      time.Duration
	limits      Limits
	conchd      string
	cellhostd   string
	hostLoad    loadFn // the quiet-host rule's load source; nil when not enforced
	group       string
	run         int
	voice       bool
	out         string
	label       string
	work        string
	keep        bool
	smoke       bool
	env         map[string]string
	maxInflight int
}

type envFlag map[string]string

func (e envFlag) String() string { return fmt.Sprint(map[string]string(e)) }
func (e envFlag) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	if !ok || k == "" {
		return fmt.Errorf("--env %q: want key=value", v)
	}
	e[k] = val
	return nil
}

func cmdRun(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfg := runConfig{env: map[string]string{}}
	fs.StringVar(&cfg.setup, "setup", "A", "A (N conchd) or C (cellhostd with N cells)")
	fs.IntVar(&cfg.communities, "communities", 10, "number of communities")
	scenario := fs.String("scenario", "chat", "idle, chat, mixed or noisy")
	members := fs.Int("members", 0, "members per community (0: the scenario's)")
	posters := fs.Int("posters", -1, "posters per community (-1: the scenario's)")
	scale := fs.Float64("scale", 1, "multiply every rate by this")
	fs.DurationVar(&cfg.duration, "duration", 10*time.Minute, "measured window")
	fs.DurationVar(&cfg.warmup, "warmup", 30*time.Second, "settle time after seeding, not measured")
	fs.DurationVar(&cfg.sample, "sample", time.Second, "process sampling period")
	fs.StringVar(&cfg.limits.BoxCPU, "box-cpu", "", "CPUQuota of the slice holding every server process (droplet: 200%)")
	fs.StringVar(&cfg.limits.BoxMem, "box-mem", "", "MemoryMax of that slice (droplet: 4G)")
	fs.StringVar(&cfg.limits.UnitCPU, "unit-cpu", "", "CPUQuota of each server process (B-11 staging class: 50%)")
	fs.StringVar(&cfg.limits.UnitMem, "unit-mem", "", "MemoryMax of each server process (B-11 staging class: 512M)")
	fs.StringVar(&cfg.conchd, "conchd", "", "conchd binary (setup A)")
	fs.StringVar(&cfg.cellhostd, "cellhostd", "", "cellhostd binary (setup C)")
	quiet := fs.Bool("quiet-host", false, "enforce the quiet-host protocol (needs --host-load-cmd)")
	hostLoadCmd := fs.String("host-load-cmd", os.Getenv("BENCH_HOST_LOAD_CMD"), "command, run outside this VM, that prints the HOST's 1-minute load average (a number or a /proc/loadavg line)")
	fs.StringVar(&cfg.group, "group", "", "the set of runs this one belongs to; the summary takes the median over a group's valid runs")
	fs.IntVar(&cfg.run, "run", 0, "this run's number in its group (1 to 3)")
	fs.BoolVar(&cfg.voice, "voice", false, "start the pinned LiveKit in Docker (e2e/internal/lkit) and drive voice joins")
	fs.StringVar(&cfg.out, "out", "bench-results", "directory for the JSON result")
	fs.StringVar(&cfg.label, "label", "", "result name (default: setup-scenario-N)")
	fs.StringVar(&cfg.work, "work", "", "parent of the temporary data directories (default: the system's)")
	fs.BoolVar(&cfg.keep, "keep", false, "keep the data directories and logs")
	fs.IntVar(&cfg.maxInflight, "max-inflight", 512, "requests the driver keeps in flight before it counts a tick as a failure")
	fs.Var(envFlag(cfg.env), "env", "key=value to record in the result's environment (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	mix, err := mixFor(*scenario)
	if err != nil {
		return err
	}
	if *members > 0 {
		mix.Members = *members
	}
	if *posters >= 0 {
		mix.Posters = *posters
	}
	cfg.mix = mix.scaled(*scale)
	if *quiet {
		if *hostLoadCmd == "" {
			return errors.New("--quiet-host needs --host-load-cmd (or BENCH_HOST_LOAD_CMD): the host's load cannot be read from inside the VM, so the rule cannot be checked")
		}
		cfg.hostLoad = cmdLoad(*hostLoadCmd)
	}
	r, err := runOnce(ctx, cfg)
	if r.Label != "" {
		if serr := writeSummary(os.Stdout, []Result{r}); serr != nil && err == nil {
			err = serr
		}
	}
	return err
}

// hostEnv describes the machine for the result.
func hostEnv(extra map[string]string) map[string]string {
	env := map[string]string{
		"go":        runtime.Version(),
		"cpus_seen": fmt.Sprint(runtime.NumCPU()),
		"sqlite":    "store.Open pragmas: journal_mode WAL, synchronous NORMAL, busy_timeout 5000, secure_delete on; setup A: cache_size, mmap_size and wal_autocheckpoint at SQLite defaults; setup C: store.DefaultCellOpenOptions (32 connections, cache 8 MiB, wal_autocheckpoint 1000 pages)",
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		env["kernel"] = strings.TrimSpace(string(b))
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if rest, ok := strings.CutPrefix(l, "MemTotal:"); ok {
				env["mem_total"] = strings.TrimSpace(rest)
			}
		}
	}
	if b, err := os.ReadFile("/proc/loadavg"); err == nil {
		env["loadavg_at_start"] = strings.TrimSpace(string(b))
	}
	for _, k := range []string{"GOMAXPROCS", "GOMEMLIMIT"} {
		v := os.Getenv(k)
		if v == "" {
			v = "unset (Go default; GOMAXPROCS follows the cgroup CPU limit since Go 1.25)"
		}
		env[k] = v
	}
	for k, v := range extra {
		env[k] = v
	}
	return env
}

// host is what lkit needs from this program (lkit.Host).
type host struct {
	dir     string
	mu      sync.Mutex
	cleanup []func()
	secrets []string
}

func (h *host) Mkdir(prefix string) (string, error) { return os.MkdirTemp(h.dir, prefix) }
func (h *host) OnCleanup(f func())                  { h.mu.Lock(); h.cleanup = append(h.cleanup, f); h.mu.Unlock() }
func (h *host) Secret(_, value string) {
	h.mu.Lock()
	h.secrets = append(h.secrets, value)
	h.mu.Unlock()
}
func (h *host) Say(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
func (h *host) Log(_, _ string)                {}
func (h *host) Redact(s string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, v := range h.secrets {
		s = strings.ReplaceAll(s, v, "[secret]")
	}
	return s
}
func (h *host) teardown() {
	h.mu.Lock()
	fs := h.cleanup
	h.cleanup = nil
	h.mu.Unlock()
	for i := len(fs) - 1; i >= 0; i-- {
		fs[i]()
	}
}

func runOnce(ctx context.Context, cfg runConfig) (Result, error) {
	if cfg.label == "" {
		cfg.label = fmt.Sprintf("%s-%s-n%d", cfg.setup, cfg.mix.Scenario, cfg.communities)
	}
	dir, err := os.MkdirTemp(cfg.work, "conch-bench-")
	if err != nil {
		return Result{}, err
	}
	if !cfg.keep {
		defer func() { _ = os.RemoveAll(dir) }()
	} else {
		fmt.Fprintf(os.Stderr, "bench: data and logs kept in %s\n", dir)
	}
	sl, err := newSlice(cfg.limits)
	if err != nil {
		return Result{}, err
	}
	defer sl.close()

	h := &host{dir: dir}
	defer h.teardown()
	var voice *voiceSettings
	if cfg.voice {
		srv, err := lkit.New(h, ctx, "conch-bench").StartLiveKit(ctx)
		if err != nil {
			return Result{}, fmt.Errorf("start LiveKit: %w", err)
		}
		voice = &voiceSettings{url: srv.WSURL, apiURL: srv.APIURL, key: srv.Key, secret: srv.Secret}
	}

	// The quiet-host gate: before anything is started, so a host that is not
	// quiet costs nothing and counts for nothing.
	var qm *quietMonitor
	if cfg.hostLoad != nil {
		qm = newQuietMonitor(cfg.hostLoad, quietInterval)
		if err := qm.gate(ctx); err != nil {
			return Result{}, err
		}
	}

	var t target
	switch cfg.setup {
	case "A":
		if cfg.conchd == "" {
			return Result{}, errors.New("setup A needs --conchd")
		}
		t = &setupA{conchd: cfg.conchd, dir: dir, n: cfg.communities, sl: sl, voice: voice}
	case "C":
		if cfg.cellhostd == "" {
			return Result{}, errors.New("setup C needs --cellhostd")
		}
		t = &setupC{cellhostd: cfg.cellhostd, dir: dir, n: cfg.communities, sl: sl, voice: voice}
	default:
		return Result{}, fmt.Errorf("--setup %q: want A or C", cfg.setup)
	}
	defer t.stop()

	fmt.Fprintf(os.Stderr, "bench: %s: starting setup %s with %d communities\n", cfg.label, cfg.setup, cfg.communities)
	coms, err := t.start(ctx)
	if err != nil {
		return Result{}, err
	}
	// Sockets outlive the measured window's context until the run ends.
	runCtx, endRun := context.WithCancel(ctx)
	defer endRun()
	endQ := func() {}
	if qm != nil {
		// Sampled from the gate to the end of the load, seeding and warm-up
		// included. A void run is cut short: it will not be counted.
		qm.onVoid = endRun
		var qctx context.Context
		qctx, endQ = context.WithCancel(runCtx)
		defer endQ()
		go qm.run(qctx)
	}
	rec := newRecorder(time.Now())
	fan := newFanout()
	fmt.Fprintf(os.Stderr, "bench: %s: seeding %d members per community\n", cfg.label, cfg.mix.Members)
	if err := seed(runCtx, t, coms, cfg.mix, rec, fan); err != nil {
		if qm != nil {
			// A void run is cut short, which fails its seeding: it is still
			// recorded, as void, so it is never mistaken for a missing run.
			endQ()
			if q := qm.finish(); q.Void {
				r := Result{Label: cfg.label, Setup: cfg.setup, Scenario: cfg.mix.Scenario, Communities: cfg.communities, Smoke: cfg.smoke,
					StartedAt: time.Now().UTC(), Limits: cfg.limits, Mix: cfg.mix, Env: hostEnv(cfg.env), Group: cfg.group, Run: cfg.run, Quiet: q,
					Notes: []string{"Void before the load began: " + q.VoidReason}}
				if werr := writeResult(cfg, r); werr != nil {
					return r, werr
				}
				return r, fmt.Errorf("%w: %s", errVoid, q.VoidReason)
			}
		}
		return Result{}, fmt.Errorf("seed: %w", err)
	}
	select {
	case <-ctx.Done():
		return Result{}, ctx.Err()
	case <-time.After(cfg.warmup):
	}

	start := time.Now()
	rec.reset(start)
	smp := startSampler(t.procs(), cfg.sample, func(p *proc) {
		rec.fail(p.name, "process", time.Now(), fmt.Errorf("%s exited; see its log", p.name))
	})
	loadCtx, endLoad := context.WithTimeout(runCtx, cfg.duration)
	d := &driver{t: t, rec: rec, fan: fan, inflight: make(chan struct{}, max(1, cfg.maxInflight)), voice: voice != nil, req: runCtx}
	fmt.Fprintf(os.Stderr, "bench: %s: load for %s\n", cfg.label, cfg.duration)
	wg := d.schedule(loadCtx, coms, cfg.mix)
	sweep := time.NewTicker(10 * time.Second)
loop:
	for {
		select {
		case <-loadCtx.Done():
			break loop
		case now := <-sweep.C:
			fan.sweep(now)
		}
	}
	sweep.Stop()
	elapsed := time.Since(start)
	procs, total := smp.finish()
	endLoad()
	endQ()
	waitTimeout(wg, 35*time.Second)

	ops, per, first, firstWhat, counters := rec.snapshot()
	counters["fanout_expected"] = fan.expected.Load()
	counters["fanout_received"] = fan.received.Load()
	r := Result{
		Label: cfg.label, Setup: cfg.setup, Scenario: cfg.mix.Scenario, Communities: cfg.communities, Smoke: cfg.smoke,
		StartedAt: start.UTC(), DurationS: round1(elapsed.Seconds()), Limits: cfg.limits, Mix: cfg.mix,
		Env: hostEnv(cfg.env), Ops: ops, PerCommunity: per, Counters: counters, Processes: procs, Total: total,
		FirstFailureS: first, FirstFailure: firstWhat,
	}
	r.Env["voice"] = fmt.Sprint(voice != nil)
	r.Group, r.Run = cfg.group, cfg.run
	if qm != nil {
		r.Quiet = qm.finish()
	}
	r.Notes = notes(cfg, voice != nil)
	if err := writeResult(cfg, r); err != nil {
		return r, err
	}
	if r.Quiet != nil && r.Quiet.Void {
		return r, fmt.Errorf("%w: %s", errVoid, r.Quiet.VoidReason)
	}
	return r, nil
}

// writeResult writes r as cfg.out/<label>.json.
func writeResult(cfg runConfig, r Result) error {
	if err := os.MkdirAll(cfg.out, 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(cfg.out, cfg.label+".json")
	if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "bench: %s: wrote %s\n", cfg.label, path)
	return nil
}

// notes are what a reader of a result must know about how it was made.
func notes(cfg runConfig, voice bool) []string {
	n := []string{
		"Setup C is the production cell host (internal/cellhost) behind the test-only e2e/internal/cellhostd, with no router and no identity plane (decision Q2). Its sign-in is each cell's own POST /c/<slug>/v1/login and its sign-out DELETE /c/<slug>/v1/credentials/current; the shared hash pool and per-cell admission are not wired until #3284 and #3285 merge.",
		"Not driven: uploads, reactions, read marks, screen share and LiveKit media. Voice joins are conchd's session issue only.",
	}
	if !voice {
		n = append(n, "Voice off: no LiveKit, so no voice joins.")
	}
	if cfg.hostLoad == nil && !cfg.smoke {
		n = append(n, "Quiet-host rule NOT enforced: this run cannot be counted for #3290.")
	}
	if cfg.smoke {
		n = append(n, "SMOKE CHECK ONLY: a shared, loaded development machine; not benchmark results.")
	}
	return n
}

func waitTimeout(wg *sync.WaitGroup, d time.Duration) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(d):
	}
}

// ------------------------------------------------------------------ smoke

// cmdSmoke builds conchd and cellhostd and runs both setups small and short on
// this machine, under the droplet's box limits when systemd-run can apply
// them. It proves the harness; its numbers are not results.
func cmdSmoke(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("smoke", flag.ContinueOnError)
	out := fs.String("out", "bench-smoke", "directory for results and summary.md")
	duration := fs.Duration("duration", 30*time.Second, "measured window per setup")
	n := fs.Int("communities", 2, "communities")
	noLimits := fs.Bool("no-limits", false, "do not apply the droplet's box limits")
	if err := fs.Parse(args); err != nil {
		return err
	}
	bin, err := os.MkdirTemp("", "conch-bench-bin-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(bin) }()
	conchd, cellhostd := filepath.Join(bin, "conchd"), filepath.Join(bin, "cellhostd")
	for out, pkg := range map[string]string{conchd: "./cmd/conchd", cellhostd: "./e2e/internal/cellhostd"} {
		cmd := exec.CommandContext(ctx, "go", "build", "-o", out, pkg) // #nosec G204 -- constant packages, an output path under our temp dir
		if o, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("go build %s: %w\n%s", pkg, err, o)
		}
	}
	limits := Limits{BoxCPU: "200%", BoxMem: "4G"}
	if *noLimits {
		limits = Limits{}
	} else if _, err := exec.LookPath("systemd-run"); err != nil {
		fmt.Fprintln(os.Stderr, "bench: no systemd-run; smoke runs without limits")
		limits = Limits{}
	}
	mix, _ := mixFor("chat")
	mix.Scenario = "smoke"
	mix.Members, mix.Posters = 5, 2
	mix = mix.scaled(2)
	var results []Result
	for _, setup := range []string{"A", "C"} {
		r, err := runOnce(ctx, runConfig{
			setup: setup, communities: *n, mix: mix, duration: *duration, warmup: 2 * time.Second, sample: time.Second,
			limits: limits, conchd: conchd, cellhostd: cellhostd, out: *out, smoke: true,
			label: "smoke-" + setup, env: map[string]string{}, maxInflight: 512,
		})
		if err != nil {
			return fmt.Errorf("smoke %s: %w", setup, err)
		}
		results = append(results, r)
	}
	f, err := os.Create(filepath.Join(*out, "summary.md")) // #nosec G304 -- the caller's output directory
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if err := writeSummary(f, results); err != nil {
		return err
	}
	return writeSummary(os.Stdout, results)
}

func cmdSummarize(args []string) error {
	fs := flag.NewFlagSet("summarize", flag.ContinueOnError)
	out := fs.String("out", "", "write the summary here (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	var results []Result
	for _, p := range fs.Args() {
		b, err := os.ReadFile(p) // #nosec G304 -- result files the caller names
		if err != nil {
			return err
		}
		var r Result
		if err := json.Unmarshal(b, &r); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		results = append(results, r)
	}
	sort.SliceStable(results, func(i, j int) bool { return results[i].Label < results[j].Label })
	if *out == "" {
		return writeSummary(os.Stdout, results)
	}
	f, err := os.Create(*out) // #nosec G304 -- the caller's output path
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return writeSummary(f, results)
}
