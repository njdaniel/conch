# Design: joining a voice room as it is deleted

- **Status:** Proposal for Nick, 2026-12-28 (#3430). Nothing here is built.
- **Touches:** [voice-control-plane.md](voice-control-plane.md) §5 (rotation), [conch-voice.md](conch-voice.md) §5 (reconnecting), [direct-messages.md](direct-messages.md) (calls)
- **Evidence:** #3402 and #3424, with all numbers in [e2e/sdkprobe/README.md](../../e2e/sdkprobe/README.md). Where a statement names a source file, it was read there, not measured.

## 1. Answer

Use what exists. No new wire shape, no schema change.

1. **Clients act on an answer they already get.** After each connection and each reconnect it is told about, the browser sends `PUT /v1/channels/{channel}/voice/presence-state` with its LiveKit participant id. `conchd` answers 409 `voice_no_session` when that connection isn't in the channel's current room. Today the browser takes this as "try again". It should leave the old room and ask for a new session. The helper should send the same request itself.
2. **`conchd` looks for the old room again** about a second after each rotation, as it already does for calls. Today that takes up to 30 s.

Nobody waits for the answer before talking or listening, so ordinary joining gets no slower. A short exposure stays open (§5).

## 2. What happens today

When somebody loses the right to be in a room, `conchd` gives the channel a new room and deletes the old one. LiveKit looks whether a room exists before it lets somebody in. A join that is past that look when the deletion comes can make the old name live again, although automatic room creation is off.

**Measured** (one LiveKit without Redis, one Linux machine, joins aimed at the deletion):

| | LiveKit 1.13.7 | LiveKit 1.14.1 (pinned) |
| --- | --- | --- |
| Joins at the moment of deletion: old name still alive after 3 s | 72 of 600 | 113 of 900 |
| In that same row, joins that fell after the deletion's answer | 137 of 137 refused | 158 of 158 refused (two of three runs) |
| Joins 3 to 100 ms after the answer | 300 of 300 refused | 300 of 300 refused |
| 25 deleted rooms, old tokens tried for 30 minutes | 15,800 of 15,800 refused | 14,454 of 14,454 refused |
| Old token of the first person tried on a revived name | let in, 39 of 39 | let in, 66 of 67 |
| After a second deletion: name gone / latecomer still connected 1 s later | 38 of 38 / 28 of 38 | 65 of 65 / 51 of 65 |

**Not shown by this:**

- How often it happens in real use. The attempts were aimed, so 12% is not that number.
- What anybody hears. The latecomer had a WebSocket and no media.
- `conchd` and Conch's clients. The probe minted its own tokens.
- Several LiveKit nodes, high load, a real network.

**Reasoned from LiveKit 1.14.1's source** (`pkg/service/roommanager.go`, `rtcservice.go`), not measured. There are two outcomes:

- **An ordinary room under the old name.** Others with an old token can join it. A second deletion ends it and disconnects everybody.
- **A detached room.** LiveKit no longer has it in its table, so neither deletion nor removal reaches it, and no idle timeout ends it. A later join with an old token gets yet another room, not this one. So the latecomer is in practice alone there until they leave. The connections still open after a second deletion, about three in four, fit this.

## 3. Who gains what today

Only somebody with a token for the old room can get in: a token from `conchd` (15 s, plus 60 s that LiveKit allows) or one that LiveKit sent to a connected person (10 minutes). In the old room a token gives the microphone and listening. Cameras and screen shares need a grant from `conchd`, which it gives only in the current room (`voice_share.go`, `voice_camera.go`).

**Channel voice.** What already limits it:

| Limit | Where | Effect |
| --- | --- | --- |
| First transmission | `voice_transmit.go`; browser `connection.ts` `onReport`; helper `session.rs` `on_answer` | `conchd` answers the `started` report with 409 `voice_no_session`. Both clients then drop the connection and ask for a new session. The microphone is already open meanwhile. The helper acts only on an answer within 1 s. |
| Sweep | `voice_presence.go` `runSweep`, `voiceSweepInterval` | Every 30 s, `conchd` deletes retired rooms that LiveKit lists. It comes sooner only after a failure. A detached room survives it. |
| Room deleted | browser `disconnect.ts`; helper `conch-voice-control/src/policy.rs` | Both clients ask `conchd` for a new session at once. |
| Poller | `voice_presence.go` | None. A retired room is neither polled nor shown. |

So with Conch's own clients:

- **Somebody entitled who joined late** is heard in the old room for about one request, then moves. If they only listen, they hear nothing from the channel and aren't shown in it. That lasts up to 30 s, or in a detached room until they talk or leave. **This is the most noticeable harm: a person who thinks they are in voice and isn't.**
- **The person who was removed** is refused as soon as an unmodified client asks for a new session. A modified client can stay on the old name or return to it. It can then hear somebody entitled only if that person is in the same old room, and only until their client moves.
- **While the name is alive**, a join no longer has to hit the exact moment. That lasts up to 30 s, until the sweep. LiveKit can list the name of a detached room again later, and then the same is true until the next sweep.

**Private calls** are already limited well enough:

- A name serves one call. `conchd` signs no token once the call has ended (`store/private_call_media.go`, `GrantPrivateCallMedia`), and only the two people of the call had one.
- For 11 minutes after a call, `conchd` looks once a second for its room and deletes it again (`runPrivateCallMediaPass`). A detached room survives this too.
- Clients end the audio when the call's own event says that it ended, whatever LiveKit says (`web/src/calls/controller.ts`, `setCurrent`, for the browser and the desktop app). If that event stream is down, joined audio stays until it is back.

## 4. Remedies compared

| Remedy | Closes the gap? | Cost for ordinary joining | Old servers and clients | When `conchd` doesn't answer |
| --- | --- | --- | --- | --- |
| **A. Ask, and stay silent until yes** | Yes, for Conch's own clients | One request's time before the first sound, on every join and reconnect | Old server: as today. Old client: no help | Either voice stays silent, which makes it fragile, or it opens after a limit, and the gap is open then |
| **B. Ask, and leave on no** (recommended) | Shortens it to about 2 to 3 s | Browser and desktop window: nothing new. Helper: one request, in parallel | The same | The connection stays, and the client asks again later |
| **C. Wait for LiveKit** | Yes, if the fix holds | None | Needs the new LiveKit | Doesn't matter |
| **D. `conchd` looks again after about 1 s** (recommended) | Shortens it from 30 s to 1 to 2 s, but not for a detached room | None. One `ListRooms` per rotation | Helps old clients too | Doesn't matter |
| **E. LiveKit's token revocation** | Nearly, for the removed person. Doesn't free a latecomer | None. Up to three calls per removed person | Needs a LiveKit setting that is off by default (read in 1.14.1) | Doesn't matter |

The times for B and D are what the timers would give, not measurements.

**A and B need no new shape.** The `presence-state` route has existed since alpha.29. It answers 204 or 202 if `conchd` or LiveKit has this very connection in the channel's current room. For a call, asking for the session again says the same. A strict gate could be built on it later.

**Other existing signals, not chosen:**

- *Asking for the session again after every join* and comparing room names works, but writes an audit row and calls LiveKit each time. It is good as a rare confirmation (§6).
- *The presence socket* doesn't say which connection it lists, and lists a new one only after up to about 1.5 s.
- *The transmit report* already does the job for people who talk, but not for those who only listen.

**C, as of 2026-12-28.** [livekit#4972](https://github.com/livekit/livekit/issues/4972) is open and has no comments. Two pull requests address the join side, [#5308](https://github.com/livekit/livekit/pull/5308) and [#5325](https://github.com/livekit/livekit/pull/5325). [#4793](https://github.com/livekit/livekit/pull/4793) addresses the deletion. All are open, and GitHub shows no maintainer's review on any of them. An earlier one, [#4994](https://github.com/livekit/livekit/pull/4994), was closed unmerged. 1.14.1 is the newest release. There is no date to plan with. If a fix is released, `race` in `e2e/sdkprobe` shows whether it holds, and B and D do no harm beside it.

**E** would refuse the removed person's old tokens by room and identity. A join already past the token check would still get in. `conchd` can't see whether the setting is on. It is worth a separate measurement, not this fix.

**Rejected:** taking away everybody's right to speak, or removing them one by one, before the deletion. The latecomer isn't in the room yet, so neither reaches them. Removal by name also ends a camera that a deleted room lets continue (`disconnect.ts`, `cameraAfter`).

## 5. Recommendation: B and D

- The race is rare by accident, and talking already ends it. What remains is mostly somebody stuck in an empty room. B fixes that.
- A gate would make everybody wait at every join, to save a second or two in a rare case. If `conchd` were slow, people would sit in silence.
- D is small, needs no client update and cuts the time in which an old token works on a revived name.

**What remains open:**

- An entitled person in an old room can hear and be heard there for about 2 to 3 s, or for about one request if they talk.
- A modified client can stay in a detached room. By our reading of the source it is alone there, unless somebody else joined within the same moment.
- A person's second connection, for watching only (`p<id>.view`) or for screens (`p<id>.screen`), doesn't send the request. D helps it, B doesn't.
- While `conchd` doesn't answer, everything is as today.
- Calls stay as they are.

**For Nick to decide:** this doesn't meet two lines of #3430 as written: that nothing is sent or played before the answer, and that no sound reaches or leaves the latecomer. I recommend changing both to "the client leaves the old room within 3 s". If you want them as written, choose A, with a limit of about 1 s after which voice opens anyway.

## 6. How it works

1. The client connects, talks and plays as today, and asks in parallel.
2. 204 or 202: it is in the current room. 409 `voice_presence_state_stale` means the same, only the revision is old.
3. 409 `voice_no_session`: it asks again with the waits it uses today. One such answer proves nothing: `conchd` may have just restarted, or be an older one that hasn't seen the connection yet.
4. Still 409 after 2 s: it asks for a session and compares the room name with its own.
   - **Same name:** it stays, and doesn't ask for another session on this connection.
   - **Another name:** it leaves and joins the new room, as after a deleted room, so a share or camera continues. The person sees "connecting" only if it takes noticeably long.
   - **Refused:** it stops with the reason, as today.
   - **No answer, 429 or 5xx:** it stays and tries again later.
5. 404 with the code `channel_not_found`, or 403: the person may no longer be entitled, so step 4 follows at once. A 404 without that code is a server that doesn't know the route, and the client carries on as today.

## 7. Steps

| # | Issue | Tests |
| --- | --- | --- |
| 1 | **Server: look again.** After a rotation's deletion, look for the old name after 1 s. If it is there, delete it and look again, at most five times. Then the 30 s sweep goes on as today. | A fake LiveKit in which the name returns: deleted again within the second look. One extra `ListRooms` for an ordinary rotation, none without one. No endless loop if the name keeps returning. |
| 2 | **Server: a clear no.** If LiveKit can't be asked, answer the existing 503 `voice_unavailable` instead of 409. If the poller doesn't know the room yet, ask LiveKit first. | The answer for a live room, a retired one, somebody no longer entitled, LiveKit down, and just after a restart. The session route for a call that has ended. |
| 3 | **Browser: act on it** (§6). | The old room is left and the new one joined. It stays with the same name, no answer, 429, 5xx and 404. The SDK's own reconnect asks again. A share and a camera continue. |
| 4 | **Helper: ask and act** (§6). It has to ask itself, because the desktop window has no command that sends it for a new session. Both may report: the server's revision rule already settles which counts. | The same as in 3, and the desktop window's mute state stays right when both report. |
| 5 | **Measure.** `conchd`, LiveKit and both clients, with automatic creation on in one row, so that the latecomer lands in the old room every time. | See below. |

**To measure in step 5:**

- how long a latecomer stays in the old room, and what sound goes in and out, for the browser and the helper, listening only and talking
- how long the request takes after a join (median, 95%, worst), and the time from join to first sound before and after the change
- how often an ordinary join gets a 409, and how often it asks for a second session
- `race` with the second look: how long the old name lives
- whether each SDK reports every full reconnect with a participant id that is up to date
