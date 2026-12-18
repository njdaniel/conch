# passkeys-diff: internal/webauthn against go-webauthn

The differential test of Conch's WebAuthn verifier (issue #3082, PK1;
[design](../../docs/design/passkeys.md) §8.3, condition 3; ADR-025
decision 6).

## The property

**Whatever `go-webauthn` refuses, `internal/webauthn` refuses.** A case
that `github.com/go-webauthn/webauthn` refuses and `internal/webauthn`
accepts fails the test. The reverse is allowed: `internal/webauthn` is meant
to be the stricter of the two (byte-exact origins, strict JSON and CBOR,
attestation `none` only, the counter rule), and the test logs those cases
by kind.

The cases are:

- every recorded ceremony in `internal/webauthn/testdata/recorded/` (from
  the spike page in `spikes/passkeys/`), and synthetic ones made here with
  ES256, Ed25519 and RSA keys, encoded with go-webauthn's CBOR encoder
  rather than Conch's;
- each with its mutations: every byte of every field with its low and high
  bit flipped, truncations and appended bytes, and rebuilt variants (client
  data members, origins, flags, RP ID hashes, counters, attestation
  formats, offered algorithms, user handles, the stored counter and BE).
  Assertions are re-signed where the test holds the key, so the variants
  reach the checks past the signature.

`go-webauthn` runs through its relying-party API (`CreateCredential`,
`ValidateLogin`), configured as Conch is: one RP ID, one origin, no
cross-origin, user verification when the ceremony requires it.

## Why a module of its own

`go-webauthn` (pinned at v0.18.2 in this module's `go.sum`) and its
dependencies must never reach conchd: they sit here, outside conchd's
`go.mod`, `go.sum` and `deps-allowlist.txt`. conchd imports nothing from
this module, and the root `go.mod` ignores `./spikes`, so `go test ./...`,
`go vet ./...` and golangci-lint at the root never enter it. The module
reaches the verifier under test through `replace github.com/njdaniel/conch
=> ../..`.

`go-webauthn` v0.18.2 needs Go 1.26, so this module says `go 1.26.0`;
conchd stays on its own Go version. CI's `webauthn-check` job sets Go 1.26
for this step only, and runs with no repository secrets, a read-only token
(`permissions: contents: read`) and no step that publishes anything.

## Run it

```sh
cd spikes/passkeys-diff
go test ./...          # add -v for the counts and the kinds refused only by internal/webauthn
```

With the Go toolchain's default `GOTOOLCHAIN=auto`, a Go 1.25 install
fetches Go 1.26 for this module by itself.
