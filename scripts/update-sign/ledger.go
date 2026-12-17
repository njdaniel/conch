package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/njdaniel/conch/pkg/schema"
)

// ledger is update-sign's record of what it last signed: per feed, the
// signed outputs themselves, at the same relative paths as the published
// tree (v1/desktop/<channel>/<platform>.json and .json.sigs). Every feed is
// verified against the committed public keys before use, so where the
// ledger is stored does not matter: a tampered one is refused.
type ledger struct {
	root    string
	trusted map[string]ed25519.PublicKey
}

// read returns the ledger's verified feed for channel and platform, or nil
// when the ledger has neither file (a feed signed for the first time). One
// file without the other, a symlink, a feed that does not verify under a
// committed key, or one for another channel or platform is refused.
func (l ledger) read(channel schema.UpdateChannel, platform schema.UpdatePlatform) (*schema.UpdateFeedV1, error) {
	parts, err := feedParts(channel, platform)
	if err != nil {
		return nil, err
	}
	feedBytes, ferr := readRegular(l.root, parts, schema.UpdateFeedMaxBytes)
	sigParts := append(parts[:len(parts)-1:len(parts)-1], parts[len(parts)-1]+".sigs")
	sigBytes, serr := readRegular(l.root, sigParts, schema.UpdateFeedSignaturesMaxBytes)
	switch {
	case errors.Is(ferr, fs.ErrNotExist) && errors.Is(serr, fs.ErrNotExist):
		return nil, nil
	case ferr != nil:
		return nil, fmt.Errorf("ledger: %w", ferr)
	case serr != nil:
		return nil, fmt.Errorf("ledger: %w", serr)
	}
	feed, err := schema.VerifyAndParseUpdateFeedV1(feedBytes, sigBytes, l.trusted, channel, platform)
	if err != nil {
		return nil, fmt.Errorf("ledger feed %s is refused: %w", strings.Join(parts, "/"), err)
	}
	return &feed, nil
}

// write replaces the ledger's feed and signatures for channel and platform.
// The signatures are written first: a run stopped between the two renames
// leaves a pair that no longer verifies, which the next run refuses rather
// than trusts (restore the pair from the signed output directory).
func (l ledger) write(channel schema.UpdateChannel, platform schema.UpdatePlatform, feed, sigs []byte) error {
	parts, err := feedParts(channel, platform)
	if err != nil {
		return err
	}
	dir, err := makeDirs(l.root, parts[:len(parts)-1], 0o700)
	if err != nil {
		return err
	}
	name := parts[len(parts)-1]
	if err := replaceFile(filepath.Join(dir, name+".sigs"), sigs); err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, name), feed)
}

// feedParts is schema.UpdateFeedPath split into path components.
func feedParts(channel schema.UpdateChannel, platform schema.UpdatePlatform) ([]string, error) {
	p, err := schema.UpdateFeedPath(channel, platform)
	if err != nil {
		return nil, err
	}
	return strings.Split(p, "/"), nil
}

// makeDirs creates root/parts... one component at a time, refusing any
// existing component that is a symlink or not a directory, and returns the
// last.
func makeDirs(root string, parts []string, perm fs.FileMode) (string, error) {
	dir := root
	if err := lstatDir(dir); err != nil {
		return "", err
	}
	for _, part := range parts {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, perm); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		if err := lstatDir(dir); err != nil {
			return "", err
		}
	}
	return dir, nil
}
