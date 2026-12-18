package updateschema

import (
	"crypto/ed25519"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
)

// The trusted update key list, internal/updatekeys/keys.json (ADR-022
// Decision 3, design §3.2 and §3.9, issue #2972). It is a shape the Go tools
// and the desktop build both read, so it is defined here; internal/updatekeys
// embeds the one committed copy and adds the loader's own refusals. It is
// decoded as strictly as the feed (decodeStrictUpdateJSON).
//
//	{
//	  "type": "conch-update-keys",
//	  "version": 1,
//	  "keys": [
//	    {
//	      "key_id": "<16 lowercase hex: UpdateKeyID of the key>",
//	      "public_key": "<64 lowercase hex: the raw 32-byte Ed25519 public key>",
//	      "name": "<lowercase label, for example feed-primary-2026>"
//	    }
//	  ]
//	}

const (
	// UpdateKeysVersion is the version field of a v1 key list.
	UpdateKeysVersion = 1
	// UpdateKeysMaxBytes caps a key list.
	UpdateKeysMaxBytes = 16 * 1024
	// UpdateKeysMax caps the keys in one list: a primary and a backup, each
	// with a rotation successor, and room to spare.
	UpdateKeysMax = 8
)

// UpdateKeysType is the type field of a key list.
type UpdateKeysType string

// UpdateKeysTypeList is the one value of UpdateKeysType.
const UpdateKeysTypeList UpdateKeysType = "conch-update-keys"

// Valid reports whether t is "conch-update-keys".
func (t UpdateKeysType) Valid() bool {
	switch t {
	case UpdateKeysTypeList:
		return true
	}
	return false
}

// UpdateKeysV1 is a list of trusted public feed keys.
type UpdateKeysV1 struct {
	Type    UpdateKeysType `json:"type"`
	Version int            `json:"version"`
	// Keys is [] when no key is trusted yet; never absent or null.
	Keys []UpdateKeyV1 `json:"keys"`
}

// UpdateKeyV1 is one trusted public feed key.
type UpdateKeyV1 struct {
	// KeyID is UpdateKeyID(PublicKey), written out so a reviewer and the
	// signature list can name the key.
	KeyID string `json:"key_id"`
	// PublicKey is the raw 32-byte Ed25519 public key, in lowercase hex.
	PublicKey string `json:"public_key"`
	// Name is a human label: a lowercase letter or digit, then up to 62
	// lowercase letters, digits and "-".
	Name string `json:"name"`
}

var (
	updatePublicKeyPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
	updateKeyNamePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// ParseUpdateKeysV1 strictly decodes and validates a key list and returns its
// keys by key_id, the form VerifyUpdateFeed takes. An empty list is an empty
// map, not an error.
func ParseUpdateKeysV1(data []byte) (map[string]ed25519.PublicKey, error) {
	var list UpdateKeysV1
	if err := decodeStrictUpdateJSON(data, UpdateKeysMaxBytes, "update keys", &list); err != nil {
		return nil, err
	}
	return list.Keyring()
}

// Keyring validates the list and returns its keys by key_id. It refuses a
// public key that is not 32 bytes of lowercase hex, a key_id that is not the
// key's own UpdateKeyID, a name outside its pattern, any key_id, public key or
// name listed twice, more than UpdateKeysMax keys, and a small-order key
// (UpdateKeyHasSmallOrder).
func (l UpdateKeysV1) Keyring() (map[string]ed25519.PublicKey, error) {
	if l.Type != UpdateKeysTypeList || l.Version != UpdateKeysVersion {
		return nil, errors.New("update keys: wrong type or version")
	}
	if l.Keys == nil {
		return nil, errors.New("update keys: keys is missing; an empty set is []")
	}
	if len(l.Keys) > UpdateKeysMax {
		return nil, fmt.Errorf("update keys: more than %d keys", UpdateKeysMax)
	}
	out := make(map[string]ed25519.PublicKey, len(l.Keys))
	publics := make(map[string]bool, len(l.Keys))
	names := make(map[string]bool, len(l.Keys))
	for i, k := range l.Keys {
		if !updatePublicKeyPattern.MatchString(k.PublicKey) {
			return nil, fmt.Errorf("update keys: key %d: public_key is not 64 lowercase hex digits", i)
		}
		raw, err := hex.DecodeString(k.PublicKey)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("update keys: key %d: public_key is not 32 bytes", i)
		}
		pub := ed25519.PublicKey(raw)
		if UpdateKeyHasSmallOrder(pub) {
			return nil, fmt.Errorf("update keys: key %d is a small-order point, under which signatures can be forged", i)
		}
		if k.KeyID != UpdateKeyID(pub) {
			return nil, fmt.Errorf("update keys: key %d: key_id is not the key's own (want %s)", i, UpdateKeyID(pub))
		}
		if !updateKeyNamePattern.MatchString(k.Name) {
			return nil, fmt.Errorf("update keys: key %d: name is not a lowercase label", i)
		}
		if _, dup := out[k.KeyID]; dup || publics[k.PublicKey] || names[k.Name] {
			return nil, fmt.Errorf("update keys: key %d repeats a key_id, public key or name", i)
		}
		out[k.KeyID] = pub
		publics[k.PublicKey] = true
		names[k.Name] = true
	}
	return out, nil
}

// updateSmallOrderKeys is libsodium's ge25519_has_small_order blocklist: the
// encodings, with the sign bit clear, of every Edwards25519 point of order 1,
// 2, 4 or 8, canonical and non-canonical. crypto/ed25519.Verify, like
// BoringSSL's, accepts such a public key, and under one a signature can be
// forged without any private key: under the identity (01 then 31 zero bytes),
// R = the base point and S = 1 verifies for every message.
var updateSmallOrderKeys = [...]string{
	"0000000000000000000000000000000000000000000000000000000000000000", // 0, order 4
	"0100000000000000000000000000000000000000000000000000000000000000", // 1, order 1
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p-1, order 2
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p (0, non-canonical), order 4
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p+1 (1, non-canonical), order 1
}

// UpdateKeyHasSmallOrder reports whether key encodes a small-order point (or
// is not 32 bytes): it clears the sign bit and compares the bytes with
// updateSmallOrderKeys, as libsodium does, so both signs of every entry are
// caught. The desktop verifier (#2902) carries the same list.
func UpdateKeyHasSmallOrder(key ed25519.PublicKey) bool {
	if len(key) != ed25519.PublicKeySize {
		return true
	}
	cleared := make([]byte, ed25519.PublicKeySize)
	copy(cleared, key)
	cleared[31] &= 0x7f
	encoded := hex.EncodeToString(cleared)
	for _, blocked := range updateSmallOrderKeys {
		if encoded == blocked {
			return true
		}
	}
	return false
}
