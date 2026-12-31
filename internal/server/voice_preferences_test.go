package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Personal voice preferences through the handlers (issue #2630): the two
// routes and their access, the caller's-own rule, replacement and
// normalisation, the limit, what a body may hold, ids that are nobody, the
// routes' own rate limits, and that the participant named sees no difference
// anywhere.

const voicePreferencesPath = "/v1/voice/preferences"

// defaultVoicePreferencesBody is what a caller who has set nothing reads.
const defaultVoicePreferencesBody = `{"volumes":[]}` + "\n"

func newVoicePreferenceFixture(t *testing.T) *directoryFixture {
	t.Helper()
	f := newDirectoryFixture(t)
	// The shared fixture mints these tokens as system. Here they stand in
	// for self-made sign-ins. Root's bootstrap credential already is one.
	legacyExec(t, f.srv, `UPDATE credentials SET self_made = 1 WHERE principal_id IN (?, ?, ?, ?)`,
		f.alice.ID, f.cand.ID, f.outsider.ID, f.op2.ID)
	return f
}

func newVoicePreferenceSignIn(t *testing.T, f *directoryFixture) string {
	t.Helper()
	id, token := f.newCred(t, f.alice.ID)
	legacyExec(t, f.srv, `UPDATE credentials SET self_made = 1 WHERE id = ?`, id)
	return token
}

func decodeVoicePreferences(t *testing.T, rec *httptest.ResponseRecorder) schema.VoicePreferencesV1 {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", voicePreferencesPath, rec.Code, rec.Body)
	}
	dec := json.NewDecoder(strings.NewReader(rec.Body.String()))
	dec.DisallowUnknownFields()
	var prefs schema.VoicePreferencesV1
	if err := dec.Decode(&prefs); err != nil {
		t.Fatalf("the answer is not exactly the schema's document: %v: %s", err, rec.Body)
	}
	if err := prefs.Validate(); err != nil {
		t.Fatalf("the answer does not validate: %v", err)
	}
	return prefs
}

// voiceVolumesBody is a PUT body holding volumes.
func voiceVolumesBody(t *testing.T, volumes ...schema.VoiceVolumeV1) string {
	t.Helper()
	if volumes == nil {
		volumes = []schema.VoiceVolumeV1{}
	}
	body, err := json.Marshal(schema.VoicePreferencesV1{Volumes: volumes})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// relaxVoicePreferenceLimits lifts both bounds, for a test that makes more
// calls in one window than the bursts.
func (s *Server) relaxVoicePreferenceLimits() {
	relaxed := inviteLimit{name: "relaxed", burst: testRelaxedBurst, window: time.Hour}
	s.setVoicePreferenceLimits(relaxed, relaxed)
}

func TestVoicePreferencesRoutes(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	const nobody = 987654

	if rec := f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""); rec.Code != 200 || rec.Body.String() != defaultVoicePreferencesBody {
		t.Fatalf("fresh document = %d %q, want 200 %q", rec.Code, rec.Body, defaultVoicePreferencesBody)
	}

	steps := []struct {
		name string
		put  []schema.VoiceVolumeV1
		want []schema.VoiceVolumeV1
	}{
		{
			name: "mute a person",
			put:  []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 0}},
			want: []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 0}},
		},
		{
			// Agents are muted the same way: the id is not looked up, so its
			// kind is not asked either.
			name: "mute an agent too, and turn an operator down",
			put: []schema.VoiceVolumeV1{
				{PrincipalID: f.outsider.ID, VolumePercent: 0},
				{PrincipalID: f.bot.ID, VolumePercent: 0, UnmutePercent: 60},
				{PrincipalID: f.op2.ID, VolumePercent: 35},
			},
			want: sortedVoiceVolumes(
				schema.VoiceVolumeV1{PrincipalID: f.outsider.ID, VolumePercent: 0},
				schema.VoiceVolumeV1{PrincipalID: f.bot.ID, VolumePercent: 0, UnmutePercent: 60},
				schema.VoiceVolumeV1{PrincipalID: f.op2.ID, VolumePercent: 35},
			),
		},
		{
			name: "unmute the agent to what it was; full volume clears an entry",
			put: []schema.VoiceVolumeV1{
				{PrincipalID: f.op2.ID, VolumePercent: schema.MaxVoiceVolumePercent},
				{PrincipalID: f.bot.ID, VolumePercent: 60},
				{PrincipalID: f.outsider.ID, VolumePercent: 0, UnmutePercent: schema.MaxVoiceVolumePercent},
			},
			want: sortedVoiceVolumes(
				schema.VoiceVolumeV1{PrincipalID: f.bot.ID, VolumePercent: 60},
				schema.VoiceVolumeV1{PrincipalID: f.outsider.ID, VolumePercent: 0},
			),
		},
		{
			// Stored as given and answered like any other: an id that is
			// nobody, a hidden person and a disabled one.
			name: "ids that are nobody, hidden or disabled are kept like any other",
			put: []schema.VoiceVolumeV1{
				{PrincipalID: nobody, VolumePercent: 0},
				{PrincipalID: f.hidden.ID, VolumePercent: 0},
				{PrincipalID: f.disabled.ID, VolumePercent: 20},
				{PrincipalID: 1<<53 - 1, VolumePercent: 0, UnmutePercent: 1},
			},
			want: sortedVoiceVolumes(
				schema.VoiceVolumeV1{PrincipalID: nobody, VolumePercent: 0},
				schema.VoiceVolumeV1{PrincipalID: f.hidden.ID, VolumePercent: 0},
				schema.VoiceVolumeV1{PrincipalID: f.disabled.ID, VolumePercent: 20},
				schema.VoiceVolumeV1{PrincipalID: 1<<53 - 1, VolumePercent: 0, UnmutePercent: 1},
			),
		},
		{
			name: "an empty document clears everything",
			put:  []schema.VoiceVolumeV1{},
			want: []schema.VoiceVolumeV1{},
		},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			put := decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, st.put...)))
			if !reflect.DeepEqual(put.Volumes, st.want) {
				t.Errorf("PUT answered %+v, want %+v", put.Volumes, st.want)
			}
			got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""))
			if !reflect.DeepEqual(got.Volumes, st.want) {
				t.Errorf("GET answered %+v, want %+v", got.Volumes, st.want)
			}
		})
	}
}

// sortedVoiceVolumes is volumes in ascending principal id order, which is
// the order the server answers in; the fixture's ids are not known ahead.
func sortedVoiceVolumes(volumes ...schema.VoiceVolumeV1) []schema.VoiceVolumeV1 {
	out := append([]schema.VoiceVolumeV1{}, volumes...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].PrincipalID < out[j-1].PrincipalID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// The answer about an id that is nobody is the answer about an id that is
// somebody, byte for byte once the id itself is set aside: neither route is
// a probe for who exists.
func TestVoicePreferencesAreNoProbe(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	const nobody = 987654
	answer := func(id int64) string {
		t.Helper()
		put := f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: id, VolumePercent: 0, UnmutePercent: 45}))
		get := f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")
		out := fmt.Sprintf("%d %s | %d %s", put.Code, strings.TrimSpace(put.Body.String()), get.Code, strings.TrimSpace(get.Body.String()))
		return strings.ReplaceAll(out, fmt.Sprintf(`"principal_id":%d`, id), `"principal_id":<asked>`)
	}
	want := answer(f.outsider.ID)
	if !strings.HasPrefix(want, "200 ") {
		t.Fatalf("a person the caller can see = %s", want)
	}
	for name, id := range map[string]int64{
		"nobody":           nobody,
		"a hidden person":  f.hidden.ID,
		"a disabled one":   f.disabled.ID,
		"a hidden agent":   f.hiddenAgent.ID,
		"an agent":         f.bot.ID,
		"an ended guest":   f.endedGuest.ID,
		"an operator":      f.op2.ID,
		"the server owner": f.root.ID,
	} {
		t.Run(name, func(t *testing.T) {
			if got := answer(id); got != want {
				t.Errorf("answer = %s\nwant the same as for anyone: %s", got, want)
			}
		})
	}
}

// The document is its owner's alone: the person muted, another member, an
// operator and the owner of the server all read and write their own, and
// nothing they do touches the owner's.
func TestVoicePreferencesAreTheOwnersAlone(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	mine := sortedVoiceVolumes(
		schema.VoiceVolumeV1{PrincipalID: f.outsider.ID, VolumePercent: 0},
		schema.VoiceVolumeV1{PrincipalID: f.cand.ID, VolumePercent: 40},
	)
	decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, mine...)))

	others := []struct {
		name  string
		token string
	}{
		{"the person muted", f.outsiderTok},
		{"another member", f.candTok},
		{"an operator", f.op2Tok},
		{"the owner", f.rootTok},
	}
	for _, o := range others {
		t.Run(o.name, func(t *testing.T) {
			if rec := f.do(t, "GET", voicePreferencesPath, o.token, ""); rec.Code != 200 || rec.Body.String() != defaultVoicePreferencesBody {
				t.Errorf("GET = %d %q, want 200 and their own default %q", rec.Code, rec.Body, defaultVoicePreferencesBody)
			}
			// They mute alice, then clear their own document: both are
			// theirs alone.
			theirs := decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, o.token, voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: f.alice.ID, VolumePercent: 0})))
			if len(theirs.Volumes) != 1 || theirs.Volumes[0].PrincipalID != f.alice.ID {
				t.Errorf("their own PUT answered %+v", theirs.Volumes)
			}
			if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, mine) {
				t.Errorf("the owner's document after their PUT = %+v, want %+v", got.Volumes, mine)
			}
			decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, o.token, voiceVolumesBody(t)))
			if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, mine) {
				t.Errorf("the owner's document after their clear = %+v, want %+v", got.Volumes, mine)
			}
		})
	}

	// No query or header names another owner: the route reads the caller.
	for _, path := range []string{
		fmt.Sprintf("%s?principal_id=%d", voicePreferencesPath, f.alice.ID),
		fmt.Sprintf("%s?owner_id=%d", voicePreferencesPath, f.alice.ID),
		fmt.Sprintf("%s/%d", voicePreferencesPath, f.alice.ID),
	} {
		rec := f.do(t, "GET", path, f.outsiderTok, "")
		if rec.Code == http.StatusOK && rec.Body.String() != defaultVoicePreferencesBody {
			t.Errorf("GET %s as the person muted = %d %s: it shows another's document", path, rec.Code, rec.Body)
		}
	}
}

// A person's document is the same from each of their sign-ins: a mute made
// on one device is read on another.
func TestVoicePreferencesAcrossSignIns(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	phoneTok := newVoicePreferenceSignIn(t, f)
	want := []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 0, UnmutePercent: 70}}
	decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, want...)))
	if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, phoneTok, "")); !reflect.DeepEqual(got.Volumes, want) {
		t.Errorf("the second sign-in reads %+v, want %+v", got.Volumes, want)
	}
	// And the second sign-in unmutes, to the volume the first remembered.
	unmuted := []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 70}}
	decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, phoneTok, voiceVolumesBody(t, unmuted...)))
	if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, unmuted) {
		t.Errorf("the first sign-in reads %+v, want %+v", got.Volumes, unmuted)
	}
}

func TestVoicePreferencesRefuseOperatorMadeSignIn(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	_, actAs := f.newCred(t, f.alice.ID)
	want := []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 30}}
	decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, want...)))
	t.Run("GET", func(t *testing.T) {
		assertErrorBody(t, f.do(t, "GET", voicePreferencesPath, actAs, ""), http.StatusForbidden, schema.ErrorCodeOwnSignInRequired)
	})
	t.Run("PUT", func(t *testing.T) {
		assertErrorBody(t, f.do(t, "PUT", voicePreferencesPath, actAs, voiceVolumesBody(t)), http.StatusForbidden, schema.ErrorCodeOwnSignInRequired)
		if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, want) {
			t.Errorf("after the refused PUT, the owner reads %+v, want %+v", got.Volumes, want)
		}
	})
}

func TestVoicePreferencesRoutesAccess(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	routes := []struct{ method, body string }{
		{"GET", ""},
		{"PUT", `{"volumes":[]}`},
	}
	tests := []struct {
		who    string
		token  string
		status int
		code   string
	}{
		{"member", f.aliceTok, 0, ""},
		{"operator", f.op2Tok, 0, ""},
		{"owner", f.rootTok, 0, ""},
		{"agent", f.botTok, http.StatusForbidden, "forbidden"},
		{"guest", f.guestTok, http.StatusForbidden, schema.ErrorCodeGuestNotAllowed},
		{"ended guest, token replayed", f.endedTok, http.StatusUnauthorized, "unauthenticated"},
		{"no credential", "", http.StatusUnauthorized, "unauthenticated"},
		{"not a credential", "not-a-credential", http.StatusUnauthorized, "unauthenticated"},
	}
	for _, tt := range tests {
		for _, r := range routes {
			t.Run(tt.who+"/"+r.method, func(t *testing.T) {
				rec := f.do(t, r.method, voicePreferencesPath, tt.token, r.body)
				if tt.code == "" {
					if rec.Code != http.StatusOK || rec.Body.String() != defaultVoicePreferencesBody {
						t.Fatalf("= %d %q, want 200 %q", rec.Code, rec.Body, defaultVoicePreferencesBody)
					}
					return
				}
				assertErrorBody(t, rec, tt.status, tt.code)
			})
		}
	}
	t.Run("an agent's refusal is audited as a voice refusal", func(t *testing.T) {
		for _, pattern := range []string{"GET " + voicePreferencesPath, "PUT " + voicePreferencesPath} {
			found := false
			for _, e := range f.audit(t) {
				if e.Action == "access_denied" && e.Actor == fmt.Sprintf("principal:%d", f.bot.ID) && e.Subject == pattern && strings.Contains(e.Detail, "reason="+denyAgentVoice) {
					found = true
				}
			}
			if !found {
				t.Errorf("no access_denied of the agent for %s with reason=%s", pattern, denyAgentVoice)
			}
		}
	})
	t.Run("a person without voice still has their document", func(t *testing.T) {
		// use_voice is not asked: the document is the person's own data
		// whether or not they may join a room today.
		if _, err := f.srv.store.SetVoiceAllowed(context.Background(), "system", f.root.ID, f.cand.ID, false); err != nil {
			t.Fatal(err)
		}
		want := []schema.VoiceVolumeV1{{PrincipalID: f.alice.ID, VolumePercent: 0}}
		if got := decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.candTok, voiceVolumesBody(t, want...))); !reflect.DeepEqual(got.Volumes, want) {
			t.Errorf("PUT answered %+v, want %+v", got.Volumes, want)
		}
		if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.candTok, "")); !reflect.DeepEqual(got.Volumes, want) {
			t.Errorf("GET answered %+v, want %+v", got.Volumes, want)
		}
	})
	t.Run("authentication off", func(t *testing.T) {
		off := &authFixture{srv: newTestServerWithConfig(t, Config{AuthMode: AuthOff})}
		for _, r := range routes {
			assertErrorBody(t, off.do(t, r.method, voicePreferencesPath, "", r.body), http.StatusBadRequest, schema.ErrorCodeVoiceRequiresAuth)
		}
	})
	t.Run("no other method", func(t *testing.T) {
		for _, method := range []string{"POST", "PATCH", "DELETE"} {
			if rec := f.do(t, method, voicePreferencesPath, f.aliceTok, `{"volumes":[]}`); rec.Code < 400 {
				t.Errorf("%s = %d %s, want a refusal", method, rec.Code, rec.Body)
			}
		}
	})
	t.Run("not in set-up scope, previewable or administered", func(t *testing.T) {
		for _, pattern := range []string{"GET " + voicePreferencesPath, "PUT " + voicePreferencesPath} {
			found := false
			for _, rt := range f.srv.routes {
				if rt.pattern == pattern {
					found = true
					if rt.previewable {
						t.Errorf("%s is previewable", pattern)
					}
					if rt.access != accessAuthenticated {
						t.Errorf("%s access = %d, want accessAuthenticated", pattern, rt.access)
					}
				}
			}
			if !found {
				t.Errorf("%s is not routed", pattern)
			}
			if setupScopeRoutes[pattern] || adminCatalogPatterns[pattern] {
				t.Errorf("%s is in the set-up scope or the admin catalog", pattern)
			}
		}
	})
}

// What a PUT body may hold. A refused body stores nothing: the document read
// afterwards is the one from before.
func TestVoicePreferencesPutValidation(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	kept := []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 35}}
	decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, kept...)))

	entries := func(n int) string {
		volumes := make([]schema.VoiceVolumeV1, n)
		for i := range volumes {
			volumes[i] = schema.VoiceVolumeV1{PrincipalID: 100000 + int64(i), VolumePercent: 0}
		}
		return voiceVolumesBody(t, volumes...)
	}
	self := fmt.Sprintf(`{"volumes":[{"principal_id":%d,"volume_percent":0}]}`, f.alice.ID)
	selfAmongOthers := fmt.Sprintf(`{"volumes":[{"principal_id":987654,"volume_percent":10},{"principal_id":%d,"volume_percent":100}]}`, f.alice.ID)
	tests := []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{"no body", "", 400, "invalid_request"},
		{"not JSON", "volumes", 400, "invalid_request"},
		{"an array, not an object", `[]`, 400, "invalid_request"},
		{"an empty object: volumes is required", `{}`, 400, "invalid_request"},
		{"volumes null", `{"volumes":null}`, 400, "invalid_request"},
		{"volumes not a list", `{"volumes":{"7":0}}`, 400, "invalid_request"},
		{"volumes twice", `{"volumes":[{"principal_id":987654,"volume_percent":0}],"volumes":[]}`, 400, "invalid_request"},
		{"volume percent twice", `{"volumes":[{"principal_id":987654,"volume_percent":50,"volume_percent":0}]}`, 400, "invalid_request"},
		{"a field the schema does not have", `{"volumes":[],"owner_id":3}`, 400, "invalid_request"},
		{"an entry field the schema does not have", `{"volumes":[{"principal_id":987654,"volume_percent":0,"muted":true}]}`, 400, "invalid_request"},
		{"a fractional volume", `{"volumes":[{"principal_id":987654,"volume_percent":0.5}]}`, 400, "invalid_request"},
		{"a volume as text", `{"volumes":[{"principal_id":987654,"volume_percent":"50"}]}`, 400, "invalid_request"},
		{"an id as text", `{"volumes":[{"principal_id":"987654","volume_percent":50}]}`, 400, "invalid_request"},
		{"no id", `{"volumes":[{"volume_percent":50}]}`, 400, "invalid_request"},
		{"a zero id", `{"volumes":[{"principal_id":0,"volume_percent":50}]}`, 400, "invalid_request"},
		{"a negative id", `{"volumes":[{"principal_id":-3,"volume_percent":50}]}`, 400, "invalid_request"},
		{"an id above the JavaScript safe integer limit", `{"volumes":[{"principal_id":9007199254740992,"volume_percent":50}]}`, 400, "invalid_request"},
		{"volume percent missing", `{"volumes":[{"principal_id":987654}]}`, 400, "invalid_request"},
		{"volume percent null", `{"volumes":[{"principal_id":987654,"volume_percent":null}]}`, 400, "invalid_request"},
		{"a negative volume", `{"volumes":[{"principal_id":987654,"volume_percent":-1}]}`, 400, "invalid_request"},
		{"a volume over full", `{"volumes":[{"principal_id":987654,"volume_percent":101}]}`, 400, "invalid_request"},
		{"a volume to return to over full", `{"volumes":[{"principal_id":987654,"volume_percent":0,"unmute_percent":101}]}`, 400, "invalid_request"},
		{"a negative volume to return to", `{"volumes":[{"principal_id":987654,"volume_percent":0,"unmute_percent":-1}]}`, 400, "invalid_request"},
		{"a zero volume to return to", `{"volumes":[{"principal_id":987654,"volume_percent":0,"unmute_percent":0}]}`, 400, "invalid_request"},
		{"a null volume to return to", `{"volumes":[{"principal_id":987654,"volume_percent":0,"unmute_percent":null}]}`, 400, "invalid_request"},
		{"a volume to return to on an entry that is not muted", `{"volumes":[{"principal_id":987654,"volume_percent":20,"unmute_percent":60}]}`, 400, "invalid_request"},
		{"a zero volume to return to on an entry that is not muted", `{"volumes":[{"principal_id":987654,"volume_percent":20,"unmute_percent":0}]}`, 400, "invalid_request"},
		{"a null volume to return to on an entry that is not muted", `{"volumes":[{"principal_id":987654,"volume_percent":20,"unmute_percent":null}]}`, 400, "invalid_request"},
		{"a participant twice", `{"volumes":[{"principal_id":987654,"volume_percent":20},{"principal_id":987654,"volume_percent":0}]}`, 400, "invalid_request"},
		{"the caller", self, 400, "invalid_request"},
		{"the caller among others, at full volume", selfAmongOthers, 400, "invalid_request"},
		{"one entry over the limit", entries(schema.MaxVoiceVolumes + 1), 400, "invalid_request"},
		{"two documents", `{"volumes":[]}{"volumes":[]}`, 400, "invalid_request"},
		{"over the body limit", `{"volumes":[` + strings.Repeat(" ", schema.MaxPostRequestBytes) + `]}`, http.StatusRequestEntityTooLarge, "request_too_large"},
		{"trailing whitespace one byte over the body limit", defaultVoicePreferencesBody + strings.Repeat(" ", schema.MaxPostRequestBytes-len(defaultVoicePreferencesBody)+1), http.StatusRequestEntityTooLarge, "request_too_large"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertErrorBody(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, tt.body), tt.status, tt.code)
			if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, kept) {
				t.Errorf("after the refusal the document = %+v, want it unchanged %+v", got.Volumes, kept)
			}
		})
	}
}

// The document holds at most schema.MaxVoiceVolumes entries: exactly that
// many is stored and read back, and one more is refused whole.
func TestVoicePreferencesLimit(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	full := make([]schema.VoiceVolumeV1, schema.MaxVoiceVolumes)
	for i := range full {
		full[i] = schema.VoiceVolumeV1{PrincipalID: 100000 + int64(i), VolumePercent: i % schema.MaxVoiceVolumePercent}
	}
	if got := decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, full...))); !reflect.DeepEqual(got.Volumes, full) {
		t.Fatalf("a full document was not answered as sent (%d entries)", len(got.Volumes))
	}
	if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); len(got.Volumes) != schema.MaxVoiceVolumes {
		t.Errorf("a full document reads back %d entries, want %d", len(got.Volumes), schema.MaxVoiceVolumes)
	}
	over := append(append([]schema.VoiceVolumeV1{}, full...), schema.VoiceVolumeV1{PrincipalID: 99, VolumePercent: 0})
	rec := f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, over...))
	assertErrorBody(t, rec, http.StatusBadRequest, "invalid_request")
	if msg := decodeBody[schema.Error](t, rec).Message; !strings.Contains(msg, fmt.Sprint(schema.MaxVoiceVolumes)) {
		t.Errorf("the refusal %q does not name the limit %d", msg, schema.MaxVoiceVolumes)
	}
	// Entries at full volume are not kept, but they count in the request:
	// the bound is on what is sent, so a client knows it before it sends.
	padded := append(append([]schema.VoiceVolumeV1{}, full...), schema.VoiceVolumeV1{PrincipalID: 99, VolumePercent: schema.MaxVoiceVolumePercent})
	assertErrorBody(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, padded...)), http.StatusBadRequest, "invalid_request")
	if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, full) {
		t.Error("a refused document changed the stored one")
	}
}

// The routes have buckets of their own: writes per principal, reads per
// credential. A refused body spends no write, and neither bucket is the
// notification routes'.
func TestVoicePreferencesRateLimits(t *testing.T) {
	relaxed := inviteLimit{name: "relaxed", burst: testRelaxedBurst, window: time.Hour}
	mute := func(t *testing.T, f *directoryFixture) string {
		return voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: f.outsider.ID, VolumePercent: 0})
	}
	assertLimited := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		assertErrorBody(t, rec, http.StatusTooManyRequests, schema.ErrorCodeRateLimited)
		if rec.Header().Get("Retry-After") == "" {
			t.Error("429 without Retry-After")
		}
	}

	t.Run("writes are per principal", func(t *testing.T) {
		f := newVoicePreferenceFixture(t)
		f.srv.setVoicePreferenceLimits(inviteLimit{name: "writes", burst: 2, window: time.Hour}, relaxed)
		phoneTok := newVoicePreferenceSignIn(t, f)
		// A body that is refused spends nothing.
		for range 5 {
			assertErrorBody(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, `{"volumes":null}`), http.StatusBadRequest, "invalid_request")
		}
		for i, tok := range []string{f.aliceTok, phoneTok} {
			if rec := f.do(t, "PUT", voicePreferencesPath, tok, mute(t, f)); rec.Code != http.StatusOK {
				t.Fatalf("write %d = %d %s, want 200", i+1, rec.Code, rec.Body)
			}
		}
		// The bucket is the person's: neither of their sign-ins has a write
		// left, and a write that changes nothing counted.
		assertLimited(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, mute(t, f)))
		assertLimited(t, f.do(t, "PUT", voicePreferencesPath, phoneTok, voiceVolumesBody(t)))
		// Reads are not writes, and another person has their own bucket.
		if rec := f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""); rec.Code != http.StatusOK {
			t.Errorf("a read with the writes spent = %d %s, want 200", rec.Code, rec.Body)
		}
		if rec := f.do(t, "PUT", voicePreferencesPath, f.outsiderTok, voiceVolumesBody(t)); rec.Code != http.StatusOK {
			t.Errorf("another person's write = %d %s, want 200", rec.Code, rec.Body)
		}
	})

	t.Run("reads are per credential", func(t *testing.T) {
		f := newVoicePreferenceFixture(t)
		f.srv.setVoicePreferenceLimits(relaxed, inviteLimit{name: "reads", burst: 2, window: time.Hour})
		phoneTok := newVoicePreferenceSignIn(t, f)
		for i := range 2 {
			if rec := f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""); rec.Code != http.StatusOK {
				t.Fatalf("read %d = %d %s, want 200", i+1, rec.Code, rec.Body)
			}
		}
		assertLimited(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""))
		// Her other sign-in has reads of its own, and writes are not reads.
		if rec := f.do(t, "GET", voicePreferencesPath, phoneTok, ""); rec.Code != http.StatusOK {
			t.Errorf("the other sign-in's read = %d %s, want 200", rec.Code, rec.Body)
		}
		if rec := f.do(t, "PUT", voicePreferencesPath, f.aliceTok, mute(t, f)); rec.Code != http.StatusOK {
			t.Errorf("a write with the reads spent = %d %s, want 200", rec.Code, rec.Body)
		}
	})

	t.Run("the buckets are not the notification routes'", func(t *testing.T) {
		f := newVoicePreferenceFixture(t)
		f.srv.setVoicePreferenceLimits(inviteLimit{name: "writes", burst: 1, window: time.Hour}, inviteLimit{name: "reads", burst: 1, window: time.Hour})
		f.srv.setNotificationLimits(inviteLimit{name: "prefs", burst: 1, window: time.Hour}, inviteLimit{name: "prefs-reads", burst: 1, window: time.Hour})
		if rec := f.do(t, "PUT", voicePreferencesPath, f.aliceTok, mute(t, f)); rec.Code != http.StatusOK {
			t.Fatalf("voice write = %d %s", rec.Code, rec.Body)
		}
		if rec := f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""); rec.Code != http.StatusOK {
			t.Fatalf("voice read = %d %s", rec.Code, rec.Body)
		}
		assertLimited(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, mute(t, f)))
		assertLimited(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, ""))
		// The notification routes' one write and one read are still there.
		if rec := f.do(t, "PUT", "/v1/notifications/preferences", f.aliceTok, `{"policy":"all","muted":[]}`); rec.Code != http.StatusOK {
			t.Errorf("notification write = %d %s, want 200", rec.Code, rec.Body)
		}
		if rec := f.do(t, "GET", "/v1/notifications/preferences", f.aliceTok, ""); rec.Code != http.StatusOK {
			t.Errorf("notification read = %d %s, want 200", rec.Code, rec.Body)
		}
	})

	t.Run("the defaults", func(t *testing.T) {
		w, r := defaultVoicePreferenceWriteLimit(), defaultVoicePreferenceReadLimit()
		if w.burst != 60 || w.window != 10*time.Minute {
			t.Errorf("write limit = %d per %s, want 60 per 10m", w.burst, w.window)
		}
		if r.burst != 30 || r.window != time.Minute {
			t.Errorf("read limit = %d per %s, want 30 per 1m", r.burst, r.window)
		}
	})
}

// putVoicePreferencesIfMatch is a PUT with these If-Match header lines.
func putVoicePreferencesIfMatch(t *testing.T, f *directoryFixture, token, body string, ifMatch ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("PUT", voicePreferencesPath, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header["If-Match"] = ifMatch
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// voicePreferencesETag reads a caller's document and returns its tag.
func voicePreferencesETag(t *testing.T, f *directoryFixture, token string) string {
	t.Helper()
	rec := f.do(t, "GET", voicePreferencesPath, token, "")
	decodeVoicePreferences(t, rec)
	tag := rec.Header().Get("ETag")
	if len(tag) != 66 || tag[0] != '"' || tag[65] != '"' || !schema.ValidSHA256Hex(tag[1:65]) {
		t.Fatalf("ETag = %q, want 64 hex digits in quotes", tag)
	}
	return tag
}

// A PUT that names the document it was made from is refused once that
// document has changed, and one that names none is not (issue #3581).
func TestVoicePreferencesIfMatch(t *testing.T) {
	const unknown = `"0000000000000000000000000000000000000000000000000000000000000000"`
	tests := []struct {
		name string
		// ifMatch makes the header's lines from the tag of the document before
		// the last change and the tag of the one stored now.
		ifMatch    func(stale, now string) []string
		wantStatus int
	}{
		{"no header", func(_, _ string) []string { return nil }, http.StatusOK},
		{"the stored document", func(_, now string) []string { return []string{now} }, http.StatusOK},
		{"any document", func(_, _ string) []string { return []string{"*"} }, http.StatusOK},
		{"a list that holds it", func(stale, now string) []string { return []string{stale + " , " + now} }, http.StatusOK},
		{"a second header line that holds it", func(stale, now string) []string { return []string{stale, now} }, http.StatusOK},
		{"an older document", func(stale, _ string) []string { return []string{stale} }, http.StatusPreconditionFailed},
		{"a tag of nothing", func(_, _ string) []string { return []string{unknown} }, http.StatusPreconditionFailed},
		{"a weak tag", func(_, now string) []string { return []string{"W/" + now} }, http.StatusPreconditionFailed},
		{"no quotes", func(_, now string) []string { return []string{strings.Trim(now, `"`)} }, http.StatusPreconditionFailed},
		{"an empty header", func(_, _ string) []string { return []string{""} }, http.StatusPreconditionFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newVoicePreferenceFixture(t)
			f.srv.relaxVoicePreferenceLimits()
			stale := voicePreferencesETag(t, f, f.aliceTok)
			before := []schema.VoiceVolumeV1{{PrincipalID: f.outsider.ID, VolumePercent: 0}}
			first := f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, before...))
			decodeVoicePreferences(t, first)
			now := voicePreferencesETag(t, f, f.aliceTok)
			if got := first.Header().Get("ETag"); got != now {
				t.Errorf("the PUT's ETag = %q, a read after it has %q", got, now)
			}
			if now == stale {
				t.Fatalf("the ETag did not change with the document: %q", now)
			}

			after := []schema.VoiceVolumeV1{{PrincipalID: f.op2.ID, VolumePercent: 35}}
			rec := putVoicePreferencesIfMatch(t, f, f.aliceTok, voiceVolumesBody(t, after...), tt.ifMatch(stale, now)...)
			want := after
			if tt.wantStatus == http.StatusOK {
				decodeVoicePreferences(t, rec)
			} else {
				assertErrorBody(t, rec, tt.wantStatus, "conflict")
				if got := rec.Header().Get("ETag"); got != "" {
					t.Errorf("a refusal has ETag %q, want none", got)
				}
				want = before
			}
			if got := decodeVoicePreferences(t, f.do(t, "GET", voicePreferencesPath, f.aliceTok, "")); !reflect.DeepEqual(got.Volumes, want) {
				t.Errorf("stored %+v, want %+v", got.Volumes, want)
			}
		})
	}
}

// If-Match is bounded, all its lines together, before anything is spent: one
// byte over is refused with nothing stored and no write taken from the limit.
func TestVoicePreferencesIfMatchBound(t *testing.T) {
	tests := []struct {
		name string
		// lines makes the header from the stored document's tag.
		lines      func(tag string) []string
		wantStatus int
	}{
		{"one line at the bound", func(tag string) []string {
			return []string{tag + strings.Repeat(",", maxIfMatchBytes-len(tag))}
		}, http.StatusOK},
		{"one line one byte over", func(tag string) []string {
			return []string{tag + strings.Repeat(",", maxIfMatchBytes-len(tag)+1)}
		}, http.StatusBadRequest},
		{"two lines at the bound", func(tag string) []string {
			return []string{strings.Repeat(",", maxIfMatchBytes-len(tag)), tag}
		}, http.StatusOK},
		{"two lines one byte over", func(tag string) []string {
			return []string{strings.Repeat(",", maxIfMatchBytes-len(tag)+1), tag}
		}, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newVoicePreferenceFixture(t)
			// One write, which a refused header must leave.
			f.srv.setVoicePreferenceLimits(inviteLimit{name: "writes", burst: 1, window: time.Hour}, inviteLimit{name: "relaxed", burst: testRelaxedBurst, window: time.Hour})
			tag := voicePreferencesETag(t, f, f.aliceTok)
			body := voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: f.outsider.ID, VolumePercent: 0})
			rec := putVoicePreferencesIfMatch(t, f, f.aliceTok, body, tt.lines(tag)...)
			if tt.wantStatus == http.StatusOK {
				decodeVoicePreferences(t, rec)
				return
			}
			assertErrorBody(t, rec, tt.wantStatus, "invalid_request")
			if got := voicePreferencesETag(t, f, f.aliceTok); got != tag {
				t.Errorf("a refused write changed the document: ETag %q, want %q", got, tag)
			}
			decodeVoicePreferences(t, putVoicePreferencesIfMatch(t, f, f.aliceTok, body, tag))
		})
	}
}

// The ETag is of the caller's own document: the same document of two people
// has two tags, one's tag opens nothing of the other's, and it is no plain hash
// that someone who reads it in a proxy's log could guess the document from.
func TestVoicePreferencesETagIsTheOwnersAlone(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	alice, outsider := voicePreferencesETag(t, f, f.aliceTok), voicePreferencesETag(t, f, f.outsiderTok)
	if alice == outsider {
		t.Errorf("two people's empty documents have one ETag %q", alice)
	}
	if again := voicePreferencesETag(t, f, f.aliceTok); again != alice {
		t.Errorf("an unchanged document's ETag went from %q to %q", alice, again)
	}
	body := voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: f.op2.ID, VolumePercent: 0})
	assertErrorBody(t, putVoicePreferencesIfMatch(t, f, f.outsiderTok, body, alice), http.StatusPreconditionFailed, "conflict")
	if got := voicePreferencesETag(t, f, f.aliceTok); got != alice {
		t.Errorf("alice's ETag went from %q to %q by another person's write", alice, got)
	}
	// Another start of the same server has another key.
	other := newVoicePreferenceFixture(t)
	if f.alice.ID != other.alice.ID {
		t.Fatalf("the fixtures' alice is %d and %d", f.alice.ID, other.alice.ID)
	}
	if got := voicePreferencesETag(t, other, other.aliceTok); got == alice {
		t.Errorf("two servers give one ETag %q", got)
	}
}

// Two devices that read the same document and write at once, each muting
// somebody else and each reading again when it is refused, as a client does:
// both mutes are there afterwards.
func TestVoicePreferencesTwoDevicesAtOnce(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	devices := []string{f.aliceTok, newVoicePreferenceSignIn(t, f)}
	handler := f.srv.Handler()
	send := func(method, token, body, ifMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, voicePreferencesPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	for round := range int64(10) {
		// Both have read before either writes.
		var read sync.WaitGroup
		read.Add(len(devices))
		refused := make([]int, len(devices))
		errs := make([]error, len(devices))
		var done sync.WaitGroup
		for i, token := range devices {
			done.Go(func() {
				mute := schema.VoiceVolumeV1{PrincipalID: 1000 + 2*round + int64(i)}
				for try := range 2 {
					got := send("GET", token, "", "")
					if try == 0 {
						read.Done()
						read.Wait()
					}
					var doc schema.VoicePreferencesV1
					if err := json.Unmarshal(got.Body.Bytes(), &doc); err != nil {
						errs[i] = err
						return
					}
					body, err := json.Marshal(schema.VoicePreferencesV1{Volumes: append(doc.Volumes, mute)})
					if err != nil {
						errs[i] = err
						return
					}
					switch rec := send("PUT", token, string(body), got.Header().Get("ETag")); rec.Code {
					case http.StatusOK:
						return
					case http.StatusPreconditionFailed:
						refused[i]++
					default:
						errs[i] = fmt.Errorf("PUT = %d %s", rec.Code, rec.Body)
						return
					}
				}
				errs[i] = fmt.Errorf("refused twice, with one other writer")
			})
		}
		done.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, device %d: %v", round, i, err)
			}
		}
		if refused[0]+refused[1] != 1 {
			t.Fatalf("round %d: refusals = %v, want exactly one", round, refused)
		}
		if got := decodeVoicePreferences(t, send("GET", f.aliceTok, "", "")); len(got.Volumes) != int(2*(round+1)) {
			t.Fatalf("round %d: %d mutes stored, want %d: %+v", round, len(got.Volumes), 2*(round+1), got.Volumes)
		}
	}
}

// The isolation row: everything the muted person can read is byte for byte
// the same before and after they are muted, nothing is owed to their
// sockets, and nothing is written to the audit log. A mute is the muter's
// preference and nothing else.
func TestVoicePreferencesMutedPersonSeesNoDifference(t *testing.T) {
	f := newVoicePreferenceFixture(t)
	f.srv.relaxVoicePreferenceLimits()
	ctx := context.Background()
	// alice and the outsider share general.
	if _, err := f.srv.store.PutChannelMember(ctx, "system", f.general.ID, f.outsider.ID, 0, nil); err != nil {
		t.Fatal(err)
	}
	reads := []string{
		voicePreferencesPath,
		"/v1/whoami",
		"/v1/channels",
		"/v1/blocks",
		"/v1/directory/members",
		"/v1/channels/" + f.general.Name + "/members",
		"/v1/channels/" + f.general.Name + "/voice",
		"/v1/voice/occupancy",
		"/v1/notifications/pending",
	}
	snapshot := func() map[string]string {
		out := map[string]string{}
		for _, path := range reads {
			rec := f.do(t, "GET", path, f.outsiderTok, "")
			out[path] = fmt.Sprintf("%d %s", rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		return out
	}
	before := snapshot()
	auditBefore := len(f.audit(t))
	sub := f.srv.events.subscribeKind(f.general.ID, f.outsider.ID, 0, true)
	sub.take() // its first roster
	mine := f.srv.events.subscribeKind(f.general.ID, f.alice.ID, 0, true)
	mine.take()

	for _, put := range [][]schema.VoiceVolumeV1{
		{{PrincipalID: f.outsider.ID, VolumePercent: 0}},
		{{PrincipalID: f.outsider.ID, VolumePercent: 30}},
		{},
	} {
		decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.aliceTok, voiceVolumesBody(t, put...)))
		after := snapshot()
		for _, path := range reads {
			if before[path] != after[path] {
				t.Errorf("%s changed for the person named:\nbefore %s\nafter  %s", path, before[path], after[path])
			}
		}
	}
	for name, s := range map[string]*eventsSub{"the person named": sub, "the owner": mine} {
		roster, readState, channels, refs, _ := s.take()
		if roster || readState || channels || len(refs) != 0 || s.takeBlocks() || s.takeDirectory() || s.takePermissions() {
			t.Errorf("the events socket of %s was owed something by the change", name)
		}
	}
	if got := f.audit(t); len(got) != auditBefore {
		t.Errorf("the audit log grew by %d events: %+v", len(got)-auditBefore, got[auditBefore:])
	}
	// Muting them back is an ordinary document of their own.
	back := decodeVoicePreferences(t, f.do(t, "PUT", voicePreferencesPath, f.outsiderTok, voiceVolumesBody(t, schema.VoiceVolumeV1{PrincipalID: f.alice.ID, VolumePercent: 0})))
	if len(back.Volumes) != 1 || back.Volumes[0].PrincipalID != f.alice.ID {
		t.Errorf("mute back = %+v", back.Volumes)
	}
}
