package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestBotGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "profile", file: "bot-profile-v1.json", new: func() any { return &BotProfileV1{} }},
		{name: "profile hosted, disabled", file: "bot-profile-v1-hosted.json", new: func() any { return &BotProfileV1{} }},
		{name: "put profile, defaults", file: "put-bot-profile-request-v1.json", new: func() any { return &PutBotProfileRequestV1{} }},
		{name: "put profile hosted", file: "put-bot-profile-request-v1-hosted.json", new: func() any { return &PutBotProfileRequestV1{} }},
		{name: "bots me", file: "bots-me-response-v1.json", new: func() any { return &BotsMeResponseV1{} }},
		{name: "channel policy", file: "channel-bot-policy-v1.json", new: func() any { return &ChannelBotPolicyV1{} }},
		{name: "channel policy opt-ins", file: "channel-bot-policy-v1-opt-ins.json", new: func() any { return &ChannelBotPolicyV1{} }},
		{name: "put channel policy", file: "put-channel-bot-policy-request-v1.json", new: func() any { return &PutChannelBotPolicyRequestV1{} }},
		{name: "put channel policy off", file: "put-channel-bot-policy-request-v1-off.json", new: func() any { return &PutChannelBotPolicyRequestV1{} }},
		{name: "put channel policy response", file: "put-channel-bot-policy-response-v1.json", new: func() any { return &PutChannelBotPolicyResponseV1{} }},
		{name: "message context", file: "message-context-v1.json", new: func() any { return &MessageContextV1{} }},
		{name: "message context, trigger only", file: "message-context-v1-trigger-only.json", new: func() any { return &MessageContextV1{} }},
		{name: "message context, converted guest", file: "message-context-v1-converted-guest.json", new: func() any { return &MessageContextV1{} }},
		{name: "bot intervention", file: "bot-intervention-v1.json", new: func() any { return &BotInterventionV1{} }},
		{name: "bot interventions", file: "list-bot-interventions-response-v1.json", new: func() any { return &ListBotInterventionsResponseV1{} }},
		{name: "bot interventions, empty", file: "list-bot-interventions-response-v1-empty.json", new: func() any { return &ListBotInterventionsResponseV1{} }},
		{name: "bot reply post", file: "post-message-request-v2-bot-reply.json", new: func() any { return &PostMessageRequestV2{} }},
		{name: "bot run", file: "create-run-request-v1-bot.json", new: func() any { return &CreateRunRequestV1{} }},
		{name: "bot route", file: "error-bot-route.json", new: func() any { return &Error{} }},
		{name: "bot profile changed", file: "error-bot-profile-changed.json", new: func() any { return &Error{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			if _, isError := tt.new().(*Error); !isError {
				assertFixtureValidates(t, tt.file, tt.new)
			}
		})
	}
}

func TestBotWireNames(t *testing.T) {
	// Codes, actions, schema names and bounds are wire values: a change is
	// a breaking change.
	assertErrorCodes(t, map[string]string{
		ErrorCodeBotDisabled:             "bot_disabled",
		ErrorCodeBotPolicyOff:            "bot_policy_off",
		ErrorCodeBotPolicySelfHostedOnly: "bot_policy_self_hosted_only",
		ErrorCodeBotHostedNotOptedIn:     "bot_hosted_not_opted_in",
		ErrorCodeBotHostedPrivateOff:     "bot_hosted_private_off",
		ErrorCodeBotHostedUnavailable:    "bot_hosted_unavailable",
		ErrorCodeBotRoute:                "bot_route",
		ErrorCodeBotNotInvoked:           "bot_not_invoked",
		ErrorCodeBotInvokerGone:          "bot_invoker_gone",
		ErrorCodeBotProfileChanged:       "bot_profile_changed",
		ErrorCodeBotAlreadyReplied:       "bot_already_replied",
		ErrorCodeBotAudience:             "bot_audience",
		ErrorCodeBotManifestPolicy:       "bot_manifest_policy",
	})
	for got, want := range map[string]string{
		AuditActionBotProfileCreated:       "bot_profile_created",
		AuditActionBotProfileReplaced:      "bot_profile_replaced",
		AuditActionBotProfileDisabled:      "bot_profile_disabled",
		AuditActionBotChannelPolicyChanged: "bot_channel_policy_changed",
		BotProfileSchemaV1:                 "conch.bot_profile.v1",
		ChannelBotPolicySchemaV1:           "conch.channel_bot_policy.v1",
		MessageContextSchemaV1:             "conch.message_context.v1",
		BotInterventionSchemaV1:            "conch.bot_intervention.v1",
	} {
		if got != want {
			t.Errorf("wire name = %q, want %q", got, want)
		}
	}
	for name, got := range map[string][2]int{
		"MaxBotPersonaLength (design §2.1)":            {MaxBotPersonaLength, 500},
		"MaxBotRetentionLength (design §2.1)":          {MaxBotRetentionLength, 1000},
		"MaxBotModelLength (design §2.1)":              {MaxBotModelLength, 128},
		"MaxBotContextMessages (design §2.1)":          {MaxBotContextMessages, 50},
		"DefaultBotContextMessages (design §2.1)":      {DefaultBotContextMessages, 20},
		"DefaultBotContextMaxAgeSeconds (design §2.1)": {DefaultBotContextMaxAgeSeconds, 86400},
		"MaxBotProviderIDBytes (matches pattern)":      {MaxBotProviderIDBytes, 128},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %d, want %d", name, got[0], got[1])
		}
	}
	if !strings.Contains(BotProviderIDPattern, "{1,128}") {
		t.Errorf("BotProviderIDPattern %q does not bound to MaxBotProviderIDBytes", BotProviderIDPattern)
	}
}

// validBotProfile is a well-formed self-hosted profile; each case below
// changes one thing.
func validBotProfile() BotProfileV1 {
	created := NewTimestamp(time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))
	p := BotProfileV1{
		Schema:               BotProfileSchemaV1,
		PrincipalID:          12,
		Enabled:              true,
		Persona:              "Helper bot",
		ProviderAdapter:      BotAdapterOllama,
		ProviderEndpoint:     "http://ollama.internal:11434/",
		ProviderLocality:     BotLocalitySelfHosted,
		Model:                "llama3.1:8b",
		DisclosureVersion:    1,
		Revision:             1,
		Trigger:              BotTriggerMentionOrReply,
		ContextMessages:      DefaultBotContextMessages,
		ContextMaxAgeSeconds: DefaultBotContextMaxAgeSeconds,
		Memory:               BotMemoryNone,
		CreatedAt:            created,
		UpdatedAt:            created,
	}
	p.ProviderID = BotProviderID(p.ProviderAdapter, p.ProviderLocality, p.ProviderEndpoint)
	return p
}

// hosted turns a profile hosted, with a retention statement and a provider
// id to match.
func hosted(p *BotProfileV1) {
	p.ProviderLocality = BotLocalityHosted
	p.ProviderEndpoint = "https://api.provider.example/"
	p.ProviderRetention = "Kept 30 days."
	p.ProviderID = BotProviderID(p.ProviderAdapter, p.ProviderLocality, p.ProviderEndpoint)
}

// rederive recomputes the provider id after a change to the endpoint.
func rederive(p *BotProfileV1) {
	p.ProviderID = BotProviderID(p.ProviderAdapter, p.ProviderLocality, p.ProviderEndpoint)
}

func TestBotProfileValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*BotProfileV1)
		wantErr string
	}{
		{name: "valid", mutate: func(*BotProfileV1) {}},
		{name: "valid hosted", mutate: hosted},
		{name: "valid empty persona", mutate: func(p *BotProfileV1) { p.Persona = "" }},
		{name: "valid persona at 500 runes", mutate: func(p *BotProfileV1) { p.Persona = strings.Repeat("é", 500) }},
		{name: "valid trigger all", mutate: func(p *BotProfileV1) { p.Trigger = BotTriggerAll }},
		{name: "valid context 0", mutate: func(p *BotProfileV1) { p.ContextMessages = 0 }},
		{name: "valid context 50", mutate: func(p *BotProfileV1) { p.ContextMessages = 50 }},
		{name: "valid ZWJ in persona", mutate: func(p *BotProfileV1) { p.Persona = "bot \u200d name" }},
		// Every Bidi_Control is refused, the marks ValidateDisplayName allows
		// included (design \u00a72.1).
		{name: "persona with LRM", mutate: func(p *BotProfileV1) { p.Persona = "bot \u200e name" }, wantErr: "bidi"},
		{name: "persona with RLM", mutate: func(p *BotProfileV1) { p.Persona = "bot \u200f name" }, wantErr: "bidi"},
		{name: "persona with ALM", mutate: func(p *BotProfileV1) { p.Persona = "bot \u061c name" }, wantErr: "bidi"},
		{name: "retention with LRM", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "kept \u200e30 days" }, wantErr: "bidi"},
		{name: "retention with RLM", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "kept \u200f30 days" }, wantErr: "bidi"},
		{name: "retention with ALM", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "kept \u061c30 days" }, wantErr: "bidi"},
		{name: "model with LRM", mutate: func(p *BotProfileV1) { p.Model = "llama\u200e3" }, wantErr: "bidi"},
		{name: "model with RLM", mutate: func(p *BotProfileV1) { p.Model = "llama\u200f3" }, wantErr: "bidi"},
		{name: "model with ALM", mutate: func(p *BotProfileV1) { p.Model = "llama\u061c3" }, wantErr: "bidi"},

		{name: "wrong schema", mutate: func(p *BotProfileV1) { p.Schema = "conch.bot_profile.v2" }, wantErr: "schema must be"},
		{name: "no principal", mutate: func(p *BotProfileV1) { p.PrincipalID = 0 }, wantErr: "principal_id"},
		{name: "persona over 500 runes", mutate: func(p *BotProfileV1) { p.Persona = strings.Repeat("é", 501) }, wantErr: "at most 500"},
		{name: "persona with control", mutate: func(p *BotProfileV1) { p.Persona = "a\x1b[31mb" }, wantErr: "control"},
		{name: "persona with newline", mutate: func(p *BotProfileV1) { p.Persona = "a\nb" }, wantErr: "control"},
		{name: "persona with bidi override", mutate: func(p *BotProfileV1) { p.Persona = "a\u202eb" }, wantErr: "bidi"},
		{name: "persona with bidi isolate", mutate: func(p *BotProfileV1) { p.Persona = "a\u2066b" }, wantErr: "bidi"},
		{name: "persona with zero-width space", mutate: func(p *BotProfileV1) { p.Persona = "a\u200bb" }, wantErr: "invisible"},
		{name: "persona not UTF-8", mutate: func(p *BotProfileV1) { p.Persona = "a\xffb" }, wantErr: "UTF-8"},
		{name: "unknown adapter", mutate: func(p *BotProfileV1) { p.ProviderAdapter = "llamafile" }, wantErr: "provider_adapter"},
		{name: "unknown locality", mutate: func(p *BotProfileV1) { p.ProviderLocality = "local" }, wantErr: "provider_locality"},
		{name: "endpoint with ?key=", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "http://ollama.internal:11434/?key=sk-secret"; rederive(p) }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with empty query", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "http://ollama.internal:11434/?"; rederive(p) }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with userinfo", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "http://user:sk-secret@ollama.internal/"; rederive(p) }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with fragment", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "http://ollama.internal/#key"; rederive(p) }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with empty fragment", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "https://api.example/v1#"; rederive(p) }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint ftp", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "ftp://ollama.internal/"; rederive(p) }, wantErr: "http or https"},
		{name: "endpoint relative", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "/api/chat"; rederive(p) }, wantErr: "http or https"},
		{name: "endpoint no host", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "http:///api"; rederive(p) }, wantErr: "no host"},
		{name: "endpoint not normalized", mutate: func(p *BotProfileV1) { p.ProviderEndpoint = "HTTP://Ollama.internal:11434"; rederive(p) }, wantErr: "normalized form"},
		{name: "endpoint too long", mutate: func(p *BotProfileV1) {
			p.ProviderEndpoint = "http://h/" + strings.Repeat("a", MaxBotEndpointBytes)
			rederive(p)
		}, wantErr: "longer than"},
		{name: "hosted over http", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderEndpoint = "http://api.provider.example/"; rederive(p) }, wantErr: "must be https"},
		{name: "hosted without retention", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "" }, wantErr: "needs provider_retention"},
		{name: "hosted with blank retention", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "   " }, wantErr: "needs provider_retention"},
		{name: "self-hosted with retention", mutate: func(p *BotProfileV1) { p.ProviderRetention = "Kept 30 days." }, wantErr: "carries no provider_retention"},
		{name: "retention over 1000 runes", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = strings.Repeat("r", 1001) }, wantErr: "at most 1000"},
		{name: "retention with bidi", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "kept \u202d30 days" }, wantErr: "bidi"},
		{name: "retention with control", mutate: func(p *BotProfileV1) { hosted(p); p.ProviderRetention = "kept\r30 days" }, wantErr: "control"},
		{name: "no model", mutate: func(p *BotProfileV1) { p.Model = "" }, wantErr: "model is required"},
		{name: "model over 128 runes", mutate: func(p *BotProfileV1) { p.Model = strings.Repeat("m", 129) }, wantErr: "at most 128"},
		{name: "model with bidi", mutate: func(p *BotProfileV1) { p.Model = "llama\u2067" }, wantErr: "bidi"},
		{name: "model with control", mutate: func(p *BotProfileV1) { p.Model = "llama\x00" }, wantErr: "control"},
		{name: "provider_id not derived", mutate: func(p *BotProfileV1) { p.ProviderID = "bp-0" }, wantErr: "provider_id"},
		{name: "provider_id of another locality", mutate: func(p *BotProfileV1) {
			hosted(p)
			p.ProviderID = BotProviderID(p.ProviderAdapter, BotLocalitySelfHosted, p.ProviderEndpoint)
		}, wantErr: "provider_id"},
		{name: "disclosure_version 0", mutate: func(p *BotProfileV1) { p.DisclosureVersion = 0 }, wantErr: "disclosure_version"},
		{name: "revision 0", mutate: func(p *BotProfileV1) { p.Revision = 0 }, wantErr: "revision"},
		{name: "revision below disclosure_version", mutate: func(p *BotProfileV1) { p.DisclosureVersion = 3; p.Revision = 2 }, wantErr: "revision"},
		{name: "empty trigger", mutate: func(p *BotProfileV1) { p.Trigger = "" }, wantErr: "trigger"},
		{name: "unknown trigger", mutate: func(p *BotProfileV1) { p.Trigger = "mention" }, wantErr: "trigger"},
		{name: "context -1", mutate: func(p *BotProfileV1) { p.ContextMessages = -1 }, wantErr: "context_messages"},
		{name: "context 51", mutate: func(p *BotProfileV1) { p.ContextMessages = 51 }, wantErr: "context_messages"},
		{name: "max age 0", mutate: func(p *BotProfileV1) { p.ContextMaxAgeSeconds = 0 }, wantErr: "context_max_age_seconds"},
		{name: "max age over bound", mutate: func(p *BotProfileV1) { p.ContextMaxAgeSeconds = MaxBotContextMaxAgeSeconds + 1 }, wantErr: "context_max_age_seconds"},
		{name: "empty memory", mutate: func(p *BotProfileV1) { p.Memory = "" }, wantErr: "memory"},
		{name: "unknown memory", mutate: func(p *BotProfileV1) { p.Memory = "summary" }, wantErr: "memory"},
		{name: "no created_at", mutate: func(p *BotProfileV1) { p.CreatedAt = Timestamp{} }, wantErr: "created_at"},
		{name: "updated before created", mutate: func(p *BotProfileV1) { p.UpdatedAt = NewTimestamp(p.CreatedAt.Time().Add(-time.Second)) }, wantErr: "before created_at"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validBotProfile()
			tt.mutate(&p)
			assertValidateErr(t, p.Validate(), tt.wantErr)
		})
	}
}

// validPutBotProfile is a well-formed request with every default omitted.
func validPutBotProfile() PutBotProfileRequestV1 {
	return PutBotProfileRequestV1{
		Enabled:          true,
		ProviderAdapter:  BotAdapterOpenAICompatible,
		ProviderEndpoint: "https://LLM.example:443/v1",
		ProviderLocality: BotLocalitySelfHosted,
		Model:            "qwen2.5",
	}
}

func TestPutBotProfileRequestValidate(t *testing.T) {
	n := func(v int) *int { return &v }
	n64 := func(v int64) *int64 { return &v }
	tests := []struct {
		name    string
		mutate  func(*PutBotProfileRequestV1)
		wantErr string
	}{
		{name: "valid, defaults", mutate: func(*PutBotProfileRequestV1) {}},
		{name: "valid, every field", mutate: func(r *PutBotProfileRequestV1) {
			r.Persona, r.Trigger, r.ReplyToAgents, r.Memory = "Helper", BotTriggerAll, true, BotMemoryNone
			r.ContextMessages, r.ContextMaxAgeSeconds = n(0), n64(60)
		}},
		{name: "valid hosted", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention = BotLocalityHosted, "Kept 30 days."
		}},
		{name: "valid hosted, upper-case HTTPS scheme", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention, r.ProviderEndpoint = BotLocalityHosted, "Kept.", "HTTPS://api.example/"
		}},
		{name: "persona with bidi", mutate: func(r *PutBotProfileRequestV1) { r.Persona = "\u202bhi" }, wantErr: "bidi"},
		{name: "persona with control", mutate: func(r *PutBotProfileRequestV1) { r.Persona = "hi\x07" }, wantErr: "control"},
		{name: "persona over 500 runes", mutate: func(r *PutBotProfileRequestV1) { r.Persona = strings.Repeat("p", 501) }, wantErr: "at most 500"},
		{name: "endpoint with ?key=", mutate: func(r *PutBotProfileRequestV1) { r.ProviderEndpoint = "https://llm.example/v1?key=AIza-secret" }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with userinfo", mutate: func(r *PutBotProfileRequestV1) { r.ProviderEndpoint = "https://sk-secret@llm.example/v1" }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with fragment", mutate: func(r *PutBotProfileRequestV1) { r.ProviderEndpoint = "https://llm.example/v1#x" }, wantErr: "scheme, host, port and path only"},
		{name: "endpoint with empty fragment", mutate: func(r *PutBotProfileRequestV1) { r.ProviderEndpoint = "https://api.example/v1#" }, wantErr: "scheme, host, port and path only"},
		{name: "persona with LRM", mutate: func(r *PutBotProfileRequestV1) { r.Persona = "hi \u200e there" }, wantErr: "bidi"},
		{name: "persona with RLM", mutate: func(r *PutBotProfileRequestV1) { r.Persona = "hi \u200f there" }, wantErr: "bidi"},
		{name: "persona with ALM", mutate: func(r *PutBotProfileRequestV1) { r.Persona = "hi \u061c there" }, wantErr: "bidi"},
		{name: "retention with LRM", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention = BotLocalityHosted, "kept \u200e30 days"
		}, wantErr: "bidi"},
		{name: "retention with RLM", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention = BotLocalityHosted, "kept \u200f30 days"
		}, wantErr: "bidi"},
		{name: "retention with ALM", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention = BotLocalityHosted, "kept \u061c30 days"
		}, wantErr: "bidi"},
		{name: "model with LRM", mutate: func(r *PutBotProfileRequestV1) { r.Model = "qwen\u200e2" }, wantErr: "bidi"},
		{name: "model with RLM", mutate: func(r *PutBotProfileRequestV1) { r.Model = "qwen\u200f2" }, wantErr: "bidi"},
		{name: "model with ALM", mutate: func(r *PutBotProfileRequestV1) { r.Model = "qwen\u061c2" }, wantErr: "bidi"},
		{name: "endpoint opaque", mutate: func(r *PutBotProfileRequestV1) { r.ProviderEndpoint = "http:llm.example" }, wantErr: "scheme, host, port and path only"},
		{name: "hosted over http", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention, r.ProviderEndpoint = BotLocalityHosted, "Kept.", "http://api.example/"
		}, wantErr: "must be https"},
		{name: "hosted without retention", mutate: func(r *PutBotProfileRequestV1) { r.ProviderLocality = BotLocalityHosted }, wantErr: "needs provider_retention"},
		{name: "self-hosted with retention", mutate: func(r *PutBotProfileRequestV1) { r.ProviderRetention = "Kept." }, wantErr: "carries no provider_retention"},
		{name: "retention over 1000 runes", mutate: func(r *PutBotProfileRequestV1) {
			r.ProviderLocality, r.ProviderRetention = BotLocalityHosted, strings.Repeat("r", 1001)
		}, wantErr: "at most 1000"},
		{name: "no model", mutate: func(r *PutBotProfileRequestV1) { r.Model = "" }, wantErr: "model is required"},
		{name: "model over 128 runes", mutate: func(r *PutBotProfileRequestV1) { r.Model = strings.Repeat("m", 129) }, wantErr: "at most 128"},
		{name: "unknown adapter", mutate: func(r *PutBotProfileRequestV1) { r.ProviderAdapter = "" }, wantErr: "provider_adapter"},
		{name: "unknown trigger", mutate: func(r *PutBotProfileRequestV1) { r.Trigger = "always" }, wantErr: "trigger"},
		{name: "context 51", mutate: func(r *PutBotProfileRequestV1) { r.ContextMessages = n(51) }, wantErr: "context_messages"},
		{name: "context -1", mutate: func(r *PutBotProfileRequestV1) { r.ContextMessages = n(-1) }, wantErr: "context_messages"},
		{name: "max age 0", mutate: func(r *PutBotProfileRequestV1) { r.ContextMaxAgeSeconds = n64(0) }, wantErr: "context_max_age_seconds"},
		{name: "unknown memory", mutate: func(r *PutBotProfileRequestV1) { r.Memory = "vector" }, wantErr: "memory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validPutBotProfile()
			tt.mutate(&r)
			assertValidateErr(t, r.Validate(), tt.wantErr)
		})
	}
}

func TestPutBotProfileRequestNormalized(t *testing.T) {
	got, err := validPutBotProfile().Normalized()
	if err != nil {
		t.Fatal(err)
	}
	if got.ProviderEndpoint != "https://llm.example/v1" {
		t.Errorf("endpoint = %q, want the normalized form", got.ProviderEndpoint)
	}
	if got.Trigger != BotTriggerMentionOrReply || got.Memory != BotMemoryNone {
		t.Errorf("trigger, memory = %q, %q, want the defaults", got.Trigger, got.Memory)
	}
	if got.ContextMessages == nil || *got.ContextMessages != DefaultBotContextMessages ||
		got.ContextMaxAgeSeconds == nil || *got.ContextMaxAgeSeconds != DefaultBotContextMaxAgeSeconds {
		t.Errorf("context = %v, %v, want the defaults", got.ContextMessages, got.ContextMaxAgeSeconds)
	}
	zero := 0
	in := validPutBotProfile()
	in.ContextMessages = &zero
	got, err = in.Normalized()
	if err != nil {
		t.Fatal(err)
	}
	if *got.ContextMessages != 0 {
		t.Errorf("context_messages 0 became %d", *got.ContextMessages)
	}
	if got.ContextMessages == in.ContextMessages {
		t.Error("Normalized shares the caller's pointer")
	}
	in.Model = ""
	if _, err := in.Normalized(); err == nil {
		t.Error("Normalized accepted an invalid request")
	}
}

func TestPutBotProfileRequestDecoding(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
		want    func(*testing.T, PutBotProfileRequestV1)
	}{
		{name: "enabled false is kept", body: `{"enabled":false,"model":"m"}`, want: func(t *testing.T, r PutBotProfileRequestV1) {
			if r.Enabled || r.Model != "m" {
				t.Errorf("decoded %+v", r)
			}
		}},
		{name: "unknown keys are ignored", body: `{"enabled":true,"model":"m","future_field":{"x":1}}`, want: func(t *testing.T, r PutBotProfileRequestV1) {
			if !r.Enabled || r.Model != "m" {
				t.Errorf("decoded %+v", r)
			}
		}},
		{name: "server-only keys are ignored", body: `{"enabled":true,"provider_id":"bp-x","revision":9,"disclosure_version":9,"principal_id":4}`, want: func(t *testing.T, r PutBotProfileRequestV1) {
			raw, err := json.Marshal(r)
			if err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"provider_id", "revision", "disclosure_version", "principal_id", "schema", "created_at", "updated_at"} {
				if strings.Contains(string(raw), `"`+key+`"`) {
					t.Errorf("request encodes the server-only %s: %s", key, raw)
				}
			}
		}},
		{name: "context 0 is kept apart from absent", body: `{"enabled":true,"context_messages":0}`, want: func(t *testing.T, r PutBotProfileRequestV1) {
			if r.ContextMessages == nil || *r.ContextMessages != 0 {
				t.Errorf("context_messages = %v, want 0", r.ContextMessages)
			}
		}},
		{name: "missing enabled", body: `{"model":"m"}`, wantErr: "needs enabled"},
		{name: "null enabled", body: `{"enabled":null,"model":"m"}`, wantErr: "needs enabled"},
		{name: "enabled not a bool", body: `{"enabled":"yes"}`, wantErr: "put bot profile"},
		{name: "not an object", body: `[]`, wantErr: "put bot profile"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var r PutBotProfileRequestV1
			err := json.Unmarshal([]byte(tt.body), &r)
			assertValidateErr(t, err, tt.wantErr)
			if err == nil && tt.want != nil {
				tt.want(t, r)
			}
		})
	}
}

func TestBotProviderID(t *testing.T) {
	a := BotProviderID(BotAdapterOllama, BotLocalitySelfHosted, "http://ollama.internal:11434/")
	if a != "bp-8c829de72a0156b78ddb8fbbca05ae18" {
		t.Errorf("BotProviderID = %q; it is a wire value, pinned by the fixtures", a)
	}
	if !ValidBotProviderID(a) {
		t.Errorf("BotProviderID %q does not match BotProviderIDPattern", a)
	}
	for _, other := range []string{
		BotProviderID(BotAdapterOpenAICompatible, BotLocalitySelfHosted, "http://ollama.internal:11434/"),
		BotProviderID(BotAdapterOllama, BotLocalityHosted, "http://ollama.internal:11434/"),
		BotProviderID(BotAdapterOllama, BotLocalitySelfHosted, "http://ollama.internal:11435/"),
	} {
		if other == a {
			t.Errorf("a change of adapter, locality or endpoint kept the id %q", a)
		}
	}
	for _, bad := range []string{"", "bp x", "bp/1", strings.Repeat("a", 129), "bp-é"} {
		if ValidBotProviderID(bad) {
			t.Errorf("ValidBotProviderID(%q) = true", bad)
		}
	}
}

func TestBotsMeResponseValidate(t *testing.T) {
	ok := BotChannelV1{ID: 7, Name: "ops", Policy: ChannelBotsAny}
	tests := []struct {
		name     string
		channels []BotChannelV1
		wantErr  string
	}{
		{name: "valid", channels: []BotChannelV1{ok}},
		{name: "valid, none", channels: []BotChannelV1{}},
		{name: "null channels", channels: nil, wantErr: "must be an array"},
		{name: "channel twice", channels: []BotChannelV1{ok, ok}, wantErr: "twice"},
		{name: "no id", channels: []BotChannelV1{{Name: "ops", Policy: ChannelBotsAny}}, wantErr: "positive id"},
		{name: "no name", channels: []BotChannelV1{{ID: 7, Policy: ChannelBotsAny}}, wantErr: "name is required"},
		{name: "unknown policy", channels: []BotChannelV1{{ID: 7, Name: "ops", Policy: "some"}}, wantErr: "policy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := BotsMeResponseV1{Profile: validBotProfile(), Channels: tt.channels}
			assertValidateErr(t, r.Validate(), tt.wantErr)
		})
	}
	bad := BotsMeResponseV1{Profile: validBotProfile(), Channels: []BotChannelV1{}}
	bad.Profile.Schema = ""
	if bad.Validate() == nil {
		t.Error("an invalid profile passed")
	}
}

func TestChannelBotPolicyValidate(t *testing.T) {
	optIn := func(bot int64) BotHostedOptInV1 {
		return BotHostedOptInV1{BotID: bot, ProviderID: "bp-4d0f49a9c2a3db4ea98df3c6ae3cc3ce"}
	}
	many := make([]BotHostedOptInV1, MaxChannelBotOptIns+1)
	for i := range many {
		many[i] = optIn(int64(i + 1))
	}
	tests := []struct {
		name    string
		bots    ChannelBotsPolicy
		optIns  []BotHostedOptInV1
		wantErr string
	}{
		{name: "off", bots: ChannelBotsOff},
		{name: "self_hosted_only", bots: ChannelBotsSelfHostedOnly},
		{name: "any with opt-ins", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{optIn(13), optIn(14)}},
		{name: "opt-ins kept while off", bots: ChannelBotsOff, optIns: []BotHostedOptInV1{optIn(13)}},
		{name: "at the opt-in bound", bots: ChannelBotsAny, optIns: many[:MaxChannelBotOptIns]},
		{name: "empty bots", bots: "", wantErr: "bots"},
		{name: "unknown bots", bots: "hosted_only", wantErr: "bots"},
		{name: "duplicate opt-in", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{optIn(13), optIn(13)}, wantErr: "twice"},
		{name: "one bot under two providers", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{optIn(13), {BotID: 13, ProviderID: "bp-other"}}, wantErr: "twice"},
		{name: "opt-in without bot", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{{ProviderID: "bp-x"}}, wantErr: "bot_id"},
		{name: "opt-in without provider", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{{BotID: 13}}, wantErr: "provider_id"},
		{name: "opt-in provider with bidi", bots: ChannelBotsAny, optIns: []BotHostedOptInV1{{BotID: 13, ProviderID: "bp-\u202e1"}}, wantErr: "provider_id"},
		{name: "too many opt-ins", bots: ChannelBotsAny, optIns: many, wantErr: "at most"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := PutChannelBotPolicyRequestV1{Bots: tt.bots, HostedOptIns: tt.optIns}
			assertValidateErr(t, req.Validate(), tt.wantErr)
			doc := ChannelBotPolicyV1{Schema: ChannelBotPolicySchemaV1, ChannelID: 7, Bots: tt.bots, HostedOptIns: tt.optIns}
			assertValidateErr(t, doc.Validate(), tt.wantErr)
			assertValidateErr(t, PutChannelBotPolicyResponseV1{Policy: doc}.Validate(), tt.wantErr)
		})
	}
	doc := ChannelBotPolicyV1{Schema: "conch.channel_bot_policy.v2", ChannelID: 7, Bots: ChannelBotsAny}
	assertValidateErr(t, doc.Validate(), "schema must be")
	doc = ChannelBotPolicyV1{Schema: ChannelBotPolicySchemaV1, Bots: ChannelBotsAny}
	assertValidateErr(t, doc.Validate(), "channel_id")
	if DefaultChannelBotsPolicy(false) != ChannelBotsAny || DefaultChannelBotsPolicy(true) != ChannelBotsSelfHostedOnly {
		t.Error("DefaultChannelBotsPolicy is not any in public and self_hosted_only in private (design §2.5)")
	}
}

func TestPostMessageRequestBotBinding(t *testing.T) {
	tests := []struct {
		name     string
		reply    int64
		revision int64
		wantErr  string
	}{
		{name: "neither", reply: 0, revision: 0},
		{name: "both", reply: 1210, revision: 3},
		{name: "in_reply_to alone", reply: 1210, wantErr: "come together"},
		{name: "bot_revision alone", revision: 3, wantErr: "come together"},
		{name: "negative in_reply_to", reply: -1, revision: 3, wantErr: "in_reply_to must not be negative"},
		{name: "negative bot_revision", reply: 1210, revision: -1, wantErr: "bot_revision must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := PostMessageRequestV2{Body: "hi", InReplyTo: tt.reply, BotRevision: tt.revision}
			assertValidateErr(t, r.Validate(), tt.wantErr)
		})
	}
}

func TestCreateRunRequestBotRevision(t *testing.T) {
	tests := []struct {
		name      string
		messageID int64
		revision  int64
		wantErr   string
	}{
		{name: "no bot", messageID: 0, revision: 0},
		{name: "bot with trigger", messageID: 1210, revision: 3},
		{name: "bot without trigger", messageID: 0, revision: 3, wantErr: "needs the message_id"},
		{name: "negative", messageID: 1210, revision: -1, wantErr: "must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := CreateRunRequestV1{Channel: "ops", MessageID: tt.messageID, Task: "answer", BotRevision: tt.revision}
			assertValidateErr(t, r.Validate(), tt.wantErr)
		})
	}
}

func TestMessageContextValidate(t *testing.T) {
	at := NewTimestamp(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	msg := func(id, author int64) MessageV2 {
		return MessageV2{Schema: MessageSchemaV2, ID: id, ChannelID: 7, AuthorID: author, CreatedAt: at, Body: "text"}
	}
	pat := GuestAttributionV1{Handle: "guest-a7k4m2q9x3h5t8wz", Label: "Pat", Tag: "a7k4"}
	other := GuestAttributionV1{Handle: "guest-b8m5n3r2y4j6w9xa", Tag: "b8m5"}
	author := func(id int64, kind PrincipalKind) MessageContextAuthorV1 {
		return MessageContextAuthorV1{ID: id, Name: "p", Kind: kind}
	}
	whisper := func(ids ...int64) *Audience {
		return &Audience{Kind: AudienceKindPrincipals, PrincipalIDs: ids}
	}
	valid := func() MessageContextV1 {
		return MessageContextV1{
			Schema:   MessageContextSchemaV1,
			Trigger:  msg(20, 3),
			Messages: []MessageV2{msg(10, 4), msg(15, 3)},
			Authors:  map[string]MessageContextAuthorV1{"3": author(3, PrincipalHuman), "4": author(4, PrincipalAgent)},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*MessageContextV1)
		wantErr string
	}{
		{name: "valid", mutate: func(*MessageContextV1) {}},
		{name: "valid, trigger only", mutate: func(c *MessageContextV1) {
			c.Messages = []MessageV2{}
			c.Authors = map[string]MessageContextAuthorV1{"3": author(3, PrincipalHuman)}
		}},
		{name: "valid, 50 messages", mutate: func(c *MessageContextV1) {
			c.Messages = make([]MessageV2, MaxBotContextMessages)
			for i := range c.Messages {
				c.Messages[i] = msg(int64(100+i), 4)
			}
			c.Trigger = msg(200, 3)
		}},
		{name: "wrong schema", mutate: func(c *MessageContextV1) { c.Schema = "conch.message_context.v2" }, wantErr: "schema must be"},
		{name: "invalid trigger", mutate: func(c *MessageContextV1) { c.Trigger.Schema = "" }, wantErr: "trigger"},
		{name: "null messages", mutate: func(c *MessageContextV1) { c.Messages = nil }, wantErr: "must be an array"},
		{name: "51 messages", mutate: func(c *MessageContextV1) {
			c.Messages = make([]MessageV2, MaxBotContextMessages+1)
			for i := range c.Messages {
				c.Messages[i] = msg(int64(100+i), 4)
			}
			c.Trigger = msg(200, 3)
		}, wantErr: "at most 50"},
		{name: "invalid message", mutate: func(c *MessageContextV1) { c.Messages[0].Body = "" }, wantErr: "messages[0]"},
		{name: "message of another channel", mutate: func(c *MessageContextV1) { c.Messages[1].ChannelID = 8 }, wantErr: "another channel"},
		{name: "trigger among messages", mutate: func(c *MessageContextV1) { c.Messages[1] = msg(20, 3) }, wantErr: "is the trigger"},
		{name: "descending", mutate: func(c *MessageContextV1) { c.Messages[0], c.Messages[1] = c.Messages[1], c.Messages[0] }, wantErr: "ascending"},
		{name: "duplicate", mutate: func(c *MessageContextV1) { c.Messages[1] = msg(10, 4) }, wantErr: "ascending"},
		{name: "author missing", mutate: func(c *MessageContextV1) { delete(c.Authors, "4") }, wantErr: "exactly the authors"},
		{name: "extra author", mutate: func(c *MessageContextV1) { c.Authors["5"] = author(5, PrincipalHuman) }, wantErr: "exactly the authors"},
		{name: "author under another key", mutate: func(c *MessageContextV1) {
			delete(c.Authors, "4")
			c.Authors["5"] = author(4, PrincipalAgent)
		}, wantErr: "not keyed by its own id"},
		{name: "author who wrote nothing", mutate: func(c *MessageContextV1) {
			delete(c.Authors, "4")
			c.Authors["5"] = author(5, PrincipalAgent)
		}, wantErr: "wrote none"},
		{name: "author key not decimal", mutate: func(c *MessageContextV1) {
			delete(c.Authors, "4")
			c.Authors["04"] = author(4, PrincipalAgent)
		}, wantErr: "not keyed by its own id"},
		{name: "author without name", mutate: func(c *MessageContextV1) { c.Authors["4"] = MessageContextAuthorV1{ID: 4, Kind: PrincipalAgent} }, wantErr: "no name"},
		{name: "author of unknown kind", mutate: func(c *MessageContextV1) { c.Authors["4"] = author(4, "guest") }, wantErr: "kind"},

		// Converted guests (ADR-009 §4.4): author 4 posted message 10 during
		// a visit, then converted; the account is now named "pat-account".
		{name: "guest-only author named by handle", mutate: func(c *MessageContextV1) {
			c.Messages[0].GuestAuthor = &pat
			c.Authors["4"] = MessageContextAuthorV1{ID: 4, Name: pat.Handle, Kind: PrincipalHuman, Guest: true}
		}},
		{name: "guest-only author named by current account name", mutate: func(c *MessageContextV1) {
			c.Messages[0].GuestAuthor = &pat
			c.Authors["4"] = MessageContextAuthorV1{ID: 4, Name: "pat-account", Kind: PrincipalHuman, Guest: true}
		}, wantErr: "guest handle"},
		{name: "guest-only author as a plain entry", mutate: func(c *MessageContextV1) {
			c.Messages[0].GuestAuthor = &pat
			c.Authors["4"] = MessageContextAuthorV1{ID: 4, Name: "pat-account", Kind: PrincipalHuman}
		}, wantErr: "projected as a guest"},
		{name: "guest-only author of kind agent", mutate: func(c *MessageContextV1) {
			c.Messages[0].GuestAuthor = &pat
			c.Authors["4"] = MessageContextAuthorV1{ID: 4, Name: pat.Handle, Kind: PrincipalAgent, Guest: true}
		}, wantErr: "kind human"},
		{name: "guest trigger author", mutate: func(c *MessageContextV1) {
			c.Trigger.GuestAuthor = &pat
			c.Messages[1].GuestAuthor = &pat
			c.Authors["3"] = MessageContextAuthorV1{ID: 3, Name: pat.Handle, Kind: PrincipalHuman, Guest: true}
		}},
		{name: "author with guest and plain messages keeps the current name", mutate: func(c *MessageContextV1) {
			c.Trigger.GuestAuthor = &pat
			c.Authors["3"] = MessageContextAuthorV1{ID: 3, Name: "pat-account", Kind: PrincipalHuman}
		}},
		{name: "plain author marked guest", mutate: func(c *MessageContextV1) {
			c.Authors["4"] = MessageContextAuthorV1{ID: 4, Name: "p", Kind: PrincipalAgent, Guest: true}
		}, wantErr: "not a guest entry"},
		{name: "one author under two guest handles", mutate: func(c *MessageContextV1) {
			c.Trigger.GuestAuthor = &pat
			c.Messages[1].GuestAuthor = &other
			c.Authors["3"] = MessageContextAuthorV1{ID: 3, Name: pat.Handle, Kind: PrincipalHuman, Guest: true}
		}, wantErr: "two guest handles"},

		// The trigger's scope (design §2.2(4)), as far as the document
		// shows it. Author 5 is a third recipient for whispers.
		{name: "removed trigger", mutate: func(c *MessageContextV1) {
			c.Trigger.Removed = true
			c.Trigger.Body = MessageRemovedBody
		}, wantErr: "trigger is removed"},
		{name: "net trigger", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = &Audience{Kind: AudienceKindNet, NetID: 2}
		}, wantErr: "trigger is a net message"},
		{name: "net message under a channel-wide trigger", mutate: func(c *MessageContextV1) {
			c.Messages[0].Audience = &Audience{Kind: AudienceKindNet, NetID: 2}
		}, wantErr: "messages[0] is a net message"},
		{name: "net message under a whisper trigger", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = whisper(3, 4)
			c.Messages[0].Audience = &Audience{Kind: AudienceKindNet, NetID: 2}
			c.Messages[1].Audience = whisper(3, 4)
		}, wantErr: "messages[0] is a net message"},
		{name: "whisper under a channel-wide trigger", mutate: func(c *MessageContextV1) {
			c.Messages[0].Audience = whisper(3, 4)
		}, wantErr: "messages[0] is a whisper, and the trigger is channel-wide"},
		{name: "valid, whisper trigger with the same recipients", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = whisper(3, 4)
			c.Messages[0].Audience = whisper(3, 4)
			c.Messages[1].Audience = whisper(3, 4)
			c.Messages[1].ThreadRootID = 10
		}},
		{name: "channel-wide message under a whisper trigger", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = whisper(3, 4)
			c.Messages[1].Audience = whisper(3, 4)
		}, wantErr: "messages[0] is not a whisper to the trigger's recipients"},
		{name: "whisper to more recipients", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = whisper(3, 4)
			c.Messages[0].Audience = whisper(3, 4, 5)
			c.Messages[1].Audience = whisper(3, 4)
		}, wantErr: "messages[0] is not a whisper to the trigger's recipients"},
		{name: "whisper to other recipients", mutate: func(c *MessageContextV1) {
			c.Trigger.Audience = whisper(3, 5)
			c.Messages[0].Audience = whisper(3, 4)
			c.Messages[1].Audience = whisper(3, 5)
		}, wantErr: "messages[0] is not a whisper to the trigger's recipients"},
		{name: "valid, reply trigger with its root and thread", mutate: func(c *MessageContextV1) {
			c.Trigger.ThreadRootID = 10
			c.Messages[1].ThreadRootID = 10
		}},
		{name: "valid, reply trigger without its root", mutate: func(c *MessageContextV1) {
			c.Trigger.ThreadRootID = 5
			c.Messages[0].ThreadRootID = 5
			c.Messages[1].ThreadRootID = 5
		}},
		{name: "reply trigger with a main-timeline message", mutate: func(c *MessageContextV1) {
			c.Trigger.ThreadRootID = 10
		}, wantErr: "messages[1] is not in the trigger's thread"},
		{name: "reply trigger with another thread's reply", mutate: func(c *MessageContextV1) {
			c.Trigger.ThreadRootID = 10
			c.Messages[1].ThreadRootID = 9
		}, wantErr: "messages[1] is not in the trigger's thread"},
		{name: "reply trigger whose root is a reply", mutate: func(c *MessageContextV1) {
			c.Trigger.ThreadRootID = 10
			c.Messages[0].ThreadRootID = 9
			c.Messages[1].ThreadRootID = 10
		}, wantErr: "messages[0] is the trigger's thread root and a reply"},
		{name: "main-timeline trigger with a thread reply", mutate: func(c *MessageContextV1) {
			c.Messages[1].ThreadRootID = 10
		}, wantErr: "messages[1] is a thread reply, and the trigger is in the main timeline"},
		{name: "main-timeline trigger with a reply to itself", mutate: func(c *MessageContextV1) {
			c.Messages[1] = msg(25, 3)
			c.Messages[1].ThreadRootID = 20
		}, wantErr: "messages[1] is a thread reply, and the trigger is in the main timeline"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			assertValidateErr(t, c.Validate(), tt.wantErr)
		})
	}
}

func TestBotInterventionValidate(t *testing.T) {
	tests := []struct {
		name    string
		b       BotInterventionV1
		wantErr string
	}{
		{name: "cancel", b: BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindCancel}},
		{name: "wrong schema", b: BotInterventionV1{Schema: InterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindCancel}, wantErr: "schema must be"},
		{name: "message kind", b: BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindMessage}, wantErr: "kind must be"},
		{name: "pause kind", b: BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindPause}, wantErr: "kind must be"},
		{name: "no id", b: BotInterventionV1{Schema: BotInterventionSchemaV1, RunID: 41, Kind: InterventionKindCancel}, wantErr: "positive ids"},
		{name: "no run", b: BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, Kind: InterventionKindCancel}, wantErr: "positive ids"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidateErr(t, tt.b.Validate(), tt.wantErr)
		})
	}

	ok := BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindCancel}
	later := ok
	later.ID = 9
	assertValidateErr(t, ListBotInterventionsResponseV1{Interventions: []BotInterventionV1{ok, later}}.Validate(), "")
	assertValidateErr(t, ListBotInterventionsResponseV1{Interventions: []BotInterventionV1{later, ok}}.Validate(), "ascending")
	assertValidateErr(t, ListBotInterventionsResponseV1{}.Validate(), "must be an array")
}

func TestBotInterventionFrom(t *testing.T) {
	full := InterventionV1{
		Schema: InterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindCancel,
		State: InterventionStateFailed, RequestedBy: 1, Reason: "a person's free text",
	}
	got, ok := BotInterventionFrom(full)
	if !ok || got != (BotInterventionV1{Schema: BotInterventionSchemaV1, ID: 8, RunID: 41, Kind: InterventionKindCancel}) {
		t.Fatalf("BotInterventionFrom(cancel) = %+v, %v", got, ok)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "free text") || strings.Contains(string(raw), "requested_by") {
		t.Errorf("the projection carries withheld fields: %s", raw)
	}
	for _, kind := range []InterventionKind{InterventionKindMessage, InterventionKindPause, InterventionKindResume} {
		full.Kind = kind
		if _, ok := BotInterventionFrom(full); ok {
			t.Errorf("BotInterventionFrom(%s) projected it; only a cancel is shown", kind)
		}
	}
}

// assertValidateErr fails unless err is nil when want is empty, or contains
// want otherwise.
func assertValidateErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("unexpected error: %v", err)
	case want != "" && err == nil:
		t.Errorf("no error, want one containing %q", want)
	case want != "" && !strings.Contains(err.Error(), want):
		t.Errorf("error %q, want one containing %q", err, want)
	}
}
