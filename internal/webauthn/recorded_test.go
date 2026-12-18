package webauthn

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// recordedVector is one ceremony saved by the spike page
// (spikes/passkeys/): public material only. The file format is the spike's,
// read by this test and by the differential module; it is not a wire shape.
type recordedVector struct {
	Name             string      `json:"name"`
	Authenticator    string      `json:"authenticator"`
	RPID             string      `json:"rp_id"`
	Origin           string      `json:"origin"`
	Algorithms       []Algorithm `json:"algorithms"`
	UserVerification string      `json:"user_verification"`
	UserHandle       string      `json:"user_handle"`
	Registration     struct {
		Challenge         string `json:"challenge"`
		RawID             string `json:"raw_id"`
		ClientDataJSON    string `json:"client_data_json"`
		AttestationObject string `json:"attestation_object"`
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
		Fmt string    `json:"fmt"`
		Alg Algorithm `json:"alg"`
	} `json:"observed"`
}

func loadRecorded(t *testing.T) []recordedVector {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("testdata", "recorded", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recorded vectors: %v", err)
	}
	var out []recordedVector
	for _, p := range paths {
		raw, err := os.ReadFile(p) //nolint:gosec // a fixture path from Glob
		if err != nil {
			t.Fatal(err)
		}
		var v recordedVector
		dec := json.NewDecoder(bytes.NewReader(raw))
		if err := dec.Decode(&v); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out = append(out, v)
	}
	return out
}

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64url %q: %v", s, err)
	}
	return b
}

// replay returns Ceremonies for the vector's RP whose next begin issues
// the recorded challenge.
func replay(t *testing.T, v recordedVector, challenge []byte) *Ceremonies {
	t.Helper()
	c, err := New(Config{RPID: v.RPID, Origin: v.Origin, Rand: bytes.NewReader(append(make([]byte, idBytes), challenge...)), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestRecordedCeremonies: each recorded real-browser ceremony verifies,
// registration then assertion, for every algorithm captured; one recorded
// with another attestation format is refused at the format; and the
// recorded assertion replayed is refused by the counter.
func TestRecordedCeremonies(t *testing.T) {
	seen := map[Algorithm]bool{}
	for _, v := range loadRecorded(t) {
		t.Run(v.Name, func(t *testing.T) {
			uv := v.UserVerification == "required"
			regChallenge := unb64(t, v.Registration.Challenge)
			c := replay(t, v, regChallenge)
			ch, err := c.BeginRegistration(subject, v.Algorithms, uv)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(ch.Challenge, regChallenge) {
				t.Fatal("replay did not issue the recorded challenge")
			}
			reg, err := c.FinishRegistration(ch.ID, subject, RegistrationResponse{
				RawID:             unb64(t, v.Registration.RawID),
				ClientDataJSON:    unb64(t, v.Registration.ClientDataJSON),
				AttestationObject: unb64(t, v.Registration.AttestationObject),
			})
			if v.Observed.Fmt != "none" {
				wantCheck(t, err, checkAttestationFormat)
				return
			}
			if err != nil {
				t.Fatalf("registration refused by %q", checkOf(err))
			}
			if reg.Algorithm() != v.Observed.Alg {
				t.Fatalf("algorithm %d, recorded %d", reg.Algorithm(), v.Observed.Alg)
			}
			seen[reg.Algorithm()] = true

			stored := Credential{ID: reg.CredentialID(), PublicKey: reg.PublicKey(), SignCount: reg.SignCount(),
				BackupEligible: reg.BackupEligible(), UserHandle: unb64(t, v.UserHandle)}
			purpose, subj := PurposeSecondFactor, subject
			if uv {
				purpose, subj = PurposePasswordless, ""
			}
			getChallenge := unb64(t, v.Assertion.Challenge)
			resp := AssertionResponse{
				RawID:             unb64(t, v.Assertion.RawID),
				ClientDataJSON:    unb64(t, v.Assertion.ClientDataJSON),
				AuthenticatorData: unb64(t, v.Assertion.AuthenticatorData),
				Signature:         unb64(t, v.Assertion.Signature),
			}
			if v.Assertion.UserHandle != "" {
				resp.UserHandle = unb64(t, v.Assertion.UserHandle)
			}
			lookup := func(id []byte) (Credential, bool) { return stored, bytes.Equal(id, stored.ID) }
			allow := [][]byte{stored.ID} // a second factor allows the principal's passkeys
			if uv {
				allow = nil // passwordless allows any
			}

			c = replay(t, v, getChallenge)
			ch, err = c.BeginAssertion(purpose, subj, allow, uv)
			if err != nil {
				t.Fatal(err)
			}
			as, err := c.FinishAssertion(ch.ID, purpose, subj, resp, lookup)
			if err != nil {
				t.Fatalf("assertion refused by %q", checkOf(err))
			}
			if as.UserVerified() != uv {
				t.Fatalf("UV %v on a ceremony that asked %q", as.UserVerified(), v.UserVerification)
			}
			if _, to, write := as.CounterUpdate(); write {
				stored.SignCount = to
			}

			// The same assertion again, as a replay against the updated row.
			c = replay(t, v, getChallenge)
			ch, err = c.BeginAssertion(purpose, subj, allow, uv)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FinishAssertion(ch.ID, purpose, subj, resp, lookup)
			if stored.SignCount != 0 {
				wantCheck(t, err, checkCounter)
			}
		})
	}
	for _, alg := range allAlgs {
		if !seen[alg] {
			t.Errorf("no recorded ceremony verified for %s", algName(alg))
		}
	}
}
