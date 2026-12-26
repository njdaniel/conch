//go:build windows && amd64

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// The example of spec-adapter 3.2 gives two lengths and two texts. The
// positions of this program have to agree with it.
func TestPositions(t *testing.T) {
	if place(300) != wholeSize || place(places) > (wholeSize+4095)/4096*4096 {
		t.Errorf("the last place begins at %d and ends at %d", place(300), place(places))
	}
	for pos, want := range map[int]string{
		0: "size", 3: "size", 4: "count", 5: "count", 6: "unused", 7: "unused", 8: "game_heartbeat", 15: "game_heartbeat",
		16: "server_heartbeat", 23: "server_heartbeat", 24: "settings", 25: "unused", 127: "unused",
		128: "question_length", 131: "question_length", 132: "question_text", 2175: "question_text",
		2176: "answer_length", 2180: "answer_text", 4223: "answer_text", 4224: "queue_0_length", 4228: "queue_0_text",
		6271: "queue_0_text", 6272: "queue_1_length", 618_623: "queue_299_text", 618_624: "queue_300_length",
		620_671: "queue_300_text", 620_672: "behind",
	} {
		if got := field(pos); got != want {
			t.Errorf("byte %d belongs to %q, want %q", pos, got, want)
		}
	}
}

func TestDifferences(t *testing.T) {
	a := make([]byte, wholeSize)
	b := bytes.Clone(a)
	b[8], b[11], b[16], b[132], b[140] = 1, 1, 1, 1, 1
	got := differences(a, b)
	want := []change{{"game_heartbeat", 8, 12}, {"server_heartbeat", 16, 17}, {"question_text", 132, 141}}
	if len(got) != len(want) {
		t.Fatalf("%v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%v, want %v", got[i], want[i])
		}
	}
}

func TestBulkAnswer(t *testing.T) {
	for question, want := range map[string]string{
		"IS_SPEAKING_BULK\tA": "00", "IS_SPEAKING_BULK\tA\tB\tC": "00\t00\t00", "IS_SPEAKING_BULK": "OK", "TS_INFO\tPING": "OK",
	} {
		if got := string(bulkAnswer([]byte(question))); got != want {
			t.Errorf("%q gets %q, want %q", question, got, want)
		}
	}
}

// Memory can be created again and closed while other hands and the loops work
// with it. Nothing may touch a view that has ended: that would crash.
func TestMemoryIsReplaced(t *testing.T) {
	s := &server{hands: map[string]chan *command{}, snapshots: map[string][]byte{}, objects: map[string]closer{}, records: make(chan any, 16)}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for r := range s.records {
			if r, ok := r.(*record); ok && r.T == "error" {
				t.Errorf("a loop reports %s", r.Error)
			}
		}
	}()
	do := func(c command) {
		t.Helper()
		if err := s.do(&c); err != nil {
			t.Errorf("%s: %v", c.Cmd, err)
		}
	}
	all := []string{"request_event", "answer_event", "lock", "memory"}
	do(command{Cmd: "create", What: all})
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				_ = s.do(&command{Cmd: "read"}) // refused between close and create
			}
		}
	}()
	for range 20 {
		do(command{Cmd: "beat", EveryMS: 1})
		do(command{Cmd: "serve", EveryMS: 1})
		do(command{Cmd: "create", What: []string{"memory"}})
		if s.beating != nil || s.serving != nil {
			t.Error("a loop goes on with the memory that was replaced")
		}
		do(command{Cmd: "beat", EveryMS: 1})
		do(command{Cmd: "create", What: all})
		do(command{Cmd: "close", What: all})
		if err := s.do(&command{Cmd: "write"}); err == nil {
			t.Error("write works without memory")
		}
		do(command{Cmd: "create", What: all})
	}
	close(stop)
	<-stopped
	do(command{Cmd: "close", What: all})
	close(s.records)
	<-drained
}

// handle counts how often it is closed. On Windows a second time could hit
// another handle that has got the same number.
type handle struct{ closed atomic.Int32 }

func (h *handle) Close() error { h.closed.Add(1); return nil }

// While one hand replaces an object and waits for a loop to end, another one
// replaces or closes the same object.
func TestHandlesAreClosedOnce(t *testing.T) {
	for _, second := range []string{"create", "close"} {
		old, first, last := &handle{}, &handle{}, &handle{}
		s := &server{objects: map[string]closer{"lock": old}}
		turn := make(chan struct{})
		s.start(&s.beating, func() { <-turn })
		errs := make(chan error, 2)
		go func() { errs <- s.keep("lock", first) }()
		for waiting := false; !waiting; time.Sleep(time.Millisecond) {
			s.mu.Lock()
			waiting = s.beating == nil
			s.mu.Unlock()
		}
		go func() {
			if second == "close" {
				errs <- s.closeObjects(&command{What: []string{"lock"}})
				return
			}
			errs <- s.keep("lock", last)
		}()
		time.Sleep(100 * time.Millisecond) // time for the second hand to go wrong
		close(turn)
		for range 2 {
			if err := <-errs; err != nil {
				t.Errorf("%s: %v", second, err)
			}
		}
		if a, b, c := old.closed.Load(), first.closed.Load(), last.closed.Load(); a != 1 || b != 1 || c != 0 {
			t.Errorf("%s: the handles were closed %d, %d and %d times, want 1, 1 and 0", second, a, b, c)
		}
	}
}

func TestFileOfTexts(t *testing.T) {
	name := filepath.Join(t.TempDir(), "texts")
	f, err := os.Create(name) // #nosec G304 -- a file in the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	s := &server{texts: f, records: make(chan any, 10)}
	s.report(0, []taken{{"question", 0, 3, []byte("a\x00b")}, {"queued", 0, 2, []byte("\n~")}, {"queued", 1, 9999, nil}})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(name) // #nosec G304 -- a file in the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	if want := "Q\x03\x00\x00\x00a\x00bM\x02\x00\x00\x00\n~M\x00\x00\x00\x00"; string(got) != want {
		t.Errorf("% x, want % x", got, want)
	}
}
