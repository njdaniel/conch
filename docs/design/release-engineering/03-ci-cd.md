# R3: CI/CD, merge gates and reproducible release artifacts

Issue #2334 (parent #2331). Planning only. Evidence: `.github/workflows/` at `335a2c28`, the GitHub API, and all 785 `ci.yml` runs created 2026-11-17 to 2026-12-01 (job data with `filter=all`, so re-runs count).

## 1. Inventory

| Workflow | Triggers | Jobs, runners | Token |
|---|---|---|---|
| `ci.yml` | PR, push `main`, dispatch | 31 jobs. `ubuntu-latest` mostly; `ubuntu-24.04` `desktop-deb` (L1331); `windows-latest` `voice-windows` (L415), `desktop-windows` (L645); `macos-15` `voice-macos` (L525), `desktop-macos` (L910), `ios-spike` (L1061). `rust`/`voice-check`/`desktop-voice-check` go self-hosted if `vars.HEAVY_RUNNER=local` (unset, no runners). | `contents: read` |
| `release.yml` | tag `v*`; dispatch (Windows dry run) | `release`, `desktop-deb`, `desktop-windows`, `attest`, `publish` | read; `attest` `id-token`+`attestations: write`; `publish` `contents: write` |
| `e2e-heavy.yml` | cron 03:17, dispatch | `e2e-heavy`, `e2e-cross` (firefox, webkit); 14/14 green | read |
| `process-checks.yml` | PR events | `issue-reference`, `approval-path-label`, `gate-review-label` | read |
| `approval-label.yml` | label `approval-path` | `dogfood-check-on-label` | read |
| `cache-cleanup.yml` | PR closed | `delete-pr-caches` | `actions: write` |

`changes` (L39) marks docs-only PRs using `main`'s copy of `scripts/ci-docs-only.sh`, so a PR cannot rewrite its classifier. Concurrency (L24) cancels superseded PR runs and keeps one pending `main` run: 42 of 216 `main` runs were cancelled, so not every `main` commit is tested.

**What is required.** `main` protection: status `check` only, `strict: false`, 0 reviews, admins enforced. No rulesets, no tag protection, no `release` environment; `allowed_actions: all`, `sha_pinning_required: false`. The repository is public and **user-owned**. `check` (L1019) needs 9 jobs (`changes, go, go-test-server, go-test, rust, voice-windows, web, desktop, desktop-windows`). **Not gated:** `web-e2e` (L1792), `desktop-smoke` (L1441), `voice-check` (L1873), `desktop-voice-check` (L1980), `voice-macos`, `desktop-macos`, `web-embedded`, both advisories jobs, `dogfood-check`, the nets/bot/p2/p3/isolation/community checks, and all of `process-checks.yml`, including the `approval-path` label check. The working gate lives outside the repository: `~/.claude/conch-helpers/mergequeue.sh` updates the branch, waits on every check, **re-runs failed jobs once ("CI here has known flakes")** and merges with `--match-head-commit`. Its header assumes strict protection, which is off.

**Local legs.** `make check`: fmt-check, invisible-check, go-scope, vet, lint, test, schema-compat, schema-ts, emoji-catalog, depgate, deploy-test, agent-claim-test, rust-check, web-check, desktop-check. `.githooks/pre-commit` runs the Go legs, schema-compat/ts, depgate and `rust-check.sh`, but not web-check or desktop-check, and skips lint if golangci-lint is absent.

**Release path.** Nick pushes `v*`. `release` re-runs the Go gates, `go test -race`, the three canaries and `make web-check`, and builds `conchd`/`conch` for linux/amd64, linux/arm64, darwin/arm64 (`CGO_ENABLED=0 -trimpath`). `desktop-deb` runs `desktop-release-guard.sh` (tag is HEAD, clean, on `main`, helper version matches), fetches the toolchain cold with SHA-256 checks, and builds the `.deb`; `desktop-windows` builds the unsigned preview installer. `attest` asserts the exact 8-file set, writes `checksums.txt` and runs `attest-build-provenance`; `publish` re-verifies both, pinned to `--signer-workflow release.yml --source-ref refs/tags/<tag>`, and creates a pre-release (suffix tag) or draft. Gaps: no code signing; no macOS desktop artifact; artifacts are rebuilt on the tag, not promoted from tested CI output; reproducibility unchecked; `setup-node cache: npm` (L114, L247) and apt/Electron caches restored from other refs (apt and Electron are hash-checked); anyone with write access can push a `v*` tag.

**Pinning (#1635).** `release.yml` is fully SHA-pinned, so #1635's acceptance looks met. The other workflows have 91 tag-pinned `uses:` (`checkout@v4` ×29, `setup-go@v5` ×21, `cache@v4` ×17, `setup-node@v4` ×14, `upload-artifact@v4` ×5, `cache/restore@v4` ×4, third-party `golangci-lint-action@v8` at `ci.yml` L159).

## 2. Measurements

- 785 runs: 568 PR (345 green, 123 red, 98 cancelled), 216 `main` (131/42/42), 1 dispatch. 216 PRs merged, 13 `approval-path`, about 15 a day.
- Wall time, first-attempt green: PR p50 19.2 min, p90 38.4; `main` p50 21.5, p90 38.2. Longest jobs (p50/p90 min): `web-e2e` 12.7/15.7 ×3 shards, `ios-spike` 10.0/12.6, `go-test-server` 6.1/11.7 ×5, `voice-windows` 9.1/10.5, `voice-macos` 8.5/10.1. Job times do not explain p90; runner queueing (macOS, Windows) and the `main` hold likely do.

| First-attempt failure per run | PR | `main` | Gated? |
|---|---|---|---|
| `check` | 13.7% (61/444) | 10.5% (16/153) | is the gate |
| `web-e2e` | 12.5% (55/439) | 9.2% (14/153) | no |
| `web` (unit) | 5.0% | 3.9% | yes |
| `desktop-voice-check` | 2.8% | 5.2% | no |
| `voice-macos` | 4.2% | 1.9% | no |
| `go-test` | 3.6% | 2.6% | yes |
| `isolation-check` | 3.1% | 2.0% | no |
| `desktop-smoke` | 3.0% | 2.6% | no |
| `go-test-server` | 2.8% | 3.3% | yes |
| `rust-advisories` | 2.6% | 0% | no |

- Red `main`: 37 of 153 runs (24%) had a red job; 14 were `web-e2e`. Three times PRs green on their own broke `main` together: stale generated TS types after #1969 (run 44559478679), `go-test` after #2091 (44821889410), and a `main` failing `go vet` with 16 jobs red after #2047 (44832728516).
- Flakes: 19 `Flake` issues filed, 7 open (#2244, #2327, #2230, #1955, #2239, #2330, #1989). On 2026-12-01 alone: an Ubuntu archive outage failed `desktop-deb`, Playwright installs and `desktop-voice-check` (#2325 fixed one script); App.test #2328, transcript.test #2330, voice reports #2311 and keyring smoke #2309 flaked under load.

## 3. Bottlenecks

1. **The flakiest, longest suite is outside the gate.** `web-e2e` (12.5% PR, 9.2% `main`, 3 × 12.7 min) caused 14 of 37 red `main` runs, yet `check` does not need it, nor `desktop-smoke` or `desktop-voice-check`. People and `mergequeue.sh` re-run until green, so flakes are absorbed and real breaks can merge.
2. **No tested-head serialization.** `strict: false` plus a gate covering 9 of 31 jobs let green PRs break `main` three times (6 red runs) in 14 days.
3. **Every run fetches from outside archives.** Bare `apt-get update` at `ci.yml` L200, L1396, L1480, `release.yml` L243, `e2e-heavy.yml` L140, and `playwright install --with-deps` in five places; `ci-voice-apt.sh` caches `.deb`s but still fetches indexes. Toolchain and advisory-database downloads add `voice-macos` "rust toolchain" (3 failures) and `rust-advisories` (12, fetches mixed with new advisories).

## 4. Proposal

### 4.1 Gate matrix

`changes` grows per-component outputs from a path map read from `main`. One aggregate (`gate`) stays the only required context and needs **every** PR job; a job that should not block moves to nightly. Skips count as passes only when the classifier skipped them.

| Change touches | Component jobs | Always |
|---|---|---|
| `internal/`, `cmd/` | go, go-test-server, go-test, canaries, nets/bot/isolation/community, web-embedded | text checks, schema-compat, schema-ts, depgate, advisories, process checks |
| `pkg/schema/`, `.github/`, `scripts/`, `Makefile`, `go.mod`, lockfiles | everything | same |
| `web/` | web, web-e2e, web-embedded, desktop-smoke | same |
| `desktop/` | desktop, desktop-smoke, desktop-windows, desktop-macos | same |
| `voice/` | rust, voice-check, voice-windows, voice-macos, desktop-voice-check | same |
| docs only | none | text checks |

The tested-head run (4.2) is always the full matrix, so path filtering only shortens the PR loop. `approval-path` PRs always run `dogfood-check`.

### 4.2 Tested-head serialization

GitHub's native merge queue requires an organisation-owned repository. Options:

- **A (recommended now):** `strict: true` and `mergequeue.sh` moved into `ops/` as a reviewed script without the silent re-run. A merge commit then has exactly the tested tree. Each merge restarts CI on the next PR: about 3 merges an hour at p50, enough for 15 a day.
- **B (later):** transfer to an organisation and use `merge_group` with batches of 2–3. This changes the attestation identity in every verification command; plan with R5.

Approval-path PRs: add CODEOWNERS for the approval-path list (from `process-checks.yml`) naming Nick, require code-owner review, and have the queue refuse an `approval-path` PR without Nick's approval on the exact head. Whether Nick presses merge or approves and lets the queue merge is D3.

### 4.3 Package-archive outages

1. Now: one `scripts/ci-apt.sh` (retries, timeouts, whole-command retry on fetch errors only) for every `apt-get`; Playwright installs browsers without `--with-deps`.
2. Next: a digest-pinned CI image on GHCR with the apt packages, Playwright browsers, pinned clang/libwebrtc and Electron, rebuilt weekly and on pin changes, attested. An outage then delays only the image build. Releases build from the same digest, recorded in provenance.
3. Fallback if the image is rejected: an apt mirror on Nick's server (one more thing to run).

### 4.4 Flake policy

- A failure that passes on re-run is a flake. Whoever re-runs files a `Flake:` issue that day with run link, test and log lines.
- Second sighting within 14 days: quarantine via a checked-in list per suite (Go `-skip` file, Playwright `@quarantine`, `#[ignore = "flake #N"]`), each entry naming its issue. The gate prints the list; a nightly job runs the quarantined set. Never `t.Skip`, `.skip` or deletion outside the list.
- Quarantine older than 14 days blocks the next release unless Nick waives it.
- No automatic re-runs in the queue; a weekly first-attempt failure report per job.

### 4.5 Release integrity

- Tag ruleset: only Nick creates `v*` (and R2's component tags); tags cannot move or be deleted. Releases trigger only on tags (true today); the `release` job gets the main-ancestry guard too.
- A `release` environment requiring Nick's approval guards `attest` and `publish`, and holds any future signing secrets. No `pull_request`, agent or `main`-push job sees a secret.
- Build once, promote: `main` CI produces the candidate set with checksums and provenance; the tag verifies that attestation and publishes the same bytes. Signed Windows/macOS and store builds are rebuilt by necessity and labelled so.
- Reproducibility: `SOURCE_DATE_EPOCH` from the commit and a pinned image; a nightly rebuild of the last release diffs checksums, Go binaries first.
- `sha_pinning_required: true` and an action allow-list once pinning is done.

### 4.6 Development builds

After `gate` passes on `main`, `dev-build` uploads the candidate set as artifact `dev-<sha>` (14 days) with provenance. No tag, release or deploy; R4 decides what staging pulls.

### Trust boundaries

| Event | Runs | Privilege | Publishes |
|---|---|---|---|
| `pull_request` (incl. forks) | PR head | read token | no |
| push `main` | merged commit | read; artifact upload | no |
| schedule, dispatch | chosen ref | read | no |
| tag `v*` by Nick | tagged commit on `main` | `id-token`, `contents: write`, behind `release` env | after approval |

```
PR -> changes -> component jobs -> gate (required) -> queue: update + full run on tested head
main -> gate -> dev-build (artifacts + provenance)
Nick tags -> verify candidate -> [release env approval] -> attest -> publish
```

## 5. Phased tasks

1. Pin the 91 actions; confirm and close #1635.
2. `scripts/ci-apt.sh` everywhere; Playwright without `--with-deps`.
3. Flake quarantine lists and nightly run; remove the silent re-run.
4. `gate` needs every PR job; require process checks (after 3, or it turns red often).
5. `strict: true`, in-repo queue, CODEOWNERS for the approval path.
6. Tag ruleset and `release` environment.
7. Per-component `changes` outputs.
8. GHCR CI image.
9. Dev builds, then build-once promotion and the nightly reproducibility diff.

## 6. Decisions for Nick

- **D1** Gate every PR-blocking job, accepting more red until the flake policy lands.
- **D2** Serialization: strict protection plus in-repo queue now (A), or an organisation transfer for the native queue (B).
- **D3** Approval-path: you press merge, or you approve the exact head and the queue merges.
- **D4** Outages: GHCR CI image (preferred) or an apt mirror on your server.
- **D5** Flake policy, including the 14-day quarantine release block and no automatic re-runs.
- **D6** Code signing: buy Windows/macOS certificates now or stay "unsigned preview" through alpha.
- **D7** A `release` environment needing your approval, and a tag ruleset limiting `v*` to you.
- **D8** Promote `main` candidates instead of rebuilding on the tag.
