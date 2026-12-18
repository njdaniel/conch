package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const linux, windows = updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformWindowsX64

// TestSignRelease is the acceptance path: a valid bundle, a test key and a
// fixed clock give one verifying feed per manifest platform, newest first,
// older entries from the ledger; the ledger then holds exactly the output.
// Passphrase and confirmation come from standard input.
func TestSignRelease(t *testing.T) {
	heavy(t)
	f := newFixture(t, bundleSpec{})
	f.newFeed = true // windows-x64 has no ledger entry
	seedLedger(t, f.ledger, linux, alphaTags(31, 32), "2026-12-01T00:00:00Z", keyA)
	screen, err := f.sign(keyA)
	if err != nil {
		t.Fatalf("sign: %v\n%s", err, screen)
	}

	for _, p := range []updateschema.UpdatePlatform{linux, windows} {
		feed := readFeed(t, f.out, p, trustedOf(keyA))
		if feed.IssuedAt != "2026-12-20T10:00:00Z" || feed.ExpiresAt != "2027-01-19T10:00:00Z" {
			t.Errorf("%s times = %s, %s", p, feed.IssuedAt, feed.ExpiresAt)
		}
		var mp updateschema.UpdateManifestPlatformV1
		for _, m := range f.manifest.Platforms {
			if m.Platform == p {
				mp = m
			}
		}
		r := feed.Releases[0]
		if r.Tag != f.tag || r.Asset != mp.Asset || r.SHA256 != mp.SHA256 || r.Size != mp.Size ||
			r.HelperVersion != mp.HelperVersion || r.DebianVersion != mp.DebianVersion ||
			r.ReleaseEvidenceSHA256 != sha256Hex(f.evidence) || strings.Join(r.Servers, ",") != strings.Join(mp.Servers, ",") {
			t.Errorf("%s new release = %+v, not derived from the manifest", p, r)
		}
		for _, want := range []string{mp.Asset, mp.SHA256, mp.AppVersion, mp.HelperVersion} {
			if !strings.Contains(screen, want) {
				t.Errorf("confirmation screen lacks %q", want)
			}
		}
		if !strings.Contains(screen, "Feed v1/desktop/alpha/"+string(p)+".json") {
			t.Errorf("confirmation screen lacks the %s feed", p)
		}
	}
	if got := tagsOf(readFeed(t, f.out, linux, trustedOf(keyA))); got != "v0.1.0-alpha.33,v0.1.0-alpha.32,v0.1.0-alpha.31" {
		t.Errorf("linux releases = %s", got)
	}
	if got := tagsOf(readFeed(t, f.out, windows, trustedOf(keyA))); got != "v0.1.0-alpha.33" {
		t.Errorf("windows releases = %s (no ledger feed: a new one)", got)
	}
	for _, want := range []string{
		"Tag:      " + f.tag, "Channel:  alpha", sha256Hex(f.checksums), "candidate_sha256",
		"2026-12-20T10:00:00Z", "2027-01-19T10:00:00Z", "123456798 bytes", "0.1.0~alpha.33",
		"--new-feed: the ledger has no earlier alpha windows-x64 release", "preview: none",
		"This computer's clock: 2026-12-20T10:00:00Z", sha256Hex(f.evidence), "release-evidence.json's digest on the release page",
	} {
		if !strings.Contains(screen, want) {
			t.Errorf("confirmation screen lacks %q:\n%s", want, screen)
		}
	}
	if strings.Contains(screen, testPassphrase) {
		t.Error("the screen shows the passphrase")
	}
	// The ledger now holds exactly the signed output, and the new tag as
	// each feed's high-water tag.
	out, led := tree(t, f.out), feedFiles(t, f.ledger)
	if !maps.Equal(out, led) || len(out) != 4 {
		t.Errorf("ledger %v != output %v", keysOf(led), keysOf(out))
	}
	for _, p := range []string{"linux-x64", "windows-x64"} {
		if got := tree(t, f.ledger)[filepath.Join("v1", "desktop", "alpha", p+".json.tag")]; got != f.tag+"\n" {
			t.Errorf("%s high-water tag = %q", p, got)
		}
	}
	// The private working directory is gone.
	if entries, _ := os.ReadDir(f.work); len(entries) != 0 {
		t.Errorf("working directory left behind: %v", entries)
	}
}

// TestSignGolden pins the exact signed feed bytes for a fixed bundle and
// clock, so a format change is a visible diff.
func TestSignGolden(t *testing.T) {
	heavy(t)
	f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
	seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
	if out, err := f.sign(keyA); err != nil {
		t.Fatalf("sign: %v\n%s", err, out)
	}
	got := tree(t, f.out)[filepath.Join("v1", "desktop", "alpha", "linux-x64.json")]
	golden := filepath.Join("testdata", "signed-linux-x64.golden.json")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(golden, []byte(got), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden) // #nosec G304 -- this package's golden file.
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("signed feed differs from %s:\n%s", golden, got)
	}
}

func tagsOf(feed updateschema.UpdateFeedV1) string {
	var tags []string
	for _, r := range feed.Releases {
		tags = append(tags, r.Tag)
	}
	return strings.Join(tags, ",")
}

func keysOf(m map[string]string) []string {
	var k []string
	for name := range m {
		k = append(k, name)
	}
	return k
}

// TestSignCap: the feed keeps updateschema.UpdateFeedMaxReleases, dropping the
// oldest, and says so.
func TestSignCap(t *testing.T) {
	heavy(t)
	f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
	seedLedger(t, f.ledger, linux, alphaTags(25, 32), "2026-12-01T00:00:00Z", keyA)
	screen, err := f.sign(keyA)
	if err != nil {
		t.Fatal(err)
	}
	feed := readFeed(t, f.out, linux, trustedOf(keyA))
	if len(feed.Releases) != updateschema.UpdateFeedMaxReleases || feed.Releases[7].Tag != "v0.1.0-alpha.26" {
		t.Errorf("releases = %s", tagsOf(feed))
	}
	if !strings.Contains(screen, "Dropped (only 8 are kept): v0.1.0-alpha.25") {
		t.Errorf("screen does not report the dropped release:\n%s", screen)
	}
}

// TestDerivationIgnoresBundleContent: what the bundle supplies outside the
// three sources changes nothing that is signed. Each case signs and its
// output must equal the baseline's byte for byte (fixed clock, deterministic
// Ed25519).
func TestDerivationIgnoresBundleContent(t *testing.T) {
	previewPath := filepath.Join(previewDir, "v1", "desktop", "alpha", "linux-x64.json")
	editPreview := func(edit func(feed *updateschema.UpdateFeedV1)) func(f *fixture, baseline map[string]string) {
		return func(f *fixture, baseline map[string]string) {
			var feed updateschema.UpdateFeedV1
			if err := json.Unmarshal([]byte(baseline[filepath.Join("v1", "desktop", "alpha", "linux-x64.json")]), &feed); err != nil {
				t.Fatal(err)
			}
			edit(&feed)
			data, _ := json.MarshalIndent(feed, "", "  ")
			f.writeFile(previewPath, data)
		}
	}
	cases := []struct {
		name   string
		mutate func(f *fixture, baseline map[string]string)
		screen string
	}{
		{"preview with an extra release entry", editPreview(func(feed *updateschema.UpdateFeedV1) {
			feed.Releases = append(feed.Releases, feedRelease(linux, "v0.1.0-alpha.1"))
		}), "DIFFERS"},
		{"preview altering an older entry", editPreview(func(feed *updateschema.UpdateFeedV1) {
			feed.Releases[1].SHA256 = hexOf("evil")
			feed.Releases[1].Size = 1
		}), `releases[1].size: preview 1, signed 100000000`},
		{"preview with different times", editPreview(func(feed *updateschema.UpdateFeedV1) {
			feed.IssuedAt, feed.ExpiresAt = "2030-01-01T00:00:00Z", "2099-01-01T00:00:00Z"
		}), `issued_at: preview "2030-01-01T00:00:00Z", signed "2026-12-20T10:00:00Z"`},
		{"preview for a platform not signed", func(f *fixture, _ map[string]string) {
			f.writeFile(filepath.Join(previewDir, "v1", "desktop", "alpha", "macos-arm64.json"), []byte("{}"))
		}, `preview: macos-arm64.json is not signed`},
		{"preview names with terminal escapes", func(f *fixture, _ map[string]string) {
			f.writeFile(filepath.Join(previewDir, "v1", "desktop", "alpha", "\x1b[2Jx.json"), []byte("{}"))
		}, `preview: "\x1b[2Jx.json" is not signed`},
		{"identical preview", func(f *fixture, baseline map[string]string) {
			f.writeFile(previewPath, []byte(baseline[filepath.Join("v1", "desktop", "alpha", "linux-x64.json")]))
		}, "identical to what will be signed"},
		{"summary.txt altered", func(f *fixture, _ map[string]string) {
			f.writeFile(summaryFile, []byte("tag v9.9.9 sha256 0000\n"))
		}, ""},
	}

	base := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
	seedLedger(t, base.ledger, linux, alphaTags(31, 32), "2026-12-01T00:00:00Z", keyA)
	ledgerBefore := tree(t, base.ledger)
	if _, err := base.sign(keyA); err != nil {
		t.Fatal(err)
	}
	baseline := tree(t, base.out)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			heavy(t)
			f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
			for rel, data := range ledgerBefore {
				path := filepath.Join(f.ledger, rel)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tc.mutate(f, baseline)
			screen, err := f.sign(keyA)
			if err != nil {
				t.Fatalf("sign: %v", err)
			}
			if got := tree(t, f.out); !maps.Equal(got, baseline) {
				t.Errorf("signed output changed")
			}
			if !strings.Contains(screen, tc.screen) {
				t.Errorf("screen lacks %q:\n%s", tc.screen, screen)
			}
		})
	}
}

// TestDerivationRefused: every input that is not bound to the three sources,
// or is not what it claims, is refused before any passphrase is asked;
// nothing is written and the ledger is unchanged.
func TestDerivationRefused(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *fixture)
		want   string
	}{
		{"symlinked manifest", func(f *fixture) {
			p := filepath.Join(f.bundle, releaseDir, manifestFile)
			if err := os.Rename(p, filepath.Join(f.root, "real-manifest.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "real-manifest.json"), p); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"symlinked release directory", func(f *fixture) {
			p := filepath.Join(f.bundle, releaseDir)
			if err := os.Rename(p, filepath.Join(f.root, "real-release")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "real-release"), p); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"symlinked bundle", func(f *fixture) {
			if err := os.Rename(f.bundle, filepath.Join(f.root, "real-bundle")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "real-bundle"), f.bundle); err != nil {
				t.Fatal(err)
			}
		}, "symbolic link"},
		{"symlinked preview", func(f *fixture) {
			if err := os.MkdirAll(filepath.Join(f.bundle, previewDir, "v1", "desktop", "alpha"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.bundle, releaseDir, checksumsFile), filepath.Join(f.bundle, previewDir, "v1", "desktop", "alpha", "linux-x64.json")); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
		{"non-regular input (a directory)", func(f *fixture) {
			p := filepath.Join(f.bundle, releaseDir, evidenceFile)
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(p, 0o700); err != nil {
				t.Fatal(err)
			}
		}, "wrong kind of file"},
		{"a file outside the bundle layout", func(f *fixture) {
			f.writeFile(filepath.Join(releaseDir, "extra-asset.deb"), []byte("bytes from nowhere"))
		}, `unexpected entry "extra-asset.deb"`},
		{"an extra file in the bundle root", func(f *fixture) {
			f.writeFile("feeds.json", []byte("{}"))
		}, `unexpected entry "feeds.json"`},
		{"manifest whose hash is not in checksums.txt", func(f *fixture) {
			f.writeRelease(f.manifestBytes(), func(sums map[string]string) { delete(sums, manifestFile) })
		}, "has no line for update-manifest.json"},
		{"manifest changed after checksums.txt", func(f *fixture) {
			f.manifest.Platforms[0].Size++
			f.writeFile(filepath.Join(releaseDir, manifestFile), f.manifestBytes())
		}, "does not match checksums.txt"},
		{"manifest asset checksums.txt lacks", func(f *fixture) {
			asset := f.manifest.Platforms[0].Asset
			f.writeRelease(f.manifestBytes(), func(sums map[string]string) { delete(sums, asset) })
		}, "is not in checksums.txt"},
		{"manifest asset with a different SHA-256", func(f *fixture) {
			asset := f.manifest.Platforms[0].Asset
			f.writeRelease(f.manifestBytes(), func(sums map[string]string) { sums[asset] = hexOf("other") })
		}, "checksums.txt says"},
		{"release evidence for another checksums.txt", func(f *fixture) {
			f.writeFile(filepath.Join(releaseDir, checksumsFile), append(bytes.Clone(f.checksums), []byte(hexOf("x")+"  late-addition.txt\n")...))
		}, "candidate_sha256"},
		{"release evidence assets differ", func(f *fixture) {
			var doc updateschema.ReleaseEvidenceV1
			if err := json.Unmarshal(f.evidence, &doc); err != nil {
				t.Fatal(err)
			}
			doc.Base.Assets["phantom.exe"] = hexOf("phantom")
			data, _ := json.Marshal(doc)
			f.writeFile(filepath.Join(releaseDir, evidenceFile), data)
		}, "assets differ"},
		{"BUNDLE tag differs from the manifest", func(f *fixture) {
			f.writeFile(bundleFile, []byte("conch-update-bundle 1 v0.1.0-alpha.34 alpha\n"))
		}, "not the bundle's v0.1.0-alpha.34"},
		{"tag outside the channel grammar", func(f *fixture) {
			f.writeFile(bundleFile, []byte("conch-update-bundle 1 v0.1.0-beta.1 alpha\n"))
		}, "is not a alpha release tag"},
		{"stable tag on alpha", func(f *fixture) {
			f.writeFile(bundleFile, []byte("conch-update-bundle 1 v0.1.0 alpha\n"))
		}, "is not a alpha release tag"},
		{"malformed BUNDLE", func(f *fixture) {
			f.writeFile(bundleFile, []byte("conch-update-bundle 2 v0.1.0-alpha.33 alpha\n"))
		}, "BUNDLE is not one line"},
		{"tag not newer than the ledger's newest", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(33, 33), "2026-12-01T00:00:00Z", keyA)
		}, "is not newer than the newest the ledger has signed"},
		{"tag older than the ledger's newest", func(f *fixture) {
			seedLedger(t, f.ledger, windows, alphaTags(34, 34), "2026-12-01T00:00:00Z", keyA)
		}, "is not newer than the newest the ledger has signed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, bundleSpec{})
			f.newFeed = true // windows-x64 has no ledger entry
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			tc.mutate(f)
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

func assertNothingSigned(t *testing.T, f *fixture, ledgerBefore map[string]string) {
	t.Helper()
	if _, err := os.Lstat(f.out); !errors.Is(err, os.ErrNotExist) {
		t.Error("the output directory was created")
	}
	if !maps.Equal(tree(t, f.ledger), ledgerBefore) {
		t.Error("the ledger changed")
	}
}

// TestLedgerRefused: a ledger that does not verify under the committed keys
// is refused, wherever it is stored.
func TestLedgerRefused(t *testing.T) {
	feedPath := func(f *fixture) string { return filepath.Join(f.ledger, "v1", "desktop", "alpha", "linux-x64.json") }
	cases := []struct {
		name   string
		mutate func(f *fixture)
		want   string
	}{
		{"tampered entry", func(f *fixture) {
			data, _ := os.ReadFile(feedPath(f))
			data = bytes.Replace(data, []byte(`"size": 100000000`), []byte(`"size": 100000001`), 1)
			if err := os.WriteFile(feedPath(f), data, 0o600); err != nil { // #nosec G703 -- test temp directory.
				t.Fatal(err)
			}
		}, "no signature by a trusted update key verifies"},
		{"tampered issued_at", func(f *fixture) {
			data, _ := os.ReadFile(feedPath(f))
			data = bytes.Replace(data, []byte("2026-12-01T00:00:00Z"), []byte("2026-11-01T00:00:00Z"), 1)
			if err := os.WriteFile(feedPath(f), data, 0o600); err != nil { // #nosec G703 -- test temp directory.
				t.Fatal(err)
			}
		}, "no signature by a trusted update key verifies"},
		{"signed by an unknown key", func(f *fixture) {
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyC)
		}, "no signature by a trusted update key"},
		{"signatures missing", func(f *fixture) {
			if err := os.Remove(feedPath(f) + ".sigs"); err != nil {
				t.Fatal(err)
			}
		}, "no such file"},
		{"another platform's feed in its place", func(f *fixture) {
			seedLedger(t, f.ledger, windows, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			win := filepath.Join(f.ledger, "v1", "desktop", "alpha", "windows-x64.json")
			for _, ext := range []string{"", ".sigs"} {
				if err := os.Rename(win+ext, feedPath(f)+ext); err != nil {
					t.Fatal(err)
				}
			}
		}, "not the requested"},
		{"symlinked ledger feed", func(f *fixture) {
			if err := os.Rename(feedPath(f), filepath.Join(f.root, "elsewhere.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.root, "elsewhere.json"), feedPath(f)); err != nil {
				t.Fatal(err)
			}
		}, "not a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, bundleSpec{})
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			tc.mutate(f)
			ledgerBefore := tree(t, f.ledger)
			_, err := f.sign(keyA)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			assertNothingSigned(t, f, ledgerBefore)
		})
	}
}

// TestChooseTimes: issued_at is strictly after the ledger's; a clock at or
// up to 5 minutes behind it gives the ledger's plus one second and a
// warning; further behind is refused, since clients and update-publish
// refuse an issued_at more than 5 minutes ahead of their clocks.
func TestChooseTimes(t *testing.T) {
	cases := []struct {
		name, ledger, issued, expires string
		warnings                      int
		wantErr                       string
	}{
		{"no ledger", "", "2026-12-20T10:00:00Z", "2027-01-19T10:00:00Z", 0, ""},
		{"clock ahead", "2026-12-20T09:59:59Z", "2026-12-20T10:00:00Z", "2027-01-19T10:00:00Z", 0, ""},
		{"clock equal", "2026-12-20T10:00:00Z", "2026-12-20T10:00:01Z", "2027-01-19T10:00:01Z", 1, ""},
		{"clock behind", "2026-12-20T10:03:00Z", "2026-12-20T10:03:01Z", "2027-01-19T10:03:01Z", 1, ""},
		{"clock exactly 5 minutes behind", "2026-12-20T10:04:59Z", "2026-12-20T10:05:00Z", "2027-01-19T10:05:00Z", 1, ""},
		{"clock just over 5 minutes behind", "2026-12-20T10:05:00Z", "", "", 0, "the clock or the ledger is wrong"},
		{"clock far behind", "2027-03-01T00:00:00Z", "", "", 0, "the clock or the ledger is wrong"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var prior *updateschema.UpdateFeedV1
			if tc.ledger != "" {
				prior = &updateschema.UpdateFeedV1{IssuedAt: tc.ledger}
			}
			issued, expires, warnings, err := chooseTimes(testNow.Add(400_000_000), prior) // sub-second part is dropped
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || issued != "" {
					t.Errorf("= %s %v; want a refusal %q", issued, err, tc.wantErr)
				}
				return
			}
			if err != nil || issued != tc.issued || expires != tc.expires || len(warnings) != tc.warnings {
				t.Errorf("= %s %s %q %v; want %s %s, %d warnings", issued, expires, warnings, err, tc.issued, tc.expires, tc.warnings)
			}
		})
	}
}

// TestSignClockBehindLedger runs the whole command with a clock behind the
// ledger: a little behind signs at the ledger's plus one second with a
// warning; more than 5 minutes behind signs nothing and leaves the ledger
// as it was, so one run with a wrong clock cannot freeze the channel.
func TestSignClockBehindLedger(t *testing.T) {
	cases := []struct {
		name, ledger, issued, want string
	}{
		{"2 minutes behind", "2026-12-20T10:02:00Z", "2026-12-20T10:02:01Z", "WARNING: this computer's clock"},
		{"an hour behind", "2026-12-20T11:00:00Z", "", "the clock or the ledger is wrong"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			heavy(t)
			f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), tc.ledger, keyA)
			ledgerBefore := tree(t, f.ledger)
			screen, err := f.sign(keyA)
			if tc.issued == "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Nothing was signed") {
					t.Fatalf("err = %v, want %q", err, tc.want)
				}
				assertNothingSigned(t, f, ledgerBefore)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if feed := readFeed(t, f.out, linux, trustedOf(keyA)); feed.IssuedAt != tc.issued {
				t.Errorf("issued_at = %s, want the ledger's plus 1 s", feed.IssuedAt)
			}
			if !strings.Contains(screen, tc.want) {
				t.Errorf("no clock warning:\n%s", screen)
			}
		})
	}
}

// TestSignRotation: with two keys every feed carries both signatures, and
// each alone verifies (old installs trust one, new installs the other).
func TestSignRotation(t *testing.T) {
	heavy(t)
	f := newFixture(t, bundleSpec{platforms: []updateschema.UpdatePlatform{linux}})
	seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
	if _, err := f.sign(keyA, keyB); err != nil {
		t.Fatal(err)
	}
	readFeed(t, f.out, linux, trustedOf(keyA))
	readFeed(t, f.out, linux, trustedOf(keyB))
	sigs, err := os.ReadFile(filepath.Join(f.out, "v1", "desktop", "alpha", "linux-x64.json.sigs"))
	if err != nil {
		t.Fatal(err)
	}
	list, err := updateschema.ParseUpdateFeedSignaturesV1(sigs)
	if err != nil || len(list.Signatures) != 2 {
		t.Fatalf("signatures = %+v, %v", list, err)
	}
	// The next run verifies a ledger signed by both, under either.
	f2 := newFixture(t, bundleSpec{tag: "v0.1.0-alpha.34", platforms: []updateschema.UpdatePlatform{linux}})
	f2.ledger = f.ledger
	if _, err := f2.sign(keyB); err != nil {
		t.Fatal(err)
	}
}

// TestRefresh: --refresh with no bundle re-signs every ledger feed with the
// same releases and strictly newer times.
func TestRefresh(t *testing.T) {
	for _, form := range [][]string{{"sign", "--refresh", "alpha"}, {"--refresh", "alpha"}} {
		t.Run(strings.Join(form, " "), func(t *testing.T) {
			heavy(t)
			f := newFixture(t, bundleSpec{})
			seedLedger(t, f.ledger, linux, alphaTags(30, 32), "2026-12-01T00:00:00Z", keyA)
			seedLedger(t, f.ledger, windows, alphaTags(32, 32), "2026-12-02T00:00:00Z", keyA)
			before := map[updateschema.UpdatePlatform]updateschema.UpdateFeedV1{
				linux: readFeed(t, f.ledger, linux, trustedOf(keyA)), windows: readFeed(t, f.ledger, windows, trustedOf(keyA)),
			}
			args := append(append([]string{}, form...), "--ledger", f.ledger, "--out", f.out, "--key", writeKeyFile(t, f.keysDir, keyA))
			var out bytes.Buffer
			if err := run(args, f.env(&out, "refresh alpha\n"+testPassphrase+"\n", trustedOf(keyA))); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			for p, old := range before {
				feed := readFeed(t, f.out, p, trustedOf(keyA))
				oldReleases, _ := json.Marshal(old.Releases)
				newReleases, _ := json.Marshal(feed.Releases)
				if !bytes.Equal(oldReleases, newReleases) {
					t.Errorf("%s releases changed", p)
				}
				if !mustTime(t, feed.IssuedAt).After(mustTime(t, old.IssuedAt)) || feed.IssuedAt != "2026-12-20T10:00:00Z" {
					t.Errorf("%s issued_at = %s, was %s", p, feed.IssuedAt, old.IssuedAt)
				}
			}
			if !maps.Equal(tree(t, f.out), feedFiles(t, f.ledger)) {
				t.Error("the ledger does not hold the refreshed feeds")
			}
			if got := tree(t, f.ledger)[filepath.Join("v1", "desktop", "alpha", "linux-x64.json.tag")]; got != "v0.1.0-alpha.32\n" {
				t.Errorf("refresh changed the high-water tag to %q", got)
			}
			if !strings.Contains(out.String(), "This computer's clock: 2026-12-20T10:00:00Z") {
				t.Errorf("refresh screen lacks the clock:\n%s", out.String())
			}
		})
	}
}

func TestRefreshRefused(t *testing.T) {
	cases := []struct {
		name, channel, want string
	}{
		{"empty ledger", "alpha", "no alpha feed to refresh"},
		{"unknown channel", "nightly", `unknown channel "nightly"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, bundleSpec{})
			var out bytes.Buffer
			err := run([]string{"sign", "--refresh", tc.channel, "--ledger", f.ledger, "--out", f.out, "--key", writeKeyFile(t, f.keysDir, keyA)},
				f.env(&out, "", trustedOf(keyA)))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestDeclineOrFail: declining, a wrong passphrase or a key that is not
// committed sign nothing.
func TestDeclineOrFail(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		key     func(f *fixture) string
		trusted []string
		want    string
	}{
		{"declined", "no\n" + testPassphrase + "\n", nil, nil, "cancelled: nothing was signed"},
		{"typed another tag", "v0.1.0-alpha.32\n", nil, nil, "cancelled"},
		{"end of input at the confirmation", "", nil, nil, "unexpected EOF"},
		{"wrong passphrase", "v0.1.0-alpha.33\nnot the passphrase at all\n", nil, nil, "wrong passphrase"},
		{"no passphrase", "v0.1.0-alpha.33\n", nil, nil, "could not read the passphrase"},
		{"key not committed", "", func(f *fixture) string { return writeKeyFile(t, f.keysDir, keyC) }, nil, "not in internal/updatekeys/keys.json"},
		{"no committed keys", "", nil, []string{}, "lists no keys"},
		{"key file is a symlink", "", func(f *fixture) string {
			real := writeKeyFile(t, f.keysDir, keyA)
			link := filepath.Join(f.keysDir, "link.key")
			if err := os.Symlink(real, link); err != nil {
				t.Fatal(err)
			}
			return link
		}, nil, "not a regular file"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			heavy(t)
			f := newFixture(t, bundleSpec{})
			seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
			ledgerBefore := tree(t, f.ledger)
			key := writeKeyFile(t, f.keysDir, keyA)
			if tc.key != nil {
				key = tc.key(f)
			}
			trusted := trustedOf(keyA, keyB)
			if tc.trusted != nil {
				trusted = trustedOf()
			}
			var out bytes.Buffer
			err := run([]string{"sign", "--ledger", f.ledger, "--key", key, "--out", f.out, "--new-feed", f.bundle}, f.env(&out, tc.input, trusted))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), testPassphrase) || strings.Contains(out.String(), testPassphrase) {
				t.Error("the passphrase appears in output")
			}
			assertNothingSigned(t, f, ledgerBefore)
		})
	}
}

// TestNoSecretsOnArgvOrEnv: there is no flag for a passphrase or key
// material, and the package reads no environment variable.
func TestNoSecretsOnArgvOrEnv(t *testing.T) {
	f := newFixture(t, bundleSpec{})
	for _, args := range [][]string{
		{"sign", "--passphrase", "x", "--ledger", f.ledger, "--out", f.out, f.bundle},
		{"sign", "--private-key", "00", "--ledger", f.ledger, "--out", f.out, f.bundle},
		{"keygen", "--passphrase", "x", "--name", "n", "--out", f.out},
		{"prove", "--passphrase", "x", "--key", "k"},
		{"prove", "--ledger", f.ledger, "--key", "k"},
	} {
		var out bytes.Buffer
		if err := run(args, f.env(&out, "", trustedOf(keyA))); err == nil || !strings.Contains(err.Error(), "flag provided but not defined") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name) // #nosec G304 -- this package's own sources.
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"Getenv", "LookupEnv", "Environ()", "ExpandEnv"} {
			if bytes.Contains(src, []byte(banned)) {
				t.Errorf("%s uses %s: update-sign reads no environment", name, banned)
			}
		}
	}
}

func TestSignArgs(t *testing.T) {
	f := newFixture(t, bundleSpec{})
	if err := os.Mkdir(f.out, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no subcommand", nil, "usage"},
		{"unknown subcommand", []string{"publish"}, "usage"},
		{"no ledger", []string{"sign", "--out", f.out, "--key", "k", f.bundle}, "usage"},
		{"bundle and refresh", []string{"sign", "--ledger", f.ledger, "--out", f.out, "--refresh", "alpha", f.bundle}, "usage"},
		{"no key", []string{"sign", "--ledger", f.ledger, "--out", filepath.Join(f.root, "new"), f.bundle}, "at least one --key"},
		{"out exists", []string{"sign", "--ledger", f.ledger, "--out", f.out, "--key", "k", f.bundle}, "already exists"},
		{"ledger missing", []string{"sign", "--ledger", filepath.Join(f.root, "none"), "--out", filepath.Join(f.root, "new"), "--key", "k", f.bundle}, "--ledger"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run(tc.args, f.env(&out, "", trustedOf(keyA))); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
