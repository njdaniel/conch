package lkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// fakeDocker puts a docker script on PATH; "" leaves no docker at all.
func fakeDocker(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	if script != "" {
		// #nosec G306 -- a test script has to be executable
		if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

var errImageReady = errors.New("image ready; stop before downloading lk")

type pullTestHost struct {
	Host
	lines []string
	onSay func()
}

func (*pullTestHost) Mkdir(string) (string, error) { return "", errImageReady }
func (*pullTestHost) Redact(s string) string       { return s }
func (h *pullTestHost) Say(format string, args ...any) {
	h.lines = append(h.lines, fmt.Sprintf(format, args...))
	if h.onSay != nil {
		h.onSay()
	}
}

func TestPrepareImage(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Prepare runs LiveKit only on Linux")
	}
	const refused = "connect: connection refused"
	tests := []struct {
		name     string
		answer   string
		pulls    int
		failures int
		cached   bool
		recover  bool
		cancel   bool
		wantErr  string
		wantSkip string
	}{
		{name: "refused then succeeds", answer: refused, pulls: 2, failures: 1, recover: true},
		{name: "four refusals skip", answer: refused, pulls: 4, failures: 4, wantSkip: refused},
		{name: "four HTTP 503 responses fail", answer: "received unexpected HTTP status: 503 Service Unavailable", pulls: 4, failures: 4, wantErr: "503 Service Unavailable"},
		{name: "missing image is final", answer: "manifest unknown: not found", pulls: 1, failures: 1, wantErr: "not found"},
		{name: "wrong digest is final", answer: "digest did not match", pulls: 1, failures: 1, wantErr: "digest did not match"},
		{name: "offline skips at once", answer: "dial tcp: network is unreachable", pulls: 1, failures: 1, wantSkip: "no network?"},
		{name: "cancel during backoff", answer: refused, pulls: 1, failures: 1, cancel: true},
		{name: "pinned image already present", cached: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("CALLS", calls)
			t.Setenv("ANSWER", tc.answer)
			t.Setenv("CACHED", fmt.Sprint(tc.cached))
			t.Setenv("RECOVER", fmt.Sprint(tc.recover))
			fakeDocker(t, `printf '%s\n' "$*" >> "$CALLS"
case "$1" in
  info) exit 0 ;;
  image) [ "$CACHED" = true ]; exit $? ;;
  pull)
    if [ "$RECOVER" = true ] && [ -e "$0.seen" ]; then exit 0; fi
    : > "$0.seen"
    printf 'Error response from daemon: failed to resolve reference %s\n%s\n' "$3" "$ANSWER" >&2
    exit 1 ;;
esac
exit 2
`)
			oldBackoff := dockerPullBackoff
			t.Cleanup(func() { dockerPullBackoff = oldBackoff })
			dockerPullBackoff = []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			host := &pullTestHost{}
			if tc.cancel {
				dockerPullBackoff[0] = time.Second
				host.onSay = func() { time.AfterFunc(10*time.Millisecond, cancel) }
			}
			_, skip, err := New(host, ctx, "test").Prepare(ctx)
			switch {
			case tc.cancel:
				if !errors.Is(err, errInterrupted) || skip != "" {
					t.Errorf("skip = %q, err = %v, want interruption", skip, err)
				}
			case tc.wantSkip != "":
				if !strings.Contains(skip, tc.wantSkip) || err != nil {
					t.Errorf("skip = %q, err = %v, want offline skip", skip, err)
				}
			case tc.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || skip != "" {
					t.Errorf("skip = %q, err = %v, want failure with %q", skip, err, tc.wantErr)
				}
			default:
				if !errors.Is(err, errImageReady) || skip != "" {
					t.Errorf("skip = %q, err = %v, want to reach the lk download", skip, err)
				}
			}
			got, err := os.ReadFile(calls) // #nosec G304 -- calls is inside t.TempDir
			if err != nil {
				t.Fatal(err)
			}
			want := "info --format {{.ServerVersion}}\nimage inspect " + Image + "\n" + strings.Repeat("pull --quiet "+Image+"\n", tc.pulls)
			if string(got) != want {
				t.Errorf("Docker commands:\n%s\nwant:\n%s", got, want)
			}
			if len(host.lines) != tc.failures {
				t.Errorf("got %d failed-attempt lines, want %d", len(host.lines), tc.failures)
			}
			for i, line := range host.lines {
				if !strings.Contains(line, fmt.Sprintf("attempt %d of 4 failed: ...", i+1)) ||
					strings.Contains(line, "\n") || !strings.HasSuffix(line, tc.answer) {
					t.Errorf("failed-attempt line = %q, want one line ending in %q", line, tc.answer)
				}
			}
		})
	}
}

func TestProbeDocker(t *testing.T) {
	// The first call stays silent (exec, so killing it frees the pipe) and the
	// second answers: a daemon that is slow to answer its first call. The
	// sleep is found by absolute path because PATH holds only the fake.
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep binary")
	}
	slowThenOK := `if [ -e "$0.seen" ]; then echo 24.0.0; exit 0; fi
: > "$0.seen"
exec ` + sleep + ` 30
`
	tests := []struct {
		name    string
		script  string // "" means no docker binary on PATH
		wantErr bool
		wantOut string
		within  time.Duration
	}{
		{"answers after a slow first call", slowThenOK, false, "24.0.0", 3 * time.Second},
		{"no docker binary fails at once", "", true, "executable file not found", time.Second},
		{"daemon that refuses fails at once", "echo 'Cannot connect to the Docker daemon' >&2\nexit 1\n", true, "Cannot connect", time.Second},
		{"daemon that never answers fails within the bound", "exec " + sleep + " 30\n", true, "", 3 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fakeDocker(t, tc.script)
			start := time.Now()
			out, err := probeDocker(context.Background(), 300*time.Millisecond, 1200*time.Millisecond, 50*time.Millisecond)
			if el := time.Since(start); el > tc.within {
				t.Errorf("took %v, want under %v", el, tc.within)
			}
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, want error %v", err, tc.wantErr)
			}
			msg := out
			if err != nil {
				msg += " " + err.Error()
			}
			if !strings.Contains(msg, tc.wantOut) {
				t.Errorf("output %q err %v, want %q", out, err, tc.wantOut)
			}
		})
	}
}
