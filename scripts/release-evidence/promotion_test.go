package main

import (
	"fmt"
	"path/filepath"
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
