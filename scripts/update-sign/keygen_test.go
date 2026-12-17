package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/njdaniel/conch/internal/updatekeys"
	"github.com/njdaniel/conch/pkg/updateschema"
)

// TestKeygenThenProve follows the ceremony order (design §3.9) with a
// throwaway key: keygen, commit the public half (here: a keys.json built from
// keygen's entry), prove. prove leaves the ledger untouched.
func TestKeygenThenProve(t *testing.T) {
	heavy(t)
	f := newFixture(t, bundleSpec{})
	keysOut := filepath.Join(f.root, "new-keys")
	var out bytes.Buffer
	pass := "TEST-ONLY keygen passphrase, throwaway" // #nosec G101 -- a throwaway test passphrase.
	if err := run([]string{"keygen", "--name", "test-only-feed-key", "--out", keysOut}, f.env(&out, pass+"\n"+pass+"\n", nil)); err != nil {
		t.Fatalf("keygen: %v\n%s", err, out.String())
	}
	if strings.Contains(out.String(), pass) {
		t.Error("keygen printed the passphrase")
	}
	keyPath := filepath.Join(keysOut, "test-only-feed-key.key")
	info, err := os.Stat(keyPath)
	if err != nil || info.Mode().Perm() != 0o600 || info.Size() != int64(keyFileLen) {
		t.Fatalf("key file: %v %v", info, err)
	}
	if dir, err := os.Stat(keysOut); err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("key directory mode: %v %v", dir, err)
	}
	entry, err := os.ReadFile(filepath.Join(keysOut, "test-only-feed-key.public.json")) // #nosec G304 -- test temp directory.
	if err != nil {
		t.Fatal(err)
	}
	var k updateschema.UpdateKeyV1
	if err := json.Unmarshal(entry, &k); err != nil {
		t.Fatal(err)
	}
	keysJSON, _ := json.Marshal(updateschema.UpdateKeysV1{Type: updateschema.UpdateKeysTypeList, Version: 1, Keys: []updateschema.UpdateKeyV1{k}})
	trusted, err := updatekeys.Parse(keysJSON)
	if err != nil || len(trusted) != 1 {
		t.Fatalf("keygen's entry does not load as keys.json: %v", err)
	}
	if !strings.Contains(out.String(), k.KeyID) || !strings.Contains(out.String(), k.PublicKey) {
		t.Errorf("keygen did not report the key:\n%s", out.String())
	}

	// A ledger beside it, to show prove never touches one.
	seedLedger(t, f.ledger, linux, alphaTags(32, 32), "2026-12-01T00:00:00Z", keyA)
	ledgerBefore := tree(t, f.ledger)

	proof := filepath.Join(f.root, "proof")
	out.Reset()
	if err := run([]string{"prove", "--key", keyPath, "--out", proof}, f.env(&out, pass+"\n", trusted)); err != nil {
		t.Fatalf("prove: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "Proved: key "+k.KeyID) {
		t.Errorf("prove output:\n%s", out.String())
	}
	feedBytes, err := os.ReadFile(filepath.Join(proof, "prove-"+k.KeyID+".json")) // #nosec G304 -- test temp directory.
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := os.ReadFile(filepath.Join(proof, "prove-"+k.KeyID+".json.sigs")) // #nosec G304 -- test temp directory.
	if err != nil {
		t.Fatal(err)
	}
	feed, err := updateschema.VerifyAndParseUpdateFeedV1(feedBytes, sigs, trusted, updateschema.UpdateChannelAlpha, linux)
	if err != nil {
		t.Fatal(err)
	}
	if len(feed.Releases) != 0 || feed.ExpiresAt != proveExpiresAt || !mustTime(t, feed.ExpiresAt).Before(testNow) {
		t.Errorf("proof feed is not the fixed, expired, empty one: %+v", feed)
	}
	if !maps.Equal(tree(t, f.ledger), ledgerBefore) {
		t.Error("prove changed the ledger")
	}

	// Wrong passphrase: no proof.
	out.Reset()
	if err := run([]string{"prove", "--key", keyPath}, f.env(&out, "TEST-ONLY not it\n", trusted)); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Errorf("prove with a wrong passphrase: %v", err)
	}
}

func TestKeygenRefused(t *testing.T) {
	long := "TEST-ONLY long enough passphrase"
	cases := []struct {
		name  string
		args  func(dir string) []string
		input string
		want  string
	}{
		{"passphrases differ", nil, long + "\n" + long + "x\n", "differ"},
		{"passphrase too short", nil, "short\nshort\n", "at least 16 bytes"},
		{"no passphrase", nil, "", "could not read the passphrase"},
		{"bad name", func(dir string) []string { return []string{"keygen", "--name", "Feed Key", "--out", dir} }, long + "\n" + long + "\n", "--name"},
		{"existing key", func(dir string) []string {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "k.key"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			return []string{"keygen", "--name", "k", "--out", dir}
		}, long + "\n" + long + "\n", "never overwrites"},
		{"no name", func(dir string) []string { return []string{"keygen", "--out", dir} }, "", "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "keys")
			args := []string{"keygen", "--name", "k", "--out", dir}
			if tc.args != nil {
				args = tc.args(dir)
			}
			var out bytes.Buffer
			e := env{con: console{in: strings.NewReader(tc.input), out: &out}}
			err := run(args, e)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(filepath.Join(dir, "k.public.json")); err == nil {
				t.Error("a public key file was written")
			}
		})
	}
}

func TestProveRefused(t *testing.T) {
	dir := t.TempDir()
	key := writeKeyFile(t, dir, keyC)
	cases := []struct {
		name    string
		args    []string
		trusted map[string]ed25519.PublicKey
		want    string
	}{
		{"no committed keys", []string{"prove", "--key", key}, trustedOf(), "lists no keys"},
		{"key not committed", []string{"prove", "--key", key}, trustedOf(keyA), "not in internal/updatekeys/keys.json"},
		{"out exists", []string{"prove", "--key", key, "--out", dir}, trustedOf(keyC), "already exists"},
		{"no key", []string{"prove"}, trustedOf(keyC), "usage"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			e := env{con: console{in: strings.NewReader(""), out: &out}, trusted: func() (map[string]ed25519.PublicKey, error) { return tc.trusted, nil }}
			if err := run(tc.args, e); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
