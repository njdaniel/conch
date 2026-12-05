package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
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
	d := f.record("deployment", f.prior[olderTag].hash)
	d.Tag = olderTag
	d.CandidateSHA256 = f.prior[olderTag].manifest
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
		d.CandidateSHA256 = f.prior[previousTag].manifest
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
			sequence := 1
			if change == "broken chain" {
				matrix := d
				matrix.Kind, matrix.Deployment = "matrix", nil
				matrix.Matrix = &schema.ReleaseEvidenceMatrixV1{RunID: 12}
				d.Prev = f.writeRecord(sequence, matrix)
				sequence++
			}
			if change != "duplicate field" {
				f.writeRecord(sequence, d)
				f.save("reviewed evidence affecting only opctl")
			}
			file := filepath.Join(evidenceRoot, olderTag, fmt.Sprintf("%02d-deployment.json", sequence))
			switch change {
			case "broken chain":
				d.Prev = digest([]byte("wrong prev"))
				f.writeRecord(sequence+1, d)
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
	for _, shape := range []string{"array", "oversize", "misspelled instance", "mis-cased instance", "unparsable", "invalid matrix"} {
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
			case "invalid matrix":
				data = []byte(`{"kind":"matrix","matrix":{"run_id":0}}`)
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

func TestDefectiveDirectoryInstanceNames(t *testing.T) {
	for _, tc := range []struct{ kind, instance, firstUnknown string }{
		{"deployment", "opctl", "opctl"},
		{"deployment", "OPCTL", "alpha"},
		{"baseline", "opctl", "opctl"},
		{"baseline", "opctl-", "alpha"},
	} {
		t.Run(tc.kind+"/"+tc.instance, func(t *testing.T) {
			f := newFixture(t, "valid")
			link := f.addRecords("valid")
			file := filepath.Join(f.git.dir, evidenceRoot, olderTag, "01-"+tc.kind+".json")
			put(t, file, fmt.Appendf(nil, `{"%s":{"instance":%q}}`, tc.kind, tc.instance), 0o644)
			f.save("review rejected evidence with an instance name")
			f.check(t, "production instance "+tc.firstUnknown+" has no confirmed deployment baseline")

			for i, instance := range []string{"alpha", "conch", "opctl"} {
				link = f.writeRecord(4+i, f.candidateDeployment(instance, link))
			}
			f.save("reconfirm the production instances")
			f.check(t, "")
		})
	}
}

func TestPriorDeploymentExecutableDigest(t *testing.T) {
	for _, tc := range []struct{ name, executable, want string }{
		{"published executable", digest([]byte("conchd " + olderTag)), ""},
		{"different executable", digest([]byte("unpublished conchd")), "production instance opctl has no confirmed deployment baseline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "valid")
			f.addRecords("valid")
			d := f.olderDeployment()
			d.Deployment.ExecutableSHA256 = tc.executable
			f.writeRecord(1, d)
			f.save("review prior deployment")
			out := f.check(t, tc.want)
			if tc.want == "" {
				if !strings.Contains(out, "Production baseline for opctl: "+olderTag) {
					t.Fatalf("missing reviewed deployment:\n%s", out)
				}
			} else if !strings.Contains(out, "ignoring defective evidence directory for "+olderTag) ||
				!strings.Contains(out, "executable SHA-256 does not match") {
				t.Fatalf("missing prior executable refusal:\n%s", out)
			}
		})
	}
}

func TestEvidenceEraHygieneRefusesUnpublishedExecutable(t *testing.T) {
	for _, tc := range []struct {
		name      string
		badRecord int
	}{
		{"first record", 1},
		{"second record", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "valid")
			f.addRecords("valid")
			base := f.gitRun("rev-parse", "HEAD")
			link := f.prior[olderTag].hash
			for sequence := 1; sequence <= 2; sequence++ {
				d := f.olderDeployment()
				d.Prev = link
				if sequence == tc.badRecord {
					d.Deployment.ExecutableSHA256 = digest([]byte("unpublished prior conchd"))
				}
				link = f.writeRecord(sequence, d)
			}
			f.save("append two deployments, one with an unpublished executable")

			file := fmt.Sprintf("%s/%s/%02d-deployment.json", evidenceRoot, olderTag, tc.badRecord)
			want := fmt.Sprintf("%q executable SHA-256 does not match a conchd for %s", file, olderTag)
			if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("hygiene got %v, want %q", err, want)
			}
		})
	}
}

func TestPriorDirectoryAttestation(t *testing.T) {
	for _, tc := range []struct{ mode, warning string }{
		{"prior-unanchored", "broken chain link or wrong candidate digest for the attested base"},
		{"prior-missing-base", "release-evidence.json"},
		{"prior-wrong-base-bytes", "release-evidence.json SHA-256 does not match"},
		{"prior-wrong-ref", "attestation for release-evidence.json"},
		{"prior-wrong-workflow", "attestation for release-evidence.json"},
		{"prior-wrong-base-commit", "attested base commit does not match tag"},
		{"prior-wrong-base-source", "does not match an attestation certificate source commit"},
		{"prior-off-main", "must be on main's first-parent history"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t, tc.mode)
			f.addRecords(tc.mode)
			warning := tc.warning
			if tc.mode == "prior-off-main" {
				commit := f.offMainCommit(olderTag)
				f.gitRun("tag", "-f", olderTag, commit)
				// Keep the attested base and tag in agreement, isolating the ancestry check.
				f.prior[olderTag] = f.makePriorRelease(olderTag)
				warning = fmt.Sprintf("tag %s commit %s %s", olderTag, commit, warning)
			}
			d := f.olderDeployment()
			base := filepath.Join(f.root, "prior", olderTag, baseFile)
			switch tc.mode {
			case "prior-unanchored":
				d.Prev = digest([]byte("a different base"))
			case "prior-missing-base":
				if err := os.Remove(base); err != nil {
					t.Fatal(err)
				}
			case "prior-wrong-base-bytes":
				put(t, base, []byte("replacement base\n"), 0o644)
			case "prior-wrong-base-commit":
				f.gitRun("tag", "-f", olderTag, candidate)
			case "prior-wrong-base-source":
				put(t, filepath.Join(f.root, "prior", olderTag, "attested-base-source"), []byte(f.commit+"\n"), 0o644)
			}
			f.writeRecord(1, d)
			f.save("review prior deployment")
			out := f.check(t, "production instance opctl has no confirmed deployment baseline")
			if !strings.Contains(out, "ignoring defective evidence directory for "+olderTag) || !strings.Contains(out, warning) {
				t.Fatalf("missing prior directory refusal %q:\n%s", warning, out)
			}
		})
	}
}

func TestPriorDirectoryRefusesOffMainTag(t *testing.T) {
	f := newFixture(t, "valid")
	f.gitRun("switch", "-q", "--detach", candidate)
	f.gitRun("commit", "-qm", "off-main prior release", "--allow-empty")
	commit := f.gitRun("rev-parse", "HEAD")
	f.gitRun("tag", "-f", olderTag, commit)
	f.prior[olderTag] = f.makePriorRelease(olderTag)
	f.gitRun("switch", "-q", "main")
	f.addRecords("valid")
	f.writeRecord(1, f.olderDeployment())
	f.save("review deployment of an off-main prior release")

	out := f.check(t, "production instance opctl has no confirmed deployment baseline")
	want := fmt.Sprintf("tag %s commit %s must be on main", olderTag, commit)
	if !strings.Contains(out, "ignoring defective evidence directory for "+olderTag) || !strings.Contains(out, want) {
		t.Fatalf("missing prior tag refusal %q:\n%s", want, out)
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
	checksums := []byte("legacy manifest")
	put(t, filepath.Join(f.root, "seed", checksumsFile), checksums, 0o644)
	d.CandidateSHA256 = digest(checksums)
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
		{"seed-off-main", "must be on main's first-parent history"},
		{"seed-off-first-parent", "must be on main's first-parent history"},
		{"seed-wrong-source-commit", "does not match an attestation certificate source commit"},
		{"seed-edited-assets", ""},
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
		{"seed-has-base", "release has attested release-evidence.json"},
		{"seed-initial-prev", "must start the baseline chain without prev"},
		{"seed-later-empty-prev", "shares a prev SHA-256"},
		{"seed-mixed", "mixes baseline records"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t, tc.mode)
			commit := f.gitRun("rev-parse", olderTag)
			attestedCommit := commit
			warning := tc.warning
			switch tc.mode {
			case "seed-off-main":
				commit = f.offMainCommit(candidate)
				attestedCommit = commit
				warning = fmt.Sprintf("tag %s commit %s %s", seedTag, commit, warning)
			case "seed-off-first-parent":
				f.gitRun("switch", "-qc", "seed-topic")
				f.gitRun("commit", "-qm", "intermediate seed commit", "--allow-empty")
				commit = f.gitRun("rev-parse", "HEAD")
				attestedCommit = commit
				f.gitRun("commit", "-qm", "topic tip", "--allow-empty")
				f.gitRun("switch", "-q", "main")
				f.gitRun("merge", "-q", "--no-ff", "--no-edit", "seed-topic")
				warning = fmt.Sprintf("tag %s commit %s %s", seedTag, commit, warning)
			case "seed-wrong-source-commit":
				commit = f.commit
				warning = fmt.Sprintf("tag %s commit %s %s (found [%s])", seedTag, commit, warning, attestedCommit)
			}
			f.gitRun("tag", seedTag, commit)
			candidateLink := f.addRecords(tc.mode)
			f.check(t, "production instance alpha has no confirmed deployment baseline")

			seed := filepath.Join(f.root, "seed")
			put(t, filepath.Join(seed, "attested-source"), []byte(attestedCommit+"\n"), 0o644)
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
			if tc.mode == "seed-edited-assets" {
				assets = append(assets, map[string]string{"name": baseFile})
				put(t, filepath.Join(seed, baseFile), []byte("asset added after publication\n"), 0o644)
			}
			if tc.mode == "seed-has-base" {
				put(t, filepath.Join(seed, "attested-base"), []byte(digest([]byte("removed base"))+"\n"), 0o644)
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
			if warning == "" {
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
				if tc.mode == "seed-valid" {
					t.Run("reconfirm after failed upgrade", func(t *testing.T) {
						f.t = t
						d := f.candidateDeployment("alpha", candidateLink)
						d.Deployment.FromTag, d.Deployment.Result = seedTag, "failed"
						f.writeRecord(4, d)
						f.save("record failed production upgrade")
						f.check(t, "production instance alpha has no confirmed deployment baseline")

						doc := f.record("baseline", link)
						doc.Tag, doc.CandidateSHA256 = seedTag, manifest
						doc.Baseline = &schema.ReleaseEvidenceBaselineV1{Instance: "alpha", ExecutableSHA256: exe, Time: "2026-12-04T01:00:00Z"}
						base := f.gitRun("rev-parse", "HEAD")
						doc.Prev = f.writeRecord(4, doc)
						f.save("reconfirm alpha on the seeded tag")
						if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err != nil {
							t.Fatal(err)
						}
						out := f.check(t, "")
						want := "Production baseline for alpha: " + seedTag + " (" + evidenceRoot + "/" + seedTag + "/04-baseline.json, kind baseline)"
						if !strings.Contains(out, want) {
							t.Fatalf("missing reconfirmed baseline:\n%s", out)
						}

						doc.Baseline.ExecutableSHA256 = digest([]byte("different executable"))
						f.writeRecord(5, doc)
						f.save("append seed with unverified executable")
						out = f.check(t, "production instance alpha has no confirmed deployment baseline")
						if !strings.Contains(out, "executable SHA-256 does not match") {
							t.Fatalf("missing reconfirmation digest refusal:\n%s", out)
						}
					})
				}
			} else {
				if tc.mode == "seed-off-first-parent" {
					if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), warning) {
						t.Fatalf("hygiene got %v, want %q", err, warning)
					}
				}
				out := f.check(t, "production instance alpha has no confirmed deployment baseline")
				if !strings.Contains(out, warning) {
					t.Fatalf("missing %q from output:\n%s", warning, out)
				}
			}
		})
	}
}

func TestSeedHygieneExecutableDigest(t *testing.T) {
	for _, tc := range []struct {
		name      string
		badRecord int
	}{
		{"matching executable digests", 0},
		{"wrong reconfirmation digest", 2},
		{"wrong earlier digest", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, "seed-valid")
			manifest, exe := f.makeSeedRelease()
			f.addRecords("seed-valid")
			link := ""
			for i := 1; i <= 2; i++ {
				d := f.seedBaseline("opctl", link, manifest, exe)
				if i == tc.badRecord {
					d.Baseline.ExecutableSHA256 = digest([]byte("unpublished seed conchd"))
				}
				link = f.writeRecord(i, d)
				f.save(fmt.Sprintf("review seed record %d", i))
			}

			// CI's checkout has the merge commit and its first parent. The
			// seed tag predates both, so neither can prove seed ancestry.
			shallow := filepath.Join(f.root, "shallow")
			f.gitRun("clone", "--quiet", "--depth=2", "--no-tags", "file://"+f.git.dir, shallow)
			err := checkPR(t.Context(), shallow, "HEAD^1", "HEAD")
			if tc.badRecord == 0 {
				if err != nil {
					t.Fatal(err)
				}
			} else {
				want := fmt.Sprintf(`%02d-baseline.json" executable SHA-256 does not match`, tc.badRecord)
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("hygiene got %v, want %q", err, want)
				}
			}
		})
	}
}

func TestBaselineContradictsKnownDeployment(t *testing.T) {
	for _, tc := range []struct{ name, initial, want string }{
		{"different known tag", "valid", "production instance opctl has no confirmed deployment baseline"},
		{"same known tag", "seed-valid", ""},
		{"unknown tag", "unknown-baseline", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, tc.initial)
			manifest, exe := f.makeSeedRelease()
			candidateLink := f.addRecords(tc.initial)
			link, sequence := "", 1
			if tc.initial == "seed-valid" {
				for _, instance := range []string{"alpha", "conch", "opctl"} {
					link = f.writeRecord(sequence, f.seedBaseline(instance, link, manifest, exe))
					sequence++
				}
				f.save("establish production baselines")
			}
			d := f.seedBaseline("opctl", link, manifest, exe)
			d.Baseline.Time = "2026-12-04T01:00:00Z"
			f.writeRecord(sequence, d)
			f.save("review a production baseline for opctl")
			out := f.check(t, tc.want)
			if tc.want == "" {
				want := fmt.Sprintf("Production baseline for opctl: %s (%s/%s/%02d-baseline.json", seedTag, evidenceRoot, seedTag, sequence)
				if !strings.Contains(out, want) {
					t.Fatalf("missing confirmed baseline %q:\n%s", want, out)
				}
			} else {
				if strings.Contains(out, "ignoring defective evidence directory") {
					t.Fatalf("baseline contradiction quarantined a directory:\n%s", out)
				}
				f.writeRecord(4, f.candidateDeployment("opctl", candidateLink))
				f.save("reconfirm the production deployment")
				f.check(t, "")
			}
		})
	}
}

func TestBaselineContradictionRequiresDeployment(t *testing.T) {
	for _, recovery := range []string{"deployment", "rollback"} {
		t.Run(recovery, func(t *testing.T) {
			f := newFixture(t, "valid")
			manifest, exe := f.makeSeedRelease()
			candidateLink := f.addRecords("valid")

			first := f.seedBaseline("opctl", "", manifest, exe)
			link := f.writeRecord(1, first)
			f.save("review a baseline that contradicts the known deployment")
			const unknown = "production instance opctl has no confirmed deployment baseline"
			f.check(t, unknown)

			repeated := f.seedBaseline("opctl", link, manifest, exe)
			link = f.writeRecord(2, repeated)
			f.save("repeat the same baseline")
			f.check(t, unknown)

			failed := f.candidateDeployment("opctl", candidateLink)
			failed.Deployment.Result = "failed"
			candidateLink = f.writeRecord(4, failed)
			f.save("review a failed deployment attempt")
			link = f.writeRecord(3, f.seedBaseline("opctl", link, manifest, exe))
			f.save("repeat the baseline after a failed deployment")
			f.check(t, unknown)

			retry := f.candidateDeployment("opctl", candidateLink)
			retry.Deployment.FromTag = candidate
			candidateLink = f.writeRecord(5, retry)
			f.save("review a candidate-to-candidate retry")
			f.check(t, unknown)
			link = f.writeRecord(4, f.seedBaseline("opctl", link, manifest, exe))
			f.save("repeat the baseline after the retry")
			f.check(t, unknown)

			d := f.candidateDeployment("opctl", candidateLink)
			d.Deployment.FromTag = seedTag
			if recovery == "rollback" {
				d.Deployment.FromTag, d.Deployment.ToTag = candidate, seedTag
				d.Deployment.Result = "rolled_back"
				d.Deployment.ExecutableSHA256 = exe
			}
			f.writeRecord(6, d)
			link = f.writeRecord(5, f.seedBaseline("opctl", link, manifest, exe))
			f.save("review the confirmed " + recovery + " alongside its matching baseline")
			out := f.check(t, "")
			want := "Production baseline for opctl: " + seedTag + " (" + evidenceRoot + "/" + candidate + "/06-deployment.json, kind deployment)"
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q:\n%s", want, out)
			}

			f.writeRecord(6, f.seedBaseline("opctl", link, manifest, exe))
			f.save("reconfirm the baseline after the " + recovery)
			out = f.check(t, "")
			want = "Production baseline for opctl: " + seedTag + " (" + evidenceRoot + "/" + seedTag + "/06-baseline.json, kind baseline)"
			if !strings.Contains(out, want) {
				t.Fatalf("missing %q:\n%s", want, out)
			}
		})
	}
}

func TestBaselineContradictionSurvivesAmbiguousCommit(t *testing.T) {
	f := newFixture(t, "valid")
	manifest, exe := f.makeSeedRelease()
	candidateLink := f.addRecords("valid")
	link := f.writeRecord(1, f.seedBaseline("opctl", "", manifest, exe))
	d := f.candidateDeployment("opctl", candidateLink)
	d.Deployment.Result = "failed"
	f.writeRecord(4, d)
	f.save("review a contradictory baseline and a failed deployment together")

	const unknown = "production instance opctl has no confirmed deployment baseline"
	f.check(t, unknown)
	f.writeRecord(2, f.seedBaseline("opctl", link, manifest, exe))
	f.save("repeat the baseline after the ambiguous commit")
	f.check(t, unknown)
}

func TestBaselineContradictionSurvivesRetirementAndReaddition(t *testing.T) {
	f := newFixture(t, "valid")
	manifest, exe := f.makeSeedRelease()
	f.addRecords("valid")
	link := f.writeRecord(1, f.seedBaseline("opctl", "", manifest, exe))
	f.save("review a baseline that contradicts the known deployment")

	const unknown = "production instance opctl has no confirmed deployment baseline; record a confirmed deployment or rollback"
	f.check(t, unknown)

	const stamp = "2026-12-05T01:00:00Z"
	f.writeInstance(4, "opctl", "retire", stamp)
	f.save("retire the instance with a contradicted baseline")
	f.check(t, "")

	f.writeInstance(5, "opctl", "add", stamp)
	f.save("re-add the same instance")
	f.writeRecord(2, f.seedBaseline("opctl", link, manifest, exe))
	f.save("repeat the baseline after re-adding the instance")
	f.check(t, unknown)
}

func (f fixture) makeSeedRelease() (manifest, executable string) {
	f.t.Helper()
	commit := f.gitRun("rev-parse", olderTag)
	f.gitRun("tag", seedTag, commit)
	exe := digest([]byte("seed amd64 executable"))
	armExe := digest([]byte("seed arm64 executable"))
	checksums := fmt.Appendf(nil, "%s  conchd_%s_linux_amd64\n%s  conchd_%s_linux_arm64\n", exe, seedTag, armExe, seedTag)
	seed := filepath.Join(f.root, "seed")
	// Keep the existing fixture's verification and add the seed's certificate source commit.
	put(f.t, filepath.Join(seed, "attested-source"), []byte(commit+"\n"), 0o644)
	put(f.t, filepath.Join(seed, checksumsFile), checksums, 0o644)
	putJSON(f.t, filepath.Join(seed, "release.json"), map[string]string{"tagName": seedTag})
	return digest(checksums), exe
}

func (f fixture) seedBaseline(instance, link, manifest, executable string) schema.ReleaseEvidenceV1 {
	d := f.record("baseline", link)
	d.Tag, d.CandidateSHA256 = seedTag, manifest
	d.Baseline = &schema.ReleaseEvidenceBaselineV1{Instance: instance, ExecutableSHA256: executable, Time: "2026-12-02T01:00:00Z"}
	return d
}
