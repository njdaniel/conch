// Package webauthn is Conch's minimal WebAuthn relying-party verifier
// (ADR-025 decision 6, docs/design/passkeys.md §8), written on the Go
// standard library alone.
//
// Input: the ceremonies it began itself (Ceremonies.BeginRegistration and
// Ceremonies.BeginAssertion, which make and remember the challenge), the
// browser's response with its base64url fields already decoded to bytes
// (RegistrationResponse, AssertionResponse), and, for an assertion, the
// stored passkey (Credential) that the caller looks up by credential id.
//
// Output: a verified Registration or Assertion, or a refusal. A refusal is
// one error type, *Error, whose text is the same for every cause; the check
// that failed is logged here, at the refusal, and never returned, so no
// client can learn which check it failed. The only thing a caller can ask
// of a refusal is whether it was the signature counter
// (Error.CounterRefused), which it audits.
//
// What it owns:
//   - the ceremony state: each challenge is 32 bytes from crypto/rand,
//     bound to a purpose and a subject, lives ChallengeLifetime, is spent by
//     the first finish whether it passes or fails, and is held in memory
//     only, so a restart loses every pending ceremony. Ceremonies with no
//     subject, which anyone can begin, count against their own cap
//     (MaxPendingUnbound), apart from the subject-bound ones (MaxPending);
//   - an assertion's allowed credential ids (allowCredentials), given at
//     its begin: a rawId outside them is refused;
//   - a strict CBOR subset (cbor.go): definite lengths, major types 0 to 5
//     and the simple values false, true and null, minimal-length heads,
//     depth at most 4, inputs at most 16 KiB, no duplicate map keys and
//     nothing allocated by declared size;
//   - COSE keys for ES256, EdDSA (Ed25519) and RS256 (cose.go), and nothing
//     else;
//   - authenticator data (authdata.go) and client data (clientdata.go);
//   - attestation format "none" only: no trust chains, no metadata service,
//     no network fetch.
//
// There is no exported function that parses without verifying. Flags, the
// signature counter and the credential id leave the package only on a
// verified Registration or Assertion, whose fields are unexported, so no
// caller can read user verification from data whose checks never ran.
//
// What it does not own: storage, the passkey row's principal, the
// uniqueness of credential ids across principals, the relying party's
// settings and their start-time rules, per-address rate limits, and the
// transaction that mints a session or a proof. For the signature counter
// it gives the caller the guarded write to make in that transaction
// (Assertion.CounterUpdate).
//
// Because it knows no principals, the binding of a passkey to one is the
// caller's, and it must be kept. For the subject-bound purposes
// (PurposeSecondFactor, PurposeReauth, PurposeRecoveryReset,
// PurposeHandoffReauth) the caller passes BeginAssertion only the bound
// principal's credential ids, and its Lookup must return only that
// principal's passkeys. For PurposePasswordless and PurposeHandoffSignIn
// the caller fills Credential.UserHandle from the row's own principal, so
// that the userHandle FinishAssertion checks agrees with the row.
package webauthn
