# Sharkord competitive analysis

Issue [#3015] · desk research, 2026-12-17 · input to [#2141] and [#3016], alongside [#3013] (Fluxer)
and [#2140] (Stoat).

**Disposition.** Keep Alpha 33 reliability first. Sharkord's clearest points of comparison are a
compact self-hosting workflow, independent desktop releases with a multi-server rail, and Linux
desktop media integration. The in-process plugin marketplace serves a different trust model from
Conch's governed agents. **No benchmarks were run.** Product evidence comes from public
documentation, release metadata and static source review.
[Sharkord README][s-readme] · [Sharkord desktop guide][s-desktop] ·
[Sharkord plugin security][s-plugin-security] · [Conch roadmap][c-road] ·
[Alpha 33 sequencing][c-sequence]

## Evidence labels

- **Documented (docs)** identifies a maintainer statement. **Documented (source)** identifies code,
  build metadata or release artifacts at the stated revision. Both establish what is published or
  implemented on paper. Runtime behavior and performance need a run.
- **Observed** is reserved for behavior directly exercised in this review. There are no observed
  product or benchmark results.
- **Inferred** identifies a comparison or implication drawn from cited evidence. **Unknown** means
  the public evidence reviewed cannot settle the question. **Unsupported** requires an explicit
  limit in the source, documentation or build inventory. **Shipped (alpha)** means the feature
  appears in the selected published artifact or release notes. **Preview**, **planned** and **main
  only** are separate states.
- **Every cited source was read on 2026-12-17.** Sharkord server and web source links pin v0.0.34 by
  commit. Desktop source links pin the v0.1.4 source snapshot by commit. Conch source links pin
  either the released tag or the main snapshot below. Live product docs and GitHub issues are dated
  snapshots.

## Pinned sources

| Scope | Version and provenance |
| --- | --- |
| Sharkord server and bundled web | **v0.0.34**, released 2026-12-13, commit `861725e8368a5a88f439d767d118985384dc44ec`. The Linux x64 binary is listed with SHA-256 `87ae59bf1e9bca56eb5f593c4b2ecc622f8b23ed1d24a60ca5a9bbd7ba0b864a`. The release names Docker tag `sharkord/sharkord:v0.0.34`. The digest for the exact image/platform is a run-time pin to capture before benchmarking. [Release][s-release] · [Commit][s-commit] · [Asset checksums][s-assets] |
| Sharkord Electron desktop | **v0.1.4**, released 2026-12-13. The product source tag is `desktop-v0.1.4`. The corresponding version-bump snapshot is `f794ac026f570b2c064ddfd92a6e977083e58c76`. The desktop download repository's `a0b6d24069b069d377a8a97baad6a4fcbc71e401` is a release-repository README commit. The build matrix runs before the source version-bump tag is written, so exact artifact-to-checkout provenance remains unknown here. The Linux x64 AppImage is listed with SHA-256 `f9fa23bb40aff0bacd40d01b8123aa8cc7b8b1bedd9925d1ba9dce4f99e2794a`. Capture the build workflow run and exact target asset digest before benchmarking. [Desktop release][s-d-release] · [Desktop assets][s-d-assets] · [Source bump][s-d-commit] · [Release-repository commit][s-d-release-commit] · [Desktop pipeline][s-d-workflow] |
| Documentation, SDK and marketplace | The homepage snapshot displayed v0.0.33 and v0.1.3. The GitHub release and asset pages govern the shipped version comparison. The server snapshot includes `@sharkord/plugin-sdk` package version 0.0.34 and the moving website documents **SDK compatibility version 2**. These are distinct version numbers. [Homepage][s-home] · [Server release][s-release] · [Desktop release][s-d-release] · [SDK manifest][s-sdk-manifest] · [SDK overview][s-plugin-overview] · [Marketplace registry][s-registry] |
| Conch released baseline | **v0.1.0-alpha.32**, 2026-12-15, commit `b1084dd62eb6c313dce1e4c532741e3020c17473`. Deployment pins LiveKit server **v1.13.7** by digest and the web manifest pins `livekit-client` **2.22.3**. [Release][c-release] · [Changelog][c-change] · [LiveKit service][c-livekit] · [Web manifest][c-web-package] |
| Conch main and plans | `7fff976c6960b3e2b3bc42fa008912adf1012312`, 2026-12-17, including the member-to-operator renewable sign-in revocation fix. Ticket text and ADR status qualify proposals below. [Main commit][c-main] · [Roadmap][c-road] · [#3025] |

### Licence and reuse boundary

**Documented.** Sharkord v0.0.34 is MIT. For any future distribution of copies or substantial
portions, preserve the copyright and permission notice. The licence disclaims warranty. Before any
reuse decision, review the exact version and provenance of each component, including the worker,
desktop native dependencies, artwork, branding and separately distributed plugins. The top-level MIT
licence supplies the terms for the covered Sharkord source. Dependency and plugin terms require
their own evidence. This report uses descriptions and links. It incorporates no competitor code,
artwork or interface assets. [Pinned Sharkord licence][s-license] · [Licence guide][s-license-doc] ·
[Build inputs][s-build-helpers] · [Desktop dependencies][s-d-manifest] ·
[Marketplace publishing][s-market]

The pinned mediasoup server and client use ISC terms, which require preserving the copyright and
permission notices in copies. Venmic v7.2.5 uses MPL-2.0, which carries notice and covered-source
availability obligations when distributing executable form. A future packaging decision would need
to check the actual delivered artifacts and their notices as well as those upstream licences.
[mediasoup 3.32.2 licence][m-license] · [mediasoup-client 3.26.0 licence][m-client-license] ·
[Venmic v7.2.5 licence][v-license] · [Sharkord build inputs][s-build-helpers] ·
[Desktop dependencies][s-d-manifest]

## Executive summary

1. **A single download hides a process boundary.** Sharkord packages Bun, the built React web app,
   SQLite migrations and the native mediasoup worker. The pinned server creates one worker and
   routes voice through it. The worker's death schedules a process exit. Conch's Go/SQLite core can
   run independently of LiveKit. **Inferred:** test whole-stack footprint and fault containment
   before using simplicity as a capacity claim. [Sharkord build][s-build] · [Worker setup][s-worker]
   · [Conch ADR-002][c-adr2]
2. **Desktop versioning gives operators room to upgrade independently.** Sharkord opens each origin
   in a persistent partition and can fall back to a website if its native bridge version differs.
   Its controller loads saved servers in sequence, creating a concrete design to compare against
   Conch's saved-server rail. Conch alpha.32's packaged client requires a matching server release.
   **Inferred:** prioritize #2147 and lifecycle tests under #2257, #2989 and #2727.
   [Sharkord development guide][s-dev] · [Desktop server controller][s-d-controller] ·
   [Conch release notes][c-change] · [#2147] · [#2257] · [#2989] · [#2727]
3. **Evaluate the media path end to end.** Sharkord implements optional VP8 simulcast, client-side
   sharing and a Linux Wayland shortcut portal with press and release events. Its hardware encoding
   setting controls Chromium, and its desktop audio documentation describes a broad system mix.
   Actual capture, effective codec, acceleration and behavior under packet loss are unknown. Conch
   already has a LiveKit baseline and specific work on portal shortcuts and capture acceptance.
   [Sharkord voice provider][s-voice-client] · [Portal code][s-d-portal] · [GPU setting][s-d-gpu] ·
   [Audio support][s-trouble] · [Conch ADR-004][c-adr4] · [#2659] · [#2639]
4. **The plugin catalog makes niche integrations tangible.** Sharkord supports server hooks, browser
   UI, voice streams and marketplace installs. The SDK runs trusted code in the server process and
   on the app origin. Conch exposes capability-scoped MCP with typed approvals and audit.
   **Inferred:** compare integration ergonomics and user outcomes through #2915 and #3036, carrying
   Conch's existing authority boundaries into any proposal. [SDK overview][s-plugin-overview] ·
   [Plugin security][s-plugin-security] · [Conch ADR-001][c-adr1] ·
   [Conch chatbot proposal][c-adr23] · [#3036]
5. **The commercial comparison is bounded.** Sharkord targets small private groups with free
   self-hosted software, a demo, free DNS subdomains and a free plugin catalog. Actual active
   installs, usage, retention, revenue and profitability are unknown. Conch can compare its own
   optional service direction against the work a self-hoster has to do. [Homepage][s-home] ·
   [Free domain service][s-domains] · [Plugin catalog][s-catalog] ·
   [Conch product direction][c-readme]

## Workstream 1 — repository teardown

### Architecture and operation

| Area | Sharkord at the pin | Conch at the pin and implications |
| --- | --- | --- |
| Application and API | **Documented (source).** Bun 1.4.4 build toolchain, TypeScript, tRPC 11.25.1, Zod, WebSocket subscriptions and a separate HTTP path for health, login, static assets and uploads. React/Vite, Redux Toolkit and Tailwind are bundled as the server's web UI. Shared types and a plugin SDK sit in the Bun workspace. The client constructs a tRPC WebSocket client and sends the current session token in connection parameters. [Architecture guide][s-arch] · [Server manifest][s-server-manifest] · [Client manifest][s-client-manifest] · [Client transport][s-trpc-client] · [Dependency lock][s-lock] · [Desktop build workflow][s-d-workflow] | **Documented (source).** Go server and Go CLI/TUI. REST/WS for user clients and MCP for agents on the shared core. The browser uses React/Vite, and the Electron and Rust voice components are separate from the server. [ADR-001][c-adr1] · [ADR-006][c-adr6] · [ADR-007][c-adr7] |
| State and storage | **Documented (source/docs).** In-process Bun SQLite through Drizzle ORM 0.45.4, startup migrations and local files for uploads and assets. The data directory holds SQLite, configuration, public assets, plugins and the extracted worker. Operators can relocate the directory. Object storage is explicitly unsupported in the FAQ. The protected search procedure filters to accessible non-DM channels and matches normalized message text in a capped candidate set. [Database entry][s-db] · [Migration code][s-migrate] · [Dependency lock][s-lock] · [Search implementation][s-search] · [Data directory][s-data] · [Common questions][s-faq] | **Documented.** Embedded SQLite, instance-specific files, optional backup tooling and no external database, broker or object store for core features. [ADR-002][c-adr2] · [Deployment guide][c-deploy] |
| Builds and install | **Documented (source).** The build runs Vite and packages precompressed web assets, migration SQL and a target-specific upstream mediasoup worker into the self-extracting Bun executable. Docker copies the corresponding Linux binary into the image. Published server targets are Linux x64/ARM64, macOS ARM64 and Windows x64. A macOS Intel server target is excluded in the build. The Windows docs call out the Visual C++ runtime. Desktop targets are a separate inventory. [Build entry][s-build] · [Build helpers][s-build-helpers] · [Dockerfile][s-dockerfile] · [Server assets][s-assets] · [Troubleshooting][s-trouble] | **Documented.** Single dependency-free core, with optional LiveKit and an HTTPS edge in the deployment recipe. Public hosting requires certificate, service and network setup on both products. **Inferred:** compare time to a remotely joinable, backed-up voice service as well as bytes downloaded. [ADR-002][c-adr2] · [Deployment guide][c-deploy] · [Sharkord proxy guide][s-proxy] |
| Network and scaling | **Documented (source/docs).** The reverse proxy fronts HTTP and WebSocket traffic. WebRTC is separately reachable on UDP/TCP (default 40000), with advertised public and optional LAN/IPv6 addresses. One C++ worker hosts the voice routers. mediasoup's upstream multi-worker and cross-router mechanisms exist. Sharkord's selected worker initializer starts a single worker. [Configuration][s-config] · [Proxy guide][s-proxy] · [Worker setup][s-worker] · [mediasoup scaling][m-scale] | **Documented.** Managed separately, the deployed LiveKit process handles WebRTC. `conchd` authorizes media and issues room-scoped tokens. **Inferred:** compare whole-stack CPU/RSS and per-component peaks. One crowded room and several rooms stress different parts of a single worker. A worker's nominal core placement or upstream scalability examples supply no product capacity figure. [Conch voice control plane][c-voice-design] · [LiveKit SFU][l-sfu] · [mediasoup scaling][m-scale] |
| Fault containment | **Documented (source).** The server boots the worker in normal startup. Worker death logs the failure and schedules a clean process exit. **Inferred:** a service manager's restart policy and client reconnect matter to chat availability in this failure mode. A supported standalone chat-only mode is unknown. [Server startup][s-start] · [Worker setup][s-worker] | **Documented.** Chat and approvals are designed to continue when LiveKit is unavailable. Measure chat separately during a media interruption and report optional services as real deployment costs. [ADR-002][c-adr2] · [ADR-004][c-adr4] |
| Lifecycle | **Documented (docs/source).** Stop and copy the entire data directory to back up or move an instance. Migrations move forward, with a default pre-migration database backup. Roll back by pairing the previous artifact with a pre-upgrade data copy. Manual binary replacement or container pull/recreate is documented. Binary builds offer an admin self-update and optional scheduled checks, which the vendor describes as unreliable. Docker and dev builds lack that self-update path. [Updating][s-update] · [Data directory][s-data] · [Config][s-config] · [Migration code][s-migrate] | **Documented.** The documented deployment has online SQLite snapshots, integrity checks and checksummed archives with off-site copies. Upgrade and rollback pair the release with the matching data. **Inferred:** a small install can have low setup cost while backup policy, restore verification and upgrades still determine operator burden. [Deployment and rollback][c-deploy] |

### Media, capture and congestion

| Path | Documented implementation and comparison |
| --- | --- |
| Signaling and forwarding | Sharkord uses authenticated tRPC voice procedures to join, create producer/consumer transports, exchange ICE and DTLS parameters, publish/subscribe and control quality. The voice runtime creates routers on its worker and separates mic, camera, screen video, screen audio and external plugin streams. DTLS-SRTP ends at the SFU. Conch uses its own authorization/control plane and the LiveKit SDK/SFU for media signaling and forwarding. Compare the same client tracks and audiences in B5–B7. [Sharkord voice routes][s-voice-routes] · [Join][s-voice-join] · [Runtime][s-voice-runtime] · [Encryption FAQ][s-faq] · [Conch control plane][c-voice-design] · [LiveKit SFU][l-sfu] |
| Codecs and quality | Sharkord's router registers Opus, VP8, VP9, H.264 profiles and AV1. Its client has codec selection for screen sharing and uses VP8 in the optional simulcast path. Published layer metadata and a receiver quality control drive preferred-layer selection, which is scoped to simulcast consumers in the shipped route. mediasoup supports SVC in its v3 API. **Unknown:** a shipped Sharkord SVC publishing and user-facing selection path, effective codec/profile on equivalent clients, and which advertised modes sustain the target on a given GPU. Pin Conch's negotiated codec as well as its chosen UI setting. [Router codecs][s-voice-runtime] · [Client codec and layer helpers][s-voice-helpers] · [Voice provider][s-voice-client] · [Quality route][s-voice-quality] · [mediasoup RTP docs][m-rtp] · [Conch feature inventory][c-readme] |
| Loss, congestion and recovery | The Sharkord transport sets initial outgoing bandwidth and incoming/outgoing caps from `webRtc.maxBitrate` (30 Mbps default). Upstream mediasoup handles per-transport retransmission and forwards layers. That describes mechanisms. Effective loss recovery, behavior when bandwidth falls, keyframe spikes, TCP fallback and restricted-NAT reachability are runtime questions. Record selected ICE path, loss, NACK/PLI, jitter, stalls, rendered FPS, layer switches and time to stable audio. Keep TURN or restricted-network cases separate from the primary direct-UDP comparison. [Transport code][s-voice-runtime] · [Config defaults][s-config-source] · [mediasoup scaling][m-scale] · [LiveKit SFU][l-sfu] |
| Video ownership and encode | The shared React client obtains media from browser capture APIs, then publishes through mediasoup-client. The shell pins Electron 44.10.2 in the reviewed lockfile and owns the display picker, permission plumbing, loopback and optional Linux native audio capture. Chromium still owns WebRTC video encoding. The shell can disable accelerated video encode and enables Chromium hardware-codec features. These toggles establish requested behavior. Actual NVENC, VA-API, VideoToolbox or software use needs encoder telemetry. Conch combines browser WebRTC for the shared client with a Rust/native desktop voice path and a Linux share-sound helper. Compare capture and encoder cost on the sender separately from SFU CPU. [Sharkord voice provider][s-voice-client] · [Electron capture][s-d-views] · [Desktop dependency lock][s-d-lock] · [GPU setting][s-d-gpu] · [Chromium flags][s-d-chromium] · [Conch ADR-006][c-adr6] · [Conch Linux share design][c-share] |
| Screen/window audio | The Sharkord desktop docs describe system sound excluding Sharkord, including when video is a window. Electron supplies loopback on Windows/macOS and the Linux app uses PipeWire through optional `@vencord/venmic` 7.2.5 with an all-outputs option. The support guide documents Chromium tab audio and some full-system capture, and marks Firefox audio and browser single-window audio unavailable. macOS capture permissions and virtual/replayed audio can affect the result. Conch's Linux preview supplies share sound, with documented app-selection and echo caveats. **Unknown:** physical COSMIC/KDE picker and audio behavior for either path across the test matrix. Record an unrelated-app tone along with target and call audio. [Desktop capture][s-d-views] · [Desktop manifest][s-d-manifest] · [Sharkord audio guidance][s-trouble] · [Conch released platform notes][c-readme] · [Conch Linux share design][c-share] |
| Global PTT | The Sharkord native Wayland session path uses D-Bus GlobalShortcuts and consumes the portal's press and release signals for the active server. The alternate Electron shortcut path produces press only. The vendor lists hold-to-talk globally through the desktop app on Linux Wayland and directs other desktop paths to the separate Windows/Linux browser Bridge, whose Wayland behavior depends on input backend and compositor. Keyboard and mouse bindings, conflicts, release while switching/focusing, and actual COSMIC/KDE support stay unmeasured. Conch documents one COSMIC/XWayland verification in its published inventory and tracks the portal separately. [Desktop hotkeys][s-d-hotkeys] · [Portal implementation][s-d-portal] · [Desktop support table][s-desktop] · [Browser Bridge][s-bridge] · [Conch platform inventory][c-readme] · [#2659] |

**Inferred.** The main comparison is between two products' capture, signaling and deployment
choices. A media ADR would need equal-codec B5–B8 evidence, plus a concrete Conch defect or capacity
target the current path cannot meet and an acceptable migration and permission model.
[Conch ADR-000][c-adr0] · [Conch ADR-004][c-adr4] · [#1614] · [#2639]

### Desktop and identity trust

- **Documented (source).** Each saved Sharkord server loads its own web client in a persistent
  Electron partition. The server-view setup applies a permission allowlist and origin checks,
  sandboxes the renderer and exposes a versioned bridge. Server switching can leave other views
  loaded, with sequential startup and native notification handling. The desktop release adds
  per-server trust for external deep-link schemes. **Inferred:** the model supports isolated logins
  and background delivery while an untrusted origin or a compromised origin still deserves strict
  bridge and permission review. Ten-session restore time, inactive notifications, process footprint
  and credential leakage are B9–B11 questions. [Server controller][s-d-controller] ·
  [Server views and bridge][s-d-views] · [Bridge contract][s-bridge-contract] ·
  [Desktop release][s-d-release]
- **Documented (source/docs).** Sharkord stores a browser session token in session storage and uses
  a persistent auto-login token in local storage. v0.0.34 enables automatic login by default. The
  published OIDC setup is optional, uses authorization code with PKCE and can disable local login.
  The v0.0.34 security notes and linked change supersede the guide's older statement that linked
  accounts keep the previous password. The release clears old password access and sessions on
  linking. OS-vault protection for the selected app's persistent credential and device-level
  recovery during a keyring outage are unknown. [Storage and transport][s-storage] ·
  [Client transport][s-trpc-client] · [Release security notes][s-release] · [OIDC guide][s-oidc] ·
  [OIDC fix][s-oidc-fix]
- **Documented (docs/source).** Sharkord aggregates server role grants. For private channels it
  checks visibility, resolves user overrides before role grants, and accepts any applicable role
  allow where there is no user override. Public channels bypass per-channel overrides. DM membership
  is its own access rule. Owner authority and role hierarchy are significant security boundaries.
  The v0.0.34 notes record fixes for role escalation, channel access, OIDC linking, outbound
  fetching and plugin secret logging. The user router includes kick, ban/unban and account actions.
  [Roles guide][s-roles] · [Channel authorization][s-channel-auth] · [User routes][s-users] ·
  [Security release notes][s-release]
- **Documented (Conch).** Alpha.32 keeps selected sign-ins and requires fresh proof for approval
  decisions from a kept session. Main includes the promotion revocation fix. Policy for explicitly
  opted-in password-only operator persistence is tracked under #2989. Conch's alpha desktop pairing
  and server-specific trust make compatibility, keyring failure and inactive-server alerts immediate
  tests. [Alpha.32 changelog][c-change] · [ADR-012][c-adr12] · [#2257] · [#2989] · [#3025] · [#2990]
  · [#2727]

### Plugin SDK and governed delegation

| Question | Evidence and implication |
| --- | --- |
| Lifecycle and scope | **Documented.** Plugins are JavaScript bundles with a manifest, a server entry and optional browser code. SDK compatibility is matched exactly. `onLoad` registers capabilities. `onUpgrade` can migrate durable state. Disable, upgrade and shutdown have unload handling. Docs specify 30-second hooks, registration cleanup, and author ownership of remaining resources such as timers. Plugin data survives updates and removal deletes associated data. [Overview][s-plugin-overview] · [Installation][s-plugin-install] · [Manager source][s-plugin-loader] |
| Extension surface | **Documented.** Typed commands/actions, React slots and pages, domain events and mutation hooks, settings, messages, user/channel/role/invite operations, storage, scoped or public HTTP routes, and voice helpers that give access to the channel's raw mediasoup router and can publish/consume streams and moderate voice. V0.0.34 adds a channel-sidebar slot. [SDK source][s-sdk] · [API reference][s-plugin-api] · [Voice API][s-plugin-voice] · [Release][s-release] |
| Distribution and trust | **Documented.** Manual installation and registry-backed releases are supported. Registry entries point to GitHub release archives with checksums and compatibility metadata. The installer checks archive boundaries, manifest identity and SDK compatibility. The registry's verified indicator identifies a recognized publisher. The security docs expressly say it gives no code-audit assurance. [Installation][s-plugin-install] · [Marketplace][s-market] · [Registry][s-registry] · [Security][s-plugin-security] |
| Permissions, isolation and audit | **Documented.** Use, install and capability-configuration permissions are separate. Role restrictions and `requires` apply to exposed capabilities. Some HTTP endpoints may be public by design. Installed server code runs in-process with the service account's access, and optional browser code runs on the app origin and can reach app session state. A container boundary limits host access according to its configuration. Plugin logs and server activity logs cover some operations, with documented differences in command argument recording. Coverage of arbitrary plugin side effects, independent audit integrity and per-plugin OS isolation are unknown or, for sandboxing, explicitly absent. [Security model][s-plugin-security] · [Manager source][s-plugin-loader] |
| Conch comparison | **Documented.** Conch's remotely connected MCP agents have identities, capability/audience checks and typed requests for approval. Relevant actions are audited. ADR-023 proposes consent-led server chatbots and opt-in voice participants. **Inferred:** compare developer setup, discoverability and the time to a visible result through existing bot and webhook work. Keep execution outside the communications core and take any broader privileges, voice access or remote content transfer through the owner and security review gates. [ADR-000][c-adr0] · [ADR-001][c-adr1] · [MCP guide][c-manual] · [ADR-023][c-adr23] · [Chatbot threat model][c-bot-threat] · [#2915] · [#3036] |

## Workstream 2 — product matrix for the shared comparison

Use the **Sharkord** column as the contribution to [#3016]. Release states are scoped to the pins
above. Public browser availability, a distributable package, and physical-device acceptance are
distinct. Unknown cells can be carried forward without filling them from the competitor's
positioning.

| Area | Sharkord v0.0.34 / desktop v0.1.4 | Conch alpha.32 | Conch main / planned |
| --- | --- | --- | --- |
| Onboarding and invites | **Shipped (alpha).** Self-hosted web join with a first-run owner token, configurable signup and invite use limits with role assignment. Per-instance identity supports optional OIDC. [README][s-readme] · [Owner setup][s-owner] · [Invites routes][s-invites] · [OIDC][s-oidc] | **Released alpha.** Open/Restricted setup defaults, invite links, limited member links, guests subject to server policy, recovery codes and operator reset. [Changelog][c-change] · [Manual][c-manual] | Persistent sessions and recovery continue in [#2257] · [#2888] |
| Community topology | **Shipped (alpha).** One server identity with channels/categories, private scopes and membership. Desktop aggregates distinct server origins. A single installation with multiple independent communities under one login is **unknown**. [Schema][s-schema] · [Desktop design][s-dev] | **Released alpha.** One community model with channel membership, separate server profiles. [Community ADR][c-adr13] · [Release notes][c-change] | Optional multi-community instances are proposed. [#3017] · [Draft ADR-024][c-adr24] |
| Roles and moderation | **Shipped (alpha).** Server role unions, role/user private channel overrides, owner authority, kick and ban/unban. Plugin voice moderation can act via the SDK. Completeness of audit across all privileged actions is **unknown**. [Roles][s-roles] · [User routes][s-users] · [Voice SDK][s-plugin-voice] | **Released alpha.** Operator/member policy, channel access, approval and audit controls. Read release and ADR status before treating Permissions V2 as fully shipped. [ADR-014][c-adr14] · [Changelog][c-change] | Permissions V2 and expanded role/policy work are already tracked. [#2265] · [Permissions V2 design][c-perms] |
| Chat, files and discovery | **Shipped (alpha).** Channels, local DMs, threads, replies, reactions, pins, message search and local attachments. Link embeds have a hide/expand control in v0.0.34. Full-fidelity interoperability or competitor import is **unknown**. [README][s-readme] · [Message routes][s-messages] · [Data directory][s-data] · [Release][s-release] | **Released alpha.** Same core categories, with explicit group/person addressing inside channels and server-local DMs. [Feature inventory][c-readme] · [Manual][c-manual] | Preserve audience rules in new clients and designs. [Nets design][c-nets] · [#3003] |
| Voice and PTT | **Shipped (alpha).** mediasoup voice channels, in-app PTT, and global hold-to-talk on the documented Wayland desktop path. Windows/Linux browser Bridge is a separate release and trust path. The non-portal desktop shortcut is press-only, so global hold-to-talk there is **unsupported** by that path. [Voice routes][s-voice-routes] · [Desktop guide][s-desktop] · [Hotkeys][s-d-hotkeys] · [Bridge release][s-bridge-release] | **Released alpha** browser voice and in-focus PTT. Packaged native voice and global talk are in **preview** on supported paths. One documented COSMIC/XWayland verification. [Platform inventory][c-readme] · [Linux notes][c-linux] | Portal coverage and physical acceptance are existing work. [#2659] · [#2639] |
| Screen, camera and audio sharing | **Shipped (alpha).** Camera and screen share, optional VP8 simulcast and desktop system-audio paths. Browser capture depends on the chosen source and browser. Device-specific encoding, capture quality and echo are **unknown**. [Runtime][s-voice-runtime] · [Voice provider][s-voice-client] · [Audio guide][s-trouble] | **Released alpha** browser share and camera. Linux desktop share sound is in **preview**. Sending a share on the Windows preview is unavailable. [Feature and platform inventory][c-readme] | Quality and Linux share follow-ups already exist. [#1614] · [#2592] · [#2639] |
| Desktop builds and lifecycle | **Shipped (alpha).** x64 Windows installer/MSI, Intel and Apple silicon macOS, x64 Linux AppImage. Distinct server and desktop versions, with web fallback on bridge mismatch. The vendor describes unsigned Windows/macOS distribution. [Assets][s-d-assets] · [Packaging config][s-d-builder] · [Compatibility guide][s-desktop] | **Preview** Linux x64 DEB and unsigned Windows x64 package. **Validation** macOS Apple silicon CI build. Exact server match in alpha.32. [Platform inventory][c-readme] · [Changelog][c-change] | Independent compatibility and signed update pipeline. [#2147] · [#2895] · [ADR-022][c-adr22] |
| Mobile lifecycle | **Shipped (alpha)** responsive browser and PWA changes. **Planned** native mobile app, per product site. Store releases, background/lock voice, native push, incoming-call behavior and battery are **unknown**. The general FAQ's desktop statement conflicts with the separate desktop releases. [v0.0.34 notes][s-release] · [Homepage][s-home] · [FAQ][s-faq] · [Desktop release][s-d-release] | **Released alpha** foreground phone browser. **Preview** signed Android APK for channel voice/camera with optional UnifiedPush/ntfy in alpha.32. iOS native is future work, with Simulator CI. [Platform inventory][c-readme] · [Release notes][c-change] | Android Play readiness, shared React frontend and iOS work are tracked. [#2755] · [#3003] · [#3011] |
| Server switching and persistent auth | **Shipped (alpha).** Persistent per-server Electron partitions, background views, and opt-out auto-login on v0.0.34. Same-origin sessions and per-server bridge. Ten-server restoration, isolation under switching and OS vault guarantees are **unknown**. [Release][s-release] · [Server views][s-d-views] · [Server controller][s-d-controller] · [Client storage][s-storage] | **Released alpha.** Saved-server rail and kept sign-ins where supported. Browser sign-in is per address. Kept proof and role class affect privileged access. [Changelog][c-change] · [Tester guide][c-tester] · [ADR-012][c-adr12] | Persistent sign-in policy and recovery, keyring regression, browser persistence and inactive badges. [#2257] · [#2989] · [#2990] · [#2888] · [#2727] |
| Notifications and updates | **Shipped (alpha).** Desktop native notifications and tray, and optional per-category browser notification preferences. The desktop updater has download/install for eligible packages, AppImage on Linux and manual update on unsigned macOS. Mobile wake and exactly-once inactive notifications are **unknown**. [Preferences][s-storage] · [Notification bridge][s-d-views] · [Desktop guide][s-desktop] · [Updater][s-d-updater] | **Released alpha.** Per-channel levels/mutes, DM and missed-call alerts, desktop update notice. **Preview** opt-in Android push. [Changelog][c-change] | Secure automatic updates and inactive badges. [#2895] · [#2727] |
| Self-hosting and operations | **Shipped (alpha).** Standalone binary or Docker, embedded SQLite, local storage, built-in worker, HTTPS/proxy recipe and backup-before-upgrade. Evidence of validated HA, point-in-time recovery and comparable sizing is **unknown**. [Release][s-release] · [Data directory][s-data] · [Updating][s-update] · [Proxy][s-proxy] | **Released alpha.** Go/SQLite core, separate optional media, documented backup/off-site/restore and rollback. [ADR-002][c-adr2] · [Deployment][c-deploy] | Multi-community is proposed and gated after Alpha 33. [#3017] · [Sequencing][c-sequence] |
| Encryption and federation | **Documented.** HTTPS for public web deployment and DTLS-SRTP media to the server. Message and media E2EE are explicitly unsupported. The FAQ describes app database messages as stored in plaintext. Federation is **unknown** in the evidence reviewed. Multiple saved servers establish client-side aggregation. [Encryption FAQ][s-faq] · [Proxy][s-proxy] · [Desktop guide][s-desktop] | **Unsupported** under the current charter: E2EE and federation. [ADR-000][c-adr0] · [Feature inventory][c-readme] | Optional interop research only under current scope. [#758] · [Roadmap][c-road] |
| Bots, AI and MCP | **Shipped (alpha)** trusted plugins and marketplace. Listing examples include music, webhooks, soundboard and WHIP streaming. First-party governed MCP, scoped external agent identities, and built-in AI features are **unknown**. [SDK overview][s-plugin-overview] · [Security][s-plugin-security] · [Catalog][s-catalog] | **Released alpha** scoped MCP agent identities, approval objects and audit. A runtime adapter is available. [ADR-001][c-adr1] · [Changelog][c-change] | Consent-led LLM chatbot/voice design and webhook work are in the existing backlog. [ADR-023][c-adr23] · [#2915] · [#3036] |
| Explicit audiences, nets, translation and RPG | Private-channel ACLs and local DMs are **documented**. In-channel addressed text, tactical voice nets, first-party message translation, and tabletop/RPG integrations are **unknown** in the reviewed edition. [Roles and channel access][s-roles] · [Sharkord README][s-readme] · [Catalog][s-catalog] | **Released alpha** text nets/whispers and off-by-default chat translation with self-hosted LibreTranslate in web/desktop. Tabletop character tokens are explicitly out of the avatar design scope. A released first-party RPG integration is **unknown**. [Nets manual][c-manual] · [Translation release][c-change] · [Avatar design][c-avatars] | Layered voice nets and caption/translation designs are forward work. No committed RPG implementation was verified. [Roadmap][c-road] · [ADR-021][c-adr21] · [#786] |
| Adoption and business | **Documented.** MIT, free desktop/server and plugins, demo, free subdomain service, public project and registry contributions. Active installs and users, retention, revenue, funding and first-party paid hosting or enterprise support are **unknown**. [Licence][s-license] · [Homepage][s-home] · [Domains][s-domains] · [Marketplace][s-market] · [Contributing][s-contrib] | **Documented.** Self-hosted alpha. Conch Cloud is an optional service direction. Active use, financials and commercial traction are outside the evidence here. [Feature inventory][c-readme] | Existing self-hosted feature/limit work and owner decision on hosted support. [#1817] · [Roadmap][c-road] |

## Workstream 3 — positioning, switching costs and SWOT

**Documented.** Sharkord's public proposition is small-group voice/chat, free self-hosting and
extensions. It publishes a web demo and free DNS subdomains, and accepts pull requests in the main
project and plugin registry. Marketplace releases and named contributions show participation.
Repository stars, forks, release downloads and marketplace entries measure different kinds of public
activity. None is used here as a user count. The scope, pricing and economics of a first-party paid
hosting offer are unknown. [Homepage][s-home] · [Domains][s-domains] ·
[Contributing guide][s-contrib] · [Marketplace][s-market] · [Registry][s-registry]

**Inferred.** The onboarding promise competes directly with Conch's path from install to first
working call. Retaining a community across a switch depends on recreating roles, invites and
identities, preserving history and attachments, rebuilding favorite integrations and keeping people
signed in. A documented copy of a Sharkord data directory covers a Sharkord-to-Sharkord move.
Fidelity for a cross-product move is unknown. Compare switching effort as an operator/user journey
in #3016, with successful joining, permission verification and rollback measured alongside elapsed
time. [Data directory][s-data] · [Sharkord permissions][s-roles] · [Marketplace][s-market] ·
[Conch deploy guide][c-deploy] · [#3016]

| SWOT for Conch versus Sharkord | Assessment and evidence |
| --- | --- |
| Strengths | **Inferred.** The optional media boundary improves the ability to keep core chat up during a media outage. Explicit audiences, governed MCP, audited approvals, and optional self-hosted translation offer reasons to choose Conch for groups that need them. [ADR-002][c-adr2] · [ADR-001][c-adr1] · [Manual][c-manual] · [Changelog][c-change] |
| Weaknesses | **Inferred.** Exact-version pairing, preview reach, and inactive-server gaps add everyday friction when compared with Sharkord's independent desktop cadence and persistent origin partitions. Conch's broader permissions and agent controls need usable onboarding and clear administrator previews. [Conch release][c-release] · [Desktop design][s-dev] · [#2727] · [#2265] |
| Opportunities | **Inferred.** Tighten the install/restore story, measure actual resource needs, and prioritize the existing sign-in, compatibility, portal and Android work. Use successful governed integrations as examples once the chatbot and webhook work is released. [Deployment][c-deploy] · [#2257] · [#2147] · [#2659] · [#2755] · [#2915] · [#3036] |
| Threats | **Inferred.** Free packaging and a catalog of group-specific features can make Sharkord the easiest first choice. Chasing that catalog could consume Alpha 33 reliability time or compromise the approval boundary. Market share and migration intent are unknown. [Homepage][s-home] · [Catalog][s-catalog] · [Sharkord trust model][s-plugin-security] · [Conch sequencing][c-sequence] |

## Highest-value responses and roadmap horizons

Ranks, effort and risk are **inferred** priorities for owner review. Effort is the incremental work
or acceptance burden within each existing track. Impact reflects recurring user/operator friction
and risk reflects the security, distribution or reliability exposure.

| Rank and horizon | Opportunity and validation | Impact / effort / risk / urgency | Existing dependency and owner gate |
| --- | --- | --- | --- |
| 1 · Alpha 33 | Finish session reliability and per-server state. Use B9/B10 to validate restart, revocation, offline/keyring recovery, repeatable switching and inactive notices without mixing accounts. Sharkord supplies a different background-view design to compare. [Desktop controller][s-d-controller] · [Conch sequencing][c-sequence] | High / medium / high / immediate | [#2257] · [#2989] · [#2888] · [#2990] · [#2727]. ADR-012, role-promotion invalidation and security review. [ADR-012][c-adr12] · [#3025] |
| 2 · Alpha 33 reliability and follow-through | Advance secure updates and independent compatibility as a single user journey. Validate normal and interrupted upgrades across saved servers and test mismatched old/new pairs. Sharkord demonstrates fallback through the hosted web UI. Conch has a signed-feed design and its own pairing constraints. [Desktop bridge guide][s-desktop] · [Conch updates ADR][c-adr22] | High / high / high / immediate | [#2895] · [#2147]. Owner accepts compatibility and distribution trust, with update signing and rollback verification. [Desktop updates design][c-update-design] |
| 3 · Next platform acceptance lane | Apply B7/B8 to portal press/release and truthful screen-audio scope. Catch sticky transmit and accidental app/call audio, and quantify GPU use before choosing an encoder path. [Sharkord portal][s-d-portal] · [Audio limitations][s-trouble] · [Conch Linux design][c-share] | High / medium / medium / near | [#2659] · [#2592] · [#2639] · [#1614]. Physical Linux access and a reviewed capture-consent boundary. |
| 4 · Next mobile delivery lane | Validate foreground/background/lock and notifications on physical Android through B12. Use the shared frontend plan for parity and record iOS separately. Sharkord's responsive PWA is a comparable browser path. [Sharkord release][s-release] · [Conch mobile ADR][c-adr16] | High / high / medium / near | [#2755] · [#3003] · [#3011]. Physical devices, store readiness and mobile credential/push review. |
| 5 · Next measured operator release | Run B1–B6 and publish sizing, install-to-first-call, restart and restore findings when comparable. Explain the optional LiveKit boundary and disclose where footprints include different services. [Sharkord update guide][s-update] · [Conch deploy guide][c-deploy] | Medium–high / medium / low / near | [#3016] and approved isolated capacity. Require common fixture, release/digest logging and measured results before publishing claims. |
| 6 · Existing authorization work | Use the real-world role and plugin cases as prompts for testing permission preview and revocation across private visibility, role changes, invite lifecycle, and active media or plugin actions. [Sharkord roles][s-roles] · [v0.0.34 fixes][s-release] · [Conch permissions design][c-perms] | High / high / high / sequenced | [#2265] · [#3025]. ADR-014 and security reviewer for authorization changes, plus decision-time and cross-audience coverage. |
| 7 · After reliability | Demonstrate integrations already in scope through governed MCP, chatbots and webhooks. Use least-scope principals, explicit audiences and recorded approval paths, and assess the actual onboarding burden against the marketplace. [Plugin SDK][s-plugin-overview] · [Conch chatbot design][c-adr23] | Medium–high / medium–high / high / later | [#2915] · [#3036] · [#786]. Owner approval and security review for remote processing, voice, secrets and permission changes. |
| 8 · Evidence-triggered | Keep LiveKit as the comparison baseline. Revisit media architecture only if repeatable B5–B8 results show a material limitation on the same load, codec and capture path, with an identified cause and migration case. [Sharkord runtime][s-voice-runtime] · [Conch ADR-004][c-adr4] | Low now / high / high / conditional | [#3016] · [#1614]. ADR-000/004 and deployment invariants, dependency and licence review, explicit owner sign-off. |

**Commercial horizon (inferred).** Lead with reliable self-hosting, same-server governance and
measurable operational burden. Keep any optional hosting/support offer a separate owner decision
informed by real support cost, operator demand and retention. The evidence supports assessing the
experience through [#1817] and [#3016]. It cannot price a service or rank vendors by adoption.
[Sharkord homepage][s-home] · [Conch product direction][c-readme] · [Conch charter][c-adr0]

## Not run, open evidence and owner decisions

- **D1 — Alpha 33 sequencing.** Accept or amend priorities 1–2 within the existing epics. The
  existing post-Alpha-33 gate for multi-community work still applies. Any access-policy change
  requires owner-approved ADR scope and a security pass. Approval-path work additionally needs
  request → notify → resolve → audit end-to-end evidence and owner merge.
  [Alpha sequencing][c-sequence] · [ADR-000][c-adr0] · [Conch build rules][c-rules] · [#3017]
- **D2 — Benchmark approval.** Approve isolated disposable capacity and hardware separately. Start
  with B1, B9 and B10 to align with Fluxer's initial effort. Use B5–B8 for any media decision and
  B12 for a physical-device decision. Carry any shared fixture adjustments through [#3016], [#3013]
  and [#2140]. [Fluxer protocol][fluxer-plan]
- **D3 — Extension and reuse boundary.** Review any future extension or source reuse as its own
  decision. Establish dependency and licence provenance before reuse ideas become implementation.
  For agent authority, outbound processing or media access, use existing design and security gates.
  [Sharkord licence][s-license] · [Plugin trust][s-plugin-security] ·
  [Conch chatbot threat model][c-bot-threat] · [Conch charter][c-adr0]
- **D4 — Commercial and architecture decisions.** Decide the material performance and operator-cost
  threshold before spending on a new media or commercial track. Unknowns include exact desktop
  artifact checkout, measured single-worker limits, codec/acceleration on the target device, mobile
  lifecycle, keyring-at-rest guarantees, paid hosting and traction. [Desktop pipeline][s-d-workflow]
  · [Media limits][s-voice-runtime] · [Sharkord homepage][s-home] · [#3016]

## Appendix A — benchmark procedure

**All cases are not run.** This adapts [Fluxer Appendix A][fluxer-plan] case for case, including the
workload sizes and pass criteria. The refinements below close measurement ambiguities for all three
studies. Carry them through [#3016] before pooling results. The earlier Fluxer samples use the
conditions and limitations documented in that report.

### Rules and pins

- Use two equivalent disposable **2 vCPU / 4 GB RAM / 40 GB SSD** servers on the same hypervisor,
  Ubuntu 24.04 image and kernel, or matched isolated hosts. Use a separate **RTX 4090 Linux
  workstation** for sender video. Keep physical-client hardware constant within a comparison. Record
  CPU topology, memory limits, kernel, OS image, hypervisor/storage class, compositor, PipeWire and
  portal backend, GPU driver, renderer/encoder and client build. Use Pop!_OS 24.04 COSMIC Wayland
  and Fedora KDE Plasma Wayland, plus Windows 11, pinned Chrome/Firefox, and physical Android/iOS as
  available. Record macOS on available hardware as a separate platform row. Identify each row as
  physical, VM, emulator or simulator.
- Pin Sharkord v0.0.34 binary SHA or Docker platform digest, desktop v0.1.4 asset SHA and build
  provenance, and mediasoup 3.32.2/mediasoup-client 3.26.0. Pin Conch alpha.32 tag/commit, desktop
  package and Android APK digests, and LiveKit server/client versions from the deployment and lock
  inventory. For a multi-competitor comparison, pin the Fluxer and Stoat artifacts to the
  corresponding protocol records. Record the prior versions in B4. [Sharkord assets][s-assets] ·
  [Desktop assets][s-d-assets] · [Sharkord lockfile][s-lock] · [Conch release][c-release] ·
  [Conch LiveKit service][c-livekit] · [Fluxer pins][fluxer-plan] · [#2140]
- Use the same clean baseline, HTTPS proxy/certificate trust, quotas, active feature configuration
  and fixture hashes for both products. Disable optional plugins, translation and external push for
  the baseline, and log the exact settings. In the same capture cohort, match source content,
  capture surface, negotiated codec/profile, common bitrate cap, audio channels, resolution, frame
  rate, simulcast/layers, subscriber count and network. Record advertised limits separately from
  measured values. A product that will not negotiate the common configuration gets an **unavailable
  at matched setting** row, followed by any clearly labeled product-default run.
- Use the shared #3013 synthetic identities, message schedule and media files when the fixture set
  is approved. For each adapter keep one anonymous ID map, fixture checksum, fixed pseudorandom seed
  and event schedule. Use the product's normal public REST/tRPC/WebSocket or supported client path.
  Confirm the same role, invite policy, text channel audience and call participants. Drive load from
  separate clients. Establish a readiness condition against the documented health endpoint, then
  separately record first successful sign-in and voice readiness. Preload distributions for
  cold-start timing and report download/install time separately.
  [Fluxer fixtures and procedure][fluxer-plan] · [Sharkord update health check][s-update] ·
  [Conch deployment][c-deploy]
- Pin a common network edge and four fixed netem profiles on the test link covering clean, 50 ms
  RTT, 1% loss, and 3% loss with 30 ms jitter. Record actual bidirectional shaping, bandwidth,
  measured RTT, offered impairment and selected WebRTC transport. Randomize or alternate product
  order, reset state between repetitions, and record host contention and failed runs. Start with
  direct UDP and record other candidate/relay paths as separate variants. Timestamp with monotonic
  clocks, sampling aligned between sides.
- Run at least five repetitions per case and ten for latency cases, plus the B8 per-binding trials
  below. Report sample count, per-run results, median and p95 with the calculation method, including
  timeouts, retries and unavailable features. Use identical warm-up and recording windows. Sample
  CPU per core, cgroup memory, PSS/RSS, disk and egress. Separate baseline OS, proxy, container
  runtime, server/SFU and client trees. Suggested counters are `pidstat`, `smem`, cgroup memory,
  `iostat`, nftables, `tc netem`, WebRTC `getStats`, LiveKit metrics and Sharkord diagnostics. Use
  GPU engine/driver counters and browser media stats for encode. [Fluxer procedure][fluxer-plan] ·
  [Sharkord troubleshooting][s-trouble] · [Conch voice control plane][c-voice-design]
- Label a documented feature absent from the tested client **unsupported**, an infeasible equal
  config **unavailable**, a run with invalid instrumentation **invalid**, and a case not attempted
  **not run**. An emulator result never substitutes for physical acceptance. Use no live
  communities, real credentials, real user content or production endpoints.

### Cases

| ID | Case and shared procedure | Metrics and comparison rule | Status |
| --- | --- | --- | --- |
| B1 | Cold start and idle. Start from a fresh data directory on a cold page cache, sample once per second until healthy, then every 10 s for 10 min. Run chat-only and voice/search variants where supported. On Sharkord, a no-call baseline can still contain the worker. Keep that row distinct from Conch with LiveKit omitted. Run default stacks with no calls and with voice available. Use separate rows for configuring/search differences. | Time to HTTP healthy, first successful join, first media ready when configured, server/worker/edge CPU, RSS/PSS and cgroup memory, idle disk and egress. Five repetitions. Report medians and ranges without a capacity pass/fail. [Sharkord startup][s-start] · [Conch ADR-002][c-adr2] | Not run |
| B2 | Chat load. 50 synthetic users, aggregate 10 messages/s for 15 min, with clients subscribed and equivalent public protocol actions. Fixed text/size schedule and active membership. Record rejected or throttled messages and disconnections. | p50/p95 send-to-receive on receiver, responses/timeouts, server CPU/RSS and disk growth. Fluxer clean-network target p95 <250 ms. [Fluxer procedure][fluxer-plan] | Not run |
| B3 | Disk and egress. Read equivalent process/network/disk counters before and after B2 and B5. Report provisioned/install size, data/index or WAL, backup and optional-service bytes separately. | Used bytes, growth, transferred bytes and extrapolated egress/hour from measured windows. Show actual window and count proxy/SFU traffic once. [Fluxer procedure][fluxer-plan] | Not run |
| B4 | Restart and upgrade. Seed prior Sharkord v0.0.33 and Conch alpha.31, timestamp last success/down/healthy/resumed. Run a restart, supported manual forward upgrade and an isolated restore of the pre-upgrade snapshot with the previous artifact. Check fixture users, roles, messages, attachments and media rejoin. Compare desktop upgrade separately. | Downtime, operator steps, restore time, records and content hashes intact. Data loss fails. [Previous Sharkord release][s-prev] · [Updating][s-update] · [Conch deployment][c-deploy] | Not run |
| B5 | Concurrent voice. 10 then 25 headless client participants, each publishing matched Opus/channels/bitrate using synthetic audio. Measure fixed pairs with the same subscriber fan-out. Same 15-minute recording window as B2 as a harmonized proposal. If a pinned client is capped below the workload, record the limit and cap-specific results separately. | Server and SFU CPU/RSS, egress, concurrent send/receive counts, jitter, loss, RTT from stats, and true audio delay from reproducible injected/received waveform correlation on a common clock (or calibrated/acoustically looped round trip, clearly labeled). Report latency and loss by profile with a quiet baseline. [Fluxer procedure][fluxer-plan] · [Sharkord transport][s-voice-runtime] | Not run |
| B6 | Recovery. During B5, interrupt the shaped link for 5 s, restore it and separately restart the server. Record link-restored/server-ready to first decoded and stable audio, route changes, rejoin/re-auth and any effect on chat. For a distinct fault-containment variant, interrupt the media service/worker alone. | Median and p95 recovery, attempts, failed recoveries and collateral chat outage. Label transport outage, app restart and media-only failure separately. [Fluxer procedure][fluxer-plan] · [Worker behavior][s-worker] · [Conch ADR-004][c-adr4] | Not run |
| B7 | Screen share. Reuse the fixed game-like clip and synced visible frame counter/audio marker at **1080p60 and 4K60**. Compare software and RTX 4090 hardware encode where exposed. Use a matched AMD/Intel VA-API pair when available, with separate hardware cohorts. Use the same audio marker and capture surface, a single reference viewer and the same thresholds before any fan-out run. Record a clean and impaired path, plus negotiated codec/layers. | Observed source and rendered FPS/resolution/bitrate, glass-to-glass delay from the frame marker on a common timebase, sender encode time/CPU/GPU, viewer/client RSS, low-throughput stalls and shared-audio presence. Report advertised versus observed, requested versus confirmed encoder, and dropped/repeated frames. [Fluxer procedure][fluxer-plan] · [Sharkord capture][s-d-views] · [Conch released share settings][c-readme] | Not run |
| B8 | PTT and share audio. On physical COSMIC and KDE Wayland test keyboard and mouse bindings, focus on a game/native app, switch focus/server while held, and release. Test full-display and single-window video with distinguishable target, unrelated app and call tones. Repeat suitable subcases on Windows and Chromium/Firefox. Keep the separate browser Bridge off in the desktop cohort and label a Bridge cohort separately. | Key-down to first transmit, key-up to silence, binding conflicts, stuck-transmit failures and captured/omitted tone IDs. The Fluxer criterion requires transmit within 150 ms and stop on release in 20 of 20 attempts per binding/platform. Keep OS/runtime/capture choices separate. [Fluxer procedure][fluxer-plan] · [Sharkord shortcut guide][s-desktop] · [Conch Linux guidance][c-linux] | Not run |
| B9 | Ten independent local servers per product, one synthetic member plus a fixture poster per origin, using the same ten-server sign-in profile. Restart the app five times, visit all ten, measure at least 20 timed switches, send unique mentions to each inactive origin plus an active control, and check marker isolation, sign-out and revocation. Test real minimized/hidden state, and verify the active notification positive control before scoring inactive delivery. Record instances' footprint independently of desktop. | Restore count/time, click-to-authenticated/connected and click-to-paint, notification latency/dedup/routing, wrong-origin markers, retry count and server/desktop memory. Pass if all ten restore without re-sign-in and every eligible mention maps once to the right server. If ten instances exceed the baseline, record resource-limit outcome and run the same ten-origin profile on approved distributed or larger infrastructure as a separately labeled cohort. [Fluxer procedure and B9 limitations][fluxer-plan] · [Sharkord controller][s-d-controller] · [#2727] | Not run |
| B10 | Keyring outage. Start with restored B9 profile. In disposable sessions only, test locked and absent at start, then locked and restarted mid-session, followed by a healthy relaunch. Where a product uses browser storage, test the equivalent loss/reavailability of OS keyring service while recording the actual store path type as a capability. A product lacking a keyring dependency may still run the lifecycle cohort. | Saved-session count before/during/after, switch/restore and error UX, re-auth count and revocation. Pass if no valid saved sign-in is destroyed by transient unavailability. Surviving the outage alone cannot establish credential protection at rest. [Fluxer B10][fluxer-plan] · [Sharkord storage][s-storage] · [#2990] | Not run |
| B11 | Desktop startup and responsiveness. On the same client, relaunch from equivalent ten-server profiles, idle 10 min and switch channels. Record background views and memory use as real costs. Also retain a separately labeled one-server control. | Process-tree RSS/PSS, GPU process memory if available, start-to-ready, input-to-paint and B9 notification readiness. [Fluxer procedure][fluxer-plan] · [Sharkord view management][s-d-views] | Not run |
| B12 | Physical phone lifecycle. Android with/without Google services, browser/PWA for both products, native preview as a separate Conch path, iOS Safari where available and any simulator in its own row. Equal screen brightness, radios and starting battery band. Log device OS, app/browser, energy baseline and push service. Run a fixed background/lock dwell, deliver a synthetic notification, wake, rejoin and inspect mic state. Use `adb dumpsys batterystats` and documented iOS tools where available. | Battery per hour, notification delivery/delay, reconnect after lock, mic release and any transmit while locked. Transmit while locked fails. Report unavailable native/push capabilities explicitly, and retain battery and notifications as separate measurements. [Fluxer procedure][fluxer-plan] · [Sharkord PWA release][s-release] · [Conch Android preview][c-release] | Not run |

### Results format and cleanup

For every future run record a manifest with run ID, case/profile, product/releases/digests, fixture
hash, repetitions, hardware class, endpoints by anonymous role, actual quality/settings and
limitations. Retain raw sanitized rows such as `case,variant,rep,metric,value,unit,status` plus
network and media counters and normalized event times. Save screenshots/trace evidence for
visibility and mic checks if approved. Strip credentials, actual addresses, names and machine
identifiers before publishing. Record cleanup of disposable volumes, client profiles, fixture
identities and push registrations. Cost and capacity remain owner decisions.
[Fluxer procedure][fluxer-plan] · [#3016]

B1/B2/B3/B11 cover idle, load, disk, egress and client footprint. B5/B6 cover audio, loss and
recovery. B7/B8 cover streaming, acceleration, audio scope and PTT. B9/B10 cover sessions,
isolation, notifications and keyring failure. B4 and B12 cover operation and physical mobile
lifecycle. The explicit B1 capability split, B9 active-control requirement and B10
credential-storage caveat preserve the Fluxer case numbering and pass criteria while recording
differences in what each product can exercise. [Fluxer procedure and prior run][fluxer-plan]

[s-readme]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/README.md
[s-arch]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/AGENTS.md
[s-dev]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/DEVELOPMENT.md
[s-license]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/LICENSE
[s-contrib]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/CONTRIBUTING.md
[s-build]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/build/build.ts
[s-build-helpers]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/build/helpers.ts
[s-dockerfile]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/Dockerfile
[s-server-manifest]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/package.json
[s-client-manifest]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/client/package.json
[s-sdk-manifest]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/packages/plugin-sdk/package.json
[s-sdk]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/packages/plugin-sdk/src/index.ts
[s-lock]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/bun.lock
[s-start]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/index.ts
[s-db]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/db/index.ts
[s-schema]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/db/schema.ts
[s-migrate]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/db/migrate.ts
[s-worker]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/utils/mediasoup.ts
[s-config-source]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/config.ts
[s-voice-runtime]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/runtimes/voice.ts
[s-voice-routes]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/voice/index.ts
[s-voice-join]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/voice/join.ts
[s-voice-quality]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/voice/set-consumer-quality.ts
[s-voice-client]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/client/src/components/voice-provider/index.tsx
[s-voice-helpers]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/client/src/components/voice-provider/helpers.ts
[s-trpc-client]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/client/src/lib/trpc.ts
[s-storage]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/client/src/helpers/storage.ts
[s-channel-auth]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/db/queries/channels.ts
[s-messages]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/messages/index.ts
[s-search]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/messages/search.ts
[s-invites]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/invites/index.ts
[s-users]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/routers/users/index.ts
[s-plugin-loader]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/apps/server/src/plugins/index.ts
[s-bridge-contract]: https://github.com/Sharkord/sharkord/blob/861725e8368a5a88f439d767d118985384dc44ec/packages/shared/src/desktop.ts
[s-d-workflow]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/.github/workflows/desktop-release.yml
[s-d-manifest]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/package.json
[s-d-builder]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/electron-builder.yml
[s-d-lock]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/bun.lock
[s-d-controller]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/servers/server-controller.ts
[s-d-views]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/views/server-views.ts
[s-d-hotkeys]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/hotkeys/global-hotkeys.ts
[s-d-portal]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/hotkeys/portal-shortcuts.ts
[s-d-gpu]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/startup/apply-gpu-encoding-setting.ts
[s-d-chromium]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/startup/enable-chromium-features.ts
[s-d-updater]: https://github.com/Sharkord/sharkord/blob/f794ac026f570b2c064ddfd92a6e977083e58c76/apps/desktop/src/main/updater/auto-updater.ts
[s-home]: https://sharkord.com/
[s-desktop]: https://sharkord.com/docs/desktop-app
[s-bridge]: https://sharkord.com/docs/bridge
[s-owner]: https://sharkord.com/docs/introduction/owner-permissions
[s-config]: https://sharkord.com/docs/configuration
[s-proxy]: https://sharkord.com/docs/https/behind-a-proxy
[s-oidc]: https://sharkord.com/docs/oidc
[s-update]: https://sharkord.com/docs/updating
[s-data]: https://sharkord.com/docs/data-dir
[s-faq]: https://sharkord.com/docs/common-questions
[s-trouble]: https://sharkord.com/docs/troubleshooting
[s-roles]: https://sharkord.com/docs/administration/roles-permissions
[s-domains]: https://sharkord.com/docs/domains
[s-license-doc]: https://sharkord.com/docs/license
[s-catalog]: https://sharkord.com/plugins
[s-plugin-overview]: https://sharkord.com/docs/plugins/overview
[s-plugin-security]: https://sharkord.com/docs/plugins/security
[s-plugin-install]: https://sharkord.com/docs/plugins/installation
[s-market]: https://sharkord.com/docs/plugins/marketplace
[s-plugin-voice]: https://sharkord.com/docs/plugins/voice
[s-plugin-api]: https://sharkord.com/docs/plugins/api-reference
[s-release]: https://github.com/Sharkord/sharkord/releases/tag/v0.0.34
[s-prev]: https://github.com/Sharkord/sharkord/releases/tag/v0.0.33
[s-commit]: https://github.com/Sharkord/sharkord/commit/861725e8368a5a88f439d767d118985384dc44ec
[s-assets]: https://github.com/Sharkord/sharkord/releases/expanded_assets/v0.0.34
[s-d-release]: https://github.com/Sharkord/sharkord-desktop/releases/tag/v0.1.4
[s-d-assets]: https://github.com/Sharkord/sharkord-desktop/releases/expanded_assets/v0.1.4
[s-d-commit]: https://github.com/Sharkord/sharkord/commit/f794ac026f570b2c064ddfd92a6e977083e58c76
[s-d-release-commit]: https://github.com/Sharkord/sharkord-desktop/commit/a0b6d24069b069d377a8a97baad6a4fcbc71e401
[s-oidc-fix]: https://github.com/Sharkord/sharkord/pull/1070
[s-registry]: https://github.com/Sharkord/plugins
[s-bridge-release]: https://github.com/Sharkord/bridge/releases/tag/v0.1.3
[c-release]: https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32
[c-main]: https://github.com/njdaniel/conch/commit/7fff976c6960b3e2b3bc42fa008912adf1012312
[c-change]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/CHANGELOG.md#010-alpha32---2026-12-15
[c-readme]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/README.md
[c-livekit]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/ops/deploy/livekit.service
[c-web-package]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/web/package.json
[c-manual]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/manual.md
[c-linux]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/desktop/linux.md
[c-tester]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/alpha-tester-guide.md
[c-adr1]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-001-mcp-native-architecture.md
[c-adr2]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-002-single-binary-sqlite.md
[c-adr4]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-004-voice-via-livekit.md
[c-adr6]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-006-rust-voice-client.md
[c-adr7]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-007-client-interfaces.md
[c-adr13]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-013-one-community-model.md
[c-adr14]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-014-fixed-roles-configurable-permissions.md
[c-adr21]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/docs/adr/ADR-021-optional-translation-providers.md
[c-road]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/ROADMAP.md
[c-rules]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/CLAUDE.md
[c-deploy]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/deploy.md
[c-adr0]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-000-charter.md
[c-adr12]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-012-optional-operator-totp.md
[c-adr16]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-016-mobile-app.md
[c-adr22]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-022-desktop-updates.md
[c-adr23]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/ADR-023-server-chatbots.md
[c-adr24]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/adr/drafts/ADR-024-multi-community-instances.md
[c-avatars]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/avatars.md
[c-voice-design]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/voice-control-plane.md
[c-share]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/linux-share-audio.md
[c-nets]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/nets-and-whispers.md
[c-update-design]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/desktop-updates.md
[c-sequence]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/multi-community/09-roadmap.md
[c-perms]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/permissions-v2/03-design.md
[c-bot-threat]: https://github.com/njdaniel/conch/blob/7fff976c6960b3e2b3bc42fa008912adf1012312/docs/design/server-chatbots-threat-model.md
[m-scale]: https://mediasoup.org/documentation/v3/scalability/
[m-rtp]: https://mediasoup.org/documentation/v3/mediasoup/rtp-parameters-and-capabilities/
[m-license]: https://raw.githubusercontent.com/versatica/mediasoup/3.32.2/LICENSE
[m-client-license]: https://raw.githubusercontent.com/versatica/mediasoup-client/3.26.0/LICENSE
[v-license]: https://raw.githubusercontent.com/Vencord/venmic/v7.2.5/LICENSE
[l-sfu]: https://docs.livekit.io/reference/internals/livekit-sfu/
[fluxer-plan]: fluxer-competitive-analysis.md#appendix-a-benchmark-procedure
[#3015]: https://github.com/njdaniel/conch/issues/3015
[#2141]: https://github.com/njdaniel/conch/issues/2141
[#3016]: https://github.com/njdaniel/conch/issues/3016
[#3013]: https://github.com/njdaniel/conch/issues/3013
[#2140]: https://github.com/njdaniel/conch/issues/2140
[#3025]: https://github.com/njdaniel/conch/issues/3025
[#2147]: https://github.com/njdaniel/conch/issues/2147
[#2257]: https://github.com/njdaniel/conch/issues/2257
[#2989]: https://github.com/njdaniel/conch/issues/2989
[#2727]: https://github.com/njdaniel/conch/issues/2727
[#2659]: https://github.com/njdaniel/conch/issues/2659
[#2639]: https://github.com/njdaniel/conch/issues/2639
[#3036]: https://github.com/njdaniel/conch/issues/3036
[#1614]: https://github.com/njdaniel/conch/issues/1614
[#2990]: https://github.com/njdaniel/conch/issues/2990
[#2915]: https://github.com/njdaniel/conch/issues/2915
[#2888]: https://github.com/njdaniel/conch/issues/2888
[#2265]: https://github.com/njdaniel/conch/issues/2265
[#3003]: https://github.com/njdaniel/conch/issues/3003
[#2592]: https://github.com/njdaniel/conch/issues/2592
[#2895]: https://github.com/njdaniel/conch/issues/2895
[#2755]: https://github.com/njdaniel/conch/issues/2755
[#3011]: https://github.com/njdaniel/conch/issues/3011
[#3017]: https://github.com/njdaniel/conch/issues/3017
[#758]: https://github.com/njdaniel/conch/issues/758
[#786]: https://github.com/njdaniel/conch/issues/786
[#1817]: https://github.com/njdaniel/conch/issues/1817
