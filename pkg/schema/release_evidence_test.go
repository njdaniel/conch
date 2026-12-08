package schema

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseEvidenceGolden(t *testing.T) {
	for _, kind := range []string{"base", "matrix", "smoke", "migration", "deployment", "instance", "baseline"} {
		t.Run(kind, func(t *testing.T) {
			name := "release-evidence-" + kind + ".v1.json"
			assertGoldenFixture(t, name, func() any { return new(ReleaseEvidenceV1) })
			golden, err := os.ReadFile(filepath.Join("testdata", name)) // #nosec G304 -- fixed fixture names
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ParseReleaseEvidenceV1(golden); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestReleaseEvidenceProductionRecordShapes(t *testing.T) {
	for _, tc := range []struct{ kind, old, replacement string }{
		{"instance", `"production"`, `"staging"`},
		{"instance", `"add"`, `"remove"`},
		{"instance", `"alpha"`, `"alpha/other"`},
		{"instance", `"2026-12-05T01:00:00Z"`, `"2026-12-05T01:00:00+00:00"`},
		{"instance", `"kind": "instance",`, `"kind": "instance", "tag": "v0.1.0-alpha.27",`},
		{"instance", `"kind": "instance",`, `"kind": "instance", "prev": "",`},
		{"baseline", `"alpha"`, `"alpha/other"`},
		{"baseline", `"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"`, `"not-a-digest"`},
		{"baseline", `"2026-12-05T01:00:00Z"`, `"2026-12-05T01:00:00.1Z"`},
		{"baseline", `"kind": "baseline",`, `"kind": "baseline", "prev": "",`},
	} {
		t.Run(tc.kind+"/"+tc.replacement, func(t *testing.T) {
			golden, err := os.ReadFile(filepath.Join("testdata", "release-evidence-"+tc.kind+".v1.json")) // #nosec G304 -- fixed fixture names
			if err != nil {
				t.Fatal(err)
			}
			mutated := strings.Replace(string(golden), tc.old, tc.replacement, 1)
			if mutated == string(golden) {
				t.Fatal("fixture mutation did not apply")
			}
			if _, err := ParseReleaseEvidenceV1([]byte(mutated)); err == nil {
				t.Fatal("invalid evidence was accepted")
			}
		})
	}
}

func TestReleaseEvidenceClosedShape(t *testing.T) {
	golden, err := os.ReadFile("testdata/release-evidence-smoke.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, old, replacement string }{
		{"extra field", `"voice": "pass"`, `"voice": "pass", "log": "private smoke output"`},
		{"wrong case", `"voice": "pass"`, `"VOICE": "pass"`},
		{"duplicate field", `"voice": "pass"`, `"voice": "fail", "voice": "pass"`},
		{"missing field", `"voice": "pass",`, ""},
		{"wrong payload", `"smoke":`, `"deployment":`},
		{"unknown status", `"voice": "pass"`, `"voice": "ok"`},
		{"null payload", `"kind": "smoke",`, `"kind": "smoke", "deployment": null,`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(string(golden), tc.old, tc.replacement, 1)
			if mutated == string(golden) {
				t.Fatal("fixture mutation did not apply")
			}
			if _, err := ParseReleaseEvidenceV1([]byte(mutated)); err == nil {
				t.Fatal("invalid evidence passed the closed schema")
			}
		})
	}
	for _, data := range [][]byte{
		append(bytes.Clone(golden), []byte("{}")...),
		append(bytes.Repeat([]byte(" "), ReleaseEvidenceMaxBytes), golden...),
	} {
		if _, err := ParseReleaseEvidenceV1(data); err == nil {
			t.Fatal("oversize or trailing JSON was accepted")
		}
	}
}
