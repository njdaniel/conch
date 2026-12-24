package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// The bundle layout (issue #2975, shared with update-prepare and
// update-publish).
const (
	bundleFile    = "BUNDLE"
	bundleMagic   = "conch-update-bundle"
	bundleVersion = "1"
	releaseDir    = "release"
	previewDir    = "preview"
	summaryFile   = "summary.txt"
	checksumsFile = "checksums.txt"
	manifestFile  = "update-manifest.json"
	evidenceFile  = "release-evidence.json"
	bundleMaxLine = 256
)

// release is everything update-sign takes from a bundle, after every check.
// Nothing else in the bundle reaches a signed byte.
type release struct {
	tag     string
	channel updateschema.UpdateChannel
	// checksumsSHA256 is the SHA-256 of the exact checksums.txt, which Nick
	// compares with candidate_sha256 on the public release page.
	checksumsSHA256 string
	// evidenceSHA256 is the SHA-256 of the exact release-evidence.json.
	evidenceSHA256 string
	// checksums is checksums.txt, by asset name.
	checksums map[string]string
	manifest  updateschema.UpdateManifestV1
}

// loadBundle reads and checks a bundle. Each input is copied into priv
// first (refusing symlinks and non-regular files) and only the copy is read.
//
//   - BUNDLE names the tag and channel; the tag must be in the channel's
//     grammar.
//   - update-manifest.json's own line in checksums.txt must match the copy's
//     SHA-256 before the manifest is parsed; its tag must be the bundle's,
//     and every asset it lists must be in checksums.txt with the same
//     SHA-256.
//   - release-evidence.json is not listed in checksums.txt (release.yml
//     writes it after, over checksums.txt). It is bound the other way: it
//     must be the base record for this tag, its candidate_sha256 must be the
//     SHA-256 of this checksums.txt, and its asset list must equal
//     checksums.txt's.
//   - Anything else in the bundle root or release/ is refused, so no file
//     can be slipped in unnoticed. summary.txt is never read.
func loadBundle(root string, priv *privateDir) (release, error) {
	var rel release
	if err := checkBundleEntries(root); err != nil {
		return rel, err
	}

	line, err := priv.copyIn(root, []string{bundleFile}, "BUNDLE", bundleMaxLine)
	if err != nil {
		return rel, err
	}
	fields := strings.Split(strings.TrimSuffix(string(line), "\n"), " ")
	if !strings.HasSuffix(string(line), "\n") || strings.Count(string(line), "\n") != 1 ||
		len(fields) != 4 || fields[0] != bundleMagic || fields[1] != bundleVersion {
		return rel, fmt.Errorf("%s is not one line %q", bundleFile, bundleMagic+" "+bundleVersion+" <tag> <channel>")
	}
	rel.tag, rel.channel = fields[2], updateschema.UpdateChannel(fields[3])
	if !rel.channel.Valid() {
		return rel, fmt.Errorf("%s names unknown channel %q", bundleFile, fields[3])
	}
	if !updateschema.ValidUpdateTag(rel.channel, rel.tag) {
		return rel, fmt.Errorf("tag %q is not a %s release tag (design §3.7)", rel.tag, rel.channel)
	}

	sums, err := priv.copyIn(root, []string{releaseDir, checksumsFile}, checksumsFile, checksumsMaxBytes)
	if err != nil {
		return rel, err
	}
	rel.checksumsSHA256 = sha256Hex(sums)
	if rel.checksums, err = parseChecksums(sums); err != nil {
		return rel, err
	}

	manifestBytes, err := priv.copyIn(root, []string{releaseDir, manifestFile}, manifestFile, updateschema.UpdateManifestMaxBytes)
	if err != nil {
		return rel, err
	}
	want, ok := rel.checksums[manifestFile]
	if !ok {
		return rel, fmt.Errorf("%s has no line for %s; refused before reading it", checksumsFile, manifestFile)
	}
	if got := sha256Hex(manifestBytes); got != want {
		return rel, fmt.Errorf("%s SHA-256 %s does not match %s (%s); refused before reading it", manifestFile, got, checksumsFile, want)
	}
	if rel.manifest, err = updateschema.ParseUpdateManifestV1(manifestBytes); err != nil {
		return rel, err
	}
	if rel.manifest.Tag != rel.tag {
		return rel, fmt.Errorf("%s is for %s, not the bundle's %s", manifestFile, rel.manifest.Tag, rel.tag)
	}
	for _, p := range rel.manifest.Platforms {
		sum, ok := rel.checksums[p.Asset]
		if !ok {
			return rel, fmt.Errorf("%s asset %s is not in %s", p.Platform, p.Asset, checksumsFile)
		}
		if sum != p.SHA256 {
			return rel, fmt.Errorf("%s asset %s: %s says %s, %s says %s", p.Platform, p.Asset, manifestFile, p.SHA256, checksumsFile, sum)
		}
	}

	evidenceBytes, err := priv.copyIn(root, []string{releaseDir, evidenceFile}, evidenceFile, updateschema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return rel, err
	}
	evidence, err := updateschema.ParseReleaseEvidenceV1(evidenceBytes)
	if err != nil {
		return rel, fmt.Errorf("%s: %w", evidenceFile, err)
	}
	if evidence.Kind != "base" || evidence.Tag != rel.tag {
		return rel, fmt.Errorf("%s is not the base record for %s", evidenceFile, rel.tag)
	}
	if evidence.CandidateSHA256 != rel.checksumsSHA256 {
		return rel, fmt.Errorf("%s candidate_sha256 %s is not the SHA-256 of %s (%s)", evidenceFile, evidence.CandidateSHA256, checksumsFile, rel.checksumsSHA256)
	}
	if !maps.Equal(evidence.Base.Assets, rel.checksums) {
		return rel, fmt.Errorf("%s assets differ from %s", evidenceFile, checksumsFile)
	}
	rel.evidenceSHA256 = sha256Hex(evidenceBytes)
	return rel, nil
}

// checkBundleEntries refuses a bundle whose root or release/ holds anything
// but the layout's entries, or holds one of the wrong kind.
func checkBundleEntries(root string) error {
	if err := lstatDir(root); err != nil {
		return err
	}
	allowed := map[string]bool{bundleFile: false, releaseDir: true, previewDir: true, summaryFile: false}
	if err := checkEntries(root, allowed); err != nil {
		return err
	}
	return checkEntries(filepath.Join(root, releaseDir), map[string]bool{checksumsFile: false, manifestFile: false, evidenceFile: false})
}

// checkEntries lists dir (which must be a real directory) and refuses any
// entry not in allowed, or whose kind (true: directory, false: regular file)
// differs. Symlinks are never either.
func checkEntries(dir string, allowed map[string]bool) error {
	if err := lstatDir(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		isDir, ok := allowed[e.Name()]
		if !ok {
			return fmt.Errorf("%s: unexpected entry %q; refused (the bundle layout allows only %s)", dir, e.Name(), strings.Join(sortedKeys(allowed), ", "))
		}
		t := e.Type()
		if isDir && !t.IsDir() || !isDir && !t.IsRegular() {
			return errors.New(filepath.Join(dir, e.Name()) + " is a symbolic link or the wrong kind of file; refused")
		}
	}
	return nil
}

func sortedKeys(m map[string]bool) []string {
	return slices.Sorted(maps.Keys(m))
}
