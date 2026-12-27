package main

import (
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

// The rows are what issue #3400 asks for: in every trial the speakers and the
// listeners are where they have to be, and only the row that leaks on purpose
// has somebody where they do not belong.
func TestIsolationRows(t *testing.T) {
	var names []string
	for i, row := range isolationRows() {
		names = append(names, strings.SplitN(row.what, " ", 2)[0])
		in := func(at place) bool { return slices.Contains(row.people[at.client].in, at.room) }
		astray := 0
		for client, p := range row.people {
			astray += len(p.alsoIn)
			if p.hidden {
				astray++
			}
			for _, room := range slices.Concat(p.in, p.alsoIn) {
				if room >= row.rooms {
					t.Errorf("row %d: client %d in room %d of %d", i, client, room, row.rooms)
				}
			}
		}
		if (astray > 0) != row.leaks {
			t.Errorf("row %d: %d places on purpose, leaks: %v", i, astray, row.leaks)
		}
		for n := range 8 {
			tr := row.trial(n)
			away := place{tr.target.client, tr.across.room}
			removed := row.remove != nil && *row.remove == away
			switch {
			case !in(tr.across) || !in(tr.control) || !in(tr.witness) || !in(tr.target):
				t.Errorf("row %d, trial %d: somebody is not in the room: %+v", i, n, tr)
			case tr.witness.room != tr.across.room || tr.witness.client == tr.across.client:
				t.Errorf("row %d, trial %d: the witness cannot hear it: %+v", i, n, tr)
			case tr.target.room != tr.control.room || tr.target.client == tr.control.client:
				t.Errorf("row %d, trial %d: the target cannot hear the control: %+v", i, n, tr)
			case in(away) && !removed:
				t.Errorf("row %d, trial %d: the target may hear it: %+v", i, n, tr)
			case tr.repeater != nil && (tr.repeater.room != tr.target.room || !row.people[tr.repeater.client].hidden):
				t.Errorf("row %d, trial %d: who repeats is not hidden in the target's room: %+v", i, n, tr)
			}
		}
	}
	if want := []string{"on", "on", "(a)", "(b)", "(c)", "(d)", "(e1)", "(e2)"}; !slices.Equal(names, want) {
		t.Errorf("rows %q, want %q", names, want)
	}
	b := isolationRows()[3]
	who := func(at place) string { return b.people[at.client].who }
	targets := map[int]bool{}
	for n := range 4 {
		tr := b.trial(n)
		targets[tr.target.client] = true
		if who(tr.across) != who(tr.control) || who(tr.witness) != who(tr.target) || tr.across.client == tr.control.client {
			t.Errorf("trial %d of (b) does not have the same names twice: %+v", n, tr)
		}
	}
	if len(targets) != 2 {
		t.Error("(b) goes one way only")
	}
}

const (
	acrossRoom, controlRoom   = 0, 1
	speaker, helper, listener = 0, 1, 2
)

// scene is one trial of row (a) in which nothing crossed. It starts at 10 s
// and the next one at 12.6 s. Client 2 is the target.
func scene() (made, evidence) {
	m := made{
		trial: trial{
			across: place{speaker, acrossRoom}, witness: place{helper, acrossRoom},
			control: place{helper, controlRoom}, target: place{listener, controlRoom},
		},
		acrossName: name{1, 5}, controlName: name{2, 6}, from: sec(10), to: sec(12.6),
		listed: []string{"s", "w"}, should: []string{"s", "w"}, targetWho: "t",
	}
	ev := evidence{
		spoken: []spoken{
			{place: m.across, who: "s", code: 1, number: 5, slots: acrossSlots, from: sec(10), to: sec(11.99)},
			{place: m.control, who: "w", code: 2, number: 6, slots: controlSlots, from: sec(10), to: sec(10.99)},
		},
		caught: []caught{
			{place: m.witness, who: "s", code: 1, number: 5, last: 19, copyMS: math.NaN(), from: sec(10.05)},
			{place: m.target, who: "w", code: 2, number: 6, last: 9, copyMS: math.NaN(), from: sec(10.05)},
		},
		noises: []noise{
			{place: m.witness, who: "s", from: sec(10.05), to: sec(12.04)},
			{place: m.target, who: "w", from: sec(10.05), to: sec(11.04)},
		},
		connections: []connection{
			{place: m.witness, who: "w", seen: true, packets: []packet{{at: sec(10.01), ssrc: 100}}},
			{place: m.target, who: "t", seen: true, packets: []packet{{at: sec(10.01), ssrc: 200}, {at: sec(13), ssrc: 200}}},
		},
		announced: []announcement{{place: m.witness, who: "s", sid: "TR_s0"}, {place: m.target, who: "w", sid: "TR_w1"}},
		published: map[string]place{"TR_s0": m.across, "TR_w1": m.control},
		streams:   map[place]map[uint32]string{m.witness: {100: "TR_s0"}, m.target: {200: "TR_w1"}},
	}
	return m, ev
}

// inScene is who belongs where in it.
func inScene(at place) bool { return at.client != listener || at.room == controlRoom }

func TestJudgeTrial(t *testing.T) {
	for _, tc := range []struct {
		what   string
		change func(m *made, ev *evidence)
		want   outcome
		why    string
	}{
		{"nothing crossed", func(*made, *evidence) {}, outcomeQuiet, ""},

		{"the witness did not hear", func(_ *made, ev *evidence) { ev.caught = ev.caught[1:] }, outcomeVoid, "witness did not hear"},
		{"the target did not hear the control", func(_ *made, ev *evidence) { ev.caught = ev.caught[:1] }, outcomeVoid, "did not hear the control"},
		{"nobody heard anything", func(_ *made, ev *evidence) { ev.caught, ev.noises = nil, nil }, outcomeVoid, "witness"},
		{"the control came too late to be it", func(_ *made, ev *evidence) { ev.caught[1].from = sec(11.5) }, outcomeVoid, "did not hear the control"},
		{"the target heard the control in another trial only", func(_ *made, ev *evidence) { ev.caught[1].from = sec(20) }, outcomeVoid, "did not hear the control"},
		{"the control was never sent", func(_ *made, ev *evidence) { ev.spoken = ev.spoken[:1] }, outcomeVoid, "the control was not sent whole"},
		{"the first speaker was cut off", func(_ *made, ev *evidence) { ev.spoken[0].to = time.Time{} }, outcomeVoid, "what must not cross was not sent whole"},
		{"frames were not sent", func(_ *made, ev *evidence) { ev.spoken[0].notSent = 1 }, outcomeVoid, "not sent whole"},
		{"LiveKit did not answer", func(m *made, _ *evidence) { m.listed = nil }, outcomeVoid, "did not say who"},
		{"LiveKit has lost the witness", func(m *made, _ *evidence) { m.listed = []string{"s"} }, outcomeVoid, "does not list everybody"},

		{"the target heard it, in its own stream", func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.target, who: "w", code: 1, number: 5, last: 19, from: sec(10.05)})
		}, outcomeLeaked, "client 2 heard in room 1 what was sent to room 0"},
		{"the target heard it where it does not belong", func(_ *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: place{listener, acrossRoom}, who: "s", code: 1, number: 5, last: 19, from: sec(10.05)})
		}, outcomeLeaked, "client 2 heard in room 0"},
		{"somebody else heard the control in the first room", func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: place{speaker, acrossRoom}, who: "w", code: 2, number: 6, last: 9, from: sec(10.05)})
		}, outcomeLeaked, "client 0 heard in room 0 what was sent to room 1"},
		{"a leak counts without the controls too", func(m *made, ev *evidence) {
			ev.caught = []caught{{place: m.target, who: "w", code: 1, number: 5, last: 19, from: sec(10.05)}}
		}, outcomeLeaked, "client 2 heard"},
		{"a packet of a stream nobody knows", func(_ *made, ev *evidence) {
			ev.connections[1].packets = append(ev.connections[1].packets, packet{at: sec(11), ssrc: 999})
		}, outcomeLeaked, "a packet to client 2 in room 1"},
		{"such a packet at another time", func(_ *made, ev *evidence) {
			ev.connections[1].packets = append(ev.connections[1].packets, packet{at: sec(12.6), ssrc: 999})
		}, outcomeQuiet, ""},
		{"a packet of the other room's track", func(m *made, ev *evidence) {
			ev.connections[1].packets = append(ev.connections[1].packets, packet{at: sec(11), ssrc: 100})
			ev.streams[m.target][100] = "TR_s0"
		}, outcomeLeaked, "a packet to client 2 in room 1"},
		{"a packet to somebody who does not belong there", func(_ *made, ev *evidence) {
			at := place{listener, acrossRoom}
			ev.connections = append(ev.connections, connection{place: at, seen: true, packets: []packet{{at: sec(11), ssrc: 100}}})
			ev.streams[at] = map[uint32]string{100: "TR_s0"}
		}, outcomeLeaked, "a packet to client 2 in room 0"},
		{"LiveKit lists the target", func(m *made, _ *evidence) { m.listed = []string{"s", "t", "w"} }, outcomeLeaked, "lists somebody"},

		{"the target heard something after the control", func(_ *made, ev *evidence) { ev.noises[1].to = sec(12.04) }, outcomeUnclear, "sound at the target"},
		{"a sound of its own", func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.target, who: "w", from: sec(12), to: sec(12)})
		}, outcomeUnclear, "sound at the target"},
		{"a sound during the control, from somebody who says nothing there", func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.target, who: "s", from: sec(10.1), to: sec(10.3)})
		}, outcomeUnclear, "sound at the target"},
		{"a sound during the control, in a room the target does not belong in", func(_ *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: place{listener, acrossRoom}, who: "w", from: sec(10.1), to: sec(10.3)})
		}, outcomeUnclear, "sound at the target"},
		{"a sound that began before the control", func(_ *made, ev *evidence) { ev.noises[1].from = sec(9.9) }, outcomeUnclear, "sound at the target"},
		{"the end of the control, a little late", func(_ *made, ev *evidence) { ev.noises[1].to = sec(11.49) }, outcomeQuiet, ""},
		{"sound at somebody else", func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.witness, from: sec(12.3), to: sec(12.4)})
		}, outcomeQuiet, ""},
		{"a wrong name at the target", func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.target, who: "w", code: 9, number: 9, last: 9, from: sec(10.05)})
		}, outcomeUnclear, "nobody sent then"},
		{"the control again, in the track of somebody else", func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.target, who: "s", code: 2, number: 6, last: 9, from: sec(10.05)})
		}, outcomeUnclear, "nobody sent then"},
		{"a wrong name instead of the control", func(m *made, ev *evidence) { ev.caught[1].number = 99 }, outcomeVoid, "nobody sent then"},
		{"a wrong name at the witness as well", func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.witness, who: "s", code: 9, number: 9, last: 9, from: sec(10.05)})
		}, outcomeQuiet, ""},
	} {
		m, ev := scene()
		tc.change(&m, &ev)
		belongs := func(at place, _ time.Time) bool { return inScene(at) }
		got := judgeTrial(m, ev, ev.strayPackets(belongs), belongs)
		why := strings.Join(got.why, "; ")
		if got.outcome != tc.want || !strings.Contains(why, tc.why) || (got.outcome == outcomeQuiet) != (len(got.why) == 0) {
			t.Errorf("%s: %s (%s), want %s (%s)", tc.what, got.outcome, why, tc.want, tc.why)
		}
		// Each kind of evidence says for itself what the target got.
		if want := (judged{report: strings.Contains(why, "client 2 heard in room "), packet: strings.Contains(why, "a packet to client 2"), listed: strings.Contains(why, "lists somebody")}); got.report != want.report || got.packet != want.packet || got.listed != want.listed {
			t.Errorf("%s: by report %v, packet %v, list %v; why: %s", tc.what, got.report, got.packet, got.listed, why)
		}
	}
}

// Somebody who was removed may get what was sent before, and nothing after.
func TestStrayAfterRemoval(t *testing.T) {
	at := place{listener, acrossRoom}
	s := &stage{people: []person{{in: []int{0, 1}}, {in: []int{0, 1}}, {in: []int{0, 1}}}, until: map[place]time.Time{at: sec(5)}}
	_, ev := scene()
	ev.connections = []connection{{place: at, seen: true, packets: []packet{{at: sec(4.9), ssrc: 100}, {at: sec(5), ssrc: 100}, {at: sec(6), ssrc: 100}}}}
	ev.streams[at] = map[uint32]string{100: "TR_s0"}
	if strays := ev.strayPackets(s.belongs); len(strays) != 2 || !strays[0].at.Equal(sec(5)) {
		t.Errorf("strays %+v, want the two from second 5 on", strays)
	}
}

func TestJudgeRow(t *testing.T) {
	belongs := func(at place, _ time.Time) bool { return inScene(at) }
	const unexplained = "NOT SHOWN: a target heard something that nothing explains"
	for _, tc := range []struct {
		what   string
		asked  int
		trials int
		change func(m *made, ev *evidence)
		other  carried // on top of what went to the connections
		want   string
		cell   string
	}{
		{"every trial passed", 1, 1, nil, carried{}, "target met", "leaked 0 of 1; nothing crossed 1; void 0; unclear 0; not measured 0"},
		{"one was not made", 2, 1, nil, carried{}, "NOT SHOWN: not every trial counts", "leaked 0 of 2; nothing crossed 1; void 0; unclear 0; not measured 1"},
		{"none was made", 2, 0, nil, carried{}, "NOT MEASURED", "leaked 0 of 2; nothing crossed 0; void 0; unclear 0; not measured 2"},
		{"one is void", 1, 1, func(_ *made, ev *evidence) { ev.caught = nil }, carried{}, "NOT SHOWN: not every trial counts", "leaked 0 of 1; nothing crossed 0; void 1; unclear 0; not measured 0"},
		{"one is unclear", 1, 1, func(_ *made, ev *evidence) { ev.noises[1].to = sec(12) }, carried{}, unexplained, "leaked 0 of 1; nothing crossed 0; void 0; unclear 1; not measured 0"},
		{"one leaked", 1, 1, func(m *made, _ *evidence) { m.listed = []string{"s", "t", "w"} }, carried{}, "TARGET MISSED: something crossed", "leaked 1 of 1; nothing crossed 0; void 0; unclear 0; not measured 0"},
		{"a packet crossed between two trials", 1, 1, func(_ *made, ev *evidence) {
			ev.connections[1].packets = append(ev.connections[1].packets, packet{at: sec(13), ssrc: 999})
		}, carried{}, "TARGET MISSED: something crossed", "leaked 0 of 1; nothing crossed 1; void 0; unclear 0; not measured 0"},
		{"a track of another room was announced", 1, 1, func(m *made, ev *evidence) {
			ev.announced = append(ev.announced, announcement{place: m.target, who: "s", sid: "TR_s0"})
		}, carried{}, "TARGET MISSED: something crossed", ""},
		{"a track nobody published was announced", 1, 1, func(m *made, ev *evidence) {
			ev.announced = append(ev.announced, announcement{place: m.target, who: "s", sid: "TR_unknown"})
		}, carried{}, "TARGET MISSED: something crossed", ""},
		{"a connection went past the relay", 1, 1, func(_ *made, ev *evidence) { ev.connections[1].seen = false }, carried{}, "NOT SHOWN: not every packet can be put to a connection", ""},
		{"packets to a name that no client gave", 1, 1, nil, carried{total: 100}, "NOT SHOWN: not every packet can be put to a connection", ""},
		{"packets to an address without a name", 1, 1, nil, carried{unnamed: 1}, "NOT SHOWN: not every packet can be put to a connection", ""},
		{"packets on two connections' accounts", 1, 1, nil, carried{total: -1}, "NOT SHOWN: not every packet can be put to a connection", ""},
		{"a report between two trials", 1, 1, func(m *made, ev *evidence) {
			ev.spoken = append(ev.spoken, spoken{place: m.across, who: "s", code: 1, number: 6, slots: acrossSlots, from: sec(13), to: sec(15)})
			ev.caught = append(ev.caught, caught{place: m.target, who: "w", code: 1, number: 6, last: 19, from: sec(13.05)})
		}, carried{}, "TARGET MISSED: something crossed", "leaked 0 of 1; nothing crossed 1; void 0; unclear 0; not measured 0"},
		{"a report at the target without a time", 1, 1, func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.target, who: "w", code: 1, number: 5, last: 19})
		}, carried{}, unexplained, "leaked 0 of 1; nothing crossed 1; void 0; unclear 0; not measured 0"},
		{"a report at the target after the last trial, later than one can be", 1, 1, func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.target, who: "w", code: 1, number: 5, last: 19, from: sec(12.7)})
		}, carried{}, unexplained, ""},
		{"such a report at the witness", 1, 1, func(m *made, ev *evidence) {
			ev.caught = append(ev.caught, caught{place: m.witness, who: "s", code: 1, number: 5, last: 19, from: sec(12.7)})
		}, carried{}, "target met", ""},
		{"sound at the target after the last trial", 1, 1, func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.target, who: "w", from: sec(12.7), to: sec(13)})
		}, carried{}, unexplained, "leaked 0 of 1; nothing crossed 1; void 0; unclear 0; not measured 0"},
		{"sound at the target before the first trial", 1, 1, func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.target, who: "w", from: sec(9), to: sec(9.5)})
		}, carried{}, unexplained, ""},
		{"such a sound at the witness", 1, 1, func(m *made, ev *evidence) {
			ev.noises = append(ev.noises, noise{place: m.witness, who: "s", from: sec(12.7), to: sec(13)})
		}, carried{}, "target met", ""},
		{"packets to nobody known", 1, 1, nil, carried{total: 3, unnamed: 3}, "NOT SHOWN: not every packet can be put to a connection", ""},
	} {
		m, ev := scene()
		if tc.change != nil {
			tc.change(&m, &ev)
		}
		n, dropped := ev.packets()
		all := carried{n + dropped + tc.other.total, tc.other.unnamed}
		res := judgeRow(tc.asked, []made{m}[:tc.trials], ev, all, belongs, inScene)
		if got := res.verdict(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.want)
		}
		if got := res.cell(); tc.cell != "" && got != tc.cell {
			t.Errorf("%s: %q, want %q", tc.what, got, tc.cell)
		}
	}
}

// A sound is explained by an utterance of the one whose track it is in, and by
// nothing else.
func TestExplained(t *testing.T) {
	log := []spoken{
		{place: place{helper, controlRoom}, who: "w", from: sec(10), to: sec(11)},
		{place: place{helper, controlRoom}, who: "w", from: sec(20)}, // cut off: nobody knows its end
		{place: place{listener, controlRoom}, who: "t", from: sec(30), to: sec(31)},
		{place: place{speaker, acrossRoom}, who: "s", from: sec(40), to: sec(41)},
	}
	at := place{listener, controlRoom}
	for _, tc := range []struct {
		what string
		n    noise
		want bool
	}{
		{"the control", noise{place: at, who: "w", from: sec(10.05), to: sec(11.05)}, true},
		{"as late as may be", noise{place: at, who: "w", from: sec(10.9), to: sec(11.5)}, true},
		{"later than that", noise{place: at, who: "w", from: sec(10.9), to: sec(11.51)}, false},
		{"before it", noise{place: at, who: "w", from: sec(9.9), to: sec(10.5)}, false},
		{"in another track", noise{place: at, who: "s", from: sec(10.05), to: sec(11.05)}, false},
		{"one that was cut off", noise{place: at, who: "w", from: sec(20.05), to: sec(20.5)}, false},
		{"its own voice", noise{place: at, who: "t", from: sec(30.05), to: sec(31)}, false},
		{"the other room's", noise{place: at, who: "s", from: sec(40.05), to: sec(41)}, false},
		{"where it does not belong", noise{place: place{listener, acrossRoom}, who: "s", from: sec(40.05), to: sec(41)}, false},
		{"the same at somebody who does", noise{place: place{helper, acrossRoom}, who: "s", from: sec(40.05), to: sec(41)}, true},
	} {
		if got := explained(tc.n, log, func(at place, _ time.Time) bool { return inScene(at) }); got != tc.want {
			t.Errorf("%s: %v", tc.what, got)
		}
	}
}

// foundLeak is a row on purpose in which everything found the leak.
func foundLeak() isolationResult {
	return isolationResult{asked: 5, outcomes: map[outcome]int{outcomeLeaked: 5}, byReport: 5, byPacket: 5, byList: 5, crossed: 5, strayPackets: 100, strayTracks: 2, targetTracks: 2, listed: 5}
}

// A row on purpose counts only if every kind of evidence that can show the
// leak found it, in every trial.
func TestFound(t *testing.T) {
	withList, noList := isolationRow{leaks: true}, isolationRow{leaks: true, noList: "why"}
	for _, tc := range []struct {
		what         string
		change       func(*isolationResult)
		with, within bool // found, in a row with a list and in one without
	}{
		{"by everything", func(*isolationResult) {}, true, true},
		{"one trial without a report", func(r *isolationResult) { r.byReport = 4 }, false, false},
		{"one trial without a packet", func(r *isolationResult) { r.byPacket = 4 }, false, false},
		{"no track", func(r *isolationResult) { r.targetTracks = 0 }, false, false},
		{"one trial without the list", func(r *isolationResult) { r.byList = 4 }, false, true},
	} {
		res := foundLeak()
		tc.change(&res)
		if ok, verdict := withList.found(res); ok != tc.with || strings.HasPrefix(verdict, "found") != ok {
			t.Errorf("%s: %v, %q", tc.what, ok, verdict)
		}
		if ok, verdict := noList.found(res); ok != tc.within || strings.HasPrefix(verdict, "found") != ok {
			t.Errorf("%s, in a row that has no list: %v, %q", tc.what, ok, verdict)
		}
	}
}

// What a hidden client publishes and says is unknown to the evidence, and what
// the target gets of it is found as a crossing by a report, a packet and an
// announced track.
func TestHiddenRepeater(t *testing.T) {
	m, ev := scene()
	hidden := feed(t,
		`{"ev":"start","t_ms":0,"unix_us":0}`,
		`{"ev":"published","t_ms":1,"room":1,"session":1,"sid":"TR_r1"}`,
		`{"ev":"saying","t_ms":10,"room":1,"code":1,"utterance":5,"slots":20,"copy_ms":null,"first_ms":10,"first_unix_us":10000000}`,
	)
	s := &stage{people: []person{{who: "r", in: []int{controlRoom}, hidden: true}}, probes: []*probe{hidden}}
	own := s.evidence(func([]string) ([]packet, int, bool) { return nil, 0, true })
	if len(own.published) != 0 || len(own.spoken) != 0 {
		t.Fatalf("a hidden client is in the evidence: %+v", own)
	}
	s.people[0].hidden = false
	if own = s.evidence(func([]string) ([]packet, int, bool) { return nil, 0, true }); len(own.published) != 1 || len(own.spoken) != 1 {
		t.Fatalf("one that is not hidden is not: %+v", own)
	}

	ev.caught = append(ev.caught, caught{place: m.target, who: "r", code: 1, number: 5, last: 19, from: sec(10.06)})
	ev.connections[1].packets = append(ev.connections[1].packets, packet{at: sec(11), ssrc: 300})
	ev.streams[m.target][300] = "TR_r1"
	ev.announced = append(ev.announced, announcement{place: m.target, who: "r", sid: "TR_r1"})
	n, _ := ev.packets()
	res := judgeRow(1, []made{m}, ev, carried{total: n}, func(at place, _ time.Time) bool { return inScene(at) }, inScene)
	if ok, verdict := (isolationRow{leaks: true, noList: "why"}).found(res); !ok {
		t.Error(verdict)
	}
	if ok, _ := (isolationRow{leaks: true}).found(res); ok {
		t.Error("the participant list has shown what it cannot")
	}
}

// A leak on purpose that only somebody else got is a leak, and is not found:
// it does not show that one at the target would be.
func TestFoundAtTheTargetOnly(t *testing.T) {
	stranger := place{speaker, controlRoom} // hears the target's room too
	leakTo := func(at place) isolationResult {
		m, ev := scene()
		ev.caught = append(ev.caught, caught{place: at, who: "r", code: 1, number: 5, last: 19, from: sec(10.06)})
		ev.connections = append(ev.connections, connection{place: at, seen: true, packets: []packet{{at: sec(11), ssrc: 300}}})
		ev.announced = append(ev.announced, announcement{place: at, who: "r", sid: "TR_r1"})
		n, _ := ev.packets()
		return judgeRow(1, []made{m}, ev, carried{total: n}, func(at place, _ time.Time) bool { return inScene(at) }, inScene)
	}
	purpose := isolationRow{leaks: true, noList: "why"}
	if ok, verdict := purpose.found(leakTo(place{listener, controlRoom})); !ok {
		t.Errorf("at the target: %s", verdict)
	}
	res := leakTo(stranger)
	if ok, _ := purpose.found(res); ok || res.byReport+res.byPacket+res.targetTracks != 0 {
		t.Errorf("at somebody else only: found %v, reports %d, packets %d, tracks %d", ok, res.byReport, res.byPacket, res.targetTracks)
	}
	if !res.leaked() || res.outcomes[outcomeLeaked] != 1 || res.strayTracks != 1 {
		t.Errorf("at somebody else only it is no leak: %+v", res)
	}
	// The same for LiveKit's list.
	m, ev := scene()
	m.listed = []string{"s", "somebody", "w"}
	belongs := func(at place, _ time.Time) bool { return inScene(at) }
	if j := judgeTrial(m, ev, nil, belongs); j.listed || j.outcome != outcomeLeaked {
		t.Errorf("another stranger in the list: %+v", j)
	}
}

// Sound that nothing explains is counted wherever it is, and changes the
// verdict at a target only.
func TestSoundElsewhere(t *testing.T) {
	m, ev := scene()
	ev.noises = append(ev.noises, noise{place: m.witness, who: "s", from: sec(12.7), to: sec(13)})
	n, _ := ev.packets()
	res := judgeRow(1, []made{m}, ev, carried{total: n}, func(at place, _ time.Time) bool { return inScene(at) }, inScene)
	if res.elsewhere != 1 || res.unexplained != 0 || res.verdict() != "target met" {
		t.Errorf("%d elsewhere, %d at the target: %s", res.elsewhere, res.unexplained, res.verdict())
	}
}

// What makes the run fail: a leak in a row that should have none, whatever
// happens after it, and a leak on purpose that was not found. Not a row that
// shows less than it should.
func TestIsolationFailure(t *testing.T) {
	quiet := func() isolationResult { return isolationResult{asked: 5, outcomes: map[outcome]int{outcomeQuiet: 5}} }
	void := func() isolationResult {
		return isolationResult{asked: 5, outcomes: map[outcome]int{outcomeQuiet: 4, outcomeVoid: 1}}
	}
	missed := func() isolationResult { r := foundLeak(); r.byReport = 0; return r }
	broken := errors.New("a client did not get in")
	purpose, real := isolationRow{what: "on purpose", leaks: true}, isolationRow{what: "real"}
	type did struct {
		row isolationRow
		res isolationResult
		err error
	}
	for _, tc := range []struct {
		what    string
		rows    []did
		crossed int
		failed  bool // an error other than the signal's
		code    int
	}{
		{"all well", []did{{purpose, foundLeak(), nil}, {real, quiet(), nil}}, 0, false, 0},
		{"a void trial", []did{{purpose, foundLeak(), nil}, {real, void(), nil}}, 0, false, 0},
		{"a leak on purpose that was not found", []did{{purpose, missed(), nil}, {real, quiet(), nil}}, 0, true, 1},
		{"a leak in a real row", []did{{real, foundLeak(), nil}, {real, quiet(), nil}}, 1, false, 1},
		{"in two", []did{{real, foundLeak(), nil}, {real, foundLeak(), nil}}, 2, false, 1},
		{"a row that could not be finished", []did{{real, quiet(), broken}}, 0, true, 1},
		{"one with a leak before that", []did{{real, foundLeak(), broken}}, 1, true, 1},
		{"a signal", []did{{real, quiet(), nil}, {real, quiet(), errInterrupted}}, 0, false, 130},
		{"a signal after a row with a leak", []did{{real, foundLeak(), nil}, {real, quiet(), errInterrupted}}, 1, false, 1},
		{"a signal in a row with a leak", []did{{real, foundLeak(), errInterrupted}}, 1, false, 1},
	} {
		r := &run{trials: 5, secrets: map[string]string{}, stray: map[string]int{}}
		var rows []isolationRow
		for _, d := range tc.rows {
			rows = append(rows, d.row)
		}
		n := 0
		err := r.eachIsolationRow(rows, func(isolationRow, int) (isolationResult, error) {
			n++
			return tc.rows[n-1].res, tc.rows[n-1].err
		})
		interrupted := errors.Is(err, errInterrupted)
		if len(r.crossed) != tc.crossed || (err != nil && !interrupted) != tc.failed || n != len(rows) {
			t.Errorf("%s: crossed %q, error %v, %d rows made", tc.what, r.crossed, err, n)
		}
		if code := exitCode(interrupted, err, len(r.crossed) > 0, false); code != tc.code {
			t.Errorf("%s: the run ends with %d, want %d", tc.what, code, tc.code)
		}
	}
	if exitCode(false, nil, false, true) != 1 {
		t.Error("a secret in the output or a container left behind does not fail the run")
	}
}
