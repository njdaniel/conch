# Passkeys (WebAuthn): a second factor and a way to sign in

- **Status:** Proposed, 2026-12-17. Design only: nothing here is implemented, and no child issue starts until Nick accepts the ADR.
- **Issue:** [#3035](https://github.com/njdaniel/conch/issues/3035), from recommendation R6 of the [Fluxer competitive analysis](../reviews/fluxer-competitive-analysis.md).
- **ADR:** ADR-025, *Passkeys as a second factor and a sign-in method* (Proposed), in its own PR (`adr/3035-passkeys`). Nick accepts it by merging.
- **Blocked by:** [#2989](https://github.com/njdaniel/conch/issues/2989) (persistent auth, P1) for implementation. The design runs in parallel.
- **Security review:** not yet run. The issue's acceptance needs a `security-reviewer` pass over this note and the ADR before Nick decides. Its findings go in §14.

## 1. Summary

| # | Question | Recommendation |
| --- | --- | --- |
| 1 | Role | **Both.** A passkey is a second factor beside TOTP, and, when the authenticator verified the user (`UV`), a sign-in on its own. A UV assertion is also a fresh step-up proof. ADR-012's `required` comes to mean "a second factor: TOTP or a passkey". |
| 2 | Who | **Every person with a password:** owners, operators and members. Never guests, agents or script credentials. The first client work targets operators. |
| 3 | Clients | **Browser:** native WebAuthn on the server's origin. **Desktop:** a hand-off to the system browser, on all three platforms. **Android:** the same hand-off through a Custom Tab; native Credential Manager later and only for public servers. **CLI:** no ceremony in v1; a loopback hand-off later. |
| 4 | RP ID | A host setting, `CONCHD_PASSKEY_RP_ID`, off by default. It must be **the instance's exact host name**, never a parent domain, never an IP address. A domain change means enrolling again. IP-only servers have no passkeys. `.local` names are not supported. |
| 5 | Recovery | No new backup-code class. Operators are told to enrol two second factors. Losing the only one: the existing recovery code path (with the other factor), or `conchd operator recover`, which now removes passkeys too. A password reset removes the account's passkeys. |
| 6 | Dependency | **A minimal in-repo verifier** (`internal/webauthn`): strict CBOR subset, COSE keys for ES256, EdDSA and RS256, attestation `none` only, no new module. The library fallback is `github.com/go-webauthn/webauthn` v0.18.2 with a Go 1.26 bump. |
| 7 | Schema | Additive only: new passkey types, two optional request fields, one optional field on `AuthStateV1`, one new `LoginNext` value sent only to clients that ask for it. **No version bump.** |
| 8 | Multi-community | Passkeys are **instance-account** factors, like TOTP in ADR-024's table. One RP ID per instance. Communities never add or remove them; a community's policy can require a second factor, which a passkey satisfies. |

## 2. Context

### 2.1 What exists

- **Passwords for every person** (ADR-009 item 5), Argon2id, with per-name and per-address windows (`internal/server/login.go`).
- **Operator TOTP** (ADR-009 item 6, ADR-012). An enrolled operator's `POST /v1/login` answers `next: totp` and a challenge bound to the keyed client address. `POST /v1/login/totp` completes it inside one IMMEDIATE transaction (`CompleteTOTPLogin` in [operator_auth.go](../../internal/server/store/operator_auth.go)). The first authenticator is enrolled only through a setup-scoped credential that a host-made setup token gives (review F7, [guests-and-accounts.md](guests-and-accounts.md) §5.2).
- **`CONCHD_OPERATOR_TOTP=required|optional`** ([ADR-012](../adr/ADR-012-optional-operator-totp.md) item 1). Under `optional`, an operator is asked for a code only when one is enrolled.
- **Kept operator sign-ins** on the desktop (30 days hard, 14 idle) and the Android app (14 / 7), minted only after the code step (ADR-012's desktop and phone amendments). The step-up amendment's rules: a kept sign-in never holds a proof by itself; `recentAuthRoutes`, every approval decision from a kept sign-in, operator member links from app sessions and an owner's audit export need a proof of the password and, if enrolled, a current code. The proof lasts 10 minutes and slides to a 30-minute cap.
- **The password-only kept class** of #2989 P1 (ADR-012's last amendment, Proposed): an operator with no authenticator may keep a desktop sign-in with the password alone, on servers whose host opts in. Confirming an authenticator revokes that operator's password-minted kept sign-ins.
- **Recovery** (ADR-018): operator-assisted reset links, recovery codes ([recovery_codes.go](../../internal/server/store/recovery_codes.go)), optional email, and host recovery. `conchd operator recover` ([cmd/conchd/operator.go](../../cmd/conchd/operator.go)) revokes every credential, removes the authenticator, invalidates recovery codes and prints a setup token.
- **Sign-in on each client:** the browser posts the form itself ([SignIn.tsx](../../web/src/SignIn.tsx)). The desktop renderer runs at `conch-app://ui/` ([scheme.ts](../../desktop/main/scheme.ts)) and never sees a token: main makes every sign-in request (`signIn` in [ipc.ts](../../desktop/main/ipc.ts)). The CLI signs in with a password (and code) or a sign-in or device link (`conch login --link`, [internal/cli/auth.go](../../internal/cli/auth.go)). Device links are members-only (`ErrDeviceLinkNotAllowed`).
- **The web client's policies** ([static.go](../../internal/server/static.go)): `script-src 'self'`, `connect-src 'self'`, and a `Permissions-Policy` naming microphone, camera and display capture.

### 2.2 History

ADR-009's first draft was passkey-first: discoverable passkeys for members, `go-webauthn` v0.18.2 measured at twelve modules, RP ID and origin settings, the ceremonies and a `passkeys` table (commit `585319ef`, design §6). Nick chose passwords first (ADR-009 item 5: "No WebAuthn dependency … Passkeys/OIDC are deferred"). The sign-in-friction design (PR #2986, Q7, accepted 2026-12-16) asked for a separate WebAuthn track with its own ADR and a dependency decision. ADR-012's password-only amendment lists WebAuthn as the stronger alternative "for sensitive servers". This note reuses the first draft's ceremony and storage work where it still fits, and replaces its member-only scope, its library choice and its desktop assumption.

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

## 3. Question 1: the role

### 3.1 Recommendation: both, with user verification deciding which

A passkey assertion proves possession of a key bound to this server's RP ID, and the browser binds it to the origin, so it cannot be phished to another site. When the authenticator also sets the **UV** flag (it checked a PIN or biometric), the assertion proves a second factor of its own. Conch uses that line:

| Assertion | Counts as | Where |
| --- | --- | --- |
| UP only (a touch, no PIN) | **A second factor**, in place of a TOTP code, after the password | the code step of sign-in, re-authentication, recovery-code redemption for operators |
| UP + UV | **A complete sign-in**, and a complete step-up proof | "Sign in with a passkey" with no name or password; the re-authentication prompt; the code step as well |

The server reads UV from the authenticator data's flags, never from what it asked for. It asks for `userVerification: "required"` on the passwordless path and the stand-alone step-up, and `"preferred"` for the second-factor path, so a plain security key still works there.

### 3.2 How it fits ADR-012

- **"Second factor" replaces "authenticator"** in ADR-012 items 1–5 and in every amendment: a confirmed TOTP **or** at least one live passkey. `CONCHD_OPERATOR_TOTP` keeps its name and values. `required`: an operator needs a second factor to sign in at all. `optional`: an operator is asked for one only when they have one.
- **An operator with any second factor** is answered with a second-factor step at `POST /v1/login`, as an enrolled TOTP operator is today. The step names which factors the account has. The client offers each.
- **A UV passkey sign-in satisfies `required`** for operators and owners, alone. It is both factors at once and phishing-resistant, which is more than password plus TOTP.
- **The first second factor of an operator is enrolled only through the host** (review F7 stands). A passkey can be the first: the setup page, on a setup-scoped credential, offers "Add a passkey" beside the authenticator app. Further passkeys need a full session and a fresh two-factor proof. Without this rule, a password thief on an `optional` server could add their own passkey, after which the real operator's password alone no longer signs in.
- **The lock-out guard** (ADR-012 item 3) counts an owner as able to sign in when they have a password and a second factor (TOTP or a live passkey), or a live user-verifying passkey. Removing one's last second factor is refused while the guard would fail.
- **Turning password-only off** (ADR-012 item 4) warns about owners and operators with *no second factor*; one with a passkey and no TOTP is not counted.
- **Kept sign-ins** (desktop and phone amendments) may be minted after any two-factor sign-in: password and code, password and passkey, or a UV passkey. The desktop path runs through the hand-off of §5.3.
- **#2989's password-only kept class:** adding a passkey as an operator's first second factor revokes that operator's password-minted kept sign-ins in the same transaction, as `ConfirmTOTP` does. The mint-factor column gains `passkey`.

### 3.3 Step-up

The step-up amendment's item 5 is unchanged in scope. What changes is what a proof is:

| Proof | Accepted for |
| --- | --- |
| Password + TOTP code (today) | everything in the step-up class |
| Password + passkey (UP) | everything in the step-up class |
| **A UV passkey alone** | everything in the step-up class |
| A UP-only passkey alone | **nothing**. The step-up amendment rejected code-only step-up because a thief with the laptop often has the key too. A key without a PIN is in the same bag. |
| Password alone | only where ADR-012 and #2989 already allow it (no second factor enrolled) |

The proof is bound to the credential that made it, lasts 10 minutes and slides to 30, exactly as today. Its audit detail records the factor (`totp`, `passkey`, `passkey_uv`). **Every approval decision from a kept sign-in needs a proof (phone amendment, decision B), so this change is approval-path:** its implementation carries the end-to-end test of request → notify → resolve → audit for a decision made under a passkey proof, is labelled `approval-path`, and Nick merges it.

### 3.4 Alternatives

| Choice | Why not |
| --- | --- |
| Second factor only | Loses the convenience case: a touch with a PIN signs in, with no typed password to phish or reuse. |
| Passwordless only | Every client without WebAuthn (the CLI, IP-only servers, Linux desktops before the hand-off) would lose sign-in. |
| Remove the password once a passkey exists | Out of scope for v1. The password is the recovery path and the CLI's way in. A later issue can offer it. |
| Count any passkey assertion as a full proof | A UP-only key and the laptop are stolen together; see the step-up amendment's reasoning. |

## 4. Question 2: who

**Recommendation: every human principal with a password: owners, operators and members.**

- **Members** gain phishing-resistant, passwordless sign-in. Members have no second factor requirement today, so for them a passkey is a sign-in method, not an MFA rule. A member's password alone still signs them in. Member MFA ("require my passkey") is a separate, later question.
- **Operators and owners** get the second-factor and step-up rules of §3. They are the first client target: Nick's daily account is an operator with a YubiKey (sign-in friction, #2986).
- **Guests** never (ADR-009 item 3: no durable credentials; a visit cannot be recovered).
- **Agents and script credentials** never. Agents do not sign in with a password, and their equivalent of step-up is the manifest and the approval gate (step-up amendment, item 5). Nothing here narrows what an agent may do.

**Why not operators only first:** the server work is the same for every account, and splitting it means a second schema and route review later. Members are the larger phishing target on open servers. The client order (§13) still puts operators first.

**Removing someone else's passkey.** An operator with `act_as_members` and a fresh proof may *remove* (never add) a member's passkeys, as recovery help; only an owner may act on an owner or operator, as for every other credential. Each removal is audited and leaves an account notice.

## 5. Question 3: clients

### 5.1 Browser (`web/`)

- The ceremony runs in the page at `https://<host>/app/`, the RP ID's own origin. `navigator.credentials` is not governed by `connect-src` or `script-src`, so the CSP needs no change and no inline script.
- **`Permissions-Policy`:** add `publickey-credentials-get=(self), publickey-credentials-create=(self)` to the web client's policy, and `=()` for both to `denyPermissionsPolicy`, so the API is explicit, like the media features.
- The browser converts the server's options with `PublicKeyCredential.parseCreationOptionsFromJSON` / `parseRequestOptionsFromJSON` and `toJSON()` where the browser has them (WebAuthn L3's JSON serialization methods), with a small hand-written base64url fallback for older browsers. No library.
- **Where it shows:** "Sign in with a passkey" on the sign-in form, and the passkey choice in the second-factor step; **Your passkeys** in Settings (add, rename, remove, each "added from \<sign-in\> on \<date\>"); the passkey option in `Reauth.tsx`. Conditional mediation (passkeys in the name field's autofill) is optional polish.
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

The pattern of OAuth for native apps (RFC 8252) with PKCE (RFC 7636): main opens the server's own page in the person's default browser, the ceremony runs there on the real origin, and the result comes back to main, bound to a secret only main holds.

1. **Begin (main).** Main makes a 32-byte verifier and sends `POST /v1/passkeys/handoffs` with `purpose` (`sign_in` or `reauth`), `code_challenge` (SHA-256 of the verifier), and for a sign-in `client: "desktop"`, `device_name` and `keep` (main supplies these only after `operatorKeepAvailable()`, as for `loginTotp` today). A `reauth` hand-off is sent with the desktop's bearer, and its proof will land on that credential. The server stores the hand-off (5 minutes, in memory, capped per address and in total), with the keyed client address, and answers an id and the URL `https://<rp-id>/app/passkey#handoff=<id>` (the id in the fragment, out of server logs).
2. **Open.** Main opens that URL with `shell.openExternal`, only when its origin is the bound profile's origin.
3. **Ceremony (browser).** The page says "Sign in to the Conch app on \<device name\>, started at \<time\>. Continue only if you started this in the app just now." It runs the ordinary passkey ceremony, naming the hand-off. The server verifies the assertion, then **refuses a hand-off completed from a different keyed client address than it began from** (the pending-login rule of review F14). On success it marks the hand-off complete and answers a one-use return code.
4. **Return.** The page navigates to `conch://passkey?handoff=<id>&code=<code>`. Conch already registers the `conch:` scheme for invites ([invites.ts](../../desktop/main/invites.ts)). Where the link does not arrive (no registered handler), the page shows the code with "Type this only into the Conch app on this computer".
5. **Redeem (main).** `POST /v1/passkeys/handoffs/{id}/redeem` with the return code and the verifier. One use. A sign-in answers `LoginResponseV1` (kept when asked and allowed); a re-authentication answers `ReauthResponseV1`. Main seals a kept credential under the desktop amendment's rules, unchanged.

**Why it is not phishable as a device code is.** In device-code phishing, the attacker starts the flow and lures the victim to finish it. Here the attacker holds the verifier but never receives the return code: it goes to the victim's own machine. The address binding refuses a victim finishing elsewhere. The residual is a person persuaded to read the code to someone; the page's wording is the control.

**What it gains:** one path on Linux (including under XWayland, since the ceremony is the browser's), Windows and macOS. Every authenticator the browser supports works: security keys, Windows Hello, iCloud Keychain, password managers, and a phone over the hybrid transport. No new Electron capability, entitlement or native module.

**Measured in the spike (PK1):** whether a dual-stack machine sends the browser's and main's requests from the same address; if not, the binding compares /64 for IPv6, or the hand-off falls back to a stronger on-page confirmation.

### 5.4 Android (#2755, #2857)

- **v1: the same hand-off**, opened in a Custom Tab, returning through the app's `conch:` link. It works for any server the phone can reach over trusted `https`, and needs no server file or Google lookup.
- **Native Credential Manager: later, opt-in, public servers only.** It needs `assetlinks.json` with the release certificate's fingerprint on every server, retrievable by Google, and the server must accept the `android:apk-key-hash:` origin. `conchd` could serve the file itself (the release fingerprint is public) behind a host setting, and accept that origin only for the release certificate (never the public debug keystore; phone amendment item 3). It is a separate child, after the hand-off.
- Kept phone sign-ins: a passkey sign-in counts as the two factors the phone amendment requires at mint.

### 5.5 CLI

- **v1: no ceremony.** A terminal has no WebAuthn API. Management has parity (ADR-001): `conch passkeys list|rename|remove`, and the CLI's re-authentication accepts only password and code.
- **Who loses what:** a member signs in with the password or a device link, as today. An operator with a passkey and no TOTP **cannot sign in with the CLI** until the loopback hand-off ships; `conch login` says so and suggests enrolling TOTP as well, or a script credential.
- **Later (PK8):** the §5.3 hand-off with an RFC 8252 loopback redirect (`http://127.0.0.1:<port>/`) instead of `conch:`. The server routes are the same.

## 6. Question 4: RP ID and origins

### 6.1 Settings

- **`CONCHD_PASSKEY_RP_ID`** (flag `--passkey-rp-id`): the host name people reach this instance at. Empty means passkeys are **off**: the routes answer `503 passkeys_unavailable`, `GET /v1/join` says `passkeys: false`, clients hide the buttons.
- **`CONCHD_PASSKEY_ORIGINS`**: the exact origins accepted in `clientDataJSON`. Default `https://<rp-id>`. An origin on a port other than 443 names it. `http://localhost:<port>` only when the RP ID is `localhost` (development).
- Read at start only, logged on a line of their own, and recorded in the store so a change is audited, like `CONCHD_OPERATOR_TOTP`.
- **Never derived from the `Host` header.** A header-derived RP ID follows whatever a proxy forwards.

### 6.2 Rules enforced at start

`conchd` refuses to start when:

1. the RP ID is an IP literal, has a scheme, port, path or trailing dot, or is a single label other than `localhost`;
2. an origin's host is not **exactly** the RP ID. The spec allows a parent domain as RP ID; Conch does not. Several instances often run as subdomains of one domain (`a.example.com`, `b.example.com`). With RP ID `example.com`, a page on any of them could request assertions for passkeys registered on the others, so a compromised or malicious instance could sign in to its sibling. Exact host keeps "servers never trust each other" (#2986 §3);
3. an origin is `http` and the RP ID is not `localhost`;
4. a related-origins setting is given (not supported in v1, §6.4).

Every check of an assertion compares the RP ID hash in authenticator data with SHA-256 of the configured RP ID, and `clientDataJSON.origin` with the configured origins **exactly** (scheme, host and port; no subdomain matching, no prefix matching). The webauthn-rs advisory [GHSA-22w3-693w-x895](https://osv.dev/vulnerability/GHSA-22w3-693w-x895) (2026) is an example of the subdomain-matching mistake.

### 6.3 Deployments

| Deployment | Passkeys |
| --- | --- |
| `https://chat.example.com` behind Caddy (the documented deployment) | Yes, RP ID `chat.example.com`. |
| `http://localhost:8080` (development) | Yes, RP ID `localhost`. |
| A bare IP, any scheme | **No.** The spec forbids an IP RP ID. Clients hide passkeys and say why. Password and TOTP work as today. |
| `http://` on a LAN name | **No**: not a secure context. |
| `https://conch.local` or another private name with a certificate the devices trust | **Not supported.** Chrome is reported to refuse `.local`; Chromium refuses a certificate error. `conchd` starts (the name is valid) but logs a warning; `docs/deploy.md` says to use a real domain, such as a subdomain of one the host owns with a DNS-validated certificate. |
| Several instances on one domain's subdomains | Yes, each with its own exact RP ID. Passkeys of one never work on another. |

### 6.4 When the domain changes

A passkey belongs to its RP ID forever. **Recommendation: enrol again.**

- `conchd` stores the RP ID on each passkey row. At start with a different RP ID it keeps the old rows, marks them unusable (`rp_id` mismatch), audits the count, and logs which owners and operators are left **with no usable second factor**, as ADR-012 item 4 does. It does not refuse to start: the host is moving the server, and `conchd operator setup` re-enrols those operators.
- Everyone with a password (everyone, in v1) can still sign in: members with the password; operators with password and TOTP if they have it, otherwise through host setup. Then they add passkeys on the new domain.
- **Related Origin Requests (later, optional):** keep the old RP ID and list the new origin at `https://<old-domain>/.well-known/webauthn`. It needs the old domain to stay served, works in Chrome and Safari only, and an unsupporting browser fails with `SecurityError`. Not worth the setting in v1; a follow-up if a real move needs it.
- Moving back restores the old rows (they were never deleted).

## 7. Question 5: recovery

### 7.1 Recommendations

- **No new "backup codes".** Fluxer's backup codes are second-factor bypass codes, which would be a second password. Conch already has ADR-018 recovery codes (reset the password) and host recovery (reset the second factor). Adding a third class adds a secret to guard and a flow to test for little gain on self-hosted servers whose host can always recover.
- **Enrol two.** When an operator adds their first second factor, the page asks them to add another: a second passkey, or TOTP beside it. **Your passkeys** shows a warning while an operator has exactly one second factor.
- **Losing the only passkey**:
  - *member:* sign in with the password and remove the lost passkey. Lost password too: ADR-018 (operator-assisted link, recovery code, email). The reset removes every passkey (below).
  - *operator with TOTP too:* sign in with password and code, remove it.
  - *operator with no other second factor:* `conchd operator recover` on the host. It now removes every passkey of that operator as well as the TOTP secret, in the same transaction, and audits the count. The printed setup token re-enrols a passkey or TOTP.
- **ADR-018's recovery-code reset for an operator** needs "a current TOTP code" today. It becomes "a current second factor": a code or a passkey assertion, checked in the reset transaction.
- **A password reset removes the account's passkeys** (any ADR-018 path). A reset means the account was lost or taken, and a passkey a thief added would otherwise survive it. The person adds passkeys again after signing in. A **password change** (the person knows the old password) keeps them, and the change form lists them with a remove button.
- **Disable and hide** revoke passkeys as they revoke credentials. Enable revives none.
- **Sign out everywhere** ends credentials, not passkeys, but its dialog lists passkeys added in the last 24 hours and offers to remove them (the first draft's §6.5).
- **Notices:** each passkey added or removed leaves an in-app account notice and an audit row. The notice names the sign-in it was added from.

### 7.2 Backup restore

A backup restore invalidates recent-auth proofs and recovery-code sets today. Passkeys are public keys and the counter. After a restore, the counter may be behind; the counter rule (§8.3) tolerates an authenticator ahead of the store. A passkey removed after the backup comes back with it: `conchd restore` therefore marks every passkey added or removed after the backup's time as needing review, and audits it, and the restore help says to check **Your passkeys**. (Child PK3 decides whether to revoke passkeys added after the backup instead; the conservative default is revoke.)

## 8. Question 6: the verifier

### 8.1 What has to be verified

For a passkey-only relying party that asks for attestation `none` (WebAuthn L3 §7.1 and §7.2):

- **Registration:** parse `clientDataJSON` (type, challenge, origin, `crossOrigin` false, no `topOrigin`); decode the attestation object (CBOR map: `fmt`, `attStmt`, `authData`); parse authenticator data (RP ID hash, flags UP/UV/BE/BS/AT/ED, counter, AAGUID, credential id, COSE public key, extensions to skip); accept `fmt: "none"` with an empty statement; check the key's algorithm is one asked for.
- **Assertion:** the same client-data checks; parse authenticator data; verify the signature over `authData || SHA-256(clientDataJSON)` with the stored COSE key; apply the UP, UV and counter rules.
- **Algorithms:** ES256 (`-7`, P-256), EdDSA (`-8`, Ed25519), RS256 (`-257`, for older Windows Hello). All in the Go standard library (`crypto/ecdsa`, `crypto/ed25519`, `crypto/rsa`).

### 8.2 The options

| | **A. In-repo verifier** (recommended) | **B. `go-webauthn/webauthn`** |
| --- | --- | --- |
| New modules | none | v0.18.2: `go-webauthn/webauthn`, `go-webauthn/x`, `fxamacker/cbor/v2`, `x448/float16`, `go-viper/mapstructure/v2`, `golang-jwt/jwt/v5`, `google/go-tpm`, `tinylib/msgp`, `philhofer/fwd`, plus bumps to `golang.org/x/crypto` and `x/sys` (the first draft measured twelve modules in the build) |
| Go version | unchanged (1.25) | v0.18.2 needs **Go 1.26** (`go.mod`, CI's `go-version-file`, possibly the lint pin). v0.18.0 stays on 1.25 but misses two relying-party fixes (#794 challenge validation in `finish`, #795) |
| Code to review | estimated 1,000–1,500 lines with tests: a CBOR subset (~300), COSE keys (~200), authenticator data (~150), client data and ceremonies (~300), test vectors and fuzz targets | non-test Go in the modules (counted 2026-12-17): `webauthn` 19,634 lines, `x` 13,281, `cbor` 8,942, `go-tpm` 22,299. Most is attestation formats (TPM, Android key, SafetyNet, Apple, FIDO U2F, compound) and metadata that Conch never evaluates but compiles in |
| Audit surface | only what Conch uses; every byte path reviewed by `security-reviewer` | a large, well-used library; reviewers must still check Conch's configuration of it (origins, RP ID, UV, counter) |
| Maintenance | Conch owns spec changes; the subset is small and WebAuthn L3 is a Recommendation | pre-1.0 releases change APIs (0.17 → 0.18 within months); each bump is a dependency review and an allowlist edit |
| Risk | hand-written verification on a security path: a missed check (RP ID hash, flags, origin, type) or a CBOR parser bug | a misconfiguration, or a bug in code paths Conch does not need |
| Precedent | the Android Keystore module was written in-repo for the same reasons (phone amendment, Consequences); ADR-009 item 5 kept WebAuthn out of `go.mod` | Argon2id came from `x/crypto` because writing it is not reasonable; WebAuthn's subset is |

### 8.3 Recommendation: A, under these limits

- **Package `internal/webauthn`**, no exported state, one error type. Input: options it made, the browser's JSON, the stored key. Output: a verified registration or assertion, or a refusal naming the failed check (logged, never returned to the caller).
- **CBOR:** definite lengths only; major types 0–5 and 7 (`false`, `true`, `null`); no tags, floats, indefinite lengths or duplicate map keys; depth ≤ 4; the whole input ≤ 16 KiB; integer keys in COSE maps, text keys in the attestation object. Anything else is a refusal.
- **Attestation:** `none` only. Browsers replace the statement with `none` when the RP asks for it (WebAuthn L3 §5.4.7, the client "may replace"); the spike records every format seen across the test matrix (Chrome, Firefox, Safari, Windows Hello, iCloud Keychain, Google Password Manager, a YubiKey). If a common authenticator sends `packed` self-attestation anyway, child PK1 adds `packed` without `x5c` (a signature by the credential key, ~30 lines). No trust chains, no metadata service, no network fetch.
- **Counter rule** (from the first draft): with `new` the assertion's count and `stored` the row's, refuse when `new <= stored` unless both are 0 (synced passkeys report 0). A refusal is audited `passkey_refused reason=counter`, and the passkey is left for the person to see.
- **Tests:** hand-built vectors for each algorithm and each refusal; recorded ceremonies from each authenticator in the matrix (public keys and signatures only, no secrets); table-driven refusals, one per check; Go fuzz targets for the CBOR decoder, authenticator data and the whole registration and assertion paths, in CI with a time budget.
- **Optional differential test:** a separate module under `spikes/` (not `conchd`'s `go.mod`) that runs the same recorded ceremonies through `go-webauthn` and compares verdicts. It is a test tool only; if Nick prefers not to have it even there, the recorded vectors stand alone.

**If Nick prefers B:** `github.com/go-webauthn/webauthn` at v0.18.2, a `deps-allowlist.txt` line with his sign-off and the date, the Go 1.26 bump in its own PR first, attestation `none`, the metadata service never constructed, and Conch's own exact-origin and challenge checks around the library's.

## 9. Question 7: schema

All additive under the `schema-change` skill; **no version bump**. Nick signs off on the new shapes with the ADR (they are new types, so the compatibility check holds).

### 9.1 New types (`pkg/schema/passkey.go`)

| Type | Fields |
| --- | --- |
| `PasskeyV1` | `id`, `label`, `created_at`, `last_used_at?`, `added_from` (the label of the sign-in that added it), `backup_eligible`, `backed_up`, `user_verifying` (UV seen at registration), `transports []string`, `usable` (false after an RP ID change) |
| `ListPasskeysResponseV1` | `passkeys []PasskeyV1` (empty slice, never null) |
| `RenamePasskeyRequestV1` | `label` (display-name rules, 100 characters) |
| `PasskeyCreationOptionsV1` | the WebAuthn L3 JSON form of `PublicKeyCredentialCreationOptions` (`PublicKeyCredentialCreationOptionsJSON`), as Go types: `rp`, `user`, `challenge`, `pubKeyCredParams`, `timeout`, `excludeCredentials`, `authenticatorSelection`, `attestation: "none"`, `hints` |
| `PasskeyRequestOptionsV1` | the JSON form of `PublicKeyCredentialRequestOptions`: `challenge`, `timeout`, `rpId`, `allowCredentials`, `userVerification`, `hints` |
| `PasskeyRegistrationV1`, `PasskeyAssertionV1` | the JSON form of the browser's `PublicKeyCredential` (`RegistrationResponseJSON`, `AuthenticationResponseJSON`): `id`, `rawId`, `type`, `response{…}`, `clientExtensionResults`, `authenticatorAttachment` |
| `BeginPasskeyResponseV1` | `ceremony` (opaque id) and one of the two option types |
| `FinishPasskeyRegistrationRequestV1` | `ceremony`, `label`, `credential PasskeyRegistrationV1` |
| `PasskeyLoginRequestV1` | `ceremony`, `credential PasskeyAssertionV1`, plus `keep`, `client`, `device_name` as on `LoginRequestV1` |
| `PasskeyHandoffRequestV1` / `PasskeyHandoffV1` / `RedeemPasskeyHandoffRequestV1` | §5.3: `purpose`, `code_challenge`, `client`, `device_name`, `keep`; `handoff`, `url`, `expires_at`; `return_code`, `code_verifier` |

Writing the WebAuthn JSON forms as `pkg/schema` types (rather than passing `json.RawMessage` through, as the first draft did) keeps rule 2 of CLAUDE.md and lets `web/src/schema/` generate them.

### 9.2 Additions to existing types

| Type | Addition | Compatibility |
| --- | --- | --- |
| `LoginRequestV1` | `second_factors []string` (optional): the factors the client can complete, `["totp","passkey"]` | Old clients omit it and get today's answers. |
| `LoginNext` | `second_factor` | Sent only when the request listed `passkey`. Its response carries `challenge`, `factors` (what the account has) and `passkey_options?`. A client that did not list `passkey` gets `next: totp` when the account has TOTP, or `401 second_factor_unsupported` when it has only passkeys. |
| `TOTPLoginRequestV1` | nothing. A new `POST /v1/login/passkey` completes the challenge with `PasskeyAssertionV1`. | |
| `ReauthRequestV1` | `ceremony?`, `passkey? PasskeyAssertionV1` (password optional when a UV assertion is given) | Additive. |
| `AuthStateV1` | `passkeys int` (live, usable passkeys), `factors []string` on the credential's mint (§9.3) | `omitempty`; old clients ignore. `totp_enrolled` keeps its meaning. |
| `JoinInfoV1` / health | `passkeys bool` | Additive. |
| Error vocabulary | `passkeys_unavailable`, `passkey_invalid` (the one answer of a failed ceremony), `second_factor_unsupported`, `passkey_last_factor` | Additive. |

### 9.3 Store

- `passkeys` table as in the first draft (§6.5 of commit `585319ef`), plus `rp_id TEXT NOT NULL`, `uv_at_registration`, and `added_by_credential_id`.
- `principals.webauthn_user_handle`: 32 random bytes, made at the first registration, never the row id or the name.
- `credentials.mint_factors`: `password`, `password+totp`, `password+passkey`, `passkey_uv`; extends #2989's mint-factor column (NOT NULL, no default, so an insert path that forgets it fails).
- Ceremony state in memory only, with the first draft's caps (5 minutes; 4 per principal, 8 per address, 10,000 in all).

### 9.4 Routes

| Route | Who |
| --- | --- |
| `POST /v1/passkeys/register/begin`, `…/finish` | a full session of a person with a password, a fresh proof, made by the person themself; an operator also needs an existing second factor (F7), or a setup-scoped credential for the first |
| `GET /v1/passkeys/mine`, `PUT`/`DELETE /v1/passkeys/mine/{id}` | own; `DELETE` needs a proof; removing an operator's last second factor is `409 passkey_last_factor` |
| `POST /v1/passkeys/login/begin`, `…/finish` | anonymous; per-address and server-wide buckets of their own |
| `POST /v1/login/passkey` | anonymous, the second-factor step of a pending login |
| `POST /v1/passkeys/handoffs`, `POST /v1/passkeys/handoffs/{id}/redeem` | anonymous (`sign_in`) or bearer (`reauth`) |
| `GET /v1/principals/{id}/passkeys`, `DELETE /v1/passkeys/{id}` | operator with `act_as_members` and a proof; owners only for owners and operators; in `recentAuthRoutes`? Removal is a reduction, but of someone else's sign-in: **yes**, a proof |

MCP: none in v1. Passkeys are a human's ceremony; the AI admin gains no passkey action.

## 10. Question 8: multi-community instances (#3017, ADR-024 draft)

- **Passkeys are an instance-account factor.** ADR-024's design table ([03-identity-authz.md](multi-community/03-identity-authz.md) §3.3) puts "Password, TOTP, recovery codes, recovery email" on the instance account; passkeys join that row. They live in `instance.db`, with the account, not in any community database. A community restore or import cannot add, remove or roll back a passkey.
- **One RP ID per instance.** Communities are paths (`/c/<slug>/…`) on the instance's one origin (ADR-024 decision 9), so the exact-host rule of §6.2 already gives one RP ID for all of them. A passkey works in every community the account is linked to, as the password does. No per-community RP ID or subdomain exists to choose.
- **The user handle** is per instance account, so communities cannot correlate it; the authenticator shows the instance username, which ADR-024 shows only to its holder.
- **Session class and factors.** ADR-024 records on each instance credential "the factors used: password, TOTP, kept or not". `mint_factors` (§9.3) is that record, with `passkey` and `passkey_uv` added. A community's stricter policy (`require_totp_for_operators`) becomes `require_second_factor_for_operators`, which TOTP or a passkey satisfies. A later `phishing_resistant` level (passkey only) is possible and out of scope.
- **Step-up per (credential, community)** (ADR-024 D14) can be made with any proof of §3.3. The authority epoch and restore generation rules are unchanged.
- **Instance admins** "always need TOTP" in the draft. This design proposes "always need a second factor: TOTP or a passkey", and step-up with a proof of §3.3. Because ADR-024 is not accepted, that is a one-line change for its next revision, not an amendment here.
- **No community authority over passkeys.** Community operators cannot list, add or remove an account's passkeys (the account is not theirs). Removing another account's passkey is an instance-admin action under break-glass rules.
- **Single mode** (today, and the default after ADR-024) is exactly §3–§9.

## 11. Security considerations

| Risk | Mitigation |
| --- | --- |
| Phishing | The browser binds the assertion to the origin and the RP ID; the server checks both exactly. This is the main gain over TOTP. |
| A sibling instance on the same domain | Exact-host RP ID (§6.2). |
| A password thief adds their own passkey | Registration needs a fresh proof; an operator's first second factor only through the host (F7); a notice and an audit row for each addition; a reset removes all passkeys; the sign-out-everywhere dialog offers to remove recent ones. |
| A stolen security key without a PIN | UP-only is a second factor, never a sign-in or step-up alone (§3.1). |
| A stolen key with its PIN, or an unlocked phone with synced passkeys | Same as stolen password plus code today. Revoke from **Your passkeys**, from another owner, or on the host. |
| A cloned authenticator | Counter rule (§8.3); refusals audited. Synced passkeys report 0 and are not protected by it; `backed_up` is shown. |
| Desktop hand-off abuse (device-code phishing) | Return code delivered to the local machine only; PKCE verifier held by main; address binding; short lifetime; one use (§5.3). |
| Replay of a ceremony | Challenges are 32 random bytes, bound to purpose and (for registration) principal, spent at first finish, 5 minutes. |
| CBOR or COSE parser bugs | Strict subset, size and depth limits, fuzzing in CI (§8.3). |
| Account enumeration | Passwordless begin needs no name; every failure is `passkey_invalid`; the second-factor step only follows a correct password, as TOTP does today. |
| Lock-out after a domain change | Passwords remain; start-time warning names owners left without a second factor; host setup re-enrols (§6.4). |
| Approval decisions under a passkey proof | Approval-path end-to-end test; Nick merges (§3.3). |

## 12. Decisions for Nick

| # | Question | Recommendation |
| --- | --- | --- |
| Q1 | Passkeys as a second factor and as a sign-in method? | **Both**, the line drawn by UV (§3.1). |
| Q2 | Does a UV passkey sign-in satisfy `CONCHD_OPERATOR_TOTP=required`, and a UV assertion alone count as a step-up proof? | **Yes** to both. A UP-only key never stands alone. |
| Q3 | Who? | **Every person with a password**, operators first in the clients. Never guests or agents. |
| Q4 | Desktop: system-browser hand-off rather than WebAuthn inside Electron? | **Yes**, on all three platforms (§5.3). |
| Q5 | Android: hand-off first, native Credential Manager later and opt-in? | **Yes.** |
| Q6 | CLI: no ceremony in v1, loopback hand-off later; operators with passkeys and no TOTP cannot use the CLI until then? | **Yes**; the CLI says so. |
| Q7 | RP ID: a host setting, off by default, exact host only, never a parent domain or IP? | **Yes.** |
| Q8 | Domain change: enrol again, Related Origin Requests only as a later option? | **Yes.** |
| Q9 | No separate backup codes; urge two second factors; `operator recover` removes passkeys; a password reset removes passkeys? | **Yes** to each. |
| Q10 | The verifier: in-repo (A) or `go-webauthn` with Go 1.26 (B)? | **A**, attestation `none` only. B needs your sign-off and an allowlist line. |
| Q11 | An operator's first second factor, passkey included, only through the host's setup token? | **Yes** (F7 stands). |
| Q12 | Schema: additive, no version bump, `second_factor` sent only to clients that ask? | **Yes.** |
| Q13 | Multi-community: passkeys on the instance account; propose "TOTP or a passkey" for instance admins in ADR-024's next revision? | **Yes.** |
| Q14 | Passkeys added after a backup's time: revoke at restore, or flag for review? | **Revoke**, audited. |

## 13. Child issues

Drafts, not filed. Each is written to the issue template and starts only after the ADR is accepted and #2989 P1 has landed. Every child touching authentication gets a `security-reviewer` pass. Order: PK1 → PK2 → PK3 → PK4, then PK5 and PK6 in parallel, then PK7 → PK8 and PK9. PK10 can start once PK3 has merged.

### PK1. `internal/webauthn`: a minimal verifier, with an authenticator spike

- **Context:** ADR-025 decision 6 (in-repo verifier, attestation `none`). Design §8. No route, schema or store change.
- **Files:** `internal/webauthn/` (new: `cbor.go`, `cose.go`, `authdata.go`, `clientdata.go`, `ceremony.go`, tests and fuzz targets), `internal/webauthn/testdata/` (recorded ceremonies, public material only). A by-hand spike page under `spikes/passkeys/` that records ceremonies from real authenticators.
- **Acceptance criteria:**
  - registration and assertion verification per §8.1, with the CBOR limits of §8.3;
  - ES256, EdDSA and RS256; any other algorithm refused;
  - `fmt: "none"` accepted; any other format refused unless the spike shows a common authenticator sends `packed` self-attestation, in which case `packed` without `x5c` is added and the issue says which authenticator;
  - exact origin match, RP ID hash match, type, challenge, UP, UV reported, BE/BS reported, counter rule;
  - the spike's results recorded in the PR: formats and algorithms from Chrome, Firefox and Safari, Windows Hello, iCloud Keychain, Google Password Manager and a YubiKey; whether Chrome refuses a `.local` RP ID; whether a dual-stack machine sends the browser's and Electron main's requests from the same address.
- **Required tests:** hand-built vectors per algorithm; recorded ceremonies; one refusal row per check (table-driven); fuzz targets for CBOR, authenticator data, registration and assertion, run in CI with a time budget.
- **Blocked by:** ADR-025 accepted.

### PK2. Schema: passkey wire shapes

- **Context:** design §9.1–9.2; `schema-change` skill; additive, no version bump (Nick's sign-off on the shapes is in the ADR).
- **Files:** `pkg/schema/passkey.go`, `pkg/schema/auth.go` (`LoginRequestV1.second_factors`, `LoginNext` `second_factor`, `ReauthRequestV1`, `AuthStateV1`), the error vocabulary, `pkg/schema/ts.go` and `vocabularies.go` tables, `pkg/schema/testdata/` new fixtures, regenerated `web/src/schema/`.
- **Acceptance criteria:** every type of §9.1 with `Validate`; existing fixtures byte-identical; `scripts/schema-compat.sh` and `scripts/schema-ts-check.sh` pass; base64url fields validated as such; `ListPasskeysResponseV1` never null.
- **Required tests:** golden fixtures per new type; table-driven `Validate` rows; a fixture of a `LoginResponseV1` with `second_factor`.
- **Blocked by:** PK1 (so the JSON forms match what the verifier consumes).

### PK3. Server: storage, settings, registration and management

- **Context:** design §6.1–6.2, §7, §9.3–9.4.
- **Files:** `internal/server/store/passkeys.go` (new), a migration in `store.go`, `cmd/conchd/main.go` (settings and start checks), `internal/server/passkeys.go` (routes), `internal/server/routes.go` (`recentAuthRoutes`), `internal/server/static.go` (Permissions-Policy), `store/disable.go`, `store/hide.go`, `store/passwords.go` (reset removes passkeys), `store/restore.go`, account notices, `docs/deploy.md`.
- **Acceptance criteria:** settings and every refusal of §6.2; RP ID stored and a change audited, old rows marked unusable; register begin/finish for members and for operators with an existing second factor; list, rename, remove; operator removal of another's passkey with `act_as_members` and a proof; disable, hide, reset and restore behaviour of §7; notices and audit rows; `passkeys_unavailable` when off; ceremony caps.
- **Required tests:** table-driven settings; registration by member, operator with TOTP, operator without (refused), guest and agent (refused); a passkey registered on one RP ID unusable after a change; reset removes passkeys and a password change does not; restore; concurrent remove and register.
- **Blocked by:** PK1, PK2, #2989 P2 (mint-factor column).

### PK4. Server: passkey sign-in, second factor and operator policy

- **Context:** design §3.1–3.2, ADR-025 decisions 1–3. Amends the ADR-012 behaviour of `handleLogin`, `CompleteTOTPLogin`, the lock-out guard, `RecoverOperator` and setup.
- **Files:** `internal/server/login.go`, `internal/server/store/operator_auth.go`, `store/mode.go`, the lock-out guard, `cmd/conchd/operator.go`, the setup page's server routes, `internal/server/passkeys.go`.
- **Acceptance criteria:** passwordless sign-in with UV for every person with a password; the `second_factor` step for operators who list `passkey`; `401 second_factor_unsupported` for an old client and a passkey-only operator; a UV passkey sign-in satisfies `required`; kept sign-ins minted after any two-factor sign-in; the first operator second factor only on a setup-scoped credential; adding the first revokes password-minted kept sign-ins; the lock-out guard and the item-4 warning count passkeys; `operator recover` removes passkeys; `mint_factors` recorded.
- **Required tests:** issuance per outcome; the guard table extended with passkey rows; recover; enrolment racing a password-only kept mint (both orders); rate limits and the one failure answer.
- **Blocked by:** PK3.

### PK5. Server: step-up with a passkey (approval-path)

- **Context:** design §3.3. Every approval decision from a kept sign-in needs a proof (phone amendment, decision B), so this is **approval-path**.
- **Files:** `internal/server/password_recovery.go` (`handleReauth`), `store/operator_auth.go` and the recent-auth store code, `store/approvals.go` (audit detail of the proof's factor), tests.
- **Acceptance criteria:** proofs of §3.3's table; UP-only alone refused; the proof's factor in audit details; the slide and every clear unchanged.
- **Required tests:** `TestRecentAuthClass` rows per factor; **an end-to-end test of request → notify → resolve → audit** with a decision made from a kept sign-in under a UV passkey proof, refused without one and refused under a UP-only assertion alone.
- **Labels:** `approval-path`; Nick merges.
- **Blocked by:** PK4.

### PK6. Web client: passkeys in the browser

- **Context:** design §5.1.
- **Files:** `web/src/SignIn.tsx`, `web/src/Reauth.tsx`, `web/src/Settings.tsx` (new **Your passkeys** section), the setup page, `web/src/api.ts`, `web/src/platform/operations.ts`, a small `web/src/webauthn.ts` (JSON conversion and fallback).
- **Acceptance criteria:** sign in with a passkey; the second-factor step offering each factor; reauth with a passkey; add, rename, remove; the "add another" prompt; hidden with a reason when passkeys are off or the page is not a secure context; no `any`, no inline script or style.
- **Required tests:** unit tests with a stubbed `navigator.credentials`; a Playwright test using Chromium's virtual authenticator (CDP `WebAuthn.addVirtualAuthenticator`) for register, sign-in, second factor and reauth.
- **Blocked by:** PK4 (PK5 for the reauth part).

### PK7. Desktop: system-browser hand-off

- **Context:** design §5.3.
- **Files:** server: `internal/server/passkeys.go` (hand-off routes), the `/app/passkey` page in `web/`; desktop: `desktop/main/ipc.ts`, `desktop/main/invites.ts` (the `conch://passkey` link), `desktop/main/profiles/service.ts`, a code-entry fallback in the renderer.
- **Acceptance criteria:** sign-in and reauth through the browser on Linux, Windows and macOS; kept sign-in under the desktop amendment's rules; address binding; one-use redeem; `openExternal` only for the bound origin; the verifier never leaves main; no token in the renderer, the vault (unless kept) or logs.
- **Required tests:** server tests for hand-off expiry, one use, wrong verifier, wrong address; desktop unit tests for the link parser and the redeem; a packaged smoke test with the browser leg driven by Playwright and a virtual authenticator.
- **Blocked by:** PK4, PK6. Gets its own `security-reviewer` pass.

### PK8. CLI: passkey management and the loopback hand-off

- **Context:** design §5.5; ADR-001 parity.
- **Files:** `internal/cli/passkeys.go` (new), `internal/cli/auth.go`.
- **Acceptance criteria:** `conch passkeys list|rename|remove`; `conch login` explains the passkey-only operator case; then `conch login --passkey` opens the browser and receives the return code on `http://127.0.0.1:<random port>/` with the PKCE verifier.
- **Required tests:** table-driven CLI tests against a test server; the loopback listener accepts one request, from loopback only, with the expected state.
- **Blocked by:** PK7 (same server routes).

### PK9. Android: Custom Tab hand-off

- **Context:** design §5.4; #2755, #2857.
- **Files:** `spikes/mobile/android/` sign-in screens and the `conch:` link handler.
- **Acceptance criteria:** sign-in and (with #2857) a kept phone sign-in through a Custom Tab; release build only for keeping (phone amendment item 3).
- **Required tests:** module tests for the link handling; a by-hand check on a release-signed build.
- **Blocked by:** PK7. Native Credential Manager is a separate, later issue.

### PK10. Docs

- **Files:** `docs/deploy.md` (the settings, exact-host rule, IP-only and `.local`, domain change, recovery), `docs/desktop/` (the hand-off), user help for **Your passkeys**.
- **Acceptance criteria:** `make docs-check` passes; every setting and refusal of §6.2 documented.
- **Blocked by:** PK3.

## 14. Review record

- 2026-12-17: draft by Fable (Opus). Security review: **pending** (`security-reviewer`), required by #3035's acceptance criteria before Nick decides.
