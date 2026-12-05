package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

const (
	candidate    = "v0.1.0-alpha.30"
	previousTag  = "v0.1.0-alpha.29"
	olderTag     = "v0.1.0-alpha.28"
	serverAsset  = "conchd_" + candidate + "_linux_amd64"
	clientAsset  = "conch_" + candidate + "_linux_amd64"
	desktopAsset = "conch-desktop_0.1.0.alpha.30_amd64.deb" // #nosec G101 -- fixture release filename
)

type fixture struct {
	t        *testing.T
	root     string
	git      runner
	commit   string
	base     schema.ReleaseEvidenceV1
	baseHash string
	prior    map[string]fixtureBase
}

type fixtureBase struct {
	manifest string
	hash     string
}

func put(t *testing.T, file string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, mode); err != nil { // #nosec G703 -- fixtures are written only under t.TempDir
		t.Fatal(err)
	}
}

func putJSON(t *testing.T, file string, value any) string {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, '\n')
	put(t, file, data, 0o644)
	return digest(data)
}

func (f fixture) gitRun(args ...string) string {
	f.t.Helper()
	output, err := f.git.command(args...)
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.TrimSpace(string(output))
}

func (f fixture) save(message string) {
	f.t.Helper()
	f.gitRun("add", "-A")
	f.gitRun("commit", "-qm", message)
}

func (f fixture) offMainCommit(ref string) string {
	f.t.Helper()
	f.gitRun("switch", "-q", "--detach", ref)
	f.gitRun("commit", "-qm", "off-main release commit", "--allow-empty")
	commit := f.gitRun("rev-parse", "HEAD")
	f.gitRun("switch", "-q", "main")
	return commit
}

func newFixture(t *testing.T, mode string) fixture {
	t.Helper()
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	repo := filepath.Join(root, "main")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{t: t, root: root, git: runner{ctx: t.Context(), dir: repo, bin: realGit,
		env: append(cleanEnv(func(key string) bool { return !strings.HasPrefix(key, "GIT_") }),
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Evidence Fixture", "GIT_AUTHOR_EMAIL=fixture@example.test",
			"GIT_COMMITTER_NAME=Evidence Fixture", "GIT_COMMITTER_EMAIL=fixture@example.test")}}
	f.gitRun("init", "--quiet", "--initial-branch=main", "--template=", "--object-format=sha1")
	put(t, filepath.Join(repo, migrationLock), []byte("1 baseline "+olderTag+"\n"), 0o644)
	f.save("older release")
	f.gitRun("tag", olderTag)
	if strings.HasPrefix(mode, "skipped-release") || mode == "rollback-baseline" {
		put(t, filepath.Join(repo, migrationLock), []byte("1 baseline "+olderTag+"\n2 fixture "+previousTag+"\n"), 0o644)
		f.save("previous release adds a migration")
	}
	f.gitRun("tag", previousTag)
	put(t, filepath.Join(repo, "candidate"), []byte("candidate\n"), 0o644)
	if mode == "changed-lock" {
		put(t, filepath.Join(repo, migrationLock), []byte("1 baseline "+olderTag+"\n2 fixture "+candidate+"\n"), 0o644)
	}
	f.save("candidate commit")
	f.gitRun("tag", "-am", "candidate release", candidate)
	f.commit = f.gitRun("rev-parse", "HEAD")
	f.makeRelease(mode)
	f.prior = make(map[string]fixtureBase)
	for _, tag := range []string{olderTag, previousTag} {
		f.prior[tag] = f.makePriorRelease(tag)
	}
	f.makeMatrix()
	for _, tool := range []string{"git", "gh"} {
		stub, err := os.ReadFile(filepath.Join("testdata", tool+".sh")) // #nosec G304 -- fixed test fixture names
		if err != nil {
			t.Fatal(err)
		}
		put(t, filepath.Join(bin, tool), stub, 0o700)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GH", filepath.Join(bin, "gh"))
	t.Setenv("GH_REPO", "some/fork")
	t.Setenv("GH_HOST", "wrong.example.test")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "url.https://wrong.example.test/.insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", releaseURL)
	t.Setenv("REAL_GIT", realGit)
	t.Setenv("FIXTURE_DIR", root)
	t.Setenv("FIXTURE_REPO", repo)
	t.Setenv("FIXTURE_TAG", candidate)
	t.Setenv("FIXTURE_MODE", mode)
	return f
}

func (f *fixture) makeRelease(mode string) {
	f.t.Helper()
	dir := filepath.Join(f.root, "release")
	names := []string{serverAsset, clientAsset, desktopAsset}
	if mode == "missing-desktop" {
		names = names[:2]
	}
	slices.Sort(names)
	assets := make(map[string]string)
	var checksums strings.Builder
	for _, name := range names {
		data := []byte("release content: " + name + "\n")
		put(f.t, filepath.Join(dir, name), data, 0o644)
		assets[name] = digest(data)
		fmt.Fprintf(&checksums, "%s  %s\n", assets[name], name)
	}
	put(f.t, filepath.Join(dir, checksumsFile), []byte(checksums.String()), 0o644)
	f.base = schema.ReleaseEvidenceV1{
		Type: schema.ReleaseEvidenceType, Version: 1, Kind: "base", Tag: candidate,
		CandidateSHA256: digest([]byte(checksums.String())),
		Base: &schema.ReleaseEvidenceBaseV1{
			Commit: f.commit, Assets: assets,
			CI: schema.ReleaseEvidenceCIV1{RunID: 10, RunAttempt: 2, Results: fixtureCIJobs()},
		},
	}
	switch mode {
	case "wrong-digest":
		f.base.CandidateSHA256 = strings.Repeat("0", 64)
	case "missing-results":
		delete(f.base.Base.CI.Results, "web-e2e (3/3)")
	case "skipped-result":
		f.base.Base.CI.Results["check"] = schema.ReleaseEvidenceJobV1{JobID: 200, Conclusion: "skipped"}
	case "doc-tag":
		f.base.Tag = previousTag
	}
	f.baseHash = putJSON(f.t, filepath.Join(dir, baseFile), f.base)
	put(f.t, filepath.Join(dir, "attested-base"), []byte(f.baseHash+"\n"), 0o644)
	put(f.t, filepath.Join(dir, "attested-source"), []byte(f.commit+"\n"), 0o644)
}

func fixtureCIJobs() map[string]schema.ReleaseEvidenceJobV1 {
	jobs := make(map[string]schema.ReleaseEvidenceJobV1)
	for i, name := range schema.ReleaseEvidenceGateNames() {
		jobs[name] = schema.ReleaseEvidenceJobV1{JobID: int64(i + 200), Conclusion: "success"}
	}
	return jobs
}

func (f fixture) makePriorRelease(tag string) fixtureBase {
	f.t.Helper()
	dir := filepath.Join(f.root, "prior", tag)
	asset := "conchd_" + tag + "_linux_amd64"
	assetHash := digest([]byte("conchd " + tag))
	checksums := []byte(assetHash + "  " + asset + "\n")
	put(f.t, filepath.Join(dir, checksumsFile), checksums, 0o644)
	manifest := digest(checksums)
	commit := f.gitRun("rev-parse", "refs/tags/"+tag)
	base := schema.ReleaseEvidenceV1{Type: schema.ReleaseEvidenceType, Version: 1, Kind: "base", Tag: tag,
		CandidateSHA256: manifest, Base: &schema.ReleaseEvidenceBaseV1{
			Commit: commit, Assets: map[string]string{asset: assetHash},
			CI: schema.ReleaseEvidenceCIV1{RunID: 9, RunAttempt: 1, Results: fixtureCIJobs()},
		}}
	hash := putJSON(f.t, filepath.Join(dir, baseFile), base)
	put(f.t, filepath.Join(dir, "attested-base"), []byte(hash+"\n"), 0o644)
	put(f.t, filepath.Join(dir, "attested-source"), []byte(commit+"\n"), 0o644)
	return fixtureBase{manifest: manifest, hash: hash}
}

func (f fixture) makeMatrix() {
	f.t.Helper()
	put(f.t, filepath.Join(f.root, "releases.json"), []byte(`[
		[{"tag_name":"v0.1.0-alpha.31","published_at":"2026-12-06T00:00:00Z"},
		 {"tag_name":"`+candidate+`","published_at":"2026-12-05T00:00:00Z"},
		 {"tag_name":"v0.1.0-alpha.99","draft":true,"published_at":"2026-12-04T00:00:00Z"}],
		[{"tag_name":"`+olderTag+`","published_at":"2026-12-02T00:00:00Z"},
		 {"tag_name":"`+previousTag+`","published_at":"2026-12-03T00:00:00Z"}]
	]`), 0o644)
	put(f.t, filepath.Join(f.root, "run.json"), []byte(`{
		"id":34,"path":".github/workflows/compat-matrix.yml","head_sha":"`+f.commit+`",
		"event":"workflow_dispatch","head_branch":"`+candidate+`","head_repository":{"full_name":"njdaniel/conch"},
		"status":"completed","conclusion":"success","run_attempt":1,"created_at":"2026-12-05T00:01:00Z"
	}`), 0o644)
	checks := `[{"name":"healthz","status":"pass","ok":true},
		{"name":"old_feature","status":"absent","ok":false,"missing_in":"%s"}]`
	var pairs []string
	for _, old := range []string{previousTag, olderTag} {
		pairs = append(pairs,
			fmt.Sprintf(`{"kind":"old-client","client":"conch","client_version":"%s","server_version":"%s","checks":%s}`,
				old, candidate, fmt.Sprintf(checks, old)),
			fmt.Sprintf(`{"kind":"new-client","client":"conch","client_version":"%s","server_version":"%s","checks":%s}`,
				candidate, old, fmt.Sprintf(checks, old)))
	}
	put(f.t, filepath.Join(f.root, "matrix.json"), []byte(fmt.Sprintf(`{
		"format":1,"candidate":"%s","candidate_source":"release","previous":["%s","%s"],
		"artifacts":[{"version":"%s","name":"%s","sha256":"%s","verified":true},
		             {"version":"%s","name":"%s","sha256":"%s","verified":true}],
		"pairs":[%s],"summary":{"incompatible":0}
	}`, candidate, previousTag, olderTag,
		candidate, serverAsset, f.base.Base.Assets[serverAsset],
		candidate, clientAsset, f.base.Base.Assets[clientAsset], strings.Join(pairs, ","))), 0o644)
}

func (f fixture) record(kind, prev string) schema.ReleaseEvidenceV1 {
	return schema.ReleaseEvidenceV1{
		Type: schema.ReleaseEvidenceType, Version: 1, Kind: kind, Tag: candidate,
		CandidateSHA256: f.base.CandidateSHA256, Prev: prev,
	}
}

func (f fixture) writeRecord(sequence int, doc schema.ReleaseEvidenceV1) string {
	f.t.Helper()
	return putJSON(f.t, filepath.Join(f.git.dir, evidenceRoot, doc.Tag,
		fmt.Sprintf("%02d-%s.json", sequence, doc.Kind)), doc)
}

func (f fixture) addPreviousDeployments(mode string) {
	f.t.Helper()
	links := map[string]string{olderTag: f.prior[olderTag].hash, previousTag: f.prior[previousTag].hash}
	sequence := make(map[string]int)
	appendDeployment := func(tag, instance, from, to, result, when string) {
		d := f.record("deployment", links[tag])
		d.Tag = tag
		d.CandidateSHA256 = f.prior[tag].manifest
		d.Deployment = &schema.ReleaseEvidenceDeploymentV1{
			Environment: "production", Instance: instance, FromTag: from, ToTag: to, Result: result,
			ExecutableSHA256: digest([]byte("conchd " + to)), Time: when, Operator: "workstation",
		}
		sequence[tag]++
		links[tag] = f.writeRecord(sequence[tag], d)
	}
	for i, instance := range []string{"alpha", "conch", "opctl"} {
		if mode != "seed-empty" {
			f.writeInstance(i+1, instance, "add", "2026-12-02T01:00:00Z")
		}
		switch {
		case strings.HasPrefix(mode, "seed-"):
			continue
		case mode == "unknown-baseline" && instance == "opctl":
			continue
		case strings.HasPrefix(mode, "skipped-release") && instance == "opctl":
			appendDeployment(olderTag, instance, "v0.1.0-alpha.27", olderTag, "ok", "2026-12-02T01:00:00Z")
		default:
			appendDeployment(previousTag, instance, olderTag, previousTag, "ok", "2026-12-03T01:00:00Z")
		}
	}
	if mode == "rollback-baseline" {
		appendDeployment(previousTag, "opctl", previousTag, olderTag, "rolled_back", "2026-12-04T01:00:00Z")
	}
	if mode != "seed-empty" {
		f.save("reviewed production deployments")
	}
}

func (f fixture) addRecords(mode string) string {
	f.t.Helper()
	f.gitRun("switch", "-qc", "reviewed-evidence")
	f.addPreviousDeployments(mode)
	matrix := f.record("matrix", f.baseHash)
	matrix.Matrix = &schema.ReleaseEvidenceMatrixV1{RunID: 34}
	link := f.writeRecord(1, matrix)
	if mode == "two-share-prev" {
		link = matrix.Prev
	}
	smoke := f.record("smoke", link)
	smoke.Smoke = &schema.ReleaseEvidenceSmokeV1{
		Healthz: "pass", DesktopSignIn: "pass", Message: "pass", Voice: "pass", MCP: "pass", PreviousDesktop: "exact-tag-refused",
	}
	if mode == "no-refusal" {
		smoke.Smoke.PreviousDesktop = "fail"
	}
	link = f.writeRecord(2, smoke)
	migration := f.record("migration", link)
	migration.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: previousTag, Result: "schema-unchanged"}
	switch mode {
	case "rehearsal-pass", "skipped-release-wrong-rehearsal":
		migration.Migration.Result = "pass"
	case "rehearsal-failed":
		migration.Migration.Result = "fail"
	}
	link = f.writeRecord(3, migration)
	if mode == "skipped-release-rehearsed" {
		migration = f.record("migration", link)
		migration.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: olderTag, Result: "pass"}
		link = f.writeRecord(4, migration)
	}
	if mode == "failed-deployment" || mode == "skipped-release-deployed" {
		from, result := previousTag, "failed"
		if mode == "skipped-release-deployed" {
			from, result = olderTag, "ok"
		}
		d := f.record("deployment", link)
		d.Deployment = &schema.ReleaseEvidenceDeploymentV1{
			Environment: "production", Instance: "opctl", FromTag: from, ToTag: candidate, Result: result,
			ExecutableSHA256: f.base.Base.Assets[serverAsset], Time: "2026-12-05T01:00:00Z", Operator: "workstation",
		}
		link = f.writeRecord(4, d)
	}
	f.save("reviewed evidence")
	f.gitRun("switch", "-q", "main")
	f.gitRun("merge", "-q", "--no-ff", "--no-edit", "reviewed-evidence")
	return link
}

func (f fixture) check(t *testing.T, wantError string) string {
	t.Helper()
	var out bytes.Buffer
	err := run(t.Context(), []string{"check", candidate}, &out)
	if wantError != "" {
		if err == nil || !strings.Contains(err.Error(), wantError) {
			t.Fatalf("want error %q, got %v\n%s", wantError, err, &out)
		}
		return out.String()
	}
	if err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	for _, line := range []string{"Fetched main " + f.gitRun("rev-parse", "HEAD"),
		"passed both CLI/server directions against " + previousTag, "passed both CLI/server directions against " + olderTag,
		"Previous desktop exact-tag refusal is expected", "Matching published desktop " + desktopAsset + " verified.",
		"Verified candidate " + candidate + " checksums.txt SHA-256 " + f.base.CandidateSHA256} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("missing %q from output:\n%s", line, &out)
		}
	}
	return out.String()
}

func TestPromotion(t *testing.T) {
	for _, tc := range []struct{ mode, want string }{
		{"valid", ""}, {"rehearsal-pass", ""},
		{"wrong-digest", "checksums.txt SHA-256 does not match"},
		{"missing-results", "missing required CI results"}, {"skipped-result", "requires one successful result"},
		{"rehearsal-failed", "rehearsal failed"}, {"changed-lock", "requires a passing rehearsal"},
		{"skipped-release", "migration from " + olderTag + " (production instance opctl) requires a passing rehearsal"},
		{"skipped-release-wrong-rehearsal", "migration from " + olderTag + " (production instance opctl) requires a passing rehearsal"},
		{"skipped-release-deployed", "migration from " + olderTag + " (production instance opctl) requires a passing rehearsal"},
		{"skipped-release-rehearsed", ""},
		{"rollback-baseline", "migration from " + olderTag + " (production instance opctl) requires a passing rehearsal"},
		{"unknown-baseline", "production instance opctl has no confirmed deployment baseline"},
		{"failed-deployment", "production instance opctl has no confirmed deployment baseline"},
		{"no-refusal", "record the previous desktop's exact-tag refusal"},
		{"missing-desktop", "matching published desktop"}, {"invalid-attestation", "attestation for release-evidence.json"},
		{"wrong-workflow", "attestation for release-evidence.json"}, {"wrong-ref", "attestation for release-evidence.json"},
		{"wrong-subject", "no verified attestation subject"}, {"doc-tag", "base document tag or kind does not match"},
		{"two-share-prev", "shares a prev SHA-256"},
		{"matrix-commit", "not a successful compat-matrix.yml run"}, {"matrix-workflow", "not a successful compat-matrix.yml run"},
		{"matrix-branch", "for the candidate tag and commit"}, {"matrix-missing-branch", "for the candidate tag and commit"},
		{"matrix-event", "triggered by workflow_dispatch"},
		{"matrix-conclusion", "not a successful compat-matrix.yml run"}, {"matrix-date", "not a successful compat-matrix.yml run"},
		{"missing-matrix-artifact", "gh run"}, {"matrix-candidate", "wrong candidate"},
		{"matrix-source", "wrong candidate"}, {"matrix-digest", "digests do not match"},
		{"matrix-previous", "wrong candidate"}, {"matrix-incompatible", "incompatible result"},
		{"matrix-missing-summary", "incompatible result"}, {"matrix-direction", "direction failed"},
		{"matrix-missing-direction", "requires one old-client direction"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			f := newFixture(t, tc.mode)
			f.addRecords(tc.mode)
			f.check(t, tc.want)
		})
	}
}

func TestHistoryAndHygiene(t *testing.T) {
	for _, change := range []string{"modified", "deleted", "renamed", "renamed-into-scope", "symlink", "gitlink", "executable", "oversize"} {
		t.Run(change, func(t *testing.T) {
			f := newFixture(t, "valid")
			f.addRecords("valid")
			first := filepath.Join(evidenceRoot, candidate, "01-matrix.json")
			tail := filepath.Join(evidenceRoot, candidate, "03-migration.json")
			added := filepath.Join(evidenceRoot, candidate, "04-deployment.json")
			switch change {
			case "modified":
				// A schema-valid edit to the tail leaves a consistent tree.
				doc := f.record("migration", f.lastPrev(tail))
				doc.Migration = &schema.ReleaseEvidenceMigrationV1{PreviousTag: previousTag, Result: "pass"}
				f.writeRecord(3, doc)
			case "deleted":
				f.gitRun("rm", "--", tail)
			case "renamed":
				f.gitRun("mv", "--", tail, "renamed.json")
			case "renamed-into-scope":
				put(t, filepath.Join(f.git.dir, "source.json"), []byte("{}\n"), 0o644)
				f.save("source outside evidence")
				f.gitRun("mv", "--", "source.json", added)
			case "symlink":
				if err := os.Symlink(filepath.Base(first), filepath.Join(f.git.dir, added)); err != nil {
					t.Fatal(err)
				}
			case "gitlink":
				f.gitRun("update-index", "--add", "--cacheinfo", "160000,"+f.commit+","+added)
			case "executable":
				put(t, filepath.Join(f.git.dir, added), []byte("{}\n"), 0o755)
			case "oversize":
				put(t, filepath.Join(f.git.dir, added), bytes.Repeat([]byte(" "), schema.ReleaseEvidenceMaxBytes+1), 0o644)
			}
			base := f.gitRun("rev-parse", "HEAD")
			if change == "gitlink" {
				f.gitRun("commit", "-qm", "gitlink")
			} else {
				f.save(change)
			}
			head := f.gitRun("rev-parse", "HEAD")
			if err := checkPR(t.Context(), f.git.dir, base, head); err == nil {
				t.Fatalf("PR hygiene accepted %s", change)
			}
			if change == "modified" || change == "deleted" || change == "renamed" {
				f.check(t, "evidence is append-only")
				// A restoration can recreate the exact final record yet still
				// fails when first-parent history demonstrates rewriting.
				f.gitRun("checkout", base, "--", tail)
				f.save("restore original tail")
				f.check(t, "evidence is append-only")
			}
			if change == "renamed-into-scope" {
				f.check(t, "was renamed")
			}
		})
	}
}

func (f fixture) lastPrev(file string) string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.git.dir, file)) // #nosec G304 -- test fixture path
	if err != nil {
		f.t.Fatal(err)
	}
	doc, err := schema.ParseReleaseEvidenceV1(data)
	if err != nil {
		f.t.Fatal(err)
	}
	return doc.Prev
}

func TestDeploymentAppendPreservesReleaseAssets(t *testing.T) {
	f := newFixture(t, "valid")
	link := f.addRecords("valid")
	t.Setenv("CONCH_SERVER_CONFIG_DIR", filepath.Join(f.root, "no-droplet-config"))
	t.Setenv("SSH", filepath.Join(f.root, "no-ssh"))
	cmd := exec.CommandContext(t.Context(), "../../ops/conch-server", "--env", "production", "evidence-check", candidate)
	out, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte(f.base.CandidateSHA256)) {
		t.Fatalf("workstation entry point: %v\n%s", err, out)
	}
	dir := filepath.Join(f.root, "release")
	baseline := make(map[string]string)
	for _, name := range []string{baseFile, checksumsFile, serverAsset, clientAsset, desktopAsset} {
		sum, err := fileDigest(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		baseline[name] = sum
	}
	d := f.record("deployment", link)
	d.Deployment = &schema.ReleaseEvidenceDeploymentV1{
		Environment: "staging", Instance: "alpha", FromTag: previousTag, ToTag: candidate,
		ExecutableSHA256: f.base.Base.Assets[serverAsset], Result: "ok", Time: "2026-12-05T01:00:00Z", Operator: "workstation",
	}
	before := f.gitRun("rev-parse", "HEAD")
	f.writeRecord(4, d)
	f.save("reviewed staging deployment")
	if err := checkPR(t.Context(), f.git.dir, before, f.gitRun("rev-parse", "HEAD")); err != nil {
		t.Fatal(err)
	}
	if out := f.check(t, ""); !strings.Contains(out, "Verified 4 reviewed records") {
		t.Fatal(out)
	}
	for name, want := range baseline {
		if got, err := fileDigest(filepath.Join(dir, name)); err != nil || got != want {
			t.Errorf("%s changed after adding deployment: %s, %v", name, got, err)
		}
	}
}
