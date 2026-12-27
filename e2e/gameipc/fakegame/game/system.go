package game

import "io"

// Refusal is an error that came from Windows.
type Refusal interface {
	error
	// ErrorNumber is Windows' number for it.
	ErrorNumber() uint32
	// Message is Windows' text for it, without a line end.
	Message() string
}

// Grant is the outcome of a wait for the lock.
type Grant string

// The outcomes of a wait for the lock.
const (
	Granted   Grant = "granted"
	TimedOut  Grant = "timeout"
	Abandoned Grant = "abandoned"
	Refused   Grant = "error" // Windows refused the wait itself
)

// Event is one of the two shared events.
type Event interface {
	Set() error
	Reset() error
}

// Lock is the shared lock. It belongs to the thread that got it.
type Lock interface {
	Wait(ms uint32) (Grant, error)
	Release() error
}

// Section is the shared memory before it is mapped.
type Section interface {
	Map(rights uint32, size int) (Memory, error)
	Close() error
}

// Memory is the mapped memory. Each number is read and written in one piece.
type Memory interface {
	Load8(pos int) uint8
	Load16(pos int) uint16
	Store16(pos int, x uint16)
	Load32(pos int) uint32
	Store32(pos int, x uint32)
	Load64(pos int) int64
	Store64(pos int, x int64)
	Read(dst []byte, pos int)
	Write(pos int, src []byte)
}

// System is what the fake game needs of Windows. An error of the Open functions
// and of Map that came from Windows is a Refusal.
type System interface {
	OpenEvent(name string, rights uint32) (Event, error)
	OpenLock(name string, rights uint32) (Lock, error)
	OpenMemory(name string, rights uint32) (Section, error)
	// SignalAndWait signals one event and begins to wait for the other in one
	// single operation (G-501).
	SignalAndWait(signal, wait Event, ms uint32) (bool, error)
	// Clock is the shared clock of all test programs, in nanoseconds (G-909).
	Clock() int64
	// FileTime is the UTC clock as Windows counts it.
	FileTime() int64
	// BothClocks reads Clock and FileTime at the same moment.
	BothClocks() (clock, fileTime int64)
}

// Options are the switches of the program.
type Options struct {
	Seed  uint64 // G-904
	Mixed bool   // G-402
}

// Streams are where the commands come from and where the records go.
type Streams struct {
	In  io.Reader
	Out io.Writer
}
