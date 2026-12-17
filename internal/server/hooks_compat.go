package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/njdaniel/conch/internal/server/store"
	"github.com/njdaniel/conch/pkg/schema"
)

// Discord- and Slack-compatible hooks (issue #3036,
// docs/design/webhook-adapter.md §13). A hook's format is fixed when it is
// created; the body is never sniffed to choose one. It is examined only on a
// failed request, to say which format it looks like (hookFormatMismatch).
// Everything before the body is read (the token, the principal, membership,
// the manifest, the rate limit) is handleIngestHook's, the same for every
// format, and so is the author: always the hook's principal, whatever a
// body's username or avatar says (§13.3).

// discordTimestampLayout is RFC 3339 with milliseconds, as Conch's own
// timestamps are written.
const discordTimestampLayout = "2006-01-02T15:04:05.000Z07:00"

// hookFormatKeys are the top-level keys that mark a body as one format's.
// Keys two formats share (Discord's and Slack's username and attachments)
// are in neither, so they never decide a mismatch.
var hookFormatKeys = []struct {
	format schema.HookFormat
	keys   []string
}{
	{schema.HookFormatConch, []string{"body", "author_id", "payload"}},
	{schema.HookFormatDiscord, []string{"content", "embeds", "avatar_url", "tts"}},
	{schema.HookFormatSlack, []string{"text", "blocks", "icon_emoji", "icon_url", "mrkdwn"}},
}

// looksLikeOtherFormat reports the format, other than own, whose keys the
// body's top-level object carries, when it carries none of own's. It is used
// only to word a refusal.
func looksLikeOtherFormat(body []byte, own schema.HookFormat) (schema.HookFormat, bool) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return "", false
	}
	has := func(keys []string) bool {
		for _, k := range keys {
			if _, ok := top[k]; ok {
				return true
			}
		}
		return false
	}
	for _, f := range hookFormatKeys {
		if f.format == own && has(f.keys) {
			return "", false
		}
	}
	for _, f := range hookFormatKeys {
		if f.format != own && has(f.keys) {
			return f.format, true
		}
	}
	return "", false
}

// writeHookFormatMismatch answers a body in another format than the hook's.
func writeHookFormatMismatch(w http.ResponseWriter, own, other schema.HookFormat) {
	writeError(w, http.StatusBadRequest, schema.ErrorCodeHookFormatMismatch,
		fmt.Sprintf("this hook reads %s payloads, and the body looks like a %s payload; create a hook with format %q for it",
			own, other, other))
}

// looksLikeJSONObject reports whether body, less leading white space, opens
// a JSON object.
func looksLikeJSONObject(body []byte) bool {
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '{'
}

// decodeLenient decodes body, one JSON object and nothing after it, into v.
// Unlike decodeJSONBody it ignores fields v does not declare: a vendor's
// sender fills in fields Conch has no use for (§13.2). A declared field of
// the wrong JSON type is still an error.
func decodeLenient(body []byte, v any) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("server: hook body must be a JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	if err := decoder.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("server: hook body must contain one JSON object")
	}
	return nil
}

// ingestCompatHook posts body, read in a Discord- or Slack-format hook's
// format, into channel as the hook's principal, and answers as that vendor
// does (§13.5). mediaType is the request's Content-Type without parameters.
func (s *Server) ingestCompatHook(w http.ResponseWriter, r *http.Request, hook store.Hook, channel store.Channel, mediaType string, body []byte) {
	if mediaType == "multipart/form-data" {
		// Discord's file uploads; a hook may not attach files (issue #23).
		writeError(w, http.StatusBadRequest, "invalid_request", "a webhook cannot attach files; send the payload as application/json")
		return
	}
	var (
		text    string
		discord schema.DiscordWebhookPayloadV1
	)
	switch hook.Format {
	case schema.HookFormatDiscord:
		if !readCompatPayload(w, hook.Format, body, &discord) {
			return
		}
		text = renderDiscordPayload(discord)
	case schema.HookFormatSlack:
		// Slack's legacy form encoding: payload=<json>. The body decides,
		// JSON first: one that is a JSON object is read as JSON whatever its
		// Content-Type (curl -d labels JSON as a form), and is never
		// form-parsed. Form-parsing it would let anyone who controls a
		// fragment of a text field ("x&payload=…") replace the whole message
		// (the security review of #3064).
		if mediaType == "application/x-www-form-urlencoded" && !looksLikeJSONObject(body) {
			if values, err := url.ParseQuery(string(body)); err == nil && values.Has("payload") {
				body = []byte(values.Get("payload"))
			}
		}
		var slack schema.SlackWebhookPayloadV1
		if !readCompatPayload(w, hook.Format, body, &slack) {
			return
		}
		text = renderSlackPayload(slack)
	default:
		// Unreachable: handleIngestHook sends only these two formats here.
		writeError(w, http.StatusInternalServerError, "internal_error", "internal server error")
		return
	}
	if strings.TrimSpace(text) == "" {
		if other, ok := looksLikeOtherFormat(body, hook.Format); ok {
			writeHookFormatMismatch(w, hook.Format, other)
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request",
			fmt.Sprintf("the %s payload has nothing to post: send %s", hook.Format, compatNeeds(hook.Format)))
		return
	}
	// The rendered text adds a few bytes of markup per field to what was
	// sent; it is held to the same limit as the body itself.
	if len(text) > maxMessageBodyBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request_too_large", "the rendered message exceeds the maximum size")
		return
	}
	post := schema.PostMessageRequestV1{AuthorID: hook.PrincipalID, Body: validUTF8(text)}
	if err := post.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	r.SetPathValue("channel", channel.Name)
	stored, ok := s.storeAndBroadcastMessage(w, r, post.AuthorID, post.Body, nil, store.PostingWebhook)
	if !ok {
		return
	}
	switch hook.Format {
	case schema.HookFormatSlack:
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, schema.SlackWebhookOKBody)
	default:
		if wait, _ := strconv.ParseBool(r.URL.Query().Get("wait")); !wait {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusOK, discordWaitAnswer(hook, stored, discord))
	}
}

// readCompatPayload decodes body into payload, a vendor shape with a Validate
// method, or writes the refusal and returns false.
func readCompatPayload(w http.ResponseWriter, format schema.HookFormat, body []byte, payload interface{ Validate() error }) bool {
	if err := decodeLenient(body, payload); err != nil {
		// Over a count: refused as soon as the decode reached it, before
		// any further element was decoded (schema.CountError).
		var over *schema.CountError
		if errors.As(err, &over) {
			writeError(w, http.StatusBadRequest, "invalid_request", over.Error())
			return false
		}
		if other, ok := looksLikeOtherFormat(body, format); ok {
			writeHookFormatMismatch(w, format, other)
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("request body must be a %s webhook JSON object", format))
		return false
	}
	if err := payload.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return false
	}
	return true
}

// compatNeeds says what a format's body must carry to post something.
func compatNeeds(format schema.HookFormat) string {
	if format == schema.HookFormatSlack {
		return "text, a header, section or context block, or an attachment"
	}
	return "content or an embed"
}

// discordWaitAnswer is the ?wait=true answer: the message as Discord's
// object, authored by the hook (§13.5).
func discordWaitAnswer(hook store.Hook, stored store.Message, p schema.DiscordWebhookPayloadV1) schema.DiscordWebhookMessageV1 {
	embeds := p.Embeds
	if embeds == nil {
		embeds = []schema.DiscordEmbedV1{}
	}
	name := hook.Label
	if name == "" {
		name = schema.DiscordWebhookDefaultUsername
	}
	hookID := strconv.FormatInt(hook.ID, 10)
	return schema.DiscordWebhookMessageV1{
		ID:        strconv.FormatInt(stored.ID, 10),
		Type:      0,
		ChannelID: strconv.FormatInt(stored.ChannelID, 10),
		WebhookID: hookID,
		Content:   p.Content,
		Embeds:    embeds,
		Timestamp: stored.CreatedAt.UTC().Format(discordTimestampLayout),
		Author:    schema.DiscordWebhookAuthorV1{ID: hookID, Username: name, Bot: true},
	}
}

// joinParts joins the non-blank parts with a blank line, so each is its own
// markdown paragraph (and a "---" is a rule, never a heading underline).
func joinParts(parts []string) string {
	kept := parts[:0:0]
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, "\n\n")
}

// compatField is a name and value of an embed or attachment.
type compatField struct{ name, value string }

// renderCard renders an embed or attachment: pretext, the title (a link when
// there is a URL), the description and each field.
func renderCard(pretext, title, link, description string, fields []compatField) string {
	var lines []string
	if pretext != "" {
		lines = append(lines, pretext)
	}
	switch {
	case title != "" && link != "":
		lines = append(lines, "**["+title+"]("+link+")**")
	case title != "":
		lines = append(lines, "**"+title+"**")
	case link != "":
		lines = append(lines, link)
	}
	if description != "" {
		lines = append(lines, description)
	}
	for _, f := range fields {
		switch {
		case f.name != "" && f.value != "":
			lines = append(lines, "**"+f.name+"**\n"+f.value)
		case f.name != "":
			lines = append(lines, "**"+f.name+"**")
		case f.value != "":
			lines = append(lines, f.value)
		}
	}
	return strings.Join(lines, "\n")
}

// renderDiscordPayload is the message text of a Discord body (§13.2):
// content, then each embed.
func renderDiscordPayload(p schema.DiscordWebhookPayloadV1) string {
	parts := []string{p.Content}
	for _, e := range p.Embeds {
		fields := make([]compatField, 0, len(e.Fields))
		for _, f := range e.Fields {
			fields = append(fields, compatField{f.Name, f.Value})
		}
		parts = append(parts, renderCard("", e.Title, e.URL, e.Description, fields))
	}
	return joinParts(parts)
}

// renderSlackPayload is the message text of a Slack body (§13.2): the blocks,
// or the text when they render nothing, then each attachment.
func renderSlackPayload(p schema.SlackWebhookPayloadV1) string {
	main := renderSlackBlocks(p.Blocks)
	if strings.TrimSpace(main) == "" {
		main = slackText(p.Text)
	}
	parts := []string{main}
	for _, a := range p.Attachments {
		fields := make([]compatField, 0, len(a.Fields))
		for _, f := range a.Fields {
			fields = append(fields, compatField{slackText(f.Title), slackText(f.Value)})
		}
		card := renderCard(slackText(a.Pretext), slackText(a.Title), a.TitleLink, slackText(a.Text), fields)
		if strings.TrimSpace(card) == "" {
			card = slackText(a.Fallback)
		}
		parts = append(parts, card)
	}
	return joinParts(parts)
}

// renderSlackBlocks renders the header, section, context and divider blocks;
// any other type is ignored.
func renderSlackBlocks(blocks []schema.SlackBlockV1) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		switch b.Type {
		case "header":
			if b.Text != nil && strings.TrimSpace(b.Text.Text) != "" {
				parts = append(parts, "**"+slackText(b.Text.Text)+"**")
			}
		case "section":
			var lines []string
			if b.Text != nil && b.Text.Text != "" {
				lines = append(lines, slackText(b.Text.Text))
			}
			for _, f := range b.Fields {
				if f.Text != "" {
					lines = append(lines, slackText(f.Text))
				}
			}
			parts = append(parts, strings.Join(lines, "\n"))
		case "context":
			var texts []string
			for _, raw := range b.Elements {
				var el schema.SlackTextV1
				// An image element, or any other shape, is skipped.
				if err := json.Unmarshal(raw, &el); err != nil {
					continue
				}
				if (el.Type == "mrkdwn" || el.Type == "plain_text") && el.Text != "" {
					texts = append(texts, slackText(el.Text))
				}
			}
			parts = append(parts, strings.Join(texts, " · "))
		case "divider":
			parts = append(parts, "---")
		}
	}
	// A divider alone, or at either end, says nothing.
	for len(parts) > 0 && parts[0] == "---" {
		parts = parts[1:]
	}
	for len(parts) > 0 && parts[len(parts)-1] == "---" {
		parts = parts[:len(parts)-1]
	}
	return joinParts(parts)
}

// slackEntities are the three escapes Slack requires in message text.
var slackEntities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")

// slackText translates Slack's control sequences in s (§13.2): <url|label>
// to a markdown link, <url> to the url, <#C1|name> to #name, <@U1> to @U1,
// <!here> and its kind to @here, and the three escapes to their characters.
// It is one linear pass; an unclosed < is kept as written.
func slackText(s string) string {
	if !strings.ContainsAny(s, "<&") {
		return s
	}
	var out strings.Builder
	for {
		open := strings.IndexByte(s, '<')
		if open < 0 {
			out.WriteString(slackEntities.Replace(s))
			break
		}
		end := strings.IndexByte(s[open:], '>')
		if end < 0 {
			out.WriteString(slackEntities.Replace(s))
			break
		}
		out.WriteString(slackEntities.Replace(s[:open]))
		out.WriteString(slackControl(s[open+1 : open+end]))
		s = s[open+end+1:]
	}
	return out.String()
}

// slackControl is the text of one <...> sequence, without its brackets.
func slackControl(seq string) string {
	target, label, hasLabel := strings.Cut(seq, "|")
	label = slackEntities.Replace(label)
	target = slackEntities.Replace(target)
	switch {
	case strings.HasPrefix(target, "!"):
		if hasLabel && label != "" {
			return label
		}
		name := strings.TrimPrefix(target, "!")
		switch name {
		case "here", "channel", "everyone":
			return "@" + name
		}
		return name
	case strings.HasPrefix(target, "@"):
		if hasLabel && label != "" {
			return "@" + strings.TrimPrefix(label, "@")
		}
		return target
	case strings.HasPrefix(target, "#"):
		if hasLabel && label != "" {
			return "#" + strings.TrimPrefix(label, "#")
		}
		return target
	}
	if hasLabel && label != "" {
		return "[" + label + "](" + target + ")"
	}
	return target
}
