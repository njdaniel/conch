package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

type deploymentObservation struct {
	tag   string
	retry bool
}

type productionReview struct {
	instances   []*schema.ReleaseEvidenceInstanceV1
	deployments map[string]deploymentObservation
}

func productionBaselines(git, gh runner, main, candidate, work string, records []reviewedRecord,
	history map[string][]reviewCommit, fetchedAt time.Time, out io.Writer) (map[string]string, error) {
	commits := make(map[int]*productionReview)
	reviewAt := func(order int) *productionReview {
		if commits[order] == nil {
			commits[order] = &productionReview{deployments: make(map[string]deploymentObservation)}
		}
		return commits[order]
	}

	instances, err := reviewedRecords(git, main, instancesDir, history[instancesDir], fetchedAt, out)
	if err != nil {
		return nil, err
	}
	for _, r := range instances {
		review := reviewAt(r.order)
		review.instances = append(review.instances, r.doc.Instance)
	}

	collect := func(records []reviewedRecord) {
		byCommit := make(map[int]map[string]deploymentObservation)
		for _, r := range records {
			instance, observation := observedDeployment(r.doc, candidate)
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
		if err == nil && len(prior) != 0 && prior[0].doc.Baseline != nil {
			err = verifySeed(gh, tag, work, prior)
		}
		if err == nil {
			collect(prior)
			continue
		}
		var defect evidenceDefect
		if !errors.As(err, &defect) {
			return nil, err
		}
		affected, err := instancesNamedIn(git, tag, commits)
		if err != nil {
			return nil, err
		}
		if _, err := fmt.Fprintf(out, "Warning: ignoring defective evidence directory for %s: %v\n", tag, defect); err != nil {
			return nil, err
		}
		// A defect invalidates this directory. A later reviewed record in
		// another directory can restore each affected instance independently.
		review := reviewAt(commits[len(commits)-1].order)
		for instance := range affected {
			review.observe(instance, deploymentObservation{})
		}
	}

	baselines := make(map[string]string)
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
					baselines[i.Instance] = ""
				}
			}
		}
		for instance, d := range review.deployments {
			if retired[instance] {
				continue
			}
			if _, ok := baselines[instance]; !ok || !d.retry {
				baselines[instance] = d.tag
			}
		}
	}
	if len(baselines) == 0 && len(retired) == 0 {
		return nil, fmt.Errorf("no production instances found in the reviewed instance list or deployment records")
	}
	return baselines, nil
}

func (r *productionReview) observe(instance string, next deploymentObservation) {
	if previous, ok := r.deployments[instance]; ok && !previous.retry {
		if next.retry {
			return
		}
		if previous.tag != next.tag {
			// A first-parent commit does not order records in different directories.
			next.tag = ""
		}
	}
	r.deployments[instance] = next
}

func observedDeployment(doc schema.ReleaseEvidenceV1, candidate string) (string, deploymentObservation) {
	if b := doc.Baseline; b != nil {
		return b.Instance, deploymentObservation{tag: doc.Tag}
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
		return d.Instance, deploymentObservation{tag: d.FromTag, retry: d.FromTag == candidate}
	}
	return d.Instance, deploymentObservation{tag: d.ToTag}
}

func instancesNamedIn(git runner, tag string, history []reviewCommit) (map[string]bool, error) {
	affected := make(map[string]bool)
	for _, commit := range history {
		// Inspect earlier snapshots too, so rewrites or deletions cannot hide
		// the instance that an invalidated record used to name.
		records, err := scanRecords(git, commit.id, tag)
		var defect evidenceDefect
		if err != nil && !errors.As(err, &defect) {
			return nil, err
		}
		for _, r := range records {
			if d := r.doc.Deployment; d != nil && d.Environment == "production" && d.Instance != "" {
				affected[d.Instance] = true
			}
			if b := r.doc.Baseline; b != nil && b.Instance != "" {
				affected[b.Instance] = true
			}
		}
	}
	return affected, nil
}

func verifySeed(gh runner, tag, work string, records []reviewedRecord) error {
	var release struct {
		TagName string `json:"tagName"`
		Assets  []struct {
			Name string `json:"name"`
		} `json:"assets"`
	}
	if err := gh.json(&release, "release", "view", tag, "--repo", releaseRepo, "--json", "tagName,assets"); err != nil {
		return evidenceDefect{fmt.Errorf("seed release %s: %w", tag, err)}
	}
	hasManifest := false
	for _, asset := range release.Assets {
		if asset.Name == baseFile {
			return evidenceDefect{fmt.Errorf("cannot seed %s: the release has %s", tag, baseFile)}
		}
		hasManifest = hasManifest || asset.Name == checksumsFile
	}
	if release.TagName != tag || !hasManifest {
		return evidenceDefect{fmt.Errorf("seed release %s has missing or mismatched release metadata", tag)}
	}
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
	sums, err := parseChecksums(contents)
	if err != nil {
		return evidenceDefect{err}
	}
	for _, r := range records {
		sum := r.doc.Baseline.ExecutableSHA256
		if sum != sums["conchd_"+tag+"_linux_amd64"] && sum != sums["conchd_"+tag+"_linux_arm64"] {
			return evidenceDefect{fmt.Errorf("%q executable SHA-256 does not match a conchd in the attested checksums for %s", r.file, tag)}
		}
	}
	return nil
}
