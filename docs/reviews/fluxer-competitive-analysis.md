# Fluxer competitive analysis

Issue #3013 (parent #2141, synthesis #3016) · desk research, 2026-12-16 · draft for Nick's
review before any feature dispatch.

**Disposition: desk research only.** The repository teardown, the product matrix and the
recommendations below come from Fluxer's public source and official pages and from Conch's
own repository. No benchmark was run for that desk research. Nick then approved two local
disposable VMs and B1, B9 and B10 (2026-12-17). Those results are in
[Results (run 1)](#results-run-1); every other case in
[Appendix A](#appendix-a-benchmark-procedure) is still **not run**. No real server was touched.
Recommendations are proposals for Nick; none is an approved roadmap change.

## Evidence labels

Every claim carries one of these labels.

- **[Vendor]:** stated by Fluxer on its site, docs or README. Not verified by us. Numbers in
  this class (users, memory, quality limits) are Fluxer's, not ours.
- **[Source]:** read in Fluxer's public source at the pinned revision below, cited as
  `repo/path:line`. It shows the code exists; it does not show the feature works, is enabled
  on fluxer.com, or performs as advertised.
- **[Conch]:** read in this repository at the pinned revision, or in its released notes.
- **[Assessment]:** this report's judgement. Opinion, not evidence.
- **Not found:** searched for and not present at the pinned revision. It is not proof that
  Fluxer lacks the feature elsewhere (closed services, unreleased branches).

No independent third-party measurement of Fluxer was found or used. Independent evidence is
therefore **none** for every performance claim in this report.

## Pinned sources

All pages were retrieved on 2026-12-16. Where a page shows a "last updated" date it is given.

| Source | Revision or date | Licence |
| --- | --- | --- |
| `github.com/fluxerapp/fluxer` (server, web, Electron desktop, docs) | `73f52a332d410bdb102bb266075560c2af54d987`, committed 2026-12-17T01:30Z; newest release tag then `fluxer-release@2026.1217.10828` | AGPL-3.0-or-later (`fluxer/README.md:87`); artwork CC BY-SA 4.0 and a name-and-marks policy (`fluxer/README.md:89-95`) |
| `github.com/fluxerapp/flutter_client` (Android, iOS, planned Flutter desktop "Oxygen") | `00dc5acebdf9a253f83195da259e845157c2aee1`, committed 2026-12-15; `pubspec.yaml` version `2026.12.300+1` | AGPL-3.0 plus an App Store additional permission (`flutter_client/LICENSE-APPSTORE-EXCEPTION`) |
| GitHub metadata (via `gh api`) | 2026-12-16 | fluxer: 11,716 stars, 942 forks, created 2026-01-01; flutter_client: 569 stars, 100 forks |
| fluxer.com/about, /roadmap (updated 2026-12-16), /blog/fluxer-november-2026 (published 2026-11-04, updated 2026-12-16), /blog/one-million (2026-12-06), /ai-stance (updated 2026-12-07) | 2026-12-16 | n/a |
| fluxer.com/help: new-voice-system, kde-push-to-talk, multiple-instances, multiple-accounts, bots, is-self-hosting-free (all updated 2026-12-08); voice-and-video (updated 2026-12-16); screen-share-audio (updated 2026-12-08) | 2026-12-16 | n/a |
| fluxer.com/plutonium, /pass, /selfhost (no date shown) | 2026-12-16 | n/a |
| docs.fluxer.com/operator/ index, how-it-works, requirements, upgrades, sign-in (no date shown) | 2026-12-16 | n/a |
| Conch released | `v0.1.0-alpha.32` = `b1084dd62eb6c313dce1e4c532741e3020c17473` ([CHANGELOG](../../CHANGELOG.md#010-alpha32---2026-12-15)) | Conch's own |
| Conch main | `8019e6873a5e4d338b4a498f4d19b322fdfbf801` (2026-12-16) | Conch's own |

Fluxer cuts several releases a day with date-based versions (`2026.1114.195738` style)
[Vendor, docs.fluxer.com/operator/upgrades/] [Source, GitHub releases list]. Its GitHub issues
are closed; feedback moved to feedback.fluxer.com (`fluxer/README.md:29`) [Source], so public
bug history was not available to this review.

No Fluxer code, artwork or UI was copied into Conch. The AGPL and CC BY-SA terms mean any
future reuse needs a separate licence review (owner decision D6).

## Executive summary

[Assessment] Fluxer is the closest direct competitor Conch has: an AGPL, free-to-self-host,
Discord-shaped community chat with voice and screen share, shipping web, Electron desktop and
store-published Android and iOS apps, with a much larger team velocity and user base. It does
**not** compete on Conch's differentiators: it has no MCP or agent surface (not found in
source) and publicly opposes generative AI on user content (fluxer.com/ai-stance). Where it is
ahead is exactly where Conch's alpha.33 priorities already point: staying signed in across many
servers, background notifications, a real updater, store mobile apps, Linux push-to-talk on
GNOME/KDE, and packaged self-hosting.

Key findings:

1. **Multi-instance desktop is shipped** [Vendor, help/multiple-instances]: the desktop app keeps
   accounts on several independent instances connected at once and shows their mentions. This is
   the six-to-ten-server use case; Conch's rail switches servers (#2725) but inactive-server
   badges are still open (#2727) and each desktop build accepts only its matching server
   release [Conch, CHANGELOG.md:17].
2. **Updates are a full pipeline** [Source]: a module updater with a boot-attempt rollback
   threshold of 2 (`fluxer/fluxer_desktop/src/main/ModuleStore.ts:44`), manifest
   equivocation checks, AppImage self-update, plus apt/dnf/pacman/Flatpak repositories
   (`fluxer/README.md:54`). Conch alpha.32 only notifies (#2905); #2895 is the epic.
3. **Media today is LiveKit, like Conch.** The bundled supervisor runs `livekit-server`
   (`fluxer/fluxer_native/internal/children/voice.go:110`) [Source]. The Rust/QUIC/DAVE media
   stack is roadmap only: no QUIC, WebTransport or DAVE code was found in the public repo
   [Source, not found]; a client-side `voice_engine_v2` abstraction and a hardware-encoder
   capability probe exist (`fluxer/fluxer_desktop/native/hardware-encoder/src/lib.rs`)
   [Source]. Public beta is targeted for end of 2026 [Vendor, roadmap]. No case yet to revisit
   Conch's LiveKit baseline.
4. **Self-hosting is heavier but well packaged.** One `fluxerd` Go supervisor runs PostgreSQL,
   NATS, Caddy, a TypeScript API, a Gleam/Erlang gateway, eight Rust services, Meilisearch and
   LiveKit [Vendor, operator/how-it-works] [Source]. Published minimum 2 cores / 2 GB / 20 GB,
   4 GB busy, about 550 MiB idle with voice and search [Vendor, operator/requirements]. Conch's
   one Go binary with SQLite has a structural footprint advantage that is **not yet measured**
   under equal settings (benchmark B1).
5. **Auth is ahead** [Source]: TOTP, WebAuthn/passkeys and backup codes
   (`fluxer/fluxer_api/src/api/auth/AuthMfa.ts:89,108-110`), OIDC SSO [Vendor, operator/sign-in],
   passkeys on mobile (`flutter_client/pubspec.yaml:110`). Conch has operator TOTP and plans
   OIDC; passkeys have no Conch issue.
6. **Business model:** Plutonium $4.99/mo or $49.99/yr raises per-user limits on fluxer.com
   (screen share 720p30 free versus 4K120); self-hosted accounts get those features by default;
   an Operator Pass ($199 one-time) unlocks nothing in the software [Vendor, /plutonium, /pass,
   /help/is-self-hosting-free]. Over one million cumulative **registrations** on 2026-12-06
   [Vendor, /blog/one-million]; no active-user, retention or revenue figures are published.

## Workstream 1: repository teardown

### Architecture map

| Area | Fluxer (pinned) | Label and citation |
| --- | --- | --- |
| Process model | One `fluxerd` supervisor (Go 1.27) embeds Caddy and NATS and supervises child processes; container, systemd and Helm run the same release; cannot run two copies; restarts offline up to 130 s; no point-in-time recovery for the bundled database | [Source] `fluxer/fluxer_native/go.mod:1-12`; [Vendor] operator/how-it-works |
| HTTP API | TypeScript on Hono (`fluxer_api`), with worker and migrate entrypoints | [Source] `fluxer/fluxer_api/src/` |
| Realtime gateway | Gleam compiled to Erlang (`target = "erlang"`), 441 `.gleam` files; rebuilt from Erlang per the November blog | [Source] `fluxer/fluxer_gateway/gleam.toml:5`; [Vendor] blog/fluxer-november-2026 |
| Rust services | media-proxy, messages, users, push, snowflakes, unfurl, gifs, admin, app-proxy; "eight services in one process" (`fluxer_server`) | [Source] `fluxer/Cargo.toml:2-44`; [Vendor] operator/how-it-works |
| Database | PostgreSQL 17 in the image, 14+ external; up to 39 connections at default pool sizes. Adapter packages for Cassandra and Elasticsearch also exist; whether fluxer.com uses them was not verified | [Vendor] operator/requirements; [Source] `fluxer/fluxer_api/pkgs/cassandra`, `fluxer/fluxer_api/pkgs/elasticsearch_search` |
| Search | Meilisearch, optional (`FLUXER_SEARCH_ENGINE=none`) | [Vendor] operator/how-it-works |
| Storage | Filesystem by default for new installs; SeaweedFS and Valkey only on older installs | [Vendor] operator/how-it-works; [Source] `fluxer/fluxer_native/internal/seaweed` |
| Media | LiveKit server, ports 7881/TCP and 7882/UDP, Google STUN by default; a patched `livekit-client` in the web app; a Go stage relay | [Source] `fluxer/fluxer_native/internal/children/catalog.go:346`, `fluxer/fluxer_app/pkgs/livekit-client`, `fluxer/fluxer_stage_relay/` |
| Planned media | Own Rust server, QUIC datagrams, WebTransport/WebCodecs in browsers, DAVE (MLS) E2EE with no fallback, GPU encode, H.264/H.265/AV1/VP8/VP9; public beta end 2026, stable early 2027, mobile later | [Vendor] roadmap, help/new-voice-system. [Source] not found: no QUIC, WebTransport or DAVE code at the pin |
| Hardware encode | Desktop native probe for NVENC (input `dmabuf`) and VideoToolbox (H.264/H.265), wired to `voice_engine_v2`. Today, VA-API on AMD/Intel for Linux screen share; NVIDIA encodes on CPU | [Source] `fluxer/fluxer_desktop/native/hardware-encoder/src/lib.rs:5-6`, `fluxer/fluxer_desktop/src/main/NativeHardwareEncoder.ts:7`; [Vendor] help/voice-and-video |
| Web client | React with rspack (`fluxer_app`), Lingui i18n, DeepFilterNet noise suppression and selfie segmentation in the browser | [Source] `fluxer/fluxer_app/package.json:186`, `fluxer/fluxer_app/src/features/voice/utils/noise_suppression/DeepFilter.ts` |
| Desktop | Electron 44.10.0 with about 24 Rust N-API native modules: evdev and input hooks, PipeWire audio capture, portals (GlobalShortcuts), macOS ScreenCaptureKit and app audio, Windows process loopback and game capture, WebAuthn, Hunspell | [Source] `fluxer/fluxer_desktop/package.json:33`, `fluxer/Cargo.toml:19-43`, `fluxer/fluxer_desktop/native/linux-portals/src/global_shortcuts.rs:10` |
| Mobile | Flutter; `livekit_client`, `flutter_webrtc`, `passkeys`, `local_auth`, `flutter_secure_storage`, `unifiedpush`, `flutter_callkit_incoming`, `drift`; Android foreground services for phone call, microphone, media projection and playback | [Source] `flutter_client/pubspec.yaml:32,40,48,53,88,89,110,138`, `flutter_client/android/app/src/main/AndroidManifest.xml:39-44` |
| Schema and API | OpenAPI documents (`fluxer_common/js/fluxer-openapi`, `fluxer_admin/openapi-admin.json`); public API "compatible with large parts of Discord's API" | [Source]; [Vendor] help/bots |
| Auth | Password, TOTP, WebAuthn, backup codes, recovery kit, OIDC SSO only (no SAML/SCIM); passkeys fail on bare IP addresses | [Source] `fluxer/fluxer_api/src/api/auth/AuthMfa.ts:89,108-110`, `fluxer/fluxer_api/src/api/auth/`; [Vendor] operator/sign-in, operator/requirements |
| Multi-instance sessions | Desktop account store is a bundled SQLite (`rusqlite`), up to 1,024 accounts and 1,024 known instances; an account engine keeps them connected while the app runs; per-instance certificate trust | [Source] `fluxer/fluxer_desktop/native/app-store/Cargo.toml:14`, `fluxer/fluxer_desktop/native/app-store/src/model.rs:12-14`, `fluxer/fluxer_desktop/src/main/AccountEngineHost.ts`; [Vendor] help/multiple-instances |
| Secret storage | Boot-state cache is wrapped with Electron `safeStorage`; on Linux it is refused for `basic_text`, and when encryption is unusable the cache is wiped. Whether account tokens in the SQLite store are keyring-wrapped was **not verified**: no keyring or encryption call was found in `native/app-store` | [Source] `fluxer/fluxer_desktop/src/main/BootState.ts:147-160,405-408` |
| Updates | Module updater with staged sets, boot-attempt rollback after 2 failures, manifest equivocation detection; AppImage and shell self-update; Linux package repositories. Server: any older release to any newer in one step, backup first, no automatic upgrade unless enabled, no downgrade onto a migrated database | [Source] `fluxer/fluxer_desktop/src/main/ModuleStore.ts:44`, `fluxer/fluxer_desktop/src/main/ModuleUpdater.ts`; [Vendor] operator/upgrades |
| Client/server compatibility | Not documented | [Vendor] not found on operator/upgrades |
| Permissions and moderation | Discord-style roles and per-channel permissions in the gateway (`perms`); an enforcement subsystem with decisions, evidence, notices, suspensions and network blocks; humans make every ban decision; OpenNSFW2 classifier for explicit media | [Source] `fluxer/fluxer_gateway/src/fluxer_gateway/perms.gleam`, `fluxer/fluxer_api/src/api/enforcement/`; [Vendor] ai-stance |
| Bots and extensions | OAuth2 applications with one bot account each, HTTP API plus gateway, bots can join voice; Discord- and Slack-style incoming webhooks; prefix commands only, slash commands and interactions planned H1 2027 | [Source] `fluxer/fluxer_api/src/api/oauth/OAuth2Controller.ts:46`; [Vendor] help/bots |
| ActivityPub | An actor, outbox and WebFinger used to sign link-preview fetches. This is **not** federation | [Source] `fluxer/fluxer_api/src/api/activity_pub/ActivityPubController.ts:20` |
| Federation | Planned on polyproto-core, optional, `name@domain`; drafts possibly late 2026, usable early 2027 | [Vendor] roadmap, help/multiple-instances |
| MCP, AI agents | Not found (`grep -rlwi 'mcp\|modelcontextprotocol'` over `.ts/.go/.rs/.gleam/.json`: no hits); no LLM provider integration found | [Source] not found; [Vendor] ai-stance: "run no generative AI or LLMs" on user content |
| Translation | UI localisation via Weblate and server-side content i18n catalogues; no message translation feature | [Source] `fluxer/fluxer_api/src/api/content_i18n/ContentI18n.ts`; [Vendor] help/bots footer |
| Tactical nets, PTT groups, RPG | Not found | [Source] not found |

### Shipped versus roadmap

| Capability | State | Evidence |
| --- | --- | --- |
| Web, Electron desktop (Windows, macOS, Linux incl. ARM64, Flatpak, deb, rpm, AppImage) | Shipped; desktop stable 2026-10-16 | [Vendor] roadmap; `fluxer/README.md:39-50` |
| Android (Google Play stable 2026-11-08, APK, Obtainium FCM and de-Googled builds) | Shipped | [Vendor] blog/fluxer-november-2026; `fluxer/README.md:41-44` |
| iOS (App Store 2026-11-29) | Shipped | [Vendor] blog/fluxer-november-2026 |
| Concurrent accounts across instances, desktop; mobile keeps only the active account connected but Android receives push for others | Shipped | [Vendor] help/multiple-instances, help/multiple-accounts |
| Combined cross-instance view | Planned, no date | [Vendor] help/multiple-instances |
| Screen share with sound on Windows, macOS, Linux desktop; browser varies | Shipped | [Vendor] help/screen-share-audio |
| Wayland PTT through GNOME, KDE or Hyprland shortcuts; opt-in direct input via the `input` group | Shipped | [Vendor] help/kde-push-to-talk; [Source] `linux-evdev`, `linux-portals` |
| 4K/120 screen share (Plutonium, self-host default, P2P preview) | Advertised limit, not measured | [Vendor] /plutonium, help/voice-and-video |
| Threads, forum, media channels (stable 2026-12-06), stage channels (2026-12-15), polls (2026-12-16) | Shipped | [Vendor] roadmap |
| New Rust/QUIC media with DAVE E2EE | Planned: beta end 2026, stable early 2027 | [Vendor] roadmap; [Source] not found |
| Federation, E2EE DMs, 250-member group DMs | Planned early 2027 | [Vendor] roadmap |
| Slash commands, soundboard | Planned H1 2027, early 2027 | [Vendor] help/bots, help/voice-and-video |
| Flutter desktop "Oxygen" | In development, early 2027 | [Vendor] roadmap; `flutter_client/README.md:17` |
| Paid roles and tickets (5 to 10 % fee on fluxer.com) | Planned 2027 or later | [Vendor] roadmap |

## Workstream 2: product matrix

Conch columns: **alpha.32** is the released state ([CHANGELOG](../../CHANGELOG.md#010-alpha32---2026-12-15),
[README](../../README.md#what-you-can-use)); **main / planned** is `8019e687` plus open issues.
Fluxer entries are [Vendor] unless marked.

| Area | Fluxer | Conch alpha.32 | Conch main / planned |
| --- | --- | --- | --- |
| Onboarding and invites | Invites; bots added via an authorisation link; a planned Explore change would list community-run bot directories | Open or Restricted setup choice (#2676); invite into a channel (#2910) | Onboarding epic #702; Permissions V2 #2265 |
| Server and account management | Many accounts on many instances in one desktop app; Ctrl+Shift+O switcher | Desktop left rail switches saved servers (#2725); browser one sign-in per server address ([guide](../alpha-tester-guide.md#12-switching-servers)) | Inactive-server badges #2727; kept sign-ins #2257, #2989; browser sessions #2888; multi-community instances #3017 |
| Client/server version coupling | Not documented | Packaged desktop accepts only its matching server release [Conch, CHANGELOG.md:17] | Independent versioning and protocol compatibility #2147, #2331 |
| Notifications | Desktop for all running accounts; FCM push or UnifiedPush; push relay opt-in for self-host | Per-channel levels and mutes; DM alerts; Android UnifiedPush/ntfy, off by default (#2866); missed calls (#2240) | Rail badges #2727 |
| Chat | Channels, threads, forum, media channels, stage, polls, group DMs (50, planned 250), search (Meilisearch) | Channels, threads, attachments, reactions, search; local DMs; addressed groups (nets and whispers) | DM and calls epic #2013; emoji #752; Nitro-class without paywalls #1817 |
| Voice and PTT | LiveKit; RNNoise default; Wayland PTT via GNOME/KDE/Hyprland shortcuts or `input` group | LiveKit; native `conch-voice` PTT verified through XWayland on one COSMIC system ([Linux](../desktop/linux.md#push-to-talk)) | GlobalShortcuts portal #2659; Windows PTT #777; freeze #2641 |
| Screen, video, audio share | Sound share on three desktop OSs; VA-API on Linux; Plutonium 4K/120 | 720p to 4K at 15 to 60 fps, received-quality readout, Linux share sound default; Windows cannot send a share | Quality #1614; share sound #2592; Linux real-path CI #2639 |
| Mobile foreground, background, lock | Store apps, CallKit, Android foreground services, passkeys, biometrics | Android APK preview (voice, camera; chat in browser); phone browser mutes on hide (#2877) | Play readiness #2755; shared React frontend #3003, iOS #3011; Keystore sign-in #2857 |
| Accessibility | Not reviewed in depth | Shortcut sheet, F6 area navigation (#2721) | UI audit waves |
| Admin and moderation | Roles, enforcement subsystem, human-only bans, NSFW classifier | Operator and member permissions, audit log, approvals | Permissions V2 #2265 |
| Security and privacy | TOTP, WebAuthn, backup codes, OIDC SSO; calls not E2EE today | Operator TOTP; kept-sign-in step-up (#2855); checksums and attestations | Optional MFA #2989; OIDC on the roadmap; passkeys: no issue |
| E2EE and federation | Planned early 2027 | None | Federation research #758 (icebox #27); Matrix study #2145 |
| Bots, extensions, AI | Discord-compatible bot API, OAuth2 apps, webhooks; no MCP; anti-generative-AI stance | Governed MCP agents with scoped permissions, approvals and audit | LLM chatbots and voice participants #2915 |
| Captions and translation | Not found | Message translation through self-hosted LibreTranslate, off by default (#2836) | Captions #785, translated captions #786 |
| Tactical nets, RPG | Not found | Nets and whispers layout | Layered nets on the roadmap |
| Self-host packaging | One container, systemd unit or Helm pod; rexctl helper; built-in scheduled backups; one-step upgrades; many NAS/panel guides | One `conchd` binary with SQLite; optional LiveKit, ntfy, Litestream; `ops/conch-server` scripts | Environments and promotion #2335 |
| Self-host minimum | 2 cores, 2 GB (4 GB busy), 20 GB disk; about 550 MiB idle with voice and search [Vendor] | No published minimum; a staging instance runs under a 512 MiB cgroup cap ([deploy](../deploy.md)) [Conch, configuration not a measurement] | Measure under B1 |
| Licence | AGPL-3.0-or-later; art CC BY-SA 4.0 | See repository | Unchanged |
| Business model | Plutonium per-user tier; Operator Pass supporter badge; donations, grants; no outside investors; self-host free, all features by default | Free, self-hosted | No per-user paywall #1817; Conch Cloud is an optional direction (README) |

## Workstream 4: recommendations

Ratings are [Assessment] on a three-step scale (High / Medium / Low). Effort and risk are rough
and need the owning engineer's estimate. Each item maps to an existing issue first; "new" items
are proposals for Nick's approval, not filed.

| # | Recommendation | Fluxer evidence | Impact | Effort | Risk | Existing issues |
| --- | --- | --- | --- | --- | --- | --- |
| R1 | Keep inactive servers signed in and notifying in the desktop app, and make that the alpha.33 acceptance for the six-to-ten-server case | Shipped concurrent instances | High | Medium | Medium (credential handling, keyring) | #2727, #2257, #2989 |
| R2 | Decouple desktop and server versions so one desktop serves servers on different releases | Fluxer documents no coupling; Conch's coupling blocks R1 in practice | High | High | Medium (protocol negotiation) | #2147, #2331 |
| R3 | Finish the secure updater, including staged rollout and automatic rollback after failed boots, and offer apt and Flatpak repositories | Module updater with rollback threshold 2; four Linux repositories | High | High | Medium (signing, trust root) | #2895, #2974, #2522, #774 |
| R4 | Ship the GlobalShortcuts portal path for GNOME and KDE before widening raw input access; keep Conch's per-device rule rather than the whole `input` group | KDE/GNOME/Hyprland shortcuts shipped; `input` group gives every program the keyboard (Fluxer's own warning) | High | Medium | Low | #2659, #771, freeze #2641 |
| R5 | Mobile: store-grade Android first, then the shared frontend and iOS | Store apps on both platforms since November | High | High | Medium | #2755, #3003, #3011, #2857 |
| R6 | Add passkeys (WebAuthn) as an optional second factor and sign-in method, after #2989 | TOTP plus WebAuthn plus backup codes shipped | Medium | Medium | Medium (security review) | #2257; **new** issue proposed |
| R7 | Publish a self-host sizing table and an idle/load footprint from B1, and lead positioning with it if the measurement supports it | Fluxer publishes 2 GB min / 550 MiB idle | Medium | Low | Low (only if measured) | #3016; deploy docs |
| R8 | Measure Linux hardware encode (VA-API, NVENC) for screen share before building anything; decide on B7 numbers | VA-API shipped, NVENC probe in source | Medium | Medium | Medium | #1614, #2639, #1817 |
| R9 | Keep LiveKit as the baseline; re-run B5 to B7 against Fluxer's new media stack only after it ships publicly | Rust/QUIC stack is roadmap; no public code | Low now | Low | Low | ADR process; #3016 |
| R10 | Position on governed agents, explicit audiences, nets and self-hosted translation; Fluxer has none of these and rejects generative AI | AI stance; MCP not found | High (positioning) | Low | Low | #2915, #786, #3016 |
| R11 | Consider Discord-style incoming webhook compatibility so existing tools post into Conch | Discord/Slack-style webhooks shipped | Medium | Low | Low | **new** issue proposed (check #2915 scope first) |
| R12 | Keep the no-per-user-paywall model; evaluate a supporter pass that unlocks nothing, separate from optional Conch Cloud | Operator Pass $199 unlocks nothing; Plutonium gates limits on the hosted service only | Medium | Low | Low | #1817; owner decision D4 |
| R13 | Do not chase threads/forum/stage/polls parity before R1 to R5 | Fluxer shipped these in December | Low | n/a | n/a | none |

Top five, in order: **R1, R2, R3, R4, R5.** All five are reliability or reach work already on
Conch's alpha.33 path; none is a new feature track.

What not to do [Assessment]: no media-stack replacement project, no 120 fps or GPU-encode build
work, and no federation work on the strength of Fluxer's roadmap. Each needs measured value and
a separate ADR.

## Not run, blocked and owner decisions

Run: B1, B9 (Conch only, partly) and B10, in [Results (run 1)](#results-run-1). Not run: B2
to B8, B11 and B12, and the parts of B9 listed there.

Blocked or missing:

- Isolated benchmark hosts: two disposable 2 vCPU / 4 GB VMs, approved by Nick 2026-12-17 for
  B1, B9 and B10 only, used once and destroyed. B9's ten Fluxer instances do not fit in one
  of them (see run 1).
- Hardware: an NVIDIA and an AMD/Intel Linux GPU for B7; a KDE Plasma Wayland machine; a
  Windows machine; Android phones (one with Google services, one without); an iPhone (Nick has
  none; testers do).
- Fluxer's new media stack: not public, so B5 to B7 can only compare LiveKit builds today.
- Fluxer bug history: GitHub issues closed; feedback.fluxer.com not reviewed.
- Pages not read: docs.fluxer.com voice-servers, backups, settings reference; Fluxer's
  contributing AI policy.
- Unverified: whether Fluxer desktop account tokens are keyring-protected (B10 shows that a
  Fluxer sign-in survives with the keyring locked or gone, which suggests they are not, but
  the store's contents were not read); whether fluxer.com
  runs Cassandra or Elasticsearch; the Plutonium limit applied to self-host voice by default
  beyond the vendor statement.

Owner decisions for Nick:

- **D1:** approve, amend or reject R1 to R5 as the response to Fluxer, within existing issues.
- **D2:** approve isolated benchmark resources and which of B1 to B12 to run first (B1, B9 and
  B10 are the cheapest and most decision-relevant).
- **D3:** file new issues for R6 (passkeys) and R11 (webhook compatibility), or fold them into
  #2257 and #2915.
- **D4:** supporter-pass idea under R12, kept separate from Conch Cloud.
- **D5:** trigger for revisiting media architecture: a public, stable Fluxer media release plus
  B5 to B7 results.
- **D6:** any reuse of Fluxer material needs an AGPL / CC BY-SA licence review first.

## Results (run 1)

Run id **run 1**, 2026-12-17 02:26–05:12 UTC, approved by Nick the same day for B1, B9 and B10
only. Everything below was observed in this run unless it is labelled [Vendor]. Raw samples,
logs, scripts and pins are in [fluxer-benchmarks/](fluxer-benchmarks/)
([pins.json](fluxer-benchmarks/pins.json)).

**Setup.** Two local disposable VMs (libvirt user session, KVM) on one shared developer host:
`bench3013-conch` and `bench3013-fluxer`, each 2 vCPU (pinned to host CPUs 12–13 and 14–15),
4 GiB, a 40 GB qcow2 disk over the same Ubuntu 24.04 cloud image (release-20261213, signature
and SHA-256 verified), the same packages and the same background services turned off.
Conch is conchd from `main` at `76d302e5`, built as release.yml builds it, stamped
`v0.1.0-bench.3013`, and installed as [deploy.md](../deploy.md) steps 3–7 describe (systemd
unit, its own user, Caddy). Fluxer is release `fluxer-release@2026.1217.10828` (image digest
`sha256:d9d3f952…`), installed with the release's own `compose.yaml` and `fluxer.env` per
docs.fluxer.com/operator/docker. Synthetic users only; no email, push or real account.

**Host contention, a limitation of every number here.** The host (16 CPUs) ran other agents
throughout: 1-minute load 5.4–47.0 (median 19.2) during B1, and 8.0–23.5 (median 11.8) during
the logged part of B9/B10. Load is recorded beside every B1 sample
([b1-samples.csv](fluxer-benchmarks/b1/b1-samples.csv)). The two products ran at the same
time in their own VMs, so both saw the same host conditions, but timings carry that noise.

**Choices made where the procedure is vague** (kept equal on both sides):

- *Health.* Each product's own documented check, polled once a second: Conch `GET /healthz`
  through Caddy answering `status ok, db ok` (with voice, also LiveKit answering on 7880);
  Fluxer `fluxerd health` in the container (what its image's HEALTHCHECK runs). Time is from
  the start command, on a fresh data directory or volume, with page caches dropped. The image
  and Conch's LiveKit image were pulled beforehand; pull time is not counted.
- *Variants.* "Without voice and search": Conch with no LiveKit (its search is built into
  SQLite and cannot be turned off); Fluxer with `FLUXER_SEARCH_ENGINE=none` and
  `FLUXER_LIVEKIT_ENABLED=false`. "With voice and search": Conch plus LiveKit (TURN off, as
  Fluxer's bundled LiveKit gives clients no TURN server by default); Fluxer with its defaults.
- *Footprint.* Conch counts conchd, Caddy and (with voice) the LiveKit container, because
  deploy.md needs all three; Fluxer counts its one container, which holds its own Caddy,
  PostgreSQL, NATS, Meilisearch and LiveKit. dockerd and containerd are reported separately:
  Conch without voice does not need Docker at all, but Docker was installed and running in both
  VMs.
- *Edge.* Both serve TLS from their Caddy's internal authority on the VM's private address
  (Conch `tls internal`; Fluxer does this by itself on a private IP).

### B1: cold start and idle

Five repetitions per variant, each 10 minutes idle with a sample every 10 s (61 samples), the
two variants alternating. Median over repetitions, with min–max. With five repetitions the p95
is the maximum.

| Product, variant | Time to healthy (s) | Idle RSS (MiB) | Idle PSS (MiB) | cgroup memory incl. page cache (MiB) | Anonymous (MiB) | Idle CPU, % of one core | Whole VM used (MiB) |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Conch, no voice (conchd + Caddy) | 0.87 (0.46–7.17) | 74.0 (73.7–74.5) | 74.0 | 88.1 | 17.4 | 0.12 (0.10–0.19) | 420 |
| Conch, with voice (+ LiveKit) | 8.76 (8.68–10.42) | 122.7 (122.5–124.0) | 122.7 | 143.7 | 32.2 | 0.24 (0.22–0.32) | 460 |
| Fluxer, no voice or search | 12.23 (7.70–172.68) | 607.0 (602.5–608.1) | 454.7 | 653.7 | 242.3 | 2.96 (2.27–3.62) | 769 |
| Fluxer, defaults (voice and search) | 12.95 (7.51–15.53) | 698.6 (691.8–706.6) | 540.3 | 754.7 | 274.0 | 3.15 (2.29–3.91) | 802 |

- By component (median PSS): conchd 27–28 MiB, Caddy 46 MiB, LiveKit 48 MiB. dockerd and
  containerd: 130–142 MiB in the Conch VM, 161 MiB in the Fluxer VM.
- Variance: Conch without voice was healthy in under 1 s three times and in 6.5 s and 7.2 s
  twice. Two Fluxer cold starts without voice were slow (81 s and 173 s), because
  `docker compose up -d` itself took 43 s and 53 s to return. Both are kept in the raw data
  ([b1-runs.csv](fluxer-benchmarks/b1/b1-runs.csv)); the cause was not isolated (host load
  is the likely one).
- Against the vendor figure: Fluxer says about 550 MiB idle with voice and search [Vendor,
  operator/requirements]. Observed: 540 MiB PSS, 699 MiB RSS, 755 MiB cgroup memory. The figure
  holds for PSS, which shares library pages, and is low for RSS and cgroup memory.
- Not a pass/fail case. With voice and search, observed idle Fluxer uses about 4.4× Conch's
  PSS, 5.3× its cgroup memory and about 13× its idle CPU. The whole VM uses 1.7× as much.

### B9: ten servers

**Conch, observed.** Ten conchd instances in the Conch VM (127.0.0.1:8101–8110, one synthetic
member and one synthetic poster each, no LiveKit), the packaged desktop app under Xvfb with
its own HOME, private D-Bus bus and gnome-keyring. Signed in to all ten with "Keep me signed in"
(27.6 s for all ten, ten sealed vault entries).

| Measure | Result |
| --- | --- |
| Restore after app restart, five restarts | 10 of 10 servers signed in without a password, in every restart |
| First window after restart | 670–752 ms |
| Visit all ten after restart (ten switches) | 12.98–13.20 s |
| Switch latency (click to the channel shown and "Connected"), 20 switches | median 1,230 ms, p95 1,315 ms (range 1,170–1,341) |
| Cross-server leak (each server's channel searched for the other nine servers' marker) | none: each server showed its own marker and no other |

The first harness version found that a switch can fail to replace the window within 30 s
(seen once, on a switch to server 0 after the switch rounds). The final run allows one retry
and records it: `switch_retries` = `[0]`, one retry over the whole run.

**Not run, Conch:** *a mention on an inactive server notifies exactly once.* The harness
enabled desktop notifications (Mentions and DMs) on all ten servers and ran a capture-only
`org.freedesktop.Notifications` service on the private bus. It then tried to hide the window by
unmapping it under Xvfb, because Conch shows a native notification only while the document is
hidden. The page stayed `visible`, so even the control mention on the active server produced
no notification (0 Notify calls in total). The inactive-server result therefore says nothing,
and no number is given. What was observed: the desktop renders only the active server, so by
design (#2727) inactive servers have no renderer to raise a notification.

**Not run, Fluxer: all of B9.** Ten Fluxer instances, configured per
operator/multiple-instances (proxy edge mode, each on its own loopback port, voice and search
off), did start and report healthy. They then left 263–305 MiB of the 4 GiB VM available, at
294–364 MiB per instance and with the kernel's memory pressure rising
([fluxer-ten-instances-memory.txt](fluxer-benchmarks/b9b10/fluxer-ten-instances-memory.txt)).
That is not enough for the desktop app with ten accounts. Fluxer's own minimum is 2 GB per
instance [Vendor], so ten instances need far more than the approved VM. A Fluxer B9 needs a
larger host or instances spread over hosts, which is an owner decision. Fluxer's ten-server
restore, switch latency, notifications and leak were not measured.

### B10: keyring outage

Pass rule (Appendix A): no saved sign-in is deleted. Four scenarios, each ending with a
relaunch on a healthy keyring: keyring **locked at start** (gnome-keyring restarted locked
before launch), Secret Service **absent at start** (stopped), **locked mid-session**, and
Secret Service **restarted mid-session** (stopped, then started again unlocked). Five
repetitions per product. Everything ran inside the VMs, against each VM's own throwaway
gnome-keyring on a private bus. The host's keyring and session bus were never used.

| Product | Saved sign-ins | Result, 4 scenarios × 5 repetitions | During the outage |
| --- | --- | --- | --- |
| Conch (packaged desktop, 10 servers) | 10 sealed vault entries | **Pass 20/20**: 10 vault entries before, during and after; all 10 servers restored without a password after every relaunch | Locked or absent at start: the active server shows "Conch couldn't restore your saved sign-in. Quit Conch, unlock your keyring, and reopen Conch." and keeps the entries. Mid-session, 3 server switches during the outage still worked |
| Fluxer (desktop 2026.1213.22759, 1 instance) | 1 account row in `desktop-app-store.sqlite3` | **Pass 20/20**: the account row stays and the relaunch opens signed in | Stayed signed in in every scenario, including with the keyring locked or absent at launch |

- The #2990 class (a saved sign-in deleted during an outage) did not occur on either side.
- Fluxer staying signed in with no usable keyring means its sign-in does not depend on the
  keyring. The account store's contents were not read, so whether its tokens are encrypted at
  rest is still **not verified**.
- Not equal: Conch had ten saved sign-ins and Fluxer one, because only one Fluxer instance fits
  (B9). Mid-session, Conch switched servers during the outage, which Fluxer with one account
  could not do. Fluxer's first account was made in its setup wizard through a plain Electron
  44.10.0 window: the wizard has to run in a browser, and the API refuses scripted sign-up
  (`CAPTCHA_REQUIRED`).

### What this run does not show

- One host, under contention from other work. No result is a capacity figure, and none
  generalises across hardware.
- No load: B1 is idle with no users connected (Conch had the operator that
  `bootstrap-operator` makes; Fluxer had its setup token pending). B2 to B8, B11 and B12 were
  not run.
- Conch was a build from `main` stamped for the benchmark, not a tagged release. Fluxer was the
  release image plus the latest stable desktop.
- Fluxer's desktop needs `libpipewire-0.3-0t64`, which the tarball does not bring. Without it
  the app hangs at start. It was installed in the Fluxer VM only.

### Cleanup (run 1)

Cleanup ran on 2026-12-17 at about 05:15 UTC. Both VMs were destroyed and undefined with
`--remove-all-storage`, and the `bench3013-disks` storage pool that virt-install made was
removed. The cloud image, the Fluxer downloads, the SSH key, the synthetic credentials and
every process the run started (the build, the samplers and the in-VM servers, apps, buses and
keyrings) are gone. No `bench3013-*` network was created. No other VM was started, stopped or
inspected. Final `virsh -c qemu:///session list --all`:

```text
 Id   Name               State
-----------------------------------
 99   clipper-0b         running
 -    commander-plasma   shut off
```

## Appendix A: benchmark procedure

Status: B1, B9 and B10 were run once (run 1, 2026-12-17); see [Results (run 1)](#results-run-1). Every other result is **not run**. Fixtures and scripts are deferred until this
procedure is reviewed (issue #3013, Files). Coordinate with #3016 so all competitor studies share
the same hosts, workload and repetitions.

### Rules

- Disposable local VMs or explicitly approved isolated hosts only. No production server, no
  fluxer.com load, no Conch production or staging instance.
- Synthetic test users only, created per run and deleted at cleanup. No real accounts.
- Equal settings: same host, kernel, storage, network, codec, resolution, frame rate and
  bitrate cap on both sides. Fluxer runs with self-host defaults (premium limits on); Conch with
  the matching quality setting.
- Record advertised maximum and observed value separately. Label every result physical or
  emulated; a simulator or emulator result never stands in for a device.
- At least five repetitions per case (ten for latency); report median and p95 with raw data.
- Keep raw measurements and sanitised logs (no tokens, IPs or hostnames) under the run's
  evidence folder once a location is approved.

### Pins

| Item | Value to record |
| --- | --- |
| Fluxer | Release tag (`fluxer-release@YYYY.MMDD.HHMMSS`) and image digest; desktop and mobile build numbers |
| Conch | Release tag and commit; desktop and Android build |
| LiveKit | Image digest on each side (both bundle LiveKit today) |
| Host | 2 vCPU / 4 GB RAM / 40 GB SSD, same hypervisor, Ubuntu 24.04, kernel version |
| Clients | Pop!_OS 24.04 COSMIC Wayland; Fedora KDE Plasma Wayland; Windows 11; Chrome and Firefox (PWA); Android physical devices; iOS through testers |
| Network | Local bridge; netem profiles: clean, 50 ms RTT, 1 % loss, 3 % loss with 30 ms jitter |
| Tools | `pidstat`, `smem` or cgroup `memory.current`, `iostat`, `nftables` counters, `tc netem`, WebRTC `getStats`, LiveKit metrics, `perf` for encode, `adb dumpsys batterystats` |

### Cases

| ID | Case | Metric | Method | Comparison rule | Result |
| --- | --- | --- | --- | --- | --- |
| B1 | Cold start and idle | Time to healthy; RSS and CPU at idle, with and without voice and search | Fresh install, start, wait for health check, sample 10 min | Report both; no pass/fail | [run 1](#results-run-1) |
| B2 | Chat load | RSS, CPU, p50/p95 send-to-receive latency, disk growth | 50 synthetic users, 10 msg/s for 15 min over the public API | Latency p95 under 250 ms on the clean profile | not run |
| B3 | Disk and egress | Bytes on disk and bytes out per hour for B2 and B5 | `du`, nftables counters | Report only | not run |
| B4 | Restart and upgrade | Downtime for restart and for one supported upgrade; data intact | Timed restart; upgrade previous to current release | Report downtime; any data loss fails | not run |
| B5 | Concurrent voice | Server CPU/RSS, jitter, loss, round-trip with 10 and 25 speakers | Headless clients with synthetic audio | Report; same codec and bitrate | not run |
| B6 | Recovery | Time to audio after 5 s network cut and after server restart | netem blackhole; restart | Report median and p95 | not run |
| B7 | Screen share | Observed resolution, fps, bitrate, audio present; encoder CPU/GPU on sender | 1080p60 and 4K60 game-like clip; VA-API, NVENC and software | Observed vs advertised listed side by side | not run |
| B8 | Linux PTT and share audio | Key press to transmit latency; works with another app focused; share audio captured | COSMIC and KDE Plasma Wayland, keyboard key and mouse button, physical person present | Pass if transmit starts within 150 ms and stops on release in 20 of 20 trials | not run |
| B9 | Ten servers | Time to restore all ten sessions after app restart; switch latency; notification arrives from an inactive server; no cross-server leak | Ten local instances per product, one synthetic user each | Pass if all ten restore without re-sign-in and every mention notifies once, from the right server | [run 1](#results-run-1) |
| B10 | Keyring outage | Behaviour when the keyring is locked or unavailable at start and mid-session | Lock and restart the Secret Service; relaunch | Pass if no saved sign-in is deleted (Conch #2990 class) | [run 1](#results-run-1) |
| B11 | Desktop client | Startup time, RSS after 10 min idle, input-to-paint for channel switch | Same machine, ten-server profile | Report | not run |
| B12 | Android lifecycle | Battery per hour in background, notification delay, reconnect after lock, mic released on lock | Physical phones, with and without Google services | Report; any transmit while locked fails | not run |

### Cleanup and cost

Destroy both VMs and their volumes, delete synthetic users and any push registrations, remove
local client profiles, and record that cleanup ran. Cost is host time only on local VMs; an
approved cloud host would be two small droplets for under a day per run, to be confirmed with
Nick before provisioning.

### Limitations

Fluxer's hosted service, its push relay and its unreleased media stack cannot be measured
here. A self-hosted Fluxer is not fluxer.com. Results on one machine of each kind do not
generalise across hardware.
