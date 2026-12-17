# 5. Voice and streaming

Part of [multi-community-instances.md](../multi-community-instances.md). The baseline is
§1.6. Nothing here changes ADR-004, ADR-006, ADR-015 or ADR-016 inside a community.

## 5.1 LiveKit topology

| Option | Isolation | Cost and ops | Verdict |
| --- | --- | --- | --- |
| **Shared LiveKit, one key, namespaced rooms** | App-level only: conchd holds a key that can administer every room. The process is the trust domain anyway (§3.1) | One LiveKit, as today | **Default for self-host** |
| Shared LiveKit, one key per community | LiveKit accepts several key pairs, but a key is not room-scoped: any key can sign a token or an admin call for any room on that server. **No real gain** | More config | Rejected for self-host |
| **One LiveKit per community** | Process-level media isolation and separate quotas | N × LiveKit idle cost, ports, TURN | Optional per community (instance admin), for a community that needs it |
| Pooled LiveKit behind a scoped token gateway | Gateway enforces the prefix | A new service | Cloud's question (Cloud #60), not Core's |

The audit's leaks are fixed in Core whatever the topology:

| Today | Change |
| --- | --- |
| Room prefix per process, default `conch-` (`store/voice.go:156`) | Prefix per cell: `conch-<community id>-`. It uses the random id, not the slug, so a rename never orphans a room. **The default community gets its own explicit prefix for every room created after enable.** Its rooms from before enable keep their legacy `conch-<random>` names until they rotate (revision 2, T-S6, S-F7) |
| Identity `p<principalID>` (`voice.go:33`) | Unchanged *inside* a room. Rooms are per community, so identities cannot collide in a room. Tokens and metadata gain a `community` claim for logging and for Cloud |
| Poller lists every room and keeps "own" by prefix; sweep and restore delete by prefix (`voice_presence.go:861-894`, `restore.go:26-43`) | One poller lists once. Each cell gets only rooms with its exact prefix. Legacy rooms are matched by the exact legacy name shape (`IsOwnVoiceRoomName`, `store/voice.go:246-261`), not by "no known id". The orphan sweep deletes a room only if **no cell's `voice_rooms` table holds it**, and it is **skipped entirely while any cell is quarantined, restoring, importing or not loaded**, so a lagging registry never deletes a live room |
| Admin tokens server-side, 1 min | Unchanged. Minted by the cell for its own rooms only |

## 5.2 Tokens and controls

- **Grants are minted by the cell.** The membership and `use_voice` checks and the manifest
  check run against the community principal (unchanged code). A token names exactly one room
  in that community.
- **Publish and subscribe** rules stay the same: microphone, screen share, camera,
  `canPublishData` false. Per-person voice brakes are per community (`voice_allowed`).
- **Room admin:** owners and operators act only on their community's rooms. The room list
  shown to anyone is filtered by the cell.
- **Quotas per community** (instance admin):
  - concurrent rooms, publishers, shares and cameras (today's caps of 6 and 9 per room
    stay);
  - a per-community bitrate ceiling where LiveKit supports it.

  They are unset by default until §8 measures real figures.
- **TURN:** shared credentials per LiveKit as today. A per-community LiveKit carries its own.
- **Negative E2E:** I-11 and I-12 in §4.4. Cloud #60 should reuse the same rows.

## 5.3 Simultaneous cross-community voice

- **Rule: one active voice connection per device.** Joining voice in community B leaves
  A's, as Discord does across servers. This matches the desktop's one helper and one call
  at a time (`desktop/main/voice/service.ts:475`), the PTT keys that "belong to the keyboard"
  (`:78-83`), and ADR-007's single mic owner.
- **Switching the community view never ends voice.** The voice bar shows
  "In voice: <community> / <channel>". Its controls (mute, PTT, leave) work from any
  community's view. Today a desktop *server* switch stops media (`profiles/switch.ts`). A
  community switch is not a server switch (§6.2).
- **Listening in one community while talking in another** is not supported in phase 1. It
  would need two helpers or a multi-room helper, and two PTT bindings. That is a later issue,
  if asked for.
- **Different devices** can each be in a different community's voice. This is today's
  per-credential behaviour.
- **Reconnect:**
  - Voice reconnects in the same community and room.
  - A membership loss or voice brake in that community ends it as today.
  - A suspended community ends all its rooms (sweep by prefix).
  - Room rotation on credential expiry (#2385) is per community.

## 5.4 Native media ownership

The desktop keeps ownership in main: one supervisor, one helper. The helper's start command
gains the community's API base (`origin/c/<slug>`). The Rust client already handles a base
path (`voice/crates/conch-voice-api/src/client.rs:461-469`), so the voice-control protocol
gains at most an additive field, versioned through its v1–v4 hello. No `unsafe` and no new
dependency. Nothing changes in `scripts/voice-pins.sh`.
