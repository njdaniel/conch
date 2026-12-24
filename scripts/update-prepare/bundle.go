package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	// stagingDir is where the bundle is built inside --out. Only a bundle
	// whose every check passed is moved up out of it; on any failure it is
	// removed, so a failed run leaves --out as it found it.
	stagingDir = ".update-prepare-staging"
	releaseDir = "release"
	previewDir = "preview"
	bundleFile = "BUNDLE"
	summary    = "summary.txt"
	// bundleFormat is the first words of BUNDLE (the layout of #2974; the
	// update-sign issue, #2975, is authoritative).
	bundleFormat = "conch-update-bundle 1"
)

// bundleEntries are the top-level entries of a finished bundle.
var bundleEntries = []string{bundleFile, releaseDir, previewDir, summary}

// bundle is --out. Every write goes through root, an os.Root on --out, so
// no path, however formed, lands outside it; gh's download goes into the
// staging release/ directory created here.
type bundle struct {
	out     string
	root    *os.Root
	created bool
}

// beforeOpenRoot, nil outside tests, runs between checking --out and opening
// it, so a test can swap --out in that window.
var beforeOpenRoot func(out string)

// openBundle accepts an --out that does not exist yet (its parent must) or
// is an existing empty directory, and refuses a symlink, a non-directory and
// a non-empty directory.
func openBundle(out string) (*bundle, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return nil, fmt.Errorf("--out %s: %w", out, err)
	}
	b := &bundle{out: abs}
	info, err := os.Lstat(abs)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(abs, 0o700); err != nil {
			return nil, fmt.Errorf("--out %s: %w", out, err)
		}
		b.created = true
		// Record the directory just made, so the SameFile check below
		// refuses one swapped in (a symlink, say) before it is opened.
		if info, err = os.Lstat(abs); err != nil || !info.IsDir() {
			b.removeCreated()
			return nil, fmt.Errorf("--out %s changed while it was being created", out)
		}
	case err != nil:
		return nil, fmt.Errorf("--out %s: %w", out, err)
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("--out %s is a symlink; give a real directory", out)
	case !info.IsDir():
		return nil, fmt.Errorf("--out %s exists and is not a directory", out)
	}
	if beforeOpenRoot != nil {
		beforeOpenRoot(abs)
	}
	if b.root, err = os.OpenRoot(abs); err != nil {
		b.removeCreated()
		return nil, fmt.Errorf("--out %s: %w", out, err)
	}
	if err := b.checkEmptyAndSame(info); err != nil {
		_ = b.root.Close()
		b.removeCreated()
		return nil, err
	}
	if err := b.root.MkdirAll(path.Join(stagingDir, releaseDir), 0o700); err != nil {
		b.abort()
		return nil, fmt.Errorf("--out %s: %w", out, err)
	}
	return b, nil
}

// checkEmptyAndSame requires the opened root to be empty and to be the
// directory that was checked or created (not one swapped in since).
func (b *bundle) checkEmptyAndSame(checked fs.FileInfo) error {
	dir, err := b.root.Open(".")
	if err != nil {
		return fmt.Errorf("--out %s: %w", b.out, err)
	}
	defer func() { _ = dir.Close() }()
	opened, err := dir.Stat()
	if err != nil || !os.SameFile(checked, opened) {
		return fmt.Errorf("--out %s changed while it was being opened", b.out)
	}
	if names, err := dir.Readdirnames(1); len(names) > 0 || (err != nil && !errors.Is(err, io.EOF)) {
		return fmt.Errorf("--out %s exists and is not empty; give an empty or new directory", b.out)
	}
	return nil
}

func (b *bundle) removeCreated() {
	if b.created {
		_ = os.Remove(b.out)
	}
}

// stagedPath is the filesystem path of a staged entry, for gh.
func (b *bundle) stagedPath(parts ...string) string {
	return filepath.Join(append([]string{b.out, stagingDir}, parts...)...)
}

// readRelease requires the staging release/ to hold exactly releaseFiles,
// each a regular file (no symlink, directory or device), and reads each with
// its cap. The file opened is checked to be the one inspected.
func (b *bundle) readRelease() (map[string][]byte, error) {
	dir := path.Join(stagingDir, releaseDir)
	f, err := b.root.Open(dir)
	if err != nil {
		return nil, err
	}
	names, err := f.Readdirnames(-1)
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	if want := slices.Sorted(maps.Keys(releaseFiles)); !slices.Equal(names, want) {
		return nil, fmt.Errorf("the release download holds %s, not exactly %s", strings.Join(names, ", "), strings.Join(want, ", "))
	}
	files := make(map[string][]byte, len(names))
	for _, name := range names {
		data, err := b.readRegular(path.Join(dir, name), releaseFiles[name])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		files[name] = data
	}
	return files, nil
}

func (b *bundle) readRegular(name string, maxBytes int64) ([]byte, error) {
	info, err := b.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file (%s); symlinks and special files are refused", info.Mode().Type())
	}
	f, err := b.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, errors.New("changed while it was being read")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("larger than %d bytes", maxBytes)
	}
	return data, nil
}

// write stages one file of the bundle.
func (b *bundle) write(name string, data []byte) error {
	staged := path.Join(stagingDir, name)
	if err := b.root.MkdirAll(path.Dir(staged), 0o700); err != nil {
		return err
	}
	return b.root.WriteFile(staged, data, 0o600)
}

// commit moves the finished bundle out of staging into --out.
func (b *bundle) commit() error {
	for _, name := range bundleEntries {
		if err := b.root.Rename(path.Join(stagingDir, name), name); err != nil {
			return fmt.Errorf("--out %s: %w", b.out, err)
		}
	}
	if err := b.root.Remove(stagingDir); err != nil {
		return fmt.Errorf("--out %s: %w", b.out, err)
	}
	return b.root.Close()
}

// abort removes everything this run put in --out (it was empty or new), and
// --out itself if this run created it.
func (b *bundle) abort() {
	for _, name := range append([]string{stagingDir}, bundleEntries...) {
		_ = b.root.RemoveAll(name)
	}
	_ = b.root.Close()
	b.removeCreated()
}

// writeBundle stages BUNDLE, the previews and summary.txt; release/ is
// already staged, unmodified, by the download.
func writeBundle(b *bundle, v *verified) error {
	if err := b.write(bundleFile, fmt.Appendf(nil, "%s %s %s\n", bundleFormat, v.tag, v.channel)); err != nil {
		return err
	}
	for _, p := range v.manifest.Platforms {
		if err := b.write(path.Join(previewDir, v.previewPaths[p.Platform]), v.previews[p.Platform]); err != nil {
			return err
		}
	}
	return b.write(summary, summaryText(v))
}

// summaryText is what a person reads before update-sign: the tag, channel,
// versions, every asset's SHA-256 (and size, where the manifest gives one)
// and the SHA-256 of checksums.txt. It is a function of the verified inputs
// and the clock only, so it is byte-stable.
func summaryText(v *verified) []byte {
	var s strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&s, format+"\n", args...) }
	line("Conch desktop update bundle (unsigned; update-sign derives and signs its own feeds)")
	line("")
	line("tag:                          %s", v.tag)
	line("channel:                      %s", v.channel)
	line("SHA-256 of checksums.txt:     %s", v.checksumsSum)
	line("SHA-256 of release-evidence:  %s", v.evidenceSum)
	line("SHA-256 of update-manifest:   %s", v.manifestSum)
	line("release run:                  %d attempt %d, commit %s", v.evidence.Base.CI.RunID, v.evidence.Base.CI.RunAttempt, v.evidence.Base.Commit)
	line("required CI results:          %d of %d passed", len(updateschema.ReleaseEvidenceGateNames()), len(updateschema.ReleaseEvidenceGateNames()))
	for _, p := range v.manifest.Platforms {
		line("")
		line("platform %s", p.Platform)
		line("  asset:          %s", p.Asset)
		line("  sha256:         %s", p.SHA256)
		line("  size:           %d", p.Size)
		line("  app_version:    %s", p.AppVersion)
		line("  helper_version: %s", p.HelperVersion)
		if p.DebianVersion != "" {
			line("  debian_version: %s", p.DebianVersion)
		}
		line("  servers:        %s", strings.Join(p.Servers, " "))
		if live := v.live[p.Platform]; live.present {
			newest := "(no releases)"
			if len(live.feed.Releases) > 0 {
				newest = live.feed.Releases[0].Tag
			}
			line("  live feed:      newest %s, issued %s, sha256 %s", newest, live.feed.IssuedAt, live.sha256)
		} else {
			line("  live feed:      none published; this starts it (--first)")
		}
		line("  preview:        %s (sha256 %s)", path.Join(previewDir, v.previewPaths[p.Platform]), v.previewSHA256[p.Platform])
	}
	line("")
	line("every file in checksums.txt:")
	for _, name := range slices.Sorted(maps.Keys(v.listing)) {
		line("  %s  %s", v.listing[name], name)
	}
	return []byte(s.String())
}
