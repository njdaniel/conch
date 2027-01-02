package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

var update = flag.Bool("update", false, "rewrite testdata/golden from this run")

const (
	fixtureTag  = "v0.1.0-alpha.33"                      // the tag of pkg/schema/testdata/update-manifest-v1.json
	tokenMarker = "gho_TEST-TOKEN-must-never-reach-argv" // #nosec G101 -- a sentinel to search argv for, not a credential.
)

var fixedNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

// testKey signs the fake update host's feeds. It is generated from a fixed
// seed here and trusted only by the key map these tests pass in.
var testKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x5a}, ed25519.SeedSize))

// otherKey signs the feeds that must fail verification.
var otherKey = ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0xa5}, ed25519.SeedSize))

func trustedKeys() map[string]ed25519.PublicKey {
	pub := testKey.Public().(ed25519.PublicKey)
	return map[string]ed25519.PublicKey{updateschema.UpdateKeyID(pub): pub}
}

// release is one fixture release. Its files are built so that every check
// passes; each test case's edit breaks exactly the one it is about.
type release struct {
	manifestRaw []byte // nil: marshal manifest
	manifest    updateschema.UpdateManifestV1
	checksums   map[string]string
	evidence    updateschema.ReleaseEvidenceV1
	// rawChecksums, if set, replaces checksums.txt after the evidence is
	// bound to the listing, so only the checksums check sees it.
	rawChecksums func(checksums []byte) []byte
}

func goldenManifest(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../../pkg/schema/testdata/update-manifest-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func newRelease(t *testing.T) *release {
	t.Helper()
	raw := goldenManifest(t)
	m, err := updateschema.ParseUpdateManifestV1(raw)
	if err != nil {
		t.Fatal(err)
	}
	r := &release{manifestRaw: raw, manifest: m}
	r.checksums = map[string]string{
		"conchd_v0.1.0-alpha.33_linux_amd64": strings.Repeat("4", 64),
		manifestFile:                         digest(raw),
	}
	for _, p := range m.Platforms {
		r.checksums[p.Asset] = p.SHA256
	}
	results := make(map[string]updateschema.ReleaseEvidenceJobV1)
	for i, gate := range (updateschema.ReleaseEvidenceV1{Tag: fixtureTag}).GateNames() {
		results[gate] = updateschema.ReleaseEvidenceJobV1{JobID: int64(200 + i), Conclusion: "success"}
	}
	r.evidence = updateschema.ReleaseEvidenceV1{
		Type: updateschema.ReleaseEvidenceType, Version: updateschema.ReleaseEvidenceVersion, Kind: "base", Tag: fixtureTag,
		Base: &updateschema.ReleaseEvidenceBaseV1{
			Commit: strings.Repeat("a", 40),
			CI:     updateschema.ReleaseEvidenceCIV1{RunID: 100, RunAttempt: 1, Results: results},
		},
	}
	return r
}

// setManifest replaces the manifest and keeps checksums.txt consistent with
// it, so only the check the case is about fails.
func (r *release) setManifest(t *testing.T, edit func(*updateschema.UpdateManifestV1)) {
	t.Helper()
	edit(&r.manifest)
	data, err := json.MarshalIndent(r.manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	r.manifestRaw = append(data, '\n')
	r.checksums[manifestFile] = digest(r.manifestRaw)
}

func checksumsText(sums map[string]string) []byte {
	var b bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(sums)) {
		fmt.Fprintf(&b, "%s  %s\n", sums[name], name)
	}
	return b.Bytes()
}

// write puts the release's attested files in dir/release and returns the
// SHA-256 of checksums.txt. The evidence binds the listing and its digest
// unless the case already set them.
func (r *release) write(t *testing.T, dir string) string {
	t.Helper()
	checksums := checksumsText(r.checksums)
	ev := r.evidence
	if ev.Base != nil {
		base := *ev.Base
		if base.Assets == nil {
			base.Assets = maps.Clone(r.checksums)
		}
		ev.Base = &base
	}
	if r.rawChecksums != nil {
		checksums = r.rawChecksums(checksums)
	}
	if ev.CandidateSHA256 == "" {
		ev.CandidateSHA256 = digest(checksums)
	}
	evidence, err := json.MarshalIndent(ev, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	rel := filepath.Join(dir, "release")
	if err := os.MkdirAll(rel, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{checksumsFile: checksums, evidenceFile: append(evidence, '\n'), manifestFile: r.manifestRaw} {
		if err := os.WriteFile(filepath.Join(rel, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return digest(checksums)
}

// liveEntry is a feed entry for an older release on platform.
func liveEntry(tag string, platform updateschema.UpdatePlatform) updateschema.UpdateFeedReleaseV1 {
	version := strings.TrimPrefix(tag, "v")
	e := updateschema.UpdateFeedReleaseV1{
		Tag: tag, AppVersion: version, HelperVersion: version,
		SHA256: strings.Repeat("ab", 32), Size: 1000, Servers: []string{tag},
		ReleaseEvidenceSHA256: strings.Repeat("cd", 32),
	}
	switch platform {
	case updateschema.UpdatePlatformLinuxX64:
		e.DebianVersion = updateschema.UpdateDebianVersion(version)
		e.Asset = "conch-desktop_" + strings.ReplaceAll(version, "-", ".") + "_amd64.deb"
	case updateschema.UpdatePlatformWindowsX64:
		e.Asset = "Conch-" + version + "-setup.exe"
	default:
		e.Asset = "Conch-" + version + "-mac.zip"
	}
	return e
}

func liveFeedBytes(t *testing.T, platform updateschema.UpdatePlatform, tags ...string) []byte {
	t.Helper()
	feed := updateschema.UpdateFeedV1{
		Type: updateschema.UpdateFeedTypeFeed, Version: updateschema.UpdateFeedVersion, Component: updateschema.UpdateComponentDesktop,
		Channel: updateschema.UpdateChannelAlpha, Platform: platform,
		IssuedAt: "2026-12-10T00:00:00Z", ExpiresAt: "2027-01-09T00:00:00Z",
		Releases: []updateschema.UpdateFeedReleaseV1{},
	}
	for _, tag := range tags {
		feed.Releases = append(feed.Releases, liveEntry(tag, platform))
	}
	data, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateschema.ParseUpdateFeedV1(data); err != nil {
		t.Fatal(err)
	}
	return data
}

func sigsBytes(t *testing.T, feed []byte, key ed25519.PrivateKey) []byte {
	t.Helper()
	sig, err := updateschema.SignUpdateFeed(feed, key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(updateschema.UpdateFeedSignaturesV1{
		Type: updateschema.UpdateFeedSignaturesTypeList, Version: updateschema.UpdateFeedSignaturesVersion,
		Signatures: []updateschema.UpdateFeedSignatureV1{sig},
	})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type served struct {
	status int
	body   []byte
}

// host is the fake update host: path → response; anything else is 404.
func host(t *testing.T, files map[string]served) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if f.status == http.StatusFound {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(f.status)
		_, _ = w.Write(f.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// liveFeeds is the default live state: alpha.32 and alpha.31 published on
// both of the manifest's platforms, signed by the trusted key.
func liveFeeds(t *testing.T, tags ...string) map[string]served {
	t.Helper()
	if len(tags) == 0 {
		tags = []string{"v0.1.0-alpha.32", "v0.1.0-alpha.31"}
	}
	files := make(map[string]served)
	for _, p := range []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformWindowsX64} {
		feed := liveFeedBytes(t, p, tags...)
		files["/v1/desktop/alpha/"+string(p)+".json"] = served{http.StatusOK, feed}
		files["/v1/desktop/alpha/"+string(p)+".json.sigs"] = served{http.StatusOK, sigsBytes(t, feed, testKey)}
	}
	return files
}

type harness struct {
	dir, out string
	srv      *httptest.Server
	stdout   bytes.Buffer
}

func newHarness(t *testing.T, r *release, mode string, feeds map[string]served) *harness {
	t.Helper()
	h := &harness{dir: t.TempDir()}
	h.out = filepath.Join(h.dir, "bundle")
	r.write(t, h.dir)
	gh, err := filepath.Abs("testdata/gh.sh")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH", gh)
	t.Setenv("GH_REPO", "some/fork")
	t.Setenv("GH_HOST", "wrong.example.test")
	t.Setenv("GH_TOKEN", tokenMarker)
	t.Setenv("FIXTURE_DIR", h.dir)
	t.Setenv("FIXTURE_TAG", fixtureTag)
	t.Setenv("FIXTURE_MODE", mode)
	h.srv = host(t, feeds)
	return h
}

func (h *harness) run(t *testing.T, args ...string) error {
	t.Helper()
	if !slices.Contains(args, "--feed-base") {
		args = append(args, "--feed-base", h.srv.URL+"/")
	}
	return run(t.Context(), args, deps{
		gh:     ghClient(t.Context()),
		http:   h.srv.Client(),
		keys:   trustedKeys(),
		now:    func() time.Time { return fixedNow },
		stdout: &h.stdout,
	})
}

func (h *harness) ghCalls(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "gh-calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// TestPrepareRefuses covers every refusal in #2974's acceptance criteria and
// the brief: each exits with one line, and leaves no bundle and no --out it
// created.
func TestPrepareRefuses(t *testing.T) {
	tests := []struct {
		name    string
		mode    string
		args    []string // default: fixtureTag alpha
		edit    func(t *testing.T, r *release)
		feeds   func(t *testing.T, feeds map[string]served)
		noFeeds bool
		want    string
		noGh    bool // refused before gh runs
	}{
		{name: "tag outside the channel grammar", args: []string{"v0.1.0-beta.1", "alpha"}, want: `tag "v0.1.0-beta.1" is not in the alpha channel's grammar`, noGh: true},
		{name: "stable tag into alpha", args: []string{"v0.1.0", "alpha"}, want: "not in the alpha channel's grammar", noGh: true},
		{name: "nightly channel", args: []string{fixtureTag, "nightly"}, want: `channel "nightly" is not alpha, beta or stable`, noGh: true},
		{name: "plain http feed base", args: []string{fixtureTag, "alpha", "--feed-base", "http://updates.example.test/"}, want: "is not a plain https URL", noGh: true},

		{name: "draft release", mode: "draft", want: "release " + fixtureTag + " is a draft"},
		{name: "mutable release", mode: "mutable", want: "release " + fixtureTag + " is not immutable on GitHub"},
		{name: "immutability not reported", mode: "no-immutable-field", want: "release " + fixtureTag + " is not immutable on GitHub"},
		{name: "gh resolves another release", mode: "other-tag", want: `gh reported the release of tag "v0.1.0-alpha.1"`},
		{name: "gh failing", mode: "gh-fails", want: "gh release view failed: HTTP 502"},

		{name: "wrong signer workflow", mode: "wrong-workflow", want: "attestation of checksums.txt for " + fixtureTag + ": gh attestation verify failed: X Verification failed"},
		{name: "wrong source ref", mode: "wrong-ref", want: "attestation of checksums.txt for " + fixtureTag + ": gh attestation verify failed"},
		{name: "manifest not attested", mode: "unattested-update-manifest.json", want: "attestation of update-manifest.json"},
		{name: "evidence not attested", mode: "unattested-release-evidence.json", want: "attestation of release-evidence.json"},
		{name: "attested subject is another file", mode: "wrong-subject", want: "no verified subject has its name and SHA-256"},
		{name: "attested subject has another digest", mode: "wrong-digest", want: "attestation of checksums.txt for " + fixtureTag + ": no verified subject has its name and SHA-256"},
		{name: "signer workflow path with a suffix", mode: "suffixed-workflow", want: "attestation of checksums.txt for " + fixtureTag +
			": not signed by https://github.com/njdaniel/conch/.github/workflows/release.yml@refs/tags/" + fixtureTag},
		{name: "signer URI for another tag", mode: "signer-other-ref", want: "not signed by https://github.com/njdaniel/conch/.github/workflows/release.yml@refs/tags/" + fixtureTag},
		{name: "no signer URI", mode: "no-signer", want: "attestation of checksums.txt for " + fixtureTag + ": not signed by"},
		{name: "downloaded bytes differ from the attested ones", mode: "tamper-download", want: "attestation of update-manifest.json"},

		{name: "extra file in the download", mode: "extra-file", want: "the release download holds checksums.txt, conchd_v0.1.0-alpha.33_linux_amd64, release-evidence.json, update-manifest.json"},
		{name: "directory in the download", mode: "directory", want: "the release download holds"},
		{name: "missing file in the download", mode: "missing-file", want: "the release download holds checksums.txt, release-evidence.json, not exactly"},
		{name: "symlink input", mode: "symlink", want: "checksums.txt: not a regular file (L---------); symlinks and special files are refused"},

		{name: "manifest hash not in checksums", edit: func(t *testing.T, r *release) {
			r.checksums[manifestFile] = strings.Repeat("9", 64)
		}, want: "update-manifest.json SHA-256 " + digest(goldenManifest(t)) + " does not match its checksums.txt line " + strings.Repeat("9", 64)},
		{name: "manifest missing from checksums", edit: func(t *testing.T, r *release) {
			delete(r.checksums, manifestFile)
		}, want: "checksums.txt does not list update-manifest.json"},
		{name: "tampered asset checksum", edit: func(t *testing.T, r *release) {
			r.checksums["Conch-0.1.0-alpha.33-setup.exe"] = strings.Repeat("7", 64)
		}, want: "windows-x64 asset Conch-0.1.0-alpha.33-setup.exe: update-manifest.json says a3a4"},
		{name: "manifest asset not in checksums", edit: func(t *testing.T, r *release) {
			delete(r.checksums, "conch-desktop_0.1.0.alpha.33_amd64.deb")
		}, want: "linux-x64 asset conch-desktop_0.1.0.alpha.33_amd64.deb is not in checksums.txt"},
		{name: "malformed checksums line", edit: func(t *testing.T, r *release) {
			r.rawChecksums = func(c []byte) []byte { return append(c, "not a line\n"...) }
		}, want: "checksums.txt line 5 is not a SHA-256 and a file name"},
		{name: "checksums lists release evidence", edit: func(t *testing.T, r *release) {
			r.rawChecksums = func(c []byte) []byte { return append(c, strings.Repeat("1", 64)+"  release-evidence.json\n"...) }
		}, want: `checksums.txt lists "release-evidence.json"`},
		{name: "manifest for another tag", edit: func(t *testing.T, r *release) {
			r.setManifest(t, func(m *updateschema.UpdateManifestV1) {
				m.Tag = "v0.1.0-alpha.34"
				for i := range m.Platforms {
					m.Platforms[i].AppVersion = "0.1.0-alpha.34"
					if m.Platforms[i].DebianVersion != "" {
						m.Platforms[i].DebianVersion = "0.1.0~alpha.34"
					}
				}
			})
		}, want: "update-manifest.json is for v0.1.0-alpha.34, not " + fixtureTag},
		{name: "manifest not strict", edit: func(t *testing.T, r *release) {
			r.manifestRaw = bytes.Replace(r.manifestRaw, []byte(`"version": 1,`), []byte(`"version": 1, "extra": 1,`), 1)
			r.checksums[manifestFile] = digest(r.manifestRaw)
		}, want: "update manifest has unknown, missing, null or mistyped fields"},

		{name: "evidence for another tag", edit: func(t *testing.T, r *release) {
			r.evidence.Tag = "v0.1.0-alpha.32"
		}, want: "release-evidence.json is for v0.1.0-alpha.32, not " + fixtureTag},
		{name: "evidence for another candidate digest", edit: func(t *testing.T, r *release) {
			r.evidence.CandidateSHA256 = strings.Repeat("1", 64)
		}, want: "candidate_sha256 " + strings.Repeat("1", 64) + " is not the SHA-256 of checksums.txt"},
		{name: "evidence from run attempt 2", edit: func(t *testing.T, r *release) {
			r.evidence.Base.CI.RunAttempt = 2
		}, want: "release-evidence.json comes from run attempt 2; a re-run release is refused"},
		{name: "evidence with a failing gate", edit: func(t *testing.T, r *release) {
			r.evidence.Base.CI.Results = maps.Clone(r.evidence.Base.CI.Results)
			r.evidence.Base.CI.Results["desktop-smoke"] = updateschema.ReleaseEvidenceJobV1{JobID: 204, Conclusion: "failure"}
		}, want: `release-evidence.json: CI job "desktop-smoke" requires one successful result`},
		{name: "evidence assets differ from checksums", edit: func(t *testing.T, r *release) {
			r.evidence.Base.Assets = map[string]string{"conchd_v0.1.0-alpha.33_linux_amd64": strings.Repeat("4", 64)}
		}, want: "release-evidence.json assets differ from checksums.txt"},
		{name: "evidence is not the base record", edit: func(t *testing.T, r *release) {
			r.evidence.Kind = "matrix"
			r.evidence.Base = nil
		}, want: "release-evidence.json: missing release evidence payload for kind"},

		{name: "no live feed without --first", noFeeds: true, want: "no alpha linux-x64 feed is published yet; run again with --first to start it"},
		{name: "tag equal to the live newest", feeds: func(t *testing.T, f map[string]served) {
			maps.Copy(f, liveFeeds(t, fixtureTag, "v0.1.0-alpha.32"))
		}, want: "tag " + fixtureTag + " is not newer than " + fixtureTag + ", the newest in the live alpha linux-x64 feed"},
		{name: "tag older than the live newest", feeds: func(t *testing.T, f map[string]served) {
			maps.Copy(f, liveFeeds(t, "v0.1.0-alpha.40"))
		}, want: "is not newer than v0.1.0-alpha.40"},
		{name: "live feed signature fails", feeds: func(t *testing.T, f map[string]served) {
			p := "/v1/desktop/alpha/windows-x64.json"
			f[p+".sigs"] = served{http.StatusOK, sigsBytes(t, f[p].body, otherKey)}
		}, want: "live feed " + "https://"},
		{name: "live feed signature does not cover the served bytes", feeds: func(t *testing.T, f map[string]served) {
			p := "/v1/desktop/alpha/linux-x64.json"
			f[p] = served{http.StatusOK, append(bytes.Clone(f[p].body), ' ')}
		}, want: "no signature by a trusted update key verifies"},
		{name: "live feed for another platform", feeds: func(t *testing.T, f map[string]served) {
			f["/v1/desktop/alpha/linux-x64.json"] = f["/v1/desktop/alpha/windows-x64.json"]
			f["/v1/desktop/alpha/linux-x64.json.sigs"] = f["/v1/desktop/alpha/windows-x64.json.sigs"]
		}, want: "signed for conch-desktop alpha windows-x64, not the requested conch-desktop alpha linux-x64"},
		{name: "live feed without its signatures", feeds: func(t *testing.T, f map[string]served) {
			delete(f, "/v1/desktop/alpha/linux-x64.json.sigs")
		}, want: "linux-x64.json.sigs: HTTP 404"},
		{name: "live feed server error", feeds: func(t *testing.T, f map[string]served) {
			f["/v1/desktop/alpha/linux-x64.json"] = served{status: http.StatusInternalServerError}
		}, want: "linux-x64.json: HTTP 500"},
		{name: "live feed redirect", feeds: func(t *testing.T, f map[string]served) {
			f["/v1/desktop/alpha/linux-x64.json"] = served{status: http.StatusFound}
		}, want: "linux-x64.json: HTTP 302 (redirects are not followed)"},
		{name: "live feed oversized", feeds: func(t *testing.T, f map[string]served) {
			f["/v1/desktop/alpha/linux-x64.json"] = served{http.StatusOK, bytes.Repeat([]byte(" "), updateschema.UpdateFeedMaxBytes+1)}
		}, want: "larger than 65536 bytes"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelease(t)
			if tc.edit != nil {
				tc.edit(t, r)
			}
			feeds := liveFeeds(t)
			if tc.noFeeds {
				feeds = map[string]served{}
			}
			if tc.feeds != nil {
				tc.feeds(t, feeds)
			}
			h := newHarness(t, r, tc.mode, feeds)
			args := tc.args
			if args == nil {
				args = []string{fixtureTag, "alpha"}
			}
			err := h.run(t, append(args, "--out", h.out)...)
			if err == nil {
				t.Fatalf("prepared a bundle; want %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q\nwant it to contain %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "\n") {
				t.Fatalf("error is not one line: %q", err)
			}
			if _, statErr := os.Lstat(h.out); !os.IsNotExist(statErr) {
				t.Fatalf("a refused run left --out behind (%v)", statErr)
			}
			if calls := h.ghCalls(t); tc.noGh && len(calls) > 0 {
				t.Fatalf("gh ran before a local refusal: %q", calls)
			}
			if h.stdout.Len() != 0 {
				t.Fatalf("a refused run printed %q", h.stdout.String())
			}
		})
	}
}

// TestPrepareOutDir covers --out: never written outside, never through a
// symlink, never into a non-empty directory, and an existing empty one is
// left empty after a refusal.
func TestPrepareOutDir(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, out string) // nil: --out does not exist
		mode  string
		// swap replaces the --out this run created with a symlink to
		// another empty directory, between creating and opening it.
		swap bool
		want string // "" succeeds
	}{
		{name: "new directory"},
		{name: "existing empty directory", setup: func(t *testing.T, out string) { mkdir(t, out) }},
		{name: "existing non-empty directory", setup: func(t *testing.T, out string) {
			mkdir(t, out)
			writeFile(t, filepath.Join(out, "keep"), "mine")
		}, want: "exists and is not empty"},
		{name: "symlink to an empty directory", setup: func(t *testing.T, out string) {
			target := out + "-target"
			mkdir(t, target)
			if err := os.Symlink(target, out); err != nil {
				t.Fatal(err)
			}
		}, want: "is a symlink"},
		{name: "a file", setup: func(t *testing.T, out string) { writeFile(t, out, "x") }, want: "exists and is not a directory"},
		{name: "missing parent", setup: func(t *testing.T, out string) {}, want: "no such file or directory"},
		{name: "created --out swapped for a symlink before it is opened", swap: true, want: "changed while it was being opened"},
		{name: "existing empty directory after a refusal", setup: func(t *testing.T, out string) { mkdir(t, out) }, mode: "draft", want: "is a draft"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, newRelease(t), tc.mode, liveFeeds(t))
			out := h.out
			if tc.name == "missing parent" {
				out = filepath.Join(h.dir, "absent", "bundle")
			}
			if tc.setup != nil {
				tc.setup(t, out)
			}
			if tc.swap {
				elsewhere := filepath.Join(h.dir, "elsewhere")
				mkdir(t, elsewhere)
				beforeOpenRoot = func(abs string) {
					if err := os.Remove(abs); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(elsewhere, abs); err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() { beforeOpenRoot = nil })
				err := h.run(t, fixtureTag, "alpha", "--out", out)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error %v, want %q", err, tc.want)
				}
				if names, _ := os.ReadDir(elsewhere); len(names) != 0 {
					t.Fatalf("the bundle was written through the swapped symlink: %v", names)
				}
				return
			}
			before := tree(t, h.dir)
			err := h.run(t, fixtureTag, "alpha", "--out", out)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				checkLayout(t, out)
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if after := tree(t, h.dir); !slices.Equal(before, after) {
				t.Fatalf("a refused run changed the tree:\nbefore %q\nafter  %q", before, after)
			}
		})
	}
}

// TestPrepareBundle is the happy path: the exact layout, previews that
// strict-decode, carry the live feed's entries and are newest first, a
// summary with every required line, and the digest on standard output.
func TestPrepareBundle(t *testing.T) {
	tests := []struct {
		name    string
		feeds   func(t *testing.T) map[string]served
		first   bool
		carried []string // live tags carried into the preview, in order
	}{
		{name: "after the live feed", feeds: func(t *testing.T) map[string]served { return liveFeeds(t) },
			carried: []string{"v0.1.0-alpha.32", "v0.1.0-alpha.31"}},
		{name: "first feed", feeds: func(t *testing.T) map[string]served { return map[string]served{} }, first: true},
		{name: "--first with a live feed still orders after it", feeds: func(t *testing.T) map[string]served { return liveFeeds(t) }, first: true,
			carried: []string{"v0.1.0-alpha.32", "v0.1.0-alpha.31"}},
		{name: "live feed with no releases", feeds: emptyLiveFeeds},
		{name: "a full live feed drops its oldest", feeds: func(t *testing.T) map[string]served {
			return liveFeeds(t, "v0.1.0-alpha.32", "v0.1.0-alpha.31", "v0.1.0-alpha.30", "v0.1.0-alpha.29",
				"v0.1.0-alpha.28", "v0.1.0-alpha.27", "v0.1.0-alpha.26", "v0.1.0-alpha.25")
		}, carried: []string{"v0.1.0-alpha.32", "v0.1.0-alpha.31", "v0.1.0-alpha.30", "v0.1.0-alpha.29",
			"v0.1.0-alpha.28", "v0.1.0-alpha.27", "v0.1.0-alpha.26"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := newRelease(t)
			h := newHarness(t, r, "", tc.feeds(t))
			args := []string{fixtureTag, "alpha", "--out", h.out}
			if tc.first {
				args = append(args, "--first")
			}
			if err := h.run(t, args...); err != nil {
				t.Fatal(err)
			}
			checkLayout(t, h.out)

			checksums := readFile(t, filepath.Join(h.out, "release", checksumsFile))
			if want := "SHA-256 of checksums.txt: " + digest(checksums) + "\n"; !strings.HasSuffix(h.stdout.String(), want) {
				t.Fatalf("stdout %q does not end with %q", h.stdout.String(), want)
			}
			for _, name := range []string{checksumsFile, evidenceFile, manifestFile} {
				if got, want := readFile(t, filepath.Join(h.out, "release", name)), readFile(t, filepath.Join(h.dir, "release", name)); !bytes.Equal(got, want) {
					t.Fatalf("release/%s is not the release's file, unmodified", name)
				}
			}
			if got := string(readFile(t, filepath.Join(h.out, bundleFile))); got != "conch-update-bundle 1 "+fixtureTag+" alpha\n" {
				t.Fatalf("BUNDLE = %q", got)
			}
			evidenceSum := digest(readFile(t, filepath.Join(h.out, "release", evidenceFile)))
			for _, p := range r.manifest.Platforms {
				data := readFile(t, filepath.Join(h.out, "preview", "v1", "desktop", "alpha", string(p.Platform)+".json"))
				feed, err := updateschema.ParseUpdateFeedV1(data)
				if err != nil {
					t.Fatalf("%s preview does not strict-decode: %v", p.Platform, err)
				}
				if feed.Channel != updateschema.UpdateChannelAlpha || feed.Platform != p.Platform {
					t.Fatalf("%s preview is for %s %s", p.Platform, feed.Channel, feed.Platform)
				}
				got := feed.Releases[0]
				if got.Tag != fixtureTag || got.SHA256 != p.SHA256 || got.Size != p.Size || got.Asset != p.Asset ||
					got.HelperVersion != p.HelperVersion || !slices.Equal(got.Servers, p.Servers) || got.ReleaseEvidenceSHA256 != evidenceSum {
					t.Fatalf("%s preview's new entry %+v does not match the manifest and evidence", p.Platform, got)
				}
				var tags []string
				for _, rel := range feed.Releases[1:] {
					tags = append(tags, rel.Tag)
					if !reflect.DeepEqual(rel, liveEntry(rel.Tag, p.Platform)) {
						t.Fatalf("%s carried entry %s was altered", p.Platform, rel.Tag)
					}
				}
				if !slices.Equal(tags, tc.carried) {
					t.Fatalf("%s preview carried %q, want %q", p.Platform, tags, tc.carried)
				}
			}
			sum := string(readFile(t, filepath.Join(h.out, summary)))
			for _, want := range []string{
				"tag:                          " + fixtureTag,
				"channel:                      alpha",
				"SHA-256 of checksums.txt:     " + digest(checksums),
				"app_version:    0.1.0-alpha.33",
				"helper_version: 0.1.0-alpha.33",
				"debian_version: 0.1.0~alpha.33",
				"sha256:         b3b4bda6af9099828b8cf5fee7e8d1dac3c4cd363f2029121b1c050e7778616a",
				"size:           102398765",
				"sha256:         a3a4adb6bf8089929b9ce5eef7f8c1cad3d4dd262f3039020b0c151e6768717a",
				"size:           130412345",
				strings.Repeat("4", 64) + "  conchd_v0.1.0-alpha.33_linux_amd64",
			} {
				if !strings.Contains(sum, want) {
					t.Fatalf("summary.txt lacks %q:\n%s", want, sum)
				}
			}
		})
	}
}

func emptyLiveFeeds(t *testing.T) map[string]served {
	t.Helper()
	files := make(map[string]served)
	for _, p := range []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformWindowsX64} {
		feed := liveFeedBytes(t, p)
		files["/v1/desktop/alpha/"+string(p)+".json"] = served{http.StatusOK, feed}
		files["/v1/desktop/alpha/"+string(p)+".json.sigs"] = served{http.StatusOK, sigsBytes(t, feed, testKey)}
	}
	return files
}

// TestPrepareIsByteStable pins the previews and summary for fixed inputs and
// a fixed clock (go test -run ByteStable -update rewrites testdata/golden).
func TestPrepareIsByteStable(t *testing.T) {
	var first map[string][]byte
	for range 2 {
		h := newHarness(t, newRelease(t), "", liveFeeds(t))
		if err := h.run(t, fixtureTag, "alpha", "--out", h.out); err != nil {
			t.Fatal(err)
		}
		got := map[string][]byte{
			"linux-x64.json":   readFile(t, filepath.Join(h.out, "preview/v1/desktop/alpha/linux-x64.json")),
			"windows-x64.json": readFile(t, filepath.Join(h.out, "preview/v1/desktop/alpha/windows-x64.json")),
			"summary.txt":      readFile(t, filepath.Join(h.out, summary)),
		}
		if first != nil && !maps.EqualFunc(first, got, bytes.Equal) {
			t.Fatal("two runs on the same inputs and clock differ")
		}
		first = got
	}
	for name, data := range first {
		golden := filepath.Join("testdata", "golden", name)
		if *update {
			mkdir(t, filepath.Dir(golden))
			writeFile(t, golden, string(data))
		}
		if want := readFile(t, golden); !bytes.Equal(data, want) {
			t.Fatalf("%s differs from %s:\n%s", name, golden, data)
		}
	}
}

// TestPrepareIssuedAtFollowsLiveFeed checks that a clock not past the live
// feed's issued_at gives a preview one second after it.
func TestPrepareIssuedAtFollowsLiveFeed(t *testing.T) {
	h := newHarness(t, newRelease(t), "", liveFeeds(t))
	err := run(t.Context(), []string{fixtureTag, "alpha", "--out", h.out, "--feed-base", h.srv.URL}, deps{
		gh: ghClient(t.Context()), http: h.srv.Client(), keys: trustedKeys(),
		now:    func() time.Time { return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) },
		stdout: &h.stdout,
	})
	if err != nil {
		t.Fatal(err)
	}
	feed, err := updateschema.ParseUpdateFeedV1(readFile(t, filepath.Join(h.out, "preview/v1/desktop/alpha/linux-x64.json")))
	if err != nil {
		t.Fatal(err)
	}
	if feed.IssuedAt != "2026-12-10T00:00:01Z" || feed.ExpiresAt != "2027-01-09T00:00:01Z" {
		t.Fatalf("issued_at %s, expires_at %s", feed.IssuedAt, feed.ExpiresAt)
	}
}

// TestGhCallsArePinnedAndSecretFree checks every gh invocation of a full run:
// each attestation is verified with --repo, the release.yml signer workflow
// and the tag's source ref (--repo alone would accept any workflow), and no
// credential reaches any command line.
func TestGhCallsArePinnedAndSecretFree(t *testing.T) {
	h := newHarness(t, newRelease(t), "", liveFeeds(t))
	if err := h.run(t, fixtureTag, "alpha", "--out", h.out); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(h.out, stagingDir, releaseDir)
	want := []string{
		"release view " + fixtureTag + " --repo njdaniel/conch --json tagName,isDraft,isImmutable",
		"release download " + fixtureTag + " --repo njdaniel/conch --dir " + staged +
			" --pattern checksums.txt --pattern release-evidence.json --pattern update-manifest.json",
	}
	for _, name := range []string{checksumsFile, evidenceFile, manifestFile} {
		want = append(want, "attestation verify "+filepath.Join(staged, name)+
			" --repo njdaniel/conch --signer-workflow njdaniel/conch/.github/workflows/release.yml"+
			" --source-ref refs/tags/"+fixtureTag+" --deny-self-hosted-runners --format json")
	}
	calls := h.ghCalls(t)
	if !slices.Equal(calls, want) {
		t.Fatalf("gh calls:\n%s\nwant:\n%s", strings.Join(calls, "\n"), strings.Join(want, "\n"))
	}
	for _, call := range calls {
		if strings.Contains(call, tokenMarker) || strings.Contains(strings.ToLower(call), "token") {
			t.Fatalf("a credential reached gh's command line: %q", call)
		}
	}
	for _, tag := range []string{fixtureTag, "v1.2.3"} {
		args := attestationArgs("/x/"+checksumsFile, tag)
		if i := slices.Index(args, "--signer-workflow"); i < 0 || args[i+1] != "njdaniel/conch/.github/workflows/release.yml" {
			t.Fatalf("attestation is not pinned to release.yml: %q", args)
		}
		if i := slices.Index(args, "--source-ref"); i < 0 || args[i+1] != "refs/tags/"+tag {
			t.Fatalf("attestation is not pinned to the tag's ref: %q", args)
		}
	}
}

func TestParseArgs(t *testing.T) {
	tests := []struct {
		args []string
		want options
		err  bool
	}{
		{args: []string{"v1.0.0", "stable", "--out", "d"}, want: options{tag: "v1.0.0", channel: "stable", out: "d", feedBase: defaultFeedBase}},
		{args: []string{"--out", "d", "--first", "v1.0.0", "stable"}, want: options{tag: "v1.0.0", channel: "stable", out: "d", first: true, feedBase: defaultFeedBase}},
		{args: []string{"v1.0.0", "--out=d", "stable", "--feed-base", "https://h/"}, want: options{tag: "v1.0.0", channel: "stable", out: "d", feedBase: "https://h/"}},
		{args: []string{"v1.0.0", "stable"}, err: true},
		{args: []string{"v1.0.0", "--out", "d"}, err: true},
		{args: []string{"v1.0.0", "stable", "extra", "--out", "d"}, err: true},
		{args: []string{"v1.0.0", "stable", "--out", "d", "--key", "k"}, err: true},
	}
	for _, tc := range tests {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			got, err := parseArgs(tc.args)
			if (err != nil) != tc.err || (!tc.err && got != tc.want) {
				t.Fatalf("parseArgs = %+v, %v; want %+v, error %v", got, err, tc.want, tc.err)
			}
		})
	}
}

func checkLayout(t *testing.T, out string) {
	t.Helper()
	want := []string{
		"BUNDLE",
		"preview/", "preview/v1/", "preview/v1/desktop/", "preview/v1/desktop/alpha/",
		"preview/v1/desktop/alpha/linux-x64.json", "preview/v1/desktop/alpha/windows-x64.json",
		"release/", "release/checksums.txt", "release/release-evidence.json", "release/update-manifest.json",
		"summary.txt",
	}
	if got := tree(t, out); !slices.Equal(got, want) {
		t.Fatalf("bundle holds %q, want exactly %q", got, want)
	}
}

// tree lists everything under root, directories with a trailing slash and
// symlinks with "@".
func tree(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case d.Type()&os.ModeSymlink != 0:
			rel += "@"
		case d.IsDir():
			rel += "/"
		}
		if rel == "gh-calls" {
			return nil
		}
		names = append(names, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

func mkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(name) // #nosec G304 -- test fixture and bundle paths under t.TempDir.
	if err != nil {
		t.Fatal(err)
	}
	return data
}
