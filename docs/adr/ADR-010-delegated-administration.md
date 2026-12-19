# ADR-010: Delegated administration and channel managers

- **Status:** Proposed; accepted only when the owner merges the PR that adds it. Implementation issues stay blocked until then.
- **Date:** 2026-10-21
- **Decider:** Nick (Tier-H)
- **Proposal:** [#697](https://github.com/njdaniel/conch/issues/697)
- **Design:** [docs/design/delegated-administration.md](../design/delegated-administration.md)
- **Amends:**
  - [ADR-003](ADR-003-multi-human-access.md)'s decision that human principals have "their own local account and session" and that channel membership is the visibility boundary: it adds two standings above a plain member (an owner mark on operators, and a per-channel manager grant) and keeps the boundary.
  - [ADR-008](ADR-008-private-communications-alpha.md) Decision 4, "an invite … never grants operator rights": extended to the owner mark and the manager grant, and to every grant (nobody grants a right they lack).
  - [docs/design/private-alpha.md](../design/private-alpha.md) §3, "No per-group moderators in the alpha. Moderation stays operator-only": superseded by the channel manager.
  - Nothing in [ADR-009](ADR-009-guests-and-open-joining.md): guests hold no role, mark or grant, as item 3 says; operator re-authentication for sensitive changes (item 6) covers the new role route by its rule.

  Accepted ADRs are not edited; this one records what changes.

- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): Owner, operator, manager, the permissions document and brakes are per community. Owner protection counts owners with a live link and credential. A new instance-admin role holds no community authority (ADR-024 Decision 8). The text below is unchanged.

## Context

One role administers everything. The alpha puts several separate groups on one server, and the person who runs it is the only one who can add a tester to a channel, rename a channel, stop a share, or clean up after an invite. Delegating any of that today means making someone an operator, which hands them the whole server, including the power to disable the person who runs it (the lock-out guard keeps one operator able to sign in, not a particular one).

Facts on main (900b43a): `principals.role` is `operator` or `member` and no route changes it; 33 routes are operator-only by route class and 3 more are operator-or-self; three narrower grants exist (`may_invite`, `voice_allowed` per person; `can_decide` per membership); agents are permitted by manifests, separately; the last-operator guard runs in three store paths.

## Decision

1. **Two server roles stay, plus an owner mark.** `role` keeps its two values. `principals.owner` marks the operator who runs the server; the migration marks every existing operator, and bootstrap makes an owner. A **delegated administrator** is an operator without the mark. Setting the mark revokes the target's live credentials and the hooks bound to them, so no token another operator issued becomes owner-grade.
2. **Only an owner changes roles or the mark** (`PUT /v1/principals/{id}/role`, owner-only, in the recent-re-authentication class by ADR-009's rule). An operator keeps every operator right except: it cannot act on an owner's account, credentials, sign-in links, hooks, channel and net memberships, or `can_decide`; cannot export the audit trail; and cannot change server-wide policy (ADR-009's joining settings when they exist). Brakes (invite pause, ending all guest visits) stay operator-level.
3. **A channel manager is a per-membership grant** (`channel_members.manages`), set only by operators. In its channel a manager adds people who already share a channel with it, removes members who are not operators, owners or agents and hold no `can_decide` (so it cannot change an approval's quorum), renames it, stops a share, and does what the moderation design (#698) assigns to it. It cannot set `can_decide` or `manages`, create channels, or touch nets, agents, credentials, invites beyond `may_invite`, or anything server-wide. A manager finds people only among members it already sees, or by exact name at a bounded, audited rate; any other id or name gets one uniform 404.
4. **Grants never exceed the granter.** Only owners make owners and operators; only operators make managers; managers grant nothing; invites carry neither role, mark nor grant.
5. **The last owner who can sign in is never locked out.** The last-operator guard becomes a last-owner guard on the same store paths (disable, hide, revoke-all, single revoke) and on the role change; an owner demotes themselves only if another owner who can sign in remains. Demotion ends nothing else but the invites and sign-in links that were rights of the role.
6. **Agents and guests stay outside.** No agent is an owner, operator or manager; no guest holds a role, mark or grant; both refused in the store.

   > **Amended 2026-11-05 ([#1326](https://github.com/njdaniel/conch/issues/1326), design [docs/design/ai-administrators.md](../design/ai-administrators.md)).** Decision 6 stands for roles, the owner mark and the manager grant: no agent is an owner, operator or manager, and the store refuses each. It is narrowed in one way: an agent may hold a **subset of the operator permissions** (`manage_members`, `manage_channels`, `make_member_links`, `change_server_settings`, `read_audit_log`; never `act_as_members`), granted only by an owner, only in the agent's manifest, enforced by the same `can()` and `permittedTx` as an operator's, and exercised only through the admin-action door (`POST /v1/admin/actions` and its MCP tools), where a fixed set of irreversible or widening actions is gated by an approval a human decides. The agent is an operator in standing for those permissions and nothing else. D4 ("grants never exceed the granter") holds: only owners grant. D5 (the last-owner guard) and D2's owner protection hold unchanged for an agent actor. The consequence "no MCP tool for administration" is superseded by this amendment for the three admin tools; parity holds because the door is a REST route first.

   > **Amended 2026-12-15 ([#1797](https://github.com/njdaniel/conch/issues/1797)), proposed.** The 2026-11-05 amendment's rule that an agent never creates an agent (`create_member` forces `human`) stands for every action but one. An AI administrator may create a **posting agent** through one new door action, `create_posting_agent`:
   >
   > - **Always gated, and only an owner decides.** The action raises an approval in the AI administrator's approval channel. A decision on it counts only if the decider holds the owner mark at the moment of deciding: the store enforces this in the deciding transaction through the approval-gate registry (I9), and refuses a decision by anyone else rather than leaving it uncounted. With a quorum above one, every counted approve is an owner's. No setting ungates the action or relaxes the decider rule. Until the approved action has been run, nothing exists: no principal, credential, manifest or membership.
   > - **One route, one transaction.** The action dispatches onto one new REST route (ADR-001: REST first). That route creates the principal, its manifest, its memberships and its credential in one store transaction, all or nothing. The manifest and credential routes stay excluded from dispatch. The catalog permission is `manage_members`, and `manage_channels` is checked for each named channel. Both are checked before the approval is raised and again at run.
   > - **The manifest comes from a closed list.**
   >   - Capabilities: `messages.read`, `messages.post`, `sessions.manage` and `runs.manage`, and nothing else. Never `admin.act`, an approval capability, `files.upload`, a permission, a role, the owner mark or a manager grant.
   >   - Channels: `read` and `post` grants only. Each must be in a channel where the AI administrator's own manifest grants the same permission and where it holds `manage_channels`. Never its own approval channel, or any other agent's approval channel. The action makes the posting agent a member of exactly those channels, with `can_decide` and `manages` off.
   >   - Tier is `C`.
   >   - A request outside the list is refused before any approval is raised.
   > - **Always rate limited.** The manifest carries a `rate_limits` entry for every capability it grants. No entry may be looser than the AI administrator's own entry for that capability, or, where the AI administrator has none, a server bound fixed in code (`messages.post`: 60 an hour). A request without these entries, or with a looser one, is refused before any approval is raised.
   > - **Bounded.** One AI administrator may have at most 5 enabled posting agents at once, a bound fixed in code. A request past it is refused before any approval is raised.
   > - **The card shows exactly what will exist:** the agent's name, its full manifest, its channels and rate limits, and "the credential will be handed to <AI administrator>".
   > - **The credential** is a renewable script credential with a 90-day idle lifetime, fixed by the server; the request cannot set it.
   >   - It is returned once, in the run's result, to the AI administrator that ran the approved action. It appears nowhere else: not in the approval, its payload or card, ntfy, `admin_action_runs`, the audit detail or the server log.
   >   - The credential records the AI administrator as its issuer and the approval it ran under.
   >   - The door never issues a further credential for a posting agent. A lost or expired one means a new posting agent, or a human issuing one.
   >   - Whoever holds the credential can post as the posting agent. Its profile names its maker, so anything it posts is attributable to the maker as well.
   > - **Marked and audited.** The principal records the AI administrator that made it and the owner who approved it, and the member list shows both. The trail carries `admin_action_requested`, the owner's decision, `admin_action_ran`, `principal_created`, `member_added` for each channel and the credential's creation row. Each has the AI administrator as actor and names the approval.
   > - **Taking power away needs no approval; giving it back does.**
   >   - An AI administrator may disable a posting agent it made, revoke its credentials, or remove it from a channel, all ungated. "Made" means the maker recorded on the principal, never a name.
   >   - Through the door, `enable_member` and `add_channel_member` naming a posting agent are refused. Its channels are the ones the owner approved.
   >   - Re-enabling a posting agent or changing its manifest is a human act on the existing routes (`manage_members`, or an owner for a `permissions` grant), never the door's.
   >   - An owner or operator may disable it at any time.
   > - **Revoking the maker revokes its agents.** Disabling or hiding the AI administrator disables every posting agent it made, in the same transaction. Their credentials are revoked, their sessions end, and each is audited `principal_disabled` with the cause. Re-enabling the AI administrator re-enables none of them. Narrowing its grant leaves its posting agents as they are, since an owner approved each.
   >
   > Decision 4 holds: the approving owner is the granter, and the clamp keeps every channel grant inside the AI administrator's own channel grants. The posting agent therefore reaches no channel its maker cannot already read or post in.
   >
   > Decision 6 holds: a posting agent has no role, mark, grant or operator permission. It can never decide (the deciding transaction requires a human), and it can never act through the door (it has no `admin.act`).
   >
   > Decision 5 and the owner protection are untouched, because a posting agent administers nothing.
   >
   > This is an approval kind, so the implementation is **approval-path**: an end-to-end test of request → notify → owner decision → run → audit is required, and the owner merges it.
7. **Precedence is additive and server-enforced**: owner ⊇ operator ⊇ manager (in its channel) ⊇ member ⊇ guest, deny by default. Two route classes are added (`accessOwner`, `accessChannelManager`); every other check is in the handler and re-checked in the store's write transaction. A non-member of a channel is answered as if the channel did not exist, on the manager class as on every content route.
8. **The browser hides and explains; it enforces nothing.** `whoami` says `owner`; the channel list says `manages`; the member list shows `manages` to members and `role` to those who may act on it. All additive; no schema version bump.

## Consequences

- Two migrations (one if landed together): `principals.owner`, `channel_members.manages`. No audit rows, so the pinned trails do not move.
- New security surface: the role route, the manager class, owner protection on seventeen routes and the hook list, the by-name add. Every implementation PR gets a `security-reviewer` pass; the membership-write transaction also writes `can_decide`, so that PR is **approval-path** and merged by the owner.
- Three isolation rows change from 403 to 404 (the two membership routes and #696's rename), the stronger answer.
- The `last_operator` error code keeps its name with a stricter meaning; a rename to `last_owner` is the owner's call.
- The role model is now three documents: ADR-003 (membership), ADR-008 §4 (invites), this ADR (administration). #698 (moderation) and the ADR-009 implementation issues build on it and must not add a fourth standing without amending this ADR.
- Unchanged: the deployment invariant, single tenancy, no MCP tool for administration (parity: the browser and CLI use the same REST routes), the approval right (`can_decide` alone), agent manifests.

## Alternatives considered

| Option | Why not |
| --- | --- |
| A third role value (`admin`) in `principals.role` | A CHECK-constraint table rebuild, a new value in a published enum that every client switches on, and the same questions about who may touch whom. The mark answers them with one column and no new wire value. |
| A server-wide `moderator` role | Moderation is per group on a shared server; a server-wide role would see every group. The grant is on the membership, where the boundary already is. |
| Channel creators own their channels | Creation is operator-only and stays so (#695); an "owner of a channel" would be a second ownership concept with its own lock-out rules. The manager grant is explicit and revocable instead. |
| Leave moderation operator-only through the alpha (private-alpha.md §3) | Thirty people in several groups on one server cannot all wait on the person who runs it; and every delegate would have to be a full operator, which this ADR exists to avoid. |
