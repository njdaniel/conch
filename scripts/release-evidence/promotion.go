package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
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
	git, main, err := fetchMain(ctx, repo)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Fetched main %s\n", main); err != nil {
		return err
	}
	records, err := readRecords(git, main, tag)
	if err != nil {
		return err
	}
	if err := verifyHistory(git, main, tag, records); err != nil {
		return err
	}

	ghBin := os.Getenv("GH")
	if ghBin == "" {
		ghBin = "gh"
	}
	ghEnv := cleanEnv(func(key string) bool {
		return !strings.HasPrefix(key, "GIT_") && key != "GH_HOST" && key != "GH_REPO" && key != "GH_PROMPT_DISABLED"
	})
	ghEnv = append(ghEnv, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1")
	gh := runner{ctx: ctx, dir: work, bin: ghBin, env: ghEnv}
	base, baseHash, err := downloadBase(gh, tag, work)
	if err != nil {
		return err
	}
	commit, err := fetchTag(git, tag)
	if err != nil {
		return err
	}
	if commit != base.Base.Commit {
		return fmt.Errorf("attested base commit does not match tag %s", tag)
	}
	if _, err := git.command("merge-base", "--is-ancestor", commit, main); err != nil {
		return fmt.Errorf("tag commit must be on main: %w", err)
	}

	latest := make(map[string]schema.ReleaseEvidenceV1)
	prev := baseHash
	for _, r := range records {
		if r.doc.CandidateSHA256 != base.CandidateSHA256 || r.doc.Prev != prev {
			return fmt.Errorf("%q has a broken chain link or wrong candidate digest", r.file)
		}
		prev = r.digest
		latest[r.doc.Kind] = r.doc
		if d := r.doc.Deployment; d != nil && d.ToTag == tag &&
			d.ExecutableSHA256 != base.Base.Assets["conchd_"+tag+"_linux_amd64"] &&
			d.ExecutableSHA256 != base.Base.Assets["conchd_"+tag+"_linux_arm64"] {
			return fmt.Errorf("%q executable SHA-256 does not match a candidate conchd", r.file)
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
	if err := verifyMigration(git, main, tag, commit, records, migration); err != nil {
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
		if _, err := verifyAsset(gh, tag, filepath.Join(work, asset), base.Base.Assets[asset]); err != nil {
			return err
		}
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

func downloadBase(gh runner, tag, dir string) (schema.ReleaseEvidenceV1, string, error) {
	var doc schema.ReleaseEvidenceV1
	if err := downloadAssets(gh, tag, dir, baseFile, checksumsFile); err != nil {
		return doc, "", err
	}
	base := filepath.Join(dir, baseFile)
	baseHash, err := verifyAsset(gh, tag, base, "")
	if err != nil {
		return doc, "", err
	}
	contents, err := readLimited(base, schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return doc, "", err
	}
	doc, err = schema.ParseReleaseEvidenceV1(contents)
	if err != nil {
		return doc, "", err
	}
	if doc.Kind != "base" || doc.Tag != tag {
		return doc, "", fmt.Errorf("release evidence base document tag or kind does not match %s", tag)
	}
	checksums := filepath.Join(dir, checksumsFile)
	if _, err := verifyAsset(gh, tag, checksums, doc.CandidateSHA256); err != nil {
		return doc, "", err
	}
	contents, err = readLimited(checksums, schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return doc, "", err
	}
	listing, err := parseChecksums(contents)
	if err != nil {
		return doc, "", err
	}
	if !maps.Equal(doc.Base.Assets, listing) {
		return doc, "", fmt.Errorf("release evidence assets differ from checksums.txt")
	}
	return doc, baseHash, nil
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

func verifyAsset(gh runner, tag, path, want string) (string, error) {
	got, err := fileDigest(path)
	if err != nil {
		return "", err
	}
	asset := filepath.Base(path)
	if want != "" && got != want {
		return "", fmt.Errorf("%s SHA-256 does not match the candidate evidence", asset)
	}
	var bundles []struct {
		VerificationResult struct {
			Statement struct {
				Subject []struct {
					Name   string
					Digest map[string]string
				}
			}
		}
	}
	if err := gh.json(&bundles, "attestation", "verify", path, "--repo", releaseRepo,
		"--signer-workflow", releaseRepo+"/.github/workflows/release.yml",
		"--source-ref", "refs/tags/"+tag, "--format", "json"); err != nil {
		return "", fmt.Errorf("attestation for %s: %w", asset, err)
	}
	for _, bundle := range bundles {
		for _, subject := range bundle.VerificationResult.Statement.Subject {
			if subject.Name == asset && subject.Digest["sha256"] == got {
				return got, nil
			}
		}
	}
	return "", fmt.Errorf("no verified attestation subject matches %s and its SHA-256", asset)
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

func verifyMigration(git runner, main, tag, commit string, records []record, latest *schema.ReleaseEvidenceMigrationV1) error {
	baselines, err := productionBaselines(git, main, tag, records)
	if err != nil {
		return err
	}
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
	for _, instance := range slices.Sorted(maps.Keys(baselines)) {
		from := baselines[instance].tag
		if from == "" {
			return fmt.Errorf("production instance %s has no confirmed deployment baseline; record its deployed tag and rehearse from it", instance)
		}
		needed[from] = "production instance " + instance
	}
	var newLock []byte
	for _, from := range slices.Sorted(maps.Keys(needed)) {
		switch migrations[from] {
		case "pass":
			continue
		case "fail":
			return fmt.Errorf("migration rehearsal failed from %s (%s)", from, needed[from])
		}
		if newLock == nil {
			newLock, err = git.command("show", commit+":"+migrationLock)
			if err != nil {
				return fmt.Errorf("candidate's migrations.lock: %w", err)
			}
		}
		priorCommit, err := fetchTag(git, from)
		if err != nil {
			return fmt.Errorf("migration baseline %s (%s): %w", from, needed[from], err)
		}
		oldLock, err := git.command("show", priorCommit+":"+migrationLock)
		if err != nil || len(oldLock) == 0 || !bytes.Equal(oldLock, newLock) {
			return fmt.Errorf("migration from %s (%s) requires a passing rehearsal: cannot confirm identical migrations.lock", from, needed[from])
		}
	}
	return nil
}

type deploymentBaseline struct {
	tag  string
	time string
}

func productionBaselines(git runner, main, candidate string, records []record) (map[string]deploymentBaseline, error) {
	// Include each target from the production rollout in docs/deploy.md, even
	// when its first deployment record has yet to be added. Records can also
	// identify additional production targets.
	baselines := map[string]deploymentBaseline{"alpha": {}, "conch": {}, "opctl": {}}
	collect := func(records []record) {
		for _, r := range records {
			d := r.doc.Deployment
			if d == nil || d.Environment != "production" {
				continue
			}
			from := d.ToTag
			if d.Result == "failed" {
				// An attempted upgrade can have switched the pointer before failing.
				from = ""
			} else if d.ToTag == candidate {
				// Keep the pre-upgrade baseline when rechecking during a rollout.
				from = d.FromTag
				if from == candidate {
					// A retry of the installed candidate establishes no earlier baseline.
					if _, exists := baselines[d.Instance]; !exists {
						baselines[d.Instance] = deploymentBaseline{}
					}
					continue
				}
			}
			old := baselines[d.Instance]
			// The schema requires canonical UTC timestamps, which sort as strings.
			switch {
			case d.Time > old.time:
				baselines[d.Instance] = deploymentBaseline{tag: from, time: d.Time}
			case d.Time == old.time && old.tag != from:
				baselines[d.Instance] = deploymentBaseline{time: d.Time}
			}
		}
	}
	collect(records)
	files, err := git.command("ls-tree", "-r", "--name-only", "-z", main, "--", evidenceRoot)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{candidate: true}
	for _, file := range nulFields(files) {
		if !strings.HasSuffix(file, "-deployment.json") {
			continue
		}
		tag := path.Base(path.Dir(file))
		if seen[tag] || !schema.ValidReleaseEvidenceTag(tag) {
			continue
		}
		seen[tag] = true
		history, err := readRecords(git, main, tag)
		if err != nil {
			return nil, err
		}
		if err := verifyHistory(git, main, tag, history); err != nil {
			return nil, err
		}
		collect(history)
	}
	return baselines, nil
}
