package main

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// The harness's unit tests need no network, no conchd and no systemd.

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestPercentile(t *testing.T) {
	hundred := make([]time.Duration, 100)
	for i := range hundred {
		hundred[i] = ms(i + 1)
	}
	tests := []struct {
		name    string
		samples []time.Duration
		p       float64
		want    float64
	}{
		{"empty", nil, 95, 0},
		{"one", []time.Duration{ms(7)}, 99, 7},
		{"p50 of 1..100", hundred, 50, 50},
		{"p95 of 1..100", hundred, 95, 95},
		{"p99 of 1..100", hundred, 99, 99},
		{"p100 of 1..100", hundred, 100, 100},
		{"p95 of two", []time.Duration{ms(1), ms(9)}, 95, 9},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := percentile(tt.samples, tt.p); got != tt.want {
				t.Errorf("percentile(%v) = %v, want %v", tt.p, got, tt.want)
			}
		})
	}
}

func TestRecorderSnapshot(t *testing.T) {
	start := time.Unix(1000, 0)
	r := newRecorder(start)
	r.ok("c00", opPost, ms(3))
	r.ok("c00", opPost, ms(1))
	r.ok("c01", opPost, ms(2))
	r.limit("c00", opSignIn)
	r.fail("c01", opRead, start.Add(9*time.Second), errors.New("late"))
	r.fail("c00", opRead, start.Add(4*time.Second), errors.New("early"))
	all, per, first, what, _ := r.snapshot()

	if got := all[opPost]; got.Count != 3 || got.P50ms != 2 || got.Maxms != 3 {
		t.Errorf("all post = %+v, want 3 samples, p50 2, max 3", got)
	}
	if got := per["c00"][opPost]; got.Count != 2 || got.P99ms != 3 {
		t.Errorf("c00 post = %+v", got)
	}
	if got := all[opRead]; got.Errors != 2 || got.Count != 0 {
		t.Errorf("all read = %+v, want 2 errors", got)
	}
	if got := all[opSignIn]; got.RateLimited != 1 || got.Errors != 0 {
		t.Errorf("a 429 must count as rate limited, not an error: %+v", got)
	}
	if first == nil || *first != 4 || !strings.Contains(what, "c00 read: early") {
		t.Errorf("first failure = %v %q, want the earliest (4 s, c00 read)", first, what)
	}

	r.reset(start.Add(time.Minute))
	all, _, first, _, _ = r.snapshot()
	if len(all) != 0 || first != nil {
		t.Errorf("after reset: %v %v, want nothing", all, first)
	}
}

func TestIsRateLimited(t *testing.T) {
	if !isRateLimited(&statusError{status: 429}) {
		t.Error("429 not rate limited")
	}
	if isRateLimited(&statusError{status: 500}) || isRateLimited(errors.New("x")) {
		t.Error("other errors rate limited")
	}
}

func TestParseStatCPU(t *testing.T) {
	tests := []struct {
		name    string
		stat    string
		want    int64
		wantErr bool
	}{
		// pid (comm) state ppid pgrp session tty tpgid flags minflt cminflt majflt cmajflt utime stime ...
		{"plain", "123 (conchd) S 1 123 123 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 12", 300, false},
		{"name with spaces and parens", "9 (a (b) c) R 1 9 9 0 -1 0 0 0 0 0 7 3 0 0", 10, false},
		{"no name", "123 conchd S", 0, true},
		{"short", "1 (x) S 1 2", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseStatCPU(tt.stat)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("parseStatCPU = %d, %v; want %d, err %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestParseStatusRSS(t *testing.T) {
	got, err := parseStatusRSS("Name:\tconchd\nVmPeak:\t  9000 kB\nVmRSS:\t  4321 kB\nThreads:\t9\n")
	if err != nil || got != 4321 {
		t.Errorf("parseStatusRSS = %d, %v; want 4321", got, err)
	}
	if _, err := parseStatusRSS("Name:\tx\n"); err == nil {
		t.Error("no VmRSS: want an error")
	}
}

func TestLimitsValidate(t *testing.T) {
	tests := []struct {
		l  Limits
		ok bool
	}{
		{Limits{}, true},
		{Limits{BoxCPU: "200%", BoxMem: "4G", UnitCPU: "50%", UnitMem: "512M"}, true},
		{Limits{BoxCPU: "200"}, false},
		{Limits{BoxCPU: "0%"}, false},
		{Limits{BoxMem: "4GB"}, false},
		{Limits{UnitMem: "G"}, false},
		{Limits{UnitMem: "1048576"}, true},
	}
	for _, tt := range tests {
		if err := tt.l.validate(); (err == nil) != tt.ok {
			t.Errorf("%+v validate = %v, want ok %v", tt.l, err, tt.ok)
		}
	}
}

func TestSliceWrap(t *testing.T) {
	var none *slice
	if bin, args := none.wrap("conchd", "serve"); bin != "conchd" || !slices.Equal(args, []string{"serve"}) {
		t.Errorf("no slice: %s %v", bin, args)
	}
	s := &slice{name: "conchbench-x.slice", limits: Limits{BoxCPU: "200%", UnitCPU: "50%", UnitMem: "512M"}}
	bin, args := s.wrap("/bin/conchd", "serve", "--data", "d")
	want := []string{"--user", "--scope", "--quiet", "--collect", "--slice=conchbench-x.slice",
		"-p", "CPUQuota=50%", "-p", "MemoryMax=512M", "-p", "MemorySwapMax=0", "--", "/bin/conchd", "serve", "--data", "d"}
	if bin != "systemd-run" || !slices.Equal(args, want) {
		t.Errorf("wrap = %s %v\nwant systemd-run %v", bin, args, want)
	}
	if got := s.boxProps(); !slices.Equal(got, []string{"CPUQuota=200%"}) {
		t.Errorf("boxProps = %v", got)
	}
}

func TestMixes(t *testing.T) {
	for _, s := range scenarios {
		m, err := mixFor(s)
		if err != nil || m.Scenario != s || m.Members != 20 {
			t.Errorf("mixFor(%s) = %+v, %v", s, m, err)
		}
	}
	if _, err := mixFor("nope"); err == nil {
		t.Error("unknown scenario: want an error")
	}
	idle, _ := mixFor("idle")
	if idle.Posters != 0 || idle.PostEvery != 0 || idle.SignInEvery != 0 {
		t.Errorf("idle has traffic: %+v", idle)
	}
	noisy, _ := mixFor("noisy")
	if noisy.FloodPostsPerSec != 100 {
		t.Errorf("noisy flood = %v, want 100/s (B-3)", noisy.FloodPostsPerSec)
	}
	chat, _ := mixFor("chat")
	if chat.Posters != 3 || chat.PostEvery.d() != 5*time.Second {
		t.Errorf("chat is not §8.3's 3 posters at 1 msg/5 s: %+v", chat)
	}
	double := noisy.scaled(2)
	if double.PostEvery.d() != 2500*time.Millisecond || double.FloodPostsPerSec != 200 || double.Members != 20 {
		t.Errorf("scaled(2) = %+v", double)
	}
	if same := chat.scaled(1); same != chat {
		t.Error("scaled(1) changed the mix")
	}
}

func TestDurationJSON(t *testing.T) {
	b, err := json.Marshal(Mix{PostEvery: Duration(1500 * time.Millisecond)})
	if err != nil || !strings.Contains(string(b), `"post_every_per_poster":"1.5s"`) {
		t.Fatalf("marshal = %s, %v", b, err)
	}
	var m Mix
	if err := json.Unmarshal(b, &m); err != nil || m.PostEvery.d() != 1500*time.Millisecond {
		t.Errorf("round trip = %+v, %v", m, err)
	}
}

func TestPerSecAndPhase(t *testing.T) {
	if perSec(0) != 0 || perSec(4) != 250*time.Millisecond {
		t.Errorf("perSec: %v %v", perSec(0), perSec(4))
	}
	for range 100 {
		if p := phase(time.Second); p < 0 || p >= time.Second {
			t.Fatalf("phase out of range: %v", p)
		}
	}
	if phase(0) != 0 {
		t.Error("phase(0) != 0")
	}
}

func TestNonceOf(t *testing.T) {
	tests := []struct {
		body string
		want string
		ok   bool
	}{
		{"bench abc123", "abc123", true},
		{"bench ", "", false},
		{"hello", "", false},
	}
	for _, tt := range tests {
		if got, ok := nonceOf(tt.body); got != tt.want || ok != tt.ok {
			t.Errorf("nonceOf(%q) = %q, %v", tt.body, got, ok)
		}
	}
}

func TestFanoutSweep(t *testing.T) {
	f := newFanout()
	now := time.Now()
	f.send("old", 1, now.Add(-2*time.Minute))
	f.send("new", 1, now)
	f.sweep(now)
	if _, ok := f.lookup("old"); ok {
		t.Error("a post older than a minute was kept")
	}
	if p, ok := f.lookup("new"); !ok || p.author != 1 {
		t.Error("a recent post was swept")
	}
}

func TestProcSeries(t *testing.T) {
	var p procSeries
	p.add(100, 0, false) // the first sample has no CPU interval
	p.add(300, 50, true)
	p.add(200, 150, true)
	st := p.stats("x", 7)
	if st.RSSMaxKB != 300 || st.RSSAvgKB != 200 || st.CPUAvgPct != 100 || st.CPUMaxPct != 150 {
		t.Errorf("stats = %+v", st)
	}
}

func TestWriteSummary(t *testing.T) {
	first := 12.5
	rs := []Result{
		{Label: "A-chat-n10", Setup: "A", Communities: 10, Scenario: "chat", Limits: Limits{BoxCPU: "200%", BoxMem: "4G"},
			Ops:   map[string]OpStats{opPost: {Count: 5, P50ms: 1, P95ms: 2, P99ms: 3}, opRead: {Errors: 2}},
			Total: ProcStats{RSSMaxKB: 2048, RSSAvgKB: 1024, CPUAvgPct: 30, CPUMaxPct: 90}, FirstFailureS: &first, FirstFailure: "c00 read: boom"},
		{Label: "C-chat-n10", Setup: "C", Communities: 10, Scenario: "chat", Smoke: true},
	}
	var b strings.Builder
	if err := writeSummary(&b, rs); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"SMOKE CHECK ONLY",
		"| A-chat-n10 | A | 10 | chat | box 200%/4G | 2.0 | 1.0 | 30.0 | 90.0 | 2 | 12.5 |",
		"| C-chat-n10 | C | 10 | chat | none |",
		" 1.0 / 2.0 / 3.0 (5) |",
		"first failure at 12.5 s: c00 read: boom",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("summary lacks %q:\n%s", want, out)
		}
	}
}
