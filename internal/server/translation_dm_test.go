package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/server/translate/translatetest"
	"github.com/njdaniel/conch/pkg/schema"
)

// Translation in direct messages, the server's half (issue #2838; docs/
// design/chat-translation.md §4.4, §5.1, §10 T4), over the fixture of
// translation_test.go: the real handler, store and person socket, and a fake
// provider. ann and olga have a conversation; wes has one with olga.

// openDM opens olga's conversation with to. She writes the first message in it:
// the other person does not see an empty one.
func (f *trFixture) openDM(t *testing.T, to string) int64 {
	t.Helper()
	conv, err := f.srv.store.OpenDM(t.Context(), f.p("olga").ID, f.p(to).ID, f.srv.now())
	if err != nil {
		t.Fatal(err)
	}
	return conv.ID
}

func (f *trFixture) sendDM(t *testing.T, conv int64, text string) int64 {
	t.Helper()
	return f.sendDMAs(t, "olga", conv, text)
}

func (f *trFixture) sendDMAs(t *testing.T, who string, conv int64, text string) int64 {
	t.Helper()
	raw, _ := json.Marshal(schema.PostDMMessageRequestV1{Body: text, ClientNonce: strings.ReplaceAll(strings.ReplaceAll(text, " ", "-"), ",", "")})
	res := f.call(t, "POST", fmt.Sprintf("/v1/dms/%d/messages", conv), who, string(raw))
	var m schema.PostDMMessageResponseV1
	if err := json.Unmarshal([]byte(res.body), &m); err != nil || res.status != http.StatusCreated {
		t.Fatalf("%s sends = %d %s", who, res.status, res.body)
	}
	return m.Message.ID
}

func dmTranslatePath(conv int64) string { return fmt.Sprintf("/v1/dms/%d/translations", conv) }

func translateBody(ids ...int64) string {
	raw, _ := json.Marshal(schema.TranslateMessagesRequestV1{RequestID: "r1", Target: "en", MessageIDs: ids, Mode: schema.TranslationModeExplicit})
	return string(raw)
}

// translateDM asks for one direct message and returns its item.
func (f *trFixture) translateDM(t *testing.T, who string, conv, id int64) schema.MessageTranslationV1 {
	t.Helper()
	res := f.call(t, "POST", dmTranslatePath(conv), who, translateBody(id))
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
	item := resp.Translations[0]
	if item.Kind != schema.TranslationMessageDM || item.ConversationID != conv || item.ChannelID != 0 || item.MessageID != id {
		t.Fatalf("the item names %+v, want message %d of conversation %d", item, id, conv)
	}
	return item
}

// readyFrames publishes the marker and returns the ready frames c had before
// it; other frames (a new message, a call) are passed over.
func (f *trFixture) readyFrames(c *personClient) []schema.MessageTranslationV1 {
	c.t.Helper()
	f.marker()
	var out []schema.MessageTranslationV1
	for {
		raw := c.raw()
		switch personSchemaOf(c.t, raw) {
		case schema.TranslationResetSchemaV1:
			return out
		case schema.TranslationReadySchemaV1:
			var doc schema.TranslationReadyV1
			if err := json.Unmarshal(raw, &doc); err != nil {
				c.t.Fatal(err)
			}
			out = append(out, doc.Translation)
		}
	}
}

// TestDMTranslationBothParties: each party has the other's message translated;
// the frame goes to the sockets of the one who asked. The same message number
// in another conversation is another message.
func TestDMTranslationBothParties(t *testing.T) {
	f := newTrFixture(t, nil)
	for _, who := range []string{"ann", "olga", "wes"} {
		f.consent(t, who, schema.TranslationPreferencesV1{})
	}
	conv, other := f.openDM(t, "ann"), f.openDM(t, "wes")
	id, otherID := f.sendDM(t, conv, "hola amiga, como estas hoy"), f.sendDM(t, other, "nos vemos en la plaza grande")
	if id != otherID {
		t.Fatalf("the first messages are %d and %d, want one number", id, otherID)
	}
	ann, ann2, olga := f.personSocket(t, "ann"), f.personSocket(t, "ann"), f.personSocket(t, "olga")
	if got := f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStatePending {
		t.Fatalf("first answer %s, want pending", got.State)
	}
	f.idle(t)
	for name, c := range map[string]*personClient{"first": ann, "second": ann2} {
		got := f.readyFrames(c)
		if len(got) != 1 || got[0].State != schema.TranslationStateTranslated || got[0].ConversationID != conv || got[0].MessageID != id || got[0].RequestID != "r1" {
			t.Fatalf("ann's %s session got %+v", name, got)
		}
	}
	if got := f.readyFrames(olga); len(got) != 0 {
		t.Fatalf("the peer got %+v", got)
	}
	calls := f.providerCalls()
	if got := f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStateTranslated || f.providerCalls() != calls {
		t.Fatalf("asked again: %s after %d new calls, want the cached one", got.State, f.providerCalls()-calls)
	}
	if got := f.translateDM(t, "wes", other, otherID); got.State != schema.TranslationStatePending {
		t.Fatalf("the other conversation's message answered %s, want pending", got.State)
	}
	f.idle(t)
	if d, tr := f.callsFor("plaza"); d != 1 || tr != 1 {
		t.Fatalf("%d detect and %d translate calls for the other conversation's message, want 1 and 1", d, tr)
	}
	olga = f.personSocket(t, "olga") // without the markers read above
	reply := f.sendDMAs(t, "ann", conv, "muy bien, gracias por preguntar")
	if got := f.translateDM(t, "olga", conv, reply); got.State != schema.TranslationStatePending {
		t.Fatalf("the reply answered %s, want pending", got.State)
	}
	f.idle(t)
	if got := f.readyFrames(olga); len(got) != 1 || got[0].MessageID != reply || got[0].State != schema.TranslationStateTranslated {
		t.Fatalf("the peer got %+v, want the reply", got)
	}
}

// TestDMTranslationAuthorLearnsNothing: the author's answer for their own
// message is the same, byte for byte, before, while and after the reader has
// it translated. Another answer would tell them that it was read, which read
// marks keep private.
func TestDMTranslationAuthorLearnsNothing(t *testing.T) {
	asks := map[string]schema.TranslateMessagesRequestV1{
		"explicit":       {Target: "en", Mode: schema.TranslationModeExplicit},
		"auto":           {Target: "en", Mode: schema.TranslationModeAuto},
		"retry":          {Target: "en", Mode: schema.TranslationModeExplicit, Retry: true},
		"another target": {Target: "de", Mode: schema.TranslationModeExplicit},
		"its language":   {Target: "es", Mode: schema.TranslationModeExplicit},
	}
	for _, edited := range []bool{false, true} {
		for _, down := range []bool{false, true} {
			t.Run(fmt.Sprintf("edited=%t, provider down=%t", edited, down), func(t *testing.T) {
				f := newTrFixture(t, func(c *TranslationConfig) { c.Concurrency = 1 })
				f.consent(t, "ann", schema.TranslationPreferencesV1{})
				f.consent(t, "olga", schema.TranslationPreferencesV1{})
				conv := f.openDM(t, "ann")
				id := f.sendDM(t, conv, "hola amiga, como estas hoy")
				if edited {
					if _, err := f.srv.store.EditDMMessage(t.Context(), f.p("olga").ID, conv, id, "hola amiga, como estas ahora",
						func() time.Time { return f.srv.now().Add(time.Second) }); err != nil {
						t.Fatal(err)
					}
				}
				c := f.personSocket(t, "olga")
				answers := func() map[string]string {
					t.Helper()
					out := make(map[string]string, len(asks))
					for name, req := range asks {
						req.RequestID, req.MessageIDs = "r1", []int64{id}
						raw, _ := json.Marshal(req)
						res := f.raw(t, "POST", dmTranslatePath(conv), f.p("olga").token, string(raw))
						if res.status != http.StatusOK || !strings.Contains(res.body, `"`+string(schema.TranslationStateNotTranslatable)+`"`) {
							t.Errorf("%s = %d %s, want not_translatable", name, res.status, res.body)
						}
						out[name] = fmt.Sprint(res.status, res.header, res.body)
					}
					return out
				}
				before := answers()
				same := func(when string) {
					t.Helper()
					for name, got := range answers() {
						if got != before[name] {
							t.Errorf("%s, %s: the author gets %s, before %s", when, name, got, before[name])
						}
					}
				}
				if n := f.providerCalls(); n != 0 {
					t.Fatalf("%d provider calls for the author", n)
				}
				if down {
					f.openBreaker(t)
					same("the breaker open")
					if got := f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStateFailed {
						t.Fatalf("the reader's answer is %s, want failed", got.State)
					}
					same("after the reader's failed")
				} else {
					release, entered := f.gate()
					f.translateDM(t, "ann", conv, id)
					expectEntered(t, entered, "detect")
					same("while the reader's waits")
					f.ungate()
					close(release)
					f.idle(t)
					if got := f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStateTranslated {
						t.Fatalf("the reader's answer is %s, want translated", got.State)
					}
					same("after the reader's")
				}
				if got := f.readyFrames(c); len(got) != 0 {
					t.Errorf("the author got frames %+v", got)
				}
			})
		}
	}
}

// openBreaker makes the provider fail until nothing more is sent to it.
func (f *trFixture) openBreaker(t *testing.T) {
	t.Helper()
	f.fake.Set(func(k *translatetest.Fake) { k.Status = http.StatusBadGateway })
	for i := range translateBreakerFailures {
		f.translate(t, "ann", trReq{ids: []int64{f.post(t, "olga", fmt.Sprintf("mensaje numero %d para fallar ahora", i))}})
		f.idle(t)
	}
}

// TestDMTranslationRefusals: everyone who may not read the conversation, and
// every credential that is not a person's own sign-in. A conversation of two
// others answers byte for byte as one that does not exist, also to the
// operator, also without a provider, and nothing reaches the provider.
func TestDMTranslationRefusals(t *testing.T) {
	for _, provider := range []bool{true, false} {
		t.Run(fmt.Sprintf("provider=%t", provider), func(t *testing.T) {
			f := newTrFixtureOff(t)
			if provider {
				if err := f.srv.configureTranslation(t.Context(), TranslationConfig{URL: f.fake.URL}); err != nil {
					t.Fatal(err)
				}
				for _, who := range []string{"ann", "nora", "wes", "root"} {
					f.consent(t, who, schema.TranslationPreferencesV1{})
				}
			}
			conv := f.openDM(t, "ann")
			id := f.sendDM(t, conv, "un secreto entre las dos")
			ctx := context.Background()
			_, actAs, err := f.srv.store.CreateCredential(ctx, "system", f.p("ann").ID, "act-as", nil)
			if err != nil {
				t.Fatal(err)
			}
			g, err := f.srv.store.CreateGuest(ctx, "system", store.NewGuest{Label: "Pat", Origin: schema.GuestOriginAddress,
				Channels: []int64{f.ops.ID}, Idle: time.Hour, Absolute: 24 * time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			// same is the caller's answer for the conversation, which must be
			// the one for a conversation that does not exist.
			same := func(t *testing.T, token, body string) rawResponse {
				t.Helper()
				theirs, none := f.raw(t, "POST", dmTranslatePath(conv), token, body), f.raw(t, "POST", dmTranslatePath(9999), token, body)
				if theirs.status != none.status || theirs.body != none.body || fmt.Sprint(theirs.header) != fmt.Sprint(none.header) {
					t.Fatalf("theirs %+v, one that does not exist %+v", theirs, none)
				}
				return theirs
			}
			for _, tc := range []struct {
				name, token, code string
				status            int
			}{
				{"another member", f.p("wes").token, schema.ErrorCodeDMNotFound, http.StatusNotFound},
				{"a person in no channel", f.p("nora").token, schema.ErrorCodeDMNotFound, http.StatusNotFound},
				{"the operator", f.rootTok, schema.ErrorCodeDMNotFound, http.StatusNotFound},
				{"a credential issued for a party", actAs, schema.ErrorCodeOwnSignInRequired, http.StatusForbidden},
				{"an agent", f.p("aria").token, "forbidden", http.StatusForbidden},
				{"a guest", g.Token, "guest_not_allowed", http.StatusForbidden},
				{"no credential", "", "unauthenticated", http.StatusUnauthorized},
			} {
				t.Run(tc.name, func(t *testing.T) {
					theirs := same(t, tc.token, translateBody(id))
					if theirs.status != tc.status || !strings.Contains(theirs.body, `"`+tc.code+`"`) {
						t.Fatalf("answered %d %s, want %d %s", theirs.status, theirs.body, tc.status, tc.code)
					}
					if bad := same(t, tc.token, `{"message_ids":["hola"]}`); bad.status != theirs.status || bad.body != theirs.body {
						t.Fatalf("a malformed body answers %d %s", bad.status, bad.body)
					}
					// As every other DM route answers.
					list := f.raw(t, "GET", fmt.Sprintf("/v1/dms/%d/messages", conv), tc.token, "")
					if list.status != theirs.status || list.body != theirs.body {
						t.Fatalf("the history route answers %d %s", list.status, list.body)
					}
				})
			}
			if n := f.providerCalls(); n != 0 {
				t.Fatalf("%d provider calls", n)
			}
			if provider {
				f.openBreaker(t)
				if got := same(t, f.p("wes").token, translateBody(id)); got.status != http.StatusNotFound {
					t.Fatalf("another member with the breaker open = %d %s", got.status, got.body)
				}
			}
			if !provider {
				if res := f.call(t, "POST", dmTranslatePath(conv), "ann", translateBody(id)); res.status != http.StatusNotFound || !strings.Contains(res.body, schema.ErrorCodeTranslationUnavailable) {
					t.Fatalf("a party without a provider = %d %s, want translation_unavailable", res.status, res.body)
				}
			}
		})
	}
}

// dmTranslationChange is something that happens to a conversation or a reader
// while a job for ann waits.
type dmTranslationChange struct {
	name  string
	apply func(t *testing.T, f *trFixture, conv, id int64)
	// done is that the job still completes and ann gets it.
	done bool
}

func dmTranslationChanges() []dmTranslationChange {
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	return []dmTranslationChange{
		{"edit", func(t *testing.T, f *trFixture, conv, id int64) {
			_, err := f.srv.store.EditDMMessage(t.Context(), f.p("olga").ID, conv, id, "otra cosa distinta",
				func() time.Time { return f.srv.now().Add(time.Second) })
			must(t, err)
		}, false},
		{"removal", func(t *testing.T, f *trFixture, conv, id int64) {
			_, err := f.srv.store.RemoveDMMessage(t.Context(), f.p("olga").ID, conv, id, time.Now())
			must(t, err)
		}, false},
		{"the reader disabled", func(t *testing.T, f *trFixture, _, _ int64) {
			_, err := f.srv.store.DisablePrincipal(t.Context(), "system", f.p("ann").ID)
			must(t, err)
		}, false},
		{"consent withdrawn", func(t *testing.T, f *trFixture, _, _ int64) {
			must(t, f.srv.store.SetTranslationPreferences(t.Context(), f.p("ann").ID, schema.DefaultTranslationPreferences(), time.Now()))
		}, false},
		{"direct messages off for the reader", func(t *testing.T, f *trFixture, _, _ int64) {
			_, err := f.srv.store.SetDMAllowed(t.Context(), "system", 0, f.p("ann").ID, false, time.Now())
			must(t, err)
		}, false},
		{"direct messages off on the server", func(t *testing.T, f *trFixture, _, _ int64) {
			_, err := f.srv.store.SetDMServerSettings(t.Context(), "system", 0, schema.DMServerSettingsV1{}, time.Now())
			must(t, err)
		}, false},
		{"translation switched off", func(t *testing.T, f *trFixture, _, _ int64) {
			_, _, err := f.srv.store.SetTranslationSwitches(t.Context(), "system", 0, false, false, time.Now())
			must(t, err)
		}, false},
		// The conversation stays readable after each of these (direct-messages
		// design §3.2), so the reader gets what they asked for.
		{"a block by the reader", func(t *testing.T, f *trFixture, _, _ int64) {
			_, _, err := f.srv.store.PutBlock(t.Context(), f.p("ann").ID, f.p("olga").ID, false, time.Now())
			must(t, err)
		}, true},
		{"a block by the author", func(t *testing.T, f *trFixture, _, _ int64) {
			_, _, err := f.srv.store.PutBlock(t.Context(), f.p("olga").ID, f.p("ann").ID, false, time.Now())
			must(t, err)
		}, true},
		{"hidden by the reader", func(t *testing.T, f *trFixture, conv, _ int64) {
			_, err := f.srv.store.SetDMState(t.Context(), f.p("ann").ID, conv, schema.DMStateHidden, time.Now())
			must(t, err)
		}, true},
	}
}

// TestDMTranslationRaces: each change before the job's first call, between
// Detect and Translate, and during the Translate call. What ends the reader's
// right ends the job: no further call, no row and no frame.
func TestDMTranslationRaces(t *testing.T) {
	const text = "mensaje de la carrera amiga"
	for _, tc := range dmTranslationChanges() {
		for _, at := range []string{"queued", "before translate", "during translate"} {
			t.Run(tc.name+", "+at, func(t *testing.T) {
				f := newTrFixture(t, func(c *TranslationConfig) { c.Concurrency = 1 })
				f.consent(t, "ann", schema.TranslationPreferencesV1{})
				conv := f.openDM(t, "ann")
				blocker, id := f.post(t, "olga", "bloqueo del trabajador ahora"), f.sendDM(t, conv, text)
				c := f.personSocket(t, "ann")
				release, entered := f.gate()
				if at == "queued" {
					// A channel job holds the one worker in a call.
					f.translate(t, "ann", trReq{ids: []int64{blocker}})
					expectEntered(t, entered, "detect")
				}
				f.translateDM(t, "ann", conv, id)
				if at != "queued" {
					expectEntered(t, entered, "detect")
				}
				if at == "during translate" {
					release <- struct{}{}
					expectEntered(t, entered, "translate")
				}
				tc.apply(t, f, conv, id)
				f.ungate()
				close(release)
				f.idle(t)

				d, tr := f.callsFor("carrera")
				want := map[string][2]int{"queued": {0, 0}, "before translate": {1, 0}, "during translate": {1, 1}}[at]
				if tc.done {
					want = [2]int{1, 1}
				}
				if d != want[0] || tr != want[1] {
					t.Errorf("%d detect and %d translate calls, want %v", d, tr, want)
				}
				if tc.name == "edit" || tc.name == "removal" {
					var rows int
					if err := f.db(t).QueryRow(`SELECT (SELECT COUNT(*) FROM translation_cache WHERE kind = 'dm')
						+ (SELECT COUNT(*) FROM translation_detections WHERE kind = 'dm')`).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					if rows != 0 {
						t.Errorf("%d rows kept for a message that changed", rows)
					}
				}
				if tc.name == "the reader disabled" {
					return // the socket is closed
				}
				got := slices.DeleteFunc(f.readyFrames(c), func(m schema.MessageTranslationV1) bool { return m.Kind != schema.TranslationMessageDM })
				if tc.done && (len(got) != 1 || got[0].State != schema.TranslationStateTranslated) || !tc.done && len(got) != 0 {
					t.Errorf("frames %+v, want delivered=%t", got, tc.done)
				}
			})
		}
	}
}

// TestDMTranslationDeliveryAsksAgain: the frame queued on the socket is
// checked once more when it is written, for someone outside the pair too.
func TestDMTranslationDeliveryAsksAgain(t *testing.T) {
	changes := append([]dmTranslationChange{{"still allowed", func(*testing.T, *trFixture, int64, int64) {}, true}}, dmTranslationChanges()...)
	for _, tc := range changes {
		if tc.name == "the reader disabled" {
			continue // no socket is left to write to
		}
		for _, who := range []string{"ann", "wes"} {
			t.Run(tc.name+", "+who, func(t *testing.T) {
				f := newTrFixture(t, nil)
				f.consent(t, "ann", schema.TranslationPreferencesV1{})
				f.consent(t, "wes", schema.TranslationPreferencesV1{})
				conv := f.openDM(t, "ann")
				id := f.sendDM(t, conv, "hola amiga, como estas hoy")
				c := f.personSocket(t, who)
				src, _, err := f.srv.store.DMTranslationSources(t.Context(), f.p("ann").ID, conv, []int64{id})
				if err != nil {
					t.Fatal(err)
				}
				place := translationPlace{conversationID: conv}
				item := f.svc(t).item(place, "r1", "en", id, src[id].Revision, schema.TranslationStateUncertain)
				item.SourceLang = "es"
				tc.apply(t, f, conv, id)
				ref := translationRef{translationPlace: place, messageID: id, revision: src[id].Revision, providerID: f.svc(t).info.ID}
				if err := f.srv.person.publishTranslation(f.p(who).ID, schema.TranslationReadyV1{Schema: schema.TranslationReadySchemaV1, Translation: item}, ref); err != nil {
					t.Fatal(err)
				}
				if got, want := len(f.readyFrames(c)) == 1, tc.done && who == "ann"; got != want {
					t.Fatalf("delivered=%t, want %t", got, want)
				}
			})
		}
	}
}

// TestDMTranslationSwitches: with direct messages off the route still answers
// a party, as history does, and translates nothing.
func TestDMTranslationSwitches(t *testing.T) {
	for _, tc := range dmTranslationChanges() {
		if !strings.HasPrefix(tc.name, "direct messages off") && tc.name != "translation switched off" {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := newTrFixture(t, nil)
			f.consent(t, "ann", schema.TranslationPreferencesV1{})
			conv := f.openDM(t, "ann")
			id := f.sendDM(t, conv, "hola amiga, como estas hoy")
			tc.apply(t, f, conv, id)
			if got := f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStateTranslationOff {
				t.Fatalf("answered %s, want translation_off", got.State)
			}
			if n := f.providerCalls(); n != 0 {
				t.Fatalf("%d provider calls", n)
			}
		})
	}
}

// TestDMTranslationHosted is design §5.1's direct-message column at the route
// and at the worker. A hosted provider cannot be configured yet, so the test
// declares the running one hosted.
func TestDMTranslationHosted(t *testing.T) {
	type gate struct{ private, optIn bool }
	hosted := func(t *testing.T, g gate) (*trFixture, int64, int64, func(gate)) {
		t.Helper()
		f := newTrFixture(t, func(c *TranslationConfig) { c.Concurrency = 1 })
		svc := f.svc(t)
		svc.info.Locality, svc.info.Endpoint = schema.TranslationLocalityHosted, "https://translate.example.com/"
		set := func(g gate) {
			t.Helper()
			if _, _, err := f.srv.store.SetTranslationSwitches(t.Context(), "system", 0, true, g.private, time.Now()); err != nil {
				t.Fatal(err)
			}
			p := schema.DefaultTranslationPreferences()
			p.DisclosureAckProviderID = svc.info.ID
			if g.optIn {
				p.HostedOptInProviderID = svc.info.ID
			}
			if err := f.srv.store.SetTranslationPreferences(t.Context(), f.p("ann").ID, p, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		set(g)
		conv := f.openDM(t, "ann")
		return f, conv, f.sendDM(t, conv, "hola amiga, como estas hoy"), set
	}
	for _, g := range []gate{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("route, %+v", g), func(t *testing.T) {
			f, conv, id, set := hosted(t, g)
			got := f.translateDM(t, "ann", conv, id)
			f.idle(t)
			if g.private && g.optIn {
				if got.State != schema.TranslationStatePending || f.providerCalls() != 2 {
					t.Fatalf("answered %s with %d calls, want it translated", got.State, f.providerCalls())
				}
				// A cached translation is behind the same gate.
				set(gate{})
				if got = f.translateDM(t, "ann", conv, id); got.State != schema.TranslationStateRemoteNotAllowed || len(got.Parts) != 0 {
					t.Fatalf("the cached translation answered %+v, want remote_not_allowed", got)
				}
				return
			}
			if got.State != schema.TranslationStateRemoteNotAllowed || f.providerCalls() != 0 {
				t.Fatalf("answered %s with %d calls, want remote_not_allowed and none", got.State, f.providerCalls())
			}
		})
	}
	for _, g := range []gate{{true, false}, {false, true}} {
		t.Run(fmt.Sprintf("withdrawn while the job waits, %+v", g), func(t *testing.T) {
			f, conv, id, set := hosted(t, gate{true, true})
			c := f.personSocket(t, "ann")
			release, entered := f.gate()
			f.translateDM(t, "ann", conv, id)
			expectEntered(t, entered, "detect")
			set(g)
			f.ungate()
			close(release)
			f.idle(t)
			if n := f.fake.Count("translate"); n != 0 {
				t.Fatalf("%d translate calls after it was withdrawn", n)
			}
			if got := f.readyFrames(c); len(got) != 0 {
				t.Fatalf("frames %+v", got)
			}
		})
	}
}

// TestDMTranslationLeavesNoTrace: a translated and a failed direct message
// add no audit row, and no log line has the text, the translation, the
// other party's name or the conversation.
func TestDMTranslationLeavesNoTrace(t *testing.T) {
	f := newTrFixture(t, nil)
	f.consent(t, "ann", schema.TranslationPreferencesV1{})
	conv := f.openDM(t, "ann") // a random number, so nothing else is it
	ok, bad := f.sendDM(t, conv, "hola amiga, como estas hoy"), f.sendDM(t, conv, "nos vemos en la plaza grande")
	audit := func() (n int) {
		if err := f.db(t).QueryRow(`SELECT COUNT(*) FROM audit_events`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := audit()
	var logged syncBuffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	f.translateDM(t, "ann", conv, ok)
	f.idle(t)
	f.fake.Set(func(k *translatetest.Fake) { k.Status = http.StatusInternalServerError })
	f.translateDM(t, "ann", conv, bad)
	f.idle(t)
	f.call(t, "POST", dmTranslatePath(conv), "wes", translateBody(ok))
	f.call(t, "POST", dmTranslatePath(conv), "ann", `{"message_ids":["hola"]}`)

	if after := audit(); after != before {
		t.Errorf("%d audit rows added", after-before)
	}
	slog.Info("the end")
	out := logged.buf.String()
	if !strings.Contains(out, "the end") {
		t.Fatal("the log was not captured")
	}
	for _, secret := range []string{"amiga", "plaza", "olga", fmt.Sprint(conv)} {
		for line := range strings.Lines(out) {
			if strings.Contains(line, secret) {
				t.Errorf("a log line has %q: %s", secret, line)
			}
		}
	}
}
