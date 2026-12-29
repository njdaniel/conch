package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// refusedLate is an attempt that was refused: the deletion answered at 10.002 s,
// and somebody asked 20 ms later.
func refusedLate() raced {
	a := refusedRace()
	a.joinAsked, a.joinAnswered = sec(10.022), sec(10.023)
	return a
}

func TestLateBy(t *testing.T) {
	var all []time.Duration
	for n := range 200 {
		all = append(all, lateBy(n))
	}
	slices.Sort(all)
	if all[0] < lateFrom || all[len(all)-1] > lateTo {
		t.Errorf("from %s to %s", all[0], all[len(all)-1])
	}
	if all[0] > lateFrom+time.Millisecond || all[len(all)-1] < lateTo-time.Millisecond {
		t.Errorf("the ends are not reached: from %s to %s", all[0], all[len(all)-1])
	}
	for i := 1; i < len(all); i++ {
		if gap := all[i] - all[i-1]; gap > 2*time.Millisecond {
			t.Errorf("nobody asks for %s after %s", gap, all[i-1])
		}
	}
}

func TestJudgeLate(t *testing.T) {
	const back, none = "AN OLD TOKEN BRINGS A DELETED ROOM BACK", "no old token brought a deleted room back"
	for _, tc := range []struct {
		what   string
		change func(*raced)
		known  int
		back   int
		life   float64 // of a room that came back, from the request to join
		still  bool
		want   string
	}{
		{"refused", func(*raced) {}, 1, 0, 0, false, none},
		{"refused, and the name was good only before that", func(a *raced) { a.alive = sec(10.010); a.dead = sec(10.020) }, 1, 0, 0, false, none},
		{"in to the end", func(a *raced) { a.verdict = letIn }, 1, 1, 2980, true, back},
		{"in, and put out soon", func(a *raced) { a.verdict, a.out = letIn, sec(10.052) }, 1, 1, 30, false, back},
		{"put out, and the name lived on for a while", func(a *raced) {
			a.verdict, a.out, a.alive, a.dead = letIn, sec(10.052), sec(10.522), sec(10.532)
		}, 1, 1, 500, false, back},
		{"put out, and the name lives on", func(a *raced) { a.verdict, a.out, a.alive, a.dead = letIn, sec(10.052), sec(13), time.Time{} }, 1, 1, 2980, true, back},
		{"refused, but the room was there after that", func(a *raced) { a.alive, a.dead = sec(10.122), sec(10.132) }, 1, 1, 100, false, back},
		{"told to leave by a room that was there", func(a *raced) { a.verdict = toldToLeave }, 1, 1, 1, false, back},
		{"in, though something failed after it", func(a *raced) { a.verdict, a.err = letIn, errors.New("no answer") }, 1, 1, 2980, true, back},
		{"no answer", func(a *raced) { a.verdict = noAnswer }, 0, 0, 0, false, "NOT MEASURED"},
		{"refused for another reason", func(a *raced) { a.verdict = refusedElse }, 0, 0, 0, false, "NOT MEASURED"},
		{"the token was never good", func(a *raced) { a.accepted = false }, 0, 0, 0, false, "NOT MEASURED"},
		{"the watch failed", func(a *raced) { a.err = errors.New("no answer") }, 0, 0, 0, false, "NOT MEASURED"},
		{"asked before the answer", func(a *raced) { a.verdict, a.joinAsked = letIn, sec(10.001) }, 0, 0, 0, false, "NOT MEASURED"},
		{"the room was not deleted", func(a *raced) { a.verdict, a.deleteAnswered, a.err = letIn, time.Time{}, errNotDeleted }, 0, 0, 0, false, "NOT MEASURED"},
	} {
		a := refusedLate()
		tc.change(&a)
		res := judgeLate(1, []raced{a})
		if res.known != tc.known || res.back != tc.back || !strings.HasPrefix(res.verdict(), tc.want) {
			t.Errorf("%s: known %d, back %d, %s", tc.what, res.known, res.back, res.verdict())
		}
		if tc.back > 0 {
			life, still := a.livedFor()
			if life < tc.life-0.01 || life > tc.life+0.01 || still != tc.still {
				t.Errorf("%s: lived %v ms, still %v", tc.what, life, still)
			}
		}
		crossed, broken := res.failure("row", nil)
		if (crossed != "") != (tc.back > 0) || (broken != "") != (tc.known == 0) {
			t.Errorf("%s: crossed %q, broken %q", tc.what, crossed, broken)
		}
	}
}

func TestLateLine(t *testing.T) {
	early, in, soon, broken := refusedLate(), refusedLate(), refusedLate(), refusedLate()
	early.joinAsked = sec(10.007)
	in.joinAsked, in.verdict = sec(10.042), letIn
	soon.verdict, soon.out = letIn, sec(10.052)
	broken.err = errors.New("no answer")
	res := judgeLate(5, []raced{in, early, soon, broken})
	res.interrupted = true
	for _, want := range []string{
		"the room came back in 2 of 3 attempts that say something (5 asked for), and the latecomer was let in in 2; the latest had asked 40 ms after the answer",
		"1 seen to end: ", "1 at least 2960 ms, when they were last looked at",
		"asked after the answer by: 5 / 20 / 40 ms (n=3), with no gap over 20 ms",
		"say nothing: 1x no answer; ", "INTERRUPTED",
	} {
		if !strings.Contains(res.line(), want) {
			t.Errorf("no %q in %s", want, res.line())
		}
	}
	// A row that is not whole is never a pass.
	if got := judgeLate(3, []raced{early, early}).verdict(); !strings.HasPrefix(got, "NOT SHOWN: only 2 of 3") {
		t.Error(got)
	}
	if _, got := judgeLate(3, []raced{early}).failure("row", errors.New("gave up")); got != "row: gave up" {
		t.Error(got)
	}
}
