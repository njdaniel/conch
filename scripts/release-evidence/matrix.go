package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

type matrixRun struct {
	ID         int64
	Path       string
	Event      string
	HeadSHA    string `json:"head_sha"`
	HeadBranch string `json:"head_branch"`
	Status     string
	Conclusion string
	Created    time.Time `json:"created_at"`
	RunAttempt int       `json:"run_attempt"`
}

// This is the subset of e2e/compat's report needed for promotion. Reports
// may also include human-oriented details that aren't copied into evidence.
type compatEvidence struct {
	Format          int
	Candidate       string
	CandidateSource string `json:"candidate_source"`
	Previous        []string
	Artifacts       []struct {
		Version  string
		Name     string
		SHA256   string
		Verified bool
	}
	Pairs []struct {
		Kind          string
		Client        string
		ClientVersion string `json:"client_version"`
		ServerVersion string `json:"server_version"`
		Checks        []struct {
			Status    string
			OK        bool
			MissingIn string `json:"missing_in"`
		}
	}
	Summary struct {
		Incompatible *int
	}
}

func verifyMatrix(gh runner, out io.Writer, work, tag, commit string, previous []string, published time.Time, id int64, assets map[string]string) error {
	runID := strconv.FormatInt(id, 10)
	endpoint := "repos/" + releaseRepo + "/actions/runs/" + runID
	var run matrixRun
	if err := gh.json(&run, "api", endpoint); err != nil {
		return err
	}
	if run.ID != id || run.Path != ".github/workflows/compat-matrix.yml" || run.Event != "workflow_dispatch" ||
		run.HeadSHA != commit || run.HeadBranch != tag ||
		run.Status != "completed" || run.Conclusion != "success" || run.Created.Before(published) || run.RunAttempt <= 0 {
		return fmt.Errorf("matrix run %d is not a successful compat-matrix.yml run triggered by workflow_dispatch for the candidate tag and commit after publish", id)
	}
	dir := filepath.Join(work, "matrix")
	if _, err := gh.command("run", "download", runID, "--repo", releaseRepo, "--name", "compat-evidence", "--dir", dir); err != nil {
		return err
	}
	var current matrixRun
	if err := gh.json(&current, "api", endpoint); err != nil {
		return err
	}
	if current != run {
		return fmt.Errorf("matrix run %d changed during verification", id)
	}
	data, err := readLimited(filepath.Join(dir, tag, "compat-evidence.json"), 1024*1024)
	if err != nil {
		return fmt.Errorf("matrix artifact: %w", err)
	}
	var report compatEvidence
	if err := json.Unmarshal(data, &report); err != nil {
		return fmt.Errorf("invalid matrix artifact: %w", err)
	}
	if err := report.validate(tag, previous, assets); err != nil {
		return err
	}
	for _, old := range previous {
		if _, err := fmt.Fprintf(out, "Matrix run %d passed both CLI/server directions against %s.\n", id, old); err != nil {
			return err
		}
	}
	return nil
}

func (report compatEvidence) validate(tag string, previous []string, assets map[string]string) error {
	if report.Format != 1 || report.Candidate != tag || report.CandidateSource != "release" ||
		!slices.Equal(report.Previous, previous) || report.Summary.Incompatible == nil || *report.Summary.Incompatible != 0 {
		return fmt.Errorf("matrix artifact has the wrong candidate, source, predecessors or incompatible result")
	}
	expected := map[string]bool{"conch_" + tag + "_linux_amd64": true, "conchd_" + tag + "_linux_amd64": true}
	for _, a := range report.Artifacts {
		if a.Version != tag {
			continue
		}
		if !expected[a.Name] || !a.Verified || a.SHA256 == "" || a.SHA256 != assets[a.Name] {
			return fmt.Errorf("matrix candidate digests do not match checksums.txt")
		}
		delete(expected, a.Name)
	}
	if len(expected) != 0 {
		return fmt.Errorf("matrix is missing a candidate binary")
	}
	for _, old := range previous {
		for _, direction := range []struct{ kind, client, server string }{
			{"old-client", old, tag}, {"new-client", tag, old},
		} {
			matches := 0
			for _, pair := range report.Pairs {
				if pair.Kind != direction.kind || pair.Client != "conch" ||
					pair.ClientVersion != direction.client || pair.ServerVersion != direction.server {
					continue
				}
				matches++
				passes := 0
				for _, check := range pair.Checks {
					switch {
					case check.Status == "pass" && check.OK:
						passes++
					case check.Status == "absent" && !check.OK && check.MissingIn == old:
						// P1.9 records features unavailable in a predecessor.
					default:
						return fmt.Errorf("matrix %s direction failed for %s", direction.kind, old)
					}
				}
				if passes == 0 {
					return fmt.Errorf("matrix %s direction has no passing checks for %s", direction.kind, old)
				}
			}
			if matches != 1 {
				return fmt.Errorf("matrix requires one %s direction for %s", direction.kind, old)
			}
		}
	}
	return nil
}
