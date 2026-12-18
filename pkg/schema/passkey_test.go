package schema

import (
	"encoding/base64"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// passkeyFixtures is every new fixture of issues #3083 and #3106, with the
// type it decodes into: the new types of design §9.1 (the hand-off page's
// own begin and finish included) and the additions to existing types of
// §9.2.
var passkeyFixtures = []struct {
	file string
	new  func() interface{ Validate() error }
}{
	{"passkey-v1.json", func() interface{ Validate() error } { return new(PasskeyV1) }},
	{"passkey-v1-setup.json", func() interface{ Validate() error } { return new(PasskeyV1) }},
	{"list-passkeys-response-v1.json", func() interface{ Validate() error } { return new(ListPasskeysResponseV1) }},
	{"list-passkeys-response-v1-empty.json", func() interface{ Validate() error } { return new(ListPasskeysResponseV1) }},
	{"rename-passkey-request-v1.json", func() interface{ Validate() error } { return new(RenamePasskeyRequestV1) }},
	{"passkey-creation-options-v1.json", func() interface{ Validate() error } { return new(PasskeyCreationOptionsV1) }},
	{"passkey-request-options-v1.json", func() interface{ Validate() error } { return new(PasskeyRequestOptionsV1) }},
	{"passkey-request-options-v1-passwordless.json", func() interface{ Validate() error } { return new(PasskeyRequestOptionsV1) }},
	{"passkey-registration-v1.json", func() interface{ Validate() error } { return new(PasskeyRegistrationV1) }},
	{"passkey-registration-v1-security-key.json", func() interface{ Validate() error } { return new(PasskeyRegistrationV1) }},
	{"passkey-assertion-v1.json", func() interface{ Validate() error } { return new(PasskeyAssertionV1) }},
	{"passkey-assertion-v1-no-user-handle.json", func() interface{ Validate() error } { return new(PasskeyAssertionV1) }},
	{"begin-passkey-response-v1-registration.json", func() interface{ Validate() error } { return new(BeginPasskeyResponseV1) }},
	{"begin-passkey-response-v1-assertion.json", func() interface{ Validate() error } { return new(BeginPasskeyResponseV1) }},
	{"finish-passkey-registration-request-v1.json", func() interface{ Validate() error } { return new(FinishPasskeyRegistrationRequestV1) }},
	{"passkey-login-request-v1.json", func() interface{ Validate() error } { return new(PasskeyLoginRequestV1) }},
	{"passkey-login-request-v1-kept.json", func() interface{ Validate() error } { return new(PasskeyLoginRequestV1) }},
	{"passkey-second-factor-request-v1.json", func() interface{ Validate() error } { return new(PasskeySecondFactorRequestV1) }},
	{"finish-recovery-code-reset-request-v1.json", func() interface{ Validate() error } { return new(FinishRecoveryCodeResetRequestV1) }},
	{"passkey-handoff-request-v1.json", func() interface{ Validate() error } { return new(PasskeyHandoffRequestV1) }},
	{"passkey-handoff-request-v1-reauth.json", func() interface{ Validate() error } { return new(PasskeyHandoffRequestV1) }},
	{"passkey-handoff-v1.json", func() interface{ Validate() error } { return new(PasskeyHandoffV1) }},
	{"redeem-passkey-handoff-request-v1.json", func() interface{ Validate() error } { return new(RedeemPasskeyHandoffRequestV1) }},
	{"begin-passkey-handoff-ceremony-request-v1.json", func() interface{ Validate() error } { return new(BeginPasskeyHandoffCeremonyRequestV1) }},
	{"begin-passkey-handoff-ceremony-response-v1.json", func() interface{ Validate() error } { return new(BeginPasskeyHandoffCeremonyResponseV1) }},
	{"begin-passkey-handoff-ceremony-response-v1-reauth.json", func() interface{ Validate() error } { return new(BeginPasskeyHandoffCeremonyResponseV1) }},
	{"begin-passkey-handoff-ceremony-response-v1-no-device-name.json", func() interface{ Validate() error } { return new(BeginPasskeyHandoffCeremonyResponseV1) }},
	{"finish-passkey-handoff-ceremony-request-v1.json", func() interface{ Validate() error } { return new(FinishPasskeyHandoffCeremonyRequestV1) }},
	{"finish-passkey-handoff-ceremony-response-v1.json", func() interface{ Validate() error } { return new(FinishPasskeyHandoffCeremonyResponseV1) }},
	{"finish-passkey-handoff-ceremony-response-v1-link.json", func() interface{ Validate() error } { return new(FinishPasskeyHandoffCeremonyResponseV1) }},
	{"passkeys-removed-v1.json", func() interface{ Validate() error } { return new(PasskeysRemovedV1) }},
	{"passkeys-removed-v1-none.json", func() interface{ Validate() error } { return new(PasskeysRemovedV1) }},
	{"passkeys-removed-v1-not-self-made.json", func() interface{ Validate() error } { return new(PasskeysRemovedV1) }},
	{"revoke-all-credentials-request-v1.json", func() interface{ Validate() error } { return new(RevokeAllCredentialsRequestV1) }},
	{"revoke-all-credentials-request-v1-empty.json", func() interface{ Validate() error } { return new(RevokeAllCredentialsRequestV1) }},
	{"login-request-v1-second-factors.json", func() interface{ Validate() error } { return new(LoginRequestV1) }},
	{"login-response-v1-second-factor.json", func() interface{ Validate() error } { return new(LoginResponseV1) }},
	{"reauth-request-v1-passkey.json", func() interface{ Validate() error } { return new(ReauthRequestV1) }},
	{"reauth-request-v1-password-passkey.json", func() interface{ Validate() error } { return new(ReauthRequestV1) }},
	{"change-password-request-v1-keep-passkeys.json", func() interface{ Validate() error } { return new(ChangePasswordRequestV1) }},
	{"auth-state-v1-passkeys.json", func() interface{ Validate() error } { return new(AuthStateV1) }},
	{"join-info-v1-passkeys.json", func() interface{ Validate() error } { return new(joinInfoValidator) }},
	{"password-updated-response-v1-passkeys-removed.json", func() interface{ Validate() error } { return new(passwordUpdatedValidator) }},
	{"revoke-all-credentials-response-v1-passkeys-removed.json", func() interface{ Validate() error } { return new(revokeAllValidator) }},
	{"revoke-all-credentials-response-v1-passkeys-left.json", func() interface{ Validate() error } { return new(revokeAllValidator) }},
	{"redeem-recovery-code-request-v1-second-factors.json", func() interface{ Validate() error } { return new(recoveryCodeValidator) }},
	{"error-passkeys-unavailable.json", func() interface{ Validate() error } { return new(errorValidator) }},
	{"error-passkey-invalid.json", func() interface{ Validate() error } { return new(errorValidator) }},
	{"error-second-factor-unsupported.json", func() interface{ Validate() error } { return new(errorValidator) }},
	{"error-passkey-last-factor.json", func() interface{ Validate() error } { return new(errorValidator) }},
}

// Wrappers giving the existing types that have no Validate of their own a
// check of what this issue added to them.
type (
	joinInfoValidator        struct{ JoinInfoV1 }
	passwordUpdatedValidator struct{ PasswordUpdatedResponseV1 }
	revokeAllValidator       struct{ RevokeAllCredentialsResponseV1 }
	recoveryCodeValidator    struct{ RedeemRecoveryCodeRequestV1 }
	errorValidator           struct{ Error }
)

func (v *joinInfoValidator) UnmarshalJSON(b []byte) error {
	return strictDecode(b, &v.JoinInfoV1)
}
func (v joinInfoValidator) MarshalJSON() ([]byte, error) { return json.Marshal(v.JoinInfoV1) }
func (v joinInfoValidator) Validate() error {
	if !v.Passkeys {
		return errorString("passkeys is false")
	}
	return nil
}

func (v *passwordUpdatedValidator) UnmarshalJSON(b []byte) error {
	return strictDecode(b, &v.PasswordUpdatedResponseV1)
}
func (v passwordUpdatedValidator) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.PasswordUpdatedResponseV1)
}
func (v passwordUpdatedValidator) Validate() error {
	if v.PasskeysRemoved == nil {
		return errorString("no passkeys_removed")
	}
	return v.PasskeysRemoved.Validate()
}

func (v *revokeAllValidator) UnmarshalJSON(b []byte) error {
	return strictDecode(b, &v.RevokeAllCredentialsResponseV1)
}
func (v revokeAllValidator) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.RevokeAllCredentialsResponseV1)
}
func (v revokeAllValidator) Validate() error {
	if v.PasskeysRemoved == nil {
		return errorString("no passkeys_removed")
	}
	return v.PasskeysRemoved.Validate()
}

func (v *recoveryCodeValidator) UnmarshalJSON(b []byte) error {
	return strictDecode(b, &v.RedeemRecoveryCodeRequestV1)
}
func (v recoveryCodeValidator) MarshalJSON() ([]byte, error) {
	return json.Marshal(v.RedeemRecoveryCodeRequestV1)
}
func (v recoveryCodeValidator) Validate() error {
	if !v.ValidFactor() {
		return errorString("not a valid factor")
	}
	return nil
}

func (v *errorValidator) UnmarshalJSON(b []byte) error { return strictDecode(b, &v.Error) }
func (v errorValidator) MarshalJSON() ([]byte, error)  { return json.Marshal(v.Error) }
func (v errorValidator) Validate() error {
	switch v.Code {
	case ErrorCodePasskeysUnavailable, ErrorCodePasskeyInvalid, ErrorCodeSecondFactorUnsupported, ErrorCodePasskeyLastFactor:
		return nil
	}
	return errorString("not a passkey error code")
}

type errorString string

func (e errorString) Error() string { return string(e) }

func strictDecode(b []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// Every new fixture is its type's canonical encoding, with no unknown
// field, and validates.
func TestPasskeyGoldenFixtures(t *testing.T) {
	for _, tt := range passkeyFixtures {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, func() any { return tt.new() })
			v := tt.new()
			decodeFixture(t, tt.file, v)
			if err := v.Validate(); err != nil {
				t.Errorf("Validate = %v", err)
			}
		})
	}
}

// The fixtures of existing types that predate passkeys decode to values
// with none of the new fields, so their encoding cannot have changed.
func TestPasskeyAdditionsLeaveOldFixtures(t *testing.T) {
	var login LoginRequestV1
	decodeFixture(t, "login-request-v1.json", &login)
	var reauth ReauthRequestV1
	decodeFixture(t, "reauth-request-v1.json", &reauth)
	var change ChangePasswordRequestV1
	decodeFixture(t, "change-password-request-v1.json", &change)
	var updated PasswordUpdatedResponseV1
	decodeFixture(t, "password-updated-response-v1.json", &updated)
	var auth AuthStateV1
	decodeFixture(t, "auth-state-v1-operator.json", &auth)
	var join JoinInfoV1
	decodeFixture(t, "join-info-v1.json", &join)
	var revoke RevokeAllCredentialsResponseV1
	decodeFixture(t, "revoke-all-credentials-response-v1.json", &revoke)
	if login.SecondFactors != nil || reauth.Passkey != nil || reauth.Ceremony != "" || change.KeepPasskeys != nil ||
		updated.PasskeysRemoved != nil || auth.Passkeys != 0 || auth.Factors != nil || join.Passkeys || revoke.PasskeysRemoved != nil {
		t.Fatal("an old fixture decoded with a passkey field set")
	}
	for _, v := range []interface{ Validate() error }{login, reauth, change, auth} {
		if err := v.Validate(); err != nil {
			t.Errorf("%T: Validate = %v", v, err)
		}
	}
}

// An empty list is written as [], never null, as is a nil one.
func TestPasskeyListsNeverNull(t *testing.T) {
	tests := []struct {
		name string
		v    any
		want string
	}{
		{"nil passkeys", ListPasskeysResponseV1{}, `{"passkeys":[]}`},
		{"empty passkeys", ListPasskeysResponseV1{Passkeys: []PasskeyV1{}}, `{"passkeys":[]}`},
		{"nil removed", PasskeysRemovedV1{}, `{"removed":[]}`},
		{"nil removed, nested", RevokeAllCredentialsResponseV1{Revoked: 1, PasskeysRemoved: &PasskeysRemovedV1{}}, `{"revoked":1,"passkeys_removed":{"removed":[]}}`},
		{"nil transports", PasskeyV1{ID: 1}, `"transports":[]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := json.Marshal(tt.v)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), tt.want) {
				t.Errorf("got %s, want it to contain %s", b, tt.want)
			}
		})
	}
}

func wantErr(t *testing.T, err error, want string) {
	t.Helper()
	switch {
	case want == "" && err != nil:
		t.Errorf("Validate = %v, want nil", err)
	case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
		t.Errorf("Validate = %v, want an error containing %q", err, want)
	}
}

func fixtureOf[T any](t *testing.T, file string) T {
	t.Helper()
	var v T
	decodeFixture(t, file, &v)
	return v
}

func b64n(n int) string { return base64.RawURLEncoding.EncodeToString(make([]byte, n)) }

// The base64url check: canonical unpadded base64url only, of the stated
// size. The error never echoes the value.
func TestValidateBase64URL(t *testing.T) {
	sixteen := b64n(16) // 22 characters, the last carrying 4 zero bits
	tests := []struct {
		name, in, want string
	}{
		{"exact", sixteen, ""},
		{"empty", "", "is required"},
		{"padded", base64.URLEncoding.EncodeToString(make([]byte, 14)), "unpadded base64url"},
		{"padded to a longer length", base64.URLEncoding.EncodeToString(make([]byte, 16)), "too long"},
		{"standard alphabet plus", "+" + sixteen[1:], "unpadded base64url"},
		{"standard alphabet slash", "/" + sixteen[1:], "unpadded base64url"},
		{"a line break", sixteen[:10] + "\n" + sixteen[11:], "unpadded base64url"},
		{"a space", sixteen[:10] + " " + sixteen[11:], "unpadded base64url"},
		{"non-zero trailing bits", sixteen[:21] + "B", "unpadded base64url"},
		{"impossible length", sixteen[:21], "unpadded base64url"},
		{"too short", b64n(15), "must be 16 bytes"},
		{"too long", b64n(17), "too long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidatePasskeyCeremony(tt.in)
			wantErr(t, err, tt.want)
			if err != nil && tt.in != "" && strings.Contains(err.Error(), tt.in) {
				t.Errorf("the error echoes the value: %v", err)
			}
		})
	}
}

func TestPasskeyV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyV1](t, "passkey-v1.json")
	setup := fixtureOf[PasskeyV1](t, "passkey-v1-setup.json")
	self, zero := base.ID, int64(0)
	tests := []struct {
		name   string
		mutate func(*PasskeyV1)
		want   string
	}{
		{"fixture", func(*PasskeyV1) {}, ""},
		{"no last_used_at", func(p *PasskeyV1) { p.LastUsedAt = nil }, ""},
		{"empty added_from", func(p *PasskeyV1) { p.AddedFrom = "" }, ""},
		{"unknown transport kept", func(p *PasskeyV1) { p.Transports = []string{"smart-card", "x-future"} }, ""},
		{"zero id", func(p *PasskeyV1) { p.ID = 0 }, "id must be positive"},
		{"empty label", func(p *PasskeyV1) { p.Label = " " }, "label is required"},
		{"label too long", func(p *PasskeyV1) { p.Label = strings.Repeat("a", MaxPasskeyLabelLength+1) }, "at most 100 characters"},
		{"label with a control", func(p *PasskeyV1) { p.Label = "a\u0007b" }, "control characters"},
		{"no created_at", func(p *PasskeyV1) { p.CreatedAt = Timestamp{} }, "created_at is required"},
		{"added_from too long", func(p *PasskeyV1) { p.AddedFrom = strings.Repeat("a", MaxCredentialLabelLength+1) }, "added_from"},
		{"unknown registered_with", func(p *PasskeyV1) { p.RegisteredWith = "magic" }, "registered_with must be one of"},
		{"registered_by zero", func(p *PasskeyV1) { p.RegisteredBy = &zero }, "registered_by must be positive"},
		{"its own parent", func(p *PasskeyV1) { p.RegisteredBy = &self }, "not its own parent"},
		{"passkey proof without parent", func(p *PasskeyV1) {
			p.RegisteredWith, p.RegisteredBy = PasskeyRegisteredWithPasskey, nil
		}, "names it in registered_by"},
		{"backed up, not eligible", func(p *PasskeyV1) { p.BackupEligible = false }, "backup eligible"},
		{"too many transports", func(p *PasskeyV1) { p.Transports = make([]string, MaxPasskeyTransports+1) }, "at most 8"},
		{"empty transport", func(p *PasskeyV1) { p.Transports = []string{""} }, "malformed entry"},
		{"upper-case transport", func(p *PasskeyV1) { p.Transports = []string{"USB"} }, "malformed entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := base
			p.Transports = append([]string(nil), base.Transports...)
			tt.mutate(&p)
			wantErr(t, p.Validate(), tt.want)
		})
	}
	t.Run("setup root with a parent", func(t *testing.T) {
		p := setup
		parent := int64(1)
		p.RegisteredBy = &parent
		wantErr(t, p.Validate(), "registered at setup has no parent")
	})
}

func TestListPasskeysResponseV1Validate(t *testing.T) {
	list := fixtureOf[ListPasskeysResponseV1](t, "list-passkeys-response-v1.json")
	wantErr(t, list.Validate(), "")
	wantErr(t, ListPasskeysResponseV1{}.Validate(), "")
	wantErr(t, ListPasskeysResponseV1{Passkeys: []PasskeyV1{}}.Validate(), "")
	dup := ListPasskeysResponseV1{Passkeys: []PasskeyV1{list.Passkeys[0], list.Passkeys[0]}}
	wantErr(t, dup.Validate(), "listed twice")
	bad := ListPasskeysResponseV1{Passkeys: []PasskeyV1{{}}}
	wantErr(t, bad.Validate(), "passkeys[0]")
}

func TestRenamePasskeyRequestV1Validate(t *testing.T) {
	tests := []struct{ label, want string }{
		{"Phone", ""},
		{"Zoë's YubiKey 5C", ""},
		{"", "label is required"},
		{"  ", "label is required"},
		{" Phone", "whitespace"},
		{strings.Repeat("é", MaxPasskeyLabelLength), ""},
		{strings.Repeat("é", MaxPasskeyLabelLength+1), "at most 100"},
		{"a\u200bb", "invisible"},
	}
	for _, tt := range tests {
		t.Run(tt.label, func(t *testing.T) {
			wantErr(t, RenamePasskeyRequestV1{Label: tt.label}.Validate(), tt.want)
		})
	}
}

func TestPasskeyCreationOptionsV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyCreationOptionsV1](t, "passkey-creation-options-v1.json")
	tests := []struct {
		name   string
		mutate func(*PasskeyCreationOptionsV1)
		want   string
	}{
		{"fixture", func(*PasskeyCreationOptionsV1) {}, ""},
		{"no timeout, exclusions or hints", func(o *PasskeyCreationOptionsV1) {
			o.Timeout, o.ExcludeCredentials, o.Hints = 0, nil, nil
		}, ""},
		{"empty selection", func(o *PasskeyCreationOptionsV1) { o.AuthenticatorSelection = PasskeyAuthenticatorSelectionV1{} }, ""},
		{"localhost", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "localhost" }, ""},
		{"attestation direct", func(o *PasskeyCreationOptionsV1) { o.Attestation = "direct" }, `attestation must be "none"`},
		{"attestation empty", func(o *PasskeyCreationOptionsV1) { o.Attestation = "" }, `attestation must be "none"`},
		{"no rp id", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "" }, "rp.id"},
		{"rp id with a port", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "chat.example.com:443" }, "rp.id"},
		{"rp id with a scheme", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "https://chat.example.com" }, "rp.id"},
		{"rp id upper case", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "Chat.example.com" }, "rp.id"},
		{"rp id trailing dot", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "chat.example.com." }, "rp.id"},
		{"rp id empty label", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "chat..example.com" }, "rp.id"},
		{"rp id leading hyphen", func(o *PasskeyCreationOptionsV1) { o.RP.ID = "-chat.example.com" }, "rp.id"},
		{"no rp name", func(o *PasskeyCreationOptionsV1) { o.RP.Name = "" }, "rp.name is required"},
		{"user id padded", func(o *PasskeyCreationOptionsV1) { o.User.ID = base64.URLEncoding.EncodeToString(make([]byte, 32)) }, "user.id"},
		{"user id too long", func(o *PasskeyCreationOptionsV1) { o.User.ID = b64n(MaxPasskeyUserHandleBytes + 1) }, "user.id"},
		{"no user name", func(o *PasskeyCreationOptionsV1) { o.User.Name = "" }, "user.name is required"},
		{"empty display name", func(o *PasskeyCreationOptionsV1) { o.User.DisplayName = "" }, ""},
		{"display name too long", func(o *PasskeyCreationOptionsV1) {
			o.User.DisplayName = strings.Repeat("a", MaxPasskeyRPNameBytes+1)
		}, "user.displayName"},
		{"short challenge", func(o *PasskeyCreationOptionsV1) { o.Challenge = b64n(16) }, "challenge must be 32 bytes"},
		{"padded challenge", func(o *PasskeyCreationOptionsV1) { o.Challenge = base64.URLEncoding.EncodeToString(make([]byte, 29)) }, "challenge must be unpadded"},
		{"standard-base64 challenge", func(o *PasskeyCreationOptionsV1) {
			o.Challenge = strings.Repeat("/", 42) + "w"
		}, "challenge must be unpadded"},
		{"no algorithms", func(o *PasskeyCreationOptionsV1) { o.PubKeyCredParams = nil }, "at least one"},
		{"unsupported algorithm", func(o *PasskeyCreationOptionsV1) {
			o.PubKeyCredParams = []PasskeyCredentialParameterV1{{Type: PasskeyCredentialTypePublicKey, Alg: -35}}
		}, "alg must be one of"},
		{"algorithm twice", func(o *PasskeyCreationOptionsV1) {
			o.PubKeyCredParams = append(o.PubKeyCredParams, o.PubKeyCredParams[0])
		}, "offered twice"},
		{"parameter type", func(o *PasskeyCreationOptionsV1) {
			o.PubKeyCredParams = []PasskeyCredentialParameterV1{{Type: "password", Alg: -7}}
		}, `type must be "public-key"`},
		{"negative timeout", func(o *PasskeyCreationOptionsV1) { o.Timeout = -1 }, "timeout"},
		{"timeout too long", func(o *PasskeyCreationOptionsV1) { o.Timeout = MaxPasskeyTimeoutMillis + 1 }, "timeout"},
		{"exclusion padded", func(o *PasskeyCreationOptionsV1) {
			o.ExcludeCredentials = []PasskeyCredentialDescriptorV1{{Type: PasskeyCredentialTypePublicKey, ID: "AAAA=="}}
		}, "credential id must be unpadded"},
		{"exclusion twice", func(o *PasskeyCreationOptionsV1) {
			o.ExcludeCredentials = append(o.ExcludeCredentials, o.ExcludeCredentials[0])
		}, "listed twice"},
		{"too many exclusions", func(o *PasskeyCreationOptionsV1) {
			o.ExcludeCredentials = make([]PasskeyCredentialDescriptorV1, MaxPasskeyCredentials+1)
		}, "at most 64"},
		{"exclusion id too long", func(o *PasskeyCreationOptionsV1) {
			o.ExcludeCredentials = []PasskeyCredentialDescriptorV1{{Type: PasskeyCredentialTypePublicKey, ID: b64n(MaxPasskeyCredentialIDBytes + 1)}}
		}, "credential id is too long"},
		{"unknown resident key", func(o *PasskeyCreationOptionsV1) { o.AuthenticatorSelection.ResidentKey = "always" }, "residentKey"},
		{"require without required", func(o *PasskeyCreationOptionsV1) {
			o.AuthenticatorSelection.ResidentKey = PasskeyResidentKeyPreferred
		}, "requireResidentKey"},
		{"unknown attachment", func(o *PasskeyCreationOptionsV1) { o.AuthenticatorSelection.AuthenticatorAttachment = "phone" }, "authenticatorAttachment"},
		{"unknown user verification", func(o *PasskeyCreationOptionsV1) { o.AuthenticatorSelection.UserVerification = "maybe" }, "userVerification"},
		{"unknown hint", func(o *PasskeyCreationOptionsV1) { o.Hints = []PasskeyHint{"phone"} }, "hints"},
		{"hint twice", func(o *PasskeyCreationOptionsV1) { o.Hints = []PasskeyHint{PasskeyHintHybrid, PasskeyHintHybrid} }, "listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := base
			o.PubKeyCredParams = append([]PasskeyCredentialParameterV1(nil), base.PubKeyCredParams...)
			o.ExcludeCredentials = append([]PasskeyCredentialDescriptorV1(nil), base.ExcludeCredentials...)
			tt.mutate(&o)
			wantErr(t, o.Validate(), tt.want)
		})
	}
}

func TestPasskeyRequestOptionsV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyRequestOptionsV1](t, "passkey-request-options-v1.json")
	tests := []struct {
		name   string
		mutate func(*PasskeyRequestOptionsV1)
		want   string
	}{
		{"fixture", func(*PasskeyRequestOptionsV1) {}, ""},
		{"no allowCredentials", func(o *PasskeyRequestOptionsV1) { o.AllowCredentials = nil }, ""},
		{"no rpId", func(o *PasskeyRequestOptionsV1) { o.RPID = "" }, "rpId"},
		{"rpId an IP with a port", func(o *PasskeyRequestOptionsV1) { o.RPID = "127.0.0.1:8080" }, "rpId"},
		{"no user verification", func(o *PasskeyRequestOptionsV1) { o.UserVerification = "" }, "userVerification"},
		{"padded challenge", func(o *PasskeyRequestOptionsV1) { o.Challenge += "=" }, "challenge is too long"},
		{"challenge with padding inside the length", func(o *PasskeyRequestOptionsV1) {
			o.Challenge = base64.URLEncoding.EncodeToString(make([]byte, 29))
		}, "challenge must be unpadded"},
		{"allowed id padded", func(o *PasskeyRequestOptionsV1) { o.AllowCredentials[0].ID += "=" }, "unpadded"},
		{"allowed type", func(o *PasskeyRequestOptionsV1) { o.AllowCredentials[0].Type = "" }, `type must be "public-key"`},
		{"too many allowed", func(o *PasskeyRequestOptionsV1) {
			o.AllowCredentials = make([]PasskeyCredentialDescriptorV1, MaxPasskeyCredentials+1)
		}, "at most 64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := base
			o.AllowCredentials = append([]PasskeyCredentialDescriptorV1(nil), base.AllowCredentials...)
			tt.mutate(&o)
			wantErr(t, o.Validate(), tt.want)
		})
	}
}

func TestPasskeyRegistrationV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyRegistrationV1](t, "passkey-registration-v1.json")
	tests := []struct {
		name   string
		mutate func(*PasskeyRegistrationV1)
		want   string
	}{
		{"fixture", func(*PasskeyRegistrationV1) {}, ""},
		{"no extension results", func(c *PasskeyRegistrationV1) { c.ClientExtensionResults = nil }, ""},
		{"toJSON extras", func(c *PasskeyRegistrationV1) {
			c.Response.AuthenticatorData = b64n(MinPasskeyAuthenticatorDataBytes)
			c.Response.PublicKey = b64n(91)
			c.Response.PublicKeyAlgorithm = PasskeyAlgES256
		}, ""},
		{"unknown attachment kept", func(c *PasskeyRegistrationV1) { c.AuthenticatorAttachment = "x-future" }, ""},
		{"id differs from rawId", func(c *PasskeyRegistrationV1) { c.ID = b64n(32) }, "id must equal its rawId"},
		{"rawId padded", func(c *PasskeyRegistrationV1) { c.RawID += "="; c.ID = c.RawID }, "rawId"},
		{"rawId standard alphabet", func(c *PasskeyRegistrationV1) {
			c.RawID = strings.NewReplacer("-", "+", "_", "/").Replace(c.RawID) + "+"
			c.ID = c.RawID
		}, "rawId must be unpadded"},
		{"rawId too long", func(c *PasskeyRegistrationV1) { c.RawID = b64n(MaxPasskeyCredentialIDBytes + 1); c.ID = c.RawID }, "rawId is too long"},
		{"no rawId", func(c *PasskeyRegistrationV1) { c.RawID, c.ID = "", "" }, "rawId is required"},
		{"wrong type", func(c *PasskeyRegistrationV1) { c.Type = "password" }, `type must be "public-key"`},
		{"no clientDataJSON", func(c *PasskeyRegistrationV1) { c.Response.ClientDataJSON = "" }, "clientDataJSON is required"},
		{"padded attestationObject", func(c *PasskeyRegistrationV1) { c.Response.AttestationObject += "==" }, "attestationObject"},
		{"attestationObject too long", func(c *PasskeyRegistrationV1) {
			c.Response.AttestationObject = b64n(MaxPasskeyInputBytes + 1)
		}, "attestationObject is too long"},
		{"short authenticatorData", func(c *PasskeyRegistrationV1) { c.Response.AuthenticatorData = b64n(36) }, "authenticatorData must be 37"},
		{"malformed transport", func(c *PasskeyRegistrationV1) { c.Response.Transports = []string{"usb c"} }, "transports"},
		{"malformed attachment", func(c *PasskeyRegistrationV1) { c.AuthenticatorAttachment = "Platform" }, "authenticatorAttachment"},
		{"extension results an array", func(c *PasskeyRegistrationV1) { c.ClientExtensionResults = json.RawMessage(`[]`) }, "JSON object"},
		{"extension results null", func(c *PasskeyRegistrationV1) { c.ClientExtensionResults = json.RawMessage(`null`) }, "JSON object"},
		{"extension results too long", func(c *PasskeyRegistrationV1) {
			c.ClientExtensionResults = json.RawMessage(`{"a":"` + strings.Repeat("x", MaxPasskeyExtensionResultsBytes) + `"}`)
		}, "too long"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base
			tt.mutate(&c)
			wantErr(t, c.Validate(), tt.want)
		})
	}
}

func TestPasskeyAssertionV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyAssertionV1](t, "passkey-assertion-v1.json")
	tests := []struct {
		name   string
		mutate func(*PasskeyAssertionV1)
		want   string
	}{
		{"fixture", func(*PasskeyAssertionV1) {}, ""},
		{"no userHandle", func(c *PasskeyAssertionV1) { c.Response.UserHandle = "" }, ""},
		{"padded userHandle", func(c *PasskeyAssertionV1) { c.Response.UserHandle += "=" }, "userHandle"},
		{"userHandle too long", func(c *PasskeyAssertionV1) { c.Response.UserHandle = b64n(MaxPasskeyUserHandleBytes + 1) }, "userHandle is too long"},
		{"no signature", func(c *PasskeyAssertionV1) { c.Response.Signature = "" }, "signature is required"},
		{"padded signature", func(c *PasskeyAssertionV1) { c.Response.Signature += "=" }, "signature"},
		{"no authenticatorData", func(c *PasskeyAssertionV1) { c.Response.AuthenticatorData = "" }, "authenticatorData is required"},
		{"short authenticatorData", func(c *PasskeyAssertionV1) { c.Response.AuthenticatorData = b64n(36) }, "authenticatorData must be 37"},
		{"id differs", func(c *PasskeyAssertionV1) { c.ID = b64n(32) }, "id must equal its rawId"},
		{"wrong type", func(c *PasskeyAssertionV1) { c.Type = "" }, `type must be "public-key"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := base
			tt.mutate(&c)
			wantErr(t, c.Validate(), tt.want)
		})
	}
}

func TestBeginPasskeyResponseV1Validate(t *testing.T) {
	reg := fixtureOf[BeginPasskeyResponseV1](t, "begin-passkey-response-v1-registration.json")
	get := fixtureOf[BeginPasskeyResponseV1](t, "begin-passkey-response-v1-assertion.json")
	both := reg
	both.RequestOptions = get.RequestOptions
	neither := reg
	neither.CreationOptions = nil
	badCeremony := get
	badCeremony.Ceremony = b64n(32)
	badOptions := get
	opts := *get.RequestOptions
	opts.RPID = ""
	badOptions.RequestOptions = &opts
	tests := []struct {
		name string
		r    BeginPasskeyResponseV1
		want string
	}{
		{"registration", reg, ""},
		{"assertion", get, ""},
		{"both", both, "exactly one"},
		{"neither", neither, "exactly one"},
		{"long ceremony", badCeremony, "ceremony is too long"},
		{"invalid options", badOptions, "rpId"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.r.Validate(), tt.want) })
	}
}

func TestPasskeyRequestsValidate(t *testing.T) {
	finish := fixtureOf[FinishPasskeyRegistrationRequestV1](t, "finish-passkey-registration-request-v1.json")
	login := fixtureOf[PasskeyLoginRequestV1](t, "passkey-login-request-v1-kept.json")
	second := fixtureOf[PasskeySecondFactorRequestV1](t, "passkey-second-factor-request-v1.json")
	reset := fixtureOf[FinishRecoveryCodeResetRequestV1](t, "finish-recovery-code-reset-request-v1.json")
	upAssertion := fixtureOf[PasskeyAssertionV1](t, "passkey-assertion-v1-no-user-handle.json")
	tests := []struct {
		name string
		v    func() interface{ Validate() error }
		want string
	}{
		{"finish registration", func() interface{ Validate() error } { return finish }, ""},
		{"finish registration without a label", func() interface{ Validate() error } { r := finish; r.Label = ""; return r }, "label is required"},
		{"finish registration with a padded ceremony", func() interface{ Validate() error } { r := finish; r.Ceremony += "="; return r }, "ceremony"},
		{"finish registration with a bad credential", func() interface{ Validate() error } {
			r := finish
			r.Credential.Type = ""
			return r
		}, "public-key"},
		{"passwordless", func() interface{ Validate() error } { return login }, ""},
		{"passwordless without userHandle", func() interface{ Validate() error } {
			r := login
			r.Credential = upAssertion
			return r
		}, "carries userHandle"},
		{"passwordless kept with a bad device name", func() interface{ Validate() error } {
			r := login
			r.DeviceName = "a\u0000b"
			return r
		}, "device name"},
		{"passwordless without a ceremony", func() interface{ Validate() error } { r := login; r.Ceremony = ""; return r }, "ceremony is required"},
		{"second factor", func() interface{ Validate() error } { return second }, ""},
		{"second factor with a malformed challenge", func() interface{ Validate() error } {
			r := second
			r.Challenge = "conch_chal_x"
			return r
		}, "malformed login challenge"},
		{"recovery reset", func() interface{ Validate() error } { return reset }, ""},
		{"recovery reset without a ceremony", func() interface{ Validate() error } { r := reset; r.Ceremony = ""; return r }, "ceremony is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.v().Validate(), tt.want) })
	}
}

func TestPasskeyHandoffRequestV1Validate(t *testing.T) {
	base := fixtureOf[PasskeyHandoffRequestV1](t, "passkey-handoff-request-v1.json")
	tests := []struct {
		name   string
		mutate func(*PasskeyHandoffRequestV1)
		want   string
	}{
		{"loopback sign-in", func(*PasskeyHandoffRequestV1) {}, ""},
		{"port 1024", func(r *PasskeyHandoffRequestV1) { r.Port = 1024 }, ""},
		{"port 65535", func(r *PasskeyHandoffRequestV1) { r.Port = 65535 }, ""},
		{"port 1023", func(r *PasskeyHandoffRequestV1) { r.Port = 1023 }, "from 1024 to 65535"},
		{"port 65536", func(r *PasskeyHandoffRequestV1) { r.Port = 65536 }, "from 1024 to 65535"},
		{"port 0 on loopback", func(r *PasskeyHandoffRequestV1) { r.Port = 0 }, "from 1024 to 65535"},
		{"link", func(r *PasskeyHandoffRequestV1) { r.Return, r.Port = PasskeyHandoffReturnLink, 0 }, ""},
		{"link with a port", func(r *PasskeyHandoffRequestV1) { r.Return = PasskeyHandoffReturnLink }, "carries no port"},
		{"unknown return", func(r *PasskeyHandoffRequestV1) { r.Return = "typed" }, "return must be one of"},
		{"no return", func(r *PasskeyHandoffRequestV1) { r.Return = "" }, "return must be one of"},
		{"plain method", func(r *PasskeyHandoffRequestV1) { r.CodeChallengeMethod = "plain" }, `must be "S256"`},
		{"lower-case method", func(r *PasskeyHandoffRequestV1) { r.CodeChallengeMethod = "s256" }, `must be "S256"`},
		{"no method", func(r *PasskeyHandoffRequestV1) { r.CodeChallengeMethod = "" }, `must be "S256"`},
		{"a plain challenge (the verifier's text)", func(r *PasskeyHandoffRequestV1) {
			r.CodeChallenge = base64.RawURLEncoding.EncodeToString(make([]byte, 43))
		}, "code_challenge"},
		{"padded challenge", func(r *PasskeyHandoffRequestV1) { r.CodeChallenge += "=" }, "code_challenge"},
		{"short challenge", func(r *PasskeyHandoffRequestV1) { r.CodeChallenge = b64n(16) }, "code_challenge must be 32 bytes"},
		{"reauth", func(r *PasskeyHandoffRequestV1) { r.Purpose, r.Keep = PasskeyHandoffReauth, false }, ""},
		{"reauth keeping", func(r *PasskeyHandoffRequestV1) { r.Purpose = PasskeyHandoffReauth }, "keeps nothing"},
		{"unknown purpose", func(r *PasskeyHandoffRequestV1) { r.Purpose = "second_factor" }, "purpose must be one of"},
		{"bad device name", func(r *PasskeyHandoffRequestV1) { r.DeviceName = "a\u202eb" }, "device name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			tt.mutate(&r)
			wantErr(t, r.Validate(), tt.want)
		})
	}
}

func TestPasskeyHandoffShapesValidate(t *testing.T) {
	h := fixtureOf[PasskeyHandoffV1](t, "passkey-handoff-v1.json")
	redeem := fixtureOf[RedeemPasskeyHandoffRequestV1](t, "redeem-passkey-handoff-request-v1.json")
	tests := []struct {
		name string
		v    interface{ Validate() error }
		want string
	}{
		{"handoff", h, ""},
		{"handoff without expiry", PasskeyHandoffV1{Handoff: h.Handoff}, "expires_at"},
		{"handoff id too short", PasskeyHandoffV1{Handoff: b64n(8), ExpiresAt: h.ExpiresAt}, "handoff must be 16 bytes"},
		{"handoff id padded", PasskeyHandoffV1{Handoff: h.Handoff + "==", ExpiresAt: h.ExpiresAt}, "handoff"},
		{"redeem", redeem, ""},
		{"redeem with a padded code", RedeemPasskeyHandoffRequestV1{ReturnCode: redeem.ReturnCode + "==", CodeVerifier: redeem.CodeVerifier}, "return_code"},
		{"redeem with a short verifier", RedeemPasskeyHandoffRequestV1{ReturnCode: redeem.ReturnCode, CodeVerifier: b64n(16)}, "code_verifier must be 32 bytes"},
		{"redeem with an RFC 7636 verifier outside base64url", RedeemPasskeyHandoffRequestV1{
			ReturnCode: redeem.ReturnCode, CodeVerifier: strings.Repeat("~", 43),
		}, "code_verifier must be unpadded"},
		{"redeem without a code", RedeemPasskeyHandoffRequestV1{CodeVerifier: redeem.CodeVerifier}, "return_code is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.v.Validate(), tt.want) })
	}
}

func TestPasskeysRemovedV1Validate(t *testing.T) {
	tests := []struct {
		name string
		v    interface{ Validate() error }
		want string
	}{
		{"removed", PasskeysRemovedV1{Removed: []int64{7, 9}}, ""},
		{"none", PasskeysRemovedV1{}, ""},
		{"left", PasskeysRemovedV1{PasskeysLeft: PasskeysLeftNotSelfMade}, ""},
		{"left beside removals", PasskeysRemovedV1{Removed: []int64{7}, PasskeysLeft: PasskeysLeftNotSelfMade}, "only when no passkey was removed"},
		{"unknown reason", PasskeysRemovedV1{PasskeysLeft: "because"}, "passkeys_left must be absent or one of"},
		{"zero id", PasskeysRemovedV1{Removed: []int64{0}}, "positive"},
		{"repeated id", PasskeysRemovedV1{Removed: []int64{7, 7}}, "twice"},
		{"keep", RevokeAllCredentialsRequestV1{KeepPasskeys: []int64{3}}, ""},
		{"keep nothing", RevokeAllCredentialsRequestV1{}, ""},
		{"keep a negative id", RevokeAllCredentialsRequestV1{KeepPasskeys: []int64{-1}}, "positive"},
		{"keep too many", RevokeAllCredentialsRequestV1{KeepPasskeys: make([]int64, MaxKeepPasskeys+1)}, "at most 256"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.v.Validate(), tt.want) })
	}
}

// The additions to existing types: each accepted when well-formed and
// absent, refused when malformed.
func TestPasskeyAdditionsValidate(t *testing.T) {
	login := fixtureOf[LoginRequestV1](t, "login-request-v1-second-factors.json")
	change := fixtureOf[ChangePasswordRequestV1](t, "change-password-request-v1-keep-passkeys.json")
	reauthPK := fixtureOf[ReauthRequestV1](t, "reauth-request-v1-passkey.json")
	reauthBoth := fixtureOf[ReauthRequestV1](t, "reauth-request-v1-password-passkey.json")
	state := fixtureOf[AuthStateV1](t, "auth-state-v1-passkeys.json")
	tests := []struct {
		name string
		v    func() interface{ Validate() error }
		want string
	}{
		{"second factors", func() interface{ Validate() error } { return login }, ""},
		{"an unknown second factor passed over", func() interface{ Validate() error } {
			r := login
			r.SecondFactors = []SecondFactor{"totp", "passkey", "smart_card"}
			return r
		}, ""},
		{"a malformed second factor", func() interface{ Validate() error } {
			r := login
			r.SecondFactors = []SecondFactor{"Pass Key"}
			return r
		}, "malformed entry"},
		{"an empty second factor", func() interface{ Validate() error } {
			r := login
			r.SecondFactors = []SecondFactor{""}
			return r
		}, "malformed entry"},
		{"too many second factors", func() interface{ Validate() error } {
			r := login
			r.SecondFactors = make([]SecondFactor, MaxSecondFactors+1)
			return r
		}, "at most 8"},
		{"keep passkeys", func() interface{ Validate() error } { return change }, ""},
		{"keep a passkey twice", func() interface{ Validate() error } {
			r := change
			r.KeepPasskeys = []int64{3, 3}
			return r
		}, "twice"},
		{"keep a zero id", func() interface{ Validate() error } {
			r := change
			r.KeepPasskeys = []int64{0}
			return r
		}, "positive"},
		{"reauth by passkey alone", func() interface{ Validate() error } { return reauthPK }, ""},
		{"reauth by password and passkey", func() interface{ Validate() error } { return reauthBoth }, ""},
		{"reauth by passkey and code", func() interface{ Validate() error } {
			r := reauthBoth
			r.Code = "123456"
			return r
		}, "not both"},
		{"reauth passkey without a ceremony", func() interface{ Validate() error } {
			r := reauthPK
			r.Ceremony = ""
			return r
		}, "ceremony is required"},
		{"reauth ceremony without a passkey", func() interface{ Validate() error } {
			return ReauthRequestV1{Password: "pw", Ceremony: reauthPK.Ceremony}
		}, "only with a passkey"},
		{"reauth with nothing", func() interface{ Validate() error } { return ReauthRequestV1{} }, "password is required"},
		{"reauth passkey malformed", func() interface{ Validate() error } {
			r := reauthPK
			pk := *r.Passkey
			pk.Response.Signature = ""
			r.Passkey = &pk
			return r
		}, "signature is required"},
		{"auth state with passkeys", func() interface{ Validate() error } { return state }, ""},
		{"auth state with a negative count", func() interface{ Validate() error } {
			s := state
			s.Passkeys = -1
			return s
		}, "negative"},
		{"auth state with an unknown factor", func() interface{ Validate() error } {
			s := state
			s.Factors = []AuthFactor{"sms"}
			return s
		}, "factors must be of"},
		{"auth state with a factor twice", func() interface{ Validate() error } {
			s := state
			s.Factors = []AuthFactor{AuthFactorPassword, AuthFactorPassword}
			return s
		}, "twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.v().Validate(), tt.want) })
	}
	t.Run("recovery code second factors", func(t *testing.T) {
		r := fixtureOf[RedeemRecoveryCodeRequestV1](t, "redeem-recovery-code-request-v1-second-factors.json")
		if !r.ValidFactor() {
			t.Fatal("the fixture is not a valid factor")
		}
		r.SecondFactors = []SecondFactor{"NOT OK"}
		if r.ValidFactor() {
			t.Error("a malformed second_factors list is a valid factor")
		}
	})
}

func TestLoginResponseV1SecondFactorValidate(t *testing.T) {
	base := fixtureOf[LoginResponseV1](t, "login-response-v1-second-factor.json")
	totp := fixtureOf[LoginResponseV1](t, "login-response-v1-totp.json")
	signedIn := fixtureOf[LoginResponseV1](t, "login-response-v1.json")
	tests := []struct {
		name   string
		mutate func(*LoginResponseV1)
		want   string
	}{
		{"fixture", func(*LoginResponseV1) {}, ""},
		{"passkey only", func(r *LoginResponseV1) { r.Factors = []SecondFactor{SecondFactorPasskey} }, ""},
		{"totp only", func(r *LoginResponseV1) { r.Factors = []SecondFactor{SecondFactorTOTP} }, "lists passkey in factors"},
		{"no factors", func(r *LoginResponseV1) { r.Factors = nil }, "lists passkey in factors"},
		{"unknown factor", func(r *LoginResponseV1) { r.Factors = append(r.Factors, "sms") }, "factors must be of"},
		{"a factor twice", func(r *LoginResponseV1) { r.Factors = append(r.Factors, SecondFactorTOTP) }, "twice"},
		{"no options", func(r *LoginResponseV1) { r.PasskeyOptions = nil }, "carries passkey_options"},
		{"options with no allowCredentials", func(r *LoginResponseV1) {
			o := *r.PasskeyOptions
			o.AllowCredentials = nil
			r.PasskeyOptions = &o
		}, "allowCredentials"},
		{"invalid options", func(r *LoginResponseV1) {
			o := *r.PasskeyOptions
			o.Challenge = ""
			r.PasskeyOptions = &o
		}, "challenge is required"},
		{"no challenge", func(r *LoginResponseV1) { r.Challenge = "" }, "carries challenge"},
		{"no expiry", func(r *LoginResponseV1) { r.ChallengeExpiresAt = nil }, "carries challenge"},
		{"a token", func(r *LoginResponseV1) { r.Token = "t" }, "no principal, credential or token"},
		{"totp with factors", func(r *LoginResponseV1) {
			factors := r.Factors
			*r = totp
			r.Factors = factors
		}, "a totp login response carries no factors"},
		{"signed in with options", func(r *LoginResponseV1) {
			opts := r.PasskeyOptions
			*r = signedIn
			r.PasskeyOptions = opts
		}, "a signed_in login response carries no factors"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			r.Factors = append([]SecondFactor(nil), base.Factors...)
			tt.mutate(&r)
			wantErr(t, r.Validate(), tt.want)
		})
	}
}

func TestPasskeyConstants(t *testing.T) {
	if ErrorCodePasskeysUnavailable != "passkeys_unavailable" || ErrorCodePasskeyInvalid != "passkey_invalid" ||
		ErrorCodeSecondFactorUnsupported != "second_factor_unsupported" || ErrorCodePasskeyLastFactor != "passkey_last_factor" {
		t.Error("a passkey error code changed")
	}
	if LoginNextSecondFactor != "second_factor" || !LoginNextSecondFactor.Valid() {
		t.Error("LoginNextSecondFactor changed")
	}
	if got := base64.RawURLEncoding.EncodedLen(PasskeyCeremonyIDBytes); got != 22 {
		t.Errorf("a ceremony id is %d characters, want 22", got)
	}
	if PasskeyCodeChallengeMethodS256 != "S256" || MinPasskeyLoopbackPort != 1024 || MaxPasskeyLoopbackPort != 65535 {
		t.Error("a hand-off bound changed")
	}
	if PasskeyHandoffIDBytes*8 < 128 || PasskeyReturnCodeBytes*8 < 128 {
		t.Error("a hand-off secret is under 128 bits (design §5.3)")
	}
}

// Like the other authentication shapes, the passkey shapes carry no secret
// except where documented: the hand-off's return code and verifier, which
// the redeem presents, and the pending-login challenge the second-factor
// step presents. A WebAuthn challenge is not a secret (it is in the
// options any begin returns) and its key is not one of secretKeys.
func TestPasskeyShapesCarryNoSecret(t *testing.T) {
	for _, v := range []any{
		PasskeyV1{}, ListPasskeysResponseV1{}, RenamePasskeyRequestV1{}, PasskeyRelyingPartyV1{}, PasskeyUserV1{},
		PasskeyCredentialParameterV1{}, PasskeyCredentialDescriptorV1{}, PasskeyAuthenticatorSelectionV1{},
		PasskeyAttestationResponseV1{}, PasskeyRegistrationV1{}, PasskeyAssertionResponseV1{}, PasskeyAssertionV1{},
		BeginPasskeyResponseV1{}, FinishPasskeyRegistrationRequestV1{}, PasskeyLoginRequestV1{},
		FinishRecoveryCodeResetRequestV1{}, PasskeyHandoffV1{}, PasskeysRemovedV1{}, RevokeAllCredentialsRequestV1{},
		RevokeAllCredentialsResponseV1{},
	} {
		assertNoSecretKeys(t, v)
	}
	// The options carry the WebAuthn challenge under the key "challenge".
	assertNoSecretKeys(t, PasskeyCreationOptionsV1{}, "challenge")
	assertNoSecretKeys(t, PasskeyRequestOptionsV1{}, "challenge")
	assertNoSecretKeys(t, PasskeySecondFactorRequestV1{}, "challenge")
	assertNoSecretKeys(t, PasskeyHandoffRequestV1{})
	assertNoSecretKeys(t, RedeemPasskeyHandoffRequestV1{})
}

func TestBeginPasskeyHandoffCeremonyResponseV1Validate(t *testing.T) {
	signIn := fixtureOf[BeginPasskeyHandoffCeremonyResponseV1](t, "begin-passkey-handoff-ceremony-response-v1.json")
	reauth := fixtureOf[BeginPasskeyHandoffCeremonyResponseV1](t, "begin-passkey-handoff-ceremony-response-v1-reauth.json")
	tests := []struct {
		name   string
		base   BeginPasskeyHandoffCeremonyResponseV1
		mutate func(*BeginPasskeyHandoffCeremonyResponseV1)
		want   string
	}{
		{"sign-in", signIn, func(*BeginPasskeyHandoffCeremonyResponseV1) {}, ""},
		{"reauth", reauth, func(*BeginPasskeyHandoffCeremonyResponseV1) {}, ""},
		{"no device name", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.DeviceName = "" }, ""},
		{"unknown purpose", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.Purpose = "second_factor" }, "purpose must be one of"},
		{"no purpose", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.Purpose = "" }, "purpose must be one of"},
		{"device name with a bidi override", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.DeviceName = "a\u202eb" }, "device name"},
		{"device name too long", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.DeviceName = strings.Repeat("a", MaxCredentialLabelLength+1)
		}, "device name must be at most"},
		{"no started_at", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.StartedAt = Timestamp{} }, "started_at is required"},
		{"no expires_at", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.ExpiresAt = Timestamp{} }, "expires_at is required"},
		{"expires at the start", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.ExpiresAt = r.StartedAt }, "after started_at"},
		{"expires before the start", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.StartedAt, r.ExpiresAt = r.ExpiresAt, r.StartedAt
		}, "after started_at"},
		{"bad options", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) { r.RequestOptions.Challenge += "=" }, "challenge"},
		{"no options", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.RequestOptions = PasskeyRequestOptionsV1{}
		}, "challenge is required"},
		{"UV preferred", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.RequestOptions.UserVerification = PasskeyUserVerificationPreferred
		}, `userVerification must be "required"`},
		{"UV discouraged on reauth", reauth, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.RequestOptions.UserVerification = PasskeyUserVerificationDiscouraged
		}, `userVerification must be "required"`},
		{"sign-in listing credentials", signIn, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.RequestOptions.AllowCredentials = reauth.RequestOptions.AllowCredentials
		}, "list no allowCredentials"},
		{"reauth listing none", reauth, func(r *BeginPasskeyHandoffCeremonyResponseV1) {
			r.RequestOptions.AllowCredentials = nil
		}, "list allowCredentials"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := tt.base
			r.RequestOptions.AllowCredentials = slices.Clone(r.RequestOptions.AllowCredentials)
			tt.mutate(&r)
			wantErr(t, r.Validate(), tt.want)
		})
	}
}

func TestPasskeyHandoffCeremonyShapesValidate(t *testing.T) {
	begin := fixtureOf[BeginPasskeyHandoffCeremonyRequestV1](t, "begin-passkey-handoff-ceremony-request-v1.json")
	finish := fixtureOf[FinishPasskeyHandoffCeremonyRequestV1](t, "finish-passkey-handoff-ceremony-request-v1.json")
	noHandle := fixtureOf[PasskeyAssertionV1](t, "passkey-assertion-v1-no-user-handle.json")
	apart := finish.Credential
	apart.RawID = noHandle.RawID
	tests := []struct {
		name string
		v    interface{ Validate() error }
		want string
	}{
		{"begin", begin, ""},
		{"begin without a hand-off", BeginPasskeyHandoffCeremonyRequestV1{}, "handoff is required"},
		{"begin with a short id", BeginPasskeyHandoffCeremonyRequestV1{Handoff: b64n(8)}, "handoff must be 16 bytes"},
		{"begin with a padded id", BeginPasskeyHandoffCeremonyRequestV1{Handoff: begin.Handoff + "=="}, "handoff"},
		{"begin with a standard-alphabet id", BeginPasskeyHandoffCeremonyRequestV1{Handoff: "+" + begin.Handoff[1:]}, "handoff must be unpadded"},
		{"finish", finish, ""},
		{"finish without user handle (the server decides by purpose)", FinishPasskeyHandoffCeremonyRequestV1{
			Handoff: finish.Handoff, Credential: noHandle,
		}, ""},
		{"finish without a hand-off", FinishPasskeyHandoffCeremonyRequestV1{Credential: finish.Credential}, "handoff is required"},
		{"finish with a long id", FinishPasskeyHandoffCeremonyRequestV1{Handoff: b64n(32), Credential: finish.Credential}, "handoff is too long"},
		{"finish without a credential", FinishPasskeyHandoffCeremonyRequestV1{Handoff: finish.Handoff}, "required"},
		{"finish with id and rawId apart", FinishPasskeyHandoffCeremonyRequestV1{Handoff: finish.Handoff, Credential: apart}, "rawId"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { wantErr(t, tt.v.Validate(), tt.want) })
	}
}

func TestFinishPasskeyHandoffCeremonyResponseV1Validate(t *testing.T) {
	base := fixtureOf[FinishPasskeyHandoffCeremonyResponseV1](t, "finish-passkey-handoff-ceremony-response-v1.json")
	tests := []struct {
		name   string
		mutate func(*FinishPasskeyHandoffCeremonyResponseV1)
		want   string
	}{
		{"loopback", func(*FinishPasskeyHandoffCeremonyResponseV1) {}, ""},
		{"port 1024", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = 1024 }, ""},
		{"port 65535", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = 65535 }, ""},
		{"port 1023", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = 1023 }, "from 1024 to 65535"},
		{"port 65536", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = 65536 }, "from 1024 to 65535"},
		{"port 0 on loopback", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = 0 }, "from 1024 to 65535"},
		{"negative port", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Port = -1 }, "from 1024 to 65535"},
		{"link", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Return, r.Port = PasskeyHandoffReturnLink, 0 }, ""},
		{"link with a port", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Return = PasskeyHandoffReturnLink }, "carries no port"},
		{"unknown return", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Return = "typed" }, "return must be one of"},
		{"no return", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.Return = "" }, "return must be one of"},
		{"no code", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.ReturnCode = "" }, "return_code is required"},
		{"short code", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.ReturnCode = b64n(8) }, "return_code must be 16 bytes"},
		{"long code", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.ReturnCode = b64n(32) }, "return_code is too long"},
		{"padded code", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.ReturnCode += "==" }, "return_code"},
		{"standard-alphabet code", func(r *FinishPasskeyHandoffCeremonyResponseV1) { r.ReturnCode = "/" + r.ReturnCode[1:] }, "return_code must be unpadded"},
		{"code with a line break", func(r *FinishPasskeyHandoffCeremonyResponseV1) {
			r.ReturnCode = r.ReturnCode[:10] + "\n" + r.ReturnCode[10:21]
		}, "return_code must be unpadded"},
		{"code with trailing bits", func(r *FinishPasskeyHandoffCeremonyResponseV1) {
			r.ReturnCode = r.ReturnCode[:21] + "B"
		}, "return_code must be unpadded"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := base
			tt.mutate(&r)
			wantErr(t, r.Validate(), tt.want)
		})
	}
}

// The hand-off page's shapes carry exactly these keys: never the PKCE
// verifier, the redeemed credential or a token (issue #3106). The finish
// answer's return_code is the one secret the page sees, and it goes only
// to the local machine.
func TestPasskeyHandoffCeremonyShapesCarryNoVerifierOrToken(t *testing.T) {
	tests := []struct {
		v    any
		want []string
	}{
		{BeginPasskeyHandoffCeremonyRequestV1{}, []string{"handoff"}},
		{BeginPasskeyHandoffCeremonyResponseV1{}, []string{"purpose", "device_name", "started_at", "expires_at", "request_options"}},
		{FinishPasskeyHandoffCeremonyRequestV1{}, []string{"handoff", "credential"}},
		{FinishPasskeyHandoffCeremonyResponseV1{}, []string{"return", "port", "return_code"}},
	}
	for _, tt := range tests {
		if got := jsonTagKeys(t, tt.v); !slices.Equal(got, tt.want) {
			t.Errorf("%T keys = %v, want %v", tt.v, got, tt.want)
		}
		assertNoSecretKeys(t, tt.v)
	}
	// The finish request's credential is the browser's WebAuthn assertion,
	// not a Conch credential.
	if typ := reflect.TypeOf(FinishPasskeyHandoffCeremonyRequestV1{}.Credential); typ != reflect.TypeOf(PasskeyAssertionV1{}) {
		t.Errorf("finish credential is %v, want PasskeyAssertionV1", typ)
	}
}
