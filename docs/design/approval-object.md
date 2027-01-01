# Design: the approval object

- **Status:** Draft for P1 implementation (governing decision: D9, [ADR-000](../adr/ADR-000-charter.md); notifications: D7)
- **Owner:** protocol-designer (schemas), server-engineer (state machine)

Approval objects are a **first-class entity, not a message subtype**. They have their own store, their own state machine, their own audit events. A message may *reference* an approval (so it renders in a channel), but the approval's lifecycle is independent of any message.

## 1. Entity

An approval object carries:

| Field | Notes |
|---|---|
| `id` | Server-assigned, opaque, unique. |
| `requester` | Principal (usually an agent) that created it. |
| `channel` | Channel it is raised in (renders there; scopes who sees it). |
| `title` / `body` | Rendered form for humans (TUI inbox, ntfy notification text). |
| `payload` | Optional typed machine payload (versioned schema from `pkg/schema`, D8) — e.g. the trade signal being approved. |
| `options` | **Typed options**, not free text: a non-empty list of `{id, label, kind}` where `kind ∈ {approve, reject, custom}`. Minimum viable set is one approve + one reject option; custom options allow "approve with size X"-style decisions. |
| `deadline` | Absolute RFC 3339 timestamp. Required — an approval that can wait forever is a bug in the requester. |
| `quorum` | Number of concurring decisions required to resolve (default 1). Decisions concur if they select the same option. |
| `escalation_target` | Principal or ntfy topic notified when the deadline passes unresolved (D7: second topic, priority=urgent). |
| `state` | See state machine. |
| `created_at` | Server-assigned. |

Exact Go types and JSON encoding live in `pkg/schema` (P1 issue); this document is the semantic contract they must satisfy.

## 2. State machine

```
             ┌──────────┐
  create ───▶│ pending  │
             └────┬─────┘
      decision(s) │ deadline passes
      meet quorum │        │
        ┌─────────┘        ▼
        ▼             ┌───────────┐  grace period ends /
   ┌──────────┐       │ escalated │  escalated decision
   │ resolved │◀──────┴─────┬─────┘
   └──────────┘             │ no decision by final deadline
        ▲                   ▼
        │              ┌─────────┐
        └── (terminal) │ expired │ (terminal)
                       └─────────┘
```

- **pending** — open for decisions.
- **resolved** — quorum met. Terminal. Carries exactly one resolution event.
- **escalated** — deadline passed while pending; escalation notification fired (urgent topic). Still decidable: decisions during escalation resolve it normally. Escalation is a notification/priority state, not a verdict.
- **expired** — final deadline (escalation grace period, default: equal to the original deadline window, configurable per approval) passed with no quorum. Terminal. Expiry produces a resolution event with `outcome: expired` so waiters always get a definitive answer.

Invariants:

- Terminal states never transition. A decision against a resolved/expired approval is a protocol error.
- Every transition writes an audit event **in the same transaction** as the state change.
- Concurrent decisions serialize through the store (SQLite single writer); the quorum check happens inside the transaction, so exactly one decision can be the resolving one.

## 3. Decisions and resolution

A **decision** is cast by a human principal via `conch approve <id> --reason "..."` (or reject/choose-option variants) — never by agents on their own approvals. Each decision records: principal, selected option id, **required free-text reason**, timestamp. An empty reason is rejected at the API layer, not just the CLI.

**Who may decide (issue #450).** The decider must be a member of the approval's channel who holds that channel's right to decide approvals.
- **Who holds it:** every member an operator adds holds it unless added with `--no-decide`, and every member from before #450 kept it. A person who joins through an invite never gets it.
- **Changing it:** an operator grants or revokes it per member (`conch admin member decide [--off]`, or `PUT /v1/channels/{c}/members/{id}` with `{"can_decide": …}`), and the change is audited.
- **Only current holders count (#453):** with authentication, quorum counts only the concurring decisions of members who hold the right *now*. A decision cast by someone whose right was since revoked, or who has left the channel, stays on the record (in the audit trail and in the resolution's `decisions`) but helps resolve nothing. A revoke itself never resolves or reopens an approval: the count is taken again at the next decision. Membership and the right are checked again in the transaction that writes the decision, so a revoke that commits after the handler's own check still stops it (`403 decision_not_permitted`, or the unknown-approval `404` for someone who has left). Without authentication (AuthOff) a decider need not be a member and every decision counts, as before.
  - **A disabled principal holds no right.** Disabling is the answer to a compromised account: its decisions, cast before or after, count for nothing, whatever its membership says.
  - **"Now" means at each count.** Granting the right back, or adding the member again, makes their earlier decision count again at the next decision. Decisions cast while the server ran without authentication carry an unverified `principal_id`; after a restart with authentication they count only if the principal they name holds the right then, which is stricter than before #453.
  - **The audit row says both numbers:** `approval_resolved` carries `decisions=N` (every decision on record) and `counted=M` (the concurring decisions that met quorum).
- **Without it:** a member sees the channel's open approvals, marked read-only (`read_only` in `GET /v1/approvals`), and a decision is refused with `403 decision_not_permitted`, audited as `access_denied`.

When quorum is met, the server emits exactly one **resolution event**:

```jsonc
// semantic shape — canonical schema lands in pkg/schema as approval.resolution.v1
{
  "approval_id": "...",
  "outcome": "approved | rejected | custom | expired",
  "option_id": "...",          // absent for expired
  "decisions": [                // every concurring (and dissenting) decision
    {"principal": "...", "option_id": "...", "reason": "...", "at": "..."}
  ],
  "resolved_at": "..."
}
```

The resolution event is what waiters receive, what the audit log stores, and what `check_decision` returns — one shape, one source of truth (the **shared resolution store**).

## 4. Blocking vs async — `await_decision` and `check_decision` (D9)

Both MCP tools read the same resolution store; they are two access patterns, not two systems.

- **`await_decision(approval_id, timeout)`** — blocks until the approval reaches a terminal state or `timeout` elapses. On resolution/expiry: returns the resolution event. On timeout: returns a non-terminal answer (`state: pending|escalated`, no resolution) — the caller may re-await or switch to polling. Timeout is bounded server-side (cap TBD in implementation) so agents can't hold connections open indefinitely.
- **`check_decision(approval_id)`** — returns immediately: current state plus the resolution event if terminal. Idempotent, cheap, safe to poll.

Guarantees:

- A resolution is delivered consistently: any number of awaiters and pollers all see the identical resolution event.
- Await-then-crash loses nothing: the resolution persists; the agent re-attaches with `check_decision`.
- Ordering: the audit log's event order is the truth; notification delivery order is best-effort.

## 5. Notifications (D7)

- On **create**: push to the configured ntfy approvals topic (title, requester, deadline, channel).
- On **escalation**: push to the second ntfy topic with `priority: urgent`.
- On **resolution**: push a confirmation to the approvals topic (so the phone thread closes the loop).
- ntfy is optional (single-binary invariant, ADR-002): delivery failure is recorded as an audit event (`notify_failed`) and never blocks the approval lifecycle. Decisions happen only via `conch` — ntfy is reachability, not an action channel.

### 5.1 What is guaranteed (issue #158)

With a notifier configured, each of the four transitions that has a notification (created, escalated, resolved, expired) gets **at least one delivery attempt, and an audit row for each attempt**: `notify_sent`, or `notify_failed` with the reason. When `conchd` cannot make the attempt at all, it writes `notify_failed` with `error="not attempted: …"`. A transition is never left with only a log line. A notification can arrive twice (after a crash, below); it is never retried merely because ntfy refused it — that is a `notify_failed` row, and the deadline escalation is the backstop.

The row is the durable record that an attempt was made. Nothing else is stored: no table and no queue, so the guarantee is kept by the following rules.

| What goes wrong after the transition has committed | What `conchd` does |
|---|---|
| The approval (or its resolution) cannot be read back | Retries the read every 5 s, five times; then writes `notify_failed` with `error="not attempted: the approval could not be loaded"`. |
| The audit row cannot be written | Keeps the row in memory and retries every 5 s until it is written. The notification is not sent again. |
| The topic the notification is published on was left empty in the configuration | Writes `notify_failed` with `error="not attempted: no ntfy topic configured for this notification"`. Nothing is sent. |
| The notifier panics | That delivery is recorded as `notify_failed` with `error="the notifier panicked"`. The approval keeps its timers and `conchd` keeps running. |
| `conchd` stops between the commit and the row (crash, kill, or a retry above still pending at shutdown) | The next start finds the transition without a row and makes the attempt then. |
| The store fails at the deadline or the grace timer itself (escalate, expire, or reading the grace deadline) | The timer is re-armed for 5 s later instead of being dropped until the next restart. If the store had in fact carried the transition out and only reported failure, the retry finds it done and does what follows a commit: the notification and, for an escalation, the grace timer. |

**Finding what a stopped `conchd` left undone.** Each start appends one `approvals_started` audit row (subject `approvals`), whose detail is `notifications=on since=<id>` or `notifications=off since=<id>`. `<id>` is the last audit id that existed when the process began: everything after it belongs to that run. Before writing its row, a start reads the previous one. If that says `on` and a notifier is configured now, it reads the audit log from the previous row's `since` up to its own, and collects every `approval_created`, `approval_escalated`, `approval_resolved` and `approval_expired` in that range with no notify row for the same approval and event. Each is attempted, in log order, and gets its row. Only when every one of them has a row is the new `approvals_started` row written.

This runs before timers are armed and before the listener accepts. If it cannot finish then (the log cannot be read, a row or the start row cannot be written), `conchd` starts anyway and repeats it every 5 s until it has finished. A repeat concerns the same range, never the current run's own transitions, and does not deliver again what an earlier pass in the same process delivered; only the missing rows are retried. Because the start row carries `since`, it means the same thing written late as written at once.

Limits, stated so nobody has to discover them:

- Catch-up at start has a 10 s budget for deliveries, which also cuts short the delivery in progress, so an unreachable ntfy cannot hold up start-up for longer than that (connections made meanwhile wait; they are not refused). What is left when it is spent gets `notify_failed` with `error="not attempted: start-up time budget spent"`.
- At start, an approval that cannot be read is recorded as not attempted at once; the five retries above apply to a running `conchd`, not to catch-up.
- If notifications were on, `conchd` stopped, and it is next started with notifications **off**, what was owed is abandoned: that start writes `notifications=off`, and the log shows the transition, no notify row, and the reason.
- If a start cannot write its `approvals_started` row and `conchd` stops again before the retry succeeds, the next start reads from the older row. Should the notifier setting have differed between the two, that one run is misjudged: its transitions are not caught up (older row `off`) or are delivered late although notifications were off (older row `on`). The window is from the start until 5 s after the audit log accepts writes again, and no transition can commit while it does not.
- A database upgraded from a version without `approvals_started` rows has no starting point, so its first start catches up on nothing.
- With no notifier configured nothing is sent and no notify rows are written. "Configured" means an ntfy server is set and valid; `conchd` then has a notifier.
- An ntfy server with a topic left empty still has a notifier, and the notifications that use that topic cannot be sent: created, resolved and expired use `--ntfy-topic`, the escalation uses `--ntfy-urgent-topic`. Each is recorded as `notify_failed` with `error="not attempted: no ntfy topic configured for this notification"`, never as sent, and nothing reaches ntfy for it. `conchd` says which topic is missing once at start, at WARN, and starts all the same. An operator who sets only the approvals topic therefore has no push for an escalation, which is the backstop for a "created" notification that failed, and the audit log says so on every escalation (issue #170).
- A late "created" notification can arrive for an approval that has since been decided. The resolution notification follows it.
- A notify row can appear more than once for one attempt: a write the store carried out but reported as failed is repeated.

## 6. Audit chain

Minimum audit events per approval: `approval_created` → (`notify_sent` | `notify_failed`) → [`decision_cast` ...] → (`approval_resolved` | `approval_escalated` → ... → `approval_expired`).

Notify rows follow their transition but are not written in its transaction, so other rows can come between (§5.1), and after a crash a transition's notify row appears after the next `approvals_started` row.

The P1 success criterion (ROADMAP) asserts this exact chain end-to-end, and every approval-path PR ships a test that walks it (CLAUDE.md rule 3).

## 6a. Approvals in an archived channel (issue #1296)

An archived channel (issue #844) takes no new approvals. `request_approval` over MCP and `POST /v1/approvals` answer 409 `channel_archived`. The check runs inside `CreateApproval`'s transaction, so nothing is stored, notified or audited.

An approval already open when its channel is archived carries on unchanged:
- members can still decide it;
- it escalates and expires on its deadlines;
- `await_decision` and `check_decision` answer it;
- its notifications and audit chain are the same as in a live channel.

The agent waiting on it gets its answer. Cancelling it at archive would decide for a human, and would need a new outcome.

Runs and interventions follow the same rule: no new run or intervention in an archived channel, and the ones already going finish. Restore allows everything again.

## 6b. Administrator approvals (issue #1326)

An approval raised for an AI administrator's gated action carries the registered payload `conch.admin_action.v1` (`pkg/schema/admin_action.go`), which binds the action, its target and its canonical params to the agent that asked. Only the admin door (`POST /v1/admin/actions`, and the `submit_admin_action` MCP tool over it) may write one: the approval create routes (REST and `request_approval`) refuse that payload name, so an agent cannot forge a card the server would run. The options are the usual approve and reject pair, the approve one with id `run`. Resolving the approval runs nothing. The requester runs it once after it resolves approved, with `POST /v1/admin/actions/{id}/run` (the `run_approved_action` tool), within the run window; a second run, a run before approval and a run on a changed target are refused. The chain gains `admin_action_requested` after `approval_created` and `admin_action_ran` last. Design: [ai-administrators.md](ai-administrators.md) section 3.5.

## 6c. Gated approvals (invariant I9; issues #2287, #2672, #2949, #3151, #3162)

An approval is **ordinary** when approving it grants nothing its requester couldn't do anyway, for example an agent's `request_approval`. The §3 rule holds for it: any enabled human with the decide right in the channel decides it, the requester included.

An approval is **gated** when its resolution makes the server act with authority the requester lacks. A **gate table** links such an approval to the consequence it authorizes. Today there are three:
- `admin_actions` (§6b). Its decision permission is the catalog action's own (`operatorPermission`), not the agent's: the account-recovery actions need `act_as_members`.
- `member_link_requests` (issue #2949, permissions-v2 §3.2 point 3). A member who may not make member links asks for one; the approval is raised in the server's **link-request channel** (join setting `link_request_channel_id`; requests are off while it is unset) with the options `approve` and `refuse`. Its decision permission is `manage_members`. Naming the channel is refused with `409 decider_lacks_manage_members` while a member who may decide there lacks it (the #2307 check); a decider added later is caught by (b) below. A braked requester may ask: the approval's title and the first line of its body say who turned their invite permission off and when, so a cut-short notification still shows it. The requester's own views say that they are braked and when, never by which operator. A requester banned from the link-request channel may not ask.

  The consequence is the **claim** (`POST /v2/invites/requests/{id}/claim`): the requester, and nobody else, mints the link once, from the stored request (uses, lifetime counted from the claim, no landing channels), within seven days of the approval. The claim refuses if the request is not approved, was claimed, is past its window, the approver no longer holds `manage_members`, the requester is no longer a member or was braked after asking (including a brake lifted and set again since), invites are paused, or the requester's link allowance is full. The link is the requester's (`created_by`) and records its approver (`invites.approved_by`, `request_id`); preview and redemption re-check that the approver still holds `manage_members`, and the requester's brake closes it as it closes their other links. The code is in the claim's answer only: never in the approval, a notification, the audit log or a log line. An older conchd that reads no `approved_by` judges the link by the requester's own `make_member_links` and refuses it.

- `agent_scope_requests` (issue #3151, ADR-010 amendment of 2026-12-19 item 4). A manifest write that **widens** an agent's manifest (judged by effect: a capability, a channel or channel permission, a permission or admin setting, a tier change, a rate limit loosened or removed), by anyone but an owner or the host, is **held**: nothing is written, the write answers `202` with the request (`scope_request` in `conch.put_agent_manifest_response.v1`), and the approval is raised in the server's **agent-scope approval channel** (`PUT /v1/agents/settings`, `scope_request_channel_id`; while none is named a held write is refused `409 agent_scope_requests_off`) with the options `approve` and `refuse`. Under B5f's rule the writer is the agent's sponsor, so the request is checked against the sponsor's ceiling before it is raised (`409 delegation_exceeds_sponsor`). A write that widens and narrows at once is held whole. An owner's own widening applies directly, audited `agent_scope_applied` `direct=owner`; the host's applies directly with its `manifest_*` row as the record. A sponsor's first manifest is a widening like any other. Its decision permission is `manage_members`, and naming the channel is refused `409 decider_lacks_manage_members` as for the link-request channel. The card lists every element the write adds, the agent, its sponsor and the writer, and never a credential. **Parties.** Beyond (c) below, neither the agent's sponsor (at the request or now) nor anyone who stands behind the writer's credential ((d) below) decides it unless an owner, and no credential a requester or the sponsor stands behind decides it (`403 decision_not_permitted`). These are the gate's `parties` in the registry, read by `checkDeciderAuthorityTx`.

  The consequence is the **apply** (`POST /v1/agents/scope-requests/{id}/apply`): the requester or a holder of `manage_members` writes the stored manifest once, as the requester, audited `agent_scope_applied` with the request, the approval, the approver and the requester. The apply refuses a request that is not approved or was applied, and one whose approver no longer holds `manage_members`; it **voids** the request (`agent_scope_voided`, answered `409 agent_scope_request_stale` with the reason) when the agent is disabled (`paused`), its sponsor changed (`sponsor_changed`), its manifest changed since the request (`stale`), or the request is now above the sponsor's ceiling or would add a voice grant, which only an owner's own write gives (`over_ceiling`). Any write that applies to the agent, a narrowing included, voids its open requests at once (`stale`), and so do a reassignment and a pause, in their own transactions. The approval of a voided request stays as it is; deciding it applies nothing.

**Invariant I9: approval gates fail closed.** For every gated approval, the deciding transaction checks all of these:
- (a) The decider is an enabled human with the decide right, as in §3.
- (b) The decider holds the permission the gate names now. Their vote stops counting the moment they lose it.
- (c) The decider is not a party to the approval, unless they are an owner. The requester is a party at every gate; `agent_scope_requests` names more (above).
- (d) The decider's credential is their own, or everyone else who stands behind it could decide: who issued it, who issued the credential that one was acting with, and so on back (issue #3415). `made_with` records each step and `credentialMakersTx` (`internal/server/store/credential_chain.go`) follows it; a chain that can't be followed decides nothing. "Could decide" includes (c): a credential the requester or another party stands behind decides nothing, unless that party is an owner (issue #3162). A credential from before migration 93 records its issuer only.
- (e) Every other case is refused with `403 decision_not_permitted` and never treated as ordinary: an approval linked from a table that is not a registered gate, one linked from more than one gate table, and a gate whose permission can't be resolved.
- (f) The consequence runs once, from the stored row, after an approved resolution.

**The registry is the only place that says an approval is gated.** It lives in `internal/server/store/approval_gates.go`. A few tables refer to approvals without authorizing anything: `approval_decisions` and `approval_resolutions`. They are on a short allowlist, each with its reason. Any other table that links an approval must be a registered gate. That means a table with a foreign key to `approvals(id)`, or a column named `approval_id` or ending in `_approval_id`, with or without a foreign key. Three things enforce this:
- **The build:** `TestEveryApprovalLinkIsAGate` fails while such a table is neither registered nor allowlisted.
- **Startup:** conchd refuses to start against a schema that has one, and names the table.
- **Decision time:** a decision on an approval linked from such a table is refused and writes one `approval_gate_unregistered` audit row naming the table.

A new kind of gated approval registers its gate table in the same change that adds it, with a row in `TestGatedApprovalSelfDecisionRefused` and its own full-chain test. The approval wire shapes don't change.

**I9 holds only with authentication on.** Under `--auth off` a decision goes through `CastDecision`, which checks no decider at all, as with every other authority rule.

## 7. Explicitly out of scope (for now)

- Delegation ("decide on my behalf"), approval templates, recurring approvals — P2+ if ever, new design doc.
- Agent-cast decisions. Humans decide; agents request and observe. Revisiting this requires an ADR.
- Vetoes / weighted quorum. Quorum is a simple count of concurring decisions in P1.


The `set_channel_posting` action targets a channel by ID and stores exactly one `posting` value, `everyone` or `managers`, in `params`. Both transitions require `manage_channels` and human approval. Running the approved request writes through the channel settings route and audits the previous and new modes.
