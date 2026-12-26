//go:build !linux && !windows

package game

// threadID can't tell threads apart here, so the simulated lock behaves as if
// everything ran on one. The tests that need two threads fail and say so.
func threadID() int { return 1 }
