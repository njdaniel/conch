//go:build windows && amd64

package main

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"

	"github.com/njdaniel/conch/e2e/gameipc/winmem"
)

type (
	viewer  = *winmem.View
	eventer = *winmem.Event
	locker  = *winmem.Mutex
	closer  interface{ Close() error }
)

// command is one line of the input. Every command names the hand that carries
// it out: a thread of its own. One hand does one thing after the other, two
// hands don't wait for each other. So a test can keep the lock with one hand
// and look at the memory with another.
type command struct {
	ID   int64  `json:"id"`
	Hand string `json:"hand"`
	Cmd  string `json:"cmd"`

	What     []string `json:"what"`     // create, close, event
	Kind     string   `json:"kind"`     // create: another kind of object under this name
	Size     *uint32  `json:"size"`     // create, write
	Security string   `json:"security"` // create: SDDL, empty for the default
	Do       string   `json:"do"`       // event: set, reset, look or wait
	WaitMS   uint32   `json:"wait_ms"`  // lock, event

	Count           *uint16 `json:"count"` // write, as all that follow
	GameHeartbeat   *int64  `json:"game_heartbeat"`
	ServerHeartbeat *int64  `json:"server_heartbeat"`
	ServerAgeMS     *int64  `json:"server_age_ms"` // the heartbeat of that many ms ago
	Settings        *uint8  `json:"settings"`
	QuestionLength  *uint32 `json:"question_length"`
	AnswerLength    *uint32 `json:"answer_length"`

	Name    string  `json:"name"`   // snapshot, compare
	Place   int     `json:"place"`  // place
	From    int     `json:"from"`   // bytes
	To      int     `json:"to"`     // bytes: the first one behind
	Text    *string `json:"text"`   // answer, serve
	Hex     *string `json:"hex"`    // answer, serve
	Silent  bool    `json:"silent"` // answer: without the signal
	EveryMS int64   `json:"every_ms"`
	DelayMS int64   `json:"delay_ms"` // serve: before the answer
	Mute    bool    `json:"mute"`     // serve: take questions and don't answer
}

func (c *command) text() ([]byte, error) {
	switch {
	case c.Hex != nil:
		return hex.DecodeString(*c.Hex)
	case c.Text != nil:
		return []byte(*c.Text), nil
	}
	return nil, errors.New("neither text nor hex")
}

// record is one line of the output. ID is that of the command that it answers,
// 0 for what `serve` does by itself. Every at_ns is the shared clock (G-909).
type record struct {
	T    string `json:"t"`
	ID   int64  `json:"id"`
	AtNS int64  `json:"at_ns"`

	UTC     *int64 `json:"utc,omitempty"`
	Error   string `json:"error,omitempty"`
	Number  uint32 `json:"error_number,omitempty"`
	BeginNS *int64 `json:"begin_ns,omitempty"`

	Existed   []string `json:"existed,omitempty"`
	Outcome   string   `json:"outcome,omitempty"`
	Signalled *bool    `json:"signalled,omitempty"`

	ReleasedNS *int64 `json:"released_ns,omitempty"`

	Memory  *memory  `json:"memory,omitempty"`
	Changed []change `json:"changed,omitempty"`

	Kind   string `json:"kind,omitempty"`
	Place  *int   `json:"place,omitempty"`
	Length *int64 `json:"length,omitempty"`
	Hex    string `json:"hex,omitempty"`
}

// memory is a look at the header and the two slots. The texts are as long as
// their lengths say, if those are possible.
type memory struct {
	ViewBytes       int    `json:"view_bytes"`
	Size            uint32 `json:"size"`
	Count           uint16 `json:"count"`
	GameHeartbeat   int64  `json:"game_heartbeat"`
	ServerHeartbeat int64  `json:"server_heartbeat"`
	Settings        uint8  `json:"settings"`
	QuestionLength  uint32 `json:"question_length"`
	QuestionHex     string `json:"question_hex"`
	AnswerLength    uint32 `json:"answer_length"`
	AnswerHex       string `json:"answer_hex"`
}

// change is a range of bytes that differ, within one field.
type change struct {
	Field string `json:"field"`
	From  int    `json:"from"`
	To    int    `json:"to"` // the first byte behind it
}

func (s *server) hello() {
	at, fileTime := winmem.BothClocks()
	utc := fileTime - steps1970
	s.records <- &struct {
		record
		Program string `json:"program"`
	}{record{T: "hello", AtNS: at, UTC: &utc}, "testserver"}
}

func (s *server) fail(id int64, err error) {
	r := &record{T: "error", ID: id, AtNS: winmem.Clock(), Error: err.Error()}
	var w *winmem.Error
	if errors.As(err, &w) {
		r.Number = w.Number
	}
	s.records <- r
}

func (s *server) readCommands(in io.Reader) {
	r := bufio.NewReader(in)
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			dec := json.NewDecoder(bytes.NewReader(line))
			dec.DisallowUnknownFields()
			var c command
			if bad := dec.Decode(&c); bad != nil {
				s.fail(c.ID, bad)
			} else {
				s.give(&c)
			}
		}
		if err != nil {
			return
		}
	}
}

// give hands the command to its hand, and makes that hand first if it is new or
// has died.
func (s *server) give(c *command) {
	s.mu.Lock()
	defer s.mu.Unlock()
	work, there := s.hands[c.Hand]
	if !there {
		work = make(chan *command, 1024)
		s.hands[c.Hand] = work
		s.running.Add(1)
		go s.hand(work)
	}
	work <- c
	if c.Cmd == "die" {
		delete(s.hands, c.Hand)
		close(work)
	}
}

// hand works on a thread of its own, which ends with it. If it still has the
// lock then, Windows calls the lock abandoned.
func (s *server) hand(work chan *command) {
	runtime.LockOSThread() // never unlocked
	defer s.running.Done()
	for c := range work {
		if err := s.do(c); err != nil {
			s.fail(c.ID, fmt.Errorf("%s: %w", c.Cmd, err))
		}
	}
}

func (s *server) stopHands() {
	s.stopLoops()
	s.mu.Lock()
	for name, work := range s.hands {
		delete(s.hands, name)
		close(work)
	}
	s.mu.Unlock()
	s.running.Wait()
}

func (s *server) do(c *command) error {
	done := &record{T: c.Cmd, ID: c.ID}
	begin := winmem.Clock()
	var err error
	switch c.Cmd {
	case "create":
		err = s.create(c, done)
	case "close":
		err = s.closeObjects(c)
	case "event":
		err = s.event(c, done)
	case "lock", "unlock":
		err = s.useLock(c, done)
	case "die", "clock":
	case "write", "read", "fill", "snapshot", "compare", "place", "bytes":
		err = s.withView(func(v viewer) error { return s.useMemory(v, c, done) })
	case "take":
		err = s.take(c.ID, uint32(untilSilent))
	case "answer":
		var text []byte
		if text, err = c.text(); err == nil {
			err = s.answer(text, !c.Silent)
		}
	case "beat":
		err = s.beat(c)
	case "serve":
		err = s.serve(c)
	case "sleep":
		sleep(int64(c.WaitMS))
	default:
		err = errors.New("unknown command")
	}
	if err != nil {
		return err
	}
	if done.AtNS == 0 {
		done.AtNS = winmem.Clock()
	}
	done.BeginNS = &begin
	s.records <- done
	return nil
}

// bulkAnswer is `00` for every name behind the command, and `OK` for any other
// question.
func bulkAnswer(question []byte) []byte {
	fields := strings.Split(string(question), "\t")
	if fields[0] != "IS_SPEAKING_BULK" || len(fields) == 1 {
		return []byte("OK")
	}
	return []byte(strings.TrimSuffix(strings.Repeat("00\t", len(fields)-1), "\t"))
}
