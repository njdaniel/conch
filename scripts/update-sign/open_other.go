//go:build !unix

package main

import "os"

// openInput opens path read-only. update-sign runs on Linux; elsewhere it
// relies on Lstat and the caller's SameFile check alone.
func openInput(path string) (*os.File, error) {
	return os.Open(path) // #nosec G304 -- the caller Lstat-checked the path; SameFile follows.
}
