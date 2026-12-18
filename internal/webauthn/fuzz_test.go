package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// The fuzz targets CI runs with a time budget (PK1): CBOR (cbor_test.go),
// client data (clientdata_test.go), authenticator data, registration and
// assertion. Each holds: no panic, every error a refusal, and anything
// accepted passes checks made here independently of the code under test.

// fuzzSeed is the ceremony id and challenge every fuzzed ceremony gets, so
// a seed's client data stays valid across iterations.
var fuzzSeed = bytes.Repeat([]byte{0x5a}, idBytes+challengeBytes)

func fuzzCeremonies(t testing.TB) *Ceremonies {
	clock := &testClock{t: testStart}
	c, err := New(Config{RPID: testRPID, Origin: testOrigin, Now: clock.now, Rand: bytes.NewReader(fuzzSeed), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// fuzzAuths are one software authenticator per algorithm for the whole
// process, so seeds made by f.Add verify inside the fuzz function.
var fuzzAuths = sync.OnceValue(func() map[Algorithm]*softAuth {
	out := map[Algorithm]*softAuth{}
	for _, alg := range allAlgs {
		a, err := makeSoftAuth(alg)
		if err != nil {
			panic(err)
		}
		out[alg] = a
	}
	return out
})

func FuzzAuthData(f *testing.F) {
	a := newSoftAuth(f, ES256)
	rp := rpIDHash(testRPID)
	ext := encodeCBOR(cborMapItem(cborPair{cborTextItem("credProtect"), cborIntItem(2)}))
	f.Add(authDataBytes(rp, flagUP, 1, nil, nil), false)
	f.Add(authDataBytes(rp, flagUP|flagED, 1, nil, ext), false)
	f.Add(authDataBytes(rp, flagUP|flagAT, 0, attestedData(a.credID, a.cose()), nil), true)
	f.Add(authDataBytes(rp, flagUP|flagAT|flagED, 0, attestedData(a.credID, a.cose()), ext), true)
	f.Fuzz(func(t *testing.T, raw []byte, registration bool) {
		ad, err := parseAuthData(raw, registration)
		if err != nil {
			if !isRefusal(err) {
				t.Fatalf("not a refusal: %v", err)
			}
			return
		}
		if len(raw) < minAuthData || !bytes.Equal(ad.rpIDHash, raw[:32]) || ad.flags != raw[32] {
			t.Fatal("header misread")
		}
		if registration {
			if ad.flags&flagAT == 0 || ad.key == nil || len(ad.credentialID) == 0 || len(ad.credentialID) > maxCredentialIDLength {
				t.Fatalf("registration accepted without well-formed attested data")
			}
			if _, err := parseCOSEKey(ad.publicKey); err != nil {
				t.Fatal("accepted public key does not parse alone")
			}
		} else if ad.flags&flagAT != 0 || ad.key != nil {
			t.Fatal("assertion accepted with attested data")
		}
		if ad.flags&flagED == 0 && !registration && len(raw) != minAuthData {
			t.Fatal("trailing bytes accepted")
		}
	})
}

func FuzzRegistration(f *testing.F) {
	for _, alg := range allAlgs {
		a := fuzzAuths()[alg]
		c := fuzzCeremonies(f)
		ch, err := c.BeginRegistration(subject, allAlgs, false)
		if err != nil {
			f.Fatal(err)
		}
		resp := a.registration(ch, regFlags)
		f.Add(resp.ClientDataJSON, resp.AttestationObject)
	}
	credID := fuzzAuths()[ES256].credID
	f.Fuzz(func(t *testing.T, clientData, attObj []byte) {
		c := fuzzCeremonies(t)
		ch, err := c.BeginRegistration(subject, allAlgs, false)
		if err != nil {
			t.Fatal(err)
		}
		// The rawId is fixed; the fuzzer may still find the other
		// authenticators' attested ids refused against it.
		reg, err := c.FinishRegistration(ch.ID, subject, RegistrationResponse{RawID: credID, ClientDataJSON: clientData, AttestationObject: attObj})
		if err != nil {
			if !isRefusal(err) {
				t.Fatalf("not a refusal: %v", err)
			}
			return
		}
		// Independent checks of what was accepted.
		if !bytes.Equal(reg.CredentialID(), credID) || !reg.Algorithm().supported() {
			t.Fatal("accepted a registration of another credential or algorithm")
		}
		if !bytes.Contains(clientData, []byte(`"`+b64(ch.Challenge)+`"`)) || !bytes.Contains(clientData, []byte(clientDataCreate)) {
			t.Fatal("accepted client data without this ceremony's challenge and type")
		}
		if !bytes.Contains(attObj, rpIDHash(testRPID)) || !bytes.Contains(attObj, []byte("none")) {
			t.Fatal("accepted an attestation object without the RP ID hash or fmt none")
		}
	})
}

func FuzzAssertion(f *testing.F) {
	for i, alg := range allAlgs {
		a := fuzzAuths()[alg]
		c := fuzzCeremonies(f)
		ch, err := c.BeginAssertion(PurposeReauth, subject, [][]byte{a.credID}, false)
		if err != nil {
			f.Fatal(err)
		}
		resp := a.assertion(ch, flagUP|flagUV, 1)
		f.Add(uint8(i), resp.ClientDataJSON, resp.AuthenticatorData, resp.Signature)
		cd := cdJSON(clientDataGet, b64(ch.Challenge), testOrigin, `,"other_keys_can_be_added_here":"x"`)
		resp = a.signed(authDataBytes(rpIDHash(testRPID), flagUP|flagBE|flagBS, 2, nil, nil), cd)
		f.Add(uint8(i), resp.ClientDataJSON, resp.AuthenticatorData, resp.Signature)
	}
	f.Fuzz(func(t *testing.T, which uint8, clientData, authData, sig []byte) {
		alg := allAlgs[int(which)%len(allAlgs)]
		a := fuzzAuths()[alg]
		c := fuzzCeremonies(t)
		ch, err := c.BeginAssertion(PurposeReauth, subject, [][]byte{a.credID}, false)
		if err != nil {
			t.Fatal(err)
		}
		resp := AssertionResponse{RawID: a.credID, ClientDataJSON: clientData, AuthenticatorData: authData, Signature: sig, UserHandle: a.userHandle}
		cred := a.credential(0, len(authData) > 32 && authData[32]&flagBE != 0)
		as, err := c.FinishAssertion(ch.ID, PurposeReauth, subject, resp, func([]byte) (Credential, bool) { return cred, true })
		if err != nil {
			if !isRefusal(err) {
				t.Fatalf("not a refusal: %v", err)
			}
			return
		}
		// Independent checks: the signature verifies with the standard
		// library's own parsers, and the signed data is this ceremony's.
		h := sha256.Sum256(clientData)
		msg := append(append([]byte{}, authData...), h[:]...)
		digest := sha256.Sum256(msg)
		var ok bool
		switch alg {
		case ES256:
			ok = ecdsa.VerifyASN1(&a.ec.PublicKey, digest[:], sig)
		case EdDSA:
			ok = ed25519.Verify(a.ed.Public().(ed25519.PublicKey), msg, sig)
		case RS256:
			ok = rsa.VerifyPKCS1v15(&a.rsa.PublicKey, crypto.SHA256, digest[:], sig) == nil
		}
		if !ok {
			t.Fatal("accepted a signature the standard library refuses")
		}
		if !bytes.Equal(authData[:32], rpIDHash(testRPID)) || authData[32]&flagUP == 0 {
			t.Fatal("accepted authenticator data of another RP or without user presence")
		}
		if !strings.Contains(string(clientData), b64(ch.Challenge)) || !strings.Contains(string(clientData), clientDataGet) {
			t.Fatal("accepted client data without this ceremony's challenge and type")
		}
		if _, to, _ := as.CounterUpdate(); to != sigCount(authData) {
			t.Fatal("counter misread")
		}
	})
}

func sigCount(ad []byte) uint32 {
	return uint32(ad[33])<<24 | uint32(ad[34])<<16 | uint32(ad[35])<<8 | uint32(ad[36])
}
