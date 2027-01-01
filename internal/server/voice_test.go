package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/livekit"
	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Obviously fake credentials: the tests assert they never appear in logs or
// the audit log.
const (
	voiceTestKey    = "devkey-not-real"
	voiceTestSecret = "voice-secret-not-real-0123456789"
	voiceTestURL    = "ws://voice.test:7880"
)

var voiceRoomNameRE = regexp.MustCompile(`^conch-[a-z2-7]{26}$`)

// fakeLiveKitServer stands in for LiveKit's room service. It counts and
// records every CreateRoom it receives and answers with status.
type fakeLiveKitServer struct {
	*httptest.Server
	mu     sync.Mutex
	status int
	rooms  []string // room name of each CreateRoom, in order
	calls  int      // every request of any kind
	// body, when set, is sent instead of the usual answer.
	body string
	// onCreateRoom, when set, runs while a CreateRoom request is being
	// answered: the moment between the handler's checks and the token.
	onCreateRoom func()
}

func newFakeLiveKit(t *testing.T, status int) *fakeLiveKitServer {
	t.Helper()
	f := &fakeLiveKitServer{status: status}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.calls++
		answer := `{}`
		if strings.HasSuffix(r.URL.Path, "/CreateRoom") {
			var req struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(raw, &req)
			f.rooms = append(f.rooms, req.Name)
			// LiveKit answers CreateRoom with the room.
			answer = fmt.Sprintf(`{"sid":"RM_test","name":%q}`, req.Name)
		}
		if f.onCreateRoom != nil && strings.HasSuffix(r.URL.Path, "/CreateRoom") {
			f.onCreateRoom()
		}
		if f.body != "" {
			answer = f.body
		}
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeLiveKitServer) requests() (calls int, rooms []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls, append([]string(nil), f.rooms...)
}

// voiceConfig points a livekit.Config at apiURL.
func voiceConfig(t *testing.T, apiURL string) livekit.Config {
	t.Helper()
	cfg, err := livekit.ParseConfig(voiceTestURL, apiURL, voiceTestKey, voiceTestSecret)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// voiceFixture is a server with channels "ops" and "ops2" and these people:
//
//	ann, ann2    human members of ops (ann also of ops2)
//	bob          human, a member of nothing
//	root         the operator, a member of nothing
//	robo         an agent that is a member of ops with a full manifest
//	dora         a human member of ops who is then disabled
type voiceFixture struct {
	*authFixture
	lk     *fakeLiveKitServer
	logs   *logCapture
	ops    store.Channel
	ops2   store.Channel
	tokens map[string]string
	ids    map[string]int64
}

type voiceOpts struct {
	auth         AuthMode
	configured   bool
	livekitState int  // fake LiveKit status; 0 means 200
	unreachable  bool // point at a closed port instead
}

func newVoiceFixture(t *testing.T, o voiceOpts) *voiceFixture {
	t.Helper()
	logs := captureLogs(t)
	status := o.livekitState
	if status == 0 {
		status = http.StatusOK
	}
	lk := newFakeLiveKit(t, status)
	cfg := Config{AuthMode: o.auth}
	if o.configured {
		apiURL := lk.URL
		if o.unreachable {
			// A listener that was closed: connections are refused.
			dead := httptest.NewServer(http.NotFoundHandler())
			apiURL = dead.URL
			dead.Close()
		}
		cfg.LiveKit = voiceConfig(t, apiURL)
	}
	srv := newTestServerWithConfig(t, cfg)
	ctx := context.Background()
	root, _, rootTok, err := srv.store.BootstrapOperator(ctx, "root")
	if err != nil {
		t.Fatal(err)
	}
	f := &voiceFixture{
		authFixture: &authFixture{srv: srv, root: root, rootTok: rootTok},
		lk:          lk, logs: logs,
		tokens: map[string]string{"root": rootTok},
		ids:    map[string]int64{"root": root.ID},
	}
	if f.ops, err = srv.store.CreateChannel(ctx, "ops"); err != nil {
		t.Fatal(err)
	}
	if f.ops2, err = srv.store.CreateChannel(ctx, "ops2"); err != nil {
		t.Fatal(err)
	}
	for _, spec := range []struct {
		name string
		kind store.PrincipalKind
		in   []store.Channel
	}{
		{"ann", store.PrincipalHuman, []store.Channel{f.ops, f.ops2}},
		{"ann2", store.PrincipalHuman, []store.Channel{f.ops}},
		{"bob", store.PrincipalHuman, nil},
		{"robo", store.PrincipalAgent, []store.Channel{f.ops}},
		{"dora", store.PrincipalHuman, []store.Channel{f.ops}},
	} {
		p, err := srv.store.CreatePrincipal(ctx, spec.kind, spec.name)
		if err != nil {
			t.Fatal(err)
		}
		_, tok, err := srv.store.CreateCredential(ctx, "system", p.ID, "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		f.tokens[spec.name], f.ids[spec.name] = tok, p.ID
		for _, ch := range spec.in {
			if _, err := srv.store.AddChannelMember(ctx, "system", ch.ID, p.ID, 0); err != nil {
				t.Fatal(err)
			}
		}
	}
	setAgentManifest(t, srv, f.ids["robo"], nil, f.ops.ID)
	if _, err := srv.store.DisablePrincipal(ctx, "system", f.ids["dora"]); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *voiceFixture) session(t *testing.T, who, channel string) wireResult {
	t.Helper()
	return f.callREST(t, http.MethodPost, "/v1/channels/"+channel+"/voice/session", f.tokens[who], "")
}

func (f *voiceFixture) rowCount(t *testing.T) int {
	t.Helper()
	n, err := f.srv.store.CountVoiceRooms(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (f *voiceFixture) audits(t *testing.T, action string) []store.AuditEvent {
	t.Helper()
	var out []store.AuditEvent
	for _, e := range f.audit(t) {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// decodeVoiceJWT checks the HS256 signature of a token against secret and
// returns its claims.
func decodeVoiceJWT(t *testing.T, token, secret string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts, want 3", len(parts))
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(parts[0] + "." + parts[1]))
	if want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)); !hmac.Equal([]byte(want), []byte(parts[2])) {
		t.Fatal("token signature does not verify against the configured secret")
	}
	var header map[string]any
	rawHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || json.Unmarshal(rawHeader, &header) != nil || header["alg"] != "HS256" {
		t.Fatalf("token header %q (%v) is not HS256", rawHeader, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(raw, &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func decodeSession(t *testing.T, res wireResult) schema.VoiceSessionResponseV1 {
	t.Helper()
	if res.status != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", res.status, res.body)
	}
	var resp schema.VoiceSessionResponseV1
	if err := json.Unmarshal([]byte(res.body), &resp); err != nil {
		t.Fatalf("decode %s: %v", res.body, err)
	}
	if err := resp.Validate(); err != nil {
		t.Fatalf("response does not validate: %v; body %s", err, res.body)
	}
	return resp
}

func errCode(t *testing.T, body string) string {
	t.Helper()
	var e schema.Error
	if err := json.Unmarshal([]byte(body), &e); err != nil {
		t.Fatalf("decode error body %q: %v", body, err)
	}
	return e.Code
}

// TestVoiceSessionRefusals runs every refusal and checks that each one issues
// nothing: no session audit event, no token in the body, and (except where a
// room row or a LiveKit call is the point of the row) no room row and no
// request to LiveKit.
func TestVoiceSessionRefusals(t *testing.T) {
	tests := []struct {
		name       string
		opts       voiceOpts
		who        string
		channel    string
		wantStatus int
		wantCode   string
		// wantRows and wantLKCalls are 0 for every refusal made before conchd
		// reaches LiveKit. When LiveKit itself fails, the room row has been
		// created (the name is the durable thing, so it is stored before
		// CreateRoom is asked to make the room) and exactly one CreateRoom
		// was attempted; no token is signed.
		wantRows    int
		wantLKCalls int
		wantDenied  int // access_denied audit rows
	}{
		{"non-member", voiceOpts{auth: AuthRequired, configured: true}, "bob", "ops", 404, "channel_not_found", 0, 0, 0},
		{"unknown channel", voiceOpts{auth: AuthRequired, configured: true}, "ann", "nosuch", 404, "channel_not_found", 0, 0, 0},
		{"operator who is not a member", voiceOpts{auth: AuthRequired, configured: true}, "root", "ops", 404, "channel_not_found", 0, 0, 0},
		{"agent member", voiceOpts{auth: AuthRequired, configured: true}, "robo", "ops", 403, "forbidden", 0, 0, 1},
		{"agent not in channel", voiceOpts{auth: AuthRequired, configured: true}, "robo", "ops2", 404, "channel_not_found", 0, 0, 1},
		{"disabled principal", voiceOpts{auth: AuthRequired, configured: true}, "dora", "ops", 401, "unauthenticated", 0, 0, 0},
		{"unauthenticated", voiceOpts{auth: AuthRequired, configured: true}, "", "ops", 401, "unauthenticated", 0, 0, 0},
		{"auth off", voiceOpts{auth: AuthOff, configured: true}, "", "ops", 400, "voice_requires_auth", 0, 0, 0},
		{"auth off, unknown channel", voiceOpts{auth: AuthOff, configured: true}, "", "nosuch", 400, "voice_requires_auth", 0, 0, 0},
		{"not configured", voiceOpts{auth: AuthRequired}, "ann", "ops", 503, "voice_not_configured", 0, 0, 0},
		{"livekit errors", voiceOpts{auth: AuthRequired, configured: true, livekitState: 500}, "ann", "ops", 503, "voice_unavailable", 1, 1, 0},
		{"livekit unreachable", voiceOpts{auth: AuthRequired, configured: true, unreachable: true}, "ann", "ops", 503, "voice_unavailable", 1, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newVoiceFixture(t, tt.opts)
			res := f.session(t, tt.who, tt.channel)
			if res.status != tt.wantStatus || errCode(t, res.body) != tt.wantCode {
				t.Fatalf("got %d %s, want %d %s", res.status, res.body, tt.wantStatus, tt.wantCode)
			}
			if strings.Contains(res.body, `"token"`) || strings.Contains(res.body, `"rooms"`) {
				t.Errorf("a refusal carries session fields: %s", res.body)
			}
			if got := f.rowCount(t); got != tt.wantRows {
				t.Errorf("voice_rooms rows = %d, want %d", got, tt.wantRows)
			}
			if calls, _ := f.lk.requests(); calls != tt.wantLKCalls {
				t.Errorf("requests reaching LiveKit = %d, want %d", calls, tt.wantLKCalls)
			}
			if got := len(f.audits(t, store.AuditVoiceSessionIssued)); got != 0 {
				t.Errorf("voice_session_issued events = %d, want 0", got)
			}
			if got := len(f.audits(t, "access_denied")); got != tt.wantDenied {
				t.Errorf("access_denied events = %d, want %d", got, tt.wantDenied)
			}
		})
	}
}

// TestVoiceSessionNotFoundIsIdentical: a non-member, an unknown channel and an
// operator who is not a member all get the same bytes.
func TestVoiceSessionNotFoundIsIdentical(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	want := f.session(t, "ann", "nosuch")
	for _, c := range []struct{ who, channel string }{{"bob", "ops"}, {"root", "ops"}, {"bob", "nosuch"}} {
		got := f.session(t, c.who, c.channel)
		if got != want {
			t.Errorf("%s on %s: %+v differs from the unknown-channel answer %+v", c.who, c.channel, got, want)
		}
	}
	if want.status != 404 || errCode(t, want.body) != "channel_not_found" {
		t.Errorf("unknown channel answer = %+v", want)
	}
}

// TestVoiceSessionMembershipComesFirst: a non-member gets the same 404
// whether or not voice is configured and whether or not LiveKit is up, and
// nothing reaches LiveKit.
func TestVoiceSessionMembershipComesFirst(t *testing.T) {
	var first wireResult
	i := 0
	for _, o := range []voiceOpts{
		{auth: AuthRequired, configured: true},                    // configured, up
		{auth: AuthRequired, configured: true, livekitState: 500}, // configured, erroring
		{auth: AuthRequired, configured: true, unreachable: true}, // configured, down
		{auth: AuthRequired, configured: false},                   // not configured
	} {
		f := newVoiceFixture(t, o)
		res := f.session(t, "bob", "ops")
		if res.status != 404 || errCode(t, res.body) != "channel_not_found" {
			t.Fatalf("opts %+v: got %d %s", o, res.status, res.body)
		}
		if i == 0 {
			first = res
		} else if res != first {
			t.Errorf("opts %+v: %+v differs from %+v", o, res, first)
		}
		i++
		if calls, _ := f.lk.requests(); calls != 0 {
			t.Errorf("opts %+v: %d requests reached LiveKit", o, calls)
		}
		if f.rowCount(t) != 0 {
			t.Errorf("opts %+v: a room row was created for a non-member", o)
		}
	}
}

func TestVoiceSessionGrantsTheMember(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	before := time.Now()
	res := f.session(t, "ann", "ops")
	after := time.Now()
	resp := decodeSession(t, res)

	if resp.LivekitURL != voiceTestURL {
		t.Errorf("livekit_url = %q, want %q", resp.LivekitURL, voiceTestURL)
	}
	wantIdentity := "p" + itoa(f.ids["ann"])
	if resp.Identity != wantIdentity {
		t.Errorf("identity = %q, want %q", resp.Identity, wantIdentity)
	}
	if len(resp.Rooms) != 1 {
		t.Fatalf("grants = %d, want 1", len(resp.Rooms))
	}
	g := resp.Rooms[0]
	stored, err := f.srv.store.ChannelVoiceRoom(context.Background(), f.ops.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Room != stored.RoomName || !voiceRoomNameRE.MatchString(g.Room) {
		t.Errorf("room = %q, stored %q", g.Room, stored.RoomName)
	}
	if !g.CanPublish || g.Audience != nil {
		t.Errorf("grant = %+v, want a publishing channel-wide grant", g)
	}

	claims := decodeVoiceJWT(t, g.Token, voiceTestSecret)
	video, _ := claims["video"].(map[string]any)
	nbf, exp := int64(claims["nbf"].(float64)), int64(claims["exp"].(float64))
	checks := []struct {
		name string
		ok   bool
	}{
		{"iss is the configured key", claims["iss"] == voiceTestKey},
		{"sub is the identity", claims["sub"] == wantIdentity},
		{"room join for the stored room", video["roomJoin"] == true && video["room"] == stored.RoomName},
		{"can publish and subscribe", video["canPublish"] == true && video["canSubscribe"] == true},
		{"no data publishing", video["canPublishData"] == false},
		{"microphone only", len(video["canPublishSources"].([]any)) == 1 && video["canPublishSources"].([]any)[0] == "microphone"},
		{"expires 15 seconds after issue", exp-nbf == 15},
		{"not-before is the issue time, not backdated", nbf >= before.Unix() && nbf <= after.Unix()},
		{"expiry is within the call window", exp >= before.Unix()+15 && exp <= after.Unix()+15},
		{"expires_at is never later than the token's expiry", g.ExpiresAt.Time().Unix() <= exp && exp-g.ExpiresAt.Time().Unix() <= 1},
	}
	for _, c := range checks {
		if !c.ok {
			t.Errorf("%s: claims %v, expires_at %v", c.name, claims, g.ExpiresAt)
		}
	}
	if _, rooms := f.lk.requests(); len(rooms) != 1 || rooms[0] != stored.RoomName {
		t.Errorf("CreateRoom calls = %v, want one for %q", rooms, stored.RoomName)
	}
}

func itoa(n int64) string { return voiceIdentity(n)[1:] }

// TestVoiceSessionRooms: repeated calls share a room and each calls
// CreateRoom; tokens differ; another channel gets another room.
func TestVoiceSessionRooms(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	// No pause between the calls: a token carries a random id, so two issued
	// in the same second for the same principal and room still differ.
	a1 := decodeSession(t, f.session(t, "ann", "ops")).Rooms[0]
	a2 := decodeSession(t, f.session(t, "ann", "ops")).Rooms[0]
	b := decodeSession(t, f.session(t, "ann2", "ops")).Rooms[0]
	other := decodeSession(t, f.session(t, "ann", "ops2")).Rooms[0]

	if a1.Room != a2.Room || a1.Room != b.Room {
		t.Errorf("rooms for one channel differ: %q %q %q", a1.Room, a2.Room, b.Room)
	}
	if a1.Token == a2.Token {
		t.Error("two calls returned the same token")
	}
	if a1.Token == b.Token {
		t.Error("two principals got the same token")
	}
	if other.Room == a1.Room {
		t.Errorf("two channels share room %q", other.Room)
	}
	if f.rowCount(t) != 2 {
		t.Errorf("rows = %d, want 2", f.rowCount(t))
	}
	_, rooms := f.lk.requests()
	if want := []string{a1.Room, a1.Room, a1.Room, other.Room}; strings.Join(rooms, ",") != strings.Join(want, ",") {
		t.Errorf("CreateRoom calls = %v, want %v", rooms, want)
	}
	if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 4 {
		t.Errorf("voice_session_issued = %d, want 4 (one per response)", n)
	}
}

func TestVoiceSessionConcurrentFirstCalls(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	const n = 20
	results := make([]wireResult, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// callREST uses t.Fatalf on a setup failure only; the request itself is plain.
			results[i] = f.callREST(t, http.MethodPost, "/v1/channels/ops/voice/session", f.tokens["ann"], "")
		}()
	}
	wg.Wait()
	room := ""
	for i, res := range results {
		g := decodeSession(t, res).Rooms[0]
		if i == 0 {
			room = g.Room
		}
		if g.Room != room {
			t.Errorf("call %d named room %q, call 0 named %q", i, g.Room, room)
		}
	}
	if got := f.rowCount(t); got != 1 {
		t.Errorf("voice_rooms rows = %d, want exactly 1", got)
	}
}

// TestVoiceSessionAuditAndLogs: exactly one voice_session_issued with the
// channel and the grant, and no token or secret in any audit row or log line.
func TestVoiceSessionAuditAndLogs(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	resp := decodeSession(t, f.session(t, "ann", "ops"))
	g := resp.Rooms[0]

	events := f.audits(t, store.AuditVoiceSessionIssued)
	if len(events) != 1 {
		t.Fatalf("voice_session_issued events = %d, want 1", len(events))
	}
	e := events[0]
	if e.Actor != "principal:"+itoa(f.ids["ann"]) || e.Subject != "channel:"+itoa(f.ops.ID) {
		t.Errorf("event actor/subject = %q / %q", e.Actor, e.Subject)
	}
	for _, want := range []string{"channel=" + itoa(f.ops.ID), "identity=" + resp.Identity, "grants=channel:publish"} {
		if !strings.Contains(e.Detail, want) {
			t.Errorf("detail %q lacks %q", e.Detail, want)
		}
	}

	sig := g.Token[strings.LastIndex(g.Token, ".")+1:]
	secrets := []struct{ what, text string }{
		{"token", g.Token}, {"token signature", sig}, {"API secret", voiceTestSecret},
	}
	logs := f.logs.buf.String()
	if !strings.Contains(logs, "voice: session issued") || !strings.Contains(logs, "voice: configured") {
		t.Fatalf("log capture is not seeing the voice log lines:\n%s", logs)
	}
	for _, s := range secrets {
		if strings.Contains(logs, s.text) {
			t.Errorf("a log line contains the %s", s.what)
		}
		for _, ev := range f.audit(t) {
			if strings.Contains(ev.Actor+ev.Action+ev.Subject+ev.Detail, s.text) {
				t.Errorf("audit event %d contains the %s", ev.ID, s.what)
			}
		}
	}
}

// TestVoiceSessionLiveKitFailureLogsNoSecret covers the failure path's logs.
func TestVoiceSessionLiveKitFailureLogsNoSecret(t *testing.T) {
	for _, o := range []voiceOpts{
		{auth: AuthRequired, configured: true, livekitState: 500},
		{auth: AuthRequired, configured: true, unreachable: true},
	} {
		f := newVoiceFixture(t, o)
		res := f.session(t, "ann", "ops")
		if res.status != 503 {
			t.Fatalf("status = %d", res.status)
		}
		if !strings.Contains(f.logs.buf.String(), "voice: livekit unavailable") {
			t.Errorf("failure was not logged:\n%s", f.logs.buf.String())
		}
		for _, s := range []string{voiceTestSecret, "eyJ"} {
			if strings.Contains(f.logs.buf.String(), s) {
				t.Errorf("failure logs contain %q", s)
			}
		}
	}
}

// A caller who stops being entitled while LiveKit is being asked gets no
// token. CreateRoom can take seconds; a removal, a disable or a sign-out that
// lands in that time must be answered like one that came before the request.
func TestVoiceSessionRechecksBeforeSigning(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		lose func(f *voiceFixture) error
	}{
		{"removed from the channel", func(f *voiceFixture) error {
			_, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["ann"])
			return err
		}},
		{"principal disabled", func(f *voiceFixture) error {
			_, err := f.srv.store.DisablePrincipal(ctx, "system", f.ids["ann"])
			return err
		}},
		{"all credentials revoked", func(f *voiceFixture) error {
			_, err := f.srv.store.RevokeAllCredentials(ctx, "system", f.ids["ann"])
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
			f.lk.onCreateRoom = func() {
				if err := tt.lose(f); err != nil {
					t.Errorf("lose entitlement: %v", err)
				}
			}
			res := f.session(t, "ann", "ops")
			if res.status != http.StatusNotFound || errCode(t, res.body) != "channel_not_found" {
				t.Fatalf("answer = %d %s, want the unknown-channel 404", res.status, res.body)
			}
			if strings.Contains(res.body, "token") || strings.Contains(res.body, "eyJ") {
				t.Errorf("the refusal carries a token: %s", res.body)
			}
			if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
				t.Errorf("voice_session_issued = %d, want 0", n)
			}
			// The answer is the same bytes a non-member gets.
			if other := f.session(t, "bob", "ops"); other.body != res.body {
				t.Errorf("differs from a non-member's answer:\n %s\n %s", res.body, other.body)
			}
		})
	}
}

// The response carries bearer tokens, so it must not be cached; refusals carry
// nothing and need no such header.
func TestVoiceSessionResponseIsNotCacheable(t *testing.T) {
	f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
	rec := f.do(t, http.MethodPost, "/v1/channels/ops/voice/session", f.tokens["ann"], "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("status %d, Cache-Control %q; want 200 and no-store", rec.Code, rec.Header().Get("Cache-Control"))
	}
}

// A 200 from LiveKit's address that does not name the room is not LiveKit
// agreeing the room exists: no token is issued.
func TestVoiceSessionNeedsLiveKitToNameTheRoom(t *testing.T) {
	for _, body := range []string{`<html>welcome</html>`, `{}`, `{"name":"conch-someone-elses-room"}`} {
		f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
		f.lk.body = body
		res := f.session(t, "ann", "ops")
		if res.status != http.StatusServiceUnavailable || errCode(t, res.body) != schema.ErrorCodeVoiceUnavailable {
			t.Errorf("answer to LiveKit body %q = %d %s, want 503 voice_unavailable", body, res.status, res.body)
		}
		if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
			t.Errorf("LiveKit body %q: voice_session_issued = %d, want 0", body, n)
		}
	}
}

func TestVoiceSessionCancelledCallerIsNotLoggedAsAnOutage(t *testing.T) {
	t.Run("channel lookup", func(t *testing.T) {
		srv := newTestServer(t)
		logs := captureLogs(t)
		ctx, cancel := context.WithCancel(withCaller(t.Context(), store.Principal{Kind: store.PrincipalHuman}))
		cancel()
		req := httptest.NewRequest(http.MethodPost, "/v1/channels/general/voice/session", nil).WithContext(ctx)
		rec := httptest.NewRecorder()

		if _, _, ok := srv.voicePresenceChannel(rec, req, "general", nil); ok {
			t.Fatal("a channel lookup on a cancelled context succeeded")
		}
		assertErrorBody(t, rec, http.StatusInternalServerError, "internal_error")
		got := logs.buf.String()
		if !strings.Contains(got, `level=DEBUG msg="voice: find channel failed"`) || strings.Contains(got, "level=ERROR") {
			t.Errorf("logs = %q, want the channel lookup failure at DEBUG only", got)
		}
	})

	// A caller who hangs up cancels the LiveKit call. That is not an outage, and
	// any member could otherwise fill the log with lines that look like one.
	t.Run("LiveKit call", func(t *testing.T) {
		f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: true})
		ctx, cancel := context.WithCancel(context.Background())
		f.lk.onCreateRoom = cancel
		req := httptest.NewRequest(http.MethodPost, "/v1/channels/ops/voice/session", nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+f.tokens["ann"])
		rec := httptest.NewRecorder()
		f.srv.Handler().ServeHTTP(rec, req)
		cancel()
		if strings.Contains(rec.Body.String(), "eyJ") {
			t.Errorf("a cancelled request was answered with a token: %s", rec.Body)
		}
		if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
			t.Errorf("voice_session_issued = %d, want 0", n)
		}
		if logs := f.logs.buf.String(); strings.Contains(logs, "livekit unavailable") {
			t.Errorf("a cancelled request is logged as an outage:\n%s", logs)
		}
		// And the store is intact: the next caller is served.
		if res := f.session(t, "ann2", "ops"); res.status != http.StatusOK {
			t.Errorf("the next session = %d %s", res.status, res.body)
		}
	})
}

// ---------------------------------------------------------------------------
// Holders (issue #161)

// A session records its holder: one row per (room, principal, credential),
// the same row again on a repeat, and nothing at all for a request that is
// refused before a room is looked at.
func TestVoiceSessionRecordsTheHolder(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	ctx := context.Background()
	holders := func() []store.VoiceHolder {
		t.Helper()
		var all []store.VoiceHolder
		for _, ch := range []store.Channel{f.ops, f.ops2} {
			rooms, err := f.srv.store.VoiceRoomsForChannel(ctx, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rooms {
				h, err := f.srv.store.VoiceRoomHolders(ctx, r.ID)
				if err != nil {
					t.Fatal(err)
				}
				all = append(all, h...)
			}
		}
		return all
	}

	steps := []struct {
		name    string
		who     string
		channel string
		status  int
		want    int // holder rows after the step
	}{
		{"the first session", "ann", "ops", 200, 1},
		{"the same session again", "ann", "ops", 200, 1},
		{"another member", "ann2", "ops", 200, 2},
		{"the same member in another channel", "ann", "ops2", 200, 3},
		{"a non-member is refused", "bob", "ops", 404, 3},
		{"an agent is refused", "robo", "ops", 403, 3},
		{"a channel that does not exist", "ann", "nowhere", 404, 3},
		{"a disabled principal", "dora", "ops", 401, 3},
	}
	for _, st := range steps {
		res := f.session(t, st.who, st.channel)
		if res.status != st.status {
			t.Fatalf("%s: status = %d, want %d; %s", st.name, res.status, st.status, res.body)
		}
		if got := len(holders()); got != st.want {
			t.Fatalf("%s: holder rows = %d, want %d", st.name, got, st.want)
		}
	}
	room := f.room(t, f.ops)
	_ = room
	annCred := f.credID(t, "ann")
	var found bool
	for _, h := range holders() {
		if h.PrincipalID == f.ids["ann"] && h.CredentialID == annCred {
			found = true
		}
	}
	if !found {
		t.Error("ann's row does not name the credential she used")
	}
}

// The holder is recorded before LiveKit is asked for the room and so before a
// token exists; if it cannot be recorded no token is returned.
func TestVoiceSessionHolderIsRecordedBeforeAnyToken(t *testing.T) {
	t.Run("recorded first", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		real := f.srv.voice.recordHolder
		calls := 0
		f.srv.voice.recordHolder = func(ctx context.Context, room, principal, cred int64) error {
			calls++
			if n := f.lk.count("CreateRoom"); n != 0 {
				t.Errorf("CreateRoom was called %d times before the holder was recorded", n)
			}
			return real(ctx, room, principal, cred)
		}
		decodeSession(t, f.session(t, "ann", "ops"))
		if calls != 1 {
			t.Errorf("recordHolder calls = %d, want 1", calls)
		}
	})
	t.Run("recording fails", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		f.srv.voice.recordHolder = func(context.Context, int64, int64, int64) error { return errors.New("store unavailable") }
		res := f.session(t, "ann", "ops")
		if res.status != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500; %s", res.status, res.body)
		}
		if strings.Contains(res.body, "token") || strings.Contains(res.body, "eyJ") {
			t.Errorf("the failure carries a token: %s", res.body)
		}
		if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
			t.Errorf("voice_session_issued = %d, want 0", n)
		}
		if f.lk.count("CreateRoom") != 0 {
			t.Error("LiveKit was asked for a room although the holder could not be recorded")
		}
	})
}

// A session request racing a rotation must not hand out a token for a retired
// room: it starts over against the new room, and gives up (nothing issued)
// when the room keeps changing.
func TestVoiceSessionRacingARotation(t *testing.T) {
	tests := []struct {
		name      string
		rotations int // rotations that land while CreateRoom is in flight
		wantCode  int
	}{
		{"no rotation", 0, http.StatusOK},
		{"one rotation", 1, http.StatusOK},
		{"two rotations", 2, http.StatusOK},
		{"the room keeps changing", voiceRoomAttempts, http.StatusServiceUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			ctx := context.Background()
			var left atomic.Int64
			left.Store(int64(tt.rotations))
			var seen []string
			var mu sync.Mutex
			f.lk.setOnCreate(func(room string) {
				mu.Lock()
				seen = append(seen, room)
				mu.Unlock()
				if left.Add(-1) < 0 {
					return
				}
				cur, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
				if err != nil {
					t.Errorf("room: %v", err)
					return
				}
				if _, _, err := f.srv.store.RotateVoiceRoom(ctx, cur.ID, store.VoiceRotateMemberRemoved); err != nil {
					t.Errorf("rotate: %v", err)
				}
			})
			res := f.session(t, "ann", "ops")
			if res.status != tt.wantCode {
				t.Fatalf("status = %d, want %d; %s", res.status, tt.wantCode, res.body)
			}
			cur := f.room(t, f.ops)
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != tt.rotations+1 && tt.wantCode == http.StatusOK || len(seen) != voiceRoomAttempts && tt.wantCode != http.StatusOK {
				t.Errorf("CreateRoom calls = %d: %v", len(seen), len(seen))
			}
			if tt.wantCode != http.StatusOK {
				if errCode(t, res.body) != schema.ErrorCodeVoiceUnavailable || strings.Contains(res.body, "eyJ") {
					t.Errorf("answer = %s, want voice_unavailable and no token", res.body)
				}
				if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
					t.Errorf("voice_session_issued = %d, want 0", n)
				}
				return
			}
			g := decodeSession(t, res).Rooms[0]
			if g.Room != cur {
				t.Errorf("the token names %q, not the channel's current room", g.Room)
			}
			if len(seen) > 0 && seen[len(seen)-1] != cur {
				t.Errorf("the last room asked of LiveKit was not the current one")
			}
			// Only the live room has the holder; the retired ones were never signed for.
			live, err := f.srv.store.VoiceRoomsForChannel(context.Background(), f.ops.ID)
			if err != nil || len(live) != 1 {
				t.Fatalf("live rooms = %+v, %v", live, err)
			}
			if h, _ := f.srv.store.VoiceRoomHolders(context.Background(), live[0].ID); len(h) != 1 {
				t.Errorf("holders of the live room = %+v, want ann", h)
			}
			// The poller keeps no state for a retired room.
			f.srv.voice.mu.Lock()
			defer f.srv.voice.mu.Unlock()
			for _, name := range seen[:len(seen)-1] {
				if f.srv.voice.rooms[name] != nil {
					t.Error("the poller still tracks a retired room")
				}
			}
		})
	}
}

// A rotation that lands after a request recorded its holder and before its
// CreateRoom deletes the room first, and the request then creates it again.
// The request must not leave it: a stale token would work there until the
// next sweep. It deletes the room, forgets it, and (if still entitled) goes on
// to the channel's new room. (Security review of #166, S2.)
func TestVoiceSessionDeletesARetiredRoomItRecreated(t *testing.T) {
	tests := []struct {
		name     string
		removed  string // who the operator removes while ann's request is in flight
		wantCode int
	}{
		{"another holder is removed", "ann2", http.StatusOK},
		{"the caller is removed", "ann", http.StatusNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			old := f.holder(t, "ann2", f.ops)
			f.lk.setRoom(old.RoomName)
			real := f.srv.voice.recordHolder
			var once sync.Once
			f.srv.voice.recordHolder = func(ctx context.Context, roomID, principalID, credentialID int64) error {
				err := real(ctx, roomID, principalID, credentialID)
				once.Do(func() {
					// The hook rotates the room and deletes it in LiveKit
					// before this request has asked LiveKit for it.
					rec := f.do(t, http.MethodDelete, fmt.Sprintf("/v1/channels/ops/members/%d", f.ids[tt.removed]), f.rootTok, "")
					if rec.Code != http.StatusNoContent {
						t.Errorf("remove = %d %s", rec.Code, rec.Body)
					}
					if f.lk.has(old.RoomName) {
						t.Error("the hook did not delete the old room")
					}
				})
				return err
			}
			res := f.session(t, "ann", "ops")
			if res.status != tt.wantCode {
				t.Fatalf("status = %d, want %d; %s", res.status, tt.wantCode, res.body)
			}
			if f.lk.callsFor("CreateRoom", old.RoomName) != 1 {
				t.Fatalf("CreateRoom for the old room = %d: the race this test is about did not happen", f.lk.callsFor("CreateRoom", old.RoomName))
			}
			if f.lk.has(old.RoomName) {
				t.Error("the retired room exists in LiveKit after the request")
			}
			f.srv.voice.mu.Lock()
			tracked := f.srv.voice.rooms[old.RoomName] != nil
			f.srv.voice.mu.Unlock()
			if tracked {
				t.Error("the poller tracks the retired room after the request")
			}
			cur := f.room(t, f.ops)
			if cur == old.RoomName {
				t.Fatal("the room was not rotated")
			}
			if tt.wantCode == http.StatusOK {
				if g := decodeSession(t, res).Rooms[0]; g.Room != cur {
					t.Error("the token does not name the channel's current room")
				}
			} else if strings.Contains(res.body, "eyJ") {
				t.Errorf("the refusal carries a token: %s", res.body)
			}
		})
	}
}

// A caller who lost their place after the handler's check is refused before a
// holder is recorded for them. Recorded first, the row would outlive the
// refused request and the next sweep would rotate the room, disconnecting
// everyone for a session that was never issued. (Security review of #166, S3.)
func TestVoiceSessionRecordsNoHolderForACallerAlreadyGone(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		lose func(f *presenceFixture) error
	}{
		{"removed from the channel", func(f *presenceFixture) error {
			_, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["ann"])
			return err
		}},
		{"principal disabled", func(f *presenceFixture) error {
			_, err := f.srv.store.DisablePrincipal(ctx, "system", f.ids["ann"])
			return err
		}},
		{"all credentials revoked", func(f *presenceFixture) error {
			_, err := f.srv.store.RevokeAllCredentials(ctx, "system", f.ids["ann"])
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			ann2 := f.identity("ann2")
			room := f.holder(t, "ann2", f.ops)
			f.srv.voice.noteSession(room, false)
			f.lk.setRoom(room.RoomName, fakeParticipant{identity: ann2, joinedMs: 1_000})
			f.pass(t)
			ann, err := f.srv.store.PrincipalByID(ctx, f.ids["ann"])
			if err != nil {
				t.Fatal(err)
			}
			credID := f.credID(t, "ann")
			// The handler has checked ann; she loses her place before the
			// session is built.
			if err := tt.lose(f); err != nil {
				t.Fatal(err)
			}
			base := len(f.lk.calls())
			_, _, err = f.srv.voiceSession(withCredentialID(ctx, credID), ann, f.ops)
			if !errors.Is(err, errVoiceNoLongerEntitled) {
				t.Fatalf("voiceSession error = %v, want errVoiceNoLongerEntitled", err)
			}
			if calls := f.lk.calls()[base:]; len(calls) != 0 {
				t.Errorf("LiveKit was called for a caller already gone: %+v", calls)
			}
			holders, err := f.srv.store.VoiceRoomHolders(ctx, room.ID)
			if err != nil || len(holders) != 1 || holders[0].PrincipalID != f.ids["ann2"] {
				t.Fatalf("holders = %+v, %v; want ann2 alone", holders, err)
			}
			f.sweep(t)
			if n := len(f.audits(t, store.AuditVoiceRoomRotated)); n != 0 {
				t.Errorf("voice_room_rotated rows = %d, want 0: a session that was never issued rotated the room", n)
			}
			if f.room(t, f.ops) != room.RoomName || !f.lk.in(room.RoomName, ann2) {
				t.Error("the bystander's room was rotated or deleted")
			}
		})
	}
}

// joinWithoutVoice adds a person "vic" to the fixture through an operator's
// invite to ops, then turns vic's voice off (issue #984), so vic is a member
// of ops with voice_allowed = 0, and of nothing else.
func (f *voiceFixture) joinWithoutVoice(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	inv, err := f.srv.store.CreateInvite(ctx, "system", f.root.ID,
		schema.CreateInviteRequestV1{Kind: schema.InviteKindPersonal, Channels: []string{"ops"}}, store.InviteOptions{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	joined, err := f.srv.store.RedeemInvite(ctx, store.HashInviteCode(inv.Code), "vic", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	// Every member who joins has voice (issue #986): an operator takes it
	// away from vic with the per-person switch (issue #984).
	if _, err := f.srv.store.SetVoiceAllowed(ctx, "system", f.root.ID, joined.Principal.ID, false); err != nil {
		t.Fatal(err)
	}
	if p, err := f.srv.store.PrincipalByID(ctx, joined.Principal.ID); err != nil || p.VoiceAllowed {
		t.Fatalf("vic = %+v, %v; want no voice", p, err)
	}
	f.tokens["vic"], f.ids["vic"] = joined.Token, joined.Principal.ID
}

// TestVoiceNotAllowed: a member whose invite did not grant voice is refused
// with 403 voice_not_allowed by the session, transmit, presence state, presence and socket
// routes, after membership (a channel they are not in is still the
// unknown-channel 404, byte for byte) and before whether voice is configured.
// Nothing reaches LiveKit and no room is made.
func TestVoiceNotAllowed(t *testing.T) {
	routes := []struct {
		name, method, path, body string
	}{
		{"session", http.MethodPost, "/v1/channels/%s/voice/session", ""},
		// Malformed on purpose, as the companion's below.
		{"session question", http.MethodGet, "/v1/channels/%s/voice/session?join=x", ""},
		{"transmit", http.MethodPost, "/v1/channels/%s/voice/transmit", `{"state":"started"}`},
		{"presence state", http.MethodPut, "/v1/channels/%s/voice/presence-state", `{"participant_sid":"PA_mic","revision":1}`},
		// A malformed body: the refusal comes before the body is read (issue #933).
		{"companion", http.MethodPost, "/v1/channels/%s/voice/companion", `{`},
		{"companion removal", http.MethodDelete, "/v1/channels/%s/voice/companion?publish=bogus", ""},
		{"presence", http.MethodGet, "/v1/channels/%s/voice", ""},
		{"socket", http.MethodGet, "/v1/voice/ws?channel=%s", ""},
	}
	for _, configured := range []bool{true, false} {
		f := newVoiceFixture(t, voiceOpts{auth: AuthRequired, configured: configured})
		f.joinWithoutVoice(t)
		for _, rt := range routes {
			t.Run(fmt.Sprintf("configured=%v/%s", configured, rt.name), func(t *testing.T) {
				call := func(who, channel string) wireResult {
					return f.callREST(t, rt.method, fmt.Sprintf(rt.path, channel), f.tokens[who], rt.body)
				}
				res := call("vic", "ops")
				if res.status != http.StatusForbidden || errCode(t, res.body) != schema.ErrorCodeVoiceNotAllowed {
					t.Errorf("member without voice: %d %s, want 403 %s", res.status, res.body, schema.ErrorCodeVoiceNotAllowed)
				}
				unknown := call("ann", "nosuch")
				if got := call("vic", "ops2"); got != unknown || got.status != http.StatusNotFound {
					t.Errorf("non-member without voice: %+v, want the unknown-channel answer %+v", got, unknown)
				}
			})
		}
		if calls, _ := f.lk.requests(); calls != 0 {
			t.Errorf("configured=%v: %d requests reached LiveKit", configured, calls)
		}
		if f.rowCount(t) != 0 {
			t.Errorf("configured=%v: a room row was made", configured)
		}
		denied := 0
		for _, e := range f.audits(t, "access_denied") {
			if e.Actor == fmt.Sprintf("principal:%d", f.ids["vic"]) && strings.Contains(e.Detail, schema.ErrorCodeVoiceNotAllowed) {
				denied++
			}
		}
		if denied == 0 {
			t.Errorf("configured=%v: the refusals were not audited", configured)
		}
	}
}
