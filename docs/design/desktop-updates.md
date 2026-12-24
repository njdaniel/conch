# Design: desktop updates (Linux, Windows, macOS)

- **Status:** Proposed, 2026-12-14, **for Nick**. This document authorizes nothing. No workflow, release, key, account, hosting or code changes with it. The decision it asks for is recorded as a draft ADR, `docs/adr/drafts/ADR-022-desktop-updates.md`, in its own PR.
- **Revised 2026-12-14** after the independent security review (verdict CHANGES; must-fix 1–10, nits 11–21). Where a section changed because of a finding, it says "(review N)". **Revised again** after the re-review (must-fix 1–3, nits 4–11), marked "(re-review N)", and after a third pass (custody, the digest form, the ledger), marked "(third pass)". The re-review cleared phase 0.
- **Issue:** #2896, first child of the epic #2895. Children: #2897 (Linux APT), #2898 (Windows), #2899 (macOS), #2900 (shared UX), #2901 (release pipeline), #2902 (security and recovery), #2903 (acceptance and migration readiness).
- **Coordinates with:** #2331 and its R5 #2336 (channels, update metadata), #2522 (the ADR proposal for environments, channels and the update trust root), #2147 (independent versions and compatibility), #774 and #1595 (the Linux package), #780 and `windows-signing.md` (#901), #1751 and `macos-desktop.md`.
- **Goal (Nick, 2026-12-14):** Discord-like convenience. A person installs once, then gets reliable notifications and a low-friction, verified upgrade. Linux is OS-managed through a signed APT repository, with no silent root. Windows and macOS update in the app. Manual verified downloads stay as the fallback, and nothing bypasses the release gates. A minimal safe path is wanted before the **19 December migration**.
- **Reading note.** Line numbers are those of `main` at `1914b6f9` (2026-12-14). The release-engineering design is still on draft PR #2340 (`docs/design/release-engineering/00-design.md` and `04-deploy-and-distribution.md` on branch `issue-2331/principal`), so it is named by path, not linked, as ADR-019 does. Prices come from the repository's own decision records and carry their dates. Anything said from memory is marked **memory, not checked**; §11 lists what the review confirmed.

## 0. Summary

1. **Today every desktop update is manual, by policy.** The policy is Q-D6-8 (#1595, Nick, 2026-11-09), with D1-8 and the Windows and macOS designs' "manual, verified first". Nothing in the app downloads anything. Integrity rests on `checksums.txt` and GitHub build attestations. No update metadata is signed, and there is no channel concept.
2. **The exact-tag gate shapes the UX.** A packaged desktop signs in only to the server releases it was built for (`desktop/main/compat.ts:8-10`, `:70-76`). An update that jumps past the person's server locks them out of it. But a server's claimed version is unauthenticated, so it may only **annotate**: the app always shows the newest signed release, and marks which release matches the active server and which saved servers a candidate would not sign in to (review 2).
3. **Trust comes from a signed channel feed,** never from a server. A small JSON feed per channel and platform is signed with Ed25519 keys that agents cannot reach. The recommended custody is hardware touch tokens for all four keys, so no key can be copied and each signature is Nick's physical touch; signing happens in a clean environment (a verified read-only live USB or a dedicated offline device), where checking the digest on his phone is meaningful (review 1, re-review 1, third pass; Q2). Signing a release into a channel *is* the promotion act. The app compiles in the feed's address and the public keys. It checks the signature, the channel, a bounded lifetime, a time-bounded monotonic counter and the version, then the file's SHA-256 and size, then the platform signature. It checks again immediately before installing (review 3, 4).
4. **Linux:** a signed APT repository, one suite per channel. Its pool entries redirect to the GitHub release assets. The only trust bootstrap is installing an attested `.deb`, which carries the keyring with two APT keys from day one (review 6, 7). On Linux the APT signature is the **only** signature in the install path, and the package's maintainer scripts run as root. That is why the APT key has the strictest custody (review 8). The app never runs `sudo` or `pkexec`.
5. **Windows and macOS:** an in-house verifier and installer hand-off in the Electron main process, with no new dependency. It waits on platform code signing: Azure Artifact Signing, USD 119.88 a year, for Windows; the Apple Developer Program, USD 99 a year, plus notarization and the #1751 release job, for macOS. Until then these platforms get the notice and the verified manual download.
6. **By 19 December:** an "update available" notice in the desktop app (#2900, phase 0), under four conditions (review 9):
   - no downgrade;
   - a field allow-list;
   - its own credential-free fetch that reports "unknown" on failure;
   - an honest trust statement.

   It opens only the fixed GitHub release page and downloads nothing. It fits the existing manual policy, but it compiles in the `njdaniel/conch` path, so Nick first commits to keeping that namespace (review 10, Q14). Linux APT by 19 December is a stretch. Windows and macOS in-app installs are not feasible by then.

## 1. Audit: what exists today

### 1.1 Packaging

| Platform | Artifact | Built by | Where |
| --- | --- | --- | --- |
| Linux x86_64 | `conch-desktop_<ver>_amd64.deb`; Debian version `0.1.0~alpha.N`, renamed with a dot for the asset (#2506) | `scripts/desktop-deb.sh` (`dpkg-deb --root-owner-group`; layout `:20-32`), job `desktop-deb`, `.github/workflows/release.yml:204-325` | attached to every `v*` release (102 MB for `v0.1.0-alpha.31`) |
| Windows x64 | `Conch-<ver>-unsigned-preview-setup.exe`, a per-user NSIS installer | job `desktop-windows`, `release.yml:327-488`; config `desktop/build/electron-builder.config.json:27-31,44-53`; per-user only, `desktop/build/installer.nsh:8-15` | attached to every `v*` release (130 MB) |
| macOS arm64 | `Conch-<ver>-arm64-unsigned-preview.dmg` | CI job `desktop-macos`, `.github/workflows/ci.yml:1011-1014`; config `electron-builder.config.json:32-43` (`identity: null`, `notarize: false`, `writeUpdateInfo: false`) | **CI artifact only, never released** (`docs/desktop/macos.md:1-12`); release job #1751 is a stub |
| Android | `conch-android-<tag>.apk` | `release.yml:534-647`, signed in `android-sign` | every release |

The app's bundled voice helper must report the app's own version. A release build refuses otherwise (`scripts/desktop-build.sh:22-25`; `release.yml:466-472` for Windows). The app's user data lives outside the install tree: `~/.config/conch-desktop` on Linux (`docs/design/linux-desktop.md:307`) and per-user `%APPDATA%` on Windows, where `deleteAppDataOnUninstall` is false (`electron-builder.config.json:50`). A person can move it with `--user-data-dir`, and with `--allow-shared-user-data-dir` into a directory other local accounts can write (`desktop/main/data-root.ts:12-19,40,45`). §3.8 does not trust that directory for updates.

### 1.2 Signing, attestation and checksums

- **Release attestation.** Only the `attest` job holds `id-token: write` and `attestations: write` (`release.yml:786-882`). It asserts the exact file set (`:812-831`), writes one `checksums.txt` over every asset (`:847-850`) and `release-evidence.json` (`:852-869`), and attests all of them with `actions/attest-build-provenance` (`:871-874`). `publish` re-verifies each attestation, pinned to the workflow and the tag, before it creates the release (`:926-934`).
- **The release approval.** The `release` environment admits only `v*` tags and needs Nick's approval. It holds the Android keystore and nothing else (`release.yml:674-693`, secrets `:740-742`). `attest` needs `android-sign` and `publish` needs `attest`, so that one approval releases the whole build (ADR-019 Decision 6, `docs/adr/ADR-019-release-engineering.md:40`; release skill `.claude/skills/release/SKILL.md:109-125`). Agents work under Nick's GitHub account (ADR-019 Decision 5, `:38`), so the approval limits *when* a secret is used, not *who* releases.
- **Code signing.** Windows is **unsigned** ("unsigned preview" in the asset name, `release.yml:444`, and in the notes, `:949`). macOS is unsigned and unnotarized. The `.deb` has no detached signature (Q-D6-4, `linux-desktop.md:309`). The Android APK is signed with the release key in `android-sign`. The decision to stay unsigned through alpha is decision 25 of `00-design.md` §4, adopted 2026-12-01.
- **Releases.** A pre-release tag is published at once as a GitHub pre-release; a plain tag is a draft that Nick publishes (`release.yml:953-975`). Immutable releases were turned on 2026-12-05 (Nick, on #2331) and apply to releases published from then on. The API reports `immutable: true` for `v0.1.0-alpha.30` and `v0.1.0-alpha.31`, and `immutable: false` for `v0.1.0-alpha.27` and earlier (checked 2026-12-14; review 8). For current and future releases no asset can be added after publication, so a later signature or feed cannot be attached to the release itself. Assets of alpha.27 and earlier can still be changed by anyone holding the account, which is one more reason the feed pins hashes.

### 1.3 Channels

There is no channel in code. The R5 design proposes nightly, alpha, beta and stable. Nightly is never a GitHub Release, promotion never rebuilds, and updates only move forward (`04-deploy-and-distribution.md` B2). Nick adopted the names on 2026-12-01 (#2331, decision 24), and through phase 3 only alpha exists. #2522 proposes the ADR that would record them; it is not yet drafted as a file.

### 1.4 Existing update checks and notices

| Where | What it does | Source |
| --- | --- | --- |
| Web client | Polls `/healthz` every 5 minutes and on focus. When the server's version changes, it shows "Conch was updated. Reload…"; it never reloads by itself | `web/src/UpdateNotice.tsx:5-15,20-40`; spec `web/e2e/54-update-notice.spec.ts:1-4` (#1534) |
| Desktop, Linux | Notices that the installed files were replaced under the running app (the stamp `resources/version`, read on focus and every 10 minutes). It offers Restart and never restarts by itself; a call continues | `desktop/main/installed.ts:1-29,36` (#1600); user docs `docs/desktop/linux.md:178-197` |
| Desktop, unsupported server | When the server's version is not on the app's list, a row links to the GitHub release of the server's tag, never to a server-provided page (#2594 security review). It does no version comparison and no existence check | `web/src/platform/desktop/ui/text.ts:203-216` |
| Server download page | `/get-conch` builds GitHub download links from the server's own version, against a fixed repository root | `internal/server/download.go:14-18,45-60` |
| Desktop compatibility | Exact-match allowlist of server tags. A release build lists only its own tag plus `compat-extra.json`, a development build the hand list | `desktop/main/compat.ts:8-10,44-76`; `desktop/build/compat.json`; `desktop/build/compat-extra.json`; `scripts/desktop-build.sh:22-25` |
| External links | Main opens any HTTPS URL the page passes with a user gesture | `desktop/main/links.ts:126-181` |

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
| ADR-019 | an organisation transfer "should come before clients compile in the release URL" | `docs/adr/ADR-019-release-engineering.md:77` |
| #780 | "Automatic update service is deferred unless separately designed" | issue body |
| User docs | "Updates are manual. The app does not download anything." | `docs/desktop/linux.md:180` |

The draft ADR changes Q-D6-8, D1-8's update clause, Windows §9.5, macOS §12.4 and decision 27's apt half. It also narrows decision 25: signing becomes the precondition for in-app installs, not something deferred past alpha.

### 1.6 Dependency rules that bear on the choice

`desktop/deps-allowlist.txt:5` says "Every entry is a devDependency: nothing from node_modules ships in the app." `electron-updater` is a runtime dependency and would be the first package shipped from `node_modules`, along with its own dependency tree (**memory, not checked:** `builder-util-runtime`, `fs-extra`, `js-yaml`, `lazy-val`, `semver` and others). It would need Nick's sign-off, an allowlist line and a change to that rule. Node's `crypto` (Ed25519), Electron's `net` and `safeStorage`, and `child_process` are part of the pinned Electron 44.10.0 and add nothing.

## 2. Platform matrix

| | Linux `.deb` | Windows | macOS |
| --- | --- | --- | --- |
| **Exists** | Released `.deb` with checksum and attestation; root-owned `/opt` install; AppArmor profile; replaced-under-running-app notice (#1600); manual update doc | Released per-user NSIS installer, unsigned; checksum and attestation; per-user data kept on uninstall | Unsigned DMG as a CI artifact only; electron-builder config ready for a zip (Squirrel.Mac) later |
| **Missing** | APT repository; two repository keys; keyring and sources in the package; in-app notice of a newer release; channel suites; an expiry watch | Authenticode signing; signed feed; in-app download, verify and silent per-user install; locked-file handling on update | Developer ID signing, notarization and stapling; a release job (#1751); any released build; in-app update |
| **Install mechanism** | `apt` (OS-managed). The app hands off; it never escalates | In-app: download, verify, re-verify at install, then run the signed NSIS installer silently, per-user, on restart | In-app: download the zip, verify, re-verify at install, replace the bundle on restart (in-house), or Squirrel.Mac (assess in #2899) |
| **Signing prerequisite** | Two OpenPGP repository keys (Ed25519) on hardware touch tokens (recommended, Q2) | Azure Artifact Signing Basic, **USD 9.99 a month, USD 119.88 a year** (`docs/design/windows-signing.md:13`, prices of 2026-11-12). Alternatives: SignPath Foundation (free, at their discretion, publisher shown as "SignPath Foundation", `:16`); an IV certificate with a cloud signer, about USD 310 a year (`:224`) | Apple Developer Program, **USD 99 a year** (`docs/design/macos-desktop.md:416`), with Developer ID and notarization, which has no separate charge stated |
| **Other costs** | Hosting of the metadata (§4.2): free tier expected, **memory, not checked**. Touch tokens, if chosen (Q2): about USD 55 each, two or more, **memory, not checked** | Identity validation lead time; Smart App Control blocks unsigned builds outright (`windows-signing.md:63`) | A Mac for MF17 hardware checks. Nick has none; testers do |
| **Blockers** | ADR acceptance; key ceremony (Nick); hosting choice and credential (Nick); security review | Signing enrollment (Nick's accounts, eligibility: an individual in the USA or Canada, `windows-signing.md:222`); #780's open hardware gates; no auto-installer while unsigned (R5 B3) | Developer Program enrollment (#1988); MF13, MF14 and MF15 (#1749 to #1751); keychain behaviour across an unsigned-to-signed change (`macos-desktop.md:388`) |
| **Earliest in-app install** | n/a (OS-managed) | The first alpha after signing is live in `release.yml` | The first alpha after #1751 ships a notarized build |

Other Linux formats are assessed separately, as #2895 asks. AppImage has no OS update path; its usual self-update (zsync) would be a new mechanism and dependency. Flatpak needs a portal and input review: the push-to-talk and capture paths are unverified under its sandbox. RPM needs a second repository format. All stay "not offered", as Q-D6-5 says (`linux-desktop.md:310`).

## 3. Trusted metadata

### 3.1 Principles

1. **No instance-controlled executable updates.** A Conch server never supplies an update URL, a version to install, a file, a hash or a key. The app reads its feed only from an address compiled into it. A server's claimed version only *annotates* the signed releases the app already shows (§3.6); it never hides one and never selects a download unless it equals a signed feed tag. Any URL the app opens is built from a fixed prefix plus a validated tag.
2. **The bytes are the release's bytes.** On Windows and macOS the app enforces this: it accepts a file only if its SHA-256 and size match the signed feed, and `update-prepare` derives the feed from the attested release (§3.3). On Linux it is a **publishing rule, not a client check** (review 8). `apt` checks the hash in the signed `Packages`, and whoever holds the APT key decides what `Packages` lists. The prepare step only lists hashes of attested release assets.
3. **Independent checks, where the platform allows.** Windows and macOS need two signatures before anything runs: the offline feed signature (our key) and the platform code signature (Authenticode, Developer ID). A feed alone cannot make an unsigned binary installable, and a platform signature alone cannot make a release offered. **Linux has one signature in the install path,** the APT repository key, and the package it admits runs maintainer scripts as root. The feed only drives the notice on Linux. That is why the APT key gets the strictest custody (§3.3, §4.3).
4. **Fail closed, quietly.** A check that cannot complete (offline, expired, bad signature, rate-limited) installs nothing and keeps the current version working. It is reported as "unknown", never as "up to date". The app says so when the person asks, or after a long silence (§5).

### 3.2 The feed

One feed per **component, channel and platform**, under a versioned path, for example `/v1/desktop/alpha/linux-x64.json`. Beside it is a **signature list**, `….json.sigs`, which holds one or more Ed25519 signatures over the same bytes, each with its `key_id` (review 14). The feed is generated from the release's attested files and signed offline (§3.3).

```json
{
  "type": "conch-update-feed",
  "version": 1,
  "component": "conch-desktop",
  "channel": "alpha",
  "platform": "windows-x64",
  "issued_at": "2026-12-20T10:00:00Z",
  "expires_at": "2027-01-19T10:00:00Z",
  "releases": [
    {
      "tag": "v0.1.0-alpha.32",
      "app_version": "0.1.0-alpha.32",
      "helper_version": "0.1.0-alpha.32",
      "debian_version": "0.1.0~alpha.32",
      "asset": "Conch-0.1.0-alpha.32-setup.exe",
      "sha256": "…64 hex…",
      "size": 130370122,
      "servers": ["v0.1.0-alpha.32"],
      "release_evidence_sha256": "…"
    }
  ]
}
```

- **No separate sequence counter** (review 3). `issued_at` is the monotonic value. A client refuses an `issued_at` more than 5 minutes ahead of its clock, so the stored value can never be pushed decades ahead. `expires_at − issued_at` must not exceed a compiled-in maximum of **45 days**.
- `releases` holds the newest few releases (for example 8), newest first. `servers` is that build's generated `out/compat.json` list. `debian_version` is used only in commands shown on Linux (§4.6), after a pattern check.
- `asset` is a file name only. The download starts at `https://github.com/njdaniel/conch/releases/download/<tag>/<asset>`, which the app builds after validating `tag` and `asset` against fixed patterns. GitHub answers with a redirect to its asset host (`release-assets.githubusercontent.com`, confirmed by the review). The rule is therefore (review 13):
  - the first request is always to `github.com` on that path;
  - only HTTPS redirects are followed, at most 5 hops;
  - the transfer aborts as soon as it exceeds the feed's `size`;
  - each resume starts again with a fresh request to `github.com`.

  The hash, not the host, is the integrity check.
- The shape is a `pkg/schema` type, `UpdateFeed` v1, with golden fixtures and a generated TypeScript type (golden rule 2). It goes through the `schema-change` skill. It is new, not a breaking change, but it is still Nick's to sign because it is a wire shape clients trust. It is the desktop part of R5's `release-index.json`: 00-design.md §3.3 collapses R5's `channel.json` into that index, and this feed is one channel's signed view of it.
- **The signature is raw Ed25519 over a domain-separated message:** `conch-update-feed-v1` || `0x00` || **SHA-256(feed bytes)** (review 21; third pass). The digest form is fixed before `UpdateFeed` v1 freezes, because token applets sign digests, not whole files. The update keys sign nothing else. It is verified in Electron's main process with `crypto.verify(null, message, publicKey, sig)`, which adds no dependency. The review **confirmed** this on the pinned Electron 44.10.0 binary: the RFC 8032 test vector verifies, tampered inputs and a malleable signature are refused, and SPKI and JWK import work. It also confirmed that BoringSSL has no `blake2b512`, so minisign's default pre-hashed mode is out. If minisign is the signing tool, it signs in legacy (`-l`) mode, which is plain Ed25519 (over the message above). The Go side, a `conch version --check` later, uses `crypto/ed25519`.
- **Strict parsing.** Unknown keys, wrong types and integers above 2^53−1 are refused (review 21).
- **The wire format, as frozen in v1** (#2972; `pkg/updateschema/update_feed.go`, `update_signature.go`, `update_keys.go`, re-exported by `pkg/schema` (#3032); fixtures `pkg/schema/testdata/update-*`). Decided under Nick's delegation (#2901, decision 5); Nick signs the type off.
  - **The signature list** (`<feed>.json.sigs`) is JSON, decoded as strictly as the feed: `{"type": "conch-update-feed-signatures", "version": 1, "signatures": [{"key_id": "…", "signature": "…"}]}`. At most 4 KiB and 1 to 8 entries, each `key_id` at most once, and a list with any malformed entry is refused whole; all of it before any signature is checked. The list is not signed; only a signature that verifies is trusted.
  - **`key_id`** is the lowercase hex of the first 8 bytes of SHA-256 over the raw 32-byte Ed25519 public key (16 hex digits). It only says which key to try. An unknown `key_id` is skipped, never trusted, and the verifier refuses a key set whose entries are not filed under their own `key_id`.
  - **`signature`** is the raw 64-byte pure Ed25519 signature (RFC 8032; not Ed25519ph) in lowercase hex, 128 digits. Hex rather than base64, so each signature has one spelling.
  - **Acceptance:** any listed signature that verifies, under the trusted key its `key_id` names, over `conch-update-feed-v1` || 0x00 || SHA-256(feed bytes), accepts. An empty key set, an empty or over-cap list, a malformed entry, or no verifying signature by a trusted key refuses. Go's `crypto/ed25519` refuses a non-canonical S; the desktop verifier must too (Node's `crypto.verify` does, per the review above).
  - **Strictness, beyond the bullet above:** a repeated key at any level, a key in another letter case, a missing key, a `null`, a number that is not a plain integer literal (`1.0`, `1e3`, `-0`), bytes that are not UTF-8 and trailing data are refused. Times are RFC 3339 in UTC, whole seconds, with `Z` (`2026-12-20T10:00:00Z`): one spelling per instant. This deliberately breaks `pkg/schema`'s usual rule that decoding tolerates unknown fields; a new field is a new version under a new path prefix.
  - **Field rules** (`UpdateFeedV1.Validate`): `app_version` is the tag without its `v`; `debian_version` is present on `linux-x64` only and equals `app_version` with its first `-` as `~`; `asset` is a plain file name (letters, digits, `.`, `_`, `-`, starting with a letter or digit, no `..`, not ending in `.`, at most 200 bytes, never a Windows reserved device name such as `CON`, `NUL`, `COM0`–`COM9` or `LPT0`–`LPT9` in any case, with or without an extension) ending in its platform's extension: `.exe` on `windows-x64`, `.deb` on `linux-x64`, `.zip` on `macos-arm64` (the updater's zip of §6.3, not the DMG); `sha256` and `release_evidence_sha256` are 64 lowercase hex digits; `size` is 1 to 2^53−1; `servers` lists 1 to 64 distinct release tags; `releases` holds 0 to 8 entries, strictly newest first by SemVer precedence; `expires_at` is after `issued_at`. Platforms are `linux-x64`, `windows-x64` and `macos-arm64`.
  - **The trusted keys** are `internal/updatekeys/keys.json` (`schema.UpdateKeysV1`: `type` `conch-update-keys`, `version` 1, and `keys` of `key_id`, `public_key` in 64 lowercase hex, and `name`). It is empty until the key ceremony (#2979). Its loader refuses the published test keys (the fixture key in `pkg/schema/testdata` and the five RFC 8032 §7.1 Ed25519 keys) and every **small-order public key**.
  - **Small-order keys** (security review of #2983). Go's `crypto/ed25519.Verify`, and BoringSSL's behind Node's `crypto.verify`, accept a public key that is a point of small order. Under such a key a signature can be forged without any private key: under the identity point (`01` then 31 zero bytes), R = the base point and S = 1 verifies for **every** message. `schema.UpdateKeyHasSmallOrder` refuses libsodium's `ge25519_has_small_order` blocklist (7 encodings, canonical and non-canonical y), compared byte for byte after clearing the sign bit, so both signs are caught. The key list and `VerifyUpdateFeed`'s key-set check both apply it. **The desktop verifier (#2902) must carry the same list and refuse such a key at build time and at load**, because `crypto.verify` will not.
  - **Bind the feed to the request.** A feed is read with `schema.VerifyAndParseUpdateFeedV1(feed, sigs, keys, channel, platform)`, which verifies, then parses strictly, then refuses a `component`, `channel` or `platform` other than the one requested. Without that last step a validly signed beta or Windows feed served at the alpha Linux path would be read as if it belonged there (§3.5). Every client uses it, or its TypeScript mirror in #2902.
  - **For `update-sign` (#2975):** it runs `ParseUpdateFeedV1` on the exact bytes it is about to sign, and refuses to sign anything that fails. A feed it signs is therefore always one a client can read.
  - **For the desktop verifier (#2902)**, beyond §3.4:
    - Verify the signature over the **raw fetched bytes** first, then decode them with `new TextDecoder('utf-8', { fatal: true, ignoreBOM: true })`, so invalid UTF-8 and a byte-order mark are refused rather than repaired, and only then parse.
    - `JSON.parse` keeps the last of a repeated key where Go's strict decoder refuses it, so the verifier must also refuse repeated keys itself (or reject any document that does not round-trip), not rely on `JSON.parse`.
    - Implement `UpdateFeedV1.Validate`'s field rules; the generated TypeScript validators check keys and types only.
    - The replay checks are the client's: refuse an `issued_at` below the stored one (and an equal one with a different feed hash); refuse a lifetime (`expires_at − issued_at`) above 45 days; never offer a tag at or below the installed version.
  - **A cross-implementation vector** for the desktop verifier: the RFC 8032 TEST 1 key signing `update-feed-v1.json` gives the signature pinned in `pkg/schema/update_signature_test.go`.

### 3.3 Who signs, with which key, and where the key lives (review 1)

**Custody is a property, not a place.** The ADR states it so:

- **(a)** No private update or APT key is readable by the OS account that agents, CI or any automated tool run as.
- **(b)** Each signature needs Nick's physical act at the moment of signing.
- **(c)** The signing step runs code that agents cannot modify, and it shows Nick what he signs.

On Nick's machine, agents run as his own user, with his files, his `PATH` and his gpg-agent. Without (a)–(c), an offline key file in his home directory protects against a compromised GitHub account but not against a compromised agent session. A compromised session is the same threat by another route: a process running as Nick could:

- copy the encrypted keys and guess the passphrase offline;
- change the promote script, or `gh`, `jq` or `gpg` on `PATH`, to capture the passphrase or swap the bytes signed;
- use gpg-agent's cached key for its cache window.

**A separate OS account alone does not meet the property on this workstation** (re-review 1). The account agents run as (`nick`) is in `sudo`, `docker` and `libvirt`, and `/var/run/docker.sock` is writable by it. Any of these is a route to root, and root reads every account's files. Typing a password with `su` in a desktop terminal also exposes it through the terminal's pty to processes of the desktop user. So a software-key account on the same machine is safe only if the agents' account has **no route to root**:
- not in `sudo`, `docker`, `libvirt`, `lxd` or `disk`;
- no root-capable password typed anywhere that account can observe.

Nick's daily account fails that precondition. **Tokens on this workstation are not enough either** (third pass). Root controls both the screen and the bytes sent to the token. A rooted workstation can therefore display the real, public digest, so that Nick's phone check passes, while it sends other bytes to be signed. With tokens on this workstation, the signing tool and its ledger also sit in Nick's own writable account. Custody is therefore Nick's decision (Q2), with this recommendation:

1. **Recommended: a clean signing environment for every ceremony, with the keys on hardware tokens.**
   - **The environment.** Either boot the workstation from trusted read-only media, or use a dedicated offline device.
     - **Read-only media:** a live USB of a distribution image whose checksum and signature Nick verified once, kept read-only. No purchase.
     - **A dedicated device:** a small offline machine, for example a refurbished laptop or mini PC, about USD 150 to 300 (**memory, not checked**).
     - Either way, the environment is offline for the signing step. Its `update-sign` and its ledger live in that environment (on the read-only image plus a small dedicated data stick), never in a workstation account.
     - Bundles come in, and signed bundles go out, on removable media.
   - **The keys** are on hardware tokens: the feed primary and backup, and both APT keys, on at least two tokens, one kept off-site. Cost about USD 55 each, so USD 110 to 220 (**memory, not checked**). Token hygiene:
     - **Touch policy "fixed"** on the OpenPGP applet ("always" on PIV), so every signature needs a touch and the policy cannot be lowered later.
     - The default admin PIN and PUK are changed.
     - Keys are **generated on the token**, or imported only inside the clean environment.
     - The tokens are used for nothing else, and are plugged in only at ceremonies.
     - The APT keys are OpenPGP Ed25519 keys. The feed keys are Ed25519 keys on the OpenPGP or PIV applet, which sign the digest form of §3.2. #2901 confirms that path on the chosen token.
   - **What this gives:** properties (a)–(c) hold. No key can be copied, nothing is signed without Nick's touch, and the code that signs and what it displays are outside the workstation's control. The phone check is then meaningful: Nick compares the digest the clean environment shows with the public release page on his phone, before touching.
   - **The cost:** a reboot (or a second machine) per ceremony. `update-sign --refresh` (§3.3) makes the 14-day APT re-sign a small offline step that needs no bundle.
2. **Alternative, an explicitly accepted risk: tokens on the workstation.**
   - Keys cannot be copied, and nothing is signed without a touch.
   - **Property (c) is not met.** A rooted workstation can swap what is signed at a ceremony, and **nothing in the ceremony mitigates that**; the phone check does not.
   - Nick would accept that in writing.
   - **Pair it with an independent monitor.** A scheduled job, not on this workstation (for example a CI cron with no secrets, or a small job on the droplet), compares every published `Packages` stanza and feed entry against the attested release assets and `update-manifest.json`, and alerts Nick's phone on any mismatch. **It detects; it does not prevent.**
3. **Also stronger: agents run as their own unprivileged account** (no `sudo`, `docker`, `libvirt`, `lxd` or `disk`). That removes the workstation's route to root for agents and helps every option. It costs a change to how every worker, worktree and tool on this machine is set up.
4. **Not acceptable:** software keys in any account on this workstation while the agents' account has a route to root.

**Entering the signing context.** In the recommended option, the clean environment itself. Otherwise, a **console login** (a virtual terminal, Ctrl+Alt+F3), and **never `su`** from a desktop terminal. Token PINs go through pinentry.

**No secrets on argv** (re-review 9). `/proc` is not mounted with `hidepid`, so any process can read any command line. PINs and passphrases go through pinentry or standard input, never as arguments.

**Installing `update-sign`** (re-review 10). The copy that signs is installed from a specific commit: Nick reads the commit hash on the **merged PR** in his browser and installs from that hash. In the recommended option it goes into the clean environment's image or data stick; otherwise into a directory agents cannot write. Any change to `update-sign` is a PR Nick merges himself, like an approval-path PR.

**The promote flow is split into three steps** (review 1):

| Step | Runs as | Network | Key | What it does |
| --- | --- | --- | --- | --- |
| `update-prepare <tag> <channel>` | Nick or an agent | yes | none | Downloads the release files; verifies every attestation with `gh attestation verify --signer-workflow …/release.yml --source-ref refs/tags/<tag>`, plus `checksums.txt` and the `release-evidence.json` gates; refuses drafts, out-of-grammar tags and non-increasing versions. Writes an **unsigned bundle**: the feeds, the APT `Release` and `Packages` files, and a `summary.txt` |
| `update-sign <bundle>` | Nick, in the clean signing environment (Q2), with the tokens | none used | yes (tokens) | The pinned copy (above). Obeys the **derivation invariant** below. Shows the tag, the versions, every asset's SHA-256, the times it chose and the **SHA-256 of `checksums.txt`**. Nick compares the digest it shows, on his phone, with the GitHub release page (`release-evidence.json`'s `candidate_sha256`). After his touch, it signs the feeds (domain-separated Ed25519) and `InRelease` and `Release.gpg` (with both APT keys during rotation), and writes a signed bundle |
| `update-publish <signed bundle>` | Nick or an agent | yes | none | Verifies the signatures with the public keys in the repository and deploys the bundle to the update host in one atomic deployment (§4.5). Holds only the host token |

**The derivation invariant** (re-review 3). Every byte `update-sign` signs is derived by `update-sign` itself, from exactly three sources:
1. **Release files whose hashes are in the `checksums.txt` Nick compared:**
   - the `.deb` itself, for every `Packages` control field (`Package`, `Version`, `Depends`, `Installed-Size` and the rest are read from the package's own control file);
   - `update-manifest.json`, for app and helper versions, server lists and asset **sizes** (#2975, decided 2026-12-16). Its own line in `checksums.txt` is checked before it is read, so it is bound to the same attestation as the assets. The asset files are not carried, and the transfer stick holds three small files: `checksums.txt`, `update-manifest.json` and `release-evidence.json`;
   - `checksums.txt` itself, for the asset **hashes**, which must equal the manifest's;
   - `release-evidence.json`, whose SHA-256 the feed records. release.yml writes it after `checksums.txt` and over it, so it is not listed there. It is bound the other way: it must be the tag's base record, its `candidate_sha256` must be the SHA-256 of this `checksums.txt`, and its asset list must equal that file's. That binding does not cover its other fields (commit, CI run), so `update-sign` also shows its SHA-256 for Nick to compare, on his phone, with the file's digest on the release page; otherwise the feed's `release_evidence_sha256` is only an unattested pointer (security review of #2975).
2. **Its own ledger** of earlier signed content, for the older entries a feed or `Packages` keeps listing.
3. **Its own clock and policy**, for every time field.

Further rules:
- It copies every input into its own storage first, follows no symlinks, and re-hashes each copy against `checksums.txt`.
- It never signs a file the bundle supplied. `update-prepare`'s feeds and `Packages` are only a preview, which `update-sign` diffs against its own output and reports.
- The 14-day APT re-sign and an unchanged feed's re-sign therefore need **no bundle at all**: `update-sign --refresh <channel>` re-derives from the ledger and the clock.
- Required tests (#2902):
  - a bundle with an extra `Packages` stanza;
  - an altered older entry;
  - an altered `Depends`;
  - a symlinked input;
  - a file whose hash is not in `checksums.txt`.

  Each must change nothing that is signed, or refuse.

**Time fields and the ledger** (re-review 2). `update-sign` sets `issued_at`, `expires_at`, `Date` and `Valid-Until` from its own clock and its policy (§4.3, Q9), ignoring any value in the bundle. It keeps a **per-feed and per-suite ledger**: the last *signed outputs* themselves (feeds, `InRelease`), which it **verifies by signature against the public keys before use**. A forged or altered ledger fails that check wherever it is stored. A rolled-back or deleted ledger does not: an older, validly signed pair is accepted and lowers the tag and time floors, so the ledger lives on the signing environment's own data stick, and clients' own monotonicity checks bound the damage (security review of #2975). It always signs a strictly greater `issued_at` and `Date` than the ledger's. If its clock is behind the ledger (a clock set back), it uses the ledger value plus one second and warns. **If that value would be more than 5 minutes ahead of its clock, it refuses** and signs nothing: clients and `update-publish` (#3028) refuse such a feed, and writing it into the ledger would raise the floor and freeze the channel until real time caught up. Because a clock that runs ahead cannot be detected when the ledger gives no floor, the confirmation screen shows the computer's clock on a line of its own, for Nick to check against his phone.

- **The ledger's layout** (#2975). A directory passed as `--ledger`, holding the last signed pair of each feed at its published path, `v1/desktop/<channel>/<platform>.json` and `.json.sigs`, and beside them `<platform>.json.tag`: the newest tag the feed has ever listed, so the tag floor survives a feed that lists no release. A feed that does not verify under the committed keys, one file without the other, a malformed tag file, or a symlink is refused. A feed with no floor (no ledger entry, or no release and no tag file) is signed only with `--new-feed`, so a lost ledger is not mistaken for a new channel. After signing, the pair is written to the signed bundle first, then into the ledger: the tag file, the signatures and then the feed, each by rename. A run stopped between the two renames leaves a pair that no longer verifies, which the next run refuses. To recover, copy the signed bundle's `v1/` tree into the ledger.

**The feed key file** (#2975, decision (b), 2026-12-16). This is used when the feed keys are software keys (Q2's "software keys on a dedicated signing device"). It is a format of `update-sign`'s own, built from `golang.org/x/crypto/scrypt` and `chacha20poly1305`, already in go.mod. No `age` CLI and no new module are needed, and #2978 installs nothing extra for it. The package doc in `scripts/update-sign/main.go` is the normative description. It is 145 bytes:

| Offset | Size | Field |
| --- | --- | --- |
| 0 | 16 | magic, ASCII `conch-update-key` |
| 16 | 1 | format version, `1` |
| 17 | 1 | key derivation, `1` = scrypt |
| 18 | 1 | scrypt log2(N): `20` written, 20 to 22 accepted |
| 19 | 1 | scrypt r: `8` |
| 20 | 1 | scrypt p: `1` |
| 21 | 32 | scrypt salt, random |
| 53 | 12 | ChaCha20-Poly1305 nonce, random |
| 65 | 32 | the raw Ed25519 public key |
| 97 | 48 | ChaCha20-Poly1305 ciphertext of the 32-byte Ed25519 seed, then its 16-byte tag |

- The AEAD key is scrypt over the passphrase and salt, with a 32-byte output. The whole 97-byte header is the associated data, so a changed parameter, salt, nonce or public key fails like a wrong passphrase.
- Parameters below the fixed minimum (log2(N) 20, r 8, p 1, which is 1 GiB and about 2 s per attempt) are refused before any key derivation. So is a log2(N) above 22, which bounds the memory a damaged header can demand at 4 GiB.
- After decryption, the seed's public key must equal the header's.
- `keygen` asks for the passphrase twice and requires at least 16 bytes. It writes `NAME.key` (0600) and `NAME.public.json` (the `keys.json` entry), and it opens the written file again before it reports success.
- Passphrases come from the terminal (echo off) or, when standard input is not a terminal, from one line of standard input each. They never come from argv or the environment.
- Decrypted keys and passphrases stay in memory and are wiped after use (best effort in Go). Nothing decrypted is written to disk.

- **Signing is the promotion.** After a release publishes through the existing gates and Nick's one approval on `android-sign`, signing the release into a channel is the act that offers it to installed apps. A release that is never signed into a channel stays a manual download.
- **Agent deny rules** (a recommendation; settings are Nick's): add permission deny rules, like the one for `scripts/voice-pins.sh`, for running or editing the installed `update-sign`, for its ledger and any signing-account path, and for `su`/`sudo` to a signing account. These are a second line only: with a route to root they cannot be the control, and the tokens are. Agents may run `update-prepare` and `update-publish`.
- **Why offline at all.** Agents work under Nick's GitHub account (ADR-019 Decision 5), so a key in CI falls with that account. Decision 23 already chose "key outside CI".
- **The alternative (not recommended now):** a two-tier key, in which the offline root signs a short-lived (90-day) delegation to an online key in the `release` environment, and CI signs every feed automatically. A compromised account can then push a signed, installable update until the delegation expires. Revisit it if per-release signing becomes the bottleneck.
- **Platform signing credentials stay in CI** (Azure Artifact Signing through OpenID Connect in a tag-only environment, `windows-signing.md` §4; Developer ID in #1751). On Windows and macOS an install needs both the platform signature and the offline feed signature (§3.1(3)).

### 3.4 Verification in the app

In the Electron main process, in a new module (`desktop/main/updates/`), never in the renderer:

1. Fetch the feed and its `.sigs` from the compiled-in base with `net`, over HTTPS only. The request carries no credentials, no cookies and no identifiers beyond the default user agent, does not follow redirects for the feed, has a size limit of 64 KiB and a timeout of 30 s.
2. Verify: accept if **any** signature in `.sigs` verifies under **any** compiled-in public key (primary or backup, plus any rotation key; review 14). The `.sigs` file is capped at 4 KiB and 8 signatures; anything larger is refused before any verification (re-review 8).
3. Parse strictly (§3.2). Check `type`, `version`, `component`, `channel` (equal to the app's channel) and `platform` (equal to the running platform).
4. **Lifetime and freshness** (review 3, 16):
   - Refuse if `expires_at − issued_at` exceeds 45 days, if `expires_at` is past, or if `issued_at` is more than 5 minutes ahead of the local clock.
   - Refuse if `issued_at` is before the highest `issued_at` this install has accepted for this channel, or before the **app's own build time**. That floor gives fresh installs, and installs with a lost `state.json`, a starting point instead of none.
   - **An equal `issued_at` must be the same feed.** The app stores the accepted feed's SHA-256 beside its `issued_at`, and refuses an equal timestamp with a different hash (re-review 2). `update-sign`'s ledger guarantees that a legitimate feed never reuses a timestamp (§3.3).
   - **A clock more than 1 day behind the stored value** is reported as "Updates unknown: check your computer's clock". Stored state is **never lowered** for a clock (re-review 4). The stored state is reset only when the app's own version changes (an install from any source), and then the new build-time floor applies.
   - A missing or corrupt `state.json` is treated as a fresh install.
5. **Candidate:** apply §3.6, and refuse a candidate whose version is not greater than the running one by SemVer precedence. There is no automatic downgrade, ever.
6. Download the asset (§3.2 and §3.8), then check its size and SHA-256 against the feed.
7. Platform check:
   - **Windows:** Authenticode valid, pinned to the signer's **identity**, not the display name. With Azure Artifact Signing the leaf certificate changes daily and the subject is a legal name, so the pin is the per-identity EKU OID recorded at enrollment (**memory, not checked**; #2898 confirms it). PowerShell runs by absolute path (`%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe`), with the file path passed as an argument and never interpolated into the script. The installer's signed embedded version (`FileVersion`) must equal the feed's `app_version` (review 11, 12).
   - **macOS:** `codesign --verify --deep --strict` and `spctl -a`, the Team ID pinned, and `CFBundleShortVersionString` equal to `app_version`.
   - **Linux:** §4.6.
8. **At install time, again** (review 4): the staged entry's `tag` and `sha256` must be in the newest accepted feed, and that feed must be unexpired. Re-fetch the feed if it is older than 1 hour; **if that re-fetch fails for any reason, nothing installs** and the person is told to try again (re-review 5). Re-hash the file and re-run step 7 **immediately** before launching the installer. Then run it from the private cache (§3.8).

### 3.5 Downgrade, replay, freeze and withdrawal

| Attack | Defence |
| --- | --- |
| Replay an older signed feed | `issued_at` is monotonic per channel and persisted, together with the accepted feed's hash. An older feed, or a different feed with the same timestamp, is refused. A fresh install's floor is its build time (§3.4). `update-sign` never signs a non-increasing time (its ledger) |
| Offer an older release (downgrade) | The candidate must be newer than the running version. A downgrade is a manual reinstall with the documented data warning (`docs/desktop/linux.md`, "Downgrade") |
| Relabelled downgrade: an old, genuinely signed build listed under a higher `app_version` (review 11) | The installer's signed embedded version must equal `app_version` (§3.4 step 7) |
| Freeze: keep serving an old, valid feed | Bounded by `expires_at`, at most 45 days after signing. Past expiry the app shows updates as "unknown", and after 7 days says "Update information is out of date (signed on `<date>`)" with a manual-download link |
| Permanent freeze: a key holder signs a far-future `issued_at` or a decades-long lifetime (review 3) | The 5-minute future-skew check and the compiled-in 45-day maximum lifetime refuse both. Nothing a feed carries can push stored state beyond "now" |
| Cross-channel, cross-platform, cross-component | `channel`, `platform` and `component` are inside the signed bytes and must match |
| A withdrawn release still staged (review 4) | **Withdrawal** is a newer feed without the entry. At the next check, or at install time (§3.4 step 8), the staged file is deleted and the person is told "Update `X` was withdrawn" |
| A key removed from the compiled-in set | Stored state holds no key reference. A feed signed only by the removed key no longer verifies, and stored `issued_at` stays valid |

For APT the equivalents are `Valid-Until` (§4.3) and Debian version ordering. With the `~` form, `0.1.0~alpha.32` sorts above `0.1.0~alpha.31` and below `0.1.0`. apt's `Check-Date` option governs time checks (a `Date` in the future, `Valid-Until`), **not** monotonicity; the earlier text was wrong (review). apt does keep the newer `Release` relative to its cached lists (**memory, not checked**), but on a machine with cleaned lists, `Valid-Until` is the only freeze bound.

### 3.6 Which release to show: the exact-tag gate, without a server veto (review 2)

Until #2147 step 3b (negotiated admission), a desktop signs in only to servers on its own list, so the person needs to know which desktop release matches their server. But `S`, the version the active profile's server reports on `/healthz`, is unauthenticated (`desktop/main/profiles/activation.ts:211-229`, `compat.ts:70-76`). The rule is therefore **total**, and a server can only add annotations:

1. **The newest signed release newer than the running one is always shown,** whatever `S` says. No value of `S` (missing, malformed, older, newer or in between) hides it.
2. **If `S` is a valid tag that appears in the signed feed and is newer than the running version,** that entry is marked "matches your server". If it is not the newest, it is shown beside the newest.
3. **If `S` is newer than every feed entry,** the line "Your server runs `S`; a matching desktop is not in the update channel yet" is added.
4. **If `S` is older than the running version,** the line "This server runs an older version than this app" is added. Nothing older is offered.
5. **If `S` is missing or malformed,** there is no annotation.
6. **For each saved profile whose last-known server version is not in a candidate's `servers` list,** the candidate shows "won't sign in to `<server name>` until it upgrades" before the person installs.
7. **Automatic background download** (Windows and macOS) happens only for the entry equal to `S` when `S` is a feed tag, or, when no server is known, for the newest. Otherwise the person chooses which to download.

A hostile server can therefore add a misleading line, but it cannot hide a signed release, choose a file, or keep its users on an old build beyond what the person accepts. #2902 tests all five `S` cases. When negotiated admission lands, `servers` becomes a protocol range and annotation 6 becomes the main rule.

### 3.7 Channels and isolation

- Through phase 3 only **alpha** exists (decision 24). Beta and stable feeds are created when #2336 promotion exists. **Nightly never gets a feed:** it stays a CI artifact.
- The channel is set at build (`CONCH_UPDATE_CHANNEL`, defaulting to the tag's pre-release identifier). It can be changed in Desktop settings only toward a **less** stable channel, and only through a gesture-gated IPC verb that main checks (review 17). Moving toward a more stable channel waits until that channel's version passes the running one, as Chrome does (**memory, not checked**). It never downgrades. On Linux the app cannot change the root-owned APT suite; it shows the one-line edit instead (§4.6).
- Each channel has its own feed path, its own APT suite, its own `channel` value inside the signature and its own tag grammar: `-alpha.N` for alpha, `-beta.N` or `-rc.N` for beta, plain for stable. `update-prepare` and `update-sign` both refuse a tag outside the channel's grammar.

### 3.8 Downloads, the private cache, interruption and storage (review 5)

- **The cache is private and never derived from `--user-data-dir`.** It lives in a fixed per-user OS location (re-review 6):
  - **Windows:** `%LOCALAPPDATA%\conch-desktop-updates\`. The app creates it and checks its DACL by **comparing SIDs** through PowerShell, which is **new code**. `data-root.ts:14-23` checks the data root by path only and reads no ACL (third pass). The rule: the owner and every allow entry must be the user's SID, SYSTEM or Administrators. `state.json` lives there too.
  - **macOS:** downloads in `~/Library/Caches/chat.conch.desktop/updates/`, which the OS may purge (a purge only costs a re-download). `state.json` goes in `~/Library/Application Support/chat.conch.desktop-updates/`, which is not purgeable and not derived from `--user-data-dir`.
  - **Linux:** no downloads. `state.json` lives in `$XDG_STATE_HOME/conch-desktop/updates/` (default `~/.local/state/conch-desktop/updates/`), mode 0700.
- **One updater at a time.** Several app instances (one per profile directory) share the one cache and state, so the updater takes an exclusive **lock** in the cache directory. A second instance only reads the state, and shows the notice (re-review 6).
- If the data-root verdict is `allowed`, meaning a shared user data directory (`data-root.ts:45,66`), the app still **checks and notifies, but never downloads or installs**. It offers the manual download instead.
- Download into `<cache>/<tag>/<asset>.part`, with HTTP `Range` resume. Ranged requests work after GitHub's redirect: the review got a 206 with `accept-ranges`. Retry with backoff of 1 min, 5 min and 30 min, then wait for the next scheduled check.
- On completion, check the size, then the SHA-256, then rename to the final name. A `.part` file is never executed or handed off. A hash mismatch deletes the file and reports a "tampered or corrupted download" failure (§5).
- Check free space first (twice the asset size). Keep at most one verified pending update and delete older ones. Delete a staged file that a newer feed withdraws (§3.5).
- **Never start a download during a voice call or a screen share, and pause one that is running** (a 100 MB download competes with the call). Resume when the call ends.

### 3.9 Key bootstrap, rotation and loss

- **Bootstrap.** The first app with updates is installed manually and verified with `checksums.txt` and `gh attestation verify`, as today. It carries the public keys, so the manual verification of that one install is the trust bootstrap.
- **The ceremony** (Nick, under the custody property of §3.3):
  - Generate the primary and backup feed keys, and **two** APT keys.
  - Commit the public halves. Record the full fingerprints in the tagged docs.
  - **Prove the backup once** by signing a test feed with it and verifying it in a test build.
- **The backup is a co-equal root from day one** (review 15). It lives on its own token, kept off-site, never as a printed plaintext seed. (If Nick chooses software keys on a dedicated signing device instead, it is encrypted under its own passphrase on separate media.)
- **Rotation without stranding installs** (review 14):
  - Feeds carry a signature *list*, so during a rotation `update-sign` signs with both the old and the new key.
  - Old installs verify the old signature and new installs the new one.
  - The old key is dropped only when it is **retired** (no longer used to sign), never by counting installs, because there is no telemetry.
  - The feed path's `/v1/` prefix lets a format change run beside the old one.
- **Compromise of a feed key.** Stop signing with it and sign with the other key. Ship a release whose compiled-in set drops the compromised key. Installs that have not taken that release still trust the compromised key until they do. That is the residual risk; on Windows and macOS it is bounded by the attacker also needing our platform signature.
- **Loss of both feed keys.** No signed feed is possible. Installs fall back to the manual path, and a release with new keys is installed manually and verified with attestations, as at bootstrap. This is documented in #2902's recovery runbook.
- **APT keys:** §4.3.

### 3.10 electron-updater against an in-house verifier

| | `electron-updater` (NsisUpdater, MacUpdater) | In-house (`desktop/main/updates/`) |
| --- | --- | --- |
| Metadata trust | `latest.yml`, **unsigned**; sha512 of the file; on Windows an optional Authenticode publisher check | Offline-signed feed with channel, bounded lifetime and monotonic `issued_at` (§3.2 to §3.5) |
| Downgrade and replay | Version compare only; no expiry, no replay protection | Yes |
| Server-controlled source | Configurable provider. Our code would have to pin it | Compiled in; nothing else accepted |
| Dependencies | A runtime dependency tree shipped in the app. Breaks `deps-allowlist.txt:5`; needs Nick's sign-off and licence review | None beyond Electron |
| Features | Differential (blockmap) downloads, staged rollouts, a mature NSIS path | Full downloads only (130 MB); staged rollout via the feed later if wanted |
| Size | Large, generic | About 600 to 900 lines of TypeScript plus tests (estimate) |
| macOS | Uses Squirrel.Mac underneath | Swap the bundle ourselves, or Electron's built-in `autoUpdater` (Squirrel.Mac), which ships with Electron and is no new dependency |

**Recommendation: in-house.** The properties the epic requires (signed metadata, downgrade and replay protection, channel isolation, no instance control) are exactly what `electron-updater` lacks, and adding them around it leaves two update models. The in-house path also keeps the "nothing from node_modules ships" rule. Two conditions (review 18):

- **The Authenticode check.** The in-house path re-implements it, and that is where `electron-updater` had its bypasses (**memory, not checked**). #2898's security review concentrates there.
- **Squirrel.Mac on macOS.** #2899 spikes Electron's built-in `autoUpdater` for the install step only, with our feed deciding whether to start it. If Squirrel.Mac needs a local feed server, that server binds `127.0.0.1` only, on a random port, with a single-use path, and serves only the file already verified.

### 3.11 The renderer boundary (review 17)

- The updater IPC takes **verbs only**: `check`, `download`, `install`, `dismiss`, `set-channel`, `open-notes`. Main builds every URL and every path.
- `install` and `set-channel` need a user gesture, which main checks, as the #1600 Restart does.
- `open-notes` opens only `https://github.com/njdaniel/conch/releases/tag/<tag>`, built in main for a tag from the accepted feed. It does not go through the general external-link path, which opens any HTTPS URL the page passes (`links.ts:126-181`).

## 4. Linux: a signed APT repository

### 4.1 Layout

```
<base>/apt/
  dists/alpha/InRelease                clearsigned; Valid-Until; Acquire-By-Hash: yes
  dists/alpha/Release, Release.gpg     for older apt
  dists/alpha/main/binary-amd64/Packages, Packages.gz
  dists/alpha/main/binary-amd64/by-hash/SHA256/<hash>
  pool/conch-desktop_0.1.0.alpha.32_amd64.deb   -> 302 to the GitHub release asset
  dists/beta/…, dists/stable/…         when those channels exist
```

- **No keyring is served from the host** (review 6). The keyring arrives only inside an attested `.deb` (§4.4).
- **One suite per channel** (`alpha`, later `beta` and `stable`); component `main`; architecture `amd64`. `Origin: Conch`, `Label: Conch desktop`, `Suite` and `Codename` both the channel name.
- **The pool redirects.** GitHub Pages cannot host the pool: a 102 MB `.deb` is over git's 100 MB file limit (**memory, not checked**), and Pages has no redirects. The host must issue an HTTP 302 from `pool/<asset>` to the GitHub release asset. The review found this safe: apt checks size and hash from the signed `Packages` wherever the bytes come from, so a swapped target is a failed download. apt refusing HTTPS-to-HTTP redirects is consistent with its "Redirection … is forbidden" message, but was not exercised.
- `Packages` lists the newest few versions per suite, so `apt install conch-desktop=<ver>` works for a matching-server install (§4.6).
- The metadata is generated by `update-prepare`, with `apt-ftparchive` (package `apt-utils`, a Debian tool, not a repository dependency) or a short script tested in CI in an Ubuntu 24.04 container. #2897 decides which.

### 4.2 Hosting (Nick decides)

| Option | Feed | APT with redirects | New account or credential | Notes |
| --- | --- | --- | --- | --- |
| **A. Cloudflare Pages project `conch-updates` at `updates.conchvoice.com`** (chosen in ADR-022) | yes | yes (`_redirects`, absolute targets: **not checked**) | a Pages project and an API token for `update-publish` | Metadata hosting is independent of Conch servers. The atomic switch is modeled in the fake and awaits live confirmation (§4.5). |
| B. A directory on the droplet behind Caddy | yes | yes | none new (deploys are already workstation-run, decision 16) | Couples update availability to a production chat host. Acceptable as a mirror, not as the primary |
| C. GitHub Pages on `njdaniel/conch` | yes | **no** (no redirects; the pool is too large to commit) | enable Pages, plus a `update-feed` branch | Feed only. APT would still need A or B |
| D. GitHub release assets only | no | no | n/a | Releases are immutable, and feeds must change |

What host compromise gives, after §4.4 (review 19):

- a freeze up to expiry;
- apt errors once `Valid-Until` passes;
- an IP census of installs;
- **no code execution,** because the keys are not on the host and the keyring is not fetched from it.

Every credential that can deploy to the project or edit the zone's DNS controls the host:

- #2976 decision (b), 2026-12-16, uses the Cloudflare Pages Direct Upload API through Go's `net/http`. The command reads `CLOUDFLARE_ACCOUNT_ID` and takes its Pages Edit token from `CLOUDFLARE_API_TOKEN` or the file at `--token-file PATH`. Cloudflare documents Pages Edit on an account API token. The narrowest available scope and actual permissions await the scratch-project check. ADR-022 prefers a dedicated account. [Cloudflare Pages API](https://developers.cloudflare.com/pages/configuration/api/)
- #2897 lists every such credential before going live.
- The allowed deployment tree contains only feed metadata. `update-publish` refuses HTML and generates `_headers` to serve the feed and signature list as JSON with `X-Content-Type-Options: nosniff`. Live behavior on missing routes and provider error pages awaits the scratch-project check.

The base URL is compiled into the app and written into the package's sources file. Changing the host later works like a key rotation: the app carries both bases for one release.

### 4.3 Signing keys, `Valid-Until` and Nick's absence (review 7)

- **Two OpenPGP keys** (Ed25519, signing-only, 2-year expiry, extended by shipping the refreshed public key in the package). Both are in the keyring from the **first** release. The primary signs; the second is the standby, on a different token kept off-site. apt 2.8.4 on Pop!_OS 24.04 accepts Ed25519 keys (**confirmed** by the review); `sqv` (newer Debian) was not checked.
- **Why separate from the feed keys:** different formats, and a different blast radius. The APT key can make a package install **as root** on every Linux install with the source enabled; the feed keys cannot.
- **`Valid-Until` is 45 days** after signing, and the suite is **re-signed every 14 days**, even with no release, with `update-sign --refresh alpha`, which needs no bundle (the derivation invariant, §3.3). apt 2.8.4 treats an expired `Release` as a hard error, so a missed re-sign makes every tester's `apt update` report an error for this source.
- **The expiry watch.** A scheduled check needs no key. It can be an agent's routine or a CI cron on the public URL. It reads `InRelease`'s `Valid-Until` and each feed's `expires_at`, and alerts Nick at 21 days left and daily from 10 days left. It changes nothing.
- **Absence longer than the window:** apt reports the error and nothing installs. Windows and macOS show "Update information is out of date" (§3.5). The manual download keeps working.
- **Rotation:** `update-sign` signs `InRelease` with both keys during a rotation. A release then drops the retired key from the keyring.
- **Loss of the primary:** sign with the standby, which installs already trust. **Loss of both:** every install's source breaks, and the repair is a manual `.deb` with new keys, verified with attestations.
- CI only *tests* the repository build, with a throwaway key in a container (#2897).

### 4.4 Keyring bootstrap (`signed-by`), sources and pinning (review 6, 8, 20)

**The only bootstrap is installing an attested `.deb`.** The install guide pins the keyring's full fingerprints, as published in the tagged docs, for anyone who wants to check. No step fetches a key from the update host or any URL.

The `.deb` ships:

- `/usr/share/keyrings/conch-archive-keyring.pgp`, with both APT keys. It is dpkg-owned and updated with every package, which is the rotation path.
- `/etc/apt/sources.list.d/conch-desktop.sources`, a **conffile** in deb822 form:

  ```
  Types: deb
  URIs: https://updates.conchvoice.com/apt
  Suites: alpha
  Components: main
  Architectures: amd64
  Signed-By: /usr/share/keyrings/conch-archive-keyring.pgp
  ```

- `/etc/apt/preferences.d/conch-desktop.pref`, which pins every other package from this source to -1, both by host and by the `Origin` field. The `release o=` stanza keeps working if the host name changes (review 20):

  ```
  Package: *
  Pin: origin "updates.conchvoice.com"
  Pin-Priority: -1

  Package: *
  Pin: release o=Conch
  Pin-Priority: -1

  Package: conch-desktop
  Pin: release o=Conch
  Pin-Priority: 500
  ```

  `Pin: origin` matches the host name (**confirmed** in `apt_preferences(5)`).

**What the pin does and does not do** (review 8). It stops this repository from *offering* another package, for example by mistake. It **does not stop a holder of the APT key**:

- `conch-desktop`'s own maintainer scripts run as root;
- a package can declare `Replaces` and overwrite other packages' files.

The earlier claim that a stolen key "cannot replace `libc6` or `sudo`" was wrong. A stolen APT key, together with control of what the host serves, is root on every Linux install with the source enabled. That is why the APT key's custody is the strictest (§3.3, Q2), and why Q4 asks whether the source is enabled by default.

Installing the `.deb` is already a root action the person chose. Shipping the source and keyring makes later updates come from `apt` with no further step, which is the Discord-like part. It is disclosed in the install guide and the release notes. Opting out is documented: delete the sources file, which dpkg keeps deleted as a conffile. A postinst that runs `apt update`, a cron job, or anything that re-adds the source is **not** done.

### 4.5 Atomic publication

- The publisher reads the project's canonical production deployment and verifies live feed/signature pairs over HTTPS before staging assets. The first upload assumes an empty project and no live feeds. An existing production deployment must have a verifiable live baseline. An expired live feed still provides its signed `issued_at` for comparison. A complete replacement keeps each live feed path, and an equal `issued_at` requires identical feed bytes.
- The fake models an account-authenticated upload-token request followed by upload-JWT-authenticated asset calls. It checks missing hashes, accepts base64 data for missing assets, and registers the hashes. It treats asset keys as opaque 32-digit lowercase hex. The publisher uses the first 128 bits of SHA-256 over the extension, a separator byte, and the asset bytes. [Cloudflare Direct Upload API](https://developers.cloudflare.com/pages/configuration/api/#direct-upload-via-api)
- Asset staging leaves production intact in the fake. A single production-branch deployment sends the whole manifest as a multipart text field with leading slashes on its paths and `_headers` as a file part. The fake switches the complete manifest when the deployment succeeds. #2897 will add APT metadata and pool redirects to the same deployment, with `Acquire-By-Hash` for clients holding an earlier `InRelease`.
- The command prints the previous deployment ID before creation, waits for deployment success, and byte-compares the live feeds and signatures before reporting their `issued_at`. It rechecks the canonical deployment before creation. Publishers must run one at a time because the API call has no compare-and-swap guard. A metadata rollback uses a *new* signed bundle (`update-prepare` then `update-sign`). A bad release is withdrawn (§3.5) and fixed forward.
- The fake tests the request sequence and the switch it models. Live activation, CDN propagation, custom-domain routing, and token scope remain unconfirmed. #2979 can record scratch-project evidence after Nick's setup. The Wrangler fallback requires Nick's sign-off for a new dependency.

### 4.6 The in-app notice and the hand-off

- The Linux app reads its signed feed (§3.4) like the other platforms, and applies §3.6. On Linux the feed drives only this notice; the install is apt's, under the APT signature.
- **Installed from the repository** (the sources file exists and apt's lists hold our `InRelease`): "Conch `X` is available. It installs with your system updates." The buttons:
  - "How to update now" shows `sudo apt update && sudo apt install conch-desktop` to copy;
  - "Release notes".
- **The exact-tag gate and apt** (review 20). `apt upgrade` always takes the newest version in the suite, whatever the person's server runs. That matches §3.6 rule 1 (the newest is always offered), and the notice carries §3.6's annotations. When the matching release is not the newest, the notice also shows `sudo apt install 'conch-desktop=<debian_version>'`, quoted (re-review 11). The version comes only from the signed feed and must match `^[0-9]+\.[0-9]+\.[0-9]+(~[0-9A-Za-z.]+)?$` before it is shown. During alpha, servers and desktops release together and Nick's servers upgrade the same day, so the newest is usually the match.
- **Not using the repository:** "Conch `X` is available", with "Download" (the fixed GitHub release page) and "Set up automatic updates", which points to the install guide. The only setup it describes is installing the attested `.deb`, which brings the source.
- **Channel switch on Linux:** the app shows the one-line edit of the root-owned sources file and does not perform it.
- The app **never** runs `sudo`, `pkexec`, PackageKit or a terminal for the person.
- **Unattended installs depend on the OS.** Whether `unattended-upgrades` or the desktop's updater (COSMIC, GNOME Software) installs the update unattended is the OS's policy. By default Ubuntu's `unattended-upgrades` covers only the distribution's origins (**memory, not checked**). Pop!_OS's own automatic updates may install from third-party sources (**memory, not checked**). The guide says so and claims nothing until #2903 tests it.
- After `apt` replaces the files, the existing #1600 notice offers Restart (`installed.ts`).

## 5. Shared UX (#2900)

| Moment | Behaviour |
| --- | --- |
| Launch | Check once, 30 s after the window is shown and never before (no startup cost); then every 6 hours, with a random 0 to 30 minute jitter; and on "Check for updates" in Desktop settings |
| Notice | A non-blocking banner with the same placement rules as the web `UpdateNotice` (the composer stays on screen; spec 54's layout checks are extended): "Conch `X` is ready" (Windows and macOS, downloaded and verified), or "Conch `X` is available" (Linux, or not yet downloaded). It carries §3.6's annotations and a "Release notes" link (§3.11). Dismiss hides it until the next version |
| Download | Windows and macOS: in the background, only after a verified feed, only under §3.6 rule 7, never during a call or share, and never with a shared data root (§3.8). A small progress line in Desktop settings; no modal |
| Restart when ready | "Restart to update" in the banner and in settings. **Disabled during a voice call or a screen share**, with the reason ("Restart after your call"). The app never restarts by itself, and never prompts in the middle of a call |
| Install | Re-check first (§3.4 step 8). Windows: quit normally (the voice helper torn down as today), run the verified installer from the private cache with `/S` and our relaunch argument, and exit; the installer relaunches the app. macOS: quit, replace the bundle (or Squirrel.Mac), relaunch. Linux: the OS does it, then #1600 |
| After the update | First launch shows "Updated to `X`", with a release-notes link, once |
| Withdrawn | "Update `X` was withdrawn and has been removed. You're still on `R`" |
| Failures | Each says what happened and what to do, never only "failed": "Couldn't check for updates. Conch will try again later." (any network error or rate limit, reported as unknown, not up to date). "The download didn't match its signature, so it was deleted. Download it from the releases page." "Update information is out of date (signed on `<date>`)." "Not enough disk space (need N MB)." "The installer didn't finish; Conch `R` is still installed." Each has a "Download manually" link to the fixed release page |
| Preserved | Profiles, settings, the vault (credentials) and the helper's state are in user data and untouched by install. Verified per platform in #2902 and #2903. macOS: the first signed build may make the Keychain ask again (`macos-desktop.md:388`); the release notes say so |
| Privacy | The check contacts only the compiled-in update host and GitHub, with no account, server or profile data. GitHub and the host see the IP, the time and a user agent with the app version (the review judged this acceptable). A setting turns it off ("Check for updates automatically"); the default is Q5. An air-gapped or self-hosted install can switch it off |
| Development builds | `0.0.0-dev+…` builds never check |

## 6. Release pipeline changes (#2901)

All of these are `release.yml` changes. Each gets a security review and Nick's sign-off in its PR (ADR-019 Consequences, `ADR-019-release-engineering.md:78`).

1. **`update-manifest.json`, generated in `attest`.** It is generated from the exact attested file set (`release.yml:812-831`): per platform, the asset name, SHA-256, size, app and helper version, and the generated server list (`out/compat.json`, collected from the desktop jobs). It is added to `checksums.txt` and attested with the rest. **It is not signed in CI and not trusted by any client directly:** `update-prepare` re-verifies it against the attested files, and `update-sign` re-derives the signed feeds from `checksums.txt`. `publish`'s exact-listing check (`:899-918`) gains it as a listed file.
2. **Windows signing job** (#2898, after enrollment): `windows-signing.md` §4. It runs in a `windows-signing` environment admitted only for `v*` tags and signs before `attest`. The asset drops "unsigned-preview" from its name when signed.
3. **macOS release job** (#1751): sign, notarize, staple and verify on a macOS runner, before `attest`. A zip beside the DMG for the updater.
4. **Nothing else changes in approval.** The one release approval stays Nick's, on `android-sign` (ADR-019 Decision 6). The offline signature is **not** a second release approval: the release is public on GitHub either way. It is the channel promotion, which decides whether installed apps are told about the release.
5. **Only approved artifacts:** `update-prepare` and `update-sign` refuse a draft, a re-run, a tag without passing `release-evidence.json` gates, and any file whose attestation fails with the pinned `--signer-workflow` and `--source-ref`.
6. **Compatibility (#2147):** the feed carries each build's server list (§3.6), which the generated `compat.json` and `compat-extra.json` already define. The helper pairing stays enforced at build (`desktop-build.sh`) and at run time (the helper's hello). The feed never offers a helper alone. When component tags (`conch-desktop/v*`, decision 18) arrive, the feed's `tag` follows them unchanged.
7. **Release notes** (`release.yml:944-951`): the `.deb` paragraph gains "or update through the Conch APT repository (`docs/desktop/linux.md`)" once #2897 ships. Windows loses "unsigned" once it is signed.
8. **The release skill** gains steps after publish: an agent runs `update-prepare <tag> alpha`; Nick runs `update-sign` in the clean signing environment with his tokens and checks the digest on his phone; an agent runs `update-publish` and confirms the feed's `issued_at` on the host. It also records the 14-day APT re-sign and the expiry watch.

## 7. Threat model

| Threat | What the attacker gets today | With this design | Residual |
| --- | --- | --- | --- |
| **Compromised or hostile Conch server** | Can claim any version. The app links to the GitHub release for that tag (`text.ts:203-216`) | Can only annotate (§3.6). It cannot hide the newest signed release, or supply a URL, file, hash, key or channel | A misleading annotation. It can **stop the automatic download** (by claiming a version that is not the newest feed tag) or **choose which signed entry is staged** (by claiming an older feed tag that is still newer than the running app); the person can still choose the newest by hand. It can withhold its own compatibility |
| **Compromised update host** (Cloudflare account or token, DNS for the zone, the droplet) | n/a | Can serve old or garbage files. Signature, `issued_at` and lifetime refuse them. The keyring is never fetched from the host (§4.4), so it cannot introduce a key | Freeze up to expiry (45 days); apt errors after `Valid-Until`; an IP census of installs |
| **Compromised GitHub release or CDN** (a file swapped in transit or at rest, including mutable alpha.27 and earlier) | Integrity rests on `checksums.txt` and attestations a person checks by hand | The SHA-256 in the signed feed or in signed `Packages` refuses it. Windows and macOS also check the platform signature | None for integrity |
| **Compromised GitHub account or workflow** (agents act as Nick) | Can tag and publish an attested release, and sign the APK after approving itself | Can publish a release, but cannot get it into a feed or APT suite without Nick's signing act. In phase 0 it **is** advertised (§8) | The manual path and phase 0's notice; any CI-held platform signing credential |
| **Compromised agent session on Nick's workstation, with its route to root** (review 1, re-review 1) | Everything Nick's user can do, and root through `sudo`, `docker` or `libvirt` | With tokens (§3.3): it cannot copy a key or sign without Nick's touch. It can run `update-prepare` and `update-publish` and change the bundle, but `update-sign` signs only what it derives itself (the derivation invariant). As root it **can** change what is displayed and signed at a ceremony | With the recommended clean signing environment (Q2): none at the ceremony. With tokens on the workstation (Q2's alternative): the rooted-ceremony swap is **unmitigated**, an explicitly accepted risk, only *detected* afterwards by the independent monitor. Software keys on this workstation fall entirely to this threat, so they are not acceptable |
| **Stolen feed key** | n/a | On its own: can point a feed at a real asset, or at a release made with the GitHub account. Windows and macOS still need our platform signature; relabelled versions fail §3.4 step 7. Cannot freeze permanently (§3.5) | With the account and the platform signing credential: installable malware until the key is dropped from installs (§3.9) |
| **Stolen APT key** | n/a | With control of what the host serves: a malicious `conch-desktop` whose maintainer scripts run **as root**, able to `Replaces` other packages' files. The pin does not stop this (§4.4) | The highest-impact key. Custody per §3.3 (touch tokens); rotate on suspicion through the package keyring |
| **MITM** | TLS to GitHub | TLS plus signatures. A MITM can only block. Apt's HTTPS plus the signed `InRelease` likewise | Denial |
| **Rollback, replay or fast-forward** | n/a | Monotonic `issued_at`, the future-skew bound, the 45-day maximum lifetime and version monotonicity (§3.5); for APT, `Valid-Until` and version ordering | Freeze within the lifetime |
| **Another local account** (review 5) | n/a | The cache and state are in a fixed private per-user location, never in a shared `--user-data-dir`. With a shared data root the app does not download or install. The file is re-verified immediately before it runs | Same-user malware is out of scope, as for any app |
| **The renderer** (review 17) | Can open any HTTPS URL with a gesture | Updater IPC takes verbs only. Main builds every URL and path, and checks a gesture for install and channel change | — |
| **Withdrawal** (review 4) | n/a | A newer feed without the entry deletes the staged file, and the install-time re-check refuses it | — |
| **Repository namespace** (review 10) | Old clients and verification instructions name `njdaniel/conch` | Signed-feed phases are immune (the keys, not the path, are the trust). Phase 0 and the manual path trust the path | If the repository were renamed and the old name re-registered, old phase-0 notices and `gh attestation verify --repo` instructions would point at the new owner. Mitigated by Q14 |
| **Interrupted or failed install** | n/a | The old version stays until the new one is verified and the installer completes. NSIS installs per-user over the old one, and a failure leaves the old tree (#2898 tests locked files). macOS swaps by rename. Linux is dpkg's own transaction | A half-written install directory after a power loss on Windows: recovery is a manual reinstall, which keeps the profiles |

## 8. A minimal migration-ready path for 19 December

**Realistically safe by then (five days, one a Saturday):**

1. **The desktop "update available" notice, phase 0 (#2900, slice A).** It fits the existing manual policy: `windows-desktop.md:414` and `macos-desktop.md:456` already describe it, and it downloads and installs nothing. It ships only with these four conditions (review 9):
   - **(a) No downgrade, and only real releases.**
     - The lead action, including "Get Conch `S` for this server" on the unsupported-server row, links to a tag only if that tag is in the fetched list and newer than the running version.
     - Otherwise it links to the generic releases page.
     - `releasesPage` (`text.ts:211-216`) is changed to take that check.
     - §3.6's total rule applies: the newest is always shown, and the server only annotates.
   - **(b) A field allow-list.** Read only `tag_name`, `draft` and `prerelease` from each release. Never display or open `name`, `html_url`, `body` or asset URLs. Each link is a constant plus a tag matching `text.ts:211`, so there is no open redirect. Tests cover hostile values in every field.
   - **(c) Its own fetch.**
     - Do not reuse the API client, which attaches the bearer token (`desktop/main/api/client.ts:161-166`).
     - The source is the compiled-in `https://api.github.com/repos/njdaniel/conch/releases?per_page=20`.
     - The request carries no credentials and refuses redirects, with a 256 KiB size cap and a 15 s timeout.
     - Any failure, including a rate-limit 403, means "unknown", never "up to date".
   - **(d) An honest trust statement.** This is **not** "the same trust as today's manual path". It is the same root, GitHub and Nick's account, with wider reach. A release published from a compromised account would be advertised to every running desktop within about six hours, and its attestation would verify, because the account's workflow built it. What limits the harm: the notice only opens the release page, a person still downloads and installs by hand, and Windows SmartScreen and the unsigned label still apply. **Recommendation (Q13): record this as accepted for alpha, with no minimum age,** because a minimum age would delay the "get the desktop that matches your upgraded server" notice the migration needs. Nick sees every release in his own GitHub notifications anyway. The signed feed (phase 1) replaces this source; revisit before beta.
   - Selection, never during a call, never modal, a settings toggle, no identifiers sent.
   - Tests: a unit test for the selection rule with each `S` case of §3.6, a downgrade, a draft, a malformed tag and hostile fields; a desktop smoke test with a faked releases answer; spec 54's layout checks for the desktop banner.
   - Review: a `security-reviewer` pass of the implementation, and the normal gate.
   - **Precondition: the namespace** (review 10). Phase 0 compiles in `njdaniel/conch`, which ADR-019 (`:77`) says should follow the organisation decision. Recommendation (Q14): Nick commits that the `njdaniel` account and the `njdaniel/conch` path are kept for as long as any client that names them is supported. A later transfer keeps the old account, so the name can never be re-registered, and is preceded by a release that compiles in the new path.
2. **Docs:** a "Staying up to date" section in `docs/desktop/linux.md` and `docs/desktop/windows.md`, and a migration note: "after your server upgrades, update the desktop app to the same version".

**Possible only if Nick acts by about 16 December (a stretch):**

3. **Linux APT for the alpha suite (#2897).** This needs:
   - ADR-022 accepted;
   - the custody set-up and key ceremony (§3.3, §3.9), the host and its token;
   - the three scripts and the package's keyring, sources and pin;
   - a container test of clean install and upgrade;
   - the expiry watch;
   - a security review.

   If any of these slips, APT follows the migration; nothing in item 1 depends on it.

**Not by 19 December:**

- **Signed feeds and in-app download** on any platform: they need the schema type, the key ceremony, the verifier, #2902's tests and a security review.
- **Windows in-app install:** no Authenticode signing exists. Installing unsigned binaries automatically is refused by R5 B3 and by this design.
- **macOS anything:** there is no released build.
- **Any claim of unattended updates.**

## 9. Phases mapped to the children

| Phase | Issue | Content | Depends on | Nick's sign-off | Security review |
| --- | --- | --- | --- | --- | --- |
| 0 | #2896 | This design and ADR-022 (draft) | — | the ADR (its own PR) | done (CHANGES, addressed here); re-review the revision |
| 0 | #2900 (A) | Phase-0 notice from the GitHub Releases API, with §8's four conditions | Q13, Q14 | the namespace commitment; the privacy default (Q5) | yes: a new outbound fetch |
| 1 | #2901 (A) | `UpdateFeed` schema type, `update-manifest.json` in `attest`, `update-prepare`, `update-sign`, `update-publish`, hosting deployment, the expiry watch | ADR-022 accepted; Q2, Q3 | schema (new type); the `release.yml` change; the host account | yes: `release.yml`, the scripts, custody |
| 1 | #2902 (A) | Verifier module and tests: tampered file; tampered, expired, over-long-lifetime or future-dated feed; replay; downgrade and relabelled downgrade; wrong channel, platform or component; the five `S` cases; server-supplied URL ignored; interrupted download; redirects and size abort; withdrawal; install-time re-check and a failed re-fetch; shared data root; corrupt `state.json`; an equal `issued_at` with a different hash; a clock a day behind; an oversized `.sigs`; two instances and the lock; multi-signature rotation; and for `update-sign`, the derivation tests of §3.3 (extra stanza, altered older entry, altered `Depends`, symlink, unlisted hash) and the ledger's strictly increasing times | #2901 (A) schema | — | yes |
| 1 | Nick | Custody set-up (tokens, or Q2's alternatives) and key ceremony: two feed keys, two APT keys, the backup proven; public keys and fingerprints committed; agent deny rules | ADR-022 | **keys**, settings | the procedure, before keys are made |
| 2 | #2897 | APT repository, keyring, sources and pin in the `.deb`, container install and upgrade test, `Valid-Until` and re-sign cadence, docs | phase 1; Q3, Q4 | the hosting; the package's new files | yes: root trust |
| 2 | #2900 (B) | Feed-based notice on all platforms (replaces phase 0's source), Linux hand-off text | #2902 (A) | — | with #2902 |
| 3 | #2898 | Windows: signing job, in-app download, Authenticode identity pin, silent per-user install from the private cache, locked-file and failed-install tests | Windows signing enrollment (**cost**) | **purchase**, new Actions as dependency lines, `release.yml` | yes, focused on the Authenticode check |
| 3 | #2899 | macOS: #1751 release job, in-app update (spike Squirrel.Mac against in-house) | Apple Developer Program (**cost**), MF13 and MF14 | **purchase**; any new dependency | yes |
| 3 | #2900 (C) | Background download, progress, restart-when-ready, call and share deferral | #2898 or #2899 | — | with them |
| 4 | #2903 | Real-machine acceptance: upgrade from the previous release on each platform, tampered rejection, offline retry, call deferral, channel isolation, mixed server versions, unattended-upgrade behaviour on Pop!_OS and Ubuntu; limitations recorded | each lane | release claims (Tier-H) | — |
| later | #2336, #2522 | Beta and stable feeds, soak times, nightly stays off-feed | promotion (P4.3) | yes | — |

Lanes after phase 1 run in parallel (#2895's plan). The interfaces between them are the `UpdateFeed` type and `desktop/main/updates/`'s hand-off function per platform.

## 10. Open questions for Nick

1. **Change the manual-only policy?** It is recorded in Q-D6-8, D1-8, Windows §9.5, macOS §12.4 and decision 27. **Recommend: yes, through ADR-022.** OS-managed APT on Linux, and in-app verified installs on Windows and macOS only once each platform's builds are code-signed. The manual verified download stays as the fallback.
2. **Key custody** (re-review 1, third pass). Your daily account, which agents also run as, has routes to root (`sudo`, `docker`, `libvirt`). On this workstation neither a software-key account nor tokens alone protect what is signed: root controls the screen and the bytes sent to the token.
   - **Recommend: a clean signing environment for every ceremony,** with the keys on hardware tokens for all four keys (feed primary and backup, both APT keys).
     - **The environment:** boot from a verified read-only live USB (no purchase), or use a dedicated offline device (about USD 150 to 300, **memory, not checked**). `update-sign` and its ledger live there.
     - **The tokens:** touch policy "fixed" ("always" on PIV), the admin PIN changed, keys generated on the token, used only for this, and plugged in only at ceremonies. At least two tokens, one off-site, about USD 110 to 220 (**memory, not checked**).
     - **The check:** you compare the digest the clean environment shows with the public release page on your phone before touching.
     - **What it gives:** properties (a)–(c) hold.
     - **What it costs:** a reboot per ceremony. `--refresh` keeps the 14-day re-sign small.
   - **Alternative: tokens on the workstation,** as a risk you accept explicitly. Property (c) is not met, and a rooted workstation can swap what you sign, unmitigated. It would be paired with an independent monitor that compares published `Packages` and feeds against the attested release assets and alerts your phone. It detects; it does not prevent.
   - **Also stronger, for every option:** agents run as their own unprivileged account with no route to root, at the cost of reworking every worker set-up.
   - Agent deny rules as a second line.
   - **Not recommended:** a 90-day delegated online key in the `release` environment (fully automatic, but it falls with your GitHub account), or software keys anywhere on this workstation.
3. **Where the feed and APT metadata are hosted.** **Recommend: a Cloudflare Pages project at `updates.conchvoice.com`,** preferably under a dedicated Cloudflare account, because Pages tokens are account-wide (**not checked**). The site serves no HTML. The droplet is a mirror at most; GitHub Pages cannot host the APT pool.
4. **Does the `.deb` enable the APT source by default?** Accurate statement: an enabled source means the APT key, together with control of what the host serves, is root on every install that has it (§4.4). **Recommend: yes,** with the keyring, the sources conffile and the pins, disclosed in the install guide and the release notes, and the strict key custody of Q2. That is the "install once" convenience. The alternative is an opt-in command after install.
5. **The update check's privacy default.** **Recommend: on by default,** with a Desktop-settings toggle. It sends nothing but a plain HTTPS request to GitHub and the update host. Development builds never check.
6. **Phase 0 for 19 December** (§8.1), with its four conditions. **Recommend: approve now.**
7. **Windows signing.** Decision 25 said unsigned through alpha, but Windows in-app updates need signing. **Recommend: start Azure Artifact Signing Basic enrollment now** (USD 119.88 a year; identity validation is the slow step, per `windows-signing.md` §6), if you are eligible as an individual in the USA or Canada. Otherwise SignPath Foundation (free) or an IV certificate (about USD 310 a year). Until it is live, Windows gets the notice and the manual download.
8. **Apple Developer Program** (USD 99 a year; #1988, #1751). **Recommend: enroll when there is a macOS tester to ship to,** since macOS has no released build yet.
9. **Lifetimes and cadence.** **Recommend:**
   - a compiled-in maximum feed lifetime of 45 days, with feeds normally signed for 30;
   - APT `Valid-Until` of 45 days, re-signed every 14 days;
   - an expiry watch that reminds you at 21 days left.
10. **The server's version only annotates** (§3.6). **Recommend: yes.** The newest signed release is always shown, the matching one is marked, and an automatic download happens only for a feed tag equal to the server's claim. This replaces the first draft's "recommend only the server's version".
11. **`electron-updater` or in-house.** **Recommend: in-house** (§3.10). No new runtime dependency, and the signed-feed properties built in. Review the Authenticode check closely.
12. **ADR scope against #2522.** **Recommend:** ADR-022 decides the *desktop* update trust root, channels-as-feeds and the Linux repository. #2522 keeps environments and promotion, and refers to ADR-022 for decision 23 rather than deciding it twice.
13. **Phase 0's minimum age.** A release from a compromised account would be advertised within about six hours. **Recommend: accept that for alpha, with no minimum age** (§8(d)). The action is only a link, a minimum age would delay the matching-server notice the migration needs, and the signed feed replaces the source. Revisit before beta. The alternative is a 24-hour minimum age for releases that do not match the active server.
14. **The `njdaniel/conch` namespace** (ADR-019 `:77`). **Recommend: commit now to keeping the `njdaniel` account and the `njdaniel/conch` path for as long as any client that names them is supported,** and say so in ADR-022. Any later organisation transfer keeps the old account (so the name cannot be re-registered) and ships a release with the new path first. The alternative is to settle the organisation question before phase 0 ships, which would delay it past 19 December.
15. **Linux key separation.** **Recommend: two APT OpenPGP keys from day one, separate from the feed keys,** under the strictest custody, because they are the only keys whose misuse runs as root.

## 11. Verified and not verified

**Confirmed by the security review (2026-12-14):**

- Ed25519 verification in the pinned Electron 44.10.0: the RFC 8032 vector verifies, tampered inputs and a malleable signature are refused, and SPKI and JWK import work.
- BoringSSL lacks `blake2b512`, so raw Ed25519 is the right choice.
- apt 2.8.4 accepts Ed25519 keys.
- `Pin: origin` matches the host name.
- GitHub release assets answer ranged requests (206) after a redirect to another host.
- `immutable` is true for alpha.30 and alpha.31, and false for alpha.27 and earlier.

**Corrected:** apt's `Check-Date` governs time checks, not monotonicity (§3.5).

**Still memory, not checked**, each to be checked by the child issue that depends on it before that issue's PR is reviewed:

- **#2897, critical to the APT pool and to §4.2:**
  - Cloudflare `_redirects` to absolute URLs;
  - atomic deployments;
  - account-wide token scope.
- **#2897:**
  - `sqv` Ed25519 support;
  - apt keeping the newer `Release`;
  - apt refusing HTTPS-to-HTTP redirects (consistent with its error string, not exercised).
- **#2903:**
  - `unattended-upgrades` origins;
  - Pop!_OS automatic updates.
- **#2898:** the Azure Artifact Signing per-identity EKU.
- **#2900:** GitHub's API rate limit.
- **Not assigned to a child:**
  - git's file size limit;
  - Chrome's channel-switch behaviour;
  - touch-token prices.
