package webauthn

// check names the verification step that refused an input. It is logged
// and kept on the Error for this package's tests; it is never part of the
// error's text and has no exported accessor, so it cannot reach a client.
type check string

// Ceremony checks.
const (
	checkConfig          check = "config"           // a Begin argument the package cannot honour
	checkRandom          check = "random"           // crypto/rand failed
	checkCapacity        check = "capacity"         // too many pending ceremonies
	checkCeremonyUnknown check = "ceremony_unknown" // never begun, already spent, or lost on restart
	checkCeremonyExpired check = "ceremony_expired"
	checkCeremonyKind    check = "ceremony_kind" // a registration finished as an assertion, or the reverse
	checkPurpose         check = "purpose"
	checkSubject         check = "subject"
	checkInputSize       check = "input_size"
)

// Client data checks (clientdata.go).
const (
	checkClientDataJSON check = "client_data_json" // not strict JSON: UTF-8, syntax, duplicate or wrong-case keys, trailing data
	checkClientDataType check = "client_data_type"
	checkChallenge      check = "challenge"
	checkOrigin         check = "origin"
	checkCrossOrigin    check = "cross_origin"
	checkTopOrigin      check = "top_origin"
	checkTokenBinding   check = "token_binding"
)

// Attestation object and authenticator data checks (authdata.go).
const (
	checkAttestationObject  check = "attestation_object"
	checkAttestationFormat  check = "attestation_format"
	checkAuthDataLength     check = "authdata_length"
	checkRPIDHash           check = "rp_id_hash"
	checkUserPresent        check = "user_present"
	checkUserVerified       check = "user_verified"
	checkBackupState        check = "backup_state"    // BS set with BE clear
	checkBackupEligible     check = "backup_eligible" // BE differs from the stored passkey's
	checkAttestedData       check = "attested_data"
	checkCredentialIDLength check = "credential_id_length" //nolint:gosec // a check name, not a credential
	checkCredentialID       check = "credential_id"        //nolint:gosec // a check name, not a credential
	// rawId not among the ceremony's allowed credential ids
	checkCredentialNotAllowed check = "credential_not_allowed" //nolint:gosec // a check name, not a credential
	checkExtensions           check = "extensions"
	checkTrailingBytes        check = "trailing_bytes"
)

// Key, signature and binding checks (cose.go, ceremony.go).
const (
	checkKey        check = "key"       // a malformed COSE key, or one whose kty, crv or parameters do not fit its alg
	checkAlgorithm  check = "algorithm" // not ES256, EdDSA or RS256, or not offered
	checkSignature  check = "signature"
	checkUserHandle check = "user_handle"
	checkCounter    check = "counter"
)

// CBOR checks (cbor.go).
const (
	checkCBORSize       check = "cbor_size"
	checkCBORTruncated  check = "cbor_truncated" // the input ends inside an item, or a declared length runs past it
	checkCBORNonMinimal check = "cbor_non_minimal"
	checkCBORIndefinite check = "cbor_indefinite"
	checkCBORReserved   check = "cbor_reserved" // additional information 28 to 30
	checkCBORTag        check = "cbor_tag"
	checkCBORSimple     check = "cbor_simple" // floats, undefined, and every simple value but false, true and null
	checkCBORUTF8       check = "cbor_utf8"
	checkCBORDepth      check = "cbor_depth"
	checkCBORKeyType    check = "cbor_key_type"
	checkCBORDuplicate  check = "cbor_duplicate_key"
	checkCBORTrailing   check = "cbor_trailing"
)

// Error is the package's one error type: a refusal. Its text is the same
// whatever the cause.
type Error struct {
	check check
}

func (e *Error) Error() string { return "webauthn: refused" }

// CounterRefused reports whether the refusal was the signature counter
// rule: the assertion's count was not above the stored one (and they were
// not both 0). The caller audits it as passkey_refused reason=counter and
// leaves the passkey for the person to see (design §8.3).
func (e *Error) CounterRefused() bool { return e != nil && e.check == checkCounter }

func refuse(c check) *Error { return &Error{check: c} }
