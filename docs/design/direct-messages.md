# Design: local 1:1 direct messages and private voice calls

- **Status:** Proposed with [ADR-017](../adr/ADR-017-local-direct-messages-and-calls.md) (2026-11-19). Accepted when Nick merges the PR that adds both.
- **Issue:** [#2038](https://github.com/njdaniel/conch/issues/2038); epic [#2013](https://github.com/njdaniel/conch/issues/2013); decision on [#1501](https://github.com/njdaniel/conch/issues/1501).
- **Owners:** protocol-designer (fixtures, §2), server-engineer (§3–§9), web-engineer and voice-engineer (clients).

ADR-017 decides. This note says how: the wire sketch the fixtures issues start from, who may do what to whom, the call states, the limits, how fast access ends, what is audited, and how act-as credentials are told apart. Names of routes, types and frames below are a **sketch**: #2016 (DM fixtures) and #2029 (call fixtures) fix them through the `schema-change` skill, and may rename them without reopening this note. The rules are not a sketch: a child that wants to change a rule, a bound or a refusal code's meaning changes this note first, in its own PR.

All line references are to main at the commit this note merges on.

## 1. Scope

In v1: open or resume a conversation with one other person; send plain text and images; edit and remove one's own messages; read marks and unread counts; search within one conversation; content-free push; voice calls with ringing on every signed-in browser and desktop, answer, decline, cancel, hang up, missed calls. Clients: browser and desktop for everything; TUI and CLI for DMs only.

Out of v1 (ADR-017, cut list): camera and screen share in calls; companion identities in call rooms; reactions, threads, mentions, audiences and typed payloads in DMs; inbox-wide search; TUI calls; contact preferences beyond the three in §3.3; native mobile ringing; phones at all until ADR-016 Decision 10 is amended (#2037); "report a DM"; group conversations (#1501).

## 2. Fixtures sketch

### 2.1 Resources

| Resource | Fields (sketch) | Notes |
|---|---|---|
| Conversation | `id`, `peer` (the other principal, as the directory shows it to the caller, or a former-member label), `created_at`, `last_message_at`, `unread`, `hidden` (the caller's own flag) | Never carries the caller's own id as a field to fill in: the caller is implicit. The store keeps `lo`, `hi`. |
| DM message | `id`, `conversation_id`, `author_id`, `body`, `files`, `created_at`, `edited_at`, `removed` | Own id space, scoped by resource type. No `payload`, `audience`, `thread_root_id`, `mentions`. |
| DM read state | `conversation_id`, `last_read_id`, `updated_at` | Same clamp as channels: a mark above the newest visible message is taken as that message (`internal/server/store/read_state.go:71-76`). |
| Call attempt | `id`, `conversation_id`, `caller_id`, `callee_id`, `state`, `reason`, `revision`, `ring_deadline`, `join_deadline`, `created_at`, `ended_at` | The selected endpoints (credential ids) are stored, never sent to the other side. |
| Call session | `room`, `token`, `url`, `expires_at` | Only to a selected endpoint, after acceptance (§4). |

`MessageV2`, `ReadStateV1`, `FileV1` and `NotificationSummaryV1` all require `channel_id > 0` (`pkg/schema/message_v2.go:249`, `pkg/schema/read_state.go:54`, `pkg/schema/file.go:124`, `pkg/schema/notification.go:224`). DMs therefore get new types, and the pending-notifications response needs a version that can carry a DM summary. The `NotificationKind` vocabulary (`pkg/schema/notification.go:161-167`) gains a DM value and a missed-call value.

**Decided in #2240:** a missed call is not a summary, and `NotificationKind` gains no missed-call value. A summary requires a positive `message_id` and a context kind, which a v2 client checks strictly, and a missed call has no message; bending one would make an older client refuse the whole page. So the v2 page (`ListPendingNotificationsResponseV2`) carries an optional `missed_calls` list of `conch.missed_call_notification.v1` entries beside its summaries, omitted when empty: an addition with no version bump, since a client built before it ignores the key (Go's decoder) or drops it (the browser's `fromServer`). An entry names the attempt and its revision (the dedup key), the conversation, the caller and when it was missed, and nothing else of the call. It is the callee's alone, under the feed's rule for DMs (a person's own sign-in, a policy other than `off`, the conversation visible) and the call history's pair check (`privateCallPairTx`: where the history refuses the pair, there is no entry and no wake), for a day after the miss (`MissedCallPendingSeconds`) or until the callee next marks the conversation read. Marking a conversation read always records when (`dm_read_marks.read_at`), even when `last_read_id` does not move, as in an empty or fully read conversation; `last_read_id`, its `updated_at` and unread counts keep their meaning. The caller's name follows the DM list's rule: a conversation with no message names its peer only to someone who may know them. Blocks are the client's to apply, as for DM summaries: the server returns the callee's own data, so a client must filter out entries whose caller the callee has blocked. Entries share the page bound and the opaque cursor with summaries, ordered by when they were missed (after a DM of the same conversation at the same millisecond), so one walk gives an attempt once. The attempt that becomes `missed` also queues one content-free Web Push wake for the callee, through the DM push rule (`MissedCallPushTargets`), rechecked before each attempt as a DM's is.

### 2.2 Routes (sketch)

| Route | Does |
|---|---|
| `POST /v1/dms` `{principal_id}` | Open or resume. Returns the conversation. Creates nothing the other person can see. |
| `GET /v1/dms` | The caller's inbox: conversations with at least one message or call attempt the caller may see, not hidden by the caller. Paged. |
| `GET /v1/dms/{id}` | One conversation. |
| `GET /v1/dms/{id}/messages` | Page of messages, the channel pagination conventions. |
| `POST /v1/dms/{id}/messages` | Send. Refuses `payload`, `audience` and `thread_root_id` with 400 `invalid_request`. |
| `PATCH /v1/dms/{id}/messages/{message_id}` | Edit one's own message. |
| `DELETE /v1/dms/{id}/messages/{message_id}` | Remove one's own message. There is no admin removal. |
| `PUT /v1/dms/{id}/read-state` | Move the caller's mark. |
| `PUT /v1/dms/{id}/hidden` | Hide or unhide in the caller's inbox only. A new message unhides. |
| `GET /v1/dms/{id}/search` | Search this conversation only. |
| `POST /v1/dms/{id}/calls` | Invite. Answers with the attempt (state `ringing`, or `unavailable`). |
| `GET /v1/calls/current` | The caller's non-terminal attempt, if any, for reconnect. |
| `POST /v1/calls/{call}/accept` · `/decline` · `/cancel` · `/hangup` | Transitions, each with `revision`. Idempotent on an attempt already in the target state. |
| `POST /v1/calls/{call}/session` | A join token for the caller's selected endpoint. |
| `PUT /v1/me/dm-preference` | `everyone` · `shared_channel` · `nobody`. |
| `PUT /v1/principals/{id}/dm-permission` | Operator's per-person switch, `manage_members`, re-auth as for `voice-permission` (`internal/server/routes.go:361,465`). |
| Server-wide switch | A field on the server settings route of the class that sets `hide_members`; default on. |
| Per-person events socket | `/v1/events/ws` without `?channel=` (today it is required, `internal/server/events_ws.go:646-650`), or a new route; #2016 chooses. |

DM files: #2017 and #2023 choose between one more branch in `FileVisibleTo` (`internal/server/store/audience.go:695`), so that one function decides for one id space, or a separate route and id space. **Not** two independent checks on one id space. DM files are never readable by agents (`humansOnlyFiles`, `internal/server/authz.go:820`).

**Decided in #2023:** a separate route and id space. `POST /v1/dms/{conversation}/files`, `GET .../files/{file}` and `.../content` live in `internal/server/dm_files.go`; the rows are `dm_files`, and the public file id is a number within its conversation (`dm_files.sequence`, migration 59), so ids sample nothing server-wide. Upload is a write: the switches and the contact rules apply as to a send (`AddDMFile`); reads stay open as the matrix says. A pending upload is its uploader's alone until sent and has no age limit; a removed message's files stop being readable by either side, their bytes stay in the blob store, and backups carry rows and bytes. A refused or failed upload places no bytes (the store places them last, inside its transaction).

### 2.3 Frames on the per-person socket (sketch)

`dm.message`, `dm.message_edited`, `dm.message_removed`, `dm.read` (the caller's own marks, for other devices), `call.state` (attempt id, state, reason, revision), and a `snapshot` frame on open carrying unread counts and the current call attempt. Recipients are computed at fan-out time against current state (§3), as `dropPrincipal` does for channels. A frame never names a principal the receiver may not see.

Live DM updates require current socket access, a visible conversation, and both the server-wide and the recipient's DM switches on. The recipient gets private signals for their own view of the conversation, including read marks, and echoes of their own message changes.

Deliver a removal frame to the other participant across a block when they can read the tombstone in `GET /v1/dms/{id}/changes`. The same rule covers message and edit frames if a block lands after the write commits and the recipient can still read that revision through `/changes`. Contact eligibility governs new sends and edits at write time (§3.2).

For these signals and frames, the recipient's delivery checks are the same when the peer blocks them, they block the peer, the peer sets their contact preference to `nobody`, or the peer has DMs switched off.

**A changed name (#3816).** A rename sends `conch.dm_changed.v1` with kind `participant`, and no name, to the other person of each of the renamed person's conversations whose own list would show the new name when the signal is sent: the store runs that person's read of the conversation and looks. So nobody is told who only had an empty conversation opened with them, who opened one and may no longer know the person, who hid it, or who has DMs off. A block, in either direction, a contact preference or no shared channel any more changes nothing where messages exist, as the name stays readable there. Only people with an open person stream are looked up. That happens a tenth of a second after the rename was answered, so the time of the answer doesn't show who is connected or what they have read. Renames of one person that pile up meanwhile are looked up once, and a stream with the same signal still waiting gets no second. The client reads the snapshot again. The renamed person's own pages use the directory signal (`conch.directory_changed.v1`) and read `GET /v1/whoami`.

**Block list changes (#3710).** A block or unblock that took effect sends `conch.blocks_changed.v1` (no content) to the blocker's own person streams and to nobody else's. Changes that pile up before a socket writes send one frame. One made while a stream is opening is sent after its snapshots; one made while no stream was open is not replayed, so a client reads `GET /v1/blocks` each time the stream opens ([blocks.md](blocks.md)).

**Direct messages turned on or off (#3782).** A change of the operator's switches sends `conch.dm_settings_changed.v1` (no content) after it is committed: to one person's own streams when their switch was turned, to every open person stream when the server-wide one was. A write that changed nothing sends nothing, and changes that pile up are coalesced as for blocks. It is sent while DMs are off. It names neither the switch nor its value: the client reads `GET /v1/dms/snapshot` and takes `dms_enabled`, which is both switches together. Nobody else is told that one person's DMs changed; to somebody who writes to them it stays the generic `contact_unavailable` (§3.2).

The reconnect snapshot includes visible conversations across a block. An eligible socket that saw a call or uses its selected credential receives the terminal call update across a block under [the call transition rules](#41-transition-table).

### 2.4 Refusal codes

| Status, code | When | Says about others |
|---|---|---|
| 404 `principal_not_found` | Open: the target does not exist, is hidden or unknown to the caller, or is an ended guest. For a pair the caller cannot yet see, this also covers disabled targets and unlisted active guests. | The same body for every case |
| 404 `dm_not_found` | Any `{id}` route: no such conversation, or the caller is not one of its pair (whatever the caller's role) | Nothing |
| 404 `call_not_found` | Any `{call}` route: no such attempt, or the caller is neither side | Nothing |
| 403 `contact_unavailable` | Open, send, edit: the target is visible but cannot be contacted (§3.2) | "Can't contact", never why |
| 403 `dms_off` | The caller's own DMs are switched off, or the server's are | About the caller or the server only |
| 403 `own_sign_in_required` | The caller's credential is an act-as credential (§7) | About the caller only |
| 403 `forbidden` | The caller is an agent (the existing people-only refusal, `internal/server/authz.go:859-860`) | Nothing |
| 409 `call_state_changed` | A transition whose `revision` is stale; carries the current state | About this attempt only |
| 409 `call_in_progress` | The caller already has a non-terminal attempt (other than the glare case, §4.2) | About the caller only |
| 429 `rate_limited` | §5, with `Retry-After` | Nothing |

A call invite to an ineligible or busy callee is **not** an error: it answers 200 with an attempt in state `unavailable` (§4).

## 3. Contact and refusal matrix

### 3.1 Order of checks

Each DM and call route checks in this order and stops at the first refusal, so that no later check leaks through an earlier one:

1. authenticated; 2. a person, not an agent; 3. the credential is the caller's own (§7); 4. for writes, the server's and the caller's own switch; 5. the rate limit (§5); 6. pair membership (`dm_not_found`) or target visibility (`principal_not_found`); 7. target eligibility (`contact_unavailable`, or `unavailable` for a call).

The open and invite buckets are spent on refused attempts too, so probing costs tokens.

### 3.2 The matrix

Rows are the state of the target or the pair; columns are the caller's act. "Read" covers history, files, search and read marks. "Live" is what the per-person socket delivers.

| State | Open (new pair) | Open (existing pair) | Send / edit | Remove own | Read | Call invite | Live frames |
|---|---|---|---|---|---|---|---|
| Target does not exist, is an ended guest, or is hidden or unknown to the caller (`hide_members`) | 404 `principal_not_found` | 404 `principal_not_found` | n/a | n/a | n/a | n/a | n/a |
| Caller not one of the pair (any role, operator included) | n/a | n/a | 404 `dm_not_found` | 404 | 404 | 404 | none |
| Target is the caller | 400 `invalid_request` | n/a | n/a | n/a | n/a | n/a | n/a |
| Target is an agent | 400 `invalid_request` (agents are listed as agents, so this says nothing new) | n/a | n/a | n/a | n/a | n/a | n/a |
| Target disabled (a person, or an agent) | 404 `principal_not_found`, as `PUT /v1/blocks/{id}` answers (one shared fragment, `listedPrincipalSQL`; a disabled agent is not found either, not "agent") | resumes (read only) | 403 `contact_unavailable` | allowed | allowed; former-member label if identity is no longer visible | `unavailable` | none to the disabled side |
| Target is an active guest | 403 `contact_unavailable` if the caller shares a channel with the guest or invited them. Otherwise 404 `principal_not_found`. | n/a | n/a | n/a | n/a | `unavailable` | n/a |
| Block in either direction (#1832) | 403 `contact_unavailable` | resumes (read only) | 403 `contact_unavailable` | allowed | allowed | `unavailable`; a ringing or active call ends (§4) | Private signals and author echoes arrive live. Peer tombstones, messages, and edits arrive live when readable through `/changes`. See [the frame rule](#23-frames-on-the-per-person-socket-sketch) for access checks. |
| Target's preference `nobody` | 403 `contact_unavailable` | resumes (read only) | 403 `contact_unavailable` | allowed | allowed | `unavailable` | normal |
| Target's preference `shared_channel` and no channel in common | 403 `contact_unavailable` | resumes (read only) | 403 `contact_unavailable` | allowed | allowed | `unavailable` | normal |
| Target's DMs switched off by an operator | 403 `contact_unavailable` | resumes (read only) | 403 `contact_unavailable` | allowed | allowed | `unavailable` | normal |
| Caller's DMs switched off by an operator | 403 `dms_off` | allowed (read only) | 403 `dms_off` | allowed | allowed | 403 `dms_off` | History reads stay available. Live DM updates are suppressed. |
| Server-wide switch off | 403 `dms_off` | allowed (read only) | 403 `dms_off` | allowed | allowed | 403 `dms_off` | History reads stay available. Live DM updates are suppressed. |
| `hide_members` on; the target is visible to the caller but the caller is not visible to the target | 403 `contact_unavailable` | resumes (read only) | 403 `contact_unavailable` | allowed | allowed; authors keep their names (ADR-017 Decision 11) | `unavailable` | normal |
| Target busy in another private call, or with no signed-in device | allowed | allowed | allowed | allowed | allowed | `unavailable` | normal |
| Caller's credential is act-as (§7) | 403 `own_sign_in_required` on every column, reads included | | | | | | none |
| Caller is an agent | 403 `forbidden`, with the existing agent-denial audit row (route only, no target) | | | | | | none |
| Caller disabled or credential revoked | 401, as everywhere | | | | | | socket closed |

**The same-404 rule.** For a pair the caller cannot yet see, `POST /v1/dms` and `PUT /v1/blocks/{id}` refuse the same targets. These are never-issued ids, hidden or unknown principals, ended guests, disabled people or agents, and active guests the caller neither shares a channel with nor invited. Every class gets a byte-identical `principal_not_found` response and falls in the same timing class within each route, with the same SQL statements and one indexed target lookup. A conversation or call id the caller is not part of answers like one that does not exist. No DM or call route is previewable; a structural test beside `TestPreviewableRoutesAreReads` (`internal/server/preview_guard_test.go:15`) pins it.

**The generic `contact_unavailable` rule.** One code and one message for every eligibility reason. It tells a caller that this person cannot be reached now and never discloses a block, a preference, a switch, a standing or visibility check, or who blocked whom.

**"Resumes (read only)"** means `POST /v1/dms` returns the existing conversation so the caller can read it; a new pair in the same state gets nothing created.

### 3.3 Contact preference

`everyone` (default), `shared_channel` (both are members of at least one channel, public or private, at the moment of contact), `nobody`. The server checks the recipient's preference on every contact write (opening a new conversation, sending, editing, or inviting to a call). It is the person's own setting and is private from operators.

## 4. Calls

### 4.1 Transition table

Every change is a compare-and-swap on `revision`. Terminal states (`unavailable`, `declined`, `cancelled`, `missed`, `failed`, `ended`) are final: no transition leaves them and no attempt reopens. A repeated request for the transition that already happened answers 200 with the attempt (idempotent).

| From | Event | To | Side effects |
|---|---|---|---|
| none | invite; callee eligible (§3) and has no non-terminal attempt | `ringing` | `ring_deadline` = now + 40 s; caller's credential recorded as its endpoint; `call.state` to every callee socket |
| none | invite; callee ineligible, busy or with no signed-in device | `unavailable` | Visible to the caller only. The callee is told nothing and gets no missed-call record. |
| none | invite while the callee is ringing the caller (glare) | (no new attempt) | Returns the existing callee→caller attempt as the caller's incoming call (§4.2) |
| `ringing` | callee's first valid accept (CAS) | `accepted` | Accepting credential recorded as the callee's endpoint; `join_deadline` = now + 30 s; every other callee socket told to stop ringing |
| `ringing` | callee declines | `declined` | |
| `ringing` | caller cancels | `cancelled` | |
| `ringing` | `ring_deadline` passes | `missed` | A missed-call record for the callee alone |
| `accepted` | both selected endpoints seen in the room by the poller | `active` | |
| `accepted` | `join_deadline` passes without both | `failed` (`join_timeout`) | Room deleted |
| `accepted`, `active` | either side hangs up | `ended` (`hangup`) | Room deleted |
| `active` | either side absent from the room longer than the 20 s reconnect grace | `ended` (`gone`) | Room deleted |
| any non-terminal | block either way; either side disabled; a selected credential revoked; DMs or voice switched off for either side or the server | `ended` (`revoked`), or `cancelled` (`revoked`) from `ringing` | Room deleted; no missed-call record; the reason is shown to neither side beyond "call ended" |
| any non-terminal | conchd starts, or a restore is applied | `failed` (`server_restart`) | Every call room swept |

The 40 s, 30 s and 20 s figures are v1 values. #2030 may change them with a recorded reason in this note.

### 4.2 Races

- **One attempt per person.** A principal has at most one non-terminal attempt as caller or callee. A second invite from a person who has one answers 409 `call_in_progress`; an invite to a person who has one answers `unavailable`.
- **Glare** (A invites B while B's invite to A is ringing): A's request returns B's attempt, which A can accept. Neither side sees "busy".
- **Accept on two devices:** the first CAS wins; the second gets 409 `call_state_changed` with state `accepted` and stops ringing.
- **Endpoint identity is per credential.** LiveKit identity is `p<id>` per principal (`internal/server/voice.go:31-33`), and browser tabs share one credential, so conchd can bind the call only to a credential. The join token is issued only to the selected credentials. A second tab on the same credential that joins displaces the first, as in channels. Ringing dismissal needs no per-socket id: the device that sent the accept knows from its own 200, and every other socket sees `accepted` and stops; a socket that did not send the accept never joins by itself.
- **Reconnect:** a client that loses its socket reads `GET /v1/calls/current` and the `snapshot` frame, and follows the server; it never infers state locally.
- **Channel voice:** Answer, when the person is in channel voice, first asks and then leaves channel voice (ADR-017 Decision 6). Browsing never moves voice (`web/src/voice/useVoice.ts:292`, the joined channel versus the one shown). The server does not enforce one room per person; that stays ADR-016 M1-4's future issue.
- **After a terminal state**, no client rejoins the call room, whatever token it still holds (§6).

### 4.3 Rooms

Call rooms get their own tables (`call_rooms`, holders), never `voice_rooms`, whose `channel_id` is `NOT NULL` (`internal/server/store/store.go:275`). Names use the same 128-bit random shape (`internal/server/store/voice.go:224-233`). The poller tracks call rooms without feeding occupancy, which counts only channel-wide rooms (`internal/server/voice_occupancy.go:29-30`). Call rooms join the orphan sweep's known set: `orphanRooms` deletes any room of this instance's name shape that the store does not hold (`internal/server/voice_presence.go:2590-2613`), so a call room outside the store would be deleted within one 30 s sweep. A structural test keeps occupancy and presence from reading call rooms. The code does not go in `internal/server/calls.go`, which is agent session calls (#267).

## 5. Limits

In-memory token buckets per principal, as every limit in conchd is (`internal/server/channel_write_limit.go:10-31`): a refusal is 429 `rate_limited` with `Retry-After`, answered before the store is touched; a restart refills them.

| Bucket | v1 value | Spent on |
|---|---|---|
| New conversations | 20 per day | the first message or invite in a pair that had none, and refused opens of a new pair |
| DM messages | burst 20, then 1 per 2 s | every send, across conversations |
| DM edits | burst 10, then 1 per 6 s; plus the channel cap on revisions per message (409 `message_edit_limit_reached`, `internal/server/message_edit.go:38`) | every edit |
| Call invites | burst 3, then 1 per 20 s | every invite, refused or `unavailable` included |
| Repeat invites to one callee | 3 per 10 minutes per pair | invites that ended `unavailable`, `declined`, `missed` or `cancelled`, whether the caller cancelled or a revocation did |
| Uploads | the existing upload limits | as for channels |
| Pending uploads | 50 files and 100 MiB per principal, DM and channel files together (`--max-pending-uploads`, `--max-pending-upload-bytes`); 429 `upload_quota_exceeded` past either | an upload not yet sent in a message; sending it, or its expiry after `--pending-upload-ttl` (24 h), gives the allowance back (#2292) |

Message body, file size and file count are the channel limits. #2018 may tune the values with a recorded reason here.

Cancelled rings count toward the repeat limit (#2112): the security review of #2058 probed 12 ring-then-cancel cycles 20 s apart and all answered 201, each holding the callee's one call slot and reopening a conversation they had hidden. Rings cancelled by a revocation count too: the caller can revoke a ring at will (block and unblock the callee, or sign out the ringing credential), and the review of #2156 measured 90 of 90 such rings answered 201 in an hour when they were exempt. The stored attempt does not record who caused a revocation.

## 6. Revocation bounds

When a block, a disable, a revoked credential or a switch ends a call, the media ends within:

| Condition | Bound | From |
|---|---|---|
| LiveKit reachable | about 4 s for the evict request, plus one poller pass (at most 1.5 s), then the room is deleted | `voiceEvictTimeout` (`internal/server/voice_presence.go:98`), `voicePassGapMax` (`:62`) |
| LiveKit unreachable | the first successful sweep after it returns; retries back off to at most 30 s | `voiceBackoffMax` (`:80`), `voiceSweepInterval` (`:65`) |
| A token already issued | a join token can start a connection for about 75 s (15 s lifetime plus LiveKit's 60 s leeway). With LiveKit's auto-create on, a stale token can recreate a deleted room. With it off, only a join at the very moment of the deletion can ([voice-late-join.md](voice-late-join.md)). That room is retired in the store and deleted by the next sweep (≤30 s), and nobody else is in it | `internal/server/voice.go:25-29`, `:411-422` |

Sockets close and ringing stops at once on disable, through `principalDisabled` (`internal/server/disable.go:133-139`), which the per-person socket must join.

## 7. The act-as rule

`act_as_members` (`pkg/schema/permission.go:60-64`) lets an operator mint a credential for a non-owner (`POST /v1/principals/{id}/credentials`, `internal/server/routes.go:220`) or make a sign-in link for them. Either would read the person's DMs through the ordinary API. DM and call routes refuse, with 403 `own_sign_in_required`, a credential when:

1. `credentials.issued_by` is set and names a principal other than the credential's holder; or
2. it was made by redeeming a sign-in link whose `created_by` is not its holder.

Both facts are already stored: `credentials.issued_by` (migration 42, `internal/server/store/store.go:996`) names the issuing operator or the person themself, and `sign_in_links` records `created_by` and the `credential_id` it made (`internal/server/store/store.go:646-657`). A link a person makes for their own second device (ADR-016 Decision 4) is their own. No new column is needed.

**Residual case.** `issued_by` is NULL for a bootstrap, an invite redemption, a link redemption, and rows from before 2026-10-08 that the backfill found no audit row for (`internal/server/store/issued.go:15-26`). Links are caught by rule 2. Refusing every other NULL would refuse every member still on the credential their invite made, so NULL counts as the person's own; an operator-issued credential older than 2026-10-08 with no audit trail cannot be told apart. The docs say so, and an owner who cares revokes old credentials. (Open point O1 for Nick.)

Hooks never authenticate on DM or call routes. A person refused by this rule signs in themself once (password, or a link they make on another device).

## 8. Audit policy

- **No audit row names the counterparty.** Opening, sending, editing, removing, reading, searching, calling and blocking write no row whose subject or detail names the other person or the conversation. This is the opposite of whispers, whose rows name the recipients (`internal/server/store/audience.go:33-37`), because `GET /v1/audit` is readable by `read_audit_log` holders (`internal/server/routes.go:267`).
- **Audited as settings:** the operator's per-person switch (subject: the person switched; no counterparty) and the server-wide switch. A person's own contact preference is not audited.
- **Agent refusals** write the existing agent-denial row, naming the route, never a target.
- **Aggregate counts only** for operators: conversations, messages, call attempts by terminal state, refusals by code. No principal ids, no pairs. conchd has no metrics surface on main; the first one is its own issue (open point O2).
- **Restore:** a restore rolls a block made after the backup back, as it rolls back memberships and messages (`internal/server/store/restore.go:27-30`). Every credential is ended by the restore anyway, and every non-terminal call ends `failed` (§4.1). The docs say so.

## 9. Retention, backup and restore

**conchd has no retention job for messages**, and none for a file a message carries. A file that is *not* attached expires (#2292): the sweep (`internal/server/upload_quota.go`) deletes a pending upload, DM or channel, once it is older than `--pending-upload-ttl` (default 24 h; `0` keeps them), together with its bytes when no other row names them. Migration 60 lets the database delete a `dm_files` row only while no message carries it. A DM lasts until its author removes it; removal follows the channel author-removal rules (#1828) for both sides. Hiding a conversation is per viewer and deletes nothing. Backups include DM rows and their blobs. A restore never reactivates a call. It skips 1,000,000 file ids in every conversation, since the backup does not know those given after it was taken (#3951).

## 10. Children of #2013 this note feeds

| Child | Uses |
|---|---|
| #2016 DM fixtures, #2029 call fixtures | §2 |
| #2017 store | §2.1, §4.3; a single visibility function for DM rows with a structural guard beside `TestOnlyAudienceGoReadsMessageRows` (`internal/server/store/audience_test.go:493`) and `TestMessageReadsStayInTheVisibilityFunction` (`internal/server/visibility_guard_test.go:31`) |
| #2018 eligibility | §3, §5, §7; blocked by #1832 (the block relation, not on main) |
| #2025 push and pending | content-free wake (`internal/server/push/doc.go:16`), one helper as `TestNewMessagesReachPushThroughOneHelper` (`internal/server/push_send_test.go:41`) pins; a DM preview obeys the existing per-credential preview switch |
| #2030–#2032 calls | §4, §6 |
| the desktop call path (not yet filed) | `voice_control` v4: v3 addresses a session by `channel` only (`pkg/schema/voice_control_v3.go:198-201`), and the helper joins only through the channel session route (`voice/crates/conch-voice-api/src/client.rs:145`); the desktop renderer never holds the voice grant (`web/src/platform/types.ts:171-173`) |
| the isolation matrix (not yet filed) | §3.2 as its table: actor (pair member, other member, operator, act-as, agent, disabled, stale credential) by path (every route, socket, file, search, pending, push, preview, admin, MCP) |

## 11. Open points for Nick

| # | Point | Recommendation |
|---|---|---|
| O1 | Credentials with a NULL `issued_by` and no sign-in link (§7): count as the person's own | Yes. Refusing them would lock out every member still on their invite credential. |
| O2 | Where the aggregate counts live (§8): no metrics surface exists | A later issue; v1 ships without counts rather than with per-pair rows. |
| O3 | The v1 timings (§4.1) and limits (§5) | As written; the children may tune them with a recorded reason. |
| O4 | ADR-000's D12 row carries its earlier amendments inline (ADR-005, ADR-003). This PR adds only a header note there, as for the other ADRs | Add the inline "*Amended by ADR-017*" to the row on acceptance if Nick prefers the existing convention. |

## 12. Pending uploads (#2292)

**The sequence gap is accepted.** A DM file's id is its number in the conversation's own sequence, shared by both participants, so a gap between the ids the peer sees tells it that this side staged an upload it has not sent (or that one expired). It says only that an upload exists, never what it is; the alternative, a second numbering for pending uploads that joins the shared one on attach, would give a file two ids and make every attach a renumbering across the wire and the client. An id is never issued twice: the conversation keeps the largest it gave (`dm_conversations.newest_file`, #3951), because a message that still waits to be sent may name an upload that has expired.

**A blob can outlive a failed commit.** The bytes are placed inside the store's transaction as its last step, so a refused upload places none; but a commit that fails after the bytes were placed leaves them under their hash with no row. The expiry sweep removes bytes only when it expires a row that named them (it notes the hash in the same transaction, so a stop before the bytes are gone loses nothing, #3709), so such an orphan stays until the same bytes are uploaded and expire again. It is bounded by the number of failed commits, not by anything a person can drive.

**The caps and their refusal.** Each principal may hold `--max-pending-uploads` (default 50) pending uploads totalling `--max-pending-upload-bytes` (default 100 MiB) across DM and channel files together, `0` meaning no cap. A separate `--max-total-upload-bytes` (default 1 GiB) caps attached and pending bytes together (#2323), so attaching every upload does not bypass the storage bound. Past any cap the upload is `429 upload_quota_exceeded` (a code of the server, like `file_too_large`; it has no `Retry-After`, since waiting does not help unless an upload expires). They are checked before the body is read when a cap is already reached, and again under the store's write lock, so concurrent uploads cannot pass one together. An agent's attached images are never pending, but do count against the total cap.

**The file name** is sent in the `X-Conch-Filename` header, as a URI component, so a reverse proxy's access log does not record it; the `filename` query parameter still works for older clients, and the header wins when both are present.
