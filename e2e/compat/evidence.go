package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// The evidence file is this harness's own report, read by people and by a
// later step of #2147 (the published matrix); it is not a conchd wire shape,
// so it lives here and not in pkg/schema. format is bumped when a field
// changes meaning or goes away.
const evidenceFormat = 1

// The kinds of pair the matrix runs.
const (
	kindBaseline  = "baseline"   // a release's CLI against its own conchd
	kindOldClient = "old-client" // a previous CLI against the candidate conchd
	kindNewClient = "new-client" // the candidate CLI against a previous conchd
	kindMigration = "migration"  // a previous conchd's database under the candidate conchd
	kindDesktop   = "desktop-gate"
)

// The outcome of one check.
const (
	statusPass   = "pass"
	statusFail   = "fail"   // did not hold, with no evidence that a previous release lacks it
	statusAbsent = "absent" // a previous release has no route or command for it (MissingIn)
	statusPinned = "pinned" // the desktop's exact-tag gate, by design until step 3b
)

// checkSetup is the check a pair records when its set-up failed and nothing
// else could run.
const checkSetup = "setup"

// Evidence is compat-evidence.json: one candidate against its previous
// releases.
type Evidence struct {
	Format int `json:"format"`
	// Candidate is the version the candidate binaries state: a tag, or
	// git describe of the checkout for a local build.
	Candidate string `json:"candidate"`
	// CandidateSource is "release" or "local build".
	CandidateSource string     `json:"candidate_source"`
	Previous        []string   `json:"previous"`
	Artifacts       []Artifact `json:"artifacts"`
	Pairs           []Pair     `json:"pairs"`
	Summary         Summary    `json:"summary"`
	GeneratedAt     string     `json:"generated_at"`
}

// Artifact is one binary the matrix ran, with the digest it was run at.
// Verified means the digest matched the release's checksums.txt; a local
// build has none to match. Attestation says whether its build provenance
// was checked: "verified" (gh attestation verify, pinned to release.yml and
// the tag), "not checked" with the reason, or empty for a local build.
type Artifact struct {
	Version     string `json:"version"`
	Name        string `json:"name"`
	SHA256      string `json:"sha256"`
	Verified    bool   `json:"verified"`
	Attestation string `json:"attestation,omitempty"`
}

// Pair is one client against one server, and what held.
type Pair struct {
	Kind          string  `json:"kind"`
	Client        string  `json:"client"`
	ClientVersion string  `json:"client_version"`
	ServerVersion string  `json:"server_version"`
	Checks        []Check `json:"checks"`
}

// Check is one step of a pair's smoke. OK is false only for a check that did
// not hold; a pinned desktop gate is not a failure (Status says which).
// MissingIn names the version that does not have what the check needs, and
// is set only on positive evidence of that: conchd answering the check's
// route with its router's own 404 or 405 (no handler at all), or the CLI
// refusing the command as unknown. Detail then says which.
type Check struct {
	Name      string `json:"name"`
	OK        bool   `json:"ok"`
	Status    string `json:"status"`
	MissingIn string `json:"missing_in,omitempty"`
	Detail    string `json:"detail"`
}

// Summary counts the checks by status. Incompatible is the count of fail.
type Summary struct {
	Passed       int `json:"passed"`
	Incompatible int `json:"incompatible"`
	Absent       int `json:"absent"`
	Pinned       int `json:"pinned"`
}

// assemble classifies every check and counts them. A failing check is
// absent only when the check itself showed that a previous release lacks
// what it needs (MissingIn names a version other than the candidate); a
// failure in another release's baseline never excuses one here. Set-up and
// migration checks are never absent: set-up runs before any check, and a
// migration runs the candidate's binaries alone. Every other failure is a
// fail.
func assemble(candidate, source string, previous []string, artifacts []Artifact, pairs []Pair, now time.Time) Evidence {
	var sum Summary
	out := make([]Pair, len(pairs))
	for i, p := range pairs {
		q := p
		q.Checks = make([]Check, len(p.Checks))
		for j, c := range p.Checks {
			switch {
			case c.Status == statusPinned:
				c.OK = true
			case c.OK:
				c.Status = statusPass
			case c.MissingIn != "" && c.MissingIn != candidate && c.Name != checkSetup && p.Kind != kindMigration:
				c.Status = statusAbsent
			default:
				c.Status = statusFail
			}
			switch c.Status {
			case statusPass:
				sum.Passed++
			case statusAbsent:
				sum.Absent++
			case statusPinned:
				sum.Pinned++
			default:
				sum.Incompatible++
			}
			q.Checks[j] = c
		}
		out[i] = q
	}
	if artifacts == nil {
		artifacts = []Artifact{}
	}
	return Evidence{
		Format:          evidenceFormat,
		Candidate:       candidate,
		CandidateSource: source,
		Previous:        append([]string{}, previous...),
		Artifacts:       artifacts,
		Pairs:           out,
		Summary:         sum,
		GeneratedAt:     now.UTC().Format(time.RFC3339),
	}
}

// marshalEvidence is the file's text.
func marshalEvidence(e Evidence) ([]byte, error) {
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// markdown is the human summary of the same evidence.
func markdown(e Evidence) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Compatibility matrix: %s\n\n", e.Candidate)
	fmt.Fprintf(&b, "Candidate %s (%s) against %s. Generated %s.\n\n", e.Candidate, e.CandidateSource, strings.Join(e.Previous, ", "), e.GeneratedAt)
	fmt.Fprintf(&b, "**%d passed, %d incompatible, %d absent in a release, %d pinned.**\n\n",
		e.Summary.Passed, e.Summary.Incompatible, e.Summary.Absent, e.Summary.Pinned)
	b.WriteString("Absent: that release has no route or command for the check (its conchd router answers 404 or 405, or its CLI does not know the command).\n")
	b.WriteString("Pinned: the desktop's exact-tag server gate, by design until step 3b of #2147.\n\n")
	b.WriteString("| Kind | Client | Server | Result |\n| --- | --- | --- | --- |\n")
	for _, p := range e.Pairs {
		fmt.Fprintf(&b, "| %s | %s %s | conchd %s | %s |\n", p.Kind, p.Client, p.ClientVersion, p.ServerVersion, pairResult(p))
	}
	var notes []string
	for _, p := range e.Pairs {
		for _, c := range p.Checks {
			if c.Status == statusPass {
				continue
			}
			notes = append(notes, fmt.Sprintf("- %s, %s %s on conchd %s, `%s` %s: %s",
				p.Kind, p.Client, p.ClientVersion, p.ServerVersion, c.Name, c.Status, oneLine(c.Detail)))
		}
	}
	if len(notes) > 0 {
		b.WriteString("\n## Not passed\n\n")
		b.WriteString(strings.Join(notes, "\n"))
		b.WriteString("\n")
	}
	if len(e.Artifacts) > 0 {
		b.WriteString("\n## Artifacts\n\n| Version | File | sha256 | Checked against checksums.txt | Build provenance |\n| --- | --- | --- | --- | --- |\n")
		for _, a := range e.Artifacts {
			v := "no (local build)"
			if a.Verified {
				v = "yes"
			}
			att := a.Attestation
			if att == "" {
				att = "-"
			}
			fmt.Fprintf(&b, "| %s | %s | `%s` | %s | %s |\n", a.Version, a.Name, a.SHA256, v, oneLine(att))
		}
	}
	return b.String()
}

func pairResult(p Pair) string {
	counts := map[string]int{}
	for _, c := range p.Checks {
		counts[c.Status]++
	}
	var parts []string
	for _, s := range []string{statusPass, statusFail, statusAbsent, statusPinned} {
		if counts[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[s], s))
		}
	}
	return strings.Join(parts, ", ")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "|", `\|`)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	return s
}

// release is one published GitHub release, as gh release list --json
// tagName,isDraft,publishedAt gives it.
type release struct {
	TagName     string    `json:"tagName"`
	IsDraft     bool      `json:"isDraft"`
	PublishedAt time.Time `json:"publishedAt"`
}

// previousTags picks the n newest published releases before the candidate:
// before its own publication when the candidate is a release, or simply the
// newest when it is a local build. Drafts are never picked.
func previousTags(releases []release, candidate string, n int) []string {
	var cutoff time.Time
	for _, r := range releases {
		if r.TagName == candidate && !r.IsDraft {
			cutoff = r.PublishedAt
		}
	}
	var pick []release
	for _, r := range releases {
		if r.IsDraft || r.TagName == candidate {
			continue
		}
		if !cutoff.IsZero() && !r.PublishedAt.Before(cutoff) {
			continue
		}
		pick = append(pick, r)
	}
	sort.SliceStable(pick, func(i, j int) bool { return pick[i].PublishedAt.After(pick[j].PublishedAt) })
	tags := []string{}
	for i := 0; i < len(pick) && i < n; i++ {
		tags = append(tags, pick[i].TagName)
	}
	return tags
}

// previousList is -previous as given: trimmed, without repeats, and without
// the candidate's own version, which is never its own previous release.
func previousList(flagValue, candidate string) []string {
	seen := map[string]bool{candidate: true}
	tags := []string{}
	for _, t := range strings.Split(flagValue, ",") {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		tags = append(tags, t)
	}
	return tags
}

// parseChecksums reads a sha256sum listing: "<hex>  <name>", where the name
// may carry a leading "./" or "*" (binary mode).
func parseChecksums(text string) map[string]string {
	sums := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(text))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 || len(f[0]) != 64 {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(f[1], "*"), "./")
		sums[name] = strings.ToLower(f[0])
	}
	return sums
}

// desktopList is the shape of desktop/build/compat.json and
// compat-extra.json, owned by desktop/main/compat.ts.
type desktopList struct {
	Version int      `json:"version"`
	Servers []string `json:"servers"`
}

// desktopAdmission is the pinned check of a desktop at one version against a
// server at another: the servers that desktop's packaged list admits, and
// whether the server is among them. It is evidence of the current gate, never
// a failure: the gate is exact-tag by design until step 3b.
func desktopAdmission(desktop string, admits []string, server string) Check {
	listed := false
	for _, s := range admits {
		if s == server {
			listed = true
		}
	}
	verdict := "not listed: the packaged desktop refuses this server"
	if listed {
		verdict = "listed: the packaged desktop admits this server"
	}
	if admits == nil {
		verdict = "the desktop's list could not be read"
	}
	return Check{
		Name:   "exact-tag gate",
		OK:     true,
		Status: statusPinned,
		Detail: fmt.Sprintf("pinned (by design until step 3b): desktop %s admits [%s]; conchd %s is %s",
			desktop, strings.Join(admits, ", "), server, verdict),
	}
}
