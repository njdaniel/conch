package webauthn

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// The relying party every synthetic test runs as.
const (
	testRPID   = "chat.conch.example"
	testOrigin = "https://chat.conch.example"
)

var testStart = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

// testClock is an injected clock tests move by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func newTestCeremonies(t testing.TB) (*Ceremonies, *testClock) {
	t.Helper()
	clock := &testClock{t: testStart}
	c, err := New(Config{RPID: testRPID, Origin: testOrigin, Now: clock.now, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return c, clock
}

// wantCheck asserts err is a refusal by check want.
func wantCheck(t testing.TB, err error, want check) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("got %v, want a refusal by %q", err, want)
	}
	if e.check != want {
		t.Fatalf("refused by %q, want %q", e.check, want)
	}
}

// allowFor is the allowCredentials a caller gives for p: a's passkey for a
// subject-bound purpose, none (any passkey) for the others.
func allowFor(p Purpose, a *softAuth) [][]byte {
	if !p.needsSubject() {
		return nil
	}
	return [][]byte{a.credID}
}

// checkOf names the check that refused err, for failure messages.
func checkOf(err error) check {
	var e *Error
	if errors.As(err, &e) {
		return e.check
	}
	return check("not a refusal: " + err.Error())
}

// isRefusal reports whether err is the package's one error type.
func isRefusal(err error) bool {
	var e *Error
	return errors.As(err, &e)
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// rsaTestKey is made once: generating RSA keys is slow.
var rsaTestKey = sync.OnceValue(func() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
})

// softAuth is a software authenticator with one synthetic credential.
type softAuth struct {
	alg        Algorithm
	ec         *ecdsa.PrivateKey
	ed         ed25519.PrivateKey
	rsa        *rsa.PrivateKey
	credID     []byte
	userHandle []byte
}

func newSoftAuth(t testing.TB, alg Algorithm) *softAuth {
	t.Helper()
	a, err := makeSoftAuth(alg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func makeSoftAuth(alg Algorithm) (*softAuth, error) {
	a := &softAuth{alg: alg, credID: make([]byte, 32), userHandle: make([]byte, 32)}
	if _, err := io.ReadFull(rand.Reader, a.credID); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(rand.Reader, a.userHandle); err != nil {
		return nil, err
	}
	var err error
	switch alg {
	case ES256:
		a.ec, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case EdDSA:
		_, a.ed, err = ed25519.GenerateKey(rand.Reader)
	case RS256:
		a.rsa = rsaTestKey()
	default:
		err = fmt.Errorf("no soft key for %d", alg)
	}
	return a, err
}

// coseItem is the credential's public key as a COSE_Key map.
func (a *softAuth) coseItem() cborItem {
	switch a.alg {
	case ES256:
		pt, err := a.ec.PublicKey.Bytes() // 0x04 | x | y
		if err != nil {
			panic(err)
		}
		return cborMapItem(
			cborPair{cborIntItem(coseKty), cborIntItem(ktyEC2)},
			cborPair{cborIntItem(coseAlg), cborIntItem(int64(ES256))},
			cborPair{cborIntItem(coseCrv), cborIntItem(crvP256)},
			cborPair{cborIntItem(coseX), cborBytesItem(pt[1:33])},
			cborPair{cborIntItem(coseY), cborBytesItem(pt[33:])},
		)
	case EdDSA:
		return cborMapItem(
			cborPair{cborIntItem(coseKty), cborIntItem(ktyOKP)},
			cborPair{cborIntItem(coseAlg), cborIntItem(int64(EdDSA))},
			cborPair{cborIntItem(coseCrv), cborIntItem(crvEd25519)},
			cborPair{cborIntItem(coseX), cborBytesItem(a.ed.Public().(ed25519.PublicKey))},
		)
	default:
		return rsaCOSE(a.rsa.N.Bytes(), rsaExponent)
	}
}

func rsaCOSE(n, e []byte) cborItem {
	return cborMapItem(
		cborPair{cborIntItem(coseKty), cborIntItem(ktyRSA)},
		cborPair{cborIntItem(coseAlg), cborIntItem(int64(RS256))},
		cborPair{cborIntItem(coseCrv), cborBytesItem(n)},
		cborPair{cborIntItem(coseX), cborBytesItem(e)},
	)
}

func (a *softAuth) cose() []byte { return encodeCBOR(a.coseItem()) }

// sign signs msg as the authenticator does: the message is
// authenticatorData || SHA-256(clientDataJSON).
func (a *softAuth) sign(msg []byte) []byte {
	digest := sha256.Sum256(msg)
	var sig []byte
	var err error
	switch a.alg {
	case ES256:
		sig, err = ecdsa.SignASN1(rand.Reader, a.ec, digest[:])
	case EdDSA:
		sig = ed25519.Sign(a.ed, msg)
	default:
		sig, err = rsa.SignPKCS1v15(rand.Reader, a.rsa, crypto.SHA256, digest[:])
	}
	if err != nil {
		panic(err)
	}
	return sig
}

// clientDataJSON is client data as Chrome writes it, for testOrigin.
func clientDataJSON(typ string, challenge []byte) []byte {
	return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q,"crossOrigin":false}`, typ, b64(challenge), testOrigin)
}

func rpIDHash(rpID string) []byte {
	h := sha256.Sum256([]byte(rpID))
	return h[:]
}

// authDataBytes lays out authenticator data; attested and ext are appended
// as given, and the flags are not derived from them.
func authDataBytes(rpHash []byte, flags byte, count uint32, attested, ext []byte) []byte {
	out := append([]byte{}, rpHash...)
	out = append(out, flags)
	out = binary.BigEndian.AppendUint32(out, count)
	out = append(out, attested...)
	return append(out, ext...)
}

func attestedData(credID, cose []byte) []byte {
	out := make([]byte, 16)                                       // a zero AAGUID, as authenticators send under attestation "none"
	out = binary.BigEndian.AppendUint16(out, uint16(len(credID))) //nolint:gosec // test ids are at most 1024 bytes
	out = append(out, credID...)
	return append(out, cose...)
}

func attestationObject(format string, stmt cborItem, authData []byte) []byte {
	return encodeCBOR(cborMapItem(
		cborPair{cborTextItem("fmt"), cborTextItem(format)},
		cborPair{cborTextItem("attStmt"), stmt},
		cborPair{cborTextItem("authData"), cborBytesItem(authData)},
	))
}

func emptyMap() cborItem { return cborMapItem() }

// regFlags and getFlags are what a user-verifying, device-bound
// authenticator sets.
const (
	regFlags = flagUP | flagUV | flagAT
	getFlags = flagUP | flagUV
)

// registration builds a valid registration response for ch with flags.
func (a *softAuth) registration(ch Challenge, flags byte) RegistrationResponse {
	ad := authDataBytes(rpIDHash(testRPID), flags, 0, attestedData(a.credID, a.cose()), nil)
	return RegistrationResponse{
		RawID:             a.credID,
		ClientDataJSON:    clientDataJSON(clientDataCreate, ch.Challenge),
		AttestationObject: attestationObject("none", emptyMap(), ad),
	}
}

// assertion builds a valid, signed assertion response for ch.
func (a *softAuth) assertion(ch Challenge, flags byte, count uint32) AssertionResponse {
	ad := authDataBytes(rpIDHash(testRPID), flags, count, nil, nil)
	cd := clientDataJSON(clientDataGet, ch.Challenge)
	return a.signed(ad, cd)
}

// signed builds an assertion response over the given parts, signed.
func (a *softAuth) signed(authData, clientData []byte) AssertionResponse {
	h := sha256.Sum256(clientData)
	msg := append(append([]byte{}, authData...), h[:]...)
	return AssertionResponse{
		RawID:             a.credID,
		ClientDataJSON:    clientData,
		AuthenticatorData: authData,
		Signature:         a.sign(msg),
		UserHandle:        a.userHandle,
	}
}

// credential is the stored passkey row for a.
func (a *softAuth) credential(count uint32, be bool) Credential {
	return Credential{ID: a.credID, PublicKey: a.cose(), SignCount: count, BackupEligible: be, UserHandle: a.userHandle}
}

// lookup finds a's passkey, stored with a counter of 0 and BE be.
func (a *softAuth) lookup(be bool) Lookup {
	cred := a.credential(0, be)
	return func([]byte) (Credential, bool) { return cred, true }
}

var allAlgs = []Algorithm{ES256, EdDSA, RS256}

func algName(a Algorithm) string {
	switch a {
	case ES256:
		return "ES256"
	case EdDSA:
		return "EdDSA"
	case RS256:
		return "RS256"
	}
	return fmt.Sprint(int64(a))
}
