//go:build windows && amd64

package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/game"
)

const (
	callSteps   = "4.1 4.2 4.3 4.4 4.5"
	queueSteps  = callSteps + " 4.6 5.1 5.2 5.3 5.4 5.5 5.6 5.7 5.8"
	silentSteps = callSteps + " 4.6 6.1 6.2 6.3 6.4a 6.4b 6.5 6.6 6.7 6.8"
	answerSteps = silentSteps + " 6.9a 6.9b 6.9c"

	longest = 2044 // bytes that fit into a slot
)

func wantSteps(t testing.TB, c game.CallRecord, want string) {
	t.Helper()
	if got := stepNames(c); got != want {
		t.Errorf("call %d: steps %s, want %s", c.Number, got, want)
	}
}

func wantRefusal(t testing.TB, c game.CallRecord, number uint32) {
	t.Helper()
	if c.Result == nil || !strings.HasPrefix(*c.Result, "TFAR ERR ") || c.ErrorNumber == nil || (number != 0 && *c.ErrorNumber != number) {
		t.Errorf("result %v with error %v, want TFAR ERR with error %d", deref(c.Result), deref(c.ErrorNumber), number)
	}
	t.Logf("result %v, error %v", deref(c.Result), deref(c.ErrorNumber))
}

func deref[V any](p *V) any {
	if p == nil {
		return "none"
	}
	return *p
}

func TestH01ObjectsAppearOneByOne(t *testing.T) {
	g := newGame(t)
	into[game.AttachRecord](g.program, "attach")
	wantResult(t, g.call("DFRAME~"), wordNotConnected)
	s := newServer(t)
	for i, what := range allObjects {
		if r := s.create(what); len(r.Existed) != 0 {
			t.Errorf("%s existed: the fake game has created it", what)
		}
		if what == "memory" {
			s.do("write", always)
		}
		c := g.call("DFRAME~")
		a := into2[game.AttachRecord](g.program, "attach", c.Number)
		if !slices.Equal(a.Opened, []string{what}) {
			t.Errorf("with %s there the game opened %v", what, a.Opened)
		}
		if i < 3 {
			wantResult(t, c, wordNotConnected)
			if a.Object != allObjects[i+1] || deref(a.ErrorNumber) != uint32(2) {
				t.Errorf("the game stopped at %s with error %v, want %s and 2", a.Object, deref(a.ErrorNumber), allObjects[i+1])
			}
		} else {
			wantResult(t, c, wordOK)
		}
	}
	// It keeps all four, with their contents, although the server closes them.
	s.do("write", object{"settings": 77})
	s.do("close", object{"what": allObjects})
	if r := s.create(allObjects...); len(r.Existed) != 4 {
		t.Errorf("only %v live on after the server has closed them", r.Existed)
	}
	if b := s.do("bytes", object{"from": 24, "to": 25}).Hex; b != "4d" {
		t.Errorf("the settings byte is %s, want 4d", b)
	}
	// Attached is attached: no further try, and no look at the size.
	s.do("write", object{"size": 5})
	g.call("DFRAME~")
	c := g.call("DFRAME~")
	wantResult(t, c, wordOK)
	for _, l := range g.records("attach") {
		if a := decode[game.AttachRecord](t, l); a.Call > 5 {
			t.Errorf("tried to attach again in call %d", a.Call)
		}
	}
}

// into2 finds the record of a kind that belongs to a call, wherever it is.
func into2[R any](p *program, kind string, call int64) R {
	p.t.Helper()
	l, _ := p.wait(0, fmt.Sprintf("%s of call %d", kind, call), func(l line) bool {
		return l.T == kind && decode[struct {
			Call int64 `json:"call"`
		}](p.t, l).Call == call
	})
	return decode[R](p.t, l)
}

func (p *program) records(kind string) []line {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []line
	for _, l := range p.lines {
		if l.T == kind {
			all = append(all, l)
		}
	}
	return all
}

func TestH01AnyOrder(t *testing.T) {
	s, g := newServer(t), newGame(t)
	for i := len(allObjects) - 1; i >= 0; i-- { // the memory first: that alone doesn't help
		wantResult(t, g.call("DFRAME~"), wordNotConnected)
		s.create(allObjects[i])
		if allObjects[i] == "memory" {
			s.do("write", always)
		}
	}
	wantResult(t, g.call("DFRAME~"), wordOK)
}

func TestH01WrongSize(t *testing.T) {
	for _, size := range []uint32{4096, 618_496, 626_688, 1_048_576} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s := newServer(t)
			s.create("request_event", "answer_event", "lock")
			s.do("create", object{"what": []string{"memory"}, "size": size})
			g := newGame(t)
			if size > 618_624 {
				s.do("write", always)
				wantResult(t, g.call("DFRAME~"), wordOK)
				return
			}
			s.do("fill", nil)
			s.do("snapshot", object{"name": "s"})
			for range 2 {
				c := g.call("DFRAME~")
				wantRefusal(t, c, 0)
				wantSteps(t, c, "")
			}
			s.wantChanged("after two refused calls")
			// The game has given its handle back, so the memory is gone with the
			// server's and can be made anew.
			s.do("close", object{"what": []string{"memory"}})
			if r := s.create("memory"); len(r.Existed) != 0 {
				t.Error("the game still holds the memory that it couldn't map")
			}
			s.do("write", always)
			wantResult(t, g.call("DFRAME~"), wordOK)
		})
	}
}

// Nobody gets a right with this, and with the others exactly the named ones, as
// Windows numbers them.
const nobody = "D:P"

func only(rights uint32) string { return fmt.Sprintf("D:P(A;;%#x;;;WD)", rights) }

func TestH01NoAccess(t *testing.T) {
	const denied, wrongKind = 5, 6
	for i, what := range allObjects {
		// The rights that the game has to ask for, each one missing in turn.
		less := map[string][]uint32{"lock": {0x1}, "memory": {0x4}}[what]
		if less == nil {
			less = []uint32{0x100000, 0x2}
		}
		cases := map[string]object{"nobody": {"security": nobody}, "another kind": {"kind": allObjects[(i+2)%4]}}
		for _, r := range less {
			cases[fmt.Sprintf("only %#x", r)] = object{"security": only(r)}
		}
		for name, c := range cases {
			t.Run(what+" "+name, func(t *testing.T) {
				s := newServer(t)
				s.create(slices.DeleteFunc(slices.Clone(allObjects), func(o string) bool { return o == what })...)
				c["what"] = []string{what}
				s.do("create", c)
				g := newGame(t)
				number := uint32(denied)
				if c["kind"] != nil {
					number = wrongKind
				}
				for range 2 { // at once, at every call
					call := g.call("DFRAME~")
					wantRefusal(t, call, number)
					wantSteps(t, call, "")
					if call.WholeNS > 100*ms {
						t.Logf("a refused call took %d ns", call.WholeNS)
					}
				}
			})
		}
	}
}

// With exactly the listed rights everything works, so the game asks for no
// more, and the cases above show that it asks for no less.
func TestH01ExactRights(t *testing.T) {
	s := newServer(t)
	s.do("create", object{"what": []string{"request_event", "answer_event"}, "security": only(0x100002)})
	s.do("create", object{"what": []string{"lock"}, "security": only(0x100000)})
	s.do("create", object{"what": []string{"memory"}, "security": only(0x2)})
	s.do("write", always)
	g := attachedGame(t)
	wantResult(t, g.call("DFRAME~"), wordOK)
	s.do("serve", object{"every_ms": 5})
	wantResult(t, g.call("IS_SPEAKING_BULK\tA\tB"), "00\t00")
}

// writes says which fields a step writes, and nothing else may change (G-107).
func writes(step string, slot int) []string {
	switch step {
	case "4.3", "5.2", "6.2", "6.9a":
		return []string{"game_heartbeat"}
	case "5.5":
		return []string{"count"}
	case "5.6":
		return []string{fmt.Sprintf("queue_%d_length", slot)}
	case "5.7":
		return []string{fmt.Sprintf("queue_%d_text", slot)}
	case "6.4a":
		return []string{"question_length"}
	case "6.4b":
		return []string{"question_text"}
	case "6.9c":
		return []string{"answer_length"}
	}
	return nil
}

// Every step is reached, the game stops behind it, and up to then exactly the
// writes of the steps before it are in the memory. The bytes that nothing has
// to write hold a pattern.
func TestH02H18EveryStep(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		for round := range 3 {
			if !mixed && round > 0 {
				continue
			}
			t.Run(fmt.Sprintf("mixed %v seed %d", mixed, round+1), func(t *testing.T) {
				everyStep(t, fmt.Sprintf("-mixed-order=%v", mixed), fmt.Sprintf("-seed=%d", round+1))
			})
		}
	}
}

func everyStep(t *testing.T, args ...string) {
	s := newServer(t)
	s.create(allObjects...)
	s.do("fill", nil)
	s.do("write", object{"count": 3, "settings": 1, "answer_length": 0, "server_age_ms": -3_600_000})
	g := attachedGame(t, args...)
	s.do("snapshot", object{"name": "s"})
	s.wantChanged("while nothing calls")

	walk := func(text string, steps []string, between func(step string)) (seen []string, c game.CallRecord) {
		for _, step := range steps {
			g.stopAt(step)
		}
		g.begin(text)
		for range steps {
			step := string(into[game.StopRecord](g.program, "stopped").Step)
			seen = append(seen, step)
			if step == "5.7" || step == "6.4b" { // not a byte behind the text
				for _, c := range s.do("compare", object{"name": "s"}).Changed {
					if c.To-c.From > len(text) {
						t.Errorf("behind %s %d bytes have changed, the text has %d", step, c.To-c.From, len(text))
					}
				}
			}
			s.wantChanged("behind "+step, writes(step, 3)...)
			if between != nil {
				between(step)
			}
			g.goOn()
			if r := into[game.StopRecord](g.program, "resumed"); string(r.Step) != step || r.By != "go_on" {
				t.Errorf("the stop behind %s ended behind %s by %s", step, r.Step, r.By)
			}
		}
		return seen, g.called()
	}
	sorted := func(list []string) string {
		list = slices.Clone(list)
		slices.Sort(list)
		return strings.Join(list, " ")
	}

	message := "DFRAME\tmark.1~"
	steps := strings.Fields(queueSteps)
	seen, c := walk(message, steps, nil)
	s.wantChanged("after the message")
	wantResult(t, c, wordNeedConfig)
	if sorted(seen) != sorted(steps) || strings.Join(seen, " ") != stepNames(c) {
		t.Errorf("stopped behind %v, recorded %s", seen, stepNames(c))
	}
	if got := s.do("place", object{"place": 3}); got.Hex != hex.EncodeToString([]byte(message)) {
		t.Errorf("place 3 holds %s", got.Hex)
	}

	question := "IS_SPEAKING_BULK\tIda.1\tPer.2"
	steps = append(strings.Fields(answerSteps), "6.4", "6.9")
	held := map[string]bool{"6.1": true, "6.2": true, "6.3": true, "6.4a": true, "6.4b": true, "6.4": true, "4.2": true, "4.3": true, "4.4": true}
	seen, c = walk(question, steps, func(step string) {
		if held[step] {
			s.lockIs("timeout")
		} else {
			s.lockIs("granted")
		}
		requested, answered := s.signalled("request_event"), s.signalled("answer_event")
		wantRequested := map[string]bool{"6.6": true, "6.7": true, "6.8": true, "6.9a": true, "6.9b": true, "6.9c": true, "6.9": true}[step]
		if requested != wantRequested || answered != (step == "6.7") {
			t.Errorf("behind %s: request signalled %v, answer signalled %v", step, requested, answered)
		}
		if step == "6.6" {
			// The first signal is taken back; only the second can come after it.
			s.reset("request_event")
			s.do("answer", object{"text": "00\t01"})
			s.do("snapshot", object{"name": "s"})
		}
	})
	s.wantChanged("after the question")
	wantResult(t, c, "00\t01")
	if !s.signalled("request_event") {
		t.Error("the game took its own signal back")
	}
	if deref(c.Fits) != true {
		t.Errorf("fits: %v", deref(c.Fits))
	}
	if sorted(seen) != sorted(steps) {
		t.Errorf("stopped behind %v, want %v", seen, steps)
	}
	if got := s.do("read", nil).Memory; got.QuestionHex != hex.EncodeToString([]byte(question)) {
		t.Errorf("the question slot holds %s", got.QuestionHex)
	}

	// Without an answer the question stays, and only the two heartbeats before
	// the wait have come.
	c = g.call("TS_INFO\tPING")
	wantResult(t, c, "")
	s.wantChanged("after a question without an answer", "game_heartbeat", "question_length", "question_text")
	if len(c.Heartbeats) != 2 {
		t.Errorf("%d heartbeats, want 2", len(c.Heartbeats))
	}
	// A stop with a time ends by itself.
	g.send(object{"cmd": "stop_at", "step": "4.5", "for_ms": 50})
	g.begin("KILLED\tA~")
	from := g.stopped("4.5")
	to := into[game.StopRecord](g.program, "resumed")
	if d := to.AtNS - from.AtNS; to.By != "time" || to.Call != from.Call || d < 50*ms {
		t.Errorf("a stop of 50 ms ended by %s after %d ns", to.By, d)
	}
	g.called()
}

// The example of spec-adapter 3.2, byte by byte, written by the fake game and
// read at fixed positions that come from neither program.
func TestExampleOfTheSpecification(t *testing.T) {
	s, g := both(t)
	g.stopAt("6.8")
	g.begin("IS_SPEAKING_BULK\tIda\tPer Holm")
	if on := s.do("event", object{"what": []string{"request_event"}, "do": "wait", "wait_ms": 5000}); !on.Signalled {
		t.Fatal("no signal")
	}
	question, _ := hex.DecodeString(s.do("bytes", object{"from": 128, "to": 128 + 4 + 29}).Hex)
	s.do("answer", object{"text": "00\t00"})
	g.stopped("6.8")
	answer, _ := hex.DecodeString(s.do("bytes", object{"from": 2176, "to": 2176 + 9}).Hex)
	g.goOn()
	c := g.called()
	for i, want := range []byte("\x1d\x00\x00\x00IS_SPEAKING_BULK\tIda\tPer Holm") {
		if question[i] != want {
			t.Errorf("byte %d is %#x, want %#x", 128+i, question[i], want)
		}
	}
	for i, want := range []byte("\x05\x00\x00\x0000\t00") {
		if answer[i] != want {
			t.Errorf("byte %d is %#x, want %#x", 2176+i, answer[i], want)
		}
	}
	wantResult(t, c, "00\t00")
}

func TestH03ServerHeartbeat(t *testing.T) {
	for _, h := range []struct {
		name  string
		write object
		alive bool
	}{
		{"0 ms old", object{"server_age_ms": 0}, true},
		{"950 ms old", object{"server_age_ms": 950}, true},
		{"1050 ms old", object{"server_age_ms": 1050}, false},
		{"5000 ms old", object{"server_age_ms": 5000}, false},
		{"value 0", object{"server_heartbeat": 0}, false},
		{"value 1", object{"server_heartbeat": 1}, false},
		{"in the future", object{"server_age_ms": -60_000}, true},
	} {
		inTime(t, h.name, func(t *testing.T, late func(string, ...any)) {
			s, g := both(t)
			g.stopAt("4.3")
			g.begin("KILLED\tIda~")
			g.stopped("4.3")
			wrote := s.do("write", h.write)
			g.goOn()
			c := g.called()
			if d := at(t, c, "4.4") - wrote.BeginNS; h.name == "950 ms old" && d > 45*ms {
				late("the heartbeat was read %d ns after it was written", d)
				return
			}
			if deref(c.Alive) != h.alive {
				t.Errorf("alive %v, want %v", deref(c.Alive), h.alive)
			}
			m := s.do("read", nil).Memory
			if len(c.Heartbeats) == 0 {
				t.Fatal("the call wrote no heartbeat")
			}
			if h.alive {
				wantResult(t, c, wordOK)
				wantSteps(t, c, queueSteps)
			} else {
				wantResult(t, c, wordNotConnected)
				wantSteps(t, c, callSteps)
				if m.Count != 0 || len(c.Heartbeats) != 1 {
					t.Errorf("count %d and %d heartbeats, want 0 and 1", m.Count, len(c.Heartbeats))
				}
			}
			if m.GameHeartbeat != c.Heartbeats[len(c.Heartbeats)-1] {
				t.Errorf("the memory holds %d, the record says %v", m.GameHeartbeat, c.Heartbeats)
			}
		})
	}
	t.Run("own heartbeat", func(t *testing.T) {
		s, g := both(t)
		hello := into2Hello(s.program)
		c := g.call("KILLED\tIda~")
		if len(c.Heartbeats) == 0 {
			t.Fatal("the call wrote no heartbeat")
		}
		// Steps of 100 ns since 1970, from the UTC clock. The test server's own
		// clock tells the time of the steps before and behind the heartbeat.
		utc := func(step string) int64 { return hello.UTC + (at(t, c, step)-hello.AtNS)/100 }
		if from, to := utc("4.2")-5*ms/100, utc("4.3")+5*ms/100; c.Heartbeats[0] < from || c.Heartbeats[0] > to {
			t.Errorf("the heartbeat is %d, want between %d and %d", c.Heartbeats[0], from, to)
		}
		s.do("snapshot", object{"name": "s"})
		time.Sleep(300 * time.Millisecond)
		s.wantChanged("while nothing calls")
	})
}

func into2Hello(p *program) serverRecord {
	l, _ := p.wait(0, "hello", func(l line) bool { return l.T == "hello" })
	return decode[serverRecord](p.t, l)
}

func TestH04Results(t *testing.T) {
	s, g := both(t)
	for settings, want := range []string{wordOK, wordNeedConfig, wordOK} {
		s.do("write", object{"settings": settings})
		for _, text := range []string{"DFRAME~", "D~", "Dother\tx~"} {
			c := g.call(text)
			wantResult(t, c, want)
			wantSteps(t, c, queueSteps)
		}
		wantResult(t, g.call("KILLED\tDora~"), wordOK)
		wantResult(t, g.call("no such command\t\t\xff~~"), wordOK)
	}
	s.do("take", nil)

	// Nothing at all.
	s.do("snapshot", object{"name": "s"})
	for _, text := range []string{"", "\x00KILLED\tIda~"} {
		c := g.call(text)
		wantResult(t, c, "")
		wantSteps(t, c, "")
	}
	s.wantChanged("after two empty texts")

	// Until part 2 the game refuses these before the first step.
	for _, text := range []string{"MISSIONEND~", "M~", "Mother\tx~"} {
		g.begin(text)
		if r := into[game.RefusedRecord](g.program, "refused"); r.Hex != hex.EncodeToString([]byte(text)) {
			t.Errorf("%q: %+v", text, r)
		}
	}
	s.wantChanged("after the refused texts")

	answered := func(text string, answer object) game.CallRecord {
		t.Helper()
		g.stopAt("6.6")
		g.begin(text)
		g.stopped("6.6")
		s.do("answer", answer)
		g.goOn()
		return g.called()
	}
	full := strings.Repeat("0123456789abcdef", 128)[:longest]
	c := answered("TS_INFO\tVERSION", object{"text": full})
	wantResult(t, c, full)
	wantSteps(t, c, answerSteps)
	if c = answered("TS_INFO\tPING", object{"text": "PONG"}); c.Word != wordPong {
		t.Errorf("PONG is recorded as the word %q", c.Word)
	}
	if c = answered("TS_INFO\tPING", object{"text": "PING"}); c.Word != "" {
		t.Errorf("PING is recorded as the word %q", c.Word)
	}
	wantResult(t, answered("M", object{"text": "x"}), "x")
	wantResult(t, answered("TS_INFO\tCHANNEL", object{"text": "ab\x00cd"}), "ab")
	c = answered("KILLED\tIda\x00~", object{"text": "q"})
	wantResult(t, c, "q")
	if c.Kind != "question" || c.Length != 10 {
		t.Errorf("a byte 0 before the ~: %s of %d bytes, want a question of 10", c.Kind, c.Length)
	}

	// G-303: somebody else can have the lock here, and change the memory.
	g.stopAt("4.6")
	g.begin("KILLED\tIda~")
	g.stopped("4.6")
	s.lockIs("granted")
	s.do("write", object{"count": 0, "server_heartbeat": 0})
	g.goOn()
	wantResult(t, g.called(), wordOK) // the server isn't looked at again
	if n := s.do("read", nil).Memory.Count; n != 1 {
		t.Errorf("count %d, want 1", n)
	}
	wantResult(t, g.call("KILLED\tIda~"), wordNotConnected)
}

func TestH04NothingDuringAWait(t *testing.T) {
	inTime(t, "wait", func(t *testing.T, late func(string, ...any)) {
		s, g := both(t)
		g.stopAt("6.6")
		g.begin("TS_INFO\tPING")
		g.stopped("6.6")
		s.do("snapshot", object{"name": "s"})
		g.begin("KILLED\tIda~") // has to wait until the question is over
		g.goOn()
		var looks []serverRecord
		for range 6 {
			time.Sleep(100 * time.Millisecond)
			looks = append(looks, s.do("compare", object{"name": "s"}))
		}
		question, message := g.called(), g.called()
		if wholeWait(t, late, question) {
			return
		}
		end := question.Answer.BeginNS + question.Answer.WaitNS
		if last := looks[len(looks)-1]; last.AtNS > end {
			late("the last look came %d ns after the wait", last.AtNS-end)
			return
		}
		for i, look := range looks {
			if len(look.Changed) != 0 {
				t.Errorf("look %d during the wait: changed %v", i, look.Changed)
			}
		}
		wantResult(t, question, "")
		if message.BeginNS < question.AtNS {
			t.Error("the second call began before the first was over")
		}
	})
}

// wholeWait checks a wait for an answer that has to run out. It returns true if
// it was too long or too short, and the rest isn't worth judging.
func wholeWait(t *testing.T, late func(string, ...any), c game.CallRecord) bool {
	t.Helper()
	a := answerWait(t, c)
	if a.Signalled || a.WaitNS < 980*ms {
		t.Errorf("the wait for an answer ended early: %+v", a)
		return true
	}
	return tooLong(t, late, "the wait for an answer", a.BeginNS, a.WaitNS, 1060*ms)
}

func TestH04LostTexts(t *testing.T) {
	message := map[string]string{"D": "DFRAME~", "K": "KILLED\tIda~"}
	for _, way := range []string{"timeout", "abandoned", "full", "too_long"} {
		for _, kind := range []string{"D", "K"} {
			for settings := range 2 {
				t.Run(fmt.Sprintf("%s %s settings %d", way, kind, settings), func(t *testing.T) {
					s, g := both(t)
					s.do("write", object{"settings": settings})
					text := message[kind]
					lost := map[string]string{"timeout": "lock"}[way]
					if lost == "" {
						lost = way
					}
					if way == "full" {
						s.do("write", object{"count": 301})
					}
					if way == "too_long" {
						text = text[:len(text)-1] + strings.Repeat("x", longest) + "~"
					}
					g.stopAt("4.6")
					g.begin(text)
					g.stopped("4.6")
					s.do("snapshot", object{"name": "s"})
					if way == "timeout" || way == "abandoned" {
						s.give("b", "lock", object{"wait_ms": 1000})()
					}
					if way == "abandoned" {
						s.give("b", "die", nil)()
					}
					g.goOn()
					if way == "too_long" {
						into[game.BoxRecord](g.program, "box_open")
						g.send(object{"cmd": "close_box"})
					}
					c := g.called()
					want := wordOK
					if kind == "D" && settings == 1 {
						want = wordNeedConfig
					}
					wantResult(t, c, want)
					if c.Lost != lost {
						t.Errorf("lost by %q, want %q", c.Lost, lost)
					}
					if way == "full" || way == "too_long" {
						s.wantChanged("after the lost text", "game_heartbeat")
					} else {
						s.wantChanged("after the lost text")
					}
					// If the first wait fails, neither exception holds.
					if way == "timeout" {
						wantResult(t, g.call(text), wordNotConnected)
					}
				})
			}
		}
	}
}

// G-308: a settings byte that changes to 1 at the last moment still counts, for
// a text that was queued and for one that was lost.
func TestH04SettingsAreReadLast(t *testing.T) {
	for _, way := range []string{"queued", "full", "too_long", "timeout"} {
		inTime(t, way, func(t *testing.T, late func(string, ...any)) {
			s, g := both(t)
			text, before, lost := "DFRAME~", "5.8", way
			switch way {
			case "queued":
				lost = ""
			case "full":
				s.do("write", object{"count": 301})
			case "too_long":
				text = "D" + strings.Repeat("x", longest) + "~"
			case "timeout":
				before, lost = "4.6", "lock"
			}
			g.stopAt(before)
			g.begin(text)
			if way == "too_long" {
				into[game.BoxRecord](g.program, "box_open")
				g.send(object{"cmd": "close_box"})
			}
			g.stopped(before)
			var wrote serverRecord
			if way == "timeout" {
				s.give("b", "lock", object{"wait_ms": 1000})()
				g.goOn()
				time.Sleep(100 * time.Millisecond)
				wrote = s.do("write", object{"settings": 1})
			} else {
				wrote = s.do("write", object{"settings": 1})
				g.goOn()
			}
			c := g.called()
			if way == "timeout" {
				if rec := lockWait(t, c, "second"); wrote.BeginNS < rec.BeginNS || wrote.AtNS > rec.BeginNS+rec.WaitNS {
					late("the byte was written at %d, outside the wait %+v", wrote.AtNS, rec)
					return
				}
			}
			wantResult(t, c, wordNeedConfig)
			if c.Lost != lost {
				t.Errorf("lost by %q, want %q", c.Lost, lost)
			}
		})
	}
}

func TestH05LockIsHeld(t *testing.T) {
	for _, hold := range []int{400, 600} {
		for _, wait := range []string{"first", "second"} {
			for _, text := range []string{"KILLED\tIda~", "TS_INFO\tPING"} {
				kind := "message"
				if !strings.HasSuffix(text, "~") {
					kind = "question"
				}
				inTime(t, fmt.Sprintf("%d ms %s wait %s", hold, wait, kind), func(t *testing.T, late func(string, ...any)) {
					s, g := both(t)
					before := map[string]string{"first": "4.1", "second": "4.6"}[wait]
					g.stopAt(before)
					g.begin(text)
					g.stopped(before)
					s.do("snapshot", object{"name": "s"})
					s.give("b", "lock", object{"wait_ms": 1000})()
					g.goOn()
					s.give("b", "sleep", object{"wait_ms": hold})
					released := s.give("b", "unlock", nil)()
					if hold == 400 && kind == "question" {
						s.do("serve", object{"every_ms": 5, "text": wordPong})
					}
					c := g.called()
					rec := lockWait(t, c, wait)
					if rec.Outcome == "timeout" && rec.WaitNS < 480*ms {
						t.Errorf("the game gave up early: %+v", rec)
						return
					}
					if tooLong(t, late, "the wait for the lock", rec.BeginNS, rec.WaitNS, 560*ms) {
						return
					}
					// How much of the wait the lock was held for: at least held, and
					// less than free.
					held, free := released.AtNS-rec.BeginNS, released.Released-rec.BeginNS
					if hold == 400 {
						if held < 300*ms || free > 480*ms {
							late("the lock got free %d to %d ns after the wait began, want about 400 ms", held, free)
							return
						}
						wantResult(t, c, map[string]string{"message": wordOK, "question": wordPong}[kind])
						if rec.Outcome != "granted" || rec.WaitNS < held {
							t.Errorf("the wait: %+v, and the lock was held for %d ns of it", rec, held)
						}
						return
					}
					if held < 560*ms {
						late("the lock was held for only %d ns of the wait", held)
						return
					}
					if rec.Outcome != "timeout" {
						t.Errorf("the wait: %+v", rec)
					}
					wantFailed(t, s, c, wait, kind)
				})
			}
		}
	}
}

// lockWait is the first or the second wait for the lock.
func lockWait(t *testing.T, c game.CallRecord, which string) *game.LockRecord {
	t.Helper()
	rec := c.Lock1
	if which == "second" {
		rec = c.Lock2
	}
	if rec == nil {
		t.Fatalf("no %s wait in the record", which)
	}
	return rec
}

// wantFailed checks a call whose wait for the lock has failed.
func wantFailed(t *testing.T, s testServer, c game.CallRecord, wait, kind string) {
	t.Helper()
	switch {
	case wait == "first":
		wantResult(t, c, wordNotConnected)
		wantSteps(t, c, "4.1")
	case kind == "message":
		wantResult(t, c, wordOK)
		wantSteps(t, c, callSteps+" 4.6")
	default:
		wantResult(t, c, "")
		wantSteps(t, c, callSteps+" 4.6")
	}
	s.wantChanged("after a call without the lock")
	if s.signalled("request_event") || s.signalled("answer_event") {
		t.Error("an event is signalled after a call without the lock")
	}
}

func TestH05LockIsAbandoned(t *testing.T) {
	for _, wait := range []string{"first", "second"} {
		for _, text := range []string{"KILLED\tIda~", "TS_INFO\tPING"} {
			kind := "message"
			if !strings.HasSuffix(text, "~") {
				kind = "question"
			}
			inTime(t, wait+" wait "+kind, func(t *testing.T, late func(string, ...any)) {
				s, g := both(t)
				before := map[string]string{"first": "4.1", "second": "4.6"}[wait]
				g.stopAt(before)
				g.begin(text)
				g.stopped(before)
				s.do("snapshot", object{"name": "s"})
				s.give("b", "lock", object{"wait_ms": 1000})()
				s.give("b", "die", nil)()
				g.goOn()
				c := g.called()
				rec := lockWait(t, c, wait)
				if rec.Outcome != "abandoned" {
					t.Errorf("the wait: %+v", rec)
				}
				if n := len(c.Holds); n == 0 || !c.Holds[n-1].Kept || c.Holds[n-1].EndNS != nil {
					t.Errorf("the holds: %+v", c.Holds)
				}
				wantFailed(t, s, c, wait, kind)
				for range 3 {
					later := g.call("KILLED\tIda~")
					wantResult(t, later, wordOK)
					if own := lockWait(t, later, "first"); tooLong(t, late, "the owner's wait for its own lock", own.BeginNS, own.WaitNS, 100*ms) {
						return
					}
					s.lockIs("timeout")
				}
				if n := s.do("read", nil).Memory.Count; n != 3 {
					t.Errorf("count %d, want 3", n)
				}
				if code := g.end(); code != codeInputClosed {
					t.Errorf("the game ended with %d", code)
				}
				s.lockIs("abandoned") // it had the lock until its end
			})
		}
	}
}

func TestH05TooLong(t *testing.T) {
	for _, mixed := range []string{"-mixed-order=false", "-mixed-order=true"} {
		t.Run(mixed, func(t *testing.T) {
			s, g := both(t, mixed)
			fits := g.call("KILLED\t" + strings.Repeat("x", longest-8) + "~")
			wantResult(t, fits, wordOK)
			if fits.Length != longest || fits.Lost != "" {
				t.Errorf("a text of %d bytes: %+v", longest, fits)
			}
			if p := s.do("place", object{"place": 0}); p.Length != longest || p.Hex != fits.Hex {
				t.Errorf("the longest message has the length %d in its place, or other bytes", p.Length)
			}
			for range 8 {
				g.stopAt("4.6")
				g.begin("KILLED\t" + strings.Repeat("x", longest-7) + "~")
				g.stopped("4.6")
				s.do("snapshot", object{"name": "s"})
				g.goOn()
				into[game.BoxRecord](g.program, "box_open")
				s.wantChanged("when the box opens", "game_heartbeat")
				time.Sleep(50 * time.Millisecond)
				s.lockIs("timeout")
				g.send(object{"cmd": "close_box"})
				c := g.called()
				wantResult(t, c, wordOK)
				if c.Length != longest+1 || c.Lost != "too_long" {
					t.Errorf("%d bytes, lost by %q", c.Length, c.Lost)
				}
				s.lockIs("granted")
				s.wantChanged("after the box")
			}
		})
	}
}

func TestH06QueueFillsUp(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		t.Run(fmt.Sprintf("mixed %v", mixed), func(t *testing.T) {
			s, g := both(t, fmt.Sprintf("-mixed-order=%v", mixed))
			text := func(i int) string { return fmt.Sprintf("KILLED\tIda.%d%s~", i, strings.Repeat("-", i%50)) }
			for i := range 305 {
				g.begin(text(i))
			}
			orders := map[string]int{}
			for i := range 305 {
				c := g.called()
				wantResult(t, c, wordOK)
				if len(c.Heartbeats) != 2 || c.Heartbeats[1] < c.Heartbeats[0] {
					t.Errorf("message %d: heartbeats %v", i, c.Heartbeats)
				}
				if i > 300 {
					if c.Lost != "full" {
						t.Errorf("message %d is lost by %q, want full", i, c.Lost)
					}
					continue
				}
				if deref(c.Slot) != i || c.Lost != "" {
					t.Errorf("message %d is in slot %v, lost by %q", i, deref(c.Slot), c.Lost)
				}
				orders[strings.TrimPrefix(stepNames(c), callSteps+" 4.6 ")]++
			}
			if n := s.do("read", nil).Memory.Count; n != 301 {
				t.Errorf("the count is %d, want 301", n)
			}
			for _, i := range []int{0, 1, 299, 300} {
				if p := s.do("place", object{"place": i}); p.Hex != hex.EncodeToString([]byte(text(i))) {
					t.Errorf("place %d holds %s", i, p.Hex)
				}
			}
			if !mixed && len(orders) != 1 {
				t.Errorf("the orders %v in the ordinary setting", orders)
			}
			if mixed && len(orders) < 30 { // of 36
				t.Errorf("only %d orders in 301 messages", len(orders))
			}
			for order := range orders {
				at := func(step string) int { return slices.Index(strings.Fields(order), step) }
				for _, write := range []string{"5.5", "5.6", "5.7"} {
					if at(write) < at("5.3") || at(write) < at("5.4") {
						t.Errorf("%s comes before a check: %s", write, order)
					}
				}
			}
			if n := len(g.records("slot_300")); n != 1 {
				t.Errorf("%d records of slot 300, want 1", n)
			}
			s.do("take", nil)
			texts := s.records("text")
			if len(texts) != 301 {
				t.Fatalf("the test server took %d texts", len(texts))
			}
			for i, l := range texts {
				if r := decode[serverRecord](t, l); r.Place != i || r.Hex != hex.EncodeToString([]byte(text(i))) {
					t.Errorf("text %d: place %d, %s", i, r.Place, r.Hex)
				}
			}
			wantResult(t, g.call("KILLED\tnext~"), wordOK)
			if p := s.do("place", object{"place": 0}); p.Hex != hex.EncodeToString([]byte("KILLED\tnext~")) {
				t.Error("the first message after the queue was emptied isn't in slot 0")
			}
		})
	}
}

// Another program changes the count behind the check. The place of the text and
// the new count have to belong together all the same.
func TestH06CountChanges(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		for _, to := range []int{0, 301} {
			t.Run(fmt.Sprintf("mixed %v to %d", mixed, to), func(t *testing.T) {
				s, g := both(t, fmt.Sprintf("-mixed-order=%v", mixed))
				seen := map[string]int{}
				for i := range 24 {
					text := fmt.Sprintf("KILLED\tIda.%d~", i)
					s.do("write", object{"count": 3})
					g.stopAt("5.4")
					g.begin(text)
					g.stopped("5.4")
					s.do("write", object{"count": to})
					g.goOn()
					c := g.called()
					wantResult(t, c, wordOK)
					if len(c.Heartbeats) != 2 {
						t.Errorf("%d heartbeats, want 2", len(c.Heartbeats))
					}
					count := s.do("read", nil).Memory.Count
					in := func(place int) bool {
						return s.do("place", object{"place": place}).Hex == hex.EncodeToString([]byte(text))
					}
					switch at0, at3 := in(0), in(3); {
					case at0 && !at3 && count == 1 && deref(c.Slot) == 0:
						seen["anew"]++
					case at3 && !at0 && count == 4 && deref(c.Slot) == 3:
						seen["checked"]++
					case to == 301 && !at0 && !at3 && count == 301 && c.Slot == nil && c.Lost == "full":
						if n := stepNames(c); strings.Contains(n, "5.5") || strings.Contains(n, "5.6") || strings.Contains(n, "5.7") {
							t.Errorf("dropped, but with the steps %s", n)
						}
						seen["anew"]++
					default:
						t.Errorf("in place 0: %v, in place 3: %v, count %d, recorded slot %v, lost by %q", at0, at3, count, deref(c.Slot), c.Lost)
					}
				}
				if seen["anew"] == 0 || mixed != (seen["checked"] > 0) {
					t.Errorf("where the number came from: %v", seen)
				}
			})
		}
		// Between the first and the last of the three writes nothing reads the
		// count again.
		t.Run(fmt.Sprintf("mixed %v between the writes", mixed), func(t *testing.T) {
			s, g := both(t, fmt.Sprintf("-mixed-order=%v", mixed))
			first := map[string]int{}
			for i := range 24 {
				text := fmt.Sprintf("KILLED\tIda.%d~", i)
				s.do("write", object{"count": 3})
				for _, step := range []string{"5.5", "5.6", "5.7"} {
					g.stopAt(step)
				}
				g.begin(text)
				step := string(into[game.StopRecord](g.program, "stopped").Step)
				first[step]++
				s.do("write", object{"count": 100})
				g.goOn()
				for range 2 {
					into[game.StopRecord](g.program, "stopped")
					g.goOn()
				}
				c := g.called()
				count := 4
				if step == "5.5" { // it has written already, and the 100 came after it
					count = 100
				}
				got := s.do("read", nil).Memory.Count
				if p := s.do("place", object{"place": 3}); got != count || deref(c.Slot) != 3 || p.Hex != hex.EncodeToString([]byte(text)) {
					t.Errorf("first %s: the count is %d, want %d; recorded slot %v; place 3 holds %s", step, got, count, deref(c.Slot), p.Hex)
				}
			}
			if (mixed && len(first) != 3) || (!mixed && first["5.5"] != 24) {
				t.Errorf("the first of the three was %v", first)
			}
		})
	}
}

func answerWait(t *testing.T, c game.CallRecord) *game.AnswerRecord {
	t.Helper()
	if c.Answer == nil {
		t.Fatalf("call %d has no wait for an answer: %s", c.Number, stepNames(c))
	}
	return c.Answer
}

func TestH07Answers(t *testing.T) {
	inTime(t, "missing, then late", func(t *testing.T, late func(string, ...any)) {
		s, g := both(t)
		c := g.call("IS_SPEAKING_BULK\tA\tB")
		wantResult(t, c, "")
		wantSteps(t, c, silentSteps)
		if len(c.Heartbeats) != 2 || c.Fits != nil {
			t.Errorf("%d heartbeats, fits %v", len(c.Heartbeats), deref(c.Fits))
		}
		if wholeWait(t, late, c) {
			return
		}
		m := s.do("read", nil).Memory
		if m.QuestionHex != c.Hex {
			t.Errorf("the question slot holds %s, want the question", m.QuestionHex)
		}
		s.do("answer", object{"text": "00\t00"}) // too late
		c = g.call("IS_SPEAKING_BULK\tA\tB\tC")
		wantResult(t, c, "00\t00")
		if deref(c.Fits) != false || deref(c.Items) != 2 || deref(c.Names) != 3 {
			t.Errorf("the late answer: fits %v, %v items for %v names", deref(c.Fits), deref(c.Items), deref(c.Names))
		}
		if a := answerWait(t, c); tooLong(t, late, "a wait with a signal left over", a.BeginNS, a.WaitNS, 50*ms) {
			return
		}
		if len(c.Heartbeats) != 3 {
			t.Errorf("%d heartbeats, want 3", len(c.Heartbeats))
		}
	})
	for _, length := range []int{0, longest + 1} {
		inTime(t, fmt.Sprintf("left over signal, answer of %d bytes", length), func(t *testing.T, late func(string, ...any)) {
			s, g := both(t)
			s.do("write", object{"answer_length": length})
			s.set("answer_event")
			g.stopAt("6.9")
			g.begin("IS_SPEAKING_BULK\tA")
			g.stopped("6.9")
			if n := s.do("read", nil).Memory.AnswerLength; int(n) != length {
				t.Errorf("the length of the answer became %d", n)
			}
			if s.signalled("answer_event") {
				t.Error("the answer event is still signalled")
			}
			s.do("answer", object{"text": "00"}) // the real answer comes too late
			g.goOn()
			c := g.called()
			wantResult(t, c, "")
			wantSteps(t, c, silentSteps+" 6.9a")
			if len(c.Heartbeats) != 3 || deref(c.Fits) != false {
				t.Errorf("%d heartbeats, fits %v", len(c.Heartbeats), deref(c.Fits))
			}
			if a := answerWait(t, c); tooLong(t, late, "a wait with a signal left over", a.BeginNS, a.WaitNS, 50*ms) {
				return
			}
			wantResult(t, g.call("IS_SPEAKING_BULK\tA\tB"), "00")
		})
	}
	inTime(t, "answer without a signal", func(t *testing.T, late func(string, ...any)) {
		s, g := both(t)
		g.stopAt("6.6")
		g.begin("IS_SPEAKING_BULK\tA")
		g.stopped("6.6")
		s.do("answer", object{"text": "00", "silent": true})
		s.do("snapshot", object{"name": "s"})
		g.goOn()
		c := g.called()
		if wholeWait(t, late, c) {
			return
		}
		wantResult(t, c, "")
		wantSteps(t, c, silentSteps)
		s.wantChanged("in and after a wait that ran out")
		if m := s.do("read", nil).Memory; m.AnswerLength != 2 || m.AnswerHex != "3030" {
			t.Errorf("the answer slot holds %d bytes, %s; want the answer that came without a signal", m.AnswerLength, m.AnswerHex)
		}
		if !s.signalled("request_event") {
			t.Error("the game took its own signal back")
		}
	})
	t.Run("longest question", func(t *testing.T) {
		s, g := both(t)
		question := strings.Repeat("0123456789abcdef", 128)[:longest]
		g.stopAt("6.6")
		g.begin(question)
		g.stopped("6.6")
		if m := s.do("read", nil).Memory; m.QuestionLength != longest || m.QuestionHex != hex.EncodeToString([]byte(question)) {
			t.Errorf("the slot holds a question of %d bytes, want %d, or other bytes", m.QuestionLength, longest)
		}
		s.do("answer", object{"text": "yes"})
		g.goOn()
		c := g.called()
		wantResult(t, c, "yes")
		wantSteps(t, c, answerSteps)
	})
	t.Run("question too long", func(t *testing.T) {
		s, g := both(t)
		s.do("snapshot", object{"name": "s"})
		g.begin(strings.Repeat("q", longest+1))
		into[game.BoxRecord](g.program, "box_open")
		s.wantChanged("when the box opens", "game_heartbeat")
		s.lockIs("timeout")
		g.send(object{"cmd": "close_box"})
		c := g.called()
		if !c.Ended || c.Result != nil {
			t.Errorf("ended %v with the result %v", c.Ended, deref(c.Result))
		}
		if e := into[game.EndRecord](g.program, "end"); e.Code != codeQuestionTooLong {
			t.Errorf("the last record: %+v", e)
		}
		if code := g.end(); code != codeQuestionTooLong {
			t.Errorf("the game ended with %d, want %d", code, codeQuestionTooLong)
		}
		s.wantChanged("after the end")
		s.lockIs("abandoned")
	})
}

func TestH07NextQuestionAtOnce(t *testing.T) {
	inTime(t, "bulk", func(t *testing.T, late func(string, ...any)) {
		s, g := both(t)
		s.do("serve", object{"every_ms": 5})
		const questions = 500
		g.send(object{"cmd": "bulk", "questions": questions, "min_names": 1, "max_names": 30, "pause_ms": 0})
		var pauses, waits []int64
		var last game.CallRecord
		for i := range questions {
			c := g.called()
			if deref(c.Fits) != true {
				t.Fatalf("question %d: fits %v, result %v", i, deref(c.Fits), deref(c.Result))
			}
			if i > 0 {
				pauses = append(pauses, c.BeginNS-last.AtNS)
				if *c.Names == *last.Names {
					t.Errorf("questions %d and %d both have %d names", i-1, i, *c.Names)
				}
			}
			waits = append(waits, answerWait(t, c).WaitNS)
			last = c
		}
		slices.Sort(pauses)
		slices.Sort(waits)
		t.Logf("pause between two questions: middle %d ns, longest %d ns; wait for an answer: middle %d ns, longest %d ns",
			pauses[len(pauses)/2], pauses[len(pauses)-1], waits[len(waits)/2], waits[len(waits)-1])
		// A game that pauses by itself does so every time. If only the middle one
		// is too long, the computer is slow.
		if pauses[0] > ms {
			t.Errorf("even the shortest pause is %d ns", pauses[0])
		} else if pauses[len(pauses)/2] > ms {
			late("the middle pause is %d ns, the shortest %d ns", pauses[len(pauses)/2], pauses[0])
			return
		}
		into[game.CommandRecord](g.program, "done")
		g.send(object{"cmd": "summary"})
		sum := into[game.SummaryRecord](g.program, "summary")
		if sum.Calls != questions || sum.Answered != questions || sum.Misfits != 0 || sum.Holds.Count != 2*questions {
			t.Errorf("summary: %+v", sum)
		}
		t.Logf("summary: %+v", sum)
	})
}

// readTexts reads the file of texts as the README describes it.
func readTexts(t *testing.T, name string) (kinds string, texts []string) {
	t.Helper()
	b, err := os.ReadFile(name) // #nosec G304 -- a file in the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	for len(b) > 0 {
		n := int(binary.LittleEndian.Uint32(b[1:5]))
		kinds += string(b[0])
		texts = append(texts, hex.EncodeToString(b[5:5+n]))
		b = b[5+n:]
	}
	return kinds, texts
}

func TestH14SameSeed(t *testing.T) {
	run := func(seed int, mixed bool) []string {
		var texts []string
		t.Run(fmt.Sprintf("seed %d mixed %v", seed, mixed), func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "texts")
			s := newServer(t, "-texts", file)
			s.create(allObjects...)
			s.do("write", always)
			g := attachedGame(t, fmt.Sprintf("-seed=%d", seed), fmt.Sprintf("-mixed-order=%v", mixed))
			s.do("serve", object{"every_ms": 5})
			const questions = 60
			g.send(object{"cmd": "bulk", "questions": questions, "min_names": 2, "max_names": 5})
			var called []string
			for range questions {
				called = append(called, g.called().Hex)
			}
			into[game.CommandRecord](g.program, "done")
			called = append(called, g.call("KILLED\tIda~").Hex)
			// The message has no signal of its own, so it is there after a turn.
			s.wait(0, "the message", func(l line) bool { return l.T == "text" && decode[serverRecord](t, l).Kind == "queued" })
			if code := s.end(); code != 0 {
				t.Errorf("the test server ended with %d", code)
			}
			var kinds string
			kinds, texts = readTexts(t, file)
			if kinds != strings.Repeat("Q", questions)+"M" {
				t.Errorf("the file has the kinds %s", kinds)
			}
			if !slices.Equal(texts, called) {
				t.Error("the game's records and the server's file have different texts")
			}
		})
		return texts
	}
	first := run(5, false)
	if !slices.Equal(first, run(5, false)) || !slices.Equal(first, run(5, true)) {
		t.Error("the same seed gives other messages")
	}
	if slices.Equal(first, run(6, false)) {
		t.Error("another seed gives the same messages")
	}
	marks := map[string]bool{}
	for _, h := range first[:len(first)-1] {
		b, _ := hex.DecodeString(h)
		for _, name := range bytes.Split(b, []byte("\t"))[1:] {
			if marks[string(name)] {
				t.Errorf("the name %s comes twice", name)
			}
			marks[string(name)] = true
		}
	}
}

func TestH14Commands(t *testing.T) {
	s, g := both(t)
	all := make([]byte, 0, 256)
	for b := 1; b < 256; b++ {
		all = append(all, byte(b))
	}
	wantResult(t, g.call(string(all)+"~"), wordOK)
	wantResult(t, g.call("KILLED\tA~\x00B~"), wordOK)
	g.send(object{"cmd": "call", "text": "KILLED\tÜmit \u0001 \"~"})
	wantResult(t, g.called(), wordOK)
	for i, want := range []string{string(all) + "~", "KILLED\tA~", "KILLED\tÜmit \x01 \"~"} {
		if p := s.do("place", object{"place": i}); p.Hex != hex.EncodeToString([]byte(want)) {
			t.Errorf("place %d holds %s, want %x", i, p.Hex, want)
		}
	}
	for _, bad := range []object{{"cmd": "nothing"}, {"cmd": "mission"}, {"cmd": "call"}, {"cmd": "stop_at", "step": "9.9"}} {
		g.send(bad)
		if r := into[game.CommandRecord](g.program, "bad_command"); r.Reason == "" {
			t.Errorf("%v: no reason", bad)
		}
	}
	acted := func(cmd string, effect bool) {
		t.Helper()
		g.send(object{"cmd": cmd})
		if r := into[game.CommandRecord](g.program, "acted"); r.Cmd != cmd || deref(r.Effect) != effect {
			t.Errorf("%s: %+v", cmd, r)
		}
	}
	acted("go_on", false)
	acted("close_box", false)

	// During a stop: only go_on ends it, and all others wait.
	g.stopAt("5.5")
	g.begin("KILLED\tB~")
	g.stopped("5.5")
	g.send(object{"cmd": "summary"})
	acted("close_box", false)
	s.lockIs("timeout")
	acted("go_on", true)
	c := g.called()
	if sum := into[game.SummaryRecord](g.program, "summary"); sum.AtNS < c.AtNS || sum.Calls != c.Number {
		t.Errorf("summary during a call: %+v", sum)
	}
	// During an open box: only close_box closes it.
	g.begin(strings.Repeat("x", longest) + "~")
	into[game.BoxRecord](g.program, "box_open")
	acted("go_on", false)
	s.lockIs("timeout")
	acted("close_box", true)
	c = g.called()
	// During a wait for an answer.
	g.begin("TS_INFO\tPING")
	s.do("event", object{"what": []string{"request_event"}, "do": "wait", "wait_ms": 5000})
	acted("go_on", false)
	if q := g.called(); q.Number != c.Number+1 {
		t.Errorf("call %d follows %d", q.Number, c.Number)
	}
	begin := s.do("clock", nil).AtNS // before the silence, so it can only seem longer
	g.send(object{"cmd": "silent", "for_ms": 200})
	g.begin("KILLED\tC~")
	if c = g.called(); c.BeginNS-begin < 200*ms {
		t.Errorf("a call %d ns into a silence of 200 ms", c.BeginNS-begin)
	}
}

// What comes during a bulk is done between two of its questions, in the order
// of sending. A second bulk waits, and so does all behind it (G-910).
func TestH14DuringABulk(t *testing.T) {
	for _, pause := range []int64{0, 300} {
		inTime(t, fmt.Sprintf("pause %d ms", pause), func(t *testing.T, late func(string, ...any)) {
			s, g := both(t)
			s.do("serve", object{"every_ms": 5})
			g.stopAt("6.8")
			g.send(object{"cmd": "bulk", "questions": 4, "min_names": 2, "max_names": 3, "pause_ms": pause})
			g.stopped("6.8")
			g.stopAt("6.5")
			g.begin("KILLED\tA~")
			g.send(object{"cmd": "summary"})
			g.goOn()
			one := g.called()
			if one.Names == nil {
				t.Fatalf("the first question has no names: %+v", one)
			}
			// With two numbers of names to choose from, the one after this is
			// certain (G-505).
			between := g.called()
			sum := into[game.SummaryRecord](g.program, "summary")
			if between.Cmd != "call" || sum.Calls != 2 {
				t.Errorf("behind the first question came a %q and a summary of %d calls", between.Cmd, sum.Calls)
			}
			if r := g.stopped("6.5"); r.Call != 3 {
				t.Errorf("the stop caught call %d, want the next question, 3", r.Call)
			}
			g.begin("IS_SPEAKING_BULK" + strings.Repeat("\tA", *one.Names)) // the second question has the other number
			g.send(object{"cmd": "silent", "for_ms": 100})
			g.send(object{"cmd": "bulk", "questions": 2, "min_names": 7, "max_names": 8})
			g.begin("KILLED\tB~")
			g.goOn()
			two, asked, three := g.called(), g.called(), g.called()
			if d := two.BeginNS - one.AtNS; d < pause*ms {
				t.Errorf("the pause took %d ns, want %d ms", d, pause)
			}
			if d := three.BeginNS - two.AtNS; d < (pause+100)*ms {
				t.Errorf("pause and silence took %d ns, want %d ms", d, pause+100)
			}
			if two.Cmd != "bulk" || asked.Cmd != "call" || three.Cmd != "bulk" || deref(two.Names) == *one.Names || deref(three.Names) == *one.Names {
				t.Errorf("names: %d, %v, %v through call, %v", *one.Names, deref(two.Names), deref(asked.Names), deref(three.Names))
			}
			for bulks := 0; bulks < 2; {
				if into[game.CommandRecord](g.program, "done").Cmd == "bulk" {
					bulks++
				}
			}
			// B waits with the second bulk, and comes between its two questions.
			const want = "done:stop_at stopped call:bulk done:stop_at call:call summary stopped call:bulk call:call done:silent call:bulk call:bulk done:bulk call:bulk call:call call:bulk done:bulk"
			if got := g.events(); got != want {
				t.Errorf("the order was\n%s, want\n%s", got, want)
			}
			if pause > 0 {
				tooLong(t, late, "the time until a command in the pause", one.AtNS, between.BeginNS-one.AtNS, 100*ms)
			}
		})
	}
}

// events are the records in one line: calls and finished commands by their
// command, all others by their kind.
func (p *program) events() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []string
	for _, l := range p.lines {
		switch l.T {
		case "call", "done":
			all = append(all, l.T+":"+decode[struct {
				Cmd string `json:"cmd"`
			}](p.t, l).Cmd)
		case "summary", "stopped":
			all = append(all, l.T)
		}
	}
	return strings.Join(all, " ")
}

func TestH14InputCloses(t *testing.T) {
	long := strings.Repeat("x", longest+1)
	for _, h := range []struct {
		name, stop, text string
		wait             string // the record after which the input is closed
		lock             string
		code             int
	}{
		{"stop in a hold", "5.5", "KILLED\tA~", "stopped", "granted", codeInputClosed},
		{"stop between the holds", "4.6", "KILLED\tA~", "stopped", "granted", codeInputClosed},
		{"stop in a question", "6.4a", "TS_INFO\tPING", "stopped", "granted", codeInputClosed},
		{"wait for an answer", "", "TS_INFO\tPING", "", "granted", codeInputClosed},
		{"box of a message", "", long + "~", "box_open", "granted", codeInputClosed},
		{"box of a question", "", long, "box_open", "abandoned", codeQuestionTooLong},
		{"nothing under way", "", "", "", "granted", codeInputClosed},
	} {
		t.Run(h.name, func(t *testing.T) {
			s, g := both(t)
			if h.stop != "" {
				g.stopAt(h.stop)
			}
			if h.text != "" {
				g.begin(h.text)
			}
			switch {
			case h.wait != "":
				into[struct{}](g.program, h.wait)
				g.begin("KILLED\tlater~")
			case h.text != "":
				s.do("event", object{"what": []string{"request_event"}, "do": "wait", "wait_ms": 5000})
			}
			if code := g.end(); code != h.code {
				t.Errorf("the game ended with %d, want %d", code, h.code)
			}
			end := into[game.EndRecord](g.program, "end")
			if n := len(g.records("call")); h.text != "" && n != 1 {
				t.Errorf("%d calls, want the one that was under way", n)
			}
			if want := map[bool]int{true: 1, false: 0}[h.wait != ""]; end.Skipped != want {
				t.Errorf("%d commands were left out, want %d", end.Skipped, want)
			}
			s.lockIs(h.lock)
		})
	}
	t.Run("pause of a bulk", func(t *testing.T) {
		s, g := both(t)
		s.do("serve", object{"every_ms": 5})
		g.send(object{"cmd": "bulk", "questions": 9, "min_names": 1, "max_names": 2, "pause_ms": 3_600_000})
		g.send(object{"cmd": "bulk", "questions": 9, "min_names": 1, "max_names": 2})
		g.begin("KILLED\tlater~")
		g.called()
		if code := g.end(); code != codeInputClosed {
			t.Errorf("the game ended with %d", code)
		}
		if end := into[game.EndRecord](g.program, "end"); end.Skipped != 2 || len(g.records("call")) != 1 {
			t.Errorf("%d commands were left out, want 2; %d calls, want 1", end.Skipped, len(g.records("call")))
		}
		s.lockIs("granted")
	})
}

// The records of both programs say the same about the same moment.
func TestH14SameTimes(t *testing.T) {
	inTime(t, "holds", func(t *testing.T, late func(string, ...any)) {
		s, g := both(t)
		server, fake := into2Hello(s.program), into2Hello(g.program)
		if server.UTC == 0 || fake.UTC == 0 {
			t.Fatal("a first record without UTC")
		}
		apart := (server.UTC-fake.UTC)*100 - (server.AtNS - fake.AtNS)
		t.Logf("the two first records: %d ns apart", apart)
		if max(apart, -apart) >= ms {
			t.Errorf("the two first records are %d ns apart, want less than 1 ms", apart)
		}
		// One hold after the other, twice: the server gets the lock right after
		// the game's hold, and the game right after the server's.
		handOver := func() (toServer, toGame int64) {
			g.stopAt("5.5")
			g.begin("KILLED\tA~")
			g.stopped("5.5")
			got := s.give("b", "lock", object{"wait_ms": 5000})
			time.Sleep(50 * time.Millisecond)
			g.goOn()
			lock := got()
			c := g.called()
			if len(c.Holds) != 2 || c.Holds[1].EndNS == nil {
				t.Fatalf("the holds: %+v", c.Holds)
			}
			toServer = lock.AtNS - *c.Holds[1].EndNS
			g.begin("KILLED\tB~")
			time.Sleep(100 * time.Millisecond)
			unlock := s.give("b", "unlock", nil)()
			c = g.called()
			wantResult(t, c, wordOK)
			if len(c.Holds) != 2 || c.Lock1 == nil {
				t.Fatalf("the holds: %+v, the first wait: %+v", c.Holds, c.Lock1)
			}
			if toGame = c.Holds[0].BeginNS - unlock.AtNS; c.Lock1.BeginNS > unlock.AtNS {
				late("the game began to wait %d ns after the lock was free", c.Lock1.BeginNS-unlock.AtNS)
				toGame = 0
			}
			t.Logf("from the end of the game's hold to the server's grant: %d ns; from the server's return to the game's hold: %d ns", toServer, toGame)
			if toServer < 0 || toGame < 0 {
				t.Error("two holds overlap in the records")
			}
			return toServer, toGame
		}
		// The records differ by the same amount every time, and a slow computer by
		// another one each time. So the shortest of some more tells them apart.
		if toServer, toGame := handOver(); max(toServer, toGame) >= ms {
			first := max(toServer, toGame)
			for range 4 {
				a, b := handOver()
				toServer, toGame = min(toServer, a), min(toGame, b)
			}
			if max(toServer, toGame) >= ms {
				t.Errorf("the records of the two programs are always 1 ms apart or more: %d and %d ns", toServer, toGame)
			}
			late("%d ns between two holds, want below 1 ms; the shortest ones are %d and %d ns", first, toServer, toGame)
			return
		}
		// Complete: every hold has both ends and lies within its call, and the
		// steps go forward.
		for _, l := range g.records("call") {
			c := decode[game.CallRecord](t, l)
			last := c.BeginNS
			for _, h := range c.Holds {
				if h.BeginNS < last || h.EndNS == nil || *h.EndNS < h.BeginNS || *h.EndNS > c.AtNS {
					t.Errorf("call %d: hold %+v", c.Number, h)
				} else {
					last = *h.EndNS
				}
			}
			last = c.BeginNS
			for _, step := range c.Steps {
				if step.AtNS < last || step.AtNS > c.AtNS {
					t.Errorf("call %d: step %s at %d", c.Number, step.Step, step.AtNS)
				}
				last = step.AtNS
			}
			if c.WholeNS != c.AtNS-c.BeginNS || c.Lock1 == nil || c.Lock2 == nil {
				t.Errorf("call %d isn't complete: %+v", c.Number, c)
			}
		}
	})
}
