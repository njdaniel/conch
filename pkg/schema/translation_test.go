package schema

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestTranslationGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "request explicit", file: "translate-messages-request-v1.json", new: func() any { return &TranslateMessagesRequestV1{} }},
		{name: "request auto", file: "translate-messages-request-v1-auto.json", new: func() any { return &TranslateMessagesRequestV1{} }},
		{name: "request retry", file: "translate-messages-request-v1-retry.json", new: func() any { return &TranslateMessagesRequestV1{} }},
		{name: "response", file: "translate-messages-response-v1.json", new: func() any { return &TranslateMessagesResponseV1{} }},
		{name: "item dm translated", file: "message-translation-v1-dm-translated.json", new: func() any { return &MessageTranslationV1{} }},
		{name: "item remote not allowed", file: "message-translation-v1-dm-remote-not-allowed.json", new: func() any { return &MessageTranslationV1{} }},
		{name: "item limit reached", file: "message-translation-v1-limit-reached.json", new: func() any { return &MessageTranslationV1{} }},
		{name: "preferences", file: "translation-preferences-v1.json", new: func() any { return &TranslationPreferencesV1{} }},
		{name: "preferences default", file: "translation-preferences-v1-default.json", new: func() any { return &TranslationPreferencesV1{} }},
		{name: "preferences hosted opt-in", file: "translation-preferences-v1-hosted-opt-in.json", new: func() any { return &TranslationPreferencesV1{} }},
		{name: "settings", file: "translation-settings-v1.json", new: func() any { return &TranslationSettingsV1{} }},
		{name: "settings hosted", file: "translation-settings-v1-hosted.json", new: func() any { return &TranslationSettingsV1{} }},
		{name: "put settings", file: "put-translation-settings-request-v1.json", new: func() any { return &PutTranslationSettingsRequestV1{} }},
		{name: "ready frame", file: "translation-ready-v1.json", new: func() any { return &TranslationReadyV1{} }},
		{name: "ready frame failed", file: "translation-ready-v1-dm-failed.json", new: func() any { return &TranslationReadyV1{} }},
		{name: "reset server", file: "translation-reset-v1.json", new: func() any { return &TranslationResetV1{} }},
		{name: "reset channel", file: "translation-reset-v1-channel.json", new: func() any { return &TranslationResetV1{} }},
		{name: "reset dm", file: "translation-reset-v1-dm-off.json", new: func() any { return &TranslationResetV1{} }},
		// provider_epoch, added by T2 (issue #2836), additive.
		{name: "settings with epoch", file: "translation-settings-v1-epoch.json", new: func() any { return &TranslationSettingsV1{} }},
		{name: "reset with epoch", file: "translation-reset-v1-epoch.json", new: func() any { return &TranslationResetV1{} }},
		{name: "unavailable", file: "error-translation-unavailable.json", new: func() any { return &Error{} }},
		{name: "disclosure required", file: "error-translation-disclosure-required.json", new: func() any { return &Error{} }},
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

func TestTranslationWireNames(t *testing.T) {
	// The codes, frame names and bounds are wire values: a change is a
	// breaking change.
	assertErrorCodes(t, map[string]string{
		ErrorCodeTranslationUnavailable:        "translation_unavailable",
		ErrorCodeTranslationDisclosureRequired: "translation_disclosure_required",
		ErrorCodeUnsupportedLanguage:           "unsupported_language",
	})
	if TranslationReadySchemaV1 != "conch.translation_ready.v1" {
		t.Errorf("TranslationReadySchemaV1 = %q", TranslationReadySchemaV1)
	}
	if TranslationResetSchemaV1 != "conch.translation_reset.v1" {
		t.Errorf("TranslationResetSchemaV1 = %q", TranslationResetSchemaV1)
	}
	for name, got := range map[string][2]int{
		"MaxTranslateBatch (design §4.4)":                {MaxTranslateBatch, 50},
		"TranslationAutoMinConfidence (§3, 0.80)":        {TranslationAutoMinConfidence, 80},
		"TranslationAutoMinLetters (§3)":                 {TranslationAutoMinLetters, 12},
		"TranslationAutoMaxAttempts (§3)":                {TranslationAutoMaxAttempts, 3},
		"TranslationRecoveryWindowSeconds (§7, 24 h)":    {TranslationRecoveryWindowSeconds, 86400},
		"TranslationRerequestMinMS (§4.5)":               {TranslationRerequestMinMS, 5000},
		"TranslationRerequestMaxMS (§4.5)":               {TranslationRerequestMaxMS, 60000},
		"MaxTranslationRequestIDBytes (matches pattern)": {MaxTranslationRequestIDBytes, 64},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %d, want %d", name, got[0], got[1])
		}
	}
	if !strings.Contains(TranslationRequestIDPattern, "{1,64}") {
		t.Errorf("TranslationRequestIDPattern %q does not bound to MaxTranslationRequestIDBytes", TranslationRequestIDPattern)
	}
}

func TestValidLanguageTag(t *testing.T) {
	tests := []struct {
		tag  string
		want bool
	}{
		{"en", true},
		{"fil", true},
		{"zh-Hant", true},
		{"pt-BR", true},
		{"es-419", true},
		{"sr-Latn-RS", true},
		{"", false},
		{"e", false},
		{"engl", false},
		{"EN", false},
		{"pt-br", false},
		{"zh-hant", false},
		{"en_US", false},
		{"auto", false},
		{"en-US-x-private", false},
		{"de-DE-1996", false},
		{"en-", false},
		{" en", false},
		{"en\n", false},
	}
	for _, tt := range tests {
		if got := ValidLanguageTag(tt.tag); got != tt.want {
			t.Errorf("ValidLanguageTag(%q) = %v, want %v", tt.tag, got, tt.want)
		}
	}
}

func validTranslateRequest() TranslateMessagesRequestV1 {
	return TranslateMessagesRequestV1{RequestID: "r-1", Target: "en", MessageIDs: []int64{1, 2}, Mode: TranslationModeAuto}
}

func TestTranslateMessagesRequestValidate(t *testing.T) {
	ids := func(n int) []int64 {
		out := make([]int64, n)
		for i := range out {
			out[i] = int64(i + 1)
		}
		return out
	}
	tests := []struct {
		name    string
		mut     func(*TranslateMessagesRequestV1)
		wantErr string
	}{
		{name: "valid", mut: func(*TranslateMessagesRequestV1) {}},
		{name: "50 ids", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = ids(50) }},
		{name: "51 ids", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = ids(51) }, wantErr: "1 to 50 ids"},
		{name: "no ids", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = nil }, wantErr: "1 to 50 ids"},
		{name: "zero id", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = []int64{0} }, wantErr: "not a positive id"},
		{name: "id past 2^53", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = []int64{1 << 53} }, wantErr: "not a positive id"},
		{name: "duplicate id", mut: func(r *TranslateMessagesRequestV1) { r.MessageIDs = []int64{3, 3} }, wantErr: "listed twice"},
		{name: "bad tag", mut: func(r *TranslateMessagesRequestV1) { r.Target = "english" }, wantErr: "not a language tag"},
		{name: "auto source", mut: func(r *TranslateMessagesRequestV1) { r.Target = "auto" }, wantErr: "not a language tag"},
		{name: "empty target", mut: func(r *TranslateMessagesRequestV1) { r.Target = "" }, wantErr: "not a language tag"},
		{name: "no request id", mut: func(r *TranslateMessagesRequestV1) { r.RequestID = "" }, wantErr: "request_id"},
		{name: "request id too long", mut: func(r *TranslateMessagesRequestV1) { r.RequestID = strings.Repeat("a", 65) }, wantErr: "request_id"},
		{name: "request id with space", mut: func(r *TranslateMessagesRequestV1) { r.RequestID = "a b" }, wantErr: "request_id"},
		{name: "bad mode", mut: func(r *TranslateMessagesRequestV1) { r.Mode = "eager" }, wantErr: "mode"},
		{name: "retry explicit", mut: func(r *TranslateMessagesRequestV1) { r.Mode, r.Retry = TranslationModeExplicit, true }},
		{name: "retry auto", mut: func(r *TranslateMessagesRequestV1) { r.Retry = true }, wantErr: "explicit requests only"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := validTranslateRequest()
			tt.mut(&r)
			checkErr(t, r.Validate(), tt.wantErr)
		})
	}
}

func validTranslation() MessageTranslationV1 {
	confidence := 90
	return MessageTranslationV1{
		Kind: TranslationMessageChannel, ChannelID: 7, MessageID: 42, Revision: 1765622336789,
		Target: "en", RequestID: "r-1", State: TranslationStateTranslated,
		SourceLang: "es", Confidence: &confidence,
		Parts:    []TranslationPartV1{{Kind: TranslationPartText, Text: "hello"}},
		Provider: TranslationProviderV1{ID: "p1", Locality: TranslationLocalitySelfHosted, Endpoint: "http://10.0.0.5:5000/"},
	}
}

// asState turns the valid translated item into a bare item of state s.
func asState(s TranslationState) func(*MessageTranslationV1) {
	return func(m *MessageTranslationV1) {
		m.State, m.SourceLang, m.Confidence, m.Parts = s, "", nil, nil
	}
}

func TestMessageTranslationValidate(t *testing.T) {
	intp := func(v int) *int { return &v }
	tests := []struct {
		name    string
		mut     func(*MessageTranslationV1)
		wantErr string
	}{
		{name: "translated", mut: func(*MessageTranslationV1) {}},
		{name: "dm kind", mut: func(m *MessageTranslationV1) { m.Kind, m.ChannelID, m.ConversationID = TranslationMessageDM, 0, 31 }},
		{name: "dm kind with channel id", mut: func(m *MessageTranslationV1) { m.Kind, m.ConversationID = TranslationMessageDM, 31 }, wantErr: "no channel_id"},
		{name: "dm kind without conversation", mut: func(m *MessageTranslationV1) { m.Kind = TranslationMessageDM }, wantErr: "positive conversation_id"},
		{name: "channel kind with conversation id", mut: func(m *MessageTranslationV1) { m.ConversationID = 31 }, wantErr: "no conversation_id"},
		{name: "direct is not a kind", mut: func(m *MessageTranslationV1) { m.Kind = "direct" }, wantErr: "kind"},
		{name: "bad target", mut: func(m *MessageTranslationV1) { m.Target = "en_GB" }, wantErr: "not a language tag"},
		{name: "bad source", mut: func(m *MessageTranslationV1) { m.SourceLang = "Spanish" }, wantErr: "not a language tag"},
		{name: "no channel", mut: func(m *MessageTranslationV1) { m.ChannelID = 0 }, wantErr: "positive channel_id"},
		{name: "no message", mut: func(m *MessageTranslationV1) { m.MessageID = -1 }, wantErr: "message_id"},
		{name: "no revision", mut: func(m *MessageTranslationV1) { m.Revision = 0 }, wantErr: "revision"},
		{name: "bad request id", mut: func(m *MessageTranslationV1) { m.RequestID = "a/b" }, wantErr: "request_id"},
		{name: "bad state", mut: func(m *MessageTranslationV1) { m.State = "done" }, wantErr: "state"},
		{name: "translated without parts", mut: func(m *MessageTranslationV1) { m.Parts = nil }, wantErr: "needs parts"},
		{name: "translated without source", mut: func(m *MessageTranslationV1) { m.SourceLang, m.Confidence = "", nil }, wantErr: "needs source_lang"},
		{name: "text without translated: pending", mut: func(m *MessageTranslationV1) { m.State = TranslationStatePending }, wantErr: "carries no parts"},
		{name: "text without translated: same language", mut: func(m *MessageTranslationV1) { m.State = TranslationStateSameLanguage }, wantErr: "carries no parts"},
		{name: "text without translated: failed", mut: func(m *MessageTranslationV1) {
			m.State, m.Reason = TranslationStateFailed, TranslationReasonProviderError
		}, wantErr: "carries no parts"},
		{name: "empty parts without translated", mut: func(m *MessageTranslationV1) {
			asState(TranslationStatePending)(m)
			m.Parts = []TranslationPartV1{}
		}, wantErr: "carries no parts"},
		{name: "confidence over 100", mut: func(m *MessageTranslationV1) { m.Confidence = intp(101) }, wantErr: "0 to 100"},
		{name: "confidence negative", mut: func(m *MessageTranslationV1) { m.Confidence = intp(-1) }, wantErr: "0 to 100"},
		{name: "confidence zero", mut: func(m *MessageTranslationV1) { m.Confidence = intp(0) }},
		{name: "confidence without source", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateUncertain)(m)
			m.Confidence = intp(30)
		}, wantErr: "needs source_lang"},
		{name: "uncertain bare", mut: asState(TranslationStateUncertain)},
		{name: "uncertain with detection", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateUncertain)(m)
			m.SourceLang, m.Confidence = "es", intp(40)
		}},
		{name: "same language needs source", mut: asState(TranslationStateSameLanguage), wantErr: "needs source_lang"},
		{name: "unsupported needs source", mut: asState(TranslationStateUnsupportedLanguage), wantErr: "needs source_lang"},
		{name: "unsupported", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateUnsupportedLanguage)(m)
			m.SourceLang = "eo"
		}},
		{name: "no text", mut: asState(TranslationStateNoText)},
		{name: "not translatable", mut: asState(TranslationStateNotTranslatable)},
		{name: "translation off", mut: asState(TranslationStateTranslationOff)},
		{name: "remote not allowed", mut: asState(TranslationStateRemoteNotAllowed)},
		{name: "remote not allowed carries no detection", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateRemoteNotAllowed)(m)
			m.SourceLang = "es"
		}, wantErr: "carries no detection"},
		{name: "not found", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateNotFound)(m)
			m.Revision = 0
		}},
		{name: "not found carries no revision", mut: asState(TranslationStateNotFound), wantErr: "carries no revision"},
		{name: "not found carries no detection", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateNotFound)(m)
			m.Revision, m.SourceLang = 0, "es"
		}, wantErr: "carries no detection"},
		{name: "pending", mut: asState(TranslationStatePending)},
		{name: "pending with retry after", mut: func(m *MessageTranslationV1) {
			asState(TranslationStatePending)(m)
			m.RetryAfterMS = 5000
		}},
		{name: "failed needs reason", mut: asState(TranslationStateFailed), wantErr: "needs a recognized reason"},
		{name: "failed unknown reason", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateFailed)(m)
			m.Reason = "gremlins"
		}, wantErr: "needs a recognized reason"},
		{name: "failed", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateFailed)(m)
			m.Reason, m.RetryAfterMS = TranslationReasonProviderUnavailable, 60000
		}},
		{name: "reason without failed", mut: func(m *MessageTranslationV1) { m.Reason = TranslationReasonMarkupLost }, wantErr: "carries no reason"},
		{name: "rate limited needs retry after", mut: asState(TranslationStateRateLimited), wantErr: "needs retry_after_ms"},
		{name: "limit reached needs retry after", mut: asState(TranslationStateLimitReached), wantErr: "needs retry_after_ms"},
		{name: "rate limited", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateRateLimited)(m)
			m.RetryAfterMS = 1000
		}},
		{name: "retry after on translated", mut: func(m *MessageTranslationV1) { m.RetryAfterMS = 1 }, wantErr: "carries no retry_after_ms"},
		{name: "retry after negative", mut: func(m *MessageTranslationV1) {
			asState(TranslationStatePending)(m)
			m.RetryAfterMS = -1
		}, wantErr: "retry_after_ms must be 0 to"},
		{name: "retry after at the bound", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateLimitReached)(m)
			m.RetryAfterMS = MaxTranslationRetryAfterMS
		}},
		{name: "retry after past the bound", mut: func(m *MessageTranslationV1) {
			asState(TranslationStateLimitReached)(m)
			m.RetryAfterMS = MaxTranslationRetryAfterMS + 1
		}, wantErr: "retry_after_ms must be 0 to"},
		{name: "bad part", mut: func(m *MessageTranslationV1) { m.Parts = []TranslationPartV1{{Kind: "html", Text: "x"}} }, wantErr: "part kind"},
		{name: "empty text part", mut: func(m *MessageTranslationV1) { m.Parts = []TranslationPartV1{{Kind: TranslationPartText}} }, wantErr: "needs text"},
		{name: "text part with parts", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartLink, Text: "https://x.example", Parts: []TranslationSpoilerPartV1{{Kind: TranslationPartText, Text: "y"}}}}
		}, wantErr: "carries no parts"},
		{name: "spoiler", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartSpoiler, Parts: []TranslationSpoilerPartV1{{Kind: TranslationPartMention, Text: "@ada"}}}}
		}},
		{name: "empty spoiler", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartSpoiler}}
		}, wantErr: "spoiler part needs parts"},
		{name: "spoiler with text", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartSpoiler, Text: "x", Parts: []TranslationSpoilerPartV1{{Kind: TranslationPartText, Text: "y"}}}}
		}, wantErr: "carries no text"},
		{name: "nested spoiler", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartSpoiler, Parts: []TranslationSpoilerPartV1{{Kind: TranslationPartSpoiler, Text: "y"}}}}
		}, wantErr: "spoiler's part kind"},
		{name: "spoiler part without text", mut: func(m *MessageTranslationV1) {
			m.Parts = []TranslationPartV1{{Kind: TranslationPartSpoiler, Parts: []TranslationSpoilerPartV1{{Kind: TranslationPartText}}}}
		}, wantErr: "needs text"},
		{name: "no provider", mut: func(m *MessageTranslationV1) { m.Provider = TranslationProviderV1{} }, wantErr: "provider id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validTranslation()
			tt.mut(&m)
			checkErr(t, m.Validate(), tt.wantErr)
		})
	}
}

func TestTranslationProviderValidate(t *testing.T) {
	tests := []struct {
		name     string
		locality TranslationLocality
		endpoint string
		wantErr  string
	}{
		{name: "self hosted http", locality: TranslationLocalitySelfHosted, endpoint: "http://libretranslate:5000/"},
		{name: "hosted https with path", locality: TranslationLocalityHosted, endpoint: "https://api.example/v2/translate"},
		{name: "hosted http", locality: TranslationLocalityHosted, endpoint: "http://api.example/", wantErr: "must be https"},
		{name: "bad locality", locality: "local", endpoint: "http://x/", wantErr: "locality"},
		{name: "ftp", locality: TranslationLocalitySelfHosted, endpoint: "ftp://x/", wantErr: "http or https"},
		{name: "no host", locality: TranslationLocalitySelfHosted, endpoint: "http:///path", wantErr: "scheme, host, port and path only"},
		{name: "user info", locality: TranslationLocalitySelfHosted, endpoint: "http://user@x/", wantErr: "scheme, host, port and path only"},
		{name: "query", locality: TranslationLocalitySelfHosted, endpoint: "http://x/?api_key=secret", wantErr: "scheme, host, port and path only"},
		{name: "fragment", locality: TranslationLocalitySelfHosted, endpoint: "http://x/#a", wantErr: "scheme, host, port and path only"},
		{name: "empty", locality: TranslationLocalitySelfHosted, endpoint: "", wantErr: "endpoint must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := TranslationProviderV1{ID: "p1", Locality: tt.locality, Endpoint: tt.endpoint}
			checkErr(t, p.Validate(), tt.wantErr)
		})
	}
	long := TranslationProviderV1{ID: strings.Repeat("a", MaxTranslationProviderIDBytes+1), Locality: TranslationLocalitySelfHosted, Endpoint: "http://x/"}
	checkErr(t, long.Validate(), "provider id")
}

func TestTranslationPreferencesValidate(t *testing.T) {
	many := make([]string, 0, MaxTranslationNeverTranslate+1)
	for a := 'a'; a <= 'z' && len(many) <= MaxTranslationNeverTranslate; a++ {
		for b := 'a'; b <= 'z' && len(many) <= MaxTranslationNeverTranslate; b++ {
			many = append(many, string([]rune{a, b}))
		}
	}
	tests := []struct {
		name    string
		p       TranslationPreferencesV1
		wantErr string
	}{
		{name: "default", p: DefaultTranslationPreferences()},
		{name: "target only", p: TranslationPreferencesV1{Target: "fr"}},
		{name: "auto", p: TranslationPreferencesV1{Target: "fr", Auto: true, NeverTranslate: []string{"fr", "en"}}},
		{name: "auto without target", p: TranslationPreferencesV1{Auto: true}, wantErr: "auto needs a target"},
		{name: "bad target", p: TranslationPreferencesV1{Target: "French"}, wantErr: "not a language tag"},
		{name: "bad never translate", p: TranslationPreferencesV1{NeverTranslate: []string{"en", "EN"}}, wantErr: "not a language tag"},
		{name: "duplicate never translate", p: TranslationPreferencesV1{NeverTranslate: []string{"en", "en"}}, wantErr: "twice"},
		{name: "too many never translate", p: TranslationPreferencesV1{NeverTranslate: many}, wantErr: "at most 64"},
		{name: "long ack", p: TranslationPreferencesV1{DisclosureAckProviderID: strings.Repeat("a", MaxTranslationProviderIDBytes+1)}, wantErr: "provider ids"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErr(t, tt.p.Validate(), tt.wantErr)
		})
	}
}

func TestTranslationSettingsValidate(t *testing.T) {
	valid := func() TranslationSettingsV1 {
		return TranslationSettingsV1{
			Enabled: true, ProviderID: "p1", Locality: TranslationLocalitySelfHosted, Endpoint: "http://x:5000/",
			Languages: []TranslationLanguageV1{{Code: "en", Targets: []string{"es"}}},
		}
	}
	tests := []struct {
		name    string
		mut     func(*TranslationSettingsV1)
		wantErr string
	}{
		{name: "valid", mut: func(*TranslationSettingsV1) {}},
		{name: "languages unknown", mut: func(s *TranslationSettingsV1) { s.Languages = nil }},
		{name: "hosted enabled without retention", mut: func(s *TranslationSettingsV1) {
			s.Locality, s.Endpoint = TranslationLocalityHosted, "https://api.example/"
		}, wantErr: "needs provider_retention"},
		{name: "hosted disabled without retention", mut: func(s *TranslationSettingsV1) {
			s.Enabled, s.Locality, s.Endpoint = false, TranslationLocalityHosted, "https://api.example/"
		}},
		{name: "hosted with retention", mut: func(s *TranslationSettingsV1) {
			s.Locality, s.Endpoint, s.ProviderRetention = TranslationLocalityHosted, "https://api.example/", "30 days"
		}},
		{name: "retention too long", mut: func(s *TranslationSettingsV1) {
			s.ProviderRetention = strings.Repeat("x", MaxTranslationProviderRetentionBytes+1)
		}, wantErr: "provider_retention is at most"},
		{name: "bad language code", mut: func(s *TranslationSettingsV1) { s.Languages[0].Code = "english" }, wantErr: "not a language tag"},
		{name: "bad target", mut: func(s *TranslationSettingsV1) { s.Languages[0].Targets = []string{"es_ES"} }, wantErr: "not a language tag"},
		{name: "no targets", mut: func(s *TranslationSettingsV1) { s.Languages[0].Targets = nil }, wantErr: "targets"},
		{name: "duplicate source", mut: func(s *TranslationSettingsV1) { s.Languages = append(s.Languages, s.Languages[0]) }, wantErr: "listed twice"},
		{name: "negative cap", mut: func(s *TranslationSettingsV1) { s.HostedUserDailyChars = -1 }, wantErr: "caps must be 0 to"},
		{name: "cap at the safe integer", mut: func(s *TranslationSettingsV1) { s.HostedServerMonthlyChars = MaxTranslationChars }},
		{name: "cap past the safe integer", mut: func(s *TranslationSettingsV1) { s.HostedServerMonthlyChars = MaxTranslationChars + 1 }, wantErr: "caps must be 0 to"},
		{name: "hosted enabled with blank retention", mut: func(s *TranslationSettingsV1) {
			s.Locality, s.Endpoint, s.ProviderRetention = TranslationLocalityHosted, "https://api.example/", " \t\n "
		}, wantErr: "needs provider_retention"},
		{name: "no provider id", mut: func(s *TranslationSettingsV1) { s.ProviderID = "" }, wantErr: "provider id"},
		{name: "epoch", mut: func(s *TranslationSettingsV1) { s.ProviderEpoch = 7 }},
		{name: "negative epoch", mut: func(s *TranslationSettingsV1) { s.ProviderEpoch = -1 }, wantErr: "provider_epoch"},
		{name: "epoch past the safe integer", mut: func(s *TranslationSettingsV1) { s.ProviderEpoch = MaxTranslationChars + 1 }, wantErr: "provider_epoch"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()
			tt.mut(&s)
			checkErr(t, s.Validate(), tt.wantErr)
		})
	}
}

func TestTranslationFramesValidate(t *testing.T) {
	ready := func(mut func(*MessageTranslationV1)) TranslationReadyV1 {
		m := validTranslation()
		mut(&m)
		return TranslationReadyV1{Schema: TranslationReadySchemaV1, Translation: m}
	}
	readyTests := []struct {
		name    string
		f       TranslationReadyV1
		wantErr string
	}{
		{name: "translated", f: ready(func(*MessageTranslationV1) {})},
		{name: "wrong schema", f: TranslationReadyV1{Schema: "conch.translation_ready.v2", Translation: validTranslation()}, wantErr: "schema must be"},
		{name: "pending is not a completion", f: ready(asState(TranslationStatePending)), wantErr: "does not carry a pending"},
		{name: "not found is not sent", f: ready(func(m *MessageTranslationV1) {
			asState(TranslationStateNotFound)(m)
			m.Revision = 0
		}), wantErr: "does not carry a not_found"},
		{name: "invalid item", f: ready(func(m *MessageTranslationV1) { m.Parts = nil }), wantErr: "needs parts"},
	}
	for _, tt := range readyTests {
		t.Run("ready "+tt.name, func(t *testing.T) {
			checkErr(t, tt.f.Validate(), tt.wantErr)
		})
	}

	resetTests := []struct {
		name    string
		f       TranslationResetV1
		wantErr string
	}{
		{name: "server", f: TranslationResetV1{Scope: TranslationResetServer, Reason: TranslationResetProviderChanged}},
		{name: "channel", f: TranslationResetV1{Scope: TranslationResetChannel, ChannelID: 7, Reason: TranslationResetOff}},
		{name: "dm", f: TranslationResetV1{Scope: TranslationResetDM, ConversationID: 31, Reason: TranslationResetOff}},
		{name: "server with id", f: TranslationResetV1{Scope: TranslationResetServer, ChannelID: 7, Reason: TranslationResetOff}, wantErr: "carries no channel_id"},
		{name: "channel by conversation id", f: TranslationResetV1{Scope: TranslationResetChannel, ConversationID: 7, Reason: TranslationResetOff}, wantErr: "positive channel_id"},
		{name: "dm by channel id", f: TranslationResetV1{Scope: TranslationResetDM, ChannelID: 31, Reason: TranslationResetOff}, wantErr: "positive conversation_id"},
		{name: "channel without id", f: TranslationResetV1{Scope: TranslationResetChannel, Reason: TranslationResetOff}, wantErr: "positive channel_id"},
		{name: "bad scope", f: TranslationResetV1{Scope: "net", ChannelID: 7, Reason: TranslationResetOff}, wantErr: "scope"},
		{name: "bad reason", f: TranslationResetV1{Scope: TranslationResetServer, Reason: "bored"}, wantErr: "reason"},
		{name: "server provider_changed with epoch", f: TranslationResetV1{Scope: TranslationResetServer, Reason: TranslationResetProviderChanged, ProviderEpoch: 4}},
		{name: "epoch on off", f: TranslationResetV1{Scope: TranslationResetServer, Reason: TranslationResetOff, ProviderEpoch: 4}, wantErr: "carries provider_epoch"},
		{name: "epoch on channel", f: TranslationResetV1{Scope: TranslationResetChannel, ChannelID: 7, Reason: TranslationResetProviderChanged, ProviderEpoch: 4}, wantErr: "carries provider_epoch"},
		{name: "negative epoch", f: TranslationResetV1{Scope: TranslationResetServer, Reason: TranslationResetProviderChanged, ProviderEpoch: -1}, wantErr: "provider_epoch must be"},
	}
	for _, tt := range resetTests {
		t.Run("reset "+tt.name, func(t *testing.T) {
			f := tt.f
			f.Schema = TranslationResetSchemaV1
			checkErr(t, f.Validate(), tt.wantErr)
		})
	}
	wrong := TranslationResetV1{Schema: "conch.translation_reset.v0", Scope: TranslationResetServer, Reason: TranslationResetOff}
	checkErr(t, wrong.Validate(), "schema must be")
}

// The optional fields stay off the wire when unset, so a pending item or a
// default preference carries nothing it does not mean.
func TestTranslationOmitsUnsetFields(t *testing.T) {
	m := validTranslation()
	asState(TranslationStatePending)(&m)
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"source_lang", "confidence", "parts", "reason", "retry_after_ms"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Errorf("pending item %s carries %q", raw, key)
		}
	}
	raw, err = json.Marshal(DefaultTranslationPreferences())
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"auto":false}` {
		t.Errorf("default preferences = %s, want {\"auto\":false}", raw)
	}
}

func TestTranslateMessagesResponseValidate(t *testing.T) {
	item := func(id int64) MessageTranslationV1 {
		m := validTranslation()
		m.MessageID = id
		return m
	}
	many := make([]MessageTranslationV1, MaxTranslateBatch+1)
	for i := range many {
		many[i] = item(int64(i + 1))
	}
	tests := []struct {
		name    string
		r       TranslateMessagesResponseV1
		wantErr string
	}{
		{name: "one", r: TranslateMessagesResponseV1{Translations: []MessageTranslationV1{item(1)}}},
		{name: "fifty", r: TranslateMessagesResponseV1{Translations: many[:MaxTranslateBatch]}},
		{name: "none", r: TranslateMessagesResponseV1{Translations: []MessageTranslationV1{}}, wantErr: "1 to 50 items"},
		{name: "nil", r: TranslateMessagesResponseV1{}, wantErr: "1 to 50 items"},
		{name: "fifty-one", r: TranslateMessagesResponseV1{Translations: many}, wantErr: "1 to 50 items"},
		{name: "a message twice", r: TranslateMessagesResponseV1{Translations: []MessageTranslationV1{item(4), item(5), item(4)}}, wantErr: "answers message 4 twice"},
		{name: "an invalid item", r: TranslateMessagesResponseV1{Translations: []MessageTranslationV1{asPending(item(1))}}, wantErr: "carries no parts"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErr(t, tt.r.Validate(), tt.wantErr)
		})
	}
}

// asPending is m in state pending, parts and all, which Validate refuses.
func asPending(m MessageTranslationV1) MessageTranslationV1 {
	m.State = TranslationStatePending
	return m
}

func TestPutTranslationSettingsRequestDecode(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    PutTranslationSettingsRequestV1
		wantErr string
	}{
		{name: "both on", body: `{"enabled":true,"hosted_private":true}`, want: PutTranslationSettingsRequestV1{Enabled: true, HostedPrivate: true}},
		{name: "both off", body: `{"enabled":false,"hosted_private":false}`, want: PutTranslationSettingsRequestV1{}},
		{name: "empty", body: `{}`, wantErr: "needs both"},
		{name: "enabled only", body: `{"enabled":true}`, wantErr: "needs both"},
		{name: "hosted private only", body: `{"hosted_private":false}`, wantErr: "needs both"},
		{name: "null", body: `{"enabled":null,"hosted_private":false}`, wantErr: "needs both"},
		{name: "unknown key", body: `{"enabled":true,"hosted_private":false,"provider":"x"}`, wantErr: "unknown field"},
		{name: "not a bool", body: `{"enabled":"yes","hosted_private":false}`, wantErr: "cannot unmarshal"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got PutTranslationSettingsRequestV1
			err := json.Unmarshal([]byte(tt.body), &got)
			checkErr(t, err, tt.wantErr)
			if tt.wantErr == "" && got != tt.want {
				t.Errorf("decoded %+v, want %+v", got, tt.want)
			}
		})
	}
	// Encoding is unchanged: both keys, always.
	raw, err := json.Marshal(PutTranslationSettingsRequestV1{})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"enabled":false,"hosted_private":false}` {
		t.Errorf("encoded %s", raw)
	}
}

// TestTranslationFixturesHaveTSFamilies fails when a translation fixture is
// not in a TSTypes family, so removing a row from ts.go cannot quietly take
// its fixtures out of the web client's check (schema.test.ts checks only the
// families the generated list names).
func TestTranslationFixturesHaveTSFamilies(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*transl*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no translation fixtures found")
	}
	for _, file := range files {
		base := filepath.Base(file)
		if strings.HasPrefix(base, "error-") {
			continue // the error family, checked as ErrorV0
		}
		found := false
		for _, row := range TSTypes {
			if row.Family != "" && (base == row.Family+".json" || strings.HasPrefix(base, row.Family+"-")) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s is in no TSTypes family, so the web client never checks it", base)
		}
	}
}
