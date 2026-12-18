# Feature flags and a continuously releasable `main`

- **Status:** Proposed, issue [#2963](https://github.com/njdaniel/conch/issues/2963). An engineering policy, not an ADR: it restates and applies rules that already exist ([ADR-000](../adr/ADR-000-charter.md)'s gates and authority table, [ADR-002](../adr/ADR-002-single-binary-sqlite.md)'s "optional integrations degrade gracefully", [ADR-019](../adr/ADR-019-release-engineering.md)'s trunk and tags) and adds no mechanism. §11 says when an ADR would be needed.
- **Date:** 2026-12-18. **Code baseline:** `main` at `d98dabe0`.
- **Why now:** larger features (server chatbots, [#2915](https://github.com/njdaniel/conch/issues/2915); the AI voice companion, [#2957](https://github.com/njdaniel/conch/issues/2957)) land over many PRs. `main` has to stay releasable the whole time, so that alpha.32 ([#2948](https://github.com/njdaniel/conch/issues/2948)) and every later release can be cut from it without waiting for a feature to finish.

## 1. The rules in one page

1. **`main` is always releasable.** Any commit on `main` could be tagged. Unfinished work may merge only when it is **reviewed, tested, backward compatible, isolated and off by default** (§2).
2. **Hidden is not safe.** Hiding a feature's UI does not make an unsafe change safe to merge. Partial migrations that are not safe on their own, authorization changes and incompatible protocol changes never merge "behind a flag" (§2.2).
3. **The server decides.** Whether a server feature is on is decided by `conchd` and advertised to clients. Clients never turn a server feature on with a build-time switch (§3).
4. **Secure by default.** The default is off, or the safer value. A dangerous value is refused where Conch can tell it is dangerous, and logged where it cannot (§3.3).
5. **Disabled means absent:** no routes, no workers, no data processing, no provider calls or cost, no frames and no controls (§4).
6. **Opt-in is explicit,** in the environment file of a development, staging or dogfood instance. Nothing turns a feature on by itself, and a release never turns an experimental feature on (§5).
7. **Both paths are tested:** enabled and disabled, across an upgrade, with mixed client versions (§6).
8. **Every flag has an owner and a removal criterion,** is listed in §9, and has its introduction, default changes and removal recorded in the release notes (§7).
9. **Gates are unchanged.** Review, security review, schema sign-off, Nick's approval-path merges and the release preconditions apply to flagged work exactly as to any other work (§8).

## 2. When unfinished work may merge

### 2.1 All five, every time

| Condition | What it means here |
| --- | --- |
| **Reviewed** | The usual review for the area (one review per PR; `security-reviewer` for security-sensitive PRs; `approval-path` PRs are merged by Nick). Being off by default doesn't lower the bar: the code ships in every release binary. |
| **Tested** | Tests for the disabled path (§6) and for every part of the enabled path that has merged. A test that needs the finished feature waits for it; it is not skipped. |
| **Backward compatible** | Old clients keep working against the new server, and new clients against the previous release's server. Schema changes are additive (`omitempty`, absent means the old behaviour), as `pkg/schema` already requires. A breaking change still needs the `schema-change` skill, a version bump and Nick's sign-off. |
| **Isolated** | With the feature off, nothing it adds runs or is reachable (§4). Its code doesn't change any existing path's behaviour. A shared path that must change gets its own PR and its own justification, and is correct with the feature off. |
| **Off by default** | Unset means off. An operator turns it on by setting a value; nothing turns it on automatically, including a release, a migration or a default flip in a later PR made without the owner's decision (§7). |

### 2.2 Never merged because the UI is hidden

- **Partial migrations that aren't safe on their own.** Migrations run on every server, flag or not (`internal/server/store/migrations.lock`, ADR-019 P1.4). Each migration must be complete and correct on its own: additive tables and columns, nothing that leaves existing rows in a state the current code misreads, and nothing that a later "finishing" migration has to repair. A migration that only makes sense once a feature ships waits until it does.
- **Authorization changes.** A permission, role, capability or audit change takes effect for everyone the moment it merges: the permission table doesn't consult flags. Such changes merge complete, reviewed (`security-reviewer` where they qualify) and tested, or not at all. A flag never widens what a principal may do, and turning a flag on never grants a permission. The flagged feature's routes use the same authorization as everything else.
- **Incompatible protocols.** A wire shape, WebSocket frame, MCP tool shape or voice control version that an existing client can't handle isn't made safe by not sending it yet. Old clients must ignore the new shape or never receive it.
- **Code that ships secrets or unsafe defaults** in the binary or bundle. The web and desktop bundles, and this repository, are public: hidden UI code is readable by anyone, so it must be harmless if someone runs it against a server with the feature off.

## 3. Runtime flags and build-time flags

### 3.1 Server runtime flags (the normal case)

A server feature that is not finished, or that an operator chooses, is switched on in `conchd` at runtime. Conch already has one shape for this, and new flags reuse it:

- **Operator configuration: a `conchd serve` flag with a `CONCHD_*` environment variable as its default.** Examples: `--translate-url` / `CONCHD_TRANSLATE_URL`, `--push-webpush` / `CONCHD_PUSH_WEBPUSH`. A boolean is read with `envBool`: unset is false, and a value that isn't a boolean stops `conchd` at start (`cmd/conchd/main.go`). An enumerated value is parsed with an explicit list and errors on anything else (`store.ParseMode`, `store.ParseOperatorTOTP`). Naming: `--<feature>-<setting>` and `CONCHD_<FEATURE>_<SETTING>`. Secrets come from a file (`--translate-api-key-file`), never from a flag value.
- **A server-wide switch an operator changes while the server runs:** a `server_settings` row or a feature's own state table, changed only through the REST API with `change_server_settings`, audited as a setting, and returned by a settings route. Examples: `dms_enabled`, `open_signup`, translation's `enabled`. Absence of a row means the documented default.
- **A per-person choice:** stored on the server so every client follows it, off by default, never audited with content (translation preferences, `principals.dm_allowed`).
- **Client discovery:** `GET /v1/whoami`'s `capabilities` (`WhoAmICapabilitiesV1`): `omitempty`, absent means false, true only when the feature is configured **and** switched on for this caller. A client draws a control only when the capability is true, and asks the feature's routes only then. Translation (`capabilities.translation`) and DMs (`capabilities.dm`) are the precedent.

Layering, using translation as the model: the operator flag says the feature exists on this server; the server switch says whether it's on now; the person's preference says whether they use it. Each layer can only narrow the one above it.

### 3.2 Build-time flags (rare, and never for server features)

Conch has no build-time feature flags today (§9.3), and that's the intent:

- A client never compiles a server feature in or out to enable it. It reads the server's capability. A build-time switch would let an old build and a new build disagree with the same server, and would make the released binary differ from the tested one.
- Build-time switches that exist are for **platform** (the Vite `mode`, `desktop` or browser), **release identity** (`CONCH_RELEASE_VERSION` for desktop release builds) and **test seams**. A new one needs a reason of that kind, recorded in the PR.
- A new Cargo feature or npm optional dependency that adds code from outside the repository is a dependency change: it needs Nick's sign-off and an allowlist line, flag or not.

### 3.3 Client runtime switches

A client-only feature with no server part (a desktop capture route, say) may have a client runtime switch. The existing desktop pattern is the one to reuse (`desktop/main/voice/share-audio.ts`, `desktop/main/debugging.ts`): an environment variable read **once, by the main process**, never by the renderer, a profile or a command-line argument, exact values only, and logged at start when it changes behaviour. A switch that would weaken security (remote debugging, TLS checks, a proxy) is refused or needs an explicit `=1` (`CONCH_DESKTOP_ALLOW_CDP`, `transportVerdict` in `desktop/main/api/trust.ts`).

### 3.4 Secure defaults and dangerous values

- The default is off, or the safer setting (`--auth required`, operator TOTP required on a normal server, metrics on loopback only).
- A value that is only safe in a narrow setting is **refused outside it** where `conchd` can check it: `--test-relax-invite-limits` refuses any listener that isn't loopback and any trusted proxy, and has deliberately no environment variable; `--metrics-listen` refuses an address that isn't loopback without `--metrics-allow-remote`; `--translate-locality hosted` is refused until hosted providers ship.
- Where it can't be checked, it is **logged at start** (the `slog.Warn` lines for temporary mode and optional operator TOTP) and documented as development-only (`--auth off`).
- A test-only server flag starts with `--test-` and has no environment variable, so an instance environment file can't turn it on.

## 4. What "disabled" means

With a feature off, a server behaves exactly as if the feature's code were not there, apart from inert schema and migrations. Concretely:

| Area | Disabled means |
| --- | --- |
| Routes | No route is registered, or every route answers one stable `404 <feature>_unavailable` before reading any data. Route checks keep their usual order, so a disabled feature leaks nothing: translation answers `channel_not_found` first, for a non-member, whether or not a provider is configured (`internal/server/translation.go`). |
| Workers | No goroutine, ticker, sweeper or child process starts. Translation's sweeper doesn't run without a provider. |
| Data | Nothing is read, written, derived or sent for the feature. Turning a feature off stops processing at the next check, not only for new requests (translation cancels queued jobs and stops deliveries). Data left from an earlier "on" is handled as its design says (translation deletes its cache at a start with no provider). |
| Providers and cost | No outbound connection, no provider call, no tokens spent, no paid API reached. |
| Sockets and notifications | No frame, push or ntfy message for the feature. |
| MCP | No tool for the feature in `tools/list`. Optional fields added to an existing tool ahead of the feature must be inert and validated (§10, G7). |
| Clients | `capabilities` doesn't advertise it, so no client draws a control, asks a route or shows an empty state for it. |
| Logs and metrics | At most a start-up line saying it's off. No per-request noise. |

## 5. Explicit opt-in on development, staging and dogfood instances

- **Where:** the instance's own environment file (`/etc/conch/<instance>.env`, from `ops/deploy/instance.env.example`), or the command line of a local `conchd serve`. Never in `conchd@.service`, a Caddyfile or a script default, and never by a migration or release.
- **Who:** the feature's owner (§7) proposes. Turning an experimental feature on for a shared or dogfood instance that real people use is Nick's call, like any other change to his running setup. Staging (an instance whose file sets `CONCH_INSTANCE_CLASS=staging`) is where a feature is tried first.
- **What it costs:** if the feature calls a paid provider, the PR or issue that proposes turning it on says what it will spend and how it is bounded (rate and budget flags, like translation's `--translate-server-rate`).
- **How to undo it:** remove the line and restart. The feature's design says what happens to data it made (§4, "Data").
- **The instance class is not a feature flag.** `CONCH_INSTANCE_CLASS` is read only by the deployment scripts (`ops/deploy/instance-class.sh`); `conchd` never sees it, and features don't branch on it.

## 6. Testing both paths

A PR that adds or changes a flag ships with:

1. **Disabled-path tests:** with the default configuration, each new route answers as §4 says, no worker starts, nothing is written, the capability is absent, and the MCP tool list is unchanged. Table-driven, in the package that owns the routes.
2. **Enabled-path tests** for what has merged, with fakes for any provider (translation's fake LibreTranslate `httptest` server is the model). No test needs the network, a paid provider or a real device; one that does is marked and runs in its own job, as CLAUDE.md requires.
3. **Configuration tests:** bad values stop `conchd` at start; dangerous values are refused where §3.4 says they are (`cmd/conchd/relax_invite_limits_flag_test.go`, `internal/server/invite_limits_relaxed_test.go` are the model).
4. **Switching tests:** off → on → off at runtime (for a server switch) and across a restart (for a flag) leave the server consistent. Whatever was queued is cancelled, whatever is cached is handled as designed, and the audit records the change.
5. **Upgrade tests:** a database from the previous release starts under the new binary with the feature off and behaves as before; the new migrations are safe with the feature never turned on.
6. **Mixed clients:** the previous release's clients against the new server (they ignore the new capability and fields), and new clients against the previous release's server (the capability is absent, so they draw nothing). The desktop's tested-server list (`desktop/build/compat.json`, `docs/design/desktop-compatibility.md`) and the compatibility matrix workflow are where this is checked for releases.
7. **Regression and security:** the feature off must not change any existing test's result. A flagged feature that touches authn/authz, tokens, capability enforcement or webhook ingest gets the `security-reviewer` pass in the PR that adds the code, not in the one that turns it on.
8. **Approval path:** a change touching the approval path ships with the end-to-end test of the full chain, with the feature off and on, and Nick merges it (CLAUDE.md rule 3).

## 7. Ownership and lifecycle

Every flag has an entry in §9 with:

- **Owner:** the issue or epic that added it, and the person or role who decides its default (Nick for anything an ADR or his decision set; the principal otherwise).
- **Kind:** temporary (a rollout or an unfinished feature) or permanent (an operator choice, an optional integration, a test seam).
- **Removal criterion,** for a temporary flag: the observable condition that ends it, for example "the feature's acceptance check is recorded on its epic" or "hosted providers ship (ADR-021 T5)".

The lifecycle:

1. **Introduce:** the flag lands off, with tests (§6), its row in §9, operator documentation in `docs/manual.md` (or `docs/deploy.md` for deployment-only settings), and a `changelog.d/` fragment if operators can use it. A flag that only hides unfinished work needs no fragment until it does something.
2. **Turn on for dogfood or staging** (§5). Not a release event.
3. **Change the default:** only by the owner's decision, recorded on the issue, in its own PR, with a `changed` fragment and an upgrade note under `[Unreleased]` saying what operators see and how to opt out.
4. **Remove:** when the removal criterion is met, the flag goes in its own PR. Mind how removal breaks:
   - `conchd serve` parses with `flag.ContinueOnError`, so a **removed command-line flag stops a server that still passes it**. Keep it accepted for one release, ignoring the value and logging that it's obsolete, and say so in the upgrade notes.
   - A removed **environment variable is silently ignored.** That's harmless for an opt-in. For an opt-out (`CONCH_LINUX_SHARE_AUDIO=0`), removing it silently turns the feature back on for people who set it, so the release notes must say so.
   - The removal gets a `changed` (or `security`) fragment, and §9 drops the row.
5. **No flag debt:** a temporary flag with no removal criterion, or one whose criterion was met more than two releases ago, is a finding for the principal review (`.claude/skills/principal-review`) and gets an issue.

## 8. Gates and approvals are unchanged

Nothing here relaxes a gate. Flagged code is reviewed, tested and merged under ADR-000 and ADR-019 like any other code: green gate on the tested head, one review, `security-reviewer` where it applies, Nick's sign-off for ADRs, schema version bumps, new dependencies and releases, and Nick merges approval-path PRs. The release preconditions in `.claude/skills/release/SKILL.md` apply to every tag, whatever is switched off in it. Turning a feature on doesn't change its release scope: a release's notes describe only what is on by default or documented for operators.

## 9. Audit of existing flags and opt-in mechanisms

Audited at `d98dabe0` by searching `cmd/`, `internal/`, `pkg/`, `web/`, `desktop/`, `voice/` and `ops/` for `os.Getenv`, `CONCHD_*`, `CONCH_*`, `import.meta.env`, `process.env`, Electron switches, Cargo `[features]` and `server_settings` keys. "Documented" means operator- or user-facing docs (`docs/manual.md`, `docs/deploy.md`, a component README); a design note alone is marked as such. "Owner" is the issue or ADR that set the behaviour.

### 9.1 Server: `conchd serve` flags and environment

| Name | Kind | Default | Owner | Documented | Temporary or permanent |
| --- | --- | --- | --- | --- | --- |
| `--auth` / `CONCHD_AUTH` | runtime, server | `required`; `off` opens every endpoint | `internal/server/auth.go` | manual §2 | permanent (dev-only value `off`; not refused on a public listener, see G4) |
| `--test-relax-invite-limits` (no env var by design) | runtime, server, test-only | off; refused unless every listener is loopback and no trusted proxy is set; warns | #609, #1161 | `conchd --help` only | permanent test seam |
| `CONCHD_MODE` | runtime, server | `normal`; `temporary` | ADR-011 | deploy | permanent |
| `CONCHD_OPERATOR_TOTP` | runtime, server | `required` on normal, `optional` on temporary; contradiction refused | ADR-012 | deploy | permanent |
| `CONCHD_OPERATOR_KEEP_SIGNIN` | runtime, server | `on` | ADR-012 | manual, deploy | permanent |
| `--translate-url` / `CONCHD_TRANSLATE_URL` | runtime, server (optional integration) | unset: no provider, routes `404 translation_unavailable`, no worker, cache cleared at start | ADR-021, #2836 | design note (`chat-translation.md` §2.3, §7) and `--help` only | permanent |
| `--translate-locality` / `CONCHD_TRANSLATE_LOCALITY` | runtime, server | `self_hosted`; `hosted` refused at start | ADR-021 (T5) | design note only | permanent flag; the refusal is temporary until T5 |
| `--translate-hosted-private` / `CONCHD_TRANSLATE_HOSTED_PRIVATE` | runtime, server | false; no effect until hosted providers ship | ADR-021 (T5) | design note only | dormant until T5 |
| `--translate-api-key-file`, `--translate-provider-retention`, `--translate-max-chars`, `--translate-max-batch`, `--translate-cache-ttl`, `--translate-cache-max-bytes`, `--translate-concurrency`, `--translate-server-rate` (each with `CONCHD_TRANSLATE_*`) | runtime, server (limits and disclosure) | ignored without `--translate-url`; positive limits enforced | ADR-021, #2836 | design note only | permanent |
| `--push-webpush` / `CONCHD_PUSH_WEBPUSH` (+ `-allow-private`, `--push-vapid-subject`, `--push-max-per-minute`, `--push-expire`) | runtime, server (optional integration) | off | #1713, `mobile-notifications.md` | manual | permanent |
| `--ntfy-server`, `--ntfy-topic`, `--ntfy-urgent-topic` / `CONCHD_NTFY_*` | runtime, server (optional integration) | unset: no ntfy | ADR-002 | manual (flags only; env names undocumented) | permanent |
| `--livekit-url`, `--livekit-api-url`, `--livekit-room-prefix`, `CONCHD_LIVEKIT_API_KEY`/`_SECRET` | runtime, server (optional integration) | unset: no voice | ADR-004 | manual, deploy | permanent |
| `--metrics-listen` / `CONCHD_METRICS_LISTEN`, `--metrics-allow-remote` | runtime, server | off; loopback only unless allowed | `observability-inventory.md` | manual | permanent |
| `--no-web` / `CONCHD_NO_WEB`, `--web-dir`, `--allowed-origins` | runtime, server | serve `/app/` when built in; extra origins for the Vite dev server only | ADR-007 | manual | permanent |
| `--max-upload-bytes` (0 disables uploads), `--agent-uploads-per-hour` (0: no agent uploads), the pending-upload limits | runtime, server (limits that double as off switches) | on, with limits | `cmd/conchd/main.go` | manual | permanent |
| `--session-stale`, `--session-offline`, `--invite-allowance`, `--trusted-proxies`, `--server-name`, `--data`, `--listen`, `--mcp-token`, `CONCHD_TOTP_KEY` | runtime, server (configuration, not feature gates) | documented defaults | various | manual or deploy (`CONCHD_MCP_TOKENS` env name undocumented) | permanent |

### 9.2 Server: settings changed through the API

| Name | Kind | Default | Owner | Documented | Temporary or permanent |
| --- | --- | --- | --- | --- | --- |
| Translation server switch (`translation_state.enabled`, `PUT /v1/translation/settings`, `change_server_settings`, audited) | runtime, server-wide | on when a provider is first configured | ADR-021 | design note | permanent |
| Translation preferences (`PUT /v1/translation/preferences`: `auto`, disclosure acknowledgement, hosted opt-in) | runtime, per person | auto off; no acknowledgement; hosted opt-in off | ADR-021 | design note | permanent |
| `dms_enabled` (server) and `principals.dm_allowed` (person) | runtime, server-wide and per person | on (no row means on) | ADR-017 | manual | permanent |
| `open_signup`, `member_link_default_expiry_seconds` | runtime, server-wide | off; default expiry | ADR-013, ADR-014 | manual | permanent |
| Join settings: `open_joining`, `guests_enabled`, `joining_paused`, `join_voice`, guest limits (`schema.DefaultJoinSettings`) | runtime, server-wide | open joining off | ADR-009 | design notes (`guests-and-accounts.md`, `community-model.md`) | permanent |
| `invites_paused`, `hide_members` | runtime, server-wide | off | ADR-013 (`community-model.md` §13 for `hide_members`) | manual (`invites_paused`); design note (`hide_members`) | permanent |
| `WhoAmICapabilitiesV1.dm`, `.translation` | runtime discovery (not a switch) | absent means false | ADR-017, ADR-021 | `pkg/schema/whoami.go` | permanent mechanism |

### 9.3 Clients and build

| Name | Kind | Default | Owner | Documented | Temporary or permanent |
| --- | --- | --- | --- | --- | --- |
| `CONCH_LINUX_SHARE_AUDIO` | client runtime (desktop main, Linux) | on; exactly `0` turns it off, which also changes voice control negotiation (skips v3) | Nick, #2554 (was opt-in under #1854) | design notes, `docs/desktop/linux-microphone-diagnostics.md`; not `desktop/README.md` | effectively permanent opt-out; no removal criterion recorded (G3) |
| `CONCH_DESKTOP_ALLOW_CDP` | client runtime (desktop main) | packaged builds refuse remote debugging unless `=1` | `desktop/main/debugging.ts` | `desktop/README.md` | permanent safety switch |
| Electron `--user-data-dir`, `--allow-shared-user-data-dir` (Windows); the forced `WebRTCPipeWireCapturer` feature, refused if disabled | client runtime (desktop) | profile root under the user's profile | #1788, #1578 | `windows-desktop.md` (the data root); code only for the capturer (`desktop/main/app.ts`) | permanent |
| `NODE_TLS_REJECT_UNAUTHORIZED=0`, `NODE_USE_ENV_PROXY` | client runtime (desktop), refused | the app refuses to start with either | `desktop/main/api/trust.ts` | code only | permanent refusal |
| `CONCH_RELEASE_VERSION` | build-time (desktop release build) | unset: development build, which signs in only to servers in `desktop/build/compat.json` | #1596 | release skill | permanent |
| Vite `mode` (`desktop` or browser) | build-time (web) | browser | ADR-007 | `web/vite.config.ts` | permanent; platform selection, not a feature flag |
| `import.meta.env` feature flags (web) | none exist | — | — | — | — |
| Cargo `[features]` (voice) | none exist | — | — | — | — |
| `CONCH_MOUSE`, `CONCH_CHANNELS` | client runtime (TUI) | mouse on; channels from the server | TUI issues | manual | permanent preferences |
| `CONCH_TEST_*`, `CONCH_VOICE_*_CHILD`, `CONCH_VOICE_LIVE_*`, `CONCH_QUARANTINE_VITEST` | test-only | unset | tests | in the tests | permanent test seams |

### 9.4 Operations

| Name | Kind | Default | Owner | Documented | Temporary or permanent |
| --- | --- | --- | --- | --- | --- |
| `CONCH_INSTANCE_CLASS` | deployment metadata (ops scripts only; `conchd` never reads it) | `production` when absent; `staging` | same-host staging, #2553 | `ops/deploy/instance.env.example`; not `docs/deploy.md` | permanent |

### 9.5 What the audit shows

- **Conch already has the shape §3 asks for:** operator flag plus `CONCHD_*` default, parse-or-fail, server switch through an audited settings route, per-person preference, and `whoami` capability for clients. Translation implements all four layers and is the template for new features.
- **There are no build-time feature flags** in the web client, the desktop app or the voice helper. All feature decisions are at runtime.
- **No temporary rollout flag records an owner or removal criterion.** The few that are temporary in effect (`--translate-hosted-private`, the `hosted` refusal, `CONCH_LINUX_SHARE_AUDIO`) say so in comments or design notes, not in one place.

## 10. Gaps: follow-up issues to propose

None is filed by this PR. Each would be one issue.

- **G1. Translation's operator flags aren't in the manual.** All `--translate-*` flags and `CONCHD_TRANSLATE_*` variables appear only in `chat-translation.md` and `conchd --help`; `docs/manual.md`'s serve flags list and `docs/deploy.md` don't mention them. Documentation only.
- **G2. Environment names missing from operator docs:** `CONCHD_NTFY_SERVER`, `CONCHD_NTFY_TOPIC`, `CONCHD_NTFY_URGENT_TOPIC` and `CONCHD_MCP_TOKENS` (their flags are documented), and `--test-relax-invite-limits` (should be documented as test-only). Documentation only.
- **G3. `CONCH_LINUX_SHARE_AUDIO` has no owner-recorded future.** It started as an opt-in, became an opt-out on 2026-12-05, changes the voice control version negotiated, and isn't in `desktop/README.md`. Decide whether it is a permanent opt-out (document it in the README) or a temporary one (record the removal criterion, for example L-S6 and the §19.7 checks in #922), and note the silent re-enable risk of removing an opt-out (§7).
- **G4. `--auth off` isn't refused on a public listener.** It is documented as development-only, but unlike `--test-relax-invite-limits` and `--metrics-listen` it doesn't check that the listener is loopback. Propose the same loopback refusal or a loud start-up warning, with the security-reviewer pass that an authentication change needs. First check which scripts and tests start `conchd` with `--auth off` (for example `scripts/deploy-scripts-test.sh`).
- **G5. No register of flags in the operator docs.** Propose one table in `docs/manual.md` of every `conchd serve` flag with its environment name and default, kept in step by a test that compares it with the `flag.FlagSet` (`docs-check` style). That would have caught G1 and G2.
- **G6. Removing a `conchd` flag stops servers that still pass it** (`flag.ContinueOnError`). Propose a small, shared "obsolete flag" helper that accepts a removed flag for one release and logs it, so §7's removal step doesn't need ad-hoc code each time.
- **G7. MCP advertises server-bot fields before the feature exists.** Since #2924, `tools/list` publishes `in_reply_to` and `bot_revision` on `post_message` and `bot_revision` on `start_run` to every agent, and their descriptions point to `GET /v1/bots/me`, which no server route serves yet. They are optional, validated as a pair, and appear to have no effect on storage today; that matches §4's "inert" rule but the descriptions promise a route that doesn't exist. Propose either holding the descriptions until the route lands or wording them as "reserved", and a test that a non-bot agent's binding fields change nothing.
- **G8. Principal review doesn't check flag debt.** Add §7's check (temporary flags without a removal criterion, or past it) to the `principal-review` skill's drift list.

## 11. Does this need an ADR?

**Not as written.** This policy applies existing decisions (ADR-000's gates and authority, ADR-002's graceful degradation, ADR-019's trunk and tagged releases, ADR-021's layered opt-in) and adds no mechanism, dependency, schema change or gate. It should still be accepted by Nick, since it states how unfinished features may enter releases.

An ADR **would** be needed for any of these, if proposed later:

- a generic runtime flag store or registry in `conchd` (a `feature_flags` table, a flags API, remote or per-user targeting), which would be new machinery and a new wire shape;
- percentage rollouts, per-community targeting, or a client update channel that turns features on (ADR-022 and #2522 territory);
- changing a release gate or the authority table, for example letting a flag flip skip review.
