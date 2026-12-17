# ADR-024: Optional multi-community instances

- **Status:** **Proposed.** Not accepted.
  - It takes effect only when Nick accepts it, after an independent security review and an
    independent technical review of the design.
  - Until then ADR-013 and ADR-000's single-tenancy decisions stand unchanged, and no child
    issue of #3017 starts.
  - It is a draft under `docs/adr/drafts/`. On acceptance it moves to `docs/adr/` in its own
    PR, which Nick merges.
- **Date:** 2026-12-16
- **Decider:** Nick (Tier-H)
- **Epic:** [#3017](https://github.com/njdaniel/conch/issues/3017)
- **Design:** [docs/design/multi-community-instances.md](../../design/multi-community-instances.md)
  and its parts under [docs/design/multi-community/](../../design/multi-community/). The
  owner decision list is the design's §5 (D1–D17). This ADR records the recommended reading
  of each; Nick's answers replace any he decides differently.
- **Amends** (it does not supersede; reasons under "Why amend, not supersede"):
  - [ADR-013](../ADR-013-one-community-model.md) Decision 1.
  - [ADR-000](../ADR-000-charter.md):
    - the non-goal "No multi-tenancy. One binary = one org." (line 33);
    - D12 "Single-tenant";
    - ROADMAP line 371.
  - One-line amendments to [ADR-001](../ADR-001-mcp-native-architecture.md),
    [ADR-002](../ADR-002-single-binary-sqlite.md), [ADR-009](../ADR-009-guests-and-open-joining.md),
    [ADR-010](../ADR-010-delegated-administration.md), [ADR-012](../ADR-012-optional-operator-totp.md),
    [ADR-014](../ADR-014-fixed-roles-configurable-permissions.md), [ADR-017](../ADR-017-local-direct-messages-and-calls.md),
    [ADR-018](../ADR-018-account-recovery.md) and [ADR-023](../ADR-023-server-chatbots.md).
- **Related, not changed:**
  - #24 (optional OIDC between separate instances);
  - #758 (federation; ADR-000's federation non-goal stands);
  - #2265 (Permissions V2);
  - #2257, #2989 and #2888 (persistent sign-in; their security gates are unchanged);
  - #3003 (shared frontend);
  - Conch Cloud #54, #60, #78 and #79.

## Context

Nick runs six separate Conch instances and expects about ten communities (#3017, #2989).
Each has its own upgrades, backups, TLS name, LiveKit, accounts and MFA, and every device
signs in to each. ADR-013 chose "one server is one community" for one community of people
who know each other. It never weighed hosting several communities, because ADR-000 held
single tenancy fixed. Separate instances were the isolation answer (community-model §13.8;
ADR-014's context of two servers).

New evidence since ADR-000 and ADR-013:
- the operational cost of N instances, now real (#2989, PR #2986);
- an accepted constraint that servers never trust each other (sign-in-friction §3, accepted
  2026-12-16), which rules out sharing identity *across* instances except through an
  external IdP (#24);
- an audit showing that today's store is already a complete one-community unit
  (design part 1).

The design compares five options: separate instances, one shared tenant-aware SQLite, a
SQLite per community, shared PostgreSQL, and a hybrid. It recommends a SQLite per community
inside one process, keeping separate instances first-class.

## Decision

1. **Terms.**
   - The **instance** is one `conchd` deployment and one trust domain.
   - A **community** is the boundary for membership, authorization and data.
   - ADR-013's model (one community with private channels, the member list, links, history,
     voice, `see_member_directory`) applies **inside each community, unchanged**.
2. **Single mode is the default and is unchanged.**
   - An instance has one community unless the host runs `conchd communities enable`, an
     offline host command added to ADR-001's exception list.
   - It is reversible while one community exists.
   - A fresh install shows no community concept anywhere.
3. **Storage (D2).**
   - Each community has its own SQLite database and file store, with today's schema.
   - The instance has one more SQLite database for accounts, credentials, MFA, the community
     registry, account↔member links, the invite index and the instance audit.
   - Core adds no PostgreSQL, broker or actor runtime. The deployment invariant (ADR-000 D3,
     ADR-002) is unchanged.
4. **One process, one cell per community.**
   - Each community's store, hubs, approvals manager, background jobs and limiters belong to
     it.
   - Process-wide services are an explicit, reviewed allowlist. Each takes the community as
     an argument.
5. **Authentication is the instance's; authorization is the community's.**
   - A request names its community in the path (`/c/<slug>/…`).
   - Root paths serve only the designated default community.
   - Access needs a live link from the account to a principal in that community. That
     principal then passes today's checks.
   - An unknown community, a suspended one and one the caller is not in give the same answer.
6. **Credentials carry an audience** (D9, D14).
   - Human sessions are instance-wide.
   - Agent, act-as, hook and setup credentials are bound to one community.
   - No credential is valid on another instance.
   - The gates of #2989, ADR-009 and ADR-012 (kept sign-ins, step-up, TOTP for operators)
     are unchanged.
   - An account in more than one community is reset only by itself or an instance admin.
   - The instance sets the MFA floor. A community may require more for its own operators.
7. **Roles** (D4, D5, D6).
   - **Instance admins** create, suspend, delete and restore communities, set quotas and
     disable accounts. They hold no authority inside a community they are not a member of.
   - **Break-glass** is time-limited, needs fresh MFA and a reason, is recorded in both
     audit logs and announced to the community's owners, and is not available over MCP.
   - Owner, operator, member, channel manager and agent keep ADR-010/014 semantics, evaluated
     per community. Owner protection is per community.
   - Deletion has a 7-day hold.
   - By default only instance admins create communities.
8. **Identity** (D7, D8).
   - One account per person or agent.
   - Name, avatar, profile, presence, blocks, DMs and DM calls are per community. There is no
     instance-wide directory or user search.
   - Nothing tells a community about an account's other memberships.
   - Instance-wide DMs and friends are a later decision.
9. **Media** (D11).
   - One LiveKit per instance by default, with room names, sweeps and quotas namespaced per
     community. A per-community LiveKit is optional.
   - One active voice connection per device. A community switch never ends it.
   - ADR-004, -006, -015 and -016 apply inside each community.
10. **Clients and compatibility** (D3, D12).
    - The API change is additive, through the `schema-change` skill. A bump only where a v1
      shape cannot express it, with Nick's sign-off.
    - Older clients reach only the default community.
    - Invite and `conch://` link formats are unchanged; the code selects the community.
    - CLI and MCP scope is explicit, and an ambiguous community is refused.
11. **Migration** (D10).
    - **In-place enable** keeps every existing credential working, and keeps the community
      database where it is.
    - **Importing** an instance as a community keeps its local IDs, invalidates every secret
      in the copy and links people only by proof: the old password (and TOTP), an
      owner-issued link code, or an old recovery code. It never links by username or email,
      never moves password or TOTP secrets into the instance, and rotates agent credentials.
    - Per-community backup, restore, export and deletion never touch another community.
12. **Host control is stated, not hidden.** Community isolation is an application
    guarantee. The host can read everything stored, and every community owner is told so.
13. **Cloud (D15).**
    - Core's tenancy contract: a portable community directory, community-bound credentials,
      namespaced rooms, community-labelled metrics and a capability document.
    - Conch Cloud is never required.
    - Cloud's placement, pooled workers and media layout remain Cloud's decisions (#54, #60,
      #78, #79).

## Amendments to other ADRs

| ADR | Amendment |
| --- | --- |
| ADR-000 | The non-goal "No multi-tenancy. One binary = one org." becomes "One binary = one instance. An instance hosts one community by default and, optionally, several (ADR-024). No federation." D12's "Single-tenant" is read the same way. The deployment invariant and every other locked row are unchanged. |
| ADR-001 | The exception list of offline host commands gains `communities enable/disable` and `community import/export/restore`. MCP is served per community. |
| ADR-002 | The single-writer note applies per community database. |
| ADR-009, ADR-012 | Sign-in, sessions and TOTP belong to the instance account. Window/tab scope and kept sign-ins are unchanged. MFA policy is an instance floor plus a stricter per-community option. |
| ADR-010, ADR-014 | Owner, operator, manager, the permissions document and the brakes are per community. A new instance-admin role holds no community authority. |
| ADR-013 | Decision 1 becomes: "Each community is one community with private channels. Every member of a community is listed to that community. An instance hosts one community by default." Decisions 2–9 apply per community. |
| ADR-017 | DMs and calls are within a community. "Share a channel" and the directory rule are read per community. |
| ADR-018 | Recovery is per account. Requests go to instance admins. The cross-community reset rule of Decision 6 applies. |
| ADR-023 | "One worker per trust domain" means per instance. A bot is admitted per community, with a community-bound credential. |

## Why amend, not supersede

ADR-013's decisions remain correct *within* a community: the member list, private channels,
member links, history, voice, guests off, and the hide-members setting (O1–O14). Superseding
it would reopen fourteen accepted points that this change does not touch. Only Decision 1's
first sentence, and the locked single-tenancy row it relies on, change scope from "server"
to "community".

## Consequences

- **Security surface:**
  - the identity layer;
  - audience binding;
  - the router;
  - the invite index;
  - break-glass;
  - import and link claims.

  Every implementing PR gets a `security-reviewer` pass. Slices that write membership or
  touch deciders are `approval-path` and merged by Nick.
- **A cross-community isolation suite** (`e2e/communities`, design §4.4) becomes a required
  check, with route coverage under root and `/c/` paths. All existing suites must stay green
  in single mode and against the default community.
- **Two consistency domains** (the instance and each community database) need ordered
  writes, a repair pass at start, and fail-closed reads.
- **Every new feature** must say whether it is instance-level or community-level. A
  process-wide singleton outside the allowlist fails review.
- **Upgrades** migrate each community database. A community that fails to open or migrate is
  quarantined, and the others keep serving.
- **Capacity and density** are not claimed. Benchmarks (design part 8) run only on an
  approved, isolated environment. Quotas stay unset until measured.
- **Separate instances stay first-class.** The desktop's multi-server rail and #24 continue.
  A community can be exported to its own instance at any time.

## Alternatives considered

| Option | Why not |
| --- | --- |
| A. Separate instances, a unified client, optional shared identity | Kept as a supported mode, but it does not meet the ask: N upgrades, backups and sign-ins. Shared identity across instances contradicts "servers never trust each other" unless an external IdP (#24) is added. |
| B. One process, one tenant-aware SQLite | Every query, unique name, sequence, FTS row, fan-out loop and room name is server-wide today. A single missed predicate leaks. Per-community restore and consolidation need renumbering every ID, including TOTP associated data. All communities share one writer. |
| D. Shared PostgreSQL and workers | Violates the deployment invariant if required. A second storage engine. No evidence of need at 1–10 communities. |
| Supersede ADR-013 | Reopens accepted decisions unrelated to tenancy. |
| Make multi mode the default | Changes every install for a feature most hosts do not need. Single mode must stay byte-identical. |
