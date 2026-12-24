package schema

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"testing"
)

func TestUpdateKeysGolden(t *testing.T) {
	for name, want := range map[string]int{"update-keys-v1.json": 2, "update-keys-v1-empty.json": 0} {
		t.Run(name, func(t *testing.T) {
			assertGoldenFixture(t, name, func() any { return new(UpdateKeysV1) })
			keys, err := ParseUpdateKeysV1(readUpdateFixture(t, name))
			if err != nil {
				t.Fatal(err)
			}
			if len(keys) != want {
				t.Fatalf("%d keys, want %d", len(keys), want)
			}
		})
	}
	// The fixture list verifies the fixture feed: the formats fit together.
	keys, err := ParseUpdateKeysV1(readUpdateFixture(t, "update-keys-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyUpdateFeed(readUpdateFixture(t, "update-feed-v1.json"), readUpdateFixture(t, "update-feed-v1.json.sigs"), keys); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateKeysRefusals(t *testing.T) {
	golden := string(readUpdateFixture(t, "update-keys-v1.json"))
	const first = `"key_id": "55d5756922a9b4eb"`
	const firstKey = `"public_key": "555ffb032524b6c1b09c5f30c95b97f64c46bb9933c7fa96a1d3e8786e78ef24"`
	for _, tc := range []struct{ name, old, replacement string }{
		{"an unknown key", `"name": "rfc8032-test-1"`, `"name": "rfc8032-test-1", "expires": "2027-01-01"`},
		{"a repeated field", first, `"key_id": "21fe31dfa154a261", ` + first},
		{"a field in another case", first, `"Key_ID": "55d5756922a9b4eb"`},
		{"a null keys", `"keys": [`, `"keys": null, "x": [`},
		{"another type", `"conch-update-keys"`, `"conch-update-feed"`},
		{"version 2", `"version": 1`, `"version": 2`},
		{"a key_id that is not the key's", first, `"key_id": "21fe31dfa154a261"`},
		{"a key_id in uppercase", first, `"key_id": "55D5756922A9B4EB"`},
		{"a malformed public key", firstKey, `"public_key": "not-a-key"`},
		{"a short public key", firstKey, `"public_key": "555ffb032524b6c1b09c5f30c95b97f64c46bb9933c7fa96a1d3e8786e78ef"`},
		{"an uppercase public key", firstKey, strings.ToUpper(firstKey)},
		{"a base64 public key", firstKey, `"public_key": "VV/7AyUktsGwnF8wyVuX9kxGu5kzx/qWodPoeG5470=="`},
		{"a bad name", `"name": "rfc8032-test-1"`, `"name": "RFC 8032"`},
		{"an empty name", `"name": "rfc8032-test-1"`, `"name": ""`},
		{"a repeated name", `"name": "rfc8032-test-1"`, `"name": "test-key-never-trusted"`},
		{"a repeated key", `"key_id": "21fe31dfa154a261",
      "public_key": "d75a980182b10ab7d54bfed3c964073a0ee172f3daa62325af021a68f707511a"`, first + `,
      ` + firstKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(golden, tc.old, tc.replacement, 1)
			if mutated == golden {
				t.Fatal("fixture mutation did not apply")
			}
			if _, err := ParseUpdateKeysV1([]byte(mutated)); err == nil {
				t.Fatal("refused key list was accepted")
			}
		})
	}
	t.Run("the key cap, and one more", func(t *testing.T) {
		list := func(n int) []byte {
			var b strings.Builder
			b.WriteString(`{"type":"conch-update-keys","version":1,"keys":[`)
			for i := range n {
				if i > 0 {
					b.WriteString(",")
				}
				seed := sha256.Sum256([]byte("k" + strconv.Itoa(i)))
				pub := ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
				b.WriteString(`{"key_id":"` + UpdateKeyID(pub) + `","public_key":"` + hex.EncodeToString(pub) + `","name":"k` + strconv.Itoa(i) + `"}`)
			}
			b.WriteString(`]}`)
			return []byte(b.String())
		}
		if keys, err := ParseUpdateKeysV1(list(UpdateKeysMax)); err != nil || len(keys) != UpdateKeysMax {
			t.Fatalf("the key cap was refused: %v", err)
		}
		if _, err := ParseUpdateKeysV1(list(UpdateKeysMax + 1)); err == nil {
			t.Fatal("more than the key cap was accepted")
		}
	})
	for _, data := range []string{"", `{"type":"conch-update-keys","version":1}`, golden + "{}", golden + strings.Repeat(" ", UpdateKeysMaxBytes)} {
		if _, err := ParseUpdateKeysV1([]byte(data)); err == nil {
			t.Errorf("refused key list was accepted: %.60q", data)
		}
	}
}

func updateKeysWith(pub []byte) []byte {
	return []byte(`{"type":"conch-update-keys","version":1,"keys":[{"key_id":"` + UpdateKeyID(pub) +
		`","public_key":"` + hex.EncodeToString(pub) + `","name":"k"}]}`)
}

// libsodiumSmallOrderKeys is libsodium's ge25519_has_small_order blocklist,
// copied here from libsodium rather than read from pkg/updateschema's own
// unexported list (the types moved there in #3032), so the test checks the
// implementation against the source and not against itself.
var libsodiumSmallOrderKeys = [...]string{
	"0000000000000000000000000000000000000000000000000000000000000000", // 0, order 4
	"0100000000000000000000000000000000000000000000000000000000000000", // 1, order 1
	"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
	"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
	"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p-1, order 2
	"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p (0, non-canonical), order 4
	"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // p+1 (1, non-canonical), order 1
}

// Every encoding on libsodium's small-order blocklist, with either sign bit,
// is refused by the key list and by VerifyUpdateFeed's key-set check.
func TestUpdateKeysRefuseSmallOrder(t *testing.T) {
	feed := readUpdateFixture(t, "update-feed-v1.json")
	sigs := readUpdateFixture(t, "update-feed-v1.json.sigs")
	for _, encoding := range libsodiumSmallOrderKeys {
		for _, sign := range []byte{0x00, 0x80} {
			pub := ed25519.PublicKey(hexBytes(t, encoding))
			pub[31] |= sign
			t.Run(hex.EncodeToString(pub), func(t *testing.T) {
				if !UpdateKeyHasSmallOrder(pub) {
					t.Fatal("UpdateKeyHasSmallOrder = false")
				}
				if _, err := ParseUpdateKeysV1(updateKeysWith(pub)); err == nil {
					t.Fatal("a small-order key was loadable")
				}
				keys := keySet(updateTestKey(t))
				keys[UpdateKeyID(pub)] = pub
				if err := VerifyUpdateFeed(feed, sigs, keys); err == nil {
					t.Fatal("VerifyUpdateFeed accepted a key set holding a small-order key")
				}
			})
		}
	}
	for _, pub := range []string{updateTestKeyPublic, rfc8032Vectors[0].public, rfc8032Vectors[1].public, rfc8032Vectors[2].public} {
		if UpdateKeyHasSmallOrder(hexBytes(t, pub)) {
			t.Errorf("full-order key %s reported as small-order", pub)
		}
	}
	if !UpdateKeyHasSmallOrder(nil) || !UpdateKeyHasSmallOrder(make([]byte, 31)) {
		t.Error("a key of the wrong length is not refused")
	}
}

// Why: under the identity point (01 then 31 zero bytes), the signature
// R = the base point, S = 1 passes crypto/ed25519.Verify for every message,
// so anyone could sign any feed. It would have verified; it is now refused
// at load and at verification.
func TestUpdateKeysSmallOrderForgery(t *testing.T) {
	identity := ed25519.PublicKey(hexBytes(t, "0100000000000000000000000000000000000000000000000000000000000000"))
	const basePoint = "5866666666666666666666666666666666666666666666666666666666666666"
	const forged = basePoint + "0100000000000000000000000000000000000000000000000000000000000000"
	feed := readUpdateFixture(t, "update-feed-v1.json")
	for _, msg := range [][]byte{nil, []byte("anything"), UpdateFeedSigningMessage(feed)} {
		if !ed25519.Verify(identity, msg, hexBytes(t, forged)) {
			t.Fatalf("the forged signature does not verify under crypto/ed25519 for %q; this test no longer shows the attack", msg)
		}
	}
	sigs := encodeSigs(t, UpdateFeedSignatureV1{KeyID: UpdateKeyID(identity), Signature: forged})
	if err := VerifyUpdateFeed(feed, sigs, map[string]ed25519.PublicKey{UpdateKeyID(identity): identity}); err == nil {
		t.Fatal("a feed forged under the identity key verified")
	}
	if _, err := ParseUpdateKeysV1(updateKeysWith(identity)); err == nil {
		t.Fatal("the identity key was loadable")
	}
}
