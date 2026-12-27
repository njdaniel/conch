package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReturnVerdict(t *testing.T) {
	good := func() returnResult {
		res := returnResult{rooms: 25, wantRooms: 25, tried: 30 * time.Minute, wantTried: 30 * time.Minute}
		for _, m := range allMeans {
			res.attempts = append(res.attempts, attempt{means: m, verdict: roomGone, proven: true, control: true})
		}
		return res
	}
	for _, tc := range []struct {
		what     string
		change   func(*returnResult)
		want     string
		cameBack bool
	}{
		{"everything refused", func(*returnResult) {}, "target met", false},
		{"one got in", func(r *returnResult) { r.attempts[2].verdict = letIn }, "TARGET MISSED", true},
		{"one got in, with nothing proven", func(r *returnResult) { r.attempts[0] = attempt{means: joinFirst, verdict: letIn} }, "TARGET MISSED", true},
		{"a packet for a deleted room", func(r *returnResult) { r.packets = 1 }, "TARGET MISSED", true},
		{"a packet to one who seemed refused", func(r *returnResult) { r.attempts[0].packets = 1 }, "TARGET MISSED", true},
		{"one had expired", func(r *returnResult) { r.attempts[1].verdict = hasExpired }, "NOT SHOWN: 1 of 4", false},
		{"one was told to leave", func(r *returnResult) { r.attempts[1].verdict = toldToLeave }, "NOT SHOWN: 1 of 4", false},
		{"one was refused for another reason", func(r *returnResult) { r.attempts[1].verdict = refusedElse }, "NOT SHOWN: 1 of 4", false},
		{"one had no answer", func(r *returnResult) { r.attempts[1].verdict = noAnswer }, "NOT SHOWN: 1 of 4", false},
		{"a token was never good", func(r *returnResult) { r.attempts[1].proven = false }, "NOT SHOWN: 1 of 4", false},
		{"no control", func(r *returnResult) { r.attempts[1].control = false }, "NOT SHOWN: 1 of 4", false},
		{"one way was not tried", func(r *returnResult) { r.attempts = r.attempts[:3] }, "NOT MEASURED: nobody tried by asking to reconnect with a token that LiveKit sent", false},
		{"nothing was tried", func(r *returnResult) { r.attempts = nil }, "NOT MEASURED", false},
		{"a room is missing", func(r *returnResult) { r.rooms = 24 }, "NOT SHOWN: 24 of 25 rooms", false},
		{"not long enough", func(r *returnResult) { r.tried = 29 * time.Minute }, "NOT SHOWN: tried for 29m0s of 30m0s", false},
		{"packets that are nobody's", func(r *returnResult) { r.unclaimed = 1 }, "NOT SHOWN: not every packet", false},
		{"more claimed than sent", func(r *returnResult) { r.unclaimed = -1 }, "NOT SHOWN: not every packet", false},
		{"a connection that was not seen", func(r *returnResult) { r.unseen = 1 }, "NOT SHOWN: not every packet", false},
	} {
		res := good()
		tc.change(&res)
		if got := res.verdict(); !strings.HasPrefix(got, tc.want) || res.cameBack() != tc.cameBack {
			t.Errorf("%s: %s, came back %v", tc.what, got, res.cameBack())
		}
	}
}

// Beside the target met stands what the row says nothing about.
func TestReturnScope(t *testing.T) {
	res := returnResult{attempts: []attempt{
		{room: 1, after: 1700 * time.Millisecond}, {room: 1, after: 9 * time.Second}, {room: 2, after: 9 * time.Second}, {room: 2, after: 2 * time.Second},
	}}
	if got, want := res.scope(), "(the first attempt on each room came 1.70 to 2.00 s after its deletion, and no join was under way when it was deleted)"; got != want {
		t.Errorf("%s", got)
	}
}

func TestFoundReturns(t *testing.T) {
	back := attempt{means: joinFirst, verdict: letIn, packets: enoughSound}
	five := slices.Repeat([]attempt{back}, returnsOnPurpose)
	if ok, _ := foundReturns(five); !ok {
		t.Error("five of five are found")
	}
	if ok, _ := foundReturns(five[1:]); ok {
		t.Error("one is missing")
	}
	for _, not := range []attempt{{verdict: letIn, packets: enoughSound - 1}, {verdict: roomGone, packets: enoughSound}} {
		if ok, _ := foundReturns(append(slices.Clone(five[1:]), not)); ok {
			t.Errorf("found with %+v", not)
		}
	}
}

func TestMeansOf(t *testing.T) {
	got := []means{meansOf("first", false), meansOf("refreshed=0", false), meansOf("first", true), meansOf("refreshed=2", true)}
	if !slices.Equal(got, allMeans) {
		t.Errorf("%q", got)
	}
}

// Tokens have to outlive the attempts, or a refusal would only say that they had
// not.
func TestTokensOutliveTheAttempts(t *testing.T) {
	r := &run{returnFor: fullLength}
	if left := r.longLife() - r.returnFor - secondRefresh; left < 30*time.Minute {
		t.Errorf("%s left", left)
	}
}
