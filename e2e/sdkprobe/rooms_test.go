package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSelection(t *testing.T) {
	for _, tc := range []struct {
		only    string
		want    []string
		wantErr bool
	}{
		// Nothing in byNameOnly is part of the default: asking for everything is as it was.
		{only: "", want: []string{"mute", "sent", "reasons", "resume", "cost", "logs"}},
		{only: "rooms", want: []string{"rooms"}},
		{only: "marker,isolation", want: []string{"marker", "isolation"}},
		{only: "mute, rooms", want: []string{"mute", "rooms"}},
		{only: "logs", want: []string{"logs"}},
		{only: "room", wantErr: true},
		{only: "rooms,", wantErr: true},
	} {
		got, err := selection(tc.only)
		if (err != nil) != tc.wantErr {
			t.Errorf("selection(%q): error %v, want one: %v", tc.only, err, tc.wantErr)
			continue
		}
		if len(got) != len(tc.want) {
			t.Errorf("selection(%q) = %v, want %v", tc.only, got, tc.want)
		}
		for _, name := range tc.want {
			if !got[name] {
				t.Errorf("selection(%q) = %v, without %s", tc.only, got, name)
			}
		}
	}
}

// Every arm fits the probe, and in every arm no tone but the unused one has
// more or less than one sender in one room.
func TestPlanTones(t *testing.T) {
	if !slices.Equal(roomArms, []int{1, 3, 5, 7}) {
		t.Errorf("the arms are %v; issue #3392 asks for 1, 3, 5 and 7 rooms", roomArms)
	}
	for _, rooms := range roomArms {
		if rooms > maxRooms {
			t.Errorf("an arm of %d rooms: the probe holds %d", rooms, maxRooms)
		}
		for rep := range 8 {
			plan := planTones(rooms, rep)
			senders := map[int]int{}
			for c := range roomClients {
				for room := range rooms {
					for _, hz := range plan.sent(c, room) {
						senders[hz]++
					}
				}
			}
			all := plan.all()
			slices.Sort(all)
			for i, hz := range all {
				want := 1
				if hz == plan.unused {
					want = 0
				}
				if senders[hz] != want {
					t.Errorf("%d rooms, repetition %d: %d Hz has %d senders, want %d", rooms, rep, hz, senders[hz], want)
				}
				if i > 0 && hz-all[i-1] < 100 {
					t.Errorf("%d rooms: %d Hz and %d Hz are too close for the analyser", rooms, all[i-1], hz)
				}
			}
			if len(senders) != 2*rooms+2 {
				t.Errorf("%d rooms, repetition %d: %d tones are sent, want one for each client and room and two controls", rooms, rep, len(senders))
			}
		}
	}
}

// hearingAll is what a listener gets from speaker when everything works.
func hearingAll(plan tonePlan, speaker int) []roomHearing {
	var got []roomHearing
	for room := range plan.voice[speaker] {
		h := roomHearing{due: 240, windows: 240, tones: map[int]float64{}}
		for _, hz := range plan.all() {
			h.tones[hz] = 0
		}
		for _, hz := range plan.sent(speaker, room) {
			h.tones[hz] = 240
		}
		got = append(got, h)
	}
	return got
}

func TestJudgeRooms(t *testing.T) {
	plan := planTones(3, 0) // client a's control is in room 0
	const speaker = 0
	control, voice := plan.control[speaker], plan.voice[speaker]
	odd := stray{listener: "b", track: trackLife{room: 2, session: 1, speaker: "a", windows: 300, found: map[int]float64{1900: 2}}, hz: 1900, sentBy: "b sends in room 5"}
	for _, tc := range []struct {
		name    string
		change  func(got []roomHearing)
		strays  []stray
		want    verdict
		missing []int
		why     []string
	}{
		{name: "everything heard", want: verdictHeard},
		{name: "a short dropout is still heard", change: func(g []roomHearing) { g[1].tones[voice[1]] = 217 }, want: verdictHeard},
		{name: "one room silent", change: func(g []roomHearing) { g[1].tones[voice[1]] = 0 }, want: verdictNotHeard, missing: []int{1}, why: []string{"missing in room 1 (0 of 240 windows)"}},
		{name: "one room heard half the time", change: func(g []roomHearing) { g[2].tones[voice[2]] = 120 }, want: verdictNotHeard, missing: []int{2}, why: []string{"room 2 (120 of 240 windows)"}},
		{name: "one room never joined", change: func(g []roomHearing) { g[2] = roomHearing{due: 240} }, want: verdictNotHeard, missing: []int{2}, why: []string{"room 2 (0 of 240 windows)"}},
		{name: "a late room, good for the one window it has", change: func(g []roomHearing) {
			g[1].windows, g[1].tones[voice[1]] = 1, 1
		}, want: verdictNotHeard, missing: []int{1}, why: []string{"room 1 (1 of 240 windows)"}},
		{name: "a room that comes a second late", change: func(g []roomHearing) {
			g[1].windows, g[1].tones[voice[1]] = 220, 220
		}, want: verdictHeard},
		{name: "control silent, every voice heard", change: func(g []roomHearing) { g[0].tones[control] = 0 }, want: verdictVoid, why: []string{"the control was not heard in its room 0"}},
		{name: "a stray tone", strays: []stray{odd}, want: verdictVoid, why: []string{"b in room 2 (join 1) found 1900 Hz from a, which b sends in room 5, in 2 of 300 windows"}},
		{name: "a void answer still names the missing rooms", change: func(g []roomHearing) { g[1].tones[voice[1]] = 0; g[2].tones[voice[2]] = 3 }, strays: []stray{odd}, want: verdictVoid, missing: []int{1, 2}, why: []string{"1900 Hz", "missing in room 1 (0 of 240 windows), 2 (3 of 240 windows)"}},
		{name: "another track than at the start", change: func(g []roomHearing) { g[1].replaced = true }, want: verdictVoid, why: []string{"room 1 ended or was replaced"}},
		{name: "nothing heard at all is void, and every room is missing", change: func(g []roomHearing) {
			for room := range g {
				g[room] = roomHearing{due: 240}
			}
		}, want: verdictVoid, missing: []int{0, 1, 2}, why: []string{"the control was not heard", "missing in room 0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := hearingAll(plan, speaker)
			if tc.change != nil {
				tc.change(got)
			}
			j := judgeRooms(plan, speaker, got, tc.strays)
			if j.verdict != tc.want || !slices.Equal(j.missing, tc.missing) {
				t.Errorf("judged %q, missing %v; want %q, missing %v", j.verdict, j.missing, tc.want, tc.missing)
			}
			for _, why := range tc.why {
				if !strings.Contains(j.why, why) {
					t.Errorf("because %q, want it to say %q", j.why, why)
				}
			}
			if (j.why == "") != (tc.want == verdictHeard) {
				t.Errorf("%q because %q", j.verdict, j.why)
			}
		})
	}
}

// What counts is how long was listened, by the listener's clock; a track that
// has less than before is another one.
func TestHearings(t *testing.T) {
	audio := func(ms, session, tracks string) event {
		p := feed(t, `{"ev":"start","t_ms":0,"unix_us":0}`, `{"ev":"audio","t_ms":`+ms+`,"room":0,"session":`+session+`,"tracks":[`+tracks+`]}`)
		return p.since(0)[1]
	}
	track := func(windows, heard string) string {
		return `{"speaker":"b","signal":{"windows":` + windows + `,"heard":{"550":` + heard + `}}}`
	}
	start := audio("1000", "1", track("10", "8"))
	none := map[int]event{}
	for _, tc := range []struct {
		name         string
		before, last map[int]event
		want         roomHearing
		heard        bool
	}{
		{"all along", map[int]event{0: start}, map[int]event{0: audio("13000", "1", track("250", "248"))}, roomHearing{due: 240, windows: 240, tones: map[int]float64{550: 240}}, true},
		{"the track came just before the end", map[int]event{0: audio("1000", "1", "")}, map[int]event{0: audio("13000", "1", track("1", "1"))}, roomHearing{due: 240, windows: 1, tones: map[int]float64{550: 1}}, false},
		{"the room was joined meanwhile", none, map[int]event{0: audio("13000", "1", track("2", "2"))}, roomHearing{due: 200, windows: 2, tones: map[int]float64{550: 2}}, false},
		{"the room was lost", map[int]event{0: start}, none, roomHearing{due: 200}, false},
		{"another track", map[int]event{0: start}, map[int]event{0: audio("13000", "2", track("5", "4"))}, roomHearing{due: 240, windows: 5, tones: map[int]float64{550: 4}, replaced: true}, false},
		{"another track with more windows and fewer of the tone", map[int]event{0: start}, map[int]event{0: audio("13000", "1", track("11", "7"))}, roomHearing{due: 240, windows: 11, tones: map[int]float64{550: 7}, replaced: true}, false},
	} {
		l := listening{from: time.UnixMilli(2000), to: time.UnixMilli(12000)}
		l.before[0].audio, l.last[0].audio = tc.before, tc.last
		got := l.hearings(0, 1)[0]
		if got.due != tc.want.due || got.windows != tc.want.windows || !maps.Equal(got.tones, tc.want.tones) || got.replaced != tc.want.replaced {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
		if got.heard(550) != tc.heard {
			t.Errorf("%s: heard %v, want %v", tc.name, got.heard(550), tc.heard)
		}
	}
}

// tonesLife is an event with what a track of b's yielded.
func tonesLife(ev, room, session, found, peak string) string {
	body := `"speaker":"b","signal":{"windows":100,"heard":{` + found + `},"max_peak":{` + peak + `}}`
	if ev == "audio" {
		body = `"tracks":[{` + body + `}]`
	}
	return `{"ev":"` + ev + `","t_ms":1,"room":` + room + `,"session":` + session + `,` + body + `}`
}

// Tones that do not belong are looked for in every track's whole life, the
// ones that are over included, each track counted once. The one nobody sends
// is kept apart from the others and does not make the answer void.
func TestUnsent(t *testing.T) {
	plan := planTones(3, 0) // b sends 550, 850 and 1150 Hz, and 2650 Hz in room 1
	life := tonesLife
	for _, tc := range []struct {
		name      string
		lines     []string
		tracks    int
		peak      float64
		strays    []string
		artefacts []string
	}{
		{name: "only what was sent", lines: []string{life("audio", "1", "1", `"850":90,"2650":90,"2800":0`, `"850":5000,"2650":4000,"2800":300`)}, tracks: 1, peak: 300},
		{name: "nobody's tone, reported twice, then over", lines: []string{
			life("audio", "1", "1", `"2800":1`, `"2800":1100`), life("audio", "1", "1", `"2800":2`, `"2800":1200`), life("track_over", "1", "1", `"2800":3`, `"2800":1300`),
		}, tracks: 1, peak: 1300, artefacts: []string{"artefact, not judged: a in room 1 (join 1) found 2800 Hz from b, which nobody sends, in 3 of 100 windows, largest peak 1300"}},
		{name: "before and after a rejoin", lines: []string{
			life("track_over", "2", "1", `"850":4`, `"850":2000`), life("audio", "2", "2", `"1150":90,"400":1`, `"1150":5000,"400":1500`),
		}, tracks: 2, peak: 2000, strays: []string{"room 2 (join 1) found 850 Hz from b, which b sends in room 1", "room 2 (join 2) found 400 Hz from b, which a sends in room 0"}},
		{name: "a control in another room", lines: []string{life("track_over", "0", "1", `"2650":1`, `"2650":1001`)}, tracks: 1, peak: 1001, strays: []string{"2650 Hz from b, which b sends in room 1"}},
		{name: "the listener's own tone, and nobody's", lines: []string{life("track_over", "1", "1", `"700":2,"2800":1`, `"700":1438,"2800":1100`)}, tracks: 1, peak: 1438, strays: []string{"700 Hz from b, which a sends in room 1"}, artefacts: []string{"2800 Hz"}},
		{name: "nothing received"},
	} {
		got := plan.unsent(0, feed(t, append([]string{`{"ev":"start","t_ms":0,"unix_us":0}`}, tc.lines...)...).since(0))
		if got.tracks != tc.tracks || got.peak != tc.peak {
			t.Errorf("%s: %+v, want %d tracks and a peak of %v", tc.name, got, tc.tracks, tc.peak)
		}
		var strays []string
		for _, s := range got.strays {
			strays = append(strays, s.String())
		}
		for what, found := range map[string][2][]string{"strays": {strays, tc.strays}, "artefacts": {got.artefactLines(), tc.artefacts}} {
			if !slices.EqualFunc(found[0], found[1], strings.Contains) {
				t.Errorf("%s: %s %q, want them to say %q", tc.name, what, found[0], found[1])
			}
		}
		if j := judgeRooms(plan, 1, hearingAll(plan, 1), got.strays); (j.verdict == verdictVoid) != (len(tc.strays) > 0) {
			t.Errorf("%s: judged %q (%s)", tc.name, j.verdict, j.why)
		}
	}
	if got := (unsentTones{}).String(); !strings.Contains(got, "not known") {
		t.Errorf("without a track: %q", got)
	}
}

// commandsTo is a probe's standard input that keeps what it is sent, and does
// something at each command.
type commandsTo struct {
	sent []string
	do   func(command string)
}

func (c *commandsTo) Write(b []byte) (int, error) {
	command := strings.TrimSpace(string(b))
	c.sent = append(c.sent, command)
	if c.do != nil {
		c.do(command)
	}
	return len(b), nil
}

func (c *commandsTo) Close() error { return nil }

// What was found before something failed is still returned, and a client that
// leaves everything also leaves a room it is still joining.
func TestWithUnsent(t *testing.T) {
	start := `{"ev":"start","t_ms":0,"unix_us":0}`
	a := feed(t, start, tonesLife("audio", "2", "1", `"850":4,"2800":1`, `"850":2000,"2800":1100`))
	b := feed(t, start,
		`{"ev":"connect_call","t_ms":1,"room":0}`, `{"ev":"room_joined","t_ms":2,"room":0}`,
		`{"ev":"connect_call","t_ms":3,"room":1}`,
		`{"ev":"connect_call","t_ms":4,"room":2}`, `{"ev":"room_over","t_ms":5,"room":2,"how":"left"}`,
	)
	in := &commandsTo{}
	in.do = func(command string) {
		b.line(`{"ev":"room_over","t_ms":6,"room":`+strings.TrimPrefix(command, "leave ")+`,"how":"left"}`, nil)
	}
	b.stdin = in
	pair := &roomPair{clients: [2]*probe{a, b}, names: make([]string, 3), plan: planTones(3, 0)}
	broken := errors.New("a step failed")
	unsent, err := pair.withUnsent(func() error { return broken })
	if !errors.Is(err, broken) {
		t.Errorf("error %v, want %v", err, broken)
	}
	if unsent.tracks != 1 || len(unsent.strays) != 1 || len(unsent.artefacts) != 1 {
		t.Errorf("found %+v, want one stray tone and one artefact in one track", unsent)
	}
	if want := []string{"leave 0", "leave 1"}; !slices.Equal(in.sent, want) {
		t.Errorf("sent %q, want %q", in.sent, want)
	}
}

func TestHeardCell(t *testing.T) {
	good := judgement{verdict: verdictHeard}
	missing := func(rooms ...int) judgement { return judgement{verdict: verdictNotHeard, missing: rooms} }
	void := func(rooms ...int) judgement { return judgement{verdict: verdictVoid, missing: rooms} }
	for _, tc := range []struct {
		asked  int
		judged []judgement
		want   string
	}{
		{2, []judgement{good, good}, "all 3 in 2 of 2"},
		{2, []judgement{good, missing(2)}, "all 3 in 1 of 2; missing 1 (room 2)"},
		{2, []judgement{good, void()}, "all 3 in 1 of 2; void 1"},
		{3, []judgement{void(), missing(2), good}, "all 3 in 1 of 3; void 1; missing 1 (room 2)"},
		{2, []judgement{void(2, 0), missing(2)}, "all 3 in 0 of 2; void 1; missing 2 (room 0,2)"},
		{5, []judgement{good, good}, "all 3 in 2 of 5; not measured 3"},
		{5, nil, "all 3 in 0 of 5; not measured 5"},
	} {
		if got := heardCell(3, tc.asked, tc.judged); got != tc.want {
			t.Errorf("%q, want %q", got, tc.want)
		}
	}
}

func TestRoomsRow(t *testing.T) {
	good := judgement{verdict: verdictHeard}
	void := judgement{verdict: verdictVoid, missing: []int{2}}
	runs := []roomsRun{
		{joined: [2]int{3, 3}, heard: [2]judgement{good, good}, connect: [2][]float64{{1, 2, 3}, {600, 100, 120}}, firstFrame: []float64{610, 110, math.NaN()}, gaps: [2][]float64{{0, 50, 0}, {0, 0, 0}}, unsent: unsentTones{tracks: 1, peak: 300}},
		{joined: [2]int{3, 2}, heard: [2]judgement{void, good}, connect: [2][]float64{{1, 2, 3}, {620, 140, math.NaN()}}, gaps: [2][]float64{{0, 0, 12000}, {0, 100, 0}}, unsent: unsentTones{tracks: 1, peak: 691}},
	}
	runs[0].again = &atOnce{joined: 3, heard: [2]judgement{good, good}, connect: []float64{100, 200, 300}, gaps: [2][]float64{{0, 0, 50}, {0, 0, 0}}, unsent: unsentTones{tracks: 1, peak: 200}}
	runs[1].again = &atOnce{joined: 2, heard: [2]judgement{void, good}, connect: []float64{100, 17459}, gaps: [2][]float64{{0, 600}, {0, 200}}, silent: []int{2}, unknown: 1, unsent: unsentTones{tracks: 1, peak: 1438}}
	both := roomArm{rooms: 3, asked: 2, runs: runs}
	half := roomArm{rooms: 3, asked: 5, runs: slices.Clone(runs)} // the second one's all-at-once phase failed, and it ended the arm
	half.runs[1].again = nil
	none := roomArm{rooms: 3, asked: 5}
	// Nobody was heard, so no tone was looked for: that is not a peak of 0.
	deaf := roomArm{rooms: 3, asked: 1, runs: []roomsRun{{joined: [2]int{3, 3}, again: &atOnce{joined: 3}}}}
	quiet := roomArm{rooms: 3, asked: 1, runs: []roomsRun{{joined: [2]int{3, 3}, unsent: unsentTones{tracks: 1}, again: &atOnce{joined: 3, unsent: unsentTones{tracks: 1}}}}}
	for want, arm := range map[string]roomArm{"-": deaf, "0": quiet} {
		for _, row := range []string{roomsRow(arm), atOnceRow(arm)} {
			if cells := strings.Split(row, " | "); cells[len(cells)-1] != want {
				t.Errorf("row %q, want it to end with a peak of %q", row, want)
			}
		}
	}
	// a's connects are not in the table, and b's first room is on its own.
	for _, tc := range []struct {
		row  string
		want []string
	}{
		{roomsRow(both), []string{"3", "3 of 3, 2 of 3", "all 3 in 2 of 2", "all 3 in 1 of 2; void 1; missing 1 (room 2)", "610 / 120", "610 / 110", "- / -", "100 / 12000", "-", "-", "691"}},
		{atOnceRow(both), []string{"3", "2 of 3", "all 3 in 2 of 2", "all 3 in 1 of 2; void 1; missing 1 (room 2)", "200", "17459", "1 of 6", "200 / 600", "1 of 6 (1 unknown)", "1438"}},
		{roomsRow(half), []string{"3", "3 of 3, 2 of 3", "all 3 in 2 of 5; not measured 3", "all 3 in 1 of 5; void 1; missing 1 (room 2); not measured 3", "610 / 120", "610 / 110", "- / -", "100 / 12000", "-", "-", "691"}},
		{atOnceRow(half), []string{"3", "3 of 3", "all 3 in 1 of 5; not measured 4", "all 3 in 1 of 5; not measured 4", "200", "300", "0 of 3", "0 / 50", "0 of 3", "200"}},
		{roomsRow(none), []string{"3", "-", "all 3 in 0 of 5; not measured 5", "all 3 in 0 of 5; not measured 5", "- / -", "- / -", "- / -", "- / -", "-", "-", "-"}},
		{atOnceRow(none), []string{"3", "-", "all 3 in 0 of 5; not measured 5", "all 3 in 0 of 5; not measured 5", "-", "-", "-", "- / -", "-", "-"}},
	} {
		var cells []string
		for _, c := range strings.Split(tc.row, " | ") {
			cells = append(cells, strings.TrimSpace(c))
		}
		if !slices.Equal(cells, tc.want) {
			t.Errorf("row %q,\nwant %q", cells, tc.want)
		}
	}
}

// An arm that fails takes neither its finished repetitions nor the other arms
// with it, and what is missing can be counted.
func TestMeasureArms(t *testing.T) {
	broken := errors.New("the probe has ended")
	var reported []string
	arms, err := measureArms(3, func(rooms, rep int) (*roomsRun, error) {
		switch {
		case rooms == 3:
			return nil, broken
		case rooms == 5 && rep == 1: // its first part is finished
			return &roomsRun{}, broken
		}
		return &roomsRun{again: &atOnce{}}, nil
	}, func(rooms int, runs []roomsRun) { reported = append(reported, fmt.Sprintf("%dx%d", rooms, len(runs))) })
	var made []string
	for _, a := range arms {
		atOnce := 0
		for _, one := range a.runs {
			if one.again != nil {
				atOnce++
			}
		}
		made = append(made, fmt.Sprintf("%d: %d and %d of %d", a.rooms, len(a.runs), atOnce, a.asked))
	}
	if want := []string{"1: 3 and 3 of 3", "3: 0 and 0 of 3", "5: 2 and 1 of 3", "7: 3 and 3 of 3"}; !slices.Equal(made, want) {
		t.Errorf("made %q, want %q", made, want)
	}
	if want := []string{"1x3", "5x2", "7x3"}; !slices.Equal(reported, want) {
		t.Errorf("reported %v, want %v", reported, want)
	}
	if !errors.Is(err, broken) || !strings.Contains(err.Error(), "3 rooms, repetition 1") || !strings.Contains(err.Error(), "5 rooms, repetition 2") {
		t.Errorf("error %v, want it to name both arms", err)
	}

	calls := 0
	arms, err = measureArms(2, func(int, int) (*roomsRun, error) { calls++; return nil, errInterrupted }, func(int, []roomsRun) {})
	if calls != 1 || len(arms) != 4 || !errors.Is(err, errInterrupted) {
		t.Errorf("after a signal: %d calls, %d arms, error %v", calls, len(arms), err)
	}

	// A signal in the second arm: the first is whole, and every other one is
	// there with what it has and a note.
	arms, err = measureArms(2, func(rooms, rep int) (*roomsRun, error) {
		if rooms == 3 && rep == 1 {
			return nil, errInterrupted
		}
		return &roomsRun{}, nil
	}, func(int, []roomsRun) {})
	if !errors.Is(err, errInterrupted) {
		t.Errorf("error %v after a signal", err)
	}
	if got, want := cutNote(arms), "3 rooms after 1 of 2 repetitions, 5 rooms after 0 of 2 repetitions, 7 rooms after 0 of 2 repetitions"; !strings.HasSuffix(got, ": "+want) {
		t.Errorf("note %q, want it to say %q", got, want)
	}
	if got := cutNote(arms[:1]); got != "" {
		t.Errorf("note %q on an arm that was finished", got)
	}
}

func TestNotMade(t *testing.T) {
	for _, tc := range []struct {
		only    string
		failed  []string
		wantErr bool
	}{
		{"", nil, false},
		{"", []string{"cost"}, false}, // reported, and the others count
		{"rooms", nil, false},
		{"rooms", []string{"rooms"}, true},
		{"mute,rooms", []string{"mute"}, true},
	} {
		if err := notMade(tc.only, tc.failed); (err != nil) != tc.wantErr {
			t.Errorf("notMade(%q, %v) = %v, want an error: %v", tc.only, tc.failed, err, tc.wantErr)
		}
	}
}

func TestSilentRooms(t *testing.T) {
	p := feed(t,
		`{"ev":"start","t_ms":0,"unix_us":0}`,
		`{"ev":"rtp","t_ms":1,"room":0,"sent":{"packets":9,"bytes":900}}`,
		`{"ev":"rtp","t_ms":1,"room":1,"sent":{"packets":0,"bytes":0}}`,
		`{"ev":"rtp","t_ms":1,"room":2,"error":"no statistics in time"}`,
	)
	events := p.since(1)
	silent, unknown := silentRooms(map[int]event{0: events[0], 1: events[1], 2: events[2]})
	if !slices.Equal(silent, []int{1}) || unknown != 1 {
		t.Errorf("silent %v and %d unknown, want [1] and 1", silent, unknown)
	}
}

func TestFailures(t *testing.T) {
	p := feed(t,
		`{"ev":"start","t_ms":0,"unix_us":0}`,
		`{"ev":"connect_failed","t_ms":1,"room":0,"error":"timed out"}`,
		`{"ev":"room_over","t_ms":1,"room":0,"how":"could not connect"}`,
		`{"ev":"room_joined","t_ms":2,"room":1}`,
		`{"ev":"room_over","t_ms":3,"room":1,"how":"lost: ROOM_DELETED"}`,
		`{"ev":"room_over","t_ms":4,"room":2,"how":"left"}`,
		`{"ev":"room_over","t_ms":5,"room":3,"how":"the room's task panicked"}`,
	)
	pair := &roomPair{clients: [2]*probe{p, p}, names: make([]string, 5)}
	if got, want := pair.failures(0, 0), []string{"a: connect_failed: timed out", "a: room 1: lost: ROOM_DELETED", "a: room 3: the room's task panicked"}; !slices.Equal(got, want) {
		t.Errorf("failures %q, want %q", got, want)
	}
	if got := pair.unsettled(1, 0); len(got) != 1 || !strings.Contains(got[0], "room 4") {
		t.Errorf("unsettled %q, want room 4 only", got)
	}
}

// feed gives a probe lines as its process would write them.
func feed(t *testing.T, lines ...string) *probe {
	t.Helper()
	r := &run{secrets: map[string]string{}, stray: map[string]int{}}
	p := &probe{r: r, name: "test", done: make(chan struct{}), changed: make(chan struct{})}
	for _, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("not JSON: %s", line)
		}
		p.line(line, nil)
	}
	return p
}

func TestRoomEvents(t *testing.T) {
	p := feed(t,
		`{"ev":"start","t_ms":0,"unix_us":1000000}`,
		`{"ev":"room_joined","t_ms":10,"room":0,"session":1}`,
		`{"ev":"room_joined","t_ms":11,"room":2,"session":1}`,
		`{"ev":"audio","t_ms":20,"room":2,"session":1,"fed":3,"tracks":[
			{"speaker":"a","frames":100,"signal":{"windows":20,"heard":{"440":20,"590":0}}},
			{"speaker":"c","frames":100,"signal":{"windows":20,"heard":{"440":0,"590":7}}}]}`,
		`{"ev":"audio","t_ms":30,"room":2,"session":1,"fed":3,"tracks":[
			{"speaker":"a","frames":200,"signal":{"windows":40,"heard":{"440":39,"590":0}}}]}`,
		`{"ev":"rtp","t_ms":31,"room":2,"session":1,"peer_connections":"single","subscriber_records":0,"tracks":[
			{"speaker":"a","packets":50,"bytes":4000,"lost":1,"samples":48000,"concealed_samples":480}]}`,
		`{"ev":"rtp","t_ms":32,"room":0,"session":1,"peer_connections":"dual","subscriber_records":9,"tracks":[]}`,
		`{"ev":"rtp","t_ms":33,"room":0,"session":1,"error":"no statistics in time"}`,
		`{"ev":"room_over","t_ms":40,"room":0,"session":1,"how":"left"}`,
	)
	pair := &roomPair{clients: [2]*probe{p, p}, names: make([]string, 3)}
	if in := pair.inRooms(0); !slices.Equal(in, []int{2}) {
		t.Errorf("in rooms %v, want [2]", in)
	}
	events := p.since(0)
	h := hearingFrom(events[4], "a").since(hearingFrom(events[3], "a"))
	if h.windows != 20 || h.tones[440] != 19 || h.tones[590] != 0 {
		t.Errorf("heard %+v between the two reports, want 19 of 20 windows of 440 Hz", h)
	}
	if h := hearingFrom(events[4], "nobody"); h.windows != 0 || h.heard(440) {
		t.Errorf("heard %+v from somebody who is not there", h)
	}
	if got, want := receivedFrom(events[5], "a"), (received{packets: 50, bytes: 4000, lost: 1, samples: 48000, concealed: 480}); got != want {
		t.Errorf("received %+v, want %+v", got, want)
	}
	for i, want := range map[int]string{
		5: "single, with statistics for one connection only",
		6: "dual, with statistics for a subscriber connection",
		7: "unknown",
	} {
		if got := connectionMode(events[i]); got != want {
			t.Errorf("event %d: mode %q, want %q", i, got, want)
		}
	}
	if _, ok := p.first(0, inRoom(1, "room_joined", "room_over")); ok {
		t.Error("an event of room 1 was found, and there is none")
	}
}

func TestLongestGap(t *testing.T) {
	line := func(ev string, ms, room, hz string) string {
		return `{"ev":"` + ev + `","t_ms":` + ms + `,"room":` + room + `,"speaker":"a","hz":` + hz + `}`
	}
	start := `{"ev":"start","t_ms":0,"unix_us":0}`
	on := line("tone_heard", "500", "1", "440")
	for _, tc := range []struct {
		name  string
		lines []string
		want  float64
	}{
		{"heard all along", []string{on}, 0},
		{"never heard", nil, 2000},
		{"lost and heard again", []string{on, line("tone_lost", "1500", "1", "440"), line("tone_heard", "1650", "1", "440")}, 150},
		{"the longer of two", []string{on, line("tone_lost", "1500", "1", "440"), line("tone_heard", "1550", "1", "440"), line("tone_lost", "1700", "1", "440"), line("tone_heard", "2100", "1", "440")}, 400},
		{"lost before the time that counts", []string{on, line("tone_lost", "900", "1", "440"), line("tone_heard", "1100", "1", "440")}, 100},
		{"lost and heard before it", []string{on, line("tone_lost", "600", "1", "440"), line("tone_heard", "900", "1", "440")}, 0},
		{"lost for good", []string{on, line("tone_lost", "2200", "1", "440")}, 800},
		{"lost after it", []string{on, line("tone_lost", "3200", "1", "440")}, 0},
		{"another room", []string{on, line("tone_lost", "1500", "2", "440")}, 0},
		{"another tone", []string{on, line("tone_lost", "1500", "1", "590")}, 0},
		{"no frames", []string{on, line("stall", "1500", "1", "0"), line("frames_resume", "1800", "1", "0")}, 300},
		{"no frames any more", []string{on, line("stall", "2500", "1", "0")}, 500},
		{"the track is over, and the next one is heard later", []string{on, `{"ev":"track_over","t_ms":1500,"room":1,"speaker":"a"}`, line("tone_heard", "1900", "1", "440")}, 400},
		{"the room is lost", []string{on, `{"ev":"room_over","t_ms":2000,"room":1}`}, 1000},
	} {
		p := feed(t, append([]string{start}, tc.lines...)...)
		got := longestGap(p.since(0), 1, "a", 440, time.UnixMilli(1000), time.UnixMilli(3000))
		if math.Abs(got-tc.want) > 0.001 {
			t.Errorf("%s: %v ms, want %v", tc.name, got, tc.want)
		}
	}
}

// A room probe's lines are searched like any other's: what it must not write
// makes the run fail, and is not kept.
func TestRoomProbeLeaks(t *testing.T) {
	const room, token = "fake-room-name", "fake.join.token"
	for _, tc := range []struct {
		name, line, want string
	}{
		{"clean", `{"ev":"connected","t_ms":1,"room":3}`, ""},
		{"a room name", `{"ev":"connect_failed","t_ms":1,"room":3,"error":"no such room: ` + room + `"}`, "a room name"},
		{"a token", `{"ev":"bad_command","t_ms":1,"why":"` + token + `"}`, "a join token"},
	} {
		p := feed(t)
		p.r.secret("a room name", room)
		p.r.secret("a join token", token)
		p.line(tc.line, nil)
		leaked := strings.Join(p.r.leaks, "; ")
		if (tc.want == "") != (leaked == "") || !strings.Contains(leaked, tc.want) {
			t.Errorf("%s: leaks %q, want %q", tc.name, leaked, tc.want)
		}
		if kept := len(p.since(0)); (kept == 1) != (tc.want == "") {
			t.Errorf("%s: %d events kept", tc.name, kept)
		}
	}
}

func TestSpoilToken(t *testing.T) {
	for _, tok := range []string{"fake.claims.Asignature", "fake.claims.signature"} {
		bad := spoilToken(tok)
		if bad == tok || len(bad) != len(tok) || !strings.HasPrefix(bad, "fake.claims.") {
			t.Errorf("spoilToken(%q) = %q", tok, bad)
		}
	}
}
