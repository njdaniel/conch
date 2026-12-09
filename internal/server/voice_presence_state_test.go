package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

const voicePresenceStatePath = "/v1/channels/ops/voice/presence-state"

func presenceGrantOwner(t *testing.T, f *presenceFixture, token string) string {
	t.Helper()
	res := f.callREST(t, http.MethodPost, "/v1/channels/ops/voice/session", token, "")
	grant := decodeSession(t, res).Rooms[0]
	claims := decodeVoiceJWT(t, grant.Token, voiceTestSecret)
	owner, _ := claims["metadata"].(string)
	video, _ := claims["video"].(map[string]any)
	if owner == "" || video["canUpdateOwnMetadata"] != false {
		t.Fatal("voice grant lacks a client-immutable credential marker")
	}
	return owner
}

func setTestPresenceState(t *testing.T, f *presenceFixture, token, body string, want int, code string) schema.Error {
	t.Helper()
	res := f.callREST(t, http.MethodPut, voicePresenceStatePath, token, body)
	if res.status != want {
		t.Fatalf("update: status %d, want %d, body %s", res.status, want, res.body)
	}
	var detail schema.Error
	if code != "" {
		if err := json.Unmarshal([]byte(res.body), &detail); err != nil || detail.Code != code {
			t.Fatalf("update: want code %s, body %s", code, res.body)
		}
	}
	return detail
}

func TestVoicePresenceStateWaitsForObservation(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	room := f.inUse(t, f.ops)
	token := f.tokens["ann"]
	owner := presenceGrantOwner(t, f, token)
	mic := fakeParticipant{identity: f.identity("ann"), sid: "PA_first", metadata: owner, joinedMs: 1000}
	f.lk.setRoom(room, mic)
	const first = `{"participant_sid":"PA_first","revision":1,"muted":true}`
	setTestPresenceState(t, f, token, first, http.StatusAccepted, "")
	f.pass(t)
	setTestPresenceState(t, f, token, first, http.StatusNoContent, "")
	setTestPresenceState(t, f, token, first, http.StatusNoContent, "")

	// The next join can report while the poller still has the first SID.
	mic.sid = "PA_next"
	f.lk.setRoom(room, mic)
	const next = `{"participant_sid":"PA_next","revision":1,"deafened":true}`
	setTestPresenceState(t, f, token, next, http.StatusAccepted, "")
	setTestPresenceState(t, f, token, `{"participant_sid":"PA_unknown","revision":1}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession)
	f.pass(t)
	setTestPresenceState(t, f, token, next, http.StatusNoContent, "")
}

func TestVoicePresenceStateRelay(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	room := f.inUse(t, f.ops)
	annOwner := presenceGrantOwner(t, f, f.tokens["ann"])
	ann2Owner := presenceGrantOwner(t, f, f.tokens["ann2"])
	f.lk.setRoom(room,
		fakeParticipant{identity: f.identity("ann"), sid: "PA_ann", metadata: annOwner, joinedMs: 1000, published: true},
		fakeParticipant{identity: f.identity("ann2"), sid: "PA_ann2", metadata: ann2Owner, joinedMs: 2000, published: true},
	)
	f.pass(t)
	base := wsTestServer(t, f.srv)
	const path = "/v1/channels/ops/voice"
	for _, res := range []wireResult{
		f.callREST(t, http.MethodGet, path, f.tokens["bob"], ""),
		callWS(t, base, "/v1/voice/ws?channel=ops&schema="+schema.VoicePresenceSchemaV3, f.tokens["bob"]),
		f.callREST(t, http.MethodPut, voicePresenceStatePath, f.tokens["bob"], `{"participant_sid":"PA_ann","revision":1,"muted":true}`),
	} {
		if res.status != http.StatusNotFound {
			t.Fatalf("non-member: status %d, body %s", res.status, res.body)
		}
	}
	var readers []*websocket.Conn
	for _, version := range []string{schema.VoicePresenceSchemaV2, schema.VoicePresenceSchemaV3} {
		conn, _, err := dialVoice(t, base, "ops&schema="+version, f.tokens["ann2"])
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, conn)
	}
	check := func(raw []byte, muted, deafened, transmitting bool) {
		t.Helper()
		// Decode the shared v2 fields, including on a v3 reply.
		var doc schema.VoicePresenceV2
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Rooms) != 1 || len(doc.Rooms[0].Participants) != 2 {
			t.Fatalf("presence roster: %s", raw)
		}
		first, second := doc.Rooms[0].Participants[0], doc.Rooms[0].Participants[1]
		if first.PrincipalID != f.ids["ann"] || first.Muted != muted || first.Deafened != deafened || first.Transmitting != transmitting ||
			second.PrincipalID != f.ids["ann2"] || second.Muted || second.Deafened || !second.Transmitting {
			t.Fatalf("presence controls: %s", raw)
		}
	}
	checkFrames := func(muted, deafened, transmitting bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, conn := range readers {
			_, frame, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			check(frame, muted, deafened, transmitting)
		}
	}
	checkFrames(false, false, true)

	// Even a member holding a session can only report their own connection.
	setTestPresenceState(t, f, f.tokens["ann2"], `{"participant_sid":"PA_ann","revision":1,"muted":true}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession)
	setTestPresenceState(t, f, f.tokens["ann2"], fmt.Sprintf(`{"participant_sid":"PA_ann2","revision":1,"principal_id":%d,"muted":true}`, f.ids["ann"]), http.StatusBadRequest, "invalid_request")
	_, other := f.credentialWithExpiry(t, "ann", time.Now().Add(time.Hour))
	if otherOwner := presenceGrantOwner(t, f, other); otherOwner == annOwner {
		t.Fatal("two credentials for one principal had the same grant marker")
	}
	setTestPresenceState(t, f, other, `{"participant_sid":"PA_ann","revision":1,"muted":true}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession)
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":1,"muted":true}`, http.StatusNoContent, "")
	checkFrames(true, false, false)
	f.pass(t) // The first pass still sees the track unmuted, within the grace.
	res := f.callREST(t, http.MethodGet, path+"?schema="+schema.VoicePresenceSchemaV2, f.tokens["ann2"], "")
	if res.status != http.StatusOK {
		t.Fatalf("read presence: %d %s", res.status, res.body)
	}
	check([]byte(res.body), true, false, false)
	if legacy := f.snap(t, f.ops); legacy.Rooms[0].Participants[0].Transmitting {
		t.Fatal("v1 shows the microphone transmitting within the grace")
	}
	f.pass(t) // The second pass confirms the microphone is still live.
	checkFrames(true, false, true)
	if legacy := f.snap(t, f.ops); !legacy.Rooms[0].Participants[0].Transmitting {
		t.Fatal("v1 still hides the microphone after the grace")
	}
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":2,"muted":true}`, http.StatusNoContent, "")
	res = f.callREST(t, http.MethodGet, path+"?schema="+schema.VoicePresenceSchemaV2, f.tokens["ann2"], "")
	check([]byte(res.body), true, false, true)

	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":3,"deafened":true}`, http.StatusNoContent, "")
	checkFrames(false, true, true) // Changing controls does not buy more grace for a continuously live track.
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":4}`, http.StatusNoContent, "")
	checkFrames(false, false, true)
	f.clock.Advance(500 * time.Millisecond)
	for _, revision := range []int{3, 4} {
		detail := setTestPresenceState(t, f, f.tokens["ann"], fmt.Sprintf(`{"participant_sid":"PA_ann","revision":%d,"muted":true}`, revision), http.StatusConflict, schema.ErrorCodeVoicePresenceStateStale)
		if detail.CurrentRevision != 4 {
			t.Fatalf("stale revision %d: current revision = %d, want 4", revision, detail.CurrentRevision)
		}
	}
	res = f.callREST(t, http.MethodGet, path+"?schema="+schema.VoicePresenceSchemaV2, f.tokens["ann2"], "")
	check([]byte(res.body), false, false, true)

	// Once the SFU observes silence, the next live interval has its own grace.
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.muted = true })
	f.pass(t)
	checkFrames(false, false, false)
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.muted = false })
	f.pass(t)
	checkFrames(false, false, true)
	f.clock.Advance(3 * time.Second)
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":5,"muted":true}`, http.StatusNoContent, "")
	checkFrames(true, false, false)

	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.sid = "PA_next" })
	f.pass(t)
	checkFrames(false, false, true)
	if detail := setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_ann","revision":6,"muted":true}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession); detail.CurrentRevision != 0 {
		t.Fatal("a replaced connection disclosed its revision")
	}
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_next","revision":1,"muted":true}`, http.StatusNoContent, "")
	checkFrames(true, false, false)

	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.sid, p.joinedMs = "PA_no_time", 0 })
	f.pass(t)
	checkFrames(false, false, true)
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_next","revision":2,"muted":true}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession)
	setTestPresenceState(t, f, f.tokens["ann"], `{"participant_sid":"PA_no_time","revision":1,"muted":true}`, http.StatusNoContent, "")
	checkFrames(true, false, false)
}

func TestVoicePresenceStateViewerHandoff(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	room := f.inUse(t, f.ops)
	token := f.tokens["ann"]
	owner := presenceGrantOwner(t, f, token)
	mic := fakeParticipant{identity: f.identity("ann"), sid: "PA_mic", metadata: owner, joinedMs: 1000}
	viewer := fakeParticipant{identity: f.viewID("ann"), sid: "PA_view", joinedMs: 1000, listenOnly: true}
	f.lk.setRoom(room, mic, viewer)
	f.pass(t)
	sub := f.srv.voice.subscribe(f.ops.ID, f.ids["ann2"], f.credID(t, "ann2"))
	t.Cleanup(sub.cancel)
	assertWake := func(wantMuted bool) {
		t.Helper()
		select {
		case <-sub.wake:
		case <-time.After(5 * time.Second):
			t.Fatal("presence subscribers were not woken")
		}
		res := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice?schema="+schema.VoicePresenceSchemaV2, f.tokens["ann2"], "")
		var doc schema.VoicePresenceV2
		if err := json.Unmarshal([]byte(res.body), &doc); err != nil || len(doc.Rooms) != 1 ||
			len(doc.Rooms[0].Participants) != 1 || doc.Rooms[0].Participants[0].Muted != wantMuted {
			t.Fatalf("unexpected presence: %s", res.body)
		}
	}
	setTestPresenceState(t, f, token, `{"participant_sid":"PA_mic","revision":1,"muted":true}`, http.StatusNoContent, "")
	assertWake(true)
	f.lk.setRoom(room, viewer)
	f.pass(t)
	assertWake(false)
	setTestPresenceState(t, f, token, `{"participant_sid":"PA_view","revision":2,"muted":true}`, http.StatusConflict, schema.ErrorCodeVoiceNoSession)
	mic.sid = "PA_mic2"
	f.lk.setRoom(room, mic, viewer)
	f.pass(t)
	assertWake(false)
	setTestPresenceState(t, f, token, `{"participant_sid":"PA_mic2","revision":1,"muted":true}`, http.StatusNoContent, "")
	assertWake(true)
}

func TestVoicePresenceStateSeparateBudget(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	f.holder(t, "ann", f.ops)
	for range voicePresenceStateBurst {
		setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusBadRequest, "invalid_request")
	}
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	for range 8 {
		setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	}
	f.clock.Advance(500*time.Millisecond - time.Nanosecond)
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	f.clock.Advance(time.Nanosecond)
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusBadRequest, "invalid_request")
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	setTestPresenceState(t, f, f.tokens["ann2"], `{}`, http.StatusBadRequest, "invalid_request")
	if rows := f.audits(t, store.AuditVoicePresenceStateRateLimited); len(rows) != 1 {
		t.Fatalf("presence refusals within the window: %d audits, want 1", len(rows))
	}
	f.clock.Advance(voiceReportRefusalWindow - time.Second)
	for range voicePresenceStateBurst {
		setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusBadRequest, "invalid_request")
	}
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	f.clock.Advance(500 * time.Millisecond)
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusBadRequest, "invalid_request")
	setTestPresenceState(t, f, f.tokens["ann"], `{}`, http.StatusTooManyRequests, schema.ErrorCodeVoicePresenceStateRateLimited)
	rows := f.audits(t, store.AuditVoicePresenceStateRateLimited)
	if len(rows) != 2 || !strings.HasSuffix(rows[1].Detail, "suppressed=11") {
		t.Fatalf("presence refusals across windows: %+v", rows)
	}
	if got := strings.Count(f.logs.buf.String(), "presence state updates over the bound are being refused"); got != 2 {
		t.Fatalf("presence refusal warnings = %d, want 2", got)
	}
	for range voiceReportBurst {
		res := f.callREST(t, http.MethodPost, "/v1/channels/ops/voice/transmit", f.tokens["ann"], `{"state":"stopped"}`)
		if res.status != http.StatusNoContent {
			t.Fatalf("transmit budget: %d %s", res.status, res.body)
		}
	}
}

func TestVoicePresenceStateCoalescesWakesByChannel(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	p := f.srv.voice
	first := p.subscribe(f.ops.ID, f.ids["ann"], f.credID(t, "ann"))
	second := p.subscribe(f.ops2.ID, f.ids["ann"], f.credID(t, "ann"))
	t.Cleanup(first.cancel)
	t.Cleanup(second.cancel)
	start := time.Now()
	func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.notifyPresenceStateLocked(f.ops.ID)
		select {
		case <-first.wake:
		default:
			t.Fatal("the first change did not wake the channel immediately")
		}
		for range 5 {
			p.notifyPresenceStateLocked(f.ops.ID)
		}
		p.notifyPresenceStateLocked(f.ops2.ID)
		select {
		case <-second.wake:
		default:
			t.Fatal("one channel's burst delayed a different channel's first wake")
		}
		select {
		case <-first.wake:
			t.Fatal("a burst woke the same channel more than once immediately")
		default:
		}
	}()
	select {
	case <-first.wake:
		if time.Since(start) < voicePresenceWakeInterval {
			t.Fatal("trailing wake arrived before the coalescing interval")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the burst's trailing wake was lost")
	}
}
