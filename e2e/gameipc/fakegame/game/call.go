package game

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand/v2"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/layout"
)

// The results that are fixed words (G-307).
const (
	OK           = "OK"
	NeedConfig   = "NEEDCFG"
	NotConnected = "Not connected to TeamSpeak"
	Pong         = "PONG"
)

// Game is the fake game's side of the memory. Only the call thread uses it.
type Game struct {
	sys     System
	options Options
	control *control
	out     *writer
	summary *summary

	objects
	mix, names *rand.Rand

	calls     int64 // the running number of the last call (G-906)
	bulks     int64 // the running number of the last made-up question (G-907)
	lastNames int   // the names in the last bulk question, also one of `call` (G-505)
}

func newGame(sys System, o Options, c *control, w *writer) *Game {
	return &Game{
		sys: sys, options: o, control: c, out: w, summary: newSummary(),
		mix: random(o.Seed, mixStream), names: random(o.Seed, nameStream),
	}
}

// call is one call under way.
type call struct {
	CallRecord
	text []byte
}

// done notes a finished step and stops there if a test wants it.
func (g *Game) done(c *call, s step) {
	c.Steps = append(c.Steps, StepRecord{Step: s, AtNS: g.sys.Clock()})
	g.control.reach(g, s, c.Number)
}

// Call makes one call (section 4). It returns true if the game has to end
// itself, still holding the lock (G-504).
func (g *Game) Call(command string, text []byte) (end bool, err error) {
	if i := bytes.IndexByte(text, 0); i >= 0 {
		text = text[:i] // G-302: before anything else
	}
	queued := bytes.HasSuffix(text, []byte("~")) // G-301
	if queued && text[0] == 'M' {
		// Until the end of a mission is built (part 2 of 4), such a text would
		// behave otherwise than the real game's. So it is refused.
		g.out.emit(&RefusedRecord{T: "refused", AtNS: g.sys.Clock(), Cmd: command, Hex: hex.EncodeToString(text),
			Reason: "a queued text that begins with M comes with part 2"})
		return false, nil
	}
	g.calls++
	c := &call{text: text}
	c.T, c.Number, c.Cmd, c.Length, c.Hex = "call", g.calls, command, len(text), hex.EncodeToString(text)
	c.Steps = make([]StepRecord, 0, 24)
	c.Holds = make([]HoldRecord, 0, 2)
	c.Heartbeats = make([]int64, 0, 3)
	c.BeginNS = g.sys.Clock()
	switch {
	case len(text) == 0:
		c.Kind = "empty"
	case queued:
		c.Kind = "queued"
	default:
		c.Kind = "question"
		if n := bulkNames(text); n > 0 {
			c.Names = &n
			g.lastNames = n
		}
	}
	result := noAnswer
	if c.Kind != "empty" {
		result, end, err = g.steps(c)
	}
	now := g.sys.Clock()
	c.AtNS, c.WholeNS = now, now-c.BeginNS
	if err == nil && !end {
		c.setResult(result)
	}
	c.Ended = end
	g.summary.add(&c.CallRecord)
	if c.Lost != "" {
		g.out.emit(&DroppedRecord{T: "dropped", AtNS: now, Call: c.Number, Why: c.Lost})
	}
	if c.Slot != nil && *c.Slot == layout.LastSlot {
		g.out.emit(&SlotRecord{T: "slot_300", AtNS: now, Call: c.Number})
	}
	g.out.emit(&c.CallRecord)
	return end, err
}

// steps are the steps of section 4.
func (g *Game) steps(c *call) (result string, end bool, err error) {
	if rec := g.attach(c.Number); rec != nil {
		g.out.emit(rec)
		if !rec.Attached {
			c.ErrorNumber = rec.ErrorNumber
			return rec.Result, false, nil
		}
	}
	g.done(c, attachStep)

	granted, wait, err := g.take(c)
	c.Lock1 = wait
	if err != nil {
		return "", false, err
	}
	if !granted {
		return NotConnected, false, nil
	}
	g.done(c, callLockStep)
	g.heartbeat(c)
	g.done(c, callBeatStep)
	server := g.memory.Load64(layout.ServerHeartbeat)
	alive := isAlive(utc(g.sys.FileTime()), server)
	c.ServerHeartbeat, c.Alive = &server, &alive
	g.done(c, callLookStep)
	if err := g.giveBack(c); err != nil {
		return "", false, err
	}
	g.done(c, callUnlockStep)
	if !alive {
		return NotConnected, false, nil
	}
	g.done(c, callKindStep)
	if c.Kind == "queued" {
		result, err = g.queue(c)
		return result, false, err
	}
	return g.ask(c)
}

// take waits for the lock. Only the plain grant counts (G-404): an abandoned
// lock stays with this thread, and the call fails.
func (g *Game) take(c *call) (bool, *LockRecord, error) {
	begin := g.sys.Clock()
	grant, err := g.lock.Wait(lockWaitMS)
	now := g.sys.Clock()
	rec := &LockRecord{Outcome: grant, BeginNS: begin, WaitNS: now - begin}
	if err != nil {
		rec.Outcome = Refused
		return false, rec, fmt.Errorf("wait for the lock: %w", err)
	}
	switch grant {
	case Granted:
		c.Holds = append(c.Holds, HoldRecord{BeginNS: now})
		return true, rec, nil
	case Abandoned:
		c.Holds = append(c.Holds, HoldRecord{BeginNS: now, Kept: true})
	}
	return false, rec, nil
}

// giveBack ends the hold. Its end is noted just before, so a hold in the
// records never overlaps the next one of somebody else.
func (g *Game) giveBack(c *call) error {
	now := g.sys.Clock()
	c.Holds[len(c.Holds)-1].EndNS = &now
	if err := g.lock.Release(); err != nil {
		return fmt.Errorf("give the lock back: %w", err)
	}
	return nil
}

// heartbeat writes the game's heartbeat (G-201, G-202).
func (g *Game) heartbeat(c *call) {
	now := utc(g.sys.FileTime())
	g.memory.Store64(layout.GameHeartbeat, now)
	c.Heartbeats = append(c.Heartbeats, now)
}

// utc turns Windows' count since 1601 into the unit of a heartbeat (A-401).
func utc(fileTime int64) int64 { return fileTime - unixEpoch }

// isAlive judges the server's heartbeat (G-203). A value in the future counts
// as alive.
func isAlive(now, server int64) bool {
	if server > now {
		return true
	}
	age := uint64(now) - uint64(server) // #nosec G115 -- server <= now, so the difference fits into 64 bits without a sign
	return age/stepsPerMS < aliveMS
}

// queue are the steps of section 5.
func (g *Game) queue(c *call) (string, error) {
	granted, wait, err := g.take(c)
	c.Lock2 = wait
	if err != nil {
		return "", err
	}
	if !granted {
		c.Lost = lostBy(wait.Outcome)
		return g.queuedResult(c), nil
	}
	g.done(c, queueLockStep)
	beat := false
	checked, slot := 0, 0
	order, anew := g.queueOrder()
steps:
	for _, s := range order {
		if c.Slot == nil && (s == queueRaiseStep || s == queueLengthStep || s == queueTextStep) {
			// The first of the three settles the number of the slot for all of
			// them, so the place and the count always belong together.
			if slot = checked; anew {
				slot = g.count()
			}
			if slot > layout.LastSlot {
				c.Lost = LostFull
				break steps
			}
			c.Slot = &slot
		}
		switch s {
		case queueBeatStep:
			g.heartbeat(c)
			beat = true
		case queueLongStep:
			if len(c.text) > layout.MaxText {
				c.Lost = LostTooLong
				g.done(c, s)
				break steps
			}
		case queueFullStep:
			if checked = g.count(); checked > layout.LastSlot {
				c.Lost = LostFull
				g.done(c, s)
				break steps
			}
		case queueRaiseStep:
			g.memory.Store16(layout.Count, uint16(slot+1)) // #nosec G115 -- at most LastSlot+1. G-401: not one indivisible step with the reading
		case queueLengthStep:
			g.memory.Store32(layout.Slot(slot), uint32(len(c.text))) // #nosec G115 -- the length was checked against MaxText
		case queueTextStep:
			g.memory.Write(layout.Text(layout.Slot(slot)), c.text)
		}
		g.done(c, s)
	}
	if !beat { // G-402: never left out
		g.heartbeat(c)
		g.done(c, queueBeatStep)
	}
	if c.Lost == LostTooLong {
		g.control.openBox(g, c.Number, c.Kind) // G-405
	}
	if err := g.giveBack(c); err != nil {
		return "", err
	}
	g.done(c, queueUnlockStep)
	return g.queuedResult(c), nil
}

func (g *Game) count() int { return int(g.memory.Load16(layout.Count)) }

// queuedResult is the result of a queued text, lost or not (G-304, G-308).
func (g *Game) queuedResult(c *call) string {
	if c.text[0] == 'D' {
		settings := g.memory.Load8(layout.Settings)
		c.Settings = &settings
		if settings == settingsOn {
			return NeedConfig
		}
	}
	return OK
}

// ask are the steps of section 6.
func (g *Game) ask(c *call) (result string, end bool, err error) {
	granted, wait, err := g.take(c)
	c.Lock2 = wait
	if err != nil {
		return "", false, err
	}
	if !granted { // G-508
		c.Lost = lostBy(wait.Outcome)
		return noAnswer, false, nil
	}
	g.done(c, askLockStep)
	beat := false
	writes := 0
steps:
	for _, s := range g.askOrder() {
		switch s {
		case askBeatStep:
			g.heartbeat(c)
			beat = true
		case askLongStep:
			if len(c.text) > layout.MaxText {
				c.Lost = LostTooLong
				g.done(c, s)
				break steps
			}
		case askLengthStep:
			g.memory.Store32(layout.Request, uint32(len(c.text))) // #nosec G115 -- the length was checked against MaxText
			writes++
		case askTextStep:
			g.memory.Write(layout.Text(layout.Request), c.text)
			writes++
		}
		g.done(c, s)
		if writes == 2 {
			writes = 0
			g.control.reach(g, askWriteStep, c.Number)
		}
	}
	if !beat {
		g.heartbeat(c)
		g.done(c, askBeatStep)
	}
	if c.Lost == LostTooLong {
		g.control.openBox(g, c.Number, c.Kind)
		return "", true, nil // G-504: the lock isn't given back
	}
	if err := g.giveBack(c); err != nil {
		return "", false, err
	}
	g.done(c, askUnlockStep)

	if err := g.request.Set(); err != nil {
		return "", false, fmt.Errorf("signal the question: %w", err)
	}
	g.done(c, askSignalStep)
	begin := g.sys.Clock()
	signalled, err := g.sys.SignalAndWait(g.request, g.answer, answerWaitMS)
	c.Answer = &AnswerRecord{Signalled: signalled, BeginNS: begin, WaitNS: g.sys.Clock() - begin}
	if err != nil {
		return "", false, fmt.Errorf("signal and wait for the answer: %w", err)
	}
	g.done(c, askWaitStep)
	if err := g.answer.Reset(); err != nil {
		return "", false, fmt.Errorf("reset the answer event: %w", err)
	}
	g.done(c, askResetStep)
	if !signalled {
		return noAnswer, false, nil // G-502: the question stays
	}
	return g.takeAnswer(c), false, nil
}

// takeAnswer is step 9 of section 6.
func (g *Game) takeAnswer(c *call) string {
	g.heartbeat(c) // G-503, G-507: also for an answer that can't be used
	g.done(c, askBeat2Step)
	result := noAnswer
	n := g.memory.Load32(layout.Answer)
	c.Answer.Length = &n
	if n > 0 && n <= layout.MaxText {
		answer := make([]byte, n)
		g.memory.Read(answer, layout.Text(layout.Answer))
		if i := bytes.IndexByte(answer, 0); i >= 0 {
			answer = answer[:i]
		}
		result = string(answer)
		g.done(c, askCopyStep)
		g.memory.Store32(layout.Answer, 0)
		g.done(c, askClearStep)
	}
	g.control.reach(g, askTakeStep, c.Number)
	if c.Names != nil {
		items := countItems(result)
		fits := items == *c.Names
		c.Items, c.Fits = &items, &fits
	}
	return result
}

func lostBy(g Grant) string {
	if g == Abandoned {
		return LostAbandoned
	}
	return LostLock
}
