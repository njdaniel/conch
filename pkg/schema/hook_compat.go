package schema

import (
	"encoding/json"
	"fmt"
)

// The shapes in this file are the parts of Discord's and Slack's
// incoming-webhook bodies that a hook of format HookFormatDiscord or
// HookFormatSlack reads (issue #3036, docs/design/webhook-adapter.md §13).
// They are decode-only subsets of a third party's shape, with one exception
// (DiscordWebhookMessageV1, the ?wait=true answer). Unlike every other
// request shape in this package they are decoded leniently: a sender's
// fields that are not declared here are ignored, and listed in
// docs/user/incoming-webhooks.md. That includes every display-name and
// avatar override (Discord username and avatar_url; Slack username,
// icon_emoji and icon_url): a hook always posts as its own principal (§13.3).

// Counts a vendor body may carry, each the vendor's own limit. Over one, the
// body is refused (Validate).
const (
	MaxDiscordWebhookEmbeds      = 10
	MaxDiscordWebhookEmbedFields = 25
	MaxSlackWebhookBlocks        = 50
	MaxSlackWebhookSectionFields = 10
	MaxSlackWebhookAttachments   = 100
)

// SlackWebhookOKBody is the text/plain body a Slack-format hook answers a
// successful post with, as Slack does.
const SlackWebhookOKBody = "ok"

// DiscordWebhookPayloadV1 is the part of a Discord execute-webhook body that
// a Discord-format hook reads.
type DiscordWebhookPayloadV1 struct {
	Content string           `json:"content,omitempty"`
	Embeds  []DiscordEmbedV1 `json:"embeds,omitempty"`
}

// DiscordEmbedV1 is the part of a Discord embed that is rendered: its title,
// link, description and fields. Colour, footer, images and the rest are
// ignored.
type DiscordEmbedV1 struct {
	Title       string                `json:"title,omitempty"`
	Description string                `json:"description,omitempty"`
	URL         string                `json:"url,omitempty"`
	Fields      []DiscordEmbedFieldV1 `json:"fields,omitempty"`
}

// DiscordEmbedFieldV1 is one name and value of an embed. Discord's inline
// flag is ignored: every field is rendered on its own lines.
type DiscordEmbedFieldV1 struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Validate reports whether p is within Discord's counts.
func (p DiscordWebhookPayloadV1) Validate() error {
	if len(p.Embeds) > MaxDiscordWebhookEmbeds {
		return fmt.Errorf("schema: a discord webhook body carries at most %d embeds", MaxDiscordWebhookEmbeds)
	}
	for i, e := range p.Embeds {
		if len(e.Fields) > MaxDiscordWebhookEmbedFields {
			return fmt.Errorf("schema: discord embed %d carries more than %d fields", i, MaxDiscordWebhookEmbedFields)
		}
	}
	return nil
}

// DiscordWebhookMessageV1 is the answer of a Discord-format hook to a post
// with ?wait=true: the part of Discord's message object that tools read back.
// Ids are decimal strings, as Discord's snowflakes are. ID is the Conch
// message id, ChannelID the Conch channel id and WebhookID the hook's id.
// Content and Embeds are what was accepted, not the rendered body. Type is
// always 0 (a default message). Timestamp is RFC 3339 in UTC.
type DiscordWebhookMessageV1 struct {
	ID        string                 `json:"id"`
	Type      int                    `json:"type"`
	ChannelID string                 `json:"channel_id"`
	WebhookID string                 `json:"webhook_id"`
	Content   string                 `json:"content"`
	Embeds    []DiscordEmbedV1       `json:"embeds"`
	Timestamp string                 `json:"timestamp"`
	Author    DiscordWebhookAuthorV1 `json:"author"`
}

// DiscordWebhookAuthorV1 is the author of a hook's message in a
// DiscordWebhookMessageV1: the hook itself, never a member. ID is the hook's
// id; Username is the hook's label, or DiscordWebhookDefaultUsername for a
// hook with none; Bot is always true.
type DiscordWebhookAuthorV1 struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Bot      bool   `json:"bot"`
}

// DiscordWebhookDefaultUsername is the author name of a ?wait=true answer
// for a hook that has no label.
const DiscordWebhookDefaultUsername = "Conch hook"

// SlackWebhookPayloadV1 is the part of a Slack incoming-webhook body that a
// Slack-format hook reads. Text is Slack's notification fallback when Blocks
// render something, and the message otherwise.
type SlackWebhookPayloadV1 struct {
	Text        string              `json:"text,omitempty"`
	Blocks      []SlackBlockV1      `json:"blocks,omitempty"`
	Attachments []SlackAttachmentV1 `json:"attachments,omitempty"`
}

// SlackBlockV1 is a Block Kit block. Only the header, section, context and
// divider types are rendered; others are ignored. Elements are kept raw:
// their shape depends on the block's type (a button's text is an object, a
// rich_text section nests further elements), and only the text objects of a
// context block are read, so an element of any other shape cannot make the
// body undecodable.
type SlackBlockV1 struct {
	Type     string            `json:"type"`
	Text     *SlackTextV1      `json:"text,omitempty"`
	Fields   []SlackTextV1     `json:"fields,omitempty"`
	Elements []json.RawMessage `json:"elements,omitempty"`
}

// SlackTextV1 is a Block Kit text object, of type "mrkdwn" or "plain_text".
type SlackTextV1 struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// SlackAttachmentV1 is the part of a legacy Slack attachment that is
// rendered. Fallback is used only when none of the others is set.
type SlackAttachmentV1 struct {
	Fallback  string                   `json:"fallback,omitempty"`
	Pretext   string                   `json:"pretext,omitempty"`
	Title     string                   `json:"title,omitempty"`
	TitleLink string                   `json:"title_link,omitempty"`
	Text      string                   `json:"text,omitempty"`
	Fields    []SlackAttachmentFieldV1 `json:"fields,omitempty"`
}

// SlackAttachmentFieldV1 is one title and value of an attachment. Slack's
// short flag is ignored.
type SlackAttachmentFieldV1 struct {
	Title string `json:"title"`
	Value string `json:"value"`
}

// Validate reports whether p is within Slack's counts.
func (p SlackWebhookPayloadV1) Validate() error {
	if len(p.Blocks) > MaxSlackWebhookBlocks {
		return fmt.Errorf("schema: a slack webhook body carries at most %d blocks", MaxSlackWebhookBlocks)
	}
	for i, b := range p.Blocks {
		if len(b.Fields) > MaxSlackWebhookSectionFields {
			return fmt.Errorf("schema: slack block %d carries more than %d fields", i, MaxSlackWebhookSectionFields)
		}
	}
	if len(p.Attachments) > MaxSlackWebhookAttachments {
		return fmt.Errorf("schema: a slack webhook body carries at most %d attachments", MaxSlackWebhookAttachments)
	}
	return nil
}
