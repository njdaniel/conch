# ADR-024: Optional multi-community instances

- **Status:** **Accepted (2026-12-18, Nick).** Nick, 2026-12-18: "I approve … the
  multi-community work"; the decision is recorded on
  [#3017](https://github.com/njdaniel/conch/issues/3017).
  - Accepting it settles the **architecture** and reopens the locked rows below. It does
    **not** by itself approve building beyond the P1 spike: that is decision 1.
  - Revision history: proposed as revision 4 (2026-12-16), revised for the independent
    technical review (CHANGES REQUESTED) and security review (ACCEPTABLE WITH CHANGES) on
    PR #3022, and again for both rev-2 re-reviews (design §6.1). Moved from
    `docs/adr/drafts/` on acceptance.
- **Amended 2026-12-23 ([#3017](https://github.com/njdaniel/conch/issues/3017)), proposed:**
  the P1 spike's results and Nick's decisions of 2026-12-23 (D0, D2b, the owner-guard skew,
  two managed-host requirements). See
  [the amendment at the end of this ADR](#amendment-2026-12-23-3017-p1-spike-results-and-decisions-proposed).
  Nothing above is edited.
- **Date:** 2026-12-16 (proposed), 2026-12-18 (accepted)
- **Decider:** Nick (Tier-H)
- **Epic:** [#3017](https://github.com/njdaniel/conch/issues/3017)
- **Design:** [docs/design/multi-community-instances.md](../design/multi-community-instances.md)
  and its parts under [docs/design/multi-community/](../design/multi-community/). The
  owner decisions are the design's §5 (D0–D20). This ADR records the recommended reading of
  each; Nick's answers replace any he decides differently. The design's §6 maps every
  review finding.
- **Amends** (it does not supersede; reasons below):
  - [ADR-013](ADR-013-one-community-model.md) Decision 1.
  - [ADR-000](ADR-000-charter.md):
    - the non-goal "No multi-tenancy. One binary = one org." (line 33);
    - D12 "Single-tenant";
    - ROADMAP line 371.
  - One-line amendments to [ADR-001](ADR-001-mcp-native-architecture.md),
    [ADR-002](ADR-002-single-binary-sqlite.md), [ADR-009](ADR-009-guests-and-open-joining.md),
    [ADR-010](ADR-010-delegated-administration.md), [ADR-011](ADR-011-temporary-servers.md),
    [ADR-012](ADR-012-optional-operator-totp.md), [ADR-014](ADR-014-fixed-roles-configurable-permissions.md),
    [ADR-017](ADR-017-local-direct-messages-and-calls.md), [ADR-018](ADR-018-account-recovery.md),
    [ADR-021](ADR-021-optional-translation-providers.md) and [ADR-023](ADR-023-server-chatbots.md).
- **Related, not changed:**
  - #24 (optional OIDC between separate instances);
  - #758 (federation; the non-goal stands);
  - #2265 (Permissions V2);
  - #2257, #2989 and #2888 (their gates are kept, Decision 7);
  - #3003 (shared frontend);
  - Conch Cloud #54, #60, #78 and #79.

## Context

Nick runs six separate Conch instances and expects about ten communities (#3017, #2989).
ADR-013 chose "one server is one community". It never weighed hosting several communities,
because ADR-000 held single tenancy fixed. Separate instances were the isolation answer.

Separate instances are already well automated. One upgrade command covers every instance,
with per-instance pre-upgrade backups and rollback. Each instance has a backup timer, and all
of them share one LiveKit (design §1.16). What they still cost is a Conch credential, a kept
sign-in, an MFA enrolment and an operator step-up per instance on every device, plus missing
client aggregation. The accepted sign-in-friction design (PR #2986) holds that servers never
trust each other. Shared identity across instances is therefore possible only through an
external IdP (#24), which then becomes a shared trust anchor.

The design costs the options honestly:
- client aggregation plus OIDC on separate instances (A + #24): about 12–20 worker-PR-weeks,
  plus running an IdP;
- one process with a SQLite per community (C): about 43–73, to be re-baselined by a spike.

The audit also shows that today's store holds identity as well as community data. Ten
tables reference credentials, owner protection counts live credentials, and sign-in gates
branch on role. Any multi-community design must handle that explicitly.

## Decision

1. **Build gate (D0, D17).**
   - The architecture below is the one Conch uses if it builds multi-community instances.
   - Client aggregation across separate servers is built first; it is useful in every case.
   - Only C's P1 spike may follow acceptance. Its exit criteria:
     - the credential approach in the cells;
     - the cross-database write-order table, passing crash injection;
     - a measured comparison of separate instances against cells at ten communities;
     - a re-baselined estimate.
   - Nick then decides whether to build.
2. **Terms.**
   - The **instance** is one `conchd` deployment and one trust domain.
   - A **community** is the boundary for membership, authorization and data.
   - ADR-013's model applies **inside each community, unchanged**.
3. **Single mode is the default and byte-identical** (D1).
   - `conchd communities enable` is an explicit, offline host command, added to ADR-001's
     exception list.
   - `communities disable` writes current secrets back and bumps generations, so no
     superseded secret returns. It refuses while accounts exist that only the instance knows,
     unless the host passes `--drop-unlinked-accounts`, which deletes them, audited.
4. **Storage** (D2, D2b, D20).
   - **One SQLite database and file store per community,** with today's schema plus small
     identity side tables (links, shadow credentials, authority epochs).
   - **One instance database** for accounts, the single credential resolver, MFA, the
     registry, links, the code index, the claim store and the instance audit.
   - **Layout:** `enable` moves the default community into the same layout and leaves a
     guard database that older binaries refuse to open.
   - No PostgreSQL, broker or actor runtime in Core. The deployment invariant is unchanged.
   - Binary rollback is all-or-nothing within an instance. A per-community canary uses an
     exported copy on a separate instance.
5. **Cells.**
   - One in-process cell per community.
   - Process state is classified as per cell, shared and stateless, or an instance budget
     with per-community fair share, enforced by a lint.
6. **Identity and links** (D2b, D7).
   - Every bearer is resolved in the instance database.
   - Each community keeps a **shadow credential row** per instance credential used in it, so
     existing foreign keys and queries hold. If the spike shows rewriting those paths is
     cheaper, Nick decides D2b.
   - **A revoked shadow is terminal** for its (instance credential, community) pair. It is
     never re-minted by the router or the repair pass, and re-entry needs a new sign-in.
     The terminal record is kept in the instance database, so a restore or import of the
     community, which replaces its file, cannot undo it. After a restore or import, only
     instance credentials issued after it can enter that community. Every earlier one needs a
     new sign-in there, as a restore requires today.
   - Signing out of the current credential under `/c/X/` revokes only X's shadow. The
     instance route revokes the credential everywhere.
   - Accounts link to community principals by a **pairwise random reference** stored on both
     sides and checked in both directions on every request. A link is never rebound from
     community data. `principals.external_ref` keeps its integration meaning.
   - The member name is asked at join.
7. **Credentials, sessions and gates** (D9, D14).
   - Credentials carry an audience: the instance, or one community.
   - Anything community authority mints stays in that community: sign-in and device links,
     act-as, agent, hook, setup and guest credentials.
   - Community-audience credentials are refused on every instance route.
   - Once a second community exists, community operators' reset and enrollment requests are
     forwarded to instance admins, with a uniform answer.
   - Creating the second community closes every open community-issued reset and enrollment
     link, and redemption refuses them while two or more communities exist.
   - A community-issued reset or enrollment of an instance-admin account is always
     forwarded.
   - A session's class follows the highest authority across its account's links.
   - Operator or owner authority in a community needs an operator-class credential meeting
     that community's policy, plus a fresh proof bound to (credential, community) made
     after the community's authority epoch.
   - Stepping up into the operator class is allowed only for a credential that already meets
     operator rules: not kept without TOTP and protected storage, and never a phone or
     push-holding bearer (#2875). Otherwise the person signs in again.
   - Every restore or import of a community voids every proof for it. Proofs are keyed to a
     restore generation held in the instance database, not to counters in the restored file.
   - No community revokes an instance credential.
   - The gates of #2989, ADR-009 and ADR-012 are unchanged in effect.
   - The instance sets the MFA floor, and a community may require more.
8. **Instance administration and break-glass** (D4, D4b, D5, D6).
   - Instance admins always need TOTP and step up for every action, never over MCP.
   - They hold no community authority.
   - Resetting or disabling an account that holds authority anywhere, and disabling a
     community's last owner, follow break-glass rules: fresh MFA, a reason, both audits,
     owners and the account notified.
   - Break-glass is a restricted, one-hour principal. It may read, moderate (but not remove
     or ban an owner who can still sign in) and transfer ownership once. It cannot mint credentials, links or invites, grant roles, change
     policy or decide approvals. Expiry revokes anything it created.
   - Deletion has a 7-day hold. Only instance admins create communities by default.
   - The instance setting `account_creation` (D18) decides whether community links and open
     sign-up may create accounts.
9. **Routing and approvals** (D3, D13).
   - The router authenticates before it resolves a community.
   - Community routes are `/c/<slug>/…`; instance routes are `/v1/instance/…`.
   - **Every existing root route stays scoped to the default community.**
   - Unknown, suspended and non-member communities answer identically, as do unauthenticated
     probes. Exempt routes are off under `/c/` unless a community opts in to a public join
     page.
   - Codes (invites, sign-in links, setup) are redeemed through `/v1/instance/codes/{code}`.
     Webhook ingest for non-default communities goes through `/v1/instance/hooks/{token}`.
     Root code and hook routes stay default-only.
   - Approval decisions and door runs name their community. The server refuses a mismatch
     before any write. Once two communities exist, a root decision or door run that names
     none gets `409 community_required`, so an old client never falls through to the
     default community.
   - Every response carries `Conch-Community`.
10. **Consistency.** Every operation that writes both databases follows the design's
    write-order table (§4.5): access is removed on the instance first and granted there
    last. Every intermediate state fails closed. Repair never widens access.
11. **Media** (D11).
    - One LiveKit per instance by default, with a room prefix per community, the default
      included after enable.
    - Sweeps touch only rooms that no cell knows, and pause while any cell is not loaded.
    - A per-community LiveKit is optional.
    - One active voice connection per device.
12. **Clients and schema** (D12).
    - Nick signs off now on a new instance auth family of shapes
      (`InstanceLoginResponseV1`, `AccountV1`, `InstanceCredentialV1`, `InstanceSessionV1`,
      `InstanceMeV1`). These are new shapes, not mutations of v1 ones. Root v1 sign-in
      answers only for accounts linked to the default community.
    - Additive `community` fields on decision and door-run requests.
    - Invite and `conch://` link formats are unchanged.
    - CLI and MCP scope is explicit, and decisions always name a community.
13. **Outbound endpoints** (D19). ntfy servers and future outbound URLs come from an
    instance-admin allowlist. A community chooses only topics. No topics means nothing is
    sent.
14. **Migration and portability** (D10).
    - **Import** treats its input as untrusted, keeps local ids and neutralizes every secret.
      It holds claim proofs only in the instance claim store, wiped at claim or after 30
      days.
    - **Linking** is only by proof: the old password (and TOTP), an owner code, or a recovery
      code. Claims are rate-limited, with lockout per (principal, account). Owner and operator principals need their TOTP or an
      owner code confirmed by an instance admin. A stronger proof supersedes an owner-code
      claim. Every claim is audited to the owners.
    - Agent tokens are rotated, and pending approvals are expired at import.
    - **Exports** started by an owner strip every secret. No export carries the secrets of an
      account with another live link.
    - Per-community backup, restore, export and deletion never touch another community.
15. **Host control is stated, not hidden.** Community isolation is an application guarantee,
    and every owner is told what the host can do.
16. **Cloud** (D15). Core offers a tenancy contract only: a portable community directory,
    community-bound credentials, namespaced rooms, community-labelled metrics and a
    capability document. Conch Cloud is never required.

## Amendments to other ADRs

| ADR | Amendment |
| --- | --- |
| ADR-000 | "No multi-tenancy. One binary = one org." becomes "One binary = one instance. An instance hosts one community by default and, optionally, several (ADR-024). No federation." D12's "Single-tenant" is read the same way. The other locked rows are unchanged. |
| ADR-001 | Offline host commands gain `communities enable/disable` and `community import/export/restore`. MCP is served per community. Static MCP tokens are honoured only in the default community. |
| ADR-002 | The single-writer note applies per community database. The instance database's write load is measured before any capacity claim. Optional Litestream covers each database. |
| ADR-009, ADR-012 | Sign-in belongs to the instance account. Window/tab scope and kept sign-ins are unchanged. The operator session class follows Decision 7. MFA is an instance floor plus a stricter community option. Open sign-up creates accounts only as `account_creation` allows. Guests are community-only. |
| ADR-010, ADR-014 | Owner, operator, manager, the permissions document and brakes are per community. Owner protection counts owners with a live link and credential. A new instance-admin role holds no community authority (Decision 8). |
| ADR-011 | Temporary mode is instance-wide, and `communities enable` is refused in temporary mode. |
| ADR-013 | Decision 1 becomes: "Each community is one community with private channels; every member of a community is listed to that community. An instance hosts one community by default." Decisions 2 to 9 apply per community. |
| ADR-017 | DMs and calls are within a community. Contact rules are read per community. |
| ADR-018 | Recovery is per account. Requests go to instance admins. Decision 7's forwarding rule and Decision 8's break-glass rule apply to resets. |
| ADR-021 | The translation provider stays instance configuration. Enablement and cost attribution are per community. |
| ADR-023 | "One worker per trust domain" means per instance. A bot is admitted per community with a community-bound credential. |

> **Amended 2026-12-28 (#3161, #3170).** The browser scope in the ADR-009 and ADR-012 row follows [ADR-012](ADR-012-optional-operator-totp.md)'s “Operators sign in like members” amendment. Operator browser sign-ins can outlast the tab on `optional` servers, including when an authenticator code is used. On `required` servers they stay tab-scoped.

## Why amend, not supersede

ADR-013's decisions remain correct *within* a community: the member list, private
channels, member links, history, voice, guests off, and O1–O14. Superseding it would reopen
fourteen accepted points that this change does not touch. Only Decision 1's first sentence,
and the locked row it relies on, change scope from server to community.

## Consequences

- **Security surface:** the identity plane, the router, audience rules, shadow
  credentials, links, the code index, break-glass, import and claims.
  - Every implementing PR gets a `security-reviewer` pass.
  - Slices that move the approvals manager, put the router in front of decide routes,
    change notification delivery, or write membership are `approval-path`. They run the full
    request → notify → resolve → audit E2E and are merged by Nick.
- **The `e2e/communities` isolation suite** (design §4.4, I-1 to I-51) becomes required, with
  route coverage under root, `/c/` and `/v1/instance/`. Existing suites stay green against
  the default community, with the clients on the current compatibility list.
- **Cost:** about 43–73 worker-PR-weeks after the spike, re-baselined by it. Client
  aggregation, about 6–10, comes first. Because aggregation is built under either outcome,
  the real marginal choice at Decision 1 is C's remaining ~40–68 against #24's 6–10.
- **Rollback:** within one instance, rollback is all-or-nothing, with no per-community
  canary.
- **New features** must say whether they are instance-level or community-level. Unclassified
  process state fails review.
- **Capacity and density** are not claimed. Benchmarks run only on an approved, isolated
  environment, against provisional margins set before the runs.
- **Separate instances stay first-class.** A community can always be exported to its own
  instance.

## Alternatives considered

| Option | Assessment |
| --- | --- |
| A. Separate instances with client aggregation, plus optional OIDC (#24) | **The strongest alternative, and kept first-class.** It is mostly automated already, keeps process isolation and per-community canary and rollback, and costs about 12–20 worker-PR-weeks plus an IdP. It does not give one Conch credential and one step-up domain per device, and the IdP becomes a shared trust anchor. Decision 1 makes the choice between A and C an explicit owner decision after the spike. |
| B. One process, one tenant-aware SQLite | Every query, name, sequence, FTS row, fan-out loop and room name is server-wide today. A single missed predicate leaks. Per-community restore and consolidation need renumbering. The single writer is shared. |
| D. Shared PostgreSQL and workers | Violates the deployment invariant if required, and adds a second storage engine. No evidence of need at 1–10 communities. |
| Supersede ADR-013 | Reopens accepted decisions unrelated to tenancy. |
| Make multi mode the default | Changes every install for a feature most hosts do not need. |

## Amendment 2026-12-23 (#3017): P1 spike results and decisions (Proposed)

- **Status:** Proposed. **It is accepted only when Nick merges the PR that adds it; that
  merge is the acceptance.** The decisions it records (items 3 to 6) are Nick's, made on
  #3017 on 2026-12-23; the text is his to accept or edit.
- **Date:** 2026-12-23
- **Decider:** Nick (Tier-H)
- **Issue:** [#3017](https://github.com/njdaniel/conch/issues/3017); spike #3205 and
  benchmarks #3206, on the branch `spike/multi-community-p1` (not merged).
- **Design:** revision 5 of the design, [§6.3](../design/multi-community-instances.md), with
  [04 §4.2, §4.5–§4.5.3](../design/multi-community/04-data-model-threats.md),
  [03 §3.5, §3.9, §3.12](../design/multi-community/03-identity-authz.md),
  [06 §6.1](../design/multi-community/06-clients-api.md),
  [07 §7.3.1](../design/multi-community/07-migration.md),
  [08 §8.5](../design/multi-community/08-benchmarks-ops.md) and
  [09 §9.2](../design/multi-community/09-roadmap.md).
- **Settles:** Decision 1 (build: yes) and Decision 6's open choice (D2b).
- **Narrows:**
  - Decision 9's last line ("Every response carries `Conch-Community`");
  - Decision 10's "Repair never widens access", which gains one stated exception (item 1).
- **Stands unchanged:** Decisions 2–5, 7, 8 and 11–16, except as items below add to them.

### Context

P1 built two in-process cells behind a router over the unmodified server and store. It
compared shadow credentials with the store rewrite on a slice, ran every row of the design's
write-order table under crash injection (20 rows, 95 crash points, 190 cases, all passing),
and ran benchmarks B-1, B-3, B-10 and B-11. The benchmarks ran on a shared desktop host
under heavy unrelated load, one run per configuration, so their figures are noisy. Nick
decided the open questions on 2026-12-23.

### Decision

1. **The write order (Decision 10)** holds as measured, and the design's table gains the
   eight amendments the spike found (04 §4.5):
   - `removing` is a link state distinct from `suspended`;
   - the instance chooses the link ref, for joins and claims;
   - claims repair by redoing steps 2 and 3;
   - restore reads the outgoing file before step 2's transaction;
   - a journal for suspend, delete and restore;
   - the second-community row is two steps;
   - TTL-gated runtime repair beside the unbounded start-up pass;
   - the owner-guard write skew is handed to break-glass (item 5).

   Its one stated exception: repair finishes a grant whose proof is already committed (a
   join the cell committed, a proved claim). A cell transaction may read the instance
   database; it never writes it, and an instance transaction never calls into a cell.
2. **Routing (Decision 9)** holds as written, with two changes:
   - `Conch-Community` is on **every response that reached a community**. A refusal given
     before one was reached carries none, because a refusal that names a community is an
     existence oracle;
   - the router **suspends** a link on a two-way mismatch, not only refuses the request.
3. **D0 (Decision 1): build multi-community (C).**
   - The first build phase (P2) must include **per-cell admission** (a request share and a
     CPU share per cell) and a **per-community share of the instance sign-in pool**. C failed
     the noisy-neighbour benchmark B-3 without them.
   - P2's exit check includes **B-3 rerun on a quiet host**.
   - The refined estimate is about **41–66 worker-PR-weeks** (spike report §9.6), replacing
     the Consequences' 43–73.
4. **D2b (Decision 6): shadow credentials, option (a).** A sign-in is copied into each
   community it is used in. The spike measured about 4–6 store functions changed, against 72
   functions and 10 table rebuilds for the rewrite, and all 13 cross-database operations
   survived crash injection. The rewrite is not carried forward.
5. **The owner-guard write skew is accepted (Decision 8).** The guard against leaving a
   community with no owner who can sign in reads the instance inside the cell transaction,
   so a concurrent instance-side disable can defeat it. **D4b break-glass** (the one
   ownership transfer) is the documented recovery. P3 says so instead of promising an atomic
   guard.
6. **Two managed-host requirements join the design before the build (Decision 16).** Both
   are design requirements; their mechanisms are for the implementing issues.
   - **Externally managed grants.** Opt-in. A grant made on an external manager's
     instruction is marked. Its freshness is checked at direct sign-in, credential renewal,
     WebSocket reconnect and media admission, and new access under it is refused when
     freshness cannot be confirmed, including when the manager is unreachable. Grants issued
     in the instance are unaffected.
   - **Full-instance restore.** The restored instance is held closed until access is
     rechecked (roles, grants, invitations, sign-in factors, enrollment settings). Restored
     recovery codes and reset and enrollment links are invalidated, and a restored recovery
     email is rechecked before it is used.
   - The other managed-host gaps raised on #3017 (management automation, media limits and
     attribution, usage records and quotas, the rest of portability) are deferred to a
     managed-host phase.

### Consequences

- The P2 and P3 implementation issues are groomed after this merges, with items 1, 3 and 5
  in their acceptance criteria. Separate issues carry item 6.
- The isolation suite gains I-52 and I-53 (threats T35 and T36); the required range becomes
  I-1 to I-53.
- B-3's margin is unchanged. If the quiet-host rerun still fails with per-cell admission in
  place, that is a finding for Nick before P3, not a margin to move.
- Unchanged: the deployment invariant, single mode as the byte-identical default, the build
  staying off on every existing server until `communities enable`, and the approval-path and
  security-review rules of the Consequences above.
