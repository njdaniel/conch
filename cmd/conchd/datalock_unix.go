//go:build unix

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
)

// tryDataLock takes an exclusive flock on the file at path without waiting,
// creating it mode 0600. The lock belongs to the open file, so the system
// drops it when the process dies.
func tryDataLock(path string) (io.Closer, error) {
	// Never through a link, and never blocking on a pipe left at the name.
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0o600) // #nosec G304 -- a fixed name in the operator's data directory
	if err != nil {
		return nil, err
	}
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("lock file %s is not a regular file", path)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil { // #nosec G115 -- a file descriptor
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errDataLockHeld
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return file, nil
}
