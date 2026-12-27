package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMigrationLockCurrent is the check `make check` makes: migrations.lock is
// exactly what `go generate ./internal/server/store` writes from the code
// (issue #2370). A stale, hand-edited or reordered lock fails it.
func TestMigrationLockCurrent(t *testing.T) {
	b, err := os.ReadFile(migrationLockFile)
	if err != nil {
		t.Fatalf("read %s: %v (run go generate ./internal/server/store)", migrationLockFile, err)
	}
	if err := CheckMigrationLock(string(b), MigrationNames()); err != nil {
		t.Fatal(err)
	}
	// What the generator writes is what is checked in.
	want, err := RenderMigrationLock(string(b), MigrationNames())
	if err != nil {
		t.Fatal(err)
	}
	if want != string(b) {
		t.Fatalf("%s differs from what go generate writes", migrationLockFile)
	}
}

func TestMigrationNamesValid(t *testing.T) {
	if err := checkMigrationNames(MigrationNames()); err != nil {
		t.Fatal(err)
	}
	// Every step belongs to a migration, and the views agree with the list.
	if len(migrations) != len(namedMigrations) {
		t.Fatalf("%d statement lists for %d migrations", len(migrations), len(namedMigrations))
	}
	for k := range migrationSteps {
		if k < 1 || k > len(namedMigrations) {
			t.Errorf("step %d has no migration", k)
		}
	}
}

func TestCheckMigrationNames(t *testing.T) {
	tests := []struct {
		name  string
		names []string
		want  string // substring of the error; empty means none
	}{
		{"ok", []string{"a", "b_c", "d2"}, ""},
		{"duplicate", []string{"a", "b", "a"}, "migrations 1 and 3 are both named"},
		{"upper case", []string{"Bad"}, "not lower snake case"},
		{"space", []string{"a b"}, "not lower snake case"},
		{"double underscore", []string{"a__b"}, "not lower snake case"},
		{"empty", []string{""}, "not lower snake case"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			expectErr(t, checkMigrationNames(tc.names), tc.want)
		})
	}
}

func expectErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Fatalf("unexpected error: %v", err)
	case want != "" && err == nil:
		t.Fatalf("no error, want one containing %q", want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Fatalf("error %q does not contain %q", err, want)
	}
}

func TestCheckMigrationLock(t *testing.T) {
	names := []string{"alpha", "beta", "gamma"}
	tests := []struct {
		name string
		lock string
		want string
	}{
		{"current", "1 alpha v0.1.0-alpha.1\n2 beta v0.1.0-alpha.2\n3 gamma unreleased\n", ""},
		{"all unreleased", "1 alpha unreleased\n2 beta unreleased\n3 gamma unreleased\n", ""},
		{"stale", "1 alpha v0.1.0\n2 beta unreleased\n", "is stale"},
		{"empty", "", "is stale"},
		{"too many", "1 alpha v0.1.0\n2 beta v0.1.0\n3 gamma v0.1.0\n4 delta unreleased\n", "has 4 lines"},
		{"reordered", "1 alpha v0.1.0\n2 gamma v0.1.0\n3 beta unreleased\n", "out of order"},
		{"renamed", "1 alpha v0.1.0\n2 beta v0.1.0\n3 gamma2 unreleased\n", "out of order"},
		{"hand edited number", "1 alpha v0.1.0\n3 beta v0.1.0\n3 gamma unreleased\n", "numbers are contiguous"},
		{"hand edited spacing", "1 alpha  v0.1.0\n2 beta v0.1.0\n3 gamma unreleased\n", "is not"},
		{"hand edited tag", "1 alpha v0.1.0\n2 beta soon\n3 gamma unreleased\n", "neither a release tag"},
		{"no final newline", "1 alpha v0.1.0\n2 beta v0.1.0\n3 gamma unreleased", "does not end in a newline"},
		{"blank line", "1 alpha v0.1.0\n\n2 beta v0.1.0\n3 gamma unreleased\n", "is not"},
		{"release after unreleased", "1 alpha unreleased\n2 beta v0.1.0\n3 gamma unreleased\n", "after an unreleased migration"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			expectErr(t, CheckMigrationLock(tc.lock, names), tc.want)
		})
	}
	t.Run("duplicate name in the code", func(t *testing.T) {
		expectErr(t, CheckMigrationLock("1 a unreleased\n2 a unreleased\n", []string{"a", "a"}), "both named")
	})
}

func TestRenderMigrationLock(t *testing.T) {
	names := []string{"alpha", "beta", "gamma"}
	tests := []struct {
		name     string
		existing string
		want     string
		wantErr  string
	}{
		{"new file", "", "1 alpha unreleased\n2 beta unreleased\n3 gamma unreleased\n", ""},
		{"append keeps tags", "1 alpha v0.1.0\n2 beta v0.1.0\n", "1 alpha v0.1.0\n2 beta v0.1.0\n3 gamma unreleased\n", ""},
		{"idempotent", "1 alpha v0.1.0\n2 beta unreleased\n3 gamma unreleased\n", "1 alpha v0.1.0\n2 beta unreleased\n3 gamma unreleased\n", ""},
		{"renamed", "1 alpha v0.1.0\n2 bravo v0.1.0\n", "", "renamed or reordered"},
		{"removed", "1 alpha v0.1.0\n2 beta v0.1.0\n3 gamma v0.1.0\n4 delta v0.1.0\n", "", "was removed"},
		{"malformed", "1 alpha\n", "", "is not"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RenderMigrationLock(tc.existing, names)
			expectErr(t, err, tc.wantErr)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// TestUpgradeFromEveryVersion builds a database at each schema version from 0
// (empty) to the one before the newest, opens it with this build, and expects
// it at the newest version with every migration applied (issue #2370).
//
// Each version is a parallel subtest with a database of its own. The test runs
// every migration once per version, so it grows with the square of their
// number, and one CI shard has to hold it whole: one after the other the
// versions were a sixth of the package's time (issue #3460). No other test
// runs beside them, because the package's next test waits for the subtests.
func TestUpgradeFromEveryVersion(t *testing.T) {
	newest := len(namedMigrations)
	for pre := range newest {
		t.Run(fmt.Sprintf("from_%d", pre), func(t *testing.T) {
			t.Parallel()
			s, _ := migrateTo(t, pre, nil)
			defer func() {
				if err := s.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
			}()
			var version int
			if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != newest {
				t.Errorf("user_version = %d, %v; want %d", version, err, newest)
			}
		})
	}
}

// TestOpenRefusesNewerDatabase is the downgrade refusal: a database a newer
// binary migrated is not opened, and its version is left alone.
func TestOpenRefusesNewerDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "conch.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 99999"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, path)
	expectErr(t, err, "newer than this binary")
}
