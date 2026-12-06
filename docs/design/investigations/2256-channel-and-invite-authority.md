# #2256 Channel creation and member invite authority

The current Group defaults explain how an ordinary member can create public and
private channels and issue server member links on an invite-only server. Those
are three independent permissions. The Go reproduction refused member writes
as each permission was removed, using the same credential throughout. An
invite posted in chat can be a newly issued link or a copy, and any channel
names in its preview can describe existing landing or default channels (#2118). Code
and local reproduction establish what is possible. The dispatcher is checking
the deployed version, effective settings and audit history separately.

## Channel creation

ADR-013 made channel creation a member action. ADR-014 put the two visibilities
behind independent catalog cells (#1012), backed by the transactional store
permission document (#1013). [ADR-013 decision 2](../../adr/ADR-013-one-community-model.md#decision),
[ADR-014](../../adr/ADR-014-fixed-roles-configurable-permissions.md#decision)

| Entry point | Checks and effects |
| --- | --- |
| `POST /v1/channels`, `visibility: public` | A signed-in human community member. `CreateChannelV1` starts an `IMMEDIATE` write transaction and calls `channelCreatorStandingTx`, which re-reads membership and current `create_public_channels` before any name lookup or insert. Missing authority returns `403 permission_denied` naming the permission. [Route](../../../internal/server/routes.go#L51-L55), [handler](../../../internal/server/channels.go#L76-L143), [transaction](../../../internal/server/store/members.go#L254-L282), [standing check](../../../internal/server/store/members.go#L312-L336) |
| `POST /v1/channels`, `visibility: private` | Same transaction with `create_private_channels`. `manage_channels` bypasses the daily creation and collision-attempt limits. The visibility-specific permission is still required. Success writes the channel and the creator's sole membership with `manages` and `can_decide`, plus `channel_created`, `member_added` and `member_manage_granted` in the same transaction. [Permission selection and write](../../../internal/server/store/members.go#L235-L282), [creator membership](../../../internal/server/store/members.go#L185-L202) |
| `POST /v0/channels` | Legacy private-only route used by `conch admin channel create`. The route checks `manage_channels` and `CreateChannelAs` rechecks it for the audit actor before inserting under the write lock. Ordinary members cannot hold `manage_channels`, even when both v1 creation cells are on, and receive `403 forbidden`. A human creator becomes the sole member with `can_decide` and without the v1 manager grant. [Route](../../../internal/server/routes.go#L51), [handler](../../../internal/server/channels.go#L17-L64), [transaction](../../../internal/server/store/members.go#L122-L177) |
| `create_channel` via the REST admin door or its MCP front | Dispatches to the legacy route. A granted agent needs `admin.act` and `manage_channels`. The action can run directly or require approval under its manifest. The transaction rechecks the grant through the internal dispatch context. The agent remains the audit actor. With the fix in this investigation, the new private channel starts with no memberships; a human at the door is its first member, as on the route. [Catalog](../../../internal/server/admin_actions.go#L207), [dispatch](../../../internal/server/admin_dispatch.go#L127-L162), [agent design](../ai-administrators.md#L187) |
| `POST /v0/channels` and `POST /v1/channels` with `--auth off` | Explicit server mode bypasses the auth guard and supplies the `system` actor with no principal. The write transaction allows that actor. The legacy route makes a private channel and v1 uses the requested visibility. Both produce an unowned channel. `conchd serve` defaults to required authentication. [Auth guard](../../../internal/server/auth.go#L381), [v1 branch](../../../internal/server/channels.go#L99-L105), [system actor](../../../internal/server/store/permissions.go#L389-L403), [serve default](../../../cmd/conchd/main.go#L929-L931) |

`PUT /v1/channels/{id}/settings` changes the visibility or default status of an
existing channel under `manage_channels`. Self-join adds a membership to an
existing public channel. Either can change what people see in the directory.
The local `conchd ai-admin create` setup command can provision an unowned
private approval channel as a host operation. Those are separate from member
channel creation. [Routes](../../../internal/server/routes.go#L55-L66),
[host command](../../../cmd/conchd/ai_admin.go#L519)

### Enforcement defect reproduced and fixed

The legacy handler passed every authenticated caller's ID as `creatorID`.
Internal dispatch inherits the agent's identity, so the legacy transaction
inserted a membership for the agent with `can_decide=1`, contrary to the admin
action contract. Both direct and approved dispatch reproduced the extra row
and its `member_added` audit. The handler no longer makes an agent a member when the admin door dispatches
its action. A human at the door acts for themself and is still the first
member, as on the route; `channel_created` still names the actual actor.
The agent's existing `can_decide` rows decide nothing: deciding and quorum
count human principals only (`store/approvals.go`).
This applies to new writes. Existing channels and memberships can be reviewed
with audit data before any cleanup is considered. The approval-gated test
exercises request, notification, human decision, execution and audit. The
change needs the repository's security review before merge.
[Handler at `channels.go:35`](../../../internal/server/channels.go#L35-L43),
[membership write at `members.go:177`](../../../internal/server/store/members.go#L174-L197),
[admin action contract at `ai-administrators.md:187`](../ai-administrators.md#L187)

## Member links and joining policy

The live link authorization work in #1016 uses the same permission document.
The v2 member-link work in #985 applies it to issuance and to the maker's
standing at redemption. [ADR-014 route and redemption design](../admin-roles.md#L356-L380),
[v2 member-link tests](../../../internal/server/invites_v2_test.go#L19)

| Operation | Checks and effects |
| --- | --- |
| Create with `POST /v2/invites` | `CreateMemberLink` checks the invite-pause switch and re-reads the maker and permission document inside an `IMMEDIATE` transaction. Ordinary members need both their role cell `make_member_links` and their stored `may_invite` flag on. Either refusal returns `403 invite_not_allowed` naming `make_member_links` on a valid request. Operators use their own role cell and bypass the individual brake. Owners hold every cell. `manage_members` bypasses the allowance and permits an explicit `never_expires` request. `manage_channels` is required to name landing channels. A server-configured default expiry of zero also allows a link with no expiry. The code is returned once, and the transaction stores its hash, link metadata and `invite_created`. [Handler](../../../internal/server/invites_v2.go#L59-L115), [transaction](../../../internal/server/store/invites_v2.go#L162-L305), [maker authority](../../../internal/server/store/invites.go#L232-L252), [brake](../../../internal/server/store/permissions.go#L488-L506) |
| Create as an agent | Direct agent calls are refused. An owner can grant `make_member_links` through a manifest. `create_member_link` dispatches to the same transaction with tighter use and expiry bounds. Naming landing channels requires approval and `manage_channels`. A plain link runs directly unless the owner's manifest configuration requires approval. [Route caller check](../../../internal/server/invites.go#L94-L109), [admin catalog](../../../internal/server/admin_actions.go#L218), [admin design](../ai-administrators.md#L203) |
| Legacy creation with `POST /v1/invites` | The handler returns `409 invite_kind_retired` to eligible callers before decoding the body or writing anything. Existing legacy personal links keep their `make_member_links` standing check. Legacy open links follow the maker's `manage_members` standing. [Retired handler](../../../internal/server/invites.go#L111-L119), [maker standing](../../../internal/server/store/invites.go#L294-L315) |
| List, copy, post or close | `GET /v2/invites` and its v1 counterpart list the caller's links or all links with `manage_members`. Lists contain metadata only. `DELETE /v1/invites/{id}` lets authorized makers and administrators close links. The Copy button copies the URL already displayed after creation, and pasting a saved URL is an ordinary chat action. Neither action creates an invite or records an invite-creation event. Someone who already has a URL can share it after a permission change. Its current usability is decided at preview and redemption. [List handler](../../../internal/server/invites_v2.go#L119-L153), [close transaction](../../../internal/server/store/invites.go#L1017-L1069), [copy button logic](../../../web/src/InvitePanel.tsx#L323-L355) |
| Preview with `POST /v2/invites/preview` or legacy v1 preview | Anonymous, rate-limited and read-only. A code holder can see the maker and the effective channels the link would land them in. Expired, exhausted, closed and permission-suspended links get `404 invite_invalid`. Existing default and landing channels are resolved when the link is used. [Preview](../../../internal/server/store/invites_v2.go#L399-L442), [validity and channel checks](../../../internal/server/store/invites.go#L484-L515) |
| Redeem with `POST /v2/invites/redeem` | A code holder submits a name and password over secure transport. There is no separate human admission step for a valid member link. After a preflight, the store checks pause, link state and current maker authority again inside the write transaction. It spends a use, creates the account and password, and adds memberships to the existing effective default or landing channels. A plain member link can also admit someone to the server with zero default channels. Legacy account invites can redeem through v2 and use their remaining grants plus default channels. `POST /v1/invites/redeem` returns `409 password_required`, and guest redemption is disabled. [v2 handler](../../../internal/server/invites.go#L341-L421), [write transaction](../../../internal/server/store/invites.go#L871-L988), [v1 handler](../../../internal/server/invites.go#L309-L324), [guest handler](../../../internal/server/join.go#L268) |
| Join from the bare address | `GET /v1/join` describes the front door. With `open_signup` off, `POST /v1/join/account` refuses with `403 joining_closed`, while eligible holders can still make and redeem member links. With open sign-up on, bare-address registration needs an eligible default channel and address joining must be unpaused. The write rechecks that policy in its transaction. The address-joining pause and the invite pause are separate. [Front door](../../../internal/server/join.go#L219-L248), [address policy](../../../internal/server/store/guest_policy.go#L180-L217), [account transaction](../../../internal/server/store/guest_policy.go#L902-L981) |

Removing `make_member_links` from a role suspends outstanding member links and
legacy personal links for makers who lose effective authority. A reusable link
can work again when authority returns, provided its expiry, use limit and other
checks still permit it. Setting a member's `may_invite` to false via
`PUT /v1/principals/{id}/invite-permission` requires `manage_members` and closes
their outstanding member and legacy personal links with
`reason=permission_revoked`. This applies even when the role cell already
suspended them. Restoring the brake leaves those closed links closed.
[Member-link standing](../../../internal/server/store/invites.go#L294-L315),
[individual brake write](../../../internal/server/store/invites.go#L1422-L1490)

**Audit gap.** `auditLinkSuspensionsTx` selects only `kind='personal'` for
`invite_suspended` and `invite_resumed`. Current v2 member links are stored as
`kind='open', link='member'`, so role-permission changes take effect at preview
and redemption without those per-link events. Use `permissions_changed` and the
maker's recorded role and brake history when reconstructing those intervals.
The v2 list also has no suspension field, so web and CLI may label these links
unused or open while redemption is suspended. A follow-up can include
`link='member'` in the audit selector alongside legacy personal links and pin
that with a v2 test. Exposing per-link suspension in the list is a separate
client and wire decision.
[Audit query at `permissions.go:1051`](../../../internal/server/store/permissions.go#L1051-L1056),
[v2 insert at `invites_v2.go:258`](../../../internal/server/store/invites_v2.go#L258-L261),
[web status](../../../web/src/InvitePanel.tsx#L100-L107),
[CLI status](../../../internal/cli/admin_invite.go#L204-L214)

For the alpha timeline, correlate `channel_created` and `member_added` with
channel IDs and audit actors. Check `invite_created` for link issuance,
`invite_redeemed` for admission, and `invite_closed`,
`invite_permission_changed`, permission revisions and role changes for
standing. A chat post alone cannot establish who issued the link. The live
server's version, settings, effective permissions and audit actors remain to
be established from the dispatcher's read-only evidence.

## Defaults, presets and migration

| Role or member preset | Create public | Create private | Make member links |
| --- | --- | --- | --- |
| Member with fresh defaults or Group | On | On | On if `may_invite` is on |
| Member with Personal | Off | Off | Off regardless of `may_invite` |
| Operator with fresh defaults | On | On | On regardless of `may_invite` |
| Owner | On | On | On regardless of `may_invite` |

Group also enables member directory, voice, screen share and camera. Personal
keeps voice, share and camera and turns off the member directory. A preset
patches only the member column once. The reported preset is computed from the
current values, so a matching label by itself says nothing about who chose
those settings. ADR-014 fixes the roles and requires owners ≥ operators ≥
members for configurable role cells. Owners can edit both columns. An operator
with `change_server_settings` can edit member cells and grant only permissions
they hold. `manage_channels` and `manage_members` are fixed off for ordinary
members. [ADR-014 decisions 1–5](../../adr/ADR-014-fixed-roles-configurable-permissions.md#decision),
[schema policy](../../../pkg/schema/permission.go#L171-L198),
[presets](../../../pkg/schema/permission.go#L263-L274),
[preset matching](../../../internal/server/store/permissions.go#L659-L696)

- **Fresh server.** Migration 39 creates the permissions tables. An empty
  database gets no permission rows and reads revision 1. Missing cells use the
  compiled defaults, so all three member cells are on. The fresh joining policy
  is invite-only with a seven-day default member-link expiry. Members admitted
  by link or open sign-up get stored `may_invite=1`. A principal created
  directly through the legacy admin principal route leaves the flag at its
  database default of zero. `whoami.may_invite` is the effective answer after
  combining it with role authority. [Defaults and initialization](../../../internal/server/store/permissions.go#L968-L1014),
  [joining defaults](../../../pkg/schema/guest.go#L612-L623),
  [redeemed accounts](../../../internal/server/store/invites.go#L914-L941),
  [address accounts](../../../internal/server/store/guest_policy.go#L957-L960),
  [principal insert](../../../internal/server/store/queries.go#L327-L329),
  [SQL flag default](../../../internal/server/store/store.go#L647)
- **Upgrade.** Migration 39 translates a pre-existing `hide_members` setting
  to `see_member_directory`, writes revision 1 and records
  `permissions_initialized`. It seeds none of the three cells in this issue.
  Migration 40 converts the previous open channels into public defaults and
  preserves other channels as private with their memberships. It turns on
  `may_invite` for the migrated member population, keeps the surviving invites
  as legacy links, derives `open_signup` from the previous account/both modes,
  and initializes the member-link expiry. The Group-style defaults still
  resolve from absent permission rows. [Migration declarations](../../../internal/server/store/store.go#L1072-L1108),
  [community migration](../../../internal/server/store/community.go#L111-L234)

## Clients and stale sessions

| Client | Channel creation | Member links |
| --- | --- | --- |
| Web | The sidebar and first-run flow use `whoami.permissions`. The form chooses the one permitted visibility automatically, offers a choice with both, and is absent with neither. The admin Channels settings form currently gates on `manage_channels` alone and offers both visibilities to a restricted operator. The server still checks each visibility. The owner-only Add AI Admin wizard can also provision a private approval channel through v1. [Sidebar and first run](../../../web/src/App.tsx#L2081-L2141), [form](../../../web/src/CreateChannel.tsx#L73-L75), [admin channels](../../../web/src/admin/ChannelsSection.tsx#L643-L662), [wizard](../../../web/src/admin/AddAIAdmin.tsx#L198-L203) | The invite panel uses effective `whoami.may_invite` plus its own refresh, hides creation when it loses authority and clears the displayed URL. Makers can still inspect or close their links. The selected-channel entry point opens the same server member-link form. It sends no landing channel override and explains that new members start in the defaults. [Entry points](../../../web/src/App.tsx#L2065-L2079), [panel gate](../../../web/src/InvitePanel.tsx#L185-L211), [request](../../../web/src/InvitePanel.tsx#L306-L323), [form copy](../../../web/src/InvitePanel.tsx#L461-L513) |
| Electron desktop | Uses the same web renderer and `POST /v1/channels` through the desktop request bridge. [Renderer build](../../../desktop/README.md#L137-L139), [operation](../../../web/src/platform/operations.ts#L439), [bridge](../../../web/src/platform/desktop/http.ts#L232-L260) | Same UI and server checks. The secret-returning `createMemberLink` bridge forwards the server reply once for display and copy. [Main IPC](../../../desktop/main/ipc.ts#L662-L663) |
| TUI | The directory always advertises `n` and lets the user toggle public/private. It refreshes `whoami` on the permissions signal, but its creation prompt currently has no visibility permission gates. It sends v1 and displays the server's refusal. [Directory keys](../../../internal/cli/tui/directory.go#L219-L225), [form submission](../../../internal/cli/tui/directory.go#L260-L303), [refresh](../../../internal/cli/tui/model.go#L854-L860) | There is no member-link creation or copy control in the TUI. |
| CLI | `conch channels create [--private]` uses v1. `conch admin channel create` uses v0. Both send to the server without a client authorization preflight. [V1 command](../../../internal/cli/channels.go#L119-L129), [legacy command](../../../internal/cli/admin.go#L369-L378) | `conch admin invite create` uses v2 and prints the URL once. The command group name does not impose an operator-only rule. It relies on the API's current authority checks. `conch join` redeems an invite into an account. [Creation command](../../../internal/cli/admin_invite.go#L147-L186), [client route](../../../internal/cli/client_channels.go#L129-L136), [command entry](../../../internal/cli/command.go#L85-L89) |

Web and desktop's `canDo` treats an owner as authorized and uses an operator
fallback when talking to an older server that omits `permissions`.
[Capability helper](../../../web/src/admin/permissions.ts#L13-L20)

The bearer identifies a principal. The same credential works after permission
edits. A committed role-cell change broadcasts
`conch.permissions_changed.v1` to human events sessions. A changed invite brake
signals the target only. The web and desktop re-read `whoami` when they receive
the signal or establish the events subscription, and the TUI refreshes its
stored view on the signal. A cached response or missed signal can leave a
control visible. The write transaction still decides against current principal
and permission rows. A fresh `whoami` returns effective permissions and the
matrix revision. The individual brake can change the effective list without
bumping that matrix revision. [Role-cell signal](../../../internal/server/permissions.go#L245),
[brake signal](../../../internal/server/invites.go#L723-L729),
[web refresh](../../../web/src/App.tsx#L670-L689),
[subscription refresh](../../../web/src/agents/useAgents.ts#L445-L448),
[whoami](../../../internal/server/auth.go#L675-L704)

The Go cases extend the API side of the existing #1668 browser scenario. The
matrix tests exercise both granted, each denied independently, and both denied,
with a normal member's original credential and an authorized operator for
comparison. Denials leave channel and membership counts and successful-creation
audit rows unchanged. The legacy test removes `manage_channels` after the route
guard and before the write. The invite cases compare role cell and individual
brake combinations with `whoami`, check denied writes leave no link or creation
audit row, and prove a current member link suspends, resumes and stays closed
once braked on an invite-only server. [Go channel tests](../../../internal/server/channels_v1_test.go),
[Go invite tests](../../../internal/server/permissions_suspension_test.go),
[existing browser coverage](../../../web/e2e/39-permissions.spec.ts#L204)

## Restricted defaults proposal

1. For the owner's server, keep Open sign-up off in Joining and set the Members
   column off for Create public channels, Create private channels and Make member
   links in Roles and permissions. The CLI equivalents are
   `conch admin join set --open-signup off` and
   `conch admin permissions set --members off <permission>` for each of the
   three cells. Editing just these cells keeps the server's directory policy.
   Verify with permissions show and a member permission preview. Review the
   operator column and any agent manifest grants as well. An authorized
   administrator can inventory outstanding links with `conch admin invite list`
   (optionally `--created-by <id>`), inspect joiners, and permanently revoke a
   selected link with `conch admin invite close <id>`. An `open` list label can
   include permission-suspended links. Turning the Members cell off need not
   close anyone's links. Keep existing links and memberships until the owner
   decides which, if any, to revoke. [CLI controls](../../../internal/cli/command.go#L169-L188)
2. For new servers, propose starting with those three member cells off and
   keeping open sign-up off. Preserve Personal as a separate privacy choice and
   keep Group as a deliberate opt-in with a preview that names the creation and
   admission powers it restores. Show “Who can make invite links” beside the
   separate open sign-up control, and explain that suspended links can resume
   when role authority returns. Match web-admin and TUI creation affordances
   to each visibility cell. The CLI should continue to report the API refusal.
3. Ask Nick to sign off on an ADR-013/014 amendment before changing any preset
   or default. The existing ADRs intentionally allowed and preserved these
   freedoms, set fixed roles and guarantee that a per-person brake can only
   reduce authority. With today's model, an admin can opt the **member role**
   into each action. `may_invite` can then narrow invitations within that role,
   but it cannot grant one member an exception while the role cell is off.
   There is no per-member channel creation grant. If delegation must be to
   selected people, design a narrowly scoped grant or delegation role under a
   separate ADR. Promoting a person to operator can give them unrelated
   authority. Retain transactional checks and creator/manager and owner
   protections in any approved design. [ADR-013](../../adr/ADR-013-one-community-model.md),
   [ADR-014](../../adr/ADR-014-fixed-roles-configurable-permissions.md)
4. Preserve existing servers' effective behavior on upgrade. Before falling
   back to new defaults, materialize the old values of the three missing member
   cells for existing databases, leaving stored values intact. A preset match
   or missing row is insufficient evidence that the administrator never chose
   the old behavior. Distinguish fresh databases from upgrades using the
   schema version at open, before applying pending migrations. Audit the
   migration or initialization, and provide a deliberate
   opt-in to restrict an existing server. Preview affected makers and links.
   Keep open-sign-up settings, individual brakes, channels, memberships and
   link records intact through the upgrade. If an admin later applies the
   restricted policy, use normal suspension semantics. Cover fresh and
   upgraded databases, implicit defaults, explicit overrides, outstanding
   links, prospective grants, and retry or restart behavior in migration and
   isolation tests. ADR-014 A5 (#1017) supplies the restricted-operator and
   Personal preset isolation framework. [Isolation preset phase](../../../e2e/isolation/preset.go),
   [ADR-014 migration rule](../../adr/ADR-014-fixed-roles-configurable-permissions.md#L149)
