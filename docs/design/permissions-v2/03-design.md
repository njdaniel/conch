# Permissions v2, part 3: target design, admin UX, presets and migration

Status: **Proposed**, awaiting Nick's approval (epic #2265; covers #2272 P3, #2273 P4 and #2274 P5).
Inputs: [01-inventory.md](01-inventory.md) (current code, gaps G01–G17, recommendations R1–R13) and [02-competitors.md](02-competitors.md) (seven products and three scenarios). Code facts below cite the inventory section rather than repeating it.

Nothing here is built. ADR changes, schema version bumps and approval-path work each come to Nick separately (ADR-000).

## 1. What we keep, and why

The audit found no failure of the role model. Every gap is in four places: **defaults, caps, provenance and the agent surface** (inventory §8, §9 closing note). The competitor evidence (02 §5–6) is that each flexible model creates a class of confusion: Discord's override stacking, TeamSpeak's power numbers, Matrix's power levels and Mumble's ordered ACLs. So v2 **keeps**:

- **ADR-014's fixed roles:** owner, operator and member.
- **The closed permission catalog** (inventory §3.1).
- **Brakes that only take away.**
- **"A grant never exceeds the granter."**
- **Channel isolation by explicit membership.**
- **ADR-017's DM and call privacy**, including no act-as into DMs or calls.

It **rejects** custom roles, per-channel allow/deny overwrites, numeric power levels and plan-gated admin features (02 §6 rows 13–16).

V2 is a planning label. The target needs no rewrite and no wire-version reset. It needs additive schema changes (each a minor version bump, with Nick's sign-off) and two ADR amendments (§9).

## 2. Design principles (the invariants v2 must make true)

| # | Invariant | Today | v2 |
| --- | --- | --- | --- |
| I1 | An owner's intent for the server is chosen explicitly, not inherited from a default. | Group by default, with no choice offered (G02) | a mode chosen at first run (§4) |
| I2 | Admitting strangers is an owner-visible decision. | rate-limited only, and invisible (G01) | issuance is separated from admission; joiners don't inherit issuance; requests (§3.2) |
| I3 | Every authority check that guards a write is re-read inside the write transaction. | 7 routes check at the guard only (G04) | `requirePermissionTx` plus a structural test (§3.5) |
| I4 | No path yields more authority than its caller holds. | act-as of a granted agent escalates (G03) | the subset rule (§3.6) |
| I5 | Stale authority is visible, and expires when the reason for it does. | creator manager and approver rights last forever (G05, G06) | §3.4 |
| I6 | Agents are first-class: a declared surface with their own grants, sponsors and audit. | refusals scattered across ~20 wrappers (G15); no member-like grants (§7.5) | §5 |
| I7 | The limits an owner relies on are visible where they make decisions. | caps live in constants and host flags (G11) | caps in the permissions document (§3.3) |
| I8 | Every permission change shows its consequences before it applies, and is audited. | partly (suspension counts) | §6 |

## 3. Target authorization architecture

### 3.1 Actors and scopes (unchanged shape)

The actors are owner, operator, member, channel manager (a per-channel right, not a role), guest (inert until #1005 returns), agent and AI administrator, plus act-as holders (inventory §2.1). The scopes are server, channel, DM, net and media. The full action × actor × scope matrix is inventory §4. **§7 below lists only the cells v2 changes.**

### 3.2 Admission vs issuance vs request (G01, G11; 02 §6 row 5)

These are three separate controls, each with its own words in the UI:

1. **Admission:** who may become a member. Open sign-up is on or off, plus invites paused. This is unchanged. The UI stops saying "invite-only" on its own; it says "The address doesn't let anyone in. *Who can invite:* …" (I2).
2. **Issuance:** who may mint member links. The `make_member_links` cell and the `may_invite` brake are unchanged. **New:** a document field `new_members_may_invite` (default **off** in Private and Workplace, **on** in Community) sets the brake for *new* joiners. Today every joiner is created with `may_invite = 1` (inventory §3.2). This breaks the viral chain without removing links (R3).
3. **Request:** a member who can't issue links may **ask** for one. This is a new approval kind, `member_link_request`, and it reuses the approval machinery (Slack and Matrix-knock analogue). It's **approval-path: it needs the full request → notify → resolve → audit test, and Nick merges it.** The rules (security review finding 4):
   - **Who decides:** a decider must hold `manage_members` at decision time (§3.8).
   - **Who the maker is:** the **requester is the link's maker** for the allowance, the `may_invite` brake, suspension and `invited_by`. Braking or disabling the requester therefore reaches their joiners, and the approver only authorizes.
   - **What gets minted:** the link is clamped as the AI-admin door clamps links (max uses, 7 days), and minted **once**, from the stored request payload.
   - **Where the code goes:** only to the requester. Never into the approval card, ntfy or the audit log.

Every member-made link also raises **one owner-visible event**, in the admin feed and the daily digest. That event is the notice, not a gate (R3).

### 3.3 Caps become policy (G11, R7)

The permissions document gains a read-only **limits** block: the personal link allowance (open links per person), links per hour, channels per day, and a new **lifetime cap on channels created per member** (default 10). The owner can lower each limit. Host flags become ceilings. On the wire, **0 means none allowed** and an absent field means the default. Today some code reads 0 as "default" or "no bound" (`store/invites.go:131`, `store/channels_rename.go:231`), so these are made explicit and pinned by tests (security review finding 9). The owner then reads every number that bounds a member in the same place as the switches.

### 3.4 Channel-creator rights (G05, G06, R5, R6)

- A channel's creator still becomes its **manager** (ADR-013 decision 2 stands). The creator **no longer gets `can_decide`** unless they hold `manage_members`. Approval deciding is an administrative act, not a by-product of making a channel.
- **Existing** creator-approvers keep the right, because we don't silently take rights away (§8). They are **listed** to the owner in the migration banner and on the channel's members panel ("approver since it was created by them").
- **Writing an AI administrator's approval channel** is refused when any decider there lacks `manage_members` (R6). The answer names those people, so the owner can fix the channel.

### 3.5 Enforcement and structure (G04, G15, R4, R8, R10)

- **`requirePermissionTx(ctx, tx, actor, perm)`** is called in the store write of every `accessPermission` route. A structural test beside `TestEveryPermissionIsChecked` fails when a route's class names a permission that its store function doesn't read, unless the route carries a reason.
- **Agent policy is declared per route** in the route table (`agent: allowed | manifest | refused(reason)`) and pinned by `TestRouteTable`. The `denyAgent*` wrappers become data. A new route without an agent decision fails the build.
- **Widening AI-admin actions:** a build-time test pins the set of `direct` AI-admin actions that widen read access (`add_channel_member`, `export_audit`). Adding one to that set requires changing the test, which makes the change visible.
- **Lifting a brake through the door needs approval:** `set_invite_permission` and `set_voice_permission` stay `direct` when they **apply** a brake, and become `approval` when they **lift** one. A prompt-injected AI admin can tighten but not loosen admission (security review finding 7).

### 3.6 The subset rule for act-as and agents (G03, I4)

A credential, hook or sign-in link minted **for another principal** must never yield more authority than its issuer holds. A mint-time check alone isn't enough (security review finding 2), so the rule is enforced in three places:
1. **At mint and at rotation:** refused unless the caller holds every permission the target can exercise. For a granted agent that means every permission in the manifest's `Permissions`. `RotateCredential` (`store/credentials.go:311`) is covered too, so an operator can't rotate an owner-issued agent credential into their own hands.
2. **At use, in the AI-admin door:** a dispatched action runs on an agent's grant only if the credential is **self-made by the agent's provisioning, or issued by an owner or the host, or its issuer still holds those grants now.** This covers grants added after the credential was minted and issuers who later lose a permission.
3. **When `Permissions` widens:** non-owner-issued credentials and hooks of that agent are revoked, following ADR-010 D1's precedent for owner marks. A one-time phase A sweep does the same for existing ones.

This is **stricter for agents with admin grants** and **unchanged for ordinary members**: an operator holding `act_as_members` already holds everything a member holds. It ships as a security fix first (#2286, reproduce then close), independent of the design decisions.

### 3.7 Operators in private channels (G07)

`manage_channels` lets an operator add themselves to any private channel and read its history (ADR-013 decision 3). v2 keeps the capability, which operators need for moderation, and makes it visible:
- a **notice to the channel's managers** ("<operator> joined using operator standing"), and an entry in the owner feed;
- on a **Private**-mode server, a confirmation in the console before the operator is added.

This is a visibility rule. No right is removed. The Private confirmation is a console step, not a control: the notice and audit entry are the server-side guarantee (security review: G07 is visibility only, by design).

### 3.8 Decision-time authority for approvals (security review finding 1; a current bug)

Today a decision checks only `can_decide` in the channel (`store/approvals.go:456`). It doesn't check the permission the approved action needs, doesn't stop a requester approving their own request, and the decisions route (`routes.go:432`) accepts act-as credentials. `can_decide` also arrives by default when an operator adds someone with PUT (`store/members.go:575`), as well as by channel creation. So a member with a legacy `can_decide` could approve their own link request, and an operator could seat themselves in an AI admin's approval channel and approve `set_join_settings`, which they couldn't run directly. v2 makes the deciding transaction check:
1. **The decider holds the permission** the approved action requires: `manage_members` for a member link request, `change_server_settings` for join settings, and so on. The approval kind maps to the permission, the same table the door uses.
2. **The decider is not the requester or the agent's sponsor**, unless they're an owner.
3. **The credential is self-made.** Act-as credentials can't decide, so the decisions route joins `selfMadeCredentialRoutes`.

This is **approval-path work** in **phase A**. It fixes current code, not only v2 features, so it needs the end-to-end test, and Nick merges it. The write-time decider check on an AI admin's approval channel (§3.4) stays, as an early warning.

## 4. Server modes (presets, P4)

Modes replace the Personal and Group presets. A mode is a **named, stored choice** that expands into cells and limits. Editing any cell marks the mode **customized**, with the differing cells highlighted (Mumble's italics idea, 02 §6 row 12). It is not a hidden policy layer: **the cells stay authoritative** (ADR-014).

| Member cell or limit | **Private** (friends, family; replaces Personal) | **Community** (clubs, gaming; replaces Group) | **Workplace** (teams) |
| --- | --- | --- | --- |
| `see_member_directory` | **off** (as Personal today; members see people they share a channel with) | on | on |
| `use_voice`, `share_screen`, `use_camera` | on | on | on |
| `create_public_channels` | **off** | on (capped) | on |
| `create_private_channels` | off | off | on |
| `make_member_links` | **off** (use *request a link*) | on | off (admins invite) |
| `new_members_may_invite` | off | **off** (the owner can turn it on) | off |
| member link requests | on | on | on |
| channels per member (lifetime) | 0 | 10 | 25 |
| operator joining a private channel | confirm and notify | notify | notify |
| agents (§5) | owner-sponsored only | owner and operator sponsored | owner and operator sponsored |

**First run:** the first owner sign-in shows "What kind of server is this?" with the three modes, each with one sentence and the consequences. The default highlight is **Private**. The prompt alone isn't the protection (security review finding 6): **a new database starts in Private on the server side**, so an owner who never answers runs Private, not Group. Databases created before the change carry a marker and keep their effective cells, so nothing changes for them silently (§8). An existing server gets the migration banner instead of the first-run prompt.

**Scenario check** (02 §4):
- **Friends server:** Private. Nobody but the owner creates channels or admits people, and members can still ask for a link.
- **Gaming community:** Community. Trusted members create event channels and existing members can invite. New joiners can't keep inviting until an operator lifts their brake, or the owner turns `new_members_may_invite` on.
- **Workplace:** Workplace. People make team channels, including private ones, and admins invite.

## 5. Agents as first-class citizens (owner requirement, 2026-12-01)

Agents are members of the platform with their **own column** in the matrix. They are not a restricted class. They have their own grants, a sponsor and dual-identity audit. The existing safety rails stay:
- human approval for gated admin actions;
- no act-as into DMs or calls (ADR-017 decision B);
- manifest re-checks on every call;
- per-agent revocation.

1. **Declared surface** (§3.5): every route says allowed, manifest-gated or refused (with a reason). Agent docs and the isolation agent rows are generated from that table, so "what can an agent do" has one answer.
2. **Sponsor:** every agent has a **human sponsor**, by default whoever created or provisioned it (owner or operator). The sponsor is shown on the agent's profile and in audit rows (`acting_agent` plus `sponsor`; 02 §6 row 9). **Only an owner reassigns a sponsor.** If the sponsor is disabled, removed or **demoted**, the agent is **paused**, not deleted, and the owner gets a notice to reassign or retire it (Mattermost's rule, row 7). Pause is implemented as the **existing disable**, which revokes credentials and closes sockets. It's already understood everywhere and survives a downgrade (security review finding 3).
3. **Grant ceiling, held at runtime:** an agent's grants never exceed its sponsor's current permissions (Zulip's rule, row 8; I4). The ceiling is **re-evaluated whenever the sponsor's role, brakes or column cells change.** An agent above it is paused, not just listed. **Writing `Permissions` (admin grants) stays owner-only**, as it is today (`store/manifests.go:115`). For an owner-sponsored agent the ceiling is anything grantable. A manifest change that **adds** a capability, a channel grant or a permission **re-raises approval** to the sponsor's approval channel, decided under §3.8 (Slack's install-time scopes, row 10). A narrowing change applies at once.
4. **Member-like grants for agents** (R9), with no moderation and no reach beyond a member (security review finding 5). New agent-grantable entries:
   - **`create_channels_owned`:** creates channels the agent can post in, read, and add **its own sponsor's agents** to. It is **not** a manager: no ban, no message removal, no adding humans. That respects ADR-010 D6 and `store/members.go:463`, which forbid agent managers. The sponsor (or `manage_channels`) moderates. Creations count against the server's limits.
   - **`join_public_channels`:** self-join and leave public channels. Reading and posting there still need the per-channel manifest grant, so joining alone gives nothing. A channel's managers **can remove a self-joined agent** (new; today managers can't remove agents).
   - **`read_member_directory`:** the **may-know view** only, the same people the agent's sponsor could see. It never exceeds the member cell; with `see_member_directory` off for members, the agent sees only people it shares a channel with.

   An agent can't use these grants to start DM-like contact: agents can't open DMs (ADR-017), and pulling humans into a channel needs a human manager. This lets integration and test agents set up their own spaces **without** `manage_channels`, which today is the only route (inventory §7.5.1).
5. **Testing:** a documented **e2e fixture agent** profile is provisioned by `conchd` (host-only) with a scoped manifest. Multi-user browser and API tests drive real agents through MCP instead of human operator setup. This is the pattern #1607 needs.
6. **Voice for agents** stays refused in v2 (`agents_no_voice`). It goes on the roadmap as its own design, covering TTS and transcription bots and LiveKit agent grants, so it isn't decided by accident here.
7. **Preview** (#1007/#1519): agents become previewable principals, and the preview answer includes brakes and the agent's declared surface (02 §6 row 11).

## 6. Admin UX (P4)

The goal is **routine administration in one place, consequences before commits, and "why" always answerable.**

1. **Permissions page:** a table whose rows are plain-language actions ("Create public channels", "Bring new people in") and whose columns are **Members**, **Operators** and **Agents**. The Agents column links to each agent's grants. Above it: the mode badge, "customized" markers, and the limits block (§3.3) with editable numbers.
2. **Consequence preview** on every change, before it's saved. It says what changes for whom: "Turning this off suspends 7 open links made by 3 people" or "2 channels keep their creator as approver". The server computes this in a dry-run (`?dry_run=1`) that returns the same document plus the consequences. This is the existing `issued_to_others` and suspension counts, generalized. The dry-run is held to strict rules (security review finding 8):
   - **Same guard:** it runs the write's exact guard, including recent auth.
   - **Strict parsing:** flags are parsed strictly; an unknown flag is an error, never a real write.
   - **No side effects:** no audit row of a change, no notifications.
   - **Redaction:** it names only people and channels the caller could already see.
3. **Warnings** shown where the owner looks:
   - "The address is invite-only, but members can bring people in" (the missing direction of `open_signup_on`; R1).
   - "Members created N channels this week".
   - "An approval channel has non-operator deciders".
4. **Who can, and why:** pick a person or an agent and an action. The answer is yes or no plus the chain behind it: role cell, brake, channel membership, manager right, manifest grant, sponsor ceiling. This uses the preview engine (#1007) with an explanation field. **DM and call actions are excluded.** Whether two people can message or call each other is never answerable by an administrator (ADR-017 D3, D10).
5. **Requests inbox**, one list: member link requests (§3.2), recovery requests (#2263, epic #2257) and agent scope re-approvals (§5.3). Each opens its existing approval or action.
6. **Audit history for permissions:** a filtered audit view of permission, mode, brake, manifest and sponsor changes, readable by anyone with `read_audit_log`.
7. **Members see only their own effective list** (unchanged, ADR-014 O10), now with "why" for each denied item.

The web client implements this first. The desktop app gets it through the shared web UI. The CLI gets parity for each read and write (rule 4), not for the visual table.

## 7. Matrix: cells v2 changes

Everything not listed here stays as in inventory §4.

| Action | Actor | Today | v2 |
| --- | --- | --- | --- |
| Create public channel | member, default mode | Y (Group) | depends on mode (§4); Private: N |
| Create channel | agent | N (refused) | C(`create_channels_owned` grant, within limits; post, read and add own sponsor's agents only; no moderation) |
| Decide an approval | any `can_decide` holder | Y (only `can_decide` checked) | C(holds the action's permission now, isn't the requester or sponsor unless an owner, uses a self-made credential) (§3.8) |
| Remove a self-joined agent from a channel | channel manager | N | Y |
| Lift a brake through the AI-admin door | AI admin | Y (direct) | approval |
| Join or leave a public channel | agent | N | C(`join_public_channels`) |
| Read the member directory | agent | N | C(`read_member_directory`) |
| Make a member link | member admitted by a member link | Y (`may_invite = 1`) | per `new_members_may_invite` |
| Request a member link | member without issuance | n/a | Y (new approval kind) |
| Decide approvals in a channel created by a member | creator | Y (permanent `can_decide`) | N for new channels unless the creator holds `manage_members`; existing rights listed |
| Mint a credential, hook or sign-in link for a granted agent | operator with `act_as_members` | Y (escalation, G03) | only if the caller ⊇ the agent's grants |
| Any `accessPermission` write | holder losing the permission mid-request | allowed if the guard passed (G04) | refused (re-read in the transaction) |
| Set an AI admin's approval channel | owner | Y | refused if a decider lacks `manage_members` |
| Join a private channel by operator standing | operator | Y, audited | Y, plus a manager notice and owner feed entry; confirm on Private |
| Widen an agent's manifest | sponsor or owner | applies at once | re-raises approval |
| Agent keeps working after its sponsor is disabled | agent | Y | **paused** until reassigned |

## 8. Migration (P5)

**Rule: an upgrade never silently changes who can do what**, except for the security fixes in phase A. Deliberate grants survive.

1. **Mode on existing servers:** the server computes which mode its current cells equal, or "custom". Nothing changes. If the effective state is the old Group default and open sign-up is off, the owner gets a **one-time banner**: "Members can create channels and bring people in. Choose a mode." It opens the mode picker with the consequence preview.
2. **Joiners:** `new_members_may_invite` applies to people who join **after** it's set. Existing members keep their brake state. The banner offers "also turn off invitations for people who joined through a member link", which shows the count and runs through the existing brake.
3. **Creator approvers:** existing ones are kept and listed (§3.4). The owner can clear them in one action from the list.
4. **Agents:**
   - **Sponsors:** an existing agent's sponsor is set to its manifest's last human writer, or else the owner. Admin `Permissions` are already owner-written, so admin agents start owner-sponsored.
   - **Over the ceiling:** an agent whose channel grants exceed its sponsor's reach is paused, and the owner is told, so they can reassign it before the upgrade completes. The migration banner shows the list first, and the owner can reassign the agents to themselves in one step.
   - **New grants:** none of the new agent-grantable entries is given to an existing agent.
   - **The §3.6 sweep:** non-owner-issued credentials and hooks of agents with admin `Permissions` are revoked once, listed to the owner.
5. **Live state:** cell changes already revoke live capabilities (sockets, voice, links: inventory §8.1). Mode changes ride the same paths, and nothing new is needed for sessions or media.
6. **Rollback:** the mode is metadata beside the cells. An older conchd ignores it, and the cells stay authoritative. New tables (requests, sponsors, limits) are additive. Downgrading drops their effect, not the server's data.
7. **Alpha now (owner action, no code):** apply **Personal** today. That's the closest current preset to Private. It stops further member channels and links without waiting for v2 (R1). Then review the five member-created channels and the open member links. The open links expire on 2026-12-07.

## 9. ADR changes needed

- **ADR-014 amendment:**
  - modes replace presets, and the first-run choice;
  - `new_members_may_invite`;
  - the limits block;
  - creators no longer get `can_decide`;
  - the member link request approval kind;
  - the new agent-grantable entries and the subset rule.
- **ADR-010 amendment (AI and agent authority):**
  - agent sponsors and the grant ceiling;
  - scope re-approval;
  - the declared per-route agent policy;
  - dual-identity audit.
- **ADR-013:** a one-line note that the operator private-channel join is now announced (§3.7). ADR-017 is untouched.

Each ADR text goes in its own PR for Nick.

## 10. Verification

- **Server tests:**
  - table-driven tests per changed cell (§7);
  - race tests for every `requirePermissionTx` site;
  - the structural test (§3.5);
  - G03 repro then refusal;
  - mode expansion and dry-run consequences;
  - the limits block;
  - sponsor pause and reassign;
  - manifest widening raises approval.
- **The isolation matrix gains:**
  - the mode differences;
  - new agent grants (allowed and refused);
  - act-as of a granted agent refused;
  - operator join notice.
- **Approval-path:** the member link request and the agent scope re-approval each get the full request → notify → resolve → audit end-to-end test, plus `dogfood-check`.
- **Web e2e:**
  - the first-run mode choice;
  - the consequence preview before save;
  - who-can-and-why;
  - the requests inbox.
- **Agents (#1607):** the multi-user e2e uses the fixture agent.
- **Security:**
  - a security-reviewer pass on each PR in phases A–C;
  - a final independent review of the whole matrix against the isolation results before release.

## 11. Delivery plan (phases and tickets)

| Phase | Tickets (to file after approval, except A) | Depends on | Gate |
| --- | --- | --- | --- |
| **A — Security fixes (bugs; not blocked on design approval)** | #2286: G03 subset rule at mint, rotation and use, plus the sweep (repro first); **decision-time authority for approvals (§3.8; approval-path, Nick merges)**; `requirePermissionTx` plus the structural test (G04); approval-channel decider check (G06); direct-widening build test (G10); approval gate on lifting brakes through the door (§3.5) | none | security review each |
| **B — Defaults and admission** | modes and first-run choice; `new_members_may_invite`; the limits block; the warnings; creator `can_decide` change; migration banner; member link request approval kind | ADR-014 amendment | schema bump (Nick); approval-path rule for the request kind |
| **C — Agents first-class** | declared per-route agent policy; sponsors and pause; grant ceiling and scope re-approval; new agent grants; dual-identity audit; e2e fixture agent | ADR-010 amendment; part of B for the limits | approval-path for scope re-approval; security review |
| **D — Admin UX** | permissions page redesign; consequence dry-run; who-can-and-why; requests inbox; permission audit view; CLI parity | B, C | UI pass (ui-pass skill) |
| **E — Deferred decisions** | capability groups ("this member may also create channels"; 02 row 2); read-only announcement channels (row 17); guest role (row 18); voice moderation (row 19); agent voice | Nick's decision after A–D | ADR |

Phases A, B and C can run in parallel once the ADRs are signed. D follows each of them.

## 12. Decisions for Nick

1. **Modes:** replace Personal and Group with **Private, Community and Workplace**, chosen at first run. **A new database starts in Private on the server side**, and existing servers keep their cells. *(Recommended.)*
2. **New joiners can't issue links** in any mode unless the owner turns `new_members_may_invite` on. *(Recommended.)*
3. **Member link requests** as a new approval kind. This is approval-path work. *(Recommended.)*
4. **Channel creators no longer become approvers.** They remain managers, and existing approvers are kept and listed. *(Recommended.)*
5. **Operator joins of private channels** are announced to managers and the owner feed, with confirmation on Private. *(Recommended.)*
6. **Agents:**
   - a sponsor for every agent, with owner-only reassignment;
   - pause (that is, disable) when the sponsor is lost or demoted;
   - grants capped at the sponsor's, held at runtime;
   - re-approval when scope widens;
   - new grants without moderation: `create_channels_owned`, `join_public_channels` and a may-know `read_member_directory`;
   - a test fixture agent.

   *(Recommended; this is how "first-class" becomes concrete.)*
9. **Phase A starts now as bug fixes:** G03, plus approval decision-time authority (§3.8, approval-path, so you merge it). *(Recommended; these fix current code.)*
7. **Capability groups** (delegating one permission to named members) are deferred to phase E. *(Recommended: decide after phase B ships, using what alpha shows.)*
8. **Alpha:** apply Personal now, as an owner action. *(Recommended.)*

## 13. Security review of this design

An independent security review (2026-12-01; security-reviewer agent) returned **CHANGES** with nine findings. All of them are folded in above:
- decision-time authority (§3.8, finding 1);
- the subset rule at use, at rotation and on grant widening (§3.6, finding 2);
- the runtime sponsor ceiling, with pause as disable (§5, finding 3);
- the requester as maker for requested links (§3.2, finding 4);
- agent grants without moderation or reach beyond a member (§5.4, finding 5);
- directory off in Private, the joiner brake off in every mode, and Private as the server-side default (§4, finding 6);
- the gate on lifting brakes (§3.5, finding 7);
- dry-run rules and DM/call exclusion (§6, finding 8);
- explicit zero in limits (§3.3, finding 9).

Its verdict on §12: decisions 4, 5, 7 and 8 were right as written; 1, 2, 3 and 6 are right with these changes, which are now in the text. Findings 1 and 2 describe **current** code and move into phase A.
