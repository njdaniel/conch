// Command compat is the cross-release compatibility matrix (issue #2374, step
// 1 of #2147; docs/reports/2026-11-23-component-versioning-audit.md). It
// records evidence and changes no behaviour: no gate reads its output yet.
//
// For a candidate (this checkout's build, or a release tag) and the previous
// published releases (the two newest before it by default), it runs a
// protocol-level smoke of the conch CLI against conchd for every pairing:
//
//   - baseline: each release's CLI against its own conchd;
//   - old-client: a previous CLI against the candidate conchd;
//   - new-client: the candidate CLI against a previous conchd;
//   - migration: a previous conchd's database, with a message in it, served
//     by the candidate conchd;
//   - desktop-gate: what each packaged desktop's exact-tag server list
//     admits. That gate is exact by design until step 3b, so it is recorded
//     as pinned, never as a failure.
//
// The smoke is whoami, a channel send seen live by another member's tail,
// and a direct message opened, sent, read in history and marked read, plus
// the versions the binaries state against the ones the matrix ran them as.
// Every conchd is a fresh one on 127.0.0.1 with its own data directory; the
// set-up (a channel and two people who joined through member links) goes
// through the server's own REST API, never through the client under test.
//
// A failing check is a fail unless the check itself proves a previous
// release lacks what it needs: that release's conchd router has no handler
// for the check's route (a plain 404 or 405 where a handler answers JSON),
// or its CLI does not know the command. Then it is absent. A failure in some
// baseline never excuses another, and set-up and migration checks are never
// absent.
//
// Release binaries come from `gh release download` and are checked against
// the release's checksums.txt, and their build provenance with gh
// attestation verify (pinned to release.yml and the tag) where gh has it,
// before anything runs them. A local candidate
// is built from this checkout with its git describe as the version.
//
// It writes <out>/<candidate>/compat-evidence.json and compat-summary.md, and
// exits 0 when the matrix ran, whatever it found, unless -strict is given:
// then any fail exits 1. Run it from the module root:
//
//	go run ./e2e/compat [-candidate local|<tag>] [-previous <tag>,<tag>] [-n 2] [-out compat-out]
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func main() {
	os.Exit(realMain())
}

type options struct {
	candidate string
	previous  string
	n         int
	out       string
	repo      string
	strict    bool
	migration bool
}

func realMain() int {
	var o options
	flag.StringVar(&o.candidate, "candidate", "local", `"local" (build this checkout) or a release tag`)
	flag.StringVar(&o.previous, "previous", "", "comma-separated previous release tags (default: the -n newest releases before the candidate)")
	flag.IntVar(&o.n, "n", 2, "how many previous releases when -previous is not given")
	flag.StringVar(&o.out, "out", "compat-out", "directory for the evidence")
	flag.StringVar(&o.repo, "repo", "", "the GitHub repository for gh (default: gh's own choice for this checkout)")
	flag.BoolVar(&o.strict, "strict", false, "exit 1 when any check fails (an absent or pinned one does not)")
	flag.BoolVar(&o.migration, "migration", true, "also run each previous database under the candidate conchd")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e, err := run(ctx, o)
	if err != nil {
		fmt.Fprintln(os.Stderr, "compat: FAIL:", err)
		return 1
	}
	fmt.Printf("compat: %s: %d passed, %d incompatible, %d absent, %d pinned\n",
		e.Candidate, e.Summary.Passed, e.Summary.Incompatible, e.Summary.Absent, e.Summary.Pinned)
	if o.strict && e.Summary.Incompatible > 0 {
		return 1
	}
	return 0
}

// build is one version's pair of binaries.
type build struct {
	version, conch, conchd string
}

func run(ctx context.Context, o options) (Evidence, error) {
	if _, err := os.Stat("go.mod"); err != nil {
		return Evidence{}, errors.New("run this from the module root: go run ./e2e/compat")
	}
	work, err := os.MkdirTemp("", "conch-compat-")
	if err != nil {
		return Evidence{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	var artifacts []Artifact
	var cand build
	source := "release"
	if o.candidate == "local" {
		source = "local build"
		cand, artifacts, err = buildLocal(ctx, work)
	} else {
		cand, artifacts, err = download(ctx, o.repo, o.candidate, filepath.Join(work, "release-"+safeName(o.candidate)))
	}
	if err != nil {
		return Evidence{}, fmt.Errorf("candidate %s: %w", o.candidate, err)
	}

	// The previous releases are chosen against the version the candidate
	// states, so a local build of a tagged commit is not compared with its
	// own release.
	var previous []string
	if o.previous != "" {
		previous = previousList(o.previous, cand.version)
	} else {
		releases, err := listReleases(ctx, o.repo)
		if err != nil {
			return Evidence{}, err
		}
		previous = previousTags(releases, cand.version, o.n)
	}
	if len(previous) == 0 {
		return Evidence{}, errors.New("no previous release to compare with")
	}
	var prev []build
	for _, tag := range previous {
		b, arts, err := download(ctx, o.repo, tag, filepath.Join(work, "release-"+safeName(tag)))
		if err != nil {
			return Evidence{}, fmt.Errorf("previous %s: %w", tag, err)
		}
		prev = append(prev, b)
		artifacts = append(artifacts, arts...)
	}

	var pairs []Pair
	say := func(p Pair) {
		pairs = append(pairs, p)
		fmt.Printf("  %-12s %-13s %-28s conchd %-28s %s\n", p.Kind, p.Client, p.ClientVersion, p.ServerVersion, pairResult(classified(p, cand.version)))
	}
	fmt.Printf("compat: candidate %s (%s) against %s\n", cand.version, source, strings.Join(previous, ", "))

	p, err := pairRun(ctx, work, kindBaseline, cand, cand)
	if err != nil {
		return Evidence{}, err
	}
	say(p)
	candAdmits := desktopAdmitsLocal()
	if source == "release" {
		candAdmits = desktopAdmitsAt(ctx, cand.version)
	}
	for _, b := range prev {
		for _, pr := range []struct {
			kind           string
			client, server build
		}{
			{kindBaseline, b, b},
			{kindOldClient, b, cand},
			{kindNewClient, cand, b},
		} {
			p, err := pairRun(ctx, work, pr.kind, pr.client, pr.server)
			if err != nil {
				return Evidence{}, err
			}
			say(p)
		}
		if o.migration {
			p, err := migrationRun(ctx, work, b, cand)
			if err != nil {
				return Evidence{}, err
			}
			say(p)
		}
		say(Pair{Kind: kindDesktop, Client: "conch-desktop", ClientVersion: b.version, ServerVersion: cand.version,
			Checks: []Check{desktopAdmission(b.version, desktopAdmitsAt(ctx, b.version), cand.version)}})
		say(Pair{Kind: kindDesktop, Client: "conch-desktop", ClientVersion: cand.version, ServerVersion: b.version,
			Checks: []Check{desktopAdmission(cand.version, candAdmits, b.version)}})
		if ctx.Err() != nil {
			return Evidence{}, ctx.Err()
		}
	}

	e := assemble(cand.version, source, previous, artifacts, pairs, time.Now())
	dir := filepath.Join(o.out, safeName(cand.version))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return Evidence{}, err
	}
	data, err := marshalEvidence(e)
	if err != nil {
		return Evidence{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "compat-evidence.json"), data, 0o600); err != nil {
		return Evidence{}, err
	}
	if err := os.WriteFile(filepath.Join(dir, "compat-summary.md"), []byte(markdown(e)), 0o600); err != nil {
		return Evidence{}, err
	}
	fmt.Printf("compat: wrote %s\n", dir)
	return e, nil
}

// classified is p as assemble classifies it, for the progress line: each
// check's status depends on the check alone.
func classified(p Pair, candidate string) Pair {
	return assemble(candidate, "", nil, nil, []Pair{p}, time.Time{}).Pairs[0]
}

// pairRun starts a fresh server, sets it up and runs the smoke with client.
func pairRun(ctx context.Context, work, kind string, cl, sv build) (Pair, error) {
	dir, err := os.MkdirTemp(work, "pair-")
	if err != nil {
		return Pair{}, err
	}
	data, op, err := bootstrap(ctx, sv.conchd, dir)
	if err != nil {
		return Pair{}, fmt.Errorf("conchd %s: %w", sv.version, err)
	}
	srv, err := startServer(ctx, sv.conchd, sv.version, dir, data, op)
	if err != nil {
		return Pair{}, err
	}
	defer srv.stop()
	pair := Pair{Kind: kind, Client: "conch", ClientVersion: cl.version, ServerVersion: sv.version}
	ann, bob, err := srv.populate(ctx)
	if err != nil {
		pair.Checks = []Check{{Name: checkSetup, OK: false, Detail: redact(err.Error(), srv)}}
		return pair, nil
	}
	c := client{bin: cl.conch, version: cl.version, home: filepath.Join(dir, "home")}
	if err := os.MkdirAll(c.home, 0o700); err != nil {
		return Pair{}, err
	}
	pair.Checks = smoke(ctx, c, srv, ann, bob)
	return pair, nil
}

// migrationRun sets up a database under old's conchd, writes a message with
// old's CLI, stops it, and serves the same data with the candidate.
func migrationRun(ctx context.Context, work string, old, cand build) (Pair, error) {
	pair := Pair{Kind: kindMigration, Client: "database", ClientVersion: old.version, ServerVersion: cand.version}
	dir, err := os.MkdirTemp(work, "migration-")
	if err != nil {
		return Pair{}, err
	}
	data, op, err := bootstrap(ctx, old.conchd, dir)
	if err != nil {
		return Pair{}, fmt.Errorf("conchd %s: %w", old.version, err)
	}
	srv, err := startServer(ctx, old.conchd, old.version, dir, data, op)
	if err != nil {
		return Pair{}, err
	}
	ann, bob, err := srv.populate(ctx)
	if err != nil {
		srv.stop()
		pair.Checks = []Check{{Name: checkSetup, OK: false, Detail: redact(err.Error(), srv)}}
		return pair, nil
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		srv.stop()
		return Pair{}, err
	}
	oldText := fmt.Sprintf("compat before the upgrade %d", time.Now().UnixNano())
	out, errOut, err := client{bin: old.conch, version: old.version, home: home}.run(ctx, ann, srv, []string{"send"}, channel, oldText)
	srv.stop()
	if err != nil {
		pair.Checks = []Check{{Name: checkSetup, OK: false, Detail: redact(fmt.Sprintf("send under %s: %v: %s %s", old.version, err, out, errOut), srv, ann, bob)}}
		return pair, nil
	}
	up, err := startServer(ctx, cand.conchd, cand.version, dir, data, op)
	if err != nil {
		pair.Checks = []Check{{Name: "upgrade-starts", OK: false, Detail: redact(err.Error(), srv)}}
		return pair, nil
	}
	defer up.stop()
	pair.Checks = migrationChecks(ctx, client{bin: cand.conch, version: cand.version, home: home}, up, ann, bob, oldText)
	return pair, nil
}

// buildLocal builds conch and conchd from this checkout, stamped with its git
// describe as release.yml stamps a tag.
func buildLocal(ctx context.Context, work string) (build, []Artifact, error) {
	out, err := exec.CommandContext(ctx, "git", "describe", "--tags", "--always", "--dirty").Output()
	if err != nil {
		return build{}, nil, fmt.Errorf("git describe: %w", err)
	}
	version := strings.TrimSpace(string(out))
	dir := filepath.Join(work, "local")
	b := build{version: version, conch: filepath.Join(dir, "conch"), conchd: filepath.Join(dir, "conchd")}
	var arts []Artifact
	for _, t := range []struct{ out, pkg string }{{b.conch, "./cmd/conch"}, {b.conchd, "./cmd/conchd"}} {
		cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags", "-X main.version="+version, "-o", t.out, t.pkg) // #nosec G204 -- fixed package paths
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return build{}, nil, fmt.Errorf("go build %s: %w", t.pkg, err)
		}
		sum, err := fileSHA256(t.out)
		if err != nil {
			return build{}, nil, err
		}
		arts = append(arts, Artifact{Version: version, Name: filepath.Base(t.out) + " (" + t.pkg + ")", SHA256: sum})
	}
	return b, arts, nil
}

// download fetches a release's conch and conchd for this platform with gh,
// and refuses them unless both match the release's checksums.txt.
func download(ctx context.Context, repo, tag, dir string) (build, []Artifact, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return build{}, nil, err
	}
	names := []string{
		fmt.Sprintf("conch_%s_%s_%s", tag, runtime.GOOS, runtime.GOARCH),
		fmt.Sprintf("conchd_%s_%s_%s", tag, runtime.GOOS, runtime.GOARCH),
	}
	args := []string{"release", "download", tag, "--dir", dir, "--clobber", "--pattern", "checksums.txt"}
	for _, n := range names {
		args = append(args, "--pattern", n)
	}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	var lastErr error
	for attempt := 1; attempt <= 4; attempt++ {
		cmd := exec.CommandContext(ctx, "gh", args...) // #nosec G204 -- fixed command, a tag the caller named
		out, err := cmd.CombinedOutput()
		if err == nil {
			lastErr = nil
			break
		}
		// The release CDN answers a 5xx now and then; try again.
		lastErr = fmt.Errorf("gh release download %s: %w: %s", tag, err, strings.TrimSpace(string(out)))
		select {
		case <-ctx.Done():
			return build{}, nil, ctx.Err()
		case <-time.After(time.Duration(attempt*3) * time.Second):
		}
	}
	if lastErr != nil {
		return build{}, nil, lastErr
	}
	listing, err := os.ReadFile(filepath.Join(dir, "checksums.txt")) // #nosec G304 -- under this run's directory
	if err != nil {
		return build{}, nil, err
	}
	sums := parseChecksums(string(listing))
	var arts []Artifact
	for _, n := range names {
		path := filepath.Join(dir, n)
		got, err := checkDigest(path, n, sums)
		if err != nil {
			return build{}, nil, fmt.Errorf("%s: %w", tag, err)
		}
		if err := os.Chmod(path, 0o700); err != nil { // #nosec G302 -- an executable, for this user only
			return build{}, nil, err
		}
		att, err := attest(ctx, repo, tag, path)
		if err != nil {
			return build{}, nil, err
		}
		arts = append(arts, Artifact{Version: tag, Name: n, SHA256: got, Verified: true, Attestation: att})
	}
	return build{version: tag, conch: filepath.Join(dir, names[0]), conchd: filepath.Join(dir, names[1])}, arts, nil
}

// releaseRepo is the repository release.yml attests for; gh's own default
// for this checkout is used for downloads unless -repo names another.
const releaseRepo = "njdaniel/conch"

// attest checks a downloaded binary's build provenance the way release.yml's
// header says a download is checked: gh attestation verify, pinned to the
// release workflow and the tag, so checksums.txt is not the only thing
// vouching for a file that came from the same release. A gh without the
// attestation command is recorded as not checked; an attestation that does
// not verify refuses the file.
func attest(ctx context.Context, repo, tag, path string) (string, error) {
	has, err := ghHasAttestation(ctx)
	if err != nil {
		return "", err
	}
	if !has {
		return "not checked: this gh has no attestation command", nil
	}
	if repo == "" {
		repo = releaseRepo
	}
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		out, err := exec.CommandContext(ctx, "gh", "attestation", "verify", path, // #nosec G204 -- fixed command; a tag the caller named and a file this run downloaded
			"--repo", repo,
			"--signer-workflow", repo+"/.github/workflows/release.yml",
			"--source-ref", "refs/tags/"+tag).CombinedOutput()
		if err == nil {
			return "verified (release.yml, refs/tags/" + tag + ")", nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		// GitHub's attestation API answers a 5xx now and then, as the
		// release CDN does: try again before refusing the file. A file that
		// does not verify fails every attempt.
		lastErr = fmt.Errorf("%s: %s: build provenance does not verify: %w: %s", tag, filepath.Base(path), err, oneLine(string(out)))
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Duration(attempt*3) * time.Second):
		}
	}
	return "", lastErr
}

// ghHasAttestation reports whether this gh has the attestation command (gh
// 2.49 and later). A cancelled run is its error, not a gh without it.
func ghHasAttestation(ctx context.Context) (bool, error) {
	err := exec.CommandContext(ctx, "gh", "attestation", "verify", "--help").Run()
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return err == nil, nil
}

func listReleases(ctx context.Context, repo string) ([]release, error) {
	args := []string{"release", "list", "--limit", "100", "--json", "tagName,isDraft,publishedAt"}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	out, err := exec.CommandContext(ctx, "gh", args...).Output() // #nosec G204 -- fixed command
	if err != nil {
		return nil, fmt.Errorf("gh release list: %w", err)
	}
	var rs []release
	if err := json.Unmarshal(out, &rs); err != nil {
		return nil, fmt.Errorf("gh release list: %w", err)
	}
	return rs, nil
}

// desktopAdmitsAt is the server list a packaged desktop built from tag
// carries (desktop/build/manifest.ts buildCompat): the tag itself, then
// build/compat-extra.json at that tag. nil when the tag cannot be read.
func desktopAdmitsAt(ctx context.Context, tag string) []string {
	out, err := exec.CommandContext(ctx, "git", "show", tag+":desktop/build/compat-extra.json").Output() // #nosec G204 -- a release tag
	if err != nil {
		return nil
	}
	var extra desktopList
	if json.Unmarshal(out, &extra) != nil {
		return nil
	}
	admits := []string{tag}
	for _, s := range extra.Servers {
		if s != tag {
			admits = append(admits, s)
		}
	}
	return admits
}

// desktopAdmitsLocal is a development desktop's list: build/compat.json as
// it is in this checkout.
func desktopAdmitsLocal() []string {
	data, err := os.ReadFile(filepath.Join("desktop", "build", "compat.json"))
	if err != nil {
		return nil
	}
	var l desktopList
	if json.Unmarshal(data, &l) != nil {
		return nil
	}
	return l.Servers
}

// checkDigest is the file's sha256 when checksums.txt lists name with that
// digest, and an error when it lists another or none.
func checkDigest(path, name string, sums map[string]string) (string, error) {
	want, ok := sums[name]
	if !ok {
		return "", fmt.Errorf("%s is not in its checksums.txt", name)
	}
	got, err := fileSHA256(path)
	if err != nil {
		return "", err
	}
	if got != want {
		return "", fmt.Errorf("%s does not match checksums.txt (%s, want %s)", name, got, want)
	}
	return got, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path) // #nosec G304 -- a file this run made or downloaded
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
