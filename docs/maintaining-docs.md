# Maintaining Conch documentation

The release principal owns documentation freshness and the evidence on each
release issue. Reviewers enforce the documentation requirements on feature
and bug PRs.

## Each PR

Update affected READMEs, the manual, the support matrix and install guides
in the same PR. If none are affected, write `Docs: no impact — <why>` in the
PR body. Describe development-only behavior as such and make public claims
of availability once the release is published. Prefer the
[GitHub releases page](https://github.com/njdaniel/conch/releases) for
downloads across releases, including prereleases.

## Automated checks

`make docs-check` runs the fixture tests and the offline checker. It is
part of `make check` and CI. It checks the root README, component READMEs
and Markdown under `docs/`. Files under `docs/adr/`,
`docs/design/mockups/` and `docs/reviews/` are outside the scan, as are
vendored READMEs and test fixtures. The first release heading in the
[changelog](../CHANGELOG.md) supplies the version for stale latest/current
claims and Conch release tag or download links. The checker flags links to
the stable-only latest endpoint because it skips prereleases.

The checker follows relative Markdown link destinations, including
reference-style links, and checks fragments in Markdown against GitHub
heading slugs and named anchors. It accepts GitHub source-view fragments
such as `#L187` and `#L356-L380` when the target file exists. It skips inline
and fenced code and ordinary comments for link checking. It does not render
Markdown or check every Markdown or HTML construct. It cannot verify release
publication, artifact availability, installer behavior, compatibility claims
or screenshots.

[platforms.json](platforms.json) is the support-status source. Each
platform has a status of `released`, `technical-preview`, `validation`
or `planned`, and a repository-relative `install_doc` path. Use `null`
when there is no separate install guide. Validation covers CI or device
testing without a supported release download. Use the platform names from
the file in the first column of the README matrix. Start the second
column with the status, spelling `technical-preview` as “technical preview”
if preferred. Put `<!-- platforms-matrix -->` on a table row or on a line
directly above the table. Each listed guide declares its status once, for
example **Status: technical preview.** The checker fails when the README
has no matrix marker, and still verifies the install guides.

The root README must also name the newest release. Its
`### Available in alpha.N` heading, or a link to the `alpha.N release notes`,
must name the first release heading in the changelog. A full tag such as
`v0.1.0` works too. Older versions in those claims fail as stale, and a
README that names no current release fails as well, so a release PR that adds
a changelog section must update the README in the same PR. A claim on a
historical line doesn't count.

## Historical references and exceptions

Version mentions that make no latest/current claim can remain as examples.
For an intentional historical latest/current claim or version-specific
Conch release link, append `<!-- docs-check: historical -->` to that line.
For a paragraph or other block, put `<!-- docs-check: historical -->` on
its own line before the block and `<!-- docs-check: end-historical -->` on
its own line after it. Explain the historical context in the prose. Local
links, statuses and links to the stable-only latest endpoint are still
checked.

For another exception, record the specific check, path, reason and any
follow-up on an issue for the release principal. Have the principal review
the smallest checker or documentation change that accounts for it.

## Each release

Before tagging, run `make docs-check` on the exact candidate and review
the root and component READMEs, manual, platform and compatibility matrices,
install guides, download links, changelog and known limitations against
the candidate's artifacts and test evidence. Record the tag and commit,
the reviewer, what they checked and the results on the release issue.

After publication, check that [conchvoice.com](https://conchvoice.com)
shows the published tag and follow the README and install guide links to
their published downloads. Run `scripts/docs-check.sh --external` for an
optional, advisory HTTP HEAD check with timeouts. Confirm failures manually:
some working links reject HEAD, require sign-in or rate-limit requests.
Record the results on the release issue. The offline `make check` does
not send HTTP requests.
