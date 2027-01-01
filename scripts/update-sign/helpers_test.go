package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// Test keys: throwaway Ed25519 keys derived at test time from fixed labels,
// so runs are deterministic. They are public test material, never trusted
// outside these tests; no key file is committed.
const testPassphrase = "TEST-ONLY passphrase, never real"

func testKey(label string) ed25519.PrivateKey {
	seed := sha256.Sum256([]byte("update-sign TEST-ONLY key, never trusted: " + label))
	return ed25519.NewKeyFromSeed(seed[:])
}

var (
	keyA = testKey("A")
	keyB = testKey("B")
	keyC = testKey("C, not committed")
)

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

func trustedOf(keys ...ed25519.PrivateKey) map[string]ed25519.PublicKey {
	m := map[string]ed25519.PublicKey{}
	for _, k := range keys {
		m[updateschema.UpdateKeyID(pubOf(k))] = pubOf(k)
	}
	return m
}

// scryptSlots bounds the tests' concurrent key derivations: each is scrypt
// at the real minimum, 1 GiB and about 2 s. Tests that open a key file run
// in parallel, holding a slot. scryptSlotCount reduces concurrency under
// the race detector, whose memory overhead would otherwise multiply the
// 1 GiB cost of simultaneous derivations.
var scryptSlots = make(chan struct{}, scryptSlotCount)

// heavy marks a leaf test that opens a key file: parallel, within a slot.
func heavy(t *testing.T) {
	t.Helper()
	t.Parallel()
	scryptSlots <- struct{}{}
	t.Cleanup(func() { <-scryptSlots })
}

// sealed key files are expensive (scrypt at the real minimum), so each is
// made once per test binary.
var (
	sealedMu sync.Mutex
	sealed   = map[string][]byte{}
)

func sealedKey(t *testing.T, k ed25519.PrivateKey) []byte {
	t.Helper()
	sealedMu.Lock()
	defer sealedMu.Unlock()
	id := updateschema.UpdateKeyID(pubOf(k))
	if data, ok := sealed[id]; ok {
		return bytes.Clone(data)
	}
	data, err := sealKeyFile(k, []byte(testPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	sealed[id] = data
	return bytes.Clone(data)
}

func writeKeyFile(t *testing.T, dir string, k ed25519.PrivateKey) string {
	t.Helper()
	path := filepath.Join(dir, "TEST-KEY-"+updateschema.UpdateKeyID(pubOf(k))+".key")
	if err := os.WriteFile(path, sealedKey(t, k), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The fixed clock every test signs at.
var testNow = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func hexOf(label string) string {
	sum := sha256.Sum256([]byte(label))
	return fmt.Sprintf("%x", sum)
}

func assetName(platform updateschema.UpdatePlatform, tag string) string {
	v := strings.TrimPrefix(tag, "v")
	switch platform {
	case updateschema.UpdatePlatformLinuxX64:
		return "conch-desktop_" + strings.Replace(v, "-", ".", 1) + "_amd64.deb"
	case updateschema.UpdatePlatformWindowsX64:
		return "Conch-" + v + "-setup.exe"
	}
	return "Conch-" + v + "-arm64.zip"
}

func feedRelease(platform updateschema.UpdatePlatform, tag string) updateschema.UpdateFeedReleaseV1 {
	v := strings.TrimPrefix(tag, "v")
	r := updateschema.UpdateFeedReleaseV1{
		Tag: tag, AppVersion: v, HelperVersion: v, Asset: assetName(platform, tag),
		SHA256: hexOf("asset " + string(platform) + tag), Size: 100_000_000,
		Servers: []string{tag}, ReleaseEvidenceSHA256: hexOf("evidence " + tag),
	}
	if platform == updateschema.UpdatePlatformLinuxX64 {
		r.DebianVersion = updateschema.UpdateDebianVersion(v)
	}
	return r
}

// alphaTags returns v0.1.0-alpha.<from> … alpha.<to>, newest first.
func alphaTags(from, to int) []string {
	var tags []string
	for n := to; n >= from; n-- {
		tags = append(tags, fmt.Sprintf("v0.1.0-alpha.%d", n))
	}
	return tags
}

// seedLedger writes a ledger feed for platform, signed with signers.
func seedLedger(t *testing.T, ledgerDir string, platform updateschema.UpdatePlatform, tags []string, issued string, signers ...ed25519.PrivateKey) {
	t.Helper()
	feed := updateschema.UpdateFeedV1{
		Type: updateschema.UpdateFeedTypeFeed, Version: 1, Component: updateschema.UpdateComponentDesktop,
		Channel: updateschema.UpdateChannelAlpha, Platform: platform, IssuedAt: issued,
		ExpiresAt: mustTime(t, issued).Add(feedLifetime).Format(timeLayout),
		Releases:  []updateschema.UpdateFeedReleaseV1{},
	}
	for _, tag := range tags {
		feed.Releases = append(feed.Releases, feedRelease(platform, tag))
	}
	data, err := encodeFeed(feed)
	if err != nil {
		t.Fatal(err)
	}
	pl := plan{platform: platform, feed: feed, bytes: data}
	sigs, err := signFeed(pl, signers, trustedOf(signers...))
	if err != nil {
		t.Fatal(err)
	}
	highWater := ""
	if len(tags) > 0 {
		highWater = tags[0]
	}
	if err := (ledger{root: ledgerDir}).write(updateschema.UpdateChannelAlpha, platform, data, sigs, highWater); err != nil {
		t.Fatal(err)
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.Parse(timeLayout, s)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// bundleSpec describes a test bundle; mutate hooks change it before or
// after the files are written.
type bundleSpec struct {
	tag     string
	channel string
	// platforms the manifest lists.
	platforms []updateschema.UpdatePlatform
}

type fixture struct {
	t                         *testing.T
	root, bundle, ledger, out string
	keysDir, work             string
	tag                       string
	newFeed                   bool // pass --new-feed
	manifest                  updateschema.UpdateManifestV1
	checksums                 []byte
	evidence                  []byte
}

func newFixture(t *testing.T, spec bundleSpec) *fixture {
	t.Helper()
	if spec.tag == "" {
		spec.tag = "v0.1.0-alpha.33"
	}
	if spec.channel == "" {
		spec.channel = "alpha"
	}
	if spec.platforms == nil {
		spec.platforms = []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformWindowsX64}
	}
	root := t.TempDir()
	f := &fixture{
		t: t, root: root, tag: spec.tag,
		bundle: filepath.Join(root, "bundle"), ledger: filepath.Join(root, "ledger"),
		out: filepath.Join(root, "signed"), keysDir: filepath.Join(root, "keys"), work: filepath.Join(root, "work"),
	}
	for _, d := range []string{f.bundle, filepath.Join(f.bundle, releaseDir), f.ledger, f.keysDir, f.work} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	v := strings.TrimPrefix(spec.tag, "v")
	f.manifest = updateschema.UpdateManifestV1{Type: updateschema.UpdateManifestTypeManifest, Version: 1, Tag: spec.tag}
	for _, p := range spec.platforms {
		r := feedRelease(p, spec.tag)
		f.manifest.Platforms = append(f.manifest.Platforms, updateschema.UpdateManifestPlatformV1{
			Platform: p, Asset: r.Asset, SHA256: r.SHA256, Size: 123_456_789 + int64(len(p)),
			AppVersion: v, HelperVersion: v, DebianVersion: r.DebianVersion,
			Servers: []string{"v0.1.0-alpha.32", spec.tag},
		})
	}
	f.writeFile(bundleFile, []byte(fmt.Sprintf("conch-update-bundle 1 %s %s\n", spec.tag, spec.channel)))
	f.writeFile(summaryFile, []byte("human-readable, never read by update-sign\n"))
	f.writeRelease(f.manifestBytes(), nil)
	return f
}

func (f *fixture) manifestBytes() []byte {
	data, err := json.MarshalIndent(f.manifest, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	return append(data, '\n')
}

// writeRelease writes release/: the manifest, a checksums.txt over it, the
// assets and one other file, and a matching release-evidence.json. edit, if
// set, changes the checksums map before it is written.
func (f *fixture) writeRelease(manifest []byte, edit func(sums map[string]string)) {
	f.t.Helper()
	sums := map[string]string{
		manifestFile:                       fmt.Sprintf("%x", sha256.Sum256(manifest)),
		"conchd_" + f.tag + "_linux_amd64": hexOf("conchd " + f.tag),
	}
	for _, p := range f.manifest.Platforms {
		sums[p.Asset] = p.SHA256
	}
	if edit != nil {
		edit(sums)
	}
	names := make([]string, 0, len(sums))
	for n := range sums {
		names = append(names, n)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		fmt.Fprintf(&b, "%s  %s\n", sums[n], n)
	}
	f.checksums = []byte(b.String())
	f.evidence = f.evidenceFor(sums, f.checksums)
	f.writeFile(filepath.Join(releaseDir, manifestFile), manifest)
	f.writeFile(filepath.Join(releaseDir, checksumsFile), f.checksums)
	f.writeFile(filepath.Join(releaseDir, evidenceFile), f.evidence)
}

func (f *fixture) evidenceFor(assets map[string]string, checksums []byte) []byte {
	results := map[string]updateschema.ReleaseEvidenceJobV1{}
	for i, name := range (updateschema.ReleaseEvidenceV1{Tag: f.tag}).GateNames() {
		results[name] = updateschema.ReleaseEvidenceJobV1{JobID: int64(200 + i), Conclusion: "success"}
	}
	doc := updateschema.ReleaseEvidenceV1{
		Type: updateschema.ReleaseEvidenceType, Version: updateschema.ReleaseEvidenceVersion, Kind: "base", Tag: f.tag,
		CandidateSHA256: fmt.Sprintf("%x", sha256.Sum256(checksums)),
		Base: &updateschema.ReleaseEvidenceBaseV1{
			Commit: strings.Repeat("a", 40), Assets: assets,
			CI: updateschema.ReleaseEvidenceCIV1{RunID: 100, RunAttempt: 1, Results: results},
		},
	}
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		f.t.Fatal(err)
	}
	return append(data, '\n')
}

// writeFile replaces a file under the bundle.
func (f *fixture) writeFile(rel string, data []byte) {
	f.t.Helper()
	path := filepath.Join(f.bundle, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	_ = os.Remove(path)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// env returns a test env: fixed clock, the given trusted keys, input as
// scripted lines.
func (f *fixture) env(out *bytes.Buffer, input string, trusted map[string]ed25519.PublicKey) env {
	return env{
		con:     console{in: strings.NewReader(input), out: out},
		now:     func() time.Time { return testNow },
		trusted: func() (map[string]ed25519.PublicKey, error) { return trusted, nil },
		tempDir: f.work,
	}
}

// sign runs "sign" on the fixture's bundle with the given keys, typing the
// tag and the test passphrase.
func (f *fixture) sign(keys ...ed25519.PrivateKey) (string, error) {
	f.t.Helper()
	args := []string{"sign", "--ledger", f.ledger, "--out", f.out}
	if f.newFeed {
		args = append(args, "--new-feed")
	}
	input := f.tag + "\n"
	for _, k := range keys {
		args = append(args, "--key", writeKeyFile(f.t, f.keysDir, k))
		input += testPassphrase + "\n"
	}
	args = append(args, f.bundle)
	var out bytes.Buffer
	err := run(args, f.env(&out, input, trustedOf(keyA, keyB)))
	return out.String(), err
}

// feedFiles is tree without the ledger's high-water tag files: what the
// signed output and the ledger hold in common.
func feedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := tree(t, dir)
	for name := range files {
		if strings.HasSuffix(name, ".tag") {
			delete(files, name)
		}
	}
	return files
}

// tree returns every regular file under dir, by relative path.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 G122 -- test temp directory.
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		files[rel] = string(data)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return files
}

func readFeed(t *testing.T, dir string, platform updateschema.UpdatePlatform, keys map[string]ed25519.PublicKey) updateschema.UpdateFeedV1 {
	t.Helper()
	parts, err := feedParts(updateschema.UpdateChannelAlpha, platform)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(append([]string{dir}, parts...)...)
	feedBytes, err := os.ReadFile(path) // #nosec G304 -- test temp directory.
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := os.ReadFile(path + ".sigs") // #nosec G304 -- test temp directory.
	if err != nil {
		t.Fatal(err)
	}
	feed, err := updateschema.VerifyAndParseUpdateFeedV1(feedBytes, sigs, keys, updateschema.UpdateChannelAlpha, platform)
	if err != nil {
		t.Fatalf("%s does not verify: %v", path, err)
	}
	return feed
}
