package webauthn

import (
	"bytes"
	"context"
	"errors"

	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const subject = "principal:42"

func beginReg(t *testing.T, c *Ceremonies, algs ...Algorithm) Challenge {
	t.Helper()
	if len(algs) == 0 {
		algs = allAlgs
	}
	ch, err := c.BeginRegistration(subject, algs, false)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// beginGet begins an assertion for p bound to subject that allows a's
// passkey.
func beginGet(t *testing.T, c *Ceremonies, a *softAuth, p Purpose, uv bool) Challenge {
	t.Helper()
	ch, err := c.BeginAssertion(p, subject, allowFor(p, a), uv)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

// TestRegistrationThenAssertion is the accept path for each algorithm:
// a registration verifies, and an assertion against what it stored does.
func TestRegistrationThenAssertion(t *testing.T) {
	for _, alg := range allAlgs {
		t.Run(algName(alg), func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			a := newSoftAuth(t, alg)
			ch := beginReg(t, c)
			reg, err := c.FinishRegistration(ch.ID, subject, a.registration(ch, regFlags|flagBE|flagBS))
			if err != nil {
				t.Fatalf("registration refused by %q", checkOf(err))
			}
			if !bytes.Equal(reg.CredentialID(), a.credID) || reg.Algorithm() != alg || !reg.UserVerified() ||
				!reg.BackupEligible() || !reg.BackedUp() || reg.SignCount() != 0 || reg.AAGUID() != [16]byte{} {
				t.Fatalf("registration result %+v", reg)
			}
			stored := Credential{ID: reg.CredentialID(), PublicKey: reg.PublicKey(), SignCount: reg.SignCount(),
				BackupEligible: reg.BackupEligible(), UserHandle: a.userHandle}

			ch = beginGet(t, c, a, PurposeSecondFactor, false)
			resp := a.assertion(ch, flagUP|flagBE, 0)
			as, err := c.FinishAssertion(ch.ID, PurposeSecondFactor, subject, resp, func(id []byte) (Credential, bool) {
				return stored, bytes.Equal(id, stored.ID)
			})
			if err != nil {
				t.Fatalf("assertion refused by %q", checkOf(err))
			}
			if !bytes.Equal(as.CredentialID(), a.credID) || as.UserVerified() || !as.BackupEligible() || as.BackedUp() {
				t.Fatalf("assertion result %+v", as)
			}
		})
	}
}

// TestAuthenticatorData: one refusal per row of the design's list, through
// the full ceremony, with every other part valid and signed.
func TestAuthenticatorData(t *testing.T) {
	a := newSoftAuth(t, ES256)
	rp := rpIDHash(testRPID)
	att := attestedData(a.credID, a.cose())
	ext := encodeCBOR(cborMapItem(cborPair{cborTextItem("credProtect"), cborIntItem(2)}))
	cdReg := func(ch Challenge) []byte { return clientDataJSON(clientDataCreate, ch.Challenge) }

	type row struct {
		name     string
		register bool
		authData []byte
		rawID    []byte // registration only; default a.credID
		uv       bool   // ceremony requires UV
		storedBE bool   // assertion only
		want     check  // "" means accepted
	}
	longID := bytes.Repeat([]byte{1}, 1024)
	maxID := bytes.Repeat([]byte{2}, 1023)
	rows := []row{
		{name: "assertion accepted", authData: authDataBytes(rp, flagUP, 1, nil, nil)},
		{name: "assertion with extensions accepted", authData: authDataBytes(rp, flagUP|flagED, 1, nil, ext)},
		{name: "registration accepted", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, att, nil)},
		{name: "registration with extensions accepted", register: true, authData: authDataBytes(rp, flagUP|flagAT|flagED, 0, att, ext)},
		{name: "registration with a 1023-byte credential id accepted", register: true, rawID: maxID,
			authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(maxID, a.cose()), nil)},

		{name: "assertion of 36 bytes", authData: authDataBytes(rp, flagUP, 1, nil, nil)[:36], want: checkAuthDataLength},
		{name: "registration of 36 bytes", register: true, authData: authDataBytes(rp, flagUP, 1, nil, nil)[:36], want: checkAuthDataLength},
		{name: "empty", authData: nil, want: checkAuthDataLength},

		{name: "rpIdHash of the parent domain", authData: authDataBytes(rpIDHash("conch.example"), flagUP, 1, nil, nil), want: checkRPIDHash},
		{name: "rpIdHash of the origin string", authData: authDataBytes(rpIDHash(testOrigin), flagUP, 1, nil, nil), want: checkRPIDHash},
		{name: "rpIdHash of an appid", authData: authDataBytes(rpIDHash("https://chat.conch.example/u2f-app-id.json"), flagUP, 1, nil, nil), want: checkRPIDHash},
		{name: "registration rpIdHash of the parent domain", register: true, authData: authDataBytes(rpIDHash("conch.example"), flagUP|flagAT, 0, att, nil), want: checkRPIDHash},

		{name: "UP clear", authData: authDataBytes(rp, flagUV, 1, nil, nil), want: checkUserPresent},
		{name: "registration UP clear", register: true, authData: authDataBytes(rp, flagUV|flagAT, 0, att, nil), want: checkUserPresent},
		{name: "UV clear when required", uv: true, authData: authDataBytes(rp, flagUP, 1, nil, nil), want: checkUserVerified},
		{name: "registration UV clear when required", register: true, uv: true, authData: authDataBytes(rp, flagUP|flagAT, 0, att, nil), want: checkUserVerified},

		{name: "BS set with BE clear", authData: authDataBytes(rp, flagUP|flagBS, 1, nil, nil), want: checkBackupState},
		{name: "registration BS set with BE clear", register: true, authData: authDataBytes(rp, flagUP|flagAT|flagBS, 0, att, nil), want: checkBackupState},
		{name: "BE clear, stored set", storedBE: true, authData: authDataBytes(rp, flagUP, 1, nil, nil), want: checkBackupEligible},
		{name: "BE set, stored clear", authData: authDataBytes(rp, flagUP|flagBE, 1, nil, nil), want: checkBackupEligible},

		{name: "AT set with nothing after", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, nil, nil), want: checkAttestedData},
		{name: "AT set, credential id longer than the data", register: true,
			authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(a.credID, nil)[:30], nil), want: checkAttestedData},
		{name: "AT set, no public key", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(a.credID, nil), nil), want: checkAttestedData},
		{name: "AT set, public key not CBOR", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(a.credID, []byte{0xff}), nil), want: checkAttestedData},
		{name: "AT set, public key not a map", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(a.credID, []byte{0x80}), nil), want: checkKey},
		{name: "AT set, credential id of 0 bytes", register: true, rawID: []byte{1},
			authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(nil, a.cose()), nil), want: checkAttestedData},
		{name: "AT clear in a registration", register: true, authData: authDataBytes(rp, flagUP, 0, nil, nil), want: checkAttestedData},
		{name: "AT set in an assertion", authData: authDataBytes(rp, flagUP|flagAT, 1, att, nil), want: checkAttestedData},
		// rawId stays short: a long rawId is refused before the
		// authenticator data is read (TestCredentialLookup).
		{name: "credential id of 1024 bytes", register: true,
			authData: authDataBytes(rp, flagUP|flagAT, 0, attestedData(longID, a.cose()), nil), want: checkCredentialIDLength},
		{name: "attested credential id not rawId", register: true, rawID: []byte("another id"),
			authData: authDataBytes(rp, flagUP|flagAT, 0, att, nil), want: checkCredentialID},

		{name: "ED set with nothing after", authData: authDataBytes(rp, flagUP|flagED, 1, nil, nil), want: checkExtensions},
		{name: "ED set, extensions not CBOR", authData: authDataBytes(rp, flagUP|flagED, 1, nil, []byte{0x1c}), want: checkExtensions},
		{name: "ED set, extensions an array", authData: authDataBytes(rp, flagUP|flagED, 1, nil, []byte{0x81, 0x00}), want: checkExtensions},
		{name: "ED set, extensions an empty map", authData: authDataBytes(rp, flagUP|flagED, 1, nil, []byte{0xa0}), want: checkExtensions},
		{name: "ED set, an integer extension id", authData: authDataBytes(rp, flagUP|flagED, 1, nil, []byte{0xa1, 0x01, 0x02}), want: checkExtensions},
		{name: "ED set, extensions with a float", authData: authDataBytes(rp, flagUP|flagED, 1, nil, []byte{0xa1, 0x61, 0x78, 0xf9, 0x3c, 0x00}), want: checkExtensions},
		{name: "registration ED set, nothing after the key", register: true, authData: authDataBytes(rp, flagUP|flagAT|flagED, 0, att, nil), want: checkExtensions},

		{name: "trailing byte", authData: authDataBytes(rp, flagUP, 1, nil, []byte{0}), want: checkTrailingBytes},
		{name: "extensions present, ED clear", authData: authDataBytes(rp, flagUP, 1, nil, ext), want: checkTrailingBytes},
		{name: "trailing byte after extensions", authData: authDataBytes(rp, flagUP|flagED, 1, nil, append(append([]byte{}, ext...), 0)), want: checkTrailingBytes},
		{name: "registration trailing byte after the key", register: true, authData: authDataBytes(rp, flagUP|flagAT, 0, append(append([]byte{}, att...), 0), nil), want: checkTrailingBytes},
		{name: "over 16 KiB", authData: authDataBytes(rp, flagUP|flagED, 1, nil, make([]byte, maxInput)), want: checkInputSize},
	}
	for _, tt := range rows {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			var err error
			if tt.register {
				ch, berr := c.BeginRegistration(subject, allAlgs, tt.uv)
				if berr != nil {
					t.Fatal(berr)
				}
				rawID := a.credID
				if tt.rawID != nil {
					rawID = tt.rawID
				}
				_, err = c.FinishRegistration(ch.ID, subject, RegistrationResponse{
					RawID: rawID, ClientDataJSON: cdReg(ch), AttestationObject: attestationObject("none", emptyMap(), tt.authData),
				})
			} else {
				ch := beginGet(t, c, a, PurposeReauth, tt.uv)
				resp := a.signed(tt.authData, clientDataJSON(clientDataGet, ch.Challenge))
				_, err = c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, a.lookup(tt.storedBE))
			}
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

func TestAttestationObject(t *testing.T) {
	a := newSoftAuth(t, ES256)
	ad := authDataBytes(rpIDHash(testRPID), flagUP|flagAT, 0, attestedData(a.credID, a.cose()), nil)
	t3, b, m := cborTextItem, cborBytesItem, cborMapItem
	x5c := cborItem{typ: cborArray, arr: []cborItem{b([]byte{0x30, 0x00})}}
	packedSelf := m(cborPair{t3("alg"), cborIntItem(-7)}, cborPair{t3("sig"), b([]byte{0x30, 0x00})})
	packedFull := m(cborPair{t3("alg"), cborIntItem(-7)}, cborPair{t3("sig"), b([]byte{0x30, 0x00})}, cborPair{t3("x5c"), x5c})
	obj := func(kvs ...cborPair) []byte { return encodeCBOR(m(kvs...)) }

	tests := []struct {
		name string
		raw  []byte
		want check
	}{
		{"none", attestationObject("none", emptyMap(), ad), ""},
		{"keys in another order", obj(cborPair{t3("authData"), b(ad)}, cborPair{t3("fmt"), t3("none")}, cborPair{t3("attStmt"), emptyMap()}), ""},
		{"packed self attestation", attestationObject("packed", packedSelf, ad), checkAttestationFormat},
		{"packed with x5c", attestationObject("packed", packedFull, ad), checkAttestationFormat},
		{"fido-u2f", attestationObject("fido-u2f", packedFull, ad), checkAttestationFormat},
		{"tpm", attestationObject("tpm", emptyMap(), ad), checkAttestationFormat},
		{"apple", attestationObject("apple", emptyMap(), ad), checkAttestationFormat},
		{"android-key", attestationObject("android-key", emptyMap(), ad), checkAttestationFormat},
		{"None in capitals", attestationObject("None", emptyMap(), ad), checkAttestationFormat},
		{"none with a statement", attestationObject("none", packedSelf, ad), checkAttestationFormat},
		{"fmt missing", obj(cborPair{t3("attStmt"), emptyMap()}, cborPair{t3("authData"), b(ad)}), checkAttestationObject},
		{"an extra key", obj(cborPair{t3("fmt"), t3("none")}, cborPair{t3("attStmt"), emptyMap()}, cborPair{t3("authData"), b(ad)}, cborPair{t3("epAtt"), cborItem{typ: cborTrue}}), checkAttestationObject},
		{"an unknown key in place of one", obj(cborPair{t3("fmt"), t3("none")}, cborPair{t3("attStmt"), emptyMap()}, cborPair{t3("authdata"), b(ad)}), checkAttestationObject},
		{"integer keys", obj(cborPair{cborIntItem(1), t3("none")}, cborPair{cborIntItem(2), emptyMap()}, cborPair{cborIntItem(3), b(ad)}), checkAttestationObject},
		{"authData as text", obj(cborPair{t3("fmt"), t3("none")}, cborPair{t3("attStmt"), emptyMap()}, cborPair{t3("authData"), t3("x")}), checkAttestationObject},
		{"attStmt as an array", obj(cborPair{t3("fmt"), t3("none")}, cborPair{t3("attStmt"), cborItem{typ: cborArray}}, cborPair{t3("authData"), b(ad)}), checkAttestationObject},
		{"not a map", []byte{0x80}, checkAttestationObject},
		{"trailing byte", append(attestationObject("none", emptyMap(), ad), 0), checkCBORTrailing},
		{"indefinite-length map", append(append([]byte{0xbf}, attestationObject("none", emptyMap(), ad)[1:]...), 0xff), checkCBORIndefinite},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			ch := beginReg(t, c)
			_, err := c.FinishRegistration(ch.ID, subject, RegistrationResponse{
				RawID: a.credID, ClientDataJSON: clientDataJSON(clientDataCreate, ch.Challenge), AttestationObject: tt.raw,
			})
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

// TestClientDataInCeremonies: each type is refused in the other ceremony,
// and another ceremony's challenge is refused.
func TestClientDataInCeremonies(t *testing.T) {
	a := newSoftAuth(t, EdDSA)
	t.Run("get in a registration", func(t *testing.T) {
		c, _ := newTestCeremonies(t)
		ch := beginReg(t, c)
		resp := a.registration(ch, regFlags)
		resp.ClientDataJSON = clientDataJSON(clientDataGet, ch.Challenge)
		_, err := c.FinishRegistration(ch.ID, subject, resp)
		wantCheck(t, err, checkClientDataType)
	})
	t.Run("create in an assertion", func(t *testing.T) {
		c, _ := newTestCeremonies(t)
		ch := beginGet(t, c, a, PurposeReauth, false)
		resp := a.signed(authDataBytes(rpIDHash(testRPID), flagUP, 1, nil, nil), clientDataJSON(clientDataCreate, ch.Challenge))
		_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, a.lookup(false))
		wantCheck(t, err, checkClientDataType)
	})
	t.Run("challenge of another pending ceremony", func(t *testing.T) {
		c, _ := newTestCeremonies(t)
		mine := beginGet(t, c, a, PurposeReauth, false)
		other := beginGet(t, c, a, PurposeReauth, false)
		resp := a.assertion(other, flagUP, 1)
		_, err := c.FinishAssertion(mine.ID, PurposeReauth, subject, resp, a.lookup(false))
		wantCheck(t, err, checkChallenge)
	})
}

// TestHashOverBytesReceived: the signature covers the client data exactly
// as sent, so unusual but valid JSON verifies, and a signature over a
// re-serialisation of it does not.
func TestHashOverBytesReceived(t *testing.T) {
	a := newSoftAuth(t, ES256)
	c, _ := newTestCeremonies(t)
	ad := authDataBytes(rpIDHash(testRPID), flagUP, 1, nil, nil)

	ch := beginGet(t, c, a, PurposeReauth, false)
	// Keys out of order, an escaped slash and an unknown member.
	odd := []byte(`{"origin":"https:\/\/chat.conch.example","other_keys_can_be_added_here":"x","challenge":"` + b64(ch.Challenge) + `","type":"webauthn.get"}`)
	if _, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, a.signed(ad, odd), a.lookup(false)); err != nil {
		t.Fatalf("the received bytes, signed, refused by %q", checkOf(err))
	}

	ch = beginGet(t, c, a, PurposeReauth, false)
	odd = []byte(`{"origin":"https:\/\/chat.conch.example","challenge":"` + b64(ch.Challenge) + `","type":"webauthn.get"}`)
	canonical := clientDataJSON(clientDataGet, ch.Challenge) // the same members, re-serialised
	resp := a.signed(ad, canonical)
	resp.ClientDataJSON = odd
	_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, a.lookup(false))
	wantCheck(t, err, checkSignature)
}

func TestSignCount(t *testing.T) {
	tests := []struct {
		name          string
		stored, got   uint32
		want          check
		wantWrite     bool
		wantFrom, wTo uint32
	}{
		{"0, 0 accepted", 0, 0, "", false, 0, 0},
		{"0, n accepted and stored", 0, 7, "", true, 0, 7},
		{"n, n+1 accepted", 7, 8, "", true, 7, 8},
		{"n, max accepted", 7, 1<<32 - 1, "", true, 7, 1<<32 - 1},
		{"n, n refused", 7, 7, checkCounter, false, 0, 0},
		{"n, n-1 refused", 7, 6, checkCounter, false, 0, 0},
		{"n, 0 refused", 7, 0, checkCounter, false, 0, 0},
		{"max, max refused", 1<<32 - 1, 1<<32 - 1, checkCounter, false, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newSoftAuth(t, EdDSA)
			c, _ := newTestCeremonies(t)
			ch := beginGet(t, c, a, PurposeReauth, false)
			cred := a.credential(tt.stored, false)
			as, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, a.assertion(ch, flagUP, tt.got),
				func([]byte) (Credential, bool) { return cred, true })
			if tt.want != "" {
				wantCheck(t, err, tt.want)
				var e *Error
				_ = errors.As(err, &e)
				if !e.CounterRefused() {
					t.Fatal("CounterRefused false on a counter refusal")
				}
				if as != nil {
					t.Fatal("a refused assertion returned a result")
				}
				return
			}
			if err != nil {
				t.Fatalf("refused by %q", checkOf(err))
			}
			from, to, write := as.CounterUpdate()
			if write != tt.wantWrite || (write && (from != tt.wantFrom || to != tt.wTo)) {
				t.Fatalf("CounterUpdate = %d, %d, %v", from, to, write)
			}
		})
	}
}

// TestKeysAndSignatures: the algorithm comes from the stored key; an
// algorithm that was not offered is refused; one flipped bit in each of
// the three signed parts is refused.
func TestKeysAndSignatures(t *testing.T) {
	t.Run("algorithm from the stored key", func(t *testing.T) {
		// The signature is a valid Ed25519 signature, but the stored key is
		// ES256: nothing in the assertion can switch the algorithm.
		stored := newSoftAuth(t, ES256)
		signer := newSoftAuth(t, EdDSA)
		signer.credID, signer.userHandle = stored.credID, stored.userHandle
		c, _ := newTestCeremonies(t)
		ch := beginGet(t, c, stored, PurposeReauth, false)
		_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, signer.assertion(ch, flagUP, 1), stored.lookup(false))
		wantCheck(t, err, checkSignature)
	})
	t.Run("a stored key of another algorithm's parameters", func(t *testing.T) {
		// The stored key says RS256 but carries EC2 parameters.
		a := newSoftAuth(t, ES256)
		bad := withParam(a.coseItem(), coseAlg, cborIntItem(int64(RS256)))
		c, _ := newTestCeremonies(t)
		ch := beginGet(t, c, a, PurposeReauth, false)
		cred := a.credential(0, false)
		cred.PublicKey = encodeCBOR(bad)
		_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, a.assertion(ch, flagUP, 1), func([]byte) (Credential, bool) { return cred, true })
		wantCheck(t, err, checkKey)
	})
	for _, alg := range allAlgs {
		t.Run("not offered "+algName(alg), func(t *testing.T) {
			var offered []Algorithm
			for _, o := range allAlgs {
				if o != alg {
					offered = append(offered, o)
				}
			}
			c, _ := newTestCeremonies(t)
			a := newSoftAuth(t, alg)
			ch := beginReg(t, c, offered...)
			_, err := c.FinishRegistration(ch.ID, subject, a.registration(ch, regFlags))
			wantCheck(t, err, checkAlgorithm)
		})
	}
	t.Run("an unsupported algorithm at registration", func(t *testing.T) {
		a := newSoftAuth(t, ES256)
		key := encodeCBOR(withParam(a.coseItem(), coseAlg, cborIntItem(-35)))
		c, _ := newTestCeremonies(t)
		ch := beginReg(t, c)
		ad := authDataBytes(rpIDHash(testRPID), regFlags, 0, attestedData(a.credID, key), nil)
		_, err := c.FinishRegistration(ch.ID, subject, RegistrationResponse{
			RawID: a.credID, ClientDataJSON: clientDataJSON(clientDataCreate, ch.Challenge),
			AttestationObject: attestationObject("none", emptyMap(), ad),
		})
		wantCheck(t, err, checkAlgorithm)
	})

	parts := []struct {
		name string
		flip func(r *AssertionResponse)
	}{
		// The counter's low bits: still above the stored 0, so only the
		// signature can refuse it.
		{"authenticator data", func(r *AssertionResponse) { r.AuthenticatorData[36] ^= 0x02 }},
		// A byte inside the unknown member's value: still valid JSON with
		// the same type, challenge and origin.
		{"client data", func(r *AssertionResponse) {
			i := bytes.Index(r.ClientDataJSON, []byte(`"pad":"a`)) + len(`"pad":"`)
			r.ClientDataJSON[i] ^= 0x02
		}},
		{"signature", func(r *AssertionResponse) { r.Signature[len(r.Signature)-1] ^= 0x01 }},
	}
	for _, alg := range allAlgs {
		for _, part := range parts {
			t.Run("flipped bit in "+part.name+" "+algName(alg), func(t *testing.T) {
				a := newSoftAuth(t, alg)
				c, _ := newTestCeremonies(t)
				ch := beginGet(t, c, a, PurposeReauth, false)
				cd := cdJSON(clientDataGet, b64(ch.Challenge), testOrigin, `,"pad":"aaaa"`)
				resp := a.signed(authDataBytes(rpIDHash(testRPID), flagUP, 5, nil, nil), cd)
				part.flip(&resp)
				_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, a.lookup(false))
				wantCheck(t, err, checkSignature)
			})
		}
	}
}

func TestUserHandle(t *testing.T) {
	tests := []struct {
		name    string
		purpose Purpose
		handle  func(a *softAuth) []byte
		stored  func(a *softAuth) []byte
		want    check
	}{
		{"second factor without a handle", PurposeSecondFactor, func(*softAuth) []byte { return nil }, nil, ""},
		{"second factor with the right handle", PurposeSecondFactor, nil, nil, ""},
		{"second factor with another handle", PurposeSecondFactor, func(*softAuth) []byte { return []byte("someone else") }, nil, checkUserHandle},
		{"a handle where none is stored", PurposeSecondFactor, nil, func(*softAuth) []byte { return nil }, checkUserHandle},
		{"passwordless with the right handle", PurposePasswordless, nil, nil, ""},
		{"passwordless without a handle", PurposePasswordless, func(*softAuth) []byte { return nil }, nil, checkUserHandle},
		{"passwordless with an empty handle", PurposePasswordless, func(*softAuth) []byte { return []byte{} }, nil, checkUserHandle},
		{"hand-off sign-in without a handle", PurposeHandoffSignIn, func(*softAuth) []byte { return nil }, nil, checkUserHandle},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newSoftAuth(t, ES256)
			c, _ := newTestCeremonies(t)
			subj := subject
			if !tt.purpose.needsSubject() {
				subj = ""
			}
			ch, err := c.BeginAssertion(tt.purpose, subj, allowFor(tt.purpose, a), true)
			if err != nil {
				t.Fatal(err)
			}
			resp := a.assertion(ch, flagUP|flagUV, 1)
			if tt.handle != nil {
				resp.UserHandle = tt.handle(a)
			}
			cred := a.credential(0, false)
			if tt.stored != nil {
				cred.UserHandle = tt.stored(a)
			}
			_, err = c.FinishAssertion(ch.ID, tt.purpose, subj, resp, func([]byte) (Credential, bool) { return cred, true })
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

// TestUVForced: passwordless sign-in and both hand-offs require user
// verification even when the caller does not ask for it.
func TestUVForced(t *testing.T) {
	tests := []struct {
		purpose Purpose
		want    check
	}{
		{PurposePasswordless, checkUserVerified},
		{PurposeHandoffSignIn, checkUserVerified},
		{PurposeHandoffReauth, checkUserVerified},
		{PurposeSecondFactor, ""},
		{PurposeReauth, ""},
		{PurposeRecoveryReset, ""},
	}
	for _, tt := range tests {
		t.Run(string(tt.purpose), func(t *testing.T) {
			a := newSoftAuth(t, ES256)
			c, _ := newTestCeremonies(t)
			subj := subject
			if !tt.purpose.needsSubject() {
				subj = ""
			}
			ch, err := c.BeginAssertion(tt.purpose, subj, allowFor(tt.purpose, a), false)
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.FinishAssertion(ch.ID, tt.purpose, subj, a.assertion(ch, flagUP, 1), a.lookup(false))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
		})
	}
}

func TestCredentialLookup(t *testing.T) {
	a := newSoftAuth(t, ES256)
	tests := []struct {
		name   string
		rawID  []byte
		lookup Lookup
		want   check
	}{
		{"not found", a.credID, func([]byte) (Credential, bool) { return Credential{}, false }, checkCredentialID},
		{"a row of another id", a.credID, func([]byte) (Credential, bool) {
			cred := a.credential(0, false)
			cred.ID = []byte("other")
			return cred, true
		}, checkCredentialID},
		{"empty rawId", nil, a.lookup(false), checkCredentialID},
		{"rawId over 1023 bytes", make([]byte, 1024), a.lookup(false), checkCredentialID},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			ch := beginGet(t, c, a, PurposeReauth, false)
			resp := a.assertion(ch, flagUP, 1)
			resp.RawID = tt.rawID
			_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, tt.lookup)
			wantCheck(t, err, tt.want)
		})
	}
}

// TestAllowedCredentials: an assertion may use only the passkeys its begin
// allowed (WebAuthn L3 §7.2 step 5). For every subject-bound purpose,
// another principal's passkey is refused, with a valid signature over this
// very challenge and even when the caller's Lookup finds it by id alone:
// the attack of knowing an operator's password and answering their second
// factor with one's own passkey.
func TestAllowedCredentials(t *testing.T) {
	victim := newSoftAuth(t, ES256)
	attacker := newSoftAuth(t, EdDSA)
	byIDAlone := func(id []byte) (Credential, bool) {
		for _, a := range []*softAuth{victim, attacker} {
			if bytes.Equal(id, a.credID) {
				return a.credential(0, false), true
			}
		}
		return Credential{}, false
	}
	bound := []Purpose{PurposeSecondFactor, PurposeReauth, PurposeRecoveryReset, PurposeHandoffReauth}
	unbound := []Purpose{PurposePasswordless, PurposeHandoffSignIn}
	tests := []struct {
		name     string
		purposes []Purpose
		signer   *softAuth
		allow    [][]byte
		want     check
	}{
		{"the bound principal's passkey", bound, victim, [][]byte{victim.credID}, ""},
		{"the bound principal's among several", bound, victim, [][]byte{[]byte("another-of-theirs"), victim.credID}, ""},
		{"another principal's passkey", bound, attacker, [][]byte{victim.credID}, checkCredentialNotAllowed},
		{"another principal's, the bound one having several", bound, attacker, [][]byte{[]byte("another-of-theirs"), victim.credID}, checkCredentialNotAllowed},
		{"an allowed id's prefix", bound, attacker, [][]byte{append(bytes.Clone(attacker.credID), 0)}, checkCredentialNotAllowed},
		{"sign-in with no list: any passkey", unbound, attacker, nil, ""},
		{"sign-in with a list: enforced", unbound, attacker, [][]byte{victim.credID}, checkCredentialNotAllowed},
		{"sign-in with a list: the listed one", unbound, victim, [][]byte{victim.credID}, ""},
	}
	for _, tt := range tests {
		for _, p := range tt.purposes {
			t.Run(tt.name+"/"+string(p), func(t *testing.T) {
				c, _ := newTestCeremonies(t)
				subj := subject
				if !p.needsSubject() {
					subj = ""
				}
				ch, err := c.BeginAssertion(p, subj, tt.allow, true)
				if err != nil {
					t.Fatal(err)
				}
				_, err = c.FinishAssertion(ch.ID, p, subj, tt.signer.assertion(ch, flagUP|flagUV, 1), byIDAlone)
				if tt.want == "" {
					if err != nil {
						t.Fatalf("refused by %q", checkOf(err))
					}
					return
				}
				wantCheck(t, err, tt.want)
			})
		}
	}
}

// TestChallengeLifetime: refused at exactly ChallengeLifetime on an
// injected clock, accepted just before.
func TestChallengeLifetime(t *testing.T) {
	tests := []struct {
		name  string
		after time.Duration
		want  check
	}{
		{"just before 5 minutes", ChallengeLifetime - time.Nanosecond, ""},
		{"at exactly 5 minutes", ChallengeLifetime, checkCeremonyExpired},
		{"after 5 minutes", ChallengeLifetime + time.Second, checkCeremonyExpired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := newSoftAuth(t, ES256)
			c, clock := newTestCeremonies(t)
			ch := beginGet(t, c, a, PurposeReauth, false)
			if !ch.Expires.Equal(testStart.Add(ChallengeLifetime)) {
				t.Fatalf("expires %v", ch.Expires)
			}
			clock.set(testStart.Add(tt.after))
			_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, a.assertion(ch, flagUP, 1), a.lookup(false))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
			// Spent too: back inside the lifetime it is gone.
			clock.set(testStart)
			_, err = c.FinishAssertion(ch.ID, PurposeReauth, subject, a.assertion(ch, flagUP, 1), a.lookup(false))
			wantCheck(t, err, checkCeremonyUnknown)
		})
	}
}

// TestSpentByFirstFinish: the first finish spends the ceremony whether it
// passes or fails, in either ceremony.
func TestSpentByFirstFinish(t *testing.T) {
	a := newSoftAuth(t, ES256)
	tests := []struct {
		name      string
		firstPass bool
		register  bool
	}{
		{"assertion that passed", true, false},
		{"assertion that failed", false, false},
		{"registration that passed", true, true},
		{"registration that failed", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			finish := func(ch Challenge, good bool) error {
				if tt.register {
					resp := a.registration(ch, regFlags)
					if !good {
						resp.RawID = []byte("wrong")
					}
					_, err := c.FinishRegistration(ch.ID, subject, resp)
					return err
				}
				resp := a.assertion(ch, flagUP, 1)
				if !good {
					resp.Signature[len(resp.Signature)-1] ^= 1
				}
				_, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, a.lookup(false))
				return err
			}
			var ch Challenge
			if tt.register {
				ch = beginReg(t, c)
			} else {
				ch = beginGet(t, c, a, PurposeReauth, false)
			}
			if err := finish(ch, tt.firstPass); (err == nil) != tt.firstPass {
				t.Fatalf("first finish: %v", err)
			}
			wantCheck(t, finish(ch, true), checkCeremonyUnknown)
		})
	}
}

// TestConcurrentFinishes: of many finishes of one ceremony at once, at
// most one succeeds. Run under -race.
func TestConcurrentFinishes(t *testing.T) {
	for _, register := range []bool{false, true} {
		name := "assertion"
		if register {
			name = "registration"
		}
		t.Run(name, func(t *testing.T) {
			a := newSoftAuth(t, EdDSA)
			c, _ := newTestCeremonies(t)
			var ch Challenge
			if register {
				ch = beginReg(t, c)
			} else {
				ch = beginGet(t, c, a, PurposeReauth, false)
			}
			reg := a.registration(ch, regFlags)
			get := a.assertion(ch, flagUP, 1)
			const n = 32
			var wg sync.WaitGroup
			var mu sync.Mutex
			wins := 0
			start := make(chan struct{})
			for range n {
				wg.Go(func() {
					<-start
					var err error
					if register {
						_, err = c.FinishRegistration(ch.ID, subject, reg)
					} else {
						_, err = c.FinishAssertion(ch.ID, PurposeReauth, subject, get, a.lookup(false))
					}
					if err == nil {
						mu.Lock()
						wins++
						mu.Unlock()
					}
				})
			}
			close(start)
			wg.Wait()
			if wins != 1 {
				t.Fatalf("%d finishes succeeded, want exactly 1", wins)
			}
		})
	}
}

// TestBinding: a ceremony begun for one purpose or subject is refused,
// and spent, when finished for another.
func TestBinding(t *testing.T) {
	a := newSoftAuth(t, ES256)
	tests := []struct {
		name                        string
		beginPurpose, finishPurpose Purpose
		beginSubject, finishSubject string
		register                    bool // begin a registration
		want                        check
	}{
		{"same purpose and subject", PurposeReauth, PurposeReauth, "p:1", "p:1", false, ""},
		{"another purpose", PurposeSecondFactor, PurposeReauth, "p:1", "p:1", false, checkPurpose},
		{"reauth as handoff reauth", PurposeReauth, PurposeHandoffReauth, "p:1", "p:1", false, checkPurpose},
		{"recovery reset as second factor", PurposeRecoveryReset, PurposeSecondFactor, "p:1", "p:1", false, checkPurpose},
		{"another subject", PurposeSecondFactor, PurposeSecondFactor, "login:a", "login:b", false, checkSubject},
		{"a subject's prefix", PurposeReauth, PurposeReauth, "p:12", "p:1", false, checkSubject},
		{"no subject for a bound one", PurposeReauth, PurposeReauth, "p:1", "", false, checkSubject},
		{"a registration finished as an assertion", PurposeRegister, PurposeReauth, "p:1", "p:1", true, checkCeremonyKind},
		{"an assertion finished with purpose register", PurposeReauth, PurposeRegister, "p:1", "p:1", false, checkCeremonyKind},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := newTestCeremonies(t)
			var ch Challenge
			var err error
			if tt.register {
				ch, err = c.BeginRegistration(tt.beginSubject, allAlgs, false)
			} else {
				ch, err = c.BeginAssertion(tt.beginPurpose, tt.beginSubject, allowFor(tt.beginPurpose, a), false)
			}
			if err != nil {
				t.Fatal(err)
			}
			resp := a.assertion(ch, flagUP|flagUV, 1)
			_, err = c.FinishAssertion(ch.ID, tt.finishPurpose, tt.finishSubject, resp, a.lookup(false))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused by %q", checkOf(err))
				}
				return
			}
			wantCheck(t, err, tt.want)
			// Spent: the right purpose and subject are refused now too.
			if tt.register {
				_, err = c.FinishRegistration(ch.ID, tt.beginSubject, a.registration(ch, regFlags))
			} else {
				_, err = c.FinishAssertion(ch.ID, tt.beginPurpose, tt.beginSubject, resp, a.lookup(false))
			}
			wantCheck(t, err, checkCeremonyUnknown)
		})
	}
	t.Run("an assertion finished as a registration", func(t *testing.T) {
		c, _ := newTestCeremonies(t)
		ch := beginGet(t, c, a, PurposeReauth, false)
		_, err := c.FinishRegistration(ch.ID, subject, a.registration(ch, regFlags))
		wantCheck(t, err, checkCeremonyKind)
	})
}

// TestLostOnRestart: ceremonies are in memory only.
func TestLostOnRestart(t *testing.T) {
	a := newSoftAuth(t, ES256)
	before, _ := newTestCeremonies(t)
	ch := beginGet(t, before, a, PurposeReauth, false)
	after, _ := newTestCeremonies(t) // the restarted server
	_, err := after.FinishAssertion(ch.ID, PurposeReauth, subject, a.assertion(ch, flagUP, 1), a.lookup(false))
	wantCheck(t, err, checkCeremonyUnknown)
}

func TestBegin(t *testing.T) {
	c, _ := newTestCeremonies(t)
	one := [][]byte{[]byte("credential-1")}
	tests := []struct {
		name  string
		begin func() (Challenge, error)
		want  check
	}{
		{"registration", func() (Challenge, error) { return c.BeginRegistration("p:1", []Algorithm{ES256}, false) }, ""},
		{"registration without a subject", func() (Challenge, error) { return c.BeginRegistration("", allAlgs, false) }, checkConfig},
		{"registration with no algorithms", func() (Challenge, error) { return c.BeginRegistration("p:1", nil, false) }, checkConfig},
		{"registration offering ES384", func() (Challenge, error) { return c.BeginRegistration("p:1", []Algorithm{ES256, -35}, false) }, checkConfig},
		{"registration offering one twice", func() (Challenge, error) { return c.BeginRegistration("p:1", []Algorithm{ES256, ES256}, false) }, checkConfig},
		{"assertion for register", func() (Challenge, error) { return c.BeginAssertion(PurposeRegister, "p:1", one, false) }, checkConfig},
		{"assertion for an unknown purpose", func() (Challenge, error) { return c.BeginAssertion("login", "p:1", one, false) }, checkConfig},
		{"second factor without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposeSecondFactor, "", one, false) }, checkConfig},
		{"reauth without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposeReauth, "", one, false) }, checkConfig},
		{"recovery reset without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposeRecoveryReset, "", one, false) }, checkConfig},
		{"hand-off reauth without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposeHandoffReauth, "", one, false) }, checkConfig},
		{"passwordless without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposePasswordless, "", nil, false) }, ""},
		{"hand-off sign-in without a subject", func() (Challenge, error) { return c.BeginAssertion(PurposeHandoffSignIn, "", nil, false) }, ""},
		{"passwordless with an allowed list", func() (Challenge, error) { return c.BeginAssertion(PurposePasswordless, "", one, false) }, ""},
		{"second factor allowing nothing", func() (Challenge, error) { return c.BeginAssertion(PurposeSecondFactor, "p:1", nil, false) }, checkConfig},
		{"reauth allowing nothing", func() (Challenge, error) { return c.BeginAssertion(PurposeReauth, "p:1", [][]byte{}, false) }, checkConfig},
		{"recovery reset allowing nothing", func() (Challenge, error) { return c.BeginAssertion(PurposeRecoveryReset, "p:1", nil, false) }, checkConfig},
		{"hand-off reauth allowing nothing", func() (Challenge, error) { return c.BeginAssertion(PurposeHandoffReauth, "p:1", nil, false) }, checkConfig},
		{"an empty allowed id", func() (Challenge, error) { return c.BeginAssertion(PurposeReauth, "p:1", [][]byte{{}}, false) }, checkConfig},
		{"an allowed id over 1023 bytes", func() (Challenge, error) {
			return c.BeginAssertion(PurposeReauth, "p:1", [][]byte{make([]byte, 1024)}, false)
		}, checkConfig},
		{"an allowed id of 1023 bytes", func() (Challenge, error) {
			return c.BeginAssertion(PurposeReauth, "p:1", [][]byte{make([]byte, 1023)}, false)
		}, ""},
		{"MaxAllowCredentials ids", func() (Challenge, error) {
			return c.BeginAssertion(PurposeReauth, "p:1", slices.Repeat(one, MaxAllowCredentials), false)
		}, ""},
		{"more than MaxAllowCredentials ids", func() (Challenge, error) {
			return c.BeginAssertion(PurposeReauth, "p:1", slices.Repeat(one, MaxAllowCredentials+1), false)
		}, checkConfig},
		{"passwordless with too many ids", func() (Challenge, error) {
			return c.BeginAssertion(PurposePasswordless, "", slices.Repeat(one, MaxAllowCredentials+1), false)
		}, checkConfig},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch, err := tt.begin()
			if tt.want != "" {
				wantCheck(t, err, tt.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(ch.Challenge) != 32 || ch.ID == "" {
				t.Fatalf("challenge %d bytes, id %q", len(ch.Challenge), ch.ID)
			}
		})
	}
	t.Run("challenges and ids differ", func(t *testing.T) {
		seen := map[string]bool{}
		for range 100 {
			ch, err := c.BeginAssertion(PurposeReauth, "p:1", one, false)
			if err != nil {
				t.Fatal(err)
			}
			if seen[ch.ID] || seen[string(ch.Challenge)] {
				t.Fatal("repeated")
			}
			seen[ch.ID], seen[string(ch.Challenge)] = true, true
		}
	})
	t.Run("config", func(t *testing.T) {
		for _, cfg := range []Config{{RPID: testRPID}, {Origin: testOrigin}} {
			_, err := New(cfg)
			wantCheck(t, err, checkConfig)
		}
	})
	t.Run("a failing random source", func(t *testing.T) {
		c, err := New(Config{RPID: testRPID, Origin: testOrigin, Rand: bytes.NewReader(nil), Logger: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.BeginAssertion(PurposeReauth, "p:1", one, false)
		wantCheck(t, err, checkRandom)
	})
}

// beginAny begins a ceremony of purpose p, with a subject and an allowed
// id where p needs them.
func beginAny(c *Ceremonies, p Purpose) (Challenge, error) {
	switch {
	case p == PurposeRegister:
		return c.BeginRegistration("p:1", allAlgs, false)
	case p.needsSubject():
		return c.BeginAssertion(p, "p:1", [][]byte{[]byte("credential-1")}, false)
	}
	return c.BeginAssertion(p, "", nil, false)
}

// TestCapacity: each pool refuses a begin once full, and only for its own
// purposes. Filling the pool of ceremonies with no subject, which anyone
// can begin, never refuses an operator's second factor, reauth, recovery
// reset, hand-off reauth or a registration; expired ceremonies are swept.
func TestCapacity(t *testing.T) {
	bound := []Purpose{PurposeRegister, PurposeSecondFactor, PurposeReauth, PurposeRecoveryReset, PurposeHandoffReauth}
	unbound := []Purpose{PurposePasswordless, PurposeHandoffSignIn}
	tests := []struct {
		name      string
		fill      Purpose
		max       int
		samePool  []Purpose
		otherPool []Purpose
	}{
		{"unbound pool full by passwordless", PurposePasswordless, MaxPendingUnbound, unbound, bound},
		{"unbound pool full by hand-off sign-in", PurposeHandoffSignIn, MaxPendingUnbound, unbound, bound},
		{"bound pool full by second factor", PurposeSecondFactor, MaxPending, bound, unbound},
		{"bound pool full by registrations", PurposeRegister, MaxPending, bound, unbound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, clock := newTestCeremonies(t)
			for range tt.max {
				if _, err := beginAny(c, tt.fill); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range tt.samePool {
				_, err := beginAny(c, p)
				wantCheck(t, err, checkCapacity)
			}
			for _, p := range tt.otherPool {
				if _, err := beginAny(c, p); err != nil {
					t.Fatalf("%s refused with the other pool full: %q", p, checkOf(err))
				}
			}
			// Everything begun so far expires; the next begin of each pool
			// sweeps its own.
			clock.set(testStart.Add(ChallengeLifetime))
			if _, err := beginAny(c, tt.fill); err != nil {
				t.Fatalf("after the sweep: %q", checkOf(err))
			}
			if _, err := beginAny(c, tt.otherPool[0]); err != nil {
				t.Fatalf("after the sweep: %q", checkOf(err))
			}
			if n := len(c.pending); n != 2 {
				t.Fatalf("%d pending after both sweeps, want 2", n)
			}
		})
	}
}

// TestCapacityQueueBounded: ceremonies finished behind a live one do not
// grow the sweep's queue without bound, and finishing frees a place.
func TestCapacityQueueBounded(t *testing.T) {
	c, _ := newTestCeremonies(t)
	if _, err := beginAny(c, PurposePasswordless); err != nil { // stays live at the front
		t.Fatal(err)
	}
	for range 10 * MaxPendingUnbound {
		ch, err := beginAny(c, PurposePasswordless)
		if err != nil {
			t.Fatalf("begin refused by %q", checkOf(err))
		}
		c.take(ch.ID)
	}
	pl := &c.pools[unboundPool]
	if pl.n != 1 || len(c.pending) != 1 {
		t.Fatalf("pool counts %d, map holds %d; want 1 and 1", pl.n, len(c.pending))
	}
	if q := len(pl.order) - pl.head; q >= 2*MaxPendingUnbound {
		t.Fatalf("queue holds %d entries, want under %d", q, 2*MaxPendingUnbound)
	}
}

// recordHandler keeps log records for TestRefusalLogged.
type recordHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r)
	return nil
}
func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

// TestRefusalLogged: every refusal is logged with its check and purpose,
// the error's text names nothing, and the log holds no subject, challenge
// or browser input.
func TestRefusalLogged(t *testing.T) {
	a := newSoftAuth(t, ES256)
	h := &recordHandler{}
	clock := &testClock{t: testStart}
	c, err := New(Config{RPID: testRPID, Origin: testOrigin, Now: clock.now, Logger: slog.New(h)})
	if err != nil {
		t.Fatal(err)
	}
	const secretSubject = "login:SECRET-PENDING-LOGIN-TOKEN"
	ch, err := c.BeginAssertion(PurposeSecondFactor, secretSubject, [][]byte{a.credID}, false)
	if err != nil {
		t.Fatal(err)
	}
	resp := a.assertion(ch, flagUP, 1)
	resp.ClientDataJSON = cdJSON(clientDataGet, b64(ch.Challenge), "https://evil.test", "")
	_, err = c.FinishAssertion(ch.ID, PurposeSecondFactor, secretSubject, resp, a.lookup(false))
	wantCheck(t, err, checkOrigin)
	if err.Error() != "webauthn: refused" {
		t.Fatalf("error text %q names its cause", err.Error())
	}
	if len(h.recs) != 1 {
		t.Fatalf("%d log records, want 1", len(h.recs))
	}
	attrs := map[string]string{}
	var all strings.Builder
	h.recs[0].Attrs(func(at slog.Attr) bool {
		attrs[at.Key] = at.Value.String()
		all.WriteString(at.Value.String())
		return true
	})
	if attrs["check"] != string(checkOrigin) || attrs["purpose"] != string(PurposeSecondFactor) {
		t.Fatalf("logged %v", attrs)
	}
	for _, leak := range []string{secretSubject, b64(ch.Challenge), ch.ID, "evil.test"} {
		if strings.Contains(all.String()+h.recs[0].Message, leak) {
			t.Fatalf("log record holds %q", leak)
		}
	}
	var e *Error
	if !errors.As(err, &e) || e.CounterRefused() {
		t.Fatal("CounterRefused true on an origin refusal")
	}
}

// TestRegistrationResultIsACopy: the verified result does not alias the
// caller's input.
func TestRegistrationResultIsACopy(t *testing.T) {
	a := newSoftAuth(t, ES256)
	c, _ := newTestCeremonies(t)
	ch := beginReg(t, c)
	resp := a.registration(ch, regFlags)
	reg, err := c.FinishRegistration(ch.ID, subject, resp)
	if err != nil {
		t.Fatal(err)
	}
	key := reg.PublicKey()
	for i := range resp.AttestationObject {
		resp.AttestationObject[i] = 0
	}
	resp.RawID[0] ^= 0xff
	if !bytes.Equal(reg.PublicKey(), key) || bytes.Equal(reg.CredentialID(), resp.RawID) {
		t.Fatal("result aliases the input")
	}
	if !bytes.Equal(key, a.cose()) {
		t.Fatal("stored key is not the key sent")
	}
}
