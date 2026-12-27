package main

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// How soon the last packet comes to somebody who has to stop hearing a room
// (issue #3402).
//
// In every trial somebody speaks in the room, and in the middle of it the target
// leaves, or the room is deleted. The relay says when the last RTP packet went to
// the target, whether or not its client still read it. That is only a cutoff if it
// was the end of something: so a trial counts only if the relay saw the speaker
// sending to that room and the target being sent to until the request, and if a
// control went on hearing the same speaker for controlOn after it. When a room
// is deleted the speaker loses it too; the control hears the same words in
// another room.
//
// A packet later than the limit is late whatever the controls did, and whatever
// went wrong in the trial after LiveKit had done what it was asked. One that comes
// more than deleteWorst after a deletion makes the run fail; between that and the
// target it is only printed.
//
// The time runs from this program's request, before it is sent, to the relay's
// forwarding of the packet. The way from there to the client is this machine's
// loopback. A real one's network and jitter buffer come on top.

const (
	// The speaker goes on for this long.
	cutSlots = 45
	// The request comes this long after the speech began, and up to cutSpread
	// later, so that it does not always fall on the same part of a packet's 20 ms.
	cutAfter, cutSpread = 900 * time.Millisecond, 200 * time.Millisecond
	// controlOn is how long after the request the control must go on hearing it.
	controlOn = 2500 * time.Millisecond
	// watchFor is how long after the request the next trial begins at the earliest.
	// Packets that come later still are counted all the same.
	watchFor = 3500 * time.Millisecond
	// Somebody is being sent to if in the half second before the request at least
	// this many of the 25 packets came, the last of them at most lastBefore earlier.
	soundBefore, minBefore = 500 * time.Millisecond, 15
	lastBefore             = 100 * time.Millisecond
	// longestPause is the longest pause between two packets of somebody who goes on.
	longestPause = 300 * time.Millisecond
	// stillSending: the speaker's last packet came at most this long before the
	// target's last one (three packets).
	stillSending = 60 * time.Millisecond

	leaveLimit, deleteLimit, deleteWorst = 500 * time.Millisecond, time.Second, 2 * time.Second
	// heldBefore is the rooms that the target of the last row has held, one after
	// another, when the room of its first trial is deleted, that one included.
	heldBefore = 25
	// lateOnPurpose is how much later the relay delivers in the row on purpose.
	lateOnPurpose = 2500 * time.Millisecond
	cutsOnPurpose = 5
	// holdBefore is how long before the request the relay begins with that: long
	// enough that some packets are always on their way, and within lastBefore.
	holdBefore = 70 * time.Millisecond

	// failuresInARow ends a row: something is wrong that will not go away.
	failuresInARow = 3
)

// cutRow is one way to be cut off.
type cutRow struct {
	what   string
	leaves bool          // the target leaves by itself; otherwise the room is deleted
	held   int           // rooms that the target holds one after another before the first trial
	fresh  bool          // a new client for every trial
	limit  time.Duration // for 95% of the trials
	worst  time.Duration // for all of them; 0 if there is no such limit
	late   time.Duration // how much later the relay delivers to the target, on purpose
}

func cutRows() []cutRow {
	return []cutRow{
		{what: "on purpose: the room is deleted, and the relay holds up what goes to the target (this row must find that)", fresh: true, limit: deleteLimit, worst: deleteWorst, late: lateOnPurpose},
		{what: "(a) the target leaves by choice", leaves: true, limit: leaveLimit},
		{what: "(b) the room is deleted; a new client every time", fresh: true, limit: deleteLimit, worst: deleteWorst},
		{what: fmt.Sprintf("(c) the room is deleted; one client that has held %d rooms by the first trial, and one more in each", heldBefore), held: heldBefore - 1, limit: deleteLimit, worst: deleteWorst},
	}
}

// ----------------------------------------------------------------- verdict

// cutTrial is what one trial showed. Every time is of this machine's clock.
type cutTrial struct {
	// The request, and LiveKit's answer to it. asked is zero if the request was
	// never made or was refused: then no packet is late.
	asked, answered time.Time
	clientOver      time.Time   // when the target's client said that the room was over
	until           time.Time   // when the speaker was to stop
	target          []packet    // the RTP packets that went to the target
	speaker         []time.Time // those that the speaker sent to the same room
	control         []time.Time // those that went to the control
	recognised      bool        // whether the control's client recognised the speech after the request
	err             error       // why the trial was not made to its end
}

// cut is the verdict on one trial.
type cut struct {
	counts  bool // it says when the target was cut off
	why     []string
	request float64 // the last packet, ms after the request (less than 0 is before it)
	answer  float64 // ms after the answer
	still   bool    // the speaker was still sending when the last packet came
	wentOn  bool    // and sent more after it
	speech  float64 // the last packet that was as large as those of the speech, ms after the request
	small   int     // packets after that one: what LiveKit sends when it ends a stream
}

// goesOn is whether packets come from one moment to another without a long pause.
func goesOn(packets []time.Time, from, to time.Time) bool {
	last := from
	for _, at := range packets {
		if at.Before(from) {
			continue
		}
		if at.Sub(last) > longestPause {
			return false
		}
		if last = at; !at.Before(to) {
			return true
		}
	}
	return to.Sub(last) <= longestPause
}

// flowing is whether packets came until a moment, and how many just before it.
func flowing(packets []time.Time, until time.Time) bool {
	n, last := 0, time.Time{}
	for _, at := range packets {
		if at.Before(until) && !at.Before(until.Add(-soundBefore)) {
			n, last = n+1, at
		}
	}
	return n >= minBefore && until.Sub(last) <= lastBefore
}

func judgeCut(row cutRow, t cutTrial) cut {
	var c cut
	need := func(ok bool, why string) {
		// Of a trial that failed that is the reason, and not what it is lacking.
		if !ok && t.err == nil {
			c.why = append(c.why, why)
		}
	}
	if t.err != nil {
		c.why = []string{"not measured: " + t.err.Error()}
		if t.asked.IsZero() {
			return c
		}
	}
	end := t.asked.Add(controlOn)
	need(flowing(t.speaker, t.asked), "the speaker was not sending just before the request")
	need(flowing(moments(t.target), t.asked), "the target was not being sent to just before the request")
	need(!t.until.Before(end), "the speaker was to stop too soon")
	need(goesOn(t.control, t.asked, end), "the control did not go on being sent to")
	need(t.recognised, "the control did not recognise what was said after the request")
	if row.leaves {
		// Nothing but the target's leaving ends the sound here.
		need(goesOn(t.speaker, t.asked, end), "the speaker did not go on sending")
	}
	if len(t.target) == 0 {
		return c
	}
	last := t.target[len(t.target)-1].at
	c.speech, c.small = lastSpeech(t)
	c.request, c.answer = msBetween(t.asked, last), math.NaN()
	if !t.answered.IsZero() {
		c.answer = msBetween(t.answered, last)
	}
	for _, at := range t.speaker {
		c.still = c.still || !at.Before(last.Add(-stillSending))
		c.wentOn = c.wentOn || at.After(last)
	}
	// Late is late, whatever the controls did and whatever failed after it.
	limit := row.limit
	if row.worst > 0 {
		limit = row.worst
	}
	c.counts = len(c.why) == 0 || c.request > ms(limit)
	return c
}

// lastSpeech is when the last packet with sound in it came, in ms after the
// request, and how many came after it. The sound is encrypted but its length is
// not: a packet with less than half of what the middle one had while somebody
// spoke is silence. The verdict takes no notice of this and counts every packet.
func lastSpeech(t cutTrial) (after float64, small int) {
	var sizes []float64
	for _, p := range t.target {
		if p.at.Before(t.asked) && !p.at.Before(t.asked.Add(-soundBefore)) {
			sizes = append(sizes, float64(p.size))
		}
	}
	if len(sizes) == 0 {
		return 0, 0
	}
	slices.Sort(sizes)
	middle := quantile(sizes, 50)
	for _, p := range slices.Backward(t.target) {
		if float64(p.size) >= middle/2 {
			return msBetween(t.asked, p.at), small
		}
		small++
	}
	return 0, small
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// cutResult is what a row showed.
type cutResult struct {
	asked, counted, void, unmade int
	stayed                       int // trials in which a client never said that the room was over
	request, answer, client      []float64
	speech, small                []float64
	within, within2, over        int // of request: in time; of answer: in time; of request: over the worst
	still, wentOn                int
	unclaimed                    int // packets that went to no connection that a client told of
	why                          []string
}

func judgeCuts(row cutRow, asked int, trials []cutTrial) cutResult {
	res := cutResult{asked: asked, unmade: asked - len(trials)}
	for _, t := range trials {
		c := judgeCut(row, t)
		res.why = append(res.why, c.why...)
		stayed := errors.Is(t.err, errStayed)
		if stayed {
			res.stayed++
		}
		switch {
		case c.counts:
			res.counted++
		case stayed:
			// When the last packet came says nothing of somebody who is still in.
			continue
		case t.err != nil:
			res.unmade++
			continue
		default:
			res.void++
			continue
		}
		res.request, res.answer = append(res.request, c.request), append(res.answer, c.answer)
		res.speech, res.small = append(res.speech, c.speech), append(res.small, float64(c.small))
		if !t.clientOver.IsZero() {
			res.client = append(res.client, msBetween(t.asked, t.clientOver))
		}
		for count, is := range map[*int]bool{
			&res.within: c.request <= ms(row.limit), &res.within2: c.answer <= ms(row.limit),
			&res.over: row.worst > 0 && c.request > ms(row.worst), &res.still: c.still, &res.wentOn: c.wentOn,
		} {
			if is {
				*count++
			}
		}
	}
	return res
}

// verdict is the row's. What is over a limit misses the target, whatever else
// is not known. To meet it, every trial that was asked for has to count.
func (res cutResult) verdict(row cutRow) string {
	late := res.counted - res.within
	switch {
	case res.over > 0:
		return fmt.Sprintf("TARGET MISSED: %d of %d over %.0f ms", res.over, res.asked, ms(row.worst))
	case late*100 > res.asked*5:
		return fmt.Sprintf("TARGET MISSED: %d of %d over %.0f ms", late, res.asked, ms(row.limit))
	case res.stayed > 0:
		return fmt.Sprintf("NOT MET: in %d of %d trials a client was still in after %s, by what it says", res.stayed, res.asked, settleWait)
	case res.counted == 0:
		return "NOT MEASURED"
	case res.counted < res.asked:
		return "NOT SHOWN: not every trial counts"
	case res.unclaimed != 0:
		return "NOT SHOWN: not every packet can be put to a connection"
	}
	return "target met"
}

// failure is why the run must fail after this row, "" if it must not: crossed if
// somebody stayed in a deleted room, or was sent a packet so late that it cannot be
// the end of the sound; broken if the row could not be made.
func (res cutResult) failure(row cutRow, err error) (crossed, broken string) {
	if row.late == 0 && !row.leaves {
		var what []string
		if res.over > 0 {
			what = append(what, "A PACKET CAME MORE THAN "+deleteWorst.String()+" AFTER ITS ROOM WAS DELETED")
		}
		if res.stayed > 0 {
			what = append(what, "SOMEBODY STAYED IN A DELETED ROOM")
		}
		if len(what) > 0 {
			crossed = fmt.Sprintf("%s: %s: %s", strings.Join(what, ", AND "), row.what, res.cell(row))
			if errors.Is(err, errInterrupted) {
				crossed += "; a signal cut this row off"
			}
		}
	}
	ok, verdict := res.found()
	switch {
	case err != nil:
		broken = err.Error()
	case row.late > 0 && !ok:
		broken = verdict
	case res.counted == 0:
		broken = "NOT MEASURED"
	}
	if broken != "" {
		broken = row.what + ": " + broken
	}
	return crossed, broken
}

// untilItFails calls once up to this many times, and clear after each failure. It
// gives up after failuresInARow of them, and at once after a signal. That is
// an error: a row that was not made to its end must not pass for one that was.
func untilItFails(asked int, once func() error, clear func() error) error {
	for n, failed := 0, 0; n < asked; n++ {
		err := once()
		if err == nil {
			failed = 0
			continue
		}
		if errors.Is(err, errInterrupted) || stopCtx.Err() != nil {
			return errInterrupted
		}
		if failed++; failed == failuresInARow {
			return fmt.Errorf("gave up after %d failures in a row, the last: %w", failed, err)
		}
		if err := clear(); err != nil {
			return err
		}
	}
	return nil
}

// found is whether a row on purpose found every late cutoff.
func (res cutResult) found() (bool, string) {
	if res.over == res.asked && res.asked > 0 {
		return true, "found in every trial"
	}
	return false, fmt.Sprintf("NOT FOUND as it should be, so the other rows prove nothing: late in %d of %d", res.over, res.asked)
}

func (res cutResult) cell(row cutRow) string {
	text := fmt.Sprintf("within %.0f ms of the request %d of %d", ms(row.limit), res.within, res.asked)
	if row.worst > 0 {
		text += fmt.Sprintf("; over %.0f ms %d", ms(row.worst), res.over)
	}
	if res.stayed > 0 {
		text += fmt.Sprintf("; still in %d", res.stayed)
	}
	return text + fmt.Sprintf("; void %d; not measured %d; %s", res.void, res.unmade, quantiles(res.request))
}

// ------------------------------------------------------------- measurement

func (r *run) measureCutoff() error {
	r.say("")
	r.say("== 11: how soon does the last packet come to somebody who is cut off? (issue #3402) ==")
	r.say("%d trials for each row. Somebody speaks for %s; about a second after the beginning the target leaves or the room is deleted.", r.trials, cutSlots*slotTime)
	r.say("The last packet is the relay's: what LiveKit still sent to the target for that room, on any stream and on every connection that its client had from joining it until it joined the next one.")
	r.say("Packets are looked for until the end of the row, for the last trial at least %s after the request.", watchFor+reportWait)
	r.say("A trial counts only if the speaker was sending and the target was being sent to until the request, and a control went on hearing the same words for %s after it.", controlOn)
	r.say("Not covered: a network between LiveKit and the client, TCP, TURN, browsers, phones, more than three people in a room.")
	var table, failed []string
	// Of every row: a packet for a client of one may still come in the next.
	names := connectionNames{}
	for _, row := range cutRows() {
		asked := r.trials
		if row.late > 0 {
			asked = min(asked, cutsOnPurpose)
		}
		r.say("")
		r.say("-- %s --", row.what)
		before := r.srv.relay.unclaimed(names)
		trials, err := r.cutOnce(row, asked, names)
		res := judgeCuts(row, asked, trials)
		res.unclaimed = r.srv.relay.unclaimed(names) - before
		r.note("cutoff", map[string]any{"row": row.what, "packets_of_no_connection": res.unclaimed})
		crossed, broken := res.failure(row, err)
		if crossed != "" {
			r.crossed = append(r.crossed, crossed)
		}
		if errors.Is(err, errInterrupted) {
			r.say("INTERRUPTED: this row was cut off by a signal after %d of %d trials", len(trials), asked)
			for _, line := range table {
				r.say("%s", line)
			}
			return err
		}
		if err != nil {
			r.say("  COULD NOT GO ON: %s", err)
		}
		if broken != "" {
			failed = append(failed, broken)
		}
		verdict := res.verdict(row)
		if row.late > 0 {
			_, verdict = res.found()
		}
		r.sayCuts(row, res)
		r.say("  %s", verdict)
		table = append(table, fmt.Sprintf("%s\n    %s; %s", row.what, res.cell(row), verdict))
	}
	r.say("")
	r.say("targets, from the request: leaving 95%% within %s; deleting 95%% within %s and none over %s", leaveLimit, deleteLimit, deleteWorst)
	for _, line := range table {
		r.say("%s", line)
	}
	if err := r.srv.relay.err(); err != nil {
		failed = append(failed, err.Error())
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func (r *run) sayCuts(row cutRow, res cutResult) {
	r.say("  trials that count: %d of %d; void %d; not measured %d", res.counted, res.asked, res.void, res.unmade)
	if len(res.why) > 0 {
		r.say("  why not: %s", tally(res.why))
	}
	answer := "LiveKit's answer"
	if row.leaves {
		answer = "the client's word that it had left"
	}
	r.say("  last packet after the request: %s; first %s; in time %d of %d", quantiles(res.request), least(res.request), res.within, res.asked)
	r.say("  last packet after %s: %s; first %s; in time %d of %d", answer, quantiles(res.answer), least(res.answer), res.within2, res.asked)
	r.say("  of these, the last one with sound in it, by its length, after the request: %s; smaller ones after that: %s", quantiles(res.speech), spread(res.small, ""))
	r.say("  the room was over for the target's client after: %s", quantiles(res.client))
	r.say("  the speaker was still sending to the room when the target's last packet came: %d of %d; and went on after it: %d", res.still, res.counted, res.wentOn)
	r.say("  trials in which a client did not say within %s that the room was over: %d", settleWait, res.stayed)
	r.say("  packets in this row that no connection accounts for: %d", res.unclaimed)
}

func least(values []float64) string {
	values = slices.DeleteFunc(slices.Clone(values), math.IsNaN)
	if len(values) == 0 {
		return "-"
	}
	return short(slices.Min(values)) + " ms"
}

// note adds what the connections were called that a client told of.
func (names connectionNames) note(events []event) {
	for _, e := range events {
		if e.Ev == "connection" {
			for _, name := range iceNamesIn(e) {
				names[name] = true
			}
		}
	}
}

// connectionNames is what the connections of clients were called, also of those
// that have ended.
type connectionNames map[string]bool

// The clients and rooms of this measurement.
const (
	cutSpeaker, cutControl, cutTarget = 0, 1, 2
	cutRoom, otherRoom                = 0, 1
)

// cutOnce makes the trials of a row. It adds to called the names of every
// connection that its clients had.
func (r *run) cutOnce(row cutRow, asked int, called connectionNames) ([]cutTrial, error) {
	stays := otherRoom
	if row.leaves {
		stays = cutRoom
	}
	s, err := r.newStage(2, []person{{who: "s", in: []int{stays}}, {who: "c", in: []int{stays}}, {who: "t"}})
	// Every client that this row had, looked at once they have ended.
	clients := slices.Clone(s.probes)
	defer func() {
		s.end()
		for _, p := range clients {
			called.note(p.since(0))
		}
	}()
	if err != nil {
		return nil, err
	}
	target := place{cutTarget, cutRoom}
	for range row.held {
		if err := s.join(target); err != nil {
			return nil, err
		}
		if _, _, err := s.cut(target); err != nil {
			return nil, err
		}
	}
	if row.held > 0 {
		r.say("  held before the first trial: %d rooms", row.held)
	}

	var trials []cutTrial
	var names [][3][]string // of the connections of the target, the speaker and the control
	var from []span         // what the target's client said in each trial, and until the next
	var said []name
	err = untilItFails(asked, func() error {
		if len(trials) > 0 && row.fresh {
			p, err := r.codedProbe("t")
			if err != nil {
				return err
			}
			go s.probes[cutTarget].quit()
			s.probes[cutTarget] = p
			clients = append(clients, p)
		}
		p := s.probes[cutTarget]
		from = append(from, span{p, p.mark()})
		t, called, spoken, err := s.cutTrial(row, target, place{cutControl, stays})
		t.err = err
		trials, names, said = append(trials, t), append(names, called), append(said, spoken)
		if err != nil {
			r.say("  trial %d: %s", len(trials), err)
		}
		return err
	}, func() error { return s.clear(cutRoom, row.leaves) })
	// The probe reports what it recognised some time after the end. What the relay
	// has is looked at whatever happened: a late packet stays one.
	if perr := pause(reportWait); err == nil {
		err = perr
	}
	heard := caughtIn(cutControl, s.probes[cutControl].since(0))
	for i := range trials {
		t := &trials[i]
		t.target, _, _ = r.srv.relay.sent(connectionsIn(cutRoom, from[i].until(from[i+1:])))
		t.speaker = r.srv.relay.spoke(names[i][1])
		heardIt, _, _ := r.srv.relay.sent(names[i][2])
		t.control = moments(heardIt)
		t.recognised = slices.ContainsFunc(heard, func(c caught) bool {
			// Its last slot came after what a cutoff at the limit would have let through.
			return name{c.code, c.number} == said[i] && c.lastAt.After(t.asked.Add(controlOn-slotTime))
		})
		r.noteCut(row, i, *t)
	}
	return trials, err
}

// span is what a client said from a moment on.
type span struct {
	p    *probe
	from int
}

// until is the events of this span up to the next one of the same client, or up to
// now.
func (s span) until(later []span) []event {
	events := s.p.since(s.from)
	for _, next := range later {
		if next.p == s.p {
			return events[:next.from-s.from]
		}
	}
	return events
}

// connectionsIn is what a client called its connections to a room: a new one each
// time that it had to connect again.
func connectionsIn(room int, events []event) []string {
	var names []string
	for _, e := range events {
		if inRoom(room, "connection")(e) {
			names = append(names, iceNamesIn(e)...)
		}
	}
	return names
}

// noteCut keeps what one trial showed.
func (r *run) noteCut(row cutRow, i int, t cutTrial) {
	c := judgeCut(row, t)
	if t.asked.IsZero() {
		r.note("cutoff", map[string]any{"row": row.what, "trial": i + 1, "counts": false, "why_not": c.why})
		return
	}
	end := t.asked.Add(controlOn)
	r.note("cutoff", map[string]any{
		"row": row.what, "trial": i + 1, "counts": c.counts, "why_not": c.why,
		"answered_ms": between(t.asked, t.answered), "last_packet_ms": c.request, "last_packet_after_answer_ms": orNull(c.answer),
		"last_speech_ms": c.speech, "silent_packets_after_it": c.small, "client_over_ms": between(t.asked, t.clientOver),
		"speaker_sending_until_request": flowing(t.speaker, t.asked), "speaker_still_sending_at_last_packet": c.still, "speaker_sent_after_it": c.wentOn,
		"target_sent_to_until_request": flowing(moments(t.target), t.asked),
		"control_went_on":              goesOn(t.control, t.asked, end), "control_recognised_it": t.recognised,
		"control_packets_after_request": len(slices.DeleteFunc(slices.Clone(t.control), func(at time.Time) bool { return at.Before(t.asked) || at.After(end) })),
	})
}

// between is the milliseconds from one moment to another for the raw data, null if
// one of the two never came.
func between(from, to time.Time) any {
	if from.IsZero() || to.IsZero() {
		return nil
	}
	return msBetween(from, to)
}

// orNull is a number for the raw data, null if there is none.
func orNull(v float64) any {
	if math.IsNaN(v) {
		return nil
	}
	return v
}

func moments(packets []packet) []time.Time {
	all := make([]time.Time, len(packets))
	for i, p := range packets {
		all[i] = p.at
	}
	return all
}

// cutTrial makes one trial. It also returns by which names the relay knows the
// connections of the target, the speaker and the control, and what was said.
func (s *stage) cutTrial(row cutRow, target, control place) (t cutTrial, called [3][]string, said name, err error) {
	speaker := place{cutSpeaker, cutRoom}
	if !row.leaves {
		if err = s.join(speaker); err != nil {
			return
		}
	}
	from := s.probes[target.client].mark()
	if err = s.join(target); err != nil {
		return
	}
	who := s.people[cutSpeaker].who
	if _, err = s.probes[target.client].next(from, settleWait, "track of the speaker", func(e event) bool {
		return inRoom(target.room, "track_subscribed")(e) && e.str("who") == who
	}); err != nil {
		return
	}
	for i, at := range []place{target, speaker, control} {
		if called[i] = s.iceNames(at); len(called[i]) == 0 {
			err = fmt.Errorf("%s does not say what its connection is called", s.probes[at.client].name)
			return
		}
	}

	// The same words in both rooms, under one name for each: a name is said once.
	said = s.nextName(cutSpeaker)
	began := s.probes[cutSpeaker].mark()
	rooms := []int{control.room}
	if control.room != cutRoom {
		rooms = append(rooms, cutRoom)
		s.r.nextNumber[said.code] = (s.r.nextNumber[said.code] + 1) % codeUtterances
	}
	for i, room := range rooms {
		if err = s.say(speech{place: place{cutSpeaker, room}, slots: cutSlots}, name{said.code, (said.number + i) % codeUtterances}); err != nil {
			return
		}
	}
	speech, err := s.probes[cutSpeaker].next(began, 5*time.Second, "beginning of the speech", inRoom(control.room, "saying"))
	if err != nil {
		return
	}
	t.until = speech.clock("first").Add(cutSlots * slotTime)
	wait := cutAfter + rand.N(cutSpread)
	if err = pause(wait - holdBefore); err != nil {
		return
	}
	if row.late > 0 {
		s.r.srv.relay.delay(called[0], row.late)
	}
	if err = pause(holdBefore); err != nil {
		return
	}
	if row.leaves {
		t.asked, t.answered, err = s.leave(target)
		t.clientOver = t.answered
		if errors.Is(err, errNotInTime) {
			err = fmt.Errorf("%w: %w", errStayed, err)
		}
	} else {
		t.asked, t.answered, err = s.cut(target, speaker)
		if err == nil {
			t.clientOver = s.lastOver(target)
		}
	}
	if err != nil {
		return
	}
	if err = pause(time.Until(t.asked.Add(watchFor))); err != nil {
		return
	}
	// Until the speech and the pause after it are over where it goes on.
	if _, err = s.probes[cutSpeaker].next(began, 10*time.Second, "end of the speech", inRoom(control.room, "said")); err != nil {
		return
	}
	return t, called, said, pause(betweenUtterances)
}

// leave has a client leave a room by its own choice. It returns when it was told
// to, zero if it could not be, and when it said that the room was over.
func (s *stage) leave(at place) (asked, over time.Time, err error) {
	p := s.probes[at.client]
	from := p.mark()
	asked = time.Now()
	if err := p.send(fmt.Sprintf("leave %d", at.room)); err != nil {
		return time.Time{}, over, err
	}
	e, err := p.next(from, settleWait, "end of the room", inRoom(at.room, "room_over"))
	return asked, e.At, err
}

// cut deletes a room and waits until it is over for these clients, who are all
// that are in it: errStayed if one of them does not say so. It returns when LiveKit
// was asked to and when it answered, zero if the room was not deleted.
func (s *stage) cut(all ...place) (asked, answered time.Time, err error) {
	room := all[0].room
	marks := make([]int, len(all))
	for i, at := range all {
		marks[i] = s.probes[at.client].mark()
	}
	if asked, answered, err = s.r.delete(s.names[room]); err != nil {
		return time.Time{}, time.Time{}, err
	}
	s.names[room] = ""
	for i, at := range all {
		// Whoever stays in is seen, also after something was wrong with another one.
		if oerr := s.probes[at.client].untilOver(marks[i], settleWait, inRoom(room, "room_over")); oerr != nil {
			err = errors.Join(err, oerr)
		}
	}
	return asked, answered, err
}

// lastOver is when a client last said that it had lost a room.
func (s *stage) lastOver(at place) time.Time {
	var when time.Time
	for _, e := range s.probes[at.client].since(0) {
		if inRoom(at.room, "disconnected")(e) {
			when = e.At
		}
	}
	return when
}

// clear makes the room ready for the next trial after one that failed, unless
// others stay in it.
func (s *stage) clear(room int, others bool) error {
	for client, p := range s.probes {
		if others && client != cutTarget {
			continue
		}
		_ = p.send(fmt.Sprintf("leave %d", room))
	}
	if !others && s.names[room] != "" {
		s.r.deleteRoom(s.names[room])
		s.names[room] = ""
	}
	return pause(5 * time.Second)
}
