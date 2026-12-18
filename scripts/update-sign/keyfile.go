package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/scrypt"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// The encrypted key file (format version 1). The layout is in the package
// doc; these constants are its single source.
const (
	keyFileMagic   = "conch-update-key" // 16 bytes
	keyFileVersion = 1
	keyFileKDF     = 1 // scrypt

	// scrypt parameters. keygen writes keyFileLogN; a reader refuses a
	// log2(N) below keyFileMinLogN or above keyFileMaxLogN (the cap bounds
	// the memory a damaged header can ask for: 128·r·2^22 = 4 GiB), and any
	// r or p but these.
	keyFileLogN    = 20
	keyFileMinLogN = 20
	keyFileMaxLogN = 22
	keyFileR       = 8
	keyFileP       = 1

	keyFileSaltLen  = 32
	keyFileNonceLen = chacha20poly1305.NonceSize // 12
	keyFileAEADKey  = chacha20poly1305.KeySize   // 32

	keyFileHeaderLen = len(keyFileMagic) + 5 + keyFileSaltLen + keyFileNonceLen + ed25519.PublicKeySize // 97
	keyFileLen       = keyFileHeaderLen + ed25519.SeedSize + chacha20poly1305.Overhead                  // 145

	// minPassphraseLen is the shortest passphrase keygen accepts, in bytes.
	minPassphraseLen = 16
)

// Header offsets.
const (
	offVersion = len(keyFileMagic)
	offKDF     = offVersion + 1
	offLogN    = offKDF + 1
	offR       = offLogN + 1
	offP       = offR + 1
	offSalt    = offP + 1
	offNonce   = offSalt + keyFileSaltLen
	offPublic  = offNonce + keyFileNonceLen
)

// errWrongPassphrase is the one error a failed open gives: a wrong
// passphrase and a damaged file are indistinguishable by design.
var errWrongPassphrase = errors.New("key file: wrong passphrase, or the file is damaged")

// keyFileHeader is the parsed, checked header of a key file. Everything in
// it is public.
type keyFileHeader struct {
	logN   uint8
	salt   []byte
	nonce  []byte
	public ed25519.PublicKey
}

// keyID is the header's public key's updateschema.UpdateKeyID.
func (h keyFileHeader) keyID() string { return updateschema.UpdateKeyID(h.public) }

// parseKeyFileHeader checks a key file's length, magic, version, KDF and
// scrypt parameters, and returns its header. It reads no secret and needs no
// passphrase; the caller uses the public key to pick the trusted key before
// asking for one.
func parseKeyFileHeader(data []byte) (keyFileHeader, error) {
	if len(data) != keyFileLen {
		return keyFileHeader{}, fmt.Errorf("key file: %d bytes, not the %d of a version %d key file", len(data), keyFileLen, keyFileVersion)
	}
	if string(data[:offVersion]) != keyFileMagic {
		return keyFileHeader{}, errors.New("key file: not a conch update key file (bad magic)")
	}
	if data[offVersion] != keyFileVersion {
		return keyFileHeader{}, fmt.Errorf("key file: unknown format version %d", data[offVersion])
	}
	if data[offKDF] != keyFileKDF {
		return keyFileHeader{}, fmt.Errorf("key file: unknown key derivation %d", data[offKDF])
	}
	logN, r, p := data[offLogN], data[offR], data[offP]
	if logN < keyFileMinLogN || logN > keyFileMaxLogN || r != keyFileR || p != keyFileP {
		return keyFileHeader{}, fmt.Errorf("key file: scrypt parameters log2(N)=%d r=%d p=%d are outside the fixed minimum (log2(N) %d to %d, r=%d, p=%d)",
			logN, r, p, keyFileMinLogN, keyFileMaxLogN, keyFileR, keyFileP)
	}
	pub := ed25519.PublicKey(bytes.Clone(data[offPublic:keyFileHeaderLen]))
	if updateschema.UpdateKeyHasSmallOrder(pub) {
		return keyFileHeader{}, errors.New("key file: its public key is a small-order point")
	}
	return keyFileHeader{
		logN:   logN,
		salt:   data[offSalt:offNonce],
		nonce:  data[offNonce:offPublic],
		public: pub,
	}, nil
}

// deriveFileKey runs scrypt over the passphrase. The caller wipes the result.
func deriveFileKey(passphrase, salt []byte, logN uint8) ([]byte, error) {
	key, err := scrypt.Key(passphrase, salt, 1<<logN, keyFileR, keyFileP, keyFileAEADKey)
	if err != nil {
		return nil, errors.New("key file: key derivation failed")
	}
	return key, nil
}

// sealKeyFile encrypts an Ed25519 private key under a passphrase, with fresh
// random salt and nonce, at the fixed parameters. It does not keep or wipe
// its arguments.
func sealKeyFile(priv ed25519.PrivateKey, passphrase []byte) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("key file: not an Ed25519 private key")
	}
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("key file: not an Ed25519 private key")
	}
	out := make([]byte, keyFileHeaderLen, keyFileLen)
	copy(out, keyFileMagic)
	out[offVersion] = keyFileVersion
	out[offKDF] = keyFileKDF
	out[offLogN] = keyFileLogN
	out[offR] = keyFileR
	out[offP] = keyFileP
	if _, err := rand.Read(out[offSalt:offPublic]); err != nil { // salt and nonce
		return nil, errors.New("key file: no randomness")
	}
	copy(out[offPublic:], pub)

	fileKey, err := deriveFileKey(passphrase, out[offSalt:offNonce], keyFileLogN)
	if err != nil {
		return nil, err
	}
	defer clear(fileKey)
	aead, err := chacha20poly1305.New(fileKey)
	if err != nil {
		return nil, errors.New("key file: cipher setup failed")
	}
	header := out[:keyFileHeaderLen]
	seed := priv.Seed() // a copy, wiped below
	defer clear(seed)
	return aead.Seal(out, out[offNonce:offPublic], seed, header), nil
}

// openKeyFile decrypts a key file. On success the caller owns the returned
// private key and must wipe it (clear) when done. Errors never carry key
// material or the passphrase.
func openKeyFile(data, passphrase []byte) (ed25519.PrivateKey, error) {
	h, err := parseKeyFileHeader(data)
	if err != nil {
		return nil, err
	}
	fileKey, err := deriveFileKey(passphrase, h.salt, h.logN)
	if err != nil {
		return nil, err
	}
	defer clear(fileKey)
	aead, err := chacha20poly1305.New(fileKey)
	if err != nil {
		return nil, errors.New("key file: cipher setup failed")
	}
	seed, err := aead.Open(nil, h.nonce, data[keyFileHeaderLen:], data[:keyFileHeaderLen])
	if err != nil {
		return nil, errWrongPassphrase
	}
	defer clear(seed)
	if len(seed) != ed25519.SeedSize {
		return nil, errWrongPassphrase
	}
	priv := ed25519.NewKeyFromSeed(seed)
	if !bytes.Equal(priv[ed25519.SeedSize:], h.public) {
		clear(priv)
		return nil, errors.New("key file: the decrypted key does not match the public key in its header")
	}
	return priv, nil
}
