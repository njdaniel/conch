package server

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/server/translate"
	"github.com/njdaniel/conch/pkg/schema"
)

// Translation jobs (issue #2836, docs/design/chat-translation.md §4.4, §7).
//
// Concurrency model. Work is keyed by the cache key (kind, message,
// revision, target, provider): at most one job per key exists, in
// translationService.jobs, guarded by mu. The first request for a key that
// misses the cache creates the job and pays (one token of the requester's
// bucket and one of the server's); every later request while it runs joins
// it as a waiter and pays nothing; after it finishes, a request is a cache
// hit. Jobs wait in a bounded queue (translateQueueMax) for a fixed pool of
// workers, one per allowed provider call in flight (Concurrency, default 4),
// and each worker makes one call at a time. A detection is keyed without the
// target and shared: a job that needs one another job is already making
// waits for it instead of calling (detecting, also under mu).
//
// Checks are repeated where time passes: before every provider call the
// worker runs one admission check (admit): each waiter's credential is
// live, and in one read transaction (store.AdmitTranslation) the provider
// is still the job's, the switch is on, the message is still at the job's
// revision and not removed, and for each waiter it is visible, they stand,
// and their acknowledgement names the provider. Waiters that fail are
// dropped with no frame. If none is left, or the job is no longer live, it
// is cancelled before the call and refunded if no call was made yet. The
// text sent is the text read at that moment. The cache write is conditional
// (store.PutTranslationOutcome), so a late answer writes nothing; and before
// each frame is written the per-person socket asks once more
// (translationDeliverable).
//
// A direct message's job (issue #2838) runs the same checks under the DM
// rules: the pair and the reader's standing, that direct messages are on for
// them, and the locality rule. A block, or hiding or archiving the
// conversation, does not end it: each leaves the message readable.
//
// Per-reader eligibility (design §3) is decided per waiter when the job
// finishes, from the shared detection: a reader in auto mode whose own
// threshold or "don't translate" list rules the message out gets uncertain
// or same_language, never another reader's translation. If no waiter is
// eligible once the detection is known, Translate is never called.

// errTranslationStale ends a job whose message, revision or provider changed
// under it: nothing is recorded and no frame is sent.
var errTranslationStale = errors.New("translate: the message or the provider changed")

// translationWaiter is one request waiting on a job.
type translationWaiter struct {
	principalID, credentialID int64
	requestID                 string
	mode                      schema.TranslationMode
	never                     []string
	guest                     bool
}

// translationJob is the work of one cache key.
type translationJob struct {
	key store.TranslationKey
	// place and messageID address the message as its readers do; key holds
	// its cache id, which for a direct message is another number.
	place     translationPlace
	messageID int64
	// waiters is guarded by the service's mu.
	waiters []*translationWaiter
	payer   translationWaiter
	// called is set once a provider call carried this job's text: from then
	// on nothing is refunded.
	called bool
}

// translationCounters are aggregate only (design §4.4): no principal ids.
type translationCounters struct {
	charges, cacheHits, translations, providerCalls, providerFailures atomic.Int64
}

// translationBreaker is the circuit breaker (design §7): five consecutive
// failures open it for 60 s, during which nothing is sent.
type translationBreaker struct {
	failures  int
	openUntil time.Time
}

func (b *translationBreaker) openFor(now time.Time) (bool, time.Duration) {
	if now.Before(b.openUntil) {
		return true, b.openUntil.Sub(now)
	}
	return false, 0
}

func (b *translationBreaker) record(ok bool, now time.Time) {
	if ok {
		b.failures = 0
		return
	}
	b.failures++
	if b.failures >= translateBreakerFailures {
		b.openUntil, b.failures = now.Add(translateBreakerOpen), 0
	}
}

// translationLimits are the buckets of design §7, in memory like every
// conchd limit: the request count per principal, the translation buckets per
// person (or guest), and the server's.
type translationLimits struct {
	mu                        sync.Mutex
	request, person, guest    inviteLimit
	server                    inviteLimit
	requests, persons, guests bucketSet
	serverBucket              tokenBucket
}

func newTranslationLimits(serverRate int) *translationLimits {
	return &translationLimits{
		request: inviteLimit{"translate_requests_per_principal", translateRequestBurst, translateRequestBurst * time.Second},
		person:  inviteLimit{"translations_per_person", translatePersonBurst, translatePersonBurst * time.Second},
		guest:   inviteLimit{"translations_per_guest", translateGuestBurst, translateGuestRefillWindow},
		server: inviteLimit{"translations_server_wide", translateServerBurst,
			time.Duration(float64(translateServerBurst) / float64(max(serverRate, 1)) * float64(time.Second))},
	}
}

func principalKey(id int64) string { return strconv.FormatInt(id, 10) }

// takeRequest spends one request of principalID (§4.4 step 3).
func (l *translationLimits) takeRequest(principalID int64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests.bucket(l.request, principalKey(principalID), inviteOverflowKey, now).take(l.request, now)
}

// take spends one translation of the person (or guest) and one of the
// server, both or neither (§4.4 step 9).
func (l *translationLimits) take(principalID int64, guest bool, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	limit, set := l.person, &l.persons
	if guest {
		limit, set = l.guest, &l.guests
	}
	b := set.bucket(limit, principalKey(principalID), inviteOverflowKey, now)
	if ok, retry := b.take(limit, now); !ok {
		return false, retry
	}
	if ok, retry := l.serverBucket.take(l.server, now); !ok {
		b.refund(limit, now)
		return false, retry
	}
	return true, 0
}

// refund gives back what take spent: a job cancelled or failed before any
// provider call.
func (l *translationLimits) refund(principalID int64, guest bool, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	limit, set := l.person, &l.persons
	if guest {
		limit, set = l.guest, &l.guests
	}
	set.bucket(limit, principalKey(principalID), inviteOverflowKey, now).refund(limit, now)
	l.serverBucket.refund(l.server, now)
}

// enqueueResult is what a request for a key that missed the cache gets.
type enqueueResult struct {
	state  schema.TranslationState
	reason schema.TranslationReason
	retry  time.Duration
}

// enqueue joins the running job for key, or starts a charged one. With the
// breaker open nothing is started: failed, provider_unavailable.
func (t *translationService) enqueue(key store.TranslationKey, place translationPlace, messageID int64, w translationWaiter, now time.Time) enqueueResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	if j := t.jobs[key]; j != nil {
		j.waiters = append(j.waiters, &w)
		return enqueueResult{state: schema.TranslationStatePending}
	}
	if open, wait := t.breaker.openFor(now); open {
		return enqueueResult{state: schema.TranslationStateFailed, reason: schema.TranslationReasonProviderUnavailable, retry: wait}
	}
	if ok, retry := t.limits.take(w.principalID, w.guest, now); !ok {
		return enqueueResult{state: schema.TranslationStateRateLimited, retry: retry}
	}
	j := &translationJob{key: key, place: place, messageID: messageID, waiters: []*translationWaiter{&w}, payer: w}
	select {
	case t.queue <- j:
		t.jobs[key] = j
		t.counters.charges.Add(1)
		return enqueueResult{state: schema.TranslationStatePending}
	default:
		t.limits.refund(w.principalID, w.guest, now)
		return enqueueResult{state: schema.TranslationStateFailed, reason: schema.TranslationReasonQueueFull, retry: translateTransientRetry}
	}
}

func (t *translationService) work() {
	defer t.wg.Done()
	for {
		select {
		case <-t.ctx.Done():
			return
		case j := <-t.queue:
			t.process(j)
		}
	}
}

// process runs one job to its end: a recorded outcome delivered to its
// waiters, or a cancellation with nothing sent.
func (t *translationService) process(j *translationJob) {
	ctx := t.ctx
	det, detected, err := t.s.store.TranslationDetectionFor(ctx, j.key, t.now())
	if err != nil {
		t.storeFailed(j, err)
		return
	}
	body, ok := t.admit(j, "detect")
	if !ok {
		t.cancel(j)
		return
	}
	if len(body) > t.maxBodyBytes() {
		// The route checked the size; this is the same text at the same
		// revision, so it can only be a changed limit. Never parsed.
		t.notTranslatable(j)
		return
	}
	parsed := translate.Parse(body, t.cfg.MaxChars)
	if parsed.NoText() {
		t.cancel(j) // the text changed under the key: no longer the job's
		return
	}
	if !detected {
		var called bool
		det, called, err = t.detect(j, parsed)
		if called {
			t.markCalled(j)
		}
		switch {
		case errors.Is(err, errTranslationStale):
			t.cancel(j)
			return
		case err != nil:
			t.transient(j, translate.ReasonOf(err), det, false, 0)
			return
		}
	}
	letters := parsed.Letters()
	if !t.anyEligible(j, det, letters) {
		t.finish(j, det, true, letters, nil)
		return
	}
	if langs, ok := t.languages(ctx); ok && !pairListed(langs, det.Lang, j.key.Target) {
		o := store.TranslationOutcome{State: schema.TranslationStateUnsupportedLanguage}
		t.record(j, o, det, letters)
		return
	}
	units := parsed.Units()
	batches := translationBatches(units, t.cfg.MaxBatch, t.cfg.MaxChars)
	if len(batches) > translateMaxBatchesPerJob {
		// A backstop behind the body cap: provider work per charge is
		// bounded whatever the segmenter makes of the text.
		t.notTranslatable(j)
		return
	}
	outputs := make([]string, 0, len(units))
	for _, batch := range batches {
		// Admitted immediately before every Translate call: time passed
		// since the last check (a detection, the language list, a batch).
		again, ok := t.admit(j, "translate")
		if !ok || again != body {
			t.cancel(j)
			return
		}
		var out []string
		called, err := t.call("translate", func(cctx context.Context) error {
			var err error
			out, err = t.provider.Translate(cctx, batch, det.Lang, j.key.Target)
			return err
		})
		if called {
			t.markCalled(j)
		}
		if err == nil {
			// Bounded before it is recorded or fanned out to waiters.
			err = translate.CheckOutput(batch, out)
		}
		if err != nil {
			t.transient(j, translate.ReasonOf(err), det, true, letters)
			return
		}
		outputs = append(outputs, out...)
	}
	parts, err := parsed.Assemble(outputs)
	o := store.TranslationOutcome{State: schema.TranslationStateTranslated, Parts: parts}
	if err != nil {
		// Deterministic: kept until invalidated or swept, never shown broken.
		o = store.TranslationOutcome{State: schema.TranslationStateFailed, Reason: schema.TranslationReasonMarkupLost}
	} else {
		t.counters.translations.Add(1)
	}
	t.record(j, o, det, letters)
}

// translationBatches splits units into provider requests of at most
// maxBatch items and maxChars characters (a unit is already below it).
func translationBatches(units []string, maxBatch, maxChars int) [][]string {
	var out [][]string
	var cur []string
	chars := 0
	for _, u := range units {
		n := len([]rune(u))
		if len(cur) > 0 && ((maxBatch > 0 && len(cur) >= maxBatch) || (maxChars > 0 && chars+n > maxChars)) {
			out = append(out, cur)
			cur, chars = nil, 0
		}
		cur = append(cur, u)
		chars += n
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func (t *translationService) markCalled(j *translationJob) {
	t.mu.Lock()
	j.called = true
	t.mu.Unlock()
}

// admit is the admission check before a provider call: it drops every waiter
// who may no longer have this translation, and reports the text to send, or
// false when the job is to be cancelled.
func (t *translationService) admit(j *translationJob, call string) (string, bool) {
	ctx := t.ctx
	t.mu.Lock()
	waiters := slices.Clone(j.waiters)
	t.mu.Unlock()
	ids := make([]int64, len(waiters))
	live := make([]bool, len(waiters))
	for i, w := range waiters {
		ids[i] = w.principalID
		ok, err := t.s.store.CredentialLive(ctx, w.credentialID)
		if err != nil {
			logStoreErr(ctx, "translate: credential check failed", err)
		}
		live[i] = err == nil && ok
	}
	check := j.ref().admission(t.hosted())
	check.Waiters = ids
	adm, err := t.s.store.AdmitTranslation(ctx, check)
	if err != nil {
		logStoreErr(ctx, "translate: admission check failed", err)
		return "", false
	}
	if !adm.Live {
		return "", false
	}
	drop := map[*translationWaiter]bool{}
	for i, w := range waiters {
		if !live[i] || !adm.Allowed[i] {
			drop[w] = true
		}
	}
	t.mu.Lock()
	j.waiters = slices.DeleteFunc(j.waiters, func(w *translationWaiter) bool { return drop[w] })
	left := len(j.waiters)
	t.mu.Unlock()
	if left == 0 || adm.Body == "" {
		return "", false
	}
	if t.afterAdmit != nil {
		t.afterAdmit(call)
	}
	return adm.Body, true
}

// call makes one provider call through the breaker and the timeout. called
// reports whether the provider was reached (an open breaker sends nothing).
func (t *translationService) call(name string, fn func(context.Context) error) (called bool, err error) {
	t.mu.Lock()
	open, _ := t.breaker.openFor(t.now())
	t.mu.Unlock()
	if open {
		return false, &translate.Error{Reason: schema.TranslationReasonProviderUnavailable, Err: errors.New("the circuit breaker is open")}
	}
	if t.beforeCall != nil {
		t.beforeCall(name)
	}
	ctx, cancel := context.WithTimeout(t.ctx, t.cfg.Timeout)
	defer cancel()
	t.counters.providerCalls.Add(1)
	err = fn(ctx)
	if t.ctx.Err() != nil {
		return true, err // shutting down: not the provider's failure
	}
	t.mu.Lock()
	t.breaker.record(err == nil, t.now())
	t.mu.Unlock()
	if err != nil {
		t.counters.providerFailures.Add(1)
		slog.Warn("translate: provider call failed", "call", name, "reason", translate.ReasonOf(err), "error", err)
	}
	return true, err
}

// detectCall is one detection in flight, shared by every job of its message
// revision.
type detectCall struct {
	done chan struct{}
	det  store.TranslationDetection
	err  error
}

// detect runs or joins the detection of j's message revision and records it
// conditionally. called reports whether this job's text was sent.
func (t *translationService) detect(j *translationJob, parsed translate.Parsed) (store.TranslationDetection, bool, error) {
	dk := j.key
	dk.Target = ""
	t.mu.Lock()
	if c := t.detecting[dk]; c != nil {
		t.mu.Unlock()
		select {
		case <-c.done:
			return c.det, false, c.err
		case <-t.ctx.Done():
			return store.TranslationDetection{}, false, errTranslationStale
		}
	}
	c := &detectCall{done: make(chan struct{})}
	t.detecting[dk] = c
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		delete(t.detecting, dk)
		t.mu.Unlock()
		close(c.done)
	}()
	var d translate.Detection
	called, err := t.call("detect", func(ctx context.Context) error {
		var err error
		d, err = t.provider.Detect(ctx, parsed.Prose(t.cfg.MaxChars))
		return err
	})
	if err == nil && !schema.ValidLanguageTag(d.Lang) {
		err = &translate.Error{Reason: schema.TranslationReasonProviderError, Err: errors.New("detect answered no language tag")}
	}
	if err != nil {
		c.err = err
		return store.TranslationDetection{}, called, err
	}
	c.det = store.TranslationDetection{Lang: d.Lang, Confidence: d.Confidence}
	written, werr := t.s.store.PutTranslationDetection(t.ctx, j.key, c.det, t.now())
	switch {
	case werr != nil:
		c.err = &translate.Error{Reason: schema.TranslationReasonProviderError, Err: werr}
	case !written:
		c.err = errTranslationStale
	}
	return c.det, called, c.err
}

// anyEligible reports whether a waiter may have the message translated.
func (t *translationService) anyEligible(j *translationJob, det store.TranslationDetection, letters int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, w := range j.waiters {
		if eligibility(w.mode, w.never, det, letters, j.key.Target) == "" {
			return true
		}
	}
	return false
}

// transient records a transient failure for the 24 h recovery window and
// delivers it.
func (t *translationService) transient(j *translationJob, reason schema.TranslationReason, det store.TranslationDetection, detected bool, letters int) {
	now := t.now()
	o := store.TranslationOutcome{State: schema.TranslationStateFailed, Reason: reason, ExpiresAt: now.Add(translateRecoveryWindow), CreatedAt: now}
	t.mu.Lock()
	called := j.called
	t.mu.Unlock()
	if !called {
		t.limits.refund(j.payer.principalID, j.payer.guest, now)
	}
	if written, err := t.s.store.PutTranslationOutcome(t.ctx, j.key, o, now); err != nil || !written {
		t.cancelNoRefund(j)
		return
	}
	t.finish(j, det, detected, letters, &o)
}

// record writes a terminal outcome conditionally and delivers it; a late
// answer (the message or provider changed) writes nothing and sends nothing.
func (t *translationService) record(j *translationJob, o store.TranslationOutcome, det store.TranslationDetection, letters int) {
	now := t.now()
	o.CreatedAt = now
	written, err := t.s.store.PutTranslationOutcome(t.ctx, j.key, o, now)
	if err != nil {
		logStoreErr(t.ctx, "translate: record failed", err)
	}
	if err != nil || !written {
		t.cancelNoRefund(j)
		return
	}
	t.finish(j, det, true, letters, &o)
}

// notTranslatable ends j with not_translatable for every waiter, recording
// nothing; refunded when no call was made.
func (t *translationService) notTranslatable(j *translationJob) {
	t.mu.Lock()
	called := j.called
	if t.jobs[j.key] == j {
		delete(t.jobs, j.key)
	}
	waiters := j.waiters
	j.waiters = nil
	t.mu.Unlock()
	if !called {
		t.limits.refund(j.payer.principalID, j.payer.guest, t.now())
	}
	ref := j.ref()
	for _, w := range waiters {
		item := t.item(j.place, w.requestID, j.key.Target, j.messageID, j.key.Revision, schema.TranslationStateNotTranslatable)
		frame := schema.TranslationReadyV1{Schema: schema.TranslationReadySchemaV1, Translation: item}
		if err := t.s.person.publishTranslation(w.principalID, frame, ref); err != nil {
			slog.Error("translate: built an invalid frame", "error", err)
		}
	}
}

// storeFailed ends a job whose store read failed before any call.
func (t *translationService) storeFailed(j *translationJob, err error) {
	logStoreErr(t.ctx, "translate: job read failed", err)
	t.cancel(j)
}

// cancel ends j with no frame, refunded when no call was made.
func (t *translationService) cancel(j *translationJob) {
	t.mu.Lock()
	called := j.called
	t.mu.Unlock()
	if !called {
		t.limits.refund(j.payer.principalID, j.payer.guest, t.now())
	}
	t.cancelNoRefund(j)
}

func (t *translationService) cancelNoRefund(j *translationJob) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.jobs[j.key] == j {
		delete(t.jobs, j.key)
	}
	j.waiters = nil
}

// finish delivers to each waiter what is theirs: their own eligibility
// first, then the outcome. A waiter's frame is checked again by the socket
// before it is written.
func (t *translationService) finish(j *translationJob, det store.TranslationDetection, detected bool, letters int, o *store.TranslationOutcome) {
	t.mu.Lock()
	if t.jobs[j.key] == j {
		delete(t.jobs, j.key)
	}
	waiters := j.waiters
	j.waiters = nil
	t.mu.Unlock()
	now := t.now()
	ref := j.ref()
	for _, w := range waiters {
		item := t.item(j.place, w.requestID, j.key.Target, j.messageID, j.key.Revision, "")
		state := schema.TranslationState("")
		if detected && det.Lang != "" {
			state = eligibility(w.mode, w.never, det, letters, j.key.Target)
		}
		switch {
		case state != "":
			item.State = state
			item = withDetection(item, det)
		case o != nil:
			item = outcomeItem(item, *o, det, detected && det.Lang != "", now)
		default:
			continue
		}
		frame := schema.TranslationReadyV1{Schema: schema.TranslationReadySchemaV1, Translation: item}
		if err := t.s.person.publishTranslation(w.principalID, frame, ref); err != nil {
			slog.Error("translate: built an invalid frame", "error", err)
		}
	}
}

// translationRef is what the socket checks before writing a ready frame.
type translationRef struct {
	translationPlace
	messageID, revision int64
	providerID          string
}

func (j *translationJob) ref() translationRef {
	return translationRef{translationPlace: j.place, messageID: j.messageID, revision: j.key.Revision, providerID: j.key.ProviderID}
}

// admission is the store's check of ref, for the provider's locality.
func (ref translationRef) admission(hosted bool) store.TranslationAdmission {
	return store.TranslationAdmission{ChannelID: ref.channelID, ConversationID: ref.conversationID, MessageID: ref.messageID,
		Revision: ref.revision, ProviderID: ref.providerID, Hosted: hosted}
}

// translationDeliverable is the check before each delivery (design §4.4):
// the provider is still the frame's, and in one read the switch is on, the
// message is visible to the reader at the frame's revision, and their
// acknowledgement names the provider. It fails closed.
func (s *Server) translationDeliverable(ctx context.Context, principalID int64, ref translationRef) bool {
	svc := s.translation.Load()
	if svc == nil || svc.info.ID != ref.providerID {
		return false
	}
	ok, err := s.store.TranslationDeliverable(ctx, principalID, ref.admission(svc.hosted()))
	if err != nil {
		logStoreErr(ctx, "translate: delivery check failed", err)
		return false
	}
	return ok
}
