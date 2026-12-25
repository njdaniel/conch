package main

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync"
	"time"
)

// recorder collects every latency sample and every error of a run, by
// community and operation. It keeps all samples (a ten-minute run at the
// B-3 flood rate is about a million fan-out samples, a few megabytes), so
// percentiles are exact, not estimated.
type recorder struct {
	start time.Time

	mu        sync.Mutex
	samples   map[opKey][]time.Duration
	errors    map[opKey]int
	errSample map[opKey]string
	limited   map[opKey]int // 429s: a quota doing its job, not a failure
	firstFail time.Duration // since start; -1 when none
	firstWhat string
	counters  map[string]int64
}

type opKey struct {
	community string
	op        string
}

func newRecorder(start time.Time) *recorder {
	return &recorder{
		start: start, samples: map[opKey][]time.Duration{}, errors: map[opKey]int{},
		errSample: map[opKey]string{}, limited: map[opKey]int{}, firstFail: -1, counters: map[string]int64{},
	}
}

func (r *recorder) ok(community, op string, d time.Duration) {
	r.mu.Lock()
	k := opKey{community, op}
	r.samples[k] = append(r.samples[k], d)
	r.mu.Unlock()
}

func (r *recorder) fail(community, op string, at time.Time, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := opKey{community, op}
	r.errors[k]++
	if _, ok := r.errSample[k]; !ok {
		r.errSample[k] = err.Error()
	}
	if since := at.Sub(r.start); r.firstFail < 0 || since < r.firstFail {
		r.firstFail = since
		r.firstWhat = fmt.Sprintf("%s %s: %v", community, op, err)
	}
}

func (r *recorder) limit(community, op string) {
	r.mu.Lock()
	r.limited[opKey{community, op}]++
	r.mu.Unlock()
}

// OpStats is one operation's numbers.
type OpStats struct {
	Count       int     `json:"count"`
	Errors      int     `json:"errors"`
	RateLimited int     `json:"rate_limited,omitempty"`
	P50ms       float64 `json:"p50_ms"`
	P95ms       float64 `json:"p95_ms"`
	P99ms       float64 `json:"p99_ms"`
	Maxms       float64 `json:"max_ms"`
	FirstError  string  `json:"first_error,omitempty"`
}

// percentile is the nearest-rank percentile of sorted samples, in
// milliseconds; 0 with no samples.
func percentile(sorted []time.Duration, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p/100*float64(len(sorted)))) - 1
	rank = max(0, min(rank, len(sorted)-1))
	return float64(sorted[rank].Microseconds()) / 1000
}

func summarize(samples []time.Duration, errs, limited int, firstErr string) OpStats {
	s := append([]time.Duration(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	st := OpStats{Count: len(s), Errors: errs, RateLimited: limited, FirstError: firstErr}
	if len(s) > 0 {
		st.P50ms, st.P95ms, st.P99ms = percentile(s, 50), percentile(s, 95), percentile(s, 99)
		st.Maxms = float64(s[len(s)-1].Microseconds()) / 1000
	}
	return st
}

// snapshot turns what was recorded into the result's operation tables: all
// communities together, and each community alone.
func (r *recorder) snapshot() (all map[string]OpStats, per map[string]map[string]OpStats, first *float64, firstWhat string, counters map[string]int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	keys := map[opKey]bool{}
	for k := range r.samples {
		keys[k] = true
	}
	for k := range r.errors {
		keys[k] = true
	}
	for k := range r.limited {
		keys[k] = true
	}
	byOp := map[string][]time.Duration{}
	errByOp, limByOp := map[string]int{}, map[string]int{}
	firstByOp := map[string]string{}
	per = map[string]map[string]OpStats{}
	for k := range keys {
		if per[k.community] == nil {
			per[k.community] = map[string]OpStats{}
		}
		per[k.community][k.op] = summarize(r.samples[k], r.errors[k], r.limited[k], r.errSample[k])
		byOp[k.op] = append(byOp[k.op], r.samples[k]...)
		errByOp[k.op] += r.errors[k]
		limByOp[k.op] += r.limited[k]
		if firstByOp[k.op] == "" {
			firstByOp[k.op] = r.errSample[k]
		}
	}
	all = map[string]OpStats{}
	for op := range byOp {
		all[op] = summarize(byOp[op], errByOp[op], limByOp[op], firstByOp[op])
	}
	if r.firstFail >= 0 {
		v := r.firstFail.Seconds()
		first = &v
	}
	counters = map[string]int64{}
	for k, v := range r.counters {
		counters[k] = v
	}
	return all, per, first, r.firstWhat, counters
}

// Result is one run, as written to results/<label>.json.
type Result struct {
	Label         string                        `json:"label"`
	Setup         string                        `json:"setup"` // A or C
	Scenario      string                        `json:"scenario"`
	Communities   int                           `json:"communities"`
	Smoke         bool                          `json:"smoke"`
	StartedAt     time.Time                     `json:"started_at"`
	DurationS     float64                       `json:"duration_s"`
	Limits        Limits                        `json:"limits"`
	Mix           Mix                           `json:"mix"`
	Env           map[string]string             `json:"env"`
	Ops           map[string]OpStats            `json:"ops"`
	PerCommunity  map[string]map[string]OpStats `json:"per_community"`
	Counters      map[string]int64              `json:"counters"`
	Processes     []ProcStats                   `json:"processes"`
	Total         ProcStats                     `json:"total"`
	FirstFailureS *float64                      `json:"first_failure_s"`
	FirstFailure  string                        `json:"first_failure,omitempty"`
	Notes         []string                      `json:"notes,omitempty"`
	// Group and Run place the result in its set of runs for the quiet-host
	// protocol's median of 3; Quiet is that protocol's record (nil when it
	// was not enforced).
	Group string `json:"group,omitempty"`
	Run   int    `json:"run,omitempty"`
	Quiet *Quiet `json:"quiet,omitempty"`
}

// summaryOps are the operations the markdown summary shows, in order.
var summaryOps = []string{opPost, opFanout, opRead, opHeartbeat, opSignIn, opSignOut, opApprovalCreate, opApprovalDecide, opWhoami, opVoiceJoin}

// writeSummary renders results as the short markdown summary: one table of
// process cost and one of latencies, a row per run.
func writeSummary(w io.Writer, results []Result) error {
	var b strings.Builder
	smoke := false
	for _, r := range results {
		smoke = smoke || r.Smoke
	}
	b.WriteString("# Multi-community benchmark summary (#3206, #3282)\n\n")
	if smoke {
		b.WriteString("**SMOKE CHECK ONLY: not benchmark results.** Run on a shared, loaded development machine to prove the harness works.\n\n")
	}
	b.WriteString("## Cost\n\n")
	b.WriteString("| Run | Setup | N | Scenario | Limits | RSS max (MiB) | RSS avg (MiB) | CPU avg (%) | CPU max (%) | Errors | First failure (s) |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, r := range results {
		errs := 0
		for _, o := range r.Ops {
			errs += o.Errors
		}
		ff := "none"
		if r.FirstFailureS != nil {
			ff = fmt.Sprintf("%.1f", *r.FirstFailureS)
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %.1f | %.1f | %.1f | %.1f | %d | %s |\n",
			r.Label, r.Setup, r.Communities, r.Scenario, r.Limits.String(),
			float64(r.Total.RSSMaxKB)/1024, float64(r.Total.RSSAvgKB)/1024, r.Total.CPUAvgPct, r.Total.CPUMaxPct, errs, ff)
	}
	b.WriteString("\n## Latency, all communities (p50 / p95 / p99 ms, count)\n\n")
	b.WriteString("| Run |")
	for _, op := range summaryOps {
		b.WriteString(" " + op + " |")
	}
	b.WriteString("\n| --- |")
	for range summaryOps {
		b.WriteString(" --- |")
	}
	b.WriteString("\n")
	for _, r := range results {
		b.WriteString("| " + r.Label + " |")
		for _, op := range summaryOps {
			o, ok := r.Ops[op]
			if !ok || o.Count == 0 {
				b.WriteString(" - |")
				continue
			}
			fmt.Fprintf(&b, " %.1f / %.1f / %.1f (%d) |", o.P50ms, o.P95ms, o.P99ms, o.Count)
		}
		b.WriteString("\n")
	}
	writeQuiet(&b, results)
	var notes []string
	for _, r := range results {
		if r.FirstFailure != "" {
			notes = append(notes, fmt.Sprintf("- %s: first failure at %.1f s: %s", r.Label, *r.FirstFailureS, r.FirstFailure))
		}
	}
	if len(notes) > 0 {
		b.WriteString("\n## Failures\n\n" + strings.Join(notes, "\n") + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// reset forgets everything recorded so far (seeding, warm-up) and starts the
// measured window at start.
func (r *recorder) reset(start time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.start = start
	r.samples, r.errors, r.errSample, r.limited = map[opKey][]time.Duration{}, map[opKey]int{}, map[opKey]string{}, map[opKey]int{}
	r.firstFail, r.firstWhat = -1, ""
	r.counters = map[string]int64{}
}
