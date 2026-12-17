# 3. Identity, sessions and permissions

Part of [multi-community-instances.md](../multi-community-instances.md). Everything here is
proposed; nothing is implemented.

## 3.1 Trust boundaries

| Boundary | Protects | Does not protect |
| --- | --- | --- |
| **Host** | Nothing. The host can read every database, file, key and memory page. | Communities from a malicious or compromised host. This is stated to every community owner (§3.9). |
| **Instance** (one process, one origin) | One trust domain. Accounts and sessions are valid only here. No bearer is accepted by any other instance (#2989 "no cross-origin credential reuse"; sign-in-friction §3). | Communities from a bug in the shared process or identity layer. |
| **Community** | Content, membership, roles, permissions, settings, audit, files and media rooms. One community's owner, operators and agents get nothing in another. | A member's own choice to show the same name or avatar in two communities. |
| **Channel / DM / net** | Today's audiences, unchanged (ADR-013, ADR-017, ADR-005). | — |

App-level isolation means the software never lets a principal of one community read,
write, observe or infer another community's data. The host's ultimate control is a separate
matter, and isolation does not limit it. Neither does any setting.

## 3.2 Roles

| Role | Lives in | Holds | Never holds |
| --- | --- | --- | --- |
| **Host operator** | the OS | everything on disk | — (outside the app) |
| **Instance admin** | `instance.db` | create, suspend, delete and transfer communities; quotas; instance settings (sign-up, MFA policy, LiveKit, push); list accounts and disable an account instance-wide; instance audit; break-glass (§3.8) | any community's content, members, settings or approvals, unless also a member there; acting as a member |
| **Community owner** | community DB (`owner` mark, today's semantics) | everything ADR-010/014 gives an owner, inside that community | anything instance-level; any other community |
| **Community operator** | community DB (`role = operator`) | the operator cells of that community's permissions document | as above |
| **Member** | community DB | the member cells | as above |
| **Channel manager** | `channel_members.manages` | today's channel rights | as above |
| **AI agent** | account in `instance.db`; principal + manifest per community | its manifest in that community; AI-admin door actions there, approval-gated | instance admin; anything in a community whose owner did not admit it |
| **Instance-level agent** (later) | `instance.db` | instance admin door actions, approval-gated by an instance admin | community content |

**Owner protection** (ADR-010 D5) is evaluated per community: each community always keeps
a signed-in owner. An instance admin can **transfer** ownership only through break-glass
(§3.8) or with the outgoing owner's consent recorded in both audits. **Deleting** a community
needs the owner's request or an instance admin's break-glass, and a hold period (decision
D5 in the owner list).

## 3.3 Global versus per-community

| Item | Scope | Why |
| --- | --- | --- |
| Account username (sign-in name) | instance, unique | sign-in. It is shown only to its holder and to instance admins. |
| Member name | per community, unique in it, defaults to the username | today's `principals.name`. A member may pick different names, so communities cannot correlate them. |
| Avatar | per community. The client offers "use my account avatar" when joining | today's `principal_avatars`. No cross-community oracle. |
| Profile and bio | per community (Permissions V2 B6 profiles come later) | as above |
| Password, TOTP, recovery codes, recovery email | instance (account) | one person, one secret |
| Sessions and credentials | instance (humans). Community-bound for agents, act-as, hooks and setup | §3.5 |
| Presence | per community. It is reported only to that community's audiences | today's sessions table, read per cell |
| DMs and DM calls | **per community** in phase 1 (ADR-017 unchanged inside it). Instance-wide DMs are an owner decision (D8) | contact rules (`shared_channel`, directory) are community concepts. A global DM would reveal shared membership |
| Friends | none today. Instance-level later, if ever | — |
| Blocks | per community at first. An instance-level "block everywhere" is optional later | a block set in one community must not reveal the person's presence in another |
| Bans | channel bans and community removal per community. Instance-wide account disable by an instance admin | — |
| Notifications preferences | per community and channel. Device-level mute is instance-wide | — |
| Moderation reports | per community. Reports about the instance go to instance admins | — |

## 3.4 Authentication flow

1. **Sign-in is at the instance:** `POST /v1/login` (unchanged route) with username,
   password and TOTP as policy says. It mints an **instance-audience** credential. Kept
   sign-ins, idle and hard limits, step-up, `auth_generation` and recovery all work exactly
   as in ADR-009/012/018. They move from the community DB to `instance.db` with no change in
   rules.
2. **Each request names its community** in the path. The router resolves the account, then
   the account's link to a principal in that community. No link gives the same 404 as a
   community that does not exist.
3. **`GET /v1/me/communities`** (instance level) lists only the account's own communities.
   It is the only enumeration.
4. **Old clients and root paths** reach only the default community (§6.4).

## 3.5 Credentials: audience binding

New `credentials.audience` column in `instance.db`: `instance` or a community id.

| Credential | Audience | Notes |
| --- | --- | --- |
| Human session (browser, desktop, phone, CLI) | instance | resolves to the account. A community is chosen per request |
| Agent credential | **one community** | a shared agent holds one per community. A leak exposes one community. MCP is served at `/c/<slug>/mcp`, with root `/mcp` = the default community |
| Act-as (ADR-010 `act_as_members`) | the issuing community | the subset rule (`act_as_subset.go`) stays per community |
| Webhook (hook) tokens | the community | unchanged otherwise |
| Setup, sign-in-link, reset and recovery links | instance (account-level) or community (member links) by purpose | invite codes are community-bound through the instance invite index (§6.5) |
| WS tickets | the community they were minted for | the ticket store is per cell |

Rules (all fail closed):
- A community-bound token under another community's path answers like an unknown token.
- No credential is valid on another instance. Tokens keep the `conch_` format, and
  `instance.db` is the only resolver.
- Revocation:
  - `auth_generation` is per account and ends every session on every community at once.
  - Removing a member ends that account's community-bound credentials in that community,
    and the router refuses its instance sessions there from the next request. Live
    sockets are closed by the cell.
  - A step-up proof is bound to the credential, as today. Decision D14 is whether a proof
    covers one community or all.

## 3.6 MFA, recovery, deletion

- **MFA policy:** the instance sets the floor, today's `CONCHD_OPERATOR_TOTP`. A community
  can require more for *its* operators and owners: TOTP even where the instance allows
  password-only. It can never require less.
  - An account that is an operator in any requiring community must enrol before it can use
    operator authority there. Its member authority in other communities is not affected.
- **#2989's gates are not weakened:**
  - Operators still use kept sign-ins only with TOTP and protected storage (ADR-012
    amendment).
  - Step-up routes are unchanged.
  - Nothing leaves the instance.
- **Recovery** (ADR-018) is account-level. The recovery request goes to the instance admins'
  notification topic, not to any community's. Operators of a community can only issue
  member-level reset links for accounts whose only memberships are in communities where
  they hold `act_as_members`.
  - **An account in several communities can be reset only by an instance admin or by
    itself.** Otherwise the operator of community A could take over the account's identity
    in B. This is the single most important new rule.
- **Deletion and departure:**
  - Leaving a community removes the link. The community principal is disabled per today's
    rules, and history stays attributed by name.
  - Deleting an account removes every link and disables every principal, and the account
    row is tombstoned.
  - A community can export its own records of the account. No community learns of the
    account's other memberships.

## 3.7 Trust matrix (principal × operation)

Legend:
- ✔ allowed
- ◐ allowed with a condition, shown as a footnote letter
- ✖ refused, with the same answer as for a non-existent object
- — not applicable

Communities A and B. The subject is in A unless the column says otherwise.

| Operation | Host op | Instance admin (not a member) | Owner of A | Operator of A | Member of A | Member of A and B | Agent in A | Agent in A and B | Anyone, about B (not a member of B) |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Read A's public channels | ✔ disk | ✖ | ✔ | ✔ | ✔ joined/listed | ✔ | ◐ manifest | ◐ A-credential only | ✖ |
| Read A's private channel | ✔ disk | ✖ | ◐ ADR-013 | ◐ ADR-013 | ◐ member | ◐ member | ◐ manifest | ◐ A-credential | ✖ |
| Post to A | — | ✖ | ✔ | ✔ | ✔ | ✔ under the A path | ◐ | ◐ | ✖ |
| See A's member directory | ✔ disk | ✖ (count only, §8 quota view) | ✔ | ✔ | ◐ `see_member_directory` in A | ◐ in A only | ◐ | ◐ | ✖ |
| Learn that an account is also in B | ✔ disk | ✔ (instance account view) | ✖ | ✖ | ✖ | self only | ✖ | self only | ✖ |
| Create a community | — | ✔ | ◐ a | ◐ a | ◐ a | ◐ a | ✖ | ✖ | — |
| Delete / suspend A | ✔ disk | ◐ b | ◐ request (b) | ✖ | ✖ | ✖ | ✖ | ✖ | — |
| Change A's permissions or settings | — | ✖ | ✔ | ◐ cells | ✖ | ✖ | ◐ door (gated) | ◐ A only | ✖ |
| Invite to A | — | ✖ | ✔ | ✔ | ◐ `make_member_links` | ◐ | ◐ door | ◐ | ✖ |
| Remove or ban in A | — | ✖ (instance disable only) | ✔ | ✔ | ✖ | ✖ | ◐ door | ◐ | ✖ |
| Decide an approval in A | — | ✖ | ◐ `can_decide` | ◐ | ◐ | ◐ in A only | ✖ (ADR-001) | ✖ | ✖ |
| Read A's audit | ✔ disk | ✖ (instance audit only) | ✔ | ◐ `read_audit_log` | ✖ | ✖ | ✖ | ✖ | ✖ |
| Download A's file | ✔ disk | ✖ | ◐ audience | ◐ | ◐ | ◐ | ◐ | ◐ | ✖ |
| Join A's voice | — | ✖ | ✔ | ✔ | ◐ `use_voice` | ◐ | ◐ A4 | ◐ | ✖ |
| Act as a member of A | — | ✖ | ◐ ADR-010 | ◐ | ✖ | ✖ | ✖ | ✖ | ✖ |
| Reset an account's password | — | ✔ | ◐ c | ◐ c | ✖ | self | ✖ | ✖ | ✖ |
| Export or restore A | ✔ | ◐ d | ◐ export (d) | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ |
| Break-glass into A | ✔ | ◐ e | — | — | — | — | ✖ | ✖ | — |
| Disable an account instance-wide | ✔ | ✔ audited | ✖ | ✖ | ✖ | ✖ | ✖ | ✖ | — |

Footnotes:
- a. Instance setting `community_creation`: `admins` (the default) or `accounts`. D6.
- b. Owner request plus a hold period, or an instance admin's break-glass. Both audits get a
  row and owners are notified.
- c. Only for an account whose every membership is in communities where the actor holds
  `act_as_members` (§3.6).
- d. Owners export their own community (content they can already see, plus the community
  audit). Restore is an instance-admin operation on that community only.
- e. §3.8.

## 3.8 Break-glass

An instance admin may need to act in a community: the last owner is gone, there is abuse,
or there is a legal request. Break-glass:
- grants the admin a time-limited owner principal in that community (for example 1 hour);
- requires fresh MFA and a stated reason;
- writes a row to both the instance and the community audit;
- notifies every remaining owner and operator in that community;
- shows a banner on the community's admin pages until it expires.

It never runs silently, and it cannot be done through MCP in phase 1. The host operator
can always bypass the app. That is stated, not hidden.

## 3.9 What each community owner is told

The community settings page carries one plain statement:
- "This community is hosted by <instance>. Its administrators cannot read your content
  through Conch. They can suspend, export, restore or delete the community, and the people
  who run the machine can read everything stored on it."
- This matches community-model §13.8: the setting promises no isolation from the host.
