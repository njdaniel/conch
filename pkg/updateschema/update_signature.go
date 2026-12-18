package updateschema

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
)

// The signature list beside every feed, <feed>.json.sigs (ADR-022 Decision 3,
// design §3.2 and §3.9, issue #2972), and the one message the update keys
// sign. Both are frozen with v1.
//
// The format, recorded in design §3.2:
//
//   - The list is a JSON object, decoded as strictly as the feed:
//     {"type": "conch-update-feed-signatures", "version": 1,
//     "signatures": [{"key_id": "<16 hex>", "signature": "<128 hex>"}, …]}.
//   - It is at most UpdateFeedSignaturesMaxBytes (4 KiB) and lists from 1 to
//     UpdateFeedMaxSignatures (8) entries; anything else is refused before
//     any signature is checked (design §3.4 step 2). A key_id appears at most
//     once.
//   - key_id is UpdateKeyID: the lowercase hex of the first 8 bytes of the
//     SHA-256 of the raw 32-byte Ed25519 public key. It only says which key to
//     try; trust comes from the signature verifying under that key, never from
//     the id.
//   - signature is a raw 64-byte Ed25519 signature (RFC 8032, pure Ed25519,
//     not the pre-hashed Ed25519ph and not minisign's pre-hashed mode), in
//     lowercase hex. Hex rather than base64 so each signature has exactly one
//     spelling.
//   - The signed message is UpdateFeedSigningMessage: the ASCII bytes
//     "conch-update-feed-v1", one 0x00 byte, then the 32-byte SHA-256 of the
//     feed's exact served bytes. No canonicalisation: the bytes are the bytes.
//
// The list itself is not signed. Nothing in it is trusted except a signature
// that verifies.

const (
	// UpdateFeedSigningDomain prefixes every message an update key signs, so
	// a signature over a feed can never be a signature over anything else.
	UpdateFeedSigningDomain = "conch-update-feed-v1"
	// UpdateFeedSignaturesVersion is the version field of a v1 list.
	UpdateFeedSignaturesVersion = 1
	// UpdateFeedSignaturesMaxBytes caps a served signature list.
	UpdateFeedSignaturesMaxBytes = 4 * 1024
	// UpdateFeedMaxSignatures caps the entries in one list.
	UpdateFeedMaxSignatures = 8
	// UpdateKeyIDBytes is how many leading bytes of the public key's SHA-256
	// make its key_id (16 hex digits).
	UpdateKeyIDBytes = 8
)

// UpdateFeedSignaturesType is the type field of a signature list.
type UpdateFeedSignaturesType string

// UpdateFeedSignaturesTypeList is the one value of UpdateFeedSignaturesType.
const UpdateFeedSignaturesTypeList UpdateFeedSignaturesType = "conch-update-feed-signatures"

// Valid reports whether t is "conch-update-feed-signatures".
func (t UpdateFeedSignaturesType) Valid() bool {
	switch t {
	case UpdateFeedSignaturesTypeList:
		return true
	}
	return false
}

// UpdateFeedSignaturesV1 is a feed's signature list, <feed>.json.sigs.
type UpdateFeedSignaturesV1 struct {
	Type       UpdateFeedSignaturesType `json:"type"`
	Version    int                      `json:"version"`
	Signatures []UpdateFeedSignatureV1  `json:"signatures"`
}

// UpdateFeedSignatureV1 is one signature by one update key.
type UpdateFeedSignatureV1 struct {
	// KeyID is UpdateKeyID of the key that made it: 16 lowercase hex digits.
	KeyID string `json:"key_id"`
	// Signature is the 64-byte Ed25519 signature over
	// UpdateFeedSigningMessage, as 128 lowercase hex digits.
	Signature string `json:"signature"`
}

var (
	updateKeyIDPattern     = regexp.MustCompile(`^[a-f0-9]{16}$`)
	updateSignaturePattern = regexp.MustCompile(`^[a-f0-9]{128}$`)
)

// UpdateKeyID is a public key's key_id: the lowercase hex of the first
// UpdateKeyIDBytes bytes of SHA-256 over the raw 32-byte Ed25519 public key.
// It returns "" for a key that is not 32 bytes.
func UpdateKeyID(key ed25519.PublicKey) string {
	if len(key) != ed25519.PublicKeySize {
		return ""
	}
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:UpdateKeyIDBytes])
}

// UpdateFeedSigningMessage is the exact message an update key signs for a
// feed: "conch-update-feed-v1" || 0x00 || SHA-256(feedBytes), 53 bytes.
func UpdateFeedSigningMessage(feedBytes []byte) []byte {
	sum := sha256.Sum256(feedBytes)
	msg := make([]byte, 0, len(UpdateFeedSigningDomain)+1+sha256.Size)
	msg = append(msg, UpdateFeedSigningDomain...)
	msg = append(msg, 0x00)
	return append(msg, sum[:]...)
}

// SignUpdateFeed signs a feed's exact bytes with one update key, for
// update-sign and for tests. The key never leaves the caller.
func SignUpdateFeed(feedBytes []byte, key ed25519.PrivateKey) (UpdateFeedSignatureV1, error) {
	if len(key) != ed25519.PrivateKeySize {
		return UpdateFeedSignatureV1{}, errors.New("update key is not an Ed25519 private key")
	}
	if len(feedBytes) == 0 || len(feedBytes) > UpdateFeedMaxBytes {
		return UpdateFeedSignatureV1{}, fmt.Errorf("update feed is empty or larger than %d bytes", UpdateFeedMaxBytes)
	}
	pub, ok := key.Public().(ed25519.PublicKey)
	if !ok {
		return UpdateFeedSignatureV1{}, errors.New("update key has no Ed25519 public key")
	}
	sig := ed25519.Sign(key, UpdateFeedSigningMessage(feedBytes))
	return UpdateFeedSignatureV1{KeyID: UpdateKeyID(pub), Signature: hex.EncodeToString(sig)}, nil
}

// ParseUpdateFeedSignaturesV1 strictly decodes and validates a signature
// list. It checks the size cap before reading anything and the count cap
// before any signature is verified.
func ParseUpdateFeedSignaturesV1(data []byte) (UpdateFeedSignaturesV1, error) {
	var list UpdateFeedSignaturesV1
	if err := decodeStrictUpdateJSON(data, UpdateFeedSignaturesMaxBytes, "update feed signatures", &list); err != nil {
		return UpdateFeedSignaturesV1{}, err
	}
	if err := list.Validate(); err != nil {
		return UpdateFeedSignaturesV1{}, err
	}
	return list, nil
}

// Validate checks the list's type, version, count and every entry's form. A
// list with one malformed entry is refused whole, even if another entry
// would verify.
func (l UpdateFeedSignaturesV1) Validate() error {
	if l.Type != UpdateFeedSignaturesTypeList || l.Version != UpdateFeedSignaturesVersion {
		return errors.New("update feed signatures: wrong type or version")
	}
	if len(l.Signatures) == 0 || len(l.Signatures) > UpdateFeedMaxSignatures {
		return fmt.Errorf("update feed signatures: must list from 1 to %d signatures", UpdateFeedMaxSignatures)
	}
	seen := make(map[string]bool, len(l.Signatures))
	for i, s := range l.Signatures {
		if !updateKeyIDPattern.MatchString(s.KeyID) {
			return fmt.Errorf("update feed signatures: entry %d: key_id is not 16 lowercase hex digits", i)
		}
		if !updateSignaturePattern.MatchString(s.Signature) {
			return fmt.Errorf("update feed signatures: entry %d: signature is not 128 lowercase hex digits", i)
		}
		if seen[s.KeyID] {
			return fmt.Errorf("update feed signatures: entry %d: key_id %s is listed twice", i, s.KeyID)
		}
		seen[s.KeyID] = true
	}
	return nil
}

// VerifyUpdateFeed checks a feed's exact served bytes against its signature
// list and the trusted keys, before the feed is parsed. keys maps each key's
// UpdateKeyID to its public key (internal/updatekeys loads the committed set).
//
// It accepts when any listed signature verifies, under the key its key_id
// names, over UpdateFeedSigningMessage(feedBytes). It fails closed on:
//
//   - an empty key set, or a key set entry that is not a 32-byte key filed
//     under its own UpdateKeyID, or is a small-order point
//     (UpdateKeyHasSmallOrder), under which signatures can be forged;
//   - a feed that is empty or over UpdateFeedMaxBytes;
//   - a signature list that is not exactly the v1 format, is over 4 KiB,
//     lists no signature or more than 8, or has a malformed entry (all
//     refused before any signature is verified);
//   - a list in which no entry names a trusted key (an unknown key_id is
//     skipped, never trusted), or in which no entry that does verifies.
//
// It uses crypto/ed25519's Verify, which refuses a non-canonical S (a
// malleated signature).
func VerifyUpdateFeed(feedBytes, sigsBytes []byte, keys map[string]ed25519.PublicKey) error {
	if len(keys) == 0 {
		return errors.New("update feed: no trusted update keys")
	}
	for id, key := range keys {
		if len(key) != ed25519.PublicKeySize || UpdateKeyID(key) != id || UpdateKeyHasSmallOrder(key) {
			return fmt.Errorf("update feed: trusted key %q is not a 32-byte, full-order Ed25519 key filed under its key_id", id)
		}
	}
	if len(feedBytes) == 0 || len(feedBytes) > UpdateFeedMaxBytes {
		return fmt.Errorf("update feed is empty or larger than %d bytes", UpdateFeedMaxBytes)
	}
	list, err := ParseUpdateFeedSignaturesV1(sigsBytes)
	if err != nil {
		return err
	}
	msg := UpdateFeedSigningMessage(feedBytes)
	known := false
	for _, s := range list.Signatures {
		key, ok := keys[s.KeyID]
		if !ok {
			continue
		}
		known = true
		sig, err := hex.DecodeString(s.Signature)
		if err != nil || len(sig) != ed25519.SignatureSize {
			return errors.New("update feed signatures: undecodable signature")
		}
		if ed25519.Verify(key, msg, sig) {
			return nil
		}
	}
	if !known {
		return errors.New("update feed: no signature by a trusted update key")
	}
	return errors.New("update feed: no signature by a trusted update key verifies")
}
