package cellhost

// The one file of this package that touches SQL: the quarantine and size
// tests damage or grow a cell's database on disk, as an operator's mistake
// or a failed upgrade would, with nothing the store offers. The host itself
// has no SQL (TestNoSQLInPackage).

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// sqlFixtureFile is this file's name, the one TestNoSQLInPackage allows.
const sqlFixtureFile = "sqlfixture_test.go"

// execSQL runs stmts, in order, on the conch.db in dir, with no store open.
func execSQL(t *testing.T, dir string, stmts ...string) {
	t.Helper()
	// The store package registers the "sqlite" driver (modernc.org/sqlite).
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// schemaVersion reads the conch.db in dir's PRAGMA user_version.
func schemaVersion(t *testing.T, dir string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, "conch.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}
