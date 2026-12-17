# Multi-community Conch instances

- **Status:** Proposed design, 2026-12-16. Architecture research only, for epic
  [#3017](https://github.com/njdaniel/conch/issues/3017). **Not accepted. Nothing here is
  implemented or authorized.**
  - It needs, in order: an independent security review, an independent technical review,
    Nick's decisions (§5), and Nick's acceptance of the ADR.
  - Until then ADR-013's "one server is one community" stands, and no schema, protocol,
    dependency or code change follows from this document.
- **ADR text:** [ADR-024 (Proposed)](../adr/drafts/ADR-024-multi-community-instances.md),
  in its own commit, for Nick to review on its own.
- **Facts as of:** `main` at `8019e687`.
- **Author:** Fable's architect session (Claude Opus 5.5).

## 1. The ask

Nick runs six separate Conch instances and expects about ten communities. He wants:
- one instance to host several **independently administered** communities;
- **one account and one sign-in**;
- shared infrastructure;
- every community keeps its own members, owners, permissions, channels, media and data.

A plain single-community install must stay as simple as it is today. Self-hosters get the
feature without Conch Cloud.

## 2. Summary of the recommendation

**Option E, built as C** (§2.5 of the alternatives part). In short:

1. **Single mode stays the default and stays byte-identical.** Multi mode is an explicit,
   reversible host command, `conchd communities enable`.
2. **One process, one SQLite database per community.** Each community runs as an
   in-process *cell* that reuses today's store and schema unchanged. Community content is
   isolated by **which file it is in**, not by remembering a `WHERE community_id = ?` in
   every query.
3. **An instance database** holds accounts, sessions, MFA, the community registry,
   account↔member links, the invite index and the instance audit. The instance
   authenticates; the community authorizes, with today's code.
4. **Credentials carry an audience.**
   - Human sessions belong to the instance.
   - Agent, act-as, hook and setup credentials are bound to one community.
   - Nothing is valid on another instance.
5. **Instance admins have no implicit community power.** Break-glass is time-limited,
   needs fresh MFA, is written to both audit logs and is announced to the community's
   owners. The host's control over stored data is stated, not hidden.
6. **Paths carry the community:** `/c/<slug>/v1/…`, with `/c/<slug>/mcp` for MCP.
   - Root paths serve only the default community, so old clients keep working and cannot
     reach any other.
   - Invite links keep their format; the code picks the community.
7. **Media:** one LiveKit per instance by default.
   - Each community gets its own room prefix and its own sweeps.
   - A per-community LiveKit is optional.
   - One active voice connection per device; switching community never drops voice.
8. **Portability.** A community is a directory. The same directory can be exported,
   restored, imported or moved between a standalone instance, a multi-community instance
   and a Cloud cell.
   - Consolidating today's instances is an import plus **verified** account linking.
   - No silent merges, no migrated passwords or TOTP secrets, and agent tokens are rotated.

**Why not the others, in one line each:**
- **A (separate instances)** stays supported but leaves Nick with ten upgrades, ten backups
  and ten sign-ins. Sharing identity across instances contradicts "servers never trust each
  other", the accepted constraint of the 2026-12-16 sign-in-friction design.
- **B (one shared tenant-aware SQLite)** rescopes every query, name, sequence and fan-out
  the audit found server-wide. A single missed predicate is a leak.
- **D (PostgreSQL)** breaks the deployment invariant for a scale Conch does not have.

## 3. Parts

| Part | Contents |
| --- | --- |
| [1. Current-state audit](multi-community/01-audit.md) | Every one-server-one-community assumption, with `file:line`, across store, authz, REST/WS, MCP, media, notifications, files, search, audit, jobs, backup, config and all clients; related ADRs and issues; what could not be accessed |
| [2. Alternatives and recommendation](multi-community/02-alternatives.md) | A–E, comparison matrix, critique of each (including the recommended one), system diagrams, minimum viable design, path to Cloud |
| [3. Identity and permissions](multi-community/03-identity-authz.md) | Trust boundaries, roles, global vs per-community, sessions and audience-bound credentials, MFA, recovery, deletion, **trust matrix**, break-glass |
| [4. Data model and threats](multi-community/04-data-model-threats.md) | ER diagrams (instance and community), threat model T1–T19, **isolation test matrix** I-1–I-25 |
| [5. Voice and streaming](multi-community/05-media.md) | LiveKit topology, room identity and tokens, quotas, cross-community voice, native media ownership |
| [6. Clients and API](multi-community/06-clients-api.md) | API shape, switcher UX, notifications, cache keying, CLI/MCP scope, compatibility, invite links |
| [7. Migration](multi-community/07-migration.md) | In-place upgrade and rollback, consolidation with verified linking, per-community backup, restore, export and deletion |
| [8. Benchmarks and operations](multi-community/08-benchmarks-ops.md) | 1/2/6/10 communities, independent vs consolidated, on 2 vCPU / 4 GB; failure and noisy-neighbour tests; quotas and monitoring |
| [9. Roadmap and child issues](multi-community/09-roadmap.md) | Phases P0–P9 with effort ranges; 17 proposed issues, **not filed** |

## 4. What is verified and what is inferred

**Verified in code** (cited `path:line`, read on `main`):
- every statement in part 1;
- the "today" columns of parts 5 and 6.

**Inferred or proposed:**
- every design statement;
- every rating in the comparison matrix;
- every effort range.

**Not measured:** all resource and capacity statements. Part 8 is the plan to measure them.
No density or cost claim is made.

**Not accessed** (part 1 §1.13):
- Cloud issues #56, #58, #59, #61 and #72;
- one Cloud planning branch;
- the PR #2288 review thread.

Conch Cloud's documents are not public. This document refers to them only by issue number
and by what #3017 already says.

## 5. Owner decision list

Each item gives a recommendation. Items marked † reopen a locked or accepted decision.

| # | Decision | Recommendation |
| --- | --- | --- |
| D1 | **Deployment default** | Single mode by default, unchanged. Multi mode only by `conchd communities enable`, reversible while there is one community. |
| D2 † | **Database architecture** | One SQLite per community plus `instance.db` (C/E). No shared tenant-aware DB (B). No PostgreSQL, broker or actor runtime in Core (D). Reopens ADR-000's "No multi-tenancy" non-goal and D12 "Single-tenant". |
| D3 | **Addressing** | Path prefix `/c/<slug>/`. Root paths serve the default community. No header scoping. Subdomain mode deferred. |
| D4 | **Instance admin power** | On enable, the default community's owners become instance admins. Instance admins create, suspend, delete and restore communities, set quotas and disable accounts. They read and decide **nothing** inside a community unless they are members. Break-glass: 1 hour, fresh MFA, reason, both audits, owners notified, not via MCP. |
| D5 | **Community deletion and transfer** | Deletion on the owner's request or by break-glass, after a **7-day hold**, cancellable. Transfer only by the owner, or by break-glass when no owner can sign in. |
| D6 | **Who creates communities** | Instance admins only, by default. An instance setting can let any account create one. |
| D7 | **Identity** | One instance account per person or agent. Per-community member name, avatar and profile. Usernames are never shown to community members. No instance-wide user directory or search. Accept the stated cost: one stolen password reaches every community the account is in; MFA and step-up mitigate it. |
| D8 | **DMs, friends, blocks** | DMs and DM calls stay **per community** (ADR-017 unchanged inside it). No friends. Blocks per community. Instance-wide DMs: a later, separate decision. |
| D9 | **MFA, recovery, resets** | The instance sets the floor (today's `CONCHD_OPERATOR_TOTP`). A community may require more for its operators, never less. An account in more than one community can be reset only by itself or an instance admin, never by one community's operators. #2989's gates unchanged. |
| D10 | **Consolidation** | Import whole instances as communities. Link only by proof: the old password (plus TOTP if it had it), an owner-issued link code, or an old recovery code. Never by username or email. No password or TOTP secret moves into the instance. Agent tokens are rotated. 30-day claim window. The source stays untouched until the window closes. |
| D11 | **Media** | One LiveKit per instance, rooms prefixed per community, sweeps per prefix. A per-community LiveKit is optional. One active voice connection per device; a community switch never drops voice. Quotas unset until measured. |
| D12 | **Compatibility** | Additive API (`schema-change` skill; a bump only where a v1 shape cannot express it, with sign-off). Old clients see only the default community. Invite and `conch://` link formats unchanged. A machine-readable "moved" document for consolidated origins. |
| D13 | **Discovery and privacy** | No public list of communities. Unknown, suspended and not-a-member answer identically. A community may later opt in to a public join page. |
| D14 | **Step-up scope** | A step-up proof stays bound to the credential, so it covers every community where the account holds the authority. Each use is audited in that community. Alternative: a proof per community, which costs more codes for multi-community admins. |
| D15 | **Cloud coupling** | None required. Core offers a tenancy contract: a portable community directory, community-bound credentials, namespaced rooms, community-labelled metrics and a capability document. Cloud (#54, #60, #78, #79) decides its own placement. OIDC (#24) is the only identity bridge between separate instances. Federation (#758) is untouched. |
| D16 † | **ADR form** | ADR-024 **amends** ADR-013 rather than superseding it: ADR-013's model holds verbatim inside each community. It also amends ADR-000's non-goal and D12, and carries one-line amendments to ADR-001, -002, -009, -010, -012, -014, -017, -018 and -023. Roadmap line 371 changes with it. |
| D17 | **Sequencing** | Nothing before alpha.33's reliability work. The next step after acceptance is the P1 spike plus benchmark runs on an approved, isolated environment. Production consolidation only after P8. |

## 6. Review asks

- **Security reviewer:**
  - parts 3 and 4: audience binding, the reset rule, break-glass, invite index, T1–T19;
  - part 7: secret neutralization on import, the link-claim proofs, restore invalidation.
- **Technical reviewer:**
  - part 2's critique of C: cross-file consistency, the singleton audit, migrations per cell;
  - part 6's cache-keying plan;
  - part 9's effort ranges.
