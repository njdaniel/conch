# Design: the agent capability manifest

- **Status:** Draft for P2/V1 implementation (governing decision: D10, [ADR-000](../adr/ADR-000-charter.md); issue #77, parent #20, epic #93)
- **Owner:** protocol-designer (schemas), server-engineer (store, REST, enforcement)

An agent is a distinct principal type whose permissions are **declared in a manifest and enforced server-side** (D10). This note fixes what a manifest is on the wire and what its vocabulary means. It enforces nothing: storage and REST are the rest of #77, credential binding is #78, enforcement is #79, rate-limit counting is #80.

Exact Go types live in `pkg/schema/agent_manifest.go`; fixtures are `pkg/schema/testdata/*agent-manifest*`. This document is the semantic contract they satisfy.

## 1. Entity

There is **exactly one manifest per agent principal**, addressed by the principal id. A manifest has no id of its own. Wire name: `conch.agent_manifest.v1` (`AgentManifestSchemaV1`), type `AgentManifestV1`.

| Field | Notes |
|---|---|
| `schema` | Always `conch.agent_manifest.v1`. |
| `principal_id` | The agent principal the manifest governs. Positive. The schema cannot check that it exists or is an agent; the store must. |
| `display_name` | Human-rendered name. Required, not blank. |
| `tier` | Tier tag: `C`, `A`, or `H`. A label only (see §2). |
| `capabilities` | Set of granted capabilities (§3). Omitted or empty grants nothing. No duplicates. |
| `channels` | List of `{channel_id, permissions}` grants (§4), at most one per channel. A channel not listed is denied. |
| `rate_limits` | List of `{capability, max, window_seconds}` (§5), at most one per capability. |
| `permissions` | The operator permissions this agent holds ([ai-administrators.md](ai-administrators.md) §3.1, #1326): a set drawn from `Permission.AgentGrantable()` (`manage_members`, `manage_channels`, `make_member_links`, `change_server_settings`, `read_audit_log`), never `act_as_members` or a member permission. Omitted or empty grants nothing. No duplicates. Only an owner may write a non-empty set; the store enforces that. |
| `admin` | `AgentAdminV1`: how the agent's gated actions are approved. `approval_channel_id` (required), `approval_ttl_seconds` (default 86400, 300 to 604800), `run_window_seconds` (default 86400, 60 to 604800), `quorum` (default 1), `escalation_target`, `require_approval` (catalog actions that are gated for this agent beyond the server's fixed set), `max_pending` (default 8, at most 32). Required exactly when `permissions` is non-empty; refused otherwise, so a manifest has one spelling. |
| `created_at` / `updated_at` | Server-assigned, UTC millisecond timestamps. |

**Fail closed by construction.** Every list defaults to empty, and an empty `capabilities`, `channels` or `permissions` list grants nothing. There is no wildcard value (`*` fails validation), no capability that implies another, no tier that grants anything, and no "admin" flag: the `admin` block configures how a grant is approved and grants nothing by itself, and `admin.act` (§3) opens a door through which the agent can do only what `permissions` lists. An agent with no manifest has no access; so does an agent whose stored manifest fails `Validate()`.

Lists are sets: order carries no meaning, and duplicates are rejected rather than merged so that a manifest has one spelling.

## 2. Tier

`AgentTier` is `C`, `A`, or `H`, case-sensitive. The schema attaches **no permission to a tier**. It is carried for operators, audit records, and later policy. If a later decision wants a tier to constrain what may be granted (for example "tier C may never hold `approvals.request`"), that is a validation rule added by that decision, not an implicit meaning read into the tag today.

## 3. Capabilities

Type `Capability`, a closed string enum. Names describe the permission (`<resource>.<verb>`), not the MCP tool.

| Capability | Constant | Permits |
|---|---|---|
| `messages.read` | `CapabilityMessagesRead` | Reading channel message history. |
| `messages.post` | `CapabilityMessagesPost` | Posting messages to a channel. |
| `approvals.request` | `CapabilityApprovalsRequest` | Raising an approval. |
| `approvals.await` | `CapabilityApprovalsAwait` | Blocking on an approval's resolution. |
| `approvals.check` | `CapabilityApprovalsCheck` | Polling an approval's current state. |
| `sessions.manage` | `CapabilitySessionsManage` | Registering, heartbeating and ending the agent's own sessions (P3, #264). Checked without a channel, because a session belongs to no channel (#263, D9). |
| `runs.manage` | `CapabilityRunsManage` | Reporting runs and activity, and reading and answering interventions on the agent's own runs (P3, #264). Reporting on a run also needs the channel permission that posting to the run's audience needs; reading the interventions on its own runs is checked without a channel, like a session call. |
| `admin.act` | `CapabilityAdminAct` | Using the admin door over MCP ([ai-administrators.md](ai-administrators.md) §3.6, #1326): reading the action catalog, submitting an action and running an approved one. It says only that the agent may use the door; *what* it may do through it is the manifest's `permissions` (§1), and an agent with the capability and no grant is answered an empty catalog. Checked without a channel, like a session call. |
| `files.upload` | `CapabilityFilesUpload` | Uploading an image to a channel (#1798): over REST (`POST /v2/channels/{channel}/files`) or as the `attachments` of `post_message`. It also needs the channel permission `attach` there (§4) and membership. It grants no reading: every route that fetches a file refuses an agent, with or without it. No tool is mapped to it; see the note under the tool table. |
| `channels.create_owned` | `CapabilityChannelsCreateOwned` | Creating a public or private channel of its own (`POST /v1/channels`; Permissions V2 B5h, #3152, §11), and adding an agent with the same sponsor to one it created (`PUT /v1/channels/{channel}/members/{principal_id}`). It gives read and post in each channel it created, while it is held within the ceiling (§10). Checked without a channel. |
| `channels.join_public` | `CapabilityChannelsJoinPublic` | Listing the channel directory as a member sees it, joining a public channel and leaving a channel the agent joined or made (§11). Joining gives no read or post: those are still channel grants. Checked without a channel. |
| `directory.read` | `CapabilityDirectoryRead` | Reading the member directory (`GET /v1/directory/members`) as its sponsor may see it, never more (§11). Checked without a channel. |
| `voice.join` | `CapabilityVoiceJoin` | Using voice as a person does (Permissions V2 B4, #3240, §12): being issued a voice session, and its share companion's and viewer's, on a channel where it also holds `voice_listen` or `voice_talk` (§4). The capability alone joins nothing. No tool is mapped to it: an agent calls the REST voice routes with its credential, as it does for uploads. |

Message and approval capabilities are independent, and each approval operation is its own grant (#79): an agent that may post cannot thereby raise approvals, and one that may raise them cannot thereby observe them. The two P3 capabilities are independent of those and of each other in the same way, and so is `admin.act`: an AI administrator that must watch its own gated actions also needs `approvals.await` or `approvals.check` and `read` in its approval channel.

### Tool to capability mapping

`MCPToolCapability(tool)` and `MCPToolCapabilities()` in `pkg/schema` are the single source for this table.

| MCP tool | Required capability |
|---|---|
| `post_message` | `messages.post` |
| `read_channel` | `messages.read` |
| `request_approval` | `approvals.request` |
| `await_decision` | `approvals.await` |
| `check_decision` | `approvals.check` |
| `set_reaction`, `remove_reaction` | `messages.post` |
| `read_reactions`, `list_reactors` | `messages.read` |
| `register_session`, `heartbeat`, `end_session` | `sessions.manage` |
| `start_run`, `update_run`, `post_activity`, `poll_interventions`, `ack_intervention` | `runs.manage` |
| `describe_admin_actions`, `submit_admin_action`, `run_approved_action` | `admin.act` (#1326; the rows are added by the PR that registers the tools, per §6) |

`post_message` is one tool with one capability, `messages.post`. A call that carries `attachments` (#1798) needs `files.upload` as well, and `attach` in the channel: the server checks both inside the tool, before the post's own permission, because this table holds one capability for each tool. A call without `attachments` is not asked for either. `TestFilesUploadCapabilityAndAttachPermission` holds the table to that: no tool maps to `files.upload`.

`voice.join` (#3240) has no row and gets none: voice is a LiveKit connection the agent makes with a session the REST routes issue, so there is no tool to map. `TestVoiceGrantVocabulary` holds the table to that, and the server's structural test of the table against the registered tools is unchanged.

A tool absent from the table returns `ok == false`, which enforcement must treat as a denial. A test pins the table to exactly the registered names; `pkg/schema` cannot import the server, so that list is restated in the test, and the server's own structural tests hold the table and the tools it registers to the same set.

The mapping is keyed by MCP tool name, but the capability is the unit of authorization: a REST or WebSocket path that acts for an agent principal checks the same capability (parity, rule 4).

## 4. Channel permissions

Type `ChannelPermission`, a closed string enum; `ChannelPermissions()` returns the vocabulary. A `ChannelGrant` is `{channel_id, permissions}` with a positive channel id and a non-empty, duplicate-free permission list. The permissions are independent: none implies another. In particular `post` does not imply `read`, `post_net` does not imply `post`, `whisper` does not imply `whisper_agent`, `attach` and `post` do not imply each other, and `voice_listen` and `voice_talk` imply neither each other nor `read` or `post`.

| Permission | Constant | Permits |
|---|---|---|
| `read` | `ChannelPermissionRead` | Reading the channel's contents, including scoped messages whose audience the agent is in. No further grant is needed to read a net or a whisper. |
| `post` | `ChannelPermissionPost` | Posting channel-wide: a message with no `audience`. |
| `post_net` | `ChannelPermissionPostNet` | Posting with `{"kind": "net"}` to a net in the channel that the agent is a member (not merely a monitor) of ([ADR-005](../adr/ADR-005-nets-and-whispers.md), #114). |
| `whisper` | `ChannelPermissionWhisper` | Posting with `{"kind": "principals"}` to a list of human principals in the channel. |
| `whisper_agent` | `ChannelPermissionWhisperAgent` | The whisper list may include other agents. Separate from `whisper` for the same reason the roadmap's `reply-to-agent` capability exists: agent-to-agent traffic no human reads is its own risk. |
| `attach` | `ChannelPermissionAttach` | Uploading an image to the channel (#1798), together with the capability `files.upload`. It is not a way to post: the message that carries the image needs its own permission (`post`, `post_net` or `whisper`). |
| `voice_listen` | `ChannelPermissionVoiceListen` | Receiving the channel's voice room as a person does (#3240, §12), together with the capability `voice.join`: every track a person there receives, microphones, cameras, and screen-share video and audio alike. It publishes nothing. |
| `voice_talk` | `ChannelPermissionVoiceTalk` | Publishing in the channel's voice room as a member may (#3240, §12), together with the capability `voice.join`: the microphone, and a camera and a screen share (with its audio) through the claim routes a person uses, when the member cells of `use_camera` and `share_screen` allow them. It receives nothing. |

The three scoped-speaking permissions were added as a compatible change; existing fixtures are byte-identical and `agent-manifest-v1-nets.json` exercises them. They are enforced for the REST post (#116) and for the MCP `post_message` tool (#117) by one function, `authorizeScopedPost`; a refusal is `forbidden`, audited with reason `audience_not_granted`. Whether the agent is on the net, and as a member or a monitor, is the net's roster and not the manifest. An agent with `post_net` or `whisper` but not `messages.post` still cannot post anywhere, because the capability and the channel permission are both required.

`attach` and `files.upload` were added the same way (#1798): existing fixtures are byte-identical and `agent-manifest-v1-files.json` exercises them. The grant is the capability, the permission and membership, all three; it is decided in one function, `agentUploadGrant` (`internal/server/agent_uploads.go`), for the REST upload and for `post_message` alike. Without it the REST upload is the `403` agents had before there was a grant, whichever part is missing and whether or not the channel exists, and `post_message` answers `forbidden`, or `channel_not_found` for a channel the agent is not in. Either refusal is audited with the capability `files.upload` and the reason `capability_not_granted`, `not_a_member` or `channel_permission_not_granted`. A granted agent may upload only `image/png`, `image/jpeg` and `image/webp` (`schema.AgentUploadMediaTypes`), checked against the file's first bytes, within the server's upload size limit, and within a budget of files an hour that the server sets for every agent (`CONCHD_AGENT_UPLOADS_PER_HOUR`, default 20), besides any `rate_limits` entry for `files.upload` (§5). An agent never fetches a file: there is no `files.read`, and the two fetching routes refuse an agent whatever it holds (reason `agents_no_files`). Removing the grant takes effect at once: the grant is decided again when a REST upload's body has arrived, and a post by an agent that names files it uploaded earlier (a `conch.file_attachment.v1` payload) needs the grant in that channel at that moment, or it is refused with `invalid_file_attachment` and audited like any upload refused for want of the grant.

A capability and a channel permission are **both** required; neither substitutes for the other. `messages.post` with no channel grant can post nowhere, and a `post` grant without `messages.post` is inert. Capabilities say *what kind of thing* an agent may do; channel grants say *where*.

The schema does not check that a channel exists; the store does, on write. `PUT` rejects a grant naming a channel id that does not exist (400 `channel_not_found`). Channel ids are sequential, so accepting a grant for a channel that is not there yet would silently hand the agent whatever channel later receives that id. A grant already stored for a channel that is deleted afterwards stays valid and is inert.

## 5. Rate limits

`RateLimit` is `{capability, max, window_seconds}`: at most `max` uses of that capability in any window of `window_seconds`. Both numbers must be positive.

**One meaning for absence:** a capability with no `rate_limits` entry is *not rate limited by the manifest*. An omitted or empty `rate_limits` list therefore means no manifest-declared limit on anything. There is no other spelling of "unlimited": `max: 0` and `window_seconds: 0` are rejected, so zero never has to be interpreted. To forbid a capability outright, do not grant it.

This is the one list whose absence is permissive, and that is deliberate: a rate limit bounds a capability that has already been granted, and it never grants one. A limit entry for a capability the manifest does not grant is valid and inert, so revoking a capability does not require editing the limits in the same request.

**Enforcement (#80).** `conchd` counts uses in a sliding window per (principal, capability), in memory. A use is spent only after the capability, channel-membership and channel-permission checks have allowed the call, so a call those checks refuse costs nothing; each MCP tool call is one use (an `await_decision` wait is one use however long it polls), a WebSocket subscription is one use of `messages.read`, and a post through a webhook bound to the agent is one use of `messages.post`, from the same budget as the agent's own posts. A call that is authorized and then refused for its own content may still have cost its one use: a scoped post the net's roster refuses, an empty body on the v0 post route, a malformed `limit` on a read. Humans are never limited. Over the limit, REST answers `429` with `Retry-After` (whole seconds, at least 1, at most the window) and the usual error body with code `rate_limited`; an MCP tool error carries the same code and the same delay as `retry_after_seconds` (an MCP caller gets no headers, so the error body has the number too, over REST as well: #228). **Counters are not persisted:** a restart gives every agent a fresh window, so the worst case is one extra `max` per restart. A `window_seconds` longer than fifty years is counted as fifty years. Three things an operator should know: a webhook's token can use up its agent's `messages.post` budget, so whoever holds it can stop that agent posting for a window; the counter holds up to `max` timestamps per agent and capability, so a very loose limit is also a large one in memory; and with `--auth off` there is no verified caller, so, like the manifest itself, limits apply over MCP only. Refusals are audited as `agent_rate_limited`, thinned out so the log cannot be flooded: within a minute each of the first eight refusals of a principal and capability is a row, and after that only the 16th, 32nd, 64th…; every row carries ` count=N`, so the last one says more than half of how many there were even if the agent then stops. Repeated identical `access_denied` events from one principal, an agent's or a human's, are thinned out by the same rule: the first eight in a minute are written exactly as they always were, and the 16th, 32nd… carry ` count=N`. (A count that waited for a later row would be lost whenever the caller simply stopped.) The requests themselves are not limited. One principal's denials are counted separately for up to 256 kinds a minute; its kinds past that are counted together as one, so varying what is asked for cannot grow the log either, and nothing one principal does changes how another's denials are written.

Budgets are per capability, which gives #80 its required separation: reads have their own entry (or none) and cannot consume the `messages.post` or `approvals.request` budget.

## 6. How the vocabulary grows

Later decisions add permissions. Transmitting on a net and whispering ([ADR-005](../adr/ADR-005-nets-and-whispers.md)) landed in #114 as the per-channel permissions `post_net`, `whisper` and `whisper_agent` (§4), following this procedure, posting images in #1798 as the capability `files.upload` with the per-channel permission `attach`, and voice in #3240 as the capability `voice.join` with the per-channel permissions `voice_listen` and `voice_talk` (§12).

- **Adding a value is compatible** and needs no version bump: add the constant, add it to `Valid()` (and to `Capabilities()` for a capability), add a row to the tables here, and add a *new* fixture that uses it. Existing fixtures stay byte-identical, which is what `scripts/schema-compat.sh` gates. Per-channel grants such as net transmit and whisper are new `ChannelPermission` constants; server-wide ones such as voice publishing are new `Capability` constants.
- **A new MCP tool** adds a row to the tool mapping in the same PR that registers the tool. Until then it is unmapped and denied.
- **New optional fields** on the manifest, a grant, or a rate limit (for example a burst size) are compatible. The administrative grant (`permissions`, `admin`; #1326) landed this way: two optional fields, the `admin.act` capability, and the `AdminAction` vocabulary of `pkg/schema/admin_action.go`, with `agent-manifest-v1-admin.json` and `put-agent-manifest-request-v1-admin.json` as the new fixtures and every older fixture byte-identical, decoding with no grant. The `AdminAction` catalog grows the same way: a new action is a new constant at the end, in `AdminActions` and in `Vocabularies`.
- **Breaking, requiring `conch.agent_manifest.v2` and Nick's sign-off:** removing or renaming a value; changing what an existing value permits, including splitting one capability into two or making one imply another; changing the meaning of an absent list; widening `Permission.AgentGrantable()` (a stored manifest would then grant more than its writer wrote). Narrowing it is safe in the other direction, since `HoldsPermission` never answers true for a value that is no longer grantable, but it still needs an issue, because it silently revokes.

A value is only ever written through a server that knows it, because the server validates on write. The one way to meet an unknown value is a binary older than the stored data. In that case the manifest fails `Validate()` and the agent is denied, which is the safe direction. Clients that only display a manifest should decode it without calling `Validate()`, so that a newer server's value does not break an older `conch`.

## 7. REST shapes

Intended surface (handlers are the store/REST half of #77):

| Call | Request body | Response body |
|---|---|---|
| `PUT /v1/principals/{id}/manifest` | `PutAgentManifestRequestV1` | `PutAgentManifestResponseV1` (`{manifest}`) |
| `GET /v1/principals/{id}/manifest` | none | `GetAgentManifestResponseV1` (`{manifest}`) |

`PUT` is create-or-replace and is a **full replacement, never a merge**: the body carries `display_name`, `tier`, `capabilities`, `channels`, `rate_limits`, and a list left out is stored empty. Access that is not restated is removed. The principal id comes from the URL and `schema`, `created_at`, `updated_at` from the server; the request carries none of them. `PutAgentManifestRequestV1.Validate()` applies exactly the manifest's rules to the caller-supplied fields, so a body accepted on write validates on read.

Errors use the existing `schema.Error` body (`{code, message}`); a failed `Validate()` supplies the message.

## 8. What the consuming issues are expected to do

- **#77 (store and REST).** Persist one row per agent principal; reject a manifest for a missing or non-agent principal, or for a channel that does not exist; validate on write and again on read; set the timestamps. **Upgrade policy:** the migration creates the table and no rows. An agent that existed before has no manifest, and "no manifest" means deny once #79 enforces. No full-access manifest is generated automatically, because that would be a broad grant nobody wrote. Keeping an existing agent working across #79 therefore takes a manifest an operator writes out with `PUT`, not an exemption in code.
- **#78 (credentials).** Resolve each token to a principal id. That id is the manifest's address; there is no separate manifest id to carry.
- **#79 (enforcement) — implemented in `internal/server/authz.go`.** An agent acts only where two gates both allow it, checked in this order:
  1. **Capability.** The tool's name is mapped with `MCPToolCapability`; an unmapped tool is refused. The manifest must exist, be valid, and `Allows(capability)`. Refusal: `forbidden`. This runs before any lookup, so it reveals nothing about what exists.
  2. **Membership** of the target channel (#90). A non-member gets `channel_not_found` (or `approval_not_found`), byte-identical to an unknown target.
  3. **Channel permission.** `AllowsChannel(channel, permission)`. Refusal: `forbidden` — only members get this far.

  The permission each tool needs: `post_message` → `post` without an audience, `post_net` for a net audience, `whisper` (and `whisper_agent` if a recipient is an agent) for a whisper; `read_channel` → `read`; `request_approval` → `post` on the target channel; `check_decision` and `await_decision` → `read` on the approval's channel. Being the requester of an approval grants nothing by itself; an agent removed from a channel can no longer watch the approvals it raised there, and an in-flight `await_decision` ends on its next poll.

  Every denial is audited as `access_denied` (actor `principal:<id>`, subject `mcp:<tool>` or the route, detail `capability=… target=channel:<id> reason=…`). Reasons: `unmapped_tool`, `no_manifest`, `invalid_manifest`, `capability_not_granted`, `not_a_member`, `channel_permission_not_granted` (these three also for an upload refused for want of the grant of #1798, with `capability=files.upload`), `agents_no_files` (an agent on a route that fetches a file), `audience_not_granted` (a scoped post without `post_net`, `whisper` or `whisper_agent` for that audience), `net_monitor_only` and `net_not_on` (a scoped post refused by the net's roster: the agent only monitors the net, or is not on it, which also covers an archived or unknown net; the row carries no net id), `agents_use_mcp`, `agents_no_voice` (an agent on a voice route without the grants it needs there, or with a credential somebody without voice stands behind; and for now every agent on every voice route, §12).

  MCP always authenticates, so this applies to `/mcp` in every mode. Where the server only knows the caller under `--auth required`, the same manifest gate applies to an agent credential used on the REST message routes and the WebSocket routes, and to a webhook hook bound to an agent. The approval REST routes are the human surface: an agent credential is refused there and uses MCP instead.

  Upgrading is deny-by-default, so `conchd` logs at startup how many agent principals have no manifest.
- **#80 (rate limits).** Read `manifest.RateLimitFor(capability)`. `ok == false` means do not limit on the manifest's account. Otherwise allow at most `max` uses per `window_seconds` for that principal and capability. The counting algorithm (fixed or sliding window, how a burst is bounded), restart behaviour, and the retry metadata are #80's to choose and document; the manifest only states the budget.

## 9. Explicitly out of scope

- Enforcement, audit events, authorization error shapes, credentials, and rate-limit counters.
- Manifests for human principals. Human roles are #89; the fixed roles and configurable permissions are ADR-014.
- Listing manifests, partial updates (`PATCH`), and deleting a manifest. An agent is cut off by replacing its manifest with an empty one.
- Any MCP tool for reading or writing manifests. Agents do not administer their own permissions: the manifest route is not in the admin catalog, so an AI administrator cannot widen its own grant, and only an owner can write one that grants anything ([ai-administrators.md](ai-administrators.md) §3.1).
- How a granted agent holds a permission in the store, the admin door, the catalog table, the gate and the one-shot run. Those are [ai-administrators.md](ai-administrators.md) §3.2 to §3.5; this note owns only the manifest's shape.

## 10. The grant ceiling

Permissions V2 B5f ([#3150](https://github.com/njdaniel/conch/issues/3150); ADR-010 amendment of 2026-12-19, items 2 and 3; [03-design.md](permissions-v2/03-design.md) §5.0 and §5.3). An agent's grants never exceed what its sponsor (§5.3 item 1, [#3148](https://github.com/njdaniel/conch/issues/3148)) could do now. An agent sponsored by an owner has no ceiling. For any other sponsor, each element is within the ceiling when the sponsor, now:

| Element | Within the ceiling when the sponsor… | Suspended entry |
| --- | --- | --- |
| a channel grant (one channel permission in channel C) | is a member of C by an ordinary path (`via` `invite`, `self_join` or `added`; never `operator_standing` or `break_glass`), unbanned; and for any permission but `read`, may write in C as a person under its posting rule | `channel_id` + `channel_permission` |
| a catalog permission (`permissions`) | holds it now (`permittedTx`: role cell, brakes and requirements) | `permission` |
| a capability, `admin.act`, the `admin` block | holds an in-ceiling grant it applies to; never suspended on its own | none |
| `channels.create_owned` (#3152) | holds `create_public_channels` or `create_private_channels` now (`permittedTx`) | `capability` |
| `channels.join_public` (#3152) | is eligible to sponsor (always within, beyond that) | `capability` |
| `directory.read` (#3152) | holds `see_member_directory` now | `capability` |
| `voice_listen`, `voice_talk` in channel C (#3247) | is a member of C as for any channel grant, and holds `use_voice` now; C's posting rule is not asked | `channel_id` + `channel_permission`, reason `sponsor_not_member`, `sponsor_membership_by_operator_standing` or `sponsor_lacks_use_voice` |
| `voice.join` (#3247) | holds `use_voice` now | `capability`, reason `sponsor_lacks_use_voice` |
| the camera and the screen share of `voice_talk` (#3247) | holds `use_camera`, or `share_screen`, now | `channel_id` + `voice_talk`, reason `sponsor_lacks_use_camera` or `sponsor_lacks_share_screen`; only that use is suspended, the microphone keeps working |
| the implicit grant of a channel the agent created (#3152) | holds the create permission of the channel's visibility now; refused at use like a suspended channel grant, but not recorded: the stored manifest never held it | none |

It is held at three moments, all in the store (`internal/server/store/sponsor_ceiling.go`, one function per element kind):

- **At write** (`PUT /v1/principals/{id}/manifest`). Only an owner, the agent's sponsor or the host widens a manifest (added capability, channel permission or permission; a rate limit removed or loosened; a changed tier or admin block). Anyone else who holds `manage_members` may narrow it and is refused a widening with `403 forbidden`, before the ceiling is read. An element a write adds above the ceiling is refused `409 delegation_exceeds_sponsor`, naming the element and giving no reason, whoever writes (an owner and the host included); a channel id that names no channel is answered alike. A sponsor who is not an owner delegates only `messages.read`, `messages.post`, `approvals.request`, `approvals.await`, `approvals.check`, `sessions.manage`, `runs.manage`, `files.upload`, the three member-like capabilities of §11 and `voice.join`, and those last four within their rows above. `voice.join` is added only beside a voice grant that is within the ceiling: with none it does nothing. A `voice_talk` is not refused because the sponsor lacks the camera or the screen share: that use is suspended at once. Elements the stored manifest already holds are not asked again.
- **At use.** The server's gate reads the manifest with its suspended elements removed, in one snapshot with the sponsor (`AgentManifestForActCeiling`); `permittedTx` drops a suspended permission; and every channel write (posts, replies, approvals, uploads, reactions, run updates) re-reads the channel's ceiling inside its own transaction. A refusal is audited `access_denied` with `reason=sponsor_ceiling`.
- **On change.** A sponsor's removal, leave, ban, join or add, a role or owner-mark change, their voice switch (#3247), a reassignment and a change of the permission cells record the agent's newly suspended and restored grants (`agent_grant_suspensions`), audited `agent_grant_suspended` (`grant=…`, `reason=…`, `sponsor=…`) and `agent_grant_restored`, and tell every enabled owner and the sponsor with one `agent_grants_over_ceiling` notice, in the change's transaction. The record is only what the rows are diffed against; access is always worked out from the live rows.

A suspended grant stays in the manifest. It is listed in the manifest answers' `suspended` field, to an owner and the agent's sponsor only; it works again once the sponsor holds what it needs, and is gone for good when a narrowing write drops it. Losing the sponsor altogether still pauses the agent (#3148).

**Upgrade (D-B5-2).** Migration 84 moves each agent already above its backfilled sponsor's ceiling to the lowest-id eligible owner (`agent_sponsor_reassigned`, `reason=upgrade_over_ceiling`, and one `agent_sponsor_reassigned` notice per agent to the owners). No grant is suspended by the upgrade.

## 11. Member-like grants

Permissions V2 B5h ([#3152](https://github.com/njdaniel/conch/issues/3152); ADR-010 amendment of 2026-12-19, items 5 and 7; D-B5-1: agents are like people, private channels included). Three capabilities let an agent do what a member does with channels and the directory, each under its sponsor's ceiling (§10), each refused without it (`403 forbidden`, audited `capability_not_granted` with the capability named) before anything is looked up (a leave first looks whether the name is a temporary room the agent is in; the answer is the same). The six routes are `agent: manifest` in the route table; each refused every agent before.

- **`channels.create_owned`.** `POST /v1/channels` makes a public or private channel as a member would: the member cell of the create permission must be on, even for an agent its owner sponsors, and the sponsor must hold that permission now (`403 forbidden`, `reason=sponsor_ceiling`, before the member cell is asked). The agent's creations count against its own per-member channel cap and daily bound, never uncapped, and also against its sponsor's lifetime cap: a capped sponsor and the agents it sponsors share one `channels_per_member` budget, so the sponsor and its agents together never create more than the sponsor could alone. A sponsor who holds `manage_channels` is uncapped, and its agent keeps only its own cap. A capped member's own agents therefore share, and can use up, that member's lifetime channel budget. It is the channel's only member, with no manager standing and no right to decide (`manages: false`; audited `channel_created` with `agent_owned=1` and `member_added` with `can_decide=0`). The store records the channel as the agent's (`agent_owned_channels`); while the capability is held within the ceiling, and the sponsor holds the create permission of the channel's visibility, the agent has read and post there without a channel grant. They still need `messages.read` and `messages.post`. The implicit grant is read and post only, at the gate and in each write's transaction: a net post, a whisper, an upload, or a reaction to a scoped message there needs an explicit grant. When the grant ends (the owner turns the create cell off, or an operator switches the channel to a visibility the sponsor may not create), the agent's open sockets on the channel close at once. It has no moderation: every other channel-manager route refuses it. In a channel it created it may add an enabled agent with its own sponsor (`PUT .../members/{principal_id}`, `204`; no `can_decide` or `manages` in the body, `403`); every other target, a person included, is the one `404 principal_not_found`, counted against its refused adds; a channel it is in and did not make is `403 forbidden`. A same-sponsor agent it added is removed only by an operator: neither the creator, which has no manager standing, nor a channel manager (the added agent did not join on its own) can remove it.
- **`channels.join_public`.** `GET /v1/directory/channels` lists what a member sees (every public channel and the private channels it is in; `?scope=all` is `403`), but of the temporary rooms only those the agent is in and those it could join by the lobby's voice grants ([voice-control-plane.md](voice-control-plane.md) §15). `POST .../join` joins a public channel, under a member's rules and bans; the sponsor must be eligible and not banned from the channel (`403 channel_not_joinable`); a private channel it is not in is the uniform `404 channel_not_found`. `POST .../leave` leaves a channel it joined or made; one a person put it in is `403 forbidden`, and stays that person's to change. A temporary room it is in it always may leave, without this capability ([voice-control-plane.md](voice-control-plane.md) §15). A channel manager may remove an agent that joined their channel itself (not one it made), as they may a member who joined.
- **`directory.read`.** `GET /v1/directory/members` answers the sponsor's may-know view: everyone when the sponsor holds `see_member_directory` and the member cell is on, else the people the sponsor shares a channel with; never the operator fields, whatever the sponsor's role.

No MCP tool is mapped to the three yet: the REST routes come first (ADR-001), and a tool's row is added by the PR that registers it.

## 12. Voice grants

Permissions V2 B4 ([#3240](https://github.com/njdaniel/conch/issues/3240) for the schema; ADR-004 as amended on 2026-12-24; [03-design.md](permissions-v2/03-design.md) §5.2 "Grants", decisions D-B4-1 to D-B4-6 on #3227). Agents are like people in voice: they receive and publish what a member may, are marked as agents in metadata they cannot change, and their joins and leaves are audited.

- **The values.** The capability `voice.join` (§3) and the channel permissions `voice_listen` and `voice_talk` (§4). An agent uses voice in a channel with `voice.join`, at least one of the two on that channel, and membership. `voice_listen` is all or nothing, as a person's subscription is (LiveKit's token has no audio-only switch). They were added as a compatible change: no version bump, every older fixture byte-identical and decoding with no voice. `agent-manifest-v1-voice-listen.json`, `agent-manifest-v1-voice-talk.json`, `agent-manifest-v1-voice.json`, `put-agent-manifest-request-v1-voice.json` and `get-agent-manifest-response-v1-voice.json` exercise them, and `TestManifestGoldenResponseVoice` holds the server's PUT and GET answers to the last.
- **No voice yet.** A manifest carrying them is accepted and stored, and joins nothing: every voice route still refuses every agent with `agents_no_voice` (`TestAgentVoiceIsStopped`). The routes have an agent's checks and tokens (#3242, [voice-control-plane.md](voice-control-plane.md) §15), the passes judge it by its grants (#3243) and its connection is marked as an agent's in LiveKit (#3244), all behind one constant that stays off until the clients mark an agent too (#3245).
- **Who writes them** (#3241, #3247; 03 §5.2 "Who grants", §5.3 item 5). An owner by their own act (signed in, or with a credential nobody but an owner or they themselves stand behind) and the host add one directly. The sponsor adds one within the ceiling (§10), held for approval like every other widening of theirs: the request goes to the agent-scope channel, a `manage_members` holder who is neither the writer nor the sponsor (or an owner) decides it, and it is applied once, with the ceiling read again. An owner's write on a credential somebody else made is held the same way. Any other `manage_members` holder is refused `403 forbidden`, and so is every agent: an agent gives no agent voice. The ceiling holds whoever writes, so neither an owner nor the host gives an operator's agent voice where that operator has none; an owner who sponsors has no ceiling. Anyone who may narrow the manifest removes one at once. A voice grant already stored is not asked again.
- **Adding one ends foreign access** (#3241; ADR-014 A4). In the same transaction, the agent's credentials and hooks end when anybody stands behind them who is not the agent, the host or an owner whose account is enabled (#3242) and does not hold `use_voice` now, or is not a member of every channel the new manifest gives voice in. Makers who cannot be told count as such. A row from before migration 93 (`made_with` is NULL), which is every credential and hook that exists when a server is upgraded from alpha.33, records only its issuer (`issued_by`): only they are checked, and whoever made the credential the issuer used is not known and does not count. The rule for widening `Permissions` has the same limit. Each is audited as any revocation, and one `agent_access_revoked` row counts them with `reason=voice widened`. A write that also widens Permissions follows that wider rule.
- **The brake.** `PUT /v1/principals/{id}/voice-permission` and the AI administrator's `set_voice_permission` take an agent as they take a person (#3241): stored and audited; the live effect is #3243. The same switch on a sponsor who is not an owner suspends the voice of every agent they sponsor (#3247), in the same transaction.
- **The disclosure.** `conch admin manifest put` says, before it adds one, that the agent will hear and see everything in the channel's voice and may keep it, and asks; `--yes` skips the question (#3241).
- **The sponsor's part, at use** (#3247). `agentMediaHeldTx` asks of the sponsor what it asks of the members' cells: `use_voice`, `use_camera` and `share_screen`, now. The voice routes, the claims' second look under the room's claims and the passes all go through it and the manifest as the ceiling leaves it, so a loss ends the agent's voice, or its camera or share alone, before the change that caused it is answered, a claim in flight included. No permission table can give members one of the three that operators lack, so on its own this part bites when a sponsor's voice is switched off; the cells are asked all the same.
- **One use suspended.** A camera or screen-share reason stands on a `voice_talk` and suspends that use alone: `withoutSuspended` keeps the grant, and with it the microphone. Each has a record of its own (`channel:<id>/voice_talk/camera`, `channel:<id>/voice_talk/screen_share` in `agent_grant_suspensions` and the audit rows' `grant=`), so both can stand at once, beside the grant's own, and each is lifted for itself. A sponsor without `use_voice` has all three. A dry run counts such a `voice_talk` as one grant. A binary older than #3247 drops these records at the next change and decides nothing by them.
- **The ceiling's reasons.** `SuspendedGrantReason` gains `sponsor_lacks_use_voice`, `sponsor_lacks_use_camera` and `sponsor_lacks_share_screen`, so the owner's list says which media permission the sponsor lacks. `SuspendedGrantV1.Validate` takes `sponsor_lacks_use_voice` only on `voice.join`, `voice_listen` or `voice_talk`, and the other two only on `voice_talk`, the one that publishes. They are client-tolerant, as the other reasons are.
- **Audit reasons.** The voice audit rows' reasons are the server's audit detail, not a `pkg/schema` vocabulary (`internal/server/voice_presence.go`, `internal/server/store/voice.go`), so the children that write them add them: `voice_participant_removed` with `reason=identity_mismatch` (an agent's reported name or attributes differ from what conchd derived), `voice_left` with `reason=unobserved_restart` (restart reconciliation), and the holder-invalid rotation reasons `agent_manifest` (the manifest, as the sponsor's ceiling leaves it, no longer grants voice on the channel), `agent_brake` (the agent's voice brake, or the member cell of `use_voice`, is off; or that of `share_screen` or `use_camera` is, and the agent was given that source in the room) and `agent_issuer` (the credential's issuer could no longer hold the grant).
- **Downgrading.** A binary older than #3240 refuses a manifest naming `voice.join`, `voice_listen` or `voice_talk` (§6): downgrading a server that stores one denies that agent everything until the manifest is rewritten without them. The release note says so.

## Open questions

Each has a default taken in this slice, so nothing blocks; the dispatcher should confirm or overrule.

1. **Which channel permission do the approval tools need?** Decided in #79 as proposed: `request_approval` needs `post` on the target channel; `await_decision` and `check_decision` need `read` on the approval's channel. It lives in the enforcement code (`authz.go` / `mcp.go`), not in `pkg/schema`.
2. **What do the tiers mean?** D10 names `C/A/H` without defining them in this repository. The schema treats the tier as an opaque label with no permission attached. In particular an agent tagged `H` is accepted; if `H` is reserved for humans, tell me and the agent vocabulary shrinks to `C`, `A` before anything is published.
3. **`display_name` and the principal's `name`.** `PrincipalV0.name` already exists. The manifest carries its own `display_name` because #77 lists it; they can disagree. Options: keep both (handle and label), or have the store copy one into the other. Default: keep both, no coupling.
4. **Is "no entry means not rate limited" the right default?** The alternative is a server-wide default budget applied when the manifest is silent. That would be a `conchd` configuration matter in #80 and would not change this shape, but the note above would need to say "the server default applies" in place of "not rate limited".
5. **Should one manifest-wide budget exist alongside per-capability ones?** Left out as not needed by #80's criteria. It could be added later as an optional field without a version bump.
6. **Canonical ordering.** `Validate()` accepts lists in any order. If the store should normalise order on write (stable diffs, stable audit records), that is a store rule; say so and it goes into the #77 store brief.
7. **Tool name list duplication.** The five tool names are restated in a `pkg/schema` test. Exporting them as constants from `pkg/schema` for the server to register with would remove the duplication, but it touches `internal/server/mcp.go`, which is approval-path and outside this slice.
