//go:build unix

package main

import (
	"os"
	"syscall"
)

// openInput opens path read-only without following a symlink in its last
// component (O_NOFOLLOW) and without blocking (O_NONBLOCK), so a file
// swapped for a symlink or a FIFO after Lstat fails or returns at once
// instead of being followed or hanging. The caller still checks SameFile.
func openInput(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0) // #nosec G304 -- the caller Lstat-checked the path; SameFile follows.
}
