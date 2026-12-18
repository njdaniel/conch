package webauthn

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"math/big"
	"testing"
)

// withParam returns a copy of a COSE map with label set to v (added when
// missing); drop removes a label.
func withParam(m cborItem, label int64, v cborItem) cborItem {
	out := cborItem{typ: cborMap}
	found := false
	for _, kv := range m.kvs {
		if l, _ := kv.k.int(); l == label {
			out.kvs = append(out.kvs, cborPair{kv.k, v})
			found = true
			continue
		}
		out.kvs = append(out.kvs, kv)
	}
	if !found {
		out.kvs = append(out.kvs, cborPair{cborIntItem(label), v})
	}
	return out
}

func drop(m cborItem, label int64) cborItem {
	out := cborItem{typ: cborMap}
	for _, kv := range m.kvs {
		if l, _ := kv.k.int(); l != label {
			out.kvs = append(out.kvs, kv)
		}
	}
	return out
}

// rsaModulus makes an odd number of exactly bits bits; it need not be a
// real modulus, since size is checked before any use.
func rsaModulus(bits int) []byte {
	n := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	n.SetBit(n, 0, 1)
	return n.Bytes()
}

func TestCOSEKey(t *testing.T) {
	es := newSoftAuth(t, ES256).coseItem()
	ed := newSoftAuth(t, EdDSA).coseItem()
	rs := newSoftAuth(t, RS256).coseItem()
	notOnCurve := withParam(es, coseY, cborBytesItem(bytes.Repeat([]byte{1}, 32)))
	text := func(s string) cborItem { return cborTextItem(s) }
	i := cborIntItem
	b := cborBytesItem

	tests := []struct {
		name string
		key  cborItem
		want check // "" means accepted
	}{
		{"ES256", es, ""},
		{"EdDSA", ed, ""},
		{"RS256", rs, ""},
		{"RS256 4096 bits", rsaCOSE(rsaModulus(4096), rsaExponent), ""},

		// Algorithms other than the three.
		{"ES384", withParam(es, coseAlg, i(-35)), checkAlgorithm},
		{"ES512", withParam(es, coseAlg, i(-36)), checkAlgorithm},
		{"PS256", withParam(rs, coseAlg, i(-37)), checkAlgorithm},
		{"RS1", withParam(rs, coseAlg, i(-65535)), checkAlgorithm},
		{"Ed25519 fully specified", withParam(ed, coseAlg, i(-19)), checkAlgorithm},
		{"ESP256 fully specified", withParam(es, coseAlg, i(-9)), checkAlgorithm},
		{"alg 0", withParam(es, coseAlg, i(0)), checkAlgorithm},
		{"alg missing", drop(es, coseAlg), checkKey},
		{"alg as text", withParam(es, coseAlg, text("ES256")), checkKey},

		// alg / kty / crv mismatches.
		{"ES256 with kty OKP", withParam(es, coseKty, i(ktyOKP)), checkKey},
		{"ES256 with kty RSA", withParam(es, coseKty, i(ktyRSA)), checkKey},
		{"ES256 with crv P-384", withParam(es, coseCrv, i(2)), checkKey},
		{"ES256 with crv Ed25519", withParam(es, coseCrv, i(crvEd25519)), checkKey},
		{"ES256 with crv as text", withParam(es, coseCrv, text("P-256")), checkKey},
		{"EdDSA with kty EC2", withParam(ed, coseKty, i(ktyEC2)), checkKey},
		{"EdDSA with crv P-256", withParam(ed, coseCrv, i(crvP256)), checkKey},
		{"EdDSA with crv X25519", withParam(ed, coseCrv, i(4)), checkKey},
		{"EdDSA with crv Ed448", withParam(ed, coseCrv, i(7)), checkKey},
		{"RS256 with kty EC2", withParam(rs, coseKty, i(ktyEC2)), checkKey},
		{"RS256 with kty OKP", withParam(rs, coseKty, i(ktyOKP)), checkKey},
		{"kty missing", drop(es, coseKty), checkKey},
		{"kty as text", withParam(es, coseKty, text("EC2")), checkKey},

		// Parameters missing, extra or of the wrong type.
		{"ES256 without y", drop(es, coseY), checkKey},
		{"ES256 without x", drop(es, coseX), checkKey},
		{"ES256 without crv", drop(es, coseCrv), checkKey},
		{"ES256 with kid", withParam(es, 2, b([]byte{1})), checkKey},
		{"EdDSA with a y", withParam(ed, coseY, b(make([]byte, 32))), checkKey},
		{"RS256 with d", withParam(rs, -4, b([]byte{1})), checkKey},
		{"text label", cborMapItem(append(es.kvs, cborPair{text("x"), i(1)})...), checkKey},
		{"not a map", cborItem{typ: cborArray}, checkKey},

		// ES256 points.
		{"ES256 point not on the curve", notOnCurve, checkKey},
		{"ES256 point at infinity", withParam(withParam(es, coseX, b(make([]byte, 32))), coseY, b(make([]byte, 32))), checkKey},
		{"ES256 x of 31 bytes", withParam(es, coseX, b(make([]byte, 31))), checkKey},
		{"ES256 y of 33 bytes", withParam(es, coseY, b(make([]byte, 33))), checkKey},
		{"ES256 x as text", withParam(es, coseX, text("x")), checkKey},

		// Ed25519 key lengths.
		{"Ed25519 key of 31 bytes", withParam(ed, coseX, b(make([]byte, 31))), checkKey},
		{"Ed25519 key of 33 bytes", withParam(ed, coseX, b(make([]byte, 33))), checkKey},
		{"Ed25519 key of 64 bytes", withParam(ed, coseX, b(make([]byte, 64))), checkKey},

		// RSA sizes and exponents.
		{"RSA 1024 bits", rsaCOSE(rsaModulus(1024), rsaExponent), checkKey},
		{"RSA 2047 bits", rsaCOSE(rsaModulus(2047), rsaExponent), checkKey},
		{"RSA 4097 bits", rsaCOSE(rsaModulus(4097), rsaExponent), checkKey},
		{"RSA modulus with a leading zero", rsaCOSE(append([]byte{0}, rsaModulus(2048)...), rsaExponent), checkKey},
		{"RSA even modulus", rsaCOSE(new(big.Int).Lsh(big.NewInt(1), 2047).Bytes(), rsaExponent), checkKey},
		{"RSA empty modulus", rsaCOSE(nil, rsaExponent), checkKey},
		{"RSA exponent 3", rsaCOSE(rsaModulus(2048), []byte{3}), checkKey},
		{"RSA exponent 17", rsaCOSE(rsaModulus(2048), []byte{17}), checkKey},
		{"RSA exponent 65539", rsaCOSE(rsaModulus(2048), []byte{1, 0, 3}), checkKey},
		{"RSA exponent 65537 with a leading zero", rsaCOSE(rsaModulus(2048), []byte{0, 1, 0, 1}), checkKey},
		{"RSA exponent as an integer", withParam(rs, coseX, i(65537)), checkKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parseCOSEKey(encodeCBOR(tt.key))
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

func derInt(v []byte) []byte { return append([]byte{0x02, byte(len(v))}, v...) } //nolint:gosec // test integers are at most 33 bytes

func derSeq(parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	return append([]byte{0x30, byte(len(body))}, body...) //nolint:gosec // test sequences are under 128 bytes
}

// TestES256SignatureDER: only strict DER verifies, and only r and s in
// range.
func TestES256SignatureDER(t *testing.T) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("authenticator data and client data hash")
	digest := sha256.Sum256(msg)
	// Sign until r and s both have their top bit set, so each needs the
	// 0x00 pad byte that strict DER requires.
	var r, s *big.Int
	for {
		r, s, err = ecdsa.Sign(rand.Reader, priv, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Bytes()) == 32 && r.Bytes()[0]&0x80 != 0 && len(s.Bytes()) == 32 && s.Bytes()[0]&0x80 != 0 {
			break
		}
	}
	rb, sb := append([]byte{0}, r.Bytes()...), append([]byte{0}, s.Bytes()...)
	key := coseKey{alg: ES256, ec: &priv.PublicKey}
	n := elliptic.P256().Params().N

	tests := []struct {
		name string
		sig  []byte
		want bool
	}{
		{"strict DER", derSeq(derInt(rb), derInt(sb)), true},
		{"r without its pad byte (negative)", derSeq(derInt(r.Bytes()), derInt(sb)), false},
		{"r with an extra zero byte", derSeq(derInt(append([]byte{0}, rb...)), derInt(sb)), false},
		{"long-form sequence length", append([]byte{0x30, 0x81, byte(len(rb) + len(sb) + 4)}, append(derInt(rb), derInt(sb)...)...), false}, //nolint:gosec // under 128
		{"indefinite sequence length", append(append([]byte{0x30, 0x80}, append(derInt(rb), derInt(sb)...)...), 0, 0), false},
		{"long-form integer length", derSeq(append([]byte{0x02, 0x81, byte(len(rb))}, rb...), derInt(sb)), false}, //nolint:gosec // 33
		{"sequence length too long", func() []byte { d := derSeq(derInt(rb), derInt(sb)); d[1]++; return d }(), false},
		{"sequence length too short", func() []byte { d := derSeq(derInt(rb), derInt(sb)); d[1]--; return d }(), false},
		{"trailing byte after the sequence", append(derSeq(derInt(rb), derInt(sb)), 0), false},
		{"trailing integer inside", derSeq(derInt(rb), derInt(sb), derInt([]byte{1})), false},
		{"wrong outer tag", append([]byte{0x31}, derSeq(derInt(rb), derInt(sb))[1:]...), false},
		{"wrong integer tag", derSeq(append([]byte{0x03}, derInt(rb)[1:]...), derInt(sb)), false},
		{"r zero", derSeq(derInt([]byte{0}), derInt(sb)), false},
		{"s equal to n", derSeq(derInt(rb), derInt(append([]byte{0}, n.Bytes()...))), false},
		{"s plus n", derSeq(derInt(rb), derInt(new(big.Int).Add(s, n).Bytes())), false},
		{"raw r||s", append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...), false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := key.verify(msg, tt.sig); got != tt.want {
				t.Fatalf("verify = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestSignatureLengths(t *testing.T) {
	msg := []byte("signed")
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edKey := coseKey{alg: EdDSA, ed: edPriv.Public().(ed25519.PublicKey)}
	edSig := ed25519.Sign(edPriv, msg)
	rsaPriv := rsaTestKey()
	rsaKey := coseKey{alg: RS256, rsa: &rsa.PublicKey{N: rsaPriv.N, E: 65537}}
	rsaSig := newSoftAuth(t, RS256).sign(msg)

	tests := []struct {
		name string
		key  coseKey
		sig  []byte
		want bool
	}{
		{"Ed25519 64 bytes", edKey, edSig, true},
		{"Ed25519 63 bytes", edKey, edSig[:63], false},
		{"Ed25519 65 bytes", edKey, append(append([]byte{}, edSig...), 0), false},
		{"RSA full length", rsaKey, rsaSig, true},
		{"RSA with a leading zero", rsaKey, append([]byte{0}, rsaSig...), false},
		{"RSA one byte short", rsaKey, rsaSig[1:], false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.key.verify(msg, tt.sig); got != tt.want {
				t.Fatalf("verify = %v, want %v", got, tt.want)
			}
		})
	}
}
