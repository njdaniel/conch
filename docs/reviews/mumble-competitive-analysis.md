# Mumble competitive analysis

Desk research completed 2026-12-17 for [#2144][i2144]. Parent research is [#2141][i2141] and
the cross-product synthesis is [#3016][i3016]. The cases in [Appendix A](#appendix-a-benchmark-procedure)
use the same numbering as the [Fluxer report][fluxer]. **No benchmark or client observation
was performed.** All recommendations are proposals for owner review. Alpha.33 voice, push-to-talk
(PTT) and streaming reliability takes precedence. [Reliability gate #2641][i2641]

## Evidence labels and source pins

- **Documented (D)** means a statement in first-party documentation, a release note, an issue
  or inspectable source. **D, source** denotes static inspection of the named revision.
  **D, provider** is a third-party operator's statement about its own product. Confidence is
  high for artefact identity and for a clearly scoped code path, and conditional for advertised
  behaviour, packaging, settings and platform coverage.
- **Observed (O)** means behaviour or a measurement from a run conducted for this report.
  There are no O entries. Prior project tests, where mentioned, are D with their original scope.
- **Inferred (I)** means an explicit assessment derived from the linked evidence. Confidence is
  conditional on the stated assumptions. **Unknown (U)** identifies an unresolved question.
  **Unsupported** is scoped to the named product and release with affirmative evidence.
  **N/A** means a benchmark does not apply to that product, platform or configuration.
- **Shipped** includes released alpha features in the Conch column. **Partial** covers limited
  client, rollout or preview support. **Planned** includes publicly tracked proposals and
  design work. Main and RC features require a release before they count as shipped stable.

All linked primary sources were read on **2026-12-17**, including those referenced by short
labels throughout the report. Publication dates and pins below describe the artefacts.
Unversioned docs and issue pages are dated snapshots. Pinned source links take precedence
for implementation details when documentation spans multiple versions.

| Source | Pin and scope |
| --- | --- |
| Mumble upstream stable | **1.5.939** announced 2026-10-09. GitHub release posted 2026-10-11, tag `v1.5.939` at `dfbac8d3d9c967003e74b4ffc5610f7d45e8f666`. Main reference for Windows, Linux builds and server code. Distribution and container package versions must be checked separately. [Downloads][m-download] · [Announcement][m-stable] · [Release][m-release] · [Source][m-tree] |
| Mumble macOS stable binaries | **1.5.901** x64, tag `v1.5.901` at `b26165ed56a08566daf3e1a6eb80df081284b4d9`. Official downloads retain these builds for the 1.5 series. [Downloads][m-download] · [Release][m-mac] |
| Mumble preview | **1.6.1001 RC2**, announced 2026-10-23. GitHub prerelease tag `v1.6.0-alpha2` at `afc8cbbb97c882bb4d92388c788c149c16999732`. Reference only for separately cited RC changes. [Announcement][m-rc] · [Tag][m-rc-tag] |
| Mumble documentation and operations | Upstream user, administrator and developer documentation, release/security pages and upstream container repo. For deployment defaults, use the pinned 1.5.939 sample and compiled configuration. [Docs][m-docs] · [Security][m-sec] · [Container][m-docker] · [Config][m-ini] · [Compiled defaults][m-meta] |
| Mumble-compatible clients | Mumla **3.7.3** at `c179d8ff5a38e8e758cb84011e3845764b6f6976`, MumbleWay **1.3.0**, build **194**, at `e866054f3661e93789a40bef87eaba28cef5ea7c`, official legacy iOS **1.3.1**, Comble public TestFlight (build U), independent mumble-web (deployment version U) and Mumcord **0.14.0** at `08e1e25e35c3c8e83d240ec06a1bcc4c6df85a02`. [Mumla tags][m-mumla-tag] · [MumbleWay release][m-way-tag] · [Legacy iOS][m-ios] · [Comble][m-comble] · [mumble-web][m-web] · [Mumcord release][m-mumcord-tag] |
| Conch Core released | **v0.1.0-alpha.32** at `b1084dd62eb6c313dce1e4c532741e3020c17473`. Changelog dated 2026-12-15, with GitHub publication on 2026-12-16 UTC. Client availability varies by platform. [Published releases][c-releases] · [Release][c-release] · [Changelog][c-change] · [README at tag][c-readme] |
| Conch Core source and plans | Snapshot `7fff976c6960b3e2b3bc42fa008912adf1012312`, dated 2026-12-17. ADRs, designs and issue scope indicate intent. [Snapshot][c-main] · [Roadmap][c-roadmap] · [ADRs][c-adrs] · [Designs][c-designs] |
| Conch Cloud | Planned optional service in Conch's public product direction. The Core draft references Cloud #54, #60, #78 and #79. This review could verify that cross-reference, while Cloud issue bodies, a released service, pricing, SLA and deployment sizing remain U here. [Public direction][c-cloud] · [Cloud cross-reference in ADR-024 draft][c-024] |

### Licence and reuse

**D.** Mumble's core carries the BSD three-clause terms in its stable licence. Source
redistribution retains the copyright, conditions and disclaimer. Binary redistribution
reproduces them in the documentation or other accompanying materials. Names of the project
and contributors cannot be used for endorsement without permission. Third-party components
carry separate terms. Qt, Opus, SpeexDSP, ReNameNoise and Ice have their own upstream notices,
and actual linkage and packaging vary by build. Mobile,
web and other companion projects have distinct licences. Conch Core publishes under GNU AGPL
v3. Review the exact files, dependency versions, linkage, attribution, distribution obligations
and trademarks with Nick before any reuse proposal advances. This report contains no copied
implementation, assets or UI. [Mumble licence at pin][m-lic] · [Submodule declarations][m-modules] ·
[Client build][m-client] · [Server build][m-server] · [Conch licence][c-license]

## Executive summary

1. **Mumble is a released voice specialist.** Its desktop client has PTT, configurable
   voice activation, hierarchical channels, whispers, priority speech, an overlay and
   positional audio. Its stable server integrates voice forwarding and access control.
   Publishing continues, with a stable patch and a separately labelled 1.6 candidate in
   October 2026. **I.** It is a good reference for call setup, directional cues and
   audio-only operating cost. Relative latency, resource use and capacity remain U.
   [Features][m-features] · [Stable patch][m-stable] · [RC2][m-rc] · [Audio settings][m-audio]
2. **Spatial rendering and audience control are distinct.** A matched positional
   context allows clients to adjust direction and distance when rendering already-routed
   speech. Channel, link, listen and whisper rules determine delivery on the server.
   **I.** The strongest near-term lesson is to make transmit target, receive-only state
   and actual transmission visible and testable. Conch V5's layered nets provide an
   existing home for that work. [Positional docs][m-pos] · [Protocol][m-proto] ·
   [Server voice path][m-route] · [Conch nets design][c-nets]
3. **Conch has a broader collaboration case today.** Its released browser serves channels,
   threads, persistent local DMs, attachments and search. LiveKit adds voice, camera and
   screen sharing where supported, and governed MCP agents participate using scoped
   identities with approvals and audit. Android and native desktop remain previews.
   Mumble stable relays live text to addressed users or channels, and upstream screen
   sharing is at the protocol proposal stage. Independent clients and providers can add
   capabilities to their own deployments. [Conch alpha README][c-readme] ·
   [Mumble text relay][m-messages] · [Upstream screen-sharing PR][m-share-pr] · [Mumcord][m-mumcord]
4. **Both trust the operator.** Mumble's TLS control channel and encrypted UDP voice
   terminate at its server. Conch enforces audiences and delegates media transport to
   LiveKit, with operator trust and no product E2EE guarantee. Mumble's certificate
   identity and favourites illustrate durable return to an independent server.
   **I.** They do not establish that a shared Conch identity, persistent operator
   access or federation should change. [Mumble certificates][m-cert] ·
   [Mumble voice forwarding][m-route] · [Conch trust and access][c-readme] ·
   [Conch sign-in epic #2257][i2257]
5. **Benchmark before drawing performance or Cloud conclusions.** **I.** A smaller
   process graph makes Mumble a credible audio-only baseline, but a server footprint
   comparison must include Conch's LiveKit process for voice and separate out Conch-only
   features. Use matched workload, real-device audio, negative audience controls and
   ten independent server profiles. The comparative results and Cloud economics remain U.
   [Mumble config][m-ini] · [Conch deployment][c-deploy] · [Fluxer protocol][fluxer]

## Workstream 1 · Repository teardown

### Architecture and trust boundaries

| Area | Mumble stable at the source pin (D, source unless noted) | Conch released architecture and design |
| --- | --- | --- |
| Processes and UI | C++/CMake desktop client with Qt 5 Widgets and platform-specific audio, overlay and shortcut backends. C++ Murmur (`mumble-server`) runs headless, with one process able to host logical servers. The desktop platforms share the Qt client. The listed phone and browser alternatives use their own code and release cycles. [Client build][m-client] · [Server build][m-server] · [Server configuration][m-ini] · [Downloads][m-download] | Go `conchd` with a Go CLI/TUI, bundled React/TypeScript web UI, Electron shell and native Rust helper. Android APK preview is a separate client surface. React sharing across web, desktop, Android and iOS is tracked by #3003. [README at tag][c-readme] · [Client ADR][c-007] · [#3003][i3003] |
| Data and administration | Default SQLite via Qt SQL. Stable code and sample configuration also provide for MySQL and PostgreSQL with corresponding Qt SQL drivers. The database persists server configuration, channels, registrations, groups/ACLs and bans. Ice is an optional build component with a separate admin plane. CVP is a limited channel-viewer interface. The upstream 1.6 RC introduces a new database layer/schema and a migration path, so pin and back up before upgrade. [ServerDB][m-db] · [Server build][m-server] · [Config][m-ini] · [Scripting][m-scripting] · [1.6 RC1][m-rc1] | Embedded SQLite in WAL mode is the sole required Core datastore. REST/WebSocket and MCP use the same authorization core and schema. Optional LiveKit, ntfy and Litestream provide media, notifications and backup tooling. One community per instance today. ADR-024 / #3017 explores an optional multi-community instance under owner review. [Core ADR][c-002] · [MCP ADR][c-001] · [Manual][c-manual] · [ADR-024 draft][c-024] · [#3017][i3017] |
| Control and media | Framed Protobuf messages on TLS/TCP for session, auth, roster, ACLs and chat. Voice primarily uses encrypted UDP. UDP payloads have a TCP tunnel path on the control connection, including when UDP is unavailable or TCP is forced. Server checks state and permissions, unwraps the sender packet, chooses recipients and sends encrypted data to each recipient. Stable supports version-dependent voice packet formats, with Protobuf UDP messages for newer peers and legacy framing for older peers. [Control schema][m-proto] · [UDP schema][m-udp] · [Connection client][m-connect] · [Server forwarding][m-route] | REST/WS for state and signaling with `conchd`, short-lived media grants from `conchd`, and LiveKit/WebRTC transport and signaling for voice, camera and screen share. The native voice helper uses the public control plane and the LiveKit SDK. With media disabled, Core still serves messaging, agents, approvals and audit. [Voice ADR][c-004] · [Voice control design][c-control] · [Native client ADR][c-006] · [Conch deployment][c-deploy] |
| Identity and authorization | Username, server admission password where configured, certificate identity and server registration. An external Ice authenticator can integrate an existing user database. Channel ACLs support inherited rules, named/implicit groups, access tokens and separate enter, speak, whisper and administrative privileges. Server cert trust and client identity are separate. [Certificate docs][m-cert] · [ACL docs][m-acl] · [Config][m-ini] · [Authentication and messages][m-messages] · [Ice scripting][m-scripting] | Server-local human accounts, invitations, recovery, role/permission checks and separate agent principals. Media grants follow server-side policy. Server determines message recipients at send time and controls each read path. Permissions V2 and persistent sign-in are tracked separately. [README at tag][c-readme] · [Nets ADR][c-005] · [Permissions V2 #2265][i2265] · [Sign-in #2257][i2257] |
| Encryption and data exposure | UDP crypto uses per-connection AES-128 OCB2 state. TLS carries control and tunneled traffic. The server has the keys needed to read and forward traffic. Self-generated server certificates and operator-configured certificates are supported. Site privacy policy distinguishes connecting to a server from interacting with Mumble project services. [Crypt setup and relay][m-route] · [OCB2 implementation][m-crypt] · [Config][m-ini] · [Privacy][m-privacy] | HTTPS for public app/API and WebRTC media via LiveKit. The operator is trusted with stored messages, including DMs, and can alter audit records. Conch documents no E2EE. Managed hosting would move the operator boundary and requires an explicit privacy/support policy. [Conch trust at tag][c-readme] · [Deployment][c-deploy] · [Cloud direction][c-cloud] |
| Extension surfaces | Stable Ice scripting can administer users and servers and attach authenticators. The client plugin API exposes lifecycle, feature/permission and audio/positional hooks. Shared-memory Link offers a separate documented path for game-supplied pose. Mumble documentation describes gRPC as incomplete/unreleased. [Ice scripting][m-scripting] · [Plugin API][m-plugin] · [Link protocol][m-link] | REST/WS for clients and MCP for governed agent principals, with explicit capabilities, delegation and approvals. The optional reference adapter is released. The separate LLM bot worker and opt-in voice phases are design work in #2915 and ADR-023. [Conch MCP ADR][c-001] · [Alpha changelog][c-change] · [ADR-023][c-023] · [#2915][i2915] |

**D, source.** The stable shared build uses Qt 5 Core/Network and OpenSSL, with
Protobuf control/UDP types. The desktop target requires Opus and SpeexDSP and can
build SpeexDSP and optional ReNameNoise from bundled sources or link system builds.
The server needs Qt SQL. Its Ice build option defaults on and checks for Ice 3 or
later. Exact linked dependency versions for distribution and installer builds are
U here. Record these from the selected artefact's package manifest or build metadata
before comparing footprints or codec behaviour. [Common build][m-common] ·
[Client build][m-client] · [Server build][m-server] · [Submodules][m-modules]

**I. Scale and operating costs.** Murmur saves server-side decode and mixing work by
relaying compressed audio, and its standard SQLite deployment avoids a separate database.
Egress still grows with active senders and authorized receivers. If all `N` members talk
to all the others, forwarding work scales with approximately `N × (N−1)` deliveries per
packet interval, before tunnel, framing and encryption overhead. Client cost grows with
the number of streams decoded and mixed. Virtual servers share a process and failure
boundary. Conch's comparable voice deployment has two server processes and a different
responsibility split, with additional work when it serves video or long-lived chat.
Measure both voice-only and full supported deployments. The configured user cap and
anecdotal large sessions convey no tested hardware sizing or safe concurrency envelope.
[Server forwarding][m-route] · [Playback][m-play] · [Server config][m-ini] ·
[Conch deployment and recovery][c-deploy] · [Mumble project use cases][m-home]

### Native real-time audio

- **Capture and packetization (D, source).** Stable capture resamples into a 48 kHz
  processing path with 10 ms frames and mono Opus CBR, then aggregates frames according to the audio
  settings and bandwidth constraints. It supports PTT, continuous transmission and
  voice activation with amplitude or signal-to-noise threshold controls. Speech
  detection has start/stop thresholds and a hold period. Restricted-low-delay Opus
  selection requires the low-delay option and an encoder rate of at least 64 kb/s in
  this implementation. The encoder and limit logic are separate from optional audio
  processing and device buffering. Lower
  packet duration reduces wait to assemble frames at the cost of packet overhead.
  **I.** Key-down-to-first-audible and speech-onset-to-audible are different metrics.
  [Audio input][m-input] · [Audio settings][m-audio] · [Server bandwidth config][m-ini]
- **Noise and device path (D, source).** SpeexDSP supports resampling and audio
  processing. Noise suppression choices include Speex and builds with ReNameNoise
  (RNNoise in settings). Echo cancellation depends on backend and supported reference
  capture. Native backends and settings select devices. The stable release history
  includes backend-specific device fixes. **U.** Switch recovery, real noise rejection,
  quality under overlapping talk and CPU cost on current drivers. [Client build][m-client] ·
  [Audio input][m-input] · [Audio settings][m-audio] · [1.5.857 release][m-857]
- **Receive, jitter and mixing (D, source).** Each talker has a Speex jitter buffer and
  Opus decoder in the receiving client. Delay adjusts during quiet sections, and the
  loss branch asks Opus to conceal gaps with null-input decoding and FEC disabled for
  that decode call. Priority speech can attenuate ordinary speech, with whispers exempt
  in that mix rule. Configured output delay,
  buffering, jitter and device periods all affect end-to-end latency. TCP fallback
  preserves a path through restrictive networks. **I.** Its ordered delivery can extend
  interruption after loss, so measure UDP and forced TCP in separate strata. Static
  inspection provides no measured amount of delay, loss tolerance or recovery time.
  [Receive path][m-speech] · [Mixer][m-play] · [Connection][m-connect]
- **Whisper, priority and hierarchy (D, source).** The client configures voice targets
  for sessions or channels, optionally by group, children or linked channels. The server
  evaluates permissions before forwarding. Channel listeners can monitor another
  channel under policy. Priority Speaker affects the mix, and ACLs control who can
  grant it. This supports operational groups with different send and listen scopes.
  **I.** A local level or position control cannot substitute for a server decision to
  withhold audio. Conch V5 instead specifies overlapping nets within a channel, each
  with a visible transmit target, and plans ducking and stereo placement. Desktop
  previews and text audiences alone do not establish that the V5 scenario is shipped.
  [Voice target schema][m-proto] · [Routing][m-route] · [ACLs][m-acl] ·
  [Mixer][m-play] · [Conch nets and whispers][c-nets] · [Roadmap V5][c-roadmap]
- **Hotkeys (D).** Global input handling is platform-specific. On Wayland the upstream
  documentation describes compositor forwarding and a KDE legacy-X11 option, and the
  pin defaults Wayland shortcuts off. Neither the doc nor source proves a working
  press/release path across current COSMIC and KDE sessions or packages. **U.** Compare
  ordinary keyboard and mouse-button binds with a game focused, including recovery when
  focus or devices change. [Global shortcuts][m-keys] · [Stable settings defaults][m-settings] ·
  [Conch Linux PTT][c-linux] · [#2659][i2659]

### Positional audio, plugin and privacy model

**D.** A game integration may publish avatar and camera position/orientation through
Mumble Link's shared-memory interface. Mumble also has plug-ins for selected games and a
manual-position plug-in that can supply an arbitrary position, orientation, identity and
context without a running game. The protocol carries context and identity as plugin state,
and positional coordinates travel with voice. The server uses matching context to gate
the positional representation for otherwise eligible recipients. Clients compute
relative direction and distance, and their local mixer derives per-speaker gain. The
manual plug-in documents an ordinary non-positional fallback when context does not match.
A position at the origin can be treated as absent, so fixtures should choose nonzero
coordinates. [Developer positional docs][m-dev-pos] · [Link][m-link] · [Manual plug-in][m-manual-pos] ·
[Protocol][m-proto] · [UDP schema][m-udp] · [Voice relay][m-route] · [Mixer][m-play]

**I.** This is useful for co-located avatars and direction-sensitive gameplay. Context
separation, attenuation and ordinary panning are presentation choices. They are
insufficient to prove privacy, precise localisation on all output devices, binaural HRTF
rendering, or an entitlement to hear a stream. Position and identity data add a disclosure
boundary and collection risk for operators and plugins. Use synthetic pose and check
whether out-of-context or disabled clients receive any positional cue. Keep independent
ACL-denial tests. Conch's per-net stereo proposal is a separate radio-style design, and
its nets design explicitly puts in-world 3D audio out of scope. [Manual plug-in][m-manual-pos] ·
[Mumble plugin API][m-plugin] · [Mixer][m-play] · [Conch nets design][c-nets]

**I.** Compare the products on clearly visible target, transmission cues, independently
enforced audiences, and behaviour when a game occupies the input focus. Those design
patterns can be evaluated inside Conch's existing Rust, WebRTC and authorization stack.
Integration cost for a new game, CPU overhead, directional accuracy, platform parity,
and game/overlay compatibility outside the versioned docs are U. [Mumble audio settings][m-audio] ·
[Mumble shortcut docs][m-keys] · [Overlay docs][m-overlay] · [Conch Rust design][c-voice] ·
[Conch reliability gate #2641][i2641]

## Workstream 2 · Product matrix

Release status is scoped to the column. Mumble-compatible forks, gateways and provider
features have their own deployment and trust boundary. The Conch main column names selected
unreleased changes at the pinned snapshot and explicitly identifies plans. An issue link
shows scope or design intent. **U** means capability or parity is unknown.

| Area | Mumble stable and ecosystem (D) | Conch Core alpha.32 (D) | Conch main, preview or roadmap (D) |
| --- | --- | --- | --- |
| Join, invite and discover | **Shipped.** Desktop audio wizard, manual address, favourites, public server list and `mumble://` links into servers/channels. Operator controls admission and directory registration. [Features][m-features] · [URL scheme][m-url] · [Config][m-ini] | **Shipped.** Join a known server or use an invite in its browser UI, including channel invites. Open/restricted defaults configure what members can do. [README][c-readme] · [Changelog][c-change] | **Planned.** Onboarding and permission UX through [#702][i702] and [#2265][i2265]. Public discovery scope U. |
| Text, DMs, threads, search, files | **Partial.** Live user-session DMs and channel/tree messages, text with bounded inline images subject to policy. **Unsupported upstream** for persistent conversation replay, threaded history, searchable server chat history and general attachment workflows in the stable relay model. Persistent text is an upstream feature request. Operator logs/extensions and client-side logging are separate. [Text schema][m-proto] · [Text relay][m-messages] · [Config][m-ini] · [History request][m-history] | **Shipped.** Durable channels, threads, search, reactions, attachments, local human-to-human DMs with files. Named net or explicit whisper audiences within a channel. [README][c-readme] · [DM design][c-dm] · [Nets ADR][c-005] | DM/call follow-through in [#2013][i2013]. Multi-community addressing and isolation are **planned proposals**. [ADR-024 draft][c-024] |
| Channels, permissions and moderation | **Shipped.** Hierarchical channels and links, ACL inheritance, implicit and named groups, per-channel enter/speak/listen/whisper/link and mute/deafen/move, with root-level registration/kick/ban controls. Server caps and logged admin activity depend on configuration. [ACL guide][m-acl] · [Permission definitions][m-acl-h] · [Config][m-ini] | **Shipped.** Local roles, configurable member permissions, channel membership, moderation and audit. Approvals and scoped agent permissions are separate from human role settings. [Manual][c-manual] · [README][c-readme] | **Planned.** V2 policy evaluation/preview and inherited-versus-overridden visibility. Existing design already evaluated Mumble ACL ordering and temporary-channel grants. [#2265][i2265] · [Existing competitor review][c-perm] · [#2551][i2551] |
| Voice and PTT | **Shipped.** Opus, PTT, VAD, continuous mode, whisper hotkeys, priority speech, listening, device wizard, audio cues and game overlay. Global access is package/OS/compositor-dependent. [Audio settings][m-audio] · [Shortcuts][m-keys] · [Routing][m-route] · [Overlay][m-overlay] | **Shipped** browser channel voice and one-to-one calls with LiveKit, with in-app talk controls. **Partial** desktop native voice/PTT previews. COSMIC XWayland has one prior documented validation. [README][c-readme] · [Linux support][c-linux] · [Windows report][c-win] | Physical press/release and streaming acceptance through [#2641][i2641], [#1603][i1603], [#2659][i2659], [#2638][i2638], [#2639][i2639] and [#777][i777]. |
| Tactical nets and positional audio | **Shipped.** Channel links, listeners, user/channel/group whispers and priority provide overlapping flows. Game or synthetic pose plus context drives directional playback. [Routing][m-route] · [Positional docs][m-pos] · [Manual plug-in][m-manual-pos] | **Shipped** audience-scoped text nets/whispers. **Partial** tactical experience with channel voice and local calls. Stored personal mute/volume settings are CLI/API only at the tag. [README][c-readme] · [Changelog][c-change] | V5 layered voice, receive-only monitoring, audio whisper, ducking and stereo placement **planned**. The design excludes in-world 3D audio. Client playback of saved preferences is follow-through on [#2630][i2630]. [Nets design][c-nets] · [V5 roadmap][c-roadmap] |
| Webcam, screen sharing, audio share | **Unsupported upstream stable** for video, screen broadcast and playback audio bundled with a screen share. The overlay and multi-channel audio recording serve different tasks. Upstream #7429 is **in development** protocol work. Mumcord 0.14.0 and Mumble.com's separate client/provider stack advertise their own screen/camera/share capabilities. [Overlay][m-overlay] · [Upstream project][m-home] · [#7429][m-share-pr] · [Mumcord][m-mumcord] · [Mumble.com][m-com-product] | **Shipped where supported** with optional LiveKit. 15–60 fps and up to 4K source options are requested settings. UI exposes received quality. **Partial** Linux share sound by default, with documented source-selection and echo caveats. Windows preview watches only. [README][c-readme] · [Changelog][c-change] · [Linux sound diagnostics][c-linux-sound] · [Windows report][c-win] | Keep capture success, rendered quality and safe audio paths under [#2641][i2641], [#2639][i2639], [#1614][i1614] and [#1999][i1999]. |
| Linux, Windows, macOS | **Shipped.** Distro Linux packages and community Flatpak, upstream Windows x64, stable macOS x64 **1.5.901**. **Preview** macOS arm64 upstream in RC2, unsigned/unnotarized. [Downloads][m-download] · [RC2][m-rc] | **Partial.** Linux x86-64 .deb and unsigned Windows x64 native previews. macOS ARM64 desktop is CI-only validation. Browser is generally available at the server. [Platforms at tag][c-readme] | Version decoupling [#2147][i2147], real-path acceptance [#1603][i1603], signed/validated updates [#2895][i2895]. macOS release timing U. |
| Browser and mobile | **Partial ecosystem coverage.** Independent mumble-web requires a compatible gateway and has its own limitations. Mumla and MumbleWay provide independently maintained Android options, MumbleWay lists iOS, Comble is TestFlight, and upstream lists its own iOS 1.3.1 as unmaintained. Mumla seeks a maintainer. [Downloads][m-download] · [Web gateway][m-web] · [Mumla][m-mumla] · [MumbleWay][m-way] · [Comble][m-comble] · [Legacy iOS][m-ios] | **Shipped** browser including phone layouts, with foreground voice constraints. **Partial** signed Android sideload for channel voice/camera, browser for chat. Native iOS is simulator-only validation. [Tag README][c-readme] · [Android preview][c-android] · [iOS capabilities][c-ios] | Android store readiness [#2755][i2755], shared React UI [#3003][i3003] and native iOS integration [#3011][i3011] **planned**. |
| Background, lock and notifications | **Partial.** Desktop event log, tray notifications and TTS depend on client preferences/OS. Mumla documents reconnection and Bluetooth, and MumbleWay release notes describe iOS interruption recovery. Lock-time transmit, background receives, wake delivery, phone battery and profile isolation are **U** per build and OS. [Desktop log][m-log] · [Mumla developer listing][m-mumla-store] · [MumbleWay release][m-way-tag] | **Shipped** per-channel/DM settings and missed-call notifications. **Partial** Android off-by-default UnifiedPush with distributor and configured server Web Push. Phone browser mutes on hide and releases a held private-call talk key. [Changelog][c-change] · [Android guide][c-android] | Inactive profile badges/polling [#2727][i2727], background safety and OS acceptance [#2755][i2755]. |
| Accessibility | **Shipped** keyboard operation, optional TTS and accessibility roles/readout work in the 1.5 line. Assistive technology parity and current defects **U**. [Accessibility design][m-access] · [1.5.634 notes][m-634] · [Client build][m-client] | **Shipped** F6 region navigation, shortcut sheet, labelled states and documented screen-reader cues including transmit state. Device/reader coverage remains **partial**. [Changelog][c-change] | Validate alongside shared UI [#3003][i3003] and mobile production readiness [#2755][i2755]. |
| Kept auth, MFA and passkeys | **Shipped** client certificate identity, export/import, local registration, configurable password and access token controls, and optional external Ice auth. Integrated desktop passkeys/MFA **U**. An external authenticator has its own factor policy. [Certificates][m-cert] · [Config][m-ini] · [Scripting][m-scripting] | **Shipped** local password sign-in and recovery, operator TOTP, plus opt-in kept operator sign-in and fresh proof for approvals under alpha.32's policy. Android member sign-in for push is protected by Keystore. Android operator client opt-in remains **partial** at tag. [Manual][c-manual] · [Changelog][c-change] | Unreleased snapshot includes profile/credential lifecycle fixes, including quit and role promotion. Optional MFA, browser/PWA step-up and optional OIDC are **planned** separately. Passkey delivery **U**. [#3046][p3046] · [#3049][p3049] · [#2257][i2257] · [#2989][i2989] · [#2888][i2888] · [#24][i24] |
| Independent servers and accounts | **Shipped** saved favourites, remembered connection state and sequential switching. One active server handler per desktop process. **Partial** simultaneous access by separate instances/configurations, with per-favourite native cert selection closed as unplanned. One shared client identity and distinct registrations are possible. Unified per-profile alert/identity isolation **U** across companion clients. [Client startup][m-main] · [Window][m-window] · [Client storage][m-storage] · [Identity request][m-cert-pref] | **Shipped** saved server profiles and desktop rail switching. Independent instances have separate credentials and release matching. **Partial** background coverage, with browser account scoped to server origin and kept-sign-in limitations. [README][c-readme] · [Changelog][c-change] · [Tester guide][c-guide] | [#2727][i2727], [#2257][i2257], [#2888][i2888], [#2147][i2147]. Optional multi-community Core proposal [#3017][i3017] is a different topology from ten independent servers. |
| Install, update, compatibility | **Shipped** installers, repository packages and signed upstream downloads. Stable Windows updater code verifies signatures through WinVerifyTrust and asks before launching the installer. Distro, mobile and macOS update routes differ. Upstream warns that upgrades from 1.3 or older to 1.5 need an uninstall. Pin the selected binary and verify mixed-version connection behaviour. [Downloads][m-download] · [Updater][m-updater] · [ServerHandler][m-connect] | **Shipped** checksums/attestations and notice of new release. **Partial** desktop lifecycle with manual install and strict server version matching. [README][c-readme] · [Changelog][c-change] | Manifest preparation is in main. End-to-end secure update delivery is **planned**. [Updater design][c-update] · [#2974][i2974] · [#2895][i2895] · [#2147][i2147] |
| Hosting and commercial tiers | **Shipped** free upstream server, native packages and upstream container. Independent paid hosting packages add administration and other services. Upstream support is volunteer/community and security support is for current stable. [About][m-about] · [Container][m-docker] · [Security][m-sec] · [MumbleMe pricing][m-me-price] · [Mumble.com pricing][m-com-price] | **Shipped** self-hosted Go/SQLite Core, optional media and other integrations, AGPL. Capacity depends on operator setup. [README][c-readme] · [Deployment][c-deploy] · [Licence][c-license] | Optional Cloud direction. Prices, entitlements, support SLA and production availability **U**. [Conch Cloud direction][c-cloud] · [No per-user feature paywalls #1817][i1817] |
| Federation, encryption and privacy | **Shipped** encrypted client/server transport and per-server access control. **Unsupported** participant-to-participant E2EE for the pinned upstream voice path. Cross-server federation **U** as a broader ecosystem feature. Directory entries, local favourites and virtual servers are independent mechanisms. Operator policy covers logging and external processors. [Routing][m-route] · [Privacy][m-privacy] · [Config][m-ini] | **Shipped** server-scoped access enforcement, audit and documented operator trust. **Unsupported** E2EE in alpha.32. [README][c-readme] · [Core ADR][c-002] | Federation remains exploratory [#758][i758]. Managed service trust/disclosures **U**. [Roadmap][c-roadmap] · [Cloud direction][c-cloud] |
| Bots, AI and MCP | **Shipped** Ice, client RPC and plugins for automation. Native upstream AI/MCP participation **U**. **Documented provider extension** MumbleMe offers OAuth MCP for scoped hosted administration and gated moderation. Voice conversation capabilities through that connector **U**. [Scripting][m-scripting] · [Plugins][m-plugin] · [MumbleMe MCP][m-me-ai] · [MumbleMe API][m-me-api] | **Shipped** scoped MCP agent principals for text, run state and approvals/audit, plus optional reference adapter. [Tag README][c-readme] · [Reference adapter caveat][c-change] | Separate optional LLM worker and voice participation are **planned**, with voice consent and capabilities requiring their own design decision. [#2915][i2915] · [ADR-023][c-023] · [P8 roadmap][c-roadmap] |
| Translation and RPG | Mumble documents UI localisation, TTS and game plugins. Built-in message translation, captions, roleplay system or RPG/VTT integration **U**. [Developer docs][m-dev] · [Positional docs][m-pos] · [Accessibility][m-access] | **Shipped** opt-in channel text translation via operator-configured LibreTranslate, off by default with user disclosure. Dedicated RPG/VTT integration **U**. [Changelog][c-change] | **Planned** scoped captions, translated captions and proposed on-device translation. Manual's game-specific presets are proposals. RPG/VTT roadmap scope **U**. [#785][i785] · [#786][i786] · [Desktop translation design][c-translate] · [Product direction][c-manual] |

### Business, deployment and adoption

- **D.** The upstream desktop/server software is free under a permissive licence.
  The project describes a volunteer core team, community contributions, sponsored
  infrastructure, and support through its published contact channels and tracker.
  Distribution packages, Flatpak, binary downloads and an official server OCI image
  provide several install paths. The releases and RCs are concrete maintenance
  evidence. There is no verified upstream paid plan in these sources.
  [About][m-about] · [Contact][m-contact] · [Sponsors][m-sponsors] ·
  [Downloads][m-download] · [Server image][m-docker] · [Security policy][m-sec]
- **D, source.** The stock server listens on TCP and UDP 64738 by default. The sample
  sets `users=100`. The compiled default is 1,000 when no value overrides it. The
  sample bandwidth cap is 558,000 bit/s per user. These are configuration values.
  Persist the database and protect server TLS material, optional Ice read/write
  credentials, server passwords and backups. Ice can manage virtual servers with
  separate settings under a shared administrative surface. The 1.5 to 1.6 RC change
  has a schema migration path and upstream recommends a backup first. **U.**
  Minimum sizing with current clients, reliable headroom under mixed workloads,
  comparative upgrade downtime and actual operator cost. [Sample config][m-ini] ·
  [Compiled config][m-meta] · [Ice docs][m-ice] · [Migration notice][m-rc1]
- **D, provider.** MumbleMe publishes a starting price of **£1.99/month for the first
  10 concurrent slots** and displays **£34.90/year for a UK 25-slot** configuration.
  Mumble.com publishes **US$9.99/month or US$99.99/year**, with an advertised cap of
  **400 concurrent** and a provider web client. Its separately versioned desktop
  build is labelled **1.6.870.11**. Prices, scope and caps are the providers'
  published offers on the read date. Support terms, managed reliability, billed
  usage, actual capacity and service internals have no measurement here.
  [MumbleMe pricing][m-me-price] · [MumbleMe support][m-me-support] ·
  [Mumble.com pricing][m-com-price] · [Mumble.com product][m-com-product]
- **D, provider.** MumbleMe also documents a remote OAuth MCP admin connector.
  Operators can scope access by server and permission. Read operations include
  ACL diagnostics. Certain individual moderation actions can be granted, while
  ACL/group changes, bans and bulk actions require dashboard approval. A parallel
  API documents the same checks. **I.** Admin MCP with approvals already exists
  in a managed Mumble ecosystem offering. Conch's clearer distinction is
  self-hostable agent participation with explicit conversation audiences, API
  enforcement and approvals/audit at the application boundary. Evaluation of
  Cloud should compare approval scopes, identity, revocation and audit export.
  [MumbleMe MCP][m-me-ai] · [MumbleMe API][m-me-api] · [Conch README][c-readme]
- **D.** CCP's developer docs list Alliance Auth as a real integration for linking
  EVE organization membership and external services. Version 5.7.1 of Alliance
  Auth documents its Mumble Ice authenticator and temporary links. Mumble's project
  site also describes gaming and other use cases as anecdotes. **U.** Active
  participants, installations, registrations across servers, paid conversion,
  market share, revenue and profitability. Feature integrations and provider slot
  limits do not supply those numbers. [EVE developer docs][m-eve] ·
  [Alliance Auth 5.7.1][m-alliance] · [Mumble project][m-home]

## Workstream 3 · Comparison and positioning

### SWOT for Conch

| | Assessment (I) |
| --- | --- |
| Strengths | Durable conversation, browser onboarding, screen/camera sharing and auditable MCP workflows serve groups that need more than a voice roster. The optional media process preserves a standalone Core. [Conch release README][c-readme] · [Core ADR][c-002] |
| Weaknesses | Desktop/phone preview limits, release coupling and unfinished layered voice make sustained tactical use a harder sell. Two processes for self-hosted voice add operational work relative to the stock Mumble SQLite deployment. [Conch README][c-readme] · [Conch release notes][c-change] · [Mumble sample config][m-ini] · [Roadmap][c-roadmap] |
| Opportunities | Use measured PTT and reconnect reliability, clear talk/listen scopes and actionable deploy documentation to reduce switching cost. An optional Cloud pilot could test whether managed lifecycle support and exportable administration have value independent of Core licensing. [#2641][i2641] · [#1817][i1817] · [MumbleMe pricing and admin scope][m-me-price] |
| Threats | Mature Mumble routing, positional games and existing ACL/integration investments reduce the incentive to move a voice-first group. Independent clients already add richer chat/streaming and one host documents governed admin MCP, so nominal feature presence alone is a weak market claim. [Mumble routing][m-route] · [Alliance Auth][m-alliance] · [Mumcord][m-mumcord] · [MumbleMe MCP][m-me-ai] |

### Why switch, why stay

- **Switch to Conch (I).** A group that coordinates persistently across chat, calls
  and screen shares gains a browser join path, searchable durable conversation,
  files and local DMs in one self-hosted product. A team running agents gains scoped
  conversation access and explicit human approval records. Those are shipped reasons
  to trial Core now, with the current client/platform limits. [Conch release README][c-readme]
- **Stay with Mumble (I).** A group already able to join by favourite, hold a global
  talk key during a game, route priority/whisper traffic and hear position cues has
  much to lose if any of those paths regress. Its migration includes distinct server
  credentials and permissions, channels, operator recipes, hotkeys, integrations and
  mixed-client habits. Conch's planned nets and mobile reach cannot count as equivalent
  today. This review establishes no compatibility importer or claim that Mumble's
  footprint or voice quality is beaten. [Mumble shortcuts][m-keys] · [Mumble ACLs][m-acl] ·
  [Mumble storage][m-storage] · [Mumble positional docs][m-pos] · [Conch roadmap][c-roadmap]
- **Position Cloud as optional operations (I).** Use published host offers as examples
  of discoverable slot/capacity pricing and accessible admin controls. Validate operator
  demand for setup, updates, backups, restoration, privacy disclosures and scoped
  governance before selecting a service tier or architecture. A self-hosted Core
  operator should be able to evaluate equivalent feature semantics independently.
  [MumbleMe pricing][m-me-price] · [Mumble.com pricing][m-com-price] ·
  [Conch Core/Cloud direction][c-cloud] · [#1817][i1817]

## Workstream 4 · Ranked opportunities

All rows are **I**, with High / Medium / Low relative rankings for impact, effort,
urgency and risk. Effort and risk are for the proposed next increment. This is a
prioritization input to [#2141][i2141] and [#3016][i3016], with work mapped to existing
scope. The first five are the recommended priorities.

| Rank | Opportunity and evidence | Impact | Effort | Urgency | Risk | Dependency and existing scope |
| --- | --- | --- | --- | --- | --- | --- |
| **1** | **Make PTT release and recovery a real-device gate.** Cover an unfocused game, keyboard/mouse, device change and safe release across suspend and reconnect. Mumble documents why the same hotkey can behave differently by compositor. [Shortcuts][m-keys] | High | Medium | High | Medium | Alpha.33 reliability first. [#2641][i2641], [#1603][i1603], [#2659][i2659], [#777][i777], [#2638][i2638] |
| **2** | **Prove voice and share health under matched load before expansion.** Capture actual audio gaps and bitrate, requested versus rendered share quality and sound source fidelity. Mumble provides an audio-only reference and Conch already exposes received quality. [Mumble receive][m-speech] · [Conch release][c-change] | High | Medium | High | Medium | Approved isolated environment and physical cases B5–B8. [#2641][i2641], [#2639][i2639], [#1614][i1614], [#1999][i1999] |
| **3** | **Make ten independent servers predictable on restart, switching and upgrade.** Saved favourites are Mumble's low-friction baseline. Verify kept sign-in, server/version identity, protection of the saved state and notification isolation. [Mumble storage][m-storage] · [Conch profile rail][c-change] | High | High | High | High | Keyring failure handling, explicit operator policy and step-up, compatibility negotiation. [#2257][i2257], [#2989][i2989], [#2888][i2888], [#2727][i2727], [#2147][i2147] |
| **4** | **Test secure install/update and recovery on the same profiles.** Package and client/version gaps in both projects make an upgrade acceptance run more useful than feature parity. Verify signed artefacts, data/credential continuity and rollback with supported version pairs. [Mumble downloads][m-download] · [Conch changelog][c-change] | High | High | High | High | Signing/evidence pipeline, mixed-version policy and restore checks. [#2895][i2895], [#2974][i2974], [#2147][i2147], [#1602][i1602] |
| **5** | **Keep route and talk state explicit in the existing V5 design.** Prototype with command, squad, listeners, whispers and priority. Start from shipping channel/PTT acceptance and verify actual recipients before added audio modes. [Mumble ACLs][m-acl] · [Mumble routing][m-route] · [Conch nets design][c-nets] | High | High | Medium | High | Release reliability, enforced audiences, whisper room design and permission review. [#2641][i2641], [#2265][i2265], [ADR-004][c-004], [V5][c-roadmap] |
| 6 | Validate mobile receive/transmit lifecycle and interruption UX on physical Android and iOS. Mumble companion choices show the reach of independent clients and the cost of inconsistent lifecycle behaviour. [Mumble downloads][m-download] · [MumbleWay release][m-way-tag] | High | High | Medium | High | Native platform lifecycle, push consent and shared UI boundaries. [#2755][i2755], [#3003][i3003], [#3011][i3011] |
| 7 | Carry inherited/overridden indicators and effective permission explanations through V2. Test viewer-specific explanation, including the right to listen or whisper without the right to administer. [Mumble ACL guide][m-acl] · [Existing Conch competitor review][c-perm] | High | Medium | Medium | High | Permission parity and leakage review. [#2265][i2265], [#2551][i2551] |
| 8 | Publish audio-only versus full-feature footprint curves from B1–B6, with independent Core and media totals. Document per-speaker egress and failure/recovery at load if verified. [Mumble configuration][m-ini] · [Conch deployment][c-deploy] | Medium | Medium | Medium | Low | Collect actual reproducible measurements first. [#3016][i3016], [Deploy documentation][c-deploy] |
| 9 | Prove reliable per-listener controls on released playback, including local mute versus server moderation and persistent volume. Mumble's per-listener gain is a comparison case. [Mumble mixer][m-play] · [Alpha changelog][c-change] | Medium | Medium | Medium | Medium | Per-user identity, client parity and reset behaviour. [#2630][i2630], [#3003][i3003] |
| 10 | Validate accessible audio setup and routing feedback with keyboard, screen reader and large text. Treat audible cues as optional and make current target/hold/release visible. [Mumble accessibility][m-access] · [Conch cues][c-change] | Medium | Medium | Medium | Low | Shared widgets and OS testing. [#3003][i3003], [#2755][i2755], [#1603][i1603] |
| 11 | Put the first-session migration checks in existing onboarding. Cover joining, microphone check, PTT, visible target, a second server and data/credential boundaries. [Mumble URL][m-url] · [Conch guide][c-guide] | Medium | Low | Medium | Low | Support matrix and existing invitation flow. [#702][i702], [#3016][i3016] |
| 12 | Benchmark managed admin consent and recovery semantics against MumbleMe. Test grant scope, read-only defaults, expiry, visible pending decisions and end-of-access behaviour in any later approved pilot. [MumbleMe MCP][m-me-ai] · [Conch bot design][c-023] | Medium | Medium | Low | High | Owner approval, threat review and existing separation between Core bot and Cloud operations. [#2915][i2915], [#2265][i2265], [Cloud references in ADR-024][c-024] |
| 13 | Compare optional Cloud operations on capacity transparency, usable backups/restore, export and support. Use paid hosting offers as demand hypotheses. [MumbleMe pricing][m-me-price] · [Mumble.com pricing][m-com-price] | Medium | Medium | Low | Medium | Owner service decisions and measured cost. [#1817][i1817], [#3016][i3016], [Cloud cross-reference][c-024] |
| 14 | Validate consent and audience inheritance for bot/translation audio after channel voice and agent text flows are reliable. Include a revoked listener and provider change. [Conch ADR-023][c-023] · [Product direction][c-manual] | Medium | High | Low | High | Separate voice participation and consent decisions. [#2915][i2915], [#785][i785], [#786][i786] |
| 15 | Measure value and integration effort of positional cues using synthetic poses in Mumble only. Bring evidence to synthesis if target communities need in-world spatial audio beyond V5 radio-style cues. [Manual positions][m-manual-pos] · [Conch nets non-goals][c-nets] | Low pending demand | Low for desk plan, medium for device test | Low | Low for evaluation | Approval for B13 and an owner decision for any later scope change. [#2144][i2144], [#3016][i3016] |

**Short term.** Use B5/B6/B8 and the share case to close concrete failure modes in the
existing alpha.33 reliability work. Add B9/B10 and upgrade coverage to the sign-in,
compatibility and updater gates. Report unsupported and unverified platform paths in
the release matrix. [#2641][i2641] · [#2257][i2257] · [#2895][i2895] · [#2147][i2147]

**Medium term.** Once those gates clear, evaluate V5 routing and monitoring, V2 effective
policy explanations, packaged onboarding and physical mobile reach in their own existing
work. Feed the measured footprint and recovery envelopes into #3016 and deployment docs.
[#2265][i2265] · [V5 roadmap][c-roadmap] · [#2755][i2755] · [#3003][i3003] · [#3016][i3016]

**Long term.** Review optional managed operations, scoped bot/voice workflows and
whether target groups need contextual audio after measuring the communication basics.
Retain LiveKit as the reference stack. In-world integrations, a media rewrite,
automatic migration and federation remain outside this report's proposed work.
[Cue and audience design][c-nets] · [LiveKit ADR][c-004] · [#2915][i2915] · [#758][i758]

## Limitations and owner decisions

- **Evidence limits.** All runtime results are **not run**. The public evidence
  includes code, documentation and provider product claims. There are no client
  performance samples, physical audio recordings, measured degradation curves or
  managed server process metrics. Linux package parity, version interoperability
  per pair, accessibility with actual assistive tech, mobile lock behaviour,
  configuration-specific CPU/RSS and ten-profile outcomes remain U. See
  [Appendix A](#appendix-a-benchmark-procedure).
- **D1 · Benchmark approval.** Nick approves isolated resources, test participants,
  packaging tracks, test tools and caps before recording real-device or load evidence.
  Prioritize B5/B6/B8 for voice reliability, B1 for operating costs and B9/B10 for
  multi-server friction. Include the Conch B7 case for streaming acceptance and the
  Mumble-only positional B13 as a separate supplemental experiment. [Study scope][i2144] ·
  [Synthesis][i3016]
- **D2 · Scope and delivery.** Nick decides whether the existing issue acceptance needs
  these scenarios and which V5 and shared UI requirements can follow alpha.33. A design
  branch or this report does not confer implementation or dispatch approval.
  [Reliability gate][i2641] · [Conch charter][c-charter] · [Parent research][i2141]
- **D3 · Cloud and privacy.** Verify private design details with the owner before
  using Cloud issue identifiers as commitments. Confirm data visibility, isolation,
  support, quotas and pricing before product claims or a pilot. [Core design status][c-multi] ·
  [Cloud cross-reference][c-024] · [#1817][i1817]
- **D4 · Reuse.** Nick approves any future code, plug-in, dependency or asset reuse
  after exact-version licence and security review. Changes to trust or transport
  architecture require their own ADR and measured justification. [Mumble licence][m-lic] ·
  [Conch charter][c-charter] · [LiveKit ADR][c-004]

## Appendix A benchmark procedure

**No benchmark case has been run.** This procedure requires physical hardware and
separate authorization for isolated testing. It follows B1–B12 in [#3013's Fluxer
report][fluxer] and the scope in [#2144][i2144], with B13–B14 for positional audio and
tactical routing. Coordinate fixture and reporting revisions with [#3016][i3016]
and the sibling studies [#2140][i2140], [#3014][i3014] and [#3015][i3015].

### Rules and pins

1. Use a disposable test network and synthetic users only. Disable public directory
   registration. Obtain approval for the maximum synthetic connections and packet/message
   rates, physical devices, permitted client automation and abrupt failure tests. Use
   normal client paths, official APIs or approved, versioned test clients. Reserve a
   separate host for load generation. Apply CPU limits and abort on sustained saturation
   with lost control or repeated failure. Production or publicly hosted services, live
   credentials, and third-party load are outside the procedure.
2. Compare the same workloads on the same resources, with each product using a supported
   setup. Use a clean baseline and add one variable at a time. Alternate product order
   and restore fresh snapshots between trials. Repeat five times per condition, ten for
   latency/recovery, and log p50, p95, counts, failures, timeouts and the raw distribution.
   For PTT use at least 20 key cycles per trial per input/compositor scenario. Report the
   sample count and retain excluded/warm-up/failed trials with exclusion reasons.
3. Record **advertised** limits separately from measured fields. Keep product, client and
   service tiers explicit. Report track, requested and actual settings, feature applicability,
   observed data and unavailable telemetry. Label physical or emulated and foreground,
   background or locked. Hosted server CPU, RSS, I/O, storage and egress are unavailable
   without operator-published telemetry. Client results cannot estimate those quantities.
   Every unsupported case is **N/A** with a reference, and unverified compatibility or
   absent counters are **unknown**. A failed supported case is a failure.
4. Use only synthetic speech, text, visual patterns and poses. Save exact test fixture
   checksums, seed, frame schedule, commands, app settings, instrument versions, clock
   calibration, repetitions and log schema before execution. Exclude user/server names,
   endpoint addresses, passphrases, certificate material, tokens and unrelated desktop
   or notification content from all publishable artefacts. Replace profile IDs with
   labels P01–P10. Use one raw row per repetition, platform, case and condition.

| Pin | Proposed reference and what to record |
| --- | --- |
| Release track | Stable Mumble 1.5.939 at the commit above and Conch alpha.32 at the release commit above. For Mumble use the plain `v1.5.939` OCI manifest `sha256:2373aaf071dfcea95b0d45bc2ddf6c10318674a313a7e4816e826e9ba4bca942` for the container track and also capture the selected amd64 digest, package origin and hashes. Separately record native package builds and options. Conch paired voice uses LiveKit `v1.13.7@sha256:6fd3b7088874c4d119160dd688798dfec852bc014786d392caad15f6f63912a3` for the tag's test reference. Record process image IDs and exact run flags. [Mumble OCI index][m-image] · [Conch release][c-release] · [LiveKit test pin][c-livekit] |
| Versions and comparison tracks | Compare stable first. Test Mumble macOS 1.5.901 x64 and any 1.6 RC build separately. Pin Windows installer hash, Linux distro/Flatpak build, Chrome and Firefox versions, macOS OS/architecture and any translation layer, phone OS and app build/store channel. Use Mumla 3.7.3 on Android and MumbleWay 1.3.0 build 194 on iOS, adding Comble only with an identifiable authorized build. Pin Conch APK to alpha.32 and label any Web, desktop or main preview separately. Re-check current versions before any later run and rerun a baseline on change. [Mumble downloads][m-download] · [Conch platforms][c-readme] · [Mobile builds][m-mumla-tag] · [MumbleWay release][m-way-tag] |
| Server hardware | One disposable Ubuntu 24.04 server guest per product in paired sequential runs, **2 vCPU, 4 GiB RAM, 40 GB SSD-backed storage**. Record hypervisor, CPU model/affinity, governor, kernel, storage type, cgroup limits and provisioned versus actual storage. Use the same envelope for audio cohorts. Test bare Core plus its optional LiveKit separately and count dependent infrastructure at the chosen boundary. Keep ten-profile multi-instance RAM capacity separate from single-server results. |
| Clients | Matched RTX 4090 workstation class for sender/capture tests, another receiver with known capacity, wired audio interface/headphones and a common-clock two-channel recorder. Pin GPU driver, CPU, RAM, display size/Hz/HDR, power and audio buffer settings. Run on physical Pop!_OS 24.04 COSMIC Wayland, Fedora KDE Plasma Wayland, Windows 11, macOS as supported and Chrome/Firefox on supported clients. Use an Android phone with and one without Google services, and a physical iPhone for supported client cohorts. Record firmware, Bluetooth codecs if tested, thermal state and display/charger settings. |
| Audio settings | Baseline mono Opus, 48 kHz processing, target 48 kb/s and 20 ms packets where both can expose or match this configuration, stereo output for positional checks. Record actual negotiated encoder mode, packet duration, total on-wire rate, DTX, FEC, PLC, jitter strategy, noise/AEC/AGC modes, audio devices and gain. A setting that cannot be aligned becomes a labelled native-default cohort with actual rates recorded when exposed. Disable optional processing where supported for the base run, then repeat production defaults and controlled NS/VAD/AEC cases separately. Force Mumble TCP only in a dedicated repeat. [Mumble audio input][m-input] · [Conch native audio][c-voice] |
| Network | Wired clean bridge with measured baseline, then 50 ms RTT, 1% independent packet loss, and 3% independent loss with 30 ms jitter. For a reproducible impairment fixture, apply 25 ms one-way delay per direction in the RTT and loss cohorts, with the 3% cohort adding a configured 30 ms one-way jitter parameter with a normal distribution and fixed seeds. Apply delay and drops once per direction on the sender-to-server leg, leave the receiver leg clean and report measured RTT, jitter and effective loss. Keep link speed, buffer and queue discipline fixed and exclude capture/instrument traffic from shaping. Add a five-second two-way outage for B6. Compare direct UDP or WebRTC paths first. Record relay/TCP separately. |
| Resource instruments | Sample every second using per-process CPU and RSS/PSS, `pidstat`, `smem` where available, cgroup CPU and `memory.current`, `iostat` and interface/flow byte counters. Record peak and steady p50/p95, RSS and cgroup memory separately. Measure database/WAL/attachments/runtime disk separately from installer image and logs, and report bytes/hour for each direction. Capture WebRTC stats and LiveKit metrics where supported, with participant/channel count, bitrate and decode/render fields. |
| Audio and video fixtures | Use a seeded synthetic speech/marker sequence and a generated 180 s 1080p60 and 4K60 high-motion game-like clip with burned-in frame index plus an independent audio tone sequence. For gaming-load repetitions, run the same local graphics workload/build with fixed settings, input replay and uncapped versus fixed frame cap recorded separately. Use the same fixture hashes and rate/codec caps across supported cohorts. |

### Cases

| ID | Procedure and metrics | Comparison and result |
| --- | --- | --- |
| B1 · Cold start and idle | On fresh snapshots time process launch to usable client sign-in and readiness of configured features. After warm-up sample 10 min with no users, then idle with connected clients. Record steady and peak CPU/RSS/PSS, startup latency, disk and idle traffic for Core alone, full voice stack and client separately. | Mumble server runs its own normal voice-enabled base. Conch Core-only is a separate reference, voice-enabled totals are the matched cohort. Search/media footprints with unmatched capability are descriptive. **Not run.** |
| B2 · Chat and mixed load | Create 50 synthetic accounts and send 10 total messages/s for 15 min using seeded 256-byte messages and 1/10/49 receiver fan-outs. Start with chat alone, then repeat alongside B5's voice rates. Measure send-to-receive p50/p95, failed/missed messages, CPU/RSS, disk and backlog recovery. For Conch test durable reads/search afterward, with files/DMs as separate workload variants. | Compare transient delivery in a live common cohort. Mumble persistent history/search/file workflow is N/A upstream. Fluxer's p95 <250 ms on clean chat is a proposed common target, with timeouts reported. **Not run.** [Fluxer protocol][fluxer] · [Mumble text relay][m-messages] |
| B3 · Disk and network egress | Measure B1/B2/B5 delta of database, WAL, app data, logs and disk usage. Record total ingress/egress, bytes per speaker-minute/recipient, projected hourly bytes and whether UDP/TCP/relay. Use a separately marked B7 cohort for streaming egress. | Report no-voice, voice-only and feature-specific totals independently. No managed server metrics without operator access. **Not run.** |
| B4 · Restart, restore and upgrade | Time controlled restart and one documented upgrade using previous patch to target, e.g. Mumble 1.5.915 to 1.5.939 and Conch alpha.31 to alpha.32. Take a consistent protected backup. Check users, permissions, intended retained data, server certificate trust and media join after restart, upgrade and restore. Verify reconnect and compatibility matrix with old/new clients, including refusal when required. Keep 1.6 schema migration separately pinned. | Record downtime, data integrity, operator actions, recovery to a backup and any failed version pairing. Intended state loss fails. Baselines from release docs. **Not run.** [Mumble patch][m-stable] · [Conch upgrade notes][c-change] · [1.6 RC migration][m-rc1] |
| B5 · Concurrent voice and real latency | Sweep 1, 10 and 25 simultaneous synthetic talkers, then 25 listeners with a fixed fraction talking. Use 15 min per condition, voice markers and seeded talkspurts with a controlled overlap schedule. Route audio/device-loopback output and receiver sound output into a common-clock recorder. Establish instrument delay with a cable calibration. Cross-correlate markers for source-to-render one-way delay and use an acknowledged return marker for round-trip, independently of network ping. Record missing/late markers, clipping, jitter, loss, concealed samples where exposed, dropout duration, end-to-end latency, CPU/RSS, egress and room health. | Headless fixtures are for capacity. Repeat audio latency and intelligibility on physical clients, including competing graphics load. Keep 10 and 25 speaker conditions and net settings matched. **Not run.** |
| B6 · Recovery, device and audio quality | In separate trials apply the five-second network cut, restart the voice server, change the default USB output/input and disconnect/reconnect a supported Bluetooth device. For VAD/NS/AEC runs use fixed speech and measured background noise, a repeatable echo path and matching levels. Record last/first intelligible marker, reconnect/resubscribe time, first syllable loss, false opens/closes, dropped output, route fallback and whether a transmit gate reopens unexpectedly. | Test normal UDP and Mumble force-TCP as labelled variants. Compare only matched devices and settings. Unexpected transmission is a safety failure. **Not run.** |
| B7 · Share quality and audio | With sending/receiving supported, request 1080p60 then 4K60 and use the generated clip, 1 then 4 viewers and a fixed 180 s trial. Compare negotiated common codec and cap when configurable. Candidate common strata are H.264 or VP8, 8 Mb/s and 20 Mb/s targets respectively, with actual values and automatic settings recorded. Collect capture, encode, receive, decode and render resolution/FPS and bitrate separately, freeze counts, dropped/repeated frames, glass-to-glass delay via common-clock optical capture of frame IDs, and sender/receiver CPU and GPU engine utilization. Check received audio frequency, distortion, delay/sync and unrelated sound exclusion. Repeat VA-API/NVENC/software only on supported paths with pinned hardware and driver settings. | **Mumble upstream N/A** for B7. Conch Windows sender N/A in alpha.32, receiver tested with a supported sender in a future run. Separate platform and browser cohorts. Fork/provider coverage would require its own permissions, builds and dependency pin. **Not run.** [Mumble upstream proposal][m-share-pr] · [Conch release README][c-readme] |
| B8 · Global PTT and capture path | Keyboard key and mouse button with another app/game focused on COSMIC/KDE Wayland and Windows. Add macOS/browser cohorts only for supported input. Record press/release using the recorder clock alongside received audio. Repeat focus switch, key held during route change, disconnect, sleep, resume, device loss and press across a session change. For supported share senders check compositor picker, scope of system/app audio and post-reconnect capture resume. | Common proposed clean target p95 <=150 ms key-to-first sound, with 20/20 presses transmitting on the selected path and release ending transmit. Measure the end-of-audio tail separately from authorization. Fail any latched gate or resumed send without new intent. Record compositor settings, XWayland, portal, permission grants and actual fallback. **Not run.** |
| B9 · Ten servers and account switching | Ten independent instances per product with distinct DBs, auth policies, certificate identities and synthetic users. Save ten profiles in the normal client. Alternate deterministic P01–P10 switching with warm and cold starts. Test offline profile, wrong server version, expired session, password/certificate rotation, restart/reboot, backup/restore and one supported client/server upgrade. Inject one uniquely labelled targeted event per profile and verify no chat, credentials, presence, voice destination or notification bleed. Record time to restore profiles, re-auth prompts and median/p95 switch-to-ready. | For Mumble compare ten favourites sequentially, then separate concurrent processes/config/DB if approved. A single process with ten virtual servers is a different topology. Conch alpha.32 is rail switching, with inactive-session alerts assessed only where supported. Mark background notifications N/A where no connection is intended. For concurrently supported sessions, all ten must restore and each event notify once in the correct profile. **Not run.** [Mumble client startup][m-main] · [Conch profile rail][c-change] |
| B10 · Credential storage outage | Lock or remove access to the OS-backed credential service before launch and mid-session using disposable profiles. Retry, relaunch and restore access. Log safe failure, whether UI distinguishes locked from signed out, preserved saved state and prompts. For Mumble use separate synthetic certificate export/import, unreadable identity/config and trust recovery cases with protected credential fixtures. | Use Secret Service for the Conch Linux cohort. An OS-keyring-dependent case is N/A for a client with different storage. The functional acceptance is preservation of valid profile data, no wrong-profile access, no silent downgrade, and recovery after the underlying service returns. **Not run.** [Mumble certificates][m-cert] · [Mumble storage][m-storage] · [Conch #2990][i2990] |
| B11 · Desktop client | Measure launch-to-usable, idle RSS/CPU over 10 min and input-to-paint for channel or server switch with ten saved profiles. Repeat with controlled graphics load and one active voice session, separating one process from concurrent profiles, Electron, browser tabs and helper process totals. | Report platform, build and background connections. App size or CPU architecture alone does not predict resident memory. **Not run.** |
| B12 · Mobile lifecycle | Physical Android with and without Google services and physical iOS where supported. Run foreground separately, then screen off/locked and background for 60 min, fixed radio/brightness/volume and power conditions. Trigger a synthetic event, incoming call where supported, attempted PTT, network handoff, interruption and wake/unlock. Compare battery drain/hour, power or fuel gauge reading, notification delay/missed count, time to rejoin and mic release/remote audio marker on lock/return. | Record distro/store entitlement, power exemptions, mic indicator and remote evidence. Separate intended receive-only background and explicit platform-specific transmit policy. Any unintentional send, or send while locked in a safe-transmit Conch case, fails. Emulators can validate UI flow only. **Not run.** [Mumla listing][m-mumla-store] · [MumbleWay release][m-way-tag] · [Conch changelog][c-change] |
| B13 · Positional cues | Use Mumble's manual plug-in and then a synthetic producer against the published Link API. Set receiver at a nonzero origin offset with documented orientation, and emit left/right/front/back and near/far markers at known relative offsets. Rotate the listener by 90° and 180°, then switch contexts, toggle positioning, unlink and relink. With headphones and a stereo recording, randomize cue order and log L/R dB ratio, distance attenuation, cue identification, onset latency, CPU and operator/integration steps. Include same and different contexts and one ACL-denied listener. | Score relative left/right hints and distance trend without assuming HRTF or front/back accuracy. Mismatched context should fall back to unpositioned speech for authorized listeners. Denied principals should receive no audio. Conch in-world position is N/A. No game memory reads, game modifications or live game services. **Not run.** [Manual plug-in][m-manual-pos] · [Link API][m-link] · [Routing evidence][m-receivers] |
| B14 · Whisper, monitor and priority | Two squads of four, one lead in each, one receive-only monitor, and a denied listener. Play simultaneous identifiable tones/phrases as ordinary, privileged and whisper speech. Toggle membership, links and permissions during talk. Record wrong-recipient and missing-intended markers, text delivery separately, gain change under priority and reconnect/reroute time. Repeat voice/camera-share coexistence in a separate supported Conch cohort. | The matching alpha.32 comparison covers channel voice, local 1:1 calls and explicit text audiences as separate features. Full V5 voice scenario is N/A at the tag. Stop on any unintended delivery and preserve sanitized evidence for the owner. **Not run.** [Mumble routing][m-route] · [Conch net design][c-nets] |

### Reporting and cleanup

For an approved run, a row records case, product, client, release/commit and digest,
OS, hardware class, settings and measured codec, sample count, network regime,
concurrency, infrastructure boundary, field, unit, value, reason for N/A/unknown and
failure indicator. Include medians/p95 and raw sanitized observations, plus a log of
setup time, manual interventions, restarts, version failures and cleanup. Report
statistical resolution and known clock/measurement limits. A single hardware pairing
supports only that pairing. Record estimated charges before any hosted provisioning
and log actual cost afterward if approved. Revoke synthetic credentials and push
registrations, remove synthetic profiles and reset or destroy the approved disposable
volumes when done. No fixtures, logs or data were produced in this review.

<!-- Primary source links. Read 2026-12-17. -->

[m-download]: https://www.mumble.info/downloads/
[m-stable]: https://www.mumble.info/blog/mumble-1.5.939/
[m-release]: https://github.com/mumble-voip/mumble/releases/tag/v1.5.939
[m-tree]: https://github.com/mumble-voip/mumble/tree/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/
[m-mac]: https://github.com/mumble-voip/mumble/releases/tag/v1.5.901
[m-rc]: https://www.mumble.info/blog/mumble-1.6.1001-rc-2/
[m-rc-tag]: https://github.com/mumble-voip/mumble/releases/tag/v1.6.0-alpha2
[m-rc1]: https://www.mumble.info/blog/mumble-1.6.870-rc/
[m-docs]: https://www.mumble.info/documentation/
[m-sec]: https://www.mumble.info/security/
[m-docker]: https://github.com/mumble-voip/mumble-docker
[m-image]: https://github.com/mumble-voip/mumble-docker/pkgs/container/mumble-server
[m-home]: https://www.mumble.info/
[m-features]: https://www.mumble.info/#features
[m-contact]: https://www.mumble.info/contact/
[m-about]: https://www.mumble.info/about/
[m-sponsors]: https://www.mumble.info/sponsors/
[m-privacy]: https://www.mumble.info/privacy/
[m-cert]: https://www.mumble.info/documentation/user/certificates/
[m-url]: https://www.mumble.info/documentation/user/mumble-url/
[m-storage]: https://www.mumble.info/documentation/user/settings-storage-location/
[m-cert-pref]: https://github.com/mumble-voip/mumble/issues/6882
[m-history]: https://github.com/mumble-voip/mumble/issues/2560
[m-share-pr]: https://github.com/mumble-voip/mumble/pull/7429
[m-acl]: https://www.mumble.info/documentation/administration/acl/
[m-scripting]: https://www.mumble.info/documentation/mumble-server/scripting/
[m-ice]: https://www.mumble.info/documentation/mumble-server/scripting/ice/
[m-dev]: https://www.mumble.info/documentation/developer/
[m-keys]: https://www.mumble.info/documentation/user/global-shortcuts/
[m-audio]: https://www.mumble.info/documentation/user/audio-settings/
[m-pos]: https://www.mumble.info/documentation/user/positional-audio/
[m-dev-pos]: https://www.mumble.info/documentation/developer/positional-audio/
[m-manual-pos]: https://www.mumble.info/documentation/user/positional-audio/manual-plugin/
[m-link]: https://www.mumble.info/documentation/developer/positional-audio/link-plugin/
[m-overlay]: https://www.mumble.info/documentation/user/in-game-overlay/
[m-634]: https://www.mumble.info/blog/mumble-1.5.634/
[m-857]: https://www.mumble.info/blog/mumble-1.5.857/
[m-lic]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/LICENSE
[m-modules]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/.gitmodules
[m-common]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/CMakeLists.txt
[m-client]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/CMakeLists.txt
[m-server]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/CMakeLists.txt
[m-ini]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/auxiliary_files/mumble-server.ini
[m-meta]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/Meta.cpp#L78-L90
[m-db]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/ServerDB.cpp
[m-proto]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/Mumble.proto
[m-udp]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/MumbleUDP.proto
[m-route]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/Server.cpp#L975-L1268
[m-receivers]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/AudioReceiverBuffer.cpp#L47-L61
[m-messages]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/murmur/Messages.cpp
[m-connect]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/ServerHandler.cpp
[m-crypt]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/crypto/CryptStateOCB2.cpp
[m-plugin]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/docs/dev/plugins/PluginAPI.md
[m-settings]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/Settings.cpp#L509-L521
[m-input]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/AudioInput.cpp
[m-speech]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/AudioOutputSpeech.cpp
[m-play]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/AudioOutput.cpp
[m-acl-h]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/ACL.h
[m-access]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/docs/dev/Accessibility.md
[m-log]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/Log.cpp
[m-main]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/main.cpp
[m-window]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/MainWindow.cpp
[m-updater]: https://github.com/mumble-voip/mumble/blob/dfbac8d3d9c967003e74b4ffc5610f7d45e8f666/src/mumble/VersionCheck.cpp
[m-mumla-tag]: https://gitlab.com/quite/mumla/-/tags
[m-mumla]: https://mumla-app.gitlab.io/
[m-mumla-store]: https://play.google.com/store/apps/details?id=se.lublin.mumla
[m-way]: https://github.com/zavitax/mumbleway
[m-way-tag]: https://github.com/zavitax/mumbleway/releases/tag/v1.3.0
[m-ios]: https://apps.apple.com/us/app/mumble/id443472808
[m-comble]: https://testflight.apple.com/join/AUhJRPsR
[m-web]: https://github.com/Johni0702/mumble-web
[m-mumcord]: https://github.com/Mumcord/mumcord/blob/v0.14.0/README.md
[m-mumcord-tag]: https://github.com/Mumcord/mumcord/releases/tag/v0.14.0
[m-com-product]: https://www.mumble.com/
[m-com-price]: https://www.mumble.com/mumble-server-pricing.php
[m-me-price]: https://mumbleme.com/pricing
[m-me-ai]: https://mumbleme.com/ai-apps
[m-me-api]: https://mumbleme.com/api
[m-me-support]: https://mumbleme.com/support
[m-eve]: https://developers.eveonline.com/docs/community/alliance-auth/
[m-alliance]: https://allianceauth.readthedocs.io/en/v5.7.1/features/services/mumble.html
[c-releases]: https://github.com/njdaniel/conch/releases
[c-release]: https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32
[c-main]: https://github.com/njdaniel/conch/commit/7fff976c6960b3e2b3bc42fa008912adf1012312
[c-change]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/CHANGELOG.md#010-alpha32---2026-12-15
[c-readme]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/README.md
[c-license]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/LICENSE
[c-cloud]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/README.md#planned
[c-roadmap]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/ROADMAP.md
[c-adrs]: https://github.com/njdaniel/conch/tree/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr
[c-designs]: https://github.com/njdaniel/conch/tree/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design
[c-charter]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-000-charter.md
[c-001]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-001-mcp-native-architecture.md
[c-002]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-002-single-binary-sqlite.md
[c-004]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-004-voice-via-livekit.md
[c-005]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-005-nets-and-whispers.md
[c-006]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-006-rust-voice-client.md
[c-007]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-007-client-interfaces.md
[c-023]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-023-server-chatbots.md
[c-024]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/drafts/ADR-024-multi-community-instances.md
[c-multi]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/multi-community-instances.md#4-what-is-verified-and-what-is-inferred
[c-update]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/desktop-updates.md
[c-perm]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/permissions-v2/02-competitors.md
[c-dm]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/design/direct-messages.md
[c-control]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/design/voice-control-plane.md
[c-nets]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/nets-and-whispers.md
[c-voice]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/design/conch-voice.md#3-the-audio-path
[c-deploy]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/deploy.md
[c-manual]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/manual.md
[c-guide]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/alpha-tester-guide.md
[c-linux]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/desktop/linux.md#push-to-talk
[c-linux-sound]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/desktop/linux-microphone-diagnostics.md#linux-share-sound-and-the-known-echo
[c-win]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/reviews/windows-desktop-capabilities.md
[c-android]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/mobile/android-install.md
[c-ios]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/reviews/mobile-ios-voice.md
[c-translate]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/desktop-on-device-translation.md
[c-livekit]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/e2e/internal/lkit/kit.go#L80-L81
[fluxer]: fluxer-competitive-analysis.md#appendix-a-benchmark-procedure
[p3046]: https://github.com/njdaniel/conch/pull/3046
[p3049]: https://github.com/njdaniel/conch/pull/3049
[i24]: https://github.com/njdaniel/conch/issues/24
[i702]: https://github.com/njdaniel/conch/issues/702
[i758]: https://github.com/njdaniel/conch/issues/758
[i777]: https://github.com/njdaniel/conch/issues/777
[i785]: https://github.com/njdaniel/conch/issues/785
[i786]: https://github.com/njdaniel/conch/issues/786
[i1602]: https://github.com/njdaniel/conch/issues/1602
[i1603]: https://github.com/njdaniel/conch/issues/1603
[i1614]: https://github.com/njdaniel/conch/issues/1614
[i1817]: https://github.com/njdaniel/conch/issues/1817
[i1999]: https://github.com/njdaniel/conch/issues/1999
[i2013]: https://github.com/njdaniel/conch/issues/2013
[i2140]: https://github.com/njdaniel/conch/issues/2140
[i2141]: https://github.com/njdaniel/conch/issues/2141
[i2144]: https://github.com/njdaniel/conch/issues/2144
[i2147]: https://github.com/njdaniel/conch/issues/2147
[i2257]: https://github.com/njdaniel/conch/issues/2257
[i2265]: https://github.com/njdaniel/conch/issues/2265
[i2551]: https://github.com/njdaniel/conch/issues/2551
[i2630]: https://github.com/njdaniel/conch/issues/2630
[i2638]: https://github.com/njdaniel/conch/issues/2638
[i2639]: https://github.com/njdaniel/conch/issues/2639
[i2641]: https://github.com/njdaniel/conch/issues/2641
[i2659]: https://github.com/njdaniel/conch/issues/2659
[i2727]: https://github.com/njdaniel/conch/issues/2727
[i2755]: https://github.com/njdaniel/conch/issues/2755
[i2888]: https://github.com/njdaniel/conch/issues/2888
[i2895]: https://github.com/njdaniel/conch/issues/2895
[i2915]: https://github.com/njdaniel/conch/issues/2915
[i2974]: https://github.com/njdaniel/conch/issues/2974
[i2989]: https://github.com/njdaniel/conch/issues/2989
[i2990]: https://github.com/njdaniel/conch/issues/2990
[i3003]: https://github.com/njdaniel/conch/issues/3003
[i3011]: https://github.com/njdaniel/conch/issues/3011
[i3014]: https://github.com/njdaniel/conch/issues/3014
[i3015]: https://github.com/njdaniel/conch/issues/3015
[i3016]: https://github.com/njdaniel/conch/issues/3016
[i3017]: https://github.com/njdaniel/conch/issues/3017
