# Permissions v2, part 3: target design, admin UX, presets and migration

Status: **Proposed, revised 2026-12-08** after the independent security review (§13) and for Nick's in-session decision that agents are like people in voice and video (§12.1 U11), after his 2026-12-07 update on PR #2610 (§12.1), which followed his 2026-12-06 decisions on PR #2288. Epic #2265; covers #2272 P3, #2273 P4 and #2274 P5. Each phase in §11 comes to Nick separately, phase by phase. **B1 is the phase now up for approval** (§11, "B1 — for approval"). The 2026-12-07 update is design direction, not approval of any phase or of this PR.
Baseline: re-checked against `main` at `d2b47f35` (2026-12-06). The first draft read `5a01e69f` (2026-12-01). The 2026-12-07 revision re-read the LiveKit token and room-API code (`internal/server/livekit/token.go`, `client.go`, `voice_presence.go`) at `b669f5d8` for §5.2; the 2026-12-08 revision re-verified §5.2 and the B1 code citations against `origin/main` at `cc98437d`.
Inputs: [01-inventory.md](01-inventory.md) (current code, gaps G01–G17, recommendations R1–R13), [02-competitors.md](02-competitors.md) (seven products, three scenarios), #2551 (temporary voice rooms), #2256 (the alpha incident).

**Multi-community instances (2026-12-18).** Nick accepted ADR-024 and approved B3–B7 on 2026-12-18 (B2b on 2026-12-15). [04-multi-community.md](04-multi-community.md) (#3076) maps every concept here to a scope: community, instance or account. It also gives the instance admin's and break-glass's relation to each, the per-community version of B3–B7, and a revised order for them (§5 there). Where this document says "server", read "community" on a multi-community instance. A single-community server is unchanged.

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

**Update of 2026-12-07** (PR #2610; recorded in full in §12.1). D1–D6 stand unchanged. Nick accepted Q1–Q7, Q7b and Q9–Q13 with conditions and revised Q8 to microphone audio only. The conditions are folded into §3.2, §3.9, §4.1, §5.2, §5.3, §6 and §11. The order of work is B1 first, then B3 and B4, with B2 independent where safe (§11).

**Decision of 2026-12-08** (Nick, in session: "i want agents to be like ppl especially for testing"; §12.1). It **supersedes the 12-07 Q8 narrowing**: an agent's voice and media rights are a member's, video and screen share included, under the same cells, brakes and caps. The accountability conditions of 12-07 stay (§5.2).

## 0. What has shipped since the first draft

The first draft (2026-12-01) listed these as "phase A, to do". They are on `main` now:

| Item (first-draft section) | Gap | Shipped in | What exists now |
| --- | --- | --- | --- |
| Subset rule for act-as of agents (§3.6) | G03 | #2286 (`a77c0e7f`, `ceed6c34`) | An issuer must hold every permission in the target agent's manifest before minting, rotating or binding a hook. The door runs an agent's grant only on a self-made, owner-issued or host-issued credential, or on one whose issuer still holds the grants. Widening `Permissions` revokes the agent's credentials and hooks that a non-owner issued. Migration 60 swept the existing ones once. Tests: `TestActAsMintDoesNotEscalate` and the isolation row `actAsCannotEscalateRow`. |
| Decision-time authority for approvals (§3.8) | (security review finding 1) | #2287 (`7c1a5f0a`, `c85f93f2`, `449c0d0a`), #2261 (`f1dc199b`) | Covers an approval that **gates an administrative action**. In the deciding transaction the decider must hold the action's permission now. The requester can't decide unless they're an owner. A credential someone else issued decides only if its issuer could. A kept sign-in needs fresh proof. A vote stops counting once its decider loses the permission. An unmapped action fails closed. Test: `TestDecisionTimeAuthorityFullChain`. **Not shipped:** the "not the agent's sponsor" clause, because sponsors don't exist yet (B5). |
| `requirePermissionTx` and the structural test (§3.5) | G04 | #2306 (`cdf24e67`, `c90aadec`), #2316 (`4c92ec7e`) | Every `accessPermission` write re-reads its permission inside the write transaction. Test: `TestEveryAuthorityRouteReadsItsPermissionInTx`, which covers `accessPermission` routes only (`authority_guard_test.go`); an owner-only route outside that class must re-read the owner mark in its own transaction and pin it with its own test (B1's setup route does, §4.1). Only five read routes are allowlisted. |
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
| **I10** | **An agent in a voice room is always marked as an agent by the server, in identity metadata the agent can't change, and its actual media joins and leaves (as LiveKit reports them, not token issues) are audited.** | n/a (agents have no voice). | **B4** |
| **I11** | **A temporary room never widens access:** it admits no one its lobby and the server's membership rules would not, and owning one confers nothing outside it: no permanent-channel management, no general admin power, no approval decisions and no permission escalation. | n/a | **B3** |
| **I12** | **An agent's voice and media rights equal a member's** (talk, listen, receive and publish camera and screen share), under the same member cells, brakes, caps and routes, enforced by the same server-side LiveKit controls; never more than a member's, and never without a channel grant. | n/a | **B4** |

## 3. Target authorization architecture

### 3.1 Actors and scopes

The actors are those of inventory §2.1: owner, operator, member, channel manager (a per-channel right, not a role), guest (inert until #1005 returns), agent and AI administrator, plus act-as holders. v2 adds one per-room standing, the **temporary room owner** (§6.5). It is the channel-manager right confined to one temporary room, and it is not a role.

The scopes are server, channel, DM, net and media. The full action × actor × scope matrix is inventory §4. **§8 below lists only the cells v2 changes.** On a multi-community instance (ADR-024), "server" scope is the community, and the instance admin is a separate layer with no community authority ([04-multi-community.md](04-multi-community.md) §1–§3).

### 3.2 Admission, issuance and request (G01, G11; 02 §6 row 5)

These are three separate controls, each with its own words in the UI.

1. **Admission:** who may become a member. This means open sign-up on or off, plus invites paused. It's unchanged. The UI stops saying "invite-only" on its own and says: "The address doesn't let anyone in. *Who can invite:* members and operators" (or "operators only"). That is phase B1.
2. **Issuance:** who may mint member links. The `make_member_links` cell and the `may_invite` brake are **unchanged**. **Per decision D2, there is no new-joiner lockdown.** A joiner is still created with `may_invite = 1` (`store/invites.go`, "Every member the community model makes has voice and the may_invite brake on"). A server that doesn't want members inviting chooses restricted at setup (B1), or turns the member cell off, as today. The first draft's `new_members_may_invite` field and its migration banner are dropped.
   - **Open invites keep their safeguards** (condition of 2026-12-07). These exist on `main` and no phase weakens them:
     - **rate limits:** making links is limited per principal, operators included; preview and redemption are limited per client address; and redemptions are limited server-wide, counting **successful** redemptions only (`invite_limits.go`, ADR-008 §4). The buckets are in memory and refill on a restart, so the worst case is one extra burst per restart. Refusals are audited as `invite_rate_limited`;
     - **expiry:** a member link that names no expiry lasts `member_link_default_expiry_seconds` (default 7 days), an explicit expiry is at most a year ahead, and only a `manage_members` holder may make a link that never expires (`pkg/schema/invite_v2.go`);
     - **no use cap by default:** a member link with no `max_uses` can be redeemed any number of times until it expires or is closed (`invite_v2.go`); the per-person allowance and the redemption limits bound it;
     - **revocation:** the maker or a `manage_members` holder closes a link, and a brake, disable or a cell turned off suspends the maker's open links (inventory §8.1);
     - **audit:** `invite_created`, `invite_redeemed`, `invite_closed`, `invite_suspended` and `invite_resumed`.
   - One gap stays open: when an owner sets `member_link_default_expiry_seconds` to 0, a member's link that names no expiry has none. B1 doesn't change it (D6); question Q14 (§12.2) asks whether a member's link should always expire.
3. **Request:** a member who can't issue links may **ask** for one. This is phase B2, a new gated approval kind. It matters mostly on restricted servers and for people under a brake.
   - **Who may ask:** an enabled human member who doesn't hold `make_member_links` now (the member cell is off, or an operator set their `may_invite` to 0). They may hold at most one open request at a time and make at most five a day. A holder is told to make the link directly (409 `link_request_not_needed`). Agents and owners never request.
   - **Where it goes:** to the server's **link-request channel**, which the owner (or a `change_server_settings` holder) names in the join settings. Requests are off until one is named (409 `link_requests_off`). Naming a channel is refused if any `can_decide` member there lacks `manage_members`, the same check #2307 made for AI-admin approval channels.
   - **Who decides:** under §3.9. The decider must hold `manage_members` at decision time, can't be the requester, and must use a credential whose issuer could decide.
   - **A braked requester is shown as braked.** A request from a member whose `may_invite` is 0 (an operator took their links away) is allowed, because asking is the route back, but the approval card, the CLI listing and the requests inbox say so first: "Their invite permission was turned off by <operator> on <date>." The decider sees the brake before deciding.
   - **Who the maker is:** the **requester**. The link counts against the requester's allowance, it's closed when the requester is braked, disabled or demoted, and `invited_by` names the requester. The approver is recorded as `approved_by`. **The authority behind the link is the approver's:** at preview and redemption the server re-checks that the approver still holds `manage_members` (or is an owner), instead of the requester's `make_member_links`.
   - **What gets minted:** the link is clamped as the AI-admin door clamps links: at most 5 uses, at most 7 days, no landing channels, and never "never expires". It is minted **once**, from the stored request, when the requester claims it after approval. The claim is a one-shot step like `run_approved_action`.
   - **Where the code goes:** only to the requester, in the claim answer. It never goes into the approval card, ntfy or the audit log.

The first draft also proposed "one owner-visible event per member-made link". That is moved to the permission audit view of B7 as a filter, not a notification (Q11, accepted 2026-12-07).

### 3.3 Caps become policy (G11, R7): phase B6

The permissions document gains a read-only **limits** block. It holds the personal link allowance (open links per person), links per hour, channels per day, a new **lifetime cap on channels created per member** (default 10), and the temporary-room quotas of §6.6. The owner can lower each limit, and host flags become ceilings. On the wire, **0 means none allowed** and an absent field means the default. Some code reads 0 as "default" or "no bound" (`store/invites.go`, `store/channels_rename.go`), so those cases are made explicit and pinned by tests (security review finding 9).

### 3.4 Channel-creator rights (G05, R5, R6)

- A channel's creator still becomes its **manager** (ADR-013 decision 2), and still gets `can_decide = 1` (`addChannelCreatorTx`).
- **What shipped changes the risk.** Since #2287, `can_decide` alone can't approve anything that grants authority: a gated approval needs the action's permission at decision time. Since #2307, an AI administrator's approval channel can't have a decider without `manage_members`. B2 extends both checks to link requests (§3.9). A creator's `can_decide` therefore decides only **ordinary** approvals in their own channel, which grant nothing the requester couldn't do.
- **Recommendation:** drop the first draft's "creators no longer get `can_decide`". It would change a published behaviour (ADR-013 O9) for little remaining benefit. Instead, B7 **lists** creator-approvers on the channel's members panel ("approver since they created it") (Q10, accepted 2026-12-07).

### 3.5 Enforcement and structure (G04, G15, R4, R8, R10)

- **Shipped:** `requirePermissionTx` with its structural test (#2306, #2316); the widening-actions build test (#2307); the gate on lifting a brake through the door (#2307).
- **B5:** **agent policy is declared per route** in the route table (`agent: allowed | manifest | refused(reason)`) and pinned by `TestRouteTable`. The `denyAgent*` wrappers become data, and a new route without an agent decision fails the build. B4 must not add a new wrapper: it changes the voice routes' refusal into a manifest check, which B5 then records in the table.

### 3.6 The subset rule for act-as and agents (G03, I4): shipped

This shipped in #2286; §0 lists what it covers. It is the existing basis for B5's sponsor ceiling. Nothing in B1–B3 changes it. **The shipped rule covers the manifest's `Permissions` only** (`store/act_as_subset.go`), not channel grants, so it does not by itself stop an operator with `act_as_members` minting an agent credential and joining voice as the agent. B4 adds that case explicitly (§5.2, "Act-as and agent voice").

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
- (d) The decider's credential is self-made, or its issuer could decide, by (c) as well as (b): one the requester made decides nothing unless they are an owner (#3162).
- (e) **Fail closed in every other case.** An approval linked from a gate table not in the registry, an approval linked from more than one gate table, or a gate whose permission can't be resolved is refused with `ErrDecisionNeedsPermission`. It is never treated as ordinary.
- (f) The consequence runs **once**, from the stored row, after an approved resolution. It never runs from client input (`claimed_at`, as the door's run does).

**The checks that enforce it:**
- **Runtime:** `checkDeciderAuthorityTx` and `countHoldersTx` in `store/approvals.go`. B2 replaces the single `admin_actions` lookup in `requiredDecisionPermissionTx` with a **gate registry**: one entry per gate table, each giving the table and a function from the row to the required permission. The lookup walks every registered table. It has to, because today an approval with no `admin_actions` row is treated as ordinary, and a new kind that forgot to register would let its requester approve it. That is the hole this invariant closes.
- **Structural test (new in B2), `TestEveryApprovalLinkIsAGate`:** it reads `sqlite_master` and `pragma_foreign_key_list` for every table with a foreign key to `approvals(id)`. It fails unless the table is in the gate registry or in a short allowlist of non-gating tables, each with a reason (`approval_decisions`, `approval_resolutions`). A new approval kind that forgets the registry fails the build.
- **Behavioural test (new in B2), `TestGatedApprovalSelfDecisionRefused`:** it is table-driven over every registered gate. For each, it checks that the requester as decider gets `ErrSelfDecision`, a decider without the permission gets `ErrDecisionNeedsPermission`, an act-as credential from a lesser issuer gets `ErrActAsDecision`, and an owner succeeds. A gate added to the registry without a row in this table fails the test.
- **End to end:** each new gate kind ships its own full request → notify → resolve → audit test (CLAUDE.md rule 3), plus `dogfood-check`. **[Nick: approval-path]**

**The `admin_actions` entry** resolves to the catalog's decision permission for the action, the one `operatorPermission()` gives today (`server.go`), not to a fixed permission. A row in `TestGatedApprovalSelfDecisionRefused` for an account-recovery action pins it, because that action's permission differs from the door's common case.

**The invariant needs authentication.** Under `--auth off` the deciding path checks no decider (`CastDecision`, `store/approvals.go`); I9 holds only with authentication on, as every authority rule does. B2 says so in `approval-object.md`.

**Registry coverage fails closed** (condition of 2026-12-07). The registry is the only place that says an approval is gated, so a gap in it must refuse, never admit:
- **Every privileged approval kind is registered before it ships.** That is the AI-admin catalog actions (B2 migrates them), member link requests (B2) and agent scope re-approvals (B5). A phase that adds a kind of approval whose resolution makes the server act adds its gate table and registry entry in the same PR, or the structural test fails.
- **A consequence that doesn't hang off a foreign key is still covered.** If a later kind links to its approval some other way (a column holding an approval id without a declared foreign key, or a `kind` value on the approval), `TestEveryApprovalLinkIsAGate` also scans every column named `approval_id` or ending `_approval_id`, with or without a foreign key, and fails on one outside the registry and the allowlist.
- **No standing implies a decision.** Channel-manager standing, a temporary room's owner standing (§6.5) and a sponsor's relation to an agent (B5) never satisfy (b): the gate names a catalog permission, and only `permittedTx` answers it. B3 and B5 each add a row to `TestGatedApprovalSelfDecisionRefused` showing that standing alone is refused.
- **An unregistered table is found at start, not only by a test.** At startup, after migrations, conchd runs the structural test's query against the live schema: any table or `approval_id` column referring to approvals that is neither registered nor allowlisted makes conchd refuse to start, with the table named. A build that forgot the registry can't run against a database that has the table.
- **An unregistered kind met at decision time is refused and logged.** As a second line, a deciding transaction that meets an approval linked from an unregistered table refuses with `ErrDecisionNeedsPermission` and writes one `approval_gate_unregistered` audit row naming the table.

`docs/design/approval-object.md` gains a short "gated approvals" section stating this invariant, in the same PR as the registry (schema, design doc and MCP definitions stay in sync). The approval wire shape doesn't change.

## 4. The setup choice, and fuller profiles later

**Naming.** ADR-011 already uses "server mode" for `CONCHD_MODE=normal|temporary`, stored in the `server_mode` table. To avoid two meanings, this design says **setup choice** for D1 and **member profiles** for the fuller presets of D5 (Q12, accepted 2026-12-07).

### 4.1 The setup choice (D1): phase B1

**Updated 2026-12-28 (#3159, reported in #3473).** The defaults on a new, pending server let members create private channels. Open selects Community and turns that permission off.

| Setup choice | Member column it applies | One-sentence description at setup |
| --- | --- | --- |
| **Open** (Nick's servers) | the **Community** profile, with public channel creation, member links, the member directory, voice, screen share and camera. Private channel creation is off | "Anyone here can start channels and invite people. Good for trying Conch with friends who'll bring others." |
| **Restricted** | the **Personal** preset: no channel creation, no member links, **no member directory**; voice, screen share and camera on | "Only you and your operators create channels and invite people. Members can still talk, share and join public channels. **Members won't see a list of everyone on the server**, only the people they share a channel with." |

**Disclosing the hidden directory** (Q2, accepted 2026-12-07 on this condition). Restricted is the Personal preset, so it turns `see_member_directory` off for members. The choice must say so wherever it is offered, in the words above or the CLI's equivalent:
- the web card shows the restricted description with the directory sentence, not behind a "more" link;
- `conchd bootstrap-operator` and `operator bootstrap`, when they ask on a terminal, print both descriptions in full before the prompt, and print the chosen one after a flag;
- `conch admin permissions setup restricted` prints the description before it applies, and `--help` lists what each choice turns off;
- the `setup_chosen` audit row lists the member cells the choice turned off.

An owner who wants restricted with the directory on turns the one cell back on afterwards; no third preset is added in B1.

- **It applies a profile once** and stores the profile label, as described in ADR-014's B6 amendment. The cells stay authoritative. Changing a cell later doesn't change the recorded choice, and the recorded choice never decides anything.
- **Where it is offered:**
  - The host CLI: `conchd bootstrap-operator --members open|restricted`, and the same flag on `conchd operator bootstrap`. On a terminal with no flag, it asks. With no terminal and no flag, it **leaves the choice `pending`** (which runs the defaults) and prints one line saying so; the owner is asked at first sign-in. This refines Q3 (accepted 2026-12-07) after the 2026-12-08 security review: a script must not answer for the owner. On a database whose choice is not `pending`, `--members` is refused and nothing is written.
  - The web client: on the first owner sign-in, while the choice is pending, a card asks "What can members do?" with the two choices. The card writes through a REST route (below), so the browser has no capability the API lacks (rule 4).
  - The `conch` CLI: `conch admin permissions setup open|restricted`.
- **Unanswered:** a server whose owner hasn't answered runs the defaults, including private channel creation for members. It keeps showing the card and the warning of §4.3. See Q1 for the original B1 decision.
- **Stored state:** one row, `setup_choice` (`pending | open | restricted | existing`), with `chosen_by` and `chosen_at`. **No authorization check reads it**, and a test pins this (§11, B1). It exists so that clients know whether to show the card, and so that the audit trail says how a server began.
- **REST:** `PUT /v1/permissions/setup` with body `{"choice":"open"|"restricted","revision":N}`. It answers `PermissionsResponseV1`. After it, presets and cells change through `PUT /v1/permissions` as today. The rules, each from the 2026-12-08 security review:
  - **Owner only, once, decided in the write transaction.** The handler opens one `BEGIN IMMEDIATE` write transaction and, inside it, re-reads the caller's owner mark and `setup_choice`. A caller who is not an owner now, or a choice that is no longer `pending`, is refused there (403, or 409 `setup_already_chosen`). The shared `putPermissionsTx` authorizes any `change_server_settings` holder and dispatched agents, so the setup route doesn't rely on its authorization; it calls it only after its own owner check, and refuses agents and the AI-admin door outright. `TestEveryAuthorityRouteReadsItsPermissionInTx` covers `accessPermission` routes only, so this route carries its own test.
  - **Every configurable cell is written.** `putPermissionsTx` writes only changed cells, so applying a preset through it would leave unchanged cells reading defaults. The setup transaction writes an explicit `role_permissions` row for every configurable cell, both columns, using the profile for member values and keeping the operator column's current values, so a later change of a default can't move a server that answered.
  - **Conflicts are handled.** Applying a preset can hit 409 `permissions_conflict` when a stored operator cell is off (for example `use_camera`, pinned off by migration 44 on a database with history but no principal) and the preset turns the member cell on. Restricted never turns a member cell on, so only open can; for open, the member cell is clamped to the operator cell, the answer lists the clamped cells, and `setup_chosen` records them.
  - **Recent authentication** applies to browser sessions only: the route is added to `recentAuthRoutes`, and as for every route in the class, a script credential passes (`operator_auth.go`, the S15 boundary). The owner check above applies to both.
  - **Under `--auth off`** the handler refuses a request with no caller, as `handlePutPermissions` does.
  - **The same post-write effects** as `PUT /v1/permissions` (`permissions.go`): the permissions-changed event, the directory and private-call re-snapshot, and voice, share and camera withdrawal. Restricted on a server with connected members and open member links suspends those links and refreshes those members' directory views through that path.
  - **Audit:** the write records `setup_chosen` and `profile_chosen`. It also records `permissions_changed` when a cell or limit changes. Open on a default server records all three because it turns off private channel creation for members.

### 4.2 Existing servers are frozen (D1, D6): phase B1

The B1 migration does two things on a database **with history**, by the test migration 44 uses (`store/camera_default.go`): any principal, any audit row, or any server setting. A database with history but no principal is therefore frozen too.
1. It writes `setup_choice = existing`, so no card is shown.
2. It **writes an explicit `role_permissions` row for every configurable cell**, member and operator columns alike, equal to that cell's effective value now. That includes `use_camera` off on servers from before migration 44.

**The freeze uses a literal snapshot.** The migration carries its own table of the twelve B1 permissions and their defaults per column, written out as literals, as migration 44 does (`camera_default.go`). It never calls `schema.Permissions()` or `Default()`, which a later binary may change. A test pins the literal table against a fixture checked into the repository, not against values computed by the same binary. **Any later change to a default must also pin `pending` servers** (write explicit rows for them in its own migration), because a `pending` server runs defaults.

It writes one audit row, `permissions_frozen`, listing the cells. It doesn't bump the revision and sends no `permissions_changed` event, because no effective value changes.

**Why freeze when nothing changes:** today "existing servers keep what they have" is true only because the defaults happen to be unchanged. Writing the rows makes it a stored fact. Later phases can then change what a *new* server gets (B6 profiles, for example) without touching an existing one. A permission added later (such as B3's `create_temporary_rooms`) still takes its own default, under ADR-014 decision 2.

Alpha, under D6: its cells are written exactly as they are. Nothing is turned off, and no banner asks the owner to change anything.

A new database (no history at migration time) gets `setup_choice = pending` and writes no cells. Its cells read the defaults until the owner answers. Members can create public and private channels.

### 4.3 The invite-only warning (I2, R1): phase B1

There's a new warning for the missing direction of `open_signup_on`:
- `PermissionsWarning` `member_links_while_invite_only` in `GET /v1/permissions`;
- `JoinWarning` `members_can_invite` in the authenticated join settings answer that the admin panel reads.

**Not on the sign-in page.** The sign-in page reads `GET /v1/join`, which is `accessExempt` and whose `JoinInfoV1` promises "nothing else" about the server (`web/src/SignIn.tsx`). B1 adds nothing to it: no cell-derived fact reaches an unauthenticated reader. The sign-in page's "This server is invite-only." becomes a static sentence that is true whatever the cells are, such as "You need an invite link or an account to join." "Who can invite" appears only in the authenticated admin panel and the CLI.

Each is raised when open sign-up is off and the member cell of `make_member_links` is on. As every warning does (ADR-014 decision 5), it informs and never refuses.

The UI renders it as the "Who can invite" line of §3.2:
- On a server whose choice is open, it is a neutral line, because members inviting is intended there.
- On a `pending`, restricted or existing server, it is a visible warning with a link to the cell. A `pending` server runs the defaults without the owner having chosen them, so the warning is visible there.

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

The Open setup choice stores Community and Restricted stores Private. B6 maps each existing server to the profile its cells equal, or to "custom", and changes nothing.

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
| **Grant ceiling** (B5) | An agent's grants never exceed what its sponsor could do now, and the sponsor may delegate only a narrow part of that (§5.3, "Delegation is narrow"). Each channel grant needs the sponsor to be a **member** of that channel now; `manage_channels` alone doesn't let a sponsor delegate into a channel they aren't in. Each voice grant needs the sponsor to hold `use_voice` and be a member of that channel. `Permissions` stays owner-only. |
| **`agentMediaHeld`** (B4) | The one helper that answers `use_voice`, `share_screen` and `use_camera` for an agent: the member column's cell and the agent's voice brake, as for a member. `permittedTx` is unchanged (§5.2). |
| **Platform recording** | The server or LiveKit storing a room's media (for example by LiveKit egress). ADR-004: "Audio is not recorded". No grant in this design allows it. |
| **Agent retention** | An agent keeping media it was allowed to receive, audio or video. The server can't prevent it after delivery; it is disclosed, not enforced (§5.2). |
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

### 5.2 Agent voice and video like a person (D3; Nick 2026-12-08): phase B4

Nick, 2026-12-08: "i want agents to be like ppl especially for testing." This supersedes the 2026-12-07 narrowing of Q8 (§12.1). **An agent's voice and media rights are a member's:** it talks, listens, receives cameras and screen shares (video and audio), and publishes a camera and a screen share, under the same cells, brakes, caps and routes a member has. Nothing restricts an agent beyond a member. What sets it apart is **accountability**: it is marked as an agent in metadata it can't change, its actual media joins and leaves are audited, its tokens are checked against replay, and someone answers for its grants.

#### What LiveKit enforces (context)

Re-verified at `cc98437d` (2026-12-08), LiveKit 1.13.7 (`ops/deploy/livekit.service`), conchd controls media with these server-side levers, and the agent gets the same ones a person does:

| Control | Server-side? | Used by conchd today | For an agent in B4 |
| --- | --- | --- | --- |
| Join token `canSubscribe` (`livekit/token.go`, `joinGrant`) | yes | on for a person; set per companion and viewer | on with `voice_listen`, as for a person. It is all or nothing: the agent receives every track a person in the room receives. |
| Join token `canPublishSources` | yes | `["microphone"]` for a person; `["screen_share"]` for a share companion | `["microphone"]` with `voice_talk`, as for a person; the share companion's as for a person. |
| Room API `UpdateParticipant` (only from `voice_permission_fn.go`) | yes | grants and withdraws share and camera sources | the same, through the same permission function, for an agent's share and camera claims. |
| Room API `RemoveParticipant` / `Evict` | yes | the poller and every revoking route | the same; and the replay and mismatch checks below. |
| Token `name`, `attributes`; grant `canUpdateOwnMetadata` | yes: fixed by the token; a participant changes its own only with `canUpdateOwnMetadata` | no name or attributes written; `canUpdateOwnMetadata` not written (LiveKit's default is off) | name and attributes written by conchd; `canUpdateOwnMetadata` written `false` (marking, below). |
| Token revocation (`jti` blacklist) | **no:** LiveKit checks a token only at connect, ignores `jti`, and allows about 60 s past `exp` | 15 s tokens with a random `jti` | not a control: see the next row. |
| LiveKit's own participant tokens | LiveKit sends each connection fresh tokens of its own (on connect and with every `UpdateParticipant`, `client.go`), which last about ten minutes after the last connection (`voice_presence.go`, `voiceRetiredKeep`) | `RemoveParticipant` doesn't stop a rejoin on them (`client.go`) | **the real revocation window is about ten minutes, not conchd's 15 s.** Only **room rotation** (#161) ends it: the room gets a new name, and every token for the old one is useless. |
| Grant JSON keys | yes | `joinGrant` writes `roomJoin`, `room`, `canSubscribe`, `canPublish`, `canPublishData`, `canPublishSources` | an agent's token never carries `hidden`, `recorder`, `roomAdmin`, `roomCreate`, `roomList` or `canUpdateOwnMetadata: true`; a test pins the exact key set. |

Server-driven `UpdateSubscriptions` and publisher-set track subscription permissions are not used and are not a boundary (ADR-004 spike). Parity needs neither.

#### Grants

The scoped-grant model still decides **where** an agent may be; the member column decides **what** it may do there, as for a person.
- capability **`voice.join`**;
- channel grant **`voice_listen`**: receive the room as a person does (`canSubscribe` on): microphones, cameras, screen-share video and screen-share audio;
- channel grant **`voice_talk`**: publish as a member may: the microphone, and a camera and a screen share (with its audio) through the same claim routes a person uses, when the member cells allow them;
- membership of the channel, as for every agent act.

**The member column applies to agents for media.** For `use_voice`, `share_screen` and `use_camera`, an agent is judged as a member is: the member column's cell and the agent's own voice brake (`voice_allowed`, which withholds all three, as for a person). This is read by one helper, `agentMediaHeld`, used by the session, share, camera, companion and viewer routes and by the poller's entitlement. `permittedTx` is **not** changed: an agent still holds no catalog permission through it, so none of these three can satisfy an approval gate (§3.9). An operator-sponsored agent doesn't get the operator column; members are the ceiling for agents (§5.3).

**Caps and limits are a person's.** The camera cap (`voice_camera_full`), the share cap (`voice_share_full`), the camera and share rate limits, idle withdrawal, and the poller's unclaimed-track rule (webcam-video §4.5) apply to an agent's tracks unchanged.

No grant allows data messages, room administration, nets or whispers, or recording.

#### Who grants

In B4, writing `voice.join` or either voice grant is **owner only**, as writing `Permissions` is today (`store/manifests.go`) (Q7, accepted). A `manage_members` holder can remove them. B5 relaxes this to the sponsor, within the delegation ceiling of §5.3.

#### Routes

Agents use the routes people use, so parity holds and there's one gate order per route: `POST /v1/channels/{c}/voice/session`, `…/voice/share`, `…/voice/camera`, `…/voice/companion` (share companion and viewer), and their `DELETE`s. For an agent, each route's existing order gains, after "member" (404 otherwise):
- **manifest:** `voice.join` and the voice grant the act needs on this channel (`voice_listen` for receiving, `voice_talk` for publishing); refused with `agents_no_voice` otherwise, so the code stays the same for an ungranted agent;
- then the route's existing checks, with `agentMediaHeld` in place of the person's `use_voice`, `share_screen` or `use_camera` check.

Private-call and DM routes keep refusing agents (ADR-017). No MCP tool is added in B4: agents call the REST routes with their credential, as they do for uploads.

#### Marking (I10)

**The primary marker is conchd's own record.** No first-party client reads LiveKit's name, metadata or attributes: the web, desktop and TUI rosters come from conchd's presence, keyed by `principal_id`, and the web resolves each occupant's name from the channel member list (`web/src/voice/useOccupantNames.ts`), whose `ChannelMemberV1` already carries `kind`. So:
- **every first-party client draws the agent mark from `kind = agent`** on the principal record it already resolves the name from, by `principal_id`. B4 makes each client do so; no voice shape changes;
- **readers of each presence version:** the frozen v1 `VoiceParticipant`, `VoiceParticipantV2` and `VoiceParticipantV3` all carry `principal_id` and nothing about kind, and B4 adds nothing to them. The browser's generated validators are closed, so even an optional `agent` field would make tabs from before B4 drop every frame (`pkg/schema/voice.go`, the v1-frozen note); an old tab therefore shows an agent by its name only, with no mark, until reloaded. A reader that wants the mark reads `kind` from the member list;
- the occupancy answer is treated the same way: no new field; the mark comes from the member record.

**LiveKit metadata is defence in depth,** for third-party LiveKit clients and for anyone looking at LiveKit directly:
- the participant **name is set by conchd with a prefix, "[agent] <name>"**, so a truncated name still shows the mark;
- participant **attributes** `conch.kind = agent` and `conch.principal = <id>`;
- **`canUpdateOwnMetadata` written `false`**, on agent and human tokens alike;
- the same on the agent's share companion and viewer;
- conchd's own `UpdateParticipant` calls send only the permission, and a test pins that they leave the name and attributes as they were;
- the identity is conchd's usual `p<id>` form, and the poller resolves kind from the store on every pass.

Each pass derives the **expected** name and attributes from the store (the principal's kind and current name) and evicts an agent participant whose reported ones differ (`voice_participant_removed`, reason `identity_mismatch`); a rename re-issues on the next session.

#### Act-as and agent voice

The shipped subset rule (§3.6, `store/act_as_subset.go`) covers the manifest's `Permissions` only. Without more, an operator holding `act_as_members` could mint an agent credential and join a private channel's voice as the agent, listening there and displacing the real agent's connection. B4 closes it:
- **An agent voice session is issued only on** a self-made credential, a host-issued one (`conchd`), an owner-issued one, or one whose issuer **now** holds `use_voice` and is a **member of that channel**. Otherwise the session, share, camera, companion and viewer routes refuse it with `agents_no_voice`. The check runs in the route's transaction, and the poller re-runs it for the connection's issuing credential's issuer on every pass.
- **Adding a voice grant** to a manifest (`voice.join`, `voice_listen` or `voice_talk` on any channel) revokes the agent's credentials and hooks that someone else issued, unless the issuer could hold the new grant, exactly as widening `Permissions` already does in `store/manifests.go`.
- **Audit names the issuer:** `voice_session_issued` and `voice_joined` for an agent record the credential's issuer when it isn't the agent itself.

#### Token revocation and replay

LiveKit tokens can't be revoked, and LiveKit's own refreshed tokens keep a connection's place for about ten minutes (table above), so evicting an agent alone doesn't stop it rejoining. B4 uses the control that does work, **room rotation** (#161), and the per-pass entitlement check:
- **An agent holder becomes invalid when it may no longer be in voice.** The holder invariant (`rotateInvalid`, `voiceEnforceHolders` in `voice_presence.go`) gains an agent rule: an agent holder is invalid when its manifest no longer has `voice.join` and a voice grant on the channel, when its voice brake is on, when the member cell of `use_voice` is off, or when it is disabled or out of the channel. Manifest narrowing and the brake then **rotate the room**, as removing a member does today. This differs from a person, whose loss of voice rotates nothing (`voicePrincipalLostAccess`: "losing voice rotates no room"), and costs everyone in the room a reconnect; it is the price of a revocation that holds, and it applies only when an agent loses voice.
- **Entitlement every pass.** `voiceEntitlement` today refuses every non-human (`voiceReasonNotHuman`). B4 changes it for agents to re-read on every pass: enabled; channel member; `voice.join` and a voice grant on this channel in the current manifest; `agentMediaHeld` for `use_voice`; and the issuer rule above. A failure evicts and triggers the holder check.
- **No separate replay table.** The first draft's `agent_voice_ends` and its time comparison are dropped: within the ten-minute window rotation is what stops a rejoin, and after rotation an old token names a room that no longer exists (except when somebody joins at the very moment of the deletion: [voice-late-join.md](../voice-late-join.md)). Nothing in B4 compares join times for authority.
- **One clock.** Where B4 uses a join time at all (audit, B3's transfer order), it uses LiveKit's reported `JoinedAt` only, never conchd's clock mixed with it, and a zero `JoinedAt` is treated as unknown: it orders last and is never taken as "before" anything.
- **One connection per identity.** LiveKit replaces an existing connection with the same identity (KA3).
- **Issue is rate-limited and audited.** Session issues for an agent are limited per agent (B4 adds the limit if the general per-principal limiter doesn't already cover the route) and audited (`voice_session_issued`, with the acting agent and any issuer).
- Tokens are returned only in the route's answer, never logged, never put in an audit row, and never cached by conchd.

**To measure on 1.13.7 before B4 is built** (rows in `e2e/voice`). If one fails, B4 stops and comes back to Nick. (KA1 and KA2 now back only the defence-in-depth marks; the primary mark doesn't depend on them.)
- **KA1:** a token's `name` and `attributes` appear in what the room API and other participants see.
- **KA2:** with `canUpdateOwnMetadata` false, a participant's own change of its name, metadata or attributes is refused.
- **KA3:** a second connection with the same identity replaces the first.
- **KA4:** the lifetime of LiveKit's own refreshed participant tokens, and that after rotation none of them admits to the new room.

**Measured on 1.13.7, 2026-12-24 (#3239): all four pass.** The results are in [05-livekit-measurements.md](05-livekit-measurements.md). LiveKit's refreshed tokens live 600 s from each issue, and after rotation every one is refused (404, the room is gone).

#### Audit: actual media joins and leaves

Token issue isn't presence, so the rows that say an agent was in a room come from what LiveKit reports:
- `voice_session_issued` at issue, with the acting agent and any issuer;
- `voice_joined` when a pass first sees the agent in the room, and `voice_left` when a pass first doesn't or conchd removes it (both already written for people);
- `voice_participant_removed` with the reason when conchd evicts it;
- the existing share and camera rows, with the agent as actor.

**The bound.** These rows are as good as the poller's view: a connection shorter than one pass gap (up to 1.5 s) may never be seen, nothing is seen while LiveKit is unreachable (`voice_enforcement_unavailable` already records that), and a restart loses the poller's memory. B4 says so in the audit view's help, and adds **restart reconciliation**: at start, for each agent with a `voice_joined` that has no later `voice_left`, the first pass either finds the same connection (same identity and LiveKit `JoinedAt`) and writes nothing, or doesn't and writes `voice_left` with reason `unobserved_restart`. A restart never writes a second `voice_joined` for a connection already recorded.

From B5, every row also names the sponsor. No row carries a token, the API secret or the room name.

#### Recording and retention are separate

- **Platform recording** (§5.0) is not granted by any voice grant, is not in any phase of this design, and would need its own permission and an ADR-004 amendment ("Audio is not recorded").
- **Agent retention** is not something the server can stop: an agent that receives a room can keep what it receives, audio, camera video, screen-share video and screen-share audio alike. B4 says so where the grant is made (the owner's grant dialog and the CLI's confirmation: "This agent will hear and see everything in this channel's voice, including cameras and screen shares, and may keep it") and where it applies (the agent mark's tooltip: "This agent can hear and see this room, including screen shares"). Whether the manifest should also carry an owner-written retention statement is question Q16 (§12.2).

#### Stopping an agent's voice

As for people, each ending the LiveKit participation, companions included:
- **the voice brake** (`voice_allowed`) applies to agents, at once, with no manifest edit; this extends ADR-014 decision 4 **[Nick: ADR-014 A4]**;
- **the member cells:** turning off `use_voice`, `share_screen` or `use_camera` for members takes it from agents too, through the existing live effects;
- **manifest narrowing** removes the agent from rooms it may no longer join, or withdraws what it may no longer do;
- **disable** revokes credentials and removes media;
- **leaving the channel** removes it;
- a channel manager's existing remove-participant route.

Revocation is immediate on the revoking route, and an agent that loses voice also makes the room rotate (§5.2, "Token revocation and replay"), which ends LiveKit's ten-minute token window; a person's loss of voice doesn't rotate (G12).

#### Out of scope for B4

- DMs and private calls: agents stay out, under ADR-017.
- Creating or owning temporary rooms. Joining them is in scope from B3 + B4, by the lobby's grants (§6.4, "Agents in temporary rooms"; Q19).
- Platform recording and transcription storage.
- Nets and whispers.

**ADR.** ADR-004 put off "agents as voice participants". B4 needs a short ADR-004 amendment recording D3 as Nick put it on 2026-12-08: agents take part in voice and video as people do **[Nick: other ADR (ADR-004)]**, in addition to ADR-014 A4.

### 5.3 Sponsors, the grant ceiling and scope re-approval: phase B5

1. **Sponsor:** every agent has a **human sponsor**, by default whoever created or provisioned it (an owner or operator). The sponsor is shown on the agent's profile and in audit rows. **Only an owner reassigns a sponsor.** If the sponsor is disabled, removed or **demoted**, the agent is **paused** (disabled) and the owner gets a notice to reassign or retire it (Mattermost's rule, 02 row 7).
2. **Grant ceiling, held at runtime and at use:** the ceiling is re-evaluated whenever the sponsor's role, brakes, channel memberships or column cells change, **and again at use**: the agent's act path re-reads, in the act's transaction, that the sponsor still holds what the grant being used needs (the scoped-grant check gains a sponsor term). A grant above the ceiling is **suspended on its own**, not the whole agent: the agent keeps every grant still within the ceiling, the suspended one is listed to the owner and the sponsor, and it returns when the sponsor holds it again or is dropped by a narrowing write. Losing the sponsor altogether (disabled, removed, demoted) still pauses the agent (item 1). For an owner-sponsored agent, the ceiling is anything grantable. Writing `Permissions` stays owner-only.
3. **Scope re-approval:** a manifest change that **adds** a capability, a channel grant or a voice grant raises a gated approval (§3.9). **The gate's permission is `manage_members`** (an owner always qualifies). It goes to the server's **agent-scope approval channel**, which an owner or a `change_server_settings` holder names in the server settings, with the same check #2307 makes: naming it is refused while any `can_decide` member there lacks `manage_members`; with none named, widening writes are refused (409 `agent_scope_requests_off`). The requester is the human who wrote the change, and neither they nor the sponsor may decide it unless they're an owner. A narrowing change applies at once. **[Nick: approval-path]**
4. **Declared route policy** (§3.5) and **dual-identity audit** (§5.0).
5. **Delegation is narrow** (condition of 2026-12-07). A sponsor can never give their agent more than the sponsor holds, and may delegate only this:
   - **Only channel-scoped grants and the capabilities that go with them.** A sponsor never writes `Permissions`, the `Admin` block, or any agent-grantable catalog permission; those stay owner-only (ADR-014's 2026-11-05 amendment).
   - **Only channels the sponsor is a member of now, by an ordinary path.** An operator's self-add to a private channel by `manage_channels` standing makes them a member, so "member" alone isn't enough: membership rows gain a provenance (`via: invite | self_join | added | operator_standing`, recorded at the add, additive), and a membership `via operator_standing` doesn't count toward the ceiling. The test is that a sponsor who **did** self-add by operator standing is refused, not only one who could.
   - **Voice and media no wider than the sponsor's own:** `voice.join`, `voice_talk` and `voice_listen` only on channels where the sponsor is a member (as above) and holds `use_voice`. The agent's camera follows the member cell and also needs the sponsor to hold **`use_camera`** now; its screen share likewise needs the sponsor to hold **`share_screen`** now. A sponsor who loses one has that use suspended for the agent (item 2).
   - **No re-delegation.** An agent can't sponsor, create or grant to another agent, and an act-as credential for the agent can't write its manifest.
   - **No standing.** Being a sponsor gives no right over the agent's channels, no `can_decide`, and no vote on the agent's own scope requests (§3.9 (c)).
   - **Every widening is a scope re-approval** (item 3), even inside the ceiling. The ceiling bounds what can be asked; the approval decides it.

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

The feature itself (UX, LiveKit room handling, cleanup timing) is #2551's. This section fixes only who may do what, and the limits that guard it. **#2551's feature work is separate from B3 and is not a release gate** (2026-12-07): a release may ship B3's permissions with the feature switched off, and #2551 builds on them when it is ready.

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
2. **A lobby:** a voice channel marked `temporary_room_lobby: true` in its channel settings, by a `manage_channels` holder. That is the same route and the same class as `posting`. It carries the room template: name pattern, default capacity and default access. In B3, **a lobby must be a public channel** (Q6, accepted 2026-12-07): a temporary room then admits no one outside server membership, and "member-visible" means exactly "public".

**Lobby lifecycle** (2026-12-08 security review). A change that would leave live rooms without a valid lobby is handled in the same write transaction as the change:
- making the lobby **private**, **archiving** it, or **unmarking** it as a lobby is **refused with 409 `temporary_rooms_live`** while any room spawned from it is live; the caller ends the rooms first (they can, by §6.3's "End early");
- once no room is live, making the lobby private or archiving it **clears the mark and its template** in the same transaction and the same audit row, on every path that can do it; making it public again or restoring it brings neither back (#3233): the AI admin restores a channel without an approval, and may not mark a lobby;
- **switching the feature off** (`enabled: false`) **closes every live room** in the same transaction, through the deletion path of §6.3, with `temporary_room_closed` (reason `feature_off`); the switch is the server-wide stop and must not be refusable because a room exists.

**Disclosure on restricted servers.** An invite-only temporary room is, in effect, a private channel with chat that its creator controls while it lasts. On a server whose members can't create private channels (restricted, or the cell off), turning on the member cell of `create_temporary_rooms` therefore lets members make something close to one. The temporary-room settings screen and the cell's description say so, in these words: "Members who can start rooms can make them invite-only, with a chat only the people they add can read, while the room lasts." (§7 shows it beside the cell.)

### 6.3 Lifecycle and who may trigger each step

| Step | Who | Server-side check (in the write transaction) | Audit |
| --- | --- | --- | --- |
| Create (joining the lobby's voice) | a member of the lobby | the feature is enabled; the caller holds `create_temporary_rooms` (so also `use_voice` and an unbraked voice switch); the caller isn't banned from the lobby; the quotas (§6.6) | `temporary_room_created` (room, lobby, owner) |
| Join a member-visible room | any community member who may join the lobby | as a public channel's self-join, plus `use_voice`, capacity and the lobby's bans | membership as today |
| Join an invite-only room | only people the room owner (or `manage_channels`) added | as a private channel | `member_added` |
| Transfer ownership | the server (§6.5), or a `manage_channels` holder | the eligibility rule and the owner quota of §6.5, in one transaction | `temporary_room_owner_changed` (from, to or none, reason) |
| Owner downgraded | the server, when the owner loses eligibility while in the room | §6.5, "Downgrades" | `temporary_room_owner_changed` (reason `owner_ineligible`) |
| Delete when empty | the server, after the grace period (default 60 s, configurable within a host ceiling) | no participant in the room; idempotent; reconciled at start for rooms left from before a restart | `temporary_room_closed` (actor `system`) |
| End early | the room owner, lobby managers, `manage_channels` | standing in that room or lobby | `temporary_room_closed` (actor) |

Closing a room removes every membership, voice token and LiveKit participant, through the same paths as removing a channel member. **What happens to the room's messages is decided here**, because hard-deleting them 60 s after the room empties would destroy moderation evidence (2026-12-08 security review):
- at close, the room's channel is **archived, not deleted**; its messages are kept, readable only by holders of `manage_channels` or `read_audit_log` (never by former participants or the former owner), for **7 days**, then purged;
- a message under an open report is kept until the report is resolved, then purged with the rest;
- **the audit rows stay** in every case.

Q20 asks Nick to confirm the 7 days. #2551 may shorten what participants see, not what moderators keep.

### 6.4 Access

The room owner chooses **member-visible** (stored as a public channel) or **invite-only** (stored as a private channel). The server can bound this choice; a later setting may force invite-only. Either way:
- An invite-only room is a private channel. Its existence, members and contents answer 404 to non-members, as ADR-013 decision 1 requires.
- No guest joins a temporary room, and no one joins without being a community member.

**Agents in temporary rooms** (Q19, recommended yes under Nick's 2026-12-08 "agents like people"). An agent joins a room as a member does, by **the lobby's grants**, because a room has no lasting channel id to grant on:
- **member-visible room:** the agent may join if it is a member of the lobby, holds `voice.join` and `voice_listen` and/or `voice_talk` **on the lobby's channel id**, `agentMediaHeld` gives it `use_voice`, it is banned from neither the lobby nor the room, and the room has capacity. What it may do inside is §5.2's, with the lobby's grants standing for the room's;
- **invite-only room:** only a `manage_channels` holder may add an agent, as for a private channel (ADR-010 D6); a room owner can't (§6.5);
- the act-as issuer rule (§5.2) applies with the **lobby** as "that channel": the issuer must hold `use_voice` and be a lobby member;
- the agent is marked (§5.2) and its joins and leaves audited, as in any room;
- an agent never creates a room (`create_temporary_rooms` isn't agent-grantable), is **never eligible for ownership** (transfer goes to the earliest-joined eligible *human*, §6.5, as Nick wrote Q7b), and **doesn't keep a room alive**: a room whose only participants are agents counts as empty for the grace period of §6.3, so a test agent can't hold a room open.
- **Bans on the lobby apply** to its rooms.
- A room is never a default channel, and never a link-request or AI-admin approval channel. Writing either is refused (409 `temporary_room_not_allowed`).

**Visibility transitions.** Switching access is one write, in one transaction, under the room's lock:
- **Member-visible → invite-only:** everyone who is a member of the room at that moment stays a member, explicitly (as if the owner had added them). No one else can join from then on. Anyone the switch's transaction doesn't see as a member, including someone whose join is in flight, is refused and must be added.
- **Invite-only → member-visible:** the room becomes joinable by anyone who may join the lobby. Explicit members stay. **Lobby bans and room bans are re-checked for every current member in the same transaction**; a banned member is removed, and so is their media.
- Either way, the change is audited (`temporary_room_access_changed`, from, to, actor), presence and the channel list update through the existing events, and a non-member who could see a member-visible room gets 404 for it once it is invite-only.

**Ban checks.** A ban is checked at every point where someone gains or keeps standing in a room:
- creating from a lobby: refused if banned from the lobby;
- joining a room: refused if banned from the lobby or from that room;
- being added to an invite-only room: refused if banned from either;
- receiving ownership on transfer: a banned participant is not eligible (§6.5);
- a ban written on the lobby while the person is in a room spawned from it removes them from that room (membership, voice token and LiveKit participant) through the existing ban path, and if they own the room, ownership transfers at once with reason `owner_banned`;
- a room ban written by the room owner applies to that room only.

### 6.5 The room owner and owner transfer

The room owner holds the **channel-manager standing in that room only** (`manages = 1`), and **never `can_decide`**.

| A room owner can | A room owner can't |
| --- | --- |
| rename the room | make it a default channel, archive it, or create nets in it |
| set its capacity, up to the server's maximum | set `can_decide` or `manages` on anyone |
| switch member-visible and invite-only | add an agent, an operator or an owner (existing manager-add rules) |
| add any member they may know (invite-only rooms) | act in the lobby or any other room |
| remove a participant, stop their voice, or ban them from the room, **except** a holder of `manage_channels` or an owner, whom a room owner can neither remove nor ban | change the server's quotas or the lobby template |

**Strictly room-scoped** (condition of 2026-12-07). Room ownership is a standing on one temporary room and nothing else:
- **No permanent-channel management.** It gives no right in the lobby, in any other temporary room, or in any permanent channel, and can't turn the room into a permanent channel (B3 has no "keep this room" action; a later one would need `create_public_channels` or `create_private_channels` and its own design).
- **No general admin power.** It satisfies no catalog permission. `permittedTx` never reads it, and the standing functions answer it only for actions on that room.
- **No privileged approvals.** It never carries `can_decide`, never counts in `countHoldersTx`, and never satisfies a gate (§3.9). A room is never an approval channel.
- **No escalation.** A room owner can't grant anyone `manages`, `can_decide` or ownership, can't add an agent, operator or owner, and can add only members they may know.

**Transfer** (Q7b, as accepted 2026-12-07 with conditions).
- **When.** The owner has been out of the room longer than the reconnect grace period (§6.6) and others remain, or the owner becomes ineligible while in it ("Downgrades", below).
- **To whom.** The **earliest-joined participant who is currently eligible**. "Joined" is the time LiveKit reports for their current connection, so someone who left and came back counts from their return. Eligible means, read inside the transfer transaction:
  - connected to the room now, **as the latest pass saw it**. This is the one input that can't be read inside the transaction: connection state lives in the poller, not the store. The transaction reads the pass's snapshot (at most one pass gap old) and orders by LiveKit's `JoinedAt` only, a zero `JoinedAt` ordering last (§5.2, "one clock"); everything else below is store state re-read in the transaction;
  - an enabled human, not a guest, not hidden;
  - a member of the lobby, and banned from neither the lobby nor the room;
  - holding `create_temporary_rooms` and `use_voice` now (cell and voice brake);
  - **under the owner quota**: owning one more room would not exceed "rooms one person owns at once" (§6.6).
- **Atomically, for store state.** Eligibility (other than connection) and the quota are checked, the new owner's `manages` is written and the former owner's is removed, **in one write transaction** with the quota counter. A candidate who fails any check is skipped, and the next earliest is tried in the same transaction. Two rooms transferring at once can't both push one person over the quota.
- **If no one is eligible,** the room becomes **ownerless**. It is managed only by those already authorized to manage it: holders of `manage_channels` and the lobby's managers (§6.7). It is still deleted when empty. The server tries the transfer again when the eligible set may have changed (someone joins, or a cell or brake changes) and fills ownership then, by the same rule.
- **The former owner's standing is revoked** in the transfer transaction: `manages` removed, and any room-owner action they have in flight fails its in-transaction standing re-read.
- **Ownership is never restored automatically.** A former owner who returns is an ordinary participant. A `manage_channels` holder (or a lobby manager) may reassign ownership to any currently eligible participant, by the same checks; no one else can.

**Downgrades.** When the owner loses eligibility while still in the room, ownership transfers at once, without waiting for the grace period, by the rule above. The triggers are each a write the store already makes, and each runs the transfer in its own transaction: the member cell of `create_temporary_rooms` or `use_voice` turned off, the voice brake applied, demotion of an operator owner whose member cell is off, disable, hide, a lobby or room ban, removal from the lobby. Losing ownership doesn't remove the person from the room unless the trigger itself does (disable, ban, removal, voice off).

### 6.6 Quotas

These guard against the #2256 pattern (growth by rate, unseen by the owner):

| Quota | Default | Who sets it |
| --- | --- | --- |
| rooms one person owns at once | 1 | settings (`change_server_settings`); host flag is the ceiling |
| room creations per person per hour | 6 | same |
| temporary rooms in this community at once | 20 | same |
| largest capacity a room owner may set | 25 | same |
| reconnect grace before a room is deleted | 60 s | same; host ceiling 10 min |

Each quota is re-checked in the creating transaction. Quotas are **separate** from the channel-creation caps (the 10 per day, and B6's lifetime cap): a temporary room doesn't count as a created channel, and a created channel doesn't count as a room. B6 moves these numbers into the limits block.

### 6.7 Oversight

- Holders of `manage_channels` have operator standing in every room, as in every channel. Joining an invite-only room by operator standing follows §3.7: in B6, managers are told and the audit view shows it.
- A **lobby's managers** may end any room spawned from their lobby and stop voice in it. They don't become members by doing so, and that grants no read of an invite-only room's content.
- Every creation, transfer, access change and deletion is audited.

### 6.8 What a temporary room never does

A temporary room is stored as a channel row, so every route that takes a channel id could reach it. §6.9 says where each "never" below is enforced.

- It never grants channel creation (#2551).
- It never admits an agent except by the lobby's grants (§6.4, "Agents in temporary rooms"); an agent never owns a room or keeps one alive.
- It never admits a guest, and it is never a DM or a private call (ADR-017).
- It never becomes a link-request or AI-admin approval channel.
- It never counts as an approval channel for G06.
- Its owner's standing never reaches another channel, never satisfies a catalog permission, and never decides an approval (§6.5).

### 6.9 Where the room rules are enforced (2026-12-08 security review)

Each "never" of §6.8 is enforced at a named point, not by the room UX:
- **A per-route temporary-room policy in the route table.** Every route that takes a channel id declares `temporary_room: allowed | room_path | refused(reason)`, pinned by `TestRouteTable` as B5 pins the agent policy: a new channel route without a decision fails the build. `room_path` means the route is allowed only through the room's own checks (§6.3–§6.5).
- **Explicit refusals, each with a test** (409 `temporary_room_not_allowed`):
  - a member link (or a link request) naming a live room as a landing channel, at creation and again at redemption;
  - the AI-admin door's `add_channel_member` on a room;
  - a room owner adding an agent to a room (`checkManagerAddTargetTx`); a `manage_channels` holder may add one to an invite-only room, as to a private channel;
  - a manifest write whose channel grant names a room's channel id (an agent's room rights come from the lobby's grants, never from a grant on the room);
  - a hook bound to a room;
  - ordinary self-join (`POST /v1/channels/{c}/join`) on a room: joining is the room path only, which applies the lobby's bans, capacity and `use_voice`;
  - setting a room as a default channel, a link-request channel or an approval channel (§6.4).
- **Agents** (Q19, recommended yes): enforced at three named points: the manifest write above (no grant on a room's id), the agent add above (`manage_channels` only, never the room owner), and the voice routes' agent branch, which for a temporary room reads the agent's grants, membership and act-as issuer rule against the **lobby**, and counts agents out of "occupied" for the empty-room grace. Transfer eligibility (§6.5) requires a human and is unchanged.

## 7. Admin UX: phase B7 (and the B1 pieces)

The goal is routine administration in one place, consequences shown before commits, and "why" always answerable.

1. **B1:** the setup card (§4.1); the "Who can invite" line and the warning in `web/src/admin/JoiningPanel.tsx` (§4.3); the sign-in page's static sentence in `web/src/SignIn.tsx`, with nothing derived from a cell.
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
| Join voice, talk, listen | agent | N (`agents_no_voice`) | C(`voice.join` plus `voice_listen` and/or `voice_talk` on the channel, plus membership; member cell of `use_voice` and the voice brake; marked as an agent in metadata it can't change; actual joins and leaves audited) | B4 |
| Receive cameras and screen shares (video and audio) | agent | N | C(as listening; receives what a person in the room receives) | B4 |
| Publish a camera or a screen share | agent | N | C(`voice_talk` on the channel; member cell of `use_camera` or `share_screen`; the voice brake; the same caps and claim routes as a person) | B4 |
| Manage the lobby, a permanent channel or another room; decide an approval | temporary room owner | n/a | **N** (room-scoped standing only, §6.5) | B3 |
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
| B4 | No table change. The manifest vocabulary grows. (The earlier `agent_voice_ends` table is dropped: room rotation, not a join-time check, ends LiveKit's ten-minute window; §5.2.) | **Remove voice grants before downgrading.** An older binary refuses a manifest with an unknown capability, so the agent is denied everything (fail closed, but disruptive). The release note says so. |
| B5 | Sponsors are backfilled: the manifest's last human writer, or else the owner. Admin agents start owner-sponsored. An agent over its sponsor's ceiling is listed to the owner **before** it is paused, and the owner can reassign it to themselves in one step. No existing agent gains a new grant. | The sponsor table is ignored. Paused agents stay disabled until an owner enables them, which is the safe direction. |
| B6 | Each existing server is labelled with the profile its cells equal, or "custom", and nothing changes. The limits are stored only when the owner lowers one. | The profile and limits are ignored, and the cells and host flags govern, as today. |

Cell changes already revoke live capabilities (sockets, voice, links; inventory §8.1), so the phases need nothing new for sessions or media, except B3's room deletion and B4's agent removal, which use the same paths.

## 10. ADR changes and sign-offs

| ADR | Change | Phase | Status |
| --- | --- | --- | --- |
| **ADR-014** | **A1** setup choice and freeze; **A2** member link requests and the gate invariant; **A3** `create_temporary_rooms`, the strictly room-scoped room-owner standing and its ownership lifecycle (transfer, downgrade, no automatic restore); **A4** agent voice and video like a member (2026-12-08), with immutable marking, audit of actual media joins and leaves, replay checks, and the voice brake on agents. Draft: [ADR-014-amendment-permissions-v2.md](../../adr/drafts/ADR-014-amendment-permissions-v2.md). The amendment stays one PR (Q13), but each phase is implemented and approved on its own. | B1–B4 | **[Nick: ADR-014]**, in its own PR (PR #2610) |
| ADR-014 (later) | Member profiles as a stored choice, which reverses the "preset as a stored server mode" rejection; the limits block. | B6 | drafted when B6 comes up |
| ADR-004 | Agents as voice and video participants like people (D3; 2026-12-08). Recording stays out. | B4 | **[Nick: other ADR]** |
| ADR-010 | Agent sponsors and the grant ceiling; scope re-approval; the declared per-route agent policy; dual-identity audit. | B5 | **[Nick: other ADR]** |
| ADR-013 | One-line notes: operator private-channel joins are announced (B6), and temporary rooms are channels with a lifetime (B3). | B3, B6 | **[Nick: other ADR]** |
| ADR-017 | Untouched: no agent, temporary room or act-as in DMs or calls. | n/a | n/a |

**What doesn't need an ADR change:**
- B1's warning: new values in closed, client-tolerant vocabularies, as ADR-014 decision 7 and ADR-013 already allow.
- B1's freeze: it writes the same values ADR-014 decision 8 reads.

B1 is shippable on Nick's D1 plus a merged A1, and A1 is small (Q13). Merging the amendment records the direction of A1–A4; it doesn't approve B2, B3 or B4, each of which still comes to Nick on its own (2026-12-07).

**Schema:** every wire change in every phase is additive (§11). There is **no [Nick: schema bump]**.

**Approval-path:**
- B2 (the gate registry and link requests);
- B3 (it changes the store's standing functions: room-owner standing; ADR-014 says those changes are approval-path);
- B5 (scope re-approval and the sponsor pause in `permittedTx`).

Each is marked **[Nick: approval-path]** in §11.

## 11. Delivery plan

Each phase is approved, built and shipped on its own. Phase A (the security fixes) is **done** (§0).

**Superseded order (2026-12-18).** B1, B2a and B2b have shipped. B3–B7 are approved. B3 and B4 wait for the voice freeze (#2641). The current order, B5's voice delegation moving to B4, and B7's split into B7a and B7b are in [04-multi-community.md](04-multi-community.md) §5. The order below is the 2026-12-07 one, kept for the record.

The 2026-12-07 update set this order:

```
Immediate
  B1 setup choice + freeze + warning                         ← up for approval now ("B1 — for approval" below)
  then B3 temporary-room permissions                          (approval-path; after B1)
   and B4 agent voice and video like a person                 (after B1; independent of B3)
  B2a gate registry, no behaviour change                     (approval-path; independent: may proceed in parallel with B1)
  B2b member link requests                                    (approval-path; after B2a; independent of B3 and B4)
Later
  B2 + B4 ─> B5 agents first-class: sponsors, narrow ceiling, re-approval, declared surface, member-like grants (approval-path)
  B1 ─> B6 member profiles, limits block, operator-join notice
  B2 + B3 + B5 + B6 ─> B7 admin UX: permissions page, dry-run, who-can-and-why, requests inbox, audit view
Separate, not a release gate
  #2551 temporary-room feature work (UX, LiveKit room handling), built on B3
```

- **B1 first:** it is the phase Nick approves first, and B6 builds on it.
- **B3 and B4 next,** in either order or in parallel. B3 depends softly on B1 (the "Who can invite" line and the setup card are where the new cell is first shown).
- **B2 "independently where safe."** B2a, the gate registry and its two tests, changes no behaviour and adds no authority, so it may proceed at any time. If B3 lands before B2a, B3's "a room owner can't decide" row is written against `checkDeciderAuthorityTx` directly and moves into `TestGatedApprovalSelfDecisionRefused` when B2a lands. B2b (link requests) adds a new gated kind, so it waits for B2a.
- **#2551** may ship its feature with the switch off, or not at all, in any release; no release waits for it.

<!-- ==================== B1 — FOR APPROVAL: BEGIN ==================== -->

### B1 — for approval

> **This section is what Nick is asked to approve now, and only this section.** Approving it approves B1's scope, acceptance criteria and tests below, and nothing in B2–B7. It needs ADR-014 A1 merged (PR #2610) first or in the same review. The independent security review of 2026-12-08 found that B1 adds no authority and has no vulnerability; its four B1 must-fix findings and its B1 advisories are written into this block (§13).

**Goal.** An owner chooses, once and with what it turns off spelled out, what members can do on a new server; every existing server keeps exactly what it has, now as stored rows; and the authenticated admin screens and the CLI say who can invite.

**In scope**
1. **The setup choice** (§4.1):
   - the `--members open|restricted` flag on `conchd bootstrap-operator` and `conchd operator bootstrap`; asking on a terminal with no flag; leaving the choice `pending`, with a one-line notice, with no terminal and no flag; refusing the flag, writing nothing, on a database whose choice isn't `pending`;
   - `PUT /v1/permissions/setup`: owner and `pending` re-read inside one `BEGIN IMMEDIATE` write transaction; every configurable cell written explicitly; `permissions_conflict` clamped for open; added to `recentAuthRoutes`; a missing caller refused under `--auth off`; the post-write effects of `PUT /v1/permissions`;
   - `conch admin permissions setup open|restricted`;
   - the web first-owner card;
   - the disclosure that restricted hides the member directory, in every one of these (§4.1, "Disclosing the hidden directory").
2. **The freeze migration** (§4.2): on a database with history (migration 44's test), `setup_choice = existing` and an explicit `role_permissions` row for every configurable cell, from a **literal snapshot** of the twelve B1 permissions and their defaults; `pending` and no rows on a database without history; one `permissions_frozen` audit row; no revision bump and no event.
3. **The invite-only warning** (§4.3): `PermissionsWarning` `member_links_while_invite_only`, `JoinWarning` `members_can_invite` in the authenticated join settings answer, and the "Who can invite" line in `web/src/admin/JoiningPanel.tsx` and the CLI's join-settings output. The sign-in page gets a static sentence in place of "This server is invite-only." and nothing derived from a cell; `GET /v1/join` is unchanged.

**Out of scope** (each needs its own approval): member profiles and the limits block (B6); link requests and the gate registry (B2); `create_temporary_rooms` (B3); agent voice (B4); any change to a default; any change to alpha's cells (D6); any change to open-invite behaviour, including the zero-expiry gap (Q14); any change to `GET /v1/join` or `JoinInfoV1`.

**Wire (additive; no [Nick: schema bump])**
- the `SetupChoice` vocabulary (`pending`, `open`, `restricted`, `existing`) in `vocabularies.go`;
- an optional `setup_choice` on `PermissionsResponseV1`;
- `PermissionsSetupRequestV1` (`choice`, `revision`);
- `member_links_while_invite_only` in `PermissionsWarning`, `members_can_invite` in `JoinWarning`;
- the error code `setup_already_chosen`;
- the audit actions `setup_chosen` and `permissions_frozen`;
- golden fixtures for each in `pkg/schema/testdata/`, the `ts.go` entries and a regenerated `web/src/schema/`;
- the admin door's `get_permissions` output gains the optional field, with its fixture. No MCP tool is added or changed in shape.

**Acceptance criteria**
1. On a database upgraded from the previous schema, **no principal's answer to any permission changes**: for every role × catalog permission × principal kind, `permittedTx` answers the same before and after. Alpha's cells are written exactly as they read before.
2. An upgraded server with history records `existing`, shows no setup card, and has one `permissions_frozen` row listing the cells; its permissions revision is unchanged and no `permissions_changed` event is sent. This holds for a database with history but no principal.
3. **The freeze values are literals.** The migration's snapshot table matches a fixture checked into the repository, and the migration code doesn't read `schema.Permissions()` or `Default()`.
4. A database without history records `pending`, writes no cell rows, and runs today's defaults until the owner answers.
5. `PUT /v1/permissions/setup` succeeds once, for a caller who is an owner when the write transaction re-reads it, and writes an explicit row for every configurable cell using the profile for member values and keeping the operator column as it stood. It records `setup_chosen` with `chosen_by`, `chosen_at`, the cells it turned off and any it clamped. It also records `profile_chosen` and, when a cell or limit changes, `permissions_changed`. A second call, or a call after the choice was made by another, gets 409 `setup_already_chosen`; an operator, a member, an agent and the AI-admin door are refused; a stale revision gets the existing CAS conflict. A **browser session** without recent authentication is refused with `reauth_required`; a script credential is not in that class (as for every route in it). Under `--auth off`, a request with no caller is refused.
6. **No authorization check reads `setup_choice`.** Changing it in the store changes no `permittedTx` answer and no route's outcome.
7. The setup route runs the post-write effects of `PUT /v1/permissions`: on a `pending` server with connected members and open member links, choosing restricted suspends those links, and refreshes the directory view and voice entitlements, as the permissions PUT does.
8. Every place the choice is offered shows that restricted hides the member directory before the choice is made.
9. The warnings appear exactly when open sign-up is off and the member cell of `make_member_links` is on, on every choice; they never refuse a write. The admin panel shows a neutral "Who can invite" line on an open server and a **visible warning on a `pending`, restricted or existing server**.
10. **`GET /v1/join` is byte-identical** with the member cell of `make_member_links` on and off, and before and after B1, for each of open sign-up on and off; the sign-in page shows only the static sentence.
11. The bootstrap commands behave as §4.1 says for each of: `open`, `restricted`, no flag on a terminal, **no flag without a terminal (choice stays `pending`, one-line notice)**, an invalid value (refused, nothing written), and **the flag on a database whose choice isn't `pending`** (refused, nothing written).
12. Everything the web card or CLI does goes through the REST route (rule 4); the TS schema check passes; `make check` is green.

**Required tests**
- **Freeze, table-driven** (`store`): every role × permission × principal kind, before and after migrating a database from the previous schema. Cases: all defaults, custom cells, Personal applied, Group applied, a server from before migration 44 (camera off), a database containing an AI administrator and a guest, and a database with history but no principal.
- **Literal snapshot:** the migration's table equals `pkg/schema/testdata/permissions-freeze-b1.json` (checked in by hand, not generated); a source test that the migration doesn't reference `schema.Permissions` or `Default`.
- **Fresh database:** `pending`; no `role_permissions` rows; defaults answer.
- **Setup route** (`server`, table-driven): owner succeeds once; second call 409; operator, member, agent and door refused; browser session without recent auth refused, script credential accepted; CAS conflict; every configurable cell has a row afterwards; Open on a default server turns off private channel creation for members and writes `setup_chosen`, `profile_chosen` and `permissions_changed`; `--auth off` with no caller refused.
- **Setup races:** two concurrent calls (open and open; open and restricted) — exactly one succeeds and one gets 409; **the owner demoted between the route guard and the write** — refused inside the transaction, nothing written.
- **Conflicts:** open on a database whose operator `use_camera` cell is stored off (history but no principal, migration 44): the member cell is clamped, the answer and `setup_chosen` list it, and no 409 reaches the owner.
- **Post-write effects:** restricted on a `pending` server with a connected member and an open member link: the link is suspended (`invite_suspended`), the member's directory view narrows, and the events fire as for `PUT /v1/permissions`.
- **The choice decides nothing:** a table test over the catalog that flips `setup_choice` through all four values and asserts every `permittedTx` answer is unchanged.
- **Bootstrap flag:** the six cases of criterion 11, including the printed descriptions and notice.
- **Warnings:** open sign-up on/off × member links on/off × choice (`pending`, `open`, `restricted`, `existing`), for both warning vocabularies; `pending` renders as the visible warning.
- **`GET /v1/join` unchanged:** its body is byte-identical across member links on/off and across the migration, for open sign-up on and off.
- **Disclosure:** the CLI's prompt and `--help` text contain the directory sentence; a web unit test that the restricted option's description contains it.
- **Isolation:** the restricted choice runs the existing personal-preset phase of `e2e/isolation`, with no new failures.
- **Web e2e (Playwright job):** the first-owner card for both choices; an existing server never shows it; the "Who can invite" line on open, restricted and `pending`; the sign-in page's static sentence.
- **Schema:** golden fixtures round-trip; `scripts/schema-ts-check.sh` passes.

**Sign-off for B1:** **[Nick: ADR-014 A1]**; a security-reviewer pass on the implementing PR (the freeze migration and the setup route write the permissions document). Not approval-path; no schema bump.

<!-- ==================== B1 — FOR APPROVAL: END ==================== -->

### B2: Gate registry and member link requests

B2 ships in two PRs, approved separately: **B2a**, the registry, which may proceed independently of B1, B3 and B4; and **B2b**, link requests, after B2a.

- **Scope:** B2a is the gate registry, the fail-closed coverage rules and the structural and behavioural tests of §3.9, migrating `admin_actions` onto the registry with no behaviour change. B2b is link requests (§3.2):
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
  - `TestEveryApprovalLinkIsAGate` (including the `approval_id` column scan) and `TestGatedApprovalSelfDecisionRefused` (§3.9). These land in B2a, with the registry.
  - The unregistered-table refusal and its `approval_gate_unregistered` audit row, and the startup self-check refusing to start on an unregistered table (B2a).
  - The `admin_actions` entry resolving to `operatorPermission()` for each action, with an account-recovery row (B2a).
  - A braked requester (`may_invite = 0`): the request is accepted and the approval card, ntfy text and CLI listing name the brake (B2b).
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
  - ownership transfer, downgrade handling and the ownerless state (§6.5);
  - visibility transitions and ban checks (§6.4);
  - the refusals in §6.8;
  - the isolation rows.

  The room UX and the LiveKit mechanics are #2551's, built on top. #2551 is not a release gate for B3.
- **Schema (additive):**
  - a `Permission` value `create_temporary_rooms` with `Requires: use_voice`, not agent-grantable, and fixtures for both presets;
  - `TemporaryRoomSettingsV1` and its request;
  - optional `temporary_room_lobby` and a template on channel settings;
  - optional `temporary`, `lobby_id`, `room_owner_id` and `capacity` on the channel shapes (as `posting` was added);
  - the error codes `temporary_rooms_off`, `temporary_room_quota`, `room_full`, `temporary_room_not_allowed` and `temporary_rooms_live`;
  - the audit actions of §6.3 and §6.4 (`temporary_room_created`, `temporary_room_owner_changed` with its reasons, `temporary_room_access_changed`, `temporary_room_closed`);
  - a `conch.temporary_room_changed.v1` event if the feature needs one, which is content-free like `permissions_changed`.
  - **Final names (B3b, #3231, decisions of 2026-12-25).** Settings: `TemporaryRoomSettingsV1` and `PutTemporaryRoomSettingsRequestV1` (`enabled`, `grace_seconds` 1 to 600, default 60). The four quotas are `PermissionLimit` values (D-B3-2): `temporary_rooms_owned_per_person` (1), `temporary_room_creations_per_hour` (6), `temporary_rooms_at_once` (20) and `temporary_room_max_capacity` (25); B3d (#3233) appended them to `PermissionLimits`, with a host flag for each as its ceiling; the default stays the number here when the flag is higher. Lobby: `temporary_room_lobby` and `temporary_room_template` (`TemporaryRoomTemplateV1`: `name_pattern`, `default_capacity`, `default_access`) on `ChannelSettingsRequestV1`; the channel answers (`ChannelV0`, `ChannelListingV1`, `ChannelDocV1`) carry `temporary`, `lobby_id`, `room_owner_id`, `capacity` and `temporary_room_lobby`, and `ChannelV0` also the template, so `ChannelSettingsResponseV1` has them through its `channel`. Writes: `CreateTemporaryRoomRequestV1` (D-B3-3, answered by a `CreateChannelResponseV1`), `PutTemporaryRoomRequestV1` and `PutTemporaryRoomOwnerRequestV1`. Vocabularies: `TemporaryRoomAccess`, `TemporaryRoomOwnerChangeReason` and `TemporaryRoomCloseReason`, all client-tolerant. Audit actions: the four above plus `temporary_room_settings_changed`, `temporary_room_purged` and `temporary_room_read` (D-B3-4). No event (D-B3-6).
- **Migration:** §9 B3.
- **Tests** (the 2026-12-07 conditions name lifecycle races, visibility transitions, ban checks and downgrade handling; each has its own group):
  - **Creation gate:** refused without each of: the feature, the permission, `use_voice`, the voice brake, lobby membership, and when banned from the lobby.
  - **Quotas:** each at the boundary; concurrent creations racing the per-person and server quotas (exactly one wins).
  - **Room-scoped standing:** each allowed and refused action in the §6.5 table; a room owner refused every lobby, permanent-channel and other-room action; `permittedTx` answers unchanged for every catalog permission when someone becomes a room owner; never `can_decide`, never counted by `countHoldersTx`; can't add an agent, operator or owner, or anyone outside their may-know view.
  - **Lifecycle races:**
    - transfer racing the owner's rejoin (the owner's return before the transfer commits keeps ownership; after, doesn't restore it);
    - transfer racing the chosen candidate's leave, ban or cell change (the candidate is skipped, never made owner while ineligible);
    - two rooms transferring to the same person at once with the owner quota at its limit (one transfer, the other skips them);
    - empty-room deletion racing a join, and an early end racing a transfer;
    - deletion idempotent under concurrent leaves, and reconciliation after a restart.
  - **Transfer outcomes:** earliest-joined eligible wins, with "joined" as the current connection; none eligible makes the room ownerless, managed only by `manage_channels` and lobby managers; a later eligible join fills ownership; ownership never returns automatically; a `manage_channels` reassignment applies the same checks.
  - **Visibility transitions:** member-visible → invite-only keeps exactly the members the transaction saw and refuses an in-flight join; invite-only → member-visible re-checks bans and removes a banned member and their media; a non-member gets 404 after the switch to invite-only, through the isolation matrix.
  - **Ban checks:** each point in §6.4's list, including a lobby ban written while the banned person owns a room spawned from it (removed, ownership transferred with `owner_banned`).
  - **Downgrades:** each trigger of §6.5 "Downgrades" (cell off, voice brake, demotion, disable, hide, ban, removal from the lobby) transfers ownership at once; and the binary downgrade of §9 B3 (an older `conchd` with no live rooms behaves as before).
  - **Refusals and the route policy (§6.9):** `TestRouteTable` requires a `temporary_room` decision on every channel route; one test per refusal in §6.9 (landing channels at creation and redemption, the door's `add_channel_member`, adding an agent, a manifest grant naming a room, a hook, ordinary self-join, default, link-request and approval channel).
  - **Lobby lifecycle:** making the lobby private, archiving it, or unmarking it refused with `temporary_rooms_live` while a room lives, and allowed once the rooms are closed; the feature switched off closes every live room in the same transaction.
  - **Owner limits:** a room owner can't remove or ban a `manage_channels` holder or an owner.
  - **Agents in rooms** (with B4): an agent with the lobby's voice grants joins a member-visible room; without them, or with a grant on the room's own id, it is refused; a room owner can't add an agent, a `manage_channels` holder can; an agent is never chosen on transfer even when earliest-joined; a room with only agents left closes after the grace period; the act-as issuer rule is checked against the lobby.
  - **Retention:** a closed room's messages are readable by `manage_channels` and `read_audit_log` holders only, for 7 days, then purged; a reported message is kept until its report is resolved.
  - **Existing servers:** the new permission does nothing until both the cell and the feature are on.
  - **Approval-path end to end:** a room owner can't decide an approval in the room, through the full request → notify → resolve → audit chain.
- **Sign-off:**
  - **[Nick: ADR-014 A3]**;
  - **[Nick: approval-path]**, for the standing functions;
  - a security-reviewer pass;
  - **[Nick: other ADR]** for the ADR-013 one-liner.

### B4: Agent voice and video like a person

- **Scope:** everything in §5.2:
  - the grants `voice.join`, `voice_listen` and `voice_talk`, owner-only writing;
  - `agentMediaHeld`, and the agent branch of the session, share, camera, companion and viewer routes;
  - the agent branch of `voiceEntitlement`, the act-as issuer rule, and agent holders in the rotation invariant;
  - the client marks from `kind`, and the LiveKit marks (prefixed name, attributes, `canUpdateOwnMetadata: false`) on the agent and its companions, with the pass's mismatch check;
  - restart reconciliation of the join and leave rows;
  - once B3 exists, the temporary-room branch: grants, membership and the act-as rule read against the lobby (§6.4); whichever of B3 and B4 lands second carries it;
  - the audit rows from observed media;
  - the voice brake and the member media cells on agents;
  - removal on narrowing, disable and leave;
  - the fixture agent's voice grants for #1607.
- **Schema (additive):**
  - a `Capability` value `voice.join`;
  - `ChannelPermission` values `voice_listen` and `voice_talk`;
  - the `voice_participant_removed` reason `identity_mismatch`, the `voice_left` reason `unobserved_restart`, and the holder-invalid reasons for agents (manifest, brake);
  - manifest fixtures with voice grants.

  `voice_joined`, `voice_left` and the share and camera rows already exist; B4 writes them for agents too. The MCP tool definitions that print a manifest are re-synced.
- **Migration:** none (§9 B4).
- **Tests:**
  - **parity, table-driven:** for each media act (join, talk, listen, share, camera, viewer), a member and an agent with the matching grant get the same answer under each combination of member cell and voice brake; an agent never gets the operator column's answer;
  - **the token grant table:** listen-only, talk-only, both, none, mapped to `canSubscribe`, `canPublish` and the sources exactly as a person's; `canPublishData` false and `canUpdateOwnMetadata` false always written;
  - **caps:** the camera and share caps and rate limits count an agent's claims as a person's;
  - **marking:** each first-party client (web, desktop, TUI) marks an occupant whose member record has `kind = agent`; the v1, v2 and v3 presence fixtures are unchanged; the prefixed name and attributes are set by conchd on the agent and its companions, derived from the store; the agent's own change is refused by LiveKit; `UpdateParticipant` leaves them unchanged; a mismatch evicts with `identity_mismatch`;
  - **revocation by rotation:** narrowing, the voice brake, the member `use_voice` cell turned off, disable and leaving the channel each make the agent an invalid holder and rotate the room; afterwards no token the agent held, conchd's or LiveKit's refreshed one, admits it (KA4); a manifest edited behind the route's back is enforced within one pass; a second connection with the same identity replaces the first;
  - **act-as:** a voice session refused on a credential issued by an operator who lacks `use_voice` or isn't a member of the channel; allowed on self-made, host-issued and owner-issued ones and on one whose issuer holds both; adding a voice grant revokes foreign-issued credentials and hooks whose issuer couldn't hold it; the audit rows name the issuer; an issuer who loses membership mid-connection gets the agent evicted on the next pass;
  - **one clock:** transfer and audit read LiveKit's `JoinedAt` only; a zero `JoinedAt` orders last;
  - **restart reconciliation:** a restart with an agent connected writes no second `voice_joined`; a restart with the agent gone writes `voice_left` with `unobserved_restart`;
  - **token keys:** an agent's token JSON has exactly the pinned key set and never `hidden`, `recorder`, `roomAdmin`, `roomCreate`, `roomList` or a true `canUpdateOwnMetadata`;
  - refused without membership, capability or channel grant, or when braked, disabled or archived, each with `agents_no_voice` or the existing code;
  - a non-owner granting voice is refused;
  - no agent media cell satisfies an approval gate (a row in `TestGatedApprovalSelfDecisionRefused` once B2a exists);
  - **audit:** `voice_joined` and `voice_left` from what the pass observes (a token issued and never used writes no join); share and camera rows name the agent;
  - the private-call and DM routes still refuse agents;
  - (with B3) an agent joins a member-visible temporary room by the lobby's grants, marked and audited, and is refused by an issuer who isn't a lobby member;
  - an e2e test with a real LiveKit, where a fixture agent joins, talks and is heard, hears a person, sees a person's camera and share, shares its own screen and camera, and is marked; plus KA1–KA3.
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
  - relaxing B4's owner-only voice grant to the sponsor, within the narrow delegation ceiling (§5.3 item 5).
- **Schema (additive):**
  - the agent profile's sponsor field;
  - the optional membership provenance `via` on `ChannelMemberV1` (shown to managers);
  - the agent-scope approval channel in server settings, and the error code `agent_scope_requests_off`;
  - an optional `sponsor` on audit rows;
  - three agent-grantable permissions;
  - the scope-request shapes.
- **Migration:** §9 B5.
- **Tests:**
  - sponsor loss → pause (via role change, disable and demotion);
  - ceiling re-evaluation on each trigger, and **at use** (the sponsor loses a membership between the trigger and the agent's act: the act is refused);
  - a grant above the ceiling suspended alone, the agent's other grants still working, and restored when the sponsor regains it;
  - scope re-approval refused with no agent-scope channel named; naming a channel with a decider lacking `manage_members` refused;
  - `TestAgentScopeRequestFullChain` (approval-path), with the sponsor-as-decider and writer-as-decider arms refused;
  - `TestRouteTable` requires an agent decision for every route;
  - narrow delegation: a sponsor refused for `Permissions`, an agent-grantable permission, a channel they aren't a member of, and a channel they **did** join by operator standing (provenance `operator_standing`), a voice grant without `use_voice`, and the agent's camera or share when the sponsor lacks `use_camera` or `share_screen`; an agent refused sponsoring or granting to another agent; a sponsor refused deciding their agent's scope request;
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

## 12. Questions for Nick, and his answers

Nick answered Q1–Q13 on 2026-12-07 (§12.1). The recommendation column is kept as it was put to him; the answer column is his. Q1 and Q3 describe the original B1 choices. See §4.1 for how the pending defaults and Open differ after #3159.

| # | Question | Recommendation | Answer (2026-12-07) |
| --- | --- | --- | --- |
| Q1 | A new server whose owner never answers the setup card: run open (today's defaults) or restricted? | **Open.** It matches D1 and D6, and ADR-014's "a later default keeps the old behaviour". The card and the warning stay until the owner answers. | Accepted. |
| Q2 | Is "restricted" exactly the existing Personal preset, which also hides the member directory? | **Yes.** It reuses a preset that is already tested, and a restricted server is usually a private one. If you want the directory on, B1 adds a third preset value instead, which is additive. | Accepted, **on condition** that setup clearly discloses the hidden directory (§4.1). |
| Q3 | `conchd bootstrap-operator` with no flag and no terminal: default to open with a notice, or refuse? | **Open with a notice.** Refusing would break `ops/` scripts, and open is today's behaviour. | Accepted. Refined after the 2026-12-08 security review: the choice stays `pending` (which behaves as open) with a notice, so a script doesn't answer for the owner (§4.1). |
| Q4 | Link requests go to one link-request channel named in the join settings, are off until one is named, and need deciders who hold `manage_members`. | **Yes.** It is the same rule #2307 applied to AI-admin channels. | Accepted, with fail-closed registry coverage (§3.9). |
| Q5 | `create_temporary_rooms`: member cell default off, operator cell on, and not in the Group preset. | **Yes.** It matches #2551's "disabled by default" and ADR-014 decision 2. | Accepted. |
| Q6 | Temporary-room lobbies are public channels only in B3. | **Yes.** It keeps "member-visible" equal to "public" and adds no new visibility meaning. Private lobbies can come later. | Accepted. |
| Q7 | In B4, granting an agent voice is owner-only; B5 relaxes it to the sponsor within the ceiling. | **Yes.** Listening captures people's audio, and there is no sponsor ceiling until B5. | Accepted, with a **narrow** sponsor delegation ceiling (§5.3 item 5). |
| Q7b | On temporary-room transfer, the earliest-joined eligible human takes over; if no one is eligible, the room is ownerless and operators oversee it; ownership doesn't come back automatically. | **Yes.** | Accepted **with conditions:** the earliest-joined *currently* eligible human; quota and eligibility checked atomically; the former owner's standing revoked; never restored automatically (§6.5). |
| Q8 | `voice_listen` receives what a human hears and sees in the room (audio plus share and camera video), or audio only? | **Like a person (D3).** LiveKit's token has no audio-only subscribe switch, so audio-only would need per-track work. If you want audio-only, B4 adds a separate grant later. | **2026-12-08: like a person**, and agents also publish camera and share as a member may (§5.2, §12.1 U11). *Superseded 2026-12-07 answer:* microphone audio only. Webcam, screen-share video and screen-share audio need separate explicit channel-scoped grants later. Enforced by the media server, not by SDK filtering; fail closed on mixed media where LiveKit can't isolate; platform recording kept separate from agent retention (§5.2). |
| Q9 | An agent joining voice is shown by the server-set "(agent)" name, a badge and the audit, with no chat line in the channel. | **Yes.** A chat line on every test join is noise. | Accepted, with identity metadata the agent can't change and audit of actual media joins and leaves. After the 2026-12-08 security review the mark comes primarily from the principal's `kind` in conchd's member records, with a prefixed LiveKit name as defence in depth (§5.2). |
| Q10 | Drop the first draft's "creators no longer get `can_decide`"? | **Drop it.** #2287 and #2307 already keep creators from deciding anything that grants authority. B7 lists creator-approvers instead. | Accepted. |
| Q11 | The first draft's owner notice on every member-made link: a notification, or a filter in the audit view? | **An audit-view filter** (B7). D2 makes member invites normal on open servers, so a per-link notification is noise. | Accepted; open invites keep rate limits, expiry, revocation and audit (§3.2). |
| Q12 | Call the D5 presets "member profiles", not "server modes", because ADR-011 already has a server mode (normal or temporary). | **Yes.** | Accepted. |
| Q13 | Merge the ADR-014 amendment as one PR covering A1–A4 now, or one item per phase? | **One PR now** for A1–A4, so B2, B3 and B4 aren't each blocked on ADR text. The B6 item comes later on its own. | Accepted: A1–A4 stay together, **but each phase is implemented and approved separately**; A3 and A4 amended (§10). |

### 12.1 Decision updates of 2026-12-07 and 2026-12-08

U1–U10 are recorded from Nick's comment on PR #2610, 2026-12-07; U11 from his decision in session on 2026-12-08, which supersedes U3. It is design direction, not implementation approval, and it says not to approve or merge PR #2288 or PR #2610 on its basis.

| # | Decision | Where it lands |
| --- | --- | --- |
| U1 | Accept Q1–Q7, Q7b and Q9–Q13 with conditions; revise Q8. | §12 table |
| U2 | Preserve the six 2026-12-06 decisions D1–D6. | unchanged; "Decisions (2026-12-06)" |
| U3 | **Superseded by U11 (2026-12-08), except its last clause.** `voice_listen` is microphone audio reception only; camera, screen-share video and screen-share audio need separate explicit channel-scoped grants later; media-server enforcement, not SDK filtering; fail closed on mixed media if LiveKit can't isolate; platform recording separate from agent retention. | §5.0, §5.2, I12, §8, B4 |
| U4 | Temporary-room transfer to the earliest-joined currently eligible human, else ownerless under authorized management; quota and eligibility atomic; former owner's standing revoked; never restored automatically. | §6.3, §6.5, B3 |
| U5 | Room ownership strictly room-scoped: no permanent-channel management, general admin power, privileged approvals or escalation; tests for lifecycle races, visibility transitions, ban checks and downgrade handling. | I11, §3.9, §6.4, §6.5, §6.8, B3 |
| U6 | Media-token revocation and replay protection; immutable agent identity metadata; audit of actual media join and leave; fail-closed privileged approval registry coverage; narrow sponsor delegation ceilings. **Stands under U11.** | §5.2, §3.9, §5.0, §5.3, B2, B4, B5 |
| U7 | Setup clearly discloses that restricted (Personal) hides the member directory; open invites keep rate limits, expiry, revocation and audit. | §4.1, §3.2, B1 |
| U8 | Keep the A1–A4 amendment together, implement and approve phases separately; amend A3 (ownership lifecycle) and A4 (media receive vs publish). | §10; ADR draft |
| U9 | Order: B1 first; B3 and B4 next; B2 independently where safe; #2551 separate and not a release gate. Later: B5–B7, agent video and screen share, advanced profiles. | §11 |
| U10 | Revise the design and ADR drafts, get an independent security review, and return B1 for approval first. | this revision; §13; "B1 — for approval" |
| **U11** | **2026-12-08**, Nick in session: "i want agents to be like ppl especially for testing." An agent's voice and media rights are a member's: talk, listen, receive camera and screen share (video and audio), publish camera and screen share, under the same cells, brakes, caps and routes. No microphone-only listening, no later phase for agent video, no agent-specific mixed-media rule. **Supersedes U3** (except "platform recording separate from agent retention", which stands) and the Q8 answer of 12-07; **U6 stands** (marking, media audit, replay, narrow delegation, registry coverage). | I12, §5.0, §5.2, §5.3, §8, §10, B4 |

### 12.2 New open questions (2026-12-07 and 2026-12-08)

Each has a recommendation; none blocks B1 except as noted.

| # | Question | Recommendation |
| --- | --- | --- |
| Q14 | When an owner sets `member_link_default_expiry_seconds` to 0, a member's link that names no expiry has none. Should a member's link always expire? | **Yes, but not in B1** (D6: no behaviour change in B1). A small later change: a member's link with no expiry takes the 7-day default when the setting is 0; only `manage_members` holders keep `never_expires`. Alpha's links already made are untouched. |
| Q16 | Should an agent's manifest carry an owner-written retention statement (for example "keeps nothing" or "keeps transcripts"), shown to participants? | **Not in B4.** B4 discloses that an agent could keep what it hears and sees. A statement is a declaration the server can't enforce; it can be added later, additively. |
| Q17 | May B2a (the gate registry, no behaviour change) start before B1 is approved? | **Yes.** It adds no authority and closes the "unregistered means ordinary" hole sooner. It is still approval-path and merged by Nick. |
| Q18 | Transfer's "earliest-joined": by the participant's current connection, or by their first join of the room? | **Current connection** (§6.5). Someone who drops and returns has less claim than someone who stayed, and LiveKit reports the current connection's time, which the server can check. |
| Q19 | Agents in temporary rooms: under "like a person", should an agent join a temporary room as a member can? | **Yes** (2026-12-08, following "agents like people"). By the lobby's grants: a lobby member holding `voice.join` and a voice grant on the lobby's channel id, with `use_voice`, joins member-visible rooms; a `manage_channels` holder may add one to an invite-only room. Agents never create or own rooms (transfer stays human-only, as Nick wrote Q7b) and don't keep a room alive. Enforced at the three points of §6.9, with the act-as rule and marking of §5.2 (§6.4). |
| Q20 | Closed temporary rooms: keep their messages 7 days for moderators only, then purge (§6.3)? | **Yes.** Hard-deleting 60 s after a room empties would destroy evidence; 7 days matches the member-link default and is short enough for a temporary room. |

## 13. Security review of this design

**First review (2026-12-01, security-reviewer agent): CHANGES, nine findings, all folded in.** Their status now:
- Finding 1, decision-time authority: **shipped** (#2287).
- Finding 2, the subset rule at use, at rotation and on widening: **shipped** (#2286).
- Finding 3, the runtime sponsor ceiling with pause as disable: B5, §5.3.
- Finding 4, the requester as maker of a requested link: B2, §3.2, refined: the requester is the maker and the authority is re-checked against the approver.
- Finding 5, agent grants without moderation: B5, §5.4.
- Finding 6, Private as the server-side default and the joiner brake in every mode: **superseded by D1 and D2.** An unanswered server runs the defaults (§4.1), and there's no joiner brake. The B1 warning and the restricted choice are the compensating controls.
- Finding 7, the gate on lifting brakes: **shipped** (#2307).
- Finding 8, the dry-run rules: B7, §7.
- Finding 9, explicit zero in limits: B6, §3.3.

**Independent security review of the 2026-12-07 and 2026-12-08 revisions: ran 2026-12-08, against `origin/main` at `cc98437d`.** It was given the sections and the code they cite, not this document's conclusions.

**Verdict:** B1 adds no authority and has no vulnerability; findings 1–4 had to be written into the "B1 — for approval" block before Nick sees it, and the advisories added there. B2–B5 need their findings folded in before each is approved. The LiveKit and voice claims of §5.2 were re-verified against `cc98437d` (the first revision had read `b669f5d8`; `voice_presence.go`, `voice_share.go` and `voice_camera.go` changed in #2481 and #2524; `internal/server/livekit/` did not).

| # | Finding | Phase | Where it landed |
| --- | --- | --- | --- |
| 1 | The sign-in page reads `accessExempt` `GET /v1/join`; "Who can invite" can't come from it | B1 | §4.3 ("Not on the sign-in page"), §7 item 1, B1 scope 3, criterion 10, tests |
| 2 | Freeze from a literal snapshot, not `schema.Permissions()`/`Default()`; setup writes every cell; later default changes pin `pending` | B1 | §4.2, §4.1 REST, B1 criteria 3 and 5, tests |
| 3 | Setup "owner only, once" re-read in one IMMEDIATE transaction; races | B1 | §4.1 REST, B1 criterion 5, "Setup races" test |
| 4 | `pending` shows the visible warning; no-terminal bootstrap leaves `pending` | B1 | §4.1, §4.3, Q3 answer, B1 criteria 9 and 11 |
| B1 adv. | post-write effects; `--members` on a non-pending DB; `permissions_conflict` and history-without-principal; recent auth for browser sessions only, `recentAuthRoutes`; `--auth off` | B1 | §4.1 REST, §4.2, B1 criteria 2, 5, 7, 11, tests |
| 5 | Act-as into agent voice | B4 | §3.6, §5.2 "Act-as and agent voice", B4 tests |
| 6 | Revocation window is LiveKit's ~10 min, not 75 s; rotation is the control | B4 | §5.2 table and "Token revocation and replay", §5.2 "Stopping", §9 B4 (table dropped), KA4, B4 tests |
| 7 | No client reads LiveKit marks; mark from `kind`; v1/v2/v3 readers; prefix; marks from the store; no hidden/recorder/admin grants | B4 | §5.2 "Marking", §5.2 table, B4 schema and tests, Q9 answer |
| 8 | Join/leave audit bounded by the poller; restart reconciliation | B4 | §5.2 "Audit", B4 tests |
| 9 | A room is a channel row: per-route temporary-room policy and explicit refusals; agents decided at a named point | B3 | §6.8, §6.9, B3 tests, Q19 |
| 10 | Lobby lifecycle while rooms are live | B3 | §6.2 "Lobby lifecycle", B3 tests |
| 11 | Owner can't remove/ban operators or owners; poller state isn't transactional; restricted-server disclosure; message deletion | B3 | §6.5, §6.2 "Disclosure", §6.3 retention, Q20, B3 tests |
| 12 | `admin_actions` resolves via `operatorPermission()`; startup self-check; I9 needs authentication | B2 | §3.9, B2 tests |
| 13 | Link requests from a braked member | B2 | §3.2 "A braked requester", B2 tests |
| 14 | Membership provenance; "did join"; scope gate permission and channel; ceiling at use; suspend one grant; `share_screen`/`use_camera`; video disclosure | B5 | §5.3 items 2, 3, 5; B5 schema and tests; §5.2 "Recording and retention" |
| Misstatements | migration 60; the 75 s figure; "a client from before B4 still shows it"; the structural test's scope; invite limits | — | §0, §5.2, §9, §3.2 |

**Still needed:** a security-reviewer pass on each implementing PR, as each phase lists, and, before the first release with B2–B5, the matrix check of §11 ("Verification across phases").
