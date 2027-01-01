package server

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Tests of issue #3876: a moderator's stop of a share, or of a camera, that the
// room's rotation ended and that its owner hasn't taken on in the next room yet.

// rotatedKind is what the two have in common, for ann in ops.
type rotatedKind struct {
	name   string
	path   string
	window time.Duration
	stale  string
	// start starts ann's and returns its name; adopt is the claim that names it.
	start func(t *testing.T, f *presenceFixture) schema.Timestamp
	adopt func(t *testing.T, f *presenceFixture, name schema.Timestamp) wireResult
	rows  func(f *presenceFixture, t *testing.T) []string
	// ended is the reason ann's own presence gives, or "" with no end.
	ended   func(t *testing.T, f *presenceFixture) string
	granted func(t *testing.T, f *presenceFixture, room string) bool
	// the rows of a start, of the rotation's end, and of an adoption.
	started, rotated, adopted string
}

func rotatedKinds() []rotatedKind {
	return []rotatedKind{
		{
			name: "share", path: "/v1/channels/ops/voice/share", window: voiceShareAdoptWindow, stale: schema.ErrorCodeVoiceShareStale,
			start: func(t *testing.T, f *presenceFixture) schema.Timestamp { return f.mustClaim(t, "ann").StartedAt },
			adopt: func(t *testing.T, f *presenceFixture, name schema.Timestamp) wireResult {
				return f.claimShareBody(t, "ann", namedBody(t, name))
			},
			rows: (*presenceFixture).shareRows,
			ended: func(t *testing.T, f *presenceFixture) string {
				if _, doc := f.presenceAs(t, "ann"); doc.ShareEnded != nil {
					return string(doc.ShareEnded.Reason)
				}
				return ""
			},
			granted: func(t *testing.T, f *presenceFixture, room string) bool { return f.granted(t, room, "ann") },
			started: "ann started audio=true", rotated: "ann stopped principal=ann reason=rotated", adopted: "ann started audio=true quality=1080p/30",
		},
		{
			name: "camera", path: "/v1/channels/ops/voice/camera", window: voiceCameraAdoptWindow, stale: schema.ErrorCodeVoiceCameraStale,
			start: func(t *testing.T, f *presenceFixture) schema.Timestamp { return f.mustCamera(t, "ann", "").StartedAt },
			adopt: func(t *testing.T, f *presenceFixture, name schema.Timestamp) wireResult {
				return f.camera(t, http.MethodPost, "ann", "ops", named(schema.VoiceCameraV1{StartedAt: name}))
			},
			rows: (*presenceFixture).cameraRows,
			ended: func(t *testing.T, f *presenceFixture) string {
				if e := f.snapAs(t, f.ops, "ann").CameraEnded; e != nil {
					return string(e.Reason)
				}
				return ""
			},
			granted: func(_ *testing.T, f *presenceFixture, room string) bool { return f.camGranted(room, "ann") },
			started: "ann started", rotated: "system stopped principal=ann reason=rotated", adopted: "ann started",
		},
	}
}

// stop is the stop of ann's by the holder of tok, and its status.
func (k rotatedKind) stop(t *testing.T, f *presenceFixture, tok string) int {
	t.Helper()
	return f.callREST(t, http.MethodDelete, fmt.Sprintf("%s?principal=%d", k.path, f.ids["ann"]), tok, "").status
}

// release is ann's own release of the one she names, and its status.
func (k rotatedKind) release(t *testing.T, f *presenceFixture, name schema.Timestamp) int {
	t.Helper()
	return f.callREST(t, http.MethodDelete, k.path+"?"+named(schema.VoiceCameraV1{StartedAt: name}), f.tokens["ann"], "").status
}

const (
	stoppedByRoot      = "root stopped principal=ann reason=operator"
	stoppedAfterRotate = stoppedByRoot + " after=rotated"
)

// rotateOnly retires ops' room as the server does, and leaves the channel with
// none until somebody asks for a session.
func (f *presenceFixture) rotateOnly(t *testing.T) {
	t.Helper()
	old, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.rotateInStoreOnly(t)
	f.srv.voice.retireRoom(context.Background(), old)
}

// nextRoom is ops' room after rotateOnly, with ann connected to it.
func (f *presenceFixture) nextRoom(t *testing.T) string {
	t.Helper()
	next := decodeSession(t, f.session(t, "ann", "ops")).Rooms[0].Room
	f.lk.setRoom(next, fakeParticipant{identity: f.identity("ann"), joinedMs: 20_000})
	return next
}

// TestVoiceStopBetweenRotationAndAdoption: a moderator's stop in that gap ends
// it for good. Every step happens to a share and to a camera of ann's that
// rotation ended; then she claims it by name.
func TestVoiceStopBetweenRotationAndAdoption(t *testing.T) {
	type step func(t *testing.T, f *presenceFixture, k rotatedKind, name schema.Timestamp)
	want := func(status int, tok func(f *presenceFixture) string) step {
		return func(t *testing.T, f *presenceFixture, k rotatedKind, _ schema.Timestamp) {
			if got := k.stop(t, f, tok(f)); got != status {
				t.Fatalf("the stop answered %d, want %d", got, status)
			}
		}
	}
	root := want(http.StatusNoContent, func(f *presenceFixture) string { return f.rootTok })
	member := want(http.StatusForbidden, func(f *presenceFixture) string { return f.tokens["ann2"] })
	own := func(t *testing.T, f *presenceFixture, k rotatedKind, name schema.Timestamp) {
		if got := k.release(t, f, name); got != http.StatusConflict {
			t.Fatalf("her release of what has ended answered %d, want 409", got)
		}
	}
	late := func(t *testing.T, f *presenceFixture, k rotatedKind, _ schema.Timestamp) {
		f.at(1_000 + int(k.window/time.Millisecond))
	}
	room := func(t *testing.T, f *presenceFixture, _ rotatedKind, _ schema.Timestamp) { f.nextRoom(t) }
	tests := []struct {
		name  string
		steps []step
		// the rows after the rotation's, the reason ann's presence gives, and
		// whether her claim then goes on.
		rows      []string
		ended     string
		continues bool
	}{
		{"before the next room", []step{root}, []string{stoppedAfterRotate}, "operator", false},
		{"in the next room", []step{room, root}, []string{stoppedAfterRotate}, "operator", false},
		{"twice", []step{root, room, root}, []string{stoppedAfterRotate}, "operator", false},
		{"then her own release", []step{root, own}, []string{stoppedAfterRotate}, "operator", false},
		{"after her own release", []step{own, root}, []string{stoppedAfterRotate}, "operator", false},
		{"by somebody without the right", []step{member, room, member}, nil, "rotated", true},
		{"too late to be taken on", []step{late, root}, nil, "rotated", false},
		{"nobody", nil, nil, "rotated", true},
	}
	for _, k := range rotatedKinds() {
		for _, tt := range tests {
			t.Run(k.name+"/"+tt.name, func(t *testing.T) {
				f, _ := newCameraFixture(t)
				f.at(1_000)
				name := k.start(t, f)
				f.rotateOnly(t)
				f.at(1_500)
				for _, s := range tt.steps {
					s(t, f, k, name)
				}
				if got := k.ended(t, f); got != tt.ended {
					t.Errorf("her presence says %q ended it, want %q", got, tt.ended)
				}
				next := f.nextRoom(t)
				rows := append([]string{k.started, k.rotated}, tt.rows...)
				res := k.adopt(t, f, name)
				if tt.continues {
					rows = append(rows, k.adopted)
					if res.status != http.StatusOK || !k.granted(t, f, next) {
						t.Errorf("her claim: %d %s, want it granted", res.status, res.body)
					}
				} else if res.status != http.StatusConflict || errCode(t, res.body) != k.stale || k.granted(t, f, next) {
					t.Errorf("her claim: %d %s, want 409 %s and nothing granted", res.status, res.body, k.stale)
				}
				if got := k.rows(f, t); !slices.Equal(got, rows) {
					t.Errorf("rows %q, want %q", got, rows)
				}
			})
		}
		t.Run(k.name+"/after she stopped it herself", func(t *testing.T) {
			f, _ := newCameraFixture(t)
			f.at(1_000)
			if got := k.release(t, f, k.start(t, f)); got != http.StatusNoContent {
				t.Fatalf("her release: %d", got)
			}
			f.rotateOnly(t)
			rows := k.rows(f, t)
			if got := k.stop(t, f, f.rootTok); got != http.StatusNoContent {
				t.Errorf("a stop with nothing to stop: %d, want 204", got)
			}
			if got := k.rows(f, t); !slices.Equal(got, rows) {
				t.Errorf("rows %q, want none added to %q", got, rows)
			}
			if got := k.ended(t, f); got != "self" {
				t.Errorf("her presence says %q ended it, want self", got)
			}
		})
		t.Run(k.name+"/then started anew by her", func(t *testing.T) {
			f, _ := newCameraFixture(t)
			f.at(1_000)
			k.start(t, f)
			f.rotateOnly(t)
			f.nextRoom(t)
			k.stop(t, f, f.rootTok)
			f.at(2_000)
			k.start(t, f)
			if got := k.stop(t, f, f.rootTok); got != http.StatusNoContent {
				t.Errorf("the stop of the new one: %d, want 204", got)
			}
			if got, want := k.rows(f, t), []string{k.started, k.rotated, stoppedAfterRotate, k.started, stoppedByRoot}; !slices.Equal(got, want) {
				t.Errorf("rows %q, want %q", got, want)
			}
		})
	}
}

// TestVoiceStopDuringAdoption: a moderator's stop while the adoption is under
// way. Whichever is first, it is over after the stop has answered, with one row
// of the stop, and the claim that names it is refused.
func TestVoiceStopDuringAdoption(t *testing.T) {
	// The adoption had started when its room was renewed: that is another end by
	// rotation, and the stop follows it.
	renewed := func(k rotatedKind) []string { return []string{k.adopted, k.rotated, stoppedAfterRotate} }
	tests := []struct {
		name string
		// at holds the claim at a seam: before it has read the record
		// ("claimed"), or once it has been granted ("granted"), where the stop
		// has to wait for it.
		at string
		// undone makes the held claim fail: the room turned over under it.
		undone bool
		// forgotten is a rotation of the next room while the claim is held.
		forgotten bool
		rows      func(k rotatedKind) []string
	}{
		{"before it has read the record", "claimed", false, false, func(rotatedKind) []string { return []string{stoppedAfterRotate} }},
		{"once it is granted", "granted", false, false, func(k rotatedKind) []string { return []string{k.adopted, stoppedByRoot} }},
		{"and the room is renewed under it", "granted", true, false, renewed},
		{"and the room is renewed and forgotten under it", "granted", true, true, renewed},
	}
	for _, k := range rotatedKinds() {
		for _, tt := range tests {
			t.Run(k.name+"/"+tt.name, func(t *testing.T) {
				f, _ := newCameraFixture(t)
				f.at(1_000)
				name := k.start(t, f)
				f.rotateOnly(t)
				next := f.nextRoom(t)
				f.at(1_500)
				held, proceed := make(chan struct{}), make(chan struct{})
				if tt.at == "claimed" {
					f.srv.voice.claimSeam = func(at string) {
						if at == "claimed" {
							close(held)
							<-proceed
						}
					}
				} else {
					f.srv.voice.liveReadSeam = func(context.Context, int64) (bool, error) {
						close(held)
						<-proceed
						return !tt.undone, nil
					}
				}
				claimed, stopped, forgotten := make(chan wireResult, 1), make(chan int, 1), make(chan struct{})
				go func() { claimed <- k.adopt(t, f, name) }()
				<-held
				if tt.forgotten {
					old, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
					if err != nil {
						t.Fatal(err)
					}
					f.rotateInStoreOnly(t)
					go func() { defer close(forgotten); f.srv.voice.retireRoom(context.Background(), old) }()
					for len(k.rows(f, t)) < 4 {
						time.Sleep(time.Millisecond)
					}
				} else {
					close(forgotten)
				}
				go func() { stopped <- k.stop(t, f, f.rootTok) }()
				waits := tt.at == "granted" && !tt.forgotten
				if waits {
					select {
					case s := <-stopped:
						t.Fatalf("the stop answered %d while the adoption was running", s)
					case <-time.After(50 * time.Millisecond):
					}
				} else if s := <-stopped; s != http.StatusNoContent {
					t.Fatalf("the stop: %d, want 204", s)
				}
				close(proceed)
				res := <-claimed
				if waits {
					if s := <-stopped; s != http.StatusNoContent {
						t.Fatalf("the stop: %d, want 204", s)
					}
				}
				<-forgotten
				f.srv.voice.claimSeam, f.srv.voice.liveReadSeam = nil, nil
				if ok := tt.at == "granted" && !tt.undone; (res.status == http.StatusOK) != ok {
					t.Errorf("the adoption: %d %s, want granted=%v", res.status, res.body, ok)
				}
				if k.granted(t, f, next) {
					t.Error("it is granted after the stop answered")
				}
				if got := k.ended(t, f); got != "operator" {
					t.Errorf("her presence says %q ended it, want operator", got)
				}
				if got, want := k.rows(f, t), append([]string{k.started, k.rotated}, tt.rows(k)...); !slices.Equal(got, want) {
					t.Errorf("rows %q, want %q", got, want)
				}
				if res := k.adopt(t, f, name); res.status != http.StatusConflict || k.granted(t, f, next) {
					t.Errorf("her claim after the stop: %d %s, want refused", res.status, res.body)
				}
			})
		}
	}
}
