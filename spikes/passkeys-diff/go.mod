// The differential test of internal/webauthn against go-webauthn (issue
// #3082, design docs/design/passkeys.md §8.3 condition 3). A module of its
// own: conchd's go.mod, go.sum and deps-allowlist.txt never see
// go-webauthn, and conchd never imports this module. The root go.mod
// ignores ./spikes, so `go test ./...` at the root never enters it.
module github.com/njdaniel/conch/spikes/passkeys-diff

// go-webauthn v0.18.2 needs Go 1.26; conchd stays on its own version.
go 1.26.0

require (
	github.com/go-webauthn/webauthn v0.18.2
	github.com/njdaniel/conch v0.0.0-00010101000000-000000000000
)

require (
	github.com/fxamacker/cbor/v2 v2.9.4 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/go-webauthn/x v0.3.1 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/google/go-tpm v0.9.8 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/philhofer/fwd v1.2.0 // indirect
	github.com/tinylib/msgp v1.6.4 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	golang.org/x/crypto v0.57.0 // indirect
	golang.org/x/sys v0.48.0 // indirect
)

// The verifier under test is this repository's, at this commit.
replace github.com/njdaniel/conch => ../..
