package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Whether a token for a room that does not exist is any good, with automatic
// room creation off, as in production, and on (issue #3402). The other
// measurements rest on it: they delete rooms and expect that this ends them.
//
// LiveKit is asked with rtc/validate, on both of its signalling paths: that is
// what the SDK asks after a refusal, to learn the reason. The question is also
// whether asking makes the room. That it would be seen is shown by joining, which
// does make it when creation is on.

// asking is what was asked about one name, in this order.
type asking struct {
	// Before there is such a room: LiveKit's two answers, and whether it lists the
	// room afterwards.
	missing     [2]int
	missingSays string
	madeByAsk   bool
	// Somebody joins with that token.
	joined     verdictOn
	madeByJoin bool
	// The room exists: made by CreateRoom, if joining had not made it. The same token.
	exists [2]int
	listed bool
	// It is deleted. The same token once more.
	gone        [2]int
	listedAgain bool
	err         error
}

// wrong is what is not as it should be for this setting. A control that fails
// is among these: then the row shows nothing.
func (a asking) wrong(autoCreate bool) []string {
	if a.err != nil {
		return []string{"not measured: " + a.err.Error()}
	}
	answer, joined := 404, roomGone
	if autoCreate {
		answer, joined = 200, letIn
	}
	var not []string
	want := func(ok bool, what string, args ...any) {
		if !ok {
			not = append(not, fmt.Sprintf(what, args...))
		}
	}
	want(a.missing == [2]int{answer, answer}, "a room that does not exist: answers %v, want %d", a.missing, answer)
	want(!a.madeByAsk, "asking made the room")
	want(a.joined == joined, "joining it: %s", a.joined)
	want(a.madeByJoin == autoCreate, "joining made the room: %v", a.madeByJoin)
	want(a.exists == [2]int{200, 200}, "control, a room that exists: answers %v, want 200", a.exists)
	want(a.listed, "control: a room that exists is not listed")
	want(a.gone == [2]int{answer, answer}, "a room that was deleted: answers %v, want %d", a.gone, answer)
	want(!a.listedAgain, "a deleted room is listed after asking")
	return not
}

func autocreateVerdict(asked int, all []asking, autoCreate bool) (good int, verdict string) {
	unmade := asked - len(all)
	for _, a := range all {
		switch {
		case a.err != nil:
			unmade++
		case len(a.wrong(autoCreate)) == 0:
			good++
		}
	}
	switch {
	case good == asked:
		return good, "as expected"
	case unmade == asked:
		return good, "NOT MEASURED"
	case good+unmade == asked:
		return good, "NOT SHOWN: not every name was asked about"
	}
	return good, "NOT AS EXPECTED"
}

func (r *run) measureAutocreate() error {
	r.say("")
	r.say("== 10: is a token for a room that does not exist any good? (issue #3402) ==")
	r.say("%d names for each setting, asked about on both signalling paths (/rtc and /rtc/v1) with the same token throughout.", r.reps)
	var table, failed []string
	for _, set := range []settings{production, {relayed: true, ownTimes: true, autoCreate: true}} {
		if err := r.serve(set); err != nil {
			return err
		}
		r.say("")
		r.say("-- %s --", set.onOff())
		var all []asking
		for range r.reps {
			a := r.askAbout()
			if errors.Is(a.err, errInterrupted) || stopCtx.Err() != nil {
				return errInterrupted
			}
			all = append(all, a)
		}
		good, verdict := autocreateVerdict(r.reps, all, set.autoCreate)
		r.sayAsked(all, set.autoCreate)
		line := fmt.Sprintf("%s: %d of %d names as expected: %s", set.onOff(), good, r.reps, verdict)
		if good < r.reps {
			failed = append(failed, line)
		}
		table = append(table, line)
	}
	r.say("")
	r.say("expected: a room that does not exist is 404 with creation off and 200 with it on, and asking makes none")
	for _, line := range table {
		r.say("%s", line)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func (r *run) sayAsked(all []asking, autoCreate bool) {
	var missing, says, exists, gone, joined, wrong []string
	made, joinMade := 0, 0
	for _, a := range all {
		if a.err == nil {
			missing = append(missing, fmt.Sprint(a.missing))
			says = append(says, fmt.Sprintf("%q", a.missingSays))
			exists = append(exists, fmt.Sprint(a.exists))
			gone = append(gone, fmt.Sprint(a.gone))
			joined = append(joined, string(a.joined))
			if a.madeByAsk || a.listedAgain {
				made++
			}
			if a.madeByJoin {
				joinMade++
			}
		}
		wrong = append(wrong, a.wrong(autoCreate)...)
	}
	r.say("  a room that never was, answers on the two paths: %s; in words: %s", tally(missing), tally(says))
	r.say("  rooms made by asking: %d of %d", made, len(missing))
	r.say("  joining it with that token: %s; rooms made by joining: %d of %d", tally(joined), joinMade, len(missing))
	r.say("  the same token when the room exists: %s", tally(exists))
	r.say("  the same token after the room was deleted: %s", tally(gone))
	if len(wrong) > 0 {
		r.say("  not as expected: %s", tally(wrong))
	}
}

// askAbout asks everything about one new name.
func (r *run) askAbout() (a asking) {
	name, err := r.newRoom(false)
	if err != nil {
		return asking{err: err}
	}
	defer r.deleteRoom(name)
	tok, err := r.token("asker", name)
	if err != nil {
		return asking{err: err}
	}
	ctx, cancel := context.WithTimeout(stopCtx, 20*time.Second)
	defer cancel()
	both := func() (answers [2]int, says string) {
		for i, path := range []string{validateV0, validateV1} {
			status, text, err := r.request(ctx, path, tok)
			if err != nil {
				a.err = errors.Join(a.err, err)
			}
			answers[i], says = status, text
		}
		return answers, says
	}
	// Looked for a while after, so that a room which comes late is seen.
	listed := func() bool {
		if err := pause(200 * time.Millisecond); err != nil {
			a.err = errors.Join(a.err, err)
		}
		there, err := r.listsRoom(ctx, name)
		if err != nil {
			a.err = errors.Join(a.err, err)
		}
		return there
	}

	a.missing, a.missingSays = both()
	a.madeByAsk = listed()
	v := r.visit(tok)
	defer v.leave()
	a.joined, a.madeByJoin = v.verdict, listed()
	// If joining made it, this changes nothing.
	if err := r.api.CreateRoom(ctx, name); err != nil {
		a.err = errors.Join(a.err, err)
	}
	a.exists, _ = both()
	a.listed = listed()
	if _, _, err := r.delete(name); err != nil {
		a.err = errors.Join(a.err, err)
	}
	a.gone, _ = both()
	a.listedAgain = listed()
	return a
}
