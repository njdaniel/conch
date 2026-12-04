# R4 and R5: deployment, promotion and client distribution

- **Status:** Proposed, 2026-12-01, analysis for #2331 (children #2335 and #2336). Planning only: nothing here is deployed, bought, published or changed. R6 (#2337) reconciles it with 01 to 03.
- **Also coordinates:** #420, #449, #774, #780, #1751, #1971, #2138, and the #2147 audit (`docs/reports/2026-11-23-component-versioning-audit.md`).

## Part A: R4, deployment

### A1. Today

| Fact | Where |
|---|---|
| One DigitalOcean droplet runs every instance: `alpha` (alpha.gankbears.com, Nick's personal server, which his AI admin reaches over MCP), `opctl`, and `conch` (conch.gankbears.com, the public progress server with open sign-up). Caddy and one LiveKit are shared. | `docs/deploy.md` intro, "A second instance" |
| All instances run **one binary**: `conchd@.service` starts `/opt/conch/current/conchd`. `conch-server upgrade <tag>` must name every instance, so the public progress server and Nick's own server always change together. | `ops/deploy/conchd@.service`, `ops/conch-server` `cmd_upgrade` |
| Upgrade: download the binary and `checksums.txt` (checksum only: "corruption, not tampering"), verify a `pre-upgrade-<tag>-*` backup of every instance before stopping anything, record `PRAGMA user_version`, repoint `current`, restart, check `/healthz` reports `ok` and the tag. | `ops/deploy/conch-upgrade.sh`, `docs/deploy.md` §11 |
| Rollback: same schema version: repoint, writes kept. Higher schema version: restore the pre-upgrade archive; post-upgrade writes are lost and `conchd restore` signs everyone out, revokes agent credentials (Nick's AI admin included) and pauses invites and joining. | `docs/deploy.md` §10, §11 |
| Backups: nightly `sqlite3 .backup` plus `files/`, integrity-checked, encrypted off-site via rclone (the job exits 3 without it); 14 days local, newest 3 pre-upgrade archives. Litestream is optional (ADR-002) and **not deployed**. | `ops/deploy/conch-backup.sh`, `docs/deploy.md` §8 |
| After alpha.22 (#2138) `opctl`'s backup timer failed nightly (no off-site destination) and `alpha` had no backup timer. Confirm read-only with `systemctl list-timers 'conch-backup@*'`. | #2138 follow-up |
| Verification is `/healthz` plus a manual desktop smoke (#2138). No deployment record beyond `/opt/conch/state/<instance>`. | `conch-upgrade.sh` `healthz_version` |
| The packaged desktop admits **exact server tags only** (`desktop/main/compat.ts`, generated `compat.json`). An alpha.21 desktop refused the alpha.22 server, so a server upgrade has to wait until users install the matching desktop. | `desktop/README.md` §Server compatibility, #2138 |
| No staging: candidates see only CI e2e and `scripts/dev-stack.sh`. | `release.yml`, `scripts/dev-stack.sh` |
| Migrations run inside `conchd serve`. There is no offline `migrate` or `--check` command. | `cmd/conchd/main.go` |

### A2. Environments

| | dev | staging | production |
|---|---|---|---|
| Where | the workstation (`scripts/dev-stack.sh`), CI e2e worlds, `--temporary` instances | its **own** droplet, created for a release window and destroyed after (doctl, smallest size that runs LiveKit) | the alpha droplet: `alpha`, `opctl`, `conch` |
| Build | any commit, unsigned dev builds | the exact attested candidate (`vX-rc.N`) from `release.yml` | the same bytes, promoted |
| Data | synthetic, disposable | synthetic seed, plus a **migration rehearsal** on a copy of each production backup (A5) | real |
| DNS | localhost / LAN | `*.staging.<domain>`, never a production name | the production names |
| Credentials | dev only | its own `CONCHD_TOTP_KEY`, LiveKit keys, operator and agent credentials, its own doctl context and Space prefix | production only; no staging secret is ever valid here |
| Desktop | development build with `--allow-unlisted-server` | the candidate's packaged desktop | released desktop |

**Not on the same droplet:** every instance shares `/opt/conch/current`, so a staging instance there cannot run a different build. A separate droplet keeps the shared LiveKit and Caddy out of the test and costs only the hours it exists. A per-instance release pointer (`/opt/conch/instances/<name>/current`) is still worth doing, for the production canary (A4).

**Credential boundaries.** `ops/conch-server` reads one `~/.config/conch/server.env`. Add a required `--env staging|production` selecting `server-<env>.env`, refuse a host or domain listed in the other file, and print the environment in every prompt. GitHub Actions holds no droplet credential; deploys run from Nick's workstation (or a session under his recorded go-ahead). Staging uses its own bucket key.

### A3. Immutable candidate promotion

```
merge to main ─► CI green ─► tag vX-rc.N (Nick) ─► release.yml: build, checksums.txt, attest
                                                          │  (GitHub pre-release, "candidate")
                                                          ▼
                     staging droplet: conch-upgrade.sh vX-rc.N  ─► acceptance (A6) ─► evidence file
                                                          │
                      Nick approves promotion of the digest ▼
          promote: re-attach the SAME files under vX (no rebuild); checksums.txt unchanged
                                                          ▼
              production: verify attestation, conch-upgrade.sh vX (canary instance first)
```

- The candidate is its SHA-256 in `checksums.txt`. Promotion publishes **the same attested files** under the release tag: a `promote` path in `release.yml` verifies the rc attestations (`--source-ref refs/tags/vX-rc.N`) and creates the release from them, with no rebuild. `/healthz` then reports the rc tag (D5).
- `conch-upgrade.sh` verifies the attestation, not only the checksum.
- A **deployment record** per upgrade (environment, instance, from/to tag, digest, schema before/after, backup name and sha256, `/healthz`, operator, time) in `/opt/conch/state/deploys.jsonl`, copied into R3's release evidence.

### A4. Rollout and rollback runbooks

**Production canary order** (needs per-instance pointers): `conch` (public, low-value content), then `opctl`, then `alpha` (Nick's server and AI admin), a day apart. Until then the shared upgrade is all-or-nothing; say so in the release issue.

**Upgrade runbook** (adds to §11): (1) confirm backup timers and off-site copies are healthy for every instance; (2) confirm the compatible desktop is published and the admin's MCP client is current; (3) `conch-server --env production upgrade vX`; (4) `/healthz` version and db; (5) sign-in, send, voice join, and one MCP call from the AI admin; (6) record.

**Rollback decision tree:**

```
healthy? ── yes ─► done
   │ no
schema version changed? ── no ─► conch-upgrade.sh --rollback <instance>  (keeps writes)
   │ yes
writes since upgrade worth more than the fix-forward time?
   ├─ yes ─► fix forward: tag vX+1 through staging (rc), keep data
   └─ no  ─► conch-upgrade.sh --rollback: restore pre-upgrade archive,
             post-upgrade writes LOST, everyone signed out, agent credentials
             reissued, invites/joining paused (docs/deploy.md §10 checklist)
```

Announce the write loss first. Never run two `conchd` versions against one SQLite file.

### A5. Migration safety

- **Classify every release** in its changelog: *schema unchanged* (repoint rollback), *additive migration* (rollback requires restore), *destructive or renumbering* (for example migration 58's DM renumbering, which changes client-visible IDs). The release PR states the class; R3 can derive it from `user_version` across the tag range.
- **Rehearsal on disposable data, every migration release:** restore each instance's latest *off-site* archive (proving that path too) under `conch-drill` rules, run the candidate with no public listener, check `user_version`, `integrity_check` and the migration's invariants, then `conch-upgrade.sh --rollback` and confirm the previous tag serves. Where real data may sit for this is D4. Staging's public smoke uses synthetic data only.
- **Gap:** an offline `conchd migrate --data <dir> [--dry-run]` would let the rehearsal and the upgrade script check a migration without starting a server (file it after review).
- **Restore drill cadence:** monthly and before each migration release, recorded with the archive's name and the result (`docs/deploy.md` §9).

### A6. Compatibility evidence before promotion (named-build acceptance)

A candidate is promotable only with an evidence file for its digest: CI gates and e2e (`dogfood-check`, `p2-hardening`, `p3-local`, web-e2e, desktop-smoke); the #2147 step-1 matrix (previous released clients against the candidate server, and the reverse); the staging smoke (sign-in, chat, DM, voice, screen share, MCP admin call, reconnect after restart); the rehearsal result. Under today's exact-tag gate, "previous desktop against candidate server" is an expected refusal until negotiated admission (audit step 3), so the server is not promoted before its desktop is published.

## Part B: R5, client distribution

### B1. Today

| Client | How it ships | Updates |
|---|---|---|
| Web | embedded in `conchd` (`-tags conchweb`), served at `/app/` | `UpdateNotice.tsx` polls `/healthz` every 5 minutes and offers Reload; never reloads by itself |
| CLI / TUI | `conch_<tag>_{linux_amd64,linux_arm64,darwin_arm64}` on the release | manual download; no update check |
| Linux desktop | `conch-desktop_<ver>_amd64.deb` (Debian `0.1.0~alpha.N`), "technical preview" until #1603; **no AppImage** (`docs/desktop/linux.md`: AppImage, Flatpak, RPM not offered) | manual `apt install ./…deb`; the app notices it was replaced (#1600); no apt repo (Q-D6-8) |
| Windows | `Conch-<ver>-unsigned-preview-setup.exe`, unsigned (#780, `windows-signing.md` option 1) | manual reinstall |
| macOS | not released (#1751 stub) | none |
| Android | spike APK from CI (`android-spike`, #2007), signed with the **committed debug keystore**, a run artifact | manual sideload (#1971 guide pending) |
| iOS | `ios-spike` CI build; TestFlight waits on Apple Developer Program (#1988, #2009) | none |

Every pre-release tag (`v*-*`) is published immediately as a GitHub pre-release; a plain tag is a draft that Nick publishes (`release.yml`). Integrity is `checksums.txt` plus GitHub attestations; there is no signed update metadata and no channel concept.

### B2. Channels

| Channel | Version form | Source | Eligibility | Where it appears |
|---|---|---|---|---|
| nightly | `0.1.0-nightly.YYYYMMDD+g<sha>` | scheduled build of green `main` | CI green | CI artifacts only (7-day retention); **never a GitHub Release** |
| alpha | `v0.1.0-alpha.N` | Nick's tag | today's release gates | GitHub pre-release |
| beta | `vX.Y.Z-beta.N` (or `-rc.N`) | a promoted alpha digest | alpha in production for N days with no open release-blocker; staging evidence (A6) | GitHub pre-release |
| stable | `vX.Y.Z` | the same beta digest, promoted | beta evidence plus named-build acceptance (#449-style record) on supported platforms; signed where the platform requires it | GitHub Release (draft, then Nick publishes) |

Rules: promotion never rebuilds; updates only move forward (downgrade is a manual reinstall with a data warning); nightly shows a "development build" banner and never appears on the releases page. Components keep these channel names under R2's tags (`conch-desktop/vX`).

### B3. Update metadata and behaviour

Proposed: a per-component, per-channel `channel.json` attached to each release (component, channel, version, minimum server protocol, file names, sha256), signed with a project key held outside GitHub Actions' default token (minisign or Sigstore; R3 decides the tool, Nick signs off the dependency). Clients check it only against the **GitHub release URL compiled in**, never a URL a server provides (#2336; audit step 3).

| Platform | Check | Install |
|---|---|---|
| Web | `/healthz` version (as today) | Reload, user-initiated |
| Linux .deb | signed metadata, opt-in, at start and daily | manual; later a signed apt repo per channel (Nick decides) |
| Windows | signed metadata | manual until signing (#780, #901); no auto-installer while unsigned |
| macOS | after #1751 | manual |
| Android | in-app notice from signed metadata | sideload (same application ID and release key; never the debug key past nightly), Play later |
| iOS | TestFlight's own | TestFlight only (no Mac with Nick: CI builds and uploads) |
| CLI | `conch version --check`, opt-in | manual |

Never update during a call; never let a server force an unrelated component's update.

**Threats:** a hostile server cannot choose installers (fixed source, signed metadata); a tampered asset fails signature and attestation; a stolen CI token cannot publish stable (draft plus Nick, key not in CI); replay or downgrade fails a monotonic version and expiry. Tests: tampered file, tampered or expired metadata, older version offered, server-supplied URL ignored.

### B4. How a tester gets a build

Testers get the latest **alpha pre-release** only, verified as `docs/desktop/windows.md` shows; nightly stays with Nick and agents. Android: a release-key APK on the pre-release (#1971, D9). iOS: TestFlight (#1988). Until negotiated admission, testers upgrade the desktop the day the server is upgraded.

## Decisions for Nick

1. **D1 Staging:** an on-demand staging droplet (recommended) or a per-instance release pointer on the production droplet, or both.
2. **D2 Separate the production instances:** let `conch` (public), `opctl` and `alpha` run different releases, enabling a canary order.
3. **D3 Backups:** set off-site destinations for `opctl` and `alpha` (and `conch`) before the next upgrade; is Litestream wanted (adds a process, optional per ADR-002)?
4. **D4 Migration rehearsal data:** production archives on a short-lived staging droplet, or only in the production droplet's drill sandbox.
5. **D5 Promotion model:** rc tags promoted to release tags without rebuilding (reported version is the rc tag), versus rebuild on the release tag.
6. **D6 Channels:** adopt nightly / alpha / beta / stable and the eligibility rules in B2; how long an alpha soaks before beta.
7. **D7 Update metadata signing:** key type and custody (outside CI); a new dependency or action needs your sign-off.
8. **D8 Linux:** add AppImage at all, and when a signed apt repository.
9. **D9 Android release key:** create and custody a release signing key (replacing the debug keystore for testers); Play account later.
10. **D10 Apple:** the Developer Program (#1988), which gates TestFlight (#2009) and macOS signing (#1751).
11. **D11 Windows signing:** `windows-signing.md` recommendation (#901) before any Windows build leaves "preview".
12. **D12 Deploy credentials:** confirm that CI never holds droplet credentials and deploys stay workstation-run.
