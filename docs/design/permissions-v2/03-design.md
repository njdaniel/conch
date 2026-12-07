# Permissions v2, part 3: target design, admin UX, presets and migration

Status: **Proposed, revised 2026-12-06** after Nick's decisions on PR #2288 and a design review. Epic #2265; covers #2272 P3, #2273 P4 and #2274 P5. Each phase in §11 comes to Nick separately, phase by phase.
Baseline: re-checked against `main` at `d2b47f35` (2026-12-06). The first draft read `5a01e69f` (2026-12-01).
Inputs: [01-inventory.md](01-inventory.md) (current code, gaps G01–G17, recommendations R1–R13), [02-competitors.md](02-competitors.md) (seven products, three scenarios), #2551 (temporary voice rooms), #2256 (the alpha incident).

**Sign-off markers.** A place that needs Nick is marked in bold brackets:
- **[Nick: ADR-014 Ax]** is an item of the ADR-014 amendment. The draft text is in [docs/adr/drafts/ADR-014-amendment-permissions-v2.md](../../adr/drafts/ADR-014-amendment-permissions-v2.md). It goes to Nick in its own PR, not in a design-doc PR.
- **[Nick: other ADR]** is an amendment to a different ADR.
- **[Nick: approval-path]** means the PR is labelled `approval-path`, ships the full request → notify → resolve → audit test, and Nick merges it.
- **[Nick: schema bump]** is a wire version bump. None is expected in any phase. Every planned wire change is additive (§11). If an implementer finds that one needs a bump, they stop and bring it to Nick.

## Decisions (2026-12-06)

Nick answered the design review's six questions on PR #2288. These decisions are binding, and the rest of this document follows them.

| # | Decision | What it changes here |
| --- | --- | --- |
| D1 | Server setup offers an **open** choice and a **restricted** choice for what members can do: create channels and make invite links. Nick's own servers use open. Existing servers keep exactly what they have. | §4.1 and phase B1. The first draft's "a new database starts in Private on the server side" is withdrawn. |
| D2 | **New members can invite.** There is no server-wide "new members can't invite" lockdown by default. The restricted choice covers servers that want one. | The `new_members_may_invite` field is **dropped**. Joiners keep `may_invite = 1`. §3.2 no longer contradicts itself. |
| D3 | **Agents get voice like a person:** they join, talk and listen, for testing. An agent stays visibly marked as an agent in the room, its joins and leaves are audited, and its grants follow the scoped-grant model (#2265). | Agent voice moves from deferred to phase B4 (§5.2). `agents_no_voice` is lifted for granted agents only. |
| D4 | **Temporary voice rooms (#2551) get their own permission.** | §6 and phase B3: `create_temporary_rooms`. |
| D5 | **Fuller modes come later.** The setup choice is the first step. Private, Community and Workplace come after it. | §4.4 and phase B6. |
| D6 | **Alpha is unchanged.** Member invite permissions stay as they are, and nothing is turned off. | The first draft's "apply Personal on alpha now" (old §8.7 and §12.8) is withdrawn. B1's freeze keeps alpha's cells exactly as they are. |

## 0. What has shipped since the first draft

The first draft (2026-12-01) listed these as "phase A, to do". They are on `main` now:

| Item (first-draft section) | Gap | Shipped in | What exists now |
| --- | --- | --- | --- |
| Subset rule for act-as of agents (§3.6) | G03 | #2286 (`a77c0e7f`, `ceed6c34`) | An issuer must hold every permission in the target agent's manifest before minting, rotating or binding a hook. The door runs an agent's grant only on a self-made, owner-issued or host-issued credential, or on one whose issuer still holds the grants. Widening `Permissions` revokes the agent's credentials and hooks that a non-owner issued. Migration 59 swept the existing ones once. Tests: `TestActAsMintDoesNotEscalate` and the isolation row `actAsCannotEscalateRow`. |
| Decision-time authority for approvals (§3.8) | (security review finding 1) | #2287 (`7c1a5f0a`, `c85f93f2`, `449c0d0a`), #2261 (`f1dc199b`) | Covers an approval that **gates an administrative action**. In the deciding transaction the decider must hold the action's permission now. The requester can't decide unless they're an owner. A credential someone else issued decides only if its issuer could. A kept sign-in needs fresh proof. A vote stops counting once its decider loses the permission. An unmapped action fails closed. Test: `TestDecisionTimeAuthorityFullChain`. **Not shipped:** the "not the agent's sponsor" clause, because sponsors don't exist yet (B5). |
| `requirePermissionTx` and the structural test (§3.5) | G04 | #2306 (`cdf24e67`, `c90aadec`), #2316 (`4c92ec7e`) | Every `accessPermission` write re-reads its permission inside the write transaction, and owner marks are read there too. Test: `TestEveryAuthorityRouteReadsItsPermissionInTx`. Only five read routes are allowlisted. |
| AI-admin approval-channel decider check (§3.4) | G06 | #2307 (`a55eb427`) | A manifest write is refused (409 `decider_lacks_manage_members`) when the approval channel has a `can_decide` member who lacks `manage_members`. `conchd ai-admin create` checks this up front. |
| Direct-widening build test (§3.5) | G10 | #2307 | A build test pins `add_channel_member` and `export_audit` as the only direct actions that widen read access. |
| Lifting a brake through the door needs approval (§3.5) | (finding 7) | #2307 (`a55eb427`, `407d7701`) | `set_invite_permission` and `set_voice_permission` run direct only when they apply a brake; anything else is gated. A member link with landing channels is gated too. Tests: `TestAdminLiftedBrakeFullChain` and `TestAdminLandingLinkFullChain`. |
| Read-only announcement channels (old phase E; 02 row 17) | n/a | #2363 (design, `d34ff919`, `2debfe3b`) and #2427 (`b7b4e87b`, `133e3505`) | `posting: everyone \| managers` on channel settings, set by `manage_channels`. Enforced on every post path, including runs, interventions and approval requests. See [announcement-channels.md](../announcement-channels.md). |

**Still open** (with the phase that addresses each):
- G01: links and channels are rate-limited, not policy-limited. D2 accepts this on open servers; B1 adds the restricted choice and the warning, and B6 the limits block.
- G02: no setup choice (B1).
- G05: stale creator rights (§3.4; B6).
- G07: operator joins of private channels (B6).
- G09: partly, because #2261 covers kept sign-ins.
- G11: caps aren't in the document (B6).
- G13: static MCP tokens.
- G15: agent refusals are wrappers, not a table (B5).

## 1. What we keep, and why

The audit found no failure of the role model. Every gap is in four places: **defaults, caps, provenance and the agent surface** (inventory §8). The competitor evidence (02 §5–6) is that each flexible model creates a class of confusion: Discord's override stacking, TeamSpeak's power numbers, Matrix's power levels and Mumble's ordered ACLs. So v2 **keeps**:

- **ADR-014's fixed roles:** owner, operator and member.
- **The closed permission catalog** (inventory §3.1; twelve permissions on `main`, thirteen after B3).
- **Brakes that only take away.**
- **"A grant never exceeds the granter."**
- **Channel isolation by explicit membership.**
- **ADR-017's DM and call privacy**, including no act-as into DMs or calls, and no agents in DMs or private calls.
- **Presets applied once** (ADR-014 decision 5) until phase B6. The B1 setup choice applies a preset once. It is not a stored mode (§4.1).

It **rejects** custom roles, per-channel allow/deny overwrites, numeric power levels and plan-gated admin features (02 §6 rows 13–16).

V2 is a planning label. The target needs no rewrite and no wire-version reset. Every wire change in §11 is additive. The ADR changes are in §10.

## 2. Design principles (the invariants v2 must make true)

| # | Invariant | Status on `main` | Phase |
| --- | --- | --- | --- |
| I1 | An owner chooses explicitly what members can do; the choice isn't silently inherited from a default. | No choice is offered (G02). | **B1** (setup choice); B6 (profiles) |
| I2 | Who can bring people in is visible where the owner decides admission. | Not visible: the UI says "invite-only" while members can make links (G01). | **B1** (warning and wording) |
| I3 | Every authority check that guards a write is re-read inside the write transaction. | **Shipped** (#2306, #2316). | done |
| I4 | No path yields more authority than its caller holds. | **Shipped** for act-as (#2286). The sponsor ceiling is not. | done; B5 for sponsors |
| I5 | Stale authority is visible, and expires when the reason for it does. | Partly: gated approvals check the permission at decision time (#2287). Creator manager rights still last (G05). | B6 |
| I6 | Agents are first-class: a declared surface, their own grants, a sponsor and audit. | Scoped grants exist. Voice, sponsors and the declared surface don't. | **B4** (voice); B5 |
| I7 | The limits an owner relies on are visible where they make decisions. | Caps live in constants and host flags (G11). | B6 |
| I8 | Every permission change shows its consequences before it applies, and is audited. | Partly (suspension counts, `issued_to_others`). | B7 |
| **I9** | **Approval gates fail closed:** no one decides an approval that grants authority unless they hold that authority now, and no member decides their own request. | **Shipped** for admin-action approvals (#2287). | **B2** generalizes it to every gate (§3.9) |
| **I10** | **An agent in a voice room is always marked as an agent by the server, and its joins and leaves are audited.** | n/a (agents have no voice). | **B4** |
| **I11** | **A temporary room never widens access:** it admits no one its lobby and the server's membership rules would not, and owning one confers nothing outside it. | n/a | **B3** |

## 3. Target authorization architecture

### 3.1 Actors and scopes

The actors are those of inventory §2.1: owner, operator, member, channel manager (a per-channel right, not a role), guest (inert until #1005 returns), agent and AI administrator, plus act-as holders. v2 adds one per-room standing, the **temporary room owner** (§6.5). It is the channel-manager right confined to one temporary room, and it is not a role.

The scopes are server, channel, DM, net and media. The full action × actor × scope matrix is inventory §4. **§8 below lists only the cells v2 changes.**

### 3.2 Admission, issuance and request (G01, G11; 02 §6 row 5)

These are three separate controls, each with its own words in the UI.

1. **Admission:** who may become a member. This means open sign-up on or off, plus invites paused. It's unchanged. The UI stops saying "invite-only" on its own and says: "The address doesn't let anyone in. *Who can invite:* members and operators" (or "operators only"). That is phase B1.
2. **Issuance:** who may mint member links. The `make_member_links` cell and the `may_invite` brake are **unchanged**. **Per decision D2, there is no new-joiner lockdown.** A joiner is still created with `may_invite = 1` (`store/invites.go`, "Every member the community model makes has voice and the may_invite brake on"). A server that doesn't want members inviting chooses restricted at setup (B1), or turns the member cell off, as today. The first draft's `new_members_may_invite` field and its migration banner are dropped.
3. **Request:** a member who can't issue links may **ask** for one. This is phase B2, a new gated approval kind. It matters mostly on restricted servers and for people under a brake.
   - **Who may ask:** an enabled human member who doesn't hold `make_member_links` now (the member cell is off, or an operator set their `may_invite` to 0). They may hold at most one open request at a time and make at most five a day. A holder is told to make the link directly (409 `link_request_not_needed`). Agents and owners never request.
   - **Where it goes:** to the server's **link-request channel**, which the owner (or a `change_server_settings` holder) names in the join settings. Requests are off until one is named (409 `link_requests_off`). Naming a channel is refused if any `can_decide` member there lacks `manage_members`, the same check #2307 made for AI-admin approval channels.
   - **Who decides:** under §3.9. The decider must hold `manage_members` at decision time, can't be the requester, and must use a credential whose issuer could decide.
   - **Who the maker is:** the **requester**. The link counts against the requester's allowance, it's closed when the requester is braked, disabled or demoted, and `invited_by` names the requester. The approver is recorded as `approved_by`. **The authority behind the link is the approver's:** at preview and redemption the server re-checks that the approver still holds `manage_members` (or is an owner), instead of the requester's `make_member_links`.
   - **What gets minted:** the link is clamped as the AI-admin door clamps links: at most 5 uses, at most 7 days, no landing channels, and never "never expires". It is minted **once**, from the stored request, when the requester claims it after approval. The claim is a one-shot step like `run_approved_action`.
   - **Where the code goes:** only to the requester, in the claim answer. It never goes into the approval card, ntfy or the audit log.

The first draft also proposed "one owner-visible event per member-made link". That is moved to the permission audit view of B7 as a filter, not a notification (open question Q11).

### 3.3 Caps become policy (G11, R7): phase B6

The permissions document gains a read-only **limits** block. It holds the personal link allowance (open links per person), links per hour, channels per day, a new **lifetime cap on channels created per member** (default 10), and the temporary-room quotas of §6.6. The owner can lower each limit, and host flags become ceilings. On the wire, **0 means none allowed** and an absent field means the default. Some code reads 0 as "default" or "no bound" (`store/invites.go`, `store/channels_rename.go`), so those cases are made explicit and pinned by tests (security review finding 9).

### 3.4 Channel-creator rights (G05, R5, R6)

- A channel's creator still becomes its **manager** (ADR-013 decision 2), and still gets `can_decide = 1` (`addChannelCreatorTx`).
- **What shipped changes the risk.** Since #2287, `can_decide` alone can't approve anything that grants authority: a gated approval needs the action's permission at decision time. Since #2307, an AI administrator's approval channel can't have a decider without `manage_members`. B2 extends both checks to link requests (§3.9). A creator's `can_decide` therefore decides only **ordinary** approvals in their own channel, which grant nothing the requester couldn't do.
- **Recommendation:** drop the first draft's "creators no longer get `can_decide`". It would change a published behaviour (ADR-013 O9) for little remaining benefit. Instead, B7 **lists** creator-approvers on the channel's members panel ("approver since they created it") (open question Q10).

### 3.5 Enforcement and structure (G04, G15, R4, R8, R10)

- **Shipped:** `requirePermissionTx` with its structural test (#2306, #2316); the widening-actions build test (#2307); the gate on lifting a brake through the door (#2307).
- **B5:** **agent policy is declared per route** in the route table (`agent: allowed | manifest | refused(reason)`) and pinned by `TestRouteTable`. The `denyAgent*` wrappers become data, and a new route without an agent decision fails the build. B4 must not add a new wrapper: it changes the voice routes' refusal into a manifest check, which B5 then records in the table.

### 3.6 The subset rule for act-as and agents (G03, I4): shipped

This shipped in #2286; §0 lists what it covers. It is the existing basis for B5's sponsor ceiling. Nothing in B1–B4 changes it. B4 adds one case: an act-as credential for an agent with a voice grant follows the same rule. The issuer must be an owner or be able to hold that voice grant themselves (§5.2).

### 3.7 Operators in private channels (G07): phase B6

`manage_channels` lets an operator add themselves to any private channel and read its history (ADR-013 decision 3). v2 keeps the capability, which operators need for moderation, and makes it visible:
- a **notice to the channel's managers** ("<operator> joined using operator standing"), and an entry in the permission audit view;
- on a server set up **restricted**, or later on the Private profile, a confirmation in the console before the operator is added.

This is a visibility rule. No right is removed. The notice and the audit entry are the server-side guarantee; the confirmation is a console step. The same rule covers an operator joining an invite-only temporary room (§6.7).

### 3.8 Decision-time authority for approvals: shipped

This shipped in #2287 and #2261 (§0). The deciding transaction (`checkDeciderAuthorityTx` in `internal/server/store/approvals.go`) checks three things:
1. The decider holds the action's permission now. The quorum recount (`countHoldersTx`) applies the same test.
2. The decider isn't the requester, unless they're an owner.
3. An act-as credential decides only if its issuer could.

The remaining clause, "nor the agent's sponsor", arrives with sponsors in B5. §3.9 states the general invariant that B2 and B5 must keep.

### 3.9 Invariant I9: approval gates fail closed

**Terms.**
- An approval is **ordinary** when approving it grants nothing its requester couldn't do anyway, for example an agent's `request_approval`. The existing rule holds for it: any enabled human with `can_decide` in the channel decides, the requester included.
- An approval is **gated** when its resolution makes the server do something with authority the requester lacks. Examples: an AI-admin catalog action (shipped), a member link request (B2) and an agent scope re-approval (B5).
- A **gate table** is a table whose rows link an approval to the consequence it authorizes: `admin_actions` today, `member_link_requests` in B2, `agent_scope_requests` in B5.

**The invariant.** For every gated approval, in the deciding transaction:
- (a) The decider is an enabled human with `can_decide`, as today.
- (b) The decider holds now the permission the gate names. Their vote stops counting the moment they lose it.
- (c) The decider is **not the requester**, and for an agent scope request not the agent's sponsor, unless the decider is an owner. **No member can approve their own request.** An owner is exempt because an owner already holds everything the gate could grant.
- (d) The decider's credential is self-made, or its issuer could decide.
- (e) **Fail closed in every other case.** An approval linked from a gate table not in the registry, an approval linked from more than one gate table, or a gate whose permission can't be resolved is refused with `ErrDecisionNeedsPermission`. It is never treated as ordinary.
- (f) The consequence runs **once**, from the stored row, after an approved resolution. It never runs from client input (`claimed_at`, as the door's run does).

**The checks that enforce it:**
- **Runtime:** `checkDeciderAuthorityTx` and `countHoldersTx` in `store/approvals.go`. B2 replaces the single `admin_actions` lookup in `requiredDecisionPermissionTx` with a **gate registry**: one entry per gate table, each giving the table and a function from the row to the required permission. The lookup walks every registered table. It has to, because today an approval with no `admin_actions` row is treated as ordinary, and a new kind that forgot to register would let its requester approve it. That is the hole this invariant closes.
- **Structural test (new in B2), `TestEveryApprovalLinkIsAGate`:** it reads `sqlite_master` and `pragma_foreign_key_list` for every table with a foreign key to `approvals(id)`. It fails unless the table is in the gate registry or in a short allowlist of non-gating tables, each with a reason (`approval_decisions`, `approval_resolutions`). A new approval kind that forgets the registry fails the build.
- **Behavioural test (new in B2), `TestGatedApprovalSelfDecisionRefused`:** it is table-driven over every registered gate. For each, it checks that the requester as decider gets `ErrSelfDecision`, a decider without the permission gets `ErrDecisionNeedsPermission`, an act-as credential from a lesser issuer gets `ErrActAsDecision`, and an owner succeeds. A gate added to the registry without a row in this table fails the test.
- **End to end:** each new gate kind ships its own full request → notify → resolve → audit test (CLAUDE.md rule 3), plus `dogfood-check`. **[Nick: approval-path]**

`docs/design/approval-object.md` gains a short "gated approvals" section stating this invariant, in the same PR as the registry (schema, design doc and MCP definitions stay in sync). The approval wire shape doesn't change.

## 4. The setup choice, and fuller profiles later

**Naming.** ADR-011 already uses "server mode" for `CONCHD_MODE=normal|temporary`, stored in the `server_mode` table. To avoid two meanings, this design says **setup choice** for D1 and **member profiles** for the fuller presets of D5 (open question Q12).

### 4.1 The setup choice (D1): phase B1

| Setup choice | Member column it applies | One-sentence description at setup |
| --- | --- | --- |
| **Open** (Nick's servers) | the **Group** preset, which equals today's defaults: members create public and private channels, make member links, see the member directory, and use voice, screen share and camera | "Anyone here can start channels and invite people. Good for trying Conch with friends who'll bring others." |
| **Restricted** | the **Personal** preset: no channel creation, no member links, no member directory; voice, screen share and camera on | "Only you and your operators create channels and invite people. Members can still talk, share and join public channels." |

- **It's a preset applied once**, as ADR-014 decision 5 already allows. The cells stay authoritative. Changing a cell later doesn't change the recorded choice, and the recorded choice never decides anything.
- **Where it is offered:**
  - The host CLI: `conchd bootstrap-operator --members open|restricted`, and the same flag on `conchd operator bootstrap`. On a terminal with no flag, it asks. With no terminal and no flag, it uses **open** and prints one line saying so (open question Q3).
  - The web client: on the first owner sign-in, while the choice is pending, a card asks "What can members do?" with the two choices. The card writes through a REST route (below), so the browser has no capability the API lacks (rule 4).
  - The `conch` CLI: `conch admin permissions setup open|restricted`.
- **Unanswered:** a server whose owner hasn't answered runs **open**, which is today's defaults, and keeps showing the card and the warning of §4.3. This follows D1 and D6 and ADR-014 decision 2 ("a permission … must default to the behaviour from before"). It reverses the first draft's "Private on the server side" (security review finding 6). Open question Q1.
- **Stored state:** one row, `setup_choice` (`pending | open | restricted | existing`), with `chosen_by` and `chosen_at`. **No authorization check reads it**, and a test pins this (§11, B1). It exists so that clients know whether to show the card, and so that the audit trail says how a server began.
- **REST:** `PUT /v1/permissions/setup` with body `{"choice":"open"|"restricted","revision":N}`. It is owner only, in the recent-auth class, and allowed only while the choice is `pending`. A second call gets 409 `setup_already_chosen`. In one transaction it applies the preset through the existing permissions write (revision CAS, audit `permissions_changed`) and records the choice (audit `setup_chosen`). It answers `PermissionsResponseV1`. After that, presets and cells change through `PUT /v1/permissions` as today.

### 4.2 Existing servers are frozen (D1, D6): phase B1

The B1 migration does two things on a database that already has a principal, meaning any server that existed before B1:
1. It writes `setup_choice = existing`, so no card is shown.
2. It **writes an explicit `role_permissions` row for every configurable cell**, member and operator columns alike, equal to that cell's effective value now. That includes `use_camera` off on servers from before migration 44 (`store/camera_default.go`).

It writes one audit row, `permissions_frozen`, listing the cells. It doesn't bump the revision and sends no `permissions_changed` event, because no effective value changes.

**Why freeze when nothing changes:** today "existing servers keep what they have" is true only because the defaults happen to be unchanged. Writing the rows makes it a stored fact. Later phases can then change what a *new* server gets (B6 profiles, for example) without touching an existing one. A permission added later (such as B3's `create_temporary_rooms`) still takes its own default, under ADR-014 decision 2.

Alpha, under D6: its cells are written exactly as they are. Nothing is turned off, and no banner asks the owner to change anything.

A new database (no principal at migration time) gets `setup_choice = pending` and writes no cells. Its cells read the defaults, which is the open choice, until the owner answers.

### 4.3 The invite-only warning (I2, R1): phase B1

There's a new warning for the missing direction of `open_signup_on`:
- `PermissionsWarning` `member_links_while_invite_only` in `GET /v1/permissions`;
- `JoinWarning` `members_can_invite` in the join settings answer, where the "invite-only" label is shown.

Each is raised when open sign-up is off and the member cell of `make_member_links` is on. As every warning does (ADR-014 decision 5), it informs and never refuses.

The UI renders it as the "Who can invite" line of §3.2:
- On a server whose choice is open, it is a neutral line, because members inviting is intended there.
- On a restricted or existing server, it is a visible warning with a link to the cell.

### 4.4 Member profiles (D5): phase B6

The fuller presets come after B1, under their own approval. They need an ADR-014 amendment, because ADR-014 rejected "a preset as a stored server mode" **[Nick: ADR-014, a later item; not in this amendment]**. The proposal stands as a starting point, revised for D2:

| Member cell or limit | **Private** (friends, family) | **Community** (clubs, gaming) | **Workplace** (teams) |
| --- | --- | --- | --- |
| `see_member_directory` | off | on | on |
| `use_voice`, `share_screen`, `use_camera` | on | on | on |
| `create_public_channels` | off | on (capped) | on |
| `create_private_channels` | off | off | on |
| `make_member_links` | off (link requests, B2) | **on** (D2: joiners can invite too) | off (admins invite) |
| `create_temporary_rooms` (B3) | off | on | on |
| channels per member (lifetime) | 0 | 10 | 25 |
| operator joining a private channel | confirm and notify | notify | notify |

The open setup choice sits nearest to Community and restricted nearest to Private. B6 maps each existing server to the profile its cells equal, or to "custom", and changes nothing.

## 5. Agents as first-class citizens (owner requirement, 2026-12-01)

### 5.0 Terms used in this section

The first draft used several of these terms without defining them. Each is defined here, or dropped.

| Term | Meaning |
| --- | --- |
| **Agent** | A principal with `kind = agent`. It holds no role. It acts through its manifest (ADR-000 D10). |
| **Manifest** | The `conch.agent_manifest.v1` document of one agent: capabilities, per-channel grants and, for an AI administrator only, the owner-written `Permissions` and `Admin` block (`pkg/schema/agent_manifest.go`). |
| **Capability** | A server-wide manifest entry naming one kind of act, such as `messages.post` or `files.upload`. The vocabulary is closed and grows by adding constants. |
| **Channel grant** | A per-channel manifest entry, such as `read`, `post` or `attach`, keyed by channel id. |
| **Scoped grant** (the "scoped-grant model" of #2265 and D3) | An agent may do X in channel C only if **all three** hold: the capability for X, the channel grant for X on C, and membership of C. This is how agents work today (`authz.go`). Agent voice (§5.2) uses it unchanged. |
| **AI administrator**, **the door** | An agent whose manifest lists `Permissions`. It acts only through `POST /v1/admin/actions` and the three MCP admin tools, with a human deciding every gated action (ai-administrators.md). |
| **Self-made credential** | A credential its own principal made, with no `issued_by` naming someone else (`credentials.self_made`, ADR-017 D7). The first draft's "self-made by the agent's provisioning" meant this, or one the host issued (`conchd`) or an owner issued. Those three are the credentials the door honours without further checks (#2286). |
| **Sponsor** (B5) | The one human accountable for an agent, stored per agent. By default it is whoever created the agent; an owner can reassign it. |
| **Grant ceiling** (B5) | An agent's grants never exceed what its sponsor could do now. Each channel grant needs the sponsor to be a member of that channel or to hold `manage_channels`. Each voice grant needs the sponsor to hold `use_voice`. `Permissions` stays owner-only. |
| **Paused** (B5) | The existing **disable** of the agent: credentials revoked, sockets closed, voice removed. It is used when the sponsor is lost or demoted, until an owner reassigns the agent. There's no new state. |
| **Scope re-approval** (B5) | A gated approval (§3.9) raised when a manifest write **adds** a capability, channel grant or voice grant. A narrowing write applies at once. |
| **Declared route policy** (B5) | The per-route field `agent: allowed \| manifest \| refused(reason)` of §3.5, replacing the `denyAgent*` wrappers. |
| **Dual-identity audit** (B5) | An audit row of an agent's act names the agent as actor and also its sponsor. The audit export gains an optional `sponsor` field, which is additive. |
| **May-know view** | The people a principal may see when `see_member_directory` is off for it: itself, the members of channels it shares, and the people its own links brought in (ADR-013 decision 9). |
| **Fixture agent** (B5) | An agent the host provisions for automated tests (`conchd agent fixture`), with a fixed, narrow manifest. It is never created by a server on its own. |

Dropped as undefined:
- "previewable principal" (§5.6 says plainly what preview gains);
- "isolation agent rows" (these are the existing `e2e/isolation/agents.go` rows, named by file).

### 5.1 What agents have today (unchanged)

Agents already have scoped grants for channel messaging, reactions, approvals (request, await and check), sessions and runs, image upload, and, for AI administrators, the door. The safety rails stay:
- human approval for gated admin actions;
- no act-as into DMs or calls (ADR-017 decision B);
- the manifest re-read on every call;
- per-agent revocation;
- the subset rule (#2286).

### 5.2 Agent voice (D3): phase B4

The aim is that an agent can join a voice room, talk and listen like a person, so tests can do what a person does. It is visibly an agent, every join and leave is audited, and it holds only scoped grants.

**Grants.** Three additive vocabulary entries, all needed together (the scoped-grant model):
- capability **`voice.join`**;
- channel grant **`voice_listen`**: subscribe to the room, which means receiving what a human participant receives, including the video of screen shares and cameras (open question Q8);
- channel grant **`voice_talk`**: publish **microphone only**.

Membership of the channel is required, as for every agent act. A listen-only agent gets a token that can't publish; a talk-only agent gets one that can't subscribe. No grant ever allows screen share, camera, data messages, room admin or recording.

**Who grants.** In B4, writing `voice.join` or either voice grant is **owner only**, as writing `Permissions` is today (`store/manifests.go`). A `manage_members` holder can remove them. Listening captures people's audio, and the sponsor ceiling (B5) doesn't exist yet. B5 relaxes this to "the sponsor, within the grant ceiling, through scope re-approval" (open question Q7).

**Route.** It is the same route humans use, `POST /v1/channels/{c}/voice/session`, so parity holds and there's one gate order. For an agent, the gate order becomes:
1. verified caller;
2. channel found;
3. member (404 otherwise);
4. **manifest: `voice.join` plus at least one voice grant on this channel** (refused with `agents_no_voice` otherwise, so the code stays the same for an ungranted agent);
5. **voice brake**;
6. not archived;
7. sign.

Agents never reach the companion (screen share, camera) or private-call routes: those keep refusing agents. No MCP tool is added in B4, because agents call the REST route with their credential, as they do for uploads. A later MCP tool would front that route.

**Marking (I10).** The server, not the client, marks the agent:
- the LiveKit participant identity carries the agent prefix;
- the participant **name is set by conchd to "<name> (agent)"**, so a client from before B4 still shows it;
- a participant attribute `conch.kind = agent` lets new clients draw a badge;
- `VoiceParticipantV2` and the occupancy answer gain an optional `agent: true`, which is additive.

An agent can't set or change any of these, because they are in the server-signed token.

**Audit.** Every agent voice session is audited at issue (`voice_session_issued`, which already exists, now with the acting agent) and at leave (`voice_session_ended`, new, for agents, written by the presence path that already sees leaves). From B5, both rows also name the sponsor.

**Stopping an agent's voice.** These existing removal paths apply to agents too, each ending the LiveKit participation:
- **The voice brake** (`voice_allowed`) applies to agents. It is the per-agent stop, at once, with no manifest edit. This extends ADR-014 decision 4 **[Nick: ADR-014 A4]**.
- **Manifest narrowing** removes the agent from rooms it may no longer join, as narrowing already drops subscriptions.
- **Disable** revokes credentials and removes media.
- **Leaving the channel** removes it.

The revocation latency is the same as for humans (G12).

**Out of scope for B4:**
- DMs and private calls: agents stay out, under ADR-017.
- Temporary rooms: channel grants are keyed by channel id and a temporary room has no stable id, so agents stay out of them for now (§6.8).
- Screen share and camera.
- Recording and transcription storage.

Each of these needs its own decision.

**ADR.** ADR-004 put off "agents as voice participants". B4 needs a short ADR-004 amendment recording D3 **[Nick: other ADR (ADR-004)]**, in addition to ADR-014 A4.

### 5.3 Sponsors, the grant ceiling and scope re-approval: phase B5

1. **Sponsor:** every agent has a **human sponsor**, by default whoever created or provisioned it (an owner or operator). The sponsor is shown on the agent's profile and in audit rows. **Only an owner reassigns a sponsor.** If the sponsor is disabled, removed or **demoted**, the agent is **paused** (disabled) and the owner gets a notice to reassign or retire it (Mattermost's rule, 02 row 7).
2. **Grant ceiling, held at runtime:** the ceiling is re-evaluated whenever the sponsor's role, brakes, channel memberships or column cells change. An agent above it is paused, not just listed. For an owner-sponsored agent, the ceiling is anything grantable. Writing `Permissions` stays owner-only.
3. **Scope re-approval:** a manifest change that **adds** a capability, a channel grant or a voice grant raises a gated approval (§3.9) to the sponsor's approval channel. The requester is the human who wrote the change, and neither they nor the sponsor may decide it unless they're an owner. A narrowing change applies at once. **[Nick: approval-path]**
4. **Declared route policy** (§3.5) and **dual-identity audit** (§5.0).

### 5.4 Member-like grants for agents: phase B5 (R9)

These grants give no moderation and no reach beyond a member (security review finding 5):
- **`create_channels_owned`:** creates channels the agent can post in and read, and to which it can add **its own sponsor's agents**. It doesn't make the agent a manager: no ban, no message removal, no adding humans (ADR-010 D6, `store/members.go`). The creations count against the server's limits.
- **`join_public_channels`:** self-join and leave public channels. Reading and posting still need the channel grant, so joining alone gives nothing. A channel's managers **can remove a self-joined agent**, which is new.
- **`read_member_directory`:** the may-know view of the agent's sponsor, never more than the member cell allows.

Agents can't open DMs (ADR-017), and pulling a human into a channel needs a human manager.

### 5.5 Testing

A documented **fixture agent** (§5.0) is provisioned by `conchd` (host only) with a scoped manifest. Multi-user browser and API tests (#1607) drive real agents through MCP, and from B4 through voice, instead of human-operator setup. Its manifest is in the repository, and each test asserts it is the exact manifest the server holds.

### 5.6 Preview (#1007, #1519): phase B7

Preview can target an agent. The answer shows the agent's capabilities, its channel grants and voice grants, the brakes on it, and, from B5, its sponsor and the declared surface.

## 6. Temporary voice rooms (#2551), permissions only: phase B3

The feature itself (UX, LiveKit room handling, cleanup timing) is #2551's. This section fixes only who may do what, and the limits that guard it.

### 6.1 The permission

**`create_temporary_rooms`** is a new catalog permission, the thirteenth **[Nick: ADR-014 A3]**.

| Property | Value | Why |
| --- | --- | --- |
| Member cell default | **off** | #2551 says "disabled by default", and ADR-014 decision 2 says a later permission defaults to the behaviour before it existed (no one could). |
| Operator cell default | on | Operators can already create channels. |
| Fixed cells | none | Configurable in both columns. |
| Requires | `use_voice` | A temporary room is a voice room. The voice brake therefore also withholds it, as it withholds `share_screen`. |
| Agent-grantable | **no** | Agents don't create temporary rooms (§6.8). |
| Presets | Group: **off**. Personal: off. | Group still equals the defaults. An owner turns it on deliberately. |
| Relation to channel creation | **independent** | It never grants `create_public_channels` or `create_private_channels`, and those never grant it (#2551). |

### 6.2 The feature switch and the lobby

Two things must both be on before anyone can make a room:
1. **Temporary-room settings** (server policy): `enabled` (default **false**) and the quotas of §6.6. They are read by any operator and written by `change_server_settings`, like the join settings. The route is `GET`/`PUT /v1/temporary-rooms/settings`, in the recent-auth class.
2. **A lobby:** a voice channel marked `temporary_room_lobby: true` in its channel settings, by a `manage_channels` holder. That is the same route and the same class as `posting`. It carries the room template: name pattern, default capacity and default access. In B3, **a lobby must be a public channel** (open question Q6): a temporary room then admits no one outside server membership, and "member-visible" means exactly "public".

### 6.3 Lifecycle and who may trigger each step

| Step | Who | Server-side check (in the write transaction) | Audit |
| --- | --- | --- | --- |
| Create (joining the lobby's voice) | a member of the lobby | the feature is enabled; the caller holds `create_temporary_rooms` (so also `use_voice` and an unbraked voice switch); the caller isn't banned from the lobby; the quotas (§6.6) | `temporary_room_created` (room, lobby, owner) |
| Join a member-visible room | any community member who may join the lobby | as a public channel's self-join, plus `use_voice`, capacity and the lobby's bans | membership as today |
| Join an invite-only room | only people the room owner (or `manage_channels`) added | as a private channel | `member_added` |
| Transfer ownership | the server (§6.5), or a `manage_channels` holder | the eligibility rule of §6.5 | `temporary_room_owner_changed` |
| Delete when empty | the server, after the grace period (default 60 s, configurable within a host ceiling) | no participant in the room; idempotent; reconciled at start for rooms left from before a restart | `temporary_room_closed` (actor `system`) |
| End early | the room owner, lobby managers, `manage_channels` | standing in that room or lobby | `temporary_room_closed` (actor) |

Deleting a room removes every membership, voice token and LiveKit participant, through the same paths as removing a channel member. Anything posted in the room goes with it. Retention is #2551's to decide, but **the audit rows stay**.

### 6.4 Access

The room owner chooses **member-visible** (stored as a public channel) or **invite-only** (stored as a private channel). The server can bound this choice; a later setting may force invite-only. Either way:
- An invite-only room is a private channel. Its existence, members and contents answer 404 to non-members, as ADR-013 decision 1 requires.
- No guest joins a temporary room, and no one joins without being a community member.
- **Bans on the lobby apply** to its rooms.
- A room is never a default channel, and never a link-request or AI-admin approval channel. Writing either is refused (409 `temporary_room_not_allowed`).

### 6.5 The room owner and owner transfer

The room owner holds the **channel-manager standing in that room only** (`manages = 1`), and **never `can_decide`**.

| A room owner can | A room owner can't |
| --- | --- |
| rename the room | make it a default channel, archive it, or create nets in it |
| set its capacity, up to the server's maximum | set `can_decide` or `manages` on anyone |
| switch member-visible and invite-only | add an agent, an operator or an owner (existing manager-add rules) |
| add any member they may know (invite-only rooms) | act in the lobby or any other room |
| remove a participant, stop their voice, or ban them from the room | change the server's quotas or the lobby template |

**Transfer.** When the owner has been out of the room longer than the grace period and others remain, ownership passes to the **earliest-joined remaining participant who is an enabled human holding `create_temporary_rooms` now**. If no one is eligible, the room becomes ownerless: it is managed by `manage_channels` holders and the lobby's managers, and is still deleted when empty. The old owner's `manages` is removed in the same transaction. Ownership doesn't return when the old owner comes back. A `manage_channels` holder may reassign ownership to any eligible participant. This is open question Q7b.

### 6.6 Quotas

These guard against the #2256 pattern (growth by rate, unseen by the owner):

| Quota | Default | Who sets it |
| --- | --- | --- |
| rooms one person owns at once | 1 | settings (`change_server_settings`); host flag is the ceiling |
| room creations per person per hour | 6 | same |
| temporary rooms on the server at once | 20 | same |
| largest capacity a room owner may set | 25 | same |
| reconnect grace before a room is deleted | 60 s | same; host ceiling 10 min |

Each quota is re-checked in the creating transaction. Quotas are **separate** from the channel-creation caps (the 10 per day, and B6's lifetime cap): a temporary room doesn't count as a created channel, and a created channel doesn't count as a room. B6 moves these numbers into the limits block.

### 6.7 Oversight

- Holders of `manage_channels` have operator standing in every room, as in every channel. Joining an invite-only room by operator standing follows §3.7: in B6, managers are told and the audit view shows it.
- A **lobby's managers** may end any room spawned from their lobby and stop voice in it. They don't become members by doing so, and that grants no read of an invite-only room's content.
- Every creation, transfer, access change and deletion is audited.

### 6.8 What a temporary room never does

- It never grants channel creation (#2551).
- It never admits an agent. Agent voice (B4) is by channel grant on a stable channel id, and a later design can add a lobby-level grant.
- It never admits a guest, and it is never a DM or a private call (ADR-017).
- It never becomes a link-request or AI-admin approval channel.
- It never counts as an approval channel for G06.
- Its owner's standing never reaches another channel.

## 7. Admin UX: phase B7 (and the B1 pieces)

The goal is routine administration in one place, consequences shown before commits, and "why" always answerable.

1. **B1:** the setup card (§4.1); the "Who can invite" line and the warning (§4.3); the "invite-only" wording fix in `web/src/SignIn.tsx` and `web/src/admin/JoiningPanel.tsx`.
2. **Permissions page:** a table whose rows are plain-language actions ("Create public channels", "Bring new people in", "Start temporary voice rooms") and whose columns are **Members**, **Operators** and **Agents**. The Agents column links to each agent's grants. Above it are the setup choice or profile badge, "customized" markers, and the limits block (§3.3) with editable numbers.
3. **Consequence preview** on every change, before it is saved: what changes for whom ("Turning this off suspends 7 open links made by 3 people"). The server computes this in a dry-run (`?dry_run=1`) that returns the same document plus the consequences. The dry-run follows strict rules (security review finding 8):
   - **Same guard:** it runs the write's exact guard, including recent auth.
   - **Strict parsing:** an unknown flag is an error, never a real write.
   - **No side effects:** no audit row of a change, and no notifications.
   - **Redaction:** it names only people and channels the caller could already see.
4. **Warnings** shown where the owner looks:
   - the invite-only warning (B1);
   - "Members created N channels this week";
   - "N temporary rooms are open".
5. **Who can, and why:** pick a person or an agent and an action. The answer is yes or no, plus the chain behind it: role cell, brake, channel membership, manager or room-owner right, manifest grant, sponsor ceiling. **DM and call actions are excluded** (ADR-017 D3, D10).
6. **Requests inbox**, one list for link requests (B2), recovery requests (#2263, epic #2257) and agent scope re-approvals (B5). Each opens its existing approval.
7. **Permission audit view:** a filtered audit view of permission, setup-choice, profile, brake, manifest, sponsor and temporary-room changes, member-made links, and operator joins of private channels. Anyone with `read_audit_log` can read it.
8. **Members see only their own effective list** (unchanged, ADR-014 O10), now with "why" for each denied item.

The web client implements this first, and the desktop app gets it through the shared web UI. The CLI gets parity for every read and write (rule 4), though not the visual table.

## 8. Matrix: cells v2 changes

Everything not listed here stays as in inventory §4.

| Action | Actor | Today (`d2b47f35`) | v2 | Phase |
| --- | --- | --- | --- | --- |
| Decide a gated approval | `can_decide` holder | holds the action's permission now; not the requester unless an owner; act-as only if the issuer could | unchanged; **every gate kind** goes through the registry and fails closed (§3.9) | shipped; B2 generalizes |
| Choose what members can do at setup | owner | n/a (Group by default) | open or restricted, once | B1 |
| Create a public channel | member | Y (Group default) | as today on open; N on restricted | B1 |
| Make a member link | member admitted by a member link | Y (`may_invite = 1`) | **unchanged (D2)** | n/a |
| Request a member link | member without issuance | n/a | Y, a gated approval decided by a `manage_members` holder | B2 |
| Create a temporary room | member | n/a | C(`create_temporary_rooms`, default off; the feature on; a lobby member; quotas) | B3 |
| Manage a temporary room | its room owner | n/a | manager standing in that room only, never `can_decide` | B3 |
| Join voice, talk, listen | agent | N (`agents_no_voice`) | C(`voice.join` plus `voice_listen` and/or `voice_talk` on the channel, plus membership; voice brake applies; marked as an agent; audited) | B4 |
| Grant an agent voice | owner / `manage_members` | n/a | owner only (B4); the sponsor within the ceiling, with re-approval (B5) | B4, B5 |
| Create a channel | agent | N | C(`create_channels_owned`, within limits; no moderation) | B5 |
| Join or leave a public channel | agent | N | C(`join_public_channels`) | B5 |
| Read the member directory | agent | N | C(`read_member_directory`, may-know view) | B5 |
| Remove a self-joined agent from a channel | channel manager | N | Y | B5 |
| Widen an agent's manifest | sponsor or owner | applies at once | raises a scope re-approval | B5 |
| Agent keeps working after its sponsor is disabled or demoted | agent | Y | **paused** until reassigned | B5 |
| Join a private channel by operator standing | operator | Y, audited | Y, plus a manager notice and an audit-view entry; a confirmation on restricted or Private servers | B6 |
| Mint a credential, hook or sign-in link for a granted agent | operator with `act_as_members` | only if the caller ⊇ the agent's grants | unchanged | **shipped** (#2286) |
| Any `accessPermission` write | holder losing the permission mid-request | refused (re-read in the transaction) | unchanged | **shipped** (#2306, #2316) |
| Set an AI admin's approval channel | owner | refused if a decider lacks `manage_members` | unchanged | **shipped** (#2307) |
| Lift a brake through the AI-admin door | AI admin | approval | unchanged | **shipped** (#2307) |
| Post in an announcement channel | member | refused unless a manager or `manage_channels` | unchanged | **shipped** (#2427) |

## 9. Migration

**Rule: an upgrade never silently changes who can do what.** Deliberate grants survive. Alpha is unchanged (D6).

| Phase | Migration | Rollback (older `conchd`) |
| --- | --- | --- |
| B1 | Creates `setup_choice`. On a database with principals, it writes `existing` and writes explicit `role_permissions` rows equal to every current effective cell, with one `permissions_frozen` audit row and no revision bump. On an empty database, it writes `pending`. | The table is ignored. The explicit rows equal the values the older binary computes, so behaviour is identical. |
| B2 | Creates `member_link_requests`, a gate table with `approval_id`, requester, note, clamps, `claimed_at` and `invite_id`; adds the nullable `approved_by` and `request_id` to `invites`; adds the link-request channel to the join settings (absent means requests off). | Requests are lost. A link already claimed stays a link made by the requester, which an older binary re-checks against the requester's `make_member_links`. It is then refused if the requester lacks the cell, so it fails closed. |
| B3 | Adds nullable columns on channels (`temporary`, `lobby_id`, `room_owner_id`, `capacity`), a single-row `temporary_room_settings` (disabled), and a quota counter table. The new permission takes its default (member off). | **Close every temporary room before downgrading.** An older binary sees a live room as an ordinary channel managed by its owner. The release note says so. |
| B4 | No table change. The manifest vocabulary grows. | **Remove voice grants before downgrading.** An older binary refuses a manifest with an unknown capability, so the agent is denied everything (fail closed, but disruptive). The release note says so. |
| B5 | Sponsors are backfilled: the manifest's last human writer, or else the owner. Admin agents start owner-sponsored. An agent over its sponsor's ceiling is listed to the owner **before** it is paused, and the owner can reassign it to themselves in one step. No existing agent gains a new grant. | The sponsor table is ignored. Paused agents stay disabled until an owner enables them, which is the safe direction. |
| B6 | Each existing server is labelled with the profile its cells equal, or "custom", and nothing changes. The limits are stored only when the owner lowers one. | The profile and limits are ignored, and the cells and host flags govern, as today. |

Cell changes already revoke live capabilities (sockets, voice, links; inventory §8.1), so the phases need nothing new for sessions or media, except B3's room deletion and B4's agent removal, which use the same paths.

## 10. ADR changes and sign-offs

| ADR | Change | Phase | Status |
| --- | --- | --- | --- |
| **ADR-014** | **A1** setup choice and freeze; **A2** member link requests and the gate invariant; **A3** `create_temporary_rooms` and the room-owner standing; **A4** agent voice grants and the voice brake on agents. Draft: [ADR-014-amendment-permissions-v2.md](../../adr/drafts/ADR-014-amendment-permissions-v2.md). | B1–B4 | **[Nick: ADR-014]**, in its own PR |
| ADR-014 (later) | Member profiles as a stored choice, which reverses the "preset as a stored server mode" rejection; the limits block. | B6 | drafted when B6 comes up |
| ADR-004 | Agents as voice participants: the deferral lifted by D3, for join, talk and listen only. | B4 | **[Nick: other ADR]** |
| ADR-010 | Agent sponsors and the grant ceiling; scope re-approval; the declared per-route agent policy; dual-identity audit. | B5 | **[Nick: other ADR]** |
| ADR-013 | One-line notes: operator private-channel joins are announced (B6), and temporary rooms are channels with a lifetime (B3). | B3, B6 | **[Nick: other ADR]** |
| ADR-017 | Untouched: no agent, temporary room or act-as in DMs or calls. | n/a | n/a |

**What doesn't need an ADR change:**
- B1's warning: new values in closed, client-tolerant vocabularies, as ADR-014 decision 7 and ADR-013 already allow.
- B1's freeze: it writes the same values ADR-014 decision 8 reads.

B1 is shippable on Nick's D1 plus a merged A1, and A1 is small (open question Q13).

**Schema:** every wire change in every phase is additive (§11). There is **no [Nick: schema bump]**.

**Approval-path:**
- B2 (the gate registry and link requests);
- B3 (it changes the store's standing functions: room-owner standing; ADR-014 says those changes are approval-path);
- B5 (scope re-approval and the sponsor pause in `permittedTx`).

Each is marked **[Nick: approval-path]** in §11.

## 11. Delivery plan

Each phase is approved, built and shipped on its own. Phase A (the security fixes) is **done** (§0).

```
B1 setup choice + freeze + warning
 ├─> B2 gate registry + link requests        (approval-path)
 ├─> B3 temporary-room permissions            (approval-path; soft dependency on B1)
 └─> B4 agent voice                          (independent of B2 and B3)
B2 + B4 ─> B5 agents first-class: sponsors, ceiling, re-approval, declared surface, member-like grants (approval-path)
B1 ─> B6 member profiles, limits block, operator-join notice
B2 + B3 + B5 + B6 ─> B7 admin UX: permissions page, dry-run, who-can-and-why, requests inbox, audit view
```

B2, B3 and B4 can run in parallel once B1 merges.

### B1: Setup choice, freeze, invite-only warning

- **Scope:**
  - the setup choice (§4.1): the `--members` flag on `bootstrap-operator` and `operator bootstrap`, `PUT /v1/permissions/setup`, `conch admin permissions setup`, and the web first-owner card;
  - the freeze migration (§4.2);
  - the warnings `member_links_while_invite_only` and `members_can_invite`, and the "Who can invite" wording (§4.3).
- **Out of scope:** profiles, limits, link requests, and any change to defaults.
- **Schema (additive):**
  - the `SetupChoice` vocabulary (`pending`, `open`, `restricted`, `existing`);
  - an optional `setup_choice` on `PermissionsResponseV1`;
  - `PermissionsSetupRequestV1`;
  - one value each in `PermissionsWarning` and `JoinWarning`;
  - the error code `setup_already_chosen`;
  - the audit actions `setup_chosen` and `permissions_frozen`.

  It also needs golden fixtures, `vocabularies.go` and `ts.go` entries, and the regenerated `web/src/schema/`. No MCP tool changes, but the admin door's `get_permissions` output gains the optional field and its fixture.
- **Migration:** §9 B1.
- **Tests:**
  - **Freeze, table-driven:** for every role × permission × principal kind, `permittedTx` answers the same before and after migrating a database from the previous schema. Cases: custom cells, Personal, Group, and a pre-44 camera server.
  - **Fresh database:** `pending`, no rows written.
  - **The setup route:** owner only; recent auth; once; applies exactly the preset; CAS conflict; operator refused; audit rows.
  - **The bootstrap flag:** open, restricted, absent with no terminal (open plus the notice), and invalid.
  - **The setup choice decides nothing:** flipping `setup_choice` in the store changes no `permittedTx` answer, as a table test over the catalog.
  - **The warnings:** signup on/off × member links on/off × choice.
  - **Isolation:** the restricted choice runs the existing personal-preset phase.
  - **Web e2e:** the first-owner card, both choices, and that an existing server never shows it.
  - **The TS schema check.**
- **Sign-off:**
  - **[Nick: ADR-014 A1]**;
  - a security-reviewer pass, since it writes the permissions document;
  - no approval-path work, and no bump.

### B2: Gate registry and member link requests

- **Scope:** the gate registry and the structural and behavioural tests of §3.9, migrating `admin_actions` onto the registry with no behaviour change; then link requests (§3.2):
  - `POST /v2/invites/requests` and `GET /v2/invites/requests` (own; all with `manage_members`);
  - `POST /v2/invites/requests/{id}/claim`;
  - the link-request channel in the join settings, with its decider check;
  - redemption re-checking the approver;
  - `conch invites request|requests|claim`;
  - the request form and the requester's status in the web client.

  There are no MCP tools: requesting a link is a human act, and parity holds through REST.
- **Schema (additive):**
  - `MemberLinkRequestV1`, `CreateMemberLinkRequestRequestV1`, `MemberLinkRequestListV1` and `ClaimMemberLinkRequestResponseV1` (the claim answer carries `InviteV2` and the code once);
  - an optional `link_request_channel_id` on the join settings request and response;
  - optional `approved_by` and `request_id` on `InviteV2`;
  - the error codes `link_requests_off`, `link_request_not_needed` and `link_request_open`;
  - the audit actions `link_requested`, `link_request_claimed` and `link_request_channel_set`;
  - an `approval-object.md` section (gated approvals, I9).

  The approval wire shapes don't change.
- **Migration:** §9 B2.
- **Tests:**
  - `TestEveryApprovalLinkIsAGate` and `TestGatedApprovalSelfDecisionRefused` (§3.9). These land first, in the same PR as the registry.
  - **`TestMemberLinkRequestFullChain`:** request, then ntfy notify, then a `manage_members` decider resolves, then the requester claims once, then redemption, then the audit chain asserted. The negative arms: the requester deciding, a decider without the permission, an act-as decider, the approver losing `manage_members` before redemption (refused), the requester braked after the claim (link closed), a second claim refused, and the code absent from the approval, ntfy and audit.
  - The decider check on naming the channel, plus a race test.
  - Request limits.
  - `dogfood-check`.
- **Sign-off:**
  - **[Nick: ADR-014 A2]**;
  - **[Nick: approval-path]**;
  - a security-reviewer pass.

### B3: Temporary voice rooms (permissions)

- **Scope:** everything in §6 that decides authority:
  - the permission;
  - the settings route;
  - the lobby flag and template on channel settings;
  - the create-on-join gate;
  - the room-owner standing;
  - transfer;
  - the quotas;
  - deletion and reconciliation, as authorization effects;
  - the refusals in §6.8;
  - the isolation rows.

  The room UX and the LiveKit mechanics are #2551's, built on top.
- **Schema (additive):**
  - a `Permission` value `create_temporary_rooms` with `Requires: use_voice`, not agent-grantable, and fixtures for both presets;
  - `TemporaryRoomSettingsV1` and its request;
  - optional `temporary_room_lobby` and a template on channel settings;
  - optional `temporary`, `lobby_id`, `room_owner_id` and `capacity` on the channel shapes (as `posting` was added);
  - the error codes `temporary_rooms_off`, `temporary_room_quota`, `room_full` and `temporary_room_not_allowed`;
  - the audit actions of §6.3;
  - a `conch.temporary_room_changed.v1` event if the feature needs one, which is content-free like `permissions_changed`.
- **Migration:** §9 B3.
- **Tests:**
  - creating is refused without each of: the feature, the permission, `use_voice`, the voice brake, lobby membership, and a ban;
  - each quota at the boundary, with concurrent creations racing the quota (one wins);
  - room-owner standing: each allowed and refused action in the §6.5 table, and "never `can_decide`";
  - a temporary room refused as an approval channel or a link-request channel;
  - an invite-only room answers 404 to non-members, through the isolation matrix;
  - transfer: eligible, none eligible, the owner returning, a race with leave;
  - empty-room deletion after grace, idempotent under concurrent leaves, and reconciliation after a restart;
  - the new permission does nothing on an existing server until both the cell and the feature are on;
  - an approval-path end-to-end test showing a room owner can't decide an approval in the room.
- **Sign-off:**
  - **[Nick: ADR-014 A3]**;
  - **[Nick: approval-path]**, for the standing functions;
  - a security-reviewer pass;
  - **[Nick: other ADR]** for the ADR-013 one-liner.

### B4: Agent voice

- **Scope:** everything in §5.2:
  - the grants;
  - owner-only writing;
  - the agent branch of the voice session route;
  - the server-set marking;
  - the audit rows;
  - the voice brake on agents;
  - removal on narrowing, disable and leave;
  - the fixture agent's voice grant for #1607.
- **Schema (additive):**
  - a `Capability` value `voice.join`;
  - `ChannelPermission` values `voice_listen` and `voice_talk`;
  - an optional `agent` on `VoiceParticipantV2` and on the occupancy entries;
  - the audit action `voice_session_ended`;
  - manifest fixtures with voice grants.

  The MCP tool definitions that print a manifest are re-synced.
- **Migration:** none (§9 B4).
- **Tests:**
  - the token grant table: listen-only, talk-only, both, none, mapped to `canPublish`, the sources and `canSubscribe`, and never screen share, camera or data;
  - refused without membership, capability or channel grant, or when braked, disabled or archived, each with `agents_no_voice` or the existing code;
  - a non-owner granting voice is refused;
  - the name and attribute are set by the server and an agent can't override them;
  - removal within the existing bound on narrowing, brake, disable and leave;
  - the audit rows on join and leave;
  - the companion, private-call and DM routes still refuse agents;
  - the isolation media rows;
  - an e2e test with a real LiveKit, where a fixture agent joins, talks, is heard, listens and is marked.
- **Sign-off:**
  - **[Nick: ADR-014 A4]**;
  - **[Nick: other ADR (ADR-004)]**;
  - a security-reviewer pass, since it touches media tokens.

  It isn't approval-path.

### B5: Agents first-class

- **Scope:** §5.3–§5.5:
  - sponsors, the pause and reassignment;
  - the runtime grant ceiling;
  - scope re-approval, a new gate in the B2 registry;
  - the declared per-route agent policy;
  - dual-identity audit;
  - the member-like grants;
  - the fixture agent;
  - relaxing B4's owner-only voice grant to the sponsor ceiling.
- **Schema (additive):**
  - the agent profile's sponsor field;
  - an optional `sponsor` on audit rows;
  - three agent-grantable permissions;
  - the scope-request shapes.
- **Migration:** §9 B5.
- **Tests:**
  - sponsor loss → pause (via role change, disable and demotion);
  - ceiling re-evaluation on each trigger;
  - `TestAgentScopeRequestFullChain` (approval-path), with the sponsor-as-decider and writer-as-decider arms refused;
  - `TestRouteTable` requires an agent decision for every route;
  - the new grants allowed and refused in the isolation matrix.
- **Sign-off:**
  - **[Nick: other ADR (ADR-010)]**;
  - **[Nick: approval-path]**;
  - a security-reviewer pass.

### B6: Member profiles, limits and stale authority

- **Scope:**
  - Private, Community and Workplace (§4.4), stored as a choice;
  - the limits block (§3.3);
  - the operator private-channel join notice and confirmation (§3.7);
  - moving the temporary-room quotas into the limits block.
- **Schema (additive):** an optional `profile` and `limits` on the permissions document, and new vocabulary values.
- **Tests:**
  - profile expansion;
  - the zero and absent semantics of every limit;
  - the host ceiling;
  - the notice;
  - the isolation profile phases.
- **Sign-off:**
  - **[Nick: ADR-014, the later item]** (a stored profile, the limits);
  - **[Nick: other ADR (ADR-013)]**;
  - a security-reviewer pass.

### B7: Admin UX

- **Scope:** §7, items 2–8.
- **Schema (additive):** the dry-run answer with consequences, and the explanation field on preview.
- **Tests:** the dry-run rules (same guard, strict parsing, no side effects, redaction); who-can-and-why for each chain link; DM and call actions excluded; web e2e for each screen; a UI pass (`ui-pass` skill).
- **Sign-off:** a UI pass, and a security-reviewer pass on the dry-run.

### Verification across phases

- The security-reviewer pass is listed in each phase above.
- Before the first release that contains B2–B5, an independent review checks the whole matrix (§8) against the isolation results.

## 12. Open questions for Nick

Each question has a recommendation. Answering "take the recommendations" settles all of them.

| # | Question | Recommendation |
| --- | --- | --- |
| Q1 | A new server whose owner never answers the setup card: run open (today's defaults) or restricted? | **Open.** It matches D1 and D6, and ADR-014's "a later default keeps the old behaviour". The card and the warning stay until the owner answers. |
| Q2 | Is "restricted" exactly the existing Personal preset, which also hides the member directory? | **Yes.** It reuses a preset that is already tested, and a restricted server is usually a private one. If you want the directory on, B1 adds a third preset value instead, which is additive. |
| Q3 | `conchd bootstrap-operator` with no flag and no terminal: default to open with a notice, or refuse? | **Open with a notice.** Refusing would break `ops/` scripts, and open is today's behaviour. |
| Q4 | Link requests go to one link-request channel named in the join settings, are off until one is named, and need deciders who hold `manage_members`. | **Yes.** It is the same rule #2307 applied to AI-admin channels. |
| Q5 | `create_temporary_rooms`: member cell default off, operator cell on, and not in the Group preset. | **Yes.** It matches #2551's "disabled by default" and ADR-014 decision 2. |
| Q6 | Temporary-room lobbies are public channels only in B3. | **Yes.** It keeps "member-visible" equal to "public" and adds no new visibility meaning. Private lobbies can come later. |
| Q7 | In B4, granting an agent voice is owner-only; B5 relaxes it to the sponsor within the ceiling. | **Yes.** Listening captures people's audio, and there is no sponsor ceiling until B5. |
| Q7b | On temporary-room transfer, the earliest-joined eligible human takes over; if no one is eligible, the room is ownerless and operators oversee it; ownership doesn't come back automatically. | **Yes.** |
| Q8 | `voice_listen` receives what a human hears and sees in the room (audio plus share and camera video), or audio only? | **Like a person (D3).** LiveKit's token has no audio-only subscribe switch, so audio-only would need per-track work. If you want audio-only, B4 adds a separate grant later. |
| Q9 | An agent joining voice is shown by the server-set "(agent)" name, a badge and the audit, with no chat line in the channel. | **Yes.** A chat line on every test join is noise. |
| Q10 | Drop the first draft's "creators no longer get `can_decide`"? | **Drop it.** #2287 and #2307 already keep creators from deciding anything that grants authority. B7 lists creator-approvers instead. |
| Q11 | The first draft's owner notice on every member-made link: a notification, or a filter in the audit view? | **An audit-view filter** (B7). D2 makes member invites normal on open servers, so a per-link notification is noise. |
| Q12 | Call the D5 presets "member profiles", not "server modes", because ADR-011 already has a server mode (normal or temporary). | **Yes.** |
| Q13 | Merge the ADR-014 amendment as one PR covering A1–A4 now, or one item per phase? | **One PR now** for A1–A4, so B2, B3 and B4 aren't each blocked on ADR text. The B6 item comes later on its own. |

## 13. Security review of this design

**First review (2026-12-01, security-reviewer agent): CHANGES, nine findings, all folded in.** Their status now:
- Finding 1, decision-time authority: **shipped** (#2287).
- Finding 2, the subset rule at use, at rotation and on widening: **shipped** (#2286).
- Finding 3, the runtime sponsor ceiling with pause as disable: B5, §5.3.
- Finding 4, the requester as maker of a requested link: B2, §3.2, refined: the requester is the maker and the authority is re-checked against the approver.
- Finding 5, agent grants without moderation: B5, §5.4.
- Finding 6, Private as the server-side default and the joiner brake in every mode: **superseded by D1 and D2.** The unanswered default is open (Q1), and there's no joiner brake. The B1 warning and the restricted choice are the compensating controls.
- Finding 7, the gate on lifting brakes: **shipped** (#2307).
- Finding 8, the dry-run rules: B7, §7.
- Finding 9, explicit zero in limits: B6, §3.3.

**This revision needs a fresh security review** before B1 is approved. In scope: §3.9 (the gate registry and its fail-closed test), §4.2 (the freeze), §5.2 (agent media tokens and marking) and §6 (temporary-room standing and quotas).
