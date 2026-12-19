# ADR-021: Optional translation providers and the remote-processing rule

- **Status:** Proposed. It is accepted when Nick merges the PR that adds it. The product decisions it records were made by Nick on 2026-12-13 ([#2501 comment](https://github.com/njdaniel/conch/issues/2501#issuecomment-7677492307): "go with the recommendations for all six questions"); this text is still his to accept.
- **Date:** 2026-12-13
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2834](https://github.com/njdaniel/conch/issues/2834), for [#2501](https://github.com/njdaniel/conch/issues/2501)
- **Design:** [docs/design/chat-translation.md](../design/chat-translation.md) (merged in #2828). Section numbers below refer to it. The design holds the detail: the provider seam, the state order, the wire shapes, the limits, the client states and the phasing T1 to T9.
- **Builds on:** [ADR-002](ADR-002-single-binary-sqlite.md) (the deployment invariant; optional integrations degrade gracefully), [ADR-001](ADR-001-mcp-native-architecture.md) (API first), [ADR-017](ADR-017-local-direct-messages-and-calls.md) (DMs, the act-as rule, no counterparty in audit).
- **Amends:** nothing. It adds a new kind of optional integration beside ntfy, Litestream and LiveKit; D3 is unchanged.
- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): The translation provider stays instance configuration. Enablement and cost attribution are per community. The text below is unchanged.

## Context

Nick made automatic translation of chat a near-term requirement on 2026-12-04. No translation code exists today. Every way of doing it sends message text somewhere: to a process the operator runs, to a model on the reader's device, or to a third-party API.

Conch has no end-to-end encryption, so the operator already sees plaintext. A provider on the operator's own host or LAN adds no new party. A hosted API does add one, with its own terms and retention, and that matters most for DMs and private channels. Until now, message content has never left `conchd` except to the clients of people who may read it: ntfy carries approval notifications, not chat. So this is a new data flow out of `conchd` for message content. The speech-provider and caption work (#784, #786) is expected to reuse the same seam and rule, which is why it is recorded here and not only in the design.

## Decision

1. **Translation is an optional integration that degrades gracefully (ADR-002).** `conchd` calls an operator-configured provider over HTTP behind one provider interface (design §2.3). The first adapter speaks the LibreTranslate API. When no provider is configured, nothing changes: the translate routes answer `404 translation_unavailable` and clients draw no control. When a provider is down, slow or failing, chat is unaffected. Nothing on the post, edit, socket or notification path calls the translator, and delivery never waits on it (§7). The provider is a separate process that Conch neither links nor ships, and the recommended path adds no dependency (§9).

2. **Locality is the operator's declaration.** The operator declares each provider `self_hosted` or `hosted` (`--translate-locality`). `conchd` cannot verify that an endpoint is self-hosted, so it does not try to refuse public addresses. Refusing them would break a provider on the operator's own VPS reached by public IP. Instead, `conchd` logs a warning at start, and the admin console shows one, when a `self_hosted` endpoint resolves to a public address. The endpoint is always shown to members in full, so a wrong declaration is visible to everyone (§2.3; Q5). The first server slice (T2) ships `self_hosted` only, and `conchd` refuses `hosted` at start until T5 (Q1).

3. **The remote-processing rule for DMs and private channels.** A DM, or a message in a private channel, net, whisper or a thread in one, reaches a `hosted` provider **only if both** of these hold:
   - the operator turned on hosted processing of private conversations (`--translate-hosted-private`, off by default); and
   - the requesting reader opted in for the current provider (off by default).

   Public channels reach a hosted provider once the operator has enabled it and the reader has accepted its disclosure. A channel policy of `self_hosted_only` or `off` narrows this further (§5.1). `conchd` enforces the rule at the request, again before each provider call, and again before each delivery. Clients never enforce it alone. No role, setting combination or agent credential bypasses it.

   **Consent is bound to the provider id.** The provider id is derived from the adapter, the declared locality and the full normalized endpoint (scheme, host, port, path). The API key is not part of it. The reader's disclosure acknowledgement and hosted opt-in are both stored as the provider id the reader saw. A change to any part of the provider id is a new provider (§2.3, §5.2). When the configured provider changes, `conchd` deletes every stored acknowledgement, opt-in and cache row whose provider id is not the new provider's, in the same step as it sends the reset frame. So switching from A to B and back to A starts from zero: A needs a fresh disclosure and fresh opt-ins, and none of its old translations is served. So that text goes only to the exact endpoint a person consented to, the HTTP client **follows no redirect** (a 3xx is a failure), ignores proxy environment variables, and requires `https` for a `hosted` provider.

4. **A translation is a cache, never a message.** Translations live only in two derived tables in the main SQLite database. Results are keyed by message kind, message id, revision, target language and provider id. Detections are keyed by the same fields without the target language, so one detection is shared by every target. No row names a reader. A translation is never written to `messages`, revisions, the search index, reactions, read marks, notifications or the broadcaster. It goes only to the requesting person's own sessions. The original keeps its id, body, edits and audit trail. An edit or a removal deletes the affected rows in its own transaction, and a late provider result cannot recreate them. Authorization is never cached: every read re-runs the reader's visibility check (§4.3, §4.4). There is no audit row per translation, since it would put DM reading on the audit log (ADR-017). Changes to provider settings and policies are audited as settings.

5. **Retention.** By default, cache rows unread for **30 days** are swept, and both tables together are capped at **256 MiB**, past which the least recently used rows go. The operator may change both (`--translate-cache-ttl`, `--translate-cache-max-bytes`). Because the rows sit in the main database, they ride in backups and roll back with a restore (§4.3; Q4). What the provider itself keeps is outside Conch's control. The operator states it in `provider_retention`, which is required before a hosted provider is enabled, and the disclosure shows it verbatim.

6. **Author veto.** A person may forbid hosted translation of their own messages. The veto has exactly the scope of the rule in Decision 3: DMs, private channels, nets, whispers and threads in any of them. Readers then get `remote_not_allowed` for those messages from a hosted provider. The veto is checked wherever that rule is: at the request, before every provider call and before every delivery. A veto set while a job is running therefore takes effect: the text is not sent, or the result is not delivered. The preference exists and is **off by default**. The operator switch and the reader opt-in already gate hosted processing of private conversations (Q2).

7. **Hosted cost limits.** A hosted provider has a default per-person cap of **50,000 characters a day**, which the operator may change (`--translate-hosted-user-daily-chars`), and an operator-set monthly server cap. Both are shown to members, and the counters survive a restart (§7; Q3).

## Alternatives considered

| Option | Why not, or why not yet |
| --- | --- |
| **Client-local models as the default** (Bergamot in the browser and Electron, ML Kit or ONNX on Android) | This gives the best privacy, but it needs three implementations with differing language lists and quality, and every reader translates every message because nothing is shared. It also needs new npm and Android dependencies and `'wasm-unsafe-eval'` in conchd's CSP. Conch's threat model already trusts the operator with plaintext. Kept as an evaluation spike (T9, #672's local line) for readers who do not trust their operator (§2.1, §2.2). |
| **A hosted API as the default** | It gives the best quality, but it adds a third party to every conversation by default, along with per-character cost. Kept as an explicitly enabled second class that needs two opt-ins for private conversations. |
| **Translate on post and store the result** | This spends provider work on messages nobody asks to translate. It also puts the translator on the delivery path and makes a translation look like message content. A reader asks, and the result is a cache. |
| **Store translations as messages or revisions** | They would then reach search, notifications, audit and other readers, and could be mistaken for the author's words. Rejected by Decision 4. |
| **`conchd` refuses public addresses for `self_hosted`** | This would break a provider on the operator's own VPS reached by public IP. A warning plus the endpoint always shown is honest without breaking that setup (Q5). |
| **Consent bound to a vendor name or locality only** | An endpoint change would then silently reroute text that people had consented to send elsewhere. Binding consent to the full endpoint, with no redirects, keeps consent exact. |
| **Client-side language detection** | It would need new dependencies and would behave differently per client. The provider's detect call is cached and shared (§3). |
| **Browser built-in translation** | It is not present in Electron or React Native, and it is outside Conch's control of where text goes (§6). |
| **An audit row per translation** | It would record who read which DM, against ADR-017. Only aggregate counters and settings changes are kept. |

## Consequences

- **Nothing is built by this ADR.** It authorizes the slices T1 to T9 of design §10 to proceed under their own issues. The schema additions (T1) go through `schema-change`, and the hosted class (T5) gets a `security-reviewer` pass.
- **A new outbound flow of message content exists** whenever an operator configures a provider. The deployment invariant is untouched, because no provider is a supported configuration and chat never depends on one.
- **Operators carry the locality declaration.** A wrong `self_hosted` declaration is visible to members, but it is not prevented. The warning and the disclosed endpoint are the safeguard.
- **Changing the provider is disruptive by design.** Every consent and every cached translation is dropped, and readers see the disclosure again before anything is translated.
- **Cache storage is bounded** (30 days, 256 MiB) and in backups. Dropping it loses only provider cost.
- **#784 and #786 inherit this rule.** Any later provider of speech or captions uses the same locality classes, the provider-id-bound consent and the two-switch rule for private conversations, or it needs its own ADR.
- **Android DMs wait for #2037.** Translation reaches phone DMs only when #2037 amends ADR-016 Decision 10. Android channels are slice T8, and phone-browser users get DMs through the web client (Q6).
