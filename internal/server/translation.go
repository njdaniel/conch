package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/internal/server/translate"
	"github.com/njdaniel/conch/pkg/schema"
)

// Chat translation, the first server slice (issue #2836, slice T2 of #2501;
// docs/design/chat-translation.md §2.3, §4, §5, §7; ADR-021).
//
// Translation is an optional integration (ADR-002). With no provider
// configured, nothing changes: every translation route answers 404
// translation_unavailable, no goroutine runs and no frame is sent. With one,
// a reader asks; nothing on the post, edit, socket or notification path ever
// calls the provider, and delivery never waits on it.
//
// The order of the channel route's checks is part of the design (§4.4):
//
//  1. channelForCaller: 404 channel_not_found, the same for a non-member
//     as for a channel that does not exist, whether or not a provider is
//     configured (every route naming a channel answers that first);
//  2. no provider (or authentication off, which has no reader to consent):
//     404 translation_unavailable;
//  3. the request-count bucket: 429 rate_limited;
//  4. the body, at most schema.MaxTranslateBatch ids, and a target the
//     provider lists: 400 invalid_request or unsupported_language;
//  5. consent: the caller's acknowledgement names the current provider, else
//     409 translation_disclosure_required;
//  6. each id read with the caller's own visibility (store.TranslationSources):
//     not_found, one answer for all;
//  7. the policy gate before the cache is read: translation_off;
//  8. per-reader eligibility before anything shared, then a cached outcome
//     (inside its recovery window for a transient failure) or a running job,
//     both free;
//  9. only then quota: the per-person (or guest) and server buckets.
//
// The DM route (issue #2838) is the same from step 2 on. Its step 1 is the
// guard of every DM route (requireDMCredential: agents and guests refused,
// 403 own_sign_in_required for a credential another made), then 404
// dm_not_found for a conversation the caller is not part of, as for one that
// does not exist. Its policy gate adds two rules: while direct messages are
// off for the caller or the server, translation_off; and the locality rule of
// §5.1 (store.DMTranslationAllowed), remote_not_allowed. Before both, the
// caller's own message is not_translatable, whatever else holds: any other
// answer could tell the author that the reader translated, and so read, it.
//
// Checks are repeated where time passes (translation_jobs.go): before every
// provider call, at the conditional cache write, and before each delivery.

// The defaults of the translation flags (design §7).
const (
	DefaultTranslateMaxChars      = 2000
	DefaultTranslateMaxBatch      = 16
	DefaultTranslateCacheTTL      = 30 * 24 * time.Hour
	DefaultTranslateCacheMaxBytes = 256 << 20
	DefaultTranslateConcurrency   = 4
	DefaultTranslateServerRate    = 10
)

// Limits of design §7 that have no flag.
const (
	translateQueueMax       = 512
	translateLanguagesTTL   = time.Hour
	translateLanguagesRetry = 30 * time.Second
	// translateMaxBodyFactor bounds the text one charge buys (design §7):
	// a body longer than this many bytes per provider character limit
	// (MaxChars) answers not_translatable, checked before it is parsed,
	// segmented or charged, at the route and again by the worker. With the
	// default limit of 2000 that is 8000 bytes.
	translateMaxBodyFactor = 4
	// translateMaxBatchesPerJob is the backstop behind it: no job sends
	// more provider batches than this.
	translateMaxBatchesPerJob  = 8
	translateBreakerFailures   = 5
	translateBreakerOpen       = 60 * time.Second
	translateTransientRetry    = 30 * time.Second
	translateRecoveryWindow    = schema.TranslationRecoveryWindowSeconds * time.Second
	translateSweepInterval     = time.Hour
	translateRequestBurst      = 30
	translatePersonBurst       = 200
	translateGuestBurst        = 30
	translateGuestRefillWindow = 300 * time.Second // 1 per 10 s
	translateServerBurst       = 1000
)

// TranslationConfig configures the optional provider (design §2.3). The zero
// value is no provider.
type TranslationConfig struct {
	// URL is the LibreTranslate endpoint; empty means no provider.
	URL string
	// APIKey is sent in the body of each call. Never logged or returned:
	// its type prints as [redacted] under every verb and in slog.
	APIKey TranslationAPIKey
	// Locality is the operator's declaration. Only self_hosted is accepted
	// until the hosted class ships (T5).
	Locality schema.TranslationLocality
	// HostedPrivate is the starting value of the hosted_private switch.
	HostedPrivate bool
	// ProviderRetention is the operator's statement of what the provider
	// keeps, shown verbatim in the disclosure.
	ProviderRetention string
	// MaxChars and MaxBatch are the provider's --char-limit and
	// --batch-limit; requests are split below them.
	MaxChars, MaxBatch int
	// CacheTTL and CacheMaxBytes bound the cache (design §4.3).
	CacheTTL      time.Duration
	CacheMaxBytes int64
	// Concurrency is how many provider calls may be in flight.
	Concurrency int
	// ServerRate is the server bucket's refill, translations per second.
	ServerRate int
	// Timeout bounds each provider call; zero is translate.DefaultTimeout.
	Timeout time.Duration
}

// TranslationAPIKey is the provider's API key. It formats as [redacted]
// under every fmt verb (so %+v of a TranslationConfig cannot print it) and
// in slog; string(k) is the only way to the key.
type TranslationAPIKey string

const redactedKey = "[redacted]"

func (TranslationAPIKey) String() string   { return redactedKey }
func (TranslationAPIKey) GoString() string { return strconv.Quote(redactedKey) }

// Format writes [redacted] whatever the verb.
func (TranslationAPIKey) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, redactedKey) }

// LogValue keeps the key out of structured logs.
func (TranslationAPIKey) LogValue() slog.Value { return slog.StringValue(redactedKey) }

// Configured reports whether a provider is set.
func (c TranslationConfig) Configured() bool { return c.URL != "" }

// maxBodyBytes is the largest body translated (translateMaxBodyFactor).
func (t *translationService) maxBodyBytes() int { return translateMaxBodyFactor * t.cfg.MaxChars }

// withDefaults fills the zero limits.
func (c TranslationConfig) withDefaults() TranslationConfig {
	if c.Locality == "" {
		c.Locality = schema.TranslationLocalitySelfHosted
	}
	if c.MaxChars <= 0 {
		c.MaxChars = DefaultTranslateMaxChars
	}
	if c.MaxBatch <= 0 {
		c.MaxBatch = DefaultTranslateMaxBatch
	}
	if c.Concurrency <= 0 {
		c.Concurrency = DefaultTranslateConcurrency
	}
	if c.ServerRate <= 0 {
		c.ServerRate = DefaultTranslateServerRate
	}
	if c.Timeout <= 0 {
		c.Timeout = translate.DefaultTimeout
	}
	return c
}

// ValidateTranslationConfig refuses a configuration that cannot work. A
// hosted provider is refused until slice T5 ships its gate (ADR-021 Decision
// 2, Q1). With no URL every other setting is ignored.
func ValidateTranslationConfig(c TranslationConfig) error {
	if !c.Configured() {
		return nil
	}
	if _, err := translate.NormalizeEndpoint(c.URL); err != nil {
		return err
	}
	switch c.Locality {
	case "", schema.TranslationLocalitySelfHosted:
	case schema.TranslationLocalityHosted:
		return errors.New("translate: a hosted provider is not supported yet; declare --translate-locality self_hosted for a provider you run")
	default:
		return fmt.Errorf("translate: locality %q is not self_hosted", c.Locality)
	}
	if c.HostedPrivate {
		// The switch means "a hosted provider may see private channels";
		// with a self-hosted one there is nothing for it to allow.
		return errors.New("translate: hosted_private is for a hosted provider")
	}
	if len(c.ProviderRetention) > schema.MaxTranslationProviderRetentionBytes {
		return fmt.Errorf("translate: the provider retention statement is longer than %d bytes", schema.MaxTranslationProviderRetentionBytes)
	}
	if c.MaxChars < 0 || c.MaxBatch < 0 || c.Concurrency < 0 || c.ServerRate < 0 || c.CacheTTL < 0 || c.CacheMaxBytes < 0 || c.Timeout < 0 {
		return errors.New("translate: the limits must not be negative")
	}
	return nil
}

var errTranslationUnavailable = &schema.Error{Code: schema.ErrorCodeTranslationUnavailable, Message: "translation is not available on this server"}

func writeTranslationUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, errTranslationUnavailable)
}

// translationFor returns the running service, or answers 404
// translation_unavailable and nil: no provider, or no caller to consent.
func (s *Server) translationFor(w http.ResponseWriter, r *http.Request) (*translationService, store.Principal) {
	svc := s.translation.Load()
	caller, ok := callerFrom(r.Context())
	if svc == nil || !ok {
		writeTranslationUnavailable(w)
		return nil, store.Principal{}
	}
	return svc, caller
}

// configureTranslation builds the service for cfg and records its provider.
// A provider that is not the stored one deletes every consent and cache row
// of the old one, moves the epoch on, and sends the reset frame to every
// person socket (ADR-021 Decision 3). The old service, if any, is closed:
// its queued jobs end with no frame. A store failure leaves translation off.
func (s *Server) configureTranslation(ctx context.Context, cfg TranslationConfig) error {
	if !cfg.Configured() {
		if old := s.translation.Swap(nil); old != nil {
			old.close()
		}
		return nil
	}
	if err := ValidateTranslationConfig(cfg); err != nil {
		return err
	}
	cfg = cfg.withDefaults()
	endpoint, err := translate.NormalizeEndpoint(cfg.URL)
	if err != nil {
		return err
	}
	provider, err := translate.NewLibreTranslate(endpoint, string(cfg.APIKey), cfg.Timeout)
	if err != nil {
		return err
	}
	info := schema.TranslationProviderV1{
		ID:       translate.ProviderID(translate.AdapterLibreTranslate, cfg.Locality, endpoint),
		Locality: cfg.Locality,
		Endpoint: endpoint,
	}
	if err := info.Validate(); err != nil {
		return err
	}
	change, err := s.store.ConfigureTranslationProvider(ctx, info.ID, true, cfg.HostedPrivate, s.now())
	if err != nil {
		return err
	}
	svc := newTranslationService(s, cfg, provider, info)
	if old := s.translation.Swap(svc); old != nil {
		old.close()
	}
	if change.Changed {
		slog.Info("translate: provider configured; consents and translations of any other provider were deleted",
			"provider_id", info.ID, "endpoint", info.Endpoint, "locality", info.Locality, "epoch", change.State.ProviderEpoch)
		s.person.publishAll(schema.TranslationResetV1{Schema: schema.TranslationResetSchemaV1, Scope: schema.TranslationResetServer,
			Reason: schema.TranslationResetProviderChanged, ProviderEpoch: change.State.ProviderEpoch})
	} else {
		slog.Info("translate: provider configured", "provider_id", info.ID, "endpoint", info.Endpoint, "locality", info.Locality)
	}
	if u, err := url.Parse(endpoint); err == nil && cfg.Locality == schema.TranslationLocalitySelfHosted &&
		translate.PublicAddress(u.Hostname(), lookupAddrs) {
		slog.Warn("translate: the provider is declared self_hosted but its endpoint resolves to a public address; every member is shown this endpoint",
			"endpoint", info.Endpoint)
	}
	return nil
}

func lookupAddrs(host string) ([]netip.Addr, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// translationService is one configured provider's translation: its limits,
// its queue and workers, its in-flight jobs and its breaker. A provider
// change replaces the whole service.
type translationService struct {
	s        *Server
	cfg      TranslationConfig
	provider translate.Provider
	info     schema.TranslationProviderV1

	ctx   context.Context
	stop  context.CancelFunc
	wg    sync.WaitGroup
	queue chan *translationJob

	// mu guards jobs, detecting, breaker and closed.
	mu        sync.Mutex
	closed    bool
	jobs      map[store.TranslationKey]*translationJob
	detecting map[store.TranslationKey]*detectCall
	breaker   translationBreaker

	limits *translationLimits

	// The provider's language list. fetchMu serialises reads of it; langMu
	// guards the remembered answer, so a reader never waits on a fetch it
	// does not need.
	fetchMu     sync.Mutex
	langMu      sync.Mutex
	langs       map[string][]string
	langsAt     time.Time
	langsSeen   bool
	langsFailed time.Time // when the last read failed; zero after a success

	// counters are aggregate only: no principal id (design §4.4).
	counters translationCounters

	// beforeCall, when a test sets it before any request, runs before each
	// provider call with the call's name ("detect" or "translate"), after
	// that call's admission check. Nil in conchd.
	beforeCall func(call string)
	// afterAdmit, when a test sets it, runs after each admission check and
	// before the call it admitted. Nil in conchd.
	afterAdmit func(call string)
}

func newTranslationService(s *Server, cfg TranslationConfig, p translate.Provider, info schema.TranslationProviderV1) *translationService {
	ctx, cancel := context.WithCancel(context.Background())
	svc := &translationService{s: s, cfg: cfg, provider: p, info: info, ctx: ctx, stop: cancel,
		queue: make(chan *translationJob, translateQueueMax),
		jobs:  make(map[store.TranslationKey]*translationJob), detecting: make(map[store.TranslationKey]*detectCall),
		limits: newTranslationLimits(cfg.ServerRate)}
	for range cfg.Concurrency {
		svc.wg.Add(1)
		go svc.work()
	}
	return svc
}

// close stops the workers and waits for them; jobs still queued are dropped
// with no frame, and a call in flight is cancelled.
func (t *translationService) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.stop()
	t.wg.Wait()
}

func (t *translationService) now() time.Time { return t.s.now() }

// languages returns the provider's pairs, read at most once an hour, and
// ok=false while none was ever read. The read goes through the breaker and
// the call timeout. A failed read is remembered for
// translateLanguagesRetry: until then the last list (or none) is served
// without asking the provider again.
func (t *translationService) languages(ctx context.Context) (map[string][]string, bool) {
	if langs, ok, fresh := t.cachedLanguages(); fresh {
		return langs, ok
	}
	t.fetchMu.Lock()
	defer t.fetchMu.Unlock()
	if langs, ok, fresh := t.cachedLanguages(); fresh {
		return langs, ok // another reader fetched it meanwhile
	}
	var langs map[string][]string
	_, err := t.call("languages", func(cctx context.Context) error {
		var err error
		langs, err = t.provider.Languages(cctx)
		return err
	})
	t.langMu.Lock()
	defer t.langMu.Unlock()
	if err != nil {
		if ctx.Err() == nil && t.ctx.Err() == nil {
			slog.Warn("translate: the provider's language list could not be read", "reason", translate.ReasonOf(err))
		}
		t.langsFailed = t.now()
		return t.langs, t.langsSeen
	}
	t.langs, t.langsAt, t.langsSeen, t.langsFailed = langs, t.now(), true, time.Time{}
	return langs, true
}

// cachedLanguages returns the remembered list; fresh is false when it is
// due for a read (older than an hour, or never read) and no failed read is
// recent enough to wait out.
func (t *translationService) cachedLanguages() (langs map[string][]string, ok, fresh bool) {
	t.langMu.Lock()
	defer t.langMu.Unlock()
	now := t.now()
	fresh = (t.langsSeen && now.Sub(t.langsAt) < translateLanguagesTTL) ||
		(!t.langsFailed.IsZero() && now.Sub(t.langsFailed) < translateLanguagesRetry)
	return t.langs, t.langsSeen, fresh
}

// languagesNow is languages for a reader that must not wait on the
// provider (GET settings): it serves what is remembered and, when that is
// due, refreshes it in the background.
func (t *translationService) languagesNow() (map[string][]string, bool) {
	langs, ok, fresh := t.cachedLanguages()
	if !fresh && t.fetchMu.TryLock() {
		t.fetchMu.Unlock()
		t.mu.Lock()
		if !t.closed {
			t.wg.Add(1)
			go func() {
				defer t.wg.Done()
				t.languages(t.ctx)
			}()
		}
		t.mu.Unlock()
	}
	return langs, ok
}

// targetListed reports whether any source lists target.
func targetListed(langs map[string][]string, target string) bool {
	for _, targets := range langs {
		if slices.Contains(targets, target) {
			return true
		}
	}
	return false
}

// pairListed reports whether langs has source → target.
func pairListed(langs map[string][]string, source, target string) bool {
	return slices.Contains(langs[source], target)
}

// settingsDoc is the settings answer for st.
func (t *translationService) settingsDoc(st store.TranslationState) schema.TranslationSettingsV1 {
	doc := schema.TranslationSettingsV1{
		Enabled: st.Enabled, ProviderID: t.info.ID, ProviderEpoch: st.ProviderEpoch, Locality: t.info.Locality,
		Endpoint: t.info.Endpoint, ProviderRetention: t.cfg.ProviderRetention, HostedPrivate: st.HostedPrivate,
	}
	if langs, ok := t.languagesNow(); ok {
		codes := make([]string, 0, len(langs))
		for code, targets := range langs {
			if len(targets) > 0 {
				codes = append(codes, code)
			}
		}
		slices.Sort(codes)
		if len(codes) > schema.MaxTranslationLanguages {
			codes = codes[:schema.MaxTranslationLanguages]
		}
		for _, code := range codes {
			targets := slices.Clone(langs[code])
			slices.Sort(targets)
			targets = slices.Compact(targets)
			if len(targets) > schema.MaxTranslationLanguages {
				targets = targets[:schema.MaxTranslationLanguages]
			}
			doc.Languages = append(doc.Languages, schema.TranslationLanguageV1{Code: code, Targets: targets})
		}
	}
	return doc
}

// currentState reads the provider state and checks it is this service's.
func (t *translationService) currentState(ctx context.Context) (store.TranslationState, bool, error) {
	st, found, err := t.s.store.TranslationStateNow(ctx)
	if err != nil || !found || st.ProviderID != t.info.ID {
		return store.TranslationState{}, false, err
	}
	return st, true, nil
}

// translationOn reports whether translation is offered now: a provider
// configured and its stored state, this provider's, with the switch on. A
// store failure reads as off (whoami's translation capability, issue #2837).
func (s *Server) translationOn(ctx context.Context) bool {
	svc := s.translation.Load()
	if svc == nil {
		return false
	}
	st, ok, err := svc.currentState(ctx)
	if err != nil {
		slog.WarnContext(ctx, "translate: read state for whoami failed", "error", err)
		return false
	}
	return ok && st.Enabled
}

// handleGetTranslationSettings serves GET /v1/translation/settings: the
// non-secret part, read-only, to anyone signed in (the disclosure sheet).
func (s *Server) handleGetTranslationSettings(w http.ResponseWriter, r *http.Request) {
	svc, _ := s.translationFor(w, r)
	if svc == nil {
		return
	}
	st, ok, err := svc.currentState(r.Context())
	if err != nil || !ok {
		logStoreErr(r.Context(), "translate: read settings failed", err)
		writeTranslationUnavailable(w)
		return
	}
	svc.writeSettings(w, r, st)
}

func (t *translationService) writeSettings(w http.ResponseWriter, r *http.Request, st store.TranslationState) {
	doc := t.settingsDoc(st)
	if err := doc.Validate(); err != nil {
		slog.ErrorContext(r.Context(), "translate: built invalid settings", "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, doc)
}

// handlePutTranslationSettings serves PUT /v1/translation/settings
// (change_server_settings, rechecked by the store under its write lock, and
// audited as a setting). Turning the switch off sends the server reset frame
// with reason off; queued work is cancelled at its next admission check.
func (s *Server) handlePutTranslationSettings(w http.ResponseWriter, r *http.Request) {
	svc, caller := s.translationFor(w, r)
	if svc == nil {
		return
	}
	var req schema.PutTranslationSettingsRequestV1
	if !s.decodePostRequest(w, r, &req) {
		return
	}
	if req.HostedPrivate && svc.info.Locality != schema.TranslationLocalityHosted {
		writeError(w, http.StatusBadRequest, "invalid_request", "hosted_private is for a hosted provider; this server's provider is self-hosted")
		return
	}
	ctx := r.Context()
	s.authorityWriteGap()
	st, turnedOff, err := s.store.SetTranslationSwitches(ctx, auditActor(ctx), caller.ID, req.Enabled, req.HostedPrivate, s.now())
	var denied *store.PermissionError
	switch {
	case errors.As(err, &denied) && errors.Is(err, store.ErrPermissionDenied):
		s.denyForbiddenFor(w, r, caller, schema.ErrorCodePermissionDenied, denied.Reason, denied.Permission)
		return
	case err != nil:
		logStoreErr(ctx, "translate: write settings failed", err)
		writeInternalError(w)
		return
	}
	if turnedOff {
		s.person.publishAll(schema.TranslationResetV1{Schema: schema.TranslationResetSchemaV1, Scope: schema.TranslationResetServer,
			Reason: schema.TranslationResetOff})
	}
	svc.writeSettings(w, r, st)
}

// handleGetTranslationPreferences serves GET /v1/translation/preferences.
func (s *Server) handleGetTranslationPreferences(w http.ResponseWriter, r *http.Request) {
	svc, caller := s.translationFor(w, r)
	if svc == nil {
		return
	}
	prefs, err := s.store.TranslationPreferences(r.Context(), caller.ID)
	if err != nil {
		logStoreErr(r.Context(), "translate: read preferences failed", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, prefs)
}

// handlePutTranslationPreferences serves PUT /v1/translation/preferences,
// which replaces the caller's preference whole. An acknowledgement must
// name the current provider (409 translation_disclosure_required
// otherwise: the client re-reads the settings). A guest has no stored
// preference (design §4.4) beyond the acknowledgement that lets it use the
// per-message action. A hosted opt-in is refused while the provider is
// self-hosted: there is nothing to opt in to.
func (s *Server) handlePutTranslationPreferences(w http.ResponseWriter, r *http.Request) {
	svc, caller := s.translationFor(w, r)
	if svc == nil {
		return
	}
	var req schema.TranslationPreferencesV1
	if !s.decodePostRequest(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if caller.IsGuest() && (req.Target != "" || req.Auto || len(req.NeverTranslate) > 0 || req.HostedOptInProviderID != "") {
		writeError(w, http.StatusBadRequest, "invalid_request", "a guest keeps only the disclosure acknowledgement")
		return
	}
	if req.HostedOptInProviderID != "" && svc.info.Locality != schema.TranslationLocalityHosted {
		writeError(w, http.StatusBadRequest, "invalid_request", "hosted_opt_in_provider_id is for a hosted provider")
		return
	}
	err := s.store.SetTranslationPreferences(r.Context(), caller.ID, req, s.now())
	switch {
	case errors.Is(err, store.ErrTranslationConsentStale):
		writeJSON(w, http.StatusConflict, &schema.Error{Code: schema.ErrorCodeTranslationDisclosureRequired,
			Message: "the provider changed; read the translation settings and accept the new disclosure"})
		return
	case err != nil:
		logStoreErr(r.Context(), "translate: write preferences failed", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, req)
}

// handleTranslateChannelMessages serves POST
// /v2/channels/{channel}/translations: the checks of this file's comment,
// in order. It answers at once: outcomes it has, pending for the rest.
func (s *Server) handleTranslateChannelMessages(w http.ResponseWriter, r *http.Request) {
	channel, ok := s.channelForCaller(w, r, r.PathValue("channel"), schema.CapabilityMessagesRead, schema.ChannelPermissionRead)
	if !ok {
		return
	}
	s.translateMessages(w, r, translationPlace{channelID: channel.ID}, func(ctx context.Context, ids []int64) (map[int64]store.TranslationSource, bool, error) {
		sources, err := s.store.TranslationSources(ctx, channel.ID, readerFor(r, apiV2), ids)
		return sources, true, err
	})
}

// handleTranslateDMMessages serves POST /v1/dms/{conversation}/translations
// (issue #2838). Like every DM route it writes no audit row and logs neither
// party.
func (s *Server) handleTranslateDMMessages(w http.ResponseWriter, r *http.Request) {
	caller, ok := dmCaller(w, r)
	if !ok {
		return
	}
	id, ok := pathID(w, r, "conversation", "conversation")
	if !ok {
		return
	}
	// The conversation before the provider: a conversation that is not the
	// caller's answers as on every DM route, whether or not there is one.
	if _, err := s.store.DMConversationFor(r.Context(), caller.ID, id); err != nil {
		writeDMMessageError(w, r, err)
		return
	}
	s.translateMessages(w, r, translationPlace{conversationID: id}, func(ctx context.Context, ids []int64) (map[int64]store.TranslationSource, bool, error) {
		return s.store.DMTranslationSources(ctx, caller.ID, id, ids)
	})
}

// translationPlace is the conversation of a message: a channel, or a direct
// conversation. Exactly one id is set.
type translationPlace struct {
	channelID, conversationID int64
}

func (p translationPlace) kind() schema.TranslationMessageKind {
	if p.conversationID != 0 {
		return schema.TranslationMessageDM
	}
	return schema.TranslationMessageChannel
}

// translateMessages is steps 2 to 9 of either route, once the caller may
// read place. read reads the messages with the caller's own visibility; its
// second result is false while the place itself takes no translation.
func (s *Server) translateMessages(w http.ResponseWriter, r *http.Request, place translationPlace, read func(context.Context, []int64) (map[int64]store.TranslationSource, bool, error)) {
	svc, caller := s.translationFor(w, r)
	if svc == nil {
		return
	}
	ctx := r.Context()
	if ok, retry := svc.limits.takeRequest(caller.ID, s.now()); !ok {
		serr := (&rateLimitedError{retryAfter: retry}).schemaError()
		w.Header().Set("Retry-After", strconv.Itoa(max(serr.RetryAfterSeconds, 1)))
		writeJSON(w, http.StatusTooManyRequests, serr)
		return
	}
	var req schema.TranslateMessagesRequestV1
	if !s.decodePostRequest(w, r, &req) {
		return
	}
	if err := req.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	langs, known := svc.languages(ctx)
	if known && !targetListed(langs, req.Target) {
		writeError(w, http.StatusBadRequest, schema.ErrorCodeUnsupportedLanguage, "the provider does not translate into "+req.Target)
		return
	}
	prefs, err := s.store.TranslationPreferences(ctx, caller.ID)
	if err != nil {
		logStoreErr(ctx, "translate: read preferences failed", err)
		writeInternalError(w)
		return
	}
	if prefs.DisclosureAckProviderID != svc.info.ID {
		writeJSON(w, http.StatusConflict, &schema.Error{Code: schema.ErrorCodeTranslationDisclosureRequired,
			Message: "accept the translation disclosure of this server's provider first"})
		return
	}
	st, current, err := svc.currentState(ctx)
	if err != nil || !current {
		logStoreErr(ctx, "translate: read state failed", err)
		writeTranslationUnavailable(w)
		return
	}
	sources, on, err := read(ctx, req.MessageIDs)
	if errors.Is(err, store.ErrDMNotFound) {
		writeDMRefusal(w, http.StatusNotFound, schema.ErrorCodeDMNotFound)
		return
	}
	if err != nil {
		logStoreErr(ctx, "translate: read messages failed", err)
		writeInternalError(w)
		return
	}
	credID, _ := credentialIDFrom(ctx)
	rq := translationRequest{place: place, on: on, req: req, prefs: prefs, langs: langs, langsKnown: known,
		waiter: translationWaiter{principalID: caller.ID, credentialID: credID, requestID: req.RequestID, mode: req.Mode,
			never: prefs.NeverTranslate, guest: caller.IsGuest()}}
	resp := schema.TranslateMessagesResponseV1{Translations: make([]schema.MessageTranslationV1, 0, len(req.MessageIDs))}
	for _, id := range req.MessageIDs {
		src, visible := sources[id]
		resp.Translations = append(resp.Translations, svc.answer(ctx, rq, st, id, src, visible))
	}
	if err := resp.Validate(); err != nil {
		slog.ErrorContext(ctx, "translate: built an invalid answer", "kind", place.kind(), "error", err)
		writeInternalError(w)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

// translationRequest is what answering one item needs of its request.
type translationRequest struct {
	place translationPlace
	// on is false while place takes no translation (direct messages off).
	on         bool
	req        schema.TranslateMessagesRequestV1
	prefs      schema.TranslationPreferencesV1
	langs      map[string][]string
	langsKnown bool
	waiter     translationWaiter
}

// hosted reports whether the provider is a hosted one (design §5.1).
func (t *translationService) hosted() bool {
	return t.info.Locality == schema.TranslationLocalityHosted
}

// item is a MessageTranslationV1 of this request for message id of place.
func (t *translationService) item(place translationPlace, requestID, target string, id, revision int64, state schema.TranslationState) schema.MessageTranslationV1 {
	return schema.MessageTranslationV1{Kind: place.kind(), ChannelID: place.channelID, ConversationID: place.conversationID, MessageID: id, Revision: revision,
		Target: target, RequestID: requestID, State: state, Provider: t.info}
}

func withDetection(m schema.MessageTranslationV1, d store.TranslationDetection) schema.MessageTranslationV1 {
	if d.Lang == "" || !schema.ValidLanguageTag(d.Lang) {
		return m
	}
	conf := d.Confidence
	m.SourceLang, m.Confidence = d.Lang, &conf
	return m
}

// answer decides one item: steps 6 to 9 of the route.
func (t *translationService) answer(ctx context.Context, rq translationRequest, st store.TranslationState, id int64, src store.TranslationSource, visible bool) schema.MessageTranslationV1 {
	target := rq.req.Target
	if !visible {
		return t.item(rq.place, rq.req.RequestID, target, id, 0, schema.TranslationStateNotFound)
	}
	item := t.item(rq.place, rq.req.RequestID, target, id, src.Revision, "")
	switch {
	case !src.Translatable, len(src.Body) > t.maxBodyBytes():
		// A body over the cap is not parsed, segmented or charged.
		item.State = schema.TranslationStateNotTranslatable
		return item
	case !st.Enabled, !rq.on:
		// The policy gate, before the cache is read (design §5.1).
		item.State = schema.TranslationStateTranslationOff
		return item
	case rq.place.conversationID != 0 &&
		!store.DMTranslationAllowed(t.hosted(), st.HostedPrivate, rq.prefs.HostedOptInProviderID == t.info.ID):
		item.State = schema.TranslationStateRemoteNotAllowed
		return item
	}
	parsed := translate.Parse(src.Body, t.cfg.MaxChars)
	if parsed.NoText() {
		item.State = schema.TranslationStateNoText
		return item
	}
	key := store.TranslationKey{Kind: rq.place.kind(), MessageID: src.CacheID, Revision: src.Revision, Target: target, ProviderID: t.info.ID}
	now := t.now()
	det, detected, err := t.s.store.TranslationDetectionFor(ctx, key, now)
	if err != nil {
		return t.failedNow(item, schema.TranslationReasonProviderError)
	}
	if detected {
		// Per-reader eligibility before anything shared (§4.4 step 8).
		if state := eligibility(rq.waiter.mode, rq.waiter.never, det, parsed.Letters(), target); state != "" {
			item.State = state
			return withDetection(item, det)
		}
	}
	// A translation is served only with its detection, which decided this
	// reader's eligibility above; one whose detection was swept is made
	// again. A failure carries no text and is served either way, so a
	// failed detection keeps its recovery window too.
	o, ok, err := t.s.store.TranslationOutcomeFor(ctx, key, now)
	if err != nil {
		return t.failedNow(item, schema.TranslationReasonProviderError)
	}
	retrying := rq.req.Retry && o.State == schema.TranslationStateFailed && !o.ExpiresAt.IsZero() && retryAfter(o, now) == 0
	if ok && !retrying && (detected || o.State == schema.TranslationStateFailed) {
		t.counters.cacheHits.Add(1)
		return outcomeItem(item, o, det, detected, now)
	}
	// A running job is joined free; a new one is charged (steps 8 and 9).
	res := t.enqueue(key, rq.place, id, rq.waiter, now)
	item.State, item.Reason = res.state, res.reason
	switch res.state {
	case schema.TranslationStatePending:
	case schema.TranslationStateRateLimited:
		item.RetryAfterMS = max(res.retry.Milliseconds(), 1)
	default:
		item.RetryAfterMS = res.retry.Milliseconds()
	}
	if detected && item.State != schema.TranslationStateRateLimited {
		item = withDetection(item, det)
	}
	return item
}

// failedNow is a failure answered without recording anything (a store read
// that failed).
func (t *translationService) failedNow(item schema.MessageTranslationV1, reason schema.TranslationReason) schema.MessageTranslationV1 {
	item.State, item.Reason, item.RetryAfterMS = schema.TranslationStateFailed, reason, translateTransientRetry.Milliseconds()
	return item
}

// eligibility is the per-reader order of design §3: same language; then, in
// auto mode only, a "don't translate" language, and a detection below the
// threshold. "" means the reader may have it translated.
func eligibility(mode schema.TranslationMode, never []string, d store.TranslationDetection, letters int, target string) schema.TranslationState {
	if d.Lang == target {
		return schema.TranslationStateSameLanguage
	}
	if mode == schema.TranslationModeAuto {
		if slices.Contains(never, d.Lang) {
			return schema.TranslationStateSameLanguage
		}
		if d.Confidence < schema.TranslationAutoMinConfidence || letters < schema.TranslationAutoMinLetters {
			return schema.TranslationStateUncertain
		}
	}
	return ""
}

// retryAfter is how long until a recorded transient failure may be replaced
// by an explicit retry: zero once it may.
func retryAfter(o store.TranslationOutcome, now time.Time) time.Duration {
	delay := translateTransientRetry
	if o.Reason == schema.TranslationReasonProviderUnavailable {
		delay = translateBreakerOpen
	}
	return max(o.CreatedAt.Add(delay).Sub(now), 0)
}

// outcomeItem is item answered from a recorded outcome.
func outcomeItem(item schema.MessageTranslationV1, o store.TranslationOutcome, det store.TranslationDetection, detected bool, now time.Time) schema.MessageTranslationV1 {
	item.State = o.State
	switch o.State {
	case schema.TranslationStateTranslated:
		item.Parts = o.Parts
	case schema.TranslationStateFailed:
		item.Reason = o.Reason
		if !o.ExpiresAt.IsZero() {
			item.RetryAfterMS = retryAfter(o, now).Milliseconds()
		}
	}
	if detected {
		item = withDetection(item, det)
	}
	return item
}

// translationSweep runs the cache sweep (design §4.3) every hour while a
// provider is configured, and stops with ctx.
func (s *Server) startTranslationSweeper(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(translateSweepInterval)
		defer ticker.Stop()
		for {
			s.sweepTranslations(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// sweepTranslations is one sweep, when a provider is configured.
func (s *Server) sweepTranslations(ctx context.Context) {
	svc := s.translation.Load()
	if svc == nil {
		return
	}
	ttl, maxBytes := svc.cfg.CacheTTL, svc.cfg.CacheMaxBytes
	if ttl == 0 {
		ttl = DefaultTranslateCacheTTL
	}
	if maxBytes == 0 {
		maxBytes = DefaultTranslateCacheMaxBytes
	}
	res, err := s.store.SweepTranslations(ctx, s.now(), ttl, maxBytes)
	if err != nil {
		logStoreErr(ctx, "translate: sweep failed", err)
		return
	}
	if res.Aged+res.Expired+res.Evicted > 0 {
		slog.Info("translate: swept the cache", "aged", res.Aged, "expired", res.Expired, "evicted", res.Evicted)
	}
}

// stopTranslation stops the running service: Serve's shutdown and tests.
func (s *Server) stopTranslation() {
	if old := s.translation.Swap(nil); old != nil {
		old.close()
	}
}
