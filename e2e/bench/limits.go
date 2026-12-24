package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Limits are the cgroup limits a run's server processes live under. The box
// limits stand for the machine: every server process of the run shares one
// systemd slice with that CPU quota and memory cap. The unit limits are the
// per-process ones of a systemd unit (B-11's staging class is
// MemoryMax=512M, CPUQuota=50% per conchd@ unit). Empty means no limit.
type Limits struct {
	BoxCPU  string `json:"box_cpu,omitempty"`  // e.g. "200%": two vCPUs
	BoxMem  string `json:"box_mem,omitempty"`  // e.g. "4G"
	UnitCPU string `json:"unit_cpu,omitempty"` // per server process
	UnitMem string `json:"unit_mem,omitempty"`
}

func (l Limits) active() bool {
	return l.BoxCPU != "" || l.BoxMem != "" || l.UnitCPU != "" || l.UnitMem != ""
}

// String is the limits as the summary shows them.
func (l Limits) String() string {
	var parts []string
	if l.BoxCPU != "" || l.BoxMem != "" {
		parts = append(parts, "box "+orNone(l.BoxCPU)+"/"+orNone(l.BoxMem))
	}
	if l.UnitCPU != "" || l.UnitMem != "" {
		parts = append(parts, "unit "+orNone(l.UnitCPU)+"/"+orNone(l.UnitMem))
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}

func orNone(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// validQuota accepts what CPUQuota takes: a positive whole percentage.
func validQuota(s string) error {
	if s == "" {
		return nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "%"))
	if err != nil || !strings.HasSuffix(s, "%") || n <= 0 {
		return fmt.Errorf("CPU quota %q: want a percentage such as 200%%", s)
	}
	return nil
}

// validMem accepts a byte count with an optional K, M, G suffix.
func validMem(s string) error {
	if s == "" {
		return nil
	}
	t := strings.TrimRight(s, "KMG")
	if n, err := strconv.ParseUint(t, 10, 64); err != nil || n == 0 || len(s)-len(t) > 1 {
		return fmt.Errorf("memory limit %q: want a size such as 512M or 4G", s)
	}
	return nil
}

func (l Limits) validate() error {
	return errors.Join(validQuota(l.BoxCPU), validQuota(l.UnitCPU), validMem(l.BoxMem), validMem(l.UnitMem))
}

// slice is the systemd user slice a run's servers live in, when it has
// limits. It is made with set-property --runtime and reverted at the end, so
// nothing outlives the run.
type slice struct {
	name   string
	limits Limits
}

func newSlice(l Limits) (*slice, error) {
	if !l.active() {
		return nil, nil
	}
	if err := l.validate(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return nil, errors.New("limits need systemd-run (a systemd user session with cpu and memory delegated)")
	}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	s := &slice{name: "conchbench-" + hex.EncodeToString(b) + ".slice", limits: l}
	if props := s.boxProps(); len(props) > 0 {
		args := append([]string{"--user", "set-property", "--runtime", s.name}, props...)
		if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil { // #nosec G204 -- constant command, validated values
			return nil, fmt.Errorf("systemctl set-property %s: %w: %s", s.name, err, bytes.TrimSpace(out))
		}
	}
	return s, nil
}

func (s *slice) boxProps() []string {
	var p []string
	if s.limits.BoxCPU != "" {
		p = append(p, "CPUQuota="+s.limits.BoxCPU)
	}
	if s.limits.BoxMem != "" {
		p = append(p, "MemoryMax="+s.limits.BoxMem, "MemorySwapMax=0")
	}
	return p
}

// wrap returns the command line that runs bin under the slice, with the unit
// limits on its own scope. systemd-run --scope execs bin itself, so the
// process id is bin's.
func (s *slice) wrap(bin string, args ...string) (string, []string) {
	if s == nil {
		return bin, args
	}
	w := []string{"--user", "--scope", "--quiet", "--collect", "--slice=" + s.name}
	if s.limits.UnitCPU != "" {
		w = append(w, "-p", "CPUQuota="+s.limits.UnitCPU)
	}
	if s.limits.UnitMem != "" {
		w = append(w, "-p", "MemoryMax="+s.limits.UnitMem, "-p", "MemorySwapMax=0")
	}
	w = append(w, "--", bin)
	return "systemd-run", append(w, args...)
}

// close stops whatever is left in the slice and removes its properties.
func (s *slice) close() {
	if s == nil {
		return
	}
	_ = exec.Command("systemctl", "--user", "stop", s.name).Run()   // #nosec G204 -- constant command
	_ = exec.Command("systemctl", "--user", "revert", s.name).Run() // #nosec G204 -- constant command
}

// ------------------------------------------------------------ process stats

// ProcStats is one server process's cost over the measured window.
type ProcStats struct {
	Name      string  `json:"name"`
	PID       int     `json:"pid,omitempty"`
	RSSMaxKB  int64   `json:"rss_max_kb"`
	RSSAvgKB  int64   `json:"rss_avg_kb"`
	CPUAvgPct float64 `json:"cpu_avg_pct"` // 100 = one CPU
	CPUMaxPct float64 `json:"cpu_max_pct"` // the busiest sample interval
	Exited    bool    `json:"exited,omitempty"`
}

// clockTicks is USER_HZ, the unit of utime and stime in /proc/<pid>/stat. It
// is 100 on every Linux the harness runs on.
const clockTicks = 100

// parseStatCPU returns utime+stime, in clock ticks, from the text of
// /proc/<pid>/stat. The command name may hold spaces and parentheses, so the
// fields are counted from the last ')'.
func parseStatCPU(stat string) (int64, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, errors.New("stat: no command name")
	}
	f := strings.Fields(stat[i+1:])
	// After the name: state is field 3, utime 14, stime 15 (1-based, of the
	// whole line), so 11 and 12 here (0-based).
	if len(f) < 13 {
		return 0, errors.New("stat: too few fields")
	}
	u, err1 := strconv.ParseInt(f[11], 10, 64)
	s, err2 := strconv.ParseInt(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, errors.New("stat: bad utime or stime")
	}
	return u + s, nil
}

// parseStatusRSS returns VmRSS, in KiB, from the text of /proc/<pid>/status.
func parseStatusRSS(status string) (int64, error) {
	for _, line := range strings.Split(status, "\n") {
		if rest, ok := strings.CutPrefix(line, "VmRSS:"); ok {
			f := strings.Fields(rest)
			if len(f) == 0 {
				break
			}
			return strconv.ParseInt(f[0], 10, 64)
		}
	}
	return 0, errors.New("status: no VmRSS")
}

func readProc(pid int) (cpuTicks, rssKB int64, err error) {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, err
	}
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, err
	}
	if cpuTicks, err = parseStatCPU(string(stat)); err != nil {
		return 0, 0, err
	}
	rssKB, err = parseStatusRSS(string(status))
	return cpuTicks, rssKB, err
}

// sampler reads every server process once a period.
type sampler struct {
	procs  []*proc
	period time.Duration

	mu     sync.Mutex
	series map[int]*procSeries
	total  procSeries
	stop   chan struct{}
	done   chan struct{}
}

type procSeries struct {
	n              int
	rssSum, rssMax int64
	cpuSum, cpuMax float64
	lastTicks      int64
	haveLast       bool
	exited         bool
}

func (p *procSeries) add(rss int64, cpu float64, haveCPU bool) {
	p.n++
	p.rssSum += rss
	p.rssMax = max(p.rssMax, rss)
	if haveCPU {
		p.cpuSum += cpu
		p.cpuMax = max(p.cpuMax, cpu)
	}
}

func (p *procSeries) stats(name string, pid int) ProcStats {
	st := ProcStats{Name: name, PID: pid, RSSMaxKB: p.rssMax, CPUMaxPct: round1(p.cpuMax), Exited: p.exited}
	if p.n > 0 {
		st.RSSAvgKB = p.rssSum / int64(p.n)
	}
	if p.n > 1 {
		st.CPUAvgPct = round1(p.cpuSum / float64(p.n-1))
	}
	return st
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }

func startSampler(procs []*proc, period time.Duration, onExit func(*proc)) *sampler {
	s := &sampler{procs: procs, period: period, series: map[int]*procSeries{}, stop: make(chan struct{}), done: make(chan struct{})}
	for _, p := range procs {
		s.series[p.pid()] = &procSeries{}
	}
	go func() {
		defer close(s.done)
		t := time.NewTicker(period)
		defer t.Stop()
		s.sample(onExit)
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				s.sample(onExit)
			}
		}
	}()
	return s
}

func (s *sampler) sample(onExit func(*proc)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var rssTotal int64
	var cpuTotal float64
	haveAll := true
	for _, p := range s.procs {
		ps := s.series[p.pid()]
		if ps.exited {
			continue
		}
		ticks, rss, err := readProc(p.pid())
		if err != nil || p.exited() {
			ps.exited = true
			if onExit != nil {
				onExit(p)
			}
			continue
		}
		cpu, have := 0.0, ps.haveLast
		if have {
			cpu = float64(ticks-ps.lastTicks) / clockTicks / s.period.Seconds() * 100
		}
		ps.lastTicks, ps.haveLast = ticks, true
		ps.add(rss, cpu, have)
		rssTotal += rss
		cpuTotal += cpu
		haveAll = haveAll && have
	}
	s.total.add(rssTotal, cpuTotal, haveAll)
}

func (s *sampler) finish() ([]ProcStats, ProcStats) {
	close(s.stop)
	<-s.done
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ProcStats
	for _, p := range s.procs {
		out = append(out, s.series[p.pid()].stats(p.name, p.pid()))
	}
	return out, s.total.stats("total", 0)
}
