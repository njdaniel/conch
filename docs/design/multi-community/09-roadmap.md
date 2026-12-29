# 9. Phased roadmap and proposed child issues

Part of [multi-community-instances.md](../multi-community-instances.md).

Revision 2 changes:
- the estimate is re-baselined (T-M9);
- A-agg becomes its own track (§2.5);
- the credential decision and the write-order table are P1 exit criteria (T-F2);
- approval-path labels are corrected (T-S4);
- issues are added for the reviews' items (T-F1).

Revision 5 (2026-12-23): P1 is done (spike report on `spike/multi-community-p1`), and Nick
decided D0, D2b and the owner-guard skew on #3017. P2 and P3 gain the requirements below,
the estimate is refined to about 41–66, and two managed-host requirements get issue sketches
(31, 32).

## 9.1 Ground rules

- No multi-community implementation before Nick decides D0 after the P1 spike, and accepts
  ADR-024 after independent security review. *(Revision 5: ADR-024 was accepted on
  2026-12-18 and D0 decided "build C" on 2026-12-23. Implementation issues are groomed after
  the P1 amendments merge.)*
- Nothing displaces alpha.33's reliability work (#2989, #2257, #2888) or the updater
  (#2895). Multi-community does not fix any sign-in bug.
- No release date.
- Estimates are worker-PR-weeks (one dispatched worker on one issue, review included), from
  surface counts, ±50 %. C's estimate is **re-baselined after P1**, which measures M1's
  blast radius.

## 9.2 Tracks and phases

| Phase | Goal | Contents | Effort | Gate |
| --- | --- | --- | --- | --- |
| **A-agg** | Multi-server aggregation (independent of D0) | Desktop background unread and notifications for every saved profile; rail badges; one inbox across profiles; a web "my servers" page | 6–10 | `ui-pass`; useful under any D0 |
| **P0** | Decision on the *architecture* | This design (revision 3), ADR-024, security and technical re-review, decisions D0–D20 (with D2b and D4b) | — | Nick + reviewers |
| **P1** | Spike (branch only) | Two in-process cells behind the router; colliding ids; shadow credentials **and** the rewrite alternative, compared on a slice (sessions, push, voice holders, owner protection); the §4.5 table implemented with crash injection (I-42); root versus `/v1/instance` routing; B-1, B-3, B-10, B-11 on the approved environment | 3–5 | **Exit criteria:** (1) the credential approach chosen, with a measured count of store paths touched (T-M1); (2) every §4.5 row passes crash injection (T-M8); (3) B-11 results for A vs C; (4) a re-baselined estimate for P2–P8. **Then Nick decides D0.** *Revision 5: done. (1) D2b = shadows (a); (2) 20 rows, 190 cases pass; (3) B-11 run; (4) ~41–66. D0 = build C (2026-12-23)* |
| **P2** | Cells | Server instantiable N times; state classified into three classes with the lint (§2.8); per-cell jobs, hubs, limiters and the approvals manager; quarantine and per-cell startup; metrics labels; SQLite caps; room prefixes | 6–10 | security review; **approval-path** (approvals manager and timer rehydration move into cells), full request → notify → resolve → audit E2E. *Revision 5 (D0):* must include **per-cell admission** (a request share and a CPU share per cell) and a **per-community share of the instance sign-in pool**; **exit check:** B-3 rerun on a quiet host passes (08 §8.5) |
| **P3** | Identity plane | `instance.db`; single resolver and shadows; pairwise links; router (auth before slug; root default; `/v1/instance/*`); session class, authority epoch and per-(credential, community) proofs; the instance auth wire family; MFA floor and community policy; audience rules for links and resets; `enable`/`disable`. *Revision 5:* shadow credentials (D2b = a) with the store changes of 03 §3.5; the §4.5 rows as amended, the repair pass (start-up and runtime) and the community-operation journal; the owner-guard write skew documented as recovered by D4b break-glass, not as an atomic guard (04 §4.5.3). *From #3420:* the listener closes the open points of the cell host's audit ([10 §10.3.8](10-p2-cells.md#1038-what-the-audit-added-3420)) before it is reachable, and the setup and recovery routes get a wider IPv6 limit ([10 §10.4.6](10-p2-cells.md#1046-as-built-3286)) | 8–14 (*rev 5:* 8–12) | **schema-change** (auth family signed off under D12); security review; **approval-path** (router and identity in front of every decide route) |
| **P4** | Lifecycle and instance admin | Create, suspend, delete, transfer; break-glass class; IA reset and disable rules; quotas; instance audit; step-up for every IA action | 4–7 | security review |
| **P5** | Clients | Web scope, switcher, cache keys, echo handling; summary stream; desktop grouping, voice across switches, path suffix, compat list; CLI/TUI `--community` and qualified approvals; MCP per community; conch-voice base path | 9–15 | `ui-pass`; compat list |
| **P6** | Media | Per-cell namespaces; safe sweeps; quotas; optional per-community LiveKit; negative E2E | 2–4 | security review |
| **P7** | Portability and ops | Per-community backup, restore, export; import hardening; claim store and claims; pending approvals at import; multi-mode ops scripts; runbook; rehearsals | 6–10 | security review; **approval-path** (membership writes; approvals expired at import) |
| **P8** | Validation | `e2e/communities` (I-1…I-53) under root, `/c/` and `/v1/instance/` for every route (285 today); benchmarks B-1…B-12; report | 5–8 | Nick reviews before any production use |
| **P9** | Consolidation | One instance at a time | ops time | Nick, per instance |

**C total (P1–P8): 43–73 worker-PR-weeks**, re-baselined after P1. *Revision 5: about
41–66* (spike report §9.6): P2 unchanged at 6–10, P3 8–12, P4–P8 unchanged; the low half
holds and nothing found pushes the top end up. **A-agg: 6–10.**
**A + A-agg + #24: 12–20** (§2.3). P2 and P3 overlap only after P1's exit criteria are met.

## 9.3 Proposed child issues

Do not file any before D0 and ADR acceptance. A-agg issues may be filed independently.
*(Revision 5: both are met. Issues 31 and 32 are filed first; the P2 and P3 issues are
groomed after the P1 amendments merge. Issue 3, the spike, is done.)*
Each issue, when filed, gets **Context, Files, Acceptance criteria, Required tests and
Blocked-by** (CLAUDE.md rule 7, `issue-writer`). The sketches below are scope only (T-F1).

**A-agg (independent):**
1. **Desktop: background unread and notifications for every saved server.** Poll or keep a
   lightweight stream per saved profile within today's credential rules. Rail badges in the
   reserved slot (`ServerRail.tsx:281`). One inbox that routes each item to its profile.
   No server change.
2. **Web: "my servers" page.** A local list of origins the browser has signed in to, each
   showing its own unread counts. Only same-origin calls are made per origin, so CSP is
   unchanged; if that proves impossible, document why and drop it.

**C (after D0):**

3. **Spike: two cells, shadow credentials vs rewrite, write-order table (P1).** As P1 above.
   No merge to `main`.
4. **Benchmark harness and runs (P1/P8).** Workload generator from `e2e/internal` and
   `e2e/voice`; B-1…B-12; provisional margins of §8.5; only on the approved environment.
5. **Server: classify process state into three classes, with a lint (P2).** Per cell,
   shared, or instance budget with fair share (§2.8). Includes the push limiter, decode and
   MCP slots, `connlog`, the MCP active map, the socket cap, login lockout and static MCP
   tokens.
6. **Server: quarantine and per-cell startup (P2).** A cell that fails to open or migrate is
   quarantined; peers start; health reported per cell; sweeps paused while any cell is not
   loaded.
7. **Server: metrics labelled by community (P2).** Opaque ids only (T19).
8. **Server: room namespace and safe sweeps (P2/P6).** Per-community prefixes including the
   default after enable; legacy shape matching; sweep only rooms absent from every cell.
9. **Schema + store: instance database, single resolver, shadow credentials (P3).** Per P1's
   chosen approach. Legacy credentials move at enable. Generation on the account.
10. **Schema + store: pairwise links and `instance_link` (P3).** Both-direction checks; no
    rebinding by repair; `external_ref` untouched.
11. **Schema: the instance auth family (P3).** `InstanceLoginResponseV1`, `AccountV1`,
    `InstanceCredentialV1`, `InstanceSessionV1`, `InstanceMeV1`, plus the additive
    `community` on decision and door-run requests. Through `schema-change`; Nick's sign-off
    under D12.
12. **Server: router (P3).** Authenticate before the slug; identical answers; root =
    default only; `/v1/instance/*`; exempt routes off under `/c/`; codes through
    `/v1/instance/codes/{code}` and non-default webhook ingest through
    `/v1/instance/hooks/{token}` (I-51); `Conch-Community` header; root decision and door
    run without `community` → `409 community_required` once two communities exist (I-26).
    Terminal shadows, never re-minted, with the terminal record in `instance.db`
    (`SHADOW_REVOCATION`) and minting after a restore only for credentials issued after
    `restore_generation_started_at` (I-46–I-48, I-50). Its listener needs the connection
    cap, with a cap per address, and the other open points of
    [10 §10.3.8](10-p2-cells.md#1038-what-the-audit-added-3420). It sets the trusted
    proxies once for the host and adds a wider IPv6 limit on setup and recovery
    ([10 §10.4.6](10-p2-cells.md#1046-as-built-3286)). Security review. **Approval-path**: it sits in
    front of every decide route.
13. **Server: session class, authority epoch, per-community proofs (P3).** Replaces
    role-change revocation. Step-up into the operator class only for credentials meeting
    ADR-012 and #2875. Proofs keyed to the restore generation. #2989 and ADR-012 gates
    preserved and tested (I-33, I-49, I-50). **Approval-path.**
14. **Server: audience rules for community-minted credentials and links (P3).** Refusal on
    instance routes; forwarded resets with a uniform answer; recheck at redemption; links
    closed when the second community is created and refused while two or more exist
    (I-28, I-29).
15. **Server: community-qualified decisions and door runs (P3).** `409 community_mismatch`
    before any write; ntfy bodies and pending items with slugs; CLI requires a community
    (I-26, I-27). **Approval-path.**
16. **Host commands: `communities enable` / `disable` (P3).** Layout, guard stub, secret
    moves and write-back, unlinked-account handling (I-40). An ADR-001 exception.
17. **Server: community lifecycle and instance administration (P4).** Create, suspend,
    delete with a hold, transfer, quotas, the instance audit, step-up for every action, and
    TOTP required for instance admins.
18. **Server: break-glass class and IA account actions (P4).** The restricted principal,
    expiry revocation, notices; IA resets and disables of authority holders (I-30, I-31).
19. **Server: instance summary stream (P5).** `/v1/instance/ws` with per-community counters
    and content-free hints; the B-7 connection budget.
20. **Web: community scope, switcher, cache keying (P5).** As part 6, shared with #3003.
21. **Desktop: grouped rail, switch without teardown, voice across switches, compat list
    (P5).**
22. **CLI/TUI and conch-voice: explicit community; qualified approvals (P5).**
23. **Push and notifications per community (P5).** Aggregated feed under `/v1/instance`;
    wake budget per (registration, community); ntfy topics per community from an
    instance-allowlisted server, with no fallback (I-36). **Approval-path** (ntfy is the
    notify step).
24. **Portability: backup, restore, export (P7).** Secrets stripped from owner exports;
    multi-link secrets never exported; epochs bumped on restore (I-37, I-38).
25. **Portability: hardened import and claims (P7).** Untrusted-input checks; claim store;
    rate limits; owner and operator claim rules; supersession; pending approvals expired
    (I-21, I-39). **Approval-path.**
26. **Ops: scripts in multi mode (P7).** `conch-backup@`, `conch-restore.sh`,
    `conch-upgrade.sh` (all-or-nothing rollback), Litestream entries, runbook (I-41).
27. **E2E: `e2e/communities` (P8).** I-1…I-53 under three route families; I-25 regression
    with the clients on the compat list.
28. **Docs: operator guide and owner disclosure (P8).** §3.10 text; enabling, importing,
    restoring, quotas.
29. **ADR amendments not carried by ADR-024** (if Nick prefers them separate): ADR-011
    (temporary mode refuses multi mode), ADR-021 (translation enablement and cost per
    community).
30. **Mobile (later):** community scope in the production app, once one exists (§1.12).
31. **Design → issue: externally managed grants (managed-host gap 1, revision 5).** The
    requirements of 03 §3.12: marked grants, freshness checked at direct sign-in, renewal,
    WebSocket reconnect and media admission, refusal when not confirmed (T35, I-52).
    Opt-in. Security review.
32. **Design → issue: full-instance restore held closed (managed-host gap 5, revision 5).**
    The requirements of 07 §7.3.1: closed until access is rechecked; restored recovery
    codes and reset and enrollment links invalidated; recovery email rechecked (T36,
    I-53). Security review.

The rest of the managed-host gaps (management automation, media limits and attribution,
usage records and quotas, a versioned export format) are deferred to a managed-host phase.
