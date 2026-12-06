# Design: a local MCP endpoint in the desktop app, for the person's own assistant

- **Status:** Draft, revision 4, 2026-12-06. Nothing here is decided. Revision 2 answered the security review of revision 1 (a narrow BLOCK: B1 to B4 and S1 to S8); revision 3 answered the re-review (thread replies, who may mint, and seven smaller points); revision 4 folds in the four non-blocking notes of the third review, which passed. All are listed in §10. The recommendation in §2 needs Nick's sign-off, and so does the ADR draft it brings ([ADR-020](../adr/ADR-020-personal-assistant-delegation.md), Proposed). The issue requires the security reviewer to pass this revision before any implementation issue is filed.
- **Issue:** [#2578](https://github.com/njdaniel/conch/issues/2578). Related: [#2265](https://github.com/njdaniel/conch/issues/2265) (permissions V2), [#1326](https://github.com/njdaniel/conch/issues/1326) (AI administrators).
- **Pinned to:** `main` at `56aa5139747d6fc742f96e1bb8eabf8de4c29221`. Every file and line in §1 is read at that commit.
- **Owner:** protocol-designer (this note, the wire shapes, the tool list); server-engineer (the assistant credential and its routes); web-engineer (desktop main, the switch, the indicator, the "via assistant" mark); cli-engineer (the bridge subcommand, if §3.4's recommendation holds); docs-agent (README, CHANGELOG).
- **Platforms:** v1 is **Linux and macOS**. Windows waits for a bridge that can prove who owns the pipe it connects to (§3.4).
- **Touches:**
  - [ADR-000](../adr/ADR-000-charter.md) D10 ("Agent identity: distinct principal type with a manifest"): clarified, not reversed (§3.11, ADR-020);
  - [ADR-001](../adr/ADR-001-mcp-native-architecture.md): a client may serve MCP for acts that only its device can do; every server act behind it is a REST route first (§3.10);
  - [ADR-012](../adr/ADR-012-optional-operator-totp.md) and its kept-sign-in amendment: unchanged; an assistant credential never counts as recent authentication (§3.11);
  - [ADR-017](../adr/ADR-017-local-direct-messages-and-calls.md) decisions 2 and 14: unchanged; the assistant reaches no DM and no call, and in v1 no whisper or net message either (§3.6, Q3);
  - [docs/design/linux-desktop.md](linux-desktop.md) §4 and §10, [windows-desktop.md](windows-desktop.md) §3: the "no unauthenticated localhost listener" rule (#775) is kept; the Unix endpoint reuses the runtime-directory rules written for the voice helper (§3.4);
  - [docs/design/mcp-endpoint.md](mcp-endpoint.md) and [agent-manifest.md](agent-manifest.md): conchd's `/mcp` keeps refusing everything but an agent's full-scope credential; its `read_channel` output gains the `via` mark (§3.3).

## 0. The design in five lines

1. **The server judges, the desktop is the door.** Message and channel acts run on conchd under a new **assistant credential**: the person's own principal, with a closed scope (`assistant`) that reaches an allowlist of everyday routes and nothing else, **holds no permission and no role standing**, sees and posts channel-wide messages only, is bound to the sign-in that made it, is listed with the person's sign-ins, revocable from any client, rate limited, and marked on every message and audit row it writes.
2. **The agent never holds a Conch secret.** It talks to a local endpoint in desktop main, a Unix socket in a verified 0700 directory, reached through a stdio bridge that holds nothing. Main holds the assistant credential in memory, makes the REST call from a fixed template, and returns a projected, redacted result. No TCP port is opened.
3. **Only what this device alone can do is local:** joining and leaving voice, mute and deafen, listing devices, and asking the person to share or stop sharing a screen. Anything that starts or redirects a transmission (a join, an unmute, a share) waits for the person's click in the app; anything that only takes away (leave, mute, stop) runs at once. There is no push-to-talk tool.
4. **Off by default, per profile, visible.** The person turns it on in the app with a fresh proof, approves each connection in a dialog that defaults to Deny, and sees an indicator for as long as one is connected. Turning it off, signing out, switching profile or quitting closes every connection and revokes the credential.
5. **Not a way around anything.** The assistant scope is refused at the middleware's one scope gate on every route not on its list (administration, approvals, credentials, re-authentication, tickets and sockets, DMs and calls, preview), refused again inside the deciding transaction of every approval, and every permission check of the caller answers false. An assistant can never decide an approval, so an AI administrator's request cannot be approved by the same AI acting as Nick.

## 1. Current state at `56aa5139`

### 1.1 Desktop main holds the bearer, and the page never sees it

- The signed-in identity lives in main's memory alone. "The token is a private field and has no getter that returns it other than capture(), which only the request executor calls, and voiceCredential(), which only the native voice service's Join and Retry call" (`desktop/main/api/session.ts:13-15`, `:171-183`).
- Main's `Service` answers the renderer "never a bearer, a challenge, a ticket or a proof" (`desktop/main/api/service.ts:1-5`). A credential in a sign-in answer is stripped (`strip`, `service.ts:91-97`). Secrets made for someone else go back once, for display, and are never logged or kept (`Service.display`, `service.ts:181-201`).
- Every IPC call passes one check, in a fixed order: caller (owned web contents, live main frame, exact origin, current document), name, rate, size and shape, then the function (`desktop/main/ipc.ts:1-12`, `checkCaller` at `ipc.ts:152-164`). The renderer cannot name a URL, header or method (`ipc.ts:10-12`).
- **The person's act is a browser-process fact.** `gestures.ts` reads only the OS input Chromium reports; "a script in the page cannot make one" (`desktop/main/gestures.ts:7-10`). IPC functions marked `gesture` run only right after such an act (`ipc.ts:214-220`, enforced at `ipc.ts:1096-1105`). Voice join and retry are gesture-gated (`ipc.ts:813-819`, `:834`); leave is not (`ipc.ts:823-833`); open-mic mode is gated, push-to-talk is not (`ipc.ts:846-857`); an unmute of the share's sound is gated, a mute is not (`ipc.ts:1008-1015`). **The microphone's unmute is not gated** (`voiceSetMute`, `ipc.ts:835`): the page may unmute without a fresh act. This design is stricter than the IPC layer for the assistant: an assistant's unmute always waits for the person's click (§3.7).
- **Sharing a screen ends in the OS picker.** The Share click arms an allowance (`shareArm`, `ipc.ts:967`; `desktop/main/share-allowance.ts:1-35`), and "the consent is the OS portal's picker, which the page cannot click through" (`share-allowance.ts:33-35`). Main answers exactly one display-media request with the source the portal's own picker returned (`desktop/main/display-capture.ts:1-7`).
- **Voice:** main is the one owner of the helper; the bearer is read at join time only and passed to the helper's environment, never to the renderer; while the screen is locked an unmute is refused and every start is muted (`desktop/main/voice/service.ts:1-25`).
- **The tray rule:** "there is never an invisible running session" (`desktop/main/tray.ts:13-18`). Losing the indicator with the window hidden mutes the helper and ends a live share.
- **Remote control is refused.** A packaged launch with `--remote-debugging-port` or `--remote-debugging-pipe` refuses to start unless `CONCH_DESKTOP_ALLOW_CDP=1` (`desktop/main/debugging.ts:1-10`, `:18-29`). The gate "is not a defence against a same-user attacker, who can set the variable too" (`debugging.ts:7-9`). The `runAsNode`, `NODE_OPTIONS` and inspect fuses are off (`desktop/build/electron-builder.config.json:12-21`), so the packaged binary cannot be run as a plain Node process.
- **Profiles are isolated.** Each activation has its own session, client, feeds and window; "a switch makes all of this anew and destroys the old" (`desktop/main/profiles/activation.ts:1-9`).
- **Credentials at rest.** A member's sign-in, and an operator's only when kept under ADR-012's amendment, is sealed in the vault (ADR-012 amendment, decision 6, `ADR-012:104`); an operator's ordinary sign-in is window-only and never written anywhere.
- **Local sockets and pipes already exist in the design.** The voice helper's events socket lives in `$XDG_RUNTIME_DIR/conch/<profile-id>`, mode 0700, with `lstat` checks on both directories, abstract sockets forbidden and the path length budgeted (`docs/design/linux-desktop.md:134`). On Windows the helper's events pipe is safe for a different reason: its name is random and the owner "never connects as a client to a pipe it did not create, so there is no server to impersonate" (`docs/design/windows-desktop.md:190`). libuv does not set `PIPE_REJECT_REMOTE_CLIENTS`, so such a pipe can be opened read-only over SMB where policy allows (`windows-desktop.md:186-191`). A localhost TCP listener was rejected by #775 (`windows-desktop.md:144`).

There is no local control surface today, and no way for a process outside the app to act as the signed-in person except by reading the vault or the process's memory, which a same-user process can do anyway.

### 1.2 conchd's MCP is for agent principals only

- `/mcp` resolves a **full-scope** credential and refuses any principal that is not an agent: "MCP is the agent front-end: a human's credential is not accepted here" (`internal/server/mcp_auth.go:601-607`). A token shaped like a stored credential is never honoured through the static map (`mcp_auth.go:615-620`).
- An agent's rights are its manifest (ADR-000 D10; `pkg/schema/agent_manifest.go:128-159` maps each tool to one capability). Agents are refused on voice ("agents do not use voice", `internal/server/voice.go:212-220`), on every DM and call route (`internal/server/provenance.go:37-42`), and cannot decide approvals.

### 1.3 The server has credential scopes, and one gate for them, with one side door

- `CredentialScope` is a closed vocabulary, `full` and `setup` (`pkg/schema/auth.go:182-200`). The middleware lets a non-full credential reach only its allowlist, "checked here once, beside expiry, so no route can forget it. A scope this code does not know reaches nothing" (`internal/server/auth.go:350-357`). Only the middleware resolves a non-full credential; every other resolver resolves full scope only (`internal/server/store/resolve.go:89-96`), through `currentAuthSQL`, which requires `c.scope = 'full'` (`store/resolve.go:15-23`). That is why `/mcp` refuses a setup credential today.
- **The side door: WebSocket tickets.** A ticket stands in for a bearer on a route that accepts one, and its redemption sets the caller **before and instead of** the scope gate (`auth.go:318-331`); the ticket's credential is then judged by `CredentialLive` (`internal/server/tickets.go:197-199`). A ticket minted by a scoped credential would carry the person's whole standing onto every socket. Tickets are minted by `POST /v1/ws-tickets` (`routes.go:36`).
- A credential carries `Session`, `IdleBounded`, `Kept` and `SelfMade` (`store/resolve.go:66-87`). The DM, call and person-stream routes refuse a credential the person did not make for themselves (`provenance.go:13-91`).

### 1.4 Where a person's standing is decided without `principalHolds`

The first revision said an assistant would hold "no permission" because the store's permission helper would refuse it. The review found three places where that is not enough, all verified:

1. **Announcement channels.** Posting in a `managers` channel is decided by `p.Role == RoleOperator || member.Manages` (`internal/server/store/channel_posting.go:78-81`), not by a permission. The origin comes from two places, not one: `requestPostingOrigin` (`internal/server/channel_posting.go:20-25`) for channel-wide and scoped posts (`internal/server/messages.go:544` and `:609`; `ScopedPost.Origin`, `store/audience.go:1078`), and, for **thread replies**, the store itself. `handlePostMessageV2` sends a reply to `postReply` (`internal/server/messages.go:539-541`), which asks `requestPostingOrigin` only for a file attachment (`messages.go:777-782`); `ReplyPost` has no origin field (`messages.go:810-812`), and the store derives `PostingAuthenticated` from the reader (`store/audience.go:953-956`). Anything but `PostingAuthenticated` is refused in a `managers` channel (`store/channel_posting.go:57-63`).
2. **Preview.** `GET /v1/channels` is previewable (`routes.go:55`): a caller holding `manage_members` and `manage_channels` may send `Conch-Preview-As` and read as another member (`internal/server/preview.go:19-28`, `:152-166`), which lists that member's private channel names.
3. **Voice presence** needs `use_voice` (`voicePresenceChannel` → `requireVoicePermission`, `internal/server/voice.go:234`, `:240-246`). `principalHolds` takes no request context (`store/permissions.go:227`), and permission checks also run for principals other than the caller in the same request (`HeldBy` in presence, `internal/server/voice_presence.go:636`), so "refuse in `principalHolds`" would either miss the caller or break the others.

### 1.5 Why "the person's own session, proxied" is dangerous here

1. **`humansOnly` admits any human credential.** The approval routes, decisions included, are `humansOnly(membersOnly(…))` (`internal/server/routes.go:442-445`). The handler's kind check (`internal/server/approvals_handlers.go:275-276`) is the only credential-related check for an ordinary approval; for a gated admin action the store also checks the deciding credential's provenance, the permission and that the decider is not the requester (`internal/server/store/approvals.go:622-668`). A credential of the person's, used by an AI, can decide ordinary approvals.
2. **A human holds their permissions whatever the credential** (`store/permissions.go:227-240`). An operator's bearer, proxied, is an operator.
3. **The re-authentication gate lets every non-session credential through** (`internal/server/operator_auth.go:518`: `!cred.Session` → next).

So whatever an assistant holds must be kept off those routes before the route's own class check runs, and kept out of every standing decision the routes it does reach make.

## 2. Alternatives weighed (the issue's question 1)

| Shape | What it is | For | Against | Verdict |
| --- | --- | --- | --- | --- |
| **A. A local MCP that proxies the person's session** | Desktop main exposes tools and makes each request with the person's own bearer; the desktop decides what the agent may do. | Smallest server change (none). Everything the person can do is reachable. | All enforcement client-side: one desktop bug and the agent has the person's whole standing, operator permissions included (§1.5 2). It can decide approvals (§1.5 1). It reads DMs, against ADR-017 decision 2. The server cannot tell the agent's acts from the person's: no mark, no separate revocation, no rate limit ("Humans are never limited", `agent-manifest.md:105`). | **Rejected.** |
| **B1. A server-side agent principal acting for the person, plus a local MCP for media** | The person gets an agent with a manifest; it joins their channels and acts as itself through conchd's `/mcp`. | Uses the existing agent model unchanged; the author is honestly an agent. | Not what Nick chose: the assistant would not act *as the person*. Making an agent needs `manage_members` (ai-administrators.md §1.1); someone must add it to every channel; agents cannot use voice (`voice.go:212-220`). | Rejected for this scope; #2265 may still want it (Q6). |
| **B2. An assistant credential used directly against conchd's `/mcp`, plus a local MCP for media** | The person pastes an assistant credential into their agent's MCP configuration. | Works without the desktop, from any machine. Server-side enforcement. | The bearer lands in a file the agent can read with its own tools: a prompt-injected agent can exfiltrate it. `/mcp` would accept a human principal (`mcp_auth.go:604-607`). | Rejected for v1 (Q7). |
| **C. Hybrid: assistant credential, held by desktop main, behind a local MCP** (recommended) | The server enforces an assistant scope on a credential of the person's (§3.2). Desktop main mints it, holds it in memory, and forwards each message tool to its one REST route. Voice and share tools drive the desktop's own controls. | Server-side enforcement, marking, rate limits and revocation. The agent never holds a Conch credential. One MCP entry. Consent and indicator live where the person is. | A new credential scope, a marked message field and a bridge. Messaging through the assistant works only while the app runs. Windows needs more (§3.4). | **Chosen.** |

**The chosen design is C.** "Act as its signed-in person" is honoured for authorship (the author is the person), but every message the assistant posts is visibly marked, because the other people in the channel deserve to know (§3.3).

## 3. The design

### 3.1 Shape

```
 agent (e.g. Claude Code)
   │  stdio (MCP, newline-delimited JSON-RPC)
 conch desktop-mcp           (launched by the agent; holds nothing)
   │  Unix socket in $XDG_RUNTIME_DIR/conch/ (0700)        [Windows: not in v1]
 desktop main: local MCP endpoint
   ├─ consent: switch per profile, approval per connection, indicator
   ├─ message tools ──► fixed REST templates, assistant credential ──► conchd
   │                    (scope `assistant`: allowlist, no standing, channel-wide only,
   │                     rate limit, `via` mark, audit)
   └─ media tools ───► VoiceService / Companion / ShareSound (the person's own controls)
                       transmit-starting acts wait for the person's click
```

### 3.2 The assistant grant and credential (server)

**What it is.** An *assistant grant* is a server record owned by one human principal: a label the person chose, the device it was made on, its server scopes, an optional channel list, its expiry, and **the credential that made it** (the parent). An *assistant credential* is a stored credential of that person with `scope = assistant`, `self_made = 0` and a reference to the grant. At most one credential per grant is live; minting a new one revokes the last.

**Who may make one.** A human, member or operator, with a full-scope, self-made credential that is not a guest's. A script, act-as, guest, setup or assistant credential is refused. **Creating a grant needs a standing recent-authentication proof**, as making a device link does (`store/sign_in_links.go:680-687`): a grant gives read access to private channels for weeks. Minting a credential under an existing grant does not, so main can re-mint after a restart without asking again, **but only with the grant's parent credential**: `POST /v1/assistant-grants/{id}/credential` is refused (`403 assistant_parent_required`) unless the request's credential is the one that made the grant. Without that rule a stolen web session could mint an assistant token with no proof, and the token would outlive the session. Renewal (`POST /v1/assistant-grants/{id}/renew`) is accepted from the parent, or from another credential of the same class creation needs (full-scope, self-made, not act-as, not a guest's) carrying a standing recent-auth proof. **Renewal never changes the parent:** it extends the grant's expiry and nothing else, so the cascade of the next paragraph always follows the credential that made the grant. A mint is a request on the parent credential and **moves the parent's idle clock** like any request; that is the one way assistant activity touches the parent. Main mints only when a tool call needs a credential and none is live (the last expired, idled out or was revoked), so how often that happens depends on use, not on a fixed period.

**Bound to the parent.** The grant, and every credential under it, ends when its parent credential ends: revocation, expiry, idle-out, rotation without succession, or an authentication-generation bump. A desktop sign-out therefore ends it on the server even if main's own revocation never arrives. Assistant use (requests made with the assistant credential) **never moves the parent's idle clock** (the clock moved at `auth.go:365-371`); it moves only the assistant credential's own. A mint does move it, as said above.

**Lifetimes.** The grant: default 30 days, at most 90, capped by the parent's hard expiry. **Renewal is the person's act** (a gesture in the app or a click on the web), never automatic. The credential: 12 hours hard, 1 hour idle, minted by main on demand while the switch is on, never stored (§3.8).

**What it reaches: one allowlist, in the middleware.** `assistantScopeRoutes`, beside `setupScopeRoutes`, checked at the scope gate (`auth.go:350-357`) before the route's access class, the provenance guard or the recent-auth gate runs. A route not on the list answers `403 assistant_scope` and is audited `access_denied` with that reason. Pattern names are the mux's own (`routes.go:195-198`). The v1 list:

| Server scope | Routes |
| --- | --- |
| (always) | `GET /v1/whoami` (the answer's `auth` block is not forwarded to the agent, §3.8) |
| `messages.read` | `GET /v1/channels`, `GET /v2/channels/{channel}/messages`, `GET /v2/channels/{channel}/messages/search`, `GET /v2/channels/{channel}/messages/{message_id}/reactions`, `GET /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}`, `GET /v1/read-state` |
| `messages.send` | `POST /v2/channels/{channel}/messages` (no `audience`, no `payload`, no attachments), `PUT` and `DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}` (the caller's own mark) |

Revision 1 listed voice presence; it is dropped (B3; §1.4 3). Revision 2 listed `PUT /v1/channels/{channel}/read-state`; it is dropped too: the read mark is one cursor per person and channel, clamped only to the newest message the reader sees (`store/read_state.go:83-87`), so an assistant's unscoped mark would move the person's cursor past whispers and net messages it cannot see, and the person would never be told of them. Voice and share need no server scope: they are the person's own media, started with the person's own click (§3.7), on routes the helper and the companion already call with the person's credential.

**The never-list** (invariants the S1 test pins by name, so adding any of these to the allowlist fails):
- every `accessPermission`, `accessOperator`, `accessOwner`, `accessChannelManager` and `accessOperatorOrSelf` route;
- every approval route (`routes.go:442-445`);
- every credential route, the operator ones included (`routes.go:264-303`), every sign-in-link, password, TOTP, recovery and re-authentication route;
- `POST /v1/ws-tickets` and **every socket route** (`/v0/ws`, `/v1/ws`, `/v2/ws`, `/v1/events/ws`, `/v1/events/person/ws`, `/v1/voice/ws`, `/v1/voice/occupancy/ws`; `routes.go:23-35`, `:152`, `:158`), because ticket redemption skips the scope gate (§1.3);
- every DM, call and person-stream route (`provenance.go:51-91`);
- `PUT /v1/channels/{channel}/read-state` (the person's read mark);
- message edit and removal, own messages included (`PUT …/messages/{id}/body`, `DELETE …/messages/{id}/own`), moderation, revisions;
- channel creation, joining, leaving and the directory; invites; profile and avatar writes; files; voice routes;
- the grant routes themselves, so an assistant cannot mint a sibling.

**No standing of any kind.** Three mechanisms, each at the place the review found (§1.4):
- **Permissions.** The server marks the request context with the assistant principal id. `Server.can` and `canOrFail` (`internal/server/auth.go:194-200`) answer false when the principal asked about **is the caller** and the request is assistant-scoped; the store's in-transaction checks (`permittedTx`, `HeldBy`: `store/permissions.go:340`, `:551`) take the same context value and apply the same rule. A check about another principal in the same request (presence's `HeldBy` on each participant, `voice_presence.go:636`) is unaffected. There is no "named read set" of permissions in v1: the assistant holds none.
- **Posting standing.** A new `store.PostingAssistant` origin, set by `requestPostingOrigin` (`internal/server/channel_posting.go:20-25`) for an assistant-scoped request, and refused in a `managers` channel by the existing rule that refuses any origin but `PostingAuthenticated` (`store/channel_posting.go:57-63`). It must reach **both** paths (§1.4 1): `ReplyPost` gains an `Origin` field, as `ScopedPost` has (`store/audience.go:1078`), set by `postReply` from `requestPostingOrigin(r)`, and the store uses it in place of deriving one from the reader (`store/audience.go:953-956`), for the posting check and for `recordUploadsTx` alike. `InsertReplyMessage` has a second caller, the agent MCP reply path (`insertReply`, `internal/server/authz.go:614-617`), which sets `PostingAuthenticated` explicitly. An unset origin is the zero value `PostingUnverified` and **never falls back to the reader**: with the fallback gone, a caller that forgets the field is refused in a `managers` channel, the safe direction. An operator's or channel manager's assistant can neither post nor reply in an announcement channel.
- **Permission lists.** `GET /v1/whoami` lists the caller's permissions through `EffectivePermissions` (`internal/server/auth.go:683`); for an assistant-scoped request it returns an empty list, so the agent is not told standing it does not have. The store's direct `principalHolds` callers (`store/permissions.go:260`, `:355`, `:442`, `:460`, `:562`, `:586`, `:831`, `:859`, `:1076`; `store/invites.go:249-251`; `store/recovery_requests.go:81`; `store/private_call.go:162`) are pinned by a test that names each and says whether it can run in an assistant-scoped request, and through which context check it answers false.
- **Preview.** The scope gate refuses any request carrying `Conch-Preview-As` when the scope is not `full`, before the preview middleware (`preview.go:88`) reads it.

**Channel-wide only (B4).** `post_message` with an `audience` is refused (`400 assistant_audience`). **Plain text only:** a post with a `payload`, file attachments included (a `conch.file_attachment.v1` payload), is refused by the server (`400 assistant_payload`), whatever main's tool template sends; main's template is a second check, not the only one. For reads, `readerFor` (`internal/server/messages.go:200-210`) returns an unscoped reader for an assistant-scoped request, so the list, search, thread and reaction routes see channel-wide messages only, as a v1 reader does today (`messages.go:204-205`); a reply to a scoped root is `thread_not_found`, and a reaction on a scoped message is `message_not_found`. Q3 asks Nick whether to allow whispers and nets later.

**Channel narrowing.** A grant may list channel ids. The rule is enforced at `callerIsMember` (`internal/server/members.go:42-48`): for an assistant-scoped request, a channel outside the grant is not a membership. `GET /v1/channels` and `GET /v1/read-state` (which lists from `ListChannelsForPrincipal`, `internal/server/read_state.go:74`) filter to the grant too. Default: all of the person's channels.

**Rate limits.** Per grant, sliding window, in memory, the agent machinery (`agent-manifest.md:105`): v1 defaults 20 posts and reactions a minute and 600 reads a minute, `429 rate_limited` with `Retry-After`.

**Revocation.** `DELETE /v1/assistant-grants/{id}` (the person, any client) ends the grant and its credential. `DELETE /v1/assistant-grants/{id}/credential` ends only the live credential and keeps the grant, for a person who suspects the token but not the grant; the parent can then mint a new one. The parent's end, revoke-all, sign-out-everywhere, a password change, a disable and a hide end every assistant credential of the person.

### 3.3 Marking and audit (question 4)

- **Every message an assistant credential posts is marked.** The store records the grant id on the message. Readers see a **fixed** mark, "via assistant", never the person's label, so a label cannot be used to mislead ("via Security Team"); the label is shown only to the person, in their grant list. On the wire:
  - `conch.message.v2` gains an optional `via: {"kind": "assistant"}` (§5): the v2 list, the v2 socket's message frames, search, threads, and conchd's MCP `read_channel` and `post_message` outputs (the projection guard, `mcp_projection_test.go`, covers it);
  - `conch.message.v1` (the v1 list and `/v1/ws`): the same optional field, through the schema-change process; if v1 cannot take an additive field, v1 readers get no mark and the docs say so;
  - v0 (`/v0/ws`, v0 lists): no field; a v0 reader cannot see the mark (residual, §4);
  - push notifications (ntfy and the desktop's own): the title carries "(via assistant)".
- **Reactions** set through the assistant are recorded with the grant and shown with the same mark in the reactors list.
- **Audit.** Every row written in a request authenticated by an assistant credential keeps the person as actor and adds `via=assistant grant=<id>` to its detail. Labels never appear in audit detail. New actions: `assistant_grant_created`, `assistant_grant_renewed`, `assistant_grant_revoked` (with a reason: person, parent ended, revoke-all, expiry), `assistant_credential_issued`. A refused route is `access_denied reason=assistant_scope`, thinned out by the existing rule.
- **Reads are counted.** Each grant keeps per-hour counters of reads and posts in memory, shown in the grant list with `last_used_at`; one thinned audit row per grant per hour with reads, `assistant_reads count=N`, so a grant reading far more than it posts is visible.
- **The person is told** in-app when a grant is created, as ADR-012 does for a kept operator sign-in.
- **Desktop main keeps a local activity list** for the indicator panel: each tool call, its outcome and its time, for the current run only, no bodies.

### 3.4 Transport and who may connect (question 2)

| Option | For | Against | Verdict |
| --- | --- | --- | --- |
| **Loopback HTTP** (with a bearer in a 0600 file) | No bridge; MCP clients speak HTTP. | A TCP port every local user can reach and every browser page can probe; rejected by #775 (`windows-desktop.md:144`). | Rejected. |
| **stdio launched by the app** | No listener. | The agent launches its servers, not the other way round. | Rejected. |
| **Unix socket owned by main, reached by a stdio bridge** | No TCP listener and no remote reachability; a browser cannot open one. The 0700 directory decides who may connect and who may create the name. | Needs a bridge. Node has no peer-credential call, so same-user processes all reach the consent step. | **Chosen for Linux and macOS.** |
| **Named pipe at a fixed name, on Windows** | Node can listen on one. | **Another user can impersonate the endpoint** (B1): the bridge is a client looking for a server at a name anyone can compute, and any user may create a pipe when Conch is not listening; that user then answers the agent's tool calls with whatever it likes. The pipe is also reachable over SMB, as libuv does not set `PIPE_REJECT_REMOTE_CLIENTS` (`windows-desktop.md:186-191`). | **Not in v1.** |

**Linux and macOS.**
- Linux: `$XDG_RUNTIME_DIR/conch/mcp-<profile-id>.sock`, with the voice helper's rules (`linux-desktop.md:134`): the runtime directory is `lstat`ed and must be a directory owned by this uid with `mode & 0o077 == 0`; `conch/` is created 0700 and checked the same way; the socket is made 0600; abstract sockets are never used; the path length is budgeted; an unset variable or a failed check means the switch cannot be turned on, with a reason, never a fallback to `/tmp`. A stale socket is removed only if it is a socket owned by this uid. Because only this uid can create entries in that directory, no other user can plant the name.
- macOS: the same, under the per-user `$TMPDIR` (0700 by default, checked as above), with the 104-byte `sun_path` budget.
- Peer credentials (`SO_PEERCRED`, `getpeereid`) need a native module in Electron; none is proposed (Q4). The directory is the cross-user boundary; consent is the same-user boundary.

**Windows, later (S8).** It needs all of: a random pipe name, written to a file only the user can read under `%LOCALAPPDATA%`, created with `FILE_FLAG_FIRST_PIPE_INSTANCE` so a squatter makes main's listen fail rather than succeed; a bridge that, before sending a byte, **verifies that the pipe server's owner SID equals its own** (`GetNamedPipeServerProcessId`, then the process token's owner) and opens the pipe with `SECURITY_SQOS_PRESENT | SECURITY_ANONYMOUS`, so a hostile server cannot impersonate the bridge's user; and main writes nothing before a valid hello. Those Win32 calls are `unsafe` in Rust, which this repository forbids, and in Go need `golang.org/x/sys/windows` as a direct dependency (today indirect, `go.mod:62`; a depgate entry and Nick's sign-off). **Required test:** a pipe planted under the name by another account is refused by the bridge, which says why and sends nothing.

**The bridge.** `conch desktop-mcp`: a subcommand of the Go CLI, shipped inside the desktop package, which the agent's MCP configuration names as a stdio server. It checks the socket path (a socket owned by its uid, in a 0700 directory it owns), connects, sends one hello line, then copies bytes both ways and exits on EOF either side. It holds no credential, reads no Conch secret, takes no argument but an optional profile label, and logs nothing but its own errors to stderr. Go, because the Windows bridge needs Win32 calls Rust here cannot make safely; a subcommand, because a third Go binary would amend ADR-000 D1. Electron cannot be the bridge: the `runAsNode` fuse is off (`electron-builder.config.json:13`) and must stay off, and a second Electron launch hands its arguments to the first instance and exits (`desktop/main/instance.ts:40`). (Q5.)

**The protocol on the socket.** One hello line, `conch.desktop_mcp_hello.v1` (§5). Then newline-delimited JSON-RPC, the MCP stdio framing. Main implements the server side by hand: `initialize`, `tools/list`, `tools/call`, `ping`, cancellation (Q8). Limits: 1 MiB a line, 60 tool calls a minute a connection, at most four live connections, a 10 s deadline for the hello.

### 3.5 Consent, the switch and the indicator (question 3)

- **Off by default, per profile.** "Let assistants on this computer use Conch" is a per-profile setting kept by main under `settings.json`'s rules (0600, booleans and a channel list only; `desktop/main/settings.ts:6-8`). Turning it on is a gesture-gated IPC call, like `settingsSet` (`ipc.ts:942-948`), then the server's proof prompt (§3.2). It asks for the server scopes (read; read and send), the local scopes (voice; share), the channels, and a label. On, main creates the grant and starts listening. Off, main stops listening, closes every connection and revokes the grant.
- **Each connection is approved, once, for itself.** When a bridge connects and sends its hello, main shows a native dialog (Electron `dialog`, built by main, not the page): "An assistant wants to use Conch as Nick on conch.example. It calls itself *claude-code*, which it could make up. Allow / Deny".
  - **Deny is the default** button and the cancel action, so Enter or Escape denies;
  - one pending ask at a time: a second connection waiting while one is asked is refused with `busy`;
  - an ask unanswered for 30 s closes as a denial (and counts toward the auto-off below), and the connection is closed, so one process cannot hold the single slot;
  - the approval belongs to that live connection only and ends with it. Nothing is remembered across connections in v1 (Q12);
  - three denials within ten minutes turn the switch off for the profile, with a notice, so a looping process cannot nag the person into a click;
  - `client_name` is validated: at most 64 characters, printable, with no control, format or bidirectional characters; anything else is shown as "an unnamed assistant".
- **The indicator.** While any connection is live, the window's header shows "Assistant connected" with the label, and the tray icon and menu (when on) show it too, with "Disconnect assistants" and "Turn off". Clicking opens the activity list (§3.3). If the window is hidden and no tray is working, a new connection is refused, and live ones are closed when the tray goes, following the tray rule (`tray.ts:13-18`).
- **Confirmations in the app.** A tool that starts or redirects a transmission (§3.7) puts a banner in the window, built from main's validated request ("An assistant asks to join voice in #ops. Join / Not now"). The banner **never takes focus** or raises the window, so a key the person is typing cannot land on it. The buttons call a gesture-gated IPC function that names the pending request by an opaque id; no click within 60 s is "timed out". A compromised page could misdraw the banner, but such a page can already join voice after any click.
- **When the screen is locked** (`voice/service.ts:22-25`): read tools run; send, voice and share tools answer `locked` (Q9).
- **A profile switch, sign-out or quit** closes every connection and revokes the grant's credential (best effort, as sign-out does, `service.ts:367-389`); on sign-out the grant ends with its parent on the server anyway (§3.2). The endpoint answers only for the active profile, and only when that profile's switch is on.

### 3.6 Scopes

| Scope | Where enforced | What it allows |
| --- | --- | --- |
| `read` | server (`messages.read` on the grant) and main | the read tools of §3.7, channel-wide messages only |
| `send` | server (`messages.send`) and main | channel-wide posts and replies, reactions |
| `voice` | main only | the voice tools; joining and unmuting need the person's click |
| `share` | main only | asking the person to share, stopping a share, muting its sound |

`send` needs `read`. A server scope missing from the grant is refused by the server even if main's check were wrong. Local scopes are main's alone, because no server route can tell an agent's local act from the person's; their consequence on the server is always the person's own click.

**Never in any scope:** direct messages, private calls, whispers and net messages (Q3), approvals of any kind, administration, invites, channel creation and joining, credentials and sign-in links, profile changes, files, moderation, editing or removing messages, push-to-talk, open mic, changing devices, watching someone's share, voice presence from the server, and reading or changing the app's settings or the switch itself.

### 3.7 The tools

**How main calls the server.** Each server tool has one fixed route template. The agent never names a URL, header, method or query parameter: it gives typed fields, main validates each (a channel name by the schema's own validator, ids as positive safe integers, an emoji by the reaction validator, a page size within the route's bound), builds the path from the template with each segment percent-encoded, and sends it with the assistant credential through the operations table (`web/src/platform/operations.ts:438-497`). Answers are validated with the generated validators (`fromServer`, as `service.ts:213` does) and copied field by field into the tool result, so an unknown field is never passed through.

**Redaction.** Before any text reaches the agent (message bodies, search snippets, error messages), main replaces every Conch-shaped secret, a token matching `conch_[A-Za-z0-9_-]{8,}` (the credential, ticket, sign-in link, invite, setup, challenge and recovery prefixes all start `conch_`: `pkg/schema/credential.go:18`, `ws_ticket.go:15`, `sign_in_link.go:22`, `invite.go:69`, `auth.go:35`, `auth.go:61`, `recovery_code.go:8`), and any URL carrying one, with `[redacted Conch secret]`. **Webhook URLs too:** a hook's token has no `conch_` prefix (it is 32 random bytes in unpadded base64url, `internal/server/hooks.go:99-105`) and the hook URL is the bearer (`POST /v1/hooks/{token}`, `routes.go:436`), so any `…/v1/hooks/<token>` path, with or without a scheme and host, is redacted whole. This is best effort for text people pasted; it cannot catch a password.

Tool errors are `schema.Error`, as conchd's MCP tools return them (mcp-endpoint.md §6).

| Tool | Scope | Maps to | Person's click? |
| --- | --- | --- | --- |
| `get_status` | always | `GET /v1/whoami` (id, name, server origin only) and main's state (scopes, channels, voice and share state) | no |
| `list_channels` | read | `GET /v1/channels`, filtered to the grant | no |
| `read_channel` | read | `GET /v2/channels/{channel}/messages`; the same input as conchd's `read_channel` (mcp-endpoint.md §4) | no |
| `search_messages` | read | `GET /v2/channels/{channel}/messages/search` | no |
| `list_unread` | read | `GET /v1/read-state`, filtered to the grant | no |
| `read_reactions` | read | `GET /v2/channels/{channel}/messages/{message_id}/reactions` | no |
| `post_message` | send | `POST /v2/channels/{channel}/messages`: `channel`, `body`, optional `thread_root_id`; no `audience`, `payload` or `attachments` | no; marked `via` |
| `set_reaction`, `remove_reaction` | send | `PUT`, `DELETE /v2/channels/{channel}/messages/{message_id}/reactions/{emoji}` | no |
| `voice_status` | voice | main's `VoiceService.state()` view, sanitised | no |
| `voice_join` | voice | the person's Join (`ipc.ts:813-819`); always joins **muted** | **yes** |
| `voice_leave` | voice | the person's Leave, which ends the companion too (`ipc.ts:823-833`) | no |
| `voice_set_mute` | voice | `setMute`; `muted: true` at once, `muted: false` only after a click (stricter than `ipc.ts:835`) | **unmute only** |
| `voice_set_deafen` | voice | `setDeafen` | no |
| `voice_list_devices` | voice | `VoiceService.devices()` (names only) | no |
| `share_request` | share | shows the person "An assistant asks you to share your screen in #ops. Share / Not now"; Share is the person's own Share click, so the allowance and the OS picker follow as today | **yes, and the picker** |
| `share_stop` | share | the person's own share ended (`companionEnd`, `ipc.ts:968-970`; with `shareSoundEnd`, `ipc.ts:1016-1022`) | no |
| `share_sound_mute` | share | `ShareSound.mute(true)` only (`ipc.ts:1008-1015`) | no |

A tool that waits for a click returns `{"outcome": "confirmed" | "declined" | "timed_out"}` with the resulting state, in `conch.desktop_action_outcome.v1` (§5).

**Not tools, on purpose:** marking read (§3.2); a push-to-talk press or hold (the talk key is the helper's: `ipc.ts:797-800`); open-mic mode; **changing devices** (revision 1 allowed it while muted, but a muted input switch transmits from the new device at the next unmute, so it redirects a transmission; dropped from v1); saving devices or key bindings (`ipc.ts:858-882`); choosing a screen; watching a share; voice presence; private calls; editing or removing messages; the app's settings; profile switching; sign-in of any kind.

### 3.8 Credentials (question 5)

- **The assistant credential never leaves main's memory.** It is minted by main, held in a private field of a second `Session`-like holder that has no getter returning it, used only by the forwarding executor, never written to the vault or any file, never logged, and revoked on switch-off, profile switch, sign-out and quit. Its 12-hour life, 1-hour idle bound and binding to the parent bound a crash that skips revocation.
- **The person's own bearer is never used for a message tool.** The forwarder has no path to the person's `Session.capture()`. Media tools use the person's credential exactly as the person's own clicks do today (`session.ts:175-183`), inside `VoiceService`, never in a tool result.
- **No tool result carries a secret.** The `whoami` projection drops `auth` (scope, expiry, recent-auth: `pkg/schema/auth.go:547-565`); no credential, ticket, sign-in-link, recovery, TOTP or invite route is reachable (§3.2), so no answer can hold one; text is redacted (§3.7). The forwarder's output is an allowlist projection, not a filter.
- **Nothing on the socket is a credential.** The bridge carries tool calls and projected answers. A same-user process that reads the socket learns what the agent learns.
- **Required test** (issue): with canary values in the person's credential, the assistant credential, a recovery code, an invite code, a sign-in link, a webhook URL and a password, some of them pasted into channel messages, run every tool; no canary of a Conch-shaped secret appears in any tool result, error, socket frame, bridge stderr, main log line or diagnostic bundle, and the password canary appears only where a person pasted it into a message (the documented limit of redaction).

### 3.9 Approvals, owner protections and audit (question 4)

- **An assistant cannot decide, checked three times.**
  1. The decision route is not on the allowlist (§3.2).
  2. `handleCastDecision` refuses a request credential whose scope is not `full`, beside its kind check (`approvals_handlers.go:275-276`).
  3. **Inside the deciding transaction, for every approval**, not only gated admin actions: the store reads the deciding credential's row (extending `credentialIssuerTx`, `store/approvals.go:681-688`, to read `scope` with `issued_by`) and refuses any scope but `full`. Under authentication required, a decision that names no credential fails closed; today the check runs only for gated actions (`store/approvals.go:622-630`).
  Without this, one model could raise an admin action as an AI administrator (ai-administrators.md §3.5) and approve it as Nick, breaking that design's §5.4.
- **The re-authentication gate refuses any non-full scope** (`operator_auth.go:518`), instead of letting a non-session credential through, so a future allowlist mistake cannot meet a recent-auth route.
- **An assistant cannot request approvals** (the human request route is off the list) and conchd's approval tools remain agent-only.
- **Owner protections and the last-owner guard are untouched**, because no route that reaches a principal, a role, a credential or a setting is on the list, and the caller holds no permission and no posting standing in the requests it can make (§3.2). An owner's or operator's assistant is neither.
- **Audit** is §3.3. The approval state machine and the audit chain of approval-object.md §6 are not touched; the refusals above are approval-path work and ship with the end-to-end test of CLAUDE.md rule 3 (§8 S1).

### 3.10 Parity (question 6)

- Every server act behind a local tool is one REST route that exists today (§3.7), reached with a credential whose scope the server enforces. The grant itself is REST first: `POST /v1/assistant-grants`, `GET /v1/assistant-grants`, `POST /v1/assistant-grants/{id}/renew`, `DELETE /v1/assistant-grants/{id}`, `POST /v1/assistant-grants/{id}/credential` (parent only), `DELETE /v1/assistant-grants/{id}/credential`. The web client lists, renews and revokes grants under "Your sign-ins"; the CLI gets `conch assistants list|renew|revoke`.
- **Media acts are the person's own controls on this device**, not server capabilities. Their server halves (`routes.go:119-147`) are REST routes the helper and the companion already call. The local tools add no server act; the transmit-starting ones are still pressed by the person.
- **What ADR-001 needs.** ADR-001's "no sidecar, no bridge process" is about conchd and stays true. ADR-020 adds that a client may serve MCP for its own device's acts, provided every server act behind it is a REST route first and no tool exists only there.

### 3.11 What this changes in the desktop's hardening and the agent model

- **`debugging.ts` is unchanged.** CDP stays refused. The new endpoint has no page access, no script evaluation and no DOM, only a closed tool list served by main. It is a new local control surface, so it is off by default, per profile, approved per connection and visible, and ADR-020 records it.
- **ADR-012:** an assistant credential never satisfies `POST /v1/reauth`, and the recent-auth gate refuses its scope (§3.9). Making a grant needs a proof (§3.2). A kept operator sign-in may be a grant's parent; the grant carries none of the operator's standing.
- **ADR-000 D10** governs agent principals. An assistant is a tool of the person, under the person's identity, bounded by a server-enforced scope. ADR-020 records that this is the other, deliberate way an AI acts in Conch.
- **#2265:** "a person's assistant" is an actor in the permissions matrix whose cell is: no permission, no role standing, the allowlist, channel-wide messages only, within the grant's channels. V2 may widen the allowlist route by route, never past ADR-020 decision 2 without a new ADR.

## 4. Threat model

| Threat | Path | What stops it | Residual |
| --- | --- | --- | --- |
| Another local user connects | the socket | 0700 directory and 0600 socket, checked at creation | root is out of scope |
| Another local user impersonates the endpoint | plants the socket name, or on Windows a pipe name | Unix: only this uid can create entries in the 0700 directory, and the bridge checks owner and modes. Windows: not offered in v1; later the bridge verifies the server's owner SID and uses anonymous SQOS (§3.4) | none on Unix |
| Remote reach | network | Unix sockets are local only; no TCP listener | Windows pipes are SMB-reachable, one reason Windows waits |
| Same-user malware | connects through the bridge or its own client | the switch, the per-connection dialog (Deny by default, one at a time, auto-off after repeated denials), the indicator, scopes, the server's allowlist and rate limit, the person's click for transmit-starting acts | Same-user code already sits on the trusted side (`debugging.ts:7-9`): it can read a vault-sealed sign-in or the app's memory. A person who clicks Allow admits it, bounded by the scopes and a credential it never sees |
| A browser page reaching loopback | `fetch`, WebSocket, DNS rebinding | there is no TCP listener; a page cannot open a Unix socket | none known; a smoke test asserts no listening TCP socket |
| A prompt-injected agent | reads hostile text, then posts, reacts, joins or shares | scopes and channel narrowing; channel-wide only; every post marked; rate limits; the person's click before a join, unmute or share; no admin, decision, DM, whisper, credential or invite route; no credential to carry away; secrets in text redacted; one-click revocation | It can post misleading text as the person, marked, and relay what it read to its other tools. Q10 asks whether to offer confirming each post |
| Other agents trust an assistant post as the owner's word | an AI administrator, which acts directly on its direct-gate actions (ai-administrators.md §3.3, e.g. `ai-administrators.md:174`), reads "Nick: please add Eve to #ops" | `via` is in every message shape agents read, conchd's MCP `read_channel` included; the AI-administrator docs and setup snippet say a `via` message is not the owner's instruction; gated actions still need a human decision, which the assistant cannot give | An agent that ignores `via` can be steered by one; v0 readers cannot see the mark |
| A compromised renderer | the page | the endpoint lives in main; the page reaches only the gesture-gated switch and confirm calls; the connection dialog is native | equal to what such a page can do after a click |
| A stolen assistant credential | memory dump, crash dump | no standing, allowlist, no tickets or sockets, no preview, 12 hours, 1 hour idle, bound to its parent, revocable, rate limited, refused at `/mcp` | while it lives, it reads channel-wide messages and posts, marked, in its channels |
| The assistant deciding an approval | the decision route | not on the allowlist; the handler refuses the scope; the deciding transaction refuses it for every approval | none |
| An operator's or manager's assistant using standing | permission routes, announcement channels, preview | never-list; `can` false for the caller; `PostingAssistant` origin; preview header refused | none |
| A socket opened by ticket | `POST /v1/ws-tickets` then any socket | tickets and sockets on the never-list; a test pins that `currentAuthSQL` stays full-only | none |
| Private text exfiltrated | whispers, nets, DMs | assistant readers are unscoped; DMs refused | none in v1 |
| Flooding | connections, calls, dialogs | four connections, one ask at a time, auto-off, 1 MiB lines, 60 calls a minute, server rate limits | none beyond a busy endpoint |
| Profile confusion | a call meant for one server reaches another | one socket per profile; the endpoint serves only the active profile; a switch closes every connection | the agent reconnects after a switch, and is told so |

## 5. Schema impact (proposed; not edited into `pkg/schema`)

Each item goes through the `schema-change` skill and needs Nick's sign-off where it bumps a version.

- `CredentialScope` gains `assistant` (`pkg/schema/auth.go:182-200`). A server that predates it refuses such a credential (`auth.go:354`).
- New: `conch.assistant_grant.v1`: `id`, `label`, `device_name`, `scopes` (`messages.read`, `messages.send`), `channel_ids` (optional), `created_at`, `expires_at`, `last_used_at` (optional), `reads_last_hour`, `posts_last_hour`, `revoked_at` and `revoked_reason` (optional). Requests: `CreateAssistantGrantRequestV1` (`label`, `device_name`, `scopes`, `channel_ids`, `ttl_seconds`), `ListAssistantGrantsResponseV1`, `AssistantCredentialResponseV1` (`token`, `expires_at`; `token` is a credential field in the desktop's operations table, so `strip` removes it from anything the page sees). The parent credential is server state, not on the wire.
- `conch.message.v2` gains an optional `via`: `{"kind": "assistant"}`, absent otherwise; `conch.message.v1` likewise if the compatibility check allows (§3.3). Additive and optional, like `guest_author` and `removed` before it (mcp-endpoint.md §3); if classed as breaking, a new version. Golden fixtures `message-v2-via-assistant.json`.
- Four new error codes: `assistant_scope`, `assistant_audience`, `assistant_payload`, `assistant_parent_required`.
- Local, on the socket: `conch.desktop_mcp_hello.v1` (`bridge_version`, `client_name`, validated as §3.5 says), `conch.desktop_voice_status.v1` (a projection of `NativeVoiceView` without paths or device identifiers beyond names), `conch.desktop_action_outcome.v1` (`outcome`: `done`, `confirmed`, `declined`, `timed_out`, `refused`, `locked`; `reason`). Generated into `web/src/schema/` by `go generate ./pkg/schema`.

## 6. The ADR

The recommendation changes the desktop's hardening (a local control surface) and the agent model (an AI acting through a person's scoped credential). The draft is [ADR-020](../adr/ADR-020-personal-assistant-delegation.md), status Proposed, for Nick. It should land in its own PR, separate from this note.

## 7. Open questions for Nick

1. **Adopt option C** (assistant credential held by desktop main, behind a local MCP; §2)?
2. **Proof at grant creation.** Revisions 2 and 3 ask everyone for a recent-auth proof when making a grant, as device links do, and none at mint, because only the grant's parent credential may mint (§3.2). Keep, or members by click only?
3. **Private messages.** v1 keeps the assistant out of DMs, private calls, whispers and nets (ADR-017 decisions 2 and 14; §3.2). The alternative is to let `read` see, and `send` post to, whispers and nets addressed to the person, marked, and leave DMs out: the people writing them did not agree to an AI reading them, and private messages are where links and codes get pasted. Recommendation: all out in v1.
4. **Peer credentials.** Accept the directory as the cross-user boundary on Unix, with no native module for `SO_PEERCRED`? Recommendation: yes.
5. **The bridge's home.** A `conch desktop-mcp` subcommand of the Go CLI, shipped with the desktop (recommended: Windows needs Win32 calls, which Rust here cannot make without `unsafe`, and a subcommand keeps ADR-000 D1's two Go binaries), or a crate in `voice/`, giving up Windows? Shipping `conch` with the desktop is itself a packaging change.
6. **#2265.** Should V2 also offer B1 (a person-owned agent principal) for people who want their assistant to post as itself?
7. **B2 later?** Should an assistant credential ever be usable directly against conchd's `/mcp`? Recommendation: no.
8. **MCP SDK in the desktop.** Hand-written minimal server (recommended) or `@modelcontextprotocol/sdk` (a new dependency)?
9. **Screen lock.** Refuse send, voice and share tools while the screen is locked (recommended), or everything?
10. **Confirm each post?** Offer a per-grant "ask me before each message" option (recommended, off by default), or always ask?
11. **Windows.** Accept Linux and macOS for v1, with Windows in S8 (a direct `golang.org/x/sys/windows` dependency, depgate and sign-off)?
12. **Remembered approvals.** v1 asks for every connection. Later, remember an approval per profile, server and principal until a switch or quit? Recommendation: not until there is a way to tell one client from another that the client cannot make up.

## 8. Implementation slices and their tests

Each slice is one issue, filed after Nick's sign-off and the security review, executable cold. Unix-socket slices run on Linux and macOS.

### S0. ADR-020 (Nick)
Merge or amend the draft. No code.

### S1. Server: assistant grants, the scope, no standing, the refusals (security; approval-path)
Schema per §5. Store: grants table with parent credential, credential scope, `self_made = 0`, grant id on messages and reactions. Middleware allowlist and preview refusal; `can` and store checks keyed on caller and scope; `PostingAssistant`; unscoped reader and audience refusal; narrowing at `callerIsMember`, channel list and read-state; decision refusals in handler and transaction; recent-auth gate refusing non-full scopes; grant routes with proof at creation; rate limits; audit and read counters; cascade on the parent's end.
**Tests:**
- structural: an assistant credential reaches exactly `assistantScopeRoutes` and gets `403 assistant_scope` everywhere else; the never-list of §3.2 is pinned by name; `currentAuthSQL` and `CredentialLive` stay full-only for tickets (a ticket minted any way for an assistant credential is refused);
- the approval chain end to end: an agent requests; the person's assistant credential is refused at the route, at the handler and, called on the store directly, in the deciding transaction, each audited; a store decision naming no credential under auth required fails; the person decides with their own credential; `approval_created → notify_sent → decision_cast → approval_resolved` is intact;
- no standing: an operator's and a channel manager's assistant are refused in a `managers` channel, **both for a new message and for a reply to a channel-wide root**; `ReplyPost` with no origin set is refused in a `managers` channel for every caller (no fallback to the reader), and the agent MCP reply path still posts there when its manifest allows;
- plain text only: a post or reply with any `payload`, a file attachment included, is `400 assistant_payload` at the server, sent directly with an assistant credential (not through main); `whoami` lists no permissions for an assistant credential; the `principalHolds` call sites are pinned; `Conch-Preview-As` with an assistant credential is refused; `can` is false for the caller and unchanged for another principal in the same request;
- channel-wide only: `audience` refused; a whisper and a net message to the person are absent from list, search, threads and reactions; a reply to a scoped root is `thread_not_found`;
- narrowing: a channel outside the grant is `channel_not_found` on every route, and absent from the channel list and read-state;
- lifetimes: revoking, expiring or idling out the parent ends the grant and credential; assistant use does not move the parent's idle clock, and a mint does; renewal needs the person;
- who may mint: minting under a grant with any credential but its parent (another session of the same person, a script credential, an assistant credential) is `403 assistant_parent_required`; renewal from a non-parent without a proof is refused; with a proof from a self-made credential it extends the grant and leaves the parent unchanged (revoking the parent still ends the grant); with a proof from an act-as, guest or script credential it is refused; `DELETE …/credential` ends the token and keeps the grant; grant creation refused without a proof and from script, act-as, guest, setup and assistant credentials;
- `/mcp` refuses an assistant credential; DM, call and person-stream routes refuse it;
- `via` in v2 and v1 fixtures, socket frames, MCP `read_channel`, notification titles; audit rows carry `via=assistant grant=<id>` and no label.

### S2. Web and CLI: grants and the mark (parity)
"Your sign-ins" lists grants with renew and revoke and the read and post counters; the message views show "via assistant"; `conch assistants list|renew|revoke`; the TUI renders the mark; the AI-administrator docs and setup snippet say `via` messages are not the owner's instructions.
**Tests:** unit tests against the fixtures; one Playwright test that revokes a grant.

### S3. The bridge (`conch desktop-mcp`), Unix
Socket checks, hello, byte copy, exit on EOF.
**Tests:** refuses a socket not owned by its uid, a directory with group or other bits, a symlink anywhere in the path, an abstract name; copies frames both ways; exits on either EOF; no network. **It never reads a credential:** with a stored CLI login present and `CONCH_TOKEN` set to a canary, the subcommand neither opens the credentials file nor reads the variable (`LoadToken`, `internal/cli/credentials.go:135-149`), checked by a test that fails if `desktop-mcp`'s code path reaches `LoadToken` or the token environment variable, and by the canary absent from every frame.

### S4. Desktop main: endpoint, consent, indicator, read tools (security)
Listener per §3.4, hello, native dialog, switch with proof, indicator, activity list, forwarder with fixed templates, encoding and redaction, read tools.
**Tests (the issue's minimum first):**
- a connection from another local user is refused (an integration job that runs the client as a second uid on Linux; it never skips silently: without a second user it fails and says why);
- a connection with the switch off, and one the person denies, gets nothing; Enter and Escape deny; a second pending connection is `busy`; an ask unanswered for 30 s is a denial and frees the slot; three denials turn the switch off;
- no listening TCP socket is opened (smoke);
- the credential canary test of §3.8, including redaction of pasted Conch secrets;
- a hostile channel name or id (slashes, `..`, `%2F`, query characters) cannot change the route; no tool input reaches a header, query or method;
- a profile switch, sign-out and quit close connections and revoke; frame, rate and connection caps; only the active profile answers;
- `client_name` with control or bidirectional characters is shown as "an unnamed assistant".

### S5. Send tools
**Tests:** a post arrives marked; scope `read` only refuses posting at main and at the server (main's check removed in a test build, the server still refuses); `audience` never leaves main; rate-limit refusal is passed through.

### S6. Voice and share tools (security)
**Tests:** `voice_join` without a click times out and joins nothing; with a click joins muted; `voice_set_mute(false)` needs a click; leave, mute, deafen and stop run at once; every write answers `locked` while the screen is locked; a banner does not take focus; `share_request` with a click arms the allowance and the OS picker still decides; the tool list is pinned and contains no push-to-talk, open-mic, device-change or settings tool; the tray rule closes connections when the indicator is lost with the window hidden.

### S7. Docs, CHANGELOG and a dogfood run
README section with the MCP client entry for Claude Code; the threat model in user words; an agent-run walkthrough on the packaged app, labelled as such. The docs say plainly that this design does not cover a **pre-existing exposure**: a stored `conch` CLI login is a 0600 file holding a full-standing credential (`SaveToken`, `internal/cli/credentials.go:228-238`), and an agent running as the same user with a shell can read it, as it can `CONCH_TOKEN`. A person giving an agent a shell should not keep a CLI login on that account, or should use one with less standing.

### S8. Windows (after Q11)
Random pipe name in a user-only file, `FILE_FLAG_FIRST_PIPE_INSTANCE`; the bridge's owner-SID check and anonymous SQOS (`golang.org/x/sys/windows`, depgate and sign-off).
**Tests:** a pipe planted under the name by another account is refused by the bridge before it sends a byte; a squatted name makes main pick another and rewrite the file; a read-only cross-user client learns nothing.

## 9. What a reviewer should push on

- Is the scope gate really the first thing every request meets? Look for paths that set a caller without it (tickets, the admin door's in-process dispatch, test-only middleware).
- Are there more standing decisions that read role or manager state directly, beyond posting (§1.4)? A grep for `RoleOperator` and `Manages` outside `principalHolds` is the start.
- Does any allowlisted answer embed something secret-shaped (a file URL with a token, a ticket)?
- Is the native dialog unreachable from the page on Linux and macOS, and does Deny-by-default hold on every desktop environment's dialog implementation?
- Is joining muted still a privacy act (presence is visible to others)? The design asks for a click anyway.

## 10. Changes after the security reviews

### Revision 2 (the review of revision 1)

- **B1** Windows impersonation: Windows removed from v1; §3.4 states the impersonation and SMB facts and what a Windows bridge needs (random name in a user-only file, owner-SID check, anonymous SQOS); "no network stack" corrected; S8 and its planted-pipe test; Q5 now recommends the Go subcommand; Q11.
- **B2** standing on allowlisted routes: §1.4; `PostingAssistant` at the posting seam; preview header refused for non-full scopes; §3.9 and §4 rewritten without the "holds no permission because of the store check" claim.
- **B3** voice presence: dropped from v1; the "no permission" rule specified as a check of the caller in `can` and the store, keyed on request scope and principal, leaving checks on other principals alone; ADR decision 2 says so.
- **B4** whispers and nets: `audience` refused, assistant readers unscoped; Q3 carries the alternative; redaction of Conch-shaped secrets in the forwarder and in S4.
- **S1** tickets and sockets on the never-list; `currentAuthSQL` pinned.
- **S2** grant bound to its parent credential with cascade; parent's idle clock untouched; renewal by the person; `self_made = 0`; operator credential routes on the never-list; proof at grant creation.
- **S3** refusal in the deciding transaction for every approval, failing closed without a credential; recent-auth gate refuses non-full scopes; §1.5 1 corrected.
- **S4** no "allow until quit"; one ask at a time, Deny by default, auto-off after repeated denials; banners never take focus; `client_name` validated; the vault sentence corrected (an ordinary operator sign-in is never in the vault).
- **S5** `voice_set_devices` dropped.
- **S6** `via` specified for v2, v1, v0, sockets, notifications and conchd's MCP; fixed "via assistant" label; the other-agents threat row.
- **S7** read counters and an hourly read row; labels out of audit detail.
- **S8** fixed route templates, validated and encoded segments, no agent-named URL, header or query; narrowing at `callerIsMember`, the channel list and read-state; `{message_id}` pattern names; edit and removal on the never-list; §1.1's gesture sentence corrected (`ipc.ts:835`).

### Revision 3 (the re-review)

- **B2, thread replies:** §1.4 1 corrected (the origin comes from two places, and replies take theirs from the store); `ReplyPost` gains `Origin`, set from `requestPostingOrigin`, used for the posting check and uploads; S1 tests a reply to a channel-wide root in a `managers` channel for an operator's and a manager's assistant.
- **S2, who may mint:** minting only with the grant's parent credential (`assistant_parent_required`); renewal parent-only or with a proof, which re-parents; a mint moves the parent's idle clock, assistant requests do not; both refusals in S1; Q2 reworded; ADR decision 1 updated.
- **Webhook URLs** redacted and in the canary test.
- **`mark_read`** dropped from v1, with the reason in §3.2.
- **Pending dialog** times out after 30 s as a denial.
- **Credential-only revocation** route added.
- **`whoami`** lists no permissions for the scope; the direct `principalHolds` callers are pinned.
- **Bridge** pinned in S3 never to read the stored login or `CONCH_TOKEN`; S7 documents the pre-existing CLI-login exposure.

### Revision 4 (the third review, passed; non-blocking notes)

- **Renewal** never re-parents: with a proof it only extends the grant, so the cascade always follows the creating credential; a renewing non-parent must be of creation's class (self-made, not act-as, not a guest's). ADR decision 1 and the S1 tests follow.
- **`InsertReplyMessage`'s second caller** (agent MCP, `authz.go:614-617`) sets `PostingAuthenticated`; an unset origin never falls back to the reader; S1 pins both.
- **Payloads and attachments** refused at the server (`assistant_payload`), with an S1 test that bypasses main.
- **Nits:** main mints on demand, not on a schedule; four more `principalHolds` call sites pinned; error codes agree (four) between the note and the ADR; §1.4 1 cites `messages.go:544` and `:609`.
