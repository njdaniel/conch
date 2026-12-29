# Release engineering: design and roadmap (R6)

- **Issue:** #2337 (parent #2331). **Inputs:** `01-branching.md` (R1), `02-versioning.md` (R2), `03-ci-cd.md` (R3), `04-deploy-and-distribution.md` (R4, R5), the #2147 audit, `.claude/skills/release/SKILL.md`, ADR-000.
- **Checked at:** `335a2c28`, 2026-12-01.
- **Staging topology revised:** 2026-12-05, by Nick (§3.4, decision 13).
- **Status:** proposed. This document authorizes nothing. No branch, ruleset, CI change, deploy or release follows until Nick signs the decisions in §4.

## 1. Summary

1. **Trunk plus immutable tags.** `main` stays the only permanent branch, and there is no `develop`. A release branch is cut from a tag only when a hotfix needs one (R1 §4).
2. **Test the merged head before it lands.** Turn on "require up to date", and move the personal merge script into the repo without its silent re-run. A native merge queue appears to need an organisation, so defer it (R1 §4, R3 §4.2).
3. **Run one honest gate.** The required check covers every PR job. Flakes go on a named quarantine list instead of being re-run away (R3 §4.1, §4.4).
4. **Give agents their own GitHub identity.** Today every PR and merge is `njdaniel`, so GitHub cannot enforce reviews, code owners or "only Nick tags". Until agents have their own identity, process and the permission classifier enforce those rules.
5. **Make release prep a checked script.** It assembles CHANGELOG fragments and sets the voice version, and CI checks the compat list. Migrations get names and a lock file instead of slot reservations (R2 §6).
6. **Versioning follows #2147's audit order, unchanged:** matrix, then discovery, then shadow and negotiated admission, then component tags, then rollout. Until negotiated admission ships, every server release ships with its desktop (R2 §4–5).
7. **Separate the environments and the production instances.** That means:
   - an on-demand staging instance on the existing droplet;
   - per-instance release pointers, so the public server can be a canary ahead of Nick's;
   - upgrades that verify the attestation, and a record of each deployment;
   - working off-site backups for production;
   - a rehearsal of every migration (R4 A2–A5).
8. **Channels and signed update metadata come last,** once component artifacts exist. Clients trust only a compiled-in source and a key held outside CI (R5 B2–B3).

## 2. What today showed

These are from the alpha.24 release day, 2026-12-01.

- **Approval-path PRs merged one at a time, and a conflict surfaced only after a merge.**
  - #2294 was green at 07:31Z and merged at 14:40Z.
  - #2295 then merged `main`, re-ran CI for 37 minutes and merged at 15:18Z.
  - When #2310 pulled that in (`041b03c2`), it had to rewrite #2295's act-as tests for #2310's in-transaction rule. Git could not see this conflict; only tests on the combined head could (R1 §2).
  - In the previous 14 days, PRs that were green on their own broke `main` together three times: after #1969, #2091 and #2047 (R3 §2).
- **An Ubuntu archive outage stalled merges.**
  - archive.ubuntu.com failed `desktop-deb` on `main` (#2325).
  - Runs at 13:44Z, 14:40Z and 14:43Z ended red or cancelled until the retry fix merged at 15:17Z (R1 §2).
  - The same outage failed the Playwright installs and `desktop-voice-check`.
  - Bare `apt-get update` appears five times across three workflows (R3 §3).
- **The CHANGELOG was written at tag time.** `[Unreleased]` was empty, so #2338 wrote alpha.24's notes from scratch (R1 §2).
- **The voice-version bump was missed.**
  - #2338 first left `voice/Cargo.toml` at `0.1.0-alpha.23` (R2 §2). A second commit at 15:38Z fixed it.
  - A reviewer caught this, not a check. Otherwise `desktop-release-guard.sh` would have refused the tag partway through the release.
  - `desktop/build/compat.json` still ends at alpha.21.
- **Migration slot 60 collided.** #2295 and #2322 both took 60. #2319 carries a placeholder for 60 and must rebase after #2295 (R2 §6).
- **Production runs one shared binary.**
  - `alpha` (Nick's server and AI admin), `opctl` and the public `conch` all run `/opt/conch/current/conchd`, so they upgrade together.
  - After alpha.22, `opctl`'s backup failed every night and `alpha` had no backup timer at all (R4 A1).
- **The desktop gate pins exact tags.** The alpha.23 desktop refuses an alpha.24 server (R2 §2).
- **Flakes are absorbed, not fixed.** Over 785 runs (R3 §1–2):
  - `check` fails on the first attempt in 13.7% of PR runs.
  - The ungated `web-e2e` fails first time in 12.5%, and caused 14 of the 37 red `main` runs. 24% of `main` runs had a red job.
  - 7 of 19 flake issues are open, and four more flakes surfaced today (#2328, #2330, #2311, #2309).
  - The merge script silently re-runs a failed job once.
- **Load** (R1 §1, R3 §2):
  - 26 PRs merged on 12-01.
  - 140 of the 601 merges since 11-01 needed an update from `main`.
  - PR CI takes 19 minutes at p50 and 38 minutes at p90.
  - 42 of 216 `main` runs were cancelled, so not every `main` commit is tested.

None of these comes from having a single permanent branch. A `develop` branch would have hit every one of them and then added a promotion step (R1 §2).

## 3. The recommended design

### 3.1 Branching and merge (R1)

**Adopt R1's option B.** PR bases, claims (including #2147's) and `ops/issue-claim.sh` are unchanged. A deployed build is a tag, not a branch tip. CHANGELOG branches move to `changelog/<version>` from alpha.25 on.

**Hotfix flow** (R1 §6):
1. Fix on `main` first.
2. Cut `release/conchd/0.1.0-alpha.23` from the tag.
3. Open a cherry-pick PR into it; Nick merges.
4. Nick tags `v0.1.0-alpha.23.1`. This is valid SemVer and sorts before alpha.24.

Until negotiated admission ships (§3.2), a server hotfix also needs a desktop built from the same tag.

**Serialization.** R1 and R3 both say GitHub's merge queue needs an organisation-owned repository, and this one is user-owned. Neither analysis confirmed that in Settings, and R1 asks to confirm before deciding; treat it as likely, not certain.

A transfer would change:
- the Go module path;
- the attestation `--repo` and `--signer-workflow` pins;
- the release URLs that shipped clients use.

R5 compiles the GitHub release URL into clients, so if a transfer ever happens it must come before phase 4.

**Recommendation:** `strict: true` plus a reviewed `ops/merge-queue.sh` that merges with `--match-head-commit` and never re-runs. R3 estimates about 3 merges an hour at p50. That is enough for 15 a day, but a 26-merge day like today would take about 9 hours of serial merging. Revisit the organisation question if queue wait becomes the bottleneck.

**Identity.** This reconciles R1 D4 with R3 §4.2 and §4.5. All 30 most recent PRs were authored by `njdaniel`, and GitHub does not let an author approve their own PR. So:
- requiring code-owner review would block every approval-path PR;
- a tag-creation limit or `release`-environment approval cannot tell an agent from Nick.

Give agents a GitHub App identity with no admin or bypass rights. Until then:
- the tag ruleset still stops tags being moved or deleted;
- "Nick merges approval-path PRs and pushes tags" stays a process rule;
- Nick names the merge order for approval-path PRs that touch the same tables, and each is re-tested on the one before (R1 §4).

### 3.2 Versioning and compatibility (R2, on #2147)

#2147 stays the owner, and its audit order is kept exactly (R2 §4):
- **Step 1:** a cross-release matrix with machine-readable evidence, and no behaviour change.
- **Step 2a:** the discovery shape in `pkg/schema`. This needs a schema bump and an ADR.
- **Step 2b:** conchd serves discovery without auth; `/healthz` is unchanged.
- **Step 3a:** clients compute verdicts in shadow while the exact gate still decides.
- **Step 3b:** negotiated admission, with security review. It must keep #2258 and #2279's "no bearer while on hold".
- **Step 4a:** component workflows, and `v*` becomes an index.
- **Step 4b:** an explicit helper-pairing rule replaces tag equality.
- **Step 5:** the negotiating desktop ships before the first lone `conchd`.

R2 adds two steps: **H1** (generate or check `compat.json`, and check the voice version) and **H2** (a migration ledger).

**Tags:** `conchd/v*` and `conch-desktop/v*` first. The CLI is released with `conchd`. `v*` stays, because `go install` needs it and it becomes the index. Today's `tags: ["v*"]` trigger does not match a `/`, so component tags cannot fire the current pipeline (R2 §5).

**Desktop exact-tag pinning** (R2 and R4 reconciled; they agree). Until step 3b:
- every server release ships with a matching desktop;
- the server is not promoted to production before its desktop is published (R4 A6);
- future tags are never allowlisted.

`compat-extra.json` cannot help, because it only lets a new desktop accept older servers.

**Migrations** (R1 against R2). R1 proposed reserving slots in the claim. R2 proposes named entries and a generated `migrations.lock` instead. **Adopt R2:** the claim script stays untouched, and tested-head merging fixes the final number. The single integer `user_version` stays, so the downgrade refusal still works. The lock's "first tag shipped" column gives R4 its per-release migration class.

### 3.3 CI/CD, supply chain and signing (R3)

**The gate.** One aggregate `gate` needs every PR job. Per-component path filtering only shortens the PR loop, because the tested-head run always uses the full matrix, and approval-path PRs always run `dogfood-check` (R3 §4.1).

R3 orders gating after the quarantine work. But `mergequeue.sh` already waits on every check, so making `check` also require `web-e2e` and the desktop jobs only writes down today's practice. That is safe in phase 0. Requiring the process checks waits for quarantine (phase 1), as R3 says.

**Flake policy:** R3 §4.4 as written. A re-run that passes means filing a `Flake:` issue that day. A second sighting goes on the checked-in quarantine list. Quarantine older than 14 days blocks the next release unless Nick waives it. There are no automatic re-runs.

**Outages:** `scripts/ci-apt.sh` with retries now. Next, a digest-pinned GHCR CI image, which is preferred over running an apt mirror on Nick's server.

**Supply chain:**
- Pin the 91 tag-pinned actions. `release.yml` already meets #1635, so close #1635 with this work.
- Then set `sha_pinning_required` and an action allow-list.
- A `release` environment guards `attest` and `publish`. No PR, agent or `main`-push job sees a secret.
- The release ancestry guard must accept commits on `main` **or** a protected `release/**` branch. R3's guard for `main` only would refuse R1's hotfix tags.

**Promotion** (R3 D8 against R4 D5). R3 builds once on `main` and promotes; R4 builds on an rc tag and re-publishes the same files under the release tag. These are staged as follows:
- **Through alpha:** the alpha tag *is* the candidate. `release.yml` builds it once, it goes to staging, and the same bytes go to production. No rc tags are needed.
- **For beta and stable:** use R4's rc-to-release promotion without a rebuild. The reported version is the rc tag; desktop and server are both stamped with it, so the exact gate stays consistent.
- **R3's build-on-`main`:** it starts as `dev-<sha>` artifacts (nightly, staging smoke). Full build-once promotion and the nightly reproducibility diff come later.

**Evidence and index signing** (R2 §5, R3 §4.5, R4 A3/A6, R5 B3). The four proposals overlap, and they collapse into two `pkg/schema` types:
1. **A release-evidence document per candidate digest.** It records CI gates, matrix run IDs, the staging smoke, the rehearsal, and deployment records appended from `deploys.jsonl`. `evidence-check` counts staging-class records as staging evidence and excludes them from production targets, even on the production droplet. The workflow attests the document.
2. **`release-index.json`,** which is the update metadata. R5's `channel.json` becomes a channel field of the index, not a separate file.

Attestation proves which workflow built a file. It does not stop a stolen workflow token from producing a new attested release, and clients cannot easily verify Sigstore offline. **Recommendation:** attest the index *and* sign it with a key held outside CI. Both types go through the schema-change skill.

**Code signing.** Windows and macOS stay "unsigned preview" through alpha (R3 D6, R5 D10/D11). Android gets a release key before any tester APK.

### 3.4 Environments, promotion, backups, rollback and migrations (R4)

**Staging** runs at `staging.gankbears.com` on the existing droplet. It has its own SQLite database, credentials, service config and release pointer, so it can run a different tag from production. `CONCH_INSTANCE_CLASS=staging` identifies the instance, and the host keeps its `production` marker. Before creating staging, fix upgrade-all so an upgrade with no names only touches instances in the selected class.

**Same-host mode.** Check available CPU and memory before creating or starting staging. Set systemd `MemoryMax` and `CPUQuota`, give staging lower `CPUWeight`, and stop it while idle. Staging has its own key on the shared LiveKit. Creating the instance restarts LiveKit once, at a quiet time.

**Credential split.** `ops/conch-server --env staging|production` selects the operator credentials and checks the target domain. Separate-droplet mode also checks the host. On the shared host, a staging-only SSH key invokes a forced-command dispatcher limited to staging-class operations. Each script checks the target instance's class before acting, so staging cannot overwrite production data, credentials or pointers. CI holds no droplet credential.

**Same-host teardown.** Use `remove-instance.sh` for the staging-class instance and delete only its DNS record. Leave the droplet and shared services in place. There are no droplet, firewall or Space operations in this path.

**Shared ops scripts.** `/opt/conch/bin` stays at production's ref. Test script changes in CI fixtures and later on a separate staging droplet.

**Previous topology.** The proposed on-demand droplet in its own DigitalOcean team gave staging independent DNS, credentials and a Space prefix. It isolated LiveKit and Caddy and cost only the hours it ran. Same-host staging is enough for alpha. The separate-droplet runbook and `ops/conch-staging` (#2545) become the default once billing is resolved or the shared-scripts limit matters. The decision to merge #2548 remains open.

**Production instances** get per-instance pointers (`/opt/conch/instances/<name>/current`). The canary order is `conch`, then `opctl`, then `alpha`, a day apart. Never run two `conchd` versions on one SQLite file.

**Upgrades.** `conch-upgrade.sh` verifies the attestation, not only the checksum, and writes a deployment record.

**Backups.** Fix the production off-site destinations before the next upgrade. Staging uses synthetic data and has no backups. Litestream is not needed now; it would add a process.

**Rollback** follows R4 A4's decision tree. If the schema is unchanged, repoint and keep the writes. If it changed, choose between fixing forward and restoring the backup in production. A restore loses post-upgrade writes and signs everyone out, so announce that first. For staging, reseed synthetic data on the previous tag when a schema change prevents repointing alone.

**Migrations:**
- Every release states its migration class.
- Every migration release is rehearsed in the production drill sandbox on a disposable copy of an off-site archive.
- File an issue for an offline `conchd migrate --dry-run`.

**Promotion** needs R4 A6's named-build evidence.

### 3.5 Client channels and signing (R5)

**Channels:** nightly, alpha, beta and stable.
- Promotion never rebuilds.
- Nightly is never a GitHub Release.
- Updates only move forward.
- Through phase 3 only the alpha channel exists, as today. Testers get the latest alpha pre-release.

**Update checks** (R5 B3):
- Clients check only the GitHub release URL compiled into them, never a URL a server supplies.
- Clients never update during a call.
- No server can force an update to an unrelated component.
- Tests cover a tampered file, tampered or expired metadata, a downgrade offer and a server-supplied URL.

## 4. Owner decisions

"**Before P1**" marks decisions needed before phase 1 starts. Phase 0 needs none of them, apart from #10 and #22, which only ask Nick to change settings he controls.

| # | Decision (source) | Options | Recommendation | Blocks |
|---|---|---|---|---|
| 1 | Branching model (R1 D1) | main + develop; trunk + tags | Trunk + immutable tags | **Before P1.** All later phases |
| 2 | Serialization (R1 D2, R3 D2) | strict + in-repo script; move to an organisation for a native queue | Strict + `ops/merge-queue.sh`; confirm that queues are org-only | **Before P1.** P1.2, P1.3 |
| 3 | Agent GitHub identity (R1 D4; underlies R3 D3, D7) | GitHub App or bot; keep one identity | App, no admin or bypass; security review | **Before P1.8.** Required reviews, CODEOWNERS, tag-creation limit |
| 4 | Approval-path merge act (R3 D3) | Nick presses merge; Nick approves exact head and the queue merges | Nick presses merge until #3 lands | P1.2 approval-path mode |
| 5 | Gate every PR job (R3 D1) | as today; all jobs | All; web-e2e and desktop in P0 | P0.4, P1.3 |
| 6 | Flake policy (R3 D5) | R3 §4.4; variants | Adopt, including the 14-day block | **Before P1.** P1.1 |
| 7 | Tag ruleset, `release` environment (R1 D3, R3 D7) | ruleset only; both | Ruleset now (`v*`, `*/v*`); environment in P1 | P0.1, P1.7 |
| 8 | Migration numbering (R2 D7, R1 §4) | slot reservations; named entries + lock | Named + lock | **Before P1.** P1.4 |
| 9 | Home of versioning slices (R2 D1) | #2147 sub-issues; under #2331 | #2147; the dispatcher completes the audit claim | **Before P1.** P1.9, P3 |
| 10 | Branch cleanup (R1 D6) | auto-delete + one-time sweep; leave | Yes, after the claim test passes | P0.8 |
| 11 | Hotfix policy (R1 D5) | `-alpha.N.M` for the deployed line; always roll forward | Adopt | P2.8 |
| 12 | Promotion model (R3 D8, R4 D5) | rebuild on tag; rc to release; build on `main` | Alpha tag is the candidate; rc for beta and stable | **Before P2.** P2.5, P4.3 |
| 13 | Staging (R4 D1) | same-host instance or on-demand droplet, with per-instance pointers | **Decided 2026-12-05.** Staging-class instance at `staging.gankbears.com`, forced-command key, no backups, shared LiveKit. Separate droplet later (§3.4). | P2.3, P2.4 |
| 14 | Separate production instances (R4 D2) | shared binary; per instance | Per instance, canary order | P2.3 |
| 15 | Rehearsal data (R4 D4) | staging droplet; production drill sandbox | Drill sandbox, so data stays on its host; security review | P2.6 |
| 16 | Deploy credentials (R4 D12) | workstation only; CI deploys | Workstation only | P2.1 |
| 17 | CI outage fix (R3 D4) | GHCR image; apt mirror on Nick's server | GHCR image | P2.7 |
| 18 | Component tags (R2 D2) | per R2 §5 | `conchd/v*`, `conch-desktop/v*`; keep `v*` | P3.5 |
| 19 | Support window, meaning of pre-1.0 bumps (R2 D3) | current + previous generation; other | Current + previous, where the matrix proves it | P3.1 |
| 20 | Discovery document (R2 D4) | new unauthenticated document; extend `/healthz` | New document; schema bump + ADR | P3.1–P3.3 |
| 21 | Coordinated desktop until step 3b (R2 D5) | accept; allowlist future tags | Accept | Nothing; confirms today's rule |
| 22 | Backups (R4 D3) | off-site for production; add Litestream | Off-site for production now, no Litestream | P0.9 |
| 23 | Update trust root and key custody (R2 D6, R5 D7) | attestation only; key outside CI (minisign or Sigstore) | Key outside CI + attestation; security review | P4.1 |
| 24 | Channels and soak time (R5 D6) | per R5 B2 | Adopt the names; set the soak at P4 | P4.2, P4.3 |
| 25 | Windows and Apple signing (R3 D6, R5 D10, D11) | buy now; unsigned through alpha | Unsigned through alpha | Windows auto-install, macOS, TestFlight |
| 26 | Android release key (R5 D9) | create and keep custody; debug key | Create before any tester APK | P4.4 |
| 27 | AppImage, apt repository (R5 D8) | add; defer | Defer | P4.4 |

## 5. Phased roadmap

**Tags:** [ADR] needs an ADR, [schema] a `pkg/schema` bump, [sec] security review, [AP] approval-path handling (Nick merges), and [Nick] a setting or operation only Nick performs.

**Phase 0: quick wins, no strategy decision.**
- P0.1 [Nick] A `v*` and `*/v*` tag ruleset: create only, no update or delete.
- P0.2 [sec] `scripts/ci-apt.sh` with retries for every `apt-get`, including the one in `release.yml`. Playwright installs without `--with-deps`.
- P0.3 Extend `ci-voice-apt.sh`'s `.deb` cache to the other apt jobs. It still fetches indexes, so this is partial until P2.7.
- P0.4 `check` requires `web-e2e`, `desktop-smoke` and `desktop-voice-check`.
- P0.5 Fix `compat.json` drift: add each tag once the desktop has run against it.
- P0.6 A `scripts/release-prep.sh <tag>` that sets `voice/Cargo.toml` and the lock, plus a CI check that the voice version matches the CHANGELOG head and `compat.json` (R2 H1).
- P0.7 A CI check for duplicate migration numbers.
- P0.8 [Nick] Branch hygiene:
  - move the primary checkout off `issue-720/principal` (its CLAUDE.md is stale);
  - confirm `agent-claim-test` passes;
  - turn on auto-delete;
  - sweep merged branches, excluding `agent-claims/*` and branches with open PRs.
- P0.9 [Nick] A read-only check of `conch-backup@*` timers; set off-site destinations for `opctl` and `alpha`.
- P0.10 Pin the 91 actions and close #1635.

**Phase 1: tested-head merging and honest gates.** It starts with P1.0 [ADR]: ADR-019 (018 is taken by the account-recovery ADR, PR #2277), covering trunk, tags, gates, identity and flake policy.
- P1.1 Quarantine lists, a nightly run of the quarantined set, and a weekly first-attempt report.
- P1.2 [AP][sec] `ops/merge-queue.sh` with no re-run, then `strict: true`.
- P1.3 `gate` needs every job, and a `main` ruleset requires the process checks.
- P1.4 Named migrations plus `migrations.lock`. They touch store migration steps, so label the PR approval-path if they touch approval tables.
- P1.5 CHANGELOG fragments, assembled by `release-prep.sh`.
- P1.6 [sec] The release guard accepts protected `release/**`, and the `release` job gets the same guard.
- P1.7 [sec][Nick] A `release` environment on `attest` and `publish`.
- P1.8 [sec] The agent App identity, then CODEOWNERS and required review.
- P1.9 #2147 step 1: the compatibility matrix, recording evidence only.

**Phase 2: environments and promotion.**
- P2.1 [sec] `conch-server --env` split.
- P2.2 [sec] Attestation-verified upgrades and `deploys.jsonl`.
- P2.3 Per-instance pointers and the canary runbook.
- P2.4 [sec] Same-host staging and runbook (#2553). The separate-droplet runbook and `ops/conch-staging` (#2545) move to the future mode.
- P2.5 [schema] The release-evidence document. Select staging smoke and production deployment targets by instance class.
- P2.6 [sec] #2518 covers migration class, the rehearsal, and an issue for `migrate --dry-run`. Rehearse and test restore-based rollback in the production drill sandbox. Staging supplies the synthetic smoke.
- P2.7 [sec] The GHCR CI image.
- P2.8 The hotfix runbook, cut only when a hotfix needs it.
- P2.9 `dev-<sha>` artifacts.

**Phase 3: independent versions** (#2147 steps 2–5).
- P3.1 [ADR][schema] Discovery shape.
- P3.2 Serve discovery.
- P3.3 Shadow verdicts.
- P3.4 [sec][ADR] Negotiated admission.
- P3.5 [schema][sec] Component workflows and the `release-index.json` index.
- P3.6 Helper pairing rule.
- P3.7 First lone `conchd`: canary, rollback drills and PWA checks (#1970).

**Phase 4: channels and distribution.**
- P4.1 [sec][schema] Index signing key and client verification.
- P4.2 Nightly channel.
- P4.3 Beta and stable promotion.
- P4.4 Android key, Windows and Apple signing, Linux packaging (each on its decision).
- P4.5 Build once from `main`, and a reproducibility diff.

```mermaid
graph LR
  P0.2-->P0.3 & P2.7
  P0.4-->P1.1-->P1.2-->P1.3
  P1.1-->P1.3
  P0.5-->P0.6-->P1.5
  P0.7-->P1.4
  P1.2-->P1.4
  P0.1-->P1.7
  P1.8-.->P1.7
  P1.0-->P1.2 & P1.8
  P1.6-->P2.8
  P2.1-->P2.4
  P1.4-->P2.6
  P2.2-->P2.3-->P2.4
  P1.9-->P2.5
  P2.2-->P2.5
  P1.3-->P2.9
  P2.1-->P2.2
  P3.1-->P3.2-->P3.3-->P3.4-->P3.7
  P1.9-->P3.3
  P2.5-->P3.5-->P3.6
  P3.5-->P3.7
  P2.3-->P3.7
  P3.5-->P4.1-->P4.3
  P2.9-->P4.2
  P2.7-->P4.5
  P2.9-->P4.5
```

Each slice is one issue, one branch and one PR. Slices that touch the same files (`ci.yml` in P0.2, P0.4, P1.3) are serialized, never run in parallel.

## 6. What this does not do

- **No unsafe cutover.**
  - No `develop` branch, no rebase of PR bases, no history rewrite.
  - No organisation transfer unless Nick chooses it.
  - No change to a ruleset or CI before sign-off.
- **Existing claims and PRs are honoured.**
  - #2147's claim and every `agent-claims/*` branch stay as they are.
  - #2310, #2313, #2319, #2322 and #2338 merge under today's rules, in the order Nick names. #2319 keeps its documented order.
  - alpha.24 ships under today's release procedure.
- **No mixed server binaries** on one SQLite database, and no Litestream.
- **No new tags yet** for mobile, the helper or Cloud. **Cloud is out of scope;** it is managed in its own repository.

## 7. Review plan

1. **Independent security review, before any implementation PR,** of:
   - the agent identity and its permissions (P1.8);
   - the tag ruleset and the `release` environment, including what one shared identity can still do;
   - `ops/merge-queue.sh`;
   - every change to `release.yml`;
   - the credential split and the rule that CI holds no droplet credential;
   - where rehearsal data lives;
   - negotiated admission (P3.4), which must not send a bearer token while compatibility is on hold;
   - signing-key custody and client verification of update metadata (P4.1).
   Each of these slices also gets the `security-reviewer` pass at PR time.
2. **ADRs that Nick signs:**
   - ADR-019, for branching, gates, identity and flake policy, before phase 1;
   - an ADR or amendment for discovery and negotiated admission, before P3.1;
   - an ADR for environments, promotion, channels and the update trust root, before phase 2 is complete.
   Schema bumps follow the schema-change skill, and Nick signs them.
3. **Owner sign-off on §4.** Nick records each decision on #2331. The principal then files the phase 0 and phase 1 slices as executable issues: versioning slices under #2147, the rest under #2331.
