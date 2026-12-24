# 3. Identity, sessions and permissions

Part of [multi-community-instances.md](../multi-community-instances.md). Everything here is
proposed; nothing is implemented. Revision 2 adds the security review's must-fixes S-M2 to
S-M6, S-M11 and follow-ups F1, F4, F6, F10 and F11, and the technical review's T-M1, T-M2,
T-M3 and T-M7.

Revision 5 (2026-12-23, after the P1 spike and Nick's decisions on #3017):
- D2b is decided: shadow credentials, option (a) (§3.5);
- the owner-guard write skew is handed to break-glass (§3.9);
- a new §3.12 states the requirements for externally managed grants (managed-host gap 1).

## 3.1 Trust boundaries

| Boundary | Protects | Does not protect |
| --- | --- | --- |
| **Host** | Nothing. The host can read every database, file, key and memory page. | Communities from a malicious or compromised host. Owners are told (§3.10). |
| **Instance** (one process, one origin) | One trust domain. Accounts and sessions are valid only here. No bearer is accepted by another instance (#2989; sign-in-friction §3). | Communities from a bug in the shared process or the identity plane. |
| **Community** | Content, membership, roles, permissions, settings, audit, files and media rooms. No authority of one community reaches another or the account (§3.5, §3.6). | A member's own choice to show the same name in two communities. |
| **Channel / DM / net** | Today's audiences, unchanged. | — |

App-level isolation means the software never lets a principal of one community read, write,
observe or infer another community's data. It also means no **instance admin** acts inside
a community without break-glass. The host's control is separate and is unaffected.

## 3.2 Roles

| Role | Lives in | Holds | Never holds |
| --- | --- | --- | --- |
| **Host operator** | the OS | everything on disk | (outside the app) |
| **Instance admin** | `instance.db`; **TOTP always required**, whatever the floor (S-M3) | create, suspend, delete, restore, quotas, instance settings (sign-up policy, MFA floor, outbound allowlist, LiveKit, push), list accounts, instance audit, break-glass. Every action needs a step-up and none is available through MCP in phase 1 (F10) | any community's content, members, settings, approvals or credentials without break-glass; resets or disables of accounts with community authority without break-glass rules (§3.8) |
| **Community owner / operator / member / channel manager** | community DB | ADR-010/014 semantics, evaluated per community | anything instance-level or in another community; any credential or link valid outside the community (§3.5) |
| **AI agent** | agent account in `instance.db` with **no instance-audience credential ever** (F4); a principal and manifest per community | its manifest in that community; door actions there, approval-gated | instance routes; any community that did not admit it |
| **Break-glass principal** | a temporary principal in one community | the restricted class of §3.9 | credential, link or invite minting; role or owner grants; approval decisions |
| **Guest** | community DB only | ADR-009 guest visits, if guests return. **Never** an instance account (F1) | anything outside the visit |

Owner protection (ADR-010 D5) is per community and becomes "**an owner whose account is
enabled and has a live link and a live instance credential**". It is no longer "has a live
row in `credentials`", because credentials move (§3.5).

## 3.3 Global versus per-community

Permissions V2 (#2265) is mapped onto these layers in
[permissions-v2/04-multi-community.md](../permissions-v2/04-multi-community.md). That covers
the scope of every catalog permission and V2 concept, the instance admin's and break-glass's
relation to each, and the order of phases B3–B7.

| Item | Scope | Note |
| --- | --- | --- |
| Account username | instance, unique | sign-in only. Shown only to its holder and to instance admins. |
| Member name | per community | **asked at join, not defaulted to the username** (F6), so the sign-in name never leaks and communities cannot match it |
| Avatar, profile | per community | the client offers "use my account avatar" |
| Password, TOTP, recovery codes, recovery email | instance account | |
| Sessions | instance credentials plus per-community shadow rows (§3.5) | |
| Presence | per community | |
| DMs and calls | per community in phase 1 (D8) | |
| Friends | none | |
| Blocks | per community | |
| Bans, removal | per community. Instance account disable is break-glass-ruled when the account holds authority (§3.8) | |
| Notification preferences | per community and channel; device mute is instance-wide | |

## 3.4 Authentication and routing

1. **Sign-in is at the instance,** under the new instance auth family
   (`/v1/instance/login`, …; §6.1, D12).
   - Root `/v1/login` stays for old clients. It answers in v1 shapes **as the default
     community's principal** and only for accounts linked there. Any other account gets
     `409 community_required` ("update your client"). This keeps the v1 shapes truthful
     (T-M4).
2. **The router authenticates first, then resolves the slug** (S-M7). Without a valid
   credential every `/c/<anything>/…` path gives the same 401. With one, an unknown,
   suspended or non-member community gives the same 404.
3. **Instance routes** live under `/v1/instance/…`, never at an existing root path (T-M5,
   S-M8). Every existing root route stays scoped to the default community.
4. **Per-community exempt routes** (`/v1/join*`, recovery instructions, hooks, `/mcp`) are
   **off** under `/c/<slug>/` unless:
   - the community opts in to a public join page (D13); or
   - the route is code-routed through the instance (revision 3, tech R2):
     - invite codes, sign-in links and setup go through `/v1/instance/codes/{code}`;
     - webhook ingest for non-default communities goes through
       `POST /v1/instance/hooks/{token}`;
     - both look the code up in `CODE_INDEX`.

   Root `/v1/hooks/{token}`, root invite routes and the other root code routes stay
   **default-community-only**, like every root route (D3). Webhook ingest is a security
   surface, so this is its one URL scheme in 03, 06 and the ADR.

## 3.5 Credentials: shadow rows, one resolver, audience

**Decision for the P1 spike to confirm (T-M1, S-M5): per-community shadow credentials.**

> **Confirmed, and decided 2026-12-23 (Nick): D2b = shadow credentials, option (a).** The
> P1 spike measured about 4–6 existing store functions changed under (a), no table rebuilds
> and no `internal/server` changes on the slice, against 72 state functions, 10 table
> rebuilds and 115 `internal/server` functions for the rewrite. Under (a) a check and its
> write stay in one cell transaction; under the rewrite every state path would need a
> cross-database check-then-write. All 13 cross-database operations of 04 §4.5 survived
> crash injection with shadows (spike report §2.3, §9.5). The store changes it found are
> folded into P3: the owner count, a guard-free shadow revoke, mint, attribute sync, a
> principal-creating join path, the epoch bump in `setRoleTx`, and an owner guard counted
> from the instance on the removal path (04 §4.5.3).

- **One resolver.** Every bearer is resolved in `instance.db`. Its row holds the hash, scope,
  kept flag, expiry, idle limit, `auth_generation`, the **audience** (`instance` or one
  community id) and the **session class** (§3.6).
- **Shadow rows.** The first time an instance credential is used in community X, the router
  asks X's cell to create a **shadow row** in X's own `credentials` table.
  - The shadow carries no usable token: its hash column holds a random value that is never
    given to anyone.
  - It is tied to the instance credential through an `instance_credential_ref` side table in
    X.
  - The cell receives the shadow id with each request. Every existing foreign key, join and
    `currentAuthSQL` query keeps working against the shadow (§1.15).
- **Revocation fans out from the instance:**
  1. The instance row is revoked first, so the router refuses at once (fail closed).
  2. Then each cell's shadow is revoked.
  3. The repair pass (§4.5) revokes any shadow whose instance row is revoked or missing.
- **A revoked shadow is terminal** (revision 3, tech R1, sec R2a).
  - Revoking X's shadow ends that (instance credential, X) pair for good. The router refuses
    the pair in X with 401 and **never mints a new shadow for it**. The repair pass never
    re-mints either.
  - **Where the terminal state lives** (revision 4, tech R3). The terminal record is kept
    in `instance.db`, in `SHADOW_REVOCATION(instance_credential_id, community_id,
    revoked_at)` (04 §4.1, §4.2). That table is authoritative. X's `instance_credential_ref`
    and the shadow's `credentials.revoked_at` are a cache of it inside the cell.
    - The router reads `SHADOW_REVOCATION` before it mints a shadow. A restore or import
      replaces X's file, but it cannot touch this record, so a pair revoked after the backup
      stays revoked.
    - Write order: the `SHADOW_REVOCATION` row is committed first, then the cell revokes the
      shadow (fail closed, 04 §4.5). If the cell write fails, the router already refuses the
      pair, and the repair pass finishes the cell side.
  - **Restore forces a new sign-in for X** (revision 4, tech R3). The router mints a shadow
    in X only for an instance credential issued at or after
    `COMMUNITY.restore_generation_started_at`. A restore or import of X sets that time when it
    bumps `restore_generation` (04 §4.5).
    - Every instance credential issued before the restore is refused in X with 401. That
      includes credentials minted after the backup was taken, revoked or not.
    - The same credentials keep working in other communities.
  - This covers every revocation inside X:
    - an operator's `DELETE /v1/credentials/{id}` (`routes.go:299`);
    - the role-change revocations kept from today (#2875 push-holding credentials, #2440 kept
      credentials);
    - a disable or removal in X;
    - a restore of X, through the issued-after rule.
  - To return to X, the person signs in again, which makes a new instance credential and so
    a new pair.
  - Today's per-credential revocation and today's restore re-auth inside X
    (`InvalidateRestored` bumps every generation) are kept. The two rules above are what keep
    them. The terminal marker in the cell file alone would not (the revision 3 text claimed it
    did, and that was wrong).
  - The same credential keeps working in other communities.
- **What "current credential" means.**
  - `DELETE /c/X/v1/credentials/current` revokes **only the X shadow**: sign out of X on
    this device.
  - `DELETE /v1/instance/me/sessions/current` revokes the instance credential and, through
    fan-out, every shadow.
  - Root `DELETE /v1/credentials/current` acts on the default community's shadow, as for any
    root route.
- **Legacy credentials at enable (S-M5).**
  - Enable moves every existing credential's resolver data (hash, kept, expiry, idle,
    generation) from `conch.db` into `instance.db` with audience = default community.
  - The `conch.db` row becomes that credential's shadow, keeping the same id, so every
    foreign key still holds.
  - `conch.db` keeps no resolvable hash.
  - Legacy credentials never authorize `/v1/instance/*`, whoever holds them.
- **Generation.** `auth_generation` lives on the account. Password change, sign out
  everywhere, a recovery reset and account disable bump it in `instance.db` (one write) and
  fan out to the shadows.
- **Fallback (option a).** If the spike shows shadow rows cost more than rewriting the 21
  store files that query credentials to take a credential context, the spike's report says
  so and D2b decides. *(Revision 5: it did not; D2b chose shadows, above. The rewrite is not
  carried forward.)*

**Audience rules (S-M2), all fail-closed:**
1. **A community-audience credential is refused on every instance route.** That includes
   `/v1/instance/*`, account settings, password, recovery codes, sessions, sign out
   everywhere, push registration, `/v1/instance/me/communities` and the aggregated feed.
2. **Every credential or link minted by community authority** has that community as its
   audience:
   - `sign_in` and `device` links (`routes.go:466`);
   - act-as;
   - agent credentials;
   - hooks;
   - setup.

   An A operator's sign-in link for S signs in only to A, as S's A principal.
3. **Reset and enrollment links are instance-only once a second community exists.**
   - With exactly one community, today's operator behaviour is preserved.
   - Once a second community exists, community operators cannot issue `reset` or
     `enrollment` links. The route files a recovery request to the instance admins and
     always answers the same "forwarded" result, so there is no membership oracle.
   - Eligibility is rechecked at redemption.
   - **Switch-over** (revision 3, sec R3):
     - Creating the second community closes every open community-issued reset and
       enrollment link, in the same instance transaction that registers it.
     - Redemption refuses any community-issued reset or enrollment link while two or more
       communities exist, with the same answer as an expired link.
   - Even with one community, a community-issued reset or enrollment for an **instance-admin**
     account is forwarded (sec rev-2 recommendation).
4. A community-bound token under another community's path is refused as unknown.
5. Guest credentials are community-audience only (F1).

| Credential | Audience | Minted by |
| --- | --- | --- |
| Human session | instance | instance login, recovery redemption, instance-admin-issued links |
| Kept sign-in (ADR-012 amendment) | instance, operator class only with TOTP and protected storage | instance login |
| Community sign-in / device link result | that community | community operators (`act_as_members`) |
| Agent | one community | that community's owner or operator, through admission (§3.7) |
| Act-as, hook, setup | the community | the community |
| WS ticket | the community | the cell |

## 3.6 Session class, per-community authority and MFA

This answers S-M6: the #2989 and ADR-012 gates once roles are per community.

- **Session class** is computed at login from the **highest authority across the account's
  live links** plus instance admin. It is recorded on the instance credential with the
  factors used: password, TOTP, kept or not.
  - **Member class:** today's member session rules.
  - **Operator class:** today's operator rules: TOTP per the floor, idle-bounded, kept only
    with TOTP and protected storage.
- **Exercising owner or operator authority in community X** requires all three:
  1. the credential's class is operator and its recorded factors meet X's policy (the
     instance floor, or X's stricter `require_totp_for_operators`);
  2. a step-up proof bound to (credential, X), made after the grant and after X's current
     **authority epoch** for that principal;
  3. otherwise operator routes in X answer `reauth_required` with a reason, and member routes
     keep working.
- **The authority epoch** is a per-principal counter in X's database. It is bumped by any
  role grant or demotion in X, the owner mark, and a restore of X. It replaces today's
  role-change revocations (`store/roles.go:363-373`): **no community ever revokes an
  instance credential**. X revokes only its own shadow. A role change in B therefore has no
  effect in A (no cross-community DoS).
- **Session class is recomputed lazily.** When a principal's role rises in X, its existing
  member-class sessions cannot use the new authority until the person signs in at operator
  class or steps up into it. When the role falls, the epoch bump ends standing proofs.
- **Stepping up into the operator class is narrow** (revision 3, sec R2b). It is allowed only
  for a credential that already meets operator rules:
  - not kept, unless it was made with TOTP and protected storage (ADR-012);
  - never a phone bearer and never one that has held a push registration (#2875).

  Any other credential gets `reauth_required`, and the person signs in again at operator
  class. Operator idle bounds apply from the step-up onward.
- **Restore or import of X invalidates every recorded proof for X** (revision 3, sec R2c),
  whatever the restored file's epoch counters say.
  - Proofs are keyed to `COMMUNITY.restore_generation` in `instance.db`, which every restore
    or import of X bumps.
  - A proof records (credential, X, restore generation, epoch). It is void if either value
    differs.
  - A counter that the restored file rolls back to an old value therefore cannot revive an
    old proof.
  - Restore also revokes every shadow in X (terminal, §3.5). It sets
    `restore_generation_started_at`, so only instance credentials issued after the restore can
    mint a shadow in X. `SHADOW_REVOCATION` in `instance.db` keeps every earlier terminal pair
    terminal (revision 4, tech R3).
- **D14 (revised): a proof is per (credential, community),** because of the epoch. A proof
  made for A does not unlock B. This costs a multi-community admin one step-up per
  community per proof window. That is accepted for the security property.
- **Instance admin actions** need an instance-scoped proof on an operator-class credential,
  plus TOTP.

## 3.7 Recovery, deletion, agents, guests, account creation

- **Recovery** (ADR-018) is account-level. Requests go to the instance admins' topic. Resets
  follow §3.5 rule 3 and §3.8.
- **Account deletion and leaving.**
  - Leaving removes the link and disables the principal.
  - Deletion removes every link and tombstones the account.
  - **Deletion is refused while the account is the last signed-in owner of any community**
    (F11). The reason is shown only to the account holder.
- **Agent admission** (F4). Community X's owner or operator creates or admits an agent
  principal in X, which mints an X-bound credential. Nobody in X ever names or sees an
  instance agent account.
  - If the agent's human operator wants one agent account across A and B, they link the two
    community principals to one agent account with the claim flow (§7.2), proving control of
    both community credentials.
  - Agents never hold an instance-audience credential.
- **Guests** (F1): community-only principals with community-bound credentials, if guests
  return. No instance account.
- **Account creation (new D18).** ADR-009 open sign-up (`/v1/join/account`) and member-link
  redemption create **instance** accounts, so a community owner turning on open sign-up
  would override the instance's policy. The instance setting `account_creation` resolves
  this:
  - `via_community` (default): community member links and community open sign-up may create
    accounts, under an instance-wide rate limit;
  - `admins_only`: only instance admins create accounts, and community joins need an
    existing account.

## 3.8 Instance-admin actions on accounts (S-M3)

The following follow **break-glass rules**: fresh MFA, a reason, a row in the instance audit
and in each affected community's audit, and a notice to that community's owners and to the
account.
- An instance admin's **reset** of an account that holds owner or operator authority in any
  community.
- Its **disable** of such an account.
- **Disabling the last signed-in owner of a community** is break-glass *for that community*.

A reset or disable of a member-only account is audited in the instance audit and notifies
the account.

## 3.9 Break-glass (revised, S-M4)

**Purpose:** the last owner is gone, abuse, or a legal request.

**Rules:**
- The admin enters as a **break-glass principal**: a separate class in that community.
- Entry needs fresh MFA and a reason.
- It lasts 1 hour, extendable once, with a second reason.
- It is not available through MCP.

| May | May not |
| --- | --- |
| read the community's channels, members and audit | mint any credential, sign-in link, member link, invite or hook |
| moderate: remove messages, ban, remove members | grant `operator` or the owner mark to anyone; **remove or ban an owner who can still sign in** (revision 3) |
| **one** explicit action: transfer ownership to an existing, linked, enabled member with a live credential, who is notified | change the permissions document, ntfy topics, outbound settings or MFA policy |
| | decide approvals or run admin-door actions |

**Enforcement:**
- Anything the break-glass principal causes to be created is revoked at expiry. By the
  rules above there should be nothing, and the expiry check asserts it.
- Its full action list goes to both audits and to every owner and operator of the community.
- The community's admin pages show a banner while it is active.

**The recovery for the owner-guard write skew** (revision 5, decided 2026-12-23). The guard
that stops a removal or disable from leaving a community with no owner who can sign in is
read from `instance.db` inside the cell transaction, and is not atomic with an instance-side
disable of the other owner (04 §4.5.3). When both land, the community has no owner who can
sign in. Break-glass is the documented recovery for that state: an instance admin enters
and makes the one ownership transfer. P3 says so, and does not promise an atomic guard.

## 3.10 What each community owner is told

The community settings page says:
- "This community is hosted by <instance>. Its administrators cannot read your content or
  act in it through Conch without an announced, audited emergency access.
- They can suspend, export, restore or delete the community, and reset accounts with notice
  to you.
- The people who run the machine can read everything stored on it."

With §3.8 and §3.9 in place, the first sentence is true (security review, question 3).

## 3.11 Trust matrix (principal × operation), revision 2

Legend:
- ✔ allowed
- ◐ conditional (footnote)
- ✖ refused, with the same answer as for a non-existent object
- — not applicable

Communities A and B.

| Operation | Host | Instance admin (not a member) | Owner of A | Operator of A | Member of A | Member of A and B (S) | Agent in A | Agent in A and B | Break-glass in A | Anyone about B, not in B |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Read A's public channels | ✔ disk | ✖ | ✔ | ✔ | ✔ | ✔ | ◐ manifest | ◐ A credential | ✔ | ✖ |
| Read A's private channel | ✔ disk | ✖ | ◐ ADR-013 | ◐ | ◐ member | ◐ | ◐ | ◐ | ✔ (audited) | ✖ |
| Post in A | — | ✖ | ✔ | ✔ | ✔ | ✔ under /c/a | ◐ | ◐ | ✖ | ✖ |
| A's member directory | ✔ | ✖ (counts only) | ✔ | ✔ | ◐ | ◐ A only | ◐ | ◐ | ✔ | ✖ |
| Learn that an account is also in B | ✔ | ✔ | ✖ | ✖ | ✖ | self | ✖ | self | ✖ | ✖ |
| Exercise operator authority in A | — | ✖ | ◐ f | ◐ f | ✖ | ◐ f, A only | ◐ door | ◐ | ✖ | ✖ |
| Create a community | — | ✔ | ◐ a | ◐ a | ◐ a | ◐ a | ✖ | ✖ | ✖ | — |
| Delete or suspend A | ✔ | ◐ b | ◐ request | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | — |
| Change A's permissions or settings | — | ✖ | ✔ (f) | ◐ cells (f) | ✖ | ✖ | ◐ door | ◐ | ✖ | ✖ |
| Invite to A, mint member links | — | ✖ | ✔ | ✔ | ◐ | ◐ | ◐ door | ◐ | ✖ | ✖ |
| Issue a sign-in or device link for S | — | ✖ | ◐ A-audience only | ◐ A-audience only | ✖ | — | ✖ | ✖ | ✖ | ✖ |
| Issue a reset or enrollment link for S | — | ◐ c | ◐ forwarded (g) | ◐ forwarded (g) | ✖ | self | ✖ | ✖ | ✖ | ✖ |
| Remove or ban in A | — | ✖ | ✔ | ✔ | ✖ | ✖ | ◐ door | ◐ | ✔ | ✖ |
| Decide an approval in A | — | ✖ | ◐ `can_decide` + f | ◐ | ◐ | ◐ A only, community-qualified (§4.3 T12) | ✖ | ✖ | ✖ | ✖ |
| Read A's audit | ✔ | ✖ | ✔ | ◐ | ✖ | ✖ | ✖ | ✖ | ✔ | ✖ |
| Download A's file | ✔ | ✖ | ◐ | ◐ | ◐ | ◐ | ◐ | ◐ | ✔ | ✖ |
| Join A's voice | — | ✖ | ✔ | ✔ | ◐ | ◐ | ◐ | ◐ | ✖ | ✖ |
| Use an instance route with an A-audience credential | — | — | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ |
| Export A | ✔ | ◐ d | ◐ secrets stripped (d) | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ |
| Restore A | ✔ | ◐ step-up, audited, owners notified | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ |
| Break-glass into A | ✔ | ◐ e | — | — | — | — | ✖ | ✖ | — | — |
| Reset or disable an account with authority anywhere | ✔ | ◐ c | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | — |
| Delete own account while last signed-in owner of A | — | — | ✖ | — | — | — | — | — | — | — |

Footnotes:
- a. The instance setting `community_creation` (D6).
- b. An owner request plus a hold, or break-glass. Both audits; owners notified.
- c. Break-glass rules (§3.8) when the account holds authority anywhere. Otherwise audited
  and the account is notified.
- d. Owner-started exports strip every secret table. An instance-admin export never carries
  the secrets of an account with any other live link (§7.3).
- e. §3.9.
- f. An operator-class credential whose factors meet A's policy, plus a fresh per-(credential,
  A) proof after A's authority epoch (§3.6).
- g. Once a second community exists, this files a recovery request to the instance admins and
  always answers "forwarded" (§3.5 rule 3).

## 3.12 Externally managed grants (revision 5, managed-host gap 1)

Decided 2026-12-23 (Nick) as a design requirement before the build. ADR-024 Decision 16's
tenancy contract lets a managed host run a multi-community instance. Local revocation
already works once the instance learns of a removal. What was missing is how the instance
shows that a grant it did not issue is **still current** when someone uses it. This section
states the requirement. The mechanism, and the rest of the managed-host work (management
automation, media limits, usage records, the export format), are deferred to a managed-host
phase.

**Requirements:**
1. **Opt-in.** Nothing here applies to an instance that has no external manager. Standalone
   self-hosting and the build gate are unchanged.
2. **Marked.** A grant made on an external manager's instruction (a membership link, and the
   role it carries) is marked as externally managed, naming its manager
   (indicatively `MEMBERSHIP_LINK.managed_by`, 04 §4.1; the mechanism is left to #3260). Grants issued independently in the instance
   carry no mark and keep working exactly as without a manager, whatever the manager's state.
3. **Checked for freshness** at each point where access starts or is extended:
   - direct sign-in;
   - credential renewal;
   - WebSocket reconnect;
   - media admission (the issue of a LiveKit token).
4. **Refused when not confirmed.** When the instance cannot show that a marked grant is
   current, new access under that grant is refused, fail closed. That includes the manager
   being unreachable. A refusal is per grant: the same account's unmarked grants in other
   communities are unaffected.
5. **Existing safeguards kept.** Media and recovery protections of ADR-024 and ADR-018 apply
   unchanged to marked grants.

**Isolation:** T35, I-52 (04).
