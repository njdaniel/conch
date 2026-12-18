# Competitive synthesis: evidence schema and comparison matrix (INTERIM)

> **INTERIM — not the final synthesis and not a roadmap.** Issue #3016 (parent #2141) ·
> desk synthesis, 2026-12-17. This document covers the evidence schema (workstream 1), a
> source-linked comparison matrix, the benchmark methodology table, a provisional
> opportunity register and the list of what is missing. It makes no roadmap change, approves
> no implementation and dispatches nothing. Positioning, the prioritised roadmap and the owner
> decision register (workstreams 4–6) wait for the benchmarks, independent verification and
> Nick's approval. Every judgement here is **inferred** from the eight reports and is open to
> revision when evidence arrives.

## Inputs and pins

| Report | Issue | State at synthesis time | Snapshot (SHA-256 prefix of the file read) |
| --- | --- | --- | --- |
| [Fluxer](fluxer-competitive-analysis.md) | #3013 | Merged on `main` | `b159c2e4f605` |
| [Stoat](stoat-competitive-analysis.md) | #2140 | Open PR #3061; file matches its head | `a077118b0450` |
| [Sharkord](sharkord-competitive-analysis.md) | #3015 | Open PR #3069; file matches its head | `c487874b438a` |
| [Backspace](backspace-competitive-analysis.md) | #3014 | Open PR #3067; file matches its head | `5269fb80e638` |
| [Discord](discord-competitive-analysis.md) | #2142 | Open PR #3059; file matches its head | `5ba5a07071d1` |
| [TeamSpeak](teamspeak-competitive-analysis.md) | #2143 | Open PR #3063; file matches its head | `1304a6b724d9` |
| [Mumble](mumble-competitive-analysis.md) | #2144 | Open PR #3060; file matches its head | `c253245ecee5` |
| [Matrix and Element](matrix-competitive-analysis.md) | #2145 | Open PR #3065 (head `1d8a64dc`) | `409935939b18` |

The seven unmerged reports were first read on 2026-12-17 at about 16:40 UTC; all seven are
now open PRs, and the hashes above are the files at those PR heads. Only Matrix changed since
the first read (four MSC lines that no cell here cites). Their links below resolve once each PR
merges. If a report changes again before it merges, re-check the cells that cite it; the hash
identifies the version used here.

**Conch baseline.** Released: `v0.1.0-alpha.32` (`b1084dd6`, [changelog](../../CHANGELOG.md#010-alpha32---2026-12-15),
[README](../../README.md#what-you-can-use)). Main: `7fff976c` (2026-12-17), the pin used by
seven of the eight reports. The Fluxer report pins main `8019e687` for desk research, and its
run 1 measured a `main` build at `76d302e5` stamped for the benchmark, not a tagged release.
Conch cells below use the released state unless they say "main" or "planned". Every Conch
**meas** cell comes from that `main` build.

**Independent verification: none yet.** No technical claim in the eight reports or in this
synthesis has had the independent (Codex or equivalent) verification #3016 requires. Cells
carry each report's own claim and evidence type.

**What the report reviews could not verify.** Each report PR has had a spot-check review. These
sources could not be fetched or rendered, so the figures from them stay **unverified** here
until someone re-reads them by hand:

- *Discord (#3059):* the support.discord.com pages (Go Live help, Nitro FAQ, Boost FAQ, file
  limits): the 720p30 base, boost thresholds and voice caps, file tiers and the Classic ceiling.
  They feed the area 1 Discord note and conflicts 5 and 9.
- *TeamSpeak (#3063):* the support pages behind the TS3 licence and Communities prices and the
  free 32-slot TS3 tier (the report's T9a, T10, T11). They feed the area 8 TeamSpeak cell. The
  TS6 beta's 32-slot licence was verified and is a different figure.
- *Matrix (#3065):* element.io pricing (S47) and the 40,000-staff case study (S58), which both
  render client-side. They feed the area 8 Matrix cell and note.

## Workstream 1: evidence schema

### Record fields

Every comparison cell, benchmark row and opportunity should be traceable to a record with
these fields. Fields marked **required** must be filled or explicitly marked `unknown`.

| Field | Required | Meaning and allowed values |
| --- | --- | --- |
| Product | yes | Fluxer, Stoat, Sharkord, Backspace, Discord, TeamSpeak, Mumble, Matrix/Element or Conch |
| Edition / lane | yes | The distinct thing measured or documented. Examples: Fluxer hosted vs self-host; Stoat hosted vs packaged self-host vs upstream release pair; TS3 stable, TS3 server beta, TS6 beta, TS6 Communities; Discord free vs Nitro vs boosted guild; Mumble upstream vs third-party client or host; ESS Community vs Pro; Conch Core release vs main vs Cloud direction |
| Source | yes | Link to the report section, and through it to the primary source |
| Date read | yes | Date the primary source was read (all eight reports: 2026-12-16 or 2026-12-17) |
| Version / commit | yes | Release tag, commit, image digest or store build; `unknown` for SaaS revisions |
| Client | where relevant | Browser and version, desktop shell, native helper, mobile app, PWA, CLI |
| OS / platform | where relevant | Including compositor (COSMIC, KDE Plasma, GNOME), Wayland or XWayland, Windows build, Android with or without Google services, iOS |
| Configuration | where relevant | Tier or entitlement, enabled services (voice, search, TURN), quality settings, licence cap |
| Status | yes | One of the five statuses below, or one of the two cell markers |
| Evidence type | yes | One of the four types below |
| Physical or emulated | for runs | A simulator or emulator result never stands in for a device |

### Status

| Status | Abbreviation | Definition | How report terms map to it |
| --- | --- | --- | --- |
| Shipped | **S** | Available in a published release or the live service, per a documented source | "Shipped", "Shipped (alpha)", "Released alpha", "Shipped setting" (a setting is shipped; its output is not thereby measured) |
| Preview | **Pv** | Published but explicitly limited: technical preview, public beta, early access, TestFlight, opt-in subset, staged rollout | "Technical preview", "Public beta" (TS6), "early access" (Stoat Play), "Partial" where the report means a limited release |
| Planned | **Pl** | A dated or tracked intention that has not shipped: roadmap, open issue, open PR, design, ADR draft | "Planned", "In development", "main only" (Conch code on main but not released) |
| Unsupported | **Un** | A source explicitly excludes it, or the selected architecture does not offer it | Only with an affirmative source. Missing documentation is never "unsupported" |
| Unknown | **?** | The report searched and could not settle it | "Unknown", "U", "Not found" (Fluxer's searched-and-absent label) |

Two cell markers sit beside the statuses:

- **n/c (not covered):** the report makes no statement either way. This is different from
  unknown, and nothing is inferred from it.
- **N/A:** the capability or metric does not apply to the deployment model (for example
  server metrics for a SaaS product, or self-hosting for Discord).

"Partial" is used by the Discord, TeamSpeak, Mumble and Matrix reports with slightly different
meanings (a preview, a subset of platforms, or a rollout). This synthesis records it as the
underlying status with the qualifier in words, for example "S (some platforms)".

### Evidence type

| Type | Abbreviation | Definition | Report labels that map to it |
| --- | --- | --- | --- |
| Documented | **doc** | A primary source states it: vendor page, release note, operator doc, spec, or code at a pinned revision. Source code shows the code exists, not that it works or performs | Fluxer [Vendor], [Source], [Conch]; Stoat/Sharkord/Backspace "Documented" (project, docs, source); Discord D; TeamSpeak/Mumble "Documented" (D, D source, D provider); Matrix [D:S…], [C] |
| Observed | **obs** | Behaviour exercised in an approved run for the report (pass/fail, functional) | Only Fluxer run 1 (B9 restore, B10 keyring outage). Every other report: none |
| Measured | **meas** | A quantitative result from an approved run under the benchmark protocol, with pins and raw data | Fluxer run 1 (B1, B9 switch latency); the #2141 B1 runs for Stoat and Sharkord ([B1][b1-2141]). Every other report: none |
| Inferred | **inf** | The report's or this synthesis's judgement, comparison or proposal | Fluxer [Assessment]; others "Inferred", I |

A vendor's own performance or adoption figure is **doc**, never **meas**. Where a report's
"Observed" is a project's own earlier test (for example Conch's single COSMIC XWayland PTT
check), it is **doc** with that test's original scope.

### Aligned capability definitions

Each area has a fixed set of sub-capabilities, in the order the matrix cells use. A cell
records status and evidence type per sub-capability.

1. **Voice and streaming:** (a) group voice in channels; (b) global push-to-talk that works
   with another app focused on Linux Wayland, by any documented path (portal, compositor
   forwarding, XWayland), noting which; (c) screen share with its own audio track. An
   advertised maximum (for example "4K120") is recorded as a setting, never as delivered quality.
2. **Authentication and session persistence:** (a) MFA (TOTP or equivalent) for ordinary
   accounts; (b) passkeys or WebAuthn; (c) one desktop client keeping several independent
   servers or accounts signed in across restarts. Topologies differ and must stay labelled:
   independent origins (Conch, Fluxer, Sharkord, Mumble favourites), same-origin accounts
   (Stoat), one identity across many guilds (Discord), home plus federated remotes
   (Backspace), separate profiles (Element Desktop).
3. **Mobile and background:** (a) native apps in a public store; (b) documented behaviour when
   backgrounded or locked during a call, including that the microphone is released;
   (c) push notifications when the app is closed. Emulator evidence does not count for (b).
4. **Permissions and moderation:** (a) roles with per-channel overrides; (b) moderation
   actions (kick, ban, timeout, reports); (c) audit of privileged actions or an
   effective-permission preview.
5. **Federation and privacy:** (a) server-to-server federation; (b) end-to-end encryption for
   messages or media, naming which; (c) who can read content (operator, receiving servers,
   vendor). Federation and E2EE are separate decisions and are never combined in one status.
6. **Bots, AI and MCP:** (a) a bot or integration API; (b) an agent surface with scoped
   identity, approvals and audit (MCP or equivalent); (c) built-in AI or translation features.
7. **Hosting and operations:** (a) server processes required for chat plus voice; (b)
   packaged backup, upgrade and rollback; (c) desktop auto-update; (d) measured idle
   footprint. SaaS products are N/A for (a), (b) and (d).
8. **Business model:** (a) licence; (b) paid tier or revenue model; (c) any published adoption
   figure, kept as **doc** and never compared across products as if it were the same metric.

## Comparison matrix

One row per area, sub-capabilities in the order defined above, separated by " / ". The § link
goes to the report section the cell came from. Details and qualifications follow in the
area notes below the table.

| Area | Conch | Fluxer | Stoat | Sharkord | Backspace | Discord | TeamSpeak | Mumble | Matrix/Element |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 1 Voice & streaming | S doc / Pv doc / Pv doc [§][c-use] | S doc / S doc / S doc [§][fx-m] | S doc / S doc / ? doc [§][st-v] | S doc / S doc / S doc [§][sh-m] | S doc / S doc / S doc [§][bs-m] | S doc / S doc / S doc † [§][dc-m] | S doc (TS3) / Pv doc (TS6) / Pv doc (TS6) [§][ts-m] | S doc / ? doc / Un doc [§][mu-m] | S doc / ? doc / S doc (some platforms) [§][mx-m] |
| 2 Auth & sessions | S doc (operator) / Pl doc (#3035) / S doc + meas (main build) [§][fx-b9] | S doc / S doc / S doc + obs (B10, one instance) [§][fx-a] | S doc / ? / S doc (same-origin); cross-instance Pl doc [§][st-m] | n/c / n/c / S doc [§][sh-id] | ? / ? / S doc [§][bs-m] | S doc / S doc / S doc [§][dc-m] | Pv doc (TS6) / ? / S doc [§][ts-m] | ? / ? / S doc [§][mu-m] | S doc (via IdP) / ? / S doc (Android) [§][mx-m] |
| 3 Mobile & background | Pv doc / S doc (browser) / Pv doc [§][c-use] | S doc / ? / S doc [§][fx-sr] | Pv doc / ? / S doc [§][st-m] | Pl doc / ? / ? [§][sh-m] | Pl doc / ? / ? [§][bs-m] | S doc / ? / S doc [§][dc-m] | S doc (TS3 only) / ? / ? [§][ts-m] | S doc (third-party) / ? / ? [§][mu-m] | S doc / ? / S doc [§][mx-m] |
| 4 Permissions & moderation | S doc / S doc / S doc [§][c-use] | S doc / S doc / n/c [§][fx-a] | S doc / S doc / S doc [§][st-m] | S doc / S doc / ? [§][sh-m] | S doc / S doc / n/c [§][bs-m] | S doc / S doc / S doc [§][dc-m] | S doc / S doc / ? [§][ts-m] | S doc / S doc / ? [§][mu-m] | S doc / S doc / S doc (Pro) [§][mx-m] |
| 5 Federation & privacy | Un doc ([charter][c-charter]) / Un doc / operator doc [§][c-trust] | Pl doc / Pl doc / operator (inf) [§][fx-sr] | Un doc / ? / operator doc [§][st-m] | ? / Un doc / operator doc [§][sh-m] | S doc / ? / receiving servers doc [§][bs-fed] | N/A / S doc (media) / vendor doc [§][dc-arch] | ? / Pv doc (TS6 chat) / ? [§][ts-m] | ? / Un doc / operator doc [§][mu-m] | S doc / S doc / servers see metadata doc [§][mx-e2ee] |
| 6 Bots, AI & MCP | S doc / S doc / S doc [§][c-use] | S doc / ? doc / Un doc [§][fx-a] | S doc / ? / ? [§][st-m] | S doc / ? / ? [§][sh-plug] | ? / ? / ? [§][bs-m] | S doc / ? / Pv doc [§][dc-m] | S doc / ? / ? [§][ts-m] | S doc / ? † / ? [§][mu-biz] | S doc / ? / ? [§][mx-m] |
| 7 Hosting & ops | 1 process + opt. LiveKit doc / S doc / Pl doc / meas (main build) [§][fx-b1] | supervisor bundle doc / S doc / S doc / meas [§][fx-b1] | multi-service doc / ? / ? / not run [§][st-ops] | 1 binary + worker doc / S doc / S doc / not run [§][sh-ops] | 1 process + opt. SFU doc / S doc / S doc / not run [§][bs-ops] | N/A / N/A / S doc / N/A [§][dc-m] | 1 binary doc / S doc / ? / not run [§][ts-arch] | 1 process doc / S doc / S doc / not run [§][mu-arch] | multi-service doc / S doc / S doc / not run [§][mx-rtc] |
| 8 Business model (all doc) | AGPL-3.0 / none (Cloud undecided) / none [§][c-use] | AGPL / per-user hosted tier / registrations (doc) [§][fx-sum] | AGPL / donations, ? / ? [§][st-ops] | MIT / ? / ? [§][sh-m] | AGPL + commercial licence / negotiated / opt-in instance count (doc) [§][bs-adopt] | proprietary / subscriptions, boosts / DAU (doc) [§][dc-biz] | proprietary / slot licences, hosted plans (doc, unverified) / store install band (doc) [§][ts-price] | BSD-3 / none upstream / ? [§][mu-biz] | AGPL or commercial / enterprise tiers, no public price (doc, unverified) / case study (doc, unverified) [§][mx-biz] |

† marks a cell whose report records conflicting or scope-changing evidence; see the notes.

### Area notes

**1 Voice and streaming.**

- *Conch:* browser voice and share are released with LiveKit; native desktop voice and PTT are
  technical previews; global PTT was verified through XWayland on one COSMIC system, and the
  GlobalShortcuts portal path is planned (#2659); Linux share sound is a preview with a
  documented wrong-source and echo caveat; Windows cannot send a share
  ([README](../../README.md#technical-preview)). Share settings go up to Source/4K at 60 fps
  (a setting, not a measurement).
- *Fluxer:* Wayland PTT via GNOME/KDE/Hyprland shortcuts and share sound on three desktop OSs
  are vendor-documented; 4K120 is an advertised limit; its Rust/QUIC/DAVE media stack is
  planned with no public code ([shipped vs roadmap][fx-sr]).
- *Stoat:* PTT and portal shortcuts ship in web v0.19.0 with desktop v1.7.0, but the pinned
  self-host recipe serves an older renderer, so self-hosted eligibility differs from upstream
  ([join and reconnect][st-v]). Per-OS share-audio availability is unknown.
- *Sharkord:* global hold-to-talk works only on the Wayland portal path; the non-portal
  desktop shortcut is press-only, which the report marks unsupported for hold-to-talk
  ([media][sh-media]).
- *Backspace:* 4K/120 is an operator-enabled request; a clean instance allows up to 1080p60
  ([media][bs-media]).
- *Discord:* † the November 2026 engineering post documents Wayland PTT and whole-desktop sound,
  while the June Go Live help still excludes Linux audio. The report keeps the conflict open
  ([entitlements][dc-ent]). Quality depends on Nitro tier and guild boost.
- *TeamSpeak:* TS3 is the shipped lane; TS6 (direct calls, P2P share, Wayland hotkeys, per-app
  share audio) is a public beta. TS6 share does not work inside a TS3 server channel.
- *Mumble:* screen and video share are unsupported upstream (protocol proposal in development);
  third-party clients and hosts add them on their own trust boundary. Wayland global shortcuts
  default off at the pin; a working press/release path is unknown ([native audio][mu-audio]).
- *Matrix:* current Element Call PTT status is unknown (a 2022 beta had walkie-talkie mode);
  share audio is "on some platforms"; defaults are 720p30 camera and 1080p30 share.

**2 Authentication and session persistence.**

- *Conch:* operator TOTP and kept desktop sign-ins with step-up are released; optional member
  MFA is planned (#2989); OIDC is planned (#24); passkeys were deferred in the onboarding
  decision (ADR-009, per the Discord report) and are now planned in #3035, with its design
  (#3057) and ADR-025 (Proposed, #3058) open as PRs. Run 1 measured a `main` build:
  10 of 10 servers restored without a password in five restarts, switch latency median
  1,232 ms (p95 1,315 ms), no cross-server leak, and B10 passed 20/20
  ([B9][fx-b9], [B10][fx-b10]). Packaged desktop accepts only its matching server release.
- *Fluxer:* TOTP, WebAuthn, backup codes and OIDC are in source; the desktop keeps up to 1,024
  accounts on independent instances (doc; Fluxer's B9 was not run). B10 observed with **one
  instance**: the sign-in survived every keyring scenario, which shows it does not depend on the keyring; whether tokens are encrypted at
  rest is **not verified**.
- *Stoat:* same-origin multiple accounts shipped in web v0.17.0; cross-instance switching is
  an open PR.
- *Sharkord:* per-server Electron partitions, auto-login on by default, optional OIDC; MFA is
  not covered by the report; OS-vault protection is unknown ([identity][sh-id]). One install
  hosts one community: several communities per install is **Un doc** (Sharkord FAQ, "One
  instance is one server", per the #3069 review; the report at its current head still says
  unknown). The desktop aggregates separate installs.
- *Backspace:* sessions are 30-day JWTs; remote accounts are origin-bound tokens in client
  local storage; MFA, WebAuthn and SSO are unknown.
- *Discord:* up to five accounts in the desktop switcher; ten independent instances is N/A.
- *TeamSpeak:* key-pair identities and bookmarks; myTS TOTP is TS6-only (the TS3 clients are
  excluded).
- *Mumble:* certificate identity and favourites; one active server per desktop process.
- *Matrix:* MFA and passkeys depend on the OIDC provider behind MAS; built-in WebAuthn is
  unknown; new-session verification is mandatory by default in Element Web/Desktop.

**3 Mobile and background.** No report observed lock or background behaviour on a physical
device; B12 is not run everywhere. Store apps: Fluxer (Play and App Store), Discord, Element X
and TS3 are shipped; Stoat Android is early access and its iOS is a closed TestFlight with
the PWA as public route; Sharkord and Backspace plan native apps; TS6 phones are explicitly
unavailable; Mumble has only third-party Android/iOS clients (upstream iOS unmaintained);
Conch has a signed Android APK preview (voice and camera, chat in the browser) and iOS in
Simulator CI only. Discord documents mobile browser as unsupported.

**4 Permissions and moderation.** Every product ships roles and moderation in some form. The
differences that matter for Conch are explainability and audit: Stoat ships view-as-role,
Discord ships an audit log and AutoMod, TeamSpeak's and Mumble's effective precedence in
current builds is unknown, Sharkord's v0.0.34 fixed role-escalation and channel-access bugs,
and Matrix's compliance audit is a Pro feature. Conch's explicit message audiences and
approval audit are released; effective-permission preview is in Permissions V2 (#2265),
timeouts (#1840) and reports (#1841) are open.

**5 Federation and privacy.** Only Matrix ships both federation and E2EE (rooms and calls by
default in Element), with metadata still visible to servers ([E2EE][mx-e2ee]). Backspace ships
peer federation for social and DM traffic; receiving servers store relayed DMs readable to
their operator, and the report infers its stock call path does not enable LiveKit E2EE
([federation][bs-fed]). Discord's DAVE covers eligible call and stream media, not text.
Fluxer plans both. Sharkord and Mumble explicitly do not offer E2EE. Conch excludes both by
charter ([trust and security][c-trust]); #758 is icebox research.

**6 Bots, AI and MCP.** No report found a governed, in-conversation agent surface equivalent
to Conch's MCP principals with approvals and audit. † The Mumble report documents a
third-party Mumble host (MumbleMe) offering an OAuth MCP admin connector with scoped
permissions and dashboard approval for some actions ([business][mu-biz]). That is hosted
administration, not agent participation in conversations, but it means "MCP with approvals"
alone is not unique. Fluxer was searched for MCP and nothing was found; its vendor stance
rejects generative AI on user content. Matrix's reviewed sources show no native MCP; the
report warns against claiming Matrix lacks AI. Sharkord's plugins run in-process with the
server's access ([plugins][sh-plug]).

**7 Hosting and operations.** Fluxer, Stoat, Sharkord and Conch have measured idle footprints,
each from runs on one contended host against a `main` build of Conch. Idle with voice and
search, Fluxer used about 4.4 times Conch's PSS (540 vs 123 MiB) and 5.3 times its cgroup memory
([B1][fx-b1]). In the #2141 runs ([B1][b1-2141]), Stoat's stock recipe (voice always on) used
6.9 times the PSS of Conch with voice (842 vs 122 MiB) and 46 times its idle CPU (13.4 % vs
0.29 % of one core), most of it
likely MongoDB's and RabbitMQ's stock healthchecks; its containers also made 3,443 outbound
attempts in 2 h, rejected by the run's egress lock. Sharkord's one container used 0.79 times
Conch-with-voice's PSS (95.5 vs 121.4 MiB), with no TLS proxy where Conch's figure includes
Caddy.
Everything else is structural or vendor-stated: Stoat runs MongoDB, Valkey, RabbitMQ, an S3
store and LiveKit beside its services; Matrix production needs PostgreSQL, and workers add
Redis, MatrixRTC adds LiveKit and `lk-jwt-service`; Sharkord bundles a mediasoup worker whose
death exits the server; TeamSpeak and Mumble run one server process; a fair Mumble comparison
must include Conch's LiveKit process for voice.

**8 Business model.** Figures are vendor statements of different kinds and are not
comparable: Fluxer "over one million cumulative registrations"; Discord "more than 90 million
daily active users as of Q2 2026"; TeamSpeak's TS3 Android "1M+ installs" store band; Backspace
84 opt-in reporting instances and 5,587 cumulative downloads; Matrix a 40,000-staff case study
(**unverified**: the #3065 review could not render S58, nor the S47 pricing page behind the
Matrix tier cell). TeamSpeak's TS3 and Communities prices are likewise unverified (#3063).
No report found revenue, retention or profitability for any product. Conch Core is free
AGPL with no per-user paywall (#1817); Conch Cloud is an undecided optional direction.

## Conflicts and definition differences between reports

These are kept visible rather than reconciled.

1. **Benchmark case numbering collides.** TeamSpeak uses B13 for organised gaming routing and
   B14 for an administration and switching rehearsal; Mumble uses B13 for positional cues and
   B14 for whisper, monitor and priority; Matrix uses B13 for federation sites, B14 for E2EE
   multi-device, B15 for MatrixRTC multi-site and B16 for backup and migration. See the
   provisional extension IDs in the methodology section.
2. **"Multi-account" means five different topologies** (area 2 definition). B9 results from
   different topologies are not one comparison: Stoat same-origin accounts, Discord guilds on one
   identity plus a five-account switcher, Backspace home plus remotes, Mumble sequential
   favourites, independent origins for Conch, Fluxer and Sharkord.
3. **B8 PTT threshold is defined three ways.** Fluxer: transmit starts within 150 ms in 20 of
   20 trials. Mumble: p95 at or under 150 ms key to first sound. TeamSpeak: local transmit
   within 150 ms, audible onset reported separately. Stoat adds handling for the configured
   release delay. "Transmit starts" (local) and "first audible at the receiver" differ by the
   network and jitter buffer.
4. **Network impairment is applied differently.** Stoat shapes both directions; Mumble shapes
   only the sender-to-server leg; Discord shapes only the controlled client link; TeamSpeak
   shapes symmetrically at the gateway. Results under "1% loss" are not comparable across these.
5. **B7 first operating point differs.** Discord starts at 720p30 (its free tier); Matrix at
   Element's 1080p30/5 Mbit/s default; Stoat at matched 720p30 and 1080p30; Fluxer at 1080p60
   and 4K60; Backspace proposes a full grid to 4K120 with 1, 4 and 9 viewers; Mumble proposes
   H.264 or VP8 at 8 and 20 Mbit/s.
6. **B2 fixtures differ.** Fluxer: 50 users, 10 msg/s, 15 min. Discord adds a 10,000-message
   seed of 256 bytes and a 64 KiB attachment a minute; Stoat seeds 1,000 messages in each of
   ten channels and a 1 MiB attachment; TeamSpeak adds 25-user and 10-user rows because the
   TS6 beta licence caps at 32 slots and uses a 10 MiB attachment; Mumble uses 1/10/49 fan-outs.
7. **Passkeys: a design question for #3035.** The issue Fluxer R6 asked for exists (#3035,
   design #3057, ADR-025 Proposed #3058). Matrix R9 recommends delegating MFA and passkeys to an
   identity provider through OIDC (#24) before any native mechanism. Which comes first is for
   #3035's design review to settle.
8. **Webhooks.** Fluxer R11 proposes a new issue for Discord/Slack-style incoming webhooks;
   #3036 already covers it (Sharkord and Discord reports cite it). No new issue is needed.
9. **Discord's own sources conflict** on Linux share audio (June help vs November engineering)
   and on the legacy Nitro Classic ceiling (1080p60 vs grouped with Nitro).
10. **Vendor figures against observation.** Fluxer's "about 550 MiB idle" holds for PSS
    (540 MiB) but is low for RSS (699) and cgroup memory (755). Element Call's capacity claims
    (about 50 Community / 200 Pro in 2026; 500 on one VPS in 2025) are inconsistent with each
    other and are not used.
11. **Conch's released share settings are described differently.** Backspace says selectable
    through 1440p; the README lists 720p, 1080p and Source (up to 4K) at 15, 30 or 60 fps, with
    480p and 1440p only on a server with v3 share quality, and a default of Source at 60 fps.
    Use the README.
12. **Cited issues that are now closed.** Stoat cites #2632, #2557 and #1498 as live
    dependencies, Mumble cites #2638 and Discord #2910; all are closed. Their acceptance may
    be met or folded elsewhere; check before reusing them as dependencies.
13. **Cloud issue numbers are from a separate tracker.** Stoat, Discord, TeamSpeak and Mumble
    cite Cloud #16, #54, #55, #57, #60, #62, #78 and #79. These are not Conch Core issues, and
    none of the reports could read them.
14. **Conch pins differ.** Run 1 measured a stamped `main` build (`76d302e5`); desk sections
    pin alpha.32 and main `7fff976c` (Fluxer: `8019e687`). A release-pinned re-run is needed
    before any Conch number is quoted as a release property.

## Benchmark methodology

### Common protocol

The common protocol is Fluxer's B1–B12 ([Appendix A][fx-b]): disposable 2 vCPU / 4 GB / 40 GB
servers on the same hypervisor and Ubuntu 24.04 image; synthetic users only; four netem
profiles (clean, 50 ms RTT, 1% loss, 3% loss with 30 ms jitter); at least five repetitions
(ten for latency), median and p95 with raw data; advertised and observed values side by side.
All seven later reports adopt it and add an RTX 4090 Linux workstation for B7 and physical
COSMIC and KDE Wayland machines for B8.

**#2141 benchmark run.** Its committed evidence ([B1][b1-2141], PR #3075) covers **B1 only**,
for Stoat and Sharkord, each against its own fresh Conch VM (a `main` build, `7fff976c`) with an
egress lock and no STUN lookups. Mumble, Matrix and Backspace B1 were stopped at the run's
one-hour-per-case limit (each needs 1 h 50 min to 2 h 40 min); their setups are committed but
never executed. No other case was run. The B1 cells below are updated from that evidence only.

### Cases by product

"run 1" is the Fluxer report's run (2026-12-17). "not run" is literal. "N/A" gives the reason.
"+" lists what that report adds to the case.

| Case | Conch | Fluxer | Stoat | Sharkord | Backspace | Discord | TeamSpeak | Mumble | Matrix |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| B1 cold start, idle | run 1 and #2141 controls (main builds) | run 1 | #2141 (stock recipe, voice always on); + chat-only and release-skew lanes not run | #2141 (one container, voice built in); + no-call row (still contains the worker) not run | not run (#2141 stopped at its time limit) | server N/A (SaaS); client only | not run; voice intrinsic, no chat-only variant | not run (#2141 stopped at its time limit) | not run (#2141 stopped at its time limit); + variants a–d (RTC, MAS, workers) |
| B2 chat load | not run | not run | not run; + no-access subscriber | not run | not run | 50-user load N/A (provider terms); manual low-rate lane | not run; 50-user row N/A on 32-slot licence; + 25/5 and 10/2 rows | not run; history/search/files N/A upstream | not run |
| B3 disk, egress | not run | not run | not run | not run | not run | server N/A; client bytes only | not run | not run | not run |
| B4 restart, upgrade | not run | not run | not run; + restore from snapshot | not run; + v0.0.33 → v0.0.34 | not run; + v1.11.0 → v1.12.0 | server N/A | not run; no TS3 → TS6 path (excluded by vendor) | not run; 1.6 RC schema separate | not run |
| B5 concurrent voice | not run | not run | not run | not run | not run; + acoustic loop leg | capacity N/A; small consenting call only | not run; + organised 8- and 25-person groups | not run; + 1-talker sweep | not run; 50 only as labelled stress |
| B6 recovery | not run | not run | not run; + PTT held during cut | not run; + media-worker-only fault | not run | backend restart N/A | not run | not run; + forced TCP, USB/Bluetooth change | not run |
| B7 screen share | not run | not run | not run | not run | not run; + grid to 4K120, 1/4/9 viewers | not run; tier/boost strata | not run; TS3-channel share N/A | N/A upstream | not run |
| B8 Wayland PTT | not run | not run | not run | not run; + Bridge cohort | not run | not run; + Windows elevated app | not run | not run | not run; N/A allowed (Element PTT unknown) |
| B9 ten servers | run 1: restore, switch, leak; inactive notification not run | not run (ten instances did not fit the VM) | not run; no released ten-origin path, workaround cohort | not run; + positive notification control | not run; home + 9 peers cohort | ten instances N/A; ten guilds and five accounts instead | not run; licence may forbid ten servers | not run; favourites sequential | not run |
| B10 keyring outage | run 1: pass 20/20 | run 1: pass 20/20 (one instance) | not run; + revoked and expired sessions | not run; + browser-storage variant | not run | storage inspection excluded | not run | not run; certificate variant | not run; + verification state kept |
| B11 desktop client | not run | not run | not run | not run | not run | not run | not run; + accessibility | not run | not run |
| B12 mobile lifecycle | not run | not run | not run | not run | not run | not run | not run | not run | not run |

All N/A entries above come from the reports' own procedures. Licence constraints: TeamSpeak's
TS6 beta server carries a 32-slot evaluation entitlement expiring 2027-02-01, and its terms
restrict use; Discord's terms rule out synthetic load against its service. Both need owner and
provider-terms clearance before any run.

### Extension cases (provisional IDs)

To avoid the numbering collision, this synthesis proposes extension IDs. The source reports
keep their own numbers; the mapping is the record.

| Proposed ID | Case | Source report and its ID | Products it applies to |
| --- | --- | --- | --- |
| E1 | Organised gaming routing: team talk, leader route, whisper, revoke under key hold | TeamSpeak B13 | TeamSpeak, Mumble, Conch (text nets now; voice V5 planned, N/A at alpha.32) |
| E2 | Administration and switching rehearsal: delegated tasks, effective permission, rebuild a channel tree | TeamSpeak B14 | All self-hosted |
| E3 | Positional cues with synthetic poses | Mumble B13 | Mumble only; Conch N/A (nets design excludes in-world 3D audio) |
| E4 | Whisper, monitor and priority delivery, wrong-recipient check | Mumble B14 | Mumble, TeamSpeak, Conch (full V5 N/A at alpha.32) |
| E5 | Federation: one, two and three sites, outage and backfill | Matrix B13; Backspace federation annex | Matrix, Backspace; outside the common ranking |
| E6 | E2EE multi-device, history sharing, media access | Matrix B14 | Matrix (and Discord media, client-only) |
| E7 | Multi-site SFU selection, remote publish, delayed leave | Matrix B15 | Matrix |
| E8 | Backup, export, migration and degraded-node recovery | Matrix B16 | All self-hosted |
| E9 | Comparable high-quality streaming grid | Backspace B7 grid | Products with matched codec and bitrate settings |

### Harmonisation proposals, not yet approved

- Adopt Sharkord's result labels across all runs: **unsupported**, **unavailable at matched
  setting**, **invalid** (broken instrumentation), **not run**, plus **N/A** and **unknown**.
- Define B8 as two metrics: key-down to local transmit, and key-down to first audible sound at
  the receiver on a common clock; keep the 20-of-20 safe-release rule.
- Add Sharkord's B9 positive control (an active-server mention must notify before inactive
  delivery is scored); run 1 found the notification sub-case untestable without it.
- Fix one impairment placement (both directions at a controlled gateway) and one B7 first cell
  (720p30 and 1080p30 at matched bitrate) before pooling results.

## Provisional opportunity register

**Provisional and inferred.** Deduplicated from the eight reports' recommendations. No
numeric score is given: support is the count of reports that make the recommendation, which is
a measure of agreement, not of value. Classes: **gap** (Conch is behind on a capability users
expect), **differentiator** (keep and protect), **benchmark deficit** (a claim that needs
measurement), **intentional difference** (a deliberate non-goal). This is **not** the final
roadmap: that needs the benchmarks and Nick's approval.

| # | Opportunity (deduplicated) | Class | Support (reports) | Existing Conch issues |
| --- | --- | --- | --- | --- |
| O1 | Keep sign-ins on ten independent servers through restart, keyring outage and upgrade; inactive-server badges; one notification per mention, from the right server | gap | 8 of 8 (FX R1, ST 3/7, SH 1, BS 1, DC 2/3, TS 2, MU 3, MX R1) | #2257, #2989, #2888, #2990 (closed), #2727, #2857 |
| O2 | Decouple desktop and server versions with negotiated compatibility | gap | 8 of 8 (FX R2, ST 8, SH 2, BS 2, DC 5, TS 4, MU 4, MX R2) | #2147, #2331 |
| O3 | Finish the authenticated desktop updater with rollback; Linux package repositories | gap | 8 of 8 (FX R3, ST 9, SH 2, BS 2, DC 5, TS 4, MU 4, MX R2) | #2895, #2974 (closed), #2522, #774 |
| O4 | Prove PTT release safety and recovery on physical COSMIC and KDE Wayland and Windows; portal path before wider raw input | differentiator (tactical PTT) and gap | 8 of 8 (FX R4, ST 1/4, SH 3, BS 3, DC 1, TS 1, MU 1, MX R5) | #2641, #2659, #771, #777, #1603, #922 |
| O5 | Share sound from the intended source with no call echo; truthful received quality; measure hardware encode before building any | gap and benchmark deficit | 8 of 8 (FX R8, ST 2/5, SH 3, BS 3, DC 1/6, TS 3, MU 2, MX R5) | #1999, #2592, #2639, #1614 |
| O6 | Store-grade Android lifecycle on physical devices, then the shared React frontend, then iOS | gap | 8 of 8 (FX R5, ST 6/12, SH 4, BS 5, DC 4/9, TS 6/8, MU 6, MX R4) | #2755, #2857, #1116, #1117, #2037, #3003, #3011 |
| O7 | Explainable delegation in Permissions V2: effective-permission preview, revocation while connected, timeouts and reports | gap | 7 of 8 (ST 11, SH 6, BS 4, DC 8, TS 5, MU 7, MX R8) | #2265, #2271, #2551, #1840, #1841 |
| O8 | Publish measured sizing, restore and recovery from B1–B6; lead positioning with footprint only if measured | differentiator (lightweight self-hosting) and benchmark deficit | 7 of 8 (FX R7, SH 5, BS 6, DC 10, TS 7, MU 8, MX R6) | #3016, #2335 |
| O9 | Governed agents, explicit audiences and self-hosted translation as the positioning; demonstrate invoke → approval → audit; server chatbots and webhooks inside that model | differentiator (governed agents/MCP) | 8 of 8 (FX R10/R11, ST 14, SH 7, BS 8, DC 11, TS 13, MU 12, MX R15) | #2915, #3036 |
| O10 | Layered voice nets with visible transmit target, monitoring, whisper and priority (V5), validated against TeamSpeak and Mumble routing | differentiator (tactical nets), currently text-only | 4 of 8 (BS 8, DC 15, TS 9, MU 5) | Roadmap V5 (no dedicated issue cited); #2641, #2265 as gates |
| O11 | Invite-to-first-message and first-call walkthrough as onboarding acceptance | gap | 4 of 8 (ST 10, DC 7, TS 10, MU 11) | #702, #1491, #1821, #2910 (closed) |
| O12 | Accessibility acceptance with real screen readers, keyboard and large text on devices | gap | 4 of 8 (DC 9, TS 8, MU 10, MX R10) | #3003, #2721 (closed) |
| O13 | Translation and captions with disclosure and consent; spoken translation later | differentiator | 4 of 8 (DC 13, TS 14, MU 14, MX R15) | #2501, #784, #785, #786, #2502 |
| O14 | Community export, restore and migration as one portability acceptance | gap | 4 of 8 (ST 13, DC 12, TS 11, MX R6) | #3017 |
| O15 | Cost optional Cloud from measured COGS; keep Core free of per-user paywalls; supporter pass idea | intentional difference and owner decision | 8 of 8 (FX R12, ST 15, SH commercial, BS 6, DC 14, TS 12, MU 13, MX R14) | #1817 |
| O16 | MFA and passkeys: native WebAuthn (Fluxer) or through an OIDC provider first (Matrix) — a design question for #3035 | gap, approach disputed | 2 of 8 (FX R6, MX R9) | #2989, #24, #3035 (design #3057, ADR-025 #3058) |
| O17 | Audit attachment authorisation on every read and cache path, including DMs, nets, whispers and removals | gap (security) | 1 of 8 (MX R3) | #2265, #2013 |
| O18 | Verified-device onboarding: session names, device trust and revocation | gap | 1 of 8 (MX R7) | #2257, #2989, #2888, #24 |
| O19 | Diagnostics that separate write acknowledgement, delivery, search indexing and media return | benchmark deficit | 1 of 8 (DC 10) | #3016 |
| O20 | Per-listener mute and volume applied in every client | gap | 1 of 8 (MU 9) | #2630 |
| O21 | Keep LiveKit; revisit media architecture only on repeatable B5–B8 evidence | intentional difference | 4 of 8 (FX R9, SH 8, MX R5/R13, TS short term) | ADR-004; #3016 |
| O22 | No native federation now; consider OIDC, multi-community (#3017) or an optional Matrix bridge first | intentional difference | 3 of 8 (BS 7, MX R11, FX what-not-to-do) | #758, #24, #3017 |
| O23 | Any E2EE work as a separate threat-model study, never bundled with federation | intentional difference | 1 of 8 (MX R12) | none (Matrix proposes a new research issue) |
| O24 | Positional audio: evaluate only, in Mumble, before any scope change | intentional difference | 2 of 8 (MU 15, TS 15) | none |
| O25 | Do not chase threads/forum/stage/polls parity before reliability | intentional difference | 1 of 8 (FX R13) | none |

Report abbreviations: FX Fluxer, ST Stoat, SH Sharkord, BS Backspace, DC Discord, TS TeamSpeak,
MU Mumble, MX Matrix. Numbers are each report's own rank or R-number ([FX][fx-o], [ST][st-o],
[SH][sh-o], [BS][bs-o], [DC][dc-o], [TS][ts-o], [MU][mu-o], [MX][mx-o]). Four counts include a
loose mapping: MX R8 in O7, DC 10 in O8 (also counted in O19), BS 8 in O10 and ST 13 in O14.
Without them the counts are 6, 6, 3 and 3 of 8; no class changes.

**What the register shows (inferred).** O1–O6 are named by all eight reports and all map to
existing alpha.33-path issues; none is a new feature track. No report recommends a media-stack
replacement, native federation or native E2EE now. The only proposed new issue is an E2EE
research issue (O23); the passkey proposal is already #3035 and the webhook proposal #3036.

## What's missing before the final synthesis

1. **Seven reports are not merged.** Merge or update Stoat, Sharkord, Backspace, Discord,
   TeamSpeak, Mumble and Matrix, then re-check every cell against the merged text and hash.
2. **Unverified sources.** Re-read by hand the Discord support pages, the TeamSpeak price pages
   and Matrix S47 and S58 (see [Inputs and pins](#inputs-and-pins)).
3. **Independent verification.** None yet. #3016 requires Codex or equivalent verification of
   technical claims and comparable metrics before anything is final.
4. **Benchmarks.** Run 1 (Fluxer and Conch: B1, B9 partly, B10) and the #2141 B1 runs (Stoat,
   Sharkord) exist, each on one contended host against a `main` build. Mumble, Matrix and
   Backspace B1 were stopped at #2141's time limit. B2–B8, B11 and B12 are not run for any
   product; Conch's inactive-server notification (B9) and Fluxer's B9 are not run.
5. **A release-pinned Conch re-run** (alpha.32 or alpha.33), so Conch numbers describe a release.
6. **Protocol harmonisation approval:** extension IDs, B8 metric definition, impairment
   placement, B7 first cell and B2 fixture, with owner sign-off before pooling results.
7. **Hardware and access:** physical COSMIC and KDE Plasma Wayland machines, Windows 11,
   an RTX 4090 and an AMD/Intel VA-API system, Android phones with and without Google services,
   and an iPhone through testers. Provider-terms clearance for any Discord or TeamSpeak lane.
8. **Unknowns that could change the ranking:** Fluxer token protection at rest; current Element
   PTT; Wayland PTT on COSMIC for every competitor; delivered (not advertised) share quality;
   lock-screen mic behaviour on every mobile client; TS6 effective permission precedence.
9. **Issue hygiene:** confirm the closed issues cited as dependencies (conflict 12) and decide
   whether the E2EE study (O23) becomes an issue (owner decision).
10. **Workstreams 4–6:** positioning and go-to-market, the phased roadmap proposal and the owner
   decision register are not started, by design.
11. **Licence reviews** for any reuse idea, per each report's licence section.

[c-use]: ../../README.md#what-you-can-use
[c-trust]: ../../README.md#trust-and-security
[c-charter]: ../adr/ADR-000-charter.md
[fx-a]: fluxer-competitive-analysis.md#architecture-map
[fx-sr]: fluxer-competitive-analysis.md#shipped-versus-roadmap
[fx-m]: fluxer-competitive-analysis.md#workstream-2-product-matrix
[fx-o]: fluxer-competitive-analysis.md#workstream-4-recommendations
[fx-sum]: fluxer-competitive-analysis.md#executive-summary
[fx-b]: fluxer-competitive-analysis.md#appendix-a-benchmark-procedure
[fx-b1]: fluxer-competitive-analysis.md#b1-cold-start-and-idle
[b1-2141]: competitor-benchmarks.md#b1-results
[fx-b9]: fluxer-competitive-analysis.md#b9-ten-servers
[fx-b10]: fluxer-competitive-analysis.md#b10-keyring-outage
[st-v]: stoat-competitive-analysis.md#join-devices-and-reconnect
[st-m]: stoat-competitive-analysis.md#workstream-3--product-and-distribution-matrix
[st-ops]: stoat-competitive-analysis.md#workstream-4--self-hosting-operations-and-economics
[st-o]: stoat-competitive-analysis.md#ranked-opportunities
[sh-ops]: sharkord-competitive-analysis.md#architecture-and-operation
[sh-media]: sharkord-competitive-analysis.md#media-capture-and-congestion
[sh-id]: sharkord-competitive-analysis.md#desktop-and-identity-trust
[sh-plug]: sharkord-competitive-analysis.md#plugin-sdk-and-governed-delegation
[sh-m]: sharkord-competitive-analysis.md#workstream-2--product-matrix-for-the-shared-comparison
[sh-o]: sharkord-competitive-analysis.md#highest-value-responses-and-roadmap-horizons
[bs-ops]: backspace-competitive-analysis.md#architecture-and-operation
[bs-media]: backspace-competitive-analysis.md#media-and-what-the-4k120-setting-does
[bs-fed]: backspace-competitive-analysis.md#federation-and-trust-boundaries
[bs-m]: backspace-competitive-analysis.md#workstream-2--product-matrix
[bs-adopt]: backspace-competitive-analysis.md#maturity-adoption-and-switching
[bs-o]: backspace-competitive-analysis.md#ranked-opportunities-and-roadmap-horizons
[dc-arch]: discord-competitive-analysis.md#workstream-1--public-architecture
[dc-m]: discord-competitive-analysis.md#workstream-2--product-matrix
[dc-ent]: discord-competitive-analysis.md#media-entitlement-and-platform-checks
[dc-biz]: discord-competitive-analysis.md#commercial-model-and-reach
[dc-o]: discord-competitive-analysis.md#workstream-4--ranked-opportunities
[ts-m]: teamspeak-competitive-analysis.md#product-and-feature-matrix
[ts-arch]: teamspeak-competitive-analysis.md#public-architecture-inventory
[ts-price]: teamspeak-competitive-analysis.md#pricing-and-deployment
[ts-o]: teamspeak-competitive-analysis.md#ranked-opportunities-for-2141-and-3016
[mu-arch]: mumble-competitive-analysis.md#architecture-and-trust-boundaries
[mu-audio]: mumble-competitive-analysis.md#native-real-time-audio
[mu-m]: mumble-competitive-analysis.md#workstream-2--product-matrix
[mu-biz]: mumble-competitive-analysis.md#business-deployment-and-adoption
[mu-o]: mumble-competitive-analysis.md#workstream-4--ranked-opportunities
[mx-m]: matrix-competitive-analysis.md#workstream-2-comprehensive-feature-matrix
[mx-e2ee]: matrix-competitive-analysis.md#e2ee-metadata-moderation-and-ai
[mx-rtc]: matrix-competitive-analysis.md#matrixrtc-status-and-operational-boundaries
[mx-biz]: matrix-competitive-analysis.md#current-commercial-model
[mx-o]: matrix-competitive-analysis.md#workstream-4-ranked-opportunities
