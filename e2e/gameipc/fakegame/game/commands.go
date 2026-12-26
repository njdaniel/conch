package game

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"
)

// command is one line of the input (G-905).
type command struct {
	Cmd       string  `json:"cmd"`
	Text      *string `json:"text"`
	Hex       *string `json:"hex"`
	Questions *int64  `json:"questions"`
	MinNames  *int    `json:"min_names"`
	MaxNames  *int    `json:"max_names"`
	PauseMS   *int64  `json:"pause_ms"`
	Step      *step   `json:"step"`
	ForMS     *int64  `json:"for_ms"`

	bytes []byte // the text of `call`
}

func badTime(ms *int64) bool { return ms != nil && (*ms < 0 || *ms > longestMS) }

// parse reads a line and checks its members.
func parse(line []byte) (*command, error) {
	if !utf8.Valid(line) {
		return nil, errors.New("not UTF-8; give such a text as hex")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	var c command
	if err := dec.Decode(&c); err != nil {
		return nil, errors.New("not a JSON object with known members")
	}
	if dec.More() {
		return nil, errors.New("more than one object in a line")
	}
	given := map[string]bool{
		"text": c.Text != nil, "hex": c.Hex != nil, "questions": c.Questions != nil, "min_names": c.MinNames != nil,
		"max_names": c.MaxNames != nil, "pause_ms": c.PauseMS != nil, "step": c.Step != nil, "for_ms": c.ForMS != nil,
	}
	takes := map[string][]string{
		"call": {"text", "hex"}, "bulk": {"questions", "min_names", "max_names", "pause_ms"}, "silent": {"for_ms"},
		"stop_at": {"step", "for_ms"}, "go_on": {}, "close_box": {}, "summary": {},
	}
	allowed, known := takes[c.Cmd]
	if !known {
		if slices.Contains([]string{"mission", "end", "keys", "fault", "other_server"}, c.Cmd) {
			return nil, errors.New("this command comes with a later part")
		}
		return nil, errors.New("unknown command")
	}
	for name, there := range given {
		if there && !slices.Contains(allowed, name) {
			return nil, errors.New("the command doesn't take " + name)
		}
	}
	if badTime(c.ForMS) || badTime(c.PauseMS) {
		return nil, fmt.Errorf("a time is from 0 to %d ms", longestMS)
	}
	switch c.Cmd {
	case "call":
		if (c.Text == nil) == (c.Hex == nil) {
			return nil, errors.New("call takes either text or hex")
		}
		if c.Text != nil {
			c.bytes = []byte(*c.Text)
			break
		}
		b, err := hex.DecodeString(*c.Hex)
		if err != nil {
			return nil, errors.New("hex takes two hexadecimal digits for each byte")
		}
		c.bytes = b
	case "bulk":
		if c.Questions == nil || c.MinNames == nil || c.MaxNames == nil || *c.Questions < 1 {
			return nil, errors.New("bulk takes questions (at least 1), min_names and max_names")
		}
		if *c.MinNames < minNames || *c.MaxNames > maxNames || *c.MinNames > *c.MaxNames {
			return nil, fmt.Errorf("a bulk question has from %d to %d names", minNames, maxNames)
		}
	case "silent":
		if c.ForMS == nil {
			return nil, errors.New("silent takes for_ms")
		}
	case "stop_at":
		if c.Step == nil || !slices.Contains(stopPoints, *c.Step) {
			return nil, errors.New("stop_at takes a step that a stop is possible behind")
		}
	}
	return &c, nil
}

// waiting holds the commands whose turn hasn't come yet (G-910).
type waiting struct {
	mu     sync.Mutex
	wake   *sync.Cond
	list   []*command
	closed bool
}

func newWaiting() *waiting {
	w := &waiting{}
	w.wake = sync.NewCond(&w.mu)
	return w
}

func (w *waiting) add(c *command) {
	w.mu.Lock()
	w.list = append(w.list, c)
	w.mu.Unlock()
	w.wake.Signal()
}

func (w *waiting) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.wake.Signal()
}

// next waits for a command. During a bulk, due says when its next question
// comes, by the shared clock: then next returns nil if nothing is to be done
// before. A further bulk stays in the list meanwhile, with all that was sent
// behind it (G-910). When the input has closed, open is false, also if commands
// are left.
func (w *waiting) next(sys System, due *int64) (c *command, open bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for {
		left := int64(0)
		if due != nil {
			left = *due - sys.Clock()
		}
		switch {
		case w.closed:
			return nil, false
		case len(w.list) > 0 && (due == nil || w.list[0].Cmd != "bulk"):
			c = w.list[0]
			w.list = w.list[1:]
			return c, true
		case due == nil:
			w.wake.Wait()
		case left <= 0:
			return nil, true
		default:
			// The timer can end too soon, as in sleep. Then the next round waits
			// for the rest.
			timer := time.AfterFunc(time.Duration(left), func() {
				w.mu.Lock() // so that it can't come before the wait below
				defer w.mu.Unlock()
				w.wake.Signal()
			})
			w.wake.Wait()
			timer.Stop()
		}
	}
}

func (w *waiting) left() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.list)
}

// readCommands reads until the input ends. It runs beside the calls, so go_on
// and close_box act at once.
func readCommands(sys System, in io.Reader, ctl *control, w *waiting, out *writer) {
	r := newLineReader(in)
	for {
		line, err := r.next()
		if line = bytes.TrimSpace(line); len(line) > 0 {
			c, bad := parse(line)
			switch {
			case bad != nil:
				out.emit(&CommandRecord{T: "bad_command", AtNS: sys.Clock(), Reason: bad.Error()})
			case c.Cmd == "go_on":
				effect := ctl.goOnNow()
				out.emit(&CommandRecord{T: "acted", AtNS: sys.Clock(), Cmd: c.Cmd, Effect: &effect})
			case c.Cmd == "close_box":
				effect := ctl.closeBox()
				out.emit(&CommandRecord{T: "acted", AtNS: sys.Clock(), Cmd: c.Cmd, Effect: &effect})
			default:
				w.add(c)
			}
		}
		if err != nil {
			w.close() // first, so that no further command begins
			ctl.closeInput()
			return
		}
	}
}
