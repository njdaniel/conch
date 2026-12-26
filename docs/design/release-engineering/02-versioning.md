# R2: Component versioning and protocol compatibility

**Issue** #2333 (parent #2331) · **Coordinates with** #2147 · **Checked at** `335a2c28`, 2026-12-01 · planning only

#2147 owns this work. Its audit (`docs/reports/2026-11-23-component-versioning-audit.md`, PR #2154) still holds. This note checks it against today's code and sequences its steps into issues. It also adds two things the audit left open: how tags become a release index, and how migrations are numbered.

## 1. #2147 status

- The claim by `codex-sprint-2147-20261123` is still in `review` on #2154, which has merged. The issue still says `agent/in-progress`. Nothing has been implemented since.
- **No follow-up issues exist.** `gh issue list --search 2147` finds only #2331, #2333, #2337 and #1970.
- Proposal: the dispatcher completes the audit claim, and #2147 stays the umbrella. The slices in §4 become #2147 sub-issues. Nothing is dispatched before Nick approves.

## 2. Audit versus today (364 commits later)

| Area | Change since 2026-11-23 |
| --- | --- |
| Desktop gate | **Unchanged.** It still requires an exact tag (`desktop/main/compat.ts` `judge`). A release accepts its own tag plus `compat-extra.json`, which is still empty, so the alpha.23 desktop refuses alpha.24. `compat-extra` only lets a *new* desktop accept *older* server patches, so nothing short of repackaging helps in the meantime. |
| Development list | **Stale.** `desktop/build/compat.json` still ends at alpha.21. The release skill says to add each new tag, but alpha.22 and alpha.23 were never added. Unpackaged desktops refuse the live server unless run with `--allow-unlisted-server`. |
| Admission | More security-loaded. #2258 and #2279 mean no bearer is sent while compatibility is on hold, and "Check again" rechecks. Step 3 must keep both behaviours. |
| Discovery | Still none: `/healthz` gives only the build version. New: `whoami.capabilities.dm` (#2232), which is per-credential. It sets the precedent for keeping capabilities apart from permissions, but it is not discovery. |
| Helper control | **v4 is now wired.** The desktop offers only v4 for a private call (`desktop/main/voice/supervisor.ts:584`, #2041). The helper is still paired by tag equality (`scripts/desktop-release-guard.sh`). |
| Pipeline | `release.yml` is unchanged. alpha.24's changelog PR #2338 leaves `voice/Cargo.toml` at `0.1.0-alpha.23`, so the guard will refuse the tag. That is a second version source edited by hand. |
| Store | Migrations went from 55 (alpha.22 and alpha.23) to **60** on main, and slot 60 has collided (§6). |

## 3. Components

| Component | Version source | Artifact today | Tag |
| --- | --- | --- | --- |
| `conchd` | `-X main.version` from the tag, falling back to `internal/buildinfo` | Three platform binaries in the `v*` release, with checksums and attestation | `v*` |
| `conch` CLI/TUI | Same as `conchd`. It displays the server version but does not gate on it | Same release | `v*` |
| Web assets | `web/package.json` `0.0.0` | Embedded in `conchd`. **The desktop bundles its own copy** (`out/ui`, `desktop/build/manifest.ts`) | none |
| Desktop Linux | Tag stamp (`scripts/desktop-version.sh`) | `.deb`, upgraded by hand (#774). **There is no AppImage target** anywhere | `v*` |
| Desktop Windows | Tag stamp | Unsigned preview NSIS installer (#780) | `v*` |
| Desktop macOS | Tag stamp | CI tester DMG only (#1751) | none |
| Voice helper | `voice/Cargo.toml`, bumped by hand | Only inside desktop packages; nothing standalone for the TUI | none |
| Android/iOS | Spike `1.0`/`1` | Lab APK and simulator build (#1971, ADR-016) | none |
| Cloud | Separate repository | Out of scope | — |

## 4. Roadmap (the audit's order)

| Step | Scope | State | Links |
| --- | --- | --- | --- |
| 0 | Audit | **Done** | #2154 |
| 1 | Matrix of prior verified releases against candidate builds, with machine-readable evidence. No change in behaviour. | **Missing.** Partial coverage: `desktop/tests/smoke/compat.spec.ts` and `scripts/schema-compat.sh` | R3 #2334, #1607 |
| 2a | Discovery shape in `pkg/schema`: core generations mapped to required families, a minimum client generation, and capabilities kept apart from permissions and readiness | **Missing.** Needs a schema bump and an ADR PR | #946, #2232 |
| 2b | conchd serves it without auth; `/healthz` stays unchanged | **Missing** | after 2a |
| 3a | The desktop and TUI compute verdicts in shadow while the exact gate still decides | **Missing** | after 1 and 2b |
| 3b | Negotiated admission. Legacy exact list only when discovery is *absent*. Security review. | **Missing** | after 3a and a green matrix |
| 4a | Component release workflows. `v*` becomes an index (§5) | **Missing** | #2334, #2336, #1635, #774, #780, #1751 |
| 4b | Desktop metadata records the helper build and its control versions. An explicit pairing rule replaces tag equality | **Missing** | #1377, #1596 (closed) |
| 5 | Ship the negotiating desktop before the first lone `conchd`. Then a canary, rollback with and without a migration, and stale-PWA checks | **Missing** | #2335, #1970, #2138 |
| H1 | Generate the development `compat.json` from tags, or check it in CI. Check `voice/Cargo.toml` against the CHANGELOG head | **Missing** (not in audit) | release skill |
| H2 | Migration ledger (§6) | **Missing** (not in audit) | #2335 |

## 5. Tags, index, repackaging

**Tags.** SemVer, pre-1.0, with `-alpha.N`, `-beta.N` and `-rc.N` suffixes:

- `conchd/vX.Y.Z` and `conch-desktop/vX.Y.Z` first.
- `conch-cli/v*` waits, because the CLI shares `conchd`'s module and build job. The helper gets `conch-voice/v*` only once it ships on its own. Mobile and Cloud wait for approved distribution.
- `tags: ["v*"]` does not match a `/`, so component tags can't trigger today's pipeline.
- Keep `v*`: `go install …/cmd/conchd@vX` resolves only root-module tags.

**Index.** Until step 4a, `v*` builds everything as today. After 4a, a `v*` tag builds nothing:

1. It runs `gh attestation verify` on every file of the named component releases, each against that component's workflow and tag.
2. It writes `release-index.json`. This is a `pkg/schema` type, because clients read it as trusted update metadata.
3. It attests the index and publishes it.

Each entry records the component and its tag, files and SHA-256 digests, core generations, the store schema range (`conchd`), the web digest, the helper build and control versions (desktop), and the IDs of passing matrix runs. "Update recommended" comes only from this verified index, never from a server.

**Repackage the desktop** when:

- the desktop, its bundled UI, the helper or Electron changes;
- there is a client security fix;
- a server raises the minimum client generation past the desktop's;
- **any server release ships before 3b** (today's rule).

**After 3b**, server-only fixes, migrations that leave wire shapes unchanged, and new optional capabilities ship as `conchd/v*` alone. Each such release is proved by the matrix row "candidate desktop × compatible server patch".

**Policy from 3b:**

- Admission depends on the required core generations, not on tags. The window is the current and previous generation where the matrix proves it.
- Readiness (for example voice) and permissions never block admission.
- These outcomes stay distinct: compatible, update required (and on which side), malformed, untrusted, unreachable, legacy. Only compatible or a verified legacy match releases a credential.

## 6. Migrations

**Today.** `internal/server/store/store.go` appends migrations. A migration's position is its `PRAGMA user_version`. A binary refuses a newer database, and `migrationSteps` is keyed by number. #2295 took 60 on main. #2322 (#2292) also claims 60. #2319 (#2296) "reserves 60 for #2295" and takes 61. Git flags a clash at the end of the slice, but not in step keys, comments or test constants.

**Don't number per release.** One integer is what makes the downgrade refusal and the restore-on-rollback rule work. Release-scoped or timestamp IDs add a second ordering and gain nothing on one SQLite database. Instead:

1. **Named entries** (`{name, stmts, step}`), with steps and tests keyed by name. A rebase then renumbers by moving one entry, and stale numbers stop compiling.
2. **A generated `migrations.lock`** listing number, name, SHA-256 and the first tag that shipped each one. CI fails on an edited or reordered released entry, on a duplicate number, or on an append from a stale base. The R1/R3 merge queue fixes the final number, and slot reservations in comments stop.
3. **The store schema range per release** goes in `release-index.json`, so R4's runbook can tell an in-place rollback from a snapshot restore.

## 7. Decisions for Nick

1. Steps 1–5, H1 and H2 become #2147 sub-issues and the audit claim is completed. Or should they go under #2331?
2. Tags: `conchd/v*` and `conch-desktop/v*` first, the CLI paired with `conchd`, no helper, mobile or Cloud tags yet, and `v*` kept as the index and Go tag.
3. Support window: current plus previous core generation. And what pre-1.0 minor and major bumps mean.
4. Discovery as a new unauthenticated document beside an unchanged `/healthz`. This needs a schema bump and an ADR amendment.
5. Accept "every server release needs a desktop release" until 3b. Allowlisting future tags would trust builds that don't exist yet.
6. The trust root for "update recommended": attestation only, or a signing key.
7. Named migrations and a ledger, instead of slot reservations.
8. Fix the hand-edited drift now (H1): `compat.json` and alpha.24's `voice/Cargo.toml`.
