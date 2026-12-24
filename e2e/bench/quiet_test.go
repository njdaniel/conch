package main

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseLoad(t *testing.T) {
	tests := []struct {
		name, in string
		want     float64
		bad      bool
	}{
		{"bare number", "0.42\n", 0.42, false},
		{"proc loadavg", "1.50 0.90 0.40 2/310 12345\n", 1.5, false},
		{"empty", "  \n", 0, true},
		{"words", "load: 1.0", 0, true},
		{"negative", "-1", 0, true},
		{"nan", "NaN", 0, true},
		{"inf", "+Inf", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseLoad(tt.in)
			if (err != nil) != tt.bad || got != tt.want {
				t.Errorf("parseLoad(%q) = %v, %v; want %v, error %v", tt.in, got, err, tt.want, tt.bad)
			}
		})
	}
}

func TestVoidReason(t *testing.T) {
	tests := []struct {
		name string
		s    LoadSample
		void bool
	}{
		{"idle", LoadSample{Host: 0.2}, false},
		{"at the limit", LoadSample{Host: 2.0}, false},
		{"over the limit", LoadSample{Host: 2.01}, true},
		{"unreadable fails closed", LoadSample{Err: "ssh: timeout"}, true},
		{"an unreadable VM load does not void", LoadSample{Host: 0.2}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := voidReason(tt.s) != ""; got != tt.void {
				t.Errorf("voidReason(%+v) void = %v, want %v", tt.s, got, tt.void)
			}
		})
	}
}

func fixedLoad(vals ...float64) loadFn {
	var i atomic.Int64
	return func(context.Context) (float64, error) {
		n := int(i.Add(1)) - 1
		return vals[min(n, len(vals)-1)], nil
	}
}

func TestGate(t *testing.T) {
	tests := []struct {
		name string
		src  loadFn
		ok   bool
	}{
		{"quiet", fixedLoad(0.99), true},
		{"at 1.0 is not below", fixedLoad(1.0), false},
		{"busy", fixedLoad(1.4), false},
		{"unreadable fails closed", func(context.Context) (float64, error) { return 0, errors.New("no route") }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := newQuietMonitor(tt.src, time.Second).gate(context.Background())
			if (err == nil) != tt.ok {
				t.Fatalf("gate = %v, want ok %v", err, tt.ok)
			}
			if err != nil && !errors.Is(err, errQuietGate) {
				t.Errorf("gate error %v is not errQuietGate", err)
			}
		})
	}
}

// TestMonitorVoidsAndEndsTheRun drives the sampler at a short interval over a
// host that goes busy: the run is void, its end is called once, and the
// samples (host and VM) are in the record.
func TestMonitorVoidsAndEndsTheRun(t *testing.T) {
	m := newQuietMonitor(fixedLoad(0.3, 0.5, 2.6, 0.1), 5*time.Millisecond)
	m.vm = func(context.Context) (float64, error) { return 0.7, nil }
	var ended atomic.Int64
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.onVoid = func() { ended.Add(1); cancel() }
	if err := m.gate(ctx); err != nil { // consumes 0.3
		t.Fatal(err)
	}
	m.run(ctx)
	q := m.finish()
	if !q.Void || !strings.Contains(q.VoidReason, "2.60 over 2.0") {
		t.Fatalf("void = %v %q, want void on 2.60", q.Void, q.VoidReason)
	}
	if ended.Load() != 1 {
		t.Errorf("onVoid called %d times, want 1", ended.Load())
	}
	if len(q.Samples) != 2 || q.Samples[0].VM == nil || *q.Samples[0].VM != 0.7 || q.MaxHost != 2.6 || q.PreRunHost != 0.3 {
		t.Errorf("record = %+v", q)
	}
}

func TestMonitorQuietRunStaysValid(t *testing.T) {
	m := newQuietMonitor(fixedLoad(0.2), 5*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	m.run(ctx)
	if q := m.finish(); q.Void || len(q.Samples) < 3 {
		t.Errorf("quiet run: %+v", q)
	}
}

func TestMedianFanoutP95(t *testing.T) {
	run := func(void bool, p95 float64) Result {
		return Result{
			PerCommunity: map[string]map[string]OpStats{"c01": {opFanout: {Count: 10, P95ms: p95}}},
			Quiet:        &Quiet{Void: void},
		}
	}
	got, valid := medianFanoutP95([]Result{run(false, 30), run(true, 900), run(false, 10), run(false, 20)})
	if valid != 3 || got["c01"] != 20 {
		t.Errorf("median = %v over %d valid runs, want 20 over 3 (the void run is never counted)", got, valid)
	}
	got, valid = medianFanoutP95([]Result{run(false, 10), run(false, 30)})
	if valid != 2 || got["c01"] != 20 {
		t.Errorf("even median = %v over %d", got, valid)
	}
}

func TestWriteSummaryQuiet(t *testing.T) {
	mk := func(label string, void bool) Result {
		return Result{Label: label, Group: "b3-C-n10", Quiet: &Quiet{Void: void, VoidReason: "host load 3.00 over 2.0 at 30 s", PreRunHost: 0.4, MaxHost: 1.1,
			Samples: []LoadSample{{}, {}}}}
	}
	var b strings.Builder
	if err := writeSummary(&b, []Result{mk("b3-C-n10-r1-a0", true), mk("b3-C-n10-r1-a1", false)}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"VOID: host load 3.00", "| valid |", "median of 1 valid runs (need 3)", "no pass or fail may be read"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("summary lacks %q:\n%s", want, b.String())
		}
	}
}

// TestSampleCutOffAtTheEndIsNotASample: a host-load command still running when
// the run ends fails with a cancelled context, which is not an unreadable
// load and must not void a good run.
func TestSampleCutOffAtTheEndIsNotASample(t *testing.T) {
	started := make(chan struct{})
	slow := func(ctx context.Context) (float64, error) {
		close(started)
		<-ctx.Done()
		return 0, ctx.Err()
	}
	m := newQuietMonitor(slow, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-started; cancel() }()
	m.sample(ctx)
	if q := m.finish(); q.Void || len(q.Samples) != 0 {
		t.Errorf("cut-off sample recorded: %+v", q)
	}
}

func TestUnreadableVMLoadIsNullAndDoesNotVoid(t *testing.T) {
	m := newQuietMonitor(fixedLoad(0.4), time.Hour)
	m.vm = func(context.Context) (float64, error) { return 0, errors.New("no /proc") }
	m.sample(context.Background())
	q := m.finish()
	if q.Void || len(q.Samples) != 1 || q.Samples[0].VM != nil {
		t.Errorf("record = %+v", q)
	}
}
