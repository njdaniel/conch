# ADR-025: Passkeys as a second factor and a sign-in method

- **Status:** Proposed. Nick signs off on the PR and accepts the ADR by merging it. Nothing here is accepted before that.
- **Date:** 2026-12-17
- **Decider:** Nick (Tier-H)
- **Proposal:** [#3035](https://github.com/njdaniel/conch/issues/3035), recommendation R6 of the Fluxer competitive analysis. Design: `docs/design/passkeys.md` (PR from `design/3035-passkeys`), whose §12 lists the questions Q1–Q14 this ADR records the recommended answers to. Nick's answers replace any he decides differently.
- **Security review:** pending (`security-reviewer`), required before acceptance.
- **Amends:**
  - [ADR-009](ADR-009-guests-and-open-joining.md) item 5, "No WebAuthn dependency … Passkeys/OIDC are deferred": passkeys are no longer deferred. Item 6: an operator's second factor is TOTP or a passkey. The "No WebAuthn dependency" clause stands (decision 6).
  - [ADR-012](ADR-012-optional-operator-totp.md) items 1–5 and its desktop, phone, step-up and password-only amendments: wherever they say "authenticator", "TOTP" or "a current code" as the operator's second factor, read "a second factor: a TOTP code or a passkey" (decisions 2 and 3). `CONCHD_OPERATOR_TOTP` keeps its name and values.
  - [ADR-018](ADR-018-account-recovery.md) item 2 (an operator's recovery-code reset needs "a current TOTP code": now a current second factor) and item 4 (a reset also removes the account's passkeys, decision 5).
- **Not amended:** ADR-024 (multi-community instances) is not accepted; decision 8 proposes a line for its next revision instead.

## Context

Conch authenticates people with a password (ADR-009), operators also with TOTP (ADR-009 item 6, ADR-012), and offers kept sign-ins with step-up for sensitive actions (ADR-012's amendments). TOTP codes can be phished, and ADR-012's password-only amendment accepted a shared-password risk on servers whose host opts in, naming WebAuthn as the stronger choice for sensitive servers. The sign-in-friction design (PR #2986, Q7, accepted 2026-12-16) asked for a separate WebAuthn track with its own ADR and a dependency decision.

Three facts shape the decision (design §2.3, sources read 2026-12-17):

- A WebAuthn RP ID is a domain, equal to the page's host or a registrable suffix of it. An IP address cannot be one, and the API exists only on `https` origins and `http://localhost` ([WebAuthn Level 3](https://www.w3.org/TR/webauthn-3/), W3C Recommendation, 2026-08-25).
- Conch's desktop renderer runs at `conch-app://ui`, so it cannot run a ceremony for the server's RP ID. Electron's macOS passkey support needs Electron 45 and, for system passkeys, an entitlement naming each server domain at build time ([Electron app API](https://www.electronjs.org/docs/latest/api/app)).
- Android's native passkeys need a Digital Asset Links file on each server that Google can fetch ([Credential Manager prerequisites](https://developer.android.com/identity/credential-manager/prerequisites)).

## Decision

1. **Two roles, divided by user verification.**
   - A passkey assertion with user presence only is a **second factor**: it takes the place of a TOTP code after the password, at sign-in, re-authentication and an operator's recovery-code reset.
   - An assertion with **user verification** (the authenticator checked a PIN or biometric) is a **complete sign-in** with no name or password, and a **complete step-up proof**.
   - The server reads the UV flag from the authenticator data, never from what it asked for.
   - A presence-only assertion never stands alone, for sign-in or step-up.

2. **Who.** Every human principal with a password: owners, operators and members. Never guests, agents or script credentials.
   - For **members**, a passkey is a sign-in method. Their password alone still signs them in.
   - For **operators**, a passkey is a second factor under ADR-012:
     - `required` means an operator needs a second factor, TOTP or a passkey, to sign in at all; `optional` means they are asked for one only when they have one.
     - A UV passkey sign-in satisfies `required`.
     - Kept sign-ins may be minted after any two-factor sign-in: password and code, password and passkey, or a UV passkey.
     - An operator's **first** second factor, passkey or TOTP, is enrolled only through a setup-scoped credential from a host-made setup token (review F7 of ADR-009's design stands). Further passkeys need a full session and a fresh two-factor proof.
     - Adding the first second factor revokes that operator's password-minted kept sign-ins in the same transaction, as confirming TOTP does.
     - The lock-out guard and ADR-012 item 4's warning count a passkey as a second factor.
   - An operator with `act_as_members` and a fresh proof may remove, never add, a member's passkeys; only an owner may for an owner or operator. Each removal is audited and leaves an account notice.

3. **Step-up.** The step-up amendment's class and rules are unchanged. A proof is now any of:
   - the password and a TOTP code;
   - the password and a passkey;
   - a UV passkey alone.

   The audit records which. Because every approval decision from a kept sign-in needs a proof (ADR-012 phone amendment, decision B), the implementation is **approval-path**: an end-to-end test of request → notify → resolve → audit under a passkey proof, labelled `approval-path`, merged by Nick.

4. **The RP ID is the instance's exact host, set by the host.**
   - `CONCHD_PASSKEY_RP_ID` and `CONCHD_PASSKEY_ORIGINS` are read at start only, logged, and stored so a change is audited. They are never derived from a request's `Host` header.
   - Empty means passkeys are off, and clients hide them.
   - `conchd` refuses to start when:
     - the RP ID is an IP literal, carries a scheme, port or path, or is a single label other than `localhost`;
     - any origin's host is not exactly the RP ID. **A parent domain is never the RP ID**, so instances that share a domain as sibling subdomains can never use each other's passkeys;
     - an origin is plain `http` with an RP ID other than `localhost`.
   - Assertions are checked against the RP ID hash and the configured origins exactly.
   - **IP-only servers have no passkeys.** `.local` names are unsupported, and `conchd` warns about them.
   - **A domain change means enrolling again.** Each passkey row keeps its RP ID. At start with a new RP ID, old rows are kept but unusable, and the count is audited. Owners and operators left without a usable second factor are logged; host setup re-enrols them. Related Origin Requests are a possible later option, not part of this decision.

5. **Recovery.**
   - No new class of backup codes.
   - Operators are asked to enrol two second factors, and are warned while they have one.
   - `conchd operator recover` removes the operator's passkeys with the TOTP secret.
   - An ADR-018 password reset, by any path, removes the account's passkeys. A password change does not.
   - Disable and hide revoke passkeys. Enable revives none.
   - Every addition and removal leaves an account notice and an audit row.
   - A backup restore revokes passkeys added after the backup's time, audited.

6. **An in-repo verifier, no new dependency.**
   - Verification lives in `internal/webauthn`, on the Go standard library:
     - a strict CBOR subset with size and depth limits;
     - COSE keys for ES256, EdDSA and RS256;
     - authenticator and client data;
     - attestation `none` only. Self-attestation `packed` is added only if the spike shows a common authenticator needs it.
   - No attestation trust, metadata service or network fetch.
   - Fuzz targets run in CI, and every implementation PR gets a `security-reviewer` pass.
   - **If Nick prefers the library** instead, it is `github.com/go-webauthn/webauthn` v0.18.2, with his sign-off, a `deps-allowlist.txt` line and a Go 1.26 bump in its own PR first.

7. **Clients.**
   - **Browser:** native WebAuthn on the server's origin. The CSP is unchanged. `Permissions-Policy` names `publickey-credentials-get` and `publickey-credentials-create` for `self` on `/app/`, and denies both elsewhere.
   - **Desktop** (Linux, including under XWayland, Windows and macOS): a hand-off to the system browser in the pattern of RFC 8252 with PKCE.
     - Main begins the hand-off with a code challenge and opens the server's own page.
     - The browser runs the ceremony. The server refuses completion from a different client address than the one that began it.
     - The page returns a one-use code to the app through the `conch:` link, or shows it for typing into the app.
     - Main redeems the code with its verifier. Kept sign-ins follow the desktop amendment unchanged.
   - **Android:** the same hand-off through a Custom Tab. Native Credential Manager is a later, opt-in issue, for servers Google can reach, and accepts only the release signing certificate's origin.
   - **CLI:** passkey management only (ADR-001 parity); a loopback hand-off later. Until then, an operator whose only second factor is a passkey cannot sign in with the CLI, and the CLI says so.
   - **No MCP or AI-admin action** registers, uses or removes passkeys.

8. **Multi-community instances.** Passkeys are an **instance-account** factor, beside the password and TOTP. One RP ID serves every community on the instance's origin. No community lists, adds, removes or restores an account's passkeys. A community policy that requires a second factor is satisfied by TOTP or a passkey. For ADR-024's next revision, this ADR proposes that instance admins "always need a second factor: TOTP or a passkey". That text changes only when Nick accepts a revision of ADR-024.

9. **Schema: additive, no version bump.**
   - New `pkg/schema` types for passkeys, the WebAuthn JSON option and response forms, ceremonies and hand-offs.
   - Optional fields on existing types:
     - `LoginRequestV1.second_factors`;
     - `ReauthRequestV1`'s passkey assertion;
     - `AuthStateV1.passkeys` and the credential's mint factors;
     - `passkeys` on the join and health documents.
   - A `LoginNext` value `second_factor`, sent only to clients that list `passkey` in `second_factors`. An old client gets `next: totp` when the account has TOTP, or `second_factor_unsupported` when it has only passkeys.
   - New error codes: `passkeys_unavailable`, `passkey_invalid`, `second_factor_unsupported` and `passkey_last_factor`.
   - All of it goes through the `schema-change` skill. Accepting this ADR is Nick's sign-off on these additive shapes.

## Alternatives

| Choice | Reason |
| --- | --- |
| Second factor only | Gives up passwordless sign-in, the convenience that also removes a typed password to phish. |
| Passwordless only, or drop the password once a passkey exists | Clients without WebAuthn (the CLI, IP-only servers) would lose sign-in, and the password is the recovery path. A later issue may offer password removal. |
| A UP-only passkey as a full step-up proof | A key with no PIN is taken with the laptop; the step-up amendment rejected code-only step-up for the same reason. |
| Operators only | The server work is the same for members, who are the larger phishing target on open servers. |
| WebAuthn inside Electron | The renderer's `conch-app://ui` origin cannot use the server's RP ID; a window loading the server's page breaks the desktop's packaged-UI model; macOS system passkeys need per-domain entitlements fixed at build time. |
| Native Credential Manager first on Android | It needs `assetlinks.json` that Google can fetch on every server, which private servers cannot offer. |
| A parent domain as RP ID | Sibling instances on one domain could request each other's passkeys. Servers never trust each other. |
| Related Origin Requests for domain changes | Needs the old domain kept online, and works only in some browsers. Possible later. |
| Fluxer-style backup codes | A second-factor bypass code is a second password. ADR-018 recovery codes and host recovery already cover loss. |
| `github.com/go-webauthn/webauthn` | Nine or more new modules, Go 1.26, and tens of thousands of lines of attestation and metadata code Conch would compile and never use. It remains the fallback if Nick prefers it (decision 6). |

## Consequences

- **Security:** phishing-resistant sign-in and step-up for everyone who enrols, with exact origin and RP ID checks. New attack surface:
  - a hand-written CBOR and COSE parser (bounded, fuzzed, reviewed);
  - a desktop hand-off (bound to the local machine, a PKCE verifier and the client address);
  - a password thief adding a passkey (fresh proof, the host-only first factor for operators, notices, removal at reset).

  Synced passkeys report no counter, so clone detection does not cover them.
- **Operations:** passkeys need a real domain with a trusted certificate. `docs/deploy.md` documents the settings, the exact-host rule, IP-only and `.local` servers, domain changes and recovery.
- **Work:** the design's §13 children PK1–PK10, after acceptance and after #2989 P1:
  - each authentication PR gets a `security-reviewer` pass;
  - PK5 (step-up) is approval-path and Nick merges it;
  - PK2's shapes follow the `schema-change` skill.
- **Tests:**
  - the verifier: one refusal per check, recorded ceremonies from real authenticators, fuzzing;
  - the settings refusals;
  - the operator policy tables extended with passkey rows;
  - the approval-path end-to-end test;
  - a browser test with a virtual authenticator;
  - a packaged desktop smoke test of the hand-off.
