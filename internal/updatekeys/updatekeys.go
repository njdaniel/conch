// Package updatekeys holds the one committed list of public keys trusted to
// sign desktop update feeds (ADR-022 Decision 3, docs/design/desktop-updates.md
// §3.2 and §3.9, issue #2972).
//
// Input: keys.json in this directory, embedded at build time. Output: Load's
// map from each key's key_id to its Ed25519 public key, the form
// updateschema.VerifyUpdateFeed takes. It owns that file and one rule of its own:
// public test material is never trusted. update-prepare, update-sign and
// update-publish read the keys through Load; the desktop verifier (#2902)
// reads the same file when it is built. Tests never use the embedded set:
// they build their own map, or call Parse.
//
// keys.json is empty until Nick's key ceremony (#2979 fills it). Until then
// Load returns an empty set, and updateschema.VerifyUpdateFeed refuses every feed.
//
// # The format of keys.json
//
// updateschema.UpdateKeysV1 (pkg/updateschema/update_keys.go), decoded strictly:
//
//	{
//	  "type": "conch-update-keys",
//	  "version": 1,
//	  "keys": [
//	    {
//	      "key_id": "<16 lowercase hex: updateschema.UpdateKeyID of the key>",
//	      "public_key": "<64 lowercase hex: the raw 32-byte Ed25519 public key>",
//	      "name": "<lowercase label, for example feed-primary-2026>"
//	    }
//	  ]
//	}
//
// Every field is required and no other is allowed; keys is [] when empty.
// Parse refuses a file over 16 KiB or not exactly this shape (an unknown,
// repeated, null or differently cased key included); a public key that is not
// 32 bytes of lowercase hex; a key_id that is not the key's own
// updateschema.UpdateKeyID; a small-order point (updateschema.UpdateKeyHasSmallOrder:
// under one, signatures can be forged without a private key); a key_id,
// public key or name listed twice; more than 8 keys; and any key whose
// private half is published (the pkg/schema fixture test key and the five
// RFC 8032 §7.1 Ed25519 keys).
//
// Adding a key is a key rotation (design §3.9): one release adds the new key
// while feeds are signed with both; a later release drops the old one. Every
// change to keys.json is Nick's to merge.
package updatekeys

import (
	"crypto/ed25519"
	_ "embed" // keys.json
	"encoding/hex"
	"fmt"

	"github.com/njdaniel/conch/pkg/updateschema"
)

//go:embed keys.json
var embedded []byte

// testOnlyPublicKeys are public keys whose private halves are published, so
// that anyone could sign with them: the fixture test key
// (pkg/schema/testdata/update-feed-TEST-KEY-never-trusted.seed) and the
// five RFC 8032 §7.1 Ed25519 keys (TEST 1, 2, 3, 1024 and SHA(abc)). Parse
// refuses each.
var testOnlyPublicKeys = map[string]string{
	"555ffb032524b6c1b09c5f30c95b97f64c46bb9933c7fa96a1d3e8786e78ef24": "the pkg/schema fixture test key",
	"d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a": "the RFC 8032 TEST 1 key",
	"3d4017c3e843895a92b70aa74d1b7ebc9c982ccf2ec4968cc0cd55f12af4660c": "the RFC 8032 TEST 2 key",
	"fc51cd8e6218a1a38da47ed00230f0580816ed13ba3303ac5deb911548908025": "the RFC 8032 TEST 3 key",
	"278117fc144c72340f67d0f2316e8386ceffbf2b2428c9c51fef7c597f1d426e": "the RFC 8032 TEST 1024 key",
	"ec172b93ad5e563bf4932c70e1245034c35467ef2efd4d64ebf819683467e2bf": "the RFC 8032 TEST SHA(abc) key",
}

// Load returns the committed trusted keys, by key_id. An empty set is not an
// error here; updateschema.VerifyUpdateFeed refuses every feed with it.
func Load() (map[string]ed25519.PublicKey, error) {
	return Parse(embedded)
}

// Parse reads a keys.json and returns its keys by key_id.
func Parse(data []byte) (map[string]ed25519.PublicKey, error) {
	keys, err := updateschema.ParseUpdateKeysV1(data)
	if err != nil {
		return nil, err
	}
	for id, pub := range keys {
		if what, ok := testOnlyPublicKeys[hex.EncodeToString(pub)]; ok {
			return nil, fmt.Errorf("update keys: key %s is %s, which is public test material and never trusted", id, what)
		}
	}
	return keys, nil
}
