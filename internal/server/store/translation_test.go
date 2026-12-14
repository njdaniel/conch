package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation's store (issue #2836): the provider reset and its epoch,
// consents, the conditional writes, the edit and removal triggers (beside
// FTS5), the sweep and the admission check.

type translationWorld struct {
	s              *Store
	ch             Channel
	author, reader Principal
	outsider       Principal
	t0             time.Time
}

func newTranslationWorld(t *testing.T) translationWorld {
	t.Helper()
	ctx := context.Background()
	s := openTestStore(t)
	w := translationWorld{s: s, t0: time.UnixMilli(1_800_000_000_000)}
	var err error
	if w.ch, err = s.CreateChannel(ctx, "tr"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []*Principal{&w.author, &w.reader, &w.outsider} {
		name := map[*Principal]string{&w.author: "author", &w.reader: "reader", &w.outsider: "outsider"}[p]
		if *p, err = s.CreatePrincipal(ctx, PrincipalHuman, name); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []Principal{w.author, w.reader} {
		if _, err := s.AddChannelMember(ctx, "system", w.ch.ID, p.ID, 0); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w translationWorld) configure(t *testing.T, provider string) TranslationProviderChange {
	t.Helper()
	ch, err := w.s.ConfigureTranslationProvider(context.Background(), provider, true, false, w.t0)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func (w translationWorld) post(t *testing.T, body string) Message {
	t.Helper()
	m, err := w.s.InsertMessage(context.Background(), w.ch.ID, w.author.ID, body)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (w translationWorld) key(m Message, target, provider string) TranslationKey {
	return TranslationKey{Kind: schema.TranslationMessageChannel, MessageID: m.ID, Revision: messageRevision(m), Target: target, ProviderID: provider}
}

func (w translationWorld) put(t *testing.T, k TranslationKey) bool {
	t.Helper()
	ctx := context.Background()
	if _, err := w.s.PutTranslationDetection(ctx, k, TranslationDetection{Lang: "es", Confidence: 90}, w.t0); err != nil {
		t.Fatal(err)
	}
	ok, err := w.s.PutTranslationOutcome(ctx, k, TranslationOutcome{State: schema.TranslationStateTranslated,
		Parts: []schema.TranslationPartV1{{Kind: schema.TranslationPartText, Text: "hi"}}}, w.t0)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func (w translationWorld) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := w.s.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (w translationWorld) ack(t *testing.T, who Principal, provider string) error {
	t.Helper()
	p := schema.DefaultTranslationPreferences()
	p.DisclosureAckProviderID = provider
	return w.s.SetTranslationPreferences(context.Background(), who.ID, p, w.t0)
}

func TestTranslationProviderEpochAndReset(t *testing.T) {
	w := newTranslationWorld(t)
	ctx := context.Background()
	m := w.post(t, "hola amigos")
	steps := []struct {
		provider    string
		wantChanged bool
		wantEpoch   int64
	}{
		{"tp-a", true, 1},
		{"tp-a", false, 1}, // the same provider again changes nothing
		{"tp-b", true, 2},
		{"tp-a", true, 3}, // A→B→A starts from zero: nothing of A survived B
	}
	for i, st := range steps {
		// Before each step, A's consent and a row of the current provider.
		if i > 0 {
			cur, _, _ := w.s.TranslationStateNow(ctx)
			if err := w.ack(t, w.reader, cur.ProviderID); err != nil {
				t.Fatal(err)
			}
			if !w.put(t, w.key(m, "en", cur.ProviderID)) {
				t.Fatalf("step %d: write under the current provider refused", i)
			}
		}
		got := w.configure(t, st.provider)
		if got.Changed != st.wantChanged || got.State.ProviderEpoch != st.wantEpoch || got.State.ProviderID != st.provider {
			t.Fatalf("step %d (%s) = %+v, want changed=%t epoch=%d", i, st.provider, got, st.wantChanged, st.wantEpoch)
		}
		prefs, err := w.s.TranslationPreferences(ctx, w.reader.ID)
		if err != nil {
			t.Fatal(err)
		}
		cache, dets := w.count(t, "translation_cache"), w.count(t, "translation_detections")
		switch {
		case i == 0:
		case st.wantChanged:
			if prefs.DisclosureAckProviderID != "" || cache != 0 || dets != 0 {
				t.Fatalf("step %d: after a change ack=%q cache=%d detections=%d, want all gone", i, prefs.DisclosureAckProviderID, cache, dets)
			}
		default:
			if prefs.DisclosureAckProviderID != st.provider || cache != 1 || dets != 1 {
				t.Fatalf("step %d: the same provider deleted something: ack=%q cache=%d", i, prefs.DisclosureAckProviderID, cache)
			}
		}
	}
	events, err := w.s.ListAuditEvents(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Action == AuditTranslationProviderChanged {
			n++
		}
	}
	if n != 3 {
		t.Fatalf("%d provider-change audit rows, want 3", n)
	}
}

func TestTranslationConsentMustNameCurrentProvider(t *testing.T) {
	w := newTranslationWorld(t)
	if err := w.ack(t, w.reader, "tp-a"); !errors.Is(err, ErrTranslationConsentStale) {
		t.Fatalf("ack with no provider = %v, want stale", err)
	}
	w.configure(t, "tp-a")
	for _, tc := range []struct {
		provider string
		want     error
	}{{"tp-a", nil}, {"tp-b", ErrTranslationConsentStale}, {"", nil}} {
		if err := w.ack(t, w.reader, tc.provider); !errors.Is(err, tc.want) {
			t.Errorf("ack %q = %v, want %v", tc.provider, err, tc.want)
		}
	}
}

// TestTranslationRowsFollowTheMessage: a key per revision; an edit or a
// removal deletes its rows in the same transaction, with FTS5 intact; a late
// write after either, or after a provider change, writes nothing.
func TestTranslationRowsFollowTheMessage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, w translationWorld, m Message)
	}{
		{"edit", func(t *testing.T, w translationWorld, m Message) {
			clock := func() time.Time { return time.Now().Add(time.Second) }
			if _, err := w.s.EditOwnMessage(ctx, w.ch.ID, Reader{PrincipalID: w.author.ID, Scoped: true}, m.ID, "hola de nuevo", clock); err != nil {
				t.Fatal(err)
			}
		}},
		{"removal", func(t *testing.T, w translationWorld, m Message) {
			if _, err := w.s.RemoveOwnMessage(ctx, w.ch.ID, Reader{PrincipalID: w.author.ID, Scoped: true}, m.ID, "author", time.Now()); err != nil {
				t.Fatal(err)
			}
		}},
		{"provider change", func(t *testing.T, w translationWorld, _ Message) { w.configure(t, "tp-b") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTranslationWorld(t)
			w.configure(t, "tp-a")
			m, other := w.post(t, "hola amigos"), w.post(t, "buenos dias")
			k := w.key(m, "en", "tp-a")
			if !w.put(t, k) || !w.put(t, w.key(m, "de", "tp-a")) || !w.put(t, w.key(other, "en", "tp-a")) {
				t.Fatal("writes at the current revision refused")
			}
			tc.change(t, w, m)
			var mine int
			if err := w.s.db.QueryRow(`SELECT COUNT(*) FROM translation_cache WHERE message_id = ?`, m.ID).Scan(&mine); err != nil {
				t.Fatal(err)
			}
			if mine != 0 {
				t.Fatalf("%d cache rows of the changed message survive", mine)
			}
			if tc.name != "provider change" && w.count(t, "translation_cache") != 1 {
				t.Fatalf("another message's row was deleted")
			}
			// The late answer, at the old revision.
			if w.put(t, k) {
				t.Fatal("a late write landed")
			}
			if _, err := w.s.db.Exec(`INSERT INTO messages_fts (messages_fts) VALUES ('integrity-check')`); err != nil {
				t.Fatalf("FTS5 integrity: %v", err)
			}
		})
	}
}

func TestTranslationOutcomeRecoveryWindow(t *testing.T) {
	w := newTranslationWorld(t)
	ctx := context.Background()
	w.configure(t, "tp-a")
	m := w.post(t, "hola amigos")
	k := w.key(m, "en", "tp-a")
	window := schema.TranslationRecoveryWindowSeconds * time.Second
	if ok, err := w.s.PutTranslationOutcome(ctx, k, TranslationOutcome{State: schema.TranslationStateFailed,
		Reason: schema.TranslationReasonProviderTimeout, ExpiresAt: w.t0.Add(window)}, w.t0); err != nil || !ok {
		t.Fatalf("record a failure: %v %v", ok, err)
	}
	for _, tc := range []struct {
		at   time.Duration
		want bool
	}{{23*time.Hour + 59*time.Minute, true}, {window, false}, {24*time.Hour + time.Minute, false}} {
		_, ok, err := w.s.TranslationOutcomeFor(ctx, k, w.t0.Add(tc.at))
		if err != nil || ok != tc.want {
			t.Errorf("at %v found=%v (%v), want %v", tc.at, ok, err, tc.want)
		}
	}
}

func TestSweepTranslations(t *testing.T) {
	ctx := context.Background()
	ttl := 30 * 24 * time.Hour
	for _, tc := range []struct {
		name                string
		age                 time.Duration
		maxBytes            int64
		wantCache, wantDets int
		expired             bool
	}{
		{"young rows stay", time.Hour, 0, 3, 3, false},
		{"rows unused for the TTL go", ttl + time.Hour, 0, 0, 0, false},
		{"an expired failure goes", time.Hour, 0, 3, 3, true},
		{"the size cap evicts everything above it", time.Hour, 1, 0, 0, false},
		{"a cap above the size evicts nothing", time.Hour, 1 << 30, 3, 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTranslationWorld(t)
			w.configure(t, "tp-a")
			for _, body := range []string{"uno", "dos", "tres"} {
				w.put(t, w.key(w.post(t, body), "en", "tp-a"))
			}
			if tc.expired {
				m := w.post(t, "cuatro")
				if _, err := w.s.PutTranslationOutcome(ctx, w.key(m, "en", "tp-a"), TranslationOutcome{State: schema.TranslationStateFailed,
					Reason: schema.TranslationReasonProviderError, ExpiresAt: w.t0.Add(time.Minute)}, w.t0); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := w.s.SweepTranslations(ctx, w.t0.Add(tc.age), ttl, tc.maxBytes); err != nil {
				t.Fatal(err)
			}
			if c, d := w.count(t, "translation_cache"), w.count(t, "translation_detections"); c != tc.wantCache || d != tc.wantDets {
				t.Fatalf("cache=%d detections=%d, want %d %d", c, d, tc.wantCache, tc.wantDets)
			}
		})
	}
}

func TestAdmitTranslation(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T, w translationWorld, m Message)
		waiter    func(w translationWorld) Principal
		wantLive  bool
		wantAllow bool
	}{
		{"member with consent", nil, func(w translationWorld) Principal { return w.reader }, true, true},
		{"no consent", func(t *testing.T, w translationWorld, _ Message) {
			if err := w.s.SetTranslationPreferences(ctx, w.reader.ID, schema.DefaultTranslationPreferences(), w.t0); err != nil {
				t.Fatal(err)
			}
		}, func(w translationWorld) Principal { return w.reader }, true, false},
		{"not a member", nil, func(w translationWorld) Principal { return w.outsider }, true, false},
		{"membership lost", func(t *testing.T, w translationWorld, _ Message) {
			if _, err := w.s.RemoveChannelMember(ctx, "system", w.ch.ID, w.reader.ID); err != nil {
				t.Fatal(err)
			}
		}, func(w translationWorld) Principal { return w.reader }, true, false},
		{"switch off", func(t *testing.T, w translationWorld, _ Message) {
			if _, _, err := w.s.SetTranslationSwitches(ctx, "system", 0, false, false, w.t0); err != nil {
				t.Fatal(err)
			}
		}, func(w translationWorld) Principal { return w.reader }, false, false},
		{"edited", func(t *testing.T, w translationWorld, m Message) {
			if _, err := w.s.EditOwnMessage(ctx, w.ch.ID, Reader{PrincipalID: w.author.ID, Scoped: true}, m.ID, "otra",
				func() time.Time { return time.Now().Add(time.Second) }); err != nil {
				t.Fatal(err)
			}
		}, func(w translationWorld) Principal { return w.reader }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newTranslationWorld(t)
			w.configure(t, "tp-a")
			for _, p := range []Principal{w.reader, w.outsider} {
				if err := w.ack(t, p, "tp-a"); err != nil {
					t.Fatal(err)
				}
			}
			m := w.post(t, "hola amigos")
			if tc.setup != nil {
				tc.setup(t, w, m)
			}
			got, err := w.s.AdmitTranslation(ctx, TranslationAdmission{ChannelID: w.ch.ID, MessageID: m.ID, Revision: messageRevision(m),
				ProviderID: "tp-a", Waiters: []int64{tc.waiter(w).ID}})
			if err != nil {
				t.Fatal(err)
			}
			if got.Live != tc.wantLive || got.Allowed[0] != tc.wantAllow {
				t.Fatalf("admitted %+v, want live=%t allowed=%t", got, tc.wantLive, tc.wantAllow)
			}
			if tc.wantAllow && got.Body != "hola amigos" {
				t.Fatalf("body %q", got.Body)
			}
		})
	}
}

// TestSweepTranslationsShortTransactions: the sweep never holds the write
// lock for more than one batch, measures the cache once, and still evicts
// least recently used rows down to the cap.
func TestSweepTranslationsShortTransactions(t *testing.T) {
	ctx := context.Background()
	w := newTranslationWorld(t)
	w.configure(t, "tp-a")
	defer func(b int) { translationSweepBatch = b }(translationSweepBatch)
	translationSweepBatch = 5
	var batches []int64
	translationSweepTx = func(n int64) { batches = append(batches, n) }
	defer func() { translationSweepTx = nil }()
	var keep TranslationKey
	for i := range 20 {
		m := w.post(t, "hola numero")
		k := w.key(m, "en", "tp-a")
		w.put(t, k)
		// Each pair is touched later than the one before: the last is the
		// most recently used.
		for _, table := range []string{"translation_cache", "translation_detections"} {
			if _, err := w.s.db.Exec(`UPDATE `+table+` SET last_read_at = ? WHERE message_id = ?`, w.t0.UnixMilli()+int64(i), m.ID); err != nil { //nolint:gosec // table is one of two constants
				t.Fatal(err)
			}
		}
		keep = k
	}
	size, err := w.s.TranslationBytes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	perPair := size / 20
	limit := 3 * perPair // room for three pairs; a batch may overshoot by up to one batch
	got, err := w.s.SweepTranslations(ctx, w.t0, 0, limit)
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) < 2 {
		t.Fatalf("%d transactions, want several", len(batches))
	}
	for _, n := range batches {
		if n > 5 {
			t.Fatalf("a transaction deleted %d rows, more than one batch (%v)", n, batches)
		}
	}
	if left, _ := w.s.TranslationBytes(ctx); left > limit {
		t.Fatalf("%d bytes left, cap %d (swept %+v)", left, limit, got)
	}
	if _, ok, err := w.s.TranslationOutcomeFor(ctx, keep, w.t0); err != nil || !ok {
		t.Fatalf("the most recently used row was evicted: %v %v", ok, err)
	}
}

// TestProviderChangeResetsHostedPrivate: hosted_private belongs to one
// provider and never carries over to the next.
func TestProviderChangeResetsHostedPrivate(t *testing.T) {
	w := newTranslationWorld(t)
	ctx := context.Background()
	if _, err := w.s.ConfigureTranslationProvider(ctx, "tp-a", true, true, w.t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := w.s.SetTranslationSwitches(ctx, "system", 0, false, true, w.t0); err != nil {
		t.Fatal(err)
	}
	got, err := w.s.ConfigureTranslationProvider(ctx, "tp-b", true, false, w.t0)
	if err != nil {
		t.Fatal(err)
	}
	if got.State.HostedPrivate || got.State.Enabled {
		t.Fatalf("after the change %+v: want hosted_private reset and the off switch kept", got.State)
	}
	stored, ok, err := w.s.TranslationStateNow(ctx)
	if err != nil || !ok {
		t.Fatalf("read back: ok=%v err=%v", ok, err)
	}
	if stored.HostedPrivate || stored.Enabled {
		t.Fatalf("stored after the change %+v: want hosted_private reset and the off switch kept", stored)
	}
}
