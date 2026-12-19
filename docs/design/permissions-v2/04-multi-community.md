# Permissions v2, part 4: multi-community instances (ADR-024)

Status: **Proposed, 2026-12-18.** Issue #3076; epics #2265 (Permissions V2) and #3017 (multi-community).
Decisions it rests on (Nick, 2026-12-18, recorded on #2265 and #3017):
- ADR-024 is accepted. Its text moves from `docs/adr/drafts/` to `docs/adr/` in a separate PR.
- Phases B3–B7 of [03-design.md](03-design.md) are approved. B3 and B4 wait for the voice freeze to lift (#2641). B5, B6 and B7 may start now.
- The multi-community build (ADR-024's C) still follows D0 and the P1 spike.

Baseline: `main` at `d7e27282`. The shipped phases were read in code: B1 (`store/setup_choice.go`, migration 69, `permissions_setup.go`, the `--members` flag in `cmd/conchd/operator.go`), B2a (`store/approval_gates.go`) and B2b (`store/member_link_requests.go`, migration 75, `link_requests.go`).
Inputs:
- [03-design.md](03-design.md), the target design and phases;
- [ADR-024](../../adr/ADR-024-multi-community-instances.md), revision 4, accepted 2026-12-18;
- [multi-community-instances.md](../multi-community-instances.md) (D0–D20);
- [multi-community/03-identity-authz.md](../multi-community/03-identity-authz.md) (roles, break-glass, trust matrix);
- [ADR-014](../../adr/ADR-014-fixed-roles-configurable-permissions.md) with its A1–A4 amendment;
- [feature-flags.md](../feature-flags.md) §2.2.

This document is design only. It changes no code, no `pkg/schema` shape and no ADR text.

## 0. Summary

- **Everything in Permissions V2 is per community.** Every catalog permission (twelve now, thirteen after B3), the permissions document, the setup choice, brakes, links, link requests, the gate registry, limits, agent grants, sponsors, temporary rooms, preview and the admin views all apply inside one community. None of them becomes an instance permission.
- **The instance admin is a separate layer.** It is one fixed role with no catalog, no cells and no permissions document. It holds no community authority (ADR-024 decision 8). It meets V2 at these points (§3.1 lists them all):
  - it **creates a community** and names its first owner, who then makes the setup choice;
  - it **resets** an account's sign-in and **restores** a community, both under break-glass rules (§3.2);
  - it sets **ceilings**: per-community quotas, which sit over the community's own limits, inside the host flags' instance-wide totals (§3.6);
  - it sets **`account_creation`**, which bounds what a member link can do;
  - **account disable**: one rule, read by `permittedTx`, makes a principal whose account is disabled, deleted or unlinked hold nothing in that community (§3.5).
- **Break-glass** reads, moderates and transfers ownership once. It never changes policy, decides an approval, sponsors an agent or mints anything. It mostly takes away, but the instance layer isn't take-away only: break-glass's ownership transfer, and the instance admin's reset (followed by signing in) and restore, can each add authority. §3.2 lists these three and their safeguards (TOTP, step-up, both audits, notices). Break-glass is also a **protected target**: no community role can act on it or as it.
- **Single mode is unchanged.** One community runs exactly what 03-design specifies. The shipped phases (B1, B2a, B2b) behave byte for byte as they do today, and a single-mode server has nothing new to configure. The few items marked **now** in §5 are additive parts of phases not yet built.
- **The phases are built now, in single mode.** They don't wait for the multi build. They follow six rules (§6), so a community cell inherits each phase without rework.
- **No wire change is breaking.** One additive vocabulary value is recommended for B5 (§7).

## 1. The layers

| Layer | Who | Holds | Never holds |
| --- | --- | --- | --- |
| **Host** | whoever runs the machine and `conchd` | everything on disk; host commands (`bootstrap-operator`, `operator recover`, `communities enable/disable`, `community create/import/export/restore`); `conchd serve` flags | nothing is withheld (03-identity-authz §3.1); owners are told so (§3.10) |
| **Instance admin** | accounts marked in `instance.db`; TOTP always; a step-up for every action; never over MCP | community lifecycle, quotas, instance settings, accounts, the instance audit, break-glass entry | any community's content, members, settings, permissions, approvals or credentials, except through break-glass, and apart from the three exceptions of §3.2 |
| **Community roles** | owner, operator and member principals in one community's database | ADR-010 and ADR-014, with V2's cells, brakes and grants, evaluated in that community | anything instance-level; anything in another community |
| **Per-channel and per-room standing** | channel managers, `can_decide` holders, temporary room owners | 03-design §3.4, §6.5, inside one channel or room | anything outside it |

**Does anything have access to everything?** (Nick, 2026-12-17.) Yes: the **host**. It restarts, upgrades, backs up, recovers, and can read every file. Inside the app, nothing has it. An owner of every community, such as Nick on his own instance, uses ordinary owner standing in each one. That is one step-up per community (D14), not a superuser. Question QM1 (§9) asks whether to keep this.

**One person, several layers.** An account can be an instance admin and also an owner in some communities. The layers never add together:
- instance-admin standing grants nothing inside a community;
- community standing grants nothing at the instance;
- in a community where the account holds no role, the only way in is break-glass.

## 2. Scope of each concept

Scope values:
- **community**: stored in the community's database and evaluated there;
- **instance**: stored in `instance.db`;
- **account**: on the instance account, and applying in every community the account is linked to.

### 2.1 Roles and standing

| Concept | Scope | Instance admin | Break-glass |
| --- | --- | --- | --- |
| Owner mark | community; owner protection counts owners with a live link and credential (ADR-024) | Names the first owner when it creates a community. After that it can't grant or remove the mark. A reset or disable of an owner's account follows break-glass rules, and so does disabling a community's last signed-in owner (03-identity-authz §3.8). | One transfer to an existing, linked, enabled member with a live credential. It can't remove or ban an owner who can still sign in. |
| Operator | community | Can't grant or demote. An account reset or disable follows break-glass rules. | Can't grant or demote. |
| Channel manager, `can_decide`, creator rights (03 §3.4) | one channel in one community | none | It can't set `manages` or `can_decide`. It may remove a manager from a channel (moderation). |
| Temporary room owner (B3) | one room in one community | none | It may end the room. It is never eligible for ownership. |
| Instance admin | instance; one fixed role; no catalog | n/a | n/a |
| Break-glass principal | one community, for 1 hour; a protected target (§3.2) | It enters with fresh MFA and a reason, and reaches the principal only through its own instance credential. | n/a |
| Agent | community: the principal, its manifest and its credentials. Its agent account in `instance.db` never holds an instance credential (F4). | none | Can't create agents, grant to them or sponsor them. |

### 2.2 The permission catalog

Every permission is **community-scoped**. The reason is the same for each: the permission authorizes an act on community data, and ADR-024 makes ADR-014's document per community. The table lists only what changes in meaning under multi.

| Permission | Scope | What changes under multi |
| --- | --- | --- |
| `create_public_channels`, `create_private_channels` | community | none |
| `make_member_links` | community | A link admits people to this community only. Whether redeeming it may **create an instance account** is decided by `account_creation` (D18), not by the cell. |
| `see_member_directory` | community | The directory lists this community only. There is no instance directory (D7). |
| `use_voice`, `share_screen`, `use_camera` | community | Tokens are minted by the cell, for rooms under the community's prefix (D11). The instance's voice quotas are a ceiling over the community's caps. |
| `manage_members` | community | Disabling acts on the **community principal** only. Account disable is an instance-admin act (§3). |
| `act_as_members` | community | Everything it mints has this community as its audience (ADR-024 decision 7). Once two communities exist, its reset and enrollment links are forwarded to the instance admins. A reset or enrollment of an **instance-admin account** is always forwarded, even with one community (decision 7). |
| `manage_channels` | community | none |
| `change_server_settings` | community | It means **community settings**. It never reaches an instance setting. It may tighten an instance floor where ADR-024 allows it (`require_totp_for_operators`, choosing ntfy topics within the allowlist). The wire name stays. |
| `read_audit_log` | community | It reads the community audit, including the rows the instance mirrors into it (§3.3). It never reads the instance audit. |
| `create_temporary_rooms` (B3) | community | The room count is also bounded by the instance's per-community voice quota. |

**No instance-scoped permission is added.** The instance admin is one fixed role. A catalog and cells for one role would be machinery with nothing to configure. ADR-014 already rejects roles that are numbers or lists.

### 2.3 Other V2 concepts

| Concept | Scope | Instance admin | Break-glass |
| --- | --- | --- | --- |
| Permissions document (cells, revision, presets) | community | none: it can't read or write the document | read only |
| Setup choice (B1) | community. A new community starts `pending`, and its first owner answers. | It can't answer (QM4). | can't answer |
| Brakes `may_invite`, `voice_allowed` | community principal | none. Account disable is its own lever. | may apply; never lifts (QM3) |
| Member links and invites | issued by the community; redeemed at `/v1/instance/codes/{code}` (ADR-024 decision 9) | Sets `account_creation`. Can't mint or close a link. | may close links and pause invites; never mints or resumes (QM3) |
| Open sign-up and admission | a community switch, bounded by `account_creation` | sets the bound | none |
| Invite rate limits and allowance | per community (cell state, ADR-024 decision 5), plus an instance-wide account-creation budget (D18), drawn in fair shares (§3.6) | sets each community's share | none |
| Link requests (B2b) and the link-request channel | community | none | Can't decide or claim. Open requests expire as usual. |
| Gate registry and I9 (B2a) | community database; each cell checks its own schema | Its decisions are not approvals: recovery and account actions are step-up instance acts. | never decides, ordinary approvals included |
| Limits block (B6), temporary-room quotas (B3) | community values, under the community's instance quota, inside the host flag (§3.6) | sets the per-community ceiling | none |
| Member profiles (B6) | community | none | none |
| Agent grants, voice grants (B4) | community manifest | none | none |
| Sponsor and grant ceiling (B5) | community: the sponsor is a human principal of the same community. The ceiling reads only that community's rights. | Disabling the sponsor's account pauses its agents in each community (§3.5). | never a sponsor; can't reassign |
| Scope re-approval and its channel (B5) | community | none | can't decide |
| AI administrator and the door | community | none. The door has no instance action. | It can't run door actions. |
| Membership provenance `via` (B5) | community | n/a | Any membership row it creates carries `break_glass`. That never counts toward a ceiling, and is removed at expiry and stripped at import and restore (§7). |
| Operator private-channel join notice (B6) | community | n/a | Break-glass reads get the same notice, plus the banner and both audits (03-identity-authz §3.9). |
| Temporary rooms (B3) | community; room names under the community prefix | sets the voice quota | may end rooms; never joins voice, owns a room or keeps one alive |
| Preview, who-can-and-why (B7) | community | not offered | not offered: it reads directly instead |
| Permission audit view (B7) | community audit, plus mirrored instance rows about this community | reads the instance audit only | its acts appear in this view |
| Requests inbox (B7) | community: link and scope requests. Recovery requests move to the instance console once a second community exists. | owns the recovery queue | none |
| Sign-in, MFA, session class, recovery | **account** (instance) | resets and disables, under break-glass rules where the account holds authority | none |

### 2.4 Invariants by layer

| # | Layer | Note under multi |
| --- | --- | --- |
| I1, I2 | community | Each community's owner makes its own choice and sees its own "who can invite". |
| I3 | community and instance | Community writes re-read inside the cell's transaction. An instance-admin write re-reads instance-admin standing inside the `instance.db` transaction. A write to both databases follows the write-order table (ADR-024 decision 10). |
| I4 | community | No path yields more than its caller holds **in that community**. Rights held elsewhere never count. |
| I5 | community | Stale authority also ends on an authority-epoch bump (03-identity-authz §3.6). |
| I6, I10, I12 | community | An agent is a community principal. Its grants, sponsor, mark and media audit live in that community. In multi, the LiveKit attributes gain `conch.community` (05-media §5.1; P6). |
| I7 | community, with the instance ceiling shown | The limits an owner relies on include the instance's ceiling (§5, B6). |
| I8 | community | The consequence preview covers this community only. |
| I9 | community | Approvals, gates and deciders are per community. Decisions name their community (ADR-024 decision 9). A break-glass principal never decides. A principal whose account is disabled, deleted or unlinked holds nothing, so its votes stop counting and credentials it issued stop deciding (§3.5). |
| I11 | community | A room never widens access beyond its community. |

## 3. The instance-admin layer

### 3.1 What it does

The instance admin's actions are ADR-024 decision 8 and D4. None is reachable over MCP. Each needs TOTP and a step-up, and each is written to the instance audit.

| Action | Effect on V2 state |
| --- | --- |
| Create a community, naming an existing account as its first owner | The new community database starts with `setup_choice = pending` and no frozen cells (§4, B1). |
| Suspend, delete (7-day hold) | Suspension ends access. Deletion holds for 7 days. |
| Restore | **Follows break-glass rules** (§3.2): fresh MFA, a reason, both audits, and a notice to the owners. The rules for P7 are below the table. |
| Set per-community quotas | These become ceilings on the B6 limits and the B3 temporary-room quotas (§3.6). |
| Set `account_creation` and `community_creation`; raise the MFA floor | These bound community choices. They never write a community cell. Lowering the floor and editing the outbound allowlist are host-only (§3.3). |
| Disable an account | The person holds nothing in any community linked to the account (§3.5). Break-glass rules apply when the account holds authority anywhere. |
| Reset an account's sign-in | Ends its sessions everywhere (auth generation, D9). No V2 state changes. Break-glass rules apply when the account holds authority anywhere: a reset lets the admin sign in as that account (§3.2). |
| Answer recovery requests (once a second community exists, and always for an instance-admin account) | ADR-018 as amended. These are not approvals, so the gate registry doesn't hold them. |
| Enter break-glass | §3.2. |

**Restore, as P7 builds it:**
- **Source.** In the app, only this community's own backups that the instance made. Raw files are host-only (§3.3).
- **Authority diff** of the owners, operators, cells, brakes, manifests and sponsors, old file against restored: **counts** in the instance audit and **detail** in the community audit. The instance admin can't read the permissions document (§2.3), so the detail stays out of the instance audit.
- **The community audit survives.** The swap replaces the file that holds the community audit, and owners can't read the instance audit. So after the swap, every row mirrored into this community since the backup (break-glass entries and acts, resets, disables, earlier restores) is re-mirrored from the instance audit. Only then is the restore row written.
- **The outgoing directory is held for 7 days,** as deletion is, so the host can reverse the restore and the old audit can be reviewed.
- **Approvals and links.** Restore bumps the restore generation and voids every proof (D9). Pending approvals expire, as at import. Every registered gate's consequences that haven't run are voided (§7.2). Every principal is marked as having no live link until it is claimed or its link is verified (§3.5).

### 3.2 Break-glass and V2

Break-glass is 03-identity-authz §3.9, unchanged. In V2 terms it **mostly takes away**, which mirrors the door's rule that applying a brake is direct and lifting one is gated (03 §0):

| May | May not |
| --- | --- |
| read channels, members, the audit and the permissions document | change any cell, preset, profile, limit, setup choice or setting |
| remove messages; ban or remove members (but not an owner who can still sign in) | grant a role, `manages` or `can_decide`; sponsor or reassign an agent; write a manifest |
| apply `may_invite` or `voice_allowed`, close member links, pause invites (QM3) | lift a brake, resume invites, mint a link, claim a link request |
| end a temporary room | join voice, own a room, or count as a room's occupant |
| transfer ownership once | decide, vote on or refuse any approval, ordinary or gated; run door actions |

**Three exceptions: where the instance layer can add authority.** "Takes away" isn't the whole story. These three are accepted under break-glass rules. They are protected by TOTP, a step-up, a reason, both audits and notices to the owners and the account. They aren't made impossible.
1. **The ownership transfer is a grant.** It also composes with disabling the owners' accounts: disable them, then transfer.
2. **Reset, then sign in.** An admin who resets an account can sign in as it, with its authority in every community, including approval decisions recorded under that principal.
3. **Restore** brings back the backup's authority: roles, owner marks, cells, lifted brakes, manifests and sponsors. In-app restore follows break-glass rules and writes an authority diff to both audits (§3.1).

**Enforcement, actor side.** The break-glass principal is its own principal class. Today's code has to place that class explicitly at each point below; none of them may simply fall through:
- `permittedTx` answers false for every catalog permission;
- the deciding transaction refuses the class before clause (a) of I9;
- the B5 route table gains `break_glass: allowed | refused` per route, with refused as the default, pinned by `TestRouteTable`;
- the B5 manifest-write and sponsor paths refuse the class.

The moderation routes it may use are listed by name in the P4 issue.

**Enforcement, target side: a protected target.** Target protection today is keyed on the owner mark only (`store/credentials.go`, `hooks.go`, `bans.go`, `members.go`). A break-glass principal isn't an owner. Without these rules, an operator with `act_as_members` could mint a credential for it and inherit its reach, ownership transfer included, and a `manage_members` holder could disable or ban it:
- **Only one way in.** The principal is reached only through the entering admin's own instance credential. The router checks the live `BREAK_GLASS` row and the instance-admin mark **on every request**, so revoking the admin, disabling its account or reaching expiry ends the session at once.
- **Nothing in the community resolves to it.** No community-audience credential, link or hook ever does.
- **Every community role is refused it as a target** of: act-as, a credential, a sign-in or device link, a hook, a reset, a role, the owner mark, `manages`, `can_decide`, sponsorship, a brake, disable, remove and ban. Each refusal answers as for a non-existent principal.

**[Nick: approval-path]** P4's placement of the class in `permittedTx`, the standing functions and the deciding transaction is approval-path (ADR-014's consequences and A2). It ships with the full request → notify → resolve → audit test, including the break-glass decider and target arms.

### 3.3 In the app versus host-only

The issue asks which instance settings are editable in the app. This is QM2's recommendation:

| Setting or act | Where | Why |
| --- | --- | --- |
| Create, suspend or delete a community; per-community quotas | app (instance console) | routine, audited, reversible or held |
| Restore a community | app, from this community's own instance-made backups only, **under break-glass rules** (§3.1); or host | it brings back the backup's authority (§3.2, exception 3), so it is neither routine nor reversible. Kept in the app so that recovery doesn't need a shell. |
| `account_creation`, `community_creation` | app | policy; narrowing is safe; audited |
| Raise the MFA floor | app | only tightens |
| Lower the MFA floor | host only | weakens every community at once |
| Outbound allowlist (ntfy servers, future URLs) | host only | an outbound URL is a server-side request surface (D19) |
| Grant instance admin | host only (the first one, and every later one) | highest blast radius; rare |
| Revoke instance admin | app, by another instance admin; or host | It takes away, but what it takes away is oversight, so **every instance admin is notified**. |
| Account reset or disable; recovery | app | ADR-018 as amended; break-glass rules |
| LiveKit, listen addresses, TLS, data directory, `CONCHD_TOTP_KEY`, translation provider, `--auth`, `communities enable/disable`, import/export of raw files, `operator recover` | host only | process configuration, outside the app (ADR-024 decision 15) |

**Mirrored audit rows.** Every instance act that touches a community writes a row to that community's audit as well, and the community's permission audit view (B7) shows those rows. That covers break-glass entry, each break-glass act, quota changes, suspension, restore, and resets or disables of the community's members.

### 3.4 MCP

- No instance-admin action and no break-glass action is reachable over MCP.
- Agents never hold an instance credential, so `/v1/instance/*` refuses them by audience (03-identity-authz §3.5).
- The AI-admin door's catalog (`admin_actions.go`) is all community actions. Two of them, `list_recovery_requests` and `issue_recovery_reset_link`, answer with ADR-024's uniform "forwarded" result before any approval is raised: once a second community exists, and **always** for an instance-admin account, even with one community (ADR-024 decision 7).
- V2's agent rules (I6, I10, I12, §5 of 03-design) apply inside each community, unchanged.

### 3.5 Account state fails closed (QM8)

**One rule, in place of a list of triggers.** A principal whose account is disabled or deleted, or whose link isn't live, **holds nothing in that community**. `permittedTx` and the live-member predicate answer it. Every check made by reference, not only the caller's own, therefore inherits it:
- the issuer of a deciding credential (`checkDeciderAuthorityTx`);
- standing votes in the quorum recount (`countHoldersTx`);
- B2b's approver re-check;
- B5's sponsor at use;
- the act-as issuer rule for agent voice (B4);
- room-owner eligibility (B3).

The V2 consequences follow from the rule: agents are paused as a lost sponsor's, the member links the person made close (requested ones included), and rooms they own transfer.

**A cell-side marker.** The instance's fan-out writes a marker on the cell's principal row (for example `account_inactive_at`). `permittedTx` reads it, so the rule never needs a call to `instance.db`. It gets a row in the write-order table (04-data-model-threats §4.5):
- the instance write comes first: the account is disabled or unlinked, and the router refuses at once;
- then each cell writes the marker and runs the consequences above;
- **"No live link" is the default.** Import and restore mark **every** principal in the file. A claim, or a link that the instance verifies in both directions, clears the mark. A principal the file brings back with no account behind it (an unclaimed sponsor, or an approver removed after the backup) therefore holds nothing, and doesn't fall back to the role in the file;
- **repair:** when a cell opens, before it serves, it iterates **the cell's principals**. It marks every one whose link `instance.db` doesn't show as live with an enabled account, and replays the consequences. It clears the mark only for a live link. That covers a crash between the two writes, and a cell that was suspended, quarantined or restoring at the time. A crash-injection row is added to I-42 (follow-up F4).

**Re-enable restores nothing.** Re-enabling the account clears only this marker. A community's own disable or brake stays. Paused agents stay paused until an owner enables them (03 §5.0, §9 B5). Closed links stay closed. Transferred rooms stay transferred.

**[Nick: approval-path]** The rule changes `permittedTx`, the standing functions and the deciding transaction. It ships, in P3 or P4 (whichever first adds account links to cells), with the full request → notify → resolve → audit test, including a disabled account's standing vote that stops counting.

Single mode has no accounts, so the marker is never written and every answer is today's.

### 3.6 Limit stacking

**Two kinds of limit.**
- **Aggregate limits** count the whole instance: temporary rooms at once, link redemptions, account creations, voice rooms and publishers. For these the **host flag is an instance-wide total**, checked against a counter across every cell. Adding a community therefore never adds quota, whatever `community_creation` allows. Each community draws at most its **fair share**: its instance quota if one is set, otherwise the total divided by the number of active communities, rounded up (ADR-024 decision 5's instance budget with fair share). This applies to the account-creation budget too, so one community can't use up sign-ups for all.
  - **Dilution.** The default share shrinks each time a community is added. With `community_creation` at its default, instance admins only, that is acceptable. If it is ever opened wider, creating empty communities would starve the others; the answer then is **explicit instance quotas** per community, which the default share doesn't override.
  - **The community count shows.** The limits block's `ceiling` (B6) shows a community's operators its share, total ÷ N, so they can work out how many communities exist and see when one is added. D13 promises no public community list, and this isn't one: it is a count, visible only to that community's operators. It is accepted. An explicit quota hides it.
- **Per-person limits** count one principal in one community: the link allowance, channels per member, rooms one person owns. For these the host flag bounds each person in each community. A person in N communities has N allowances; the account-creation budget bounds what that can add.

**Effective value.** Each layer is normalized first, then the smallest is taken, at read time (§5.4):

| Layer | 0 | Absent | Unreadable |
| --- | --- | --- | --- |
| Host flag | none allowed | the documented default | `conchd` refuses to start (feature-flags §3.1) |
| Instance quota | none allowed | the fair share (aggregate) or no instance bound (per-person) | refuse the act (fail closed) |
| Community limit (B6) | none allowed | the default (03 §3.3) | refuse the act (fail closed) |

"0 means none" is stated for every layer because some code reads 0 as "no bound" (03 §3.3). Every such reading is made explicit and pinned by a test.

## 4. Shipped phases under multi

When a server goes multi (`communities enable`), today's `conch.db` becomes the default community's database **unchanged**. Every V2 table and row moves with it. Enable runs no permissions migration. A single-mode server runs none of what follows: each item is either multi-only code (the router, cells, the instance console, break-glass) or today's check, read in the one community.

### 4.1 B1: setup choice, freeze, warnings

- **The default community** keeps its stored choice and frozen cells.
- **A new community** gets a fresh database through every migration, including 69. At that point it has no history, so it records `pending` with no cell rows. Its first owner answers on the card, in the CLI or at `PUT /c/<slug>/v1/permissions/setup`. "Owner only, once, in one IMMEDIATE transaction" reads that community's owner mark.
- **An imported database** from an older schema runs migration 69 with history, so it freezes as `existing`, as any upgrade does.
- **`--members`** stays on `bootstrap-operator` for the default community. A host command that creates a community may take it too (QM4).
- **Recent authentication** on the setup route becomes the per-(credential, community) proof (D14).
- **The warning** `member_links_while_invite_only` keeps its meaning. With `account_creation = admins_only`, members still bring in people who already have accounts, so the "Who can invite" line stays true.
- **`GET /v1/join` and the sign-in page** stay as B1 left them, for the default community. Under `/c/` they are off unless the community opts in to a public join page (D13).

### 4.2 B2a: gate registry

- The registry is code. The schema it checks is per community database.
- `CheckApprovalGateCoverage` runs when each cell opens. A failure **quarantines that cell** (ADR-024 decision 5), not the instance. Every cell runs the same binary and schema, so in practice they would all fail together.
  - A cell leaves quarantine **only by passing the same check when it next opens**. No console or host override skips it.
  - ADR-014 A2 says the check "stops the server". Reading that per cell needs one line in ADR-024's ADR-014 amendment, in an ADR PR (§10, follow-up F1).
- The decision-time re-scan reads the deciding cell's schema.
- `instance.db` has no approvals table, so the registry has nothing to cover there. A future instance-level approval would need its own registry and an ADR.
- The `admin_actions` entry is unchanged. Its two recovery actions are no longer raised once a second community exists, nor ever for an instance-admin account (§3.4).
- I9's "the requester can't decide unless an owner" means an owner **of that community**.
- The break-glass refusal is added in P4 (§3.2), with a row in `TestGatedApprovalSelfDecisionRefused`.

### 4.3 B2b: member link requests

- Requests, the link-request channel, the clamps, the claim and the approver re-check are all per community.
- The "one open request, five a day" limit counts per community principal (QM5).
- A claimed link is an ordinary invite. In multi, its code is indexed and redeemed through `/v1/instance/codes/{code}`, and redeeming it creates an account only as `account_creation` allows.
- The approver re-check reads `manage_members` in the link's community. An approver whose account is disabled, deleted or unlinked holds nothing (§3.5), so the re-check fails.
- Import and restore void approved but unclaimed requests, with every other gate's unrun consequences (§7.2).

### 4.4 Single mode

Unchanged. The existing B1, B2a and B2b tests stay as they are. Multi adds its own tests in `e2e/communities` (§8).

## 5. Phases B3–B7

Each phase is built in single mode now, under the rules of §6, and merged complete. No phase merges behind a flag (feature-flags §2.2). "Per community" below is what a cell inherits once multi exists; the multi phases (P2–P7) build that part, not B3–B7. The items marked **now** are the exception: a B phase writes them once, so that nothing needs rewriting later.

### 5.1 B3: temporary rooms (permissions)

Waits on the voice freeze (#2641). B1 is done.

- **Per community:**
  - the permission, the lobby, the settings (`enabled` and quotas), room ownership, transfer, retention and the refusals;
  - quotas, bounded by the community value, the community's instance quota or fair share, and the host flag's instance-wide total (§3.6);
  - room names under the community's LiveKit prefix;
  - closed-room messages readable by that community's `manage_channels` and `read_audit_log` holders, and by break-glass;
  - break-glass may end rooms, but never joins, owns or keeps one alive.
- **Scope changes:**
  - **now:** the quota check reads one function, `temporaryRoomCeilingTx`. In single mode it returns the host flag. Multi makes it apply §3.6, with no second implementation;
  - **now:** the UI copy says "temporary rooms in this community at once" instead of "on the server". In single mode the community is the server.

### 5.2 B4: agent voice and video

Waits on the voice freeze (#2641). B1 is done.

- **Per community:**
  - grants, `agentMediaHeld`, marks, the media audit and rotation;
  - the act-as issuer rule reads the issuer's rights in the same community; act-as credentials are community-audience anyway;
  - "owner-only granting" means the owner of that community.
- **Scope changes:**
  - **adds** the voice part of B5's delegation (the sponsor grants within the ceiling, with re-approval), if B5 has merged first (QM6). That puts a gated approval in B4, so **B4 with the delegation is [Nick: approval-path]** (03 §11 said B4 "isn't approval-path", which held only without it). It ships with the full request → notify → resolve → audit test: the voice-grant arms of `TestAgentScopeRequestFullChain`;
  - **now:** B4's identity mismatch check (03 §5.2, "Marking") compares a fixed list of attributes, so that P6 can add `conch.community` (05-media §5.1) to the list. P6 treats an absent attribute as the default community. `communities enable` is offline and drops every connection, so no agent connected before enable is ever judged against the new attribute.

### 5.3 B5: agents first-class

Can start now. B2 is done.

- **Per community:**
  - the sponsor is a human principal of the same community;
  - the ceiling reads that community's rights only;
  - the scope re-approval channel, the route policy and the dual-identity audit;
  - the fixture agent: `conchd agent fixture [--community <slug>]`, defaulting to the default community.
- **Scope changes:**
  - **removes** "relax B4's owner-only voice grant to the sponsor". It moves to B4, because B4 waits on the freeze (QM6);
  - sponsor loss reads the sponsor's rights through `permittedTx`, so §3.5's rule (account disabled, deleted or unlinked: holds nothing) covers it with no trigger of its own. In single mode this is today's disable and removal (QM8);
  - **now:** `break_glass` is in the `via` vocabulary from B5's first version (§7.1);
  - **now:** the route table gains a `break_glass` column next to `agent`, refused on every route until P4 says otherwise (§3.2);
  - the sponsor backfill's "else the owner" means the community's lowest-id enabled owner. Stating it makes the default community and an import agree.

### 5.4 B6: profiles, limits, operator joins

Can start now. B1 is done.

- **Per community:**
  - the profile, the limits block and the operator-join notice;
  - a limit's effective value follows §3.6: each layer normalized (0, absent, unreadable), then the smallest taken at read time;
  - break-glass reads get the same notice as an operator join.
- **Scope changes:**
  - **now:** each limit in the limits block gains an optional `ceiling`, so an owner sees the effective bound (I7). In single mode the ceiling is the host flag;
  - **now:** limit reads go through one function per limit, as B3's quota does.

### 5.5 B7: admin UX, split in two

- **Per community:**
  - one admin panel per community, separate from the instance console (P4, not B7);
  - who-can-and-why and the dry-run;
  - the permission audit view, including the mirrored instance rows (§3.3);
  - the requests inbox, for link and scope requests. Recovery requests leave it once a second community exists.
- **Scope change: the split** (QM7). The original order, "after B2 + B3 + B5 + B6", would hold all of B7 behind the voice freeze.
  - **B7a**, after B5 and B6: the permissions page, the dry-run, who-can-and-why, the requests inbox and the permission audit view.
  - **B7b**, after B3: the temporary-room rows, warnings and audit filters.
  - **now**, in both: every view names its scope in its heading ("Permissions in <community name>"). In single mode that is the server's name.

### 5.6 Order

```
Now (voice freeze in force)
  B5 agents first-class            (approval-path)  ─┐
  B6 profiles, limits, op joins                      ├─> B7a admin UX
                                                     ┘
After the freeze lifts (#2641)
  B3 temporary rooms               (approval-path)  ──> B7b room views
  B4 agent voice and video         (+ B5's voice delegation if B5 is in: approval-path)
Multi build (after D0): P2–P7 give each phase its cell version, with no phase rework
```

B5 and B6 can run in parallel: they touch different tables and routes. B3 and B5 both add a column to the route table (`temporary_room`, `agent` and `break_glass`), so whichever merges second rebases on the first.

## 6. Rules every phase follows now

These rules keep each B phase cheap for a cell to inherit. Each costs nothing in single mode, and each phase's PR states that it follows them:

1. **All state lives in the community database** (today's `conch.db`). No V2 phase writes `instance.db`, and none adds an instance setting.
2. **No new process-global state without a class.** A limiter, cache or worker is keyed by the store it serves. Today there is one store, so this costs nothing. ADR-024 decision 5 classifies the existing ones (for example `inviteLimits`) later. A new one is born classified.
3. **Host flags are ceilings, read through one function per limit** (B3, B6). P2 changes that function to apply §3.6, not its callers.
4. **New routes are community routes:** relative to the server root today, mounted under `/c/<slug>/` later. No V2 route is ever an instance route.
5. **No new MCP tool reaches past the community.** The AI-admin door gains no instance action.
6. **Audit stays in the community audit.** A row that names a person uses the community principal id, never an account id.

## 7. Wire, schema and migration

### 7.1 Wire and schema implications

None needs a version bump. Each change goes through the `schema-change` skill in its own phase.

| Change | Phase | Kind |
| --- | --- | --- |
| No new permission. `change_server_settings` keeps its wire name and gains "community settings" in its doc comment. | doc only | additive (wording) |
| `ChannelMemberV1.via` includes `break_glass` from its first version | B5 | additive (a value in a new field) |
| Optional `ceiling` on each limit in the limits block | B6 | additive |
| Route-table columns `agent` and `break_glass` | B5 | internal, not wire |
| LiveKit attribute `conch.community` on agent and human tokens | P6 | additive (token metadata, not a `pkg/schema` shape) |
| `community` on decision and door-run requests; `409 community_required` | P3/P5 (ADR-024 D12) | additive, already signed off |
| Instance shapes (settings, quotas, break-glass, instance audit) | P3/P4 | new versioned names (`conch.instance_settings.v1` and so on), not mutations |
| Mirrored instance audit actions in the community audit, including restore's authority diff | P4 | additive vocabulary |
| Cell-side account marker (§3.5) | P3/P4 | internal column, not wire |
| Link request, scope request, permissions, setup and temporary-room shapes | — | unchanged: the community comes from the path, not the body |

**Breaking:** none. A change that turns out to need a bump stops and goes to Nick (**[Nick: schema bump]**).

### 7.2 Single to multi

| Step | V2 state |
| --- | --- |
| `communities enable` | `conch.db` becomes the default community's database unchanged: setup choice, frozen cells, link requests, gates, sponsors, rooms and limits. Pending approvals survive. Root decisions keep working until a second community exists, and then need `community`. Invite codes, requested links included, are indexed into `CODE_INDEX` by P3's enable step. |
| Second community created | Community-issued reset and enrollment links close (D9). The door's two recovery actions start answering "forwarded" (§3.4). Recovery requests move to the instance console. Nothing else in V2 changes. |
| New community | A fresh database: `pending`, no cell rows, defaults, the gate registry's tables present and empty. |
| `community import` | Migrations run, and a database with history freezes as `existing`. Pending approvals expire (D10). **P7 requirement, approval-path:** see "Voiding unrun gate consequences" below. Every principal is marked as having no live link until claimed (§3.5). Sponsors stay, but every agent is **paused until an owner enables it** (03 §5.0); linking a sponsor never resumes one, because an owner-code claim can link before a stronger proof supersedes it. Break-glass principals and every `via = break_glass` membership row are stripped. Temporary rooms are closed, since live rooms are never carried over ([07-migration](../multi-community/07-migration.md), import step 7). |
| Restore of a community | The same as import for pending approvals (they expire), gates, agents, break-glass rows and the "no live link" marks (§3.5). Proofs are voided (D9). It follows break-glass rules, with the authority diff, the re-mirrored community audit and the 7-day hold of §3.1. |
| `communities disable` | The reverse of enable. The default community's V2 state stays as it is. |

**Voiding unrun gate consequences (QM9).** At import and restore, the cell **iterates `approvalGates`** and voids every row whose approval resolved but whose consequence hasn't run, with reason `imported` or `restored`. The rule covers the registry, not a list of kinds:
- `admin_actions`: an approved door action not yet claimed. `ClaimAdminAction` runs one for 24 hours after it resolves, and a restore doesn't roll back `instance.db`. Without voiding, an action that already ran would read "approved, not run" again after a restore from a backup less than a day old, and run twice. After an import, an action approved in the source instance would run in the new one;
- `member_link_requests`: approved but unclaimed;
- B5's `agent_scope_requests`: approved but not applied;
- any gate added later.

Each gate entry gains a "void unrun" function beside its permission function. A structural test fails when a registered gate has none, so a new gate can't register without one. This changes the registry and the deciding path's data, so it is **[Nick: approval-path]**, with the full request → notify → resolve → audit test followed by an import and a restore.

## 8. Tests the later phases carry

The multi rows belong to the multi phases named, in `e2e/communities`. B phases add only the single-mode rows.

- **Instance admin refused every community action** without break-glass. This is table-driven over every community route under `/c/<slug>/`. It includes the permissions PUT, the setup route, link requests, decisions, manifest writes and temporary-room settings. Each answers as for a non-member (P4).
- **Community owner refused every instance action.** This is table-driven over `/v1/instance/*` with a community-audience credential and with an owner's instance credential lacking the instance-admin mark (P3, P4).
- **Break-glass, per row of §3.2.** Each "may" succeeds and is mirrored to both audits. Each "may not" is refused. The class is refused in the deciding transaction for an ordinary approval and for every registered gate (a row in `TestGatedApprovalSelfDecisionRefused`). It never sponsors or appears as a ceiling source. At expiry it leaves nothing it created (P4, with B5's route column; approval-path).
- **Break-glass as a protected target, one row per route.** An owner, an operator and a `manage_members` or `act_as_members` holder are each refused against a live break-glass principal for: act-as, credential, sign-in link, device link, hook, reset, role, owner mark, `manages`, `can_decide`, sponsorship, each brake, disable, remove and ban. Each answers as for a non-existent principal. No community-audience credential resolves to it. Revoking the admin, disabling its account, or reaching expiry ends the session on the next request (P4).
- **No cross-community rights.** A sponsor's channel and media rights in B don't raise an agent's ceiling in A (B5 + P2). An approver's `manage_members` in B doesn't pass B2b's re-check in A. A room owner in A has no standing in B.
- **Account state fails closed (§3.5; approval-path):**
  - a disabled account's standing vote stops counting in the quorum recount, and a credential it issued stops deciding;
  - disabling a sponsor's account pauses its agents, closes the links it made and transfers its rooms in each linked community;
  - a disable while a cell is suspended, quarantined or restoring is applied by repair when the cell opens, before it serves;
  - crash injection between the instance write and a cell's marker write (an I-42 row);
  - re-enabling the account restores nothing: agents stay paused, links closed, community disables and brakes kept.
- **Ceilings (§3.6).** The B3 room quota and every B6 limit take the minimum, with each layer the smallest in turn. Rows for 0, absent and unreadable at each layer, an unreadable layer refusing. An aggregate limit with N communities never exceeds the host total, and a new community under `community_creation` adds no quota. The account-creation budget's fair share. The limits block's `ceiling` shows the effective value (B6 in single mode; P2 and P4 for the instance layer).
- **Import and restore (QM9; approval-path):**
  - for every registered gate, `admin_actions` included, a resolved but unrun consequence is voided and a later claim or run is refused;
  - a door action that ran before the backup doesn't run again after a restore within its 24-hour window;
  - the structural test that every gate has a "void unrun" function;
  - agents stay paused after a sponsor's claim until an owner enables them;
  - break-glass principals and `via = break_glass` rows are gone;
  - every imported or restored principal holds nothing until claimed or verified, so an unclaimed sponsor or a removed approver doesn't fall back to the role in the file;
  - restore expires pending approvals;
  - after a restore, the community audit holds every mirrored row written since the backup, before the restore row; the instance audit has only the diff's counts; the outgoing directory is held for 7 days; and a restore from a file the instance didn't make is refused in the app (P7).
- **Gate quarantine.** A cell failing `CheckApprovalGateCoverage` stays quarantined, with no override, until it passes the check on open (P2).
- **Decision 7's carve-out.** With one community in multi mode, a reset or enrollment of an instance-admin account through `act_as_members` or the door's `issue_recovery_reset_link` answers "forwarded" and raises no approval (P3).
- **Single mode, byte for byte.** The existing B1, B2a and B2b suites, and B3–B7's, pass unchanged against a server that never ran `communities enable`. P2's compatibility rows also run them against the default community after enable.
- **MCP.** `tools/list` holds no instance or break-glass tool. The door's recovery actions answer "forwarded" once a second community exists.

## 9. Open questions

| # | Question | Recommendation |
| --- | --- | --- |
| QM1 | Keep ADR-024's "the instance admin holds no community authority; break-glass only", or add a superuser? | **Keep it.** The host already has everything for restart, upgrade, backup and recovery, and Nick, owning his own communities, uses owner standing there. The instance layer can still add authority in three ways (§3.2): the ownership transfer, a reset followed by signing in, and a restore. What protects communities from a stolen instance credential is the cost and visibility of those acts: TOTP, a step-up, a reason, both audits, and notices to owners and the account. A superuser would remove that cost and visibility for every act in every community, would make §3.10's promise to owners false, and would reopen ADR-024 decision 8. |
| QM2 | Which instance settings are editable in the app, and which are host-only? | **As in §3.3.** In the app: lifecycle; restore, under break-glass rules with an authority diff; quotas; `account_creation`; `community_creation`; raising the MFA floor; revoking an instance admin, with every instance admin notified; accounts and recovery. Host only: lowering the MFA floor, the outbound allowlist, granting instance admin, and process configuration. |
| QM3 | May break-glass apply brakes, close member links and pause invites? | **Yes, take-away only.** These are moderation, and the door already treats applying as safe and lifting as gated. Lifting, resuming and minting stay forbidden. |
| QM4 | Who answers a new community's setup choice? | **Its first owner.** The community starts `pending`, which runs open (Q1). The instance admin can't answer it, because that is community policy. A host command that creates a community may take `--members`, as `bootstrap-operator` does: host power, recorded as `host` in the community audit. |
| QM5 | Link-request limits (one open, five a day): per community principal or per account? | **Per community principal, as built.** The load falls on each community's deciders. The instance-wide account-creation budget (D18) bounds what requested links can add across communities. |
| QM6 | Move B5's voice-grant delegation into B4? | **Yes.** B5 can start now, and B4 waits on the freeze. Whichever of B4 and B5 lands second carries it, as B3 and B4 already share the temporary-room branch. |
| QM7 | Split B7 into B7a (after B5 and B6) and B7b (after B3)? | **Yes.** Otherwise the whole admin UX waits on the voice freeze. |
| QM8 | How does an instance-level account disable reach a community's V2 state? | **Through one fail-closed rule (§3.5):** a principal whose account is disabled, deleted or unlinked holds nothing, read by `permittedTx`. That covers sponsors, issuers, standing votes and B2b approvers alike. A cell-side marker carries it, repair applies it when a cell opens, and re-enabling restores nothing. Approval-path. |
| QM9 | Void resolved but unrun gate consequences at import and restore? | **Yes, for the whole registry** (§7.2): iterate `approvalGates`, `admin_actions` included, with a structural test that every gate can void its unrun rows. A resolved approval must not act after its context was replaced. This is a P7 requirement, and approval-path. |

## 10. Follow-ups

- **F1.** ADR-014 A2 says the gate check "stops the server". The per-cell reading (§4.2) needs one line in ADR-024's amendment of ADR-014. That goes in an ADR PR, for Nick.
- **F2.** 03-design §11 says B4 "isn't approval-path". With the delegation moved in (QM6), it is (§5.2). The B4 issue records this when it is filed.
- **F3.** 09-roadmap lists P4 as "security review" only. P4's break-glass placement (§3.2) and P3 or P4's account rule (§3.5) are approval-path. The P3 and P4 issues record this when they are filed.
- **F4.** §3.5's account marker needs its row in the write-order table of `multi-community/04-data-model-threats.md` §4.5: instance first, then each cell, with repair iterating the cell's principals when the cell opens. It also needs a crash-injection row in I-42. This document doesn't edit that file. The edit goes in the P3 or P4 issue's design pass, or in a docs PR before then.
