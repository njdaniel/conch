package main

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// sessionStates is the states one session was shown in, in the order the
// roster frames carried them, repeats collapsed.
type sessionStates []schema.SessionState

func (st sessionStates) has(want schema.SessionState) bool {
	for _, got := range st {
		if got == want {
			return true
		}
	}
	return false
}

// sessionStatesSeen is the states of session across frames, in order.
func sessionStatesSeen(frames []schema.SessionRosterV1, session int64) sessionStates {
	var out sessionStates
	for _, fr := range frames {
		sess, ok := sessionOf(fr.Sessions, session)
		if !ok {
			continue
		}
		if len(out) == 0 || out[len(out)-1] != sess.State {
			out = append(out, sess.State)
		}
	}
	return out
}

// staleBeforeOffline reports an error unless the frames show session stale
// (with the status stale) and then offline, in that order.
func staleBeforeOffline(frames []schema.SessionRosterV1, session int64) error {
	stale, offline := -1, -1
	for i, fr := range frames {
		sess, ok := sessionOf(fr.Sessions, session)
		if !ok {
			continue
		}
		switch sess.State {
		case schema.SessionStateStale:
			if sess.Status != schema.SessionStatusStale {
				return fmt.Errorf("the stale session shows the status %q", sess.Status)
			}
			if stale < 0 {
				stale = i
			}
		case schema.SessionStateOffline:
			if offline < 0 {
				offline = i
			}
		}
	}
	switch {
	case offline < 0:
		return fmt.Errorf("session #%d was never shown offline", session)
	case stale < 0 || stale > offline:
		// The states seen tell a server that skipped stale from a freeze that came
		// too late for the stale sweep.
		return fmt.Errorf("the session went offline without being seen stale (states seen, in order: %v)", sessionStatesSeen(frames, session))
	}
	return nil
}

// silence says, for a failure, how long the session had been silent: when its
// agent was stopped, and the last heartbeat the server had when it first
// showed the session offline.
func silence(frames []schema.SessionRosterV1, session int64, stopped time.Time) string {
	const clock = "15:04:05.000"
	for _, fr := range frames {
		if sess, ok := sessionOf(fr.Sessions, session); ok && sess.State == schema.SessionStateOffline {
			return fmt.Sprintf("the agent was stopped at %s and the server last heard from it at %s", stopped.UTC().Format(clock), sess.LastSeenAt.Time().UTC().Format(clock))
		}
	}
	return "the agent was stopped at " + stopped.UTC().Format(clock)
}

// The marks the TUI's members line shows a session's liveness with.
const (
	markOnline  = "●"
	markStale   = "◐"
	markOffline = "○"
)

// memberLine records the marks the members line of a TUI showed name with, in
// order, repeats collapsed. Its note is given to tui.onDraw.
type memberLine struct {
	name string

	mu    sync.Mutex
	marks []string
}

func (l *memberLine) note(rows []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, mark := range []string{markOnline, markStale, markOffline} {
		if showing(rows, l.name+" "+mark) && (len(l.marks) == 0 || l.marks[len(l.marks)-1] != mark) {
			l.marks = append(l.marks, mark)
		}
	}
}

// staleBeforeOffline reports an error unless the line showed name stale and
// then offline.
func (l *memberLine) staleBeforeOffline() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	stale, offline := slices.Index(l.marks, markStale), slices.Index(l.marks, markOffline)
	if stale < 0 || offline < stale {
		return fmt.Errorf("the members line did not show %s stale (%s) and then offline (%s); it showed, in order: %v", l.name, markStale, markOffline, l.marks)
	}
	return nil
}
