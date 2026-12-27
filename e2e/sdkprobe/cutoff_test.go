package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// every makes packets of one size from one moment to another, 20 ms apart.
func every(from, to float64, size int) []packet {
	var all []packet
	for at := from; at < to; at += 0.02 {
		all = append(all, packet{at: sec(at), size: size})
	}
	return all
}

// cutScene is a trial that counts: the request at 10 s, the answer 5 ms later, and
// the target's last packet, a silent one, 200 ms after the request.
func cutScene() cutTrial {
	return cutTrial{
		asked: sec(10), answered: sec(10.005), clientOver: sec(10.01), until: sec(13), recognised: true,
		target:  append(every(9, 10.001, 160), every(10.02, 10.201, 50)...),
		speaker: moments(every(9, 10.005, 160)),
		control: moments(every(9, 13, 160)),
	}
}

var (
	leaving  = cutRow{leaves: true, limit: leaveLimit}
	deleting = cutRow{limit: deleteLimit, worst: deleteWorst}
)

func TestJudgeCut(t *testing.T) {
	for _, tc := range []struct {
		what   string
		row    cutRow
		change func(*cutTrial)
		counts bool
		why    string // part of the first reason
	}{
		{"all as it should be", deleting, func(*cutTrial) {}, true, ""},
		{"not made", deleting, func(c *cutTrial) { c.err = errors.New("no answer") }, false, "not measured: no answer"},
		{"the speaker was silent before", deleting, func(c *cutTrial) { c.speaker = moments(every(9, 9.8, 160)) }, false, "the speaker was not sending"},
		{"nobody spoke", deleting, func(c *cutTrial) { c.speaker = nil }, false, "the speaker was not sending"},
		{"the target heard nothing", deleting, func(c *cutTrial) { c.target = nil }, false, "the target was not being sent to"},
		{"the target's sound had ended before", deleting, func(c *cutTrial) { c.target = every(9, 9.85, 160) }, false, "the target was not being sent to"},
		{"only a trickle to the target", deleting, func(c *cutTrial) { c.target = []packet{{at: sec(9.6)}, {at: sec(9.99)}} }, false, "the target was not being sent to"},
		{"the speech was to end too soon", deleting, func(c *cutTrial) { c.until = sec(12) }, false, "the speaker was to stop"},
		{"no control", deleting, func(c *cutTrial) { c.control = nil }, false, "the control did not go on"},
		{"the control stopped as well", deleting, func(c *cutTrial) { c.control = moments(every(9, 11, 160)) }, false, "the control did not go on"},
		{"a hole in the control", deleting, func(c *cutTrial) {
			c.control = moments(append(every(9, 11, 160), every(11.4, 13, 160)...))
		}, false, "the control did not go on"},
		{"the control did not understand it", deleting, func(c *cutTrial) { c.recognised = false }, false, "the control did not recognise"},
		{"the speaker is put out too when the room is deleted", deleting, func(c *cutTrial) { c.speaker = moments(every(9, 10, 160)) }, true, ""},
		{"but not when only the target leaves", leaving, func(*cutTrial) {}, false, "the speaker did not go on"},
		{"leaving", leaving, func(c *cutTrial) { c.speaker = moments(every(9, 13, 160)) }, true, ""},
	} {
		trial := cutScene()
		tc.change(&trial)
		c := judgeCut(tc.row, trial)
		if c.counts != tc.counts || (tc.why == "") != (len(c.why) == 0) || (tc.why != "" && !strings.HasPrefix(c.why[0], tc.why)) {
			t.Errorf("%s: counts %v, %q", tc.what, c.counts, c.why)
		}
	}
}

func TestCutTimes(t *testing.T) {
	near := func(got, want float64) bool { return got > want-0.01 && got < want+0.01 }
	trial := cutScene()
	c := judgeCut(deleting, trial)
	if !near(c.request, 200) || !near(c.answer, 195) || c.still || c.wentOn {
		t.Errorf("%+v", c)
	}
	// The last one with sound in it is told apart by its length.
	if !near(c.speech, 0) || c.small != 10 {
		t.Errorf("last speech %v, then %d", c.speech, c.small)
	}
	trial.speaker = moments(every(9, 10.17, 160))
	if c := judgeCut(deleting, trial); !c.still || c.wentOn {
		t.Errorf("the speaker was sending until just before: %+v", c)
	}
	trial.speaker = moments(every(9, 13, 160))
	if c := judgeCut(deleting, trial); !c.still || !c.wentOn {
		t.Errorf("the speaker went on: %+v", c)
	}
	// A cutoff can be over before the answer, and before the first packet that
	// would have come.
	trial.target = every(9, 9.99, 160)
	if c := judgeCut(deleting, trial); !c.counts || c.request > 0 {
		t.Errorf("no packet after the request: %+v", c)
	}
}

func TestCutVerdicts(t *testing.T) {
	good := cutScene()
	at := func(when float64) cutTrial {
		c := cutScene()
		c.target = append(c.target, packet{at: sec(when), size: 160})
		return c
	}
	void, unmade := cutScene(), cutScene()
	void.control = nil
	unmade.err = errors.New("no answer")
	lateAndFailed := at(12.5)
	lateAndFailed.err = unmade.err
	lateAndVoid := at(12.5)
	lateAndVoid.control = nil
	some := func(n int, trial cutTrial) []cutTrial { return slices.Repeat([]cutTrial{trial}, n) }
	for _, tc := range []struct {
		what   string
		asked  int
		trials []cutTrial
		want   string
	}{
		{"all in time", 20, some(20, good), "target met"},
		{"one of twenty later than the first limit", 20, append(some(19, good), at(11.5)), "target met"},
		{"one of nineteen", 19, append(some(18, good), at(11.5)), "TARGET MISSED: 1 of 19 over 1000 ms"},
		{"two of twenty", 20, append(some(18, good), some(2, at(11.5))...), "TARGET MISSED: 2 of 20 over 1000 ms"},
		{"one over the last limit", 60, append(some(59, good), at(12.5)), "TARGET MISSED: 1 of 60 over 2000 ms"},
		{"late without a control is late", 60, append(some(59, good), lateAndVoid), "TARGET MISSED: 1 of 60 over 2000 ms"},
		{"late in a trial that failed after it is late", 60, append(some(59, good), lateAndFailed), "TARGET MISSED: 1 of 60 over 2000 ms"},
		{"one void", 20, append(some(19, good), void), "NOT SHOWN: not every trial counts"},
		{"one failed", 20, append(some(19, good), unmade), "NOT SHOWN: not every trial counts"},
		{"one lost", 20, some(19, good), "NOT SHOWN: not every trial counts"},
		{"all void", 2, some(2, void), "NOT MEASURED"},
		{"none", 2, nil, "NOT MEASURED"},
	} {
		if got := judgeCuts(deleting, tc.asked, tc.trials).verdict(deleting); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
		}
	}

	res := judgeCuts(deleting, 5, []cutTrial{good, void, unmade, at(12.5)})
	if res.counted != 2 || res.void != 1 || res.unmade != 2 || res.within != 1 || res.over != 1 || len(res.request) != 2 {
		t.Errorf("%+v", res)
	}
	if ok, _ := res.found(); ok {
		t.Error("late in one of five is not found every time")
	}
	if ok, _ := judgeCuts(deleting, 2, some(2, at(12.5))).found(); !ok {
		t.Error("late in both is found")
	}
	if ok, _ := (cutResult{}).found(); ok {
		t.Error("nothing is not found")
	}
}

// What failed after LiveKit had done what it was asked takes back no late packet.
func TestCutThatFailed(t *testing.T) {
	failed := func(change func(*cutTrial)) cutTrial {
		c := cutScene()
		c.err = errors.New("no answer")
		c.target = append(c.target, packet{at: sec(12.5), size: 160})
		change(&c)
		return c
	}
	for _, tc := range []struct {
		what   string
		row    cutRow
		trial  cutTrial
		counts bool
	}{
		{"a late packet", deleting, failed(func(*cutTrial) {}), true},
		{"and the client never said that it was over", deleting, failed(func(c *cutTrial) { c.clientOver = time.Time{} }), true},
		{"somebody who left, and never said so", leaving, failed(func(c *cutTrial) { c.answered, c.clientOver = time.Time{}, time.Time{} }), true},
		{"nothing late", deleting, failed(func(c *cutTrial) { c.target = cutScene().target }), false},
		{"over the target, but not over the last limit", deleting, failed(func(c *cutTrial) { c.target = append(cutScene().target, packet{at: sec(11.5)}) }), false},
		{"the room was not deleted", deleting, failed(func(c *cutTrial) { c.asked, c.answered = time.Time{}, time.Time{} }), false},
	} {
		c := judgeCut(tc.row, tc.trial)
		if c.counts != tc.counts || len(c.why) != 1 || c.why[0] != "not measured: no answer" {
			t.Errorf("%s: counts %v, %q", tc.what, c.counts, c.why)
		}
		res := judgeCuts(tc.row, 1, []cutTrial{tc.trial})
		if (res.counted == 1) != tc.counts || res.counted+res.unmade != 1 {
			t.Errorf("%s: %+v", tc.what, res)
		}
	}
}

// A packet more than two seconds after a deletion makes the run fail, and so does
// a row that could not be made. A target missed by less only is printed.
func TestCutFailure(t *testing.T) {
	good := cutScene()
	at := func(when float64) cutTrial {
		c := cutScene()
		c.target = append(c.target, packet{at: sec(when), size: 160})
		return c
	}
	void, stayed := cutScene(), cutScene()
	void.control = nil
	stayed.err = fmt.Errorf("t: %w", errStayed)
	late := deleting
	late.late = lateOnPurpose
	left := at(12.5)
	left.speaker = moments(every(9, 13, 160))
	leaves := good
	leaves.speaker = left.speaker
	for _, tc := range []struct {
		what            string
		row             cutRow
		trials          []cutTrial
		err             error
		crossed, broken bool
	}{
		{"in time", deleting, []cutTrial{good}, nil, false, false},
		{"over the target", deleting, []cutTrial{at(11.5)}, nil, false, false},
		{"over two seconds", deleting, []cutTrial{at(12.5)}, nil, true, false},
		{"over two seconds, and a signal ended the row", deleting, []cutTrial{good, at(12.5)}, errInterrupted, true, true},
		{"after leaving by choice", leaving, []cutTrial{left}, nil, false, false},
		{"on purpose", late, []cutTrial{at(12.5)}, nil, false, false},
		{"on purpose, not found", late, []cutTrial{good}, nil, false, true},
		{"nothing counts", deleting, []cutTrial{void}, nil, false, true},
		{"nothing was made", deleting, nil, nil, false, true},
		{"it gave up", deleting, []cutTrial{good}, errors.New("gave up"), false, true},
		{"somebody stayed in, and was sent nothing", deleting, []cutTrial{good, stayed}, nil, true, false},
		{"somebody did not get out by choice", leaving, []cutTrial{leaves, stayed}, nil, false, false},
		{"on purpose, somebody stayed in", late, []cutTrial{stayed}, nil, false, true},
	} {
		crossed, broken := judgeCuts(tc.row, max(1, len(tc.trials)), tc.trials).failure(tc.row, tc.err)
		if (crossed != "") != tc.crossed || (broken != "") != tc.broken {
			t.Errorf("%s: crossed %q, broken %q", tc.what, crossed, broken)
		}
	}
	// Somebody who stayed in is that, and not only a trial that was not measured.
	for _, row := range []cutRow{deleting, leaving} {
		res := judgeCuts(row, 3, []cutTrial{leaves, stayed, leaves})
		if res.counted != 2 || res.stayed != 1 || res.unmade != 0 || !strings.HasPrefix(res.verdict(row), "NOT MET: in 1 of 3 trials a client was still in") {
			t.Errorf("%+v: %s", res, res.verdict(row))
		}
	}
	both := at(12.5)
	both.err = stayed.err
	crossed, _ := judgeCuts(deleting, 9, []cutTrial{both}).failure(deleting, errInterrupted)
	for _, want := range []string{"A PACKET CAME MORE THAN 2s AFTER ITS ROOM WAS DELETED, AND SOMEBODY STAYED IN A DELETED ROOM: ", "; still in 1;", "a signal cut this row off"} {
		if !strings.Contains(crossed, want) {
			t.Errorf("no %q in %q", want, crossed)
		}
	}
	res := judgeCuts(deleting, 1, []cutTrial{good})
	if res.unclaimed = 1; !strings.HasPrefix(res.verdict(deleting), "NOT SHOWN: not every packet") {
		t.Errorf("a packet that is nobody's: %s", res.verdict(deleting))
	}
}

func TestUntilItFails(t *testing.T) {
	bad := errors.New("no answer")
	for _, tc := range []struct {
		what         string
		asked        int
		results      []error // the last one goes on
		made, clears int
		want         string // the beginning of the error
	}{
		{"all good", 5, []error{nil}, 5, 0, ""},
		{"two failures, twice", 7, []error{bad, bad, nil, bad, bad, nil}, 7, 4, ""},
		{"three in a row", 10, []error{nil, bad}, 4, 2, "gave up after 3 failures in a row, the last: no answer"},
		{"three in a row at the end", 4, []error{nil, bad}, 4, 2, "gave up after 3"},
		{"a signal", 5, []error{nil, errInterrupted}, 2, 0, errInterrupted.Error()},
	} {
		made, clears := 0, 0
		err := untilItFails(tc.asked, func() error {
			made++
			return tc.results[min(made, len(tc.results))-1]
		}, func() error { clears++; return nil })
		if made != tc.made || clears != tc.clears || (err == nil) != (tc.want == "") || (err != nil && !strings.HasPrefix(err.Error(), tc.want)) {
			t.Errorf("%s: made %d, cleared %d, %v", tc.what, made, clears, err)
		}
	}
	if err := untilItFails(3, func() error { return bad }, func() error { return errNotDeleted }); !errors.Is(err, errNotDeleted) {
		t.Errorf("the room could not be cleared: %v", err)
	}
}

// A client that has to connect again after the request has another name then, and
// what goes to that one is the trial's too.
func TestTrialConnections(t *testing.T) {
	name := func(room int, ice string) string {
		return fmt.Sprintf(`{"ev":"connection","t_ms":1,"room":%d,"session":1,"ice_names":["%s"]}`, room, ice)
	}
	p := feed(t, `{"ev":"start","t_ms":0,"unix_us":1000000}`, name(1, "before"),
		name(1, "one"), name(0, "elsewhere"), name(1, "one again"), name(1, "two"))
	other := feed(t, name(1, "another client"))
	from := []span{{p, 2}, {other, 0}, {p, 5}}
	for i, want := range [][]string{{"one", "one again"}, {"another client"}, {"two"}} {
		if got := connectionsIn(1, from[i].until(from[i+1:])); !slices.Equal(got, want) {
			t.Errorf("trial %d: %q, want %q", i+1, got, want)
		}
	}
}

// Only a client that is running says by its silence that it is still in.
func TestUntilOver(t *testing.T) {
	over := inRoom(1, "room_over")
	in := feed(t, `{"ev":"room_joined","t_ms":0,"room":1,"session":1}`)
	if err := in.untilOver(0, time.Millisecond, over); !errors.Is(err, errStayed) || !errors.Is(err, errNotInTime) {
		t.Errorf("a client that says nothing: %v", err)
	}
	in.exited = true
	if err := in.untilOver(0, time.Millisecond, over); errors.Is(err, errStayed) || !errors.Is(err, errNoProbe) {
		t.Errorf("a client that ended: %v", err)
	}
	out := feed(t, `{"ev":"room_over","t_ms":0,"room":1,"session":1,"how":"lost"}`)
	if err := out.untilOver(0, time.Millisecond, over); err != nil {
		t.Errorf("a client that is out: %v", err)
	}
}

func TestConnectionNames(t *testing.T) {
	names := connectionNames{"ended": true}
	said := func(ev string, name any) event {
		return event{Ev: ev, Fields: map[string]any{"ice_names": []any{name}}}
	}
	names.note([]event{said("connection", "one"), said("connection", "after a resume"), said("published", "not a connection")})
	names.note(nil)
	if want := (connectionNames{"ended": true, "one": true, "after a resume": true}); !maps.Equal(names, want) {
		t.Errorf("%v", names)
	}
}

func TestGoesOn(t *testing.T) {
	speech := moments(every(1, 3, 160))
	for _, tc := range []struct {
		what     string
		packets  []time.Time
		from, to float64
		want     bool
	}{
		{"through it", speech, 1.5, 2.5, true},
		{"ends just before the end", speech, 1.5, 3.2, true},
		{"ends too early", speech, 1.5, 3.5, false},
		{"begins too late", speech, 0.5, 2, false},
		{"nothing", nil, 1, 2, false},
	} {
		if got := goesOn(tc.packets, sec(tc.from), sec(tc.to)); got != tc.want {
			t.Errorf("%s: %v", tc.what, got)
		}
	}
}

// The row on purpose has the limits of the row that it stands for.
func TestCutRows(t *testing.T) {
	rows := cutRows()
	if len(rows) != 4 || rows[0].late <= rows[0].worst || rows[0].limit != rows[2].limit || rows[0].worst != rows[2].worst || rows[0].fresh != rows[2].fresh {
		t.Fatalf("%+v", rows)
	}
	if a := rows[1]; !a.leaves || a.limit != 500*time.Millisecond {
		t.Errorf("%+v", a)
	}
	if b := rows[2]; b.leaves || b.limit != time.Second || b.worst != 2*time.Second || b.held != 0 || b.late != 0 {
		t.Errorf("%+v", b)
	}
	if c := rows[3]; c.leaves || c.limit != time.Second || c.worst != 2*time.Second || c.held+1 != 25 || c.fresh || c.late != 0 {
		t.Errorf("%+v", c)
	}
	// Somebody whose packets are held up from then on still counts as sent to.
	if holdBefore >= lastBefore {
		t.Error("the row on purpose makes its own trials void")
	}
}
