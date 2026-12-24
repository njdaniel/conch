# 2. Alternatives A–E and the recommendation

Part of [multi-community-instances.md](../multi-community-instances.md). Revision 2
(2026-12-16) replaces revision 1's treatment of option A, which the technical review
rightly called a straw man (T-M10). It corrects C's costs (T-M1, T-M6, T-M9, S1, S3) and
restates the recommendation (§2.5).

## 2.1 Terms

| Term | Meaning |
| --- | --- |
| **Host** | The machine and the person with root on it. Controls every byte stored. |
| **Instance** | One `conchd` deployment: one origin, one data directory, one trust domain (sign-in-friction §3). |
| **Community** | The membership, authorization and data boundary. ADR-013's model (one community with private channels) unchanged, but inside a community rather than the whole server. |
| **Account** | One person's or agent's sign-in identity on an instance. |
| **Community principal** | An account's presence inside one community: name, role, channel memberships, manifest. Today's `principals` row. |
| **Single mode / multi mode** | An instance with exactly one community and today's layout, or one with the community layer enabled. |

## 2.2 The options

**A. Separate instances, a unified client and optional shared identity.**
- Today's fleet (§1.16): one `conchd@` per community, one upgrade command for all, a
  per-instance rollback and a nightly backup timer per instance, one shared LiveKit with a
  key and room prefix per instance, and cgroup limits where set.
- Plus client aggregation: background unread counts and notifications for every saved
  server, and one place to see them.
- Plus, optionally, #24: each instance becomes an OIDC relying party on an IdP the host
  chooses. Sign-in is then one IdP session, and each instance still mints its own
  credentials. That is consistent with "servers never trust each other": instances trust
  the IdP, not each other.

**B. One process, shared identity, one tenant-aware SQLite.**
- `community_id` on every community-owned table.
- Every query, unique key, FTS row, room name and subscription is scoped.

**C. One process, a SQLite per community.**
- `instance.db` holds accounts, sessions, MFA, the registry, links and the instance audit.
- Each community has a database with today's schema, plus a small identity side table
  (§3.5).
- The process runs one in-process **cell** per community.

**D. Shared PostgreSQL and multi-tenant workers.**

**E. Hybrid.**
- C as the multi-community mode, with A kept first-class.
- A community directory is portable between standalone, multi and a Cloud cell (Cloud #54).
- Pooled workers are left to Cloud (#78, #79).

## 2.3 Cost estimates

All figures are rough. They are counted in **worker-PR-weeks** (one dispatched worker on one
issue, review included) and come from the audit's surface counts, not from measurement.
Treat them as ±50 %.

| Package | Contents | Estimate |
| --- | --- | --- |
| **A-agg** (client aggregation) | Desktop: background unread and notification polling for every saved profile, rail badges (`ServerRail.tsx:281`), one notification inbox across profiles. Web: a "my servers" page. Mobile: already designed per profile (`mobile-notifications.md:155-178`). CLI: none. | 6–10 |
| **#24** (OIDC relying party) | An ADR; `conchd` as an RP (PKCE, keyed by issuer and subject, never email), per-instance account linking, operator policy for IdP sessions (ADR-012's TOTP gates map to the IdP's `acr` / `max_age`, step-up via re-auth), clients' sign-in flow, a security review. The host runs an IdP: an external optional process, allowed under ADR-002 because it is optional. | 6–10 |
| **A + #24 total** | | **12–20**, plus running an IdP |
| **C/E** (phases P1–P8, part 9) | The spike, cells, identity plane with per-community credential rows, lifecycle and break-glass, all clients, media, portability and ops scripts, the two-prefix isolation suite and benchmarks. | **43–73**, re-baselined after the P1 spike |

About half of A-agg (badges, notification routing, an inbox) is reused by C's client
phase.

## 2.4 Comparison (revision 2)

Ratings run from ++ (best) to −− (worst). They are judgments from the audit, not
measurements.

| Criterion | A + A-agg (+ #24) | B | C | D | E (= C + A + portability) |
| --- | --- | --- | --- | --- | --- |
| **Code cost** | ++ 12–20 | −− likely higher than C (every query) | − 43–73 | −− | − as C |
| **Delivers one account and one sign-in** | ± with #24: one IdP sign-in, but still N credentials, N kept sign-ins, N step-ups per device | ++ | ++ | ++ | ++ |
| **Security and isolation** | ++ process, DB, key, cgroup per community; the IdP becomes a shared trust anchor (an IdP compromise reaches every instance) | −− one missed predicate leaks | + content isolated by file; the identity plane and router are new shared surface (part 4) | − | + |
| **Failure isolation** | ++ per-process; **per-community canary and rollback** | −− | ± a cell can be quarantined, but the binary is shared: **no per-community canary or binary rollback**, and a panic or OOM in one process affects all | ± | ± as C, with "export to its own instance" as the escape |
| **Noisy neighbours** | + OS-level when cgroup limits are set (today staging only) | −− one writer | ± one writer per community, but shared CPU and memory and a shared `instance.db` writer on the auth path (S3) | + | ± |
| **Resources at 1–10** | − N idle processes (unmeasured; B-11 measures) | ++ | + (unmeasured) | −− | + |
| **Operations** | + already automated: upgrade-all, per-instance backup and rollback (§1.16). Costs: N DNS names, N sign-ins per device, an IdP if #24 | + | + one upgrade, per-community backup and restore through new scripts (part 7) | −− | + |
| **Migration** | ++ none | −− renumber everything | + the default community moves into the layout; imports keep local ids | −− | + |
| **Consolidation of today's six** | n/a (already separate) | −− | + import plus verified linking (part 7) | − | + |
| **Deployment invariant** | ++ (the IdP is optional) | ++ | ++ | −− | ++ |
| **Cloud fit** | + isolated cells | − | + | + | ++ |

## 2.5 Recommendation (revision 2)

**Changed in form, not in architecture:**

1. **If Conch builds multi-community instances, build E as C.** Option B (one shared tenant
   database) and option D (PostgreSQL) remain rejected for the reasons in §2.6. Both
   reviews agree with this part.
2. **Whether to build it is now an explicit owner decision (D0), with the criterion stated
   plainly.** Is one account inside one trust domain worth about **43–73 worker-PR-weeks**,
   against about **12–20 for A + A-agg + #24** plus running an IdP?
   - **The marginal choice is narrower** (revision 3). A-agg is built under either outcome,
     and about half of it is reused by C. So D0 really weighs C's remaining **~40–68** against
     #24's **6–10**.
   - #24's 6–10 is optimistic once sign-in flows on all five clients are counted. It is
     still within the ±50 % band.
   - **What C buys over that:**
     - one credential and one kept sign-in per device instead of N;
     - one MFA enrolment and step-up domain, with no IdP to run, secure or keep available;
     - independent community administration on one host, with one origin for the browser
       and phone;
     - consolidation of the six instances into one, so fewer DNS names and fewer processes;
     - a portable community unit that also serves Cloud.
   - **What A + #24 keeps that C gives up:**
     - process-level isolation;
     - per-community canary and rollback;
     - zero risk to the single-community code paths;
     - about 30–50 fewer worker-PR-weeks.
3. **My recommendation:**
   - **(a)** Build **A-agg now.** It helps every multi-server user under either outcome, and
     about half of it is reused by C.
   - **(b)** Approve **only the P1 spike** of C (3–5 worker-PR-weeks). Its exit criteria are
     the credential decision (T-M1) and the cross-domain write-order table (T-M8), plus a
     measured A-vs-C resource comparison at N = 10 (B-11).
   - **(c)** Take the go/no-go on C at D0 **after** the spike, with a re-baselined estimate.
   - **(d)** Leave #24 in its P7 place unless Nick prefers A + #24 at D0.
4. **Why C is still the leaning despite the stronger A.**
   - Nick's ask is explicitly one account and one sign-in, with communities independent on
     shared infrastructure.
   - A + #24 gives one *IdP* sign-in, but every device still holds N Conch credentials and
     passes N operator step-ups. The pain recorded in #2989 and PR #2986 is per-instance
     credentials and codes, and that is exactly the part #24 does not remove.
   - #24 also adds a component whose compromise reaches every instance.
   - The leaning is not strong enough to commit 43–73 weeks without the spike's evidence,
     which is why the recommendation is now staged.

The minimum viable C (§2.7) and the architecture below are unchanged from revision 1
except where the reviews corrected them.

## 2.6 Critique of each option

- **A.** Upgrades, backups and LiveKit sharing are largely automated already (§1.16). Its
  real remaining costs:
  - N credentials and N MFA and step-up domains per device;
  - no aggregation yet;
  - one idle process per community;
  - one DNS name per community.

  #24 reduces sign-in typing but not per-instance credentials and step-ups. It needs an IdP,
  which Conch does not ship, and it makes that IdP a shared trust anchor. A is the right
  answer for anyone who wants process-level isolation, and it stays fully supported.
- **B.** The audit found authority, directory, settings, names, sequences, fan-out and media
  all server-wide (§1.14), and B rescopes them all in one shared file. One forgotten
  predicate is a leak, and the risk recurs with every future feature. Per-community restore
  is row surgery. Consolidation renumbers every id, including the TOTP associated data and
  FTS tags. The single writer is shared.
- **C.** Content isolation comes from which file the data is in. Revision 1 understated its
  costs:
  - **Identity is interleaved with the store** (§1.15): credential foreign keys from ten
    tables, owner protection by live credential, role-gated sign-in, role-change
    revocation. C keeps a **per-community credential row** (a shadow credential, §3.5) so
    that these paths keep working, or it rewrites them. The P1 spike decides which.
  - **Two consistency domains** need the explicit write-order table of §4.5.
  - **Singletons and budgets.** Process state comes in three classes, not two (§2.8). A
    missed one is a leak or a fairness bug.
  - **A shared binary** means no per-community canary and an all-or-nothing binary rollback
    (§7.1).
  - **`instance.db` is a shared writer on the auth hot path** (credential renewal), which is
    B's problem in miniature (S3). Measured in B-10.
  - **Migrations run per community.** Upgrade time grows with N (measured in B-12).
- **D.** Solves a scale problem Conch does not have at 1–10 communities. A required
  PostgreSQL breaks the deployment invariant, and it would fork the storage engine. Cloud may
  justify pooled workers later (#78), without Core depending on them.
- **E.** Costs the same as C, plus export and import tooling, which consolidation and
  per-community restore need anyway. Three modes to test (single, multi, cell), kept to one
  code path where possible.

## 2.7 Minimum viable C for 1–10 communities (unchanged)

A host must be able to:
1. enable communities;
2. create a community with an owner;
3. invite into it;
4. sign in once;
5. switch communities without losing voice;
6. see unread counts per community;
7. back up, restore and export one community;
8. import an existing instance with verified linking.

Deferred:
- instance-wide DMs;
- cross-community search;
- public discovery;
- per-community LiveKit servers;
- subdomain routing;
- open community creation;
- hibernation.

## 2.8 Architecture of C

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
    R[Front router<br/>authenticate first, then /c/slug/<br/>root = default community · /v1/instance/* = instance]
    I[Identity plane<br/>accounts · sessions · MFA · links · claims · instance admin]
    subgraph Cells
      C1[Cell: community 1<br/>store · shadow credentials · hubs · approvals · jobs]
      C2[Cell: community 2]
      CN[Cell: community N]
    end
    S[Shared services · instance budgets with fair share<br/>LiveKit client · push sender · metrics · TOTP key]
  end
  IDB[(instance/instance.db)]
  DB1[(communities/c1/conch.db + files/)]
  DB2[(communities/c2/…)]
  DBN[(communities/cN/…)]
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
  Cl->>R: GET /c/x/v1/channels (Bearer)
  R->>I: resolve bearer FIRST (no or bad token → 401, same for any slug)
  I-->>R: account a, audience = instance | community, session class
  R->>R: resolve slug x (unknown/suspended/not a member → identical 404)
  R->>R: audience is a community ≠ x → 401 as an unknown token
  R->>I: link(a, x) live? pairwise ref matches both sides?
  I-->>R: community principal p, shadow credential id
  R->>C: request as p with shadow credential; echo Conch-Community: x
  C->>C: today's guard and store checks; operator routes also need a fresh per-(credential, X) proof
  C-->>Cl: response + Conch-Community header
```

**Three classes of process state** (replacing revision 1's "per cell or shared"; S1, S-F9):

| Class | Rule | Examples to classify in P2 |
| --- | --- | --- |
| **Per cell** | Constructed per community. Never reachable from another cell. | Message, events and person hubs; approvals manager and timers; sweepers; WS ticket store; per-principal rate limiters; translation state; server settings and name reservation; static MCP token map (default cell only, S-F3) |
| **Shared, stateless or community-argument** | Takes the community explicitly. Holds no keyed state across communities. | Router, LiveKit client, metrics registry (community label), TOTP key |
| **Instance budget with per-community fair share** | One host budget. Every keyed map is keyed by (community, id) or by account. Each community gets a fair share, and no community can take the whole budget. | The password-hash pools (`passwords`, `password.go`); push wake limiter (`push/limiter.go:42-45`, owned by the `pushSender` field, per registration and community, S-F5); `avatarDecodeSlots`, `mcpLargeRequestSlots` (`avatars.go:45`, `mcp_auth.go:110`; the MCP `active` map is `mcpLargePrincipals.active`, so `mcpLargeSlots` is its row); redeem limiter; the recovery limiter (`recoveryLimits`) and the setup limiter (`setupLimits`); socket cap per instance credential across cells (S-F9); login lockout per account and address (S-F9); `connlog` |

*P2 (#3277):* `server.gzWorkers`, one process-wide semaphore of 2 on static gzip work, is
**shared**, not a budget: it is unkeyed, holds no community data, and when it is full the
asset is served plain rather than refused. The mechanisms (the fair-share rule, the share
key and per-cell admission) and the decisions behind these rows are in
[part 10](10-p2-cells.md).

A vet or lint rule fails on new package-level mutable state in `internal/server` that is not
classified. The live classification is `internal/server/testdata/stateclass.txt` (#3278).

## 2.9 Path to Cloud (unchanged)

Core offers Cloud a tenancy contract, not a platform:
- a portable community directory;
- community-bound credentials;
- namespaced rooms;
- community-labelled metrics;
- a capability document.

Cloud's placement, hibernation and pooled workers are Cloud's decisions (#54, #60, #78,
#79), informed by part 8. #24 is the only identity bridge between separate instances.
Federation (#758) is untouched.
