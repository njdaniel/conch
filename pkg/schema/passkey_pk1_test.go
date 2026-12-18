package schema_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/njdaniel/conch/internal/webauthn"
	"github.com/njdaniel/conch/pkg/schema"
)

// pk1Vector is the part of a ceremony recorded by the PK1 spike
// (internal/webauthn/testdata/recorded) that this test reads. The file
// format is the spike's, not a wire shape.
type pk1Vector struct {
	Name             string  `json:"name"`
	RPID             string  `json:"rp_id"`
	Origin           string  `json:"origin"`
	Algorithms       []int64 `json:"algorithms"`
	UserVerification string  `json:"user_verification"`
	UserHandle       string  `json:"user_handle"`
	Registration     struct {
		Challenge               string   `json:"challenge"`
		RawID                   string   `json:"raw_id"`
		ClientDataJSON          string   `json:"client_data_json"`
		AttestationObject       string   `json:"attestation_object"`
		Transports              []string `json:"transports"`
		AuthenticatorAttachment string   `json:"authenticator_attachment"`
	} `json:"registration"`
	Assertion struct {
		Challenge         string `json:"challenge"`
		RawID             string `json:"raw_id"`
		ClientDataJSON    string `json:"client_data_json"`
		AuthenticatorData string `json:"authenticator_data"`
		Signature         string `json:"signature"`
		UserHandle        string `json:"user_handle"`
	} `json:"assertion"`
	Observed struct {
		Fmt string `json:"fmt"`
	} `json:"observed"`
}

// TestPK1RecordedCeremoniesRoundTrip: every ceremony recorded from a real
// browser for PK1 is written in the WebAuthn JSON form a browser's toJSON
// sends, decoded strictly into PasskeyRegistrationV1 and
// PasskeyAssertionV1, validated, and encoded again unchanged. The decoded
// members, with options built as the schema types from internal/webauthn's
// own begin, are then verified by internal/webauthn: what these shapes
// carry is exactly what the verifier consumes (issue #3083).
func TestPK1RecordedCeremoniesRoundTrip(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("..", "..", "internal", "webauthn", "testdata", "recorded", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recorded PK1 ceremonies: %v", err)
	}
	verified := 0
	for _, path := range paths {
		raw, err := os.ReadFile(path) // #nosec G304 -- a fixture path from Glob
		if err != nil {
			t.Fatal(err)
		}
		var v pk1Vector
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		t.Run(v.Name, func(t *testing.T) {
			reg := roundTrip[schema.PasskeyRegistrationV1](t, registrationJSON(t, v))
			get := roundTrip[schema.PasskeyAssertionV1](t, assertionJSON(t, v))
			uv := v.UserVerification == "required"

			// Registration.
			c := replay(t, v, unb64(t, v.Registration.Challenge))
			algs := make([]webauthn.Algorithm, len(v.Algorithms))
			for i, a := range v.Algorithms {
				algs[i] = webauthn.Algorithm(a)
			}
			ch, err := c.BeginRegistration("principal:7", algs, uv)
			if err != nil {
				t.Fatal(err)
			}
			begin := schema.BeginPasskeyResponseV1{
				Ceremony:        ch.ID,
				CreationOptions: creationOptions(v, ch),
			}
			if err := begin.Validate(); err != nil {
				t.Fatalf("begin registration: %v", err)
			}
			finish := schema.FinishPasskeyRegistrationRequestV1{Ceremony: begin.Ceremony, Label: "Recorded", Credential: reg}
			if err := finish.Validate(); err != nil {
				t.Fatal(err)
			}
			done, err := c.FinishRegistration(finish.Ceremony, "principal:7", webauthn.RegistrationResponse{
				RawID:             unb64(t, finish.Credential.RawID),
				ClientDataJSON:    unb64(t, finish.Credential.Response.ClientDataJSON),
				AttestationObject: unb64(t, finish.Credential.Response.AttestationObject),
			})
			if v.Observed.Fmt != "none" {
				if err == nil {
					t.Fatalf("attestation %q verified; PK1 accepts none only", v.Observed.Fmt)
				}
				return // refused at the format, as PK1's own test expects
			}
			if err != nil {
				t.Fatalf("registration refused: %v", err)
			}

			// Assertion: passwordless for a user-verifying authenticator,
			// a second factor (allowCredentials naming it) otherwise.
			stored := webauthn.Credential{
				ID: done.CredentialID(), PublicKey: done.PublicKey(), SignCount: done.SignCount(),
				BackupEligible: done.BackupEligible(), UserHandle: unb64(t, v.UserHandle),
			}
			purpose, subject, allow := webauthn.PurposeSecondFactor, "login:1", [][]byte{stored.ID}
			if uv {
				purpose, subject, allow = webauthn.PurposePasswordless, "", nil
			}
			c = replay(t, v, unb64(t, v.Assertion.Challenge))
			ch, err = c.BeginAssertion(purpose, subject, allow, uv)
			if err != nil {
				t.Fatal(err)
			}
			opts := requestOptions(v, ch, allow, uv)
			if err := (schema.BeginPasskeyResponseV1{Ceremony: ch.ID, RequestOptions: opts}).Validate(); err != nil {
				t.Fatalf("begin assertion: %v", err)
			}
			if uv {
				if err := (schema.PasskeyLoginRequestV1{Ceremony: ch.ID, Credential: get}).Validate(); err != nil {
					t.Fatal(err)
				}
			} else if err := (schema.FinishRecoveryCodeResetRequestV1{Ceremony: ch.ID, Credential: get}).Validate(); err != nil {
				t.Fatal(err)
			}
			resp := webauthn.AssertionResponse{
				RawID:             unb64(t, get.RawID),
				ClientDataJSON:    unb64(t, get.Response.ClientDataJSON),
				AuthenticatorData: unb64(t, get.Response.AuthenticatorData),
				Signature:         unb64(t, get.Response.Signature),
			}
			if get.Response.UserHandle != "" {
				resp.UserHandle = unb64(t, get.Response.UserHandle)
			}
			lookup := func(id []byte) (webauthn.Credential, bool) { return stored, bytes.Equal(id, stored.ID) }
			if _, err := c.FinishAssertion(ch.ID, purpose, subject, resp, lookup); err != nil {
				t.Fatalf("assertion refused: %v", err)
			}
			verified++
		})
	}
	if verified == 0 {
		t.Fatal("no recorded ceremony verified end to end")
	}
}

// roundTrip decodes doc strictly into T, validates it, and checks that
// encoding it again gives doc unchanged.
func roundTrip[T interface{ Validate() error }](t *testing.T, doc []byte) T {
	t.Helper()
	var v T
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("decode %T: %v", v, err)
	}
	if err := v.Validate(); err != nil {
		t.Fatalf("%T.Validate: %v", v, err)
	}
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, doc) {
		t.Fatalf("%T changed in a round trip:\n got %s\nwant %s", v, again, doc)
	}
	return v
}

// registrationJSON writes the vector's registration as a browser's
// RegistrationResponseJSON, by hand, so the round trip compares against a
// document no schema type produced.
func registrationJSON(t *testing.T, v pk1Vector) []byte {
	t.Helper()
	r := v.Registration
	doc := map[string]any{
		"id":    r.RawID,
		"rawId": r.RawID,
		"type":  "public-key",
		"response": map[string]any{
			"clientDataJSON":    r.ClientDataJSON,
			"attestationObject": r.AttestationObject,
			"transports":        r.Transports,
		},
		"authenticatorAttachment": r.AuthenticatorAttachment,
		"clientExtensionResults":  map[string]any{},
	}
	return orderedJSON(t, doc, []string{"id", "rawId", "type", "response", "authenticatorAttachment", "clientExtensionResults"},
		[]string{"clientDataJSON", "attestationObject", "transports"})
}

func assertionJSON(t *testing.T, v pk1Vector) []byte {
	t.Helper()
	a := v.Assertion
	resp := map[string]any{
		"clientDataJSON":    a.ClientDataJSON,
		"authenticatorData": a.AuthenticatorData,
		"signature":         a.Signature,
	}
	respKeys := []string{"clientDataJSON", "authenticatorData", "signature"}
	if a.UserHandle != "" {
		resp["userHandle"] = a.UserHandle
		respKeys = append(respKeys, "userHandle")
	}
	doc := map[string]any{
		"id":                      a.RawID,
		"rawId":                   a.RawID,
		"type":                    "public-key",
		"response":                resp,
		"authenticatorAttachment": v.Registration.AuthenticatorAttachment,
		"clientExtensionResults":  map[string]any{},
	}
	return orderedJSON(t, doc, []string{"id", "rawId", "type", "response", "authenticatorAttachment", "clientExtensionResults"}, respKeys)
}

// orderedJSON writes doc compactly with its keys, and those of its
// "response" member, in the given order (the browser's, and the structs').
func orderedJSON(t *testing.T, doc map[string]any, keys, respKeys []string) []byte {
	t.Helper()
	var b bytes.Buffer
	write := func(m map[string]any, ks []string, inner func(string) bool) {
		b.WriteByte('{')
		for i, k := range ks {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			if inner(k) {
				continue
			}
			vb, err := json.Marshal(m[k])
			if err != nil {
				t.Fatal(err)
			}
			b.Write(vb)
		}
		b.WriteByte('}')
	}
	write(doc, keys, func(k string) bool {
		if k != "response" {
			return false
		}
		write(doc["response"].(map[string]any), respKeys, func(string) bool { return false })
		return true
	})
	return b.Bytes()
}

func creationOptions(v pk1Vector, ch webauthn.Challenge) *schema.PasskeyCreationOptionsV1 {
	params := make([]schema.PasskeyCredentialParameterV1, len(v.Algorithms))
	for i, a := range v.Algorithms {
		params[i] = schema.PasskeyCredentialParameterV1{Type: schema.PasskeyCredentialTypePublicKey, Alg: a}
	}
	uv := schema.PasskeyUserVerificationPreferred
	if v.UserVerification == "required" {
		uv = schema.PasskeyUserVerificationRequired
	}
	return &schema.PasskeyCreationOptionsV1{
		RP:               schema.PasskeyRelyingPartyV1{ID: v.RPID, Name: "Conch"},
		User:             schema.PasskeyUserV1{ID: v.UserHandle, Name: "recorded", DisplayName: "Recorded"},
		Challenge:        base64.RawURLEncoding.EncodeToString(ch.Challenge),
		PubKeyCredParams: params,
		Timeout:          schema.PasskeyCeremonyTimeoutMillis,
		AuthenticatorSelection: schema.PasskeyAuthenticatorSelectionV1{
			ResidentKey: schema.PasskeyResidentKeyRequired, RequireResidentKey: true, UserVerification: uv,
		},
		Attestation: schema.PasskeyAttestationNone,
	}
}

func requestOptions(v pk1Vector, ch webauthn.Challenge, allow [][]byte, uv bool) *schema.PasskeyRequestOptionsV1 {
	o := &schema.PasskeyRequestOptionsV1{
		Challenge:        base64.RawURLEncoding.EncodeToString(ch.Challenge),
		Timeout:          schema.PasskeyCeremonyTimeoutMillis,
		RPID:             v.RPID,
		UserVerification: schema.PasskeyUserVerificationPreferred,
	}
	if uv {
		o.UserVerification = schema.PasskeyUserVerificationRequired
	}
	for _, id := range allow {
		o.AllowCredentials = append(o.AllowCredentials, schema.PasskeyCredentialDescriptorV1{
			Type: schema.PasskeyCredentialTypePublicKey, ID: base64.RawURLEncoding.EncodeToString(id),
			Transports: v.Registration.Transports,
		})
	}
	return o
}

// replay returns Ceremonies for the vector's relying party whose next
// begin issues an all-zero ceremony id and the recorded challenge.
func replay(t *testing.T, v pk1Vector, challenge []byte) *webauthn.Ceremonies {
	t.Helper()
	var src io.Reader = bytes.NewReader(append(make([]byte, schema.PasskeyCeremonyIDBytes), challenge...))
	c, err := webauthn.New(webauthn.Config{RPID: v.RPID, Origin: v.Origin, Rand: src, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil {
		t.Fatalf("base64url: %v", err)
	}
	return b
}
