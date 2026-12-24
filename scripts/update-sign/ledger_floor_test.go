package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// TestLedgerFloor: a new release's tag must be newer than the newest the
// ledger has ever signed into the feed, including when the ledger's feed
// lists no release (its high-water tag file keeps the floor), and a feed
// with no floor is started only with --new-feed. Each is refused before any
// passphrase is asked, with nothing written.
func TestLedgerFloor(t *testing.T) {
	tagFile := func(f *fixture) string {
		return filepath.Join(f.ledger, "v1", "desktop", "alpha", "linux-x64.json.tag")
	}
	writeTag := func(f *fixture, content string) {
		if err := os.WriteFile(tagFile(f), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name    string
		setup   func(f *fixture)
		newFeed bool
		want    string
	}{
		{"no ledger entry, no --new-feed", func(f *fixture) {}, false, "pass --new-feed"},
		{"ledger feed with no release and no tag file, no --new-feed", func(f *fixture) {
			seedLedger(t, f.ledger, linux, nil, "2026-12-01T00:00:00Z", keyA)
		}, false, "pass --new-feed"},
		{"ledger feed with no release, high-water newer", func(f *fixture) {
			seedLedger(t, f.ledger, linux, nil, "2026-12-01T00:00:00Z", keyA)
			writeTag(f, "v0.1.0-alpha.34\n")
		}, true, "not newer than the newest the ledger has signed, v0.1.0-alpha.34"},
		{"ledger feed with no release, high-water equal", func(f *fixture) {
			seedLedger(t, f.ledger, linux, nil, "2026-12-01T00:00:00Z", keyA)
			writeTag(f, "v0.1.0-alpha.33\n")
		}, true, "not newer than the newest the ledger has signed, v0.1.0-alpha.33"},
		{"high-water above the feed's newest release", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(31, 32), "2026-12-01T00:00:00Z", keyA)
			writeTag(f, "v0.1.0-alpha.40\n")
		}, true, "v0.1.0-alpha.40"},
		{"malformed high-water tag", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			writeTag(f, "v0.1.0-beta.1\n")
		}, false, "high-water tag"},
		{"high-water tag without a newline", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			writeTag(f, "v0.1.0-alpha.32")
		}, false, "high-water tag"},
		{"high-water tag is a symlink", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			real := filepath.Join(f.root, "tag")
			if err := os.WriteFile(real, []byte("v0.1.0-alpha.32\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(tagFile(f)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, tagFile(f)); err != nil {
				t.Fatal(err)
			}
		}, false, "not a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
			f.newFeed = tc.newFeed
			tc.setup(f)
			ledgerBefore := tree(t, f.ledger)
			screen, err := f.sign(keyA)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q\n%s", err, tc.want, screen)
			}
			if strings.Contains(screen, "Passphrase") {
				t.Error("a passphrase was asked for")
			}
			assertNothingSigned(t, f, ledgerBefore)
		})
	}
}

// TestReadLineNoRegrowth: a line is read into one preallocated buffer, so no
// partial copy of a passphrase is left in an abandoned array.
func TestReadLineNoRegrowth(t *testing.T) {
	long := strings.Repeat("p", consoleMaxLine-1)
	for _, input := range []string{"short\n", long + "\n"} {
		line, err := console{in: strings.NewReader(input)}.readLine()
		if err != nil {
			t.Fatal(err)
		}
		if cap(line) != consoleMaxLine {
			t.Errorf("line of %d bytes: cap %d, want the preallocated %d", len(line), cap(line), consoleMaxLine)
		}
	}
}
