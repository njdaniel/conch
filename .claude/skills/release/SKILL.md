---
name: release
description: The gated release procedure — preconditions, version choice, CHANGELOG, Nick-signed tag, GitHub release via release.yml (a draft for a plain tag, a published pre-release for a -suffix tag). Use for any tagged release; releases are Tier-H (Nick signs off, per ADR-000).
---

# release

Releases are Tier-H: Nick signs off, always (ADR-000). The tag push is the
sign-off act; `release.yml` turns a plain `v*` tag into a draft GitHub release, and a tag with a pre-release suffix (`v0.1.0-alpha.1`) into a published pre-release for testers.

<a name="preconditions--all-six-verified-fresh-before-any-tag"></a>

## Preconditions — all nine, verified fresh, before any tag

1. CI green on `main` (`gh run list --branch main`), including the
   dogfood-check and p2-hardening-check jobs, **in a full run of the commit to
   tag**. Most pushes to `main` skip the code jobs, because their pull
   request's run has just passed them on exactly the same files (#3571,
   `scripts/ci-same-tree.sh`). Such a run is green and its summary says
   "Reused run", with a link to the pull request's run. That is enough for
   daily work, but not for a tag: `release.yml`'s `evidence-gates` job wants
   the jobs themselves in `main`'s push run and refuses a run that skipped
   them. The release PR's merge gets a full run by itself, because it changes
   `CHANGELOG.md`. For any other commit, choose **Re-run all jobs** on its
   push run (`gh run rerun <run>`, without `--failed`): a re-run is always
   full. A manual run (`gh workflow run ci.yml --ref main`) is full too, but
   `evidence-gates` doesn't take it for a commit on `main`. Whether a release
   could count the reused run instead is Nick's to decide (#3571); until he
   does, a release needs its own full run.
2. `go run ./e2e/p2-hardening` passes locally against the release commit. It
   is the P2 exit gate (issue #81) and runs the P1 canary, `e2e/dogfood`, as
   its last step, so this one command is both. A release **does not ship**
   when it fails. What it proves and how to read a failure: the manual
   section "The P2 hardening gate" (`docs/manual.md`).
3. The latest principal-review report shows no unresolved invariant drift
   (open drift → fix or get Nick's explicit acceptance first).
4. **Nick's sign-off is recorded** — on the release issue or in writing.
   Session-scoped authorization counts only if it explicitly names releasing.
5. `scripts/quarantine-check.sh` passes **with gh signed in**, so it checks
   the issues too (its output has no "issue states not checked" note). It
   fails when a test on the flake quarantine list, `ci/quarantine.yml`, has
   been there over 14 days without a waiver naming Nick, or its issue is
   closed (flake policy, `docs/design/release-engineering/00-design.md` §3.3,
   #2367). A quarantine over 14 days blocks the release until the test is
   fixed or Nick waives it (`waiver: "Nick: <why>"` on the entry, in a PR).
   Look at the last nightly `quarantine` workflow run too: a quarantined
   test that fails every night is broken, not flaky.
6. **The real-device check is recorded on the release issue** starting with
   `v0.1.0-alpha.29`. Install the release candidate's packaged desktop `.deb`,
   built from the release PR's head (`make desktop-build`; CI keeps no
   downloadable `.deb` before the tag), on Nick's Pop!_OS COSMIC machine and run the
   [real-device checklist](../../../docs/release/real-device-check.md) against
   staging. Nick runs it, or the principal runs it with Nick at the machine.
   Record pass or fail and a note for each item. **No record, no tag.** A
   failed item blocks the tag unless Nick waives it in writing on the release
   issue. `v0.1.0-alpha.28` was signed off before this gate took effect.
7. **Documentation freshness is recorded on the release issue.** Run
   `make docs-check` at the exact candidate commit. Update the root README's
   "Available in" heading and release-notes link for each release in the
   release PR: `make docs-check` fails until the README names the newest
   CHANGELOG release, and `release-prep.sh` prints that finding. Review the
   root and component READMEs, manual, install guides, compatibility and
   platform matrices, download links, changelog and known limitations against
   that candidate's artifacts and test evidence. Record the tag and commit,
   what was checked, by whom, and the results. See
   [Maintaining docs](../../../docs/maintaining-docs.md).
8. **A security audit is recorded on the release issue when the release ships
   security-critical changes:** any PR since the previous tag that is labelled
   `security` or `approval-path`.
   - **Who and where:** the `security-auditor` agent, started on Opus 5.6 (`model: opus`; Nick, 2026-12-26), reads those PRs
     together, with the code paths they meet, at the candidate commit (the
     release PR's head). It works in a scratch worktree, never in the
     candidate's.
   - **What gets recorded:** the verdict, the commit audited and every must-fix
     item.
   - **Must-fix items:** each one is fixed and re-checked by the auditor, or
     Nick waives it in writing on the release issue. A `BLOCK` always names
     at least one must-fix item.
   - **Late PRs:** a `security` or `approval-path` PR that lands after the
     audit needs a re-audit of that PR before the tag.
   - **No record, no tag.** A release with no such PR records
     "none since <tag>" instead.
9. **No known Go advisory is open**, starting with the release after
   `v0.1.0-alpha.34`. `bash scripts/govulncheck.sh` passes on the exact
   candidate commit, against the live database (exit 2 means that the database
   couldn't be reached: that is not a pass). Record the result on the release
   issue, with every accepted entry in `ci/govulncheck-accepted.txt`.

## Procedure

1. Pick the version: `v0.x.y` SemVer (session-1 decision — pre-1.0, tags only
   at Nick-gated releases). Minor for features, patch for fixes; pre-1.0
   breaking changes ride minor bumps but must be called out in the CHANGELOG.
2. Update `CHANGELOG.md` (Keep a Changelog format) in a release PR, landed
   like any other before tagging — the tag points at a clean `main`.
   User-facing PRs leave their entry as a fragment,
   `changelog.d/<issue-or-PR>.<added|changed|fixed|security>.md`, one bullet
   in the CHANGELOG's style (convention: `changelog.d/README.md`; #2376).
   **Run `scripts/release-prep.sh <tag>`** (for example
   `scripts/release-prep.sh v0.1.0-alpha.25`; `--dry-run` first prints the
   section and changes nothing) and commit what it changes. It adds
   `## [0.1.0-alpha.25] - <today>` above the previous release, holding the
   `[Unreleased]` notes (moved) and the fragments under `### Added`,
   `### Changed`, `### Fixed` and `### Security`, each sorted by number, and
   deletes the fragments; if the section is already there, it merges the
   fragments into it instead. With no fragments and no `[Unreleased]` notes it
   refuses (it prints the heading to add). It also sets the voice helper's
   version, the `[workspace.package]` `version` in `voice/Cargo.toml`, to the
   tag's (`0.1.0-alpha.25`), moves the four workspace entries in
   `voice/Cargo.lock` (`cargo update --workspace --offline`; if that fails,
   nothing is changed), and runs `scripts/release-version-check.sh`. Running
   it again changes nothing. Then edit the section by hand: the summary and
   upgrade notes above the subsections (as in alpha.24), related bullets
   grouped, and the breaking changes step 1 asks for. Features behind a flag
   follow the [feature-flag policy](../../../docs/design/feature-flags.md) §7:
   the notes describe only what is on by default or documented for operators,
   and record each flag introduced for operators, each default changed and
   each flag removed (a removed `conchd` flag stops a server that still
   passes it, so say so in the upgrade notes). A release never turns an
   experimental feature on, and nothing switched off in a release relaxes
   the preconditions above. A desktop release build (`CONCH_RELEASE_VERSION`, #1596) checks the bundled
   `conch-voice --version` against the tag and fails on a mismatch, and
   `make check` fails while the voice version and the newest CHANGELOG release
   disagree (#2344): alpha.24's PR missed the bump until it was fixed by hand.
   A release build lists its own tag as a tested server by itself
   (`scripts/desktop-version.sh`, #1596). **After the upgrade, also add the
   new tag to `desktop/build/compat.json`,** the development builds' list, once
   the desktop app has been run against it. Unlisted, a development build
   refuses to sign in to that server with "server version not tested". The
   list sat at alpha.9 until alpha.18 because no step said so, and at alpha.21
   until #2344. `make check` now fails when a release older than the newest
   is missing (from alpha.18 on), so the next release PR cannot pass without
   it; it also refuses a tag that has no CHANGELOG release.
3. Tag: annotated, on the reviewed `main` commit —
   `git tag -a vX.Y.Z -m "..."` — pushed **by Nick**, or by the session only
   under his explicit, recorded authorization for this release.
4. Verify the `release.yml` run: `make check`, dogfood-check and
   p2-hardening-check re-ran green, binaries built for all three platforms,
   the `desktop-deb` job built the Linux desktop `.deb` (its first step,
   `scripts/desktop-release-guard.sh`, refuses unless the tag is the commit
   built, the tree is clean, the commit is on `main` or a protected
   `release/**` branch and `voice/Cargo.toml`'s version is the tag's),
   the `attest` job wrote `checksums.txt` and attested every file, and the
   release was created by `publish` (a draft, or for a pre-release tag a
   published pre-release). If any of the first three jobs fails, no release
   exists: fix on `main` and tag a new version, never move the tag. Never re-run a
   release (the run or a job of it): tag a new version. `attest` asserts the
   exact file set and `publish` verifies every attestation before it creates
   the release.
   If a tag never published, restamp its migrations by hand in `internal/server/store/migrations.lock` with the new tag in the next release PR.

   **One approval per release, Nick's: `android-sign`.** It is the only job
   in the `release` environment (#2348). About 15 minutes after the tag push,
   once the APK has built, it shows "Waiting for review". **Nick approves it
   with the API**, because the run page's **Review deployments** button has
   never registered an approval on this repository (alpha.25, alpha.26 and
   alpha.27, #2507; alpha.25 was lost to it). Hand him this command, with
   `<run>` and `<tag>` filled in, to paste with `!`:
   `gh api -X POST repos/njdaniel/conch/actions/runs/<run>/pending_deployments -F 'environment_ids[]=29196800270' -f state=approved -f comment='<tag> android-sign'`.
   It prints an array holding the approved deployment (`[{…"environment":
   "release"…}]`) when it works; an empty array, `[]`, means nothing was
   approved. Never run it yourself: the approval is his. Then confirm
   `gh api repos/njdaniel/conch/actions/runs/<run>/approvals` shows
   `approved njdaniel` and `android-sign` has started before saying it went
   through. That approval releases the whole build:
   `attest` needs `android-sign` and `publish` needs `attest`, so nothing is
   published until he approves. Nick chose not to gate `publish` separately
   (#2372, PR #2384 closed). Approve within 7 days: the artifacts are kept
   that long, and a later approval fails on a missing artifact, which means a
   new tag. Rejecting the job fails the run and creates no release.
5. Sanity-check the artifacts (download one, `--version`, run against a temp
   db), note the dogfood-check run in the release notes, hand the draft to
   Nick to publish (a pre-release is already published: check its notes and tester checklist).
6. Verify the desktop `.deb` the way a tester does, from a directory holding
   the release's files. For a tag such as `v0.1.0-alpha.28`, GitHub serves
   `conch-desktop_0.1.0.alpha.28_amd64.deb`. Run
   `sha256sum -c --ignore-missing checksums.txt` (the one `checksums.txt`
   covers every file). Confirm the command succeeds and prints the downloaded
   `.deb`'s `OK` line, for example `conch-desktop_0.1.0.alpha.28_amd64.deb: OK`.
   `--ignore-missing` can skip files and still exit successfully. Then run
   `gh attestation verify conch-desktop_*_amd64.deb
   --repo njdaniel/conch --signer-workflow
   njdaniel/conch/.github/workflows/release.yml --source-ref
   refs/tags/<tag>`. With the two pinning flags it checks that this
   repository's `release.yml`, run for that tag, signed the file; `--repo`
   alone accepts an attestation from any workflow on any ref. `dpkg-deb -I` shows the package's Version (the tag with the
   first `-` as `~`). The `.deb` is a **technical preview** until real-device
   acceptance is recorded (#1603), and the release notes say so. **A green
   CI or release run, a CI artifact, a checksum or an attestation says the
   package was built from this tag by this workflow; it does not say the app
   works, and it is not approval or real-device acceptance.** Only the
   acceptance record (#1603) is that.
7. Once the GitHub release is public, verify that `conchvoice.com` shows
   the tag and that the README and install guide download links resolve to
   published artifacts. Run `scripts/docs-check.sh --external` as an
   advisory link check and verify reported failures in a browser. Record
   the result on the release issue and correct stale public references.

## Hotfix releases (a fix on top of a deployed tag)

When the deployed release needs a fix and `main` has moved on with work that
must not ship yet, release the fix from a branch cut from the deployed tag
(design: `docs/design/release-engineering/00-design.md` §3.3, #2371).

1. **Fix on `main` first**, by the normal issue → PR → review → merge. The fix
   is never made only on the release branch.
2. **Cut `release/conchd/<version>` at the deployed tag, exactly**, for
   example
   `git push origin v0.1.0-alpha.25^{commit}:refs/heads/release/conchd/0.1.0-alpha.25`:
   the tag's commit and no extra commits. That push is the only direct push
   the branch ever gets; check that the new branch's head is the tag's
   commit. The branch must be **protected** (a branch protection rule on
   `release/**` that requires a pull request, Nick's setting): check with
   `gh api repos/njdaniel/conch/branches/release/conchd/0.1.0-alpha.25 --jq .protected`,
   which must print `true`. An unprotected branch's tag is refused.
3. **Every change arrives by PR**: cherry-pick on a branch from the release
   branch (`git cherry-pick -x <main commit>`), open a PR into
   `release/conchd/<version>`, have it reviewed, and **Nick merges it**. In the same PR, as for any release, add
   the CHANGELOG section and run `scripts/release-prep.sh v0.1.0-alpha.N.M`,
   so `voice/Cargo.toml` says the hotfix version.
   `desktop/build/compat.json` lists the base release (`v0.1.0-alpha.N`), and
   any earlier hotfix that has its own CHANGELOG section, as
   `scripts/release-version-check.sh` requires. Don't add the tag you are
   releasing: it hasn't shipped.
4. **Run CI by hand on the release branch before tagging** (#3388). A hotfix
   commit is not on `main`, so main's push run can't be its evidence. After
   the PR merges, run `gh workflow run ci.yml --ref release/conchd/<version>`.
   Then check that the run's `headSha` is the PR's merge commit, and wait
   until it is green. `release.yml`'s `evidence-gates` job accepts exactly one
   successful `workflow_dispatch` run of `ci.yml` on that branch, at the
   tagged commit, with the same eight required jobs as main. It waits up to
   30 minutes for that run to appear and finish, so start it first.
   alpha.33.2 never published for want of this step.
5. **Tag `v0.1.0-alpha.N.M`** (for example `v0.1.0-alpha.25.1`) on **the
   merge commit of that PR** (`gh pr view <n> --json mergeCommit`),
   annotated, pushed by Nick, as in step 3 of the procedure. `release.yml`
   runs `scripts/release-ancestry-guard.sh` in every job that builds or
   signs an artifact: the commit must be on `origin/main`, or the guard
   walks its first-parent chain down to the first commit on `origin/main`,
   and **every** commit on that walk must be the merge (or squash) commit of
   a merged PR whose base is the same `release/**` branch, which the API
   reports as protected. That is why the branch is cut at the deployed tag
   with nothing on top and every change arrives by PR: one commit pushed
   directly, even under a reviewed PR, refuses the tag. Protection alone is
   not enough: it says how the branch is guarded now, not how its commits
   got there. A chain longer than 50 commits, a commit with no PR, or an API
   error fails the release (fail-closed). A second hotfix of the same
   release goes on the same branch, by PR, and is tagged `.M+1`.
6. **The desktop app is built from the same tag.** The exact-tag gate still
   holds: a release build signs in only to the servers its manifest lists,
   by exact match (its own tag plus `desktop/build/compat-extra.json`;
   `scripts/desktop-build.sh`, `desktop/main/compat.ts`), so a
   `v0.1.0-alpha.25.1` server needs the `v0.1.0-alpha.25.1` desktop builds,
   which this same run makes. Testers on the alpha.25 desktop upgrade with
   the server.

After the release, the CHANGELOG entry on `main` gets the hotfix section too.
The documentation precondition and post-publication verification also apply
to hotfix candidates.

## Desktop release notes section

When the release ships the Linux desktop `.deb`, the CHANGELOG entry gets a
"Linux desktop app" section after the server notes. Fill it from recorded runs
only (the capability report and #1603's acceptance record); a row nobody has
run is "not tried", never "works". Link the user page,
`docs/desktop/linux.md`.

```markdown
### Linux desktop app
- **Verified on:** <distribution and version, desktop and compositor, session
  type, architecture, with the run that shows it (issue or record)>.
- **Experimental:** <what runs but has no recorded acceptance>.
- **Not supported:** <X11 screen share, ARM64, AppImage, Flatpak, RPM, and
  anything else that does not work>.
- **Not tried:** <rows with no run yet>.
- **Known issues:** <issue links>.
- Verify the download with `docs/desktop/linux.md` (checksums, then
  `gh attestation verify` for tag <tag>).
```

## Never

- Tag on a failing or stale dogfood-check or p2-hardening-check.
- Tag without recorded sign-off, or move/delete a pushed tag, or re-run a
  release: tag a new version.
- Tag a commit that is not on `main`, nor the merge commit of a PR into a
  protected `release/**` branch (the hotfix flow above): the guard refuses
  it, but that is only accident protection, since a tagged commit carries
  its own copy of the guard. Who may create a `v*` tag is a repository rule
  still to come (P1.8, #2373): the `v*` tag ruleset today blocks only
  updating and deleting a tag.
- Edit a published release's artifacts — regressions get a new patch release.
