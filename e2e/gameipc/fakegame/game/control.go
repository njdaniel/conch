package game

import (
	"sync"
	"time"
)

// control is how a test reaches into a call that is under way: it stops the
// call thread behind a step (G-908), lets it go on and closes the message box,
// also when the input closes (G-910).
type control struct {
	mu     sync.Mutex
	armed  []stop
	goOn   chan string // not nil: a stop without a time is under way
	box    chan string // not nil: the box is open
	closed bool
	input  chan struct{} // closed with the input
}

type stop struct {
	step  step
	forMS *int64 // nil: until further notice
}

func newControl() *control { return &control{input: make(chan struct{})} }

// arm stops the game the next time it finishes this step, once.
func (c *control) arm(s stop) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.armed = append(c.armed, s)
}

// next takes the first stop that is meant for this step.
func (c *control) next(s step) (stop, chan string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, a := range c.armed {
		if a.step != s {
			continue
		}
		c.armed = append(c.armed[:i:i], c.armed[i+1:]...)
		if a.forMS != nil {
			return a, nil, true
		}
		c.goOn = make(chan string, 1)
		if c.closed {
			c.goOn <- byInput
		}
		return a, c.goOn, true
	}
	return stop{}, nil, false
}

// What ends a stop or closes the box.
const (
	byTime     = "time"
	byGoOn     = "go_on"
	byCloseBox = "close_box"
	byInput    = "input_closed"
)

// reach is called behind each step, on the call thread, and rests there if the
// test wants it. The thread keeps what it has, the lock included.
func (c *control) reach(g *Game, s step, call int64) {
	for {
		a, goOn, found := c.next(s)
		if !found {
			return
		}
		g.out.emit(&StopRecord{T: "stopped", AtNS: g.sys.Clock(), Call: call, Step: s, ForMS: a.forMS})
		by := byTime
		if a.forMS != nil {
			sleep(g.sys, *a.forMS, nil)
		} else {
			by = <-goOn
			c.mu.Lock()
			c.goOn = nil
			c.mu.Unlock()
		}
		g.out.emit(&StopRecord{T: "resumed", AtNS: g.sys.Clock(), Call: call, Step: s, By: by})
	}
}

// openBox opens the message box and returns when it is closed.
func (c *control) openBox(g *Game, call int64, kind string) {
	c.mu.Lock()
	box := make(chan string, 1)
	c.box = box
	if c.closed {
		box <- byInput
	}
	c.mu.Unlock()
	g.out.emit(&BoxRecord{T: "box_open", AtNS: g.sys.Clock(), Call: call, Kind: kind})
	by := <-box
	c.mu.Lock()
	c.box = nil
	c.mu.Unlock()
	g.out.emit(&BoxRecord{T: "box_closed", AtNS: g.sys.Clock(), Call: call, Kind: kind, By: by})
}

// tell ends the wait behind ch, if there is one that nobody has ended yet.
func tell(ch chan string, by string) bool {
	if ch == nil {
		return false
	}
	select {
	case ch <- by:
		return true
	default:
		return false
	}
}

// goOnNow ends a stop without a time. It says whether there was one.
func (c *control) goOnNow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return tell(c.goOn, byGoOn)
}

// closeBox closes the message box. It says whether it was open.
func (c *control) closeBox() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return tell(c.box, byCloseBox)
}

// closeInput counts as go_on and close_box, now and for the rest of the call.
// A stop with a time runs to its end.
func (c *control) closeInput() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	tell(c.goOn, byInput)
	tell(c.box, byInput)
	close(c.input)
}

// rest is the command `silent`: no call for so long. The end of the input ends it.
func (c *control) rest(sys System, ms int64) { sleep(sys, ms, c.input) }

const nsPerMS = int64(time.Millisecond)

// sleep waits for so long by the shared clock, or until early is closed. On
// Windows Go's timers follow a clock that only moves with the ticks of the
// system, so by the shared clock they can end too soon. Then the rest is waited
// for as well.
func sleep(sys System, ms int64, early <-chan struct{}) {
	end := sys.Clock() + ms*nsPerMS
	for left := ms * nsPerMS; left > 0; left = end - sys.Clock() {
		select {
		case <-time.After(time.Duration(left)):
		case <-early:
			return
		}
	}
}
