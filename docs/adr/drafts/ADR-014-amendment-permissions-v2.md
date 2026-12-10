# Draft: ADR-014 amendment for Permissions v2 (phases B1–B4)

- **Status:** Draft for Nick, **revised 2026-12-07** to his decision update on this PR, and **2026-12-08** to his in-session decision that agents are like people in voice and video (A4) and to the independent security review of that day (design §13). **Not accepted.** It takes effect only when Nick merges the PR that adds the block below to ADR-014. The 2026-12-07 update is design direction and says not to merge this PR on its basis.
- **Goes in its own PR,** separate from the design docs, so Nick reviews the ADR text on its own.
- **One amendment, phases approved separately.** A1–A4 stay together in this one amendment (Q13), but merging it approves no phase's implementation. Each of B1, B2, B3 and B4 is implemented and approved on its own; B1 comes first.
- **Design:** [docs/design/permissions-v2/03-design.md](../../design/permissions-v2/03-design.md). Its "Decisions (2026-12-06)" section records Nick's answers on PR #2288, and its §12.1 records his 2026-12-07 update on this PR and his 2026-12-08 decision, all of which this amendment writes into the ADR.
- **Epic:** #2265. **Related:** #2551 (temporary voice rooms), #2256 (alpha incident), #2287 (decision-time authority, shipped).
- **Not in this amendment:**
  - member profiles (Private, Community and Workplace) as a stored choice, and the limits block (phase B6), which come later as their own amendment;
  - sponsors and the grant ceiling (phase B5), which belong to ADR-010.
  - B4 also needs a short ADR-004 amendment (agents as voice participants), which is a separate draft.

How to apply: append the block below to ADR-014 after the 2026-11-05 amendment, as that one was added. Accepted ADR text above it isn't edited.

---

> **Amended 2026-12-?? (#2265, Permissions v2; Nick's decisions of 2026-12-06 on PR #2288 and of 2026-12-07 on PR #2610 and 2026-12-08).**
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

## Notes for the reviewer (not part of the ADR text)

- **A1 doesn't reverse** ADR-014's rejection of "a preset as a stored server mode". The recorded answer is display state, and a test pins that no authorization check reads it. Phase B6's member profiles would reverse that rejection, so they wait for their own amendment.
- **A2's invariant** is already true for AI-admin actions on `main` (#2287, `checkDeciderAuthorityTx` in `internal/server/store/approvals.go`). The amendment makes it general before a second gated kind exists, because today an approval without an `admin_actions` row is treated as ordinary. A new kind that forgot to register would let its requester approve it.
- **A3's member default off** follows decision 2's rule that a later permission defaults to the behaviour from before it existed, and #2551's "disabled by default".
- **A3, as amended 2026-12-07,** fixes the ownership lifecycle: currently-eligible transfer, atomic quota and eligibility, revoked former standing, no automatic restore, and downgrade as a trigger. The design's B3 tests cover lifecycle races, visibility transitions, ban checks and downgrades (03-design §11, B3).
- **A4 extends a brake to a new principal kind.** It doesn't add a brake.
- **A4, as revised 2026-12-08,** follows Nick's in-session decision ("i want agents to be like ppl especially for testing"), which supersedes the 2026-12-07 narrowing of `voice_listen` to microphone audio and the fail-closed mixed-media rule that went with it. LiveKit's `canSubscribe` is all or nothing, so an agent that listens receives what a person does. The accountability conditions of 2026-12-07 (immutable marking, actual-media audit, replay checks, narrow delegation, recording kept separate from retention) stay. The design lists three LiveKit behaviours (KA1–KA3) to measure before B4 is built.
- **Security review of 2026-12-08** (design §13, against `cc98437d`): B1 adds no authority and has no vulnerability; its findings 1–4 are in A1's text above (the setup route's transaction and explicit rows, the literal freeze, the pending default with no terminal, nothing new for unauthenticated readers). The later findings are in A2 (startup self-check, decision permission of the door's actions, authentication, braked requesters), A3 (route policy, lobby lifecycle, owner limits, retention) and A4 (act-as, rotation, marking from conchd's records, the audit bound).
- **A4's marking adds no wire field.** The voice presence shapes have closed validators in the browser, so an `agent` field would make older tabs drop frames; the mark comes from `kind`, which the member records already carry.
- **Wire impact of A1–A4:** all additive: new vocabulary values, optional fields, new shapes and routes. No version bump.
- **Approval-path:**
  - A2 (the registry and link requests);
  - A3 (the store's standing functions gain the room owner);
  - A1 and A4 are not approval-path.
- **Answers.** Nick answered Q1–Q13 on 2026-12-07 (03-design §12, §12.1): accepted with conditions, Q8 revised. The text above follows those answers. Q8's answer was changed again on 2026-12-08 (U11), and A4 follows it. The new questions Q14, Q16–Q20 (03-design §12.2) don't change this text; Q19 (agents in temporary rooms) is written into A3 and A4 as recommended (yes, by the lobby's grants); a no would remove those sentences; Q20 sets A3's "short period" (recommended 7 days).
- **ADR-004** needs its own short amendment for B4 (agents as voice and video participants like people), in a separate draft.
