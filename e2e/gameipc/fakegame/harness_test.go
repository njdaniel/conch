//go:build windows && amd64

package main

import (
	"bufio"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/game"
	"github.com/njdaniel/conch/e2e/gameipc/winmem"
)

// What the fake game has to say, written from G-307 and from the README and not
// taken from the program: a word that is misspelt there has to show.
const (
	wordOK           = "OK"
	wordNeedConfig   = "NEEDCFG"
	wordNotConnected = "Not connected to TeamSpeak"
	wordPong         = "PONG"

	codeInputClosed     = 0
	codeQuestionTooLong = 4
)

// The H tests start the fake game and the test server as separate programs and
// see them only through their commands and records. TestMain builds both, unless
// the environment names them:
//
//	GAMEIPC_FAKEGAME, GAMEIPC_TESTSERVER   the two programs
//	GAMEIPC_RECORDS                        a folder that gets all their records
var fakegameExe, testserverExe string

func TestMain(m *testing.M) { os.Exit(testMain(m)) }

func testMain(m *testing.M) int {
	fakegameExe, testserverExe = os.Getenv("GAMEIPC_FAKEGAME"), os.Getenv("GAMEIPC_TESTSERVER")
	if fakegameExe == "" || testserverExe == "" {
		dir, err := os.MkdirTemp("", "gameipc")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer func() { _ = os.RemoveAll(dir) }()
		build := exec.Command("go", "build", "-o", dir+`\`, ".", "../testserver") // #nosec G204 -- the folder was made just now
		if out, err := build.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build the two programs: %v\n%s", err, out)
			return 1
		}
		fakegameExe, testserverExe = filepath.Join(dir, "fakegame.exe"), filepath.Join(dir, "testserver.exe")
	}
	watchComputer()
	return m.Run()
}

// patience is how long a test waits for a record that has to come.
const patience = 20 * time.Second

// line is one record, still as its program wrote it.
type line struct {
	T   string `json:"t"`
	ID  int64  `json:"id"`
	raw []byte
}

// program is one of the two programs.
type program struct {
	t     testing.TB
	name  string
	cmd   *exec.Cmd
	in    io.WriteCloser
	mu    sync.Mutex
	more  *sync.Cond
	lines []line
	read  map[string]int // for each kind, the records that into has gone past
	eof   bool
	id    int64
	code  int
	ended bool
}

func launch(t testing.TB, name, exe string, args ...string) *program {
	t.Helper()
	p := &program{t: t, name: name, read: map[string]int{}, cmd: exec.Command(exe, args...)} // #nosec G204 -- the two programs under test
	p.more = sync.NewCond(&p.mu)
	in, err := p.cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.in, p.cmd.Stderr = in, os.Stderr
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		r := bufio.NewReader(out)
		for {
			b, err := r.ReadBytes('\n')
			p.mu.Lock()
			if len(b) > 0 {
				l := line{raw: b}
				if bad := json.Unmarshal(b, &l); bad != nil {
					t.Errorf("%s wrote a line that isn't JSON: %s", name, b)
				}
				p.lines = append(p.lines, l)
			}
			p.eof = err != nil
			p.more.Broadcast()
			p.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		p.end()
		p.keepRecords()
	})
	return p
}

// keepRecords writes everything down if a folder is named, and shows the last
// records of a test that failed.
func (p *program) keepRecords() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.t.Failed() {
		p.t.Logf("%s: the last of %d records", p.name, len(p.lines))
		for _, l := range p.lines[max(0, len(p.lines)-12):] {
			p.t.Logf("  %.900s", l.raw)
		}
	}
	dir := os.Getenv("GAMEIPC_RECORDS")
	if dir == "" {
		return
	}
	var all []byte
	for _, l := range p.lines {
		all = append(all, l.raw...)
	}
	file := strings.NewReplacer("/", "_", " ", "_").Replace(p.t.Name()) + "." + p.name + ".jsonl"
	f, err := os.OpenFile(filepath.Join(dir, file), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) // #nosec G304 G703 -- the folder that the tester names
	if err != nil {
		p.t.Log(err)
		return
	}
	_, _ = f.Write(all)
	_ = f.Close()
}

// end closes the input and waits for the program. It returns its code.
func (p *program) end() int {
	if p.ended {
		return p.code
	}
	p.ended = true
	_ = p.in.Close()
	stuck := time.AfterFunc(patience, func() {
		p.t.Errorf("%s didn't end within %v and was ended by force", p.name, patience)
		_ = p.cmd.Process.Kill()
	})
	p.mu.Lock()
	for !p.eof {
		p.more.Wait()
	}
	p.mu.Unlock()
	_ = p.cmd.Wait()
	stuck.Stop()
	p.code = p.cmd.ProcessState.ExitCode()
	return p.code
}

type object map[string]any

func (p *program) send(c object) {
	p.t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		p.t.Fatal(err)
	}
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		p.t.Fatalf("%s doesn't take a command: %v", p.name, err)
	}
}

// wait returns the first record from the given one on that fits.
func (p *program) wait(from int, what string, fits func(line) bool) (line, int) {
	p.t.Helper()
	limit := time.Now().Add(patience)
	wake := time.AfterFunc(patience, func() {
		p.mu.Lock() // so that it can't come between the look and the wait below
		defer p.mu.Unlock()
		p.more.Broadcast()
	})
	defer wake.Stop()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := from; ; i++ {
		for i >= len(p.lines) {
			if p.eof || !time.Now().Before(limit) {
				p.t.Fatalf("%s wrote no record %s (ended: %v)", p.name, what, p.eof)
			}
			p.more.Wait()
		}
		if fits(p.lines[i]) {
			return p.lines[i], i
		}
	}
}

// into reads the next record of this kind and goes past it. Each kind is counted
// by itself, because the answer to go_on and the call that it frees can come in
// either order.
func into[R any](p *program, kind string) R {
	p.t.Helper()
	l, i := p.wait(p.read[kind], kind, func(l line) bool {
		if l.T == "error" && kind != "error" {
			p.t.Errorf("%s reports %s", p.name, l.raw)
		}
		return l.T == kind
	})
	p.read[kind] = i + 1
	return decode[R](p.t, l)
}

func decode[R any](t testing.TB, l line) R {
	t.Helper()
	var r R
	if err := json.Unmarshal(l.raw, &r); err != nil { // the times go into int64, never into a floating-point number
		t.Fatalf("%s: %v", l.raw, err)
	}
	return r
}

// fakeGame is the program under test.
type fakeGame struct{ *program }

func (g fakeGame) stopAt(step string) { g.send(object{"cmd": "stop_at", "step": step}) }
func (g fakeGame) goOn()              { g.send(object{"cmd": "go_on"}) }
func (g fakeGame) begin(text string) {
	g.send(object{"cmd": "call", "hex": hex.EncodeToString([]byte(text))})
}
func (g fakeGame) called() game.CallRecord {
	g.t.Helper()
	return into[game.CallRecord](g.program, "call")
}

func (g fakeGame) call(text string) game.CallRecord {
	g.t.Helper()
	g.begin(text)
	return g.called()
}

func (g fakeGame) stopped(step string) game.StopRecord {
	g.t.Helper()
	r := into[game.StopRecord](g.program, "stopped")
	if string(r.Step) != step {
		g.t.Errorf("stopped behind %s, want %s", r.Step, step)
	}
	return r
}

// serverRecord is what the test server writes. It is written from the README
// and not shared with that program.
type serverRecord struct {
	T         string   `json:"t"`
	AtNS      int64    `json:"at_ns"`
	BeginNS   int64    `json:"begin_ns"`
	UTC       int64    `json:"utc"`
	Error     string   `json:"error"`
	Existed   []string `json:"existed"`
	Outcome   string   `json:"outcome"`
	Signalled bool     `json:"signalled"`
	Released  int64    `json:"released_ns"`
	Kind      string   `json:"kind"`
	Place     int      `json:"place"`
	Length    int64    `json:"length"`
	Hex       string   `json:"hex"`
	Memory    struct {
		ViewBytes       int    `json:"view_bytes"`
		Count           int    `json:"count"`
		GameHeartbeat   int64  `json:"game_heartbeat"`
		ServerHeartbeat int64  `json:"server_heartbeat"`
		QuestionLength  uint32 `json:"question_length"`
		QuestionHex     string `json:"question_hex"`
		AnswerLength    uint32 `json:"answer_length"`
		AnswerHex       string `json:"answer_hex"`
	} `json:"memory"`
	Changed []struct {
		Field string `json:"field"`
		From  int    `json:"from"`
		To    int    `json:"to"`
	} `json:"changed"`
}

// testServer is the other side.
type testServer struct{ *program }

// give sends a command and returns how to wait for its record.
func (s testServer) give(hand, cmd string, more object) func() serverRecord {
	s.t.Helper()
	s.id++
	id := s.id
	c := object{"id": id, "hand": hand, "cmd": cmd}
	for k, v := range more {
		c[k] = v
	}
	s.send(c)
	return func() serverRecord {
		s.t.Helper()
		l, _ := s.wait(0, fmt.Sprintf("for command %d, %s", id, cmd), func(l line) bool { return l.ID == id && (l.T == cmd || l.T == "error") })
		r := decode[serverRecord](s.t, l)
		if r.T == "error" {
			s.t.Fatalf("test server: %s", r.Error)
		}
		return r
	}
}

// do carries out a command with the ordinary hand.
func (s testServer) do(cmd string, more object) serverRecord {
	s.t.Helper()
	return s.give("a", cmd, more)()
}

var allObjects = []string{"request_event", "answer_event", "lock", "memory"}

func (s testServer) create(what ...string) serverRecord {
	s.t.Helper()
	return s.do("create", object{"what": what})
}

// lockIs tries for the lock with a hand of its own and gives it back at once.
func (s testServer) lockIs(want string) {
	s.t.Helper()
	got := s.give("try", "lock", object{"wait_ms": 0})().Outcome
	if got != "timeout" {
		s.give("try", "unlock", nil)()
	}
	if got != want {
		s.t.Errorf("the lock is %q for the test server, want %q", got, want)
	}
}

func (s testServer) signalled(event string) bool {
	s.t.Helper()
	return s.do("event", object{"what": []string{event}, "do": "look"}).Signalled
}

func (s testServer) set(event string) {
	s.t.Helper()
	s.do("event", object{"what": []string{event}, "do": "set"})
}

func (s testServer) reset(event string) {
	s.t.Helper()
	s.do("event", object{"what": []string{event}, "do": "reset"})
}

// changed lists the fields that differ from the snapshot and takes a new one.
func (s testServer) changed() []string {
	s.t.Helper()
	fields := []string{}
	for _, c := range s.do("compare", object{"name": "s"}).Changed {
		fields = append(fields, c.Field)
	}
	s.do("snapshot", object{"name": "s"})
	return fields
}

func (s testServer) wantChanged(when string, want ...string) {
	s.t.Helper()
	got := s.changed()
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		s.t.Errorf("%s: changed %v, want %v", when, got, want)
	}
}

// newServer starts a test server. No object may exist yet: another test, or
// another program of this kind, would disturb this one.
func newServer(t testing.TB, args ...string) testServer {
	t.Helper()
	return testServer{launch(t, "testserver", testserverExe, args...)}
}

func newGame(t testing.TB, args ...string) fakeGame {
	t.Helper()
	return fakeGame{launch(t, "fakegame", fakegameExe, args...)}
}

// always is a server's heartbeat an hour ahead, which counts as alive.
var always = object{"server_age_ms": -3_600_000}

// both starts the two with all objects there, and the server alive for good.
func both(t testing.TB, args ...string) (testServer, fakeGame) {
	t.Helper()
	s := newServer(t)
	if r := s.create(allObjects...); len(r.Existed) > 0 {
		t.Fatalf("%v existed before the test; is another one running?", r.Existed)
	}
	s.do("write", always)
	return s, attachedGame(t, args...)
}

func attachedGame(t testing.TB, args ...string) fakeGame {
	t.Helper()
	g := newGame(t, args...)
	if a := into[game.AttachRecord](g.program, "attach"); !a.Attached || a.Call != 0 {
		t.Fatalf("the game isn't attached at its start: %+v", a)
	}
	return g
}

func wantResult(t testing.TB, c game.CallRecord, want string) {
	t.Helper()
	if c.Result == nil || *c.Result != want {
		got := "none"
		if c.Result != nil {
			got = fmt.Sprintf("%.80q", *c.Result)
		}
		t.Errorf("call %d has the result %s, want %.80q", c.Number, got, want)
	}
}

func stepNames(c game.CallRecord) string {
	names := make([]string, 0, len(c.Steps))
	for _, s := range c.Steps {
		names = append(names, string(s.Step))
	}
	return strings.Join(names, " ")
}

// at is the time of a step.
func at(t testing.TB, c game.CallRecord, step string) int64 {
	t.Helper()
	for _, s := range c.Steps {
		if string(s.Step) == step {
			return s.AtNS
		}
	}
	t.Fatalf("call %d has no step %s: %s", c.Number, step, stepNames(c))
	return 0
}

const ms = int64(time.Millisecond)

// The computer is watched by two threads of the tests that do nothing but sleep
// for a moment, again and again. If both programs had to stand still, so had
// they, and that is how a slow computer is told from a fake game that waits too
// long.
const (
	napMS     = 5
	oversleep = 40 * ms // a longer nap counts; Windows' ordinary timer is far below it
)

type nap struct{ begin, end int64 }

var naps struct {
	sync.Mutex
	long [2][]nap
}

func watchComputer() {
	for i := range naps.long {
		go func() {
			runtime.LockOSThread()
			for {
				begin := winmem.Clock()
				time.Sleep(napMS * time.Millisecond)
				if end := winmem.Clock(); end-begin > oversleep {
					naps.Lock()
					naps.long[i] = append(naps.long[i], nap{begin, end})
					naps.Unlock()
				}
			}
		}()
	}
}

// stoodStill is how long the computer let its threads wait between two moments.
func stoodStill(from, to int64) int64 {
	time.Sleep(8 * napMS * time.Millisecond) // a nap that is still going on gets its end, also if this sleep ends a tick too soon
	naps.Lock()
	defer naps.Unlock()
	most := int64(0)
	for _, thread := range naps.long {
		sum := int64(0)
		for _, n := range thread {
			sum += max(0, min(n.end, to)-max(n.begin, from))
		}
		most = max(most, sum)
	}
	return most
}

// tooLong judges a time that the fake game has recorded. Above its limit it is a
// mistake, unless the computer stood still so long meanwhile that this alone
// explains it: then the case is late. Either way there is nothing more to judge.
func tooLong(t *testing.T, late func(string, ...any), what string, begin, took, limit int64) bool {
	t.Helper()
	if took <= limit {
		return false
	}
	if still := stoodStill(begin, begin+took); took-still <= limit {
		late("%s took %d ns, want at most %d, but the computer stood still for %d ns", what, took, limit, still)
	} else {
		t.Errorf("%s took %d ns, want at most %d; the computer stood still for only %d ns", what, took, limit, still)
	}
	return true
}

// inTime runs a case in real time. If the records show that the computer or the
// test's own steps were too slow, the case calls late before it judges anything
// that depends on it, and is repeated. That is reported, and the limit stays
// (issue #3407). Any mistake fails at once, and so does the third try that is
// late.
func inTime(t *testing.T, name string, f func(t *testing.T, late func(format string, args ...any))) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		const tries = 3
		for n := 1; ; n++ {
			var reasons []string
			t.Run(fmt.Sprintf("try %d", n), func(t *testing.T) {
				f(t, func(format string, args ...any) { reasons = append(reasons, fmt.Sprintf(format, args...)) })
			})
			if t.Failed() || len(reasons) == 0 {
				return
			}
			t.Logf("TOO SLOW in try %d of %d: %s", n, tries, strings.Join(reasons, "; "))
			if n == tries {
				t.Errorf("the limits weren't kept in %d tries", tries)
				return
			}
		}
	})
}
