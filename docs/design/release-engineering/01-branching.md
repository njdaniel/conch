# R1: Branching, integration and agent merge strategy

Issue #2332, part of epic #2331. **Planning only.** Nothing here has been applied: no branch, ruleset or workflow has changed. Evidence was gathered on 2026-12-01 at about 15:35 UTC.

## 1. Current state

- **Branches.** There are 1,173 remote branches: 988 `issue-*` and 127 `agent-claims/*`. 1,013 are already merged into `main`, because `delete_branch_on_merge` is off.
- **`issue-720/principal` is dead.** Its PR #828 merged, its one unique commit is patch-equivalent in `main` (`git cherry`), it is 2,646 commits behind and it was last touched on 2026-10-25. The primary checkout still sits on it. No integration branch is in use.
- **`release/*` holds only CHANGELOG PR branches** (alpha.17 to alpha.19, and #2338's). None has ever been a stabilization branch.
- **Stacked PRs are rare.** 4 of the last 1,000 PRs had a base other than `main`: #2319 (on #2310's branch), #1860, #1858 and #218.
- **`main` protection** (`gh api .../branches/main/protection`):
  - one required check, `check`;
  - `strict: false`, so a PR need not be up to date with `main`;
  - 0 required approvals;
  - admins enforced, and force pushes and deletion blocked.
- **Rulesets: none** (`gh api .../rulesets` returns `[]`). The "Never" list in `.claude/skills/release/SKILL.md` calls a `v*` tag ruleset "the real control", but no such ruleset exists.
- **Settings.** Auto-merge is off. The owner is a **User** account, not an organization.
- **CI** (`.github/workflows/` on `origin/main`):
  - `ci.yml` runs on pull requests, pushes to `main` and `workflow_dispatch`, with impact-aware `changes` and a `check` aggregator.
  - `release.yml` runs on `v*` tags, and `e2e-heavy.yml` runs nightly.
  - `process-checks.yml` (issue reference, approval-path label) runs but is not required.
  - No workflow has a `merge_group` trigger.
- **Serialization is a personal script** outside the repo: `~/.claude/conch-helpers/mergequeue.sh` updates each PR from `main`, waits for CI and merges the tested head.
- **Claims.** `ops/issue-claim.sh` takes a compare-and-swap lease on `agent-claims/issue-N`, a commit made on `origin/main` (line 167).
- **Release guard.** `scripts/desktop-release-guard.sh:70` refuses a tag that is not on `origin/main`.
- **Merge rules.** Green CI plus review on everything, and Nick merges approval-path PRs himself. One issue = one branch = one PR = one session (`CLAUDE.md` rules 3 and 5; `docs/adr/ADR-000-charter.md` D14).
- **Load:**
  - 26 PRs merged on 2026-12-01, and 21 to 27 a day on 11-19 to 11-24;
  - 140 of the 601 PR merges since 11-01 needed a "Merge branch 'main'" update;
  - 12 tags in 24 days;
  - a PR's CI takes 21 to 53 minutes.
- **One GitHub identity.** Agents and Nick merge as the same user (`mergedBy` is `njdaniel` on #2294 and #2295). GitHub cannot tell them apart, so "only Nick merges approval-path" is enforced by process and Claude Code's permission classifier, not by GitHub.

## 2. What release day showed

- **Serial approval-path merges.**
  - #2294 was green at 07:31Z and merged at 14:40Z.
  - #2295 then merged `main` in, re-ran CI for 37 minutes and merged at 15:18Z.
  - #2310 and #2313 merged `main` in at about 15:30Z (`041b03c2`, `deefff64`) and are re-running CI as this is written.
- **Semantic conflicts that Git could not see.** `041b03c2` had to rewrite #2295's act-as tests for #2310's in-transaction rule, and reconcile the handler guards. Only tests on the combined head could catch this.
- **An infrastructure outage.** archive.ubuntu.com failed `desktop-deb` on `main` at `bf9d58ff` (#2325, filed 13:35Z). The main runs at 13:44Z, 14:40Z and 14:43Z ended red or cancelled. The retry fix merged at 15:17Z.
- **A CHANGELOG written at tag time.** `[Unreleased]` is empty, so #2338 wrote alpha.24's notes from scratch.
- **A migration slot collision.** #2295 and #2322 both took slot 60. #2319 carries an empty placeholder for slot 60 and has to merge after #2295, then rebase.
- **Hotfixes have always rolled forward.** `main` has 39 PRs (181 commits) that the deployed `v0.1.0-alpha.23` does not have. alpha.21 shipped the same day as alpha.20 and carried about 10 unrelated PRs.

None of these comes from having one permanent branch. A `develop` branch would have hit every one, then added a promotion step.

## 3. Options compared

- **A: main plus develop.** A permanent `main` (release-ready) and `develop` (integration). Issue branches come off `develop`, `release/*` branches stabilize, and `hotfix/*` starts from the deployed tag.
- **B: trunk-based.** `main` is the only permanent branch. Branches are short-lived, tags are immutable, release branches are cut from a tag only when needed, and merges are serialized on the tested head.

| Criterion | A: main + develop | B: trunk + tags |
|---|---|---|
| About 8 concurrent agents | The same churn on `develop`, plus each promotion is tested again. | Churn happens once; a queue can batch it. |
| Independently versioned components | With 6 components on their own schedules, "release-ready" for which one? A promotion drags everything along or is done per component. | Each component is tagged from `main` in its own namespace (R2). |
| Approval-path PRs, merged only by Nick | Nick merges twice: into `develop`, and again in each promotion that carries approval-path code. | Nick merges once, plus a cherry-pick PR for a hotfix. |
| Promoting reviewed work without unrelated changes | Not solved: promoting all of `develop` drags work along, and a selective promotion is a cherry-pick, i.e. a release branch. | Cherry-pick (`-x`) onto a release branch cut from the tag. Unfinished features ship off by default. |
| Hotfix to a deployed alpha | A `hotfix/*` branch goes to `main`, then is back-merged into `develop`. | The fix lands on `main`, is cherry-picked to `release/…` and gets a new tag. |
| Cost of keeping branches in step | Ongoing back-merges, double CI, and changes to:<br>• `issue-claim.sh:167`<br>• the release guard<br>• `ci.yml`<br>• the merge script<br>• `docs/design/agent-dispatch.md`<br>• every worker brief<br>• 12 open PRs | None. A release branch lives for days. |
| Red integration branch | Blocks all agents and `main`. | Revert on `main`; tags are unaffected. |

A's one real advantage is an always-releasable branch. Immutable tags already give that: a deployed build is a tag, not a branch tip.

## 4. Recommendation: B

1. **`main` stays the only permanent branch.** PR bases and the claim base don't change.
2. **Test the merged head before it reaches `main`.**
   - **Now:** turn on `strict` (require up to date), and move the merge script into the repo as a reviewed `ops/merge-queue.sh` with no session paths.
   - **Later:** if Nick moves the repo to an organization, use GitHub's merge queue and add a `merge_group` trigger to `ci.yml`. GitHub offers merge queues only on organization-owned repositories; confirm this before deciding.
3. **Make tags immutable** with a ruleset on `v*` and on future component tags.
4. **Cut release branches only when needed.** `release/<component>/<version>` comes from a tag, for a hotfix or stabilization. CHANGELOG branches move to `changelog/<version>`.
5. **Fix the problems that are not about branching** (R3 owns the mechanics):
   - CHANGELOG fragments in each PR;
   - migration slots reserved in the claim, plus a check that a PR's slot is `main`'s highest + 1;
   - CI retries on network steps (#2325, #2281);
   - approval-path PRs that touch the same tables merge in an order Nick names, each re-tested on the one before.

## 5. Branch and CI protection matrix

| Ref | Who creates it | How it changes | Required | Force push or delete | CI |
|---|---|---|---|---|---|
| `main` | n/a | PR only | `check`, `issue-reference`, `approval-path-label` and `dogfood-check` (a skip counts as a pass). Up to date, or through the queue. Nick merges approval-path PRs. | Blocked | PR, push and `merge_group` runs; `e2e-heavy` nightly |
| `release/<component>/<version>` | Principal or Nick, from a tag | PR only (cherry-picks) | The same checks. Nick merges. | Blocked | Extend the push trigger to `release/**` (R3) |
| `issue-N/<worker>` | Worker, after its claim | Push | None | Allowed. Deleted on merge. | PR runs |
| `changelog/<version>` | Principal | Push | None | Allowed. Deleted on merge. | PR runs |
| `agent-claims/issue-N` | `ops/issue-claim.sh` | Compare-and-swap | None | Never touched by cleanup | None |
| `v*`, `<component>/v*` tags | Nick or a recorded authority | Never | Ruleset: create only | Blocked | `release.yml` |

Before the first hotfix tag, the release guard has to accept commits on `release/**` as well as on `main` (R3).

## 6. Flows

- **Normal work.** Claim, branch from `main`, PR into `main`, review (and security review where it applies), merge through the up-to-date rule or the queue, claim `complete`. The branch is deleted automatically.
- **Approval-path.** The same, plus the label, `dogfood-check` and the end-to-end test. Nick merges or queues it; that is his sign-off. Several at once: Nick names the order, each re-tested on the one before.
- **Release.** Follow `.claude/skills/release/SKILL.md`. The CHANGELOG is assembled from fragments, and Nick tags a `main` commit. No branch is needed.
- **Hotfix to the deployed alpha:**
  1. Fix on `main` first.
  2. Cut `release/conchd/0.1.0-alpha.23` from the tag.
  3. Open a cherry-pick PR into it. Nick merges it.
  4. Nick tags `v0.1.0-alpha.23.1`. This is valid SemVer and sorts before alpha.24.
  5. A fix that applies only to the old line gets a forward-port issue at the same time.
- **Red `main`.** Revert first, then fix. An outage is waited out or retried, never answered by weakening the required checks (`enforce_admins` stays on).

## 7. Transition plan

No step changes a PR base, rewrites history or triggers a deployment, and each can be undone.

1. **Tag ruleset** on `v*`, create only.
2. **Merge #2338 as it is.** From alpha.25 on, CHANGELOG branches use `changelog/<version>`.
3. **Clean up branches:**
   1. Move the primary checkout off `issue-720/principal`.
   2. Check that `make agent-claim-test` and claim `complete` work when a merged branch has been deleted.
   3. Turn on `delete_branch_on_merge`. GitHub then retargets stacked PRs such as #2319 to `main`.
   4. Delete the 1,013 merged branches once, in batches, from `git branch -r --merged origin/main`. **Exclude `agent-claims/*`**, which are built on `main` and so look merged, and any branch with an open PR.
4. **Claims carry on as they are.** Their base and receipts don't change, so no active claim is invalidated, including #2147's.
5. **Stacks.** #2319 keeps its documented order (after #2295 and #2310). Stacks are at most two deep and never built on a shared integration branch.
6. **Required checks.** Add `issue-reference`, `approval-path-label` and `dogfood-check` as a `main` ruleset beside the classic protection. Drop the classic protection after one merge under the ruleset.
7. **Serialization.** Turn on `strict` and land `ops/merge-queue.sh` by PR. If the repo moves to an organization, land `merge_group` in `ci.yml` first, then enable the queue.
8. **The first release branch** is cut only when it's needed, and only after the guard change.

## 8. Decisions for Nick

1. **Adopt B** and decline a permanent `develop`.
2. **Serialization:** `strict` plus an in-repo script now, or move the repo to a free organization for a native merge queue. Moving costs:
   - the `github.com/njdaniel/conch` module path;
   - the attestation `--repo` and `--signer-workflow` pins in `docs/desktop/linux.md` and the release skill;
   - the release URLs that shipped clients use.
3. **Create the `v*` tag ruleset.** The release skill already assumes it exists.
4. **A separate GitHub identity for agents** (a bot or an App), so GitHub can enforce reviews and "only Nick merges approval-path", or keep enforcement by process.
5. **Hotfix policy:** the `-alpha.N.M` spelling, and hotfixes for the deployed alpha line only.
6. **Branch cleanup:** turn on auto-delete, run the one-time cleanup, and retire `issue-720/principal`.
