package game

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"sync"
	"time"
)

// The records, one JSON object in each line (G-905, G-906). A member that ends
// in _ns is a time of the shared clock or a length of time, a heartbeat has the
// unit of A-401. All of them are whole numbers and don't always fit into a
// floating-point number (G-909).

// HelloRecord is the first record of a program.
type HelloRecord struct {
	T       string `json:"t"`
	AtNS    int64  `json:"at_ns"`
	UTC     int64  `json:"utc"` // taken at the same moment as AtNS
	Program string `json:"program"`
	Seed    uint64 `json:"seed"`
	Mixed   bool   `json:"mixed"`
}

// AttachRecord is one try to attach. Call is 0 for the one at the start.
type AttachRecord struct {
	T           string   `json:"t"`
	AtNS        int64    `json:"at_ns"`
	Call        int64    `json:"call"`
	Attached    bool     `json:"attached"`
	Opened      []string `json:"opened"` // by this try
	Object      string   `json:"object,omitempty"`
	ErrorNumber *uint32  `json:"error_number,omitempty"`
	Result      string   `json:"result,omitempty"`
}

// CallRecord is one call.
type CallRecord struct {
	T               string        `json:"t"`
	AtNS            int64         `json:"at_ns"` // the end of the call
	Number          int64         `json:"call"`
	Cmd             string        `json:"cmd"`
	Kind            string        `json:"kind"` // queued, question or empty
	Length          int           `json:"length"`
	Hex             string        `json:"hex"` // the text
	Names           *int          `json:"names,omitempty"`
	Result          *string       `json:"result"` // null if the game ended itself
	ResultHex       string        `json:"result_hex"`
	Word            string        `json:"word,omitempty"` // the result, if it is one of the fixed words
	ErrorNumber     *uint32       `json:"error_number,omitempty"`
	Lock1           *LockRecord   `json:"lock_1,omitempty"`
	ServerHeartbeat *int64        `json:"server_heartbeat,omitempty"`
	Alive           *bool         `json:"alive,omitempty"`
	Lock2           *LockRecord   `json:"lock_2,omitempty"`
	Slot            *int          `json:"slot,omitempty"`
	Settings        *uint8        `json:"settings,omitempty"`
	Answer          *AnswerRecord `json:"answer,omitempty"`
	Items           *int          `json:"items,omitempty"`
	Fits            *bool         `json:"fits,omitempty"`
	Lost            string        `json:"lost,omitempty"`
	Heartbeats      []int64       `json:"heartbeats"`
	Steps           []StepRecord  `json:"steps"`
	Holds           []HoldRecord  `json:"holds"`
	BeginNS         int64         `json:"begin_ns"`
	WholeNS         int64         `json:"whole_ns"`
	Ended           bool          `json:"ended,omitempty"` // the game ended itself (G-504)
}

func (r *CallRecord) setResult(s string) {
	r.Result, r.ResultHex = &s, hex.EncodeToString([]byte(s))
	if slices.Contains([]string{OK, NeedConfig, NotConnected, Pong}, s) {
		r.Word = s
	}
}

// The ways to lose a text.
const (
	LostLock      = "lock"
	LostAbandoned = "abandoned"
	LostFull      = "full"
	LostTooLong   = "too_long"
)

// LockRecord is one wait for the lock.
type LockRecord struct {
	Outcome Grant `json:"outcome"`
	BeginNS int64 `json:"begin_ns"`
	WaitNS  int64 `json:"wait_ns"`
}

// AnswerRecord is the wait for an answer. Length is what stood in the answer
// slot, if the game has looked.
type AnswerRecord struct {
	Signalled bool    `json:"signalled"`
	BeginNS   int64   `json:"begin_ns"`
	WaitNS    int64   `json:"wait_ns"`
	Length    *uint32 `json:"length,omitempty"`
}

// StepRecord is the end of one step.
type StepRecord struct {
	Step step  `json:"step"`
	AtNS int64 `json:"at_ns"`
}

// HoldRecord is one hold. An abandoned lock is kept (G-404), and so is that of
// a question that is too long (G-504): these have no end.
type HoldRecord struct {
	BeginNS int64  `json:"begin_ns"`
	EndNS   *int64 `json:"end_ns"`
	Kept    bool   `json:"kept,omitempty"`
}

// DroppedRecord is a text that was lost.
type DroppedRecord struct {
	T    string `json:"t"`
	AtNS int64  `json:"at_ns"`
	Call int64  `json:"call"`
	Why  string `json:"why"`
}

// SlotRecord says that the slot behind the size was written.
type SlotRecord struct {
	T    string `json:"t"`
	AtNS int64  `json:"at_ns"`
	Call int64  `json:"call"`
}

// RefusedRecord is a text that this part can't play yet.
type RefusedRecord struct {
	T      string `json:"t"`
	AtNS   int64  `json:"at_ns"`
	Cmd    string `json:"cmd"`
	Hex    string `json:"hex"`
	Reason string `json:"reason"`
}

// StopRecord is the beginning (t = stopped) or the end (t = resumed) of a stop.
type StopRecord struct {
	T     string `json:"t"`
	AtNS  int64  `json:"at_ns"`
	Call  int64  `json:"call"`
	Step  step   `json:"step"`
	ForMS *int64 `json:"for_ms,omitempty"` // missing: until go_on
	By    string `json:"by,omitempty"`     // resumed: time, go_on or input_closed
}

// BoxRecord is the opening (t = box_open) or the closing (t = box_closed) of
// the message box.
type BoxRecord struct {
	T    string `json:"t"`
	AtNS int64  `json:"at_ns"`
	Call int64  `json:"call"`
	Kind string `json:"kind"`
	By   string `json:"by,omitempty"` // box_closed: close_box or input_closed
}

// CommandRecord answers a command. T is done, bad_command or, for go_on and
// close_box, acted; then Effect says whether there was something to end.
type CommandRecord struct {
	T      string `json:"t"`
	AtNS   int64  `json:"at_ns"`
	Cmd    string `json:"cmd,omitempty"`
	Effect *bool  `json:"effect,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ErrorRecord is something that Windows refused and that can't fail.
type ErrorRecord struct {
	T     string `json:"t"`
	AtNS  int64  `json:"at_ns"`
	Error string `json:"error"`
}

// EndRecord is the last record.
type EndRecord struct {
	T       string `json:"t"`
	AtNS    int64  `json:"at_ns"`
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
	Skipped int    `json:"skipped"` // commands that waited when the input closed
}

// writer writes the records in the order in which they come. Whoever emits one
// never waits for the reader of the output.
type writer struct {
	mu     sync.Mutex
	wake   *sync.Cond
	queue  []any
	closed bool
	done   chan struct{}
}

func newWriter(out io.Writer) *writer {
	w := &writer{done: make(chan struct{})}
	w.wake = sync.NewCond(&w.mu)
	go w.run(out)
	return w
}

// emit takes a record that nobody changes any more.
func (w *writer) emit(record any) {
	w.mu.Lock()
	w.queue = append(w.queue, record)
	w.mu.Unlock()
	w.wake.Signal()
}

func (w *writer) run(out io.Writer) {
	defer close(w.done)
	for {
		w.mu.Lock()
		for len(w.queue) == 0 && !w.closed {
			w.wake.Wait()
		}
		batch := w.queue
		w.queue = nil
		w.mu.Unlock()
		if len(batch) == 0 {
			return
		}
		var lines bytes.Buffer
		enc := json.NewEncoder(&lines)
		enc.SetEscapeHTML(false)
		for _, record := range batch {
			if err := enc.Encode(record); err != nil {
				panic(err) // the records are plain structures
			}
		}
		// Nobody can be told that the output is broken. The end comes with the
		// end of the input.
		_, _ = out.Write(lines.Bytes())
	}
}

// close writes what is left, but doesn't wait for ever for a reader.
func (w *writer) close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.wake.Signal()
	select {
	case <-w.done:
	case <-time.After(flushLimit):
	}
}
