# ADR-012: The operator's authenticator as its own setting

- **Status:** Proposed; accepted only when Nick merges this PR.
- **Date:** 2026-10-27
- **Decider:** Nick
- **Proposal:** [#875](https://github.com/njdaniel/conch/issues/875)
- **Amends:** [ADR-011](ADR-011-temporary-servers.md) items 1, 2.1, 4 and 5: password-only operator sign-in becomes a setting of its own, which temporary mode turns on, instead of a part of temporary mode alone. Through it, [ADR-009](ADR-009-guests-and-open-joining.md) item 6 and [ADR-010](ADR-010-delegated-administration.md)'s re-authentication, on servers with the setting on.

## Context

ADR-011 lets an operator with no authenticator sign in with a password alone, but only on a temporary server. A temporary server also tells every user it has no backups and may be removed, and it makes off-site backup optional.

The owner wants the first half without the rest, on the long-lived alpha server that family and friend groups use. Asked to choose between this, signing in with the operator token, making alpha a temporary server, or keeping the authenticator and adding a QR code (#862), the owner picked "Password only, as its own setting" (2026-10-27).

## Decision

1. **A setting, fixed when the server starts.** `CONCHD_OPERATOR_TOTP` in the instance's env file:
   - **`required`**: an operator needs a confirmed authenticator to sign in to the browser. This is ADR-009 item 6, and today's behaviour. On a normal server it is the default: an empty or missing value means `required`.
   - **`optional`**: ADR-011 item 2.1 applies. At the same five places, an operator is asked for a code only if they have enrolled one.
   - **Anything else stops `conchd` at start.**

   Like the mode, it is read only from the environment and changes only by editing the env file and restarting. Nothing in the API, an invite or the browser sets or changes it. `conchd` logs the setting at start, in a line of its own, separate from the temporary-mode warning.

2. **Temporary mode turns it on.** Operators may sign in with a password alone when `CONCHD_MODE=temporary` **or** `CONCHD_OPERATOR_TOTP=optional`. Call that *password-only allowed*. With `CONCHD_MODE=temporary`, an empty or missing `CONCHD_OPERATOR_TOTP` means `optional`, so existing temporary instances start as before. Only an explicit `required` is refused at start, so the two settings cannot contradict each other.

3. **What the setting changes, and nothing else:**
   - **ADR-011 item 2.1** applies whenever password-only is allowed: the five places, the setup credential restricted after the password, Skip, enrolment later only with a host token, and recover leaving the operator password-only.
   - **The lock-out guard counts an owner with a password** as able to sign in while password-only is allowed. A password then really does sign them in, so an owner can sign out of their last browser session. The guard goes back to the strict rule (password and authenticator) the moment the stored flag says password-only is not allowed.

   **Every store-side check reads the stored flag.** That covers `passwordOnlyOperatorTx`, `EnrollPassword`'s restriction of the setup credential, and the lock-out guard. Each reads whether password-only is allowed from the `server_mode` row in its own transaction, not from the server's configuration and not from the mode alone. So a server and its store can never disagree in the direction of a weaker check.

   It does **not** change:
   - the banner: `server_mode` stays absent unless the server is temporary, and the setting adds no wire field;
   - backups;
   - anything else in ADR-011 item 4's list.

   A server with `optional` is a normal, long-lived server whose operators sign in with one factor. As with ADR-011's rejected per-operator choice, members cannot tell from the wire that operators use one factor. The owner accepted that for the alpha server (2026-10-27).

4. **Turning it off ends what it made.** The store records whether password-only was allowed when the server last started, in the same `server_mode` row as the mode (ADR-011's migration, extended before it ships). Any change to either value audits `server_mode`, its detail naming the old and new mode and setting, so turning password-only **on** is recorded too. Revocation happens when, and only when, password-only stops being allowed. That amends ADR-011 item 5: a temporary server restarted as normal with `optional` keeps its sessions, because a password still signs operators in. At that point `conchd` applies ADR-011 item 5 in the one transaction that records the change. It:
   - revokes every operator browser session;
   - clears every recent-authentication proof;
   - spends every pending login and every unfinished setup credential;
   - audits `server_mode`, its detail now naming both values and the counts.

   Script credentials keep working, as in ADR-011. Turning password-only on revokes nothing.

   **Owners left without an authenticator.** At the switch to not-allowed, `conchd` logs a warning naming how many enabled owners and operators have a password and no authenticator. The audit detail carries that count. It does not refuse to start: the person changing the setting is on the host, and `conchd operator setup` there re-enrols each of them (`IssueSetupToken` still treats a password-only operator's setup as unfinished). Refusing would stop a host from tightening security.

5. **The browser and the CLI key on setup state, not on the banner.**
   - The setup page's **Skip** and `conch setup`'s "Set up an authenticator now? [y/N]" appear when whoami says, for an operator, that `setup_complete` is true, `totp_enrolled` is false, and `auth.scope` is `setup`. A full session cannot enrol, so it is never offered there. Since `setup_complete` already follows the server's rule (ADR-011 item 2.1), the clients need no new field.
   - **Re-authentication and password change ask for a code only when one is enrolled.** Today the browser (`web/src/Reauth.tsx`, `web/src/Settings.tsx`) and the CLI (`conch reauth` and the password change in `internal/cli/auth.go`) ask every operator for an authenticator code. They must ask an operator for one only when whoami's `auth.totp_enrolled` is true, and otherwise send the password alone. The server still decides: it ignores a code from a password-only operator, and refuses a missing one from an enrolled operator. Browser sign-in needs no client change, because the server answers a password-only operator with a session rather than a code step.
   - The temporary banner still keys on `server_mode`.

## Alternatives

| Choice | Reason |
| --- | --- |
| Make alpha a temporary server | Every user would be told the server has no backups and may be removed, which is false for alpha, and off-site backup would become optional. |
| Sign in with the operator token | It works today, but the token never expires and the browser keeps it per tab: a copied token is full control until revoked. A password session ends after 12 hours, or one hour unused. |
| Keep the authenticator and add a QR code (#862) | The owner's preference is not to be forced to use one at all. #862 remains for operators who choose to enrol. |
| A per-operator choice | Each operator would weaken their own account quietly, and nobody using the server could tell (ADR-011's reason). The setting is per server and set on the host. |

## Consequences

- **Security review:** the draft's review passed, with four wording fixes (empty means `optional` under temporary mode; revocation only when password-only stops; the owner warning; Skip only on a setup session) and three notes (store checks read the stored flag; turning it on is audited; the members-can't-tell trade-off). All are adopted above. A second review (Kimi) then found that the clients' re-authentication and password-change forms ask every operator for a code (now in item 5), and that the guard needed its own test table (now in the test list).
- **Security:** on a server with `optional`, an operator's password alone controls the server, including the private conversations of every group on it. Guessing is bounded by the existing per-name and per-address limits and by Argon2id's cost, but a reused or phished password is enough. The owner accepted this for the alpha server (2026-10-27). The setting is on the host only, so an attacker with the password cannot turn the authenticator requirement off, but also cannot be stopped by it. An operator who wants a second factor can still enrol one, and is then always asked for it.
- **Tests:**
  - the implementation runs ADR-011's tests for both ways of allowing password-only;
  - turning the setting to `required` ends sessions and proofs, as the switch back to normal does;
  - `CONCHD_MODE=temporary` with an explicit `CONCHD_OPERATOR_TOTP=required` stops start, and with it unset starts as optional;
  - temporary → normal with `optional` revokes nothing;
  - the switch to not-allowed logs and audits the count of owners with no authenticator;
  - **the lock-out guard**, table-driven, for every path that uses it (single-credential revocation, sign out everywhere, disable, hide, owner demotion and unmarking), with password-only allowed and not allowed, including an `optional` → `required` restart that proves the stored flag puts the strict rule back;
  - **the clients**, for a password-only operator and an enrolled one, under both temporary mode and `optional`: browser and CLI re-authentication and password change, asked for a code only when enrolled;
  - with `optional` alone, `/healthz` and whoami carry no `server_mode`.
- **Work:**
  - #866 implements both settings before it merges, its migration not yet released;
  - #867 (browser) and #868 (CLI) key Skip on `setup_complete`, `totp_enrolled` and `scope`, and ask for a code at re-authentication and password change only when `totp_enrolled` is true;
  - `docs/deploy.md` gets the setting in step 5;
  - `conchd serve`'s help, and the `operator setup` and `bootstrap` stderr text (which today say "and enrol an authenticator app"), describe the setting.
- **The alpha server** gets `CONCHD_OPERATOR_TOTP=optional` in its env file at the `v0.1.0-alpha.2` upgrade.

## Amendment: A kept operator sign-in on a trusted desktop

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-11-30
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2259](https://github.com/njdaniel/conch/issues/2259), design A-2 and Nick's answers to Q1–Q3 in [epic #2257](https://github.com/njdaniel/conch/issues/2257).
- **Amends:** The operator session policy in this ADR and [ADR-009](ADR-009-guests-and-open-joining.md), item 6, for the new desktop credential class below.

### Context

Nick uses the operator account daily and wants the desktop app to stay signed in across restarts. Today ordinary operator password sign-ins are tab-scoped in the browser and window-scoped on desktop. The server issues them as non-renewing credentials with a 12-hour hard limit and a 1-hour idle limit. Desktop main refuses to seal or restore any operator credential, even when the vault is available. [Browser credential storage](../../web/src/platform/browser/credentials.ts#L1-L20), [password login](../../internal/server/login.go#L468-L512), [operator session issuance](../../internal/server/store/operator_auth.go#L294-L310), [desktop sign-in](../../desktop/main/ipc.ts#L324-L330), [desktop restore](../../desktop/main/profiles/service.ts#L484-L516).

Ordinary operator password-plus-TOTP sign-in currently records a 10-minute recent-authentication proof for that credential. `POST /v1/reauth` can issue a new proof after checking the password and, for an enrolled operator, a current TOTP code. Sensitive routes such as permission changes, credential minting and sign-in link issuance require recent authentication. [Proof at ordinary sign-in](../../internal/server/store/operator_auth.go#L268-L278), [proof lifetime](../../pkg/schema/auth.go#L77-L81), [reauth handler](../../internal/server/password_recovery.go#L541-L615), [recent-auth routes](../../internal/server/routes.go#L494-L539).

### Decision

1. **Desktop only, with explicit opt-in.** Offer **Keep me signed in on this computer** only in the desktop app, with verified OS credential protection. The operator must tick the box and sign in with a password and an enrolled TOTP authenticator. On Linux, protected storage requires `v11` ciphertext backed by the system keyring. Windows uses DPAPI and macOS uses Keychain. An operator without TOTP gets a window-only sign-in where password-only is allowed, and the form explains why keeping is unavailable. See the [desktop storage rules](../design/linux-desktop.md#41-credential-storage-and-helper-hand-off) and [vault classification](../../desktop/main/vault/classify.ts#L79-L124).
2. **A distinct, self-issued credential.** After successful password and TOTP verification the server issues the operator's own credential with `kept: true` in its metadata. It expires after **14 days idle** or **30 days from issuance**, whichever comes first. Use renews the idle deadline up to the original hard deadline. At the hard deadline the operator signs in again with password and TOTP. Ordinary operator sessions retain the 12-hour hard and 1-hour idle limits and their tab or window scope.
3. **Sensitive actions still require fresh proof.** The kept sign-in covers everyday chat and voice. Minting, restoring or renewing it never grants recent authentication. The kept credential alone never satisfies `POST /v1/reauth`. An operator performing a sensitive action must present the password and current TOTP to obtain the existing 10-minute proof.
4. **A host-controlled startup setting.** `CONCHD_OPERATOR_KEEP_SIGNIN=off|on` defaults to `on`. Enrolled TOTP is required whenever keeping is available, including on servers that allow password-only sign-in. Restarting with keeping switched off or with a changed operator TOTP policy revokes every kept operator sign-in. The existing password-only policy transition is handled at startup. [Current policy transition](../../internal/server/store/mode.go#L169-L224).
5. **Visible and revocable.** List the credential in **Your sign-ins** as “Kept on \<device name\>”. An operator can revoke it individually, and **Sign out everywhere** and revoke-all end it. Send the operator an in-app notice when a new kept sign-in is made. Audit every mint, renewal past a day and revocation without recording secrets.
6. **Seal and verify in desktop main.** Main may seal an operator credential only when the server marks it `kept` and the operator opted in. The vault holds the revocable credential. The password is never saved. On restore, main checks `GET /v1/whoami` against the bound principal as it does for saved member sign-ins, and requires the server to confirm the `kept` class. [Current restore verification](../../desktop/main/profiles/activation.ts#L221-L237).

### Alternatives

| Choice | Reason |
| --- | --- |
| Store the password or build a custom password vault | A recovered password is reusable and can outlive revocation of a sign-in. The operating system vault can hold a single revocable credential instead. |
| Extend ordinary operator sessions | Longer ordinary sessions would extend exposure for every operator sign-in, including browser sessions, without an explicit choice on a protected desktop. |
| Bind the credential to a device proof-of-possession key in v1 | The bearer and private key would live in the same vault, giving little additional protection against local theft. Device binding remains a possible follow-up. |

### Security considerations

The vault protects the bearer credential at rest. Theft on an unlocked desktop can still give someone the operator's everyday access until expiry or revocation. A separate recent-authentication proof limits what the bearer alone can do.

The threat table follows [epic #2257](https://github.com/njdaniel/conch/issues/2257). Recovery rows describe the companion design in [#2260](https://github.com/njdaniel/conch/issues/2260), including Nick's Q4 decision to exclude operators from email reset.

| Risk | Mitigation |
| --- | --- |
| A kept operator credential is stolen from an unlocked device | Require protected OS storage (`v11` on Linux) and TOTP at mint. Apply the 14-day idle and 30-day hard limits. Require a separate reauth proof. List the credential, notify the operator at creation, and support individual and server-wide revocation. |
| Recovery-code guessing | Use 128-bit hashed, single-use codes and shared redemption budgets of 10 per address per 10 minutes and 20 per server per minute. |
| Account enumeration through Forgot password | Return identical responses with identical timing, do dummy work, and skip recording requests for unknown names. |
| Mail flooding or reset-link abuse | Apply per-address, per-account and per-server limits. Use a single-use, one-hour link bound to purpose and target, with the configured public origin. |
| An email-account takeover becomes a Conch takeover | Exclude operators from email reset. Send in-app and email notices where applicable and revoke all credentials, links and proofs on reset. |
| A recovery request is used for social engineering | Verify the person out of band. The request carries no secret, and the queue shows only the requester's address and time. |
| Secrets appear in logs | Apply existing no-secret logging rules and check conchd and desktop logs for recovery codes and links in tests. |

### Consequences

- The server change follows Nick's sign-off and precedes desktop support. The login request adds `keep` and the credential metadata adds `kept` and `device_name` through `pkg/schema`, with Nick's sign-off on version bumps. Implementation PRs get security review.
- Server tests cover issuance, idle and hard expiry, bounded renewal, reauth and revocation on policy changes. Packaged desktop smoke tests cover opt-in and restore with TOTP, window-only sign-in without TOTP where password-only is allowed, unavailable vaults, sensitive-action prompts, and the return to sign-in after revocation or expiry.
