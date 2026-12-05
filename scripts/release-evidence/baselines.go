package main

import (
	"errors"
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

type deploymentObservation struct {
	tag   string
	file  string
	kind  string
	retry bool
}

type productionReview struct {
	instances   []*schema.ReleaseEvidenceInstanceV1
	deployments map[string]deploymentObservation
	allUnknown  bool
}

func productionBaselines(git, gh runner, main, candidate, work string, records []reviewedRecord,
	history map[string][]reviewCommit, fetchedAt time.Time, out io.Writer) (map[string]deploymentObservation, []string, error) {
	commits := make(map[int]*productionReview)
	reviewAt := func(order int) *productionReview {
		if commits[order] == nil {
			commits[order] = &productionReview{deployments: make(map[string]deploymentObservation)}
		}
		return commits[order]
	}

	instances, err := reviewedRecords(git, main, instancesDir, history[instancesDir], fetchedAt, out)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range instances {
		review := reviewAt(r.order)
		review.instances = append(review.instances, r.doc.Instance)
	}

	collect := func(records []reviewedRecord) {
		byCommit := make(map[int]map[string]deploymentObservation)
		for _, r := range records {
			instance, observation := observedDeployment(r.record, candidate)
			if instance == "" {
				continue
			}
			if byCommit[r.order] == nil {
				byCommit[r.order] = make(map[string]deploymentObservation)
			}
			// Within one directory, the chain orders records from the same commit.
			deployments := byCommit[r.order]
			if _, earlier := deployments[instance]; !earlier || !observation.retry {
				deployments[instance] = observation
			}
		}
		for order, deployments := range byCommit {
			for instance, observation := range deployments {
				reviewAt(order).observe(instance, observation)
			}
		}
	}
	collect(records)
	for _, tag := range slices.Sorted(maps.Keys(history)) {
		if tag == instancesDir || tag == candidate {
			continue
		}
		commits := history[tag]
		prior, err := reviewedRecords(git, main, tag, commits, fetchedAt, out)
		if err == nil && len(prior) != 0 {
			if kindErr := checkPublishedRecordKind(gh, tag, prior[0].record); kindErr != nil {
				err = evidenceDefect{kindErr}
			} else if prior[0].doc.Baseline != nil {
				err = verifySeed(gh, tag, work, prior)
			}
		}
		if err == nil {
			collect(prior)
			continue
		}
		var defect evidenceDefect
		if !errors.As(err, &defect) {
			return nil, nil, err
		}
		affected, unnamed, err := instancesNamedIn(git, tag, commits)
		if err != nil {
			return nil, nil, err
		}
		if _, err := fmt.Fprintf(out, "Warning: ignoring defective evidence directory for %s: %v\n", tag, defect); err != nil {
			return nil, nil, err
		}
		// A defect invalidates this directory. A later reviewed record in
		// another directory can restore each affected instance independently.
		review := reviewAt(commits[len(commits)-1].order)
		review.allUnknown = review.allUnknown || unnamed
		for instance := range affected {
			review.observe(instance, deploymentObservation{})
		}
	}

	baselines := make(map[string]deploymentObservation)
	retired := make(map[string]bool)
	for _, order := range slices.Sorted(maps.Keys(commits)) {
		review := commits[order]
		for _, i := range review.instances {
			if i.Action == "retire" {
				retired[i.Instance] = true
				delete(baselines, i.Instance)
			} else {
				delete(retired, i.Instance)
				if _, ok := baselines[i.Instance]; !ok {
					baselines[i.Instance] = deploymentObservation{}
				}
			}
		}
		for instance, d := range review.deployments {
			if retired[instance] {
				continue
			}
			if _, ok := baselines[instance]; !ok || !d.retry {
				baselines[instance] = d
			}
		}
		if review.allUnknown {
			// Apply after same-commit adds and deployments have identified active instances.
			for instance := range baselines {
				baselines[instance] = deploymentObservation{}
			}
		}
	}
	if len(baselines) == 0 && len(retired) == 0 {
		return nil, nil, fmt.Errorf("no production instances found in the reviewed instance list or deployment records")
	}
	return baselines, slices.Sorted(maps.Keys(retired)), nil
}

func (r *productionReview) observe(instance string, next deploymentObservation) {
	if previous, ok := r.deployments[instance]; ok && !previous.retry {
		if next.retry {
			return
		}
		if previous.tag != next.tag {
			// A first-parent commit does not order records in different directories.
			next = deploymentObservation{}
		}
	}
	r.deployments[instance] = next
}

func observedDeployment(r record, candidate string) (string, deploymentObservation) {
	doc := r.doc
	observation := deploymentObservation{tag: doc.Tag, file: r.file, kind: doc.Kind}
	if b := doc.Baseline; b != nil {
		return b.Instance, observation
	}
	d := doc.Deployment
	if d == nil || d.Environment != "production" {
		return "", deploymentObservation{}
	}
	if d.Result == "failed" {
		// An attempted upgrade can have switched the pointer before failing.
		return d.Instance, deploymentObservation{}
	}
	if d.ToTag == candidate {
		// Keep the pre-upgrade baseline when rechecking during a rollout.
		// A retry of the installed candidate establishes no earlier baseline.
		observation.tag = d.FromTag
		observation.retry = d.FromTag == candidate
	} else {
		observation.tag = d.ToTag
	}
	return d.Instance, observation
}

func instancesNamedIn(git runner, tag string, history []reviewCommit) (map[string]bool, bool, error) {
	affected := make(map[string]bool)
	unnamed := false
	for _, commit := range history {
		// Inspect earlier snapshots too, so rewrites or deletions cannot hide
		// the instance that an invalidated record used to name.
		records, err := scanRecords(git, commit.id, tag)
		var defect evidenceDefect
		if err != nil && !errors.As(err, &defect) {
			return nil, false, err
		}
		for _, r := range records {
			named := false
			if d := r.doc.Deployment; d != nil && d.Instance != "" {
				named = true
				if d.Environment != "staging" {
					affected[d.Instance] = true
				}
			}
			if b := r.doc.Baseline; b != nil && b.Instance != "" {
				named = true
				affected[b.Instance] = true
			}
			unnamed = unnamed || !named
		}
	}
	return affected, unnamed, nil
}

// Call after validating the chain, which forbids mixing seeds and other kinds.
func checkPublishedRecordKind(gh runner, tag string, first record) error {
	var release struct {
		TagName string `json:"tagName"`
		Assets  []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := gh.json(&release, "release", "view", tag, "--repo", releaseRepo, "--json", "tagName,assets"); err != nil {
		return fmt.Errorf("release metadata for %s: %w", tag, err)
	}
	if release.TagName != tag {
		return fmt.Errorf("release %s has missing or mismatched release metadata", tag)
	}
	hasBase, hasManifest := false, false
	for _, asset := range release.Assets {
		hasBase = hasBase || asset.Name == baseFile
		hasManifest = hasManifest || asset.Name == checksumsFile
	}
	if hasBase && first.doc.Baseline != nil {
		return fmt.Errorf("cannot seed %s: the release has %s", tag, baseFile)
	}
	if !hasBase && first.doc.Baseline == nil {
		return fmt.Errorf("%q: release %s has no %s and allows only baseline records", first.file, tag, baseFile)
	}
	if !hasBase && !hasManifest {
		return fmt.Errorf("seed release %s has missing or mismatched release metadata", tag)
	}
	return nil
}

var seedChecksumLine = regexp.MustCompile(`^([a-fA-F0-9]{64})  (.+)$`)

func verifySeed(gh runner, tag, work string, records []reviewedRecord) error {
	dir, err := os.MkdirTemp(work, "baseline-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if err := downloadAssets(gh, tag, dir, checksumsFile); err != nil {
		return evidenceDefect{err}
	}
	checksums := filepath.Join(dir, checksumsFile)
	if _, err := verifyAsset(gh, tag, checksums, records[0].doc.CandidateSHA256); err != nil {
		return evidenceDefect{err}
	}
	contents, err := readLimited(checksums, schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return evidenceDefect{err}
	}
	// The attestation binds the whole manifest, which can contain legacy asset names.
	amd64, arm64 := "conchd_"+tag+"_linux_amd64", "conchd_"+tag+"_linux_arm64"
	sums := map[string]string{amd64: "", arm64: ""}
	for _, line := range strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n") {
		fields := seedChecksumLine.FindStringSubmatch(line)
		if fields == nil {
			return evidenceDefect{fmt.Errorf("invalid seed checksums.txt entry")}
		}
		name := fields[2]
		if existing, required := sums[name]; required {
			if existing != "" {
				return evidenceDefect{fmt.Errorf("duplicate seed checksums.txt asset %q", name)}
			}
			sums[name] = strings.ToLower(fields[1])
		}
	}
	for _, name := range []string{amd64, arm64} {
		if sums[name] == "" {
			return evidenceDefect{fmt.Errorf("missing seed checksums.txt asset %q", name)}
		}
	}
	for _, r := range records {
		sum := r.doc.Baseline.ExecutableSHA256
		if sum != sums[amd64] && sum != sums[arm64] {
			return evidenceDefect{fmt.Errorf("%q executable SHA-256 does not match a conchd in the attested checksums for %s", r.file, tag)}
		}
	}
	return nil
}
