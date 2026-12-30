# ADR-014: Fixed roles with configurable permissions

- **Status:** Accepted — Nick, 2026-10-30, in session: "approve adr for admin". Every open point (O1–O13) takes the design's recommended reading, and the clauses marked with an open point are final as written. Revised the same day after two rounds of security review on PR #1008; round 2 approved (design §16). Effective when the PR that adds it merges.
- **Date:** 2026-10-30
- **Decider:** Nick (Tier-H)
- **Design:** [docs/design/admin-roles.md](../design/admin-roles.md)
- **Amends:**
  - [ADR-010](ADR-010-delegated-administration.md):
    - **D2.** An operator's rights become permissions of the operator role, all on by default except two:
      - administering people is `manage_members`;
      - speaking as people (credentials, sign-in links and hooks for someone else) is `act_as_members`;
      - administering channels is `manage_channels`;
      - D2's two exclusions, server-wide policy and the audit export, become `change_server_settings` and `read_audit_log`, off by default.

      Owner protection and the role route stay owner-only, unchanged.
    - **D7.** The precedence order is amended, not kept:
      - owner ⊇ operator ⊇ member still holds for the permissions document, and every write checks it;
      - **operator ⊇ manager now holds only for an operator holding `manage_channels`**. An operator without it has manager standing in a channel where it holds `manages`, and member standing elsewhere, in the route class, the handlers and the store alike;
      - D7's "every check in the handler and again in the store" now covers every store function that gives an operator standing.
  - [ADR-013](ADR-013-one-community-model.md):
    - **Decisions 2, 4 and 5:** member channel creation, voice and member links are the defaults of named member permissions, not fixed rights. Every "operator" in link creation and redemption becomes a permission.
    - **Decision 9:** the `hide_members` setting is replaced by the member permission `see_member_directory`.
    - **O1 and O5:** "owner" and "operators" there become the permissions that hold those rights.
    - The predicate, the privacy rules and the rest of ADR-013 stand.

  Accepted ADRs are not edited; this one records what changes. Nothing in [ADR-000](ADR-000-charter.md)'s locked table moves:
  - single tenancy;
  - agent identity by manifest and capabilities (D10);
  - API parity (D6);
  - the deployment invariant.
- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): Owner, operator, manager, the permissions document and brakes are per community. Owner protection counts owners with a live link and credential. A new instance-admin role holds no community authority (ADR-024 Decision 8). The text below is unchanged.
- **Amended 2026-12-19 ([#3155](https://github.com/njdaniel/conch/issues/3155)), proposed:** member profiles (Private, Community, Workplace) become a stored choice, reversing decision 5's rejection of a stored preset, and the permissions document gains a limits block (Permissions V2 phase B6). See [the amendment at the end of this ADR](#amendment-2026-12-19-3155-member-profiles-as-a-stored-choice-and-the-limits-block-proposed). Nothing above is edited.

## Context

On 2026-10-30, Nick asked for "settings for the admin to be able to control that, members roles, server settings", and said: "for admin lets have fixed roles with configurable permissions." He plans two servers:

- **alpha.gankbears.com**, a personal server: separate private conversations with different people, who should not see each other.
- **chat.gankbears.com**, later, a group server.

ADR-013 gives every member the same fixed rights: create channels, make member links, see the member directory, use voice. Only one optional setting, `hide_members`, narrows any of them. That fits the group server. On the personal server, a member could create channels, bring in strangers, or see everyone once the directory ships.

ADR-010's rule is that openings and policy are the owner's, but it gives the owner no switch for any of these.

None of ADR-013 is built yet (#978–#998 are open). The rule can therefore be built in rather than retrofitted. Guests are removed for now (#1005), so they are outside this decision.

The security review of the first draft found two things on main that any restriction of operators has to fix first. Both decide by role:

- the store's standing functions, and link creation and redemption, grant operator standing by role, so a restricted operator would keep it wherever it manages a channel or makes a link;
- an operator can already become any non-owner, through a credential, a sign-in link or a hook.

## Decision

1. **The roles are fixed.**
   - Server level: owner, operator, member.
   - Per channel: channel manager.
   - They are stored as ADR-010 stores them: `role` is `operator` or `member`, plus the owner mark and `manages`.
   - No custom roles and no new value in `principals.role`.
   - Agents are a principal kind. They hold no role and no permission; their rights stay their manifest's capabilities and channel grants (ADR-000 D10).

2. **There is a closed catalog of eleven permissions**, each with a member cell and an operator cell:
   - `create_public_channels`
   - `create_private_channels`
   - `make_member_links`
   - `see_member_directory`
   - `use_voice`
   - `share_screen`
   - `manage_members`
   - `act_as_members`
   - `manage_channels`
   - `change_server_settings`
   - `read_audit_log`

   `act_as_members` means "can sign in as, and post as, any member who isn't an owner", and the console and the CLI say so in those words.

   `read_audit_log` reveals every member and every private channel's name, so a non-owner needs recent authentication to use it.

   The defaults reproduce what a server does today and what ADR-013 decided:
   - every operator holds all but the last two;
   - members hold the first six.

   Owners hold every permission, skip brakes, and have no column.

   Fixed cells are decided in code, never read from storage:
   - members can never hold the five operator-only permissions;
   - operators always see the member directory.

   Two permissions depend on others:
   - `share_screen` needs `use_voice`;
   - `act_as_members` needs `manage_members`.

   A permission added later must default to the behaviour from before it existed. Everything not in the catalog is a fixed right, listed in the design §4.2:
   - posting and reacting where one is a member;
   - joining public channels;
   - the creator managing what they create;
   - the channel manager's rights;
   - moderation;
   - one's own account;
   - reports;
   - target protection;
   - sign-in strength.

3. **Who configures:**
   - The owner sets both columns.
   - An operator holding `change_server_settings` sets the member column only. It may turn a member cell on only if it holds that permission itself, its own brakes included.
   - On every write, the store checks, inside the PUT's transaction, that members never exceed operators, the dependencies, the fixed cells and the writer rule.
   - Grants never exceed the granter (ADR-010 D4), and no setting can lock an owner out.

4. **Per-person switches only take away.** A person holds a permission when their role holds it and no brake on them withholds it. The two existing brakes stay and no new one is added:
   - `voice_allowed` withholds `use_voice` and `share_screen`, for members and operators;
   - `may_invite` withholds `make_member_links` for **members only**. Operators bypass it today and still do: their links follow the operator cell alone, since `may_invite` defaults to 0 and would otherwise take links away from every promoted operator.

5. **Presets set the member column and nothing else.**
   - "Personal server" turns off channel creation, member links and the directory, and keeps voice and share on.
   - "Group server" equals the defaults.
   - A preset is applied once. It is not a stored mode; the settings answer reports which preset the column matches.
   - When the directory is off and a default channel exists, or member links are off and open sign-up is on, the answer warns. It does not refuse.

6. **Enforcement is in the server, through one helper, for every check on an actor's authority.**
   - `can(principal, permission)` in handlers, and `permittedTx` inside every gated write, re-checked under the write lock.
   - This covers the store's own standing decisions:
     - the channel-manager standing functions;
     - link creation and redemption (channels beyond the maker's own need `manage_channels`; open links need `manage_members`; no link carries a `may_invite` grant, since every member is made with it on, #986);
     - `open_channels`, judged on the state each write leaves, and re-checked at every address join against each channel's `added_by`, which must be an owner or hold `manage_channels`;
     - sign-in links (`act_as_members`, re-checked at redemption);
     - closing another's invite;
     - the personal-invite allowance.
   - Channel names an operator route carries are filtered to the caller's own channels unless it holds `manage_channels`. That covers invites, hooks and the joining settings, each with a count of the rest. Problem reports are redacted on the server, and the redaction list goes only to holders of `manage_channels`. What still reveals private channel names is recorded in design §7.6: the audit export, which is why `read_audit_log` is off by default; a report's own text; and the counts.
   - Checks on a *target's* role (who is protected) and on sign-in strength stay keyed on role, as listed exceptions. A structural test over handlers and store holds that list.
   - One new route class, `accessPermission`, names the route's permission. Today's 35 operator routes split into 21 under `manage_members`, 4 under `act_as_members`, 5 under `manage_channels`, and 5 that stay open to every operator.
   - `PUT /v1/join/settings` needs `change_server_settings`, and `GET /v1/audit` needs `read_audit_log`. The role route stays `accessOwner`.
   - Operator branches inside authenticated routes that today reveal private channels or other people's invites and sessions are mapped onto `manage_channels` or `manage_members`, and otherwise give the uniform 404.

   A refusal is 403 `permission_denied`, with the permission named. Where an existing code already answers the question, it is used whichever check refused, still with the permission named:
   - `forbidden` for a member on an operator route;
   - `voice_not_allowed`;
   - `invite_not_allowed`.

   The isolation check gains a restricted-operator prober, including one that manages a channel of its own, and a personal-preset phase. A coverage test requires a refusal row for every permission-gated route.

7. **The wire is additive; no version bump.** Additions:
   - new closed vocabularies, which clients tolerate when they hold a value they do not know: `Permission`, `PermissionRole`, `PermissionPreset`, `PermissionsWarning`;
   - `GET /v1/permissions` (any operator) and `PUT /v1/permissions`. The PUT is a patch of cells or a preset, carries a revision, and is in the recent-authentication class;
   - `whoami.permissions`, the caller's effective list;
   - an optional `permission` field on `schema.Error`;
   - the audit rows `permissions_changed` and `permissions_initialized`, plus suspension rows;
   - a content-free events document, `conch.permissions_changed.v1`.

   No MCP tool is added: administration is a human act, and parity holds through REST.

8. **Existing servers keep their behaviour.** One migration creates an empty `role_permissions` table, where an absent row reads as the default. If a `hide_members` row exists, the migration maps it onto `see_member_directory`. It writes one audit row.

9. **The admin console** is one Settings area for operators, with four sections:
   - Server;
   - Roles and permissions, with the presets and the matrix;
   - Members, including #972's menu;
   - Channels.

   Each control maps onto a REST route, and `conch admin permissions show|set|preset` gives the CLI the same reach. It works in the phone layout.

> **Amended 2026-11-05 (#1326).**
> - **Decision 1,** "Agents … hold no role and no permission; their rights stay their manifest's capabilities and channel grants": agents still hold no role. An agent's manifest may now also list permissions from the agent-grantable subset of the catalog (`Permission.AgentGrantable()`), and the agent then holds exactly those, with no cell, brake, column or dependency applied. Everything else an agent may do stays its capabilities and channel grants (ADR-000 D10).
> - **Decision 6,** the helper: `permittedTx`'s first rule becomes "an agent holds exactly its manifest's agent-grantable permissions; a guest, or a disabled or hidden principal, holds nothing". The store's standing functions ask the permission before refusing a non-human actor, so a granted agent has operator standing for `manage_channels` where it holds it and no standing where it does not. Every change to these is approval-path, as the consequences already say.
> - **Decision 7,** "No MCP tool is added: administration is a human act, and parity holds through REST": three MCP tools are added (`describe_admin_actions`, `submit_admin_action`, `run_approved_action`) fronting three REST routes, and administration by an agent is a human act *at the gate*: the server raises an approval for every gated action and a human decides it.
> - The security surface listed in the consequences gains: the manifest's permission grant (owner-only), the dispatcher, the three routes, the agent-admitting branch of `accessPermission` and of the human-only wrappers on catalog routes, the one-shot run, and the approval-channel protection. Every implementing PR gets a `security-reviewer` pass; the dispatcher, the run and the standing-function change are `approval-path`, merged by Nick.

> **Amended 2026-12-15 (#2265, Permissions v2; Nick's decisions of 2026-12-06 on PR #2288, of 2026-12-07 on PR #2610 and of 2026-12-08; B1 approved 2026-12-08 and shipped in B1a/B1b; B2b approved 2026-12-15).**
>
> - **Phasing.** A1–A4 are decided together here. Each is implemented and approved as its own phase, and none takes effect in the code until its phase merges.
>
> - **A1. Decision 5 (presets): the setup choice.**
>   - When a server is set up, the owner chooses what members can do:
>     - **open** applies the Group preset;
>     - **restricted** applies the Personal preset.
>   - It's offered by `conchd bootstrap-operator --members`, by `conchd operator bootstrap`, and on the first owner sign-in through `PUT /v1/permissions/setup`. The route is the owner's alone and answers once: the owner mark and the pending state are re-read inside the write transaction, and it writes an explicit row for every configurable cell. Browser sessions need recent authentication, as for every route in that class. A bootstrap with no terminal and no answer leaves the choice pending; it never answers for the owner.
>   - The choice is a preset applied once, as decision 5 already says. The cells stay authoritative.
>   - The server records only the answer (`pending`, `open`, `restricted` or `existing`), and no authorization check reads it.
>   - Until the owner answers, the server runs the defaults, which are the open choice.
>   - Wherever the choice is offered, restricted is described as hiding the member directory from members, before the owner chooses.
>   - Decision 5's warnings gain one: when open sign-up is off and members may make member links, the permissions answer and the authenticated join settings answer say so. Like the other warnings, it never refuses. Nothing derived from a cell is added to what an unauthenticated reader sees.
>   - Decision 8 gains one step. At the upgrade that adds the setup choice, a server with history (any principal, audit row or server setting) gets an explicit row for every configurable cell, equal to its effective value at that moment, taken from values written into the migration itself, and is recorded as `existing`. Nothing any principal can do changes. A later change to any default must also pin servers whose choice is still pending.
>   - New members are still created with the `may_invite` brake on (decision 4 unchanged). There's no server-wide "new members can't invite" switch. A server that wants one chooses restricted or turns the member cell off.
>
>   **Amended 2026-12-28 (#3159, reported in #3473).** A new `pending` server runs the defaults, which let members create public and private channels. Choosing Open stores Community. Members can still create public channels, make member links and see the member directory, and private channel creation turns off.
>
> - **A2. Decision 2 (fixed rights) and the approval machinery: member link requests, and gated approvals fail closed.**
>   - "Asking for a member link" becomes a fixed right of a member who can't make one, under these conditions:
>     - it's available only after an owner, or a holder of `change_server_settings`, names a link-request channel;
>     - every member able to decide there must hold `manage_members`, checked when the channel is named;
>     - a member may hold one open request at a time.
>   - A request is an approval whose resolution mints one clamped link: at most 5 uses, at most 7 days, no landing channels.
>     - It's minted once, from the stored request, when the requester claims it.
>     - The code goes to the requester alone.
>     - The requester is the link's maker for the allowance, the brake, suspension and `invited_by`.
>     - The approver's `manage_members` is the authority re-checked at preview and redemption.
>     - A request from a member whose invite brake is set is allowed, and the brake is shown to the decider.
>   - **Invariant (gated approvals fail closed).** An approval is *gated* when its resolution makes the server act with authority the requester lacks. Today those are the AI administrator's catalog actions; this amendment adds member link requests. For every gated approval, the deciding transaction requires:
>     - an enabled human with the right to decide in the channel;
>     - who holds the gate's permission at that moment, a vote ceasing to count when it's lost;
>     - who is not the requester, unless an owner;
>     - and whose credential is self-made, or was issued by someone who could decide.
>
>     Whether an approval is gated comes from a registry of the tables that link approvals to consequences. Every kind of approval whose resolution makes the server act is registered in the same change that adds it. An approval linked from an unregistered table, from more than one, or from a gate whose permission can't be resolved is refused, never treated as ordinary, and the refusal is audited. A structural test fails the build, and the same check at startup stops the server, when a table or column that references approvals is neither registered nor listed as non-gating with a reason. The AI administrator's actions resolve to each action's own decision permission. The invariant holds with authentication on; with it off, no authority rule applies. No standing (channel manager, temporary room owner, sponsor) satisfies a gate; only the gate's permission does. Every change to the registry or the deciding transaction is approval-path.
>
> - **A3. Decision 2 (the catalog): `create_temporary_rooms`, and the temporary room owner's standing and lifecycle.**
>   - The catalog gains a thirteenth permission, **`create_temporary_rooms`**: start a temporary voice room from a lobby.
>     - Member cell: default off. Operator cell: default on. No fixed cells.
>     - It needs `use_voice`, so the voice brake withholds it too.
>     - It isn't agent-grantable, and it's in neither preset.
>     - It's independent of `create_public_channels` and `create_private_channels`: neither implies the other.
>   - A room can be made only while the server's temporary-room setting is on (default off, set by `change_server_settings`). The room is made from a public channel that a holder of `manage_channels` marked as a lobby, and within the server's quotas, re-checked in the creating transaction.
>   - **The room owner's standing is strictly room-scoped.** The room's creator is its room owner: the channel-manager standing in that room only. It gives no management of the lobby, of any permanent channel or of any other room; satisfies no catalog permission; never carries or counts as the right to decide approvals; can grant no one `manages`, the right to decide, ownership or membership beyond the people the owner may know; and can't remove or ban a holder of `manage_channels` or an owner. A temporary room is never a default channel, a link-request channel, an approval channel, a link's landing channel, a hook's channel or a channel named in an agent's manifest, and is joined only through its own checks; every route that takes a channel id declares whether it accepts a temporary room, and a test fails the build when one doesn't.
>   - **Agents.** An agent joins a temporary room as a member does, by the lobby's grants: a member of the lobby holding `voice.join` and a voice grant on the lobby's channel, with `use_voice`. Only a holder of `manage_channels` may add an agent to an invite-only room. An agent never creates or owns a room, is never chosen on transfer, and doesn't keep a room from counting as empty.
>   - **The lobby.** While a room spawned from it lives, the lobby can't be made private, archived or unmarked. Turning the feature off closes every live room in the same transaction.
>   - **Bans.** Bans on the lobby apply to its rooms, at creation, joining, adding, transfer, and while in a room; a room ban applies to that room only. Switching a room between member-visible and invite-only re-checks bans in the same transaction.
>   - **Ownership lifecycle.**
>     - When the owner has been out of the room longer than the reconnect grace period, or loses eligibility while in it (a cell or the voice brake, demotion, disable, hiding, a ban, removal from the lobby), ownership passes to the **earliest-joined participant who is eligible at that moment**: connected, an enabled human (never an agent), a member of the lobby, banned from neither, holding `create_temporary_rooms` and `use_voice`, and under the quota of rooms one person may own.
>     - Eligibility and the quota are checked, and the new owner's standing written and the former owner's revoked, in **one transaction**. Whether a participant is connected comes from the media server's last observation, the one input not read in that transaction.
>     - If no one is eligible, the room is **ownerless** and is managed only by holders of `manage_channels` and the lobby's managers, until an eligible participant is present.
>     - Ownership is **never restored automatically** to a former owner. A holder of `manage_channels` or a lobby manager may reassign it to an eligible participant, by the same checks.
>   - The room is closed, with every membership and media session in it, when it has been empty for the grace period. Its messages are kept for moderators only, for a short period, then purged; the audit rows stay.
>   - Every creation, transfer, access change and deletion is audited.
>   - Decision 2's list of fixed rights gains "a temporary room's owner manages that room, and nothing else".
>   - The temporary-room feature itself (#2551) is separate and is not a condition of any release.
>
> - **A4. Decision 4 (brakes) and the 2026-11-05 amendment (agents): agents in voice and video like people.**
>   - An agent takes part in channel voice and video as a member does: it talks, listens, receives cameras and screen shares (video and audio), and publishes a camera and a screen share. It needs, as for every other act, the capability `voice.join`, membership of the channel, and on that channel the grant `voice_listen` to receive, `voice_talk` to publish, or both.
>   - **The member column governs.** For `use_voice`, `share_screen` and `use_camera`, an agent is judged as a member is: the member column's cell and its own voice brake. It never gets the operator column's answer. This is read for the voice and media routes only; it doesn't change decision 6's helper, so an agent still holds no catalog permission through it and none of these can satisfy an approval gate.
>   - **The same routes, caps and limits as a person,** enforced by the same server-side LiveKit controls.
>   - The capability and the two grants are manifest entries, not permissions. Until agent sponsors exist (ADR-010 amendment), only an owner may write them. A holder of `manage_members` may remove them. When sponsors exist, a sponsor may delegate them only within a narrow ceiling: channels the sponsor is a member of, media the sponsor holds now, never permissions, never re-delegated by the agent, and always through a re-approval.
>   - **Act-as.** An agent's voice session is issued only on a credential the agent made, the host or an owner issued, or one whose issuer now holds voice and is a member of that channel. Adding a voice grant revokes the agent's credentials and hooks issued by someone who couldn't hold it. The audit names the issuer.
>   - **Marking.** Clients mark an agent from the principal's kind in conchd's own records. As defence in depth, the server also marks the agent, and its share companion and viewer, in the token it signs, with a name prefix and attributes the agent can't change, and removes an agent whose marks differ from what the store says they should be. An agent's token never carries hidden, recorder or administrative grants.
>   - **Revocation.** Media tokens can't be revoked at LiveKit, and LiveKit's own refreshed tokens let a removed participant rejoin for minutes. So an agent that may no longer be in voice (by its manifest, its brake, the member cell, disable or leaving the channel) is an invalid holder of the room, and the room is rotated, as it is when a member is removed; conchd also re-checks every connected agent's entitlement on every pass of the room.
>   - **Audit.** Token issue, the agent's **actual** joins and leaves as the media server reports them, its shares and cameras, and removals are audited, to the bound of the server's observation of the room, which is stated; a restart doesn't record a join twice.
>   - **Recording.** A voice grant never allows platform recording (ADR-004: audio is not recorded). An agent that receives a room can keep what it receives; that is disclosed where the grant is made, not enforced.
>   - An agent never gets data messages, room administration, private calls or DMs by this amendment. It joins temporary rooms only as A3 says, by the lobby's grants, with the act-as rule read against the lobby.
>   - **The voice brake (`voice_allowed`) now applies to agents too.** Turning it off removes the agent from voice, and its share and camera, at once. "No new brake is added" stands.

---

## Consequences

- **ADR-013's unbuilt shapes shrink.** The directory-settings shapes and routes of #978 and #988 are dropped before publication. #992 is superseded by three console issues. The community issues #981, #982, #983, #984, #985, #986, #987 and #988 each gain a line. The design's §11 and §13 list them for the designer amending ADR-013.
- **Ordering is a safety requirement, twice over:**
  - The store's authority fix (design issue A3a) must merge before the route remap and the permissions PUT (A3b). The remap alone would let a restricted operator keep operator standing in a channel it manages.
  - **The enforcement of the member permissions on today's routes (A4) ships in the same release as A3b.** Link-making, voice and screen share already have routes, and a release with the PUT but without A4 would let an owner set cells those routes ignore. As a safety net, A3b's PUT refuses any cell whose gates are not all wired yet. A permission with no route yet counts as enforced, so the personal preset still works before the directory exists.
  - A3b must be released no later than the member directory (#983). Otherwise Nick's personal server would show its members to each other before he can turn that off.
  - From A3a on, every change to `permittedTx`, `Permission.Fixed` or the store's standing functions is approval-path.
- **New security surface:** the permission class; the remapping of every operator route and of the operator branches in handlers and the store; the permissions PUT; the role-level live effects (voice eviction, share stop, link and sign-in-link suspension). Every implementing PR gets a `security-reviewer` pass.
- **Approval path.** A3a and A3b change who may set `can_decide` and who writes memberships. Both are labelled `approval-path` and ship the full end-to-end approval test, including a restricted operator-manager refused `can_decide` and an agent add. Nick merges both.
- **A limit is recorded (O13):**
  - credentials and hooks an operator issued stay live after `act_as_members` is taken away. Demotion and disable leave the same gap today;
  - neither table has an issuer column, but the audit trail records the issuer of every credential and hook since 2026-10-08 (`credential_created`, `credential_rotated`, `hook_created`);
  - unredeemed links are suspended;
  - the PUT that turns `act_as_members` off lists what operators issued to others, from the audit trail, so the owner can revoke it;
  - a follow-up (design issue A12) adds `issued_by` to both tables, backfilled from the trail, and uses it on demotion and disable too.
- **Owners skip brakes.** A brake stored on an owner stops counting. The CHANGELOG says so.
- **What fixed roles cost.** "This one member may also create channels" has no answer short of making them an operator. That is accepted: the matrix stays the truth, and every role keeps ADR-010's protections.
- **A gap for the personal server**, raised as an open point (O5): a member link lands in the default channels, of which a personal server has none. The design recommends that a link made by a holder of `manage_channels` may name its landing channels, checked again at redemption, without `can_decide` or `manages`. That is a field on `CreateInviteRequestV2`, which must be added before it is published.
- **Guests (later, #1004)** fit as a third column. The vocabulary gains a value and rows gain an optional cell, with most guest cells fixed off. No existing shape changes.
- **Open points O1–O13** are in the design §14, each with a recommendation; this ADR takes the recommended reading of each.

## Alternatives considered

| Option | Why not |
| --- | --- |
| Custom roles (Discord-style: named roles, any set of permissions, many roles per person) | Each new role would reopen ADR-010's owner protection, last-owner guard and who-may-touch-whom. Both of Nick's servers fit three fixed roles and eleven switches. |
| Keep ADR-013's fixed rights and add one setting per need (`hide_members`, then `members_create_channels`, then …) | That makes one route, one audit action and one shape per switch, with no common rule for who sets them or how they combine with roles. The catalog is the same idea, made once. |
| Person-level grants (inherit, allow, deny per person) | The matrix would become a default rather than the truth. It needs a column per permission and a rule for granting above the role. Brakes already cover the two per-person needs that exist. |
| A preset as a stored server mode | A mode needs rules for "customised" and a migration whenever a preset changes. Applying values once, and reporting which preset they match, is simpler and says the same. |
| Store each column as a whole set and PUT it whole | A client from before a later permission would clear that permission on every save. A patch of named cells fails safe. |
| Keep credential, sign-in link and hook issuing inside `manage_members` | Those let the holder become someone, which is a different power from administering a roster. Folding them in would hide that power behind a name that does not say it. |
| Restrict operators at the route class only | The handlers and the store decide standing by role. A restricted operator would still get operator standing wherever it manages a channel or makes a link. |

---

## Amendment 2026-12-19 (#3155): member profiles as a stored choice, and the limits block (Proposed)

- **Status:** Proposed. **It is accepted only when Nick merges the PR that adds it; that merge is the acceptance.** Until then, no implementation issue of Permissions V2 phase B6 ([#3154](https://github.com/njdaniel/conch/issues/3154)) may rely on it. Two points are not yet answered by Nick and are marked **Proposed** below: D-B6-1 (the lifetime channel cap) and D-B6-2 (profiles against the existing presets). The other decisions record the design calls of 2026-12-18, which Nick's merge also accepts.
- **Date:** 2026-12-19
- **Decider:** Nick (Tier-H)
- **Issue:** [#3155](https://github.com/njdaniel/conch/issues/3155); epic [#2265](https://github.com/njdaniel/conch/issues/2265); phase B6, approved by Nick on 2026-12-18.
- **Design:** [Permissions v2, part 3](../design/permissions-v2/03-design.md) (sections 3.3, 3.7, 4.4) and [part 4, multi-community](../design/permissions-v2/04-multi-community.md) (sections 3.6, 5.4).
- **Supersedes, in part:**
  - **Decision 5**: "Presets set the member column and nothing else", "'Group server' equals the defaults", "A preset is applied once. It is not a stored mode", and the alternatives-table row "A preset as a stored server mode", for **member profiles** only.
  - **The 2026-12-15 amendment's A1 line** "The server records only the answer (`pending`, `open`, `restricted` or `existing`), and no authorization check reads it", and its "preset applied once" wording, to this extent: the setup card keeps its two choices, and the choice is still recorded as `open` or `restricted`, but choosing one now stores the matching profile (`open` stores Community, `restricted` stores Private; B6-C). A new `pending` database is capped at 10 channels per member like `open`; it still runs the defaults, which differ from `open` in one cell only: `create_private_channels` is on (Community has it off). A server already `pending` at the upgrade has no cap. The rule that no authorization check reads the stored answer stands without exception, and B6-A applies it to the profile. B6-G's confirmation reads the profile and is not an authorization check: its only possible outcome is to refuse a request that would otherwise succeed.
- **Stands unchanged:** the closed catalog of permissions, the two columns, the fixed cells, brakes, and decision 8's freeze of existing servers. Nothing in ADR-000's locked table moves.

### Context

ADR-014 decision 5 applies a preset once and rejected "a preset as a stored server mode", because a stored mode needs a rule for "customised" and a migration whenever a preset changes. B1 added the setup choice (open or restricted) on exactly that footing. The design then promised fuller profiles after it (D5 of the 2026-12-06 decisions: Private, Community and Workplace), and the limits that today are scattered constants and host flags need a place on the permissions document so that an owner can see and lower them ([03 section 3.3](../design/permissions-v2/03-design.md), [03 section 4.4](../design/permissions-v2/03-design.md)). Nick approved phase B6 on 2026-12-18. This text records the rules for his merge. It reverses one rejection of this ADR, so it is stated plainly here and in the Consequences.

The name is **member profile**, never "server mode": ADR-011 already uses "server mode" for `CONCHD_MODE` (design question Q12, accepted 2026-12-07).

The items below are named B6-A to B6-G, so that they do not collide with the decision ids D-B6-1 to D-B6-5.

### Decision

**B6-A. A member profile is a stored label, and decides nothing by itself.**
- A server's permissions document gains an optional `profile`: `private`, `community`, `workplace` or `custom`. It is a stored label, plus the cells and limits that choosing it last wrote.
- **No *authorization* check reads the profile.** The cells stay authoritative for every authorization check, and a test pins this, as B1 pins the setup choice. One server behaviour is keyed on the stored profile: B6-G's confirmation, which can add a step before an operator's own join and can never grant, widen or remove a right. The test allowlists that one read by name. The profile exists so that clients can show it, and so the audit trail says how the server was shaped.
- **An edit that changes a member cell or a limit the profile names makes the server `custom`**, in the same transaction as the write. An edit to the operator column, or to a cell or limit the profile does not name, leaves the label as it is. Choosing a profile writes an explicit value for every member cell and limit it names, in one transaction, so that a later change of a profile's table cannot move a server that chose it.
- **Profile writes are checked.** A profile choice is expanded into the cell and limit changes it makes and is checked exactly as those changes sent by hand: decision 3's checks inside the transaction (members never exceed operators, the dependencies, the fixed cells, the writer rule) and B6-D's ceiling. If any fails, the whole choice is refused and nothing is written, the label included; no cell is clamped. The label is written only together with the profile's values: a request cannot set a label alone, cannot send `custom`, and cannot name a profile together with cells or limits. A profile choice raised through the door is stored with the profile's name and its expansion into explicit cells and limits, so what a decider sees is what is applied; the run writes both, or is refused if the profile's table changed since the request was raised.
- Choosing a profile is a write to the permissions document: `change_server_settings`, recent authentication, and the gated door for an agent, exactly as for any other write (B6-D, D-B6-3).

**B6-B. The three profiles** ([03 section 4.4](../design/permissions-v2/03-design.md), with the decisions of 2026-12-18). Member cells and limits only; the operator column is unchanged by a profile.

| Member cell or limit | Private (friends, family) | Community (clubs, gaming) | Workplace (teams) |
| --- | --- | --- | --- |
| `see_member_directory` | off | on | on |
| `use_voice`, `share_screen`, `use_camera` | on | on | on |
| `create_public_channels` | off | on (capped) | on |
| `create_private_channels` | off | off | on |
| `make_member_links` | off (link requests, B2) | on | off (admins invite) |
| `create_temporary_rooms` (B3) | off | on | on |
| channels per member (lifetime) | 0 | 10 | 25 |
| operator joining a private channel | confirm and notify | notify | notify |

Only the confirmation is keyed on the stored profile. The notice and the audit entry read no profile: they apply on every server, `custom` and unlabelled ones included. The table's last row shows where the confirmation applies (B6-G).

`create_temporary_rooms` belongs to B3 and does not exist in the catalog until B3 merges. Until then a profile writes no row for it, and the table's value for it is not applied. A profile chosen before B3 does not gain the cell afterwards; it takes B3's own default (decision 2), and the profile's value is applied only when the profile is chosen again. This is the intent: a profile never reaches a cell that did not exist when it was chosen. A request that names the old `open` or Group (mapped to Community) or `restricted` or Personal (mapped to Private) does **not** turn `create_temporary_rooms` on: it takes B3's default.

**B6-C. D-B6-2, profiles against the existing presets. Proposed**, for Nick's merge.
- **Profiles replace the presets for new choices.** The Group and Personal presets are not offered again. A request that names an old value maps to the nearest profile: **`open` or Group becomes Community, and `restricted` or Personal becomes Private.**
- **When a profile is stored.** A profile is stored in three ways: when one is chosen (B6-A), when the setup card is answered, and once at the upgrade. An edit can then turn it into `custom`. Existing servers are labelled **once, at the upgrade**, by equality: a server whose **member cells** equal a profile's table is labelled with that profile, and any other server is labelled `custom`. The labelling stores the label and nothing else: no cell, no limit value, no revision and no event. The same migration makes one other write, D-B6-1's record that the server has no lifetime cap (B6-D); it changes no answer. The label is **never recomputed afterwards.**
- **The equality uses member cells only, not limits.** Limits are not compared, so a server set up `restricted` can match Private, and B6-G's confirmation reaches it. Servers frozen as `existing` (decision 8) keep their cells exactly.
- **An unknown or unreadable profile value requires the confirmation**, as Private does.

> **Amended 2026-12-28 (#3254, PR #3467).** The permissions page and `conch admin permissions preset` keep offering Group and Personal. This replaces “are not offered again.” Applying a preset still selects its nearest profile. Group selects Community and Personal selects Private.

**B6-D. The limits block** ([03 section 3.3](../design/permissions-v2/03-design.md)). The permissions document gains a `limits` block: the personal link allowance (open links per person), links per hour, channels per day, and a **lifetime cap on channels created per member**. A holder of the guard (D-B6-3) can lower each limit; the host flags become **ceilings** that no writer can raise a value past. Limit counters are counted per community ([04 section 6](../design/permissions-v2/04-multi-community.md), rule 2).
- **0 means none allowed.** An **absent field means the default** (for the instance quota layer, [04 section 3.6](../design/permissions-v2/04-multi-community.md)'s "Absent" column). Some code reads 0 as "default" or "no bound" (`store/invites.go`, `store/channels_rename.go`); each such case is made explicit and pinned by a test (security review finding 9). The host flag `--invite-allowance 0` changes meaning, from "the default" to "none"; the CHANGELOG says so.
- **One read function per limit**, as 04 section 5.1 requires of B3's quota: no handler reads a flag or a stored value directly ([04 section 5.4](../design/permissions-v2/04-multi-community.md)).
- **An optional `ceiling` per limit** lets an owner see the effective bound. In single mode the ceiling is the host flag, or the compiled constant where a limit has no flag.
- **Effective value, in every mode.** Each layer is normalised first: 0 is none allowed, absent is that layer's default, a negative or non-integer value is refused at the write, and a stored value that cannot be read refuses the act (fail closed). Then the smallest layer applies, at read time, in the transaction of the act it bounds. Single mode has two layers: the community value, and the host flag or compiled constant. Multi mode adds the instance quota between them ([04 section 3.6](../design/permissions-v2/04-multi-community.md)). A stored value above a ceiling that was lowered later never applies.
- **D-B6-1, the lifetime channel cap. Proposed**, for Nick's merge: a new community database defaults to **10 channels per member**, whatever its setup choice, `pending` included. "New" means a community database created after this release, also on an instance that is older. **Every community database that has history (A1's test: any principal, audit row or server setting) when the B6 migration runs on it has no cap unless a writer sets one.** The migration writes that as an explicit "no cap" record in that community's database, never in `instance.db`. "No cap" is never stored or sent as 0 and is never inferred from a missing record: a database without the record reads the default of 10, and one whose record cannot be read refuses the creation. No other limit has an unbounded state. The cap's ceiling is its host flag, which is unset by default; with no flag set there is no ceiling, so Workplace's 25 stays choosable. The cap's read function never reads `setup_choice`. (The Private profile sets 0 and Workplace 25, per the table.)
- **D-B6-3, who may change a limit:** the same guard as any permissions-document write: `change_server_settings`, recent authentication, and the gated door for an agent. Lowering a limit, raising one up to its ceiling, and clearing one back to its default all take that guard and nothing more. Clearing the lifetime cap on a database with the "no cap" record leaves that record, so the database stays uncapped. A value above the ceiling is refused at the write for every writer: an owner, a profile choice and the door included. Who a limit binds does not change and is decided by permission, never by role.
- **D-B6-4, temporary-room quotas** are left out of B6. B3 adds them to the limits block later; the block's shape leaves room for them.

**B6-E. Additive wire change.** An optional `profile` and `limits` on the permissions document, new vocabulary values, a `confirm_operator_standing` field on the member-add request, the error codes `operator_join_needs_confirmation`, `limit_above_ceiling` and `channel_cap_reached`, a notice kind for operator joins and audit actions for them (names fixed in the implementing issues): no schema version bump. A client from before the change ignores them.

**B6-F. Existing servers keep their cells, limits and rights.** Decision 8's freeze stands. The upgrade writes the label (B6-C) and the no-cap record (B6-D) and changes no cell and no limit. One behaviour follows from the label: a server labelled Private gets B6-G's confirmation.

**B6-G. Operators in private channels** ([03 section 3.7](../design/permissions-v2/03-design.md); ADR-013 gains the matching one-line note, per community under ADR-024).
- **The rule is keyed on the standing used**, not on the role or on who is added. Whenever a membership of a private channel is written by `manage_channels` standing rather than by that channel's manager (the actor adding themselves or anyone else, an owner and a granted agent included), the channel's managers are told who was added and by whom, and the audit log records it. When the request used a credential another principal issued, both name the issuer. A channel with no enabled manager other than the actor sends the notice to the owners. This includes a joiner landed in a private channel by a member link whose maker named it as a landing channel: the notice names the joiner and the link's maker. A `manages` grant written by `manage_channels` standing is announced and audited the same way, so an operator cannot make themselves a manager first and add people unannounced. **The confirmation applies when the actor adds themselves.**
- **D-B6-5: the confirmation is enforced on the server** (`confirm_operator_standing`; without it the join answers `409 operator_join_needs_confirmation`) and **keyed on the stored profile only**: it applies on a server whose stored profile is Private. It is the one place the stored profile changes behaviour.
- **Check order.** The confirmation is decided after the caller's standing, inside the add's transaction and before anything is written. A caller whom the route guard or the store's standing check refuses gets the answer it gets today, never the 409. The confirmation only refuses: a set `confirm_operator_standing` changes no other outcome and adds no standing.
- No right is removed and none is granted. In multi mode (ADR-024, P4) a break-glass read gets the same notice ([04 section 5.4](../design/permissions-v2/04-multi-community.md)); B6 builds the notice for reuse and adds no break-glass path.

### Consequences

- **This reverses one rejection of ADR-014:** a stored profile is the thing decision 5 and the alternatives table rejected. The costs that rejection named are paid explicitly: the "custom" rule (B6-A), and a profile table change moving no existing server (explicit rows written on choosing, and the label never recomputed).
- **A stored label that decides no authorization** keeps the security argument of B1: the cells remain the single source of truth for every check, and a test fails the build if an authorization path reads the profile. The one behaviour keyed on the profile is the Private operator-join confirmation (B6-G).
- **A Private server that becomes `custom` loses the confirmation.** Editing any member cell or limit the profile names ends the label, and the confirmation with it. This is accepted: the confirmation is a server-enforced step keyed on a label, not a right. The notice and the audit entry do not depend on the label and stay. It keeps the notice and the audit entry, which no edit to the permissions document turns off.
- **Outside B6-G's rule, and audited as today:** a read as a member through `act_as_members`, and a channel made public, joined and made private again.
- **New surface to review:** the profile write, the limits writes and their ceilings, and the server-side confirmation. Every implementing PR gets a `security-reviewer` pass.
- **Approval-path tripwire.** No B6 change may alter `permittedTx`, `Permission.Fixed`, the store's standing functions, the gate registry or the deciding transaction, nor who receives `can_decide` or `manages` at an add. Two B6 changes sit next to the approval path and say so in their PRs. The limits change re-reads the personal-invite allowance (a standing decision under decision 6) in link creation and in the claim of an approved link request; it ships the link-request end-to-end test (request, notify, resolve, claim, audit) with the allowance absent, lowered and 0, and Nick decides whether it is labelled `approval-path`. The operator-join change edits the functions that write memberships and leaves every `can_decide` and `manages` outcome as it is, pinned by a test. A PR that has to touch any of the first list stops, is relabelled `approval-path`, ships the full request, notify, resolve, audit test, and is merged by Nick.
- **Open until Nick merges:** D-B6-1 and D-B6-2. If he decides either differently, this text changes before it merges.
- **A separate ADR PR** carries 04's F1 (one line in ADR-024's ADR-014 amendment about per-cell gate quarantine). It is not part of this change.
- Unchanged: the deployment invariant and the closed permission catalog. Under [ADR-024](ADR-024-multi-community-instances.md) the profile, the limits block and the operator-join rule are **per community**: each community stores its own profile and limits, and the instance quota and host flag bound them as B6-D says.
