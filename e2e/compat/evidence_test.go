package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	cand = "v0.2.0-rc.1"
	prev = "v0.1.0"
)

func check(name string, ok bool) Check { return Check{Name: name, OK: ok, Detail: name + " detail"} }

func TestAssembleClassifies(t *testing.T) {
	pairs := []Pair{
		{Kind: kindBaseline, Client: "conch", ClientVersion: cand, ServerVersion: cand,
			Checks: []Check{check("whoami", true), check("dm-send", true), check("tail", false)}},
		{Kind: kindBaseline, Client: "conch", ClientVersion: prev, ServerVersion: prev,
			Checks: []Check{check("whoami", true), check("dm-send", false), check("tail", true)}},
		{Kind: kindOldClient, Client: "conch", ClientVersion: prev, ServerVersion: cand,
			Checks: []Check{check("whoami", false), check("dm-send", false), check("tail", false)}},
		{Kind: kindNewClient, Client: "conch", ClientVersion: cand, ServerVersion: prev,
			Checks: []Check{check("whoami", true), check("dm-send", false), check("send", false)}},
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
		{0, 2, statusFail, false},   // the candidate's own baseline failing is a fail
		{1, 1, statusAbsent, false}, // a previous release failing its own smoke lacks it
		{2, 0, statusFail, false},   // passes in both baselines, fails across: incompatible
		{2, 1, statusAbsent, false}, // fails in the previous baseline too
		{2, 2, statusAbsent, false}, // fails in the candidate baseline too
		{3, 0, statusPass, true},
		{3, 1, statusAbsent, false},
		{3, 2, statusFail, false}, // no baseline ran it: nothing says it is absent
		{4, 0, statusPinned, true},
	}
	for _, tt := range tests {
		c := e.Pairs[tt.pair].Checks[tt.check]
		if c.Status != tt.status || c.OK != tt.ok {
			t.Errorf("pair %d check %s: status %q ok %v, want %q %v", tt.pair, c.Name, c.Status, c.OK, tt.status, tt.ok)
		}
	}
	want := Summary{Passed: 5, Incompatible: 3, Absent: 4, Pinned: 1}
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
	e := assemble(cand, "local build", []string{prev}, []Artifact{{Version: prev, Name: "conchd_x", SHA256: "ab", Verified: true}}, []Pair{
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
		"| " + prev + " | conchd_x | `ab` | yes |",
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
