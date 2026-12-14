package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Chat message translation (issue #2835, slice T1 of #2501,
// docs/design/chat-translation.md §4.5). Everything here is additive: new
// types, vocabularies, constants, error codes and frame names; no published
// type changes. A translation is never a message (design §4.4): none of these
// shapes is written to messages, revisions, search, audit or notifications.
//
// Routes (design §4.5, built by T2 and T4):
//
//	POST /v2/channels/{channel}/translations       TranslateMessagesRequestV1 → TranslateMessagesResponseV1
//	POST /v1/dms/{conversation}/translations       TranslateMessagesRequestV1 → TranslateMessagesResponseV1
//	GET, PUT /v1/translation/preferences           TranslationPreferencesV1 (both directions)
//	GET /v1/translation/settings                   TranslationSettingsV1
//	PUT /v1/translation/settings                   PutTranslationSettingsRequestV1 → TranslationSettingsV1
//
// Frames on the per-person socket: TranslationReadyV1, to the requesting
// person's sessions only, and TranslationResetV1, to every affected person.
// With no provider configured every route answers 404
// ErrorCodeTranslationUnavailable and no frame is ever sent (ADR-002).

// The frames' schema names.
const (
	// TranslationReadySchemaV1 names the frame that carries one finished
	// translation to the person who asked for it (design §4.5, §7).
	TranslationReadySchemaV1 = "conch.translation_ready.v1"
	// TranslationResetSchemaV1 names the frame that tells a client to drop
	// every pending and displayed translation in a scope (design §4.5).
	TranslationResetSchemaV1 = "conch.translation_reset.v1"
)

const (
	// MaxTranslateBatch is the most message ids one translate request may
	// name (design §4.4 step 4), and so the most items one response holds.
	MaxTranslateBatch = 50

	// TranslationAutoMinConfidence is the detection confidence, in whole
	// percent (0–100), at or above which auto mode translates (design §3:
	// 0.80). The wire carries confidence as an integer percent, the scale
	// LibreTranslate reports, so the threshold compares exactly on every
	// client. The server decides the state; this only lets a client explain
	// it.
	TranslationAutoMinConfidence = 80
	// TranslationAutoMinLetters is the fewest letters of prose a message
	// needs before auto mode translates it (design §3).
	TranslationAutoMinLetters = 12
	// TranslationAutoMaxAttempts is how many times auto mode re-requests a
	// message after a transient failure before it shows the conversation's
	// "Translation is unavailable" banner instead (design §3, §6.2).
	TranslationAutoMaxAttempts = 3

	// TranslationRecoveryWindowSeconds is how long a recorded outcome,
	// transient failures included, is answered again for free (design §7:
	// 24 h). After it a re-request is new, charged work.
	TranslationRecoveryWindowSeconds = 86400
	// TranslationRerequestMinMS and TranslationRerequestMaxMS bound the
	// backoff on which a client re-requests items with no terminal answer
	// after a reconnect (design §4.5, "Missed completions").
	TranslationRerequestMinMS = 5000
	TranslationRerequestMaxMS = 60000

	// MaxTranslationRetryAfterMS bounds retry_after_ms: 32 days, past the
	// longest wait there is, a hosted server's monthly cap resetting.
	MaxTranslationRetryAfterMS = 32 * 24 * 60 * 60 * 1000
	// MaxTranslationChars bounds the hosted character caps a settings answer
	// shows: the largest integer JavaScript holds exactly, so every client
	// reads the number Go wrote.
	MaxTranslationChars = 1<<53 - 1

	// MaxTranslationRequestIDBytes bounds a client-chosen request_id; it
	// matches TranslationRequestIDPattern.
	MaxTranslationRequestIDBytes = 64
	// TranslationRequestIDPattern is the form of a request_id: 1 to
	// MaxTranslationRequestIDBytes characters of [A-Za-z0-9_-], so a random
	// UUID or a counter fits and nothing needs escaping.
	TranslationRequestIDPattern = `^[A-Za-z0-9_-]{1,64}$`

	// MaxTranslationNeverTranslate bounds a person's "don't translate" list.
	MaxTranslationNeverTranslate = 64
	// MaxTranslationLanguages bounds the provider's source languages a
	// settings answer lists, and the targets listed for each.
	MaxTranslationLanguages = 256
	// MaxTranslationProviderIDBytes bounds a provider_id (design §2.3: a
	// hash of the adapter, locality and normalized endpoint).
	MaxTranslationProviderIDBytes = 128
	// MaxTranslationEndpointBytes bounds a provider endpoint.
	MaxTranslationEndpointBytes = 2048
	// MaxTranslationProviderRetentionBytes bounds the operator's free-text
	// retention statement (design §5.2).
	MaxTranslationProviderRetentionBytes = 2000
)

var translationRequestIDRE = regexp.MustCompile(TranslationRequestIDPattern)

// Error codes of the translation routes (design §4.4), additive on Error. A
// refused request count is the existing ErrorCodeRateLimited (429); a channel
// the caller cannot read is the existing channel_not_found; a DM act-as
// credential is the existing own_sign_in_required.
const (
	// ErrorCodeTranslationUnavailable: no provider is configured (HTTP 404).
	// Every translation route answers the same body, so a probe learns only
	// that the feature is off.
	ErrorCodeTranslationUnavailable = "translation_unavailable"
	// ErrorCodeTranslationDisclosureRequired: the caller has not accepted
	// the disclosure of the current provider (HTTP 409). The client reads
	// GET /v1/translation/settings and shows its sheet.
	ErrorCodeTranslationDisclosureRequired = "translation_disclosure_required"
	// ErrorCodeUnsupportedLanguage: the request's target is not a language
	// the provider lists (HTTP 400).
	ErrorCodeUnsupportedLanguage = "unsupported_language"
)

// TranslationMode says who started a request (design §3): auto, by the
// client for messages in view, or explicit, by the person for one message.
type TranslationMode string

const (
	// TranslationModeAuto: the threshold and the "don't translate" list
	// apply.
	TranslationModeAuto TranslationMode = "auto"
	// TranslationModeExplicit: the person asked; both are ignored.
	TranslationModeExplicit TranslationMode = "explicit"
)

// Valid reports whether m is a recognized mode.
func (m TranslationMode) Valid() bool {
	switch m {
	case TranslationModeAuto, TranslationModeExplicit:
		return true
	default:
		return false
	}
}

// TranslationMessageKind says which id space a message id is in: a channel
// message or a direct message (design §4.1), so the two never mix.
type TranslationMessageKind string

const (
	// TranslationMessageChannel: the item names the channel in channel_id.
	TranslationMessageChannel TranslationMessageKind = "channel"
	// TranslationMessageDM: the item names the DM conversation in
	// conversation_id.
	TranslationMessageDM TranslationMessageKind = "dm"
)

// Valid reports whether k is a recognized message kind.
func (k TranslationMessageKind) Valid() bool {
	switch k {
	case TranslationMessageChannel, TranslationMessageDM:
		return true
	default:
		return false
	}
}

// TranslationState is one item's outcome (design §4.5, in the order of the
// design's table). The server decides it; a client draws the matching
// §6.2 state.
type TranslationState string

const (
	// TranslationStateTranslated: parts holds the translation.
	TranslationStateTranslated TranslationState = "translated"
	// TranslationStateSameLanguage: detected as the target language, or, in
	// auto mode, as one of the reader's "don't translate" languages.
	TranslationStateSameLanguage TranslationState = "same_language"
	// TranslationStateUncertain: auto mode only; confidence or length below
	// TranslationAutoMinConfidence or TranslationAutoMinLetters.
	TranslationStateUncertain TranslationState = "uncertain"
	// TranslationStateNoText: no prose is left once code, links, mentions
	// and emoji are set aside; nothing was sent to the provider.
	TranslationStateNoText TranslationState = "no_text"
	// TranslationStateNotTranslatable: a file, a typed payload or a removed
	// message.
	TranslationStateNotTranslatable TranslationState = "not_translatable"
	// TranslationStateUnsupportedLanguage: the provider has no pair from the
	// detected language to the target.
	TranslationStateUnsupportedLanguage TranslationState = "unsupported_language"
	// TranslationStatePending: queued or running; the result arrives as a
	// TranslationReadyV1 frame.
	TranslationStatePending TranslationState = "pending"
	// TranslationStateFailed: the provider failed or the result was refused;
	// reason says which.
	TranslationStateFailed TranslationState = "failed"
	// TranslationStateTranslationOff: the server switch is off or the
	// channel's policy is off.
	TranslationStateTranslationOff TranslationState = "translation_off"
	// TranslationStateRemoteNotAllowed: the provider's locality is not
	// allowed for this conversation (design §5.1).
	TranslationStateRemoteNotAllowed TranslationState = "remote_not_allowed"
	// TranslationStateRateLimited: a translation bucket is empty; retry
	// after retry_after_ms.
	TranslationStateRateLimited TranslationState = "rate_limited"
	// TranslationStateLimitReached: a hosted character cap is spent; retry
	// after retry_after_ms.
	TranslationStateLimitReached TranslationState = "limit_reached"
	// TranslationStateNotFound: the caller cannot read the message, or it
	// does not exist; one answer for all, which says nothing more.
	TranslationStateNotFound TranslationState = "not_found"
)

// Valid reports whether s is a recognized state.
func (s TranslationState) Valid() bool {
	switch s {
	case TranslationStateTranslated, TranslationStateSameLanguage, TranslationStateUncertain,
		TranslationStateNoText, TranslationStateNotTranslatable, TranslationStateUnsupportedLanguage,
		TranslationStatePending, TranslationStateFailed, TranslationStateTranslationOff,
		TranslationStateRemoteNotAllowed, TranslationStateRateLimited, TranslationStateLimitReached,
		TranslationStateNotFound:
		return true
	default:
		return false
	}
}

// TranslationReason says why an item failed (design §4.2, §2.3, §7). A
// client shows a reason it does not know as a generic failure, so the list
// may grow without a version bump.
type TranslationReason string

const (
	// TranslationReasonMarkupLost: a placeholder did not come back exactly
	// once; the translation was refused rather than shown broken.
	TranslationReasonMarkupLost TranslationReason = "markup_lost"
	// TranslationReasonProviderUnavailable: the circuit breaker is open.
	TranslationReasonProviderUnavailable TranslationReason = "provider_unavailable"
	// TranslationReasonProviderRedirect: the provider answered with a
	// redirect, which conchd never follows.
	TranslationReasonProviderRedirect TranslationReason = "provider_redirect"
	// TranslationReasonProviderTimeout: a provider call took longer than its
	// timeout.
	TranslationReasonProviderTimeout TranslationReason = "provider_timeout"
	// TranslationReasonProviderError: the provider answered with an error.
	TranslationReasonProviderError TranslationReason = "provider_error"
	// TranslationReasonQueueFull: the server's queue was full.
	TranslationReasonQueueFull TranslationReason = "queue_full"
)

// Valid reports whether r is a recognized reason.
func (r TranslationReason) Valid() bool {
	switch r {
	case TranslationReasonMarkupLost, TranslationReasonProviderUnavailable, TranslationReasonProviderRedirect,
		TranslationReasonProviderTimeout, TranslationReasonProviderError, TranslationReasonQueueFull:
		return true
	default:
		return false
	}
}

// TranslationLocality is the operator's declaration of where the provider
// runs (design §2.3, §5.1). conchd cannot verify it; the endpoint is always
// shown beside it.
type TranslationLocality string

const (
	// TranslationLocalitySelfHosted: run by this server's operator.
	TranslationLocalitySelfHosted TranslationLocality = "self_hosted"
	// TranslationLocalityHosted: a hosted service the operator chose.
	TranslationLocalityHosted TranslationLocality = "hosted"
)

// Valid reports whether l is a recognized locality.
func (l TranslationLocality) Valid() bool {
	switch l {
	case TranslationLocalitySelfHosted, TranslationLocalityHosted:
		return true
	default:
		return false
	}
}

// TranslationPartKind is the provenance of one part of a translation (design
// §4.2). Only text is provider output; every other kind but spoiler is the
// original span, verbatim.
type TranslationPartKind string

const (
	// TranslationPartText: provider output, rendered as plain text only: no
	// links, mentions, emoji or Markdown are parsed in it.
	TranslationPartText TranslationPartKind = "text"
	// TranslationPartLink, Mention, Emoji, Code and CodeBlock: the original
	// span, rendered as the original renders it.
	TranslationPartLink      TranslationPartKind = "link"
	TranslationPartMention   TranslationPartKind = "mention"
	TranslationPartEmoji     TranslationPartKind = "emoji"
	TranslationPartCode      TranslationPartKind = "code"
	TranslationPartCodeBlock TranslationPartKind = "code_block"
	// TranslationPartSpoiler: a spoiler's content, as its own parts, kept
	// hidden behind the same control as the original's.
	TranslationPartSpoiler TranslationPartKind = "spoiler"
)

// Valid reports whether k is a recognized part kind.
func (k TranslationPartKind) Valid() bool {
	switch k {
	case TranslationPartText, TranslationPartLink, TranslationPartMention, TranslationPartEmoji,
		TranslationPartCode, TranslationPartCodeBlock, TranslationPartSpoiler:
		return true
	default:
		return false
	}
}

// TranslationResetScope is what a reset covers: the whole server, one
// channel, or one DM conversation. The id spaces of the last two are
// separate, so the kind is named rather than inferred from an id.
type TranslationResetScope string

const (
	// TranslationResetServer: every translation the client holds.
	TranslationResetServer TranslationResetScope = "server"
	// TranslationResetChannel: the channel channel_id names.
	TranslationResetChannel TranslationResetScope = "channel"
	// TranslationResetDM: the DM conversation conversation_id names.
	TranslationResetDM TranslationResetScope = "dm"
)

// Valid reports whether s is a recognized scope.
func (s TranslationResetScope) Valid() bool {
	switch s {
	case TranslationResetServer, TranslationResetChannel, TranslationResetDM:
		return true
	default:
		return false
	}
}

// TranslationResetReason says why a reset was sent. A client resets the same
// way whatever the reason, so one it does not know is still a reset; after
// provider_changed it also shows the new disclosure before translating again.
type TranslationResetReason string

const (
	// TranslationResetProviderChanged: the provider or its endpoint changed;
	// every acknowledgement and opt-in stopped matching.
	TranslationResetProviderChanged TranslationResetReason = "provider_changed"
	// TranslationResetOff: the server switch turned off, or a channel's
	// policy turned off (or self_hosted_only under a hosted provider).
	TranslationResetOff TranslationResetReason = "off"
)

// Valid reports whether r is a recognized reset reason.
func (r TranslationResetReason) Valid() bool {
	switch r {
	case TranslationResetProviderChanged, TranslationResetOff:
		return true
	default:
		return false
	}
}

// TranslateMessagesRequestV1 is the body of both translate routes: which of
// the conversation's messages to translate, into what, and why.
type TranslateMessagesRequestV1 struct {
	// RequestID is chosen by the client and echoed on every item and frame
	// that answers this request (TranslationRequestIDPattern). Each session
	// keeps its own; see the matching rule in design §4.5.
	RequestID string `json:"request_id"`
	// Target is a language tag the provider lists (ValidLanguageTag).
	Target string `json:"target"`
	// MessageIDs are 1 to MaxTranslateBatch distinct, positive ids of the
	// route's conversation.
	MessageIDs []int64 `json:"message_ids"`
	// Mode is auto or explicit.
	Mode TranslationMode `json:"mode"`
	// Retry, explicit only, replaces a recorded transient failure with new,
	// charged work once its retry_after_ms has passed (design §7).
	Retry bool `json:"retry,omitempty"`
}

// Validate reports whether the request is well-formed.
func (r TranslateMessagesRequestV1) Validate() error {
	if !translationRequestIDRE.MatchString(r.RequestID) {
		return fmt.Errorf("schema: translate request_id must match %s", TranslationRequestIDPattern)
	}
	if !ValidLanguageTag(r.Target) {
		return fmt.Errorf("schema: translate target %q is not a language tag", r.Target)
	}
	if len(r.MessageIDs) == 0 || len(r.MessageIDs) > MaxTranslateBatch {
		return fmt.Errorf("schema: translate message_ids must hold 1 to %d ids, got %d", MaxTranslateBatch, len(r.MessageIDs))
	}
	seen := make(map[int64]bool, len(r.MessageIDs))
	for _, id := range r.MessageIDs {
		if !validJSONID(id) {
			return fmt.Errorf("schema: translate message id %d is not a positive id", id)
		}
		if seen[id] {
			return fmt.Errorf("schema: translate message id %d is listed twice", id)
		}
		seen[id] = true
	}
	if !r.Mode.Valid() {
		return fmt.Errorf("schema: translate mode %q is not one of auto, explicit", r.Mode)
	}
	if r.Retry && r.Mode != TranslationModeExplicit {
		return errors.New("schema: translate retry is for explicit requests only")
	}
	return nil
}

// TranslateMessagesResponseV1 is the immediate answer to a translate request:
// exactly one item per id asked for, cached results and pending for the rest,
// so it holds 1 to MaxTranslateBatch items with distinct message ids. Delivery
// never waits on the provider (design §7).
type TranslateMessagesResponseV1 struct {
	Translations []MessageTranslationV1 `json:"translations"`
}

// Validate reports whether the response is well-formed: 1 to
// MaxTranslateBatch valid items, one per message.
func (r TranslateMessagesResponseV1) Validate() error {
	if len(r.Translations) == 0 || len(r.Translations) > MaxTranslateBatch {
		return fmt.Errorf("schema: translate response must hold 1 to %d items, got %d", MaxTranslateBatch, len(r.Translations))
	}
	seen := make(map[int64]bool, len(r.Translations))
	for i, t := range r.Translations {
		if err := t.Validate(); err != nil {
			return fmt.Errorf("translations[%d]: %w", i, err)
		}
		if seen[t.MessageID] {
			return fmt.Errorf("schema: translate response answers message %d twice", t.MessageID)
		}
		seen[t.MessageID] = true
	}
	return nil
}

// TranslationProviderV1 is the provider an answer came from: its identity,
// the operator's declared locality, and the normalized endpoint text is sent
// to (design §2.3). A client that sees an id other than the one it knows
// resets (design §4.5).
type TranslationProviderV1 struct {
	ID       string              `json:"id"`
	Locality TranslationLocality `json:"locality"`
	Endpoint string              `json:"endpoint"`
}

// Validate reports whether the provider is well-formed.
func (p TranslationProviderV1) Validate() error {
	return validateTranslationProvider(p.ID, p.Locality, p.Endpoint)
}

// MessageTranslationV1 is one message's translation outcome: the per-item
// answer of a translate route and the body of a TranslationReadyV1 frame.
//
// Which conversation is said as MessageContext says it: channel_id for a
// channel message, conversation_id for a direct message, never both, so a
// channel id is never read as a conversation id (direct-messages §2).
//
// A client applies it only when request_id is its outstanding request for
// the message and kind, message_id, revision and target match; anything else
// is dropped (design §4.5). A not_found item carries no revision, so it
// matches on the rest.
type MessageTranslationV1 struct {
	// Kind says which id space MessageID is in. A channel message names its
	// ChannelID; a direct message its ConversationID.
	Kind           TranslationMessageKind `json:"kind"`
	ChannelID      int64                  `json:"channel_id,omitempty"`
	ConversationID int64                  `json:"conversation_id,omitempty"`
	MessageID      int64                  `json:"message_id"`
	// Revision is the message's COALESCE(edited_at, created_at) in Unix
	// milliseconds: the text this outcome is of. Absent on not_found, which
	// says nothing about the message, its edits included.
	Revision int64 `json:"revision,omitempty"`
	// Target is the language translated into, as requested.
	Target string `json:"target"`
	// RequestID echoes the request this item answers.
	RequestID string           `json:"request_id"`
	State     TranslationState `json:"state"`
	// SourceLang is the detected language: required on translated,
	// same_language and unsupported_language; never on a state reached
	// before detection (not_found, no_text, not_translatable,
	// translation_off, remote_not_allowed).
	SourceLang string `json:"source_lang,omitempty"`
	// Confidence is the detection's confidence in whole percent, 0–100,
	// only beside SourceLang.
	Confidence *int `json:"confidence,omitempty"`
	// Parts is the translation, on translated only, never flattened text
	// (design §4.2).
	Parts []TranslationPartV1 `json:"parts,omitempty"`
	// Reason says why, on failed only, where it is required.
	Reason TranslationReason `json:"reason,omitempty"`
	// Provider is where the outcome came from.
	Provider TranslationProviderV1 `json:"provider"`
	// RetryAfterMS is when new work may be asked for: required on
	// rate_limited and limit_reached, optional on pending and failed,
	// absent otherwise.
	RetryAfterMS int64 `json:"retry_after_ms,omitempty"`
}

// Validate reports whether the item is well-formed and its fields agree with
// its state.
func (t MessageTranslationV1) Validate() error {
	if !t.Kind.Valid() {
		return fmt.Errorf("schema: translation kind %q is not one of channel, dm", t.Kind)
	}
	switch {
	case t.Kind == TranslationMessageChannel && (!validJSONID(t.ChannelID) || t.ConversationID != 0):
		return errors.New("schema: a channel translation needs a positive channel_id and no conversation_id")
	case t.Kind == TranslationMessageDM && (!validJSONID(t.ConversationID) || t.ChannelID != 0):
		return errors.New("schema: a dm translation needs a positive conversation_id and no channel_id")
	}
	if !validJSONID(t.MessageID) {
		return errors.New("schema: translation message_id must be a positive id")
	}
	if !ValidLanguageTag(t.Target) {
		return fmt.Errorf("schema: translation target %q is not a language tag", t.Target)
	}
	if !translationRequestIDRE.MatchString(t.RequestID) {
		return fmt.Errorf("schema: translation request_id must match %s", TranslationRequestIDPattern)
	}
	if !t.State.Valid() {
		return fmt.Errorf("schema: translation state %q is not recognized", t.State)
	}
	if err := t.Provider.Validate(); err != nil {
		return err
	}

	if t.State == TranslationStateNotFound {
		if t.Revision != 0 {
			return errors.New("schema: a not_found translation carries no revision")
		}
	} else if !validJSONID(t.Revision) {
		return errors.New("schema: translation revision must be a positive millisecond time")
	}

	switch t.State {
	case TranslationStateTranslated, TranslationStateSameLanguage, TranslationStateUnsupportedLanguage:
		if t.SourceLang == "" {
			return fmt.Errorf("schema: a %s translation needs source_lang", t.State)
		}
	case TranslationStateNotFound, TranslationStateNoText, TranslationStateNotTranslatable,
		TranslationStateTranslationOff, TranslationStateRemoteNotAllowed:
		if t.SourceLang != "" || t.Confidence != nil {
			return fmt.Errorf("schema: a %s translation carries no detection", t.State)
		}
	}
	if t.SourceLang != "" && !ValidLanguageTag(t.SourceLang) {
		return fmt.Errorf("schema: translation source_lang %q is not a language tag", t.SourceLang)
	}
	if t.Confidence != nil {
		if t.SourceLang == "" {
			return errors.New("schema: translation confidence needs source_lang")
		}
		if *t.Confidence < 0 || *t.Confidence > 100 {
			return fmt.Errorf("schema: translation confidence must be 0 to 100, got %d", *t.Confidence)
		}
	}

	if t.State == TranslationStateTranslated {
		if len(t.Parts) == 0 {
			return errors.New("schema: a translated translation needs parts")
		}
		for i, p := range t.Parts {
			if err := p.Validate(); err != nil {
				return fmt.Errorf("parts[%d]: %w", i, err)
			}
		}
	} else if t.Parts != nil {
		return fmt.Errorf("schema: a %s translation carries no parts; only translated does", t.State)
	}

	if t.State == TranslationStateFailed {
		if !t.Reason.Valid() {
			return fmt.Errorf("schema: a failed translation needs a recognized reason, got %q", t.Reason)
		}
	} else if t.Reason != "" {
		return fmt.Errorf("schema: a %s translation carries no reason", t.State)
	}

	switch {
	case t.RetryAfterMS < 0 || t.RetryAfterMS > MaxTranslationRetryAfterMS:
		return fmt.Errorf("schema: translation retry_after_ms must be 0 to %d", int64(MaxTranslationRetryAfterMS))
	case t.State == TranslationStateRateLimited || t.State == TranslationStateLimitReached:
		if t.RetryAfterMS == 0 {
			return fmt.Errorf("schema: a %s translation needs retry_after_ms", t.State)
		}
	case t.State == TranslationStatePending || t.State == TranslationStateFailed:
	case t.RetryAfterMS != 0:
		return fmt.Errorf("schema: a %s translation carries no retry_after_ms", t.State)
	}
	return nil
}

// TranslationPartV1 is one part of a translation, by kind: text, or an
// original span (link, mention, emoji, code, code_block), each with text; or
// a spoiler, with parts of its own. Spoilers do not nest.
type TranslationPartV1 struct {
	Kind  TranslationPartKind        `json:"kind"`
	Text  string                     `json:"text,omitempty"`
	Parts []TranslationSpoilerPartV1 `json:"parts,omitempty"`
}

// Validate reports whether the part is well-formed.
func (p TranslationPartV1) Validate() error {
	if !p.Kind.Valid() {
		return fmt.Errorf("schema: translation part kind %q is not recognized", p.Kind)
	}
	if p.Kind != TranslationPartSpoiler {
		if p.Text == "" {
			return fmt.Errorf("schema: a %s part needs text", p.Kind)
		}
		if p.Parts != nil {
			return fmt.Errorf("schema: a %s part carries no parts", p.Kind)
		}
		return nil
	}
	if p.Text != "" {
		return errors.New("schema: a spoiler part carries no text; its content is in parts")
	}
	if len(p.Parts) == 0 {
		return errors.New("schema: a spoiler part needs parts")
	}
	for i, sp := range p.Parts {
		if err := sp.Validate(); err != nil {
			return fmt.Errorf("parts[%d]: %w", i, err)
		}
	}
	return nil
}

// TranslationSpoilerPartV1 is one part inside a spoiler: any kind but
// spoiler, with text.
type TranslationSpoilerPartV1 struct {
	Kind TranslationPartKind `json:"kind"`
	Text string              `json:"text"`
}

// Validate reports whether the part is well-formed.
func (p TranslationSpoilerPartV1) Validate() error {
	if !p.Kind.Valid() || p.Kind == TranslationPartSpoiler {
		return fmt.Errorf("schema: a spoiler's part kind %q is not one of text, link, mention, emoji, code, code_block", p.Kind)
	}
	if p.Text == "" {
		return fmt.Errorf("schema: a %s part needs text", p.Kind)
	}
	return nil
}

// TranslationPreferencesV1 is one person's translation preference, stored on
// the server so every client follows it (design §6.1): the answer to GET and
// the body of PUT /v1/translation/preferences, which replaces it whole.
// Guests have none.
type TranslationPreferencesV1 struct {
	// Target is the preferred reading language; empty until the person
	// confirms one.
	Target string `json:"target,omitempty"`
	// Auto is whether messages are translated automatically; off by default.
	Auto bool `json:"auto"`
	// NeverTranslate lists languages the person reads, which auto mode
	// leaves as written. At most MaxTranslationNeverTranslate distinct tags.
	NeverTranslate []string `json:"never_translate,omitempty"`
	// DisclosureAckProviderID is the provider_id whose disclosure the person
	// accepted (design §5.2). The server stores only the current provider's
	// id; any other matches nothing.
	DisclosureAckProviderID string `json:"disclosure_ack_provider_id,omitempty"`
	// HostedOptInProviderID is the hosted provider_id the person allowed to
	// translate their private conversations, if any.
	HostedOptInProviderID string `json:"hosted_opt_in_provider_id,omitempty"`
}

// DefaultTranslationPreferences is what a person has before they write any:
// no language, auto off, nothing acknowledged.
func DefaultTranslationPreferences() TranslationPreferencesV1 {
	return TranslationPreferencesV1{}
}

// Validate reports whether the preference is well-formed.
func (p TranslationPreferencesV1) Validate() error {
	if p.Target != "" && !ValidLanguageTag(p.Target) {
		return fmt.Errorf("schema: translation preferences target %q is not a language tag", p.Target)
	}
	if p.Auto && p.Target == "" {
		return errors.New("schema: translation preferences auto needs a target")
	}
	if len(p.NeverTranslate) > MaxTranslationNeverTranslate {
		return fmt.Errorf("schema: translation preferences never_translate holds at most %d languages", MaxTranslationNeverTranslate)
	}
	if err := validateLanguageTags(p.NeverTranslate, "translation preferences never_translate"); err != nil {
		return err
	}
	for _, id := range []string{p.DisclosureAckProviderID, p.HostedOptInProviderID} {
		if len(id) > MaxTranslationProviderIDBytes {
			return fmt.Errorf("schema: translation preferences provider ids are at most %d bytes", MaxTranslationProviderIDBytes)
		}
	}
	return nil
}

// TranslationLanguageV1 is one source language the provider translates from
// and the targets it reaches from it (design §2.3: targets are per source).
// Names come from the client's own locale (Intl.DisplayNames), not the wire.
type TranslationLanguageV1 struct {
	Code    string   `json:"code"`
	Targets []string `json:"targets"`
}

// Validate reports whether the language is well-formed.
func (l TranslationLanguageV1) Validate() error {
	if !ValidLanguageTag(l.Code) {
		return fmt.Errorf("schema: translation language code %q is not a language tag", l.Code)
	}
	if len(l.Targets) == 0 || len(l.Targets) > MaxTranslationLanguages {
		return fmt.Errorf("schema: translation language %s must list 1 to %d targets", l.Code, MaxTranslationLanguages)
	}
	return validateLanguageTags(l.Targets, "translation language "+l.Code+" targets")
}

// TranslationSettingsV1 is the server's translation settings: the answer to
// GET and PUT /v1/translation/settings. Members read it (the disclosure sheet
// and Settings → Language and translation show it); only
// change_server_settings holders change its switches, with
// PutTranslationSettingsRequestV1. The provider itself is configured by flags,
// and the API key is never returned. With no provider the route is 404.
type TranslationSettingsV1 struct {
	// Enabled is the server switch; off denies everything (design §5.1).
	Enabled    bool   `json:"enabled"`
	ProviderID string `json:"provider_id"`
	// ProviderEpoch counts the server's provider changes (issue #2836, design
	// §4.5): it moves on, persisted, in the same step as a provider change
	// deletes the old provider's consents and cache rows, and is never
	// reused. A client remembers it and, on every socket hello, re-reads
	// these settings: an epoch it does not remember means a provider change
	// happened while it was away (A to B and back to A included), and it
	// resets as for a provider_changed frame. Absent (0) only from a server
	// older than T2; a server with a provider always sends one, from 1.
	ProviderEpoch int64               `json:"provider_epoch,omitempty"`
	Locality      TranslationLocality `json:"locality"`
	// Endpoint is the normalized endpoint (scheme, host, port, path) text is
	// sent to, shown in full.
	Endpoint string `json:"endpoint"`
	// ProviderRetention is the operator's statement of what the provider
	// keeps, shown verbatim; required before a hosted provider is enabled.
	ProviderRetention string `json:"provider_retention,omitempty"`
	// Languages is the provider's pairs, by source; empty while unknown.
	Languages []TranslationLanguageV1 `json:"languages,omitempty"`
	// HostedPrivate is whether private channels and DMs may reach a hosted
	// provider at all (each person must still opt in).
	HostedPrivate bool `json:"hosted_private"`
	// HostedUserDailyChars and HostedServerMonthlyChars are the hosted
	// character caps a member is shown (design §7); absent (0) means no cap
	// or a self-hosted provider.
	HostedUserDailyChars     int64 `json:"hosted_user_daily_chars,omitempty"`
	HostedServerMonthlyChars int64 `json:"hosted_server_monthly_chars,omitempty"`
}

// Validate reports whether the settings are well-formed.
func (s TranslationSettingsV1) Validate() error {
	if err := validateTranslationProvider(s.ProviderID, s.Locality, s.Endpoint); err != nil {
		return err
	}
	if len(s.ProviderRetention) > MaxTranslationProviderRetentionBytes {
		return fmt.Errorf("schema: translation provider_retention is at most %d bytes", MaxTranslationProviderRetentionBytes)
	}
	if s.Enabled && s.Locality == TranslationLocalityHosted && strings.TrimSpace(s.ProviderRetention) == "" {
		return errors.New("schema: an enabled hosted provider needs provider_retention")
	}
	if len(s.Languages) > MaxTranslationLanguages {
		return fmt.Errorf("schema: translation languages holds at most %d sources", MaxTranslationLanguages)
	}
	seen := make(map[string]bool, len(s.Languages))
	for i, l := range s.Languages {
		if err := l.Validate(); err != nil {
			return fmt.Errorf("languages[%d]: %w", i, err)
		}
		if seen[l.Code] {
			return fmt.Errorf("schema: translation language %s is listed twice", l.Code)
		}
		seen[l.Code] = true
	}
	if s.ProviderEpoch < 0 || s.ProviderEpoch > MaxTranslationChars {
		return fmt.Errorf("schema: translation provider_epoch must be 0 to %d", int64(MaxTranslationChars))
	}
	for _, c := range []int64{s.HostedUserDailyChars, s.HostedServerMonthlyChars} {
		if c < 0 || c > MaxTranslationChars {
			return fmt.Errorf("schema: translation character caps must be 0 to %d", int64(MaxTranslationChars))
		}
	}
	return nil
}

// PutTranslationSettingsRequestV1 is the body of PUT /v1/translation/settings
// (change_server_settings, audited as a setting): the operator's two
// switches, both replaced. The answer is the TranslationSettingsV1 now.
//
// Both keys are required, as the TypeScript type says: decoding refuses a
// body that omits either, sets it to null, or names a key this version does
// not have, so "{}" is never read as both switches off and a later switch is
// never dropped unseen.
type PutTranslationSettingsRequestV1 struct {
	Enabled       bool `json:"enabled"`
	HostedPrivate bool `json:"hosted_private"`
}

// UnmarshalJSON decodes the request, refusing a missing, null or unknown key.
func (r *PutTranslationSettingsRequestV1) UnmarshalJSON(data []byte) error {
	var raw struct {
		Enabled       *bool `json:"enabled"`
		HostedPrivate *bool `json:"hosted_private"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil {
		return fmt.Errorf("schema: put translation settings: %w", err)
	}
	if raw.Enabled == nil || raw.HostedPrivate == nil {
		return errors.New("schema: put translation settings needs both enabled and hosted_private")
	}
	*r = PutTranslationSettingsRequestV1{Enabled: *raw.Enabled, HostedPrivate: *raw.HostedPrivate}
	return nil
}

// Validate reports whether the request is well-formed; any pair of switches
// is, and their presence is checked when the body is decoded.
func (r PutTranslationSettingsRequestV1) Validate() error {
	return nil
}

// TranslationReadyV1 is the per-person socket frame that carries one finished
// translation, with its request's request_id, to the requesting person's
// sessions only. Each waiting request gets its own frame. Before sending, the
// server re-checks the reader's access, consent and policy; a reader who
// fails any of them gets nothing.
type TranslationReadyV1 struct {
	// Schema is the frame discriminator; always TranslationReadySchemaV1.
	Schema      string               `json:"schema"`
	Translation MessageTranslationV1 `json:"translation"`
}

// Validate reports whether the frame is well-formed: a valid translation
// that is not pending or not_found (neither is a completion).
func (f TranslationReadyV1) Validate() error {
	if f.Schema != TranslationReadySchemaV1 {
		return fmt.Errorf("schema: translation ready schema must be %q, got %q", TranslationReadySchemaV1, f.Schema)
	}
	if err := f.Translation.Validate(); err != nil {
		return err
	}
	if f.Translation.State == TranslationStatePending || f.Translation.State == TranslationStateNotFound {
		return fmt.Errorf("schema: a translation ready frame does not carry a %s translation", f.Translation.State)
	}
	return nil
}

// TranslationResetV1 is the per-person socket frame that tells a client to
// drop every pending request and displayed translation in scope and show the
// originals (design §4.5). A channel scope names its channel_id, a DM scope
// its conversation_id, and the server scope neither.
type TranslationResetV1 struct {
	// Schema is the frame discriminator; always TranslationResetSchemaV1.
	Schema         string                 `json:"schema"`
	Scope          TranslationResetScope  `json:"scope"`
	ChannelID      int64                  `json:"channel_id,omitempty"`
	ConversationID int64                  `json:"conversation_id,omitempty"`
	Reason         TranslationResetReason `json:"reason"`
	// ProviderEpoch is the server's provider epoch after the change
	// (TranslationSettingsV1.ProviderEpoch), on a server-scope
	// provider_changed reset; absent otherwise. The client remembers it.
	ProviderEpoch int64 `json:"provider_epoch,omitempty"`
}

// Validate reports whether the frame is well-formed. An unrecognized reason
// is refused here, by the server that writes it; a client resets anyway.
func (f TranslationResetV1) Validate() error {
	if f.Schema != TranslationResetSchemaV1 {
		return fmt.Errorf("schema: translation reset schema must be %q, got %q", TranslationResetSchemaV1, f.Schema)
	}
	switch f.Scope {
	case TranslationResetServer:
		if f.ChannelID != 0 || f.ConversationID != 0 {
			return errors.New("schema: a server translation reset carries no channel_id or conversation_id")
		}
	case TranslationResetChannel:
		if !validJSONID(f.ChannelID) || f.ConversationID != 0 {
			return errors.New("schema: a channel translation reset needs a positive channel_id and no conversation_id")
		}
	case TranslationResetDM:
		if !validJSONID(f.ConversationID) || f.ChannelID != 0 {
			return errors.New("schema: a dm translation reset needs a positive conversation_id and no channel_id")
		}
	default:
		return fmt.Errorf("schema: translation reset scope %q is not one of server, channel, dm", f.Scope)
	}
	if !f.Reason.Valid() {
		return fmt.Errorf("schema: translation reset reason %q is not recognized", f.Reason)
	}
	if f.ProviderEpoch != 0 && (f.Scope != TranslationResetServer || f.Reason != TranslationResetProviderChanged) {
		return errors.New("schema: only a server provider_changed translation reset carries provider_epoch")
	}
	if f.ProviderEpoch < 0 || f.ProviderEpoch > MaxTranslationChars {
		return fmt.Errorf("schema: translation reset provider_epoch must be 0 to %d", int64(MaxTranslationChars))
	}
	return nil
}

// validateTranslationProvider checks a provider's identity, locality and
// endpoint, shared by TranslationProviderV1 and TranslationSettingsV1. The
// endpoint is normalized (design §2.3): http or https, a host, no user
// information, query or fragment, so nothing secret is ever shown in it; a
// hosted provider is https only.
func validateTranslationProvider(id string, locality TranslationLocality, endpoint string) error {
	if id == "" || len(id) > MaxTranslationProviderIDBytes {
		return fmt.Errorf("schema: translation provider id must be 1 to %d bytes", MaxTranslationProviderIDBytes)
	}
	if !locality.Valid() {
		return fmt.Errorf("schema: translation locality %q is not one of self_hosted, hosted", locality)
	}
	if endpoint == "" || len(endpoint) > MaxTranslationEndpointBytes {
		return fmt.Errorf("schema: translation endpoint must be 1 to %d bytes", MaxTranslationEndpointBytes)
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return fmt.Errorf("schema: translation endpoint is not a URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("schema: translation endpoint must be http or https")
	}
	if u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("schema: translation endpoint must be scheme, host, port and path only")
	}
	if locality == TranslationLocalityHosted && u.Scheme != "https" {
		return errors.New("schema: a hosted translation endpoint must be https")
	}
	return nil
}

// validateLanguageTags checks a list of distinct language tags.
func validateLanguageTags(tags []string, what string) error {
	for i, tag := range tags {
		if !ValidLanguageTag(tag) {
			return fmt.Errorf("schema: %s %q is not a language tag", what, tag)
		}
		if slices.Contains(tags[:i], tag) {
			return fmt.Errorf("schema: %s lists %s twice", what, tag)
		}
	}
	return nil
}

// validJSONID reports whether id is a positive integer JavaScript holds
// exactly.
func validJSONID(id int64) bool {
	return id > 0 && id <= 1<<53-1
}
