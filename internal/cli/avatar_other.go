//go:build !unix

package cli

import "os"

func openAvatarFile(path string) (*os.File, error) {
	return os.Open(path) // #nosec G304 -- the user named this file on their own command line
}
