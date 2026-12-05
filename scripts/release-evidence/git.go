package main

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

type record struct {
	file   string
	digest string
	doc    schema.ReleaseEvidenceV1
}

// Read the committed snapshot rather than following paths in a checkout.
func readRecords(git runner, ref, tag string) ([]record, error) {
	dir := evidenceRoot + "/" + tag
	data, err := git.command("ls-tree", "-r", "-t", "-l", "-z", ref, "--", dir)
	if err != nil {
		return nil, err
	}
	var records []record
	for _, entry := range nulFields(data) {
		metadata, file, found := strings.Cut(entry, "\t")
		fields := strings.Fields(metadata)
		if found && (file == dir || strings.HasPrefix(dir, file+"/")) &&
			len(fields) == 4 && fields[0] == "040000" && fields[1] == "tree" {
			continue
		}
		if !found || path.Dir(file) != dir || len(fields) != 4 || fields[0] != "100644" || fields[1] != "blob" {
			return nil, fmt.Errorf("%q must be a mode 100644 evidence file directly under %s", file, dir)
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil || size <= 0 || size > schema.ReleaseEvidenceMaxBytes {
			return nil, fmt.Errorf("%q exceeds the size limit or is empty", file)
		}
		contents, err := git.command("show", ref+":"+file)
		if err != nil {
			return nil, err
		}
		doc, err := schema.ParseReleaseEvidenceV1(contents)
		if err != nil {
			return nil, fmt.Errorf("%q: %w", file, err)
		}
		if doc.Kind == "base" || doc.Tag != tag {
			return nil, fmt.Errorf("%q must be an appended record for %s", file, tag)
		}
		records = append(records, record{file, digest(contents), doc})
	}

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
		if path.Base(r.file) != fmt.Sprintf("%02d-%s.json", i+1, r.doc.Kind) {
			return nil, fmt.Errorf("%q has the wrong sequence or kind in its filename", r.file)
		}
		if prevs[r.doc.Prev] {
			return nil, fmt.Errorf("%q shares a prev SHA-256 with another record", r.file)
		}
		prevs[r.doc.Prev] = true
		if i > 0 && (r.doc.Prev != records[i-1].digest || r.doc.CandidateSHA256 != records[0].doc.CandidateSHA256) {
			return nil, fmt.Errorf("%q has a broken chain link or candidate digest", r.file)
		}
	}
	return records, nil
}

func nulFields(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\x00"), "\x00")
}

func additions(data []byte, scope string) ([]string, error) {
	fields := nulFields(data)
	var files []string
	inScope := func(file string) bool {
		return file == scope || strings.HasPrefix(file, scope+"/")
	}
	for len(fields) >= 2 {
		status, file := strings.TrimSpace(fields[0]), fields[1]
		fields = fields[2:]
		if strings.HasPrefix(status, "R") || strings.HasPrefix(status, "C") {
			if len(fields) == 0 {
				return nil, fmt.Errorf("incomplete evidence history or diff")
			}
			if inScope(file) || inScope(fields[0]) {
				return nil, fmt.Errorf("%q was renamed or copied (evidence is append-only)", file)
			}
			fields = fields[1:]
			continue
		}
		if inScope(file) {
			if status != "A" {
				return nil, fmt.Errorf("%q was modified, deleted or renamed (evidence is append-only)", file)
			}
			files = append(files, file)
		}
	}
	if len(fields) != 0 {
		return nil, fmt.Errorf("incomplete evidence history or diff")
	}
	return files, nil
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
	files, err := additions(data, evidenceRoot)
	if err != nil {
		return err
	}
	tags := make(map[string]bool)
	for _, file := range files {
		parts := strings.Split(strings.TrimPrefix(file, evidenceRoot+"/"), "/")
		if len(parts) != 2 || !schema.ValidReleaseEvidenceTag(parts[0]) {
			return fmt.Errorf("%q must be under releases/evidence/TAG", file)
		}
		tags[parts[0]] = true
	}
	for tag := range tags {
		if _, err := readRecords(git, head, tag); err != nil {
			return err
		}
	}
	return nil
}

func verifyHistory(git runner, head, tag string, records []record) error {
	data, err := git.command("log", "--first-parent", "--full-history", "--diff-merges=first-parent",
		"--root", "--format=", "--name-status", "--find-renames", "-l0", "--full-diff", "-z", head, "--", evidenceRoot+"/"+tag)
	if err != nil {
		return err
	}
	files, err := additions(data, evidenceRoot+"/"+tag)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for _, file := range files {
		if seen[file] {
			return fmt.Errorf("%q was added more than once", file)
		}
		seen[file] = true
	}
	for _, r := range records {
		if !seen[r.file] {
			return fmt.Errorf("%q has no addition on main's first-parent history", r.file)
		}
		delete(seen, r.file)
	}
	if len(seen) != 0 {
		return fmt.Errorf("main's first-parent evidence history disagrees with its current tree")
	}
	return nil
}

func fetchMain(ctx context.Context, dir string) (runner, string, error) {
	env := cleanEnv(func(key string) bool { return !strings.HasPrefix(key, "GIT_") })
	env = append(env, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0")
	git := runner{ctx: ctx, dir: dir, bin: "git", env: env}
	if _, err := git.command("init", "--bare", "--quiet", "--template=", "--object-format=sha1"); err != nil {
		return git, "", err
	}
	if err := fetch(git, "refs/heads/main"); err != nil {
		return git, "", err
	}
	shallow, err := git.command("rev-parse", "--is-shallow-repository")
	if err != nil {
		return git, "", err
	}
	if strings.TrimSpace(string(shallow)) != "false" {
		return git, "", fmt.Errorf("cannot verify evidence in a shallow repository")
	}
	main, err := git.command("rev-parse", "--verify", "refs/heads/main^{commit}")
	return git, strings.TrimSpace(string(main)), err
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
