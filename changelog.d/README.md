# CHANGELOG fragments

A pull request that users will notice adds its CHANGELOG entry here, as a fragment, instead of editing `CHANGELOG.md`. At release time `scripts/release-prep.sh <tag>` assembles the fragments into the release's section and deletes them (issue #2376), so the notes are written when the change is fresh and never conflict between pull requests.

## The file

`changelog.d/<number>.<type>.md`, where:

- `<number>` is the issue the pull request closes, or the pull request's own number when there is no issue. Within a subsection, entries are sorted by it.
- `<type>` is `added`, `changed`, `fixed` or `security`, the Keep a Changelog subsection it goes under: `### Added`, `### Changed`, `### Fixed` or `### Security`.

For example `changelog.d/2251.fixed.md`. Two entries for one issue get two numbers: use the pull request's number for the second.

## What goes in it

One bullet, in the CHANGELOG's style (see the alpha.24 section): a bold lead that says what changed for the person using Conch, the reference in parentheses, then plain sentences with what they need to know.

```markdown
- **"Who can message me" now shows** (#2251). The web client wasn't reading the contact preference, so the selector stayed hidden.
```

The first line starts with `- `. Further lines are indented: a long bullet wrapped, or sub-bullets (`  - `). There are no blank lines, and no second top-level bullet: `release-prep.sh` refuses such a fragment, and a misnamed one, before it changes anything.

Leave out changes users won't notice (tests, CI, refactors). Notes that belong above the subsections, such as upgrade warnings, still go by hand under `## [Unreleased]` in `CHANGELOG.md`; `release-prep.sh` moves them into the release's section.

## The check

A pull request labelled `bug` or `enhancement` that changes `cmd/`, `internal/`, `web/src/`, `desktop/` or `voice/` without adding a fragment gets a warning from the `changelog-fragment` job (`.github/workflows/process-checks.yml`). It never fails: if users won't notice the change, ignore it.

## At release time

The release skill (`.claude/skills/release/SKILL.md`, procedure step 2) runs `scripts/release-prep.sh <tag>`. With no section for the tag in `CHANGELOG.md`, it adds `## [<version>] - <date>` above the previous release, holding the `[Unreleased]` notes and the fragments. With one, it merges the fragments into it. `scripts/release-prep.sh --dry-run <tag>` prints the section without saving it. A prepared section describes the candidate. Confirm publication on the [releases page](https://github.com/njdaniel/conch/releases) before using it as a download reference.
