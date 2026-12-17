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
	report := filepath.Join(dir, "report")
	const alert = "v1/desktop/alpha/linux-x64.json: ALERT expiring, 10 days left"
	if err := os.WriteFile(report, []byte(alert+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, issue string
		wantComment bool
	}{
		{name: "tracking issue", issue: "123", wantComment: true},
		{name: "missing issue"},
		{name: "invalid issue", issue: "--repo other/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
				if err != nil || !strings.Contains(string(out), "https://github.com/example/repo/actions/runs/456") ||
					strings.Count(string(out), "    "+alert) != 1 {
					t.Fatalf("notify = %v, output:\n%s", err, out)
				}
			} else if err == nil || !strings.Contains(string(out), "Set UPDATE_EXPIRY_WATCH_ISSUE") {
				t.Fatalf("expected configuration error, got %v, output:\n%s", err, out)
			}
		})
	}
}
