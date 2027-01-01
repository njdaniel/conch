# Personal blocks

Issue #1832 (from the #1821 audit, gap 10, draft D8; epic #1491). Status:
**proposed, awaiting Nick's sign-off** with the additive `pkg/schema` change
(`pkg/schema/block.go`). Direct conversations (epic #2013, #2018) will consult
the same relation.

## 1. What a block is

A block is one person's preference about another principal: "I would rather
not see this person's messages or be alerted about them." It is **not a
security boundary** and not moderation.

- It removes nobody from anything, stops nobody reading anything, and exempts
  nobody from moderation. The blocked person keeps reading what the blocker
  writes in every channel they share.
- It changes only what the blocker's own clients show and what the server
  alerts the blocker about.
- The blocked person is never told, and nothing they can read (a route, a
  frame, a roster, a count or an error) differs because of it.

The confirmation says so in plain words before a block is made
(`blockExplanation` in `web/src/blocks.tsx`).

## 2. The list (D1–D3)

- **Per principal, on the server.** One row per (owner, blocked) pair
  (migration 51, table `blocks`). Stored on the server so it reaches every
  device and so push, which the server sends, can honour it.
- **Visible only to its owner.** No route names an owner: `GET /v1/blocks`
  is always the caller's own list. Another member, an operator, the owner of
  the server and the blocked person each read only their own list; an
  operator has no route to anyone else's. No audit row is written, because
  operators read the audit log and a block is not theirs to see.
- **Act-as credentials.** Until the provenance guard of #2047
  (`selfMadeCredentialRoutes`) lands, a credential made on someone's behalf
  (act-as) can read and change that person's list. When it does, the three
  block routes join `selfMadeCredentialRoutes`, so only a credential the
  person made themself reaches them.
- **Who can be named.** `PUT` admits the principals the member directory
  lists for the caller (same rule as `ListDirectory`) and, for a guest or
  agent, anyone the caller shares a channel with. A disabled person or
  agent, a hidden one, and a guest the caller shares no channel with are the
  same `404 principal_not_found` as an id never issued.
- **Write limit.** The block routes' writes (PUT and DELETE) have their own
  bucket per principal, 30 per 10 minutes, apart from notification
  preferences and push registration. A 404 or a repeat counts.
- **Reaches all devices.** A change that took effect sends
  `conch.blocks_changed.v1` (no content) to the owner's own human events
  sockets and person streams (#3710). The web client reads the list at
  sign-in, sharing that read with a person stream that opens promptly. It
  reads again on change signals and reconnects. A temporary refusal or no
  answer is retried, and the last list stays in use until a fresh one arrives.
- **Size limit.** `schema.MaxBlocks` = 1000 per owner. One more is
  `409 block_limit_reached`; a repeat of an existing block always succeeds.
  The count and insert are one immediate transaction.

## 3. Wire shapes and routes (additive, no version bump)

| Route | Answer |
|---|---|
| `GET /v1/blocks` | `ListBlocksResponseV1 {blocks: [BlockV1], limit}`, oldest first |
| `PUT /v1/blocks/{principal_id}` | `200 BlockV1 {principal_id, name, kind, created_at}`; idempotent, the original `created_at` on a repeat |
| `DELETE /v1/blocks/{principal_id}` | `204`, whether or not there was a block, or anyone |
| events socket, person stream | `BlocksChangedV1 {schema: "conch.blocks_changed.v1"}`, owner only |

Refusals: yourself `400 invalid_request`; an id that is nobody, a hidden
principal, or one the caller may not know `404 principal_not_found`, all
alike. "May know" is the directory's rule (`knownPrincipalsSQL`): everyone
with `see_member_directory`, otherwise channel-mates and one's own joiners. So
a PUT is no probe for principals or their names. The list shows each blocked
principal's present name and kind.

Access: people with a full credential. An agent `403 human_required`, a guest
`403 guest_not_allowed`, auth off `400 read_state_require_auth`; not
previewable, not in the admin catalog, no re-authentication. Reads and writes
share the notification limiter (reads per sign-in, writes per person).

## 4. What a block does, for the blocker only

- **Log, search, threads:** a blocked person's message collapses to one row,
  "Blocked message", with Show. Show reveals it in that view only; nothing is
  stored.
- **Alerts:** no browser alert (`useNotifications`), no pending-feed entry
  (`ListPendingNotifications`) and no push wake (`PushTargets`) for their
  messages or their mentions of the blocker.
- **Voice:** muted locally by default, whatever volume is saved for them
  (voice-control-plane.md §14); the slider and Unmute undo it on that page
  until it is reloaded. The block is never written into the saved volumes, so
  unblocking brings back what was saved, a mute included.
  Nothing is sent; nobody else hears any difference.

While waiting for its first list, the web client leaves the log readable and
holds up to 100 ordinary alerts, keeping the newest if the queue fills. When
the list arrives or two seconds pass, it checks the held alerts in arrival
order using the current blocks, notification settings, open conversation,
and read and removal marks. If any of them is a live message, one sound plays
for all of them. Alerts from history stay silent, and leaving the sign-in
discards the queue. Decision alerts still go through. Voice gives the list up
to two seconds to arrive. If the list comes later, it applies as soon as it is
read.

## 5. Never hidden (D4)

- **Decisions:** a message carrying `conch.approval.v1` or
  `conch.admin_action.v1` is never collapsed and still alerts
  (`schema.BlockExemptPayload`, `isBlockExempt`). A decision must not be
  hidden.
- **Moderation:** tombstones and moderation notices are never collapsed.
  Moderators' tools and views are unchanged: a block is not read by any
  membership, visibility or permission predicate.

## 6. Who can be blocked, and by whom (D5–D7)

- **Agents:** may be blocked. Their chat collapses; their approval and
  admin-action cards do not.
- **Operators and the owner:** may be blocked, with the same exceptions. A
  block exempts nobody from moderation in either direction.
- **Guests:** a guest keeps no list (short-lived; refused). A member may block
  a guest principal; the row outlives the visit harmlessly, since a new visit
  is a new principal.
- **Direct conversations** (#2013, #2018, not built here): blocking will
  refuse a new conversation from the blocked person, who is told only
  "unavailable". `store.IsBlocked(owner, other)` is the question to ask.

## 7. Out of scope

Blocking by name pattern, reporting (#1841), and hiding presence.

Typing indicators (#1829) follow messages: the server sends them whatever the
blocks, and the blocker's browser leaves a blocked person's line out. The
blocked person still sees the blocker's, as they still read their messages.
