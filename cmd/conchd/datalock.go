package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"
)

// One conchd serve per data directory (issue #3167). A start writes state
// that the running server depends on (the schema, the stored mode, the
// passkey RP ID, the push key) before it ever binds its port, so a second
// serve started by mistake would change it under the first. serve therefore
// takes an exclusive lock on a file in the data directory before any of
// that, and holds it for as long as it runs. The system drops the lock when
// the process dies, however it dies, so a crash never leaves a server that
// will not start. Only serve takes it: the offline subcommands work on a
// directory that is being served, as they always have.

// dataLockName is the lock file in the data directory. It is empty, stays
// there after the server stops, and is not part of a backup.
const dataLockName = "conchd.lock"

var (
	// dataLockWait is how long serve waits for the directory to come free:
	// a restart may start the new server while the old one is still
	// draining, which takes up to the server's shutdown timeout.
	dataLockWait = 20 * time.Second
	// dataLockRetry is how often it looks again meanwhile.
	dataLockRetry = 100 * time.Millisecond
)

// errDataLockHeld is tryDataLock's answer when another process holds the
// lock.
var errDataLockHeld = errors.New("the lock is held by another process")

// lockDataDir takes the lock on dataDir and returns what releases it. It
// fails only when another process still holds the lock after dataLockWait,
// or when ctx ends while it waits. Where the lock cannot be taken for
// another reason (a file system without locks, a lock file this user cannot
// open) it warns and lets the server start without it: such a server started
// before there was a lock, and must not stop starting because of it.
func lockDataDir(ctx context.Context, dataDir string) (release func(), err error) {
	path := filepath.Join(dataDir, dataLockName)
	deadline := time.Now().Add(dataLockWait)
	for waiting := false; ; {
		lock, err := tryDataLock(path)
		switch {
		case err == nil:
			// Closing the file drops the lock. The file is left in place:
			// removing it would let a later serve lock a new file of the
			// same name while another still holds this one.
			return func() {
				if err := lock.Close(); err != nil {
					slog.Warn("serve: close the data directory's lock file", "error", err)
				}
			}, nil
		case !errors.Is(err, errDataLockHeld):
			slog.Warn("serve: could not lock the data directory, so nothing stops a second conchd from using it",
				"data", dataDir, "error", err)
			return func() {}, nil
		case !time.Now().Before(deadline):
			return nil, fmt.Errorf("serve: another conchd is using the data directory %s", dataDir)
		}
		if !waiting {
			waiting = true
			slog.Info("serve: another conchd is using the data directory; waiting for it to stop",
				"data", dataDir, "wait", dataLockWait.String())
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("serve: stopped while waiting: another conchd is using the data directory %s", dataDir)
		case <-time.After(dataLockRetry):
		}
	}
}
