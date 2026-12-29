package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// What an old token does shortly after a room was deleted, when LiveKit has already
// said that it is gone (issue #3424). race.go makes the attempts.

// lateBy is how long after the answer the nth person asks. Any number of them is
// spread evenly from lateFrom to lateTo, and neighbours in time are far apart, so that
// a busy moment of the machine does not fall on one part of the window.
func lateBy(n int) time.Duration {
	_, part := math.Modf(float64(n) / math.Phi)
	return lateFrom + time.Duration(part*float64(lateTo-lateFrom))
}

// broughtBack is whether the room was there when or after somebody asked to join it
// after its deletion.
func (a raced) broughtBack() bool {
	if a.deleteAnswered.IsZero() || !a.joinAsked.After(a.deleteAnswered) {
		return false
	}
	return a.verdict == letIn || a.verdict == toldToLeave || (!a.alive.IsZero() && !a.alive.Before(a.joinAsked))
}

// livedFor is how long a room lived after it was brought back, from the request to
// join it, in ms. still is whether it did when it was last looked at.
func (a raced) livedFor() (lived float64, still bool) {
	end := a.joinAnswered
	if a.alive.After(end) {
		end = a.alive
	}
	out := a.out
	if a.verdict == letIn && out.IsZero() {
		out, still = a.watchedTill, true
	}
	if !a.alive.IsZero() && a.dead.IsZero() {
		still = true
		if a.err == nil {
			end = a.watchedTill
		}
	}
	if out.After(end) {
		end = out
	}
	return msBetween(a.joinAsked, end), still
}

// lateResult is what a row of late joins showed.
type lateResult struct {
	asked, known int
	interrupted  bool
	offsets      []float64 // when they really asked, ms after the answer, in order
	backAt       []float64 // the same of those who brought the room back
	back, in     int       // rooms brought back, and those in which the latecomer was let in
	ended        []float64 // how long the rooms lived that were seen to end
	still        int       // the others
	atLeast      float64   // how long each of these lived at the least
	unknown      []string
}

func judgeLate(asked int, all []raced) lateResult {
	res := lateResult{asked: asked}
	for _, a := range all {
		back := a.broughtBack()
		// Whatever failed besides, a room that was there again was there.
		if !back && (a.err != nil || !a.accepted || a.verdict != roomGone || !a.joinAsked.After(a.deleteAnswered)) {
			why := fmt.Sprintf("the latecomer: %s (%d %s)", a.verdict, a.status, a.text)
			switch {
			case a.err != nil:
				why = a.err.Error()
			case !a.accepted:
				why = "the token was not good before the deletion"
			case !a.joinAsked.After(a.deleteAnswered):
				why = "the latecomer did not ask after the answer"
			}
			res.unknown = append(res.unknown, why)
			continue
		}
		res.known++
		offset := msBetween(a.deleteAnswered, a.joinAsked)
		res.offsets = append(res.offsets, offset)
		if !back {
			continue
		}
		res.back++
		res.backAt = append(res.backAt, offset)
		if a.verdict == letIn {
			res.in++
		}
		life, still := a.livedFor()
		if !still {
			res.ended = append(res.ended, life)
			continue
		}
		if res.still == 0 || life < res.atLeast {
			res.atLeast = life
		}
		res.still++
	}
	slices.Sort(res.offsets)
	return res
}

// gap is the longest stretch between two neighbours in which nobody asked, in ms.
func (res lateResult) gap() float64 {
	longest := 0.0
	for i := 1; i < len(res.offsets); i++ {
		longest = max(longest, res.offsets[i]-res.offsets[i-1])
	}
	return longest
}

func (res lateResult) verdict() string {
	switch {
	case res.back > 0:
		return "AN OLD TOKEN BRINGS A DELETED ROOM BACK after the answer to its deletion"
	case res.known == 0:
		return "NOT MEASURED"
	case res.known < res.asked:
		return fmt.Sprintf("NOT SHOWN: only %d of %d attempts say something", res.known, res.asked)
	}
	return "no old token brought a deleted room back"
}

func (res lateResult) line() string {
	text := fmt.Sprintf("the room came back in %d of %d attempts that say something (%d asked for)", res.back, res.known, res.asked)
	if res.back > 0 {
		text += fmt.Sprintf(", and the latecomer was let in in %d; the latest had asked %s ms after the answer", res.in, short(slices.Max(res.backAt)))
		var lives []string
		if len(res.ended) > 0 {
			lives = append(lives, fmt.Sprintf("%d seen to end: %s", len(res.ended), quantiles(res.ended)))
		}
		if res.still > 0 {
			lives = append(lives, fmt.Sprintf("%d at least %s ms, when they were last looked at", res.still, short(res.atLeast)))
		}
		text += "; how long they lived after that: " + strings.Join(lives, ", ")
	}
	text += fmt.Sprintf("; asked after the answer by: %s, with no gap over %s ms", spread(res.offsets, "ms"), short(res.gap()))
	if len(res.unknown) > 0 {
		text += "; say nothing: " + tally(res.unknown)
	}
	text += "; " + res.verdict()
	if res.interrupted {
		text += "; INTERRUPTED by a signal"
	}
	return text
}

// failure is why the run must fail after this row, as in raceResult.
func (res lateResult) failure(what string, err error) (crossed, broken string) {
	if res.back > 0 {
		crossed = res.line()
	}
	switch {
	case err != nil && !errors.Is(err, errInterrupted):
		broken = what + ": " + err.Error()
	case res.known == 0:
		broken = what + ": NOT MEASURED"
	}
	return crossed, broken
}
