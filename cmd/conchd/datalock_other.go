//go:build !unix && !windows

package main

import (
	"errors"
	"io"
)

// tryDataLock has no lock to take here: serve warns and starts.
func tryDataLock(string) (io.Closer, error) { return nil, errors.ErrUnsupported }
