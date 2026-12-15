# Child issue drafts: server chatbots (epic #2915)

These are drafts to the task template (Context / Files / Acceptance criteria / Required tests / Blocked by). This is **revision 6**, after five rounds of security and architecture review.

**Every issue except SB15 is blocked on the acceptance of [ADR-023](../adr/ADR-023-server-chatbots.md)** and on Nick's answers in [server-chatbots.md §5](server-chatbots.md#5-decisions-for-nick). Nick accepted every recommendation on 2026-12-15, so the drafts already match his answers.

Design sections are cited as "design §n" and threat-model sections as "TM Tn". [S] marks a rule `conchd` enforces; [W] marks one only the worker enforces.

**Graph.**

```
SB1 ─► SB2 ─► SB3 ─┬─► SB4 ─┬─► SB5
                   │        ├─► SB6
                   │        └─► SB8
                   └─► SB7
SB4..SB8 ─► SB9 ─► SB10 (also blocked by the ADR-021 author veto, SB7)
SB9 ─► SB11 ─► SB12;  SB9 ─► SB13;  SB14 voice ADR
```

Phase 1 (text, self-hosted) is SB1–SB9. Phase 1b is SB10. SB11–SB15 are stubs.

**Safe slicing.** Each slice can merge on its own without opening anything early:
- SB2 ships profiled bots **deny-all**: every route refuses them with `bot_route` until SB3 opens the dispositions.
- SB3 ships hosted delivery **closed** in `conchd` (`bot_hosted_unavailable`) until SB10 opens it.

Each boundary has a test.

---

## SB1. schema: bot profile, channel bot policy, message context, bot intervention, `in_reply_to` and `bot_revision`

**Context.** Design §2.1, §2.2 and §2.5. All changes are additive. Use the `schema-change` skill. No version bump.

**Files.**
- `pkg/schema/bot_profile.go` (new): `BotProfileV1`, `PutBotProfileRequestV1`, `BotsMeResponseV1`.
- `pkg/schema/channel_bot_policy.go` (new): `ChannelBotPolicyV1`, `PutChannelBotPolicyRequestV1` and its response.
- `pkg/schema/message_context.go` (new): `MessageContextV1`, with the trigger, the messages and an `authors` map of `{id, name, kind}`.
- `pkg/schema/message_v2.go`: optional `in_reply_to` and `bot_revision` on the post request.
- `pkg/schema/bot_intervention.go` (new): `BotInterventionV1 {id, run_id, kind}`, the cancel-only projection.
- MCP `post_message` input: optional `in_reply_to` and `bot_revision`.
- `schema.CreateRunRequestV1`, shared by REST and MCP `start_run`: optional `bot_revision`.
- Error and audit vocabularies: the reasons listed in TM T13, and the actions `bot_profile_created`, `bot_profile_replaced`, `bot_profile_disabled` and `bot_channel_policy_changed`.
- `vocabularies.go`, `ts.go`, new fixtures under `testdata/`, and the generated `web/src/schema/`.

Docs: design §2.1 if a field changes.

**Acceptance criteria.**
- [ ] `BotProfileV1.Validate()` enforces every rule in design §2.1:
  - the length caps on persona (500), retention (1000) and model (128);
  - no control or bidi characters;
  - retention required iff the locality is `hosted`;
  - the endpoint is normalized with the same rules as `translate.NormalizeEndpoint` (absolute http(s) URL, no userinfo, query or fragment), and is https when hosted;
  - `context_messages` is 0–50;
  - `trigger` is in {`mention_or_reply`, `all`}, defaulting to `mention_or_reply`;
  - `memory` is in {`none`}.
- [ ] `provider_id`, `disclosure_version` and `revision` are server-only and absent from the request.
- [ ] `ChannelBotPolicyV1` holds `bots` (`off`, `self_hosted_only` or `any`), `always_on` and `hosted_opt_ins: [{bot_id, provider_id}]`. A request with duplicate opt-ins is invalid.
- [ ] Existing fixtures are byte-identical (`make schema-compat`). `go generate ./pkg/schema` is clean. Decoding tolerates unknown fields.

**Required tests.** A table-driven `Validate()` test covering every rule above, including bidi and control rejection and an endpoint carrying `?key=`; fixture round-trips; the TS fixture checks.

**Blocked by.** ADR-023 accepted.

---

## SB2. server: bot profile store, routes, manifest policy, `bots/me`, disable

**Context.** Design §2.1 and §2.5; TM T5, T6 and T13. Needs a **security-reviewer pass**: it adds authz routes, a rate-limit rule, a disable switch and a member-readable profile. **Ships profiled bots deny-all:** until SB3, every route and tool refuses a principal with a profile (`bot_route`).

**Files.**
- `internal/server/store/bot_profiles.go` (new, with a migration).
- `internal/server/bot_profiles.go` (new).
- `internal/server/routes.go`, `authz.go`, and the manifest write path.
- The hub: `dropBotSubscriptions`.
- `docs/manual.md`.

**Acceptance criteria.**
- [ ] `PUT /v1/principals/{id}/bot-profile` (`manage_members`, with recent re-auth) is a full replacement. It derives `provider_id`, bumps `disclosure_version` when a disclosed field changes, and refuses a non-agent principal.
- [ ] Profile and manifest writes are each validated against the other, as design §2.1 requires:
  - the capability allow-list;
  - an empty catalog `permissions` list;
  - grants limited to `read`, `post` and `whisper`;
  - at most 16 channel grants;
  - a limit on every held write capability, with `window_seconds` exactly 60 and `max` within the table.

  A violation by either write is `400 bot_manifest_policy`. Tests cover a loosened limit, a dropped limit, a 1 s window, a 3600 s window and a manifest replacement.
- [ ] `GET /v1/bots/{id}` (members who share a channel with the bot; otherwise a 404 identical to an unknown id) and `GET /v1/bots/me` (the bot's own credential, returning its profile and its eligible channels with their policy).
- [ ] Any profile write, including attaching a profile to an already-connected agent and `enabled:false`, goes through the server-wide seqlock (design §2.2(3)) and calls `dropBotSubscriptions` after commit. Afterwards every read and post by a disabled bot is refused with `bot_disabled` and audited.
- [ ] Deny-all: with SB2 alone, a profiled bot is refused on every registered route and tool (tested by walking the registries).
- [ ] Hook ingest as a profiled principal answers `hook_not_found`, checked twice:
  - before the 429 and body-validation branches;
  - again inside the insert transaction.

  Tested with a hook created before the profile, an over-limit hook and an invalid body.
- [ ] Every socket kind checks profile status after its hub subscription is registered.
- [ ] Disabling a bot ends its sessions server-side in the same transaction, closing their runs with a fixed outcome. A disabled bot is refused every route, `end_session` included. `CreateSession` checks `enabled` inside its transaction; a test races a registration against a disable.
- [ ] A profiled bot's session `client`, `runtime` and `model` are filled from the server and profile, and `host` is omitted. Caller-supplied values are ignored, which is tested.
- [ ] Attaching a profile drops every socket the principal holds (v0, v1, v2, events).
- [ ] A profile can't be deleted (no route). Writes are audited, naming the changed fields, never the persona text.

**Required tests.** A route-authz matrix (owner, `manage_members`, member, the bot itself, another agent, a guest, unauthenticated); the joint validation in both write orders; disable dropping a live `/v2/ws` socket within the request.

**Blocked by.** ADR-023 accepted; SB1.

---

## SB3. server: profiled-bot read contract and channel bot policy

**Context.** Design §2.2 (parts 1–5), §2.4 (checkpoint) and §2.5; TM T1, T9 and T11. This is the central security control. Needs a **security-reviewer pass**. It replaces SB2's deny-all with the disposition table, and keeps hosted delivery closed until SB10.

**Files.**
- `internal/server/authz.go`: profiled-bot handling in `agentCallerAllowed`, `agentScope.channel` and `channelForCaller`.
- `internal/server/ws.go`: a per-frame gate for profiled bots, applied to live frames and replay.
- `internal/server/message_context.go` (new): the context route.
- The post path: `in_reply_to` checks.
- `runs.go`: run anchoring.
- `internal/server/channel_bot_policy.go` (new), with the route `PUT/GET /v1/channels/{c}/bot-policy` and a store migration.
- `cmd/conchd`: `--bots-hosted-private`, refused at start until SB10.
- `docs/manual.md`.

**Acceptance criteria.**
- [ ] **Dispositions.** Every registered REST route and MCP tool has a row (`bot_allow`, `bot_bound`, cancel-only or `bot_refuse`), as in design §2.2(1). A structural test walks the route table and the tool registry and fails on a missing row. A companion test registers a dummy route and asserts that the suite fails.
- [ ] **Interventions.** For both poll and ack, over REST and MCP, a profiled bot gets only `BotInterventionV1` for cancels on its own runs. Other kinds and all text are withheld.
- [ ] **Refusals.** Refused entries answer `bot_route` and are audited. Dispositions apply to the acting principal at each dispatch point: REST authorization, the MCP tool guard, and hook ingest inside its insert transaction.
- [ ] **Frame gate.** It runs on every live and replayed frame, with design §2.2(2): enabled, policy, opt-in and hosted-closed apply to both branches. Nets are never delivered. Whispers are delivered only when they include the bot and no other agent.
- [ ] **Cutoff.** The seqlock of design §2.2(3) applies to every committed change to a gate-predicate input: profile, policy, opt-in, private, archive, membership removal, ban, principal disable, read grant, credential, and an edit that changes whether a thread root invokes a bot.
  - One server-wide (G, N) under a mutex.
  - A change increments N and bumps G before commit, then bumps G and decrements N after commit or rollback.
  - The gate reads (G, N) before its store read, and stamps the frame stable only if N was 0.
  - A frame is sent only if its stamp is stable, matches G, and N is 0.
  - The send-authorization point is a single step.

  Tests:
  - a commit injected between authorization and write: at most one old-generation frame is sent;
  - a frame gated while a change is in flight: discarded;
  - two overlapping changes;
  - a reply gated just before an edit that removes the mention from its thread root is not sent after the edit commits;
  - a rolled-back change: frames discarded, then redelivered by the sweep;
  - A test queues frames, removes the bot from the channel, and asserts that none of the queued frames is written.
- [ ] **Context.** `store.BotContext` implements design §2.2(4) in one read transaction, and the visibility guard test covers it. The route is bot-only and returns `404`, `409 bot_not_invoked`, `409 bot_invoker_gone` or `409 bot_profile_changed`. A `200` always includes the trigger.
- [ ] **Writes.** v2 post, MCP `post_message` and `start_run` carry `in_reply_to` or `message_id`, plus `bot_revision`. `update_run` and `post_activity` inherit them from the run. All revalidate inside their write transaction (design §2.2(5)), and every reply is a thread reply on the trigger's effective root.
  - Partial unique indexes on messages `(author_id, bot_in_reply_to)` and runs `(principal_id, bot_trigger_id)` give `409 bot_already_replied`.
  - Whisper reply recipients are the trigger's recipient set intersected with current members, not the root's. A test has a root recipient who rejoined after the trigger, and asserts they receive nothing through the hub, history, thread listing or notifications.
  - `update_run` and `post_activity` are refused once the trigger fails the gate. A test shows that a bot in a channel turned `bots: off` can't publish an `outcome`.
  - **Trigger narrowing.** A reply in a thread whose root, in its current text, invokes the bot is a trigger. A reply in a thread where the bot merely answered a mid-thread mention is not. Both cases are tested.
  - A refused request stores no post and no run.
  - A test with a bounded reader shows the reply's readers are within the trigger's readers.
- [ ] **Checkpoint.** A server-held cursor per (bot, channel). Profiled bots may only use `resume=1`, and `after` is refused with `bot_route`.
  - The bootstrap stores the committed tail B after the hub subscription is registered.
  - B, or on resume the stored cursor, is the socket's floor: live frames with id ≤ floor are dropped.
  - The cursor advances only after a gated sweep of `(cursor, max]` has written its rows: right after replay, then every 60 s.
  - Replay and sweeps skip triggers older than 10 minutes.
  - The cursor is deleted in the membership-removal transaction. Bootstrap and cursor writes are conditional on the membership epoch; a test has a stale socket attempt a write after removal and re-add.
  - No numeric mark is sent to the worker.

  Tests: delayed broadcasts on both sides of B; `after=0` refused; re-add after removal starts at the tail.
  - A test delays a broadcast past a dropped connection and asserts the post is delivered after reconnect.
  - A test checks that a filtered row reveals nothing to the bot.
- [ ] **Notices.** Server-written system notices when a bot joins a channel and when its `disclosure_version` changes.
- [ ] **Policy route.** Writable by channel managers and `manage_channels` holders only. The general settings route is unchanged. Each change is audited, posts a system notice, and calls `dropBotSubscriptions` for the affected bots.
- [ ] **Defaults** as in design §2.5. A `provider_id` change voids that bot's opt-ins in every channel, with a notice.
- [ ] **Hosted gate.** Hosted delivery stays closed (`bot_hosted_unavailable`) everywhere, with a test at that boundary. The opt-in storage and its reset on a `provider_id` change are built here, ready for SB10. `--bots-hosted-private` is refused at start. DMs stay refused.

**Required tests.**
- A matrix test over:
  - surfaces: live frame, replay, context, post, and each refused route;
  - scopes: public, private, whisper to the bot, whisper not to the bot, net, thread;
  - policies: off, self_hosted_only, any;
  - locality: self_hosted, hosted;
  - opt-in: present, stale `provider_id`, absent.
- Races between trigger, context read and post, each with its expected result:
  - a policy flip gives a context `409 bot_not_invoked`, or a refused post, with no post and no run;
  - turning `always_on` off gives the same;
  - disable gives `bot_disabled` everywhere;
  - the author leaving gives `409 bot_invoker_gone` at the context route, and a refused post;
  - the trigger being removed gives `404`.
- A whisper trigger paired with a channel-wide `thread_root_id` is refused.
- A second reply to the same trigger gets `409 bot_already_replied`.
- An out-of-order commit and broadcast is still covered by the checkpoint sweep.
- A bounded guest invokes the bot and the context excludes pre-admission history (e2e).
- A public trigger's context holds no scoped message (reverse test).

**Blocked by.** ADR-023 accepted; SB2.

---

## SB4. worker: `conch-bots` skeleton, provider interface and fake, recovery

**Context.** Design §2.2–§2.4 and §3; TM T1, T7 and T8. Needs a **security-reviewer pass** for credential custody and context isolation. It owns the reusable isolation and loop fixtures that SB9 builds on.

**Files.**
- `cmd/conch-bots/main.go`.
- `internal/bots/`: config, state (SQLite, versioned), wake, jobs, reply and recovery.
- `internal/bots/provider/`: `provider.go` and `fake.go`.
- `e2e/conch-bots/`.
- `Makefile` (`build`).
- `docs/manual.md`.

**Acceptance criteria.**
- [ ] **Config.** A JSON config (stdlib only) lists bots, each with a credential file, a system prompt file and a provider block (adapter, endpoint, model, key file, locality). The worker refuses files not at mode 0600. It sets `PR_SET_DUMPABLE=0` first.
- [ ] **Provisioning.** It reads `GET /v1/bots/me` and opens one `/v2/ws` per eligible channel, at most 16. It refuses a bot whose profile `provider_id` or `model` differs from its config [W, checked]. It re-reads `bots/me` on every reconnect and every 5 minutes.
- [ ] **Recovery, per design §2.4:**
  - reconnecting with `resume=1`, because the cursor is held by the server;
  - a 15-minute seen-set for dedupe;
  - triggers older than 10 minutes dropped;
  - a durable claim unique on (bot, trigger) before any side effect, then `claimed`, `calling`, `posting`, `done`. Unfinished claims are abandoned after a crash, and the previous session is ended with `end_session`, which closes its runs;
  - jittered reconnect honouring `Retry-After`.
- [ ] **Revision and authorization binding.** Each job carries the revision on its context fetch (the `revision=` query parameter), and as `bot_revision` on its post and `start_run`. No context is cached: it is fetched immediately before the provider call, after the concurrency slot is taken, and the job is dropped on anything but `200`.
- [ ] **Jobs.** Each job fetches context through the context route and posts with `in_reply_to`. Its run is anchored by `message_id`. A `cancel` intervention (from `poll_interventions`) cancels the call. A `404` or `409` at the context route or the post ends the job silently.
- [ ] **Loop cap.** When `reply_to_agents` is on, at most 3 consecutive agent turns, counted from the context route's authors.
- [ ] **Run activity** records the provider id, model, token counts and the range of message ids sent. Neither the state DB nor the logs ever contain message content or prompts; a test greps both after an e2e run.
- [ ] **Shutdown.** `SIGTERM` drains for at most 10 s, then ends the sessions.

**Required tests.**
- Unit tests:
  - tail seeding with a post arriving concurrently;
  - out-of-order delivery around the cursor;
  - replay overlap and dedupe;
  - a crash at each job state, giving no duplicate;
  - a crash after the server committed the reply, where a restart, or a worker restored from old state, gets `409 bot_already_replied`;
  - a provider or model change, and separately a hosted opt-in or policy revocation, between enqueue and dispatch: the context fetch made at dispatch gets a server `409`, and nothing is sent;
  - the stale-trigger drop;
  - two concurrent triggers never sharing context.
- e2e, against a real `conchd` and the fake provider:
  - a mention gets exactly one threaded reply;
  - a whisper to the bot is answered to the same set;
  - a public trigger's prompt (captured by the fake) contains no whisper text;
  - a restart answers nothing old;
  - two bots with `reply_to_agents` stop at the cap;
  - an offline removal of the trigger produces no reply.

**Blocked by.** ADR-023 accepted; SB3.

---

## SB5. worker: Ollama and OpenAI-compatible adapters

**Context.** Design §2.3; TM T5. Self-hosted only: the worker refuses a `hosted` bot until SB10. Needs a **security-reviewer pass** for key custody, redirects and redaction.

**Files.** `internal/bots/provider/ollama.go` and `openai.go`, with tests.

**Acceptance criteria.**
- [ ] The adapters use `net/http` and `encoding/json` only; `go.mod` is unchanged.
- [ ] The client follows no redirect (a 3xx is an error), ignores proxy env, has a 5 s connect timeout and a 120 s total timeout by default, honours `ctx`, and caps responses at 1 MiB.
- [ ] Errors use the closed set. No error or log contains the key or the text (tested).
- [ ] The key comes from its file and is re-read on `SIGHUP`. `UsageReported` is false when the provider omits usage.
- [ ] A `self_hosted` endpoint resolving to a public address logs one warning at start.

**Required tests.** An `httptest` suite per adapter: success, a 3xx, a 429, a slow body, an oversize body, a cancel mid-call, redaction, and a response with no usage.

**Blocked by.** ADR-023 accepted; SB4.

---

## SB6. worker: budgets, reservation, backpressure, breaker

**Context.** Design §2.4; TM T7. [W] throughout.

**Files.** `internal/bots/budget.go`, `breaker.go`, the config, and `docs/manual.md`.

**Acceptance criteria.**
- [ ] Budgets per bot per day, per (bot, channel) per day and per worker per month, resetting at 00:00 UTC, persisted, and surviving a restart.
- [ ] Before each call, a reservation of (prompt UTF-8 bytes + `MaxOutputTokens`) is taken against every scope; the call is refused if any scope can't cover it.
- [ ] Settlement follows design §2.4:
  - settled to the reported usage;
  - charged in full when usage is missing or a timeout's outcome is unknown;
  - overrun permitted only as specified, and reported;
  - open reservations charged in full after a crash;
  - each call owned by the period in which its reservation was taken.
- [ ] At a cap, one notice in the trigger's own audience (never wider), then silence in that scope until reset. Later triggers appear in run activity only.
- [ ] Concurrency of 2 per bot, a queue of 8 per channel dropping the oldest, and 20 triggers per invoker per hour.
- [ ] The breaker opens after 5 failures, for 60 s, doubling to a 15 min maximum.
- [ ] `conch-bots status` prints budgets, reservations and breaker state.

**Required tests.**
- Table-driven accounting with a fake clock:
  - concurrent reservations at the edge of a cap;
  - a settlement above the reservation (the overrun bound);
  - a crash with open reservations;
  - a call reserved at 23:59:59 UTC and settled after midnight;
  - missing usage;
  - a timeout;
  - day and month rollover in UTC;
  - a restart.
- The breaker state machine.
- e2e: a cap reached produces one notice in a thread reply.

**Blocked by.** ADR-023 accepted; SB4.

---

## SB7. web: bot badge, disclosure, bot admin, channel bot policy

**Context.** Design §2.5; TM T9 and T10. The web client follows the CLAUDE.md `web/` rules.

**Files.** `web/src/`: the author badge, the bot card, the disclosure sheet, an admin bot page, and the channel bot-policy panel. Plus Playwright tests.

**Acceptance criteria.**
- [ ] A badge on every profiled bot's messages and member row, with a card drawn from `GET /v1/bots/{id}`.
- [ ] A disclosure on a member's first view of a channel with a bot, shown again when `disclosure_version` changes. Its acknowledgement is stored per (member, bot, `disclosure_version`).
- [ ] The roles are kept apart in the UI:
  - profile editing needs `manage_members`;
  - credential issue is shown only to `act_as_members` holders;
  - channel membership uses the existing flow;
  - the bot policy, `always_on` and hosted opt-ins are channel-manager controls on the dedicated route.

  Each hosted opt-in names the provider's endpoint and retention.
- [ ] `tsc` and `eslint` clean; no new dependency.

**Required tests.** Component tests against the golden fixtures; a Playwright test of the disclosure's appearance, persistence and re-appearance on a version bump; a layout test at phone and desktop sizes.

**Blocked by.** ADR-023 accepted; SB3.

---

## SB8. CLI and TUI: `conch admin bot`, `conch channel bots`, disclosure

**Context.** Design §2.5; parity (rule 4).

**Files.** `internal/cli/admin_bot.go`, channel commands, a TUI badge and disclosure line, and their tests.

**Acceptance criteria.**
- [ ] `conch admin bot create` creates the agent and writes a manifest meeting the policy and the profile. It issues a **renewable** credential (30-day lifetime) only if the caller holds `act_as_members`, and prints it once.
- [ ] `show`, `set` and `disable` subcommands.
- [ ] `conch channel bots <c> off|self_hosted_only|any [--always-on] [--opt-in BOT]`.
- [ ] The TUI shows the badge, and a one-line disclosure on first view and on each version bump.
- [ ] Public routes only.

**Required tests.** Table-driven tests against an `httptest` `conchd`; e2e: create, then a mention, then a reply, with SB4's fake provider.

**Blocked by.** ADR-023 accepted; SB3; SB4.

---

## SB9. release, install, load envelope and security validation

**Context.** Design §2.4 (envelope), §3.3; the whole threat model. It closes phase 1. Needs a **security-reviewer pass**.

**Files.**
- `.github/workflows/release.yml`: the `conch-bots` artifacts and checksums.
- `ops/conch-server`: the unit, install, upgrade and rollback.
- `e2e/conch-bots/`: the load and security suites.
- `docs/manual.md`: the runbook.

**Acceptance criteria.**
- [ ] **Release.** `release.yml` adds `conch-bots` for linux/amd64, linux/arm64 and darwin/arm64 to both the build matrix and the release job's exact asset list, so it is in `checksums.txt` and the workflow attestation.
- [ ] **Install.** `ops/conch-server` installs the worker with the same attestation and digest checks as `conchd`, including approved-candidate binding for production, and refuses on failure.
- [ ] **Units.** Each (instance, trust domain) gets its own templated unit, OS user and 0700 state directory. Each is off by default, with `CPUQuota` and `MemoryMax`.
- [ ] **Upgrade and rollback.** Upgrade snapshots the state. Rollback restores the binary and the snapshot together. Without a compatible snapshot, the older binary refuses the newer state and stays offline with a clear message. All of this is tested.
- [ ] **Load.** The reproducible test of design §2.4 (the table there fixes the host, history, human and voice load, trigger mix, reconnect schedule, provider modes and sample window) is scripted in `e2e/conch-bots/load`. It runs against a no-bot baseline with the same schedule, healthy and failing, and in the same-host Ollama variant. It must show:
  - zero errors on human posts, voice tokens and upgrades;
  - zero lost human frames;
  - p95 post-to-frame and voice-token latency within +10%, with no samples dropped.

  The run counts the server cursor sweeps and their store writes (about 2 a second at the envelope's limit) as part of the measured load.
- [ ] **Security suite**, reusing SB4's fixtures:
  - the SB3 isolation matrix end to end;
  - revocation and disable stopping a running bot within the request;
  - an injection corpus of at least 20 cases, asserting no post outside the trigger's audience and no scoped text in a public prompt;
  - outage isolation;
  - the loop cap.
- [ ] The runbook covers provider-side spend caps, per-trust-domain workers, key rotation, revocation, disable, and reading the audit log.

**Required tests.** The suites above, in CI. The load test may live in its own job.

**Blocked by.** ADR-023 accepted; SB4; SB5; SB6; SB7; SB8.

---

## SB10. Phase 1b: hosted providers

**Context.** Design §2.3 and §2.5; TM T5 and T9; ADR-021. Needs a **security-reviewer pass**.

**Files.** `internal/bots/provider/anthropic.go` and `gemini.go`; the worker's hosted gating; `internal/server` (opening hosted delivery in the frame gate, context route and writes under the opt-in rules); `cmd/conchd` (enabling `--bots-hosted-private`); the author-veto checks; `docs/manual.md`.

**Acceptance criteria.**
- [ ] The adapters meet SB5's criteria. Gemini's key goes in `x-goog-api-key`, never in the URL. Hosted providers need https.
- [ ] End to end, a hosted bot receives nothing:
  - without a matching opt-in;
  - after a `provider_id` change;
  - in private scopes without `--bots-hosted-private`;
  - from authors who set the ADR-021 veto, in private scopes.
- [ ] The disclosure names the hosted endpoint and its retention, and is shown before any opt-in takes effect.

**Required tests.** `httptest` adapter suites; an e2e test of the hosted matrix including veto and opt-in reset.

**Blocked by.** ADR-023 accepted; SB9; SB7; the ADR-021 author-veto implementation (from the chat-translation slices under #2501).

---

## Later phases (stubs; groom when their gates open)

- **SB11, phase 2 read tools:** argument-free tools over the trigger-bound context and a scoped search route [S]. Needs a security-reviewer pass. Blocked by ADR-023; N14 phase-2 decisions; SB9.
- **SB12, phase 3 write tools:**
  - a new server-run stored-action mechanism for Conch-internal writes (not `admin.act`);
  - external egress tools need approval;
  - `request_approval` from a profiled bot carries its trigger. `conchd` validates it, derives `invoked_by` from the trigger's author, and places the approval in the trigger's channel and audience. MCP tests cover omission and substitution of the trigger;
  - **one eligibility rule** (design §2.6), evaluated by one store function for creation, decision and quorum counting. The eligible set is the enabled humans with the decide right who can see the trigger, minus the bot, and minus the invoker unless the owner set the audited, off-by-default invoker-may-decide option, which is shown on the approval card. Creation requires that set can meet the quorum. Tests cover a sole otherwise-eligible invoker with the option off (creation refused) and on (created and decided);
  - list, get and decide require seeing the trigger;
  - first cut: write tools are refused on whisper triggers, rather than building audience-scoped approval visibility;
  - ntfy carries no arguments;
  - uncertain outcomes are `unknown`.

  Label `approval-path`; e2e request → notify → resolve → audit; security-reviewer pass; Nick merges. Blocked by ADR-023; N14 phase-3 decisions; SB11.
- **SB13, phase 4 memory and summaries:** needs its own decision from Nick. Blocked by ADR-023; SB9.
- **SB14, voice ADR:** invitation, server-enforced per-track consent, seams. Needs a security-reviewer pass. Blocked by ADR-023; Permissions v2 B4; the voice freeze (#2641) lifted.
- **SB15, outside this epic (not blocked on ADR-023):** `conch-adapter`'s default command runs `claude -p --dangerously-skip-permissions` (`internal/adapter/command.go`). Decide whether to drop it or document why it stays (N17).
