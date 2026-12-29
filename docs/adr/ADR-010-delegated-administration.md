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
- **Amended 2026-12-19 ([#3144](https://github.com/njdaniel/conch/issues/3144)), proposed:** agent sponsors, the grant ceiling, scope re-approval, declared route policy, dual-identity audit and member-like agent grants (Permissions V2 phase B5). See [the amendment at the end of this ADR](#amendment-2026-12-19-3144-agent-sponsors-the-grant-ceiling-and-scope-re-approval-proposed). Nothing above is edited.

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

## Amendment 2026-12-19 (#3144): agent sponsors, the grant ceiling and scope re-approval (Proposed)

- **Status:** Proposed. **It is accepted only when Nick merges the PR that adds it; that merge is the acceptance.** Until then, no implementation issue of Permissions V2 phase B5 ([#3143](https://github.com/njdaniel/conch/issues/3143)) may rely on it. Two points are not yet answered by Nick and are marked **Proposed** below: D-B5-1 (how member-like grants are represented) and D-B5-3 (which widening writes raise a request). The other decisions record the design calls of 2026-12-18, which Nick's merge also accepts.
- **Date:** 2026-12-19
- **Decider:** Nick (Tier-H)
- **Issue:** [#3144](https://github.com/njdaniel/conch/issues/3144); epic [#2265](https://github.com/njdaniel/conch/issues/2265); phase B5, approved by Nick on 2026-12-18.
- **Design:** [Permissions v2, part 3](../design/permissions-v2/03-design.md) (sections 5.0, 5.3, 5.4, 3.5, 3.9) and [part 4, multi-community](../design/permissions-v2/04-multi-community.md) (sections 5.3, 3.2, 3.5).
- **Narrows:**
  - **Decision 3**, the channel manager's removal rule: a manager may remove an agent that joined a channel itself (item 7). An agent a person added stays unremovable by a manager, as today.
  - **Decision 6, as amended 2026-11-05** ("granted only by an owner"): unchanged for `Permissions` and the `Admin` block, which stay owner-only. What changes is the rest of the manifest: today any `manage_members` holder writes it and it applies at once; it becomes writable by an owner or the agent's sponsor, inside the ceiling, through re-approval (items 2 to 4).
- **Stands unchanged:**
  - **Decision 4**, "grants never exceed the granter" (the ceiling is that rule, held at runtime).
  - **Decision 5**, the last-owner guard.
  - **Decision 6** for roles, the owner mark and the manager grant: no agent holds any of them.
  - The 2026-12-15 amendment (posting agents), except that item 1 names their sponsor.

### Context

Agents are first-class members of a server (owner requirement, 2026-12-01, and Nick's rule of 2026-12-08: agents are like people, never a narrowed class). Today an agent has no accountable human recorded on it: the manifest says what it may do, but nothing says who answers for it, and nothing stops a manifest from holding a grant its writer never had. Today any `manage_members` holder writes an agent's capabilities and channel grants, and they apply at once; only `Permissions` needs an owner. Agents cannot take part in channels the way a member does. B5 closes both gaps. The direction was settled by Nick's approval of the phase on 2026-12-18; this text records the rules for his merge. It is authority text: read it against the security review of the design ([03-design.md, section 13, finding 14](../design/permissions-v2/03-design.md)) and [04-multi-community.md, section 3.2](../design/permissions-v2/04-multi-community.md).

### Decision

1. **Sponsors** ([03 section 5.3](../design/permissions-v2/03-design.md), item 1).
   - Every agent has exactly one **human sponsor in the same community**, stored per agent.
   - **Who may sponsor:** an enabled, non-guest human who is an owner or operator. Demotion below that counts as the sponsor being lost.
   - **Default:** whoever created or provisioned the agent; for an existing agent, the manifest's last human writer (03 section 9, #3148). AI administrators start owner-sponsored. Host-provisioned and backfilled agents fall back to the community's lowest-id enabled owner ([04 section 5.3](../design/permissions-v2/04-multi-community.md)). On upgrade, an agent whose creator is not a valid sponsor, or whose grants already exceed the ceiling, is reassigned to that owner and the owners are notified; the upgrade suspends no grant.
   - **Posting agents** (the 2026-12-15 amendment) are sponsored by the owner who approved `create_posting_agent`.
   - **Only an owner reassigns a sponsor.** Being a sponsor gives no standing: no right over the agent's channels, no `can_decide`, and no vote on the agent's own scope requests.
   - **Sponsor lost.** A sponsor who is disabled, removed, unlinked or demoted **pauses the agent**. Pausing is the existing disable: credentials revoked, sockets closed, voice removed. There is no new state. The owners are told, to reassign or retire the agent. Re-enabling the sponsor restores nothing on its own; an owner enables the agent. [04 section 3.5](../design/permissions-v2/04-multi-community.md) (account state fails closed) is how "lost" is read.
   - **Eligibility is read at use, not only at the pause.** In the act's transaction the sponsor must be eligible now (enabled, non-guest human, owner or operator, live link). If not, the agent is refused everything, whether or not the pause ran. An agent whose sponsor is not eligible cannot be enabled by anyone; an owner reassigns it first.
2. **The grant ceiling** (03 section 5.3, item 2).
   - An agent's grants never exceed what its sponsor could do now in that community. This is decision 4 held at runtime.
   - The ceiling is **re-evaluated on every change** to the sponsor's role, brakes, channel memberships or column cells, **and again at use**: the act path re-reads, in the act's own transaction, that the sponsor still holds what the grant being used needs.
   - A grant above the ceiling is **suspended on its own**; the agent keeps every grant still within it. The suspended grant is listed to the owners and the sponsor, and returns when the sponsor holds it again or is dropped by a narrowing write.
   - For an agent whose sponsor is an owner and eligible now, the ceiling is everything grantable.
   - Writing `Permissions` stays owner-only.
3. **Narrow delegation** (03 section 5.3, item 5; voice delegation is B4's, 04 question QM6).
   - **Who writes.** Only an owner, the agent's own sponsor or the host (item 4 (c)) widens a manifest. Any other `manage_members` holder may narrow it and nothing more. The route's `manage_channels` exception (granting a channel the writer isn't in) ends for everyone but an owner.
   - **What a sponsor may delegate** is only:
     - channel-scoped grants, the capabilities that go with them (`messages.read`, `messages.post`, `approvals.request`, `approvals.await`, `approvals.check`, `sessions.manage`, `runs.manage`, `files.upload`) and the three member-like capabilities of item 7. A capability added later is not delegable by a sponsor until this list names it. Never `admin.act`, `Permissions`, the `Admin` block or a catalog permission;
     - grants **in channels the sponsor is a member of now, by an ordinary path.** Membership rows record how they were made (`via`: `invite`, `self_join`, `added`, `operator_standing`, `break_glass`), written once at the add and never rewritten. A membership counts toward the ceiling only if the channel's own rules admitted it: an invite landing, a public self-join, the creator's row, or an add by someone who was then a manager of that channel. An add admitted only on `manage_channels` standing is recorded `operator_standing`, whether the actor added themselves or someone else, and so is an add through the AI-admin door. `operator_standing` and `break_glass` never count. So a sponsor who did join by operator standing is refused, as is one who only could have.
     - Voice and media grants are outside this delegation and stay owner-only until B4 ships its delegation, on 03 section 5.3 item 5's terms (sponsor an ordinary member holding `use_voice`; camera needs the sponsor's `use_camera`, share its `share_screen`, now).

   And never: **re-delegation** (an agent cannot sponsor, create or grant to another agent, except the owner-decided `create_posting_agent`, where the approving owner is granter and sponsor, and an act-as credential for the agent cannot write its manifest), or **standing from being a sponsor** (item 1).
4. **Scope re-approval** (03 section 5.3, item 3, built on the gate invariant of [03 section 3.9](../design/permissions-v2/03-design.md)).
   - A manifest write that **widens** the manifest (below) raises a **gated approval**. The gate's permission is `manage_members`. It goes to a named **agent-scope approval channel**, which an owner or a human `change_server_settings` holder names in the server settings; no agent names or clears it. Naming it is refused while any `can_decide` member there lacks `manage_members`, with the same check as #2307's. With none named, widening writes are refused (409 `agent_scope_requests_off`).
   - **What counts as widening.** A write is a **widening** if the resulting manifest lets the agent do anything the stored one doesn't: an added capability, an added channel permission on a new or existing channel entry, or a rate limit removed or loosened. A write is a **narrowing** only if nothing in it widens. A change the server can't classify is a widening.
   - The requester is the human who wrote the change, and also the issuer of the credential the write came with when someone else issued it. Wherever this amendment asks who acted (writer, adder, requester, decider), an act made with a credential someone else issued counts as the issuer's as well. **Neither a requester nor the sponsor decides it, unless an owner, and neither does anyone deciding with a credential or sign-in link that a requester or the sponsor issued.** For this gate, I9 (d)'s "its issuer could decide" means the issuer passes clause (c) as well as clause (b). `TestGatedApprovalSelfDecisionRefused` gains both arms. The same hole in the gates that already ship is [#3162](https://github.com/njdaniel/conch/issues/3162).
   - A **narrowing write applies at once.**
   - **Every widening by anyone but an owner or the host is a request, even inside the ceiling.** The ceiling bounds what can be asked; the approval decides it.
   - **D-B5-3, which widening writes raise a request. Proposed**, for Nick's merge (the recommendation of the 2026-12-18 decisions):
     - (a) An owner's own widening applies directly and is audited. The owner is exempt under I9, and an approval would add no check.
     - (b) A sponsor's **first manifest** for their agent raises a request, unless the sponsor is an owner.
     - (c) Writes by the host itself (a `conchd` command run on the machine, which names no principal) apply directly. Nothing that arrives over REST, MCP or the door is a host write.
     - (d) A write that both widens and narrows is **held whole**: nothing applies until the request is decided.
     - (e) An approved request is applied **once, in one transaction, from the stored row and never from client input** (I9 (f)). That transaction re-reads the ceiling and the sponsor's eligibility, and checks that neither the agent's manifest nor its sponsor has changed since the request was raised. If any check fails the request is voided and nothing applies. A narrowing write, a reassignment or a pause voids every open request for that agent. The card is composed by the server from the stored row.
5. **Declared route policy** ([03 section 3.5](../design/permissions-v2/03-design.md); [04 section 3.2](../design/permissions-v2/04-multi-community.md)). Each route declares `agent: allowed | manifest | refused(reason)` and `break_glass: allowed | refused`. `break_glass` is `refused` on every route. P4 may mark `allowed` only routes for acts in the "May" column of 04 section 3.2. The manifest, sponsor, agent-scope settings, scope-request and decision routes are never `allowed`, and the store paths behind them refuse the class whatever the table says. A break-glass principal is never a sponsor, a ceiling source, a requester or a decider. Every route this amendment adds for sponsors, agent-scope settings and scope requests is `agent: refused`, has no MCP tool and is excluded from the door's dispatch. The routes an agent uses for the member-like grants of item 7 are `agent: manifest`. A route missing either decision fails the build, pinned by `TestRouteTable`; it never defaults to `allowed`. This replaces the `denyAgent*` wrappers.
6. **Dual-identity audit** (03 section 5.0). An audit row of an agent's act names the agent as actor and also its sponsor. The row stores the sponsor as of the act, written in the act's transaction, on denials too. The audit export gains an optional `sponsor` field, which is additive.
7. **Member-like grants** ([03 section 5.4](../design/permissions-v2/03-design.md)). They give no moderation and no reach beyond a member.
   - **D-B5-1, how they are represented. Proposed**, for Nick's merge: three new manifest **capabilities**, `channels.create_owned`, `channels.join_public` and `directory.read`. They are manifest entries, not catalog permissions (decision 6 holds). A sponsor may delegate them within the ceiling, and each goes through scope re-approval (item 4). MCP tools for them are added only once the REST routes exist (ADR-001: REST first).
   - `channels.create_owned` (**Proposed**, with its parent D-B5-1): the agent may create a channel, public or private, only where a member may and its sponsor may: the member cell of `create_public_channels` (or `create_private_channels`) is on, and the sponsor holds the same permission now. It has read and post access to a channel it created only while it holds the capability within the ceiling; this writes no channel grant and raises no one's ceiling. Its row has `manages` and `can_decide` off: no ban, no message removal. It may add only agents that have the same sponsor, never a human and never another sponsor's agent. The creations count against the server's limits. (The design's first recommendation narrowed agents to public channels; Nick's rule is that agents are never a narrowed class, so private is proposed.)
   - `channels.join_public`: the agent may join and leave public channels. Reading and posting still need the channel grant, so joining alone gives nothing.
   - `directory.read`: the may-know view of the agent's sponsor, never more than the member cell allows.
   - **Channel managers may remove an agent that joined itself** (it is new, and narrows decision 3). An agent a person added stays unremovable by managers, as today.
   - Agents cannot open DMs (ADR-017), and pulling a human into a channel still needs a human manager.

### Consequences

- **Approval-path.** B5 touches scope re-approval, the sponsor pause in `permittedTx` and the deciding transaction. Implementation is labelled `approval-path`, ships the full request, notify, resolve, audit test (including a write that both widens and narrows, and a sponsor who loses a grant between request and decision), gets a `security-reviewer` pass, and is merged by Nick.
- **Additive schema.** A sponsor per agent, the membership `via` column, and new vocabulary values: no wire version bump.
- **Upgrade.** Existing agents are backfilled with a sponsor as item 1 says. Agents already over the ceiling are reassigned to the lowest-id enabled owner and the owners are notified; nothing is suspended by the upgrade itself.

  > **Amended 2026-12-28 (#3150).** This also qualifies item 1. With no eligible owner, the ceiling migration leaves the sponsor in place. Grants above that sponsor's ceiling are refused at use, and the migration writes no suspension rows. An agent left without an eligible sponsor is refused at use.

- **Owners gain a queue.** Each widening by someone other than an owner is a request in the agent-scope approval channel, and a server that names none cannot widen a manifest except through an owner or the host.
- **Pauses are visible.** A sponsor's demotion or disable pauses their agents and notifies the owners; this is intended, and re-enabling restores nothing.
- **Open until Nick merges:** D-B5-1 and D-B5-3. If he decides either differently, this text changes before it merges.
- Unchanged: the deployment invariant, the closed list of the 2026-12-15 amendment for posting agents, agent identity by manifest and capabilities (ADR-000 D10), and the rule that an agent holds no role, mark, manager grant or `can_decide`.
