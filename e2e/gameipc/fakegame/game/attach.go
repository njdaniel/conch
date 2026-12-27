package game

import (
	"errors"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/layout"
)

// objects are what the game has opened so far. It keeps them until it ends
// (G-105).
type objects struct {
	request, answer Event
	lock            Lock
	section         Section
	memory          Memory
}

// attach opens what is missing, in the fixed order, and stops at the first
// object that it can't get (G-101 to G-104). It returns nil once the memory is
// mapped, and after that it does nothing any more.
func (g *Game) attach(call int64) *AttachRecord {
	if g.memory != nil {
		return nil
	}
	rec := &AttachRecord{T: "attach", Call: call}
	fail := func(name string, err error) *AttachRecord {
		rec.AtNS = g.sys.Clock()
		rec.Object = name
		rec.Result = NotConnected
		var refusal Refusal
		if !errors.As(err, &refusal) {
			rec.Result = libraryError + err.Error()
			return rec
		}
		number := refusal.ErrorNumber()
		rec.ErrorNumber = &number
		if number != notFound {
			rec.Result = libraryError + refusal.Message()
		}
		return rec
	}
	var err error
	if g.request == nil {
		if g.request, err = g.sys.OpenEvent(layout.RequestEvent, layout.EventRights); err != nil {
			g.request = nil
			return fail("request_event", err)
		}
		rec.Opened = append(rec.Opened, "request_event")
	}
	if g.answer == nil {
		if g.answer, err = g.sys.OpenEvent(layout.AnswerEvent, layout.EventRights); err != nil {
			g.answer = nil
			return fail("answer_event", err)
		}
		rec.Opened = append(rec.Opened, "answer_event")
	}
	if g.lock == nil {
		if g.lock, err = g.sys.OpenLock(layout.Lock, layout.LockRights); err != nil {
			g.lock = nil
			return fail("lock", err)
		}
		rec.Opened = append(rec.Opened, "lock")
	}
	section, err := g.sys.OpenMemory(layout.Memory, layout.MemoryRights)
	if err != nil {
		return fail("memory", err)
	}
	memory, err := section.Map(layout.MemoryRights, layout.Size)
	if err != nil {
		_ = section.Close() // G-103: only this handle is given up
		return fail("mapping", err)
	}
	g.section, g.memory = section, memory
	rec.Opened = append(rec.Opened, "memory")
	rec.AtNS = g.sys.Clock()
	rec.Attached = true
	return rec
}
