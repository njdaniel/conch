# Passkeys (WebAuthn): a second factor and a way to sign in

- **Status:** Revision 6 (2026-12-17); ADR-025 accepted by Nick on 2026-12-17. Design only: nothing here is implemented yet. The child issues are PK1–PK10, #3082–#3091.
- **Issue:** [#3035](https://github.com/njdaniel/conch/issues/3035), from recommendation R6 of the [Fluxer competitive analysis](../reviews/fluxer-competitive-analysis.md).
- **ADR:** ADR-025, *Passkeys as a second factor and a sign-in method* (Accepted by Nick on 2026-12-17, with the in-repo verifier), added in #3058.
- **Blocked by:** [#2989](https://github.com/njdaniel/conch/issues/2989) (persistent auth, P1) for implementation. The design runs in parallel.
- **Security review:** revision 1 got CHANGES REQUESTED on #3057 (M1–M9, S1–S8). The re-review of revision 2 resolved all but M8 and asked for R1 and notes N1–N6; revision 3 answered them. The second re-review resolved those and asked for R2 and pins P1–P4; revision 4 answered them. The third re-review approved revision 4 and asked for F1–F5 to be folded in; revision 5 did. The fourth re-review approved revision 5 with four precisions, T1–T4; revision 6 makes them. §14 maps every finding. It said they need no further round; Nick accepted ADR-025 on 2026-12-17.

## 1. Summary

| # | Question | Recommendation |
| --- | --- | --- |
| 1 | Role | **Both.** A passkey is a second factor beside TOTP, and, when the authenticator verified the user (`UV`), a sign-in on its own. A UV assertion is also a fresh step-up proof. Every assertion counts only for the principal it is bound to (§8.4). ADR-012's `required` comes to mean "a second factor: TOTP or a passkey". |
| 2 | Who | **Every person with a password:** owners, operators and members. Never guests, agents or script credentials. A member's passkeys are removed when they are promoted to operator or owner. The first client work targets operators. |
| 3 | Clients | **Browser:** native WebAuthn on the server's origin. **Desktop:** a hand-off to the system browser on all three platforms, UV required, returning only to the local machine (no typed code). **Android:** the same hand-off through a Custom Tab; native Credential Manager later and only for public servers. **CLI:** no ceremony in v1; a loopback hand-off later. |
| 4 | RP ID | A host setting, `CONCHD_PASSKEY_RP_ID`, off by default. It must be **the instance's exact host name**, never a parent domain, never an IP address. A domain change means enrolling again. IP-only servers have no passkeys. `.local` names are not supported. |
| 5 | Recovery | No new backup-code class. "Enrolled" and "usable" are separate: only `conchd operator recover` takes an operator from enrolled to password-only (ADR-012 Q20 stands). Removing a passkey ends what it made, including the passkeys registered under it. A member's reset removes their passkeys; a member's password change, and their own sign-out-everywhere, remove every passkey they do not keep by name, every time. A restore revokes every passkey. |
| 6 | Dependency | **A minimal in-repo verifier** (`internal/webauthn`): strict CBOR subset, COSE keys for ES256, EdDSA and RS256, attestation `none` only, no new module in `conchd`. A differential test against `go-webauthn` runs from a separate module. The library fallback is `github.com/go-webauthn/webauthn` v0.18.2 with a Go 1.26 bump. |
| 7 | Schema | Additive only: new passkey types, optional request fields, one optional field on `AuthStateV1`, one new `LoginNext` value sent only to clients that ask for it. **No version bump.** |
| 8 | Multi-community | Passkeys are **instance-account** factors, like TOTP in ADR-024's table. One RP ID per instance. Communities never add or remove them; a community's policy can require a second factor, which a passkey satisfies. |

## 2. Context

### 2.1 What exists

- **Passwords for every person** (ADR-009 item 5), Argon2id, with per-name and per-address windows (`internal/server/login.go`).
- **Operator TOTP** (ADR-009 item 6, ADR-012). An enrolled operator's `POST /v1/login` answers `next: totp` and a challenge bound to the keyed client address. `POST /v1/login/totp` completes it inside one IMMEDIATE transaction (`CompleteTOTPLogin` in [operator_auth.go](../../internal/server/store/operator_auth.go)). The first authenticator is enrolled only through a setup-scoped credential that a host-made setup token gives (review F7, [guests-and-accounts.md](guests-and-accounts.md) §5.2). A TOTP secret is deleted only by `RecoverOperator`; reset and disable leave it.
- **`CONCHD_OPERATOR_TOTP=required|optional`** ([ADR-012](../adr/ADR-012-optional-operator-totp.md) item 1). Under `optional`, an operator is asked for a code only when one is enrolled, and an operator with none gets a session for the password alone.
- **Kept operator sign-ins** on the desktop (30 days hard, 14 idle) and the Android app (14 / 7), minted only after the code step (ADR-012's desktop and phone amendments). The step-up amendment's rules: a kept sign-in never holds a proof by itself; `recentAuthRoutes`, every approval decision from a kept sign-in, operator member links from app sessions and an owner's audit export need a proof of the password and, if enrolled, a current code. The proof lasts 10 minutes and slides to a 30-minute cap. An ordinary operator session carries its sign-in proof and decides approvals without another.
- **The password-only kept class** of #2989 P1 (ADR-012's last amendment, Proposed): an operator with no authenticator may keep a desktop sign-in with the password alone, on servers whose host opts in. Confirming an authenticator revokes that operator's password-minted kept sign-ins. Its item 3 and Q20: **the one path from enrolled to password-only is `conchd operator recover`.**
- **Recovery** (ADR-018): operator-assisted reset links, recovery codes ([recovery_codes.go](../../internal/server/store/recovery_codes.go)), optional email, and host recovery. Links and email cannot target an operator. `conchd operator recover` ([cmd/conchd/operator.go](../../cmd/conchd/operator.go)) revokes every credential, removes the authenticator, invalidates recovery codes and prints a setup token. A restore deletes recovery-code sets so spent codes cannot return.
- **Sign-in on each client:** the browser posts the form itself ([SignIn.tsx](../../web/src/SignIn.tsx)). The desktop renderer runs at `conch-app://ui/` ([scheme.ts](../../desktop/main/scheme.ts)) and never sees a token: main makes every sign-in request (`signIn` in [ipc.ts](../../desktop/main/ipc.ts)). The CLI signs in with a password (and code) or a sign-in or device link (`conch login --link`, [internal/cli/auth.go](../../internal/cli/auth.go)). Device links are members-only (`ErrDeviceLinkNotAllowed`).
- **The web client's policies** ([static.go](../../internal/server/static.go)): `script-src 'self'`, `connect-src 'self'`, and a `Permissions-Policy` naming microphone, camera and display capture.

### 2.2 History

ADR-009's first draft was passkey-first: discoverable passkeys for members, `go-webauthn` v0.18.2 measured at twelve modules, RP ID and origin settings, the ceremonies and a `passkeys` table (commit `585319ef`, design §6). Nick chose passwords first (ADR-009 item 5: "No WebAuthn dependency … Passkeys/OIDC are deferred"). The sign-in-friction design (PR #2986, Q7, accepted 2026-12-16) asked for a separate WebAuthn track with its own ADR and a dependency decision. ADR-012's password-only amendment lists WebAuthn as the stronger alternative "for sensitive servers". This note reuses the first draft's ceremony and storage work where it still fits (including its binding and uniqueness rules, §8.4), and replaces its member-only scope, its library choice and its desktop assumption.

### 2.3 Facts this design rests on

| Fact | Source (read 2026-12-17) |
| --- | --- |
| An RP ID is a *valid domain string*. It must equal the caller origin's effective domain or be a registrable domain suffix of it. `create()` and `get()` throw `SecurityError` when the effective domain is not a valid domain ("Only the domain format of host is allowed here"), so an IP address cannot be an RP ID. | [WebAuthn Level 3](https://www.w3.org/TR/webauthn-3/), W3C Recommendation of 2026-08-25: Terminology (RP ID), §5.1.3 steps 6–8, §5.1.4 steps 5–7 |
| The API exists only in secure contexts: an `https` origin, or `http://localhost`. | WebAuthn L3 §5 and the RP ID terminology; [MDN, PublicKeyCredentialCreationOptions](https://developer.mozilla.org/en-US/docs/Web/API/PublicKeyCredentialCreationOptions) (last modified 2026-12-01) |
| Chromium refuses WebAuthn on a page with a TLS certificate error (since M110), except on `localhost`. A certificate the device already trusts works. | [Chromium, public-webauthn list, 2022-11](https://lists.w3.org/Archives/Public/public-webauthn/2022Nov/0135.html); [Chromium change "Skip TLS check in localhost"](https://chromium.googlesource.com/chromium/src/+/719ceecd0a7d7f7930d8361dccda2aee4e805229) |
| A `.local` RP ID is reported to fail in Chrome with `SecurityError`, because Chrome checks the RP ID against the Public Suffix List. | Secondary report ([gist](https://gist.github.com/o-az/8186cc726c1182776a1b039d408ad2b1)); the spike in child PK1 checks it |
| Related Origin Requests let one RP ID be used from other origins listed in `https://<rp-id>/.well-known/webauthn`. Chrome and Safari support it; Firefox support is unconfirmed; an unsupporting browser throws `SecurityError`. | WebAuthn L3 §5.11; [web.dev, Related Origin Requests](https://web.dev/articles/webauthn-related-origin-requests) |
| Electron's `app.configureWebAuthn` (macOS only) was added in Electron 45. Touch ID needs a `keychain-access-groups` entitlement and stores device-bound keys. System passkeys (`platformPasskeys`) need the `com.apple.developer.associated-domains` entitlement with `webcredentials:<domain>` for each RP domain, a provisioning profile, a signed app and an `apple-app-site-association` file on the RP's server. Until it is called, platform authenticators are unavailable. | [Electron, app API](https://www.electronjs.org/docs/latest/api/app) (read 2026-12-17) |
| Conch's desktop pins Electron 44.10.0. | [desktop/package.json](../../desktop/package.json) |
| Android Credential Manager passkeys need a Digital Asset Links file at `https://<domain>/.well-known/assetlinks.json` with `delegate_permission/common.get_login_creds`, served `200 application/json` without redirects, and retrievable by Google. An app's origin in `clientDataJSON` is `android:apk-key-hash:<base64url SHA-256 of the signing certificate>`. Android 9 (API 28) or later. | [Credential Manager prerequisites](https://developer.android.com/identity/credential-manager/prerequisites); [Create a passkey](https://developer.android.com/identity/passkeys/create-passkeys) (both read 2026-12-17) |
| `github.com/go-webauthn/webauthn` v0.18.2 (2026-09-19) declares `go 1.26.0`; v0.18.0 declares `go 1.25.0`. Its direct requirements include `fxamacker/cbor/v2`, `go-webauthn/x`, `golang-jwt/jwt/v5`, `google/go-tpm`, `tinylib/msgp` and `go-viper/mapstructure/v2`. OSV lists no advisory for it or for `fxamacker/cbor/v2`. | The module proxy's `.mod` files and `api.osv.dev`, queried 2026-12-17 |
| With attestation `none`, the UV and BE/BS flags are the authenticator's own report. Nothing proves which authenticator, or which kind, set them. | WebAuthn L3 §6.1 (flags) and §5.4.7 (attestation conveyance) |

## 3. Question 1: the role

### 3.1 Recommendation: both, with user verification deciding which

A passkey assertion proves possession of a key bound to this server's RP ID, and the browser binds it to the origin, so it cannot be phished to another site. When the authenticator also sets the **UV** flag (it checked a PIN or biometric), the assertion proves a second factor of its own. Conch uses that line:

| Assertion | Counts as | Where |
| --- | --- | --- |
| UP only (a touch, no PIN) | **A second factor**, in place of a TOTP code, after the password | the code step of sign-in, re-authentication with the password, recovery-code redemption for operators |
| UP + UV | **A complete sign-in**, and a complete step-up proof | "Sign in with a passkey" with no name or password; the re-authentication prompt; both desktop hand-off purposes; the code step as well |

The server reads UV from the authenticator data's flags, never from what it asked for. It asks for `userVerification: "required"` on the passwordless path, the stand-alone step-up and every hand-off, and `"preferred"` for the second-factor path, so a plain security key still works there.

**In every role an assertion counts only for the principal it is bound to** (§8.4): the passkey must be one of that principal's own. Only passwordless sign-in learns the principal from the passkey.

**UV is self-reported** (§2.3). Under attestation `none`, a password-manager extension may set UV for a click on an unlocked vault, and a synced passkey puts its sync account (and that account's recovery) into an operator's chain of trust. §11 and Q15 put both residuals in front of Nick, with a possible later host option to require device-bound passkeys (BE=0) for an operator's stand-alone sign-in and step-up.

### 3.2 How it fits ADR-012

**Two predicates, named.** Every rule below says which one it reads.

- **Enrolled** (operators): the operator has a confirmed TOTP, or `principals.passkey_enrolled_at` is set. The mark is set in the transaction that confirms an operator's first passkey (on a setup-scoped credential, F7) and **is cleared only by `conchd operator recover`**, whatever happens to the passkey rows. Being enrolled decides whether a second factor is demanded at sign-in, and makes `passwordOnlyOperatorTx` and the password-only branch of `handleLogin` false.
- **Usable:** a confirmed TOTP, or a passkey that is live (not removed), has an `rp_id` equal to the configured one, and is `operator_confirmed` (§4). It decides the lock-out guard, what the second-factor step offers and what clients show.
- **Setup unfinished:** an operator who is enrolled with nothing usable. They cannot sign in (the password branch answers as `loginReasonSetupIncomplete` does today), and `IssueSetupToken` treats their setup as incomplete, so the host can hand them a setup token to enrol again. Only `operator recover` clears the enrolled mark, so **no path except the host command takes an operator from enrolled to password-only**. ADR-012 item 3 and Q20 of its password-only amendment stand unamended.

The rules:

- **"Second factor" replaces "authenticator"** in ADR-012 items 1–5 and in every amendment: TOTP or a passkey. `CONCHD_OPERATOR_TOTP` keeps its name and values. `required`: an operator needs a usable second factor to sign in at all. `optional`: an operator who is enrolled is asked for one; one who is not gets today's password-only behaviour.
- **An enrolled operator** is answered with a second-factor step at `POST /v1/login`, as an enrolled TOTP operator is today. The step names which usable factors the account has. The client offers each. A client that did not declare passkey support, facing an account whose only usable factor is a passkey, gets `401 second_factor_unsupported`, never a session (§9.2).
- **A UV passkey sign-in satisfies `required`** for operators and owners, alone.
- **The first second factor of an operator is enrolled only through the host** (review F7 stands). A passkey can be the first: the setup page, on a setup-scoped credential, offers "Add a passkey" beside the authenticator app. Further passkeys need a full session and a fresh two-factor proof (password and a usable factor, or a UV passkey).
- **Removing an operator's passkeys:**
  - **By the operator:** refused with `409 passkey_last_factor` when it would leave them no usable factor, under either policy. §9.4 says the same. The refusal's message names the way out for a lost or stolen passkey: an owner's removal, or `conchd operator recover` on the host.
  - **Both guards read the state after the chain** (P1). One removal can take several passkeys (§7.1). The `409` and the last-owner guard are decided, in the removing transaction, on what would remain **after** the chain is followed, not on the named row alone. So an operator who removes a parent whose child is their only other factor gets `409` and nothing changes.
  - **By an owner** (containment): allowed even for the last one. The operator then has nothing usable and is setup unfinished until the host re-enrols them. They never become password-only. Undoing it takes the host, where undoing a disable takes any owner; it needs a proof, is audited and noticed, and the **last-owner guard applies**, decided after the chain is followed: an owner cannot remove the last usable factor of the last owner who could sign in. Its refusal names `conchd operator recover` as the host's way out.
- **Disable and hide keep passkeys**, as they keep TOTP today. A disabled operator cannot sign in anyway; on enable, their passkeys and the enrolled mark are as they were. (An operator's recovery-code reset removes every passkey registered on a password-and-code proof, and a member's reset removes all their passkeys: §7.1.)
- **The lock-out guard** (ADR-012 item 3) counts an owner as able to sign in when they have a password and a usable factor, or a usable UV-capable passkey. **Its password-only clause changes:** while password-only is allowed, it counts an owner with a password only when that owner is **not enrolled**. An owner who is enrolled with nothing usable is setup unfinished and cannot sign in, whatever the policy. This is the one change to ADR-012 item 3 (ADR-025 lists it under Amends); the password-only amendment's item 3 (Q20) is unchanged.
- **Turning password-only off** (ADR-012 item 4) warns about owners and operators with *no usable second factor*.
- **Kept sign-ins** (desktop and phone amendments) may be minted after any two-factor sign-in: password and code, password and passkey, or a UV passkey. The desktop path runs through the hand-off of §5.3.
- **#2989's password-only kept class:** an operator's first passkey revokes that operator's password-minted kept sign-ins in the same transaction, as `ConfirmTOTP` does. The mint-factor column gains `passkey` and `passkey_uv`.
- **Failures count once.** A refused passkey at the second-factor step counts as one of the pending login's attempts and against the name's window (ADR-009 review F2), so switching between code and passkey buys no extra guesses.

### 3.3 Step-up

The step-up amendment's item 5 is unchanged in scope. What changes is what a proof is:

| Proof | Accepted for |
| --- | --- |
| Password + TOTP code (today) | everything in the step-up class |
| Password + passkey (UP) of the bearer's principal | everything in the step-up class |
| **A UV passkey of the bearer's principal, alone** | everything in the step-up class |
| A UP-only passkey alone | **nothing**. The step-up amendment rejected code-only step-up because a thief with the laptop often has the key too. A key without a PIN is in the same bag. |
| Password alone | only where ADR-012 and #2989 already allow it (not enrolled) |

The proof is bound to the credential that made it, lasts 10 minutes and slides to 30, exactly as today. The credential records the proof's factor and, for a passkey, the passkey's row id (`recent_auth_passkey_id`). Every clearing path of the step-up amendment's item 3 clears that column in the same statement as `recent_auth_until` and `recent_auth_since`. Removing a passkey clears every proof it made (§7.1).

Each approval decision's audit detail records the proof's factor and, for a passkey, its row id, so a resolution names the authenticator.

**Approval path (M9).** A decision is made either by an ordinary operator session, which carries its sign-in proof, or by a kept sign-in holding a step-up proof (phone amendment, decision B). So every change that adds a way to **write a proof** or to **mint a session that can decide** touches the approval path:

- PK4: a passkey sign-in mints ordinary operator sessions that decide;
- PK5: `POST /v1/reauth` with a passkey writes a proof;
- PK7: the desktop hand-off's `sign_in` and `reauth` redeems mint a deciding session and write a proof. On the desktop, where kept sign-ins live, this is the only way a passkey proof is made;
- PK9: the phone hand-off, for the same reasons.

Each of these PRs is labelled `approval-path`, carries its own request → notify → resolve → audit tests (§13 lists the cases), and Nick merges it.

### 3.4 Alternatives

| Choice | Why not |
| --- | --- |
| Second factor only | Loses the convenience case: a touch with a PIN signs in, with no typed password to phish or reuse. |
| Passwordless only | Every client without WebAuthn (the CLI, IP-only servers) would lose sign-in. |
| Remove the password once a passkey exists | Out of scope for v1. The password is the recovery path and the CLI's way in. A later issue can offer it. |
| Count any passkey assertion as a full proof | A UP-only key and the laptop are stolen together; see the step-up amendment's reasoning. |
| Let removal of the last passkey make an operator password-only | It would add non-host paths from enrolled to password-only, against ADR-012 Q20. The enrolled mark keeps it to `operator recover`. |

## 4. Question 2: who

**Recommendation: every human principal with a password: owners, operators and members.**

- **Members** gain a phishing-resistant way to sign in. Members have no second-factor requirement today, so for them a passkey is a sign-in method, not an MFA rule: a member's password alone still signs them in, and that password can still be phished. Member MFA ("require my passkey") is a separate, later question.
- **Operators and owners** get the second-factor and step-up rules of §3. They are the first client target: Nick's daily account is an operator with a YubiKey (sign-in friction, #2986). An operator who keeps TOTP beside a passkey can still be phished through the code; "enrol two" (§7.1) therefore prefers a second passkey.
- **Guests** never (ADR-009 item 3: no durable credentials; a visit cannot be recovered).
- **Agents and script credentials** never. Agents do not sign in with a password, and their equivalent of step-up is the manifest and the approval gate (step-up amendment, item 5). Nothing here narrows what an agent may do.

**Promotion (M3).** A member may add a passkey with a password proof, which a password thief can also do. So in `setRoleTx`, **promotion of a member to operator or owner removes every passkey of the account** in the same transaction, audited `passkey_removed reason=promoted`, with an account notice. The new operator is then not enrolled, and F7 applies as for any new operator: on a `required` server they sign in only after the host's setup token, where they may add a passkey again. Each passkey row also carries `operator_confirmed`: true only for a passkey registered on a setup-scoped credential or by an enrolled operator with a two-factor proof. Only `operator_confirmed` passkeys are usable for an operator (§3.2), so a row that escaped removal through a race or a bug still never counts. **Setting the owner mark on an existing operator keeps their `operator_confirmed` passkeys**, as it keeps TOTP: M3's reason (a passkey a thief added on a password proof) does not apply to them, and removing them would lock a passkey-only operator out at the moment they become an owner. Demotion keeps passkeys. Demoting and promoting again is a member promotion, and removes them.

**Why not operators only first:** the server work is the same for every account, and splitting it means a second schema and route review later. Members are the larger phishing target on open servers. The client order (§13) still puts operators first.

**Removing someone else's passkey.** An operator with `act_as_members` and a fresh proof may *remove* (never add) a member's passkeys, as recovery help; only an owner may act on an owner or operator (with §3.2's containment rule). Each removal is audited, leaves an account notice and ends what the passkey made (§7.1).

## 5. Question 3: clients

### 5.1 Browser (`web/`)

- The ceremony runs in the page at `https://<host>/app/`, the RP ID's own origin. `navigator.credentials` is not governed by `connect-src` or `script-src`, so the CSP needs no change and no inline script.
- **`Permissions-Policy`:** add `publickey-credentials-get=(self), publickey-credentials-create=(self)` to the web client's policy, and `=()` for both to `denyPermissionsPolicy`, so the API is explicit, like the media features.
- The browser converts the server's options with `PublicKeyCredential.parseCreationOptionsFromJSON` / `parseRequestOptionsFromJSON` and `toJSON()` where the browser has them (WebAuthn L3's JSON serialization methods), with a small hand-written base64url fallback for older browsers. No library.
- **Where it shows:** "Sign in with a passkey" on the sign-in form, and the passkey choice in the second-factor step; **Your passkeys** in Settings (add, rename, remove, each "added from \<sign-in\> on \<date\>"); the passkey option in `Reauth.tsx`; the keep list of §7.1 on the password-change and sign-out-everywhere forms. Conditional mediation (passkeys in the name field's autofill) is optional polish.
- Shown only when `GET /v1/join` (or `/healthz`) says passkeys are on **and** `window.isSecureContext` and `PublicKeyCredential` exist. Otherwise one line says why: "Passkeys need this server's https address."

### 5.2 Desktop: why not in Electron

The renderer's origin is `conch-app://ui`, not the server's. No RP ID that names the server is a registrable suffix of `ui`, so `create()` and `get()` from the renderer cannot use the server's RP ID. The alternatives inside Electron:

| Option | Problem |
| --- | --- |
| Renderer WebAuthn with the server's RP ID | Refused by the RP ID rule (§2.3). |
| A separate `BrowserWindow` loading `https://<server>/…` | Puts remote content in the app, which the desktop's model (packaged UI only, main makes every request; [linux-desktop.md](linux-desktop.md) §3) rules out. It would still lack the platform authenticators below. |
| macOS: `app.configureWebAuthn` | Needs Electron 45 (Conch pins 44.10.0). System passkeys need an associated-domains entitlement naming **each server's domain at build time**, impossible for self-hosted servers. Touch ID works without it but makes device-bound keys only that Conch's renderer still cannot use for the server's RP ID. |
| Linux: Chromium in Electron | No platform authenticator; USB security keys only (reported). |
| Windows: `webauthn.dll` through Chromium | Same origin problem as the first row. |

### 5.3 Desktop: recommendation, a hand-off to the system browser

The pattern of OAuth for native apps (RFC 8252) with PKCE (RFC 7636): main opens the server's own page in the person's default browser, the ceremony runs there on the real origin, and the result comes back **to the same machine only**, bound to a secret only main holds.

**Purposes, and UV.** A hand-off carries no password, so both of its purposes are passkey-alone and **both require UV**:

- `sign_in`: a UV passkey sign-in (§3.1). The principal comes from the passkey (§8.4).
- `reauth`: a step-up proof for the bearer that began it. The passkey must be one of that bearer's principal's own.

A UP-only assertion on a hand-off is `passkey_invalid`. A desktop operator whose key has no PIN uses TOTP on the desktop, or sets a PIN on the key (FIDO2 security keys support one). A third purpose that carries the pending-login challenge after main has verified the password is possible later; it is not in v1.

**Steps:**

1. **Begin (main).** For each hand-off, main makes a fresh 32-byte verifier from `crypto/rand` and sends `POST /v1/passkeys/handoffs` with `purpose`, `code_challenge` (SHA-256 of the verifier, `S256` only), `return` (`link` or `loopback` with a port, below), and for a sign-in `client: "desktop"`, `device_name` and `keep` (main supplies these only after `operatorKeepAvailable()`, as for `loginTotp` today). A `reauth` hand-off is sent with the desktop's bearer. The server stores the hand-off (5 minutes, in memory, capped per address and in total), with the keyed client address, and answers its id (at least 128 bits from `crypto/rand`) and expiry. Main holds **one pending hand-off per profile**.
2. **Open.** Main builds the URL itself, from the **profile's own origin** (port included) and the validated id: `<origin>/app/passkey#handoff=<id>`. It never opens a URL the server supplied. The id is in the fragment, out of server logs.
3. **Ceremony (browser).** The page says "Sign in to the Conch app on \<device name\>, started at \<time\>. Continue only if you started this in the app just now." It always runs a fresh ceremony naming the hand-off, never completing from an existing browser session or cookie (should #2894's kept browser sign-in land). The server verifies the assertion under §8.4, requires UV, and **refuses a hand-off completed from a different keyed client address than it began from** (the pending-login rule of review F14, a /64 for IPv6). There is no relaxed path: a mismatch is refused with a line that says to try again on the same network. The signature counter is checked and written **here, when the ceremony completes**, not at redeem. On success the server records, on the hand-off, the principal, the passkey row id, UV, the time and the principal's authentication generation, and answers a one-use return code (at least 128 bits from `crypto/rand`).
4. **Return.** The page sends the code only to the local machine:
   - `link`: it navigates to `conch://passkey?handoff=<id>&code=<code>`. Conch already registers the `conch:` scheme for invites ([invites.ts](../../desktop/main/invites.ts)).
   - `loopback`: where main cannot rely on the link (no registered handler), it listens on `http://127.0.0.1:<port>/conch-passkey-return` and the page navigates there. The server accepts only a port from 1024 to 65535 in `return`, uses that one fixed path, and builds no other destination. Any local page can reach the port, so main's listener **ignores every request that does not name its pending hand-off** (and its code's shape), answers it nothing useful, and **does not close on the first request it sees**; it closes when its own hand-off returns or expires.

   **No typed code in v1.** The page never shows the return code. A code a person can read out is the device-code weakness this design avoids (§11).
5. **Redeem (main).** `POST /v1/passkeys/handoffs/{id}/redeem` to the origin that issued the hand-off, with the return code and the verifier, compared in constant time. The hand-off is destroyed after the first success or after **3 wrong redeems**, whichever comes first. Inside the IMMEDIATE transaction that mints, the server re-checks (M5): the principal is still a person, enabled, not hidden, of the same role class and the same authentication generation; the passkey is still live and usable (and `operator_confirmed` for an operator); the policy that allowed it is unchanged. Anything else is `ErrLoginStale` with nothing written. A `reauth` redeem must present the bearer that began the hand-off; the proof is written only then, timed from the assertion. A sign-in answers `LoginResponseV1` (kept when asked and allowed); a re-authentication answers `ReauthResponseV1`. Main seals a kept credential under the desktop amendment's rules, unchanged.

**Main ignores what it did not start.** Any web page can open a `conch://passkey` link. Main acts on one only when its id names main's own pending hand-off for that profile, and otherwise drops it with no request.

**Why it is not phishable as a device code is.** In device-code phishing, the attacker starts the flow and lures the victim to finish it. Here the attacker holds the verifier but never receives the return code: it goes to the victim's own machine, by link or loopback, never to a screen. The address binding refuses a victim finishing elsewhere. Guessing the code against an attacker-started hand-off is bounded by its 128 bits and the three-redeem cap.

**What it gains:** one path on Linux (including under XWayland, since the ceremony is the browser's), Windows and macOS. Every authenticator the browser supports works: security keys, Windows Hello, iCloud Keychain, password managers, and a phone over the hybrid transport. No new Electron capability, entitlement or native module.

**Measured in the spike (PK1):** how often a dual-stack machine sends the browser's and main's requests from different keyed addresses. If it is common, Nick decides between accepting those refusals and a different binding; the address check is never dropped silently.

### 5.4 Android (#2755, #2857)

- **v1: the same hand-off**, opened in a Custom Tab, returning through the app's `conch:` link, with the rules of §5.3 (UV, no typed code, re-check at redeem). It works for any server the phone can reach over trusted `https`, and needs no server file or Google lookup. It mints sessions and proofs, so its child (PK9) is approval-path.
- **Native Credential Manager: later, opt-in, public servers only.** It needs `assetlinks.json` with the release certificate's fingerprint on every server, retrievable by Google, and the server must accept the `android:apk-key-hash:` origin. `conchd` could serve the file itself (the release fingerprint is public) behind a host setting, and accept that origin only for the release certificate (never the public debug keystore; phone amendment item 3). It is a separate child, after the hand-off.
- Kept phone sign-ins: a passkey sign-in counts as the two factors the phone amendment requires at mint.

### 5.5 CLI

- **v1: no ceremony.** A terminal has no WebAuthn API. Management has parity (ADR-001): `conch passkeys list|rename|remove`, and the CLI's re-authentication accepts only password and code.
- **Who loses what:** a member signs in with the password or a device link, as today. An operator whose only usable factor is a passkey **cannot sign in with the CLI** until the loopback hand-off ships; `conch login` says so and suggests enrolling TOTP as well. It does not suggest a script credential, which sits outside the step-up class.
- **Later (PK8):** the §5.3 hand-off with the loopback return. The server routes are the same.

## 6. Question 4: RP ID and origins

### 6.1 Settings

- **`CONCHD_PASSKEY_RP_ID`** (flag `--passkey-rp-id`): the host name people reach this instance at. Empty means passkeys are **off**: the routes answer `503 passkeys_unavailable`, `GET /v1/join` says `passkeys: false`, clients hide the buttons.
- **`CONCHD_PASSKEY_ORIGIN`**: the one origin accepted in `clientDataJSON` in v1. Default `https://<rp-id>`. An origin on a port other than 443 names it. `http://localhost:<port>` only when the RP ID is `localhost` (development).
- Both are **normalised at start** to the browser's serialisation: lower case, IDNA A-labels, no default port, no trailing dot. The stored and compared values are the normalised ones.
- Read at start only, logged on a line of their own, and recorded in the store so a change is audited, like `CONCHD_OPERATOR_TOTP`.
- **Never derived from the `Host` header.** A header-derived RP ID follows whatever a proxy forwards.
- Every passkey and hand-off route goes through `passwordRoute` (`login.go`), so none runs where the client address would be a proxy's.

### 6.2 Rules enforced at start

`conchd` refuses to start when:

1. the RP ID is an IP literal, or a name a URL parser reads as IPv4 (`127.1`, `0x7f.0.0.1`), or has a scheme, port, path or trailing dot, or is a single label other than `localhost`;
2. the origin's host is not **exactly** the RP ID. The spec allows a parent domain as RP ID; Conch does not. Several instances often run as subdomains of one domain (`a.example.com`, `b.example.com`). With RP ID `example.com`, a page on any of them could request assertions for passkeys registered on the others, so a compromised or malicious instance could sign in to its sibling. Exact host keeps "servers never trust each other" (#2986 §3);
3. the origin is `http` and the RP ID is not `localhost`;
4. a related-origins setting is given (not supported in v1, §6.4).

Every check of an assertion compares the RP ID hash in authenticator data with SHA-256 of the configured RP ID, and `clientDataJSON.origin` with the configured origin **exactly**, byte for byte (scheme, host and port; no subdomain matching, no prefix matching). The webauthn-rs advisory [GHSA-22w3-693w-x895](https://osv.dev/vulnerability/GHSA-22w3-693w-x895) (2026) is an example of the subdomain-matching mistake.

`conchd` answers **404 at `/.well-known/webauthn`**, tested, so no fallback handler (the web client's, say) ever serves a related-origins document.

### 6.3 Deployments

| Deployment | Passkeys |
| --- | --- |
| `https://chat.example.com` behind Caddy (the documented deployment) | Yes, RP ID `chat.example.com`. |
| `http://localhost:8080` (development) | Yes, RP ID `localhost`. |
| A bare IP, any scheme | **No.** The spec forbids an IP RP ID. Clients hide passkeys and say why. Password and TOTP work as today. |
| `http://` on a LAN name | **No**: not a secure context. |
| `https://conch.local` or another private name with a certificate the devices trust | **Not supported.** Chrome is reported to refuse `.local`; Chromium refuses a certificate error. `conchd` starts (the name is valid) but logs a warning; `docs/deploy.md` says to use a real domain, such as a subdomain of one the host owns with a DNS-validated certificate. |
| Several instances on one domain's subdomains | Yes, each with its own exact RP ID. Passkeys of one never work on another. |
| **Several instances on one host name, at different ports** (`https://h.example.com` and `https://h.example.com:8443`) | They share the RP ID `h.example.com`: a browser lets either page ask for the other's passkeys. **The exact origin check is the only barrier**, and it holds only while both instances check it. `docs/deploy.md` says not to do this; PK1 has a refusal row for the other port. |
| **Another site on a subdomain of the instance's host** (`https://x.chat.example.com` beside `chat.example.com`) | A page there may use RP ID `chat.example.com` and ask for the instance's passkeys. Again **the exact origin check is the only barrier**. `docs/deploy.md` says not to host anything else under the instance's name; PK1 has a refusal row for a child subdomain. |

### 6.4 When the domain changes

A passkey belongs to its RP ID forever. **Recommendation: enrol again.**

- `conchd` stores the RP ID on each passkey row. At start with a different RP ID it keeps the old rows, which are no longer **usable** (§3.2), audits the count, and logs which owners and operators are left **with nothing usable**. Those operators are still **enrolled**, so they are setup unfinished, never password-only. `conchd` does not refuse to start: the host is moving the server, and `conchd operator setup` re-enrols those operators.
- Members sign in with the password. Operators sign in with password and TOTP if they have it, otherwise through host setup. Then they add passkeys on the new domain.
- An RP-ID change does not revoke what the old passkeys made (§7.1's removal rule is for removal, not for a change).
- **Related Origin Requests (later, optional):** keep the old RP ID and list the new origin at `https://<old-domain>/.well-known/webauthn`. It needs the old domain to stay served, works in Chrome and Safari only, and an unsupporting browser fails with `SecurityError`. Not worth the setting in v1; a follow-up if a real move needs it.
- Moving back makes the old rows usable again (they were never deleted).

## 7. Question 5: recovery

### 7.1 Recommendations

- **No new "backup codes".** Fluxer's backup codes are second-factor bypass codes, which would be a second password. Conch already has ADR-018 recovery codes (reset the password) and host recovery (reset the second factor). Adding a third class adds a secret to guard and a flow to test for little gain on self-hosted servers whose host can always recover.
- **Enrol two.** When an operator adds their first second factor, the page asks them to add another, preferring a second passkey over TOTP (TOTP can be phished). **The second passkey is registered on the same setup-scoped credential**, so it is a second root (`registered_with: setup`, no parent), not a child of the first: either can later be removed alone.
  - **The setup credential after the first factor (F2).** Today it is revoked in the transaction that completes setup, which stops it replacing the password again (#709). Here it outlives the first factor, pinned as `setupTOTPOnlyRoutes` does today (`internal/server/routes.go`): once a password is set **and** the first factor is confirmed, **whichever comes second** (the server supports both orders today), it is narrowed, in that second transaction, to whoami, passkey registration and its own sign-out, and loses `POST /v1/password/mine`. So the password-setting transaction narrows it when the factor came first, and it can never set the password a second time (T1). It registers **at most one more passkey**, and it ends in that registration's transaction, on Skip, or at its existing 15-minute expiry, which is not extended. This matters because it needs no factor, and what it registers is a setup root, the class no password change, sign-out or reset removes. **Your passkeys** shows a warning while an operator has exactly one usable factor.
  - **What follows from the chain (P1):** a passkey-only operator who has only one root can never drop that first passkey themself, because every later passkey descends from it and the guard reads the state after the chain. Lost or stolen, it stays live until an owner removes it (the operator is then setup unfinished) or the host runs `conchd operator recover`. Two roots at setup avoid that.
- **Removing a passkey ends what it made (M7).** Credentials record the passkey that minted them (`credentials.minted_by_passkey_id`), and proofs record theirs (`recent_auth_passkey_id`, §3.3). Removing a passkey, by anyone and for any reason, revokes every credential it minted and clears every proof it made, in the same transaction, audited with the counts. Kept sign-ins included. **It also removes every passkey registered under it** (R1 c): each passkey row records `registered_by_passkey_id`, its **parent**, and removal follows that chain transitively, revoking and clearing what each removed passkey made, in the same transaction. So a thief who used a stolen key and its PIN to register their own passkey loses it when the stolen one is removed, operators included. The removal's response and notice list every passkey it took.
  - **The parent (P3):** the passkey in the **proof** that authorised the registration (a UV passkey proof, or a password-and-passkey proof, records its passkey); if the proof has none, the passkey that **minted the session**; otherwise null (a password-and-code proof on a session minted without a passkey, or setup). The proof wins over the session when they differ, because the proof is what authorised the registration: it is the fresh act the registering transaction checks, while the session may be hours old. R2's rule below reads this column.
  - **Keep against the cascade (P3):** naming a child in `keep_passkeys` but not its parent removes both: the parent's removal takes the child, for any reason. The form shows each passkey's `registered_by`, so the person sees which keeps depend on which. A hand-off completed with it but not yet redeemed fails at redeem (§5.3 step 5).
- **Password change and sign-out-everywhere (M8, R1).** For a **member**, a password change and the account holder's **own** sign-out-everywhere (made from a `self_made` session, `credentials.self_made` in `store/provenance.go`, the same test registration uses; never a credential or sign-in link an `act_as_members` operator made for them) each remove **every passkey of the account not named in `keep_passkeys`, every time**. Nothing becomes exempt by its age, by the proof it was registered under, or by having been kept before: a passkey kept at one change must be named again at the next. The response lists what was removed. An old client or the CLI, which sends no list, removes them all. The form lists each passkey with its date and "added from" sign-in, unticked by default, so a passkey a thief labelled to look like the person's own is still dated and traced. (For a member every chain of passkeys starts at a password proof, so the registering proof tells the server nothing; revision 2's filters by proof class and by generation could be laundered, R1 a and b.)
  - **When passkeys were left (F4):** a sign-out-everywhere from a session that is not `self_made` removes no passkey, and its holder may be the real person (signed in by an operator's link, or on a credential from before the provenance migration). Its response says so: `passkeys_left: "not_self_made"` beside an empty removed list, so the client says that passkeys were not removed and points to a password change. An empty removed list alone never means "you had none". **`passkeys_left` is set from the caller's own session and own account only** (T2): a revoke-all on another principal, by a `manage_members` holder or the AI admin's `revoke_all_credentials`, answers identically whether or not the target has passkeys, so it never tells anyone which accounts have them.
  - **Sessions a person mints themself are `self_made` (F4):** the closed list in `internal/server/store/provenance.go`, which carries out the #2042 decision, gains two **newly minted** sessions: the passkey sign-in (PK4) and the hand-off's `sign_in` redeem (PK7, PK9). A `reauth` redeem writes a proof on an existing credential and changes no credential's provenance, as a rotation keeps it today (T3); the column otherwise defaults to "made by another". Without that, a passkey user's own sign-out would remove nothing and they could not add a passkey. It is safe: registration needs a `self_made` session, so an `act_as_members` operator can never add a passkey.
  - **Only the holder's own sign-out removes passkeys.** `POST /v1/principals/{id}/credentials/revoke-all` by a `manage_members` holder on someone else, and the AI-admin `revoke_all_credentials` action, **leave passkeys alone** and ignore any `keep_passkeys`. Removing someone else's passkey is the proof-gated route of §9.4, which no AI-admin action reaches, so "no AI-admin action removes passkeys" (§9.4, ADR-025 decision 7) holds.
  - **Ids that are not the caller's** in `keep_passkeys` are ignored, without saying whether they exist.
  - **Disable and enable** keep passkeys (below). With no generation filter they launder nothing: the next change or sign-out still removes every passkey not named.
  - **Operators (R2):** a password change and the operator's own (`self_made`) sign-out-everywhere remove **every passkey that was registered on a password-and-code proof** (`registered_with: two_factor`), **whatever its parent**, with its chain, **unless named in `keep_passkeys`, every time**. Setup-registered passkeys (`registered_with: setup`) stay, and so do those registered under them with a passkey's own proof (`registered_with: passkey`). The walk goes down the chain only, so no setup passkey is ever selected or reached (F1).
    - **Why:** a thief who phishes the password and one TOTP code signs in, and that session carries a sign-in proof, so they can register passkey T: `operator_confirmed`, no parent. The chain never reaches T, and "as TOTP" does not hold: a session cannot replace a confirmed TOTP secret, but it can add a passkey. Without this rule the operator's password change and sign-out-everywhere, which end the thief's access today, would leave T, which with UV signs in alone, steps up and decides approvals.
    - **It cannot lock an operator out:** such a root can only be registered by an operator with a confirmed TOTP, and only `conchd operator recover` removes that.
    - **It cannot be laundered by chaining:** a passkey registered with T's proof has T as parent and goes with it; one registered on a T-minted session with a second phished code is `two_factor` itself. Nor by hiding under a setup passkey: a password-and-code registration on a session a setup passkey minted gets that passkey as parent (P3) but is still `two_factor`, so it goes (F1).
    - **Residual (§11, ADR-025):** a hijacked session used **inside a proof the operator's own passkey made** (10 minutes, sliding to 30) can register a passkey that is `registered_with: passkey` under that passkey, so a password change does not remove it. Only a person spotting it in **Your passkeys** (dated, "added from", `registered_by`) or removing its parent removes it.
- **Losing the only passkey:**
  - *member:* sign in with the password and remove the lost passkey. Lost password too: ADR-018 (operator-assisted link, recovery code, email). **A member's reset removes every passkey of theirs**, since a reset means the account was lost or taken.
  - *operator with TOTP too:* sign in with password and code, remove it.
  - *operator with no other usable factor, the passkey lost or stolen:* `conchd operator recover` on the host, or, where another owner exists, an owner's removal, which leaves them setup unfinished for the host to re-enrol with `conchd operator setup` (§7.2). `conchd operator recover` removes every passkey of that operator as well as the TOTP secret, clears the enrolled mark, revokes what they made, and audits the counts; its printed setup token re-enrols a passkey or TOTP. `conchd operator setup` does neither removal nor clearing.
    - **On an `optional` server (F5)** the two differ: `recover` clears the enrolled mark, so the old password alone signs in until the setup token is used. For a stolen passkey whose thief may know the password, set a new password at setup, or use an owner's removal and `operator setup`. PK10 documents this.
- **ADR-018's recovery-code reset for an operator** needs "a current TOTP code" today. It becomes "a current usable second factor": a code or a passkey assertion of that operator (§8.4), checked in the reset transaction. **The reset removes every passkey registered on a password-and-code proof** (`registered_with: two_factor`, whatever its parent) with its chain, with no keep list: a reset means the account was lost or taken, and R2's thief passkey is exactly such a one. Setup-registered passkeys, and those under them with a passkey's own proof, stay, as TOTP does. **The passkey whose assertion completed the reset is kept**, even if it is `two_factor`; its children stay only by the usual rules, so a `two_factor` child still goes. This is safe: whoever completes the reset holds that passkey anyway, and the real operator's reset, completed with their own factor, still removes a thief's. This leaves the operator a usable factor: any `two_factor` registration implies a confirmed TOTP, which the reset keeps.
- **Disable and hide** keep passkeys and the enrolled mark, as they keep TOTP; a disabled principal cannot sign in. Enable revives no credential.
- **Notices:** each passkey added or removed leaves an in-app account notice and an audit row. The notice names the sign-in it was added from. A counter refusal (§8.3) leaves a notice too.

### 7.2 Backup restore (M6)

`conchd restore` works on the unpacked backup alone, so it cannot know which passkeys were added or removed after the backup. The risk is a passkey removed as lost or stolen coming back live, and with UV that is a complete operator sign-in. Recovery-code sets are invalidated at restore for the same reason.

**Rule: a restore revokes every passkey**, audited with the count. The enrolled mark stays, so an operator with no TOTP is setup unfinished, not password-only; the restore's output names them and the host re-enrols each with `conchd operator setup`. Members sign in with the password and add passkeys again. The restore help says so.

The alternative, keeping passkeys usable only as a second factor after the password until each is confirmed from a fresh sign-in, keeps convenience but adds a state to every predicate. Q14 asks Nick; the recommendation is to revoke.

## 8. Question 6: the verifier

### 8.1 What has to be verified

For a passkey-only relying party that asks for attestation `none` (WebAuthn L3 §7.1 and §7.2):

- **Registration:** parse `clientDataJSON` (type, challenge, origin, `crossOrigin` false, no `topOrigin`); decode the attestation object (CBOR map: `fmt`, `attStmt`, `authData`); parse authenticator data (RP ID hash, flags UP/UV/BE/BS/AT/ED, counter, AAGUID, credential id, COSE public key, extensions to skip); accept `fmt: "none"` with an empty statement; check the key's algorithm is one asked for.
- **Assertion:** the same client-data checks; parse authenticator data; verify the signature over `authData || SHA-256(clientDataJSON)` with the stored COSE key; apply the UP, UV and counter rules.
- **Algorithms:** ES256 (`-7`, P-256), EdDSA (`-8`, Ed25519), RS256 (`-257`, for older Windows Hello). All in the Go standard library (`crypto/ecdsa`, `crypto/ed25519`, `crypto/rsa`).

### 8.2 The options

| | **A. In-repo verifier** (recommended) | **B. `go-webauthn/webauthn`** |
| --- | --- | --- |
| New modules in `conchd` | none | v0.18.2: `go-webauthn/webauthn`, `go-webauthn/x`, `fxamacker/cbor/v2`, `x448/float16`, `go-viper/mapstructure/v2`, `golang-jwt/jwt/v5`, `google/go-tpm`, `tinylib/msgp`, `philhofer/fwd`, plus bumps to `golang.org/x/crypto` and `x/sys` (the first draft measured twelve modules in the build) |
| Go version | unchanged (1.25) | v0.18.2 needs **Go 1.26** (`go.mod`, CI's `go-version-file`, possibly the lint pin). v0.18.0 stays on 1.25 but misses two relying-party fixes (#794 challenge validation in `finish`, #795) |
| Code to review | estimated 1,000–1,500 lines with tests: a CBOR subset (~300), COSE keys (~200), authenticator data (~150), client data and ceremonies (~300), vectors and fuzz targets | non-test Go in the modules (counted 2026-12-17): `webauthn` 19,634 lines, `x` 13,281, `cbor` 8,942, `go-tpm` 22,299. Most is attestation formats (TPM, Android key, SafetyNet, Apple, FIDO U2F, compound) and metadata that Conch never evaluates but compiles in |
| Audit surface | only what Conch uses; every byte path reviewed by `security-reviewer` | a large, well-used library; reviewers must still check Conch's configuration of it (origins, RP ID, UV, counter) |
| Maintenance | Conch owns spec changes; the subset is small and WebAuthn L3 is a Recommendation | pre-1.0 releases change APIs (0.17 → 0.18 within months); each bump is a dependency review and an allowlist edit |
| Risk | hand-written verification on a security path: a missed check (RP ID hash, flags, origin, type) or a CBOR parser bug | a misconfiguration, or a bug in code paths Conch does not need |
| Precedent | the Android Keystore module was written in-repo for the same reasons (phone amendment, Consequences); ADR-009 item 5 kept WebAuthn out of `go.mod` | Argon2id came from `x/crypto` because writing it is not reasonable; WebAuthn's subset is |

### 8.3 Recommendation: A, under three conditions

**Condition 1: the scope and its limits.**

- **Package `internal/webauthn`**, no exported state, one error type. Input: options it made, the browser's JSON, the stored key. Output: a verified registration or assertion, or a refusal naming the failed check (logged, never returned to the caller). **Flags, the counter and the credential id are exposed only on a verified result.** There is no exported parse-without-verify function, so no caller can read UV from data whose signature was never checked.
- **CBOR:** definite lengths only; major types 0–5 and 7 (`false`, `true`, `null`); no tags, floats, `undefined`, indefinite lengths or duplicate map keys; minimal-length integers only; depth ≤ 4; the whole input ≤ 16 KiB; nothing allocated by declared size; integer keys in COSE maps, text keys in the attestation object. Anything else is a refusal.
- **Attestation:** `none` only. Browsers replace the statement with `none` when the RP asks for it (WebAuthn L3 §5.4.7, the client "may replace"); the spike records every format seen across the test matrix (Chrome, Firefox, Safari, Windows Hello, iCloud Keychain, Google Password Manager, a YubiKey). If a common authenticator sends `packed` self-attestation anyway, child PK1 adds `packed` without `x5c` (a signature by the credential key, ~30 lines). No trust chains, no metadata service, no network fetch.
- **Counter rule** (from the first draft): with `new` the assertion's count and `stored` the row's, refuse when `new <= stored` unless both are 0 (synced passkeys report 0). The update is a guarded write in the minting transaction. A refusal is audited `passkey_refused reason=counter` and leaves an account notice; the passkey is left for the person to see.

**Condition 2: the test list in PK1 is normative**, one refusal test per row (§13, PK1).

**Condition 3: a required differential test.** A separate module under `spikes/passkeys-diff/`, outside `conchd`'s `go.mod` and so outside `deps-allowlist.txt`, runs the recorded ceremonies and mutated vectors through both verifiers in a CI job. The property: **whatever `go-webauthn` refuses, `internal/webauthn` refuses.** A difference fails the job. The module's own dependencies are pinned in its `go.sum` and never imported by `conchd`. They sit outside the allowlist gate, so the CI job gets **no repository secrets and a read-only token** (`permissions: contents: read`), and runs no step that publishes anything. (If Nick prefers the reference to sit nowhere in the repository, the recorded vectors stand alone; Q10 asks.)

**If Nick prefers B:** `github.com/go-webauthn/webauthn` at v0.18.2, a `deps-allowlist.txt` line with his sign-off and the date, the Go 1.26 bump in its own PR first, attestation `none`, the metadata service never constructed, and Conch's own exact-origin, binding (§8.4) and challenge checks around the library's.

### 8.4 Binding: whose assertion, for what (M1)

Each ceremony is bound **server-side**, at begin, to:

- its **purpose**: `register`, `passwordless`, `second_factor`, `reauth`, `recovery_reset`, `handoff_sign_in` or `handoff_reauth`;
- its **subject**: the principal of the setup-scoped or full session (`register`); the pending login (`second_factor`); the bearer credential and its principal (`reauth`, `handoff_reauth`); the pending recovery-code reset (`recovery_reset`, below); the hand-off (`handoff_*`); none for `passwordless` and `handoff_sign_in`.

At finish:

- A ceremony id presented for another purpose or another subject is refused, and spent.
- The passkey row is found **by credential id only**. The principal comes from the row and **must equal the bound principal**, where one is bound. An assertion from another account's passkey, valid as it is for this RP ID, is `passkey_invalid`: the password of an operator and a passkey of the attacker's own member account never make a second factor.
- `response.userHandle`, when present, must equal that principal's `webauthn_user_handle` (WebAuthn L3 §7.2). **Passwordless sign-in and `handoff_sign_in` require it present**, and the principal comes from the row and the handle agreeing.
- **Credential ids are unique across all principals** (a `UNIQUE` column); a registration whose credential id is already stored, for anyone, is refused (L3 §7.1).
- For an operator in any role but `register`, the passkey must be usable and `operator_confirmed` (§3.2, §4).
- Every finish runs its checks, and writes its result, in the IMMEDIATE transaction that mints the session, proof or reset (M5's re-check: person, enabled, not hidden, role class, generation, passkey live and usable, policy).

**The recovery-code reset (N3).** There is no anonymous begin for `recovery_reset`: one that returned `allowCredentials` for a named account would say the name is an operator with passkeys, against ADR-018 item 5's uniform answers. Instead the existing redemption (name, recovery code and new password) gains `second_factors`, as sign-in does. Every name, unknown, member or operator, gets the same answer, status and timing until the recovery code checks. Only after a correct code for an operator who has a usable passkey **and** whose client lists `passkey` does the server answer a `second_factor` step, with that operator's request options. Every other branch keeps today's answer (`store/recovery_codes.go` answers a correct code for an operator who sent no TOTP code exactly as a wrong one): in particular a correct code for an operator with TOTP only and no code sent, and a correct code for an operator with a passkey whose client did not list `passkey`. An operator with TOTP may still send the code in the first request, as today.
- **What the step reveals:** to the holder of a correct code, that the code is valid and that the account is an operator with a passkey. That is more than nothing, and acceptable: the code is 128 bits and single-use, and a challenge cannot be issued otherwise.
- **The pending reset** is bound as a pending login is: to the principal, the code's hash, and the keyed client address (F14); 5 minutes; one use; an attempt cap (`MaxTOTPAttemptsPerChallenge`). A refused assertion counts against the name's and the address's windows, as a refused code does (F2).
- **No secret in memory:** the pending reset never holds the plain new password or the plain code. It holds the code's hash and the new password's **hashed record**: the password policy runs and the handler hashes in the first request, after `CheckRecoveryCode`, as today. One request carries the secret and completion is one transaction. Resending the password at completion is not used (F3). PK4 tests that neither plain value is held.
- The completion route takes the assertion, and the reset transaction re-checks and spends the code and the assertion together.

## 9. Question 7: schema

All additive under the `schema-change` skill; **no version bump**. Nick signs off on the new shapes with the ADR (they are new types, so the compatibility check holds).

### 9.1 New types (`pkg/schema/passkey.go`)

| Type | Fields |
| --- | --- |
| `PasskeyV1` | `id`, `label`, `created_at`, `last_used_at?`, `added_from` (the label of the sign-in that added it), `registered_with`, `registered_by` (the passkey that registered it, if any), `backup_eligible`, `backed_up`, `user_verifying` (UV seen at registration), `transports []string`, `usable` (false after an RP ID change) |
| `ListPasskeysResponseV1` | `passkeys []PasskeyV1` (empty slice, never null) |
| `RenamePasskeyRequestV1` | `label` (display-name rules, 100 characters) |
| `PasskeyCreationOptionsV1` | the WebAuthn L3 JSON form of `PublicKeyCredentialCreationOptions` (`PublicKeyCredentialCreationOptionsJSON`), as Go types: `rp`, `user`, `challenge`, `pubKeyCredParams`, `timeout`, `excludeCredentials`, `authenticatorSelection`, `attestation: "none"`, `hints` |
| `PasskeyRequestOptionsV1` | the JSON form of `PublicKeyCredentialRequestOptions`: `challenge`, `timeout`, `rpId`, `allowCredentials`, `userVerification`, `hints` |
| `PasskeyRegistrationV1`, `PasskeyAssertionV1` | the JSON form of the browser's `PublicKeyCredential` (`RegistrationResponseJSON`, `AuthenticationResponseJSON`): `id`, `rawId`, `type`, `response{…}`, `clientExtensionResults`, `authenticatorAttachment` |
| `BeginPasskeyResponseV1` | `ceremony` (opaque id) and one of the two option types |
| `FinishPasskeyRegistrationRequestV1` | `ceremony`, `label`, `credential PasskeyRegistrationV1` |
| `PasskeyLoginRequestV1` | `ceremony`, `credential PasskeyAssertionV1`, plus `keep`, `client`, `device_name` as on `LoginRequestV1` |
| `PasskeyHandoffRequestV1` / `PasskeyHandoffV1` / `RedeemPasskeyHandoffRequestV1` | §5.3: `purpose`, `code_challenge`, `return` (`link`, or `loopback` and `port`), `client`, `device_name`, `keep`; `handoff`, `expires_at`; `return_code`, `code_verifier` |
| `BeginPasskeyHandoffCeremonyRequestV1` / `BeginPasskeyHandoffCeremonyResponseV1` | The hand-off page's begin (§5.3 step 3; #3106): `handoff` (the id from the page's fragment, sent in the body, never in a path); `purpose`, `device_name?` (the sign-in's declared name, or the `reauth` bearer credential's label; absent when there is none), `started_at` (when the hand-off was begun), `expires_at`, `request_options` (`userVerification: "required"`; no `allowCredentials` for `sign_in`, the bearer's principal's usable passkeys for `reauth`). Each begin is a fresh ceremony; no ceremony id: the server finds it through the hand-off |
| `FinishPasskeyHandoffCeremonyRequestV1` / `FinishPasskeyHandoffCeremonyResponseV1` | The hand-off page's finish (§5.3 steps 3–4; #3106): `handoff`, `credential PasskeyAssertionV1`; `return` (`link` or `loopback`), `port` (loopback only, 1024–65535), `return_code`. The page builds the destination from these and the id alone and never shows the code. None of the four carries the verifier, the redeemed credential or a token |
| `PasskeysRemovedV1` | `removed []int64`: the passkeys a password change or sign-out-everywhere removed (§7.1); `passkeys_left string` (`"not_self_made"`, omitted otherwise), set only on the caller's own sign-out from a session that is not `self_made` (T2) |

Writing the WebAuthn JSON forms as `pkg/schema` types (rather than passing `json.RawMessage` through, as the first draft did) keeps rule 2 of CLAUDE.md and lets `web/src/schema/` generate them.

### 9.2 Additions to existing types

| Type | Addition | Compatibility |
| --- | --- | --- |
| `LoginRequestV1` | `second_factors []string` (optional): the factors the client can complete, `["totp","passkey"]` | Old clients omit it and get today's answers. |
| `LoginNext` | `second_factor` | Sent only when the request listed `passkey`. Its response carries `challenge`, `factors` (what the account has usable) and `passkey_options?`. A client that did not list `passkey` gets `next: totp` when the account has TOTP, or `401 second_factor_unsupported` when its only usable factor is a passkey. **No combination of client list, account factors and policy answers `signed_in` at the password step for an enrolled operator** (PK4 tests every cell). |
| `TOTPLoginRequestV1` | nothing. A new `POST /v1/login/passkey` completes the challenge with `PasskeyAssertionV1`. | |
| `ReauthRequestV1` | `ceremony?`, `passkey? PasskeyAssertionV1` (password optional when a UV assertion is given) | Additive. |
| `ResetPasswordRequestV1` (recovery-code redemption) | `second_factors []string` (optional); a new completion route takes the passkey step (§8.4) | Additive; uniform answers until the code checks. |
| `ChangePasswordRequestV1`, the holder's own (`self_made`) sign-out-everywhere request | `keep_passkeys []int64` (optional; §7.1) | Additive; omission removes, every time: for members every passkey, for operators every passkey registered with `two_factor`, whatever its parent (R2, F1). Ignored on an administrator's or the AI admin's revoke-all, which never removes passkeys. The response gains `PasskeysRemovedV1`, with `passkeys_left` (`"not_self_made"`) when the caller's own sign-out, from their own session that is not `self_made`, left their passkeys (F4). Never set on a revoke-all on another principal, whose answer is the same whether or not the target has passkeys (T2). |
| `AuthStateV1` | `passkeys int` (usable passkeys), `factors []string` on the credential's mint (§9.3) | `omitempty`; old clients ignore. `totp_enrolled` keeps its meaning. |
| `JoinInfoV1` / health | `passkeys bool` | Additive. |
| Error vocabulary | `passkeys_unavailable`, `passkey_invalid` (the one answer of a failed ceremony), `second_factor_unsupported`, `passkey_last_factor` | Additive. |

### 9.3 Store

- `passkeys` table as in the first draft (§6.5 of commit `585319ef`), with `credential_id BLOB NOT NULL UNIQUE`, plus `rp_id TEXT NOT NULL`, `uv_at_registration`, `added_by_credential_id`, `registered_with` (the proof that authorised the registration: `setup` for the setup-scoped credential, `password` for a member's password proof, `two_factor` for a password-and-TOTP-code proof, `passkey` for a proof with a passkey, which then is the parent), `registered_by_passkey_id` (§7.1's chain), `operator_confirmed`.
- `principals.webauthn_user_handle`: 32 random bytes, made at the first registration, never the row id or the name. `principals.passkey_enrolled_at`: the enrolled mark (§3.2), cleared only by `RecoverOperator`.
- `credentials.mint_factors`: `password`, `password+totp`, `password+passkey`, `passkey_uv`; extends #2989's mint-factor column (NOT NULL, no default, so an insert path that forgets it fails). `credentials.minted_by_passkey_id` and `credentials.recent_auth_passkey_id` (§3.3, §7.1).
- Ceremony and hand-off state in memory only, with the first draft's caps (5 minutes; 4 per principal, 8 per address, 10,000 in all).

### 9.4 Routes

| Route | Who |
| --- | --- |
| `POST /v1/passkeys/register/begin`, `…/finish` | a full session of a person with a password, a fresh proof, made by the person themself; an operator also needs to be enrolled and a two-factor proof (§3.2), or a setup-scoped credential for the first, and at most one more before that credential ends (§7.1, F2) |
| `GET /v1/passkeys/mine`, `PUT`/`DELETE /v1/passkeys/mine/{id}` | own; `DELETE` needs a proof; **an operator removing their last usable factor gets `409 passkey_last_factor`, under either policy** (§3.2) |
| `POST /v1/passkeys/login/begin`, `…/finish` | anonymous; per-address and server-wide buckets of their own |
| `POST /v1/login/passkey` | anonymous, the second-factor step of a pending login; failures count as the pending login's attempts and the name's window |
| `POST /v1/passkeys/handoffs`, `POST /v1/passkeys/handoffs/{id}/redeem` | anonymous (`sign_in`) or bearer (`reauth`) |
| `POST /v1/passkeys/handoffs/ceremony/begin`, `…/ceremony/finish` | anonymous: the hand-off page in the system browser, holding only the hand-off id (in the body); the finish is refused from a keyed client address other than the one that began the hand-off (§5.3) |
| `GET /v1/principals/{id}/passkeys`, `DELETE /v1/passkeys/{id}` | operator with `act_as_members` and a proof, for members; owners only for owners and operators (containment, §3.2); in `recentAuthRoutes` |
| `GET /.well-known/webauthn` | always 404 (§6.2) |

All of them go through `passwordRoute`. MCP: none in v1. Passkeys are a human's ceremony; the AI admin gains no passkey action.

## 10. Question 8: multi-community instances (#3017, ADR-024 draft)

- **Passkeys are an instance-account factor.** ADR-024's design table ([03-identity-authz.md](multi-community/03-identity-authz.md) §3.3) puts "Password, TOTP, recovery codes, recovery email" on the instance account; passkeys join that row. They live in `instance.db`, with the account, not in any community database. A community restore or import cannot add, remove or roll back a passkey. (An instance restore follows §7.2.)
- **One RP ID per instance.** Communities are paths (`/c/<slug>/…`) on the instance's one origin (ADR-024 decision 9), so the exact-host rule of §6.2 already gives one RP ID for all of them. A passkey works in every community the account is linked to, as the password does. No per-community RP ID or subdomain exists to choose.
- **The user handle** is per instance account, so communities cannot correlate it; the authenticator shows the instance username, which ADR-024 shows only to its holder.
- **Session class and factors.** ADR-024 records on each instance credential "the factors used: password, TOTP, kept or not". `mint_factors` (§9.3) is that record, with `passkey` and `passkey_uv` added. A community's stricter policy (`require_totp_for_operators`) becomes `require_second_factor_for_operators`, which TOTP or a passkey satisfies. A later `phishing_resistant` level (passkey only) is possible and out of scope.
- **Promotion** (§4) applies per community: gaining operator or owner authority in any community, where ADR-024's session class rises, removes the account's member-registered passkeys from operator use. The exact hook (the link grant, not `setRoleTx`) is ADR-024's to place.
- **Step-up per (credential, community)** (ADR-024 D14) can be made with any proof of §3.3. The authority epoch and restore generation rules are unchanged.
- **Instance admins** "always need TOTP" in the draft. This design proposes "always need a second factor: TOTP or a passkey", and step-up with a proof of §3.3. Because ADR-024 is not accepted, that is a one-line change for its next revision, not an amendment here.
- **No community authority over passkeys.** Community operators cannot list, add or remove an account's passkeys (the account is not theirs). Removing another account's passkey is an instance-admin action under break-glass rules.
- **Single mode** (today, and the default after ADR-024) is exactly §3–§9.

## 11. Security considerations

| Risk | Mitigation |
| --- | --- |
| Phishing | The browser binds the assertion to the origin and the RP ID; the server checks both exactly. **Residual:** a member's password alone still signs in, and an operator who keeps TOTP can be phished through the code. |
| An assertion from another account's passkey | Ceremonies bound to purpose and subject; the row's principal must equal the bound one; `userHandle` checked (§8.4). |
| A sibling instance on the same domain | Exact-host RP ID (§6.2). Same host at another port, or a child subdomain: only the exact origin check (§6.3). |
| A password thief adds their own passkey (member), and chains or keeps it | Fresh proof; notice and audit; the member's password change or own sign-out-everywhere removes every passkey not named, every time; removal follows the registration chain; a reset removes all (§7.1). **Residual:** a passkey labelled to look like the person's own may be ticked; its date and "added from" sign-in are the control. |
| A password thief's passkey reaches an operator account | Operators' further passkeys need a two-factor proof; the first only through host setup (F7); promotion removes member passkeys and only `operator_confirmed` ones count (§4). |
| An operator made password-only without the host | The enrolled mark, cleared only by `operator recover` (§3.2). |
| A stolen security key without a PIN | UP-only is a second factor after the password, never a sign-in, step-up or hand-off alone (§3.1, §5.3). |
| A stolen key with its PIN, or an unlocked phone with synced passkeys | Same as a stolen password plus code today. Removing the passkey revokes what it made, including any passkey the thief registered under it (§7.1). |
| A phished operator password and TOTP code used to register a passkey (R2), including from a session a setup passkey minted (F1) | The thief's passkey is `two_factor`, whatever its parent; the operator's password change, own sign-out-everywhere and recovery-code reset remove it with its chain unless named (§7.1). |
| **A hijacked session used inside a proof the operator's own passkey made** (10 minutes, sliding to 30) | A passkey it registers is `registered_with: passkey` under the operator's passkey, so a password change does not remove it. **Residual:** only a person spotting it in **Your passkeys** (dated, "added from", `registered_by`), or removing its parent, removes it. |
| **UV is self-reported** | Under attestation `none`, a password-manager extension may set UV for a click on an unlocked vault. **Residual, Q15.** A later host option can require device-bound passkeys (BE=0) for an operator's stand-alone sign-in and step-up. |
| **A synced passkey** | Its sync account (and that account's recovery) joins an operator's chain of trust. `backed_up` is shown. **Residual, Q15.** |
| A cloned authenticator | Counter rule (§8.3); refusals audited and noticed. Synced passkeys report 0 and are not covered. |
| Desktop hand-off abuse (device-code phishing) | UV required; return code delivered to the local machine only, never shown; PKCE verifier held by main; address binding with no relaxation; 128-bit secrets, constant-time compare, three wrong redeems end it; main ignores links it did not start (§5.3). |
| A grant landing after a revocation | Every finish and redeem re-checks the account, generation, passkey and policy in the minting transaction (§5.3, §8.4). |
| A restore brings back a removed passkey | A restore revokes every passkey (§7.2). |
| Replay of a ceremony | Challenges are 32 random bytes, bound to purpose and subject, spent at the first finish whether it passes or fails, 5 minutes. |
| CBOR or COSE parser bugs | Strict subset, size and depth limits, no parse-without-verify, fuzzing, the differential test (§8.3). |
| Account enumeration | Passwordless begin needs no name; every failure is `passkey_invalid`; the second-factor step only follows a correct password, as TOTP does today. |
| Lock-out after a domain change | Operators become setup unfinished, never password-only; the start-time log names them; host setup re-enrols (§6.4). |
| Approval decisions under a passkey proof or session | Every child that writes a proof or mints a deciding session is approval-path, with its own end-to-end tests; Nick merges (§3.3). |

## 12. Decisions for Nick

| # | Question | Recommendation |
| --- | --- | --- |
| Q1 | Passkeys as a second factor and as a sign-in method? | **Both**, the line drawn by UV (§3.1). |
| Q2 | Does a UV passkey sign-in satisfy `CONCHD_OPERATOR_TOTP=required`, and a UV assertion alone count as a step-up proof? | **Yes** to both. A UP-only key never stands alone. This reverses the step-up amendment's rejection of single-artifact step-up for UV passkeys; Q15 states the residual. |
| Q3 | Who? | **Every person with a password**, operators first in the clients. Never guests or agents. Promotion removes member passkeys. |
| Q4 | Desktop: system-browser hand-off rather than WebAuthn inside Electron, UV required, no typed code? | **Yes**, on all three platforms (§5.3). |
| Q5 | Android: hand-off first, native Credential Manager later and opt-in? | **Yes.** |
| Q6 | CLI: no ceremony in v1, loopback hand-off later; operators whose only usable factor is a passkey cannot use the CLI until then? | **Yes**; the CLI says so. |
| Q7 | RP ID: a host setting, off by default, exact host only, never a parent domain or IP? | **Yes.** |
| Q8 | Domain change: enrol again, Related Origin Requests only as a later option? | **Yes.** |
| Q9 | No separate backup codes; urge a second passkey; `operator recover` is the only path from enrolled to password-only; a member's reset removes passkeys, an operator's does not? | **Yes** to each. |
| Q10 | The verifier: in-repo (A) or `go-webauthn` with Go 1.26 (B)? And may the differential test's separate module carry `go-webauthn` under `spikes/`? | **A**, attestation `none` only, **with** the differential module. B needs your sign-off and an allowlist line. |
| Q11 | An operator's first second factor, passkey included, only through the host's setup token? | **Yes** (F7 stands). |
| Q12 | Schema: additive, no version bump, `second_factor` sent only to clients that ask? | **Yes.** |
| Q13 | Multi-community: passkeys on the instance account; propose "TOTP or a passkey" for instance admins in ADR-024's next revision? | **Yes.** |
| Q14 | At a backup restore, revoke every passkey, or keep them usable only as a second factor until each is confirmed from a fresh sign-in? | **Revoke every passkey**, audited; operators without TOTP are re-enrolled by the host. |
| Q15 | Accept that UV is self-reported under attestation `none`, and that a synced passkey brings its sync account into an operator's trust chain, for stand-alone sign-in and step-up? Or require device-bound passkeys (BE=0) for those, by a host option, from the start? | **Accept for v1**, documented in `docs/deploy.md`; the BE=0 host option as a follow-up issue. |
| Q16 | A member's password change, and their own sign-out-everywhere, remove every passkey they do not name in `keep_passkeys`, every time; an operator's remove every passkey registered on a password-and-code proof, whatever its parent, not named, and an operator's recovery-code reset removes them all; an administrator's or the AI admin's revoke-all leaves passkeys alone? | **Yes** (§7.1). The residual of §11 (a hijacked session used inside a proof the operator's own passkey made) is accepted. |

## 13. Child issues

Drafts, not filed. Each is written to the issue template and starts only after the ADR is accepted and #2989 P1 has landed. Every child touching authentication gets a `security-reviewer` pass. Order: PK1 → PK2 → PK3 → PK4, then PK5 and PK6 in parallel, then PK7 → PK8 and PK9. PK10 can start once PK3 has merged.

**Approval-path children: PK4, PK5, PK7 and PK9.** Each adds a way to mint a deciding session or to write a proof (§3.3), so each is labelled `approval-path`, carries its own request → notify → resolve → audit tests with an explicit notify step, and Nick merges it. The shared end-to-end cases, run through that child's own route:

1. a decision under the child's passkey session or proof is accepted, and its audit detail carries the factor and the passkey row id;
2. a proof or session from **another principal's passkey** is refused (§8.4);
3. the **password alone** is refused with `second_factor_required` once the operator is enrolled with a passkey;
4. a proof on one credential does not satisfy another;
5. a decision is refused after the proving passkey is **removed** (§7.1);
6. a decision across a slide is accepted, and one past the 30-minute cap refused;
7. a **replayed** assertion is refused;
8. a UP-only assertion alone is refused (PK5, PK7, PK9).

### PK1. `internal/webauthn`: a minimal verifier, with an authenticator spike

- **Context:** ADR-025 decision 6 (in-repo verifier, attestation `none`). Design §8. No route, schema or store change.
- **Files:** `internal/webauthn/` (new: `cbor.go`, `cose.go`, `authdata.go`, `clientdata.go`, `ceremony.go`, tests and fuzz targets), `internal/webauthn/testdata/` (recorded ceremonies, public material only), `spikes/passkeys-diff/` (the differential module, its own `go.mod`), a CI job for it with no repository secrets and a read-only token, and a by-hand spike page under `spikes/passkeys/` that records ceremonies from real authenticators.
- **Acceptance criteria:**
  - registration and assertion verification per §8.1, with the CBOR limits of §8.3;
  - ES256, EdDSA and RS256; any other algorithm refused;
  - no exported parse-without-verify; flags only on a verified result;
  - `fmt: "none"` accepted; any other format refused unless the spike shows a common authenticator sends `packed` self-attestation, in which case `packed` without `x5c` is added and the issue says which authenticator;
  - the differential job passes: whatever `go-webauthn` refuses, `internal/webauthn` refuses, over recorded and mutated vectors;
  - the spike's results recorded in the PR: formats and algorithms from Chrome, Firefox and Safari, Windows Hello, iCloud Keychain, Google Password Manager and a YubiKey; whether Chrome refuses a `.local` RP ID; how often a dual-stack machine sends the browser's and Electron main's requests from different keyed addresses.
- **Required tests (normative: one refusal test per row, unless it says accept):**
  - **Client data:**
    - `type` exact for the ceremony, and each type refused in the other ceremony;
    - the challenge equals the bytes issued for this ceremony id; unpadded base64url only;
    - the origin matches byte for byte. Rows: another port, an explicit `:443`, upper case, a trailing dot or slash, `http`, a child subdomain, the parent domain, look-alike suffix and prefix, `null`, `android:apk-key-hash:`;
    - `crossOrigin` true; `topOrigin` present;
    - duplicate or wrong-case keys, invalid UTF-8, trailing data;
    - the hash is taken over the bytes received, never a re-serialisation.
  - **Authenticator data:**
    - shorter than 37 bytes;
    - `rpIdHash` not SHA-256 of the configured RP ID. Rows: the parent domain, the origin string, an `appid` hash;
    - UP clear;
    - BS set with BE clear; BE different from the stored value;
    - AT set without well-formed attested data; a credential id over 1023 bytes;
    - ED set with a malformed extension map; trailing bytes.
  - **signCount:**
    - (stored, new) = (0, 0): accept. (0, n): accept and store;
    - (n, n), (n, n−1) and (n, 0): refuse, and the stored value is unchanged;
    - the update is a guarded write in the minting transaction; a race test shows two assertions at one count cannot both pass.
  - **Keys and signatures:**
    - the algorithm comes from the stored key, never from the assertion;
    - every alg / kty / crv mismatch; an algorithm that was not offered;
    - ES256: a point not on the curve; non-strict DER;
    - Ed25519: a key or signature of the wrong length;
    - RSA: a modulus under 2048 or over 4096 bits; an exponent other than 65537;
    - one flipped bit in each of the three signed parts.
  - **Challenge lifetime and single use (ceremony layer):**
    - refused at exactly 5 minutes, on an injected clock;
    - spent by the first finish, whether it passes or fails;
    - two concurrent finishes give at most one success, under `-race`;
    - a challenge issued for one purpose or subject is refused for another;
    - lost on restart.
  - **CBOR:**
    - non-minimal integers and lengths, indefinite lengths, tags, floats, `undefined`;
    - duplicate keys, invalid UTF-8, depth 5, trailing bytes, input over 16 KiB;
    - a declared length beyond the input, with no allocation by declared size;
    - fuzz invariants: no panic, bounded allocation, and an accepted input re-encodes to itself. Fuzz targets for CBOR, authenticator data, registration and assertion run in CI with a time budget.
- **Blocked by:** ADR-025 accepted.

### PK2. Schema: passkey wire shapes

- **Context:** design §9.1–9.2; `schema-change` skill; additive, no version bump (Nick's sign-off on the shapes is in the ADR).
- **Files:** `pkg/schema/passkey.go`, `pkg/schema/auth.go` (`LoginRequestV1.second_factors`, `LoginNext` `second_factor`, `ReauthRequestV1`, `ChangePasswordRequestV1.keep_passkeys`, `AuthStateV1`), the sign-out-everywhere request, the error vocabulary, `pkg/schema/ts.go` and `vocabularies.go` tables, `pkg/schema/testdata/` new fixtures, regenerated `web/src/schema/`.
- **Acceptance criteria:** every type of §9.1 with `Validate`; existing fixtures byte-identical; `scripts/schema-compat.sh` and `scripts/schema-ts-check.sh` pass; base64url fields validated as such; `ListPasskeysResponseV1` never null; `PasskeyHandoffRequestV1` accepts only `S256` challenges and a loopback port.
- **Required tests:** golden fixtures per new type; table-driven `Validate` rows; a fixture of a `LoginResponseV1` with `second_factor`.
- **Blocked by:** PK1 (so the JSON forms match what the verifier consumes).

### PK3. Server: storage, settings, registration and management

- **Context:** design §4, §6.1–6.2, §7, §8.4, §9.3–9.4.
- **Files:** `internal/server/store/passkeys.go` (new), a migration in `store.go`, `cmd/conchd/main.go` (settings, normalisation and start checks), `internal/server/passkeys.go` (routes), `internal/server/routes.go` (`recentAuthRoutes`, the `/.well-known/webauthn` 404), `internal/server/static.go` (Permissions-Policy), `store/roles.go` (`setRoleTx`: promotion removes passkeys), `store/passwords.go` (a member's reset removes passkeys; a member's password change removes every passkey not kept by name), the holder's own sign-out-everywhere path (same; an administrator's revoke-all leaves passkeys alone), `store/restore.go` (revoke every passkey), account notices, `docs/deploy.md`.
- **Acceptance criteria:**
  - settings, normalisation and every refusal of §6.2; RP ID stored and a change audited, old rows not usable;
  - register begin/finish bound per §8.4, for members (password proof) and for enrolled operators (two-factor proof); credential ids unique across principals;
  - list, rename, remove; an operator's self-removal of the last usable factor is `409` under both policies; an owner's removal of an operator's last one leaves them setup unfinished;
  - **removal revokes every credential the passkey minted and clears every proof it made**, in one transaction, audited;
  - **promotion to operator or owner removes the account's passkeys**, audited and noticed;
  - a member's password change and own sign-out-everywhere remove every passkey not named in `keep_passkeys`, every time, and say which; an administrator's revoke-all and the AI-admin action leave passkeys alone and ignore the list;
  - removal follows `registered_by_passkey_id` transitively, revoking and clearing what each removed passkey made; the parent is the proof's passkey, else the session's minting passkey, else null;
  - an operator's password change and own sign-out-everywhere remove every `two_factor` passkey not named, whatever its parent, with its chain; an operator's recovery-code reset removes them all; setup-rooted passkeys stay;
  - the `409` and the last-owner guard are decided on the state after the chain; both refusals name `conchd operator recover`;
  - only a `self_made` session's sign-out-everywhere removes passkeys; one from another session answers `passkeys_left: "not_self_made"`; the admin door's revoke-all gives the same body for a target with passkeys and one without (T2); a `reauth` redeem leaves the credential's provenance unchanged (T3);
  - a member's reset removes their passkeys; an operator's recovery-code reset, disable and hide keep them;
  - a restore revokes every passkey and names operators left setup unfinished;
  - notices and audit rows; `passkeys_unavailable` when off; ceremony caps; `/.well-known/webauthn` is 404; every route through `passwordRoute`.
- **Required tests:** table-driven settings (including `127.1` and `0x7f.0.0.1`); registration by member, enrolled operator, operator without a second factor (refused), guest and agent (refused); a colliding credential id refused; a passkey registered on one RP ID unusable after a change; removal revoking a kept sign-in it minted and clearing its proof; promote a member who holds a passkey: the password with that passkey, and that passkey alone, both refused (with PK4); password change with and without `keep_passkeys`; sign-out-everywhere likewise; reset per role; restore; concurrent remove and register.
  - **R1 cases:** (a) passkey A on a password proof, a UV reauth with A, passkey B registered: the victim's change naming nothing removes both; (b) the thief's own sign-out-everywhere keeping A, then the victim's change naming nothing, removes A, and so does disable, enable and a change; (c) a passkey registered under a stolen one is removed with it, for a member and for an operator; `keep_passkeys` on someone else's revoke-all and through the admin door is ignored and removes nothing; ids that are not the caller's are ignored, with the same answer as unknown ids; a child named without its parent is removed with it.
  - **R2 case:** an operator signs in with password and TOTP code, registers T (no parent, `two_factor`) and P under T; the operator's password change naming nothing removes T and P and keeps a setup-registered passkey; the same through the operator's own sign-out-everywhere and through a recovery-code reset; **a T registered on a password-and-code proof from a session the operator's setup passkey S minted (parent S) is removed, and S kept** (F1); a T registered inside S's own standing proof is kept (the residual), and goes when S is removed; a recovery-code reset completed with a `two_factor` passkey A keeps A and removes A's `two_factor` child and every other `two_factor` passkey.
  - **P1 cases:** an operator removing a parent whose child is their only other factor gets `409` and nothing changes; an owner doing the same to the last owner is refused; with two setup roots, either can be removed alone.
  - **P4 case:** a sign-out-everywhere from a credential an `act_as_members` operator made for the member removes no passkey, and says so (F4).
  - **P3 case:** a registration on a session minted by passkey X with a UV proof by passkey Y records Y as parent.
- **Blocked by:** PK1, PK2, #2989 P2 (mint-factor column).

### PK4. Server: passkey sign-in, second factor and operator policy (approval-path)

- **Context:** design §3.1–3.2, §8.4, ADR-025 decisions 1–3. Amends the ADR-012 behaviour of `handleLogin`, `CompleteTOTPLogin`, `passwordOnlyOperatorTx`, the lock-out guard, `IssueSetupToken`, `RecoverOperator` and setup. A passkey sign-in mints ordinary operator sessions that decide approvals, so this is **approval-path**.
- **Files:** `internal/server/login.go`, `internal/server/store/operator_auth.go`, `store/mode.go`, the lock-out guard, `cmd/conchd/operator.go`, the setup page's server routes, `internal/server/routes.go` (the narrowed setup routes), `internal/server/store/provenance.go`, `internal/server/passkeys.go`.
- **Acceptance criteria:**
  - the enrolled mark and the usable predicate of §3.2, and the setup-unfinished state; `operator recover` the only path that clears the mark;
  - passwordless sign-in with UV for every person with a password, `userHandle` required and agreeing with the row;
  - the `second_factor` step for enrolled operators who list `passkey`, with the passkey bound to the pending login's principal; `401 second_factor_unsupported` for an old client and an operator whose only usable factor is a passkey;
  - a UV passkey sign-in satisfies `required`; kept sign-ins minted after any two-factor sign-in, recording `minted_by_passkey_id`;
  - the first operator passkey only on a setup-scoped credential, setting the mark and `operator_confirmed`; it revokes password-minted kept sign-ins;
  - after the first factor the setup credential is narrowed to whoami, passkey registration and its own sign-out, in the same transaction; it registers at most one more passkey and ends at that registration, on Skip, or at its 15-minute expiry, not extended (F2);
  - a passkey sign-in's session is recorded `self_made` (F4; PK7 and PK9 do the same for the hand-off redeem);
  - the recovery-code reset holds the hashed record, never a plain password or code, and does not take the password again at completion (F3);
  - the lock-out guard and ADR-012 item 4's warning read the usable predicate, and the guard's password-only clause counts only owners who are not enrolled;
  - setting the owner mark on an existing operator keeps their `operator_confirmed` passkeys;
  - passkey failures count against the pending login's attempts and the name's window;
  - the minting transaction re-checks person, enabled, not hidden, role class, generation, passkey and policy;
  - `mint_factors` recorded.
- **Required tests:**
  - issuance per outcome; **every cell of client list (none, `totp`, `passkey`, both) × account factors (none, TOTP, passkey, both, enrolled with nothing usable) × policy (`required`, `optional`, temporary)**, asserting never `signed_in` at the password step for an enrolled operator;
  - the guard table extended with passkey rows, including **an enrolled owner with nothing usable on `optional`, not counted** (N2), and an owner's removal of the last owner's last factor refused; recover; an RP-ID change leaving an operator setup unfinished, not password-only;
  - **a setup token for a setup-unfinished operator on an `optional` server** never ends in a password-only sign-in: Skip is not offered, and skipping through the API is refused (N4);
  - the recovery-code reset's passkey step: uniform answers until the code checks, then the step only for an operator with a usable passkey who lists `passkey`; today's answer for TOTP-only with no code and for a client that did not list `passkey`; the pending reset bound to the keyed address, with the attempt cap, one use and failures counted; no plain new password or code held (N3, P2);
  - **F2:** after the first passkey the setup credential cannot set the password; the second registration ends it, and a third is refused; Skip ends it; its expiry is not extended;
  - **T1, factor first:** passkey first, then password; a second `POST /v1/password/mine` on the setup credential is refused, and it is narrowed as above;
  - the recovery-code reset keeping the passkey whose assertion completed it, and removing the other `two_factor` passkeys;
  - **F4:** a passkey sign-in's own sign-out-everywhere removes passkeys, and the same session can register one;
  - the R2 attack end to end: password and a phished code, a passkey registered, the operator's password change, then that passkey refused at sign-in and at step-up;
  - another principal's passkey at the second-factor step refused;
  - enrolment racing a password-only kept mint (both orders);
  - rate limits, alternating factors counted once, and the one failure answer;
  - the shared end-to-end cases 1–7 above, through a passkey sign-in session.
- **Labels:** `approval-path`; Nick merges.
- **Blocked by:** PK3.

### PK5. Server: step-up with a passkey (approval-path)

- **Context:** design §3.3. Writes proofs, so **approval-path**.
- **Files:** `internal/server/password_recovery.go` (`handleReauth`, the operator recovery-code reset), `store/operator_auth.go` and the recent-auth store code (`recent_auth_passkey_id` and its clears), `store/approvals.go` (audit detail of the proof's factor and passkey id), tests.
- **Acceptance criteria:** proofs of §3.3's table, each bound to the bearer's principal; UP-only alone refused; the proof's factor and passkey id recorded and in decision audit details; every clearing path clears `recent_auth_passkey_id` in the same statement; the operator recovery-code reset accepts a passkey of that operator in place of the code.
- **Required tests:** `TestRecentAuthClass` rows per factor; the clear-racing-a-slide test extended to the new column; the shared end-to-end cases 1–8 above, through `POST /v1/reauth`.
- **Labels:** `approval-path`; Nick merges.
- **Blocked by:** PK4.

### PK6. Web client: passkeys in the browser

- **Context:** design §5.1.
- **Files:** `web/src/SignIn.tsx`, `web/src/Reauth.tsx`, `web/src/Settings.tsx` (new **Your passkeys** section; the keep list on the password-change and sign-out-everywhere forms), the setup page, `web/src/api.ts`, `web/src/platform/operations.ts`, a small `web/src/webauthn.ts` (JSON conversion and fallback), the `/app/passkey` hand-off page.
- **Acceptance criteria:** sign in with a passkey; the second-factor step offering each usable factor; reauth with a passkey; add, rename, remove; the "add another" prompt preferring a passkey; the keep list, unticked by default, with the removed list shown after; hidden with a reason when passkeys are off or the page is not a secure context; the hand-off page never shows a return code; no `any`, no inline script or style.
- **Required tests:** unit tests with a stubbed `navigator.credentials`; a Playwright test using Chromium's virtual authenticator (CDP `WebAuthn.addVirtualAuthenticator`) for register, sign-in, second factor, reauth and the keep list.
- **Blocked by:** PK4 (PK5 for the reauth part).

### PK7. Desktop: system-browser hand-off (approval-path)

- **Context:** design §5.3. Mints deciding sessions and writes proofs, so **approval-path**.
- **Files:** server: `internal/server/passkeys.go` (hand-off routes); desktop: `desktop/main/ipc.ts`, `desktop/main/invites.ts` (the `conch://passkey` link), `desktop/main/profiles/service.ts`, a loopback listener in main.
- **Acceptance criteria:**
  - sign-in and reauth through the browser on Linux, Windows and macOS, UV required for both;
  - main builds the URL from the profile's origin and a validated id; one pending hand-off per profile; a fresh verifier each time; redeem only to the issuing origin; links for unknown ids dropped with no request;
  - return by `conch:` link or loopback only; no typed code anywhere; loopback ports 1024–65535 and one fixed path; main's listener ignores requests that do not name its pending hand-off and stays open until its own returns or expires;
  - the counter checked and written at ceremony completion, not at redeem;
  - 128-bit id and return code from `crypto/rand`, `S256` only, constant-time compare, destroyed after 3 wrong redeems;
  - address binding with no relaxation;
  - the redeem's re-check in the minting transaction; a `reauth` redeem only with the bearer that began it;
  - kept sign-in under the desktop amendment's rules; no token in the renderer, the vault (unless kept) or logs.
- **Required tests:** server tests for expiry, one use, wrong verifier, the three-redeem cap, wrong address, a UP-only assertion, another principal's passkey on `reauth`, and each M5 re-check (disable, reset, role change, passkey removal, sign-out-everywhere and `operator recover` between completion and redeem); desktop unit tests for the link parser, the unknown-id drop and the loopback listener (a stray request for another id ignored without closing it, then the real one accepted; loopback only); a packaged smoke test with the browser leg driven by Playwright and a virtual authenticator; the shared end-to-end cases 1–8 above, through the hand-off.
- **Labels:** `approval-path`; Nick merges. Gets its own `security-reviewer` pass.
- **Blocked by:** PK4, PK6.

### PK8. CLI: passkey management and the loopback hand-off

- **Context:** design §5.5; ADR-001 parity.
- **Files:** `internal/cli/passkeys.go` (new), `internal/cli/auth.go`.
- **Acceptance criteria:** `conch passkeys list|rename|remove`; `conch password change` and sign-out-everywhere accept `--keep-passkey`; `conch login` explains the passkey-only operator case without suggesting a script credential; then `conch login --passkey` uses the hand-off with the loopback return and the PKCE verifier.
- **Required tests:** table-driven CLI tests against a test server; the loopback listener accepts the request for its pending hand-off only, from loopback only, and ignores others without closing.
- **Blocked by:** PK7 (same server routes). If it mints a deciding session through the hand-off, it reuses PK7's approval-path tests; any new server route makes it approval-path too.

### PK9. Android: Custom Tab hand-off (approval-path)

- **Context:** design §5.4; #2755, #2857. Mints deciding sessions and proofs through the hand-off, so **approval-path**.
- **Files:** `spikes/mobile/android/` sign-in screens and the `conch:` link handler.
- **Acceptance criteria:** sign-in and (with #2857) a kept phone sign-in and a `reauth` proof through a Custom Tab, under §5.3's rules; release build only for keeping (phone amendment item 3).
- **Required tests:** module tests for the link handling and the unknown-id drop; the shared end-to-end cases 1–8 run against the server routes as the app calls them; a by-hand check on a release-signed build.
- **Labels:** `approval-path`; Nick merges.
- **Blocked by:** PK7. Native Credential Manager is a separate, later issue.

### PK10. Docs

- **Files:** `docs/deploy.md` (the settings, exact-host rule, the same-host-other-port and child-subdomain warnings, IP-only and `.local`, domain change, restore, recovery, the UV and synced-passkey residuals), `docs/desktop/` (the hand-off), user help for **Your passkeys** and the keep list, and the operator runbook for a stolen passkey: on an `optional` server `conchd operator recover` leaves the old password signing in alone until the setup token is used, so set a new password at setup, or use an owner's removal and `conchd operator setup` where another owner exists (F5); and that a password change from a client sending no keep list (an old client or the CLI) removes every `two_factor` passkey.
- **Acceptance criteria:** `make docs-check` passes; every setting and refusal of §6.2 documented.
- **Blocked by:** PK3.

## 14. Review record

- 2026-12-17, revision 1: draft by Fable (Opus).
- 2026-12-17, `security-reviewer` on #3057 (and #3058): **CHANGES REQUESTED**, M1–M9 must fix, S1–S8 should fix. Revision 2 answers them:

| Finding | Change | Section |
| --- | --- | --- |
| M1 principal binding | Ceremonies bound to purpose and subject; row principal must equal the bound one; `userHandle` checked, required for passwordless; credential ids unique | §3.1, §8.4; PK3, PK4, PK5, PK7 |
| M2 enrolled vs usable | Two predicates and the setup-unfinished state; only `operator recover` clears the mark; operator passkeys survive their reset, disable and hide; self-removal of the last factor `409` under both policies; owner removal leaves setup unfinished | §3.2, §7.1, §9.4, §6.4 |
| M3 promotion | `setRoleTx` removes passkeys on promotion; only `operator_confirmed` passkeys count for operators | §4, §10; PK3 |
| M4 hand-off | UV for both purposes; no typed code (link or loopback return only); no relaxed address check; 128-bit secrets, `S256`, constant time, three wrong redeems | §5.3; PK7 |
| M5 re-check at redeem | The minting transaction re-checks account, generation, passkey and policy; `reauth` redeem needs its bearer | §5.3, §8.4; PK4, PK7 |
| M6 restore | Revoke every passkey; Q14 reworded | §7.2, §12 |
| M7 removal ends what it made | `minted_by_passkey_id`, `recent_auth_passkey_id`; removal revokes and clears in one transaction | §3.3, §7.1, §9.3; PK3 |
| M8 change and sign-out | Revision 2: API-enforced removal unless named in `keep_passkeys`. Revision 3 drops its filters (R1 below) | §7.1, §9.2; PK3, PK6, PK8; Q16 |
| M9 approval path | PK4, PK5, PK7, PK9 labelled `approval-path`, each with the shared end-to-end cases (the review's six plus a positive case and UP-only refusal); audit detail carries the passkey id | §3.3, §13 |
| S1 RP ID details | URL from the profile's origin; normalisation; numeric IPv4 forms refused; one origin; two §6.3 rows; 404 at `/.well-known/webauthn`; `passwordRoute` | §5.3, §6.1–6.3, §9.4 |
| S2 UV self-reported, synced passkeys | Residuals in §11; Q15 | §2.3, §3.1, §11, §12 |
| S3 verifier conditions | Normative test list; no parse-without-verify; differential test required | §8.3; PK1 |
| S4 counted failures | One count across factors | §3.2, §9.4 |
| S5 main's hand-off hygiene | Fresh verifier, one pending per profile, issuing origin only, unknown links dropped | §5.3 |
| S6 no ambient completion | The hand-off page always needs a fresh assertion | §5.3 |
| S7 phishing overstatement | Residual stated; "enrol two" prefers a passkey | §4, §7.1, §11 |
| S8 counter notice, CLI hint | Counter refusal noticed; no script-credential hint | §5.5, §7.1, §8.3 |

- 2026-12-17, `security-reviewer` re-review of revision 2: M1–M7, M9 and S1–S8 **resolved**; M8 **not resolved** (R1), notes N1–N6. Revision 3:

| Finding | Change | Section |
| --- | --- | --- |
| R1 (a) proof-class filter | For members, no filter by registering proof: a password change and the holder's own sign-out-everywhere remove every passkey not named | §7.1, §9.2; PK3; Q16 |
| R1 (b) generation filter | No generation filter: kept passkeys must be named again at every change or sign-out; disable and enable launder nothing; administrator and AI-admin revoke-all leave passkeys alone and ignore `keep_passkeys`; others' ids ignored silently | §7.1, §9.2; PK3; Q16 |
| R1 (c) chain | `registered_by_passkey_id`; removal cascades transitively, members and operators, revoking what each made | §7.1, §9.1, §9.3, §11; PK3 |
| N1 owner mark | Only member promotion removes passkeys; the owner mark on an operator keeps `operator_confirmed` ones | §4; PK4 |
| N2 guard on `optional` | The password-only clause counts only owners who are not enrolled; ADR-025 lists that clause under Amends; last-owner guard on an owner's removal | §3.2; PK4 |
| N3 `recovery_reset` | No anonymous begin; a `second_factor` step only after the recovery code checks, uniform answers before | §8.4, §9.2; PK4 |
| N4 setup after setup unfinished | Skip neither offered nor accepted | PK4 |
| N5 loopback | Ports 1024–65535, one fixed path; listener ignores other ids without closing; counter at completion | §5.3; PK7, PK8 |
| N6 differential job | No repository secrets, read-only token | §8.3; PK1 |

- 2026-12-17, `security-reviewer` second re-review of revision 3: R1 and N1–N6 **resolved**; one must-fix, R2, and pins P1–P4. Revision 4:

| Finding | Change | Section |
| --- | --- | --- |
| R2 operator's two-factor-rooted passkey | An operator's password change and own sign-out-everywhere remove every two-factor root (no parent, `two_factor`) with its chain unless named, every time; the operator's recovery-code reset removes them all; setup-rooted passkeys stay. Residual named: a passkey registered under the operator's own passkey from a hijacked session | §7.1, §9.2, §11, Q16; PK3, PK4 |
| `operator recover` wording | "Lost or stolen"; the `409` and the last-owner guard's refusals name the command | §3.2, §7.1 |
| P1 guards and the chain | Both guards decided after the chain; a passkey-only operator with one root cannot drop it; the second passkey at setup is a second root | §3.2, §7.1; PK3 |
| P2 pending recovery reset | The step only for an operator with a usable passkey whose client lists `passkey`; every other branch keeps today's answer; what it reveals stated; bound to the keyed address with an attempt cap, one use and counted failures; no plain password or code held | §8.4; PK4 |
| P3 chain rules | Parent: the proof's passkey, else the session's minting passkey; why the proof wins; a child kept without its parent goes with it | §7.1; PK3 |
| P4 holder's own | A `self_made` session only | §7.1, §9.2; PK3 |

- 2026-12-17, `security-reviewer` third re-review of revision 4: **APPROVE**, no must-fix; F1–F5 to fold in before the children are filed. Revision 5:

| Finding | Change | Section |
| --- | --- | --- |
| F1 drop "no parent" | An operator's password change, own sign-out-everywhere and recovery-code reset remove every `two_factor` passkey, whatever its parent, with its chain (the reset keeps none); setup passkeys and those under them with a passkey's own proof stay; residual narrowed to a hijacked session inside the operator's own passkey proof; stale disable/reset line fixed | §3.2, §7.1, §11, Q16; PK3 |
| F2 setup credential after the first factor | Narrowed to whoami, registration and own sign-out in the confirming transaction, losing the password route; at most one more passkey; ends at it, on Skip or at its 15-minute expiry | §7.1, §9.4; PK4 |
| F3 pending reset | The hashed-record option; resend dropped | §8.4; PK4 |
| F4 `self_made` | A non-self-made sign-out says passkeys were left and why; passkey sign-in and hand-off redeem sessions added to `provenance.go`'s list | §7.1; PK3, PK4 |
| F5 host command | Owner removal re-enrols with `conchd operator setup`; PK10 documents `recover` on `optional` for a stolen passkey | §7.1; PK10 |
- 2026-12-17, `security-reviewer` fourth re-review of revision 5: **APPROVE**, four one-clause precisions needing no further round. Revision 6:

| Finding | Change | Section |
| --- | --- | --- |
| T1 narrowing order | Narrowed once a password is set and the first factor confirmed, whichever comes second | §7.1; PK4 |
| T2 `passkeys_left` | Set from the caller's own session and account only; another principal's revoke-all answers identically; field in §9.1 | §7.1, §9.1, §9.2; PK3 |
| T3 new `self_made` sessions | Only the passkey sign-in and the hand-off `sign_in` redeem; a `reauth` redeem changes no provenance; #2042 list | §7.1; PK3 |
| T4 subject | `conchd operator recover` named as what removes and clears | §7.1 |
| Reset keeps its own passkey (coordinator's decision) | The passkey that completed an operator's recovery-code reset stays; its `two_factor` children go; PK10 notes a no-keep-list password change | §7.1; PK3, PK4, PK10 |
