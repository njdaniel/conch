package main

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func TestKeyFileRoundTrip(t *testing.T) {
	heavy(t)
	data := sealedKey(t, keyA)
	if len(data) != keyFileLen || keyFileLen != 145 || keyFileHeaderLen != 97 {
		t.Fatalf("key file is %d bytes (header %d)", len(data), keyFileHeaderLen)
	}
	h, err := parseKeyFileHeader(data)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:16]) != "conch-update-key" || data[16] != 1 || data[17] != 1 || h.logN != 20 || data[19] != 8 || data[20] != 1 {
		t.Errorf("header = %x", data[:keyFileHeaderLen])
	}
	if !h.public.Equal(pubOf(keyA)) {
		t.Error("header public key is not the key's")
	}
	if bytes.Contains(data, keyA.Seed()) {
		t.Error("the seed is in the file in the clear")
	}
	priv, err := openKeyFile(data, []byte(testPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	if !priv.Equal(keyA) {
		t.Error("opened a different key")
	}
	// Two sealings of one key differ (fresh salt and nonce).
	again, err := sealKeyFile(keyA, []byte(testPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again[offSalt:], data[offSalt:]) {
		t.Error("salt and nonce were reused")
	}
}

// TestKeyFileRefused: a wrong passphrase, any changed header byte or
// ciphertext byte, and scrypt parameters outside the fixed minimum are all
// refused, and no error text carries the passphrase or key material.
func TestKeyFileRefused(t *testing.T) {
	flip := func(off int) func([]byte) []byte {
		return func(b []byte) []byte { b[off] ^= 0x01; return b }
	}
	set := func(off int, v byte) func([]byte) []byte {
		return func(b []byte) []byte { b[off] = v; return b }
	}
	cases := []struct {
		name   string
		edit   func([]byte) []byte
		pass   string
		want   string
		scrypt bool // the case runs the key derivation (slow)
	}{
		{"wrong passphrase", nil, "TEST-ONLY wrong passphrase", "wrong passphrase", true},
		{"empty passphrase", nil, "", "wrong passphrase", true},
		{"tampered magic", flip(0), testPassphrase, "bad magic", false},
		{"unknown version", set(offVersion, 2), testPassphrase, "unknown format version", false},
		{"unknown key derivation", set(offKDF, 2), testPassphrase, "unknown key derivation", false},
		{"log2(N) below the minimum", set(offLogN, 19), testPassphrase, "outside the fixed minimum", false},
		{"log2(N) far below the minimum", set(offLogN, 10), testPassphrase, "outside the fixed minimum", false},
		{"log2(N) above the cap", set(offLogN, 23), testPassphrase, "outside the fixed minimum", false},
		{"r below the minimum", set(offR, 1), testPassphrase, "outside the fixed minimum", false},
		{"p changed", set(offP, 2), testPassphrase, "outside the fixed minimum", false},
		{"tampered salt", flip(offSalt), testPassphrase, "wrong passphrase", true},
		{"tampered nonce", flip(offNonce), testPassphrase, "wrong passphrase", true},
		{"tampered public key", flip(offPublic + 5), testPassphrase, "wrong passphrase", true},
		{"tampered ciphertext", flip(keyFileHeaderLen), testPassphrase, "wrong passphrase", true},
		{"tampered tag", flip(keyFileLen - 1), testPassphrase, "wrong passphrase", true},
		{"truncated", func(b []byte) []byte { return b[:keyFileLen-1] }, testPassphrase, "not the 145 of", false},
		{"trailing byte", func(b []byte) []byte { return append(b, 0) }, testPassphrase, "not the 145 of", false},
		{"small-order public key", func(b []byte) []byte {
			copy(b[offPublic:], append([]byte{1}, make([]byte, 31)...))
			return b
		}, testPassphrase, "small-order", false},
	}
	secretHex := hex.EncodeToString(keyA.Seed())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.scrypt {
				heavy(t)
			}
			data := sealedKey(t, keyA)
			if tc.edit != nil {
				data = tc.edit(data)
			}
			if !tc.scrypt {
				if _, err := parseKeyFileHeader(data); err == nil {
					t.Fatal("the header was accepted; this case would run scrypt")
				}
			}
			priv, err := openKeyFile(data, []byte(tc.pass))
			if err == nil || priv != nil {
				t.Fatal("opened")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if tc.want == "wrong passphrase" && !errors.Is(err, errWrongPassphrase) {
				t.Errorf("err = %v is not errWrongPassphrase", err)
			}
			if strings.Contains(err.Error(), testPassphrase) || strings.Contains(err.Error(), secretHex) {
				t.Error("error text carries a secret")
			}
		})
	}
}
