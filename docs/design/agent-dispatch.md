# Agent dispatch

Status: adopted · Owner: Fable (Principal Engineer) · Operational procedure: `.claude/skills/dispatch/`

How issue work gets assigned to workers, briefed, isolated, and reviewed. P0
was delivered by a mix of workers under ad-hoc dispatch; it worked because the
dispatcher improvised the same safeguards every time. This document makes the
safeguards procedure instead of memory. The session evidence behind each rule
is in [the P0 spike report](../reports/p0-spike-report.md) ("Pain points").

## Roles

- **Dispatcher** — the principal session (Fable). Picks the worker, writes the
  brief, owns the review gate, commits, pushes, and opens the PR. The review
  gate is never delegated.
- **Worker** — executes exactly one issue against a written brief. Code
  workers do not commit, push, or use `gh`. (Exception: a Claude worker whose
  task *is* GitHub mechanics, e.g. the issue #8 probe PRs.)
- **Reviewer of record** — the dispatcher, at principal-engineer standard.
  Nick reviews and merges per ADR-000 — always personally for approval-path
  PRs and schema version bumps.

## Worker registry

| Worker | Runtime | Best at | Hard limits | Cost |
|---|---|---|---|---|
| principal session | this session | judgment calls, verdicts, approval-path, cross-cutting work, all review | attention is the scarce resource | high |
| technical-planner | Claude agent, opus | issue grooming, acceptance criteria, tests, dependencies, proposed parallel groups, and the GitHub Projects board | uses issue-writer; board writes only when delegated and never deletes; needs the `project` token scope; no architecture approval, implementation or dispatch authority | medium |
| protocol-designer | Claude agent, **fable** | wire shapes, MCP tool definitions, schema freezes (#9) | output requires Nick's D8 sign-off | high |
| **codex** | `codex exec --full-auto` | mechanical implementation against a crisp spec (#5, #6) | no network, **no loopback sockets** — cannot run socket tests, `gh`, or e2e, so its "tests pass" excludes them; full-auto requires the user's explicit authorization each session; wire-level judgment errors observed in both P0 dispatches | medium |
| server-engineer / cli-engineer | Claude agent, sonnet | scoped implementation inside their directory | narrower context than the principal | medium |
| general Claude worker | Claude agent, opus or sonnet | GitHub mechanics, probes, multi-step ops that need `gh` (#8) | — | medium |
| explorer / Explore | Claude agent, read-only | triage, locating code | read-only | low |
| docs-agent | Claude agent, sonnet | README, changelog, ADR drafts | ADRs still need Nick | low |
| external automation (Jules, codex cloud) | cloud, launched by Nick | parallel throughput on crisp, disjoint issues | no brief, no isolation guarantee — output enters as a PR and must pass the full review gate (`gate:reviewed` label) before merge; never shares a branch with an active dispatcher (P1: #60 clobbered three times) | medium |

## Decision table

| The issue is… | Dispatch to |
|---|---|
| rough ideas or issues that need scope, acceptance criteria, tests or dependency refinement, or the project board brought in step with the backlog | technical-planner, using issue-writer; principal resolves design decisions |
| a wire shape, schema version, or MCP tool definition | protocol-designer (fable) |
| implementation with crisp acceptance criteria and no open design questions | codex |
| implementation with design ambiguity | server-/cli-engineer; principal if cross-cutting |
| GitHub or process mechanics | general Claude worker |
| approval-path code, a kill-criterion verdict, a release call | principal session — never delegated |
| documentation only | docs-agent |
| auth, capability enforcement, or otherwise security-sensitive | server-engineer or principal — never codex full-auto; review gate adds a security-reviewer pass |
| a security design, ADR or threat model, before implementation | security-architect (fable) review; Nick signs off on ADRs |
| a deep audit of a subsystem | security-auditor (fable) |
| the release security gate | security-auditor, started with `model: opus` (Opus 5.6; Nick, 2026-12-26) |

Parallel dispatch is allowed only when file areas are disjoint (e.g. #6 in
`internal/cli` alongside #8 in `pkg/schema/testdata` probes). One worker per
file area at a time.

## Backlog refinement handoff

The [technical-planner](../../.claude/agents/technical-planner.md) prepares issues
under the principal's direction using the existing issue-writer skill. It normally
returns drafts; explicit delegation may include creating or refining issues via
`gh` and updating the GitHub Projects board (adding items, setting fields such as
Status, archiving closed items; never deleting). It does not grant implementation readiness, apply runner approval labels,
launch workers, or accept architectural decisions. The principal checks its
proposed sequence and parallel groups before dispatching implementation.

## The brief

Before writing/launching an implementation brief, follow [Issue claims](#issue-claims).
Include the successful claim's session, receipt and reserved files in the Task
and Scope sections. The dispatcher owns the claim on behalf of restricted workers.

Every dispatch gets a written brief (scratchpad file, not committed) with
exactly these sections — the template that worked for #5, #6, and #9:

1. **Task** — issue number and one-line goal; "read CLAUDE.md first".
2. **Scope** — the files/packages the worker may touch.
3. **Explicitly out of scope** — always including "no new go.mod dependencies
   (depgate fails the build)" and, for code workers, "do not commit, push, or
   use gh".
4. **Required tests** — from the issue, adjusted for the worker's sandbox:
   tell codex which tests it *cannot* run so it reports the gap instead of
   faking it.
5. **Verify before finishing** — `make check` (with the golangci-lint PATH
   note for local runs).
6. **Conventions** — concrete existing files to imitate.

## Isolation

- Claude agents run in git worktrees (`isolation: worktree`), always.
- Codex runs in the main working tree on a branch the dispatcher creates
  *before* launching it (`issue-N/codex`). The dispatcher does not touch the
  tree while codex runs.
- Branch naming `issue-N/<worker>` keeps authorship visible in history.

## Issue claims

Every implementation session, whether manual, unattended or external, must have
one dispatcher-owned claim before work starts. Read the live issue's comments,
labels, linked PRs and Project status first. If someone is already working it,
contact the dispatcher for a handoff; do not remove their claim. Also check
other active claims for overlapping files: the issue lock does not reserve all
the files of a different issue. One worker per file area still applies.

From the checkout, using a session name unique to this dispatch:

```sh
bash ops/issue-claim.sh claim 123 --agent 'codex-session-20261026-01' \
  --branch issue-123/codex --files 'internal/cli/example.go; internal/cli/example_test.go'
```

The helper checks for closed, blocked or busy issues and existing PRs, then
creates `refs/heads/agent-claims/issue-123` on origin using an explicit empty
Git lease (create only if absent). Separate clones cannot both obtain it.
Its commit has the unchanged origin/main tree and a unique claim record, not
implementation changes. It records agent/session, branch, UTC start and files
in an issue comment, applies `agent/in-progress`, discovers the Project's
Status field and options, and sets and reads back In progress. Only a success
return permits launch. This is cooperative coordination, not an authorization
boundary against someone deliberately bypassing the procedure.

`gh` needs existing repository write and Project access. The default is
`njdaniel` Project 14; `CONCH_PROJECT_OWNER` and `CONCH_PROJECT_NUMBER` select
another existing project. The helper never creates fields, expands permissions,
applies `agent/todo`, changes `agent/ready`, merges, or releases software. Both
Kanban views of the same project see its updated Status. A separate project
is not automatically synchronized.

The unattended runner calls this helper before launching its session. A
network-restricted worker receives the existing receipt in its brief; its
dispatcher performs all GitHub and claim operations. Other contributors without
write access ask the maintainer to claim for them. Comments/labels alone are
not an atomic claim, and the runner's local `flock` does not span machines.

Lifecycle commands, from the same clone and with the recorded session:

```sh
bash ops/issue-claim.sh status 123
bash ops/issue-claim.sh resume 123 --agent 'codex-session-20261026-01'
bash ops/issue-claim.sh review 123 --agent 'codex-session-20261026-01'
bash ops/issue-claim.sh complete 123 --agent 'codex-session-20261026-01'
bash ops/issue-claim.sh release 123 --agent 'codex-session-20261026-01' \
  --reason 'Worker stopped; scope needs refinement'
```

- `status` shows the live issue/comments, remote reservation and local receipt.
- `resume` reconciles a partially published claim after access/API problems;
  it does not start a model or take over another session.
- `review` requires one open PR on the recorded branch, records its link, and
  moves to Review. The reservation and busy label remain through review.
- `complete` requires a merged PR on that branch, moves to Ready to test and
  removes the busy label/reservation. When a fix went to main in a group PR
  instead, finish its claim by adding `--pr NUMBER` to `complete`. The named PR
  must be merged into the repository's default branch and close the issue in
  this repository; the issue must be closed too. It does not close acceptance
  issues or mark Done: deployed acceptance evidence is still required. With
  `--remove-worktree` it then removes the branch's worktree through
  `ops/worktree-gc.sh` (below), which keeps and reports one that is not safe
  to remove.
- `release` requires an explicit reason, no linked/open PR, and that the worker
  has stopped. It returns to Backlog, clears the busy label and removes only
  the matching remote reservation. Working files and branches are preserved.

There is no timeout-based stealing. If visibility updates fail after reservation,
the helper exits nonzero and leaves its receipt and remote claim for repair;
no implementation may start. Repair the named error and resume. A crashed or
timed-out runner retains its claim and worktree until the dispatcher inspects
the session and explicitly resumes or releases it. Never launch a duplicate
because an old comment looks stale.

Finished worktrees are deleted: each holds a `voice/target` of 10–34 GB plus
`node_modules`, and 298 of them once filled 1.4 TB (issue #2355).
`bash ops/worktree-gc.sh` lists every worktree with its PR state, modified
tracked files, commits ahead of its remote, whether a process is inside, and a
verdict; `--apply` removes the removable ones (copying untracked `*.md` and
`*.patch` notes to `--save-dir` first) and reports the space freed. A worktree
is removable only when its PR is merged or closed or its HEAD is in
`origin/main`, it has no modified tracked file and nothing unpushed, no
process has its cwd inside, its untracked files are scratch only (`.tmp/`,
`*.log`, `*REVIEW*`, `*.patch`, `.gocache/`, `node_modules/.vite/`), no local
claim receipt names its branch, and it was not checked out or committed to in
the last hour (`--min-age`). A detached checkout, often a hand-made dev or
release setup, also needs a week (`--detached-min-age`) without a checkout,
commit or changed file outside build directories. The main checkout, locked
worktrees, `agent-claims/*`, open-PR branches, branches whose PR state gh
could not report, and detached checkouts not in `origin/main` are never
touched. Nor is a worktree whose path `.claude/settings.json` or
`.claude/settings.local.json` names (the production deploy checkout), or one
with a `.worktree-keep` file at its root: put the reason in it, and the dry
run shows it. The file is ignored by Git.

Receipts live under the checkout's Git common directory, in
`conch-claims/issue-N.json`, shared by that clone's linked worktrees. A failed
competing push can leave a local receipt which does not own the remote ref;
`status` identifies it, and owner checks refuse transitions. After verifying
the remote belongs to someone else, discard only that losing local receipt.
If the owner clone/receipt was lost, stop: the dispatcher must confirm the old
session is stopped, inspect the remote claim commit, and reconcile the issue,
Project and reservation using the exact inspected SHA as the deletion lease.
Never blindly delete or force-update a claim ref.

## The review gate

Mandatory, dispatcher-owned. No worker output reaches a commit without all of:

1. **Full local test run.** Worker sandboxes lie by omission: codex cannot
   open sockets, so every socket-dependent test arrives unverified even when
   its summary says tests pass. `make check` plus `go test -race ./...`
   locally, every time.
2. **Line-by-line diff review.** Wire-level judgment is where workers fail —
   P0 review caught local-timezone timestamps and a wrong status code (#5) and
   an unclean interrupt exit (#6). Read everything.
3. **End-to-end verification against real binaries.** Drive the flow the issue
   ships (curl, conch, a WS client) — not only the test suite.
4. **Bot-commit check before any push.** Fetch the PR branch and diff any
   commits that appeared since your last fetch: Copilot autofix/swe-agent push
   unreviewed commits (P0 saw four; two defective, one a genuinely correct
   RFC 6455 fix — so *read* them, don't just revert them). Push only with
   `--force-with-lease` pinned to the head you inspected.
5. **Attribution.** Commit trailer `Co-Authored-By: Claude Fable 5
   <noreply@anthropic.com>`; the PR body carries an Attribution section naming
   the worker, its version, what was unverified at handoff, and what the
   reviewer amended.

## Escalation

A worker that struggles is escalated by rule, not by whether the dispatcher
happens to notice. Until #678 this was habit: the principal resumed workers
with corrections, finished the hard part itself (#609's trusted-proxy refusal,
#619's narrowed exception, #665's follow-up), or redispatched — and a fresh
session after a restart had no way to know the habit existed.

**The worker ladder**, cheapest first: Sonnet → Opus → Opus at max effort.
Wire-shape, protocol and design work goes to Fable (protocol-designer)
instead. The principal session sits above the ladder.

| Trigger | What happens |
|---|---|
| A worker fails the review gate twice on the same issue, or reports it is stuck | Resume it once with the failure notes. If it fails again, redispatch one step up the ladder with the original brief plus what failed (the gate's findings, not a summary of them). |
| A worker runs past 2× the estimated time in the issue's Dispatch block | The principal reads its transcript, then either guides it (resume with a correction) or redispatches one step up. |
| The same test fails for two different workers | Stop dispatching on that area. The principal investigates: two workers failing one test is a real bug, a flake or the environment, not the worker. Receipt for the diagnosis: wave 2's Rust tests timed out for several workers under load, and the base failed them too (#654's acceptance record). |
| A security review's must-fix, or a design question the issue didn't settle | The principal handles it. It is never sent back down to a lower tier, because a worker without the context is how it arose. Receipt: #656's security review caught a fail-open that the principal's own brief had asked for; the principal corrected the brief's rule, and the worker implemented it. #665's security follow-up was written by the principal. |

**Hard stops don't move.** Escalation goes up the ladder, never around the
dispatch hard stops: approval-path code, kill-criterion verdicts and release
calls stay with the principal and are never delegated; Tier-H decisions
(ADR-000) stay with Nick; security-sensitive work never goes to codex
full-auto. A struggling worker on any of these is a reason for the principal
to take the work back, not to find another worker for it.

**Recording.** Each escalation goes in the PR's Attribution section: who did
what, at which model and effort, and why it was escalated (which trigger,
with the failure in one line). A reader of the PR can then see how much of it
the first worker wrote.

**Cost.** An escalated rerun is charged to the issue it was for, not
absorbed elsewhere. If escalation at least doubles the issue's cost, update
the estimate in its Dispatch block and say why, so later estimates for
similar issues start from the real number.

## Unattended runner

`ops/conch-agent.sh` (systemd timer, 3×/day) is a separate, headless path that
dispatches issues without a dispatcher session. Two tags control approval and
readiness; the shared claim adds the busy state:

| Label | Managed by | Meaning |
|---|---|---|
| `agent/todo` | human | approved / needs doing — phase scoping happens by labeling just the current phase's issues |
| `agent/ready` | auto (`sync`) | not labeled `blocked` and nothing in its `## Blocked by` is still open — ready to work *now* |
| `agent/in-progress` | claim helper / dispatcher | reserved by an agent; skip even when otherwise ready |

The runner is **opt-in**: it picks from `agent/todo` ∩ unblocked (it recomputes
blocked-ness live; the `agent/ready` label is a materialized view of that same
computation, refreshed at the start of every run and via `conch-agent sync`).
Issues carrying both tags are up for grabs; two both-tagged issues with
disjoint `area/*` labels may be worked in parallel (see Isolation above).
`conch-agent queue` prints this view: up for grabs (with same-area serialize
warnings), approved-but-blocked with their blockers, awaiting approval, and
busy issues.

`agent/todo` survives failed runs, but the busy reservation suppresses automatic
retries until the dispatcher reconciles it through the claim lifecycle. A session
that finds an issue not executable removes `agent/todo` along with adding
`blocked`, so a rewritten issue needs fresh approval before the runner touches
it again.

`ops/principal-review.sh` (systemd timer, weekly) is the second unattended
path. It dispatches no issue: `run` starts a headless session that follows the
`principal-review` skill in its own worktree on `principal-review/YYYY-MM-DD`,
then commits the one report the session wrote, pushes, opens a PR (`Refs #26`)
and posts a summary of the report into Conch with `conch send` (`post` does
that last step alone). It never commits to `main` and never merges. It takes
the same lock as `conch-agent`, waiting for an issue run to finish rather than
skipping its week, so the two never work in the repository at once. A failed
post costs only the post: the report and the PR exist, the script exits 3, and
the next review posts its own report. `conchd` knows nothing of the timer
(ADR-002).

## Authorization boundaries

- **Codex full-auto** disables its approval gate; the user must name that mode
  before the first codex dispatch of a session (the harness enforces this).
- **Merges are Nick's.** The dispatcher never merges — and never assumes a
  merge happened: verify PR state with `gh` (two P0 PRs reported as merged
  were still open).
- New dependencies a worker needs → stop, get Nick's sign-off and a
  `deps-allowlist.txt` entry first (ADR-000).

## Known hazards, with receipts

| Hazard | P0 receipt | Countered by |
|---|---|---|
| sandbox gaps → unverified tests | #5, #6 (no loopback) | gate 1 |
| wire-judgment defects | #5 UTC/413, #6 interrupt exit | gate 2 |
| unreviewed bot commits on PR branches | #32 signal leak, #36 build break, #37 correct fix | gate 4 |
| stale-lease push failure | #32, #37 | someone moved the branch — fetch and inspect, never retry blind |
| ungated external-automation merges | #59 (reopened a real panic + broken lint config), #61 (verified post-merge only), #63 (MCP-only parity regression caught at gate) | externally-originated PRs get the five-gate review + `gate:reviewed` label before merge, enforced by `process-checks.yml` |
| concurrent automation clobbering a shared branch | #60 (overwritten mid-fix three times, one non-compiling push) | never push to a branch whose automation may still be running |

## Merge queue

`ops/merge-queue.sh` (issue #2368, ADR-019 Decision 2) replaces the hand loop "watch the checks, merge if none failed". Its header comment is the reference; in short:

- **Approved** means the PR carries the label `merge-queue`. Every PR is authored by the owner's account, so GitHub cannot record an approving review; the principal adds the label after an independent review. The label must already exist in the repository: the script creates none and stops if it is missing.
- **Order:** oldest `merge-queue` label event first (from the issue timeline), PR number as the fallback.
- **An approval is bound to a head.** A PR whose newest commit or force-push is later than its `merge-queue` label event is refused, unlabeled and must be re-reviewed. The check also needs the head's earliest check suite to have been created before the label, since GitHub sets that time when it receives the push and the pusher cannot. Check-run start times are not used: a queued runner can start after an honest push was labeled. A head with no check suite is refused. Committer dates alone can be set by the pusher; the merge itself is pinned with `--match-head-commit`. An update-branch head is accepted only as a verified `web-flow` merge of the old head and main's tip. After a run is interrupted mid-update, the PR's head is GitHub's update merge; the queue refuses it as pushed after the label. The principal checks the head is a verified `web-flow` merge of the reviewed head and main, then removes and re-adds the label. An older red run on the same head blocks the PR until a new commit: the script never re-runs it, and a re-run's pass does not hide it. `issue-reference` and `changelog-fragment` are the exception (below): after a PR-body fix, their newest run decides, so no new commit is needed.
- **Each PR:** update from main if behind (GitHub update-branch, a merge, never a force-push; the new head must be a merge commit of the old head and main's tip), wait for every required check to pass and every other check run to finish without failure on that SHA (every same-named run counts, a skipped required check is not a pass; the exception is the process checks `issue-reference` and `changelog-fragment`, which re-run on PR edits (the gate checks `approval-path-label` and `gate-review-label` stay fail-closed): only the newest run of each counts, ordered by workflow run then attempt, and only when the runs name this PR and no other, #2473), re-read the PR and main right before merging (open, base main, still labeled, head unchanged, not behind main), then `gh pr merge --merge --match-head-commit <sha>`. The only exception is non-required `voice-macos` and `desktop-macos` runs, bad or still running, which are logged and neither judged nor waited on to match the CI gate's documented exclusions; if either name is required, it is judged normally. On a red check, conflict, moved head or timeout it comments why, removes the label and moves on. It never re-runs a job.
- **Approval-path PRs** are only reported as ready for Nick. The queue treats any PR that has ever carried `approval-path` as approval-path, even after the label is removed. `--authorized <n>@<sha>` (repeatable, full head SHA) records his explicit authorization of that one head; it covers that head and its update-branch merge commit, nothing else, and the merge comment names it. Immediately before merging, the exact head must also have a `dogfood-check` run from GitHub Actions (app id 15368) with conclusion `success`; a same-named run from another app does not count. If it is missing, skipped or otherwise unsuccessful, the script comments that Nick must push a commit or re-run CI so `dogfood-check` runs with the `approval-path` label present, removes `merge-queue`, and moves on.
- `--dry-run` prints the plan and changes nothing; `--once` handles one PR; `--timeout` is per PR. Read-only `gh` calls make up to three attempts with `MQ_READ_BACKOFF` delays (default `2 5` seconds); update-branch, merge, comment and label writes are never retried. Any read error remaining after those attempts or any jq error stops the run without merging; a PR merges only on an explicit ok verdict.
- `strict: true` branch protection is applied by the principal after this script's review; it is not set by the script. Tests: `make merge-queue-test` (part of `make check`).
