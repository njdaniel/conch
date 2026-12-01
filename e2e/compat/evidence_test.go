package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const (
	cand = "v0.2.0-rc.1"
	prev = "v0.1.0"
)

func check(name string, ok bool) Check { return Check{Name: name, OK: ok, Detail: name + " detail"} }

func missing(name, in string) Check {
	return Check{Name: name, MissingIn: in, Detail: name + " detail"}
}

func TestAssembleClassifies(t *testing.T) {
	pairs := []Pair{
		{Kind: kindBaseline, Client: "conch", ClientVersion: cand, ServerVersion: cand,
			Checks: []Check{check("whoami", true), check("tail", false), missing("dm-send", cand)}},
		{Kind: kindBaseline, Client: "conch", ClientVersion: prev, ServerVersion: prev,
			Checks: []Check{check("tail", false), missing("dm-send", prev)}},
		{Kind: kindOldClient, Client: "conch", ClientVersion: prev, ServerVersion: cand,
			Checks: []Check{check("tail", false), missing("dm-open", prev)}},
		{Kind: kindNewClient, Client: "conch", ClientVersion: cand, ServerVersion: prev,
			Checks: []Check{missing("dm-send", prev), check("dm-history", false)}},
		{Kind: kindBaseline, Client: "conch", ClientVersion: prev, ServerVersion: prev,
			Checks: []Check{missing(checkSetup, prev)}},
		{Kind: kindMigration, Client: "database", ClientVersion: prev, ServerVersion: cand,
			Checks: []Check{check("whoami", false), missing("send", prev)}},
		{Kind: kindDesktop, Client: "conch-desktop", ClientVersion: prev, ServerVersion: cand,
			Checks: []Check{desktopAdmission(prev, []string{prev}, cand)}},
	}
	e := assemble(cand, "local build", []string{prev}, nil, pairs, time.Date(2026, 12, 1, 12, 0, 0, 0, time.FixedZone("x", 3600)))

	tests := []struct {
		pair, check int
		status      string
		ok          bool
	}{
		{0, 0, statusPass, true},
		{0, 1, statusFail, false},   // the candidate's own baseline failing is a fail
		{0, 2, statusFail, false},   // the candidate lacking a route is a fail, never absent
		{1, 0, statusFail, false},   // a previous baseline's failure without evidence is a fail (a flake shows)
		{1, 1, statusAbsent, false}, // the previous conchd has no handler for it
		{2, 0, statusFail, false},   // the previous baseline failing tail too excuses nothing
		{2, 1, statusAbsent, false}, // the previous CLI has no such command
		{3, 0, statusAbsent, false},
		{3, 1, statusFail, false}, // failed with no evidence of absence
		{4, 0, statusFail, false}, // set-up is never absent
		{5, 0, statusFail, false}, // migration runs the candidate alone: never absent
		{5, 1, statusFail, false},
		{6, 0, statusPinned, true},
	}
	for _, tt := range tests {
		c := e.Pairs[tt.pair].Checks[tt.check]
		if c.Status != tt.status || c.OK != tt.ok {
			t.Errorf("pair %d check %s: status %q ok %v, want %q %v", tt.pair, c.Name, c.Status, c.OK, tt.status, tt.ok)
		}
	}
	want := Summary{Passed: 1, Incompatible: 8, Absent: 3, Pinned: 1}
	if e.Summary != want {
		t.Errorf("summary %+v, want %+v", e.Summary, want)
	}
	if e.GeneratedAt != "2026-12-01T11:00:00Z" {
		t.Errorf("generated_at %q, want UTC RFC 3339", e.GeneratedAt)
	}
	if pairs[2].Checks[0].Status != "" {
		t.Error("assemble changed its input")
	}
}

func TestEvidenceJSON(t *testing.T) {
	e := assemble(cand, "release", []string{prev}, nil, []Pair{
		{Kind: kindBaseline, Client: "conch", ClientVersion: cand, ServerVersion: cand, Checks: []Check{check("whoami", true)}},
	}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	data, err := marshalEvidence(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(string(data), "}\n") {
		t.Error("the file should end with a newline")
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"format", "candidate", "candidate_source", "previous", "artifacts", "pairs", "summary", "generated_at"} {
		if _, ok := doc[k]; !ok {
			t.Errorf("missing top-level %q", k)
		}
	}
	if a, ok := doc["artifacts"].([]any); !ok || len(a) != 0 {
		t.Errorf("artifacts %v, want an empty list, never null", doc["artifacts"])
	}
	pair := doc["pairs"].([]any)[0].(map[string]any)
	for _, k := range []string{"kind", "client", "client_version", "server_version", "checks"} {
		if _, ok := pair[k]; !ok {
			t.Errorf("missing pair field %q", k)
		}
	}
	c := pair["checks"].([]any)[0].(map[string]any)
	if !reflect.DeepEqual(c, map[string]any{"name": "whoami", "ok": true, "status": "pass", "detail": "whoami detail"}) {
		t.Errorf("check %v", c)
	}
	var back Evidence
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, e) {
		t.Errorf("round trip: %+v, want %+v", back, e)
	}
}

func TestMarkdown(t *testing.T) {
	e := assemble(cand, "local build", []string{prev}, []Artifact{{Version: prev, Name: "conchd_x", SHA256: "ab", Verified: true, Attestation: "verified (release.yml, refs/tags/" + prev + ")"}}, []Pair{
		{Kind: kindBaseline, Client: "conch", ClientVersion: cand, ServerVersion: cand, Checks: []Check{check("whoami", true)}},
		{Kind: kindNewClient, Client: "conch", ClientVersion: cand, ServerVersion: prev, Checks: []Check{{Name: "send", Detail: "a | b\nc"}}},
		{Kind: kindDesktop, Client: "conch-desktop", ClientVersion: prev, ServerVersion: cand, Checks: []Check{desktopAdmission(prev, []string{prev}, cand)}},
	}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	md := markdown(e)
	for _, want := range []string{
		"# Compatibility matrix: " + cand,
		"**1 passed, 1 incompatible, 0 absent in a release, 1 pinned.**",
		"| new-client | conch " + cand + " | conchd " + prev + " | 1 fail |",
		"`send` fail: a \\| b c",
		"pinned (by design until step 3b)",
		"| " + prev + " | conchd_x | `ab` | yes | verified (release.yml, refs/tags/" + prev + ") |",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
}

func TestPreviousTags(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, time.UTC) }
	releases := []release{
		{TagName: "v0.1.0-alpha.24", PublishedAt: day(30)},
		{TagName: "v0.1.0-alpha.22", PublishedAt: day(24)},
		{TagName: "v0.1.0-alpha.23", PublishedAt: day(27)},
		{TagName: "v0.1.0-alpha.25", IsDraft: true},
		{TagName: "v0.1.0-alpha.21", PublishedAt: day(18)},
	}
	tests := []struct {
		candidate string
		n         int
		want      []string
	}{
		{"local", 2, []string{"v0.1.0-alpha.24", "v0.1.0-alpha.23"}},
		{"v0.1.0-alpha.24", 2, []string{"v0.1.0-alpha.23", "v0.1.0-alpha.22"}},
		{"v0.1.0-alpha.23", 5, []string{"v0.1.0-alpha.22", "v0.1.0-alpha.21"}},
		{"v0.1.0-alpha.21", 2, []string{}},
		{"v0.1.0-alpha.25", 1, []string{"v0.1.0-alpha.24"}}, // a draft candidate cuts nothing off
	}
	for _, tt := range tests {
		if got := previousTags(releases, tt.candidate, tt.n); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("previousTags(%s, %d) = %v, want %v", tt.candidate, tt.n, got, tt.want)
		}
	}
}

func TestParseChecksums(t *testing.T) {
	a := strings.Repeat("a", 64)
	b := strings.Repeat("B", 64)
	c := strings.Repeat("c", 64)
	got := parseChecksums(a + "  conch_v1_linux_amd64\n" + b + " *./conchd_v1_linux_amd64\n" + c + "  ./x\nnot a line\nshort  y\n")
	want := map[string]string{"conch_v1_linux_amd64": a, "conchd_v1_linux_amd64": strings.ToLower(b), "x": c}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseChecksums = %v, want %v", got, want)
	}
}

func TestDesktopAdmission(t *testing.T) {
	tests := []struct {
		admits []string
		server string
		want   string
	}{
		{[]string{prev}, prev, "is listed"},
		{[]string{prev}, cand, "is not listed"},
		{nil, cand, "could not be read"},
	}
	for _, tt := range tests {
		c := desktopAdmission(prev, tt.admits, tt.server)
		if !c.OK || c.Status != statusPinned || !strings.Contains(c.Detail, tt.want) || !strings.HasPrefix(c.Detail, "pinned (by design until step 3b)") {
			t.Errorf("desktopAdmission(%v, %s) = %+v, want pinned, %q", tt.admits, tt.server, c, tt.want)
		}
	}
}

func TestPreviousList(t *testing.T) {
	tests := []struct {
		flag, candidate string
		want            []string
	}{
		{"v1, v2", "local-ish", []string{"v1", "v2"}},
		{"v1,v1,,v2", "v3", []string{"v1", "v2"}},
		{"v3,v2", "v3", []string{"v2"}}, // never the candidate itself
		{"", "v3", []string{}},
	}
	for _, tt := range tests {
		if got := previousList(tt.flag, tt.candidate); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("previousList(%q, %q) = %v, want %v", tt.flag, tt.candidate, got, tt.want)
		}
	}
}

func TestIsRouterMiss(t *testing.T) {
	tests := []struct {
		status int
		body   string
		want   bool
	}{
		{404, "404 page not found\n", true},
		{405, "Method Not Allowed\n", true},
		{404, "", true},
		{404, `{"error":{"code":"dm_not_found","message":"conversation not found"}}`, false}, // a handler that answered
		{400, "bad request", false},
		{200, "{}", false},
	}
	for _, tt := range tests {
		if got := isRouterMiss(tt.status, []byte(tt.body)); got != tt.want {
			t.Errorf("isRouterMiss(%d, %q) = %v, want %v", tt.status, tt.body, got, tt.want)
		}
	}
}

func TestCLIUnknownCommand(t *testing.T) {
	tests := []struct {
		detail string
		want   bool
	}{
		{`exit status 2: conch: cli: unknown dm subcommand "send"`, true},
		{"exit status 2: conch — the Conch command-line client Usage: ...", true},
		{"exit status 1: conch: cli: unknown command \"dm\"", true},
		{"exit status 1: conch: cli: server returned 404 Not Found", false},
		{"exit status 1: conch: conversation not found", false},
	}
	for _, tt := range tests {
		if got := cliUnknownCommand(tt.detail); got != tt.want {
			t.Errorf("cliUnknownCommand(%q) = %v, want %v", tt.detail, got, tt.want)
		}
	}
}

func TestRedact(t *testing.T) {
	srv := &server{op: "op-secret"}
	ann := person{name: "ann", token: "ann-secret"}
	bob := person{name: "bob", token: ""}
	got := redact("op-secret then ann-secret twice ann-secret", srv, ann, bob)
	if want := "[operator token] then [ann's token] twice [ann's token]"; got != want {
		t.Errorf("redact = %q, want %q", got, want)
	}
	if got := redact("nothing", nil); got != "nothing" {
		t.Errorf("redact without a server = %q", got)
	}
}

func TestOneLineTruncatesOnRunes(t *testing.T) {
	s := strings.Repeat("é", 301)
	got := oneLine(s)
	if !utf8.ValidString(got) {
		t.Fatalf("oneLine split a character: %q", got)
	}
	if want := strings.Repeat("é", 300) + "…"; got != want {
		t.Errorf("oneLine kept %d runes, want 300 and an ellipsis", utf8.RuneCountInString(got))
	}
}

func TestCheckDigest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conchd_v1")
	if err := os.WriteFile(path, []byte("binary"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("binary"))
	good := hex.EncodeToString(sum[:])
	tests := []struct {
		sums    map[string]string
		wantErr string
	}{
		{map[string]string{"conchd_v1": good}, ""},
		{map[string]string{"conchd_v1": strings.Repeat("0", 64)}, "does not match checksums.txt"},
		{map[string]string{"other": good}, "is not in its checksums.txt"},
	}
	for _, tt := range tests {
		got, err := checkDigest(path, "conchd_v1", tt.sums)
		switch {
		case tt.wantErr == "" && (err != nil || got != good):
			t.Errorf("checkDigest(%v) = %q, %v; want %q", tt.sums, got, err, good)
		case tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)):
			t.Errorf("checkDigest(%v) error %v, want %q", tt.sums, err, tt.wantErr)
		}
	}
}

// An old-client pair whose CLI predates conch dm: dm open is refused as an
// unknown command and the DM checks after it never run. They are absent in
// that CLI's version, not fails; a dm open that failed for another reason
// leaves them failing.
func TestSkippedDMChecksOfAPreDMClient(t *testing.T) {
	skipped := func() []Check {
		return []Check{
			{Name: "whoami", OK: true, Detail: "name: ann"},
			{Name: "dm-open", MissingIn: prev, Detail: `conch: cli: unknown command "dm"; conch ` + prev + " has no such command"},
			{Name: "dm-send", Detail: noConversation},
			{Name: "dm-history", Detail: noConversation},
			{Name: "read-state", Detail: noConversation},
		}
	}
	pair := Pair{Kind: kindOldClient, Client: "conch", ClientVersion: prev, ServerVersion: cand, Checks: skippedForMissingCLI(skipped(), prev)}
	e := assemble(cand, "local build", []string{prev}, nil, []Pair{pair}, time.Time{})
	for _, c := range e.Pairs[0].Checks[1:] {
		if c.Status != statusAbsent || c.MissingIn != prev {
			t.Errorf("%s: status %q missing_in %q, want absent in %s", c.Name, c.Status, c.MissingIn, prev)
		}
	}
	if e.Summary != (Summary{Passed: 1, Absent: 4}) {
		t.Errorf("summary %+v, want 1 passed and 4 absent", e.Summary)
	}

	// dm open failed for another reason: the skipped checks stay fails.
	other := skipped()
	other[1] = Check{Name: "dm-open", Detail: "exit status 1: conch: this person can't be messaged right now"}
	pair.Checks = skippedForMissingCLI(other, prev)
	e = assemble(cand, "local build", []string{prev}, nil, []Pair{pair}, time.Time{})
	if e.Summary != (Summary{Passed: 1, Incompatible: 4}) {
		t.Errorf("dm open refused by the server: summary %+v, want 1 passed and 4 incompatible", e.Summary)
	}

	// The candidate's own CLI lacking dm is never absent.
	own := skipped()
	own[1].MissingIn = cand
	pair = Pair{Kind: kindNewClient, Client: "conch", ClientVersion: cand, ServerVersion: prev, Checks: skippedForMissingCLI(own, cand)}
	e = assemble(cand, "local build", []string{prev}, nil, []Pair{pair}, time.Time{})
	if e.Summary.Absent != 0 {
		t.Errorf("the candidate's CLI lacking dm: %d absent, want none", e.Summary.Absent)
	}
}
