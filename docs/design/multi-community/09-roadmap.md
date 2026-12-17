# 9. Phased roadmap and proposed child issues

Part of [multi-community-instances.md](../multi-community-instances.md).

## 9.1 Ground rules

- Nothing starts before Nick accepts ADR-024 and an independent security review passes.
- Nothing displaces alpha.33's reliability work (#2989 and its children, #2257, #2888) or
  the updater (#2895).
- Multi-community is not a fix for any sign-in bug.
- There is no release date.

**Effort ranges** are rough. They are counted in worker-PR-weeks (one dispatched worker on
one issue, review included) and come from the audit's surface counts, not from
measurement. Treat them as ±50 %.

## 9.2 Phases

| Phase | Goal | Contents | Effort | Gate |
| --- | --- | --- | --- | --- |
| **P0** | Decision | This design, ADR-024, security review, Nick's decisions (§ owner list) | done when accepted | Nick + security-reviewer |
| **P1** | Prototype (no production code paths) | A branch-only spike: the router, an identity layer stub, two cells in one process, colliding IDs; I-1, I-3, I-6 and I-11 runnable; B-1 and B-3 on the approved env | 2–4 | Nick approves the environment and the spike's findings |
| **P2** | Cells | Refactor `Server` so one process can host N cells; singleton audit and allowlist; per-cell jobs, hubs, limiters, approvals manager; room prefix per cell; metrics label. Single mode stays byte-identical (I-25) | 4–8 | security review |
| **P3** | Identity plane | `instance.db`, accounts, audience-bound credentials, `enable`/`disable`, link resolution, `/v1/me/communities`, `/v1/instance`; MFA floor and stricter community policy; the reset rule (§3.6) | 4–7 | **schema-change** (Nick sign-off where a bump); security review; approval-path for anything touching deciders |
| **P4** | Community lifecycle | Create, suspend, delete (hold), transfer, break-glass, instance admin page, quotas, instance audit | 3–5 | security review |
| **P5** | Clients | Web community scope and switcher (#3003 shared UI), cache keying, notifications per community, desktop rail grouping and voice across switches, path-suffix acceptance, CLI `--community`, MCP per community, conch-voice base path | 5–9 | `ui-pass`; desktop compat list |
| **P6** | Media | Per-cell room namespace in place; quotas; optional per-community LiveKit; negative E2E | 2–3 | security review |
| **P7** | Portability | Per-community backup, restore, export, import, link claims; runbook; rehearsals (§8.6) | 4–6 | security review; approval-path (membership-writing) |
| **P8** | Validation | `e2e/communities` full matrix (§4.4) in CI; benchmarks B-1…B-9 on the approved env; report | 3–5 | Nick reviews results before any production use |
| **P9** | Nick's consolidation | One instance at a time, after P8 | ops time | Nick, per instance |

**Total:** roughly 27–47 worker-PR-weeks of implementation after P0, plus review. P2 and P3
can overlap. P5 depends on P3's wire shapes. P7 depends on P3 and P4.

## 9.3 Proposed child issues

Do not file these until ADR-024 is accepted. Each is drafted to the issue template in
`issue-writer` style when filed.

1. **Spike: two in-process cells behind a router (P1).** A branch-only prototype that
   instantiates today's server twice in one process, behind a path router with a stub
   identity layer. It seeds colliding ids and names, and runs I-1, I-3, I-6 and I-11 against
   it. It lists every process singleton found and whether the spike made it per cell.
   Output: findings for the ADR, and no merge to `main`.
2. **Benchmark harness and baseline run (P1/P8).** A scripted workload generator from
   `e2e/internal` and `e2e/voice`, the matrix of §8.3, and B-1/B-3 first. The run happens
   only on the approved isolated environment. Report with blanks where not run.
3. **Server: process singletons become per cell (P2).** Make hubs, the approvals manager,
   sweepers, the voice poller, ticket store, rate limiters, translation state and server
   settings belong to a cell. Define the shared allowlist, and add a vet/lint rule that
   fails on new package-level mutable state outside it. Single-mode e2e suites unchanged.
4. **Server: room namespace and media sweeps per cell (P2/P6).** Use a per-community room
   prefix (the default keeps `conch-`), exact-prefix matching in the poller, the orphan
   sweep and restore, and a community claim in tokens. Adds tests for prefix collisions.
5. **Schema + store: instance database and accounts (P3).** Covers `instance.db`, accounts,
   credentials with an audience, membership links, the invite index and the instance audit,
   plus the repair pass. Uses the `schema-change` skill. Security review.
6. **Server: router and audience-bound authentication (P3).** Adds `/c/<slug>/` routing,
   root = default community, the link check per request, fail-closed answers identical to a
   ghost, and `/v1/me/communities` and `/v1/instance`. Security review. MCP at
   `/c/<slug>/mcp`.
7. **Host commands: `communities enable` / `disable` (P3).** The in-place upgrade and its
   rollback (§7.1), legacy credentials kept, and an ADR-001 exception noted. A rehearsal
   test on a fixture DB.
8. **Server: MFA floor, community MFA policy and the multi-community reset rule (P3).** ADR-012
   and ADR-018 amendments by reference. Security review. #2989's gates unchanged and tested.
9. **Server: community lifecycle and instance administration (P4).** Create, suspend,
   delete with a hold, transfer, break-glass (audited in both logs, owners notified), quotas
   and the instance audit export. REST first (ADR-001). An MCP door for instance actions is
   out of scope.
10. **Web: community scope, switcher and cache keying (P5).** A community scope provider,
    hash routes `#/k/<slug>/…`, keyed caches and drafts, per-community unread, notification
    preferences, an invite join flow for signed-in users, and a lint against unkeyed module
    maps. Shared with #3003.
11. **Desktop: grouped rail, community switch without teardown, voice across switches (P5).**
    Accept `/c/<slug>` in addresses, add "Join community" for invites to a known server, roll
    unread up per server, and update the compat list.
12. **CLI/TUI and conch-voice: explicit community (P5).** Adds `--community` and
    `CONCH_COMMUNITY`, refusal when the community is ambiguous, a TUI picker, MCP config
    entries per community, and the voice base path.
13. **Push and notifications per community (P5).** An aggregated pending feed tagged by
    community, content-free wakes, per-community ntfy topics, and recovery requests to the
    instance topic.
14. **Portability: per-community backup, restore, export (P7).** Commands, scripts, a
    restore into a populated instance, and secret handling as in §7.3. Approval-path where
    membership is written.
15. **Portability: import and verified link claims (P7).** Import from an archive, secrets
    neutralized, unlinked principals, the three proof methods, the claim window, agent
    re-admission, and a runbook. Approval-path; security review.
16. **E2E: `e2e/communities` isolation matrix (P8).** The rows of §4.4 with route coverage
    under both root and `/c/` paths, run in CI. Plus I-25 regression across existing suites.
17. **Docs: operator guide and community-owner disclosure (P8).** Enabling, creating,
    importing, restoring, quotas, what instance admins and hosts can see (§3.9).

ADR amendments that P3–P7 rely on (ADR-010, -012, -014, -017, -018 one-liners) are carried
by ADR-024 itself (§ADR "Amends"), so no separate ADR issues are needed unless Nick wants
them split.
