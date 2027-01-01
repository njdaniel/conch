package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Tests of issue #3876: a claim that names the share it continues, by the
// body's started_at, is never the start of another one.

// namedBody is the body of a claim that continues startedAt at 1080p and 30
// frames a second.
func namedBody(t *testing.T, startedAt schema.Timestamp) string {
	t.Helper()
	raw, err := json.Marshal(schema.VoiceShareRequestV1{
		Quality:   &schema.VoiceShareQuality{Resolution: schema.VoiceShareResolution1080p, FrameRate: 30},
		StartedAt: &startedAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// mustContinue sends a claim of ann's that names startedAt, and requires it
// granted.
func (f *presenceFixture) mustContinue(t *testing.T, startedAt schema.Timestamp) schema.VoiceShareV2 {
	t.Helper()
	res := f.claimShareBody(t, "ann", namedBody(t, startedAt))
	if res.status != http.StatusOK {
		t.Fatalf("ann continues her share: %d %s, want 200", res.status, res.body)
	}
	var share schema.VoiceShareV2
	strict(t, res.body, &share)
	return share
}

// mustBeStale sends a claim of who's that names startedAt, and requires 409
// voice_share_stale with no row, no grant and no share changed.
func (f *presenceFixture) mustBeStale(t *testing.T, room, who string, startedAt schema.Timestamp) {
	t.Helper()
	rows, grants := f.shareRows(t), len(f.lk.updatesFor(f.identity(who)))
	holder := f.shareState(room)
	res := f.claimShareBody(t, who, namedBody(t, startedAt))
	if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeVoiceShareStale {
		t.Fatalf("a claim of %s naming another share: %d %s, want 409 voice_share_stale", who, res.status, res.body)
	}
	if got := f.shareRows(t); !slices.Equal(got, rows) {
		t.Errorf("rows %q after a stale claim, were %q", got, rows)
	}
	if got := len(f.lk.updatesFor(f.identity(who))); got != grants {
		t.Errorf("a stale claim asked LiveKit to change %s's grant", who)
	}
	if got := f.shareState(room); got != holder {
		t.Errorf("a stale claim changed the holder from %d to %d", holder, got)
	}
}

// TestVoiceShareNamedClaimStale: a claim that names a share that has ended is
// refused, whoever ended it, and so is one that names a share that is not the
// caller's own.
func TestVoiceShareNamedClaimStale(t *testing.T) {
	tests := []struct {
		name string
		end  func(t *testing.T, f *presenceFixture, room string, c schema.VoiceShareV1)
	}{
		{"she stopped it", func(t *testing.T, f *presenceFixture, _ string, _ schema.VoiceShareV1) { f.mustStop(t, "ann") }},
		{"an operator stopped it", func(t *testing.T, f *presenceFixture, _ string, _ schema.VoiceShareV1) {
			if res := f.callREST(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops/voice/share?principal=%d", f.ids["ann"]), f.rootTok, ""); res.status != http.StatusNoContent {
				t.Fatalf("operator stop: %d %s", res.status, res.body)
			}
		}},
		{"nothing was published", func(t *testing.T, f *presenceFixture, _ string, _ schema.VoiceShareV1) { f.at(20_000); f.pass(t) }},
		{"she had left", func(t *testing.T, f *presenceFixture, room string, _ schema.VoiceShareV1) {
			f.lk.drop(room, f.identity("ann"))
			f.passGone(t, 1_500)
			f.lk.setRoom(room, fakeParticipant{identity: f.identity("ann"), joinedMs: 9_000}, mustParticipant(t, f, room, "ann2"))
		}},
		{"her right was taken away and given back", func(t *testing.T, f *presenceFixture, room string, _ schema.VoiceShareV1) {
			f.srv.voice.endSharesOf(context.Background(), f.ids["ann"], 0, voiceShareStopAccessLost)
		}},
		{"she shares again since", func(t *testing.T, f *presenceFixture, _ string, _ schema.VoiceShareV1) {
			f.mustStop(t, "ann")
			f.at(2_000)
			f.mustClaim(t, "ann")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newShareFixture(t)
			f.at(1_000)
			c := f.mustClaim(t, "ann")
			tt.end(t, f, room, c)
			f.mustBeStale(t, room, "ann", c.StartedAt)
		})
	}
	t.Run("another person's share", func(t *testing.T) {
		f, room := newShareFixture(t)
		f.at(1_000)
		c := f.mustClaim(t, "ann")
		f.mustBeStale(t, room, "ann2", c.StartedAt)
	})
}

// TestVoiceShareNamedClaimContinues: the connection was replaced in a full
// reconnect, and the claim that names the share gives the new one its sources.
// It is the same share: the same start, no new row. The quality it declares
// is recorded, and the room being full doesn't matter to a holder.
func TestVoiceShareNamedClaimContinues(t *testing.T) {
	f, room := newShareFixture(t)
	f.at(1_000)
	c := f.mustClaim(t, "ann")
	for i := 1; i < voiceShareCap; i++ {
		who := fmt.Sprintf("member-%d", i)
		f.addSharer(t, room, who, int64(3_000+i))
		f.mustClaim(t, who)
	}
	rows := f.shareRows(t)
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.joinedMs, p.shareGranted = 5_000, false })
	f.at(3_000)
	got := f.mustContinue(t, c.StartedAt)
	if !got.StartedAt.Time().Equal(c.StartedAt.Time()) {
		t.Errorf("a continued share started %v, want %v", got.StartedAt, c.StartedAt)
	}
	if !f.granted(t, room, "ann") {
		t.Error("the new connection was not granted the sources")
	}
	if after := f.shareRows(t); !slices.Equal(after, rows) {
		t.Errorf("rows %q, want none added to %q", after, rows)
	}
	if got := f.sharers(f.presenceV2(t, "ann2")); !slices.Contains(got, "ann@1080p/30") {
		t.Errorf("sharers %q, want ann at the quality the claim declared", got)
	}
	// Nobody could take the place while it was held. Once it is free and
	// taken, the name is stale: the answer is not that the room is full.
	if res := f.claimShare(t, "ann2", "ops"); errCode(t, res.body) != schema.ErrorCodeVoiceShareFull {
		t.Fatalf("a seventh share: %d %s, want voice_share_full", res.status, res.body)
	}
	f.mustStop(t, "ann")
	f.mustClaim(t, "ann2")
	f.mustBeStale(t, room, "ann", c.StartedAt)
}

// TestVoiceShareNamedClaimV3: the v3 body carries the name too, in any offset.
func TestVoiceShareNamedClaimV3(t *testing.T) {
	f, _ := newShareFixture(t)
	f.at(1_000)
	c := f.mustClaim(t, "ann")
	path := "/v1/channels/ops/voice/share?schema=" + schema.VoicePresenceSchemaV3
	body := func(at time.Time) string {
		return fmt.Sprintf(`{"quality":{"resolution":"1440p","frame_rate":30},"started_at":%q}`, at.In(time.FixedZone("", 2*3600)).Format(time.RFC3339Nano))
	}
	res := f.callREST(t, http.MethodPost, path, f.tokens["ann"], body(c.StartedAt.Time()))
	var got schema.VoiceShareV3
	if res.status != http.StatusOK {
		t.Fatalf("a named v3 claim: %d %s", res.status, res.body)
	}
	strict(t, res.body, &got)
	if !got.StartedAt.Time().Equal(c.StartedAt.Time()) {
		t.Errorf("started_at = %v, want %v", got.StartedAt, c.StartedAt)
	}
	if res := f.callREST(t, http.MethodPost, path, f.tokens["ann"], body(c.StartedAt.Time().Add(time.Millisecond))); errCode(t, res.body) != schema.ErrorCodeVoiceShareStale {
		t.Errorf("a v3 claim naming another share: %d %s", res.status, res.body)
	}
}

// TestVoiceShareClaimNameMalformed: a name that is no time is refused, and
// never taken for a claim with no name.
func TestVoiceShareClaimNameMalformed(t *testing.T) {
	for _, body := range []string{`{"started_at":""}`, `{"started_at":"soon"}`, `{"started_at":1}`, `{"started_at":"0001-01-01T00:00:00Z"}`} {
		f, room := newShareFixture(t)
		if res := f.claimShareBody(t, "ann", body); res.status != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", body, res.status, res.body)
		}
		if f.shareState(room) != 0 {
			t.Errorf("%s started a share", body)
		}
	}
}

// TestVoiceShareAdoption: a share that the room's rotation ended is taken on
// into the channel's next room by the claim that names it, once, within the
// window, in that channel. An attempt that did not start one may be repeated.
func TestVoiceShareAdoption(t *testing.T) {
	// setup shares as ann, rotates the room, and connects ann to the next one.
	setup := func(t *testing.T) (*presenceFixture, schema.Timestamp, string) {
		t.Helper()
		f, _ := newShareFixture(t)
		f.at(1_000)
		c := f.mustClaim(t, "ann")
		return f, c.StartedAt, f.renewRoom(t)
	}
	started, rotated := "ann started audio=true", "ann stopped principal=ann reason=rotated"
	again := "ann started audio=true quality=1080p/30"

	t.Run("within the window, once", func(t *testing.T) {
		f, name, next := setup(t)
		f.at(1_000 + int(voiceShareAdoptWindow/time.Millisecond) - 1)
		got := f.mustContinue(t, name)
		if got.StartedAt.Time().Equal(name.Time()) {
			t.Error("an adoption answered the old share's started_at, want a new one")
		}
		if !f.granted(t, next, "ann") {
			t.Error("the adoption granted nothing")
		}
		if rows, want := f.shareRows(t), []string{started, rotated, again}; !slices.Equal(rows, want) {
			t.Errorf("rows %q, want %q", rows, want)
		}
		if _, doc := f.presenceAs(t, "ann"); doc.ShareEnded != nil {
			t.Errorf("the rotation's end %+v survived its adoption", doc.ShareEnded)
		}
		f.mustStop(t, "ann")
		f.mustBeStale(t, next, "ann", name)
	})
	t.Run("past the window", func(t *testing.T) {
		f, name, next := setup(t)
		f.at(1_000 + int(voiceShareAdoptWindow/time.Millisecond))
		f.mustBeStale(t, next, "ann", name)
	})
	t.Run("an older share than the one the rotation ended", func(t *testing.T) {
		f, _ := newShareFixture(t)
		f.at(1_000)
		older := f.mustClaim(t, "ann")
		f.mustStop(t, "ann")
		f.at(2_000)
		f.mustClaim(t, "ann")
		f.mustBeStale(t, f.renewRoom(t), "ann", older.StartedAt)
	})
	t.Run("in another channel", func(t *testing.T) {
		f, name, _ := setup(t)
		other := decodeSession(t, f.session(t, "ann", "ops2")).Rooms[0].Room
		f.lk.setRoom(other, fakeParticipant{identity: f.identity("ann"), joinedMs: 21_000})
		res := f.callREST(t, http.MethodPost, "/v1/channels/ops2/voice/share", f.tokens["ann"], namedBody(t, name))
		if res.status != http.StatusConflict || errCode(t, res.body) != schema.ErrorCodeVoiceShareStale {
			t.Errorf("an adoption in another channel: %d %s, want 409 voice_share_stale", res.status, res.body)
		}
	})
	t.Run("LiveKit was away at the first attempt", func(t *testing.T) {
		f, name, next := setup(t)
		f.lk.setUpdateStatus(http.StatusServiceUnavailable)
		if res := f.claimShareBody(t, "ann", namedBody(t, name)); res.status != http.StatusServiceUnavailable {
			t.Fatalf("an adoption with LiveKit away: %d %s, want 503", res.status, res.body)
		}
		if _, doc := f.presenceAs(t, "ann"); doc.ShareEnded == nil || doc.ShareEnded.Reason != schema.VoiceShareEndRotated {
			t.Errorf("after a failed adoption share_ended = %+v, want the rotation's", doc.ShareEnded)
		}
		f.lk.setUpdateStatus(0)
		f.mustContinue(t, name)
		if !f.granted(t, next, "ann") {
			t.Error("the second attempt granted nothing")
		}
	})
	t.Run("the room was renewed again under the first attempt", func(t *testing.T) {
		f, name, _ := setup(t)
		f.at(2_000)
		f.srv.voice.liveReadSeam = func(context.Context, int64) (bool, error) { return false, nil }
		if res := f.claimShareBody(t, "ann", namedBody(t, name)); errCode(t, res.body) != schema.ErrorCodeVoiceNoSession {
			t.Fatalf("an adoption in a room renewed meanwhile: %d %s, want voice_no_session", res.status, res.body)
		}
		f.srv.voice.liveReadSeam = nil
		last := f.renewRoom(t)
		f.mustContinue(t, name)
		if !f.granted(t, last, "ann") {
			t.Error("the share was not taken on into the third room")
		}
		if rows, want := f.shareRows(t), []string{started, rotated, again, rotated, again}; !slices.Equal(rows, want) {
			t.Errorf("rows %q, want %q", rows, want)
		}
	})
	t.Run("the next room is full", func(t *testing.T) {
		f, name, next := setup(t)
		for i := range voiceShareCap {
			who := fmt.Sprintf("member-%d", i)
			f.addSharer(t, next, who, int64(30_000+i))
			f.mustClaim(t, who)
		}
		if res := f.claimShareBody(t, "ann", namedBody(t, name)); errCode(t, res.body) != schema.ErrorCodeVoiceShareFull {
			t.Errorf("an adoption into a full room: %d %s, want voice_share_full", res.status, res.body)
		}
		if got := f.shareRows(t); strings.HasPrefix(got[len(got)-1], "ann ") {
			t.Errorf("a refused adoption wrote %q", got[len(got)-1])
		}
	})
}

// renewRoom rotates ops' room as the server does, and connects ann to the
// next one, which it names.
func (f *presenceFixture) renewRoom(t *testing.T) string {
	t.Helper()
	old, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
	if err != nil {
		t.Fatal(err)
	}
	f.rotateInStoreOnly(t)
	f.srv.voice.retireRoom(context.Background(), old)
	next := decodeSession(t, f.session(t, "ann", "ops")).Rooms[0].Room
	f.lk.setRoom(next, fakeParticipant{identity: f.identity("ann"), joinedMs: 20_000})
	return next
}
