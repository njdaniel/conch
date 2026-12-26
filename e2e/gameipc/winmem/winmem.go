//go:build windows && amd64

package winmem

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procOpenFileMapping      = kernel32.NewProc("OpenFileMappingW")
	procSignalObjectAndWait  = kernel32.NewProc("SignalObjectAndWait")
	procPerformanceCounter   = kernel32.NewProc("QueryPerformanceCounter")
	procPerformanceFrequency = kernel32.NewProc("QueryPerformanceFrequency")
)

// Error is a refusal by Windows.
type Error struct {
	Op     string
	Number uint32
}

func (e *Error) Error() string {
	return fmt.Sprintf("%s: %s (%d)", e.Op, e.Message(), e.Number)
}

// Message is Windows' own text for the number, without the line end. Go's Errno
// looks for the English text first and takes the system's language if there is
// none.
func (e *Error) Message() string { return windows.Errno(e.Number).Error() }

func wrap(op string, err error) error {
	var number windows.Errno
	if errors.As(err, &number) {
		return &Error{Op: op, Number: uint32(number)}
	}
	return fmt.Errorf("%s: %w", op, err)
}

// security makes the attributes for a new object. Empty text means Windows'
// default security.
func security(sddl string) (*windows.SecurityAttributes, error) {
	if sddl == "" {
		return nil, nil
	}
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, wrap("security descriptor", err)
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa)) // #nosec G103 -- Windows asks for the size of the structure
	return sa, nil
}

// created sorts out the answer of a Create function: an object that was there
// already comes with a handle and an error number.
func created(op string, h windows.Handle, err error) (existed bool, _ error) {
	if h != 0 && errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		return true, nil
	}
	if err != nil {
		return false, wrap(op, err)
	}
	return false, nil
}

// Event is a named event.
type Event struct{ h windows.Handle }

// OpenEvent opens an event that exists, with the given rights.
func OpenEvent(name string, rights uint32) (*Event, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenEvent(rights, false, p)
	if err != nil {
		return nil, wrap("OpenEvent", err)
	}
	return &Event{h}, nil
}

// CreateEvent creates an event or opens the one that exists. An existing one
// keeps its kind and its state.
func CreateEvent(name string, manualReset, signalled bool, sddl string) (e *Event, existed bool, err error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	sa, err := security(sddl)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateEvent(sa, flag(manualReset), flag(signalled), p)
	existed, err = created("CreateEvent", h, err)
	if err != nil {
		return nil, false, err
	}
	return &Event{h}, existed, nil
}

func flag(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

// Set signals the event.
func (e *Event) Set() error {
	if err := windows.SetEvent(e.h); err != nil {
		return wrap("SetEvent", err)
	}
	return nil
}

// Reset takes the signal back.
func (e *Event) Reset() error {
	if err := windows.ResetEvent(e.h); err != nil {
		return wrap("ResetEvent", err)
	}
	return nil
}

// Wait waits at most ms milliseconds and says whether the signal came. With 0
// it only looks.
func (e *Event) Wait(ms uint32) (bool, error) {
	g, err := wait("wait for event", e.h, ms)
	return g == Granted, err
}

// Close closes the handle.
func (e *Event) Close() error { return windows.CloseHandle(e.h) }

// SignalAndWait signals one event and begins to wait for another, in one single
// call to Windows. It waits at most ms milliseconds and says whether the signal
// came.
func SignalAndWait(signal, waitFor *Event, ms uint32) (bool, error) {
	r, _, errno := procSignalObjectAndWait.Call(uintptr(signal.h), uintptr(waitFor.h), uintptr(ms), 0)
	switch uint32(r) { // #nosec G115 -- the function returns a DWORD
	case windows.WAIT_OBJECT_0:
		return true, nil
	case uint32(windows.WAIT_TIMEOUT):
		return false, nil
	}
	return false, wrap("SignalObjectAndWait", errno)
}

// Grant is the outcome of a wait for a mutex.
type Grant int

// The outcomes of a wait. Abandoned means that the caller owns the mutex and
// that the thread that had it before ended without giving it back.
const (
	TimedOut Grant = iota
	Granted
	Abandoned
)

func wait(op string, h windows.Handle, ms uint32) (Grant, error) {
	r, err := windows.WaitForSingleObject(h, ms)
	switch r {
	case windows.WAIT_OBJECT_0:
		return Granted, nil
	case windows.WAIT_ABANDONED:
		return Abandoned, nil
	case uint32(windows.WAIT_TIMEOUT):
		return TimedOut, nil
	}
	return TimedOut, wrap(op, err)
}

// Mutex is a named mutex. Windows gives it to a thread, not to a program: the
// goroutine that waits for it has to be locked to its thread until it has given
// it back.
type Mutex struct{ h windows.Handle }

// OpenMutex opens a mutex that exists, with the given rights.
func OpenMutex(name string, rights uint32) (*Mutex, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	h, err := windows.OpenMutex(rights, false, p)
	if err != nil {
		return nil, wrap("OpenMutex", err)
	}
	return &Mutex{h}, nil
}

// CreateMutex creates a mutex that nobody owns, or opens the one that exists.
func CreateMutex(name, sddl string) (m *Mutex, existed bool, err error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	sa, err := security(sddl)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(sa, false, p)
	existed, err = created("CreateMutex", h, err)
	if err != nil {
		return nil, false, err
	}
	return &Mutex{h}, existed, nil
}

// Forever is a wait without a limit.
const Forever uint32 = windows.INFINITE

// Wait waits at most ms milliseconds for the mutex.
func (m *Mutex) Wait(ms uint32) (Grant, error) { return wait("wait for mutex", m.h, ms) }

// Release gives the mutex back once.
func (m *Mutex) Release() error {
	if err := windows.ReleaseMutex(m.h); err != nil {
		return wrap("ReleaseMutex", err)
	}
	return nil
}

// Close closes the handle.
func (m *Mutex) Close() error { return windows.CloseHandle(m.h) }

// Section is shared memory that isn't mapped yet.
type Section struct{ h windows.Handle }

// OpenSection opens shared memory that exists, with the given rights.
func OpenSection(name string, rights uint32) (*Section, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	r, _, errno := procOpenFileMapping.Call(uintptr(rights), 0, uintptr(unsafe.Pointer(p))) // #nosec G103 -- the function takes a pointer to the name, and x/sys doesn't have it
	if r == 0 {
		return nil, wrap("OpenFileMapping", errno)
	}
	return &Section{windows.Handle(r)}, nil
}

// CreateSection creates readable and writable memory backed by the paging file,
// or opens the one that exists, which keeps its size.
func CreateSection(name string, size uint32, sddl string) (s *Section, existed bool, err error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, false, err
	}
	sa, err := security(sddl)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateFileMapping(windows.InvalidHandle, sa, windows.PAGE_READWRITE, 0, size, p)
	existed, err = created("CreateFileMapping", h, err)
	if err != nil {
		return nil, false, err
	}
	return &Section{h}, existed, nil
}

// Close closes the handle. A view that was mapped stays.
func (s *Section) Close() error { return windows.CloseHandle(s.h) }

// ThreadID is Windows' number of the thread that calls.
func ThreadID() uint32 { return windows.GetCurrentThreadId() }
