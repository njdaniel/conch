package schema

import (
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
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.payload.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}
