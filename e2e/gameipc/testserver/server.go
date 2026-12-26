//go:build windows && amd64

package main

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"

	"github.com/njdaniel/conch/e2e/gameipc/winmem"
)

var errNoObjects = errors.New("the objects for this aren't there; create them first")

// create makes the named objects or opens those that exist, with full rights.
func (s *server) create(c *command, done *record) error {
	for _, what := range c.What {
		name, known := objectNames[what]
		if !known {
			return fmt.Errorf("no object %q", what)
		}
		kind := c.Kind
		if kind == "" {
			kind = what
		}
		var (
			made    closer
			existed bool
			err     error
		)
		switch kind {
		case "request_event", "answer_event":
			var e *winmem.Event
			if e, existed, err = winmem.CreateEvent(name, true, false, c.Security); err == nil {
				made = e
			}
		case "lock":
			var m *winmem.Mutex
			if m, existed, err = winmem.CreateMutex(name, c.Security); err == nil {
				made = m
			}
		case "memory":
			size := uint32(wholeSize)
			if c.Size != nil {
				size = *c.Size
			}
			var x *winmem.Section
			if x, existed, err = winmem.CreateSection(name, size, c.Security); err == nil {
				made = x
			}
		default:
			err = fmt.Errorf("no kind %q", kind)
		}
		if err != nil {
			return err
		}
		if existed {
			done.Existed = append(done.Existed, what)
		}
		if err := s.keep(what, made); err != nil {
			return err
		}
	}
	return nil
}

// keep takes a new handle into use. If there was one already, the loops end
// first, because they work with the old one.
func (s *server) keep(what string, made closer) error {
	s.replacing.Lock()
	defer s.replacing.Unlock()
	s.mu.Lock()
	old := s.objects[what]
	s.mu.Unlock()
	if old != nil {
		s.stopLoops()
	}
	if x, ok := made.(*winmem.Section); ok {
		const readAndWrite = 0x0002 | 0x0004
		v, err := x.Map(readAndWrite, 0)
		if err != nil {
			_ = x.Close()
			return err
		}
		if err := s.replaceView(v); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	s.objects[what] = made
	switch x := made.(type) {
	case *winmem.Event:
		if what == "request_event" {
			s.request = x
		} else {
			s.answered = x
		}
	case *winmem.Mutex:
		s.lock = x
	}
	return nil
}

// replaceView ends the old view when nobody works with it any more.
func (s *server) replaceView(v viewer) error {
	s.viewMu.Lock()
	defer s.viewMu.Unlock()
	old := s.view
	s.view = v
	if old == nil {
		return nil
	}
	return old.Unmap()
}

// withView lets f work with the memory. The view stays until f returns, so f
// mustn't wait for anything.
func (s *server) withView(f func(v viewer) error) error {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	if s.view == nil {
		return errNoObjects
	}
	return f(s.view)
}

func (s *server) closeObjects(c *command) error {
	s.replacing.Lock()
	defer s.replacing.Unlock()
	s.stopLoops()
	if slices.Contains(c.What, "memory") {
		if err := s.replaceView(nil); err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, what := range c.What {
		o := s.objects[what]
		if o == nil {
			return fmt.Errorf("%q isn't open", what)
		}
		delete(s.objects, what)
		if err := o.Close(); err != nil {
			return err
		}
	}
	return nil
}

// have returns what the hands work with.
func (s *server) have() (request, answered eventer, lock locker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.request, s.answered, s.lock
}

func (s *server) event(c *command, done *record) error {
	if len(c.What) != 1 {
		return errors.New("event takes one object")
	}
	e, answered, _ := s.have()
	if c.What[0] == "answer_event" {
		e = answered
	}
	if e == nil {
		return errNoObjects
	}
	switch c.Do {
	case "set":
		return e.Set()
	case "reset":
		return e.Reset()
	case "look", "wait":
		ms := c.WaitMS
		if c.Do == "look" {
			ms = 0
		}
		on, err := e.Wait(ms)
		done.AtNS, done.Signalled = winmem.Clock(), &on
		return err
	}
	return fmt.Errorf("an event can't %q", c.Do)
}

func (s *server) useLock(c *command, done *record) error {
	_, _, lock := s.have()
	if lock == nil {
		return errNoObjects
	}
	if c.Cmd == "unlock" {
		// The lock gets free between these two moments.
		done.AtNS = winmem.Clock()
		err := lock.Release()
		after := winmem.Clock()
		done.ReleasedNS = &after
		return err
	}
	g, err := lock.Wait(c.WaitMS)
	done.AtNS = winmem.Clock()
	done.Outcome = map[winmem.Grant]string{winmem.Granted: "granted", winmem.TimedOut: "timeout", winmem.Abandoned: "abandoned"}[g]
	return err
}

func (s *server) useMemory(v viewer, c *command, done *record) error {
	switch c.Cmd {
	case "write":
		write(v, c)
	case "read":
		done.Memory = look(v)
	case "fill":
		// No two neighbours are equal and no value comes back at the same place
		// of another slot, so a write of the wrong bytes shows.
		b := make([]byte, v.Len())
		for i := range b {
			b[i] = byte((i*167+i/251+13)%255 + 1)
		}
		v.Write(0, b)
	case "snapshot", "compare":
		b := make([]byte, v.Len())
		v.Read(b, 0)
		s.mu.Lock()
		defer s.mu.Unlock()
		if c.Cmd == "snapshot" {
			s.snapshots[c.Name] = b
			return nil
		}
		old := s.snapshots[c.Name]
		if len(old) != len(b) {
			return fmt.Errorf("no snapshot %q of this memory", c.Name)
		}
		done.Changed = differences(old, b)
	case "bytes":
		if c.From < 0 || c.To < c.From || c.To > v.Len() {
			return errors.New("no such bytes in the view")
		}
		b := make([]byte, c.To-c.From)
		v.Read(b, c.From)
		done.Hex = hex.EncodeToString(b)
	case "place":
		if c.Place < 0 || c.Place >= places || place(c.Place+1) > v.Len() {
			return errors.New("no such place in the view")
		}
		length := int64(v.Load32(place(c.Place)))
		done.Place, done.Length, done.Hex = &c.Place, &length, hex.EncodeToString(text(v, place(c.Place)))
	}
	return nil
}

func write(v viewer, c *command) {
	if c.Size != nil {
		v.Store32(atSize, *c.Size)
	}
	if c.Count != nil {
		v.Store16(atCount, *c.Count)
	}
	if c.GameHeartbeat != nil {
		v.Store64(atGameBeat, *c.GameHeartbeat)
	}
	if c.Settings != nil {
		v.Store8(atSettings, *c.Settings)
	}
	if c.QuestionLength != nil {
		v.Store32(atQuestion, *c.QuestionLength)
	}
	if c.AnswerLength != nil {
		v.Store32(atAnswer, *c.AnswerLength)
	}
	if c.ServerHeartbeat != nil {
		v.Store64(atServerBeat, *c.ServerHeartbeat)
	}
	if c.ServerAgeMS != nil {
		v.Store64(atServerBeat, now()-*c.ServerAgeMS*stepsInMS)
	}
}

// text is what stands in a place, as long as its length says. A length that is
// too large gives nothing.
func text(v viewer, first int) []byte {
	n := v.Load32(first)
	if n > textSize {
		return nil
	}
	b := make([]byte, n)
	v.Read(b, first+4)
	return b
}

func look(v viewer) *memory {
	return &memory{
		ViewBytes: v.Len(), Size: v.Load32(atSize), Count: v.Load16(atCount),
		GameHeartbeat: v.Load64(atGameBeat), ServerHeartbeat: v.Load64(atServerBeat), Settings: v.Load8(atSettings),
		QuestionLength: v.Load32(atQuestion), QuestionHex: hex.EncodeToString(text(v, atQuestion)),
		AnswerLength: v.Load32(atAnswer), AnswerHex: hex.EncodeToString(text(v, atAnswer)),
	}
}

// differences lists what differs, as ranges within one field.
func differences(a, b []byte) []change {
	var all []change
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		f := field(i)
		if n := len(all) - 1; n >= 0 && all[n].Field == f {
			all[n].To = i + 1
			continue
		}
		all = append(all, change{Field: f, From: i, To: i + 1})
	}
	return all
}

// taken is a text that the server has taken out of the memory.
type taken struct {
	kind   string
	place  int
	length uint32
	text   []byte
}

// takeAll takes the question and the counted messages in one hold.
func (s *server) takeAll(waitMS uint32) ([]taken, error) {
	_, _, lock := s.have()
	if lock == nil {
		return nil, errNoObjects
	}
	g, err := lock.Wait(waitMS)
	if err != nil {
		return nil, err
	}
	if g == winmem.TimedOut {
		return nil, errors.New("the lock isn't free")
	}
	var all []taken
	err = s.withView(func(v viewer) error {
		if n := v.Load32(atQuestion); n != 0 {
			all = append(all, taken{"question", 0, n, text(v, atQuestion)})
			v.Store32(atQuestion, 0)
		}
		for i := range min(int(v.Load16(atCount)), places) {
			all = append(all, taken{"queued", i, v.Load32(place(i)), text(v, place(i))})
		}
		v.Store16(atCount, 0)
		return nil
	})
	return all, errors.Join(err, lock.Release())
}

// report writes the taken texts down, in the output and in the file.
func (s *server) report(id int64, all []taken) {
	at := winmem.Clock()
	for _, t := range all {
		length := int64(t.length)
		s.records <- &record{T: "text", ID: id, AtNS: at, Kind: t.kind, Place: &t.place, Length: &length, Hex: hex.EncodeToString(t.text)}
		s.save(t)
	}
}

// save adds a text to the file: Q for a question or M for a queued message, the
// length as 4 bytes with the lowest first, and the bytes.
func (s *server) save(t taken) {
	if s.texts == nil {
		return
	}
	entry := []byte{'M'}
	if t.kind == "question" {
		entry[0] = 'Q'
	}
	entry = binary.LittleEndian.AppendUint32(entry, uint32(len(t.text))) // #nosec G115 -- a text has at most textSize bytes
	entry = append(entry, t.text...)
	s.textsMu.Lock()
	defer s.textsMu.Unlock()
	if _, err := s.texts.Write(entry); err != nil && !s.textsBroken {
		s.textsBroken = true
		s.fail(0, fmt.Errorf("file of texts: %w", err))
	}
}

func (s *server) take(id int64, waitMS uint32) error {
	all, err := s.takeAll(waitMS)
	if err != nil {
		return err
	}
	s.report(id, all)
	return nil
}

// answer writes the text, then its length, then gives the signal.
func (s *server) answer(b []byte, signal bool) error {
	_, answered, _ := s.have()
	if answered == nil {
		return errNoObjects
	}
	if len(b) > textSize {
		return errors.New("the answer doesn't fit")
	}
	err := s.withView(func(v viewer) error {
		v.Write(atAnswer+4, b)
		v.Store32(atAnswer, uint32(len(b))) // #nosec G115 -- checked above
		return nil
	})
	if err != nil || !signal {
		return err
	}
	return answered.Set()
}

// sleep waits for at least so long by the shared clock. Go's own timers follow
// the ticks of the system and can end too soon by it, so the rest is waited for
// as well.
func sleep(ms int64) {
	const inMS = int64(time.Millisecond)
	end := winmem.Clock() + ms*inMS
	for left := ms * inMS; left > 0; left = end - winmem.Clock() {
		time.Sleep(time.Duration(left))
	}
}

// loop is work that goes on beside the hands.
type loop struct{ end, ended chan struct{} }

// start makes a loop that calls turn until it is stopped, on a thread of its
// own, because `serve` takes the lock.
func (s *server) start(p **loop, turn func()) {
	l := &loop{make(chan struct{}), make(chan struct{})}
	s.mu.Lock()
	*p = l
	s.mu.Unlock()
	go func() {
		runtime.LockOSThread() // never unlocked
		defer close(l.ended)
		for {
			select {
			case <-l.end:
				return
			default:
				turn()
			}
		}
	}()
}

// stop ends a loop and waits until its last turn is over.
func (s *server) stop(p **loop) {
	s.mu.Lock()
	l := *p
	*p = nil
	s.mu.Unlock()
	if l != nil {
		close(l.end)
		<-l.ended
	}
}

func (s *server) stopLoops() {
	s.stop(&s.beating)
	s.stop(&s.serving)
}

// beat renews the server's heartbeat every so often, or stops that with 0. It
// needs no lock: only the test server writes this field.
func (s *server) beat(c *command) error {
	s.stop(&s.beating)
	if c.EveryMS <= 0 {
		return nil
	}
	once := func() error {
		return s.withView(func(v viewer) error { v.Store64(atServerBeat, now()); return nil })
	}
	if err := once(); err != nil {
		return err
	}
	s.start(&s.beating, func() {
		time.Sleep(time.Duration(c.EveryMS) * time.Millisecond)
		if err := once(); err != nil {
			s.fail(0, fmt.Errorf("beat: %w", err))
		}
	})
	return nil
}

// serve works like a simple server until it is told to stop with every_ms 0: it
// takes what comes, writes it down and answers. Without a text of its own it
// gives an answer that fits.
func (s *server) serve(c *command) error {
	request, _, _ := s.have()
	if request == nil {
		return errNoObjects
	}
	s.stop(&s.serving)
	if c.EveryMS <= 0 {
		return nil
	}
	fixed, err := c.text()
	own := err == nil
	s.start(&s.serving, func() {
		if err := s.turn(c, request, fixed, own); err != nil {
			s.fail(0, fmt.Errorf("serve: %w", err))
		}
	})
	return nil
}

// turn is one look of `serve`.
func (s *server) turn(c *command, request eventer, fixed []byte, own bool) error {
	on, err := request.Wait(uint32(min(c.EveryMS, longestTurn))) // #nosec G115 -- from 1 to longestTurn
	if err != nil {
		return err
	}
	if on {
		if err := request.Reset(); err != nil {
			return err
		}
	}
	something := false
	err = s.withView(func(v viewer) error {
		something = v.Load32(atQuestion) != 0 || v.Load16(atCount) != 0
		return nil
	})
	if err != nil || !something {
		return err
	}
	all, err := s.takeAll(untilSilent)
	if err != nil {
		return err
	}
	if len(all) > 0 && all[0].kind == "question" && !c.Mute {
		if c.DelayMS > 0 {
			sleep(c.DelayMS)
		}
		b := fixed
		if !own {
			b = bulkAnswer(all[0].text)
		}
		if err := s.answer(b, true); err != nil {
			return err
		}
	}
	s.report(0, all)
	return nil
}
