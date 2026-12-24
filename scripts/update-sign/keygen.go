package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// cmdKeygen is "keygen --name NAME --out DIR" (design §3.9): it creates an
// Ed25519 feed key and writes DIR/NAME.key, the private half encrypted under
// a passphrase typed twice, and DIR/NAME.public.json, the keys.json entry
// for the public half. The decrypted key is never written anywhere.
func cmdKeygen(args []string, e env) error {
	flags := flag.NewFlagSet("keygen", flag.ContinueOnError)
	flags.SetOutput(e.con.out)
	name := flags.String("name", "", "the key's label in keys.json, for example feed-primary-2026 (required)")
	outDir := flags.String("out", "", "the directory for NAME.key and NAME.public.json (required)")
	pos, err := parseInterleaved(flags, args)
	if err != nil {
		return err
	}
	if *name == "" || *outDir == "" || len(pos) != 0 {
		return errors.New("usage: update-sign keygen --name NAME --out DIR")
	}
	// The name is checked by the same rule keys.json is (any valid key).
	if _, err := keyEntry(*name, ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))); err != nil {
		return fmt.Errorf("--name: %w", err)
	}
	if err := os.Mkdir(*outDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	if err := lstatDir(*outDir); err != nil {
		return err
	}
	keyPath := filepath.Join(*outDir, *name+".key")
	pubPath := filepath.Join(*outDir, *name+".public.json")
	for _, p := range []string{keyPath, pubPath} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s already exists; keygen never overwrites a key", p)
		}
	}

	pass, err := e.con.secret("New passphrase for " + *name + ": ")
	if err != nil {
		return err
	}
	defer clear(pass)
	if len(pass) < minPassphraseLen {
		return fmt.Errorf("the passphrase must be at least %d bytes", minPassphraseLen)
	}
	again, err := e.con.secret("Type it again: ")
	if err != nil {
		return err
	}
	same := bytes.Equal(pass, again)
	clear(again)
	if !same {
		return errors.New("the passphrases differ; no key was created")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return errors.New("key generation failed")
	}
	defer clear(priv)
	if updateschema.UpdateKeyHasSmallOrder(pub) {
		return errors.New("generated a small-order key; run keygen again")
	}
	entry, err := keyEntry(*name, priv)
	if err != nil {
		return err
	}
	sealed, err := sealKeyFile(priv, pass)
	if err != nil {
		return err
	}
	if err := writeNew(keyPath, sealed, 0o600); err != nil {
		return err
	}
	// Read the file back and open it with the passphrase, so a key that
	// cannot be opened is found now, not at the first signing.
	back, err := readRegular(*outDir, []string{*name + ".key"}, keyFileLen)
	if err != nil {
		return err
	}
	check, err := openKeyFile(back, pass)
	if err != nil {
		return fmt.Errorf("the written key file does not open: %w", err)
	}
	ok := check.Equal(priv)
	clear(check)
	if !ok {
		return errors.New("the written key file holds a different key")
	}
	if err := writeNew(pubPath, entry, 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.con.out, "Created update key %s (%s)\n  public key: %s\n  encrypted private key: %s\n  keys.json entry: %s\n",
		updateschema.UpdateKeyID(pub), *name, hex.EncodeToString(pub), keyPath, pubPath)
	return err
}

// keyEntry is the keys.json entry for priv's public half, checked by
// updateschema.UpdateKeysV1's own rules (name pattern, key_id, small order).
func keyEntry(name string, priv ed25519.PrivateKey) ([]byte, error) {
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("not an Ed25519 key")
	}
	k := updateschema.UpdateKeyV1{KeyID: updateschema.UpdateKeyID(pub), PublicKey: hex.EncodeToString(pub), Name: name}
	list := updateschema.UpdateKeysV1{Type: updateschema.UpdateKeysTypeList, Version: updateschema.UpdateKeysVersion, Keys: []updateschema.UpdateKeyV1{k}}
	if _, err := list.Keyring(); err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(k, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// The proof feed signed by prove: fixed, already expired, offering nothing.
const (
	proveIssuedAt  = "2000-01-01T00:00:00Z"
	proveExpiresAt = "2000-01-01T00:00:01Z"
)

// cmdProve is "prove --key FILE [--out DIR]" (design §3.9, the backup
// proof): it signs the fixed, already-expired, zero-release proof feed with
// the key and verifies it against the committed public key, the way a client
// would. It never reads or writes the ledger. With --out it writes the
// proof feed and its signatures there, for checking in a test build.
func cmdProve(args []string, e env) error {
	flags := flag.NewFlagSet("prove", flag.ContinueOnError)
	flags.SetOutput(e.con.out)
	keyPath := flags.String("key", "", "the encrypted update key file to prove (required)")
	outDir := flags.String("out", "", "optional: a new directory for the proof feed and signatures")
	pos, err := parseInterleaved(flags, args)
	if err != nil {
		return err
	}
	if *keyPath == "" || len(pos) != 0 {
		return errors.New("usage: update-sign prove --key FILE [--out DIR]")
	}
	trusted, err := e.trusted()
	if err != nil {
		return err
	}
	if len(trusted) == 0 {
		return errors.New("internal/updatekeys/keys.json lists no keys: commit the public halves and rebuild before prove")
	}
	if *outDir != "" {
		if _, err := os.Lstat(*outDir); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("--out %s already exists; give a new directory", *outDir)
		}
	}
	files, err := readKeyFiles([]string{*keyPath}, trusted)
	if err != nil {
		return err
	}
	pl := plan{platform: updateschema.UpdatePlatformLinuxX64}
	pl.feed = updateschema.UpdateFeedV1{
		Type: updateschema.UpdateFeedTypeFeed, Version: updateschema.UpdateFeedVersion, Component: updateschema.UpdateComponentDesktop,
		Channel: updateschema.UpdateChannelAlpha, Platform: pl.platform,
		IssuedAt: proveIssuedAt, ExpiresAt: proveExpiresAt, Releases: []updateschema.UpdateFeedReleaseV1{},
	}
	if pl.bytes, err = encodeFeed(pl.feed); err != nil {
		return err
	}
	keys, err := unlock(e.con, files)
	if err != nil {
		return err
	}
	sigs, err := signFeed(pl, keys, trusted)
	wipeKeys(keys)
	if err != nil {
		return err
	}
	id := files[0].header.keyID()
	// Verify again under this key alone: the proof is of this key.
	only := map[string]ed25519.PublicKey{id: trusted[id]}
	if _, err := updateschema.VerifyAndParseUpdateFeedV1(pl.bytes, sigs, only, pl.feed.Channel, pl.platform); err != nil {
		return fmt.Errorf("proof failed: %w", err)
	}
	if *outDir != "" {
		if err := os.Mkdir(*outDir, 0o755); err != nil { // #nosec G301 -- the proof is public.
			return err
		}
		base := filepath.Join(*outDir, "prove-"+id+".json")
		if err := writeNew(base, pl.bytes, 0o644); err != nil {
			return err
		}
		if err := writeNew(base+".sigs", sigs, 0o644); err != nil {
			return err
		}
	}
	_, err = fmt.Fprintf(e.con.out, "Proved: key %s signed the fixed test feed (expired %s, no releases), and it verifies against the committed public key.\n", id, proveExpiresAt)
	return err
}
