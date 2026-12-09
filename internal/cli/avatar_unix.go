//go:build unix

package cli

import (
	"os"
	"syscall"
)

// openAvatarFile does not wait for a FIFO writer. readAvatarFile checks the
// opened descriptor and accepts only a regular file.
func openAvatarFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // #nosec G304 -- the user named this file on their own command line
}
