# Multi-community Conch instances

- **Status:** Design for ADR-024 (`docs/adr/ADR-024-multi-community-instances.md`, moved
  there by PR #3141), accepted 2026-12-18; **revision 5** (2026-12-23) records the P1
  spike's amendments and Nick's decisions of 2026-12-23 (§6.3), pending his merge.
  Revision 4 (2026-12-16) answers the rev-3
  re-reviews: technical R3 and the R2 leftovers; the security re-review approved revision 3
  (§6.2). Revision 3 answered both rev-2
  re-reviews: technical R1–R2 plus non-blocking items, and security R1–R3 plus non-blocking
  items (§6.1). Revision 2 answered the technical review
  (CHANGES REQUESTED, T-M1–M10, T-S1–S8, T-F1–F5) and the security review (ACCEPTABLE WITH
  CHANGES, S-M1–M13, S-F1–F12) on PR #3022.
  - Architecture research for epic [#3017](https://github.com/njdaniel/conch/issues/3017).
  - **This design follows ADR-024, accepted 2026-12-18.** Nothing here is implemented yet.
    Building beyond the P1 spike still waits on ADR-024's Decision 1. *(Revision 5: Nick
    decided D0 = build C on 2026-12-23; implementation issues follow once the P1 amendments
    merge.)*
  - Until then ADR-013's "one server is one community" stands.
- **ADR text:** [ADR-024 (Accepted)](../adr/ADR-024-multi-community-instances.md),
  in its own PR (#3021).
- **Facts as of:** `main` at `8019e687`.
- **Author:** Fable's architect session (Claude Opus 5.5).

## 1. The ask

Nick runs six separate Conch instances and expects about ten communities. He wants:
- one instance hosting several independently administered communities;
- one account and one sign-in;
- shared infrastructure;
- every community keeping its own members, owners, permissions, channels, media and data.

A plain single-community install must stay as simple as today. Self-hosters get the feature
without Conch Cloud.

## 2. Summary of the recommendation (revision 2)

**What changed:**
- The *architecture* recommendation holds: if Conch builds multi-community instances, it
  builds **E as C**.
- The *build* recommendation is now **staged**, because a fair costing of option A (the
  technical review, T-M10) narrows the gap:
  - Separate instances are already well automated: upgrade-all, per-instance rollback,
    backup timers, a shared LiveKit (§1.16).
  - A + client aggregation + optional OIDC (#24) costs about **12–20 worker-PR-weeks**.
  - C costs about **43–73**, up from revision 1's 27–47, which was low.

**The recommendation:**
1. **Build A-agg now** (6–10): background unread counts and notifications for every saved
   server. It helps under any outcome, and about half of it is reused by C.
2. **Approve only C's P1 spike** (3–5). Its exit criteria:
   - the credential approach (T-M1);
   - the cross-database write-order table, proven by crash injection (T-M8);
   - a measured A-vs-C comparison at ten communities under the real unit limits (B-11);
   - a re-baselined estimate.
3. **Decide D0 after the spike:** is one account inside one trust domain worth 43–73 weeks
   against A + #24's 12–20 plus running an IdP?
   - My leaning is still C, for Nick's explicit ask.
   - A + #24 gives one *IdP* sign-in, but every device still holds N Conch credentials and
     passes N operator step-ups. That per-instance credential and code burden is the pain
     recorded in #2989 and PR #2986.
   - #24 also adds an IdP whose compromise reaches every instance.
   - I would not commit the full cost without the spike.

**C, as revised:**
1. **Single mode is the default and byte-identical.** `conchd communities enable` is
   explicit. `disable` writes current secrets back.
2. **One process, one SQLite per community**, run as an in-process cell. The store is not
   identity-free, because ten tables have foreign keys to `credentials` (§1.15). So each
   community keeps **shadow credential rows**, and `instance.db` is the **single resolver**.
3. **Accounts link to community principals by a pairwise random ref,** checked in both
   directions on every request. `external_ref` is untouched.
4. **Credentials carry an audience.**
   - Anything a community mints stays in that community.
   - Community-audience credentials are refused on every instance route.
   - Resets are forwarded to instance admins once a second community exists.
5. **Session class plus a per-(credential, community) proof** after each community's
   authority epoch. This keeps the #2989 and ADR-012 gates, and no community can revoke
   another's sessions.
6. **Instance admins:**
   - TOTP is always required, and every action needs a step-up.
   - Resetting or disabling an authority holder follows break-glass rules.
   - Break-glass is a restricted class that cannot mint, grant or decide.
7. **Routing:**
   - The router authenticates before it resolves the slug.
   - Community routes are `/c/<slug>/…`; instance routes are `/v1/instance/…`.
   - **Every existing root route stays scoped to the default community.**
   - Approval decisions and door runs carry the community, and a mismatch is refused before
     any write.
8. **Write order across the two databases** is specified operation by operation (§4.5), and
   every intermediate state fails closed.
9. **Media:** one LiveKit, a prefix per community (the default included after enable), and
   sweeps only of rooms that no cell knows.
10. **Portability:**
    - A community is a directory (the default moves into the layout at enable, with a guard
      stub for old binaries).
    - Imports are untrusted input.
    - Claim proofs live outside the community directory.
    - Exports never carry multi-community account secrets.
    - Binary rollback is all-or-nothing across the instance.

## 3. Parts

| Part | Contents |
| --- | --- |
| [1. Audit](multi-community/01-audit.md) | Every one-server assumption with `file:line`. Revision 2 adds §1.15 (identity interleaved with the store) and §1.16 (fleet tooling for separate instances). |
| [2. Alternatives](multi-community/02-alternatives.md) | A–E, cost estimates (§2.3), revised comparison (§2.4), the staged recommendation (§2.5), the C architecture with three classes of process state (§2.8) |
| [3. Identity and permissions](multi-community/03-identity-authz.md) | Shadow credentials and the single resolver, audience rules, session class and authority epoch, instance-admin rules, the break-glass class, the trust matrix |
| [4. Data model and threats](multi-community/04-data-model-threats.md) | ER diagrams; threats T1–T36; isolation rows I-1–I-53; the write-order table (§4.5), amended by the P1 spike (§4.5.1–§4.5.3) |
| [5. Voice and streaming](multi-community/05-media.md) | LiveKit topology, namespaces, safe sweeps, cross-community voice |
| [6. Clients and API](multi-community/06-clients-api.md) | Three route families, the auth wire family for D12, the summary stream, qualified approvals, compatibility |
| [7. Migration](multi-community/07-migration.md) | Layout and guard stub, enable and disable, all-or-nothing rollback, ops scripts, hardened import and claims, exports |
| [8. Benchmarks and operations](multi-community/08-benchmarks-ops.md) | B-1–B-12 with provisional margins; SQLite caps |
| [9. Roadmap and child issues](multi-community/09-roadmap.md) | A-agg; P1 with exit criteria; P2–P8 at 43–73; 30 proposed issues, not filed |
| [10. P2 cells](multi-community/10-p2-cells.md) | The cell-host contract and state machine, per-cell admission (request share, busy-time CPU share, fan-out bound), the fair-share rule with worked examples, the share key, the state classification and the quiet-host protocol for B-3; P2's decision log (#3277) |

## 4. What is verified and what is inferred

- **Verified in code:** part 1, the "today" columns of parts 5 and 6, and every citation
  added in revision 2 (marked † where re-read).
- **Inferred or proposed:** every design statement, rating and estimate.
- **Not measured:** all capacity statements.
- **Not accessed:**
  - Cloud issues #56, #58, #59, #61 and #72;
  - one Cloud planning branch;
  - the PR #2288 thread.

Cloud's documents are not public. This document cites them only by issue number and by
what #3017 says.

## 5. Owner decision list (revision 2)

† marks a decision that reopens a locked or accepted one. "Changed" or "new" marks a
revision 2 change.

| # | Decision | Recommendation |
| --- | --- | --- |
| D0 *(new)* | **Build C at all?** | Not yet. Build A-agg now and approve only C's P1 spike. Decide after the spike, using its re-baselined estimate and B-11, on this criterion: is one account inside one trust domain worth about 43–73 worker-PR-weeks against about 12–20 for A + A-agg + #24 plus an IdP? A-agg is built either way and about half of it is reused by C, so the real marginal choice is C's remaining ~40–68 against #24's 6–10 (the latter optimistic). Leaning: yes, for the stated ask. **Decided 2026-12-23 (Nick): build C.** The refined estimate is about 41–66 (spike report §9.6). P2 must include per-cell admission (a request and CPU share per cell) and a per-community share of the instance sign-in pool; P2's exit check reruns B-3 on a quiet host (08 §8.5). |
| D1 | **Deployment default** | Single mode by default, byte-identical. Multi only by `communities enable`. `disable` writes current secrets back, bumps generations, and refuses while accounts with no default-community link exist (unless explicitly dropped). *(Changed.)* |
| D2 † | **Database architecture** | One SQLite per community plus `instance.db` (C/E). No B, no PostgreSQL in Core. |
| D2b *(new)* | **Credentials in the cells** | Per-community shadow credential rows, with `instance.db` as the single resolver. Fall back to rewriting the store paths if P1 shows that shadows cost more. Decided at P1's exit. **Decided 2026-12-23 (Nick): shadow credentials, option (a)** (03 §3.5). |
| D3 | **Addressing** | `/c/<slug>/` for community routes; `/v1/instance/…` for instance routes; every existing root route default-only; authenticate before resolving the slug. Codes through `/v1/instance/codes/{code}`; non-default webhook ingest through `/v1/instance/hooks/{token}`; root hooks default-only. Subdomains deferred. *(Changed.)* |
| D4 | **Instance admin power** | Create, suspend, delete, restore, quotas, account disable. TOTP always; a step-up for every action; nothing over MCP. No community content or decisions. Resets and disables of authority holders, and disabling a community's last owner, follow break-glass rules. *(Changed.)* |
| D4b *(new)* | **Break-glass** | A restricted principal, for 1 hour: reads, moderates, and one ownership transfer. Cannot remove or ban an owner who can still sign in. No minting, granting or deciding. Expiry revokes anything it created. Both audits; owners notified. **Revision 5 (decided 2026-12-23):** also the documented recovery for the owner-guard write skew (04 §4.5.3); P3 promises no atomic guard. |
| D5 | **Deletion and transfer** | Deletion with a 7-day hold. Transfer by the owner, or by break-glass's single action. |
| D6 | **Who creates communities** | Instance admins only by default. |
| D7 | **Identity** | One account. Per-community name **asked at join**, avatar and profile. No instance directory. Accept the shared-account risk. *(Changed: no username default.)* |
| D8 | **DMs, friends, blocks** | Per community; no friends; instance-wide DMs later. |
| D9 | **MFA, sessions, resets** | Session class from the highest authority across links. Operator authority in X needs an operator-class credential meeting X's policy and a fresh per-(credential, X) proof after X's authority epoch. No cross-community revocation. Resets and enrollments by community operators are forwarded, with a uniform answer, once two communities exist. Creating the second community closes open community-issued reset and enrollment links. Step-up into the operator class only for credentials already meeting ADR-012 and #2875. A revoked shadow is terminal, recorded in `instance.db` so a restore cannot undo it. Restore and import void every proof (restore generation) and force a new sign-in in that community. #2989 gates unchanged. *(Changed.)* |
| D10 | **Consolidation** | Import as untrusted input. Claim proofs live in an instance claim store, wiped at claim or after 30 days. Proofs: old password (+TOTP), owner code, recovery code. Rate-limited, with lockout per (principal, account). Owner and operator principals need TOTP or an owner code confirmed by an instance admin. A stronger proof supersedes an owner-code claim. Every claim audited to the owners. No secret migration; agent tokens rotated; pending approvals expired at import. *(Changed.)* |
| D11 | **Media** | Shared LiveKit; a prefix per community including the default after enable; sweep only rooms absent from every cell, paused while any cell is not loaded; one voice connection per device. *(Changed.)* |
| D12 † | **Compatibility and schema** | Sign off now on a **new instance auth family**: `InstanceLoginResponseV1`, `AccountV1`, `InstanceCredentialV1`, `InstanceSessionV1`, `InstanceMeV1`. Root v1 login answers only for accounts linked to the default community. Add an additive `community` on decision and door-run requests. Once two communities exist, a root decision or door run without it gets `409 community_required`. Link formats unchanged. Older desktops behave per the exact compat list. *(Changed: no longer "purely additive".)* |
| D13 | **Discovery and privacy** | No public community list. Unauthenticated probes give identical answers. Exempt routes are off under `/c/` unless the community opts in to a public join page. *(Changed.)* |
| D14 | **Step-up scope** | **Per (credential, community)**, tied to the authority epoch. Costs multi-community admins one proof per community. *(Changed from per credential.)* |
| D15 | **Cloud coupling** | None required; a tenancy contract only; #24 is the only bridge between instances. |
| D16 † | **ADR form** | ADR-024 amends ADR-013 and ADR-000 (it does not supersede), plus one-liners to ADR-001, -002, -009, -010, -011, -012, -014, -017, -018, -021 and -023. *(Changed: adds ADR-011 and ADR-021.)* |
| D17 | **Sequencing** | After alpha.33's reliability work: A-agg, then the P1 spike on an approved environment, then D0. |
| D18 *(new)* | **Account creation** | `account_creation = via_community` by default: member links and community open sign-up may create accounts, under an instance-wide rate limit. `admins_only` is available. |
| D19 *(new)* | **Outbound endpoints** | ntfy servers and any future outbound URL come from an instance-admin allowlist. Communities choose topics only. No topics means nothing is sent, with no fallback. |
| D20 *(new)* | **Rollback granularity** | Accept that binary rollback is all-or-nothing within one instance, with no per-community canary. Canary by exporting a copy to a separate instance. |

## 6. Review response

**Technical review (T-).**

| ID | Finding | Where addressed |
| --- | --- | --- |
| T-M1 | The store is not identity-free | §1.15; shadow credentials and the single resolver in 03 §3.5; D2b; P1 exit criterion (09) |
| T-M2 | Rowid link keys | Pairwise refs checked both ways (04 §4.2); I-38 |
| T-M3 | `external_ref` | Untouched; new `instance_link` table (04 §4.2, 07 §7.1) |
| T-M4 | Auth wire shapes | 06 §6.1.1; D12 asks for sign-off on the new family now; I-43 |
| T-M5 | Root-path collisions | Instance routes under `/v1/instance/`; root stays default (06 §6.1); I-35 |
| T-M6 | Restore, rollback, layout | Layout with guard stub; all-or-nothing rollback; ops-script table (07 §7.1); D20; I-41; issue 26 |
| T-M7 | `disable` resurrects secrets; legacy tokens | Write-back and refusal (07 §7.1); single resolver (03 §3.5); I-32, I-40 |
| T-M8 | Write order across two databases | 04 §4.5 table; P1 exit criterion; I-42 |
| T-M9 | Estimate low | 43–73 (09); A + #24 costed (02 §2.3); re-baselined after P1 |
| T-M10 | A is a straw man | §1.16; 02 §2.2–2.6 rewritten; staged recommendation; D0; B-11 |
| T-S1 | Shared vs per cell | Three classes of state (02 §2.8); issue 5 |
| T-S2 | Background live updates | Instance summary stream (06 §6.2); issue 19; B-7 |
| T-S3 | SQLite resources; `instance.db` writer | Per-cell caps (08); B-10 |
| T-S4 | Approval path | P2, P3, issues 13, 15, 23, 25 labelled approval-path; pending approvals expired at import (07 §7.2) |
| T-S5 | Desktop compat claim | Corrected (06 §6.4); I-25 uses the compat-list clients |
| T-S6 | Default room sweep | Explicit default prefix; sweep only unknown rooms; paused during quarantine (05 §5.1) |
| T-S7 | Benchmark plan | Provisional margins up front; B-10, B-11, B-12 (08 §8.5) |
| T-S8 | ADR gaps | ADR-011, ADR-021, static MCP tokens, Litestream, name reservation in the ADR's amendments table and 02 §2.8 / 07 §7.1 |
| T-F1 | Issues executable cold; missing issues | 09 §9.3: template required on filing; issues 5–7, 26, 30 added |
| T-F2 | P1 exit criteria | 09 P1 |
| T-F3 | Echo header | `Conch-Community` on every response (06 §6.1); revision 5: every response that reached a community |
| T-F4 | Reference style | The ADR uses "Decision N" and "O#" consistently |
| T-F5 | ADR form fine | No change |

**Security review (S-).**

| ID | Finding | Where addressed |
| --- | --- | --- |
| S-M1 | Colliding approval and door ids | T12 (04); `community` field and `409 community_mismatch` (06 §6.1.1, §6.2); the CLI requires a community; I-26, I-27; issue 15 |
| S-M2 | Community-minted account-wide access; reset oracle | Audience rules (03 §3.5); forwarded resets with a uniform answer; I-28, I-29; issue 14 |
| S-M3 | IA silent takeover | 03 §3.8; TOTP for instance admins; I-30 |
| S-M4 | Break-glass persistence | Restricted class (03 §3.9); D4b; I-31 |
| S-M5 | Legacy tokens escape revocation | Single resolver; legacy rows become shadows (03 §3.5, 07 §7.1); I-32 |
| S-M6 | Gates with per-community roles | Session class, epoch, per-(credential, community) proofs (03 §3.6); D9, D14; I-33 |
| S-M7 | Existence probe | Authenticate first; identical answers; exempt routes off (03 §3.4); I-34 |
| S-M8 | Root `pending` meaning | Root stays default; aggregated feed under `/v1/instance`, no renewal (06 §6.1); I-35 |
| S-M9 | ntfy SSRF | Instance allowlist; topics only; no fallback (T13); D19; I-36 |
| S-M10 | Hashes in exports and claims | Claim store; owner exports stripped; multi-link secrets never exported (07); I-37 |
| S-M11 | `external_ref` and one-way links | As T-M2 and T-M3; I-38 |
| S-M12 | Claim abuse | Rate limits, owner and operator rules, supersession, audit; recovery codes kept in the claim store before invalidation (07 §7.2); I-39 |
| S-M13 | `disable` resurrects secrets | As T-M7; I-40 |
| S-F1 | Guests, open joining | Guests community-only (03 §3.2, §3.5); D18 |
| S-F2 | Untrusted import | 07 §7.2 step 1; T28 |
| S-F3 | Static MCP tokens | Default community only (02 §2.8, 06 §6.1); I-44 |
| S-F4 | Agent accounts | No instance credentials; admission per community (03 §3.7) |
| S-F5 | Push wake budget | Per (registration, community) (02 §2.8, 06 §6.2) |
| S-F6 | Default name leaks the username | Asked at join (03 §3.3); D7 |
| S-F7 | Default sweep | As T-S6 |
| S-F8 | Name phishing | Confusable checks; slug in previews (06 §6.2); T29 |
| S-F9 | Per-cell limits multiply; lockout | Instance budgets with fair share; lockout per account and address (02 §2.8); I-45 |
| S-F10 | IA step-up | Every action (03 §3.2); D4 |
| S-F11 | Account deletion by the last owner | Refused (03 §3.7) |
| S-F12 | Isolation rows | I-26–I-45 (extended in revision 3 to I-51) |

**Where I differ from the reviews:**
1. **S-M2, resets.** The fix asks that community operators never issue reset or enrollment
   links in multi mode. I keep today's behaviour while the instance has exactly one
   community. Otherwise `communities enable` alone would change operator powers, which
   breaks D1's "preserve behaviour". The uniform "forwarded" answer applies from the second
   community on, so the membership oracle is still closed.
2. **T-M10, one factual point.** Per-instance cgroup limits exist, but `add-instance.sh`
   applies them to **staging-class instances only** (`:545-546`). Production instances get a
   backup timer and no limits by default. A's OS-level noisy-neighbour isolation is
   therefore available rather than in force today. This does not change the conclusion that
   A was understated, and B-11 measures both configurations.

**Accepted in direction, but not fully closed by this text:**
- **T-M1:** the credential approach is decided by the P1 spike (D2b), not by this document.

### 6.1 Revision 3: response to the rev-2 re-reviews

| ID | Finding | Where addressed |
| --- | --- | --- |
| tech R1 = sec R2a | Revoking a shadow is undefined; lazy re-minting fails open | A revoked shadow is terminal for its (instance credential, community) pair and is never re-minted; `DELETE /c/X/v1/credentials/current` revokes only X's shadow; the instance route revokes everything (03 §3.5); §4.5 rows; T30; I-46, I-47, I-48 (operator revoke, #2875 and #2440 revocations, a disable in one community) |
| tech R2 | Code routes: 03 and 06 disagree; no URL for non-default hooks | One scheme: codes through `/v1/instance/codes/{code}`, non-default webhook ingest through `POST /v1/instance/hooks/{token}`, root code and hook routes default-only (03 §3.4, 06 §6.1, D3, ADR Decision 9); I-51 |
| sec R1 | Old clients decide colliding approvals through root | Once two communities exist, a root decision or door run without `community` gets `409 community_required` (06 §6.1.1, T12, T34, D12, ADR Decision 9); I-26 extended to the old client |
| sec R2b | Step-up into the operator class bypasses ADR-012 and #2875 | Only for credentials already meeting operator rules (not kept unless TOTP and protected storage; never a phone or push-holding bearer); otherwise sign in again; idle bounds from the step-up (03 §3.6); T31; I-49 |
| sec R2c | A restored epoch counter revives proofs | Proofs keyed to `COMMUNITY.restore_generation` in `instance.db`, bumped by every restore and import (03 §3.6, 04 §4.1, §4.5); T32; I-50 |
| sec R3 | Reset links across the switch to two communities | Creating the second community closes every open community-issued reset and enrollment link, and redemption refuses them while two or more exist (03 §3.5 rule 3, §4.5 row); T33; I-29 extended |
| sec (rec.) | Community-issued reset of an instance-admin account | Forwarded even with one community (03 §3.5 rule 3) |
| sec (non-blocking) | Break-glass bans the owners, then transfers | Break-glass cannot remove or ban an owner who can still sign in (03 §3.9, D4b) |
| sec (non-blocking) | The claim lockout locks an owner's proof | Lockout per (principal, account); the per-account budget bounds guessing (07 §7.2, D10) |
| tech (non-blocking) | 09 P0 "D1–D18" | Now "D0–D20 (with D2b and D4b)" |
| tech (non-blocking) | D0 framing | The marginal choice is C's remaining ~40–68 against #24's 6–10, flagged optimistic (02 §2.5, D0) |
| tech (non-blocking) | ADR Decision 3 and `--drop-unlinked-accounts` | Aligned in the ADR |
| tech (non-blocking) | Issue 12 not approval-path | Marked approval-path (09 §9.3) |
| tech (non-blocking) | Cite `add-instance.sh:865-873` | Added (01 §1.16) |

No disagreements in revision 3. Both reviewers accepted revision 2's two differences:
- the one-community carve-out for resets;
- the cgroup correction.

### 6.2 Revision 4: response to the rev-3 re-reviews

The security re-review of revision 3 approved it. Revision 4 fixes the technical
re-review's must-fix and both reviewers' text notes.

| ID | Finding | Where addressed |
| --- | --- | --- |
| tech R3 | A restore brings back revoked shadows: the terminal marker lives only in the community file, which the restore replaces, so a pair minted and revoked after the backup is re-minted | Both mechanisms are used, each with its own job. (1) The terminal record is `SHADOW_REVOCATION(instance_credential_id, community_id, revoked_at)` in `instance.db`, which is authoritative. The cell's `instance_credential_ref` and the shadow's `credentials.revoked_at` are a cache (03 §3.5, 04 §4.1, §4.2). (2) After a restore or import of X, the router mints shadows in X only for instance credentials issued after `COMMUNITY.restore_generation_started_at`, so every earlier credential needs a new sign-in for X. This keeps today's `InvalidateRestored` behaviour. 03's revision 3 claim that the cell marker alone did so is corrected. §4.5 rows (shadow revocation, role change, restore) write `instance.db` first; T30; I-50 extended with "issued and revoked after the backup, then restore → 401" and "issued after the backup, not revoked → 401" |
| tech R2 leftover (= sec text note) | 04 T10 "Codes go through root routes" | T10 names `/v1/instance/codes/{code}` and `/v1/instance/hooks/{token}`; root code and hook routes are default-only |
| tech R2 leftover | 04 I-8 has an A code joining A through root | I-8: refused as unknown on root; redeemed through `/v1/instance/codes/{code}`, it joins A only |
| tech (non-blocking) | 06 §6.1 "Refuses every community-audience credential" ignores the token-routed routes | The code and hook routes are the bearer-less exceptions in the instance family, with the same rate limits as the root routes (the bound agent's #80 budget, `ratelimit.go:28`) (06 §6.1) |
| tech (non-blocking) | 04 §4.2 shows no revoked state on `instance_credential_ref` | It has no state column. The shadow's `credentials.revoked_at` is the cell's cache, and `SHADOW_REVOCATION` is authoritative (04 §4.2) |
| sec (non-blocking) | One answer on `/v1/instance/hooks/{token}` | One identical answer for an unknown token, a revoked hook and a suspended or deleting community (06 §6.1, T10) |

No disagreements in revision 4.

### 6.3 Revision 5: the P1 spike and Nick's decisions of 2026-12-23

The spike (#3205, branch `spike/multi-community-p1`, not merged) built two cells behind a
router over the unmodified server and store, ran every §4.5 row under crash injection and
ran B-1, B-3, B-10 and B-11. Its report is the source for this revision. The benchmarks ran
on a shared desktop host under load, so their figures are noisy.

| Item | What changed | Where |
| --- | --- | --- |
| §4.5: `removing` | Removal and leave use a link state of their own; `suspended` means only a failed two-way check, which repair never acts on | 04 §4.2, §4.5 |
| §4.5: the instance chooses the ref | For joins (kept with the ticket) and claims (kept in the claim) | 04 §4.1, §4.5 |
| §4.5: claims repair | Redo steps 2 and 3, not "finish 3" | 04 §4.5 |
| §4.5: restore read | The outgoing file's revoked shadows are read before step 2's transaction (lock order) | 04 §4.5, §4.5.1; 07 §7.3 |
| §4.5: journal | `COMMUNITY_OP` for suspend, delete and restore | 04 §4.1, §4.5 |
| §4.5: second community | Two steps: index rows in the instance transaction, link rows by each cell | 04 §4.5 |
| §4.5: repair | TTL-gated runtime pass beside the unbounded start-up pass; fan-out bound; the one stated exception to "repair never widens access" | 04 §4.5.2 |
| §4.5: owner guard | Write skew accepted; D4b break-glass is the recovery | 04 §4.5.3, 03 §3.9, D4b |
| Routing: echo header | On every response that reached a community; refusals carry none (oracle) | 06 §6.1, 04 T2 |
| Routing: mismatch | The router suspends a link on a two-way mismatch, not only refuses | 04 §4.2 |
| D0 | Build C; P2 adds per-cell admission and a per-community sign-in pool share; B-3 rerun on a quiet host is P2's exit check | §5, 08 §8.5, 09 |
| D2b | Shadow credentials (a) | §5, 03 §3.5 |
| Estimate | ~41–66 (P3 8–12) | 09 §9.2 |
| Managed-host gap 1 | Externally managed grants marked and checked for freshness; refused when unconfirmed | 03 §3.12, T35, I-52 |
| Managed-host gap 5 (restore) | Full-instance restore held closed until rechecked; recovery codes and reset and enrollment links invalidated; recovery email rechecked | 07 §7.3.1, T36, I-53 |

Deferred to a managed-host phase: gaps 2–4 and the rest of gap 5 (#3017).
