package main

import (
	"fmt"
	"math"
	"time"
)

// Whether the coded signal survives a real LiveKit, its codec and lost
// packets, and what it costs: every other measurement with it rests on this.

const (
	markerSlots = 20 // an utterance of two seconds
	// What has to arrive on the clean line.
	slotTarget, utteranceTarget = 0.99, 0.95
	lineLoss                    = 0.03
	copyMS, copyWithin          = 50, 5.0
	signalCostSeconds           = 1200
)

// arrival is what became of the utterances of one arm.
type arrival struct {
	asked            int // utterances that were to be sent
	sent             []spoken
	recognised       int
	slots, slotsSent int
	twice            int // utterances that came twice although one copy was sent
	misread          int // reports of something nobody sent then
	delays           []float64
	copies           []float64 // ms between two copies, NaN where no second one was found
}

// arrived matches what was caught with what was sent. An utterance that no
// report names has lost all its slots.
func arrived(asked int, sent []spoken, all []caught) arrival {
	a := arrival{asked: asked, sent: sent}
	found := map[name]caught{}
	for _, c := range all {
		s, ok := source(c, sent)
		if !ok || s.room != c.room || s.who != c.who {
			a.misread++
			continue
		}
		// A second report of the same utterance adds nothing.
		if _, again := found[name{c.code, c.number}]; !again {
			found[name{c.code, c.number}] = c
		}
	}
	for _, s := range sent {
		a.slotsSent += s.slots
		copied := math.NaN()
		if c, ok := found[name{s.code, s.number}]; ok {
			a.recognised++
			a.slots += c.slots()
			a.delays = append(a.delays, s.delay(c))
			copied = c.copyMS
		}
		a.copies = append(a.copies, copied)
		if !math.IsNaN(copied) {
			a.twice++
		}
	}
	return a
}

// clean is the verdict on the clean line: whether enough arrived of what was
// to be sent. Without everything having been sent there is none.
func (a arrival) clean() string {
	if len(a.sent) < a.asked || a.asked == 0 {
		return fmt.Sprintf("NOT MEASURED: %d of %d utterances were sent", len(a.sent), a.asked)
	}
	if float64(a.slots) >= slotTarget*float64(a.slotsSent) && float64(a.recognised) >= utteranceTarget*float64(len(a.sent)) {
		return "target met"
	}
	return "TARGET MISSED"
}

// copied is the verdict on the delay between two copies: whether it was
// measured, and rightly, for every utterance that was to be sent.
func (a arrival) copied() (right int, verdict string) {
	for _, ms := range a.copies {
		if math.Abs(ms-copyMS) <= copyWithin {
			right++
		}
	}
	switch {
	case len(a.sent) < a.asked || a.asked == 0:
		return right, fmt.Sprintf("NOT MEASURED: %d of %d utterances were sent", len(a.sent), a.asked)
	case right == a.asked:
		return right, "target met"
	}
	return right, "TARGET MISSED"
}

func share(n, of int) string {
	if of == 0 {
		return fmt.Sprintf("%d of %d", n, of)
	}
	return fmt.Sprintf("%d of %d (%.2f%%)", n, of, 100*float64(n)/float64(of))
}

func (r *run) measureMarker() error {
	r.say("")
	r.say("== 8: the coded signal through LiveKit (issue #3400) ==")
	r.say("two clients, each one process, both publishing in one room. An utterance has %d slots of %s. All media goes through the relay.", markerSlots, slotTime)
	if err := r.signalCost(); err != nil {
		return err
	}
	for _, arm := range []struct {
		what string
		loss float64
	}{
		{"clean line", 0},
		{fmt.Sprintf("%.0f%% of the datagrams from LiveKit to the clients are lost (relay, fixed seed)", 100*lineLoss), lineLoss},
	} {
		if err := r.markerArm(arm.what, arm.loss); err != nil {
			return fmt.Errorf("%s: %w", arm.what, err)
		}
	}
	if err := r.markerCopies(); err != nil {
		return fmt.Errorf("two copies in one track: %w", err)
	}
	if err := r.markerLate(); err != nil {
		return fmt.Errorf("two rooms: %w", err)
	}
	return r.srv.relay.err()
}

// signalCost is what the coded signal takes by itself, without any room.
func (r *run) signalCost() error {
	p, err := r.launch("signal-cost", r.roomBin, []string{fmt.Sprintf("--signal-cost=%d", signalCostSeconds)})
	if err != nil {
		return err
	}
	e, err := p.wait(0, 2*time.Minute, "signal_cost")
	if err != nil {
		return err
	}
	of := func(ticks string) string {
		return fmt.Sprintf("%.3f%%", 100*e.num(ticks)/r.clkTck/e.num("audio_s"))
	}
	r.say("CPU of the signal by itself, of one core, on %s s of audio in one thread, 2 s of speech in every 2.5 s:", short(e.num("audio_s")))
	r.say("  making it: %s; analysing one track that carries it: %s; analysing one silent track: %s", of("make_ticks"), of("hear_ticks"), of("hear_silence_ticks"))
	return nil
}

// markerArm lets both clients speak at the same time, over and over.
func (r *run) markerArm(what string, loss float64) error {
	r.say("")
	r.say("-- %s --", what)
	s, err := r.newStage(1, []person{{who: "a", in: []int{0}}, {who: "b", in: []int{0}}})
	defer s.end()
	if err != nil {
		return err
	}
	r.srv.relay.lose(loss)
	defer r.srv.relay.lose(0)
	before, err := s.reports()
	if err != nil {
		return err
	}
	both := []speech{{place: place{0, 0}, slots: markerSlots}, {place: place{1, 0}, slots: markerSlots}}
	for range r.trials {
		if err := s.sayAll(both); err != nil {
			return err
		}
	}
	after, err := s.reports()
	if err != nil {
		return err
	}
	if err := pause(reportWait); err != nil {
		return err
	}
	r.srv.relay.lose(0)
	s.end()
	ev := s.evidence(r.srv.relay.sent)
	a := arrived(2*r.trials, ev.spoken, ev.caught)
	r.sayArrival(a, ev)
	for client, p := range s.people {
		got, had := receivedFrom(after[client].rtp[0], s.people[1-client].who), receivedFrom(before[client].rtp[0], s.people[1-client].who)
		r.say("  %s: CPU %s%% of one core, with making and analysing the signal and with reading the statistics every 50 ms; WebRTC: %s packets lost for good, %s%% of samples made up",
			p.who, short(r.cpuPercent(before[client].stats, after[client].stats)), short(got.lost-had.lost), short(got.madeUp(had)))
	}
	if loss == 0 {
		r.say("  target (at least %.0f%% of slots and %.0f%% of utterances): %s", 100*slotTarget, 100*utteranceTarget, a.clean())
	} else {
		r.say("  no target")
	}
	return nil
}

func (r *run) sayArrival(a arrival, ev evidence) {
	worst, notSent := 0.0, 0.0
	for _, s := range a.sent {
		worst, notSent = math.Max(worst, s.wait), notSent+s.notSent
	}
	packets, dropped := ev.packets()
	rate, measured := ev.saidRate()
	r.say("  %s; %s", rate, measured)
	r.say("  sent %d of %d utterances; the senders' longest pause between two frames of 10 ms: %s ms; frames not sent: %s", len(a.sent), a.asked, short(worst), short(notSent))
	r.say("  utterances recognised: %s; slots that arrived: %s", share(a.recognised, len(a.sent)), share(a.slots, a.slotsSent))
	r.say("  reports of something nobody sent at that time (reading errors): %d", a.misread)
	r.say("  handed to the SDK -> out of the jitter buffer, on this machine: %s", quantiles(a.delays, "ms"))
	r.say("  RTP packets from LiveKit to the clients: %d arrived, %d lost by the relay", packets, dropped)
	webrtc, relay, first, last := ev.compared()
	r.say("  the same by WebRTC's statistics, read every 50 ms until the client leaves: %d of %d; its first packet of a track is later than the relay's by %s", webrtc, relay, spread(first, "ms"))
	r.say("  and its last one by %s (LiveKit sends a few more while the client leaves)", spread(last, "ms"))
}

// markerCopies puts a second copy into a track on purpose. A miss need not be
// LiveKit's: when the jitter buffer leaves out or repeats 10 ms near the middle
// of an utterance, the marker's duplicate_ms can be short by as much, although
// the copies are 50 ms apart on both sides of that place.
func (r *run) markerCopies() error {
	r.say("")
	r.say("-- two copies in one track, the second %d ms later, on the clean line --", copyMS)
	s, err := r.newStage(1, []person{{who: "a", in: []int{0}}, {who: "b", in: []int{0}}})
	defer s.end()
	if err != nil {
		return err
	}
	for range r.trials {
		if err := s.sayAll([]speech{{place: place{0, 0}, slots: markerSlots, copyMS: copyMS}}); err != nil {
			return err
		}
	}
	if _, err := s.reports(); err != nil {
		return err
	}
	if err := pause(reportWait); err != nil {
		return err
	}
	s.end()
	ev := s.evidence(r.srv.relay.sent)
	a := arrived(r.trials, ev.spoken, ev.caught)
	r.sayArrival(a, ev)
	right, verdict := a.copied()
	r.say("  the delay between the copies, as measured: %s", spread(a.copies, "ms"))
	r.say("  measured as %d +/- %.0f ms: %s; target (all of them): %s", copyMS, copyWithin, share(right, a.asked), verdict)
	return nil
}

// markerLate says the same length at the same moment in two rooms, to one
// listener in both, and holds up one of the listener's two connections. It
// shows how well the times of two tracks can be compared: each has a jitter
// buffer of its own, and a time is that of a frame of 10 ms.
func (r *run) markerLate() error {
	r.say("")
	r.say("-- the same moment in two rooms, one listener; then the relay holds up its second connection by %d ms --", copyMS)
	s, err := r.newStage(2, []person{{who: "a", in: []int{0, 1}}, {who: "b", in: []int{0, 1}}})
	defer s.end()
	if err != nil {
		return err
	}
	apart := map[bool]*[]name{false: {}, true: {}}
	trials := max(1, r.trials/3)
	for _, late := range []bool{false, true} {
		if late {
			names := s.iceNames(place{1, 1})
			if len(names) == 0 {
				return fmt.Errorf("%s did not say what its connection is called", s.probes[1].name)
			}
			r.srv.relay.delay(names, copyMS*time.Millisecond)
			// The jitter buffer has to get used to it.
			if err := pause(2 * time.Second); err != nil {
				return err
			}
		}
		for range trials {
			names, err := s.sayNamed([]speech{{place: place{0, 0}, slots: markerSlots}, {place: place{0, 1}, slots: markerSlots}})
			if err != nil {
				return err
			}
			*apart[late] = append(*apart[late], names...)
		}
	}
	if _, err := s.reports(); err != nil {
		return err
	}
	if err := pause(reportWait); err != nil {
		return err
	}
	s.end()
	ev := s.evidence(r.srv.relay.sent)
	rate, measured := ev.saidRate()
	r.say("  %s; %s", rate, measured)
	for _, late := range []bool{false, true} {
		what := "not held up"
		if late {
			what = "held up"
		}
		r.say("  %s: the second track's delay less the first's: %s, of %d pairs", what, spread(apartBy(*apart[late], ev), "ms"), trials)
	}
	r.say("  no target")
	return nil
}

// apartBy is, for each two names, how much later the second utterance was
// heard than the first, each counted from when it was sent.
func apartBy(pairs []name, ev evidence) []float64 {
	delays := map[name]float64{}
	for _, c := range ev.caught {
		if s, ok := source(c, ev.spoken); ok && s.room == c.room {
			delays[name{s.code, s.number}] = s.delay(c)
		}
	}
	var apart []float64
	for i := 0; i+1 < len(pairs); i += 2 {
		first, ok := delays[pairs[i]]
		second, too := delays[pairs[i+1]]
		if ok && too {
			apart = append(apart, second-first)
		}
	}
	return apart
}
