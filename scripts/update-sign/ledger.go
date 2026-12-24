package main

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// ledger is update-sign's record of what it last signed: per feed, the
// signed outputs themselves, at the same relative paths as the published
// tree (v1/desktop/<channel>/<platform>.json and .json.sigs), and beside
// them <platform>.json.tag, the newest tag the feed has ever listed (its
// high-water tag, so the tag floor survives a feed that lists no release).
//
// Every feed is verified against the committed public keys before use, so a
// forged or altered feed is refused wherever the ledger is stored. A
// rolled-back or deleted ledger is not detected: an older, validly signed
// pair is accepted and lowers the tag and issued_at floors, and a deleted
// one leaves no floor (signing then needs --new-feed). The ledger is
// therefore kept on the signing environment's own data stick, and clients'
// own monotonicity checks bound the damage.
type ledger struct {
	root    string
	trusted map[string]ed25519.PublicKey
}

// ledgerEntry is what the ledger holds for one feed.
type ledgerEntry struct {
	feed      *updateschema.UpdateFeedV1 // verified; nil when there is none
	highWater string                     // "" when there is none
}

// floor is the tag a new release must be newer than: the later of the
// high-water tag and the feed's newest release, or "" when neither exists.
func (e ledgerEntry) floor() string {
	floor := e.highWater
	if e.feed != nil && len(e.feed.Releases) > 0 {
		if newest := e.feed.Releases[0].Tag; floor == "" || updateschema.CompareUpdateTags(newest, floor) > 0 {
			floor = newest
		}
	}
	return floor
}

const highWaterMaxBytes = 128

// read returns the ledger's entry for channel and platform. The feed is nil
// when the ledger has neither feed file. One file without the other, a
// symlink, a feed that does not verify under a committed key, one for
// another channel or platform, or a high-water file that is not one tag of
// the channel's grammar is refused.
func (l ledger) read(channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform) (ledgerEntry, error) {
	var entry ledgerEntry
	parts, err := feedParts(channel, platform)
	if err != nil {
		return entry, err
	}
	feedBytes, ferr := readRegular(l.root, parts, updateschema.UpdateFeedMaxBytes)
	sigBytes, serr := readRegular(l.root, siblingParts(parts, ".sigs"), updateschema.UpdateFeedSignaturesMaxBytes)
	switch {
	case errors.Is(ferr, fs.ErrNotExist) && errors.Is(serr, fs.ErrNotExist):
	case ferr != nil:
		return entry, fmt.Errorf("ledger: %w", ferr)
	case serr != nil:
		return entry, fmt.Errorf("ledger: %w", serr)
	default:
		feed, err := updateschema.VerifyAndParseUpdateFeedV1(feedBytes, sigBytes, l.trusted, channel, platform)
		if err != nil {
			return entry, fmt.Errorf("ledger feed %s is refused: %w", strings.Join(parts, "/"), err)
		}
		entry.feed = &feed
	}
	tag, err := readRegular(l.root, siblingParts(parts, ".tag"), highWaterMaxBytes)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return entry, fmt.Errorf("ledger: %w", err)
	default:
		t := strings.TrimSuffix(string(tag), "\n")
		if string(tag) != t+"\n" || !updateschema.ValidUpdateTag(channel, t) {
			return entry, fmt.Errorf("ledger high-water tag %s is not one %s tag on one line", strings.Join(siblingParts(parts, ".tag"), "/"), channel)
		}
		entry.highWater = t
	}
	return entry, nil
}

// write replaces the ledger's entry for channel and platform. The
// high-water tag is written first (a higher floor is the safe side), then
// the signatures, then the feed: a run stopped between the renames leaves a
// pair that no longer verifies, which the next run refuses rather than
// trusts (restore the pair from the signed output directory).
func (l ledger) write(channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform, feed, sigs []byte, highWater string) error {
	parts, err := feedParts(channel, platform)
	if err != nil {
		return err
	}
	dir, err := makeDirs(l.root, parts[:len(parts)-1], 0o700)
	if err != nil {
		return err
	}
	name := parts[len(parts)-1]
	if highWater != "" {
		if err := replaceFile(filepath.Join(dir, name+".tag"), []byte(highWater+"\n")); err != nil {
			return err
		}
	}
	if err := replaceFile(filepath.Join(dir, name+".sigs"), sigs); err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, name), feed)
}

// siblingParts is parts with suffix appended to its last component.
func siblingParts(parts []string, suffix string) []string {
	return append(parts[:len(parts)-1:len(parts)-1], parts[len(parts)-1]+suffix)
}

// feedParts is updateschema.UpdateFeedPath split into path components.
func feedParts(channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform) ([]string, error) {
	p, err := updateschema.UpdateFeedPath(channel, platform)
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
