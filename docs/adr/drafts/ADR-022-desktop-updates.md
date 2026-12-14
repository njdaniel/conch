# Draft: ADR-022: Desktop updates: an offline-signed channel feed, a signed APT repository, and in-app installs once signed

- **Status:** Draft for Nick, 2026-12-14. **Not accepted.** It takes effect only when Nick moves it to `docs/adr/ADR-022-desktop-updates.md` and merges that PR. Until then the manual-only policy below stands, and no key, account, hosting, workflow or release changes.
- **Goes in its own PR,** separate from the design document, so Nick reviews the ADR text on its own.
- **Decider:** Nick (Tier-H). Releases, keys, purchases, new dependencies and schema versions are his (ADR-000; CLAUDE.md).
- **Proposal:** #2896, under the epic #2895 (Nick's request of 2026-12-14).
- **Design:** `docs/design/desktop-updates.md` (PR for #2896). Section numbers below refer to it.
- **Number.** ADR-020 is taken by the open PR #2583, and ADR-021 is merged. If another ADR merges first as 022, this draft takes the next free number.
- **Relation to #2522.** #2522 proposes the ADR for environments, promotion, channels and the update trust root (release-engineering decisions 11–17, 23 and 24). This ADR decides **decision 23 for the desktop app** and the desktop's use of the decision-24 channels. #2522 should refer here rather than decide them again; it keeps environments and promotion.

## What this changes

If accepted, this ADR **supersedes the manual-only desktop update policy** in these places:

- **Q-D6-8** (#1595, decided 2026-11-09), `docs/design/linux-desktop.md` §9: "Manual … No in-app download, no auto-update and no apt repository in the first release."
- **D1-8**'s "manual verified updates first" (#769), `linux-desktop.md` §0 and §9.
- `docs/design/windows-desktop.md` §9.5, "Automatic updates are deferred by #756", and #780's "Automatic update service is deferred unless separately designed".
- `docs/design/macos-desktop.md` M1-13 and §12.4: automatic updates deferred.
- Release-engineering decision 27 (`docs/design/release-engineering/00-design.md` §4, draft PR #2340), **its apt half**: "AppImage, apt repository: defer". AppImage stays deferred.
- Release-engineering decision 25 is **narrowed**, not reversed. Windows and Apple builds may stay unsigned previews, but an unsigned build is never installed by the app; code signing becomes the precondition for in-app installs on that platform.

The PR that accepts this ADR adds a header note to each of those documents pointing here, as ADR-019 did for ADR-000. Accepted text above them is not edited.

## Context

- Desktop updates are manual on every platform. A person downloads the new file, checks `checksums.txt` and `gh attestation verify`, and reinstalls (design §1). Nothing in the app checks for a new release.
- The desktop accepts only the server releases it was built for (`desktop/main/compat.ts`, the exact-tag gate). So every server upgrade forces a desktop upgrade, by hand, for every tester. Before the 19 December migration that is the main friction.
- Integrity today is GitHub's: attestations prove which workflow built a file. Agents work under Nick's GitHub account (ADR-019 Decision 5). A compromised account can therefore produce an attested release, and the `release` environment's approval limits when a secret is used, not who releases (ADR-019 Decision 6). Release-engineering decision 23 (adopted 2026-12-01) chose "a key outside CI plus attestation" as the update trust root.
- Releases are immutable (Nick, 2026-12-05). No signature or feed can be attached to a release after it publishes, so channel metadata must live elsewhere.
- Windows builds are unsigned (`release.yml`). macOS has no released build (#1751). An app that installed unsigned binaries automatically would remove the one check a person makes today.

## Decision

1. **Goal and scope.** A person installs the desktop app once and is then told about updates and offered a verified upgrade. **Linux is OS-managed:** a signed APT repository, with no silent privilege escalation. **Windows and macOS update in the app,** but only once that platform's builds are code-signed (Authenticode; Developer ID with notarization). Until then they get the notice and the manual download. The manual verified download remains the fallback on every platform.

2. **No instance-controlled updates.** A Conch server never supplies an update source, URL, file, hash, key or channel. The app reads update metadata only from an address compiled into it, and downloads only from `https://github.com/njdaniel/conch/releases/download/<tag>/<asset>`, with the tag and asset validated against fixed patterns. A server's reported version may select *which signed, published release* to recommend (Decision 7), nothing more.

3. **The trust root: an offline-signed channel feed.** Each component, channel and platform has a feed (a `pkg/schema` type, `UpdateFeed` v1, through the `schema-change` skill). It lists the recent releases with asset name, SHA-256, size, app and helper version and the compatible server list, and carries `channel`, `platform`, a monotonic `sequence`, `issued_at`, `expires_at` and `key_id`. It is signed with **Ed25519**, raw over the exact bytes.
   - **The keys are offline:** a primary and a backup, generated and held by Nick on his workstation, never in CI, GitHub or an agent's environment. Both public keys are compiled into the app.
   - **Signing is the channel promotion.** After a release publishes through the existing gates and Nick's one approval on `android-sign`, Nick runs `scripts/update-promote.sh <tag> <channel>`. It re-verifies every file's attestation (pinned workflow and tag), `checksums.txt` and `release-evidence.json`, refuses drafts and out-of-grammar or non-increasing versions, signs and publishes. An unpromoted release stays a manual download.
   - **Platform signing credentials stay in CI,** in tag-only environments. Every in-app install needs both signatures: the offline feed signature and the platform's code signature.

4. **Verification in the app** happens in the Electron main process, with no new dependency (Node's `crypto`, Electron's `net`):
   - the signature, checked against a compiled-in key;
   - strict parsing;
   - `component`, `channel` and `platform` match;
   - not expired, and not issued in the future;
   - a `sequence` not below the highest already accepted, which is persisted per channel;
   - a candidate strictly newer than the running version;
   - then the downloaded file's size and SHA-256;
   - then the platform signature, with the publisher or Team ID pinned.

   There is no automatic downgrade. A failed check installs nothing and leaves the current version working. A download is written to a partial file, resumed, verified, then renamed; a partial file is never run.

5. **In-house, not `electron-updater`.** The updater is a small module in `desktop/main/updates/`. `electron-updater` is not adopted: its metadata is unsigned, it has no replay or expiry protection, and it would be the first runtime package shipped from `node_modules` (`desktop/deps-allowlist.txt`). For the macOS install step, Electron's built-in `autoUpdater` may be used behind the feed check if #2899 shows it fits; that is no new dependency.

6. **Linux: a signed APT repository.**
   - One suite per channel (`alpha` now; `beta` and `stable` when they exist). Its metadata is published beside the feed, and its pool entries redirect to the attested GitHub release assets, so the bytes are the release's own.
   - A **separate OpenPGP (Ed25519) repository key**, under the same offline custody.
   - The `.deb` ships `/usr/share/keyrings/conch-archive-keyring.pgp`, a deb822 sources file using `Signed-By`, as a conffile, and an apt preferences file that pins every other package from this origin to -1. Key rotation goes through the keyring file in a package update.
   - Metadata is published atomically, with `Acquire-By-Hash` and `Valid-Until`.
   - The app never runs `sudo`, `pkexec` or PackageKit. It says that the system updater installs the update, and the existing replaced-files notice (#1600) offers the restart.

7. **Compatibility.** Until negotiated admission (#2147 step 3b), the app recommends the release whose server list includes the active server's version, not the newest. It never recommends a downgrade, and it says when no matching desktop exists yet. The bundled helper is never updated on its own; the build and the helper's hello keep enforcing the pairing.

8. **Channels.** The channel names are release-engineering decision 24's. Through phase 3 only `alpha` has a feed and a suite. Nightly never gets one. A person can switch only toward a less stable channel; moving to a more stable one waits until it passes the installed version.

9. **Calls and data.** The app never downloads during a voice call or screen share, never restarts during one, and never restarts by itself. Profiles, settings and credentials live in user data and are untouched by an update.

10. **Privacy.** The check sends no account, server or profile data. A Desktop setting turns it off. Development builds never check.

11. **Until signed feeds exist (phase 0).** The app may show an "update available" notice read from the compiled-in GitHub Releases API, server-aware per Decision 7. Its only action is opening the fixed GitHub release page. This is within the manual policy that Decision 1 replaces, so it may ship before this ADR is accepted.

## Prerequisites that remain Nick's

- Accepting this ADR, and the `UpdateFeed` schema type.
- The key ceremony: update primary and backup keys, and the APT key.
- The hosting account and its scoped credential, kept on his workstation (release-engineering decision 16). The recommendation is Cloudflare Pages at `updates.conchvoice.com`.
- Windows signing enrollment. The recommendation is Azure Artifact Signing Basic at USD 119.88 a year (`docs/design/windows-signing.md`, prices of 2026-11-12).
- Apple Developer Program enrollment, USD 99 a year (`docs/design/macos-desktop.md` §12.2).
- Every `release.yml` change, and any new Action as a dependency line.
- Running `update-promote.sh` for each release he wants offered to installed apps.

## Consequences

- **Convenience.** On Linux, after one verified install, updates arrive through `apt` with the system's own updates. On Windows and macOS, after signing, through "Restart to update". After a server upgrade, testers are told which desktop they need.
- **One step per release for Nick.** `update-promote.sh` and his passphrase. A release he does not promote is not offered to installed apps. This is the cost of a trust root that survives a compromised GitHub account.
- **New things to keep:** two update keys, one APT key, their backups and the rotation procedure; a hosting project; the `UpdateFeed` type; the updater module; a re-sign of an unchanged feed before it expires (30 days through alpha).
- **Root trust on Linux.** An enabled APT source means Conch's repository key can install a `conch-desktop` that runs maintainer scripts as root. `Signed-By` and the origin pin limit it to this package. The key is offline for that reason.
- **Security review** precedes the merge of each of these: the key procedure, `update-promote.sh`, the verifier, the APT packaging changes, every `release.yml` change, and the Windows and macOS install hand-offs.
- **No claim** of unattended updates or platform readiness until #2903 records real-machine evidence.
- **Unchanged:** the release gates, the one release approval on `android-sign`, immutable releases and tags, attestations and `checksums.txt`, the deployment invariant (`conchd` gains no required process), and self-hosting. A self-hosted server neither hosts nor controls desktop updates.

## Alternatives considered

- **Keep manual only.** Safe, but every server upgrade costs every tester a manual reinstall, against Nick's 2026-12-14 goal.
- **A delegated online key in the `release` environment** (an offline root signing a 90-day key for CI). Fully automatic, but a compromised GitHub account could push a signed, installable update until the delegation expires. Revisit if per-release signing becomes the bottleneck.
- **`electron-updater`.** Decision 5.
- **Attestation as the only trust.** Clients cannot verify Sigstore offline easily, and it does not resist an account compromise (decision 23's reasoning).
- **GitHub Pages hosting.** It cannot redirect, and a 100 MB `.deb` cannot be committed, so it cannot carry the APT pool.
- **Auto-installing unsigned Windows builds.** Refused: it would remove the only check a person makes today, and Smart App Control blocks unsigned builds anyway.
