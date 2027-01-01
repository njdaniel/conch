package game

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/layout"
)

// sim stands in for Windows. Its lock belongs to a thread, can be taken again
// by its owner and can be left behind, as Windows' can.
type sim struct {
	mu      sync.Mutex
	changed *sync.Cond
	start   time.Time
	slow    bool              // the shared clock is behind Go's
	missing map[string]uint32 // the error number with which an object can't be opened
	opened  []string          // what the game has opened, with its rights
	mapErr  uint32
	waitErr uint32 // the error number with which every wait for the lock fails

	request, answer *simEvent
	owner, depth    int
	left            bool // the owner ended without giving it back
	memory          []byte
	log             []string // what the game did, in order
}

const simBytes = 622_592 // the size, up to the end of its last page

func newSim() *sim {
	s := &sim{start: time.Now(), missing: map[string]uint32{}, memory: make([]byte, simBytes)}
	s.changed = sync.NewCond(&s.mu)
	s.request, s.answer = &simEvent{s: s, name: "request"}, &simEvent{s: s, name: "answer"}
	return s
}

type simError uint32

func (e simError) Error() string       { return fmt.Sprintf("simulated error %d", uint32(e)) }
func (e simError) ErrorNumber() uint32 { return uint32(e) }
func (e simError) Message() string     { return e.Error() }

func (s *sim) open(name string, rights uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opened = append(s.opened, fmt.Sprintf("%s %#x", name, rights))
	if n := s.missing[name]; n != 0 {
		return simError(n)
	}
	return nil
}

func (s *sim) setMissing(name string, number uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.missing[name] = number
}

func (s *sim) OpenEvent(name string, rights uint32) (Event, error) {
	if err := s.open(name, rights); err != nil {
		return nil, err
	}
	if name == layout.RequestEvent {
		return s.request, nil
	}
	return s.answer, nil
}

func (s *sim) OpenLock(name string, rights uint32) (Lock, error) {
	if err := s.open(name, rights); err != nil {
		return nil, err
	}
	return simLock{s}, nil
}

func (s *sim) OpenMemory(name string, rights uint32) (Section, error) {
	if err := s.open(name, rights); err != nil {
		return nil, err
	}
	return simSection{s}, nil
}

func (s *sim) SignalAndWait(signal, wait Event, ms uint32) (bool, error) {
	a, b := signal.(*simEvent), wait.(*simEvent)
	s.mu.Lock()
	defer s.mu.Unlock()
	a.on = true
	s.log = append(s.log, "signal "+a.name+" and wait "+b.name)
	s.changed.Broadcast()
	return s.until(ms, func() bool { return b.on }), nil
}

// until waits with s.mu held.
func (s *sim) until(ms uint32, ready func() bool) bool {
	end := time.Now().Add(time.Duration(ms) * time.Millisecond)
	t := time.AfterFunc(time.Until(end), func() {
		s.mu.Lock() // so that it can't come between the look and the wait below
		defer s.mu.Unlock()
		s.changed.Broadcast()
	})
	defer t.Stop()
	for !ready() {
		if !time.Now().Before(end) {
			return false
		}
		s.changed.Wait()
	}
	return true
}

// Clock is the shared clock. On Windows Go's timers follow another one, and by
// this one they can end too soon. With slow they always do, by a tenth.
func (s *sim) Clock() int64 {
	ns := int64(time.Since(s.start))
	if s.slow {
		ns -= ns / 10
	}
	return ns
}

func (s *sim) FileTime() int64 { return time.Now().UnixNano()/100 + unixEpoch }
func (s *sim) BothClocks() (clock, fileTime int64) {
	return s.Clock(), s.FileTime()
}

type simEvent struct {
	s    *sim
	name string
	on   bool
}

func (e *simEvent) set(on bool, what string) error {
	e.s.mu.Lock()
	defer e.s.mu.Unlock()
	e.on = on
	e.s.log = append(e.s.log, what+" "+e.name)
	e.s.changed.Broadcast()
	return nil
}
func (e *simEvent) Set() error   { return e.set(true, "signal") }
func (e *simEvent) Reset() error { return e.set(false, "reset") }

type simLock struct{ s *sim }

func (l simLock) Wait(ms uint32) (Grant, error) {
	s, me := l.s, threadID()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waitErr != 0 {
		return TimedOut, simError(s.waitErr)
	}
	if !s.until(ms, func() bool { return s.owner == 0 || s.owner == me || s.left }) {
		return TimedOut, nil
	}
	if s.left {
		s.left, s.owner, s.depth = false, me, 1
		return Abandoned, nil
	}
	s.owner = me
	s.depth++
	return Granted, nil
}

func (l simLock) Release() error {
	s := l.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owner != threadID() {
		return errors.New("the lock belongs to another thread")
	}
	if s.depth--; s.depth == 0 {
		s.owner = 0
	}
	s.changed.Broadcast()
	return nil
}

type simSection struct{ s *sim }

func (x simSection) Close() error {
	x.s.mu.Lock()
	defer x.s.mu.Unlock()
	x.s.log = append(x.s.log, "close memory")
	return nil
}

func (x simSection) Map(rights uint32, size int) (Memory, error) {
	x.s.mu.Lock()
	defer x.s.mu.Unlock()
	x.s.opened = append(x.s.opened, fmt.Sprintf("map %#x %d", rights, size))
	if x.s.mapErr != 0 {
		return nil, simError(x.s.mapErr)
	}
	return simMemory(x), nil
}

// simMemory is the memory. Its methods hold the simulation's own mutex, so the
// race detector stays quiet where the real programs share memory on purpose.
type simMemory struct{ s *sim }

func (m simMemory) Read(dst []byte, pos int) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	copy(dst, m.s.memory[pos:pos+len(dst)])
}

func (m simMemory) Write(pos int, src []byte) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	copy(m.s.memory[pos:pos+len(src)], src)
}

func (m simMemory) number(pos, n int) []byte {
	b := make([]byte, n)
	m.Read(b, pos)
	return b
}

func (m simMemory) Load8(pos int) uint8   { return m.number(pos, 1)[0] }
func (m simMemory) Load16(pos int) uint16 { return binary.LittleEndian.Uint16(m.number(pos, 2)) }
func (m simMemory) Load32(pos int) uint32 { return binary.LittleEndian.Uint32(m.number(pos, 4)) }
func (m simMemory) Load64(pos int) int64 {
	return int64(binary.LittleEndian.Uint64(m.number(pos, 8))) // #nosec G115 -- the same 64 bits, read with a sign
}
func (m simMemory) Store16(pos int, x uint16) {
	m.Write(pos, binary.LittleEndian.AppendUint16(nil, x))
}
func (m simMemory) Store32(pos int, x uint32) {
	m.Write(pos, binary.LittleEndian.AppendUint32(nil, x))
}
func (m simMemory) Store64(pos int, x int64) {
	m.Write(pos, binary.LittleEndian.AppendUint64(nil, uint64(x))) // #nosec G115 -- the same 64 bits, written without a sign
}

// inThread runs f on a thread of its own that ends with it.
func inThread(f func()) {
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		defer close(done)
		f()
	}()
	<-done
}

// hold takes the lock on a thread of its own and returns how to give it back or
// to leave it behind.
func (s *sim) hold(t *testing.T) (release func(), leave func()) {
	t.Helper()
	taken, end := make(chan Grant), make(chan bool)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		runtime.LockOSThread()
		g, _ := simLock{s}.Wait(5000)
		taken <- g
		if <-end {
			_ = simLock{s}.Release()
			return
		}
		s.mu.Lock()
		s.left = true
		s.changed.Broadcast()
		s.mu.Unlock()
	}()
	if g := <-taken; g != Granted {
		t.Fatalf("the test gets the lock %s", g)
	}
	return func() { end <- true; <-ended }, func() { end <- false; <-ended }
}

// free says whether another thread can have the lock at once.
func (s *sim) free() (ok bool) {
	inThread(func() {
		g, _ := simLock{s}.Wait(0)
		if ok = g == Granted; ok {
			_ = simLock{s}.Release()
		}
	})
	return ok
}

// keepAlive renews the server's heartbeat until the test ends.
func (s *sim) keepAlive(t *testing.T) {
	stop := make(chan struct{})
	beat := func() { simMemory{s}.Store64(layout.ServerHeartbeat, utc(s.FileTime())) }
	beat()
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
				beat()
			}
		}
	}()
	t.Cleanup(func() { close(stop) })
}

// program is Run, driven through its two streams.
type program struct {
	t       *testing.T
	in      *io.PipeWriter
	records chan map[string]any
	code    chan int
	seen    []map[string]any
}

func start(t *testing.T, s *sim, o Options) *program {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	p := &program{t: t, in: inW, records: make(chan map[string]any, 100_000), code: make(chan int, 1)}
	go func() {
		p.code <- Run(s, o, Streams{In: inR, Out: outW})
		_ = outW.Close()
	}()
	go func() {
		defer close(p.records)
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 1<<24)
		for sc.Scan() {
			dec := json.NewDecoder(bytesReader(sc.Bytes()))
			dec.UseNumber() // G-909: never a floating-point number
			var m map[string]any
			if err := dec.Decode(&m); err != nil {
				t.Errorf("a line isn't JSON: %v", err)
				return
			}
			p.records <- m
		}
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return p
}

func bytesReader(b []byte) io.Reader { return &sliceReader{append([]byte{}, b...)} }

type sliceReader struct{ b []byte }

func (r *sliceReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}

func (p *program) send(format string, args ...any) {
	p.t.Helper()
	if _, err := fmt.Fprintf(p.in, format+"\n", args...); err != nil {
		p.t.Fatalf("send: %v", err)
	}
}

// call sends a text as hex.
func (p *program) call(text string) {
	p.t.Helper()
	p.send(`{"cmd":"call","hex":"%s"}`, hex.EncodeToString([]byte(text)))
}

// next returns the next record of this kind.
func (p *program) next(kind string) map[string]any {
	p.t.Helper()
	return p.nextOf([]string{kind})
}

// all returns the next records of these kinds, as many of each as it stands
// there, and doesn't mind in which order the kinds come. The answer to go_on and
// the records of the call that it frees come from two threads.
func (p *program) all(kinds ...string) map[string][]map[string]any {
	p.t.Helper()
	got := map[string][]map[string]any{}
	for len(kinds) > 0 {
		m := p.nextOf(kinds)
		kind := m["t"].(string)
		got[kind] = append(got[kind], m)
		i := slices.Index(kinds, kind)
		kinds = slices.Delete(kinds, i, i+1)
	}
	return got
}

// nextOf returns the next record of any of these kinds.
func (p *program) nextOf(kinds []string) map[string]any {
	p.t.Helper()
	limit := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-p.records:
			if !ok {
				p.t.Fatalf("the program ended without a record %q", kinds)
			}
			p.seen = append(p.seen, m)
			if kind, _ := m["t"].(string); slices.Contains(kinds, kind) {
				return m
			}
			if m["t"] == "error" {
				p.t.Fatalf("the program reports %v", m)
			}
		case <-limit:
			p.t.Fatalf("no record %q after 10 s; the last ones: %v", kinds, p.seen[max(0, len(p.seen)-3):])
		}
	}
}

// result makes a call and returns its record.
func (p *program) result(text string) map[string]any {
	p.t.Helper()
	p.call(text)
	return p.next("call")
}

func (p *program) end(code int) map[string]any {
	p.t.Helper()
	_ = p.in.Close()
	m := p.next("end")
	if got := <-p.code; got != code {
		p.t.Errorf("the program ended with %d, want %d", got, code)
	}
	return m
}

func num(v any) int64 {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return i
}

// serve answers bulk questions until the test ends, with one item too few for
// every so many, or never with 0.
func (s *sim) serve(t *testing.T, short int) {
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go inThread(func() {
		m := simMemory{s}
		for n := 1; ; {
			s.mu.Lock()
			for !s.request.on {
				s.until(20, func() bool { return s.request.on })
				select {
				case <-stop:
					s.mu.Unlock()
					return
				default:
				}
			}
			s.request.on = false
			s.mu.Unlock()
			_, _ = simLock{s}.Wait(5000)
			q := make([]byte, m.Load32(layout.Request))
			m.Read(q, layout.Text(layout.Request))
			m.Store32(layout.Request, 0)
			_ = simLock{s}.Release()
			if len(q) == 0 { // the second signal of a question that is taken
				continue
			}
			items := strings.Count(string(q), "\t")
			if short > 0 && n%short == 0 {
				items--
			}
			s.putAnswer(strings.TrimSuffix(strings.Repeat("00\t", items), "\t"))
			n++
		}
	})
}

// answerOnce waits for a question, takes it as a server would and answers. The
// second signal of the question before can still stand there (G-501). Then the
// slot is empty, and it waits on.
func (s *sim) answerOnce(answer string) chan string {
	question := make(chan string, 1)
	go inThread(func() {
		m := simMemory{s}
		var q []byte
		for len(q) == 0 {
			s.mu.Lock()
			ok := s.until(5000, func() bool { return s.request.on })
			s.request.on = false
			s.mu.Unlock()
			if !ok {
				close(question)
				return
			}
			_, _ = simLock{s}.Wait(5000)
			q = make([]byte, m.Load32(layout.Request))
			m.Read(q, layout.Text(layout.Request))
			m.Store32(layout.Request, 0)
			_ = simLock{s}.Release()
		}
		s.putAnswer(answer)
		question <- string(q)
	})
	return question
}

func (s *sim) putAnswer(answer string) {
	m := simMemory{s}
	m.Write(layout.Text(layout.Answer), []byte(answer))
	m.Store32(layout.Answer, uint32(len(answer))) // #nosec G115 -- the tests' answers are short
	s.mu.Lock()
	s.answer.on = true
	s.changed.Broadcast()
	s.mu.Unlock()
}
