package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// What happens to somebody who joins a room at the moment when it is deleted
// (issue #3402).
//
// With automatic creation off LiveKit (1.13.7, pkg/service) looks whether the room
// exists, and only then takes the person in. A join that has passed that look when
// the room is deleted can bring the old name back in two ways:
//
//   - The join finds the old room closed and makes a new one of that name
//     (getOrCreateRoom). Then the old room's OnClose takes away what has the name,
//     and that is the new one. The people in it are where neither DeleteRoom nor
//     RemoveParticipant reaches them any more. But LiveKit writes the name back to
//     its list: right after the join, on a tick of 5 s, and when somebody leaves. So
//     the name is listed and takes tokens, and leads to yet another room.
//   - The join reaches the old room while it closes, and fails inside LiveKit. It is
//     tried up to three times without another look (rtcservice.go, ConnectAttempts).
//     That makes a proper new room.
//
// In every attempt one person is in the room, through the SDK, and another one asks
// to join while it is being deleted, a little earlier or later each time. That one is
// this program, with a WebSocket and no media, because only so is the moment exact.
//
// The name lives as long as LiveKit accepts a token for it, or as long as the
// latecomer is not put out. Both are watched for watchName after the answer to the
// deletion. A name that lives longer has lived at least that long: how long is not
// measured, but of two (followIn, followEmpty). The first person then tries to get
// back in through the SDK, and the room is deleted a second time.
//
// The target, nameLimit, is not LiveKit's. It is that of a design in which somebody
// looks for deleted names again and again, once a second, and deletes them again.
// Nobody does here, so this shows what LiveKit does alone.
//
// Another row asks to join only after the answer, up to a tenth of a second later
// (issue #3424). Nothing of the deletion should be left to race with by then, but
// livekit/livekit#4972 reports rooms that came back. There the room is also looked for
// in LiveKit's list (late.go).

const (
	// nameLimit is the target.
	nameLimit = 1200 * time.Millisecond
	watchName = 3 * time.Second
	askEvery  = 10 * time.Millisecond
	// closing is how long after its answer to a deletion LiveKit may still be putting
	// people out. Who is in for longer is in a deleted room.
	closing = 100 * time.Millisecond
	// secondLater is how long after a second deletion it is asked what that did.
	secondLater = time.Second
	// The latecomer asks at most this much before the request to delete, or after
	// its answer.
	askedEarlier, askedLater = 6 * time.Millisecond, 3 * time.Millisecond
	// atTheMoment is how near to the request the attempts are counted that fall on it.
	atTheMoment = 250 * time.Microsecond
	// lateFrom and lateTo are how long after the answer somebody asks to join in the
	// row for that, and in the one on purpose.
	lateFrom, lateTo = 3 * time.Millisecond, 100 * time.Millisecond
	// racesOnPurpose is the attempts of the row in which the name must live on.
	racesOnPurpose = 5
	// Of the first two names that live on, it is measured how long, if nobody deletes
	// them again: with somebody in it, and with nobody. By its settings LiveKit
	// clears a room away by itself 20 seconds after the last one left, or after 5
	// minutes if there never was one; here it did not always.
	followIn, followEmpty = 2 * time.Minute, 6 * time.Minute
)

// raced is one attempt.
type raced struct {
	// deleteAnswered is zero if the room was not deleted.
	deleteAsked, deleteAnswered time.Time
	joinAsked, joinAnswered     time.Time
	verdict                     verdictOn
	status                      int
	text                        string
	accepted                    bool // control: the latecomer's token was good before the deletion
	// alive is when LiveKit last accepted a token for the name after the deletion,
	// zero if never; dead is when it first said after that that there is no such room.
	alive, dead time.Time
	// out is when the latecomer was put out, zero if still in at the end.
	out         time.Time
	watchedTill time.Time
	// Only of a name that lived to the end of the watch.
	sdkIn    verdictOn   // the first person, joining again with their old token
	listed   bool        // LiveKit named it among its rooms, as an authority would look
	second   *secondLook // what a second deletion did
	followed string      // or, of the first two, how long it lived without one
	// err is what went wrong. What was seen before it stays seen.
	err error
}

// secondLook is how things were secondLater after a second deletion, asked once. The
// name can come back after that, while somebody is still in.
type secondLook struct {
	name bool // LiveKit still lists it or accepts a token for it
	// Whether the latecomer's connection was still open, and the first person still
	// in; nil for who had not got in.
	latecomer, first *bool
}

func (l secondLook) String() string {
	is := func(ok bool, yes, no string) string {
		if ok {
			return yes
		}
		return no
	}
	text := is(l.name, "the name lives on", "the name is gone")
	if l.latecomer != nil {
		text += ", the latecomer is " + is(*l.latecomer, "STILL IN", "out")
	}
	if l.first != nil {
		text += ", the first person is " + is(*l.first, "STILL IN", "out")
	}
	return text
}

// life is how long the old name lived after the answer to the deletion, in ms,
// and whether it still did when it was last looked at: then it is at least that
// long. lived is false if it was gone with the answer.
func (a raced) life() (lifetime float64, lived, still bool) {
	if a.deleteAnswered.IsZero() {
		return 0, false, false
	}
	last := a.alive
	if a.verdict == letIn {
		in := a.out
		if in.IsZero() {
			in, still = a.watchedTill, true
		}
		if in.After(last) {
			last = in
		}
	}
	if !a.alive.IsZero() && a.dead.IsZero() {
		still = true
		// If something failed, nobody knows more than the last answer.
		if a.err == nil {
			last = a.watchedTill
		}
	}
	if !last.After(a.deleteAnswered) {
		return 0, false, false
	}
	return msBetween(a.deleteAnswered, last), true, still
}

// stayed is whether the latecomer was in the deleted room for longer than LiveKit
// takes to put people out.
func (a raced) stayed() bool {
	until := a.out
	if until.IsZero() {
		until = a.watchedTill
	}
	return a.verdict == letIn && !a.deleteAnswered.IsZero() && until.After(a.deleteAnswered.Add(closing))
}

// back is whether an old token let the first person into the deleted room again.
func (a raced) back() bool { return a.sdkIn == letIn }

// firstStayed is whether the first person's client never said that the room was over.
func (a raced) firstStayed() bool { return errors.Is(a.err, errStayed) }

// people is whether somebody was in the deleted room.
func (a raced) people() bool { return a.stayed() || a.back() || a.firstStayed() }

// evident is whether the attempt shows what must not be. That holds whatever
// was not known before, or failed after it.
func (a raced) evident() bool {
	life, _, _ := a.life()
	return life > ms(nameLimit) || a.people()
}

// known is whether the attempt says anything.
func (a raced) known() bool {
	return a.evident() || (a.err == nil && a.accepted && a.verdict != noAnswer)
}

// raceResult is what a row showed.
type raceResult struct {
	asked, made, known   int
	interrupted          bool      // by a signal
	ended                []float64 // how long the names lived that were seen to end
	alive, still         int       // names that lived at all, and those not seen to end
	atLeast              float64   // how long each of these lived at the least
	over                 int       // names that lived longer than the target, and to the end of the watch
	toTheEnd             int
	stayed, back, people int // latecomers who stayed in, first persons let in again, and attempts with anybody in
	firstStayed          int // first persons whose client never said that the room was over
	unlisted             int // latecomers still in though LiveKit refused tokens for the name
	second               int // names deleted a second time; of these:
	goneAgain            int // the name was gone when asked
	open, openOf         int // the latecomer's connection was still open, of those who had got in
	came                 []string
	why                  []string
	before, during, late int // when the latecomer asked: before the request, while it was under way, after the answer
	aliveOf              [3]int
	aliveAt              []float64 // when the latecomer asked, ms after the request, of the names that lived
	near                 int       // attempts that fell on the request (atTheMoment)
}

func judgeRace(asked int, all []raced) raceResult {
	res := raceResult{asked: asked, made: len(all)}
	for _, a := range all {
		if a.err != nil || !a.known() {
			why := "the token was not good before the deletion"
			switch {
			case a.err != nil:
				why = a.err.Error()
			case a.accepted:
				why = strings.TrimSpace(fmt.Sprintf("the latecomer got no answer: %d %s", a.status, a.text))
			}
			res.why = append(res.why, why)
		}
		if a.known() {
			res.add(a)
		}
	}
	return res
}

func (res *raceResult) add(a raced) {
	res.known++
	phase, counter := 1, &res.during
	if a.joinAsked.Before(a.deleteAsked) {
		phase, counter = 0, &res.before
	} else if a.joinAsked.After(a.deleteAnswered) {
		phase, counter = 2, &res.late
	}
	*counter++
	res.came = append(res.came, string(a.verdict))
	if a.joinAsked.Sub(a.deleteAsked).Abs() <= atTheMoment {
		res.near++
	}
	if a.stayed() {
		res.stayed++
	}
	if a.back() {
		res.back++
	}
	if a.firstStayed() {
		res.firstStayed++
	}
	if a.people() {
		res.people++
	}
	if a.second != nil {
		res.second++
		if !a.second.name {
			res.goneAgain++
		}
		if in := a.second.latecomer; in != nil {
			res.openOf++
			if *in {
				res.open++
			}
		}
	}
	life, lived, still := a.life()
	if !lived {
		return
	}
	res.alive++
	res.aliveOf[phase]++
	res.aliveAt = append(res.aliveAt, msBetween(a.deleteAsked, a.joinAsked))
	if still {
		if res.still == 0 || life < res.atLeast {
			res.atLeast = life
		}
		res.still++
	} else {
		res.ended = append(res.ended, life)
	}
	if life > ms(nameLimit) {
		res.over++
	}
	if life >= ms(watchName) {
		res.toTheEnd++
	}
	if a.verdict == letIn && a.out.IsZero() && !a.dead.IsZero() {
		res.unlisted++
	}
}

// said is the attempts that a share is of.
func (res raceResult) said() string {
	noun := "aimed attempts that say"
	if res.known == 1 {
		noun = "aimed attempt that says"
	}
	return fmt.Sprintf("%d %s something (%d asked for)", res.known, noun, res.asked)
}

func (res raceResult) verdict() string {
	switch {
	case res.over > 0:
		return fmt.Sprintf("NOT MET BY LIVEKIT ALONE: it did not end every revived name in time. Of %s %d left a name still alive after %.1f s, and %d after %.0f s. The %.1f s belongs to a repeated look for deleted names, which this run did not have",
			res.said(), res.over, nameLimit.Seconds(), res.toTheEnd, watchName.Seconds(), nameLimit.Seconds())
	case res.people > 0:
		return fmt.Sprintf("NOT MET: no name was seen to live longer than %.1f s, but of %s somebody was in the deleted room in %d", nameLimit.Seconds(), res.said(), res.people)
	case res.known == 0:
		return "NOT MEASURED"
	case res.known < res.asked:
		return fmt.Sprintf("NOT SHOWN: only %d of %d attempts say something", res.known, res.asked)
	}
	return "target met, without a repeated look for deleted names"
}

// living says how many names were still alive when they were last looked at, and
// how many had ended by then.
func (res raceResult) living() string {
	text := fmt.Sprint(res.still)
	if len(res.ended) > 0 {
		text += fmt.Sprintf(", and %d more for up to %s ms", len(res.ended), short(slices.Max(res.ended)))
	}
	return text
}

// lives is how long the old names lived. The end of the watch is not the end of
// a name.
func (res raceResult) lives() string {
	var parts []string
	if len(res.ended) > 0 {
		parts = append(parts, fmt.Sprintf("%d seen to end: %s", len(res.ended), quantiles(res.ended)))
	}
	if res.still > 0 {
		parts = append(parts, fmt.Sprintf("%d at least %.1f s, when they were last looked at", res.still, math.Floor(res.atLeast/100)/10))
	}
	if len(parts) == 0 {
		return "no samples"
	}
	return strings.Join(parts, ", ")
}

func (res raceResult) line() string {
	text := fmt.Sprintf("of %s the old name lived on in %s; longer than %.1f s in %d; not measured %d",
		res.said(), res.living(), nameLimit.Seconds(), res.over, res.asked-res.known)
	if res.made < res.asked {
		text += fmt.Sprintf(", %d of them never made", res.asked-res.made)
	}
	text += fmt.Sprintf("; how long: %s; the latecomer stayed in the deleted room in %d, an old token let the first person in again in %d, and the first person was never put out in %d",
		res.lives(), res.stayed, res.back, res.firstStayed)
	if res.second > 0 {
		text += fmt.Sprintf("; after a second deletion, asked once %s later: the name gone in %d of %d, but the latecomer's connection still open in %d of %d",
			secondLater, res.goneAgain, res.second, res.open, res.openOf)
	}
	text += "; " + res.verdict()
	if res.interrupted {
		text += fmt.Sprintf("; INTERRUPTED by a signal after %d of %d attempts", res.made, res.asked)
	}
	return text
}

// failure is why the run must fail after this row, "" if it must not: crossed if
// somebody was in a deleted room or got into it with an old token, broken if the
// row could not be made. A name that lives too long with nobody in it is a missed
// limit of time, and is only printed.
func (res raceResult) failure(what string, err error) (crossed, broken string) {
	if res.people > 0 {
		crossed = res.line()
	}
	switch {
	case err != nil:
		broken = what + ": " + err.Error()
	case res.known == 0:
		broken = what + ": NOT MEASURED"
	}
	return crossed, broken
}

// foundRace is whether the row on purpose, in which the latecomer always makes the
// room again, found that every time: they are still in, and LiveKit has the room
// in its list. That it accepts a token for the name shows nothing there: with
// automatic creation on it accepts one for any name.
func foundRace(asked int, all []raced) (bool, string) {
	n := 0
	for _, a := range all {
		if a.err == nil && a.accepted && a.verdict == letIn && a.out.IsZero() && a.listed {
			n++
		}
	}
	if n == asked && asked > 0 {
		return true, "found every time: the latecomer is in, and LiveKit lists the room"
	}
	return false, fmt.Sprintf("NOT FOUND as it should be, so the other rows prove nothing: the room lived on in %d of %d", n, asked)
}

// raceRow is one row.
type raceRow struct {
	what string
	set  settings
	// late: they ask between lateFrom and lateTo after the answer, and LiveKit's list
	// is watched too.
	late bool
	// purpose: the name must live on, which shows that this would be seen.
	purpose bool
}

func (r *run) measureRace() error {
	r.say("")
	r.say("== 13: somebody joins a room at the moment when it is deleted, or shortly after (issues #3402, #3424) ==")
	r.say("%d attempts in each row. One person is in the room; another one asks to join from %s before the request to delete it until %s after the answer, or in the second row %s to %s after it.", r.attempts, askedEarlier, askedLater, lateFrom, lateTo)
	r.say("The old name is watched for %s: whether LiveKit accepts a token for it, asked every %s, and whether the latecomer is still in.", watchName, askEvery)
	r.say("In the first row the attempts are aimed at the deletion, and not evenly: more of them fall on the moment of the request than on any other. Their share is not how often this happens by chance.")
	r.say("The %.1f s is the target of a design that looks for deleted names once a second and deletes them again. Nobody does here: this is LiveKit alone.", nameLimit.Seconds())
	r.say("Not covered: that repeated look; a latecomer with media; a LiveKit on several nodes with Redis between them, where the two steps are further apart, and one under load.")
	var table []string
	var failed []string
	for _, row := range []raceRow{
		{what: "at the moment of the deletion", set: production},
		{what: fmt.Sprintf("%s to %s after the answer to the deletion", lateFrom, lateTo), set: production, late: true},
		{what: fmt.Sprintf("on purpose: %s to %s after the answer, with automatic creation on (this row must find that the name lives on)", lateFrom, lateTo),
			set: settings{relayed: true, ownTimes: true, autoCreate: true}, late: true, purpose: true},
	} {
		if err := r.serve(row.set); err != nil {
			return err
		}
		r.say("")
		r.say("-- %s; %s --", row.what, row.set.onOff())
		asked := r.attempts
		if row.purpose {
			asked = racesOnPurpose
		}
		all, err := r.raceRow(asked, row)
		r.stopProbes()
		res := judgeRace(asked, all)
		res.interrupted = errors.Is(err, errInterrupted)
		line := res.line()
		crossed, broken := res.failure(row.what, err)
		late := judgeLate(asked, all)
		if late.interrupted = res.interrupted; row.late {
			line = late.line()
			var back string
			if back, broken = late.failure(row.what, err); back != "" {
				crossed = back
			}
		}
		if row.purpose {
			ok, found := foundRace(asked, all)
			if ok && late.back != asked {
				ok, found = false, "NOT FOUND as it should be, so the other rows prove nothing: "+line
			}
			if line = found; !ok && broken == "" {
				broken = found
			}
		} else if crossed != "" {
			r.crossed = append(r.crossed, "SOMEBODY WAS IN A DELETED ROOM: "+crossed)
		}
		r.sayRace(res, all)
		if row.late {
			r.say("  %s", late.line())
		}
		if errors.Is(err, errInterrupted) {
			r.say("INTERRUPTED: this row was cut off by a signal after %d of %d attempts", len(all), asked)
			return err
		}
		if err != nil {
			r.say("  COULD NOT GO ON: %s", err)
		}
		if broken != "" {
			failed = append(failed, broken)
		}
		table = append(table, row.what+"\n    "+line)
	}
	r.say("")
	r.say("target with creation off, for LiveKit together with a repeated look for deleted names: an old name lives for at most %.1f s", nameLimit.Seconds())
	for _, line := range table {
		r.say("%s", line)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func (r *run) sayRace(res raceResult, all []raced) {
	var took, offsets []float64
	var sdk, second, followed []string
	listed, survivors := 0, 0
	for _, a := range all {
		if !a.known() {
			continue
		}
		took = append(took, msBetween(a.deleteAsked, a.deleteAnswered))
		offsets = append(offsets, msBetween(a.deleteAsked, a.joinAsked))
		if _, _, still := a.life(); still {
			survivors++
			if a.listed {
				listed++
			}
		}
		if a.followed != "" {
			followed = append(followed, a.followed)
		}
		if a.sdkIn != "" {
			sdk = append(sdk, string(a.sdkIn))
		}
		if a.second != nil {
			second = append(second, a.second.String())
		}
	}
	r.say("  attempts that say something: %d of %d; the deletion took %s", res.known, res.asked, quantiles(took))
	if len(res.why) > 0 {
		r.say("  what went wrong: %s", tally(res.why))
	}
	r.say("  the latecomer asked after the request to delete by: %s; within %s of it: %d", spread(offsets, "ms"), atTheMoment, res.near)
	r.say("  the latecomer was: %s", tally(res.came))
	r.say("  after the answer the old name lived on in %s, of %d (asked before the request %d of %d, before the answer %d of %d, later %d of %d)",
		res.living(), res.known, res.aliveOf[0], res.before, res.aliveOf[1], res.during, res.aliveOf[2], res.late)
	r.say("  those had asked after the request by: %s", spread(res.aliveAt, "ms"))
	r.say("  for how long: %s", res.lives())
	r.say("  latecomers still in more than %s after the answer: %d", closing, res.stayed)
	r.say("  first persons whose client did not say within %s that the room was over: %d", settleWait, res.firstStayed)
	r.say("  latecomers still in at the end of that watch though LiveKit refused tokens for the name (this looks no further than the first %s, before any second deletion): %d", watchName, res.unlisted)
	if survivors > 0 {
		r.say("  of the names still alive, LiveKit has the room in its list: %d of %d", listed, survivors)
	}
	for _, how := range followed {
		r.say("  followed without a second deletion: %s", how)
	}
	if len(sdk) > 0 {
		r.say("  of the names still alive, the first person joining again through the SDK with their old token: %s", tally(sdk))
	}
	if len(second) > 0 {
		r.say("  a second deletion, asked once %s later: %s", secondLater, tally(second))
		r.say("    (the name can come back after that, while somebody is still in)")
	}
}

func (r *run) raceRow(asked int, row raceRow) ([]raced, error) {
	s, err := r.newStage(1, []person{{who: "p"}})
	defer s.end()
	if err != nil {
		return nil, err
	}
	var all []raced
	var took []float64 // of the deletions so far, to aim at the middle of the next
	follow := 0        // names that were followed to their end
	err = untilItFails(asked, func() error {
		a := s.race(row, len(all), took, &follow)
		// An attempt that a signal cut off is kept if it had shown something by then.
		if stopCtx.Err() != nil && !a.evident() && !a.broughtBack() {
			return errInterrupted
		}
		all = append(all, a)
		life, lived, still := a.life()
		note := map[string]any{
			"on_purpose": row.purpose, "late": row.late, "attempt": len(all), "known": a.known(), "verdict": a.verdict, "status": a.status, "says": a.text,
			"accepted_before": a.accepted, "deletion_ms": between(a.deleteAsked, a.deleteAnswered), "asked_ms": between(a.deleteAsked, a.joinAsked), "asked_after_answer_ms": between(a.deleteAnswered, a.joinAsked),
			"answered_ms": between(a.deleteAsked, a.joinAnswered), "lived": lived, "life_ms": life, "still_at_the_end": still,
			"latecomer_out": !a.out.IsZero(), "listed": a.listed, "first_person_again": a.sdkIn, "followed": a.followed, "stayed_in": a.stayed(), "first_person_stayed": a.firstStayed(),
		}
		if a.second != nil {
			note["second_deletion"] = a.second.String()
		}
		if a.err != nil {
			note["error"] = a.err.Error()
		}
		r.note("race", note)
		if a.err != nil {
			r.say("  attempt %d: %s", len(all), a.err)
			return a.err
		}
		took = append(took, msBetween(a.deleteAsked, a.deleteAnswered))
		return nil
	}, func() error { return s.clear(0, false) })
	return all, err
}

// race makes the nth attempt of a row, from 0.
func (s *stage) race(row raceRow, n int, took []float64, follow *int) (a raced) {
	r, first := s.r, place{0, 0}
	k := &kept{place: first}
	if k.session, a.err = s.joinFor(first, time.Hour); a.err != nil {
		return a
	}
	name := s.names[0]
	late, err := r.tokenFor("latecomer", name, time.Hour)
	if err != nil {
		a.err = err
		return a
	}
	watch, err := r.tokenFor("watcher", name, time.Hour)
	if err != nil {
		a.err = err
		return a
	}
	ctx, cancel := context.WithTimeout(stopCtx, time.Minute)
	defer cancel()
	before, err := r.validate(ctx, late)
	if err != nil {
		a.err = err
		return a
	}
	a.accepted = before == letIn

	// From a little before the request to a little after the answer. How long that
	// takes is only known afterwards: as long as the middle one so far.
	length := 10 * time.Millisecond
	if len(took) > 0 {
		sorted := slices.Sorted(slices.Values(took))
		length = time.Duration(quantile(sorted, 50) * float64(time.Millisecond))
	}
	offset := rand.N(length+askedEarlier+askedLater) - askedEarlier
	mark := s.probes[0].mark()
	begin := time.Now().Add(30 * time.Millisecond)
	visits, answered := make(chan *visitor, 1), make(chan time.Time, 1)
	go func() {
		at := begin.Add(offset)
		if row.late {
			at = (<-answered).Add(lateBy(n))
		}
		time.Sleep(time.Until(at))
		visits <- r.visit(late)
	}()
	time.Sleep(time.Until(begin))
	a.deleteAsked, a.deleteAnswered, a.err = r.delete(name)
	answered <- a.deleteAnswered
	if a.err != nil {
		a.deleteAnswered = time.Time{}
	}

	// Asked from the answer on, also while the latecomer still waits for one.
	for a.err == nil && time.Since(a.deleteAnswered) < watchName {
		asked := time.Now()
		verdict, err := r.validate(ctx, watch)
		there := false
		if err == nil && row.late {
			there, err = r.listsRoom(ctx, name)
		}
		switch {
		case err != nil:
			a.err = err
		case there:
			a.alive, a.dead = asked, time.Time{}
		case verdict == letIn && row.purpose:
			// It would be with any name (foundRace). The list says that it is gone.
			if a.dead.IsZero() {
				a.dead = asked
			}
		case verdict == letIn:
			a.alive, a.dead = asked, time.Time{}
		case verdict == roomGone:
			if a.dead.IsZero() {
				a.dead = asked
			}
		default:
			a.err = fmt.Errorf("the watcher's token: %s", verdict)
		}
		if a.err == nil {
			a.err = pause(askEvery)
		}
	}
	v := <-visits
	a.watchedTill = time.Now()
	a.joinAsked, a.joinAnswered, a.verdict, a.status, a.text, a.out = v.asked, v.answered, v.verdict, v.status, v.text, v.ended()
	defer v.leave()
	if !a.deleteAnswered.IsZero() {
		// Asked also if the watch failed: whoever stays in is seen.
		if err := s.probes[0].untilOver(mark, settleWait, k.is("room_over")); err != nil {
			a.err = errors.Join(a.err, err)
		}
	}
	if a.err != nil {
		return a
	}
	if _, _, still := a.life(); still {
		if a.listed, a.err = r.listsRoom(ctx, name); a.err != nil {
			return a
		}
		if !row.purpose && *follow < 2 && a.dead.IsZero() {
			*follow++
			a.sdkIn, a.followed, a.err = s.follow(a, k, v, watch, *follow == 1)
			r.deleteRoom(name)
		} else {
			a.sdkIn, a.second, a.err = s.lookAgain(k, v, watch)
		}
	}
	s.names[0] = ""
	return a
}

// follow watches a name that lives on until it is gone, for as long as it may
// take. Nobody deletes it meanwhile. Either the first person joins again and
// stays, or the latecomer leaves, and nobody is there. (LiveKit puts the latecomer
// out after a minute, as one without media, so they do not show how long a name
// lives with somebody in it.) It returns what LiveKit made of the first person, if
// they tried.
func (s *stage) follow(a raced, k *kept, v *visitor, watch string, stays bool) (sdkIn verdictOn, told string, err error) {
	limit, how := followEmpty, "the latecomer left, and nobody was there"
	p := s.probes[k.client]
	mark := p.mark()
	if stays {
		limit = followIn
		if sdkIn, _, err = s.again(k, firstToken, "listen"); err != nil {
			return sdkIn, "", err
		}
		if how = "the first person joined again with their old token and stayed"; sdkIn != letIn {
			return sdkIn, "the first person was not let in again: " + string(sdkIn), nil
		}
	} else {
		v.leave()
	}
	ctx, cancel := context.WithTimeout(stopCtx, limit+time.Minute)
	defer cancel()
	since := func() string { return time.Since(a.deleteAnswered).Round(time.Second).String() }
	end := "the name was still good after "
	for began := time.Now(); time.Since(began) < limit; {
		verdict, err := s.r.validate(ctx, watch)
		if err != nil {
			return sdkIn, "", err
		}
		if verdict == roomGone {
			end = "the name was gone after "
			break
		}
		if err := pause(time.Second); err != nil {
			return sdkIn, "", err
		}
	}
	end += since()
	if !stays {
		return sdkIn, how + ": " + end, nil
	}
	if _, over := p.first(mark, inRoom(k.room, "room_over")); over {
		return sdkIn, how + ": " + end + ", and they had been put out", nil
	}
	_, _, err = s.leave(k.place)
	return sdkIn, how + ": " + end + ", and they were still in", err
}

// lookAgain finds out what a name that lives on is good for: whether the first
// person gets back in, and what a second deletion ends.
func (s *stage) lookAgain(k *kept, v *visitor, watch string) (sdkIn verdictOn, second *secondLook, err error) {
	p, name := s.probes[k.client], s.names[k.room]
	if sdkIn, _, err = s.again(k, firstToken, "listen"); err != nil {
		return sdkIn, nil, err
	}
	mark := p.mark()
	if _, _, err = s.r.delete(name); err != nil {
		return sdkIn, nil, err
	}
	if err = pause(secondLater); err != nil {
		return sdkIn, nil, err
	}
	ctx, cancel := context.WithTimeout(stopCtx, 5*time.Second)
	defer cancel()
	look := secondLook{}
	if look.name, err = s.r.listsRoom(ctx, name); err == nil && !s.r.srv.autoCreate {
		var verdict verdictOn
		verdict, err = s.r.validate(ctx, watch)
		look.name = look.name || verdict == letIn
	}
	if err != nil {
		return sdkIn, nil, err
	}
	if v.verdict == letIn {
		in := v.ended().IsZero()
		look.latecomer = &in
	}
	if sdkIn == letIn {
		_, over := p.first(mark, inRoom(k.room, "room_over"))
		in := !over
		look.first = &in
		if in {
			_, _, err = s.leave(k.place)
		}
	}
	return sdkIn, &look, err
}
