package game

import "time"

// Every number of the fake game's behaviour stands here, with its requirement.
const (
	lockWaitMS   = 500  // G-403: longest wait for the lock, each time
	answerWaitMS = 1000 // section 6, step 7: longest wait for an answer
	aliveMS      = 1000 // G-203: a server's heartbeat of this age counts as gone

	stepsPerMS = 10_000                  // A-401: a heartbeat counts steps of 100 ns
	unixEpoch  = 116_444_736_000_000_000 // A-401: 1970 in Windows' count since 1601
	settingsOn = 1                       // G-304: the settings byte that asks for the settings
	notFound   = 2                       // G-106: Windows' error number for "doesn't exist"
)

// The specification leaves these open or marks them as a choice.
const (
	noAnswer = "" // G-302, G-508: the result of an empty text and of a question without the lock

	libraryError = "TFAR ERR " // G-106: with one space before Windows' message

	DefaultSeed = 1 // G-904: without the switch

	// G-505: the bulk questions of the command `bulk`. With names of the form
	// that bulkName makes, a question of maxNames always fits into its slot.
	minNames = 1
	maxNames = 64

	// Not in the specification: the longest time that a command can give.
	longestMS = 24 * 60 * 60 * 1000

	// Not in the specification: how long the program waits at its end for
	// somebody who doesn't read its records.
	flushLimit = 5 * time.Second
)

// The codes with which the program ends (own choice).
const (
	ExitOK       = 0 // the input was closed
	ExitUsage    = 2 // a wrong switch
	ExitError    = 3 // Windows refused something that can't fail
	ExitQuestion = 4 // G-504: a question that was too long
)
