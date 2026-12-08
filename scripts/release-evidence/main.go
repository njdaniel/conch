// Command release-evidence checks promotion evidence on a workstation and
// enforces the evidence directory's file rules on CI's PR merge commit.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

const (
	releaseRepo   = "njdaniel/conch"
	releaseURL    = "https://github.com/" + releaseRepo + ".git"
	evidenceRoot  = "releases/evidence"
	checksumsFile = "checksums.txt"
	baseFile      = "release-evidence.json"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "release-evidence: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 2 && args[0] == "check" && schema.ValidReleaseEvidenceTag(args[1]) {
		return checkPromotion(ctx, args[1], out)
	}
	if len(args) == 4 && args[0] == "hygiene" {
		return checkPR(ctx, args[1], args[2], args[3]) // #nosec G602 -- all four arguments were counted above.
	}
	return fmt.Errorf("usage: release-evidence check TAG | hygiene REPO BASE HEAD")
}

func digest(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func releaseClient(ctx context.Context, dir string) runner {
	bin := os.Getenv("GH")
	if bin == "" {
		bin = "gh"
	}
	env := cleanEnv(func(key string) bool {
		return !strings.HasPrefix(key, "GIT_") && key != "GH_HOST" && key != "GH_REPO" && key != "GH_PROMPT_DISABLED"
	})
	env = append(env, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1")
	return runner{ctx: ctx, dir: dir, bin: bin, env: env}
}

type runner struct {
	ctx context.Context
	dir string
	env []string
	bin string
}

func (r runner) command(args ...string) ([]byte, error) {
	cmd := exec.CommandContext(r.ctx, r.bin, args...) // #nosec G204 G702 -- invokes trusted workstation tools directly, with validated tag and path arguments.
	cmd.Dir = r.dir
	cmd.Env = r.env
	out, err := cmd.Output()
	if err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return nil, fmt.Errorf("%s %s: %w: %s", filepath.Base(r.bin), args[0], err, strings.TrimSpace(string(failed.Stderr)))
		}
		return nil, fmt.Errorf("run %s: %w", filepath.Base(r.bin), err)
	}
	return out, nil
}

func (r runner) json(target any, args ...string) error {
	data, err := r.command(args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("%s %s returned invalid JSON: %w", filepath.Base(r.bin), args[0], err)
	}
	return nil
}

func cleanEnv(keep func(string) bool) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if keep(key) {
			env = append(env, entry)
		}
	}
	return env
}
