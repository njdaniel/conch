package main

import (
	"math"
	"testing"
)

func TestReadAnswer(t *testing.T) {
	for _, tc := range []struct {
		status int
		text   string
		want   verdictOn
	}{
		{200, "success", letIn},
		{404, "requested room does not exist", roomGone},
		{404, "404 page not found", refusedElse},
		{401, "invalid token: go-jose/go-jose/jwt: validation failed, token is expired (exp)", hasExpired},
		{401, "invalid authorization token", refusedElse},
		{403, "", refusedElse},
		{500, "requested room does not exist", noAnswer},
		{503, "", noAnswer},
		{0, "", noAnswer},
	} {
		if got := readAnswer(tc.status, tc.text); got != tc.want {
			t.Errorf("%d %q: %s, want %s", tc.status, tc.text, got, tc.want)
		}
	}
}

func TestReadRefusal(t *testing.T) {
	for text, want := range map[string]verdictOn{
		"engine: signal failure: client error: 404 Not Found - requested room does not exist": roomGone,
		"engine: signal failure: client error: 401 Unauthorized - token is expired (exp)":     hasExpired,
		"engine: signal failure: client error: 403 Forbidden - no":                            refusedElse,
		"engine: signal failure: ws failure: IO error: Connection refused (os error 111)":     noAnswer,
		"wait_pc_connection timed out": noAnswer,
		"":                             noAnswer,
	} {
		if got := readRefusal(text); got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

func TestReadAsked(t *testing.T) {
	for _, tc := range []struct {
		what   string
		fields map[string]any
		want   verdictOn
	}{
		{"back in the place it had", map[string]any{"status": 101.0, "says": "reconnect"}, letIn},
		{"in anew", map[string]any{"status": 101.0, "says": "join"}, letIn},
		{"told to go", map[string]any{"status": 101.0, "says": "leave"}, toldToLeave},
		{"something else first", map[string]any{"status": 101.0, "says": "field 3"}, noAnswer},
		{"no such room", map[string]any{"status": 404.0, "says": "requested room does not exist"}, roomGone},
		{"out of time", map[string]any{"status": 401.0, "says": "token is expired (exp)"}, hasExpired},
		{"no answer", map[string]any{"error": "no answer in time"}, noAnswer},
	} {
		if got := readAsked(event{Fields: tc.fields}); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
		}
	}
}

func TestReadAgain(t *testing.T) {
	in := func(room float64, ev string, more ...string) event {
		e := event{Ev: ev, Fields: map[string]any{"room": room}}
		if len(more) > 0 {
			e.Fields["error"] = more[0]
		}
		return e
	}
	gone := "engine: signal failure: client error: 404 Not Found - requested room does not exist"
	for _, tc := range []struct {
		what   string
		events []event
		want   verdictOn
	}{
		{"refused", []event{in(0, "connect_call"), in(0, "connect_failed", gone), in(0, "room_over")}, roomGone},
		{"in", []event{in(0, "connect_call"), in(0, "connected"), in(0, "room_joined")}, letIn},
		{"in and put out at once is in", []event{in(0, "connected"), in(0, "room_over")}, letIn},
		{"another room's news", []event{in(1, "connected")}, noAnswer},
		{"nothing", nil, noAnswer},
	} {
		if got, _ := readAgain(tc.events, 0); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
		}
	}
}

func TestSignalMessage(t *testing.T) {
	for _, tc := range []struct {
		data []byte
		want uint64
	}{
		{[]byte{0x0a, 0x00}, messageJoin},
		{[]byte{0x42, 0x02, 0x10, 0x01}, messageLeave},
		{[]byte{0x82, 0x01, 0x01, 'x'}, 16}, // a new token
		{nil, 0},
		{[]byte{0xff}, 0},
	} {
		if got := signalMessage(tc.data); got != tc.want {
			t.Errorf("%x: %d, want %d", tc.data, got, tc.want)
		}
	}
}

func TestAutocreateVerdict(t *testing.T) {
	off := asking{missing: [2]int{404, 404}, joined: roomGone, exists: [2]int{200, 200}, listed: true, gone: [2]int{404, 404}}
	on := asking{missing: [2]int{200, 200}, joined: letIn, madeByJoin: true, exists: [2]int{200, 200}, listed: true, gone: [2]int{200, 200}}
	but := func(a asking, change func(*asking)) asking { change(&a); return a }
	broken := asking{err: errNotDeleted}
	for _, tc := range []struct {
		what  string
		asked int
		all   []asking
		on    bool
		want  string
	}{
		{"off", 2, []asking{off, off}, false, "as expected"},
		{"on", 1, []asking{on}, true, "as expected"},
		{"off, but it is on", 1, []asking{on}, false, "NOT AS EXPECTED"},
		{"on, but it is off", 1, []asking{off}, true, "NOT AS EXPECTED"},
		{"one of the two paths", 1, []asking{but(off, func(a *asking) { a.missing[1] = 200 })}, false, "NOT AS EXPECTED"},
		{"asking makes the room", 1, []asking{but(on, func(a *asking) { a.madeByAsk = true })}, true, "NOT AS EXPECTED"},
		{"asking makes a deleted room", 1, []asking{but(on, func(a *asking) { a.listedAgain = true })}, true, "NOT AS EXPECTED"},
		{"the token is no good anyway", 1, []asking{but(off, func(a *asking) { a.exists = [2]int{401, 401} })}, false, "NOT AS EXPECTED"},
		{"a room that exists is not seen", 1, []asking{but(off, func(a *asking) { a.listed = false })}, false, "NOT AS EXPECTED"},
		{"joining makes none though it should", 1, []asking{but(on, func(a *asking) { a.madeByJoin = false })}, true, "NOT AS EXPECTED"},
		{"one was not made", 2, []asking{off}, false, "NOT SHOWN: not every name was asked about"},
		{"one failed", 2, []asking{off, broken}, false, "NOT SHOWN: not every name was asked about"},
		{"one failed and one is wrong", 2, []asking{on, broken}, false, "NOT AS EXPECTED"},
		{"all failed", 1, []asking{broken}, false, "NOT MEASURED"},
	} {
		if _, got := autocreateVerdict(tc.asked, tc.all, tc.on); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.what, got, tc.want)
		}
	}
}

// What a probe writes is searched for tokens that only it knows.
func TestTokenShape(t *testing.T) {
	r := &run{secrets: map[string]string{}}
	for text, want := range map[string]bool{
		`{"error":"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9"}`: true,
		`{"x":"a.eyJleHAiOjE3OTgyOTA0MzJ9.b"}`:             true,
		`{"ice_names":["eyJ1"],"ev":"connection"}`:         false,
		`{"ev":"token_refreshed","number":0}`:              false,
	} {
		if _, got := r.leak(text); got != want {
			t.Errorf("%s: %v, want %v", text, got, want)
		}
	}
}

func TestSelectionByName(t *testing.T) {
	all, err := selection("")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"autocreate", "cutoff", "return", "race"} {
		if all[name] {
			t.Errorf("%s runs without being named", name)
		}
		if one, err := selection(name); err != nil || !one[name] || len(one) != 1 {
			t.Errorf("-only %s: %v, %v", name, one, err)
		}
	}
	for _, name := range measurements {
		if !all[name] {
			t.Errorf("%s no longer runs by default", name)
		}
	}
}

func TestEventWithoutStatus(t *testing.T) {
	if got := (event{Fields: map[string]any{}}).num("status"); !math.IsNaN(got) {
		t.Errorf("no status is %v: readAsked would take it for an answer", got)
	}
}
