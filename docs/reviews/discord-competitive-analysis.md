# Discord competitive analysis

Issue [#2142][2142] · parent [#2141][2141] · competitive synthesis [#3016][3016] · 2026-12-17

## Evidence and comparison baseline

- **Documented (D)** means a first-party publication, release, policy, public specification or
  pinned Conch repository source. Confidence is high for the stated contract or release scope,
  and limited for rollouts, vendor measurements and historical architecture. Implementation in
  Conch main and availability in a published release are assessed separately.
- **Observed (O)** would mean behavior reproduced by this review. There are **no client, server,
  real-device or load observations**. The work consisted of reading public pages and Conch
  repository material. The benchmark appendix is a procedure and every case is **not run**.
- **Inferred (I)** identifies an assessment or recommendation. Confidence is highest where a
  finding corroborates an existing Conch gap, and lower for adoption, cost and roadmap predictions.
- **Unknown** means the available evidence cannot settle the question. **Unsupported** is used
  where a product or a named client explicitly excludes the behavior. **Partial** includes a
  technical preview, an opt-in subset or a documented rollout. **Planned** includes proposals
  subject to their own gates. **N/A** identifies a genuinely different deployment or product model.

**Source dates.** Every source linked below was read on **2026-12-17**. Dates beside a source in
the register are publication or update dates. Rolling pages without a revision have the retrieval
date only. GitHub issue links refer to their public state on the retrieval date.

| Surface | Version or revision used |
| --- | --- |
| Discord service and desktop/browser clients | D · Official download and component status pages and Dec 14 patch notes. Those notes explicitly distinguish merged fixes from platform rollout. Exact stable desktop host/module and browser app builds and SaaS deployment revision are unknown. No installed build was inspected. [Download][download] · [Status][status] · [December patch notes][decpatch] |
| Discord mobile | D · US iOS App Store lists **358.0**. Google Play shows a **2026-12-14** update and no exact stable build in the public listing read. Published DAVE voice minimums are Windows **1.0.9164**, macOS **0.0.320**, Linux **0.0.69**, Android/iOS **247.0**. These are compatibility floors. [App Store][ios] · [Google Play][play] · [Voice minimums][minimum] |
| Discord developer interfaces | D · Public Discord REST/Gateway API **v10**, recommended Voice Gateway **v8**, DAVE protocol **1.1** and published whitepaper **1.1.4**. Public libdave release **v1.3.0/cpp**, commit [b5463c443df74db75a713c775b09a847621e6d62][libcommit]. The production library build per client is unknown. Social SDK notes list **1.10.19337** dated 2026-09-01. [API versioning][reference] · [Gateway][gateway] · [Voice][voice] · [DAVE spec source][dave-src] · [Published whitepaper][dave] · [libdave release][lib] · [Social SDK notes][social-notes] |
| Conch published baseline | D · Latest published pre-release **v0.1.0-alpha.32**, commit **b1084dd62eb6c313dce1e4c532741e3020c17473**. The change log dates it Dec 15 and GitHub published it Dec 16 UTC. The tagged README distinguishes release capabilities from preview assets and CI validation. [Release][release] · [Tagged README][release-readme] · [Change log][changes] |
| Conch main and Cloud | D · Inspected main snapshot **7fff976c6960b3e2b3bc42fa008912adf1012312** (2026-12-17). Alpha.33 is the target discussed in issues. Cloud is a separate future service in public Core sources. Private Cloud issues, actual deployment and pricing are unknown here. The public design audit references Cloud #54, #60, #62, #78 and #79 in their own tracker. [Main][main] · [Roadmap][roadmap] · [Cloud references in #3017 design][cloud-audit] · [#2989][2989] |

## Executive summary

1. **Discord's strongest switching barrier is a shared account and an established community.**
   D · One account joins many guilds, keeps friends and DMs, and reaches communities through
   invites, discovery, stores and game integrations. I · Moving chat alone leaves members'
   relationships, roles, bots, saved links and moderation workflows behind. An existing private
   group can pilot Conch alongside Discord with lower coordination cost. [Server setup][setup] ·
   [Beginner guide][begin] · [Server templates][templates] · [Social SDK][social]
2. **Desktop Linux has improved materially.** D · Discord's Nov 12 engineering post documents
   global Wayland PTT, portal/PipeWire ScreenCast, supported VA-API and NVENC encode, and a
   background updater. It describes whole-desktop sound and per-app Wayland sound as future work.
   The older June Go Live article still excludes Linux audio. Exact COSMIC, mouse-button and
   package behavior is unknown. I · Safe transmit, clear audio-source selection and verified
   recovery deserve priority over a Linux feature-count claim. [Linux engineering][linux] ·
   [Go Live help][golive] · [Conch Linux preview][conch-linux] · [#2641][2641]
3. **Paid quality and media privacy are separate competitive dimensions.** D · Base Go Live is
   up to 720p30 in an unboosted context. Nitro and boosts change documented ceilings. DAVE covers
   eligible call and stream media across tiers, with Stage and text outside its scope. Conch
   exposes high quality settings in Core and trusts the server operator. I · A Conch pitch can
   lead with local control and accessible settings, with a plain account of who can access data.
   [Go Live][golive] · [Boosts][boost] · [DAVE rollout][dave-live] · [Conch release scope][release-readme]
4. **The relevant architecture lesson is to measure the boundary where users feel a failure.**
   D · Discord's 2026 tracing and voice posts distinguish HTTP writes, event fanout and media
   routing. I · Conch can adopt that diagnostic distinction within its existing Go/SQLite and
   optional LiveKit architecture. Discord's fleet design offers no evidence that small Conch
   communities need additional services. [Elixir tracing][tracing] · [Voice edge][edge] ·
   [ADR-002][adr2] · [ADR-004][adr4]
5. **Alpha.33 reliability comes first.** I · The top five below refine existing work on
   PTT/capture, staying signed in, separate-server switching, mobile lifecycle and release
   compatibility. Permission redesign, governed bot expansion and Cloud packaging follow their
   own dependencies. [#2641][2641] · [#2257][2257] · [#2727][2727] · [#2755][2755] · [#2147][2147]

## Workstream 1 · Public architecture

| Layer | Discord public evidence | Conch baseline and tradeoff |
| --- | --- | --- |
| Client and UI sharing | D · Sept 2026 notes describe Electron 42 on desktop and React Native 0.86 on mobile at that point. A separate mobile performance article documents platform-native components and Android/iOS implementation differences. Desktop/web UI reuse ratio, current framework pins per binary, native module ABI and full internal dependency graph are unknown. [September notes][septpatch] · [Mobile engineering][rn] | D · React/TypeScript browser app, Electron desktop shell, Go CLI/TUI, separate phone preview; Linux Rust helper for native voice and input. #3003 is a proposal to share React across clients, with native services for platform responsibilities. I · UI reuse can shrink behavior drift while PTT, notifications and media still require device-specific acceptance. [ADR-007][adr7] · [ADR-006][adr6] · [ADR-016][adr16] · [#3003][3003] |
| Guilds, API and event delivery | D · March 2026 engineering traces HTTP message writes through the API and database, then gRPC into Elixir guild processes that fan out to session processes and onward over WebSocket. The 2023 Maxjourney post documents passive subscriptions and separating fanout from the guild process for large guilds. Public bot Gateway offers heartbeats, sequence and resume, intents, identify limits, and guild routing across shards. The documented cap is 2,500 guilds per bot shard. Current consumer replay retention, internal shard allocation and delivery guarantees across a failed resume are unknown. [Elixir tracing][tracing] · [Maxjourney][max] · [Gateway][gateway] | D · HTTP/REST and WebSocket feed one Go core also exposed to MCP. One community per instance is the current architecture. ADR-024 rev 4 proposes optional multi-community and shared identity within one instance, gated on review and owner acceptance. I · Measure connect, visible delivery and replay per audience before contemplating fanout changes. [ADR-001][adr1] · [ADR-013][adr13] · [ADR-024 draft][adr24] · [#3017][3017] |
| Storage and search | D · March 2023 engineering account documents partitioned message history, a Cassandra-to-ScyllaDB migration, and Rust data services that coalesce reads, routed by channel ID. April 2025 search account documents Elasticsearch separated from the message store, changed partitioning for large guilds, and a durable Pub/Sub indexing queue with batched writes. A backlog can defer search visibility. Current fleet counts, replication and failover topology across all data classes and per-guild storage cost are unknown. [Message store][store] · [Search indexing][index] | D · SQLite in WAL mode and FTS5 with optional Litestream. Backup and restore are operator responsibilities. I · Fewer deployment components simplify small installations. Independent instances isolate failures and identities but multiply updates and restores. Test disk growth, indexing lag and busy-writer latency before capacity claims. [ADR-000 D2][charter] · [ADR-002][adr2] · [Deploy][deploy] |
| Identity, authority and apps | D · Service account plus guild membership, per-channel permissions and role hierarchy. Public OAuth2 bot/user scopes, application installation contexts, privileged intents and command permissions are distinct controls. Interactions can arrive over Gateway or signed HTTP, with a three-second initial-response deadline and a 15-minute follow-up token. Exact consumer token protection and account risk scoring are unknown. [OAuth2][oauth] · [Permissions][perms] · [Gateway][gateway] · [Commands][commands] · [Interactions][interactions] | D · Server-local human, agent and operator identities. Capabilities and audience checks enforced by the server, with approvals and audit. I · A scoped interaction can reduce ambient third-party content access, but Discord's interactions do not establish Conch-style audited approval semantics or disclose what a third-party app does with its input. [ADR-000][charter] · [ADR-003][adr3] · [MCP manual][manual] · [Server chatbot design][adr23] |
| Media plane and region | D · The 2018 WebRTC account documents separate Gateway/Guilds/Voice signaling and a selective forwarding topology. The June 2026 edge post documents one SFU host per call, a Rust SFU in service, migration onto Cloudflare and a Valkey-backed media host registry. Its account of over 80% of voice/video traffic running on Cloudflare is dated vendor telemetry. The post records peering and processing regressions during rollout. Current fleet mix, placement decision for any given call, internal ceilings and capacity are unknown. [2018 voice engineering][historical-voice] · [2026 voice edge][edge] | D · Conch controls membership, publish and subscribe rights and issues short-lived LiveKit credentials. Optional LiveKit carries media. Browser uses LiveKit JS, Linux preview can use Rust native voice, with separate native paths on other previews. Core works without LiveKit. I · Region and edge selection can dominate observed latency. A hosted lane and an isolated Core lane answer different questions. [ADR-004][adr4] · [ADR-006][adr6] · [Voice control plane][voice-design] |
| Media transport and trust | D · Public app voice docs describe a separate voice WebSocket, RTP with 48 kHz Opus, transport encryption to the SFU, and DAVE frame-layer protection with MLS epochs and sender keys. The web implementation uses encoded transforms and C++ compiled to Wasm in workers. Current public docs establish scoped E2EE and participant verification. Transport endpoints and protocol routing fields still serve signaling and relaying. [Voice API][voice] · [Whitepaper][dave] · [Web DAVE][dave-web] · [DAVE rollout][dave-live] | D · TLS for a supported public deployment and LiveKit media transport within a server-trust model. The charter excludes E2EE. I · Operator control and cryptographic exclusion of the operator solve different needs. A group requiring media E2EE has a concrete reason to prefer eligible Discord calls today. Changing Conch's trust model would require a separate owner decision. [Deploy][deploy] · [Charter][charter] · [Tagged README][release-readme] |

**Media details and limits.** D · The 2024 Go Live account describes compatible codec selection
among viewers, VP8/H.264 and platform-specific HEVC/AV1, preference for available hardware
encode/decode, and relaying to viewers who are watching. It describes adaptation to viewer
connectivity and renegotiation when the audience changes. The 2026 Linux post names the
PipeWire capture path and VA-API and NVENC for supported devices. Effective codec, fallback
order, pacing, simultaneous quality layers, loss repair parameters, latency and frame-rate
sustainability on the current clients remain unknown. The 2024 account is a baseline for tests
with one and two viewers of different network quality. [Streaming engineering][stream] ·
[Linux engineering][linux] · [Voice edge][edge]

**DAVE scope.** D · Discord's May 18 post confirms that eligible DM and group DM calls, guild
voice, camera and Go Live have required DAVE-capable clients since the March 2026 rollout.
Stage is excluded. Text and persistent DM history fall outside DAVE and Discord states it
has no current plans for text E2EE. The post still described removing older fallback code
as ongoing. The protocol's published version and library release do not identify what each
installed client negotiated. Bot participation adds that participant to the media trust
boundary. [DAVE rollout][dave-live] · [Voice minimums][minimum] · [DAVE help][dave-help] ·
[Whitepaper][dave]

**Guild permissions and operator boundaries.** D · The public Discord algorithm starts with
guild role permissions, then applies channel overwrites for everyone, combined role
overwrites and member-specific overwrites. Administrator bypasses channel overwrites.
Role hierarchy limits actions on other roles and members. Category sync affects channels
that are kept in sync. AutoMod can block a message, alert moderators or apply timeouts
with supported triggers. Platform policy enforcement and appeals remain with Discord.
I · Conch can test effective access and revocation in its own model without inheriting
Discord's overwrite semantics. Explain the effective decision, including what grants are
server-local, on the same surface where an administrator changes them. [Permissions][perms] ·
[AutoMod][automod] · [Warning system][warning] · [Conch Permissions V2][conch-perms]

**Privacy and discovery.** D · Discord's current privacy policy and retention help describe
server processing of account and content data, access/export and deletion, and retention
exceptions. Public posts can be retained for 180 days to two years for stated purposes
such as policy-enforcement training. Discoverable guilds gained server web pages, and
public channels are included by default in the web-presence features where eligible.
Summaries have a November 16 cutoff and messages a mid-December cutoff. Private or
role-restricted channels are excluded. Disabling a setting stops future publication,
with separately removable material that can remain visible. I · Conch's private-first
pitch should explain operator access and provide a distinct consent boundary for any
future public discovery or hosted processing. [Privacy policy][privacy] ·
[Retention guidance][retention] · [Web presence][web-presence] · [Conch charter][charter] ·
[Translation ADR][adr21]

### Licence and terms

D · Discord's service/client terms effective 2026-12-15 govern access and give separately
licensed components their own terms. The client/service, branding, artwork and UI carry no
reuse grant from this review. The DAVE whitepaper is **CC BY-NC-SA 4.0**, with attribution,
noncommercial and share-alike conditions where applicable. **libdave is MIT**, requiring its
copyright and permission notice with copies or substantial portions. Conch is **AGPL-3.0**.
Before any reuse, review the exact component and revision, transitive dependencies, notices,
compatibility with Conch's AGPL obligations and intended distribution, and get owner approval.
This report compares public behavior and published architecture. It contains no copied
competitor code, artwork or UI. [Discord Terms][terms] · [DAVE licence][dave-license] ·
[libdave licence][lib-license] · [Conch licence][conch-license]

## Workstream 2 · Product matrix

All feature cells are **D** except explicit **Unknown**, design proposals and assessments marked
**I**. Main notes describe verified deltas or preview evidence. Roadmap rows and the Cloud
column describe direction, with independent acceptance required for any delivery claim.

| Dimension | Discord service | Conch alpha.32 published | Conch main / technical preview | Roadmap / optional Cloud |
| --- | --- | --- | --- | --- |
| Signup, invites and discovery | Shipped · Invite/private guild, unified account, and eligible Community onboarding, rules and Discovery. Discoverable server web pages and admin-selected publication scope have a staged rollout. [Setup][setup] · [Discovery][discovery] · [Web presence][web-presence] | Shipped · Server address or invite, named accounts, guest/open-link modes and channel-targeted link where authorized. [Tagged README][release-readme] · [Changes][changes] · [ADR-009][adr9] | Member link requests in main with guarded approval path. [PR #2968][2968] | Planned · Permissions V2 and optional multi-community design. Future hosted setup/identity behavior unknown. [#2265][2265] · [#3017][3017] |
| Channels, DMs and calls | Shipped · Channel messages, friends, cross-guild account DMs, group chat and calls. Guild privacy and per-user controls apply. [Beginner guide][begin] · [Group chat][group] | Shipped · Channel chat, same-server 1:1 DMs/files and private voice calls. [Tagged README][release-readme] · [ADR-017][adr17] | Private call design uses a fresh audio room per attempt. [Main design][direct-design] · [ADR-017][adr17] | Planned research · Private group conversations. Cross-instance contacts/DMs and Cloud scope unknown. [#1501][1501] · [ADR-024 draft][adr24] |
| Threads, search, attachments | Shipped · Threads including permission-controlled private ones, filtered search, attachment caps by tier. [Threads][threads] · [Search][search] · [Files][files] | Shipped · Threads, reactions, channel search, uploads and authorized reads, including explicit message audiences. [Tagged README][release-readme] · [Manual][manual] | Current text authority described in design. [Client experience][experience] | No shared-search or cross-instance file delivery promise. [ADR-024 draft][adr24] |
| Roles and moderation | Shipped · Guild roles with channel overrides, hierarchy, delegation, audit log, timeouts/bans, rules screening and AutoMod/raid tools. Discord platform reporting, enforcement and appeals act separately. [Permissions][perms] · [AutoMod][automod] · [Raid controls][raid] · [Safety][safety] | Partial · Fixed roles with configurable permissions, channel membership, block and local moderation, plus audit. [ADR-014][adr14] · [Manual][manual] · [Moderation design][conch-mod] | Permissions V2 slices in flight. [Permissions V2 design][conch-perms] | Planned · Review and continue #2265, including effective rights and safe admin delegation. Hosted trust/safety operating model unknown. [#2265][2265] |
| Voice, PTT and nets | Shipped · Voice activity and PTT, desktop global PTT on supported paths, focused PTT on web, mobile in-app input modes. Stage floor controls serve a broadcast audience. Simultaneous user-controlled tactical nets/whisper routing equivalent to Conch's design is unknown. [PTT][ptt] · [Linux][linux] · [Mobile voice help][voice-help] · [Stage][stage] | Shipped · LiveKit channel voice and private browser/desktop 1:1 calls. Text nets and whispers ship with recipient visibility set at send time. [Tagged README][release-readme] · [Manual][manual] | Partial · Linux native helper PTT, existing XWayland acceptance on one COSMIC setup and separate portal work. Windows hardware PTT validation is tracked. [Linux matrix][conch-linux] · [Windows report][conch-win-voice] · [#2659][2659] · [#777][777] | Planned · Layered simultaneous voice nets, per-net transmit/listen and voice whispers under V5. [Roadmap][roadmap] · [ADR-005][adr5] |
| Camera, Go Live and audio | Shipped · Webcam and Go Live in calls/rooms, app or display sharing, video permission, preview control, platform and tier limits. Linux Wayland video and whole-desktop audio documented by engineering, with per-app portal audio planned. Exact Linux combinations need a real device. [Go Live][golive] · [Linux][linux] · [Mobile share][mobile-share] | Shipped · Channel camera and browser shares, source up to 4K, adjustable FPS, received-quality label, preview. [Tagged README][release-readme] · [Changes][changes] · [ADR-015][adr15] | Partial · Linux packaged send and sound path has known wrong-source/echo cases, Windows sender explicitly unsupported in preview, Android APK camera preview. [Tagged README][release-readme] · [Linux audio][conch-audio] · [Windows][conch-win] · [Android][conch-android] | Alpha.33 real-path reliability ahead of more quality features. [#1614][1614] · [#2639][2639] · [#2641][2641] |
| Desktop, web and install | Shipped · Windows, macOS, Linux and supported desktop browsers. Linux bootstrap and delta updater documented for multiple formats. Patch notes record staged fixes. [Download][download] · [Requirements][requirements] · [Linux][linux] · [December notes][decpatch] | Shipped browser, CLI/TUI and manual desktop update notice. Bundled Linux and Windows desktop clients are matching-version previews. [Release][release] · [Tagged README][release-readme] · [Changes][changes] | Partial · Unsigned Windows desktop and CI-only macOS validation. Feed, attestation, preparation, publication and expiry tooling have merged slices. Full automatic client updating remains a separate acceptance target. [Tagged README][release-readme] · [ADR-022][adr22] · [Manifest PR][manifest-pr] · [#2895][2895] | Planned · Secure desktop update delivery and independent compatibility. [#2895][2895] · [#2147][2147] |
| Mobile distribution and features | Shipped · iOS and Android store clients including chat, voice and mobile sharing. Google Play Services is part of Android's documented support scope. Mobile browser is unsupported by Discord. [App Store][ios] · [Google Play][play] · [Requirements][requirements] · [Mobile share][mobile-share] | Shipped phone browser/PWA for chat and foreground voice. Partial · signed Android APK preview with channel voice and camera, alongside browser chat. [Tagged README][release-readme] · [Android guide][conch-android] | Partial · iOS Simulator CI lane and explicitly limited device records. [iOS record][conch-ios] · [Android record][conch-android-voice] | Planned · Android Play readiness, future iOS distribution, shared frontend. [#2755][2755] · [#3003][3003] · [ADR-016][adr16] |
| Background, lock and notifications | Shipped · Server/channel notification controls, separate mobile settings, Android voice overlay and iOS CallKit integration. Lock/background capture policy by device, battery, reconnect and per-account push isolation unknown. [Desktop notifications][notify] · [Mobile notifications][mobile-notify] · [Android overlay][overlay] · [Voice help][voice-help] | Shipped · Channel/DM notification settings, optional Web Push and missed-call notice, Android preview UnifiedPush/ntfy with no Google services. Phone browser mutes on hide/lock. [Changes][changes] · [Mobile notification design][conch-notify] | Partial · Android lifecycle validation has emulator evidence and incomplete physical-device coverage. Desktop inactive-server badge work separate. [Android record][conch-android-voice] · [#2727][2727] | Planned · Validate wake, lock and safe transmit before broader distribution. [#2755][2755] · [#3003][3003] |
| Accessibility | Shipped · Accessibility settings include reduced motion, contrast and TTS rate, with documented platform differences. Assistive-tech matrix and conformance unverified. [Accessibility][access] · [Reduced motion][motion] | Partial · Keyboard shortcut sheet, region focus, screen-reader cues for PTT state and responsive/mobile controls. [Changes][changes] | Preview platform-specific acceptance still needed. [Client experience][experience] | Planned work through shared frontend acceptance, with screen-reader and input testing per platform. [#3003][3003] |
| Sign-in, recovery, MFA and passkeys | Shipped · Persistent desktop account sessions, MFA, passkeys and hardware security keys. Token-at-rest implementation on each platform is unknown. [Switcher][switcher] · [Passkeys][passkeys] | Shipped · Server-local sign-in and recovery, operator TOTP policy, kept desktop sign-ins and sensitive-action step-up. Android notification credential uses Keystore. [Changes][changes] · [ADR-012][adr12] · [ADR-018][adr18] | Main has keyring-outage retention fix and promotion revocation hardening. P1 opt-in password-only persistence is separately gated. [#2990][2990] · [PR #3049][3049] · [#2989][2989] | Planned · Browser kept operator sign-in with step-up; passkeys/OIDC are deferred in the documented onboarding decision. [#2257][2257] · [#2888][2888] · [ADR-009][adr9] |
| Guild and account switching | Shipped · Many guilds on one identity. Desktop account switcher documents up to five accounts. Mobile account switcher, simultaneous inactive-account notifications and ten independent service profiles are respectively unknown, unknown and N/A for the SaaS comparison. [Switcher][switcher] · [Server setup][setup] | Shipped desktop rail for separate Conch server profiles. Sessions and compatibility are per server. [Changes][changes] | Partial · Main includes additional restore/revocation handling. Inactive badges are separate. [#2990][2990] · [#2727][2727] | Planned · Optional shared identity inside one instance through draft #3017. Independent Core servers still need direct client support. [ADR-024 draft][adr24] · [#2147][2147] |
| Hosting, federation and data | Hosted guilds under Discord's terms and operator. Self-hosting a Discord service or federating independent instances has no supported deployment path in the public product model. DAVE covers eligible media, with server-processed text. Account data export available. [Setup][setup] · [Terms][terms] · [DAVE rollout][dave-live] · [Data package][export] | Shipped AGPL Core with operator-controlled DB/files, backups, optional LiveKit. Federation and E2EE are explicit charter non-goals for this scope. [Tagged README][release-readme] · [Deploy][deploy] · [Charter][charter] | Proposed tenant isolation, migrations and optional shared identity inside a Core instance. [ADR-024 draft][adr24] | Optional Cloud direction separate; federation tracked as future exploration. Hosted residency, SLA, portability contract and pricing unknown. [Cloud references][cloud-audit] · [#758][758] |
| Bots, AI, translation and tabletop | Shipped developer apps, slash commands, webhooks, Activities, a Social SDK and directory-listed RPG apps. Discoverable channel summaries have a scoped rollout. Developer policy restricts AI training on API message content without express permission. Conch-equivalent governed MCP approvals and native general AI voice participation unknown. [Commands][commands] · [Interactions][interactions] · [Apps][apps] · [Social SDK][social] · [RPG listing][rpg] · [Web presence][web-presence] · [Developer policy][dev-policy] | Shipped MCP agent principals with capabilities, human approvals, audit and a reference adapter. Self-hosted LibreTranslate for channel text is opt-in. Native first-party RPG integration unknown. [Tagged README][release-readme] · [Changes][changes] · [Avatar scope][avatars] | Main has chatbot wire shapes. This is preparatory work for native server bots. Tabletop character tokens are outside avatar scope. [#2924][2924] · [ADR-023][adr23] · [Avatar scope][avatars] | Planned · Optional server chatbot worker, later separately approved consented voice AI, translated captions and processing choices. RPG needs evidence of a specific integration demand. [#2915][2915] · [#786][786] · [Roadmap][roadmap] |
| Tiers and portability | Shipped · Free baseline, Nitro Basic, Nitro, guild boosts and paid ecosystem offerings. Account export and guild templates cover different slices. [Nitro][nitro] · [Boosts][boost] · [Data package][export] · [Templates][templates] | Shipped · Self-host feature access without a per-user subscription, subject to setup, operator permissions and platform capability. [Licence][conch-license] · [Release scope][release-readme] | #1817 tracks capabilities and avoids per-user feature paywalls. [#1817][1817] | Cloud commercial model unknown. Portability within optional multi-community architecture is design work. [Multi-community migration][migration] · [Cloud references][cloud-audit] |

### Media entitlement and platform checks

| Scenario | Documented ceiling or behavior | Interpretation for acceptance |
| --- | --- | --- |
| Free / Nitro Basic, unboosted guild or DM | Up to **720p30** baseline. Basic lists no HD streaming entitlement. Discord distinguishes share quality controls from current quality and says manual selection is unavailable through browser. [Go Live][golive] · [Nitro FAQ][nitro-help] | Start with a 720p30 match. Record actual sender and receiver values. Include DM separately from boosted guild channels. |
| Nitro / legacy Classic | Nitro up to **4K60** on the documented desktop path. The Go Live article groups Classic with Nitro, while the current Nitro FAQ describes **1080p60** for legacy Classic. Definitive current Classic maximum unknown. Nitro up to **1080p60** on iOS per Go Live. [Go Live][golive] · [Nitro FAQ][nitro-help] · [Basic launch][basic] | Treat platform, SKU and account entitlement as pins. Do not use a legacy SKU as the baseline. Record received quality at 1080p60 and 4K60 separately. |
| Boosted guild | Levels **1/2/3** use **2/7/14** boosts. Voice ceilings **128/256/384 kbps**. The FAQ lists **720p60** at level 1 and **1080p60** at level 2, inherited by level 3. [Boost FAQ][boost] | Keep Boost level and user Nitro separate. Voice bitrate cap is separate from Go Live bitrate and measured mouth-to-ear delay. |
| Linux desktop | November post documents Wayland ScreenCast via portal/PipeWire, KDE-specific GlobalShortcuts handling and whole-desktop sound or no sound. June help excludes Linux sound and November treats per-app Wayland capture as future. COSMIC, hotkey/mouse bind coverage, current per-distro rollout and audio capture scope on a specific build remain unknown. [Linux engineering][linux] · [Go Live][golive] | Test native Wayland and XWayland explicitly. Use identifiable target-app, unrelated-app and call-return audio to detect unintended audio and echo. |
| Windows, macOS, web, mobile | Help documents audio capture on Windows and macOS desktop, Chrome and mobile, with Android OS/app exceptions. Web PTT needs focus. Discord also documents an experimental Windows System Helper for elevated-game keybinds. [Go Live][golive] · [Mobile share][mobile-share] · [PTT][ptt] · [Windows helper][helper] | Pin OS/permissions, window versus monitor share, audio route, exact client and diagnostics. Validate a default and an elevated-app case separately. Record lock and mic behavior for both phones. |

## Workstream 3 · Business, switching and SWOT

### Commercial model and reach

| Offer | Public evidence and limits |
| --- | --- |
| Free / Nitro Basic / Nitro | D · Free access, with US reference prices **$2.99/month or $29.99/year** for Basic and **$9.99/month or $99.99/year** for Nitro in the May pricing guide. The US iOS listing corroborates both monthly prices. Regional pricing, tax, account eligibility and storefront can vary. No checkout was performed. Dedicated file guidance and the December Nitro FAQ put per-file upload tiers at **20 MB / 50 MB / 1 GB**, respectively. The older caps table lists **10 MB / 50 MB / 500 MB**. The December FAQ retains older reduction wording and gives 1 GB for Nitro, also announced in October. Use the dated figure with these qualifications. [Pricing guide][pricing] · [iOS listing][ios] · [Localized pricing][localized] · [Files][files] · [Nitro FAQ][nitro-help] · [October change log][octchange] · [Earlier caps table][caps] |
| Server boosts | D · The US iOS listing shows **$4.99/month** for one boost. Nitro includes two boosts and documents a 30% discount on more. Boosts fund guild-wide levels and separate perks such as role styles. Discord also offers game-server hosting through boosts or a subscription, with game/plan-dependent limits. This hosts game sessions within the product ecosystem. It does not confer control over Discord's communications service. [iOS listing][ios] · [Boost FAQ][boost] · [Game servers][game-host] |
| Other monetization | D · Nitro Rewards adds partner benefits. Premium Apps and Server Subscriptions/Shop monetize third-party features or communities. The creator support page describes a 90/10 split and the terms show applicable platform/processing fees. Discord also sells cosmetics, offers Orbs rewards and runs rewarded advertising including Dec 2026 Multi-Quests. Product-specific conversion, margins and revenue mix are unknown. [Nitro Rewards][rewards] · [Premium Apps][premium-app] · [Creator support][creator] · [Monetization terms][monetize] · [Orbs][orbs] · [Multi-Quests][quests] |
| Adoption, support and governance | D · Discord Inc. operates the service and publishes a support centre, status page, platform terms and enforcement transparency reports. Its 2026 Ads Manager release reports **more than 90 million daily active users as of Q2 2026**. This is a dated first-party metric with no independent count used here. The EU DSA regional active-recipient disclosure uses a different scope and period. Current global MAU, registered accounts, paid conversion, revenue, margin, profitability and support SLA are unknown in this review. [Ads release][ads] · [EU DSA metric][dsa] · [Terms][terms] · [Status and support][status] · [Transparency][transparency] |
| Conch Core and Cloud | D · Core is independently deployable. #1817 frames capability access without per-user feature paywalls. The #3017 design references private Cloud scope for placement, portability and pooling. I · An optional service could charge for operator work, such as setup, upgrades, backups and support, if verified demand and costs justify it. Keep capacity, support and egress transparent, and preserve independent Core operation and usable backups. No Cloud SKU, provider, tier, rate or launch date follows from this comparison. [Core deploy][deploy] · [#1817][1817] · [Public Cloud design references][cloud-options] · [Operations design][cloud-bench] |

### Why switch, and why stay

- **Switch or add a service for a bounded group (I).** An operator who wants local custody,
  explicit message audiences, reviewable agent actions and a server they can operate
  independently has a distinct reason to use Core. A small team already sharing agent work
  can run one recurring session with a consenting group and test joining, keeping sign-ins,
  hearing and being heard, receiving notifications and restoring its data. This claim depends
  on the host's competence and the measured device paths. [Tagged README][release-readme] ·
  [Charter][charter] · [Manual][manual] · [Deploy][deploy]
- **Stay for reach, continuity and assurance (I).** Discord's friend graph, shared identity,
  invitations, discovery, group calls, store distribution, bot ecosystem and platform moderation
  provide benefits that grow with the number of people already there. Eligible media E2EE is a
  substantive feature. Conch's same-server account scope, narrower client coverage and
  operator responsibility make a wholesale move harder. [Beginner guide][begin] ·
  [Web presence][web-presence] · [Apps][apps] · [Safety][safety] · [DAVE rollout][dave-live] ·
  [Conch release scope][release-readme]
- **Portability and consent (D, I).** Discord's user export contains account data and the user's
  sent messages. Guild templates copy selected structural configuration. An export/template
  migration of the whole community, ownership, consent, memberships, bots, messages and role
  semantics is unverified. I · Use fresh invitations and an operator-authored role/channel map
  for a pilot. Archive or transfer only data the relevant parties authorize through supported
  flows. Public exposure of discoverable Discord material now deserves an explicit review when
  an operator describes one service as private. [Data package][export] · [Templates][templates] ·
  [Discoverable web presence][web-presence] · [Developer policy][dev-policy] · [Conch invites][adr9]

| SWOT for Conch against Discord | Assessment |
| --- | --- |
| Strengths | I · Independent hosting, controllable retention and backups, explicit audiences, MCP capability gates and approval/audit workflows give small private groups a reason to choose Core. [Release scope][release-readme] · [Charter][charter] · [Manual][manual] |
| Weaknesses | I · Preview-dependent desktop/mobile media, version coupling and weaker cross-server continuity raise the cost of daily use. Server trust and narrower moderation reach matter for communities requiring hosted enforcement or media E2EE. [Release scope][release-readme] · [#2147][2147] · [#2727][2727] · [DAVE rollout][dave-live] |
| Opportunities | I · A verified mixed-device voice session, predictable account restoration and bounded notification behavior can unlock a small-group pilot. An optional managed service could reduce operator work once unit cost and support are understood. [#2641][2641] · [#2257][2257] · [#2755][2755] · [Cloud design references][cloud-audit] |
| Threats | I · Discord is closing the presumed Linux gap. It can combine distribution, partner benefits, matchmaking and an existing social graph in a way an independent deployment cannot replicate quickly. Exact comparative performance remains unknown. [Linux engineering][linux] · [Nitro Rewards][rewards] · [Discord Social SDK][social] |

## Workstream 4 · Ranked opportunities

**Inferred proposals.** Impact is user benefit for an existing small group. Effort is relative
delivery effort within the linked work, urgency is sequencing pressure, and risk covers
privacy, security, reliability or operational exposure. The order keeps alpha.33 voice,
PTT and streaming reliability first. Each item points to existing scope or synthesis.

| Rank | Acceptance or decision to carry into existing work | Impact | Effort | Urgency | Risk | Dependency and evidence |
| --- | --- | --- | --- | --- | --- | --- |
| **1** | Prove PTT release, intended share audio and stream recovery on supported physical Linux and Windows paths. Include focus loss, portal denial, reconnect, unexpected capture and clear fallback. | High | Medium | Alpha.33 first | High · open mic and unintended sound | B6–B8 and existing freeze. Discord's Linux changes justify retesting assumptions. [#2641][2641] · [#1603][1603] · [#2659][2659] · [#777][777] · [#2639][2639] · [Linux engineering][linux] |
| **2** | Keep sessions through ordinary restart, outages and keyring failures while preserving revocation and step-up. Test operator and member separately across desktop and browser/PWA. | High | Medium | Alpha.33 | High · credential exposure | B9/B10, auth decisions and security gates. Discord documents a persistent switcher and passkeys as a usability/security reference. [#2257][2257] · [#2989][2989] · [#2888][2888] · [#2990][2990] · [Switcher][switcher] · [Passkeys][passkeys] |
| **3** | Verify ten independent Core profiles restore and switch, with exactly-once intended inactive-server notification and no cross-profile leakage. Use guild navigation only as a separate product comparison. | High | Medium | Alpha.33 acceptance | High · identity/notification isolation | B9, kept session work and rail badges. [#2727][2727] · [#2257][2257] · [#2147][2147] · [Discord setup][setup] |
| **4** | Make a physical Android/iOS lifecycle run sheet the basis for mobile claims. Validate delayed/denied push, battery, lock, audio routes and no unintended transmit, with a separate no-Google Android lane. | High | Medium–high | Alpha.33 validation | High · background capture and session drift | B12, Android distribution and shared UI design. Treat Simulator as supplementary. [#2755][2755] · [#3003][3003] · [Android record][conch-android-voice] · [iOS record][conch-ios] · [Discord mobile notifications][mobile-notify] |
| **5** | Exercise signed update, supported rollback, preserved profiles and compatibility across staggered server/client upgrades. Measure the distribution failures that block a call. | High | High | Alpha.33 follow-through | High · signing, rollback and data integrity | B4/B9, ADR-022 publish/sign gates and #2147 compatibility. Discord documents in-place Linux updates. [#2895][2895] · [#2147][2147] · [ADR-022][adr22] · [Linux engineering][linux] |
| 6 | Show requested and received media quality and audio-source state consistently. Establish the matched 720p30 baseline before paying for tests of higher ceilings. | High | Medium | After real-path checks | Medium · misleading diagnostics | B7/B8, #1614 already owns the selector and stats. [#1614][1614] · [#2639][2639] · [Go Live][golive] |
| 7 | Verify invite-to-first-message/call with an expiring channel invite and a returning account. Capture exit points and clarity of visibility. | Medium–high | Low–medium | Short | Medium · invite overscope | Existing invitation and permission work. Discord's Community flow is a discoverability reference. [#2910][2910] · [#2265][2265] · [ADR-009][adr9] · [Server setup][setup] |
| 8 | Test effective-permission previews and moderator action audit with a restricted role, channel override scenario and revocation across text and media. | High | High | Medium | High · authorization drift | Permissions V2 and its security review. AutoMod provides examples of operator rule setup, feedback and audit. [#2265][2265] · [Conch moderation design][conch-mod] · [Discord permissions][perms] · [AutoMod][automod] |
| 9 | Include phone large text, keyboard-only joins and screen-reader transmit/leave states as shared frontend acceptance across surfaces. | Medium–high | Medium | Short / medium | Medium · regressions across platform bridges | Existing #3003, client focus and state work. [#3003][3003] · [Conch changes][changes] · [Discord accessibility][access] |
| 10 | Distinguish write acknowledgement, visible delivery, search indexing and media return in diagnostics. Hold the optional LiveKit and embedded SQLite baseline pending results. | Medium–high | Medium | Medium | Low–medium · measurement overhead | B1–B7, B11 and synthesis. [#3016][3016] · [ADR-002][adr2] · [ADR-004][adr4] · [Discord tracing][tracing] · [Search indexing][index] |
| 11 | Demonstrate a scoped MCP invoke → proposal → human decision → audit with an explicit audience. Evaluate optional server bots against disclosure, egress, spend and per-track voice consent. | High for agent teams | Medium–high | Medium | High · private content and actions | Existing MCP plus #2915 and ADR-023 gates. [Manual][manual] · [#2915][2915] · [ADR-023][adr23] · [Discord interactions][interactions] |
| 12 | Use one design for portability acceptance: export/restore an operator-owned synthetic community, verify permission and attachment integrity, document transfer limits. | Medium–high | High | Medium / long | High · data loss or isolation failure | #3017 migration design, #2147 compatibility, Cloud #54 as publicly referenced. [#3017][3017] · [Migration design][migration] · [Cloud design references][cloud-options] · [Discord templates][templates] |
| 13 | Validate opt-in self-hosted translation of scoped chat and retain disclosure and author/audience protections before considering captions. | Medium | Medium | Medium / long | High · processing and consent | Existing translation work and #786. [#2501][2501] · [#786][786] · [ADR-021][adr21] · [Privacy policy][privacy] |
| 14 | Use small-group demand and measured operations costs to assess optional Cloud. Evaluate setup/support, backups, egress and sandboxed media placement while keeping Core capability access independent. | Medium–high | High | Long | High · commercial and operational exposure | #1817 and public design references to Cloud #16/#54/#60/#78/#79. [#1817][1817] · [Cloud ops design][cloud-bench] · [Cloud placement alternatives][cloud-options] · [Nitro and boosts][boost] |
| 15 | Retain tactical voice nets and permitted RPG integration as demand tests after reliability. Use existing API/agent capabilities against a clearly defined tabletop task before considering a native subsystem. | Medium in target groups | Medium–high | Long | Medium–high · audience routing and commitments | B5/B8, existing V5 and #2915, current avatar scope. [Roadmap][roadmap] · [ADR-005][adr5] · [#2915][2915] · [Avatar design][avatars] · [Discord RPG example][rpg] |

**Short term (I).** Accept the five ranked alpha.33 reliability and reach items through their
existing issues. Collect matched ordinary-client B7/B8 evidence and independent Core B9/B10
evidence first if hardware and scope are authorized. [#2641][2641] · [#2257][2257] · [#3016][3016]

**Medium term (I).** Put permissions, accessible cross-platform behavior and agent workflows
behind demonstrated product acceptance. Use read/write latency, reconnect and isolation
results to decide whether any technical work beyond present plans is needed. [#2265][2265] ·
[#3003][3003] · [#2915][2915] · [#2147][2147]

**Long term (I).** Assess Cloud as optional operations, and multi-community isolation and
portability as their own decisions. Keep broad public discovery, consumer ads and paid
quality gates outside this response. A new media stack, federation, a native tabletop
subsystem or a change to the encryption model would require separately demonstrated demand
and the applicable owner review. [#1817][1817] · [#3017][3017] · [#758][758] · [Charter][charter]

## Synthesis handoff, limitations and owner decisions

- **For [#2141][2141] and [#3016][3016] (I)**, carry three separate comparisons into the common
  matrix covering ten guilds on one account, Discord desktop switching among up to five
  accounts, and independent Core profiles. Carry a separate variable for user tier, guild boosts and actual
  output. Mark SaaS resource metrics unavailable. [Switcher][switcher] · [Boost FAQ][boost] ·
  [Fluxer procedure][fluxer-plan]
- **Disconfirming evidence (D).** Discord already documents Wayland global PTT and GPU capture,
  media E2EE, and boosted high quality for a guild. Its edge engineering describes cases in
  which geographic proximity and hardware availability failed to predict call quality. The
  Linux audio and Classic tier publication conflicts should stay visible in the synthesis.
  [Linux][linux] · [Go Live][golive] · [Nitro FAQ][nitro-help] · [DAVE rollout][dave-live] ·
  [Voice edge][edge]
- **Limits.** Proprietary client builds and service internals were available only through
  published sources. Exact service revision, negotiated codecs, real-device PTT/capture,
  steady-state CPU/GPU, battery, actual latency and full recovery semantics are unknown. No
  physical hardware, client account, telemetry or isolated workload was used for this review.
  No raw run data exists. Cloud pricing, support commitments and deployment are unknown here.
  [December patch notes][decpatch] · [Public Cloud references][cloud-audit]
- **Owner decisions.** Approve any isolated equipment, work accounts, allowable workloads and
  evidence location before running the appendix. Discord automated or load cases need explicit
  provider authorization and applicable terms clearance as well. Decide any roadmap change,
  Cloud offering, cryptographic threat-model change, dependency, licensing/reuse or release
  through the separate owner gates. [Discord Terms][terms] · [Developer policy][dev-policy] ·
  [Conch authority][charter] · [#2142][2142]

## Appendix A · Reproducible benchmark procedure

**Status is not run for every case.** IDs, headline metrics, control VM, load sizes and repetitions follow
[#3013][3013]'s [Fluxer appendix][fluxer-plan] for the shared [#3016][3016] protocol.
[#2140][2140], [#3014][3014] and [#3015][3015] are sibling studies. The prior Fluxer run
contributes procedure and controls here. No result from that run is a Discord measurement.

### Lanes and pins

1. **Isolated self-host lane.** Use a disposable Ubuntu 24.04 VM with 2 vCPU, 4 GiB RAM and
   40 GB SSD-backed disk per product/configuration. Use the same hypervisor, isolated edge
   and allotted hardware, and record host contention. Run Conch core only and then with
   LiveKit. Count the actual deployed components, including TLS edge and media/TURN if
   used, with container runtime overhead listed separately. Embedded search stays enabled.
   Use release alpha.32 first and a separately labeled main or next release cohort.
   The reference deploy pin is LiveKit **v1.13.7**, digest recorded in the tagged service
   unit. Browser SDK **2.22.3** and Rust SDK **0.9.4** at alpha.32. [Fluxer procedure][fluxer-plan] ·
   [Conch deploy][deploy] · [Tagged LiveKit pin][lk-pin] · [Tagged web pin][web-pin] · [Tagged Rust pin][rust-pin]
2. **Ordinary Discord lane.** With consent and approval, use unlisted test guilds with invited
   testers, supported clients and ordinary interactions. Compare small-room human tests to
   a Conch deployment over a comparable WAN path and separately label LAN controls. Discord
   service startup, CPU, RSS, disk, egress and deployment/restart are **unavailable**.
   Observe client resource use and end-to-end effects only. No self-bots, undocumented
   endpoints, reverse engineering, attempts to manipulate Discord servers or public-service
   stress. The B2/B5 synthetic workloads are for isolated self-hosting. Even private guilds
   share Discord's production service. An exceptional authorized provider test would be
   a new scope. [Discord Terms][terms] · [Developer policy][dev-policy] · [Rate limits][rate-limits]
3. **Clients.** Use the same physical RTX 4090 workstation across reciprocal products where
   supported. Boot Pop!_OS 24.04 COSMIC Wayland, Fedora KDE Plasma Wayland and Windows 11
   separately. Include an Intel/AMD VA-API Linux system, Apple silicon macOS hardware,
   Chrome and Firefox desktop, Safari on macOS/iOS as supported, and physical Android
   with and without Play Services and a physical iPhone. Pin CPU/GPU/RAM, board and power
   profile, display scaling and refresh, distribution/kernel/compositor/portal/PipeWire,
   driver, audio interfaces, phone model/OS/patch and thermal state. Record interpreter or
   emulator separately where used. Discord's unsupported no-Google Android/mobile browser
   paths get an explicit unsupported status. [Discord requirements][requirements] ·
   [Conch platform matrix][release-readme] · [Fluxer procedure][fluxer-plan]
4. **Build and feature manifest.** Before each session record installer/store channel, SHA-256
   for downloaded artifacts where available, exact Discord host/module and app build from
   documented UI, browser versions and Conch tag/commit. Keep fixed snapshots only where
   supported. If the SaaS client changes between repeats, split the cohort. Pin account tier,
   Boost level, call type, OS mic/capture permissions, actual SFU route region if exposed
   by supported diagnostics, TURN state, codec and frame settings, capture size, target FPS,
   bitrate setting, encode/decode acceleration, noise suppression, gain, PTT release delay,
   notification settings and Android battery policy. Use unknown for hidden values.
5. **Equivalence and networks.** Default comparison is free/unboosted at 720p30, then 1080p60
   and 4K60 only for supported and matched settings, with boosted and Nitro cohorts
   distinct. Retain default adaptive and matched-control strata separately. Use Opus voice
   at a common supported setting. Record negotiated values and treat unmatched or unknown
   codec/bitrate as a separate stratum. Use a clean profile, an added 50 ms RTT (25 ms
   each way), 1% independent directional loss, and 3% loss with 30 ms added jitter
   (pin the directional delay distribution, seed, and measured RTT). Apply impairment
   only at a controlled test-client link. Keep access, receiver and intervening traffic
   equal, log baseline path and impairment together, and describe uncontrolled client-to-SaaS
   routing and regional placement. [Go Live][golive] · [Discord voice API][voice] ·
   [Voice edge][edge] · [Fluxer procedure][fluxer-plan]

### Fixtures, collection and repetitions

- Seed a synthetic text fixture with 10,000 text messages at 256 bytes per message on the
  isolated server, including sequence IDs and timestamps across five channels. Use a
  deterministic 64 KiB attachment once a minute during B2, outside the text message rate,
  and report the attachment trace separately. Use a publisher/subscriber for Conch's REST/WS
  workload and a separate manual UI trace for the Discord lane. Keep immutable fixtures per
  run and rotate execution order across products and profiles. Restore the seeded snapshot
  before each steady-load repeat and use a fresh data directory for first-start measures.
  Distinguish first login, authenticated cold start and warm resume. Record failed attempts
  and timeouts. [Conch benchmark design][cloud-bench] · [Fluxer procedure][fluxer-plan]
- Use a clean, generated audio marker sequence over a virtual loop for isolated load plus a
  calibrated physical speaker/mic or line loop on a common multichannel recorder for
  real-device mouth-to-ear and PTT. Measure sender reference and receiver on the same
  clock. Record noise suppression, clipping, OS indicators and local loop delay. Report
  playout jitter and marker loss separately from packet jitter/loss exposed by supported
  diagnostics. Measure RTT separately from one-way audio latency.
- Use the same locally generated 1080p60 and 4K60 high-motion test clips with a unique
  frame counter and a synchronized audio chirp. Separate capture, encode, receive, decode
  and render readings with supported diagnostics only. At each endpoint record actual
  resolution/FPS and bitrate where observable, dropped/duplicated frames, CPU, GPU video
  engines, audio delivery and A/V skew. Film both displays with a shared timebase for
  glass-to-glass delay and rendered FPS, including when internal counters are unavailable.
  Use a one-viewer baseline, then a slow second viewer and a join/leave. Track target-app,
  unrelated-app and call-return chirps to detect wrong-source capture and echo. Missing
  counters stay unavailable. No inference of encoded resolution or FPS from a UI setting.
- Sample 10 minutes idle every 10 s, collect a 15-minute steady loaded window, and use at
  least five independent repetitions per case and ten latency/recovery repetitions per
  matched cell. For PTT perform 20 deliberate press/release trials per input and state.
  Report median, p95, range, failures and raw sample counts. At five repeats nearest-rank
  p95 is the maximum. Use per-process CPU normalized to one core, RSS, PSS where available,
  cgroup total and anonymous memory for isolated Linux, and separate whole-system overhead.
  Use `pidstat`, `smem`, cgroup counters, `iostat` and interface byte counters for Core,
  supported system/GPU counters on Windows/macOS, and documented WebRTC diagnostics or
  LiveKit metrics where allowed. Mark baselines and sampling overhead consistently.
- Preserve only approved sanitized files later. Use fields for case, lane, build/capability
  manifest, platform, physical/emulated, synthetic actor/role, repeat, profile, tier,
  duration, unit, sample count, failure/status and metric origin. Keep **unsupported**,
  **N/A**, **unknown/unavailable** and **not run** distinct. Redact endpoint addresses,
  invite links, tokens, account identifiers, platform debug identifiers and people.
  [Fluxer procedure][fluxer-plan] · [Conch benchmark design][cloud-bench] · [Discord terms][terms]

### Cases

| ID | Procedure and measurements | Comparison rule | Result |
| --- | --- | --- | --- |
| B1 | Clean isolated boot to health, with and without LiveKit. Record cold start and 10-minute idle server CPU/RSS/PSS, cgroup memory and per-component cost, then authenticated startup to usable client and idle client metrics. | Server metrics Core lane only. Discord client startup alone is comparable at same client state. | Not run |
| B2 | Isolated Core 50 synthetic users, 10 messages/s total for 15 minutes via REST/WS, including scoped unread and attachments. Measure server/client CPU/RSS, send-to-visible and search delay, delivery loss and duplicates. Repeat B2 with B5 for mixed concurrency. Discord ordinary small manual chat case uses the same UI fixture and timing. | Fluxer clean isolated chat p95 target <250 ms, recorded as a shared test target. Discord ordinary chat results never stand in for 50-user load. | Not run |
| B3 | Measure DB, WAL, attachment/component disk and on-wire egress per hour during B2/B5 and post-quiescence. Separate client bytes, baseline background traffic, and deployment overhead. | Discord server side unavailable. Only count client bytes on authorized test devices. | Not run |
| B4 | On isolated Core, restart and perform a supported prior-to-current upgrade, then exercise a documented rollback with backups. Check posts, files, memberships and saved profile state. On Discord record supported client update/restart only if an update is offered. | Any authorized data loss or wrong-session restoration fails the relevant isolated acceptance. Discord server restart and upgrade N/A. | Not run |
| B5 | Core isolated tests with 10 then 25 simultaneous synthetic voice participants, fixed talking pattern and channel with concurrent chat, with CPU/RSS, end-to-end audio, jitter, loss, bitrate and reconnect logs. Discord lane uses a small private ordinary call with consenting participants and the same audio fixture. | Match comparable small-group client cells. Use isolated tests for capacity. | Not run |
| B6 | Interrupt the controlled link for 5 s and record time to audible/visible recovery, missing markers, duplicate events and whether transmit reopens without fresh input. Add isolated Core restart and LiveKit restart separately. | Repeat for voice and ongoing screen share. Discord backend restart unavailable. Wrong-audience or unintended transmit fails. | Not run |
| B7 | Compare 720p30, 1080p60 and 4K60 using supported window/display capture and actual capture/encoded/received/rendered FPS, resolution, bitrate, delay, A/V skew and sender/receiver CPU/GPU. Test supported NVENC, VA-API and software separately. Audit audio scope and downgrade/recovery with added loss and slow viewer. | Compare only equivalent entitlement, platform, path, measured settings and instrumentation. Record advertised limits alongside observed values. | Not run |
| B8 | Test COSMIC and KDE Wayland with focus elsewhere and mode recorded, keyboard and supported mouse bind, then Windows non-elevated/elevated and browser focus loss, plus macOS if supported. Deny/revoke portal, unplug input, suspend/reconnect and repeat while watching a share. | Fluxer shared acceptance target is onset within 150 ms and transmit cut on release in 20/20 trials. Record release latency and configured delay separately. Any stuck transmit or wrong audio source fails the safety case. | Not run |
| B9 | Core ten independent synthetic server profiles, each with distinct audience, notification marker and room; five restarts, twenty switches after warm-up, one supported upgrade, offline server/reconnect and one inactive mention per profile. For Discord measure ten guilds on one test identity, and separately desktop switching up to the documented five accounts. | Record click-to-usable, restored sessions, exactly-one eligible notice, no cross-profile leak and no unexpected re-sign-in. Private-guild switching is a UX reference. Ten independent Discord instances are N/A. | Not run |
| B10 | On a disposable Linux desktop user profile for Core, exercise unavailable/locked keyring at start, lock mid-session, and Secret Service restart mid-session. Recover and verify explicit sign-out and revocation still work. Discord ordinary restart can record sign-in UX if approved. | No unintended deletion of a valid saved session. Discord storage implementation unknown and no token-store inspection. | Not run |
| B11 | Measure window shown, usable chat, input-to-paint for channel change, RSS and CPU with one and ten logical scopes, capture idle/off/on and viewing. | Compare equal client work with account/profile model and platform mode stated. Record battery/power separately where collected. | Not run |
| B12 | On physical Android and iPhone, exercise foreground, Home, lock for one minute, reconnect Wi-Fi/cellular, incoming call/audio-route change, app killed and battery saver. Record push exactly once, delivery delay, % battery/h, mic/camera use, room/reconnect time and indicator at lock/unlock. Measure a 60-minute screen-off idle and matched voice lane, with five repeats and ten transitions. | For Conch safe transmit, lock/reconnect must never begin an unintended send and any transmit while locked fails the shared default safety case. Label intentional Discord open-mic background separately as supported behavior if verified. Do not compare emulators to physical battery or capture. | Not run |

**Cleanup and cost.** Tear down approved isolated instances and fixture accounts, remove local
test profiles and revoke push registrations and temporary invitations. Delete authorized test
guild content or guilds through official controls as agreed with the owner. Confirm sanitized
artifacts have no secrets before retention. Hosting, hardware, device tester time and any paid
entitlement cost are unestimated until the owner selects a run scope. No resources were
provisioned for this report. [Fluxer procedure][fluxer-plan] · [Discord Terms][terms]

## Primary source register

All entries and issue sources were read **2026-12-17**. A date in parentheses identifies the
source's publication or displayed update when material to the comparison.

- **Current product and distribution** · [Download][download], [Status][status], [December patch
  notes][decpatch] (2026-12-14), [September patch notes][septpatch] (2026-09-08),
  [App Store][ios] (358.0), [Google Play][play] (updated 2026-12-14), [OS requirements][requirements]
  (updated 2026-07-21), [Voice minimums][minimum], [Linux engineering][linux] (2026-11-12).
- **Public architecture** · [Elixir tracing][tracing] (2026-03-04), [Maxjourney][max] (2023-10-25),
  [Message storage][store] (2023-03-06), [Search indexing][index] (2025-04-24),
  [Historical voice][historical-voice] (2018), [Voice edge][edge] (2026-06-09),
  [Streaming technology][stream] (2024-03-05), [DAVE rollout][dave-live] (2026-05-18),
  [DAVE 1.1.4][dave], [API v10][reference] and [Voice Gateway v8][voice],
  [Social SDK public release notes][social-notes] (1.10.19337, 2026-09-01).
- **Changing product limits and policy** · [Go Live help][golive] (updated 2026-06-19),
  [Nitro pricing guide][pricing] (2026-05-11), [Nitro FAQ][nitro-help] (updated 2026-12-16),
  [Files][files] (updated 2026-09-30), [Boosts][boost] (September 2026 update),
  [Discoverable web presence][web-presence] (December 2026 update), [Terms][terms] and
  [Privacy policy][privacy] (effective 2026-12-15).
- **Conch and synthesis** · [Published release][release], [tagged README][release-readme],
  [main commit][main], [ROADMAP.md][roadmap], [ADR-000][charter], [#2142][2142], [#2141][2141],
  [#3016][3016] and [Fluxer benchmark procedure][fluxer-plan]. Repository-relative links refer
  to the main snapshot unless a tagged link is provided.

[download]: https://discord.com/download
[status]: https://discordstatus.com/
[decpatch]: https://discord.com/blog/discord-patch-notes-december-14-2026
[septpatch]: https://discord.com/blog/discord-patch-notes-september-8-2026
[ios]: https://apps.apple.com/us/app/discord-talk-play-hang-out/id985746746
[play]: https://play.google.com/store/apps/details?hl=en_US&id=com.discord
[requirements]: https://support.discord.com/hc/en-us/articles/213491697-What-are-the-OS-system-requirements-for-Discord
[minimum]: https://support.discord.com/hc/en-us/articles/38025123604631-Minimum-Client-Version-Requirements-for-Voice-Chat
[reference]: https://docs.discord.com/developers/reference
[gateway]: https://docs.discord.com/developers/events/gateway
[voice]: https://docs.discord.com/developers/topics/voice-connections
[dave-src]: https://github.com/discord/dave-protocol/blob/main/protocol.md
[dave]: https://daveprotocol.com/
[dave-license]: https://github.com/discord/dave-protocol/blob/main/LICENSE
[lib]: https://github.com/discord/libdave/releases
[libcommit]: https://github.com/discord/libdave/commit/b5463c443df74db75a713c775b09a847621e6d62
[lib-license]: https://github.com/discord/libdave/blob/v1.3.0%2Fcpp/LICENSE
[social-notes]: https://discord.com/developers/docs/social-sdk/release_notes.html
[social]: https://discord.com/developers/social-sdk
[setup]: https://support.discord.com/hc/en-us/articles/33023827550359-Discord-Server-Setup-Guide
[begin]: https://support.discord.com/hc/en-us/articles/360045138571-Beginner-s-Guide-to-Discord
[templates]: https://support.discord.com/hc/en-us/articles/360041033511-Server-Templates
[linux]: https://discord.com/blog/discord-linux-a-year-of-upgrades
[golive]: https://support.discord.com/hc/en-us/articles/360040816151-Go-Live-and-Screen-Share
[boost]: https://support.discord.com/hc/en-us/articles/360028038352-Server-Boosting-FAQ
[dave-live]: https://discord.com/blog/every-voice-and-video-call-on-discord-is-now-end-to-end-encrypted
[dave-help]: https://support.discord.com/hc/en-us/articles/25968222946071-End-to-End-Encryption-for-Audio-and-Video
[dave-web]: https://discord.com/blog/bringing-dave-to-all-discord-platforms
[tracing]: https://discord.com/blog/tracing-discords-elixir-systems-without-melting-everything
[edge]: https://discord.com/blog/how-we-moved-discord-voice-to-the-edge
[rn]: https://discord.com/blog/supercharging-discord-mobile-our-journey-to-a-faster-app
[max]: https://discord.com/blog/maxjourney-pushing-discords-limits-with-a-million-plus-online-users-in-a-single-server
[store]: https://discord.com/blog/how-discord-stores-trillions-of-messages
[index]: https://discord.com/blog/how-discord-indexes-trillions-of-messages
[oauth]: https://docs.discord.com/developers/topics/oauth2
[perms]: https://docs.discord.com/developers/topics/permissions
[commands]: https://docs.discord.com/developers/interactions/application-commands
[interactions]: https://docs.discord.com/developers/interactions/receiving-and-responding
[historical-voice]: https://discord.com/blog/how-discord-handles-two-and-half-million-concurrent-voice-users-using-webrtc
[stream]: https://discord.com/blog/how-it-all-goes-live-an-overview-of-discords-streaming-technology
[terms]: https://discord.com/terms
[discovery]: https://support.discord.com/hc/en-us/articles/360030843331-Enabling-Server-Discovery
[web-presence]: https://support.discord.com/hc/en-us/articles/44049845164823-Discoverable-Server-Web-Presence
[group]: https://support.discord.com/hc/en-us/articles/223657667-Group-Chat-and-Calls
[threads]: https://support.discord.com/hc/en-us/articles/4403205878423-Threads-FAQ
[search]: https://support.discord.com/hc/en-us/articles/115000468588-How-to-Use-Search-on-Discord
[files]: https://support.discord.com/hc/en-us/articles/25444343291031-File-Attachments-FAQ
[automod]: https://support.discord.com/hc/en-us/articles/4421269296535-AutoMod-FAQ
[raid]: https://support.discord.com/hc/en-us/articles/10989121220631-How-to-Protect-Your-Server-from-Raids-101
[safety]: https://discord.com/safety-library
[warning]: https://support.discord.com/hc/en-us/articles/18210965981847-Discord-Warning-System
[ptt]: https://support.discord.com/hc/en-us/articles/211376518-Voice-Input-Modes-101-Push-to-Talk-Voice-Activated
[voice-help]: https://support.discord.com/hc/en-us/articles/360045138471-Discord-Voice-and-Video-Troubleshooting-Guide
[stage]: https://support.discord.com/hc/en-us/articles/1500005513722-Stage-Channels-FAQ
[mobile-share]: https://support.discord.com/hc/en-us/articles/360058862134--Mobile-Screenshare-FAQ
[notify]: https://support.discord.com/hc/en-us/articles/215253258-Notifications-Settings-101
[mobile-notify]: https://support.discord.com/hc/en-us/articles/218892547--Mobile-Notifications-Settings-101
[overlay]: https://support.discord.com/hc/en-us/articles/360042693171-Mobile-Voice-Overlay-Android
[access]: https://support.discord.com/hc/en-us/articles/1500010454681-Accessibility-Settings-Tab
[motion]: https://support.discord.com/hc/en-us/articles/360040613412-Reduced-Motion-Setting
[switcher]: https://support.discord.com/hc/en-us/articles/4412732047127-Discord-Account-Switcher-FAQ
[passkeys]: https://support.discord.com/hc/en-us/articles/25966860846231-Security-Keys-Passkeys-and-Passwordless-Login-on-Discord
[privacy]: https://discord.com/privacy/policy/
[retention]: https://support.discord.com/hc/en-us/articles/5431812448791-How-long-Discord-keeps-your-information
[export]: https://support.discord.com/hc/en-us/articles/360004957991-Your-Discord-Data-Package
[apps]: https://support-apps.discord.com/hc/en-us/articles/26593412574359-How-to-Use-Apps
[rpg]: https://discord.com/discovery/applications/1576326258755772629
[dev-policy]: https://support-dev.discord.com/hc/en-us/articles/8563934450327-Discord-Developer-Policy
[nitro]: https://discord.com/nitro
[nitro-help]: https://support.discord.com/hc/en-us/articles/115000435108-What-are-Nitro-Nitro-Basic
[basic]: https://discord.com/blog/introducing-discord-nitro-basic
[helper]: https://support.discord.com/hc/en-us/articles/34853435033367-Discord-System-Helper
[pricing]: https://discord.com/blog/beginners-guide-to-nitro
[localized]: https://support.discord.com/hc/en-us/articles/4407269525911-Localized-Pricing-on-Discord
[octchange]: https://discord.com/blog/discord-update-october-22-2026
[caps]: https://support.discord.com/hc/en-us/articles/33694251638295-Discord-Account-Caps-Server-Caps-and-More
[game-host]: https://support.discord.com/hc/en-us/articles/35370817986839-Game-Servers
[rewards]: https://discord.com/blog/nitro-rewards
[premium-app]: https://support-apps.discord.com/hc/en-us/articles/26501767768471-Premium-App-FAQ
[creator]: https://creator-support.discord.com/hc/en-us/articles/10423011974551-Server-Shop-For-Server-Owners-and-Admins
[monetize]: https://support.discord.com/hc/en-us/articles/5330075836311-Monetization-Terms
[orbs]: https://support.discord.com/hc/en-us/articles/30593690165783-Discord-Orbs-FAQ
[quests]: https://discord.com/press-releases/discord-introduces-multi-quests-a-new-advertising-format
[ads]: https://discord.com/press-releases/discord-opens-advertising-to-brands-of-all-sizes-with-ads-manager-and-video-quests
[dsa]: https://support.discord.com/hc/en-us/articles/12477677109143-Digital-Services-Act-Information-on-Average-Monthly-Active-Recipients-in-the-European-Union
[transparency]: https://discord.com/safety-transparency
[rate-limits]: https://docs.discord.com/developers/topics/rate-limits

[release]: https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32
[release-readme]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/README.md
[main]: https://github.com/njdaniel/conch/commit/7fff976c6960b3e2b3bc42fa008912adf1012312
[changes]: ../../CHANGELOG.md#010-alpha32---2026-12-15
[roadmap]: ../../ROADMAP.md
[manual]: ../manual.md
[deploy]: ../deploy.md
[experience]: ../design/client-experience.md
[direct-design]: ../design/direct-messages.md
[conch-perms]: ../design/permissions-v2/03-design.md
[conch-mod]: ../design/moderation.md
[conch-linux]: ../desktop/linux.md#what-works-where
[conch-win]: ../desktop/windows.md
[conch-win-voice]: windows-desktop-capabilities.md
[conch-audio]: ../design/linux-share-audio.md
[conch-android]: ../mobile/android-install.md
[conch-ios]: mobile-ios-voice.md
[conch-android-voice]: mobile-android-voice.md
[conch-notify]: ../design/mobile-notifications.md
[avatars]: ../design/avatars.md
[voice-design]: ../design/voice-control-plane.md
[cloud-audit]: ../design/multi-community/01-audit.md
[cloud-options]: ../design/multi-community/02-alternatives.md
[cloud-bench]: ../design/multi-community/08-benchmarks-ops.md
[migration]: ../design/multi-community/07-migration.md
[fluxer-plan]: fluxer-competitive-analysis.md#appendix-a-benchmark-procedure
[charter]: ../adr/ADR-000-charter.md
[adr1]: ../adr/ADR-001-mcp-native-architecture.md
[adr2]: ../adr/ADR-002-single-binary-sqlite.md
[adr3]: ../adr/ADR-003-multi-human-access.md
[adr4]: ../adr/ADR-004-voice-via-livekit.md
[adr5]: ../adr/ADR-005-nets-and-whispers.md
[adr6]: ../adr/ADR-006-rust-voice-client.md
[adr7]: ../adr/ADR-007-client-interfaces.md
[adr9]: ../adr/ADR-009-guests-and-open-joining.md
[adr12]: ../adr/ADR-012-optional-operator-totp.md
[adr13]: ../adr/ADR-013-one-community-model.md
[adr14]: ../adr/ADR-014-fixed-roles-configurable-permissions.md
[adr15]: ../adr/ADR-015-webcam-video.md
[adr16]: ../adr/ADR-016-mobile-app.md
[adr17]: ../adr/ADR-017-local-direct-messages-and-calls.md
[adr18]: ../adr/ADR-018-account-recovery.md
[adr21]: ../adr/ADR-021-optional-translation-providers.md
[adr22]: ../adr/ADR-022-desktop-updates.md
[adr23]: ../adr/ADR-023-server-chatbots.md
[adr24]: ../adr/drafts/ADR-024-multi-community-instances.md
[conch-license]: ../../LICENSE
[lk-pin]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/ops/deploy/livekit.service#L40
[web-pin]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/web/package.json#L18
[rust-pin]: https://github.com/njdaniel/conch/blob/b1084dd62eb6c313dce1e4c532741e3020c17473/voice/Cargo.toml
[manifest-pr]: https://github.com/njdaniel/conch/pull/3030
[2968]: https://github.com/njdaniel/conch/pull/2968
[3049]: https://github.com/njdaniel/conch/pull/3049
[758]: https://github.com/njdaniel/conch/issues/758
[777]: https://github.com/njdaniel/conch/issues/777
[786]: https://github.com/njdaniel/conch/issues/786
[1501]: https://github.com/njdaniel/conch/issues/1501
[1603]: https://github.com/njdaniel/conch/issues/1603
[1614]: https://github.com/njdaniel/conch/issues/1614
[1817]: https://github.com/njdaniel/conch/issues/1817
[2140]: https://github.com/njdaniel/conch/issues/2140
[2141]: https://github.com/njdaniel/conch/issues/2141
[2142]: https://github.com/njdaniel/conch/issues/2142
[2147]: https://github.com/njdaniel/conch/issues/2147
[2257]: https://github.com/njdaniel/conch/issues/2257
[2265]: https://github.com/njdaniel/conch/issues/2265
[2501]: https://github.com/njdaniel/conch/issues/2501
[2639]: https://github.com/njdaniel/conch/issues/2639
[2641]: https://github.com/njdaniel/conch/issues/2641
[2659]: https://github.com/njdaniel/conch/issues/2659
[2727]: https://github.com/njdaniel/conch/issues/2727
[2755]: https://github.com/njdaniel/conch/issues/2755
[2888]: https://github.com/njdaniel/conch/issues/2888
[2895]: https://github.com/njdaniel/conch/issues/2895
[2910]: https://github.com/njdaniel/conch/issues/2910
[2915]: https://github.com/njdaniel/conch/issues/2915
[2924]: https://github.com/njdaniel/conch/issues/2924
[2989]: https://github.com/njdaniel/conch/issues/2989
[2990]: https://github.com/njdaniel/conch/issues/2990
[3003]: https://github.com/njdaniel/conch/issues/3003
[3013]: https://github.com/njdaniel/conch/issues/3013
[3014]: https://github.com/njdaniel/conch/issues/3014
[3015]: https://github.com/njdaniel/conch/issues/3015
[3016]: https://github.com/njdaniel/conch/issues/3016
[3017]: https://github.com/njdaniel/conch/issues/3017
