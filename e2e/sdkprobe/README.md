# Voice cutoff measurements

The baseline ran on `livekit/livekit-server:v1.13.7`.
The baseline results and loads were reported on 2026-12-26–27 UTC in [PR #3428](https://github.com/njdaniel/conch/pull/3428).
The repeat uses LiveKit 1.14.1 from `lkit.Image` ([#3438](https://github.com/njdaniel/conch/issues/3438)).

Both use the Rust SDK 0.9.4 and a single LiveKit on one Linux machine. Media goes through the probe's local UDP relay, except where [this section](#media-that-goes-around-the-relay) says otherwise. Automatic room creation is off except where indicated. The probe mints its own tokens and measures the relay's last packet.

Run each row with its default counts and settings.

```sh
go run ./e2e/sdkprobe -only autocreate
go run ./e2e/sdkprobe -only cutoff
go run ./e2e/sdkprobe -only return
go run ./e2e/sdkprobe -only race
go run ./e2e/sdkprobe -only whip -reps 20
```

## Host load

For the repeat, one-minute load was sampled every five seconds and at both ends of each run. All probe processes and containers shared a six-CPU limit. The `return` and `race` runs overlapped on those CPUs.

| Run | LiveKit 1.13.7, 2026-12-26–27 UTC (reported) | LiveKit 1.14.1, 2026-12-28 UTC |
| --- | --- | --- |
| `autocreate` | About 26 | 11.70–13.19 on the first attempt, repeated at 11.04–11.70 with the same result |
| `cutoff` | 2.8–20.5, median 6.4 | First run 6.89–20.31, median 11.00. Repeat 4.34–10.95, median 6.25. |
| `return` | 2.4–13.2, median 4.3 | First run 2.90–21.69, median 8.71. Repeat 3.54–23.90, median 8.11. |
| `race` | 2.7–24.1, median 5.4 | First run 3.54–15.03, median 7.13. Repeat 3.66–23.90, median 11.09. |

Both full `race` runs crossed load 12. An extra race started by the runner was stopped after 6/300 aimed attempts at load 7.27–9.14. It is excluded from the comparison.

## Results

For last-packet times the numbers are p50 / p95 / worst, in milliseconds. A negative time means the last packet arrived before the reference event. In `return`, the probe counts packets sent to the target for a deleted room more than two seconds after the deletion answer. The total number of replay attempts depends on how many rounds fit the 30-minute window. Load differed between runs.

| Measurement | LiveKit 1.13.7 | LiveKit 1.14.1 | Comparison |
| --- | --- | --- | --- |
| Missing room, creation off | 5/5 return 404, no rooms created by asking | 5/5 return 404, no rooms created by asking | Equal |
| Missing room, creation on | 5/5 return 200, no rooms created by asking | 5/5 return 200, no rooms created by asking | Equal |
| Leave, from the request | 60/60 within 500 ms. 2.68 / 187 / 188 | 59/60 within 500 ms, 1 void. −1.08 / 7.63 / 11.3 | Last packet earlier, the sound ends within a few milliseconds of the same time |
| Delete, from the request | 60/60 within 1 s. 181 / 182 / 182 | 56/60 within 1 s, 4 void. 0.82 / 1.76 / 3.33 | Last packet earlier, the sound ends at the same time |
| Delete, from the answer | 60/60 within 1 s. 180 / 181 / 181 | 56/60 within 1 s, 4 void. −0.41 / 0.05 / 0.23 | Last packet earlier, the sound ends at the same time |
| Delete after 25 rooms, from the request | 60/60 within 1 s. 181 / 182 / 184 | 58/60 within 1 s, 2 void. 0.86 / 1.98 / 4.93 | Last packet earlier, the sound ends at the same time |
| Delete after 25 rooms, from the answer | 60/60 within 1 s. 180 / 181 / 182 | 58/60 within 1 s, 2 void. −0.35 / 0.06 / 0.12 | Last packet earlier, the sound ends at the same time |
| Cutoff control with a 2.5 s relay delay | 5/5 late cutoffs detected | 5/5 late cutoffs detected in both full runs, 4/5 in a short one | Equal in the full runs, see below |
| Reuse first and refreshed tokens to join and reconnect in 25 deleted rooms for 30 minutes | 15,800/15,800 refused, zero packets | 14,454/14,454 refused, zero packets | Equal. On 1.14.1 the rule for a complete proof wasn't met, see below. |
| Reuse tokens after removal alone, room still present | Join 5/5 with each kind of token. Reconnect 0/5 with each. | Join 5/5 with each kind of token. Reconnect 0/5 with each. | Equal |
| Return control, creation on | 5/5 returns detected | 5/5 returns detected | Equal |
| Join during deletion, creation off | 49/300 names live on. 40 live past 1.2 s and 3 s. 9 more live up to 1.11 ms. | 63/300 names live on. 33 live past 1.2 s and 3 s. 30 more live up to 0.47 ms. | Fewer long revivals, more revivals overall ([a later run](#old-tokens-shortly-after-a-deletion) had more long ones). LiveKit alone missed the 1.2 s target on both versions. |
| Race control, join 100 ms after deletion with creation on | 5/5 names live on | 5/5 names live on | Equal |

The table uses the lower-load `cutoff` repeat. No trial that counts exceeded its limit. The probe calls a target shown only if all 60 trials count, so on 1.14.1 it says "not shown" for the three cutoff targets. The void trials are gaps in what the relay sees, not lost audio: see the next section. When the last packet came in those trials isn't known.

Somebody who is cut off stops hearing the speaker equally early on both versions. In the row for a fresh client, the last packet with sound in it came −8.76 / 0.44 / 0.62 ms after the request on 1.13.7 (a run with 30 trials on 2026-12-28 UTC) and −9.15 / −1.08 / 0.10 ms on 1.14.1. After it, LiveKit 1.13.7 sent about 0.2 s of silence, usually 11 small packets. On 1.14.1 only about two follow. That is the whole difference between 181 ms and 1 ms.

The first 1.14.1 `cutoff` run counted 56/60, 53/60 and 55/60 trials for leave, fresh-client deletion and long-lived-client deletion. Their request-to-last-packet p95 was 9.06, 2.57 and 2.78 ms. That is 16 void trials, more than in the repeat. In 10 of them the relay missed the target's audio. In the other 6 it missed only the speaker's, while the target was still being sent the sound. The delayed-relay control detected 5/5 late cutoffs.

The first 1.14.1 `return` run got room-missing refusals for 14,630/14,630 attempts over 30m10s after the last deletion, with zero packets counted for deleted rooms. It counted 13,664 refusals toward the target. Seven of 101 rounds lacked the required audio control, affecting 966 attempts. The relay also missed one connection. The first attempt per room came 1.62–1.71 s after the deletion answer.

The `return` repeat, the one in the table, got the same refusal for 14,454/14,454 attempts over 30m5s after the last deletion. Nobody was let in. Eight of 97 rounds lacked the audio control (the relay missed it: the client got its 61–72 packets, as in the 7 such rounds of the first run), which leaves 12,870 refusals that count toward the target. The refusals come from LiveKit's signalling and don't depend on the relay.

In the first 1.14.1 `race` run, 36/300 names lived past 1.2 s and all 36 still lived at three seconds. Another 25 lived up to 0.38 ms. The first participant could rejoin in 34/35 tried cases. After a second deletion the name was gone in 34/34 cases and 30/34 latecomer connections were still open. The control revived 5/5 names.

In the `race` repeat, the first participant could rejoin in all 32 tried cases, compared with 39/39 on 1.13.7. A second deletion removed all 31 names, but 21/31 latecomer connections were still open one second later, compared with 28/38 on 1.13.7. On both versions one followed name was still live at 2m3s with people connected, and another at 6m3s after the latecomer left. All 81 attempts that happened to fall after the deletion answer in the repeat were refused, up to 4.62 ms after the answer. In the baseline all 54 were refused, up to 3.3 ms after the answer.

The race aims attempts at the deletion and reports what LiveKit alone did. The 1.2 s target assumes a separate sweep that deletes revived names once a second. The latecomer only uses signalling. Joins after that and WHIP are [below](#old-tokens-shortly-after-a-deletion). These runs cover one setup and give no result for Conch's authorization, a real network or a multi-node LiveKit deployment.

## Old tokens shortly after a deletion

These rows were added for [#3424](https://github.com/njdaniel/conch/issues/3424) and ran on 2026-12-28 UTC, 10:06 to 10:47. Both versions ran at the same time on the same six CPUs. The host's one-minute load was 1.3–3.7, median 1.9.

One person is in the room through the SDK. The room is deleted, and somebody else asks to join over `/rtc` with a token that was good before the deletion, 3 to 100 ms after the answer. The program then looks for the room for three seconds, every 10 ms: whether LiveKit accepts a token for it, and whether LiveKit lists it.

| Measurement | LiveKit 1.13.7 | LiveKit 1.14.1 |
| --- | --- | --- |
| Rooms brought back, creation off | 0/300 | 0/300 |
| Latest join that brought one back | none | none |
| When they really asked after the answer (earliest / median / latest) | 3.68 / 52.1 / 100.1 ms | 3.93 / 52.1 / 100.6 ms |
| Longest stretch in which nobody asked | 1.32 ms | 1.36 ms |
| On purpose, creation on | 5/5 found | 5/5 found |

All 600 were refused with "requested room does not exist", and no room was seen again. So the report in [livekit#4972](https://github.com/livekit/livekit/issues/4972) wasn't reproduced: there, one join 3 to 21 ms after the answer brought the room back in 11 of 20 attempts. Here 54 attempts on 1.13.7 and 55 on 1.14.1 fell into the first 21 ms. The reason for the difference isn't known. The setups differ: there a deletion took 21–36 ms and everybody was in the room with signalling only, here the median deletion takes 0.7 ms. A short trial with three more people in the room with signalling only was refused as well, 100/100 on each version (a temporary build, load not sampled).

The code of LiveKit 1.14.1 fits this: `DeleteRoom` answers after the room is out of its list, and a join looks at that list first. This is for one LiveKit without Redis.

**What still brings a room back is a join that was asked before the answer.** The same runs repeated the row for that:

| Join during deletion, creation off | LiveKit 1.13.7 | LiveKit 1.14.1 |
| --- | --- | --- |
| Names that live past 1.2 s and 3 s | 32/300 | 44/300 |
| Names that live up to 0.4 ms | 20/300 | 13/300 |
| Latest join that brought one back, from the request to delete | 0.06 ms | 0.17 ms |
| Joins that fell after the answer | 83/83 refused, up to 3.61 ms | 77/77 refused, up to 4.76 ms |

This time 1.14.1 had more of the long ones, not fewer. Over all runs it is 72/600 on 1.13.7 and 113/900 on 1.14.1, both 12–13%, so there is no sign that 1.14.1 is better or worse here. Because the attempts are aimed, the share isn't how often it happens by chance.

`race` now joins 3 to 100 ms after the answer in its row on purpose too, instead of always after 100 ms.

## Old tokens over WHIP

WHIP is LiveKit's way to publish with one HTTP request, `POST /whip/v1`. The probe sends it a valid offer and no media, 20 times for each setting. It ran on 2026-12-28 UTC, 10:05–10:07, at a load of 1.7–2.8.

| Request, creation off | LiveKit 1.13.7 | LiveKit 1.14.1 |
| --- | --- | --- |
| Token for a deleted room | **20/20 answer 201, and the room is there again** | 20/20 answer 404, no room |
| Token for a name that never existed | **20/20 answer 201, and the room is made** | 20/20 answer 404, no room |
| Control, a room that exists | 20/20 answer 201 | 20/20 answer 201 |
| On purpose, creation on: both kinds of token | 40/40 make a room | 40/40 make a room |

So the report in [livekit#4972](https://github.com/livekit/livekit/issues/4972) holds for WHIP on 1.13.7. Once the room is back, somebody else's token for it works on `/rtc` too (20/20). LiveKit 1.14.0 added the missing check ([livekit#5062](https://github.com/livekit/livekit/pull/5062)). A request over WHIP at the very moment of the deletion wasn't tried.

Conch doesn't use WHIP, and [its Caddyfile](../../ops/deploy/Caddyfile) passes only `/rtc*` to LiveKit. The [manual](../../docs/manual.md#run-livekit-beside-conchd) says what another proxy may pass on.

## Media that goes around the relay

The relay used to be the only way between LiveKit and the clients, because the probe runs LiveKit as an ICE lite agent, which makes no connectivity checks of its own. Since 1.14.0, LiveKit answers a client that uses a single peer connection as a full agent, whatever `use_ice_lite` says ([livekit#5262](https://github.com/livekit/livekit/pull/5262), [the line in 1.14.1](https://github.com/livekit/livekit/blob/v1.14.1/pkg/rtc/transport.go#L539)). Its checks now and then reach a client directly over Docker's bridge, and that client's media then takes the direct path. The relay sees none of it, or stops seeing it after a moment, and the trial is void.

Two things show this:

- **The clients heard everything until they were cut off.** In all 17 void trials of the two 1.14.1 `cutoff` runs where the relay missed the target's audio, the target received 43–54 packets without a gap, as in the trials that count (42–55). In 6 more, the relay missed only the speaker's packets and still passed the same sound on to the target.
- **Being a full agent is enough to cause it.** LiveKit 1.13.7 with `use_ice_lite: false`, run on 2026-12-28 UTC with 60 trials a row, had 3, 3 and 5 void trials. All 185 targets of that run got 37–56 packets and heard the speech. In the server's log, 3 of the 11 had a direct address from the start. The other 8 began on the relay, which then stopped seeing them.

On the same day, 1.13.7 as an ICE lite agent had no void trial in 90 and found 5/5 late cutoffs. A run of 1.14.1 beside it, also with 30 trials a row, had 1 void trial in 90. It found only 4/5 late cutoffs because one control trial was void too, so the probe counts that run as failed. Whether 1.14 adds something of its own isn't excluded: only there did the relay miss a speaker.

The shorter tail after a deletion doesn't come from the ICE mode. On 1.13.7 as a full agent the last packet still came 181 / 182 / 183 ms after the request.

For results on 1.14 this means that "zero packets" is what the relay saw. The gap is tracked in [#3503](https://github.com/njdaniel/conch/issues/3503). Production doesn't set `use_ice_lite`, so LiveKit is a full agent there on both versions and this change makes no difference to it.

## Token revocation in LiveKit 1.14.1

`token_revocation.enabled` is off by default. When enabled, `RemoveParticipant` tries to record a cutoff for that room and identity on removal or if the participant is already absent. A successful `UpdateParticipant` with a permission update also tries to record a cutoff, and LiveKit attempts to send a replacement token. Authentication rejects a token if its `nbf` (or `iat` when `nbf` is absent) is earlier than the cutoff. The default cutoff is the current time minus 60 seconds. `RemoveParticipant` can pass `revoke_token_ts` within 60 seconds of server time to use an explicit cutoff and get revocation-store errors back. The entry lasts 11m10s by default, in the local in-memory store or in Redis. [Configuration](https://github.com/livekit/livekit/blob/v1.14.1/config-sample.yaml#L53-L60), [remove](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/roomservice.go#L248-L287), [permission update](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/roomservice.go#L354-L358), [token refresh](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/roommanager.go#L928-L942), [authentication](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/auth.go#L113-L155), [store selection](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/wire.go#L242-L260).

If removal blocks replay for all of a person's room identities, it could replace room rotation for an individual eviction and keep the other participants connected. The cutoff cannot distinguish Conch credentials that share one LiveKit identity. Conch would still decide who can join and stop issuing grants when access ends. Room-wide retirement would still need deletion. `DeleteRoom` does not record a room-wide token cutoff. [Conch room rotation](../../docs/design/voice-control-plane.md#5-live-enforcement), [LiveKit room deletion](https://github.com/livekit/livekit/blob/v1.14.1/pkg/service/roommanager.go#L980-L995).

Conch's join tokens live 15 seconds. With the default cutoff, a token issued in the last minute still works after a removal, so only an explicit `revoke_token_ts` could replace room rotation.

A separate test is worthwhile. Try replaying recent original and refreshed tokens with the default and explicit cutoffs, including a join already in progress, while checking that another participant keeps receiving audio. Test restart behavior before relying on the in-memory store. The runs above use the default, with revocation off.
