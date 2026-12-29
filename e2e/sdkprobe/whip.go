package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Whether a token for a room that does not exist makes one over WHIP, LiveKit's way
// to publish with a single HTTP request (issue #3424). LiveKit looks for the room
// there in a place of its own, apart from the one for /rtc (pkg/service/whipservice.go):
// with automatic creation off, 1.13.7 does not look at all, and 1.14.0 and later do
// (livekit/livekit#5062). Conch uses no WHIP, and its Caddyfile passes none on.
//
// The answer to a request and LiveKit's list of rooms are looked at, and no media is
// sent. That the request is a good one is shown with a room that exists.

// whipPath is where LiveKit takes a publisher's offer.
const whipPath = "/whip/v1"

// whipOffer offers one Opus track. Nobody is at the address it would be sent from.
const whipOffer = "v=0\r\n" +
	"o=- 3424 1 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\n" +
	"a=group:BUNDLE 0\r\n" +
	"m=audio 9 UDP/TLS/RTP/SAVPF 111\r\n" +
	"c=IN IP4 0.0.0.0\r\n" +
	"a=ice-ufrag:sdkprobe\r\na=ice-pwd:sdkprobesdkprobesdkprobe\r\n" +
	"a=fingerprint:sha-256 00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF:00:11:22:33:44:55:66:77:88:99:AA:BB:CC:DD:EE:FF\r\n" +
	"a=setup:actpass\r\na=mid:0\r\na=sendonly\r\na=rtcp-mux\r\n" +
	"a=rtpmap:111 opus/48000/2\r\na=msid:sdkprobe sdkprobe\r\n"

// published is one request over WHIP and what came of it.
type published struct {
	verdict verdictOn
	status  int
	says    string // of a refusal
	listed  bool   // LiveKit lists the room afterwards
	// others is what LiveKit then makes of somebody else's token for that room on
	// /rtc, where it does look for the room.
	others verdictOn
}

// made is whether there is a room after the request, or its sender was let into one.
func (p published) made() bool { return p.verdict == letIn || p.listed }

// whipped is what was asked about two names.
type whipped struct {
	never  published // one that no room ever had
	exists published // control: a room that exists
	// The same request with the same token again, after that room was deleted and gone
	// from LiveKit's list.
	deleted published
	err     error
}

// readWhip is what LiveKit's answer to a request over WHIP means.
func readWhip(status int, text string) verdictOn {
	if status == http.StatusCreated {
		return letIn
	}
	return readAnswer(status, text)
}

// whipResult is what a row showed.
type whipResult struct {
	asked, known   int
	never, deleted int // rooms made by the request
	unknown        []string
}

func judgeWhip(asked int, all []whipped) whipResult {
	res := whipResult{asked: asked}
	for _, w := range all {
		why := ""
		switch {
		case w.err != nil:
			why = w.err.Error()
		case w.exists.verdict != letIn || !w.exists.listed:
			why = fmt.Sprintf("control, a room that exists: %s (%d %s)", w.exists.verdict, w.exists.status, w.exists.says)
		}
		for _, p := range []published{w.never, w.deleted} {
			if why == "" && !p.made() && p.verdict != roomGone {
				why = fmt.Sprintf("%s (%d %s)", p.verdict, p.status, p.says)
			}
		}
		// A room that was made was made, whatever else is missing.
		if w.never.made() {
			res.never++
		}
		if w.deleted.made() {
			res.deleted++
		}
		if why != "" {
			res.unknown = append(res.unknown, why)
			continue
		}
		res.known++
	}
	return res
}

func (res whipResult) verdict() string {
	switch {
	case res.deleted > 0:
		return "AN OLD TOKEN BRINGS A DELETED ROOM BACK over WHIP"
	case res.never > 0:
		return "A TOKEN MAKES A ROOM THAT NEVER WAS over WHIP"
	case res.known == 0:
		return "NOT MEASURED"
	case res.known < res.asked:
		return fmt.Sprintf("NOT SHOWN: only %d of %d say something", res.known, res.asked)
	}
	return "refused every time, and no room made"
}

func (res whipResult) line() string {
	return fmt.Sprintf("rooms made by the request: %d of %d for a name that never was, %d of %d for a deleted room; %s",
		res.never, res.asked, res.deleted, res.asked, res.verdict())
}

// foundWhip is whether the row on purpose, with automatic creation on, made a room
// every time, so that this would be seen in the other one.
func foundWhip(asked int, all []whipped) (bool, string) {
	res, n := judgeWhip(asked, all), 0
	for _, w := range all {
		if w.err == nil && w.never.verdict == letIn && w.never.listed && w.deleted.verdict == letIn && w.deleted.listed {
			n++
		}
	}
	if asked > 0 && n == asked && res.known == asked {
		return true, "found every time: both requests made a room, and LiveKit lists it"
	}
	return false, fmt.Sprintf("NOT FOUND as it should be, so the other row proves nothing: rooms made in %d of %d", n, asked)
}

func (r *run) measureWhip() error {
	r.say("")
	r.say("== 14: does a token make a room over WHIP? (issue #3424) ==")
	r.say("%d times for each setting: POST %s with a publisher's token for a name that never was, for a room that exists (it must be let in), and with that token again once the room is deleted.", r.reps, whipPath)
	r.say("Not covered: a request at the moment of the deletion; a publisher that sends media.")
	var table, failed []string
	for _, set := range []settings{production, {relayed: true, ownTimes: true, autoCreate: true}} {
		if err := r.serve(set); err != nil {
			return err
		}
		r.say("")
		r.say("-- %s --", set.onOff())
		var all []whipped
		for range r.reps {
			w := r.whipOnce()
			if stopCtx.Err() != nil && !w.deleted.made() {
				break
			}
			all = append(all, w)
			note := map[string]any{"creation": set.autoCreate}
			for what, p := range map[string]published{"never": w.never, "exists": w.exists, "deleted": w.deleted} {
				note[what] = map[string]any{"status": p.status, "says": p.says, "listed": p.listed, "others": p.others}
			}
			if w.err != nil {
				note["error"] = w.err.Error()
			}
			r.note("whip", note)
		}
		r.sayWhip(all)
		res := judgeWhip(r.reps, all)
		line := res.line()
		if set.autoCreate {
			ok, found := foundWhip(r.reps, all)
			if line = "on purpose: " + found; !ok {
				failed = append(failed, line)
			}
		} else {
			if res.never+res.deleted > 0 {
				r.crossed = append(r.crossed, "SOMEBODY MADE A ROOM WITH A TOKEN ALONE: "+line)
			}
			if res.known < r.reps {
				failed = append(failed, line)
			}
		}
		table = append(table, set.onOff()+": "+line)
		if stopCtx.Err() != nil {
			return errInterrupted
		}
	}
	r.say("")
	for _, line := range table {
		r.say("%s", line)
	}
	if len(failed) > 0 {
		return errors.New(strings.Join(failed, "; "))
	}
	return nil
}

func (r *run) sayWhip(all []whipped) {
	for _, row := range []struct {
		what string
		of   func(whipped) published
	}{
		{"a name that never was", func(w whipped) published { return w.never }},
		{"control, a room that exists", func(w whipped) published { return w.exists }},
		{"the same token once the room was deleted", func(w whipped) published { return w.deleted }},
	} {
		var answers, others []string
		listed := 0
		for _, w := range all {
			if w.err != nil {
				continue
			}
			p := row.of(w)
			answers = append(answers, strings.TrimSpace(fmt.Sprintf("%d %s", p.status, p.says)))
			others = append(others, string(p.others))
			if p.listed {
				listed++
			}
		}
		r.say("  %s: %s; LiveKit lists the room afterwards in %d of %d; somebody else's token for it on /rtc is then: %s", row.what, tally(answers), listed, len(answers), tally(others))
	}
	if unknown := judgeWhip(len(all), all).unknown; len(unknown) > 0 {
		r.say("  what went wrong: %s", tally(unknown))
	}
}

// whipOnce asks everything about two new names.
func (r *run) whipOnce() (w whipped) {
	ctx, cancel := context.WithTimeout(stopCtx, 30*time.Second)
	defer cancel()
	// ask makes the request and looks what there is a while later.
	ask := func(name, tok string) (p published, err error) {
		if p.status, p.says, err = r.publish(ctx, tok); err != nil {
			return published{verdict: noAnswer}, err
		}
		if p.verdict = readWhip(p.status, p.says); p.verdict == letIn {
			p.says = "" // an answer in SDP
		}
		if err = pause(200 * time.Millisecond); err != nil {
			return p, err
		}
		if p.listed, err = r.listsRoom(ctx, name); err != nil {
			return p, err
		}
		other, err := r.token("other", name)
		if err != nil {
			return p, err
		}
		p.others, err = r.validate(ctx, other)
		return p, err
	}

	name, err := r.newRoom(false)
	if err != nil {
		return whipped{err: err}
	}
	defer r.deleteRoom(name)
	tok, err := r.token("publisher", name)
	if err != nil {
		return whipped{err: err}
	}
	if w.never, w.err = ask(name, tok); w.err != nil {
		return w
	}

	if name, w.err = r.newRoom(true); w.err != nil {
		return w
	}
	defer r.deleteRoom(name)
	if tok, w.err = r.token("publisher", name); w.err != nil {
		return w
	}
	if w.exists, w.err = ask(name, tok); w.err != nil {
		return w
	}
	if _, _, w.err = r.delete(name); w.err != nil {
		return w
	}
	there, err := r.listsRoom(ctx, name)
	if err == nil && there {
		err = errors.New("the deleted room is still in LiveKit's list")
	}
	if w.err = err; w.err != nil {
		return w
	}
	w.deleted, w.err = ask(name, tok)
	return w
}

// publish sends the offer with this token.
func (r *run) publish(ctx context.Context, tok string) (status int, text string, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.srv.apiURL+whipPath, strings.NewReader(whipOffer))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/sdp")
	resp, err := askClient.Do(req) // #nosec G107 G704 -- the container this run started
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	return resp.StatusCode, strings.TrimSpace(string(body)), err
}
