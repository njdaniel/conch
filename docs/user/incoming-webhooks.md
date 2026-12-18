# Incoming webhooks from other tools

Many tools can post a notification to a Discord or Slack "incoming webhook" URL: CI systems, monitoring and alerting, uptime checkers, home automation. A Conch hook can stand in for that URL, so the tool posts into a Conch channel without any change to the tool.

Design and threat model: [webhook-adapter.md §13](../design/webhook-adapter.md#13-discord--and-slack-compatible-message-hooks-3036).

## 1. Create a hook with a format

A hook is bound to one channel and one principal, and posts as that principal. Give each tool its own agent principal, a member of the channel with `messages.post` and `post` there, so its posts are marked as an agent's and you can revoke or rate-limit each tool alone.

Choose the format the tool sends:

| Format | For a tool that asks for | It answers |
|---|---|---|
| `discord` | a Discord webhook URL | `204`, or `200` with a message object for `?wait=true` |
| `slack` | a Slack incoming-webhook URL | `200` with the text `ok` |
| `conch` (default) | a generic webhook or `curl` | `201` with the posted message |

Create the hook over the REST API (an operator, or a member with `act_as_members`):

```sh
curl -sS -X POST "https://conch.example.test/v1/hooks" \
  -H "Authorization: Bearer $CONCH_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{"channel":"alerts","principal":42,"label":"grafana","format":"discord"}'
```

The answer holds the token, shown once:

```json
{"id":7,"token":"…"}
```

The hook's URL is `https://conch.example.test/v1/hooks/<token>`. The token is the only credential: anyone with the URL can post as the hook. Keep it as you would a password, and revoke a leaked one with `conch admin hook revoke <id>`. `GET /v1/hooks` shows each hook's format (omitted for `conch`). The format is fixed when the hook is created; to change it, create a new hook and revoke the old one.

## 2. Paste the URL into the tool

Wherever the tool asks for a Discord webhook URL, paste the URL of a `discord` hook. Wherever it asks for a Slack webhook URL, paste the URL of a `slack` hook. For example:

- **Grafana alerting:** a contact point of type Discord (or Slack, with only the webhook URL set).
- **Prometheus Alertmanager:** a receiver's `slack_configs`, with the URL as `api_url`.
- **Uptime monitors and home-automation tools:** their Discord or Slack webhook notification type.
- **CI jobs and scripts:** post the vendor's JSON yourself, for example

  ```sh
  curl -sS -X POST "$CONCH_HOOK_URL" -H "Content-Type: application/json" \
    -d '{"content":"Deploy of main finished","embeds":[{"title":"run 812","url":"https://ci.example.test/runs/812"}]}'
  ```

  to a `discord` hook, or `{"text":"Deploy of main finished"}` to a `slack` hook.

Some tools accept only a URL on `discord.com` or `hooks.slack.com` and refuse any other. They cannot be pointed at Conch. Use their generic webhook option with a `conch` hook instead.

Tools that edit or delete a message they posted (Discord's `…/messages/{id}` routes) cannot do so through a Conch hook: those routes do not exist, and answer 404.

## 3. What is posted

Each request posts one message, by the hook's principal, in the hook's channel.

**Discord format.** `content`, then each embed (at most 10): its `title` in bold, as a link when it has a `url`; its `description`; and each of its `fields` (at most 25) as the name in bold with the value on the next line.

**Slack format.** The `blocks` (at most 50): `header` in bold, `section` text and fields (at most 10 fields), `context` text joined by ` · `, and `divider` as a rule; a block has at most 25 `elements`. When there are no blocks, or they show nothing, `text` is posted instead. Then each legacy attachment (at most 100): `pretext`, the `title` (a link with `title_link`), `text` and `fields` (at most 25), or its `fallback` when it has none of those. Slack's links (`<https://…|label>`), channel and user references and `&amp;`, `&lt;` and `&gt;` are turned into plain text and markdown links. A Slack body may also be sent form-encoded as `payload=<json>`. A body is form-parsed only when it is labelled as a form and starts like a form key (a letter, digit or one of `% + - . _ ~`); any other body, JSON labelled as a form included, is read as JSON.

**Ignored.** Everything else in the body is ignored, not refused. In particular:

- **Display name and avatar overrides are never used.** Discord's `username` and `avatar_url` and Slack's `username`, `icon_emoji` and `icon_url` do not change who the message is from and are not shown. A hook cannot post as another member. To show a different name per tool, give each tool its own principal and hook.
- Discord: `tts`, `allowed_mentions`, `components`, `attachments`, `flags`, `thread_name`, `applied_tags`, `poll`, the `thread_id` and `with_components` query parameters, and in an embed `color`, `timestamp`, `footer`, `image`, `thumbnail`, `video`, `provider`, `author` and a field's `inline`.
- Slack: `channel` (the hook's channel is always used), `thread_ts`, `mrkdwn`, `unfurl_links`, `unfurl_media`, `reply_broadcast`, the `rich_text`, `image`, `actions`, `input`, `file` and `video` blocks, images in `context` blocks, and in an attachment `color`, `author_name`, `author_link`, `author_icon`, `footer`, `footer_icon`, `ts`, `image_url`, `thumb_url`, `actions`, `callback_id`, `mrkdwn_in` and `blocks`.
- Files. A hook cannot attach files; a multipart (file upload) request is refused.

Nothing a body links to is fetched by Conch.

## 4. Limits and errors

A compatible hook has the same limits as any hook: the request body is at most 1 MiB, and a hook bound to an agent spends that agent's `messages.post` rate limit (over it, `429` with `Retry-After`). A hook whose principal is disabled, hidden or no longer a member of the channel answers as an unknown URL (`404 hook_not_found`).

Refusals use Conch's error body, `{"code":"…","message":"…"}`:

| Status and code | Meaning |
|---|---|
| `400 hook_format_mismatch` | The body is another format's, for example a Slack body sent to a `discord` hook. The message names both formats. Create a hook with the right format. |
| `400 invalid_request` | Not a JSON object, a field of the wrong type, too many embeds, blocks, elements, attachments or fields, a file upload, or nothing to post. |
| `404 hook_not_found` | Unknown, revoked or switched-off hook. |
| `413 request_too_large` | Over 1 MiB. |
| `429 rate_limited` | Over the agent's `messages.post` limit; wait `Retry-After` seconds. |
