//go:build unix

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestOpenInput: the open after Lstat neither follows a symlink nor blocks on
// a FIFO with no writer, so a file swapped between the two fails at once.
func TestOpenInput(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.WriteFile(real, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, err := openInput(fifo)
		if err == nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("opening a FIFO blocked")
	}
	if f, err := openInput(link); err == nil {
		_ = f.Close()
		t.Error("openInput followed a symlink")
	}
	f, err := openInput(real)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
}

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
