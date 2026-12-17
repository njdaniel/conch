// Command update-sign is the offline signer for desktop update feeds, the
// trust root of desktop updates (ADR-022 Decision 3; docs/design/
// desktop-updates.md §3.3 and §3.9; issue #2975). Signing a release into a
// channel is the promotion.
//
// It runs only in Nick's clean signing environment, built there from source
// at the commit hash Nick reads on the merged PR. Agents may build and test
// it; agents never run it with real keys. Every change to it is a PR Nick
// merges himself.
//
// Input: a bundle from update-prepare (or, with --refresh, none), the
// ledger, encrypted key files, and passphrases typed at the terminal.
// Output: a signed bundle directory holding only the publishable tree,
// v1/desktop/<channel>/<platform>.json and .json.sigs, and the updated
// ledger. It owns the derivation of every signed byte, the ledger, and the
// key-file format below.
//
// # Usage
//
//	update-sign sign --ledger DIR --key FILE [--key FILE] --out DIR [--new-feed] BUNDLE
//	update-sign sign --ledger DIR --key FILE [--key FILE] --out DIR --refresh CHANNEL
//	update-sign --refresh CHANNEL --ledger DIR --key FILE --out DIR
//	update-sign keygen --name NAME --out DIR
//	update-sign prove --key FILE [--out DIR]
//
// --key names an encrypted key file; give two during a rotation and every
// feed gets one signature from each. Each key must be in
// internal/updatekeys/keys.json. Passphrases are read from the terminal
// (echo off) or, when standard input is not a terminal, one line each from
// standard input: never from argv or the environment (design §3.3, "No
// secrets on argv"). This package reads no environment variable.
//
// # The derivation invariant
//
// Every byte it signs it derives itself, from exactly three sources:
//
//  1. Release files bound to the checksums.txt Nick compared:
//     update-manifest.json (versions, server lists and asset sizes), whose
//     own line in checksums.txt is checked before it is read; checksums.txt
//     itself (asset SHA-256s, which must equal the manifest's); and
//     release-evidence.json, whose SHA-256 the feed records. release.yml
//     writes release-evidence.json after checksums.txt and over it, so it is
//     bound the other way: it must be this tag's base record, its
//     candidate_sha256 must be the SHA-256 of this checksums.txt, and its
//     asset list must equal checksums.txt's.
//  2. Its own ledger, for the older releases a feed keeps listing.
//  3. Its own clock and policy, for issued_at and expires_at.
//
// The bundle's preview/ is never signed: it is diffed against update-sign's
// own output and the differences shown. summary.txt is never read. Any
// other entry in the bundle root or release/ is refused.
//
// Every input is copied first into a private directory it creates (mode
// 0700, removed afterwards); symlinks and non-regular files are refused
// (Lstat), and only the copies are read and hashed.
//
// # The ledger
//
// The ledger directory (--ledger) holds, per feed, the last signed outputs
// themselves at their published paths: v1/desktop/<channel>/<platform>.json
// and .json.sigs, and beside them <platform>.json.tag, the newest tag the
// feed has ever listed. Each feed is verified with
// schema.VerifyAndParseUpdateFeedV1 against the committed keys before use;
// a feed that fails, one file without the other, a malformed tag file or a
// symlink is refused. So a forged ledger is refused, but a rolled-back or
// deleted one is not: an older, validly signed pair lowers the tag and
// issued_at floors. A feed with no ledger floor (no entry, or no release
// and no tag file) is started only with --new-feed.
//
// issued_at is the clock's time, whole seconds, strictly after the
// ledger's; if the clock is not ahead of the ledger, the ledger's plus one
// second, with a warning, and a refusal if that is more than 5 minutes ahead
// of the clock (clients and update-publish refuse such a feed, and signing
// it would freeze the channel). expires_at is issued_at plus 30 days (the
// clients' maximum is 45). A new release's tag must be in the channel's
// grammar and newer than the ledger's floor; it goes first and the ledger's
// releases follow, at most 8 in all. --refresh re-signs every ledger feed of
// a channel with the same releases and fresh times.
//
// Before any passphrase is asked, it shows this computer's clock, the tag,
// channel, app, helper and Debian versions, every asset's name, SHA-256 and
// size, the times it chose, and the SHA-256s of checksums.txt and
// release-evidence.json (both compared on the phone with the release page),
// then waits for the tag (or "refresh CHANNEL") to be typed. Anything else
// signs nothing.
//
// # The key file (format version 1)
//
// One Ed25519 private key, encrypted under a passphrase: 145 bytes, a
// 97-byte header then the sealed seed.
//
//	offset  size  field
//	     0    16  magic, the ASCII "conch-update-key"
//	    16     1  format version, 1
//	    17     1  key derivation, 1 = scrypt
//	    18     1  scrypt log2(N): 20 (written), 20 to 22 (accepted)
//	    19     1  scrypt r: 8
//	    20     1  scrypt p: 1
//	    21    32  scrypt salt, random
//	    53    12  ChaCha20-Poly1305 nonce, random
//	    65    32  the Ed25519 public key, raw
//	    97    48  ChaCha20-Poly1305 ciphertext of the 32-byte Ed25519 seed,
//	              then its 16-byte tag
//
// The AEAD key is scrypt(passphrase, salt, N, r, p) with a 32-byte output.
// The whole 97-byte header is the AEAD's associated data, so a changed
// parameter, salt, nonce or public key fails to open like a wrong
// passphrase. Parameters below the fixed minimum (log2(N) 20, r 8, p 1) are
// refused before any key derivation, and so are larger ones (log2(N) above
// 22, which would ask for more than 4 GiB). After opening, the seed's public
// key must equal the header's. keygen asks for the passphrase twice, needs
// at least 16 bytes, and opens the written file again before it reports
// success.
//
// Decrypted keys and passphrases live only in memory, are wiped after use
// (best effort in Go), and never appear in output or error text. Nothing
// decrypted is written to disk.
//
// # No network
//
// The tool uses no network. Its own packages import no net package; a test
// checks the import graph (pkg/schema, which it needs for the wire shapes,
// is the one known importer of net and net/http, and uses neither here).
package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/njdaniel/conch/internal/updatekeys"
)

// env is everything a command takes from outside its arguments, so tests
// can run it with a fixed clock, test keys and scripted input.
type env struct {
	con     console
	now     func() time.Time
	trusted func() (map[string]ed25519.PublicKey, error)
	// tempDir is where the private working directory is created; "" is the
	// system's temporary directory.
	tempDir string
}

func main() {
	e := env{
		con:     console{in: os.Stdin, out: os.Stdout},
		now:     time.Now,
		trusted: updatekeys.Load,
	}
	fd := int(os.Stdin.Fd()) // #nosec G115 -- a file descriptor fits an int.
	if term.IsTerminal(fd) {
		e.con.readPassword = func() ([]byte, error) { return term.ReadPassword(fd) }
	}
	if err := run(os.Args[1:], e); err != nil {
		fmt.Fprintf(os.Stderr, "update-sign: %v\n", err)
		os.Exit(1)
	}
}

const usage = `usage:
  update-sign sign --ledger DIR --key FILE [--key FILE] --out DIR [--new-feed] (BUNDLE | --refresh CHANNEL)
  update-sign keygen --name NAME --out DIR
  update-sign prove --key FILE [--out DIR]`

func run(args []string, e env) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch {
	case args[0] == "sign":
		return cmdSign(args[1:], e)
	case args[0] == "--refresh" || strings.HasPrefix(args[0], "--refresh="):
		return cmdSign(args, e)
	case args[0] == "keygen":
		return cmdKeygen(args[1:], e)
	case args[0] == "prove":
		return cmdProve(args[1:], e)
	}
	return errors.New(usage)
}

// parseInterleaved parses flags that may come before or after the
// positional arguments, which it returns.
func parseInterleaved(flags *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := flags.Parse(args); err != nil {
			return nil, err
		}
		args = flags.Args()
		if len(args) == 0 {
			return pos, nil
		}
		if args[0] == "--" {
			return append(pos, args[1:]...), nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }
