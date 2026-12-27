//go:build windows && amd64

package winmem

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The rights, as Microsoft's documentation numbers them.
const (
	synchronize = 0x00100000
	modifyState = 0x0002
	mapWrite    = 0x0002
	mapRead     = 0x0004

	notFound      = 2
	accessDenied  = 5
	invalidHandle = 6
	notOwner      = 288
)

// The Go runtime never ends the main thread. The goroutines that end on purpose
// while they own a mutex must not run there, so it stays with this one.
func init() { runtime.LockOSThread() }

var serial atomic.Int32

func name(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf(`Local\Conch.WinmemTest.%d.%d`, os.Getpid(), serial.Add(1))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func number(err error) uint32 {
	var e *Error
	if errors.As(err, &e) {
		return e.Number
	}
	return 0
}

// onThread runs f on a thread of its own, which ends with f.
func onThread(f func()) {
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread() // never unlocked: the thread ends with the goroutine
		defer close(done)
		f()
	}()
	<-done
}

func TestOpenMissing(t *testing.T) {
	n := name(t)
	_, e1 := OpenEvent(n, synchronize)
	_, e2 := OpenMutex(n, synchronize)
	_, e3 := OpenSection(n, mapWrite)
	for i, err := range []error{e1, e2, e3} {
		if number(err) != notFound {
			t.Errorf("open %d: %v, want error %d", i, err, notFound)
		}
	}
	var e *Error
	if errors.As(e3, &e) && (e.Message() == "" || strings.ContainsAny(e.Message(), "\r\n")) {
		t.Errorf("message %q is empty or has a line end", e.Message())
	}
	t.Logf("Windows' message for 2: %v", e3)
}

func TestOpenOtherKind(t *testing.T) {
	n := name(t)
	m, existed, err := CreateMutex(n, "")
	must(t, err)
	defer func() { _ = m.Close() }()
	if existed {
		t.Error("a new mutex counts as existing")
	}
	if _, err := OpenEvent(n, synchronize); number(err) != invalidHandle {
		t.Errorf("open a mutex as an event: %v, want error %d", err, invalidHandle)
	}
	if _, err := OpenSection(n, mapWrite); number(err) != invalidHandle {
		t.Errorf("open a mutex as memory: %v, want error %d", err, invalidHandle)
	}
}

// Rights that the object doesn't grant are refused, and exactly the granted
// ones are given. The H tests rest on this.
func TestRights(t *testing.T) {
	event, lock, memory := name(t), name(t), name(t)
	e, _, err := CreateEvent(event, true, false, "D:P(A;;0x100002;;;WD)")
	must(t, err)
	defer func() { _ = e.Close() }()
	m, _, err := CreateMutex(lock, "D:P(A;;0x100000;;;WD)")
	must(t, err)
	defer func() { _ = m.Close() }()
	s, _, err := CreateSection(memory, 4096, "D:P(A;;0x2;;;WD)")
	must(t, err)
	defer func() { _ = s.Close() }()

	open := func(kind string, rights uint32) error {
		switch kind {
		case "event":
			x, err := OpenEvent(event, rights)
			if err == nil {
				_ = x.Close()
			}
			return err
		case "lock":
			x, err := OpenMutex(lock, rights)
			if err == nil {
				_ = x.Close()
			}
			return err
		}
		x, err := OpenSection(memory, rights)
		if err == nil {
			_ = x.Close()
		}
		return err
	}
	for _, c := range []struct {
		kind   string
		rights uint32
		want   uint32
	}{
		{"event", synchronize | modifyState, 0},
		{"event", synchronize | modifyState | 1, accessDenied},
		{"lock", synchronize, 0},
		{"lock", synchronize | 1, accessDenied},
		{"memory", mapWrite, 0},
		{"memory", mapWrite | mapRead, accessDenied},
	} {
		if err := open(c.kind, c.rights); number(err) != c.want {
			t.Errorf("%s with rights %#x: %v, want error %d", c.kind, c.rights, err, c.want)
		}
	}
	x, err := OpenSection(memory, mapWrite)
	must(t, err)
	v, err := x.Map(mapWrite, 4096)
	must(t, err)
	v.Store32(0, 7)
	if v.Load32(0) != 7 {
		t.Error("a view with the right to write can't be read back")
	}
	must(t, v.Unmap())
	must(t, x.Close())
}

// Each right by itself is checked when an object is opened, SYNCHRONIZE too:
// Microsoft documents for OpenEvent and OpenMutex that they fail if the security
// descriptor does not permit the requested access. TestH01NoAccess rests on
// this, so a system that differs shows itself here without the fake game.
func TestMissingRight(t *testing.T) {
	for _, c := range []struct {
		kind            string
		granted, wanted uint32
	}{
		{"event", modifyState, synchronize},
		{"event", modifyState, synchronize | modifyState},
		{"event", synchronize, modifyState},
		{"event", synchronize, synchronize | modifyState},
		{"mutex", 1, synchronize},
		{"mutex", 0, synchronize},
		{"section", mapRead, mapWrite},
		{"section", 0, mapWrite},
	} {
		t.Run(fmt.Sprintf("%s grants %#x wanted %#x", c.kind, c.granted, c.wanted), func(t *testing.T) {
			n, sddl := name(t), "D:P"
			if c.granted != 0 {
				sddl += fmt.Sprintf("(A;;%#x;;;WD)", c.granted)
			}
			var made, opened interface{ Close() error }
			var err, refusal error
			switch c.kind {
			case "event":
				made, _, err = CreateEvent(n, true, false, sddl)
				opened, refusal = OpenEvent(n, c.wanted)
			case "mutex":
				made, _, err = CreateMutex(n, sddl)
				opened, refusal = OpenMutex(n, c.wanted)
			default:
				made, _, err = CreateSection(n, 4096, sddl)
				opened, refusal = OpenSection(n, c.wanted)
			}
			must(t, err)
			defer func() { _ = made.Close() }()
			if refusal == nil {
				_ = opened.Close()
			}
			if number(refusal) != accessDenied {
				t.Errorf("opened with %v, want error %d", refusal, accessDenied)
			}
		})
	}
}

func TestEvent(t *testing.T) {
	n := name(t)
	e, existed, err := CreateEvent(n, true, false, "")
	must(t, err)
	if existed {
		t.Error("a new event counts as existing")
	}
	again, existed, err := CreateEvent(n, true, true, "")
	must(t, err)
	if !existed {
		t.Error("an existing event counts as new")
	}
	look := func(want bool) {
		t.Helper()
		if got, err := again.Wait(0); err != nil || got != want {
			t.Errorf("signalled %v (%v), want %v", got, err, want)
		}
	}
	look(false)
	must(t, e.Set())
	look(true)
	look(true) // a manual one keeps its signal
	must(t, e.Reset())
	look(false)
	must(t, e.Close())
	must(t, again.Close())
	if _, err := OpenEvent(n, synchronize); number(err) != notFound {
		t.Errorf("after the last handle was closed: %v", err)
	}
}

func TestSignalAndWait(t *testing.T) {
	a, _, err := CreateEvent(name(t), true, false, "")
	must(t, err)
	b, _, err := CreateEvent(name(t), true, false, "")
	must(t, err)
	begin := Clock()
	got, err := SignalAndWait(a, b, 100)
	took := time.Duration(Clock() - begin)
	if err != nil || got {
		t.Errorf("without an answer: %v, %v", got, err)
	}
	if took < 80*time.Millisecond {
		t.Errorf("a wait of 100 ms took %v", took)
	}
	if s, _ := a.Wait(0); !s {
		t.Error("the first event isn't signalled")
	}
	must(t, a.Reset())
	go func() {
		if ok, _ := a.Wait(5000); ok {
			_ = b.Set()
		}
	}()
	if got, err := SignalAndWait(a, b, 5000); err != nil || !got {
		t.Errorf("with an answer: %v, %v", got, err)
	}
	must(t, a.Close())
	must(t, b.Close())
}

func TestMutexBelongsToThread(t *testing.T) {
	m, _, err := CreateMutex(name(t), "")
	must(t, err)
	defer func() { _ = m.Close() }()
	var mine, other, after Grant
	var foreign error
	onThread(func() {
		id := ThreadID()
		mine, _ = m.Wait(0)
		onThread(func() {
			if ThreadID() == id {
				t.Error("two goroutines share a thread")
			}
			other, _ = m.Wait(0)
			foreign = m.Release()
		})
		if g, _ := m.Wait(0); g != Granted {
			t.Error("the owner doesn't get it again at once")
		}
		_ = m.Release()
		_ = m.Release()
		onThread(func() {
			after, _ = m.Wait(0)
			_ = m.Release()
		})
	})
	if mine != Granted || other != TimedOut || after != Granted {
		t.Errorf("owner %v, other %v, after the return %v", mine, other, after)
	}
	if number(foreign) != notOwner {
		t.Errorf("another thread gives it back: %v, want error %d", foreign, notOwner)
	}
}

func TestMutexAbandoned(t *testing.T) {
	m, _, err := CreateMutex(name(t), "")
	must(t, err)
	defer func() { _ = m.Close() }()
	onThread(func() { _, _ = m.Wait(0) })
	var first, second Grant
	onThread(func() {
		first, err = m.Wait(5000)
		_ = m.Release()
		second, _ = m.Wait(0)
		_ = m.Release()
	})
	if err != nil || first != Abandoned || second != Granted {
		t.Errorf("first %v (%v), second %v, want abandoned and granted", first, err, second)
	}
}

func TestMemory(t *testing.T) {
	n := name(t)
	const size = 3*4096 + 100
	s, existed, err := CreateSection(n, size, "")
	must(t, err)
	if existed {
		t.Error("new memory counts as existing")
	}
	defer func() { _ = s.Close() }()
	v, err := s.Map(mapWrite, size)
	must(t, err)
	if v.Len() != 4*4096 {
		t.Errorf("the view has %d bytes, want whole pages, %d", v.Len(), 4*4096)
	}
	o, err := OpenSection(n, mapWrite)
	must(t, err)
	w, err := o.Map(mapWrite, 0)
	must(t, err)
	must(t, o.Close()) // the view stays

	v.Store8(1, 0xA1)
	v.Store16(2, 0xB1B2)
	v.Store32(4, 0xC1C2C3C4)
	v.Store64(8, -2)
	v.Write(16, []byte("text"))
	last := []byte{9, 8, 7}
	v.Write(v.Len()-3, last) // behind the size, within the page
	want := []byte{0, 0xA1, 0xB2, 0xB1, 0xC4, 0xC3, 0xC2, 0xC1, 0xFE, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 't', 'e', 'x', 't', 0}
	got := make([]byte, len(want))
	w.Read(got, 0)
	if !bytes.Equal(got, want) {
		t.Errorf("bytes % x, want % x", got, want)
	}
	end := make([]byte, 3)
	w.Read(end, w.Len()-3)
	if !bytes.Equal(end, last) {
		t.Errorf("end % x, want % x", end, last)
	}
	if w.Load8(1) != 0xA1 || w.Load16(2) != 0xB1B2 || w.Load32(4) != 0xC1C2C3C4 || w.Load64(8) != -2 {
		t.Error("numbers don't come back")
	}
	for what, f := range map[string]func(){
		"behind the end":   func() { w.Store8(w.Len(), 1) },
		"across the end":   func() { w.Write(w.Len()-1, last) },
		"before the start": func() { w.Load8(-1) },
		"not in one piece": func() { w.Load64(12) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", what)
				}
			}()
			f()
		}()
	}
	must(t, w.Unmap())
	must(t, v.Unmap())
}

func TestMapTooMuch(t *testing.T) {
	s, _, err := CreateSection(name(t), 4096, "")
	must(t, err)
	defer func() { _ = s.Close() }()
	_, err = s.Map(mapWrite, 4097)
	if number(err) == 0 || number(err) == notFound {
		t.Errorf("more than there is: %v, want a refusal", err)
	}
	t.Logf("Windows' refusal of a view that is too long: %v", err)
}

func TestNanoseconds(t *testing.T) {
	for _, c := range []struct{ ticks, perSecond, want int64 }{
		{0, 10_000_000, 0},
		{1, 10_000_000, 100},
		{10_000_001, 10_000_000, 1_000_000_100},
		{3, 2, 1_500_000_000},
		{10_000_000 * 86_400 * 3650, 10_000_000, 86_400 * 3650 * 1_000_000_000}, // ten years without a restart
	} {
		if got := nanoseconds(c.ticks, c.perSecond); got != c.want {
			t.Errorf("%d ticks at %d: %d, want %d", c.ticks, c.perSecond, got, c.want)
		}
	}
}

func TestClocks(t *testing.T) {
	c1, f1 := BothClocks()
	time.Sleep(200 * time.Millisecond)
	c2, f2 := BothClocks()
	clock, utc := c2-c1, (f2-f1)*100
	// Go's sleep can end a tick too soon by this clock. This only asks for a time
	// that is long enough; whether it is right, the next lines say.
	if clock < 150_000_000 {
		t.Errorf("200 ms are %d ns on the shared clock", clock)
	}
	if d := clock - utc; d < -5_000_000 || d > 5_000_000 {
		t.Errorf("the clocks differ by %d ns after 200 ms", d)
	}
	if got := time.UnixMicro((f2 - 116_444_736_000_000_000) / 10).UTC(); time.Since(got).Abs() > time.Minute {
		t.Errorf("the UTC clock says %v", got)
	}
	last := Clock()
	for range 100_000 {
		now := Clock()
		if now < last {
			t.Fatalf("the shared clock ran back from %d to %d", last, now)
		}
		last = now
	}
}
