# 4. Data model, threat model and isolation tests

Part of [multi-community-instances.md](../multi-community-instances.md). The model is
proposed. Table names in `instance.db` are illustrative and become `pkg/schema` and store
work only after acceptance (CLAUDE.md rule 2).

## 4.1 Instance database (new)

```mermaid
erDiagram
  ACCOUNT ||--o{ CREDENTIAL : holds
  ACCOUNT ||--o| PASSWORD : has
  ACCOUNT ||--o| TOTP : has
  ACCOUNT ||--o{ RECOVERY_CODE : has
  ACCOUNT ||--o{ PUSH_REGISTRATION : has
  ACCOUNT ||--o{ MEMBERSHIP_LINK : "is linked by"
  COMMUNITY ||--o{ MEMBERSHIP_LINK : "is linked by"
  COMMUNITY ||--o{ INVITE_INDEX : routes
  COMMUNITY ||--o| COMMUNITY_QUOTA : has
  ACCOUNT ||--o{ INSTANCE_ADMIN : "may be"
  ACCOUNT ||--o{ LINK_CLAIM : "proves"
  INSTANCE_AUDIT }o--|| ACCOUNT : "actor"
  ACCOUNT {
    int id PK "sequential, never exposed to communities"
    text username UK "case-fold + skeleton keys"
    text kind "human|agent"
    int auth_generation
    text disabled_at
    text deleted_at
  }
  CREDENTIAL {
    int id PK
    blob token_hash UK
    text audience "instance | community id"
    text scope "full|setup"
    text kept
    text expires_at
    text revoked_at
  }
  COMMUNITY {
    text id PK "random 128-bit, opaque"
    text slug UK "URL segment"
    text name
    text state "active|suspended|quarantined|deleting"
    text path "data/communities/<id>/"
    int is_default "0/1, at most one"
    int schema_version
  }
  MEMBERSHIP_LINK {
    int account_id FK
    text community_id FK
    int principal_id "id inside the community DB"
    text state "live|left|removed"
    text created_at
  }
  INVITE_INDEX {
    blob code_hash PK
    text community_id FK
  }
  LINK_CLAIM {
    int id PK
    int account_id FK
    text community_id FK
    int principal_id
    text method "old-password|owner-code|recovery-code"
    text state "pending|proved|refused|expired"
  }
  INSTANCE_ADMIN {
    int account_id FK
    text granted_by
  }
  COMMUNITY_QUOTA {
    text community_id FK
    int max_members
    int max_storage_bytes
    int max_voice_rooms
    int max_publishers
  }
  INSTANCE_AUDIT {
    int id PK
    text actor
    text action
    text subject
    text community_id "nullable; mirrored row in that community's audit"
  }
```

## 4.2 Community database (today's schema, per community)

The schema is today's (75 migrations), one file per community. The diagram shows only the
entities that matter for tenancy. Every ID in it is **local to the community**, so the
community is implied by the file and needs no column.

```mermaid
erDiagram
  PRINCIPAL ||--o{ CHANNEL_MEMBER : "is in"
  CHANNEL ||--o{ CHANNEL_MEMBER : has
  CHANNEL ||--o{ MESSAGE : holds
  CHANNEL ||--o{ NET : "subsets"
  CHANNEL ||--o{ VOICE_ROOM : "has"
  MESSAGE ||--o{ FILE : attaches
  MESSAGE ||--o{ REACTION : has
  CHANNEL ||--o{ APPROVAL : "hosts"
  APPROVAL ||--o{ APPROVAL_DECISION : gets
  PRINCIPAL ||--o| AGENT_MANIFEST : "if agent"
  PRINCIPAL ||--o{ INVITE : makes
  PRINCIPAL ||--o{ DM_CONVERSATION : "pairs in"
  PRINCIPAL ||--o{ BLOCK : sets
  PRINCIPAL ||--o{ CHANNEL_BAN : "subject of"
  PRINCIPAL ||--o{ READ_MARK : has
  ROLE_PERMISSIONS }o--|| COMMUNITY_SETTINGS : "one document"
  AUDIT_EVENT }o--|| PRINCIPAL : "actor (text)"
  PRINCIPAL {
    int id PK "local"
    text name UK "member name in this community"
    text kind
    text role "operator|member"
    int owner
    text external_ref "links to instance account id (opaque)"
  }
  CHANNEL {
    int id PK
    text name UK
    text visibility
    int is_default
  }
  MESSAGE {
    int id PK "local sequence; WS replay cursor"
  }
  FILE {
    int id PK
    text sha256 "blob in this community's files/"
  }
  VOICE_ROOM {
    text room_name UK "conch-<community id>-<random>"
  }
  COMMUNITY_SETTINGS {
    text key PK "today's server_settings"
  }
```

How each requested concern maps:

| Concern | Where | Scope key |
| --- | --- | --- |
| Users and memberships | `ACCOUNT` + `MEMBERSHIP_LINK` (instance) → `PRINCIPAL` (community) | (account, community) → principal |
| Channels, nets, messages | community DB | file |
| Files | `files` rows + `<community>/files/` blobs. **No cross-community dedup** | file + directory |
| Search | FTS5 in the community DB | file |
| Invites | rows in the community DB; `INVITE_INDEX` maps the code hash to its community | code → community |
| Permissions and moderation | `role_permissions`, bans, blocks, reports in the community DB | file |
| WS subscriptions | per-cell hubs, in memory | cell |
| Notifications and jobs | push registrations per account (instance); pending feed, ntfy topics and jobs per cell | account / cell |
| Agents, MCP, approvals | account (instance) + principal + manifest + approvals (community) | credential audience + file |
| Audit | community audit in the community DB; instance audit in `instance.db`; break-glass, creation, deletion, transfer and restore mirrored in both | file |
| Backup, export, deletion | community = its directory (DB + files); instance = `instance.db` + keys | directory |

**`external_ref`** (`store.go:1437`, unique) already exists for linking a principal to an
outside identity (#2386). It holds the opaque link, so the community DB needs **no schema
change** to be linked. Whether to reuse it or add a column is a schema decision for the
implementation issue.

## 4.3 Threat model

Assets:
- community content;
- membership: the fact of membership itself;
- authority;
- credentials;
- media streams;
- the audit's integrity.

Adversaries:
- **M**: a member of B only;
- **O**: an owner or operator of B;
- **G**: an agent in B, or a shared agent;
- **S**: a shared member of A and B, acting against A's private parts it is not in;
- **X**: an unauthenticated outsider;
- **IA**: an instance admin who is not a member;
- **H**: the host (out of scope for app controls, stated).

| # | Threat | Example | Control | Residual |
| --- | --- | --- | --- | --- |
| T1 | **Confused deputy** via shared services | A job, sweeper or push sender built once and fed rows from several cells sends B's data to A's subscribers | Cells own their jobs. The shared allowlist (§2.5) takes the community as an explicit argument. Review rule: no package-level mutable state in `internal/server` outside the allowlist; a lint or `go vet` check is proposed | Missed singletons (refactor risk) |
| T2 | **ID guessing and collision** | Channel 5 exists in A and B. A stale client posts to `/c/b/…/channels/5` meaning A's | Paths carry the community. Responses echo the community id. Clients key every cache by (community, id) (§6.3). Community ids are random; slugs are public only to members | Client bugs, covered by a colliding-ID test (I-3) |
| T3 | **Stale grants** | Removed from A, a socket stays open; a credential bound to A survives removal | Removal ends A-bound credentials, closes A's sockets for that principal, and the router rechecks the link on every request. Today's write-time rechecks (`permissions.go:366`) stay | One in-flight request (same as today) |
| T4 | **Races** | Account deletion concurrent with a link claim; community deletion concurrent with an invite redemption | State machines in `instance.db` (`COMMUNITY.state`, `MEMBERSHIP_LINK.state`). The cell refuses writes while the community is not `active`. Order: instance row first (fail closed), then community, then repair | Repair window after a crash: reads fail closed until repaired |
| T5 | **Attachment URLs** | Guessable `/v2/files/{id}` | Files stay bearer-authenticated with `FileVisibleTo` (`audience.go:718`). Per-community path and store. No signed public URLs | None new |
| T6 | **Cross-community fan-out** | `notifyPermissionsChangedAll` (`events_ws.go:382`) reaches every socket | Hubs per cell, so "all" means all in the cell. An instance-level stream carries only account-level events (session ended, community list changed) | Timing on the shared process (CPU contention), not content |
| T7 | **Admin scope** | B's owner uses the admin door, act-as or a reset link to reach an account shared with A | Door and act-as are cell-local. Reset links are refused for multi-community accounts (§3.6) | — |
| T8 | **Instance admin overreach** | IA reads A's content | No implicit membership. Break-glass is audited and notified (§3.8). The host is out of scope | H |
| T9 | **Directory privacy** | M learns that someone in B is also in A (same name or avatar, `see_member_directory`) | Per-community names, avatars and directory. `/v1/me/communities` lists only your own. No instance-wide user search. Usernames are never shown to community members | A person's own choice of the same name |
| T10 | **Enumeration of communities** | X probes `/c/<slug>/` | An unknown slug, a suspended community and a non-member all get the same 404 for authenticated routes. Public invite preview needs the code. No public community list unless the community opts in (D13) | Slug guessing reveals existence only via a public join page if the community enables one |
| T11 | **Agent sponsorship** | Shared agent G, admitted by A's owner, carries data from A to B | Credentials are per community and manifests per community. Each community's owner admits the agent on their own. Agents doing what their operator programs them to do is not an app-level leak; the admitting owners are told the agent is in other communities only if its operator discloses it. An agent's operator is a human and is accountable | Intentional exfiltration by a shared agent's operator. Documented, as for any member |
| T12 | **Approval chains** | An approval created in A decided by a decider from B; an AI-admin door action in A replayed in B | Approvals live in A's DB. Deciders are A's principals with `can_decide` (ADR-001 amendment). Door replay goes through A's cell mux, not a global one (`admin_dispatch.go:157` today) | — |
| T13 | **Outbound notification leak** | One ntfy topic for every community (`ntfy.go:38`) | ntfy config per community (community settings). The instance topic carries only instance events. Push wakes stay content-free; the pending feed is fetched per community with the account's session | Mis-configured shared topic: warned in admin UI |
| T14 | **Media** | A B token naming an A room; room listing or kick across communities | §5: community-namespaced rooms and identities, grants minted by the cell, sweep per prefix | One LiveKit key (D11) |
| T15 | **Restore or import corrupting peers** | Restoring A overwrites shared blobs or the instance DB | A community restore touches only its directory, and invalidates only A-bound credentials and A's links. `instance.db` is restored separately (§7) | — |
| T16 | **Noisy neighbour, DoS** | B's flood starves A (single process) | Per-cell limiters, an instance ceiling and quotas (§8). One writer per community | Shared CPU and memory: measured in §8 |
| T17 | **Account takeover across communities** | Phishing a member's password affects every community | Same as today for one account. MFA available to all and required by policy for operators. Recovery codes. `auth_generation` | Inherent to shared identity: the price of the feature, stated in D7 |
| T18 | **Old client cross-community** | A pre-multi client reaches the wrong community | Root paths map only to the default community. Old clients cannot name another (§6.4) | — |
| T19 | **Log and metrics leaks** | Metrics or logs name another community's channels | Metrics labelled only with the community id, never names. Logs carry the id. Metrics stay on `--metrics-listen` | Host-level |

## 4.4 Isolation test matrix

A new suite, `e2e/communities`, built on `e2e/isolation`'s harness: its route-coverage
check (`routes.go`), its private-marker scanning (`markers.go`) and its "same answer as a
ghost" rule (`matrix.go`).

**World.**
- Communities **A** (owner OA) and **B** (owner OB).
- **S**: a shared member, a member of both.
- **G**: a shared agent, with a separate manifest in each.
- **MB**: a member of B only.
- **IA**: an instance admin who is in neither community.
- **Collisions** are seeded on purpose:
  - `#general` exists in both;
  - the same local principal and channel ids exist in both;
  - a member named `sam` exists in both, as different accounts;
  - a channel named after B's private channel exists in A;
  - the same file bytes are uploaded in both.
- The private register holds A's private channel names and ids, content, member list, files,
  voice room names, approvals and audit rows.

| ID | Row (every one also runs with the same request against a ghost, and the answers must match) | Expected |
| --- | --- | --- |
| I-1 | MB and OB read A's channels, messages, threads, nets, whispers, search, pins and reactions, by name and by id, over `/c/a/…` | 404 as a ghost; no marker |
| I-2 | MB and OB write to A: post, edit, react, upload, create a channel, join a public channel | refused as a ghost |
| I-3 | S's client posts to `/c/b/…/channels/<A's id>` (colliding id) | acts on B's channel of that id or 404; never A. Response community = B |
| I-4 | G's B credential on `/c/a/mcp` and on `/c/a/v1/…` | 401 as an unknown token |
| I-5 | G's A credential calls every MCP tool naming B's channels | refused as a ghost |
| I-6 | Sockets: MB's message, events, person, voice and occupancy sockets open from before A is active | no frame mentions A; no `permissions_changed` or `directory_changed` frame from A's changes |
| I-7 | Directory, avatars, profiles: MB with `see_member_directory` | sees B only. S appears in B under B's name; nothing links S to A |
| I-8 | Invites: an A code redeemed under `/c/b/` | joins A, and only A, through the instance index; a preview reveals A's name only to the code holder |
| I-9 | Invites: B's member link made by S | lands in B. S's A membership unaffected |
| I-10 | Files: MB fetches A's file ids, and the colliding-content file | 404. Deleting B's copy leaves A's blob |
| I-11 | Media: MB asks for a session in A's rooms; a B token edited to name an A room; B viewer subscribes to everything | refused by conchd, then by LiveKit; nothing of A |
| I-12 | Media admin: OB lists or kicks rooms | sees and acts on B's rooms only |
| I-13 | Admin: OB (and G via the door) changes A's settings, permissions or members; issues act-as for A's principals; resets S's password | refused (the last one: refused because S is in A) |
| I-14 | Approvals: G requests in A; OB and MB try to decide; S decides in A only with A's `can_decide` | as stated; the audit chain request → notify → resolve → audit in A only |
| I-15 | Audit: OB exports | B's rows only, plus mirrored instance rows about B |
| I-16 | Notifications: approvals and recovery in A | A's ntfy topic only. B's topic receives nothing; push wakes content-free; B's pending feed is empty of A |
| I-17 | IA: reads A's content, decides A's approvals, exports A's audit | refused. Break-glass works, is audited in both, and notifies OA |
| I-18 | Revocation: S removed from A while sockets and requests are open in both | A access ends within one request; B unaffected |
| I-19 | Concurrency: delete A while G redeems an A invite, S posts, and OA transfers ownership | consistent end state; no orphan link; no B effect |
| I-20 | Restore: restore A from backup into a populated instance | A rolled back, A-bound credentials invalid, B unchanged and online, accounts intact |
| I-21 | Import: an instance with colliding names and ids imported as C | no account auto-linked; claims required; A and B unaffected |
| I-22 | One account, multi-community session: S on desktop in A's voice, browsing B | voice stays in A. Switching never shows stale A data under B (§6.3) |
| I-23 | Rate limits and quotas: MB floods B's joins and uploads | A's join and upload latency inside the §8 bound; A not refused |
| I-24 | Metrics and logs | community ids only, no names |
| I-25 | **Default-community regression:** every existing e2e suite (`isolation`, `community`, `nets`, `voice`, `p2-hardening`, `dogfood`) runs unchanged in single mode, and against the default community in multi mode via root paths | green and identical |

Coverage rule: as in `e2e/isolation`, every route in the route table gets a row or a
stated exemption, under both root and `/c/` paths. Any approval-path change also runs the
full request → notify → resolve → audit E2E (CLAUDE.md rule 3).
