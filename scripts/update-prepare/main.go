// Command update-prepare is the first of the three desktop update steps
// (ADR-022 Decision 3; docs/design/desktop-updates.md §3.3, §3.7, §6.5; issue
// #2974): it builds the unsigned bundle that update-sign (#2975) reads.
//
//	go run ./scripts/update-prepare TAG CHANNEL --out DIR [--first] [--feed-base URL]
//
// Input: a published GitHub release of njdaniel/conch (its checksums.txt,
// release-evidence.json and update-manifest.json, nothing larger), read with
// the workstation's gh, and the channel's live feeds on the update host.
// Output: the bundle under --out (BUNDLE, release/, preview/, summary.txt) and,
// on standard output, the SHA-256 of checksums.txt that Nick compares on his
// phone before update-sign signs.
//
// It is keyless: it never reads, needs or asks for a signing key, and passes
// no secret on any command line. Its output is untrusted by design, because
// update-sign derives everything it signs itself (the derivation invariant,
// design §3.3); a bug here can block a release, never sign a wrong one. It
// still fails closed: any check that does not pass writes no bundle.
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/updatekeys"
	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	releaseRepo = "njdaniel/conch"
	// signerWorkflow pins every attestation to release.yml. --repo alone
	// accepts an attestation made by any workflow in the repository.
	signerWorkflow = releaseRepo + "/.github/workflows/release.yml"
	// defaultFeedBase is the update host recommended in design §4.2 (option
	// A). The app's compiled-in base is #2902's; this is only where the live
	// feed is read from to order the new release after it.
	defaultFeedBase = "https://updates.conchvoice.com/"
	feedTimeout     = 30 * time.Second
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	keys, err := updatekeys.Load()
	if err == nil {
		err = run(ctx, os.Args[1:], deps{
			gh:     ghClient(ctx),
			http:   &http.Client{Timeout: feedTimeout},
			keys:   keys,
			now:    time.Now,
			stdout: os.Stdout,
		})
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "update-prepare: %v\n", err)
		os.Exit(1)
	}
}

// deps is everything prepare reaches outside its own arguments, so tests can
// substitute a fake gh, an httptest update host, their own keys and a fixed
// clock.
type deps struct {
	gh     runner
	http   *http.Client
	keys   map[string]ed25519.PublicKey
	now    func() time.Time
	stdout io.Writer
}

type options struct {
	tag      string
	channel  updateschema.UpdateChannel
	out      string
	first    bool
	feedBase string
}

const usage = "usage: update-prepare TAG CHANNEL --out DIR [--first] [--feed-base URL]"

func run(ctx context.Context, args []string, d deps) error {
	opt, err := parseArgs(args)
	if err != nil {
		return err
	}
	return prepare(ctx, opt, d)
}

// parseArgs accepts the two positional arguments before, after or between
// the flags.
func parseArgs(args []string) (options, error) {
	var opt options
	fs := flag.NewFlagSet("update-prepare", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&opt.out, "out", "", "directory to write the bundle into (absent or empty)")
	fs.BoolVar(&opt.first, "first", false, "allow a platform with no published feed yet")
	fs.StringVar(&opt.feedBase, "feed-base", defaultFeedBase, "HTTPS base URL of the update host")
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return options{}, fmt.Errorf("%w; %s", err, usage)
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != 2 || opt.out == "" {
		return options{}, errors.New(usage)
	}
	opt.tag, opt.channel = positional[0], updateschema.UpdateChannel(positional[1])
	return opt, nil
}

// ghClient runs the workstation's gh (or $GH, for tests) against github.com
// only, with no repository override and no prompts. gh keeps its own
// credential; nothing here reads or passes one.
func ghClient(ctx context.Context) runner {
	bin := os.Getenv("GH")
	if bin == "" {
		bin = "gh"
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if key != "GH_HOST" && key != "GH_REPO" && key != "GH_PROMPT_DISABLED" && key != "GH_ENTERPRISE_TOKEN" {
			env = append(env, entry)
		}
	}
	env = append(env, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1")
	return runner{ctx: ctx, bin: bin, env: env}
}

type runner struct {
	ctx context.Context
	env []string
	bin string
}

func (r runner) command(args ...string) ([]byte, error) {
	cmd := exec.CommandContext(r.ctx, r.bin, args...) // #nosec G204 -- runs gh with a validated tag, fixed flags and paths under --out.
	cmd.Env = r.env
	out, err := cmd.Output()
	if err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return nil, fmt.Errorf("gh %s %s failed: %s", args[0], args[1], firstLine(failed.Stderr))
		}
		return nil, fmt.Errorf("run gh (%s): %w", filepath.Base(r.bin), err)
	}
	return out, nil
}

func firstLine(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	if line == "" {
		return "no error output"
	}
	return line
}
