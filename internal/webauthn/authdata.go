package webauthn

import (
	"bytes"
	"encoding/binary"
)

// Authenticator data (WebAuthn L3 §6.1):
//
//	rpIdHash 32 | flags 1 | signCount 4 | [attested credential data] | [extensions]
//
// attested credential data, present when AT is set:
//
//	aaguid 16 | credentialIdLength 2 | credentialId | credentialPublicKey (COSE_Key)
//
// and extensions, present when ED is set, are one CBOR map with text keys.
// Nothing may follow them.

const (
	flagUP = 0x01 // user present
	flagUV = 0x04 // user verified
	flagBE = 0x08 // backup eligible
	flagBS = 0x10 // backed up
	flagAT = 0x40 // attested credential data included
	flagED = 0x80 // extension data included

	minAuthData           = 37
	maxCredentialIDLength = 1023
)

// authData is parsed authenticator data. It never leaves the package: its
// flags and counter are copied onto a Registration or Assertion only once
// every check has passed.
type authData struct {
	rpIDHash     []byte
	flags        byte
	signCount    uint32
	aaguid       [16]byte
	credentialID []byte   // AT only
	publicKey    []byte   // AT only: the COSE_Key bytes as received
	key          *coseKey // AT only
}

// parseAuthData reads raw. A registration must carry attested credential
// data; an assertion must not.
func parseAuthData(raw []byte, registration bool) (authData, error) {
	var ad authData
	if len(raw) > maxInput {
		return ad, refuse(checkInputSize)
	}
	if len(raw) < minAuthData {
		return ad, refuse(checkAuthDataLength)
	}
	ad.rpIDHash = raw[:32]
	ad.flags = raw[32]
	ad.signCount = binary.BigEndian.Uint32(raw[33:37])
	rest := raw[37:]

	if ad.flags&flagAT != 0 {
		if !registration || len(rest) < 18 {
			return ad, refuse(checkAttestedData)
		}
		copy(ad.aaguid[:], rest[:16])
		l := int(binary.BigEndian.Uint16(rest[16:18]))
		rest = rest[18:]
		if l > maxCredentialIDLength {
			return ad, refuse(checkCredentialIDLength)
		}
		if l == 0 || len(rest) < l {
			return ad, refuse(checkAttestedData)
		}
		ad.credentialID = rest[:l]
		rest = rest[l:]
		item, n, err := decodeCBORPrefix(rest)
		if err != nil {
			return ad, refuse(checkAttestedData)
		}
		key, err := coseKeyFromItem(item)
		if err != nil {
			return ad, err
		}
		ad.key = &key
		ad.publicKey = rest[:n]
		rest = rest[n:]
	} else if registration {
		return ad, refuse(checkAttestedData)
	}

	if ad.flags&flagED != 0 {
		item, n, err := decodeCBORPrefix(rest)
		if err != nil || item.typ != cborMap || len(item.kvs) == 0 {
			return ad, refuse(checkExtensions)
		}
		for _, kv := range item.kvs {
			if kv.k.typ != cborText { // extension identifiers are text
				return ad, refuse(checkExtensions)
			}
		}
		rest = rest[n:]
	}

	if len(rest) != 0 {
		return ad, refuse(checkTrailingBytes)
	}
	return ad, nil
}

// checkFlags applies the relying party's flag and RP ID rules to data
// from either ceremony: the RP ID hash, user presence always, user
// verification when required, and no backup state without eligibility.
func checkFlags(ad authData, rpIDHash []byte, requireUV bool) error {
	if !bytes.Equal(ad.rpIDHash, rpIDHash) {
		return refuse(checkRPIDHash)
	}
	if ad.flags&flagUP == 0 {
		return refuse(checkUserPresent)
	}
	if requireUV && ad.flags&flagUV == 0 {
		return refuse(checkUserVerified)
	}
	if ad.flags&flagBS != 0 && ad.flags&flagBE == 0 {
		return refuse(checkBackupState)
	}
	return nil
}

// attestationNone reads an attestation object (L3 §6.5.4): a CBOR map of
// exactly fmt, attStmt and authData, text keys. Only fmt "none" with an
// empty statement is accepted (ADR-025 decision 6). It returns authData.
func attestationNone(raw []byte) ([]byte, error) {
	if len(raw) > maxInput {
		return nil, refuse(checkInputSize)
	}
	it, err := decodeCBOR(raw)
	if err != nil {
		return nil, err
	}
	if it.typ != cborMap || len(it.kvs) != 3 {
		return nil, refuse(checkAttestationObject)
	}
	var fmtItem, stmt, authDataItem *cborItem
	for i := range it.kvs {
		kv := &it.kvs[i]
		if kv.k.typ != cborText {
			return nil, refuse(checkAttestationObject)
		}
		switch string(kv.k.b) {
		case "fmt":
			fmtItem = &kv.v
		case "attStmt":
			stmt = &kv.v
		case "authData":
			authDataItem = &kv.v
		default:
			return nil, refuse(checkAttestationObject)
		}
	}
	// Three distinct keys (the CBOR layer refused repeats), each one of the
	// three names, so all three are set.
	if fmtItem.typ != cborText || stmt.typ != cborMap || authDataItem.typ != cborBytes {
		return nil, refuse(checkAttestationObject)
	}
	if string(fmtItem.b) != "none" || len(stmt.kvs) != 0 {
		return nil, refuse(checkAttestationFormat)
	}
	return authDataItem.b, nil
}
