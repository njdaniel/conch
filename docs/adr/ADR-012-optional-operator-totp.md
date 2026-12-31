# ADR-012: The operator's authenticator as its own setting

- **Status:** Proposed; accepted only when Nick merges this PR.
- **Date:** 2026-10-27
- **Decider:** Nick
- **Proposal:** [#875](https://github.com/njdaniel/conch/issues/875)
- **Amends:** [ADR-011](ADR-011-temporary-servers.md) items 1, 2.1, 4 and 5: password-only operator sign-in becomes a setting of its own, which temporary mode turns on, instead of a part of temporary mode alone. Through it, [ADR-009](ADR-009-guests-and-open-joining.md) item 6 and [ADR-010](ADR-010-delegated-administration.md)'s re-authentication, on servers with the setting on.
- **Amended 2026-12-18 by [ADR-024](ADR-024-multi-community-instances.md)** (Accepted; building beyond its P1 spike waits on its Decision 1): Sign-in belongs to the instance account. Window/tab scope and kept sign-ins are unchanged. The operator session class follows ADR-024 Decision 7. MFA is an instance floor plus a stricter community option. Open sign-up creates accounts only as `account_creation` allows. Guests are community-only. The text below is unchanged.
- **Amended 2026-12-28 (#3161, #3170).** After “Operators sign in like members” below, the browser stores a member-style operator sign-in in `localStorage` on an `optional` server that reports `operators_as_members`, including after sign-in with an authenticator code. The `required` server's browser session stays tab-scoped.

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

## Amendment: A kept operator sign-in on a trusted phone (Android app)

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-12-13
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2852](https://github.com/njdaniel/conch/issues/2852); Nick's decisions of 2026-12-13: keep the operator sign-in on a trusted phone, unlock it with the phone's biometric or device credential and shorter lifetimes (A), and require fresh proof for every approval decision on a kept sign-in (B).
- **Amends:** The desktop amendment above: item 1 ("Desktop only") gains the Android app; item 3 gains decision B for desktop and phone alike. Its other items apply as written, except the phone's lifetimes (item 1 below). [ADR-016](ADR-016-mobile-app.md) Decision 4 (one credential per phone install, kept in the platform keystore) is unchanged and is what this builds on.

### Context

Nick cannot sign in as the operator on his phone. Every operator sign-in needs the authenticator code, his codes live on a YubiKey he does not carry, and the desktop amendment keeps operator sign-ins only in the desktop app. He chose a kept sign-in on a trusted phone over three alternatives: the same codes in a phone authenticator app, a member account for everyday use, and password-only sign-in (#2852).

Today the Android app holds its bearer in memory only, so a relaunch is signed out ([client.ts](../../spikes/mobile/android/src/app/client.ts#L1-L12)). ADR-016 Decision 4 and [the mobile design](../design/mobile-app.md) §3.3 and §8 plan Keystore-backed storage for every phone credential, but it is not built. The server keeps a sign-in only for `client: "desktop"`, and checks nothing but that string ([`keepSignInDevice`](../../internal/server/login.go#L554-L564)). A kept sign-in needs a recent-auth proof to decide an approval only when the approval gates an administrative action ([approvals.go](../../internal/server/store/approvals.go#L596-L605)).

### Decision

1. **The Android app may keep an operator sign-in, under the desktop rules, with shorter lifetimes.** It is opt-in: **Keep me signed in on this phone**, unticked by default. Minting one needs a password and an enrolled TOTP authenticator. It expires after **7 days idle or 14 days from issuance** (decision A); the desktop keeps 14 and 30. It never grants or satisfies recent authentication. It is listed in **Your sign-ins** as "Kept on \<device name\>" (default "Android"), revocable on its own, and ended by **Sign out everywhere** and revoke-all. A new one sends the in-app notice. Mint, renewal past a day and revocation are audited without secrets; the mint row records the client and the device name. `CONCHD_OPERATOR_KEEP_SIGNIN` covers it: turning the setting off, or changing the operator TOTP policy, revokes kept phone sign-ins with the desktop ones. Ordinary operator sign-ins on the phone keep the 12-hour and 1-hour limits and live in memory only. The phone app gains no administration beyond what it has today (ADR-016 Decision 10).
2. **Every approval decision on a kept sign-in needs fresh proof (decision B).** A kept sign-in, desktop or phone, must hold a current recent-auth proof (password and TOTP) to decide **any** approval, not only one that gates an administrative action. This is an approval-path server change: it has its own issue and an end-to-end test of request → notify → resolve → audit, is labelled `approval-path`, and Nick merges it. It lands before or with the server change that lets the phone keep a sign-in.
3. **Release build only.** Only the release-signed build (`com.gankbears.conch`) offers or restores a kept sign-in. The `.debug` and `.spike` variants are signed with the committed, public `debug.keystore`, so anyone could ship a build that reads their storage; they keep sign-ins in memory only. The keep and restore path is tested two ways: a module test of the Kotlin seal-and-open code that does not depend on the variant gate, and a by-hand check on a release-signed build. CI's spike build covers only the refusal.
4. **Sealed with a hardware-backed Keystore key.** The app makes a non-exportable AES-GCM key in the Android Keystore and requires it to be in the TEE or StrongBox (`KeyInfo` security level). With only software-backed storage it does not offer keeping, the sign-in stays in memory, and the form says why. The sealed record binds the server's origin and the principal id with the credential, and keeping is offered only for an `https` origin. The password is never saved. The app seals an operator credential only when the server marks it `kept` and the operator opted in.
5. **Biometric or device credential to open it (decision A).** The key requires user authentication on **every use**, bound to the prompt (`BiometricPrompt` with `BIOMETRIC_STRONG | DEVICE_CREDENTIAL` and a `CryptoObject`), with no validity window: a window would count the owner's last unlock of the phone as the authentication. So keeping needs a secure screen lock (`KeyguardManager.isDeviceSecure`), and a thief with an unlocked phone still needs the owner's finger or credential. The prompt runs:
   - at a cold start, enforced by the key, which unseals the credential only after the prompt succeeds;
   - on every return to the foreground after the screen was locked;
   - on every return after 5 minutes or more in the background.

   The last two are an app-level gate in front of the UI: the bearer is already in memory, so the app hides its screens until the prompt succeeds. Background voice keeps running and does not prompt. If the lock is removed, Android invalidates the key; the next start treats that as a lock removal (item 7).
6. **Restored only on a definite yes.** After unsealing, the app calls `GET /v1/whoami` against the bound origin:
   - **confirmed** (the bound principal, `kept: true`): use it;
   - **definitively rejected** (401, a different principal, `kept: false`): delete it (item 7);
   - **anything else** (network error, 5xx, a locked or unavailable key): keep it sealed, do not use it, and retry.
7. **Ending it on the phone.** Sign-out, a removed screen lock, an invalidated key and a failed class check revoke the credential on the server best-effort (`DELETE /v1/credentials/current`), then delete the ciphertext and the key. The server can be told only while the app can still read the bearer. After the lock is removed or the key is invalidated it cannot, so the server's copy idles out within 7 days and stays listed in **Your sign-ins** until then or until it is revoked from another session.
8. **Not in backups or transfers.** The ciphertext lives in app-private storage excluded from both cloud backup and device-to-device transfer by `android:dataExtractionRules` (and `fullBackupContent` for older releases). `allowBackup="false"` alone does not stop device transfer on API 31 and later.
9. **The phone browser stays excluded.** A browser has no OS-protected storage, so a kept bearer there could be read by any script or extension on the origin. On a phone the app is the trusted surface.
10. **A lost phone.** Decision A bounds the window to 7 days idle and 14 hard and puts the biometric or device credential in front of a cold start and of every return after a lock or 5 minutes away (item 5). To end it sooner, lightest first:
    - another session of the same operator: the desktop's kept sign-in, or a fresh sign-in with the YubiKey, revoking "Kept on \<phone\>" in **Your sign-ins** (or **Sign out everywhere**, which ends his other sign-ins too);
    - another owner (only an owner may act on an owner), revoking that sign-in or all of his;
    - on the host, restart with `CONCHD_OPERATOR_KEEP_SIGNIN=off`. This also ends every kept desktop sign-in, his included;
    - on the host, `conchd operator recover`. This revokes every one of the operator's credentials and removes his authenticator, so he enrols again. It also removes the operator's password, ends their pending sign-ins, links and proofs, invalidates their recovery codes and prints a one-use setup token, which is then the only way back in on every server mode ([#3175](https://github.com/njdaniel/conch/issues/3175)). They set a new password through it.

    Then close any member links made since the loss, disable the people who joined through them, and read the audit for what the credential did.
11. **iOS stays out of scope** until the iOS app exists. Its equivalent would be the Keychain with a this-device-only accessibility class and a user-presence access control. That needs its own amendment.

### Alternatives

| Choice | Reason |
| --- | --- |
| The same TOTP codes in a phone authenticator app | Nick declined it (2026-12-13). It moves the second factor onto the device it protects. |
| A member account for everyday use | Nick declined it. It doubles the accounts and still leaves no operator sign-in on the phone. |
| Password-only operator sign-in | Nick declined it. It weakens every operator sign-in on the server, not just one device. |
| The desktop's lifetimes and no biometric | Nick chose A: a phone is lost more easily than a desktop, so it gets a shorter window and a biometric or device-credential gate at a cold start and on every return after a lock or 5 minutes away. |
| Keep in the phone browser too | No OS-protected storage (item 9). |
| Android Key Attestation, or a device-bound key that signs each request | Not in this version. Attestation would let the server check the key's security level and the app's signature, but it needs the server to verify Google's attestation chain and revocation list, a new dependency and moving part for one person's phone. A device-bound key would make a copied bearer useless elsewhere. The desktop rejected it because the bearer and the key share one vault; that reason does not hold here, since an Android Keystore key cannot be exported. **A possible follow-up**, with its own issue. |
| A general Keystore library (for example `react-native-keychain`) | Rejected; see Consequences. |

### Security considerations

The desktop amendment's threat table applies. The phone-specific rows:

| Risk | Mitigation |
| --- | --- |
| A lost or stolen phone, locked | The key unseals only after the biometric or device credential, at a cold start and on every return after a lock (A, item 5). Revoke from another session, another owner or the host (item 10). 7-day idle and 14-day hard limits. |
| A stolen phone that is unlocked, PIN unknown | Blocked at a cold start by the key, and again on return after a lock or after 5 minutes away (item 5). **Residual, accepted:** the app left open in the foreground and taken within that window. It lasts until the screen next locks, the app is away 5 minutes, or the sign-in is revoked or expires. |
| A stolen phone whose PIN is known | The device credential opens the app, so the thief has the operator's everyday access until revocation or expiry. Recent-auth still guards the `recentAuthRoutes` and, after B, every approval decision. **Residual, accepted:** the bearer reaches everything outside `recentAuthRoutes`, including audit export (owners), the member list, reports, channel and net administration, ending the operator's other sign-ins, and limited member links (10 uses, 30 days). Accounts made through those links outlive the revocation; item 10 says how to clean up. |
| A backup or device transfer carries the credential | Excluded from both by the data-extraction rules (item 8). The Keystore key never leaves the device, so a copied ciphertext cannot be opened elsewhere. |
| A rooted phone, or code running as the app | Root or code running as the app can use the key and obtain the bearer, which then works from anywhere until it expires or is revoked. Nothing detects rooting. **Accepted**; revocation and the lifetimes are the recovery. |
| A debug or spike build reads the store | Those variants are signed with the public debug keystore and never keep (item 3). |
| A client claims storage it lacks | The server checks only the `client` string, so anyone with the password and a current code can already claim `desktop`; adding `android` widens nothing. The class rests on TOTP at mint, the notice, the listing and the audit, not on the claim. Key Attestation would change that and is not used (Alternatives). |

### Consequences

- **Approval path first:** decision B's server change (its own issue, end-to-end test, `approval-path`, merged by Nick) lands before or with the server change below.
- **Server:** `LoginRequestV1` and `TOTPLoginRequestV1` accept `client: "android"` with `keep` and `device_name`, through `schema-change`, with Nick's sign-off on any version bump. `validateKeepDeviceName` validates Android device names as it does desktop ones; `keepSignInDevice` defaults to "Android" and applies the 7/14-day bounds. The mint audit row records client and device. Server tests repeat the desktop ones for `android`: issuance, idle and hard expiry, bounded renewal, no reauth, revocation on policy change. The implementation PR gets a security review.
- **Android app:** a Kotlin module beside `ConchVoiceModule.kt`: make the user-auth-required key, report its security level and whether the device is secure, seal, open behind `BiometricPrompt`, delete. Plus the data-extraction rules, the sign-out route call and the flows of items 3 to 8. The positive keep and restore path is tested by a module test independent of the variant gate and by a by-hand check on a release-signed build; CI's spike build tests only the refusal. Device tests cover: the biometric prompt at a cold start, after a lock and after 5 minutes away, its cancellation, and background voice continuing without a prompt; a software-only key (no keep offered); the `.spike` and `.debug` builds never offering or restoring; each restore outcome of item 6; removal of the screen lock; revocation from another device; no keep offered without TOTP; a restored backup or transfer yielding no usable credential. The tests scan logcat and the Diagnostics screen for the bearer, the password and codes. The Android PR gets its own `security-reviewer` pass. The module is the store ADR-016 Decision 4 plans, so member sign-ins can use it later, in their own issue.
- **Why an in-repo module and not a dependency:** the job is a small amount of code over platform APIs (`android.security.keystore`, `javax.crypto`, and the platform `android.hardware.biometrics.BiometricPrompt`, which takes `BIOMETRIC_STRONG | DEVICE_CREDENTIAL` from API 30, below the app's API 31 floor), so there is little third-party code to review, allowlist or keep pinned. The repository already builds its own Kotlin modules for voice. A general library brings storage modes and an iOS half this decision does not use, in a security-reviewed path. Writing it ourselves means owning the crypto choices, which here are one platform AEAD with a key the platform generates. If Nick prefers a library, it needs his sign-off and a line in the spike's allowlist.
- **Docs:** `docs/mobile/` says how to keep an operator sign-in, that it needs a screen lock and a hardware-backed key, and what to do after losing the phone (item 10).


## Amendment: Step-up on kept sign-ins, and desktop sign-ins that survive a server switch

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it.
- **Date:** 2026-12-15; Nick accepted every recommendation of the design's §9 (Q1–Q12) on 2026-12-16
- **Decider:** Nick (Tier-H)
- **Proposal:** `docs/design/sign-in-friction.md`, from Nick's report of 2026-12-15 that signing in to his six servers is "too aggravating", and that "certain functions need to be protected" instead.
- **Amends:** the desktop amendment's items 2 and 3 and the phone amendment's item 2 (when a kept sign-in needs a proof, and how long a proof stands), and ADR-009 item 6 ("tab-scoped sessions") for the desktop app only.

### Context

The kept operator sign-in (desktop amendment) already gives "sign in once per trusted device, prove yourself again for sensitive actions". A kept sign-in never holds a recent-auth proof by itself. The routes in `recentAuthRoutes`, and every approval decision made from a kept sign-in (phone amendment, decision B), need a fresh proof of the password and a current code, which stands for 10 minutes on the credential that made it.

Two gaps remain, and one source of friction:

- **Limited member links** (at most 10 uses, at most 30 days, no landing channels) need no proof from an operator (issue #2830). Accounts made through them outlive the revocation of a stolen kept sign-in (phone amendment, residual row 3).
- **An owner's audit export** needs no proof (`reauthNonOwners`). It names every member and private channel.
- **A 10-minute proof that does not slide** asks for a new code in the middle of a burst of administration, or of a queue of approval decisions on a kept sign-in.

Separately, an ordinary (not kept) operator sign-in on desktop lasts only for its window. Switching servers on the rail ends it, and the operator signs in again with a code on return.

### Decision

1. **On a kept sign-in, and on an ordinary operator session made by the desktop or Android app, every operator member link needs a proof.** The exemption of limited links (`reauthOperatorsUnlessLimited`, issue #2830) applies only to ordinary operator sessions made by the browser, which live in one tab and proved both factors within their 12-hour life. The server records the client a session was signed in with (the login request's `client`) on the credential, and the gate reads it from there. A false claim of `desktop` only makes that session stricter. Item 4 is why app sessions are included: a suspended app session resumes without a code, so an unattended unlocked computer could otherwise make limited links with it. A member's own links are unchanged.
2. **On a kept sign-in, an owner's audit export needs a proof.** `GET /v1/audit`'s owner exemption (`reauthNonOwners`) applies to ordinary sessions only.
3. **A proof slides while it is used, up to 30 minutes.** The credential records when its proof was made (`recent_auth_since`) beside when it ends (`recent_auth_until`). The rules:
   - **The slide is one guarded, forward-only update:** `UPDATE credentials SET recent_auth_until = MIN(MAX(recent_auth_until, :now + 10 min), recent_auth_since + 30 min) WHERE id = :credential AND recent_auth_until > :now AND recent_auth_since IS NOT NULL`. It never moves an end earlier, never passes the cap, and never re-creates a proof from NULL: a proof that has run out or been cleared stays gone.
   - **Only a success slides.** A request the gate admits slides the proof only when it answers 2xx; a store check slides it only when its transaction commits. Reads and polling never slide it, including `GET /v1/whoami` and the clients' "unlocked" indicator.
   - **A store check slides in its own transaction.** Approval decisions (`checkDeciderAuthorityTx` and `requireKeptRecentAuthTx`), device links (`CreateDeviceLink`) and notice dismissal read the proof and slide it in the transaction that makes the change, so a decision never counts against a proof that a concurrent clear has ended.
   - **Every clearing path ends both values in one statement:** `SET recent_auth_until = NULL, recent_auth_since = NULL`. That covers the authentication-generation bump (password change, reset, sign out everywhere), the operator-policy switch, a restore and a role or owner-mark change. A clear racing a slide therefore always wins: the slide's guard finds `recent_auth_until` NULL and does nothing.
   - **Audit:** each approval decision made from a kept sign-in records, in its audit detail, the start time of the proof it was decided under.
   - A proof stays bound to the one credential that made it. A kept sign-in still never gets a proof by being minted, restored or renewed.
4. **On desktop, an ordinary operator sign-in lasts the app run, not the window.** When the operator switches to another server, desktop main keeps the sign-in in memory only: never on disk, never sealed, never given to the page. While it is suspended, main makes no request with it except two: the `GET /v1/whoami` that resumes it and the revocation that ends it. On return, main checks `GET /v1/whoami` for the same principal and the same non-kept class, and resumes the window only on a definite yes. Main holds a suspended operator sign-in for at most **one hour** from the switch away (the server's idle limit), then drops it and revokes it. Signing out of that server, removing it, quitting the app and an update restart also revoke it at the server, best effort and bounded. The server's 12-hour hard and 1-hour idle limits are unchanged and keep running while the window is away. The browser keeps tab scope.
5. **The step-up rule, stated once.** A browser or app session needs a recent proof for any route that creates a principal, credential, link, permit or hook; grants a right or access; removes or ends someone else; changes server policy; or decides an approval from a kept sign-in. Brakes and reductions never need one: pausing invites, revoking a hook, closing a link, and ending one's own sign-ins. `recentAuthRoutes` and `TestRecentAuthClass` are the rule's application and are kept in step with it. Script credentials and agents stay outside the class, as today. An agent's equivalent is its manifest and, for administration, the approval gate a human decides, and both are unchanged.

### Alternatives

| Choice | Reason |
| --- | --- |
| A remembered device that skips the code at sign-in | It would be a long-lived secret in browser storage, which has no OS protection. Anyone who copies the browser profile and knows or phishes the password could sign in, and it would weaken ADR-009 item 6 for every operator. |
| Code-only step-up on a kept sign-in | A thief with the unlocked laptop often has the security key with it. The password is the factor least likely to be in the bag. |
| A longer fixed proof (30 minutes from the code) | It is exposed for 30 minutes even when unused. A slide reaches 30 minutes only during active use. |
| A cap of 60 minutes | More exposure if a bearer is stolen mid-session, for little gain over 30. |
| Suspend by sealing the ordinary sign-in in the vault | It would make a non-kept sign-in outlive the app without the opt-in and code at mint that keeping requires. |
| Ask at each switch whether to keep the sign-in | It adds a dialog to the path this amendment exists to shorten. |
| Item 1 for every operator session, the browser's included | Simpler and stricter, but it takes back #2830's proof-free limited links from browser sessions, which neither persist nor resume. Nick chose the limited form on 2026-12-16 (design Q6, answer (a)): kept and app sessions only. |

### Security considerations

| Risk | Effect of this amendment |
| --- | --- |
| A stolen unlocked laptop with a kept sign-in | Narrower: it can no longer make limited member links or export the audit trail without the password and a code. It can still read, post, moderate channels and sign the operator out elsewhere, until expiry or revocation (desktop amendment item 5, phone amendment item 10). |
| A bearer stolen while a proof stands | Wider: the inherited proof lasts up to 30 minutes of continued use instead of 10. Bounded by the cap, by the binding to one credential, and by every existing clearing path. |
| A suspended ordinary sign-in in desktop memory | Unchanged in kind: the bearer was in main's memory while the window was shown, and now also while another server is shown, for at most one hour, after which main revokes it. It never reaches disk or the page, and main uses it for nothing but resuming or revoking. |
| An unattended, unlocked computer with a suspended ordinary operator sign-in | Someone at the keyboard can switch back and resume it without a code. Without item 1's app clause, they could then make limited member links (up to 10 uses, 30 days) with no proof, and the accounts made would outlive the sign-in. Item 1 closes this by treating desktop and Android operator sessions like kept ones for member links. The alternative, Nick's call, is to require a proof for operator member links on **every** operator session, the browser's included, which revisits #2830. Everything else such a session can do without a proof is as for a kept sign-in (row 1), for at most the session's own 12 and 1 hour limits. |
| The desktop app crashes or is killed with sign-ins suspended | Main cannot revoke them. Each stays valid at the server until its 1-hour idle limit (12-hour hard), and is listed in **Your sign-ins**, where it can be revoked from another session. Nothing was written to disk, so a restart finds nothing to use. |
| Agents | Unchanged. The approval gate and the decider rules hold. Decision B still requires a proof for every decision from a kept sign-in. |

### Consequences

- **Schema and migration:** no wire change; `auth.recent_auth_until` already reaches clients. One store migration adds `recent_auth_since` to `credentials`, and records the declared sign-in client on operator sessions if it is not already stored (item 1). Proofs that exist at the migration have no start time, so by the slide's guard they never slide and end at their original 10 minutes.
- **Approval path:** item 3 changes how long a kept sign-in may decide after one proof. Its implementation is **approval-path**: an end-to-end test of request → notify → resolve → audit across a slide and past the cap, labelled `approval-path`, and Nick merges it.
- **Tests:** `TestRecentAuthClass` rows for limited links and the owner's audit export, for ordinary and kept sign-ins. The slide is table-driven: within 10 minutes, extended, at the cap, a refused (non-2xx) request and a read (`whoami`) that do not slide, a NULL start time that never slides, and cleared by a password change, reset, policy switch, restore and role change. A **clear racing a slide**: run the clear and the slide concurrently (and in both orders in one transaction each), and assert both columns end NULL and no later request is admitted. An approval decided from a kept sign-in records the proof's start time in its audit detail. Desktop item 4: no request other than the resume `whoami` and the revocation carries a suspended bearer, and the bearer is revoked after the one-hour hold. Packaged desktop smoke tests cover suspend and resume, resume after idle expiry (to the sign-in form), revocation at quit, and no operator bearer in the vault or the logs.
- **Security review** for each implementation PR.
- **Docs:** `docs/desktop/` says what a switch now does with an operator sign-in. The re-authentication prompt says how long the unlock lasts.

## Amendment: A kept password-only operator sign-in, on servers whose host opts in

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment, with the recommended answers to Q13–Q21, by merging it. It ships in the same PR as the step-up amendment above, so Nick reviews one ADR-012 text. Security review: approved on #2987 (revision 2). Q13–Q21 below are his. Revised 2026-12-16 for the security review's findings M1–M6 on #2987.
- **Date:** 2026-12-16
- **Decider:** Nick (Tier-H)
- **Proposal:** [#2989](https://github.com/njdaniel/conch/issues/2989), child P1. The server, desktop and browser work are P2, P3 and P4 (P4 is folded into [#2888](https://github.com/njdaniel/conch/issues/2888)).
- **Amends:**
  - **The desktop amendment, item 1** ("sign in with a password and an enrolled TOTP authenticator") **and item 4** ("Enrolled TOTP is required whenever keeping is available, including on servers that allow password-only sign-in"). On a server whose host opts in (item 1 below), an operator with no authenticator may keep a desktop sign-in with the password alone.
  - **The desktop amendment, item 3,** and **the phone amendment, decision B.** "The password and current TOTP" now reads "the password and, if the operator has an authenticator, a current code". ADR-012 item 5 already says this for re-authentication. Nothing changes for an enrolled operator.
  - **The step-up amendment above, two sentences.** Its Context ("a fresh proof of the password and a current code") and its security row 1 ("without the password and a code") read, for the password-only kept class only, "the password". Its items 1–5 apply to this class unchanged.
  - **Two earlier decisions, reversed for opted-in servers only:**
    - the phone amendment's Alternatives row "Password-only operator sign-in: Nick declined it";
    - design #2986 §4.1 A6 and §4.2 ("Not … A6").

    Both rejected password-only because it weakens every operator sign-in on a server. Nick's request of 2026-12-16 on #2989 asks for exactly that choice, per server, on servers the host marks as not sensitive. Both still stand for every server that has not opted in, and for the phone.
  - **Not amended:**
    - ADR-012 items 1–4 (`CONCHD_OPERATOR_TOTP`, and when password-only is allowed);
    - the phone amendment's TOTP rule for the Android app;
    - ADR-009 item 6 for the browser.

### Context

Nick runs six Conch servers and expects about ten. Many are test servers. After each coordinated client and server update, he signed in again on each one with a password and a YubiKey code. He wants MFA to be a per-server security choice, not the price of an everyday session (#2989).

The evidence on #2989 separates two causes.

- **A client bug, now fixed.** The desktop deleted valid saved sign-ins after it started with the OS keyring unreadable ([R1 findings](https://github.com/njdaniel/conch/issues/2989#issuecomment-7773736804); #2990).
  - R2 fixed it and four related bugs in #2995, #2997, #2998, #2999 and #3000 ([R2](https://github.com/njdaniel/conch/issues/2989#issuecomment-7783230835)).
  - In the [packaged reproduction](https://github.com/njdaniel/conch/issues/2989#issuecomment-7790461287), alpha.32 lost both saved sign-ins when the keyring was missing at start. The fixed build kept both and restored them with no code.
  - On both builds, client-only, server-only and coordinated upgrades lost nothing, and nor did a server outage.
- **Policy, working as designed.** The [audit-log check](https://github.com/njdaniel/conch/issues/2989#issuecomment-7790654132) found no server that revoked a kept sign-in on an upgrade or restart.
  - Many "lost" sessions were ordinary operator sign-ins that ended `credential_expired` at their 12-hour limit: five on alpha and nine on opctl between 12-08 and 12-17.
  - By ADR-012's design, those never outlive their window.

This amendment is the policy part only. Today:

- **A kept operator sign-in is minted only after the code step** (`completeOperatorSessionTx`). The password-only branch of `POST /v1/login` never keeps (`IssuePasswordOnlyOperatorSession`).
- **`CONCHD_OPERATOR_TOTP=optional` therefore removes the code from sign-in but gives nothing that lasts.** An enrolled operator on such a server is still asked for the code.
- **A kept credential can never get a password-only proof.** `passwordOnlyOperator` excludes kept credentials, `recordRecentAuth` answers `ErrSecondFactorRequired` for one, and a password change from one must carry a code.
- **The store revokes every kept sign-in** when "password-only allowed" changes in either direction, or when `CONCHD_OPERATOR_KEEP_SIGNIN` is `off` (`StartModeWithKeepSignIn`).
- **The desktop keeps an operator sign-in only after the code step.** Main forwards only the name and password on the `login` step. It adds `keep`, `client` and `device_name` on `loginTotp`, and only after `operatorKeepAvailable()` confirms protected storage. `#saveOperator` refuses a password-only operator with `operator-keep-needs-totp` and never seals.
- **One existing gap, outside this amendment.** A member promoted to operator keeps their renewable member sign-in (`setRoleTx`). So a long-lived, single-factor operator bearer can exist today even on a `required` server; the desktop revokes it at restore, the server does not. It is filed separately.

### Decision

1. **A separate host opt-in, off by default.** The setting is `CONCHD_OPERATOR_KEEP_PASSWORD_ONLY=off|on` in the instance's env file. Empty or missing means `off`. *(Q13)*
   - **It is read at start only,** like `CONCHD_OPERATOR_TOTP`. Nothing in the API, an invite, the browser, an admin action or an agent sets it. It changes only when someone edits the env file and restarts `conchd`. `conchd` logs it at start, in a line of its own.
   - **`on` needs two things.** Password-only must be allowed (`CONCHD_OPERATOR_TOTP=optional`, or temporary mode), and `CONCHD_OPERATOR_KEEP_SIGNIN` must not be `off`. Otherwise `conchd` refuses to start. *(Q14)*
     - The error names the exact line to remove, `CONCHD_OPERATOR_KEEP_PASSWORD_ONLY=on`. A host who tightens a server under pressure must not be steered into putting `optional` back, which would keep the weaker credentials alive.
     - This differs from ADR-012 item 4, which refuses nothing so a host can always tighten security. Here the refusal only ever asks the host to remove the opt-in, which is itself the tightening.
   - **`optional` or temporary mode alone never mints a kept password-only sign-in.** Servers that allow password-only today, alpha among them, are unchanged until their host adds the line.
   - **The default stays MFA-required.** A normal server with no settings needs an authenticator to sign in at all, and so to keep a sign-in.
   - **Stored and audited.** The store records the setting in the `server_mode` row. Every store-side check of it reads that row in its own transaction (ADR-012 item 3's rule). Any change, including to `on`, audits `server_mode` with the old and new values.

2. **What it allows.** On an opted-in server, an operator **with no confirmed authenticator** who asks the desktop app to keep the sign-in, and signs in with the password, gets a kept sign-in.
   - **Desktop only, and the server says so.** The password-only branch keeps only for `client: "desktop"` with `keep` and a device name. Any other client, `android` included, gets the ordinary session. *(Q16)*
   - **The client string is self-declared.** Anyone with the password can send `client: "desktop"` from a script, curl or a browser page and get a 30-day bearer. So this class rests on **the password and the host's opt-in**, not on the client being a desktop. The desktop's protected storage protects Nick's copy; it does not limit who can mint one.
   - **What the minting transaction does,** by outcome (`IssuePasswordOnlyOperatorSession`, extended):

     | Re-checked in the minting transaction | Outcome |
     | --- | --- |
     | Everything holds: stored opt-in on, password-only allowed, no confirmed authenticator, `client: "desktop"` | A kept sign-in, minted with the password |
     | The stored opt-in is off, or the client is not `desktop` | The ordinary operator session, unkept |
     | Password-only is not allowed (the stored row says so) | `ErrLoginStale`, nothing written, as today |
     | The operator has a confirmed authenticator | `ErrLoginStale`, nothing written, as today. An enrolled operator who signs in again gets the `next: totp` challenge, as today. |

     The second-factor checks never fall back to a session.
   - **It is the same class as today's kept sign-in.** It carries `kept: true` and is listed in **Your sign-ins** as "Kept on \<device name\>". It is revocable on its own. **Sign out everywhere**, revoke-all, disable, a password change or reset, and host recovery all end it. A new one sends the in-app notice. Mint, renewal past a day and revocation are audited without secrets.
   - **Its mint factor is recorded.** The credential row records that it was minted with the password alone, and the mint audit says so. This is a store column, not a wire field. Whether **Your sign-ins** shows it is Q19.
   - **Owners are included,** at the host's choice. *(Q17)*
   - **Lifetimes are the desktop's:** 14 days idle and 30 days from minting. Use renews the idle deadline up to the hard one. At the hard deadline the operator signs in again. *(Q15)*

3. **Enrolled accounts keep their MFA.** The opt-in never removes, skips or weakens an enrolled authenticator.
   - **An operator with a confirmed authenticator** is asked for the code at sign-in on every server, opted in or not (ADR-012 item 1). They keep a sign-in only as the desktop amendment says.
   - **Not requiring enrolment is not the same as disabling MFA.** `optional` and this opt-in stop *requiring* an authenticator. Neither removes one.
   - **The one path from enrolled to password-only** is the existing host command `conchd operator recover`. *(Q20)*
     - It revokes every one of the operator's credentials, links and proofs, removes the password ([#3175](https://github.com/njdaniel/conch/issues/3175)) and the authenticator, invalidates the recovery codes and prints a one-use setup token.
     - On a password-only server, the setup page then offers **Skip** (ADR-012 item 5).
     - It runs on the host, so it is the host owner's decision, and it is audited. `docs/deploy.md` documents it for opted-in servers.
   - **A user-facing way to remove one's own authenticator is out of scope.** It needs its own design, review and fresh proof.
   - **Enrolling ends the weaker sign-ins.** When an operator confirms an authenticator, the same transaction (`ConfirmTOTP`) revokes every kept sign-in that operator holds, and audits it. Before the confirmation the operator had no authenticator, so any kept sign-in they held was minted with the password. Otherwise a sign-in minted without the new factor would outlive the factor's addition by up to 30 days.

4. **Policy changes, lifetimes and revocation.** Every revocation happens at start, in the transaction that records the change. It is audited in the `server_mode` detail, with counts.

   | At restart | Kept password-only | Kept with MFA | Ordinary operator sessions |
   | --- | --- | --- | --- |
   | Opt-in `on` → `off` | **Revoked**, reason `operator_keep_password_only_off` | Unchanged | Unchanged |
   | Opt-in `off` → `on` | — | Unchanged | Unchanged |
   | Password-only allowed → not allowed | Revoked (existing rule: every kept sign-in) | Revoked (existing rule) | Revoked (ADR-012 item 4) |
   | Password-only not allowed → allowed | — (none can exist) | Revoked (existing rule) *(Q18)* | Unchanged |
   | `CONCHD_OPERATOR_KEEP_SIGNIN` → `off` | Revoked (existing rule) | Revoked (existing rule) | Unchanged |

   **"Kept password-only" means either of two things:** the stored mint factor is the password, **or** the operator has no confirmed authenticator. Matching either one means a mislabelled row is still revoked.

   **Per account:** confirming an authenticator revokes that operator's kept sign-ins (item 3). A password change, a reset or `conchd operator recover` revokes everything, as today.

   **The 12-hour ordinary sign-in is unchanged.** An operator who leaves the box unticked gets the ordinary session: 12 hours hard, 1 hour idle, never renewed. On desktop it lasts the app run (step-up amendment, item 4); in the browser it lasts the tab. This amendment makes no ordinary session last longer. The expiring sessions in the audit-log check are that class. The remedy is ticking **Keep**, which this opt-in makes possible on servers where the operator has no authenticator.

5. **Fresh proof for sensitive actions follows the step-up amendment.** A kept password-only sign-in is a kept sign-in for every rule there. It never gets or satisfies a recent-auth proof by being minted, restored or renewed. It needs a proof for:
   - **every route in `recentAuthRoutes`:** creating a principal, credential, link, permit or hook; granting a right or access; removing or ending someone else; changing server policy (step-up amendment, item 5);
   - **every approval decision** (phone amendment, decision B);
   - **every operator member link,** limited ones included (step-up amendment, item 1);
   - **an owner's audit export** (step-up amendment, item 2);
   - **#2894's list of kept-credential actions** (its item 5), if it is accepted.

   **The proof is the password, for this class only.** Today no kept credential can get a password-only proof (Context). P2 relaxes that refusal narrowly:
   - **Only for a kept credential whose stored mint factor is the password.** The `POST /v1/reauth` proof transaction re-checks the stored opt-in, that password-only is allowed, and that the operator has no confirmed authenticator. If any fails, the answer is `ErrSecondFactorRequired`.
   - **An MFA-minted kept credential keeps today's refusal:** `ErrSecondFactorRequired` without a code, in `passwordOnlyOperator`, `recordRecentAuth` and the password change alike.
   - **A password change** from a password-minted kept sign-in needs the current password only, under the same re-checks. Like every password change, it moves the authentication generation on, which ends every credential issued under the old password, this kept sign-in and the operator's others included.
   - **Repeated failures end it.** After 5 consecutive failed re-authentications on one password-minted kept credential, the server revokes that credential and audits it. *(Q21)*
   - The proof slides as the step-up amendment's item 3 says, capped at 30 minutes. Brakes and reductions need no proof.

   **The approval path is not weakened.** Decision B still requires a proof for every decision from a kept sign-in (`requireKeptRecentAuthTx` keys on `kept`). The decider rules and the approval gates are unchanged. A password proof is no weaker than the ordinary password-only session such an operator can already decide with.
   - The implementation adds an end-to-end test of request → notify → resolve → audit, with an explicit notify step, from a kept password-only sign-in. The cases:
     - refused without a proof;
     - accepted after a password proof, and audited with the proof's start time;
     - a password proof refused with `second_factor_required` once the operator enrols;
     - a decision refused after a restart with the opt-in off;
     - a proof on one credential not satisfying another;
     - a decision across a slide, and one refused past the 30-minute cap.
   - That PR is labelled `approval-path`, and Nick merges it.

6. **Desktop and browser.**
   - **Desktop (P3) changes the storage path.** Today it never keeps a password-only operator sign-in (Context). P3:
     - gives the `login` step the same gate as `loginTotp`: main adds `keep`, `client: "desktop"` and `device_name` only after `operatorKeepAvailable()` confirms protected storage. Main supplies them, never the page;
     - lets `#saveOperator` seal a password-only operator's credential only when the server's answer confirms `kept: true`. Otherwise it keeps today's window-only path and notice;
     - gets its own `security-reviewer` pass covering both.

     Everything else is the desktop amendment's item 6, as written:
     - main seals only in protected OS storage: `v11` with the system keyring on Linux, DPAPI on Windows, Keychain on macOS;
     - each server's credential is a separate vault entry, bound to that server's origin and principal;
     - the password is never saved;
     - a restore uses the credential only after `GET /v1/whoami` confirms the bound principal and the `kept` class;
     - the R2 fixes (#2995, #2999, #3000) apply, as to any saved sign-in.
   - **Browser: no change here.** A browser operator session stays tab-scoped.
     - The kept browser sign-in is #2888's, drafted in #2894. That draft requires an enrolled authenticator, even where password-only is allowed. This opt-in does not extend to the browser class.
     - **One line of #2894 changes.** Its item 1 says "`POST /v1/login` never keeps or sets a cookie". With this amendment, `POST /v1/login` never sets a cookie and never keeps for the browser. On an opted-in server it may keep for `client: "desktop"`. #2894 should say so when it rebases onto this text.
     - Because the client string is self-declared (item 2), the server cannot stop a page from asking for a desktop-class bearer. What keeps a browser from **persisting** one is that the web client never stores an operator bearer outside the tab. There is no blanket persistence of browser bearers: never in `localStorage`, `sessionStorage` or IndexedDB.
   - **Android app: not in this amendment.** The phone amendment's TOTP rule stands, and the server refuses (item 2). *(Q16)*
   - **No reuse across servers or origins.** A kept sign-in belongs to the one server that minted it.
     - Servers never trust each other.
     - A desktop entry never presents one server's credential to another.
     - A browser kept sign-in, if #2894 lands, is bound to its host name.

### Alternatives

| Choice | Reason |
| --- | --- |
| Let `optional` (or temporary mode) imply keeping | It would quietly extend a weaker class to every server that allows password-only today, alpha included. #2989 asks for an explicit opt-in. |
| A server setting changed through the API or the admin agent | An attacker holding the password, or a stolen kept sign-in, could switch the opt-in on. The host is the one place a password cannot reach. |
| Let enrolled operators keep with the password alone on opted-in servers | It would make the authenticator a sign-in-time formality the operator chose. Enrolled accounts keep their MFA (#2989's ask). |
| Shorter bounds for the password-only class (7 / 14 days) | See Q15. Against a password thief they change nothing; against a credential thief they halve the window, at the cost of twice as many sign-ins. |
| WebAuthn (a security-key touch) instead | Stronger and as convenient, but it needs a new dependency and its own ADR (design Q7). Nick can choose both: this for test servers, and WebAuthn later for sensitive ones. |
| A member account for everyday use | Nick declined it for the phone (2026-12-13). It still leaves operator work behind a sign-in on each server. |

### Security considerations

**The trade-off, stated plainly.** On an opted-in server, either of two things controls that server: the operator's password alone, or a kept credential taken from the desktop. That control covers:

- **confidentiality:** every channel, DM and member the operator can read;
- **integrity:** posting and moderation, and, after a password proof, every administrative action and approval decision;
- **availability:** disabling people and changing policy.

The password is enough to mint a new kept sign-in. A stolen kept credential, without the password, is enough for everyday access for up to 30 days, or until it is revoked. No credential reaches the host: settings, backups and recovery stay with whoever controls the env file.

**One credential reaches one server. One desktop or one password can reach many.**

- **A password shared across servers** controls every opted-in or `optional` server that uses it. A unique password per server is a **condition** of the opt-in, and `docs/deploy.md` says so.
- **The desktop vault holds every server's kept credential.** On Linux, any process running as the user can read every Secret Service item while the keyring is unlocked. So one compromise of the desktop, possibly remote and silent, takes the kept credentials of every server at once.
- **A keylogger gets the step-up too.** On a password-only server, a keylogger that captures the password at the next re-authentication gets every step-up action and every approval decision. On an MFA server the code would block that.
- **A password manager unlocked on the same desktop** puts the password beside the credential. Then the password is no longer "the factor least likely to be in the bag" (step-up amendment, Alternatives).

**Use MFA-required, the default, for any server that holds anything sensitive.** On an opted-in server, use a unique, generated password. The controls are revocation, the in-app notice, the audit log, the existing per-name and per-address rate limits, and Argon2id's cost. This is server policy only: TLS, at-rest encryption and backups are unchanged.

| Risk | Mitigation |
| --- | --- |
| A phished or reused password | It mints a kept sign-in on every server where that password works. The in-app notice and the audit name each new kept sign-in, and a password change or reset ends them all on that server. A unique password per server is a condition of the opt-in. **Residual, accepted by the host's opt-in.** |
| A stolen, unlocked desktop | As for an MFA-kept sign-in (step-up amendment, row 1): everyday access, and nothing in the step-up class without the password. |
| Malware running as the user | It reads every kept credential in the vault, for every server, and a keylogger catches the password at the next step-up. **Residual, accepted.** Revocation, the 14 / 30-day bounds and MFA-required for sensitive servers are the limits. |
| A thief with a credential but not the password | Everyday access until the idle or hard limit, at most 30 days, or until revocation. Nothing in the step-up class. **Accepted** (Q15). |
| A stolen credential used to guess the password through `POST /v1/reauth` | For this class a correct guess is a full proof. The per-name window limits guessing, and its failures also lock the real owner out for a while. Q21 revokes the credential after 5 consecutive failures. **Residual, accepted.** |
| The opt-in left on after a server becomes sensitive | Turning it off revokes every kept password-only sign-in (item 4). `conchd` logs the setting at every start. |
| An operator enrols, but an old password-only kept sign-in stays | Confirming the authenticator revokes it in the same transaction (item 3). |
| Someone without host access switches the setting on | Not possible: it is read only from the environment, at start, and audited (item 1). |
| "Not required" is mistaken for "removed" | Only `conchd operator recover`, on the host, removes an authenticator (item 3). |

### Consequences

- **Order.** The R2 fixes are merged and need nothing here. After acceptance and a security review of this text, P2 (server) comes first, then P3 (desktop). Each gets its own `security-reviewer` pass. P4 is #2888's.
- **Server (P2):**
  - parsing `CONCHD_OPERATOR_KEEP_PASSWORD_ONLY`, and the contradiction checks at start;
  - a migration that adds the stored opt-in to `server_mode` and the mint factor to `credentials`. The migration backfills existing kept rows as MFA-minted explicitly. The column is then NOT NULL with no default, so an insert path that forgets it fails rather than labelling a password-only credential as MFA;
  - keeping on the password-only branch of `POST /v1/login`, with item 2's outcomes;
  - the narrow relaxation of the proof and password-change refusals in item 5, and the revocation after 5 failed re-authentications;
  - the revocations of item 4, and at enrolment;
  - `endPasswordOnlyTx` and `setRoleTx` clear both `recent_auth_until` and `recent_auth_since`, as the step-up amendment's item 3 requires; today they clear only the first;
  - `conchd serve` help and `docs/deploy.md`.
- **Schema:** none for minting. A factor shown in **Your sign-ins** (Q19) is an additive field through `schema-change`, with Nick's sign-off on the version bump.
- **Desktop (P3):** the storage-path change of item 6. When the server returns an unkept sign-in, the form's notice says why: "this server keeps an operator sign-in only with an authenticator".
- **Approval path:** item 5's end-to-end test, labelled `approval-path`, merged by Nick.
- **Tests:**
  - **Settings,** table-driven: each combination of the opt-in, `CONCHD_OPERATOR_TOTP`, mode and `CONCHD_OPERATOR_KEEP_SIGNIN`, including every refusal at start and the line its error names.
  - **Issuance,** one row per outcome in item 2's table:
    - a kept sign-in for an operator with no authenticator, `client: "desktop"`, on an opted-in server;
    - the ordinary session when the stored opt-in is off, and for `client: "android"`, a browser or no client;
    - `ErrLoginStale` with nothing written when the stored row says password-only is not allowed, and when the operator has a confirmed authenticator;
    - the `next: totp` challenge for an enrolled operator, as today.
  - **Issuance racing enrolment:** `ConfirmTOTP` and a password-only kept mint run concurrently, in both orders. Neither order leaves a password-minted kept credential beside a confirmed authenticator.
  - **Lifetimes:** idle and hard expiry, bounded renewal, and no proof from mint, restore or renewal.
  - **Revocation:** every row of item 4's table, including a row whose mint factor is wrong; enrolment; password change; **Sign out everywhere**; recovery; the counts in the `server_mode` audit.
  - **Step-up:**
    - `TestRecentAuthClass` rows for the password-only kept class;
    - a password proof accepted on a password-minted kept credential, and refused on an MFA-minted one and once the operator has enrolled;
    - the password change, from each class;
    - revocation after 5 failed re-authentications;
    - the slide and its clears.
  - **Desktop packaged smoke:** keep with a password alone on an opted-in server; restore after a relaunch and after an upgrade; the unkept notice on other servers; no password in the vault or the logs.
  - **#2989's acceptance run:** about ten profiles mixing opted-in password-only, MFA-kept and MFA-required servers, with a server outage. After an update and relaunch, switch through every profile with no repeated sign-in, and no credential presented to another origin.
- **Docs:**
  - `docs/deploy.md`: the setting; the trade-off; a unique password per server as a condition; the recover path; "use MFA-required for sensitive servers".
  - `docs/desktop/`: keeping a password-only operator sign-in.

### Open questions for Nick

| # | Question | Recommendation |
| --- | --- | --- |
| Q13 | Is the setting `CONCHD_OPERATOR_KEEP_PASSWORD_ONLY=off\|on`, read only from the environment, default `off`? | **Yes.** Host-only, like every other operator sign-in setting. |
| Q14 | If it is `on` while password-only is not allowed, or with keeping off: refuse to start, or warn and ignore it? | **Refuse to start**, naming the line to remove. A silent no-op hides the mistake. |
| Q15 | Lifetimes for the password-only class: the desktop's 14 / 30 days, or shorter? | **14 / 30.** Against a password thief, shorter bounds change nothing: the password mints a new one. Against a credential thief without the password, the bounds are the main limit, and 30 days is accepted for test servers. Sensitive servers stay MFA-required. |
| Q16 | Which clients: desktop only, or the Android app too? | **Desktop only for now**, enforced by the server. Android under the same setting later, in its own amendment, once the Keystore module ships. The browser stays with #2888. |
| Q17 | May an owner keep a password-only sign-in? | **Yes**, at the host's opt-in. The docs steer sensitive servers to MFA-required. |
| Q18 | Keep the existing rule that switching a server to "password-only allowed" also revokes kept MFA sign-ins? | **Keep it.** It costs one extra sign-in per device, once, and it is already built and tested. |
| Q19 | Show "password only" on such a sign-in in **Your sign-ins**? | **Yes.** It is an additive field, and it lets the operator see which sign-ins are the weaker class. |
| Q20 | Is `conchd operator recover` the only way from enrolled to password-only? | **Yes, for now.** A self-service removal needs its own design and fresh proof. |
| Q21 | Revoke a password-minted kept credential after 5 consecutive failed re-authentications on it? | **Yes.** It bounds password guessing with a stolen credential, and it costs the real owner one sign-in. |

## Amendment: Operators sign in like members

- **Status:** Proposed. Nick signs off on the PR and accepts the amendment by merging it. Its rule and its default are his decisions of 2026-12-18.
- **Date:** 2026-12-18
- **Decider:** Nick (Tier-H)
- **Proposal:** [#3120](https://github.com/njdaniel/conch/issues/3120). Nick, 2026-12-18: two-factor should be optional, as in Fluxer, and off by default on every server ("yes default to optional for all servers"). The operator's extra sign-in friction is "incredibly annoying" and not needed at this stage: "If I want to say the operator can do the same as the members, then just do it." He accepts that an operator's password, or a kept sign-in, is then full control of the server.
- **Amends,** on every server that is not `required` (item 4):
  - **ADR-012 items 1 and 2:** an empty `CONCHD_OPERATOR_TOTP` means `optional` on every server.
  - **ADR-012 item 3:** "the setting adds no wire field", "members cannot tell from the wire that operators use one factor", and its test that `/healthz` and whoami carry nothing under `optional`. The public `operators_as_members` field (item 4) reverses all three.
  - **ADR-012 item 5** and **ADR-011 item 2.1's** "enrolment later only with a host token": a full session may enrol (item 3).
  - **[ADR-025](ADR-025-passkeys.md) decision 2:** an operator's first second factor no longer needs a host setup token; the enrolled mark is no longer cleared only by `conchd operator recover`; and an operator may remove their own last factor, so the `409` no longer applies (item 3). The same goes for ADR-025's "Not amended" line keeping Q20, recover as the one path from enrolled to password-only.
  - **ADR-009 item 6:** operator sign-ins are no longer tab-scoped or 12-hour sessions.
  - **The "per-operator choice" rows** of ADR-012's and ADR-011's Alternatives, and the phone amendment's row "Password-only operator sign-in": reversed.
  - **The desktop and phone amendments:** their kept operator sign-in and decision B apply only on `required` servers. Elsewhere operators keep sign-ins as members do (item 1).
  - **The step-up amendment, whole:** its items 1–5, and with them the rule and route list of `recentAuthRoutes` and `TestRecentAuthClass`, apply only on `required` servers.
  - **The re-authentication class itself** (ADR-009's design §5.3, ADR-010's re-authentication, ADR-014's audit-export proof): no route of `recentAuthRoutes` asks anyone for a proof on a server that is not `required` (item 2).
  - **The password-only kept sign-in amendment above (#2989 P1):** withdrawn whole, before any of it shipped. `CONCHD_OPERATOR_KEEP_PASSWORD_ONLY`, the mint factor, the 5-failure rule and Q13–Q21 go with it.

### Context

Today every operator sign-in costs more than a member's. With `CONCHD_OPERATOR_TOTP=required`, the default on a normal server, an operator needs an authenticator code to sign in. The sign-in is a 12-hour session, tab-scoped in the browser and window-scoped on desktop, unless the operator ticks **Keep me signed in** on desktop or the Android release build. A kept sign-in lasts at most 30 days (14 on the phone), and needs a fresh password and code before most administration and before every approval decision. With `optional`, an operator without an authenticator skips the code but still gets the 12-hour session.

A member signs in with a password and gets a renewable credential with the lifetime of the invite they joined through, 90 days by default (`IssueLoginCredential`). The desktop saves it. A member who holds a delegated right is asked for the password again on the `reauthAlways` routes and, if not an owner, the audit export.

### Decision

1. **Operators sign in and stay signed in as members do.** Only password sign-in and the credential it yields change. Password sign-in works on every client: browser, desktop, Android and CLI. The operator gets the member's credential class, with the member's lifetime, and each client stores it as it stores a member's. There is no **Keep me signed in** box, no operator-only lifetime and no release-build-only rule.

   **Every other way to a credential still excludes operators.** Someone else must never be able to give themselves an operator's rights:
   - **sign-in links** stay members-only (decision D2's rule in `sign_in_links.go`: a leaked link must never be a way to an operator's rights);
   - **device links** stay members-only (`CreateDeviceLink`). An operator signs in on each device with the password;
   - **resets:** operator-issued reset links and the recovery-request queue (ADR-018 B-1) and email reset (ADR-018 B-3, Nick's Q4) still exclude operators. An operator recovers with a recovery code and their second factor (B-2), or on the host.

2. **No password prompts before administration, for anyone.** *(Nick, 2026-12-18.)* No route of `recentAuthRoutes` (`internal/server/routes.go`) asks a member or an operator for a recent-auth proof: not `reauthAlways`, `reauthOnOthers`, `reauthOperators`, `reauthOperatorsUnlessLimited`, nor the audit export (`reauthNonOwners`). **Approval decisions need no proof:** decision B goes.

   **Authorization is unchanged.** Every route still checks the caller's role, delegated rights (ADR-010, ADR-014) and, for approvals, the decider rules and gates. Every action is still audited.

   **The re-checks that remain**, for operators and members alike, each carried in the request itself:
   - the current password, to change the password, and also a current second factor from an operator who has enrolled one, as `ChangePassword` asks today;
   - the current password, to add a second factor (item 3);
   - the password and a current second factor (code or passkey), to remove two-factor (item 3).

   The proofs some store checks read outside `recentAuthRoutes` are unchanged: making a device link, changing a recovery email, and generating recovery codes (`GenerateRecoveryCodes`). For these, `POST /v1/reauth` and the clients' password prompt stay. Without them a stolen sign-in could mint recovery codes and keep the account.

3. **Two-factor is each operator's choice.** Settings offers **Set up two-factor (optional)**, never forced.
   - **Enrolling** a first second factor (code or passkey) works from a full session. The confirming request carries the current password itself; a live proof is not enough. Otherwise someone holding a stolen sign-in could add their own factor, lock the operator out and leave only host recovery. Confirming it revokes the operator's other sign-ins, all made with the password alone, keeps the session that confirmed it, sends the in-app notice and audits it.
   - **An enrolled operator** gives a current second factor at sign-in, as any two-factor works, when changing the password, and when removing it. Nowhere else.
   - **Removing it** needs the password and a current second factor (code or passkey) in the request itself. A live proof is not enough. The server removes every second factor (the authenticator and the passkeys confirmed for operator use), clears ADR-025's enrolled mark and the recovery codes, revokes the operator's other sign-ins (not script credentials), keeps the current session, sends the in-app notice and audits it.
   - `conchd operator recover` on the host still works.

4. **The host can bring back today's rules.** `CONCHD_OPERATOR_TOTP`:

   | Value | Meaning |
   | --- | --- |
   | empty, missing or `optional` | This amendment, on new and existing servers, normal and temporary |
   | `required` | Today's behaviour: codes at sign-in and step-up, 12-hour sessions, kept sign-ins, every `recentAuthRoutes` proof for members and operators as today, and decision B. ADR-025's enrolment and removal rules apply unchanged, so self-service first enrolment and removal are refused. Refused with `CONCHD_MODE=temporary`, as today. |
   | anything else | `conchd` refuses to start, as today |

   **Clients learn the rule before sign-in.** `GET /healthz` (public, `Health`) carries `operators_as_members: true` on a server that is not `required`, and omits it otherwise. The field is positive and omitted on purpose: an older server omits it, so clients keep today's operator rules there, and an old server never looks optional. whoami may mirror it. Web, desktop, Android and the CLI all read this one field.

   It is still read only from the environment at start, logged, stored in `server_mode` and audited when it changes. Switching to `required` ends every operator sign-in made under `optional` (ADR-012 item 4).
   - **On the upgrade,** a server with no line moves from `required` to `optional`. Kept sign-ins made with a second factor are not revoked (this was Q22 on the PR): the switch weakens nothing they rely on. Today `StartModeWithKeepSignIn` revokes every kept sign-in on any change of the setting, so that changes. A host who wants today's rules adds `CONCHD_OPERATOR_TOTP=required` before upgrading.
   - **The switch is audited with a count.** Operators who have a password and are not enrolled (no confirmed TOTP and no ADR-025 passkey-enrolled mark) are locked out under `required` today: an interrupted setup, a recovery not finished, or a member made an operator. After the switch each can sign in with the password. `conchd` logs and audits how many there are, and the release notes tell hosts to check that line and to demote, disable or recover any account they do not expect. Recovering one removes its password, so on every server mode nothing signs it in until the setup token is used ([#3175](https://github.com/njdaniel/conch/issues/3175)). Releases before that fix left the password in place, and on a server that is not `required` it still signed in; with those, demote or disable instead.

### Security considerations

An operator's password, or a stolen operator sign-in, is now full control of the server for as long as the sign-in lasts, as a member's is member access. With no prompts before administration, **anyone holding a live sign-in can use every right it carries without re-entering a password**: an operator's sign-in reaches all administration and every approval decision, and a member's reaches whatever rights were delegated to that member. An unlocked, unattended device is enough. Nick accepts this for this stage (2026-12-18). `required` is the way back, server by server.

| Risk | What still stands |
| --- | --- |
| A guessed, phished or reused password | The per-name and per-address sign-in lockout, Argon2id, the audit log, and two-factor for any operator who enrols |
| A stolen sign-in, or an unattended device | **Sign out everywhere**, revoke-all, disabling and the audit log. Changing the password, or adding or removing two-factor, still needs the password in the request, so a thief cannot take the account over for good. |
| A locked-out account opens on upgrade | The logged and audited count (item 4), and the release notes |
| Someone else gives themselves an operator's sign-in | Sign-in links, device links and resets still exclude operators (item 1). Adding a second factor needs the password in the request (item 3). |
| An unauthenticated scanner reads `operators_as_members` on `/healthz` and learns which servers let operators in with a password alone | **Accepted:** clients need it before sign-in (item 4). `required` omits the field. |
| A sensitive server | `CONCHD_OPERATOR_TOTP=required` |

### Consequences

Issues to file or rescope after Nick accepts:

- **Server:** #3093, rescoped, `approval-path`, merged by Nick, with a `security-reviewer` pass. It covers:
  - the default;
  - the member credential for operators;
  - the recent-auth gate admits everyone on a server that is not `required`, with `TestRecentAuthClass` run under both settings, and tests that each route's role and delegated-right checks still refuse callers without the right;
  - dropping decision B, with an end-to-end test of request → notify → resolve → audit for an operator deciding with no proof;
  - enrolling and removing two-factor, with the proof in the request;
  - in `mode.go`: keeping second-factor kept sign-ins on the switch to `optional`, and computing the count on that switch too (today it is computed only when password-only is not allowed), counting neither TOTP nor the passkey-enrolled mark;
  - tests that sign-in links, device links and resets still refuse operators.

  #3103's step-up items 1–3 apply only on `required` servers.
- **Schema,** through `schema-change`, with Nick's sign-off on any version bump: the additive `operators_as_members` field on `Health` (and its whoami mirror, if added), and the enrol and removal requests and responses.
- **Web, desktop, Android, CLI:** read `operators_as_members` from `/healthz`; store an operator's sign-in as a member's, and, outside `required`, drop the keep box, the code prompts and the re-authentication prompts for `recentAuthRoutes`. The password prompt for device links, recovery email and recovery codes stays (item 2). Settings gets enrol and remove. The desktop and Android changes touch sign-in, so they are labelled `approval-path`.
- **Docs:** `docs/deploy.md` and the release notes cover the new default, `required` as the way back, the line to add before upgrading, and the count to check.

## Amendment: Step-up for sensitive actions on every server, and operator sign-ins that last while used

- **Status:** Accepted 2026-12-24. Nick approved the amendment on PR #3305 and decided its questions Q1–Q8 the same day: Q1–Q7 as recommended, Q8 "swap silently". The text below follows those answers. Approval path: items 2 and 6.
- **Date:** 2026-12-24
- **Decider:** Nick (Tier-H)
- **Proposal:** Nick, 2026-12-24, on PR #2986: operators are never signed out while they use a server, and a code or passkey is asked only for sensitive admin actions, with one proof covering 10 minutes and up to 30 while they keep working, and a notice for every new operator sign-in. Asked whether to adopt this for operators on his optional servers, he answered "Adopt it (Recommended)". Earlier, on #2893 (2026-12-23): "as an operator I don't want to be kicked off. The extra security should only be for certain admin actions."
- **Amends:**
  - **The amendment "Operators sign in like members", item 2** ("No password prompts before administration, for anyone", and "Approval decisions need no proof: decision B goes"): **reversed** for the actions in item 1 below, on every server. Its "Amends" entries that confine the step-up amendment and the re-authentication class to `required` servers are reversed with it.
  - **The same amendment, item 1** ("each client stores it as it stores a member's"): an operator's browser sign-in moves to the cookie class of item 6, and operator sign-ins get the lapse windows of item 4 instead of the invite lifetime.
  - **The same amendment, item 3:** unchanged in its rules (the current password, and the factor where enrolled, in the request itself). Item 3 here only adds that such a request is its own proof.
  - **The step-up amendment, items 1, 2 and 5:** item 1's limited form (kept and app sessions only; design Q6 answer (a)) becomes answer (b): every operator member link needs a proof, from every human session. Item 2's owner exemption ends for every long-lived sign-in. Item 5's rule is restated in item 1 below and applies on every server. Its item 3 (the slide) applies on every server, unchanged. Its item 4 (desktop app-run scope) is unchanged.
  - **The phone amendment, decision B** (a proof for every approval decision from a kept sign-in): widened to every human session (item 2).
  - **The phone amendment, item 9** ("The phone browser stays excluded") and its Alternatives row "Keep in the phone browser too": superseded for the cookie class of item 6. Their reason, a bearer readable by script, does not apply to it.
  - **[ADR-009](../ADR-009-guests-and-open-joining.md) item 6** ("tab-scoped sessions"): an operator's browser sign-in outlives the tab, on servers that are not `required`.
  - **`internal/server/auth.go`'s rule that cookies are never consulted:** it holds for every route except the three named in item 6.
  - **Not amended:** `required` keeps today's classes (12-hour sessions, kept sign-ins, codes at sign-in). Items 1–3 and 5 apply there as well; items 4 and 6 do not (Q3). Sign-in links, device links and resets still exclude operators ("Operators sign in like members", item 1). Script credentials and agents stay outside the step-up class.

### Context

After "Operators sign in like members" (#3121, built in #3137), a server that is not `required` asks nobody for anything before administration. Two checks let everything through: `recentAuthGate` returns early when `operatorsAsMembers` is true (`internal/server/operator_auth.go:587`), and `requireKeptRecentAuthTx` (`internal/server/store/passwords.go:1473-1491`) returns nil for any credential that isn't kept, and for a kept one too where operators sign in as members. So on Nick's servers an unlocked, unattended device holding an operator sign-in can make links, change roles and permissions and decide every approval, including gated admin-door actions.

Three further gaps:

- **Operator browser bearers sit in `localStorage`** wherever operators sign in as members (`keepPlaceOf`, `web/src/api.ts:885`), readable by any script on the origin for the life of the sign-in.
- **No notice of a new operator sign-in** except on the kept path (`insertKeptOperatorSignInTx`, `internal/server/store/kept_sign_in.go:81`). A password-only or member-class operator sign-in tells nobody.
- **Long-lived sign-ins slip through two exemptions** written for 12-hour sessions: the owner's audit export (`reauthNonOwners`) and #2830's limited links (`reauthOperatorsUnlessLimited`) both test `!cred.Kept`, and a member-class operator credential is not kept.

Nick wants to stay signed in and be asked only before sensitive actions.

### Decision

1. **The step-up class, on every server, for human sessions.** Whether a request needs a proof depends on the caller's role and session, never on `CONCHD_OPERATOR_TOTP`. A *human session* is a credential made by signing in (`RequestCredential.Session`); script credentials and agents stay outside, as today, bounded by their manifests and the approval gate. The class is:
   1. **Every route in `recentAuthRoutes`** (`internal/server/routes.go:607-682`), each under its rule (`reauthAlways`, `reauthOnOthers`, `reauthOperators`, `reauthNonOwners`). `reauthNonOwners` exempts an owner only on a short-lived session (a `required` server's 12-hour operator session); on a **long-lived** sign-in (kept, or renewable) the owner needs a proof for `GET /v1/audit` and `GET /v1/audit/permissions`.
   2. **`POST /v1/approvals/{id}/decisions`** (item 2).
   3. **Operator member links, limited ones included,** and claiming a link request: `POST /v2/invites` from an operator and `POST /v2/invites/requests/{id}/claim`. `reauthOperatorsUnlessLimited` and its deferral (`proofDeferringRoutes`) go; the route becomes `reauthOperators`. A member's own links are unchanged.
   4. **The account's own security:** changing the password; enrolling, confirming and removing TOTP; generating recovery codes; setting or changing a recovery email; making a device link.
   5. **Registering and removing a passkey** (ADR-025).
   6. **Admin-door writes:** `POST /v1/admin/actions` and `POST /v1/admin/actions/{approval_id}/run` from a human session. The door dispatches through the guarded mux, so the dispatched route's own rule applies to the human's credential; a test pins that every catalog action whose REST route is in the class is refused to a human session without a proof, through the door as through REST.

   **Brakes never need a proof:** revoking a hook (`DELETE /v1/hooks/{id}`), closing a link (`DELETE /v1/invites/{id}`, `DELETE /v1/sign-in-links/mine/{id}`), pausing invites, and ending one's own sign-ins (`DELETE /v1/credentials/mine/{id}`, `DELETE /v1/credentials/current`, one's own sign-out everywhere).

   **The rule stays a rule:** a human session needs a proof for any route that creates a principal, credential, link, permit, passkey or hook; grants a right or access; removes or ends someone else; changes server policy; changes the account's own factors or recovery; or decides an approval. `recentAuthRoutes` and `TestRecentAuthClass` are its application and are kept in step with it; a new route joins the class by the rule, and the test fails the build when a route is in neither list.

2. **Approval decisions need a proof, from every human session.** `checkDeciderAuthorityTx` requires a standing proof on the deciding credential for every human session, kept or not, on every server, and slides it in the deciding transaction, as decision B does for kept sign-ins today. Authorization is unchanged: the decider rules and the gates of ADR-014's A2 still decide who may decide. Each decision's audit detail records the start time of the proof it was decided under, its factor and, for a passkey, the passkey's row id (ADR-025 decision 3). **This item is approval-path.**

3. **The proof.** A proof is one of:
   - the password and, where the person is enrolled, a current second factor (TOTP code or passkey);
   - a user-verifying passkey of the bearer's principal, alone (ADR-025 decision 1).

   An operator or member with no second factor proves with the password alone. A proof stands for **10 minutes**, slides on each admitted 2xx write or committed store check to now + 10 minutes, never past **30 minutes after it was made**, and is **bound to the one credential that made it** (the step-up amendment's item 3, unchanged, now on every server). Every existing clearing path clears it. A request that itself carries the password and the factor, as item 1.4's routes already require ("Operators sign in like members", item 3), is its own proof: it needs no standing one, and it writes one on its credential as `POST /v1/reauth` would. A sign-in that proved the proof's factors at that moment gets a proof at mint (Q2). A resume, a renewal, a restore or a desktop resume never makes, carries or extends one.

4. **Lapse: never signed out while in use.** On a server that is not `required`, an operator's sign-in lapses only after it goes unused:
   - **30 days** in a browser (the cookie class, item 6);
   - **90 days** on desktop and Android, and in the CLI.

   Each use moves the lapse forward. There is no hard limit (Q6). The client is the one the sign-in request declared, recorded on the credential at mint (the step-up amendment's item 1 already records it); a false claim only shortens or lengthens the window within these two values, and changes no right. Members keep the lifetime of the invite they joined through (unchanged). Revocation is unchanged: Your sign-ins, sign out everywhere, disable, a password change or reset, `conchd operator recover`, a switch to `required`.

5. **Every new operator sign-in leaves a notice.** Every credential minted for an operator by signing in, on every client and every path (password, password and factor, passkey, the browser class's mint, the desktop and Android hand-offs), writes an account notice in its minting transaction, naming the client and device name, never the token or the address. It is shown to the operator's other sessions; dismissing it from a long-lived sign-in needs a proof, as dismissing a kept-sign-in notice does today. The kept path's `operator_sign_in_kept` notice is folded into it. The notice kind is an additive schema value (through the `schema-change` skill).

6. **The browser: a `__Host-` cookie class for operators.** On a server that is not `required`, an operator's browser sign-in is held in a cookie that script cannot read, and exchanged for short bearers held in page memory:
   - **The cookie:** `__Host-conch-keep-<instance>=conch_keep_<family>.<secret>; Path=/; Secure; HttpOnly; SameSite=Strict; Max-Age=<30 days>`. `<instance>` is a random per-store id; `<family>` is a random handle fixed for the sign-in's life; `<secret>` is 32 random bytes, stored only as a hash. **`Max-Age` moves forward on each rotation,** so the cookie and the server's 30-day lapse end together.
   - **Not a bearer.** The kept browser credential's own token is never accepted as `Authorization: Bearer`.
   - **Exactly three routes touch the cookie:** the success branches of the sign-in steps that mint it (`POST /v1/login` for an operator who is not enrolled, `POST /v1/login/totp` and the passkey sign-in step for one who is) set it; `POST /v1/sign-ins/resume` reads, rotates and clears it, and in its swap branch (the upgrade, below) sets it once in exchange for a stored bearer. Every other route reads only `Authorization`, and a route-table test sends the cookie alone to every other route and expects 401.
   - **Minting** needs the password and, where enrolled, the second factor, or a user-verifying passkey: the same factors as a proof (item 3). The upgrade's swap, a branch of resume, is the one exception.
   - **Resume** answers a **one-hour access bearer**, non-renewable, which the page holds in memory only and never writes to `localStorage`, `sessionStorage`, IndexedDB, the Cache API or a URL. The access token resolves to its parent credential, with all of the parent's checks; long-lived connections opened with it close at its expiry.
   - **Rotation with replay detection.** Every resume issues a successor secret. A secret that is current, or an outstanding successor, is accepted; one retired in the last 60 seconds gets `409 resume_retry`; **any other secret under a live family is a replay**: the sign-in and its access tokens are revoked in the same transaction, the replay is audited and the operator gets an account notice.
   - **CSRF checks**, on each of the three routes, all required, failing closed: method POST with a JSON body; `Sec-Fetch-Site: same-origin`; `Origin` equal to `https://<Host>` (or `http://<Host>` on loopback only), never taken from `--allowed-origins`; a custom header `Conch-Keep: 1`; and `SameSite=Strict` on the cookie. A failed check on a mint gives no cookie: the sign-in answers as an ordinary 12-hour session in the tab, which also blocks login CSRF. On resume it is `403 resume_refused`.
   - **One host name, one conchd.** Keeping is refused when `Host` carries a port other than 443 (loopback excepted), or the configured LiveKit host equals the request's host. `docs/deploy.md` states that the host name serves nothing but this conchd.
   - **No box.** As for members ("Operators sign in like members", item 1), there is no Keep me signed in choice; item 5's notice and Your sign-ins are how a sign-in on a shared device is seen and ended.
   - **The upgrade: a silent swap (Q8).** When the class ships, the web client trades an operator's stored `localStorage` bearer for a cookie sign-in in the background, with no prompt. The trade is a branch of `POST /v1/sign-ins/resume`: with no cookie present, resume accepts the page's stored bearer in `Authorization` when it is a live, browser-declared operator sign-in that is not of the cookie class, on a server that is not `required`, under the CSRF checks and the Host rule above. In one transaction it sets the cookie, revokes the bearer and returns an access token, as any resume does. The page then deletes the bearer from `localStorage`. The swap is audited. It carries no proof and writes no item 5 notice, because it is not a new sign-in. A revoked bearer cannot swap again. When a swap is refused or fails, the page keeps its stored bearer, goes on using it and tries again on a later load. No operator signs in again because of the upgrade.
   - **What is left of the old bearers.** A client that has swapped holds no bearer. From the release that ships the class, a browser-declared operator sign-in that is not of the cookie class lapses after **30 days unused**, like a cookie sign-in (item 4), instead of at the invite lifetime. The server never stops renewing one that is in use, so an operator whose swap keeps failing is never signed out by it. One in a browser that never loads the new client lapses after 30 days unused. Nothing is revoked at the upgrade itself; each stored bearer is revoked only by its own swap, by the lapse or by the ordinary revocation paths.
   - **The mint and the swap are approval-path,** because the sign-in each makes may decide approvals.

7. **One-flow account setup across one's own servers (design C3).** The desktop composes public routes, server by server, under the owner's proof on each; no server trusts another. It:
   - **refuses** on a server where the name already exists, unless that principal id is already bound to a saved profile on this desktop for that server;
   - uses **a generated password per server** by default, never stored or shown, and warns before a password shared across servers is used;
   - records **a result per server** (made, refused and why, or failed at which step), shown at the end;
   - **disables a member it made when no password was set** on it (a later step failed), in the same run;
   - refuses a server reached over **plain `http`** except on loopback.

   The owner notice of design Q11 is **mandatory**: issuing a reset or first-password link for an account notifies the server's owners (Q5).

### Alternatives

| Choice | Reason |
| --- | --- |
| Keep #3121 item 2 (no prompts anywhere) | An unattended unlocked device, or a stolen bearer, is full control with no further check, approvals included. Nick asked for protection of "certain admin actions". |
| Step-up only on `required` servers | Nick's servers are the optional ones; the protection is wanted there. |
| A hard limit on browser sign-ins (14 or 30 days) | Nick: never signed out while in use. Rotation with replay detection, the notice and revocation bound a stolen cookie instead. |
| Keep operator browser bearers in `localStorage` (the interim of #3170) | Any script on the origin can copy a long-lived operator bearer and replay it for weeks. The cookie keeps the long-lived secret out of script's reach; only a one-hour bearer is readable. |
| A session cookie on every route | Every state-changing route becomes CSRF-exposed and cookie-authenticated sockets bring back cross-site WebSocket hijacking. The exchange keeps the cookie on three routes. |
| The hand-off from desktop to phone (#2893's option a2) | Not needed: the phone signs in with the password and the code or a passkey, and stays signed in. It can be added later on its own. |
| Code-only step-up | The device is often stolen with its security key; the password is the factor least likely to be with it (the step-up amendment's row). A user-verifying passkey is allowed because it checks a PIN or biometric. |
| Limited links stay proof-free from browser tabs (Q6 answer (a)) | Browser sign-ins are no longer tab-scoped; a long-lived one would make accounts that outlive its revocation. Answer (b) now. |

### Security considerations

| Risk | Effect of this amendment |
| --- | --- |
| An unattended unlocked device, or a stolen bearer, with no proof standing | **Narrower than #3121:** it can read, post, call and moderate as the person, but cannot make people, links or credentials, grant rights, change policy, change the account's factors, decide approvals or run admin-door actions without the password and factor. |
| A bearer stolen while a proof stands | Up to 30 minutes of continued use, bound to the one credential, cleared by every clearing path (as the step-up amendment). |
| A stolen browser cookie (profile copy, rooted phone) | Works until either copy rotates past the other; the next resume by the other side is a replay and ends the sign-in, with a notice. If the owner never returns, it lasts to the 30-day lapse. Not defended in v1 by key binding (a follow-up). |
| Script injected into the page | Can call resume and get one-hour bearers while it runs, and act within a proof the person has just made. Cannot read the cookie's secret, keep access after it stops beyond the hour, or make a proof itself. Under `script-src 'self'` and no `dangerouslySetInnerHTML`. |
| A `localStorage` bearer stolen before the upgrade, then swapped by the thief | No wider than the stolen bearer was: the swap makes no proof, so it unlocks nothing in the step-up class, and it revokes the bearer, so the owner's own swap fails and they sign in again, which shows the theft. Without the swap the stolen bearer lasts to its 30-day unused lapse, as today's does to its lifetime. |
| A sign-in nobody notices | Item 5's notice on every operator sign-in, and Your sign-ins. |
| A lasting window of 30 or 90 days unused | Longer than today's 12 hours. Accepted by Nick for staying signed in; the proof guards the sensitive actions. `required` is the way back, server by server. |
| An approval decided by whoever holds the device | Closed: every human decision needs a proof (item 2). |
| Agents | Unchanged. Their equivalent of step-up is the manifest and, for administration, the approval gate a proven human decides. |

### Consequences

- **Schema** (through `schema-change`; additive, so no version bump unless review says otherwise): the new account-notice kind; the resume request and response (`ResumeRequestV1`, `ResumeResponseV1`), which the swap branch uses too; the rebind request of `POST /v1/voice/rebind`, which moves a voice or DM call from one access token to the next; the `resume_refused` and `resume_retry` error codes; any whoami or credential-list fields the browser class needs. Golden fixtures in `pkg/schema/testdata/`, TypeScript regenerated.
- **Migration:** the access-token table; the family, current, successor and retired secret hashes on the kept browser row; the declared client on every operator sign-in (where not already stored).
- **Approval path:** items 2 and 6 (the mint and the swap), each with its end-to-end test, labelled `approval-path`, merged by Nick.
- **Tests:** `TestRecentAuthClass` under `optional` and `required`, with rows for short-lived and long-lived sign-ins (the owner audit export and limited links); the admin-door pin of item 1.6; the brakes admitted without a proof; a decision refused without a proof and admitted within one, with the proof's start time, factor and passkey in the audit; the notice on every sign-in path; the lapse moving on use and ending at 30 and 90 days; the cookie class's route-table, CSRF, rotation, replay and Host tests; resume's swap branch admitted once for a live non-cookie browser operator bearer with no cookie present, revoking it in the same transaction with no proof and no notice, and refused for any other credential and on `required`, with the page keeping its bearer and never prompting; the old bearers' 30-day unused lapse; C3's refusals.
- **Security review** for each implementation PR.
- **Docs:** `docs/deploy.md` (the one-host-name rule, the lapse windows, `required` as the way back); the release notes.

### Questions, decided by Nick (2026-12-24)

Q1–Q7 follow the recommendations ("go with recommendations for the waiting adrs"); Q8 is "swap silently". The text above follows each answer.

- **Q1. Who needs a proof to decide an approval?** (a) every human session, members who decide included; (b) operators, and anyone deciding a gated approval. **Decided: (a).** A decision is the approval loop's authority; the slide makes a queue of decisions one prompt, and a passkey makes it a touch.
- **Q2. Does a sign-in come with a proof?** **Decided: yes,** for 10 minutes, when the sign-in proved the proof's own factors at that moment (password and factor, or a UV passkey), so signing in to do one admin task asks once. Never on a resume, renewal, restore or desktop resume.
- **Q3. What does `required` keep?** **Decided:** its 12-hour sessions, kept sign-ins and codes at sign-in, unchanged, so Nick's test server keeps today's strict rules; items 1–3 and 5 apply there too (they are as strict or stricter); the cookie class (item 6) and lapse windows (item 4) do not, so its browser sign-ins stay tab-scoped.
- **Q4. Is a browser proof bound to the parent credential or to the one-hour access token?** **Decided: the parent.** Tabs share one access token, so binding to the token would add little against script in the page and would make every tab prompt separately.
- **Q5. Which owner notice is mandatory?** **Decided:** every reset or first-password link issued for an account notifies each owner other than the issuer, besides the target's own notice. It needs no record of whose secondary account is whose.
- **Q6. A hard limit on any operator sign-in?** **Decided: none,** per "never signed out while you use a server". The alternative, one year, was not taken.
- **Q7. Members onto the cookie class:** **Decided:** a follow-up issue after the operator class ships, under this same item 6, with no further ADR text: the class does not depend on role.
- **Q8. The operator bearers already in `localStorage` at the upgrade.** **Decided: swap silently.** The web client trades each stored operator bearer for a cookie sign-in in the background, with no prompt, through a branch of `POST /v1/sign-ins/resume`, then drops it; the swap revokes it (item 6, the upgrade). No operator signs in again because of the upgrade. A client that has swapped holds no bearer; one in a browser that never loads the new client lapses after 30 days unused. The server never stops renewing an old bearer that is in use. Nothing is revoked at the upgrade itself.
