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
    - on the host, `conchd operator recover`. This revokes every one of the operator's credentials and removes his authenticator, so he enrols again. It also ends his pending sign-ins, links and proofs, invalidates his recovery codes and prints a one-use setup token. It keeps his password, so where password-only is allowed his password alone signs him in until he enrols again.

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
