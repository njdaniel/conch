//go:build windows && amd64

package main

import (
	"errors"
	"fmt"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/game"
	"github.com/njdaniel/conch/e2e/gameipc/winmem"
)

// system joins the steps in package game to Windows.
type system struct{}

// refusal is winmem's error in the words of package game.
type refusal struct{ err *winmem.Error }

func (r refusal) Error() string       { return r.err.Error() }
func (r refusal) ErrorNumber() uint32 { return r.err.Number }
func (r refusal) Message() string     { return r.err.Message() }

func refused(err error) error {
	var e *winmem.Error
	if errors.As(err, &e) {
		return refusal{e}
	}
	return err
}

func (system) OpenEvent(name string, rights uint32) (game.Event, error) {
	e, err := winmem.OpenEvent(name, rights)
	if err != nil {
		return nil, refused(err)
	}
	return e, nil
}

func (system) OpenLock(name string, rights uint32) (game.Lock, error) {
	m, err := winmem.OpenMutex(name, rights)
	if err != nil {
		return nil, refused(err)
	}
	return lock{m}, nil
}

func (system) OpenMemory(name string, rights uint32) (game.Section, error) {
	s, err := winmem.OpenSection(name, rights)
	if err != nil {
		return nil, refused(err)
	}
	return section{s}, nil
}

func (system) SignalAndWait(signal, wait game.Event, ms uint32) (bool, error) {
	s, ok1 := signal.(*winmem.Event)
	w, ok2 := wait.(*winmem.Event)
	if !ok1 || !ok2 {
		return false, fmt.Errorf("%T and %T aren't Windows' events", signal, wait)
	}
	return winmem.SignalAndWait(s, w, ms)
}

func (system) Clock() int64                        { return winmem.Clock() }
func (system) FileTime() int64                     { return winmem.FileTime() }
func (system) BothClocks() (clock, fileTime int64) { return winmem.BothClocks() }

type lock struct{ *winmem.Mutex }

func (l lock) Wait(ms uint32) (game.Grant, error) {
	g, err := l.Mutex.Wait(ms)
	switch g {
	case winmem.Granted:
		return game.Granted, err
	case winmem.Abandoned:
		return game.Abandoned, err
	}
	return game.TimedOut, err
}

type section struct{ *winmem.Section }

func (s section) Map(rights uint32, size int) (game.Memory, error) {
	v, err := s.Section.Map(rights, uintptr(size)) // #nosec G115 -- the size is a constant of the layout
	if err != nil {
		return nil, refused(err)
	}
	return v, nil
}
