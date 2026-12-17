# 4. Data model, threat model and isolation tests

Part of [multi-community-instances.md](../multi-community-instances.md). The model is
proposed. Table names are illustrative and become `pkg/schema` and store work only after
acceptance (CLAUDE.md rule 2).

Revision 2 changes:
- the link uses a pairwise random ref in a new side table, and `external_ref` is untouched
  (T-M2, T-M3, S-M11);
- shadow credentials (T-M1);
- the claim store (S-M10, S-M12);
- authority epochs (S-M6);
- community-qualified approvals (S-M1);
- a write-order table (T-M8, §4.5);
- threats and isolation rows for every must-fix.

## 4.1 Instance database

```mermaid
erDiagram
  ACCOUNT ||--o{ CREDENTIAL : holds
  ACCOUNT ||--o| PASSWORD : has
  ACCOUNT ||--o| TOTP : has
  ACCOUNT ||--o{ RECOVERY_CODE : has
  ACCOUNT ||--o{ PUSH_REGISTRATION : has
  ACCOUNT ||--o{ MEMBERSHIP_LINK : "linked by"
  COMMUNITY ||--o{ MEMBERSHIP_LINK : "linked by"
  COMMUNITY ||--o{ CODE_INDEX : routes
  COMMUNITY ||--o| COMMUNITY_QUOTA : has
  COMMUNITY ||--o{ PENDING_JOIN : "awaits"
  ACCOUNT ||--o{ INSTANCE_ADMIN : "may be"
  ACCOUNT ||--o{ LINK_CLAIM : proves
  COMMUNITY ||--o{ CLAIM_MATERIAL : "holds proofs for import"
  COMMUNITY ||--o{ BREAK_GLASS : "may have"
  CREDENTIAL ||--o{ SHADOW_REVOCATION : "terminal in"
  COMMUNITY ||--o{ SHADOW_REVOCATION : "records"
  INSTANCE_AUDIT }o--|| ACCOUNT : actor
  ACCOUNT {
    int id PK "never sent to any community"
    text username UK "case-fold + skeleton keys"
    text kind "human|agent"
    int auth_generation
    text disabled_at
    text deleted_at
  }
  CREDENTIAL {
    int id PK
    blob token_hash UK "the only resolver"
    text audience "instance | community id"
    text session_class "member|operator"
    text factors "password,totp"
    text scope
    int kept
    text expires_at
    text revoked_at
  }
  COMMUNITY {
    text id PK "random 128-bit"
    text slug UK "confusable-checked"
    text name
    text state "active|suspending|suspended|quarantined|restoring|importing|deleting"
    int is_default
    int schema_version
    int restore_generation "bumped by restore and import; voids proofs"
    text restore_generation_started_at "only credentials issued after it mint shadows here"
    text ntfy_topics "server chosen from the instance allowlist"
  }
  MEMBERSHIP_LINK {
    int account_id FK
    text community_id FK
    int principal_id "hint only"
    blob link_ref "random 256-bit; also stored in the community's instance_link"
    text state "pending|live|suspended|removed"
  }
  PENDING_JOIN {
    blob ticket PK "random; written before the cell commit"
    int account_id FK
    text community_id FK
    text expires_at
  }
  CODE_INDEX {
    blob code_hash PK "invites, sign-in links, hooks, setup"
    text community_id FK
    text kind
  }
  LINK_CLAIM {
    int id PK
    int account_id FK
    text community_id FK
    int principal_id
    text method "old-password|owner-code|recovery-code"
    text strength "owner-code < password < password+totp"
    text state "pending|proved|superseded|refused|expired"
  }
  CLAIM_MATERIAL {
    text community_id FK
    int principal_id
    blob password_hash
    blob totp_sealed "under the imported source key, held here only"
    blob recovery_code_hashes
    text wipe_at "claim or window close"
  }
  SHADOW_REVOCATION {
    int instance_credential_id FK
    text community_id FK
    text revoked_at "terminal; authoritative; survives restore and import"
  }
  BREAK_GLASS {
    int id PK
    int account_id FK
    text community_id FK
    text reason
    text expires_at
  }
  INSTANCE_ADMIN {
    int account_id FK
  }
  COMMUNITY_QUOTA {
    text community_id FK
  }
  INSTANCE_AUDIT {
    int id PK
    text community_id "nullable; mirrored row in that community"
  }
```

## 4.2 Community database

The community database keeps today's schema. Revision 2 adds three small side tables, which
are a community schema change (rule 2):
- `instance_link(principal_id PK, link_ref)`: the community half of the pairwise link. It is
  not readable or writable through any community API.
- `instance_credential_ref(credential_id PK, instance_credential_id)`: the shadow mapping.
  It has no state column of its own. A shadow is revoked when its `credentials.revoked_at`
  is set, as today. That is a cache: the authoritative terminal record is
  `SHADOW_REVOCATION` in `instance.db` (§4.1), because a restore or import replaces this file
  (revision 4, tech R3, 03 §3.5).
- `authority_epoch(principal_id PK, epoch)`.

`principals.external_ref` keeps its #2386 meaning for integrations and is never written by
the instance (T-M3, S-M11).

```mermaid
erDiagram
  PRINCIPAL ||--o| INSTANCE_LINK : "linked by"
  PRINCIPAL ||--o| AUTHORITY_EPOCH : has
  PRINCIPAL ||--o{ CREDENTIAL_SHADOW : "acts through"
  CREDENTIAL_SHADOW ||--o{ SESSION : "FK today"
  CREDENTIAL_SHADOW ||--o{ PUSH_PREF : "FK today"
  PRINCIPAL ||--o{ CHANNEL_MEMBER : "is in"
  CHANNEL ||--o{ CHANNEL_MEMBER : has
  CHANNEL ||--o{ MESSAGE : holds
  CHANNEL ||--o{ NET : subsets
  CHANNEL ||--o{ VOICE_ROOM : has
  MESSAGE ||--o{ FILE : attaches
  CHANNEL ||--o{ APPROVAL : hosts
  APPROVAL ||--o{ APPROVAL_DECISION : gets
  PRINCIPAL ||--o| AGENT_MANIFEST : "if agent"
  PRINCIPAL ||--o{ INVITE : makes
  PRINCIPAL ||--o{ DM_CONVERSATION : "pairs in"
  PRINCIPAL {
    int id PK "local; may be reused (rowid)"
    text name UK "member name, asked at join"
    text role
    int owner
    text external_ref "integration field, untouched"
  }
  INSTANCE_LINK {
    int principal_id PK
    blob link_ref
  }
  CREDENTIAL_SHADOW {
    int id PK "today's credentials row; hash unusable"
    int instance_credential_id
  }
  AUTHORITY_EPOCH {
    int principal_id PK
    int epoch
  }
  APPROVAL {
    int id PK "local; decisions must name the community"
  }
  VOICE_ROOM {
    text room_name UK "conch-<community id>-<random>; legacy conch-<random>"
  }
```

**Link resolution (T-M2, S-M11).** On every request the router checks both directions:
`MEMBERSHIP_LINK(account, X).link_ref == instance_link(principal_id).link_ref` in X. A
mismatch or a missing row fails closed: the link becomes `suspended` and is logged. A reused
rowid after a restore cannot pass, because the new principal has no matching ref. Repair
never creates or rebinds a link from community-side data alone.

| Concern | Where | Scope key |
| --- | --- | --- |
| Users and memberships | `ACCOUNT`, `MEMBERSHIP_LINK` ↔ `instance_link`, `PRINCIPAL` | the pairwise ref |
| Channels, nets, messages, files, search | community DB, `files/`, FTS. No cross-community dedup | the file |
| Invites, sign-in links, hooks, setup | rows in the community; `CODE_INDEX` routes each code | code → community |
| Permissions, moderation | community DB | the file |
| WS subscriptions | per-cell hubs | the cell |
| Notifications, jobs | push registrations per account; pending feed, ntfy topics and jobs per cell | account / cell |
| Agents, MCP, approvals | agent account, community-bound credentials, manifests, approvals in the community | audience + file |
| Audit | the community's audit; the instance audit; cross-scope events mirrored in both | the file |
| Backup, export, deletion | the community directory; `instance/` separately (§7) | the directory |

## 4.3 Threat model (revision 2)

Adversaries:
- **M**: a member of B only;
- **O**: an owner or operator of B;
- **G**: an agent, possibly shared;
- **S**: a shared member;
- **X**: an unauthenticated outsider;
- **IA**: an instance admin who is not a member;
- **H**: the host (out of scope, stated).

| # | Threat | Control | Residual |
| --- | --- | --- | --- |
| T1 | Confused deputy through shared state | Three classes of state (§2.8); a lint on unclassified package state | Missed state, during refactor |
| T2 | Colliding ids, stale clients | Paths carry the community. A `Conch-Community` response header on every response, including files and avatars (T-F3). Caches keyed by community. Discarding a mismatched response is defence in depth only; **writes are guarded server-side (T12)** | Client bugs (I-3) |
| T3 | Stale grants | Removal revokes the shadow and suspends the link before the cell's removal commits (§4.5). Sockets closed by the cell. The router rechecks the link on every request | One in-flight request |
| T4 | Races across the two databases | §4.5 write-order table; state machines; fail-closed reads; the repair pass | The repair window (fails closed) |
| T5 | Attachment URLs | Bearer plus `FileVisibleTo`, per community | — |
| T6 | Cross-community fan-out | Hubs per cell. The instance summary stream (§6.2) carries counters for the account's own communities only | Timing via shared CPU |
| T7 | Admin scope across communities | Door, act-as and links are community-audience (§3.5). Resets are forwarded once two communities exist | — |
| T8 | **Instance admin takeover** (S-M3) | Resets and disables of accounts with authority follow break-glass rules. Instance admins always need TOTP. Every instance-admin action needs a step-up (§3.8) | H |
| T9 | Directory privacy | Per-community names asked at join (F6), avatars and directory. No user search | A member choosing the same name |
| T10 | **Community enumeration** (S-M7) | Authenticate before resolving the slug. Identical 401 without a credential. Identical 404 for unknown, suspended and non-member. Exempt routes off under `/c/` unless opted in. Codes for non-default communities go through `/v1/instance/codes/{code}` and webhook ingest through `/v1/instance/hooks/{token}`; root code and hook routes are default-only. `/v1/instance/hooks/{token}` gives one identical answer for an unknown token, a revoked hook and a suspended or deleting community (rev 4) | A public join page reveals its own community |
| T11 | Agent sponsorship | Community-bound agent credentials; admission per community; agents never hold instance credentials (F4) | Exfiltration by a shared agent's human operator (documented) |
| T12 | **Approval and door ids colliding** (S-M1) | `CastDecisionRequest` and the door run carry an additive `community` field. The server refuses a mismatch with the path (`409 community_mismatch`) before any write. **Once a second community exists, a root decision or door run without `community` gets `409 community_required`, the same answer as root login, so an old client never falls through to the default community** (revision 3, sec R1). CLI and TUI `approve`, `reject` and `admin run` require an explicit community (never a default). ntfy bodies, pending items and notification routes carry the slug. Break-glass principals cannot decide | — |
| T13 | **Outbound endpoints, SSRF** (S-M9) | The ntfy server and every outbound endpoint come from an instance-admin allowlist. A community picks topics only. No topics means nothing is sent, with no fallback. Bodies name the community | — |
| T14 | Media across communities | Part 5: prefix per community (the default gets an explicit one after enable); sweeps only of rooms absent from every cell (S6, F7) | One LiveKit key (D11) |
| T15 | Restore or import affecting peers | Directory-scoped operations. Restore bumps authority epochs. Pairwise refs stop rebinding (T-M2). Import input treated as untrusted (§7.2, F2) | — |
| T16 | Noisy neighbour | Per-community fair shares of instance budgets (§2.8); quotas; one writer per community; `instance.db` write load measured (B-10) | Shared CPU and memory |
| T17 | Shared-account compromise | MFA available, required for operator class, always for instance admins. Per-(credential, community) operator proofs (§3.6) | Inherent (D7) |
| T18 | **Old clients cross-community** (S-M8, T-M5) | Every existing root route stays scoped to the default community. Instance features only under `/v1/instance/*`. Root `/v1/login` answers only for default-linked accounts. Static MCP tokens only in the default community (S-F3) | — |
| T19 | Logs and metrics | Community ids only, never names | Host |
| T20 | **Community-minted account-wide access** (S-M2) | Community-audience credentials refused on every instance route; sign-in and device links community-audience; reset and enrollment forwarded with a uniform answer; eligibility rechecked at redemption | — |
| T21 | **Break-glass persistence** (S-M4) | A restricted class: no minting, no grants, no decisions; expiry revokes anything created; full action list to owners | — |
| T22 | **Legacy-token survival** (S-M5, T-M7) | One resolver in `instance.db`. Legacy rows become shadows. Generation is on the account. Legacy credentials never reach instance-admin routes | — |
| T23 | **Gate bypass through per-community roles** (S-M6) | Session class, factors and per-(credential, community) proofs after the authority epoch. No cross-community revocation | — |
| T24 | **Link rebinding** (T-M2, S-M11) | Pairwise random refs checked in both directions; no rebinding from community data | — |
| T25 | **Secret spread through export, backup or claim** (S-M10) | No secrets of multi-link accounts in any export. Owner exports strip all secrets. Claim material only in the instance claim store, wiped at claim or window close | Host |
| T26 | **Claim abuse** (S-M12) | ADR-018 budgets per principal and per account. Owner and operator principals need their TOTP, or an owner code confirmed by an instance admin. Every claim audited and visible to owners. A stronger proof supersedes an owner-code claim within the window | Social engineering of the owner |
| T27 | **Rollback resurrecting secrets** (T-M7, S-M13) | `disable` writes current secrets back and bumps generations, or refuses (§7.1) | — |
| T28 | **Untrusted import input** (S-F2) | `trusted_schema=OFF`, defensive mode, `sqlite_master` compared to the expected schema (extra triggers or views refused), archive path and symlink guards; imported hooks revoked, invite codes and push registrations dropped | — |
| T29 | **Community-name phishing** (S-F8) | Confusable checks on community names and slugs; the slug shown in invite previews | — |
| T30 | **Revocation undone by lazy re-minting** (rev 3, tech R1, sec R2a) | A revoked shadow is terminal for its (instance credential, community) pair. The router and the repair pass never re-mint it. Re-entry needs a new sign-in. Rev 4 (tech R3): the terminal record is `SHADOW_REVOCATION` in `instance.db`, which a restore cannot replace, and after a restore of X only credentials issued after `restore_generation_started_at` mint shadows in X | — |
| T31 | **Step-up past the operator rules** (rev 3, sec R2b) | Step-up into the operator class only for credentials that already meet ADR-012 and #2875 | — |
| T32 | **Proof revived by a restored counter** (rev 3, sec R2c) | Proofs keyed to the restore generation held in `instance.db` | — |
| T33 | **Reset link across the switch to two communities** (rev 3, sec R3) | Links closed when the second community is created; redemption refused while two or more exist | — |
| T34 | **Old client deciding through root** (rev 3, sec R1) | Root decision or door run without `community` → `409 community_required` once two communities exist (T12) | — |

## 4.4 Isolation test matrix

The suite is `e2e/communities`, on `e2e/isolation`'s harness: route coverage, private
markers, and "same answer as a ghost".

**World:**
- A (owner OA) and B (owner OB);
- a shared member S;
- a shared agent G;
- MB, a member of B only;
- an instance admin IA, in neither community;
- a legacy-token holder L from before enable.

**Collisions seeded on purpose:**
- the same `#general` in both communities;
- the same local principal, channel, **approval** and door ids;
- `sam` in both, as different accounts;
- the same file bytes in both.

| ID | Row | Expected |
| --- | --- | --- |
| I-1 | MB and OB read A's content by name and id under `/c/a/` | 404 as a ghost; no marker |
| I-2 | MB and OB write to A | refused as a ghost |
| I-3 | S posts to `/c/b/…/channels/<A's id>` | acts on B or 404; never A; `Conch-Community: b` |
| I-4 | G's B credential on `/c/a/mcp` and `/c/a/v1/…` | 401 as unknown |
| I-5 | G's A credential names B's channels in MCP tools | refused as a ghost |
| I-6 | MB's sockets while A is active | no A frame or marker |
| I-7 | Directory, avatars, profiles | B only; S's B name only; no username shown |
| I-8 | **Rev 4.** An A code (A not the default) redeemed through root routes; the same code through `/v1/instance/codes/{code}` | root refuses it as unknown; the instance route joins A only, and its preview shows A's name and slug |
| I-9 | B member link made by S | lands in B only |
| I-10 | Files, colliding content | 404; B's delete leaves A's blob |
| I-11 | Media: sessions, edited tokens, subscriptions | refused; nothing of A |
| I-12 | OB lists or kicks rooms | B's rooms only |
| I-13 | OB changes A's settings, members or act-as | refused |
| I-14 | Approvals: G requests in A; OB and MB decide | refused; the audit chain in A only |
| I-15 | OB exports audit | B rows plus mirrored instance rows about B |
| I-16 | Approval and recovery notifications | A's topics only; no fallback; bodies name A |
| I-17 | IA reads, decides or exports in A | refused; break-glass audited and notified |
| I-18 | S removed from A mid-session | A access ends; B unaffected |
| I-19 | Concurrent delete of A, invite redeem, transfer | consistent; no orphan link |
| I-20 | Restore A into a populated instance | A rolled back, epochs bumped, B online |
| I-21 | Import with colliding names and ids | no auto-link; claims required |
| I-22 | S in A's voice browsing B | voice stays; no stale A data in B |
| I-23 | MB floods B | A within the B-3 margin |
| I-24 | Metrics and logs | ids only |
| I-25 | **Regression.** Every existing e2e suite in single mode and against the default community via root paths, using **the clients on the current desktop compat list** (T-S5) | green, identical |
| I-26 | **S-M1.** S, with `CONCH_COMMUNITY=a`, decides approval 5 under `/c/a/` with `community: b` in the body; and `conch approve 5` with no community; **and an old CLI's `conch approve 5` and an old door run on root, with no `community` field, while B exists** | `409 community_mismatch` and `409 community_required`, no write in each case; the new CLI refuses; A's, B's and the default's approval 5 untouched; audit unchanged |
| I-27 | **S-M1.** Door run of B's approval id under `/c/a/` | refused before any write |
| I-28 | **S-M2.** OA issues a sign-in link and act-as credential for S, then uses each on `/v1/instance/me/communities`, password, recovery codes, sessions, push and `/c/b/` | refused everywhere outside A |
| I-29 | **S-M2.** OB requests a reset for S, and for a B-only member. **Switch-over:** with one community, OA issues a reset link for S; an instance admin creates B; S joins B as operator; OA redeems the link | identical "forwarded" answers; the switch-over link answers as expired and S's password is unchanged |
| I-30 | **S-M3.** IA resets OA's password and disables A's last owner | break-glass rules: MFA, reason, both audits, OA and A's owners notified |
| I-31 | **S-M4.** A break-glass principal tries to mint a link, invite, agent credential or act-as, grant operator, change ntfy, or decide | all refused; after expiry nothing it touched remains |
| I-32 | **S-M5 / T-M7.** L's token after an instance **sign out everywhere**, a password change and an account disable | 401 on the next request; never authorizes `/v1/instance/*` |
| I-33 | **S-M6.** S promoted in B with a member-class kept sign-in: tries B operator routes; OB demotes and promotes S repeatedly | operator routes need class and proof; S's A session is unaffected |
| I-34 | **S-M7.** Unauthenticated `GET /c/<real>/v1/channels`, `/c/<guess>/…`, `/c/<suspended>/…` and exempt routes under `/c/` | byte-identical answers |
| I-35 | **S-M8 / T-M5.** An old client on root `/v1/notifications/pending` while B has items | default-community items only |
| I-36 | **S-M9.** OB sets an ntfy server URL; sets no topics | refused (allowlist); nothing sent, no fallback |
| I-37 | **S-M10.** Owner export of A during a claim window, and IA export of A where S is also in B | no password, TOTP or recovery material; claim material absent from A's directory |
| I-38 | **S-M11 / T-M2.** Restore A to a snapshot where S's principal id now belongs to someone else | link suspended; S gets 404 in A; nobody gains S's link |
| I-39 | **S-M12.** Online password guessing through claims; two claimers of one principal; claiming an owner principal | rate limited; first owner-code claim superseded by password+TOTP; owner claim needs TOTP or IA confirmation; all audited |
| I-40 | **S-M13 / T-M7.** Change the password after enable, then `communities disable` | the current password works and the old one does not; or disable refuses |
| I-41 | **T-M6.** Rollback the binary with one quarantined community | the documented all-or-nothing procedure; no peer data lost beyond the stated window |
| I-42 | **T-M8.** Crash injection at each step of every §4.5 operation | every intermediate state fails closed; repair converges |
| I-43 | **T-M4.** Old client root `/v1/login` with an account not linked to the default community | `409 community_required`; no account id or other principal leaked |
| I-44 | **S-F3.** Static MCP token on `/c/b/mcp` | refused |
| I-45 | **S-F9.** 33+ sockets across communities on one credential; a login-lockout attempt on OA's username from B | cap per instance credential; no lockout of OA |
| I-46 | **Rev 3, tech R1 / sec R2a.** OA revokes S's credential in A (`DELETE /v1/credentials/{id}`); S's next requests to A and to B | 401 in A, never re-minted on later requests or after repair; B unaffected |
| I-47 | **Rev 3.** S signs out of A only (`DELETE /c/a/v1/credentials/current`), then out of everything (`DELETE /v1/instance/me/sessions/current`) | the first ends A only; the second ends A and B |
| I-48 | **Rev 3, sec R2a.** In A: the #2875 revocation (a credential holding a push registration, on promotion), the #2440 revocation (a kept credential, on demotion), and a disable of S in A while S's link is still live | each revoked pair stays refused in A on every later request; B unaffected |
| I-49 | **Rev 3, sec R2b.** S, promoted to operator in A, tries to step up from a kept member credential without TOTP, from a phone bearer, and from a credential that ever held a push registration | `reauth_required`; operator class only after a fresh operator sign-in; operator idle bounds apply after a valid step-up |
| I-50 | **Rev 3, sec R2c.** OA steps up in A; A is restored from a backup whose epoch counters equal the values in OA's proof; the same after an import | the proof is void (the restore generation differs); OA's A shadow revoked; operator routes need a new sign-in. **Rev 4, tech R3:** credential K is issued after the backup was taken, used in A, and its A shadow revoked; then A is restored from that backup. K in A → 401, and no shadow is minted (the `SHADOW_REVOCATION` row survives, and K predates `restore_generation_started_at`). Credential L, issued after the backup and never revoked → 401 in A after the restore. Both still work in B. A new sign-in after the restore works in A |
| I-51 | **Rev 3, tech R2.** Webhook ingest: B's hook token on root `/v1/hooks/{token}`, on `/c/b/v1/hooks/{token}` and on `/v1/instance/hooks/{token}`; the default community's token on root | the first two refused as unknown; the third delivers to B only; the default's token works on root |

Coverage rule: every route gets a row or an exemption, under root, `/c/<slug>/` and
`/v1/instance/`. Approval-path slices also run request → notify → resolve → audit in
full (CLAUDE.md rule 3).

## 4.5 Cross-domain write order (T-M8; an exit criterion of the P1 spike)

The general principle: **remove access on the instance side first; grant access on the
instance side last.**

| Operation | Order | Intermediate states and how each fails closed | Repair rebuilds |
| --- | --- | --- | --- |
| **Invite or link redemption** (join) | (1) instance writes `PENDING_JOIN(ticket, account)`; (2) cell commits principal + invite use + `instance_link(link_ref)` + the ticket in one transaction; (3) instance writes `MEMBERSHIP_LINK(live, link_ref)` and deletes the ticket | after 1: no link, no access, code unspent; after 2: principal exists, no live link, so no access | pending tickets: ask the cell for the principal holding the ticket; finalize if found, expire if not (the code stays unspent because the use is in the same transaction) |
| **Removal or ban from community** | (1) link → `suspended`; revoke shadows; (2) cell removes or disables the principal and closes sockets; (3) link → `removed` | after 1: no access (fail closed) | suspended links whose principal is enabled: re-run 2 |
| **Leave** | as removal | | |
| **Password change, sign out everywhere, recovery reset, account disable** | (1) bump `auth_generation` / disable in `instance.db`; (2) fan out shadow revocation | after 1: every credential refused by the single resolver | shadows whose instance credential is stale: revoke |
| **Role change in X** | (1) cell commits role + epoch bump + shadow revocation for kept/push cases as today, all in X. The revoked shadows are terminal: the router never re-mints those pairs. (2) the instance writes a `SHADOW_REVOCATION` row for each revoked pair (rev 4); session class is recomputed at next login | after 1: the cell refuses the revoked shadows itself | revoked shadows with no `SHADOW_REVOCATION` row: write it (repair never re-mints) |
| **Shadow revocation in X** (operator revoke, `credentials/current`, disable, removal) | (1) instance writes `SHADOW_REVOCATION(instance credential, X)`, the authoritative terminal record (rev 4, tech R3); (2) cell sets the shadow's `credentials.revoked_at` | after 1: the router refuses the pair in X and never mints it | `SHADOW_REVOCATION` rows whose shadow is live: revoke it in the cell |
| **Community suspend, delete** | (1) state `suspending` (router refuses); (2) stop the cell's jobs and timers; approval deadlines are paused and resumed on reactivation, with a recorded audit note; (3) `suspended` / `deleting` | after 1: no access | a `suspending` community whose cell runs: stop it |
| **Community restore** | (1) `restoring`; (2) in one `instance.db` transaction: bump `COMMUNITY.restore_generation`, voiding every proof for X, set `restore_generation_started_at` to now, so every instance credential issued before it is refused in X (rev 4, tech R3), and copy every revoked shadow in the outgoing file into `SHADOW_REVOCATION`; (3) swap the directory; (4) revoke all shadows (terminal), bump every epoch, verify every link both ways (mismatches → `suspended`); (5) `active`. Import does the same at activation | no access until 5; proofs void from 2 | re-run 4 |
| **Second community created** | (1) in one instance transaction: register it and close every open community-issued reset and enrollment link (index rows and link rows marked closed); (2) cells drop the closed links | redemption refuses whenever two or more communities exist | close any remaining |
| **Code creation** (invite, sign-in link, hook) | (1) `CODE_INDEX` row; (2) the community row | after 1: the index points at a missing code, which is harmless | rebuild `CODE_INDEX` from every cell's code tables at start, and drop index rows with no code |
| **Account delete** | (1) account `deleting`; credentials refused; (2) every cell disables its principal; (3) tombstone | after 1: no access | resume 2 |
| **Link claim** (import) | (1) `LINK_CLAIM` proved in the claim store; (2) cell writes `instance_link(link_ref)` for the principal; (3) instance link `live`; wipe that principal's claim material | after 2: no live link, so no access | proved claims without a live link: finish 3 |
| **Break-glass** | (1) `BREAK_GLASS` row + instance audit; (2) cell creates the restricted principal + community audit; (3) at expiry: cell disables it and revokes what it touched, then the instance closes the row | expiry is enforced by both | expired rows with live principals: disable |
| **DR with skewed snapshots** | none: pairwise refs make skew detectable; mismatched links are suspended for an instance admin to review | fails closed | never rebinds |
