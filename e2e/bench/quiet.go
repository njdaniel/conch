package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The quiet-host protocol of docs/design/multi-community/10-p2-cells.md part
// E (decision Q3), which B-3's rerun (#3290) is judged under:
//
//   - the host's 1-minute load average is below quietStartBelow before each
//     run, or the run does not start;
//   - host load is sampled every quietInterval for the whole run (per-minute
//     sampling missed bursts in the early rerun of 2026-12-23);
//   - a run is void if load goes over quietVoidAbove at any sample, and a
//     void run is never counted;
//   - 3 runs per setup, passed on the median of the valid ones.
//
// "The host" is the machine the VM runs on, not the VM. The harness runs
// inside the VM, so it cannot read the host's load itself: the operator gives
// it a command (--host-load-cmd) that prints the host's load, run outside the
// VM (for example over ssh). The VM's own load is recorded beside it. A
// sample that cannot be taken counts as a void sample: the rule fails closed.
const (
	quietStartBelow = 1.0
	quietVoidAbove  = 2.0
	quietInterval   = 15 * time.Second
	quietRuns       = 3
)

// LoadSample is one reading of the load, taken at the same moment on the host
// and in the VM.
type LoadSample struct {
	AtS  float64  `json:"at_s"`            // since the gate
	Host float64  `json:"host_load1"`      // the machine hosting the VM
	VM   *float64 `json:"vm_load1"`        // this machine
	Err  string   `json:"error,omitempty"` // why the host's could not be read
}

// Quiet is the quiet-host record of one run, in its result.
type Quiet struct {
	Enforced   bool         `json:"enforced"`
	StartBelow float64      `json:"start_below"`
	VoidAbove  float64      `json:"void_above"`
	IntervalS  float64      `json:"interval_s"`
	PreRunHost float64      `json:"pre_run_host_load1"`
	MaxHost    float64      `json:"max_host_load1"`
	Samples    []LoadSample `json:"samples"`
	Void       bool         `json:"void"`
	VoidReason string       `json:"void_reason,omitempty"`
}

// loadFn reads a 1-minute load average.
type loadFn func(ctx context.Context) (float64, error)

// parseLoad reads a load average from a command's output: a bare number, or a
// /proc/loadavg line, whose first field is the 1-minute average.
func parseLoad(out string) (float64, error) {
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, errors.New("empty load output")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("load output %q: want a load average", f[0])
	}
	return v, nil
}

// vmLoad is this machine's load.
func vmLoad(context.Context) (float64, error) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, err
	}
	return parseLoad(string(b))
}

// cmdLoad runs command with sh -c, outside this VM by whatever it does, and
// reads its output. The command is the operator's own; its text is not
// recorded in the result, which may be shared.
func cmdLoad(command string) loadFn {
	return func(ctx context.Context) (float64, error) {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "sh", "-c", command).Output() // #nosec G204 G702 -- the operator's own --host-load-cmd
		if err != nil {
			return 0, fmt.Errorf("host load command failed: %w", err)
		}
		return parseLoad(string(out))
	}
}

// errQuietGate is the refusal to start a run on a host that is not quiet. The
// run did not happen: nothing is counted and the caller waits and tries again.
var errQuietGate = errors.New("host is not quiet")

// errVoid is a run that finished (or was cut short) void.
var errVoid = errors.New("run is void")

// voidReason says why a sample voids a run, or "" when it does not.
func voidReason(s LoadSample) string {
	switch {
	case s.Err != "":
		return fmt.Sprintf("host load could not be read at %.0f s: %s", s.AtS, s.Err)
	case s.Host > quietVoidAbove:
		return fmt.Sprintf("host load %.2f over %.1f at %.0f s", s.Host, quietVoidAbove, s.AtS)
	}
	return ""
}

// quietMonitor enforces the protocol for one run.
type quietMonitor struct {
	host, vm loadFn
	interval time.Duration
	onVoid   func() // ends the run early; may be nil

	mu    sync.Mutex
	start time.Time
	q     Quiet
}

func newQuietMonitor(host loadFn, interval time.Duration) *quietMonitor {
	return &quietMonitor{
		host: host, vm: vmLoad, interval: interval,
		q: Quiet{Enforced: true, StartBelow: quietStartBelow, VoidAbove: quietVoidAbove, IntervalS: interval.Seconds()},
	}
}

// gate is the check before a run: the host's load is below quietStartBelow.
// An unreadable load fails closed.
func (m *quietMonitor) gate(ctx context.Context) error {
	v, err := m.host(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errQuietGate, err)
	}
	if !(v < quietStartBelow) {
		return fmt.Errorf("%w: host load %.2f is not below %.1f", errQuietGate, v, quietStartBelow)
	}
	m.mu.Lock()
	m.start, m.q.PreRunHost = time.Now(), v
	m.mu.Unlock()
	return nil
}

// sample takes one reading and voids the run when it calls for it.
func (m *quietMonitor) sample(ctx context.Context) {
	s := LoadSample{AtS: round1(time.Since(m.start).Seconds())}
	if v, err := m.host(ctx); err != nil {
		s.Err = err.Error()
	} else {
		s.Host = v
	}
	if v, err := m.vm(ctx); err == nil {
		s.VM = &v // an unreadable VM load stays null, and never voids
	}
	// A reading cut off by the end of the run (the context was cancelled
	// while the command was in flight) is not a sample.
	if ctx.Err() != nil {
		return
	}
	m.record(s)
}

// record adds a sample and applies the void rule. A run once void stays void.
func (m *quietMonitor) record(s LoadSample) {
	m.mu.Lock()
	m.q.Samples = append(m.q.Samples, s)
	m.q.MaxHost = max(m.q.MaxHost, s.Host)
	newlyVoid := false
	if why := voidReason(s); why != "" && !m.q.Void {
		m.q.Void, m.q.VoidReason, newlyVoid = true, why, true
	}
	cb := m.onVoid
	m.mu.Unlock()
	if newlyVoid && cb != nil {
		cb()
	}
}

// run samples every interval until ctx ends, starting with one reading now.
func (m *quietMonitor) run(ctx context.Context) {
	m.sample(ctx)
	t := time.NewTicker(m.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.sample(ctx)
		}
	}
}

// finish is the record, for the result.
func (m *quietMonitor) finish() *Quiet {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.q
	q.Samples = append([]LoadSample(nil), m.q.Samples...)
	return &q
}

// median is the median of v (the mean of the middle two when even), 0 when
// empty.
func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if n := len(s); n%2 == 0 {
		return (s[n/2-1] + s[n/2]) / 2
	}
	return s[len(s)/2]
}

// medianFanoutP95 is, for each community, the median over the valid (not
// void) results of rs of its fan-out p95 in ms, and how many valid results
// there were. Void results are never counted.
func medianFanoutP95(rs []Result) (byCommunity map[string]float64, valid int) {
	per := map[string][]float64{}
	for _, r := range rs {
		if r.Quiet != nil && r.Quiet.Void {
			continue
		}
		valid++
		for com, ops := range r.PerCommunity {
			if o, ok := ops[opFanout]; ok && o.Count > 0 {
				per[com] = append(per[com], o.P95ms)
			}
		}
	}
	byCommunity = map[string]float64{}
	for com, v := range per {
		byCommunity[com] = median(v)
	}
	return byCommunity, valid
}

// writeQuiet adds the quiet-host sections to the summary: each run's load
// and verdict, and for each group of runs the median of its valid runs'
// per-community fan-out p95.
func writeQuiet(b *strings.Builder, results []Result) {
	seen := false
	for _, r := range results {
		seen = seen || r.Quiet != nil
	}
	if !seen {
		return
	}
	b.WriteString("\n## Quiet host\n\n")
	b.WriteString("| Run | Group | Pre-run host load | Max host load | Samples | Verdict |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range results {
		q := r.Quiet
		if q == nil {
			fmt.Fprintf(b, "| %s | %s | - | - | 0 | not enforced |\n", r.Label, orNone(r.Group))
			continue
		}
		verdict := "valid"
		if q.Void {
			verdict = "VOID: " + q.VoidReason
		}
		fmt.Fprintf(b, "| %s | %s | %.2f | %.2f | %d | %s |\n", r.Label, orNone(r.Group), q.PreRunHost, q.MaxHost, len(q.Samples), verdict)
	}
	groups := map[string][]Result{}
	var order []string
	for _, r := range results {
		if r.Group == "" {
			continue
		}
		if _, ok := groups[r.Group]; !ok {
			order = append(order, r.Group)
		}
		groups[r.Group] = append(groups[r.Group], r)
	}
	for _, g := range order {
		med, valid := medianFanoutP95(groups[g])
		fmt.Fprintf(b, "\n### %s: median of %d valid runs (need %d), fan-out p95 ms per community\n\n", g, valid, quietRuns)
		if valid < quietRuns {
			b.WriteString("Not enough valid runs: no pass or fail may be read from this group.\n\n")
		}
		coms := make([]string, 0, len(med))
		for c := range med {
			coms = append(coms, c)
		}
		sort.Strings(coms)
		for _, c := range coms {
			fmt.Fprintf(b, "- %s: %.1f\n", c, med[c])
		}
	}
}
