package schema

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Passkey (WebAuthn) wire shapes (ADR-025 decision 9, docs/design/passkeys.md
// §9.1–9.2; issues #3083 and #3106). Every one is additive: new types and new optional
// fields on existing ones, no version bump. They carry no schema-name field:
// they are REST bodies, versioned by the V1 type suffix. This file adds no
// behaviour; the routes are PK3 onwards. No MCP tool or AI-admin action
// reaches them (ADR-025 decision 7).
//
// The WebAuthn JSON forms (PasskeyCreationOptionsV1, PasskeyRequestOptionsV1,
// PasskeyRegistrationV1, PasskeyAssertionV1 and the types they hold) keep
// WebAuthn Level 3's member names, in camelCase, so that the browser's
// PublicKeyCredential.parseCreationOptionsFromJSON, parseRequestOptionsFromJSON
// and toJSON read and write them unchanged. Every other field is snake_case,
// as everywhere else in this package.
//
// Every binary value is unpadded base64url (RFC 4648 §5, no "="), the form
// WebAuthn's JSON uses and internal/webauthn consumes: challenges, credential
// ids (id, rawId), user ids and handles, clientDataJSON, attestationObject,
// authenticatorData, signature, the ceremony and hand-off ids, the hand-off's
// return code, and the PKCE challenge and verifier. Validate refuses padding,
// the standard alphabet's "+" and "/", line breaks, and non-zero trailing bits.
// Errors never echo the value.

const (
	// PasskeyCeremonyIDBytes is the length of a ceremony id, the opaque
	// handle a begin answers and its finish sends back: 16 crypto/rand
	// bytes (internal/webauthn), 22 characters of base64url. The server
	// binds it to a purpose and a subject; the client only echoes it.
	PasskeyCeremonyIDBytes = 16
	// PasskeyChallengeBytes is the length of a WebAuthn challenge the
	// server issues: 32 crypto/rand bytes (internal/webauthn).
	PasskeyChallengeBytes = 32
	// PasskeyCeremonyTimeoutMillis is the timeout the server puts in its
	// options: the ceremony's lifetime, five minutes.
	PasskeyCeremonyTimeoutMillis = 5 * 60 * 1000
	// MaxPasskeyTimeoutMillis bounds an options' timeout.
	MaxPasskeyTimeoutMillis = 10 * 60 * 1000
	// MaxPasskeyCredentialIDBytes bounds a credential id (WebAuthn L3
	// §7.1 step 22, internal/webauthn).
	MaxPasskeyCredentialIDBytes = 1023
	// MaxPasskeyUserHandleBytes bounds a user handle (user.id,
	// userHandle; WebAuthn L3 §5.4.3). Conch's are 32 bytes.
	MaxPasskeyUserHandleBytes = 64
	// MaxPasskeyInputBytes bounds every other binary member of a browser
	// response (clientDataJSON, attestationObject, authenticatorData,
	// signature, publicKey), as internal/webauthn bounds each input.
	MaxPasskeyInputBytes = 16 << 10
	// MinPasskeyAuthenticatorDataBytes is the shortest authenticator data:
	// the RP ID hash, the flags and the signature counter.
	MinPasskeyAuthenticatorDataBytes = 37
	// MaxPasskeyCredentials bounds the credential lists of the options
	// (excludeCredentials, allowCredentials), as internal/webauthn's
	// MaxAllowCredentials does.
	MaxPasskeyCredentials = 64
	// MaxPasskeyTransports bounds a transports list, and
	// MaxPasskeyTransportBytes one entry of it.
	MaxPasskeyTransports     = 8
	MaxPasskeyTransportBytes = 32
	// MaxPasskeyExtensionResultsBytes bounds clientExtensionResults. Conch
	// asks for no extension, so the browser normally sends {}.
	MaxPasskeyExtensionResultsBytes = 4096
	// MaxPasskeyRPNameBytes bounds rp.name, user.name and user.displayName.
	MaxPasskeyRPNameBytes = 256
	// MaxPasskeyLabelLength bounds a passkey's label in characters, as a
	// credential's label is bounded (display-name rules).
	MaxPasskeyLabelLength = 100
	// MaxKeepPasskeys bounds keep_passkeys.
	MaxKeepPasskeys = 256
	// MaxSecondFactors bounds a client's second_factors list.
	MaxSecondFactors = 8

	// The COSE algorithms the server offers and verifies
	// (internal/webauthn, design §8.1): ES256, EdDSA and RS256.
	PasskeyAlgES256 = -7
	PasskeyAlgEdDSA = -8
	PasskeyAlgRS256 = -257

	// PasskeyHandoffIDBytes is the length of a desktop hand-off's id, and
	// PasskeyReturnCodeBytes of its one-use return code: 128 bits each
	// from crypto/rand (design §5.3).
	PasskeyHandoffIDBytes  = 16
	PasskeyReturnCodeBytes = 16
	// PasskeyCodeVerifierBytes is the length of the PKCE verifier the
	// desktop's main process makes (RFC 7636), and
	// PasskeyCodeChallengeBytes of its S256 challenge, SHA-256 of the
	// verifier's base64url text.
	PasskeyCodeVerifierBytes  = 32
	PasskeyCodeChallengeBytes = 32
	// PasskeyCodeChallengeMethodS256 is the one PKCE method accepted;
	// "plain" never is.
	PasskeyCodeChallengeMethodS256 = "S256"
	// The loopback return's port bounds (design §5.3): never a privileged
	// port.
	MinPasskeyLoopbackPort = 1024
	MaxPasskeyLoopbackPort = 65535
	// PasskeyLoopbackReturnPath is the one path a loopback return
	// navigates to, on http://127.0.0.1:<port>; the server builds no other
	// destination.
	PasskeyLoopbackReturnPath = "/conch-passkey-return" //nolint:gosec // G101: a public URL path, not a credential.
)

// Error codes of the passkey routes (ErrorV0.Code).
const (
	// ErrorCodePasskeysUnavailable (HTTP 503): passkeys are off on this
	// server (no CONCHD_PASSKEY_RP_ID); every passkey route answers it,
	// and GET /v1/join says passkeys: false.
	ErrorCodePasskeysUnavailable = "passkeys_unavailable"
	// ErrorCodePasskeyInvalid (HTTP 401) is the one answer of a failed
	// ceremony, whatever check failed: an unknown, expired or spent
	// ceremony, a passkey of another account, a missing user verification,
	// a bad signature or counter, a hand-off finished from another
	// address. The failed check is logged, never returned.
	ErrorCodePasskeyInvalid = "passkey_invalid"
	// ErrorCodeSecondFactorUnsupported (HTTP 401): an operator's password
	// was right, but the only usable second factor of the account is a
	// passkey and the client did not list "passkey" in second_factors.
	// Never a session; the client is updated, or the operator uses
	// another client.
	ErrorCodeSecondFactorUnsupported = "second_factor_unsupported"
	// ErrorCodePasskeyLastFactor (HTTP 409): an operator's removal of
	// their own passkey would leave them no usable second factor, decided
	// after the registration chain is followed. The message names the way
	// out: an owner's removal, or conchd operator recover on the host.
	ErrorCodePasskeyLastFactor = "passkey_last_factor"
)

// SecondFactor is a second factor a client can complete at sign-in
// (LoginRequestV1.SecondFactors) and an account has usable
// (LoginResponseV1.Factors). The client offers each one it knows and passes
// over one it does not; a server passes over a listed value it does not
// know, so a newer client is not refused by an older server.
type SecondFactor string

const (
	// SecondFactorTOTP: a code from an authenticator app.
	SecondFactorTOTP SecondFactor = "totp"
	// SecondFactorPasskey: a passkey assertion.
	SecondFactorPasskey SecondFactor = "passkey"
)

// Valid reports whether f is a recognized second factor.
func (f SecondFactor) Valid() bool {
	switch f {
	case SecondFactorTOTP, SecondFactorPasskey:
		return true
	default:
		return false
	}
}

// AuthFactor is a factor a credential was minted with (AuthStateV1.Factors,
// design §9.3 mint_factors). A passkey alone, with no password, was always
// user-verifying: ["passkey"] is the store's passkey_uv.
type AuthFactor string

const (
	AuthFactorPassword AuthFactor = "password"
	AuthFactorTOTP     AuthFactor = "totp"
	AuthFactorPasskey  AuthFactor = "passkey"
)

// Valid reports whether f is a recognized factor.
func (f AuthFactor) Valid() bool {
	switch f {
	case AuthFactorPassword, AuthFactorTOTP, AuthFactorPasskey:
		return true
	default:
		return false
	}
}

// PasskeyRegisteredWith is the proof that authorised a passkey's
// registration (design §9.3). It decides which passkeys a password change,
// a sign-out everywhere or a recovery-code reset removes (§7.1). A client
// shows it, and shows a value it does not know by its name.
type PasskeyRegisteredWith string

const (
	// PasskeyRegisteredWithSetup: on an operator's setup-scoped
	// credential. Such a passkey is a root: it has no parent.
	PasskeyRegisteredWithSetup PasskeyRegisteredWith = "setup"
	// PasskeyRegisteredWithPassword: a member's password proof.
	PasskeyRegisteredWithPassword PasskeyRegisteredWith = "password"
	// PasskeyRegisteredWithTwoFactor: a password-and-TOTP-code proof.
	PasskeyRegisteredWithTwoFactor PasskeyRegisteredWith = "two_factor"
	// PasskeyRegisteredWithPasskey: a proof made with a passkey, which is
	// then the parent (registered_by).
	PasskeyRegisteredWithPasskey PasskeyRegisteredWith = "passkey"
)

// Valid reports whether w is a recognized registration proof.
func (w PasskeyRegisteredWith) Valid() bool {
	switch w {
	case PasskeyRegisteredWithSetup, PasskeyRegisteredWithPassword, PasskeyRegisteredWithTwoFactor, PasskeyRegisteredWithPasskey:
		return true
	default:
		return false
	}
}

// PasskeysLeft says why a sign-out everywhere removed no passkey although
// the account may have some (design §7.1, F4). A client says passkeys were
// not removed for any value, and names one it does not know.
type PasskeysLeft string

const (
	// PasskeysLeftNotSelfMade: the caller's own sign-out everywhere came
	// from a session the person did not make themself (an operator's
	// credential or sign-in link for them), so it removed no passkey. The
	// client points to a password change.
	PasskeysLeftNotSelfMade PasskeysLeft = "not_self_made"
)

// Valid reports whether l is a recognized reason.
func (l PasskeysLeft) Valid() bool {
	switch l {
	case PasskeysLeftNotSelfMade:
		return true
	default:
		return false
	}
}

// PasskeyHandoffPurpose is what a desktop hand-off is for (design §5.3).
// Both require user verification.
type PasskeyHandoffPurpose string

const (
	// PasskeyHandoffSignIn: a UV passkey sign-in; the principal comes from
	// the passkey.
	PasskeyHandoffSignIn PasskeyHandoffPurpose = "sign_in"
	// PasskeyHandoffReauth: a step-up proof for the bearer that began the
	// hand-off, with one of its principal's own passkeys.
	PasskeyHandoffReauth PasskeyHandoffPurpose = "reauth"
)

// Valid reports whether p is a recognized hand-off purpose.
func (p PasskeyHandoffPurpose) Valid() bool {
	switch p {
	case PasskeyHandoffSignIn, PasskeyHandoffReauth:
		return true
	default:
		return false
	}
}

// PasskeyHandoffReturn is how the hand-off page returns the code to the
// machine that began it (design §5.3): only ever to the local machine.
type PasskeyHandoffReturn string

const (
	// PasskeyHandoffReturnLink: the page navigates to
	// conch://passkey?handoff=<id>&code=<code>.
	PasskeyHandoffReturnLink PasskeyHandoffReturn = "link"
	// PasskeyHandoffReturnLoopback: the page navigates to
	// http://127.0.0.1:<port>/conch-passkey-return, where the app listens.
	PasskeyHandoffReturnLoopback PasskeyHandoffReturn = "loopback"
)

// Valid reports whether r is a recognized return.
func (r PasskeyHandoffReturn) Valid() bool {
	switch r {
	case PasskeyHandoffReturnLink, PasskeyHandoffReturnLoopback:
		return true
	default:
		return false
	}
}

// PasskeyCredentialType is a WebAuthn PublicKeyCredentialType. There is
// one.
type PasskeyCredentialType string

const PasskeyCredentialTypePublicKey PasskeyCredentialType = "public-key"

// Valid reports whether t is "public-key".
func (t PasskeyCredentialType) Valid() bool {
	switch t {
	case PasskeyCredentialTypePublicKey:
		return true
	default:
		return false
	}
}

// PasskeyAttestation is the attestation conveyance the server asks for.
// Conch asks for "none" only (design §8.3) and validates nothing else.
type PasskeyAttestation string

const PasskeyAttestationNone PasskeyAttestation = "none"

// Valid reports whether a is "none".
func (a PasskeyAttestation) Valid() bool {
	switch a {
	case PasskeyAttestationNone:
		return true
	default:
		return false
	}
}

// PasskeyUserVerification is a WebAuthn UserVerificationRequirement. The
// server asks for "required" on passwordless sign-in, stand-alone step-up
// and every hand-off, and "preferred" for a second factor (design §3.1). It
// reads UV from the signed flags, never from what it asked for.
type PasskeyUserVerification string

const (
	PasskeyUserVerificationRequired    PasskeyUserVerification = "required"
	PasskeyUserVerificationPreferred   PasskeyUserVerification = "preferred"
	PasskeyUserVerificationDiscouraged PasskeyUserVerification = "discouraged"
)

// Valid reports whether v is a recognized requirement.
func (v PasskeyUserVerification) Valid() bool {
	switch v {
	case PasskeyUserVerificationRequired, PasskeyUserVerificationPreferred, PasskeyUserVerificationDiscouraged:
		return true
	default:
		return false
	}
}

// PasskeyResidentKey is a WebAuthn ResidentKeyRequirement: whether the
// authenticator must make a discoverable credential, which passwordless
// sign-in needs.
type PasskeyResidentKey string

const (
	PasskeyResidentKeyRequired    PasskeyResidentKey = "required"
	PasskeyResidentKeyPreferred   PasskeyResidentKey = "preferred"
	PasskeyResidentKeyDiscouraged PasskeyResidentKey = "discouraged"
)

// Valid reports whether k is a recognized requirement.
func (k PasskeyResidentKey) Valid() bool {
	switch k {
	case PasskeyResidentKeyRequired, PasskeyResidentKeyPreferred, PasskeyResidentKeyDiscouraged:
		return true
	default:
		return false
	}
}

// PasskeyAuthenticatorAttachment is a WebAuthn AuthenticatorAttachment, as
// the server may ask for it in authenticatorSelection. What a browser
// reports in a response's authenticatorAttachment is a plain string: the
// server keeps it as a label and does not refuse a value it does not know.
type PasskeyAuthenticatorAttachment string

const (
	PasskeyAttachmentPlatform      PasskeyAuthenticatorAttachment = "platform"
	PasskeyAttachmentCrossPlatform PasskeyAuthenticatorAttachment = "cross-platform"
)

// Valid reports whether a is a recognized attachment.
func (a PasskeyAuthenticatorAttachment) Valid() bool {
	switch a {
	case PasskeyAttachmentPlatform, PasskeyAttachmentCrossPlatform:
		return true
	default:
		return false
	}
}

// PasskeyHint is a WebAuthn PublicKeyCredentialHint, which the server may
// put in its options to suggest a kind of authenticator.
type PasskeyHint string

const (
	PasskeyHintSecurityKey  PasskeyHint = "security-key"
	PasskeyHintClientDevice PasskeyHint = "client-device"
	PasskeyHintHybrid       PasskeyHint = "hybrid"
)

// Valid reports whether h is a recognized hint.
func (h PasskeyHint) Valid() bool {
	switch h {
	case PasskeyHintSecurityKey, PasskeyHintClientDevice, PasskeyHintHybrid:
		return true
	default:
		return false
	}
}

// PasskeyV1 is one passkey as its holder sees it in Your passkeys, and as
// an operator with act_as_members (or an owner) sees another's (design
// §9.1, §9.4). It carries no credential id, public key, user handle or
// counter. AddedFrom is the label of the sign-in that registered it (empty
// when that sign-in had none), so a passkey a thief labelled to look like
// the person's own is still traced. RegisteredBy is the passkey whose proof
// (or, failing that, whose session) authorised the registration, its
// parent in the chain a removal follows (§7.1); a setup root has none, and
// one registered with a passkey's proof always has one. UserVerifying is
// whether UV was seen at registration. Usable is false once the server's RP
// ID no longer matches the one it was registered for (§6.4). Transports is
// what the browser reported, never null.
type PasskeyV1 struct {
	ID             int64                 `json:"id"`
	Label          string                `json:"label"`
	CreatedAt      Timestamp             `json:"created_at"`
	LastUsedAt     *Timestamp            `json:"last_used_at,omitempty"`
	AddedFrom      string                `json:"added_from"`
	RegisteredWith PasskeyRegisteredWith `json:"registered_with"`
	RegisteredBy   *int64                `json:"registered_by,omitempty"`
	BackupEligible bool                  `json:"backup_eligible"`
	BackedUp       bool                  `json:"backed_up"`
	UserVerifying  bool                  `json:"user_verifying"`
	Transports     []string              `json:"transports"`
	Usable         bool                  `json:"usable"`
}

// MarshalJSON writes Transports as [] when nil, never null.
func (p PasskeyV1) MarshalJSON() ([]byte, error) {
	type wire PasskeyV1
	w := wire(p)
	if w.Transports == nil {
		w.Transports = []string{}
	}
	return json.Marshal(w)
}

// Validate reports whether the passkey is well-formed.
func (p PasskeyV1) Validate() error {
	if p.ID <= 0 {
		return errors.New("schema: passkey id must be positive")
	}
	if err := validatePasskeyLabel(p.Label); err != nil {
		return err
	}
	if p.CreatedAt.IsZero() {
		return errors.New("schema: passkey created_at is required")
	}
	if !utf8.ValidString(p.AddedFrom) || utf8.RuneCountInString(p.AddedFrom) > MaxCredentialLabelLength {
		return fmt.Errorf("schema: passkey added_from must be valid UTF-8 of at most %d characters", MaxCredentialLabelLength)
	}
	if !p.RegisteredWith.Valid() {
		return fmt.Errorf("schema: passkey registered_with must be one of: %s", strings.Join(Vocabularies["PasskeyRegisteredWith"], ", "))
	}
	switch {
	case p.RegisteredBy != nil && *p.RegisteredBy <= 0:
		return errors.New("schema: passkey registered_by must be positive")
	case p.RegisteredBy != nil && *p.RegisteredBy == p.ID:
		return errors.New("schema: a passkey is not its own parent")
	case p.RegisteredWith == PasskeyRegisteredWithSetup && p.RegisteredBy != nil:
		return errors.New("schema: a passkey registered at setup has no parent")
	case p.RegisteredWith == PasskeyRegisteredWithPasskey && p.RegisteredBy == nil:
		return errors.New("schema: a passkey registered with a passkey's proof names it in registered_by")
	}
	if p.BackedUp && !p.BackupEligible {
		return errors.New("schema: a passkey cannot be backed up without being backup eligible")
	}
	return validatePasskeyTransports("passkey transports", p.Transports)
}

// ListPasskeysResponseV1 is the response to GET /v1/passkeys/mine and GET
// /v1/principals/{id}/passkeys: the live passkeys, usable or not. Passkeys
// is always a JSON array, never null.
type ListPasskeysResponseV1 struct {
	Passkeys []PasskeyV1 `json:"passkeys"`
}

// MarshalJSON writes Passkeys as [] when nil, never null.
func (r ListPasskeysResponseV1) MarshalJSON() ([]byte, error) {
	type wire ListPasskeysResponseV1
	w := wire(r)
	if w.Passkeys == nil {
		w.Passkeys = []PasskeyV1{}
	}
	return json.Marshal(w)
}

// Validate reports whether every passkey is well-formed and listed once.
func (r ListPasskeysResponseV1) Validate() error {
	seen := make(map[int64]struct{}, len(r.Passkeys))
	for i, p := range r.Passkeys {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("schema: passkeys[%d]: %w", i, err)
		}
		if _, dup := seen[p.ID]; dup {
			return fmt.Errorf("schema: passkeys[%d]: id listed twice", i)
		}
		seen[p.ID] = struct{}{}
	}
	return nil
}

// RenamePasskeyRequestV1 is the body of PUT /v1/passkeys/mine/{id}: the
// passkey's new label.
type RenamePasskeyRequestV1 struct {
	Label string `json:"label"`
}

// Validate reports whether the label follows the display-name rules and
// MaxPasskeyLabelLength.
func (r RenamePasskeyRequestV1) Validate() error { return validatePasskeyLabel(r.Label) }

// PasskeyRelyingPartyV1 is the options' rp (PublicKeyCredentialRpEntity).
// ID is the configured RP ID, the instance's exact host, always given.
type PasskeyRelyingPartyV1 struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Validate reports whether the RP ID is a host name and the name present.
func (rp PasskeyRelyingPartyV1) Validate() error {
	if err := validatePasskeyRPID("rp.id", rp.ID); err != nil {
		return err
	}
	return validatePasskeyEntityName("rp.name", rp.Name, true)
}

// PasskeyUserV1 is the options' user (PublicKeyCredentialUserEntityJSON).
// ID is the principal's WebAuthn user handle (32 random bytes, never the
// row id or the name), in base64url.
type PasskeyUserV1 struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
}

// Validate reports whether the handle is base64url of 1 to
// MaxPasskeyUserHandleBytes bytes and the names are bounded.
func (u PasskeyUserV1) Validate() error {
	if err := validateBase64URL("user.id", u.ID, 1, MaxPasskeyUserHandleBytes); err != nil {
		return err
	}
	if err := validatePasskeyEntityName("user.name", u.Name, true); err != nil {
		return err
	}
	return validatePasskeyEntityName("user.displayName", u.DisplayName, false)
}

// PasskeyCredentialParameterV1 is one of pubKeyCredParams: a type and a
// COSE algorithm the server will verify.
type PasskeyCredentialParameterV1 struct {
	Type PasskeyCredentialType `json:"type"`
	Alg  int64                 `json:"alg"`
}

// PasskeyCredentialDescriptorV1 is one of excludeCredentials or
// allowCredentials (PublicKeyCredentialDescriptorJSON): a credential id in
// base64url and the transports stored with it.
type PasskeyCredentialDescriptorV1 struct {
	Type       PasskeyCredentialType `json:"type"`
	ID         string                `json:"id"`
	Transports []string              `json:"transports,omitempty"`
}

// Validate reports whether the descriptor is well-formed.
func (d PasskeyCredentialDescriptorV1) Validate() error {
	if !d.Type.Valid() {
		return errors.New(`schema: a credential descriptor's type must be "public-key"`)
	}
	if err := validateBase64URL("credential id", d.ID, 1, MaxPasskeyCredentialIDBytes); err != nil {
		return err
	}
	return validatePasskeyTransports("credential transports", d.Transports)
}

// PasskeyAuthenticatorSelectionV1 is the options' authenticatorSelection
// (AuthenticatorSelectionCriteria). RequireResidentKey is WebAuthn Level 1's
// form of ResidentKey "required", kept for older browsers: true only with
// it.
type PasskeyAuthenticatorSelectionV1 struct {
	AuthenticatorAttachment PasskeyAuthenticatorAttachment `json:"authenticatorAttachment,omitempty"`
	ResidentKey             PasskeyResidentKey             `json:"residentKey,omitempty"`
	RequireResidentKey      bool                           `json:"requireResidentKey,omitempty"`
	UserVerification        PasskeyUserVerification        `json:"userVerification,omitempty"`
}

// Validate reports whether every member given is a recognized value.
func (s PasskeyAuthenticatorSelectionV1) Validate() error {
	if s.AuthenticatorAttachment != "" && !s.AuthenticatorAttachment.Valid() {
		return fmt.Errorf("schema: authenticatorAttachment must be one of: %s", strings.Join(Vocabularies["PasskeyAuthenticatorAttachment"], ", "))
	}
	if s.ResidentKey != "" && !s.ResidentKey.Valid() {
		return fmt.Errorf("schema: residentKey must be one of: %s", strings.Join(Vocabularies["PasskeyResidentKey"], ", "))
	}
	if s.RequireResidentKey && s.ResidentKey != PasskeyResidentKeyRequired {
		return errors.New(`schema: requireResidentKey is true only with residentKey "required"`)
	}
	if s.UserVerification != "" && !s.UserVerification.Valid() {
		return fmt.Errorf("schema: userVerification must be one of: %s", strings.Join(Vocabularies["PasskeyUserVerification"], ", "))
	}
	return nil
}

// PasskeyCreationOptionsV1 is the JSON form of a registration's
// PublicKeyCredentialCreationOptions (WebAuthn L3
// PublicKeyCredentialCreationOptionsJSON), as the server builds it for one
// ceremony: the browser passes it to parseCreationOptionsFromJSON unchanged.
// Challenge is PasskeyChallengeBytes in base64url. PubKeyCredParams offers
// only the algorithms the server verifies, each once. ExcludeCredentials
// names the principal's existing passkeys. Attestation is "none", and
// nothing else validates (design §8.3). Extensions are never asked for.
type PasskeyCreationOptionsV1 struct {
	RP                     PasskeyRelyingPartyV1           `json:"rp"`
	User                   PasskeyUserV1                   `json:"user"`
	Challenge              string                          `json:"challenge"`
	PubKeyCredParams       []PasskeyCredentialParameterV1  `json:"pubKeyCredParams"`
	Timeout                int64                           `json:"timeout,omitempty"`
	ExcludeCredentials     []PasskeyCredentialDescriptorV1 `json:"excludeCredentials,omitempty"`
	AuthenticatorSelection PasskeyAuthenticatorSelectionV1 `json:"authenticatorSelection"`
	Attestation            PasskeyAttestation              `json:"attestation"`
	Hints                  []PasskeyHint                   `json:"hints,omitempty"`
}

// Validate reports whether the options are well-formed.
func (o PasskeyCreationOptionsV1) Validate() error {
	if err := o.RP.Validate(); err != nil {
		return err
	}
	if err := o.User.Validate(); err != nil {
		return err
	}
	if err := validateBase64URL("challenge", o.Challenge, PasskeyChallengeBytes, PasskeyChallengeBytes); err != nil {
		return err
	}
	if len(o.PubKeyCredParams) == 0 {
		return errors.New("schema: pubKeyCredParams must offer at least one algorithm")
	}
	var algs []int64
	for i, p := range o.PubKeyCredParams {
		if !p.Type.Valid() {
			return fmt.Errorf(`schema: pubKeyCredParams[%d]: type must be "public-key"`, i)
		}
		switch p.Alg {
		case PasskeyAlgES256, PasskeyAlgEdDSA, PasskeyAlgRS256:
		default:
			return fmt.Errorf("schema: pubKeyCredParams[%d]: alg must be one of %d, %d, %d", i, PasskeyAlgES256, PasskeyAlgEdDSA, PasskeyAlgRS256)
		}
		if slices.Contains(algs, p.Alg) {
			return fmt.Errorf("schema: pubKeyCredParams[%d]: alg offered twice", i)
		}
		algs = append(algs, p.Alg)
	}
	if err := validatePasskeyTimeout(o.Timeout); err != nil {
		return err
	}
	if err := validatePasskeyDescriptors("excludeCredentials", o.ExcludeCredentials); err != nil {
		return err
	}
	if err := o.AuthenticatorSelection.Validate(); err != nil {
		return err
	}
	if !o.Attestation.Valid() {
		return errors.New(`schema: attestation must be "none"`)
	}
	return validatePasskeyHints(o.Hints)
}

// PasskeyRequestOptionsV1 is the JSON form of an assertion's
// PublicKeyCredentialRequestOptions (WebAuthn L3
// PublicKeyCredentialRequestOptionsJSON), as the server builds it for one
// ceremony. RPID is always given. AllowCredentials is, for every purpose
// bound to a principal (second factor, re-authentication, recovery reset,
// hand-off re-authentication), that principal's usable passkeys, which the
// verifier also enforces (internal/webauthn BeginAssertion); it is absent
// for passwordless sign-in, which lets the browser offer any discoverable
// passkey. UserVerification is always given (design §3.1).
type PasskeyRequestOptionsV1 struct {
	Challenge        string                          `json:"challenge"`
	Timeout          int64                           `json:"timeout,omitempty"`
	RPID             string                          `json:"rpId"`
	AllowCredentials []PasskeyCredentialDescriptorV1 `json:"allowCredentials,omitempty"`
	UserVerification PasskeyUserVerification         `json:"userVerification"`
	Hints            []PasskeyHint                   `json:"hints,omitempty"`
}

// Validate reports whether the options are well-formed.
func (o PasskeyRequestOptionsV1) Validate() error {
	if err := validateBase64URL("challenge", o.Challenge, PasskeyChallengeBytes, PasskeyChallengeBytes); err != nil {
		return err
	}
	if err := validatePasskeyTimeout(o.Timeout); err != nil {
		return err
	}
	if err := validatePasskeyRPID("rpId", o.RPID); err != nil {
		return err
	}
	if err := validatePasskeyDescriptors("allowCredentials", o.AllowCredentials); err != nil {
		return err
	}
	if !o.UserVerification.Valid() {
		return fmt.Errorf("schema: userVerification must be one of: %s", strings.Join(Vocabularies["PasskeyUserVerification"], ", "))
	}
	return validatePasskeyHints(o.Hints)
}

// PasskeyAttestationResponseV1 is a registration's response
// (AuthenticatorAttestationResponseJSON). The server verifies
// clientDataJSON and attestationObject alone (internal/webauthn
// RegistrationResponse); authenticatorData, publicKey and
// publicKeyAlgorithm are what the browser's toJSON adds, accepted so its
// output passes unchanged and never trusted. Transports is stored with the
// passkey and returned in later allowCredentials.
type PasskeyAttestationResponseV1 struct {
	ClientDataJSON     string   `json:"clientDataJSON"`
	AttestationObject  string   `json:"attestationObject"`
	AuthenticatorData  string   `json:"authenticatorData,omitempty"`
	Transports         []string `json:"transports,omitempty"`
	PublicKey          string   `json:"publicKey,omitempty"`
	PublicKeyAlgorithm int64    `json:"publicKeyAlgorithm,omitempty"`
}

// PasskeyRegistrationV1 is the browser's registration PublicKeyCredential
// in JSON form (WebAuthn L3 RegistrationResponseJSON). Validate checks the
// envelope internal/webauthn leaves to its caller: type "public-key", and id
// equal to rawId (both canonical base64url of the credential id, so the
// strings are equal exactly when the bytes are).
type PasskeyRegistrationV1 struct {
	ID                      string                       `json:"id"`
	RawID                   string                       `json:"rawId"`
	Type                    PasskeyCredentialType        `json:"type"`
	Response                PasskeyAttestationResponseV1 `json:"response"`
	AuthenticatorAttachment string                       `json:"authenticatorAttachment,omitempty"`
	ClientExtensionResults  json.RawMessage              `json:"clientExtensionResults,omitempty"`
}

// Validate reports whether the credential is well-formed.
func (c PasskeyRegistrationV1) Validate() error {
	if err := validatePasskeyEnvelope(c.ID, c.RawID, c.Type, c.AuthenticatorAttachment, c.ClientExtensionResults); err != nil {
		return err
	}
	r := c.Response
	if err := validateBase64URL("clientDataJSON", r.ClientDataJSON, 1, MaxPasskeyInputBytes); err != nil {
		return err
	}
	if err := validateBase64URL("attestationObject", r.AttestationObject, 1, MaxPasskeyInputBytes); err != nil {
		return err
	}
	if r.AuthenticatorData != "" {
		if err := validateBase64URL("authenticatorData", r.AuthenticatorData, MinPasskeyAuthenticatorDataBytes, MaxPasskeyInputBytes); err != nil {
			return err
		}
	}
	if r.PublicKey != "" {
		if err := validateBase64URL("publicKey", r.PublicKey, 1, MaxPasskeyInputBytes); err != nil {
			return err
		}
	}
	return validatePasskeyTransports("transports", r.Transports)
}

// PasskeyAssertionResponseV1 is an assertion's response
// (AuthenticatorAssertionResponseJSON). UserHandle is absent when the
// authenticator returned none; passwordless sign-in and the hand-off's
// sign-in require it (design §8.4).
type PasskeyAssertionResponseV1 struct {
	ClientDataJSON    string `json:"clientDataJSON"`
	AuthenticatorData string `json:"authenticatorData"`
	Signature         string `json:"signature"`
	UserHandle        string `json:"userHandle,omitempty"`
}

// PasskeyAssertionV1 is the browser's assertion PublicKeyCredential in JSON
// form (WebAuthn L3 AuthenticationResponseJSON). Validate checks the
// envelope as for a registration.
type PasskeyAssertionV1 struct {
	ID                      string                     `json:"id"`
	RawID                   string                     `json:"rawId"`
	Type                    PasskeyCredentialType      `json:"type"`
	Response                PasskeyAssertionResponseV1 `json:"response"`
	AuthenticatorAttachment string                     `json:"authenticatorAttachment,omitempty"`
	ClientExtensionResults  json.RawMessage            `json:"clientExtensionResults,omitempty"`
}

// Validate reports whether the credential is well-formed.
func (c PasskeyAssertionV1) Validate() error {
	if err := validatePasskeyEnvelope(c.ID, c.RawID, c.Type, c.AuthenticatorAttachment, c.ClientExtensionResults); err != nil {
		return err
	}
	r := c.Response
	if err := validateBase64URL("clientDataJSON", r.ClientDataJSON, 1, MaxPasskeyInputBytes); err != nil {
		return err
	}
	if err := validateBase64URL("authenticatorData", r.AuthenticatorData, MinPasskeyAuthenticatorDataBytes, MaxPasskeyInputBytes); err != nil {
		return err
	}
	if err := validateBase64URL("signature", r.Signature, 1, MaxPasskeyInputBytes); err != nil {
		return err
	}
	if r.UserHandle != "" {
		return validateBase64URL("userHandle", r.UserHandle, 1, MaxPasskeyUserHandleBytes)
	}
	return nil
}

// BeginPasskeyResponseV1 is the answer of every route that begins a
// ceremony (POST /v1/passkeys/register/begin, POST
// /v1/passkeys/login/begin, and the re-authentication and recovery-reset
// begins; the hand-off page's begin answers
// BeginPasskeyHandoffCeremonyResponseV1 instead): the ceremony id, which
// the finish sends back, and exactly one of the options, CreationOptions
// for a registration and RequestOptions for an assertion. The server binds the ceremony to its
// purpose and subject; the id is opaque to the client.
type BeginPasskeyResponseV1 struct {
	Ceremony        string                    `json:"ceremony"`
	CreationOptions *PasskeyCreationOptionsV1 `json:"creation_options,omitempty"`
	RequestOptions  *PasskeyRequestOptionsV1  `json:"request_options,omitempty"`
}

// Validate reports whether the ceremony id is well-formed and exactly one
// of the options is given, and valid.
func (r BeginPasskeyResponseV1) Validate() error {
	if err := ValidatePasskeyCeremony(r.Ceremony); err != nil {
		return err
	}
	switch {
	case (r.CreationOptions == nil) == (r.RequestOptions == nil):
		return errors.New("schema: a begun ceremony carries exactly one of creation_options and request_options")
	case r.CreationOptions != nil:
		return r.CreationOptions.Validate()
	default:
		return r.RequestOptions.Validate()
	}
}

// FinishPasskeyRegistrationRequestV1 is the body of POST
// /v1/passkeys/register/finish: the ceremony, the label the person gives
// the passkey, and the browser's credential.
type FinishPasskeyRegistrationRequestV1 struct {
	Ceremony   string                `json:"ceremony"`
	Label      string                `json:"label"`
	Credential PasskeyRegistrationV1 `json:"credential"`
}

// Validate reports whether the request is well-formed.
func (r FinishPasskeyRegistrationRequestV1) Validate() error {
	if err := ValidatePasskeyCeremony(r.Ceremony); err != nil {
		return err
	}
	if err := validatePasskeyLabel(r.Label); err != nil {
		return err
	}
	return r.Credential.Validate()
}

// PasskeyLoginRequestV1 is the body of POST /v1/passkeys/login/finish, a
// passwordless sign-in with a user-verifying passkey: the ceremony, the
// assertion, which must carry userHandle (the principal comes from the
// passkey row and the handle agreeing, design §8.4), and, as on
// LoginRequestV1, the declaration of a client that may keep an operator's
// sign-in. It answers LoginResponseV1 with LoginNextSignedIn.
type PasskeyLoginRequestV1 struct {
	Ceremony   string             `json:"ceremony"`
	Credential PasskeyAssertionV1 `json:"credential"`
	Client     string             `json:"client,omitempty"`
	Keep       bool               `json:"keep,omitempty"`
	DeviceName string             `json:"device_name,omitempty"`
}

// Validate reports whether the request is well-formed.
func (r PasskeyLoginRequestV1) Validate() error {
	if err := ValidatePasskeyCeremony(r.Ceremony); err != nil {
		return err
	}
	if err := r.Credential.Validate(); err != nil {
		return err
	}
	if r.Credential.Response.UserHandle == "" {
		return errors.New("schema: a passwordless sign-in's assertion carries userHandle")
	}
	return validateKeepDeviceName(r.Client, r.Keep, r.DeviceName)
}

// PasskeySecondFactorRequestV1 is the body of POST /v1/login/passkey, the
// passkey completion of a LoginNextSecondFactor step: the step's challenge,
// which the server bound to the pending login and to the ceremony whose
// options the step carried, and the assertion. Keeping is declared here or
// at the password step, as on TOTPLoginRequestV1. A refused assertion
// counts as one of the pending login's attempts and against the name's
// window. It answers LoginResponseV1 with LoginNextSignedIn.
type PasskeySecondFactorRequestV1 struct {
	Challenge  string             `json:"challenge"`
	Credential PasskeyAssertionV1 `json:"credential"`
	Client     string             `json:"client,omitempty"`
	Keep       bool               `json:"keep,omitempty"`
	DeviceName string             `json:"device_name,omitempty"`
}

// Validate reports whether the request is well-formed.
func (r PasskeySecondFactorRequestV1) Validate() error {
	if err := ValidatePendingLoginChallenge(r.Challenge); err != nil {
		return err
	}
	if err := r.Credential.Validate(); err != nil {
		return err
	}
	return validateKeepDeviceName(r.Client, r.Keep, r.DeviceName)
}

// FinishRecoveryCodeResetRequestV1 is the body of the recovery-code
// reset's completion route, for an operator whose redemption
// (RedeemRecoveryCodeRequestV1 listing "passkey" in second_factors) was
// answered with a passkey step, a BeginPasskeyResponseV1 whose ceremony the
// server bound to the pending reset (design §8.4, N3). It carries no
// password and no recovery code: the pending reset holds the code's hash
// and the new password's hashed record. It answers
// PasswordUpdatedResponseV1.
type FinishRecoveryCodeResetRequestV1 struct {
	Ceremony   string             `json:"ceremony"`
	Credential PasskeyAssertionV1 `json:"credential"`
}

// Validate reports whether the request is well-formed.
func (r FinishRecoveryCodeResetRequestV1) Validate() error {
	if err := ValidatePasskeyCeremony(r.Ceremony); err != nil {
		return err
	}
	return r.Credential.Validate()
}

// PasskeyHandoffRequestV1 is the body of POST /v1/passkeys/handoffs, with
// which the desktop's main process begins a hand-off to the system browser
// (design §5.3): its purpose; the PKCE challenge of a fresh
// PasskeyCodeVerifierBytes verifier, method S256 only; how the page returns
// the code (a conch: link, or a loopback port from 1024 to 65535, given
// only for loopback); and, for a sign-in, the keep declaration as on
// LoginRequestV1. A re-authentication is sent with the desktop's bearer and
// keeps nothing.
type PasskeyHandoffRequestV1 struct {
	Purpose             PasskeyHandoffPurpose `json:"purpose"`
	CodeChallenge       string                `json:"code_challenge"`
	CodeChallengeMethod string                `json:"code_challenge_method"`
	Return              PasskeyHandoffReturn  `json:"return"`
	Port                int                   `json:"port,omitempty"`
	Client              string                `json:"client,omitempty"`
	DeviceName          string                `json:"device_name,omitempty"`
	Keep                bool                  `json:"keep,omitempty"`
}

// Validate reports whether the request is well-formed.
func (r PasskeyHandoffRequestV1) Validate() error {
	if !r.Purpose.Valid() {
		return fmt.Errorf("schema: hand-off purpose must be one of: %s", strings.Join(Vocabularies["PasskeyHandoffPurpose"], ", "))
	}
	if err := validateBase64URL("code_challenge", r.CodeChallenge, PasskeyCodeChallengeBytes, PasskeyCodeChallengeBytes); err != nil {
		return err
	}
	if r.CodeChallengeMethod != PasskeyCodeChallengeMethodS256 {
		return errors.New(`schema: code_challenge_method must be "S256"`)
	}
	if err := validatePasskeyHandoffReturn(r.Return, r.Port); err != nil {
		return err
	}
	if r.Purpose == PasskeyHandoffReauth && r.Keep {
		return errors.New("schema: a re-authentication hand-off keeps nothing")
	}
	if r.DeviceName != "" {
		if err := ValidateDisplayName("device name", r.DeviceName, MaxCredentialLabelLength); err != nil {
			return err
		}
	}
	return validateKeepDeviceName(r.Client, r.Keep, r.DeviceName)
}

// PasskeyHandoffV1 is the answer to beginning a hand-off: its id, which
// main puts in the fragment of <origin>/app/passkey#handoff=<id> (a URL it
// builds itself, never one the server supplies), and when it expires.
type PasskeyHandoffV1 struct {
	Handoff   string    `json:"handoff"`
	ExpiresAt Timestamp `json:"expires_at"`
}

// Validate reports whether the id is well-formed and the expiry present.
func (h PasskeyHandoffV1) Validate() error {
	if err := ValidatePasskeyHandoffID(h.Handoff); err != nil {
		return err
	}
	if h.ExpiresAt.IsZero() {
		return errors.New("schema: hand-off expires_at is required")
	}
	return nil
}

// RedeemPasskeyHandoffRequestV1 is the body of POST
// /v1/passkeys/handoffs/{id}/redeem: the return code the page sent to the
// local machine, and the PKCE verifier only main holds. A sign-in answers
// LoginResponseV1, a re-authentication ReauthResponseV1.
type RedeemPasskeyHandoffRequestV1 struct {
	ReturnCode   string `json:"return_code"`
	CodeVerifier string `json:"code_verifier"`
}

// Validate reports whether the code and verifier are well-formed.
func (r RedeemPasskeyHandoffRequestV1) Validate() error {
	if err := validateBase64URL("return_code", r.ReturnCode, PasskeyReturnCodeBytes, PasskeyReturnCodeBytes); err != nil {
		return err
	}
	return validateBase64URL("code_verifier", r.CodeVerifier, PasskeyCodeVerifierBytes, PasskeyCodeVerifierBytes)
}

// The hand-off page's own calls (issue #3106, design §5.3 step 3). The page
// at <origin>/app/passkey#handoff=<id> reads the id from its fragment and
// sends it in the body of each call, never in a path or query, so it stays
// out of request logs as the fragment keeps it out of the page's. The page
// holds no bearer and no cookie: the hand-off id is its only reference, and
// the server finds the ceremony through the hand-off alone, so there is no
// ceremony id for the page to substitute (as PasskeySecondFactorRequestV1
// finds it through the pending login). None of these shapes carries the
// PKCE verifier, the redeemed credential or any token: the return code,
// which goes only to the local machine, is the one secret the page sees.

// BeginPasskeyHandoffCeremonyRequestV1 is the body of POST
// /v1/passkeys/handoffs/ceremony/begin, with which the hand-off page begins
// its ceremony: the hand-off id from the page's fragment. Each call begins
// a fresh ceremony, replacing any the hand-off had (design §5.3: always a
// fresh ceremony, never one completed from a browser session).
type BeginPasskeyHandoffCeremonyRequestV1 struct {
	Handoff string `json:"handoff"`
}

// Validate reports whether the hand-off id is well-formed.
func (r BeginPasskeyHandoffCeremonyRequestV1) Validate() error {
	return ValidatePasskeyHandoffID(r.Handoff)
}

// BeginPasskeyHandoffCeremonyResponseV1 is the answer to beginning the
// hand-off page's ceremony. Purpose, DeviceName and StartedAt fill the
// page's warning (design §5.3): "Sign in to the Conch app on <device
// name>, started at <time>. Continue only if you started this in the app
// just now." StartedAt is when the hand-off was begun (POST
// /v1/passkeys/handoffs), not this ceremony, and ExpiresAt is the
// hand-off's expiry, as PasskeyHandoffV1 answered it. DeviceName is the
// sign-in's declared device_name, or for a re-authentication the label of
// the bearer credential that began it; it is absent when there is none,
// and the page then names no device. It is the beginner's own text, never
// verified: the page shows it as plain text and relies on StartedAt.
//
// RequestOptions always requires user verification, since both purposes
// do. A sign-in's options list no allowCredentials (the principal comes
// from the passkey, design §8.4, and the anonymous page learns no
// credential id); a re-authentication's list the bearer's principal's
// usable passkeys.
type BeginPasskeyHandoffCeremonyResponseV1 struct {
	Purpose        PasskeyHandoffPurpose   `json:"purpose"`
	DeviceName     string                  `json:"device_name,omitempty"`
	StartedAt      Timestamp               `json:"started_at"`
	ExpiresAt      Timestamp               `json:"expires_at"`
	RequestOptions PasskeyRequestOptionsV1 `json:"request_options"`
}

// Validate reports whether the answer is well-formed: a known purpose, a
// device name under the credential-label rules, a start before the
// expiry, and options that require user verification and list
// allowCredentials exactly for a re-authentication.
func (r BeginPasskeyHandoffCeremonyResponseV1) Validate() error {
	if !r.Purpose.Valid() {
		return fmt.Errorf("schema: hand-off purpose must be one of: %s", strings.Join(Vocabularies["PasskeyHandoffPurpose"], ", "))
	}
	if r.DeviceName != "" {
		if err := ValidateDisplayName("device name", r.DeviceName, MaxCredentialLabelLength); err != nil {
			return err
		}
	}
	if r.StartedAt.IsZero() {
		return errors.New("schema: hand-off started_at is required")
	}
	if r.ExpiresAt.IsZero() {
		return errors.New("schema: hand-off expires_at is required")
	}
	if !r.ExpiresAt.Time().After(r.StartedAt.Time()) {
		return errors.New("schema: hand-off expires_at must be after started_at")
	}
	if err := r.RequestOptions.Validate(); err != nil {
		return err
	}
	if r.RequestOptions.UserVerification != PasskeyUserVerificationRequired {
		return errors.New(`schema: a hand-off's userVerification must be "required"`)
	}
	switch r.Purpose {
	case PasskeyHandoffSignIn:
		if len(r.RequestOptions.AllowCredentials) != 0 {
			return errors.New("schema: a sign-in hand-off's options list no allowCredentials")
		}
	case PasskeyHandoffReauth:
		if len(r.RequestOptions.AllowCredentials) == 0 {
			return errors.New("schema: a re-authentication hand-off's options list allowCredentials")
		}
	}
	return nil
}

// FinishPasskeyHandoffCeremonyRequestV1 is the body of POST
// /v1/passkeys/handoffs/ceremony/finish: the hand-off id and the browser's
// assertion. The server verifies it under design §8.4 and §5.3 (user
// verification required, the keyed client address the hand-off began
// from, the signature counter checked and written here, a sign-in's
// assertion carrying userHandle, a re-authentication's naming one of the
// bearer's principal's passkeys); any refusal is passkey_invalid. It
// answers FinishPasskeyHandoffCeremonyResponseV1.
type FinishPasskeyHandoffCeremonyRequestV1 struct {
	Handoff    string             `json:"handoff"`
	Credential PasskeyAssertionV1 `json:"credential"`
}

// Validate reports whether the request is well-formed.
func (r FinishPasskeyHandoffCeremonyRequestV1) Validate() error {
	if err := ValidatePasskeyHandoffID(r.Handoff); err != nil {
		return err
	}
	return r.Credential.Validate()
}

// FinishPasskeyHandoffCeremonyResponseV1 is the answer to a completed
// hand-off ceremony: where the page sends the one-use return code. Return
// and Port repeat what the hand-off's begin declared
// (PasskeyHandoffRequestV1); the page builds the destination itself from
// them, the hand-off id and this code, and from nothing else:
// conch://passkey?handoff=<id>&code=<code> for a link, or
// http://127.0.0.1:<port>/conch-passkey-return?handoff=<id>&code=<code>
// for loopback. Port is given only for loopback. The page navigates there
// and never shows the code (no typed code, design §5.3 step 4).
type FinishPasskeyHandoffCeremonyResponseV1 struct {
	Return     PasskeyHandoffReturn `json:"return"`
	Port       int                  `json:"port,omitempty"`
	ReturnCode string               `json:"return_code"`
}

// Validate reports whether the return is known, a loopback port is from
// 1024 to 65535 and a link carries none, and the code is
// PasskeyReturnCodeBytes of unpadded base64url.
func (r FinishPasskeyHandoffCeremonyResponseV1) Validate() error {
	if err := validatePasskeyHandoffReturn(r.Return, r.Port); err != nil {
		return err
	}
	return validateBase64URL("return_code", r.ReturnCode, PasskeyReturnCodeBytes, PasskeyReturnCodeBytes)
}

// validatePasskeyHandoffReturn reports whether ret is a known return and
// port fits it: none for a link, MinPasskeyLoopbackPort to
// MaxPasskeyLoopbackPort for loopback.
func validatePasskeyHandoffReturn(ret PasskeyHandoffReturn, port int) error {
	switch ret {
	case PasskeyHandoffReturnLink:
		if port != 0 {
			return errors.New("schema: a link return carries no port")
		}
	case PasskeyHandoffReturnLoopback:
		if port < MinPasskeyLoopbackPort || port > MaxPasskeyLoopbackPort {
			return fmt.Errorf("schema: a loopback return's port must be from %d to %d", MinPasskeyLoopbackPort, MaxPasskeyLoopbackPort)
		}
	default:
		return fmt.Errorf("schema: hand-off return must be one of: %s", strings.Join(Vocabularies["PasskeyHandoffReturn"], ", "))
	}
	return nil
}

// PasskeysRemovedV1 is what a password change or the holder's own sign-out
// everywhere did to their passkeys (design §7.1): Removed lists the ids of
// every passkey it removed, the registration chain included, never null.
// PasskeysLeft is set, beside an empty Removed, only when the caller's own
// sign-out came from their own session that is not self_made and so
// removed none; an empty Removed alone never means "you had none". It is
// never on the answer to a revoke-all on another principal, which leaves
// passkeys alone and answers the same whether or not the target has any
// (T2).
type PasskeysRemovedV1 struct {
	Removed      []int64      `json:"removed"`
	PasskeysLeft PasskeysLeft `json:"passkeys_left,omitempty"`
}

// MarshalJSON writes Removed as [] when nil, never null.
func (p PasskeysRemovedV1) MarshalJSON() ([]byte, error) {
	type wire PasskeysRemovedV1
	w := wire(p)
	if w.Removed == nil {
		w.Removed = []int64{}
	}
	return json.Marshal(w)
}

// Validate reports whether the ids are positive and listed once, and
// passkeys_left, when set, is known and beside an empty list.
func (p PasskeysRemovedV1) Validate() error {
	if err := validatePasskeyIDs("removed", p.Removed); err != nil {
		return err
	}
	if p.PasskeysLeft != "" {
		if !p.PasskeysLeft.Valid() {
			return fmt.Errorf("schema: passkeys_left must be absent or one of: %s", strings.Join(Vocabularies["PasskeysLeft"], ", "))
		}
		if len(p.Removed) != 0 {
			return errors.New("schema: passkeys_left is set only when no passkey was removed")
		}
	}
	return nil
}

// ValidatePasskeyCeremony reports whether id has the exact shape of a
// ceremony id: PasskeyCeremonyIDBytes in unpadded base64url.
func ValidatePasskeyCeremony(id string) error {
	return validateBase64URL("ceremony", id, PasskeyCeremonyIDBytes, PasskeyCeremonyIDBytes)
}

// ValidatePasskeyHandoffID reports whether id has the exact shape of a
// hand-off id: PasskeyHandoffIDBytes in unpadded base64url.
func ValidatePasskeyHandoffID(id string) error {
	return validateBase64URL("handoff", id, PasskeyHandoffIDBytes, PasskeyHandoffIDBytes)
}

// validateBase64URL reports whether s is unpadded base64url (RFC 4648 §5,
// canonical: no "=", no "+" or "/", no line break, zero trailing bits)
// decoding to minBytes to maxBytes bytes. The error names the field and
// never echoes the value.
func validateBase64URL(field, s string, minBytes, maxBytes int) error {
	if s == "" {
		return fmt.Errorf("schema: %s is required", field)
	}
	if len(s) > base64.RawURLEncoding.EncodedLen(maxBytes) {
		return fmt.Errorf("schema: %s is too long", field)
	}
	// The decoder skips \r and \n; the alphabet check refuses them first.
	for _, c := range []byte(s) {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return fmt.Errorf("schema: %s must be unpadded base64url", field)
		}
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		return fmt.Errorf("schema: %s must be unpadded base64url", field)
	}
	if len(b) < minBytes || len(b) > maxBytes {
		if minBytes == maxBytes {
			return fmt.Errorf("schema: %s must be %d bytes", field, minBytes)
		}
		return fmt.Errorf("schema: %s must be %d to %d bytes", field, minBytes, maxBytes)
	}
	return nil
}

// validatePasskeyEnvelope checks the members a registration and an
// assertion share.
func validatePasskeyEnvelope(id, rawID string, typ PasskeyCredentialType, attachment string, ext json.RawMessage) error {
	if err := validateBase64URL("rawId", rawID, 1, MaxPasskeyCredentialIDBytes); err != nil {
		return err
	}
	if id != rawID {
		return errors.New("schema: a credential's id must equal its rawId")
	}
	if !typ.Valid() {
		return errors.New(`schema: a credential's type must be "public-key"`)
	}
	if len(attachment) > MaxPasskeyTransportBytes || !isPasskeyToken(attachment, true) {
		return errors.New("schema: authenticatorAttachment is malformed")
	}
	if ext != nil {
		if len(ext) > MaxPasskeyExtensionResultsBytes {
			return errors.New("schema: clientExtensionResults is too long")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(ext, &obj); err != nil || obj == nil {
			return errors.New("schema: clientExtensionResults must be a JSON object")
		}
	}
	return nil
}

// validatePasskeyTransports bounds a transports list. The values are the
// browser's (WebAuthn AuthenticatorTransport, "usb", "internal", "hybrid"
// and so on); one the server does not know is kept, not refused, as
// WebAuthn requires.
func validatePasskeyTransports(field string, ts []string) error {
	if len(ts) > MaxPasskeyTransports {
		return fmt.Errorf("schema: %s must list at most %d", field, MaxPasskeyTransports)
	}
	for _, t := range ts {
		if t == "" || len(t) > MaxPasskeyTransportBytes || !isPasskeyToken(t, false) {
			return fmt.Errorf("schema: %s has a malformed entry", field)
		}
	}
	return nil
}

// isPasskeyToken reports whether s is lower-case ASCII letters, digits and
// hyphens, the shape of every WebAuthn enumeration value.
func isPasskeyToken(s string, emptyOK bool) bool {
	if s == "" {
		return emptyOK
	}
	for _, c := range []byte(s) {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
			return false
		}
	}
	return true
}

func validatePasskeyDescriptors(field string, ds []PasskeyCredentialDescriptorV1) error {
	if len(ds) > MaxPasskeyCredentials {
		return fmt.Errorf("schema: %s must list at most %d", field, MaxPasskeyCredentials)
	}
	for i, d := range ds {
		if err := d.Validate(); err != nil {
			return fmt.Errorf("schema: %s[%d]: %w", field, i, err)
		}
		for _, e := range ds[:i] {
			if e.ID == d.ID {
				return fmt.Errorf("schema: %s[%d]: credential listed twice", field, i)
			}
		}
	}
	return nil
}

func validatePasskeyHints(hs []PasskeyHint) error {
	for i, h := range hs {
		if !h.Valid() {
			return fmt.Errorf("schema: hints must be of: %s", strings.Join(Vocabularies["PasskeyHint"], ", "))
		}
		if slices.Contains(hs[:i], h) {
			return errors.New("schema: a hint is listed twice")
		}
	}
	return nil
}

func validatePasskeyTimeout(ms int64) error {
	if ms < 0 || ms > MaxPasskeyTimeoutMillis {
		return fmt.Errorf("schema: timeout must be absent or from 1 to %d milliseconds", MaxPasskeyTimeoutMillis)
	}
	return nil
}

// validatePasskeyRPID reports whether id has the shape of a normalised RP
// ID (design §6.1): lower-case ASCII host labels (IDNA A-labels) separated
// by single dots, no trailing dot, no port, scheme or path. The server's
// start-up checks (no IP literal, single label only for localhost) are
// stricter and its own.
func validatePasskeyRPID(field, id string) error {
	if id == "" || len(id) > 253 {
		return fmt.Errorf("schema: %s must be a host name of 1 to 253 characters", field)
	}
	for _, label := range strings.Split(id, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || !isPasskeyToken(label, false) {
			return fmt.Errorf("schema: %s must be a lower-case host name", field)
		}
	}
	return nil
}

func validatePasskeyEntityName(field, name string, required bool) error {
	if required && strings.TrimSpace(name) == "" {
		return fmt.Errorf("schema: %s is required", field)
	}
	if !utf8.ValidString(name) || len(name) > MaxPasskeyRPNameBytes {
		return fmt.Errorf("schema: %s must be valid UTF-8 of at most %d bytes", field, MaxPasskeyRPNameBytes)
	}
	return nil
}

func validatePasskeyLabel(label string) error {
	if strings.TrimSpace(label) == "" {
		return errors.New("schema: passkey label is required")
	}
	return ValidateDisplayName("passkey label", label, MaxPasskeyLabelLength)
}

// validatePasskeyIDs reports whether ids are positive passkey row ids,
// each listed once, at most MaxKeepPasskeys of them.
func validatePasskeyIDs(field string, ids []int64) error {
	if len(ids) > MaxKeepPasskeys {
		return fmt.Errorf("schema: %s must list at most %d passkeys", field, MaxKeepPasskeys)
	}
	for i, id := range ids {
		if id <= 0 {
			return fmt.Errorf("schema: %s ids must be positive", field)
		}
		if slices.Contains(ids[:i], id) {
			return fmt.Errorf("schema: %s lists a passkey twice", field)
		}
	}
	return nil
}

// validateSecondFactors bounds a client's second_factors list: at most
// MaxSecondFactors values, each of a vocabulary value's shape. A value the
// server does not know is passed over, not refused (SecondFactor).
func validateSecondFactors(fs []SecondFactor) error {
	if len(fs) > MaxSecondFactors {
		return fmt.Errorf("schema: second_factors must list at most %d", MaxSecondFactors)
	}
	for _, f := range fs {
		if f == "" || len(f) > 32 || !isFactorToken(string(f)) {
			return errors.New("schema: second_factors has a malformed entry")
		}
	}
	return nil
}

func isFactorToken(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// HasSecondFactor reports whether fs lists f.
func HasSecondFactor(fs []SecondFactor, f SecondFactor) bool { return slices.Contains(fs, f) }
