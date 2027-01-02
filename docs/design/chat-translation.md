# Design: chat message translation, text first

- **Status:** Proposed for Nick's owner review, issue [#2501](https://github.com/njdaniel/conch/issues/2501). Owner direction of 2026-12-04 (auto-translate is a first-class near-term requirement) is folded in. No schema, server or client behaviour is authorized by this note alone; §11 lists the choices that are Nick's, and §12 names the ADR this needs.
- **Builds on:** [ADR-002](../adr/ADR-002-single-binary-sqlite.md) (single server, optional integrations degrade gracefully), [ADR-001](../adr/ADR-001-mcp-native-architecture.md) (REST/WS first, clients after), [ADR-017](../adr/ADR-017-local-direct-messages-and-calls.md) with [direct-messages.md](direct-messages.md) (DM routes, the act-as rule, no counterparty in audit), [message-editing.md](message-editing.md) (revisions, the `edited_at` client rule), [moderation.md](moderation.md) (removal), `store/audience.go` (the one visibility condition), [client-experience.md](client-experience.md) (UX-01 to UX-23; UX-17 already says original and translation are told apart and the processing location is visible first).
- **Related, context only:** #672 (distributed translation RFC: local, cloud and community compute), #784 (optional speech providers), #786 (translated captions), #2502 (spoken translation, deferred). None of them has produced a design note or code on main; this note defines the provider seam they should reuse, not the other way round.
- **Current-code baseline:** main `25290285`, inspected 2026-12-13. At that revision, no translation code existed. Messages: `MessageV2` with `edited_at` and `removed` (`pkg/schema/message_v2.go:214-224`), `message_revisions`, `message_removals`; DMs in their own id space (`internal/server/store/dm.go`); per-person socket `GET /v1/events/person/ws` (`internal/server/routes.go:37`); token buckets in `bucketSet`; the web message menu `web/src/MessageMenu.tsx` (⋯ button, right-click, long press, keyboard), shared by the Electron shell; the Android app is the React Native spike under `spikes/mobile/android` (ADR-016), which has no DMs (ADR-016 Decision 10, until #2037).

## 1. Decisions in one page

| Question | Answer |
| --- | --- |
| Where translation runs | In an **optional provider** that `conchd` calls over HTTP. Default and first slice: a **self-hosted LibreTranslate-compatible service** the operator runs beside conchd (LibreTranslate, which is Argos-based, or any sidecar speaking its API). A hosted API is a second, explicitly enabled provider class. A client-local model is a later experiment, not the default (§2). With no provider configured, nothing changes: no route works, no control is drawn. |
| Who asks | Only a reader. A client asks conchd to translate messages it already shows; conchd never translates on post. Delivery never waits on translation (§7). |
| Language detection | By the provider's own detect call, separate from translation, once per message revision, cached and shared by every reader. Auto-translate acts only at confidence ≥ 80 % and at least 12 letters of prose; below that the message is left as written and the per-message Translate stays offered (§3). |
| Cache | Server-side, in the SQLite database, keyed by (message kind, message id, revision, target language, provider id), where the provider id is the exact configured endpoint. Shared by every reader who may read the message; authorization is checked on every read, never stored (§4). |
| Invalidation | An edit changes the key and deletes the old rows in the edit's transaction; a removal deletes every row in the removal's transaction; revocation needs no deletion because nothing per-reader is cached and every read re-checks visibility. A provider change deletes consent and cache rows for other providers. Rows unread for 30 days are swept (§4.3). |
| Authority | A translation is never a message: it is not written to `messages`, `message_revisions`, the search index, the audit log, notifications or any socket frame other than the requester's own. The original keeps its id, body, edits and audit trail (§4.4). |
| Privacy | Operator configures the provider and declares it `self_hosted` or `hosted`. **DMs and private channels never reach a `hosted` provider unless the operator enabled hosted processing of private conversations and the requesting person opted in.** Consent is bound to the exact endpoint; redirects are refused. A channel set to `off` gets no translation at all. Every person sees where processing happens before their first translation (§5). |
| Preference | One per person per server, stored on the server so every client follows it: preferred reading language, auto-translate on or off (off by default), languages not to translate, hosted opt-in (§6.1). |
| Clients | Web and Electron share one React implementation; Android (React Native) implements the same states; the TUI follows later. No client relies on a browser's built-in translation (§6). |
| Limits | Per-person and per-server buckets charged only for new provider work, after the cache and in-flight work are checked; a bounded queue, a timeout and a circuit breaker; hosted adds operator-set character caps shown to users. Cache hits and joins on in-flight work are free (§7). |
| Dependencies | The recommended path adds **none**: Go standard library HTTP client, `Intl.DisplayNames` in the web client. LibreTranslate is an optional separate process, not linked or shipped (§9). |

## 2. Where translation runs

### 2.1 The three options

| | (a) Self-hosted service the operator points conchd at | (b) Client-local model | (c) Explicitly enabled hosted API |
| --- | --- | --- | --- |
| Examples | LibreTranslate (Argos models, AGPL-3.0, runs as its own process or container); an NLLB or Argos sidecar exposing the same `/translate`, `/detect`, `/languages` API | Bergamot/Firefox Translations models in WASM (browser, Electron); ML Kit or an ONNX model on Android | DeepL, Google Cloud Translation, a paid LibreTranslate instance |
| Who sees plaintext | conchd's operator, who already does (Conch has no E2EE: ADR-016, ADR-017). No new party if it runs on the same host or LAN | Only the reader's device. The best privacy | **A third party**, under its own terms and retention |
| Who pays | The operator: CPU and RAM (LibreTranslate wants about 2–4 GB RAM with a few language pairs; a GPU helps but is not needed for chat-sized text) | The reader: a model download per language pair (tens of MB each), CPU and battery | The operator, per character, with an API key; passed on to users only as transparent caps (§7) |
| Latency and quality | 0.2–2 s per message on CPU; quality fair for major European pairs, weaker for low-resource and CJK pairs | 0.1–1 s after the model loads; quality comparable to Argos; first use stalls on the download | 0.1–0.8 s; the best quality, widest language list |
| Fits the deployment invariant | Yes: optional, conchd works without it | Yes: no server change at all | Yes: optional |
| Cross-client consistency | One implementation, every client identical | Three implementations (web WASM, Electron, Android native), differing language lists and quality per client | One implementation |
| Cost of the cache | Shared server cache: each message translated once per language for all readers | No sharing: every reader translates every message | Shared cache: decisive for cost |
| Client constraints | None: clients talk only to conchd | Web needs `'wasm-unsafe-eval'` in `script-src`, a change to conchd's CSP (`internal/server/static.go`); Android adds native ML dependencies | None |
| New dependencies | **None** in Conch. conchd speaks the LibreTranslate HTTP API with `net/http` | npm `@browsermt/bergamot-translator` (MPL-2.0) and its models; Android `com.google.mlkit:translate` (Google's ML Kit terms, Play services) or ONNX Runtime plus models. NLLB-200 weights are CC-BY-NC-4.0, so not usable by every operator | None beyond (a): a second adapter for each vendor's API, stdlib only |

### 2.2 Recommendation

**(a) as the default and the only provider of the first slice; (c) as an explicitly enabled second class; (b) deferred to an evaluation issue.**

- (a) keeps every client identical, needs no client dependency, shares one cache, and adds no party who could read DMs that the operator cannot already read. It honours "self-hosted providers must be supported without a per-user feature paywall": the operator runs it once for everyone.
- (c) is what gives good quality on small servers that cannot spare the RAM; it is opt-in twice (operator, then reader) for private conversations (§5).
- (b) is the right answer for someone who does not trust their operator, but Conch's threat model already trusts the operator with plaintext, and three client implementations would break the "consistent UX on all clients" direction. It stays an option for #672's later "local compute" line (T9 in §10).

### 2.3 The provider seam

conchd holds one `translate.Provider` interface (package `internal/server/translate`): `Languages(ctx) → map[source][]target`, `Detect(ctx, text) → (lang, confidence)`, `Translate(ctx, segments, source, target) → texts`. Detection and translation are separate calls on purpose (§3). The first adapter speaks the LibreTranslate API as its `libretranslate/app.py` implements it:

- `GET /languages` returns `[{code, name, targets}]`: the targets are listed **per source**, so conchd knows before any translate call whether a pair exists. Cached for an hour.
- `POST /detect {q}` with one string returns `[{language, confidence}]`, best first, confidence 0–100.
- `POST /translate {q, source, target, format: "text"}` with an **explicit** `source` and `q` an array of segments returns `translatedText` as an array. conchd never sends `source: "auto"`: with an array `q` it detects once over all segments and repeats that one result per item, and an unavailable pair is a `400` ("… is not available as a target language from …") that carries no detection, so "unsupported" and "uncertain" could not be told apart.
- The server's `--char-limit` and `--batch-limit` answer `400`; the operator gives conchd the same two numbers (`--translate-max-chars`, `--translate-max-batch`) and conchd splits requests below them. Emoji- or space-only text detects at confidence 0.

A hosted vendor is a second adapter behind the same interface. This is the seam #784 (speech providers) and #786 (translated captions) should reuse: the same settings shape (URL, key file, locality, limits) and the same locality rule (§5).

Configuration is by flags and environment, like ntfy (`cmd/conchd/main.go:186`): `--translate-url`, `--translate-api-key-file`, `--translate-locality self_hosted|hosted`, `--translate-hosted-private` (default false), `--translate-provider-retention` (§5.2), plus the limits in §7. No flag set means no provider. The settings route (§4.5) exposes the non-secret part read-only to members and the switches to `change_server_settings` holders. The API key is never returned.

**Provider identity.** `provider_id` is a hash of the adapter, the declared locality and the normalized endpoint: scheme, host, port and path of `--translate-url`. The API key is not part of it, since a key change does not change where text goes. A change to any part is a new provider. Under ADR-021, conchd deletes every stored disclosure acknowledgement, hosted opt-in and cache row whose `provider_id` differs from the new provider's in the same step as it sends the reset frame (§4.3, §4.5, §5.2). Switching from A to B and back to A starts from zero. Readers need a fresh acknowledgement of A's disclosure and, where required, a fresh hosted opt-in. None of A's old translations is served. The disclosure shows the endpoint in full. The HTTP client **follows no redirect** (a 3xx is a failure, reason `provider_redirect`, surfaced to the operator), ignores proxy environment variables, and requires `https` for a `hosted` provider. Plaintext therefore only goes to the exact endpoint a person consented to.

conchd cannot verify that an endpoint is "self-hosted". The operator declares it. conchd logs a warning at start, and the admin console shows one, if a `self_hosted` endpoint resolves to a public address; the endpoint is always disclosed, so a wrong declaration is visible to every member.

## 3. Language detection

- **Where:** the provider's `Detect` call on the message's prose joined into one string, once per (message, revision), before and independent of any target. The result is cached in its own row (§4.1), so every reader and every target reuses it and a same-language reader costs nothing after the first.
- **Order of decisions**, so each state means one thing: (1) no prose → `no_text`; (2) detected language equals the target → `same_language`; (3) **auto mode only:** detected language in the reader's "don't translate" list → `same_language`, and confidence or length below the threshold → `uncertain`; (4) the pair is missing from `Languages` → `unsupported_language`; (5) only then is `Translate` called with the detected source. An explicit request skips step 3, so "Translate to French" on a Spanish message works for a reader whose list holds Spanish.
- Client-side detection is refused: it would need an npm and an Android dependency, would differ per client, and would decide "same language" differently on two devices.
- **What is detected:** the prose only. Fenced and inline code, URLs, `@mentions`, custom emoji and spoiler markers are stripped first (§4.2). A message with no prose left (only a link, only code, only emoji) is `no_text` and is never sent.
- **Threshold:** auto-translate acts only when confidence ≥ **80 %** **and** the prose has at least **12 letters**. The wire carries `confidence` as a whole-number percent (0–100), on LibreTranslate's scale. Short messages ("ok", "lol", "jaja") are where detectors fail and where translation matters least. Below either bound the state is `uncertain`: shown as written, with Translate in the menu. An explicit per-message Translate ignores the threshold and translates from the detected language (the reader asked).
- **Same language:** in auto mode the message is left exactly as written, no indicator. In explicit mode (detected language equals the chosen target) the reader is told "Looks like it's already in French", with Translate to… offered, since detection can be wrong.

**Auto mode and explicit requests differ only here:**

| | Auto | Explicit (Translate, Translate to…, Retry) |
| --- | --- | --- |
| Started by | the client, for messages in or near view, when the preference is on and the person has not turned auto off in this channel (T6) | the person, per message |
| Threshold and "don't translate" | apply | ignored |
| After a transient failure | at most 3 re-requests with backoff, then the conversation banner | a Retry action; new work once `retry_after_ms` has passed |
| Hosted daily cap | stops at 80 % of the person's cap, keeping the rest for explicit requests | the whole cap |
| Screen reader | not announced | outcome announced once |

Everything else (authorization, policy, consent, caching, charging) is the same for both.
- **Constants:** `schema.TranslationAutoMinConfidence` and `schema.TranslationAutoMinLetters`, exported to TypeScript so every client draws the same states; the server decides the state, the constants only let clients explain it.
- **Mixed-language messages:** detected as their dominant language. Accepted limitation; the per-message action is the fallback.

## 4. Data, authorization and wire shape

### 4.1 Storage

One migration, the next free number at merge time:

- `translation_detections (kind, message_id, revision, provider_id, source_lang, confidence, created_at, last_read_at)`, primary key (kind, message_id, revision, provider_id).
- `translation_cache (kind, message_id, revision, target_lang, provider_id, state, reason, parts_json, expires_at, created_at, last_read_at)`, primary key (kind, message_id, revision, target_lang, provider_id). `state` is `translated` or a terminal failure (`unsupported_language` or `failed`). `reason` stores the specific reason for `failed` (including `markup_lost` for placeholder loss) and is null for other states. A cached `failed` outcome is returned with its stored `reason`. Transient failures carry `expires_at` (§7). `parts_json` is null for failures and holds the structured result of §4.2 for translations.

`kind` is `channel` or `dm`, because DM messages have their own id space. `revision` is `COALESCE(edited_at, created_at)` in milliseconds, which message-editing §8.1 makes strictly increasing per message, so it needs no new column on `messages`. `provider_id` is the endpoint identity of §2.3, so a new provider or endpoint never serves the old one's text. No row names a reader. Both tables are derived data: dropping them loses nothing but cost.

### 4.2 What is sent to the provider

conchd parses the current body with the same rules the clients render it by, and splits it into segments. **Never sent:** fenced code blocks, inline code, URLs, `@mentions`, custom emoji, and the `||` spoiler delimiters. Inside a prose segment, inline protected spans become numbered placeholders. After translation every placeholder must come back exactly once, or the result is `failed` with reason `markup_lost`, never a translation with a broken mention or link. File attachments, images, typed payloads (approvals, signals) and removed messages are never translated: `not_translatable`.

**The result keeps provenance; it is never flat text.** It is an ordered list of parts, stored as `parts_json` and sent as `MessageTranslationV1.parts`:

- `{"kind": "text", "text": …}`: provider output. Rendered as plain text only: no auto-linking, no mention or emoji parsing, no Markdown. Inline emphasis (`**`, `*`, `~~`) is not carried into translations in the first slices; the original keeps it.
- `{"kind": "link" | "mention" | "emoji" | "code" | "code_block", "text": …}`: the original span, verbatim, rendered as the original renders it.
- `{"kind": "spoiler", "parts": [...]}`: a spoiler's content, translated as its own segment and kept hidden behind the same `Spoiler` control. A spoiler boundary is structure, not text, so a provider cannot move hidden text into view.

This needs a no-link render path for text parts: today `Linkified`'s `plain()` (`web/src/Linkified.tsx:29`) links any `://` in a string, so translated prose must never pass through it. A URL in the provider's output is therefore plain text, and a hosted provider cannot inject a link. A mention in translated text never notifies: there is no mention processing on translations.

### 4.3 Invalidation and retention

| Event | Effect, in the same transaction as the event |
| --- | --- |
| Edit (channel `PUT .../body`, DM edit) | Rows for older revisions of the message are deleted (trigger on the update of `edited_at`, beside `messages_fts_update`). New reads miss and translate the new text. |
| Removal by author or moderator (`message_removals`, `direct_message_removals`) | Every row for the message is deleted (trigger on insert). The route answers `not_translatable` from then on. |
| Membership, net seat, whisper audience, history bound, block, disable, credential revocation | No deletion: the cache holds no per-reader data, and every read runs the visibility check first (§4.4). A reader who loses access gets `404`, as for the message itself. |
| Provider change | conchd deletes every disclosure acknowledgement, hosted opt-in and row in either cache table whose `provider_id` differs from the new provider's, in the same step as it sends the reset frame (ADR-021, §4.5). |
| Age | Both tables carry `last_read_at`, touched when a row is used (at most once an hour per row, to spare writes). Rows of either table unused for 30 days (`--translate-cache-ttl`) are swept by the existing sweep loop. |
| Size | `--translate-cache-max-bytes` (default 256 MiB) counts both tables (`length(parts_json)` plus a fixed per-row overhead for detections); past it the sweep deletes least-recently-used rows of both. The size is measured once per sweep and each batch subtracts what it deleted; every step is a run of short transactions of at most 256 rows, so the sweep never holds the write lock for long. With no provider configured the sweeper does not run; instead a start without one deletes every row of both tables (preferences and the provider state are kept). |
| Late provider results | The cache write checks the message's current revision and the configured `provider_id` before writing (§4.4). |
| Backup and restore | The tables ride in the database like any row. A restore that rolls back an edit or a removal rolls back the cache with it, so keys stay consistent. |

### 4.4 Authorization and authority

Order of checks for every translation request, mirroring message-editing §4.2:

1. No provider configured → `404 translation_unavailable` (the same body on every route, so a probe learns only that the feature is off). On the channel route `channelForCaller` comes first (T2): every route that names a channel answers `channel_not_found` for a non-member exactly as for a channel that does not exist, provider or not.
2. Channel route: `channelForCaller` (`404 channel_not_found`). DM route: the DM checks, **including the act-as rule** (`403 own_sign_in_required`, direct-messages §7), and agents refused as on every DM route. T4 (#2838): then `404 dm_not_found` for a conversation the caller is not part of, exactly as for one that does not exist, and before the provider check of step 1, as on the channel route.
3. The request-count bucket (§7), which bounds the route's own cost → `429 rate_limited`. It is not the translation quota.
4. Body bounds as for posts; at most `schema.MaxTranslateBatch` (50) ids; target must be a language the provider lists → `400 unsupported_language`.
5. Consent (§5.2): the caller's stored disclosure acknowledgement names the current `provider_id`, else `409 translation_disclosure_required` with the settings to show.
6. Each id is read with the caller's own visibility condition (`audience.go`, so `TestOnlyAudienceGoReadsMessageRows` covers the new statements). An id the caller cannot read gets the per-item state `not_found`, the same for unknown, other channel, out of audience, before the history bound and removed-then-hidden. One answer for all, as the edit route does.
7. Policy gate (§5.1), **before the cache is read**: server switch off or channel policy `off` → `translation_off`; locality not allowed → `remote_not_allowed`.
8. **Per-reader eligibility before anything shared.** In auto mode the reader's own threshold and "don't translate" list are applied to the message's detection (cached, or by joining or starting the detection job) before any translation is served or joined; an ineligible message answers `uncertain` or `same_language` even when another reader's translation of it is cached or running. Then a cached result, or a terminal outcome inside its recovery window (§7), is answered free, and work for the same key in flight is joined as a waiter, free (`pending`).
9. Only now is quota spent (§7): per-person and server buckets, and hosted characters reserved. Empty → per-item `rate_limited` or `limit_reached` with `retry_after_ms`. Else queued, `pending`.

**Checks are repeated where time passes.** A queued job may wait seconds, and access, consent or the message can change meanwhile:

- **Before every provider call that carries message text** (the `Detect` call, and each `Translate` request; a split message makes several), the worker runs one admission check. It re-reads the message and, in one read transaction, re-checks for each waiter: the credential is live, the message is visible to them (steps 2 and 6), the job's `provider_id` is the current provider **and** is the one each waiter's acknowledgement (and, for a private conversation, hosted opt-in) names, and the policy gate (step 7) under the current settings and channel policy. Waiters that fail are dropped with no frame. If none is left, the revision is no longer the job's (edited or removed), or the policy is now `off`, the job is cancelled before the call and refunded (§7). The text sent is the one read at that moment, so the provider never sees a revision the key does not name, and access lost between `Detect` and `Translate` stops the second call.
- **The cache write is conditional:** `INSERT … SELECT … WHERE` the message's current `COALESCE(edited_at, created_at)` equals the job's revision, the message is not removed, and the job's `provider_id` is still the current one, in one transaction. A result that lands after an edit or removal writes nothing, so it cannot recreate a row the edit's or removal's trigger deleted.
- **Before each delivery**, the per-person socket's sender re-checks, for its reader at that moment, visibility (as `eventMessage` does for new messages), that the result's `provider_id` is current and is the one the reader consented to, and the policy gate; a reader who fails any of them gets nothing.

**In a direct conversation** (T4, #2838) "visible" is the DM rule (direct-messages §3.2): one of the two people, with their account enabled. A block by either of them, and hiding or archiving the conversation, leave the history readable, so they leave its translation too, also for a job already waiting. The policy gate has one more condition: direct messages must be on for the server and for the reader, as before every live DM frame. While they are off the history still reads, an item answers `translation_off`, a waiting job is dropped and no frame is sent. The cache is keyed by the message's private row id, because the number a client knows it by repeats across conversations.

**One's own direct message is `not_translatable`** (T4, #2838), before the policy gate, the cache and the queue, and again at the admission and delivery checks. The cache is shared, so its answer to the author would say whether the other person had the message translated, and so read it: `translated` at once instead of `pending`, or a source language that somebody's request detected. With auto mode on that is a read receipt, and read marks are private to the reader (direct-messages §2.3). As it is, only one person can ever ask for a given direct message, and a cached answer tells them only of their own requests.

Agents may translate channel messages they can read (agents are first-class); they never receive DM translations because DM routes are people-only. Guests may use the per-message action on what they can read, under a smaller bucket, and have no stored preference.

A translation is written only to the cache tables. It never touches `messages`, `message_revisions`, `messages_fts`, reactions, read marks, unread counts, notifications or the `Broadcaster`. **No audit row per translation**: a row naming the reader and message would put DM reading on `GET /v1/audit`, against direct-messages §8. Audited: changes to the provider settings, the hosted switches and channel policies (§4.5), as settings. Operators get aggregate counters only (translations, cache hits, provider failures, characters sent to a hosted provider), no principal ids.

### 4.5 `pkg/schema` additions

T1 (PR #2845) added the translation types in `pkg/schema/translation.go` and their fixtures as additive changes.
T1 merged before `provider_epoch` was defined. T2 adds the field to the settings answer and reset frame as an additive `pkg/schema` change through the `schema-change` skill. T3 uses it to detect provider changes on reconnect.

| Name | Carries |
| --- | --- |
| `TranslateMessagesRequestV1` | `request_id` (client-chosen, echoed), `target` (a BCP 47 tag from the provider's list), `message_ids` (1–50), `mode` (`auto` or `explicit`; `explicit` bypasses the threshold), `retry` (explicit only: replace a recorded transient failure, §7) |
| `TranslateMessagesResponseV1` | `translations`, one `MessageTranslationV1` per requested id |
| `MessageTranslationV1` | `kind` (`channel`/`dm`), exactly one of `channel_id` (channel) or `conversation_id` (DM), `message_id`, `revision` (absent on `not_found`), `target`, `request_id`, `state` (`translated`, `same_language`, `uncertain`, `no_text`, `not_translatable`, `unsupported_language`, `pending`, `failed`, `translation_off`, `remote_not_allowed`, `rate_limited`, `limit_reached`, `not_found`), `source_lang`, `confidence` (whole-number percent, 0–100, only with `source_lang`), `parts` (only when `translated`, §4.2), `reason` (only when `failed`), `provider` (`id`, `locality`, `endpoint`), `retry_after_ms` (required for `rate_limited` and `limit_reached`, optional for `pending` and `failed`) |
| `TranslationPreferencesV1` | `target`, `auto`, `never_translate` (list), `disclosure_ack_provider_id`, `hosted_opt_in_provider_id`. Per-channel `auto` overrides follow in slice T6. |
| `TranslationSettingsV1` | `enabled`, `provider_id`, `provider_epoch` (added in T2), `locality`, `endpoint`, `provider_retention` (the operator's statement, §5.2), `languages` (entries with `code` and `targets`), `hosted_private`, `hosted_user_daily_chars`, `hosted_server_monthly_chars` |
| `PutTranslationSettingsRequestV1` | `enabled` and `hosted_private`, both required in the `PUT` form for operators. `hosted_private: true` is refused (`400`) while the provider is self-hosted, and a provider change resets it to the configured value: an allowance given to one provider never carries over to another. |
| `conch.translation_ready.v1` frame | `schema` and `translation` (one `MessageTranslationV1` per waiting request, carrying that request's `request_id`), on the per-person socket, to the requesting person's sessions only |
| `conch.translation_reset.v1` frame | `schema`, `scope` (`server` with neither id, `channel` with `channel_id` only, or `dm` with `conversation_id` only), `reason` (`provider_changed`, `off`) and `provider_epoch` (added in T2). Sent on the per-person socket to every affected person when the provider changes, the server switch turns off, or a channel policy turns `off` (or `self_hosted_only` under a hosted provider). |
| Channel settings field `translation` | `inherit`, `self_hosted_only`, `off` (slice T7) |
| Language tag vocabulary | a validated BCP 47 subset in `vocabularies.go`, exported to TypeScript |
| `WhoAmICapabilitiesV1.translation` | added in T3 (#2837), optional, omitted when false: true when the server has a provider configured and its switch on. A client asks `GET /v1/translation/settings` only then, so a server with none sees no request that would answer `404 translation_unavailable` (and a browser logs no failed request). It says nothing of the caller's consent or of any one channel. Turning the switch on sends no frame: an open page learns it the next time it reads whoami. |

Routes (sketch): `POST /v2/channels/{channel}/translations`, `POST /v1/dms/{conversation}/translations`, `GET/PUT /v1/translation/preferences`, `GET/PUT /v1/translation/settings`. MCP: `read_channel` is unchanged; a `translate_messages` tool follows in T8 for parity.

**Matching a result (the client rule).** A client keeps, per message (`kind`, the matching `channel_id` or `conversation_id`, `message_id`), at most one outstanding request: (`request_id`, `revision`, `target`). A response item or frame is applied only if its `request_id` is that outstanding id **and** `kind`, the matching `channel_id` or `conversation_id`, `message_id`, `revision` and `target` match. A `not_found` item carries no `revision` and matches on the other fields. Anything else is dropped. Every new request for a message (a target change, a Retry, a re-request after reconnect) replaces the outstanding id, so no answer to an abandoned request can overwrite a newer one; a channel and a DM message sharing an id never mix; a late result for an older revision is ignored (message-editing §7.1 already replaced the message). Each session has its own request ids, so another session's frame is ignored.

**Reset.** On every provider change, conchd increments a persisted `provider_epoch` counter in the same transaction that deletes every stored disclosure acknowledgement, hosted opt-in and cache row whose `provider_id` differs from the new provider's. It then sends the `server` reset with reason `provider_changed` and the new epoch (ADR-021). On `conch.translation_reset.v1`, or on any answer whose `provider.id` differs from the one the client knows, the client drops every pending request and every displayed translation in scope and shows the originals. After `provider_changed` it also shows the new disclosure before translating again.

The client remembers the epoch from the settings answer and updates it when it handles a `provider_changed` reset. On every socket hello it re-reads settings. If the epoch differs from the remembered value, it applies the same server-wide `provider_changed` reset before re-requesting any translation, then remembers the new epoch. This clears every pending request and displayed translation even if the provider switched from A to B and back to A while the client was disconnected.

**Missed completions, failures included.** The per-person socket does not replay what a socket missed (`internal/server/person_stream.go:50-51`). After the socket's next hello and any reset, the client re-requests each remaining item without a terminal answer with a new `request_id` and a backoff from 5 s to 60 s. Inside the 24 h recovery window (§7), the server returns the recorded outcome free while the record still exists. A request can also join a running job free. If the record expires or a provider change or sweep deletes it, the next eligible request starts new work and is charged if there is no running job to join.

## 5. Privacy and disclosure

### 5.1 The locality rule

| Conversation | `self_hosted` provider | `hosted` provider |
| --- | --- | --- |
| Server switch off (`enabled: false`), or channel policy `off` | **Denied**, `translation_off` | **Denied**, `translation_off` |
| Channel policy `self_hosted_only` | Allowed | Denied, `remote_not_allowed` |
| Public channel, policy `inherit` | Allowed | Allowed once the operator enabled the provider and the person accepted its disclosure (§5.2) |
| Private channel, net, whisper, thread in either; policy `inherit` | Allowed | **Only if** `--translate-hosted-private` is on **and** the requesting person opted in for the current `provider_id` |
| DM (no channel policy) | Allowed | **Only if** `--translate-hosted-private` is on **and** the requesting person opted in for the current `provider_id` |

`off` denies everything: cache hits, joins, queued jobs (cancelled at the next admission check) and frames for results already computed. Cached rows stay, as derived data, but are not served while `off`. The table is applied at every check of §4.4: at the request, before each provider call and before each delivery, in conchd, never only in clients. A refused item is `remote_not_allowed`, shown as "Translation for private conversations isn't enabled here" with a link to the setting. It is a hard rule: no setting combination, role or agent credential sends a private conversation to a `hosted` provider without both switches.

### 5.2 What a person is told, and when

- **Consent is bound to a provider.** `provider_id` is the endpoint identity of §2.3 (scheme, host, port, path), so it changes whenever the destination changes. Both the disclosure acknowledgement and the hosted opt-in are stored as the `provider_id` the person saw (`disclosure_ack_provider_id`, `hosted_opt_in_provider_id`), and conchd enforces them (§4.4 steps 5 and 7, and again before sending). When the operator changes provider, conchd deletes every acknowledgement, opt-in and cache row whose `provider_id` differs from the new provider's, in the same step as it sends the reset frame (ADR-021). Translation stops for each person, auto mode included, until they accept the new disclosure, and private conversations stay off a hosted provider until they opt in again for that provider. Returning to a previous provider requires fresh consent.
- **Before the first translation** with a given provider (the first Translate, or turning auto-translate on), a sheet: "Messages you translate are sent to *endpoint* (run by this server's operator / a hosted service the operator chose). The translation is machine-made and may be wrong." It names the endpoint, locality and the operator's retention statement. Accepting is stored server-side, so one acknowledgement covers every device until the provider changes (UX-08).
- **Retention outside Conch.** Conch's cache (§4.3) is all Conch controls. The provider may keep what it receives: a self-hosted LibreTranslate keeps what its operator configures, a hosted vendor what its terms allow. The operator records this in `provider_retention` (free text, required before a `hosted` provider is enabled); the disclosure shows it verbatim and says Conch cannot enforce it.
- **The hosted opt-in** toggle is drawn only when the provider is `hosted`, names that endpoint, says that private conversations and DMs would be sent to it, and is off by default.
- **Always visible:** Settings → Language and translation shows the endpoint, locality and the limits; a translated message's indicator offers "About translation" (a sign with that name), which opens that section with its heading focused, so the explanation is written once.
- **Authors:** the server's about page lists the translation provider and locality, so a member knows their messages may be translated by readers. Whether an author may veto hosted translation of their own private messages is Nick's choice (Q2).

## 6. UX per client

Web and the Electron desktop app (Linux, Windows) are one React implementation. Android is the React Native app (channels only until #2037 allows DMs on the phone; the phone browser gets everything). No client uses or assumes browser-built-in translation; Electron has none.

### 6.1 Preference (UX-08, UX-22)

Settings → **Language and translation**: Preferred reading language (a picker of the provider's languages, names from `Intl.DisplayNames` in the reader's UI locale; prefilled from the client locale but not saved until confirmed), **Translate messages automatically** (off by default), **Don't translate** (languages the person reads, default the preferred language only), **Allow hosted translation of private conversations** (only when hosted). Stored server-side, so one choice follows the person to every client. Hidden entirely when the server has no provider (UX-07: no control for a feature that does not exist): the client reads whoami's `capabilities.translation` (§4.5) and asks for the settings and preferences only when it is true. Edits not yet saved survive a background read of the preference.

### 6.2 Message states

| State | Shown | Rule |
| --- | --- | --- |
| Auto, translation arriving | Original body, and under it a muted "Translating…" line | UX-06/UX-07: the message is shown on arrival; translation never delays it |
| Translated | Translated body; under it "Translated from Spanish · **Show original**" | UX-17: told apart by text, not colour only (UX-22) |
| Showing original | Original body; "Spanish · **Show translation**" | Per message, per session; not stored |
| Auto: same language, uncertain, no text | Original, no indicator | Same-language messages stay unchanged (owner direction) |
| Failed, provider down, timed out | Original body; "Couldn't translate · **Retry**" for explicit requests, Retry enabled once `retry_after_ms` has passed; auto mode, after its three attempts, shows one banner per conversation, not one per message: "Translation is unavailable right now" | UX-23: honest, original always readable, no fabricated text |
| Off in this channel | Original; no translation items in the menu; the header's channel info says "Translation is off in this channel" | §5.1 |
| Explicit, already in the target | Original; "Looks like it's already in French · **Translate to…**" | §3 |
| Access lost while pending | The UX-05 rule clears the view; no translation is shown later | §4.4 |
| Unsupported language | Original; "Can't translate from *language*" (explicit only) | UX-17, UX-23 |
| Limit reached | Original; "Translation limit reached, resets at 00:00" | §7 |
| Remote not allowed | Original; one-line explanation and a link to the setting | §5.1 |
| Edited after translation | The `edited_at` client rule replaces the message; its translation is dropped and re-requested | message-editing §7.1 |
| Removed | Tombstone only; no translation is kept or shown | §4.3 |

Swapping text changes a message's height. The conversation keeps the reader's scroll anchor while translations arrive, so a reader in older history is not moved (UX-07). Auto mode requests only messages in or near the viewport, in batches of up to 50.

### 6.3 The per-message action (UX-21)

The existing message menu (`MessageMenu.tsx`: ⋯ button, right-click, long press, Enter or Space) gains **Translate** (when not translated, or when auto is off or uncertain), **Show original** / **Show translation**, and **Translate to…** (a language sheet, for another language than the preference). "Copy text" copies what is shown; a translated message adds "Copy original". Reply and quote always use the original. On Android the same items sit in the long-press sheet and the 44 px ⋯ button (mobile-app-ux "Message menu" row).

**DMs:** today the DM transcript opens its menu only on the reader's own messages (`hasActions = mine && …`, `web/src/dm/DmTranscript.tsx:124`). T4 opens it on every message that is not removed: incoming messages get the translation items (and Copy), Edit and Remove stay on the author's own messages only, as now. The menu's accessible name and openers (⋯, right-click, long press, keyboard) are the same for incoming and own messages. As built (#2838), one's own direct messages keep exactly Edit and Remove, and without a provider, or while direct messages are off, incoming ones have no menu, as before.

**Bounded chat menu.** `ActionsMenu` flips up or down on open (`web/src/MessageMenu.tsx:54-64`), but `.actions-menu` has no height bound (`web/src/app.css:2386`), so a menu taller than the space on either side clips on a short phone, more so at 200 % text. Chat menus only (the channel conversation and `DmTranscript`; channel, member and admin menus share the component and keep their layout) get a `chat` placement:

- below 700 px wide, a sheet anchored directly above the composer, `max-height` = `visualViewport.height` − the composer's height − the top safe area − 8 px, scrolling inside, so the composer stays visible and usable while it is open;
- wider, bounded to the larger side of the flip, scrolling inside;
- Arrow keys, Home and End scroll the focused item into view;
- re-measured whenever the items change while open (a translation arriving turns Translate into Show original); focus stays on the same item key, or the first item if that key went;
- Translate to… opens its own full-height language sheet, so translation adds at most two items to the menu.

Per-channel: the conversation header menu gains "Auto-translate in this channel: On / Off" (slice T6).

### 6.4 Accessibility (UX-22)

- The translated body carries `lang` set to the target tag and `dir="auto"`; showing the original sets `lang` to the detected source when known. Right-to-left translations (Arabic, Hebrew) lay out correctly.
- The message's accessible name includes "translated from Spanish". The indicator's button is a real button whose label names the action and the message ("Show original of Ada's message, 21:38").
- Auto translations are not announced (a live region per message would flood a screen reader). An explicit request announces its outcome once in the existing polite live region: "Translation ready" or "Couldn't translate".
- No animation on swap; 44 px targets on phones; nothing scrolls sideways at 200 % text (mobile-app-ux width rule).

### 6.5 Phone layout (UX-22)

The indicator is one row under the body, with Show original as its own 44 px target; in that height the words may take two short lines, so the language is not cut off, and the sign for About translation follows them. The message menu is the bounded sheet of §6.3. The language sheet is a full-height list with search. The "Translation unavailable" banner sits under the conversation header and does not cover the composer.

## 7. Limits and back-pressure

| Limit | Default | Spent on |
| --- | --- | --- |
| Request-count bucket, per principal | burst 30 requests, then 1 per second | every call of a translate route, whatever it holds; bounds the route's own reads (§4.4 step 3), not provider work |
| Per-person translation bucket | burst 200, then 1 per second | each message that starts **new** provider work (§4.4 step 9) |
| Guest translation bucket | burst 30, then 1 per 10 s | as above |
| Server translation bucket | burst 1000, then 10 per second (`--translate-server-rate`) | as above, across everyone; empty → `rate_limited` with `retry_after_ms` |
| Provider concurrency | 4 requests in flight (`--translate-concurrency`) | per server |
| Queue | 512 messages; beyond it `pending` items become `failed` with `retry_after_ms` | per server |
| Timeout | 10 s per provider call | per call |
| Body size | 4 × `--translate-max-chars` bytes (8000 with the default 2000; `translateMaxBodyFactor`) | a body over it answers `not_translatable`, checked before it is parsed, segmented or charged, at the route and again by the worker after admission (`MessageTranslationV1` has no reason on `not_translatable`, so clients show it as "can't be translated") |
| Provider batches per job | 8 (`translateMaxBatchesPerJob`) | a backstop behind the body size: a job that would send more answers `not_translatable` without a Translate call |
| Provider output | each segment at most 8 × its input bytes plus 256; at most 256 KiB per batch; at most 1 MiB read of any answer | past it the call is a transient `failed`, `provider_error`, and nothing is recorded or delivered |
| Language list | read at most once an hour, through the breaker and the timeout; a failed read is remembered for 30 s, during which the last list (or none) is used without asking again | GET settings never waits on it: a stale list is refreshed in the background |
| Circuit breaker | 5 consecutive failures open it for 60 s; meanwhile every uncached item is `failed`, reason `provider_unavailable`, without calling the provider | per server |
| Hosted only: per-person daily characters | 50 000 (`--translate-hosted-user-daily-chars`) | characters sent; `limit_reached` past it |
| Hosted only: per-server monthly characters | operator-set; `0` means no cap | as above; shown to members in settings |

**One job per key, charged once.** Work is keyed by the cache key (kind, message, revision, target, provider), plus a detection key without the target. The first request for a key that misses the cache creates the job and pays: one token from the requester's bucket and one from the server's, and, for a hosted provider, a reservation of the segment characters against the requester's daily and the server's monthly cap. Every later request for the same key while the job runs joins it as a waiter and pays nothing; after it finishes, it is a cache hit and pays nothing. So a busy channel where fifty readers auto-translate one message into Spanish costs one provider call and one charge. A job that fails or is cancelled before the provider is called refunds its tokens and reservation; one the provider answered (even with an error) keeps the character charge, since a hosted vendor may bill it. If the paying requester is dropped at an admission check but other waiters remain, the job still runs on the original charge.

**Outcome records and the recovery window.** Every terminal outcome is a `translation_cache` row under the cache key, revision included: successes and deterministic failures (`unsupported_language`, or `failed` with reason `markup_lost`) until invalidated or swept (§4.3), transient failures (timeout, provider error, breaker open, redirect) for **24 h** (`expires_at`) unless invalidated or swept sooner. 24 h covers a phone that slept overnight or lost its socket for a working day; the rows are small and inside the size cap. Inside the window a re-request, auto or after a reconnect, gets the recorded outcome free while the record still exists. A provider change or sweep can delete it sooner (§4.3). Once the record expires or is deleted, the next eligible request starts new work and is charged if there is no running job to join. An explicit Retry (`retry: true`) once `retry_after_ms` has passed replaces the record and is charged as new work. Auto mode stops after three attempts per message (§3).

**Delivery never waits.** Nothing on the post, edit, socket or notification path calls the translator. The translate route answers immediately with cached results and `pending` for the rest; when the provider answers, the result is cached and pushed to the requester's sessions as `conch.translation_ready.v1`. A client without the person socket open re-requests after `retry_after_ms`. Buckets are in memory like every conchd limit (a restart refills them); hosted character counters are stored so a restart does not reset a cost cap.

## 8. Test fixtures and shared cases

Each slice in §10 carries the tests of the behaviour it introduces. They share:

- **Multilingual corpus:** `internal/server/translate/testdata/` in English, Spanish, German, Russian, Japanese, Chinese, Arabic, plus mixed-language, short ("ok", "jaja"), emoji-only, code-only, mention-only, URL-heavy, a fenced code block mid-message, and each placeholder edge (adjacent mentions, a mention inside emphasis).
- **Fake provider:** an `httptest` server speaking the LibreTranslate API, deterministic (tags each segment with the target), with switches for detection confidence, latency, 500s, timeouts, refused connections, redirects and placeholder mangling; and a fake clock.
- **Client cases**, run by each client slice for what that slice has built: (C1) auto and explicit translation; (C2) fallback: `uncertain`, `unsupported_language`, explicit same language, Translate to… a "don't translate" language; (C3) provider down and breaker open: banner, original readable; (C4) delayed completion (5 s): original readable, "Translating…" shown, no scroll jump; (C5) access lost while pending: view cleared, nothing shown later; (C6) reset while pending or displayed (translation turned off, provider changed, or A → B → A while disconnected): pending and shown translations dropped; (C7) endpoint changed: disclosure again, nothing translated until accepted; (C8) missed frame after reconnect: a retained outcome is free inside the 24 h window and a cached failure carries its original reason. Expiry or early deletion makes a later request new charged work if no job is running.

## 9. Dependencies

| Path | New dependency | Sign-off |
| --- | --- | --- |
| Recommended (a), server | None: `net/http`, `encoding/json` | none |
| Recommended (a), web and desktop | None: `Intl.DisplayNames` for language names | none |
| Recommended (a), Android | None expected; if Hermes lacks `Intl.DisplayNames`, a generated name table from `pkg/schema` instead of a package | none |
| The provider itself | LibreTranslate (AGPL-3.0) runs as the operator's separate process; Conch neither links nor ships it. Docs may give an example container line | none for the code; Nick may want to bless naming it in `docs/deploy.md` |
| (c) hosted adapters | None: stdlib HTTP per vendor | none for code; each vendor named in docs is a product choice |
| (b) client-local, if T9 goes ahead | npm `@browsermt/bergamot-translator` (MPL-2.0) and model files; CSP `'wasm-unsafe-eval'`; Android ML Kit or ONNX Runtime | each line needs Nick's sign-off and an allowlist entry |
| Optional in-process detector | Go `github.com/abadojack/whatlanggo` (MIT), only if provider detection proves too costly on hosted | Nick's sign-off and `deps-allowlist.txt` |

## 10. Phasing

T1 merged in PR #2845. Each remaining slice is scoped as its own issue, executable cold, under the issue template.

- **T1 — Schema (protocol-designer).** Add the §4.5 types, vocabulary and constants with golden fixtures and TypeScript output. *Accepts when:* fixtures round-trip in Go and TS; `schema-compat` shows additive only. *Tests:* golden, `Validate` tables (bad tag, 51 ids, text without `translated`).
- **T2 — Server first slice, behind the provider flag (server-engineer).** Provider seam and LibreTranslate adapter; `self_hosted` only (`hosted` refused at start until T5); channel route; preferences and settings routes; cache, triggers, sweep; consent and jobs bound to `provider_id`; admission checks, conditional cache write, outcome records, reset frame (§4.4, §4.5, §7); buckets, queue, breaker; `translation_ready` frame. *Accepts when:* with no flag conchd behaves exactly as before (existing suite untouched), and the tests below pass. *Tests:* state order in both modes; per-reader eligibility (A's explicit translation of a short or "don't translate" message is not served to B's auto request); no `source: "auto"` sent; endpoint identity, 3xx refused with nothing re-sent, proxy variables ignored; segments, placeholders and spoilers into `parts`, `markup_lost`; cache key per revision; edit and removal triggers (FTS5 integrity unaffected); sweep and size cap; races with zero provider calls (edit, removal, sole waiter's membership lost, server switch off, provider changed while queued; access lost between `Detect` and `Translate`); a late answer writes no row; no frame to a reader who lost access or whose consent is for another provider; fifty concurrent requests make one call and one charge; recovery window on both sides with the fake clock (23 h 59 free, 24 h 01 charged); isolation rows for the channel route (non-member, whisper outside audience, net monitor, guest before history bound, removed message); post-to-frame latency unchanged with a 5 s provider; chat served with the provider down, breaker opens and closes.
- **T3 — Web and desktop (web-engineer).** Settings section, disclosure sheet, auto mode, every channel §6.2 state, menu items, accessibility, result matching, reset and re-request (§4.5), the bounded chat menu (§6.3), and a no-link render path for translated `text` parts beside `Linkified`. *Accepts when:* the tests below pass and `ui-pass` screenshots at desktop and phone sizes are reviewed against UX-07, UX-17, UX-21, UX-22, UX-23. *Tests:* unit: each state, `lang`/`dir`, accessible names, menu items, copy original, scroll anchor, a `text` part with `https://…` renders no link while a `link` part does, a spoiler part stays hidden, answers with the wrong kind, revision, target or `request_id` dropped, a reset clears pending and shown translations; bounded menu at 360×640 and 320×568, 100 % and 200 % text: the sheet's bottom edge is at or above the composer's top edge (bounding boxes), `elementFromPoint` at the composer's centre returns the composer, every item reachable by touch scroll and keyboard including after its items change while open, and the channel, member and admin menus' existing layout tests pass unchanged; Playwright C1–C8 in a channel (C6 by the server switch and by a provider change); Electron smoke on Linux and Windows: C1, C3, C4, C5.
- **T4 — DMs (server + web).** DM route with the act-as rule; the DM menu opens on incoming messages with the translation items only (§6.3). *Accepts when:* DM translation works for both parties and refuses act-as credentials and agents; Edit and Remove still appear only on one's own messages; no audit row names the counterparty. *Tests:* DM isolation rows (non-party, act-as credential, agent); unit: Translate on an incoming DM, no Edit or Remove on it; Playwright C1, C3, C5, C6 in a DM.
- **T5 — Hosted provider class (server + web; security-reviewer pass).** `hosted` locality, the §5.1 gate, the opt-in bound to `provider_id`, `https` only, the required retention statement, character reservations, stored counters, auto's 80 % stop. *Accepts when:* the tests below pass. *Tests:* every hosted row of §5.1, including "private channel, operator on, reader not opted in → `remote_not_allowed`" and "agent credential never reaches hosted for private"; changing scheme, host, port or path withdraws every opt-in; a redirecting hosted provider receives one request and nothing is forwarded; caps shown and enforced across a restart; Playwright C7 with the opt-in.
- **T6 — Per-channel personal auto override.** Header menu and preference field. *Accepts when:* a person can turn auto off in one channel on one client and every client follows. *Tests:* unit and Playwright: auto stops in that channel only, explicit Translate still works there.
- **T7 — Channel policy for managers.** `translation: inherit|self_hosted_only|off`, audited as a setting. *Accepts when:* `off` hides the action for every member and denies everything. *Tests:* the `off` and `self_hosted_only` rows of §5.1; `off` refuses cache hits, joins and queued work (zero provider calls) and sends the reset frame; Playwright C6 by channel policy.
- **T8 — Android channels, then TUI and MCP.** RN states and the long-press sheet; TUI marker and key; `translate_messages` tool. *Accepts when:* the tests below pass and the Android device run is recorded. *Tests:* Android Jest C1–C8 against a fake API; device run (DEVICE-RUN.md) of C3, C4, C5 and the long-press sheet at the largest font with the composer visible; TUI Go tests C1, C3, C5, C8; MCP tool tests for the policy gate, buckets and the channel isolation rows.
- **T9 — Evaluate a client-local provider (#672's local line).** Spike only, no merge to `web/`: Bergamot in Electron and the browser, quality and size per pair, CSP impact. *Accepts when:* a written record lets Nick decide whether (b) becomes a second provider for readers who do not trust the operator.

## 11. Questions for Nick

- **Q1 — First provider.** Ship T2 with `self_hosted` only and add hosted in T5? *Recommended:* yes.
- **Q2 — Author veto.** May a person forbid hosted translation of their own messages in DMs and private channels (a preference that turns their messages into `remote_not_allowed` for readers)? *Recommended:* yes, the preference exists and is off by default; operator and reader opt-in already gate it.
- **Q3 — Hosted cost defaults.** 50 000 characters per person per day and an operator-set monthly server cap, shown to members? *Recommended:* yes; operators may change both.
- **Q4 — Cache retention.** 30 days since last read, 256 MiB cap, in the main database and so in backups? *Recommended:* yes.
- **Q5 — Trusting the locality declaration.** Accept that `self_hosted` is the operator's declaration (with the public-address warning and the endpoint always shown), rather than conchd refusing public addresses? *Recommended:* accept; refusing would break a provider on the operator's own VPS reached by public IP.
- **Q6 — Android DMs.** Translation reaches phone DMs only when #2037 amends ADR-016 Decision 10. Confirm no separate decision is wanted here.

## 12. ADR needed

Yes: a new ADR (next free number) for **optional message translation providers and the remote-processing rule**: that conchd may send message plaintext to an operator-configured process, that the locality classes exist, and that private conversations reach a hosted provider only with both switches. It is a new data flow out of conchd for message content, broader than ntfy's content-free notifications, and #784 and #786 will inherit it. This note does not write it; it is Nick's.
