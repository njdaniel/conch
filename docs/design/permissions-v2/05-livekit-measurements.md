# Permissions v2, part 5: LiveKit measurements for agent voice (B4a)

Status: **Measured, 2026-12-24.** Issue #3239; parent #3227; epic #2265.
What it answers: the four checks [03-design.md](03-design.md) §5.2 lists under "To measure on 1.13.7 before B4 is built". If any had failed, B4 would stop and go back to Nick. **All four pass.**

LiveKit: the image `e2e/voice` pins, `livekit/livekit-server` 1.13.7 by digest (`e2e/internal/lkit/kit.go`), which is the version `ops/deploy/livekit.service` runs.
Environment: one Linux machine, LiveKit in Docker on loopback. The whole `go run ./e2e/voice` ran once and passed, every existing scenario included (7 min 44 s), and the KA step ran four more times by itself, all passing. Nothing here was run across a VM or a LAN, and no claim is made about either.

## How it is measured

The rows are the "agent marks (KA1–KA4)" step of `go run ./e2e/voice` (`e2e/voice/agentmarks.go`), the program CI's `voice-check` job runs on every pull request. Each row passes or fails by itself and prints one `finding KAn: PASS|FAIL: …` line with what it measured. The step fails if any row fails.

- **Tokens.** Join tokens are signed by conchd's own `livekit.JoinToken`, with the optional `Name` and `Attributes` this issue adds. No route sets them yet, so no token conchd issues changes (`TestJoinTokenUnchangedWithoutMarks` pins every route's token byte for byte, apart from the random `jti`). Setting either one also writes `canUpdateOwnMetadata: false`, as §5.2's marking requires.
- **The marks used:** name `[agent] ka-bot`, attributes `conch.kind = agent` and `conch.principal = <id>`, and for some rows the presence-owner metadata that channel voice sets.
- **Participants** are signalling-only WebSocket connections that read and write LiveKit's protobuf signalling by hand: no media, no microphone, no LiveKit SDK, and no new dependency.
- **Rooms.** KA1 to KA3 use rooms of their own, named `ka-…`, which no conchd sweeps. KA4's rotation is conchd's own, on the run's live conchd.

## Results

| | What is checked | Result on 1.13.7 |
| --- | --- | --- |
| **KA1** | A token's `name` and `attributes` appear in what the room API and other participants see. | **Pass.** They appear in the participant's own join response, in `ListParticipants`, and in what a second participant is told. Two of conchd's `UpdateParticipant` calls (the permission only) moved the participant version from 1 to 3 and left the name and attributes unchanged everywhere. |
| **KA2** | With `canUpdateOwnMetadata` false, a participant's own change of its name, metadata or attributes is refused. | **Pass.** Two token forms were tried: metadata plus marks, and marks alone. On each, five changes were sent: the name, the metadata, an attribute's value, a new attribute, and an attribute removed. All 10 were answered `RequestResponse` `NOT_ALLOWED`. None changed `ListParticipants`, the connection's own view, or anything another participant was told before a later `UpdateParticipant`, which serves as the barrier. **Control:** the same request on a token that grants `canUpdateOwnMetadata` true was applied. |
| **KA3** | A second connection with the same identity replaces the first. | **Pass.** The second connection is admitted with a new participant SID. The first is sent `LeaveRequest` reason `DUPLICATE_IDENTITY` (action `DISCONNECT`) and closed 102–103 ms later (five runs). `ListParticipants` then lists one participant for the identity: the second. |
| **KA4** | How long LiveKit's own refreshed participant tokens live, and that after rotation none of them admits to the new room. | **Pass.** LiveKit sends a token of its own on connect and another with each `UpdateParticipant`. Each one's `exp − nbf` is **600 s (10 min)**: its `exp` was 9 min 59 s to 10 min after it arrived, on every token in five runs. They are HS256 under the API secret. They carry the join token's name, attributes and metadata, so a rejoin on one keeps the marks. **Rotation:** two members of a conchd channel each collected 3 such tokens, 6 in all. Before the rotation, every one was admitted. One member was then removed, so conchd rotated the room. With the new room live, every one of the 6 was refused with `HTTP 404 "requested room does not exist"`. No token named the new room, and the new room listed only the remaining member's new connection. |

### What this means for B4

- §5.2's marking works as designed. conchd writes the name and attributes, and the participant can't change them. conchd's permission-only `UpdateParticipant` leaves them alone, and LiveKit's refreshed tokens carry them, so a reconnect keeps them.
- One connection per identity holds (KA3). LiveKit closes the replaced connection itself, with `DUPLICATE_IDENTITY`.
- The revocation window §5.2 assumed, "about ten minutes", is exactly 600 s from each refreshed token's issue. Every `UpdateParticipant` restarts that window by sending a new token. Rotation ends it: an old token names a room that no longer exists. Measured later: a join at the very moment of the deletion can bring that room back ([voice-late-join.md](../voice-late-join.md)).

### Not measured here

- Whether LiveKit also sends refreshed tokens on a timer, with no `UpdateParticipant`. That would need a connection held for longer than the run allows. It doesn't change the result: whatever the schedule, each token is for the old room.
- What LiveKit does with `canUpdateOwnMetadata` left out of the grant. conchd always writes it as `false` when it sets marks or metadata, so B4 doesn't depend on that default.
- Behaviour across machines, through NAT, or with media flowing. These rows use signalling only, on loopback.

## On 1.14.1 (2026-12-26, issue #3412)

The results above are the ones for 1.13.7. This note is what the same checks gave when the pinned image moved to `livekit/livekit-server` 1.14.1, on the same kind of setup (one Linux machine, loopback).

**What changed in LiveKit.** Since 1.14.0 LiveKit adds an attribute of its own, `lk.rtc.joinRequestTime`, to every participant: the time it received the join request, in milliseconds. It is in `ListParticipants` and in the tokens LiveKit sends a connection. It is not in what clients are told, about themselves or about others.

| | Comparing the attributes exactly | Ignoring the one key `lk.rtc.joinRequestTime` |
| --- | --- | --- |
| **KA1** | **Fail**: `ListParticipants` has the extra attribute | **Pass** |
| **KA2** | **Fail**: `ListParticipants` has the extra attribute after the refused changes | **Pass**: all 10 own changes refused with `NOT_ALLOWED`; the control's change was applied |
| **KA3** | **Pass** | **Pass**: the first connection closed after 102 to 103 ms |
| **KA4** | **Fail**: LiveKit's own token has the extra attribute | **Pass**: tokens live 10 minutes; all 6 were admitted before the rotation and refused after it with 404 |

Runs, all on 2026-12-26:

- on 1.14.1 with the exact comparison: once inside the whole program and once these rows alone;
- on 1.13.7 with the same exact comparison, as a control: once these rows alone, all four passing;
- on 1.14.1 ignoring the key: once inside the whole program, which passed (5 min 42 s), and once these rows alone.

"These rows alone" is a throwaway copy of the program with the other scenarios taken out and these four rows untouched.

In every run the name and both `conch.*` attributes were as conchd had set them. `e2e/voice` now ignores exactly that key. Any other attribute that isn't ours, another `lk.rtc.` one included, still fails the checks (`TestSameAttrs`).

**Decision (Nick, 2026-12-26).** §5.2 of [03-design.md](03-design.md) sends a failed check back to Nick. He decided that KA1, KA2 and KA4 may ignore LiveKit's own attribute `lk.rtc.joinRequestTime`, and only that one.

## Name length (2026-12-29, issue #3244)

LiveKit 1.14.1 has a limit on a participant's name: `limit.max_participant_name_length`, 256 bytes unless its configuration says otherwise. It is checked when the holder of a token connects. Measured on the pinned image with its default configuration, by asking `/rtc/validate`: names of 14 and 256 bytes were admitted; 257 and 408 bytes were refused with HTTP 400, "name length exceeds limits: max length 256". A name in Conch may be 100 characters, up to 400 bytes, so conchd cuts an agent's to fit (`agentLiveKitName`). KA1 now also joins with a name of exactly 256 bytes, partly in four-byte characters, and requires it to be listed whole after an `UpdateParticipant`.

LiveKit also takes attributes and metadata from the client as it connects, and the same grant guards them: on 1.14.1 `/rtc/validate` with attributes, and `/rtc/v1/validate` with attributes and with metadata, answer 401 when `canUpdateOwnMetadata` is false or absent and 200 when it is true (measured on a throwaway server, 2026-12-29; KA2 now checks false and true).

Since #3244 conchd writes `canUpdateOwnMetadata: false` on every join token. `TestJoinTokenUnchangedWithoutMarks`, named above, is now `TestJoinTokenWithoutMarks`.

## Reproducing

```
go run ./e2e/voice
```

It needs Docker and network access to pull the pinned image and `lk`. CI runs it in the `voice-check` job, where a skip is a failure. Look for the four `finding KA` lines.
