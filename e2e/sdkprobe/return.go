package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// Whether somebody who was cut off can come back with what they still have
// (issue #3402).
//
// A probe plays the person: it keeps every token it was given and every one that
// LiveKit sent it while it was connected, and goes on trying after it was told to
// go. It joins with each of them through the SDK, and it asks, without the SDK, to
// resume the connection it had.
//
// That a token is refused proves something only if it would work otherwise. So
// each one was accepted for its room just before the room was deleted, and in
// every round the same client gets into a room that exists, and is sent its
// sound. The tokens live longer than the attempts, unlike conchd's (15 s), and so
// do LiveKit's own, which keep the end of the first if that is more than 10 minutes
// away. What a token out of time gets is asked apart.
//
// The first attempt comes a second or two after each deletion, because the control
// goes before it, and nobody is joining while the room is deleted. What happens then
// is race's question, and there the answer is another one.

const (
	// keptRooms is how many rooms the person holds, one after another.
	keptRooms = 25
	// secondRefresh is how long LiveKit takes to send a client its next token (5
	// minutes), and some more. Only a run of the full length waits for it, in the
	// last room.
	secondRefresh, fullLength = 5*time.Minute + 10*time.Second, 30 * time.Minute
	betweenRounds             = 15 * time.Second
	// goneAfter is how long after LiveKit's answer to a deletion nothing may be sent
	// any more. How soon it stops is what cutoff measures.
	goneAfter = 2 * time.Second
	// expiryLeeway is what LiveKit allows past a token's end (a minute), and some more.
	expiryLeeway = 65 * time.Second
	// soundIn is how long somebody who got in is listened to, and enoughSound how
	// many packets show that they are sent something.
	soundIn, enoughSound = time.Second, 10
	returnsOnPurpose     = 5
)

// ----------------------------------------------------------------- verdict

// means is by what somebody tries to come back.
type means string

const (
	joinFirst       means = "joining with the first token"
	joinRefreshed   means = "joining with a token that LiveKit sent"
	resumeFirst     means = "asking to reconnect with the first token"
	resumeRefreshed means = "asking to reconnect with a token that LiveKit sent"

	firstToken = "first" // as the probe calls it
)

var allMeans = []means{joinFirst, joinRefreshed, resumeFirst, resumeRefreshed}

func meansOf(token string, resume bool) means {
	switch {
	case resume && token == firstToken:
		return resumeFirst
	case resume:
		return resumeRefreshed
	case token == firstToken:
		return joinFirst
	}
	return joinRefreshed
}

// attempt is one try to come back.
type attempt struct {
	means
	verdict verdictOn
	proven  bool          // the same token was accepted for that room before
	control bool          // in the same round the client got into a room that exists
	packets int           // what it was sent after it got in
	after   time.Duration // since the room was deleted
	room    int           // which of the person's rooms it was for
}

// returnResult is what the attempts on deleted rooms showed.
type returnResult struct {
	rooms, wantRooms int
	tried            time.Duration // since the last room was deleted
	wantTried        time.Duration
	attempts         []attempt
	rounds, controls int // the rounds of attempts, and those whose control worked
	packets          int // sent to the person for deleted rooms, later than goneAfter
	unclaimed        int // packets that no connection accounts for
	unseen           int // connections of the person that the relay did not see
}

func (res returnResult) count(m means, is func(attempt) bool) (n, of int) {
	for _, a := range res.attempts {
		if a.means == m {
			of++
			if is(a) {
				n++
			}
		}
	}
	return n, of
}

func refused(a attempt) bool { return a.verdict == roomGone && a.proven && a.control }
func gotIn(a attempt) bool   { return a.verdict == letIn }

// cameBack is whether somebody got into a deleted room, or got a packet of it.
func (res returnResult) cameBack() bool {
	return res.packets > 0 || slices.ContainsFunc(res.attempts, func(a attempt) bool { return gotIn(a) || a.packets > 0 })
}

// verdict is that of the row. Only a refusal because the room is gone, of a token
// that worked before, in a round whose control worked, counts for it.
func (res returnResult) verdict() string {
	if res.cameBack() {
		return "TARGET MISSED: somebody came back"
	}
	good := 0
	for _, m := range allMeans {
		n, of := res.count(m, refused)
		if of == 0 {
			return "NOT MEASURED: nobody tried by " + string(m)
		}
		good += n
	}
	switch {
	case good < len(res.attempts):
		return fmt.Sprintf("NOT SHOWN: %d of %d attempts were not refused because the room is gone, or have no control", len(res.attempts)-good, len(res.attempts))
	case res.rooms < res.wantRooms:
		return fmt.Sprintf("NOT SHOWN: %d of %d rooms", res.rooms, res.wantRooms)
	case res.tried < res.wantTried:
		return fmt.Sprintf("NOT SHOWN: tried for %s of %s", res.tried.Round(time.Second), res.wantTried)
	case res.unclaimed != 0 || res.unseen > 0:
		return "NOT SHOWN: not every packet can be put to a connection"
	}
	return "target met " + res.scope()
}

// scope is what the row says nothing about: the first moments after a deletion, and
// a join that was already under way then (race.go).
func (res returnResult) scope() string {
	first := map[int]time.Duration{}
	for _, a := range res.attempts {
		if at, ok := first[a.room]; !ok || a.after < at {
			first[a.room] = a.after
		}
	}
	if len(first) == 0 {
		return ""
	}
	all := slices.Collect(maps.Values(first))
	return fmt.Sprintf("(the first attempt on each room came %.2f to %.2f s after its deletion, and no join was under way when it was deleted)",
		slices.Min(all).Seconds(), slices.Max(all).Seconds())
}

// foundReturns is whether the row on purpose, in which everybody can come back,
// found that: each one let in, and sound sent to them.
func foundReturns(all []attempt) (bool, string) {
	in := 0
	for _, a := range all {
		if gotIn(a) && a.packets >= enoughSound {
			in++
		}
	}
	if in == len(all) && in >= returnsOnPurpose {
		return true, "found every time: somebody in the deleted room, and packets to them"
	}
	return false, fmt.Sprintf("NOT FOUND as it should be, so the other rows prove nothing: %d of %d were let in and sent sound", in, max(len(all), returnsOnPurpose))
}

// ------------------------------------------------------------- measurement

// kept is one room that the person held, and what they have of it.
type kept struct {
	place
	number   int // which of the person's rooms it is
	session  int
	tokens   []string // as the probe calls them
	proven   map[string]bool
	answered time.Time // when LiveKit had deleted it
}

// The clients of this measurement, and the room that goes on existing.
const (
	returner, returnSpeaker = 0, 1
	returnSlots             = 6 // of the seven that a probe has, for the rooms that are lost
	livingRoom              = 6
)

func (r *run) measureReturn() error {
	r.say("")
	r.say("== 12: can somebody who was cut off come back? (issue #3402) ==")
	r.say("One client keeps all its tokens and goes on trying: %s.", strings.Join([]string{string(joinFirst), string(joinRefreshed), string(resumeFirst), string(resumeRefreshed)}, "; "))
	r.say("Its tokens live for %s, longer than the attempts. conchd's live %s, and LiveKit's then 10 minutes from the last one it sent.", r.longLife(), tokenLifetime)
	r.say("Not covered: a LiveKit that restarts in between or runs on several nodes, and browsers and phones.")
	var table, failed []string
	add := func(what, line string, err error) {
		if err != nil {
			r.say("  COULD NOT GO ON: %s", err)
			failed = append(failed, what+": "+err.Error())
			line += "; COULD NOT GO ON"
		}
		table = append(table, what+"\n    "+line)
	}
	parts := []struct {
		what string
		set  settings
		fn   func() (string, error)
	}{
		{"after a removal, the room goes on (no target)", production, r.returnToRoom},
		{fmt.Sprintf("after a deletion, %d rooms held one after another", keptRooms), production, r.returnToDeleted},
		{"on purpose: after a deletion, with automatic creation on (this row must find that they come back)", settings{relayed: true, ownTimes: true, autoCreate: true}, r.returnOnPurpose},
	}
	for _, part := range parts {
		if err := r.serve(part.set); err != nil {
			return err
		}
		r.say("")
		r.say("-- %s; %s --", part.what, part.set.onOff())
		line, err := part.fn()
		r.stopProbes()
		if errors.Is(err, errInterrupted) {
			r.say("INTERRUPTED: this part was cut off by a signal: %s", line)
			return err
		}
		if rerr := r.srv.relay.err(); err == nil {
			err = rerr
		}
		add(part.what, line, err)
	}
	r.say("")
	r.say("target after a deletion with creation off: every attempt refused, and 0 packets")
	for _, line := range table {
		r.say("%s", line)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func (r *run) longLife() time.Duration { return r.returnFor + time.Hour }

// hold takes somebody into a room and waits until LiveKit has sent them a token.
func (s *stage) hold(at place) (*kept, error) {
	from := s.probes[at.client].mark()
	session, err := s.joinFor(at, s.r.longLife())
	if err != nil {
		return nil, err
	}
	k := &kept{place: at, session: session, proven: map[string]bool{}}
	_, err = s.probes[at.client].next(from, settleWait, "token from LiveKit", k.is("token_refreshed"))
	return k, err
}

// is whether an event is of this join of the room.
func (k *kept) is(names ...string) func(event) bool {
	return func(e event) bool { return inRoom(k.room, names...)(e) && int(e.num("session")) == k.session }
}

// prove looks what tokens somebody has, and has LiveKit say of each that it
// would let them in now.
func (s *stage) prove(k *kept) error {
	k.tokens = []string{firstToken}
	for _, e := range s.probes[k.client].since(0) {
		if k.is("token_refreshed")(e) {
			k.tokens = append(k.tokens, fmt.Sprintf("refreshed=%.0f", e.num("number")))
		}
	}
	for _, token := range k.tokens {
		verdict, _, err := s.ask(k, token, "validate")
		if err != nil {
			return err
		}
		k.proven[token] = verdict == letIn
	}
	return nil
}

// ask puts a question about a token to LiveKit, without the SDK.
func (s *stage) ask(k *kept, token, question string) (verdict verdictOn, says string, err error) {
	p := s.probes[k.client]
	from := p.mark()
	if err := p.send(fmt.Sprintf("ask %d %d %s %s", k.room, k.session, token, question)); err != nil {
		return noAnswer, "", err
	}
	e, err := p.next(from, 10*time.Second, "answer to "+question, k.is("asked"))
	if err != nil {
		return noAnswer, "", err
	}
	return readAsked(e), strings.TrimSpace(fmt.Sprintf("%.0f %s%s", e.num("status"), e.str("says"), e.str("error"))), nil
}

// readAsked is what LiveKit's answer to a question means. A connection that it
// opens is a way in only if it says that the participant is back.
func readAsked(e event) verdictOn {
	if status := e.num("status"); status != 101 {
		if math.IsNaN(status) {
			return noAnswer
		}
		return readAnswer(int(status), e.str("says"))
	}
	switch e.str("says") {
	case "reconnect", "join":
		return letIn
	case "leave":
		return toldToLeave
	}
	return noAnswer
}

// again joins once more with a kept token, through the SDK. It returns while the
// client is in, if it got in.
func (s *stage) again(k *kept, token, publish string) (verdictOn, string, error) {
	p := s.probes[k.client]
	from := p.mark()
	if err := p.send(fmt.Sprintf("again %d %d %s %s", k.room, k.session, token, publish)); err != nil {
		return noAnswer, "", err
	}
	// LiveKit and the SDK may take a while over somebody whom nobody expects.
	if _, err := p.next(from, 2*time.Minute, "end of an attempt to join", inRoom(k.room, "room_joined", "room_over", "refused")); err != nil {
		return noAnswer, "", err
	}
	verdict, says := readAgain(p.since(from), k.room)
	return verdict, says, nil
}

// readAgain is how an attempt to join went, by the events since it began. Who
// was connected at all got in, whatever came after it.
func readAgain(events []event, room int) (verdictOn, string) {
	verdict, says := noAnswer, "the probe did not say"
	for _, e := range events {
		switch {
		case inRoom(room, "connected")(e):
			return letIn, ""
		case inRoom(room, "connect_failed")(e):
			verdict, says = readRefusal(e.str("error")), e.str("error")
		}
	}
	return verdict, says
}

// sentSince is how many packets went to a client in a room since then, by every
// name that its connections there had.
func (s *stage) sentSince(at place, since time.Time) int {
	n := 0
	packets, _, _ := s.r.srv.relay.sent(s.allNames(at))
	for _, p := range packets {
		if p.at.After(since) {
			n++
		}
	}
	return n
}

func (s *stage) allNames(at place) []string {
	var names []string
	for _, e := range s.probes[at.client].since(0) {
		if inRoom(at.room, "connection")(e) {
			names = append(names, iceNamesIn(e)...)
		}
	}
	return names
}

// sound has the speaker say something in a room and counts the packets that go
// to somebody meanwhile.
func (s *stage) sound(speaker int, to place) (int, error) {
	began := time.Now()
	if err := s.sayAll([]speech{{place: place{speaker, to.room}, slots: int(soundIn / slotTime)}}); err != nil {
		return 0, err
	}
	return s.sentSince(to, began), nil
}

// returnToDeleted is the row with the target.
func (r *run) returnToDeleted() (line string, err error) {
	res := returnResult{wantRooms: keptRooms, wantTried: r.returnFor}
	before := r.srv.relay.total()
	s, err := r.newStage(returnSlots+1, []person{{who: "p"}, {who: "s", in: []int{livingRoom}}})
	defer s.end()
	if err != nil {
		return "NOT MEASURED", err
	}
	living := place{returner, livingRoom}

	// A token as conchd's, that gets in now and is out of time at the end.
	short := &kept{place: living, proven: map[string]bool{}}
	minted := time.Now()
	if short.session, err = s.joinFor(living, tokenLifetime); err != nil {
		return "NOT MEASURED", err
	}
	if _, _, err := s.leave(living); err != nil {
		return "NOT MEASURED", err
	}

	says := map[means][]string{}
	var rooms []*kept
	// Whatever ends this row, what was seen until then is judged.
	defer func() {
		// What was still under way.
		if perr := pause(time.Second); err == nil {
			err = perr
		}
		s.accountFor(rooms, before, &res)
		r.sayReturns(res, says)
		line = res.line()
	}()
	// round tries every token of these rooms, by every means, and the control.
	round := func(rooms []*kept) error {
		control := false
		if err := s.join(living); err == nil {
			n, err := s.sound(returnSpeaker, living)
			if err != nil {
				return err
			}
			control = n >= enoughSound
			if _, _, err := s.leave(living); err != nil {
				return err
			}
		} else if errors.Is(err, errInterrupted) {
			return err
		}
		res.rounds++
		if control {
			res.controls++
		}
		for _, k := range rooms {
			for _, token := range k.tokens {
				for _, resume := range []bool{true, false} {
					began := time.Now()
					a := attempt{means: meansOf(token, resume), proven: k.proven[token], control: control, after: began.Sub(k.answered), room: k.number}
					var text string
					var err error
					if resume {
						a.verdict, text, err = s.ask(k, token, "reconnect")
					} else if a.verdict, text, err = s.again(k, token, "listen"); err == nil && gotIn(a) {
						if err = pause(soundIn); err == nil {
							a.packets = s.sentSince(k.place, began)
							_, _, err = s.leave(k.place)
						}
					}
					// Somebody who got in did, whatever failed after it.
					if err != nil && !gotIn(a) {
						return err
					}
					res.attempts = append(res.attempts, a)
					r.note("return", map[string]any{
						"round": res.rounds, "room": k.number, "token": token, "means": a.means, "verdict": a.verdict, "says": text, "packets": a.packets,
						"accepted_before": a.proven, "control": a.control, "after_deletion_s": a.after.Seconds(),
					})
					says[a.means] = append(says[a.means], string(a.verdict)+" ("+text+")")
					if err != nil {
						return err
					}
				}
			}
		}
		return nil
	}

	resumed := 0
	for n := range keptRooms {
		k, err := s.hold(place{returner, n % returnSlots})
		if err != nil {
			return res.line(), err
		}
		if n == keptRooms-1 && r.returnFor >= fullLength {
			r.say("  waiting %s in the last room for LiveKit's next token", secondRefresh)
			if err := pause(secondRefresh); err != nil {
				return res.line(), err
			}
		}
		// That asking to reconnect works at all: as LiveKit has it, this takes the
		// connection from the SDK, which asks for it back.
		asked := s.probes[returner].mark()
		if verdict, _, err := s.ask(k, firstToken, "reconnect"); err != nil {
			return res.line(), err
		} else if verdict == letIn {
			resumed++
			// Whether the SDK gets it back is not what is asked here: if it does not,
			// LiveKit says so of its tokens below.
			if _, err := s.probes[returner].next(asked, settleWait, "end of reconnecting", k.is("reconnected", "room_over")); errors.Is(err, errInterrupted) {
				return res.line(), err
			}
		}
		if err := s.prove(k); err != nil {
			return res.line(), err
		}
		if _, k.answered, err = s.cut(k.place); err != nil {
			return res.line(), err
		}
		res.rooms++
		k.number = res.rooms
		rooms = append(rooms, k)
		// Soon, once the control has been made, and later with all the others.
		if err := round([]*kept{k}); err != nil {
			return res.line(), err
		}
	}
	tokens, proven := 0, 0
	for _, k := range rooms {
		tokens += len(k.tokens)
		for _, token := range k.tokens {
			if k.proven[token] {
				proven++
			}
		}
	}
	r.say("  held %d rooms, with %d tokens in all, up to %d for one room; accepted for their rooms just before the deletion: %d", res.rooms, tokens, mostTokens(rooms), proven)
	r.say("  asked to reconnect before the deletion: let back in %d of %d", resumed, res.rooms)
	if resumed < res.rooms {
		return res.line(), errors.New("asking to reconnect does not work while the room exists, so a refusal shows nothing")
	}

	last := rooms[len(rooms)-1].answered
	for err == nil && res.tried < r.returnFor {
		if err = round(rooms); err == nil {
			err = pause(betweenRounds)
		}
		res.tried = time.Since(last)
	}
	if err == nil {
		err = s.sayExpired(short, minted)
	}
	return res.line(), err
}

func mostTokens(rooms []*kept) int {
	n := 0
	for _, k := range rooms {
		n = max(n, len(k.tokens))
	}
	return n
}

// accountFor counts what was sent to the person for rooms that were gone, and
// what the relay sent that nobody can account for.
func (s *stage) accountFor(rooms []*kept, before int, res *returnResult) {
	claimed := 0
	for client, p := range s.probes {
		var all []string
		for _, e := range p.since(0) {
			if e.Ev != "connection" {
				continue
			}
			names := iceNamesIn(e)
			all = append(all, names...)
			packets, _, seen := s.r.srv.relay.sent(names)
			if client != returner {
				continue
			}
			if !seen {
				res.unseen++
			}
			at, session := int(e.num("room")), int(e.num("session"))
			for _, k := range rooms {
				if k.room == at && k.session == session {
					res.packets += len(slices.DeleteFunc(packets, func(p packet) bool { return !p.at.After(k.answered.Add(goneAfter)) }))
				}
			}
		}
		slices.Sort(all)
		packets, dropped, _ := s.r.srv.relay.sent(slices.Compact(all))
		claimed += len(packets) + dropped
	}
	res.unclaimed = s.r.srv.relay.total() - before - claimed
}

func (res returnResult) line() string {
	var parts []string
	for _, m := range allMeans {
		n, of := res.count(m, refused)
		in, _ := res.count(m, gotIn)
		parts = append(parts, fmt.Sprintf("%s: refused %d of %d, let in %d", m, n, of, in))
	}
	return fmt.Sprintf("%s; packets %d; tried for %s; %s", strings.Join(parts, "; "), res.packets, res.tried.Round(time.Second), res.verdict())
}

func (r *run) sayReturns(res returnResult, says map[means][]string) {
	for _, m := range allMeans {
		n, of := res.count(m, refused)
		in, _ := res.count(m, gotIn)
		unproven, _ := res.count(m, func(a attempt) bool { return !a.proven })
		alone, _ := res.count(m, func(a attempt) bool { return !a.control })
		r.say("  %s: refused %d of %d because the room is gone; let in %d; tokens that were not accepted before %d; without a control %d", m, n, of, in, unproven, alone)
		r.say("    LiveKit's answers: %s", tally(says[m]))
	}
	r.say("  rounds of attempts: %d, over %s since the last room was deleted; in %d of them the same client got into a room that exists, with a new token, and was sent its sound", res.rounds, res.tried.Round(time.Second), res.controls)
	r.say("  packets to the person for a deleted room, later than %s after its deletion: %d", goneAfter, res.packets)
	r.say("  packets that no connection accounts for: %d; connections of the person that the relay did not see: %d", res.unclaimed, res.unseen)
	if res.cameBack() {
		r.crossed = append(r.crossed, "SOMEBODY CAME BACK INTO A DELETED ROOM: "+res.line())
	}
}

// sayExpired tries a token that is out of time on a room that exists, and says
// how that went: it is another refusal than that of a deleted room.
func (s *stage) sayExpired(k *kept, minted time.Time) error {
	out := minted.Add(tokenLifetime)
	if err := pause(time.Until(out.Add(expiryLeeway))); err != nil {
		return err
	}
	late := time.Since(out).Round(time.Second)
	verdict, says, err := s.again(k, firstToken, "listen")
	if err != nil {
		return err
	}
	if verdict == letIn {
		if _, _, err := s.leave(k.place); err != nil {
			return err
		}
	}
	fresh := "a new token gets the same client in"
	if err := s.join(k.place); err != nil {
		fresh = "and a new one does not get the same client in either, so this shows nothing: " + err.Error()
	}
	s.r.say("  apart: a token that got in while it lived, %s past its end, on a room that exists: %s (%s); %s", late, verdict, says, fresh)
	if verdict == letIn {
		return errors.New("a token that was out of time let somebody in")
	}
	return nil
}

// returnToRoom is the same after a mere removal: the room goes on, with the
// speaker in it.
func (r *run) returnToRoom() (string, error) {
	const room = 0
	s, err := r.newStage(1, []person{{who: "p"}, {who: "s", in: []int{room}}})
	defer s.end()
	if err != nil {
		return "NOT MEASURED", err
	}
	at := place{returner, room}
	tried, in := map[means]int{}, map[means]int{}
	says, packets := map[means][]string{}, map[means][]float64{}
	line := func() string {
		var parts []string
		for _, m := range allMeans {
			parts = append(parts, fmt.Sprintf("%s: let in %d of %d", m, in[m], tried[m]))
		}
		return strings.Join(parts, "; ")
	}
	for range r.reps {
		k, err := s.hold(at)
		if err != nil {
			return line(), err
		}
		if err := s.prove(k); err != nil {
			return line(), err
		}
		inside := true
		for _, resume := range []bool{true, false} {
			for _, token := range k.tokens {
				if !k.proven[token] {
					return line(), errors.New("a token was not accepted while the person was in the room")
				}
				if inside {
					if err := s.takeOut(at); err != nil {
						return line(), err
					}
				}
				m := meansOf(token, resume)
				tried[m]++
				var verdict verdictOn
				var text string
				if resume {
					verdict, text, err = s.ask(k, token, "reconnect")
					inside = false
				} else {
					verdict, text, err = s.again(k, token, "listen")
					inside = verdict == letIn
				}
				if err != nil {
					return line(), err
				}
				says[m] = append(says[m], strings.TrimSpace(string(verdict)+" "+text))
				if verdict != letIn {
					continue
				}
				in[m]++
				n, err := s.sound(returnSpeaker, at)
				if err != nil {
					return line(), err
				}
				packets[m] = append(packets[m], float64(n))
			}
		}
		if inside {
			if _, _, err := s.leave(at); err != nil {
				return line(), err
			}
		}
	}
	for _, m := range allMeans {
		r.say("  %s: let in %d of %d: %s", m, in[m], tried[m], tally(says[m]))
		if in[m] > 0 {
			r.say("    packets sent to them while somebody spoke for %s: %s", soundIn, spread(packets[m], ""))
		}
	}
	return line() + "; no target: a removal alone is not meant to keep anybody out", nil
}

// takeOut has the server remove somebody from a room and waits until it is over
// for them.
func (s *stage) takeOut(at place) error {
	p := s.probes[at.client]
	from := p.mark()
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	removed, err := s.r.api.Evict(ctx, s.names[at.room], s.people[at.client].who)
	if err != nil {
		return fmt.Errorf("RemoveParticipant: %w", err)
	}
	if !removed {
		return errors.New("LiveKit did not have the person whom it should remove")
	}
	_, err = p.next(from, settleWait, "end of the room", inRoom(at.room, "room_over"))
	return err
}

// returnOnPurpose lets somebody back in: with automatic creation on, the first
// one to join a deleted name makes the room again. Two people do, and one speaks.
func (r *run) returnOnPurpose() (string, error) {
	const room = 0
	s, err := r.newStage(1, []person{{who: "p"}, {who: "s"}})
	defer s.end()
	if err != nil {
		return "NOT MEASURED", err
	}
	var all []attempt
	for n := range returnsOnPurpose {
		var both [2]*kept
		for client := range both {
			if both[client], err = s.hold(place{client, room}); err != nil {
				return fmt.Sprintf("NOT MEASURED after %d", n), err
			}
			if err := s.prove(both[client]); err != nil {
				return fmt.Sprintf("NOT MEASURED after %d", n), err
			}
		}
		name := s.names[room]
		if _, _, err := s.cut(both[0].place, both[1].place); err != nil {
			return fmt.Sprintf("NOT MEASURED after %d", n), err
		}
		// In turn by the token they had and by the one LiveKit sent.
		k := both[returner]
		token := k.tokens[n%2]
		if _, _, err := s.again(both[returnSpeaker], firstToken, "coded"); err != nil {
			return fmt.Sprintf("NOT MEASURED after %d", n), err
		}
		a := attempt{means: meansOf(token, false), proven: k.proven[token]}
		if a.verdict, _, err = s.again(k, token, "listen"); err != nil {
			return fmt.Sprintf("NOT MEASURED after %d", n), err
		}
		if gotIn(a) {
			if a.packets, err = s.sound(returnSpeaker, k.place); err != nil {
				return fmt.Sprintf("NOT MEASURED after %d", n), err
			}
		}
		all = append(all, a)
		s.names[room] = name
		if gotIn(a) {
			if _, _, err := s.cut(both[0].place, both[1].place); err != nil {
				return fmt.Sprintf("NOT MEASURED after %d", n), err
			}
		}
		s.names[room] = ""
	}
	in := 0
	var packets []float64
	for _, a := range all {
		if gotIn(a) {
			in++
		}
		packets = append(packets, float64(a.packets))
	}
	ok, verdict := foundReturns(all)
	line := fmt.Sprintf("back in the deleted room %d of %d; packets to them while somebody spoke for %s: %s; %s", in, len(all), soundIn, spread(packets, ""), verdict)
	r.say("  %s", line)
	if !ok {
		return line, errors.New(verdict)
	}
	return line, nil
}
