# Draft: ADR-014 amendment for Permissions v2 (phases B1–B4)

- **Status:** Draft for Nick. **Not accepted.** It takes effect only when Nick merges the PR that adds the block below to ADR-014.
- **Goes in its own PR,** separate from the design docs, so Nick reviews the ADR text on its own.
- **Design:** [docs/design/permissions-v2/03-design.md](../../design/permissions-v2/03-design.md). Its "Decisions (2026-12-06)" section records Nick's answers on PR #2288, which this amendment writes into the ADR.
- **Epic:** #2265. **Related:** #2551 (temporary voice rooms), #2256 (alpha incident), #2287 (decision-time authority, shipped).
- **Not in this amendment:**
  - member profiles (Private, Community and Workplace) as a stored choice, and the limits block (phase B6), which come later as their own amendment;
  - sponsors and the grant ceiling (phase B5), which belong to ADR-010.
  - B4 also needs a short ADR-004 amendment (agents as voice participants), which is a separate draft.

How to apply: append the block below to ADR-014 after the 2026-11-05 amendment, as that one was added. Accepted ADR text above it isn't edited.

---

> **Amended 2026-12-?? (#2265, Permissions v2; Nick's decisions of 2026-12-06 on PR #2288).**
>
> - **A1. Decision 5 (presets): the setup choice.**
>   - When a server is set up, the owner chooses what members can do:
>     - **open** applies the Group preset;
>     - **restricted** applies the Personal preset.
>   - It's offered by `conchd bootstrap-operator --members`, by `conchd operator bootstrap`, and on the first owner sign-in through `PUT /v1/permissions/setup` (owner only, recent authentication, once).
>   - The choice is a preset applied once, as decision 5 already says. The cells stay authoritative.
>   - The server records only the answer (`pending`, `open`, `restricted` or `existing`), and no authorization check reads it.
>   - Until the owner answers, the server runs the defaults, which are the open choice.
>   - Decision 5's warnings gain one: when open sign-up is off and members may make member links, the permissions answer and the join settings answer say so. Like the other warnings, it never refuses.
>   - Decision 8 gains one step. At the upgrade that adds the setup choice, a server that already has people gets an explicit row for every configurable cell, equal to its effective value at that moment, and is recorded as `existing`. Nothing any principal can do changes.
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
>   - **Invariant (gated approvals fail closed).** An approval is *gated* when its resolution makes the server act with authority the requester lacks. Today those are the AI administrator's catalog actions; this amendment adds member link requests. For every gated approval, the deciding transaction requires:
>     - an enabled human with the right to decide in the channel;
>     - who holds the gate's permission at that moment, a vote ceasing to count when it's lost;
>     - who is not the requester, unless an owner;
>     - and whose credential is self-made, or was issued by someone who could decide.
>
>     Whether an approval is gated comes from a registry of the tables that link approvals to consequences. An approval linked from an unregistered table, from more than one, or from a gate whose permission can't be resolved is refused, never treated as ordinary. A structural test fails the build when a table that references approvals is neither registered nor listed as non-gating with a reason. Every change to the registry or the deciding transaction is approval-path.
>
> - **A3. Decision 2 (the catalog): `create_temporary_rooms`, and the temporary room owner.**
>   - The catalog gains a thirteenth permission, **`create_temporary_rooms`**: start a temporary voice room from a lobby.
>     - Member cell: default off. Operator cell: default on. No fixed cells.
>     - It needs `use_voice`, so the voice brake withholds it too.
>     - It isn't agent-grantable, and it's in neither preset.
>     - It's independent of `create_public_channels` and `create_private_channels`: neither implies the other.
>   - A room can be made only while the server's temporary-room setting is on (default off, set by `change_server_settings`). The room is made from a public channel that a holder of `manage_channels` marked as a lobby, and within the server's quotas, re-checked in the creating transaction.
>   - The room's creator is its **room owner**: the channel-manager standing in that room only, never the right to decide approvals. A temporary room is never a default channel, a link-request channel or an approval channel. Bans on its lobby apply to it.
>   - When the owner leaves and others stay, ownership passes to the earliest-joined remaining enabled human who holds `create_temporary_rooms` at that moment, or to no one. A holder of `manage_channels` may reassign it.
>   - The room is deleted, with every membership and media session in it, when it has been empty for the grace period.
>   - Every creation, transfer, access change and deletion is audited.
>   - Decision 2's list of fixed rights gains "a temporary room's owner manages that room".
>
> - **A4. Decision 4 (brakes) and the 2026-11-05 amendment (agents): agent voice.**
>   - An agent may join channel voice, talk and listen by its manifest, as for every other act:
>     - the capability `voice.join`;
>     - a channel grant of `voice_listen`, `voice_talk` or both on that channel;
>     - membership of it.
>   - These are capabilities and channel grants, not permissions. No cell, column or preset applies to them.
>   - Until agent sponsors exist (ADR-010 amendment), only an owner may write them. A holder of `manage_members` may remove them.
>   - The server marks the agent in the room in the token it signs, and audits each join and leave.
>   - An agent never gets screen share, camera, data, room administration, private calls, DMs or temporary rooms by this amendment.
>   - **The voice brake (`voice_allowed`) now applies to agents too.** Turning it off removes the agent from voice at once. "No new brake is added" stands.

---

## Notes for the reviewer (not part of the ADR text)

- **A1 doesn't reverse** ADR-014's rejection of "a preset as a stored server mode". The recorded answer is display state, and a test pins that no authorization check reads it. Phase B6's member profiles would reverse that rejection, so they wait for their own amendment.
- **A2's invariant** is already true for AI-admin actions on `main` (#2287, `checkDeciderAuthorityTx` in `internal/server/store/approvals.go`). The amendment makes it general before a second gated kind exists, because today an approval without an `admin_actions` row is treated as ordinary. A new kind that forgot to register would let its requester approve it.
- **A3's member default off** follows decision 2's rule that a later permission defaults to the behaviour from before it existed, and #2551's "disabled by default".
- **A4 extends a brake to a new principal kind.** It doesn't add a brake.
- **Wire impact of A1–A4:** all additive: new vocabulary values, optional fields, new shapes and routes. No version bump.
- **Approval-path:**
  - A2 (the registry and link requests);
  - A3 (the store's standing functions gain the room owner);
  - A1 and A4 are not approval-path.
- **Open questions** that affect this text are Q1–Q9 and Q13 in 03-design.md §12. If Nick answers a question differently from its recommendation, the matching sentence above changes before merge.
