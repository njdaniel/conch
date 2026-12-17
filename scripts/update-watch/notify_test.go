package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNotify(t *testing.T) {
	dir := t.TempDir()
	fixture, err := os.ReadFile("testdata/gh.sh")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gh"), fixture, 0o700); err != nil { // #nosec G306 G703 -- executable fixture in t.TempDir.
		t.Fatal(err)
	}
	const alert = "v1/desktop/alpha/linux-x64.json: ALERT expiring, 10 days left"
	for _, tc := range []struct {
		name, issue, extraReport string
		wantComment, truncated   bool
	}{
		{name: "tracking issue", issue: "123", wantComment: true},
		{name: "oversized line", issue: "123", extraReport: strings.Repeat("x", 1<<20) + "\n", wantComment: true, truncated: true},
		{name: "oversized UTF-8 report", issue: "123", extraReport: strings.Repeat(strings.Repeat("界", 100)+"\n", 250), wantComment: true, truncated: true},
		{name: "missing issue"},
		{name: "invalid issue", issue: "--repo other/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := filepath.Join(t.TempDir(), "report")
			if err := os.WriteFile(report, []byte(alert+"\n"+tc.extraReport), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "notify.sh", report) // #nosec G204 -- report is a fixture in t.TempDir.
			cmd.Env = []string{
				"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"),
				"GITHUB_SERVER_URL=https://github.com",
				"GITHUB_REPOSITORY=example/repo",
				"GITHUB_RUN_ID=456",
				"UPDATE_EXPIRY_WATCH_ISSUE=" + tc.issue,
			}
			out, err := cmd.CombinedOutput()
			if tc.wantComment {
				if len(out) >= 60000 {
					t.Fatalf("comment is %d bytes, want below 60000", len(out))
				}
				if err != nil || !strings.Contains(string(out), "https://github.com/example/repo/actions/runs/456") ||
					strings.Count(string(out), "    "+alert) != 1 {
					t.Fatalf("notify = %v, output:\n%s", err, out)
				}
				if got := strings.HasSuffix(string(out), "    [report truncated]\n"); got != tc.truncated {
					t.Errorf("comment truncated = %t, want %t", got, tc.truncated)
				}
			} else if err == nil || !strings.Contains(string(out), "Set UPDATE_EXPIRY_WATCH_ISSUE") {
				t.Fatalf("expected configuration error, got %v, output:\n%s", err, out)
			}
		})
	}
}
