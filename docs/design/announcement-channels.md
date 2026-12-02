# Announcement channels

**Status** — Accepted by Nick on 2026-12-02 ("merge 2405 with your recommendations"), [issue #2363](https://github.com/njdaniel/conch/issues/2363). The decisions are in §7.
**Baseline** — `e54bb2a2`, 2026-12-02. The proposal follows the channel settings
and live update paths described in [channel topic](channel-topic.md).

An operator can make an existing channel an announcement channel and later
reopen it for ordinary posting. Members can still read history and react.
Channel visibility and join rules are independent of posting mode.

## 1. Wire contract

`PUT /v1/channels/{id}/settings` accepts `ChannelSettingsRequestV1` with one
additional optional field, `posting`, and returns `ChannelSettingsResponseV1`.
Existing settings keep their authorization, warnings and side effects.

```json
{"posting":"managers"}
```

| Wire value | Meaning |
| --- | --- |
| `everyone` | Default for existing and new channels. Apply today's posting rules. |
| `managers` | Apply the posting rules in §2. |
| Omitted or `null` in a settings request | Keep the stored value, like the other optional settings. |

An empty or unknown string is `400 invalid_request`. A request with no setting
to apply is also `400 invalid_request`. The request can change `posting` alongside
`visibility`, `default` and `archived` in one transaction. For example, a
successful response contains `channel.posting: "managers"` alongside the usual
channel fields. Allow either mode on a public, private, default or archived
channel. Archive and restore retain the selected mode.

- In `pkg/schema/channel.go`, add the closed `ChannelPosting` string vocabulary
  and `Posting *ChannelPosting` with `json:"posting,omitempty"` on
  `ChannelSettingsRequestV1`. The response gains `posting` through its nested
  `ChannelV0` and keeps `open_signup_turned_off` and `warnings`.
- Add `Posting ChannelPosting` with `json:"posting,omitempty"` to `ChannelV0`,
  `ChannelListingV1` and `ChannelDocV1`. A new server emits either concrete
  value. A client reads an absent value as `everyone`. `ChannelV0` supplies
  lists and the existing create, join, rename, topic and settings responses.
  `ChannelListingV1` supplies the directory. `ChannelDocV1` supplies the live
  `conch.channel.v1` projection. Keep existing visibility on all three.
- `ChannelMemberV1`, `ChannelMembersV1` and membership requests retain their
  shape. `manages` already expresses the channel grant. `whoami.role` supplies
  operator standing. Agent posting rights come from the manifest.

All existing message endpoints enforce the stored mode regardless of client
version. A valid post by a member refused by the announcement rule gets HTTP
`403` with this ordinary `schema.Error` body, including on the v0 and v1 POSTs.

```json
{"code":"channel_announcement_only","message":"Posting is restricted in this channel. Ask a channel manager or operator if you need to post."}
```

Define `ErrorCodeChannelAnnouncementOnly` alongside the channel error codes.
Return it only after the caller is entitled to know the channel. Unknown and
inaccessible channels retain the same `404 channel_not_found`. Keep the
existing `409 channel_archived` for archived writes and the existing thread
visibility errors. Refusals store no message, file links or revisions and emit
no message, notification or success audit.

### Versioning and golden fixtures

The [schema-change skill](../../.claude/skills/schema-change/SKILL.md) keeps
the current versions for compatible changes such as optional fields, new types
and docs. Removing, renaming or retyping a field, adding a required field or
changing published semantics requires a new version alongside the old one,
with the old published type and fixtures preserved and the registry or dispatch
updated where applicable. Confirm the issue covers the change and record Nick's
sign-off on the issue before writing code for a breaking change. This proposal
also seeks Nick's design sign-off on #2363 before implementation.

The settings and view changes are additive. Existing settings requests keep
their meaning, and the new denial uses the existing `schema.Error` when the
operator opts into a stricter channel policy. Keep the current wire versions
and the `conch.channel.v1` dispatch key. See Question 6 for the correction to
the original version proposal.

Regenerate the goldens under `pkg/schema/testdata/` with every existing file
byte-identical, including the published settings, views and error fixtures.
If regeneration changes an existing fixture, revisit the change as breaking
and version the affected shape. Add these fixtures and register them in the
schema golden tests.

| Added fixtures | Coverage |
| --- | --- |
| `channel-settings-request-v1-posting-everyone.json`, `channel-settings-request-v1-posting-managers.json` | Explicit settings values. The published `channel-settings-request-v1.json` already covers omission. Test `null`, invalid values and empty requests in validation tests. |
| `channel-settings-response-v1-posting-everyone.json`, `channel-settings-response-v1-posting-managers.json` | Mode in the nested channel of a successful settings response. Existing response fixtures still cover omission, the open-sign-up flag and warnings. |
| `channel-v0-posting.json`, `channel-listing-v1-posting.json`, `channel-v1-posting.json` | Optional field in the REST channel, directory entry and live channel document. |
| `error-channel-announcement-only.json` | Existing error shape with the new code and message. |
| `submit-admin-action-request-v1-set-channel-posting.json`, `admin-catalog-response-v1-set-channel-posting.json`, `admin-action-v1-set-channel-posting.json`, `conch-approval-v1-admin-action-set-channel-posting.json` | If Nick approves the MCP action, cover its submission, gated catalog entry, typed action payload and enclosing approval using the existing versions. |

Add `ChannelPosting` to `pkg/schema/vocabularies.go` and use the existing
settings and channel family registrations in `pkg/schema/ts.go`. If the MCP
action ships, add its value to the existing `AdminAction` vocabulary, which
is closed on the server and tolerant in generated clients. Run
`go generate ./pkg/schema` and include the generated files under
`web/src/schema/` in the implementation PR. The generator owns `generated.ts`
and `generated.families.ts`. Run `./scripts/schema-compat.sh`,
`go test ./pkg/schema/...` and `./scripts/schema-ts-check.sh`. Include passing
checks and the compatibility results below in that PR, reference #2363 and
apply `area/schema` and the approval-path requirements in §6.

### Compatibility diff

| Pair | Expected behavior |
| --- | --- |
| Old client → new server | Existing settings writes without `posting` succeed under the same conditions and preserve the stored mode. Old REST and events WS readers ignore the unknown optional `posting` key. MCP readers can ignore the additional output field. An old composer may still offer a send. An otherwise valid post refused by the mode gets HTTP `403 channel_announcement_only` with the message above through the existing error decoder. MCP returns `isError: true` and the same `schema.Error` in `structuredContent` and JSON text. Channel invisibility still yields `404 channel_not_found`, and archived writes still yield `409 channel_archived`. |
| New client → old server | A missing `posting` field on REST, events WS or MCP reads is interpreted as `everyone`. Keep ordinary settings and posting available and hide the mode control when the server omits the field. For an otherwise authorized settings request carrying `posting`, the older server's strict v1 decoder returns HTTP `400 invalid_request` with `request body must be valid JSON`. This applies to `posting: null` and requests that also include a valid legacy setting. The entire write is refused. Surface that response and leave the requested change unapplied. |
| MCP catalog across versions, if the action ships | The client-tolerant `AdminAction` decoder keeps `set_channel_posting` as a literal string on old clients. A new client treats its absence from `describe_admin_actions` as unavailable. An explicit submission to the old server returns `isError: true` with `admin_action_unknown` in `schema.Error` (HTTP 400 at the REST admin door). |

## 2. Authorization

In `managers` mode, a posting principal must be an enabled channel member.
Apply the following rule after existing authentication and membership checks.

| Principal | Posting allowed in `managers` mode |
| --- | --- |
| Signed-in person | A current channel manager (`channel_members.manages`) or an operator (`role=operator`, including the owner). |
| Ordinary member or guest | No. |
| Authenticated agent | `messages.post` capability and the channel's explicit `post` grant. A net or whisper still requires its existing scoped grants and audience checks. Inline and pending attachments still require their existing file grants. |
| Webhook or unauthenticated author | No. A hook is a delegated credential and an auth-off body supplies its own `author_id`. Both still work under their existing rules in `everyone` mode. |

Apply this rule to channel-wide, net and whisper posts, thread replies, body
edits, channel uploads, new runs, intervention requests and approval requests.
An agent must also meet the existing requirements for its run's audience or
its approval request. A member who loses posting access can still read threads
and react or remove their own reactions under existing rules. Replies default
to restricted, and reactions default to allowed. Eligible editors still need
to own the message and meet the edit window. Moderation, decisions on existing
approvals and direct messages use their existing rules.

Changing `posting` uses the existing channel settings gate, `manage_channels`.
Channel managers get posting standing in their channel. A settings write still
requires the server permission. Keep existing settings authority in auth-off
mode so an operator of that server can restore `everyone`.

## 3. Enforcement points

Paths below are relative to `internal/server/`. Use one shared posting rule
over a server-established actor and channel. Carry the origin explicitly so a
hook or auth-off request cannot qualify through its attributed author ID.
Perform early checks before expensive upload work. Move MCP inline staging
after the posting check and, for a reply, after root visibility is established.
Recheck mode, current standing and the agent's `post` grant under the SQLite
write lock. Reuse `agentManifestTx` and the existing membership and principal
lookups. Keep existing audience, file-ownership, history and rate-limit checks.
Spend an agent's existing post budget at most once per attempt.

| File and function | Enforcement |
| --- | --- |
| `messages.go` — `handlePostMessage`, `handlePostMessageV1`, `handlePostMessageV2`, `postMessage` | All REST post versions enter here. Apply the rule to the wide branch after membership and map its store refusal to 403. Author binding stays in `auth.go` `bindAuthor`. |
| `messages.go` — `postScopedMessage`, `storeScopedPost`, `postReply`, `scopedPostRefusal`, `scopedPostStatus` | Gate nets, whispers and replies. Keep the root visibility check before a thread-specific refusal. Map the shared store refusal to the same structured error and HTTP 403. |
| `message_edit.go` — `handleEditMessage`, `messageEditStoreError`, `writeMessageEditError` | Map the posting refusal to 403 for body edits. Keep the existing human, ownership and visibility gates. |
| `mcp.go` — `mcpServerFor`, `postMessageMCP`, `postScopedMessageMCP` and `authz.go` — `postReplyMCP`, `grantedChannel.insertMessage`, `grantedChannel.insertScopedMessage`, `replyChannel.insertReply` | The single `post_message` tool covers wide, scoped and threaded posts. Enforce the same rule and return a structured MCP tool error via `mcpToolError`. Keep existing capability and channel grant checks, including `authz.go` `authorizeScopedPostGates`. |
| `files.go` — `handleUploadFile` and `agent_uploads.go` — `agentUploadChannel`, `agentAttachRefusal`, `callerAttachRefusal`, `agentScope.prepareUploads` | Apply the rule before `POST /v2/channels/{channel}/files` reads the body or MCP stages an inline attachment. Recheck on publish so a pending file created in `everyone` mode cannot bypass the rule. Retain the independent `files.upload`, `attach` and ownership checks. |
| `hooks.go` — `handleIngestHook`, then `messages.go` — `postMessage` | `POST /v1/hooks/{token}` passes hook origin to the shared rule. Valid hook posts denied by the new mode get 403. Invalid hooks and failed existing membership/manifest gates retain their current 404. |
| `ws.go` — `handleWS`, `handleWSV1`, `handleWSV2`, `handleWSVersion`; `events_ws.go` — `handleEventsWS`; `keepalive.go` — `keepAlive` | These sockets deliver server events. `CloseRead` handles the client side of the connection. There is no inbound chat send handler. The web composer uses REST. |
| `store/queries.go` — `InsertMessageV1`, `insertChannelWideTx`; `store/audience.go` — `InsertScopedMessage`, `InsertReplyMessage`, `insertScopedTx` | These transactions cover both channel message INSERTs. Apply the rule before inserting and before `recordUploadsTx` on paths with inline files. Keep `attachFilesTx` in the authorized message transaction. |
| `store/audience.go` — `EditOwnMessage`; `store/files.go` — `InsertFile`, `insertFileTx`, `InsertMessageWithUploads`, `recordUploadsTx` | Recheck the edit after the caller and target visibility checks and before updating body or revisions. Recheck uploads before any file row, audit or placement. A refused inline upload rolls back with its message. |
| `store/runs.go` — `CreateRun`; `store/interventions.go` — `CreateIntervention` | Check posting rights after visibility checks and before storing the run or intervention. |
| `store/approvals.go` — `CreateApproval` | Check posting rights in the approval's channel before storing a request from REST, MCP or the admin action flow. The approvals manager notifies only after the write succeeds. |

Sync the MCP tool definitions in `internal/server` and the REST and WS handler
docs in the same PR as the schema changes. Document the settings request,
the channel list and directory responses, the write refusal and the live
`conch.channel.v1` field. `post_message` keeps its input and success output
shapes. Update its description to document the grant and the `schema.Error`
refusal. In `mcp.go`, add optional `posting` typed as `schema.ChannelPosting`
to the registered `read_channel` output (`mcpListMessagesOutput`), sourced
from the same authorized channel via `readChannelMCP`, as with `topic`. The
MCP admin `list_channels` action gets the field from the directory result.
Verify the affected tool schemas in `tools/list` and the actual results.

For admin writes, propose `set_channel_posting` via the existing
`submit_admin_action` tool and `admin_actions.go` catalog. Target the settings
route by channel ID, require `manage_channels`, accept a single concrete
`posting` value, mark `changesTarget`, and require human approval in both
directions. If included, sync the catalog and the MCP admin tool definitions
that reference the action. The action uses the existing `conch.admin_action.v1`
payload and approval envelope. Update [the approval object design](approval-object.md)
in the same PR for changes to approval shapes, including the new payload case
if the action ships.

## 4. Store, audit and live updates

- Ship the SQLite migration in the same PR. Append `channel_posting` to
  `namedMigrations` in `internal/server/store/store.go` and run
  `go generate ./internal/server/store` to update
  `internal/server/store/migrations.lock`. On the
  baseline, the generated line is `65 channel_posting unreleased`, after
  `64 password_recovery_requests unreleased`. If another migration lands first, regenerate
  against the new order and keep the existing entries. Add SQLite column
  `posting TEXT NOT NULL DEFAULT 'everyone' CHECK (posting IN ('everyone', 'managers'))`
  to `channels`. The migration advances SQLite `user_version` and keeps old
  rows readable. Existing and newly created rows default to `everyone`.
  The old binary refuses a migrated database with
  `store: database schema version 65 is newer than this binary (max 64)` on
  the stated baseline.
- Add `Posting` to `store.Channel` and `ChannelSettingsChange`. Update
  `channelColumns`, `scanChannel`, the explicit projections in
  `store/channels_self.go` and `store/members.go`, and creation return values.
  Use `store.ChannelSettings` and its existing transaction and permission
  recheck. On a real transition, append
  `posting=everyone->managers` or `posting=managers->everyone` to the existing
  `channel_settings_changed` audit row. Its actor is the existing settings
  actor and its subject is `channel:<id>`. Preserve a single row for a combined
  settings change. An identical request produces no new row or events.
- Populate the views through `channels.go` `channelFromStore`,
  `channel_join.go` `handleChannelDirectory` and `events_ws.go`
  `eventsStream.sendRef`. After commit, use the existing `eventChannel` and
  `channelRenamedLists` notifications for the channel view and members'
  channel list refresh. Existing private-channel sight rules still apply.

## 5. Web

Add a posting control to `ChannelSettingsAsk.tsx` and both callers in `App.tsx`
and `admin/ChannelsSection.tsx`. Use the existing settings operation in
`api.ts` and `platform/operations.ts` for posting changes. Keep track of whether
the server sent the field so the control follows the compatibility rules in
§1. Apply the returned mode and feed live channel changes through the settings
reducer in `state/channels.ts`.

In `Conversation.tsx`, hide `Composer` and `ThreadView`'s reply form when the
signed-in person lacks posting standing. Show “Only channel managers and
operators can post here.” in the composer position. Hide edit entry points
and attachment actions there. Keep history, thread reading and reactions
available, with the archived notice taking precedence. Use `manages` and
`whoami.role` for eligibility, and re-evaluate on membership and live setting
updates. In `App.tsx`, map a stale post or upload's 403 to the status line,
refresh the channel list, and retain the refused text and attachments in the
failed send. Offer retry when posting is available again.

## 6. Verification

| Layer | Cases |
| --- | --- |
| Schema | Golden round trips and compatibility checks in §1, including both client/server directions. Test omitted and `null` posting, both modes, a bad enum and an empty request. |
| Store tables | Upgrade a database from immediately before the `channel_posting` migration with existing channels, create a channel, set and restore, combine settings, repeat a no-op and verify the actor, subject and old/new values. Table-test person, manager, operator, guest, agent with/without `post`, hook and auth-off across the write paths. Order a settings or grant revocation before an attempted write to verify the transaction rechecks it. Assert unchanged message, revision and attachment state after refusal. |
| Handler tables | Cover v0/v1/v2 POSTs, scoped posts, replies to wide and scoped roots, edits, raw uploads, pending files, hooks and MCP inline uploads. Exercise settings writes preserving the mode and switching it in both directions. Assert status and code, no success audit or delivery on refusal, unchanged archive and invisibility errors, reactions by a member, and delivery on success. |
| Isolation | Add a row in `e2e/isolation/matrix.go` in which a member of B tries the same valid post to A's private announcement channel and to a nonexistent name. Both return the same 404, with no posting-mode disclosure or write. Add a joined non-manager in A who gets the explicit 403, and verify no channel event leaks to B. |
| Web Playwright | An operator switches a channel to `managers` while a member has it open. Both composers disappear for the member, who can still read and react. The operator and a channel manager can still post. An in-flight denied send keeps its text and shows the explanation. Switching back restores the composers without reload. |

The process checks require the implementation PR to carry `approval-path`
because it touches `internal/server/mcp.go`, including if the admin action is
deferred. Nick merges it personally. Exercise the full approval chain against
a real `conchd` and verify request → ntfy notify (including degraded delivery)
→ human resolution → audit. Verify that requests in `managers` mode require
posting rights and that decisions follow the existing approval rules in both
modes. If the admin action ships, extend the AI-administrator scenario to
submit, notify, approve, run the stored change once, and verify the audit and
stored mode in both directions. Also reject a request and verify that the mode
stays in place. Follow the [dogfood-check skill](../../.claude/skills/dogfood-check/SKILL.md)
with `go run ./e2e/dogfood` for the implementation PR and after merge, and
report the result. Before release, `go run ./e2e/p2-hardening` runs the same
canary as its last step. A failing dogfood check blocks merge and release.

## 7. Decisions (Nick, 2026-12-02: the recommendations adopted)

- **Q1 and Q6:** settings stay at v1. `posting` is an optional field on `ChannelSettingsRequestV1` and `ChannelSettingsResponseV1` and on `PUT /v1/channels/{id}/settings`, with no schema version bump (Q6 supersedes Q1's v2).
- **Q2:** in `managers` mode, replies and edits are restricted like posts; reactions stay allowed.
- **Q3:** a joined operator may post even with `manage_channels` disabled; changing the setting still needs `manage_channels`.
- **Q4:** a webhook does not inherit announcement rights; posting needs an authenticated user or agent.
- **Q5:** AI administrators switch modes only through the existing approval flow, in both directions.

> approval requests restricted like posts, principal's decision on review, 2026-12-02; Nick may overrule

### The questions as asked


1. **Settings version.** Approve `ChannelSettingsRequestV2` and
   `ChannelSettingsResponseV2` at `/v2`, with additive channel views and the
   existing posting endpoints? Recommend this so old writes still work and
   old senders receive the same explicit 403 when restricted.
2. **Posting scope.** Should members be able to reply or edit after a switch?
   Recommend restricting replies and edits like posts, and allowing reactions.
3. **Operator standing.** Should a joined operator with `manage_channels`
   disabled still post? Recommend yes. Posting relies on role and membership,
   while changing the setting still requires `manage_channels`.
4. **Webhook access.** Should a hook inherit its principal's announcement
   rights? Recommend requiring an authenticated user or agent to post.
5. **MCP administration.** Should AI administrators be able to switch modes?
   Recommend the existing approval flow in both directions. Agent posting
   itself still uses the manifest and the common posting rule.
6. **Correction to Question 1.** Can we keep `ChannelSettingsRequestV1`,
   `ChannelSettingsResponseV1` and `PUT /v1/channels/{id}/settings` as proposed
   in §1? The schema-change skill calls for no version bump for an optional
   field. The original v2 recommendation would need a breaking change to the
   published settings contract and Nick's sign-off on #2363 before coding.
