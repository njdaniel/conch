package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// checksumLine is one line of release.yml's sha256sum output: 64 lowercase
// hex digits, two spaces, a plain file name.
var checksumLine = regexp.MustCompile(`^([a-f0-9]{64})  ([A-Za-z0-9][A-Za-z0-9._-]*)$`)

const checksumsMaxBytes = 64 * 1024

// lstatDir refuses anything at path but a real directory: a symlink to one
// included.
func lstatDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symbolic link; refused", path)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", path)
	}
	return nil
}

// readRegular reads root/rel, where every component below root (root itself
// included) must be a real directory and the last a regular file: no symlink
// anywhere, no device, FIFO or socket (Lstat). The opened file must be the
// one Lstat saw. It refuses a file over max bytes. A missing file returns an
// error wrapping fs.ErrNotExist.
func readRegular(root string, rel []string, max int) ([]byte, error) {
	dir := root
	if err := lstatDir(dir); err != nil {
		return nil, err
	}
	for _, part := range rel[:len(rel)-1] {
		dir = filepath.Join(dir, part)
		if err := lstatDir(dir); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(dir, rel[len(rel)-1])
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file (a symbolic link, directory or device); refused", path)
	}
	if info.Size() > int64(max) {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	f, err := os.Open(path) // #nosec G304 -- Lstat above refused anything but a regular file; SameFile below refuses a swap.
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }() // read-only
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, fmt.Errorf("%s changed while it was opened; refused", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > max {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, max)
	}
	return data, nil
}

// privateDir is update-sign's own storage for one run: a directory it
// creates, mode 0700, removed at the end. Inputs are copied into it before
// anything reads them.
type privateDir struct{ path string }

func newPrivateDir(parent string) (*privateDir, error) {
	path, err := os.MkdirTemp(parent, "update-sign-")
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o700); err != nil { // #nosec G302 -- a directory; 0700 is the private mode.
		_ = os.RemoveAll(path)
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		_ = os.RemoveAll(path)
		return nil, errors.New("could not create a private 0700 working directory")
	}
	return &privateDir{path: path}, nil
}

func (p *privateDir) remove() { _ = os.RemoveAll(p.path) }

// copyIn reads root/rel with readRegular, writes the bytes into the private
// directory under name, and returns what it reads back from that copy. Only
// the returned bytes, the copy's, are used.
func (p *privateDir) copyIn(root string, rel []string, name string, max int) ([]byte, error) {
	data, err := readRegular(root, rel, max)
	if err != nil {
		return nil, err
	}
	dst := filepath.Join(p.path, name)
	if err := writeNew(dst, data, 0o600); err != nil {
		return nil, err
	}
	return readRegular(p.path, []string{name}, max)
}

// writeNew creates path, which must not exist, and writes data to it.
func writeNew(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm) // #nosec G304 -- paths are built by this tool from validated parts.
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// replaceFile writes data to path through a temporary file in the same
// directory and a rename, so a reader sees the old file or the new one.
func replaceFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// parseChecksums reads checksums.txt: one "<sha256>  <name>" line per
// asset, each name once, ending in a newline. It refuses anything else.
func parseChecksums(data []byte) (map[string]string, error) {
	if len(data) == 0 || !bytes.HasSuffix(data, []byte("\n")) {
		return nil, errors.New("checksums.txt is empty or does not end in a newline")
	}
	sums := make(map[string]string)
	for i, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		m := checksumLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("checksums.txt line %d is not \"<sha256>  <name>\"", i+1)
		}
		if _, dup := sums[m[2]]; dup || m[2] == checksumsFile || m[2] == evidenceFile {
			return nil, fmt.Errorf("checksums.txt lists %q twice, or lists a file it cannot", m[2])
		}
		sums[m[2]] = m[1]
	}
	return sums, nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
