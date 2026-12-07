# Permissions v2 — competitor research (issue #2271, epic #2265)

- **Status:** Research input, not a decision. Recommendations in section 6 are for the epic's design document and for Nick's sign-off where they touch an ADR.
- **Updated 2026-12-06:** the verdict column of section 6 now records what has shipped and what Nick decided on 2026-12-06 (03-design.md, "Decisions (2026-12-06)"). The research itself (sections 1-5) was not redone.
- **Accessed:** 2026-12-01 (every URL below was read or searched on this date).
- **Scope:** Discord, Slack, Mattermost, TeamSpeak, Zulip, Mumble, Matrix/Element.
- **Conch baseline:** [ADR-013](../../adr/ADR-013-one-community-model.md), [ADR-014](../../adr/ADR-014-fixed-roles-configurable-permissions.md), [admin-roles.md](../admin-roles.md), [permission-preview.md](../permission-preview.md), [ai-administrators.md](../ai-administrators.md).

## 1. Sources and method

**Prior research reused.** The repo holds no competitor survey. The only comparisons are one-line rejections in ADR-014 ("Alternatives considered": Discord-style custom roles, person-level allow/deny grants) and ADR-013's "Discord-like" model statement. Permission preview was motivated by Discord's role preview ([permission-preview.md](../permission-preview.md) line 10). This document does not repeat those; it supplies the evidence they lacked.

**Method.** Official help centers and developer docs were fetched or searched. A claim is cited with the URL it came from. Three limits apply, and the text flags them where they bite:

1. **Discord's help center (`support.discord.com`) answered HTTP 403 to automated fetches.** Discord claims rest on the developer docs (fetched in full) and on search-engine excerpts of help-center pages. Excerpts are marked "(search excerpt)".
2. **Some tools summarise pages.** A summariser read each fetched page; where it said a page did not state something, this document says "not stated" rather than guessing.
3. **Gaps.** Where no official source was reachable, the cell says **not verified**. A few items are marked **from memory, verify** where the author knows the behaviour but could not reach a page. Do not build on those without checking.

**Edition and plan notes are inline.** Hosted-vs-self-hosted matters here because Conch is self-hosted only: Slack and Discord have no self-hosted edition at all, which is why their admin features are plan- or server-shaped rather than operator-shaped.

Primary sources:

| Product | Main sources |
| --- | --- |
| Discord | [Permissions (developer docs)](https://docs.discord.com/developers/topics/permissions), [Audit log (developer docs)](https://docs.discord.com/developers/resources/audit-log), [Community invites](https://docs.discord.com/developers/communities/guides/community-invites), [View as Role FAQ (search excerpt)](https://support.discord.com/hc/en-us/articles/360055709773), [Permissions FAQ (search excerpt)](https://support.discord.com/hc/articles/206029707) |
| Slack | [Permissions by role](https://slack.com/help/articles/201314026-Permissions-by-role-in-Slack), [Require admin approval for invitations](https://slack.com/help/articles/115004854783), [Adjust channel management permissions](https://slack.com/help/articles/115004988303), [Channel posting permissions](https://slack.com/help/articles/4409225141907), [Manage app approval](https://slack.com/help/articles/222386767), [Audit logs](https://slack.com/help/articles/360000394286) |
| Mattermost | [Advanced permissions](https://docs.mattermost.com/administration-guide/onboard/advanced-permissions.html), [Roles](https://docs.mattermost.com/end-user-guide/collaborate/learn-about-roles.html), [Plans](https://docs.mattermost.com/product-overview/plans.html), [Logging and audit](https://docs.mattermost.com/administration-guide/manage/logging.html), [Bot accounts](https://developers.mattermost.com/integrate/reference/bot-accounts), [User management settings](https://docs.mattermost.com/administration-guide/configure/user-management-configuration-settings) |
| TeamSpeak | [Support: Server Admin cannot access everything (403 to fetch; title and search excerpt only)](https://support.teamspeak.com/hc/en-us/articles/360002713018), [Community: how the permission system works](https://community.teamspeak.com/t/why-are-permissions-so-unnecessary-confusing-how-does-the-system-work/63916), [TS6 server docs (third-party mirror)](https://www.mintlify.com/teamspeak/teamspeak6-server/advanced/permissions) |
| Zulip | [User roles](https://zulip.com/help/user-roles), [Restrict account creation](https://zulip.com/help/restrict-account-creation), [Channel permissions](https://zulip.com/help/channel-permissions), [Who can create channels](https://zulip.com/help/configure-who-can-create-channels), [User groups](https://zulip.com/help/manage-user-groups), [Bots overview](https://zulip.com/help/bots-overview), [Moderation requests](https://www.zulip.com/help/enable-moderation-requests) |
| Mumble | [ACL documentation](https://www.mumble.info/documentation/administration/acl) |
| Matrix / Element | [Client-Server API (power levels, join rules)](https://spec.matrix.org/latest/client-server-api/), [Application Service API](https://spec.matrix.org/latest/application-service-api/), [Synapse config](https://element-hq.github.io/synapse/latest/usage/configuration/config_documentation.html), [Synapse registration tokens](https://element-hq.github.io/synapse/latest/usage/administration/admin_api/registration_tokens.html), [Element room settings](https://ems-docs.element.io/books/element-support/page/managing-a-room-room-settings/export/html) |

## 2. Per-product summary

### 2.1 Discord

- **Model.** One *server* (a guild) per community, no self-hosting, no multi-tenant admin above the server. The owner holds everything. Everyone else holds the union of their **roles**, any number per person, each a bag of permission flags ([permission algorithm](https://docs.discord.com/developers/topics/permissions)). Every member has the implicit `@everyone` role, which is the default role and the base of the computation.
- **Hierarchy.** Roles are ordered by position; a member or bot's rank is its highest role. A holder can grant or edit only roles *below* its own highest role, and may grant only permissions it holds. Kick, ban and nickname changes work only on users whose highest role is lower. "Otherwise, permissions ignore role hierarchy" ([developer docs](https://docs.discord.com/developers/topics/permissions)). `Administrator` grants everything and bypasses channel overwrites (same page).
- **Channel overrides.** Per channel or category, per role or member, each flag is allow, deny or neutral. Computation: base from `@everyone` plus roles; then `@everyone` overwrite (remove denies, add allows); then the *combined* role overwrites (all denies removed, then all allows added); then the member overwrite ([same page](https://docs.discord.com/developers/topics/permissions)). So a deny on one role loses to an allow on another role of the same person, and a member overwrite beats both. Channels may sync to their category (search excerpt of the [permissions FAQ](https://support.discord.com/hc/articles/206029707); not fetched).
- **Invites.** `Create Instant Invite` is a role flag, so who may invite is a role decision ([permissions page](https://docs.discord.com/developers/topics/permissions)). Viewing and deleting invites needs `Manage Server` (search excerpt, [Discord moderation course](https://discord.com/moderation/1500000176222-201:-Permissions-on-Discord)). Role-granting invites need `Create Instant Invite` plus `Manage Roles` and persist after the invite expires ([community invites](https://docs.discord.com/developers/communities/guides/community-invites)). Admission approval (applications, rules screening) was **not verified**: no reachable page.
- **Channel creation.** `Manage Channels` creates, edits and deletes channels; there is no "create but not edit" split (search excerpt, same moderation course page). It requires 2FA for owners when server-wide 2FA is on ([permissions page](https://docs.discord.com/developers/topics/permissions)).
- **Voice.** Per-channel flags `Connect`, `Speak`, `Stream`, `Mute Members`, `Move Members`, `Priority Speaker` ([permissions page](https://docs.discord.com/developers/topics/permissions)).
- **Bots.** A bot is a member with its own managed role: roles carry `managed`, `bot_id` and `integration_id` fields ([permissions page](https://docs.discord.com/developers/topics/permissions)). A bot's reach is that role plus overwrites, and the role-position rule applies to it. Vendors' guides say a bot must sit above the roles it adjusts (search excerpt, [Uncanny Automator](https://automatorplugin.com/knowledge-base/troubleshooting-discord-permissions/)). Testing with a bot is by test servers; no per-bot preview was found.
- **Audit log.** View needs `View Audit Log` ([developer docs](https://docs.discord.com/developers/resources/audit-log)). Retention is **not verified**: third-party pages disagree (45 vs 90 days) and no official page was reachable.
- **Preview.** "View Server as Role": owner and Administrators only; select one or several roles; a top bar shows the combined view; voice restrictions such as suppress or priority speaker are not reflected because they are user-level, not role-level ([View as Role FAQ, search excerpt](https://support.discord.com/hc/en-us/articles/360055709773)).

### 2.2 Slack

- **Model.** A workspace (and, on Enterprise Grid, an organisation of workspaces). Fixed account types: Primary Owner, Owner, Admin, Member, and guest types (single-channel, multi-channel); **custom roles are Enterprise-only and only the Org Primary Owner creates them** ([permissions by role](https://slack.com/help/articles/201314026-Permissions-by-role-in-Slack)). The Primary Owner alone transfers ownership or deletes the workspace (same page).
- **Delegation.** On Business+ the Primary Owner may let owners and admins use a channel-management dashboard (create, archive); the org-level setting overrides the workspace one ([channel management permissions](https://slack.com/help/articles/115004988303), search excerpt).
- **Overrides.** No per-channel allow/deny matrix. A channel has posting permissions (who may post; others get read-only) on Business+ and Enterprise only ([posting permissions](https://slack.com/help/articles/4409225141907), search excerpt). Public vs private is the main isolation switch.
- **Invites.** Default: members, not guests, may invite. An admin may require approval; requests go to all admins or to a channel; owners and admins always approve guest requests; available on all plans ([require admin approval](https://slack.com/help/articles/115004854783), search excerpt). Enterprise can automate approvals through an app (same page and [docs.slack.dev](https://docs.slack.dev/admins/managing-invite-requests)).
- **Channel creation.** Members may create public and private channels by default; owners can remove that ([permissions by role](https://slack.com/help/articles/201314026-Permissions-by-role-in-Slack)).
- **Bots.** Apps have bot users with scopes granted at install; a bot token is tied to the app, not a person (search excerpt, [token types](https://api.slack.com/authentication/token-types)). Members may install apps unless an owner turns on app approval; owners review, and the approval is of the *scopes*; a scope change can force a re-request ([app approval](https://slack.com/help/articles/222386767), search excerpt).
- **Audit.** Audit logs are **Enterprise only**, viewed by Org Owners or the Audit Logs Admin role, kept at most two years as of 2026-04-30 ([audit logs](https://slack.com/help/articles/360000394286)). Actions by Slackbot on a user's behalf show `acting_agent: Slackbot` (same page): the one case in this survey where an automated actor is recorded distinctly from the human.
- **Preview.** Not found.
- **Voice.** Huddles/calls permissions were not researched.

### 2.3 Mattermost

- **Model.** System, team and channel scopes. System admin, team admin, channel admin (given to whoever creates the channel), member, guest ([roles](https://docs.mattermost.com/end-user-guide/collaborate/learn-about-roles.html)). Permissions come from a **System Scheme**, optionally replaced per team by a **Team Override Scheme** ([advanced permissions](https://docs.mattermost.com/administration-guide/onboard/advanced-permissions.html)).
- **Edition.** Advanced permissions page lists Entry, Professional, Enterprise and Enterprise Advanced; **team override schemes are Entry and Enterprise Advanced only** (same page). The plans page does not list audit logs as a feature ([plans](https://docs.mattermost.com/product-overview/plans.html)); the logging page says audit logging is Enterprise only and experimental/beta, and moved menus at v10.11 ([logging](https://docs.mattermost.com/administration-guide/manage/logging.html), search excerpt).
- **Channel creation and invites.** "Create Channels" and "Add Team Members" are scheme checkboxes; the docs' example removes channel creation from members for one team so only team admins create ([advanced permissions](https://docs.mattermost.com/administration-guide/onboard/advanced-permissions.html)). Guests: by default only system admins invite guests; guests count as seats ([user management settings](https://docs.mattermost.com/administration-guide/configure/user-management-configuration-settings), search excerpt).
- **Moderation.** Channel moderation (read-only channels, restrict mentions and reactions) is under "advanced access controls" ([plans](https://docs.mattermost.com/product-overview/plans.html)).
- **Bots.** Bot accounts are created in the System Console; each is tied to an owner and is **disabled when the owner is deactivated (setting on by default)**; not on a team by default; permission comes from roles, with `post:all` as an optional extra; bots cannot create bots ([user management settings](https://docs.mattermost.com/administration-guide/configure/user-management-configuration-settings) and [bot accounts](https://developers.mattermost.com/integrate/reference/bot-accounts), both search excerpts).
- **Preview.** Not found.

### 2.4 TeamSpeak

- **Model.** Two group types: **server groups** and **channel groups**, plus per-client and per-channel permissions. Evaluation is tiered: server groups, client, channel, channel groups, channel-and-client; the highest value wins, and a **skip** flag on a server-group or client permission stops lower tiers overriding it ([community explanation](https://community.teamspeak.com/t/why-are-permissions-so-unnecessary-confusing-how-does-the-system-work/63916), search excerpt). A TeamSpeak community reply says TS6 did not change the system (same search).
- **Power values.** Many actions compare an integer *power* held with a *needed power* on the target (kick power vs needed kick power); `i_group_member_add_power` against `i_group_needed_member_add_power` governs who may add whom to a group. Community advice: a channel group must not out-rank the server group it can add people to, or its members can promote themselves ([community, search excerpt](https://community.teamspeak.com/t/low-groups-can-grant-themself-other-groups/22721)). This is hierarchy by number, not by order.
- **Admission.** Privilege keys (tokens) mint a group membership; the first start of a TS6 server prints a ServerAdmin key ([community thread, search excerpt](https://community.teamspeak.com/t/lost-admin-on-self-hosted-server-how-to-generate-a-new-privilege-key/4926/3)).
- **Pitfall evidence.** Even the Server Admin group can lack query permissions ([community](https://community.teamspeak.com/t/how-to-get-server-query-permissions-server-admin-group-does-not-have-all-query-permissions/61075)); an official article exists on "Server Admin cannot access everything" ([support](https://support.teamspeak.com/hc/en-us/articles/360002713018), fetch refused).
- **Voice (from memory, verify).** Talk power: a channel needs talk power N, a client has talk power M; moderated channels use this to mute newcomers. Not confirmed from a fetched page.
- **Bots.** ServerQuery clients are first-class connections with their own groups, hidden from the normal client view (search excerpt, [TS6 mirror](https://www.mintlify.com/teamspeak/teamspeak6-server/server-query/overview)).

### 2.5 Zulip

- **Model.** Roles: owner, administrator, moderator (member plus organisation-configured extras), member (default), guest; new members may have reduced rights for a configurable waiting period ([user roles](https://zulip.com/help/user-roles)).
- **Delegation by group.** Most permissions are granted to **any combination of roles, user groups and individual users**; groups nest, and a subgroup's members count in the parent ([user groups](https://zulip.com/help/manage-user-groups)). This is the most flexible but still ceiling-bounded design in the survey: web-public channel creation can go only to moderators and administrators ([channel creation](https://zulip.com/help/configure-who-can-create-channels)).
- **Channels.** Public, private with shared history, private with protected history, web-public. Separate settings for who can post, subscribe, subscribe others, unsubscribe others, administer ([channel permissions](https://zulip.com/help/channel-permissions)). Org and channel admins can change a private channel's posting settings without seeing its content (same page).
- **Invites.** Invitation-only by default; owners choose who may send invitations (roles, groups, users) and who may create reusable links, separately; email-domain restrictions ([restrict account creation](https://zulip.com/help/restrict-account-creation)). No signup approval was found on that page.
- **Moderation.** Users report messages to a private moderation channel if one is configured ([moderation requests](https://www.zulip.com/help/enable-moderation-requests)).
- **Bots.** "A special kind of user, with limited permissions." Generic, incoming-webhook and outgoing-webhook types; by default anyone except guests may create one; a bot posts wherever its owner may; guidance is to pick the most limited type ([bots overview](https://zulip.com/help/bots-overview)).
- **Audit and preview.** Neither documented on the pages read; **not verified**.

### 2.6 Mumble

- **Model.** A tree of channels. Permissions are **ACL rules** on a channel, each naming a user or group and allowing or denying flags; channels inherit groups and rules from their parents by default; Root defines an inheritable `admin` group; rules are "evaluated from top to bottom" and a later rule may override an earlier allow or deny ([Mumble ACL docs](https://www.mumble.info/documentation/administration/acl)).
- **Meta groups** (`@all`, `@in`, `@out`, `@~sub`) derive from user state; `~` and `!` modify scope and negation (same page). The idiom "deny text to `@all`, allow to `@in`" restricts a channel to occupants (same page).
- **Admin.** A `SuperUser` account with a password in the log bootstraps the server; giving `admin` Write ACL on Root grants full rights (same page).
- **Testing.** Extra client instances (`-m`, `-n`) to test ACLs as another user (same page): a manual substitute for preview.
- **Not covered by that page:** the permission list, channel creation, registration. From memory, verify: Mumble has Make Channel, Make Temporary Channel, Speak, Whisper, Move, Kick, Ban and Register flags. No audit log or bot model was found; third-party clients and Mumble's server RPC are outside what was read.

### 2.7 Matrix / Element

- **Model.** Per **room**, not per server: `m.room.power_levels` maps users to integers, with thresholds for actions. Sample/default values: `ban` 50, `kick` 50, `redact` 50, `invite` 0 (50 in the spec's sample), `state_default` 50, `users_default` 0, `events_default` 0 ([spec](https://spec.matrix.org/latest/client-server-api/)). Element's labels: Default (0), Moderator (50), Admin (100), plus custom numbers ([Element room settings](https://ems-docs.element.io/books/element-support/page/managing-a-room-room-settings/export/html), search excerpt). Only admins change roles, and cannot demote other admins ([same](https://ems-docs.element.io/books/element-support/page/managing-a-room-room-settings/export/html)). The rule that nobody may grant above their own level is in the room-version auth rules; **not confirmed from a fetched page**.
- **No server roles.** There is a server admin concept (Synapse admin API), but it is outside the room model. Room creation limits are rate limits (`rc_room_creation`) and server config rather than a role flag; `block_non_admin_invites` restricts invites to local server admins ([Synapse config](https://element-hq.github.io/synapse/latest/usage/configuration/config_documentation.html)).
- **Admission.** Join rules: public, invite, **knock** (request an invite, which may be granted or denied), **restricted** (join if you meet an allow condition, such as membership of another room), knock_restricted ([spec](https://spec.matrix.org/latest/client-server-api/)). Account registration can require a **registration token** with use count and expiry ([Synapse](https://element-hq.github.io/synapse/latest/usage/administration/admin_api/registration_tokens.html)).
- **Bots.** Appservices register **namespaces** of user IDs, aliases and room IDs as regexes; an `exclusive` flag reserves them from humans; non-exclusive ones augment rooms ([appservice spec, search excerpt](https://spec.matrix.org/latest/application-service-api/)). Ordinary bots are plain users with a power level.
- **Audit and preview.** Synapse stores last-seen IPs for a bounded time (`user_ips_max_age` 28d), redaction retention, and rate limits ([Synapse config](https://element-hq.github.io/synapse/latest/usage/configuration/config_documentation.html)); no admin audit log was found. An admin can read a room's power-levels state through the admin API (Element guide, search excerpt). No view-as.

## 3. Comparison matrix

"nv" = not verified (no reachable official page). "FM" = from memory, verify. Sources are in section 2 and are not repeated per cell except where new.

| Dimension | Discord | Slack | Mattermost | TeamSpeak | Zulip | Mumble | Matrix / Element |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Role / group model | Many custom roles per person; `@everyone` base | Fixed account types; custom roles Enterprise only | Fixed roles at system, team, channel; schemes | Server groups and channel groups, plus per-client | Fixed roles plus nested user groups | Groups per channel subtree plus meta groups | Per-room integer power level; no server role |
| Hierarchy / delegation | Role position; act only below own; grant only what you hold | Primary Owner above Owners; org overrides workspace | Team admin inside a team; system admin above | Numeric power vs needed power | Owner above admin; admin cannot make owners | Whoever has Write ACL | You cannot exceed own level (spec auth rules; nv here); admins cannot demote admins |
| Overrides / inheritance | Channel and category overwrites; allow, deny, neutral; combined across roles | Few: private flag, posting permission (Business+) | Team override scheme (Entry, Ent. Adv.); channel post/reaction limits | Five tiers; highest wins; skip flag | Per-channel who-can settings | Top-down ordered rules; parent inherited; `~` and `!` | Per-room only; events can have own thresholds |
| Deny semantics | Deny is per role; another role's allow beats it; member overwrite wins; Administrator bypasses | No deny | No deny, uncheck a scheme box | Negative values and negate exist (FM); skip protects an allow | No deny, grant only | Explicit deny rules; later rule wins | No deny, threshold only |
| Default roles | `@everyone` | Member | All Members, Guests (if on) | Guest, Normal, Server Admin groups | Member (with new-member period) | `@all`; `admin` on Root | Default 0 |
| Invite-only vs who invites | Role flag `Create Instant Invite`; manage via `Manage Server` | Members invite by default; optional admin approval | "Add Team Members" scheme box; guests admin-only | Privilege keys mint group membership | Invitation-only default; invite and link makers set separately | Not in what was read | Join rule invite/knock/restricted; `invite` level per room; registration tokens |
| Invitation approval | nv | Yes, all plans | nv | no | not found | no | knock is a request |
| Channel creation rights | `Manage Channels` (create implies edit and delete) | Members by default; restrictable | `Create Channels` scheme box; creator becomes channel admin | Channel create permissions (FM) | Per-privacy-type who-can setting | Make Channel flag (FM) | Any user, rate-limited; server config |
| Moderation | Kick, ban, timeout by hierarchy (kick/ban rule confirmed; timeout nv) | Admin tools; posting restrictions on Business+ | Channel moderation (Entry and up) | Kick and ban power; talk power | Moderator role; report to moderation channel | Kick, Ban flags (FM) | Kick/ban/redact at 50 |
| Voice and media | Connect, Speak, Stream, Mute, Move, Priority Speaker | not researched | Calls self-hosted (plans page) | Talk power (FM) | nv | Speak, Whisper (FM) | not researched |
| Bots and integrations | Managed role per bot; same hierarchy | Bot token tied to the app; scopes; owner approval | Bot accounts; owner-bound; `post:all` optional | Query clients with own groups | Bot is a limited user; types; inherits owner's sending reach | none found | Plain users or appservices with namespaces |
| Bots first-class members | Yes (member with managed role) | Yes (bot user) | Yes, but team membership separate | Yes (query client) | Yes | no | Yes |
| Testing with bots | Test server; no preview | Sandbox workspaces (FM) | nv | nv | nv | n/a | nv |
| Admin visibility | Server settings; invites list needs Manage Server | Admin console | System Console | Server admin client | Settings; groups' Permissions tab | ACL tab (italics = inherited) | Room settings; Synapse admin API |
| Audit log | `View Audit Log`; retention nv | Enterprise only; 2 years | Enterprise only, experimental | Server log (FM) | nv | none found | None found; IPs 28d |
| Permission preview | "View Server as Role" (admin; role-only, not user-level) | none found | none found | none found | Role Permissions tab only | extra clients (`-m`, `-n`) | none |

## 4. Scenarios

### 4.1 Private friends server (owner plus 10 friends; nobody else creates channels or invites)

| Product | How it is done | Cost / catch |
| --- | --- | --- |
| Discord | Remove `Create Instant Invite` and `Manage Channels` from `@everyone`; owner holds everything ([permissions](https://docs.discord.com/developers/topics/permissions)) | Defaults let members invite; every new bot is another role to audit |
| Slack | Owner removes channel creation from members; admin approval for invitations ([permissions by role](https://slack.com/help/articles/201314026-Permissions-by-role-in-Slack), [approval](https://slack.com/help/articles/115004854783)) | Free-plan limits make this a poor fit (nv); no self-hosting |
| Mattermost | Team Override Scheme removing "Create Channels" and "Add Team Members" ([advanced permissions](https://docs.mattermost.com/administration-guide/onboard/advanced-permissions.html)) | Override scheme limited to Entry and Enterprise Advanced; heavy for ten people |
| TeamSpeak | Give Normal group no channel-create or group-add power; hand out privilege keys | Easy to misconfigure ([community](https://community.teamspeak.com/t/low-groups-can-grant-themself-other-groups/22721)) |
| Zulip | Invitation-only (default); restrict invitations and channel creation to admins ([restrict](https://zulip.com/help/restrict-account-creation), [channels](https://zulip.com/help/configure-who-can-create-channels)) | Clean: three settings |
| Mumble | Deny Make Channel to `@all`; registration by server password; admin group holds Write ACL ([ACL](https://www.mumble.info/documentation/administration/acl)) | Requires ACL literacy |
| Matrix | Invite-only join rule; server `block_non_admin_invites`; low `invite` level ([Synapse](https://element-hq.github.io/synapse/latest/usage/configuration/config_documentation.html), [spec](https://spec.matrix.org/latest/client-server-api/)) | Per-room, so each new room needs the same care |

Conch today: the **Personal server** preset ([ADR-014](../../adr/ADR-014-fixed-roles-configurable-permissions.md) decision 5) turns off channel creation, member links and the directory in one click. This is closer to Zulip's three switches than to any role-editing flow, and better than Discord's default.

### 4.2 Gaming community (hundreds of members; moderators; event channels made by trusted members)

| Product | How it is done | Cost / catch |
| --- | --- | --- |
| Discord | A "Trusted" role with `Manage Channels`, moderator roles above members, category overwrites for events | The common pattern, and the common failure: `Manage Channels` also edits and deletes any channel; override stacking (section 5) |
| Slack | Poor fit: owner-gated channel creation on Business+; no trusted-member tier below admin without custom roles (Enterprise) | Plan cost |
| Mattermost | Team admins create channels; moderation controls for read-only announcements | Trusted-member tier is a team admin, a broader right |
| TeamSpeak | Server groups per rank with power values; channel groups for event channels | The classic gaming model; powerful, confusing |
| Zulip | Channel-creation permission granted to a *user group* "Event organisers" ([groups](https://zulip.com/help/manage-user-groups)) | Closest to "trusted members create events" without handing out admin |
| Mumble | Temporary-channel flag for trusted group (FM) | Voice only |
| Matrix | Space or room with Moderator at 50; server-level creation limits blunt | No server-wide "event organiser" |

### 4.3 Small workplace (teams, private channels, guests, bots)

| Product | How it is done |
| --- | --- |
| Discord | Possible, poorly fitted: no guest type, no teams |
| Slack | Native fit: teams as workspaces or channels, guests (single- and multi-channel), app approval by owners ([guests table](https://slack.com/help/articles/201314026-Permissions-by-role-in-Slack), [app approval](https://slack.com/help/articles/222386767)); plan-gated audit and custom roles |
| Mattermost | Native fit: teams, private channels, guests, bot accounts bound to an owner ([roles](https://docs.mattermost.com/end-user-guide/collaborate/learn-about-roles.html)); advanced pieces need paid plans; self-hostable |
| TeamSpeak | Voice-first; not a workplace chat model |
| Zulip | Native fit: groups, guests, bot types; self-hostable ([roles](https://zulip.com/help/user-roles)) |
| Mumble | Voice only |
| Matrix | Fits through spaces and per-room power levels; guests exist as join rules; admin views are thin |

## 5. Strengths, tradeoffs and pitfalls

1. **Discord override stacking is the standard confusion.** A person holds many roles; the computation combines denies and allows across roles *before* the member overwrite, and the category, channel and member layers each add rules ([algorithm](https://docs.discord.com/developers/topics/permissions)). Consequences the algorithm implies: a deny on one role is silently defeated by an allow on another; `Administrator` bypasses every overwrite, so a "locked" channel is not locked to admins or bots with it. Discord answered the confusion with a role preview, itself limited ([View as Role](https://support.discord.com/hc/en-us/articles/360055709773), search excerpt: voice restrictions not reflected). Conch's refusal of custom roles and person-level grants (ADR-014) avoids this class entirely.
2. **A missing "create but not manage" split.** Discord's `Manage Channels` bundles create, edit and delete. Zulip, Slack and Mattermost make channel *creation* a separate switch from *administering others' channels*. Conch's `create_public_channels` / `create_private_channels` vs `manage_channels` already has the split.
3. **Power numbers are easy to get wrong.** TeamSpeak's `i_group_member_add_power` and Matrix's integer levels invite self-promotion mistakes; the TeamSpeak community warns of exactly this ([source](https://community.teamspeak.com/t/low-groups-can-grant-themself-other-groups/22721)). Fixed named roles do not have this failure.
4. **Order-sensitive rule lists (Mumble) are only safe for specialists.** Top-down evaluation with later rules overriding earlier ones is easy to explain and hard to audit ([ACL docs](https://www.mumble.info/documentation/administration/acl)). Mumble does supply one useful thing: inherited rules are shown in italics, which is a cheap visibility aid.
5. **Per-room permissions (Matrix) fragment.** With no server-level role, every room restates its rules; server config fills the gaps (`block_non_admin_invites`). A community of many rooms drifts.
6. **Plan gating hides the useful bits.** Slack's audit and custom roles, and Mattermost's team schemes and audit log, are paid-tier features. A self-hosted Conch does not need to copy that; ADR-014 puts `read_audit_log` behind a permission, not a plan.
7. **Bot ownership lifecycles are a good idea.** Mattermost disables a bot when its owner is deactivated, on by default ([user management settings](https://docs.mattermost.com/administration-guide/configure/user-management-configuration-settings), search excerpt). Zulip makes a bot's reach the owner's reach, so a bot never exceeds its creator ([bots overview](https://zulip.com/help/bots-overview)). Slack has app approval of the *scopes* at install time ([approval](https://slack.com/help/articles/222386767), search excerpt) and distinguishes automation in its audit log. None of the seven puts a *human approval gate on each admin action by a bot*; that is Conch's own (ADR-014 amendment 2026-11-05).
8. **Invitation approval exists mainly in Slack.** It is a single checkbox with a destination channel ([require admin approval](https://slack.com/help/articles/115004854783), search excerpt). Matrix's knock is the protocol-level version. Conch's approval machinery is richer than either.
9. **Previews are rare and partial.** Only Discord ships role preview, restricted to administrators and to roles. Mumble's `-m`/`-n` extra instances is a workaround. Conch's [permission-preview.md](../permission-preview.md) already goes further (view as a member, not as a role).

## 6. Recommendations for Conch

Conch keeps three fixed roles, a closed catalog of permissions (eleven in ADR-014, twelve on `main` since `use_camera`), brakes that only take away, and presets (ADR-014). Nothing below reopens that. Each line is a proposal for the epic's design; items that would change an ADR need Nick.

| # | Capability | Verdict | Rationale |
| --- | --- | --- | --- |
| 1 | Keep fixed roles with a closed permission catalog; no custom roles, no per-person grants or denies | **Adopt (keep)** | Discord's stacking (section 5.1) and TeamSpeak's power numbers (5.3) are the confusion users report; fixed roles let one matrix be the truth. Evidence supports ADR-014's rejection. |
| 2 | Delegate a *named capability* to a *named group of people* without making them an operator (Zulip's "event organisers" group for channel creation; section 4.2) | **Defer, design as the main v2 question** | This is the one hole fixed roles leave: "this one member may also create channels" has no answer (ADR-014 consequences). A small closed set of *capability groups* (not roles) could fill it without allow/deny stacking. Needs an ADR amendment; propose in the epic, do not build before Nick decides. |
| 3 | Brakes only take away; people never hold a grant above their role | **Adopt (keep)** | Matches Discord's and Zulip's rule that you cannot grant what you lack, and avoids the "combined allow beats deny" trap. |
| 4 | Split channel *creation* from channel *administration* | **Adopt (keep)** | Already in the catalog; Discord's bundled `Manage Channels` is the counter-example. |
| 5 | Invite-approval queue: members request, an authorised person approves, with the audit chain | **Adopt** (phase B2; mainly for restricted servers, since Nick decided on 2026-12-06 that members can invite by default) | Slack ships it on all plans ([approval](https://slack.com/help/articles/115004854783), search excerpt); Matrix knock is the protocol analogue. Conch already has the approval object, so a "member link request" is a new approval kind, not a new mechanism. Approval-path: needs the end-to-end test. |
| 6 | Registration tokens with use counts and expiry (Synapse) | **Adopt (already similar)** | Conch's member links have expiry and use limits; keep, and show "who brought whom" as it does. |
| 7 | Bot ownership bound to a human; disable on owner removal (Mattermost) | **Adopt** (phase B5) | Agents are first-class but must not outlive their sponsor silently. Fits the manifest and grant model; cheap. |
| 8 | A bot never exceeds its owner's reach (Zulip) | **Adopt** (act-as part shipped in #2286; sponsor ceiling phase B5) | Agent-grantable permissions are already a subset of the catalog (ADR-014 amendment). State the "no more than the grantor" rule explicitly for agents too. |
| 9 | Record automation distinctly in the audit log (Slack `acting_agent`) | **Adopt** | Agents acting on a human's behalf should show both identities. Already partly true; make it a schema field if it is not. |
| 10 | Scope approval at install time for agents (Slack approves the scopes; changes force re-approval) | **Adopt** | A manifest change that adds a permission should re-raise approval. Matches Conch's "human at the gate". |
| 11 | Effective-permissions preview and "view as" (Discord role preview, but at member level) | **Adopt (already designed)** | permission-preview.md goes beyond Discord, whose preview omits user-level voice state. Include agents as a previewable principal, and show brakes in the answer. |
| 12 | Show inherited vs overridden state in the console (Mumble italics) | **Adopt (small)** | Cheap visibility aid: mark a cell that differs from the preset, and a person with a brake. |
| 13 | Per-channel allow/deny overwrites and category inheritance | **Reject** | The cause of Discord's stacking confusion. Conch's isolation model (private channels with explicit membership) already answers "who sees what". |
| 14 | Numeric power levels (Matrix, TeamSpeak) | **Reject** | Easy to mis-set; fixed roles give the same ordering with names. |
| 15 | Ordered ACL rule lists (Mumble) | **Reject** | Auditing is hard; unnecessary for the target servers. |
| 16 | Plan-gated admin features (Slack, Mattermost) | **Reject** | Conch is self-hosted and single-tenant; gating audit behind a plan contradicts the product. `read_audit_log` stays a permission. |
| 17 | Per-channel posting permissions (read-only announcements; Slack Business+, Mattermost, Zulip) | **Shipped** as announcement channels (#2363, #2427): a channel setting `posting: everyone \| managers`, not an override matrix, as recommended | Useful for gaming and workplace scenarios; model as a channel setting (not an override matrix) after capability groups are decided. |
| 18 | Guest roles (Slack, Mattermost, Zulip) | **Defer** | ADR-014 already reserves a third column; guests were removed for now (#1005). Revisit with the workplace scenario. |
| 19 | Voice permission granularity beyond `use_voice` and `share_screen` (Discord Mute/Move/Priority; TeamSpeak talk power) | **Defer** (moderation). Separately, Nick decided on 2026-12-06 that agents join, talk and listen in voice under scoped grants (phase B4) | Moderation of live voice is real for gaming servers, but should arrive as a moderator capability, not a per-channel flag. Needs research on LiveKit's room permissions first. |
| 20 | Admin-only visibility vs member visibility of the matrix (Zulip permissions tab per role) | **Adopt (already O10)** | Members see their own effective list only; keep. |
| 21 | Temporary voice rooms created on demand (Mumble's Make Temporary Channel flag, FM; TeamSpeak temporary channels, FM; Discord "join to create" is done by third-party bots, FM) | **Adopt, as its own permission** (Nick, 2026-12-06; #2551; phase B3) | Mumble and TeamSpeak keep temporary-channel creation separate from permanent channel creation, which is the split #2551 asks for. Conch adds what neither documents in what was read: quotas, a lobby-scoped audience, and owner transfer under server policy. Not verified from fetched pages; the design does not rely on them. |

### The five that matter most

1. **Keep fixed roles and closed catalog; reject custom roles, overwrites, and power numbers** (rows 1, 13, 14, 15). The competitor evidence is that every flexible model produces a confusion class.
2. **Decide capability groups** for "this member may also create channels" (row 2). It is the one real gap, and Zulip shows a bounded way to fill it.
3. **Make invite requests an approval kind** (row 5), using the approval machinery that already exists.
4. **Bind agents to a human sponsor, cap them at the sponsor's reach, re-approve on scope change, and log both identities** (rows 7-10). Competitors do pieces of this; none do all of it.
5. **Ship effective-permissions preview for members and agents** (row 11), since only Discord offers any preview and it is partial.

## 7. Gaps to close before relying on this

- Discord help-center pages (retention, invites, applications, timeout) could not be fetched; verify in a browser before quoting.
- Slack huddle permissions, Matrix voice and Element Call, Zulip voice integrations, and Mattermost calls permissions were not researched.
- Matrix's "cannot grant above your own level" rule and the exact `invite` default (0 in the spec text; 50 in its sample event) are worth reading in the room-version auth rules.
- TeamSpeak and Mumble permission lists, and TeamSpeak talk power, are from memory.
- No competitor audit-log content was reachable for Zulip, Mumble or Matrix; "not found" means not found, not "absent".
