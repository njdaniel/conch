# Design: desktop updates (Linux, Windows, macOS)

- **Status:** Proposed, 2026-12-14, **for Nick**. This document authorizes nothing. No workflow, release, key, account, hosting or code changes with it. The decision it asks for is recorded as a draft ADR, `docs/adr/drafts/ADR-022-desktop-updates.md`, in its own PR.
- **Issue:** #2896, first child of the epic #2895. Children: #2897 (Linux APT), #2898 (Windows), #2899 (macOS), #2900 (shared UX), #2901 (release pipeline), #2902 (security and recovery), #2903 (acceptance and migration readiness).
- **Coordinates with:** #2331 and its R5 #2336 (channels, update metadata), #2522 (the ADR proposal for environments, channels and the update trust root), #2147 (independent versions and compatibility), #774 and #1595 (the Linux package), #780 and `windows-signing.md` (#901), #1751 and `macos-desktop.md`.
- **Goal (Nick, 2026-12-14):** Discord-like convenience. A person installs once, then gets reliable notifications and a low-friction, verified upgrade. Linux is OS-managed through a signed APT repository, with no silent root. Windows and macOS update in the app. Manual verified downloads stay as the fallback, and nothing bypasses the release gates. A minimal safe path is wanted before the **19 December migration**.
- **Reading note.** Line numbers are those of `main` at `1914b6f9` (2026-12-14). The release-engineering design is still on draft PR #2340 (`docs/design/release-engineering/00-design.md` and `04-deploy-and-distribution.md` on branch `issue-2331/principal`), so it is named by path, not linked, as ADR-019 does. Prices come from the repository's own decision records and carry their dates. Anything said from memory is marked **memory, not checked**.

## 0. Summary

1. **Today every desktop update is manual, by policy.** The policy is Q-D6-8 (#1595, Nick, 2026-11-09), with D1-8 and the Windows and macOS designs' "manual, verified first". Nothing in the app downloads anything. Integrity rests on `checksums.txt` and GitHub build attestations. No update metadata is signed, and there is no channel concept.
2. **The exact-tag gate is the hidden constraint.** A packaged desktop signs in only to the server releases it was built for (`desktop/main/compat.ts:8-10`, `:70-76`). An update that jumps past the person's server locks them out. Until #2147's negotiated admission (step 3b), an update must target **the version the active server runs**, not simply the newest.
3. **Trust comes from a signed channel feed,** never from a server. A small JSON feed per channel and platform is signed with an Ed25519 key kept **offline on Nick's workstation**. Signing a release into a channel *is* the promotion act. The app compiles in the feed's address and the public keys. It checks the signature, the channel, the expiry, a monotonic sequence and the version, then the file's SHA-256 and size. Only then does it act.
4. **Linux:** a signed APT repository, one suite per channel. Its metadata is hosted beside the feed, and its pool entries redirect to the attested GitHub release assets, so the bytes are the release's own bytes. The app never runs `sudo` or `pkexec`. It tells the person that the system updater will install the update, and its existing "replaced under a running app" notice (#1600) handles the restart.
5. **Windows and macOS:** an in-house verifier and installer hand-off in the Electron main process, with no new dependency. It waits on platform code signing: Azure Artifact Signing, USD 119.88 a year, for Windows; the Apple Developer Program, USD 99 a year, plus notarization and the #1751 release job, for macOS. Until then these platforms get the notice and the verified manual download.
6. **By 19 December:** an "update available" notice in the desktop app (#2900, phase 0). It reads the compiled-in GitHub Releases API, is server-aware, opens only the fixed GitHub release page and downloads nothing. It fits the existing manual policy, so it needs no new key, dependency or policy change. Linux APT by 19 December is a stretch. It is feasible only if Nick accepts the ADR, creates the key and chooses hosting by about 16 December. Windows and macOS in-app installs are not feasible by then.

## 1. Audit: what exists today

### 1.1 Packaging

| Platform | Artifact | Built by | Where |
| --- | --- | --- | --- |
| Linux x86_64 | `conch-desktop_<ver>_amd64.deb`; Debian version `0.1.0~alpha.N`, renamed with a dot for the asset (#2506) | `scripts/desktop-deb.sh` (`dpkg-deb --root-owner-group`; layout `:20-32`), job `desktop-deb`, `.github/workflows/release.yml:204-325` | attached to every `v*` release (102 MB for `v0.1.0-alpha.31`) |
| Windows x64 | `Conch-<ver>-unsigned-preview-setup.exe`, a per-user NSIS installer | job `desktop-windows`, `release.yml:327-488`; config `desktop/build/electron-builder.config.json:27-31,44-53`; per-user only, `desktop/build/installer.nsh:8-15` | attached to every `v*` release (130 MB) |
| macOS arm64 | `Conch-<ver>-arm64-unsigned-preview.dmg` | CI job `desktop-macos`, `.github/workflows/ci.yml:1011-1014`; config `electron-builder.config.json:32-43` (`identity: null`, `notarize: false`, `writeUpdateInfo: false`) | **CI artifact only, never released** (`docs/desktop/macos.md:1-12`); release job #1751 is a stub |
| Android | `conch-android-<tag>.apk` | `release.yml:534-647`, signed in `android-sign` | every release |

The app's bundled voice helper must report the app's own version. A release build refuses otherwise (`scripts/desktop-build.sh:22-25`; `release.yml:466-472` for Windows). The app's user data lives outside the install tree: `~/.config/conch-desktop` on Linux (`docs/design/linux-desktop.md:307`) and per-user `%APPDATA%` on Windows, where `deleteAppDataOnUninstall` is false (`electron-builder.config.json:50`).

### 1.2 Signing, attestation and checksums

- **Release attestation.** Only the `attest` job holds `id-token: write` and `attestations: write` (`release.yml:786-882`). It asserts the exact file set (`:812-831`), writes one `checksums.txt` over every asset (`:847-850`) and `release-evidence.json` (`:852-869`), and attests all of them with `actions/attest-build-provenance` (`:871-874`). `publish` re-verifies each attestation, pinned to the workflow and the tag, before it creates the release (`:926-934`).
- **The release approval.** The `release` environment admits only `v*` tags and needs Nick's approval. It holds the Android keystore and nothing else (`release.yml:674-693`, secrets `:740-742`). `attest` needs `android-sign` and `publish` needs `attest`, so that one approval releases the whole build (ADR-019 Decision 6, `docs/adr/ADR-019-release-engineering.md:40`; release skill `.claude/skills/release/SKILL.md:109-125`).
- **Code signing.** Windows is **unsigned** ("unsigned preview" in the asset name, `release.yml:444`, and in the notes, `:949`). macOS is unsigned and unnotarized. The `.deb` has no detached signature (Q-D6-4, `linux-desktop.md:309`). The Android APK is signed with the release key in `android-sign`. The decision to stay unsigned through alpha is decision 25 of `00-design.md` §4, adopted 2026-12-01.
- **Releases.** A pre-release tag is published at once as a GitHub pre-release; a plain tag is a draft that Nick publishes (`release.yml:953-975`). Immutable releases are on (Nick, 2026-12-05, on #2331): **no asset can be added to a published release.** That rules out attaching a later signature or feed to the release itself.

### 1.3 Channels

There is no channel in code. The R5 design proposes nightly, alpha, beta and stable. Nightly is never a GitHub Release, promotion never rebuilds, and updates only move forward (`04-deploy-and-distribution.md` B2). Nick adopted the names on 2026-12-01 (#2331, decision 24), and through phase 3 only alpha exists. #2522 proposes the ADR that would record them; it is not yet drafted as a file.

### 1.4 Existing update checks and notices

| Where | What it does | Source |
| --- | --- | --- |
| Web client | Polls `/healthz` every 5 minutes and on focus. When the server's version changes, it shows "Conch was updated. Reload…"; it never reloads by itself | `web/src/UpdateNotice.tsx:5-15,20-40`; spec `web/e2e/54-update-notice.spec.ts:1-4` (#1534) |
| Desktop, Linux | Notices that the installed files were replaced under the running app (the stamp `resources/version`, read on focus and every 10 minutes). It offers Restart and never restarts by itself; a call continues | `desktop/main/installed.ts:1-29,36` (#1600); user docs `docs/desktop/linux.md:178-197` |
| Desktop, unsupported server | When the server's version is not on the app's list, a row links to the GitHub release of the server's tag, never to a server-provided page (#2594 security review) | `web/src/platform/desktop/ui/text.ts:203-216` |
| Server download page | `/get-conch` builds GitHub download links from the server's own version, against a fixed repository root | `internal/server/download.go:14-18,45-60` |
| Desktop compatibility | Exact-match allowlist of server tags. A release build lists only its own tag plus `compat-extra.json`, a development build the hand list | `desktop/main/compat.ts:8-10,44-76`; `desktop/build/compat.json`; `desktop/build/compat-extra.json`; `scripts/desktop-build.sh:22-25` |

**No desktop code checks for a newer desktop release.** The Windows and macOS designs already describe such a check as part of the manual policy, though none is built. Windows: "checks the release feed, shows the new version, and opens the signed installer's download in the browser" (`docs/design/windows-desktop.md:414`). macOS: "the app is told a newer release exists, shows it, and opens the download" (`docs/design/macos-desktop.md:456`).

### 1.5 The manual-only policy, and where it is recorded

| Record | Text, in short | Line |
| --- | --- | --- |
| D1-8 (#769, signed 2026-10-28) | "manual verified updates first" | `docs/design/linux-desktop.md:23`, `:300` |
| Q-D6-8 (#1595, Nick, 2026-11-09) | "Manual … No in-app download, no auto-update and no apt repository in the first release" | `docs/design/linux-desktop.md:313`; #774 comment; `desktop/main/installed.ts:2-3` |
| Q-D6-4 | "a detached signature and a signed apt repository are not in the first release" | `docs/design/linux-desktop.md:309` |
| Windows §9.5 | "manual, verified … automatic updates are deferred by #756" | `docs/design/windows-desktop.md:414` |
| macOS M1-13, §12.4 | "manual verified updates first"; Squirrel.Mac deferred | `docs/design/macos-desktop.md:28`, `:456` |
| Release engineering | decision 23, "key outside CI + attestation"; decision 25, unsigned through alpha; decision 27, AppImage and apt deferred | `00-design.md` §4 (PR #2340), adopted on #2331 2026-12-01 |
| #780 | "Automatic update service is deferred unless separately designed" | issue body |
| User docs | "Updates are manual. The app does not download anything." | `docs/desktop/linux.md:180` |

The draft ADR changes Q-D6-8, D1-8's update clause, Windows §9.5, macOS §12.4 and decision 27's apt half. It also narrows decision 25: signing becomes the precondition for in-app installs, not something deferred past alpha.

### 1.6 Dependency rules that bear on the choice

`desktop/deps-allowlist.txt:5` says "Every entry is a devDependency: nothing from node_modules ships in the app." `electron-updater` is a runtime dependency and would be the first package shipped from `node_modules`, along with its own dependency tree (**memory, not checked:** `builder-util-runtime`, `fs-extra`, `js-yaml`, `lazy-val`, `semver` and others). It would need Nick's sign-off, an allowlist line and a change to that rule. Node's `crypto` (Ed25519), Electron's `net` and `safeStorage`, and `child_process` are part of the pinned Electron 44.10.0 and add nothing.

## 2. Platform matrix

| | Linux `.deb` | Windows | macOS |
| --- | --- | --- | --- |
| **Exists** | Released `.deb` with checksum and attestation; root-owned `/opt` install; AppArmor profile; replaced-under-running-app notice (#1600); manual update doc | Released per-user NSIS installer, unsigned; checksum and attestation; per-user data kept on uninstall | Unsigned DMG as a CI artifact only; electron-builder config ready for a zip (Squirrel.Mac) later |
| **Missing** | APT repository; repository signing key; keyring and sources in the package; in-app notice of a newer release; channel suites | Authenticode signing; signed feed; in-app download, verify and silent per-user install; locked-file handling on update | Developer ID signing, notarization and stapling; a release job (#1751); any released build; in-app update |
| **Install mechanism** | `apt` (OS-managed). The app hands off; it never escalates | In-app: download, verify, then run the signed NSIS installer silently, per-user, on restart | In-app: download the zip, verify, replace the bundle on restart (in-house), or Squirrel.Mac (assess in #2899) |
| **Signing prerequisite** | An OpenPGP repository key (Ed25519), offline; no purchase | Azure Artifact Signing Basic, **USD 9.99 a month, USD 119.88 a year** (`docs/design/windows-signing.md:13`, prices of 2026-11-12). Alternatives: SignPath Foundation (free, at their discretion, publisher shown as "SignPath Foundation", `:16`); an IV certificate with a cloud signer, about USD 310 a year (`:224`) | Apple Developer Program, **USD 99 a year** (`docs/design/macos-desktop.md:416`), with Developer ID and notarization, which has no separate charge stated |
| **Other costs** | Hosting of the metadata (§4.2): free tier expected, **memory, not checked** | Identity validation lead time; Smart App Control blocks unsigned builds outright (`windows-signing.md:63`) | A Mac for MF17 hardware checks. Nick has none; testers do |
| **Blockers** | ADR acceptance; key creation (Nick); hosting choice and credential (Nick); security review | Signing enrollment (Nick's accounts, eligibility: an individual in the USA or Canada, `windows-signing.md:222`); #780's open hardware gates; no auto-installer while unsigned (R5 B3) | Developer Program enrollment (#1988); MF13, MF14 and MF15 (#1749 to #1751); keychain behaviour across an unsigned-to-signed change (`macos-desktop.md:388`) |
| **Earliest in-app install** | n/a (OS-managed) | The first alpha after signing is live in `release.yml` | The first alpha after #1751 ships a notarized build |

Other Linux formats are assessed separately, as #2895 asks. AppImage has no OS update path; its usual self-update (zsync) would be a new mechanism and dependency. Flatpak needs a portal and input review: the push-to-talk and capture paths are unverified under its sandbox. RPM needs a second repository format. All stay "not offered", as Q-D6-5 says (`linux-desktop.md:310`).

## 3. Trusted metadata

### 3.1 Principles

1. **No instance-controlled executable updates.** A Conch server never supplies an update URL, a version to install, a file, a hash or a key. The app reads its feed only from an address compiled into it. A server's version can still *select which signed release to recommend* (§3.6), but the release must be in the signed feed. Any URL the app opens or downloads is built from a fixed prefix plus a validated tag.
2. **Bytes come only from the attested release.** Every file the app or `apt` installs is a GitHub release asset that `release.yml` built, checksummed and attested. The feed and the APT metadata add a signature and a channel; they never introduce bytes.
3. **Two independent checks before anything runs.** The feed signature (our key) and the platform's code signature (Authenticode, Developer ID, or APT's OpenPGP over the `Packages` hashes) must both pass. A feed alone cannot make an unsigned Windows or macOS binary installable.
4. **Fail closed, quietly.** A check that cannot complete (offline, expired, bad signature) installs nothing, keeps the current version working, and says so only when the person asks or after a long silence (§5).

### 3.2 The feed

One feed per **component, channel and platform**, for example `desktop/alpha/linux-x64.json`, plus its detached signature, `….json.sig`. It is generated from the release's attested files and signed offline (§3.3).

```json
{
  "type": "conch-update-feed",
  "version": 1,
  "component": "conch-desktop",
  "channel": "alpha",
  "platform": "windows-x64",
  "sequence": 41,
  "issued_at": "2026-12-20T10:00:00Z",
  "expires_at": "2027-01-19T10:00:00Z",
  "key_id": "conch-update-2026a",
  "releases": [
    {
      "tag": "v0.1.0-alpha.32",
      "app_version": "0.1.0-alpha.32",
      "helper_version": "0.1.0-alpha.32",
      "asset": "Conch-0.1.0-alpha.32-setup.exe",
      "sha256": "…64 hex…",
      "size": 130370122,
      "servers": ["v0.1.0-alpha.32"],
      "notes_url_tag": "v0.1.0-alpha.32",
      "release_evidence_sha256": "…"
    }
  ]
}
```

- `releases` holds the newest few releases (for example 8), newest first. With the exact-tag gate, the app needs older entries to recommend the release that matches an older server (§3.6). `servers` is that build's generated `out/compat.json` list.
- `asset` is a file name only. The download URL is always `https://github.com/njdaniel/conch/releases/download/<tag>/<asset>`. The app builds it, validates `tag` and `asset` against fixed patterns, and refuses any other host. `notes_url_tag` likewise builds the release-notes link on the same fixed root.
- The shape is a `pkg/schema` type, `UpdateFeed` v1, with golden fixtures and a generated TypeScript type (golden rule 2). It goes through the `schema-change` skill. It is new, not a breaking change, but it is still Nick's to sign because it is a wire shape clients trust. It is the desktop part of R5's `release-index.json`: 00-design.md §3.3 collapses R5's `channel.json` into that index, and this feed is one channel's signed view of it.
- The signature is **raw Ed25519** over the exact feed bytes. It is verified in Electron's main process with `crypto.verify(null, bytes, publicKey, sig)`, which adds no dependency. Whether Ed25519 works in Electron 44.10.0's BoringSSL build is to be confirmed by a unit test in #2902, before anything depends on it (**memory, not checked:** it does). The Go side, a `conch version --check` later, uses `crypto/ed25519`. minisign's default pre-hashed mode is avoided because BLAKE2b-512 may be missing from BoringSSL. If minisign is chosen as the signing tool, it signs in legacy (`-l`) mode, which is plain Ed25519.

### 3.3 Who signs, and with which key

**Recommended: an offline update key, held by Nick, and the signature is the promotion.**

- **Key.** An Ed25519 key pair, `conch-update-<year><letter>`, generated on Nick's workstation. The private key is a passphrase-encrypted file and never enters CI, GitHub or an agent's environment. A second key, the **backup**, is generated at the same time and kept offline separately (a USB stick or a printed copy). Its public half is compiled into the app from the first release, so losing the primary never strands installed apps.
- **The act.** After a release publishes (the existing gates, and Nick's one approval on `android-sign`), Nick runs `scripts/update-promote.sh <tag> <channel>` on his workstation. The script:
  1. downloads the release's files;
  2. verifies each with `gh attestation verify --signer-workflow …/release.yml --source-ref refs/tags/<tag>` and against `checksums.txt` and `release-evidence.json`;
  3. refuses a draft, a tag that is not on the channel's grammar, a version not higher than the feed's newest, and a missing or failed release-evidence gate;
  4. builds each platform's feed from the release's `update-manifest.json` (§6), bumps `sequence`, and sets `issued_at` and `expires_at`;
  5. shows a summary, asks for the passphrase, signs, verifies its own signature with the compiled-in public key, and publishes (§4.2).
- **Why offline, against the alternative.** Agents work under Nick's GitHub account (ADR-019 Decision 5). The `release` environment's approval therefore limits *when* a CI secret is used, not *who* can release (ADR-019 Decision 6). A key in CI falls with that account. An offline key is the one control that survives a compromised GitHub account, and decision 23 already chose "key outside CI". The cost is one command per release, which is also when Nick decides that testers should be offered that build.
- **The alternative (not recommended now):** a two-tier key. The offline root signs a short-lived (90-day) delegation to an online key in the `release` environment, and CI signs every feed automatically. Rotation is easy and nothing is manual. But a compromised account can push a signed, installable update until the delegation expires. Revisit it if per-release signing becomes the bottleneck.
- **Platform signatures stay in CI** (Azure Artifact Signing through OpenID Connect in a tag-only environment, `windows-signing.md` §4; Developer ID in #1751). That is acceptable because rule 3.1(3) needs both the platform signature and the offline feed signature.

### 3.4 Verification in the app

In the Electron main process, in a new module (`desktop/main/updates/`), never in the renderer:

1. Fetch `<feed>.json` and `<feed>.json.sig` from the compiled-in base with `net`, over HTTPS only, with no credentials, no cookies and no identifiers beyond the default user agent. Size limit 64 KiB; timeout 30 s.
2. Verify the signature against **each compiled-in public key** (primary and backup). Accept if one verifies and `key_id` names that key.
3. Parse strictly: unknown keys, types or values are refused, as `parseCompat` does today (`compat.ts:44-62`). Check `type`, `version`, `component`, `channel` (equal to the app's channel) and `platform` (equal to the running platform).
4. **Freshness:** refuse if `expires_at` is past, or `issued_at` is more than 5 minutes in the future. Refuse if `sequence` is below the highest sequence this install has accepted for this channel, which is kept in `userData/updates/state.json`; an equal sequence is the same feed.
5. **Monotonic version:** choose a candidate (§3.6) and refuse it unless its version is greater than the running one by SemVer precedence. There is no automatic downgrade, ever.
6. Download the asset (§3.8), then check its size and SHA-256 against the feed.
7. Platform check, then hand-off: Linux §4.5; Windows Authenticode with the publisher pinned (§5.3); macOS `codesign` and Team ID pinned.

### 3.5 Downgrade, replay and freeze

| Attack | Defence |
| --- | --- |
| Replay an older signed feed | `sequence` is monotonic per channel, and the highest accepted is persisted. An older feed is refused |
| Offer an older release (downgrade) | The candidate must be newer than the running version. A downgrade is a manual reinstall with the documented data warning (`docs/desktop/linux.md`, "Downgrade") |
| Freeze: keep serving an old, valid feed to hide an update | `expires_at` (recommended 30 days through alpha). Past expiry the app treats updates as "unknown", not "up to date", and after 7 days of that it says so with a link to the releases page. Nick re-signs an unchanged feed when no release has gone out for about three weeks |
| Cross-channel mix (a beta feed served at the alpha path) | `channel` and `platform` are inside the signed bytes and must match |
| Cross-component (a CLI feed served as the desktop's) | `component` is inside the signed bytes |

For APT, the same properties come from `Valid-Until` in `Release`, apt's own refusal of an older `Release` once a newer one is seen (**memory, not checked:** apt checks `Date` monotonicity only with `Check-Date`), and Debian version ordering. With the `~` form, `0.1.0~alpha.32` sorts above `0.1.0~alpha.31` and below `0.1.0`.

### 3.6 Which release to recommend: the exact-tag gate

Until #2147 step 3b (negotiated admission), a desktop signs in only to servers on its own list. Desktop releases are therefore paired with server releases, and "newest" is the wrong target.

- Let `S` be the version the **active profile's** server reports on `/healthz`, and `R` the running desktop version.
- **Recommend** the newest feed entry whose `servers` includes `S`, if it is newer than `R`. Typically that is exactly `S`'s release, which is what the person needs after their server upgrades.
- If no entry includes `S`, and `S` is newer than every entry, say "Your server runs `S`; a matching desktop is not available yet", and recommend nothing.
- If `S` is older than `R`, say "This server runs an older version; ask its operator to upgrade", and never offer a downgrade.
- If no server is known (no profile, or unreachable), recommend the newest entry, with a line saying it may need a matching server.
- With several profiles, show which saved servers the candidate would *not* sign in to, before the person installs.
- A hostile server that claims a version can only steer the app among **signed, published** releases. It cannot introduce a file or a URL. The `releasesPage` rule in `text.ts:203-216` already accepts that bound.

When negotiated admission lands, `servers` becomes a protocol range and the rule becomes "newest compatible". The feed version bumps then.

### 3.7 Channels and isolation

- Through phase 3 only **alpha** exists (decision 24). Beta and stable feeds are created when #2336 promotion exists. **Nightly never gets a feed:** it stays a CI artifact.
- The channel is set at build (`CONCH_UPDATE_CHANNEL`, defaulting to the tag's pre-release identifier) and can be changed in Desktop settings only toward a **less** stable channel. Moving toward a more stable channel waits until that channel's version passes the running one, as Chrome does (**memory, not checked**). It never downgrades.
- Each channel has its own feed path, its own APT suite, its own `channel` value inside the signature and its own tag grammar: `-alpha.N` for alpha, `-beta.N` or `-rc.N` for beta, plain for stable. `update-promote.sh` refuses a tag outside the channel's grammar.

### 3.8 Downloads, interruption and storage

- Download into `userData/updates/<tag>/<asset>.part` with HTTP `Range` resume. GitHub's asset host supports ranges (**memory, not checked**). Retry with backoff: 1 min, 5 min, 30 min, then the next scheduled check.
- On completion, check the size, then the SHA-256, then rename to the final name. A `.part` file is never executed or handed off. A hash mismatch deletes the file and reports a "tampered or corrupted download" failure (§5).
- Check free space first (twice the asset size). Keep at most one verified pending update and delete older ones.
- **Never start a download during a voice call or a screen share, and pause one that is running** (a 100 MB download competes with the call). Resume when the call ends.
- The `userData/updates/` directory is per-user and never shared between OS users. A per-user install cannot be updated by another user's process.

### 3.9 Key bootstrap and rotation

- **Bootstrap.** The first app with updates is installed manually and verified with `checksums.txt` and `gh attestation verify`, as today. It carries the public keys, so the manual verification of that one install is the trust bootstrap. Every later update is checked against keys that arrived inside a verified install.
- **Rotation.** A new key is first added to the compiled-in set in release N. When enough installs have N, feeds are signed with the new key. Release N+k drops the old key. Feeds carry `key_id`, so both can verify during the overlap.
- **Compromise of the primary.** Sign with the backup immediately and publish a release that removes the primary. Installs that have not taken that release still trust the primary until they do. This is the residual risk of a stolen key. It is bounded by the attacker also needing the platform signature (Windows and macOS) or the separate APT key (Linux).
- **Loss of both.** No signed feed is possible. Installs fall back to the manual path, and a release with new keys is installed manually and verified with attestations, as at bootstrap. This is documented in #2902's recovery runbook.
- **APT** (§4.3) has its own OpenPGP key and the same overlap rule, through the keyring file shipped in the package.

### 3.10 electron-updater against an in-house verifier

| | `electron-updater` (NsisUpdater, MacUpdater) | In-house (`desktop/main/updates/`) |
| --- | --- | --- |
| Metadata trust | `latest.yml`, **unsigned**; sha512 of the file; on Windows an optional Authenticode publisher check | Offline-signed feed with channel, expiry, sequence and version (§3.2 to §3.5) |
| Downgrade and replay | Version compare only; no expiry, no sequence | Yes |
| Server-controlled source | Configurable provider. Our code would have to pin it | Compiled in; nothing else accepted |
| Dependencies | A runtime dependency tree shipped in the app. Breaks `deps-allowlist.txt:5`; needs Nick's sign-off and licence review | None beyond Electron |
| Features | Differential (blockmap) downloads, staged rollouts, a mature NSIS path | Full downloads only (130 MB); staged rollout via the feed later if wanted |
| Size | Large, generic | About 600 to 900 lines of TypeScript plus tests (estimate) |
| macOS | Uses Squirrel.Mac underneath | Swap the bundle ourselves, or Electron's built-in `autoUpdater` (Squirrel.Mac), which ships with Electron and is no new dependency |

**Recommendation: in-house.** The security properties the epic requires (signed metadata, downgrade and replay protection, channel isolation, no instance control) are exactly what `electron-updater` lacks, and adding them around it leaves two update models. The in-house path also keeps the "nothing from node_modules ships" rule. For macOS, #2899 spikes Electron's built-in `autoUpdater` for the install step only, with our feed deciding whether to start it. It is adopted if Squirrel.Mac's own signature-requirement check can be fed a file we have already verified; otherwise the swap is in-house.

## 4. Linux: a signed APT repository

### 4.1 Layout

```
<base>/apt/
  conch-archive-keyring.pgp            public keys (also shipped in the package)
  dists/alpha/InRelease                clearsigned; Valid-Until; Acquire-By-Hash: yes
  dists/alpha/Release, Release.gpg     for older apt
  dists/alpha/main/binary-amd64/Packages, Packages.gz
  dists/alpha/main/binary-amd64/by-hash/SHA256/<hash>
  pool/conch-desktop_0.1.0.alpha.32_amd64.deb   -> 302 to the GitHub release asset
  dists/beta/…, dists/stable/…         when those channels exist
```

- **One suite per channel** (`alpha`, later `beta` and `stable`); component `main`; architecture `amd64`. `Origin: Conch`, `Label: Conch desktop`, `Suite` and `Codename` both the channel name.
- **The pool redirects.** GitHub Pages cannot host the pool: a 102 MB `.deb` is over git's 100 MB file limit (**memory, not checked:** the limit is GitHub's), and Pages has no redirects. The host must issue an HTTP 302 from `pool/<asset>` to `https://github.com/njdaniel/conch/releases/download/<tag>/<asset>`. apt follows HTTPS redirects (**memory, not checked:** it refuses HTTPS to HTTP). Integrity does not depend on the redirect: `Packages` holds the SHA-256, and `InRelease` signs `Packages`.
- `Packages` lists the newest few versions per suite, so `apt install conch-desktop=<ver>` works for a matching-server install (§3.6).
- The metadata is generated with `apt-ftparchive` (package `apt-utils`, a Debian tool on Nick's machine, not a repository dependency), or with a short script tested in CI in an Ubuntu 24.04 container. #2897 decides which.

### 4.2 Hosting (Nick decides)

| Option | Feed | APT with redirects | New account or credential | Notes |
| --- | --- | --- | --- | --- |
| **A. Cloudflare Pages project `conch-updates` at `updates.conchvoice.com`** (recommended) | yes | yes (`_redirects`, absolute targets) | a Pages project and a scoped API token on Nick's workstation; Cloudflare already hosts conchvoice.com (#2331) | Deployments are atomic, metadata only, and independent of any Conch server. Limits on the free tier are **memory, not checked** |
| B. A directory on the droplet behind Caddy | yes | yes | none new (deploys are already workstation-run, decision 16) | Couples update availability to a production chat host. Acceptable as a mirror, not as the primary |
| C. GitHub Pages on `njdaniel/conch` | yes | **no** (no redirects; the pool is too large to commit) | enable Pages, plus a `update-feed` branch | Feed only. APT would still need A or B |
| D. GitHub release assets only | no | no | n/a | Releases are immutable, and feeds must change |

The base URL is compiled into the app and written into the package's sources file. Changing the host later is a key-rotation-style overlap: the app carries both bases for one release.

### 4.3 Signing key handling

- **A separate OpenPGP key** (Ed25519, signing-only, 2-year expiry, extended by re-publishing the public key) for APT. It lives offline with the update key, under the same custody, and **never in CI**. apt's `gpgv` (Ubuntu 24.04) and `sqv` (newer Debian) both accept Ed25519 (**memory, not checked**).
- The same `update-promote.sh` run signs `InRelease` and `Release.gpg` with `gpg --local-user`. CI only *tests* the repository build, with a throwaway key in a container (#2897).
- **Why not reuse the feed key:** different formats, and a different blast radius. The APT key can make a package install **as root** on every Linux install; the feed key cannot.

### 4.4 Keyring bootstrap (`signed-by`), sources and pinning

The `.deb` ships:

- `/usr/share/keyrings/conch-archive-keyring.pgp`: dpkg-owned and updated with every package. This is the rotation path: a release ships old and new keys before the switch.
- `/etc/apt/sources.list.d/conch-desktop.sources`, a **conffile** in deb822 form:

  ```
  Types: deb
  URIs: https://updates.conchvoice.com/apt
  Suites: alpha
  Components: main
  Architectures: amd64
  Signed-By: /usr/share/keyrings/conch-archive-keyring.pgp
  ```

- `/etc/apt/preferences.d/conch-desktop.pref`, which pins **every other package from this origin to -1**. Even a stolen APT key cannot use this repository to replace `libc6` or `sudo`:

  ```
  Package: *
  Pin: origin "updates.conchvoice.com"
  Pin-Priority: -1

  Package: conch-desktop
  Pin: origin "updates.conchvoice.com"
  Pin-Priority: 500
  ```

  (The `origin` pin matches the host name; **memory, not checked**, so #2897 tests it.)

Installing the `.deb` is already a root action the person chose. Shipping the source and keyring makes later updates come from `apt` with no further step, which is the Discord-like part. It is disclosed in the install guide and the release notes, and opting out is documented: delete the sources file, which dpkg keeps deleted as a conffile. A postinst that runs `apt update`, a cron job, or anything that re-adds the source is **not** done. Whether the source is on by default is open question 4.

`signed-by` limits the key to this source. The pin limits the source to this package. The package's maintainer scripts still run as root, which is why the key is offline.

### 4.5 Atomic publication

- Upload order inside one deployment: the pool redirects, then `by-hash` files and `Packages`, and `InRelease` last. On Cloudflare Pages the whole deployment switches at once (**memory, not checked**). `Acquire-By-Hash` keeps clients that hold an older `InRelease` consistent during CDN propagation.
- The feed files are published in the **same deployment**, so the app and apt see a release at the same moment.
- `update-promote.sh` keeps the previous deployment's id. Rollback (rare) is re-promoting the previous deployment. Because of `sequence` and `Valid-Until`, rolling back *metadata* never moves clients backwards; a bad release is fixed forward.

### 4.6 The in-app notice and the hand-off

- The Linux app reads its signed feed (§3.4) like the other platforms. If the candidate is newer:
  - **installed from the repository** (the sources file exists and `/var/lib/apt/lists` has our `InRelease`): "Conch `X` is available. It installs with your system updates." The buttons are "How to update now", which shows `sudo apt update && sudo apt install conch-desktop` to copy, and "Release notes".
  - **not using the repository:** "Conch `X` is available", with "Download" (the fixed GitHub release page) and "Set up automatic updates" (the install guide's one-time steps).
- The app **never** runs `sudo`, `pkexec`, PackageKit or a terminal for the person. Whether `unattended-upgrades` or the desktop's updater (COSMIC, GNOME Software) installs it unattended depends on the OS's policy. By default Ubuntu's `unattended-upgrades` covers only the distribution's origins (**memory, not checked**). The guide says so and claims nothing until #2903 tests it.
- After `apt` replaces the files, the existing #1600 notice offers Restart (`installed.ts`). Nothing new is needed there.

## 5. Shared UX (#2900)

| Moment | Behaviour |
| --- | --- |
| Launch | Check once, 30 s after the window is shown and never before (no startup cost); then every 6 hours, with a random 0 to 30 minute jitter; and on "Check for updates" in Desktop settings |
| Notice | A non-blocking banner with the same placement rules as the web `UpdateNotice` (the composer stays on screen; spec 54's layout checks are extended): "Conch `X` is ready" (Windows and macOS, downloaded and verified), "Conch `X` is available" (Linux, or not yet downloaded), plus "Release notes" (the fixed GitHub release page). Dismiss hides it until the next version |
| Download | Windows and macOS: in the background, only after a verified feed, never during a call or share (§3.8). A small progress line in Desktop settings; no modal |
| Restart when ready | "Restart to update" in the banner and in settings. **Disabled during a voice call or a screen share**, with the reason ("Restart after your call"). The app never restarts by itself, and never prompts in the middle of a call |
| Install | Windows: quit normally (the voice helper torn down as today), run the verified installer with `/S` and our relaunch argument, and exit; the installer relaunches the app. macOS: quit, replace the bundle (or Squirrel.Mac), relaunch. Linux: the OS does it, then #1600 |
| After the update | First launch shows "Updated to `X`", with a release-notes link, once |
| Failures | Each says what happened and what to do, never only "failed": "Couldn't reach the update server. Conch will try again later." "The download didn't match its signature, so it was deleted. Download it from the releases page." "Update information is out of date (signed on `<date>`)." "Not enough disk space (need N MB)." "The installer didn't finish; Conch `R` is still installed." Each has a "Download manually" link to the fixed release page |
| Preserved | Profiles, settings, the vault (credentials) and the helper's state are in user data and untouched by install. Verified per platform in #2902 and #2903. macOS: the first signed build may make the Keychain ask again (`macos-desktop.md:388`); the release notes say so |
| Privacy | The check contacts only the compiled-in update host and GitHub, with no account, server or profile data. A setting turns it off ("Check for updates automatically"); the default is open question 5. An air-gapped or self-hosted install can switch it off |
| Turned off, or a build without a channel | Development builds (`0.0.0-dev+…`) never check |

## 6. Release pipeline changes (#2901)

All of these are `release.yml` changes. Each gets a security review and Nick's sign-off in its PR (ADR-019 Consequences, `ADR-019-release-engineering.md:78`).

1. **`update-manifest.json`, generated in `attest`.** It is generated from the exact attested file set (`release.yml:812-831`): per platform, the asset name, SHA-256, size, app and helper version, and the generated server list (`out/compat.json`, collected from the desktop jobs). It is added to `checksums.txt` and attested with the rest. **It is not signed in CI and not trusted by any client directly:** it is the input that `update-promote.sh` re-verifies and signs. `publish`'s exact-listing check (`:899-918`) gains it as a listed file.
2. **Windows signing job** (#2898, after enrollment): `windows-signing.md` §4. It runs in a `windows-signing` environment admitted only for `v*` tags and signs before `attest`. The asset drops "unsigned-preview" from its name when signed.
3. **macOS release job** (#1751): sign, notarize, staple and verify on a macOS runner, before `attest`. A zip beside the DMG for the updater.
4. **Nothing else changes in approval.** The one release approval stays Nick's, on `android-sign` (ADR-019 Decision 6). The offline signature in `update-promote.sh` is **not** a second release approval: the release is public on GitHub either way. It is the channel promotion: whether installed apps are told about the release. A release that is never promoted stays a manual download.
5. **Only approved artifacts:** `update-promote.sh` refuses a draft, a re-run, a tag without passing `release-evidence.json` gates, and any file whose attestation fails with the pinned `--signer-workflow` and `--source-ref`.
6. **Compatibility (#2147):** the feed carries each build's server list (§3.6), which the generated `compat.json` and `compat-extra.json` already define. The helper pairing stays enforced at build (`desktop-build.sh`) and at run time (the helper's hello). The feed never offers a helper alone. When component tags (`conch-desktop/v*`, decision 18) arrive, the feed's `tag` follows them unchanged.
7. **Release notes** (`release.yml:944-951`): the `.deb` paragraph gains "or update through the Conch APT repository (`docs/desktop/linux.md`)" once #2897 ships. Windows loses "unsigned" once it is signed.
8. **The release skill** gains a step after publish: "Nick runs `scripts/update-promote.sh <tag> alpha` (it needs his passphrase); confirm the feed's sequence on `updates.conchvoice.com`."

## 7. Threat model

| Threat | What the attacker gets today | With this design | Residual |
| --- | --- | --- | --- |
| **Compromised or hostile Conch server** | Can claim any version. The app links to the GitHub release for that tag (`text.ts:203-216`) | Same bound. It can pick among signed, published releases (§3.6); it cannot supply a URL, file, hash, key or channel. A claimed older version gets "ask the operator to upgrade", never a downgrade | Can cause "update to `X`" prompts for real releases; can withhold compatibility |
| **Compromised update host** (Cloudflare, the droplet, DNS) | n/a | Can serve old or garbage files. Signature, sequence and expiry refuse them; it can freeze updates for at most the expiry period. For APT, `InRelease` refuses the same | Denial of updates; the app says "update information is out of date" after expiry plus 7 days |
| **Compromised GitHub release or CDN** (a file swapped in transit or at rest) | Integrity rests on `checksums.txt` and attestations a person checks by hand | The SHA-256 in the signed feed (or in signed `Packages`) refuses it. Windows and macOS also check the platform signature | None for integrity |
| **Compromised GitHub account or workflow** (agents act as Nick) | Can tag and publish an attested release, and sign the APK after approving itself | Can publish a release, but cannot get it into a feed or APT suite without the offline keys. Testers following the manual path could still take it | The manual path; any CI-held platform signing credential |
| **Stolen update (feed) key** | n/a | On its own: can point a feed at a *real* attested asset only (the hash must match a file on the fixed GitHub path), or at an attacker's release, which also needs the GitHub account and, on Windows and macOS, our platform signature | Combined with an account compromise: installable malware on Linux through APT, if the APT key is also stolen. Response: §3.9 |
| **Stolen APT key** | n/a | Can sign a malicious `conch-desktop` that runs as root on update, if the bytes are on a host the attacker controls *and* served at our `pool` path, so the update host must be compromised too. The pin stops it replacing other packages | This is the highest-impact key. Offline only; rotate on suspicion through the package keyring |
| **MITM** | TLS to GitHub | TLS plus signatures. A MITM can only block. Apt's HTTPS plus the signed `InRelease` likewise | Denial |
| **Rollback or replay** | n/a | `sequence`, expiry and version monotonicity (§3.5); for APT, `Valid-Until` and version ordering | Freeze within the expiry window |
| **Malicious local user** | n/a | Per-user install and per-user `userData/updates/`. A `.part` file is never executed. The installer is verified immediately before it runs, from a path in the user's own profile | Same-user malware is out of scope, as for any app |
| **Interrupted or failed install** | n/a | The old version stays until the new one is verified and the installer completes. NSIS installs per-user over the old one; a failure leaves the old tree (#2898 tests locked files). macOS swaps by rename. Linux is dpkg's own transaction | A half-written install directory after a power loss on Windows: recovery is a manual reinstall, which keeps the profiles |

## 8. A minimal migration-ready path for 19 December

**Realistically safe by then (five days, one a Saturday):**

1. **The desktop "update available" notice, phase 0 (#2900, slice A).** It fits the existing manual policy: `windows-desktop.md:414` and `macos-desktop.md:456` already describe it, and it installs and downloads nothing.
   - The source is the compiled-in `https://api.github.com/repos/njdaniel/conch/releases?per_page=20`, unauthenticated (rate limit 60 per hour per IP, **memory, not checked**; a 6-hour interval is far below it). Read it with strict parsing, keep only non-draft releases whose tags match the alpha grammar, and ignore the body text.
   - Apply the server-aware rule of §3.6: the release matching the active server's version if it is newer, else the newest, with the caveat line.
   - The only action is opening `https://github.com/njdaniel/conch/releases/tag/<validated tag>` in the browser, through the existing external-link handler. The person verifies and installs as the guides say.
   - Never during a call, never modal, a settings toggle, no identifiers sent.
   - Also make the unsupported-server state lead with the matching release ("Get Conch `S` for this server"), using the same link it already builds.
   - Tests: a unit test for the selection rule, including a hostile server version, a downgrade, a draft and a malformed tag. A desktop smoke test with a faked releases answer. Spec 54's layout checks for the desktop banner.
   - Review: a `security-reviewer` pass (a new outbound fetch in main), and the normal gate.
   - It is not signed metadata. A compromised GitHub API could show a false or missing notice, but the action is only a link to the fixed release page where the person verifies. That is the same trust as today's manual path.
2. **Docs:** a "Staying up to date" section in `docs/desktop/linux.md` and `docs/desktop/windows.md`, and a migration note: "after your server upgrades, update the desktop app to the same version".

**Possible only if Nick acts by about 16 December (a stretch):**

3. **Linux APT for the alpha suite (#2897).** This needs ADR-022 accepted, the update and APT keys generated, the host chosen and its token created (Nick), `update-promote.sh`, the package's keyring, sources and pin, a container test of clean install and upgrade, and a security review. If any of these slips, APT follows the migration; nothing in item 1 depends on it.

**Not by 19 December:**

- **Signed feeds and in-app download** on any platform: they need the schema type, the key ceremony, the verifier, #2902's tests and a security review.
- **Windows in-app install:** no Authenticode signing exists. Installing unsigned binaries automatically is refused by R5 B3 and by this design.
- **macOS anything:** there is no released build.
- **Any claim of unattended updates.**

## 9. Phases mapped to the children

| Phase | Issue | Content | Depends on | Nick's sign-off | Security review |
| --- | --- | --- | --- | --- | --- |
| 0 | #2896 | This design and ADR-022 (draft) | — | the ADR (its own PR) | the threat model, before acceptance |
| 0 | #2900 (A) | Phase-0 notice from the GitHub Releases API (§8.1) | none (fits the current policy) | none beyond normal review; the privacy default (Q5) | yes: a new outbound fetch |
| 1 | #2901 (A) | `UpdateFeed` schema type, `update-manifest.json` in `attest`, `scripts/update-promote.sh`, hosting deployment | ADR-022 accepted; Q2, Q3 | schema (new type); the `release.yml` change; the host account | yes: `release.yml`, key custody |
| 1 | #2902 (A) | Verifier module and tests: tampered file, tampered, expired or replayed feed, downgrade, wrong channel or platform, server-supplied URL ignored, interrupted download, Ed25519 on Electron 44.10.0 | #2901 (A) schema | — | yes |
| 1 | Nick | Key ceremony: update primary and backup keys, APT key; public keys committed | ADR-022 | **keys** | the procedure, before keys are made |
| 2 | #2897 | APT repository, keyring, sources and pin in the `.deb`, container install and upgrade test, docs | phase 1; Q3, Q4 | the hosting; the package's new files | yes: root trust |
| 2 | #2900 (B) | Feed-based notice on all platforms (replaces phase 0's source), Linux hand-off text | #2902 (A) | — | with #2902 |
| 3 | #2898 | Windows: signing job, in-app download, Authenticode pin, silent per-user install, locked-file and failed-install tests | Windows signing enrollment (**cost**) | **purchase**, new Actions as dependency lines, `release.yml` | yes |
| 3 | #2899 | macOS: #1751 release job, in-app update (spike Squirrel.Mac against in-house) | Apple Developer Program (**cost**), MF13 and MF14 | **purchase**; any new dependency | yes |
| 3 | #2900 (C) | Background download, progress, restart-when-ready, call and share deferral | #2898 or #2899 | — | with them |
| 4 | #2903 | Real-machine acceptance: upgrade from the previous release on each platform, tampered rejection, offline retry, call deferral, channel isolation, mixed server versions; limitations recorded | each lane | release claims (Tier-H) | — |
| later | #2336, #2522 | Beta and stable feeds, soak times, nightly stays off-feed | promotion (P4.3) | yes | — |

Lanes after phase 1 run in parallel (#2895's plan). The interfaces between them are the `UpdateFeed` type and `desktop/main/updates/`'s hand-off function per platform.

## 10. Open questions for Nick

1. **Change the manual-only policy?** It is recorded in Q-D6-8, D1-8, Windows §9.5, macOS §12.4 and decision 27. **Recommend: yes, through ADR-022.** OS-managed APT on Linux, and in-app verified installs on Windows and macOS only once each platform's builds are code-signed. The manual verified download stays as the fallback.
2. **Update trust root custody.** **Recommend: offline Ed25519 primary and backup keys on your workstation.** Your `update-promote.sh` run per release is the channel promotion, consistent with decision 23. The alternative is a 90-day delegated online key in the `release` environment, which is fully automatic but falls with your GitHub account.
3. **Where the feed and APT metadata are hosted.** **Recommend: a new Cloudflare Pages project at `updates.conchvoice.com`,** with a scoped token on your workstation only (decision 16). The droplet is a mirror at most; GitHub Pages cannot host the APT pool.
4. **Does the `.deb` enable the APT source by default?** **Recommend: yes.** Ship the keyring, the sources file (a conffile the person can delete) and the origin pin, disclosed in the install guide and the release notes. That is the "install once" convenience. The alternative is an opt-in command after install.
5. **The update check's privacy default.** **Recommend: on by default,** with a Desktop-settings toggle. It sends nothing but a plain HTTPS request to GitHub and the update host. Development builds never check.
6. **Phase 0 for 19 December** (§8.1): the notice only, from the GitHub Releases API, linking to the release page. **Recommend: approve now.** It is within the current policy and gives the migration a visible "get the matching desktop" path.
7. **Windows signing.** Decision 25 said unsigned through alpha, but Windows in-app updates need signing. **Recommend: start Azure Artifact Signing Basic enrollment now** (USD 119.88 a year; identity validation is the slow step, per `windows-signing.md` §6), if you are eligible as an individual in the USA or Canada. Otherwise SignPath Foundation (free) or an IV certificate (about USD 310 a year). Until it is live, Windows gets the notice and the manual download.
8. **Apple Developer Program** (USD 99 a year; #1988, #1751). **Recommend: enroll when there is a macOS tester to ship to,** since macOS has no released build yet. In-app macOS updates come after #1751.
9. **Feed expiry.** **Recommend: 30 days through alpha,** re-signing an unchanged feed when no release has gone out for about three weeks. Longer (60 days) for stable later.
10. **Exact-tag pairing in the notice** (§3.6). **Recommend: recommend the release that matches the active server's version** until negotiated admission (#2147 step 3b), and "newest compatible" afterwards. Never offer a downgrade.
11. **`electron-updater` or in-house.** **Recommend: in-house** (§3.10). No new runtime dependency, and the signed-feed properties built in.
12. **ADR scope against #2522.** **Recommend:** ADR-022 decides the *desktop* update trust root, channels-as-feeds and the Linux repository. #2522 keeps environments and promotion, and refers to ADR-022 for decision 23 rather than deciding it twice.
13. **Linux key separation.** **Recommend: a separate APT OpenPGP key,** under the same offline custody as the feed key, because it is the one key whose misuse runs as root.

## 11. Not verified

Marked **memory, not checked** above: Electron 44.10.0's Ed25519 support through BoringSSL; minisign's pre-hash and BoringSSL's BLAKE2b; GitHub's file size limit and Pages' lack of redirects; Cloudflare Pages' free-tier limits, `_redirects` to absolute URLs and atomic deployments; apt's redirect handling, `Check-Date`, `gpgv` and `sqv` Ed25519 support, and the `origin` pin's match; the GitHub API's unauthenticated rate limit; ranged downloads from GitHub's asset host; Ubuntu `unattended-upgrades` origins; and Chrome's channel-switch behaviour. Each is checked by the child issue that depends on it, before that issue's PR is reviewed.
