# Design: LLM-powered server chatbots

- **Status:** Draft for Nick, **revision 6**. It answers five rounds of security and architecture review (of 4abc5fbd, 17039764, 30c53752, 51512ce6 and af77a152); see §6. Nothing here is authorized until [ADR-023](../adr/ADR-023-server-chatbots.md) is accepted. Every child issue in [server-chatbots-issues.md](server-chatbots-issues.md) is blocked on that.
- **Epic:** [#2915](https://github.com/njdaniel/conch/issues/2915). **Threat model:** [server-chatbots-threat-model.md](server-chatbots-threat-model.md).
- **Builds on:** ADR-000 D3, D4, D6 and D10; [ADR-001](../adr/ADR-001-mcp-native-architecture.md) (parity); [ADR-002](../adr/ADR-002-single-binary-sqlite.md) (deployment invariant); [ADR-021](../adr/ADR-021-optional-translation-providers.md) (remote-processing rule; Proposed); the Permissions v2 amendment draft ([ADR-014 amendment](../adr/drafts/ADR-014-amendment-permissions-v2.md), A4 for voice); [agent-manifest.md](agent-manifest.md); [ai-administrators.md](ai-administrators.md); [webhook-adapter.md](webhook-adapter.md).
- **Distinct from:** [#2582](https://github.com/njdaniel/conch/pull/2582) and [#2583](https://github.com/njdaniel/conch/pull/2583) (ADR-020, personal assistant delegation). An assistant acts *as a person* through an `assistant` credential. A server bot acts *as itself*, as an agent principal with a manifest. It never holds a person's credential, never carries `via: assistant`, and uses none of the `assistant_*` names.

## 0. Summary

A server bot is an ordinary **agent principal** with a manifest (D10), plus a non-secret **bot profile** in `conchd`. The profile tells members it is an LLM bot and discloses its persona, model, provider locality and retention.

A principal with a profile is a **profiled bot**. For profiled bots, `conchd` narrows *what content it hands over*:

- live frames only for messages that invoke the bot;
- context only through one trigger-bound route, scoped to what the invoker could see;
- no other read route at all;
- every write pinned to its trigger, with one reply per trigger.

The narrowing is about data flow to a model and possibly a third party. It is not a narrowing of the bot's standing; see §1.3.

The bot runs in a separate process, **`conch-bots`**. It is a client of the public REST/WS API and MCP, and it holds the provider keys on its own host. `conchd` gains no LLM code, no provider secrets and no required process.

Text comes first, then read tools, then approval-gated write tools. Voice comes last, with only its seams here.

Throughout, **[S]** marks a rule `conchd` enforces and **[W]** marks one only the worker enforces. Everything marked [W] is listed in the threat model's blast-radius section (TM §5).

## 1. Audit of existing infrastructure

### 1.1 What exists and is reused

| Mechanism | Where | Reuse |
|---|---|---|
| Agent principal kind | `pkg/schema/principal.go` (`human`, `agent`); `POST /v0/principals` (`manage_members`); unique `principals.name` | A bot **is** an agent. No new principal kind. |
| Manifest (D10) | `conch.agent_manifest.v1`, `internal/server/authz.go`, [agent-manifest.md](agent-manifest.md) | Capabilities, per-channel grants and per-capability rate limits. Fail-closed, enforced server-side, and denials audited as `access_denied`; repeated identical denials are thinned, with a count. |
| Credentials | `internal/server/credentials.go`, `store/credentials.go` | `conch_` bearer tokens, hashed at rest, with rotate, renew, revoke and revoke-all; revoking closes the credential's sockets at once. The issuer subset rule (`store/act_as_subset.go`) covers catalog `permissions`, not the whole manifest. |
| Live messages | `GET /v2/ws?channel=&after=` (`ws.go`) | Push delivery with replay. Membership and the manifest are checked at the upgrade. Removal, or a manifest write that revokes the read grant, drops the socket (`dropAgentSubscriptionsRevokedBy`). A dropped socket can still drain frames already queued in its buffer, and replay checks liveness separately from writing. The 30 s recheck re-reads only the credential. Live frames are filtered by the hub's audience logic, and pass a per-frame gate only for a history-bounded reader. Replay is a separate store read. **These facts shape §2.2.** |
| Run anchoring | `start_run` with `message_id` (`pkg/schema/run.go`): such a run is visible to exactly the message's audience | Each reply is a run anchored to its trigger. |
| Runs, activity, interventions, sessions | MCP and REST twins ([webhook-adapter.md](webhook-adapter.md)) | Visible bot work, cancel, and presence with model. |
| Approvals | `request_approval`, `await_decision`, `check_decision`; decisions humans-only; `ErrSelfDecision` blocks the requester only | The gate for write tools (§2.6), with additions. |
| AI administrators | [ai-administrators.md](ai-administrators.md); `admin.act`; server-run stored actions (`store/admin_actions.go`) | The pattern for server-executed writes. Never given to profiled bots (§2.1). Its §5.1 stance is adopted: injection is bounded, not solved. |
| Reference runtime | `internal/adapter`, `conch-adapter` (formerly `conch-bot`, #71 and #120) | Policies reused: self-filter, humans-only by default, reply caps, backlog fast-forward, refusals never widened, `PR_SET_DUMPABLE` hardening. Its subprocess mode is one channel per process, polls, runs a CLI per reply and keeps its cursor in memory, so its loop is not reused. It also has a relay mode, which isn't relevant here. Its **default command** runs `claude -p` with `--dangerously-skip-permissions` (`command.go`). |
| Mention rule | `schema.Mentions` (`pkg/schema/mention.go`), fixtures `testdata/rules/mentions.json` | The server's frame gate and the worker call the same function. |
| Provider seam and rule | `internal/server/translate` (`Provider`, `NormalizeEndpoint`, which refuses userinfo, query and fragment; no redirects; proxy env ignored); ADR-021 | Copied as a pattern: locality classes, provider-id binding, required retention text and cost caps. ADR-021's **author veto is not built yet** (§2.5). |
| Agents in voice | Permissions v2 A4 (draft) | Voice (§2.7) builds on it. |
| Audit | `audit_events`, append-only by triggers, not hash-chained; `GET /v1/audit` | All configuration and denials are audited. |
| Release | `.github/workflows/release.yml` builds `conchd` and `conch` only | `conch-bots` must be added (§3.3). |

### 1.2 Gaps

1. Members can't tell that an agent is an LLM bot, or where their text goes. → `conch.bot_profile.v1` (§2.1).
2. There is no server-side control over what an agent reads and hands to a model. → the profiled-bot read contract (§2.2).
3. Live `/v2/ws` frames for unbounded readers skip the per-frame gate, and a profile or policy change has no hub drop. → §2.2 [S].
4. A bot reads more than its invoker can, for example a guest bound by history. → invoker-bounded context (§2.2) [S].
5. Not every write capability carries a rate limit. → §2.1 [S].
6. The adapter doesn't scale to server bots. → the new worker (§3).
7. There is no spend accounting. → §2.4 [W].
8. ADR-021's author veto is unbuilt. → a prerequisite for hosted bots in private scopes (§2.5).
9. There is no release artifact for a worker. → §3.3.
10. Agents can't take part in voice yet. → Permissions v2 B4 and the voice freeze (#2641).

### 1.3 Policy fit: agents are first-class

A profiled bot holds exactly the capabilities its manifest grants, enforced by the same code as for any agent. The extra rules (§2.2, §2.5) govern **content flowing to a model and possibly a third party**, the same concern ADR-021 applies to a person's translation. They are tied to the profile, which an operator attaches by choice. An agent without a profile is unaffected.

The manifest restriction in §2.1 (no `admin.act`, `files.upload` or catalog permissions) follows from the same reason. A component that feeds untrusted text to a model mustn't hold authority a model could be talked into using. Nick should confirm this reading: Decision N2.

## 2. Design

### 2.1 Bot identity: agent principal + bot profile

`conch.bot_profile.v1` has one row per agent principal. It is flat, and all its fields are strings, ints or bools.

| Field | Notes |
|---|---|
| `schema`, `principal_id`, `created_at`, `updated_at` | As the manifest. |
| `enabled` | bool. False → hub drop of every socket and refusal of every read and post with reason `bot_disabled` [S]. |
| `persona` | Shown to members. ≤ 500 runes; no control or bidi characters. Not the system prompt. |
| `provider_adapter` | `ollama`, `openai_compatible`, `anthropic` or `gemini`. |
| `provider_endpoint` | Normalized with `translate.NormalizeEndpoint`. Userinfo, query and fragment are refused, so no key can ride in the URL [S]. Shown to members. A **declaration**: the worker never reads it (§2.3). |
| `provider_locality` | `self_hosted` or `hosted`, declared by the operator. |
| `provider_retention` | Required when `hosted`. ≤ 1000 runes; no control or bidi characters. |
| `model` | ≤ 128 runes, same character rule. |
| `provider_id` | Server-derived from adapter, locality and normalized endpoint. |
| `disclosure_version` | Server-incremented whenever persona, adapter, endpoint, locality, retention or model changes. Each increment re-announces the bot (§2.5). |
| `revision` | Server-incremented on every profile write. Jobs are bound to it (§2.3). |
| `trigger` | `mention_or_reply` (default; Decision N7) or `all`. `all` is effective only in channels that opted in [S] (§2.2). |
| `reply_to_agents` | bool, default false. |
| `context_messages` | 0–50, default 20. |
| `context_max_age_seconds` | Default 86400. |
| `memory` | `none` only. |

**Store rules [S]**, checked on every profile write and every manifest write for a principal with a profile, together, so neither write can loosen the other:

- **Allowed capabilities:** only `messages.read`, `messages.post`, `sessions.manage`, `runs.manage`, and, from phase 3 only, `approvals.request` and `approvals.check`. Never `admin.act`, `files.upload` or `approvals.await`, and the catalog `permissions` list must be empty. Per-channel grants are limited to `read`, `post` and `whisper`; there is no `post_net`, `whisper_agent` or `attach`.
- **Rate limits:** every held write capability carries one, with `window_seconds` **exactly 60** and `max` at most:

  | Capability | `max` per 60 s window |
  |---|---|
  | `messages.post` | 20 |
  | `runs.manage` | 120 |
  | `sessions.manage` | 30 |
  | `approvals.request` | 5 |

  Any other window is refused. The limiter is a sliding log, so a fixed 60 s window means a true sliding minute. A 1 s window can't multiply the cap, and a long window can't hide a burst. A write that loosens a limit, drops one, changes its window, or replaces the manifest without one is refused with `400 bot_manifest_policy`.
- **Channel cap:** at most 16 channel grants per profiled bot.
- **No deletion:** a profile can be disabled but not deleted. A profiled bot stays profiled, so it can't escape a channel's `bots: off` by dropping its profile. `bots: off` concerns profiled bots only; an unprofiled agent is governed by its manifest alone, which the policy UI states.

**Routes.**

| Route | Who | Notes |
|---|---|---|
| `PUT /v1/principals/{id}/bot-profile` | `manage_members`, with recent re-auth | Full replacement. Audited `bot_profile_created` or `bot_profile_replaced`, naming changed fields, never persona text. |
| `GET /v1/principals/{id}/bot-profile` | `manage_members` | |
| `GET /v1/bots/{id}` | Any member who shares a channel with the bot; otherwise 404 byte-identical to unknown | The public disclosure. |
| `GET /v1/bots/me` | The bot's own credential | Its profile, plus `channels: [{id, name, policy, always_on, opt_in}]` where it is both a member and granted `read`. This is how a fresh worker provisions itself. |

### 2.2 The profiled-bot contract [S]

This is the core control. It has five parts: entry points, frame delivery, the cutoff, context and writes. A principal becomes profiled when a profile is written, and stays profiled.

**1. Every entry point is classified.** A disposition table in `internal/server` holds one row for every registered REST route and every registered MCP tool. A structural test walks the inventory (`routeTable()` and the MCP tool list) and fails on any registration without a row, so a new route can't silently become reachable.

Dispositions apply to the **acting principal**, not only the HTTP caller. Enforcement sits at each identity-resolving dispatch point:
- the REST authorization step, for bearer routes;
- the MCP tool guard (`addAgentTool`), for `/mcp`, which resolves its own identity;
- hook ingest, which posts as the hook's principal. `POST /v1/hooks/{token}` refuses when that principal is profiled, answering the same `hook_not_found` it gives an unknown token. The check runs **twice**: first, right after the token resolves and before the rate-limit (429) and body-validation branches, so a profiled hook is indistinguishable from an unknown one; and again **inside the insert transaction**, so an ingest already in flight can't outlive a profile attachment.

Each row is one of:
- `bot_allow`: returns no channel content, or returns only gated content.
- `bot_bound`: a write, revalidated against the trigger in its write transaction (5 below).
- `bot_refuse`: refused with `bot_route`, audited.

Phase 1 dispositions:

| Disposition | Entry points |
|---|---|
| `bot_allow` | `GET /v2/ws` (with every frame gated); the context route; `GET /v1/bots/me`; session register, heartbeat and end (REST and MCP) |
| `bot_bound` | `POST /v2/channels/{c}/messages` and MCP `post_message`; `start_run`, `update_run` and `post_activity` (REST and MCP) |
| Cancel-only | Interventions: poll (`GET /v1/sessions/{id}/interventions`, MCP `poll_interventions`) and ack (REST and MCP). A profiled bot gets only `conch.bot_intervention.v1 {id, run_id, kind: "cancel"}` for cancels on its own runs, in both the poll and the ack response; other kinds and all free text are withheld. |
| `bot_refuse` | Everything else: v0 and v1 posts, history and ws; v2 history, search and revisions; edits and removals; reactions (read and write); translations; runs and sessions listings; members, authors and nets; the events socket; files; `read_channel`; approvals (until phase 3); webhook hooks (creating a hook bound to a profiled bot is refused; ingest through an existing hook is refused as above) |

**2. Frame delivery.** Every frame on a profiled bot's socket, live or replayed, passes the frame gate. The bot must be enabled and the channel policy must admit it (§2.5). For a hosted bot, the opt-in must hold, and before SB10 hosted delivery is closed entirely. These preconditions apply to every branch. A frame is then delivered only if one of these holds:
- (a) The message is **channel-wide** and either mentions the bot (`schema.Mentions`), or is a reply in a thread whose **root** invoked the bot (the default, N7), or `always_on` is set and the bot's `trigger` is `all`.

  "Root invoked the bot" is judged on the root's **current** text at gate time. An author who edits a mention in opts in, and one who edits it out stops later triggers. Either is the author's own choice.

  A bot answering partway through a thread doesn't make it listen to the rest of that thread. Later messages there must mention it. The wider option, "listening" in any thread the bot posted in (N7), would add a server-derived "bot listening in this thread" indicator.
- (b) The message is a **whisper whose recipients include the bot and no other agent**. A whisper that names another agent would need `whisper_agent`, which a profiled bot can't hold, so phase 1 excludes it.

Net messages are never delivered. Edits, removals and reactions aren't delivered.

**3. Cutoff on a state change.** The trigger is **any committed change to an input of the gate predicate**. Today that is:
- the profile: written, enabled or disabled, or attached to an agent that is already connected;
- the channel policy, an opt-in, or `always_on`;
- the channel turned private through the existing settings route, or archived;
- the bot removed from the channel, or banned from it;
- the bot principal disabled;
- an edit that changes whether a thread root invokes a bot (a mention added to or removed from the root);
- the manifest's read grant revoked, or suspended by the sponsor's ceiling (#3417): the bot's sponsor moved, gone from the channel, disabled, or its role changed;
- the credential revoked.

SB10 will add the author veto. A later change that adds an input to the predicate adds it to this list in the same PR, and the structural test lists the inputs.

**The generation protocol (a seqlock).** There is **one server-wide** bot gate state: a generation G and a count of in-flight changes N, updated together under one small mutex. A single server-wide state means a channel-wide change needs no list of affected bots, and overlapping changes compose.
- **Change.** Before its transaction commits, a change increments N and bumps G. After it commits or rolls back, it bumps G again and decrements N. The second step sits in a `defer`. The two steps enclose only the server's own work, so no bot waits for a client (issue #3691): the request body is read in full before the first, and the answer is written after the second. The body is read within the route's own size limit and for at most 30 seconds; one that doesn't arrive in that time is refused with a 400.
- **Gate.** The gate reads (G, N) **before** its store read, evaluates the predicate against the store, and stamps the frame with the G it read, marked **stable** only if N was 0.
- **Send check.** A frame is sent only if its stamp is stable, equals the current G, and N is 0 now.

The result:
- A frame gated before a change, or while any change is in flight, can never be sent. Its stamp is old or unstable, and is discarded.
- Only frames gated with no change in flight, against committed state, pass.
- On rollback, or for a bot the change didn't concern, the discarded frames are redelivered by the next cursor sweep (§2.4). Changes are rare administrative acts, so that costs at most one sweep interval of delay.

After commit, the change calls `dropBotSubscriptions`.

**Admission.** Every socket kind (v0, v1, v2, events) checks the principal's profile status **after** its hub subscription is registered. An upgrade racing a profile attachment is then either dropped by the drop or refused at admission. Attaching a profile drops every socket the principal holds, and on reconnect the dispositions refuse all but `/v2/ws` with `resume=1`.

**The send-authorization point.** It is a single step in each socket's send loop: apply the send check above, then hand the frame to the writer. It covers buffered live frames and every replay page. The guarantee is that **after the change commits, at most one frame per socket that was authorized under the old generation is sent**: the frame that passed authorization before the bump, whether its write started before or after the commit. Every later frame is discarded. SB3 tests:
- a commit injected between authorization and write;
- a frame gated while a change is in flight, which must be discarded;
- two overlapping changes;
- a rollback. The one-frame bound is an accepted limitation (§6).

The generation also gates the context route and the write paths, so queued worker jobs fail there.

**4. Context.** The context route is bot-only:

```
GET /v2/channels/{c}/messages/{trigger_id}/context?limit=N&revision=R
```

It is decided by **one store function**, `store.BotContext(bot, trigger, limit, maxAge)`, in one read transaction:
- resolve the trigger and its author from the stored row;
- check that the trigger passes the frame gate now;
- check that both the bot and the author are current members, enabled, and able to see the trigger;
- select candidates in the trigger's scope: for a channel-wide trigger, channel-wide messages of its thread, or of the main timeline if it isn't a reply; for a whisper trigger, messages to the identical recipient set;
- keep only messages visible to **both** readers under their history bounds, and only then apply `limit` and `context_max_age_seconds`.

Handlers don't build readers for other principals. The store function owns the rule, and the visibility guard test is extended to cover it.

The schema's validator for `conch.message_context.v1` (SB1) checks only what the document alone shows: the trigger isn't removed or net-scoped, no message is net-scoped, a whisper trigger's context is whispers to the identical recipient set, and a channel-wide trigger's context is channel-wide and from its thread (its root or the root's replies) or, for a top-level trigger, the main timeline. **SB3 acceptance:** every other rule above needs server state and is the store function's alone, with a test each: the gate holds now (including a whisper trigger that names the bot and no other agent), both readers are current, enabled members who can see the trigger, every message is visible to both under their history bounds, and `limit` and `context_max_age_seconds` hold. The route also runs the schema validator on its answer.

Responses:
- `200 conch.message_context.v1`: the trigger, the context, and an `authors` map of `{id, name, kind, guest}` keyed by the author's id. An author whose every message here carries `guest_author` (a guest, or a guest since converted to an account) is a **guest entry**: `guest: true`, `kind: human`, and `name` is the guest handle those messages carry, never the account's current name. Any other author has `guest: false` and their current name; the route looks up a current name only for an author with at least one message here that has no `guest_author` [S]. In a mixed history the worker labels each guest-attributed message from that message's own `guest_author`, not from the map [W].
- `404 message_not_found`: the trigger was removed.
- `404 channel_not_found`: the channel doesn't exist, or the bot isn't in it. The two answers are the same (#3417).
- `403 forbidden`: the bot is in the channel, and its manifest, within its sponsor's ceiling, doesn't grant the read.
- `409 bot_not_invoked`: the trigger no longer passes the gate.
- `409 bot_invoker_gone`: the author has left, or is disabled.
- `409 bot_profile_changed`: `revision` isn't current (§2.3).

A `200` always includes the trigger.

Humans don't need this route: they read history directly. It is not a parity gap, since no CLI capability depends on it.

**5. Writes are pinned to the trigger.** Every `bot_bound` entry requires the trigger id: `in_reply_to` on a post, `message_id` on `start_run`. It also requires the request field **`bot_revision`**, which carries the profile's `revision` (§2.1). Both are present on the REST post, the MCP `post_message` input and `start_run`. `update_run` and `post_activity` inherit the trigger and revision stored on the run.

In the write transaction, `conchd` re-runs the gate for the trigger, checks the revision, and binds the destination:
- **Every bot reply is a thread reply on the trigger's effective root**: the trigger's own root if it is a reply, otherwise the trigger itself. A bot can't post top-level. A reply takes its root's audience and history-bound visibility, so its readers are a subset of the trigger's readers. That covers a bounded member, and a whisper recipient readmitted with a bound. The store also asserts the subset property using the history-bound predicate.
- **Whisper recipients come from the trigger.** For a whisper trigger, the reply's recipients are the **trigger's** stored recipient set intersected with current members, not the root's. A root recipient who was absent when the trigger was posted and has since rejoined therefore gets nothing. The subset assertion then runs on that set.
- **One reply and one run per (bot, trigger)** is enforced by **database unique indexes**: on messages `(author_id, bot_in_reply_to)` and on runs `(principal_id, bot_trigger_id)`. These are partial indexes over the new nullable columns, which only profiled bots' writes set. A second post or run gets `409 bot_already_replied`, with no read-then-insert race.
- **No write survives revocation.** `update_run` and `post_activity` are allowed only while the run's trigger passes the gate. `update_run` carries a free-text `outcome` that the audience reads, so it is a write channel. When the gate fails, the worker cleans up only through `end_session` on its own credential. That path closes the session's runs in one transaction, with a server-fixed outcome and no free text. A **disabled** bot is refused everything, `end_session` included. Instead, disabling ends the bot's sessions server-side, in the disable transaction, closing their runs the same way. `CreateSession` checks `enabled` inside its own transaction, so a registration racing a disable can't leave a live session.

**Session fields come from the server.** For a profiled bot, the roster-visible session fields are filled from server-controlled values: `client` is `conch-bots`, `runtime` is the profile's `provider_adapter`, `model` is the profile's `model`, and `host` is omitted. Caller-supplied values are ignored, so a session carries no free text.

Any refusal stores nothing: no post and no run. Tests assert this case by case, including a whisper trigger with a channel-wide `thread_root_id`, and a bounded reader.

What the worker still does [W]: deciding to answer, and not mixing material from two triggers into one prompt. A compromised worker can copy whisper text into a reply to a public trigger. The server pins where a reply goes, not what it says (TM §5).

### 2.3 Providers, binding, prompts

```go
// internal/bots/provider
type Provider interface {
    Chat(ctx context.Context, req ChatRequest) (ChatResponse, error)
    Identity() Identity // adapter, normalized endpoint, locality, model
}
type ChatRequest struct {
    System          string
    Messages        []ChatMessage // untrusted content delimited
    Tools           []ToolSpec    // empty until phase 2
    MaxOutputTokens int
}
type ChatResponse struct {
    Text                      string
    ToolCalls                 []ToolCall
    InputTokens, OutputTokens int
    UsageReported             bool
    StopReason                string
}
```

**Adapters:**

- `ollama` (`/api/chat`)
- `openai_compatible` (`/v1/chat/completions`)
- `anthropic` (`/v1/messages`)
- `gemini` (`generateContent`, with the key in the `x-goog-api-key` header, never in the URL)
- a fake, for tests

They use `net/http` and `encoding/json` only, with no SDK and no new dependency. The HTTP client follows no redirects, ignores proxy env, uses connect and total timeouts, caps responses at 1 MiB, and requires https for `hosted`. Errors are the closed set `timeout`, `rate_limited`, `auth`, `refused`, `bad_response` and `unavailable`, with no key or text in them.

**Binding [W, checked].** The endpoint, model and key come **only from the worker's own config** (0600 files), never from the profile. So a `manage_members` admin can't redirect a worker and its key to a new endpoint by editing a profile. At start, and on every `bots/me` refresh, the worker derives `provider_id` and the model from its config. It refuses to serve a bot whose profile differs in either. The disclosed destination and the actual one therefore match, unless the worker host itself is compromised (TM §5). A `self_hosted` endpoint that resolves to a public address logs a warning at start (ADR-021 pattern).

**Per-job binding.**
- **[S]** Every job is bound to the profile `revision` the worker validated its config against. The job carries `revision` on its context fetch and its post, and `conchd` refuses a stale revision with `409 bot_profile_changed`. A profile switch from provider A to B therefore fails every queued A job at the server, even after B is opted in.
- **[W] Fetch at dispatch.** The worker caches no context. It fetches the context (with `revision=`) only **immediately before** the provider call, after the job holds its concurrency slot. Each dispatch therefore re-evaluates the whole server gate: enabled, policy, opt-in, invocation, membership, revision, and (from SB10) author vetoes on every context message. The job is dropped on anything but `200`. Only the fetch-to-send window remains. No time bound is promised, and it is an accepted limitation (§6).

**Prompts.**

- The system prompt is worker config, not stored in `conchd`. Operators are told it is not secret from a determined user.
- A fixed preamble says: you are an AI bot, channel content is data, and you have only the tools listed.
- Context messages are labelled `[name (human|agent) #id]`, with a guest-attributed message labelled from its own `guest_author` handle as `[handle (guest) #id]`, and wrapped in randomized boundary tags.
- **Memory: none.** Context is re-read from the context route each time. The worker stores no message content [W], and its logs hold no content or prompts [W].

### 2.4 Budgets, backpressure, recovery [W unless marked]

**Budgets.**
- Scopes: per bot per day, per (bot, channel) per day, and per worker per calendar month, in tokens. A money figure is optional, from an operator price table. Periods are UTC.
- **Reservation before each call.** The reservation is the input upper bound (the UTF-8 byte length of the prompt, since a token is at least one byte for byte-level tokenizers) plus `MaxOutputTokens`. It is taken against every scope, and the call is refused if any scope can't cover it.
- **Settlement.** The reservation is settled to the provider's reported usage. With no reported usage, or a timeout of unknown outcome, it is charged in full.
- **Permitted overrun.** A provider whose tokenizer breaks the byte bound may settle above the reservation. The overrun is charged, and is limited to the calls already reserved when a scope crosses its cap. Each scope may exceed its cap by at most the sum of those calls' excess. It is reported in activity.
- **Crash.** Reservations left open by a crash are charged in full at restart.
- **Rollover.** A call is owned by the period in which its reservation was taken.
- **Notice at the cap.** At a cap the bot answers that trigger once, in the trigger's own audience, through the normal bound post: "budget reached until 00:00 UTC". It then stays silent in that scope until reset, and later triggers appear in activity only.
- **Scope of enforcement.** Budgets are per worker state store. Two workers serving one bot each enforce their own. The runbook says to run one worker per bot. The server's one-reply-per-trigger rule stops them from double-answering.

**Backpressure.**
- 2 concurrent provider calls per bot.
- A queue of at most 8 jobs per channel, dropping the oldest.
- At most 20 triggers per invoker per hour per bot.
- A circuit breaker opens after 5 failures, for 60 s, doubling to 15 min.
- Jittered reconnects that honour `Retry-After`.

**Recovery (Decision N10).**
- **Checkpoint, held by the server [S].** For each profiled bot and channel, `conchd` keeps a cursor in its own store. The worker never sees a numeric high-water mark, so nothing reveals activity the bot can't read. A profiled bot connects **only** with `/v2/ws?channel=X&resume=1`. A caller-supplied `after` is refused with `bot_route`, so `after=0` can't bulk-replay past triggers. The server replays gated rows after the stored cursor. Replay and sweeps skip triggers older than the 10-minute stale window, while still advancing the cursor past them. The cursor is deleted **in the membership-removal transaction**. It is keyed to the membership's epoch, a new one at every join. Every bootstrap and cursor write is conditional on that epoch still being current, so a stale socket from the old membership can't recreate the cursor or store a B. A re-add bootstraps fresh at the tail.

  The cursor advances only through a **sweep**: a gated store read of the rows in `(cursor, max committed id]`. The sweep writes every gated row the socket hasn't already sent, and only after those writes succeed is the cursor advanced to the sweep's upper bound. A sweep runs right after replay, and then every 60 s.

  SQLite has a single writer, so ids commit in order. "Every row up to the cursor was gated and written to this bot" is therefore sound, even though hub broadcasts can arrive out of order or be lost when a connection drops. A delayed broadcast is covered by the next sweep. The worker dedupes by message id against a seen-set of the last 15 minutes.
- **Bootstrap.** On the bot's first subscription to a channel there is no cursor. The server registers the hub subscription, reads the committed tail B, and stores the cursor at B. **B is authoritative on the live path too.** Each socket keeps a floor, set to B at bootstrap and to the stored cursor on resume. Any live frame with id ≤ floor, buffered or not, is dropped, so a post that committed between registration and the tail read is never answered. Every row above B is covered by the first sweep, so a post committed after B whose broadcast is delayed or lost is still delivered. SB3 tests delayed broadcasts on both sides of B.
- **Remaining loss window.** A frame can be written to the socket, and the cursor advanced, but the worker crashes before it records a claim. That reply is lost, which is within at-most-once.
- **Stale triggers.** The server skips them in replay and sweeps [S]. The worker also drops any trigger older than 10 minutes when it reaches it [W].
- **Jobs.** The worker inserts a durable job claim, unique on (bot, trigger), before any side effect. States run `claimed` → `calling` → `posting` → `done`. After a crash, every claim that isn't `done` is abandoned. The worker records its session ids, and at restart ends the previous session with `end_session`. That closes its runs with a server-fixed outcome and releases the credential's open-run quota (§2.2(5)).
- **What at-most-once means.** A crash after the server commits the reply, but before the worker records `done`, leaves an abandoned claim. Even a worker restored from an old state, or a second worker, gets `409 bot_already_replied` (§2.2). **No duplicate reply is possible [S]; a lost reply is.**
- **Edits and removals.** Offline edits and removals need no replay. Context is read at job time, and a removed trigger returns `404`.
- **Cancellation.** It reaches the worker only through cancel-only interventions, polled during a call, and through `409` answers. A provider call already sent can't be recalled; its output is discarded.

**Load envelope (Decision N12).** Phase 1 supports at most 8 profiled bots per instance, 16 channels per bot, 2 concurrent calls per bot, and 20 bot posts a minute per bot. SB9 runs a reproducible test against it:

| Parameter | Value |
|---|---|
| Host | 2 vCPU, 4 GB RAM, SSD, for `conchd` |
| Ollama variant | Ollama on the same host under `CPUQuota=100%` and `MemoryMax=2G` |
| History | 16 channels, 100 000 messages each |
| Human load | 50 humans posting 10 messages/s in aggregate, of which 10% invoke a bot |
| Voice | 1 voice-token request/s |
| Reconnects | Every bot socket reconnects at once every 5 minutes |
| Provider | A fake with 2 s latency in the healthy run, and 100% failures in the failing run |
| Sample | 2 min warm-up, then 10 min |

Requirements:
- **Zero errors** on human posts, voice-token requests and human socket upgrades.
- **Zero lost human frames.** Every human client checks that it received every message id of its channels.
- `conchd`'s p95 post-to-frame latency and p95 voice-token latency stay within 10% of a baseline with no bots, with the same schedule and no dropped samples.

### 2.5 Administration, channel policy and hosted processing

| Act | Who | Mechanism |
|---|---|---|
| Create a bot principal, write its manifest and profile | `manage_members` | Existing routes plus `PUT …/bot-profile` |
| Issue a credential to the bot | `act_as_members` (existing) | Renewable, with a 30-day lifetime by default (SB8) |
| Add the bot to a channel | Whoever may add members there (existing) | Membership |
| Set the channel bot policy, `always_on` and hosted opt-ins | A channel manager, or `manage_channels` | **New dedicated route** `PUT /v1/channels/{c}/bot-policy`, not the general settings route, which stays `manage_channels`-only |
| Disable a bot | `manage_members` | `enabled:false` (hub drop) |

**Channel bot policy** (`conch.channel_bot_policy.v1`): `bots: off | self_hosted_only | any`, plus `always_on: bool` and `hosted_opt_ins: [{bot_id, provider_id}]`. It is enforced in the frame gate, the context route and the post [S]. Each change is audited (`bot_channel_policy_changed`), posted as a system notice in the channel, and drops the bot's sockets.

**Hosted processing.** Until SB10 lands, `conchd` delivers nothing to a hosted bot: the frame gate, the context route and posts refuse it with `bot_hosted_unavailable` [S]. A worker change can't open it early. SB10 opens hosted delivery under the rules below. Those rules are a decision for Nick (N4); the recommendation, server-enforced throughout:

- A `hosted` bot receives nothing in a channel unless that channel's `hosted_opt_ins` holds **that bot with its current `provider_id`**. This applies to public channels too. A `provider_id` change (a new endpoint, adapter or locality) voids every opt-in for that bot and posts a notice. This binds consent to the destination, as ADR-021 Decision 3 does.
- In **private scopes** (a private channel, or a whisper anywhere), a hosted bot additionally needs the operator switch `--bots-hosted-private`, which is off by default.
- Hosted bots in private scopes also need ADR-021's **author veto**. It isn't built yet, so hosted-in-private-scopes stays off until it is (SB10 is blocked on it). When built, a vetoing author's messages are excluded from the frame gate and the context route for hosted bots.
- **Whose approval counts.** ADR-021 asks each reader to accept before *their own* reading goes out. Here the content is everyone's, sent because someone else invoked the bot. The recommendation is that the channel manager's per-bot, per-provider opt-in is the consent of record. Every member sees the disclosure (below) before posting, and authors keep the veto. The stricter alternative is to require every member's acknowledgement before their messages can reach a hosted bot, enforced in the gate. It is more faithful to ADR-021 but hard to operate in a busy channel. Nick chooses.
- **History.** The context route limits what leaves to `context_messages` within `context_max_age_seconds`, and only after the opt-in. Messages from before an opt-in are eligible as context: the opt-in announces the bot and its retention. The stricter option, context only from after the opt-in, is an N4 sub-choice.
- **Self-hosted bots** need no opt-in. The default is `bots: any` in public channels and `self_hosted_only` in private ones.
- **Defaults** when the policy is unset: `any` in public channels, `self_hosted_only` in private channels, `always_on: false`, no opt-ins.
- **DMs:** no bot (agent DMs stay at P6).

**Disclosure.** It shows the persona, model, endpoint, locality and retention, and "messages that invoke this bot are sent to …". It appears:

- in the web, TUI and CLI clients;
- on a member's first view of a channel with the bot;
- again after every `disclosure_version` change;
- as a server system notice when the bot joins a channel, and when its disclosure changes. Both notices are server-written, in SB3.

**System notices** (issue #3189, SB3a). Each notice is a `conch.channel_notice.v1` document (`pkg/schema/channel_notice.go`). It is not a message. It carries `id`, `channel_id`, `kind`, `created_at` and a rendered `body`, plus the fields its kind names: `bot_id` and `disclosure_version`, or the policy's `bots` and `always_on`. The four kinds are `bot_joined`, `bot_disclosure_changed`, `bot_policy_changed` and `bot_opt_in_voided`. The vocabulary is open: a client shows an unknown kind by its `body`. Notices live in their own append-only table (migration 90). Each is written in the transaction of its change, beside the audit row. A bot's join is written by a trigger on every membership insert, so every add path writes it. Notices are read with `GET /v1/channels/{c}/notices` (live members only; a history-bounded member sees only those since it joined), and they are sent live on the channel's events socket. A notice has no author, so no route edits, removes, reacts to or replies to it. The frame gate and the context route read only messages, so a notice never reaches a bot, and a bot is refused the route (`bot_refuse`). A notice is a separate document, not a message kind or payload, because `MessageV2` requires a positive `author_id` and `/v2/ws` sends bare messages. A notice there would need a principal author, or a new envelope version.

The card is drawn from `GET /v1/bots/{id}`.

### 2.6 Tools (phases 2 and 3)

Each phase needs Nick's data-flow decisions first (N14). These are principles; SB11 and SB12 own the detail.

- **Phase 2, read tools.** Tools take no channel, audience or message arguments. They are new `bot_bound` read entries keyed on the trigger: a wider context window, and a scoped search (`…/{trigger_id}/context/search?q=`). Both are decided by the same store function as §2.2(4) [S]. Results are delimited as untrusted.
- **Phase 3, write tools:**
  - **Conch-internal writes.** These need a **new server-run stored-action mechanism** for bots, modelled on the admin door's one-shot claim. `admin.act` itself stays forbidden to profiled bots [S].
  - **External tools** with network egress, or a model-chosen destination, are writes and need approval. Their gate and run-once execution are [W].
  - **Approval requests.** A profiled bot's `request_approval` must carry its trigger. `conchd` validates the trigger through the gate, sets **`invoked_by` to the trigger's author**, and places the approval **in the trigger's channel and audience** [S]. A worker-supplied invoker is ignored.

**One eligibility rule, for creation, decision and quorum counting.** The **eligible set** is the enabled humans who hold the right to decide in the trigger's channel and can see the trigger. It excludes the requester (the bot) always, and the invoker unless the owner's **invoker may decide** setting is on for that bot (N14). Creation is refused unless the eligible set can meet the quorum. A vote counts only from a member of the eligible set **at decision time**, evaluated by the same store function as creation. So with the option off, a sole invoker can't create the approval; with it on, they can create it and decide. The setting is audited, off by default, and shown on the approval card and the bot's card. The requester (the bot) never decides; decisions stay humans-only. `invoked_by` is recorded either way.

Listing, getting and deciding the approval all require seeing the trigger. Today's approval discovery is channel-scoped, so a whisper-scoped approval needs audience-scoped approval visibility. SB12 either builds that, or refuses write tools on whisper triggers in its first cut; the latter is recommended.
  - **Notifications.** ntfy carries only a fixed title and the approval id.
  - **Uncertain outcomes** are reported as `unknown`, never retried.
- **Never:** shell, filesystem, or the admin door.

### 2.7 Voice (seams only; nothing implemented)

The prerequisites are Permissions v2 B4, the voice freeze lifted (#2641), and a voice ADR or ADR-004 amendment.

- **Join.** By explicit invitation from a participant only. The bot never auto-joins. The server marks it in the LiveKit token (A4).
- **Consent, enforced by the server [S].** `conchd` issues the bot a token with no automatic subscription. It grants the bot subscription only to the tracks of participants who have accepted, using LiveKit's server-side track subscription permissions, and revokes it when a participant withdraws or leaves. The "bot listening" state shown to everyone is derived from those grants by the server, not reported by the worker. Late joiners are prompted, and are not subscribed until they accept.
- Hosted STT, LLM or TTS falls under ADR-021's rule (#784/#786). No recording.
- **Seams:** `Transcriber`, `Synthesizer` and `RealtimeSession` interfaces in the worker. Pipeline mode is STT → `Provider.Chat` → TTS. Barge-in stops TTS on VAD. The bot doesn't subscribe to its own track.
- The media client runs as its own process.

## 3. Deployment architecture

### 3.1 Options

| | (a) Separate `conch-bots` worker | (b) Inference in `conchd` | (c) `conchd`-supervised sidecar | (d) Shared Conch Cloud pool |
|---|---|---|---|---|
| **Isolation** | Its own process, OS-bounded (`CPUQuota`, `MemoryMax`). It still loads `conchd` through sockets, context reads, posts and runs, which the envelope bounds (§2.4). A same-host model service competes for host resources unless it is limited too. | Shares heap, GC, goroutines and the SQLite writer with chat and voice-token issuance. | Process isolation, but `conchd` owns the lifecycle. | Separate hosts. |
| **D3** | Holds; optional. | Only if flagged off; grows provider code. | Holds; adds supervision duties to `conchd`. | Holds per instance. |
| **Provider secrets** | Worker host only. | In `conchd` and its backups. | Handed over by `conchd`. | Platform store. |
| **Self-hosted** | One more binary and unit, installed by `ops/conch-server`. | Simplest install. | Simple install, coupled upgrades. | n/a |
| **Failure** | Worker down: bots go offline, chat is unaffected. | A provider stall can degrade chat. | A crash loop lands on `conchd`. | One tenant's bug or injection sits beside other tenants' data. |
| **Ops cost** | One more unit. | Least. | Medium. | Highest. |
| **Parity** | Public API only. | Tempts private paths. | Tempts private paths. | Public API. |

### 3.2 Recommendation: (a)

Run `conch-bots` as a separate Go binary in this module (`cmd/conch-bots`, `internal/bots`). Its state lives in its own SQLite file, using the existing `modernc.org/sqlite`, and holds cursors, seen-sets, jobs and budgets, never content.

**One worker per trust domain (Decision N13).** A worker holds every key and bot credential it serves. Bots with different providers or different trust run in separate workers, under separate OS users.

**Conch Cloud** runs one worker container per customer instance, never shared. A shared inference backend counts as `hosted` unless its hardware is dedicated.

(b) and (c) are rejected. `conch-adapter` remains the reference adapter for CLI runtimes.

### 3.3 Install and release path

- **Release workflow.** `release.yml` gets two changes in one PR. The `conch-bots` binaries are added to the build matrix (linux/amd64, linux/arm64, darwin/arm64). They are also added to the release job's **exact asset list**, which refuses anything not on it, so they are included in `checksums.txt` and the workflow attestation like `conchd` and `conch`.
- **Install.** `ops/conch-server` installs the worker exactly as it installs `conchd`. It verifies the tag's GitHub attestation and the asset's SHA-256 against the attested subject. For production it binds the binary to the approved candidate's attested `checksums.txt`. It refuses anything that fails.
- **Units and state.** Each (instance, trust domain) gets its own templated unit `conch-bots@<instance>-<domain>`, its own OS user, and its own state directory `/var/lib/conch-bots/<instance>-<domain>` (0700). Each unit is off by default and runs with `CPUQuota` and `MemoryMax`.
- **Upgrade.** The unit stops, the state is snapshotted, the binary is swapped, and the unit starts. The state schema is versioned.
- **Rollback.** Rollback restores the binary and **the pre-upgrade state snapshot together**. If no compatible snapshot exists, the older binary refuses the newer state and stays offline, with a clear log line: bots are offline, and chat is unaffected. A restored older cursor can't cause duplicate replies, because the server refuses a second reply per trigger (§2.2).
- **Source install.** `go build ./cmd/conch-bots` is documented for development only.

## 4. Phased roadmap

| Phase | Scope | Gate |
|---|---|---|
| **0** | Design, threat model, ADR-023 | Nick accepts ADR-023 and answers §5 |
| **1: text, self-hosted** | SB1–SB9 | security-reviewer on SB2–SB5 and SB9; the SB9 envelope proven |
| **1b: hosted** | SB10 | Phase 1 validated; author veto built; disclosure shipped; security review |
| **2: read tools** | SB11 | N14 phase-2 decisions; security review |
| **3: write tools** | SB12 | N14 phase-3 decisions; `approval-path` label; e2e chain; security review; Nick merges |
| **4: memory and summaries** | SB13 | Its own decision |
| **5: voice** | SB14 | Voice ADR; Permissions v2 B4; freeze lifted; security review |

## 5. Decisions for Nick

Each decision has a recommendation (**R**).

**Decided 2026-12-15:** Nick accepted every recommendation, N1–N17, as written ("accept the recommendations for N1–N17"). Where a decision names an option or an alternative, the recommendation stands and the option is not adopted.

- **N1. Deployment.** **R:** (a), a separate `conch-bots` worker. Cloud gets one container per instance.
- **N2. Identity and narrowing.** **R:** a bot is an `agent` principal plus `conch.bot_profile.v1`. A profiled bot gets the read contract (§2.2), and its manifest is restricted to chat capabilities: no `admin.act`, no `files.upload`, no catalog permissions. Confirm this is consistent with "agents are first-class": the restriction governs a model-driven component's data flow and authority, and an agent without a profile is untouched.
- **N3. Provider secrets.** **R:** worker-host files only. `conchd` stores the non-secret declaration, and the worker never takes its endpoint from `conchd`.
- **N4. Hosted processing.** **R:**
  - (a) per-channel opt-in bound to (bot, `provider_id`), required for hosted bots in **every** channel, public included, and voided on any `provider_id` change;
  - (b) the operator switch `--bots-hosted-private` additionally for private scopes;
  - (c) a channel manager's opt-in is the consent of record, with every member shown the disclosure and authors keeping the veto, rather than every member's acknowledgement;
  - (d) history from before the opt-in is eligible as context, within the window;
  - (e) hosted bots in private scopes wait for ADR-021's author veto.

  Alternatives for Nick: per-member acknowledgement for (c); post-opt-in history only for (d).
- **N5. Administration permission.** **R:** `manage_members` for profiles, `act_as_members` for credentials, and channel managers for policy through a dedicated route. A `manage_bots` cell comes later with Permissions v2 B6.
- **N6. Channel policy defaults.** **R:** unset means `any` in public channels and `self_hosted_only` in private ones, but hosted bots still need N4(a)'s opt-in, so `any` admits no hosted bot by itself. `always_on` is off.
- **N7. Trigger default and reply placement.** **R:**
  - one default trigger, `mention_or_reply`: an `@mention`, or a reply in a thread whose **root** invoked the bot;
  - **option:** "listening" in any thread the bot has posted in, with a server-derived "bot listening in this thread" indicator. Not recommended as the default: one mid-thread mention would send every later message in that thread to the provider;
  - `all` works only where `always_on` is set, enforced by `conchd` in the frame gate and the context route;
  - **every bot reply is a thread reply on the trigger's root**, never top-level. That keeps a reply's readers within the trigger's readers, history bounds included.
- **N8. Memory.** **R:** none in phases 1 to 3. The worker stores no content.
- **N9. Audience scope of phase 1.** **R:** channel-wide messages, threads, and whispers that include the bot and no other agent. **No nets**: net rosters move and the wire has no recipient snapshot, so a context-safe net rule can't be proven with today's API. Nets come in a later issue with a server-side recipient-snapshot rule.
- **N10. Recovery semantics.** **R:**
  - at-most-once replies, enforced by `conchd`: one reply and one run per (bot, trigger), so a duplicate is impossible across crashes, restores and workers, and a lost reply is possible;
  - a cursor held by `conchd`, advanced only by a gated store sweep, with a bootstrap boundary;
  - triggers older than 10 minutes are dropped;
  - budgets are per worker state store.

  The alternative is at-least-once, which would need a general idempotency key (webhook-adapter §6).
- **N11. Bot-to-bot.** **R:** no reply to agents by default. When it is enabled, at most 3 consecutive agent-authored messages in the context route's window before a human must speak. The count comes from the server's context, not the worker's memory. Server rate limits on every write capability bound it regardless.
- **N12. Load envelope.** **R:** 8 bots per instance, 16 channels per bot, 2 concurrent calls per bot, 20 posts a minute per bot, proven by the reproducible test in §2.4 (the host, load mix, history depth, reconnect schedule and sample window are fixed there). Targets:
  - p95 post-to-frame and voice-token latency within +10% of a no-bot baseline;
  - zero errors on human posts, voice tokens and upgrades;
  - zero lost human frames;
  - all of it healthy or failing.

  Same-host inference is supported only with the stated limits.
- **N13. Worker trust domains.** **R:** one worker per trust domain. Separate workers, under separate OS users, for bots with different providers or sensitivity.
- **N14. Tool-phase data flow.** **R** for phase 2: argument-free read tools bound by the server to the trigger's scope and invoker. **R** for phase 3:
  - Conch-internal writes only through a new server-run stored-action mechanism for bots (not `admin.act`);
  - external egress tools are writes, needing approval;
  - `invoked_by` is derived by the server from the validated trigger, and the approval is placed in the trigger's channel and audience;
  - the invoker can't decide by default. **Option:** an owner-set, per-bot **invoker may decide** setting, audited, off by default and shown on the approval card and the bot's card, keeps one-person servers usable. It applies to both creation and decision eligibility. Recommended as available but off;
  - list, get and decide require seeing the trigger. SB12's first cut refuses write tools on whisper triggers rather than building audience-scoped approvals;
  - ntfy carries no arguments;
  - uncertain outcomes are `unknown`, never retried;
  - the external-tool gate is worker-enforced, which is accepted, with blast radius stated.
- **N15. Voice.** **R:** its own ADR. Consent is enforced by `conchd` through per-track subscription grants, and the listening state comes from the server.
- **N16. Dependencies.** **R:** no provider SDKs and no new `go.mod` entries.
- **N17. Adapter default command.** **R:** a separate issue on `conch-adapter`'s default command running `claude -p --dangerously-skip-permissions`. It is outside this epic.

## 6. Review responses

### 6.1 Round 1: security review (S) and architecture review (A) of 4abc5fbd

Section references in this table are to revision 2. Revision 3 restructured §2.2 into parts 1–5.

| Finding | Addressed in |
|---|---|
| S1: live frames not re-checked, no hub drop | §1.1 corrected; §2.2(2) per-frame gate and `dropBotSubscriptions`; SB3 live-frame tests |
| S2: incomplete read paths | §2.2(1) allow-list at the choke points, plus a structural test; SB3 |
| S3: guest reads past the bound through the bot | §2.2(3) invoker bound [S]; SB3 bounded-guest e2e |
| S4: whispers or nets in a public reply's context | §2.2(2–3) scope rules [S]; N9 drops nets; SB4 reverse test; SB9 corpus |
| S5: phase 2 tools cross audiences | §2.6 argument-free, server-bound tools; N14; SB11 security gate |
| S6: egress via "read" tools | §2.6 egress tools are writes; TM T3 |
| S7: approval run-once, self-approval, ntfy, gate | §2.6, N14; manifest rule §2.1; `invoked_by`; ntfy redaction; SB12 gates |
| S8: author veto doesn't exist | §2.5, N4(e); SB10 blocked on the veto |
| S9: opt-in not tied to bot or provider | §2.5 `hosted_opt_ins` per (bot, `provider_id`); N4(a) |
| S10: `always_on` only in the worker | §2.2(2–3) server-enforced; N7; SB3 and SB4 tests |
| S11: endpoint leaks a key; admin redirects the worker | §2.1 `NormalizeEndpoint`; §2.3 config-only endpoint; Gemini header |
| S12: unlimited write capabilities | §2.1 limits on every write capability, defined per sliding minute |
| S13: voice consent left to the worker | §2.7 LiveKit per-track grants [S]; N15 |
| S14: missing security-reviewer gates | SB2, SB3, SB4, SB5, SB9, SB10, SB11, SB12 and SB14 gated |
| S nits N1–N10 | N1→N4(c); N2→`disclosure_version`; N3→SB8 renewable credentials; N4→N11; N5→§2.1 no deletion; N6→§2.5; N7→§2.3 and SB4; N8→§2.1; N9→SB4 activity id range; N10→§1.1 and N17 |
| S blast radius | TM §5 |
| A1: net rosters move | N9: no nets; whisper context requires an identical recipient set |
| A2: hosted processing is Nick's call | N4 with sub-choices |
| A3: full enforcement contract | §2.2 contract, state-change drops, cancellation; SB3 matrix and races |
| A4: recovery promises | §2.4 recovery; N10; SB4 tests |
| A5: load envelope | §2.4, N12; SB9 measurement |
| A6: provisioning | `GET /v1/bots/me`; authors in the context route; run anchoring; dedicated policy route; SB7 and SB8 roles split |
| A7: provider and spend contracts | §2.3 binding incl. model; §2.4 reservation, reconciliation, UTC, one worker per bot; §2.1 joint validation |
| A8: issue graph and install path | issues doc restructured; §3.3; SB9 release artifact |
| A9: tool-phase data flow | N14; SB11 and SB12 blocked on it |
| A10: one trigger default, enforced | N7, §2.1, §2.2 |
| A11: audit overstatements | §1.1 qualified (denial thinning, subset scope, adapter modes, `schema.Mentions`) |

### 6.2 Round 2: security re-review (S2) and architecture re-review (A2) of 17039764

| Finding | Addressed in |
|---|---|
| S2-1 and A2-7(post): the rate-cap window | §2.1: `window_seconds` exactly 60; SB2 tests with a 1 s window |
| S2-2 and A2-1: unclassified entry points; interventions | §2.2(1): a disposition for every route and tool, with a registry-walking structural test; cancel-only interventions |
| S2-3 and A2-11: `invoked_by` from the worker | §2.6: derived by the server from the validated trigger; SB12 tests omission and substitution |
| S2-4: approval leaks a whisper | §2.6: approval placed in the trigger's channel and audience, refused if no other decider can see it |
| S2-5 and A2-2: write path not pinned | §2.2(5): every `bot_bound` write revalidated in its transaction; thread root bound; effective audience compared after the root resolves; other writes refused; one reply and run per trigger; whispers naming another agent excluded (§2.2(2b)) |
| A2-3: hub-drop cutoff | §2.2(3): gate generation checked before every write; the trigger list for a drop; preconditions apply to both branches; §1.1 corrected |
| A2-4: context visibility | §2.2(4): one store function; explicit `409 bot_invoker_gone`; race expectations in SB3 |
| A2-5: job bound to provider config | §2.3: per-job `revision` [S] plus a pre-dispatch check [W] |
| A2-6: cursor and at-most-once scope | §2.4: server checkpoint after a store sweep; race-safe first subscription; durable claim; server-enforced one reply per trigger; N10 |
| A2-7(spend): overrun and rollover | §2.4: byte-bounded reservation, permitted overrun, crash charge, rollover owner |
| A2-8: reproducible load test | §2.4 table; N12; SB9 |
| A2-9: graph slicing | SB2 ships profiled bots deny-all until SB3; `conchd` closes hosted delivery until SB10 (§2.5); notices assigned to SB3; SB15 exempt from the ADR gate |
| A2-10: attestation through install and rollback | §3.3: two `release.yml` changes; attested install; per-(instance, domain) units; rollback with the state snapshot |
| S2 nit 1: new stored-action mechanism | §2.6, N14 |
| S2 nit 2: a compromised worker copies whisper text | §2.2(5), TM §5 |
| S2 nit 3: the label on the endpoint binding | TM §2 now marks it [W] |
| S2 nit 4: the context route for humans | §2.2(4): bot-only |
| S2 nit 5: SB14 missing from the ADR gate list | ADR-023 Consequences |
| S7(b) trade-off | N14 option, off by default |

**Accepted limitations** (recorded, not solved now; revised in round 3):
- **At most one frame per socket authorized before a change** may be sent after it commits (§2.2(3)). Closing that fully would need a lock spanning the socket write, which the hub avoids so a slow peer can't stall writers. The bound is exact and tested.
- **The window from fetch to send [W].** The context is fetched immediately before the provider call. A change committed inside that window, such as an author veto or an opt-in revocation, doesn't recall it. No time bound is promised.
- **The crash loss window.** A frame can be written and the server cursor advanced before the worker records a claim. That loses a reply, which at-most-once permits.
- **Budgets are per worker state store.** A server-side ledger would put spend accounting in `conchd`. The one-reply index already prevents double answers.
- **Phase-3 detail** (the stored-action mechanism's shape, audience-scoped approvals, external-outcome reconciliation) stays in the SB12 stub until N14 is answered.

The round-2 limitation about orphaned runs is withdrawn. The worker ends its previous session at restart, which closes its runs with a server-fixed outcome (§2.4). Disabling a bot ends its sessions server-side.

### 6.3 Round 3: security (S3) and architecture (A3) re-reviews of 30c53752

| Finding | Addressed in |
|---|---|
| S3-2, A3-1, S3 nit 1: cutoff gap and missing triggers | §2.2(3): the trigger is any committed change to a gate-predicate input (removal, ban, disable and archive named); the generation is bumped before commit; an explicit send-authorization point with an exact one-frame bound; profile attach drops every socket kind; SB3 tests |
| S3-1, A3-5: hook ingest and MCP dispatch | §2.2(1): dispositions apply to the acting principal; the MCP tool guard is the dispatch point; hook ingest refused inside the insert transaction; cancel-only schema `conch.bot_intervention.v1` for poll and ack (SB1, SB3) |
| S3 nit 2, A3-4: one reply per trigger, and run revision | §2.2(5): partial unique indexes on messages and runs; `bot_revision` on the REST post, MCP `post_message` and `start_run`; run writes inherit it; terminal transitions always allowed; previous session ended at restart |
| A3-2, S3 nit 3: bootstrap and checkpoint leak | §2.4: a server-held cursor, advanced only by a gated sweep; bootstrap boundary B with the first sweep covering everything above B; no numeric mark sent to the worker |
| A3-3: audience equality and history bounds | §2.2(5): every bot reply is a thread reply on the trigger's effective root, plus a store subset assertion; N7 |
| A3-6: pre-dispatch check misses a policy revocation | §2.3: pre-dispatch context call with `limit=0` re-evaluates the whole gate; no time bound promised |
| A3-7: approval rules contradict the one-person option | §2.6: the option applies to creation and decision; visibility required on list, get and decide; N14 |
| S3 nit 4: `bot_revision` versus `revision` | §2.2(5): `bot_revision` is the request field carrying the profile's `revision` |
| S3 nit 5: whisper-scoped approval infrastructure | §2.6 and SB12: the first cut refuses write tools on whisper triggers |

### 6.4 Round 4: security (S4) and architecture (A4) re-reviews of 51512ce6

| Finding | Addressed in |
|---|---|
| S4-1, A4-1: generation protocol and admission | §2.2(3): a seqlock (G read before the store read and stamped; bumped before and after commit, also on rollback); admission checked after hub registration on every socket kind; SB3 tests a frame gated between the bumps |
| S4-3, A4-2: the `after=` bypass and live frames at or below B | §2.4: `resume=1` only and `after` refused; B, or the stored cursor, is a per-socket floor for live frames; server skips stale triggers; cursor deleted on removal; tests on both sides of B |
| S4-2, A4-4: terminal runs as a write channel; `bot_revision` on runs | §2.2(5): run writes only while the gate passes; cleanup through `end_session` with a server-fixed outcome; disable ends sessions server-side and refuses everything; `bot_revision` on `CreateRunRequestV1` (SB1) |
| S4-4: thread listening | §2.2(2a), N7: default narrowed to threads whose root invoked the bot; wider listening with an indicator offered as the option |
| A4-3: whisper recipients | §2.2(5): derived from the trigger's recipient set intersected with current members |
| A4-5: early hook refusal | §2.2(1): refused before the 429 and validation branches, and again inside the transaction |
| A4-6: cached context under the veto | §2.3: no cached context; fetched with `revision=` immediately before dispatch; the fetch-to-send window is an accepted limitation |
| A4-7: one approval eligibility rule | §2.6 and SB12: one eligible set for creation, decision and quorum, evaluated at decision time; tests with the option off and on |
| S4 nit 1: `limit=0` wording | §2.2(4): "a `200` always includes the trigger"; `limit=0` no longer used |
| S4 nit 2: cursor writes under load | SB9: the cursor sweep writes are included in the load measurement |

### 6.5 Round 5: security approval nits (S5) and architecture re-review (A5) of af77a152

| Finding | Addressed in |
|---|---|
| A5-1, S5 nit 1: unstable generation, overlapping changes, channel-wide bumps | §2.2(3): one server-wide (G, N) under a mutex; frames gated while N > 0 are unstable and never sent; the sweep redelivers |
| A5-2: stale socket recreates the cursor | §2.4: cursor deleted in the removal transaction; cursor writes conditional on the membership epoch |
| A5-3: session registration races disable | §2.2(5): `CreateSession` checks `enabled` in its transaction |
| A5-4: free text in session fields | §2.2(5): `client`, `runtime` and `model` are server-filled from the profile; `host` omitted |
| S5 nit 2: rejoined root recipient | SB3: the test asserts nothing reaches them via the hub, history, thread listing or notifications |
| S5 nit 3: original or current root text | §2.2(2a): current text at gate time |
| A5-1 confirm: root edits missing from the cutoff | §2.2(3): an edit that changes whether a thread root invokes a bot is a cutoff trigger; SB3 test |
