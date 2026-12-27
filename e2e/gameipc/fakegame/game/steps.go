package game

import "math/rand/v2"

// step names a step of the specification: the section and the number, and a
// letter for one of several writes of a step. A step keeps its name wherever
// the mixed order puts it (G-402).
type step string

const (
	attachStep     step = "4.1"
	callLockStep   step = "4.2"
	callBeatStep   step = "4.3"
	callLookStep   step = "4.4"
	callUnlockStep step = "4.5"
	callKindStep   step = "4.6"

	queueLockStep   step = "5.1"
	queueBeatStep   step = "5.2"
	queueLongStep   step = "5.3"
	queueFullStep   step = "5.4"
	queueRaiseStep  step = "5.5"
	queueLengthStep step = "5.6"
	queueTextStep   step = "5.7"
	queueUnlockStep step = "5.8"

	askLockStep   step = "6.1"
	askBeatStep   step = "6.2"
	askLongStep   step = "6.3"
	askLengthStep step = "6.4a"
	askTextStep   step = "6.4b"
	askWriteStep  step = "6.4" // both writes are done, whichever came last
	askUnlockStep step = "6.5"
	askSignalStep step = "6.6"
	askWaitStep   step = "6.7"
	askResetStep  step = "6.8"
	askBeat2Step  step = "6.9a"
	askCopyStep   step = "6.9b"
	askClearStep  step = "6.9c"
	askTakeStep   step = "6.9" // everything of step 9 that was to be done
)

// stopPoints are the steps behind which a test can stop the game (G-908).
var stopPoints = []step{
	attachStep, callLockStep, callBeatStep, callLookStep, callUnlockStep, callKindStep,
	queueLockStep, queueBeatStep, queueLongStep, queueFullStep, queueRaiseStep, queueLengthStep, queueTextStep, queueUnlockStep,
	askLockStep, askBeatStep, askLongStep, askLengthStep, askTextStep, askWriteStep, askUnlockStep, askSignalStep, askWaitStep,
	askResetStep, askBeat2Step, askCopyStep, askClearStep, askTakeStep,
}

// queueOrder is the order of the steps 2 to 7 of section 5 for one text. With
// anew the first of the three writes reads the count again to get the number of
// the slot; without it the number of the check holds. Only the switch leaves
// that to chance (G-401, G-402).
func (g *Game) queueOrder() (order []step, anew bool) {
	checks := []step{queueLongStep, queueFullStep}
	writes := []step{queueRaiseStep, queueLengthStep, queueTextStep}
	order = g.order(queueBeatStep, checks, writes)
	return order, !g.options.Mixed || g.mix.IntN(2) == 0
}

// askOrder is the order of the steps 2 to 4 of section 6 for one text.
func (g *Game) askOrder() []step {
	return g.order(askBeatStep, []step{askLongStep}, []step{askLengthStep, askTextStep})
}

// order puts the heartbeat first, then the checks, then the writes. With the
// switch the writes come in a new random order, still behind the checks, and
// the heartbeat at any place (G-402).
func (g *Game) order(beat step, checks, writes []step) []step {
	at := 0
	if g.options.Mixed {
		g.mix.Shuffle(len(writes), func(i, j int) { writes[i], writes[j] = writes[j], writes[i] })
		at = g.mix.IntN(len(checks) + len(writes) + 1)
	}
	all := append(append([]step{}, checks...), writes...)
	return append(append(append([]step{}, all[:at]...), beat), all[at:]...)
}

// The order and the names have random numbers of their own, so the same seed
// gives the same messages with both settings of the switch (G-904).
func random(seed, stream uint64) *rand.Rand { return rand.New(rand.NewPCG(seed, stream)) }

const (
	mixStream  = 1
	nameStream = 2
)
