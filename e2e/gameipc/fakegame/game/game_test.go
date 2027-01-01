package game

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/layout"
)

// The fixed results, written from G-307 and not taken from the program: a word
// that is misspelt there has to show.
const (
	wordOK           = "OK"
	wordNeedConfig   = "NEEDCFG"
	wordNotConnected = "Not connected to TeamSpeak"
	wordPong         = "PONG"
)

func attached(t *testing.T, o Options) (*sim, simMemory, *program) {
	t.Helper()
	s := newSim()
	s.keepAlive(t)
	p := start(t, s, o)
	if a := p.next("attach"); a["attached"] != true {
		t.Fatalf("not attached: %v", a)
	}
	return s, simMemory{s}, p
}

func want(t *testing.T, m map[string]any, member string, value any) {
	t.Helper()
	got := m[member]
	if n, ok := value.(int); ok {
		if got == nil || num(got) != int64(n) {
			t.Errorf("%s is %v, want %d", member, got, n)
		}
		return
	}
	if !reflect.DeepEqual(got, value) {
		t.Errorf("%s is %v, want %v", member, got, value)
	}
}

func steps(m map[string]any) string {
	var names []string
	for _, s := range m["steps"].([]any) {
		names = append(names, s.(map[string]any)["step"].(string))
	}
	return strings.Join(names, " ")
}

const (
	firstSteps  = "4.1 4.2 4.3 4.4 4.5 "
	queueSteps  = firstSteps + "4.6 5.1 5.2 5.3 5.4 5.5 5.6 5.7 5.8"
	askSteps    = firstSteps + "4.6 6.1 6.2 6.3 6.4a 6.4b 6.5 6.6 6.7 6.8"
	answerSteps = askSteps + " 6.9a 6.9b 6.9c"
)

func TestAttach(t *testing.T) {
	s := newSim()
	names := []string{layout.RequestEvent, layout.AnswerEvent, layout.Lock, layout.Memory}
	for _, n := range names {
		s.setMissing(n, notFound)
	}
	p := start(t, s, Options{})
	p.next("attach") // the try at the start
	for i, n := range names {
		want(t, p.result("DFRAME~"), "result", wordNotConnected)
		s.setMissing(n, 5)
		refused := p.result("DFRAME~")
		want(t, refused, "result", "TFAR ERR simulated error 5")
		want(t, refused, "error_number", 5)
		s.setMissing(n, 0)
		if i < 3 {
			want(t, p.result("DFRAME~"), "result", wordNotConnected)
		}
	}
	s.mapErr = 5
	want(t, p.result("DFRAME~"), "result", "TFAR ERR simulated error 5")
	s.mapErr = notFound
	want(t, p.result("DFRAME~"), "result", wordNotConnected)
	s.mapErr = 0
	if c := p.result("DFRAME~"); steps(c) != strings.TrimSpace(firstSteps) || c["error_number"] != nil {
		t.Errorf("attached: %v", c)
	}
	s.mu.Lock()
	opened := len(s.opened)
	s.mu.Unlock()
	p.result("DFRAME~")
	s.mu.Lock()
	if len(s.opened) != opened { // G-102: never again
		t.Errorf("opened again after it was attached: %v", s.opened[opened:])
	}
	s.mu.Unlock()
	p.end(ExitOK)

	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.log, "close memory") {
		t.Error("the handle of the memory wasn't closed after a failed mapping")
	}
	successes := map[string]int{}
	for _, o := range s.opened {
		successes[o]++
	}
	// Each object is opened again only until it was there once: one try at the
	// start, then the calls up to its turn.
	last := s.opened[len(s.opened)-2:]
	if !reflect.DeepEqual(last, []string{layout.Memory + " 0x2", "map 0x2 618624"}) {
		t.Errorf("the last tries are %v", last)
	}
	if n := successes[layout.RequestEvent+" 0x100002"]; n != 4 {
		t.Errorf("the request event was opened %d times, want 4", n)
	}
	if successes[layout.AnswerEvent+" 0x100002"] == 0 || successes[layout.Lock+" 0x100000"] == 0 {
		t.Errorf("rights: %v", s.opened)
	}
}

func TestExampleOfTheSpecification(t *testing.T) {
	s, m, p := attached(t, Options{})
	question := s.answerOnce("00\t00")
	p.send(`{"cmd":"stop_at","step":"6.4"}`)
	p.call("IS_SPEAKING_BULK\tIda\tPer Holm")
	p.next("stopped")
	got := make([]byte, 33)
	m.Read(got, 128)
	if text := "\x1d\x00\x00\x00IS_SPEAKING_BULK\tIda\tPer Holm"; string(got) != text {
		t.Errorf("request slot % x, want % x", got, text)
	}
	p.send(`{"cmd":"go_on"}`)
	c := p.next("call")
	want(t, c, "result", "00\t00")
	want(t, c, "fits", true)
	if q := <-question; q != "IS_SPEAKING_BULK\tIda\tPer Holm" {
		t.Errorf("the server got %q", q)
	}
	if steps(c) != answerSteps {
		t.Errorf("steps %s, want %s", steps(c), answerSteps)
	}
}

func TestTexts(t *testing.T) {
	s, m, p := attached(t, Options{})
	before := bytes.Clone(s.memory[24:])
	for _, empty := range []string{"", "\x00KILLED\tIda~"} {
		beat := m.Load64(layout.GameHeartbeat)
		c := p.result(empty)
		want(t, c, "kind", "empty")
		want(t, c, "result", "")
		if m.Load64(layout.GameHeartbeat) != beat || steps(c) != "" {
			t.Errorf("an empty text did %q", steps(c))
		}
	}
	for _, text := range []string{"MISSIONEND~", "M~", "Mother\tx~"} {
		p.call(text)
		want(t, p.next("refused"), "hex", hex.EncodeToString([]byte(text)))
	}
	if m.Load64(layout.GameHeartbeat) != 0 || !bytes.Equal(before, s.memory[24:]) {
		t.Error("an empty or refused text changed the memory")
	}

	c := p.result("KILLED\tIda~")
	want(t, c, "kind", "queued")
	want(t, c, "result", wordOK)
	want(t, c, "slot", 0)
	if steps(c) != queueSteps {
		t.Errorf("steps %s, want %s", steps(c), queueSteps)
	}
	if m.Load16(layout.Count) != 1 || m.Load32(layout.Slot(0)) != 11 {
		t.Error("the text isn't in the queue")
	}
	for text, kind := range map[string]string{"A~\x00~": "queued", "A\x00~": "question", "M": "question"} {
		if kind != "question" { // needs no answer
			want(t, p.result(text), "kind", kind)
			continue
		}
		answer := s.answerOnce(wordOK)
		want(t, p.result(text), "kind", kind)
		<-answer
	}
}

func TestServerHeartbeat(t *testing.T) {
	const now = 17_000_000_000_000_000
	for _, c := range []struct {
		server int64
		alive  bool
	}{
		{now, true}, {now - 999*stepsPerMS, true}, {now - 1000*stepsPerMS + 1, true},
		{now - 1000*stepsPerMS, false}, {now - 5000*stepsPerMS, false},
		{0, false}, {1, false}, {-1 << 63, false},
		{now + 1, true}, {now + 3600*1000*stepsPerMS, true}, {1<<63 - 1, true},
	} {
		if got := isAlive(now, c.server); got != c.alive {
			t.Errorf("a server's heartbeat of %d counts as alive: %v, want %v", c.server, got, c.alive)
		}
	}
	s := newSim()
	p := start(t, s, Options{})
	c := p.result("DFRAME~")
	want(t, c, "result", wordNotConnected)
	if steps(c) != strings.TrimSpace(firstSteps) {
		t.Errorf("steps %s", steps(c))
	}
	if n := len(c["heartbeats"].([]any)); n != 1 || (simMemory{s}).Load16(layout.Count) != 0 {
		t.Errorf("%d heartbeats, want 1, and nothing handed over", n)
	}
}

func TestSettings(t *testing.T) {
	_, m, p := attached(t, Options{})
	for settings, result := range map[uint8]string{0: wordOK, 1: wordNeedConfig, 2: wordOK} {
		m.Write(layout.Settings, []byte{settings})
		for _, text := range []string{"DFRAME~", "D~", "Dother\tx~"} {
			want(t, p.result(text), "result", result)
		}
		want(t, p.result("KILLED\tDora~"), "result", wordOK)
	}
}

// G-308: a settings byte that changes at the last moment still counts, for a
// text that was queued and for one that was lost.
func TestSettingsAreReadLast(t *testing.T) {
	t.Parallel()
	for way, lost := range map[string]string{"queued": "", "full": LostFull, "too long": LostTooLong, "no lock": LostLock} {
		t.Run(way, func(t *testing.T) {
			s, m, p := attached(t, Options{})
			text, before := "DFRAME~", "5.8"
			switch way {
			case "full":
				m.Store16(layout.Count, 301)
			case "too long":
				text = "D" + strings.Repeat("x", layout.MaxText) + "~"
			case "no lock":
				before = "4.6"
			}
			p.send(`{"cmd":"stop_at","step":"%s"}`, before)
			p.call(text)
			if way == "too long" {
				p.next("box_open")
				p.send(`{"cmd":"close_box"}`)
			}
			p.next("stopped")
			release := func() {}
			if way == "no lock" {
				release, _ = s.hold(t)
				time.AfterFunc(100*time.Millisecond, func() { m.Write(layout.Settings, []byte{1}) }) // in the middle of the wait
			} else {
				m.Write(layout.Settings, []byte{1})
			}
			p.send(`{"cmd":"go_on"}`)
			c := p.next("call")
			release()
			want(t, c, "result", wordNeedConfig)
			if got, _ := c["lost"].(string); got != lost {
				t.Errorf("lost by %q, want %q", got, lost)
			}
		})
	}
}

// lose makes the call lose its text at the second wait for the lock.
func lose(t *testing.T, s *sim, p *program, text string, abandon bool) map[string]any {
	t.Helper()
	p.send(`{"cmd":"stop_at","step":"4.6"}`)
	p.call(text)
	p.next("stopped")
	release, leave := s.hold(t)
	if abandon {
		leave()
	}
	p.send(`{"cmd":"go_on"}`)
	c := p.next("call")
	if !abandon {
		release()
	}
	return c
}

func TestSecondWaitFails(t *testing.T) {
	t.Parallel()
	for _, abandon := range []bool{false, true} {
		t.Run(fmt.Sprintf("abandoned %v", abandon), func(t *testing.T) {
			s, m, p := attached(t, Options{})
			why := LostLock
			if abandon {
				why = LostAbandoned
			}
			for _, c := range []struct {
				text     string
				settings uint8
				result   string
			}{{"KILLED\tIda~", 1, wordOK}, {"DFRAME~", 0, wordOK}, {"DFRAME~", 1, wordNeedConfig}, {"TS_INFO\tPING", 1, ""}} {
				if abandon { // each needs a thread that doesn't own the lock yet
					s, m, p = attached(t, Options{})
				}
				m.Write(layout.Settings, []byte{c.settings})
				p.call("KILLED\tother~") // so that a new heartbeat would show
				p.next("call")
				s.mu.Lock()
				s.log = nil
				slot := bytes.Clone(s.memory[layout.Request:layout.Slot(300)])
				s.mu.Unlock()
				got := lose(t, s, p, c.text, abandon)
				want(t, got, "result", c.result)
				want(t, got, "lost", why)
				want(t, p.seen[len(p.seen)-2], "t", "dropped")
				if len(got["heartbeats"].([]any)) != 1 {
					t.Errorf("%q: heartbeats %v, want only that of the first hold", c.text, got["heartbeats"])
				}
				s.mu.Lock()
				if len(s.log) != 0 || !bytes.Equal(slot, s.memory[layout.Request:layout.Slot(300)]) {
					t.Errorf("%q: something was signalled, reset or written: %v", c.text, s.log)
				}
				s.mu.Unlock()
				if abandon {
					want(t, p.result("KILLED\tIda~"), "result", wordOK)
					if s.free() {
						t.Error("the game gave an abandoned lock back")
					}
				}
			}
		})
	}
}

func TestFirstWaitFails(t *testing.T) {
	t.Parallel()
	s, m, p := attached(t, Options{})
	m.Write(layout.Settings, []byte{1})
	release, _ := s.hold(t)
	c := p.result("DFRAME~")
	want(t, c, "result", wordNotConnected)
	if steps(c) != "4.1" || len(c["heartbeats"].([]any)) != 0 {
		t.Errorf("steps %s, heartbeats %v", steps(c), c["heartbeats"])
	}
	wait := num(c["lock_1"].(map[string]any)["wait_ns"])
	if wait < 490e6 {
		t.Errorf("the wait took %d ns, want about 500 ms", wait)
	}
	release()
	want(t, p.result("DFRAME~"), "result", wordNeedConfig)

	_, leave := s.hold(t)
	leave()
	want(t, p.result("DFRAME~"), "result", wordNotConnected)
	want(t, p.result("DFRAME~"), "result", wordNeedConfig)
	if s.free() {
		t.Error("the game gave an abandoned lock back")
	}
}

// A wait that Windows refuses is neither granted nor run out, and the program
// can't go on.
func TestWaitIsRefused(t *testing.T) {
	t.Parallel()
	s, _, p := attached(t, Options{})
	s.mu.Lock()
	s.waitErr = 5
	s.mu.Unlock()
	c := p.result("KILLED\tIda~")
	want(t, c["lock_1"].(map[string]any), "outcome", string(Refused))
	want(t, c, "result", nil)
	if steps(c) != "4.1" {
		t.Errorf("steps %s, want 4.1", steps(c))
	}
	if e := <-p.records; e["t"] != "error" {
		t.Errorf("after the call came %v, want an error", e)
	}
	p.end(ExitError)
}

func TestTooLong(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		s, m, p := attached(t, Options{Mixed: mixed})
		fits := p.result("KILLED\t" + strings.Repeat("x", layout.MaxText-8) + "~")
		want(t, fits, "length", layout.MaxText)
		want(t, fits, "slot", 0)
		if got := inSlot(m, 0); got != "KILLED\t"+strings.Repeat("x", layout.MaxText-8)+"~" {
			t.Errorf("the longest message has %d bytes in its slot, or others", len(got))
		}
		for text, result := range map[string]string{"KILLED\t": wordOK, "DFRAME\t": wordNeedConfig} {
			m.Write(layout.Settings, []byte{1})
			p.call(text + strings.Repeat("x", layout.MaxText-7) + "~")
			beat := m.Load64(layout.GameHeartbeat)
			p.next("box_open")
			if s.free() {
				t.Error("the lock is free while the box is open")
			}
			if m.Load64(layout.GameHeartbeat) == beat {
				t.Log("the call was so fast that the second heartbeat can't be told from the first")
			}
			p.send(`{"cmd":"close_box"}`)
			c := p.next("call")
			want(t, c, "result", result)
			want(t, c, "lost", LostTooLong)
			if len(c["heartbeats"].([]any)) != 2 || m.Load16(layout.Count) != 1 || !s.free() {
				t.Errorf("after the box: %d heartbeats, count %d", len(c["heartbeats"].([]any)), m.Load16(layout.Count))
			}
		}
		p.call(strings.Repeat("q", layout.MaxText+1))
		p.next("box_open")
		p.send(`{"cmd":"close_box"}`)
		c := p.next("call")
		want(t, c, "ended", true)
		want(t, c, "result", nil)
		want(t, p.next("end"), "code", ExitQuestion)
		if code := <-p.code; code != ExitQuestion {
			t.Errorf("code %d, want %d", code, ExitQuestion)
		}
		if s.free() || m.Load32(layout.Request) != 0 {
			t.Error("a question that was too long was written, or the lock was given back")
		}
	}
}

func TestQueueFillsUp(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed %v", mixed), func(t *testing.T) {
			_, m, p := attached(t, Options{Seed: 7, Mixed: mixed})
			orders := map[string]bool{}
			for i := range 305 {
				text := fmt.Sprintf("KILLED\tIda.%d~", i)
				c := p.result(text)
				want(t, c, "result", wordOK)
				if n := len(c["heartbeats"].([]any)); n != 2 {
					t.Fatalf("message %d has %d heartbeats, want 2", i, n)
				}
				order := strings.TrimPrefix(steps(c), firstSteps+"4.6 ")
				if i > 300 {
					want(t, c, "lost", LostFull)
					continue
				}
				orders[order] = true
				checkOrder(t, order)
				got := make([]byte, len(text))
				m.Read(got, layout.Slot(i)+4)
				if string(got) != text || int(m.Load32(layout.Slot(i))) != len(text) {
					t.Fatalf("slot %d holds %q, want %q", i, got, text)
				}
			}
			want(t, p.seen[len(p.seen)-1], "lost", LostFull)
			if n := m.Load16(layout.Count); n != 301 {
				t.Errorf("the count is %d, want 301", n)
			}
			// 6 orders of the writes, and the heartbeat at 6 places in each.
			if n := len(orders); (!mixed && n != 1) || (mixed && n != 36) {
				t.Errorf("%d different orders", n)
			}
			slot300 := 0
			for _, r := range p.seen {
				if r["t"] == "slot_300" {
					slot300++
				}
			}
			if slot300 != 1 {
				t.Errorf("slot 300 was reported %d times", slot300)
			}
		})
	}
}

// inSlot is the text in a slot of the queue.
func inSlot(m simMemory, slot int) string {
	b := make([]byte, min(m.Load32(layout.Slot(slot)), layout.MaxText))
	m.Read(b, layout.Text(layout.Slot(slot)))
	return string(b)
}

// Another program changes the count behind the check. The place of the text and
// the new count have to belong together all the same.
func TestCountChangesBehindTheCheck(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		for _, to := range []uint16{0, 301} {
			t.Run(fmt.Sprintf("mixed %v to %d", mixed, to), func(t *testing.T) {
				_, m, p := attached(t, Options{Seed: 2, Mixed: mixed})
				seen := map[string]int{}
				for i := range 40 {
					m.Store16(layout.Count, 3)
					m.Store32(layout.Slot(0), 0)
					m.Store32(layout.Slot(3), 0)
					p.send(`{"cmd":"stop_at","step":"5.4"}`)
					text := fmt.Sprintf("KILLED\tIda.%d~", i)
					p.call(text)
					p.next("stopped")
					m.Store16(layout.Count, to)
					p.send(`{"cmd":"go_on"}`)
					c := p.next("call")
					want(t, c, "result", wordOK)
					if n := len(c["heartbeats"].([]any)); n != 2 {
						t.Errorf("%d heartbeats, want 2", n)
					}
					count := m.Load16(layout.Count)
					switch at0, at3 := inSlot(m, 0) == text, inSlot(m, 3) == text; {
					case at0 && !at3 && count == 1:
						want(t, c, "slot", 0)
						seen["anew"]++
					case at3 && !at0 && count == 4:
						want(t, c, "slot", 3)
						seen["checked"]++
					case !at0 && !at3 && count == 301:
						want(t, c, "slot", nil)
						want(t, c, "lost", LostFull)
						if s := steps(c); strings.Contains(s, "5.5") || strings.Contains(s, "5.6") || strings.Contains(s, "5.7") {
							t.Errorf("dropped, but with the steps %s", s)
						}
						seen["anew"]++
					default:
						t.Errorf("in slot 0: %v, in slot 3: %v, count %d", at0, at3, count)
					}
				}
				if seen["anew"] == 0 || mixed != (seen["checked"] > 0) {
					t.Errorf("where the number came from: %v", seen)
				}
			})
		}
	}
}

// The same between the first and the last of the three writes: nothing reads
// the count again then.
func TestCountChangesBetweenTheWrites(t *testing.T) {
	t.Parallel()
	for _, mixed := range []bool{false, true} {
		_, m, p := attached(t, Options{Seed: 2, Mixed: mixed})
		first := map[string]int{}
		for i := range 40 {
			m.Store16(layout.Count, 3)
			m.Store32(layout.Slot(3), 0)
			for _, s := range []string{"5.5", "5.6", "5.7"} {
				p.send(`{"cmd":"stop_at","step":"%s"}`, s)
			}
			text := fmt.Sprintf("KILLED\tIda.%d~", i)
			p.call(text)
			step := p.next("stopped")["step"].(string)
			first[step]++
			m.Store16(layout.Count, 100)
			p.send(`{"cmd":"go_on"}`)
			for range 2 {
				p.next("stopped")
				p.send(`{"cmd":"go_on"}`)
			}
			want(t, p.next("call"), "slot", 3)
			count := uint16(4)
			if step == "5.5" { // it has written already, and the 100 came after it
				count = 100
			}
			if got := m.Load16(layout.Count); got != count || inSlot(m, 3) != text {
				t.Errorf("first %s: the count is %d, want %d; slot 3 holds %q", step, got, count, inSlot(m, 3))
			}
		}
		if (mixed && len(first) != 3) || (!mixed && first["5.5"] != 40) {
			t.Errorf("mixed %v: the first of the three was %v", mixed, first)
		}
	}
}

func checkOrder(t *testing.T, order string) {
	t.Helper()
	at := map[string]int{}
	for i, s := range strings.Fields(order) {
		at[s] = i
	}
	for _, w := range []string{"5.5", "5.6", "5.7"} {
		if at[w] < at["5.3"] || at[w] < at["5.4"] {
			t.Errorf("%s comes before a check: %s", w, order)
		}
	}
	if len(at) != 8 || at["5.1"] != 0 || at["5.8"] != 7 {
		t.Errorf("steps %s", order)
	}
}

func TestAskMixed(t *testing.T) {
	t.Parallel()
	s, _, p := attached(t, Options{Seed: 3, Mixed: true})
	orders := map[string]bool{}
	for range 100 {
		q := s.answerOnce(wordOK)
		c := p.result("TS_INFO\tVERSION")
		<-q
		want(t, c, "result", wordOK)
		order := strings.Fields(steps(c))[6:]
		orders[strings.Join(order[:5], " ")] = true
		if order[0] != "6.1" || order[5] != "6.5" || slices.Index(order, "6.3") > min(slices.Index(order, "6.4a"), slices.Index(order, "6.4b")) {
			t.Fatalf("steps %v", order)
		}
	}
	if len(orders) != 8 { // 2 orders of the writes, and the heartbeat at 4 places in each
		t.Errorf("%d different orders, want 8", len(orders))
	}
}

// The server can take a question after its first signal, before the second one.
// That one then stands alone, and the next question has to come through anyway.
func TestSecondSignalStandsAlone(t *testing.T) {
	t.Parallel()
	s, _, p := attached(t, Options{})
	for i := range 3 {
		question, answer := fmt.Sprintf("TS_INFO\t%d", i), fmt.Sprintf("answer %d", i)
		p.send(`{"cmd":"stop_at","step":"6.6"}`) // between the two signals
		q := s.answerOnce(answer)
		select {
		case asked := <-q:
			t.Fatalf("the server took %q before question %d was asked", asked, i)
		case <-time.After(50 * time.Millisecond): // time to go wrong
		}
		p.call(question)
		p.next("stopped")
		if asked := <-q; asked != question {
			t.Errorf("the server got %q, want %q", asked, question)
		}
		p.send(`{"cmd":"go_on"}`)
		want(t, p.next("call"), "result", answer)
	}
}

func TestAnswers(t *testing.T) {
	t.Parallel()
	s, m, p := attached(t, Options{})
	long := strings.Repeat("a", layout.MaxText)
	for _, c := range []struct{ answer, result string }{
		{"PONG", wordPong}, {long, long}, {"ab\x00cd", "ab"}, {"\x00", ""},
	} {
		s.mu.Lock()
		s.log = nil
		s.mu.Unlock()
		q := s.answerOnce(c.answer)
		question := strings.Repeat("0123456789abcdef", 128)[:layout.MaxText] // the longest
		got := p.result(question)
		if asked := <-q; asked != question {
			t.Errorf("the server got a question of %d bytes, want %d, or others", len(asked), len(question))
		}
		s.mu.Lock()
		if slices.Contains(s.log, "reset request") {
			t.Errorf("the game took its own signal back: %v", s.log)
		}
		s.mu.Unlock()
		want(t, got, "result", c.result)
		if word, there := got["word"]; there != (c.answer == wordPong) || (there && word != wordPong) {
			t.Errorf("the answer %.10q is recorded as the word %v", c.answer, word)
		}
		if m.Load32(layout.Answer) != 0 || s.answer.on || len(got["heartbeats"].([]any)) != 3 {
			t.Errorf("after the answer %.10q: length %d, signalled %v, heartbeats %v", c.answer, m.Load32(layout.Answer), s.answer.on, got["heartbeats"])
		}
	}
	// Too long and empty: no result, the slot stays, the heartbeat comes.
	for _, length := range []uint32{layout.MaxText + 1, 0} {
		m.Store32(layout.Answer, length)
		_ = s.answer.Set()
		got := p.result("TS_INFO\tPING")
		want(t, got, "result", "")
		if steps(got) != askSteps+" 6.9a" || m.Load32(layout.Answer) != length || s.answer.on {
			t.Errorf("an answer of %d bytes: steps %s, length afterwards %d", length, steps(got), m.Load32(layout.Answer))
		}
		if wait := num(got["answer"].(map[string]any)["wait_ns"]); wait > 500e6 { // without the signal it takes 1000 ms
			t.Errorf("a signal left over ended the wait after %d ns", wait)
		}
	}
	// None: the question stays, and nothing happens during the wait.
	s.mu.Lock()
	s.log = nil
	s.mu.Unlock()
	got := p.result("TS_INFO\tPING")
	want(t, got, "result", "")
	if steps(got) != askSteps || m.Load32(layout.Request) != 12 || len(got["heartbeats"].([]any)) != 2 {
		t.Errorf("without an answer: steps %s, heartbeats %v", steps(got), got["heartbeats"])
	}
	if wait := num(got["answer"].(map[string]any)["wait_ns"]); wait < 990e6 {
		t.Errorf("the wait took %d ns", wait)
	}
	s.mu.Lock()
	if !reflect.DeepEqual(s.log, []string{"signal request", "signal request and wait answer", "reset answer"}) {
		t.Errorf("events: %v", s.log)
	}
	s.mu.Unlock()
	// An answer without a signal comes too late, but it stays (G-107, G-502).
	_ = s.answer.Reset()
	m.Write(layout.Text(layout.Answer), []byte("00"))
	m.Store32(layout.Answer, 2)
	got = p.result("TS_INFO\tPING")
	want(t, got, "result", "")
	left := make([]byte, 2)
	m.Read(left, layout.Text(layout.Answer))
	if m.Load32(layout.Answer) != 2 || string(left) != "00" || steps(got) != askSteps {
		t.Errorf("the answer without a signal: length %d, %q; steps %s", m.Load32(layout.Answer), left, steps(got))
	}
	// A late answer goes to the next question, which sees that it doesn't fit.
	s.putAnswer("00\t00")
	late := p.result("IS_SPEAKING_BULK\tIda")
	want(t, late, "result", "00\t00")
	want(t, late, "fits", false)
	want(t, late, "items", 2)
}

func TestLockIsFreeBetweenTheHolds(t *testing.T) {
	s, _, p := attached(t, Options{})
	for step, free := range map[string]bool{
		"4.1": true, "4.2": false, "4.4": false, "4.5": true, "4.6": true, "6.1": false, "6.4a": false, "6.4": false,
		"6.5": true, "6.6": true, "6.8": true, "6.9a": true, "6.9": true,
	} {
		_ = s.answer.Set()
		p.send(`{"cmd":"stop_at","step":"%s"}`, step)
		p.call("TS_INFO\tPING")
		want(t, p.next("stopped"), "step", step)
		if got := s.free(); got != free {
			t.Errorf("behind %s the lock is free: %v, want %v", step, got, free)
		}
		p.send(`{"cmd":"go_on"}`)
		want(t, p.next("resumed"), "by", "go_on")
		p.next("call")
	}
}

// The call thread is one thread for its whole life: a second hold that the
// first one had to be given back on would fail in the simulated lock.
func TestCallsStayOnOneThread(t *testing.T) {
	s, _, p := attached(t, Options{})
	for range 20 {
		p.send(`{"cmd":"stop_at","step":"5.5","for_ms":1}`)
		busy := make(chan struct{})
		go func() {
			for range 50 {
				go func() { time.Sleep(time.Millisecond) }()
			}
			close(busy)
		}()
		want(t, p.result("KILLED\tIda~"), "result", wordOK)
		<-busy
	}
	if !s.free() {
		t.Error("the lock wasn't given back")
	}
}

func TestBulk(t *testing.T) {
	t.Parallel()
	run := func(seed uint64, mixed bool) (texts []string) {
		s, _, p := attached(t, Options{Seed: seed, Mixed: mixed})
		s.serve(t, 10)
		p.send(`{"cmd":"bulk","questions":40,"min_names":2,"max_names":4,"pause_ms":0}`)
		last := int64(0)
		for i := 1; i <= 40; i++ {
			c := p.next("call")
			want(t, c, "cmd", "bulk")
			want(t, c, "fits", i%10 != 0)
			names := num(c["names"])
			if names < 2 || names > 4 || names == last {
				t.Errorf("question %d has %d names, the one before %d", i, names, last)
			}
			last = names
			texts = append(texts, c["hex"].(string))
		}
		want(t, p.next("done"), "cmd", "bulk")
		p.send(`{"cmd":"summary"}`)
		sum := p.next("summary")
		want(t, sum, "misfits", 4)
		want(t, sum, "answered", 40)
		want(t, sum["holds"].(map[string]any), "count", 80)
		return texts
	}
	first := run(5, false)
	if !reflect.DeepEqual(first, run(5, true)) {
		t.Error("the same seed gives other messages")
	}
	if reflect.DeepEqual(first, run(6, false)) {
		t.Error("another seed gives the same messages")
	}
	text, _ := hex.DecodeString(first[0])
	if !strings.Contains(string(text), ".1.1") {
		t.Errorf("no mark in %q", text)
	}
}

// events puts the records since the last look into one line: calls by their
// command and all others by their kind.
func (p *program) events(from int) string {
	var all []string
	for _, r := range p.seen[from:] {
		switch r["t"] {
		case "call":
			all = append(all, "call:"+r["cmd"].(string))
		case "done":
			all = append(all, "done:"+r["cmd"].(string))
		case "summary", "stopped":
			all = append(all, r["t"].(string))
		}
	}
	return strings.Join(all, " ")
}

// What comes during a bulk is done between two of its questions, in the order
// of sending. A second bulk waits, and so does all behind it (G-910).
func TestCommandsDuringABulk(t *testing.T) {
	t.Parallel()
	for _, pause := range []int64{0, 500} { // long enough that a slow computer doesn't miss it
		t.Run(fmt.Sprintf("pause %d", pause), func(t *testing.T) {
			s, _, p := attached(t, Options{})
			s.serve(t, 0)
			from := len(p.seen)
			p.send(`{"cmd":"stop_at","step":"6.8"}`)
			p.send(`{"cmd":"bulk","questions":4,"min_names":2,"max_names":5,"pause_ms":%d}`, pause)
			p.next("stopped")
			p.send(`{"cmd":"stop_at","step":"6.5"}`)
			p.call("KILLED\tA~")
			p.send(`{"cmd":"summary"}`)
			p.send(`{"cmd":"bulk","questions":2,"min_names":7,"max_names":8}`)
			p.call("KILLED\tB~")
			p.send(`{"cmd":"go_on"}`)
			one := p.next("call")
			between := p.next("call")
			want(t, between, "cmd", "call")
			want(t, p.next("summary"), "calls", 2)
			want(t, p.next("stopped"), "call", 3) // the stop caught the very next question
			p.send(`{"cmd":"go_on"}`)
			two := p.next("call")
			want(t, two, "cmd", "bulk")
			if d := num(two["begin_ns"]) - num(one["at_ns"]); d < pause*1e6 {
				t.Errorf("a pause of %d ns, want %d ms", d, pause)
			}
			if d := num(between["begin_ns"]) - num(one["at_ns"]); pause > 0 && d >= pause*1e6 {
				t.Errorf("the call came %d ns after the question, so not during the pause", d)
			}
			for range 2 {
				for p.next("done")["cmd"] != "bulk" {
				}
			}
			// B waits with the second bulk, and comes between its two questions.
			const wanted = "done:stop_at stopped call:bulk done:stop_at call:call summary stopped call:bulk call:bulk call:bulk done:bulk call:bulk call:call call:bulk done:bulk"
			if got := p.events(from); got != wanted {
				t.Errorf("the order was\n%s, want\n%s", got, wanted)
			}
		})
	}
}

// A silence delays the next question, also in a pause.
func TestSilenceDuringABulk(t *testing.T) {
	t.Parallel()
	for _, pause := range []int64{0, 100} {
		s, _, p := attached(t, Options{})
		s.serve(t, 0)
		p.send(`{"cmd":"stop_at","step":"6.8"}`)
		p.send(`{"cmd":"bulk","questions":2,"min_names":2,"max_names":5,"pause_ms":%d}`, pause)
		p.next("stopped")
		p.send(`{"cmd":"silent","for_ms":80}`)
		p.send(`{"cmd":"go_on"}`)
		one, two := p.next("call"), p.next("call")
		if d := num(two["begin_ns"]) - num(one["at_ns"]); d < (pause+80)*1e6 {
			t.Errorf("pause %d ms and silence 80 ms: the next question came after %d ns", pause, d)
		}
	}
}

// Every time that a command gives is kept by the shared clock, which the records
// are written with, also where Go's timers end too soon by that clock (G-909).
func TestTimesByTheSharedClock(t *testing.T) {
	t.Parallel()
	s := newSim()
	s.slow = true
	s.keepAlive(t)
	s.serve(t, 0)
	p := start(t, s, Options{})
	p.next("attach")
	atLeast := func(what string, from, to map[string]any, member string, ms int64) {
		t.Helper()
		if d := num(to[member]) - num(from["at_ns"]); d < ms*1e6 {
			t.Errorf("%s took %d ns, want at least %d ms", what, d, ms)
		}
	}
	p.send(`{"cmd":"stop_at","step":"6.8","for_ms":60}`)
	p.send(`{"cmd":"bulk","questions":2,"min_names":2,"max_names":5,"pause_ms":60}`)
	stopped := p.next("stopped")
	atLeast("a stop", stopped, p.next("resumed"), "at_ns", 60)
	one := p.next("call")
	atLeast("a pause", one, p.next("call"), "begin_ns", 60)

	p.send(`{"cmd":"stop_at","step":"6.8"}`)
	p.send(`{"cmd":"bulk","questions":2,"min_names":2,"max_names":5,"pause_ms":60}`)
	p.next("stopped")
	p.send(`{"cmd":"silent","for_ms":60}`)
	p.send(`{"cmd":"go_on"}`)
	one = p.next("call")
	atLeast("a pause with a silence", one, p.next("call"), "begin_ns", 120)

	p.send(`{"cmd":"summary"}`)
	before := p.next("summary")
	p.send(`{"cmd":"silent","for_ms":60}`)
	atLeast("a silence", before, p.next("done"), "at_ns", 60)
}

// A bulk text through call counts as the last question (G-505). With two
// numbers to choose from, the next one is certain: the same as before the call.
func TestCallCountsAsTheLastQuestion(t *testing.T) {
	t.Parallel()
	s, _, p := attached(t, Options{})
	s.serve(t, 0)
	one := func() int64 {
		p.send(`{"cmd":"bulk","questions":1,"min_names":2,"max_names":3}`)
		return num(p.next("call")["names"])
	}
	for n := one(); len(p.seen) < 30; {
		want(t, p.result(bulkCommand+strings.Repeat("\tA", int(5-n))), "names", int(5-n))
		if next := one(); next != n {
			t.Fatalf("after %d and then %d through call came %d", n, 5-n, next)
		}
	}
}

// The largest question of `bulk` fits, with a running number of 12 digits.
func TestBulkAlwaysFits(t *testing.T) {
	g := newGame(nil, Options{Seed: 1}, nil, nil)
	g.bulks = 999_999_999_998
	if n := len(g.bulkText(maxNames, maxNames)); n > layout.MaxText {
		t.Errorf("%d bytes", n)
	}
}

func TestBulkSize(t *testing.T) {
	r := random(1, 1)
	seen := map[int]bool{}
	last := 0
	for range 10_000 {
		n := bulkSize(r, 3, 5, last)
		if n < 3 || n > 5 || n == last {
			t.Fatalf("%d after %d", n, last)
		}
		seen[n], last = true, n
	}
	if len(seen) != 3 {
		t.Errorf("sizes %v", seen)
	}
	if bulkSize(r, 4, 4, 4) != 4 {
		t.Error("equal bounds")
	}
}

func TestItems(t *testing.T) {
	for result, n := range map[string]int{"": 0, "00": 1, "00\t": 1, "00\t\t00": 2, "\t": 0, "OK": 1, wordNotConnected: 1} {
		if got := countItems(result); got != n {
			t.Errorf("%q has %d items, want %d", result, got, n)
		}
	}
	for text, n := range map[string]int{"IS_SPEAKING_BULK": 0, "IS_SPEAKING_BULK\tA": 1, "IS_SPEAKING_BULK\tA\t\tB": 3, "IS_SPEAKING\tA": 0} {
		if got := bulkNames([]byte(text)); got != n {
			t.Errorf("%q has %d names, want %d", text, got, n)
		}
	}
}

func TestCommandsDuringACall(t *testing.T) {
	t.Parallel()
	s, _, p := attached(t, Options{})
	p.send(`{"cmd":"go_on"}`)
	want(t, p.next("acted"), "effect", false)
	p.send(`{"cmd":"stop_at","step":"5.5"}`)
	p.call("KILLED\tA~")
	p.next("stopped")
	p.send(`{"cmd":"close_box"}`)
	want(t, p.next("acted"), "effect", false)
	p.call("KILLED\tB~")
	p.send(`{"cmd":"summary"}`)
	p.send(`{"cmd":"go_on"}`)
	got := p.all("acted", "call", "call", "summary") // go_on doesn't wait behind the two
	want(t, got["acted"][0], "effect", true)
	a, b, sum := got["call"][0], got["call"][1], got["summary"][0]
	if num(a["call"]) != 1 || num(b["call"]) != 2 || num(b["begin_ns"]) < num(a["at_ns"]) {
		t.Errorf("the calls overlap: %v, %v", a, b)
	}
	want(t, sum, "calls", 2)
	if num(sum["at_ns"]) < num(b["at_ns"]) {
		t.Errorf("the summary came before the end of the second call: %v", sum)
	}
	p.send(`{"cmd":"stop_at","step":"5.8","for_ms":60}`)
	p.call("KILLED\tC~")
	stopped := p.next("stopped")
	want(t, stopped, "for_ms", 60)
	p.send(`{"cmd":"go_on"}`)
	got = p.all("acted", "resumed", "call")
	want(t, got["acted"][0], "effect", false)
	resumed := got["resumed"][0]
	want(t, resumed, "by", "time")
	if d := num(resumed["at_ns"]) - num(stopped["at_ns"]); d < 60e6 {
		t.Errorf("a stop of 60 ms took %d ns", d)
	}
	if c := got["call"][0]; num(c["at_ns"]) < num(resumed["at_ns"]) {
		t.Errorf("the call ended before its stop: %v, %v", c, resumed)
	}
	begin := s.Clock()
	p.send(`{"cmd":"silent","for_ms":100}`)
	p.call("KILLED\tD~")
	if c := p.next("call"); num(c["begin_ns"])-begin < 100e6 {
		t.Error("a call during the silence")
	}
}

func TestInputCloses(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"4.2", "4.6", "5.5", "5.8"} {
		s, m, p := attached(t, Options{})
		p.send(`{"cmd":"stop_at","step":"%s"}`, step)
		p.call("KILLED\tA~")
		p.next("stopped")
		p.call("KILLED\tB~")
		p.send(`{"cmd":"summary"}`)
		end := p.end(ExitOK)
		want(t, end, "skipped", 2)
		if m.Load16(layout.Count) != 1 || !s.free() || s.left {
			t.Errorf("stopped behind %s: the call wasn't finished, or the lock is still taken", step)
		}
	}
	// Stops and a box that the call only reaches after the input has closed.
	s, _, p := attached(t, Options{})
	for _, step := range []string{"4.6", "5.2", "5.8"} {
		p.send(`{"cmd":"stop_at","step":"%s"}`, step)
	}
	p.call("KILLED\t" + strings.Repeat("x", layout.MaxText) + "~")
	p.next("stopped")
	p.end(ExitOK)
	if !s.free() {
		t.Error("the lock wasn't given back after a stop and the box")
	}
	s, _, p = attached(t, Options{})
	p.call("KILLED\t" + strings.Repeat("x", layout.MaxText) + "~")
	p.next("box_open")
	p.end(ExitOK)
	if !s.free() {
		t.Error("the lock wasn't given back after the box")
	}
	s, _, p = attached(t, Options{})
	p.call(strings.Repeat("q", layout.MaxText+1))
	p.next("box_open")
	p.end(ExitQuestion)
	if s.free() {
		t.Error("the lock was given back after a question that was too long")
	}
	_, _, p = attached(t, Options{})
	p.send(`{"cmd":"silent","for_ms":3600000}`)
	p.end(ExitOK)
	// The pause of a bulk: its rest and what waits behind it are left out.
	s, _, p = attached(t, Options{})
	s.serve(t, 0)
	p.send(`{"cmd":"bulk","questions":5,"min_names":1,"max_names":2,"pause_ms":3600000}`)
	p.send(`{"cmd":"bulk","questions":5,"min_names":1,"max_names":2}`)
	p.call("KILLED\tA~")
	p.next("call")
	want(t, p.end(ExitOK), "skipped", 2)
	if got := p.events(0); got != "call:bulk" {
		t.Errorf("after the input was closed: %s", got)
	}
}

func TestBadCommands(t *testing.T) {
	_, _, p := attached(t, Options{})
	for _, line := range []string{
		`x`, `[]`, `{"cmd":"call"}`, `{"cmd":"call","text":"a","hex":"61"}`, `{"cmd":"call","hex":"6"}`, `{"cmd":"call","text":"a","step":"4.1"}`,
		`{"cmd":"nothing"}`, `{"cmd":"mission"}`, `{"cmd":"call","text":"a"} {}`, `{"cmd":"call","text":"a","other":1}`, "{\"cmd\":\"call\",\"text\":\"\xff\"}",
		`{"cmd":"stop_at"}`, `{"cmd":"stop_at","step":"7.1"}`, `{"cmd":"stop_at","step":"4.1","for_ms":-1}`, `{"cmd":"silent"}`,
		`{"cmd":"bulk","questions":1}`, `{"cmd":"bulk","questions":0,"min_names":1,"max_names":2}`, `{"cmd":"bulk","questions":1,"min_names":3,"max_names":2}`,
		`{"cmd":"bulk","questions":1,"min_names":1,"max_names":65}`,
	} {
		p.send("%s", line)
		if m := p.next("bad_command"); m["reason"] == "" {
			t.Errorf("%s: no reason", line)
		}
	}
	p.send(`{"cmd":"call","text":"KILLED\tIda~"}`)
	want(t, p.next("call"), "hex", hex.EncodeToString([]byte("KILLED\tIda~")))
}

func TestEveryByte(t *testing.T) {
	_, m, p := attached(t, Options{})
	text := make([]byte, 0, 256)
	for b := 255; b > 0; b-- {
		text = append(text, byte(b))
	}
	text = append(text, '~')
	want(t, p.result(string(text)), "result", wordOK)
	got := make([]byte, len(text))
	m.Read(got, layout.Slot(0)+4)
	if !bytes.Equal(got, text) {
		t.Errorf("got % x", got)
	}
}

func TestSpread(t *testing.T) {
	for _, ns := range []int64{0, 1, 127, 128, 129, 1000, 1_000_000, 123_456_789, 1<<62 + 5, 1<<63 - 1} {
		b := bucket(ns)
		if up := top(b); up < ns || float64(up) > float64(ns)*(1+1.0/64)+1 {
			t.Errorf("%d ns lie in bucket %d, which ends at %d", ns, b, up)
		}
	}
	var s spread
	for i := int64(1); i <= 1001; i++ {
		s.add(i * 1000)
	}
	if r := s.record(); r.Count != 1001 || r.LongestNS != 1_001_000 || r.MiddleNS < 501_000 || r.MiddleNS > 510_000 {
		t.Errorf("%+v", r)
	}
}
