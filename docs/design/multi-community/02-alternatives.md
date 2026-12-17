# 2. Alternatives A–E and the recommendation

Part of [multi-community-instances.md](../multi-community-instances.md).

## 2.1 Terms

| Term | Meaning |
| --- | --- |
| **Host** | The machine and the person with root on it. Controls every byte stored. |
| **Instance** | One `conchd` deployment: one origin, one data directory, one trust domain (sign-in-friction §3). |
| **Community** | The membership, authorization and data boundary. ADR-013's "one community with private channels" model, unchanged, but inside a community rather than the whole server. |
| **Account** | One person's or agent's sign-in identity on an instance. Today the principal row plays this part. |
| **Community principal** | An account's presence inside one community: its name there, role, channel memberships and manifest. Today's `principals` row. |
| **Single mode / multi mode** | An instance with exactly one community and today's layout, or an instance with the community layer enabled. |

## 2.2 The options

**A. Separate instances, a unified client and optional shared identity.**
- Today's deployment, one instance per community. The desktop server rail grows background
  unread and notifications for every profile.
- Shared identity, if any, comes from an external OIDC provider (#24). Each instance is a
  relying party and mints its own credentials.
- No server change for tenancy.

**B. One process, shared identity, one tenant-aware SQLite.**
- Add `community_id` to every community-owned table. Scope every query, index, unique key,
  FTS row, room name and socket subscription.
- Identity tables are shared in the same file.

**C. One process, a SQLite per community.**
- An instance database (`instance.db`) holds accounts, credentials, MFA, the community
  registry, account↔community-principal links and instance audit.
- Each community keeps a database with today's schema, plus a `files/` directory.
- The process runs one **in-process cell** per community: store, hubs, approvals manager
  and jobs.
- A thin front router picks the cell from the request path. Shared services are an explicit
  list: HTTP listener, LiveKit client, push sender and metrics.

**D. Shared PostgreSQL, multi-tenant workers.**
- Postgres with row-level security or a schema per tenant. Stateless API workers, plus a
  broker for fan-out.

**E. Hybrid.**
- C as the self-hosted multi-community mode, with A kept as a first-class mode.
- A community's directory is the portable unit. It moves between a standalone instance, a
  multi-community instance and a Conch Cloud isolated cell (Cloud #54).
- Shared or pooled workers (D, Cloud #78/#79) are left to Cloud, after measurement.

## 2.3 Comparison

Ratings run from ++ (best) to −− (worst). They are judgments from the audit (§1), not
measurements.

| Criterion | A | B | C | D | E (= C + A + portability) |
| --- | --- | --- | --- | --- | --- |
| **Code complexity** | ++ none server-side; client work only | −− every query, unique key, FTS row and fan-out loop rescoped (§1.2–1.5) | − new identity layer and router; existing store mostly unchanged per cell; every process singleton audited | −− new storage engine, migration, broker | − as C, plus export/import tooling |
| **Security / isolation** | ++ process + DB + key per community | −− one missed `community_id` predicate leaks; isolation is by discipline | + community content isolated by file; identity layer is the new shared surface; one LiveKit key unless split | − RLS correctness, shared pool | + as C; A available for stronger needs |
| **Performance** | + no contention | − one single writer for all communities (ADR-002:36) | + one writer per community; fan-out per cell | + scales out; more latency per hop | + as C |
| **Scaling (beyond 10)** | − N processes, N origins | − single file, single writer | ± fine to tens; hundreds need open-on-demand (Cloud hibernation, #78) | ++ | + Cloud chooses per placement |
| **Resources at 1–10** | − N × idle RSS, N × LiveKit if separate (unmeasured) | ++ one of everything | + one process; N SQLite caches and N job sets (unmeasured) | −− Postgres + broker | + as C |
| **Failure isolation** | ++ | −− a corrupt or locked DB or a bad migration stops all | + a community that fails to open or migrate is quarantined; the process is shared (panic, OOM) | ± | + as C, dedicated instance on request |
| **Operations** | −− N upgrades, backups, TLS names, sign-ins | + one of everything; per-community restore is hard | + one upgrade; per-community backup/restore/export = directory ops | −− new ops stack | + as C |
| **Migration (in place)** | ++ nothing | − rewrite every table, renumber or prefix | ++ existing `conch.db` becomes the first community's DB untouched | −− data move | ++ |
| **Consolidation** | n/a | −− renumber every ID, FTS, TOTP re-seal (`totp.go:82`) | + import a whole instance's data dir as a community; IDs stay | − ETL | + |
| **Maintainability** | + | − every future feature must remember scope | ± two layers to keep consistent | − two storage engines | ± |
| **Deployment invariant (ADR-002)** | ++ | ++ | ++ | −− required external process | ++ |
| **Cloud fit** | + matches isolated cells | − | + a community DB is the cell's unit | + matches pooled workers | ++ portable unit both ways |

## 2.4 Critique of each

- **A** is the safest and is shipping in pieces already (desktop rail, kept sign-ins,
  PR #2986). It does not meet the ask:
  - Nick still runs, upgrades and backs up up to ten instances.
  - He holds up to ten sets of credentials and MFA on every device.
  - Shared identity across instances contradicts "servers never trust each other" unless it
    is an external IdP (#24), which adds a required service for whoever wants it.
  - Its cost grows linearly. The idle cost per instance has not been measured (§8 measures it).
- **B** is the textbook SaaS answer and the wrong one here:
  - The audit found authority, directory, settings, names, sequences, fan-out and media all
    server-wide. B touches all of them in one shared file.
  - A single forgotten predicate is a cross-community leak, and the risk recurs with every
    future feature.
  - Per-community restore means row surgery.
  - Consolidating independent instances means renumbering every ID, including the TOTP
    associated data and FTS tags.
  - The single writer becomes shared by every community.
- **C** reuses the fact that today's store already *is* a one-community store. The isolation
  comes from where the files are, not from query discipline. The costs are real:
  - **Two consistency domains.** Account links in `instance.db` and principal rows in a
    community DB cannot commit atomically. SQLite WAL makes a transaction over ATTACHed
    databases atomic per file, not across files. This needs ordered writes, idempotent
    repair at startup, and fail-closed reads (a request needs both sides).
  - **Singletons.** Every process singleton must become per cell or be deliberately shared.
    A singleton missed during the refactor is a leak (WS tickets, rate limiters, the hubs,
    the approvals manager, the voice poller, translation state).
  - **Migrations run once per community.** Upgrade time grows with N, and a partial failure
    needs quarantine, not a crash.
  - **Cross-community features are harder:** instance-wide DMs, global search, a unified
    inbox.
  - **One LiveKit key** controls every community's rooms unless split (§5).
- **D** solves a scale problem Conch does not have at 1–10 communities. It violates the
  deployment invariant if required. It would fork the storage engine. Nothing in the
  evidence justifies it for self-hosting. Cloud #78 may justify pooled workers at hundreds of
  tenants, after measurement, without making Core depend on them.
- **E** keeps C's costs and adds export/import tooling. The tooling is needed anyway for
  consolidation (§7) and for per-community restore. Its risk is scope: three modes to test
  (single, multi, cell). Mitigation: they are one code path. Single mode is multi mode with
  one cell and no `instance.db`.

## 2.5 Recommendation: E, built as C, minimum first

1. **Single mode stays the default and stays identical.**
   - A fresh `conchd` creates today's `conch.db` and nothing else.
   - No community UI appears and no URL changes.
2. **Multi mode is an explicit, reversible step:** `conchd communities enable`.
   - It creates `instance.db`.
   - It registers the existing `conch.db` as the **default community**, served at today's
     root paths and at `/c/<slug>/…`.
   - It promotes that community's humans to instance accounts (§7.1).
3. **One cell per community in one process.**
   - Each cell uses today's store and schema, its own hubs, approvals manager, jobs and
     limiters, and its own `files/`.
   - Shared services are an allowlist enforced in review: listener, router, identity, LiveKit
     client, push sender, metrics registry (with a community label) and the TOTP key.
4. **Identity and authority are layered.**
   - The instance authenticates the account.
   - The community authorizes it: the request's community must hold a live, enabled link
     from the account to a community principal, which then goes through today's checks
     unchanged.
   - Instance admins hold no community authority by being instance admins (§3).
5. **Credentials carry an audience.**
   - Human sessions are instance-audience. Agent, act-as, hook and setup credentials are
     bound to one community.
   - A community-bound credential presented under another community's path is refused like
     an unknown token.
6. **Media** uses one LiveKit per instance by default.
   - Room prefixes and participant identities are namespaced per community.
   - Room sweeps are per community.
   - A per-community LiveKit key or server is optional (§5).
7. **Portability.**
   - `conchd community export/import` moves a community directory between standalone, multi
     and Cloud cell.
   - Consolidating today's instances is an import plus verified account linking (§7.2).
8. **No Postgres, broker or actor runtime in Core.** Cloud keeps its own track (#78/#79) and
   consumes the same portable unit.

```mermaid
flowchart LR
  subgraph Clients
    W[Web / PWA]:::c
    D[Desktop + conch-voice]:::c
    M[Mobile]:::c
    T[CLI / TUI]:::c
    AG[Agents via MCP]:::c
  end
  subgraph conchd["conchd (one process, one origin)"]
    R[Front router<br/>/c/slug/... · root = default community]
    I[Identity layer<br/>accounts · sessions · MFA · links · instance admin]
    subgraph Cells
      C1[Cell: community 1<br/>store · hubs · approvals · jobs]
      C2[Cell: community 2]
      CN[Cell: community N]
    end
    S[Shared allowlist<br/>LiveKit client · push · metrics · TOTP key]
  end
  IDB[(instance.db)]
  DB1[(c1/conch.db + files/)]
  DB2[(c2/conch.db + files/)]
  DBN[(cN/conch.db + files/)]
  LK[LiveKit<br/>rooms prefixed per community]
  W & D & M & T & AG --> R
  R --> I --> C1 & C2 & CN
  I --- IDB
  C1 --- DB1
  C2 --- DB2
  CN --- DBN
  C1 & C2 & CN --> S --> LK
  classDef c fill:#eef,stroke:#88a
```

```mermaid
sequenceDiagram
  participant Cl as Client
  participant R as Router
  participant I as Identity
  participant C as Cell (community X)
  Cl->>R: GET /c/x/v1/channels  (Bearer)
  R->>R: resolve slug x → community id (unknown → 404)
  R->>I: resolve bearer
  I-->>R: account a, audience = instance | community
  R->>R: audience is community ≠ x → 401 as unknown token
  R->>I: link(a, x) live and enabled?
  I-->>R: community principal p (none → 404 community)
  R->>C: request as principal p
  C->>C: today's guard + store checks, unchanged
  C-->>Cl: response (community id echoed)
```

## 2.6 Minimum viable design for 1–10 self-hosted communities

What a host needs:
1. Enable communities.
2. Create a community with an owner.
3. Invite into it.
4. Sign in once.
5. Switch communities without losing voice.
6. Get per-community unread counts.
7. Back up, restore or export one community.
8. Import an existing instance with verified linking.

Deferred:
- instance-wide DMs and friends;
- cross-community search;
- public discovery;
- per-community LiveKit servers;
- subdomain routing;
- open community creation by members;
- hibernation.

## 2.7 Path to Cloud

Cloud's direction is isolated cells (Cloud #54), with shared workers and community actors as
research (Cloud #78, #79) and tenant-safe media as Cloud #60. Core's contribution is a
**tenancy contract**, not a platform:
- a community directory that is a complete, portable unit;
- community-scoped credentials and room namespaces;
- community labels on metrics;
- a capability document that says which mode an instance runs.

A Cloud cell can be a standalone `conchd` holding one community, or a multi-community
instance holding several. Hibernation can open and close a cell's database on demand, with
cells as the unit. That is a Cloud decision, informed by §8, and Core does not require it.
Optional OIDC (#24) lets Cloud identity, or any IdP, sign accounts in to a self-hosted
instance without making Cloud a dependency. Federation (#758) is a separate question and
nothing here presumes it.
