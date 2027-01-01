package updateschema

import (
	"encoding/json"
	"strings"
	"testing"
)

// Issue #3907: a tag's base record holds exactly the CI jobs that tag ran.
func TestReleaseEvidenceGateNamesForTag(t *testing.T) {
	// The names a run in five parts and one in three report.
	five := []string{"check", "dogfood-check", "p2-hardening-check", "p3-local-check", "desktop-smoke",
		"web-e2e (1/5)", "web-e2e (2/5)", "web-e2e (3/5)", "web-e2e (4/5)", "web-e2e (5/5)"}
	three := []string{"check", "dogfood-check", "p2-hardening-check", "p3-local-check", "desktop-smoke",
		"web-e2e (1/3)", "web-e2e (2/3)", "web-e2e (3/3)"}
	without := func(names []string, i int) []string {
		return append(append([]string{}, names[:i]...), names[i+1:]...)
	}
	renamed := append(without(five, 9), "web-e2e (5/6)")
	mixed := append(without(five, 5), "web-e2e (1/3)")

	for _, tc := range []struct {
		name, tag string
		jobs      []string
		// "" when the record is accepted.
		want string
	}{
		{name: "next release, five", tag: "v0.1.0-alpha.35", jobs: five},
		{name: "next release, three", tag: "v0.1.0-alpha.35", jobs: three, want: "missing required CI results"},
		{name: "fifth job missing", tag: "v0.1.0-alpha.35", jobs: without(five, 9), want: "missing required CI results"},
		{name: "fifth job renamed", tag: "v0.1.0-alpha.35", jobs: renamed, want: `"web-e2e (5/5)" requires`},
		{name: "one name of three among five", tag: "v0.1.0-alpha.35", jobs: mixed, want: `"web-e2e (1/5)" requires`},
		{name: "one job too many", tag: "v0.1.0-alpha.35", jobs: append(append([]string{}, five...), "web-e2e (1/3)"), want: "missing required CI results"},
		{name: "a later hotfix", tag: "v0.1.0-alpha.35.1", jobs: three, want: "missing required CI results"},
		{name: "a much later alpha", tag: "v0.1.0-alpha.340", jobs: three, want: "missing required CI results"},
		{name: "a later minor", tag: "v0.2.0-alpha.1", jobs: three, want: "missing required CI results"},
		{name: "a stable tag", tag: "v0.1.0", jobs: three, want: "missing required CI results"},
		{name: "published release", tag: "v0.1.0-alpha.33.3", jobs: three},
		{name: "release line in flight", tag: "v0.1.0-alpha.34", jobs: three},
		{name: "its hotfix", tag: "v0.1.0-alpha.34.1", jobs: three},
		{name: "old tag, five", tag: "v0.1.0-alpha.34", jobs: five, want: "missing required CI results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			results := map[string]ReleaseEvidenceJobV1{}
			for i, name := range tc.jobs {
				results[name] = ReleaseEvidenceJobV1{JobID: int64(i + 1), Conclusion: "success"}
			}
			data, err := json.Marshal(ReleaseEvidenceV1{
				Type: ReleaseEvidenceType, Version: ReleaseEvidenceVersion, Kind: "base", Tag: tc.tag,
				CandidateSHA256: strings.Repeat("1", 64),
				Base: &ReleaseEvidenceBaseV1{
					Commit: strings.Repeat("a", 40),
					Assets: map[string]string{"conchd": strings.Repeat("2", 64)},
					CI:     ReleaseEvidenceCIV1{RunID: 1, RunAttempt: 1, Results: results},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseReleaseEvidenceV1(data)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}
