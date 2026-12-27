package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// refusedRace is an attempt in which the latecomer was refused: asked to delete at
// 10 s, answered 2 ms later, watched for 3 s.
func refusedRace() raced {
	return raced{
		deleteAsked: sec(10), deleteAnswered: sec(10.002), joinAsked: sec(10.001), joinAnswered: sec(10.003),
		verdict: roomGone, status: 404, accepted: true, dead: sec(10.002), watchedTill: sec(13.002),
	}
}

const (
	raceMissed = "NOT MET BY LIVEKIT ALONE"
	raceMet    = "target met, without a repeated look"
	racePeople = "NOT MET: no name was seen to live longer than 1.2 s, but of 1 aimed attempt that says something (1 asked for) somebody was in the deleted room in 1"
)

func TestRaceVerdict(t *testing.T) {
	near := func(got, want float64) bool { return got > want-0.01 && got < want+0.01 }
	bad := errors.New("no answer")
	for _, tc := range []struct {
		what   string
		change func(*raced)
		known  bool
		life   float64 // -1 if the name was gone with the answer
		people bool    // somebody was in the deleted room: the run fails
		want   string
	}{
		{"refused", func(*raced) {}, true, -1, false, raceMet},
		{"in, and put out before the answer", func(a *raced) { a.verdict, a.out = letIn, sec(10.001) }, true, -1, false, raceMet},
		{"in, and put out as the room closed", func(a *raced) { a.verdict, a.out = letIn, sec(10.008) }, true, 6, false, raceMet},
		{"in, and put out a second later", func(a *raced) { a.verdict, a.out = letIn, sec(11.002) }, true, 1000, true, racePeople},
		{"in, and put out too late", func(a *raced) { a.verdict, a.out = letIn, sec(11.302) }, true, 1300, true, raceMissed},
		{"in, and never put out, though the name is gone", func(a *raced) { a.verdict = letIn }, true, 3000, true, raceMissed},
		{"refused, but the name was good for a while", func(a *raced) { a.alive, a.dead = sec(10.502), sec(10.512) }, true, 500, false, raceMet},
		{"refused, but the name was good for too long", func(a *raced) { a.alive, a.dead = sec(11.502), sec(11.512) }, true, 1500, false, raceMissed},
		{"the name is good to the end, with nobody in it", func(a *raced) { a.alive, a.dead = sec(12.99), time.Time{} }, true, 3000, false, raceMissed},
		{"and an old token gets the first person in", func(a *raced) { a.alive, a.dead, a.sdkIn = sec(12.99), time.Time{}, letIn }, true, 3000, true, raceMissed},
		{"the token was never good", func(a *raced) { a.accepted = false }, false, -1, false, "NOT MEASURED"},
		{"no answer", func(a *raced) { a.verdict, a.status, a.text = noAnswer, 503, "" }, false, -1, false, "NOT MEASURED"},
		{"it failed", func(a *raced) { a.err = bad }, false, -1, false, "NOT MEASURED"},
		// What was seen before something failed, or without a control, stays seen.
		{"in to the end, and then it failed", func(a *raced) { a.verdict, a.err = letIn, bad }, true, 3000, true, raceMissed},
		{"in for half a second, and then it failed", func(a *raced) { a.verdict, a.err, a.watchedTill = letIn, bad, sec(10.502) }, true, 500, true, racePeople},
		{"in for a moment, and then it failed", func(a *raced) { a.verdict, a.err, a.watchedTill = letIn, bad, sec(10.052) }, false, 50, false, "NOT MEASURED"},
		{"the name good to the end, and then it failed", func(a *raced) { a.alive, a.dead, a.err = sec(12.99), time.Time{}, bad }, true, 2988, false, raceMissed},
		{"the name good at first, and then nobody knows", func(a *raced) { a.alive, a.dead, a.err = sec(10.502), time.Time{}, bad }, false, 500, false, "NOT MEASURED"},
		{"in again with an old token, and then it failed", func(a *raced) { a.sdkIn, a.err = letIn, bad }, true, -1, true, racePeople},
		{"the first person's client never said that the room was over", func(a *raced) { a.err = errors.Join(bad, fmt.Errorf("p: %w", errStayed)) }, true, -1, true, racePeople},
		{"the first person's client ended", func(a *raced) { a.err = fmt.Errorf("p: %w", errNoProbe) }, false, -1, false, "NOT MEASURED"},
		{"in to the end, with a token that was not good before", func(a *raced) { a.verdict, a.accepted = letIn, false }, true, 3000, true, raceMissed},
		{"in, but the room was not deleted", func(a *raced) { a.verdict, a.deleteAnswered, a.err = letIn, time.Time{}, errNotDeleted }, false, -1, false, "NOT MEASURED"},
	} {
		a := refusedRace()
		tc.change(&a)
		life, lived, _ := a.life()
		if lived != (tc.life >= 0) || (lived && !near(life, tc.life)) {
			t.Errorf("%s: lived %v, %v ms", tc.what, lived, life)
		}
		res := judgeRace(1, []raced{a})
		crossed, _ := res.failure("row", nil)
		if a.known() != tc.known || (crossed != "") != tc.people || !strings.HasPrefix(res.verdict(), tc.want) {
			t.Errorf("%s: known %v, crossed %q, %s", tc.what, a.known(), crossed, res.verdict())
		}
		// A run that fails because of people never says that a target was met.
		if crossed != "" && strings.Contains(crossed, "target met") {
			t.Errorf("%s: %s", tc.what, crossed)
		}
	}
}

func TestJudgeRace(t *testing.T) {
	early, late, zombie, broken := refusedRace(), refusedRace(), refusedRace(), refusedRace()
	early.joinAsked = sec(9.999)
	late.joinAsked = sec(10.003)
	zombie.verdict = letIn
	broken.err = errors.New("no answer")
	res := judgeRace(6, []raced{early, refusedRace(), late, zombie, broken})
	if res.known != 4 || res.before != 1 || res.during != 2 || res.late != 1 || res.alive != 1 || res.unlisted != 1 || res.aliveOf != [3]int{0, 1, 0} || len(res.why) != 1 {
		t.Errorf("%+v", res)
	}
	// One that lives too long is that, whatever else is missing.
	if want := "NOT MET BY LIVEKIT ALONE: it did not end every revived name in time. Of 4 aimed attempts that say something (6 asked for) 1 left a name still alive after 1.2 s, and 1 after 3 s. "; !strings.HasPrefix(res.verdict(), want) {
		t.Error(res.verdict())
	}
	some := slices.Repeat([]raced{refusedRace()}, 5)
	if got := judgeRace(6, some).verdict(); !strings.HasPrefix(got, "NOT SHOWN: only 5 of 6") {
		t.Error(got)
	}
	if got := judgeRace(6, append(some, broken)).verdict(); !strings.HasPrefix(got, "NOT SHOWN: only 5 of 6") {
		t.Error(got)
	}
}

// The end of the watch is not given out as the end of a name.
func TestRaceLives(t *testing.T) {
	short, long := refusedRace(), refusedRace()
	short.verdict, short.out = letIn, sec(10.003)
	long.verdict = letIn
	if got, want := judgeRace(3, []raced{short, long, long}).lives(), "1 seen to end: p50 1, p95 1, worst 1 ms (n=1), 2 at least 3.0 s, when they were last looked at"; got != want {
		t.Errorf("%s", got)
	}
}

func TestRaceLine(t *testing.T) {
	short, long := refusedRace(), refusedRace()
	short.verdict, short.out = letIn, sec(10.003)
	long.verdict = letIn
	res := judgeRace(200, []raced{refusedRace(), short, long})
	res.interrupted = true
	for _, want := range []string{
		"of 3 aimed attempts that say something (200 asked for) the old name lived on in 1, and 1 more for up to 1 ms; longer than 1.2 s in 1; not measured 197, 197 of them never made;",
		"Of 3 aimed attempts that say something (200 asked for) 1 left a name still alive",
		"; INTERRUPTED by a signal after 3 of 200 attempts",
	} {
		if !strings.Contains(res.line(), want) {
			t.Errorf("no %q in %s", want, res.line())
		}
	}
	if line := judgeRace(1, []raced{refusedRace()}).line(); strings.Contains(line, "never made") || strings.Contains(line, "INTERRUPTED") {
		t.Error(line)
	}
}

func TestSecondLook(t *testing.T) {
	yes, no := true, false
	a, b := refusedRace(), refusedRace()
	a.verdict, a.second = letIn, &secondLook{latecomer: &yes, first: &no}
	b.verdict, b.second = letIn, &secondLook{name: true, latecomer: &no}
	res := judgeRace(4, []raced{a, a, b, refusedRace()})
	if res.second != 3 || res.goneAgain != 2 || res.open != 2 || res.openOf != 3 {
		t.Errorf("%+v", res)
	}
	if want := "after a second deletion, asked once 1s later: the name gone in 2 of 3, but the latecomer's connection still open in 2 of 3"; !strings.Contains(res.line(), want) {
		t.Error(res.line())
	}
	for look, want := range map[*secondLook]string{
		a.second:                  "the name is gone, the latecomer is STILL IN, the first person is out",
		b.second:                  "the name lives on, the latecomer is out",
		{name: true, first: &yes}: "the name lives on, the first person is STILL IN",
	} {
		if got := look.String(); got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// A row that nothing came of, or that was given up, makes the run fail.
func TestRaceFailure(t *testing.T) {
	broken := refusedRace()
	broken.err = errors.New("no answer")
	for _, tc := range []struct {
		what string
		all  []raced
		err  error
		want bool
	}{
		{"made", []raced{refusedRace()}, nil, false},
		{"one is missing", []raced{refusedRace(), broken}, nil, false},
		{"all failed", []raced{broken, broken}, nil, true},
		{"none", nil, nil, true},
		{"it gave up", []raced{refusedRace(), broken, broken, broken}, errors.New("gave up"), true},
	} {
		if crossed, got := judgeRace(4, tc.all).failure("row", tc.err); (got != "") != tc.want || crossed != "" {
			t.Errorf("%s: broken %q, crossed %q", tc.what, got, crossed)
		}
	}
}

func TestFoundRace(t *testing.T) {
	in := refusedRace()
	in.verdict, in.listed, in.dead = letIn, true, time.Time{}
	but := func(change func(*raced)) []raced { a := in; change(&a); return []raced{in, a} }
	if ok, _ := foundRace(2, []raced{in, in}); !ok {
		t.Error("two of two are found")
	}
	for what, all := range map[string][]raced{
		"one is missing":     {in},
		"none":               nil,
		"refused":            but(func(a *raced) { a.verdict = roomGone }),
		"put out":            but(func(a *raced) { a.out = sec(12) }),
		"not listed":         but(func(a *raced) { a.listed = false }),
		"failed":             but(func(a *raced) { a.err = errNotDeleted }),
		"only the token was": but(func(a *raced) { a.verdict, a.alive, a.listed = roomGone, sec(12), false }),
	} {
		if ok, _ := foundRace(2, all); ok {
			t.Errorf("%s: found", what)
		}
	}
}
