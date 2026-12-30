package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestStaleBeforeOffline(t *testing.T) {
	frame := func(state schema.SessionState, status schema.SessionStatus) schema.SessionRosterV1 {
		return schema.SessionRosterV1{Sessions: []schema.SessionV1{{ID: 7, State: state, Status: status}}}
	}
	online := frame(schema.SessionStateOnline, schema.SessionStatusOnline)
	stale := frame(schema.SessionStateStale, schema.SessionStatusStale)
	offline := frame(schema.SessionStateOffline, schema.SessionStatusOffline)
	badStatus := frame(schema.SessionStateStale, schema.SessionStatusIdle)
	other := schema.SessionRosterV1{Sessions: []schema.SessionV1{{ID: 8, State: schema.SessionStateStale}}}

	tests := []struct {
		name    string
		frames  []schema.SessionRosterV1
		wantErr bool
	}{
		{"stale then offline", []schema.SessionRosterV1{online, stale, offline}, false},
		{"straight to offline", []schema.SessionRosterV1{online, offline}, true},
		{"offline before stale", []schema.SessionRosterV1{online, offline, stale}, true},
		{"another session's stale does not count", []schema.SessionRosterV1{online, other, offline}, true},
		{"never offline", []schema.SessionRosterV1{online, stale}, true},
		{"stale with the wrong status", []schema.SessionRosterV1{online, badStatus, offline}, true},
		{"no frames", nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := staleBeforeOffline(tc.frames, 7)
			if (err != nil) != tc.wantErr {
				t.Fatalf("staleBeforeOffline() = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// TestSuiteThresholdsLeaveRoomForStale applies the server's rule, which is that
// a sweep marks a session by the age of its last heartbeat and nothing between
// two sweeps does, to heartbeats that stop at every moment between two sweeps.
// The session must be stale before it is offline each time, also when the sweep
// that should have marked it does not run (issue #2985).
func TestSuiteThresholdsLeaveRoomForStale(t *testing.T) {
	src, err := os.ReadFile(filepath.Join(repoDir, "internal", "server", "sessions.go"))
	must(t, err)
	if want := fmt.Sprintf("defaultSessionSweepInterval = %d * time.Second", int(sweepEvery/time.Second)); !strings.Contains(string(src), want) {
		t.Errorf("the server's sessions.go lacks %q: sweepEvery is not the server's sweep interval", want)
	}
	for _, lost := range []int{0, 1} {
		for silent := time.Duration(0); silent < sweepEvery; silent += 50 * time.Millisecond {
			// silent is the age of the last heartbeat at the first sweep after it.
			skip, wasStale := lost, false
			for age := silent; ; age += sweepEvery {
				if age > suiteSessionStale && skip > 0 {
					skip--
					continue
				}
				if age > suiteSessionOffline {
					break
				}
				wasStale = wasStale || age > suiteSessionStale
			}
			if !wasStale {
				t.Errorf("a session silent for %s at a sweep, with %d sweeps lost, goes offline without being stale", silent, lost)
			}
		}
	}
}

// TestMemberLine draws frames on a screen the way a TUI does, several in one
// write, and checks which the recorder kept.
func TestMemberLine(t *testing.T) {
	frame := func(mark string) string { return "\x1b[1;1Hworker-test \x1b[36m" + mark + "\x1b[0m\r\nother-test ○" }
	for _, tc := range []struct {
		name    string
		writes  []string
		want    []string
		wantErr bool
	}{
		{"stale then offline", []string{frame(markOnline), frame(markStale), frame(markOffline)}, []string{markOnline, markStale, markOffline}, false},
		{"all in one write", []string{frame(markOnline) + frame(markStale) + frame(markOffline)}, []string{markOnline, markStale, markOffline}, false},
		{"redrawn the same", []string{frame(markStale), frame(markStale), frame(markOffline)}, []string{markStale, markOffline}, false},
		{"straight to offline", []string{frame(markOnline), frame(markOffline)}, []string{markOnline, markOffline}, true},
		{"offline before stale", []string{frame(markOffline), frame(markStale)}, []string{markOffline, markStale}, true},
		{"never offline", []string{frame(markOnline), frame(markStale)}, []string{markOnline, markStale}, true},
		{"only another member", []string{"\x1b[1;1Hother-test ◐", "\x1b[1;1Hother-test ○"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			term := &tui{scr: newScreen(3, 40)}
			line := &memberLine{name: "worker-test"}
			term.onDraw(line.note)
			for _, w := range tc.writes {
				term.draw([]byte(w))
			}
			term.onDraw(nil)
			term.draw([]byte(frame(markOnline))) // after the end, not recorded
			if !slices.Equal(line.marks, tc.want) {
				t.Errorf("recorded %v, want %v", line.marks, tc.want)
			}
			if err := line.staleBeforeOffline(); (err != nil) != tc.wantErr {
				t.Errorf("staleBeforeOffline() = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}
