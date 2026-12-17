# Stoat competitive analysis

Issue [#2140][i2140] · shared synthesis [#3016][i3016] · 2026-12-17 · desk research

## Evidence labels

- **Documented** covers official product statements, release notes, operator docs and code at the cited ref. A maintainer's or reporter's test is attributed to that person or role. Source shows the implementation or configuration at that ref. The deployed hosted build and runtime behavior require separate evidence.
- **Observed** is reserved for behavior exercised for this report. There are **no observed product results**. No apps were installed or launched, no accounts or deployments were created, and no benchmark was run.
- **Inferred** identifies analysis, trade-offs and proposals. **Unknown** identifies an unanswered question, including when the available sources cannot establish an answer.

## Pinned sources

All linked sources were read on **2026-12-17**, unless a link is explicitly marked as a coordination pointer. Dates in the table identify releases or snapshots. Source links use immutable commits or release tags wherever available. **Hosted** means the service at [stoat.chat][product]. **Packaged self-host** means the Compose revision below. Stoat's **server** in the product UI is a community inside an instance. An **instance** is a separately operated deployment.

| Component | Revision inspected | Licence and coverage |
| --- | --- | --- |
| Rust backend, formerly Revolt | Deployed by the pinned Compose recipe as [v0.16.5][b165], commit [`7eaa89a1a38b26e359cec3c77818ac6de36e2647`][b165c]. [v0.16.6][b166], commit [`f54341ae4d5b9b4414543a2cbdd55f26b4a26ffe`][b166c], was published on Dec 11. Hosted runtime revision unknown. | [AGPL v3 repository text][bl]. Delta, Bonfire and database crates declare AGPL-3.0-or-later. Models and permissions declare MIT. [Delta][deltal] · [Bonfire][bonfirel] · [Database][dblic] · [Models][modelslic] · [Permissions][perms] |
| Self-host deployment | Nov 22 snapshot [`b435b8e2201051dc4265e49be1534eb0db296ce9`][dc]. [Compose][compose] and [generator][gen] are the release recipe used here. | [AGPL v3 text][dl]. Image tags are recipe inputs. Registry digests and actual running images remain unverified. |
| SolidJS web/PWA | Dec 15 release [v0.19.0][w19] at [`b3fabdeda07a844dd8ee00abcd9f3301634b9cf0`][w19c]. Compose serves [`7e46da7`][wc], labelled v0.17.0-rc1 in the recipe. | [AGPL v3 text][wl]. The newer upstream tag and the bundled web image are distinct comparison targets. |
| Electron desktop | [v1.7.0][d17] at [`e1724ed37b2b7520cbcd4fe6dc3586e5cb1bfd27`][d17c]. Changelog entry Dec 11, release page Dec 15. | [AGPL v3 text][dkl]. Shell revision and served renderer revision are separate pins. |
| Native Android and multiplatform work | Source snapshot [`04c13613d02b6c9f3cf6070b07dea6f8adef660d`][ac], Gradle version name **2.0.3**. The [Play listing][play] shows a Dec 4 update, with no verified source-to-store build mapping. | [AGPL v3 repository metadata][al]. Kotlin/Compose, internal API library, native LiveKit dependency and opt-in shared iOS/desktop build targets. [Shared module][sharedandroid] |
| Separate native iOS repository | Source snapshot [`494726e7085f7f1f586f06406dc173f24b406465`][ic], Jun 14. [README][ios] documents early development. Its public [TestFlight invite][testflight] is closed to new testers at retrieval. [Public download instructions][iosdl] direct users to the Safari PWA. | [AGPL v3 text][il]. Available builds for existing testers, relation to the newer shared iOS target and supported voice paths are unknown. |
| Media dependencies | Stoat [LiveKit fork v1.9.14][lk] at [`e109863`][lkc] in Compose. Rust REST/control dependency [`livekit-api = 0.4.23`][cargo]. Upstream web tag pins [patched LiveKit JS 2.22.3][lock]. Android source pins [LiveKit 2.26.1 and LiveKit Compose 2.4.0][androiddeps]. | [Apache 2.0 for the SFU fork][lkl]. Audit each SDK, native module and image independently before reuse. |
| Conch published alpha | [`v0.1.0-alpha.32`][cr] (Dec 15), `b1084dd62eb6c313dce1e4c532741e3020c17473`. | [AGPL v3][cl]. [Release notes][cc] and [published platform status][cp]. |
| Conch source and plans | [`7fff976c6960b3e2b3bc42fa008912adf1012312`][cm] (Dec 17), [roadmap][road], issue and ADR references below. | Source/design rows do not imply publication. Alpha.33 is an acceptance target. [Sign-in epic][i2989] |

**Licence checkpoint.** AGPL v3 §§4–6 govern conveying covered copies, including notices, licence and applicable Corresponding Source terms. §13 requires a modified network-interactive version to prominently offer its remote users access to Corresponding Source without charge. MIT components have notice obligations of their own. The fork's Apache 2.0 §4 has separate notice, licence and changed-file requirements for redistribution. Scope, dependencies and any additional permissions need case-by-case review. Stoat's brand policy distinguishes the hosted platform from self-hosted software and restricts using its marks to promote independent instances. This report recommends independent implementation of behavior only. Code, artwork and UI assets were not copied. [Backend licence][bl] · [MIT SDK][sdk] · [SFU licence][lkl] · [Brand and self-hosting FAQ][faq] · [Desktop asset build notes][deskr]

## Executive summary

1. **Documented — two shared LiveKit architectures, different deployment footprints.** Stoat's Rust REST API authorizes joins, LiveKit handles media, and a Rust ingress daemon handles SFU callbacks. The stock stack includes separate data, cache, queue, object and service containers. Conch's Go/SQLite chat and MCP work without LiveKit, and its Rust voice helper owns native audio. [Stoat Compose][compose] · [Join route][join] · [Ingress][ing] · [Conch core ADR][c2] · [Native voice ADR][c6]
2. **Documented — release skew changes the answer.** Stoat web v0.19.0 and Desktop v1.7.0 announce PTT/voice keybinds. The self-host recipe still serves the v0.17.0-rc1 renderer and backend v0.16.5, while backend v0.16.6 has additional security fixes. A desktop shell update and a renderer/server update have different effects. [Web release][w19] · [Desktop release][d17] · [Compose][compose] · [Backend update][b166]
3. **Documented — distinguish accounts from instances.** Web v0.17.0 shipped multiple-account switching. Adding independently hosted origins to one switcher is a separate open PR. The self-host guide supports an instance's own web/PWA and the Electron launch flag, with a single-instance desktop shell. Stoat documents no federation. [Web v0.17.0][w17] · [Account PR][account] · [Cross-instance PR][multi] · [Operator guide][guide] · [Federation FAQ][faq]
4. **Documented — the July audio report closed after the reporter unmuted the viewer player.** A follow-up addressed fullscreen overlays. Current Windows, COSMIC, KDE and mobile reliability, and actual media ceilings, are unknown. [Audio report #1357][audioissue] · [Fullscreen issue #1136][fullissue] · [Fullscreen fix][fullpr] · [Pinned media state][rtc]
5. **Inferred — focus alpha.33 on safe, reliable transmission and kept sign-ins.** Use Stoat's portal permission and fullscreen-audio cases as acceptance inputs for work Conch already tracks. Keep the native helper and optional LiveKit, and use matched benchmarks to decide what warrants engineering time. [Linux capability record][clinux] · [Share-audio design][csa] · [Alpha.33 sign-in scope][i2989] · [Fluxer protocol][flux]

## Workstream 1 — Repository teardown and architecture

| Boundary | Stoat, documented at the pins | Conch, documented at the pins |
| --- | --- | --- |
| API and gateway | Rust workspace, Delta REST/OpenAPI and Bonfire WebSocket events as separate processes. Shared config, models, permissions and database crates. Clients discover the WebSocket endpoint from the API root, then authenticate the socket. [Workspace][cargo] · [Repository service map][backend] · [WebSocket guide][events] | Go `conchd` exposes REST and WS, embeds the browser UI and serves MCP over the same authority model. Wire schemas live in `pkg/schema` and TS bindings are generated. [Architecture ADR][c1] · [Core ADR][c2] · [Client ADR][c7] |
| Persistence and async work | MongoDB 8 stores application data. Valkey 9 under the `redis` service name provides Redis-compatible events/KV and backs SFU coordination. RabbitMQ 4 is the internal broker. Autumn file server uses S3-compatible storage (`pgsty/silo` in the `minio` service), January proxies metadata/images, Gifbox proxies GIF search, crond handles scheduled work and pushd delivers push. Caddy fronts the API, web and service routes. [Compose][compose] · [Caddy routes][caddy] · [Backend map][backend] | Embedded SQLite/WAL and FTS5. HTTP/WS/MCP and the core approval/audit path stay in one process. LiveKit, ntfy and Litestream are optional integrations. [Core ADR][c2] · [Roadmap P1–P2][road] · [Deployment guide][cdep] |
| Search and schemas | Channel search filters through channel permissions and the database query. No separate search container in the default recipe. Exact hosted search indexing, cross-community coverage and search capacity unknown. [Search handler][search] · [Compose][compose] | FTS5, threads, attachments and audience-checked channel access in the core. DM and channel authorization semantics are distinct. [Roadmap][road] · [DM ADR][c17] · [Release README][cp] |
| Identity and scope | Instance-local email/password registration with optional instance invite-only mode and optional mail configuration. User/session and bot tokens have distinct API headers. Communities and channels share the account space of a deployment and enforce application permissions. Independently operated deployments have their own data and identity boundaries. [Registration guide][guide] · [Token docs][auth] · [Compose][compose] · [FAQ][faq] · [Privacy supplement][privacy] | One community per current instance, origin-specific credentials, password and invite/guest flows, recovery and operator TOTP per policy. Draft multi-community design scopes tenant data and grants and proposes per-community storage/media controls within one trust domain. Deployment isolation remains relevant for separate operators. [Community ADR][c13] · [Guest ADR][c9] · [TOTP ADR][c12] · [Multi-community draft][ctenant] |
| Media control and transport | The join route checks voice availability, permissions and capacity, selects a node and returns the room endpoint/token. The web client uses LiveKit for media and passes a preferred node after racing reachable endpoints. LiveKit posts signed events to a separate ingress process. Caddy proxies signaling while WebRTC transport uses the SFU ports. [Join route][join] · [Voice state][sv] · [Ingress][ing] · [RTC client][rtc] · [Compose/generator][gen] | `conchd` issues scoped LiveKit grants and reconciles presence. Browser uses LiveKit JS, native Rust helper owns mic/playback/PTT, and Electron can use a separately granted video companion. Android native voice is a preview. [LiveKit ADR][c4] · [Native voice ADR][c6] · [Voice control][cv] · [Mobile ADR][c16] |
| Client implementation | SolidJS/TypeScript frontend and PWA. Electron supplies desktop integration through an isolated preload context. The Android repository has a Kotlin/Compose app and shared model, API, design and UI modules, with opt-in iOS device/simulator and desktop targets at the pinned revision. The separate iOS Xcode workspace and legacy Revite Preact PWA have their own repos. Source availability of a shared target does not establish its distribution. [Web README][webread] · [Desktop window][deskw] · [Android settings][androidsettings] · [Shared module][sharedandroid] · [iOS README][ios] · [Org inventory][org] | Embedded React/TypeScript/Vite browser UI, Electron shell and Go CLI/TUI. The planned canonical React frontend spans browser, desktop, Android and iOS. Preserve the native platform voice, credentials, notifications and lifecycle boundaries. [Client ADR][c7] · [Mobile ADR][c16] · [Shared frontend #3003][i3003] |
| Delivery and upkeep | Separate backend, web and desktop releases. Web emits static assets and Compose uses a separately pinned image. Desktop v1.7.0 pins Electron 44.6.0 and loads the configured web URL, with a single-instance lock. Electron Forge config and publishing are public. Main starts the updater library on non-Linux platforms. Play storefront and Android CI are public, with the release promotion and source-to-store mapping unknown. Signed-feed policy, rollout and rollback behavior across all desktop packages are unknown. [Backend release][b166] · [Web release][w19] · [Web CI][webci] · [Desktop manifest][deskp] · [Forge config][forge] · [Main][deskm] · [Window][deskw] · [Android CI][androidci] · [Play][play] | Published version-matched packages with checksums and attestations. Alpha.32 includes a Linux update notice and keeps version-matched desktop/server admission. Independent admission and authenticated staged desktop updates have their own tracks. [README][cp] · [Changelog][cc] · [Compatibility #2147][i2147] · [Updater ADR][c22] |

**Inferred — scaling trade-off.** Stoat's service boundaries offer separate scaling and failure domains for sockets, push, files and media. The default Compose file still puts the stack in one deployment with more images, secrets and data stores to coordinate. There is no measured per-instance cost or throughput comparison here. Conch Core optimizes the operator path around one binary and one database. For managed tenancy, compare failure domains, data restore and outbound bytes per subscribed stream before deciding placement. [Stoat Compose][compose] · [Conch core ADR][c2] · [Multi-community operations design][ctops]

## Workstream 2 — Voice, video and device reliability

### Join, devices and reconnect

**Documented.** The self-host generator configures one named LiveKit node, a public WSS route, Redis coordination, external IP discovery, TCP fallback on 7881, UDP 50000–50100 and an authenticated ingress webhook. Built-in TURN starts disabled. Stock self-host media therefore needs network reachability beyond the HTTPS route. The hosted SFU topology, TURN configuration, fleet version and region allocation are unknown. [Generator][gen] · [Caddy routes][caddy] · [Backend join][join] · [Hosted privacy supplement][privacy]

**Documented.** At v0.19.0 the web room construction takes a preferred input, output and camera device and settings for echo cancellation, automatic gain and noise suppression. It connects to the API-provided URL with a room token and discards stale joins when the active room changes. The October web v0.16.1 changelog credits the JS SDK upgrade to 2.22.3 with fixing a call drop on starting screen share. v0.16.2 separately updates Stoat's chat WebSocket handling. Neither entry gives an audio recovery distribution, safe-mute result or mobile lock result. The behavior after a network cut, server restart, device removal or suspend is **unknown** at the current pins. [RTC state][rtc] · [Voice fix][drop] · [WS fix][wsfix] · [Release notes][webreleases]

**Documented.** Web v0.19.0 supports PTT, push-to-mute, custom keys, and a default 200 ms PTT release delay in source. With Desktop v1.7.0 and a compatible renderer, the desktop PR wires four limited voice actions to a native hook, the Wayland GlobalShortcuts portal, or Electron fallback where applicable. The Wayland path depends on portal approval and app identity registration. Denial leaves the in-window keys usable in the paired web build. The author describes testing desktop builds on Windows, macOS, GNOME and KDE and checking portal restart/rebind, with specific caveats about packaged app identity and hook prebuilds. **Unknown:** COSMIC with native Wayland, packaged KDE across portal versions, mouse-button coverage and fail-closed release on lock/disconnect. The pinned Compose web predates the v0.19.0 PTT release, so eligibility requires checking the renderer, too. [Web PTT release][w19] · [Web PR][wptt] · [Desktop PR][dptt] · [RTC state][rtc] · [Packaged web pin][compose]

**Documented (Conch).** Linux native voice uses the Rust helper and PipeWire. The released preview has one recorded COSMIC global PTT acceptance through XWayland under its input setting. Physical packaged input-device testing, immersive fullscreen capture, KDE behavior and Windows hardware PTT need their own evidence. The Conch native route is designed to keep a single mic owner and avoid sending remote call audio back through screen-share sound. The Linux preview's per-app sound selection and known echo limitation are already documented. [Platform status][cp] · [Linux input and support][clinux] · [Helper ADR][c6] · [Linux share sound][csa] · [Windows report][cwin]

### Requested quality, encoded stream and audio

| Item | Documented source setting or behavior | Runtime evidence |
| --- | --- | --- |
| Camera | v0.19.0 requests LiveKit's 720p camera preset, which targets 30 fps and 1.7 Mb/s in the pinned upstream SDK. The share presets apply to a different track. [RTC state][rtc] · [LiveKit presets][lkpreset] | **Unknown:** negotiated device mode, sent and rendered ceilings on each platform. |
| Screen share | Both web refs expose 720p30, plus 1080p30 and a Source 5 fps text mode when the limit test passes. Low and high use SDK max-bitrate settings of 2 and 5 Mb/s. Source dimensions come from the API limit, which the generator sets to 1920×1080 for default and new-user limits when video is enabled. The SDK's original encoding preset has a 7 Mb/s maximum and its own frame-rate setting. The app sets the text capture request to 5 fps. [v0.19 RTC][rtc] · [Bundled RTC][rtcsh] · [Generator][gen] · [LiveKit presets][lkpreset] | **Unknown:** actual capture settings, encode/transmit/decode/render maxima and per-subscriber bitrate. Standard motion presets in those refs top out at 1080p30. A 4K60 capture fixture can still be used to measure downsampling and cost. |
| Codec and adaptation | Web passes default publish settings through LiveKit. Upstream JS 2.22.3 documents VP8 and simulcast defaults and codec-dependent SVC behavior. Screen-specific encodings are supplied in Stoat's capture flow. [RTC state][rtc] · [SDK lock][lock] · [SDK track options][lkpreset] | **Unknown:** actual negotiated codec, active simulcast/SVC layers, bandwidth adaptation curve, hardware encoder/GPU use and per-platform support. Record the actual track and layer in B7. |
| Capture and audio routing | Desktop PR #207 describes an Electron picker bridge for Windows/X11, with the Wayland picker path separate. The later paired PRs add a Linux PipeWire virtual microphone for stream audio. The web RTC path calls LiveKit screen-share capture, independently inspects the screen-audio publication and can unpublish it on permission/selection or share end. [Picker PR][picker] · [Desktop virtual mic][vmic] · [Web virtual mic][wvmic] · [RTC state][rtc] | **Unknown:** native loopback and system/window/tab audio availability per OS/package, per-app isolation, echo and cleanup on lock or route changes. Check each separately from mic audio. |
| Conch interaction target | Alpha.32 documents 720p/1080p/Source up to 4K and 15/30/60 fps choices, browser-only Auto, sent/received quality as distinct UI values, and a Linux lowering-quality continuity fix. [Conch readme][cp] · [Changelog][cc] | **Unknown in this study:** actual quality or comparative hardware use. Compare a common 720p30 or 1080p30 cell first, then each product's available higher settings separately. |

**Documented (reporter/maintainer) — issue #1357 resolution.** In July, Windows browser/PWA and Desktop 1.4.2 against self-host backend v0.13.8, renderer `746bee5` and LiveKit v1.9.13 produced video with apparently silent audio. The maintainer identified viewer-default mute. The reporter confirmed sound worked after unmuting outside fullscreen, and the report was closed as completed on July 20. The fullscreen menu was tracked in #1136. Merged PR #1770 changed fullscreen overlay stacking and exits fullscreen for the capture picker, with a maintainer-side description of the checks and a v0.17.0 release entry. This is evidence for an audible track after a viewer action on the reported build and for a subsequent UI fix. **Unknown:** current default mute, full platform routing and current fullscreen playback in the pinned hosted and self-host combinations. In B7 capture publisher track state, receiver subscription and local playback/mute separately. [Issue #1357 and closure][audioissue] · [Issue #1136][fullissue] · [Overlay PR][fullpr] · [v0.17.0 notes][w17]

The Linux/X11 audio-handler crash in Desktop #239 was a separate report, closed with PR #241. The self-host documentation also describes oversized video causing disconnects and distinguishes the configured width/height limit from capture quality. Keep the old request for configurable resolution, FPS and bitrate as historical context. In a later run, isolate receiver mute, capture setup, policy rejection and a transport drop as distinct failures. [Linux crash and closure][desktopaudio] · [Operator notes][opr] · [Quality request #1318][qualissue] · [Pinned RTC state][rtc]

## Workstream 3 — Product and distribution matrix

Stoat and Conch-current cells are **documented** at the stated pins unless marked **unknown**. Conch-planned means a tracked issue, release target or design, with the cited status governing availability.

| Workflow | Stoat hosted / independently hosted | Conch current, alpha.32 | Conch planned or in progress |
| --- | --- | --- | --- |
| First join and community navigation | Hosted account plus invitation or Discover. Web v0.16.0 documents redesigned login, server folders and server/bot discovery. v0.19.0 adds invite expiry and max uses to the UI. Self-host has its own registration and optional invite-only gate. [Web releases][webreleases] · [v0.19][w19] · [Self-host guide][guide] | Open server invite in a browser, password accounts and optional guest onboarding. One community per instance, desktop saved-server rail. [README][cp] · [Guest ADR][c9] · [Community ADR][c13] | Polish entry and navigation under [#1491][i1491]. Multi-community is the [#3017 draft][i3017]. |
| Roles, visibility and moderation | Server roles and channel permission checks, timeouts, hosted in-app reporting and platform rules. Latest web release includes view-as-role and role-hierarchy work. Independently hosted instances own their policy enforcement. [Permissions crate][perms] · [Web releases][webreleases] · [Guidelines][rules] · [Terms supplement][terms] | Operator/member policies, explicit channel/net/whisper audiences, audit and scoped agent authority. [README][cp] · [Permissions ADR][c14] · [Moderation design][cmod] | Continue [#2265][i2265] for permission previews and governed voice grants, [#1840][i1840] for timed moderation and [#1841][i1841] for reports. |
| Chat, DMs, files and search | Channel and DM/group participation, uploaded attachments, channel message search, replies/pins and emoji. Hosted release announces video and screen sharing in channel voice, DMs and group DMs. **Unknown:** durable thread semantics comparable to Conch, cross-instance import/export, and general search across all conversations. [Official launch][launch] · [Web release history][webreleases] · [Android listing][play] · [Message search][search] | Channels, threads, reactions, files and search, with same-instance 1:1 DMs and calls. Message audience checks also apply to net/whisper traffic. [README][cp] · [DM ADR][c17] | Group exploration [#1501][i1501] and polish [#1491][i1491]. Consume the pin, typing, link and unread issues tracked from [#1821][i1821]. |
| Mic/camera/screen share | Web and desktop paired paths above. Android native source and Play notes show voice, with per-person volume in the listing. Platform-specific send/receive camera and share coverage, headset/device handover and mobile background safety are **unknown**. [Launch][launch] · [Desktop release][d17] · [Android dependencies][androiddeps] · [Play][play] | Released browser voice/camera/sharing subject to permission and device, native desktop previews, Windows share watching, Android channel voice and camera APK preview. [README][cp] · [Camera ADR][c15] | Physical validation and existing call-workspace/quality tracks [#922][i922], [#1498][i1498], [#1614][i1614] and [#1603][i1603]. |
| Notifications, accessibility and background | PWA service worker push, push daemon, muted channel badge fix and initial accessibility settings are documented. Android store notes advertise two-pane tablet/foldable layouts. **Unknown:** cross-account notification isolation, browser/OS push permission combinations, background audio, lock/suspend recovery, battery and screen-reader task completion. [PWA PR][push] · [Compose][compose] · [Web releases][webreleases] · [Play][play] | DM alerts and channel notification levels/mute, optional browser push and Android preview paths. On phone browser, backgrounding enforces mute. [README][cp] · [Changelog][cc] · [Mobile notifications][cmobn] | Origin-aware inactive badges [#2727][i2727], mobile push and store readiness [#1116][i1116], [#1117][i1117], [#2755][i2755]. |
| Accounts, persistence and MFA | Multiple accounts in web v0.17.0 and later. Cross-origin multi-instance UI is still an open proposal. Self-host guide describes the one-origin launch flag and browser/PWA path. Web release history shows TOTP. Android has a public TOTP issue with its own build context. Passkeys, self-host TOTP support by build and ten-origin persistence/recovery are **unknown**. [Account PR][account] · [Open PR][multi] · [Operator guide][guide] · [Web releases][webreleases] · [Android TOTP issue][atotp] | Desktop saved servers and operator TOTP/recovery policies. Kept operator sign-ins require step-up for sensitive actions. Single-origin browser sign-in applies at each address. [README][cp] · [Changelog][cc] · [TOTP ADR][c12] | [#2257][i2257], [#2989][i2989], browser [#2888][i2888], Android Keystore [#2857][i2857] and compatibility [#2147][i2147]. |
| Distribution | Windows EXE/Store, macOS Intel and Apple Silicon with Gatekeeper troubleshooting documented, Linux AppImage/Flatpak in download guide, browser/PWA. Play Android early access (Android 8+ in official guide). Native iOS is an early source/TestFlight track, with Safari Add to Home Screen being the public route. Native Android/iOS support for independent instances is **unknown** at the store/preview pins. [Downloads][download] · [iOS download][iosdl] · [Android repo][ar] · [iOS repo][ios] · [Self-host guide][guide] | Browser released. Linux .deb and unsigned Windows installer previews, signed Android APK preview with browser for chat, macOS CI validation and iOS simulator CI/planned. [Platforms][cp] | Signed updater [#2895][i2895], Play [#2755][i2755], shared React [#3003][i3003] and native iOS [#3011][i3011]. |
| Bots, agents and integrations | Bot creation, token authentication, REST/OpenAPI and WS events. v0.16.0 documents bot discovery and public-bot toggle. **Unknown:** a Stoat-specific MCP endpoint, approval/audit contract for agents, agent voice authority, content translation or a first-party RPG integration. [Auth][auth] · [Events][events] · [Web releases][webreleases] · [Backend][backend] | MCP agents with explicit membership, scoped capabilities, approval requests, decision and audit. Text nets and whispers. [README][cp] · [Architecture ADR][c1] · [Nets ADR][c5] | Visible, granted native AI voice participation through [Permissions V2][cpv2], layered/tactical voice nets on [roadmap][road], consent-gated optional translation under [ADR-021][c21] and server chatbots under [ADR-023][c23]. Tabletop character tokens are a separate design concern. Shipped RPG integration is unknown. [Avatar design][avatars] |
| Identity boundaries and privacy | No federation according to the FAQ. Separate operators control self-host storage/policy. The hosted privacy supplement documents storage of messages, attachments and reactions and lists its service providers. **Unknown:** deployed media E2EE, media-content retention and audited isolation guarantees. [FAQ][faq] · [Privacy supplement][privacy] | Independent credentials and operator trust. README explicitly says no E2EE. [README][cp] · [Guest ADR][c9] | Draft tenant-scoped identities, scoped restore and media separation [#3017][i3017] / [ADR draft][ctenant]. OIDC on the [roadmap][road]. |

**Prior UX evidence.** [#1821][i1821] already turned the earlier Stoat study into [#1491][i1491] children for unread markers, typing, notifications, profile, links, blocking, PiP and moderation, and reconciled DMs and PWA/push with existing work. Preserve its priority/evidence and use the newly documented invite controls, audio playback failure mode and release skew as inputs to those tracks and the benchmark. **Inferred:** opening another broad Stoat UX or appearance epic would duplicate work. [Prior audit issue][i1821] · [Polish epic][i1491] · [v0.19 release][w19] · [Issue #1357][audioissue]

## Workstream 4 — Self-hosting, operations and economics

| Operator question | Documented Stoat baseline | Inferred implication for Conch |
| --- | --- | --- |
| Install and resource floor | Docker Engine/Compose, DNS and HTTPS, generated config/secrets, domain and media port setup, and initial S3 bucket creation. Official starting recommendation is **2 vCPU and 2 GB RAM**. The guide describes a provider test environment and a VPS referral offer. This is deployment advice, with measured load capacity unknown. [Operator README][opr] · [Compose][compose] · [Generator][gen] | Compare the full vendor stack and a fully loaded Conch media installation. Measure chat-only Conch as a separate deployment mode. Use the number of manual steps, time-to-first-message and data restore burden as product evidence. [Conch deploy][cdep] · [Core ADR][c2] |
| Local accounts and external services | Locally operated registration and instance invite-only mode. Configuration presents email verification, CAPTCHA and native push integrations as operator choices. APNs/FCM setup needs the appropriate Apple/Google credentials. Gifbox/Tenor setup has a separate service/key path. [Operator README][opr] · [Guides][guide] | A binary-first onboarding path is a meaningful distinction for small operators. Document which features depend on external push or media, and validate usable failure states where those services are absent. [Conch deployment][cdep] · [Mobile notification design][cmobn] |
| Backups and rollback | Compose bind-mounts MongoDB, RabbitMQ, object store and Caddy state. The README explicitly says to preserve the encryption-bearing secrets file. Upgrade follows repository changes, migration notices, image pull and Compose restart. The notices include voice configuration, secrets migration and a MinIO-to-Silo backup reminder. A prescribed end-to-end coordinated restore/rollback guarantee is **unknown**. [Compose][compose] · [Upgrade and notices][opr] · [Config generator][gen] | Benchmark a consistent data and config restore in an isolated fixture before upgrades. For Stoat, capture database, objects, relevant queue/TLS state, versioned deployment configuration and keys together. For Conch, follow the documented SQLite and file backup/rollback procedure. Measure time to read an old attachment, restart voice and recover a prior session. [Conch deploy][cdep] |
| Hosted service and governance | Revolt Platforms Ltd operates the hosted service. Its policy names Hetzner and Ionos for compute, Backblaze for media storage, Scaleway for transactional email and hCaptcha for abuse prevention, and allows region changes for real-time media. The developer FAQ states donation funding, reports that donations cover monthly operations and discusses potential pass-through pricing for storage or bandwidth. The self-host README advertises a separate VPS referral partnership. Current fleet layout, autoscaling policy and tested throughput remain unknown. [Imprint][imprint] · [Funding FAQ][faq] · [Contributing/donations][donate] · [Self-host README][opr] · [Status][status] · [Privacy supplement][privacy] | Cloud pricing should be based on measured storage, egress, regional redundancy, moderation and operational cost. Donations and operator resource guidance cannot establish Cloud unit economics. |
| Hosted limits and adoption | Product-specific upload, quota and voice limits may depend on configuration. The pinned web code consumes API video limits, and the self-host generator sets its own values. Confirmed hosted thresholds, paid tier/price schedule, quota enforcement, capacity per cluster, per-user and per-minute cost, revenue, retention, MAU and adoption are **unknown** here. No audience size is reported. [RTC configuration][rtc] · [Self-host generator][gen] · [Funding FAQ][faq] | Track bytes per attached GiB and per subscribed streaming minute, per-instance idle memory, tenant-level cost attribution and recoverability before pricing a managed service. |
| Trust and switching | Hosted terms and policy cover the hosted operator. Independently operated instances have independent accounts/data, and the project documents no federation. Same UI conventions can transfer, but account/session portability, history migration, contact graph export and proportional adoption friction remain **unknown**. [Terms supplement][terms] · [Privacy supplement][privacy] · [Federation FAQ][faq] · [Cross-instance PR][multi] | **Inferred:** rebuilding friend groups, invites, moderation and mobile distribution is likely to cost more user effort than installing a second desktop app. Start with a whole small group that wants its own operator boundary. |

**Security practices.** **Documented:** Stoat has a private vulnerability reporting policy, published advisories and release backports. The pinned self-host recipe's backend is still v0.16.5, while v0.16.6 lists December security fixes. Determine exact advisory applicability per image and target before selecting a network exposure or publishing a support claim. At this pin, generated LiveKit and file-encryption secrets and internal service credentials are distinct from browser tokens. Deployments should keep internal data services private as the operator guide directs. Hosted voice/video processing and storage are governed by the hosted privacy terms. End-to-end media encryption, full audit results, incident response service levels and external penetration-test coverage are **unknown**. [Reporting policy][security] · [Advisory list][advisories] · [v0.16.6][b166] · [Compose][compose] · [Config generator][gen] · [Operator README][opr] · [Privacy supplement][privacy]

### SWOT

The judgments apply to Stoat as a competitor for small groups that can choose a host.

| | Assessment |
| --- | --- |
| Strengths | **Inferred:** familiar multi-community navigation, group DMs, productized Android distribution, hosted sign-up and documented self-host option make it easier to introduce to an existing chat group. Linux portal integration and separate rendering/capture controls are concrete references. [Web releases][webreleases] · [Official launch][launch] · [Downloads][download] · [Desktop PTT PR][dptt] |
| Weaknesses | **Inferred:** backend/renderer/shell release skew, multi-service operations and the single-origin desktop launch path add work for an independent operator. Native iOS public distribution is still a web install path. [Compose][compose] · [Cross-instance PR][multi] · [Client guide][guide] · [iOS download][iosdl] |
| Opportunities | **Inferred:** for Conch, make reliable native PTT and screen sound, retained profiles and understandable invite/audience controls the reasons to stay. Test whether a bundled single-binary path lowers operator work. [Linux preview][clinux] · [Sign-in epic][i2989] · [Permissions epic][i2265] · [Core ADR][c2] |
| Threats | **Inferred:** ongoing releases can close PTT, account and mobile usability differences faster than a long platform migration. Discord's mature distribution and paid Nitro benefits compete for groups that prioritize convenience and existing social connections. [Stoat desktop releases][d17] · [Cross-instance PR][multi] · [Discord Nitro][discord] |

## Ranked opportunities

**Inferred.** Rank 1 is highest. Impact is user benefit, effort is relative implementation or acceptance cost, risk covers live audio, security or rollback, and urgency indicates the suggested horizon. Each row is an acceptance refinement, sequencing choice or experiment under existing work.

| Rank | Action and measurable result | Impact | Effort | Risk | Urgency | Existing dependency and evidence |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | Make packaged global PTT a physical alpha.33 acceptance check on COSMIC and KDE Wayland. Run bound keyboard and mouse keys with an unfocused game, denial and portal restart. Capture 20/20 safe releases per supported path. | High | Medium | High | Now | [#922][i922], [#1603][i1603], [#2632][i2632]. Stoat's approval/fallback cases are useful test inputs. [Desktop PTT PR][dptt] |
| 2 | Prove native share audio carries the selected app and does not loop the call back. Inject separately tagged game and remote speech tones, change devices, switch route and stop/lock mid-share. | High | Medium | High | Now | [#1999][i1999], [#2557][i2557], [#922][i922]. Put results beside the existing L-S6 check. [Conch audio design][csa] · [Stoat virtual mic][vmic] |
| 3 | Gate alpha.33 kept sign-in on ten independent profiles with mixed MFA policy, locked keyring, one offline origin, restart and upgrade. Require no credential crossover or unnecessary sign-in. Keep step-up in the matrix. | High | Medium | High | Now | [#2257][i2257], [#2989][i2989], [#2888][i2888]. [Conch TOTP ADR][c12] · [Stoat account scope][account] |
| 4 | Exercise join/rejoin and recovery together with PTT. Cut signaling and media separately, reset SFU and remove a device. Record p95 audio return and verify the mic stays safe until a fresh deliberate transition. | High | Medium | High | Now | [#922][i922], [#1603][i1603] and the [voice control contract][cv]. Stoat's share-triggered call drop supplies a regression scenario. [SDK update][drop] |
| 5 | Verify stream playback end-to-end in tile, focused and fullscreen views. Show received quality, unsubscribed and muted states distinctly, and make unmute reachable by keyboard/touch. Compare high-to-low and low-to-high transitions. | High | Low–medium | Medium | Now | [#1498][i1498], [#1614][i1614]. Extend acceptance for shipped received-quality work. [Conch changelog][cc] · [Stoat #1357][audioissue] · [Fullscreen PR][fullpr] |
| 6 | Validate Android lock, background, reconnect, notification deep link and headset use on physical devices before claiming store-grade voice. Keep browser/PWA continuity as a separate cell and preserve explicit transmit. | High | High | High | Near | [#2755][i2755], [#2857][i2857], [#1116][i1116], [#1117][i1117]. [Conch mobile ADR][c16] · [Stoat Play listing][play] |
| 7 | Ship and verify origin-scoped inactive-server badges where the credential class permits it. Generate overlapping display names and mentions simultaneously, and check dedupe, correct click routing and logout cleanup. | High | Medium | High | Near | [#2727][i2727], [#2257][i2257], [#2989][i2989]. [Conch TOTP ADR][c12] · [Stoat multi-instance proposal][multi] |
| 8 | Advance protocol negotiation so saved profiles can run mixed server releases. Require a useful unsupported-version state and proof that voice-grant changes cannot cross the compatibility boundary. | High | High | High | Near | [#2147][i2147], [#2331][i2331]. [Stoat upstream release][w19] · [Stoat self-host pin][compose] · [Conch changelog][cc] |
| 9 | Finish authenticated desktop updating. Run signed-download, interrupted-fetch, failed-install recovery and stable fallback cases on each offered package before making rollout claims. | High | High | High | Near | [#2895][i2895], [#2147][i2147]. [Update ADR][c22] · [Stoat desktop main][deskm] |
| 10 | Add an invite-to-first-message operator walkthrough to existing UX acceptance. Include expired/max-use invites, restricted channel access, unread jump and audible viewer controls using the existing audit findings. | Medium | Low | Low | Near | [#1821][i1821], [#1491][i1491]. [Earlier audit][i1821] · [Stoat v0.19][w19] |
| 11 | Advance role preview and moderation under Permissions V2. Exercise owner, moderator, member and agent against a private channel and review decision/audience authority in text and voice. | High | High | High | Medium | [#2265][i2265], [#1840][i1840], [#1841][i1841]. [Stoat view-as-role release][w19] · [Conch design][cpv2] |
| 12 | Use the shared React work to keep channel, chat and call UI consistent while keeping native media and lifecycle adapters. Require equivalent keyboard, touch and screen-reader paths before iOS distribution. | Medium–high | High | Medium | Medium | [#3003][i3003] before [#3011][i3011], with Android acceptance [#2755][i2755]. [Client ADR][c7] · [Stoat platform distribution][download] |
| 13 | Measure one instance with multiple communities against separate tenant instances for restore time, cold RSS, media room scoping, worker placement and egress attribution. Keep cross-tenant identity and actor revocation in the invariants. | High | High | High | Later | [#3017][i3017] and Cloud coordination pointers [#54][cloud54], [#55][cloud55], [#57][cloud57], [#78][cloud78], [#79][cloud79]. [Multi-community operations draft][ctops] · [Stoat Compose][compose] |
| 14 | Demonstrate governed opt-in agents with scoped text, visible identity and approval/audit. Gate native agent voice on the same permission and safe-mic evidence, and keep translation advisory/consent policy tied to the operator's selected provider. | High | High | High | Later | [#2265][i2265] and [Agent design][cpv2], [Translation ADR][c21], [Chatbots ADR][c23]. Stoat's [bot API][auth] is the comparison baseline. |
| 15 | Measure operator time, recoverability and cost before deciding Cloud product tiers. Reuse B1–B7 results for chat-only, full voice and high-egress cohorts and present explicit storage/egress assumptions for any proposal. | Medium–high | Medium | Medium | Later | [#3016 synthesis][i3016], [#1817][i1817], [#3017][i3017] and Cloud placement pointers [#54][cloud54], [#78][cloud78]. [Funding FAQ][faq] · [Core ADR][c2] |

**Roadmap recommendation.** Short term, use ranks 1–5 as alpha.33 acceptance and start the Android and notification rows in their current tracks. Medium term, schedule mixed-version admission before cross-release desktop auto-updates and keep the canonical React clients behind existing native lifecycle gates. Long term, use measurements and the multi-community threat model to decide between tenant placement options, then validate governed agents, layered voice nets and optional translation by use case. Gaming and tabletop groups are useful test cohorts because they exercise background PTT, shared screens and restricted audiences in one session. [Sign-in #2989][i2989] · [Compatibility #2147][i2147] · [Updates #2895][i2895] · [Shared UI #3003][i3003] · [Multi-community design][ctenant] · [Roadmap][road]

**Backlog and Cloud coordination.** No new child issue is proposed. The identified Conch gaps map to open work, existing acceptance, or shipped fixes with additional checks. Use [#3013][i3013], [#3014][i3014] and [#3015][i3015] as protocol peers and [#3016][i3016] for cross-competitor summaries. The Cloud issue numbers and scopes are coordination pointers supplied in #2140: Kubernetes, global communications, unified client, multi-tenant workers and community actors respectively. Their live contents/status were unavailable from public pages during this review. [#2140][i2140] · [#1821][i1821] · [#1491][i1491]

**Positioning.** Choose Conch when a small group wants an operator-controlled chat and voice service, explicit audiences for squads or private groups, and agents that need scoped permissions and human approval. Stoat is a better fit for a group that wants a familiar hosted community experience with Play distribution and a self-host option. Discord is a sensible fit when the group primarily needs its existing social graph and turnkey consumer distribution. Conch's strongest case depends on reliable PTT and screen sound, portable operator-owned backups and kept sign-ins that survive real updates. Those priorities have more value than parity for its own sake. [Conch README][cp] · [Stoat downloads][download] · [Stoat self-host guide][opr] · [Discord product][discord] · [Alpha.33 sign-in scope][i2989]

## Not run, blocked and owner decisions

- **Not run:** every case in Appendix A. Hosted service sign-in, deployment, mobile installation, raw performance data and device validation are outside this desk-research run.
- **Owner decision:** approve a later isolated run with the exact image/artifact manifest, physical COSMIC and KDE systems, opt-in test devices and a cost limit. Run B1/B9/B10 for cross-study control, then B5–B8/B12 for the reliability decision. Keep the staged upstream Stoat pair separate from the stock deployment recipe and from hosted UX.
- **Owner decision:** choose the alpha.33 support claims that require physical acceptance, and designate separate Cloud owners for placement, per-tenant recovery and cost. Keep any software reuse under the licence/security approval in [Pinned sources](#pinned-sources). [Conch charter][c0] · [Cloud coordination in #2140][i2140] · [Shared synthesis][i3016]

## Appendix A — Benchmark procedure

**Status: planned, nothing run.** Match [Fluxer Appendix A][flux] and the shared comparators [#3014][i3014] and [#3015][i3015]. The steps below are an experimental specification, with quality settings proposed for a controlled comparison.

### Rules and manifests

1. Provision equivalent disposable Linux server guests with **2 vCPU, 4 GB RAM**, equal storage type/capacity, kernel, Docker/Compose version where used, virtualization and CPU placement. Run competitors sequentially or on isolated equivalent allocations, with the same background services and egress accounting. Restore the same clean OS snapshot per cold-start repetition. Run only against lab origins with synthetic data and a trusted lab TLS setup, following each product's install path.
2. Compare three installation modes. **Full default:** stock Stoat stack with video enabled, versus Conch with its documented LiveKit setup. **Chat only:** Conch Core without LiveKit, and Stoat with video/voice disabled via supported configuration. Stop optional Stoat media services only if documented safe for the pinned recipe, otherwise retain and account for them. **Release/patch lane:** snapshot an explicitly pinned v0.16.6 backend plus compatible upstream web v0.19.0 if the compatibility smoke passes. Measure/label any extra overhead and all config differences. Use secure isolation for the historical Compose pin. Hosted checks, if separately approved, are manual UX checks with no stock-deployment measurements and no load or fault injection.
3. Pin tags, Git SHAs, image digests, package hashes, effective configs with secrets removed, protocol/features and OS/browser/Electron/portal/PipeWire/driver versions. Start from [Conch alpha.32][cr], with the [`v1.13.7` media image pinned by digest][cpublish], [Stoat exact Compose][compose] and the [artifact list](#pinned-sources). Use the [Fluxer fixture scripts][fluxprovision] and [manifest][fixtures] as templates for schedules, result schema and comparison. Adapt authentication/message calls to each documented public API. Treat missing spec-compatible capability as unavailable for that cell. Log relevant installed versions from About/API/health when actually run, including the renderer origin for Electron.
4. Use one RTX 4090 Linux workstation for the main B7 encode comparison, with matched driver and compositor settings. Pin browser build and use its software or hardware flags identically where implemented. Separately label native client, Chromium tab, installed PWA, COSMIC Wayland, KDE Plasma Wayland, XWayland fallback, Windows and physical Android/iOS. Record portal backend/version, permission choices and audio route. Browser/desktop hardware configurations and native mobiles are separate rows. Simulators/emulators are functional-only unless measuring the emulator itself.
5. Use fixtures with fixed seed and manifest hashes: 50 synthetic accounts, same channel/DM/member shape, preseed 1,000 messages in each of ten channels, a 1 MiB inert attachment and deterministic mention targets. Reuse the Fluxer 10 messages/s payload schedule and 15 minute load phase. For calls use the same 48 kHz speech-like source with deterministic tagged timing pulses and distinct mic/share/remote playback markers. For screen share use 60 s of 1080p60 and 4K60 game-like motion with embedded frame number, timestamp, a text region and separate audio marker. Run common 720p30 and 1080p30 operating points at matched bitrate when configurable. Record achieved bitrate where knobs differ. Run 1080p60/4K60 as separate capability cells. Do not treat their preset labels as evidence of output.
6. Pin clean network plus (a) 50 ms added RTT, (b) 1% loss and (c) 3% loss with 30 ms jitter, using shape on both directions on a dedicated lab interface. Document one-way effects, distribution, seed if supported, MTU and bottleneck rate, verify impairment with probes, and reset rules between cases. Add a five-second full cut, forced supported relay/UDP-blocked variant if configured, and a separately scheduled SFU/backend restart. Record selected ICE candidate type, transport and RTT so a relay path never silently shares a comparison cell with direct UDP.
7. Run five repetitions per condition in a recorded alternating order. Allow two minutes settle before each ten-minute idle window. Reset the database and files to the starting fixture between comparable load trials, record warm/cold cache explicitly and sample CPU, memory, disk and network at 1 Hz. Report individual results, median and p95 over suitable per-event samples, count and range for small trial counts and exact failure counts. Enter **unsupported**, **blocked**, **not run** or **error** rather than using a zero for a missing datapoint. Keep retried and aborted trials visible.

### Cases

| ID | Question and workload | Metrics and acceptance for the future run | State |
| --- | --- | --- | --- |
| B1 | Boot from a pre-pulled, clean baseline five times. Poll app/API readiness, then sign in and round-trip one message. Repeat after enabling voice and optional search components where the product exposes that deployment mode. | Time from service start to readiness and first delivery. Separately time initial pull/install. Sample per-process RSS/PSS, aggregate cgroup memory and CPU core-seconds during settle and 10 min idle. Show app plus required dependencies, including sidecars. | Not run |
| B2 | 50 clients maintain WS connections while sending 10 messages/s for 15 min. Timestamp each sender request and first subscriber event using one monotonic measurement clock or calibrated offsets. Repeat with a disjoint no-access subscriber. | Delivered count, errors/timeouts, p50/p95 end-to-end, CPU/RSS/IO/OOM, per-service breakdown. Shared clean target p95 <250 ms, zero wrong-recipient events. Record a bounded load staircase separately to find first failure or SLA breach. | Not run |
| B3 | Account for B2 and B5 deltas after a fixed flush window. Include B7 media egress at one and five subscribers if supported. | Database/blob/queue/total bytes, logical fixture bytes, egress per hour/per stream subscriber and peak IO. Use interface counters plus service cgroups. Distinguish images, caches and mutable data. Report encrypted overhead, packet retransmits and deduplicated content separately if measurable. | Not run |
| B4 | Restart with active sessions, then upgrade from the immediately prior supported release to the pinned target and test restore/rollback from a copied consistent snapshot. Check each product's own instructions and backup boundaries. | Last successful operation to first successful API/WS/chat/media health, recovered sessions, message/file digest equality, no data loss and correct permissions. Record migration steps, operation time, manual input and any rollback/restore incompatibility. | Not run |
| B5 | Join 10 then 25 speakers with synthetic audio and an independent receiver. Match Opus mode, sample rate, channels and bitrate where possible. Run one-talker and simultaneous speech cases. | Join success and latency, CPU/RSS and bytes at server and client, packet loss, jitter/jitter-buffer delay, RTT and separate end-to-end audio delay. Measure one-way pulse injection to receiver output against a shared hardware clock or calibrated timebase. Record p50/p95, device buffering and calibration error. WebRTC RTT is transport telemetry. | Not run |
| B6 | During an active call run a five-second media cut, signaling cut, SFU restart and backend restart as separate trials. Start some with PTT held. Switch output/headset and restore Wi-Fi in the mobile lane. | Time to renewed authorization and first audible bidirectional packet/pulse, drops/duplicate tracks, roster convergence, publisher and UI mute state, explicit rejoin requirement. Any unintended mic transmission fails the safety check. | Not run |
| B7 | Use the shared clips and common operating points above. Test display/window/tab where available, a simultaneous microphone and distinct stream audio, and a quality change during play. View in normal, focused and fullscreen modes. Try software, supported VA-API and NVENC paths individually where exposed. | Record requested size/fps/bitrate, capture settings, encoded and sent frame/byte deltas, negotiated codec and layer, receiver frames/bytes/decoded size and rendered frame timing. Measure visible end-to-end latency with a shared clock/frame marker or high-speed reference capture. Log CPU/GPU encoder/decoder engines, memory, dropped frames and receiver mute/subscription. Check for remote-call feedback and video/audio path mismatch. | Not run |
| B8 | Physical COSMIC and KDE Wayland with native app. Run 20 keyboard and 20 mouse presses per supported route with another app/game focused. Repeat while rebinding, denying/restarting portal, changing audio route, lock/suspend and focus loss. Test XWayland separately. | Press-to-first-audible transmit p50/p95 and release-to-silence. The shared start gate is ≤150 ms in all 20 attempts per supported key path. Record configured release delay and compare at 0 ms where supported, otherwise enforce the recorded delay plus a predeclared 150 ms tolerance. After leave, disconnect, lock or focus/backend loss where safety requires mute, verify no stuck or unsolicited transmission, no ghost share or audio routing leak. | Not run |
| B9 | Ten independent origins per product, unique accounts/tokens and a duplicate display name across origins. Compare stock default clients and supported workarounds separately. Switch through all ten, exit/relaunch, reboot, upgrade, revoke one credential, and make one origin unavailable. Send simultaneous mentions from active/inactive accounts and test logout/re-auth. | Time to restore and median/p95 switch-to-readable state, time/number of sign-ins and MFA prompts, notification count, origin, tap destination, dedupe and delivery delay. Pass when all valid profiles restore and each eligible mention routes once, with zero cross-origin/session leakage. Stoat ten-origin in-app switching has no documented released path. Record eligibility and time a separate browser-profile/PWA workaround if run. Same-origin multi-account switching is a different case. | Not run |
| B10 | Lock/unavailable keyring at start and mid-session, restore service, relaunch, and retest update/reboot. Repeat with valid, revoked and expired test sessions, retaining the origin mix from B9. | Credentials preserved during transient loss, correctly rejected when revoked or expired, re-auth count, recovery time and absence of fallback to insecure storage. Apply only if platform/client uses the relevant keyring path. Match the Fluxer/Conch outage fixture. | Not run |
| B11 | Cold desktop/PWA/browser starts and ten-profile channel/account navigation on the same workstation. Window switching and pending notifications enabled for the supported cell. | Startup to first paint and actionable UI, input-to-paint p50/p95, steady idle CPU/RSS/PSS at ten minutes, renderer and background process breakdown, setup/update prompts. Separate single-origin or workaround results from native ten-profile cells. | Not run |
| B12 | Physical Android with and without Google services where installable, plus physical iOS Safari PWA and native preview only if obtainable and approved. Run foreground call, screen off/lock, 30 min background, Bluetooth/wired route change, Wi-Fi handoff and reconnect, with a matched no-call battery baseline. | Idle and active background battery %/h and available OS energy counters, wakes, notification delay/dedup and correct origin, time to audio recovery, and track/permission state after lock. Any unsolicited transmit fails. Keep emulator/CI evidence in a separately labelled functional run. | Not run |

### Instrumentation, review and cleanup

- **Resource and media sampling.** Use `pidstat`, `iostat`, `smem` or cgroup memory and CPU counters, interface/`nftables` accounting, `tc netem`, LiveKit diagnostics, client RTC stats and platform GPU counters. On Android use OS battery counters and `adb dumpsys batterystats` where available. Sample outbound/inbound RTC RTP byte and frame counters, selected candidate pair and jitter buffers. Where supported use `requestVideoFrameCallback` or independently filmed display timing for B7, and note non-availability per platform. Convert bytes to bitrate with counter deltas over elapsed seconds. Report cgroup aggregate memory beside per-process RSS to avoid double-counting shared pages. [Fluxer procedure and tools][flux] · [WebRTC stats fields][stats]
- **Reproducibility record.** One row per case/repetition/condition with product, client type and pin, backend and SFU pin, abstract OS/device class, fixture hash, shaping profile, timestamps, units, sample counts, outcome, compatibility status and reasons for omissions. Include paired results, uncertainty/calibration, and the four quality checkpoints (capture, encoded/sent, received/decoded, rendered). Save sanitized CSV/JSONL and effective configuration only after a real approved run, using [Fluxer's result layout][fixtures]. Do not publish origins, credentials, names, ICE addresses, raw personal audio, device identifiers or deployment metadata that can identify an operator.
- **Cleanup and limitations.** Stop test clients and guests, remove shaping and disposable volumes/credentials, verify test resources are gone and record metered test spend and wall time in the run log. B1–B4 and supported account flows are automatable with fixtures. Native PTT/capture, real analog audio delay, screen presentation and mobile energy require physical measurement. A successful synthetic run cannot validate hosted economics or production capacity. Appendix review: fixed version inputs, comparable modes, repeated trials, bounded load, independent physical cases and explicit missing-data states are specified above. [Fluxer procedure][flux] · [Conch physical acceptance issue][i1603]

[product]: https://stoat.chat/about
[download]: https://stoat.chat/download
[iosdl]: https://stoat.chat/download/ios
[testflight]: https://testflight.apple.com/join/NVYaEtJD
[org]: https://github.com/stoatchat
[backend]: https://github.com/stoatchat/stoatchat
[b165]: https://github.com/stoatchat/stoatchat/releases/tag/v0.16.5
[b166]: https://github.com/stoatchat/stoatchat/releases/tag/v0.16.6
[b165c]: https://github.com/stoatchat/stoatchat/commit/7eaa89a1a38b26e359cec3c77818ac6de36e2647
[b166c]: https://github.com/stoatchat/stoatchat/commit/f54341ae4d5b9b4414543a2cbdd55f26b4a26ffe
[bl]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/LICENSE
[cargo]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/Cargo.toml
[deltal]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/delta/Cargo.toml
[bonfirel]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/bonfire/Cargo.toml
[dblic]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/core/database/Cargo.toml
[modelslic]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/core/models/Cargo.toml
[perms]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/core/permissions/Cargo.toml
[search]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/delta/src/routes/channels/message_search.rs
[join]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/delta/src/routes/channels/voice_join.rs
[ing]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/daemons/voice-ingress/src/main.rs
[sv]: https://raw.githubusercontent.com/stoatchat/stoatchat/v0.16.5/crates/core/database/src/voice/mod.rs
[dc]: https://github.com/stoatchat/self-hosted/commit/b435b8e2201051dc4265e49be1534eb0db296ce9
[dl]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/LICENSE
[compose]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/compose.yml
[gen]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/generate_config.sh
[caddy]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/Caddyfile
[opr]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/README.md
[guide]: https://raw.githubusercontent.com/stoatchat/self-hosted/b435b8e2201051dc4265e49be1534eb0db296ce9/Guides.md
[w19]: https://github.com/stoatchat/for-web/releases/tag/stoat-for-web-v0.19.0
[w19c]: https://github.com/stoatchat/for-web/commit/b3fabdeda07a844dd8ee00abcd9f3301634b9cf0
[w17]: https://github.com/stoatchat/for-web/releases/tag/stoat-for-web-v0.17.0
[wc]: https://github.com/stoatchat/for-web/commit/7e46da7
[wl]: https://raw.githubusercontent.com/stoatchat/for-web/stoat-for-web-v0.19.0/LICENSE
[lock]: https://raw.githubusercontent.com/stoatchat/for-web/stoat-for-web-v0.19.0/pnpm-lock.yaml
[webread]: https://raw.githubusercontent.com/stoatchat/for-web/stoat-for-web-v0.19.0/README.md
[webci]: https://github.com/stoatchat/for-web/actions
[webreleases]: https://github.com/stoatchat/for-web/releases
[rtc]: https://raw.githubusercontent.com/stoatchat/for-web/stoat-for-web-v0.19.0/packages/client/components/rtc/state.tsx
[rtcsh]: https://raw.githubusercontent.com/stoatchat/for-web/7e46da7/packages/client/components/rtc/state.tsx
[audioissue]: https://github.com/stoatchat/for-web/issues/1357
[fullissue]: https://github.com/stoatchat/for-web/issues/1136
[fullpr]: https://github.com/stoatchat/for-web/pull/1770
[account]: https://github.com/stoatchat/for-web/pull/1217
[multi]: https://github.com/stoatchat/for-web/pull/999
[wptt]: https://github.com/stoatchat/for-web/pull/1857
[wvmic]: https://github.com/stoatchat/for-web/pull/1438
[push]: https://github.com/stoatchat/for-web/pull/882
[drop]: https://github.com/stoatchat/for-web/pull/1679
[wsfix]: https://github.com/stoatchat/for-web/pull/1707
[qualissue]: https://github.com/stoatchat/for-web/issues/1318
[sdk]: https://github.com/stoatchat/javascript-client-sdk
[d17]: https://github.com/stoatchat/for-desktop/releases/tag/v1.7.0
[d17c]: https://github.com/stoatchat/for-desktop/commit/e1724ed37b2b7520cbcd4fe6dc3586e5cb1bfd27
[dkl]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/LICENSE
[deskr]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/README.md
[deskm]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/src/main.ts
[deskw]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/src/native/window.ts
[deskp]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/package.json
[forge]: https://raw.githubusercontent.com/stoatchat/for-desktop/v1.7.0/forge.config.ts
[picker]: https://github.com/stoatchat/for-desktop/pull/207
[dptt]: https://github.com/stoatchat/for-desktop/pull/358
[vmic]: https://github.com/stoatchat/for-desktop/pull/266
[desktopaudio]: https://github.com/stoatchat/for-desktop/issues/239
[ac]: https://github.com/stoatchat/for-android/commit/04c13613d02b6c9f3cf6070b07dea6f8adef660d
[al]: https://github.com/stoatchat/for-android
[ar]: https://raw.githubusercontent.com/stoatchat/for-android/04c1361/README.md
[androiddeps]: https://raw.githubusercontent.com/stoatchat/for-android/04c1361/gradle/libs.versions.toml
[sharedandroid]: https://raw.githubusercontent.com/stoatchat/for-android/04c1361/shared/build.gradle.kts
[androidci]: https://github.com/stoatchat/for-android/actions
[androidsettings]: https://raw.githubusercontent.com/stoatchat/for-android/04c1361/settings.gradle.kts
[atotp]: https://github.com/stoatchat/for-android/issues/143
[play]: https://play.google.com/store/apps/details?id=chat.revolt&hl=en_US
[ic]: https://github.com/stoatchat/for-ios/commit/494726e7085f7f1f586f06406dc173f24b406465
[ios]: https://raw.githubusercontent.com/stoatchat/for-ios/494726e7085f7f1f586f06406dc173f24b406465/README.md
[il]: https://raw.githubusercontent.com/stoatchat/for-ios/494726e7085f7f1f586f06406dc173f24b406465/LICENSE
[lk]: https://github.com/stoatchat/livekit-server/releases/tag/v1.9.14
[lkc]: https://github.com/stoatchat/livekit-server/commit/e109863
[lkl]: https://raw.githubusercontent.com/stoatchat/livekit-server/v1.9.14/LICENSE
[lkpreset]: https://raw.githubusercontent.com/livekit/client-sdk-js/v2.22.3/src/room/track/options.ts
[launch]: https://stoat.chat/release-notes/93eb1f4ec77444ca9fb13617e0e6c0b1
[faq]: https://developers.stoat.chat/faq/
[auth]: https://developers.stoat.chat/developers/api/authentication/
[events]: https://developers.stoat.chat/developers/events/establishing/
[donate]: https://developers.stoat.chat/help/
[imprint]: https://stoat.chat/legal/imprint
[terms]: https://stoat.chat/legal/terms-stoat-supplement
[privacy]: https://stoat.chat/legal/privacy-stoat-supplement
[rules]: https://stoat.chat/legal/community-guidelines
[status]: https://stoatstatus.com/
[security]: https://github.com/stoatchat/stoatchat/security/policy
[advisories]: https://github.com/stoatchat/stoatchat/security/advisories
[discord]: https://discord.com/nitro
[stats]: https://www.w3.org/TR/webrtc-stats/
[cr]: https://github.com/njdaniel/conch/releases/tag/v0.1.0-alpha.32
[cm]: https://github.com/njdaniel/conch/commit/7fff976c6960b3e2b3bc42fa008912adf1012312
[cl]: ../../LICENSE
[cc]: ../../CHANGELOG.md#010-alpha32---2026-12-15
[cp]: ../../README.md#what-you-can-use
[road]: ../../ROADMAP.md
[clinux]: ../desktop/linux.md
[csa]: ../design/linux-share-audio.md
[cv]: ../design/voice-control-plane.md
[cwin]: windows-desktop-capabilities.md
[cmod]: ../design/moderation.md
[avatars]: ../design/avatars.md
[cmobn]: ../design/mobile-notifications.md
[ctops]: ../design/multi-community/08-benchmarks-ops.md
[cpv2]: ../design/permissions-v2/03-design.md
[cdep]: ../deploy.md
[ctenant]: ../adr/drafts/ADR-024-multi-community-instances.md
[flux]: fluxer-competitive-analysis.md#appendix-a-benchmark-procedure
[fixtures]: fluxer-benchmarks/pins.json
[fluxprovision]: fluxer-benchmarks/scripts
[cpublish]: ../../ops/deploy/livekit.service
[c0]: ../adr/ADR-000-charter.md
[c1]: ../adr/ADR-001-mcp-native-architecture.md
[c2]: ../adr/ADR-002-single-binary-sqlite.md
[c4]: ../adr/ADR-004-voice-via-livekit.md
[c5]: ../adr/ADR-005-nets-and-whispers.md
[c6]: ../adr/ADR-006-rust-voice-client.md
[c7]: ../adr/ADR-007-client-interfaces.md
[c9]: ../adr/ADR-009-guests-and-open-joining.md
[c12]: ../adr/ADR-012-optional-operator-totp.md
[c13]: ../adr/ADR-013-one-community-model.md
[c14]: ../adr/ADR-014-fixed-roles-configurable-permissions.md
[c15]: ../adr/ADR-015-webcam-video.md
[c16]: ../adr/ADR-016-mobile-app.md
[c17]: ../adr/ADR-017-local-direct-messages-and-calls.md
[c21]: ../adr/ADR-021-optional-translation-providers.md
[c22]: ../adr/ADR-022-desktop-updates.md
[c23]: ../adr/ADR-023-server-chatbots.md
[i922]: https://github.com/njdaniel/conch/issues/922
[i1116]: https://github.com/njdaniel/conch/issues/1116
[i1117]: https://github.com/njdaniel/conch/issues/1117
[i1491]: https://github.com/njdaniel/conch/issues/1491
[i1498]: https://github.com/njdaniel/conch/issues/1498
[i1501]: https://github.com/njdaniel/conch/issues/1501
[i1603]: https://github.com/njdaniel/conch/issues/1603
[i1614]: https://github.com/njdaniel/conch/issues/1614
[i1817]: https://github.com/njdaniel/conch/issues/1817
[i1821]: https://github.com/njdaniel/conch/issues/1821
[i1840]: https://github.com/njdaniel/conch/issues/1840
[i1841]: https://github.com/njdaniel/conch/issues/1841
[i1999]: https://github.com/njdaniel/conch/issues/1999
[i2140]: https://github.com/njdaniel/conch/issues/2140
[i2147]: https://github.com/njdaniel/conch/issues/2147
[i2257]: https://github.com/njdaniel/conch/issues/2257
[i2265]: https://github.com/njdaniel/conch/issues/2265
[i2331]: https://github.com/njdaniel/conch/issues/2331
[i2557]: https://github.com/njdaniel/conch/issues/2557
[i2632]: https://github.com/njdaniel/conch/issues/2632
[i2727]: https://github.com/njdaniel/conch/issues/2727
[i2755]: https://github.com/njdaniel/conch/issues/2755
[i2857]: https://github.com/njdaniel/conch/issues/2857
[i2888]: https://github.com/njdaniel/conch/issues/2888
[i2895]: https://github.com/njdaniel/conch/issues/2895
[i2989]: https://github.com/njdaniel/conch/issues/2989
[i3003]: https://github.com/njdaniel/conch/issues/3003
[i3011]: https://github.com/njdaniel/conch/issues/3011
[i3013]: https://github.com/njdaniel/conch/issues/3013
[i3014]: https://github.com/njdaniel/conch/issues/3014
[i3015]: https://github.com/njdaniel/conch/issues/3015
[i3016]: https://github.com/njdaniel/conch/issues/3016
[i3017]: https://github.com/njdaniel/conch/issues/3017
[cloud54]: https://github.com/njdaniel/conch-cloud/issues/54
[cloud55]: https://github.com/njdaniel/conch-cloud/issues/55
[cloud57]: https://github.com/njdaniel/conch-cloud/issues/57
[cloud78]: https://github.com/njdaniel/conch-cloud/issues/78
[cloud79]: https://github.com/njdaniel/conch-cloud/issues/79
