# Permissions v2, part 1: current-state authorization inventory and threat model

Issue #2270, epic #2265. Read-only study: no production change.

**Commit inspected:** `5a01e69f` (branch `issue-2265/principal`, 2026-12-01). Every `file:line` below is against that commit. Paths are relative to the repository root. "Route" lines are `internal/server/routes.go`; "auth" is `internal/server/auth.go`; "store/x" is `internal/server/store/x.go`.

**Re-checked 2026-12-06 against `main` at `d2b47f35`.** The body below is still the 2026-12-01 reading, and its line numbers aren't refreshed. Where a finding has since changed, the row carries a **[Shipped …]** or **[Changed …]** note, and §0 lists every change.

## 0. Status on 2026-12-06

| Item | Status on `d2b47f35` | Where |
| --- | --- | --- |
| **G03** act-as of a granted agent | **Closed.** Issuing, rotating or binding a hook for an agent needs the issuer to hold every permission in its manifest. The door honours only a self-made, owner-issued or host-issued credential, or one whose issuer still holds the grants. Widening `Permissions` revokes the credentials and hooks a non-owner issued. Migration 59 swept the existing ones once. | #2286 (`a77c0e7f`, `ceed6c34`); `TestActAsMintDoesNotEscalate`; isolation `actAsCannotEscalateRow` |
| Decision-time authority (03 §3.8, security review finding 1) | **Closed for approvals that gate an admin action.** The decider must hold the action's permission now. The requester can't decide unless they're an owner. An act-as credential decides only if its issuer could. A vote stops counting once its decider loses the permission. An unmapped action fails closed. A kept sign-in needs fresh proof. **Ordinary approvals are unchanged.** "Gated" means only "has an `admin_actions` row" (03 §3.9 generalizes this). | #2287 (`7c1a5f0a`, `c85f93f2`, `449c0d0a`), #2261 (`f1dc199b`); `store/approvals.go` `checkDeciderAuthorityTx`; `TestDecisionTimeAuthorityFullChain` |
| **G04** permission only at the route guard | **Closed.** Every `accessPermission` write re-reads its permission in the write transaction, and owner marks are read there. | #2306 (`cdf24e67`, `c90aadec`), #2316 (`4c92ec7e`); `TestEveryAuthorityRouteReadsItsPermissionInTx` |
| **G06** approval-channel deciders | **Closed for AI-admin approval channels.** A manifest write is refused (409 `decider_lacks_manage_members`) when a decider lacks `manage_members`. Combined with #2287, a plain `can_decide` holder decides no gated action anywhere. | #2307 (`a55eb427`, `407d7701`) |
| **G10** direct AI-admin actions that widen | **Pinned.** A build test classifies every direct action and pins `add_channel_member` and `export_audit`. A member link with landing channels is gated. | #2307 |
| Lifting a brake through the door (03 §3.5) | **Gated.** It is direct only when it applies a brake. | #2307; `TestAdminLiftedBrakeFullChain` |
| **G09** recent-auth bypass | **Partly addressed.** A kept sign-in needs fresh proof to decide a gated approval. Script credentials still pass the recent-auth gate. | #2261 |
| Announcement channels (02 row 17) | **Shipped.** `posting: everyone \| managers` on channel settings, set by `manage_channels`, and enforced on every post path. This adds a row to §4.2: posting in a `managers` channel needs manager standing. | #2363, #2427; `docs/design/announcement-channels.md` |
| G01, G02, G05, G07, G11, G13, G14, G15 | **Open.** 03-design §0 and §11 give the phase for each. G01 is accepted for open servers by Nick's decision of 2026-12-06 (D2). | n/a |
| §3.2 "new members are always created with `may_invite = 1`" | **Unchanged, and staying** (Nick, 2026-12-06, D2: no new-joiner lockdown). | `store/invites.go` |
| §7.3 "agents can't use voice" | **Unchanged on `main`.** Nick decided on 2026-12-06 (D3) that agents get voice like a person: 03-design §5.2, phase B4. | `voice.go`, `authz.go` `denyAgentVoice` |
| §6, the alpha incident | Nick decided on 2026-12-06 (D6) that **alpha is unchanged**. The R1 advice "apply Personal on alpha today" is withdrawn. | PR #2288 comment |

**Evidence labels.** Each claim carries one of:

| Label | Meaning |
| --- | --- |
| IMPL | Read in code on this commit and enforced by a code path. |
| CONF | Decided by host configuration (flag, environment), not by the API or the permissions document. |
| PLAN | Described in an ADR or design document only; no code path found. |
| UNVER | Read in code or documents, but not exercised or not pinned by a test; or I could not establish it. |
| NOT FOUND | I searched and found nothing. The search is named. |

Nothing here was run against a live server. Where I say "reachable", I mean "the code path exists as read"; it is not a demonstrated exploit.

---

## 1. Scope and method

### 1.1 Scope

Authorization for the Conch server (`conchd`) and its clients. Authorization means: who may do which action, to which object, decided where, and how long the decision stays true once made.

Covered: REST, the three WebSocket families, the per-person stream, MCP (`/mcp`), the admin-action door, the CLI/TUI as a client, the web client, the desktop client and its Rust voice helper, mobile, and media (LiveKit token minting and removal).

Not covered: authentication strength (password, TOTP, sign-in links) beyond where it gates an authorization decision; cryptography of tokens at rest; host compromise (anyone with the database file or the host shell is above every role here; see 5.1).

### 1.2 Method

1. Read `CLAUDE.md`, ADR-013, ADR-014, ADR-017, `docs/design/admin-roles.md`, `docs/design/permission-preview.md`, `docs/design/ai-administrators.md` (sections cited), then **ignored their claims where code differs**. Where a document says X and the code says Y, the code wins and the difference is a finding.
2. Walked the route table `internal/server/routes.go:15-540` entry by entry, classified each by access class (`auth.go:58-96`) and wrapper (`membersOnly`, `humansOnly*`, `.needs`, `.asPreviewable`, `recentAuthRoutes`, `selfMadeCredentialRoutes`).
3. Read the guard (`auth.go:387-540`), the authentication middleware (`auth.go:310-380`), the credential resolver (`store/resolve.go:93-162`), the permission evaluator (`store/permissions.go:227-420`), the agent scope (`authz.go`), MCP authentication (`mcp_auth.go:590-661`), the admin door (`admin_actions.go`, `admin_dispatch.go`), voice and call token minting (`voice.go`, `private_call_media.go`, `livekit/token.go`), and the store transactions that mutate authority (`store/members.go`, `store/invites*.go`, `store/credentials.go`, `store/roles.go`, `store/manifests.go`, `store/disable.go`).
4. Listed the existing tests that pin each behaviour (`internal/server/*_test.go`, `internal/server/store/*_test.go`, `e2e/isolation/`, `web/e2e/`) by name, from `grep` of `func Test` and the spec file names. I did not run them. "Existing test" in the register means a test whose name and header comment say it covers the behaviour; I did not verify that each assertion would fail if the code were wrong.
5. For clients, read only the capability-gating code and documents: `web/src/admin/permissions.ts`, `web/src/App.tsx`, `internal/cli/tui/members.go`, `desktop/README.md`. Clients decide what to show; I looked for any place a client decides what is allowed.

### 1.3 Sibling files

`02-competitors.md` (research) and `03-design.md` (the design) sit beside this file. Neither was read for this inventory, which describes code only.

---

## 2. Actors and credential kinds

### 2.1 Actors

| Actor | What it is in code | Where defined | Holds permissions? |
| --- | --- | --- | --- |
| **Owner** | A human principal with `role = operator` and `owner = 1`. | `store/queries.go:87` (`IsOwner`) | Every permission, always; no brake applies (`store/permissions.go:244-246`, `store/permissions.go:432-435`). Has no column in the permissions document (`pkg/schema/permission.go:218-223`). |
| **Operator** | Human, `role = operator`, no owner mark. All operators share one column (the operator cell of each permission); there is no per-operator permission. | `pkg/schema/permission.go:218-228`, `store/permissions.go:246-258` | The operator column. Default on: rows 1-9 and 12; off: `change_server_settings`, `read_audit_log` (`permission.go:150-166`). |
| **Member** | Human, `role = member`. | same | The member column; default = Group preset. |
| **Channel manager** | A member or operator whose `channel_members.manages = 1` in one channel. Not a role; a per-channel grant. | `auth.go:485-540`, `store/members.go:368-432` | Holds no permission by being a manager; has channel-scoped rights only (3.3). |
| **Guest** | A principal with a `guest_visits` row (active or ended). | `store/queries.go:111-118` | Nothing: `principalHolds` returns false for any guest target (`store/permissions.go:241-243`). |
| **Agent (ungranted)** | `kind = agent`. No role, no permission. Rights = manifest capabilities x per-channel grants x channel membership. | `authz.go:14-31`, `pkg/schema/agent_manifest.go:463-496` | Nothing, outside the admin door (`store/permissions.go:289-310`). |
| **AI administrator** | An agent whose manifest lists `Permissions` (owner-written) and an `Admin` block. | `pkg/schema/agent_manifest.go:482-491`, `store/manifests.go:100-112` | The listed agent-grantable permissions, **only in a request the admin door dispatched** (`WithAdminDispatch`, `store/permissions.go:289-310`). |
| **Act-as holder** | Not a principal kind. Whoever holds a credential or hook an operator issued for someone else (`credentials.issued_by`, `hooks.issued_by`) or a sign-in link someone else made. Acts with the target's rights. | `store/credentials.go:181-228`, `store/hooks.go:110-147`, `store/sign_in_links.go:191-215` | The target's. |
| **Anonymous** | No credential, on `accessExempt` routes only. | `auth.go:90-93`, routes (17 exempt, listed in 5.1 TB2) | None. |

Agents are not roles. The wire keeps `role` as `operator` or `member` plus the owner mark (`permission.go:218-223`).

### 2.2 Credential and token kinds

| Kind | Issued by | Authorizes | Lifetime and revocation | Source |
| --- | --- | --- | --- | --- |
| **Bearer credential, full scope** | Sign-in, invite redemption, sign-in link, `POST /v1/principals/{id}/credentials` (act-as), device link | Everything its principal may do. Role, owner mark, disabled state and `auth_generation` are read from the database **on every request**, not stored in the token. | Optional expiry; renewable credentials move expiry on use; idle-bounded ones (browser sessions) expire on disuse; revoked by id, by `revoke-all`, by disable, by owner-mark change. | `store/resolve.go:115-162` |
| **Bearer credential, setup scope** | Operator setup token redemption | Only `setupScopeRoutes` (5 routes) | Ends on skip / enrolment / expiry. | `routes.go:465-476`, `auth.go:354` |
| **Setup, TOTP-only variant** | Same | 4 routes | Same. | `routes.go:478-485`, `auth.go:361` |
| **Self-made vs issued** | `credentials.self_made`, `issued_by` | Provenance only: DM and call routes refuse a credential made by another (`selfMadeCredentialRoutes`). | n/a | `auth.go:398-400`, `provenance.go:154-190`, ADR-017 D7 |
| **Script credential** (non-session) | Any credential with no renew/idle bound | Same as principal. **Passes the recent-auth gate** (`!cred.Session`). | Until expiry/revoke. | `operator_auth.go:507-515` |
| **WebSocket ticket** | `POST /v1/ws-tickets` | Names one credential once; then identical checks to a bearer. Accepted only on routes with `acceptsTicket`. | `schema.WSTicketLifetimeSeconds`, single use, in memory. | `tickets.go:1-60`, `auth.go:318-331` |
| **Static MCP token** (deprecated) | Host flag `--mcp-token` mapping | An agent principal over `/mcp` only; never honoured for a token shaped like a stored credential. | No expiry; only the principal's disabled state ends it. | `mcp_auth.go:618-634`, `mcp_auth.go:641-650` |
| **Hook token** | `POST /v1/hooks` (act_as_members) | Posts as one principal into one channel through `POST /v1/hooks/{token}` (exempt route). Re-checks principal not disabled, channel membership, and the agent manifest on every post. | Until revoked; dies with membership or disable. | `hooks.go:184-254` |
| **Invite code (member link)** | `POST /v2/invites` | Makes a new member account. Maker's standing is re-read at preview and redemption. | Expiry, max uses, close, suspension when maker loses the permission. | `store/invites_v2.go:162-306`, `store/invites.go:488-` |
| **Sign-in link code** | `POST /v1/principals/{id}/sign-in-links` | A credential for the target. Maker must hold `act_as_members` at creation **and at redemption**. | Short expiry, one use. | `store/sign_in_links.go:191-215`, `:313-322` |
| **LiveKit join token** (JWT) | `POST /v1/channels/{c}/voice/session` and companions; `POST /v1/calls/{call}/session` | One room; subscribe on; publish microphone only (or screen-share only for the companion); data off; no admin. | 15 s (`voiceTokenLifetime`, `voice.go:29`); LiveKit accepts ~60 s past expiry at connect (`livekit/token.go:28-31`). | `livekit/token.go:99-125` |
| **LiveKit admin token** | Internal, per room-API call | Create/delete/list rooms, remove participants. Never leaves conchd. | 60 s. | `livekit/token.go:139-152` |
| **Preview header** `Conch-Preview-As` | Sent by an administrator | Swaps the caller to the target on five read routes only. | Per request. | `routes.go:50,55,60,98,295`, `auth.go:556-575`, `preview.go:100-200` |
| **Admin-dispatch mark** | The door, in process | Lets an agent's grant count as authority for one catalog route. Cannot be carried by a network request. | One request. | `store/permissions.go:283-310`, `admin_dispatch.go:121-150` |

---

## 3. Permission catalog

### 3.1 The twelve permissions

Closed vocabulary, `pkg/schema/permission.go:34-100`. The document is two columns (member, operator) plus fixed cells in code (`permission.go:146-170`: the store applies fixed cells in code and ignores a stored row that contradicts one). Defaults come from `Permission.Default` (`permission.go:186-203`), presets from `PresetMemberPermissions` (`permission.go:268-273`).

| # | Permission | Meaning (what the code does with it) | Member default | Operator default | Personal preset (member) | Group preset (member) | Can ever be member-granted | Agent-grantable | Who may change the member cell | Where enforced |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | `create_public_channels` | `POST /v1/channels` with `visibility=public`; creator becomes manager (and approver, see 3.3) | on | on | off | on | yes | no | owner; operator with `change_server_settings` who holds it themself | Route `routes.go:54`; store tx `store/members.go:307-332` (re-read under write lock) |
| 2 | `create_private_channels` | same, `visibility=private` | on | on | off | on | yes | no | same | same |
| 3 | `make_member_links` | `POST /v2/invites` (member link). Brake `may_invite` also withholds it **from members only**. | on | on | off | on | yes | **yes** | same | `store/invites_v2.go:196-202` (in tx); preview/redeem re-read maker (`store/invites.go:232-253`) |
| 4 | `see_member_directory` | `GET /v1/directory/members`; bounds who a manager may add (`checkManagerAddTargetTx`) and DM contact visibility | on | **fixed on** | off | on | yes | no | same | `directory.go:36-61`, `store/members.go:445`, `store/dm.go:171` |
| 5 | `use_voice` | channel voice session, presence, transmit; private calls. Brake `voice_allowed` withholds it from members and operators. | on | on | on | on | yes | no | same | `voice.go:223-240`, `store/private_call.go:156` |
| 6 | `share_screen` | screen share; needs `use_voice` in the same column | on | on | on | on | yes | no | same | `voice_share.go`, `store/permissions.go:259-263` (dependency) |
| 7 | `manage_members` | people and agents administration without speaking as them (create, rename, disable, enable, hide, list and revoke credentials, hooks, manifests, brakes, invites admin, preview) | **fixed off** | on | off | off | **no** (operator-only) | **yes** | owner (operator cell) | route class (`routes.go` `.needs`) **and, for a few writes, in tx** (`store/invites.go:1046`, `store/voice_permission.go:42`, `store/dm_policy.go:449`, `store/permissions.go:411-421`). Most writes: route class only, see G04. |
| 8 | `act_as_members` | Issue or rotate a credential, make a sign-in/reset/enrolment link, bind a hook, for **any non-owner person or agent**. Needs `manage_members`. | fixed off | on | off | off | no | **no** (never) | owner | route class; sign-in links also in tx and at redemption (`store/sign_in_links.go:211,363`); credentials and hooks route-class only (G04) |
| 9 | `manage_channels` | Operator standing in every channel: add/remove members, `manages`, `can_decide`, add agents, visibility/default/archive, nets, see names of channels not in, create without the daily cap, name landing channels | fixed off | on | off | off | no | **yes** | owner | route class + `memberActorStandingTx` (`store/members.go:368-432`) in tx |
| 10 | `change_server_settings` | `PUT /v1/permissions` (member column), `PUT /v1/join/settings`, `PUT /v1/dms/settings` | fixed off | **off** | off | off | no | **yes** | owner | route class; permissions and DM settings also in tx (`store/permissions.go:761-770`, `store/dm_policy.go:388`); join settings route class only |
| 11 | `read_audit_log` | `GET /v1/audit` (names every member and every private channel) | fixed off | **off** | off | off | no | **yes** | owner | route class (`routes.go:308`); recent auth for non-owners (`routes.go:540`) |
| 12 | `use_camera` | camera in channel voice; needs `use_voice` | on (new servers); **off on a server that predates migration 44** | on (same caveat) | on | on | yes | no | owner / delegated operator | camera routes (`voice_camera.go`) |

Notes:

- **Dependencies** (`permission.go:207-216`): `share_screen` and `use_camera` need `use_voice`; `act_as_members` needs `manage_members`. ANDed into every answer (`store/permissions.go:259-263`).
- **Precedence** (member cell on only if operator cell on) and dependencies are checked on every write (`store/permissions.go:798`, `checkPermissionDoc`).
- **Revision CAS**: `PUT /v1/permissions` carries the revision it read; a stale one is 409 `permissions_stale` (`store/permissions.go:778-786`). The check, the cell writes and the revision bump are in one IMMEDIATE transaction.
- **A grant cannot exceed the granter**: a non-owner writer may turn a member cell on only if it holds that permission itself (`store/permissions.go:812-820`).
- **Operator column** is owner-only (`permissions.go:213-220`; store `:769-775`).
- **Presets** are a one-shot expansion into cell changes, not a stored mode; the response reports which preset the column currently equals (`store/permissions.go:598-640`).
- **A new server writes nothing**: the document starts empty and every cell reads its default, i.e. **Group** (`store/permissions.go:905-935`). There is no first-run prompt or install-time choice of Personal (NOT FOUND: searched `cmd/conchd/main.go` and `store/permissions.go` for preset selection at init).
- Agent grants live in the manifest, not the document; only an owner (or the host as `system`) may write a non-empty `Permissions` (`store/manifests.go:100-112`). Any `manage_members` holder may empty it.

### 3.2 Per-person brakes (not permissions; subtract only)

| Brake | Column | Withholds | Applies to | Set by | Source |
| --- | --- | --- | --- | --- | --- |
| Voice switch | `principals.voice_allowed` | `use_voice`, `share_screen`, `use_camera` | members and operators; not owners | `PUT /v1/principals/{id}/voice-permission` (manage_members, reauth) | `store/permissions.go:432-446`, `routes.go:402,512` |
| Link brake | `principals.may_invite` | `make_member_links` | **members only** (operators' links are governed by the operator cell) | `PUT /v1/principals/{id}/invite-permission` (manage_members, reauth); turning it off closes the person's member links | `store/permissions.go:443-444`, `store/invites.go:1417-` |
| DM switch | per-person DMs off | DM contact | all humans | `PUT /v1/principals/{id}/dm-permission` (manage_members) | `routes.go:403`, `store/dm_policy.go:449` |
| Channel ban | `channel_bans` | joining or being added to one channel | per channel | channel manager / `manage_channels` | `routes.go:108-110`, `bans.go` |
| History bound | per membership | history visible to that member | guests only now | n/a | `ws.go:57-108` |
| Net role | `monitor` vs `member` | posting into a net | per net | `manage_channels` | `routes.go:116-117` |

New members are always created with `voice_allowed = 1` and `may_invite = 1` (`store/invites.go:919`). **A person brought in through a member link therefore holds `make_member_links` immediately whenever the member cell is on.** (Central to 6.)

### 3.3 Channel-scoped rights (not in the catalog)

| Right | Holder | Source |
| --- | --- | --- |
| Read, post, react, edit own, remove own, in a channel | any member of it; operators are **not** exempt | `members.go:38-47`, `members.go:59-85` |
| Join / leave a public channel | any human community member; **no permission cell** | `channel_join.go:78-116`, `store/channels_self.go:56` |
| Add any member the manager may know; remove members; ban; rename; set topic; remove others' messages; stop a voice participant | channel manager (`manages = 1`) in that channel, or an operator holding `manage_channels` | `routes.go:70-71,102-110,139,200-201,213`; `auth.go:485-540` |
| Set `can_decide` or `manages` on someone; add an agent; add an operator or owner | only an operator holding `manage_channels` (or owner); a manager is refused | `store/members.go:499-540` |
| Decide approvals in a channel | any enabled **human** with `can_decide = 1` in it; role is not consulted. **[Changed by #2287]** For an approval that gates an admin action, the decider must also hold the action's permission now and must not be the requester unless an owner, and an act-as credential decides only if its issuer could. | `store/approvals.go:456` |
| **Automatic**: creator of a channel becomes its manager **and** gets `can_decide = 1` | creator | `store/members.go:185-197` |
| Visibility, default flag, archive, nets | `manage_channels` only; a manager cannot | `routes.go:66,113-117` |

The manager grant and `can_decide` set at creation are **permanent**: nothing revokes them when `create_*_channels` is later switched off, when the person is demoted, or when they are brought under a brake (see G05).

---

## 4. The matrix

Notation: **Y** allowed; **N** denied; **C(...)** conditional on what is in the brackets; **n/a** not applicable.
Columns: **Own** owner; **Op** operator (default document); **Mem** member (**Group** preset, the default; Personal differences are noted in the cell); **Mgr** channel manager in that channel; **Gst** guest (guests are switched off server-wide, #1005, so every Gst cell is inert but the code path exists: `join.go:190-206,253-258`); **Agt** agent without a grant; **AIA** AI administrator.
"Door" means: only through `POST /v1/admin/actions` / the three MCP admin tools, with the catalog's gate (`direct` = runs at once; `approval` = a human decides first), `admin_actions.go:99-157`.
Route line numbers are `routes.go`.

### 4.1 Server scope

| Action | Route (line) | Own | Op | Mem | Gst | Agt | AIA | Source / notes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Create public channel | `POST /v1/channels` (54) | Y | Y | C(`create_public_channels`; Personal: N; Y only up to 10 creations/30 attempts per day unless `manage_channels`) | N (`membersOnly`) | N (`denyAgentChannelCreate`) | N here; Door `create_channel` via `POST /v0/channels` (direct, `manage_channels`) | `store/members.go:249-332`, `channels.go:68-69`, `authz.go:50-52`, `admin_actions.go:122` |
| Create private channel | same | Y | Y | C(`create_private_channels`; same cap) | N | N | same | same |
| Create channel (legacy) | `POST /v0/channels` (51) | Y | C(`manage_channels`) | N | N | N | Door | `.needs(manage_channels)` |
| Change channel visibility / default / archive | `PUT /v1/channels/{id}/settings` (66) | Y | C(`manage_channels`) | N | N | N | Door: default and restore `direct`; visibility and archive `approval` | `admin_actions.go:123-126` |
| List channel directory | `GET /v1/directory/channels` (60) | Y | Y | Y (own + public; `scope=all` needs `manage_channels`) | N | N | Door `list_channels` | `channel_join.go:21-77`; previewable |
| Self-join a public channel | `POST /v1/channels/{c}/join` (61) | Y | Y | Y (no permission cell; banned or archived: N) | N | N | N | `channel_join.go:78-116` |
| Leave a channel | (62) | Y | Y | Y (last member of private: 409) | N | N | N | `channel_join.go:160-199` |
| Make member link | `POST /v2/invites` (339) | Y | C(`make_member_links`; reauth, except a limited link: ≤30 days (+5 min clock slack), ≤10 uses, no landing channels, default credential lifetime at most, within the member allowance, #2830) | C(`make_member_links` AND `may_invite` brake on; at most 5 open links at once (host flag); 20 creations/hour; no landing channels; no never-expiring) | N | N (`human_required`) unless dispatched | Door `create_member_link` direct, clamped to 5 uses and 7 days | `store/invites_v2.go:162-306`, `invite_limits.go:69,96`, `admin_actions.go:92-95` |
| List own member links | `GET /v2/invites` (340) | Y | Y | Y (own) | N | N | Door | `invites_v2.go:124-154` |
| List everyone's links | same | Y | C(`manage_members`) | N | N | N | Door | same |
| Close a link | `DELETE /v1/invites/{id}` (344) | Y | Y | Y (own); others C(`manage_members`) | N | N | Door (`manage_members`, direct) | `store/invites.go:1046` (in tx) |
| Pause / resume invites | `PUT /v1/invites/settings` (405) | Y | C(`manage_members`; reauth) | N | N | N | Door: pause direct, resume `approval` | `routes.go:514` |
| Disable joiners of a link / invitees of a person | (398, 399) | Y | C(`manage_members`; reauth) | N | N | N | Door `approval` | `routes.go:509-510` |
| Set `may_invite` brake | `PUT .../invite-permission` (400) | Y | C(`manage_members`) | N | N | N | Door direct | `store/invites.go:1417` |
| Set voice brake | `PUT .../voice-permission` (402) | Y | C(`manage_members`) | N | N | N | Door direct | `store/voice_permission.go:32-60` (in tx) |
| Read member directory | `GET /v1/directory/members` (295) | Y | Y (fixed on) | C(`see_member_directory`; Personal: N, then "people you may know") | N | N | N (agents use MCP or nothing) | `directory.go:15-61`; previewable |
| List principals (operator view) | `GET /v1/principals` (296) | Y | C(`manage_members`) | N | N | N | Door `list_members` direct | |
| Create a person or agent | `POST /v0/principals` (72) | Y | C(`manage_members`; reauth) | N | N | N | Door `create_member` direct (forces `human`) | `routes.go:495` |
| Rename a principal | `PUT /v1/principals/{id}/name` (75) | Y | C(`manage_members` for others) | Y (self) | N | N | Door | `store/permissions.go:411-421` (in tx via `selfOrAdministratorTx`) |
| Disable / enable / hide a person | (284, 285, 291, 292) | Y | C(`manage_members`; reauth; never an owner) | N | N | N | Door `approval` (bulk hide not in catalog) | `disable.go:25-82`; **permission not re-checked in the store tx** (G04) |
| Revoke a credential | `DELETE /v1/credentials/{id}` (264) | Y | C(`manage_members`; reauth) | own via `/mine` (282) | own | own | Door `approval` | |
| Revoke all of a person's credentials | (299) | Y | C(`manage_members`) for others; self always | self | self | self | Door `approval` | `disable.go:159-205` |
| **Issue / rotate a credential for someone else** | `POST /v1/principals/{id}/credentials` (261), rotate (263) | Y | C(`act_as_members`; reauth; target must not be an owner) | N | N | N | **N (never grantable)** | `credentials.go:33-107`; **permission not re-checked in the store tx**; **target may be an AI administrator agent** (G03). **[Shipped #2286, #2306: an agent target needs the issuer to hold its grants; the permission is re-read in the transaction]** |
| Bind a hook to a person | `POST /v1/hooks` (323) | Y | C(`act_as_members`; reauth) | N | N | N | N | `hooks.go:22-92` |
| Sign-in / reset / enrolment link for someone | (410) | Y | C(`act_as_members`; reauth; never an operator target) | N | N | N | N | `store/sign_in_links.go:191-215` (in tx, rechecked at redeem) |
| Set a person's role / owner mark | `PUT .../role` (77) | Y (reauth) | N | N | N | N | N (not in catalog) | `roles.go:14-`, `store/roles.go:371-380` (in tx, owner only) |
| Read an agent manifest | `GET .../manifest` (260) | Y | C(`manage_members`) or self | self (n/a) | N | self | N | `accessOperatorOrSelf` |
| Write an agent manifest | `PUT .../manifest` (258) | Y (reauth) | C(`manage_members`), and only to **empty** `Permissions` | N | N | N | N (store refuses agent actors) | `store/manifests.go:100-125` |
| Read the permissions document | `GET /v1/permissions` (313) | Y | Y (fixed operator read) | N | N | N | Door `get_permissions` direct (if `change_server_settings` held) | `auth.go:402-430` |
| Write the permissions document | `PUT /v1/permissions` (322) | Y (both columns) | C(`change_server_settings`; member column only; not above own holdings; reauth) | N | N | N | Door `set_permissions` `approval` | `store/permissions.go:738-835` |
| Read / write join settings (open sign-up, default channels) | (365, 369) | Y | read Y; write C(`change_server_settings`; reauth; plus `manage_channels` for channels not in) | N | N | N | Door: read direct, write `approval` | `store/guest_policy.go:520-560`; **change_server_settings route-class only** |
| Export the audit log | `GET /v1/audit` (308) | Y (no reauth) | C(`read_audit_log`, off by default; reauth) | N | N | N | Door `export_audit` **direct** (if granted) | `routes.go:540` |
| Preview as a member | `GET /v1/preview` + header on 4 reads | Y | C(`manage_members` AND `manage_channels`) | N | N | N (`agents_no_preview`) | N | `preview.go:100-200`, `preview_guard_test.go:15` |
| Read / update problem reports | (419-421) | Y | Y (fixed operator reads, no cell) | create only | N | N | Door (`manage_members`) | |
| File a problem report | `POST /v1/reports` (418) | Y | Y | Y | N | N (human only) | N | `reports.go:109` |
| Decide an approval | (432) | Y | C(member of the channel with `can_decide`; **[#2287]** for a gated admin action, also the action's permission now, and not the requester) | C(same) | N | N (REST); agents request via MCP | N (never a decider) | `approvals_handlers.go`, `store/approvals.go:456,492` |
| Sign in, log in, redeem links, preview invites | (357-360, 377, 382, 391, 411-412, 452-453) | exempt | exempt | exempt | exempt | n/a | n/a | Anonymous routes; rate limited before work (`invite_limits.go`) |
| Receive hook posts | `POST /v1/hooks/{token}` (423) | n/a | n/a | n/a | n/a | n/a | n/a | Token authorizes posting as one principal; membership and manifest re-checked per post (`hooks.go:184-254`) |

### 4.2 Channel scope (the actor is a member of the channel unless stated)

| Action | Route (line) | Own | Op | Mem | Mgr | Gst | Agt | AIA | Source / notes |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Read history, search | `GET .../messages` (79,81,85,86) | C(member) | C(member; operators are not exempt) | C(member) | C(member) | C(admitted channels; history bound) | C(`messages.read` + channel `read` + member) | same as Agt | `members.go:59-85`, `authz.go:659-697` |
| Post (channel-wide) | `POST .../messages` (78,80,84) | C(member) | C(member) | C(member) | C(member) | C | C(`messages.post` + channel `post` + member) | same | **[Shipped #2427]** In a channel with `posting: managers`, only managers and `manage_channels` holders post; this covers runs, interventions and approval requests too. |
| Post to a net / whisper | audience field | C(net member / channel member) | same | same | same | N | C(+`post_net` / `whisper` / `whisper_agent`) | same | `authz.go:698-760`; store enforces rosters |
| Live socket | `/v0,v1,v2/ws`, `/v1/events/ws` (23-29) | C(member) | C(member) | C(member) | C | C | C(manifest `read`; dropped when manifest narrows) | same | `ws.go:140-250`, `authz.go:773-790`; credential re-check every 30 s (`ws.go:32`) |
| React | (195-199) | C(member) | same | same | same | N | C(`messages.post` + audience grant) | same | |
| Edit / remove own message | (207, 215) | C(author) | same | same | same | N | N for edit (`message_edit.go:147`); remove own: UNVER | N | |
| Remove another's message | `DELETE .../messages/{id}` (213) | Y | C(`manage_channels` or manager) | N | C(manager) | N | N | Door `remove_message` `approval` | `message_removal.go`, `auth.go:485-540` |
| Add a member | `POST .../members` (102), `PUT` (103) | Y | C(`manage_channels`: any, plus `can_decide`/`manages`/agents; else manager) | N | C(any member the manager may know, who is not an operator/owner/agent; `can_decide=0`, `manages=0`) | N | N | Door `add_channel_member` **direct** | `store/members.go:368-540` |
| Remove a member | (104) | Y | C(as above) | N | C(not operators, owners, agents, approvers) | N | N | Door `approval` | |
| Ban / unban | (109, 110) | Y | C | N | C(manager) | N | N | Door `approval` | |
| Rename / set topic | (70, 71) | Y | C | N | C(manager) | N | N | Door direct | |
| Create / archive net, manage net roster | (113, 115-117) | Y | C(`manage_channels`) | N | **N** (manager cannot) | N | N | N (nets "one row each later") | `routes.go:113-117` |
| Join voice | `POST .../voice/session` (119) | Y | C(member + `use_voice`) | C(member + `use_voice` + `voice_allowed`) | same | N | **N** (`agents_no_voice`; to become C(`voice.join` + a channel voice grant + member + voice brake) in 03 §5.2, phase B4, per D3) | N | `voice.go:180-240` |
| Share screen / camera | (126, 131) | Y | C(+`share_screen` / `use_camera`) | same | same | N | N | N | |
| Stop another's voice | `DELETE .../voice/participants/{id}` (139) | Y | C | N | C(manager) | N | N | N | |
| Upload a file | `POST .../files` (93) | C(member) | same | same | same | N | C(`files.upload` + channel `attach` + member) | same | `files.go`, `agent_uploads.go` |
| Read a file | (94, 95) | C(channel member) | same | same | same | C | **N** (`humansOnlyFiles`) | N | `authz.go:820-830` |
| Open / read an approval | (429-431) | C(member) | C(member) | C(member) | C | N | N (REST); C(`approvals.*` + channel grant) over MCP | N | `authz.go:809-818` |
| Decide an approval | (432) | C(`can_decide`) | C | C(`can_decide`; **creators of a channel hold it from creation**; **[#2287]** a gated admin action also needs its permission now) | C | N | N | N | `store/approvals.go:456` |
| Read the member list of a channel | (98) | Y | C(member or `manage_channels`) | C(member) | C | N | C(`messages.read`) | Door | previewable |

### 4.3 DM scope (ADR-017)

| Action | Own | Op | Mem | Gst | Agt | AIA | Source |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Open, read, send, edit own, remove own, call | C(pair member, own sign-in credential, enabled, no block, DMs on) | same (**role grants nothing**) | same | N | N | N | `routes.go:227-241`, `provenance.go:154`, `dms.go:25-40`, ADR-017 D2, D7 |
| Read via act-as credential | N (`own_sign_in_required`) | N | N | n/a | n/a | n/a | `selfMadeCredentialRoutes` |
| Read via preview | N (no DM route is previewable) | N | N | | | | `preview_guard_test.go:15` |
| Read via audit export | N (no audit row names the counterparty) | N | N | | | | ADR-017 D8 (UNVER: not re-audited here) |
| Per-person DMs off | n/a | C(`manage_members`) | N | | | | `routes.go:403` |
| Server-wide DMs switch | Y | C(`change_server_settings`) | N | | | | `routes.go:232`, `store/dm_policy.go:388` |

### 4.4 Net scope

| Action | Own | Op | Mem | Mgr | Agt | AIA | Source |
| --- | --- | --- | --- | --- | --- | --- | --- |
| List nets in a channel | C(member) | C(member or `manage_channels`) | C(member) | C | C | | `routes.go:114` |
| Create, archive, change roster | Y | C(`manage_channels`) | N | N | N | N | `routes.go:113,115-117` (all `needs(manage_channels)`) |
| Post into a net | C(net member, not monitor) | same | same | same | C(`post_net` grant and net member) | same | `authz.go:698-760` |

### 4.5 Media scope

| Action | Gate order (code) | Token grant | Source |
| --- | --- | --- | --- |
| Channel voice token | verified caller -> channel found -> **member** (404 otherwise) -> **human** (agents refused) -> `use_voice` (incl. `voice_allowed`) -> not archived -> room created and holder recorded -> re-check entitlement and archive -> sign | Room-scoped; subscribe on; publish **microphone only**; data off; no room admin or create; 15 s | `voice.go:180-240`, `:440-520`, `livekit/token.go:99-125` |
| Screen companion / viewer token | same gates + `share_screen` | publish `screen_share` only, or nothing | `livekit/token.go:112-125` |
| Camera | same gates + `use_camera` | camera source via companion rules | `voice_camera.go` (not read in full: UNVER on exact source list) |
| Private call token | pair, accepted state, entitlement re-checked, then signed in the store callback | one fresh room per attempt; microphone only; 15 s | `private_call_media.go:36-85`, `store/private_call.go:156` |
| Stop someone's media | manager / `manage_channels` via route; removal on membership loss, disable, permission loss | LiveKit admin call | `voice_presence.go:2825,2949,3004,3096`, `permissions.go:362-500` |
| Occupancy / presence read | member (channel), authenticated (occupancy) | none | `routes.go:149-158` |

---

## 5. Trust boundaries and invariants observed

### 5.1 Boundaries

| # | Boundary | What crosses | Enforced by |
| --- | --- | --- | --- |
| TB1 | Network -> conchd | Bearer credential or ticket. No cookie, no query-parameter token (except a ticket on 5 socket routes). | `auth.go:310-380`, `bearerToken` (`auth.go:297-305`) |
| TB2 | Anonymous routes | 17 exempt routes (`healthz`, join info, join guest/account, invite preview/redeem v1 and v2, login, password reset, sign-in-link preview/redeem, hook ingest, `/mcp`, login/totp, setup/redeem). Each carries its own check and is rate limited **before any store work** (`invite_limits.go:11-26`). | route table, `invite_limits.go` |
| TB3 | Credential -> principal | Live database read; role, owner, disabled, auth generation are never cached in the token. | `store/resolve.go:115-162` |
| TB4 | Principal -> permission | `principalHolds` (agent -> guest/disabled/hidden -> owner -> role cell AND brake AND dependencies). | `store/permissions.go:227-266` |
| TB5 | Principal -> channel content | Channel membership; 404 identical to nonexistent; operators not exempt. | `members.go:38-85`, `store/*` |
| TB6 | Agent -> manifest | Capability + per-channel permission + membership, every request, fail closed on missing/invalid manifest. | `authz.go:135-165`, `:248-320` |
| TB7 | Admin door | Agent's grant is authority only where the in-process dispatch mark is set; the door composes approvals; deciders are channel members with `can_decide`. | `store/permissions.go:283-330`, `admin_dispatch.go:121-150` |
| TB8 | conchd -> LiveKit and client -> LiveKit | Short-lived room-scoped JWT; conchd also deletes/removes. A holder connects directly to LiveKit with the token. | `livekit/token.go` |
| TB9 | Host | Whoever has the process, environment or database is above the owner: `--auth off`, `--invite-allowance`, `--mcp-token`, TOTP key, backups. `AuthOff` disables every route class (`auth.go:387-390`); the default fails closed (`auth.go:51-53`). | CONF |
| TB10 | Clients | Web, desktop, CLI/TUI, mobile only hide or disable. `web/src/admin/permissions.ts:1-7` says so; server re-decides every request. | UNVER for each client individually; see 5.3 |

### 5.2 Invariants read in code (and whether a test pins them)

| # | Invariant | Evidence | Pinned by |
| --- | --- | --- | --- |
| I1 | A route with no access decision is `accessAuthenticated` (never open). | `auth.go:58-62` | `TestRouteTable` (`auth_test.go:641`) |
| I2 | Fixed cells are applied in code; a stored row cannot contradict them. | `permission.go:146-170` | `store/permissions_test.go` (`TestPermitted*`) |
| I3 | Member cell on => operator cell on; dependencies hold. | `store/permissions.go:798` | `TestPutPermissions` (`store/permissions_test.go:628`) |
| I4 | A non-owner cannot grant above its own holdings. | `store/permissions.go:812-820` | `TestPutPermissions`; restricted-operator rows |
| I5 | Permission write is atomic with revision CAS. | `store/permissions.go:778-786` | `TestPutPermissionsRace` (`store/permissions_test.go:1099`) |
| I6 | Owners hold everything; brakes never apply to them. | `store/permissions.go:244-246,432-435` | `TestPermitted`, `TestSetVoiceAllowedOwnerProtected` |
| I7 | An agent holds nothing outside the admin door. | `store/permissions.go:289-310` | `store/ai_admin_test.go`, `TestGrantedAgentDirectRESTUnchanged` (`approvals_ai_admin_test.go:252`) |
| I8 | Disabled, hidden or guest principals hold nothing. | `store/permissions.go:232-243` | `store/permissions_test.go` |
| I9 | Operators are not exempt from channel membership. | `members.go:38-47` | isolation matrix (`e2e/isolation/matrix.go`) |
| I10 | Actor authority is read from a permission, never from `role ==`; a scan flags new `RoleOperator` compares. | `authority_guard_test.go:37-52` | `TestActorAuthorityReadsPermissions` |
| I11 | Every permission is named by some check. | `authority_guard_test.go:54` | `TestEveryPermissionIsChecked` (**names it; does not require it in the store tx**) |
| I12 | Channel creation re-checks membership, permission and the cap under the write lock. | `store/members.go:307-332` | `TestCreateChannelV1ConcurrentBounds` (`channels_v1_atomic_test.go:208`) |
| I13 | A manager grant race with a manager add is serialized. | `store/members.go:368-432` | `TestManagerAddConcurrentWithRevokeManages` (`store/members_test.go:1064`) |
| I14 | Removing a member, banning, disabling, revoking a credential, narrowing an agent manifest closes the corresponding live sockets. | `members.go:505-508`, `bans.go:75-76`, `disable.go:131-138`, `credentials.go:314-317`, `authz.go:773-790` | `TestDisableClosesSocketsEndToEnd` (`disable_test.go:221`), `TestRevokeOneCredentialClosesItsSockets`, `TestManifestChangeDropsRevokedSubscriptions` (`authz_test.go:738`) |
| I15 | Sockets re-check their credential every 30 s. | `ws.go:32`, `events_ws.go:750` | `TestSocketRechecksItsCredential` (`disable_test.go:277`) |
| I16 | Demoting, owner-mark change and disable revoke or suspend what the person made (links), and list what they issued to others for the owner. | `store/roles.go:420-505`, `disable.go:56-80` | `TestSetRoleTransitionsAndRefusals`, `TestRoleChangeSuspendsMemberLinks`, `TestPermissionsPutIssuedToOthers` |
| I17 | DM and call routes refuse an act-as credential; no DM route is previewable. | `auth.go:398-400`, `preview_guard_test.go:15` | `TestSelfMadeCredentialRoutes*` (`provenance_test.go:136,213,326`), `TestPreviewableRoutesAreReads` |
| I18 | Every route has an isolation row or a stated exemption; every `accessPermission` route has a restricted-operator row. | `e2e/isolation/routes.go:56-92` | `TestEveryRouteHasARow`, `TestEveryPermissionRouteHasARestrictedRow` (`routes_test.go:55,208`) |
| I19 | Preview is read-only by an allowlist of 5 GET routes. | `routes.go:50,55,60,98,295` | `TestPreviewableRoutesAreReads` |
| I20 | Admin catalog matches the route table (no dispatch of an unlisted route; permission matches). | `admin_catalog_test.go:20` | `TestAdminCatalogMatchesRouteTable` |
| I21 | The audit denial rows are thinned: repeated identical denials from one principal write one row with a count. | `auth.go:615-630`, `authz.go:85-100` | `TestInviteRefusalAuditIsBounded` (invites only); NOT FOUND for the general coalescer (searched `*_test.go` for `denialCoalescer`) |

### 5.3 Where clients decide

- **Web**: `canDo(who, permission)` reads `whoami.permissions` (`web/src/admin/permissions.ts:17-22`); `App.tsx:2073-2108` hides the create-channel affordance; the same file says "none of this is enforcement". A server that sends no permissions is treated as "operator holds all", which is display only. Refresh on `conch.permissions_changed.v1` (`permissions.go:362`, `events_ws.go:376-400`).
- **CLI / TUI**: client of the public API (`internal/cli/client_permissions.go`, `admin_permissions.go`, `tui/members.go:138-147`). The TUI hides controls from `whoami`; no authorization decision found client-side beyond display (UNVER: I read only the gating helper).
- **Desktop**: holds the credential in main-process memory or an OS vault, spawns `conch-voice`, which gets its voice token from the same `/voice/session` route (`desktop/README.md:10-47`). No capability decision found in `desktop/main` beyond credential custody and a compatibility gate (NOT FOUND: `grep -rn "permissions" desktop/main` returned only vault text).
- **Mobile**: **NOT FOUND**. No application code in the repository: `spikes/mobile/` and design documents only (`ADR-016`, `docs/design/mobile-app*.md`); `ADR-017` holds phones out of DMs (Decision 13). **PLAN**.

---

## 6. The #2256 analysis (alpha incident)

**Reported:** an ordinary member created 5 public channels and 11 member invite links.

### 6.1 Verdict

Both behaviours are **allowed by design under the Group preset**, which is what a server runs until an owner changes the member column. Neither is a bypass of a check. The enforced limits did what they were written to do; the **limits are per-person rate limits, not policy limits**, and nothing in the system treats "an ordinary member bringing in strangers" as an event an owner must approve or even be told about.

### 6.2 Why channel creation was allowed

1. The member column's default for `create_public_channels` is on (`pkg/schema/permission.go:191-194`: `Default` returns true for create public/private, member links, directory, voice, share and camera, for both roles). A new database writes no permissions rows (`store/permissions.go:905-935`), so every cell reads its default. That is the Group preset (`permission.go:268-273`).
2. `POST /v1/channels` is `accessAuthenticated` plus `humansOnlyBecause` and `membersOnly` (`routes.go:54`). It refuses agents and guests; it does not ask for a permission at the route (`auth.go:58-62` shows why this is not a hole: the permission is asked in the store).
3. `Store.CreateChannelV1` (`store/members.go:249-285`) runs `channelCreatorStandingTx` (`:307-332`) in one IMMEDIATE transaction: caller is a community member; holds `create_public_channels` or `create_private_channels` now; and is "capped" unless it holds `manage_channels`.
4. The cap for a capped creator is `createsPerDay = 10` creations and `createAttemptsPerDay = 30` attempts per day (`channels.go:68-69`, `channels.go:102-107`, `channelWriteLimitTx`). Five public channels is under it. There is **no cap on the total number of channels** a member may own, and no per-visibility cap.
5. The creator is inserted as the channel's first member, **manager and approver** (`addChannelCreatorTx`, `store/members.go:185-197`: `can_decide = 1`, `manages = 1`). This is ADR-013 decision 2 and O9, kept by ADR-014 (`admin-roles.md` section 4.2: "A channel's creator becomes its manager ... not a permission").
6. A public channel is listed to every member (`channel_join.go:21-77`), and any member may self-join with **no permission cell** (`channel_join.go:78-116`, `admin-roles.md` 4.2).

So: create is gated by one cell, bounded by a daily rate, and the manager grant is automatic and permanent.

### 6.3 Why member links were allowed

1. `make_member_links` defaults on for members (`permission.go:191-194`), and the `may_invite` brake defaults to 1 for every new member (`store/invites.go:919`).
2. `POST /v2/invites` is `accessAuthenticated` + `membersOnly` (`routes.go:339`). `Store.CreateMemberLink` (`store/invites_v2.go:162-306`) in one transaction: checks invites are not paused (`:176`); reads the maker's rights now (`makerRightsTx`, `store/invites.go:232-253`); refuses without `make_member_links` (`:196-202`); refuses never-expiring and landing channels without `manage_members` / `manage_channels` (`:203-211`); and for anyone without `manage_members` refuses past **5 open links** (`:228-238`, `DefaultPersonalInviteAllowance = 5`, `store/invites.go:75`, host flag `--invite-allowance`, `cmd/conchd/main.go:353`).
3. What "open" means (`store/invites.go:526-536`): not closed, not expired, not used up. A link with no use cap is never used up. **The allowance bounds concurrent open links, not the number made over time.** The only other bound is 20 creations per hour per principal (`invite_limits.go:69,96`, `invites_v2.go:65`).
4. **Eleven links in total is therefore consistent with the code** if some were closed, expired or used up along the way, or if the host set `--invite-allowance` higher. I could not establish which happened on alpha: the host flag value and the audit history are not in the repository (NOT FOUND). UNVER.
5. A member link has no approval step and does not notify an owner at creation (NOT FOUND: searched the invite store and handlers for any notification or approval on link creation). It is audited as `invite_created` (`store/invites_v2.go:298-300`).
6. **The joiner arrives able to invite.** `redeemInvite` creates every new member with `may_invite = 1` and `voice_allowed = 1` (`store/invites.go:919`), and role `member`; with the member cell on, the joiner holds `make_member_links` at once. The chain member -> link -> member -> link has no depth or breadth bound beyond 5 open links x 20 per hour per person. The maker is tied to the joiner (`invited_by`, `invite_id`), which gives the owner a way to see and undo it afterwards (`POST /v1/invites/{id}/disable-joiners`, `POST /v1/principals/{id}/disable-invitees`, `routes.go:398-399`), not a way to prevent it.

### 6.4 Where admission policy and issuance authority are separated, and where they are conflated

| Question | Admission policy (who may become a member) | Issuance authority (who may mint the means of admission) |
| --- | --- | --- |
| Setting | `open_signup` (and open channels) in join settings, `PUT /v1/join/settings`, `change_server_settings`, reauth (`routes.go:369,519`); `invites_paused` (`PUT /v1/invites/settings`, `manage_members`). | `make_member_links` member and operator cells; `may_invite` brake; allowance (host flag); 20/hour; landing-channel and never-expire needs (`manage_channels`, `manage_members`). |
| Default | `open_signup` off => "invite-only" (`docs/design/community-model.md:156`; `web/src/SignIn.tsx:239` "This server is invite-only."; `web/src/admin/JoiningPanel.tsx:42` "Nothing: invite-only"). | **on for members** (Group). |
| Who answers it | `GET /v1/join` (`join.go:219-248`): the **bare address** offers an account only while open sign-up is on. | `POST /v2/invites` (`invites_v2.go:59-117`). |
| What the word "invite-only" says | The **address** admits no one by itself. | Nothing. It does not say who may issue an invitation. |

**Separated:** they are two different settings, in two different routes, with different permission classes, and the code does not mix them. The warning `open_signup_on` exists for one direction only: "member links are off, but open sign-up is on" (`permission.go:281-291`, `permissions.go:153-196`). There is **no warning for the other direction**: "open sign-up is off, so the server looks closed, but members may mint admission links" (NOT FOUND: searched `permissionsWarnings` and the `PermissionsWarning` vocabulary, `permission.go:284-297`, which has two values).

**Conflated:**
1. **In the words.** The user-facing label "invite-only" is a property of the bare address. A reader (and ADR-013 decision 1: "Any member can make member links ... Otherwise the bare address is a sign-in page") can reasonably hear "only invited people may join", which is true, and "only people an operator invited", which is false under Group.
2. **In the permission unit.** `make_member_links` is one cell governing *both* the right to open the door to strangers and the ordinary social act of inviting a friend. There is no separate "invites that need approval", "invites that land only in a holding channel", or "invites capped by the owner in number per person per period".
3. **In the preset.** Personal and Group differ in four member cells at once (channels x2, links, directory). An owner who wants "members may create channels but may not bring people in" must leave the preset and write cells by hand (possible: the cells are independent, `PutPermissionsRequestV1.Changes`), after which the preset label disappears (`store/permissions.go:614-640`).
4. **In the default.** ADR-014 says alpha is a *personal* server (`ADR-014` Context), and the Group default is what a new server runs. The alpha incident follows from that mismatch, not from a code defect: Personal must be applied by an owner; nothing at install, first run or first login suggests it (NOT FOUND).
5. **In the cap model.** The allowance and the creation cap are host/constant values outside the permissions document. An owner who reads the document sees `make_member_links = on` and cannot see "5" or "10 per day" there.

### 6.5 What would and would not have stopped it (code-level)

| Measure | Stops the 5 channels? | Stops the 11 links? | Costs |
| --- | --- | --- | --- |
| Apply Personal preset | yes | yes | also turns off the directory and any member channel creation (bundle) |
| Turn off `create_public_channels` only | yes | no | none (cells independent) |
| Turn off `make_member_links` only | no | yes (existing links suspended, not closed: `store/permissions.go:967-1040`) | none |
| Pause invites | no | yes, all links incl. operators' | blunt |
| `may_invite = 0` on that member | no | yes; closes their member links | per person, after the fact |
| Lower `--invite-allowance` | no | partly (bounds concurrency) | host restart, not visible in API |
| Daily cap | already in force | already in force (20/hour) | not a policy limit |

---

## 7. Agents today (owner requirement: agents are first-class)

### 7.1 What an agent is allowed, by two independent gates

Every agent action passes **both** gates, in this order, failing closed (`authz.go:14-31`):

1. **Channel membership** (the visibility boundary; a non-member is told the channel does not exist, and the attempt is audited as `not_a_member`).
2. **Manifest**: the capability (`messages.read`, `messages.post`, `approvals.request|await|check`, `sessions.manage`, `runs.manage`, `admin.act`, `files.upload`, `pkg/schema/agent_manifest.go:45-80`) plus, for channel work, a per-channel grant (`read`, `post`, `post_net`, `whisper`, `whisper_agent`, `attach`, `:186-208`). A missing or invalid manifest denies everything (`authz.go:112-133`). Each allowed call also spends the capability's rate limit (`authz.go:320-332`).

The manifest is re-read on **every** call and on every poll of `await_decision` (`authz.go:265-300`). Narrowing a manifest closes the agent's live subscriptions on channels it may no longer read (`authz.go:773-790`). Disabling an agent revokes its credentials and closes sockets (`disable.go:25-82`); a static MCP token is checked for disabled state at each call (`mcp_auth.go:641-661`).

### 7.2 What an agent can do (MCP and REST)

| Area | MCP tool (capability) | REST equivalent | Notes |
| --- | --- | --- | --- |
| Read a channel | `read_channel` (`messages.read`) | `GET /v{0,1,2}/channels/{c}/messages`, search, sockets | per-channel `read`; whisper and net messages only if in the audience |
| Post | `post_message` (`messages.post`; +`files.upload` for images) | `POST .../messages`, hooks bound to the agent | `post`; typed payloads allowed; threads |
| Scoped posting | same | same | `post_net`, `whisper`, `whisper_agent` are separate grants |
| React | `set_reaction`, `remove_reaction`, `read_reactions`, `list_reactors` | reaction routes | `messages.post` / `messages.read` + audience grant |
| Approvals | `request_approval`, `await_decision`, `check_decision` | REST refuses agents | `approvals.*`; agent can **never** decide: `can_decide` is refused for agents in the store |
| Sessions and runs | `register_session`, `heartbeat`, `end_session`, `start_run`, `update_run`, `post_activity`, `poll_interventions`, `ack_intervention` | `routes.go:162-183` | `sessions.manage` (no channel), `runs.manage` + channel permission |
| Administration | `describe_admin_actions`, `submit_admin_action`, `run_approved_action` (`admin.act`) | `routes.go:319-321` | only with owner-written manifest `Permissions`; see 7.4 |
| Upload an image | within `post_message` | `POST .../files` | `files.upload` + `attach` + member |

That is 20 MCP tools, each mapped to one capability (`agent_manifest.go:120-150`); an unmapped tool is denied (`authz.go:248-262`, `TestEveryMCPToolIsMapped`, `authz_test.go:338`).

### 7.3 What an agent cannot do, and why (each a refusal in code)

| Cannot | Why (mechanism) | Source |
| --- | --- | --- |
| Hold a role or any permission | `principalHolds` rule 1a: only agent-grantable permissions in a dispatched context | `store/permissions.go:232-243,289-310` |
| Create a channel (v1) | `humansOnlyBecause(denyAgentChannelCreate)` | `routes.go:54`, `authz.go:50-52` |
| Browse the channel directory, join or leave a channel | `denyAgentDirectory`, `channel_not_joinable`, `denyAgentLeave`: "an agent's channels are its operator's to change" | `routes.go:60-62`, `channel_join.go:78-87` |
| Read the member directory | `directoryRoute` refuses agents | `directory.go:15-27` |
| Use voice | `agents_no_voice`, refused whatever the manifest says. **[Decided 2026-12-06, D3: agents get voice by scoped grant; 03 §5.2, phase B4]** | `voice.go:206-214` |
| Read a file | `humansOnlyFiles`: no capability reads a file | `authz.go:820-830` |
| Use DMs or calls | DM routes refuse non-humans; call routes likewise | `provenance.go:154`, ADR-017 D14 |
| Use REST approval routes | `humansOnly` | `authz.go:809-818`, `routes.go:429-432` |
| Make invites | `human_required` unless dispatched by the door | `invites.go:94-109` |
| Receive notifications, blocks, push registrations, read state, edit messages, file reports | handlers require `PrincipalHuman` | `notifications.go:48`, `blocks.go:49`, `read_state.go:35`, `message_edit.go:147`, `reports.go:109` |
| Preview as a member | `agents_no_preview` | `preview.go:100-105` |
| Sign in with a password | agents have no sign-in; credentials only | `operator_auth.go:507-512` |
| Add itself or another agent to a channel without a grant | manager add refuses agents; adding an agent needs operator standing (`manage_channels`) | `store/members.go:395-411,434-470` |
| Be a decider, a manager, an operator or an owner | store refuses | `store/members.go:368-410`, `store/roles.go:395-398`, `store/manifests.go:100-125` |
| Edit its own or another agent's manifest | store requires a human actor | `store/manifests.go:113-124` |
| Act as anyone (credentials, hooks, sign-in links) | `act_as_members` is never agent-grantable; the routes are not in the catalog | `permission.go:130-145`, `admin_actions.go` (absent) |
| Use a human's credential on MCP | `/mcp` accepts agent credentials only | `mcp_auth.go:604-607` |

### 7.4 The AI administrator

- **Grant:** owner writes `Permissions` (subset of `manage_members`, `manage_channels`, `make_member_links`, `change_server_settings`, `read_audit_log`) and an `Admin` block with an approval channel in the manifest (`store/manifests.go:100-112`). Owner-only, in the write transaction, audited as `admin_grant_changed` (`:187-200`).
- **Authority:** counts only where the door dispatched the request (`WithAdminDispatch`; `store/permissions.go:289-310`). A direct REST call by the same agent holds nothing (`TestGrantedAgentDirectRESTUnchanged`).
- **Door:** 45 catalog actions (`admin_actions.go:99-157`). The gate is per action:
  - **Direct** (runs at once, audited as the agent): list/rename/create members; set voice or invite brakes; list credentials and hooks; list/create/rename channels; set channel default; restore channel; **add a channel member**; set topic; create member link (clamped to 5 uses, 7 days); list/close links; list joiners; pause invites; get join settings; get permissions; list/get/update reports; **export the audit log**; list bans.
  - **Approval** (a human decides in the agent's approval channel): disable, enable, hide; revoke credentials, hooks; set channel visibility; archive; remove member; set member rights; disable joiners/invitees; resume invites; set join settings; set permissions; ban/unban; remove message.
- **Self-protection:** an action targeting the agent itself is refused; an action changing the approval channel is refused there; the approval text is rendered by the server (`ai-administrators.md` 3.5).
- **What the owner accepts by granting:** direct `add_channel_member` into any private channel (design 5.1 calls this "the widest direct action"); direct `export_audit` if `read_audit_log` is granted; direct `create_member_link`.
- **Reauth:** the recent-auth gate waves an agent through because an agent has no session (`operator_auth.go:507-515`); the compensating control is the approval gate, which does not apply to `direct` actions.

### 7.5 Where "agents are first-class" has gaps today

1. **No member-like grant exists for an agent.** Rows 1-6 and 12 are not agent-grantable (`permission.go:130-145`). An agent that should create a test channel needs an operator to add it, or an AI-administrator grant of `manage_channels` (all channels). There is no "create channels it will own" grant. For test agents this means setup runs as a human operator.
2. **Agent restrictions are encoded as refusals, not as permission cells.** `denyAgent*` is a list of route wrappers (`authz.go:44-52`). The next route added by an engineer defaults to `accessAuthenticated` with no agent decision unless the author remembers; the structural tests list agent-restricted routes only as far as `TestEveryRouteHasARow` and the isolation agent rows (`e2e/isolation/agents.go`).
3. **Agents see two surfaces for the same action.** An agent may call `POST /v2/channels/{c}/messages` over REST with the same manifest gate as MCP. Parity is real (ADR-001) but the REST path is audited under the route pattern, MCP under `mcp:<tool>` (`authz.go:248-250`); a reader of the audit must know both.
4. **Hooks are an agent identity path with no per-call capability test beyond the manifest** (`hooks.go:229-253`): a hook bound to an agent spends the agent's budget, as designed.
5. **Static MCP tokens** are a credential kind with no expiry and no row; revocation is "disable the agent or remove the flag and restart" (G14).
6. **Act-as of an agent** is allowed to any operator holding `act_as_members` and inherits the agent's grants (G03).
7. **Per-channel grants are by channel id and the manifest is replaced wholesale** (`PUT`), so widening one channel is a read-modify-write by a human; there is no scoped "add one channel" call (UNVER: I did not read the manifest CLI for a patch form).

---

## 8. Gap and risk register

Severity scale: **Critical** exploitable now with large impact; **High** a path that defeats an advertised guarantee or an owner's stated intent; **Medium** a bounded or conditional weakness, or a missing guard that the design promised; **Low** hardening; **Info** a boundary to be aware of.

Ranked. "Existing test" lists tests that pin the neighbouring behaviour, not necessarily the gap.

| ID | Rank | Severity | Description | Evidence | Existing test | Missing test |
| --- | --- | --- | --- | --- | --- | --- |
| **G01** | 1 | **High** | **Member-initiated admission and channel creation are rate-limited, not policy-limited, and invisible to owners.** Under the default Group document any member can create channels (10/day) and member links (5 open, 20/hour); every person they bring in arrives able to do the same (`may_invite = 1`); no total cap, no depth bound, no owner notification or approval, no way for the owner to read the effective limits in the permissions document. This is #2256. | `store/members.go:249-332`; `channels.go:68-69`; `store/invites_v2.go:196-238`; `store/invites.go:75,526,919`; `invite_limits.go:69,96`; section 6 | `TestCreateChannelV1Limits` (`channels_v1_test.go:437`), `TestCreateChannelV1ConcurrentBounds` (`channels_v1_atomic_test.go:208`), `TestMemberLinkAllowanceRoute` (`invites_v2_test.go:338`), `TestInviteCreateLimitedPerPrincipal` (`invite_limits_test.go:224`) | A test or a design decision that a person admitted by a member link starts without `make_member_links`, or that growth beyond N per period raises an owner-visible signal; a lifetime cap on channels/links per person |
| **G02** | 2 | **High** | **Personal-server intent is not the default.** ADR-014's own context names alpha a personal server; a new server runs Group; nothing at install or first sign-in proposes the choice, and no warning fires for "invite-only label with member-issued links". | `permission.go:186-203,268-273`; `store/permissions.go:905-935`; `permission.go:357-377` (two warnings only) | `TestPersonalPresetApplies` (`permissions_suspension_test.go:291`), isolation preset phase (`e2e/isolation/preset.go`) | A test that a fresh server's `GET /v1/permissions` carries a warning (or a field) when member links and directory are on and open sign-up is off |
| **G03** | 3 | **High (potential live privilege escalation; unconfirmed)** **[Closed: #2286, reproduced by `TestActAsMintDoesNotEscalate`, then fixed]** | **An operator holding `act_as_members` (default on) can mint a credential for an AI administrator agent and use the door with the agent's grants**, including `read_audit_log` (direct export, no approval, which the operator itself lacks by default) and `change_server_settings` reads. `POST /v1/principals/{id}/credentials` guards only against an owner target; no check on target kind or on the target's grants; the dispatch path inherits whatever credential reached the door and checks no provenance. This contradicts ADR-010 D4 as restated in the AI-admin design ("grants never exceed the granter"; "only owners grant") and the "stolen token" analysis, which assumes the token is the agent's own. `act_as_members` is documented as "any person or agent who isn't an owner" (`admin-roles.md` 4.1), so the credential issue itself is by design; the **inheritance of agent grants by a lesser operator** is not addressed in the design (UNVER: not found in `ai-administrators.md` section 5). | `credentials.go:33-107` (only `ownerProtected`); `store/credentials.go:181-228`; `admin_dispatch.go:121-150`; `mcp_auth.go:601-608`; `admin_actions.go:140` (`export_audit` direct) | None found: `e2e/isolation/aiadmin.go` and `web/e2e/49-ai-admin.spec.ts` do not mint a credential for the agent as an operator | **Test:** operator without `read_audit_log` issues a credential for an AI admin granted it and calls `export_audit` through MCP; expected today: success (confirming), desired: refusal. Then decide the rule (refuse agents with grants as act-as targets, or require the operator to hold every permission the agent holds). |
| **G04** | 4 | **Medium** **[Closed: #2306, #2316; `TestEveryAuthorityRouteReadsItsPermissionInTx`]** | **Several authority writes check their permission only at the route guard, not inside the write transaction.** ADR-010 D7 as restated in `store/permissions.go:405-410` and `admin-roles.md` 7.1 says each write re-checks in the store. Present in tx: channel creation, member link creation, standing for member/net/rename writes, sign-in links, voice and DM brakes, invite closure, permissions write, DM settings. **Absent in tx:** credential create/rotate/revoke (`act_as_members`, `manage_members`), hook create/revoke, disable/enable/hide, manifest write (non-owner path), join settings (`change_server_settings`), audit export, bulk hide. A permission removed between the guard and the write is not seen. Window is one request; consequence is one credential or hook which `issued_to_others` lists for the owner. | `store/credentials.go:181-228` (no permission read); `store/hooks.go:110-147`; `store/disable.go:164-205`; compare `store/sign_in_links.go:211` and `store/members.go:307-332`; `authority_guard_test.go:54` requires only that a permission be named somewhere | `TestPutPermissionsRace`, `TestManagerAddConcurrentWithRevokeManages`, `TestOperatorOrSelfDecidedInTheStore` (`permissions_restricted_test.go:653`), `TestOwnerPromotionBetweenPrecheckAndBodyWriteIsForbidden` (`owner_protection_race_test.go:28`) | A race test per unguarded write: remove `act_as_members` / `manage_members` between guard and tx; a structural test requiring every `accessPermission` route's store call to read the permission in tx or be listed with a reason |
| **G05** | 5 | **Medium** | **Stale channel authority.** A channel's creator keeps `manages = 1` and `can_decide = 1` for life; switching off `create_*_channels`, applying Personal, demoting, or braking the person does not clear them. A member-made channel later used as an approval channel, or populated with agents by an operator, has an approver and a moderator the owner never chose. | `store/members.go:185-197`; `store/roles.go:420-505` (demotion reports managed channels, does not revoke: `TestSetRoleReportsManagedChannels`, `store/roles_test.go:764`); `admin-roles.md` 4.2 | `TestCreateChannelV1Creator` (`channels_v1_test.go:317`), `TestSetRoleReportsManagedChannels` | Test and decision: after the preset change, existing creator-managers keep rights (document it) or are listed to the owner (as `issued_to_others` is) |
| **G06** | 6 | **Medium** **[Closed for AI-admin approval channels: #2307; and #2287 checks the action's permission at decision time]** | **Approval deciders are whoever holds `can_decide` in the channel; role is not consulted.** If an owner picks a member-created channel as an AI administrator's approval channel, that member is a decider of `set_permissions`, `disable_member`, etc. Nothing in the manifest write checks the deciders of the approval channel. | `store/approvals.go:456,492`; `store/manifests.go:93` (`grantsRead` only); design "approval channel (existing or new)" | `TestAIAdminDecisionNeverCountsFullChain` (`approvals_ai_admin_test.go:29`) (covers the agent as decider, not a member) | Test: manifest write with an approval channel whose deciders include a non-operator member is refused or warned |
| **G07** | 7 | **Medium** | **Operators can read any private channel by adding themselves; default on.** `manage_channels` gives operator standing; a new member sees full history (ADR-013 D3). Audited as `member_added`, visible in the roster, not blocked. ADR-017 records this as the reason DMs are not channels. On a server sold as private (Personal) this is the main trust assumption in an operator. | `auth.go:485-540`; `store/members.go:396-412`; ADR-017 Context | isolation `restricted.go` (restricted operator denied); no test asserts the default is intended | Decision, not a test: should an operator be able to enter a private channel without the owner being told? |
| **G08** | 8 | **Medium** | **`AuthOff` removes every route class.** Explicit host choice, fail-closed default; but `--auth off` plus a network listener is an open server, and `/mcp` still requires a credential. | `auth.go:51-53,387-390` | `TestAuthOffStartsNoRecheck` (`disable_test.go:342`) | None needed beyond a startup warning test (UNVER: not searched) |
| **G09** | 9 | **Medium** **[Partly: #2261, kept sign-ins need fresh proof to decide]** | **Recent-auth gate is bypassed by any non-session credential.** An act-as credential issued for another operator is a script credential (no renew, no idle), so `POST /v1/principals/{id}/credentials` etc. can be called with it without a recent proof. Accepted as "S15" in the design; the effect is that the TOTP step of a target operator is not a barrier to an operator with `act_as_members`. | `operator_auth.go:507-515` | `TestRecentAuthClass` (`operator_auth_test.go:671`) | Test documenting that the bypass is limited to script credentials issued by `act_as_members` |
| **G10** | 10 | **Medium** **[Pinned: #2307 build test]** | **AI administrator `direct` actions are the widest unapproved surface:** `add_channel_member` (any private channel), `export_audit`, `create_member`, `create_member_link`, `set_channel_topic`. Owner decides per agent by `--require-approval` or by not granting. | `admin_actions.go:99-157`, `ai-administrators.md` 5.1 table | `TestAdminCatalogMatchesRouteTable`; isolation `aiadmin.go` (direct refusals and door reads) | A test that `export_audit` and `add_channel_member` are the only direct actions that widen read access, so adding a third fails the build |
| **G11** | 11 | **Medium** | **Admission and issuance are not separately expressible per person or per period.** Cells are on/off; the allowance and the daily cap are constants or host flags outside the document. | `cmd/conchd/main.go:353`, `channels.go:68-69` | none for policy | Tied to G01 |
| **G12** | 12 | **Low-Medium** | **Revocation latency in media.** A token is valid 15 s plus ~60 s at LiveKit; a connected participant stays until conchd removes it; removal runs on membership loss, disable, permission loss, but a LiveKit outage delays it. Bounded by presence polling. | `livekit/token.go:28-31`, `voice.go:29`, `voice_presence.go:2825,2949` | `voice_camera_revoke_test.go`, `voice_share_revoke_test.go`, `voice_permissions_test.go`, isolation `voicegates.go` | None (bounds are measured in isolation `revoke.go`) |
| **G13** | 13 | **Low-Medium** | **Static MCP tokens are a non-revocable-by-id, non-expiring agent credential path** (deprecated). | `mcp_auth.go:618-661` | none found that pins revocation of a static mapping (UNVER) | A test that the flag is refused or warned on in required auth |
| **G14** | 14 | **Low** | **Denial audit rows are coalesced**, so an investigation cannot count denials exactly (the row carries a count). | `auth.go:615-630` | `TestInviteRefusalAuditIsBounded` | A test pinning the count field on a general denial (NOT FOUND) |
| **G15** | 15 | **Low** | **Agent restrictions are route wrappers, not a matrix.** A new `accessAuthenticated` route has no agent decision unless its author adds a wrapper. | `routes.go` (about 20 wrappers), `authz.go:809-863` | isolation agent rows (`e2e/isolation/agents.go`) cover every existing route | A structural test: every route under `accessAuthenticated` is listed as agent-allowed, agent-refused (with wrapper), or manifest-gated |
| **G16** | 16 | **Info** | **Mobile app authorization: NOT FOUND.** Only spikes and design. | `spikes/mobile`, ADR-016 | n/a | n/a (PLAN) |
| **G17** | 17 | **Info** | **`enforcedPermissions` honesty.** The server refuses a change to a cell whose permission it does not enforce. | `permissions.go:54-62,280-322` | `TestEnforcedPermissionsAreHonest` (`permissions_test.go:765`) | None |

### 8.1 Cross-cutting risks you asked about

| Risk | Status | Evidence | Test |
| --- | --- | --- | --- |
| Privilege escalation, operator -> owner | Blocked: owner-only role route; owner protection in handler and store; owner-mark set revokes target's credentials and hooks | `store/roles.go:371-398,454-470`; `ownerProtected` (`auth.go:265-290`) | `TestSetRoleOwnerMarkRevokesEverything` (`store/roles_test.go:634`) |
| Escalation, member -> operator permission | Blocked: fixed cells, `Validate`, store re-check | `permission.go:146-170`, `PutPermissionsRequestV1.Validate` | `TestPutPermissions` |
| Escalation, operator -> broader operator (via act-as) | **Closed** for agent targets by #2286 (was G03); not applicable to human operators (one operator column) | 4.1 | `TestActAsMintDoesNotEscalate`, isolation `actAsCannotEscalateRow` |
| Escalation, restricted operator via a channel it creates | Closed: standing is by permission | `store/members.go:368-432` | `TestRestrictedOperatorManagerHasManagerStanding` (`permissions_restricted_test.go:152`), isolation `restricted.go` |
| Cross-channel privacy | Membership boundary, uniform 404, visibility predicate for reads, `TestOnlyAudienceGoReadsMessageRows`; isolation matrix with two groups | `members.go:38-85` | `e2e/isolation` (`matrix.go`, `sockets.go`, `media.go`), `visibility_guard_test.go:31`, `store/audience_test.go:493` |
| Cross-channel privacy via operators | **By design open** (G07) | | |
| Stale capabilities | Rights are read per request; sockets re-check credential every 30 s; manifest narrowing drops subscriptions; channel manager grant is **not** revoked by permission loss (G05) | | `TestManifestChangeDropsRevokedSubscriptions`, `TestSocketRechecksItsCredential` |
| Permission-change races | Document write CAS; channel create and link create re-check in tx; credential/hook/disable did not (G04), **closed by #2306, #2316** | | `TestPutPermissionsRace`, `TestCreateChannelV1ConcurrentBounds`, `TestOpenChannelsRaceAccountJoins` (`join_race_test.go:42`), `TestEveryAuthorityRouteReadsItsPermissionInTx` |
| Disabled accounts | Credentials revoked, sockets and voice dropped, hooks stop, invites by a disabled maker invalid, sign-in links dead by generation | `disable.go:46-138`, `hooks.go:206-209` | `TestDisableClosesSocketsEndToEnd`, `TestDisabledPrincipalHooksStop` (`disable_test.go:431`) |
| Invite redemption | Rate limited before work; maker standing re-read in tx; permission loss suspends; joiner gets `may_invite = 1` (G01) | `store/invites.go:811-1000`, `redeem_v2_recheck_test.go` | `TestRedeemV2RechecksAfterHashing` (`redeem_v2_recheck_test.go:19`), `TestRoleChangeSuspendsMemberLinks` |
| Live connection revocation | Covered for channel sockets, events sockets, person stream, voice presence, media | I14, I15 | see I14 |
| Hidden or removed principal | Hide disables first; role route refuses hidden; resolver does not check hidden (hide revokes credentials by disable) | `principals_admin.go:162`, `roles.go:32` | `hide_members_test.go` (reads); UNVER for the resolver path |

---

## 9. Recommendations (prioritized)

These are inputs for the next two documents in this series. Nothing here is built.

### P0, decide before more people are admitted to alpha

1. **R1 (G01, G02).** Decide what an ordinary member may do on a personal-intent server, and make it the **default of a mode the owner chooses at first run**, not a post-hoc preset. Minimum: apply Personal on alpha today (an owner action, no code), and make `GET /v1/permissions` return a warning when `make_member_links` is on for members while open sign-up is off (the missing direction of `open_signup_on`). **[2026-12-06: Nick decided on an open or restricted choice at setup (D1) and that alpha is unchanged (D6). The warning stands. 03 §4, phase B1.]**
2. **R2 (G03).** **[Done: #2286.]** Reproduce G03 as a failing test, then close it. Smallest rule that preserves "act-as a person": an act-as credential for an **agent that holds `Permissions`** requires the issuer to hold every permission in that agent's grant, or is refused. Do not rely on "the owner will not do that": operators hold `act_as_members` by default.
3. **R3 (G01).** Separate **who may admit** from **who may invite socially**. Smallest viable form: a member link made by a non-`manage_members` person lands the joiner as a member with `may_invite = 0` (a brake the owner can lift), and every member-made link raises one owner-visible event (notification feed or audit digest). This stops the viral chain without removing links. **[2026-12-06: the joiner brake is declined (D2: new members can invite, no lockdown by default). The restricted setup choice and link requests replace it: 03 §3.2, phases B1 and B2.]**

### P1, close the stale and race gaps

4. **R4 (G04).** **[Done: #2306, #2316.]** One store helper, `requirePermissionTx(ctx, tx, actorID, perm)`, called in the write transaction of every `accessPermission` route's store function; a structural test beside `TestEveryPermissionIsChecked` that fails when a route class names a permission its store function does not read (or lists a reason).
5. **R5 (G05).** Decide the lifetime of creator-manager and creator-approver rights. Options: keep, but include a creator's managed channels in the answer to a preset change (as `issued_to_others` is returned); or make `can_decide = 0` for creators unless the channel is an approval channel. Either way, record it in the ADR.
6. **R6 (G06).** **[Done: #2307.]** When an AI administrator's `Admin.ApprovalChannelID` is written, validate or warn on its deciders (every `can_decide` member must hold `manage_members`, or the response must list non-operators who can decide).
7. **R7 (G11).** Put the numbers in the document: the allowance, the daily channel cap and the per-hour link cap become fields the owner can read (and, if wanted, change) in the permissions answer. The host flag becomes a ceiling.

### P2, agents and first-class citizenship

8. **R8 (G15, 7.5).** Replace the pile of `denyAgent*` wrappers with a declared per-route agent policy in the route table (`agent: allowed | manifest | refused`), pinned by `TestRouteTable`, so the agent surface is a table, not a convention.
9. **R9 (7.5).** Give test and integration agents a first-class way to do what a member does, without making them operators: an agent-grantable `create_channels` (own channels only, no `can_decide`, no `manages` on others) and a documented fixture identity for e2e agents. This keeps agents out of `manage_channels`, which today is the only way to give an agent a channel to work in.
10. **R10 (G10).** **[Done: #2307.]** Make the set of `direct` AI-admin actions that widen read access (`add_channel_member`, `export_audit`) the subject of a build-time test, so the owner's mental model ("direct = cannot widen what I can see") is machine-checked.

### P3, hygiene

11. **R11 (G13).** Remove static MCP tokens or give them an expiry and a revoke-by-id.
12. **R12 (G14).** Add a test that pins the denial-coalescer count field so audit consumers can rely on it.
13. **R13.** Add a one-page "who can do what by default" table to `docs/manual.md`, generated from `schema.Permission.Default` and `PresetMemberPermissions`, so the reading in section 3 cannot rot.

### What this document does not recommend

- Custom roles. ADR-014 decided fixed roles with configurable permissions; nothing found here shows that choice failing. The gaps are in defaults, caps, provenance and the agent surface, not in the role model.
- Per-person overrides that grant. ADR-014 section 5 rejects them; the incident does not need them.

---

## Appendix A. Route table by access class (as of `5a01e69f`)

Counts from `routes.go`: about 205 entries. Classes (`auth.go:58-96`):

| Class | Count (approx.) | Examples |
| --- | --- | --- |
| `accessExempt` | 17 | `GET /healthz`, join, invite preview/redeem, login, password reset, sign-in-link preview/redeem, hook ingest, `/mcp`, `login/totp`, `setup/redeem` |
| `accessAuthenticated` | ~127 | messages, reactions, sessions, runs, DMs, calls, voice, files, own credentials, notifications, admin door |
| `accessOperator` | 10 | `GET /v1/permissions`, `GET /v1/join/settings`, `GET /v1/invites/settings`, `GET /v1/dms/settings`, reports |
| `accessOwner` | 2 | `PUT .../role`, `POST .../issued/revoke-all` |
| `accessChannelManager` | 12 | rename, topic, members, bans, voice participant removal, message removal |
| `accessOperatorOrSelf` | 3 | rename principal, get manifest, revoke-all credentials |
| `accessPermission` (`.needs`) | 37 | one row per permission above |

(Counts are from reading, not from a script; the authoritative count is `routetable.Read` in `e2e/internal/routetable`, which the isolation run checks on every run.)

## Appendix B. Files read for this inventory

`pkg/schema/permission.go`, `pkg/schema/agent_manifest.go`, `internal/server/{routes,auth,authz,permissions,channels,channel_join,members,invites,invites_v2,invite_limits,credentials,disable,roles,hooks,voice,private_call_media,mcp_auth,admin_actions,admin_dispatch,directory,preview,operator_auth,ws,tickets,join}.go`, `internal/server/store/{permissions,members,invites,invites_v2,credentials,resolve,roles,manifests,hooks,disable,guest_policy,sign_in_links}.go`, `internal/server/livekit/token.go`, `e2e/isolation/{routes,preset,restricted,aiadmin}.go`, `web/src/admin/permissions.ts`, `web/src/App.tsx` (grep), `internal/cli/tui/community.go` (grep), `desktop/README.md`, ADR-013, ADR-014, ADR-017, `docs/design/admin-roles.md`, `docs/design/ai-administrators.md` (sections), `docs/design/permission-preview.md` (headings).
