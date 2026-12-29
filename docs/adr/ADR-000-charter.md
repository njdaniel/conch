# ADR-000: Project charter and governance

- **Status:** Accepted
- **Date:** 2026-07-12
- **Deciders:** Nick (Tier-H, project owner)
- **Source:** Founding handoff document, 2026-07-12
- **Amended 2026-11-19 by [ADR-017](ADR-017-local-direct-messages-and-calls.md)** (Proposed; effective when Nick merges it): D12's "No DMs before P6 (agent DMs) / P7 (human DMs)" no longer holds for humans. Local 1:1 DMs and private voice calls between two human principals are permitted; agent DMs stay at P6. The D12 row below is unchanged; ADR-017 gives the old and new text.
- **Amended 2026-12-02 by [ADR-019](ADR-019-release-engineering.md)** (Accepted): the merge rule now reads "a green gate on the tested head, plus review on everything; Nick additionally merges approval-path PRs, or explicitly authorizes their merge, and release tags are his." Agents keep working under Nick's GitHub account, so these remain process rules. The ownership table is unchanged.
- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): "No multi-tenancy. One binary = one org." becomes "One binary = one instance. An instance hosts one community by default and, optionally, several (ADR-024). No federation." D12's "Single-tenant" is read the same way. The other locked rows are unchanged. The non-goal and the D12 row below point here.

## Context

Conch needs a charter: what it is, who decides what, and which decisions are settled. This ADR formalizes the founding handoff. It supersedes nothing; every later ADR traces its authority here.

## What Conch is

An **open-source, MCP-native, self-hosted chat platform where AI agents are first-class citizens.** Humans connect via CLI/TUI; agents connect via MCP. Same message log, same audit trail, two protocol front-ends.

It is *not* an open-source Slack clone. The wedge is agent-native chat ops: typed message schemas, first-class approval objects, capability-scoped agent identities, and an immutable audit log.

### Purpose (three-fold)

1. **Learning/portfolio project** demonstrating systems design, protocol design, and AI-agent orchestration.
2. **Leviathan's future Tier-H comms/approval layer.** Slack remains Leviathan's channel for R1; Conch is the R2-era replacement, contingent on passing a two-week dogfood (recorded as an ADR in Leviathan's repo, not here).
3. **Genuinely useful OSS** for the self-hosted + agent-ops niche.

### Explicit non-goals

- No E2EE (server-trust model; E2EE kills search, bots, and agent participation).
- No federation; no custom protocol. If interop ever matters, a Matrix bridge, later (P10+).
- No bespoke WebRTC: voice only via LiveKit integration, from now, as a parallel track
  ([ADR-004](ADR-004-voice-via-livekit.md)). No video or screen sharing before P9 (see
  [ROADMAP.md](../../ROADMAP.md)).
- No multi-tenancy. One binary = one org. *Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md):* see the header note.
- No full multi-human Slack-style GUI before P7, and reversing this non-goal requires its
  own ADR at that point (see ROADMAP.md). A minimal read-only dashboard GUI over the
  existing API is a narrower, decoupled exception and may be built as early as P3. CLI/TUI
  remains the primary human interface through P6. Multi-human *access* through the
  TUI/CLI and voice client is permitted now ([ADR-003](ADR-003-multi-human-access.md)).

### Client-scope amendment (ADR-007)

[ADR-007](ADR-007-client-interfaces.md), accepted with #261, permits a limited
read/write browser prototype at P3 and selects the graphical client stack. It
extends D1/D5's client scope while preserving the Go server, Go TUI, Rust voice
component and public-API invariant. It narrows the GUI non-goal above by that
prototype and no further: the full multi-human GUI stays at P7, and no P9 media
moves into P3.

### Private-alpha amendment (ADR-008)

[ADR-008](ADR-008-private-communications-alpha.md) moves part of P7 and part of P9 into
a private communications alpha:
- the browser client for invited testers, with chat, voice and screen share;
- invite links as a way to get a credential.

The rest of P7 (the full small-team GUI, presence preferences, human DMs and OIDC login)
stays at P7. [ADR-009](ADR-009-guests-and-open-joining.md), proposed in #701, brings
password sign-in, temporary guests and account creation into the first usable alpha;
its acceptance is a separate owner decision. The rest of P9 (recording, agent visual
participation) stays at P9. Single-tenancy and the deployment invariant are unchanged.

## Founding decisions (locked)

These are settled. Reopening any requires a new ADR approved by Nick (use the "ADR proposal" issue template).

| # | Decision |
|---|----------|
| D1 | Language: Go, single module, two binaries: `conchd` (server) and `conch` (CLI/TUI). *Amended by [ADR-006](ADR-006-rust-voice-client.md):* plus one Rust binary, `conch-voice`, for native audio. |
| D2 | Storage: SQLite embedded via `modernc.org/sqlite` (pure Go, no cgo), WAL mode, FTS5 for search. Litestream as *optional* backup sidecar. Postgres driver is a possible future, not MVP. |
| D3 | **Deployment invariant** (formerly "single-binary invariant"): single-server, dependency-free core — `conchd` requires no external process for messaging, approvals, or audit. Clients (`conch` TUI/CLI) and optional runtime adapters run as separate processes; that has always been true and is not a reversal. Integrations (ntfy, Litestream, later LiveKit) must degrade gracefully — if they're down, messaging and approvals still work. |
| D4 | Agent interface: native **MCP server endpoint** exposed by `conchd`. Tools include (at minimum): `post_message`, `read_channel`, `request_approval`, `await_decision`, `check_decision`. |
| D5 | Human interface: Go TUI (Bubble Tea + Lipgloss) **plus** a plain scriptable CLI mode (`conch send`, `conch approvals list`, `conch approve <id> --reason "..."`). Usable over SSH. |
| D6 | API parity rule: anything the CLI/TUI can do exists in the REST/WS API first. CLI is a client of the public API. Agents get MCP; both front the same core. |
| D7 | Mobile reachability: server pushes approval notifications to **ntfy** (hosted or self-hosted). Decisions still happen only via `conch` (SSH from phone is acceptable). Deadline-passed escalation → second ntfy topic, priority=urgent. This is **P1**, part of the approval primitive's correctness. |
| D8 | Typed messages: every message has a rendered form plus optional machine payload with a declared, versioned schema (e.g. `leviathan.trade_signal.v1`). Canonical types live in `pkg/schema`; nothing hand-rolls JSON shapes. |
| D9 | Approval objects are a first-class entity, not a message subtype: requester, typed options, deadline, quorum, escalation target, resolution event with required reason. `await_decision` supports **both** blocking-with-timeout and async polling via `check_decision` (shared resolution store). See [docs/design/approval-object.md](../design/approval-object.md). |
| D10 | Agent identity: distinct principal type with a manifest — name, declared capabilities (which MCP tools it may call), per-channel permissions, rate limits, tier tag (C/A/H). **Capability enforcement is server-side** (protocol error, not polite refusal). |
| D11 | No separate "team" abstraction. A pipeline = a channel + identities + an approval object with quorum/escalation. Revisit only if channels demonstrably can't express a real need. *Amended by [ADR-005](ADR-005-nets-and-whispers.md):* no team abstraction *above* the channel; nets are subsets within one. |
| D12 | Scope at MVP: channels + threads. No DMs before P6 (agent DMs) / P7 (human DMs). Single-tenant. *Amended by ADR-005:* in-channel whispers ship with nets. *Amended by [ADR-003](ADR-003-multi-human-access.md):* several human principals per instance are permitted now. *Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md):* "Single-tenant" reads as one binary = one instance, hosting one community by default and, optionally, several. |
| D13 | License: **AGPL-3.0**. |
| D14 | Work management: **GitHub issues** are the unit of work. One issue = one branch = one PR = one implementation session. No drive-by changes outside an issue's scope. |
| D15 | Issue creation/management via `gh` CLI, not the GitHub MCP server. |

## Governance: who decides what

Fable (Claude, Principal Engineer) owns the project day-to-day. Nick is Tier-H (liability level).

**Fable decides autonomously:**

- Issue creation, sequencing, grooming, milestone assignment.
- Code review verdicts on PRs.
- Refactors and implementation choices within existing ADRs.
- Roadmap *proposals*.

**Requires Nick's sign-off (Tier-H):**

- New or amended ADRs.
- Schema version bumps (`pkg/schema` breaking changes).
- New dependencies in `go.mod` (enforced by `scripts/depgate.sh` + `deps-allowlist.txt`).
- Releases.
- Roadmap changes.
- Any merge touching the approval path (request → notify → resolve → audit): **Nick merges these, or authorizes the principal to on the record.** *Amended 2026-11-09 (Nick: "rule merge a"):* the record is a quoted line of Nick's OK in the PR itself, naming the PR or the session's standing "merge when reviewed" grant, posted before the merge.

**Merge rule:** green CI + Fable review required on everything; approval-path PRs are additionally merged by Nick, or by the principal under his recorded authorization.

## The ownership loop

Weekly (or per-milestone), Fable runs a **principal review** (see `.claude/skills/principal-review/`): review merged PRs, check invariant drift, groom the backlog, and report to Nick with an explicit decisions-needed list. Post-P1, this report is posted into Conch itself — the build org becomes tenant #2, and release approvals become Conch approval objects. Dogfood before Leviathan migrates.

## Consequences

- Every subsequent ADR, issue, and PR operates inside this authority table; violations are review blockers, not style comments.
- Locked decisions cost deliberation to reopen, on purpose — the "ADR proposal" template requires new evidence.
- The audit-friendly process (issues → branches → PRs → CI → gated merges) is itself the product demo: Conch will eventually host its own approvals.
