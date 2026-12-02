// Command migrationlock writes, or with -check verifies, the store's
// migrations.lock: one "<number> <name> <first-tag-or-unreleased>" line per
// schema migration (issue #2370, ADR-019 Decision 7). It runs through
// `go generate ./internal/server/store`, which sets the working directory to
// the store package. Tags already in the lock are kept; a new migration gets
// "unreleased". It reads only the code's migration names and the lock.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"

	"github.com/njdaniel/conch/internal/server/store"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "migrationlock:", err)
		os.Exit(1)
	}
}

// lockFile is relative to the working directory, which go generate sets to
// the store package.
const lockFile = "migrations.lock"

func run() error {
	check := flag.Bool("check", false, "verify the lock instead of writing it")
	flag.Parse()

	existing, err := os.ReadFile(lockFile)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	names := store.MigrationNames()
	if *check {
		return store.CheckMigrationLock(string(existing), names)
	}
	out, err := store.RenderMigrationLock(string(existing), names)
	if err != nil {
		return err
	}
	if out == string(existing) {
		return nil
	}
	return os.WriteFile(lockFile, []byte(out), 0o600) //nolint:gosec // G703: a constant path in the working directory; nothing the lock holds names a path
}
