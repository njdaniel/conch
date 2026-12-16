package updatekeys

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/pkg/schema"
)

func keyList(entries ...string) []byte {
	return []byte(`{"type":"conch-update-keys","version":1,"keys":[` + strings.Join(entries, ",") + `]}`)
}

func entry(pub ed25519.PublicKey, name string) string {
	return `{"key_id":"` + schema.UpdateKeyID(pub) + `","public_key":"` + hex.EncodeToString(pub) + `","name":"` + name + `"}`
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
		if schema.UpdateKeyID(pub) != id {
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
		if err := schema.VerifyUpdateFeed(feed, sigs, keys); err == nil {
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
	if len(keys) != 2 || !keys[schema.UpdateKeyID(a)].Equal(a) || !keys[schema.UpdateKeyID(b)].Equal(b) {
		t.Fatalf("Parse = %v", keys)
	}
	empty, err := Parse(keyList())
	if err != nil || len(empty) != 0 {
		t.Fatalf("an empty list = %v, %v; want an empty set", empty, err)
	}

	misfiled := strings.Replace(entry(a, "a"), schema.UpdateKeyID(a), schema.UpdateKeyID(b), 1)
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"an empty file", nil},
		{"not JSON", []byte("ssh-ed25519 AAAA")},
		{"keys missing", []byte(`{"type":"conch-update-keys","version":1}`)},
		{"an unknown field", []byte(`{"type":"conch-update-keys","version":1,"keys":[],"comment":"x"}`)},
		{"a malformed key", keyList(`{"key_id":"` + schema.UpdateKeyID(a) + `","public_key":"zz","name":"a"}`)},
		{"a key of 31 bytes", keyList(`{"key_id":"` + schema.UpdateKeyID(a) + `","public_key":"` + hex.EncodeToString(a[:31]) + `","name":"a"}`)},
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
	if len(testOnlyPublicKeys) != 4 {
		t.Fatalf("testOnlyPublicKeys has %d keys, want the fixture key and RFC 8032 TEST 1 to 3", len(testOnlyPublicKeys))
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
	if _, err := schema.ParseUpdateKeysV1(fixtureList); err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(fixtureList); err == nil {
		t.Fatal("the pkg/schema fixture key list was loadable")
	}
}
