package voicehelper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// volumeLines is the set_volumes the fake has read, each as "id=percent ..."
// with "+more" when more follow.
func volumeLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- a file in the test's own temporary directory
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		c, err := schema.ParseVoiceControlCommandV6([]byte(line))
		if err != nil || c.SetVolumes == nil {
			t.Fatalf("not a set_volumes: %q: %v", line, err)
		}
		var parts []string
		for _, v := range c.SetVolumes.Volumes {
			parts = append(parts, fmt.Sprintf("%d=%d", v.PrincipalID, v.VolumePercent))
		}
		if c.SetVolumes.More {
			parts = append(parts, "+more")
		}
		out = append(out, strings.Join(parts, " "))
	}
	return out
}

// TestVolumes: a v6 helper has the volumes before Join returns, is then told
// only what changes, gets back to full volume whoever is no longer named, and
// an older helper is told nothing.
func TestVolumes(t *testing.T) {
	type volumes = map[int64]int
	tests := []struct {
		name     string
		versions string
		before   volumes
		changes  []volumes
		want     []string
	}{
		{name: "nobody: the empty list the helper waits for", want: []string{""}},
		{name: "set before the join", before: volumes{7: 0, 5: 40, 9: 100}, want: []string{"5=40 7=0"}},
		{name: "a block and an unblock while in voice", changes: []volumes{{7: 0}, {}}, want: []string{"", "7=0", "7=100"}},
		{name: "an unblock returns the saved volume", before: volumes{7: 30}, changes: []volumes{{7: 0}, {7: 30}}, want: []string{"7=30", "7=0", "7=30"}},
		{name: "only what differs is written", before: volumes{5: 40}, changes: []volumes{{5: 40, 8: 0}, {5: 40, 8: 0}}, want: []string{"5=40", "8=0"}},
		{name: "an older helper", versions: v1 + "," + v2, before: volumes{7: 0}, changes: []volumes{{8: 0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.versions == "" {
				tt.versions = v1 + "," + v2 + "," + v6
			}
			log := filepath.Join(t.TempDir(), "volumes")
			s := newSupervisor(t, storedProfile(t), Timings{}, "-versions", tt.versions, "-volumes-log", log)
			ctx := ctxFor(t)
			s.SetVolumes(tt.before)
			if err := s.Join(ctx, testChannel); err != nil {
				t.Fatalf("join: %v", err)
			}
			first := 0
			if len(tt.want) > 0 {
				first = 1
			}
			// Before Join returned, not some time after.
			if got := volumeLines(t, log); !slices.Equal(got, tt.want[:first]) {
				t.Fatalf("after the join: %q, want %q", got, tt.want[:first])
			}
			n := first
			for _, change := range tt.changes {
				s.SetVolumes(change)
				if n < len(tt.want) {
					n++
					waitFor(t, s, "the volumes", func(Status) bool { return len(volumeLines(t, log)) >= n })
				}
				// The next change is made once this one is answered.
				if err := s.Refresh(ctx); err != nil {
					t.Fatalf("refresh: %v", err)
				}
				r := s.current()
				r.volMu.Lock()
				r.volMu.Unlock() //nolint:staticcheck // waits for the writer
			}
			if got := volumeLines(t, log); !slices.Equal(got, tt.want) {
				t.Errorf("set_volumes %q, want %q", got, tt.want)
			}
			if err := s.Leave(ctx); err != nil {
				t.Fatalf("leave: %v", err)
			}
			waitReaped(t, s)
			assertNoMismatch(t, s)
		})
	}
}

// TestVolumesInLinesAndAgain: more people than one line takes are sent in
// several, and the next helper is sent them all again.
func TestVolumesInLinesAndAgain(t *testing.T) {
	log := filepath.Join(t.TempDir(), "volumes")
	s := newSupervisor(t, storedProfile(t), Timings{}, "-versions", v6, "-volumes-log", log)
	ctx := ctxFor(t)
	all := map[int64]int{}
	for id := int64(1); id <= schema.VoiceControlMaxVolumesPerLine+2; id++ {
		all[id] = 0
	}
	s.SetVolumes(all)
	for join := 1; join <= 2; join++ {
		if err := s.Join(ctx, testChannel); err != nil {
			t.Fatalf("join %d: %v", join, err)
		}
		got := volumeLines(t, log)
		if len(got) != 2*join {
			t.Fatalf("join %d: %d lines, want %d", join, len(got), 2*join)
		}
		full, rest := got[len(got)-2], got[len(got)-1]
		if n := len(strings.Fields(full)); n != schema.VoiceControlMaxVolumesPerLine+1 || !strings.HasSuffix(full, "+more") || rest != "65=0 66=0" {
			t.Errorf("join %d: a line of %d fields, then %q", join, n, rest)
		}
		if err := s.Leave(ctx); err != nil {
			t.Fatalf("leave: %v", err)
		}
		waitReaped(t, s)
	}
}

// TestVolumesRefused: a helper that refuses the first set_volumes would play
// nobody, so the join fails.
func TestVolumesRefused(t *testing.T) {
	s := newSupervisor(t, storedProfile(t), Timings{}, "-versions", v6, "-refuse", "set_volumes:"+string(schema.VoiceControlErrorInvalid))
	err := s.Join(ctxFor(t), testChannel)
	if reasonOf(err) != ReasonHelperIncompatible {
		t.Errorf("join: %v, want %s", err, ReasonHelperIncompatible)
	}
	waitReaped(t, s)
}

// TestVolumesGivenUp: a join given up on before the helper has the volumes
// leaves no helper behind, waiting and playing nobody.
func TestVolumesGivenUp(t *testing.T) {
	s := newSupervisor(t, storedProfile(t), Timings{}, "-versions", v6, "-ignore", "set_volumes")
	ctx, cancel := context.WithTimeout(ctxFor(t), 500*time.Millisecond)
	defer cancel()
	if err := s.Join(ctx, testChannel); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("join: %v, want the deadline", err)
	}
	waitReaped(t, s)
	if st := s.Status(); st.Phase != PhaseIdle {
		t.Errorf("status %+v", st)
	}
}
