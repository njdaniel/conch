package main

import (
	"fmt"
	"testing"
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
