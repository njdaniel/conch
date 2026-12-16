# ADR-022: Desktop updates: an offline-signed channel feed, a signed APT repository, and in-app installs once signed

- **Status:** Accepted by Nick on 2026-12-15 ([PR #2907](https://github.com/njdaniel/conch/pull/2907)). He accepted every recommendation of the design's questions Q1–Q15, then asked for **a system that costs nothing first**. So this ADR starts at a **$0 phase A**: software keys on two dedicated key sticks, used only from the free live environment; free hosting; free Windows signing through SignPath Foundation. Hardware tokens and paid signing are **phase B**, an upgrade that users who keep updating do not notice. Phase A is a weaker custody than the Q2 Nick accepted, so it stands only with his written acceptance of its recorded residuals (Decision 3, "The weaker points"). It takes effect when this PR merges. Drafted 2026-12-14 and revised after an independent security review, its re-review and a third pass.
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

It also **answers ADR-019's open risk** (`ADR-019-release-engineering.md:77`, "before clients compile in the release URL") through Decision 12 below.

The PR that accepts this ADR adds a header note to each of those documents pointing here, as ADR-019 did for ADR-000. Accepted text above them is not edited.

## Context

- Desktop updates are manual on every platform. A person downloads the new file, checks `checksums.txt` and `gh attestation verify`, and reinstalls (design §1). Nothing in the app checks for a new release.
- The desktop accepts only the server releases it was built for (`desktop/main/compat.ts`, the exact-tag gate). So every server upgrade forces a desktop upgrade, by hand, for every tester. Before the 19 December migration that is the main friction.
- Integrity today is GitHub's: attestations prove which workflow built a file. Agents work under Nick's GitHub account (ADR-019 Decision 5) **and as Nick's OS user on his workstation**.
  - A compromised account can produce an attested release.
  - The `release` environment's approval limits when a secret is used, not who releases (ADR-019 Decision 6).
  - Release-engineering decision 23 (adopted 2026-12-01) chose "a key outside CI plus attestation" as the update trust root. The security review showed that "outside CI" is not enough when the key sits where agents run.
- Releases published since 2026-12-05 are immutable (alpha.30 onwards; alpha.27 and earlier are not). No signature or feed can be attached to such a release after it publishes, so channel metadata must live elsewhere.
- Windows builds are unsigned (`release.yml`). macOS has no released build (#1751). An app that installed unsigned binaries automatically would remove the one check a person makes today.

## Decision

1. **Goal and scope.** A person installs the desktop app once and is then told about updates and offered a verified upgrade.
   - **Linux is OS-managed:** a signed APT repository, with no silent privilege escalation.
   - **Windows and macOS update in the app,** but only once that platform's builds are code-signed (Authenticode; Developer ID with notarization). Until then they get the notice and the manual download.
   - The manual verified download remains the fallback on every platform.

2. **No instance-controlled updates.** A Conch server never supplies an update source, URL, file, hash, key or channel. The app reads update metadata only from an address compiled into it. It starts downloads only at `https://github.com/njdaniel/conch/releases/download/<tag>/<asset>`, with the tag and asset validated against fixed patterns, following only HTTPS redirects, and aborting above the signed size. A server's reported version only annotates (Decision 7).

3. **The trust root: offline-signed channel feeds, under a custody property.**
   - **The feed.** Each component, channel and platform has a feed (a `pkg/schema` type, `UpdateFeed` v1, through the `schema-change` skill). It lists the recent releases with asset name, SHA-256, size, app and helper version and the compatible server list, and carries `component`, `channel`, `platform`, `issued_at` and `expires_at`.
   - **The signature.** It is a list of Ed25519 signatures over a domain-separated digest, `conch-update-feed-v1` || `0x00` || SHA-256(feed bytes), fixed before v1 freezes because token applets sign digests, so keys rotate without stranding installs. The update keys sign nothing else.
   - **Custody is a property:**
     - (a) no private update or APT key is readable by the OS account that agents, CI or any automated tool run as;
     - (b) each signature needs Nick's physical act at the moment of signing;
     - (c) the signing step runs code agents cannot modify and shows Nick what he signs.

   - **How custody is met** (design Q2; Nick chose the clean signing environment on 2026-12-15). On his workstation the account agents run as has routes to root (`sudo`, `docker`, `libvirt`), so a separate software-key account there does **not** meet (a). Software keys in any account of the workstation's normal system are acceptable only where that account has no route to root: not in `sudo`, `docker`, `libvirt`, `lxd` or `disk`, and no root-capable password typed where it can observe. Phase A's software keys are not in any account of the normal system: they exist only on key sticks used under the live boot. Phase A replaces design §3.3's token requirement until phase B; the rest of §3.3 and §3.9 applies, except as the Windows signing prerequisite notes.
   - **Tokens on this workstation are not enough either.** Root controls both the screen and the bytes sent to a token, so it can show the real public digest and sign something else.
   - **Chosen: a clean signing environment for every ceremony.**
     - Boot the workstation from trusted read-only media: a live USB whose image checksum and signature are verified, and which is written, on a machine agents do not run on, and never plugged in under the workstation's normal system afterwards. No purchase. **Residual, recorded:** a firmware-level implant placed from the normal system defeats a live boot on the same hardware. A dedicated offline device removes that, and is the phase-B alternative to the reboot.
     - **Phase A ($0, Nick 2026-12-15): software keys on a key stick.**
       - Two dedicated key sticks, used for nothing else. The everyday stick holds the feed primary key and the APT primary key. The off-site stick holds the feed backup key and the APT standby key. No stick holds all four, and each stick's keys have their own passphrase.
       - Every key is generated inside the live environment. Each key file is passphrase-encrypted with a memory-hard KDF: for example `age`/scrypt for the feed keys, and for the OpenPGP keys gpg's export protection inside a LUKS2/argon2id volume, because gpg's default S2K is weak. Each passphrase is at least six diceware words. It is never typed, stored or pasted under the normal system, or in a password manager that system can reach.
       - The off-site stick gets a read check once a year, because unpowered flash degrades.
       - The live session runs with no swap (boot with `noswap`, and `swapon --show` is empty before a key stick goes in). It mounts no internal disk, has no persistence, keeps `GNUPGHOME` on tmpfs, and has networking off whenever a key stick is inserted.
       - Three kinds of media are kept apart: the key sticks (never under the normal system); the live USB (never written to, or plugged in, under the normal system after it is made); and a transfer stick for bundles in and out, which is untrusted. The bundle is copied into RAM and the transfer stick removed before a key stick goes in.
       - `update-sign` is fetched inside the live session at the commit hash Nick reads on his phone, and checked against that hash. It is never carried over from the normal system.
       - A key stick is plugged in **only while the workstation is booted from the live USB**, never under its normal system.
       - Under these conditions property (a) holds: the account agents run as never sees a key, its passphrase or its plaintext. Property (b) is the live boot, the key stick and the passphrase. In phase A it holds per session, not per signature: one passphrase entry covers every signature made in that boot.
       - **The weaker points, recorded.** Unlike a token, a key file can be copied, so in phase A property (a) rests entirely on the live environment and on `update-sign` being intact at every ceremony. Any compromise of either can copy the decrypted keys out silently and for good, where a token would limit it to mis-signing at that ceremony. Examples: a tampered live image, a tampered `update-sign`, a firmware implant planted from the normal system, an exploit in whatever reads the incoming transfer stick. A key stick plugged in under the normal system, even once, is treated as exposed and its keys are rotated. Nick accepted these residuals in writing for phase A on 2026-12-15 ([PR #2907 comment](https://github.com/njdaniel/conch/pull/2907#issuecomment-7755076308)).
     - **Phase B (paid, later): hardware tokens.** All four keys move to newly generated on-token keys, on at least two tokens, one off-site. Touch policy "fixed" ("always" on PIV), the admin PIN changed, the tokens used for nothing else and plugged in only at ceremonies. This is a planned two-release key rotation (§3.9, §4.3). One release adds the new public keys while feeds and `InRelease` are signed with both. A later release drops the phase-A keys, and signing with them stops only after an announced overlap window. Users who keep updating see nothing. An install that misses the window must be reinstalled manually and verified as at bootstrap, on every platform. Until an install takes the release that drops them, it still trusts the phase-A keys, so phase B's protection starts per install. After retirement both phase-A sticks are physically destroyed, not erased. #2897's container test must show that apt accepts a dual-signed `InRelease` with only one key in the keyring, with no warning (not yet checked). Cost: about USD 110 to 220, not checked.
     - `update-sign` and its ledger live in that environment.
     - Nick compares the digest it shows with the public release page **on his phone** before he enters the passphrase (phase B: before the touch). In this environment that check is meaningful, and properties (a)–(c) hold under the conditions above.
     - `update-sign --refresh` makes the 14-day APT re-sign a small offline step.
   - **Rejected alternative, tokens on the workstation** (recorded for a later revisit). No key can be copied, but property (c) is not met: a rooted workstation can swap what is signed, and that is unmitigated. It is paired with an independent monitor that compares published `Packages` and feeds against the attested release assets and alerts Nick's phone. The monitor detects; it does not prevent.
   - Agents running as their own account with no route to root is stronger for every option.
   - **Agent deny rules** cover the signing tool and its paths, as a second line only.
   - **`update-sign` is installed from the commit hash** Nick reads on the merged PR. Its changes are Nick's own merges.
   - **Three steps:**
     - `update-prepare`: network, no key; an agent may run it. It re-verifies attestations, checksums and release evidence.
     - `update-sign`: no network; Nick only. It obeys the **derivation invariant**: every byte it signs is derived by itself from three sources, and nothing the bundle supplies is signed. The sources are:
       - release files whose hashes are in the `checksums.txt` Nick compared (the `.deb`'s own control fields, `update-manifest.json`'s versions and server lists);
       - its own ledger of earlier signed content;
       - its own clock.

       It copies its inputs into its own storage and follows no symlinks. Its ledger is the last signed outputs, verified by signature before use. It sets every time field (`issued_at`, `expires_at`, `Date`, `Valid-Until`) itself, strictly greater than its ledger's last value, so a refresh needs no bundle.
     - `update-publish`: no key; it deploys atomically.
   - **Signing is the channel promotion.** An unsigned release stays a manual download.
   - **The keys:**
     - a primary and a co-equal backup feed key, on separate key sticks (phase A) or tokens (phase B), the backup proven once at the ceremony;
     - two APT keys.

     All the public halves are compiled into the app or shipped in the package from the first release.
   - **Platform signing credentials stay in CI** in tag-only environments. On Windows and macOS every in-app install needs both signatures.

4. **Verification in the app** happens in the Electron main process, with no new dependency (Node's `crypto`, confirmed on Electron 44.10.0; Electron's `net`). It checks:
   - **the signature** against any compiled-in key;
   - **parsing:** strict, rejecting integers above 2^53−1;
   - **matching:** `component`, `channel` and `platform` match;
   - **lifetime:** at most a compiled-in 45 days; not expired; `issued_at` no more than 5 minutes ahead of the local clock;
   - **monotonic `issued_at`:** not below the highest accepted, not below the app's build time, and an equal timestamp only with the same feed hash. A clock a day behind the stored value is reported as "check your clock" and never lowers the stored state;
   - **the signature list:** capped in size and count;
   - **version:** a candidate strictly newer than the running version;
   - **the file:** its size and SHA-256;
   - **the platform signature:** the signer identity pinned, and the embedded version equal to the feed's.

   **At install time** the staged entry must still be in the newest accepted, unexpired feed, and the file is re-hashed and its signature re-checked immediately before it runs. If the re-fetch fails, nothing installs. **Withdrawal** is a newer feed without the entry, and it deletes the staged file. A failed check installs nothing and is reported as "unknown", never "up to date".

   The update cache and its state live in a fixed private per-user location, never in a `--user-data-dir`, under one updater lock across instances. With a shared data root the app notifies but never downloads or installs.

5. **In-house, not `electron-updater`.** The updater is a small module in `desktop/main/updates/`. Its IPC takes verbs only, and main builds every URL and path. `electron-updater` is not adopted: its metadata is unsigned, it has no replay or expiry protection, and it would be the first runtime package shipped from `node_modules` (`desktop/deps-allowlist.txt`). For the macOS install step, Electron's built-in `autoUpdater` may be used behind the feed check if #2899 shows it fits. That adds no new dependency. Any local feed server it needs binds `127.0.0.1` only, with a random port and a single-use path.

6. **Linux: a signed APT repository.**
   - **Suites.** One suite per channel (`alpha` now; `beta` and `stable` when they exist). Metadata is published beside the feed, and pool entries redirect to the GitHub release assets.
     - The redirect is required: Cloudflare Pages caps each file at 25 MiB, and the alpha.32 `.deb` is 97.7 MiB.
     - On 2026-12-15 apt's downloader (`apt-helper download-file`) followed GitHub's own 302 for that `.deb` and accepted it against its SHA-256. The Pages `_redirects` hop in front of it, and so the full chain, is checked by #2897 before going live.
     - The signed `Packages` file carries each `.deb`'s hash, so the redirect target is trusted no further than any mirror.
   - **Keys and validity.** Two OpenPGP (Ed25519) repository keys, both in the keyring from the first release, under Decision 3's custody. `Valid-Until` is 45 days, the suite is re-signed every 14 days, and a keyless expiry watch reminds Nick.
   - **Bootstrap.** **The only trust bootstrap is installing an attested `.deb`.** No key is fetched from the update host or any URL, and the guide pins the full fingerprints.
   - **What the `.deb` ships:**
     - `/usr/share/keyrings/conch-archive-keyring.pgp`;
     - a deb822 sources file using `Signed-By`, as a conffile;
     - apt preferences that pin every other package from this source to -1, by host and by `release o=Conch`.
   - **Accurately stated:** on Linux the APT signature is the only signature in the install path, and an admitted package's maintainer scripts run as root. The pin guards against mistakes, not against a holder of the APT key. That is why the APT keys get the strictest custody.
   - **The hand-off.** Metadata is published atomically, with `Acquire-By-Hash`. The app never runs `sudo`, `pkexec` or PackageKit. It says that the system updater installs the update and shows copyable commands, whose versions come only from the signed feed. The existing replaced-files notice (#1600) offers the restart.

7. **A server's version only annotates.** Until negotiated admission (#2147 step 3b), the app always shows the newest signed release newer than the running one, whatever the server claims. If the server's claimed version is a signed feed tag, that entry is marked "matches your server". If the claim is newer or older than every entry, that is said. A candidate that would not sign in to a saved profile's server says so before install. An automatic background download happens only for a feed tag equal to the server's claim, or for the newest when no server is known. No downgrade is ever offered. The bundled helper is never updated on its own.

8. **Channels.** The channel names are release-engineering decision 24's. Through phase 3 only `alpha` has a feed and a suite. Nightly never gets one. A person can switch only toward a less stable channel, by a gesture checked in main; moving to a more stable one waits until it passes the installed version. On Linux the suite edit is the person's.

9. **Calls and data.** The app never downloads during a voice call or screen share, never restarts during one, and never restarts by itself. Profiles, settings and credentials live in user data and are untouched by an update.

10. **Privacy.** The check sends no account, server or profile data. A Desktop setting turns it off. Development builds never check.

11. **Until signed feeds exist (phase 0).** The app may show an "update available" notice read from the compiled-in GitHub Releases API, under four conditions:
    - no downgrade, and links only to tags in the fetched list;
    - only `tag_name`, `draft` and `prerelease` are read, and every link is a constant plus a validated tag;
    - its own credential-free fetch, refusing redirects, with a size cap and a timeout, where any failure means "unknown";
    - Decision 7's annotation rule.

    **Accepted risk, recorded:** this has the same root as the manual path with wider reach. A release published from a compromised GitHub account would be advertised to running desktops within about six hours. Its only action is opening the fixed release page, so a person still installs by hand. No minimum age is set during alpha, unless Nick chooses one. Phase 0 is within the manual policy that Decision 1 replaces, so it may ship before this ADR is accepted, once Decision 12 is agreed.

12. **The namespace is kept.** The `njdaniel` GitHub account and the `njdaniel/conch` path are kept for as long as any supported client or published verification instruction names them. A later organisation transfer keeps the old account, so the name cannot be re-registered, and is preceded by a release that compiles in the new path. The signed-feed phases do not depend on the path for trust; phase 0 and the manual path do. If Nick prefers to settle the organisation question first, phase 0 waits for it.

## Prerequisites that remain Nick's

- Accepting this ADR, and the `UpdateFeed` schema type.
- The namespace commitment (Decision 12).
- The custody set-up: a verified read-only live USB and two dedicated key sticks (phase A, $0 with sticks he owns). Then the key ceremony: two feed keys, two APT keys, the backup proven. Phase B, hardware tokens at about USD 110 to 220 (not checked), is his call when he wants it. Nick's written acceptance of phase A's recorded residuals (Decision 3, "The weaker points") was given on 2026-12-15, on PR #2907.
- The agent deny rules in settings.
- The hosting account and its scoped credential: Cloudflare Pages' free plan at `updates.conchvoice.com`, preferably under a dedicated Cloudflare account because Pages tokens are account-wide (not checked). The free plan allows 25 MiB per file and 20,000 files, enough for feeds and APT metadata; the `.deb` files stay on GitHub Releases.
- Windows signing enrollment, phase A: **SignPath Foundation, free for open-source projects.**
  - Conch qualifies on its face: AGPL-3.0, which is OSI-approved; a public repository; automated release builds; MFA on every maintainer's account.
  - The certificate names SignPath Foundation as publisher, and releases carry its attribution line.
  - Approval is case by case. Until it is live, Windows keeps the notice and the manual download.
  - With SignPath Foundation the pinned Authenticode identity is SignPath Foundation's, which is shared with every project it signs. The Windows second signature then proves "signed through SignPath Foundation", not "built by Conch". While it is in use the feed key alone bounds a Windows install, and design §3.9's "also needing our platform signature" does not hold. The verifier pins the most specific identity SignPath's certificate offers (#2898 checks what that is; not checked here).
  - Moving to another signer is a pin rotation: one release accepts both identities before builds signed by the new one ship, and SmartScreen reputation starts again.
  - SignPath's GitHub Action and its API token are a new Action (a dependency line) and a credential in the tag-only `release` environment.
  - Paid fallback: Azure Artifact Signing Basic at USD 119.88 a year (`docs/design/windows-signing.md`, prices of 2026-11-12).
- Apple Developer Program enrollment, USD 99 a year (`docs/design/macos-desktop.md` §12.2), only once there is a macOS tester to ship to (Q8). Until then macOS costs nothing because it ships nothing.
- Every `release.yml` change, and any new Action as a dependency line.
- Running `update-sign` for each release he wants offered to installed apps, and every 14 days for the APT suites.

## Consequences

- **Convenience.** On Linux, after one verified install, updates arrive through `apt` with the system's own updates. On Windows and macOS, after signing, through "Restart to update". After a server upgrade, testers are told which desktop matches it.
- **Steps for Nick:**
  - one `update-sign` per release, plus a re-sign every 14 days for APT;
  - booting the clean signing environment, plugging in the key stick and typing its passphrase each time (phase B: a token touch instead);
  - comparing one digest on his phone with the release page.

  A release he does not sign is not offered to installed apps. A missed APT re-sign makes `apt update` report an error after 45 days; the expiry watch exists to prevent that.
- **New things to keep:**
  - four keys, their backups and the rotation procedure;
  - the key sticks (phase B: tokens) and the signing ledger;
  - a hosting project;
  - the `UpdateFeed` type;
  - the updater module;
  - the expiry watch.
- **Root trust on Linux.** An enabled APT source means Conch's repository keys, with control of what the update host serves, can install a `conch-desktop` that runs maintainer scripts as root and may replace other packages' files. Custody (Decision 3) is the control.
- **Security review** precedes the merge of each of these: the custody procedure, the three scripts, the verifier, the APT packaging changes, every `release.yml` change, and the Windows and macOS install hand-offs (Windows with focus on the Authenticode check).
- **No claim** of unattended updates or platform readiness until #2903 records real-machine evidence.
- **Unchanged:** the release gates, the one release approval on `android-sign`, immutable releases and tags, attestations and `checksums.txt`, the deployment invariant (`conchd` gains no required process), and self-hosting. A self-hosted server neither hosts nor controls desktop updates.

## Alternatives considered

- **Keep manual only.** Safe, but every server upgrade costs every tester a manual reinstall, against Nick's 2026-12-14 goal.
- **Key files in Nick's home directory, or in a separate account on the same workstation.** Rejected after the security review and its re-review: the agents' account has routes to root there, so both fall to a compromised agent session, which is the same threat by another route.
- **A delegated online key in the `release` environment** (an offline root signing a 90-day key for CI). Fully automatic, but a compromised GitHub account could push a signed, installable update until the delegation expires. Revisit if per-release signing becomes the bottleneck.
- **A server-selected update target.** Rejected: the server's version is unauthenticated, so it could hide updates. It only annotates (Decision 7).
- **`electron-updater`.** Decision 5.
- **Attestation as the only trust.** Clients cannot verify Sigstore offline easily, and it does not resist an account compromise (decision 23's reasoning).
- **GitHub Pages hosting.** It cannot redirect, and a 100 MB `.deb` cannot be committed, so it cannot carry the APT pool.
- **Serving the APT keyring from the update host.** Rejected: host compromise would become root.
- **Auto-installing unsigned Windows builds.** Refused: it would remove the only check a person makes today, and Smart App Control blocks unsigned builds anyway.
