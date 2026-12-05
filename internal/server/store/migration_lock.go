package store

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// migrations.lock (RelEng P1.4, issue #2370, ADR-019 Decision 7) records each
// migration's number, its name and the tag of the first published release
// that ships it. Each line has this format.
//
//	<number> <name> <first-published-tag-or-unreleased>
//
// The lock is written from the code by `go generate ./internal/server/store`
// (cmd/migrationlock) and checked by TestMigrationLockCurrent, which `make
// check` runs. A new migration appends a line ending in "unreleased", so two
// branches that each append one conflict on the same line in git instead of
// both taking number 62. scripts/release-prep.sh replaces "unreleased" with
// the upcoming tag. If that release never publishes, restamp its migrations
// by hand with the new tag in the next release PR. Generation keeps the edits.

// migrationLockFile is the lock's name, in this package's directory.
const migrationLockFile = "migrations.lock"

// unreleasedTag marks a migration awaiting its release stamp.
const unreleasedTag = "unreleased"

var (
	migrationNamePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*$`)
	releaseTagPattern    = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
)

// lockLine is one parsed line of migrations.lock.
type lockLine struct {
	number int
	name   string
	tag    string
}

// checkMigrationNames reports names that are malformed or used twice.
func checkMigrationNames(names []string) error {
	seen := map[string]int{}
	var problems []string
	for i, n := range names {
		if !migrationNamePattern.MatchString(n) {
			problems = append(problems, fmt.Sprintf("migration %d has the name %q, which is not lower snake case", i+1, n))
		}
		if first, dup := seen[n]; dup {
			problems = append(problems, fmt.Sprintf("migrations %d and %d are both named %q", first, i+1, n))
			continue
		}
		seen[n] = i + 1
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// parseMigrationLock reads the lock's lines. It accepts only the canonical
// form (single spaces, a final newline, no blank or extra lines), so a hand
// edit that renders differently is caught by the comparison in
// CheckMigrationLock, not silently normalised.
func parseMigrationLock(text string) ([]lockLine, error) {
	if text == "" {
		return nil, nil
	}
	if !strings.HasSuffix(text, "\n") {
		return nil, errors.New("the lock does not end in a newline")
	}
	var out []lockLine
	for i, raw := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		f := strings.Split(raw, " ")
		if len(f) != 3 {
			return nil, fmt.Errorf("line %d: %q is not \"<number> <name> <first-published-tag-or-unreleased>\"", i+1, raw)
		}
		n, err := strconv.Atoi(f[0])
		if err != nil || n != i+1 {
			return nil, fmt.Errorf("line %d: the number is %q, want %d (numbers are contiguous from 1)", i+1, f[0], i+1)
		}
		if f[2] != unreleasedTag && !releaseTagPattern.MatchString(f[2]) {
			return nil, fmt.Errorf("line %d: %q is neither a release tag nor %q", i+1, f[2], unreleasedTag)
		}
		out = append(out, lockLine{n, f[1], f[2]})
	}
	return out, nil
}

// RenderMigrationLock returns the lock for names, in order. Each existing
// line whose name matches keeps its tag; a migration with no line yet gets
// "unreleased". An existing line whose name differs, or a line past the last
// migration, is an error: a released migration was renamed, reordered or
// removed, which the generator never papers over.
func RenderMigrationLock(existing string, names []string) (string, error) {
	if err := checkMigrationNames(names); err != nil {
		return "", err
	}
	old, err := parseMigrationLock(existing)
	if err != nil {
		return "", err
	}
	if len(old) > len(names) {
		return "", fmt.Errorf("the lock has %d lines but the code declares %d migrations: migration %d (%s) was removed", len(old), len(names), len(names)+1, old[len(names)].name)
	}
	var b strings.Builder
	for i, n := range names {
		tag := unreleasedTag
		if i < len(old) {
			if old[i].name != n {
				return "", fmt.Errorf("migration %d is %q in the lock and %q in the code: a migration was renamed or reordered", i+1, old[i].name, n)
			}
			tag = old[i].tag
		}
		fmt.Fprintf(&b, "%d %s %s\n", i+1, n, tag)
	}
	return b.String(), nil
}

// CheckMigrationLock returns nil when lock is exactly what the generator
// would write for names, and otherwise says what is wrong and how to fix it.
func CheckMigrationLock(lock string, names []string) error {
	if err := checkMigrationNames(names); err != nil {
		return err
	}
	lines, err := parseMigrationLock(lock)
	if err != nil {
		return fmt.Errorf("%s is malformed (edited by hand?): %w", migrationLockFile, err)
	}
	for i := 0; i < len(lines) && i < len(names); i++ {
		if lines[i].name != names[i] {
			return fmt.Errorf("%s is out of order: migration %d is %q in the lock and %q in the code (a migration was renamed or reordered; released migrations never are)", migrationLockFile, i+1, lines[i].name, names[i])
		}
	}
	if len(lines) < len(names) {
		return fmt.Errorf("%s is stale: it has %d lines and the code declares %d migrations; run `go generate ./internal/server/store` and commit the result", migrationLockFile, len(lines), len(names))
	}
	if len(lines) > len(names) {
		return fmt.Errorf("%s has %d lines but the code declares %d migrations (a migration was removed)", migrationLockFile, len(lines), len(names))
	}
	released := true
	for _, l := range lines {
		if l.tag == unreleasedTag {
			released = false
		} else if !released {
			return fmt.Errorf("%s line %d (%s) names the release %s after an unreleased migration: releases ship migrations in order", migrationLockFile, l.number, l.name, l.tag)
		}
	}
	return nil
}
