package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

const seedTag = "v0.1.0-alpha.27"

func (f fixture) writeInstance(sequence int, name, action, stamp string) {
	f.t.Helper()
	doc := schema.ReleaseEvidenceV1{Type: schema.ReleaseEvidenceType, Version: schema.ReleaseEvidenceVersion, Kind: "instance",
		Instance: &schema.ReleaseEvidenceInstanceV1{Environment: "production", Instance: name, Action: action, Time: stamp}}
	putJSON(f.t, filepath.Join(f.git.dir, evidenceRoot, instancesDir,
		fmt.Sprintf("%02d-%s-%s.json", sequence, name, action)), doc)
}

func (f fixture) candidateDeployment(instance, link string) schema.ReleaseEvidenceV1 {
	d := f.record("deployment", link)
	d.Deployment = &schema.ReleaseEvidenceDeploymentV1{
		Environment: "production", Instance: instance, FromTag: previousTag, ToTag: candidate,
		ExecutableSHA256: f.base.Base.Assets[serverAsset], Result: "ok", Operator: "workstation", Time: "2026-12-05T01:00:00Z",
	}
	return d
}

func (f fixture) olderDeployment() schema.ReleaseEvidenceV1 {
	d := f.record("deployment", digest([]byte(olderTag)))
	d.Tag = olderTag
	d.CandidateSHA256 = digest([]byte("checksums for " + olderTag))
	d.Deployment = &schema.ReleaseEvidenceDeploymentV1{
		Environment: "production", Instance: "opctl", FromTag: previousTag, ToTag: olderTag,
		ExecutableSHA256: digest([]byte("conchd " + olderTag)), Result: "ok", Operator: "workstation", Time: "2026-12-02T01:00:00Z",
	}
	return d
}

func TestProductionRecordOrder(t *testing.T) {
	t.Run("first-parent order across directories", func(t *testing.T) {
		f := newFixture(t, "rollback-baseline")
		f.git.env = append(f.git.env, "GIT_COMMITTER_DATE=2026-12-04T00:00:00Z")
		f.gitRun("switch", "-qc", "older-outcome")
		f.writeRecord(1, f.olderDeployment())
		f.save("record older outcome on a topic branch")
		f.gitRun("switch", "-q", "main")
		f.addRecords("valid")
		f.check(t, "")
		f.gitRun("merge", "-q", "--no-ff", "--no-edit", "older-outcome")
		out := f.check(t, "migration from "+olderTag+" (production instance opctl) requires a passing rehearsal")
		if !strings.Contains(out, "before its first-parent commit's predecessor") {
			t.Fatalf("missing record time warning:\n%s", out)
		}
	})
	t.Run("same-directory rollback with earlier time", func(t *testing.T) {
		f := newFixture(t, "rollback-baseline")
		f.addRecords("valid")
		tail := filepath.Join(evidenceRoot, previousTag, "03-deployment.json")
		d := f.record("deployment", digest([]byte(f.gitRun("show", "HEAD:"+tail)+"\n")))
		d.Tag = previousTag
		d.CandidateSHA256 = digest([]byte("checksums for " + previousTag))
		d.Deployment = f.olderDeployment().Deployment
		d.Deployment.Result = "rolled_back"
		f.writeRecord(4, d)
		f.save("record rollback with the operator's earlier timestamp")
		f.check(t, "migration from "+olderTag+" (production instance opctl) requires a passing rehearsal")
	})
	t.Run("conflicting directories in one commit", func(t *testing.T) {
		f := newFixture(t, "valid")
		link := f.addRecords("valid")
		f.writeRecord(1, f.olderDeployment())
		f.writeRecord(4, f.candidateDeployment("opctl", link))
		f.save("record conflicting production outcomes together")
		f.check(t, "production instance opctl has no confirmed deployment baseline")
	})
	for _, scope := range []string{candidate, olderTag, instancesDir} {
		t.Run("future "+scope, func(t *testing.T) {
			f := newFixture(t, "valid")
			link := f.addRecords("valid")
			base := f.gitRun("rev-parse", "HEAD")
			const future = "2999-01-01T00:00:00Z"
			switch scope {
			case instancesDir:
				f.writeInstance(4, "opctl", "retire", future)
			case candidate:
				d := f.candidateDeployment("opctl", link)
				d.Deployment.Time = future
				f.writeRecord(4, d)
			case olderTag:
				d := f.olderDeployment()
				d.Deployment.Time = future
				f.writeRecord(1, d)
			}
			f.save("future-dated record")
			if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), "future-dated") {
				t.Fatalf("hygiene did not refuse future record: %v", err)
			}
			if scope == olderTag {
				out := f.check(t, "production instance opctl has no confirmed deployment baseline")
				if !strings.Contains(out, "future-dated") {
					t.Fatalf("missing future-time refusal:\n%s", out)
				}
			} else {
				f.check(t, "future-dated")
			}
		})
	}
}

func TestProductionInstanceList(t *testing.T) {
	f := newFixture(t, "valid")
	link := f.addRecords("valid")
	f.writeRecord(4, f.candidateDeployment("records-only", link))
	f.save("record a deployment to a target outside the list")
	out := f.check(t, "")
	for _, line := range []string{
		"Production baseline for alpha: " + previousTag + " (" + evidenceRoot + "/" + previousTag + "/01-deployment.json, kind deployment)",
		"Production baseline for records-only: " + previousTag + " (" + evidenceRoot + "/" + candidate + "/04-deployment.json, kind deployment)",
		"Retired production instances: (none)",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q from output:\n%s", line, out)
		}
	}

	f.writeInstance(4, "pioneer", "add", "2026-12-05T01:00:00Z")
	f.save("add a production instance with no deployment records")
	f.check(t, "production instance pioneer has no confirmed deployment baseline")

	f.writeInstance(5, "pioneer", "retire", "2026-12-04T01:00:00Z")
	f.writeInstance(6, "records-only", "retire", "2026-12-04T01:00:00Z")
	f.save("retire both instances using an earlier operator timestamp")
	out = f.check(t, "")
	if !strings.Contains(out, "Retired production instances: pioneer, records-only\n") ||
		strings.Contains(out, "Production baseline for records-only:") {
		t.Fatalf("incorrect retired instances:\n%s", out)
	}

	f.writeInstance(7, "records-only", "add", "2026-12-04T01:00:00Z")
	f.save("restore an instance to production")
	f.check(t, "production instance records-only has no confirmed deployment baseline")
}

func TestProductionInstanceListRefusals(t *testing.T) {
	t.Run("no evidence of a production target", func(t *testing.T) {
		f := newFixture(t, "seed-empty")
		f.addRecords("seed-empty")
		f.check(t, "no production instances found")
	})
	t.Run("sequence added out of order", func(t *testing.T) {
		f := newFixture(t, "valid")
		f.addRecords("valid")
		f.writeInstance(5, "opctl", "add", "2026-12-04T01:00:00Z")
		f.save("add instance record five first")
		f.writeInstance(4, "opctl", "retire", "2026-12-04T01:00:00Z")
		f.save("fill the gap in the file sequence")
		f.check(t, "added out of sequence on main")
	})
}

func TestInstanceHygiene(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"append", ""},
		{"modify", "evidence is append-only"},
		{"delete", "evidence is append-only"},
		{"wrong filename", "wrong sequence, instance or action"},
		{"unknown field", "unknown, missing or invalid fields"},
		{"nested", "must be a mode 100644 evidence file directly under"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "valid")
			f.addRecords("valid")
			base := f.gitRun("rev-parse", "HEAD")
			first := filepath.Join(evidenceRoot, instancesDir, "01-alpha-add.json")
			newName := filepath.Join(evidenceRoot, instancesDir, "04-alpha-retire.json")
			switch tc.name {
			case "modify":
				f.writeInstance(1, "alpha", "add", "2026-12-05T01:00:00Z")
			case "delete":
				f.gitRun("rm", "--", first)
			default:
				f.writeInstance(4, "alpha", "retire", "2026-12-04T01:00:00Z")
				switch tc.name {
				case "wrong filename":
					f.gitRun("add", "--", newName)
					f.gitRun("mv", "--", newName, filepath.Join(evidenceRoot, instancesDir, "04-alpha-add.json"))
				case "unknown field":
					put(t, filepath.Join(f.git.dir, newName), []byte(`{"type":"release-evidence","unexpected":true}`), 0o644)
				case "nested":
					f.gitRun("add", "--", newName)
					target := filepath.Join(evidenceRoot, instancesDir, "nested", filepath.Base(newName))
					put(t, filepath.Join(f.git.dir, target), []byte("{}"), 0o644)
				}
			}
			f.save(tc.name)
			err := checkPR(t.Context(), f.git.dir, base, "HEAD")
			if (tc.want == "" && err != nil) || (tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want))) {
				t.Fatalf("hygiene got %v, want %q", err, tc.want)
			}
			if tc.name == "modify" {
				f.check(t, tc.want)
			}
		})
	}
}

func TestDefectiveDirectoryRecovery(t *testing.T) {
	for _, change := range []string{"broken chain", "deleted directory", "duplicate field", "nested record"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t, "valid")
			link := f.addRecords("valid")
			d := f.olderDeployment()
			if change != "duplicate field" {
				f.writeRecord(1, d)
				f.save("reviewed evidence affecting only opctl")
			}
			file := filepath.Join(evidenceRoot, olderTag, "01-deployment.json")
			switch change {
			case "broken chain":
				d.Prev = digest([]byte("wrong prev"))
				f.writeRecord(2, d)
			case "deleted directory":
				f.gitRun("rm", "--", file)
			case "duplicate field":
				put(t, filepath.Join(f.git.dir, file), []byte(`{"kind":"deployment","deployment":
					{"environment":"production","instance":"opctl","result":"ok","result":"ok"}}`), 0o644)
			case "nested record":
				putJSON(t, filepath.Join(f.git.dir, evidenceRoot, olderTag, "nested", "02-deployment.json"), d)
			}
			f.save(change)
			out := f.check(t, "production instance opctl has no confirmed deployment baseline")
			if !strings.Contains(out, "ignoring defective evidence directory for "+olderTag) {
				t.Fatalf("missing defective directory warning:\n%s", out)
			}

			f.writeRecord(4, f.candidateDeployment("opctl", link))
			f.save("review a fresh record for the affected instance")
			f.check(t, "")
		})
	}
}

func TestDefectiveDirectoryWithUnnamedRecord(t *testing.T) {
	for _, shape := range []string{"array", "oversize", "misspelled instance", "mis-cased instance", "unparsable"} {
		t.Run(shape, func(t *testing.T) {
			f := newFixture(t, "valid")
			link := f.addRecords("valid")
			d := f.olderDeployment()
			d.Prev = f.writeRecord(1, d)
			f.save("record named deployment")
			data, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			switch shape {
			case "array":
				data = fmt.Appendf(nil, "[%s]", data)
			case "oversize":
				data = append(data, bytes.Repeat([]byte(" "), schema.ReleaseEvidenceMaxBytes)...)
			case "misspelled instance":
				data = bytes.ReplaceAll(data, []byte(`"instance"`), []byte(`"instnace"`))
			case "mis-cased instance":
				data = bytes.ReplaceAll(data, []byte(`"instance"`), []byte(`"Instance"`))
			case "unparsable":
				data = []byte("{broken JSON")
			}
			file := filepath.Join(evidenceRoot, olderTag, "02-deployment.json")
			put(t, filepath.Join(f.git.dir, file), data, 0o644)
			f.save("append unnamed deployment")
			f.check(t, "production instance alpha has no confirmed deployment baseline")
			f.gitRun("rm", "--", file)
			f.save("remove the unnamed deployment")
			f.check(t, "production instance alpha has no confirmed deployment baseline")

			link = f.writeRecord(4, f.candidateDeployment("alpha", link))
			f.save("confirm the first baseline again")
			f.check(t, "production instance conch has no confirmed deployment baseline")
			link = f.writeRecord(5, f.candidateDeployment("conch", link))
			f.save("confirm the second baseline again")
			f.check(t, "production instance opctl has no confirmed deployment baseline")
			f.writeRecord(6, f.candidateDeployment("opctl", link))
			f.save("confirm the last baseline again")
			f.check(t, "")
		})
	}
}

func TestPreEvidenceTagRefusesDeployment(t *testing.T) {
	f := newFixture(t, "valid")
	f.gitRun("tag", seedTag, olderTag)
	f.addRecords("valid")
	putJSON(t, filepath.Join(f.root, "seed", "release.json"), map[string]any{
		"tagName": seedTag, "assets": []map[string]string{{"name": checksumsFile}},
	})
	d := f.olderDeployment()
	d.Tag, d.Deployment.ToTag = seedTag, seedTag
	base := f.gitRun("rev-parse", "HEAD")
	f.writeRecord(1, d)
	f.save("append deployment to a pre-evidence tag")
	want := "allows only baseline records"
	if err := run(t.Context(), []string{"hygiene", f.git.dir, base, "HEAD"}, nil); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("hygiene did not refuse deployment record: %v", err)
	}
	out := f.check(t, "production instance opctl has no confirmed deployment baseline")
	if !strings.Contains(out, want) {
		t.Fatalf("missing pre-evidence kind refusal:\n%s", out)
	}
}

func TestFirstUseSeed(t *testing.T) {
	for _, tc := range []struct{ mode, warning string }{
		{"seed-valid", ""},
		{"seed-unattested", "attestation for checksums.txt"},
		{"seed-wrong-ref", "attestation for checksums.txt"},
		{"seed-wrong-workflow", "attestation for checksums.txt"},
		{"seed-wrong-manifest", "checksums.txt SHA-256 does not match"},
		{"seed-missing-amd64", "missing seed checksums.txt asset"},
		{"seed-missing-arm64", "missing seed checksums.txt asset"},
		{"seed-duplicate-amd64", "duplicate seed checksums.txt asset"},
		{"seed-duplicate-arm64", "duplicate seed checksums.txt asset"},
		{"seed-wrong-executable", "executable SHA-256 does not match"},
		{"seed-mismatched-tag", "missing or mismatched release metadata"},
		{"seed-has-base", "release has release-evidence.json"},
		{"seed-initial-prev", "must start the baseline chain without prev"},
		{"seed-later-empty-prev", "shares a prev SHA-256"},
		{"seed-repeat", "repeats a baseline for"},
		{"seed-mixed", "mixes baseline records"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t, tc.mode)
			f.gitRun("tag", seedTag, olderTag)
			f.addRecords(tc.mode)
			f.check(t, "production instance alpha has no confirmed deployment baseline")

			seed := filepath.Join(f.root, "seed")
			exe := digest([]byte("old amd64 executable"))
			armExe := digest([]byte("old arm64 executable"))
			amd64 := exe + "  conchd_" + seedTag + "_linux_amd64\n"
			arm64 := strings.ToUpper(armExe) + "  conchd_" + seedTag + "_linux_arm64\n"
			legacyDesktop := digest([]byte("old deb")) + "  conch-desktop_0.1.0~alpha.27_amd64.deb\n"
			checksums := []byte(legacyDesktop)
			if tc.mode != "seed-missing-amd64" {
				checksums = append(checksums, amd64...)
			}
			if tc.mode != "seed-missing-arm64" {
				checksums = append(checksums, arm64...)
			}
			switch tc.mode {
			case "seed-duplicate-amd64":
				checksums = append(checksums, amd64...)
			case "seed-duplicate-arm64":
				checksums = append(checksums, arm64...)
			}
			put(t, filepath.Join(seed, checksumsFile), checksums, 0o644)
			assets := []map[string]string{{"name": checksumsFile}}
			if tc.mode == "seed-has-base" {
				assets = append(assets, map[string]string{"name": baseFile})
			}
			tag := seedTag
			if tc.mode == "seed-mismatched-tag" {
				tag = previousTag
			}
			putJSON(t, filepath.Join(seed, "release.json"), map[string]any{"tagName": tag, "assets": assets})
			manifest, link := digest(checksums), ""
			if tc.mode == "seed-wrong-manifest" {
				manifest = digest([]byte("different manifest"))
			}
			if tc.mode == "seed-wrong-executable" {
				exe = digest([]byte("different executable"))
			}
			if tc.mode == "seed-initial-prev" {
				link = digest([]byte("unexpected base"))
			}
			for i, instance := range []string{"alpha", "conch", "opctl"} {
				if i == 1 && tc.mode == "seed-later-empty-prev" {
					link = ""
				}
				if i == 1 && tc.mode == "seed-repeat" {
					instance = "alpha"
				}
				doc := f.record("baseline", link)
				doc.Tag, doc.CandidateSHA256 = seedTag, manifest
				doc.Baseline = &schema.ReleaseEvidenceBaselineV1{Instance: instance, ExecutableSHA256: exe, Time: "2026-12-02T01:00:00Z"}
				if i == 1 && tc.mode == "seed-valid" {
					doc.Baseline.ExecutableSHA256 = armExe
				}
				if i == 1 && tc.mode == "seed-mixed" {
					doc.Kind, doc.Baseline = "migration", nil
					doc.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: olderTag, Result: "pass"}
				}
				link = f.writeRecord(i+1, doc)
			}
			base := f.gitRun("rev-parse", "HEAD")
			f.save("reviewed alpha.27 baseline seeds")
			if tc.warning == "" {
				if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err != nil {
					t.Fatal(err)
				}
				out := f.check(t, "")
				want := "Production baseline for alpha: " + seedTag + " (" + evidenceRoot + "/" + seedTag + "/01-baseline.json, kind baseline)"
				if !strings.Contains(out, want) {
					t.Fatalf("missing seed baseline from output:\n%s", out)
				}
				if _, err := parseChecksums([]byte(legacyDesktop)); err == nil {
					t.Fatal("candidate parser accepted a legacy checksum manifest")
				}
			} else {
				out := f.check(t, "production instance alpha has no confirmed deployment baseline")
				if !strings.Contains(out, tc.warning) {
					t.Fatalf("missing %q from output:\n%s", tc.warning, out)
				}
			}
		})
	}
}
