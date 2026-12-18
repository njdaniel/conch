// Package passkeysdiff runs one set of WebAuthn ceremonies through two
// verifiers, Conch's internal/webauthn and github.com/go-webauthn/webauthn,
// and requires: whatever go-webauthn refuses, internal/webauthn refuses
// (design docs/design/passkeys.md §8.3, condition 3). internal/webauthn may
// refuse more; it is meant to be the stricter of the two.
//
// The ceremonies are the recorded ones in internal/webauthn/testdata/
// recorded/ and synthetic ones made here, each with its mutations: every
// byte of every field with a bit flipped, truncations and appended bytes,
// and rebuilt variants (client data members, flags, RP ID hashes, counters,
// attestation formats, algorithms, user handles), re-signed where this test
// holds the key so they reach the checks past the signature.
package passkeysdiff

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	gw "github.com/go-webauthn/webauthn/webauthn"

	cw "github.com/njdaniel/conch/internal/webauthn"
)

const subject = "principal:1"

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func clone(b []byte) []byte { return append([]byte(nil), b...) }

// regInput is one registration: the relying party, what the ceremony
// offered, and the browser's response.
type regInput struct {
	name          string
	rpID, origin  string
	challenge     []byte
	algs          []cw.Algorithm
	uv            bool
	userHandle    []byte
	rawID         []byte
	clientData    []byte
	attestation   []byte
	authenticator string // for the report
}

// getInput is one assertion against a stored credential.
type getInput struct {
	name                   string
	rpID, origin           string
	challenge              []byte
	uv                     bool
	userHandle             []byte // the principal's
	rawID, clientData      []byte
	authData, signature    []byte
	responseUserHandle     []byte
	storedOurs             cw.Credential
	storedTheirs           gw.Credential
	authenticator, purpose string
}

// ---- the two verifiers ----

func oursRegister(in regInput) (*cw.Registration, error) {
	c, err := cw.New(cw.Config{RPID: in.rpID, Origin: in.origin, Rand: bytes.NewReader(append(make([]byte, 16), in.challenge...)), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return nil, err
	}
	ch, err := c.BeginRegistration(subject, in.algs, in.uv)
	if err != nil {
		return nil, err
	}
	return c.FinishRegistration(ch.ID, subject, cw.RegistrationResponse{RawID: in.rawID, ClientDataJSON: in.clientData, AttestationObject: in.attestation})
}

func oursAssert(in getInput) error {
	c, err := cw.New(cw.Config{RPID: in.rpID, Origin: in.origin, Rand: bytes.NewReader(append(make([]byte, 16), in.challenge...)), Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		return err
	}
	ch, err := c.BeginAssertion(cw.PurposeSecondFactor, subject, [][]byte{in.storedOurs.ID}, in.uv)
	if err != nil {
		return err
	}
	_, err = c.FinishAssertion(ch.ID, cw.PurposeSecondFactor, subject, cw.AssertionResponse{
		RawID: in.rawID, ClientDataJSON: in.clientData, AuthenticatorData: in.authData, Signature: in.signature, UserHandle: in.responseUserHandle,
	}, func(id []byte) (cw.Credential, bool) { return in.storedOurs, bytes.Equal(id, in.storedOurs.ID) })
	return err
}

type user struct {
	id    []byte
	creds []gw.Credential
}

func (u user) WebAuthnID() []byte                   { return u.id }
func (u user) WebAuthnName() string                 { return "diff" }
func (u user) WebAuthnDisplayName() string          { return "diff" }
func (u user) WebAuthnCredentials() []gw.Credential { return u.creds }

func theirs(rpID, origin string) (*gw.WebAuthn, error) {
	return gw.New(&gw.Config{RPID: rpID, RPDisplayName: "Conch", RPOrigins: []string{origin}})
}

func uvRequirement(uv bool) protocol.UserVerificationRequirement {
	if uv {
		return protocol.VerificationRequired
	}
	return protocol.VerificationPreferred
}

func theirsRegister(in regInput) (*gw.Credential, error) {
	w, err := theirs(in.rpID, in.origin)
	if err != nil {
		return nil, err
	}
	var params []protocol.CredentialParameter
	for _, a := range in.algs {
		params = append(params, protocol.CredentialParameter{Type: protocol.PublicKeyCredentialType, Algorithm: webauthncose.COSEAlgorithmIdentifier(a)})
	}
	session := gw.SessionData{
		Challenge: b64(in.challenge), RelyingPartyID: in.rpID, UserID: in.userHandle,
		Expires: time.Now().Add(5 * time.Minute), UserVerification: uvRequirement(in.uv), CredParams: params,
	}
	body, err := json.Marshal(map[string]any{
		"id": b64(in.rawID), "rawId": b64(in.rawID), "type": "public-key",
		"response":               map[string]any{"clientDataJSON": b64(in.clientData), "attestationObject": b64(in.attestation)},
		"clientExtensionResults": map[string]any{},
	})
	if err != nil {
		return nil, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body)
	if err != nil {
		return nil, err
	}
	return w.CreateCredential(user{id: in.userHandle}, session, parsed)
}

func theirsAssert(in getInput) error {
	w, err := theirs(in.rpID, in.origin)
	if err != nil {
		return err
	}
	session := gw.SessionData{
		Challenge: b64(in.challenge), RelyingPartyID: in.rpID, UserID: in.userHandle,
		AllowedCredentialIDs: [][]byte{in.storedTheirs.ID},
		Expires:              time.Now().Add(5 * time.Minute), UserVerification: uvRequirement(in.uv),
	}
	resp := map[string]any{"clientDataJSON": b64(in.clientData), "authenticatorData": b64(in.authData), "signature": b64(in.signature)}
	if len(in.responseUserHandle) > 0 {
		resp["userHandle"] = b64(in.responseUserHandle)
	}
	body, err := json.Marshal(map[string]any{
		"id": b64(in.rawID), "rawId": b64(in.rawID), "type": "public-key", "response": resp, "clientExtensionResults": map[string]any{},
	})
	if err != nil {
		return err
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		return err
	}
	_, err = w.ValidateLogin(user{id: in.userHandle, creds: []gw.Credential{in.storedTheirs}}, session, parsed)
	return err
}

// ---- the tally ----

type tally struct {
	cases, bothAccept, bothRefuse, onlyOursRefuses int
	family                                         map[string]int // only-ours refusals by mutation family
	violations                                     []string
}

func newTally() *tally { return &tally{family: map[string]int{}} }

// add counts one case. family groups the cases only internal/webauthn
// refused, for the report: the mutation's kind, or the base's own refusal
// when internal/webauthn refused the unmutated base (another attestation
// format), which then decides every variant of it.
func (t *tally) add(name, family string, oursErr, theirsErr error) {
	t.cases++
	switch {
	case oursErr == nil && theirsErr == nil:
		t.bothAccept++
	case oursErr != nil && theirsErr != nil:
		t.bothRefuse++
	case oursErr != nil:
		t.onlyOursRefuses++
		t.family[family]++
	default:
		t.violations = append(t.violations, fmt.Sprintf("%s: go-webauthn refused (%v), internal/webauthn accepted", name, theirsErr))
	}
}

// familyOf is a mutation name without its byte or bit position.
func familyOf(mutation string) string {
	field, kind, _ := strings.Cut(mutation, "/")
	for _, k := range []string{"flip", "truncate", "append"} {
		if strings.HasPrefix(kind, k) {
			return field + "/" + k
		}
	}
	return mutation
}

func (t *tally) report(tb testing.TB, what string) {
	tb.Helper()
	tb.Logf("%s: %d cases: %d accepted by both, %d refused by both, %d refused only by internal/webauthn, %d refused only by go-webauthn",
		what, t.cases, t.bothAccept, t.bothRefuse, t.onlyOursRefuses, len(t.violations))
	var fams []string
	for f := range t.family {
		fams = append(fams, f)
	}
	sort.Strings(fams)
	for _, f := range fams {
		tb.Logf("  refused only by internal/webauthn: %-40s %d", f, t.family[f])
	}
	for _, v := range t.violations {
		tb.Error(v)
	}
}

// ---- mutations ----

// byteMutations: every byte with its low and high bit flipped, some
// truncations, and appended bytes.
func byteMutations(field string, b []byte) map[string][]byte {
	out := map[string][]byte{}
	for i := range b {
		for _, bit := range []byte{0x01, 0x80} {
			m := clone(b)
			m[i] ^= bit
			out[fmt.Sprintf("%s/flip%d", field, i*8+bitIndex(bit))] = m
		}
	}
	for _, n := range []int{0, 1, len(b) / 2, len(b) - 1} {
		if n >= 0 && n < len(b) {
			out[fmt.Sprintf("%s/truncate%d", field, n)] = clone(b[:n])
		}
	}
	for _, tail := range []string{"\x00", "\xff", " ", "x"} {
		out[fmt.Sprintf("%s/append%x", field, tail)] = append(clone(b), tail...)
	}
	return out
}

func bitIndex(bit byte) int {
	if bit == 0x80 {
		return 7
	}
	return 0
}

// clientDataVariants rebuilds client data for a ceremony type around the
// given challenge and origin, one member wrong at a time.
func clientDataVariants(typ string, challenge []byte, origin string) map[string][]byte {
	ch := b64(challenge)
	cd := func(t, c, o, extra string) []byte {
		return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q%s}`, t, c, o, extra)
	}
	other := "webauthn.get"
	if typ == other {
		other = "webauthn.create"
	}
	host := strings.TrimPrefix(origin, "https://")
	host = strings.TrimPrefix(host, "http://")
	scheme := strings.TrimSuffix(origin, host)
	out := map[string][]byte{
		"clientdata/valid-rebuilt":        cd(typ, ch, origin, ""),
		"clientdata/type-other-ceremony":  cd(other, ch, origin, ""),
		"clientdata/type-upper":           cd(strings.ToUpper(typ), ch, origin, ""),
		"clientdata/type-empty":           cd("", ch, origin, ""),
		"clientdata/challenge-other":      cd(typ, b64(bytes.Repeat([]byte{9}, 32)), origin, ""),
		"clientdata/challenge-padded":     cd(typ, base64.URLEncoding.EncodeToString(challenge), origin, ""),
		"clientdata/challenge-std":        cd(typ, base64.RawStdEncoding.EncodeToString(challenge), origin, ""),
		"clientdata/challenge-truncated":  cd(typ, ch[:len(ch)-1], origin, ""),
		"clientdata/challenge-empty":      cd(typ, "", origin, ""),
		"clientdata/origin-port":          cd(typ, ch, origin+":8443", ""),
		"clientdata/origin-443":           cd(typ, ch, origin+":443", ""),
		"clientdata/origin-upper":         cd(typ, ch, strings.ToUpper(origin), ""),
		"clientdata/origin-dot":           cd(typ, ch, origin+".", ""),
		"clientdata/origin-slash":         cd(typ, ch, origin+"/", ""),
		"clientdata/origin-http":          cd(typ, ch, "http://"+host, ""),
		"clientdata/origin-https":         cd(typ, ch, "https://"+host, ""),
		"clientdata/origin-child":         cd(typ, ch, scheme+"a."+host, ""),
		"clientdata/origin-suffix":        cd(typ, ch, origin+".evil.test", ""),
		"clientdata/origin-prefix":        cd(typ, ch, scheme+"evil"+host, ""),
		"clientdata/origin-null":          cd(typ, ch, "null", ""),
		"clientdata/origin-android":       cd(typ, ch, "android:apk-key-hash:aGVsbG8", ""),
		"clientdata/origin-empty":         cd(typ, ch, "", ""),
		"clientdata/crossorigin-true":     cd(typ, ch, origin, `,"crossOrigin":true`),
		"clientdata/crossorigin-false":    cd(typ, ch, origin, `,"crossOrigin":false`),
		"clientdata/crossorigin-string":   cd(typ, ch, origin, `,"crossOrigin":"true"`),
		"clientdata/toporigin":            cd(typ, ch, origin, `,"topOrigin":"`+origin+`"`),
		"clientdata/toporigin-cross":      cd(typ, ch, origin, `,"crossOrigin":true,"topOrigin":"https://evil.test"`),
		"clientdata/tokenbinding-present": cd(typ, ch, origin, `,"tokenBinding":{"status":"present","id":"AAAA"}`),
		"clientdata/tokenbinding-bad":     cd(typ, ch, origin, `,"tokenBinding":{"status":"maybe"}`),
		"clientdata/tokenbinding-null":    cd(typ, ch, origin, `,"tokenBinding":null`),
		"clientdata/duplicate-type":       cd(typ, ch, origin, `,"type":"`+typ+`"`),
		"clientdata/duplicate-origin":     cd(typ, ch, origin, `,"origin":"https://evil.test"`),
		"clientdata/wrongcase-type":       cd(typ, ch, origin, `,"Type":"`+other+`"`),
		"clientdata/wrongcase-origin":     cd(typ, ch, origin, `,"ORIGIN":"https://evil.test"`),
		"clientdata/unknown-member":       cd(typ, ch, origin, `,"other_keys_can_be_added_here":"x"`),
		"clientdata/invalid-utf8":         cd(typ, ch, origin, ",\"x\":\"\xff\""),
		"clientdata/trailing-data":        append(cd(typ, ch, origin, ""), 'x'),
		"clientdata/trailing-space":       append(cd(typ, ch, origin, ""), ' '),
		"clientdata/leading-space":        append([]byte(" "), cd(typ, ch, origin, "")...),
		"clientdata/not-object":           []byte(`["` + typ + `"]`),
		"clientdata/type-missing":         fmt.Appendf(nil, `{"challenge":%q,"origin":%q}`, ch, origin),
		"clientdata/challenge-missing":    fmt.Appendf(nil, `{"type":%q,"origin":%q}`, typ, origin),
		"clientdata/origin-missing":       fmt.Appendf(nil, `{"type":%q,"challenge":%q}`, typ, ch),
	}
	return out
}

// authDataVariants rewrites authenticator data one field at a time. ad is
// valid; rpID is the relying party's.
func authDataVariants(ad []byte, rpID, origin string, registration bool) map[string][]byte {
	out := map[string][]byte{}
	set := func(name string, f func(m []byte) []byte) { out["authdata/"+name] = f(clone(ad)) }
	hash := func(s string) []byte { h := sha256.Sum256([]byte(s)); return h[:] }
	parent := rpID
	if i := strings.Index(rpID, "."); i >= 0 {
		parent = rpID[i+1:]
	}
	set("rpidhash-parent", func(m []byte) []byte { copy(m, hash(parent)); return m })
	set("rpidhash-origin", func(m []byte) []byte { copy(m, hash(origin)); return m })
	set("rpidhash-appid", func(m []byte) []byte { copy(m, hash(origin+"/u2f-app-id.json")); return m })
	set("rpidhash-upper", func(m []byte) []byte { copy(m, hash(strings.ToUpper(rpID))); return m })
	set("rpidhash-zero", func(m []byte) []byte { copy(m, make([]byte, 32)); return m })
	for _, f := range []struct {
		name string
		set  byte
		clr  byte
	}{
		{"flags-up-clear", 0, 0x01},
		{"flags-uv-clear", 0, 0x04},
		{"flags-uv-set", 0x04, 0},
		{"flags-be-set", 0x08, 0},
		{"flags-be-clear", 0, 0x08},
		{"flags-bs-set", 0x10, 0},
		{"flags-bs-set-be-clear", 0x10, 0x08},
		{"flags-rfu1-set", 0x02, 0},
		{"flags-rfu2-set", 0x20, 0},
		{"flags-at-toggle", 0, 0},
		{"flags-ed-set", 0x80, 0},
	} {
		set(f.name, func(m []byte) []byte {
			if f.name == "flags-at-toggle" {
				m[32] ^= 0x40
				return m
			}
			m[32] = m[32]&^f.clr | f.set
			return m
		})
	}
	for _, c := range []uint32{0, 1, 2, 1<<32 - 1} {
		set(fmt.Sprintf("counter%d", c), func(m []byte) []byte { binary.BigEndian.PutUint32(m[33:37], c); return m })
	}
	set("short36", func(m []byte) []byte { return m[:36] })
	set("trailing-zero", func(m []byte) []byte { return append(m, 0) })
	set("ed-with-map", func(m []byte) []byte {
		m[32] |= 0x80
		ext, _ := webauthncbor.Marshal(map[string]any{"credProtect": 2})
		return append(m, ext...)
	})
	set("ed-with-int-key", func(m []byte) []byte { m[32] |= 0x80; return append(m, 0xa1, 0x01, 0x02) })
	set("ed-with-array", func(m []byte) []byte { m[32] |= 0x80; return append(m, 0x81, 0x00) })
	set("ed-with-empty-map", func(m []byte) []byte { m[32] |= 0x80; return append(m, 0xa0) })
	set("map-without-ed", func(m []byte) []byte {
		ext, _ := webauthncbor.Marshal(map[string]any{"credProtect": 2})
		return append(m, ext...)
	})
	if registration && len(ad) > 55 {
		set("credid-length-plus-one", func(m []byte) []byte {
			binary.BigEndian.PutUint16(m[53:55], binary.BigEndian.Uint16(m[53:55])+1)
			return m
		})
		set("credid-length-1024", func(m []byte) []byte { binary.BigEndian.PutUint16(m[53:55], 1024); return m })
		set("credid-length-zero", func(m []byte) []byte { binary.BigEndian.PutUint16(m[53:55], 0); return m })
		set("attested-only-aaguid", func(m []byte) []byte { return m[:53] })
	}
	return out
}

func attestationObject(format string, stmt map[string]any, authData []byte) []byte {
	b, err := webauthncbor.Marshal(map[string]any{"fmt": format, "attStmt": stmt, "authData": authData})
	if err != nil {
		panic(err)
	}
	return b
}

// authDataOf reads authData out of a valid attestation object.
func authDataOf(t *testing.T, att []byte) []byte {
	t.Helper()
	var obj struct {
		AuthData []byte `cbor:"authData"`
	}
	if err := webauthncbor.Unmarshal(att, &obj); err != nil {
		t.Fatalf("attestation object: %v", err)
	}
	return obj.AuthData
}

// ---- synthetic authenticators ----

type signer struct {
	alg        cw.Algorithm
	ec         *ecdsa.PrivateKey
	ed         ed25519.PrivateKey
	rsa        *rsa.PrivateKey
	credID     []byte
	userHandle []byte
}

func newSigner(t *testing.T, alg cw.Algorithm) *signer {
	t.Helper()
	s := &signer{alg: alg, credID: random(t, 32), userHandle: random(t, 32)}
	var err error
	switch alg {
	case cw.ES256:
		s.ec, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case cw.EdDSA:
		_, s.ed, err = ed25519.GenerateKey(rand.Reader)
	default:
		s.rsa, err = rsa.GenerateKey(rand.Reader, 2048)
	}
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func random(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// cose encodes the public key with go-webauthn's CBOR encoder, not
// Conch's, so the synthetic vectors do not share an encoder with the code
// under test.
func (s *signer) cose() []byte {
	var key map[int]any
	switch s.alg {
	case cw.ES256:
		pt, err := s.ec.PublicKey.Bytes()
		if err != nil {
			panic(err)
		}
		key = map[int]any{1: 2, 3: -7, -1: 1, -2: pt[1:33], -3: pt[33:]}
	case cw.EdDSA:
		key = map[int]any{1: 1, 3: -8, -1: 6, -2: []byte(s.ed.Public().(ed25519.PublicKey))}
	default:
		key = map[int]any{1: 3, 3: -257, -1: s.rsa.N.Bytes(), -2: big.NewInt(int64(s.rsa.E)).Bytes()}
	}
	b, err := webauthncbor.Marshal(key)
	if err != nil {
		panic(err)
	}
	return b
}

func (s *signer) sign(authData, clientData []byte) []byte {
	h := sha256.Sum256(clientData)
	msg := append(clone(authData), h[:]...)
	digest := sha256.Sum256(msg)
	var sig []byte
	var err error
	switch s.alg {
	case cw.ES256:
		sig, err = ecdsa.SignASN1(rand.Reader, s.ec, digest[:])
	case cw.EdDSA:
		sig = ed25519.Sign(s.ed, msg)
	default:
		sig, err = rsa.SignPKCS1v15(rand.Reader, s.rsa, crypto.SHA256, digest[:])
	}
	if err != nil {
		panic(err)
	}
	return sig
}

const (
	synthRPID   = "chat.conch.example"
	synthOrigin = "https://chat.conch.example"
)

func synthAuthData(rpID string, flags byte, count uint32, attested []byte) []byte {
	h := sha256.Sum256([]byte(rpID))
	out := append(h[:], flags)
	out = binary.BigEndian.AppendUint32(out, count)
	return append(out, attested...)
}

func attested(credID, cose []byte) []byte {
	out := make([]byte, 16)
	out = binary.BigEndian.AppendUint16(out, uint16(len(credID)))
	out = append(out, credID...)
	return append(out, cose...)
}

func clientData(typ string, challenge []byte, origin string) []byte {
	return fmt.Appendf(nil, `{"type":%q,"challenge":%q,"origin":%q,"crossOrigin":false}`, typ, b64(challenge), origin)
}

// ---- recorded vectors ----

type recorded struct {
	Name             string         `json:"name"`
	Authenticator    string         `json:"authenticator"`
	RPID             string         `json:"rp_id"`
	Origin           string         `json:"origin"`
	Algorithms       []cw.Algorithm `json:"algorithms"`
	UserVerification string         `json:"user_verification"`
	UserHandle       string         `json:"user_handle"`
	Registration     struct {
		Challenge, RawID, ClientDataJSON, AttestationObject string
	} `json:"registration"`
	Assertion struct {
		Challenge, RawID, ClientDataJSON, AuthenticatorData, Signature, UserHandle string
	} `json:"assertion"`
	Observed struct {
		Fmt string `json:"fmt"`
	} `json:"observed"`
}

func (r *recorded) UnmarshalJSON(b []byte) error {
	type plain recorded
	var aux struct {
		plain
		Registration struct {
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
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	*r = recorded(aux.plain)
	r.Registration.Challenge, r.Registration.RawID = aux.Registration.Challenge, aux.Registration.RawID
	r.Registration.ClientDataJSON, r.Registration.AttestationObject = aux.Registration.ClientDataJSON, aux.Registration.AttestationObject
	r.Assertion.Challenge, r.Assertion.RawID = aux.Assertion.Challenge, aux.Assertion.RawID
	r.Assertion.ClientDataJSON, r.Assertion.AuthenticatorData = aux.Assertion.ClientDataJSON, aux.Assertion.AuthenticatorData
	r.Assertion.Signature, r.Assertion.UserHandle = aux.Assertion.Signature, aux.Assertion.UserHandle
	return nil
}

func unb64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("base64url %q: %v", s, err)
	}
	return b
}

func loadRecorded(t *testing.T) []recorded {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "internal", "webauthn", "testdata", "recorded", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recorded vectors: %v", err)
	}
	var out []recorded
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var r recorded
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out = append(out, r)
	}
	return out
}

// ---- the bases: valid registrations, and assertions with a signer ----

type base struct {
	reg    regInput
	get    *getInput // nil when the registration has no assertion (another format)
	signer *signer   // nil for recorded vectors
}

func bases(t *testing.T) []base {
	t.Helper()
	var out []base
	for _, r := range loadRecorded(t) {
		reg := regInput{
			name: "recorded/" + r.Name, rpID: r.RPID, origin: r.Origin, challenge: unb64(t, r.Registration.Challenge),
			algs: r.Algorithms, uv: r.UserVerification == "required", userHandle: unb64(t, r.UserHandle),
			rawID: unb64(t, r.Registration.RawID), clientData: unb64(t, r.Registration.ClientDataJSON),
			attestation: unb64(t, r.Registration.AttestationObject), authenticator: r.Authenticator,
		}
		b := base{reg: reg}
		if r.Observed.Fmt == "none" {
			g := getInput{
				name: reg.name, rpID: r.RPID, origin: r.Origin, challenge: unb64(t, r.Assertion.Challenge), uv: reg.uv,
				userHandle: reg.userHandle, rawID: unb64(t, r.Assertion.RawID), clientData: unb64(t, r.Assertion.ClientDataJSON),
				authData: unb64(t, r.Assertion.AuthenticatorData), signature: unb64(t, r.Assertion.Signature),
			}
			if r.Assertion.UserHandle != "" {
				g.responseUserHandle = unb64(t, r.Assertion.UserHandle)
			}
			b.get = &g
		}
		out = append(out, b)
	}
	profiles := []struct {
		name     string
		regFlags byte
		getFlags byte
		uv       bool
	}{
		{"platform-uv", 0x45, 0x05, true},
		{"synced-uv", 0x5d, 0x1d, true},
		{"security-key-up", 0x41, 0x01, false},
	}
	for _, alg := range []cw.Algorithm{cw.ES256, cw.EdDSA, cw.RS256} {
		s := newSigner(t, alg)
		for _, p := range profiles {
			name := fmt.Sprintf("synthetic/%s-%d", p.name, -alg)
			regChallenge, getChallenge := random(t, 32), random(t, 32)
			ad := synthAuthData(synthRPID, p.regFlags, 0, attested(s.credID, s.cose()))
			reg := regInput{
				name: name, rpID: synthRPID, origin: synthOrigin, challenge: regChallenge,
				algs: []cw.Algorithm{cw.ES256, cw.EdDSA, cw.RS256}, uv: p.uv, userHandle: s.userHandle,
				rawID: s.credID, clientData: clientData("webauthn.create", regChallenge, synthOrigin),
				attestation: attestationObject("none", map[string]any{}, ad), authenticator: "synthetic " + p.name,
			}
			getAD := synthAuthData(synthRPID, p.getFlags, 5, nil)
			getCD := clientData("webauthn.get", getChallenge, synthOrigin)
			g := getInput{
				name: name, rpID: synthRPID, origin: synthOrigin, challenge: getChallenge, uv: p.uv,
				userHandle: s.userHandle, rawID: s.credID, clientData: getCD, authData: getAD,
				signature: s.sign(getAD, getCD), responseUserHandle: s.userHandle,
			}
			out = append(out, base{reg: reg, get: &g, signer: s})
		}
	}
	return out
}

// ---- the tests ----

// TestDifferentialRegistration runs each base registration and its
// mutations through both verifiers.
func TestDifferentialRegistration(t *testing.T) {
	tl := newTally()
	for _, b := range bases(t) {
		base := b.reg
		_, oursErr := oursRegister(base)
		_, theirsErr := theirsRegister(base)
		if theirsErr != nil {
			t.Errorf("%s: go-webauthn refused the unmutated registration: %v", base.name, theirsErr)
		}
		baseFamily := ""
		if oursErr != nil {
			baseFamily = "base refused (attestation format not none): " + base.authenticator
		}
		tl.add(base.name+"/base", baseFamily, oursErr, theirsErr)

		variants := map[string]regInput{}
		with := func(name string, f func(in *regInput)) {
			in := base
			f(&in)
			variants[name] = in
		}
		for n, m := range byteMutations("clientdata", base.clientData) {
			with(n, func(in *regInput) { in.clientData = m })
		}
		for n, m := range byteMutations("attestation", base.attestation) {
			with(n, func(in *regInput) { in.attestation = m })
		}
		for n, m := range byteMutations("rawid", base.rawID) {
			with(n, func(in *regInput) { in.rawID = m })
		}
		// No signature covers a "none" registration's client data, so
		// rebuilt client data reaches every check.
		for n, m := range clientDataVariants("webauthn.create", base.challenge, base.origin) {
			with(n, func(in *regInput) { in.clientData = m })
		}
		ad := authDataOf(t, base.attestation)
		for n, m := range authDataVariants(ad, base.rpID, base.origin, true) {
			with(n, func(in *regInput) { in.attestation = attestationObject("none", map[string]any{}, m) })
		}
		with("fmt/packed-empty", func(in *regInput) { in.attestation = attestationObject("packed", map[string]any{}, ad) })
		with("fmt/packed-self", func(in *regInput) {
			in.attestation = attestationObject("packed", map[string]any{"alg": -7, "sig": []byte{0x30, 0x06, 0x02, 0x01, 0x01, 0x02, 0x01, 0x01}}, ad)
		})
		with("fmt/fido-u2f-empty", func(in *regInput) { in.attestation = attestationObject("fido-u2f", map[string]any{}, ad) })
		with("fmt/tpm-empty", func(in *regInput) { in.attestation = attestationObject("tpm", map[string]any{}, ad) })
		with("fmt/None", func(in *regInput) { in.attestation = attestationObject("None", map[string]any{}, ad) })
		with("fmt/none-with-statement", func(in *regInput) { in.attestation = attestationObject("none", map[string]any{"alg": -7}, ad) })
		with("attobj/extra-key", func(in *regInput) {
			b, _ := webauthncbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad, "epAtt": true})
			in.attestation = b
		})
		with("attobj/no-fmt", func(in *regInput) {
			b, _ := webauthncbor.Marshal(map[string]any{"attStmt": map[string]any{}, "authData": ad})
			in.attestation = b
		})
		with("uv/required", func(in *regInput) { in.uv = true })
		with("rp/other-rpid", func(in *regInput) { in.rpID = "other.example" })
		with("rp/other-origin", func(in *regInput) { in.origin = "https://other.example" })
		with("challenge/other", func(in *regInput) { in.challenge = bytes.Repeat([]byte{3}, 32) })
		for _, alg := range []cw.Algorithm{cw.ES256, cw.EdDSA, cw.RS256} {
			with(fmt.Sprintf("algs/only%d", -alg), func(in *regInput) { in.algs = []cw.Algorithm{alg} })
		}

		names := make([]string, 0, len(variants))
		for n := range variants {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			in := variants[n]
			_, oursErr := oursRegister(in)
			_, theirsErr := theirsRegister(in)
			fam := familyOf(n)
			if baseFamily != "" {
				fam = baseFamily
			}
			tl.add(base.name+"/"+n, fam, oursErr, theirsErr)
		}
	}
	tl.report(t, "registration")
	if tl.bothAccept == 0 {
		t.Error("no case accepted by both: the comparison is vacuous")
	}
}

// TestDifferentialAssertion runs each base assertion and its mutations
// through both verifiers, against the credential each verifier stored from
// the base registration.
func TestDifferentialAssertion(t *testing.T) {
	tl := newTally()
	for _, b := range bases(t) {
		if b.get == nil {
			continue
		}
		reg, err := oursRegister(b.reg)
		if err != nil {
			t.Fatalf("%s: internal/webauthn refused the base registration: %v", b.reg.name, err)
		}
		theirCred, err := theirsRegister(b.reg)
		if err != nil {
			t.Fatalf("%s: go-webauthn refused the base registration: %v", b.reg.name, err)
		}
		base := *b.get
		base.storedOurs = cw.Credential{ID: reg.CredentialID(), PublicKey: reg.PublicKey(), SignCount: reg.SignCount(), BackupEligible: reg.BackupEligible(), UserHandle: b.reg.userHandle}
		base.storedTheirs = *theirCred

		oursErr, theirsErr := oursAssert(base), theirsAssert(base)
		if oursErr != nil || theirsErr != nil {
			t.Errorf("%s: the unmutated assertion was refused: internal/webauthn %v, go-webauthn %v", base.name, oursErr, theirsErr)
		}
		tl.add(base.name+"/base", "base", oursErr, theirsErr)

		variants := map[string]getInput{}
		with := func(name string, f func(in *getInput)) {
			in := base
			f(&in)
			variants[name] = in
		}
		for n, m := range byteMutations("clientdata", base.clientData) {
			with(n, func(in *getInput) { in.clientData = m })
		}
		for n, m := range byteMutations("authdata", base.authData) {
			with(n, func(in *getInput) { in.authData = m })
		}
		for n, m := range byteMutations("signature", base.signature) {
			with(n, func(in *getInput) { in.signature = m })
		}
		for n, m := range byteMutations("rawid", base.rawID) {
			with(n, func(in *getInput) { in.rawID = m })
		}
		with("userhandle/other", func(in *getInput) { in.responseUserHandle = bytes.Repeat([]byte{4}, 32) })
		with("userhandle/none", func(in *getInput) { in.responseUserHandle = nil })
		with("uv/required", func(in *getInput) { in.uv = true })
		with("rp/other-rpid", func(in *getInput) { in.rpID = "other.example" })
		with("rp/other-origin", func(in *getInput) { in.origin = "https://other.example" })
		with("challenge/other", func(in *getInput) { in.challenge = bytes.Repeat([]byte{3}, 32) })
		for _, c := range []uint32{0, 1, 4, 5, 6} {
			with(fmt.Sprintf("stored-counter%d", c), func(in *getInput) {
				in.storedOurs.SignCount = c
				in.storedTheirs.Authenticator.SignCount = c
			})
		}
		with("stored-be-flipped", func(in *getInput) {
			in.storedOurs.BackupEligible = !in.storedOurs.BackupEligible
			in.storedTheirs.Flags.BackupEligible = !in.storedTheirs.Flags.BackupEligible
		})

		// Rebuilt and re-signed: only where this test holds the key.
		if s := b.signer; s != nil {
			resign := func(name string, ad, cd []byte) {
				with(name, func(in *getInput) { in.authData, in.clientData, in.signature = ad, cd, s.sign(ad, cd) })
			}
			for n, cd := range clientDataVariants("webauthn.get", base.challenge, base.origin) {
				resign(n, base.authData, cd)
			}
			for n, ad := range authDataVariants(base.authData, base.rpID, base.origin, false) {
				resign(n, ad, base.clientData)
			}
			resign("authdata/at-set-with-data", append(func() []byte { m := clone(base.authData); m[32] |= 0x40; return m }(), attested(s.credID, s.cose())...), base.clientData)
			other := newSigner(t, s.alg)
			with("signature/other-key", func(in *getInput) { in.signature = other.sign(in.authData, in.clientData) })
			if s.alg == cw.ES256 {
				with("signature/raw-r-s", func(in *getInput) {
					digest := sha256.Sum256(append(clone(in.authData), func() []byte { h := sha256.Sum256(in.clientData); return h[:] }()...))
					r, sv, err := ecdsa.Sign(rand.Reader, s.ec, digest[:])
					if err != nil {
						t.Fatal(err)
					}
					in.signature = append(r.FillBytes(make([]byte, 32)), sv.FillBytes(make([]byte, 32))...)
				})
				with("signature/der-extra-zero", func(in *getInput) {
					sig := clone(in.signature)
					// SEQUENCE { INTEGER r, ... }: pad r with a needless 0x00.
					rl := int(sig[3])
					padded := append([]byte{0x30, sig[1] + 1, 0x02, byte(rl + 1), 0x00}, sig[4:]...)
					in.signature = padded
				})
			}
		}

		names := make([]string, 0, len(variants))
		for n := range variants {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			in := variants[n]
			tl.add(base.name+"/"+n, familyOf(n), oursAssert(in), theirsAssert(in))
		}
	}
	tl.report(t, "assertion")
	if tl.bothAccept == 0 {
		t.Error("no case accepted by both: the comparison is vacuous")
	}
}
