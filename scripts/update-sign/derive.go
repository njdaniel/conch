package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	// feedLifetime is how long a signed feed is valid (design Q9, accepted).
	feedLifetime = 30 * 24 * time.Hour
	// clientMaxLifetime is the clients' compiled-in maximum (design §3.2).
	// update-sign never signs a longer one.
	clientMaxLifetime = 45 * 24 * time.Hour
	// clientFutureSkew is how far ahead of its clock a client accepts an
	// issued_at (design §3.4); used only to warn.
	clientFutureSkew = 5 * time.Minute
	timeLayout       = "2006-01-02T15:04:05Z"
)

// plan is one feed update-sign will sign: its derived content, its exact
// bytes, and what it replaces.
type plan struct {
	platform updateschema.UpdatePlatform
	prior    *updateschema.UpdateFeedV1 // the ledger's verified feed, or nil
	feed     updateschema.UpdateFeedV1
	bytes    []byte
	dropped  []string // older tags the cap removed
	warnings []string
	// highWater is the newest tag ever signed into this feed, which the
	// ledger keeps beside it ("" when the feed has never listed a release).
	highWater string
}

// chooseTimes sets issued_at from update-sign's own clock, ignoring any
// bundle: strictly after the ledger's issued_at, or, when the clock is not
// ahead of the ledger, the ledger's plus one second with a warning. It
// refuses when that would put issued_at more than clientFutureSkew ahead of
// the clock: clients and update-publish refuse such a feed, and signing it
// would raise the ledger's floor and freeze the channel until real time
// catches up. expires_at is issued_at plus feedLifetime.
func chooseTimes(now time.Time, prior *updateschema.UpdateFeedV1) (issued, expires string, warnings []string, err error) {
	at := now.UTC().Truncate(time.Second)
	if prior != nil {
		last, perr := time.Parse(timeLayout, prior.IssuedAt)
		if perr != nil {
			return "", "", nil, fmt.Errorf("ledger issued_at %q: %w", prior.IssuedAt, perr)
		}
		if !at.After(last) {
			next := last.Add(time.Second)
			if next.Sub(at) > clientFutureSkew {
				return "", "", nil, fmt.Errorf("this computer's clock (%s) is more than %s behind the ledger's issued_at (%s): the clock or the ledger is wrong. Nothing was signed; a feed issued at %s would be refused by clients and update-publish",
					at.Format(timeLayout), clientFutureSkew, prior.IssuedAt, next.Format(timeLayout))
			}
			warnings = append(warnings, fmt.Sprintf("WARNING: this computer's clock (%s) is not after the ledger's issued_at (%s); using %s instead",
				at.Format(timeLayout), prior.IssuedAt, next.Format(timeLayout)))
			at = next
		}
	}
	end := at.Add(feedLifetime)
	if end.Sub(at) > clientMaxLifetime {
		return "", "", nil, errors.New("feed lifetime exceeds the clients' maximum")
	}
	return at.Format(timeLayout), end.Format(timeLayout), warnings, nil
}

// deriveReleaseFeed builds one platform's feed for a new release: the new
// release first, from the manifest (versions, servers, size), checksums.txt
// (the asset's SHA-256) and release-evidence.json's own SHA-256; then the
// ledger's releases, capped at updateschema.UpdateFeedMaxReleases. The tag must
// be newer than the newest the feed has ever listed (the ledger entry's
// high-water tag), even when the ledger's feed now lists no release. A feed
// with no ledger entry, or one with no release and no high-water tag (so no
// floor), is started only with --new-feed.
func deriveReleaseFeed(rel release, p updateschema.UpdateManifestPlatformV1, prior ledgerEntry, newFeed bool, now time.Time) (plan, error) {
	pl := plan{platform: p.Platform, prior: prior.feed, highWater: rel.tag}
	floor := prior.floor()
	switch {
	case floor != "":
		if updateschema.CompareUpdateTags(rel.tag, floor) <= 0 {
			return pl, fmt.Errorf("%s: tag %s is not newer than the newest the ledger has signed, %s", p.Platform, rel.tag, floor)
		}
	case !newFeed:
		return pl, fmt.Errorf("%s: the ledger has no %s %s feed, or none with a release: it gives no floor for the tag. If this really starts the feed, pass --new-feed; if the ledger was lost, restore it first", p.Platform, rel.channel, p.Platform)
	default:
		pl.warnings = append(pl.warnings, fmt.Sprintf("NOTE: --new-feed: the ledger has no earlier %s %s release; this starts the feed", rel.channel, p.Platform))
	}
	priorFeed := prior.feed
	entry := updateschema.UpdateFeedReleaseV1{
		Tag:                   rel.tag,
		AppVersion:            p.AppVersion,
		HelperVersion:         p.HelperVersion,
		DebianVersion:         p.DebianVersion,
		Asset:                 p.Asset,
		SHA256:                rel.checksums[p.Asset],
		Size:                  p.Size,
		Servers:               append([]string(nil), p.Servers...),
		ReleaseEvidenceSHA256: rel.evidenceSHA256,
	}
	releases := []updateschema.UpdateFeedReleaseV1{entry}
	if priorFeed != nil {
		releases = append(releases, priorFeed.Releases...)
	}
	if len(releases) > updateschema.UpdateFeedMaxReleases {
		for _, r := range releases[updateschema.UpdateFeedMaxReleases:] {
			pl.dropped = append(pl.dropped, r.Tag)
		}
		releases = releases[:updateschema.UpdateFeedMaxReleases]
	}
	return finishPlan(pl, rel.channel, releases, now)
}

// deriveRefreshFeed re-signs a ledger feed unchanged but for fresh times.
// Its high-water tag is kept.
func deriveRefreshFeed(channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform, prior ledgerEntry, now time.Time) (plan, error) {
	return finishPlan(plan{platform: platform, prior: prior.feed, highWater: prior.floor()}, channel, prior.feed.Releases, now)
}

func finishPlan(pl plan, channel updateschema.UpdateChannel, releases []updateschema.UpdateFeedReleaseV1, now time.Time) (plan, error) {
	issued, expires, warnings, err := chooseTimes(now, pl.prior)
	if err != nil {
		return pl, err
	}
	pl.warnings = append(pl.warnings, warnings...)
	if releases == nil {
		releases = []updateschema.UpdateFeedReleaseV1{}
	}
	pl.feed = updateschema.UpdateFeedV1{
		Type:      updateschema.UpdateFeedTypeFeed,
		Version:   updateschema.UpdateFeedVersion,
		Component: updateschema.UpdateComponentDesktop,
		Channel:   channel,
		Platform:  pl.platform,
		IssuedAt:  issued,
		ExpiresAt: expires,
		Releases:  releases,
	}
	pl.bytes, err = encodeFeed(pl.feed)
	return pl, err
}

// encodeFeed renders a feed and parses the exact bytes back with
// updateschema.ParseUpdateFeedV1, refusing anything that fails or does not read
// back as the same feed: a signed feed is always one a client can read.
func encodeFeed(feed updateschema.UpdateFeedV1) ([]byte, error) {
	data, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	back, err := updateschema.ParseUpdateFeedV1(data)
	if err != nil {
		return nil, fmt.Errorf("refusing to sign a feed that does not parse: %w", err)
	}
	if !reflect.DeepEqual(back, feed) {
		return nil, errors.New("refusing to sign a feed that does not read back as derived")
	}
	return data, nil
}

// signFeed signs feed bytes with every key, one signature each, and checks
// each signature and the whole list the way a client will.
func signFeed(pl plan, keys []ed25519.PrivateKey, trusted map[string]ed25519.PublicKey) ([]byte, error) {
	list := updateschema.UpdateFeedSignaturesV1{Type: updateschema.UpdateFeedSignaturesTypeList, Version: updateschema.UpdateFeedSignaturesVersion}
	for _, k := range keys {
		sig, err := updateschema.SignUpdateFeed(pl.bytes, k)
		if err != nil {
			return nil, err
		}
		pub, ok := trusted[sig.KeyID]
		raw, derr := hex.DecodeString(sig.Signature)
		if !ok || derr != nil || !ed25519.Verify(pub, updateschema.UpdateFeedSigningMessage(pl.bytes), raw) {
			return nil, fmt.Errorf("signature by key %s does not verify under the committed key", sig.KeyID)
		}
		list.Signatures = append(list.Signatures, sig)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := updateschema.VerifyAndParseUpdateFeedV1(pl.bytes, data, trusted, pl.feed.Channel, pl.platform); err != nil {
		return nil, fmt.Errorf("the signed %s feed does not verify: %w", pl.platform, err)
	}
	return data, nil
}
