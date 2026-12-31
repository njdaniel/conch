package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Tests of the moderator's mute (issue #3607, docs/design/moderation.md §12),
// over the scripted LiveKit: who may, what each place of §12.3 writes, the
// passes, tokens, reports and presence. What a real LiveKit does with the
// permissions is e2e/voice's and e2e/isolation's.

// ---------------------------------------------------------------------------
// Fixture additions

func mutePath(channel string, target int64) string {
	return fmt.Sprintf("/v1/channels/%s/voice/participants/%d/mute", channel, target)
}

// moderate sends the mute (PUT) or the lift (DELETE) of target in ops as who.
func (f *presenceFixture) moderate(t *testing.T, method, who, target string) wireResult {
	t.Helper()
	return f.callREST(t, method, mutePath("ops", f.ids[target]), f.tokens[who], "")
}

// mustMute has root mute (or lift, with on false) target in ops.
func (f *presenceFixture) mustMute(t *testing.T, target string, on bool) {
	t.Helper()
	method := http.MethodPut
	if !on {
		method = http.MethodDelete
	}
	if res := f.moderate(t, method, "root", target); res.status != http.StatusNoContent || res.body != "" {
		t.Fatalf("%s mute of %s = %d %q, want 204 and no body", method, target, res.status, res.body)
	}
}

// saveMute writes or lifts target's mute in ops underneath the route, so that
// only a pass or the next writer of a permission can find it.
func (f *presenceFixture) saveMute(t *testing.T, target string, on bool) {
	t.Helper()
	write := f.srv.store.MuteInVoice
	if !on {
		write = f.srv.store.UnmuteInVoice
	}
	if changed, err := write(context.Background(), "system", f.ops.ID, f.ids[target], 0); err != nil || !changed {
		t.Fatalf("save the mute of %s (%v) = %v, %v", target, on, changed, err)
	}
}

// muteReadsFail makes the reads of who is muted fail: a pass's, and the one
// before a permission or a token.
func (f *presenceFixture) muteReadsFail(pass, write bool) {
	p := f.srv.voice
	p.mutedIn, p.voiceMuted = f.srv.store.VoiceMutedIn, f.srv.store.VoiceMuted
	if pass {
		p.mutedIn = func(context.Context, int64) ([]int64, error) { return nil, errors.New("no mutes to read") }
	}
	if write {
		p.voiceMuted = func(context.Context, int64, int64) (bool, error) { return false, errors.New("no mute to read") }
	}
}

// micOpen reports whether the fake LiveKit lets who's connection to room
// publish a microphone, and whether one is published.
func (f *presenceFixture) micOpen(t *testing.T, room, who string) (granted, published bool) {
	t.Helper()
	p := mustParticipant(t, f, room, who)
	return !p.listenOnly && !p.noMicrophone, p.published
}

// listenersIn has the poller take room for one where not everybody may publish,
// as it will a net's.
func (f *presenceFixture) listenersIn(room string) {
	p := f.srv.voice
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rooms[room].publishes = false
}

// requireMic fails unless who's microphone in room is granted, or not, as want.
func (f *presenceFixture) requireMic(t *testing.T, when, room, who string, want bool) {
	t.Helper()
	if granted, published := f.micOpen(t, room, who); granted != want || (published && !want) {
		t.Errorf("%s: %s's microphone is granted %v and published %v, want granted %v", when, who, granted, published, want)
	}
}

// muteRowsOf is the audit trail of mutes as "actor action target".
func (f *presenceFixture) muteRowsOf(t *testing.T) []string {
	t.Helper()
	names := map[string]string{"system": "system"}
	for name, id := range f.ids {
		names[fmt.Sprintf("principal:%d", id)] = name
	}
	out := []string{}
	for _, e := range f.audit(t) {
		if e.Action != schema.AuditActionVoiceServerMuted && e.Action != schema.AuditActionVoiceServerUnmuted {
			continue
		}
		if !strings.HasPrefix(e.Subject, "channel:") {
			t.Errorf("%s has subject %q", e.Action, e.Subject)
		}
		out = append(out, names[e.Actor]+" "+strings.TrimPrefix(e.Action, "voice_server_")+" "+names[strings.Replace(e.Detail, "=", ":", 1)])
	}
	return out
}

func (f *presenceFixture) presenceV3(t *testing.T, who string) schema.VoicePresenceV3 {
	t.Helper()
	res := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice?schema="+schema.VoicePresenceSchemaV3, f.tokens[who], "")
	if res.status != http.StatusOK {
		t.Fatalf("%s reads v3 presence: %d %s", who, res.status, res.body)
	}
	var doc schema.VoicePresenceV3
	strict(t, res.body, &doc)
	if err := doc.Validate(); err != nil {
		t.Fatalf("v3 presence %s does not validate: %v", res.body, err)
	}
	return doc
}

// shownMuted names who v3 presence shows muted for everyone, with a "*" after
// whoever any version shows transmitting.
func (f *presenceFixture) shownMuted(t *testing.T) string {
	t.Helper()
	live := map[int64]bool{}
	for _, r := range f.snap(t, f.ops).Rooms {
		for _, p := range r.Participants {
			live[p.PrincipalID] = live[p.PrincipalID] || p.Transmitting
		}
	}
	for _, r := range f.presenceV2(t, "ann2").Rooms {
		for _, p := range r.Participants {
			live[p.PrincipalID] = live[p.PrincipalID] || p.Transmitting
		}
	}
	var out []string
	for _, r := range f.presenceV3(t, "ann2").Rooms {
		for _, p := range r.Participants {
			if !p.CanPublish {
				t.Errorf("presence v3 says %d cannot publish: that is about their right, not a mute", p.PrincipalID)
			}
			if !p.ServerMuted {
				continue
			}
			for name, id := range f.ids {
				if id == p.PrincipalID {
					if p.Transmitting || live[id] {
						name += "*"
					}
					out = append(out, name)
				}
			}
		}
	}
	slices.Sort(out)
	return strings.Join(out, ",")
}

// ---------------------------------------------------------------------------
// Who may

// TestVoiceMuteActorMatrix: the three routes answer every standing as a
// removal from voice does, and say nothing about the target to anybody
// without it: the same answer for a member, a stranger and nobody.
func TestVoiceMuteActorMatrix(t *testing.T) {
	const ok = http.StatusNoContent
	tests := []struct {
		name, actor, channel string
		want                 int
	}{
		{"owner operator", "root", "ops", ok},
		{"non-owner operator, not a member", "op2", "ops", ok},
		{"manager of the channel", "mgr", "ops", ok},
		{"manager of another channel, a member here", "ann", "ops", http.StatusForbidden},
		{"manager of another channel, not a member here", "mgr2", "ops", http.StatusNotFound},
		{"plain member", "plain", "ops", http.StatusForbidden},
		{"non-member", "bob", "ops", http.StatusNotFound},
		{"agent", "robo", "ops", http.StatusForbidden},
		{"unknown channel", "root", "nosuch", http.StatusNotFound},
		{"unknown channel, plain member", "plain", "nosuch", http.StatusNotFound},
	}
	f := newVoiceKickFixture(t, presenceOpts{auth: AuthRequired})
	targets := map[string]int64{"nobody": 99999}
	for _, who := range []string{"ann2", "mgr", "mgr2", "robo", "bob", "op2"} {
		targets[who] = f.ids[who]
	}
	members := []string{"ann2", "mgr", "robo"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := len(f.muteRowsOf(t))
			// With no standing: what the removal says, for every target and
			// every route.
			kick := f.kick(t, tt.actor, tt.channel, targets["ann2"])
			for name, id := range targets {
				for _, method := range []string{http.MethodPut, http.MethodDelete} {
					got := f.callREST(t, method, mutePath(tt.channel, id), f.tokens[tt.actor], "")
					want, wantCode := tt.want, ""
					if tt.want == ok && !slices.Contains(members, name) {
						want, wantCode = http.StatusNotFound, "principal_not_found"
					}
					if tt.want == ok && method == http.MethodDelete && tt.actor == name && tt.actor == "mgr" {
						want, wantCode = http.StatusForbidden, "forbidden"
					}
					if got.status != want || (wantCode != "" && errCode(t, got.body) != wantCode) {
						t.Errorf("%s %s = %d %s, want %d %s", method, name, got.status, got.body, want, wantCode)
					}
					if tt.want != ok && got != kick {
						t.Errorf("%s %s = %+v, a removal answers %+v", method, name, got, kick)
					}
				}
			}
			list := f.callREST(t, http.MethodGet, "/v1/channels/"+tt.channel+"/voice/mutes", f.tokens[tt.actor], "")
			if tt.want != ok && list != kick {
				t.Errorf("the list = %+v, a removal answers %+v", list, kick)
			}
			if tt.want == ok && list.status != http.StatusOK {
				t.Errorf("the list = %d %s", list.status, list.body)
			}
			if tt.want != ok && len(f.muteRowsOf(t)) != before {
				t.Error("a refusal wrote a row")
			}
			// The mute mgr could not lift.
			if tt.actor == "mgr" {
				f.mustMute(t, "mgr", false)
			}
		})
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		if got := f.callREST(t, method, mutePath("ops", f.ids["ann"]), "", ""); got.status != http.StatusUnauthorized {
			t.Errorf("anonymous %s = %d, want 401", method, got.status)
		}
		// A bad id is a request error only for someone with standing.
		for actor, want := range map[string]int{"plain": http.StatusForbidden, "mgr": http.StatusBadRequest} {
			if got := f.callREST(t, method, "/v1/channels/ops/voice/participants/x/mute", f.tokens[actor], ""); got.status != want {
				t.Errorf("%s with a bad id by %s = %d, want %d", method, actor, got.status, want)
			}
		}
	}
}

// TestVoiceMuteInRoomOverREST: a temporary room's owner and a manager of its
// lobby mute there, neither of them an operator, and a manager of the lobby
// who is not in the room reaches the three routes.
func TestVoiceMuteInRoomOverREST(t *testing.T) {
	f := newVoiceKickFixture(t, presenceOpts{auth: AuthRequired})
	ctx := context.Background()
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops.ID, f.ids["op2"], 0); err != nil {
		t.Fatal(err)
	}
	// ops becomes ann2's invite-only room, started from ops2, which mgr2 and
	// ann manage. ann is in the room; mgr2 is not.
	if _, err := f.srv.store.SetChannelMemberManages(ctx, "system", f.ops.ID, f.ids["ann2"], true); err != nil {
		t.Fatal(err)
	}
	if _, err := openTestDB(t, f.srv).Exec("UPDATE channels SET temporary = 1, visibility = 'private', capacity = 25, lobby_id = ?, room_owner_id = ? WHERE id = ?", f.ops2.ID, f.ids["ann2"], f.ops.ID); err != nil {
		t.Fatal(err)
	}
	const no, forbidden = http.StatusNoContent, http.StatusForbidden
	for _, tt := range []struct {
		actor, target string
		mute, lift    int
	}{
		{"ann2", "plain", no, no},
		{"ann2", "ann2", no, forbidden},
		{"ann2", "op2", forbidden, no},
		{"mgr2", "plain", no, no},
		{"mgr2", "ann2", no, no},
		{"mgr2", "op2", forbidden, no},
		{"ann", "plain", no, no},
		{"op2", "ann2", no, no},
		{"mgr", "plain", forbidden, forbidden}, // a manager's row in a room is no standing
		{"plain", "ann", forbidden, forbidden},
	} {
		if got := f.moderate(t, http.MethodPut, tt.actor, tt.target); got.status != tt.mute {
			t.Errorf("%s mutes %s = %d %s, want %d", tt.actor, tt.target, got.status, got.body, tt.mute)
		}
		if got := f.moderate(t, http.MethodDelete, tt.actor, tt.target); got.status != tt.lift {
			t.Errorf("%s unmutes %s = %d %s, want %d", tt.actor, tt.target, got.status, got.body, tt.lift)
		}
		want := http.StatusOK
		if tt.mute == forbidden && tt.lift == forbidden {
			want = forbidden
		}
		if got := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice/mutes", f.tokens[tt.actor], ""); got.status != want {
			t.Errorf("%s lists = %d %s, want %d", tt.actor, got.status, got.body, want)
		}
	}
	// Whoever is in neither gets the unknown channel's answer.
	if got, ghost := f.moderate(t, http.MethodPut, "bob", "plain"), f.callREST(t, http.MethodPut, mutePath("nosuch", 1), f.tokens["bob"], ""); got != ghost || got.status != http.StatusNotFound {
		t.Errorf("an outsider's mute = %+v, of an unknown channel %+v", got, ghost)
	}
}

// TestVoiceMuteRowsAndRepeats is the audit chain: one row for each change,
// none for a repeat or a refusal, by the one who did it.
func TestVoiceMuteRowsAndRepeats(t *testing.T) {
	f := newVoiceKickFixture(t, presenceOpts{auth: AuthRequired})
	for i, step := range []struct {
		method, who, target string
		want                int
		row                 string
	}{
		{http.MethodDelete, "mgr", "ann", 204, ""},
		{http.MethodPut, "mgr", "ann", 204, "mgr muted ann"},
		{http.MethodPut, "root", "ann", 204, ""},
		{http.MethodPut, "ann", "ann2", 403, ""},
		{http.MethodDelete, "ann", "ann", 403, ""},
		{http.MethodPut, "mgr", "mgr", 204, "mgr muted mgr"},
		{http.MethodDelete, "mgr", "mgr", 403, ""},
		{http.MethodDelete, "op2", "mgr", 204, "op2 unmuted mgr"},
		{http.MethodDelete, "op2", "ann", 204, "op2 unmuted ann"},
		{http.MethodDelete, "op2", "ann", 204, ""},
	} {
		before := f.muteRowsOf(t)
		if got := f.moderate(t, step.method, step.who, step.target); got.status != step.want {
			t.Fatalf("step %d: %d %s, want %d", i, got.status, got.body, step.want)
		}
		want := before
		if step.row != "" {
			want = append(slices.Clone(before), step.row)
		}
		if got := f.muteRowsOf(t); !slices.Equal(got, want) {
			t.Fatalf("step %d: rows = %q, want %q", i, got, want)
		}
	}
	// No row carries more than ids.
	for _, e := range f.audits(t, schema.AuditActionVoiceServerMuted) {
		if want := fmt.Sprintf("principal=%d", f.ids["ann"]); e.Detail != want && e.Detail != fmt.Sprintf("principal=%d", f.ids["mgr"]) {
			t.Errorf("detail = %q", e.Detail)
		}
	}
}

// TestListVoiceMutesRoute: the list over REST, in pages.
func TestListVoiceMutesRoute(t *testing.T) {
	f := newVoiceKickFixture(t, presenceOpts{auth: AuthRequired})
	list := func(query string) (doc schema.ListChannelVoiceMutesResponseV1) {
		t.Helper()
		res := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice/mutes"+query, f.tokens["mgr"], "")
		if res.status != http.StatusOK {
			t.Fatalf("list %q = %d %s", query, res.status, res.body)
		}
		strict(t, res.body, &doc)
		if err := doc.Validate(); err != nil {
			t.Fatalf("list %q does not validate: %v", query, err)
		}
		return doc
	}
	if doc := list(""); len(doc.Mutes) != 0 || doc.NextAfter != 0 {
		t.Errorf("empty list = %+v", doc)
	}
	if got := f.moderate(t, http.MethodPut, "mgr", "ann"); got.status != 204 {
		t.Fatal(got.body)
	}
	doc := list("")
	if len(doc.Mutes) != 1 || doc.Mutes[0].PrincipalID != f.ids["ann"] || doc.Mutes[0].Name != "ann" || doc.Mutes[0].CreatedBy != f.ids["mgr"] || doc.NextAfter != 0 {
		t.Errorf("list = %+v", doc)
	}
	if doc := list(fmt.Sprintf("?after=%d", f.ids["ann"])); len(doc.Mutes) != 0 {
		t.Errorf("list after ann = %+v", doc)
	}
	// One more than a page: ann and as many strangers as a page takes.
	ctx := context.Background()
	for i := range schema.MaxChannelVoiceMutesPage {
		p, err := f.srv.store.CreatePrincipal(ctx, store.PrincipalHuman, fmt.Sprintf("extra%d", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := f.srv.store.MuteInVoice(ctx, "system", f.ops.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	first := list("")
	if len(first.Mutes) != schema.MaxChannelVoiceMutesPage || first.NextAfter != first.Mutes[len(first.Mutes)-1].PrincipalID {
		t.Fatalf("first page has %d rows and next_after %d", len(first.Mutes), first.NextAfter)
	}
	if last := list(fmt.Sprintf("?after=%d", first.NextAfter)); len(last.Mutes) != 1 || last.NextAfter != 0 {
		t.Errorf("last page = %+v", last)
	}
	for _, bad := range []string{"?after=x", "?after=-1"} {
		if res := f.callREST(t, http.MethodGet, "/v1/channels/ops/voice/mutes"+bad, f.tokens["mgr"], ""); res.status != http.StatusBadRequest {
			t.Errorf("list %s = %d, want 400", bad, res.status)
		}
	}
}

// TestVoiceMuteIsNoConversations: a conversation is no channel, so its id and
// its name reach none of the three routes.
func TestVoiceMuteIsNoConversations(t *testing.T) {
	f := newVoiceKickFixture(t, presenceOpts{auth: AuthRequired})
	for _, name := range []string{"dm-1", "1", "private-call"} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			if got := f.callREST(t, method, mutePath(name, f.ids["ann"]), f.tokens["root"], ""); got.status != http.StatusNotFound {
				t.Errorf("%s in %s = %d, want 404", method, name, got.status)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// The microphone

// TestVoiceMuteWithdrawsTheMicrophoneOnly: the mute closes the microphone
// before it is answered and leaves the camera, the share and its sound, and
// the companion; every later write for ann, whoever makes it (§12.3), leaves
// it closed; and the lift gives it back.
func TestVoiceMuteWithdrawsTheMicrophoneOnly(t *testing.T) {
	f, room := newCameraFixture(t)
	ann := f.identity("ann")
	f.mustClaim(t, "ann")
	f.mustCamera(t, "ann", "")
	f.lk.update(room, ann, func(p *fakeParticipant) {
		p.published, p.muted, p.camera, p.screen, p.screenAudio = true, false, true, true, true
	})
	f.at(500)
	f.pass(t)

	f.mustMute(t, "ann", true)
	if p := mustParticipant(t, f, room, "ann"); p.published || !p.noMicrophone || !p.camera || !p.screen || !p.screenAudio {
		t.Fatalf("after the mute LiveKit has %+v, want the camera and the share alone", p)
	}
	if got := f.lastUpdate(t, "ann"); !slices.Equal(got, []string{"SCREEN_SHARE", "SCREEN_SHARE_AUDIO", "CAMERA"}) {
		t.Errorf("the permission written = %q", got)
	}
	if got := f.shownMuted(t); got != "ann" {
		t.Errorf("presence shows %q muted, want ann, not transmitting", got)
	}
	f.requireMic(t, "ann2 is nobody's target", room, "ann2", true)

	steps := []struct {
		name string
		do   func()
	}{
		{"the camera turned off", func() { f.mustStopCamera(t, "") }},
		{"the camera turned on", func() { f.mustCamera(t, "ann", "") }},
		{"the share stopped", func() { f.mustStop(t, "ann") }},
		{"the share claimed", func() { f.mustClaim(t, "ann") }},
		{"the share stopped by an operator", func() { f.mustStopOf(t, "ann") }},
		{"the camera stopped by an operator", func() {
			if res := f.camera(t, http.MethodDelete, "root", "ops", fmt.Sprintf("principal=%d", f.ids["ann"])); res.status != http.StatusNoContent {
				t.Fatalf("stop = %d %s", res.status, res.body)
			}
		}},
		{"a pass that takes an unclaimed share away", func() {
			f.lk.update(room, ann, func(p *fakeParticipant) {
				p.listenOnly, p.noMicrophone, p.shareGranted, p.screen = false, true, true, true
			})
			f.at(1_000)
			f.pass(t)
			if p := mustParticipant(t, f, room, "ann"); p.screen {
				t.Error("the unclaimed share is still there")
			}
		}},
		{"a pass that takes an unclaimed camera away", func() {
			f.lk.update(room, ann, func(p *fakeParticipant) {
				p.listenOnly, p.noMicrophone, p.cameraGranted, p.camera = false, true, true, true
			})
			f.at(1_500)
			f.pass(t)
			if p := mustParticipant(t, f, room, "ann"); p.camera {
				t.Error("the unclaimed camera is still there")
			}
		}},
		{"both again", func() { f.mustClaim(t, "ann"); f.mustCamera(t, "ann", "") }},
		{"use_camera taken away", func() {
			f.setCamera(t, false, schema.PermissionRoleMember)
			f.at(2_000)
			f.pass(t)
			if f.camGranted(room, "ann") {
				t.Error("the camera is still granted")
			}
		}},
		{"a mute repeated", func() { f.mustMute(t, "ann", true) }},
	}
	for _, st := range steps {
		writes := len(f.lk.updatesFor(ann))
		st.do()
		ups := f.lk.updatesFor(ann)[writes:]
		if len(ups) == 0 {
			t.Errorf("%s: no permission was written, so the case shows nothing", st.name)
		}
		for _, u := range ups {
			if fakeAllows(u.canPublish, u.sources, "MICROPHONE") {
				t.Errorf("%s: a permission with the microphone was written: %+v", st.name, u)
			}
		}
		f.requireMic(t, st.name, room, "ann", false)
	}

	f.mustMute(t, "ann", false)
	if got := f.lastUpdate(t, "ann"); !slices.Equal(got, []string{"MICROPHONE", "SCREEN_SHARE", "SCREEN_SHARE_AUDIO"}) {
		t.Errorf("the permission after the lift = %q", got)
	}
	f.requireMic(t, "after the lift", room, "ann", true)
	if got := f.shownMuted(t); got != "" {
		t.Errorf("presence shows %q muted after the lift", got)
	}
}

// TestVoiceMuteLeavesTheCompanion: a companion never has a microphone, so a
// mute writes nothing for it.
func TestVoiceMuteLeavesTheCompanion(t *testing.T) {
	f, room := newShareFixture(t)
	f.lk.setRoom(room, mustParticipant(t, f, room, "ann"),
		fakeParticipant{identity: f.screenID("ann"), joinedMs: 3_000, noSubscribe: true},
		fakeParticipant{identity: f.viewID("ann"), joinedMs: 3_000, listenOnly: true})
	f.at(100)
	f.pass(t)
	f.mustMute(t, "ann", true)
	f.mustClaim(t, "ann")
	f.at(500)
	f.pass(t)
	for _, u := range f.lk.updatesFor(f.screenID("ann")) {
		if !slices.Equal(u.sources, []string{"SCREEN_SHARE"}) || !u.canPublish {
			t.Errorf("the companion was written %+v, want its screen as ever", u)
		}
	}
	if n := len(f.lk.updatesFor(f.viewID("ann"))); n != 0 {
		t.Errorf("%d writes for the viewer", n)
	}
	f.requireMic(t, "with a companion's share", room, "ann", false)
}

// TestVoiceMuteRacesACameraClaim: ann's camera claim has read that she is not
// muted and is being granted, microphone and all, when the mute is committed.
// The mute waits for the claim and closes the microphone after it, before it
// is answered; the camera stays.
func TestVoiceMuteRacesACameraClaim(t *testing.T) {
	f, room := newCameraFixture(t)
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.muted = false })
	answered := make(chan wireResult, 1)
	var first atomic.Bool
	first.Store(true)
	f.lk.config(func(l *scriptedLiveKit) {
		l.onUpdateCamera = func(_, identity string, camera bool) {
			if identity != f.identity("ann") || !camera {
				return
			}
			if !first.CompareAndSwap(true, false) {
				return
			}
			go func() { answered <- f.moderate(t, http.MethodPut, "root", "ann") }()
			waitUntil(t, "the mute to be saved", func() bool {
				muted, err := f.srv.store.VoiceMuted(context.Background(), f.ops.ID, f.ids["ann"])
				return err == nil && muted
			})
			// One that doesn't wait for the claim is answered in a few
			// milliseconds, and its write is then lost under the claim's.
			select {
			case res := <-answered:
				t.Errorf("the mute was answered (%d) while the claim was still writing", res.status)
				answered <- res
			case <-time.After(250 * time.Millisecond):
			}
		}
	})
	f.mustCamera(t, "ann", "")
	if res := <-answered; res.status != http.StatusNoContent {
		t.Fatalf("mute = %d %s", res.status, res.body)
	}
	f.requireMic(t, "when the mute is answered", room, "ann", false)
	if !f.camGranted(room, "ann") {
		t.Error("the camera went with the microphone")
	}
	var got []string
	for _, u := range f.lk.updatesFor(f.identity("ann")) {
		got = append(got, strings.Join(u.sources, "+"))
	}
	if want := []string{"MICROPHONE+CAMERA", "CAMERA"}; !slices.Equal(got, want) {
		t.Errorf("permissions written = %q, want %q: the claim before the mute, then the mute", got, want)
	}
}

// TestVoiceMuteAndClaimsConcurrently: claims, releases, mutes, lifts and
// passes at once. Whatever the order was, once they are done and one pass has
// run, LiveKit is as the row says.
func TestVoiceMuteAndClaimsConcurrently(t *testing.T) {
	for _, end := range []bool{true, false} {
		f, room := newCameraFixture(t)
		var wg sync.WaitGroup
		run := func(fn func(i int)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 12 {
					fn(i)
				}
			}()
		}
		run(func(i int) { f.camera(t, []string{http.MethodPost, http.MethodDelete}[i%2], "ann", "ops", "") })
		run(func(i int) {
			f.moderate(t, []string{http.MethodPut, http.MethodDelete}[i%2], "root", "ann")
		})
		run(func(int) { f.srv.voice.runPass(context.Background()) })
		wg.Wait()
		f.mustMute(t, "ann", end)
		f.requireMic(t, fmt.Sprintf("muted %v, when the route answers", end), room, "ann", !end)
		f.at(5_000)
		f.pass(t)
		f.requireMic(t, fmt.Sprintf("muted %v, after a pass", end), room, "ann", !end)
	}
}

// TestVoiceMuteUnread: while the mute cannot be read, no permission is written
// for a person and no token is signed; nothing changes, and the next pass that
// can read puts it right.
func TestVoiceMuteUnread(t *testing.T) {
	f, room := newCameraFixture(t)
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.muted = false })
	f.at(100)
	f.pass(t)
	writes := len(f.lk.updatesFor(f.identity("ann")))
	f.muteReadsFail(false, true)
	if res := f.camera(t, http.MethodPost, "ann", "ops", ""); res.status == http.StatusOK {
		t.Errorf("a camera was granted: %s", res.body)
	}
	if res := f.claimShare(t, "ann", "ops"); res.status == http.StatusOK {
		t.Errorf("a share was granted: %s", res.body)
	}
	if res := f.session(t, "ann", "ops"); res.status != http.StatusInternalServerError || strings.Contains(res.body, "token") {
		t.Errorf("a session = %d %s, want 500 and no token", res.status, res.body)
	}
	if res := f.report(t, "ann", "ops", "started"); res.status != http.StatusInternalServerError {
		t.Errorf("a report = %d %s, want 500", res.status, res.body)
	}
	// The mute itself is saved and answered; its write waits too.
	f.mustMute(t, "ann", true)
	f.at(500)
	f.pass(t)
	if n := len(f.lk.updatesFor(f.identity("ann"))); n != writes {
		t.Errorf("%d permissions were written on no knowledge of the mute", n-writes)
	}
	f.muteReadsFail(true, false)
	f.at(1_000)
	f.pass(t)
	if n := len(f.lk.updatesFor(f.identity("ann"))); n != writes {
		t.Errorf("a pass that could not read who is muted wrote %d permissions", n-writes)
	}
	f.muteReadsFail(false, false)
	f.at(1_500)
	f.pass(t)
	f.requireMic(t, "once it can be read", room, "ann", false)
}

// TestVoiceMuteWithLiveKitDown: the routes answer 204 for what is saved while
// LiveKit is down, and a pass brings it about, in both directions.
func TestVoiceMuteWithLiveKitDown(t *testing.T) {
	f, room := newShareFixture(t)
	for i, on := range []bool{true, false} {
		f.lk.setUpdateStatus(http.StatusInternalServerError)
		f.mustMute(t, "ann", on)
		f.requireMic(t, "LiveKit is down", room, "ann", on)
		f.at(1_000 * (i + 1))
		f.pass(t)
		f.requireMic(t, "a pass while it is down", room, "ann", on)
		f.lk.setUpdateStatus(0)
		f.at(1_000*(i+1) + 500)
		f.pass(t)
		f.requireMic(t, "the first pass after it is back", room, "ann", !on)
	}
}

// TestVoicePassRepairsTheMicrophone: a pass compares what LiveKit lists with
// the mutes, writes for whom they differ and for nobody else.
func TestVoicePassRepairsTheMicrophone(t *testing.T) {
	for _, tt := range []struct {
		name   string
		muted  bool
		listed func(p *fakeParticipant)
		writes int
		want   bool
	}{
		{"muted, the microphone granted", true, func(p *fakeParticipant) { p.published = false }, 1, false},
		{"muted, granted and published", true, func(p *fakeParticipant) { p.muted = false }, 1, false},
		// The pass takes the share's sources and the camera's away besides.
		{"muted, every source granted", true, func(p *fakeParticipant) { p.allSources, p.published = true, false }, 3, false},
		{"muted, a track without the permission", true, func(p *fakeParticipant) { p.listenOnly = true }, 1, false},
		{"muted, no permission listed", true, func(p *fakeParticipant) { p.noPermission, p.noMicrophone, p.published = true, true, false }, 1, false},
		{"muted, only listening", true, func(p *fakeParticipant) { p.listenOnly, p.published = true, false }, 0, false},
		{"not muted, granted", false, func(*fakeParticipant) {}, 0, true},
		{"not muted, only listening", false, func(p *fakeParticipant) { p.listenOnly, p.published = true, false }, 1, true},
		{"not muted, no permission listed", false, func(p *fakeParticipant) { p.noPermission = true }, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, room := newShareFixture(t)
			if tt.muted {
				f.saveMute(t, "ann", true)
			}
			f.lk.update(room, f.identity("ann"), tt.listed)
			f.at(1_000)
			f.pass(t)
			f.requireMic(t, "after the pass", room, "ann", tt.want)
			if n := len(f.lk.updatesFor(f.identity("ann"))); n != tt.writes {
				t.Errorf("%d permissions written, want %d", n, tt.writes)
			}
			if n := len(f.lk.updatesFor(f.identity("ann2"))); n != 0 {
				t.Errorf("%d permissions written for ann2", n)
			}
			if got, want := f.shownMuted(t), map[bool]string{true: "ann"}[tt.muted]; got != want {
				t.Errorf("presence shows %q muted, want %q", got, want)
			}
			// It settles: the next pass has nothing to do, but where LiveKit
			// still does not say.
			if p := mustParticipant(t, f, room, "ann"); !p.noPermission {
				f.at(2_000)
				f.pass(t)
				if n := len(f.lk.updatesFor(f.identity("ann"))); n != tt.writes {
					t.Errorf("%d permissions written after a second pass, want %d", n, tt.writes)
				}
			}
			if f.lk.count("RemoveParticipant") != 0 || f.lk.count("DeleteRoom") != 0 {
				t.Error("somebody was removed, or a room rotated")
			}
		})
	}
}

// TestVoiceMuteGivesNothingInANetRoom: were the poller to hold a net's room,
// its monitors would stay without a microphone, by a pass and by a lift, while
// a mute still closes one that LiveKit lets through there.
func TestVoiceMuteGivesNothingInANetRoom(t *testing.T) {
	f, room := newShareFixture(t)
	net := store.VoiceRoom{ID: 999, ChannelID: f.ops.ID, NetID: 3, RoomName: room + "-net"}
	p := f.srv.voice
	p.mu.Lock()
	r := p.roomLocked(net)
	r.marked = true
	p.mu.Unlock()
	if r.publishes {
		t.Fatal("a net's room is taken for one where everybody may publish")
	}
	f.lk.setRoom(net.RoomName,
		fakeParticipant{identity: f.identity("ann"), joinedMs: 1_000, listenOnly: true},
		fakeParticipant{identity: f.identity("ann2"), joinedMs: 1_000, published: true})
	f.saveMute(t, "ann2", true)
	f.at(1_000)
	f.pass(t)
	f.requireMic(t, "a monitor after a pass", net.RoomName, "ann", false)
	f.requireMic(t, "a muted publisher after a pass", net.RoomName, "ann2", false)
	f.mustMute(t, "ann2", false)
	f.requireMic(t, "after the lift, in the channel's room", room, "ann2", true)
	f.requireMic(t, "after the lift, in the net's room", net.RoomName, "ann2", false)
	p.mu.Lock()
	r.marked = true
	p.mu.Unlock()
	f.at(2_000)
	f.pass(t)
	f.requireMic(t, "after the lift and a pass", net.RoomName, "ann2", false)
	f.requireMic(t, "a monitor after another pass", net.RoomName, "ann", false)
	if n := len(f.lk.updatesFor(f.identity("ann"))); n != 0 {
		t.Errorf("%d permissions written for the monitor", n)
	}
	// Lifting a mute that isn't there takes nothing from a net's speaker.
	f.lk.update(net.RoomName, f.identity("ann2"), func(p *fakeParticipant) { p.listenOnly, p.noMicrophone, p.published = false, false, true })
	f.mustMute(t, "ann2", false)
	f.requireMic(t, "a speaker after a repeated lift", net.RoomName, "ann2", true)
	// A pass that read a mute lifted since writes, and still gives nothing.
	f.lk.update(net.RoomName, f.identity("ann"), func(p *fakeParticipant) { p.noPermission = true })
	p.mutedIn = func(context.Context, int64) ([]int64, error) { return []int64{f.ids["ann"]}, nil }
	p.mu.Lock()
	r.marked = true
	p.mu.Unlock()
	f.at(3_000)
	f.pass(t)
	if n := len(f.lk.updatesFor(f.identity("ann"))); n == 0 {
		t.Error("the pass wrote nothing for a monitor it took for muted")
	}
	f.requireMic(t, "a monitor after a pass that took them for muted", net.RoomName, "ann", false)
}

// TestVoiceMuteOutlivesTheConnection: an old token, a new session, leaving the
// channel and coming back, and a conchd that has just started all find the
// mute in force.
func TestVoiceMuteOutlivesTheConnection(t *testing.T) {
	f, room := newShareFixture(t)
	ann := f.identity("ann")
	fresh := func(joined int64) fakeParticipant {
		return fakeParticipant{identity: ann, joinedMs: joined, published: true}
	}
	f.mustMute(t, "ann", true)

	// She joins again with the token from before the mute.
	f.lk.setRoom(room, fresh(5_000))
	f.at(1_000)
	f.pass(t)
	f.requireMic(t, "an old token, after the next pass", room, "ann", false)

	// A new session's token has no microphone from the start, and says so.
	grant := decodeSession(t, f.session(t, "ann", "ops")).Rooms[0]
	if grant.CanPublish {
		t.Errorf("the session says she may publish: %+v", grant)
	}
	video := decodeVoiceJWT(t, grant.Token, voiceTestSecret)["video"].(map[string]any)
	if video["canPublish"] != false || video["canSubscribe"] != true || video["roomJoin"] != true {
		t.Errorf("the token's grant = %v, want one that only listens", video)
	}
	other := decodeSession(t, f.session(t, "ann", "ops2")).Rooms[0]
	if v := decodeVoiceJWT(t, other.Token, voiceTestSecret)["video"].(map[string]any); !other.CanPublish || v["canPublish"] != true {
		t.Errorf("the mute in ops closes ops2: %+v %v", other, v)
	}

	// She leaves the channel and comes back.
	ctx := context.Background()
	if res := f.callREST(t, http.MethodPost, "/v1/channels/ops/leave", f.tokens["ann"], ""); res.status/100 != 2 {
		t.Fatalf("leave = %d %s", res.status, res.body)
	}
	if _, err := f.srv.store.AddChannelMember(ctx, "system", f.ops.ID, f.ids["ann"], 0); err != nil {
		t.Fatal(err)
	}
	grant = decodeSession(t, f.session(t, "ann", "ops")).Rooms[0]
	if grant.CanPublish {
		t.Error("leaving the channel ended the mute")
	}

	// conchd starts again: a poller that remembers nothing.
	f.srv.voice = newVoicePoller(f.srv)
	f.srv.voice.now, f.srv.voice.gap = f.clock.Now, func() time.Duration { return testPassGap }
	room = grant.Room // the channel's room was replaced when she left
	f.lk.setRoom(room, fresh(9_000))
	f.at(10_000)
	f.sweep(t)
	f.at(10_500)
	f.pass(t)
	f.requireMic(t, "after a restart", room, "ann", false)
	if got := f.shownMuted(t); got != "ann" {
		t.Errorf("after a restart presence shows %q muted", got)
	}
}

// TestVoiceMuteAndReports: a press by somebody muted is answered 204 and not
// recorded; the release of one from before the mute still ends it; and after
// the lift a press counts again.
func TestVoiceMuteAndReports(t *testing.T) {
	f, room := newShareFixture(t)
	ann := f.identity("ann")
	f.at(100)
	f.mustReport(t, "ann", "started")
	f.lk.update(room, ann, func(p *fakeParticipant) { p.muted = false })
	f.at(200)
	f.mustMute(t, "ann", true)
	f.at(300)
	f.mustReport(t, "ann", "stopped")
	f.at(400)
	f.pass(t)
	before := f.transmitRows(t)
	if len(before) != 2 || !strings.HasPrefix(before[0], "ann started@100") || !strings.HasPrefix(before[1], "ann stopped@300") {
		t.Fatalf("rows = %q, want the press from before the mute and its release", before)
	}
	for i := range 3 {
		f.at(1_000 * (i + 1))
		f.mustReport(t, "ann", "started")
		if got := f.shownMuted(t); got != "ann" {
			t.Errorf("presence during a muted press = %q", got)
		}
		f.pass(t)
		f.at(1_000*(i+1) + 100)
		f.mustReport(t, "ann", "stopped")
	}
	if got := f.transmitRows(t); !slices.Equal(got, before) {
		t.Errorf("a muted press was recorded: %q", got[len(before):])
	}
	f.at(8_000)
	f.mustMute(t, "ann", false)
	f.mustReport(t, "ann", "started")
	if got := f.transmitRows(t); len(got) != len(before)+1 {
		t.Errorf("a press after the lift was not recorded: %q", got)
	}
}

// TestVoiceMutePresence: whoever is muted is shown so at once and never
// transmitting, in any version, though the last pass heard them; the socket is
// told; and nobody else is shown differently.
func TestVoiceMutePresence(t *testing.T) {
	f, room := newShareFixture(t)
	f.lk.update(room, f.identity("ann"), func(p *fakeParticipant) { p.muted = false })
	f.at(100)
	f.pass(t)
	if got := f.who(t, f.ops); got != "ann*,ann2" {
		t.Fatalf("before the mute: %q", got)
	}
	conn, _, err := dialVoice(t, wsTestServer(t, f.srv), "ops", f.tokens["ann2"])
	if err != nil {
		t.Fatal(err)
	}
	readPresence(t, conn)
	// LiveKit does not do it: presence follows the row all the same.
	f.lk.setUpdateStatus(http.StatusInternalServerError)
	f.mustMute(t, "ann", true)
	frame := readPresence(t, conn)
	for _, p := range frame.Rooms[0].Participants {
		if p.Transmitting {
			t.Errorf("the frame after the mute shows %d transmitting", p.PrincipalID)
		}
	}
	if got := f.who(t, f.ops); got != "ann,ann2" {
		t.Errorf("v1 after the mute: %q", got)
	}
	if got := f.shownMuted(t); got != "ann" {
		t.Errorf("v3 after the mute: %q", got)
	}
	f.lk.setUpdateStatus(0)
	f.mustMute(t, "ann", false)
	if got := f.shownMuted(t); got != "" {
		t.Errorf("v3 after the lift: %q", got)
	}
	// A pass that asked before the mute was read does not undo what it shows.
	hold := make(chan struct{})
	f.lk.setHoldList(hold)
	f.at(1_000)
	done := make(chan struct{})
	go func() { defer close(done); f.srv.voice.runPass(context.Background()) }()
	<-f.lk.entered
	f.mustMute(t, "ann", true)
	f.lk.setHoldList(nil)
	close(hold)
	<-done
	if got := f.shownMuted(t); got != "ann" {
		t.Errorf("after a pass from before the mute: %q", got)
	}
	f.requireMic(t, "after a pass from before the mute", room, "ann", false)
}

// TestVoiceMuteOfAnAgent: an agent in voice is muted and unmuted like a
// person, keeps its connection and its room, and gets back only what its
// manifest gives it.
func TestVoiceMuteOfAnAgent(t *testing.T) {
	for _, talk := range []bool{true, false} {
		t.Run(fmt.Sprintf("may talk: %v", talk), func(t *testing.T) {
			perms := []schema.ChannelPermission{vListen}
			if talk {
				perms = append(perms, vTalk)
			}
			f, room := newAgentVoiceFixture(t, perms...)
			f.at(1_000)
			f.pass(t)
			f.requireMic(t, "before", room, "robo", talk)
			f.mustMute(t, "robo", true)
			f.requireMic(t, "muted", room, "robo", false)
			if grant := decodeSession(t, f.session(t, "robo", "ops")).Rooms[0]; grant.CanPublish {
				t.Error("a muted agent's token may publish")
			}
			f.at(2_000)
			f.pass(t)
			if !strings.Contains(f.shownRobo(t), "muted") {
				t.Error("presence does not show it muted")
			}
			f.mustMute(t, "robo", false)
			f.at(3_000)
			f.pass(t)
			f.at(4_000)
			f.pass(t)
			f.requireMic(t, "after the lift", room, "robo", talk)
			f.requireRotations(t, "a mute")
			if !f.lk.in(room, f.identity("robo")) {
				t.Error("the agent lost its connection")
			}
			if got := f.muteRowsOf(t); !slices.Equal(got, []string{"root muted robo", "root unmuted robo"}) {
				t.Errorf("rows = %q", got)
			}
		})
	}
}

func (f *presenceFixture) shownRobo(t *testing.T) string {
	t.Helper()
	for _, r := range f.presenceV3(t, "ann2").Rooms {
		for _, p := range r.Participants {
			if p.PrincipalID == f.ids["robo"] && p.ServerMuted {
				return "muted"
			}
		}
	}
	return "-"
}

// TestVoiceMuteLiftGivesNobodyMore: the lift gives no microphone to somebody
// who may no longer be in the room; the pass removes them.
func TestVoiceMuteLiftGivesNobodyMore(t *testing.T) {
	f, room := newShareFixture(t)
	f.mustMute(t, "ann", true)
	f.brake(t, "ann")
	writes := len(f.lk.updatesFor(f.identity("ann")))
	f.mustMute(t, "ann", false)
	for _, u := range f.lk.updatesFor(f.identity("ann"))[writes:] {
		t.Errorf("the lift wrote %+v for somebody whose voice is off", u)
	}
	f.at(1_000)
	f.pass(t)
	if f.lk.in(room, f.identity("ann")) {
		t.Error("she is still in the room")
	}
}

// TestVoiceMuteMeetsAClosingRoom: a temporary room's end lifts its mutes with
// a row each, a ban from the lobby takes a muted person out of it, and a mute
// of either answers like one of nobody.
func TestVoiceMuteMeetsAClosingRoom(t *testing.T) {
	f := newCloseFixture(t)
	ch := f.start(t, "ann", "den", "ann2")
	room := f.connect(t, "ann2", ch)
	f.after(testPassGap)
	mute := func(method, who, target string) int {
		return f.callREST(t, method, mutePath(ch.Name, f.ids[target]), f.tokens[who], "").status
	}
	if got := mute(http.MethodPut, "ann", "ann2"); got != http.StatusNoContent {
		t.Fatalf("the owner's mute = %d", got)
	}
	f.requireMic(t, "in a temporary room", room, "ann2", false)

	if res := f.callREST(t, http.MethodPut, fmt.Sprintf("/v1/channels/ops2/bans/%d", f.ids["ann2"]), f.rootTok, ""); res.status != http.StatusNoContent {
		t.Fatalf("ban = %d %s", res.status, res.body)
	}
	if f.lk.in(room, f.identity("ann2")) {
		t.Error("banned from the lobby and still in the room")
	}
	if got := mute(http.MethodDelete, "ann", "ann2"); got != http.StatusNotFound {
		t.Errorf("the lift for somebody banned = %d, want 404", got)
	}
	muted := func() []int64 {
		t.Helper()
		ids, err := f.srv.store.VoiceMutedIn(context.Background(), ch.ID)
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if got := muted(); !slices.Equal(got, []int64{f.ids["ann2"]}) {
		t.Errorf("mutes after the ban = %v, want it kept for a return", got)
	}

	if res := f.callREST(t, http.MethodDelete, fmt.Sprintf("/v1/temporary-rooms/%d", ch.ID), f.tokens["ann"], ""); res.status/100 != 2 {
		t.Fatalf("end = %d %s", res.status, res.body)
	}
	if got := muted(); len(got) != 0 {
		t.Errorf("mutes of a closed room = %v", got)
	}
	if got := f.muteRowsOf(t); !slices.Equal(got, []string{"ann muted ann2", "ann unmuted ann2"}) {
		t.Errorf("rows = %q", got)
	}
	if got := mute(http.MethodPut, "root", "ann"); got != http.StatusNotFound {
		t.Errorf("a mute in a closed room = %d, want 404", got)
	}
}

// TestVoiceMuteWithoutVoice: a server without LiveKit saves a mute like any
// other, for the day it has one.
func TestVoiceMuteWithoutVoice(t *testing.T) {
	f := newPresenceFixture(t, presenceOpts{auth: AuthRequired, unconfigured: true})
	f.mustMute(t, "ann", true)
	if muted, err := f.srv.store.VoiceMuted(context.Background(), f.ops.ID, f.ids["ann"]); err != nil || !muted {
		t.Errorf("muted = %v, %v", muted, err)
	}
	f.mustMute(t, "ann", false)
}
