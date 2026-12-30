package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// TestNamesParticipant: an lk log line names a member only under a key that
// names a participant, with the member's identity as the whole value. The
// lines are lk v2.19.0's, as a run of the check captured them.
func TestNamesParticipant(t *testing.T) {
	const prefix = "2026-01-01T00:00:00.000Z\tINFO\tlk\t"
	for _, tc := range []struct {
		name string
		line string
		want bool
	}{
		{"a room name ending in p5", prefix + `lk/room.go:984	connected to room	{"room": "conch-2cgyc7lizkmiv3z2c5oyi2tqp5"}`, false},
		{"a room name ending in p5 and a quote", prefix + `lk/room.go:984	connected to room	{"room": "p5"}`, false},
		{"participant connected", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_crg2eCg8DAuE", "participant": "p5"}`, true},
		{"track subscribed", prefix + `v2@v2.19.0/remoteparticipant.go:122	track subscribed	{"participant": "p5", "trackID": "TR_AMLFHibASgJqYp", "kind": "audio"}`, true},
		{"another member", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_crg2eCg8DAuE", "participant": "p6"}`, false},
		{"a longer identity", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_crg2eCg8DAuE", "participant": "p55"}`, false},
		{"a SID that ends in p5", prefix + `room.go:1024	could not find participant, deferring track update	{"participantID": "PA_crg2eCg8DAp5"}`, false},
		{"a track id that ends in p5", prefix + `lk/room.go:895	track subscribed	{"kind": "audio", "trackID": "TR_AMLFHibASgJqp5", "source": "MICROPHONE", "participant": "p6"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := namesParticipant(tc.line, 5); got != tc.want {
				t.Errorf("namesParticipant(line, 5) = %v, want %v\nline: %s", got, tc.want, tc.line)
			}
		})
	}
}

// TestNamesSID: an lk log line names a participant by SID only with the SID
// as a whole JSON string value. The lines are lk v2.19.0's, as a run of the
// check captured them.
func TestNamesSID(t *testing.T) {
	const (
		prefix = "2026-01-01T00:00:00.000Z\tINFO\tlk\t"
		sid    = "PA_VU7QtJsbjHJE"
	)
	for _, tc := range []struct {
		name string
		line string
		sid  string
		want bool
	}{
		{"participant connected", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_VU7QtJsbjHJE", "participant": "p5"}`, sid, true},
		{"deferring a track update", prefix + `room.go:1024	could not find participant, deferring track update	{"participantID": "PA_VU7QtJsbjHJE"}`, sid, true},
		{"under a key not seen yet", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantSid": "PA_VU7QtJsbjHJE", "participant": "p5"}`, sid, true},
		{"a different SID", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_wW6imzTmCvfS", "participant": "p6"}`, sid, false},
		{"a SID that only shares a suffix", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_wW6QtJsbjHJE", "participant": "p6"}`, sid, false},
		{"the SID as the end of a longer value", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_xPA_VU7QtJsbjHJE", "participant": "p6"}`, sid, false},
		{"the SID as the start of a longer value", prefix + `lk/room.go:866	participant connected	{"kind": 0, "participantID": "PA_VU7QtJsbjHJE0", "participant": "p6"}`, sid, false},
		{"a track subscribed line", prefix + `lk/room.go:895	track subscribed	{"kind": "audio", "trackID": "TR_AMdnfGyHrdLtvW", "source": "MICROPHONE", "participant": "p5"}`, sid, false},
		{"no SID to look for", prefix + `room.go:1024	could not find participant, deferring track update	{"participantID": ""}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := namesSID(tc.line, tc.sid); got != tc.want {
				t.Errorf("namesSID(line, %q) = %v, want %v\nline: %s", tc.sid, got, tc.want, tc.line)
			}
		})
	}
}

// TestAwaitVerdict: a mismatched track's lk having exited is not a verdict.
// A row that a read begun too early did not have is waited for (issues #2909
// and #3177), and with neither a row nor LiveKit's refusal the wait fails.
func TestAwaitVerdict(t *testing.T) {
	const never = 1 << 30
	for _, tc := range []struct {
		name    string
		refused bool
		// rowsFrom is the read from which on the trail holds n rows.
		rowsFrom, n int
		readErr     error // what every read before rowsFrom answers
		within      time.Duration
		want        int
		wantErr     string
	}{
		{name: "the row is there at once", rowsFrom: 1, n: 1, within: time.Minute, want: 1},
		{name: "the row comes after a read without it", rowsFrom: 3, n: 1, within: time.Minute, want: 1},
		{name: "LiveKit refused the track", refused: true, rowsFrom: never, within: time.Minute, want: 0},
		{name: "a row counts even when lk logged a refusal", refused: true, rowsFrom: 1, n: 1, within: time.Minute, want: 1},
		{name: "a read that failed is asked again", rowsFrom: 3, n: 1, readErr: errors.New("connection reset"), within: time.Minute, want: 1},
		{name: "every row is counted", rowsFrom: 1, n: 2, within: time.Minute, want: 2},
		{name: "no verdict", rowsFrom: never, within: 50 * time.Millisecond, wantErr: "no such row, and lk did not log that LiveKit refused the track"},
		{name: "a refusal does not hide a trail that cannot be read", refused: true, rowsFrom: never, readErr: errors.New("connection reset"), within: 50 * time.Millisecond, wantErr: "the audit trail could not be read: connection reset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			got, err := awaitVerdict("a sound", "track_source=camera track_type=audio", tc.within, tc.refused, func() (int, error) {
				reads++
				if reads < tc.rowsFrom {
					return 0, tc.readErr
				}
				return tc.n, nil
			})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one saying %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("rows = %d, want %d", got, tc.want)
			}
		})
	}
}
