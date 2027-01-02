package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Translation of direct messages, the store's half (issue #2838): who may
// have a message translated, that a cache row belongs to one conversation's
// message, and the locality rule.

type dmTranslationWorld struct {
	translationWorld
	conv, other DMConversation // author-reader, author-outsider
}

func newDMTranslationWorld(t *testing.T) dmTranslationWorld {
	t.Helper()
	w := dmTranslationWorld{translationWorld: newTranslationWorld(t)}
	// The three share the channel, which is what lets one message another.
	if _, err := w.s.AddChannelMember(t.Context(), "system", w.ch.ID, w.outsider.ID, 0); err != nil {
		t.Fatal(err)
	}
	var err error
	if w.conv, err = w.s.OpenDM(t.Context(), w.author.ID, w.reader.ID, w.t0); err != nil {
		t.Fatal(err)
	}
	if w.other, err = w.s.OpenDM(t.Context(), w.author.ID, w.outsider.ID, w.t0); err != nil {
		t.Fatal(err)
	}
	w.configure(t, "tp-a")
	for _, p := range []Principal{w.author, w.reader, w.outsider} {
		if err := w.ack(t, p, "tp-a"); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

// send posts body from author and reads it back as the source of the other
// person: an author has none of their own message.
func (w dmTranslationWorld) send(t *testing.T, conv DMConversation, body string) TranslationSource {
	t.Helper()
	m, _, err := w.s.InsertDMMessage(t.Context(), DMPost{ConversationID: conv.ID, AuthorID: w.author.ID, Body: body, ClientNonce: body}, w.t0)
	if err != nil {
		t.Fatal(err)
	}
	return w.source(t, conv, m.ID)
}

func (w dmTranslationWorld) source(t *testing.T, conv DMConversation, id int64) TranslationSource {
	t.Helper()
	got, on, err := w.s.DMTranslationSources(t.Context(), conv.PeerID, conv.ID, []int64{id})
	if err != nil || !on || got[id].ID != id {
		t.Fatalf("source of %d = %+v, on=%t, %v", id, got, on, err)
	}
	return got[id]
}

func dmTranslationKey(src TranslationSource) TranslationKey {
	return TranslationKey{Kind: schema.TranslationMessageDM, MessageID: src.CacheID, Revision: src.Revision, Target: "en", ProviderID: "tp-a"}
}

func (w dmTranslationWorld) edit(t *testing.T, conv DMConversation, id int64) {
	t.Helper()
	if _, err := w.s.EditDMMessage(t.Context(), w.author.ID, conv.ID, id, "otra cosa", func() time.Time { return w.t0.Add(time.Second) }); err != nil {
		t.Fatal(err)
	}
}

func (w dmTranslationWorld) remove(t *testing.T, conv DMConversation, id int64) {
	t.Helper()
	if _, err := w.s.RemoveDMMessage(t.Context(), w.author.ID, conv.ID, id, w.t0.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
}

// TestDMTranslationCacheIsPerConversation: message numbers repeat across
// conversations; the cached translation of one never answers for the other.
// An edit or a removal deletes that message's rows and no other's.
func TestDMTranslationCacheIsPerConversation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(w dmTranslationWorld, t *testing.T, conv DMConversation, id int64)
	}{
		{"edit", dmTranslationWorld.edit},
		{"removal", dmTranslationWorld.remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDMTranslationWorld(t)
			ctx := t.Context()
			a, b := w.send(t, w.conv, "hola uno"), w.send(t, w.other, "hola dos")
			if a.ID != b.ID {
				t.Fatalf("the first messages are %d and %d, want one number", a.ID, b.ID)
			}
			// A channel message with the direct message's row id, too.
			ch := w.post(t, "hola canal")
			if ch.ID != a.CacheID {
				t.Fatalf("the channel message is %d, want %d", ch.ID, a.CacheID)
			}
			if !w.put(t, dmTranslationKey(a)) {
				t.Fatal("the write for a current direct message was refused")
			}
			if _, ok, err := w.s.TranslationOutcomeFor(ctx, dmTranslationKey(b), w.t0); err != nil || ok {
				t.Fatalf("the other conversation's message has a row: %t %v", ok, err)
			}
			if !w.put(t, dmTranslationKey(b)) || !w.put(t, w.key(ch, "en", "tp-a")) {
				t.Fatal("a write was refused")
			}
			tc.change(w, t, w.conv, a.ID)
			for _, k := range []struct {
				name string
				key  TranslationKey
				want bool
			}{{"changed", dmTranslationKey(a), false}, {"other conversation", dmTranslationKey(b), true}, {"channel", w.key(ch, "en", "tp-a"), true}} {
				_, ok, err := w.s.TranslationOutcomeFor(ctx, k.key, w.t0)
				if err != nil || ok != k.want {
					t.Errorf("%s: translation stored = %t (%v), want %t", k.name, ok, err, k.want)
				}
				_, ok, err = w.s.TranslationDetectionFor(ctx, k.key, w.t0)
				if err != nil || ok != k.want {
					t.Errorf("%s: detection stored = %t (%v), want %t", k.name, ok, err, k.want)
				}
			}
			// The late answer for the old text writes nothing.
			if w.put(t, dmTranslationKey(a)) {
				t.Error("a translation of the old text was written")
			}
			if n := w.count(t, "translation_detections"); n != 2 {
				t.Errorf("%d detections, want the two others", n)
			}
		})
	}
}

// TestDMTranslationSources: the pair and nobody else; a removed message, and
// the viewer's own, is there without its text; an id of the other conversation
// is not.
func TestDMTranslationSources(t *testing.T) {
	w := newDMTranslationWorld(t)
	ctx := t.Context()
	kept, gone := w.send(t, w.conv, "hola uno"), w.send(t, w.conv, "hola borrado")
	w.remove(t, w.conv, gone.ID)
	for _, p := range []Principal{w.author, w.reader} {
		got, on, err := w.s.DMTranslationSources(ctx, p.ID, w.conv.ID, []int64{kept.ID, gone.ID, 99})
		if err != nil || !on || len(got) != 2 || got[kept.ID].Revision != kept.Revision {
			t.Fatalf("%s: %+v on=%t %v", p.Name, got, on, err)
		}
		if g, theirs := got[kept.ID], p.ID != w.author.ID; g.Translatable != theirs || g.Body != map[bool]string{true: "hola uno"}[theirs] {
			t.Fatalf("%s: the author's message came back as %+v", p.Name, g)
		}
		if g := got[gone.ID]; g.Translatable || g.Body != "" {
			t.Fatalf("%s: a removed message came back as %+v", p.Name, g)
		}
	}
	for _, id := range []int64{w.conv.ID, 999} {
		if got, _, err := w.s.DMTranslationSources(ctx, w.outsider.ID, id, []int64{kept.ID}); !errors.Is(err, ErrDMNotFound) || got != nil {
			t.Fatalf("outsider, conversation %d: %+v %v, want ErrDMNotFound", id, got, err)
		}
	}
	if _, err := w.s.SetDMAllowed(ctx, "system", 0, w.reader.ID, false, w.t0); err != nil {
		t.Fatal(err)
	}
	if _, on, err := w.s.DMTranslationSources(ctx, w.reader.ID, w.conv.ID, []int64{kept.ID}); err != nil || on {
		t.Fatalf("direct messages off for the reader: on=%t %v", on, err)
	}
}

func TestAdmitDMTranslation(t *testing.T) {
	reader := func(w dmTranslationWorld) int64 { return w.reader.ID }
	author := func(w dmTranslationWorld) int64 { return w.author.ID }
	outsider := func(w dmTranslationWorld) int64 { return w.outsider.ID }
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, w dmTranslationWorld, id int64)
		waiter    func(w dmTranslationWorld) int64
		wantLive  bool
		wantAllow bool
	}{
		{"the other party", nil, reader, true, true},
		{"the author", nil, author, false, false},
		{"not a party", nil, outsider, true, false},
		{"no consent", func(t *testing.T, w dmTranslationWorld, _ int64) {
			must(t, w.s.SetTranslationPreferences(t.Context(), w.reader.ID, schema.DefaultTranslationPreferences(), w.t0))
		}, reader, true, false},
		{"disabled", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, err := w.s.DisablePrincipal(t.Context(), "system", w.reader.ID)
			must(t, err)
		}, reader, true, false},
		{"direct messages off for the reader", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, err := w.s.SetDMAllowed(t.Context(), "system", 0, w.reader.ID, false, w.t0)
			must(t, err)
		}, reader, true, false},
		{"direct messages off on the server", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, err := w.s.SetDMServerSettings(t.Context(), "system", 0, schema.DMServerSettingsV1{}, w.t0)
			must(t, err)
		}, reader, true, false},
		{"direct messages off for the peer", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, err := w.s.SetDMAllowed(t.Context(), "system", 0, w.author.ID, false, w.t0)
			must(t, err)
		}, reader, true, true},
		{"translation off", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, _, err := w.s.SetTranslationSwitches(t.Context(), "system", 0, false, false, w.t0)
			must(t, err)
		}, reader, false, false},
		{"edited", func(t *testing.T, w dmTranslationWorld, id int64) { w.edit(t, w.conv, id) }, reader, false, false},
		{"removed", func(t *testing.T, w dmTranslationWorld, id int64) { w.remove(t, w.conv, id) }, reader, false, false},
		// Each of these leaves the message readable, so its translation too.
		{"blocked by the reader", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, _, err := w.s.PutBlock(t.Context(), w.reader.ID, w.author.ID, false, w.t0)
			must(t, err)
		}, reader, true, true},
		{"blocked by the author", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, _, err := w.s.PutBlock(t.Context(), w.author.ID, w.reader.ID, false, w.t0)
			must(t, err)
		}, reader, true, true},
		{"hidden by the reader", func(t *testing.T, w dmTranslationWorld, _ int64) {
			_, err := w.s.SetDMState(t.Context(), w.reader.ID, w.conv.ID, schema.DMStateHidden, w.t0)
			must(t, err)
		}, reader, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDMTranslationWorld(t)
			src := w.send(t, w.conv, "hola amigos")
			if tc.setup != nil {
				tc.setup(t, w, src.ID)
			}
			got, err := w.s.AdmitTranslation(t.Context(), TranslationAdmission{ConversationID: w.conv.ID, MessageID: src.ID,
				Revision: src.Revision, ProviderID: "tp-a", Waiters: []int64{tc.waiter(w)}})
			if err != nil {
				t.Fatal(err)
			}
			if got.Live != tc.wantLive || got.Allowed[0] != tc.wantAllow {
				t.Fatalf("admitted %+v, want live=%t allowed=%t", got, tc.wantLive, tc.wantAllow)
			}
			if want := map[bool]string{true: "hola amigos"}[tc.wantAllow]; got.Body != want {
				t.Fatalf("body %q, want %q", got.Body, want)
			}
		})
	}
}

// TestDMTranslationLocality is the direct-message column of design §5.1: a
// hosted provider needs the operator's switch and the reader's own opt-in for
// this very provider, at the admission check too.
func TestDMTranslationLocality(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		hosted, hostedPrivate bool
		optIn                 string
		want                  bool
	}{
		{"self-hosted", false, false, "", true},
		{"hosted, neither", true, false, "", false},
		{"hosted, the switch only", true, true, "", false},
		{"hosted, the opt-in only", true, false, "tp-a", false},
		{"hosted, both", true, true, "tp-a", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newDMTranslationWorld(t)
			ctx := context.Background()
			src := w.send(t, w.conv, "hola amigos")
			if _, _, err := w.s.SetTranslationSwitches(ctx, "system", 0, true, tc.hostedPrivate, w.t0); err != nil {
				t.Fatal(err)
			}
			prefs := schema.DefaultTranslationPreferences()
			prefs.DisclosureAckProviderID, prefs.HostedOptInProviderID = "tp-a", tc.optIn
			if err := w.s.SetTranslationPreferences(ctx, w.reader.ID, prefs, w.t0); err != nil {
				t.Fatal(err)
			}
			a := TranslationAdmission{ConversationID: w.conv.ID, MessageID: src.ID, Revision: src.Revision, ProviderID: "tp-a", Hosted: tc.hosted, Waiters: []int64{w.reader.ID}}
			got, err := w.s.AdmitTranslation(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			if got.Allowed[0] != tc.want || (got.Body != "") != tc.want {
				t.Fatalf("admitted %+v, want %t", got, tc.want)
			}
			if ok, err := w.s.TranslationDeliverable(ctx, w.reader.ID, a); err != nil || ok != tc.want {
				t.Fatalf("deliverable = %t (%v), want %t", ok, err, tc.want)
			}
		})
	}
}
