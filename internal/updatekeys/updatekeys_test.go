package updatekeys

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/updateschema"
)

func keyList(entries ...string) []byte {
	return []byte(`{"type":"conch-update-keys","version":1,"keys":[` + strings.Join(entries, ",") + `]}`)
}

func entry(pub ed25519.PublicKey, name string) string {
	return `{"key_id":"` + updateschema.UpdateKeyID(pub) + `","public_key":"` + hex.EncodeToString(pub) + `","name":"` + name + `"}`
}

func freshKey(label string) ed25519.PublicKey {
	seed := sha256.Sum256([]byte("updatekeys test " + label))
	return ed25519.NewKeyFromSeed(seed[:]).Public().(ed25519.PublicKey)
}

// The committed file loads. Until the key ceremony (#2979) it is empty, and an
// empty set verifies nothing.
func TestLoadCommitted(t *testing.T) {
	keys, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for id, pub := range keys {
		if updateschema.UpdateKeyID(pub) != id {
			t.Errorf("key %s is filed under another key_id", id)
		}
	}
	if len(keys) == 0 {
		feed, err := os.ReadFile(filepath.Join("..", "..", "pkg", "schema", "testdata", "update-feed-v1.json"))
		if err != nil {
			t.Fatal(err)
		}
		sigs, err := os.ReadFile(filepath.Join("..", "..", "pkg", "schema", "testdata", "update-feed-v1.json.sigs"))
		if err != nil {
			t.Fatal(err)
		}
		if err := updateschema.VerifyUpdateFeed(feed, sigs, keys); err == nil {
			t.Fatal("an empty committed key set verified a feed")
		}
	}
}

func TestParse(t *testing.T) {
	a, b := freshKey("a"), freshKey("b")
	keys, err := Parse(keyList(entry(a, "feed-primary-2026"), entry(b, "feed-backup-2026")))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || !keys[updateschema.UpdateKeyID(a)].Equal(a) || !keys[updateschema.UpdateKeyID(b)].Equal(b) {
		t.Fatalf("Parse = %v", keys)
	}
	empty, err := Parse(keyList())
	if err != nil || len(empty) != 0 {
		t.Fatalf("an empty list = %v, %v; want an empty set", empty, err)
	}

	misfiled := strings.Replace(entry(a, "a"), updateschema.UpdateKeyID(a), updateschema.UpdateKeyID(b), 1)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"an empty file", nil},
		{"not JSON", []byte("ssh-ed25519 AAAA")},
		{"keys missing", []byte(`{"type":"conch-update-keys","version":1}`)},
		{"an unknown field", []byte(`{"type":"conch-update-keys","version":1,"keys":[],"comment":"x"}`)},
		{"a malformed key", keyList(`{"key_id":"` + updateschema.UpdateKeyID(a) + `","public_key":"zz","name":"a"}`)},
		{"a key of 31 bytes", keyList(`{"key_id":"` + updateschema.UpdateKeyID(a) + `","public_key":"` + hex.EncodeToString(a[:31]) + `","name":"a"}`)},
		{"a key_id that does not match its key", keyList(misfiled)},
		{"a duplicate key_id", keyList(entry(a, "a"), entry(a, "b"))},
		{"a duplicate name", keyList(entry(a, "a"), entry(b, "a"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse(tc.data); err == nil {
				t.Fatal("refused key list was accepted")
			}
		})
	}
}

// Public test material is never loadable, even in an otherwise valid file,
// and the list of it cannot drift from the fixture it names.
func TestParseRefusesTestKeys(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "pkg", "schema", "testdata", "update-feed-TEST-KEY-never-trusted.seed"))
	if err != nil {
		t.Fatal(err)
	}
	var seed []byte
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			if seed, err = hex.DecodeString(line); err != nil {
				t.Fatal(err)
			}
		}
	}
	fixture := ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)
	if _, ok := testOnlyPublicKeys[hex.EncodeToString(fixture)]; !ok {
		t.Fatal("the pkg/schema fixture test key is not in testOnlyPublicKeys")
	}
	if len(testOnlyPublicKeys) != 6 {
		t.Fatalf("testOnlyPublicKeys has %d keys, want the fixture key and the five RFC 8032 §7.1 keys", len(testOnlyPublicKeys))
	}
	// Each RFC 8032 §7.1 key on the list is the public half of the RFC's own
	// SECRET KEY, so the list holds exactly those five keys.
	for _, secret := range []string{
		"9d61b19deffd5a60ba844af492ec2cc44449c5697b326919703bac031cae7f60", // TEST 1
		"4ccd089b28ff96da9db6c346ec114e0f5b8a319f35aba624da8cf6ed4fb8a6fb", // TEST 2
		"c5aa8df43f9f837bedb7442f31dcb7b166d38535076f094b85ce3a2e0b4458f7", // TEST 3
		"f5e5767cf153319517630f226876b86c8160cc583bc013744c6bf255f5cc0ee5", // TEST 1024
		"833fe62409237b9d62ec77587520911e9a759cec1d19755b7da901b96dca3d42", // TEST SHA(abc)
	} {
		raw, err := hex.DecodeString(secret)
		if err != nil {
			t.Fatal(err)
		}
		pub := ed25519.NewKeyFromSeed(raw).Public().(ed25519.PublicKey)
		if _, ok := testOnlyPublicKeys[hex.EncodeToString(pub)]; !ok {
			t.Errorf("the RFC 8032 key %x is not in testOnlyPublicKeys", pub)
		}
	}
	for hexKey, what := range testOnlyPublicKeys {
		raw, err := hex.DecodeString(hexKey)
		if err != nil {
			t.Fatal(err)
		}
		pub := ed25519.PublicKey(raw)
		if _, err := Parse(keyList(entry(freshKey("ok"), "ok"), entry(pub, "test"))); err == nil {
			t.Errorf("%s was loadable", what)
		}
	}
	// The pkg/schema fixture key list is valid for pkg/schema and refused here.
	fixtureList, err := os.ReadFile(filepath.Join("..", "..", "pkg", "schema", "testdata", "update-keys-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := updateschema.ParseUpdateKeysV1(fixtureList); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(fixtureList); err == nil {
		t.Fatal("the pkg/schema fixture key list was loadable")
	}
}

// A small-order key is never loadable, beside a good key or alone, in
// either sign: under the identity, R = the base point and S = 1 verifies
// every message.
func TestParseRefusesSmallOrderKeys(t *testing.T) {
	for _, encoding := range []string{
		"0100000000000000000000000000000000000000000000000000000000000000", // the identity
		"0000000000000000000000000000000000000000000000000000000000000000",
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	} {
		for _, sign := range []byte{0x00, 0x80} {
			raw, err := hex.DecodeString(encoding)
			if err != nil {
				t.Fatal(err)
			}
			raw[31] |= sign
			pub := ed25519.PublicKey(raw)
			if _, err := Parse(keyList(entry(freshKey("ok"), "ok"), entry(pub, "small"))); err == nil {
				t.Errorf("small-order key %x was loadable", raw)
			}
			if _, err := Parse(keyList(entry(pub, "small"))); err == nil {
				t.Errorf("small-order key %x was loadable alone", raw)
			}
		}
	}
}
