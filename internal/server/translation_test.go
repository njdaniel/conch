package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/server/translate/translatetest"
	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation, the server slice (issue #2836; docs/design/
// chat-translation.md §10 T2). Every test runs against the real handler and
// store, a fake LibreTranslate (an httptest server) and a hand-moved clock.
// The route is called over the real listener. Waiting for a job is waiting
// for the service to have no job, never a sleep for a guess at timing.

type trFixture struct {
	*scopedFixture
	clock *manualClock
	fake  *translatetest.Fake
	http  string // http://host of the real listener
}

// newTrFixture is the scoped fixture with a provider configured.
// mutate, when set, changes the configuration first.
func newTrFixture(t *testing.T, mutate func(*TranslationConfig)) *trFixture {
	t.Helper()
	f := newTrFixtureOff(t)
	cfg := TranslationConfig{URL: f.fake.URL}
	if mutate != nil {
		mutate(&cfg)
	}
	if err := f.srv.configureTranslation(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	return f
}

// newTrFixtureOff is the fixture with a fake ready and no provider.
func newTrFixtureOff(t *testing.T) *trFixture {
	t.Helper()
	f := &trFixture{scopedFixture: newScopedFixture(t), clock: newManualClock(), fake: translatetest.New()}
	t.Cleanup(f.fake.Close)
	f.srv.now = f.clock.Now
	f.http = "http" + strings.TrimPrefix(f.base, "ws")
	t.Cleanup(f.srv.stopTranslation) // runs before the fake closes
	// The humans' sign-ins are their own, as the person socket needs.
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("no database path for the test server")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE credentials SET self_made = 1 WHERE principal_id IN (SELECT id FROM principals WHERE kind = 'human')`); err != nil {
		t.Fatal(err)
	}
	return f
}

// db opens the test database beside the server, for counting rows.
func (f *trFixture) db(t *testing.T) *sql.DB {
	t.Helper()
	path, ok := testDBPaths.Load(f.srv)
	if !ok {
		t.Fatal("no database path for the test server")
	}
	db, err := sql.Open("sqlite", "file:"+path.(string)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func (f *trFixture) svc(t *testing.T) *translationService {
	t.Helper()
	svc := f.srv.translation.Load()
	if svc == nil {
		t.Fatal("no translation service")
	}
	return svc
}

// call is a request over the real listener.
func (f *trFixture) call(t *testing.T, method, path, who, body string) wireResult {
	t.Helper()
	req, err := http.NewRequest(method, f.http+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+f.p(who).token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return wireResult{resp.StatusCode, string(raw), resp.Header.Get("Content-Type")}
}

// consent stores who's acknowledgement of the current provider, with prefs.
func (f *trFixture) consent(t *testing.T, who string, prefs schema.TranslationPreferencesV1) {
	t.Helper()
	prefs.DisclosureAckProviderID = f.svc(t).info.ID
	raw, _ := json.Marshal(prefs)
	if res := f.call(t, "PUT", "/v1/translation/preferences", who, string(raw)); res.status != http.StatusOK {
		t.Fatalf("%s consent = %d %s", who, res.status, res.body)
	}
}

type trReq struct {
	ids    []int64
	target string
	mode   schema.TranslationMode
	retry  bool
}

func (f *trFixture) translateRaw(t *testing.T, who string, r trReq) wireResult {
	t.Helper()
	if r.target == "" {
		r.target = "en"
	}
	if r.mode == "" {
		r.mode = schema.TranslationModeExplicit
	}
	body, _ := json.Marshal(schema.TranslateMessagesRequestV1{RequestID: "r1", Target: r.target, MessageIDs: r.ids, Mode: r.mode, Retry: r.retry})
	return f.call(t, "POST", "/v2/channels/ops/translations", who, string(body))
}

// translate asks for one message and returns its item.
func (f *trFixture) translate(t *testing.T, who string, r trReq) schema.MessageTranslationV1 {
	t.Helper()
	res := f.translateRaw(t, who, r)
	if res.status != http.StatusOK {
		t.Fatalf("%s translate = %d %s", who, res.status, res.body)
	}
	var resp schema.TranslateMessagesResponseV1
	if err := json.Unmarshal([]byte(res.body), &resp); err != nil {
		t.Fatal(err)
	}
	if err := resp.Validate(); err != nil {
		t.Fatalf("invalid answer %s: %v", res.body, err)
	}
	return resp.Translations[0]
}

// idle waits until the service has no job and an empty queue.
func (f *trFixture) idle(t *testing.T) {
	t.Helper()
	svc := f.svc(t)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		svc.mu.Lock()
		n := len(svc.jobs)
		svc.mu.Unlock()
		if n == 0 && len(svc.queue) == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("translation jobs did not finish")
}

// providerCalls counts the detect and translate calls (the language list
// is not provider work on a message).
func (f *trFixture) providerCalls() int { return f.fake.Count("detect") + f.fake.Count("translate") }

// callsFor counts the provider's detect and translate calls carrying text.
func (f *trFixture) callsFor(text string) (detect, translate int) {
	for _, c := range f.fake.Calls("") {
		if !slices.ContainsFunc(c.Q, func(q string) bool { return strings.Contains(q, text) }) {
			continue
		}
		switch c.Path {
		case "detect":
			detect++
		case "translate":
			translate++
		}
	}
	return detect, translate
}

func (f *trFixture) post(t *testing.T, who, text string) int64 {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"body": text})
	return f.mustPost(t, who, string(raw))
}

// gate makes every provider call wait until released; entered reports each.
func (f *trFixture) gate() (release chan struct{}, entered chan string) {
	release, entered = make(chan struct{}), make(chan string, 64)
	f.fake.Set(func(k *translatetest.Fake) { k.Gate, k.Entered = release, entered })
	return release, entered
}

func (f *trFixture) ungate() {
	f.fake.Set(func(k *translatetest.Fake) { k.Gate, k.Entered = nil, nil })
}

func expectEntered(t *testing.T, entered chan string, want string) {
	t.Helper()
	select {
	case got := <-entered:
		if got != want {
			t.Fatalf("provider call %q, want %q", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("no %s call reached the provider", want)
	}
}

// personSocket opens who's person socket past its snapshots.
func (f *trFixture) personSocket(t *testing.T, who string) *personClient {
	t.Helper()
	c := dialPerson(t, f.base, f.p(who).token)
	c.open()
	return c
}

// expectReady reads the next frame as a ready frame.
func expectReady(c *personClient) schema.MessageTranslationV1 {
	c.t.Helper()
	var doc schema.TranslationReadyV1
	c.expectFrame(schema.TranslationReadySchemaV1, &doc)
	return doc.Translation
}

// marker publishes a reset to every socket: the next frame a socket reads
// is this one when nothing else was queued for it.
func (f *trFixture) marker() {
	f.srv.person.publishAll(schema.TranslationResetV1{Schema: schema.TranslationResetSchemaV1, Scope: schema.TranslationResetServer, Reason: schema.TranslationResetOff})
}

func expectReset(c *personClient) schema.TranslationResetV1 {
	c.t.Helper()
	var doc schema.TranslationResetV1
	c.expectFrame(schema.TranslationResetSchemaV1, &doc)
	return doc
}

// TestTranslationOffChangesNothing: with no provider every route is 404
// translation_unavailable, nothing is written, and chat is as before.
func TestTranslationOffChangesNothing(t *testing.T) {
	f := newTrFixtureOff(t)
	id := f.post(t, "ann", "hola amigos que tal")
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/v2/channels/ops/translations", fmt.Sprintf(`{"request_id":"r","target":"en","message_ids":[%d],"mode":"explicit"}`, id)},
		{"GET", "/v1/translation/preferences", ""},
		{"PUT", "/v1/translation/preferences", `{"auto":false}`},
		{"GET", "/v1/translation/settings", ""},
		{"PUT", "/v1/translation/settings", `{"enabled":true,"hosted_private":false}`},
	} {
		res := f.call(t, tc.method, tc.path, "root", tc.body)
		if res.status != http.StatusNotFound || !strings.Contains(res.body, schema.ErrorCodeTranslationUnavailable) {
			t.Errorf("%s %s = %d %s, want 404 translation_unavailable", tc.method, tc.path, res.status, res.body)
		}
	}
	if _, found, err := f.srv.store.TranslationStateNow(context.Background()); err != nil || found {
		t.Fatalf("translation state written with no provider: %v %v", found, err)
	}
	if n := f.fake.Count(""); n != 0 {
		t.Fatalf("%d provider calls with no provider", n)
	}
}

// TestTranslationConfigRefusesHosted: hosted is refused at start until T5.
func TestTranslationConfigRefusesHosted(t *testing.T) {
	for _, tc := range []struct {
		cfg     TranslationConfig
		wantErr bool
	}{
		{TranslationConfig{}, false},
		{TranslationConfig{URL: "http://127.0.0.1:5000"}, false},
		{TranslationConfig{URL: "http://127.0.0.1:5000", Locality: schema.TranslationLocalitySelfHosted}, false},
		{TranslationConfig{URL: "http://127.0.0.1:5000", Locality: schema.TranslationLocalityHosted}, true},
		{TranslationConfig{URL: "http://127.0.0.1:5000", Locality: "elsewhere"}, true},
		{TranslationConfig{URL: "ftp://127.0.0.1"}, true},
		{TranslationConfig{URL: "http://u:p@127.0.0.1"}, true}, //nolint:gosec // a refused endpoint, no credential
		{TranslationConfig{URL: "http://127.0.0.1:5000", HostedPrivate: true}, true},
	} {
		if err := ValidateTranslationConfig(tc.cfg); (err != nil) != tc.wantErr {
			t.Errorf("%+v: %v, want error %t", tc.cfg, err, tc.wantErr)
		}
	}
}

// TestTranslationTranslatesAndDelivers: pending, then a ready frame with the
// parts, the source sent explicitly (never auto), then a free cache hit.
func TestTranslationTranslatesAndDelivers(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	c := f.personSocket(t, "ann")
	id := f.post(t, "olga", "hola **amigos**, mira https://example.com/x y ||secreto grande|| :smile: `code`")
	got := f.translate(t, "ann", trReq{ids: []int64{id}})
	if got.State != schema.TranslationStatePending {
		t.Fatalf("first answer %s, want pending", got.State)
	}
	ready := expectReady(c)
	if ready.State != schema.TranslationStateTranslated || ready.SourceLang != "es" || ready.MessageID != id || ready.RequestID != "r1" {
		t.Fatalf("ready %+v", ready)
	}
	kinds := map[schema.TranslationPartKind]bool{}
	for _, p := range ready.Parts {
		kinds[p.Kind] = true
	}
	for _, k := range []schema.TranslationPartKind{schema.TranslationPartText, schema.TranslationPartLink, schema.TranslationPartSpoiler,
		schema.TranslationPartEmoji, schema.TranslationPartCode} {
		if !kinds[k] {
			t.Errorf("no %s part in %+v", k, ready.Parts)
		}
	}
	for _, call := range f.fake.Calls("translate") {
		if call.Source == "" || call.Source == "auto" {
			t.Fatalf("translate sent source %q", call.Source)
		}
	}
	calls := f.fake.Count("")
	again := f.translate(t, "ann", trReq{ids: []int64{id}})
	if again.State != schema.TranslationStateTranslated || f.fake.Count("") != calls {
		t.Fatalf("second answer %s with %d new calls, want a free cache hit", again.State, f.fake.Count("")-calls)
	}
	if n := f.svc(t).counters.charges.Load(); n != 1 {
		t.Fatalf("%d charges, want 1", n)
	}
}

// TestTranslationMarkupLost: a provider that drops placeholders is a
// recorded markup_lost failure, never a broken translation.
func TestTranslationMarkupLost(t *testing.T) {
	f := newTrFixture(t, nil)
	f.fake.Set(func(k *translatetest.Fake) { k.Mangle = true })
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	c := f.personSocket(t, "ann")
	id := f.post(t, "olga", "hola amigos @ann mira esto ahora")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	if got := expectReady(c); got.State != schema.TranslationStateFailed || got.Reason != schema.TranslationReasonMarkupLost {
		t.Fatalf("ready %+v, want failed markup_lost", got)
	}
}

// TestTranslationStateOrder: the route's checks in order, and the
// per-reader states in both modes.
func TestTranslationStateOrder(t *testing.T) {
	f := newTrFixture(t, nil)
	ctx := context.Background()
	long := f.post(t, "olga", "hola amigos, como estan todos hoy")
	short := f.post(t, "olga", "jaja")
	emoji := f.post(t, "olga", ":smile: :tada:")
	removed := f.post(t, "olga", "esto se va a borrar pronto amigos")
	if _, err := f.srv.store.RemoveOwnMessage(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID, Scoped: true}, removed, "olga", time.Now()); err != nil {
		t.Fatal(err)
	}

	// Before consent: 409, and the target is checked before consent.
	if res := f.translateRaw(t, "ann", trReq{ids: []int64{long}, target: "xx"}); res.status != http.StatusBadRequest ||
		!strings.Contains(res.body, schema.ErrorCodeUnsupportedLanguage) {
		t.Fatalf("unlisted target = %d %s", res.status, res.body)
	}
	if res := f.translateRaw(t, "ann", trReq{ids: []int64{long}}); res.status != http.StatusConflict ||
		!strings.Contains(res.body, schema.ErrorCodeTranslationDisclosureRequired) {
		t.Fatalf("no consent = %d %s", res.status, res.body)
	}
	many := make([]int64, schema.MaxTranslateBatch+1)
	for i := range many {
		many[i] = long
	}
	if res := f.translateRaw(t, "ann", trReq{ids: many}); res.status != http.StatusBadRequest {
		t.Fatalf("a batch over the cap = %d", res.status)
	}
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	f.consent(t, "nina", schema.TranslationPreferencesV1{Target: "en", Auto: true, NeverTranslate: []string{"es"}})
	f.consent(t, "wes", schema.TranslationPreferencesV1{Target: "en", Auto: true})
	// Detections first, so the per-reader states are decided at the route.
	for _, id := range []int64{long, short} {
		f.translate(t, "ann", trReq{ids: []int64{id}})
	}
	f.idle(t)

	for _, tc := range []struct {
		name   string
		who    string
		id     int64
		mode   schema.TranslationMode
		target string
		want   schema.TranslationState
	}{
		{"removed", "ann", removed, schema.TranslationModeExplicit, "en", schema.TranslationStateNotTranslatable},
		{"no text", "ann", emoji, schema.TranslationModeExplicit, "en", schema.TranslationStateNoText},
		{"explicit translates", "ann", long, schema.TranslationModeExplicit, "en", schema.TranslationStateTranslated},
		{"explicit, short", "ann", short, schema.TranslationModeExplicit, "en", schema.TranslationStateTranslated},
		{"explicit, same language", "ann", long, schema.TranslationModeExplicit, "es", schema.TranslationStateSameLanguage},
		{"explicit ignores don't-translate", "nina", long, schema.TranslationModeExplicit, "en", schema.TranslationStateTranslated},
		{"auto, short is uncertain", "wes", short, schema.TranslationModeAuto, "en", schema.TranslationStateUncertain},
		{"auto, same language first", "wes", long, schema.TranslationModeAuto, "es", schema.TranslationStateSameLanguage},
		{"auto, don't-translate", "nina", long, schema.TranslationModeAuto, "en", schema.TranslationStateSameLanguage},
		{"auto translates", "wes", long, schema.TranslationModeAuto, "en", schema.TranslationStateTranslated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := f.translate(t, tc.who, trReq{ids: []int64{tc.id}, mode: tc.mode, target: tc.target})
			if got.State != tc.want {
				t.Fatalf("state %s, want %s (%+v)", got.State, tc.want, got)
			}
			if tc.want == schema.TranslationStateUncertain && got.Parts != nil {
				t.Fatal("an uncertain answer carries another reader's translation")
			}
		})
	}

	// The switch off: translation_off before the cache is read.
	if res := f.call(t, "PUT", "/v1/translation/settings", "root", `{"enabled":false,"hosted_private":false}`); res.status != http.StatusOK {
		t.Fatalf("switch off = %d %s", res.status, res.body)
	}
	if got := f.translate(t, "ann", trReq{ids: []int64{long}}); got.State != schema.TranslationStateTranslationOff {
		t.Fatalf("with the switch off: %s", got.State)
	}
}

// TestTranslationPerReaderEligibility: A's explicit translation of a short
// message, or of one in a language B does not translate, is never served to
// B's auto request, cached or joined.
func TestTranslationPerReaderEligibility(t *testing.T) {
	for _, tc := range []struct {
		name  string
		text  string
		prefs schema.TranslationPreferencesV1
		want  schema.TranslationState
		join  bool
	}{
		{"short, cached", "jaja", schema.TranslationPreferencesV1{Target: "en", Auto: true}, schema.TranslationStateUncertain, false},
		{"don't translate, cached", "hola amigos como estan", schema.TranslationPreferencesV1{Target: "en", Auto: true, NeverTranslate: []string{"es"}}, schema.TranslationStateSameLanguage, false},
		{"short, joined", "jaja", schema.TranslationPreferencesV1{Target: "en", Auto: true}, schema.TranslationStateUncertain, true},
		{"don't translate, joined", "hola amigos como estan", schema.TranslationPreferencesV1{Target: "en", Auto: true, NeverTranslate: []string{"es"}}, schema.TranslationStateSameLanguage, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrFixture(t, nil)
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			f.consent(t, "nina", tc.prefs)
			a, b := f.personSocket(t, "ann"), f.personSocket(t, "nina")
			id := f.post(t, "olga", tc.text)
			var release chan struct{}
			if tc.join {
				var entered chan string
				release, entered = f.gate()
				f.translate(t, "ann", trReq{ids: []int64{id}})
				expectEntered(t, entered, "detect")
				if got := f.translate(t, "nina", trReq{ids: []int64{id}, mode: schema.TranslationModeAuto}); got.State != schema.TranslationStatePending {
					t.Fatalf("B joined as %s", got.State)
				}
				f.ungate()
				close(release)
				if got := expectReady(b); got.State != tc.want || got.Parts != nil {
					t.Fatalf("B's frame %+v, want %s", got, tc.want)
				}
			} else {
				f.translate(t, "ann", trReq{ids: []int64{id}})
				f.idle(t)
				if got := f.translate(t, "nina", trReq{ids: []int64{id}, mode: schema.TranslationModeAuto}); got.State != tc.want || got.Parts != nil {
					t.Fatalf("B got %+v, want %s", got, tc.want)
				}
			}
			if got := expectReady(a); got.State != schema.TranslationStateTranslated {
				t.Fatalf("A's frame %+v", got)
			}
		})
	}
}

// TestTranslationFiftyConcurrentOneCall: fifty requests for one key make one
// detect, one translate and one charge.
func TestTranslationFiftyConcurrentOneCall(t *testing.T) {
	f := newTrFixture(t, nil)
	people := []string{"ann", "nina", "mona", "wes", "olga", "dina", "root"}
	for _, who := range people {
		f.consent(t, who, schema.TranslationPreferencesV1{})
	}
	id := f.post(t, "olga", "hola amigos, como estan todos hoy")
	release, _ := f.gate()
	var wg sync.WaitGroup
	states := make([]schema.TranslationState, 50)
	for i := range states {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			states[i] = f.translate(t, people[i%len(people)], trReq{ids: []int64{id}}).State
		}(i)
	}
	wg.Wait()
	f.ungate()
	close(release)
	f.idle(t)
	for i, s := range states {
		if s != schema.TranslationStatePending && s != schema.TranslationStateTranslated {
			t.Fatalf("request %d answered %s", i, s)
		}
	}
	if d, tr := f.callsFor("hola amigos"); d != 1 || tr != 1 {
		t.Fatalf("%d detect and %d translate calls, want 1 and 1", d, tr)
	}
	if n := f.svc(t).counters.charges.Load(); n != 1 {
		t.Fatalf("%d charges, want 1", n)
	}
}

// TestTranslationRacesMakeNoProviderCall: what happens to a queued job before
// its call cancels it, with no call for its text and no frame.
func TestTranslationRacesMakeNoProviderCall(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		// during runs while the job waits in the queue (or, with
		// afterDetect, between Detect and Translate).
		during      func(t *testing.T, f *trFixture, id int64)
		afterDetect bool
	}{
		{"edit", func(t *testing.T, f *trFixture, id int64) {
			if _, err := f.srv.store.EditOwnMessage(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID, Scoped: true}, id, "otra cosa distinta",
				func() time.Time { return time.Now().Add(time.Second) }); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"removal", func(t *testing.T, f *trFixture, id int64) {
			if _, err := f.srv.store.RemoveOwnMessage(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID, Scoped: true}, id, "olga", time.Now()); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the sole waiter's membership lost", func(t *testing.T, f *trFixture, _ int64) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.p("ann").ID); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"the sole waiter's consent withdrawn", func(t *testing.T, f *trFixture, _ int64) {
			if res := f.call(t, "PUT", "/v1/translation/preferences", "ann", `{"auto":false}`); res.status != http.StatusOK {
				t.Fatal(res.body)
			}
		}, false},
		{"the server switch turned off", func(t *testing.T, f *trFixture, _ int64) {
			if res := f.call(t, "PUT", "/v1/translation/settings", "root", `{"enabled":false,"hosted_private":false}`); res.status != http.StatusOK {
				t.Fatal(res.body)
			}
		}, false},
		{"access lost between Detect and Translate", func(t *testing.T, f *trFixture, _ int64) {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.p("ann").ID); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrFixture(t, func(c *TranslationConfig) { c.Concurrency = 1 })
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			c := f.personSocket(t, "ann")
			release, entered := f.gate()
			id := f.post(t, "olga", "mensaje de la carrera amigos")
			if tc.afterDetect {
				f.translate(t, "ann", trReq{ids: []int64{id}})
				expectEntered(t, entered, "detect")
				tc.during(t, f, id)
				release <- struct{}{} // the detect answers
			} else {
				// A blocker holds the one worker in a call; the job under test
				// waits in the queue behind it.
				blocker := f.post(t, "olga", "bloqueo del trabajador ahora")
				f.translate(t, "ann", trReq{ids: []int64{blocker}})
				expectEntered(t, entered, "detect")
				f.translate(t, "ann", trReq{ids: []int64{id}})
				tc.during(t, f, id)
				f.ungate()
				close(release)
			}
			f.ungate()
			f.idle(t)
			d, tr := f.callsFor("carrera")
			if tr != 0 || (!tc.afterDetect && d != 0) {
				t.Fatalf("%d detect and %d translate calls for the job, want none", d, tr)
			}
			var rows int
			if err := f.db(t).QueryRow(`SELECT COUNT(*) FROM translation_cache WHERE message_id = ?`, id).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows != 0 {
				t.Fatalf("%d cache rows for the job", rows)
			}
			// Nothing for the job reached ann: the next frame is the marker
			// (after the blocker's, which she may still read).
			f.marker()
			for {
				raw := c.raw()
				if personSchemaOf(t, raw) == schema.TranslationResetSchemaV1 {
					break
				}
				var doc schema.TranslationReadyV1
				_ = json.Unmarshal(raw, &doc)
				if doc.Translation.MessageID == id {
					t.Fatalf("a frame for the cancelled job: %s", raw)
				}
			}
		})
	}
}

// TestTranslationProviderChangedWhileQueued: a provider change ends the old
// service's queue: no call to either provider for the queued text.
func TestTranslationProviderChangedWhileQueued(t *testing.T) {
	f := newTrFixture(t, func(c *TranslationConfig) { c.Concurrency = 1 })
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	release, entered := f.gate()
	defer close(release)
	blocker := f.post(t, "olga", "bloqueo del trabajador ahora")
	id := f.post(t, "olga", "mensaje de la carrera amigos")
	f.translate(t, "ann", trReq{ids: []int64{blocker}})
	expectEntered(t, entered, "detect")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	other := translatetest.New()
	t.Cleanup(other.Close)
	if err := f.srv.configureTranslation(context.Background(), TranslationConfig{URL: other.URL}); err != nil {
		t.Fatal(err)
	}
	if d, tr := f.callsFor("carrera"); d+tr != 0 {
		t.Fatalf("%d calls to the old provider", d+tr)
	}
	if n := other.Count("detect") + other.Count("translate"); n != 0 {
		t.Fatalf("%d calls to the new provider", n)
	}
}

// TestTranslationLateAnswerWritesNoRow: an edit while the translate call is
// in flight: the answer lands nowhere and no frame is sent.
func TestTranslationLateAnswerWritesNoRow(t *testing.T) {
	f := newTrFixture(t, nil)
	ctx := context.Background()
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	c := f.personSocket(t, "ann")
	release, entered := f.gate()
	id := f.post(t, "olga", "hola amigos, como estan todos hoy")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	expectEntered(t, entered, "detect")
	release <- struct{}{}
	expectEntered(t, entered, "translate")
	if _, err := f.srv.store.EditOwnMessage(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID, Scoped: true}, id, "otro texto distinto",
		func() time.Time { return time.Now().Add(time.Second) }); err != nil {
		t.Fatal(err)
	}
	f.ungate()
	release <- struct{}{}
	f.idle(t)
	var rows int
	if err := f.db(t).QueryRow(`SELECT COUNT(*) FROM translation_cache WHERE message_id = ?`, id).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("the late answer wrote %d rows", rows)
	}
	f.marker()
	expectReset(c)
}

// TestTranslationNoFrameWithoutAccess: the socket asks again before writing
// a ready frame: no frame to a reader who lost access, or whose consent is
// for another provider, or for a provider no longer configured.
func TestTranslationNoFrameWithoutAccess(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, f *trFixture) (providerID string)
	}{
		{"access lost", func(t *testing.T, f *trFixture) string {
			if _, err := f.srv.store.RemoveChannelMember(ctx, "system", f.ops.ID, f.p("ann").ID); err != nil {
				t.Fatal(err)
			}
			return f.svc(t).info.ID
		}},
		{"consent withdrawn", func(t *testing.T, f *trFixture) string {
			if res := f.call(t, "PUT", "/v1/translation/preferences", "ann", `{"auto":false}`); res.status != http.StatusOK {
				t.Fatal(res.body)
			}
			return f.svc(t).info.ID
		}},
		{"frame of another provider", func(*testing.T, *trFixture) string { return "tp-0123456789abcdef0123456789abcdef" }},
		{"still allowed", func(t *testing.T, f *trFixture) string { return f.svc(t).info.ID }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrFixture(t, nil)
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			c := f.personSocket(t, "ann")
			id := f.post(t, "olga", "hola amigos, como estan todos hoy")
			item := f.svc(t).item(translationPlace{channelID: f.ops.ID}, "r1", "en", id, 0, schema.TranslationStateUncertain)
			src, err := f.srv.store.TranslationSources(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("olga").ID, Scoped: true}, []int64{id})
			if err != nil {
				t.Fatal(err)
			}
			item.Revision, item.SourceLang = src[id].Revision, "es"
			provider := tc.change(t, f)
			ref := translationRef{translationPlace: translationPlace{channelID: f.ops.ID}, messageID: id, revision: src[id].Revision, providerID: provider}
			if err := f.srv.person.publishTranslation(f.p("ann").ID, schema.TranslationReadyV1{Schema: schema.TranslationReadySchemaV1, Translation: item}, ref); err != nil {
				t.Fatal(err)
			}
			f.marker()
			raw := c.raw()
			delivered := personSchemaOf(t, raw) == schema.TranslationReadySchemaV1
			if delivered != (tc.name == "still allowed") {
				t.Fatalf("delivered=%t: %s", delivered, raw)
			}
		})
	}
}

// TestTranslationIsolation: the route reads with the caller's own
// visibility: an item is not_found exactly when the message is not in the
// caller's own read of the channel, and nothing of it reaches the provider.
func TestTranslationIsolation(t *testing.T) {
	f := newTrFixture(t, nil)
	ctx := context.Background()
	wide := f.post(t, "ann", "hola a todos los amigos aqui")
	whisper := f.mustPost(t, "ann", fmt.Sprintf(`{"body":"secreto susurrado para wes",%s}`, whisperAudience(f.p("wes").ID)))
	net := f.mustPost(t, "ann", fmt.Sprintf(`{"body":"secreto de la red uno",%s}`, netAudience(f.net1.ID)))
	removed := f.post(t, "ann", "mensaje que fue borrado ya")
	if _, err := f.srv.store.RemoveOwnMessage(ctx, f.ops.ID, store.Reader{PrincipalID: f.p("ann").ID, Scoped: true}, removed, "ann", time.Now()); err != nil {
		t.Fatal(err)
	}
	g, err := f.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "Pat", Origin: schema.GuestOriginAddress,
		Channels: []int64{f.ops.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	f.people["guest"] = &person{Principal: g.Principal, token: g.Token}
	after := f.post(t, "ann", "despues de que llego el invitado")

	// A non-member (a person, an agent and an operator who is not a member,
	// as TestReactionChannelGate) is refused before anything is read, byte
	// for byte as for a channel that does not exist.
	f.add(t, "op2", store.PrincipalHuman, false)
	if _, err := f.srv.store.SetRole(ctx, "system", f.root.ID, f.p("op2").ID, store.RoleOperator, nil); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"request_id":"r1","target":"en","message_ids":[%d],"mode":"explicit"}`, wide)
	for _, who := range []string{"nora", "nomad", "op2"} {
		member := f.raw(t, "POST", "/v2/channels/ops/translations", f.p(who).token, body)
		unknown := f.raw(t, "POST", "/v2/channels/never-was/translations", f.p(who).token, body)
		if member.status != http.StatusNotFound || !strings.Contains(member.body, "channel_not_found") ||
			member.body != unknown.body || fmt.Sprint(member.header) != fmt.Sprint(unknown.header) {
			t.Fatalf("%s: non-member = %+v, unknown channel = %+v", who, member, unknown)
		}
	}
	if n := f.providerCalls(); n != 0 {
		t.Fatalf("%d provider calls for non-members", n)
	}
	for _, who := range []string{"olga", "wes", "mona", "nina", "guest"} {
		f.consent(t, who, schema.TranslationPreferencesV1{})
	}
	visible := func(who string) map[int64]bool {
		ids, _ := f.listIDs(t, who, "/v2/channels/ops/messages?limit=100")
		out := map[int64]bool{}
		for _, id := range ids {
			out[id] = true
		}
		return out
	}
	for _, tc := range []struct {
		name string
		who  string
		id   int64
		want schema.TranslationState // "" means: as the read path says
	}{
		{"whisper outside the audience", "olga", whisper, schema.TranslationStateNotFound},
		{"whisper inside the audience", "wes", whisper, ""},
		{"net message to its monitor", "mona", net, ""},
		{"net message outside the net", "wes", net, schema.TranslationStateNotFound},
		{"guest before the history bound", "guest", wide, schema.TranslationStateNotFound},
		{"guest after the history bound", "guest", after, ""},
		{"removed message", "olga", removed, schema.TranslationStateNotTranslatable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := f.translate(t, tc.who, trReq{ids: []int64{tc.id}})
			readable := visible(tc.who)[tc.id]
			if tc.want == "" {
				if !readable {
					t.Fatalf("the read path hides %d from %s", tc.id, tc.who)
				}
				if got.State == schema.TranslationStateNotFound {
					t.Fatalf("readable message answered not_found")
				}
				return
			}
			if got.State != tc.want {
				t.Fatalf("state %s, want %s", got.State, tc.want)
			}
			if tc.want == schema.TranslationStateNotFound && (readable || got.Revision != 0 || got.SourceLang != "") {
				t.Fatalf("not_found leaks: readable=%t %+v", readable, got)
			}
		})
	}
	f.idle(t)
	for _, secret := range []string{"secreto susurrado", "secreto de la red", "borrado"} {
		if d, tr := f.callsFor(secret); (secret == "borrado" && d+tr != 0) || (secret != "borrado" && tr > 1) {
			t.Fatalf("%q reached the provider %d times", secret, d+tr)
		}
	}
	// The outsiders' requests above sent nothing of the whisper or the
	// net message: only wes's and mona's own did.
	for _, c := range f.fake.Calls("") {
		if c.APIKey != "" {
			t.Fatal("an API key was sent with none configured")
		}
	}
}

// TestTranslationRecoveryWindow: a transient failure is served free for 24 h
// and charged after it.
func TestTranslationRecoveryWindow(t *testing.T) {
	for _, tc := range []struct {
		after       time.Duration
		wantCharged bool
	}{
		{23*time.Hour + 59*time.Minute, false},
		{24*time.Hour + time.Minute, true},
	} {
		t.Run(tc.after.String(), func(t *testing.T) {
			f := newTrFixture(t, nil)
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			f.fake.Set(func(k *translatetest.Fake) { k.Status = http.StatusInternalServerError })
			id := f.post(t, "olga", "hola amigos, como estan todos hoy")
			f.translate(t, "ann", trReq{ids: []int64{id}})
			f.idle(t)
			svc := f.svc(t)
			charges, calls := svc.counters.charges.Load(), f.providerCalls()
			f.fake.Set(func(k *translatetest.Fake) { k.Status = 0 })
			f.clock.Advance(tc.after)
			got := f.translate(t, "ann", trReq{ids: []int64{id}})
			f.idle(t)
			charged := svc.counters.charges.Load() > charges
			if charged != tc.wantCharged {
				t.Fatalf("after %v: charged=%t (state %s), want %t", tc.after, charged, got.State, tc.wantCharged)
			}
			if !tc.wantCharged && (got.State != schema.TranslationStateFailed || got.Reason != schema.TranslationReasonProviderError || f.providerCalls() != calls) {
				t.Fatalf("inside the window: %+v with %d new calls", got, f.providerCalls()-calls)
			}
		})
	}
}

// TestTranslationProviderEpochABA: each provider change clears consent and
// the cache, bumps the persisted epoch and sends the reset with it.
func TestTranslationProviderEpochABA(t *testing.T) {
	f := newTrFixture(t, nil)
	ctx := context.Background()
	b := translatetest.New()
	t.Cleanup(b.Close)
	a := f.fake.URL
	c := f.personSocket(t, "ann")
	id := f.post(t, "olga", "hola amigos, como estan todos hoy")
	for i, step := range []struct {
		url       string
		wantEpoch int64
	}{{b.URL, 2}, {a, 3}} {
		f.consent(t, "ann", schema.TranslationPreferencesV1{})
		f.translate(t, "ann", trReq{ids: []int64{id}})
		f.idle(t)
		if ready := expectReady(c); ready.State != schema.TranslationStateTranslated {
			t.Fatalf("step %d: %+v", i, ready)
		}
		if err := f.srv.configureTranslation(ctx, TranslationConfig{URL: step.url}); err != nil {
			t.Fatal(err)
		}
		if reset := expectReset(c); reset.Reason != schema.TranslationResetProviderChanged || reset.ProviderEpoch != step.wantEpoch {
			t.Fatalf("step %d: reset %+v, want epoch %d", i, reset, step.wantEpoch)
		}
		var settings schema.TranslationSettingsV1
		res := f.call(t, "GET", "/v1/translation/settings", "ann", "")
		if err := json.Unmarshal([]byte(res.body), &settings); err != nil || settings.ProviderEpoch != step.wantEpoch {
			t.Fatalf("step %d: settings %s", i, res.body)
		}
		if res := f.translateRaw(t, "ann", trReq{ids: []int64{id}}); res.status != http.StatusConflict {
			t.Fatalf("step %d: old consent still accepted: %d", i, res.status)
		}
		var rows int
		if err := f.db(t).QueryRow(`SELECT COUNT(*) FROM translation_cache`).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("step %d: %d cache rows survived (%v)", i, rows, err)
		}
	}
}

// TestTranslationBreakerAndChatWithProviderDown: chat is served with the
// provider down; five failures open the breaker (nothing is sent while it
// is open); after 60 s it closes.
func TestTranslationBreakerAndChatWithProviderDown(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	f.fake.Set(func(k *translatetest.Fake) { k.Status = http.StatusBadGateway })
	for i := range translateBreakerFailures {
		id := f.post(t, "olga", fmt.Sprintf("mensaje numero %d para fallar ahora", i))
		f.translate(t, "ann", trReq{ids: []int64{id}})
		f.idle(t)
	}
	calls := f.providerCalls()
	id := f.post(t, "olga", "este mensaje llega con el proveedor caido")
	if got := f.translate(t, "ann", trReq{ids: []int64{id}}); got.State != schema.TranslationStateFailed || got.Reason != schema.TranslationReasonProviderUnavailable {
		t.Fatalf("breaker open: %+v", got)
	}
	if f.providerCalls() != calls {
		t.Fatal("a call was made with the breaker open")
	}
	f.fake.Set(func(k *translatetest.Fake) { k.Status = 0 })
	f.clock.Advance(translateBreakerOpen + time.Second)
	c := f.personSocket(t, "ann")
	if got := f.translate(t, "ann", trReq{ids: []int64{id}}); got.State != schema.TranslationStatePending {
		t.Fatalf("breaker closed: %+v", got)
	}
	if ready := expectReady(c); ready.State != schema.TranslationStateTranslated {
		t.Fatalf("after the breaker closed: %+v", ready)
	}
}

// TestTranslationSlowProviderLeavesPostingAlone: a provider that takes as
// long as it likes changes nothing on the post-to-frame path.
func TestTranslationSlowProviderLeavesPostingAlone(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	release, entered := f.gate()
	defer close(release)
	id := f.post(t, "olga", "hola amigos, como estan todos hoy")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	expectEntered(t, entered, "detect") // the provider now hangs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := startReader(ctx, dialAs(t, ctx, f.base, "/v2/ws?channel=ops", f.p("ann").token))
	start := time.Now()
	posted := f.post(t, "olga", "un mensaje nuevo mientras tanto")
	ws.waitForID(t, posted)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("post to frame took %v with the provider hung", d)
	}
}

// TestTranslationPreferencesAndSettingsRoutes: guests keep only the
// acknowledgement; a hosted opt-in has nothing to opt in to; the switches
// need change_server_settings, and turning them off resets every socket.
func TestTranslationPreferencesAndSettingsRoutes(t *testing.T) {
	f := newTrFixture(t, nil)
	ctx := context.Background()
	g, err := f.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "Pat", Origin: schema.GuestOriginAddress,
		Channels: []int64{f.ops.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	f.people["guest"] = &person{Principal: g.Principal, token: g.Token}
	svc := f.svc(t)
	provider := svc.info.ID
	for _, tc := range []struct {
		who, method, path, body string
		want                    int
	}{
		{"guest", "PUT", "/v1/translation/preferences", fmt.Sprintf(`{"auto":false,"disclosure_ack_provider_id":%q}`, provider), 200},
		{"guest", "PUT", "/v1/translation/preferences", `{"auto":true}`, 400},
		{"guest", "PUT", "/v1/translation/preferences", `{"auto":false,"target":"en"}`, 400},
		{"ann", "PUT", "/v1/translation/preferences", fmt.Sprintf(`{"auto":false,"hosted_opt_in_provider_id":%q}`, provider), 400},
		{"ann", "PUT", "/v1/translation/preferences", `{"auto":false,"disclosure_ack_provider_id":"tp-0123456789abcdef0123456789abcdef"}`, 409},
		{"ann", "PUT", "/v1/translation/preferences", `{"auto":true,"target":"en","never_translate":["de"]}`, 200},
		{"ann", "GET", "/v1/translation/preferences", "", 200},
		{"ann", "GET", "/v1/translation/settings", "", 200},
		{"ann", "PUT", "/v1/translation/settings", `{"enabled":false,"hosted_private":false}`, 403},
		{"root", "PUT", "/v1/translation/settings", `{"enabled":true}`, 400},
	} {
		if res := f.call(t, tc.method, tc.path, tc.who, tc.body); res.status != tc.want {
			t.Errorf("%s %s %s %s = %d %s, want %d", tc.who, tc.method, tc.path, tc.body, res.status, res.body, tc.want)
		}
	}
	// The first GET starts a background refresh. Wait for it to fill the cache.
	waitFor(t, "the settings request to cache the provider's languages", func() bool {
		_, ok, _ := svc.cachedLanguages()
		return ok
	})
	var settings schema.TranslationSettingsV1
	res := f.call(t, "GET", "/v1/translation/settings", "ann", "")
	if err := json.Unmarshal([]byte(res.body), &settings); err != nil || settings.Validate() != nil {
		t.Fatalf("settings %s", res.body)
	}
	if !settings.Enabled || settings.ProviderID != provider || settings.ProviderEpoch != 1 || len(settings.Languages) == 0 ||
		settings.Locality != schema.TranslationLocalitySelfHosted || strings.Contains(res.body, "api_key") {
		t.Fatalf("settings %+v", settings)
	}
	c := f.personSocket(t, "ann")
	if res := f.call(t, "PUT", "/v1/translation/settings", "root", `{"enabled":false,"hosted_private":false}`); res.status != http.StatusOK {
		t.Fatalf("switch off = %d %s", res.status, res.body)
	}
	if reset := expectReset(c); reset.Reason != schema.TranslationResetOff || reset.ProviderEpoch != 0 {
		t.Fatalf("reset %+v", reset)
	}
	if n := f.auditCount(t, store.AuditTranslationSettingsChanged); n != 1 {
		t.Fatalf("%d settings audit rows, want 1", n)
	}
}

// TestTranslationRequestLimit: the request-count bucket answers 429 with
// Retry-After before the body is read.
func TestTranslationRequestLimit(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	id := f.post(t, "olga", "jaja")
	var last wireResult
	for range translateRequestBurst + 1 {
		last = f.translateRaw(t, "ann", trReq{ids: []int64{id}})
	}
	if last.status != http.StatusTooManyRequests {
		t.Fatalf("request %d = %d %s", translateRequestBurst+1, last.status, last.body)
	}
}

// TestTranslationBodyCap: a body over the cap answers not_translatable
// without being parsed, charged or sent; one at the cap is translated.
func TestTranslationBodyCap(t *testing.T) {
	const maxChars = 50
	limit := translateMaxBodyFactor * maxChars
	for _, tc := range []struct {
		name string
		size int
		want schema.TranslationState
	}{
		{"at the cap", limit, schema.TranslationStatePending},
		{"just over the cap", limit + 1, schema.TranslationStateNotTranslatable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTrFixture(t, func(c *TranslationConfig) { c.MaxChars = maxChars })
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			text := strings.Repeat("hola ", tc.size/5+1)[:tc.size]
			id := f.post(t, "olga", text)
			got := f.translate(t, "ann", trReq{ids: []int64{id}})
			f.idle(t)
			if got.State != tc.want {
				t.Fatalf("state %s, want %s", got.State, tc.want)
			}
			charges := f.svc(t).counters.charges.Load()
			if tc.want == schema.TranslationStateNotTranslatable && (f.providerCalls() != 0 || charges != 0) {
				t.Fatalf("%d provider calls and %d charges over the cap", f.providerCalls(), charges)
			}
		})
	}
}

// TestTranslationBatchCapBackstop: a text the segmenter splits into more
// provider batches than one job may send is not_translatable, with no
// Translate call.
func TestTranslationBatchCapBackstop(t *testing.T) {
	f := newTrFixture(t, func(c *TranslationConfig) { c.MaxBatch = 1 })
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	c := f.personSocket(t, "ann")
	var b strings.Builder
	for i := range translateMaxBatchesPerJob + 1 {
		fmt.Fprintf(&b, "palabra%c ||secreto%c|| ", 'a'+i, 'a'+i)
	}
	id := f.post(t, "olga", b.String())
	if got := f.translate(t, "ann", trReq{ids: []int64{id}}); got.State != schema.TranslationStatePending {
		t.Fatalf("answer %s", got.State)
	}
	if got := expectReady(c); got.State != schema.TranslationStateNotTranslatable {
		t.Fatalf("frame %+v, want not_translatable", got)
	}
	if n := f.fake.Count("translate"); n != 0 {
		t.Fatalf("%d translate calls past the batch cap", n)
	}
}

// TestTranslationAdmittedBeforeEveryTranslateCall: even when the detection
// is cached, every Translate call is preceded by its own admission check.
func TestTranslationAdmittedBeforeEveryTranslateCall(t *testing.T) {
	f := newTrFixture(t, func(c *TranslationConfig) { c.MaxBatch = 1 })
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	var mu sync.Mutex
	var trail []string
	svc := f.svc(t)
	svc.afterAdmit = func(call string) { mu.Lock(); trail = append(trail, "admit:"+call); mu.Unlock() }
	svc.beforeCall = func(call string) { mu.Lock(); trail = append(trail, "call:"+call); mu.Unlock() }
	id := f.post(t, "olga", "hola amigos ||como estan|| todos hoy")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	f.idle(t)
	mu.Lock()
	trail = nil // the detection is now cached
	mu.Unlock()
	f.translate(t, "ann", trReq{ids: []int64{id}, target: "de"})
	f.idle(t)
	mu.Lock()
	defer mu.Unlock()
	calls := 0
	for i, step := range trail {
		if step == "call:translate" {
			calls++
			if i == 0 || trail[i-1] != "admit:translate" {
				t.Fatalf("a Translate call without its own admission: %v", trail)
			}
		}
	}
	if calls < 2 {
		t.Fatalf("%d translate calls, want several batches: %v", calls, trail)
	}
}

// TestTranslationLanguagesFailureRemembered: a failed language-list read is
// remembered for a while instead of asked again on every request, and the
// settings answer never waits on it.
func TestTranslationLanguagesFailureRemembered(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	f.fake.Set(func(k *translatetest.Fake) { k.Status = http.StatusInternalServerError })
	id := f.post(t, "olga", "jaja")
	for range 3 {
		f.translateRaw(t, "ann", trReq{ids: []int64{id}})
	}
	f.idle(t)
	if n := f.fake.Count("languages"); n != 1 {
		t.Fatalf("%d language reads, want 1 while the failure is remembered", n)
	}
	if res := f.call(t, "GET", "/v1/translation/settings", "ann", ""); res.status != http.StatusOK {
		t.Fatalf("settings with the list unreadable = %d %s", res.status, res.body)
	}
	f.clock.Advance(translateLanguagesRetry + time.Second)
	f.translateRaw(t, "ann", trReq{ids: []int64{id}})
	f.idle(t)
	if n := f.fake.Count("languages"); n != 2 {
		t.Fatalf("%d language reads after the retry interval, want 2", n)
	}
}

// TestTranslationConsentNeedsOwnSignIn: a credential made by someone else
// (an operator's act-as, say) cannot write a person's consent.
func TestTranslationConsentNeedsOwnSignIn(t *testing.T) {
	f := newTrFixture(t, nil)
	_, other, err := f.srv.store.CreateCredential(context.Background(), "system", f.p("ann").ID, "act-as", nil)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"auto":false,"disclosure_ack_provider_id":%q}`, f.svc(t).info.ID)
	res := f.callREST(t, "PUT", "/v1/translation/preferences", other, body)
	if res.status != http.StatusForbidden || !strings.Contains(res.body, schema.ErrorCodeOwnSignInRequired) {
		t.Fatalf("another's credential = %d %s", res.status, res.body)
	}
	if prefs, err := f.srv.store.TranslationPreferences(context.Background(), f.p("ann").ID); err != nil || prefs.DisclosureAckProviderID != "" {
		t.Fatalf("consent written: %+v %v", prefs, err)
	}
	if res := f.call(t, "PUT", "/v1/translation/preferences", "ann", body); res.status != http.StatusOK {
		t.Fatalf("own sign-in = %d %s", res.status, res.body)
	}
	// An agent keeps the route (its credential is always issued to it).
	if res := f.call(t, "PUT", "/v1/translation/preferences", "aria", body); res.status != http.StatusOK {
		t.Fatalf("agent = %d %s", res.status, res.body)
	}
}

// TestTranslationHostedPrivateRefusedWhenSelfHosted: hosted_private means
// nothing for a self-hosted provider and is refused.
func TestTranslationHostedPrivateRefusedWhenSelfHosted(t *testing.T) {
	f := newTrFixture(t, nil)
	res := f.call(t, "PUT", "/v1/translation/settings", "root", `{"enabled":true,"hosted_private":true}`)
	if res.status != http.StatusBadRequest {
		t.Fatalf("hosted_private on a self-hosted provider = %d %s", res.status, res.body)
	}
	if st, _, err := f.srv.store.TranslationStateNow(context.Background()); err != nil || st.HostedPrivate {
		t.Fatalf("state %+v %v", st, err)
	}
}

// TestTranslationAPIKeyRedacted: no format verb or log prints the key.
func TestTranslationAPIKeyRedacted(t *testing.T) {
	cfg := TranslationConfig{URL: "http://127.0.0.1:5000", APIKey: "sekrit-key"} //nolint:gosec // a test value checked to be redacted
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "cfg", cfg, "key", cfg.APIKey)
	for _, out := range []string{
		fmt.Sprintf("%v", cfg), fmt.Sprintf("%+v", cfg), fmt.Sprintf("%#v", cfg), fmt.Sprintf("%s", cfg.APIKey),
		fmt.Sprintf("%q", cfg.APIKey), fmt.Sprintf("%x", cfg.APIKey), logged.String(),
	} {
		if strings.Contains(out, "sekrit") || strings.Contains(out, fmt.Sprintf("%x", "sekrit")) {
			t.Fatalf("the key printed: %s", out)
		}
	}
	if string(cfg.APIKey) != "sekrit-key" {
		t.Fatal("the key itself was changed")
	}
}

// TestTranslationStartWithoutProviderClearsCache: with no provider the
// sweeper does not run, so a start without one deletes the old provider's
// derived rows; with nothing stored it writes nothing.
func TestTranslationStartWithoutProviderClearsCache(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	id := f.post(t, "olga", "hola amigos, como estan todos hoy")
	f.translate(t, "ann", trReq{ids: []int64{id}})
	f.idle(t)
	f.srv.stopTranslation()
	ctx := context.Background()
	for _, want := range []int64{2, 0} { // a detection and a translation, then nothing
		n, err := f.srv.store.ClearTranslationCache(ctx)
		if err != nil || n != want {
			t.Fatalf("cleared %d (%v), want %d", n, err, want)
		}
	}
}

// TestWhoAmITranslationCapability: whoami says translation is offered only
// with a provider configured and the switch on (issue #2837), so a client
// with none never asks for the settings, which would answer 404.
func TestWhoAmITranslationCapability(t *testing.T) {
	translation := func(t *testing.T, f *trFixture, who string) bool {
		t.Helper()
		res := f.call(t, "GET", "/v1/whoami", who, "")
		if res.status != http.StatusOK {
			t.Fatalf("whoami: status %d: %s", res.status, res.body)
		}
		var doc schema.WhoAmIResponseV1
		if err := json.Unmarshal([]byte(res.body), &doc); err != nil {
			t.Fatal(err)
		}
		return doc.Capabilities != nil && doc.Capabilities.Translation
	}
	setSwitch := func(t *testing.T, f *trFixture, on bool) {
		t.Helper()
		body := `{"enabled":false,"hosted_private":false}`
		if on {
			body = `{"enabled":true,"hosted_private":false}`
		}
		if res := f.call(t, "PUT", "/v1/translation/settings", "root", body); res.status != http.StatusOK {
			t.Fatalf("switch: status %d: %s", res.status, res.body)
		}
	}
	tests := []struct {
		name  string
		setup func(t *testing.T) *trFixture
		want  bool
	}{
		{"no provider", newTrFixtureOff, false},
		{"a provider and the switch on", func(t *testing.T) *trFixture { return newTrFixture(t, nil) }, true},
		{"a provider and the switch off", func(t *testing.T) *trFixture {
			f := newTrFixture(t, nil)
			setSwitch(t, f, false)
			return f
		}, false},
		{"the switch turned on again", func(t *testing.T) *trFixture {
			f := newTrFixture(t, nil)
			setSwitch(t, f, false)
			setSwitch(t, f, true)
			return f
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.setup(t)
			for _, who := range []string{"ann", "root"} {
				if got := translation(t, f, who); got != tt.want {
					t.Errorf("%s: capabilities.translation = %v, want %v", who, got, tt.want)
				}
			}
		})
	}
}
