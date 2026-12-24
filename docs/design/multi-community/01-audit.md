# 1. Current-state audit: where one server equals one community

Part of [multi-community-instances.md](../multi-community-instances.md). Facts are as of
`main` at `8019e687` (2026-12-16).

**Method.** Four read-only sweeps of `main` covered the store, authorization, transport,
media, files and clients, and the ADRs and issues listed in §1.13. Every `path:line`
below was read by a sweep. Fifteen of them were re-read by hand (marked †). The
independent technical review of PR #3022 re-checked 34 citations and found them accurate.
It also found gaps in identity coupling and fleet tooling; revision 2 adds them in §1.15
and §1.16. A citation is a fact about the code. Anything written as "inferred" is a
reading, not a fact. Nothing here was run.

**Summary.** No table, route, token, socket, room name or client key carries a community.
"Community" in the code today means "every member row in the one database", which is
exactly the model ADR-013 decided. A few things are already safe for more than one
community: content-addressed blobs, random IDs for DMs, calls and push registrations,
high-entropy hashed secrets, and per-channel authorization. Everything else is
server-scoped.

**The store is not a clean one-community unit** (§1.15). Community data and identity are
interleaved:
- credentials are referenced by foreign key from ten community tables;
- owner protection counts live credentials;
- sign-in gates branch on the principal's role.

Any multi-community design must either rewrite those paths or keep a credential row per
community.

## 1.1 Decisions that pin single tenancy

| Where | Text | Effect |
| --- | --- | --- |
| `docs/adr/ADR-000-charter.md:33` † | "No multi-tenancy. One binary = one org." | Explicit non-goal; reopening needs a new ADR with new evidence (ADR-000:113). |
| `docs/adr/ADR-000-charter.md:79` | D12 "… Single-tenant." | Locked table. |
| `docs/adr/ADR-013-one-community-model.md:16`, `:47` | "single tenancy (one server is one community)"; Decision 1 "One server is one community. Every account is a member of it." | The decision this design amends. ADR-013 never weighed tenancy: its rejected alternatives (`:76-82`) all assume one community. |
| `docs/design/community-model.md` §13.8 | "Promises no isolation … separate servers for anything stronger." | Separate instances were the isolation answer. |
| `docs/adr/ADR-002-single-binary-sqlite.md:36` | Single-writer throughput "acceptable for the target scale (one org)". | Capacity premise to re-measure (§8). |
| `docs/adr/ADR-009…:86`, ADR-010 `:75`, ADR-014 `:27`, ADR-017 | Each restates "single tenancy … unchanged". | Each needs a one-line amendment (ADR draft). |
| `docs/adr/ADR-023-server-chatbots.md` (Alternatives) | Rejects a shared multi-tenant bot worker as "against the single-tenant model"; one worker per trust domain. | Holds under this design if the *instance* is the trust domain (§3.1). |
| `docs/design/sign-in-friction.md` §3 (PR #2986, accepted 2026-12-16) | "One server, one trust domain. Servers never trust each other." Rejects cross-server identity (C5). | Shared identity must live *inside* one server, not across servers. This is the strongest argument against federating identity across today's separate instances (option A + shared identity). |
| `ROADMAP.md:371` | "Single-tenant still holds — one binary = one org." | Roadmap change needs Nick's sign-off. |

## 1.2 Schema and store

| Finding | Evidence |
| --- | --- |
| 75 named migrations; `PRAGMA user_version` = count; a newer DB is refused | `internal/server/store/migrations.lock:75` †, `store.go:47-48`, `:1788-1796` |
| One DB file `<data>/conch.db`; data dir from `--data`/`CONCHD_DATA` | `cmd/conchd/main.go:705`, `:369` |
| **No table has a community or tenant column; no `communities` table** | whole of `store.go:51-1545` and split migration files |
| Almost every PK is `INTEGER PRIMARY KEY` (sequential rowid): principals, channels, messages, audit_events, approvals, credentials, nets, voice_rooms, sessions, runs, invites, files … | `store.go:57` †, `:63` †, `:68`, `:78`, `:111`, `:193`, `:279`, `:335`, `:457`, `:623`; `channel_file_autoincrement_migration.go:11` |
| Random IDs already: `dm_conversations.id` (53-bit), `private_calls.id`, `push_registrations.id` | `store/dm.go:222-233`, `store/private_call.go:193`, `push_registrations.go:163` |
| Server singletons: `server_settings` (k/v), `server_mode` (`CHECK id=1`), `setup_choice`, `translation_state` | `store.go:650` †, `:988` †, `setup_choice_migration.go:46`, `translation_migration.go:71` |
| One permissions document `role_permissions(role, permission)`; revision in `server_settings` | `store.go:1086` †, `store/permissions.go:40`, `:117` |
| Server-wide uniqueness: `principals.name`, `channels.name` (plus case-fold and confusable skeleton keys), `principals.external_ref`, `voice_rooms.room_name` | `store.go:58`, `:64`, `:681-710`, `:922-949`, `:1437`, `:339` |
| "Member" = every human, enabled, unhidden, non-guest row | `store/community.go:68` † (`memberPredicateSQL`), `:87` † (`isMemberTx`) |
| FTS tags rows `'c'||channel_id`; IDs renumbered means an index rebuild | `store.go:577-583` |
| Avatars stored as PNG bytes, one per principal | `store.go:1445-1454` |
| No human display name or bio; one `principals.name` | `store.go:57-58`; agents have `agent_manifests.display_name` (`:175`) |
| Blocks per (owner, blocked); no friends table | `store.go:1321-1328` |
| DMs keyed by principal pair; trigger requires two humans; server-wide `dms_enabled` | `dm_migration.go:30`, `:41-43`, `dm_policy.go:60` |

## 1.3 Authorization

| Finding | Evidence |
| --- | --- |
| `principals.role` ∈ {operator, member} is one global column; `owner` is a global mark | `store.go:212` †, `:958` † |
| Last-owner check counts owners server-wide | `store/disable.go:47-52` |
| Route classes (authenticated, operator, owner, channel manager, permission …) enforced in `guard` | `internal/server/auth.go:58-86`, `:412` |
| `isOperator`/`isOwner` read the global role | `auth.go:186`, `:258` |
| Permission decision `principalHolds`: agents = manifest; owners = all; others = role cell minus brakes | `store/permissions.go:227-262` |
| Write-time recheck inside the transaction (`requirePermissionTx` and friends) | `permissions.go:366`, `:389`, `:427`, `:475` |
| `manage_channels` means seeing every channel on the server | `auth.go:228` (`channelSightFor`) |
| `see_member_directory` means `1 = 1`: everyone on the server | `store/directory.go:63` † |
| Channel membership minus bans is the content gate | `store/audience.go:1254`, `store/bans.go:36` |
| Act-as subset rule treats any server owner as trusted | `store/act_as_subset.go:41-46` |
| No sponsor concept in code (ADR-010 is owner mark + `manages`) | grep; inferred absence |

## 1.4 Credentials, sessions, MFA

| Finding | Evidence |
| --- | --- |
| Bearer `conch_` + 32 random bytes, only SHA-256 stored, unique across rows | `store/credentials.go:52-65`, `store.go:202` |
| **No issuer, audience or instance binding**; resolution is a hash lookup | `store/resolve.go:50`, `:96`; `auth.go:297-385` |
| Scopes `full`/`setup` only | `store.go:885` |
| `auth_generation` ends all of a person's credentials at once; kept sign-ins (`kept`, `device_name`) | `store.go:883-884`, `:1391-1392` |
| Operator TOTP sealed under one host key `CONCHD_TOTP_KEY`; **AAD binds the principal ID** | `internal/server/totp.go:82-83` †, `cmd/conchd/main.go:283-288` |
| TOTP policy is instance-wide env, fixed at start | ADR-012 `:17-22` |
| Recovery: requests, 10 codes, per-server rate limits | `store.go:1403`, `:1427`; ADR-018 |
| WS tickets and the pending-login HMAC key are per-process memory | `internal/server/tickets.go:66`, `login.go:365-374` |

## 1.5 REST, WebSocket and MCP

| Finding | Evidence |
| --- | --- |
| One route table, one `ServeMux`; version is a path prefix (`/v0`,`/v1`,`/v2`); no scope segment or header | `internal/server/routes.go:14-512`, `server.go:492-498` |
| Channels addressed by globally unique **name**, a few by `{id}`; principals, files, runs by global integer IDs | `routes.go:68-95`; resolver `store.ChannelByName` (`members.go:59-61`) |
| Server-wide settings routes: join, invites, DMs, translation, permissions, audit | `routes.go:255-263`, `:343-361`, `:412-461` |
| Discovery split over `/healthz`, `/v1/join` (`server_name`), `/v1/whoami` (role, owner, permissions, capabilities) | `server.go:750-779`, `join.go:219-233`, `auth.go:703-741` |
| One message hub, one events hub, one person hub | `server.go:443`, `:461-462` |
| Replay cursor `/v2/ws?after=` is the global message-id sequence | `ws.go:163-176` |
| Fan-out loops that reach **every** socket: rosters, permissions, directory | `events_ws.go:324-332`, `:382` †, `:425-449` |
| MCP: single `/mcp`; agent credential → principal, no community; tools name channels by name | `mcp_auth.go:590-614`, `mcp.go:189-948` |
| Admin door catalog is entirely server-wide | `admin_actions.go:204-277`, replay via the global mux `admin_dispatch.go:157-161` |
| Per-credential socket cap 32 | `socket_limit.go:17` |

## 1.6 Media (LiveKit)

| Finding | Evidence |
| --- | --- |
| One LiveKit URL, key and secret per process; every token signed with it | `internal/server/livekit/config.go:26-27`, `:80-89`; `token.go:112` † |
| Room name = prefix + 128 random bits; prefix per process, default `conch-` | `store/voice.go:156` †, `:178-181` |
| Participant identity `p<principalID>`: unique only within one DB | `internal/server/voice.go:33` † |
| No webhook; a poller lists **all** rooms on the LiveKit and keeps its own by prefix; orphan sweep and restore delete by prefix | `voice_presence.go:861-894`, `:2763-2787`; `restore.go:26`, `:43` |
| Caps: 6 shares, 9 cameras per room | `voice_share.go:57`, `voice_camera.go:56` |
| Admin tokens (`roomList`, `roomAdmin`) are server-side, one minute | `livekit/token.go:79-85`, `:165-182` |

## 1.7 Notifications

| Finding | Evidence |
| --- | --- |
| One ntfy URL and two topics per process; bodies carry approval id, requester, channel, title | `approvals/ntfy.go:38-79`, `:101-127` |
| Recovery requests reuse the approvals topic | `ntfy.go:266`, `server.go:453-455` |
| Web Push only; one VAPID key and one wake budget per server | `push_registrations.go:61-125`, `push/sender.go:95` |
| Preferences per credential and (credential, channel); unread = `read_marks(principal, channel)` | `store.go:1255-1262`, `:1468-1477`, `:597-603` |

## 1.8 Files and search

| Finding | Evidence |
| --- | --- |
| Blobs content-addressed `<data>/files/<sha[:2]>/<sha>`; channel, DM and agent uploads share one store; a blob is freed when no row references it | `internal/server/files.go:25-84`, `store/upload_quota.go:211-218` |
| `GET /v2/files/{id}`: sequential id, but bearer-authenticated, `FileVisibleTo` checks, uniform 404, `no-store` | `files.go:443-522`, `store/audience.go:718` † |
| Avatars visible to anyone who "may know" the principal; with `see_member_directory`, that is everyone | `internal/server/avatars.go:356-376` |
| Quotas per principal, server-wide flags | `upload_quota.go:45-56`, `cmd/conchd/main.go:452-485` |
| Search is per channel (FTS5), visibility in the same SQL; DMs have their own FTS | `store/audience.go:593-627`, `dm_visibility.go:695` |

## 1.9 Approvals, audit, jobs, limits, metrics

| Finding | Evidence |
| --- | --- |
| One approvals manager; timers rehydrated on boot; approvals belong to a channel | `server.go:443`, `approvals/approvals.go:271-315` |
| One append-only `audit_events`, free-text actor and subject, **no hash chain**; `GET /v1/audit` exports the whole table | `store.go:78-95`, `internal/server/audit.go:26` † |
| All background jobs process-global (voice poller, sweepers, push sender, translation) | `server.go:635-721` |
| Server-wide redeem limiter `redeem_server_wide` (20/min) | `invite_limits.go:59`, `:96` † |
| One Prometheus registry, no community label | `metrics.go:160-205`, `:328-334` |
| No message-retention job | inferred from the job list |

## 1.10 Backup and restore

| Finding | Evidence |
| --- | --- |
| `ops/deploy/conch-backup.sh` = `sqlite3 .backup` of `conch.db` + archive of `files/` | `conch-backup.sh:116-145` |
| `conchd restore` with a `restore-pending` sentinel; restore invalidates every credential and link | `cmd/conchd/restore.go:17-44`, `restore.go:23-27` |
| Litestream optional and unknown to conchd; TOTP host key backed up separately | ADR-002 `:20`, `:30`; `main.go:285-286` |

## 1.11 Configuration

`CONCHD_*` env and flags (`cmd/conchd/main.go:369-493`) are all instance-wide: data dir, listen,
auth, server name, mode (ADR-011 temporary), TOTP key and policy, keep-signin, MCP static
tokens, ntfy, web dir, allowed origins, trusted proxies, metrics, push, translation and upload
limits. `server_name` is a single value reserved against principal names
(`server.go:123-127`, `store/rename.go:119-127`, `store.go:1632-1633`: "one store serves
one Server").

## 1.12 Clients

| Client | Finding | Evidence |
| --- | --- | --- |
| CLI/TUI | One token per normalized server URL in `credentials.json` (0600). **The path is kept** (the comment at `:34-35` says otherwise) | `internal/cli/credentials.go:30-50` |
| CLI/TUI | Server from `--server`, then `CONCH_SERVER`, then the only stored login; no `--community`; TUI bound to one server for life | `internal/cli/command.go:27-31`, `:784-803`; `internal/cli/tui/view.go:204-213` |
| CLI/TUI | The TUI's `[community]` tab is the server-wide directory | `internal/cli/tui/community.go:15-18` |
| Web | One token per origin under `conch.web.token` | `web/src/platform/browser/credentials.ts:12` † |
| Web | ~190 operations rooted at `/v1`/`/v2`; sockets to `location.host`; routes `#/c/<channel name>` | `web/src/platform/operations.ts:251-724`, `sockets.ts:11-12`, `route.ts:1-30` |
| Web | Unread map keyed by channel name; notification prefs keyed by origin+account; one service worker scope `/app/`, one wake tag | `App.tsx:106`, `api.ts:2799-2822`, `public/sw.js:30-41` |
| Web | Module-level caches survive an in-page switch (file names, approvals, shares, avatars, drafts, connection store) | `spoilerFiles.ts:75`, `useOpenApprovals.ts:71-98`, `voice/share.ts:236`, `state/draftStore.ts:4` |
| Desktop | Already multi-server: profiles = origin + bound principal (≤32); server rail; **refuses addresses with a path** | `desktop/main/profiles/store.ts:1-44`, `api/origin.ts:43` † |
| Desktop | A server switch stops media, closes sockets and destroys the renderer partition (this is what prevents cross-server leaks today) | `profiles/switch.ts:1-15`, `window.ts:18-23` |
| Desktop | One voice helper per app, one call at a time; PTT keys belong to the computer | `voice/supervisor.ts:1-24`, `voice/service.ts:78-83`, `:475` |
| Desktop | Rail unread badge not built yet | `web/src/platform/desktop/ui/ServerRail.tsx:281-282` |
| Voice (Rust) | One server and channel per process; base paths already work | `voice/conch-voice/src/cli.rs:344`, `voice/crates/conch-voice-api/src/client.rs:461-469` |
| Mobile | No production app in the repo; spike and design key profiles by origin; push registration per profile | `spikes/mobile/…/PushStore.kt:52-60`, `docs/design/mobile-notifications.md:216` |
| Links | `<origin>/app/#/invite/<code>` and `conch://invite?server=…&code=…`; the scheme link is a public contract (Nick's) | `web/src/route.ts:62-93`, `docs/design/linux-desktop.md:326` |
| Compat | Desktop allows an exact list of server releases via `/healthz`; no schema-version header on requests | `desktop/main/compat.ts:1-94`, `pkg/schema/health.go:9-17` |

## 1.13 Related work read

- ADRs 000, 001, 002, 007, 009, 010, 012, 013, 014 (and the Permissions V2 amendment draft),
  017, 018, 023; `community-model.md`; `permissions-v2/01–03`;
  `sign-in-friction.md` (PR #2986).
- Issues #962, #976, #964, #2265, #3003, #2257, #2989, #2888, #24, #758, #2141, #3016,
  #3013, #2145, #2895, #2147.
- Conch Cloud issues #78, #79, #60, #54, #62 and #16, and Cloud's architecture documents.
  These are not public. This document refers to them only by number and by what epic #3017
  says about them.

**Not accessed:**
- Cloud issues #56, #58, #59, #61 and #72.
- A Cloud planning branch linked from Cloud #54.
- The review thread of PR #2288 beyond what `permissions-v2/03-design.md` records.

**Not verified:** whether ADR-009, -010, -012, -017 and -018 were accepted by merge (their
text says "accepted when merged"; they are on `main`). The competitor reports in #3016 have
no measured figures yet.

## 1.14 What leaks first if two communities shared today's process

Ranked by how directly they leak:
1. **Authority.** `role`/`owner`, the permissions document, `server_settings` and the admin
   door are server-wide. Operators of one community would administer all of them.
2. **Directory.** The member predicate is "every human", so the member list, avatars,
   public channels, default auto-join and DM "everyone" span all communities.
3. **Outbound channels.** One ntfy topic carries every approval and recovery request. The
   audit export is the whole table.
4. **Names.** Unique channel and principal names leak existence by collision, and channels
   are resolved by name everywhere.
5. **Fan-out.** Permission and directory frames go to every socket. This is a timing side
   channel and would carry wrong content across communities.
6. **Media.** One LiveKit key and room prefix. Sweeps and restore act on every room.
7. **Sequences and limits.** Global message, file and principal sequences reveal volume.
   One redeem limiter lets one community starve another.

## 1.15 Identity is interleaved with community data (added in revision 2)

Found by the technical review (T-M1, T-M3, T-M4) and the security review (S-M5, S-M6, S-M8,
S-M11, S-M12). Lines marked † were re-read for this revision.

| Finding | Evidence |
| --- | --- |
| Ten community tables have `REFERENCES credentials(id)`: voice room holders, sessions, notification preferences, push registrations, channel notification settings, private-call caller, callee and holders, and call media | `store.go:377` †, `:460` †, `:769` †, `:1256` †, `:1282` †, `:1469` †; `private_call_migration.go:15-16` †, `:43` †; `private_call_media.go:27` † |
| 21 non-test store files query `credentials` (notifications, sessions, voice, private calls, approvals, audience, roles, guests, push, disable, act-as) | technical review count; not recounted |
| A credential is live only if its generation equals the principal's | `store/resolve.go:23` † (`currentAuthSQL`) |
| Owner protection counts owners' **live credentials** | `store/disable.go:45-53` |
| Sign-in gates branch on the principal's role: TOTP required, operator session class, password-only | `internal/server/login.go:486` † and `:502-546` |
| Role changes revoke credentials: the owner mark revokes all; promotion revokes those with a push registration; demotion revokes kept ones | `store/roles.go:363-373` |
| Restore deletes every recovery code | `store/restore.go:178` † |
| `external_ref` is an operator-facing field: settable at create, filterable, conflict-checked | `internal/server/principals.go:38-48` †, `principals_admin.go:88` † |
| `LoginResponseV1.principal` is required for `signed_in`; `CredentialV1.principal_id` is required | `pkg/schema/auth.go:371-384` †, `pkg/schema/credential.go:69` † |
| These root routes already exist and are default-scoped: `/v1/notifications/pending` (and v2), `/v1/push/*`, `/v1/login*`, `/v1/reauth` | `routes.go:239-240` †, `:286-290` †, `:429` †, `:448` †, `:508` † |
| A database newer than the binary is refused at open | `store.go:1792` † |
| `conch approve <id>` takes a bare integer; ntfy bodies say only `Approval %d` | `internal/cli/command.go:215-216`, `approvals/ntfy.go:113` † |
| Decision and door-run routes take community-local integer ids | `routes.go:356`, `:488` |
| Process budgets: `avatarDecodeSlots = 1`, `mcpLargeRequestSlots = 2`; push limiter keyed by principal id plus one global bucket | `avatars.go:45`, `mcp_auth.go:110`, `push/limiter.go:42-45` |
| `store.Open` sets no connection-pool cap | `store.go:1664-1670` |
| Static MCP tokens map to community-local principal ids | `cmd/conchd/main.go:185`, `mcp_auth.go:621` |

## 1.16 Fleet tooling for separate instances (added in revision 2)

The first revision did not cite this, and so understated option A (technical review
T-M10). Today one droplet already runs several instances with:

| Capability | Evidence |
| --- | --- |
| A systemd template unit per instance | `ops/deploy/conchd@.service` |
| One command to add an instance: name, port, env, a LiveKit key pair and room prefix `<name>-` on the **shared** LiveKit, a TOTP key, Caddy block, operator bootstrap | `ops/deploy/add-instance.sh:258-260`, `:538` † |
| List and remove instances | `ops/deploy/list-instances.sh`, `remove-instance.sh` |
| One command that upgrades every selected instance: a checked pre-upgrade backup each, then repoint, restart and health-check each | `ops/deploy/conch-upgrade.sh:2-16` † |
| **Per-instance rollback** (`--rollback <instance>`), replacing that instance's data with its pre-upgrade backup only if its schema changed | `conch-upgrade.sh:3`, `:18-26` † |
| A nightly backup timer per instance | `ops/deploy/conch-backup@.timer:5` †, `add-instance.sh:548` |
| Per-instance cgroup limits (`MemoryMax=512M`, `CPUQuota=50%`, …), **staging-class instances only**; production instances get none by default | `add-instance.sh:545-546` † (the plan message), `:865-873` † (the drop-in installed only for `--instance-class staging`), `conchd-staging.conf:3-6` † |
| Per-instance restore | `ops/deploy/conch-restore.sh`, `cmd/conchd/restore.go` |

What separate instances still cost:
- a sign-in, an MFA enrolment and a kept sign-in per instance on every device;
- client-side aggregation, since there are no background unread counts for other profiles
  yet (`ServerRail.tsx:281`);
- one idle `conchd` per community (unmeasured);
- a DNS name and Caddy block per instance.

Upgrades, backups and LiveKit sharing are already automated.
