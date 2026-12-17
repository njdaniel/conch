# Matrix and Element competitive analysis

Issue #2145 (parent #2141, synthesis #3016) · desk research, 2026-12-17 · draft for Nick's
review before any feature dispatch.

**Disposition: desk research only.** No benchmark, client, server, federation, load, or
real-device test was run. No account was created and no public or production service was
touched. Every benchmark case in [Appendix A](#appendix-a-reproducible-benchmark-protocol) is
**not run** and there are no results or raw measurement files. Recommendations are proposals
for Nick, not approved roadmap changes. No Matrix or Element code, artwork, or UI was copied.

## Evidence labels and reading rules

- **[D:S…]:** *documented* in the cited primary source: the numbered specification, an official
  repository at the pinned revision, official documentation, release notes, a pricing page, or
  an official blog. Vendor performance and adoption statements are documented claims, **not**
  independent measurements.
- **[C]:** *documented Conch* in this repository at the pinned revision or in its release notes.
- **[I]:** *inferred/assessment* from documented facts. This includes comparisons and all
  recommendations; it is not independent evidence.
- **[O]:** *observed* by this review. There are no [O] entries: nothing was executed.
- **[U]:** *unknown* after the stated search. It does not mean a capability is absent. Missing
  documentation is not evidence of absence, and no inference is made from it.

All web sources below were retrieved on **2026-12-17**. “Current” means the newest release
found at that time. Mobile store parity, managed-service configuration, and proprietary Synapse
Pro internals were not verified. A separate **[User report]** label is used where a GitHub
issue is evidence of a reported experience rather than official support policy.

Status words in the matrices are **shipped**, **partial**, **planned**, **unsupported**, and
**unknown**. “Unsupported” is used only where an authoritative source says so or where the
selected architecture does not offer the feature. A documented configuration maximum is not a
measurement. No user counts are inferred from stars, registrations, downloads, or deployments.

## Pinned products and sources

| Component | Exact release/revision read | Primary source and licence evidence |
| --- | --- | --- |
| Matrix specification | **v1.19**, commit `b9c3d5ed3b0b46b2b025b4a427119036bc9ed71a`, released 2026-07-08 | [S1 release](https://github.com/matrix-org/matrix-spec/releases/tag/v1.19), [S2 architecture and Apache-2.0](https://spec.matrix.org/v1.19/) |
| Synapse | **v1.167.1**, commit `9a0ba17428e6213c923c8e7c1bb5ccb236f19878`, tagged 2026-12-17 | [S6 tag](https://github.com/element-hq/synapse/releases/tag/v1.167.1), [S7 README and dual licence](https://raw.githubusercontent.com/element-hq/synapse/v1.167.1/README.rst) |
| Element Web/Desktop | **v1.12.38**, commit `61a61fea4fe40a2286908069f552eba017a25519`, tagged 2026-12-17 | [S9 security release](https://github.com/element-hq/element-web/releases/tag/v1.12.38), [S10 README and multi-licence](https://raw.githubusercontent.com/element-hq/element-web/v1.12.38/README.md), [S11 desktop monorepo](https://raw.githubusercontent.com/element-hq/element-web/v1.12.38/apps/desktop/README.md) |
| Element X Android | **v26.12.2**, commit `20a86a6028980ccb4d55e0d8077cb404cf52bdce`, tagged 2026-12-17 | [S12 releases](https://github.com/element-hq/element-x-android/releases), [S13 README and dual licence](https://raw.githubusercontent.com/element-hq/element-x-android/v26.12.2/README.md) |
| Element X iOS | **26.12.0**, commit `d72b2867312696cbd9e551eab74fff0e78a51d2c`, released 2026-12-02 | [S14 release](https://github.com/element-hq/element-x-ios/releases/tag/release/26.12.0), [S15 README and dual licence](https://raw.githubusercontent.com/element-hq/element-x-ios/release/26.12.0/README.md) |
| Element Call | **v0.30.2**, commit `5e2d40a049bddac1533fe11dfc927c3b1443e65c` | [S16 release and packages](https://github.com/element-hq/element-call/releases), [S17 README, architecture and dual licence](https://raw.githubusercontent.com/element-hq/element-call/v0.30.2/README.md), [S18 configuration defaults](https://raw.githubusercontent.com/element-hq/element-call/v0.30.2/src/config/ConfigOptions.ts) |
| Matrix Authentication Service (MAS) | **v1.31.1**, commit `bcdfe61fe56994702f5ccec806ebf04a2a8f4c39`, tagged 2026-12-17 | [S19 security release and image digest](https://github.com/element-hq/matrix-authentication-service/releases/tag/v1.31.1), [S20 README and dual licence](https://raw.githubusercontent.com/element-hq/matrix-authentication-service/v1.31.1/README.md) |
| `lk-jwt-service` | **v0.10.0**, commit `66d66859b81ecd2977d0ce99be6399dd817aa0ad`, released 2026-11-12 | [S21 release](https://github.com/element-hq/lk-jwt-service/releases/tag/v0.10.0), [S22 integration and deprecation guide](https://raw.githubusercontent.com/element-hq/lk-jwt-service/v0.10.0/README.md), [S23 source header](https://raw.githubusercontent.com/element-hq/lk-jwt-service/v0.10.0/src/main.rs) |
| ESS Community Helm | **26.12.4**, commit `3363cb8c815230dfada3fc40f64f2ca10bc6387f`, released 2026-12-17 | [S24 release](https://github.com/element-hq/ess-helm/releases/tag/26.12.4), [S25 architecture, requirements and AGPL-3.0-only header](https://raw.githubusercontent.com/element-hq/ess-helm/26.12.4/README.md) |
| LiveKit server | **v1.14.1**, commit `8a74bad9688b94282ffb8f511a1f6645738886d1` | [S26 releases](https://github.com/livekit/livekit/releases), [S27 Apache-2.0](https://raw.githubusercontent.com/livekit/livekit/v1.14.1/LICENSE) |
| Matrix Rust SDK | `matrix-sdk` **0.18.0**, released 2026-06-02; Element X pins are date-based bindings (Android 26.12.15, iOS 26.12.02 in their release notes) | [S28 SDK architecture and Apache-2.0](https://raw.githubusercontent.com/matrix-org/matrix-rust-sdk/matrix-sdk-0.18.0/README.md), S12, S14 |
| Matrix JS SDK | Current `develop` licence file only; no release evaluated | [S29 Apache-2.0](https://raw.githubusercontent.com/matrix-org/matrix-js-sdk/develop/LICENSE) |
| Conch released | **v0.1.0-alpha.32**, commit `b1084dd62eb6c313dce1e4c532741e3020c17473` | [C: CHANGELOG](../../CHANGELOG.md#010-alpha32---2026-12-15), [README](../../README.md#what-you-can-use) |
| Conch main / preview | `7fff976c6960b3e2b3bc42fa008912adf1012312` | [C: ROADMAP](../../ROADMAP.md), ADRs and designs linked below |

The v1.12.38 and v1.31.1 releases patch critical/high security issues, and ESS 26.12.4 bundles
those patched components [D:S9, S19, S24]. Earlier point releases read during research are not
used as the recommended deployment baseline. Synapse v1.167.1's tag is signed; Element Web's is
signed; MAS and ESS tags are unsigned in GitHub's metadata. These are metadata observations,
not a supply-chain audit.

### Other primary sources used

- **Protocol, E2EE and identity:** [S3 E2EE](https://raw.githubusercontent.com/matrix-org/matrix-spec/v1.19/content/client-server-api/modules/end_to_end_encryption.md),
  [S4 secure secret storage and sharing](https://raw.githubusercontent.com/matrix-org/matrix-spec/v1.19/content/client-server-api/modules/secrets.md),
  [S5 MSC4143, merged 2026-10-21](https://github.com/matrix-org/matrix-spec-proposals/pull/4143),
  [S30 encrypted history announcement](https://element.io/blog/seamless-encrypted-history-sharing-arrives-in-element/),
  [S31 mandatory device verification](https://element.io/blog/element-web-device-verification-becomes-mandatory-by-default/),
  [S32 server installation and server-name rule](https://element-hq.github.io/synapse/latest/setup/installation.html),
  [S33 user-data export](https://element-hq.github.io/synapse/latest/usage/administration/admin_faq.html),
  [S34 federation API](https://spec.matrix.org/v1.19/server-server-api/),
  [S35 application-service API](https://spec.matrix.org/v1.19/application-service-api/), and
  [S36 push-gateway API](https://spec.matrix.org/v1.19/push-gateway-api/).
- **MatrixRTC and media:** [S37 Element Call self-hosting](https://raw.githubusercontent.com/element-hq/element-call/v0.30.2/docs/self_hosting.md),
  [S38 MSC4195](https://github.com/matrix-org/matrix-spec-proposals/pull/4195),
  [S39 MSC4519, open proposal](https://github.com/matrix-org/matrix-spec-proposals/pull/4519),
  [S40 2026 MatrixRTC launch](https://element.io/blog/operator-i-need-an-exit-from-big-tech-calls/),
  [S41 2025 capacity/architecture review](https://element.io/blog/element-call-redefining-conferencing-for-privacy-scale-and-sovereignty/),
  [S42 2022 PTT beta](https://element.io/blog/element-call-beta-2-encryption-spatial-audio-walkie-talkie-mode-and-more/), and
  [S43 PTT epic](https://github.com/element-hq/element-call/issues/301).
- **Operations and business:** [S44 Synapse workers](https://element-hq.github.io/synapse/latest/workers.html),
  [S45 PostgreSQL](https://element-hq.github.io/synapse/latest/postgres.html),
  [S46 authenticated media configuration](https://element-hq.github.io/synapse/latest/usage/configuration/config_documentation.html#enable_authenticated_media),
  [S47 current pricing](https://element.io/pricing),
  [S48 Enterprise product description v2.5, 2026-10-29](https://static.element.io/legal/product-service-descriptions/product-and-service-description-enterprise.pdf),
  [S49 ESS Pro introduction](https://docs.element.io/latest/element-server-suite-pro/introduction-to-ess-pro/),
  [S50 ESS Classic requirements](https://docs.element.io/latest/element-server-suite-classic/requirements-and-recommendations/),
  [S51 Classic/mobile sunset guide](https://docs.element.io/latest/element-server-suite-pro/migration/),
  [S52 Element–Matrix relationship](https://element.io/matrix-relationship),
  [S53 Matrix Foundation governance](https://matrix.org/foundation/), and
  [S54 accessibility statement](https://element.io/download).
- **Authentication:** [S55 OIDC migration status, updated 2026-01-30](https://areweoidcyet.com/).
- **Share-audio user reports:** [S56 Linux desktop request](https://github.com/element-hq/element-call/issues/3844) and
  [S57 browser constraints discussion](https://github.com/element-hq/element-call/issues/3142).
- **Adoption example:** [S58 European Commission rollout case study](https://element.io/blog/how-the-european-commission-rolled-out-matrix-to-more-than-40-000-staff/).

## Executive summary

[I] Matrix and Conch optimise for different trust and operating models. Matrix replicates room
history across independently operated homeservers and gives clients a mature E2EE key-sharing,
verification, backup, and recovery system. Conch gives one operator a small, single-community
server with explicit server-enforced audiences and governed agents. Federation is not a small
feature addition to that model: it changes identity, durability, moderation, cost, and incident
response. E2EE is a separate, equally large decision and must not be bundled into “federation”.

1. **Conch has a structural simplicity advantage, not a measured performance victory.** A
   production Synapse deployment should use PostgreSQL; workers add Redis, and MatrixRTC adds
   LiveKit plus `lk-jwt-service` and commonly TURN. ESS Community also packages MAS, HAProxy,
   Element Web, Element Admin, and optional PostgreSQL [D:S25, S32, S37, S44, S45]. Conch Core
   needs one Go binary and SQLite; only media adds LiveKit [C: [ADR-002](../adr/ADR-002-single-binary-sqlite.md),
   [voice control plane](../design/voice-control-plane.md)]. Appendix A measures rather than
   assumes the resulting footprint difference.
2. **Element's current privacy story is substantially ahead—but bounded.** Matrix supports
   optional E2EE; current Element creates encrypted rooms by default and, from Web/Desktop
   1.12.33, requires verification of new sessions by default [D:S3, S31, S47]. Cross-signing,
   encrypted server-side key backup, secret storage, and Matrix 1.19's shareable-history key
   bundles address real multi-device and onboarding problems [D:S3, S4, S30]. Room state,
   membership, sender/device metadata, federation topology, and timing are not thereby made
   invisible [I from D:S2, S3, S34]. Conch explicitly has no E2EE and trusts its operator [C:
   [README trust model](../../README.md#trust-and-security)].
3. **MatrixRTC is deployed, but its specification and implementation are moving.** MSC4143
   merged on 2026-10-21, after spec v1.19 [D:S1, S5]. Current Element Call uses LiveKit and
   MatrixRTC; MSC4195 gives stable client/federation LiveKit endpoints, while the pinned
   self-hosting guide still includes unstable transport and delayed-event configuration
   [D:S21, S37, S38]. Current self-hosting therefore requires version-pinned compatibility
   testing, not “Matrix 2.0 is finished” assumptions.
4. **Element is broad, not a drop-in Discord/Conch PTT replacement.** Web/Desktop and Element X
   ship chat, DMs, threads, files, polls, reactions, search, calls, screen sharing, and E2EE
   [D:S12, S14, S16, S47, S48]. A 2022 beta had one-speaker walkie-talkie PTT, but current
   v0.30.2 documentation does not settle its status or any global Wayland hotkey support
   [D:S42, S43; U]. Current share-audio support is only “on some platforms”; defaults are
   720p30 camera and 1080p30/5 Mbit/s screen share, not measured outcomes [D:S18, S40; U].
5. **The highest-value lessons are existing Conch priorities:** independent server profiles,
   negotiated compatibility, mobile lifecycle, attachment authorization, and measured hosting
   cost. Matrix's per-endpoint versioning, authenticated media default, multi-account Android,
   encrypted-history semantics, and opaque `event_id_only` push option are useful patterns
   [D:S1, S12, S36, S46]. They reinforce #2147, #2257/#2989, #2755/#3003, #2265, and #3016.
6. **Do not start native federation or E2EE now.** A later, optional Matrix application-service
   bridge is cheaper to evaluate than native federation, but still needs a separate ADR,
   security/privacy review, owner approval, and measured demand [I from D:S35]. Any E2EE
   threat-model study must be separate from #758's federation research and follow alpha.33
   reliability work [I; C: [ROADMAP](../../ROADMAP.md#positioning-discipline)].
7. **Commercial comparison is incomplete by necessity.** Current public pricing lists Community,
   Host, Enterprise, and Sovereign with user/deployment minima but no current numeric prices
   [D:S47]. ESS Community is AGPL and has no hard user limit, though Element recommends it for
   non-professional use; Pro adds proprietary scaling/support features [D:S25, S47, S48]. No
   current MAU, paying conversion, revenue, or profitability figure was found [U]. Conch Cloud
   should be costed only from measurements, without presuming a paid tier [I].

## Workstream 1: public architecture inventory

### Matrix is a protocol family, not one implementation

[D:S1, S2] The specification covers client-server, federation, application-service, identity,
push, room versions, and Olm/Megolm. It uses individually versioned endpoints and a managed
deprecation policy. Synapse, Element Web/Desktop, Element X, MAS, Element Call, and LiveKit are
separate implementation choices with separate versions and licences. A feature in the spec is
not proof that the selected client or server ships it; a vendor blog is not proof of a stable
specification release.

| Area | Documented Matrix/Element architecture | Conch comparison and assessment |
| --- | --- | --- |
| Identity | `@localpart:domain`; the homeserver allocates the ID. Discovery can use `.well-known`, public room directories/aliases, and optional third-party identity servers [D:S2, S32]. | Conch identities are local to one independent server; no cross-server trust. Matrix offers reach and discovery at the cost of a namespaced, harder-to-move account [I]. |
| Room model and consistency | Every participating homeserver stores the room's event DAG. State and message events replicate with eventual consistency; Matrix explicitly chooses availability and partition tolerance over consistency [D:S2, S34]. | Conch has one authoritative SQLite log and no remote room replicas. Matrix tolerates a homeserver outage but creates conflict-resolution, backfill, storage, and moderation costs [I]. |
| Server process | Synapse is Python. Small installs use a monolith; generic workers split sync, event persistence, federation, media, push and other work [D:S44]. | Conch deliberately keeps messaging, approvals and audit in one Go process [C: ADR-002]. Worker decomposition is an option for scale, not evidence that a small Conch server needs it [I]. |
| Datastore | SQLite is for testing only; production uses PostgreSQL. Worker deployments require PostgreSQL and Redis for replication/pub-sub [D:S32, S44, S45]. | Embedded SQLite with FTS5 is an accepted small-org tradeoff, not a claimed universal scaling answer [C: ADR-002]. |
| Authentication | MAS is a separate Rust OAuth2/OIDC provider. The next-generation auth MSCs are merged and Element X/Web are listed as native clients; legacy password/SSO coexist during migration [D:S20, S55]. | Conch has passwords, operator TOTP and kept-sign-in step-up; optional OIDC is planned [C: ADR-012, ROADMAP]. Delegating MFA/passkeys to an IdP is preferable to inventing a new Conch mechanism [I]. |
| Sync and offline | Clients may be lightweight or keep a full persistent copy. Matrix has `/sync`, sliding-sync implementations, device lists and per-user key backup [D:S2, S3, S28]. | Conch has shared read state and reconnecting REST/WS clients, but offline parity varies by client and needs device evidence [C: README; I]. |
| E2EE | Olm protects device-to-device key exchange; Megolm protects room events. Cross-signing builds trust between user/device keys, and encrypted attachments use a separate scheme [D:S3]. | Conch has no E2EE. Its nets/whispers are access control, not secrecy from the operator [C: ADR-005]. |
| Verification and recovery | SAS/QR verification, cross-signing, encrypted secret storage, key requests, and encrypted server-side backups allow new devices to recover history [D:S3, S4]. | Conch has session lists, recovery codes, operator-assisted/email recovery, and kept credentials, but no cryptographic device-identity class [C: ADR-012, ADR-018]. |
| History sharing | Matrix 1.19 marks sessions `shared_history` and sends encrypted key bundles only to correctly cross-signed devices of an invitee. Clients rotate when visibility changes [D:S3, S30]. | Conch fixes audience at post time; joining later reveals no history and leaving hides nothing already received [C: ADR-005]. Matrix's explicit shareability flag is a useful privacy consent pattern, not a reason to change Conch's rule [I]. |
| Media authorization | New Synapse uploads default to authenticated media. Legacy media can remain publicly available on old endpoints; disabling the setting later can also expose authenticated media there [D:S46]. | Conch should test attachment authorization on every read/cache path and after removal. Matrix's legacy caveat is a warning against treating a new default as retroactive erasure [I]. |
| Web/Desktop | TypeScript/React Element Web uses matrix-js-sdk; Electron lives in the same monorepo. Official config supports auto-update, and separate `--profile` instances isolate accounts [D:S9, S10, S11]. | Conch also uses React/Electron and local packaged assets. Matrix is converging toward Rust on web; Conch #3003 is its shared-frontend path, not a reason to change toolkits [I; C: ADR-007]. |
| Android | Native Kotlin/Jetpack Compose UI over matrix-rust-sdk; Android 7+. Multi-account shipped in 26.10, with per-account notification fixes through 26.12 [D:S12, S13]. | Conch Android is a technical preview for voice/camera, with browser chat and opt-in UnifiedPush [C: README]. Matrix demonstrates account/notification isolation requirements for ten-profile testing [I]. |
| iOS | Native SwiftUI over the same Rust SDK; iOS 18+. Native MatrixRTC work remains in development in the 26.12.0 notes [D:S14, S15]. | Conch iOS has Safari and simulator-only builds [C: README]. Do not claim equivalent physical support for either without B12 [I]. |
| Calls and SFU | MatrixRTC signals membership/slots over Matrix. LiveKit moves media; `lk-jwt-service` verifies membership, issues tokens, creates rooms, and handles delegated delayed leave. Each site can run an SFU [D:S17, S21, S22, S37]. | Conch also uses LiveKit but `conchd` alone mints grants and enforces audiences [C: ADR-004, voice control plane]. Matrix's federation token relay and SFU selection are lessons for resilience, not a replacement requirement [I]. |
| Call encryption | Current Element advertises E2EE calls using Matrix identities and per-participant key distribution; the standalone app's older shared-key model is being retired [D:S40]. The SFU forwards encrypted media. | Conch media is server-trusted and not E2EE [C: ADR-015]. Do not generalise “E2EE” to hide call membership, SFU location, IP, timing, or client metadata [I]. |
| Push | Homeserver → push gateway → APNs/FCM. `event_id_only` can restrict required event fields to event/room IDs, counts and devices; rejected pushkeys must be removed [D:S36]. | Conch's proposed content-free wake plus authorised fetch is stricter about content and a good match for B9/B12. Matrix also exposes room/sender metadata to push infrastructure, so payload inspection belongs in tests [I; C: mobile notifications design]. |
| Bots and bridges | Application services receive selected event namespaces and inject events. Registration is operator-configured with tokens and namespaces, not arbitrary self-registration [D:S35]. | Conch's MCP principals have manifests, capability scoping, approvals and audit [C: ADR-001, ADR-023]. Matrix's bridge seam is useful for optional interop, not a replacement for governed agents [I]. |
| Trust boundaries | Homeservers see room state and account metadata; clients hold private keys; application services get only configured namespaces; SFUs forward encrypted media; push providers see their required metadata [D:S2, S3, S35, S36, S40]. | Conch concentrates trust in one operator, with narrower agent grants and explicit audience enforcement. Matrix distributes availability and trust across operators rather than eliminating operator trust [I]. |

### Identity, discovery and portability

[D:S32, S33] Synapse's `server_name` cannot be changed later; changing it effectively starts a
new server and clean database. Its export command includes room events/state, account data,
devices/profile and media metadata, not the media itself; encrypted media stays encrypted. This
is **partial** portability, not a standard account migration. Federation replicates room data,
not a portable person-centric identity or keyring. Matrix IDs and server names are therefore a
switching friction that Conch can avoid with clear same-server export/restore documentation [I].

Optional identity servers can map email/phone third-party IDs to Matrix IDs, but are not needed
for basic Matrix participation [D:S2]. Public aliases and room directories help discovery while
making discoverability an explicit policy choice. No claim is made that Matrix provides a global,
privacy-preserving contact-discovery service [U].

### E2EE, metadata, moderation and AI

[D:S3] Verification without trusting the homeserver requires an out-of-band channel. Skipping it
still protects against passive eavesdroppers but does not authenticate the device. Cross-signing
reduces the number of verification ceremonies. Server-side backups contain encrypted keys; the
backup decryption key is separately protected in secret storage or by the user.

[I from D:S2, S3, S34, S36] E2EE does **not** provide blanket privacy. Participating servers
still process room state, membership, event IDs, sender/device information, timestamps and
federation traffic. Push gateways/providers have their own metadata path. Precise traffic-analysis
resistance is **unknown** and was not tested. Moderation is possible through power levels,
membership bans, redactions, retention, and policy controls, but server-side content scanning,
AI moderation, recording, transcription and translation cannot operate on ciphertext without a
client/bot receiving plaintext. This is a product tradeoff to disclose, not a bug to “solve”.

[D:S48, S49] Element Pro's auditing uses a bot joining rooms, which is a concrete example of an
authorised participant making content available to compliance tooling. The 2026 MatrixRTC blog
also places recording, transcription and SIP interoperability in Pro because they require
server-side action [D:S40]. Those are not evidence that free Element secretly decrypts rooms;
they illustrate why consent and bot membership matter.

### MatrixRTC status and operational boundaries

[D:S37, S38] A typical site needs Synapse configuration for delayed events, transport discovery
and rate limits, LiveKit, `lk-jwt-service`, TLS/reverse-proxy routing, and `.well-known` content.
The JWT service should run as an application service; standalone mode and fronting multiple
homeservers are deprecated. LiveKit `auto_create` must be disabled to preserve membership control.
Redis is optional for JWT-service state [D:S21, S22].

[D:S37, S40] Participants propose transports in call membership. The first participant's
preferred backend selects the call's SFU; remote homeservers can relay token requests, and
operators choose which remote homeservers may publish. Delegated delayed leave removes stale
participants when connectivity disappears. This is materially more federated than Conch's one
`conchd`-controlled LiveKit room model and adds both resilience choices and new failure modes [I].

[D:S40, S41] Vendor capacity claims are inconsistent across dates/configurations: the 2026 blog
says “around 50” for ESS Community/other Synapse and “around 200” for ESS Pro, while the 2025
blog says performance testing reached 500 on one standard VPS. No common hardware, codec,
participant behaviour, or measurement method is supplied. They are **not** benchmark results and
are not used for sizing [D:S40, S41].

## Workstream 2: comprehensive feature matrix

Matrix entries refer to the pinned releases and selected deployment, not every Matrix client.
Conch main/preview distinguishes merged code/design from a released feature; proposed ADRs are
not shipped. “Unknown” is deliberate where current support was not established.

| Area | Matrix / Element current | Conch alpha.32 | Conch main / preview and roadmap |
| --- | --- | --- | --- |
| Onboarding and invites | **Shipped:** registration/invite/knock/restricted joins, room aliases and optional public directories; guest access is evolving [D:S2, S9, S37]. | **Shipped:** Open/Restricted setup, member links and channel-targeted invites [C]. | #702, #2265; no public federated discovery [C]. |
| Text and DMs | **Shipped:** rooms and direct real-time messaging, local/federated participants [D:S48]. | **Shipped:** channels plus immutable two-person local DMs [C: ADR-017]. | Group conversations remain research #1501; multi-community DMs are per-community in proposed ADR-024 [C]. |
| Threads, replies, edits, reactions, polls | **Shipped** [D:S9, S12, S14, S48]. | **Shipped:** threads, edit/removal and reactions; polls not documented [C; U]. | No poll parity recommendation [I]. |
| Search and files | **Shipped:** attachments and search; encrypted-room desktop search uses native modules; authenticated new media [D:S11, S46, S48]. | **Shipped:** SQLite FTS5 and attachments [C]. | Audience-safe media authorization remains an acceptance-test priority [I]. |
| Spaces and organisation | **Shipped:** Spaces, room hierarchy and power levels [D:S2, S48]. | **Partial:** one community with public/private channels; no Space equivalent [C: ADR-013]. | Proposed optional multi-community instance ADR-024 is not accepted or implemented [C]. |
| Permissions | **Shipped:** per-room numeric power levels and per-user overrides [D:S2]. | **Shipped:** fixed owner/operator/member roles and channel managers, configurable permission cells [C: ADR-014]. | Permissions V2 #2265 extends temporary rooms and agent media [C]. |
| Moderation and spam | **Shipped:** kick/ban/redaction/reporting, server/federation controls; Pro adds audit/compliance and content controls [D:S34, S48, S49]. | **Shipped:** channel bans, voice kick, message tombstones, audit and account disable [C: moderation design]. | Keep human/approval-gated action semantics; no unconsented AI moderation [I; C: ADR-023]. |
| Voice and video calls | **Shipped:** 1:1 and group MatrixRTC/Element Call with E2EE [D:S16, S40]. | **Shipped:** channel voice and local 1:1 voice calls through LiveKit; camera in channels [C]. | Agents in media are phased under #2265; private-call camera/share remain out [C: ADR-017]. |
| PTT | **Historical/partial/unknown:** 2022 beta had one-speaker walkie-talkie mode with on-screen/spacebar PTT [D:S42, S43]. Current v0.30.2 support and global Wayland PTT are **unknown** [U]. | **Partial:** native Rust PTT; one COSMIC XWayland path verified, full physical matrix pending [C]. | #2659 GlobalShortcuts, #777 Windows, #2641 reliability/freeze [C]. |
| Screen sharing and audio | **Shipped/partial:** screen sharing; audio on some platforms. Current per-OS support is **unknown** [D:S40; U]. | **Partial:** Linux share sound default; Windows cannot send a share; browser support varies [C]. | #2592, #2639, #1614; do not assume Matrix parity [I]. |
| Media quality | **Configurable maximum:** camera 720p30/1.7 Mbit/s and share 1080p30/5 Mbit/s, VP8 default [D:S18]. | **Configurable maximum:** 720p–4K at 15–60 fps, received-quality readout [C]. | Match settings before comparing; actual quality is unmeasured on both [I]. |
| Linux desktop | **Shipped:** Electron on supported Linux; auto-update in official config [D:S10, S11]. Wayland PTT/share-audio detail **unknown** [U]. | **Technical preview:** x86_64 deb, native voice/PTT and Wayland share validation [C]. | #2895 updater, #2659, #774 [C]. |
| Windows desktop | **Shipped** [D:S10, S48]. | **Technical preview:** unsigned x64, voice/share watching, no share sending [C]. | #777, #901, #2895 [C]. |
| macOS desktop | **Shipped** [D:S10, S48]. | **Validation:** unsigned Apple-silicon CI builds only [C]. | Release requires owner/release gates [C]. |
| Browser and mobile web | **Shipped:** current Chrome/Firefox/Edge/Safari tiers; mobile web community-supported [D:S10]. | **Shipped:** bundled responsive web app; phone voice mutes on hide [C]. | #3003 shared frontend [C]. |
| Native mobile | **Shipped:** Android 7+ and iOS 18+ store/F-Droid apps; native MatrixRTC transition is partial [D:S12–S15]. | **Technical preview:** signed Android 12+ APK voice/camera; iOS simulator only [C]. | #2755 Play, #3003, #3011 iOS, #2857 Keystore [C]. |
| Multi-account/server | **Partial:** Android multi-account shipped; desktop supports separate profiles; iOS work continues [D:S11, S12, S14]. | **Partial:** desktop rail switches saved servers, one active renderer; browser sign-in per origin [C]. | #2727 inactive badges, #2257/#2989, #2888, #3017 [C]. |
| Multi-device sync/offline | **Shipped/partial:** device sync, persistent Rust stores and key backup; exact offline behaviour is client-specific [D:S3, S28; U]. | **Partial:** shared read state and reconnects; no E2EE key sync [C]. | Physical offline/reconnect evidence required [I]. |
| Background, lock, notifications | **Shipped/partial:** push gateways, mobile notification handling and CallKit/PiP integrations; battery/lifecycle details need device tests [D:S14, S36, S40]. | **Partial:** Android UnifiedPush opt-in; phone browser mutes on hide/lock [C]. | #2755, #2727, #2866; safe-transmit acceptance [C]. |
| Accessibility | **Partial:** ongoing WCAG 2.1 AA/EN 301 549 alignment; Enterprise conformance reports are offered, not independently audited here [D:S47, S48, S54]. | **Partial:** shortcut sheet, F6 navigation and labelled voice controls [C]. | Real screen-reader, scaling and device testing [I]. |
| Persistent authentication | **Shipped:** OIDC next-gen auth plus legacy flows; MAS can broker upstream providers [D:S20, S55]. | **Shipped:** password sessions, optional operator TOTP, desktop/Android kept sign-ins [C]. | #2257/#2989, #2888, #24 [C]. |
| MFA and passkeys | **Partial/provider-dependent:** OIDC enables provider MFA/passkeys; built-in Matrix/MAS WebAuthn support is **unknown** [D:S55; U]. | **Shipped/partial:** operator TOTP and step-up; member passkeys not documented [C; U]. | Prefer evaluated IdP path #24 before a native passkey mechanism [I]. |
| Install and updater | **Shipped/partial:** official desktop auto-update config; ESS Helm upgrades and LTS Pro; Classic is sunset April 2027 [D:S11, S48, S51]. | **Partial:** release notification only; manual verified install [C]. | #2895 signed feed/APT/in-app updates and #2147 compatibility [C]. |
| Hosting | **Shipped:** standalone Synapse or ESS Helm; production PostgreSQL and several supporting services [D:S25, S32, S37]. | **Shipped:** one `conchd` plus SQLite; optional Caddy/LiveKit/ntfy/Litestream [C]. | Preserve dependency-free core; publish measured sizing [I]. |
| Federation | **Shipped:** full room/state replication and MatrixRTC federation; some MSC transition details remain [D:S2, S5, S37]. | **Unsupported by design today:** independent servers [C]. | #758 is icebox/P10+ research, not an approved implementation [C]. |
| E2EE and privacy | **Shipped/partial:** default encrypted Element rooms and calls, verification/recovery; metadata remains [D:S3, S40]. | **Unsupported:** explicit operator trust, no E2EE [C]. | Separate threat-model research only after reliability and owner approval [I]. |
| Bots and integrations | **Shipped:** application services, widgets and Hookshot; Pro adds organisation extensions [D:S25, S35, S49]. | **Shipped:** MCP agents, approvals, capabilities and audit [C]. | #2915 governed LLM bots; no native MCP found in reviewed Matrix sources [U]. |
| Native AI participation | **Partial/planned:** bots can participate; Pro recording/transcription is a direction, not verified shipped in pinned Element Call [D:S35, S40; U]. | **Shipped:** persistent governed agents, runs/activity and approval objects [C]. | #2915 external worker and voice later under separate ADR [C]. |
| Captions and translation | **Planned/unknown:** call captions/transcription were previewed for Pro; current release status not established [D:S40; U]. Message translation not found [U]. | **Shipped:** opt-in self-hosted LibreTranslate channel translation; captions not shipped [C]. | #785 captions, #786 translated captions under provider consent rules [C]. |
| Tactical nets and whispers | **Unknown:** no equivalent overlapping audience/PTT net primitive found in the reviewed sources [U]. | **Shipped:** text nets/whispers with post-time audience snapshots [C]. | Layered voice nets remain roadmap V5 [C]. |
| RPG integrations | **Unknown:** no dedicated RPG integration found in reviewed Matrix sources [U]. | **Unknown/no dedicated shipped feature found:** generic nets/voice and D&D material can be pinned [C]. | Do not claim a dedicated RPG roadmap item from the reviewed docs [U]. |
| Commercial tiers | **Shipped:** free AGPL Community; Host from 500, Enterprise from 100, Sovereign per deployment; current numeric price **unknown** [D:S47]. | **Shipped:** free self-hosted AGPL Core; Cloud is a future optional direction [C]. | #1817 no per-user paywall; Cloud model undecided [C]. |
| Switching friction | **Partial:** rich import/export and bridge options, but server name is fixed and identity/key migration is not seamless [D:S32, S33]. | **Partial:** independent servers avoid remote lock-in; export/migration UX needs documentation [C]. | #3017 import/export design and deployment docs; federation not required [I]. |

## Workstream 3: business, market and self-hosting cost

### Current commercial model

| Offering | Documented position and constraints | Price found on 2026-12-17 |
| --- | --- | --- |
| ESS Community | AGPL full stack for non-professional deployments/evaluations, small/mid community use. No enforced user cap; Element does not recommend it for professional production requirements [D:S25, S47]. | **Free of charge** [D:S47]. |
| Host | Backend for hosting providers serving their customers; SSO/directory sync, LTS and L3 support; from 500 users [D:S47]. | **Unknown:** contact sales; no numeric public price [U]. |
| Enterprise | Synapse Pro, Element Pro clients, advanced IAM, compliance, scaling and support; from 100 users. Product description v2.5 covers L3 response targets and services [D:S47, S48]. | **Unknown:** annual subscription, no numeric public price [U]. |
| Sovereign | Air-gapped deployment and dedicated mobile push gateway; per deployment [D:S47]. | **Unknown:** per deployment [U]. |

[D:S25] ESS Community's FAQ explicitly permits commercial use under AGPL and imposes no arbitrary
hard user limit; the “non-commercial” wording is vendor positioning/recommendation, not a claim
that the AGPL forbids commercial use. This distinction matters for any Conch Cloud comparison.

[D:S52, S53] Element is the primary upstream vendor and says it contributes more than 90% of key
server components/SDKs. The Matrix.org Foundation is the neutral specification custodian with a
Spec Core Team and Guardians; Element also operates matrix.org for the Foundation. This is
concentrated implementation capacity beside independent protocol governance, not a claim of
independent market measurement.

[D:S58] An official case study is titled “rolled out Matrix to more than 40,000 staff.” That
is a vendor-documented deployment, not evidence of MAU. Current registered accounts, 30-day
retained users, paying conversion, revenue, and profitability remain **unknown** [U]. GitHub
stars are not used as adoption evidence.

### Documented cost signals—not measurements

| Signal | What the source actually says | How this report uses it |
| --- | --- | --- |
| Standalone Synapse | At least 1 GB free RAM to join large public rooms; PostgreSQL strongly preferred and SQLite only for testing [D:S32]. | A room-specific floor, not a general idle or small-server figure. |
| ESS Community quick start | K3s requires at least 2 CPU cores and 2 GB available; PostgreSQL can be bundled or external [D:S25]. | Baseline packaging comparison only; no load inference. |
| ESS Classic | Open federation recommended 8 vCPU/32 GB; closed 6 vCPU/16 GB. Profiles range from 2 CPU/2 GB homeserver to much larger Postgres allocations by users/federation [D:S50]. | Vendor's older installer guidance, not transferable to ESS Community or Conch. |
| Synapse Pro | “Up to 90%” resource/operational savings depending on usage; product description says savings vary and are not a commitment [D:S25, S48, S49]. | Proprietary and unverified; no inferred Conch savings. |
| Element Call | Around 50 Community / 200 Pro in 2026; 500 on one standard VPS in 2025 [D:S40, S41]. | Disconfirming/incomparable claims; B5/B15 use measured settings instead. |

Operational work includes PostgreSQL backup/locale/major upgrades, media storage and retention,
signing-key custody, Synapse migrations, worker/Redis operation, MAS migration and SMTP, TLS and
`.well-known`, LiveKit/JWT/webhook configuration, TURN/NAT, and federation incident recovery
[D:S21, S32, S37, S44, S45]. ESS Helm reduces packaging steps but does not eliminate those
responsibilities [I from D:S25]. Single-instance non-federated cost must be measured separately
from two/three-site replicated rooms and from MatrixRTC; a single combined “Matrix is heavy”
number would be misleading.

## Workstream 4: ranked opportunities

Ratings are [I] on High/Medium/Low. Effort and risk need owning-engineer estimates. Existing
issues are linked rather than duplicated. “New” means a proposal for Nick to file later, not a
new issue created by this report.

| # | Opportunity and Matrix evidence | Impact | Effort | Urgency | Risk | Dependencies / existing issues |
| --- | --- | --- | --- | --- | --- | --- |
| R1 | Make ten independent server profiles restore, switch and notify without cross-account leakage. Matrix's Android multi-account and desktop profiles make this a baseline expectation [D:S11, S12]. | High | Medium | High | Medium: credentials, push routing | #2727, #2257, #2989, #2888; B9/B10/B12; compatibility #2147 |
| R2 | Replace exact-tag admission with negotiated capabilities and finish the trusted updater. Matrix versions endpoints independently with explicit deprecation rules [D:S1]. | High | High | High | Medium: downgrade/auth trust | #2147, #2331, #2895 |
| R3 | Audit attachment authorization and legacy/cache behavior on every read path, including DMs, nets, whispers and removals. Synapse defaults new media to authenticated but preserves legacy exceptions [D:S46]. | High | Medium | High | High: silent content leak | #2265, #2013, moderation #698/#849–#854; B14 |
| R4 | Deliver store-grade Android, shared React frontend and safe mobile lifecycle before native iOS claims. Matrix shares Rust state/crypto while allowing native lifecycle UI [D:S12–S15, S28]. | High | High | High | High: background mic, battery, account isolation | #2755, #3003, #3011, #2857, #2037 |
| R5 | Keep LiveKit and prioritise PTT/share reliability; benchmark MatrixRTC rather than adopting its stack. Current PTT/per-OS audio is not a proven parity target [D:S37, S42; U]. | High | Medium | High | Medium: regressions in core differentiator | #2641, #2659, #2639, #1614, #3016; B5–B8/B15 |
| R6 | Publish measured Core/RTC/federated sizing, backup and migration guidance instead of adopting vendor capacity numbers [D:S25, S40, S41, S50]. | Medium | Low | High | Low: only if measured | #3016, #3017, deployment docs; B1–B4/B13/B16 |
| R7 | Treat verified-device onboarding and recovery as a first-class trust decision, with clear session/device names and revocation. Element now mandates new-session verification by default [D:S31]. | High | Medium | Medium | High: lockout or false assurance | #2257, #2989, #2888, #2260, #24 |
| R8 | Preserve post-time audience semantics and test history/consent changes explicitly. Matrix's `shared_history` and cross-signed key bundles are a strong consent pattern [D:S3, S30]. | High | Low | Medium | High: retrospective disclosure | #2265, #2013, #2915, isolation suites; B14 |
| R9 | Use OIDC delegation for MFA/passkeys before considering a native mechanism; avoid a new crypto/auth stack [D:S20, S55]. | Medium | Medium | Medium | High: phishing and session security | #24, #2257, #2888, #2147; Nick's dependency/ADR gates |
| R10 | Add real screen-reader, text-scaling, keyboard and touch-target acceptance on physical devices. Element publishes ongoing accessibility work and Enterprise reports, not proof of universal compliance [D:S54]. | Medium | Medium | Medium | Low | #3003, #2755, #2721 and UI audit waves |
| R11 | If users need Matrix reach, evaluate an optional application-service bridge before native federation; operator namespaces and fail-closed scope are mandatory [D:S35]. | High | High | Low | High: remote content, abuse, key and ops complexity | #758, #2145, #3016; new ADR/security review after alpha.33 |
| R12 | Commission a separate E2EE threat-model/feasibility study only if privacy demand justifies it; do not conflate it with federation or call encryption [D:S3, S40]. | High | High | Low | High: key recovery, metadata, agents, moderation | #2145; **new** research issue after Nick approves; ADR before implementation |
| R13 | Evaluate multi-SFU placement/delegated leave only from measured resilience needs; keep `conchd` as media authority [D:S21, S37]. | Medium | High | Low | High: remote grants and availability | #2641, #1614, #3016; B15; separate ADR if pursued |
| R14 | Cost optional Conch Cloud from measured COGS and keep independent Core unpaywalled; do not copy Pro's per-user model or “90%” claims [D:S25, S47, S48]. | Medium | Low | Medium | Medium: pricing and service obligations | #1817, #3016; Nick's Cloud decision |
| R15 | Position governed MCP agents, explicit audiences and consented translation against Matrix's generic bots/E2EE tradeoffs, without claiming Matrix lacks AI [D:S3, S35, S40]. | High (positioning) | Low | Medium | Low: accurate differentiation only | #2915, #785, #786, #3016 |

**Top five:** R1, R2, R3, R4, R5. They protect existing alpha.33 reliability, compatibility,
privacy and media work. R6 is the cheapest decision-support addition. R11–R13 are deliberately
outside the critical path.

### Short / medium / long suggestions

- **Short (alpha.33):** R1–R6. Add B9/B10/B12 profile tests, B14 media/E2EE consent tests,
  and B5–B8 media baselines. No federation implementation [I].
- **Medium (after measured readiness):** R7–R10 and R13. Complete delegated auth, accessibility,
  migration documentation and any justified SFU resilience design [I].
- **Long (only on evidence and Nick's approval):** R11/R12 interop/privacy research and R14
  Cloud pricing. Preserve R15 positioning throughout [I].

### Intentional non-goals

[I] No native Matrix federation, no native E2EE implementation, no bespoke WebRTC or LiveKit
replacement, no new auth/passkey stack before #24, no server-side AI on private content without
consent, no unverified capacity/MAU claims, no paid-tier presumption, and no copying Matrix or
Element code, artwork or visually indistinguishable UI.

## SWOT

| | Helpful to Conch | Harmful / constraining |
| --- | --- | --- |
| **Strengths [I]** | One-binary SQLite Core; explicit audience snapshots; governed MCP agents and approvals; optional LiveKit; self-hosted translation; low conceptual/operational complexity. | No E2EE/federation; alpha clients and exact version coupling; mobile and physical media coverage incomplete; no published measured footprint. |
| **Weaknesses [I]** | Matrix's mature multi-device E2EE/recovery, independent room availability, broad clients, application-service ecosystem and spec governance. | Matrix's Postgres/Redis/MAS/RTC operational surface, identity lock-in, legacy compatibility and mixed PTT/audio support. Conch has less breadth and fewer integrations. |
| **Opportunities [I]** | R1–R10 improve current product without changing its trust model; measured small-server economics; optional bridge later; clear consent and migration UX. | Matrix-compatible bridges, selective E2EE, federated SFU placement and Cloud multi-tenancy are possible only after evidence and ADRs. |
| **Threats [I]** | Element's polished verification/recovery and E2EE calls can win privacy-sensitive users; federation reduces single-operator outage risk. | Federation/E2EE scope creep could displace voice reliability, weaken agent approval boundaries and raise costs; Pro internals and vendor claims can distort comparisons. |

## Why a user might switch to Conch—and why not

**Might switch [I]:**

- Wants a small independent server without PostgreSQL, Redis, Kubernetes or a federation
  deployment, while retaining optional LiveKit media.
- Values first-class, governed AI agents with scoped manifests, approvals and an audit trail
  more than a large existing bot/bridge ecosystem.
- Needs explicit channel/net/whisper audiences and tactical communication rather than globally
  replicated room history.
- Prefers self-hosted, consented translation and an open Core without a per-user paywall.
- Wants one community per operator and straightforward backup/ownership rather than a namespaced
  federated identity and multi-site operations.

**Might not switch [I]:**

- Requires E2EE, cryptographic device verification, cross-device key recovery or E2EE calls now.
- Needs contacts and rooms to remain available across independently operated homeservers or an
  existing Matrix client/bridge.
- Relies on mature Android/iOS apps, broad desktop support, or Element's recovery UX.
- Needs organisation-scale IAM, compliance, support, federation controls or an existing Pro
  deployment.
- Expects proven PTT/share-audio parity, high-capacity calls, or published performance evidence;
  Conch's physical coverage and benchmarks are incomplete, and Matrix's PTT support is itself not
  a settled advantage.

## Limitations and unknowns

- No binaries were built or run; no hardware, network, battery, latency, FPS, RSS, storage, or
  capacity was measured. There is no independent performance evidence in this report.
- Proprietary Synapse Pro/ESS Pro internals, actual managed-service configuration, current public
  prices, MAU, revenue and profitability are **unknown**. Vendor scaling/adoption statements are
  labelled, not independently confirmed.
- Current PTT availability in Element Call v0.30.2, global Wayland hotkeys, exact per-OS screen
  share audio, built-in MAS WebAuthn, native message translation, and final native-call lifecycle
  on Android/iOS are **unknown** from the reviewed sources [U].
- Mobile store builds were not installed; GitHub releases are pinned instead. No emulator result
  is allowed to substitute for a physical device in Appendix A.
- The report does not assert that Matrix lacks MCP, translation, RPG, or a feature merely because
  the reviewed sources did not establish it. Third-party integrations may exist [U].
- The GitHub share-audio issues were reviewed only as [User report, S56, S57], not as support
  policy. They were not used to generalise platform capability.

## Licence and reuse obligations

No reuse is approved by this report. Before any reuse idea, review the exact files and their
headers, NOTICE files, assets, fonts, sounds, trademarks, and dependency licences. Protocol
interoperability should be designed from the specification and ordinary authorised observation,
not copied implementation code.

| Component | Verified licence position | Obligation before any reuse |
| --- | --- | --- |
| Matrix spec | Apache-2.0 [D:S1, S2]. | Preserve licence, attribution and NOTICE content; mark changes. No patent or trademark assumption beyond the text. |
| Synapse | Dual: AGPL-3.0-or-later **or** paid Element Commercial [D:S7]. | AGPL network-use/source, notices and corresponding-source obligations; commercial terms only by agreement. |
| Element Web/Desktop | Multi: AGPL-3.0-or-later, GPL-3.0-or-later, or paid commercial [D:S10, S11]. | Select and comply with an actual licence path; copyleft source/UI obligations and notices. |
| Element X Android/iOS | Dual: AGPL-3.0-or-later or paid commercial [D:S13, S15]. | Same; app assets/signing identities are separate concerns. |
| Element Call | README offers AGPL-3.0-or-later or commercial [D:S17]. Some source headers say AGPL-3.0-only OR commercial [D:S18]. | **Do not generalise a repo-wide “or later” grant:** inspect the exact file/header before reuse. |
| MAS | Dual: AGPL-3.0-or-later or paid commercial [D:S20]. | AGPL/network/source and notices. |
| `lk-jwt-service` | Repository has AGPL text; source header says AGPL-3.0-only OR commercial [D:S21, S23]. | Exact-file review, notices and corresponding source. |
| ESS Community | README header: AGPL-3.0-only [D:S25]. | Copyleft and notices; bundled components retain their own licences. |
| Matrix Rust/JS SDKs | Apache-2.0 [D:S28, S29]. | Attribution, NOTICE and change notices; easier reuse than AGPL but still review dependencies. |
| LiveKit | Apache-2.0 [D:S27]. | Attribution, NOTICE and change notices. |

## Owner decisions for Nick

- **D1:** approve, amend or reject R1–R5 as the alpha.33 response; R6 as low-cost evidence work.
- **D2:** approve isolated benchmark hosts, physical devices and which of B1–B16 to run first.
- **D3:** approve the R3 attachment-authorization review and any resulting security-sensitive work.
- **D4:** decide whether real user demand justifies an optional Matrix bridge design under #758;
  no implementation without a new ADR and security review.
- **D5:** decide whether to file the separate E2EE threat-model study in R12; no code or ADR
  implementation work is authorised by this report.
- **D6:** decide the Conch Cloud commercial/support direction only after B1–B4/B13/B16 COGS data;
  independent Core remains available.
- **D7:** approve any reuse only after exact-file licence review. No code copying is proposed.

## Appendix A: reproducible benchmark protocol

**Status: every case is NOT RUN.** No test hardware or isolated benchmark environment was
available to this desk review. No raw results exist. Fixtures and scripts require protocol review
and separate approval before execution. Coordinate through #3016 with #3013/#3014/#3015/#2140 so
the same hosts, workload and repetitions are used across competitor studies.

### A1. Rules and comparability

- Disposable local VMs or explicitly approved isolated hosts only. Never use matrix.org,
  call.element.io, app.element.io, a public homeserver, third-party federation, Conch staging or
  production. No unauthorised load or protocol probing.
- Synthetic users, rooms, messages, audio and video only. Sanitise tokens, device IDs, addresses,
  hostnames, IPs and logs. Keep raw data only after an evidence location and privacy review are
  approved.
- Record advertised limits and observed values separately. Label physical/emulated, vendor claim/
  measurement, unsupported/N/A/unknown. Never compare a vendor's proprietary tier with Conch or
  Community as if deployment and subscription were equivalent.
- At least five repetitions per case, ten for latency; report median, p95, range and raw samples.
  Match server generation, OS/kernel, storage, network, codecs, quality, participant behaviour and
  settings. Do not compare one idle host with another host under unrelated load.
- Federation baselines are separate: one non-federated site, then two and three sites. Do not
  infer federation overhead from a client-only test or infer SaaS CPU/RSS/storage from clients.

### A2. Pins and test fixtures

| Item | Baseline to record at execution |
| --- | --- |
| Matrix | Spec v1.19 `b9c3d5ed`; MSC4143 and MSC4195 merged revisions; MSC4519 an open, unmerged proposal; Synapse v1.167.1 `9a0ba174`; Element Web/Desktop v1.12.38 `61a61fea`; Element X Android v26.12.2 `20a86a60`; iOS 26.12.0 `d72b2867`; Element Call v0.30.2 `5e2d40a0`; MAS v1.31.1 `bcdfe61f`; `lk-jwt-service` v0.10.0 `66d66859`; ESS 26.12.4 `3363cb8c`; LiveKit v1.14.1 `8a74bad9`. Apply security patches deliberately and record new commits/image digests. |
| Conch | Released tag/commit and main candidate; desktop/helper and Android build; LiveKit image digest. Do not mix a benchmark-stamped main build with a release claim. |
| Server | Per site: disposable 2 vCPU / 4 GB RAM / 40 GB SSD, Ubuntu 24.04 and recorded kernel. One site per VM for all reported capacity figures. |
| Client workstation | RTX 4090 with driver/GPU utilisation captured; Pop!_OS COSMIC Wayland and Fedora KDE Plasma Wayland; Windows 11; supported macOS; current Chrome and Firefox. |
| Mobile | Physical Android devices with and without Google services and physical iPhones; record model, OS, battery state, app build and whether call is embedded/native/labs. Emulators are separate evidence only. |
| Network | Local bridge; clean, 50 ms RTT, 1% loss, 3% loss with 30 ms jitter. Record netem and actual RTT/loss/jitter. |
| Media | Start with Element defaults: VP8, 720p30/1.7 Mbit/s camera and 1080p30/5 Mbit/s screen; Opus with matched audio bitrate. Conch uses the matching 1080p30 setting. Additional 4K60 is Conch-capability-only unless Matrix is explicitly configured equivalently. |
| Tools | `pidstat`, cgroup memory/RSS/PSS, `smem`, `iostat`, `du`, nftables counters, `tc netem`, WebRTC `getStats`, LiveKit metrics, `perf`, GPU telemetry, `adb dumpsys batterystats`, and sanitised server/client logs. |
| Matrix variants | (a) Synapse monolith + PostgreSQL + Element Web; (b) + MatrixRTC `lk-jwt-service` + LiveKit + TURN; (c) + MAS; (d) worker/Redis only as a separately labelled scaling case. |
| Conch variants | `conchd` + Caddy; optional LiveKit with the matched codec/TURN configuration. Search remains built into SQLite. |
| Load | 50 synthetic chat users at 10 msg/s for 15 min; 10 and 25 voice speakers, with 50 only as an explicitly labelled stress case, never a vendor-claim validation by default. |

### A3. Cases

Every result cell is **not run**.

| ID | Case and method | Metrics / comparison rule | Result |
| --- | --- | --- | --- |
| B1 | Cold start and idle, five repetitions per variant, 10 min with samples every 10 s | Time to healthy; per-process and total RSS/PSS/cgroup memory, CPU, whole-VM use; with/without RTC and MAS | **not run** |
| B2 | Synthetic chat load, clean then impaired network | RSS/CPU, p50/p95 send-to-receive, disk growth, queue/backlog and error rate; target p95 <250 ms only on clean profile | **not run** |
| B3 | Disk and egress during B2/B5/B13/B15 | Bytes on disk and bytes out per hour per site and component; report only | **not run** |
| B4 | Restart and one supported upgrade, with backup/restore | Downtime, migration time, data integrity and rollback; any unexplained loss fails | **not run** |
| B5 | Concurrent voice with matched codec/bitrate and synthetic real-audio file | Server CPU/RSS, actual mouth-to-ear latency/jitter/loss, concurrent chat/voice, reconnect; report 10/25 and optional stress 50 separately | **not run** |
| B6 | Five-second network cut and server restart | Time to intelligible audio, median/p95, first/last packet and recovery state | **not run** |
| B7 | Screen share with a repeatable game-like clip and audio fixture | Actual capture/encoded/received/rendered FPS, resolution, bitrate, latency, GPU/CPU and audio share; observed vs configured side by side | **not run** |
| B8 | COSMIC/KDE Wayland PTT and share audio, keyboard and Mouse 4 with another app focused | Key-to-transmit latency and safe stop in 20/20 trials; target start <150 ms; current Element PTT is unknown, so N/A is allowed | **not run** |
| B9 | Ten independent server profiles per product | Restore after app restart, switch latency, one notification from each inactive server exactly once, no cross-server content/credential leak | **not run** |
| B10 | Keyring locked/absent/restarted at start and mid-session, five repetitions each | No saved sign-in or recovery secret deleted; clear error and successful restoration; Matrix verification state retained | **not run** |
| B11 | Desktop client, ten-server profile | Startup time, 10-min idle RSS/CPU, input-to-paint switch time | **not run** |
| B12 | Physical Android and iOS lifecycle: background, lock, force-stop as documented, reconnect, battery and notification isolation | Battery/hour, notification delay/duplication, mic/camera released and no transmit while locked, reconnect; emulator never substitutes | **not run** |
| B13 | One/two/three Synapse sites with the same synthetic federated rooms, then one site offline and restored | Per-site CPU/RSS/Postgres/disk/egress, join/backfill time, event convergence/duplicates/loss, state growth vs non-federated B1–B3 | **not run** |
| B14 | E2EE multi-device: verified/unverified devices, backup offline restore, new invitee with history on/off, key change and media access | Recovery success/failure and UX time; only shareable history decrypts; unverified device excluded as documented; authenticated/legacy media outcomes; metadata kept separate | **not run** |
| B15 | MatrixRTC with two/three sites and matched SFU policy | Actual SFU selected and upload path, token privilege, remote publish allow/deny, E2EE media stats, SFU loss, delayed leave and membership revocation | **not run** |
| B16 | Backup/export/migration and degraded-node recovery for Synapse and Conch | Same-server-name restore integrity, media/key recovery, rollback support and downtime. Server-name change is expected unsupported, not silently “passed” | **not run** |

### A4. Cleanup, cost and reporting

Destroy all VMs/volumes, synthetic accounts, push registrations and local profiles; revoke test
keys; record cleanup. Cost is host time on local VMs. Any approved cloud host is a separate owner
decision with a quoted daily cap before provisioning. Report component-level and whole-system
figures, raw sanitised samples, configuration, and every unsupported/N/A/unknown case. Do not
publish credentials, room keys, real user content, hostnames or IP addresses.

### A5. What this protocol cannot establish

It cannot measure Element Cloud, Synapse Pro internals, matrix.org operations, public-federation
capacity, real-world room diversity, or vendor-specific production tuning. A small synthetic
federation is not the public Matrix network, and one workstation/phone model is not universal
hardware evidence. No claim in this report depends on having run this protocol.

## Parent synthesis input for #2141 / #3016

[I] The reusable contributions are: (1) a version-pinned Matrix protocol-versus-implementation
map; (2) explicit E2EE/metadata and bot-consent boundaries; (3) a current MatrixRTC/LiveKit
deployment inventory; (4) an independently non-federated vs federated cost protocol; (5) R1–R15
with existing-issue mappings and intentional non-goals; and (6) disconfirming evidence on call
capacity, PTT, share audio and identity portability. This report should be cited back to #2145
and the parent synthesis rather than treated as approval to dispatch architecture work.
