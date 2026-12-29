package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// The agent branch of the voice routes (issue #3242), over the scripted
// LiveKit. Every test here opens the stop itself (admitAgents): a server as
// New makes it lets no agent in, which TestAgentVoiceIsStopped holds.

const (
	vListen = schema.ChannelPermissionVoiceListen
	vTalk   = schema.ChannelPermissionVoiceTalk
)

// admitAgents opens the stop on the fixture's server.
func (f *presenceFixture) admitAgents() { f.srv.agentVoice = true }

// voiceManifest is a manifest with voice.join and perms in ops.
func (f *presenceFixture) voiceManifest(perms ...schema.ChannelPermission) schema.PutAgentManifestRequestV1 {
	return schema.PutAgentManifestRequestV1{
		DisplayName: "robo", Tier: schema.AgentTierC,
		Capabilities: []schema.Capability{schema.CapabilityMessagesRead, schema.CapabilityVoiceJoin},
		Channels: []schema.ChannelGrant{{
			ChannelID: f.ops.ID, Permissions: append([]schema.ChannelPermission{schema.ChannelPermissionRead}, perms...),
		}},
	}
}

func (f *presenceFixture) putManifest(t *testing.T, req schema.PutAgentManifestRequestV1) {
	t.Helper()
	if _, _, err := f.srv.store.PutAgentManifest(context.Background(), "system", f.ids["robo"], req); err != nil {
		t.Fatal(err)
	}
}

// grantVoice gives robo voice.join and perms in ops, and nothing else in
// voice.
func (f *presenceFixture) grantVoice(t *testing.T, perms ...schema.ChannelPermission) {
	t.Helper()
	f.putManifest(t, f.voiceManifest(perms...))
}

// newAgentVoiceFixture is newCameraFixture with the stop open and robo
// granted perms in ops, holding a session and connected when it was granted
// any.
func newAgentVoiceFixture(t *testing.T, perms ...schema.ChannelPermission) (*presenceFixture, string) {
	t.Helper()
	f, room := newCameraFixture(t)
	f.admitAgents()
	f.grantVoice(t, perms...)
	if len(perms) != 0 {
		decodeSession(t, f.session(t, "robo", "ops"))
		f.lk.setRoom(room, mustParticipant(t, f, room, "ann"), mustParticipant(t, f, room, "ann2"),
			fakeParticipant{identity: f.identity("robo"), joinedMs: 3_000, noSubscribe: !slices.Contains(perms, vListen), listenOnly: !slices.Contains(perms, vTalk)})
	}
	return f, room
}

// passesAdmitAgents makes the passes take robo for entitled, as #3243 will,
// so that a test can go through one.
func (f *presenceFixture) passesAdmitAgents() {
	entitle := f.srv.voice.entitle
	f.srv.voice.entitle = func(ctx context.Context, identity string, channelID int64) (int64, string, error) {
		id, reason, err := entitle(ctx, identity, channelID)
		if reason == voiceReasonNotHuman {
			reason = ""
		}
		return id, reason, err
	}
}

// agentRoute is one request to a voice route, with what it needs of the
// manifest.
type agentRoute struct {
	name, method, path, body string
	talk                     bool
}

func agentRoutes() []agentRoute {
	const ops = "/v1/channels/ops/voice"
	return []agentRoute{
		{"session", http.MethodPost, ops + "/session", "", false},
		{"presence", http.MethodGet, ops, "", false},
		{"presence socket", http.MethodGet, "/v1/voice/ws?channel=ops", "", false},
		{"share", http.MethodPost, ops + "/share", "", true},
		{"share stop", http.MethodDelete, ops + "/share", "", false},
		{"camera", http.MethodPost, ops + "/camera", "", true},
		{"camera stop", http.MethodDelete, ops + "/camera", "", false},
		{"companion", http.MethodPost, ops + "/companion", companionPublish, true},
		{"companion removal", http.MethodDelete, ops + "/companion", "", false},
		{"companion audio", http.MethodPut, ops + "/companion/audio", audioSystem, true},
		{"companion audio stop", http.MethodDelete, ops + "/companion/audio", "", true},
		{"transmit", http.MethodPost, ops + "/transmit", `{"state":"started"}`, true},
		{"presence state", http.MethodPut, ops + "/presence-state", `{"participant_sid":"PA_mic","revision":1}`, true},
	}
}

func (f *presenceFixture) call(t *testing.T, who string, r agentRoute) wireResult {
	t.Helper()
	return f.callREST(t, r.method, r.path, f.tokens[who], r.body)
}

// refusedAsAgent requires the refusal every agent has always had: 403
// forbidden, one more agents_no_voice row, no token and no request to
// LiveKit.
func (f *presenceFixture) refusedAsAgent(t *testing.T, name string, do func() wireResult) wireResult {
	t.Helper()
	calls, issued := len(f.lk.calls()), len(f.audits(t, store.AuditVoiceSessionIssued))
	f.clock.Advance(2 * time.Minute) // past any coalescing
	f.srv.now = f.clock.Now
	res := do()
	if res.status != http.StatusForbidden || errCode(t, res.body) != errForbidden.Code {
		t.Errorf("%s: %d %s, want 403 forbidden", name, res.status, res.body)
	}
	denied := f.audits(t, "access_denied")
	if len(denied) == 0 || !strings.HasSuffix(denied[len(denied)-1].Detail, "reason="+denyAgentVoice) {
		t.Errorf("%s: the last access_denied row is not %s: %v", name, denyAgentVoice, denied)
	}
	if strings.Contains(res.body, "eyJ") || len(f.audits(t, store.AuditVoiceSessionIssued)) != issued {
		t.Errorf("%s: something was issued: %s", name, res.body)
	}
	if n := len(f.lk.calls()); n != calls {
		t.Errorf("%s: %d requests reached LiveKit", name, n-calls)
	}
	return res
}

// TestAgentVoiceTokens is the token grant table: the exact claims of the
// token an agent gets for each set of grants. The keys are the person's, and
// none of hidden, recorder, roomAdmin, roomCreate, roomList, canPublishData
// or canUpdateOwnMetadata is ever there and true.
func TestAgentVoiceTokens(t *testing.T) {
	const claims = `<{"iss":"devkey-not-real","sub":"%s","jti":"R","nbf":N,"exp":N,"video":{"roomJoin":true,"room":"ROOM","canSubscribe":%t,"canPublish":%t,"canPublishData":false,"canPublishSources":["microphone"],"canUpdateOwnMetadata":false},"metadata":"R"}>`
	for _, tt := range []struct {
		name         string
		perms        []schema.ChannelPermission
		listen, talk bool
		label        string
	}{
		{"listen only", []schema.ChannelPermission{vListen}, true, false, "channel:listen"},
		{"talk only", []schema.ChannelPermission{vTalk}, false, true, "channel:talk_only"},
		{"both", []schema.ChannelPermission{vListen, vTalk}, true, true, "channel:publish"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			f.admitAgents()
			f.grantVoice(t, tt.perms...)
			resp := decodeSession(t, f.session(t, "robo", "ops"))
			g := resp.Rooms[0]
			if g.CanPublish != tt.talk {
				t.Errorf("can_publish = %v, want %v", g.CanPublish, tt.talk)
			}
			decodeVoiceJWT(t, g.Token, voiceTestSecret) // the signature
			if got, want := pinned(t, g.Token), fmt.Sprintf(claims, f.identity("robo"), tt.listen, tt.talk); got != want {
				t.Errorf("claims =\n%s\nwant\n%s", got, want)
			}
			rows := f.audits(t, store.AuditVoiceSessionIssued)
			want := fmt.Sprintf("channel=%d identity=%s grants=%s", f.ops.ID, f.identity("robo"), tt.label)
			if len(rows) != 1 || rows[0].Actor != f.actor("robo") || rows[0].Detail != want {
				t.Errorf("audit rows %+v, want one with %q", rows, want)
			}
			if !slices.Contains(f.holders(t), fmt.Sprintf("%d/%d", f.ids["robo"], f.credID(t, "robo"))) {
				t.Error("the token was not recorded against the credential")
			}
			if tt.listen && tt.talk {
				// The whole of voice is a person's token, but for the name.
				ann := pinned(t, decodeSession(t, f.session(t, "ann", "ops")).Rooms[0].Token)
				if mine := strings.ReplaceAll(pinned(t, g.Token), f.identity("robo"), f.identity("ann")); mine != ann {
					t.Errorf("an agent's token is not a person's:\n%s\n%s", mine, ann)
				}
			}
		})
	}
	t.Run("none", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t)
		f.refusedAsAgent(t, "session", func() wireResult { return f.session(t, "robo", "ops") })
	})
}

// TestAgentVoiceCompanionTokens: a companion carries a person's companion
// grant and never a half the agent does not hold.
func TestAgentVoiceCompanionTokens(t *testing.T) {
	const claims = `<{"iss":"devkey-not-real","sub":"%s","jti":"R","nbf":N,"exp":N,"video":{"roomJoin":true,"room":"ROOM","canSubscribe":%t,"canPublish":%t,"canPublishData":false,"canPublishSources":[%s]}}>`
	both := []schema.ChannelPermission{vListen, vTalk}
	for _, tt := range []struct {
		name  string
		perms []schema.ChannelPermission
		body  string
		ok    bool
		// what the token says when ok
		subscribe, publish bool
		label              string
	}{
		{"both, a screen that receives", both, companionScreen, true, true, true, "companion:screen:subscribe"},
		{"both, a viewer", both, companionViewerBody, true, true, false, "companion:view"},
		{"talk only, a screen", []schema.ChannelPermission{vTalk}, companionPublish, true, false, true, "companion:screen:publish_only"},
		{"talk only, a screen that receives", []schema.ChannelPermission{vTalk}, companionScreen, false, false, false, ""},
		{"talk only, a viewer", []schema.ChannelPermission{vTalk}, companionViewerBody, false, false, false, ""},
		{"listen only, a viewer", []schema.ChannelPermission{vListen}, companionViewerBody, true, true, false, "companion:view"},
		{"listen only, a screen", []schema.ChannelPermission{vListen}, companionPublish, false, false, false, ""},
		{"listen only, a screen that receives", []schema.ChannelPermission{vListen}, companionScreen, false, false, false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, tt.perms...)
			f.passesAdmitAgents()
			f.at(200)
			f.pass(t) // so that the companion's parent has been seen
			if !tt.ok {
				f.refusedAsAgent(t, "companion", func() wireResult { return f.companion(t, "robo", "ops", tt.body) })
				return
			}
			resp := decodeCompanion(t, f.companion(t, "robo", "ops", tt.body))
			identity, sources := f.screenID("robo"), `"screen_share"`
			if !tt.publish {
				identity, sources = f.viewID("robo"), ""
			}
			if got, want := pinned(t, resp.Token), fmt.Sprintf(claims, identity, tt.subscribe, tt.publish, sources); got != want {
				t.Errorf("claims =\n%s\nwant\n%s", got, want)
			}
			rows := f.audits(t, store.AuditVoiceSessionIssued)
			if want := fmt.Sprintf("channel=%d identity=%s grants=%s", f.ops.ID, identity, tt.label); rows[len(rows)-1].Detail != want {
				t.Errorf("audit detail %q, want %q", rows[len(rows)-1].Detail, want)
			}
		})
	}
}

// TestAgentVoiceRefusals: every voice route on a channel, for an agent
// without what the route needs. The answer is one, whatever is missing,
// except that a credential nobody can vouch for says what to do about it.
func TestAgentVoiceRefusals(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name  string
		perms []schema.ChannelPermission
		// change takes something away; nil takes nothing.
		change func(t *testing.T, f *presenceFixture)
		// refused says which routes are; nil is all of them.
		refused func(r agentRoute) bool
		words   string
	}{
		{name: "no grant in the channel"},
		{name: "no voice.join", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			req := f.voiceManifest(vListen, vTalk)
			req.Capabilities = req.Capabilities[:1]
			f.putManifest(t, req)
		}},
		{name: "granted in another channel only", change: func(t *testing.T, f *presenceFixture) {
			req := f.voiceManifest()
			req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.ops2.ID, Permissions: []schema.ChannelPermission{vListen, vTalk}})
			f.putManifest(t, req)
		}},
		{name: "listen only", perms: []schema.ChannelPermission{vListen}, refused: func(r agentRoute) bool { return r.talk }},
		{name: "a temporary room", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE channels SET temporary = 1, lobby_id = ?, room_owner_id = ?, capacity = 5 WHERE id = ?", f.ops2.ID, f.ids["ann"], f.ops.ID)
		}},
		{name: "a credential made by somebody outside the channel", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			f.madeBy(t, f.ids["bob"], 0)
		}},
		{name: "a credential from before makers were recorded", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "UPDATE credentials SET made_with = NULL WHERE id = ?", f.credID(t, "robo"))
		}, words: "make the agent a new credential"},
		{name: "a sponsor who may not sponsor", perms: []schema.ChannelPermission{vListen, vTalk}, change: func(t *testing.T, f *presenceFixture) {
			legacyExec(t, f.srv, "DELETE FROM agent_sponsors WHERE agent_id = ?", f.ids["robo"])
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, tt.perms...)
			if tt.change != nil {
				tt.change(t, f)
			}
			for _, r := range agentRoutes() {
				if tt.refused != nil && !tt.refused(r) {
					continue
				}
				res := f.refusedAsAgent(t, r.name, func() wireResult { return f.call(t, "robo", r) })
				if got := strings.Contains(res.body, "make the agent a new credential"); got != (tt.words != "") {
					t.Errorf("%s: %s, want the words about a new credential: %v", r.name, res.body, tt.words != "")
				}
			}
		})
	}
	t.Run("not a member", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["robo"]); err != nil {
			t.Fatal(err)
		}
		for _, r := range agentRoutes() {
			if res := f.call(t, "robo", r); res.status != http.StatusNotFound || errCode(t, res.body) != "channel_not_found" {
				t.Errorf("%s: %d %s, want the unknown-channel 404", r.name, res.status, res.body)
			}
		}
	})
	// The control: with everything in place no route gives that refusal.
	t.Run("granted", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		for _, r := range agentRoutes() {
			if res := f.call(t, "robo", r); res.status == http.StatusForbidden || res.status == http.StatusNotFound {
				t.Errorf("%s: %d %s for an agent with voice", r.name, res.status, res.body)
			}
		}
	})
}

// madeBy records that maker made robo's credential with the credential with
// (0: a sign-in of their own).
func (f *presenceFixture) madeBy(t *testing.T, maker, with int64) {
	t.Helper()
	legacyExec(t, f.srv, "UPDATE credentials SET issued_by = ?, made_with = ? WHERE id = ?", maker, with, f.credID(t, "robo"))
}

// TestAgentVoiceIssuer is the issuer matrix at the session route, with the
// name the audit row gives. The store's TestAgentVoiceInMakers has the
// longer chains.
func TestAgentVoiceIssuer(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name   string
		issuer string // whose act made the credential; "" is the host
		change func(t *testing.T, f *presenceFixture)
		ok     bool
	}{
		{name: "the host", ok: true},
		{name: "the agent itself", issuer: "robo", ok: true},
		{name: "an owner who is not in the channel", issuer: "root", ok: true},
		{name: "an operator in the channel with use_voice", issuer: "oper", ok: true},
		{name: "an operator without use_voice", issuer: "oper", change: func(t *testing.T, f *presenceFixture) { f.brake(t, "oper") }},
		{name: "an operator not in the channel", issuer: "oper", change: func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["oper"]); err != nil {
				t.Fatal(err)
			}
		}},
		// Everyone behind it is asked, not the nearest alone.
		{name: "an owner on a credential an outsider made", issuer: "root", change: func(t *testing.T, f *presenceFixture) {
			c, _, err := f.srv.store.CreateCredential(ctx, "system", f.root.ID, "borrowed", nil)
			if err != nil {
				t.Fatal(err)
			}
			legacyExec(t, f.srv, "UPDATE credentials SET issued_by = ? WHERE id = ?", f.ids["bob"], c.ID)
			f.madeBy(t, f.root.ID, c.ID)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			f.admitAgents()
			f.addPerson(t, "oper", true)
			f.grantVoice(t, vListen, vTalk)
			if tt.issuer != "" {
				f.madeBy(t, f.ids[tt.issuer], 0)
			}
			if tt.change != nil {
				tt.change(t, f)
			}
			if !tt.ok {
				f.refusedAsAgent(t, "session", func() wireResult { return f.session(t, "robo", "ops") })
				return
			}
			decodeSession(t, f.session(t, "robo", "ops"))
			want := fmt.Sprintf("channel=%d identity=%s grants=channel:publish", f.ops.ID, f.identity("robo"))
			if tt.issuer != "" && tt.issuer != "robo" {
				want += fmt.Sprintf(" issuer=%d", f.ids[tt.issuer])
			}
			rows := f.audits(t, store.AuditVoiceSessionIssued)
			if len(rows) != 1 || rows[0].Detail != want {
				t.Errorf("audit rows %+v, want one with %q", rows, want)
			}
		})
	}
}

// TestAgentVoiceIsAMembers: with voice granted, an agent is answered on each
// act as a member is, over the member column's cells and the voice switch.
func TestAgentVoiceIsAMembers(t *testing.T) {
	media := []schema.Permission{schema.PermUseVoice, schema.PermShareScreen, schema.PermUseCamera}
	acts := []agentRoute{}
	for _, r := range agentRoutes() {
		if slices.Contains([]string{"session", "presence", "share", "camera", "transmit"}, r.name) {
			acts = append(acts, r)
		}
	}
	codeOf := func(t *testing.T, res wireResult) string {
		t.Helper()
		if res.status < 400 {
			return fmt.Sprint(res.status)
		}
		var e schema.Error
		if err := json.Unmarshal([]byte(res.body), &e); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d %s %s", res.status, e.Code, e.Permission)
	}
	seen := map[string]bool{}
	for cells := range 1 << len(media) {
		for _, braked := range []bool{false, true} {
			t.Run(fmt.Sprintf("cells %03b braked %v", cells, braked), func(t *testing.T) {
				f, _ := newAgentVoiceFixture(t, vListen, vTalk)
				var off []schema.Permission
				// share_screen and use_camera need use_voice: the document
				// is written through the store, which orders them.
				for i := len(media) - 1; i >= 0; i-- {
					if cells&(1<<i) == 0 || cells&1 == 0 {
						off = append(off, media[i])
					}
				}
				if len(off) != 0 {
					f.setCells(t, off, schema.PermissionRoleMember)
				}
				if braked {
					f.brake(t, "ann2")
					f.brake(t, "robo")
				}
				for _, r := range acts {
					want, got := codeOf(t, f.call(t, "ann2", r)), codeOf(t, f.call(t, "robo", r))
					if got != want {
						t.Errorf("%s: agent %q, member %q", r.name, got, want)
					}
					seen[r.name+want] = true
				}
			})
		}
	}
	if !seen["share200"] || !seen["camera200"] || len(seen) < 2*len(acts) {
		t.Errorf("the table never varied: %v", seen)
	}
}

// TestAgentVoiceCaps: an agent's share and camera count to the room's caps,
// against people and against it.
func TestAgentVoiceCaps(t *testing.T) {
	for _, tt := range []struct {
		name, path, code string
		cap              int
	}{
		{"share", "/v1/channels/ops/voice/share", schema.ErrorCodeVoiceShareFull, voiceShareCap},
		{"camera", "/v1/channels/ops/voice/camera", schema.ErrorCodeVoiceCameraFull, voiceCameraCap},
	} {
		for _, agentLast := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, agent last %v", tt.name, agentLast), func(t *testing.T) {
				f, room := newAgentVoiceFixture(t, vListen, vTalk)
				names := []string{"ann", "ann2"}
				for i := range tt.cap - 2 {
					name := fmt.Sprintf("member-%d", i)
					f.addSharer(t, room, name, int64(4_000+i))
					names = append(names, name)
				}
				if agentLast {
					names = append(names, "robo")
				} else {
					names = append([]string{"robo"}, names...)
				}
				for i, who := range names {
					res := f.callREST(t, http.MethodPost, tt.path, f.tokens[who], "")
					if i < tt.cap && res.status != http.StatusOK {
						t.Fatalf("claim %d, by %s: %d %s", i+1, who, res.status, res.body)
					}
					if i == tt.cap && (res.status != http.StatusConflict || errCode(t, res.body) != tt.code) {
						t.Errorf("claim %d, by %s: %d %s, want 409 %s", i+1, who, res.status, res.body, tt.code)
					}
				}
			})
		}
	}
}

// TestAgentPermissionWrites: LiveKit replaces a permission whole, so what
// conchd writes for a share or a camera must not give an agent the half of
// voice it was not granted.
func TestAgentPermissionWrites(t *testing.T) {
	const (
		mic    = "[MICROPHONE]"
		share  = "[MICROPHONE,SCREEN_SHARE,SCREEN_SHARE_AUDIO]"
		camera = "[MICROPHONE,CAMERA]"
	)
	for _, tt := range []struct {
		name  string
		perms []schema.ChannelPermission
		sub   bool
	}{
		{"talk only", []schema.ChannelPermission{vTalk}, false},
		{"both", []schema.ChannelPermission{vListen, vTalk}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, tt.perms...)
			f.mustClaim(t, "robo")
			f.mustStop(t, "robo")
			f.mustCamera(t, "robo", "")
			if res := f.camera(t, http.MethodDelete, "robo", "ops", ""); res.status != http.StatusNoContent {
				t.Fatalf("camera stop: %d %s", res.status, res.body)
			}
			var want []string
			for _, src := range []string{share, mic, camera, mic} {
				want = append(want, fmt.Sprintf("robo pub=true sub=%v %s", tt.sub, src))
			}
			if got := f.updatesLog("robo"); !slices.Equal(got, want) {
				t.Errorf("updates =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
	// Narrowed to listening while it shares: the withdrawal leaves it no
	// microphone.
	t.Run("narrowed while sharing", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vListen, vTalk)
		f.mustClaim(t, "robo")
		f.grantVoice(t, vListen)
		f.mustStop(t, "robo")
		got := f.updatesLog("robo")
		if want := "robo pub=false sub=true " + mic; got[len(got)-1] != want {
			t.Errorf("last update %q, want %q", got[len(got)-1], want)
		}
	})
	// A person in the same room is written as ever.
	t.Run("a person beside an agent", func(t *testing.T) {
		f, _ := newAgentVoiceFixture(t, vTalk)
		f.mustClaim(t, "ann")
		f.mustCamera(t, "ann2", "")
		want := []string{"ann pub=true sub=true " + share, "ann2 pub=true sub=true " + camera}
		if got := f.updatesLog("ann", "ann2"); !slices.Equal(got, want) {
			t.Errorf("updates = %v, want %v", got, want)
		}
	})
}

// TestAgentVoiceLostMeanwhile: what an agent loses while LiveKit is being
// asked is found before the token is signed, and what is narrowed narrows it.
func TestAgentVoiceLostMeanwhile(t *testing.T) {
	ctx := context.Background()
	var cred int64 // the running case's credential of robo's
	for _, tt := range []struct {
		name   string
		change func(t *testing.T, f *presenceFixture)
		status int
		code   string
	}{
		{"the grant", func(t *testing.T, f *presenceFixture) { f.grantVoice(t) }, 403, "forbidden"},
		{"the issuer's voice", func(t *testing.T, f *presenceFixture) { f.brake(t, "oper") }, 403, "forbidden"},
		{"the agent's switch", func(t *testing.T, f *presenceFixture) { f.brake(t, "robo") }, 403, schema.ErrorCodeVoiceNotAllowed},
		{"the credential", func(t *testing.T, f *presenceFixture) {
			if err := f.srv.store.RevokeCredential(ctx, "system", cred); err != nil {
				t.Error(err)
			}
		}, 404, "channel_not_found"},
		{"the channel", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["robo"]); err != nil {
				t.Error(err)
			}
		}, 404, "channel_not_found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			f.admitAgents()
			f.addPerson(t, "oper", true)
			f.grantVoice(t, vListen, vTalk)
			f.madeBy(t, f.ids["oper"], 0)
			cred = f.credID(t, "robo")
			f.lk.setOnCreate(func(string) { tt.change(t, f) })
			res := f.session(t, "robo", "ops")
			if res.status != tt.status || errCode(t, res.body) != tt.code || strings.Contains(res.body, "eyJ") {
				t.Errorf("%d %s, want %d %s and no token", res.status, res.body, tt.status, tt.code)
			}
			if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != 0 {
				t.Errorf("%d sessions issued", n)
			}
		})
	}
	// A companion is what it was asked for or nothing: never signed with a
	// half the agent has lost since the body was read.
	for _, tt := range []struct {
		name, body string
		left       schema.ChannelPermission
	}{
		{"a screen, narrowed to listening", companionPublish, vListen},
		{"a screen that receives, narrowed to talking", companionScreen, vTalk},
		{"a viewer, narrowed to talking", companionViewerBody, vTalk},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, _ := newAgentVoiceFixture(t, vListen, vTalk)
			f.passesAdmitAgents()
			f.at(200)
			f.pass(t)
			issued, narrowed := len(f.audits(t, store.AuditVoiceSessionIssued)), false
			f.lk.setOnCreate(func(string) { narrowed = true; f.grantVoice(t, tt.left) })
			res := f.companion(t, "robo", "ops", tt.body)
			if !narrowed {
				t.Fatal("the grant was never narrowed: LiveKit was not asked for the room")
			}
			if res.status != http.StatusForbidden || errCode(t, res.body) != errForbidden.Code || strings.Contains(res.body, "eyJ") {
				t.Errorf("%d %s, want 403 forbidden and no token", res.status, res.body)
			}
			if n := len(f.audits(t, store.AuditVoiceSessionIssued)); n != issued {
				t.Errorf("%d more sessions issued", n-issued)
			}
		})
	}
	t.Run("narrowed to listening", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		f.admitAgents()
		f.grantVoice(t, vListen, vTalk)
		f.lk.setOnCreate(func(string) { f.grantVoice(t, vListen) })
		g := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]
		video := decodeVoiceJWT(t, g.Token, voiceTestSecret)["video"].(map[string]any)
		if g.CanPublish || video["canPublish"] != false || video["canSubscribe"] != true {
			t.Errorf("grant %v, claims %v; want listening alone", g.CanPublish, video)
		}
		if rows := f.audits(t, store.AuditVoiceSessionIssued); len(rows) != 1 || !strings.HasSuffix(rows[0].Detail, "grants=channel:listen") {
			t.Errorf("audit rows %+v, want what was issued", rows)
		}
	})
}

// TestAgentVoiceSessionLimit: the fixed bound on an agent's tokens holds
// whatever the manifest says of voice.join, across the session and both
// companions, and only the manifest's limit is the manifest's (D-B4-5).
func TestAgentVoiceSessionLimit(t *testing.T) {
	withLimit := func(f *presenceFixture, limits ...schema.RateLimit) schema.PutAgentManifestRequestV1 {
		req := f.voiceManifest(vListen, vTalk)
		req.RateLimits = limits
		return req
	}
	loose := schema.RateLimit{Capability: schema.CapabilityVoiceJoin, Max: 1_000_000, WindowSeconds: 1}
	for _, tt := range []struct {
		name   string
		limits []schema.RateLimit
		// then replaces the manifest after ten tokens: a limit loosened or
		// taken away while the agent is at work.
		then *[]schema.RateLimit
	}{
		{name: "no limit in the manifest"},
		{name: "a looser one", limits: []schema.RateLimit{loose}},
		{name: "one loosened meanwhile", limits: []schema.RateLimit{{Capability: schema.CapabilityVoiceJoin, Max: 30, WindowSeconds: 60}}, then: &[]schema.RateLimit{loose}},
		{name: "one taken away meanwhile", limits: []schema.RateLimit{{Capability: schema.CapabilityVoiceJoin, Max: 30, WindowSeconds: 60}}, then: &[]schema.RateLimit{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
			f.admitAgents()
			f.srv.now = f.clock.Now
			f.putManifest(t, withLimit(f, tt.limits...))
			for i := range agentVoiceSessionLimit.Max {
				if i == 10 && tt.then != nil {
					f.putManifest(t, withLimit(f, *tt.then...))
				}
				// Every kind of token counts: the viewer's too.
				if i%2 == 1 {
					decodeCompanion(t, f.companion(t, "robo", "ops", companionViewerBody))
				} else {
					decodeSession(t, f.session(t, "robo", "ops"))
				}
			}
			calls := len(f.lk.calls())
			for name, do := range map[string]func() wireResult{
				"session":   func() wireResult { return f.session(t, "robo", "ops") },
				"companion": func() wireResult { return f.companion(t, "robo", "ops", companionViewerBody) },
			} {
				if res := do(); res.status != http.StatusTooManyRequests || errCode(t, res.body) != schema.ErrorCodeRateLimited {
					t.Errorf("%s 21: %d %s, want 429 rate_limited", name, res.status, res.body)
				}
			}
			if n := len(f.lk.calls()); n != calls {
				t.Errorf("a refused request reached LiveKit %d times", n-calls)
			}
			rows := f.audits(t, store.AuditAgentRateLimited)
			if len(rows) == 0 || !strings.HasPrefix(rows[0].Detail, "capability=voice_session_issue max=20 window_seconds=60") {
				t.Errorf("rate-limit rows %+v", rows)
			}
			// A person is not counted, nor held up by it.
			for range agentVoiceSessionLimit.Max + 1 {
				decodeSession(t, f.session(t, "ann", "ops"))
			}
			f.clock.Advance(time.Minute)
			decodeSession(t, f.session(t, "robo", "ops"))
		})
	}
	t.Run("the manifest's own, tighter", func(t *testing.T) {
		f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
		f.admitAgents()
		f.srv.now = f.clock.Now
		f.putManifest(t, withLimit(f, schema.RateLimit{Capability: schema.CapabilityVoiceJoin, Max: 2, WindowSeconds: 60}))
		// A refused call spends nothing: the switch is off for these.
		f.brake(t, "robo")
		for range 3 {
			if res := f.session(t, "robo", "ops"); res.status != http.StatusForbidden {
				t.Fatalf("braked: %d %s", res.status, res.body)
			}
		}
		legacyExec(t, f.srv, "UPDATE principals SET voice_allowed = 1 WHERE id = ?", f.ids["robo"])
		decodeSession(t, f.session(t, "robo", "ops"))
		// Every route that admits by the manifest spends, a read as well.
		if res := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice", f.tokens["robo"], ""); res.status != http.StatusOK {
			t.Fatalf("presence: %d %s", res.status, res.body)
		}
		for _, r := range append(agentRoutes(), agentRoute{"occupancy", http.MethodGet, "/v1/voice/occupancy", "", false}) {
			if res := f.call(t, "robo", r); res.status != http.StatusTooManyRequests {
				t.Errorf("%s past the manifest's limit: %d %s, want 429", r.name, res.status, res.body)
			}
		}
	})
}

// TestAgentOccupancy: an agent is told of the channels it holds voice in,
// and refused when it holds it nowhere.
func TestAgentOccupancy(t *testing.T) {
	ctx := context.Background()
	f, _ := newAgentVoiceFixture(t, vTalk)
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops2.ID, f.ids["robo"], 0); err != nil {
		t.Fatal(err)
	}
	list := func() []int64 {
		t.Helper()
		res, doc := f.getOccupancy(t, "robo")
		if res.status != http.StatusOK {
			t.Fatalf("occupancy: %d %s", res.status, res.body)
		}
		var ids []int64
		for _, c := range doc.Channels {
			ids = append(ids, c.ChannelID)
		}
		return ids
	}
	if got := list(); !slices.Equal(got, []int64{f.ops.ID}) {
		t.Errorf("channels %v, want ops alone: it is in ops2 without voice", got)
	}
	req := f.voiceManifest(vListen)
	req.Channels = append(req.Channels, schema.ChannelGrant{ChannelID: f.ops2.ID, Permissions: []schema.ChannelPermission{vTalk}})
	f.putManifest(t, req)
	if got := list(); !slices.Equal(got, []int64{f.ops.ID, f.ops2.ID}) {
		t.Errorf("channels %v, want both", got)
	}
	f.brake(t, "robo")
	if res := f.callREST(t, http.MethodGet, "/v1/voice/occupancy", f.tokens["robo"], ""); res.status != http.StatusForbidden || errCode(t, res.body) != schema.ErrorCodeVoiceNotAllowed {
		t.Errorf("braked: %d %s, want 403 voice_not_allowed", res.status, res.body)
	}
	legacyExec(t, f.srv, "UPDATE principals SET voice_allowed = 1")
	f.grantVoice(t)
	for _, path := range []string{"/v1/voice/occupancy", "/v1/voice/occupancy/ws"} {
		f.refusedAsAgent(t, path, func() wireResult { return f.callREST(t, http.MethodGet, path, f.tokens["robo"], "") })
	}
}

// TestAgentVoiceSockets: an agent opens the presence and occupancy sockets,
// and one whose grant has gone is closed, or told of nothing, at the next
// re-check.
func TestAgentVoiceSockets(t *testing.T) {
	f, _ := newAgentVoiceFixture(t, vListen)
	f.srv.credRecheckInterval = 20 * time.Millisecond
	ts := httptest.NewServer(f.srv.Handler())
	defer ts.Close()
	base := "ws" + strings.TrimPrefix(ts.URL, "http")
	conn, _, err := dialVoice(t, base, "ops", f.tokens["robo"])
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	if doc := readPresence(t, conn); doc.ChannelID != f.ops.ID {
		t.Fatalf("presence %+v", doc)
	}
	if res := callWS(t, base, "/v1/voice/occupancy/ws", f.tokens["robo"]); res.status != http.StatusSwitchingProtocols {
		t.Errorf("occupancy socket: %d %s", res.status, res.body)
	}
	f.grantVoice(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for {
		if _, _, err = conn.Read(ctx); err != nil {
			break
		}
	}
	if !strings.Contains(err.Error(), "no longer allowed in this channel's voice") {
		t.Errorf("the socket ended with %v, want the voice check's words", err)
	}
	if res := callWS(t, base, "/v1/voice/ws?channel=ops", f.tokens["robo"]); res.status != http.StatusForbidden {
		t.Errorf("opened again: %d %s, want 403", res.status, res.body)
	}
}

// TestAgentVoicePreferences: voice.join and a credential the agent made.
func TestAgentVoicePreferences(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired})
	f.admitAgents()
	get := func() wireResult { return f.callREST(t, http.MethodGet, voicePreferencesPath, f.tokens["robo"], "") }
	f.grantVoice(t)
	if res := get(); res.status != http.StatusForbidden || errCode(t, res.body) != schema.ErrorCodeOwnSignInRequired {
		t.Errorf("on a credential the host made: %d %s, want 403 own_sign_in_required", res.status, res.body)
	}
	legacyExec(t, f.srv, "UPDATE credentials SET self_made = 1 WHERE id = ?", f.credID(t, "robo"))
	if res := get(); res.status != http.StatusOK {
		t.Errorf("on its own: %d %s", res.status, res.body)
	}
	put := f.callREST(t, http.MethodPut, voicePreferencesPath, f.tokens["robo"], fmt.Sprintf(`{"volumes":[{"principal_id":%d,"volume_percent":50}]}`, f.ids["ann"]))
	if put.status != http.StatusOK {
		t.Errorf("put: %d %s", put.status, put.body)
	}
	req := f.voiceManifest(vListen, vTalk)
	req.Capabilities = req.Capabilities[:1]
	f.putManifest(t, req)
	f.refusedAsAgent(t, "without voice.join", get)
}

// TestAgentVoiceReachesNoFurther: voice grants open the voice of a channel.
// Private calls, conversations and removing somebody from voice refuse an
// agent as before, and so does a request the admin door makes for it.
func TestAgentVoiceReachesNoFurther(t *testing.T) {
	f, _ := newAgentVoiceFixture(t, vListen, vTalk)
	checked := 0
	for pattern, exp := range routeExpectations {
		e, guarded := routeAgentRefusedElsewhere[pattern]
		if guarded = guarded && e.by == refusedByGuard; !guarded && pattern != "DELETE /v1/channels/{channel}/voice/participants/{principal_id}" {
			continue
		}
		checked++
		path := strings.ReplaceAll(exp.path, "/channels/general/", "/channels/ops/")
		if res := f.callREST(t, routeMethod(pattern), path, f.tokens["robo"], exp.body); res.status != http.StatusForbidden || errCode(t, res.body) != errForbidden.Code {
			t.Errorf("%s: %d %s, want 403 forbidden", pattern, res.status, res.body)
		}
	}
	if checked < 10 {
		t.Errorf("%d routes checked, want the calls, the conversations and the removal", checked)
	}

	robo, err := f.srv.store.PrincipalByID(context.Background(), f.ids["robo"])
	if err != nil {
		t.Fatal(err)
	}
	const pattern = "GET /v1/channels/{channel}/voice"
	ctx := withCredentialID(withCaller(context.Background(), robo), f.credID(t, "robo"))
	for _, dispatched := range []bool{false, true} {
		rctx := ctx
		if dispatched {
			rctx = withAdminDispatch(ctx, adminDispatch{pattern: pattern})
		}
		r := httptest.NewRequest(http.MethodGet, "/v1/channels/ops/voice", nil).WithContext(rctx)
		r.SetPathValue("channel", "ops")
		r.Pattern = pattern
		rec := httptest.NewRecorder()
		f.srv.handleVoicePresence(rec, r)
		if want := map[bool]int{false: 200, true: 403}[dispatched]; rec.Code != want {
			t.Errorf("dispatched by the admin door %v: %d %s, want %d", dispatched, rec.Code, rec.Body, want)
		}
	}
}

// TestAgentVoiceStopHoldsBelowTheRoutes: with the stop in place nothing under
// the routes signs a token for an agent or lets its claim through either.
func TestAgentVoiceStopHoldsBelowTheRoutes(t *testing.T) {
	f, room := newAgentVoiceFixture(t, vListen, vTalk)
	f.srv.agentVoice = agentVoiceReady
	robo, err := f.srv.store.PrincipalByID(context.Background(), f.ids["robo"])
	if err != nil {
		t.Fatal(err)
	}
	ctx := withCredentialID(withCaller(context.Background(), robo), f.credID(t, "robo"))
	if resp, _, err := f.srv.voiceSession(ctx, robo, f.ops); err == nil || len(resp.Rooms) != 0 {
		t.Errorf("voiceSession = %+v, %v, want a refusal", resp, err)
	}
	stored, err := f.srv.store.ChannelVoiceRoom(ctx, f.ops.ID)
	if err != nil || stored.RoomName != room {
		t.Fatalf("room %+v, %v", stored, err)
	}
	if _, err := f.srv.voice.claimShare(ctx, stored, robo.ID, nil); err == nil {
		t.Error("a share was granted")
	}
	if _, err := f.srv.voice.claimCamera(ctx, stored, robo.ID, nil); err == nil {
		t.Error("a camera was granted")
	}
}

// TestPassesStillPutAgentsOut records why the stop is there. Every pass takes
// an agent out of a room for being one, whether or not it has lost anything,
// and the holder check gives everybody a new room for it. So what takes voice
// from an agent does remove it, and so does nothing at all. When #3243 gives
// agents a rule of their own, the first row changes.
func TestPassesStillPutAgentsOut(t *testing.T) {
	ctx := context.Background()
	for _, tt := range []struct {
		name string
		lose func(t *testing.T, f *presenceFixture)
	}{
		{"nothing lost", func(*testing.T, *presenceFixture) {}},
		{"the grant removed", func(t *testing.T, f *presenceFixture) { f.grantVoice(t) }},
		{"the switch off", func(t *testing.T, f *presenceFixture) { f.brake(t, "robo") }},
		{"disabled", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.DisablePrincipal(ctx, "system", f.ids["robo"]); err != nil {
				t.Fatal(err)
			}
		}},
		{"the credential revoked", func(t *testing.T, f *presenceFixture) {
			if err := f.srv.store.RevokeCredential(ctx, "system", f.credID(t, "robo")); err != nil {
				t.Fatal(err)
			}
		}},
		{"the issuer's voice off", func(t *testing.T, f *presenceFixture) { f.brake(t, "oper") }},
		{"the issuer out of the channel", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["oper"]); err != nil {
				t.Fatal(err)
			}
		}},
		{"removed from the channel", func(t *testing.T, f *presenceFixture) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.ids["robo"]); err != nil {
				t.Fatal(err)
			}
		}},
		{"the channel archived", func(t *testing.T, f *presenceFixture) {
			if res := f.putArchived(t, true); res.status != http.StatusOK {
				t.Fatalf("archive: %d %s", res.status, res.body)
			}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newAgentVoiceFixture(t, vListen, vTalk)
			f.addPerson(t, "oper", true)
			f.madeBy(t, f.ids["oper"], 0)
			tt.lose(t, f)
			f.at(500)
			f.pass(t)
			if f.lk.in(room, f.identity("robo")) {
				t.Error("the agent is still in the room after a pass")
			}
		})
	}
	t.Run("and the room is rotated for everybody", func(t *testing.T) {
		f, room := newAgentVoiceFixture(t, vListen, vTalk)
		f.sweep(t)
		if next := f.room(t, f.ops); next == room {
			t.Error("the room was kept: if agents hold a room now, #3243 has landed")
		}
	})
}

// TestAgentVoiceSecrets: no token and no secret is in a log line or an audit
// row, whatever an agent asks.
func TestAgentVoiceSecrets(t *testing.T) {
	f, _ := newAgentVoiceFixture(t, vListen, vTalk)
	f.passesAdmitAgents()
	f.at(200)
	f.pass(t)
	tokens := []string{
		decodeSession(t, f.session(t, "robo", "ops")).Rooms[0].Token,
		decodeCompanion(t, f.companion(t, "robo", "ops", companionPublish)).Token,
		decodeCompanion(t, f.companion(t, "robo", "ops", companionViewerBody)).Token,
	}
	for _, r := range agentRoutes() {
		f.call(t, "robo", r)
	}
	f.grantVoice(t)
	for _, r := range agentRoutes() {
		f.call(t, "robo", r)
	}
	rec := f.do(t, http.MethodPost, "/v1/channels/ops/voice/session", f.tokens["ann"], "")
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	text := f.logs.buf.String()
	for _, e := range f.audit(t) {
		text += e.Actor + e.Action + e.Subject + e.Detail + "\n"
	}
	for _, secret := range append(tokens, f.tokens["robo"], voiceTestSecret, "eyJ") {
		if strings.Contains(text, secret) {
			t.Errorf("a secret of %d characters is in the logs or the audit log", len(secret))
		}
	}
}

// TestVoiceJoinLimitLoosenedByScopeRequest is what a scope request does to a
// rate limit on voice.join today (issue #3242's open question). The sponsor,
// an operator, asks for a write that only loosens or removes it; it is a
// widening, so it is held; another operator's approval, not an owner's, is
// enough to apply it. It gives no voice grant. The fixed limit on tokens
// (agentVoiceSessionLimit) stays where it was; no other route of voice is
// bounded by that one.
func TestVoiceJoinLimitLoosenedByScopeRequest(t *testing.T) {
	ctx := context.Background()
	for name, limits := range map[string][]schema.RateLimit{
		"loosened": {{Capability: schema.CapabilityVoiceJoin, Max: 1_000_000, WindowSeconds: 1}},
		"removed":  nil,
	} {
		t.Run(name, func(t *testing.T) {
			f := newScopeChain(t)
			f.srv.agentVoice = true
			req := f.manifest(f.c)
			req.Capabilities = append(req.Capabilities, schema.CapabilityVoiceJoin)
			req.Channels[0].Permissions = append(req.Channels[0].Permissions, vListen)
			req.RateLimits = []schema.RateLimit{{Capability: schema.CapabilityVoiceJoin, Max: 5, WindowSeconds: 60}}
			if _, _, err := f.srv.store.PutAgentManifest(ctx, "system", f.scout.ID, req); err != nil {
				t.Fatal(err)
			}
			req.RateLimits = limits
			held := f.held(t, req)
			if rec := f.decideAs(t, f.ritaTok, held.ApprovalID, store.AgentScopeApproveOption); rec.Code != http.StatusOK {
				t.Fatalf("rita's decision = %d %s", rec.Code, rec.Body)
			}
			if rec := f.apply(t, f.sponsorTok, held.ID); rec.Code != http.StatusOK {
				t.Fatalf("apply = %d %s", rec.Code, rec.Body)
			}
			m, err := f.srv.store.AgentManifestByPrincipal(ctx, f.scout.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(m.RateLimits, limits) {
				t.Errorf("rate limits = %+v, want %+v", m.RateLimits, limits)
			}
			if !m.AllowsChannel(f.c.ID, vListen) || m.AllowsChannel(f.c.ID, vTalk) {
				t.Errorf("channels = %+v, want voice_listen in c as before", m.Channels)
			}
			// Token by token, as both routes that sign one spend.
			now := time.Now()
			f.srv.now = func() time.Time { return now }
			for i := range agentVoiceSessionLimit.Max + 1 {
				rec := httptest.NewRecorder()
				ok := f.srv.agentVoiceIssue(rec, httptest.NewRequest(http.MethodPost, "/v1/channels/c/voice/session", nil), f.scout)
				if want := i < agentVoiceSessionLimit.Max; ok != want {
					t.Errorf("token %d allowed = %v (%d), want %v", i+1, ok, rec.Code, want)
				}
			}
		})
	}
}
