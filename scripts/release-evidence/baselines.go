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
	instances    []*schema.ReleaseEvidenceInstanceV1
	deployments  map[string]deploymentObservation
	baselineTags map[string][]string
	allUnknown   bool
}

type baselineReview struct {
	baselines           map[string]deploymentObservation
	retired             []string
	verifiedDirectories map[string]bool
}

func productionBaselines(git, gh runner, main string, firstParents map[string]bool, candidate, work string,
	records []reviewedRecord, history map[string][]reviewCommit, fetchedAt time.Time, out io.Writer) (baselineReview, error) {
	// The candidate chain and its base commit were verified before this scan.
	verifiedDirectories := map[string]bool{candidate: true}
	commits := make(map[int]*productionReview)
	reviewAt := func(order int) *productionReview {
		if commits[order] == nil {
			commits[order] = &productionReview{
				deployments:  make(map[string]deploymentObservation),
				baselineTags: make(map[string][]string),
			}
		}
		return commits[order]
	}

	instances, err := reviewedRecords(git, main, instancesDir, history[instancesDir], fetchedAt, out)
	if err != nil {
		return baselineReview{}, err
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
		if err == nil {
			if len(prior) == 0 {
				continue
			}
			err = verifyPriorDirectory(git, gh, firstParents, tag, work, prior)
		}
		if err == nil {
			verifiedDirectories[tag] = true
			collect(prior)
			continue
		}
		var defect evidenceDefect
		if !errors.As(err, &defect) {
			return baselineReview{}, err
		}
		affected, unnamed, err := instancesNamedIn(git, tag, commits)
		if err != nil {
			return baselineReview{}, err
		}
		if _, err := fmt.Fprintf(out, "Warning: ignoring defective evidence directory for %s: %v\n", tag, defect); err != nil {
			return baselineReview{}, err
		}
		// A defect invalidates this directory. A later reviewed record in
		// a valid directory can restore each affected instance independently.
		review := reviewAt(commits[len(commits)-1].order)
		review.allUnknown = review.allUnknown || unnamed
		for instance := range affected {
			review.observe(instance, deploymentObservation{})
		}
	}

	baselines := make(map[string]deploymentObservation)
	retired := make(map[string]bool)
	contradicted := make(map[string]bool)
	for _, order := range slices.Sorted(maps.Keys(commits)) {
		review := commits[order]
		for _, i := range review.instances {
			// Retirement and re-addition only change membership. A contradiction
			// survives both until a confirmed deployment or rollback.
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
			previous, exists := baselines[instance]
			// A baseline can confirm an installation but cannot establish a tag change.
			// Check each baseline even when same-commit observations leave the tag unknown.
			for _, tag := range review.baselineTags[instance] {
				if previous.tag != "" && previous.tag != tag {
					contradicted[instance] = true
					break
				}
			}
			// A contradicted instance stays unknown until a confirmed deployment
			// or rollback, even after a repeated baseline.
			if d.kind == "baseline" && contradicted[instance] {
				d = deploymentObservation{}
			}
			if d.kind == "deployment" && !d.retry {
				delete(contradicted, instance)
			}
			if !exists || !d.retry {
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
		return baselineReview{}, fmt.Errorf("no production instances found in the reviewed instance list or deployment records")
	}
	return baselineReview{baselines: baselines, retired: slices.Sorted(maps.Keys(retired)), verifiedDirectories: verifiedDirectories}, nil
}

func (r *productionReview) observe(instance string, next deploymentObservation) {
	if next.kind == "baseline" {
		r.baselineTags[instance] = append(r.baselineTags[instance], next.tag)
	}
	if previous, ok := r.deployments[instance]; ok && !previous.retry {
		if next.retry {
			return
		}
		if previous.tag != next.tag {
			// A first-parent commit does not order records in different directories.
			next = deploymentObservation{}
		} else if previous.kind == "deployment" && next.kind == "baseline" {
			// A matching deployment can resolve a contradiction in this commit.
			return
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
			if r.doc.Matrix != nil || r.doc.Smoke != nil || r.doc.Migration != nil {
				continue // Only the strict parser can identify these non-instance records.
			}
			named := false
			// A reserved staging name identifies a record without adding
			// a production target or invalidating unrelated baselines.
			if d := r.doc.Deployment; d != nil && d.Instance != "" {
				named = true
				if d.Instance != "staging" && d.Environment != "staging" {
					affected[d.Instance] = true
				}
			}
			if b := r.doc.Baseline; b != nil && b.Instance != "" {
				named = true
				if b.Instance != "staging" {
					affected[b.Instance] = true
				}
			}
			unnamed = unnamed || !named // Missing and schema-invalid names cannot identify a target.
		}
	}
	return affected, unnamed, nil
}

func verifyPriorDirectory(git, gh runner, firstParents map[string]bool, tag, work string, records []reviewedRecord) error {
	dir, err := os.MkdirTemp(work, "prior-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	root, err := verifyPublishedRoot(gh, tag, dir, records[0].record)
	if err != nil {
		return evidenceDefect{err}
	}
	if root.base.Base == nil {
		seedRecords := make([]record, 0, len(records))
		for _, r := range records {
			seedRecords = append(seedRecords, r.record)
		}
		if err := verifySeed(git, firstParents, dir, tag, root.seedAttestations, seedRecords); err != nil {
			return evidenceDefect{err}
		}
		return nil
	}
	if err := verifyBaseCommit(git, firstParents, root.base, root.baseAttestations); err != nil {
		return evidenceDefect{err}
	}
	for _, r := range records {
		if err := verifyDeploymentExecutable(r.record, root.base); err != nil {
			return evidenceDefect{err}
		}
	}
	return nil
}

var seedChecksumLine = regexp.MustCompile(`^([a-fA-F0-9]{64})  (.+)$`)

func verifySeed(git runner, firstParents map[string]bool, dir, tag string, attestations []assetAttestation, records []record) error {
	commit, err := verifyTagOnMain(git, firstParents, tag)
	if err != nil {
		return err
	}
	if err := verifyAttestedSourceCommit(tag, commit, attestations); err != nil {
		return err
	}
	contents, err := readLimited(filepath.Join(dir, checksumsFile), schema.ReleaseEvidenceMaxBytes)
	if err != nil {
		return err
	}
	// The attestation binds the whole manifest, which can contain legacy asset names.
	amd64, arm64 := "conchd_"+tag+"_linux_amd64", "conchd_"+tag+"_linux_arm64"
	sums := map[string]string{amd64: "", arm64: ""}
	for _, line := range strings.Split(strings.TrimSuffix(string(contents), "\n"), "\n") {
		fields := seedChecksumLine.FindStringSubmatch(line)
		if fields == nil {
			return fmt.Errorf("invalid seed checksums.txt entry")
		}
		name := fields[2]
		if existing, required := sums[name]; required {
			if existing != "" {
				return fmt.Errorf("duplicate seed checksums.txt asset %q", name)
			}
			sums[name] = strings.ToLower(fields[1])
		}
	}
	for _, name := range []string{amd64, arm64} {
		if sums[name] == "" {
			return fmt.Errorf("missing seed checksums.txt asset %q", name)
		}
	}
	for _, r := range records {
		sum := r.doc.Baseline.ExecutableSHA256
		if sum != sums[amd64] && sum != sums[arm64] {
			return fmt.Errorf("%q executable SHA-256 does not match a conchd in the attested checksums for %s", r.file, tag)
		}
	}
	return nil
}
