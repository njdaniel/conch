package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

type record struct {
	file   string
	digest string
	doc    schema.ReleaseEvidenceV1
}

const instancesDir = "instances"

type evidenceDefect struct{ error }

// Read the committed snapshot rather than following paths in a checkout.
// Return decoded records even if the directory is defective, so the
// production check can identify which instances the defect affects.
// Keep an entry for files that cannot be decoded so they can also quarantine.
func scanRecords(git runner, ref, scope string) ([]record, error) {
	dir := evidenceRoot + "/" + scope
	data, err := git.command("ls-tree", "-r", "-t", "-l", "-z", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	var records []record
	var defects error
	for _, entry := range nulFields(data) {
		metadata, file, found := strings.Cut(entry, "\t")
		fields := strings.Fields(metadata)
		if found && (file == dir || strings.HasPrefix(dir, file+"/")) &&
			len(fields) == 4 && fields[0] == "040000" && fields[1] == "tree" {
			continue
		}
		if !found || path.Dir(file) != dir || len(fields) != 4 || fields[0] != "100644" || fields[1] != "blob" {
			defects = errors.Join(defects, fmt.Errorf("%q must be a mode 100644 evidence file directly under %s", file, dir))
		}
		if found && len(fields) == 4 && fields[1] == "tree" {
			continue // The recursive listing will account for the files in this directory.
		}
		if len(fields) != 4 || fields[1] != "blob" {
			records = append(records, record{file: file})
			continue
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil || size <= 0 || size > schema.ReleaseEvidenceMaxBytes {
			defects = errors.Join(defects, fmt.Errorf("%q exceeds the size limit or is empty", file))
			records = append(records, record{file: file})
			continue
		}
		contents, err := git.command("cat-file", "blob", fields[2])
		if err != nil {
			return nil, err
		}
		doc, err := schema.ParseReleaseEvidenceV1(contents)
		if err != nil {
			defects = errors.Join(defects, fmt.Errorf("%q: %w", file, err))
			// The strict parser can stop at a shape error before decoding the
			// instance name. A best-effort decode is only used to quarantine.
			doc = quarantineRecord(contents)
		}
		records = append(records, record{file, digest(contents), doc})
	}
	if defects != nil {
		return records, evidenceDefect{defects}
	}
	return records, nil
}

func quarantineRecord(contents []byte) schema.ReleaseEvidenceV1 {
	// JSON fields must match exactly, even for a rejected record.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(contents, &fields); err != nil {
		return schema.ReleaseEvidenceV1{}
	}
	var doc schema.ReleaseEvidenceV1
	var deployment, baseline map[string]string
	if err := json.Unmarshal(fields["deployment"], &deployment); err == nil {
		doc.Deployment = &schema.ReleaseEvidenceDeploymentV1{Instance: quarantineInstanceName(deployment["instance"]), Environment: deployment["environment"]}
	}
	if err := json.Unmarshal(fields["baseline"], &baseline); err == nil {
		doc.Baseline = &schema.ReleaseEvidenceBaselineV1{Instance: quarantineInstanceName(baseline["instance"])}
	}
	return doc
}

func quarantineInstanceName(name string) string {
	// Validate only the name by supplying the other fields of a valid instance record.
	data, err := json.Marshal(schema.ReleaseEvidenceV1{
		Type: schema.ReleaseEvidenceType, Version: schema.ReleaseEvidenceVersion, Kind: "instance",
		Instance: &schema.ReleaseEvidenceInstanceV1{Environment: "production", Instance: name, Action: "add", Time: "2000-01-01T00:00:00Z"},
	})
	if err != nil {
		return ""
	}
	if _, err := schema.ParseReleaseEvidenceV1(data); err != nil {
		return ""
	}
	return name
}

func readRecords(git runner, ref, scope string) ([]record, error) {
	records, err := scanRecords(git, ref, scope)
	if err != nil {
		return records, err
	}
	if err := validateRecordChain(records, scope); err != nil {
		return records, evidenceDefect{err}
	}
	return records, nil
}

func validateRecordChain(records []record, scope string) error {
	// Numeric ordering also handles directories that roll past 99 records.
	slices.SortFunc(records, func(a, b record) int {
		seq := func(r record) string {
			prefix, _, _ := strings.Cut(path.Base(r.file), "-")
			return prefix
		}
		x, y := seq(a), seq(b)
		if len(x) != len(y) {
			return len(x) - len(y)
		}
		return strings.Compare(x, y)
	})
	prevs := make(map[string]bool)
	for i, r := range records {
		if scope == instancesDir {
			if r.doc.Instance == nil || path.Base(r.file) != fmt.Sprintf("%02d-%s-%s.json", i+1, r.doc.Instance.Instance, r.doc.Instance.Action) {
				return fmt.Errorf("%q has the wrong sequence, instance or action in its filename", r.file)
			}
			continue
		}
		if r.doc.Kind == "base" || r.doc.Tag != scope {
			return fmt.Errorf("%q must be an appended record for %s", r.file, scope)
		}
		if path.Base(r.file) != fmt.Sprintf("%02d-%s.json", i+1, r.doc.Kind) {
			return fmt.Errorf("%q has the wrong sequence or kind in its filename", r.file)
		}
		if (records[0].doc.Baseline != nil) != (r.doc.Baseline != nil) {
			return fmt.Errorf("%q mixes baseline records with release evidence rooted in a CI base", r.file)
		}
		if i == 0 && r.doc.Baseline != nil && r.doc.Prev != "" {
			return fmt.Errorf("%q must start the baseline chain without prev", r.file)
		}
		if prevs[r.doc.Prev] {
			return fmt.Errorf("%q shares a prev SHA-256 with another record", r.file)
		}
		prevs[r.doc.Prev] = true
		if i > 0 && (r.doc.Prev != records[i-1].digest || r.doc.CandidateSHA256 != records[0].doc.CandidateSHA256) {
			return fmt.Errorf("%q has a broken chain link or candidate digest", r.file)
		}
	}
	return nil
}

func nulFields(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

type fileChange struct {
	file   string
	status string
}

func evidenceChanges(data []byte) ([]fileChange, error) {
	fields := nulFields(data)
	var changes []fileChange
	add := func(file, status string) {
		if file == evidenceRoot || strings.HasPrefix(file, evidenceRoot+"/") {
			changes = append(changes, fileChange{file, status})
		}
	}
	for len(fields) >= 2 {
		status, file := strings.TrimSpace(fields[0]), fields[1]
		fields = fields[2:]
		add(file, status)
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if len(fields) == 0 {
				return nil, fmt.Errorf("incomplete evidence history or diff")
			}
			add(fields[0], status)
			fields = fields[1:]
		}
	}
	if len(fields) != 0 {
		return nil, fmt.Errorf("incomplete evidence history or diff")
	}
	return changes, nil
}

func (c fileChange) checkAddition() error {
	if strings.HasPrefix(c.status, "R") || strings.HasPrefix(c.status, "C") {
		return fmt.Errorf("%q was renamed or copied (evidence is append-only)", c.file)
	}
	if c.status != "A" {
		return fmt.Errorf("%q was modified, deleted or renamed (evidence is append-only)", c.file)
	}
	return nil
}

func evidenceScope(file string) (string, error) {
	relative, found := strings.CutPrefix(file, evidenceRoot+"/")
	scope, _, _ := strings.Cut(relative, "/")
	if !found || (scope != instancesDir && !schema.ValidReleaseEvidenceTag(scope)) {
		return "", fmt.Errorf("%q must be under releases/evidence/TAG or releases/evidence/instances", file)
	}
	return scope, nil
}

func checkPR(ctx context.Context, repo, base, head string) error {
	// CI supplies the merge ref and its first parent, never PR arguments.
	// Drop inherited GIT_* variables (GIT_DIR, GIT_INDEX_FILE, ...) so git
	// reads the repository in dir, even when run from a git hook.
	git := runner{ctx: ctx, dir: repo, bin: "git", env: cleanEnv(func(key string) bool { return !strings.HasPrefix(key, "GIT_") })}
	data, err := git.command("diff", "--name-status", "--find-renames", "-l0", "-z", base, head, "--")
	if err != nil {
		return err
	}
	changes, err := evidenceChanges(data)
	if err != nil {
		return err
	}
	scopes := make(map[string]bool)
	now := time.Now()
	for _, c := range changes {
		if err := c.checkAddition(); err != nil {
			return err
		}
		scope, err := evidenceScope(c.file)
		if err != nil {
			return err
		}
		scopes[scope] = true
	}
	gh := releaseClient(ctx, ".")
	var seedGit runner
	var seedFirstParents map[string]bool
	for scope := range scopes {
		records, err := readRecords(git, head, scope)
		if err != nil {
			return err
		}
		for _, r := range records {
			if err := checkRecordTime(r, now); err != nil {
				return err
			}
		}
		if scope == instancesDir || len(records) == 0 {
			continue
		}
		dir, err := os.MkdirTemp("", "conch-release-evidence-hygiene-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(dir) }()
		root, err := verifyPublishedRoot(gh, scope, dir, records[0])
		if err != nil {
			return err
		}
		if root.base.Base != nil {
			for _, r := range records {
				if err := verifyDeploymentExecutable(r, root.base); err != nil {
					return err
				}
			}
			continue
		}
		// CI's shallow checkout cannot establish ancestry for seed tags.
		if seedFirstParents == nil {
			seedRepo := filepath.Join(dir, "repo")
			if err := os.Mkdir(seedRepo, 0o700); err != nil {
				return err
			}
			var seedMain string
			seedGit, seedMain, _, err = fetchMain(ctx, seedRepo)
			if err != nil {
				return err
			}
			seedFirstParents, err = mainFirstParents(seedGit, seedMain)
			if err != nil {
				return err
			}
		}
		if err := verifySeed(seedGit, seedFirstParents, dir, scope, root.seedAttestations, records); err != nil {
			return err
		}
	}
	return nil
}

func fetchMain(ctx context.Context, dir string) (runner, string, time.Time, error) {
	env := cleanEnv(func(key string) bool { return !strings.HasPrefix(key, "GIT_") })
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	git := runner{ctx: ctx, dir: dir, bin: "git", env: env}
	if _, err := git.command("init", "--bare", "--quiet", "--template=", "--object-format=sha1"); err != nil {
		return git, "", time.Time{}, err
	}
	if err := fetch(git, "refs/heads/main"); err != nil {
		return git, "", time.Time{}, err
	}
	fetchedAt := time.Now()
	shallow, err := git.command("rev-parse", "--is-shallow-repository")
	if err != nil {
		return git, "", time.Time{}, err
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return git, "", time.Time{}, fmt.Errorf("cannot verify evidence in a shallow repository")
	}
	main, err := git.command("rev-parse", "--verify", "refs/heads/main^{commit}")
	return git, strings.TrimSpace(string(main)), fetchedAt, err
}

func fetch(git runner, ref string) error {
	// No inherited Git settings, templates, origin, tag auto-follow, or
	// redirects may choose a different source for this trust decision.
	_, err := git.command("-c", "protocol.allow=never", "-c", "protocol.https.allow=always",
		"-c", "http.followRedirects=false", "fetch", "--quiet", "--no-tags", "--", releaseURL, ref+":"+ref)
	return err
}

func fetchTag(git runner, tag string) (string, error) {
	ref := "refs/tags/" + tag
	if err := fetch(git, ref); err != nil {
		return "", err
	}
	commit, err := git.command("rev-parse", "--verify", ref+"^{commit}")
	return strings.TrimSpace(string(commit)), err
}
