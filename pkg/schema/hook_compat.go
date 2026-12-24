package schema

import (
	"bytes"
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
//
// Every array they declare is a bounded list type whose UnmarshalJSON
// refuses the body at the first element over its count, so a 1 MiB body of
// empty elements is refused after decoding at most the count, not every
// element (§13.7, the security review of #3064). Validate checks the same
// counts for a value built in Go.

// Counts a vendor body may carry, each the vendor's own limit where it has
// one. Over one, the body is refused.
const (
	MaxDiscordWebhookEmbeds      = 10
	MaxDiscordWebhookEmbedFields = 25
	MaxSlackWebhookBlocks        = 50
	MaxSlackWebhookSectionFields = 10
	// MaxSlackWebhookBlockElements bounds any block's elements. It is
	// Slack's largest per-block limit (an actions block's 25; a context
	// block's is 10), because elements are decoded before the block's type
	// is known, and refusing a valid actions block would refuse a body Slack
	// accepts.
	MaxSlackWebhookBlockElements = 25
	MaxSlackWebhookAttachments   = 100
	// MaxSlackWebhookAttachmentFields has no Slack limit to follow; it is
	// Discord's per-embed limit, ample for the alerting tools that use it.
	MaxSlackWebhookAttachmentFields = 25
)

// CountError is the error of a vendor body whose array holds more elements
// than its count allows.
type CountError struct {
	What string
	Max  int
}

func (e *CountError) Error() string {
	return fmt.Sprintf("schema: a webhook body carries at most %d %s", e.Max, e.What)
}

// decodeBoundedList decodes data, a JSON array or null, into a list of at
// most maxLen elements. It walks the array one element at a time and stops
// at element maxLen+1, so an over-long array costs at most maxLen decodes.
func decodeBoundedList[T any](data []byte, maxLen int, what string) ([]T, error) {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	open, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := open.(json.Delim); !ok || d != '[' {
		return nil, fmt.Errorf("schema: %s must be a JSON array", what)
	}
	out := make([]T, 0, min(maxLen, 16))
	for dec.More() {
		if len(out) == maxLen {
			return nil, &CountError{What: what, Max: maxLen}
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return out, nil
}

// DiscordEmbedListV1 is a body's embeds, at most MaxDiscordWebhookEmbeds.
type DiscordEmbedListV1 []DiscordEmbedV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *DiscordEmbedListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[DiscordEmbedV1](data, MaxDiscordWebhookEmbeds, "embeds")
	*l = v
	return err
}

// DiscordEmbedFieldListV1 is an embed's fields, at most
// MaxDiscordWebhookEmbedFields.
type DiscordEmbedFieldListV1 []DiscordEmbedFieldV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *DiscordEmbedFieldListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[DiscordEmbedFieldV1](data, MaxDiscordWebhookEmbedFields, "fields in an embed")
	*l = v
	return err
}

// SlackBlockListV1 is a body's blocks, at most MaxSlackWebhookBlocks.
type SlackBlockListV1 []SlackBlockV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *SlackBlockListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[SlackBlockV1](data, MaxSlackWebhookBlocks, "blocks")
	*l = v
	return err
}

// SlackSectionFieldListV1 is a section block's fields, at most
// MaxSlackWebhookSectionFields.
type SlackSectionFieldListV1 []SlackTextV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *SlackSectionFieldListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[SlackTextV1](data, MaxSlackWebhookSectionFields, "fields in a block")
	*l = v
	return err
}

// SlackElementListV1 is a block's elements, kept raw, at most
// MaxSlackWebhookBlockElements.
type SlackElementListV1 []json.RawMessage

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *SlackElementListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[json.RawMessage](data, MaxSlackWebhookBlockElements, "elements in a block")
	*l = v
	return err
}

// SlackAttachmentListV1 is a body's attachments, at most
// MaxSlackWebhookAttachments.
type SlackAttachmentListV1 []SlackAttachmentV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *SlackAttachmentListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[SlackAttachmentV1](data, MaxSlackWebhookAttachments, "attachments")
	*l = v
	return err
}

// SlackAttachmentFieldListV1 is an attachment's fields, at most
// MaxSlackWebhookAttachmentFields.
type SlackAttachmentFieldListV1 []SlackAttachmentFieldV1

// UnmarshalJSON decodes the list, refusing it past its count.
func (l *SlackAttachmentFieldListV1) UnmarshalJSON(data []byte) error {
	v, err := decodeBoundedList[SlackAttachmentFieldV1](data, MaxSlackWebhookAttachmentFields, "fields in an attachment")
	*l = v
	return err
}

// SlackWebhookOKBody is the text/plain body a Slack-format hook answers a
// successful post with, as Slack does.
const SlackWebhookOKBody = "ok"

// DiscordWebhookPayloadV1 is the part of a Discord execute-webhook body that
// a Discord-format hook reads.
type DiscordWebhookPayloadV1 struct {
	Content string             `json:"content,omitempty"`
	Embeds  DiscordEmbedListV1 `json:"embeds,omitempty"`
}

// DiscordEmbedV1 is the part of a Discord embed that is rendered: its title,
// link, description and fields. Colour, footer, images and the rest are
// ignored.
type DiscordEmbedV1 struct {
	Title       string                  `json:"title,omitempty"`
	Description string                  `json:"description,omitempty"`
	URL         string                  `json:"url,omitempty"`
	Fields      DiscordEmbedFieldListV1 `json:"fields,omitempty"`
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
		return &CountError{What: "embeds", Max: MaxDiscordWebhookEmbeds}
	}
	for _, e := range p.Embeds {
		if len(e.Fields) > MaxDiscordWebhookEmbedFields {
			return &CountError{What: "fields in an embed", Max: MaxDiscordWebhookEmbedFields}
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
	Text        string                `json:"text,omitempty"`
	Blocks      SlackBlockListV1      `json:"blocks,omitempty"`
	Attachments SlackAttachmentListV1 `json:"attachments,omitempty"`
}

// SlackBlockV1 is a Block Kit block. Only the header, section, context and
// divider types are rendered; others are ignored. Elements are kept raw:
// their shape depends on the block's type (a button's text is an object, a
// rich_text section nests further elements), and only the text objects of a
// context block are read, so an element of any other shape cannot make the
// body undecodable.
type SlackBlockV1 struct {
	Type     string                  `json:"type"`
	Text     *SlackTextV1            `json:"text,omitempty"`
	Fields   SlackSectionFieldListV1 `json:"fields,omitempty"`
	Elements SlackElementListV1      `json:"elements,omitempty"`
}

// SlackTextV1 is a Block Kit text object, of type "mrkdwn" or "plain_text".
type SlackTextV1 struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// SlackAttachmentV1 is the part of a legacy Slack attachment that is
// rendered. Fallback is used only when none of the others is set.
type SlackAttachmentV1 struct {
	Fallback  string                     `json:"fallback,omitempty"`
	Pretext   string                     `json:"pretext,omitempty"`
	Title     string                     `json:"title,omitempty"`
	TitleLink string                     `json:"title_link,omitempty"`
	Text      string                     `json:"text,omitempty"`
	Fields    SlackAttachmentFieldListV1 `json:"fields,omitempty"`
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
		return &CountError{What: "blocks", Max: MaxSlackWebhookBlocks}
	}
	for _, b := range p.Blocks {
		if len(b.Fields) > MaxSlackWebhookSectionFields {
			return &CountError{What: "fields in a block", Max: MaxSlackWebhookSectionFields}
		}
		if len(b.Elements) > MaxSlackWebhookBlockElements {
			return &CountError{What: "elements in a block", Max: MaxSlackWebhookBlockElements}
		}
	}
	if len(p.Attachments) > MaxSlackWebhookAttachments {
		return &CountError{What: "attachments", Max: MaxSlackWebhookAttachments}
	}
	for _, a := range p.Attachments {
		if len(a.Fields) > MaxSlackWebhookAttachmentFields {
			return &CountError{What: "fields in an attachment", Max: MaxSlackWebhookAttachmentFields}
		}
	}
	return nil
}
