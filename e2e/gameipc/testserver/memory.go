//go:build windows && amd64

package main

import (
	"fmt"

	"github.com/njdaniel/conch/e2e/gameipc/winmem"
)

// What the test server knows about the shared objects, written from
// spec-adapter 3.1 and 3.2 and not from the fake game's layout. If one of the
// two is wrong, they don't meet and an H test fails.
//
// The members of a command and of a record have the names of this table.
var objectNames = map[string]string{
	"request_event": "Local\\TFARSHAMEM_EVTREQ",
	"answer_event":  "Local\\TFARSHAMEM_EVTRESP",
	"lock":          "Local\\TFARSHAMEM_MTX",
	"memory":        "Local\\TFARSHAMEM",
}

const wholeSize = 0x97080 // bytes in a memory of the usual size

// The numbers at the beginning, by their first byte.
const (
	atSize       = 0x00 // 32 bits
	atCount      = 0x04 // 16 bits
	atGameBeat   = 0x08 // 64 bits
	atServerBeat = 0x10 // 64 bits
	atSettings   = 0x18 // 8 bits
)

// The places for texts, by their first byte. Each begins with 32 bits for the
// length.
const (
	atQuestion = 0x080
	atAnswer   = 0x880
	atQueue    = 0x1080
	placeSize  = 0x800
	textSize   = 0x7FC
	places     = 301 // the last one lies behind the size
)

// place is the first byte of a place in the queue.
func place(n int) int { return atQueue + placeSize*n }

// The server's own choices.
const (
	untilSilent = 1000 // ms that `take` and `serve` wait for the lock before they report an error
	longestTurn = 1000 // ms between two looks of `serve`, at most
	steps1970   = 116444736000000000
	stepsInMS   = 10000 // heartbeats count steps of 100 ns
)

// now is a heartbeat of this moment.
func now() int64 { return winmem.FileTime() - steps1970 }

// field says to which part of the memory a byte belongs, for `compare`.
func field(pos int) string {
	switch {
	case pos < atCount:
		return "size"
	case pos < atCount+2:
		return "count"
	case pos >= atGameBeat && pos < atServerBeat:
		return "game_heartbeat"
	case pos >= atServerBeat && pos < atSettings:
		return "server_heartbeat"
	case pos == atSettings:
		return "settings"
	case pos < atQuestion:
		return "unused"
	}
	inPlace := func(name string, first int) string {
		switch at := pos - first; {
		case at < 4:
			return name + "_length"
		default:
			return name + "_text"
		}
	}
	switch {
	case pos < atAnswer:
		return inPlace("question", atQuestion)
	case pos < atQueue:
		return inPlace("answer", atAnswer)
	case pos < place(places):
		n := (pos - atQueue) / placeSize
		return inPlace(fmt.Sprintf("queue_%d", n), place(n))
	}
	return "behind"
}
