package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	checksumsFile = "checksums.txt"
	evidenceFile  = "release-evidence.json"
	manifestFile  = "update-manifest.json"
	// checksumsMaxBytes caps checksums.txt: a few dozen lines of 64 hex
	// digits and a file name.
	checksumsMaxBytes = 64 * 1024
)

// releaseFiles are exactly the files a bundle's release/ holds (the bundle
// layout of #2974), with the most each may weigh. #2897 adds the .deb.
var releaseFiles = map[string]int64{
	checksumsFile: checksumsMaxBytes,
	evidenceFile:  updateschema.ReleaseEvidenceMaxBytes,
	manifestFile:  updateschema.UpdateManifestMaxBytes,
}

// checksumLine is one sha256sum line, as release.yml writes checksums.txt.
var checksumLine = regexp.MustCompile(`^([a-f0-9]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)$`)

// verified is what the checks established, for the preview and the summary.
type verified struct {
	tag           string
	channel       updateschema.UpdateChannel
	checksumsSum  string
	evidenceSum   string
	manifestSum   string
	listing       map[string]string
	evidence      updateschema.ReleaseEvidenceV1
	manifest      updateschema.UpdateManifestV1
	live          map[updateschema.UpdatePlatform]liveFeed
	previews      map[updateschema.UpdatePlatform][]byte
	previewPaths  map[updateschema.UpdatePlatform]string
	previewSHA256 map[updateschema.UpdatePlatform]string
}

// prepare runs every check, in the order of #2974, and writes the bundle only
// if all of them pass. The cheap local checks (channel, tag grammar, feed
// base, --out) run before anything touches the network.
func prepare(ctx context.Context, opt options, d deps) (err error) {
	if !opt.channel.Valid() {
		return fmt.Errorf("channel %q is not alpha, beta or stable", opt.channel)
	}
	if !updateschema.ValidUpdateTag(opt.channel, opt.tag) {
		return fmt.Errorf("tag %q is not in the %s channel's grammar", opt.tag, opt.channel)
	}
	base, err := parseFeedBase(opt.feedBase)
	if err != nil {
		return err
	}
	b, err := openBundle(opt.out)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			b.abort()
		}
	}()

	if err := checkRelease(d.gh, opt.tag); err != nil {
		return err
	}
	files, err := downloadRelease(d.gh, b, opt.tag)
	if err != nil {
		return err
	}
	v := verified{tag: opt.tag, channel: opt.channel}
	for _, name := range slices.Sorted(maps.Keys(releaseFiles)) {
		if err := verifyAttestation(d.gh, opt.tag, b.stagedPath(releaseDir, name), name, digest(files[name])); err != nil {
			return err
		}
	}
	v.checksumsSum, v.evidenceSum, v.manifestSum = digest(files[checksumsFile]), digest(files[evidenceFile]), digest(files[manifestFile])

	if v.listing, err = parseChecksums(files[checksumsFile]); err != nil {
		return err
	}
	switch listed, ok := v.listing[manifestFile]; {
	case !ok:
		return fmt.Errorf("%s does not list %s", checksumsFile, manifestFile)
	case listed != v.manifestSum:
		return fmt.Errorf("%s SHA-256 %s does not match its %s line %s", manifestFile, v.manifestSum, checksumsFile, listed)
	}
	if v.evidence, err = checkEvidence(files[evidenceFile], opt.tag, v.checksumsSum, v.listing); err != nil {
		return err
	}
	if v.manifest, err = checkManifest(files[manifestFile], opt.tag, v.listing); err != nil {
		return err
	}
	if err := buildPreviews(ctx, &v, base, opt.first, d); err != nil {
		return err
	}
	if err := writeBundle(b, &v); err != nil {
		return err
	}
	if err := b.commit(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(d.stdout, "Prepared %s for %s in %s (unsigned; update-sign derives what it signs)\nSHA-256 of checksums.txt: %s\n",
		opt.tag, opt.channel, opt.out, v.checksumsSum)
	return err
}

// checkRelease refuses a draft, a release GitHub does not report as
// immutable (decision 10 on #2901) and a tag gh resolves to another release.
func checkRelease(gh runner, tag string) error {
	data, err := gh.command("release", "view", tag, "--repo", releaseRepo, "--json", "tagName,isDraft,isImmutable")
	if err != nil {
		return fmt.Errorf("release %s: %w", tag, err)
	}
	var rel struct {
		TagName     string `json:"tagName"`
		IsDraft     *bool  `json:"isDraft"`
		IsImmutable *bool  `json:"isImmutable"`
	}
	if err := json.Unmarshal(data, &rel); err != nil {
		return fmt.Errorf("release %s: gh returned invalid JSON: %w", tag, err)
	}
	switch {
	case rel.TagName != tag:
		return fmt.Errorf("release %s: gh reported the release of tag %q", tag, rel.TagName)
	case rel.IsDraft == nil || *rel.IsDraft:
		return fmt.Errorf("release %s is a draft (or its draft state is unknown); only a published release is prepared", tag)
	case rel.IsImmutable == nil || !*rel.IsImmutable:
		return fmt.Errorf("release %s is not immutable on GitHub; only an immutable release is prepared", tag)
	}
	return nil
}

// downloadRelease downloads exactly the release files into the staging
// release/ directory, then refuses anything else found there, and anything
// that is not a regular file, before reading each with its cap.
func downloadRelease(gh runner, b *bundle, tag string) (map[string][]byte, error) {
	args := []string{"release", "download", tag, "--repo", releaseRepo, "--dir", b.stagedPath(releaseDir)}
	for _, name := range slices.Sorted(maps.Keys(releaseFiles)) {
		args = append(args, "--pattern", name)
	}
	if _, err := gh.command(args...); err != nil {
		return nil, fmt.Errorf("release %s: %w", tag, err)
	}
	return b.readRelease()
}

// attestationArgs is the one gh attestation verify invocation: the
// repository, the signer workflow and the tag's ref are all pinned, and an
// attestation made on a self-hosted runner is refused (release.yml uses
// GitHub-hosted runners only).
func attestationArgs(path, tag string) []string {
	return []string{"attestation", "verify", path,
		"--repo", releaseRepo,
		"--signer-workflow", signerWorkflow,
		"--source-ref", "refs/tags/" + tag,
		"--deny-self-hosted-runners",
		"--format", "json"}
}

// signerURI is the exact certificate build signer URI of a release.yml run
// for tag.
func signerURI(tag string) string {
	return "https://github.com/" + signerWorkflow + "@refs/tags/" + tag
}

// verifyAttestation runs gh attestation verify with pinned flags and then
// requires a verified subject naming this file with the SHA-256 of the exact
// bytes read, so gh's verdict is about the bytes that go into the bundle.
func verifyAttestation(gh runner, tag, path, name, sum string) error {
	data, err := gh.command(attestationArgs(path, tag)...)
	if err != nil {
		return fmt.Errorf("attestation of %s for %s: %w", name, tag, err)
	}
	var results []struct {
		VerificationResult struct {
			Statement struct {
				Subject []struct {
					Name   string            `json:"name"`
					Digest map[string]string `json:"digest"`
				} `json:"subject"`
			} `json:"statement"`
			Signature struct {
				Certificate struct {
					BuildSignerURI string `json:"buildSignerURI"`
				} `json:"certificate"`
			} `json:"signature"`
		} `json:"verificationResult"`
	}
	if err := json.Unmarshal(data, &results); err != nil {
		return fmt.Errorf("attestation of %s for %s: gh returned invalid JSON: %w", name, tag, err)
	}
	// gh matches --signer-workflow as an unanchored prefix, so a workflow
	// named release.yml-other.yml would pass it; the certificate's signer
	// URI is compared exactly, workflow path and tag ref together.
	signer := signerURI(tag)
	matched := false
	for _, r := range results {
		for _, s := range r.VerificationResult.Statement.Subject {
			if s.Name != name || s.Digest["sha256"] != sum {
				continue
			}
			matched = true
			if r.VerificationResult.Signature.Certificate.BuildSignerURI == signer {
				return nil
			}
		}
	}
	if matched {
		return fmt.Errorf("attestation of %s for %s: not signed by %s", name, tag, signer)
	}
	return fmt.Errorf("attestation of %s for %s: no verified subject has its name and SHA-256 %s", name, tag, sum)
}

// parseChecksums reads checksums.txt: sha256sum lines, each name once, never
// checksums.txt or release-evidence.json themselves (those are bound by
// their own attestations and by candidate_sha256).
func parseChecksums(contents []byte) (map[string]string, error) {
	if len(contents) == 0 || !bytes.HasSuffix(contents, []byte("\n")) {
		return nil, fmt.Errorf("%s is empty or does not end in a newline", checksumsFile)
	}
	sums := make(map[string]string)
	for i, line := range strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n") {
		fields := checksumLine.FindStringSubmatch(line)
		if fields == nil {
			return nil, fmt.Errorf("%s line %d is not a SHA-256 and a file name", checksumsFile, i+1)
		}
		sum, name := fields[1], fields[2]
		if _, dup := sums[name]; dup || name == checksumsFile || name == evidenceFile {
			return nil, fmt.Errorf("%s lists %q twice or lists itself or %s", checksumsFile, name, evidenceFile)
		}
		sums[name] = sum
	}
	return sums, nil
}

// checkEvidence requires the release-evidence v1 base record for this tag,
// bound to this checksums.txt, from the release run's first attempt, with
// every required CI result passing and the same asset list as checksums.txt.
func checkEvidence(data []byte, tag, checksumsSum string, listing map[string]string) (updateschema.ReleaseEvidenceV1, error) {
	doc, err := updateschema.ParseReleaseEvidenceV1(data)
	if err != nil {
		return doc, fmt.Errorf("%s: %w", evidenceFile, err)
	}
	switch {
	case doc.Kind != "base" || doc.Base == nil:
		return doc, fmt.Errorf("%s is a %q record, not the base record", evidenceFile, doc.Kind)
	case doc.Tag != tag:
		return doc, fmt.Errorf("%s is for %s, not %s", evidenceFile, doc.Tag, tag)
	case doc.CandidateSHA256 != checksumsSum:
		return doc, fmt.Errorf("%s candidate_sha256 %s is not the SHA-256 of %s (%s)", evidenceFile, doc.CandidateSHA256, checksumsFile, checksumsSum)
	case doc.Base.CI.RunAttempt != 1:
		return doc, fmt.Errorf("%s comes from run attempt %d; a re-run release is refused", evidenceFile, doc.Base.CI.RunAttempt)
	}
	for _, gate := range updateschema.ReleaseEvidenceGateNames() {
		if job, ok := doc.Base.CI.Results[gate]; !ok || job.Conclusion != "success" {
			return doc, fmt.Errorf("%s: required CI result %q did not pass", evidenceFile, gate)
		}
	}
	if !maps.Equal(doc.Base.Assets, listing) {
		return doc, fmt.Errorf("%s assets differ from %s", evidenceFile, checksumsFile)
	}
	return doc, nil
}

// checkManifest strictly parses update-manifest.json (its hash already
// matched checksums.txt) and requires it to be this tag's, with every
// platform's asset listed in checksums.txt under the same SHA-256.
func checkManifest(data []byte, tag string, listing map[string]string) (updateschema.UpdateManifestV1, error) {
	m, err := updateschema.ParseUpdateManifestV1(data)
	if err != nil {
		return m, err
	}
	if m.Tag != tag {
		return m, fmt.Errorf("%s is for %s, not %s", manifestFile, m.Tag, tag)
	}
	for _, p := range m.Platforms {
		listed, ok := listing[p.Asset]
		if !ok {
			return m, fmt.Errorf("%s asset %s is not in %s", p.Platform, p.Asset, checksumsFile)
		}
		if listed != p.SHA256 {
			return m, fmt.Errorf("%s asset %s: %s says %s, %s says %s", p.Platform, p.Asset, manifestFile, p.SHA256, checksumsFile, listed)
		}
	}
	return m, nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

var errNoFeed = errors.New("no feed published")
