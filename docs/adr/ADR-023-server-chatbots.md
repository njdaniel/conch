# ADR-023: Server chatbots as agent principals run by an external worker

- **Status:** Proposed. It is accepted when Nick merges the PR that adds it. Nick adopted the design's recommendations for every decision, N1–N17 (design §5), on 2026-12-15, in session ("accept the recommendations for N1–N17"). No child issue of #2915 starts before this ADR is accepted.
- **Date:** 2026-12-14
- **Decider:** Nick (Tier-H)
- **Epic:** [#2915](https://github.com/njdaniel/conch/issues/2915)
- **Design:** [docs/design/server-chatbots.md](../design/server-chatbots.md). **Threat model:** [docs/design/server-chatbots-threat-model.md](../design/server-chatbots-threat-model.md).
- **Builds on:** ADR-000 D3, D4, D6 and D10; [ADR-001](ADR-001-mcp-native-architecture.md); [ADR-002](ADR-002-single-binary-sqlite.md); [ADR-021](ADR-021-optional-translation-providers.md) (Proposed).
- **Distinct from:** ADR-020 (Proposed, [#2583](https://github.com/njdaniel/conch/pull/2583)), personal assistant delegation.
- **Amends:** nothing. It adds an optional client, compatible schema additions and server-side rules that apply only to agents an operator marks as bots.
- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): "One worker per trust domain" means per instance. A bot is admitted per community with a community-bound credential. The text below is unchanged.

## Context

Nick wants owners to add clearly identified AI bots to text channels, and later to voice. They should work with local and hosted LLMs, without vendor lock-in, and run outside `conchd`.

Conch already has governed agent principals (D10), a reference runtime adapter (`conch-adapter`, formerly `conch-bot`), and a remote-processing rule for translation (ADR-021, Proposed). What it lacks:

- disclosure that an agent is an LLM bot;
- server-side control over what content an agent hands to a model;
- a worker able to serve many bots on events, with providers and spend caps.

## Decision

1. **A server bot is an `agent` principal** with a manifest, plus a non-secret `conch.bot_profile.v1` that discloses persona, provider, endpoint, locality, retention and model. There is no new principal kind, and a bot never holds a person's credential. A profiled bot's manifest is limited to chat capabilities: no admin door, files or catalog permissions. Every write capability it holds must carry a server-validated rate limit.

2. **`conchd` enforces a contract for profiled bots.** Every REST route and MCP tool has a disposition (allow, trigger-bound, or refuse), pinned by a structural test over the registries:
   - Content reaches a profiled bot only through gated `/v2/ws` frames (live and replay), a bot-only context route decided by one store function, its own `bots/me` route, and cancel-only interventions.
   - A frame is delivered only for a channel-wide message that invokes the bot, or a whisper that includes it.
   - Context is limited to the trigger's scope and to what the invoker can see.
   - Every write names its trigger and revision and is revalidated in its transaction. Every reply is a thread reply on the trigger's root. Unique indexes allow only one reply and one run per trigger, so replies are at-most-once by server rule.
   - Any change to a gate input goes through a server-wide seqlock. A frame gated while a change is in flight is never sent. At most one frame per socket authorized before the change is sent after it. The bot's sockets are then dropped.
   - A bot resumes only from a cursor held by the server, never from a caller-supplied position.
   - Run writes stop when the gate fails, and cleanup carries no free text.
   - Dispositions apply to the acting principal, including hook ingest and MCP tools.
   - Nets are excluded until a server-side recipient-snapshot rule exists.

3. **Bots run in a separate process, `conch-bots`.** It is an ordinary API client, released and installed like the other binaries, and optional. `conchd` works unchanged without it (D3). There is one worker per trust domain, and Conch Cloud runs one worker per instance.

4. **Provider secrets and provider endpoints live only in the worker's configuration.** `conchd` stores the declared, normalized, non-secret provider identity. The worker refuses to serve a bot whose declaration differs from its configuration.

5. **Providers sit behind one worker-side interface**, with `net/http` adapters for Ollama, OpenAI-compatible endpoints, Anthropic and Gemini. There is no vendor SDK and no new dependency. Self-hosted providers come first.

6. **Hosted processing is consented per destination.**
   - A hosted bot receives nothing in a channel without an opt-in for that bot and its current `provider_id`, voided by any change.
   - Private scopes also need an operator switch, off by default, and ADR-021's author veto, which must exist first.
   - Whose consent counts is decided under design N4.
   - There are no bots in DMs.

7. **Bots speak only when invoked** (a mention, or a reply in their thread), unless a channel manager turns on always-on. This is enforced by `conchd`.

8. **Replies are at-most-once, enforced by `conchd`.** Spend budgets, reservations and loop caps are enforced by the worker, and are documented as such, with the server's rate limits as the backstop.

9. **Tools.** Phase 2 read tools are bound by `conchd` to the trigger's scope. Phase 3 writes inside Conch run only through a new server-executed stored-action mechanism. External egress tools need an approval placed in the trigger's audience, whose invoker is derived by the server. The bot never decides. One eligibility rule governs creation, decision and quorum, and it excludes the invoker unless the owner sets an audited, off-by-default option. No shell, filesystem or admin door is ever available. Each tool phase needs Nick's data-flow decisions first.

10. **Voice is a later, separate decision.** It needs its own ADR. It is already fixed here that `conchd` enforces consent through per-track subscription grants, and that participation is visible and explicitly invited.

## Alternatives considered

| Option | Why not |
|---|---|
| Inference in `conchd` | It shares runtime with chat and voice-token issue, and puts provider secrets in `conchd` and its backups. |
| A `conchd`-supervised sidecar | It adds supervision and secret hand-off to `conchd`. The host's service manager does this through `ops/conch-server`. |
| A shared multi-tenant Cloud worker | One tenant's bug or injection would sit beside another's data, against the single-tenant model. |
| Extending `conch-adapter` | It is a CLI-runtime adapter: one channel, one subprocess per reply. The two share libraries, not a binary. |
| A new `bot` principal kind | It forks the agent rules. A profile beside the manifest adds disclosure and data-flow rules without a new class. |
| Trusting the worker to filter what it reads | A compromised worker would see everything its manifest allows. The server gate limits it to invoking messages. |
| Provider keys encrypted in `conchd` | `conchd` would hold spend authority it never uses, and the keys would travel in backups. |
| At-least-once replies | They need a server idempotency key that doesn't exist. Duplicate bot replies are worse than an occasional lost one. |

## Consequences

- **Nothing is built by this ADR.** It authorizes the phase-1 issues in [server-chatbots-issues.md](../design/server-chatbots-issues.md).
  - The schema additions go through `schema-change`.
  - SB2–SB5, SB9, SB10–SB12 and SB14 get a `security-reviewer` pass.
  - Hosted delivery stays closed in `conchd` until SB10.
  - SB12 is approval-path.
- `release.yml` gains `conch-bots` in its build matrix and its exact asset list. `ops/conch-server` installs the worker with the same attestation checks as `conchd`.
- There is a new outbound flow of message content whenever a hosted bot is opted in. It is disclosed and bound to its destination.
- The worker-enforced controls are void if the worker is compromised. The threat model states the blast radius.
- `conch-adapter` and its deprecated `conch-bot` name are unchanged.
