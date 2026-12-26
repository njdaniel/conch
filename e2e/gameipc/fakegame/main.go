//go:build windows && amd64

// Command fakegame plays the game's side of the shared memory, so that the
// game adapter can be tested without the game. It is a test program and never
// part of a release. e2e/gameipc/README.md describes its switches, commands and
// records.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/njdaniel/conch/e2e/gameipc/fakegame/game"
)

func main() {
	seed := flag.Uint64("seed", game.DefaultSeed, "the same seed gives the same messages (G-904)")
	mixed := flag.Bool("mixed-order", false, "write in a new random order for each text (G-402)")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "fakegame takes switches only; commands come on standard input")
		os.Exit(game.ExitUsage)
	}
	os.Exit(game.Run(system{}, game.Options{Seed: *seed, Mixed: *mixed}, game.Streams{In: os.Stdin, Out: os.Stdout}))
}
