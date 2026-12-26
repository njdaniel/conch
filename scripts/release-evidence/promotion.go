package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const migrationLock = "internal/server/store/migrations.lock"

var checksumLine = regexp.MustCompile(`^([a-f0-9]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)$`)

func checkPromotion(ctx context.Context, tag string, out io.Writer) error {
	work, err := os.MkdirTemp("", "conch-release-evidence-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(work) }()
	repo := filepath.Join(work, "repo")
	if err := os.Mkdir(repo, 0o700); err != nil {
		return err
	}
	git, main, fetchedAt, err := fetchMain(ctx, repo)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Fetched main %s\n", main); err != nil {
		return err
	}
	firstParents, err := mainFirstParents(git, main)
	if err != nil {
		return err
	}
	history, err := readReviewHistory(git, main)
	if err != nil {
		return err
	}
	records, err := reviewedRecords(git, main, tag, history[tag], fetchedAt, out)
	if err != nil {
		return err
	}

	gh := releaseClient(ctx, work)
	base, baseHash, attestations, err := downloadBase(gh, tag, work)
	if err != nil {
		return err
	}
	if err := verifyBaseCommit(git, firstParents, base, attestations); err != nil {
		return err
	}
	commit := base.Base.Commit

	latest := make(map[string]schema.ReleaseEvidenceV1)
	prev := baseHash
	for _, r := range records {
		if r.doc.CandidateSHA256 != base.CandidateSHA256 || r.doc.Prev != prev {
			return fmt.Errorf("%q has a broken chain link or wrong candidate digest", r.file)
		}
		prev = r.digest
		latest[r.doc.Kind] = r.doc
		if err := verifyDeploymentExecutable(r.record, base); err != nil {
			return err
		}
	}

	matrix, smoke, migration := latest["matrix"].Matrix, latest["smoke"].Smoke, latest["migration"].Migration
	if matrix == nil || smoke == nil || migration == nil {
		return fmt.Errorf("required matrix, staging smoke or migration evidence is missing")
	}
	if err := verifySmoke(smoke, migration); err != nil {
		return err
	}
	previous, published, err := previousReleases(gh, tag)
	if err != nil {
		return err
	}
	review, err := productionBaselines(git, gh, main, firstParents, tag, work, records, history, fetchedAt, out)
	if err != nil {
		return err
	}
	if err := verifyMigration(git, gh, firstParents, commit, records, migration, review); err != nil {
		return err
	}
	if err := verifyMatrix(gh, out, work, tag, commit, previous, published, matrix.RunID, base.Base.Assets); err != nil {
		return err
	}
	desktop := "conch-desktop_" + strings.ReplaceAll(strings.TrimPrefix(tag, "v"), "-", ".") + "_amd64.deb"
	if _, ok := base.Base.Assets[desktop]; !ok {
		return fmt.Errorf("matching published desktop %s is missing from checksums.txt", desktop)
	}
	for _, asset := range []string{desktop, "conch_" + tag + "_linux_amd64", "conchd_" + tag + "_linux_amd64"} {
		if err := downloadAssets(gh, tag, work, asset); err != nil {
			return err
		}
		if _, _, err := verifyAsset(gh, tag, filepath.Join(work, asset), base.Base.Assets[asset]); err != nil {
			return err
		}
	}

	for _, instance := range slices.Sorted(maps.Keys(review.baselines)) {
		b := review.baselines[instance]
		if _, err := fmt.Fprintf(out, "Production baseline for %s: %s (%s, kind %s)\n", instance, b.tag, b.file, b.kind); err != nil {
			return err
		}
	}
	retiredNames := strings.Join(review.retired, ", ")
	if retiredNames == "" {
		retiredNames = "(none)"
	}
	if _, err := fmt.Fprintf(out, "Retired production instances: %s\n", retiredNames); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "CI run %d attempt %d passed all required jobs\n"+
		"Staging smoke passed. Previous desktop exact-tag refusal is expected until #2147 step 3b.\n"+
		"Migration %s from %s. Matching published desktop %s verified.\n"+
		"Verified %d reviewed records, chain tip %s\n"+
		"Verified candidate %s checksums.txt SHA-256 %s\n",
		base.Base.CI.RunID, base.Base.CI.RunAttempt, migration.Result, migration.PreviousTag, desktop,
		len(records), prev, tag, base.CandidateSHA256)
	return err
}

func downloadAssets(gh runner, tag, dir string, names ...string) error {
	args := []string{"release", "download", tag, "--repo", releaseRepo, "--dir", dir}
	for _, name := range names {
		args = append(args, "--pattern", name)
	}
	_, err := gh.command(args...)
	return err
}

func downloadBase(gh runner, tag, dir string) (schema.ReleaseEvidenceV1, string, []assetAttestation, error) {
	if err := downloadAssets(gh, tag, dir, baseFile, checksumsFile); err != nil {
		return schema.ReleaseEvidenceV1{}, "", nil, err
	}
	doc, baseHash, attestations, err := readAttestedBase(gh, tag, dir, "")
	if err != nil {
		return doc, "", nil, err
	}
	if _, _, err := verifyAsset(gh, tag, filepath.Join(dir, checksumsFile), doc.CandidateSHA256); err != nil {
		return doc, "", nil, err
	}
	return doc, baseHash, attestations, checkBaseManifest(dir, doc)
}

type publishedRoot struct {
	base             schema.ReleaseEvidenceV1
	baseAttestations []assetAttestation
	seedAttestations []assetAttestation
}

func downloadAttestedChecksums(gh runner, tag, dir, want string) (string, []assetAttestation, error) {
	if err := downloadAssets(gh, tag, dir, checksumsFile); err != nil {
		return "", nil, err
	}
	return verifyAsset(gh, tag, filepath.Join(dir, checksumsFile), want)
}

// Call after validating the chain, which forbids mixing seeds and other kinds.
func verifyPublishedRoot(gh runner, tag, dir string, first record) (publishedRoot, error) {
	var root publishedRoot
	manifest, attestations, err := downloadAttestedChecksums(gh, tag, dir, first.doc.CandidateSHA256)
	if err != nil {
		return root, err
	}
	// release.yml attests dist/* in one statement. An edited asset list
	// cannot add or remove the base from the attested checksum's subjects.
	var baseHash string
	for _, attestation := range attestations {
		for _, subject := range attestation.Statement.Subject {
			if subject.Name != baseFile {
				continue
			}
			hash := subject.Digest["sha256"]
			if hash == "" || (baseHash != "" && hash != baseHash) {
				return root, fmt.Errorf("attestation for %s has an invalid or conflicting %s digest", checksumsFile, baseFile)
			}
			baseHash = hash
		}
	}
	if baseHash == "" {
		if first.doc.Baseline == nil {
			return root, fmt.Errorf("%q: release %s allows only baseline records without an attested %s", first.file, tag, baseFile)
		}
		var release struct {
			TagName string `json:"tagName"`
		}
		if err := gh.json(&release, "release", "view", tag, "--repo", releaseRepo, "--json", "tagName"); err != nil {
			return root, fmt.Errorf("release metadata for %s: %w", tag, err)
		}
		if release.TagName != tag {
			return root, fmt.Errorf("seed release %s has missing or mismatched release metadata", tag)
		}
		root.seedAttestations = attestations
		return root, nil
	}
	if first.doc.Baseline != nil {
		return root, fmt.Errorf("cannot seed %s: the release has attested %s", tag, baseFile)
	}
	if err := downloadAssets(gh, tag, dir, baseFile); err != nil {
		return root, err
	}
	root.base, _, root.baseAttestations, err = readAttestedBase(gh, tag, dir, baseHash)
	if err != nil {
		return root, err
	}
	if root.base.CandidateSHA256 != manifest || first.doc.Prev != baseHash {
		return root, fmt.Errorf("%q has a broken chain link or wrong candidate digest for the attested base", first.file)
	}
	return root, checkBaseManifest(dir, root.base)
}

func readAttestedBase(gh runner, tag, dir, want string) (schema.ReleaseEvidenceV1, string, []assetAttestation, error) {
	var doc schema.ReleaseEvidenceV1
	base := filepath.Join(dir, baseFile)
	baseHash, attestations, err := verifyAsset(gh, tag, base, want)
	if err != nil {
		return doc, "", nil, err
	}
	contents, err := readLimited(base, schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return doc, "", nil, err
	}
	doc, err = schema.ParseReleaseEvidenceV1(contents)
	if err != nil {
		return doc, "", nil, err
	}
	if doc.Kind != "base" || doc.Tag != tag {
		return doc, "", nil, fmt.Errorf("release evidence base document tag or kind does not match %s", tag)
	}
	return doc, baseHash, attestations, nil
}

func checkBaseManifest(dir string, doc schema.ReleaseEvidenceV1) error {
	contents, err := readLimited(filepath.Join(dir, checksumsFile), schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return err
	}
	listing, err := parseChecksums(contents)
	if err != nil {
		return err
	}
	if !maps.Equal(doc.Base.Assets, listing) {
		return fmt.Errorf("release evidence assets differ from checksums.txt")
	}
	return nil
}

// mainFirstParents loads the freshly fetched main's history once per promotion
// or hygiene check. All tag checks use that same snapshot.
func mainFirstParents(git runner, main string) (map[string]bool, error) {
	list, err := git.command("rev-list", "--first-parent", main)
	if err != nil {
		return nil, err
	}
	commits := make(map[string]bool)
	for commit := range strings.FieldsSeq(string(list)) {
		commits[commit] = true
	}
	return commits, nil
}

func verifyBaseCommit(git runner, firstParents map[string]bool, base schema.ReleaseEvidenceV1, attestations []assetAttestation) error {
	commit, err := verifyTagOnMain(git, firstParents, base.Tag)
	if err != nil {
		return err
	}
	if commit != base.Base.Commit {
		return fmt.Errorf("attested base commit does not match tag %s", base.Tag)
	}
	return verifyAttestedSourceCommit(base.Tag, commit, attestations)
}

func verifyDeploymentExecutable(r record, base schema.ReleaseEvidenceV1) error {
	// The base's manifest describes this release. A rollback names a different destination.
	if d := r.doc.Deployment; d != nil && d.ToTag == base.Tag &&
		d.ExecutableSHA256 != base.Base.Assets["conchd_"+base.Tag+"_linux_amd64"] &&
		d.ExecutableSHA256 != base.Base.Assets["conchd_"+base.Tag+"_linux_arm64"] {
		return fmt.Errorf("%q executable SHA-256 does not match a conchd for %s", r.file, base.Tag)
	}
	return nil
}

func verifyTagOnMain(git runner, firstParents map[string]bool, tag string) (string, error) {
	commit, err := fetchTag(git, tag)
	if err != nil {
		return "", err
	}
	if !firstParents[commit] {
		return "", fmt.Errorf("tag %s commit %s must be on main's first-parent history", tag, commit)
	}
	return commit, nil
}

func verifyAttestedSourceCommit(tag, commit string, attestations []assetAttestation) error {
	var sources []string
	for _, attestation := range attestations {
		source := attestation.Signature.Certificate.SourceRepositoryDigest
		if source == commit {
			return nil
		}
		if source != "" {
			sources = append(sources, source)
		}
	}
	return fmt.Errorf("tag %s commit %s does not match an attestation certificate source commit (found %v)", tag, commit, sources)
}

func parseChecksums(contents []byte) (map[string]string, error) {
	if !bytes.HasSuffix(contents, []byte("\n")) {
		return nil, fmt.Errorf("checksums.txt must end in a newline")
	}
	sums := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n") {
		fields := checksumLine.FindStringSubmatch(line)
		if fields == nil {
			return nil, fmt.Errorf("invalid checksums.txt entry")
		}
		sum, name := fields[1], fields[2]
		if sums[name] != "" || name == checksumsFile || name == baseFile {
			return nil, fmt.Errorf("invalid or duplicate checksums.txt asset %q", name)
		}
		sums[name] = sum
	}
	return sums, nil
}

func regularFile(path string) (*os.File, error) {
	// Downloads go into a private directory. Reject non-regular files before reading.
	info, err := os.Lstat(path) // #nosec G703 -- reads only files from the private download directory.
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%q is not a regular file", filepath.Base(path))
	}
	return os.Open(path) // #nosec G304 G703 -- under this invocation's private directory
}

func readLimited(path string, maxBytes int64) ([]byte, error) {
	file, err := regularFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err == nil && int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%q exceeds the size limit", filepath.Base(path))
	}
	return data, err
}

func fileDigest(path string) (string, error) {
	file, err := regularFile(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

type attestationSubject struct {
	Name   string
	Digest map[string]string
}

type assetAttestation struct {
	Statement struct {
		Subject []attestationSubject
	}
	Signature struct {
		Certificate struct {
			SourceRepositoryDigest string
		}
	}
}

func verifyAsset(gh runner, tag, path, want string) (string, []assetAttestation, error) {
	got, err := fileDigest(path)
	if err != nil {
		return "", nil, err
	}
	asset := filepath.Base(path)
	if want != "" && got != want {
		return "", nil, fmt.Errorf("%s SHA-256 does not match the candidate evidence", asset)
	}
	var bundles []struct {
		VerificationResult assetAttestation
	}
	if err := gh.json(&bundles, "attestation", "verify", path, "--repo", releaseRepo,
		"--signer-workflow", releaseRepo+"/.github/workflows/release.yml",
		"--source-ref", "refs/tags/"+tag, "--format", "json"); err != nil {
		return "", nil, fmt.Errorf("attestation for %s: %w", asset, err)
	}
	var attestations []assetAttestation
	for _, bundle := range bundles {
		for _, subject := range bundle.VerificationResult.Statement.Subject {
			if subject.Name == asset && subject.Digest["sha256"] == got {
				attestations = append(attestations, bundle.VerificationResult)
				break
			}
		}
	}
	if len(attestations) == 0 {
		return "", nil, fmt.Errorf("no verified attestation subject matches %s and its SHA-256", asset)
	}
	return got, attestations, nil
}

type publishedRelease struct {
	Tag       string    `json:"tag_name"`
	Draft     bool      `json:"draft"`
	Published time.Time `json:"published_at"`
}

func previousReleases(gh runner, tag string) ([]string, time.Time, error) {
	var pages [][]publishedRelease
	if err := gh.json(&pages, "api", "--paginate", "--slurp", "repos/"+releaseRepo+"/releases?per_page=100"); err != nil {
		return nil, time.Time{}, err
	}
	var releases []publishedRelease
	var published time.Time
	for _, page := range pages {
		for _, release := range page {
			if release.Draft || release.Published.IsZero() {
				continue
			}
			if release.Tag == tag {
				if !published.IsZero() {
					return nil, time.Time{}, fmt.Errorf("duplicate published release for %s", tag)
				}
				published = release.Published
			} else {
				releases = append(releases, release)
			}
		}
	}
	if published.IsZero() {
		return nil, time.Time{}, fmt.Errorf("candidate %s is not a published release", tag)
	}
	// P1.9's default picks the two newest published releases before the
	// candidate, including prereleases, ordered by publication time.
	slices.SortStableFunc(releases, func(a, b publishedRelease) int { return b.Published.Compare(a.Published) })
	var previous []string
	for _, release := range releases {
		if release.Published.Before(published) && len(previous) < 2 {
			if !schema.ValidReleaseEvidenceTag(release.Tag) || slices.Contains(previous, release.Tag) {
				return nil, time.Time{}, fmt.Errorf("invalid or duplicate predecessor release tag")
			}
			previous = append(previous, release.Tag)
		}
	}
	if len(previous) == 0 {
		return nil, time.Time{}, fmt.Errorf("candidate %s has no previous published release", tag)
	}
	return previous, published, nil
}

func verifySmoke(smoke *schema.ReleaseEvidenceSmokeV1, migration *schema.ReleaseEvidenceMigrationV1) error {
	for _, result := range []string{smoke.Healthz, smoke.DesktopSignIn, smoke.Message, smoke.Voice, smoke.MCP} {
		if result != "pass" {
			return fmt.Errorf("staging smoke has a failed check")
		}
	}
	if smoke.PreviousDesktop != "exact-tag-refused" {
		return fmt.Errorf("staging smoke must record the previous desktop's exact-tag refusal")
	}
	if migration.Result == "fail" {
		return fmt.Errorf("migration rehearsal failed")
	}
	return nil
}

func verifyMigration(git, gh runner, firstParents map[string]bool, commit string, records []reviewedRecord, latest *schema.ReleaseEvidenceMigrationV1, review baselineReview) error {
	migrations := make(map[string]string)
	for _, r := range records {
		if m := r.doc.Migration; m != nil {
			migrations[m.PreviousTag] = m.Result
		}
	}
	// Check the reported schema-unchanged result even if its baseline is no
	// longer deployed. Verify each distinct production baseline only once.
	needed := make(map[string]string)
	if latest.Result == "schema-unchanged" {
		needed[latest.PreviousTag] = "migration record"
	}
	for _, instance := range slices.Sorted(maps.Keys(review.baselines)) {
		from := review.baselines[instance].tag
		if from == "" {
			return fmt.Errorf("production instance %s has no confirmed deployment baseline; record a confirmed deployment or rollback and rehearse from the resulting baseline", instance)
		}
		needed[from] = "production instance " + instance
	}
	var newLock []byte
	for _, from := range slices.Sorted(maps.Keys(needed)) {
		if migrations[from] == "fail" {
			return fmt.Errorf("migration rehearsal failed from %s (%s)", from, needed[from])
		}
		priorCommit, err := verifyTagOnMain(git, firstParents, from)
		// A verified directory already binds its tag to a commit. Otherwise,
		// bind the rollback target to the checksums certificate before using
		// its lock or accepting a passing rehearsal.
		if err == nil && !review.verifiedDirectories[from] {
			err = verifyRollbackSource(gh, from, priorCommit)
		}
		if err != nil {
			return fmt.Errorf("migration baseline %s (%s): %w", from, needed[from], err)
		}
		if migrations[from] == "pass" {
			continue
		}
		if newLock == nil {
			newLock, err = git.command("show", commit+":"+migrationLock)
			if err != nil {
				return fmt.Errorf("candidate's migrations.lock: %w", err)
			}
		}
		oldLock, err := git.command("show", priorCommit+":"+migrationLock)
		if err != nil || len(oldLock) == 0 || !bytes.Equal(oldLock, newLock) {
			return fmt.Errorf("migration from %s (%s) requires a passing rehearsal: cannot confirm identical migrations.lock", from, needed[from])
		}
	}
	return nil
}

func verifyRollbackSource(gh runner, tag, commit string) error {
	dir, err := os.MkdirTemp(gh.dir, "rollback-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	_, attestations, err := downloadAttestedChecksums(gh, tag, dir, "")
	if err != nil {
		return fmt.Errorf("verify checksums for commit %s: %w", commit, err)
	}
	return verifyAttestedSourceCommit(tag, commit, attestations)
}
