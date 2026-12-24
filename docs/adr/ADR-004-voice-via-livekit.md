# ADR-004: Voice via LiveKit, as a parallel track

- **Status:** Accepted (Nick merged #86, 2026-10-05)
- **Date:** 2026-10-05
- **Deciders:** Nick (Tier-H)
- **Proposal:** #76 · **Amends:** [ADR-000](ADR-000-charter.md) non-goals (voice line); [ADR-002](ADR-002-single-binary-sqlite.md) LiveKit bullet
- **Amended 2026-11-19 by [ADR-017](ADR-017-local-direct-messages-and-calls.md)** (Proposed; effective when Nick merges it): beside one room per net and the channel-wide room (line 18), a private call is a third room kind: one fresh room per call attempt, outside every channel, voice only. The text below is unchanged.
- **Amended 2026-12-24 by the amendment at the end of this file** (Proposed; effective when Nick merges it): agents take part in channel voice and video as members do. Recording stays out, and private calls stay human-only. The text above the amendment is unchanged, and it supersedes the line "Deferred, not decided here" for agents only.

## Context

ADR-000 barred voice before P8. Nick wants layered voice — several nets heard at once, one transmitted on at a time, whispers to individuals — and decided on 2026-10-05 to run it as a track parallel to P2–P7. The audience model in [ADR-005](ADR-005-nets-and-whispers.md) is shared by text and voice; designing them together avoids text nets that voice cannot later map onto.

## Decision

- **Voice starts now.** Video and screen sharing remain at P9.
- **LiveKit only**, self-hosted, as an optional process. Never bespoke WebRTC.
- **`conchd` is the only authority** on who may publish and who may hear. It issues short-lived LiveKit tokens and controls room access. LiveKit only moves audio.
- **One LiveKit room per net** (settled by the V0 spike, as this ADR provided; accepted by Nick, 2026-10-05). Channel-wide voice is one more room. A client joins a room for each net it may hear; the room name is inside the token `conchd` signs, so an outsider has nothing to request.
- **No LiveKit Go dependency** (same basis). `conchd` mints tokens and calls the room API with the standard library.
- **Graceful degradation:** with LiveKit absent or down, voice endpoints report "voice not configured/unavailable" and messaging, approvals, and audit are unaffected.
- **Client:** the native Linux binary `conch-voice` ([ADR-006](ADR-006-rust-voice-client.md)). No browser client.
- **Push-to-talk** is the default transmit mode.
- **Audit** records join, leave, and transmit start/stop with audience. **Audio is not recorded.**

Deferred, not decided here: agents as voice participants (live transcription to typed messages, `publish:audio` TTS), recording, video and screen share.

### Spike findings

From the V0 spike (#87; report `docs/reports/2026-10-05-voice-spike.md`, LiveKit server 1.13.7, Rust SDK 0.9.3):

| Question | Finding |
|---|---|
| Audience mapping | Rooms per net. In a single room, a server-driven subscription returned success but delivered no audio when the token denied subscribing, and nothing stops an outsider with a normal token. With a room per net, an outsider received nothing; four rooms at once cost about 7% of one core. |
| Live changes | `conchd` can remove a participant or revoke their subscribing mid-stream through the room API. |
| Go dependency | None needed: HS256 token minting and the HTTP room API work from the standard library. |
| Echo cancellation, noise suppression | The SDK's audio processing module is usable from Rust and ran without error. Its effectiveness with open speakers is **not measured**; treat the MVP as headphones-recommended until it is. |
| Global push-to-talk | COSMIC exposes no global-shortcuts portal, so the client reads the keyboard through `evdev`. That needs read access to the input device, which lets the process see every keystroke; setup must say so. |

Not yet verified: hold-to-talk end to end, two machines on a LAN, echo cancellation by ear, publishing into several rooms from one process, token expiry and refresh, and anything beyond loopback (NAT, loss).

V0's stated exit in [ROADMAP.md](../../ROADMAP.md) — two machines talking with hold-to-talk — is therefore **not yet met**. Those manual checks stay open under #87. They do not block V1 or V2, which involve no voice, and must be closed before V4.

**Whisper mapping is proposed, not decided.** The spike suggests a per-principal "inbox" room in which only the owner can subscribe, with whispers sent on a publish-only token; it is assembled from tested behaviours but was not run as a whole. It gets its own test before V5 commits to it.

## Consequences

- For anyone using voice, deployment becomes `conchd` + LiveKit: the first optional *server* process. Docs must say so plainly.
- Voice depends on authenticated humans and channel membership ([ADR-003](ADR-003-multi-human-access.md)); it cannot start before them.
- The P2 → P3 order is displaced: auth is pulled forward and voice competes with P3 (agent presence) for attention.
- P9 reuses this integration: one LiveKit design, not two.

## Amendment, 2026-12-24: agents in voice and video like people

- **Status:** Proposed (Permissions V2 B4, #3238; effective when Nick merges it)
- **Records:** D3, as Nick put it on 2026-12-08: "i want agents to be like ppl especially for testing". See [03 §5.2](../design/permissions-v2/03-design.md) and ADR-014 A4 (the permission side).

The "Deferred" line above put off agents as voice participants. For agents, this amendment replaces it. Recording stays deferred (see below).

- **Agents take part as members do.** In a channel's voice, an agent talks, listens, receives cameras and screen shares, and publishes a camera and a screen share. It does so under the member column's cells, the voice brake, the caps and the same routes a member uses (ADR-014 A4). It also needs the manifest's `voice.join` and a voice grant on the channel.
- **Marked and audited.** The server marks an agent. Clients draw the mark from the principal's kind. The token carries a name prefix and attributes that `conchd` sets and the agent can't change. Its actual joins and leaves are audited, to the bound of what the server can observe.
- **Revocation rotates the room.** LiveKit tokens can't be revoked. An agent that loses voice therefore makes the room rotate.
- **Recording stays out.** "Audio is not recorded" stands. No voice grant allows platform recording. That would need its own permission and its own ADR-004 amendment. An agent that receives media may keep it. That is disclosed, not enforced.
- **Private calls and DMs stay human-only** (ADR-017).
- **Per community** on a multi-community instance (ADR-024; 04 §5.2).
- **Not decided here:** bot participants with per-track consent (SB14, #2937) are separate and later.
