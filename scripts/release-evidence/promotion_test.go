package main

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func TestMigrationRefusesOffMainRollbackTarget(t *testing.T) {
	const mode = "rollback-baseline"
	f := newFixture(t, mode)
	f.addRecords(mode)

	// Give the rollback target the candidate's migrations.lock so the lock
	// comparison alone would accept it without a rehearsal.
	f.gitRun("switch", "-q", "--detach", candidate)
	f.gitRun("commit", "-qm", "off-main rollback target", "--allow-empty")
	commit := f.gitRun("rev-parse", "HEAD")
	f.gitRun("tag", "-f", olderTag, commit)
	f.gitRun("switch", "-q", "main")

	f.check(t, fmt.Sprintf("migration baseline %s (production instance opctl): tag %s commit %s must be on main", olderTag, olderTag, commit))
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
