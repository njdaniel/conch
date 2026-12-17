//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// TestNonRegularInputs: a FIFO in place of an input is refused by Lstat
// before it is opened (opening one would block), in the bundle and as a key.
func TestNonRegularInputs(t *testing.T) {
	cases := []struct {
		name  string
		path  func(f *fixture) string
		asKey bool
		want  string
	}{
		{"FIFO as checksums.txt", func(f *fixture) string { return filepath.Join(f.bundle, releaseDir, checksumsFile) }, false, "wrong kind of file"},
		{"FIFO as BUNDLE", func(f *fixture) string { return filepath.Join(f.bundle, bundleFile) }, false, "wrong kind of file"},
		{"FIFO as a key file", func(f *fixture) string { return filepath.Join(f.keysDir, "fifo.key") }, true, "not a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, bundleSpec{})
			p := tc.path(f)
			_ = os.Remove(p)
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
			key := writeKeyFile(t, f.keysDir, keyA)
			if tc.asKey {
				key = p
			}
			ledgerBefore := tree(t, f.ledger)
			err := run([]string{"sign", "--ledger", f.ledger, "--key", key, "--out", f.out, f.bundle}, f.env(&bytes.Buffer{}, "", trustedOf(keyA)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			assertNothingSigned(t, f, ledgerBefore)
		})
	}
}
