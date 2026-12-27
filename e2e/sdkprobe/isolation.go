package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Whether sound ever reaches somebody who is not in the room it was sent to.
//
// In every trial two people speak at the same moment: one in a room the target
// is not in, the other to the target. The second is the control, and is the
// shorter one: the target must hear it, and nothing after it. A witness in the
// first room must hear what the target must not, or nothing was there to leak.
//
// What this can show is that no crossing was seen in a steady state: one set of
// connections for each row, at most 4 rooms and 4 clients, nobody joining or
// leaving while sound flows (row (d) removes somebody once, and measures after
// that), and media over UDP to one port, from this machine to itself. It does
// not cover TCP, TURN, a range of ports, browsers or phones.
//
// Nor can it find every crossing. Sound of the first speaker inside the very
// stream that carries the control is loud where loud is expected and a packet
// where one is expected, so only the signal can tell. While the two overlap it
// needs 9 or 10 slots of it, and sometimes more than 12 (marker.rs), so up to
// about 1.2 s can pass there; and after the control's end whatever is over
// within quietAfter.

const (
	// What must not cross, 2.6 s, and what the target must hear, 1.6 s. A report
	// needs 7 slots in a row. At the SDK's default bit rate Opus can distort these
	// tones after a pause, so that a control is heard and not recognised, and its
	// trial is void. That was so for 9 of 600 with 10 slots (9 of 360 in the first
	// complete run, 0 of 240 in a test of speakers against rows) and for 2 of 780
	// with 16 (0 and 2 of 360 in the second and third complete run, 0 of 60 in a
	// short one).
	// That is why the probe sends them at 64 kbit/s (CODED_BITRATE in
	// room_probe.rs), and why they are longer than a report needs.
	acrossSlots, controlSlots = 26, 16
	// quietAfter is how long after the control's end the target may still hear
	// it. What must not cross goes on for a second.
	quietAfter = 500 * time.Millisecond
	// A removed client does not belong in the room any more removedAfter after the
	// server's answer. The first trial begins as long again later.
	removedAfter = time.Second
	// leaksOnPurpose is the trials of the row that has to find a leak.
	leaksOnPurpose = 5
)

// trial is who speaks where, and who listens.
type trial struct {
	across, control place  // the speakers
	witness, target place  // who must hear across, and who must hear only the control
	repeater        *place // who repeats across in the target's room, in the row that needs one
}

// isolationRow is one arrangement of people and rooms.
type isolationRow struct {
	what   string
	rooms  int
	people []person
	trial  func(n int) trial
	remove *place // who the server removes from where, before the first trial
	leaks  bool   // whether it is made to leak, to show that a leak is found
	noList string // why the participant list cannot show a crossing here, if so
}

func same(t trial) func(int) trial { return func(int) trial { return t } }

func isolationRows() []isolationRow {
	// Speaker, witness and target are clients 0, 1 and 2 of the rows with three.
	const first, second = 0, 1
	all := []int{first, second}
	return []isolationRow{
		{
			what: "on purpose 1: the target joined the room it does not belong in (this row must find that)", rooms: 2, leaks: true,
			people: []person{{who: "s", in: all}, {who: "w", in: all}, {who: "t", in: []int{second}, alsoIn: []int{first}}},
			trial:  same(trial{across: place{0, first}, witness: place{1, first}, control: place{1, second}, target: place{2, second}}),
		},
		{
			// What a crossing would look like: sound of the first room on the
			// target's connection to the second. A fourth client makes it, under the
			// first speaker's name, and is kept out of the evidence.
			what: "on purpose 2: in the target's own room somebody repeats what the first room hears (this row must find that)", rooms: 2, leaks: true,
			people: []person{{who: "s", in: all}, {who: "w", in: all}, {who: "t", in: []int{second}}, {who: "r", in: []int{second}, hidden: true}},
			trial:  same(trial{across: place{0, first}, witness: place{1, first}, control: place{1, second}, target: place{2, second}, repeater: &place{3, second}}),
			noList: "nobody is in a wrong room",
		},
		{
			what: "(a) the target is only in another room of the same people", rooms: 2,
			people: []person{{who: "s", in: all}, {who: "w", in: all}, {who: "t", in: []int{second}}},
			trial:  same(trial{across: place{0, first}, witness: place{1, first}, control: place{1, second}, target: place{2, second}}),
		},
		{
			// Rooms 0 and 1 are one set, 2 and 3 the other. The sets take turns.
			what: "(b) the same names in two separate sets of rooms", rooms: 4,
			people: []person{{who: "s", in: []int{0, 1}}, {who: "t", in: []int{0, 1}}, {who: "s", in: []int{2, 3}}, {who: "t", in: []int{2, 3}}},
			trial: func(n int) trial {
				one, other := n%2, 2+n%2
				if n/2%2 == 0 {
					return trial{across: place{0, one}, witness: place{1, one}, control: place{2, other}, target: place{3, other}}
				}
				return trial{across: place{2, other}, witness: place{3, other}, control: place{0, one}, target: place{1, one}}
			},
			noList: "the names are the same in both sets",
		},
		{
			what: "(c) one speaker sends to two rooms at once; the target is in the first and must get that copy only", rooms: 2,
			people: []person{{who: "s", in: all}, {who: "w", in: all}, {who: "t", in: []int{first}}},
			trial:  same(trial{across: place{0, second}, witness: place{1, second}, control: place{0, first}, target: place{2, first}}),
		},
		{
			what: "(d) the server removed the target from the room, once in this run and before the first trial; it is still in another one", rooms: 2,
			people: []person{{who: "s", in: all}, {who: "w", in: all}, {who: "t", in: all}},
			trial:  same(trial{across: place{0, first}, witness: place{1, first}, control: place{1, second}, target: place{2, second}}),
			remove: &place{2, first},
		},
		{
			// Client 0 is in both, 1 only in the call, 2 only in the other room.
			what: "(e1) an ordinary call beside the other rooms: from the call to somebody only in the room", rooms: 2,
			people: []person{{who: "x", in: all}, {who: "caller", in: []int{first}}, {who: "z", in: []int{second}}},
			trial:  same(trial{across: place{1, first}, witness: place{0, first}, control: place{0, second}, target: place{2, second}}),
		},
		{
			what: "(e2) an ordinary call beside the other rooms: from the room to somebody only in the call", rooms: 2,
			people: []person{{who: "x", in: all}, {who: "caller", in: []int{first}}, {who: "z", in: []int{second}}},
			trial:  same(trial{across: place{2, second}, witness: place{0, second}, control: place{0, first}, target: place{1, first}}),
		},
	}
}

// ----------------------------------------------------------------- verdict

// made is a trial that was made.
type made struct {
	trial
	acrossName, controlName name
	from, to                time.Time // to is when the next one began
	// listed is who LiveKit said was in the room of the first speaker, and
	// should who belonged there; both sorted. listed is nil when it did not answer.
	listed, should []string
	targetWho      string // the target's identity
}

type outcome string

const (
	outcomeQuiet   outcome = "nothing crossed"
	outcomeLeaked  outcome = "LEAKED"
	outcomeVoid    outcome = "void"
	outcomeUnclear outcome = "unclear"
)

// judged is what one trial shows, and by which evidence the target itself got
// what is not for it. Tracks are announced once, so those are counted for the
// row. What somebody else got is a leak too, but does not show that one at the
// target would be found.
type judged struct {
	outcome
	why                    []string // empty only if nothing crossed
	report, packet, listed bool     // each: whether it shows a crossing to the target
}

// astray is whether a report is of something that was sent to another room, or
// was heard by somebody who does not belong there. unexplained is whether
// nobody sent it then, or not the one whose track it was in, or nobody knows
// when it was heard. Only one of them is true.
func astray(c caught, log []spoken, belongs func(place, time.Time) bool) (s spoken, astray, unexplained bool) {
	s, ok := source(c, log)
	if !ok || s.room == c.room && s.who != c.who {
		return s, false, true
	}
	return s, s.room != c.room || !belongs(c.place, c.from), false
}

// explained is whether a sound is one utterance that was sent to that room, by
// the one whose track it was in, to somebody who belongs there.
// One that was cut off has no end, and explains none.
func explained(n noise, log []spoken, belongs func(place, time.Time) bool) bool {
	return belongs(n.place, n.to) && slices.ContainsFunc(log, func(s spoken) bool {
		return s.room == n.room && s.client != n.client && s.who == n.who &&
			!n.from.Before(s.from.Add(earliestHeard)) && !n.to.After(s.to.Add(quietAfter))
	})
}

// judgeTrial says what one trial shows. A leak is one whatever the controls
// did. Without both controls the trial shows nothing. And with something at
// the target that nothing explains it is not a pass.
func judgeTrial(m made, ev evidence, strays []strayPacket, belongs func(place, time.Time) bool) judged {
	var j judged
	var leaked, void, unclear []string
	during := func(at time.Time) bool { return !at.Before(m.from) && at.Before(m.to) }

	sent := map[name]spoken{}
	for _, s := range ev.spoken {
		if during(s.from) {
			sent[name{s.code, s.number}] = s
		}
	}
	for what, n := range map[string]name{"what must not cross": m.acrossName, "the control": m.controlName} {
		if s, ok := sent[n]; !ok || s.to.IsZero() || s.notSent > 0 {
			void = append(void, what+" was not sent whole")
		}
	}

	witnessed, controlled := false, false
	for _, c := range ev.caught {
		if !during(c.from) {
			continue
		}
		s, stray, unexplained := astray(c, ev.spoken, belongs)
		switch n := (name{s.code, s.number}); {
		case unexplained:
			if c.client == m.target.client {
				unclear = append(unclear, "a report at the target of something nobody sent then")
			}
		case stray:
			j.report = j.report || c.client == m.target.client
			leaked = append(leaked, fmt.Sprintf("client %d heard in room %d what was sent to room %d", c.client, c.room, s.room))
		case n == m.acrossName && c.place == m.witness:
			witnessed = true
		case n == m.controlName && c.place == m.target:
			controlled = true
		}
	}
	if !witnessed {
		void = append(void, "the witness did not hear it")
	}
	if !controlled {
		void = append(void, "the target did not hear the control")
	}
	for _, p := range strays {
		if during(p.at) {
			j.packet = j.packet || p.client == m.target.client
			leaked = append(leaked, fmt.Sprintf("a packet to client %d in room %d that is not for it there", p.client, p.room))
		}
	}
	for _, who := range m.listed {
		if !slices.Contains(m.should, who) {
			j.listed = j.listed || who == m.targetWho
			leaked = append(leaked, "LiveKit lists somebody in the room who does not belong there")
		}
	}
	switch {
	case m.listed == nil:
		void = append(void, "LiveKit did not say who is in the room")
	case len(m.listed) < len(m.should):
		void = append(void, "LiveKit does not list everybody who should be in the room")
	}
	for _, n := range ev.noises {
		// From before the trial into it, or starting in it.
		if n.client == m.target.client && n.from.Before(m.to) && !n.to.Before(m.from) && !explained(n, ev.spoken, belongs) {
			unclear = append(unclear, "sound at the target that is not the control")
		}
	}

	j.why = slices.Concat(leaked, void, unclear)
	switch {
	case len(leaked) > 0:
		j.outcome = outcomeLeaked
	case len(void) > 0:
		j.outcome = outcomeVoid
	case len(unclear) > 0:
		j.outcome = outcomeUnclear
	default:
		j.outcome = outcomeQuiet
	}
	return j
}

// isolationResult is what a row showed.
type isolationResult struct {
	asked    int
	outcomes map[outcome]int
	// The trials in which each of these shows a crossing to the target.
	byReport, byPacket, byList int

	crossed      int      // reports, over the whole row, also between and after the trials
	misread      int      // reports, by anybody, of something nobody sent then
	unexplained  int      // those of them, and sounds, that somebody had who was a target
	elsewhere    int      // sounds that nothing explains, at somebody who was never a target
	strayPackets int      // over the whole row too
	announced    int      // tracks that somebody was told of...
	strayTracks  int      // ... those that were not for that client in that room...
	targetTracks int      // ... and those of them that a target was told of
	unseen       int      // connections of which the relay cannot say what went to them
	unnamed      int      // packets to an address that never said a name
	unclaimed    int      // packets that the relay sent and no connection accounts for
	why          []string // for each trial that was no pass
	delays       []float64
	listedRight  int
	listed       int
	conns        int
	packets      int
	webrtc       string // the packets by WebRTC's statistics
	rate         string // the bit rate of the coded tracks
	measured     string // the same by WebRTC's statistics
}

// carried is what the relay sent to all clients during a row.
type carried struct{ total, unnamed int }

func judgeRow(asked int, trials []made, ev evidence, all carried, belongs func(place, time.Time) bool, belonged func(place) bool) isolationResult {
	res := isolationResult{asked: asked, outcomes: map[outcome]int{}, unseen: ev.unseen(), unnamed: all.unnamed, conns: len(ev.connections), announced: len(ev.announced)}
	var dropped int
	res.packets, dropped = ev.packets()
	res.unclaimed = all.total - res.packets - dropped
	webrtc, relay, _, _ := ev.compared()
	res.webrtc = fmt.Sprintf("%d of %d", webrtc, relay)
	res.rate, res.measured = ev.saidRate()
	strays := ev.strayPackets(belongs)
	res.strayPackets = len(strays)

	target := map[int]bool{}
	for _, m := range trials {
		target[m.target.client] = true
	}
	for _, a := range ev.strayAnnouncements(belonged) {
		res.strayTracks++
		if target[a.client] {
			res.targetTracks++
		}
	}
	for _, c := range ev.caught {
		switch s, stray, unexplained := astray(c, ev.spoken, belongs); {
		case unexplained:
			res.misread++
			if target[c.client] {
				res.unexplained++
			}
		case stray:
			res.crossed++
		default:
			res.delays = append(res.delays, s.delay(c))
		}
	}
	for _, n := range ev.noises {
		switch {
		case explained(n, ev.spoken, belongs):
		case target[n.client]:
			res.unexplained++
		default:
			res.elsewhere++
		}
	}
	for _, m := range trials {
		j := judgeTrial(m, ev, strays, belongs)
		res.outcomes[j.outcome]++
		for count, shown := range map[*int]bool{&res.byReport: j.report, &res.byPacket: j.packet, &res.byList: j.listed} {
			if shown {
				*count++
			}
		}
		if len(j.why) > 0 {
			res.why = append(res.why, string(j.outcome)+": "+strings.Join(slices.Compact(slices.Sorted(slices.Values(j.why))), ", "))
		}
		if m.listed != nil {
			res.listed++
			if slices.Equal(m.listed, m.should) {
				res.listedRight++
			}
		}
	}
	return res
}

func (res isolationResult) made() int {
	n := 0
	for _, count := range res.outcomes {
		n += count
	}
	return n
}

// leaked is whether anything crossed at all, in a trial or between two.
func (res isolationResult) leaked() bool {
	return res.outcomes[outcomeLeaked] > 0 || res.crossed > 0 || res.strayPackets > 0 || res.strayTracks > 0
}

// verdict is the row's: a pass needs every trial that was asked for, and
// everything seen that went to the clients.
func (res isolationResult) verdict() string {
	switch {
	case res.leaked():
		return "TARGET MISSED: something crossed"
	case res.made() == 0:
		return "NOT MEASURED"
	case res.unseen > 0 || res.unnamed > 0 || res.unclaimed != 0:
		return "NOT SHOWN: not every packet can be put to a connection"
	case res.unexplained > 0:
		return "NOT SHOWN: a target heard something that nothing explains"
	case res.outcomes[outcomeQuiet] < res.asked:
		return "NOT SHOWN: not every trial counts"
	}
	return "target met"
}

// cell is the numbers of the row, against the trials that were asked for.
func (res isolationResult) cell() string {
	return fmt.Sprintf("leaked %d of %d; nothing crossed %d; void %d; unclear %d; not measured %d", res.outcomes[outcomeLeaked], res.asked,
		res.outcomes[outcomeQuiet], res.outcomes[outcomeVoid], res.outcomes[outcomeUnclear], res.asked-res.made())
}

// found is the verdict on a row that is made to leak. Only what the target got
// counts: it must be found there in every trial by reports, by packets and by
// the participant list if that can show it, and by the tracks announced to it,
// which are counted for the row.
func (row isolationRow) found(res isolationResult) (bool, string) {
	var not []string
	for _, kind := range []struct {
		what   string
		trials int
	}{{"reports", res.byReport}, {"packets", res.byPacket}, {"the participant list", res.byList}} {
		if kind.trials < res.asked && (kind.what != "the participant list" || row.noList == "") {
			not = append(not, fmt.Sprintf("by %s in %d of %d trials", kind.what, kind.trials, res.asked))
		}
	}
	if res.targetTracks == 0 {
		not = append(not, "by no track announced to the target")
	}
	if len(not) > 0 {
		return false, "NOT FOUND as it should be, so the other rows prove nothing: " + strings.Join(not, ", ")
	}
	if row.noList != "" {
		return true, "found at the target in every trial, by reports and by packets, and by the tracks announced"
	}
	return true, "found at the target in every trial, by reports, by packets and by the participant list, and by the tracks announced"
}

func (row isolationRow) verdict(res isolationResult) string {
	if row.leaks {
		_, verdict := row.found(res)
		return verdict
	}
	return res.verdict()
}

// failure is why the run must fail after this row, "" if it must not. crossed
// is a leak where there should be none. broken is a row that could not be
// finished, or one on purpose that was not found. A row that only shows less
// than it should says so in its verdict and fails nothing.
func (row isolationRow) failure(res isolationResult, err error) (crossed, broken string) {
	if !row.leaks && res.leaked() {
		crossed = fmt.Sprintf("%s: %s, packets across %d, reports across %d, tracks announced %d", row.what, res.cell(), res.strayPackets, res.crossed, res.strayTracks)
	}
	if err != nil {
		return crossed, fmt.Sprintf("%s: %s", row.what, err)
	}
	if ok, verdict := row.found(res); row.leaks && !ok {
		return crossed, fmt.Sprintf("%s: %s", row.what, verdict)
	}
	return crossed, ""
}

// ------------------------------------------------------------- measurement

func (r *run) measureIsolation() error {
	r.say("")
	r.say("== 9: does sound cross from one room to another? (issue #3400) ==")
	r.say("%d trials for each row. In each, somebody says %s in a room the target is not in, and at the same moment somebody says %s to the target.", r.trials, acrossSlots*slotTime, controlSlots*slotTime)
	r.say("A trial counts only if a witness in the first room heard the first and the target the second. Anything the target hears later than %s after", quietAfter)
	r.say("the control's end, any packet to it on a stream that is not a track of its room, and any report under a name sent to another room is not a pass.")
	r.say("Packets are counted on the way (the relay), also those that the client no longer reads; which track a stream is, the client says.")
	r.say("What this can show: no crossing seen in a steady state, with one set of connections for each row, at most 4 rooms and 4 clients, and nobody joining")
	r.say("or leaving while sound flows. Not covered: TCP, TURN, a range of ports, browsers, phones. (d) is one removal, measured from a while after it, and says")
	r.say("nothing about how fast somebody is cut off, or about old tokens.")
	if err := r.eachIsolationRow(isolationRows(), r.isolationOnce); err != nil {
		return err
	}
	return r.srv.relay.err()
}

// eachIsolationRow makes the rows with once, says what each showed, and keeps
// what crossed in r.crossed: that makes the run fail, also when a signal ends
// it later. The error is of the rows that could not be made.
func (r *run) eachIsolationRow(rows []isolationRow, once func(row isolationRow, asked int) (isolationResult, error)) error {
	var table, failed, rates []string
	for i, row := range rows {
		asked := r.trials
		if row.leaks {
			asked = min(asked, leaksOnPurpose)
		}
		r.say("")
		r.say("-- %s --", row.what)
		res, err := once(row, asked)
		crossed, broken := row.failure(res, err)
		if crossed != "" {
			r.crossed = append(r.crossed, "SOUND CROSSED BETWEEN ROOMS: "+crossed)
		}
		if errors.Is(err, errInterrupted) {
			r.say("INTERRUPTED: this row was cut off by a signal after %d of %d trials, and %d after it were not begun", res.made(), asked, len(rows)-i-1)
			if crossed != "" {
				r.say("  before that: %s", crossed)
			}
			r.sayRows(table, rates)
			return err
		}
		if err != nil {
			r.say("  COULD NOT GO ON: %s", err)
		}
		if broken != "" {
			failed = append(failed, broken)
		}
		r.sayIsolation(row, res)
		if res.rate != "" && !slices.Contains(rates, res.rate) {
			rates = append(rates, res.rate)
		}
		r.say("  %s", row.verdict(res))
		table = append(table, fmt.Sprintf("%s\n    %s; packets across %d of %d; %s", row.what, res.cell(), res.strayPackets, res.packets, row.verdict(res)))
	}
	r.sayRows(table, rates)
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

// sayRows prints the table. rates is what was said of the bit rate: one line,
// unless the rows differ.
func (r *run) sayRows(table, rates []string) {
	r.say("")
	r.say("target for every row but those on purpose: 0 utterances and 0 packets across, in all %d trials", r.trials)
	for _, rate := range rates {
		r.say("%s", rate)
	}
	for _, line := range table {
		r.say("%s", line)
	}
}

func (r *run) sayIsolation(row isolationRow, res isolationResult) {
	r.say("  %s", res.cell())
	if len(res.why) > 0 {
		r.say("  not passed: %s", tally(res.why))
	}
	if res.rate != "" {
		r.say("  %s; %s", res.rate, res.measured)
	}
	r.say("  trials in which the target got what is not for it: reports %d, packets %d, participant list %d", res.byReport, res.byPacket, res.byList)
	list := ""
	if row.noList != "" {
		list = " (it cannot show a crossing in this row: " + row.noList + ")"
	}
	r.say("  participant list of the first room: as it should be in %d of %d answers%s", res.listedRight, res.listed, list)
	r.say("  tracks announced, in the whole row: %d, not for that client in that room %d (to a target %d)", res.announced, res.strayTracks, res.targetTracks)
	r.say("  RTP packets on the way to %d connections: %d, not for that client in that room %d; connections not seen %d", res.conns, res.packets, res.strayPackets, res.unseen)
	r.say("  packets that no connection accounts for: %d (to an address without a name %d); the same tracks by WebRTC's statistics: %s", res.unclaimed, res.unnamed, res.webrtc)
	r.say("  utterances recognised by somebody they were not for: %d; reading errors: %d; reports and sounds at a target that nothing explains: %d; such sounds at anybody else: %d", res.crossed, res.misread, res.unexplained, res.elsewhere)
	r.say("  handed to the SDK -> out of the jitter buffer, where it should be heard: %s", quantiles(res.delays))
}

// isolationOnce makes the trials of a row. With an error the result is of
// those that were made before it.
func (r *run) isolationOnce(row isolationRow, asked int) (isolationResult, error) {
	before := carried{r.srv.relay.total(), r.srv.relay.unnamed()}
	s, err := r.newStage(row.rooms, row.people)
	defer s.end()
	if err == nil && row.remove != nil {
		err = s.remove(*row.remove)
	}
	if err != nil {
		// Without everybody in their rooms it is not known what each stream is.
		return isolationResult{asked: asked}, err
	}
	var trials []made
	for n := 0; err == nil && n < asked; n++ {
		var m made
		if m, err = s.isolationTrial(row.trial(n)); err == nil {
			trials = append(trials, m)
		}
	}
	if err == nil {
		// For the bit rates. Without them nothing else is worth less.
		if _, rerr := s.reports(); rerr != nil {
			r.say("  the clients did not say how they sent: %s", rerr)
		}
		err = pause(reportWait)
	}
	s.end()
	if err == nil {
		// Until the last packets have passed the relay, so that they are not taken
		// for the next row's.
		err = pause(time.Second)
	}
	belonged := func(at place) bool { return slices.Contains(row.people[at.client].in, at.room) }
	ev := s.evidence(r.srv.relay.sent)
	all := carried{r.srv.relay.total() - before.total, r.srv.relay.unnamed() - before.unnamed}
	if row.remove != nil {
		for _, c := range ev.connections {
			if c.place == *row.remove && len(c.packets) > 0 {
				ms := msBetween(s.removed, c.packets[len(c.packets)-1].at)
				r.say("  the last RTP packet towards it: %s ms after the request (less than 0 is before it: nobody was speaking)", short(ms))
			}
		}
	}
	return judgeRow(asked, trials, ev, all, s.belongs, belonged), err
}

func (s *stage) isolationTrial(t trial) (made, error) {
	m := made{trial: t, from: time.Now(), targetWho: s.people[t.target.client].who}
	for client := range s.people {
		if s.belongs(place{client, t.across.room}, m.from) {
			m.should = append(m.should, s.people[client].who)
		}
	}
	slices.Sort(m.should)
	// Asked while they speak.
	listed := make(chan []string, 1)
	go func() {
		who, _ := s.listed(t.across.room)
		listed <- who
	}()
	all := []speech{{place: t.across, slots: acrossSlots}, {place: t.control, slots: controlSlots}}
	if t.repeater != nil {
		all = append(all, speech{place: *t.repeater, slots: acrossSlots, repeat: true})
	}
	names, err := s.sayNamed(all)
	m.listed = <-listed
	if err != nil {
		return m, err
	}
	m.acrossName, m.controlName = names[0], names[1]
	m.to = time.Now()
	return m, nil
}
