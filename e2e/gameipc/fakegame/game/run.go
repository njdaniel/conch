package game

import (
	"bufio"
	"io"
	"runtime"
	"time"
)

// lineReader reads lines of any length.
type lineReader struct{ r *bufio.Reader }

func newLineReader(in io.Reader) *lineReader { return &lineReader{bufio.NewReader(in)} }

func (l *lineReader) next() ([]byte, error) { return l.r.ReadBytes('\n') }

// Run is the whole program. It returns the code with which the process has to
// end at once: until then a kept lock stays with the call thread.
func Run(sys System, o Options, s Streams) int {
	out := newWriter(s.Out)
	clock, fileTime := sys.BothClocks()
	out.emit(&HelloRecord{T: "hello", AtNS: clock, UTC: utc(fileTime), Program: "fakegame", Seed: o.Seed, Mixed: o.Mixed})

	ctl := newControl()
	w := newWaiting()
	code := make(chan int)
	go func() {
		// The thread is never unlocked. Windows' lock belongs to a thread, so
		// everything that takes it stays on this one.
		runtime.LockOSThread()
		g := newGame(sys, o, ctl, out)
		end := g.run(w)
		end.AtNS, end.Skipped = sys.Clock(), w.left()
		out.emit(end)
		out.close()
		code <- end.Code
		// The goroutine mustn't return: its thread would end before the process
		// and give up a kept lock while the last records are still on their way.
		select {}
	}()
	go readCommands(sys, s.In, ctl, w, out)
	return <-code
}

// run is the work of the call thread.
func (g *Game) run(w *waiting) *EndRecord {
	if rec := g.attach(0); rec != nil { // G-102: once at the start
		g.out.emit(rec)
	}
	var running *bulk
	for {
		var due *time.Time
		if running != nil {
			due = &running.due
		}
		c, open := w.next(due)
		if !open {
			return &EndRecord{T: "end", Code: ExitOK, Reason: "input_closed"}
		}
		var end bool
		var err error
		switch {
		case c == nil:
			end, err = g.question(running)
		case c.Cmd == "bulk":
			running = &bulk{command: c}
			end, err = g.question(running) // the first one at once
		default:
			end, err = g.do(c)
			if c.Cmd == "silent" && running != nil {
				running.due = running.due.Add(time.Duration(*c.ForMS) * time.Millisecond)
			}
		}
		if running != nil && running.asked == *running.Questions {
			g.out.emit(&CommandRecord{T: "done", AtNS: g.sys.Clock(), Cmd: "bulk"})
			running = nil
		}
		if err != nil {
			g.out.emit(&ErrorRecord{T: "error", AtNS: g.sys.Clock(), Error: err.Error()})
			return &EndRecord{T: "end", Code: ExitError, Reason: "error"}
		}
		if end {
			return &EndRecord{T: "end", Code: ExitQuestion, Reason: "question_too_long"}
		}
	}
}

// bulk is a command `bulk` under way. Between two of its questions the commands
// that have come meanwhile are carried out (G-910).
type bulk struct {
	*command
	asked int64
	due   time.Time // of the next question
}

// question asks the next question of a bulk.
func (g *Game) question(b *bulk) (end bool, err error) {
	end, err = g.Call("bulk", g.bulkText(*b.MinNames, *b.MaxNames))
	b.asked++
	b.due = time.Now()
	if b.PauseMS != nil {
		b.due = b.due.Add(time.Duration(*b.PauseMS) * time.Millisecond)
	}
	return end, err
}

// do carries out any other command that has waited its turn.
func (g *Game) do(c *command) (end bool, err error) {
	switch c.Cmd {
	case "call":
		return g.Call("call", c.bytes)
	case "silent":
		g.control.rest(*c.ForMS)
	case "stop_at":
		g.control.arm(stop{step: *c.Step, forMS: c.ForMS})
	case "summary":
		g.out.emit(g.summary.record(g.calls, g.sys.Clock()))
		return false, nil
	}
	g.out.emit(&CommandRecord{T: "done", AtNS: g.sys.Clock(), Cmd: c.Cmd})
	return false, nil
}
