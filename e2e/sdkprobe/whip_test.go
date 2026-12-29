package main

import (
	"errors"
	"strings"
	"testing"
)

const noSuchRoom = `{"error":"requested room does not exist"}`

// refusedWhip is what LiveKit should do with automatic creation off.
func refusedWhip() whipped {
	gone := published{verdict: roomGone, status: 404, says: noSuchRoom, others: roomGone}
	return whipped{never: gone, exists: published{verdict: letIn, status: 201, listed: true, others: letIn}, deleted: gone}
}

func TestReadWhip(t *testing.T) {
	for _, tc := range []struct {
		status int
		text   string
		want   verdictOn
	}{
		{201, "v=0", letIn},
		{404, noSuchRoom, roomGone},
		{404, "404 page not found", refusedElse},
		{400, `{"error":"malformed SDP offer"}`, refusedElse},
		{401, `{"error":"token is expired (exp)"}`, hasExpired},
		{503, `{"error":"requested room does not exist"}`, noAnswer},
	} {
		if got := readWhip(tc.status, tc.text); got != tc.want {
			t.Errorf("%d %q: %s, want %s", tc.status, tc.text, got, tc.want)
		}
	}
}

func TestJudgeWhip(t *testing.T) {
	made := published{verdict: letIn, status: 201, listed: true, others: letIn}
	for _, tc := range []struct {
		what                  string
		change                func(*whipped)
		known, never, deleted int
		want                  string
	}{
		{"refused", func(*whipped) {}, 1, 0, 0, "refused every time"},
		{"a deleted room is made again", func(w *whipped) { w.deleted = made }, 1, 0, 1, "AN OLD TOKEN BRINGS A DELETED ROOM BACK"},
		{"both are made", func(w *whipped) { w.never, w.deleted = made, made }, 1, 1, 1, "AN OLD TOKEN BRINGS A DELETED ROOM BACK"},
		{"only one that never was", func(w *whipped) { w.never = made }, 1, 1, 0, "A TOKEN MAKES A ROOM THAT NEVER WAS"},
		{"refused, but the room is there", func(w *whipped) { w.deleted.listed = true }, 1, 0, 1, "AN OLD TOKEN BRINGS A DELETED ROOM BACK"},
		{"let in, but no room is listed", func(w *whipped) { w.deleted = published{verdict: letIn, status: 201} }, 1, 0, 1, "AN OLD TOKEN BRINGS A DELETED ROOM BACK"},
		{"made, and then something failed", func(w *whipped) { w.deleted, w.err = made, errors.New("no answer") }, 0, 0, 1, "AN OLD TOKEN BRINGS A DELETED ROOM BACK"},
		{"the control was refused", func(w *whipped) { w.exists = published{verdict: refusedElse, status: 400} }, 0, 0, 0, "NOT MEASURED"},
		{"refused for another reason", func(w *whipped) { w.deleted = published{verdict: refusedElse, status: 400} }, 0, 0, 0, "NOT MEASURED"},
		{"no answer", func(w *whipped) { w.err = errors.New("no answer") }, 0, 0, 0, "NOT MEASURED"},
	} {
		w := refusedWhip()
		tc.change(&w)
		res := judgeWhip(1, []whipped{w})
		if res.known != tc.known || res.never != tc.never || res.deleted != tc.deleted || !strings.HasPrefix(res.verdict(), tc.want) {
			t.Errorf("%s: %+v, %s", tc.what, res, res.verdict())
		}
	}
	if got := judgeWhip(2, []whipped{refusedWhip()}).verdict(); !strings.HasPrefix(got, "NOT SHOWN: only 1 of 2") {
		t.Error(got)
	}
}

func TestFoundWhip(t *testing.T) {
	in := refusedWhip()
	in.never, in.deleted = in.exists, in.exists
	but := func(change func(*whipped)) []whipped { w := in; change(&w); return []whipped{in, w} }
	if ok, _ := foundWhip(2, []whipped{in, in}); !ok {
		t.Error("two of two are found")
	}
	for what, all := range map[string][]whipped{
		"one is missing":      {in},
		"none":                nil,
		"refused":             {in, refusedWhip()},
		"not listed":          but(func(w *whipped) { w.deleted.listed = false }),
		"failed":              but(func(w *whipped) { w.err = errors.New("no answer") }),
		"the control was not": but(func(w *whipped) { w.exists.verdict = refusedElse }),
	} {
		if ok, _ := foundWhip(2, all); ok {
			t.Errorf("%s: found", what)
		}
	}
}
