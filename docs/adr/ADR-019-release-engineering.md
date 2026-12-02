# ADR-019: Release engineering: trunk and immutable tags, tested-head merging, one gate

- **Status:** Proposed. It is accepted when Nick merges the PR that adds it. Nick adopted the design's decisions as recommended on 2026-12-01, in session ("go with your recommendations, start phase 0"), recorded on [#2331](https://github.com/njdaniel/conch/issues/2331). He changed two of them later that day: a release takes one approval, on Android signing (Decision 6), and agents keep working under his GitHub account (Decision 5). This text is still his to accept.
- **Date:** 2026-12-01
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2375](https://github.com/njdaniel/conch/issues/2375) (P1.0), under [#2331](https://github.com/njdaniel/conch/issues/2331)
- **Design:** [docs/design/release-engineering/00-design.md](../design/release-engineering/00-design.md) and its inputs `01-branching.md` to `04-deploy-and-distribution.md` (draft PR [#2340](https://github.com/njdaniel/conch/pull/2340); name them by path until it merges). Section and decision numbers below refer to `00-design.md`.
- **Amends, if accepted:** [ADR-000](ADR-000-charter.md)'s **merge rule** ("green CI + Fable review required on everything; Nick additionally merges approval-path PRs himself"). The rule gains tested-head merging and a single gate; the approval-path clause is unchanged. The ownership table is unchanged: releases, tags, schema bumps and approval-path merges stay Nick's. Decisions 3 and 4 say how that is enforced.

## Context

Conch ships by one maintainer and a pool of agents, and every PR and merge is authored as `njdaniel`. The alpha.24 release day (2026-12-01) showed what that costs (design §2):

- **Green PRs broke each other.** #2294 was green at 07:31Z and merged at 14:40Z. #2295 then merged `main`, re-ran CI for 37 minutes and merged at 15:18Z. #2310 pulled that in and had to rewrite #2295's act-as tests; git saw no conflict. In the prior 14 days, PRs green on their own broke `main` three times (after #1969, #2091 and #2047). 26 PRs merged on 12-01, and 140 of the 601 merges since 11-01 needed an update from `main`.
- **CI is slow and flaky.** PR CI takes 19 minutes at p50 and 38 at p90. Across 785 runs, `check` fails its first attempt in 13.7% of PR runs and the ungated `web-e2e` in 12.5%; `web-e2e` caused 14 of 37 red `main` runs, and 24% of `main` runs had a red job. 7 of 19 flake issues are open. The personal merge script silently re-runs a failed job once, so flakes are absorbed, not fixed. 42 of 216 `main` runs were cancelled, so not every `main` commit is tested.
- **An outage stalled merges.** archive.ubuntu.com failed `desktop-deb` on `main` (#2325); runs at 13:44Z, 14:40Z and 14:43Z ended red or cancelled until a retry fix merged at 15:17Z.
- **Release prep was done by hand and missed things.** `[Unreleased]` was empty at tag time, so #2338 wrote the notes from scratch. It also left `voice/Cargo.toml` at `0.1.0-alpha.23`; a reviewer caught it, not a check. Migration slot 60 was taken by both #2295 and #2322.
- **Identity cannot enforce the rules.** All 30 most recent PRs were authored by `njdaniel`, because agents work under Nick's account. GitHub does not let an author approve their own PR, so required code-owner review would block every approval-path PR, and a tag limit cannot tell an agent from Nick. "Nick merges approval-path PRs and pushes tags" is process, not enforcement; Decision 5 keeps it that way.

None of this comes from having one permanent branch. A `develop` branch would have hit every item and added a promotion step (design §2).

## Decision

1. **Trunk plus immutable tags (design #1).** `main` is the only permanent branch. There is no `develop`. A deployed build is a tag, not a branch tip. A `release/**` branch exists only when a hotfix needs one (Decision 9). *Evidence:* the failures above are about testing and serialization, not branching. *Consequence:* PR bases, issue claims and `ops/issue-claim.sh` are unchanged. CHANGELOG branches become `changelog/<version>` from alpha.25.

2. **Test the merged head before it lands (design #2).** Branch protection sets `strict: true` (require up to date). `ops/merge-queue.sh`, reviewed and kept in the repo, merges with `--match-head-commit` and never re-runs a failed job. GitHub's native merge queue is deferred: it appears to need an organisation-owned repository, this one is user-owned, and a transfer would change the Go module path, the attestation `--repo` and `--signer-workflow` pins and the release URLs shipped clients use. That was not confirmed in Settings; treat it as likely. *Evidence:* the #2294/#2295/#2310 sequence and the three red-`main` breaks. *Consequence:* at about 3 merges an hour (p50) serial merging covers 15 a day; a 26-merge day would take about 9 hours. If queue wait becomes the bottleneck, revisit the organisation question, and do so before any client compiles in the release URL (design phase 4). Where two approval-path PRs touch the same tables, Nick names the order and each is re-tested on the one before.

3. **One gate covers every PR job (design #5).** A single aggregate `gate` check requires every PR job, including `web-e2e`, `desktop-smoke` and `desktop-voice-check`. `dogfood-check` always runs on approval-path PRs. Path filtering may shorten the PR loop, but the tested-head run always uses the full matrix. *Evidence:* `web-e2e` is outside the gate and caused 14 of the 37 red `main` runs. *Consequence:* the gate gets slower and stricter, and a red job anywhere blocks merging. Requiring the process checks waits for Decision 4's quarantine list to exist.

4. **Flake quarantine policy, with a 14-day release block (design #6).**
   - A re-run that passes means a `Flake:` issue is filed that day.
   - A second sighting puts the test on a checked-in quarantine list, which runs nightly and is reported weekly with first-attempt failure rates.
   - A test quarantined for more than 14 days blocks the next release unless Nick waives it, in writing, on the release issue.
   - There are no automatic re-runs anywhere.

   *Evidence:* 13.7% and 12.5% first-attempt failure rates, four new flakes on release day (#2328, #2330, #2311, #2309), and a merge script that hides them. *Consequence:* a flaky test costs a visible issue and then a release deadline, not silent retries. The waiver is Tier-H and is Nick's alone.

5. **Agents keep working under Nick's GitHub account (design #3, #4, not adopted).** The design proposed a GitHub App identity for agents, so that CODEOWNERS, required review and a Nick-only tag rule could be enforced. Nick declined it on 2026-12-01 ("im fine with you using my account"). The rules stay process rules: **each approval-path merge is Nick's, either pressed by him or explicitly authorized by him for that PR or batch, and each release tag is pushed by Nick or under his explicit, recorded authorization for that release.** They are backed by the tag ruleset (Decision 6), the permission classifier and the reviewers. *Evidence:* 30 of 30 recent PRs authored by `njdaniel`. *Consequence:* no new identity or credentials to manage. GitHub cannot tell an agent's action from Nick's, so a breach of these rules is caught by review and the audit trail, not refused by GitHub. Revisit if more people or agents need distinct permissions.

6. **Immutable release tags, and a `release` environment (design #7).** A ruleset on `v*` and `*/v*` allows creation only: no update, no delete. It is already active (phase 0, P0.1). A `release` environment, with Nick as its required reviewer and only `v*` tags admitted, holds the Android signing key. `android-sign` is the only job in it, so no PR, agent or `main`-push job sees that secret. A release takes **one approval**, Nick's, on `android-sign`. That approval releases the whole build, because `attest` needs `android-sign` and `publish` needs `attest`. Nick chose not to gate `publish` separately (#2372, PR #2384 closed). The release ancestry guard accepts commits on `main` or on a protected `release/**` branch. *Consequence:* a published tag cannot be moved to fix a mistake; the fix is a new tag. Under Decision 5 the environment's reviewer, Nick's account, is also the agents' account. The approval therefore limits when the signing key is used, not who may release.

7. **Named migrations plus a lock (design #8).** Migrations get names, and a generated `migrations.lock` records the order. The claim script is untouched, and tested-head merging fixes the final number. The single-integer `user_version` stays, so the downgrade refusal still works. A CI check rejects duplicate numbers. *Evidence:* the slot-60 collision between #2295 and #2322. *Consequence:* slot reservations are not adopted. A PR that touches store migration steps is labeled `approval-path` if it touches approval tables.

8. **CHANGELOG fragments assembled by script.** Each PR adds a fragment; `scripts/release-prep.sh <tag>` assembles the CHANGELOG, sets the voice version in `voice/Cargo.toml` and its lock, and CI checks that the voice version matches the CHANGELOG head and `compat.json`. *Evidence:* the empty `[Unreleased]` and the missed voice bump on 12-01. *Consequence:* a reviewer no longer has to catch the version by eye; a PR without a fragment is a visible gap.

9. **Hotfix branches and tags (design #11).** Fix on `main` first. Cut `release/conchd/<version>` from the deployed tag, open a cherry-pick PR into it (Nick merges), and Nick tags `v<version>.<M>`, for example `v0.1.0-alpha.23.1`. It is valid SemVer and sorts before alpha.24. Until negotiated admission ships (#2147 step 3b), a server hotfix also needs a desktop built from the same tag, because the desktop gate pins exact tags. *Consequence:* the alternative, always rolling forward, stays available when a fix cannot wait for a cherry-pick.

### What this does not change

No `develop` branch, no history rewrite, no organisation transfer unless Nick chooses one, and no ruleset or CI change before the slice that makes it. Existing claims and PRs merge under today's rules; alpha.24 shipped under the old procedure. Versioning follows #2147's audit order unchanged. Environments, promotion, channels and the update trust root are out of scope here and get their own ADR before phase 2 closes (design §7). The non-goals in ADR-000 and the README are untouched.

## Phase 1 slices

Each is one issue, one branch and one PR. Slices that touch `ci.yml` are serialized. [AP] means approval-path handling (Nick merges or authorizes the merge); [sec] means a `security-reviewer` pass. Status as of 2026-12-01.

| Order | Issue | Slice | Status |
| --- | --- | --- | --- |
| 0 | [#2375](https://github.com/njdaniel/conch/issues/2375) | P1.0: this ADR | this PR |
| 1 | [#2367](https://github.com/njdaniel/conch/issues/2367) | P1.1: quarantine list, nightly quarantined run, weekly first-attempt report | merged, #2380 |
| 2 | [#2368](https://github.com/njdaniel/conch/issues/2368) | P1.2 [AP][sec]: `ops/merge-queue.sh` with no re-run, then `strict: true` | waits on this ADR |
| 3 | [#2369](https://github.com/njdaniel/conch/issues/2369) | P1.3: `gate` needs every job; `main` ruleset requires the process checks | waits on this ADR |
| 4 | [#2370](https://github.com/njdaniel/conch/issues/2370) | P1.4: named migrations and `migrations.lock` | waits on this ADR and P1.2 |
| 5 | [#2376](https://github.com/njdaniel/conch/issues/2376) | P1.5: CHANGELOG fragments assembled by `release-prep` | merged, #2383 |
| 6 | [#2371](https://github.com/njdaniel/conch/issues/2371) | P1.6 [sec]: release guard accepts protected `release/**` | merged, #2378 |
| 7 | [#2372](https://github.com/njdaniel/conch/issues/2372) | P1.7 [Nick]: the release approval | done: one approval, on `android-sign` (#2389) |
| 8 | [#2373](https://github.com/njdaniel/conch/issues/2373) | P1.8: agent GitHub App identity | not adopted (Decision 5) |
| 9 | [#2374](https://github.com/njdaniel/conch/issues/2374) | P1.9: #2147 step 1, the compatibility matrix (evidence only) | merged, #2382 |

The order follows the design's dependency graph: P1.1 before P1.2 and P1.3, P1.2 before P1.4, P0.6 before P1.5, #2375's text says "#2367 through #2374"; P1.5 is #2376, filed later, so the range is incomplete. P1.5 and P1.9 have no ordering dependency on the others and may run in parallel with them.

## Consequences

- **Merging gets slower and more honest.** Each merge waits for CI on the combined head. In return, a combined-head break is caught before `main`, and the silent re-run is gone.
- **Flakes become a cost someone sees.** Quarantine lists and a release block make a flaky test a tracked liability.
- **"Nick merges approval-path PRs and tags releases" stays a process rule (Decision 5).** It is Nick's own merge or his explicit authorization. The tag ruleset stops tags being moved or deleted; it does not stop an agent creating one.
- **New moving parts to maintain:** `ops/merge-queue.sh`, the quarantine list, `migrations.lock`, the fragments directory.
- **Open risk:** the organisation question. If a native queue is wanted later, the transfer has costs listed in Decision 2 and should come before clients compile in the release URL.
- **Security review** precedes the merges of P1.2 and P1.6, and every change to `release.yml`.
- **ADR-000's merge rule** is read, after acceptance, as: green gate on the tested head, plus review on everything; Nick additionally merges approval-path PRs, or explicitly authorizes their merge, and release tags are his. A header note on ADR-000 pointing here is added in the PR that accepts this ADR, as ADR-017 does.
