//go:build windows && amd64

// Command testserver takes the server's part in the shared memory, one command
// at a time, and records what it finds there (conformance, section 5). It checks
// the fake game and is never part of a release. e2e/gameipc/README.md describes
// its commands, its records and the file of texts.
//
// Of the other packages here it uses only winmem.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sync"
)

const (
	exitUsage = 2
	exitTexts = 3 // the file of texts couldn't be written
)

// The Go runtime never ends the main thread. A hand that ends on purpose while
// it holds the lock must therefore never run there, so the main thread stays
// with the main goroutine.
func init() { runtime.LockOSThread() }

func main() {
	texts := flag.String("texts", "", "a file that gets every text that the server takes, byte for byte and in order")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "testserver takes switches only; commands come on standard input")
		os.Exit(exitUsage)
	}
	s := &server{hands: map[string]chan *command{}, snapshots: map[string][]byte{}, objects: map[string]closer{}, records: make(chan any, 1<<16)}
	if *texts != "" {
		f, err := os.Create(*texts)
		if err != nil {
			fmt.Fprintln(os.Stderr, "testserver:", err)
			os.Exit(exitTexts)
		}
		s.texts = f
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		out := bufio.NewWriter(os.Stdout)
		enc := json.NewEncoder(out)
		enc.SetEscapeHTML(false)
		for r := range s.records {
			// If nobody reads any more there is nobody to tell.
			_ = enc.Encode(r)
			if len(s.records) == 0 {
				_ = out.Flush()
			}
		}
	}()
	s.hello()
	s.readCommands(os.Stdin)
	s.stopHands()
	close(s.records)
	<-written
	if s.texts != nil {
		if err := s.texts.Close(); err != nil || s.textsBroken {
			fmt.Fprintln(os.Stderr, "testserver: the file of texts isn't complete:", err)
			os.Exit(exitTexts)
		}
	}
}

// server is everything that the hands share.
type server struct {
	// replacing is held from the look at an old handle until it is closed, so
	// that no two hands close the same one. It comes before all other locks.
	replacing sync.Mutex

	mu        sync.Mutex // guards what follows, never held while waiting
	hands     map[string]chan *command
	running   sync.WaitGroup
	objects   map[string]closer
	snapshots map[string][]byte
	beating   *loop
	serving   *loop
	request   eventer
	answered  eventer
	lock      locker

	viewMu sync.RWMutex // guards the view, and is never waited for with mu held
	view   viewer

	textsMu     sync.Mutex
	texts       *os.File
	textsBroken bool

	records chan any
}
