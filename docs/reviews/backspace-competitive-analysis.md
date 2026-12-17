# Backspace competitive analysis

[#3014] · [Parent #2141][#2141] · 2026-12-17 · Desk research for the shared
[#3016] comparison, alongside [Fluxer #3013][#3013] and [Stoat #2140][#2140].

**Every benchmark case is unrun.** This review used public sources and
static repository inspection. It involved no product installation, sign-in,
infrastructure provisioning, or physical device tests.

## Evidence labels

- **Documented (project)** means an official product, operator, legal or release
  statement. A published asset supports availability for download.
- **Documented (source)** means a checked implementation or design at the cited
  revision. It establishes what the code requests or implements. Runtime behavior
  and performance require measurements.
- **Observed** is reserved for tests actually performed in this review. There
  are no product observations. A release note, source test or issue report
  remains documentary evidence.
- **Inferred** identifies a conclusion drawn from cited evidence, including the
  recommendations and SWOT. **Unknown** means the evidence reviewed cannot settle
  the question. Missing documentation alone does not establish unsupported
  status. **Unsupported** denotes an explicit product or platform restriction.
  **Preview** and **planned** denote stated availability tiers.

## Pinned sources

All sources linked in this report, including mutable official pages and tickets,
were read on **2026-12-17**. Backspace source links use the release tag below
unless marked otherwise. Relative Conch links and internal source references
use the development pin. Released Conch claims use the tagged changelog,
README, or release assets.

| Source | Release or source revision | What it establishes |
| --- | --- | --- |
| Backspace stable | `v1.12.0`, published 2026-11-25, `068c6a137c4a15e7702683070f08b79e209432f2` | Server and desktop release. [Release][B-release] · [Commit][B-tag] · [Assets][B-assets] · [OCI package][B-image] |
| Backspace main | `c3290e3c8c1077dbaefc71d215113406096eaafe`, 2026-11-25 | Public default-branch history shows the post-release metadata change. Stable comparisons below use the tag. [History][B-history] · [Commit][B-main] |
| Backspace website and public metrics | Website undated. The project dashboard snapshot is dated 2026-12-16. | Claims about availability, quality and project activity. [Site][B-site] · [Insights][B-insights] |
| Conch released | `v0.1.0-alpha.32`, `b1084dd62eb6c313dce1e4c532741e3020c17473`, changelog dated 2026-12-15 | Published alpha and platform previews. [Release][C-release] · [Tagged README][C-readme] · [Tagged changelog][C-changelog] |
| Conch development | `7fff976c6960b3e2b3bc42fa008912adf1012312`, 2026-12-17 | Source and designs. Inclusion on main does not establish released availability. [Commit][C-main] · [Roadmap](../../ROADMAP.md) · [Platform status](../platforms.json) |
| Fluxer comparator | #3013 pins release `fluxer-release@2026.1217.10828` and source `73f52a332d410bdb102bb266075560c2af54d987`. Use the separate run manifest for replication of its earlier desktop/server runs. | Use the #3013 procedure and exact fixtures. Reconfirm build, SFU and codec before collecting a matched result. [Release][F-release] · [Commit][F-main] · [Report](fluxer-competitive-analysis.md#appendix-a-benchmark-procedure) · [Run pins](fluxer-benchmarks/pins.json) |

### Licence and commercial terms

**Documented.** Backspace declares **AGPL-3.0-only**. The licence text sets
conditions on conveying copies and modified versions, including preservation of
notices and provision of corresponding source as applicable. Under §13, a
modified version that supports remote network interaction must prominently offer
its remote users the corresponding source of that version. Backspace exposes a
source URL and build commit in instance metadata. Commercial use under the
AGPL is permitted under its terms. [Licence][B-license] · [README licence][B-readme] · [API metadata][B-api]

**Documented.** The commercial notice advertises individually negotiated scope,
term, price and optional support, warranty or indemnity. The page is
informational. Grant and terms depend on a signed agreement. The CLA leaves
contributors' copyright with them and broadly grants the maintainer exclusive
rights with a licence back, including a fallback where exclusivity is limited.
The Backspace name, logo and app icons are excluded from both licence grants.
Bundled third-party components keep their own terms. [Commercial terms][B-commercial] · [CLA][B-cla] · [Notices][B-notice]

**Inferred.** Any proposed reuse needs an owner decision and a licence review
covering the specific component, distribution or network-use model, notices,
third-party terms and marks before work begins. Comparative ideas in this
report are proposals for Conch's own implementation. This report contains no
copied code, artwork or assets. [Backspace licence][B-license] · [Conch licence][C-license] · [Charter](../adr/ADR-000-charter.md)

## Executive summary

1. **Documented.** Backspace ships a TypeScript web and Electron client backed
   by Fastify, SQLite and optional LiveKit. Its Compose and operator tooling
   address deployment, backup and proxy configuration. Conch already has the
   same broad SQLite and optional-SFU shape with a single Go core and its own
   native media paths. Equal resource and recovery measurements are unknown.
   [Backspace Compose][B-compose] · [Backspace server manifest][B-server] · [Conch deployment ADR](../adr/ADR-002-single-binary-sqlite.md)
2. **Documented.** The 4K/120 headline describes an available request whose
   defaults an operator can constrain. The encoder, network, SFU subscription,
   decoder and display each determine how much of it reaches a viewer.
   Sustained 4K/120, achievable fan-out, hardware utilization and the effect on
   voice are unknown. [Backspace site][B-site] · [Share source][B-share] · [Presets][B-constants] · [WebRTC statistics][W-stats]
3. **Documented.** Backspace ships explicit peer federation for social and DM
   traffic. Access to another instance's spaces uses a second account and a
   direct connection to the space's server. A federated call can place both
   parties on one instance's SFU. These flows create different data and trust
   boundaries. [Server federation][B-fed] · [Client federation][B-client-fed] · [DM calls][B-dm-calls]
4. **Inferred.** The immediate Conch opportunity is reliable sign-in,
   compatibility and notifications across independently operated servers, plus
   reproducible media diagnostics. Those needs already have owners and tickets.
   Cross-server DM replication, identity federation and a 120 fps target need
   their own evidence and decisions. Keep Alpha 33 reliability first.
   [#2257] · [#2989] · [#2727] · [#2147] · [#1614] · [#758] · [Multi-community sequencing](../design/multi-community/09-roadmap.md)
5. **Documented.** Backspace offers a free self-hosted edition and a negotiable
   commercial licence. Public releases and cumulative artifact downloads show
   distribution activity. Active users, active independent installations,
   retention, commercial contracts, hosting cost and profitability are unknown.
   [Readme][B-readme] · [Commercial terms][B-commercial] · [Insights][B-insights]

## Workstream 1 — Repository teardown

### Architecture and operation

| Area | Backspace v1.12.0 | Evidence |
| --- | --- | --- |
| App and frontend | **Documented (source).** pnpm monorepo with shared TypeScript types and constants. React 18.3, Vite 8.3 and Zustand 5 manifest ranges. Desktop packages the web UI in Electron 43.8.x with preload IPC, a tray, deep links and native desktop integrations. The phone path is a responsive PWA. | [Web manifest][B-web] · [Desktop manifest][B-desktop-pkg] · [Desktop design][B-desktop] · [Lockfile][B-lock] |
| Server and real-time | **Documented (source).** Node 24.22.3 and Fastify 5.12.8 serve the built client and REST API. Authenticated JSON WebSockets handle chat and presence. LiveKit signaling/media uses a separate connection. Each instance owns its data and connects directly to configured peers. | [Dockerfile][B-docker] · [Lockfile][B-lock] · [Entrypoint][B-entry] · [WebSocket][B-ws] · [Federation][B-fed] |
| Storage and search | **Documented (source).** Drizzle over `better-sqlite3`. SQLite stores accounts, spaces, permissions, messages and federation data. Uploads are files on disk with metadata in SQLite, and resumable uploads use tus. Search in the tagged implementation is permission-scoped SQLite substring matching. The published Compose core uses local storage and a proxy. | [Database][B-db] · [Uploads][B-uploads] · [Search][B-search] · [Compose][B-compose] |
| Auth and transport | **Documented.** Passwords use bcrypt and sessions use instance-signed HS256 JWTs (30-day default). Auth checks password-change revocation and account state. The WebSocket uses an auth message. Admin enrollment, registration controls and invite flow are documented. MFA, WebAuthn and enterprise SSO availability at this tag are **unknown**. | [Auth][B-auth] · [API][B-api] |
| Deployment | **Documented.** OCI images are published for amd64 and arm64. Installer paths cover bundled Caddy, an operator proxy, or a tunnel. The optional LiveKit SFU is pinned to v1.9.11 and bundled Caddy to 2.11.1. The tunnel installer mode disables voice. The proxy path needs HTTPS and WebSocket forwarding, and a working media instance also needs ICE reachability. | [Release][B-release] · [Package][B-image] · [Deployment][B-deploy] · [Compose][B-compose] |
| Upgrade, backup and rollback | **Documented.** The updater checks health and can restore its previous app image. Built-in SQLite snapshots are taken on demand, before migrations and on a default daily schedule. A restore may need a compatible DB snapshot plus matching uploads, configuration and keys. The optional offsite hook ships a DB snapshot on a best-effort basis. v1.12.0 adds explicit proxy-trust configuration and no new database migrations. Measured restore time and data loss under a live failure are **unknown**. | [Release upgrade note][B-release] · [Backup script][B-backup] · [Updater][B-update] · [Deployment][B-deploy] |
| Proxy and abuse controls | **Documented.** The server restricts which proxy forwarding information it trusts. Its CORS posture supports cross-origin bearer-authenticated clients without credentialed CORS. Separate per-instance permission and federation controls apply. [Security policy][B-security] describes private reporting and supported versions. An independent security certification or audit result is **unknown**. | [Release][B-release] · [Server entrypoint][B-entry] · [Auth][B-auth] · [Federation][B-fed] |
| Deployment footprint | **Inferred.** Embedded SQLite and on-disk uploads avoid separately deployed database and object-storage processes in the default topology. Node, the proxy, and optional LiveKit still count toward the server budget. Capacity, CPU, RSS, disk growth, egress and any comparative advantage are **unknown** pending B1–B6. | [Compose][B-compose] · [Database][B-db] · [Conch deployment ADR](../adr/ADR-002-single-binary-sqlite.md) |

### Shipped, preview, planned and unsupported

| Surface | State at the reviewed pin | Evidence |
| --- | --- | --- |
| Browser and desktop distribution | **Shipped (documented).** Browser UI and installers for Windows x64/arm64, macOS Intel/Apple Silicon, and Linux x64/arm64 (DEB and AppImage). Flatpak has a documented packaging path. Installer availability does not establish each capture or update path's support. | [Assets][B-assets] · [Desktop design][B-desktop] |
| Mobile | **Shipped (documented)** as browser/PWA. Native Android and iOS store apps are **planned**, with no published release date in the reviewed source. Sustained background or lock-screen calls and battery behavior are **unknown**. | [README][B-readme] · [Mobile voice design][B-voice] · [Assets][B-assets] |
| High-frame-rate screen shares | **Shipped setting (documented source).** 120 fps and 2160p appear in the quality presets, subject to operator limits. Achieved output is **unknown**. | [Presets][B-constants] · [Share source][B-share] · [Voice design][B-voice] |
| Federation | **Shipped (documented).** Explicit pairing, social/DM relay and remote-space client access. Federation with a port in the configured public domain is **unsupported**. | [Readme][B-readme] · [Federation][B-fed] · [Client federation][B-client-fed] |
| Client parity | **Planned (documented)** for the desktop listener-mode affordance when mic permission is denied. No commitment on delivery date is established here. Conch native Linux/Windows desktop and Android are **technical previews** in alpha.32, macOS is validation and iOS is planned. | [Voice design][B-voice] · [Conch platform matrix](../platforms.json) · [Conch release][C-release] |

### Media and what the 4K/120 setting does

**Documented (source).** Local channel admission and track permissions are
checked by Backspace's application server, which issues a room token. Clients
connect to the selected LiveKit SFU over WebRTC. Voice, camera and screen
publications are separate. The locked dependencies are LiveKit JS 2.22.3 and
Electron 43.8.13, and the Compose SFU is v1.9.11. Camera uses a separate
720p30 H.264 target at 2 Mbps. Share audio is a separate stereo track using
the 128 kbps music preset with DTX and RED disabled. [Voice design][B-voice] · [Room client][B-room] · [Compose][B-compose] · [Lockfile][B-lock]

**Documented (source).** A clean instance allows up to 1080p60 with a 20 Mbps
ceiling. The operator must enable 1440p, 2160p and 120 fps and set a ceiling
of at least 45 Mbps to exercise all default matrix cells below. A 20 Mbps
ceiling can also constrain an allowed higher mode. The client asks for ideal
capture dimensions and frame rate, applies settings and uses sender encoding
bounds. The following VP9-labelled targets are video-only settings in decimal
Mbps. Sustained throughput and link capacity require measurement.
[Schema defaults][B-settings] · [Share source][B-share] · [Preset table][B-constants]

| Requested resolution | 30 fps | 60 fps | 120 fps |
| --- | ---: | ---: | ---: |
| 720p | 3 | 4 | 6 |
| 1080p | 6 | 8 | 12 |
| 1440p | 10 | 14 | 22 |
| 2160p (4K) | 20 | 28 | 45 |

**Documented (source).** VP9 is the default screen codec choice, H.264 is a
choice, and the client configures a capped VP8 backup path for receivers that
need it. The primary screen publication has simulcast disabled. Backspace
enables adaptive stream and dynacast and viewers select the share to watch.
The share path applies motion/detail hints and quality-dependent degradation
preferences. A hardware-override path rewrites the H.264 profile in the SDP,
and diagnostics can report the negotiated codec or a software OpenH264
encoder. Real encoder/decoder selection, acceleration on NVIDIA, Intel/AMD
or Apple hardware, profile limits, packet-loss behavior and delivered quality
are **unknown**. Record the primary and backup paths separately.
[Share source][B-share] · [H.264 override][B-hw] · [Room client][B-room] · [LiveKit track guidance][LK-media]

| Platform or stage | Documented path and evidence gap |
| --- | --- |
| Windows desktop | Electron capture. The documented Windows 11 loopback can exclude Backspace audio. Windows 10 uses loopback that can include its playback. Physical quality, capture combinations and PTT timing are **unknown**. [Voice design][B-voice] · [Desktop design][B-desktop] |
| macOS desktop | The project documents Core Audio Tap on macOS 14.2+ with own-audio exclusion, a path with own audio on macOS 13–14.1, and no supported Backspace loopback path on macOS 12 and older. Hardware encode/decode and screen-capture ceiling are **unknown**. [Voice design][B-voice] · [Desktop design][B-desktop] |
| Linux desktop | Electron/PipeWire capture and optional venmic application audio. A whole-system loopback fallback applies where available. Wayland global PTT uses the desktop GlobalShortcuts portal with press/release and release on session loss. The keybind path disables local handling on Wayland. Other desktop paths use native hooks. The exact COSMIC/KDE behavior and encode/decode path are **unknown**. [Voice design][B-voice] · [Desktop design][B-desktop] · [Portal source][B-portal] |
| Browser/PWA | Browser-supplied capture and per-surface audio availability. Backspace docs claim Android Chrome sending, while Chromium's pinned handler explicitly rejects display capture on Android. Mark that Chromium build **unsupported** as a sender and Backspace behavior on other Android builds **unknown**. Backspace documents iOS limitations. Newer iOS playback, capture and lock behavior require physical validation. [Voice design][B-voice] · [Chromium handler][Chromium-display] · [Safari 27 notes][Safari-27] |
| Output pipeline | Capture constraints are a request. Record actual track settings and unique source frames, outbound encoded dimensions/frames/bitrate, SFU-selected streams, receiver dimensions/bytes/decoded frames, and unique frames presented on the display. The app's candidate-pair RTT is a network statistic. Use optical and acoustic measurements for end-to-end latency. [Share source][B-share] · [Track statistics source][B-track-stats] · [WebRTC statistics][W-stats] |

**Inferred.** At a hypothetical sustained 45 Mbps per full-quality subscriber,
one viewer would account for about 20.25 GB of video egress per hour, and nine
would require 405 Mbps of SFU video egress before audio and protocol overhead.
Compute real egress from delivered track and interface counters. A lower
resolution, stopped subscription, backup codec or TURN relay changes the
accounting. Sender capture overhead and receiver decode/presentation need
their own measurements. Run voice and screen audio together in B7 to learn
whether high-motion sharing consumes the margin voice needs.
[Backspace presets][B-constants] · [Room client][B-room] · [LiveKit track guidance][LK-media]

### Federation and trust boundaries

| Question | Documented Backspace behavior and evidence gaps |
| --- | --- |
| Peering and discovery | Direct HTTPS peering is the deployment model. Backspace exchanges pairwise HMAC-SHA256 secrets, checks signed origin and sender attribution, and supports replay controls, rotation and administrative revocation. Initial peering is IP-rate-limited. The documented default can auto-accept peer requests. Operators can require explicit approval. The optional Outer Space directory is a separate index of deliberately listed public metadata. Destination policy still controls admission. [Federation][B-fed] · [Directory][B-directory] |
| Identity and sign-in | A home identity is scoped to its instance. Remote space access uses a real local account on the destination. A home-issued per-destination credential narrows the newer login flow, while the docs describe migration and legacy hash exposure. Remote JWTs are origin-indexed and kept in client local storage, with parallel restore and explicit offline or expired states. The home registry carries metadata and topology. Cross-device background reliability, secure OS-vault equivalence and switching among multiple independent home identities are **unknown**. [Auth][B-auth] · [Client federation][B-client-fed] |
| Spaces, chat and membership | Remote spaces use direct API/WS connections to the authoritative instance, which applies joins, roles, channel visibility, sanctions and bans. That is how remote channel chat and channel voice work. Space and channel history stay with their owning instance in this architecture. Friends, relationship presence, one-to-one DMs, and eligible group-DM membership, content and mutations can travel through peer relays. [Client federation][B-client-fed] · [Spaces][B-spaces] · [Permissions][B-perms] · [Federation][B-fed] |
| Copies, files and privacy | Recipient homes can persist DM replicas. Attachments may be downloaded to a recipient instance subject to its limits, or presented via a remote URL. Receiving code reads relayed DM content and stores it with `encryptionVersion: 0`. HMAC authenticates peer requests. It provides no content confidentiality from the receiving operator. Guaranteed deletion from another operator's backups, jurisdiction-specific retention, and operator access practice are **unknown**. [Federation][B-fed] · [DM receive source][B-dm-receive] · [Uploads][B-uploads] |
| Media and E2EE | A federated DM call distributes the host's LiveKit URL and short-lived room tokens, scoped to recipients. Recipients join that host's SFU, even when their own server has no LiveKit. Some third-origin relays are blocked by origin attribution. **Inferred** from the pinned stock Room construction and LiveKit's explicit key-provider requirement, that path does not enable application-layer LiveKit E2EE. Separate or customized deployments are **unknown**. [Call flow][B-dm-calls] · [Room client][B-room] · [LiveKit encryption][LK-e2ee] |
| Outage and revocation | DM relays use a retry/outbox and mutation catch-up. The documented default windows are 30 days for the outbox and 90 days for mutation catch-up. These windows do not define content retention. Live call signaling is transient and the host SFU is a dependency. Revocation stops relaying and clears queued work for the peer. Identity deletion and reset/epoch handling are separate operations. Guarantees for remote backup erasure, recovery time and offline account continuity under each fault are **unknown**. [Federation][B-fed] · [Peer admin source][B-peer-admin] · [Auth][B-auth] |
| Abuse, moderation and interop | Documented controls include signed actor attribution, rate/batch limits, private-origin policy, exact-handle lookup rules, local space permissions and group DM owner checks. Operator coordination and investigation span peers. Network-wide sanctions and independent protocol interoperability are **unknown**. Public project documentation describes Backspace-to-Backspace peering. [Federation][B-fed] · [API][B-api] · [Permissions][B-perms] · [Project comparison][B-comparison] |
| Costs | **Inferred.** DM relay traffic, recipient-home copies and backups add cost across participating instances. Federated media egress primarily accrues to the hosting SFU, with extra transport/TURN costs when used. Directly accessed spaces retain their own operational budgets. Capacity and cost per active room, stream, peer or customer are **unknown**. [Federation][B-fed] · [Compose][B-compose] · [Uploads][B-uploads] |

**Inferred for Conch.** Keep one authority per independent server. Improve saved
origin-bound sessions, inactive badges and notification routing first. This
covers the common switching case without moving chat, memberships or operator
authority between servers. If users repeatedly need common sign-in, evaluate
OIDC (#24) with explicit local admission, local revocation and local recovery.
If communities share an operator, evaluate the separately gated #3017 design
for multiple communities in one instance. Only a demonstrated cross-operator
need should reopen #758, beginning with the smallest approved boundary and a
Matrix bridge comparison. Any proposed message/media relay needs a separate
threat and cost model covering local bans, replay and revocation, consent and
replica retention, outages, and preservation of Conch's explicit audiences and
approval authority. [Charter](../adr/ADR-000-charter.md) · [Independent communities](../adr/ADR-013-one-community-model.md) · [Local DMs](../adr/ADR-017-local-direct-messages-and-calls.md) · [#24] · [#2727] · [#3017] · [#758] · [#2145]

## Workstream 2 — Product matrix

This is the Backspace contribution to [#3016]. “Shipped” includes release
documentation and published artifacts. Conch development and proposals have
their own column.

| Area | Backspace v1.12.0 | Conch alpha.32 | Conch development or direction |
| --- | --- | --- | --- |
| Onboarding and invites | **Shipped.** Local and federated registration policy, admin-issued registration links with limits/revocation, space invites and join approval. [Auth][B-auth] · [API][B-api] · [Spaces][B-spaces] | Browser join and server member links, open/restricted defaults, optional channel admission on the link. [Release notes][C-changelog] | Permissions V2 is in development, including gated member-link requests merged to main. [#2265] · [#2949] |
| Communities and discovery | **Shipped.** Multiple spaces per instance, channel categories, local Inner Space browser and optional public Outer Space listing. [Spaces][B-spaces] · [Directory][B-directory] | One community per `conchd`. Desktop can save independent servers. [Tagged README][C-readme] · [ADR-013](../adr/ADR-013-one-community-model.md) | Same-instance multi-community architecture is a proposal in [#3017] and [draft ADR-024](../adr/drafts/ADR-024-multi-community-instances.md). |
| Authorization and moderation | **Shipped.** Space owners, hierarchy of roles, channel overrides and local moderation actions. Separate instance administrator and peer controls. [Permissions][B-perms] · [Spaces][B-spaces] · [Federation][B-fed] | Fixed roles with configurable permissions, delegated administration, approval decisions and audit; per-channel membership and message visibility. [ADR-014](../adr/ADR-014-fixed-roles-configurable-permissions.md) · [Tagged README][C-readme] | [#2265] covers permissions and authorization redesign. |
| Chat, DMs, threads, search, files | **Shipped.** Space/channel chat, friends, local and eligible federated one-to-one and group DMs, attachments and filters. Search uses permission-scoped SQLite substring matching. Independent threads are **unknown**. [API][B-api] · [Search][B-search] · [Uploads][B-uploads] · [Federation][B-fed] | Channels, threads, reactions, search and attachments, plus local one-to-one text DMs and voice calls. [Tagged README][C-readme] · [ADR-017](../adr/ADR-017-local-direct-messages-and-calls.md) | Explicit audiences remain a permissions boundary. [Nets and whispers design](../design/nets-and-whispers.md) · [#2265] |
| Voice and push-to-talk | **Shipped.** LiveKit with microphone controls and desktop keybinds including a Wayland portal path. Physical PTT coverage is **unknown**. [Voice design][B-voice] · [Desktop design][B-desktop] · [Portal source][B-portal] | LiveKit and native desktop voice previews. Linux PTT validation covers one documented COSMIC/XWayland path. [Tagged README][C-readme] · [Linux support](../desktop/linux.md#what-works-where) | Expand compositor coverage in [#2659]. |
| Screen, camera and sound share | **Shipped settings.** Screen request up to 4K/120 with elevated caps, camera target 720p30, desktop audio paths vary by OS. Sustained output is **unknown**. [Voice design][B-voice] · [Presets][B-constants] | Source up to 4K, selectable resolutions through 1440p, 15/30/60 fps, received-quality readout, Linux preview share audio. Windows sending **unsupported** at this pin. [Tagged README][C-readme] · [Release notes][C-changelog] | Validate quality, sound and capture in the existing [#1614], [#2592] and [#2639] work. |
| Desktop installation and updater | **Shipped.** Windows, Linux and macOS assets. NSIS/AppImage auto-update path, DEB manual, macOS ad-hoc/manual, Flatpak managed by packaging. Windows/Linux artifacts are documented as unsigned. Published release does not establish a supported mixed-version matrix. [Assets][B-assets] · [Update capability][B-updater] · [Desktop security][B-desktop-sec] · [Installation guidance][B-readme] | Linux and Windows technical previews require matching server release. Update notification only, with manual verification/install. [Release][C-release] · [Release notes][C-changelog] | [#2147] decouples versions. [#2895] and [ADR-022](../adr/ADR-022-desktop-updates.md) cover signed updates. Feed schema and publication pieces exist in main. [Development pin][C-main] |
| Mobile lifecycle | **Shipped** touch PWA. Native Android and iOS are **planned**. PWA lock-screen microphone policy, background reliability and battery are **unknown**. [README][B-readme] · [Voice design][B-voice] | Signed Android APK preview for channel voice/camera, plus browser chat and mute-on-hide on phone. macOS desktop validation and future iOS native distribution. [Tagged README][C-readme] · [Release notes][C-changelog] | Android publishing [#2755], shared frontend [#3003], future iOS [#3011]. |
| Multi-instance and persistent auth | **Shipped.** One home session and origin-bound remote accounts restored from saved tokens. Reachability and expired auth have distinct states. Independent home-account switching, support for ten concurrent remotes and vault protection are **unknown**. [Client federation][B-client-fed] · [Auth][B-auth] | Desktop saved-server rail and origin-specific auth. Account recovery and security controls. Kept operator approvals require recent proof. [Release notes][C-changelog] · [User guide](../alpha-tester-guide.md#12-switching-servers) | [#2257] / [#2989] keep sessions and preserve security gates. Keyring-outage fix in main [#2990], browser kept sign-in [#2888], inactive member badges [#2727]. |
| Notifications | **Shipped.** Per-channel policies, Electron native toasts and origin-aware dispatch, browser notifications. Closed-app mobile delivery and duplicate-free ten-origin alerts are **unknown**. [API][B-api] · [Desktop design][B-desktop] | Channel and DM alerts. Opt-in Android UnifiedPush wake with a distributor, including when closed. [Release notes][C-changelog] | Inactive-server unread and decision badges [#2727]. |
| Self-host and upgrades | **Shipped.** OCI, Compose, HTTPS/proxy variants and optional LiveKit. Built-in database snapshots and recovery steps. Uploads and secrets have separate backup requirements. [Deployment][B-deploy] · [Compose][B-compose] · [Updater][B-update] | Single dependency-free Go core with SQLite. Optional LiveKit, notification integrations and Litestream. Operator runbook covers backup and restore. [ADR-002](../adr/ADR-002-single-binary-sqlite.md) · [Deployment](../deploy.md) | Deployment promotion and rollback [#2335]. |
| Encryption and federation | **Shipped** peer opt-in workflows and separate remote-space login. Receiving servers read relayed DM content. The reviewed Room uses LiveKit without its E2EE option. [Federation][B-fed] · [DM receive source][B-dm-receive] · [Room client][B-room] · [LiveKit encryption][LK-e2ee] | Server-trust model, independent instances and local-only DMs. Federation and E2EE outside the released scope. [Tagged README][C-readme] · [Charter](../adr/ADR-000-charter.md) · [ADR-017](../adr/ADR-017-local-direct-messages-and-calls.md) | Conditional future study [#758] and [Matrix #2145][#2145]. Same-instance tenancy [#3017] is a separate proposal. |
| Bots, AI and MCP | App REST/WS **documented**. A public bot/app platform, AI agents and MCP are **unknown** in the reviewed release. [API][B-api] · [WebSocket][B-ws] | Governed MCP agent identities, scoped permissions, approval objects, presence and audit. [Tagged README][C-readme] · [MCP design](../design/mcp-endpoint.md) | Optional profiled chatbot/voice worker is a proposal. Wire/schema groundwork in main does not establish a shipped worker. [#2915] · [ADR-023](../adr/ADR-023-server-chatbots.md) · [Development pin][C-main] |
| Audiences, tactical nets and RPG | Channel/DM access and roles documented. Backspace named subchannel audiences, layered tactical transmit nets and dedicated RPG integration are **unknown**. [Permissions][B-perms] · [API][B-api] · [Voice design][B-voice] | Channels, named text nets and whispers with server-enforced audiences, plus voice/PTT on supported paths. These can support tabletop roleplay as a workflow. A dedicated RPG/VTT integration is **unknown**. [Tagged README][C-readme] · [ADR-005](../adr/ADR-005-nets-and-whispers.md) | Layered voice nets are on the V5 roadmap. A tabletop character-token idea is explicitly outside the account-avatar design. Dedicated RPG integrations have no verified commitment in the reviewed roadmap, ADRs or issue evidence. [Roadmap](../../ROADMAP.md#parallel-track--nets-and-voice-v0v6) · [Avatar design](../design/avatars.md) |
| Translation and captions | UI localization and in-app chat translation are different capabilities. Chat translation and translated captions are **unknown** at this pin. [README][B-readme] · [API][B-api] | Optional self-hosted LibreTranslate for channel message translation, off by default. [Release notes][C-changelog] | Further translation choices, captions and translated captions. [#2501] · [#785] · [#786] · [ADR-021](../adr/ADR-021-optional-translation-providers.md) |
| Adoption, licence and business | AGPL-3.0-only, on-request commercial licence, donations. Download and opt-in reporting signals below. Sustained usage and business results **unknown**. [Licence][B-license] · [Commercial terms][B-commercial] · [Funding][B-funding] · [Insights][B-insights] | Open-source self-hosted core under GNU AGPL v3. Comparable adoption and revenue metrics **unknown** from the release sources. [Tagged README][C-readme] · [Licence][C-license] | Optional Conch Cloud and no per-user capability paywall direction. [Tagged README][C-readme] · [#1817] |

### Maturity, adoption and switching

- **Documented.** The project's 2026-12-16 archive lists 29 releases, 140
  stars, 30 forks, 16 contributors, and 5,587 cumulative installer/archive
  downloads. It separates update metadata requests from installer downloads.
  The 2026-12-15 telemetry row lists 84 participating instances within the
  trailing 30 days. It is an opt-in reporting sample with an eligibility rule.
  The population of active installations, unique people, paid deployments,
  retention and profitability is **unknown**. [Insights][B-insights] · [Data and methodology][B-insights-data] · [Telemetry design][B-metrics]
- **Documented.** The public release cadence, CI, private disclosure route,
  advisories and contribution process provide maturity signals. Broad
  relicensing authority sits with the CLA recipient. Staffing, support SLA
  for the open edition and governance succession are **unknown** from these
  sources. [Release history][B-releases] · [Security policy][B-security] · [Advisories][B-advisories] · [Contributing][B-contributing] · [CLA][B-cla]
- **Inferred.** A desktop client with a saved remote session and direct invites
  reduces repeat sign-in friction. Switching operators still involves verifying
  roles, re-inviting members, accounting for copies, and rehearsing a data
  restore or migration. Treat cross-product import of membership, history,
  identities and moderation as **unknown** until there is a documented,
  tested importer. Backspace credentials and replicated DMs follow its
  own model. [Backspace auth][B-auth] · [Backspace federation][B-fed] · [Backspace restore][B-deploy] · [Conch deploy](../deploy.md)
- **Inferred.** Backspace's published commercial route monetizes licensing
  exceptions and negotiated services. Conch Cloud can evaluate paid
  operation, restore support and managed voice around a standalone core.
  Price and scope require evidence from restore effort, support burden,
  SFU/TURN utilization and tenant isolation. Hosted processing and optional
  bot workers each have their own policy and design gates.
  [Backspace commercial terms][B-commercial] · [#1817] · [Deployment invariant](../adr/ADR-002-single-binary-sqlite.md) · [Bot worker design](../design/server-chatbots.md) · [Translation ADR](../adr/ADR-021-optional-translation-providers.md)

## Workstream 3 — Benchmark contribution

Use the shared B1–B12 protocol in [Appendix A](#appendix-a-benchmark-procedure).
Keep the existing #3013 fixture sizes, sample windows, case IDs and thresholds.
The extensions instrument B5/B7, add a matched high-quality streaming grid,
and add an optional Backspace federation annex under separate approval. Submit
the resulting rows to #3016 with per-mode availability and evidence labels.
The [Fluxer run](fluxer-competitive-analysis.md#results-run-1) and its [fixture
pins](fluxer-benchmarks/pins.json) are prior Conch research. Comparing those
numbers to a future Backspace run requires matching builds and conditions or
repeating the controls. **No B1–B12 or federation case has been run here.**

## Workstream 4 — SWOT and recommendations

### SWOT for Conch against Backspace

Each entry is **inferred** from the linked evidence.

| | Conch implication |
| --- | --- |
| Strengths | Governed MCP agents, reviewable approvals, explicit audiences and a dependency-free core form a distinct proposition for communities that combine humans, automation and real-time coordination. [Tagged README][C-readme] · [Charter](../adr/ADR-000-charter.md) · [Deployment invariant](../adr/ADR-002-single-binary-sqlite.md) |
| Weaknesses | Coupled desktop builds and independent sign-in state add friction during upgrades and daily switching. Preview status and remaining real-device gaps limit the set of clients users can rely on. [Conch release][C-release] · [#2147] · [#2257] · [#2727] |
| Opportunities | Make switching and restore predictable, publish matched receive-quality measurements, and learn from Backspace's operator docs and capture controls without creating a new media stack or copying code. [Backspace deployment][B-deploy] · [Share source][B-share] · [Conch voice ADR](../adr/ADR-004-voice-via-livekit.md) · [#3016] |
| Threats | Backspace's shipped peer workflows and a simple high-quality headline can win evaluations where cross-server social reach and streaming are the priority. Chasing federation before reliability would add replica, identity and abuse obligations while losing focus on Conch's governed agent and audience model. [Backspace site][B-site] · [Federation][B-fed] · [Conch positioning](../../ROADMAP.md#positioning-discipline) |

### Ranked opportunities and roadmap horizons

Rank is overall priority. Impact, effort and risk are **inferred** relative
ratings for the remaining scope (H high, M medium, L low). Each item extends
or validates existing work. Alpha 33 reliability is the first horizon.
[Conch sequencing](../design/multi-community/09-roadmap.md) · [Charter](../adr/ADR-000-charter.md)

| Rank and opportunity | Impact | Effort | Risk | Urgency and dependencies |
| --- | --- | --- | --- | --- |
| 1. Prove kept sign-ins and member-only inactive badges across ten independent origins, including revoked sessions, unavailable keyring and notification routing. Use the #2989 sign-in mixture in B9/B10 after the common run. [Backspace restore][B-client-fed] | H | M | M | **Alpha 33.** [#2257] · [#2989] · [#2990] · [#2888] · [#2727]. Credential/keyring protections, ADR-012 step-up and security review. |
| 2. Reduce upgrade-induced sign-outs and incompatible-server pauses. Cover mixed server builds and safe recovery in the existing compatibility and updater cases. [Backspace updater][B-updater] · [Conch release][C-release] | H | H | M | **Alpha 33 reliability first, then rollout.** [#2147] · [#2895] · [ADR-022](../adr/ADR-022-desktop-updates.md). Version negotiation, signed feed/key custody and operator rollback, with owner sign-off for rollout. |
| 3. Run the shared media reliability and quality checks before considering higher ceilings or encoder work. Prioritize audio/PTT, share sound, dropped/frozen frames and receiving stats on physical Wayland. [Backspace voice design][B-voice] | H | M | M | **Near term.** [#2659] · [#1614] · [#2592] · [#2639] · [#1817]. Separate lab approval, device access and matched codec evidence. Keep LiveKit under [ADR-004](../adr/ADR-004-voice-via-livekit.md). |
| 4. Verify practical administration and least-privilege onboarding within Permissions V2. Include invite scope, downgrade/revocation, and correct audience visibility after role change. [Backspace permissions][B-perms] | H | H | H | **Current track.** [#2265] · [Permissions V2 draft](../adr/drafts/ADR-014-amendment-permissions-v2.md). Owner ADR and security gates, approval-path end-to-end coverage and owner merge authority where applicable. |
| 5. Finish store-grade Android lifecycle validation and implement the approved shared frontend slices in sequence. Use physical notification, audio focus and lock tests. [Backspace mobile roadmap][B-readme] · [Conch platform matrix](../platforms.json) | H | H | M | **After reliability gates.** [#2755] · [#3003] · [#3011]. Native audio bridge, Android signing/store review, physical devices and explicit release decisions. |
| 6. Publish reproducible sizing and restore guidance and evaluate a managed-service operating model. Quote capacity only after matching the workload and measuring recovery. [Backspace deployment][B-deploy] | M | M | L | **After approved B1–B6.** [#2335] · [#3016] · [#1817]. Restore rehearsal, licence review as applicable and owner decision before public commercial terms. |
| 7. Validate cross-community need, beginning with saved-profile aggregation and optional shared login. Reopen content federation only with sustained demand that local accounts, aggregation, #3017 or a bounded bridge cannot meet. [Backspace federation][B-fed] | M | H | H | **Later / conditional.** [#24] · [#3017] · [#758] · [#2145]. Threat model, evidence of operator demand and cost, charter amendment, ADR, security and schema review. |
| 8. Present the delivered governed-agent, audience, net and translation workflows and describe RPG uses as workflows until a dedicated integration is verified. [Conch release][C-release] · [Conch README][C-readme] | M | L | L | **Now in synthesis.** [#3016] · [#2915] · [#786]. Keep proposed worker, layered voice and caption work separate from availability claims. |

## Owner decisions and remaining evidence

- **D1 — Reliability sequencing.** Confirm #2257/#2989 and #2888, existing
  rail work, and compatible secure updates as the response to switching
  friction. Evaluate #3017 under its separate P1/D0 and ADR-024 gates.
  [Multi-community sequencing](../design/multi-community/09-roadmap.md) · [#2895] · [#2147]
- **D2 — Measurement approval.** Approve isolated resources and physical
  device access before execution. Begin with B1/B9/B10 to match #3013,
  then B5–B8 for voice/share outcomes. Sign off on any harmonized change to
  the matched fixture through #3016. [#3014] · [#3016] · [Fluxer procedure](fluxer-competitive-analysis.md#appendix-a-benchmark-procedure)
- **D3 — Architecture gate.** Require comparable receive-side data before
  reopening media limits. Require demand, a charter-approved ADR and a
  separate security/copy/cost review before any federated authority, message
  or media model. Breaking wire changes need owner sign-off. Approval-path
  changes need a full request → notify → resolve → audit check and owner
  merge authority. [Charter](../adr/ADR-000-charter.md) · [Build rules](../../CLAUDE.md) · [#758]
- **D4 — Commercial scope.** Decide whether to study optional managed
  hosting and support after real costs are available. Conduct a component-
  specific licence and marks review before any reuse. [Backspace commercial terms][B-commercial] · [#1817] · [Conch README][C-readme]

Unknowns that can change the ranking are achieved high-quality media,
physical-client lifecycle and PTT, scale and recovery across peers,
mixed-version support, and actual customer demand for cross-operator or
hosted service capabilities. Appendix A gives the measurements for the
technical unknowns. The adoption snapshot establishes a sampled denominator
only for the reported telemetry series. [Insights data][B-insights-data] · [#3016]

## Appendix A benchmark procedure

**Unrun.** The procedures below are desk-reviewed proposals. There are no
results, hardware observations or provisioned resources for this report. Use
[#3013 Appendix A](fluxer-competitive-analysis.md#appendix-a-benchmark-procedure)
and its [B1/B9/B10 fixture directory](fluxer-benchmarks/scripts/) as the
common procedure. Reuse the sampling, workload and assertion logic. Map
Backspace's documented API and authentication to those fixtures after
approval, including the same event counts and timestamps. Preserve the
ten-server workload even when a client cannot add ten profiles.

### Rules and run manifest

- Use approved, disposable, isolated servers and synthetic data, accounts,
  rooms, invites, files and notifications. Provision no production or vendor
  hosted load. Use disposable origins with trust and DNS configured solely for
  the lab. Keep the approved run manifest and sanitized output together.
- Hold OS build, CPU allocation, hypervisor, storage, proxy/TLS, SFU route,
  drivers, codec, bitrate limit, media input and workload equal as applicable.
  Run products sequentially on the same equipment, rotate product order
  across repetitions, and record background load, warm-up, thermal/power
  conditions, and whether backing caches were cold. Match settings where
  available, and keep shipped-default results on their own series. Document
  a non-match explicitly. Measure native capture through its normal entry
  point and keep synthetic-only encode tests in a separately labelled series.
- Use at least five repetitions per case and ten for latency. Keep original
  samples, event counts, failures/timeouts and session-resumption counts.
  Report median and p95 and sample size per configuration, never pooling
  incompatible platforms or silently dropping failures. Use the same
  percentile estimator across products. Label emulator, virtual machine,
  headless CI and physical results. Phone battery, lock, system capture and
  global keybind acceptance require physical devices.
- For each platform/mode record **available**, **unsupported** with the reason
  and evidence, or **unknown** before inspection. After execution distinguish
  an unavailable feature from a failed or mismatched run. A requested 4K120
  stream that captures 4K60 belongs in the 4K120 requested row with its actual
  stage values. No result here is eligible for a superiority claim.
- Publish a row with case ID, product/component pins, run ID, mode and
  availability, topology, OS/hardware evidence class, codec/implementation and
  quality settings, workload, network profile, durations, repetitions, outcome,
  metrics, and sanitized artifact links. Report wall and CPU times, bytes,
  dimensions and rates with units. Strip session tokens, IP addresses,
  hostnames, usernames, device identifiers and origin URLs from published logs.

| Item | Common pin or run-time record |
| --- | --- |
| Backspace | v1.12.0 at the release SHA above, `ghcr.io/thezwiss/backspace:1.12.0`, amd64 OCI manifest `sha256:68c61cfef3d4da505bd93f96cc0a5651556960aac37f90f42c783b6f55a25066`. Record artifact checksums, settings, desktop/Electron/browser build and SFU digest. Compose defaults to SFU v1.9.11. PWA rows use the exact served build. [Release assets][B-assets] · [Image][B-image] · [Compose][B-compose] |
| Conch and Fluxer | Pin the released build/commit, server image or binary and actual desktop/browser/mobile build. Reproduce the [#3013 run pins](fluxer-benchmarks/pins.json) for B1/B9/B10 or rerun all controls with any updated pins as a new series. Conch alpha.32 is a published reference, and main-only fixes require a distinct candidate series. Match LiveKit digests where supported and record per-product versions when different. [Conch release][C-release] · [Fluxer release][F-release] |
| Server baseline | Isolated VM, **2 vCPU / 4 GiB RAM / 40 GB SSD**, Ubuntu 24.04. Record image SHA, kernel, process/cgroup limits, filesystem, runtime and idle host load. Count app, TLS proxy and SFU services. Report container runtime and client/load generator overhead separately. B9 may distribute ten equal-profile instances on matched separate VMs if a single baseline cannot hold them. Report that as a different topology and use it for all compared products. |
| Physical clients | Linux workstation with **RTX 4090**, same machine/settings for sender comparisons. Pop!_OS 24.04 COSMIC Wayland and Fedora KDE Plasma Wayland, exact compositor, PipeWire, portal backend and GPU driver. Keep optional AMD/Intel VA-API results separate. Windows 11, Chrome and Firefox, Android phones with and without Google services, and iOS through testers as available. Add macOS physical where available for Backspace loopback. Log CPU, GPU, physical display mode/refresh, audio endpoints, device/OS versions and channel/client builds. |
| Network | On the same lab bridge, use the deterministic #3013 impairment profiles of clean, 50 ms RTT (25 ms per direction), 1% loss, and 3% loss with 30 ms jitter. Apply loss and jitter on the same directional legs across products, record the distribution, seed and actual per-direction probe results. Keep clean equal-link headroom. Run any deliberate bandwidth cap as a separate sweep and record shaping on each leg. Record direct SFU versus TURN paths and count media traffic by leg. Keep WAN, P2P, and federated trials separate. |
| Tools | `pidstat`, `smem` or cgroup `memory.current`, `iostat`, `du`, per-interface or nftables counters, `tc netem`, WebRTC `getStats`, LiveKit metrics, GPU encoder/decoder counters and `perf` where supported. Use source frame IDs, an optical/acoustic timing fixture, and `adb dumpsys batterystats`. Track main, renderer and GPU processes for desktop clients. [WebRTC statistics][W-stats] |

### Shared cases

| ID | Workload and method | Metrics and matching rule | Status |
| --- | --- | --- | --- |
| B1 | Start a fresh data directory with artifacts pre-fetched. Poll the documented health endpoint every second, then sample 10 minutes of idle. Run core-only and voice-enabled plus search where applicable. | Time to healthy, CPU, RSS, cgroup memory, disk and idle egress for the same service boundary. Include proxy and media readiness where applicable. Record built-in search when it cannot be independently disabled. Report only. | **Unrun** |
| B2 | 50 synthetic users, 10 messages/s aggregate for 15 min through the public API, same seeded channel/member layout, payload bytes and event schedule. Read the resulting events through authenticated real-time clients. | Accepted/delivered messages, errors, CPU/RSS, disk growth and send-to-receive p50/p95. Common #3013 clean target p95 under 250 ms. Record regressions and saturation rather than changing the load. | **Unrun** |
| B3 | Take data, log and volume sizes before/after and interface-counter deltas for B2 and B5. | Bytes added and per-hour egress from the timed window. Include app/RTC boundaries and TURN accounting where applicable. | **Unrun** |
| B4 | Timed stop/start and one documented previous-to-current upgrade (Backspace v1.11.0 to v1.12.0), plus a restore rehearsal from the captured lab backup. Seed identities, permissions, messages and attachments before each. [Backspace previous release][B-previous] · [Upgrade notes][B-release] | Downtime until health and successful chat/voice, data integrity and permissions after restart/upgrade/restore, recovery time and recovery point. Any loss in the upgrade fixture fails. Keep planned backup recovery point explicit. | **Unrun** |
| B5 | 10 and 25 concurrent synthetic voice publishers using the same deterministic speech and pulse train. Match codec, bitrate, channel count and processing profile. Use a calibrated sender-input/receiver-output audio loop with a common clock in an additional end-to-end leg, alongside the existing headless load fixture. | CPU/RSS, jitter, loss, concealed audio and WebRTC RTT. Report one-way acoustic or electrical latency with clock/calibration error and report the measured audio loop RTT separately. | **Unrun** |
| B6 | Interrupt the path for 5 s with the common network-cut fixture. Run a separate server restart. Timestamp last good audio and first sustained recovered audio with the B5 fixture. | Time to reconnect and first recovered audio, gaps/duplicates, jitter and loss, median/p95. Note whether mic/PTT resumes at the intended state. | **Unrun** |
| B7 | Reuse the 1080p60 and 4K60 game-like clip and stage instrumentation below. Then run the matched grid, capture encoder/decoder paths and repeat with voice and screen audio together. | Requested, captured, encoded, received, decoded and displayed quality, bitrate, unique FPS, drops, freezes, video latency, A/V offset, CPU/GPU and client RSS. Keep one and multiple viewers separate. | **Unrun** |
| B8 | On physical COSMIC and KDE Plasma Wayland test keyboard and mouse PTT with another foreground app, plus monitor/window capture with share audio. Repeat available paths on Windows/browser/mobile and document unsupported mappings. | Key event to first transmitted/delivered audio, cutoff on release, app-focus and capture/audio routing. Track the common pass threshold of transmit within 150 ms and release in 20/20 trials, with no stuck transmit on lock/focus loss. | **Unrun** |
| B9 | Ten independent test origins and a synthetic account per origin. Use the #3013 launch, restart, switch, mention and wrong-server checks. For Backspace, first try the independent-profile workflow and mark it unavailable if the client only supports a home plus remotes. Record a second home-plus-nine-peers cohort as such, including invite/join and peer approval steps. | Restore all ten sessions after restart, switch-to-ready time, notification delay and dedup, click to origin and no cross-origin data leaks. Common pass needs all ten without re-login and exactly one correct alert per eligible mention. Record partial coverage and wrong-origin errors. | **Unrun** |
| B10 | Lock or remove the credential service before start and mid-session, reopen the same test profiles and restore the keyring. Run the shared #2990 regression assertion. | Saved sign-in never deleted by temporary storage outage, plus clear UI and recovery result. Mark the keyring-specific path unavailable if the application has no corresponding integration. Token storage inspection requires explicit scope and synthetic credentials. | **Unrun** |
| B11 | Desktop cold start and ten-profile idle period on the same client. Reuse the B9 population and switch through the same sequence of channels. | Start-to-ready, CPU/RSS after 10 min, input-to-paint delay, plus wall/battery sampling as side metrics. | **Unrun** |
| B12 | Physical phone, idle and in-call foreground/background/lock, push/notifications, audio-focus interruption and reconnect. Match device, display, radios and time windows. Use Android with/without Google services and iOS where supported. Separate PWA, browser tabs and native. | Battery per hour, push/display delay, time to reconnect, mic release on lock, audio recovery. Transmitting while locked fails the common safety check. Record any product-documented intentional background mode and measure it separately. | **Unrun** |

### B7 comparable streaming grid

A cell below is a **request-side status** before measurement, with 30/60/120
fps in that order. “Default” means allowed by a clean configuration. Use comparable quality and topology only after checking
negotiation on the exact builds. Use the same named codec and comparable
profile, input, max bitrate and congestion policy where the products expose
controls. A pair with no common codec/bitrate setting or with SFU on one path
and P2P on another stays unmatched. Report any default-only runs separately.
[Backspace presets][B-constants] · [Conch release README][C-readme] · [Fluxer limits][F-plutonium] · [Fluxer self-host defaults][F-selfhost] · [Fluxer voice and video][F-voice]

| Resolution | Backspace v1.12.0 (30 / 60 / 120) | Conch alpha.32 (30 / 60 / 120) | Fluxer #3013 SFU self-host (30 / 60 / 120) |
| --- | --- | --- | --- |
| 720p | Default / default / enable 120 | Selectable / selectable / unsupported | Check pinned preset / check pinned preset / check pinned preset |
| 1080p | Default / default / enable 120 | Selectable / selectable / unsupported | Check pinned preset / shared B7 row / check pinned preset |
| 1440p | Enable 1440 / enable 1440 / enable both | Selectable / selectable / unsupported | Check pinned preset / check pinned preset / check pinned preset |
| 2160p (4K) | Enable 4K / enable 4K / enable both and sufficient bitrate | Source with 4K input / Source with 4K input / unsupported | Check pinned preset / shared B7 row / advertised ceiling, verify pinned build and settings |

1. Start with the two #3013 rows on the RTX 4090 Linux path with one
   screen publisher and one viewer. Use the same checksummed local clip
   with a high-motion segment, a text/detail segment, frame IDs and scheduled
   audio pulses. For the extension use one deterministic master 4K120
   source and a physical capture display/surface capable of the target. Record
   source cadence and display refresh. Keep the legacy fixture as its own
   series if its asset differs. The B7 specification gives no canonical clip
   hash. For the common first execution, freeze one 120 s synthetic fixture
   across all products, using 60 s of moving high-contrast detail and 60 s of
   static text interspersed with motion, burned-in sequential frame IDs and a
   pulse each second on the audio track. Record its file hash, source encoding
   and generator parameters so subsequent runs replay the same content. Freeze
   the seed, viewer layout and capture surface with it.
2. For each supported request, perform single-variable codec and GPU
   comparisons where exposed. Keep software, NVIDIA, and AMD/Intel runs
   separate. Check whether encode and decode actually use acceleration with
   implementation stats and hardware counters. With a 60 Hz display, mark
   120 fps presentation unsupported even if the encoder can produce it.
   Conch's 120 rows remain unsupported at the pinned release. A sender
   failure, viewer fallback or inability to verify an implementation gets a
   reason in the row.
3. Warm up for 30 s and sample 120 s on the same scene loop. Use a one-second
   counter interval and identical capture settings. Record timestamps and
   frame IDs at the source and sample track settings on capture. Collect
   outbound RTP bytes, frame size and encode/drop counters, packet
   retransmissions, codec/profile/quality-limitation reason and SFU
   subscription metrics. For each viewer collect received bytes, decoded and
   dropped frames, frame dimensions, jitter and freezes. Derive rates from
   counter deltas. Count unique displayed IDs using presentation timestamps
   and a high-speed optical capture where possible. Match sender and
   receiver display IDs with a shared timing reference for glass-to-glass
   latency. Report instrument uncertainty and A/V offset with the shared
   pulses. Report missing stats as unknown.
4. Repeat the matched cells under the recorded impairment profiles. Keep the
   original single-viewer series, then add four and nine viewers on the
   same SFU, with identical focused views. Within each fan-out repeat with
   voice-only baseline, share alone, and concurrent voice plus screen audio.
   Verify the receiver hears the intended screen audio separately from speech
   and check for duplicate/echoed call sound. Leave bandwidth headroom in
   the equal-link series and evaluate adaptation under identical capped links
   as a separate series. Record total and per-viewer wire egress, including
   separate SFU and TURN legs where applicable, plus voice latency, jitter
   and recovery. The capped backup path stays in a distinct cohort.

### Optional federation annex for Backspace

Approve two and three isolated origins independently of the B1–B12
campaign. Use the same account, DM and attachment fixtures and the B6
recovery schedule. Verify ordinary local chat/voice when a peer is down.
Exercise administrator approval, direct remote-space access, cross-origin DM
and group DM add/remove, explicit revoke and recovery after restart. Check
delivery before/after recovery, durable replicas versus queued work, DNS/TLS
failure surface, call placement and sample egress by origin. Test whether
unauthorized former members receive content or notifications after revocation
using only the ordinary lab UI and documented API paths. Verify source and
receiver deletion state and distinguish deletion from backup retention.
Measure federation-only overhead relative to single-instance Backspace at
the same workload. A Conch or Fluxer independent-origin baseline can answer
local outage and switching questions. Federation measurements stay outside
the common performance ranking unless the compared products offer an
equivalent released topology. **Unrun.** [Backspace federation][B-fed] · [Conch federation issue][#758] · [Fluxer roadmap][F-roadmap]

### Cleanup and review

Destroy the approved disposable servers, disks and test client profiles.
Revoke lab credentials, deregister push subscriptions and remove synthetic
accounts, temporary trust and shaping rules. Record cleanup and
resource-hours. A Cloud cost estimate would need the actual provider rates,
retention and traffic. Review fixtures with [#3013] and [#2140] under [#3016]
before using the extended grid in a comparative result.

[B-release]: https://github.com/TheZwiss/backspace/releases/tag/v1.12.0
[B-previous]: https://github.com/TheZwiss/backspace/releases/tag/v1.11.0
[B-tag]: https://github.com/TheZwiss/backspace/commit/068c6a137c4a15e7702683070f08b79e209432f2
[B-assets]: https://github.com/TheZwiss/backspace/releases/expanded_assets/v1.12.0
[B-image]: https://github.com/TheZwiss/backspace/pkgs/container/backspace
[B-main]: https://github.com/TheZwiss/backspace/commit/c3290e3c8c1077dbaefc71d215113406096eaafe
[B-history]: https://github.com/TheZwiss/backspace/commits
[B-releases]: https://github.com/TheZwiss/backspace/releases
[B-advisories]: https://github.com/TheZwiss/backspace/security/advisories
[B-site]: https://backspacechat.com/
[B-insights]: https://backspacechat.com/insights/
[B-insights-data]: https://backspacechat.com/insights/data/
[C-release]: https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32
[C-readme]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/README.md
[C-changelog]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/CHANGELOG.md#010-alpha32---2026-12-15
[C-license]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/LICENSE
[C-main]: https://github.com/njdaniel/conch/commit/7fff976c6960b3e2b3bc42fa008912adf1012312
[F-release]: https://github.com/fluxerapp/fluxer/releases/tag/fluxer-release%402026.1217.10828
[F-main]: https://github.com/fluxerapp/fluxer/commit/73f52a332d410bdb102bb266075560c2af54d987
[F-plutonium]: https://fluxer.com/plutonium
[F-selfhost]: https://fluxer.com/help/is-self-hosting-free
[F-voice]: https://fluxer.com/help/voice-and-video
[F-roadmap]: https://fluxer.com/roadmap
[LK-media]: https://docs.livekit.io/transport/media/advanced/
[LK-e2ee]: https://docs.livekit.io/transport/encryption/
[W-stats]: https://www.w3.org/TR/webrtc-stats/
[Chromium-display]: https://chromium.googlesource.com/chromium/src/+/7ff01e252a409a5d0fd3b735dc476a243155a052/chrome/browser/media/webrtc/display_media_access_handler.cc
[Safari-27]: https://developer.apple.com/documentation/safari-release-notes/safari-27-release-notes
[B-readme]: https://github.com/TheZwiss/backspace/blob/v1.12.0/README.md
[B-license]: https://github.com/TheZwiss/backspace/blob/v1.12.0/LICENSE
[B-commercial]: https://github.com/TheZwiss/backspace/blob/v1.12.0/LICENSE-COMMERCIAL.md
[B-cla]: https://github.com/TheZwiss/backspace/blob/v1.12.0/CLA.md
[B-notice]: https://github.com/TheZwiss/backspace/blob/v1.12.0/NOTICE
[B-funding]: https://github.com/TheZwiss/backspace/blob/v1.12.0/.github/FUNDING.yml
[B-contributing]: https://github.com/TheZwiss/backspace/blob/v1.12.0/CONTRIBUTING.md
[B-security]: https://github.com/TheZwiss/backspace/blob/v1.12.0/SECURITY.md
[B-web]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/web/package.json
[B-desktop-pkg]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/desktop/package.json
[B-server]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/server/package.json
[B-entry]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/server/src/index.ts
[B-docker]: https://github.com/TheZwiss/backspace/blob/v1.12.0/Dockerfile
[B-compose]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docker-compose.yml
[B-lock]: https://github.com/TheZwiss/backspace/blob/v1.12.0/pnpm-lock.yaml
[B-backup]: https://github.com/TheZwiss/backspace/blob/v1.12.0/backup.sh
[B-update]: https://github.com/TheZwiss/backspace/blob/v1.12.0/update.sh
[B-deploy]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/deployment.md
[B-auth]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/auth.md
[B-api]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/api.md
[B-db]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/database.md
[B-uploads]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/uploads.md
[B-search]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/search.md
[B-ws]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/websocket.md
[B-desktop]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/desktop.md
[B-desktop-sec]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/desktop-security.md
[B-voice]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/voice.md
[B-fed]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/federation.md
[B-client-fed]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/client-federation.md
[B-directory]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/directory.md
[B-spaces]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/spaces.md
[B-perms]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/permissions.md
[B-comparison]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/comparison.md
[B-metrics]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/metrics.md
[B-dm-calls]: https://github.com/TheZwiss/backspace/blob/v1.12.0/docs/systems/federation.md#L1797-L1849
[B-dm-receive]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/server/src/routes/federation/events/dmMessages.ts#L162-L187
[B-peer-admin]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/server/src/routes/federation/handlers/peerAdmin.ts#L117-L143
[B-updater]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/desktop/src/updateCapability.ts
[B-portal]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/desktop/src/globalShortcutsPortal.ts
[B-share]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/web/src/utils/screenShare.ts
[B-constants]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/shared/src/constants.ts#L3-L37
[B-settings]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/server/src/db/schema.ts#L371-L388
[B-hw]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/web/src/utils/hwOverdrive.ts#L1-L48
[B-room]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/web/src/hooks/useLiveKit.ts#L731-L761
[B-track-stats]: https://github.com/TheZwiss/backspace/blob/v1.12.0/packages/web/src/hooks/useTrackStats.ts
[#24]: https://github.com/njdaniel/conch/issues/24
[#758]: https://github.com/njdaniel/conch/issues/758
[#785]: https://github.com/njdaniel/conch/issues/785
[#786]: https://github.com/njdaniel/conch/issues/786
[#1614]: https://github.com/njdaniel/conch/issues/1614
[#1817]: https://github.com/njdaniel/conch/issues/1817
[#2140]: https://github.com/njdaniel/conch/issues/2140
[#2141]: https://github.com/njdaniel/conch/issues/2141
[#2145]: https://github.com/njdaniel/conch/issues/2145
[#2147]: https://github.com/njdaniel/conch/issues/2147
[#2257]: https://github.com/njdaniel/conch/issues/2257
[#2265]: https://github.com/njdaniel/conch/issues/2265
[#2335]: https://github.com/njdaniel/conch/issues/2335
[#2501]: https://github.com/njdaniel/conch/issues/2501
[#2592]: https://github.com/njdaniel/conch/issues/2592
[#2639]: https://github.com/njdaniel/conch/issues/2639
[#2659]: https://github.com/njdaniel/conch/issues/2659
[#2727]: https://github.com/njdaniel/conch/issues/2727
[#2755]: https://github.com/njdaniel/conch/issues/2755
[#2888]: https://github.com/njdaniel/conch/issues/2888
[#2895]: https://github.com/njdaniel/conch/issues/2895
[#2915]: https://github.com/njdaniel/conch/issues/2915
[#2949]: https://github.com/njdaniel/conch/issues/2949
[#2989]: https://github.com/njdaniel/conch/issues/2989
[#2990]: https://github.com/njdaniel/conch/issues/2990
[#3003]: https://github.com/njdaniel/conch/issues/3003
[#3011]: https://github.com/njdaniel/conch/issues/3011
[#3013]: https://github.com/njdaniel/conch/issues/3013
[#3014]: https://github.com/njdaniel/conch/issues/3014
[#3016]: https://github.com/njdaniel/conch/issues/3016
[#3017]: https://github.com/njdaniel/conch/issues/3017
