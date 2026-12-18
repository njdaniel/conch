package schema

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestHookGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "create request", file: "create-hook-request-v1.json", new: func() any { return &CreateHookRequest{} }},
		{name: "create request with label", file: "create-hook-request-v1-labeled.json", new: func() any { return &CreateHookRequest{} }},
		{name: "create response", file: "create-hook-response-v1.json", new: func() any { return &CreateHookResponse{} }},
		{name: "create response with id", file: "create-hook-response-v1-with-id.json", new: func() any { return &CreateHookResponse{} }},
		{name: "hook", file: "hook-v1.json", new: func() any { return &HookV1{} }},
		{name: "hook revoked", file: "hook-v1-revoked.json", new: func() any { return &HookV1{} }},
		{name: "list", file: "list-hooks-response-v1.json", new: func() any { return &ListHooksResponseV1{} }},
		{name: "list empty", file: "list-hooks-response-v1-empty.json", new: func() any { return &ListHooksResponseV1{} }},
		{name: "create request with format", file: "create-hook-request-v1-discord.json", new: func() any { return &CreateHookRequest{} }},
		{name: "hook with format", file: "hook-v1-slack.json", new: func() any { return &HookV1{} }},
		{name: "discord payload", file: "discord-webhook-payload-v1.json", new: func() any { return &DiscordWebhookPayloadV1{} }},
		{name: "discord wait answer", file: "discord-webhook-message-v1.json", new: func() any { return &DiscordWebhookMessageV1{} }},
		{name: "slack payload", file: "slack-webhook-payload-v1.json", new: func() any { return &SlackWebhookPayloadV1{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

func TestCreateHookRequestValidate(t *testing.T) {
	tests := []struct {
		name    string
		label   string
		wantErr bool
	}{
		{"no label", "", false},
		{"short label", "ci builds", false},
		{"max length", strings.Repeat("a", MaxHookLabelLength), false},
		{"too long", strings.Repeat("a", MaxHookLabelLength+1), true},
		{"multibyte counted in characters", strings.Repeat("é", MaxHookLabelLength), false},
		{"invalid utf-8", "bad\xff", true},
		{"newline", "ci\nbuilds", true},
		{"escape sequence", "ci\x1b[31m", true},
		{"tab", "ci\tbuilds", true},
		{"line separator", "ci\u2028builds", true},
		{"bidi override", "ci\u202ebuilds", true},
		{"leading space", " ci", true},
		{"trailing space", "ci ", true},
		{"punctuation and spaces are fine", "CI: nightly builds (eu-west)", false},
		{"unicode label", "夜間ビルド", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CreateHookRequest{Channel: "c", Principal: 1, Label: tt.label}.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestHookCompatDecodeCounts: every list in a vendor body is refused while
// decoding, at the first element over its count, with a CountError; at the
// count, null and absent it decodes.
func TestHookCompatDecodeCounts(t *testing.T) {
	array := func(elem string, n int) string {
		return "[" + strings.TrimSuffix(strings.Repeat(elem+",", n), ",") + "]"
	}
	tests := []struct {
		name    string
		body    string
		new     func() any
		wantErr bool
	}{
		{"embeds at the count", `{"embeds":` + array(`{}`, MaxDiscordWebhookEmbeds) + `}`, func() any { return &DiscordWebhookPayloadV1{} }, false},
		{"embeds over", `{"embeds":` + array(`{}`, MaxDiscordWebhookEmbeds+1) + `}`, func() any { return &DiscordWebhookPayloadV1{} }, true},
		{"embed fields over", `{"embeds":[{"fields":` + array(`{}`, MaxDiscordWebhookEmbedFields+1) + `}]}`, func() any { return &DiscordWebhookPayloadV1{} }, true},
		{"blocks at the count", `{"blocks":` + array(`{"type":"divider"}`, MaxSlackWebhookBlocks) + `}`, func() any { return &SlackWebhookPayloadV1{} }, false},
		{"blocks over", `{"blocks":` + array(`{}`, MaxSlackWebhookBlocks+1) + `}`, func() any { return &SlackWebhookPayloadV1{} }, true},
		{"section fields over", `{"blocks":[{"fields":` + array(`{}`, MaxSlackWebhookSectionFields+1) + `}]}`, func() any { return &SlackWebhookPayloadV1{} }, true},
		{"elements at the count", `{"blocks":[{"elements":` + array(`0`, MaxSlackWebhookBlockElements) + `}]}`, func() any { return &SlackWebhookPayloadV1{} }, false},
		{"elements over", `{"blocks":[{"elements":` + array(`0`, MaxSlackWebhookBlockElements+1) + `}]}`, func() any { return &SlackWebhookPayloadV1{} }, true},
		{"attachments over", `{"attachments":` + array(`{}`, MaxSlackWebhookAttachments+1) + `}`, func() any { return &SlackWebhookPayloadV1{} }, true},
		{"attachment fields over", `{"attachments":[{"fields":` + array(`{}`, MaxSlackWebhookAttachmentFields+1) + `}]}`, func() any { return &SlackWebhookPayloadV1{} }, true},
		{"null lists", `{"embeds":null}`, func() any { return &DiscordWebhookPayloadV1{} }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := json.Unmarshal([]byte(tt.body), tt.new())
			var over *CountError
			if tt.wantErr != errors.As(err, &over) {
				t.Errorf("Unmarshal = %v, want a CountError %v", err, tt.wantErr)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("Unmarshal = %v, want nil", err)
			}
		})
	}
	// A list that is not an array is an error, not a CountError.
	if err := json.Unmarshal([]byte(`{"embeds":{}}`), &DiscordWebhookPayloadV1{}); err == nil {
		t.Error("embeds as an object decoded, want an error")
	}
}

func TestHookFormatValidate(t *testing.T) {
	tests := []struct {
		format  HookFormat
		want    HookFormat
		wantErr bool
	}{
		{"", HookFormatConch, false},
		{HookFormatConch, HookFormatConch, false},
		{HookFormatDiscord, HookFormatDiscord, false},
		{HookFormatSlack, HookFormatSlack, false},
		{"Discord", "Discord", true},
		{"teams", "teams", true},
	}
	for _, tt := range tests {
		t.Run(string(tt.format), func(t *testing.T) {
			if got := tt.format.Normalize(); got != tt.want {
				t.Errorf("Normalize() = %q, want %q", got, tt.want)
			}
			err := CreateHookRequest{Channel: "c", Principal: 1, Format: tt.format}.Validate()
			if (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestHookCompatPayloadCounts(t *testing.T) {
	embeds := func(n, fields int) []DiscordEmbedV1 {
		out := make([]DiscordEmbedV1, n)
		for i := range out {
			out[i].Fields = make([]DiscordEmbedFieldV1, fields)
		}
		return out
	}
	blocks := func(n, fields int) []SlackBlockV1 {
		out := make([]SlackBlockV1, n)
		for i := range out {
			out[i] = SlackBlockV1{Type: "section", Fields: make([]SlackTextV1, fields)}
		}
		return out
	}
	tests := []struct {
		name    string
		payload interface{ Validate() error }
		wantErr bool
	}{
		{"discord at the limits", DiscordWebhookPayloadV1{Embeds: embeds(MaxDiscordWebhookEmbeds, MaxDiscordWebhookEmbedFields)}, false},
		{"discord too many embeds", DiscordWebhookPayloadV1{Embeds: embeds(MaxDiscordWebhookEmbeds+1, 0)}, true},
		{"discord too many fields", DiscordWebhookPayloadV1{Embeds: embeds(1, MaxDiscordWebhookEmbedFields+1)}, true},
		{"slack at the limits", SlackWebhookPayloadV1{
			Blocks:      blocks(MaxSlackWebhookBlocks, MaxSlackWebhookSectionFields),
			Attachments: make([]SlackAttachmentV1, MaxSlackWebhookAttachments),
		}, false},
		{"slack too many blocks", SlackWebhookPayloadV1{Blocks: blocks(MaxSlackWebhookBlocks+1, 0)}, true},
		{"slack too many section fields", SlackWebhookPayloadV1{Blocks: blocks(1, MaxSlackWebhookSectionFields+1)}, true},
		{"slack too many attachments", SlackWebhookPayloadV1{Attachments: make([]SlackAttachmentV1, MaxSlackWebhookAttachments+1)}, true},
		{"slack too many block elements", SlackWebhookPayloadV1{Blocks: []SlackBlockV1{{Type: "context", Elements: make([]json.RawMessage, MaxSlackWebhookBlockElements+1)}}}, true},
		{"slack too many attachment fields", SlackWebhookPayloadV1{Attachments: []SlackAttachmentV1{{Fields: make([]SlackAttachmentFieldV1, MaxSlackWebhookAttachmentFields+1)}}}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.payload.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
