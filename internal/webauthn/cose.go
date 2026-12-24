package webauthn

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"math/big"
)

// Algorithm is a COSE algorithm identifier (RFC 9053), the value of a
// public key's alg parameter and of pubKeyCredParams' alg.
type Algorithm int64

// The algorithms this package verifies (design §8.1). Every other value is
// refused.
const (
	ES256 Algorithm = -7   // ECDSA with SHA-256 on P-256
	EdDSA Algorithm = -8   // Ed25519
	RS256 Algorithm = -257 // RSASSA-PKCS1-v1_5 with SHA-256, for older Windows Hello
)

func (a Algorithm) supported() bool { return a == ES256 || a == EdDSA || a == RS256 }

// COSE key parameters (RFC 9052 §7, RFC 9053 §7). Integer labels only.
const (
	coseKty = 1
	coseAlg = 3
	coseCrv = -1 // EC2 and OKP; RSA's n shares the label
	coseX   = -2 // EC2 and OKP; RSA's e shares the label
	coseY   = -3 // EC2 only

	ktyOKP = 1
	ktyEC2 = 2
	ktyRSA = 3

	crvP256    = 1
	crvEd25519 = 6
)

const (
	minRSABits = 2048
	maxRSABits = 4096
)

// rsaExponent is the one public exponent accepted, 65537, in its only
// minimal big-endian encoding.
var rsaExponent = []byte{0x01, 0x00, 0x01}

// coseKey is a public key that passed every check below. Exactly one of
// ec, ed and rsa is set, as alg says.
type coseKey struct {
	alg Algorithm
	ec  *ecdsa.PublicKey
	ed  ed25519.PublicKey
	rsa *rsa.PublicKey
}

// parseCOSEKey reads a stored public key: one CBOR map filling the input.
func parseCOSEKey(raw []byte) (coseKey, error) {
	it, err := decodeCBOR(raw)
	if err != nil {
		return coseKey{}, err
	}
	return coseKeyFromItem(it)
}

// coseKeyFromItem checks a COSE_Key map. The algorithm decides which key
// type, curve and parameters must be present, and nothing else may be.
func coseKeyFromItem(it cborItem) (coseKey, error) {
	if it.typ != cborMap {
		return coseKey{}, refuse(checkKey)
	}
	params := make(map[int64]cborItem, len(it.kvs))
	for _, kv := range it.kvs {
		label, ok := kv.k.int()
		if !ok {
			return coseKey{}, refuse(checkKey) // integer labels only
		}
		params[label] = kv.v // the CBOR layer refused repeated keys
	}
	// A missing parameter reads as the zero item, which is no integer and
	// no byte string, so every check below refuses it.
	algItem, ok := params[coseAlg]
	if !ok {
		return coseKey{}, refuse(checkKey)
	}
	algValue, ok := algItem.int()
	if !ok {
		return coseKey{}, refuse(checkKey)
	}
	alg := Algorithm(algValue)
	if !alg.supported() {
		return coseKey{}, refuse(checkAlgorithm)
	}
	kty, ok := params[coseKty].int()
	if !ok {
		return coseKey{}, refuse(checkKey)
	}

	switch alg {
	case ES256:
		if kty != ktyEC2 || !onlyLabels(params, coseKty, coseAlg, coseCrv, coseX, coseY) {
			return coseKey{}, refuse(checkKey)
		}
		if crv, ok := params[coseCrv].int(); !ok || crv != crvP256 {
			return coseKey{}, refuse(checkKey)
		}
		x, y := params[coseX], params[coseY]
		if x.typ != cborBytes || y.typ != cborBytes || len(x.b) != 32 || len(y.b) != 32 {
			return coseKey{}, refuse(checkKey)
		}
		point := make([]byte, 0, 65)
		point = append(point, 0x04)
		point = append(point, x.b...)
		point = append(point, y.b...)
		// Refuses a point not on the curve, and the point at infinity.
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
		if err != nil {
			return coseKey{}, refuse(checkKey)
		}
		return coseKey{alg: alg, ec: pub}, nil

	case EdDSA:
		if kty != ktyOKP || !onlyLabels(params, coseKty, coseAlg, coseCrv, coseX) {
			return coseKey{}, refuse(checkKey)
		}
		if crv, ok := params[coseCrv].int(); !ok || crv != crvEd25519 {
			return coseKey{}, refuse(checkKey)
		}
		x := params[coseX]
		if x.typ != cborBytes || len(x.b) != ed25519.PublicKeySize {
			return coseKey{}, refuse(checkKey)
		}
		return coseKey{alg: alg, ed: ed25519.PublicKey(bytes.Clone(x.b))}, nil

	default: // RS256
		if kty != ktyRSA || !onlyLabels(params, coseKty, coseAlg, coseCrv, coseX) {
			return coseKey{}, refuse(checkKey)
		}
		n, e := params[coseCrv], params[coseX] // RSA labels: -1 is n, -2 is e
		if n.typ != cborBytes || e.typ != cborBytes {
			return coseKey{}, refuse(checkKey)
		}
		if len(n.b) == 0 || n.b[0] == 0 || n.b[len(n.b)-1]&1 == 0 {
			return coseKey{}, refuse(checkKey) // not minimal, or an even modulus
		}
		modulus := new(big.Int).SetBytes(n.b)
		if bits := modulus.BitLen(); bits < minRSABits || bits > maxRSABits {
			return coseKey{}, refuse(checkKey)
		}
		if !bytes.Equal(e.b, rsaExponent) {
			return coseKey{}, refuse(checkKey)
		}
		return coseKey{alg: alg, rsa: &rsa.PublicKey{N: modulus, E: 65537}}, nil
	}
}

// onlyLabels reports whether params holds exactly the labels given.
func onlyLabels(params map[int64]cborItem, labels ...int64) bool {
	if len(params) != len(labels) {
		return false
	}
	for _, l := range labels {
		if _, ok := params[l]; !ok {
			return false
		}
	}
	return true
}

// verify checks sig over msg with the key's own algorithm. Nothing in the
// assertion chooses the algorithm: it comes from the stored key alone.
func (k coseKey) verify(msg, sig []byte) bool {
	switch k.alg {
	case ES256:
		r, s, ok := parseDERSignature(sig)
		if !ok {
			return false
		}
		n := k.ec.Curve.Params().N
		if r.Cmp(n) >= 0 || s.Cmp(n) >= 0 {
			return false
		}
		digest := sha256.Sum256(msg)
		return ecdsa.Verify(k.ec, digest[:], r, s)
	case EdDSA:
		if len(sig) != ed25519.SignatureSize {
			return false
		}
		return ed25519.Verify(k.ed, msg, sig)
	case RS256:
		if len(sig) != (k.rsa.N.BitLen()+7)/8 {
			return false
		}
		digest := sha256.Sum256(msg)
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, digest[:], sig) == nil
	}
	return false
}

// parseDERSignature reads an ECDSA signature as strict DER (X.690 §10):
// SEQUENCE { INTEGER r, INTEGER s }, short-form lengths, each integer
// positive, in its minimal encoding, at most 33 bytes, and nothing after.
func parseDERSignature(sig []byte) (r, s *big.Int, ok bool) {
	if len(sig) < 8 || len(sig) > 72 || sig[0] != 0x30 || int(sig[1]) != len(sig)-2 {
		return nil, nil, false
	}
	rest := sig[2:]
	r, rest, ok = parseDERInteger(rest)
	if !ok {
		return nil, nil, false
	}
	s, rest, ok = parseDERInteger(rest)
	if !ok || len(rest) != 0 {
		return nil, nil, false
	}
	return r, s, true
}

func parseDERInteger(b []byte) (*big.Int, []byte, bool) {
	if len(b) < 3 || b[0] != 0x02 {
		return nil, nil, false
	}
	l := int(b[1])
	if l == 0 || l > 33 || len(b)-2 < l {
		return nil, nil, false
	}
	v := b[2 : 2+l]
	if v[0]&0x80 != 0 {
		return nil, nil, false // negative
	}
	if l > 1 && v[0] == 0 && v[1]&0x80 == 0 {
		return nil, nil, false // a leading zero that is not needed
	}
	n := new(big.Int).SetBytes(v)
	if n.Sign() == 0 {
		return nil, nil, false
	}
	return n, b[2+l:], true
}
