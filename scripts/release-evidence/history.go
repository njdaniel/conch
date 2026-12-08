package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

type reviewCommit struct {
	id      string
	order   int
	changes []fileChange
}

type reviewedRecord struct {
	record
	order int
}

// Each merge is compared with its first parent. The order in which records
// reached main can differ from the order of commits on a PR branch.
func readReviewHistory(git runner, main string) (map[string][]reviewCommit, error) {
	log, err := git.command("log", "--first-parent", "--full-history", "--reverse", "--format=%H %P", main, "--", evidenceRoot)
	if err != nil {
		return nil, err
	}
	history := make(map[string][]reviewCommit)
	for order, line := range strings.Split(strings.TrimSpace(string(log)), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		id := fields[0]
		var data []byte
		if len(fields) > 1 {
			data, err = git.command("diff", "--name-status", "--find-renames", "-l0", "-z", fields[1], id, "--")
		} else {
			data, err = git.command("diff-tree", "--root", "-r", "--no-commit-id", "--name-status", "--find-renames", "-l0", "-z", id)
		}
		if err != nil {
			return nil, err
		}
		changes, err := evidenceChanges(data)
		if err != nil {
			return nil, err
		}
		byScope := make(map[string][]fileChange)
		for _, change := range changes {
			scope, err := evidenceScope(change.file)
			if err != nil {
				return nil, err
			}
			byScope[scope] = append(byScope[scope], change)
		}
		for scope, changes := range byScope {
			history[scope] = append(history[scope], reviewCommit{id, order, changes})
		}
	}
	return history, nil
}

func checkRecordTime(r record, fetchedAt time.Time) error {
	if stamp, ok := r.timestamp(); ok && stamp.After(fetchedAt) {
		return fmt.Errorf("%q has a record time later than the fetch time (future-dated)", r.file)
	}
	return nil
}

func (r record) timestamp() (time.Time, bool) {
	var value string
	switch {
	case r.doc.Instance != nil:
		value = r.doc.Instance.Time
	case r.doc.Baseline != nil:
		value = r.doc.Baseline.Time
	case r.doc.Deployment != nil:
		value = r.doc.Deployment.Time
	default:
		return time.Time{}, false
	}
	// The schema already validated any timestamp present.
	stamp, _ := time.Parse(time.RFC3339, value)
	return stamp, true
}

// The same-host instance name is reserved for staging. The deployment journal
// projects its class as the evidence environment, even on a production host.
// Production inventory and seed records also need this check because neither
// can legitimately identify a staging target.
func rejectStagingProductionTargets(records []record) error {
	for _, r := range records {
		d := r.doc
		if (d.Instance != nil && d.Instance.Instance == "staging") ||
			(d.Baseline != nil && d.Baseline.Instance == "staging") ||
			(d.Deployment != nil && d.Deployment.Instance == "staging" && d.Deployment.Environment != "staging") {
			return fmt.Errorf("%q identifies the reserved staging instance as a production target", r.file)
		}
	}
	return nil
}

func reviewedRecords(git runner, main, scope string, history []reviewCommit, fetchedAt time.Time, out io.Writer) ([]reviewedRecord, error) {
	seen := make(map[string]reviewCommit)
	for _, commit := range history {
		for _, change := range commit.changes {
			if err := change.checkAddition(); err != nil {
				return nil, evidenceDefect{err}
			}
			if _, exists := seen[change.file]; exists {
				return nil, evidenceDefect{fmt.Errorf("%q was added more than once", change.file)}
			}
			seen[change.file] = commit
		}
	}
	records, err := readRecords(git, main, scope)
	if targetErr := rejectStagingProductionTargets(records); targetErr != nil {
		// Reject the current inventory and candidate. For a prior directory,
		// the fallback scopes unknown baselines to its production names.
		return nil, evidenceDefect{targetErr}
	}
	if err != nil {
		return nil, err
	}
	reviewed := make([]reviewedRecord, 0, len(records))
	predecessors := make(map[string]time.Time)
	for _, r := range records {
		commit, ok := seen[r.file]
		if !ok {
			return nil, evidenceDefect{fmt.Errorf("%q has no addition on main's first-parent history", r.file)}
		}
		delete(seen, r.file)
		if len(reviewed) != 0 && commit.order < reviewed[len(reviewed)-1].order {
			return nil, evidenceDefect{fmt.Errorf("%q was added out of sequence on main's first-parent history", r.file)}
		}
		if err := checkRecordTime(r, fetchedAt); err != nil {
			return nil, evidenceDefect{err}
		}
		if stamp, timed := r.timestamp(); timed {
			parent, ok := predecessors[commit.id]
			if !ok {
				parent, err = predecessorTime(git, commit.id)
				if err != nil {
					return nil, err
				}
				predecessors[commit.id] = parent
			}
			if !parent.IsZero() && stamp.Before(parent) {
				if _, err := fmt.Fprintf(out, "Warning: %q records time %s before its first-parent commit's predecessor (%s)\n",
					r.file, stamp.Format(time.RFC3339), parent.Format(time.RFC3339)); err != nil {
					return nil, err
				}
			}
		}
		reviewed = append(reviewed, reviewedRecord{r, commit.order})
	}
	if len(seen) != 0 {
		return nil, evidenceDefect{fmt.Errorf("main's first-parent evidence history disagrees with its current tree")}
	}
	return reviewed, nil
}

func predecessorTime(git runner, commit string) (time.Time, error) {
	data, err := git.command("log", "--first-parent", "-2", "--format=%ct", commit)
	if err != nil {
		return time.Time{}, err
	}
	stamps := strings.Fields(string(data))
	if len(stamps) == 1 {
		return time.Time{}, nil // root commit
	}
	if len(stamps) != 2 {
		return time.Time{}, fmt.Errorf("cannot determine the predecessor commit time for %s", commit)
	}
	seconds, err := strconv.ParseInt(stamps[1], 10, 64)
	return time.Unix(seconds, 0).UTC(), err
}
