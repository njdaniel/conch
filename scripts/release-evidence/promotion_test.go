package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestCandidateBaseRefusesOffMainTag(t *testing.T) {
	const mode = "valid"
	f := newFixture(t, mode)
	f.commit = f.offMainCommit(candidate)
	f.gitRun("tag", "-f", "-am", "candidate release", candidate, f.commit)
	// Keep the base and matrix bound to the tag so ancestry is the only defect.
	f.makeRelease(mode)
	f.makeMatrix()
	f.addRecords(mode)

	f.check(t, fmt.Sprintf("tag %s commit %s must be on main's first-parent history", candidate, f.commit))
}

func TestCandidateBaseRefusesMismatchedCertificate(t *testing.T) {
	f := newFixture(t, "valid")
	f.addRecords("valid")
	source := f.gitRun("rev-parse", olderTag)
	// The base and tag agree. Only the base's certificate names another commit.
	put(t, filepath.Join(f.root, "release", "attested-base-source"), []byte(source+"\n"), 0o644)

	f.check(t, fmt.Sprintf("tag %s commit %s does not match an attestation certificate source commit (found [%s])", candidate, f.commit, source))
}

func TestCandidateDeploymentRefusesUnpublishedExecutable(t *testing.T) {
	f := newFixture(t, "valid")
	link := f.addRecords("valid")
	d := f.candidateDeployment("opctl", link)
	d.Deployment.ExecutableSHA256 = digest([]byte("unpublished candidate conchd"))
	f.writeRecord(4, d)
	f.save("review candidate deployment with an unpublished executable")

	f.check(t, fmt.Sprintf("%q executable SHA-256 does not match a conchd for %s", evidenceRoot+"/"+candidate+"/04-deployment.json", candidate))
}

func TestMigrationRefusesOffMainRollbackTarget(t *testing.T) {
	const mode = "rollback-baseline"
	for _, result := range []string{"unrehearsed", "pass"} {
		t.Run(result, func(t *testing.T) {
			f := newFixture(t, mode)
			link := f.addRecords(mode)
			if result == "pass" {
				m := f.record("migration", link)
				m.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: olderTag, Result: result}
				f.writeRecord(4, m)
				f.save("review a successful rollback target rehearsal")
			}

			// Give the rollback target the candidate's migrations.lock so the lock
			// comparison alone would accept it without a rehearsal. Match the
			// certificate to isolate the ancestry check in both cases.
			commit := f.offMainCommit(candidate)
			f.gitRun("tag", "-f", olderTag, commit)
			put(t, filepath.Join(f.root, "prior", olderTag, "attested-source"), []byte(commit+"\n"), 0o644)

			f.check(t, fmt.Sprintf("migration baseline %s (production instance opctl): tag %s commit %s must be on main's first-parent history", olderTag, olderTag, commit))
		})
	}
}

func TestMigrationRefusesRollbackTargetWithMismatchedCertificate(t *testing.T) {
	const mode = "rollback-baseline"
	f := newFixture(t, mode)
	f.addRecords(mode)
	source := f.gitRun("rev-parse", olderTag)
	// The rollback tag has no reviewed directory. Move it to a first-parent
	// commit with a matching lock while keeping the original checksum certificate.
	f.gitRun("tag", "-f", olderTag, f.commit)

	f.check(t, fmt.Sprintf("migration baseline %s (production instance opctl): tag %s commit %s does not match an attestation certificate source commit (found [%s])", olderTag, olderTag, f.commit, source))
}

func TestMigrationRefusesUnverifiedRollbackTarget(t *testing.T) {
	const mode = "rollback-baseline"
	for _, name := range []string{"invalid checksums attestation", "missing certificate source", "defective directory"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, mode)
			link := f.addRecords(mode)
			m := f.record("migration", link)
			m.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: olderTag, Result: "pass"}
			f.writeRecord(4, m)
			f.save("review a successful rollback target rehearsal")
			f.check(t, "")

			commit := f.gitRun("rev-parse", olderTag)
			want := "migration baseline " + olderTag + " (production instance opctl): "
			if name == "invalid checksums attestation" {
				t.Setenv("FIXTURE_MODE", "rollback-invalid-attestation")
				want += "verify checksums for commit " + commit + ": attestation for checksums.txt"
			} else {
				if err := os.Remove(filepath.Join(f.root, "prior", olderTag, "attested-source")); err != nil {
					t.Fatal(err)
				}
				want += fmt.Sprintf("tag %s commit %s does not match an attestation certificate source commit (found [])", olderTag, commit)
			}
			if name == "defective directory" {
				// An unanchored matrix makes the directory defective without
				// invalidating any production instance's rollback observation.
				put(t, filepath.Join(f.root, "prior", olderTag, "attested-base-source"), []byte(commit+"\n"), 0o644)
				r := f.record("matrix", digest([]byte("wrong base")))
				r.Tag, r.CandidateSHA256 = olderTag, f.prior[olderTag].manifest
				r.Matrix = &schema.ReleaseEvidenceMatrixV1{RunID: 34}
				f.writeRecord(1, r)
				f.save("review an unanchored rollback target matrix")
			}

			out := f.check(t, want)
			if name == "defective directory" && !strings.Contains(out, "ignoring defective evidence directory for "+olderTag) {
				t.Fatalf("missing rollback target defect:\n%s", out)
			}
		})
	}
}

func TestPublishedRootRefusesBaseWithDifferentManifestDigest(t *testing.T) {
	f := newFixture(t, "valid")
	d := f.record("matrix", "")
	d.Matrix = &schema.ReleaseEvidenceMatrixV1{RunID: 34}
	f.base.CandidateSHA256 = digest([]byte("different manifest"))
	release := filepath.Join(f.root, "release")
	d.Prev = putJSON(t, filepath.Join(release, baseFile), f.base)
	put(t, filepath.Join(release, "attested-base"), []byte(d.Prev+"\n"), 0o644)
	base := f.gitRun("rev-parse", "HEAD")
	f.writeRecord(1, d)
	f.save("append a record linked to a base for a different manifest")

	want := "wrong candidate digest for the attested base"
	if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("hygiene got %v, want %q", err, want)
	}
}

func TestPublishedRootRefusesConflictingBaseDigests(t *testing.T) {
	f := newFixture(t, "valid")
	stub := filepath.Join(f.root, "bin", "attest-conflicting-base")
	// Prepend the conflicting attestation so the last digest still matches
	// the published base and the record's link.
	put(t, stub, []byte(`#!/usr/bin/env bash
set -euo pipefail
if [[ $1 = attestation && $2 = verify && ${3##*/} = checksums.txt ]]; then
    "$FIXTURE_DIR/bin/gh" "$@" | jq --arg hash "$CONFLICTING_BASE_DIGEST" '
        [(.[0] | (.verificationResult.statement.subject[] | select(.name == "release-evidence.json") | .digest.sha256) = $hash)] + .'
else
    exec "$FIXTURE_DIR/bin/gh" "$@"
fi
`), 0o700)
	t.Setenv("GH", stub)
	t.Setenv("CONFLICTING_BASE_DIGEST", digest([]byte("conflicting attested base")))
	base := f.gitRun("rev-parse", "HEAD")
	d := f.record("matrix", f.baseHash)
	d.Matrix = &schema.ReleaseEvidenceMatrixV1{RunID: 34}
	f.writeRecord(1, d)
	f.save("append a record to a release with conflicting attestations")

	want := "invalid or conflicting " + baseFile + " digest"
	if err := checkPR(t.Context(), f.git.dir, base, "HEAD"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("hygiene got %v, want %q", err, want)
	}
}
