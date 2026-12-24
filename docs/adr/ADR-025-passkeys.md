# ADR-025: Passkeys as a second factor and a sign-in method

- **Status:** Accepted by Nick on 2026-12-17, at revision 6 (in session: "accept ADR-025, use the in-repo verifier"). He chose decision 6's in-repo verifier over `go-webauthn`, and with the ADR accepts the recommended answers it records to the design's questions Q1–Q16 and the residual risks it lists.
- **Date:** 2026-12-17
- **Decider:** Nick (Tier-H)
- **Proposal:** [#3035](https://github.com/njdaniel/conch/issues/3035), recommendation R6 of the Fluxer competitive analysis. Design: `docs/design/passkeys.md` (PR #3057, `design/3035-passkeys`), whose §12 lists the questions Q1–Q16 this ADR records the recommended answers to. Nick's answers replace any he decides differently.
- **Security review:** revision 1 got CHANGES REQUESTED (`security-reviewer` on #3057 and #3058). Re-reviews followed at each revision; revisions 4 and 5 were approved, and revision 6 folds in the final review's one-clause precisions T1–T4, which it said needed no further round, and the reset-keeps-its-own-passkey change the revision 5 review offered as a safe optional softening. The design's §14 maps every finding.
- **Amends:**
  - [ADR-009](ADR-009-guests-and-open-joining.md) item 5, "No WebAuthn dependency … Passkeys/OIDC are deferred": passkeys are no longer deferred. Item 6: an operator's second factor is TOTP or a passkey. The "No WebAuthn dependency" clause stands (decision 6).
  - [ADR-012](ADR-012-optional-operator-totp.md) items 1, 2, 4 and 5 and its desktop, phone and step-up amendments: wherever they say "authenticator", "TOTP" or "a current code" as the operator's second factor, read "a second factor: a TOTP code or a passkey" (decisions 2 and 3). `CONCHD_OPERATOR_TOTP` keeps its name and values.
  - **ADR-012 item 3, the lock-out guard's password-only clause:** while password-only is allowed, the guard counts an owner with a password as able to sign in only when that owner is **not enrolled** (decision 2). An owner who is enrolled with nothing usable is setup unfinished and cannot sign in.
  - [ADR-018](ADR-018-account-recovery.md) item 2 (an operator's recovery-code reset needs "a current TOTP code": now a current usable second factor of that operator) and item 4 (a member's reset also removes the member's passkeys, decision 5).
- **Not amended:**
  - **ADR-012's password-only amendment, item 3 (Q20):** `conchd operator recover` stays the one path from enrolled to password-only. Decision 2's enrolled mark keeps it so. (ADR-012 item 3 itself changes only in its guard clause, above.)
  - ADR-024 (multi-community instances) is not accepted; decision 8 proposes a line for its next revision instead.

## Context

Conch authenticates people with a password (ADR-009), operators also with TOTP (ADR-009 item 6, ADR-012), and offers kept sign-ins with step-up for sensitive actions (ADR-012's amendments). TOTP codes can be phished, and ADR-012's password-only amendment accepted a shared-password risk on servers whose host opts in, naming WebAuthn as the stronger choice for sensitive servers. The sign-in-friction design (PR #2986, Q7, accepted 2026-12-16) asked for a separate WebAuthn track with its own ADR and a dependency decision.

Three facts shape the decision (design §2.3, sources read 2026-12-17):

- A WebAuthn RP ID is a domain, equal to the page's host or a registrable suffix of it. An IP address cannot be one, and the API exists only on `https` origins and `http://localhost` ([WebAuthn Level 3](https://www.w3.org/TR/webauthn-3/), W3C Recommendation, 2026-08-25).
- Conch's desktop renderer runs at `conch-app://ui`, so it cannot run a ceremony for the server's RP ID. Electron's macOS passkey support needs Electron 45 and, for system passkeys, an entitlement naming each server domain at build time ([Electron app API](https://www.electronjs.org/docs/latest/api/app)).
- Android's native passkeys need a Digital Asset Links file on each server that Google can fetch ([Credential Manager prerequisites](https://developer.android.com/identity/credential-manager/prerequisites)).

## Decision

1. **Two roles, divided by user verification, and always bound to one principal.**
   - A passkey assertion with user presence only is a **second factor**: it takes the place of a TOTP code after the password, at sign-in, re-authentication and an operator's recovery-code reset.
   - An assertion with **user verification** (the authenticator checked a PIN or biometric) is a **complete sign-in** with no name or password, and a **complete step-up proof**.
   - The server reads the UV flag from the authenticator data, never from what it asked for.
   - A presence-only assertion never stands alone, for sign-in, step-up or a hand-off.
   - **An assertion counts only for the principal it proves.** Each ceremony is bound server-side to its purpose and its subject (the pending login, the bearer, the recovery redemption or the hand-off). The passkey row is found by credential id; its principal must equal the bound principal, and `userHandle`, when present, must match that principal's handle. Passwordless sign-in requires `userHandle` and takes the principal from the row. Credential ids are unique across all principals.

2. **Who, and the operator predicates.** Every human principal with a password: owners, operators and members. Never guests, agents or script credentials.
   - For **members**, a passkey is a sign-in method. Their password alone still signs them in.
   - For **operators**, a passkey is a second factor under ADR-012, read through two predicates:
     - **Enrolled:** a confirmed TOTP, or the operator's passkey-enrolled mark. The mark is set when an operator's first passkey is confirmed and is **cleared only by `conchd operator recover`**. Enrolled decides whether a second factor is demanded and makes the password-only paths false.
     - **Usable:** a confirmed TOTP, or a live passkey of the configured RP ID that was confirmed for operator use. Usable decides the lock-out guard and what the second-factor step offers.
     - An operator enrolled with nothing usable is **setup unfinished**: no sign-in until the host's setup token re-enrols them. They never become password-only.
   - `required` means an operator needs a usable second factor to sign in at all; `optional` means an enrolled operator is asked for one, and only an operator who is not enrolled signs in with the password alone.
   - A UV passkey sign-in satisfies `required`. Kept sign-ins may be minted after any two-factor sign-in: password and code, password and passkey, or a UV passkey.
   - An operator's **first** second factor, passkey or TOTP, is enrolled only through a setup-scoped credential from a host-made setup token (review F7 of ADR-009's design stands). Further passkeys need a full session and a fresh two-factor proof, except one: once a password is set and the first factor is confirmed, whichever comes second, the setup credential can only register one more passkey: it can no longer set the password, and it ends at that registration, on Skip, or at its existing expiry. Adding the first revokes that operator's password-minted kept sign-ins in the same transaction, as confirming TOTP does.
   - **Promoting a member to operator or owner removes every passkey of the account**, in the role change's transaction, audited and noticed, so a passkey a member added on a password proof never becomes an operator's factor. **Setting the owner mark on an existing operator keeps** their passkeys confirmed for operator use, as it keeps TOTP. Only passkeys confirmed for operator use count for an operator.
   - An operator cannot remove their own last usable factor (`409`), under either policy. An owner may remove it, for containment, with a proof and subject to the last-owner guard; the operator is then setup unfinished until the host re-enrols them. Because one removal can take several passkeys (decision 5), **this refusal and the last-owner guard are both decided on the state after the chain is followed**, in the removing transaction. Both refusals name `conchd operator recover` as the way out for a lost or stolen passkey. The second passkey offered at setup is registered on the setup credential, so it is a second root and either can be removed alone.
   - The lock-out guard counts an owner as able to sign in with a password and a usable factor, or a usable user-verifying passkey; where password-only is allowed, with a password alone only if not enrolled.
   - An operator with `act_as_members` and a fresh proof may remove, never add, a member's passkeys; only an owner may for an owner or operator. Each removal is audited and leaves an account notice.

3. **Step-up.** The step-up amendment's class and rules are unchanged. A proof is now any of:
   - the password and a TOTP code;
   - the password and a passkey of the bearer's principal;
   - a UV passkey of the bearer's principal, alone.

   The credential records the proof's factor and passkey, and every clearing path clears them with the proof. Each approval decision's audit detail records the factor and the passkey's row id.

   **Approval path.** A decision is made by a session that carries its sign-in proof or by a kept sign-in holding a step-up proof. So **every change that mints a deciding session or writes a proof with a passkey** is approval-path: passkey sign-in, passkey re-authentication, and the desktop and Android hand-offs' `sign_in` and `reauth` redeems. Each such change carries its own end-to-end tests of request → notify → resolve → audit, is labelled `approval-path`, and Nick merges it.

4. **The RP ID is the instance's exact host, set by the host.**
   - `CONCHD_PASSKEY_RP_ID` and `CONCHD_PASSKEY_ORIGIN` (one origin in v1) are read at start only, normalised to the browser's serialisation, logged, and stored so a change is audited. They are never derived from a request's `Host` header.
   - Empty means passkeys are off, and clients hide them.
   - `conchd` refuses to start when:
     - the RP ID is an IP literal or a name read as IPv4, carries a scheme, port or path, or is a single label other than `localhost`;
     - the origin's host is not exactly the RP ID. **A parent domain is never the RP ID**, so instances that share a domain as sibling subdomains can never use each other's passkeys;
     - the origin is plain `http` with an RP ID other than `localhost`.
   - Assertions are checked against the RP ID hash and the configured origin exactly. `conchd` answers 404 at `/.well-known/webauthn`.
   - **IP-only servers have no passkeys.** `.local` names are unsupported, and `conchd` warns about them.
   - **A domain change means enrolling again.** Each passkey row keeps its RP ID. At start with a new RP ID, old rows are kept but no longer usable, and the count is audited. Operators left with nothing usable are logged and are setup unfinished; host setup re-enrols them. Related Origin Requests are a possible later option, not part of this decision.

5. **Recovery and removal.**
   - No new class of backup codes.
   - Operators are asked to enrol two second factors, a second passkey preferred, and are warned while they have one.
   - `conchd operator recover` removes the operator's passkeys with the TOTP secret, clears the enrolled mark and ends what they made.
   - **Removing a passkey ends what it made.** Every credential it minted is revoked and every proof it made is cleared, in the same transaction, audited. **It also removes every passkey registered under its proofs or sessions**, transitively, with what each of those made. Each passkey records the passkey that registered it, so a thief's passkey registered with a stolen one goes with it, for members and operators alike.
   - **A member's ADR-018 reset**, by any path, removes the member's passkeys. **An operator's** recovery-code reset removes every passkey registered on a password-and-code proof, whatever passkey it hangs under, with what was registered under it; passkeys registered at host setup stay, and so do those registered under them with a passkey's own proof, as TOTP does. The passkey whose assertion completed the reset is kept too; its children stay only by the same rules.
   - **For a member, a password change and the account holder's own Sign out everywhere remove every passkey not named in the request to keep, every time.** Nothing is exempt by age, by the proof it was registered under, or by having been kept before. The server enforces this; omission removes, whatever the client. Ids that are not the holder's are ignored silently.
   - **An administrator's revoke-all**, by a `manage_members` holder or the AI admin's `revoke_all_credentials`, **leaves passkeys alone** and ignores any keep list. Removing someone else's passkey is the separate, proof-gated route.
   - **An operator's password change and own sign-out-everywhere remove every passkey that was registered on a password-and-code proof, whatever passkey it hangs under, and what was registered under it, unless the request names it to keep, every time.** Passkeys registered at host setup stay, and so do those registered under them with a passkey's own proof. This leaves no operator without a usable factor: such a passkey can only be registered by an operator with a confirmed TOTP, which only `conchd operator recover` removes.
   - "Own" means a session the person made themself, not one an operator acting for them made.
   - A session minted by a passkey sign-in, or by a hand-off's sign-in redeem, counts as made by the person themself (two additions to the closed list that carries out the #2042 decision). This is safe because only a session the person made themself can register a passkey. A re-authentication changes no session's standing.
   - Disable and hide keep passkeys and the enrolled mark, as they keep TOTP. Enable revives no credential.
   - Every addition and removal leaves an account notice and an audit row.
   - **A backup restore revokes every passkey**, audited. Operators left with nothing usable are setup unfinished and are re-enrolled by the host.

6. **An in-repo verifier, no new dependency in `conchd`.**
   - Verification lives in `internal/webauthn`, on the Go standard library:
     - a strict CBOR subset with size and depth limits;
     - COSE keys for ES256, EdDSA and RS256;
     - authenticator and client data;
     - attestation `none` only. Self-attestation `packed` is added only if the spike shows a common authenticator needs it.
   - No attestation trust, metadata service or network fetch. No exported parse-without-verify: flags exist only on a verified result.
   - The design's PK1 test list is normative. A differential test in a separate module under `spikes/` runs the same vectors through `go-webauthn` and requires that whatever it refuses, Conch refuses. Its CI job has no repository secrets and a read-only token. Fuzz targets run in CI, and every implementation PR gets a `security-reviewer` pass.
   - **If Nick prefers the library** instead, it is `github.com/go-webauthn/webauthn` v0.18.2, with his sign-off, a `deps-allowlist.txt` line and a Go 1.26 bump in its own PR first.

7. **Clients.**
   - **Browser:** native WebAuthn on the server's origin. The CSP is unchanged. `Permissions-Policy` names `publickey-credentials-get` and `publickey-credentials-create` for `self` on `/app/`, and denies both elsewhere.
   - **Desktop** (Linux, including under XWayland, Windows and macOS): a hand-off to the system browser in the pattern of RFC 8252 with PKCE.
     - Both purposes, `sign_in` and `reauth`, **require user verification**. A `reauth` hand-off needs a passkey of the bearer's principal.
     - Main begins the hand-off with a fresh verifier's `S256` challenge, builds the page's URL from the profile's own origin, and holds one pending hand-off per profile.
     - The browser always runs a fresh ceremony. The server refuses completion from a different client address than the one that began it, with no relaxed path.
     - The signature counter is checked and written when the ceremony completes.
     - The return code (at least 128 bits) goes back **to the local machine only**, through the `conch:` link or a loopback redirect to a port from 1024 to 65535 on one fixed path. **It is never shown for typing.** Main drops links, and ignores loopback requests, for hand-offs it did not start, without closing its listener.
     - Main redeems with its verifier, compared in constant time; three wrong redeems end the hand-off. **The redeem re-checks the account, its authentication generation, the passkey and the policy inside the minting transaction**; a `reauth` redeem needs the bearer that began it. Kept sign-ins follow the desktop amendment unchanged.
   - **Android:** the same hand-off through a Custom Tab, under the same rules. Native Credential Manager is a later, opt-in issue, for servers Google can reach, and accepts only the release signing certificate's origin.
   - **CLI:** passkey management only (ADR-001 parity); a loopback hand-off later. Until then, an operator whose only usable factor is a passkey cannot sign in with the CLI, and the CLI says so.
   - **No MCP or AI-admin action** registers, uses or removes passkeys. This holds because an administrator's revoke-all leaves passkeys alone (decision 5).

8. **Multi-community instances.** Passkeys are an **instance-account** factor, beside the password and TOTP. One RP ID serves every community on the instance's origin. No community lists, adds, removes or restores an account's passkeys. A community policy that requires a second factor is satisfied by TOTP or a passkey. For ADR-024's next revision, this ADR proposes that instance admins "always need a second factor: TOTP or a passkey", and that gaining operator authority in a community removes member-registered passkeys from operator use, as promotion does here. That text changes only when Nick accepts a revision of ADR-024.

9. **Schema: additive, no version bump.**
   - New `pkg/schema` types for passkeys, the WebAuthn JSON option and response forms, ceremonies and hand-offs.
   - Optional fields on existing types:
     - `LoginRequestV1.second_factors`, and the same on the recovery-code redemption, whose passkey step comes only after the recovery code checks, so its answers stay uniform for every name (ADR-018 item 5);
     - `ReauthRequestV1`'s passkey assertion;
     - `keep_passkeys` on the password-change and the holder's own sign-out-everywhere requests, with the removed list in their responses;
     - `AuthStateV1.passkeys` and the credential's mint factors;
     - `passkeys` on the join and health documents.
   - A `LoginNext` value `second_factor`, sent only to clients that list `passkey` in `second_factors`. An old client gets `next: totp` when the account has TOTP, or `second_factor_unsupported` when its only usable factor is a passkey. No combination answers `signed_in` at the password step for an enrolled operator.
   - New error codes: `passkeys_unavailable`, `passkey_invalid`, `second_factor_unsupported` and `passkey_last_factor`.
   - All of it goes through the `schema-change` skill. Accepting this ADR is Nick's sign-off on these additive shapes.

## Alternatives

| Choice | Reason |
| --- | --- |
| Second factor only | Gives up passwordless sign-in, the convenience that also removes a typed password to phish. |
| Passwordless only, or drop the password once a passkey exists | Clients without WebAuthn (the CLI, IP-only servers) would lose sign-in, and the password is the recovery path. A later issue may offer password removal. |
| A UP-only passkey as a full step-up proof | A key with no PIN is taken with the laptop; the step-up amendment rejected code-only step-up for the same reason. |
| Remove at a password change only the passkeys registered on a password proof in the outgoing generation | Launderable: a passkey registered under another's user-verifying proof escapes the proof filter, and one kept once escapes the generation filter for good. |
| Let an administrator's revoke-all remove passkeys | It would give `manage_members` holders and the AI admin a passkey-removal action without the proof the removal route needs. |
| Let removing an operator's last passkey make them password-only | It would add paths from enrolled to password-only that bypass the host, against ADR-012's Q20. |
| Keep member passkeys on promotion | A passkey a password thief added to a member would become an operator's complete sign-in, bypassing F7. |
| Operators only | The server work is the same for members, who are the larger phishing target on open servers. |
| WebAuthn inside Electron | The renderer's `conch-app://ui` origin cannot use the server's RP ID; a window loading the server's page breaks the desktop's packaged-UI model; macOS system passkeys need per-domain entitlements fixed at build time. |
| A typed return code on the desktop hand-off | A code a person can read out is the device-code phishing weakness: an attacker-started hand-off completed by the victim would give the attacker a kept operator sign-in. |
| Native Credential Manager first on Android | It needs `assetlinks.json` that Google can fetch on every server, which private servers cannot offer. |
| A parent domain as RP ID | Sibling instances on one domain could request each other's passkeys. Servers never trust each other. |
| Related Origin Requests for domain changes | Needs the old domain kept online, and works only in some browsers. Possible later. |
| At restore, revoke only passkeys added after the backup | The restored database cannot see them, and the real risk is a removed passkey coming back. |
| Fluxer-style backup codes | A second-factor bypass code is a second password. ADR-018 recovery codes and host recovery already cover loss. |
| `github.com/go-webauthn/webauthn` in `conchd` | Nine or more new modules, Go 1.26, and tens of thousands of lines of attestation and metadata code Conch would compile and never use. It remains the fallback if Nick prefers it (decision 6), and the reference for the differential test. |

## Consequences

- **Security:** phishing-resistant sign-in and step-up for everyone who enrols, with exact origin and RP ID checks and every assertion bound to its principal. New attack surface:
  - a hand-written CBOR and COSE parser (bounded, fuzzed, differentially tested, reviewed);
  - a desktop hand-off (UV only, bound to the local machine, a PKCE verifier and the client address, re-checked at redeem);
  - a password thief adding a passkey to a member (fresh proof, notices, removal at every password change or own sign-out-everywhere unless the person names it, removal through the registration chain, removal at a reset). A passkey labelled to look like the person's own may still be kept by mistake; its date and the sign-in it was added from are shown beside it.

  **Residuals for Nick:**
  - **UV is self-reported** under attestation `none`: a password-manager extension may set it for a click on an unlocked vault.
  - **A synced passkey brings its sync account**, and that account's recovery, into an operator's chain of trust.
  - Synced passkeys report no counter, so clone detection does not cover them.
  - A member's password, and an operator's TOTP, can still be phished where they remain in use. A phished operator password and code can register a passkey; the operator's next password change, own sign-out-everywhere or recovery-code reset removes it.
  - **A hijacked session used inside a proof the operator's own passkey made** (10 minutes, sliding to 30) can register a passkey under that passkey, and a password change does not remove it. Only a person spotting it, or removing its parent, removes it.

  A host option requiring device-bound passkeys for an operator's stand-alone sign-in and step-up is a possible follow-up (design Q15).
- **Operations:** passkeys need a real domain with a trusted certificate. `docs/deploy.md` documents:
  - the settings and the exact-host rule;
  - the instances that share a host name at different ports, and sites under the instance's own name, where only the origin check separates them;
  - IP-only and `.local` servers;
  - domain changes, restores and recovery.
- **Work:** the design's §13 children PK1–PK10, after acceptance and after #2989 P1:
  - each authentication PR gets a `security-reviewer` pass;
  - **PK4 (sign-in), PK5 (step-up), PK7 (desktop hand-off) and PK9 (Android hand-off) are approval-path**, each with its own end-to-end tests, and Nick merges them;
  - PK2's shapes follow the `schema-change` skill.
- **Tests:**
  - the verifier: PK1's normative refusal list, recorded ceremonies from real authenticators, fuzzing and the differential test;
  - the settings refusals;
  - the operator predicates: every cell of client factor list × account factors × policy, never `signed_in` at the password step for an enrolled operator;
  - promotion and the owner mark, removal and its chain, password change, the holder's and an administrator's sign-out-everywhere, reset and restore, including the laundering cases (a chain of passkeys, a kept passkey surviving one sign-out, disable and enable);
  - an operator's password change removing a passkey registered on a password-and-code proof, including one hanging under a setup passkey, and one registered under it, and keeping the setup passkey;
  - the `409` and the last-owner guard decided after the chain is followed;
  - the lock-out guard on `optional` for an enrolled owner with nothing usable, and a setup token for a setup-unfinished operator never ending in a password-only sign-in;
  - the hand-off's secrets, address binding and re-checks;
  - the approval-path end-to-end cases, including:
    - another principal's passkey refused;
    - the password alone refused once enrolled;
    - a proof on one credential not satisfying another;
    - a removed passkey's proof refused;
    - a slide and the cap;
    - a replayed assertion refused;
  - a browser test with a virtual authenticator;
  - a packaged desktop smoke test of the hand-off.
