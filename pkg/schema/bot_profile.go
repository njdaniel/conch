package schema

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Server chatbots (issue #2924, slice SB1 of epic #2915; ADR-023,
// docs/design/server-chatbots.md §2.1, §2.2 and §2.5). Everything here is
// additive: new types, vocabularies, constants, error codes and audit
// actions, and two optional fields on published requests (in_reply_to and
// bot_revision on PostMessageRequestV2, bot_revision on CreateRunRequestV1).
// No published type changes meaning.
//
// A bot is an agent principal with a bot profile. The profile is what members
// are told about where their messages go (the disclosure) and what the server
// enforces the profiled-bot contract against (design §2.2). Routes (built by
// SB2 and SB3):
//
//	PUT  /v1/principals/{id}/bot-profile   PutBotProfileRequestV1 → BotProfileV1
//	GET  /v1/principals/{id}/bot-profile   BotProfileV1
//	GET  /v1/bots/{id}                     BotProfileV1 (the public disclosure)
//	GET  /v1/bots/me                       BotsMeResponseV1
//	GET, PUT /v1/channels/{c}/bot-policy   ChannelBotPolicyV1; PutChannelBotPolicyRequestV1 → PutChannelBotPolicyResponseV1
//	GET  /v2/channels/{c}/messages/{trigger_id}/context   MessageContextV1
//
// Polling and acknowledging interventions answer a profiled bot with
// BotInterventionV1, the cancel-only projection, instead of InterventionV1.

// BotProfileSchemaV1 names a bot profile document.
const BotProfileSchemaV1 = "conch.bot_profile.v1"

const (
	// MaxBotPersonaLength bounds a profile's persona, in characters (design
	// §2.1: 500 runes).
	MaxBotPersonaLength = 500
	// MaxBotRetentionLength bounds a profile's provider_retention statement,
	// in characters (design §2.1: 1000 runes).
	MaxBotRetentionLength = 1000
	// MaxBotModelLength bounds a profile's model name, in characters (design
	// §2.1: 128 runes).
	MaxBotModelLength = 128
	// MaxBotContextMessages is the most context messages a profile may ask
	// for, and so the most one MessageContextV1 holds besides its trigger
	// (design §2.1: 0–50).
	MaxBotContextMessages = 50
	// DefaultBotContextMessages is context_messages when a request omits it
	// (design §2.1).
	DefaultBotContextMessages = 20
	// DefaultBotContextMaxAgeSeconds is context_max_age_seconds when a
	// request omits it (design §2.1: 24 h).
	DefaultBotContextMaxAgeSeconds = 86400
	// MaxBotContextMaxAgeSeconds bounds context_max_age_seconds: 30 days.
	// The design gives only the default; this bound is SB1's, so a typo
	// cannot open a bot to a channel's whole history.
	MaxBotContextMaxAgeSeconds = 30 * 86400
	// MaxBotEndpointBytes bounds a provider endpoint, in its normalized form.
	// It is the translation bound: both are the same kind of disclosed URL.
	MaxBotEndpointBytes = MaxTranslationEndpointBytes
	// MaxBotProviderIDBytes bounds a provider_id; it matches
	// BotProviderIDPattern.
	MaxBotProviderIDBytes = 128
	// BotProviderIDPattern is the form of a provider_id: 1 to
	// MaxBotProviderIDBytes characters of [A-Za-z0-9_-]. BotProviderID
	// writes one ("bp-" and 32 lowercase hex digits); the pattern is wider so
	// a later derivation is an addition.
	BotProviderIDPattern = `^[A-Za-z0-9_-]{1,128}$`
)

var botProviderIDRE = regexp.MustCompile(BotProviderIDPattern)

// Error codes of the profiled-bot contract (TM T13), additive on Error. Each
// denial is audited with the same reason.
const (
	// ErrorCodeBotDisabled: the bot's profile is disabled (HTTP 403). Every
	// read and post is refused, end_session included.
	ErrorCodeBotDisabled = "bot_disabled"
	// ErrorCodeBotPolicyOff: the channel's bot policy is off (HTTP 403).
	ErrorCodeBotPolicyOff = "bot_policy_off"
	// ErrorCodeBotPolicySelfHostedOnly: the channel admits only self-hosted
	// bots and this one is hosted (HTTP 403).
	ErrorCodeBotPolicySelfHostedOnly = "bot_policy_self_hosted_only"
	// ErrorCodeBotHostedNotOptedIn: a hosted bot, and the channel's
	// hosted_opt_ins does not hold it with its current provider_id (HTTP 403).
	ErrorCodeBotHostedNotOptedIn = "bot_hosted_not_opted_in"
	// ErrorCodeBotHostedPrivateOff: a hosted bot in a private scope, and the
	// operator switch --bots-hosted-private is off (HTTP 403).
	ErrorCodeBotHostedPrivateOff = "bot_hosted_private_off"
	// ErrorCodeBotHostedUnavailable: hosted delivery is closed on this server
	// (HTTP 403); until SB10 it always is.
	ErrorCodeBotHostedUnavailable = "bot_hosted_unavailable"
	// ErrorCodeBotRoute: the route or tool is not open to a profiled bot
	// (HTTP 403), by the disposition table of design §2.2(1).
	ErrorCodeBotRoute = "bot_route"
	// ErrorCodeBotNotInvoked: the trigger no longer passes the frame gate
	// (HTTP 409).
	ErrorCodeBotNotInvoked = "bot_not_invoked"
	// ErrorCodeBotInvokerGone: the trigger's author has left the channel or
	// is disabled (HTTP 409).
	ErrorCodeBotInvokerGone = "bot_invoker_gone"
	// ErrorCodeBotProfileChanged: the request's revision or bot_revision is
	// not the profile's current revision (HTTP 409).
	ErrorCodeBotProfileChanged = "bot_profile_changed"
	// ErrorCodeBotAlreadyReplied: the bot already posted a reply or started a
	// run for this trigger (HTTP 409).
	ErrorCodeBotAlreadyReplied = "bot_already_replied"
	// ErrorCodeBotAudience: the reply's audience would not be a subset of
	// the trigger's readers (HTTP 409).
	ErrorCodeBotAudience = "bot_audience"
	// ErrorCodeBotManifestPolicy: a profile or manifest write would break the
	// store rules of design §2.1 (HTTP 400).
	ErrorCodeBotManifestPolicy = "bot_manifest_policy"
)

// Audit actions of bot administration (design §2.1, §2.5; TM T13). A profile
// write names the fields it changed, never the persona text.
const (
	// AuditActionBotProfileCreated records the first write of a profile.
	AuditActionBotProfileCreated = "bot_profile_created"
	// AuditActionBotProfileReplaced records a later write of a profile.
	AuditActionBotProfileReplaced = "bot_profile_replaced"
	// AuditActionBotProfileDisabled records a write that set enabled to
	// false on an enabled profile.
	AuditActionBotProfileDisabled = "bot_profile_disabled"
	// AuditActionBotChannelPolicyChanged records a change to a channel's bot
	// policy, always_on or hosted opt-ins.
	AuditActionBotChannelPolicyChanged = "bot_channel_policy_changed"
)

// BotProviderAdapter is the wire protocol a bot's worker speaks to its model
// provider (design §2.3). A client shows a value it does not know by its
// name, so a later adapter is an addition.
type BotProviderAdapter string

const (
	// BotAdapterOllama: Ollama's /api/chat.
	BotAdapterOllama BotProviderAdapter = "ollama"
	// BotAdapterOpenAICompatible: an OpenAI-compatible /v1/chat/completions.
	BotAdapterOpenAICompatible BotProviderAdapter = "openai_compatible"
	// BotAdapterAnthropic: Anthropic's /v1/messages.
	BotAdapterAnthropic BotProviderAdapter = "anthropic"
	// BotAdapterGemini: Gemini's generateContent.
	BotAdapterGemini BotProviderAdapter = "gemini"
)

// Valid reports whether a is a recognized adapter.
func (a BotProviderAdapter) Valid() bool {
	switch a {
	case BotAdapterOllama, BotAdapterOpenAICompatible, BotAdapterAnthropic, BotAdapterGemini:
		return true
	default:
		return false
	}
}

// BotProviderLocality is the operator's declaration of where a bot's provider
// runs (design §2.1). conchd cannot verify it; the endpoint is always shown
// beside it, and a hosted one must be https.
type BotProviderLocality string

const (
	// BotLocalitySelfHosted: run by this server's operator.
	BotLocalitySelfHosted BotProviderLocality = "self_hosted"
	// BotLocalityHosted: a hosted service the operator chose; it needs a
	// retention statement and, per channel, an opt-in (design §2.5).
	BotLocalityHosted BotProviderLocality = "hosted"
)

// Valid reports whether l is a recognized locality.
func (l BotProviderLocality) Valid() bool {
	switch l {
	case BotLocalitySelfHosted, BotLocalityHosted:
		return true
	default:
		return false
	}
}

// BotTrigger is what invokes a bot (design §2.2(2), Decision N7).
type BotTrigger string

const (
	// BotTriggerMentionOrReply: a channel-wide message that mentions the
	// bot, or a reply in a thread whose root does. The default.
	BotTriggerMentionOrReply BotTrigger = "mention_or_reply"
	// BotTriggerAll: every channel-wide message, but only in a channel whose
	// policy sets always_on; elsewhere it acts as mention_or_reply.
	BotTriggerAll BotTrigger = "all"
)

// Valid reports whether t is a recognized trigger.
func (t BotTrigger) Valid() bool {
	switch t {
	case BotTriggerMentionOrReply, BotTriggerAll:
		return true
	default:
		return false
	}
}

// BotMemory is what a bot keeps between triggers (design §2.3). Phase 1 has
// one value: nothing; context is re-read for every trigger.
type BotMemory string

const (
	// BotMemoryNone: the worker keeps no message content.
	BotMemoryNone BotMemory = "none"
)

// Valid reports whether m is a recognized memory mode.
func (m BotMemory) Valid() bool {
	switch m {
	case BotMemoryNone:
		return true
	default:
		return false
	}
}

// NormalizeBotEndpoint returns a provider endpoint in the one form its
// identity is computed from and members are shown (design §2.1): a lower-case
// http or https scheme and host, the port only when it is not the scheme's
// default, and the path, "/" when empty. User information, a query or a
// fragment is refused, so no key can ride in the URL. So are an IPv6 zone
// identifier, a malformed host and a port outside 1 to 65535, so that every
// endpoint accepted normalizes to itself.
//
// These are the rules of internal/server/translate.NormalizeEndpoint,
// reimplemented here because that package imports this one, with one
// deliberate difference: an empty fragment (a bare "#") is refused here and
// accepted there until issue #2962 fixes translate.
// bot_profile_endpoint_test.go checks the two agree on every other case.
func NormalizeBotEndpoint(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New("schema: bot provider_endpoint is not a URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", errors.New("schema: bot provider_endpoint must be http or https")
	}
	// A bare "#" leaves Fragment empty, so any "#" at all is refused: in a
	// URL it can only start a fragment. (translate.NormalizeEndpoint still
	// accepts a bare "#"; issue #2962.)
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || u.Opaque != "" {
		return "", errors.New("schema: bot provider_endpoint must be scheme, host, port and path only")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", errors.New("schema: bot provider_endpoint has no host")
	}
	// An IPv6 zone identifier ("[fe80::1%25eth0]") is refused: Hostname
	// unescapes it, so the authority rebuilt below would not parse again,
	// and a zone names an interface of one machine, not a destination
	// members can be shown.
	if strings.Contains(host, "%") {
		return "", errors.New("schema: bot provider_endpoint must not carry an IPv6 zone identifier")
	}
	// A bracketed host must be one well-formed IPv6 literal, and no bracket
	// may survive into the host ("http://[[]/" has host "["): otherwise the
	// authority rebuilt below would not parse again.
	if strings.ContainsAny(host, "[]") {
		return "", errors.New("schema: bot provider_endpoint host is malformed")
	}
	if strings.HasPrefix(u.Host, "[") || strings.Contains(host, ":") {
		if a, err := netip.ParseAddr(host); err != nil || !a.Is6() {
			return "", errors.New("schema: bot provider_endpoint has a malformed IPv6 literal")
		}
	}
	port := u.Port()
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return "", errors.New("schema: bot provider_endpoint port must be 1 to 65535")
		}
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	if port != "" {
		hostport = net.JoinHostPort(host, port)
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	out := scheme + "://" + hostport + path
	if len(out) > MaxBotEndpointBytes {
		return "", fmt.Errorf("schema: bot provider_endpoint is longer than %d bytes", MaxBotEndpointBytes)
	}
	return out, nil
}

// BotProviderID is a bot provider's identity (design §2.1, §2.3): a hash of
// the adapter, the declared locality and the normalized endpoint, so the
// server and a worker derive the same id from the same declaration. The key
// and the model are not part of it. A change to any part is a new provider,
// which voids every hosted opt-in of the bot (design §2.5).
func BotProviderID(adapter BotProviderAdapter, locality BotProviderLocality, normalizedEndpoint string) string {
	sum := sha256.Sum256([]byte(string(adapter) + "\x00" + string(locality) + "\x00" + normalizedEndpoint))
	return "bp-" + hex.EncodeToString(sum[:16])
}

// ValidBotProviderID reports whether id has the form BotProviderIDPattern
// describes.
func ValidBotProviderID(id string) bool {
	return botProviderIDRE.MatchString(id)
}

// BotProfileV1 is one agent principal's bot profile, as stored: the answer to
// GET and PUT /v1/principals/{id}/bot-profile and GET /v1/bots/{id}, and the
// profile in GET /v1/bots/me. It is flat (design §2.1). provider_id,
// disclosure_version and revision are the server's; a request carries none of
// them.
type BotProfileV1 struct {
	// Schema is the document discriminator; always BotProfileSchemaV1.
	Schema string `json:"schema"`
	// PrincipalID references the agent principal the profile belongs to.
	PrincipalID int64 `json:"principal_id"`
	// Enabled false refuses the bot every read and post, with bot_disabled.
	Enabled bool `json:"enabled"`
	// Persona is shown to members; it is not the system prompt. Empty when
	// the operator gave none.
	Persona          string              `json:"persona"`
	ProviderAdapter  BotProviderAdapter  `json:"provider_adapter"`
	ProviderEndpoint string              `json:"provider_endpoint"`
	ProviderLocality BotProviderLocality `json:"provider_locality"`
	// ProviderRetention is the operator's statement of what the provider
	// keeps: present exactly when the locality is hosted.
	ProviderRetention string `json:"provider_retention,omitempty"`
	Model             string `json:"model"`
	// ProviderID is BotProviderID of the adapter, locality and endpoint.
	ProviderID string `json:"provider_id"`
	// DisclosureVersion counts changes to what members are told: persona,
	// adapter, endpoint, locality, retention or model. From 1.
	DisclosureVersion int64 `json:"disclosure_version"`
	// Revision counts every write of the profile. A worker's context fetch,
	// post and run carry it, and a stale one is bot_profile_changed. From 1,
	// and never below DisclosureVersion.
	Revision             int64      `json:"revision"`
	Trigger              BotTrigger `json:"trigger"`
	ReplyToAgents        bool       `json:"reply_to_agents"`
	ContextMessages      int        `json:"context_messages"`
	ContextMaxAgeSeconds int64      `json:"context_max_age_seconds"`
	Memory               BotMemory  `json:"memory"`
	CreatedAt            Timestamp  `json:"created_at"`
	UpdatedAt            Timestamp  `json:"updated_at"`
}

// Validate reports whether the profile is well-formed: every rule of design
// §2.1, with the endpoint already in its normalized form and provider_id the
// one BotProviderID derives from it.
func (p BotProfileV1) Validate() error {
	if p.Schema != BotProfileSchemaV1 {
		return fmt.Errorf("schema: bot profile schema must be %q, got %q", BotProfileSchemaV1, p.Schema)
	}
	if !validJSONID(p.PrincipalID) {
		return errors.New("schema: bot profile principal_id must be a positive id")
	}
	normalized, err := validateBotDeclaration(p.Persona, p.ProviderAdapter, p.ProviderEndpoint, p.ProviderLocality, p.ProviderRetention, p.Model)
	if err != nil {
		return err
	}
	if normalized != p.ProviderEndpoint {
		return errors.New("schema: bot profile provider_endpoint must be in its normalized form")
	}
	if p.ProviderID != BotProviderID(p.ProviderAdapter, p.ProviderLocality, p.ProviderEndpoint) {
		return errors.New("schema: bot profile provider_id is not the one its adapter, locality and endpoint derive")
	}
	if p.DisclosureVersion < 1 || p.DisclosureVersion > MaxTranslationChars {
		return errors.New("schema: bot profile disclosure_version must be a positive count")
	}
	if p.Revision < p.DisclosureVersion || p.Revision > MaxTranslationChars {
		return errors.New("schema: bot profile revision must be a positive count, at least disclosure_version")
	}
	if !p.Trigger.Valid() {
		return fmt.Errorf("schema: bot profile trigger %q is not one of mention_or_reply, all", p.Trigger)
	}
	if err := validateBotContext(p.ContextMessages, p.ContextMaxAgeSeconds); err != nil {
		return err
	}
	if !p.Memory.Valid() {
		return fmt.Errorf("schema: bot profile memory %q is not none", p.Memory)
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		return errors.New("schema: bot profile needs created_at and updated_at")
	}
	if p.UpdatedAt.Time().Before(p.CreatedAt.Time()) {
		return errors.New("schema: bot profile updated_at is before created_at")
	}
	return nil
}

// PutBotProfileRequestV1 is the body of PUT /v1/principals/{id}/bot-profile
// (manage_members, with recent re-auth): a full replacement, never a merge.
// The principal comes from the URL; the schema name, provider_id,
// disclosure_version, revision and timestamps come from the server, and the
// type has no field for them.
//
// enabled is required: decoding refuses a body that omits it or sets it to
// null, so a replacement that forgets it cannot re-enable a disabled bot.
// Every other omitted field takes its default (Normalized): trigger
// mention_or_reply, reply_to_agents false, context_messages
// DefaultBotContextMessages, context_max_age_seconds
// DefaultBotContextMaxAgeSeconds, memory none. Unknown keys are ignored, as on
// every request.
type PutBotProfileRequestV1 struct {
	Enabled           bool                `json:"enabled"`
	Persona           string              `json:"persona,omitempty"`
	ProviderAdapter   BotProviderAdapter  `json:"provider_adapter"`
	ProviderEndpoint  string              `json:"provider_endpoint"`
	ProviderLocality  BotProviderLocality `json:"provider_locality"`
	ProviderRetention string              `json:"provider_retention,omitempty"`
	Model             string              `json:"model"`
	// Trigger is empty (omitted) for the default, mention_or_reply.
	Trigger       BotTrigger `json:"trigger,omitempty"`
	ReplyToAgents bool       `json:"reply_to_agents,omitempty"`
	// ContextMessages is nil (omitted) for the default; 0 is a request for
	// the trigger alone.
	ContextMessages *int `json:"context_messages,omitempty"`
	// ContextMaxAgeSeconds is nil (omitted) for the default.
	ContextMaxAgeSeconds *int64 `json:"context_max_age_seconds,omitempty"`
	// Memory is empty (omitted) for the default, none.
	Memory BotMemory `json:"memory,omitempty"`
}

// UnmarshalJSON decodes the request, refusing a missing or null enabled.
// Unknown keys are ignored.
func (r *PutBotProfileRequestV1) UnmarshalJSON(data []byte) error {
	var probe struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return fmt.Errorf("schema: put bot profile: %w", err)
	}
	if probe.Enabled == nil {
		return errors.New("schema: put bot profile needs enabled")
	}
	type plain PutBotProfileRequestV1
	var out plain
	if err := json.Unmarshal(data, &out); err != nil {
		return fmt.Errorf("schema: put bot profile: %w", err)
	}
	*r = PutBotProfileRequestV1(out)
	return nil
}

// Validate reports whether the request is well-formed: every caller-supplied
// rule of design §2.1. The endpoint may be in any form NormalizeBotEndpoint
// accepts; the server stores the normalized one.
func (r PutBotProfileRequestV1) Validate() error {
	if _, err := validateBotDeclaration(r.Persona, r.ProviderAdapter, r.ProviderEndpoint, r.ProviderLocality, r.ProviderRetention, r.Model); err != nil {
		return err
	}
	if r.Trigger != "" && !r.Trigger.Valid() {
		return fmt.Errorf("schema: bot profile trigger %q is not one of mention_or_reply, all", r.Trigger)
	}
	messages, maxAge := DefaultBotContextMessages, int64(DefaultBotContextMaxAgeSeconds)
	if r.ContextMessages != nil {
		messages = *r.ContextMessages
	}
	if r.ContextMaxAgeSeconds != nil {
		maxAge = *r.ContextMaxAgeSeconds
	}
	if err := validateBotContext(messages, maxAge); err != nil {
		return err
	}
	if r.Memory != "" && !r.Memory.Valid() {
		return fmt.Errorf("schema: bot profile memory %q is not none", r.Memory)
	}
	return nil
}

// Normalized validates the request and returns it with every default filled
// in and the endpoint normalized: the values the server stores.
func (r PutBotProfileRequestV1) Normalized() (PutBotProfileRequestV1, error) {
	if err := r.Validate(); err != nil {
		return PutBotProfileRequestV1{}, err
	}
	endpoint, err := NormalizeBotEndpoint(r.ProviderEndpoint)
	if err != nil {
		return PutBotProfileRequestV1{}, err
	}
	out := r
	out.ProviderEndpoint = endpoint
	if out.Trigger == "" {
		out.Trigger = BotTriggerMentionOrReply
	}
	if out.Memory == "" {
		out.Memory = BotMemoryNone
	}
	if out.ContextMessages == nil {
		n := DefaultBotContextMessages
		out.ContextMessages = &n
	} else {
		n := *out.ContextMessages
		out.ContextMessages = &n
	}
	if out.ContextMaxAgeSeconds == nil {
		n := int64(DefaultBotContextMaxAgeSeconds)
		out.ContextMaxAgeSeconds = &n
	} else {
		n := *out.ContextMaxAgeSeconds
		out.ContextMaxAgeSeconds = &n
	}
	return out, nil
}

// BotsMeResponseV1 is the body of GET /v1/bots/me, on the bot's own
// credential: its profile and every channel where it is both a member and
// granted read, with that channel's policy for it. A fresh worker provisions
// itself from it (design §2.1). Channels is always a JSON array; producers
// send an empty slice, never null.
type BotsMeResponseV1 struct {
	Profile  BotProfileV1   `json:"profile"`
	Channels []BotChannelV1 `json:"channels"`
}

// Validate reports whether the response is well-formed: a valid profile and
// distinct, valid channels.
func (r BotsMeResponseV1) Validate() error {
	if err := r.Profile.Validate(); err != nil {
		return err
	}
	if r.Channels == nil {
		return errors.New("schema: bots me channels must be an array")
	}
	seen := make(map[int64]bool, len(r.Channels))
	for i, c := range r.Channels {
		if err := c.Validate(); err != nil {
			return fmt.Errorf("channels[%d]: %w", i, err)
		}
		if seen[c.ID] {
			return fmt.Errorf("schema: bots me lists channel %d twice", c.ID)
		}
		seen[c.ID] = true
	}
	return nil
}

// BotChannelV1 is one channel of GET /v1/bots/me: its id and name, the
// channel's effective bot policy, whether always_on is set, and whether the
// channel's hosted_opt_ins holds this bot with its current provider_id
// (meaningful for a hosted bot only).
type BotChannelV1 struct {
	ID       int64             `json:"id"`
	Name     string            `json:"name"`
	Policy   ChannelBotsPolicy `json:"policy"`
	AlwaysOn bool              `json:"always_on"`
	OptIn    bool              `json:"opt_in"`
}

// Validate reports whether the channel entry is well-formed.
func (c BotChannelV1) Validate() error {
	if !validJSONID(c.ID) {
		return errors.New("schema: bot channel id must be a positive id")
	}
	if strings.TrimSpace(c.Name) == "" {
		return errors.New("schema: bot channel name is required")
	}
	if !c.Policy.Valid() {
		return fmt.Errorf("schema: bot channel policy %q is not one of off, self_hosted_only, any", c.Policy)
	}
	return nil
}

// validateBotDeclaration checks the disclosed fields a request and a stored
// profile share (design §2.1) and returns the normalized endpoint. Errors
// name the field and rule, never the value: it may be hostile.
func validateBotDeclaration(persona string, adapter BotProviderAdapter, endpoint string, locality BotProviderLocality, retention, model string) (string, error) {
	if err := validateBotText("bot profile persona", persona, MaxBotPersonaLength); err != nil {
		return "", err
	}
	if !adapter.Valid() {
		return "", fmt.Errorf("schema: bot profile provider_adapter %q is not one of ollama, openai_compatible, anthropic, gemini", adapter)
	}
	if !locality.Valid() {
		return "", fmt.Errorf("schema: bot profile provider_locality %q is not one of self_hosted, hosted", locality)
	}
	normalized, err := NormalizeBotEndpoint(endpoint)
	if err != nil {
		return "", err
	}
	if locality == BotLocalityHosted && !strings.HasPrefix(normalized, "https://") {
		return "", errors.New("schema: a hosted bot provider_endpoint must be https")
	}
	switch locality {
	case BotLocalityHosted:
		if strings.TrimSpace(retention) == "" {
			return "", errors.New("schema: a hosted bot profile needs provider_retention")
		}
		if err := validateBotText("bot profile provider_retention", retention, MaxBotRetentionLength); err != nil {
			return "", err
		}
	default:
		if retention != "" {
			return "", errors.New("schema: a self_hosted bot profile carries no provider_retention")
		}
	}
	if strings.TrimSpace(model) == "" {
		return "", errors.New("schema: bot profile model is required")
	}
	if err := validateBotText("bot profile model", model, MaxBotModelLength); err != nil {
		return "", err
	}
	return normalized, nil
}

// validateBotBinding checks the pair that pins a profiled bot's write to its
// trigger (design §2.2(5)): a trigger id and a profile revision, both
// non-negative, and both given or neither.
func validateBotBinding(what string, trigger int64, triggerField string, revision int64) error {
	if trigger < 0 {
		return fmt.Errorf("schema: %s %s must not be negative, got %d", what, triggerField, trigger)
	}
	if revision < 0 {
		return fmt.Errorf("schema: %s bot_revision must not be negative, got %d", what, revision)
	}
	if (trigger > 0) != (revision > 0) {
		return fmt.Errorf("schema: %s %s and bot_revision come together or not at all", what, triggerField)
	}
	return nil
}

// validateBotText is ValidateDisplayName for a profile's disclosed text
// (persona, provider_retention, model), with no bidi control at all (design
// §2.1). ValidateDisplayName lets the directional marks LRM (U+200E), RLM
// (U+200F) and ALM (U+061C) through for mixed-script names; a disclosure
// refuses every Unicode Bidi_Control character, those three included, since
// it is the one text that says where members' messages go.
func validateBotText(field, s string, max int) error {
	if err := ValidateDisplayName(field, s, max); err != nil {
		return err
	}
	if strings.ContainsFunc(s, func(c rune) bool { return unicode.Is(unicode.Bidi_Control, c) }) {
		return fmt.Errorf("schema: %s must not contain bidi controls", field)
	}
	return nil
}

// validateBotContext checks context_messages and context_max_age_seconds.
func validateBotContext(messages int, maxAgeSeconds int64) error {
	if messages < 0 || messages > MaxBotContextMessages {
		return fmt.Errorf("schema: bot profile context_messages must be 0 to %d", MaxBotContextMessages)
	}
	if maxAgeSeconds < 1 || maxAgeSeconds > MaxBotContextMaxAgeSeconds {
		return fmt.Errorf("schema: bot profile context_max_age_seconds must be 1 to %d", MaxBotContextMaxAgeSeconds)
	}
	return nil
}
