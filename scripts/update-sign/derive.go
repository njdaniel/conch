package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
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
	platform schema.UpdatePlatform
	prior    *schema.UpdateFeedV1 // the ledger's verified feed, or nil
	feed     schema.UpdateFeedV1
	bytes    []byte
	dropped  []string // older tags the cap removed
	warnings []string
}

// chooseTimes sets issued_at from update-sign's own clock, ignoring any
// bundle: strictly after the ledger's issued_at, or, when the clock is not
// ahead of the ledger, the ledger's plus one second with a warning.
// expires_at is issued_at plus feedLifetime.
func chooseTimes(now time.Time, prior *schema.UpdateFeedV1) (issued, expires string, warnings []string, err error) {
	at := now.UTC().Truncate(time.Second)
	if prior != nil {
		last, perr := time.Parse(timeLayout, prior.IssuedAt)
		if perr != nil {
			return "", "", nil, fmt.Errorf("ledger issued_at %q: %w", prior.IssuedAt, perr)
		}
		if !at.After(last) {
			next := last.Add(time.Second)
			warnings = append(warnings, fmt.Sprintf("WARNING: this computer's clock (%s) is not after the ledger's issued_at (%s); using %s instead",
				at.Format(timeLayout), prior.IssuedAt, next.Format(timeLayout)))
			if next.Sub(at) > clientFutureSkew {
				warnings = append(warnings, fmt.Sprintf("WARNING: that is more than %s ahead of this clock: clients refuse the feed until their clocks reach %s. Check the clock before signing",
					clientFutureSkew, next.Add(-clientFutureSkew).Format(timeLayout)))
			}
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
// ledger's releases, capped at schema.UpdateFeedMaxReleases. The tag must
// be newer than the ledger's newest.
func deriveReleaseFeed(rel release, p schema.UpdateManifestPlatformV1, prior *schema.UpdateFeedV1, now time.Time) (plan, error) {
	pl := plan{platform: p.Platform, prior: prior}
	entry := schema.UpdateFeedReleaseV1{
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
	releases := []schema.UpdateFeedReleaseV1{entry}
	if prior == nil {
		pl.warnings = append(pl.warnings, fmt.Sprintf("NOTE: the ledger has no %s %s feed: this starts it", rel.channel, p.Platform))
	} else {
		if len(prior.Releases) > 0 && schema.CompareUpdateTags(rel.tag, prior.Releases[0].Tag) <= 0 {
			return pl, fmt.Errorf("%s: tag %s is not newer than the ledger's newest, %s", p.Platform, rel.tag, prior.Releases[0].Tag)
		}
		releases = append(releases, prior.Releases...)
	}
	if len(releases) > schema.UpdateFeedMaxReleases {
		for _, r := range releases[schema.UpdateFeedMaxReleases:] {
			pl.dropped = append(pl.dropped, r.Tag)
		}
		releases = releases[:schema.UpdateFeedMaxReleases]
	}
	return finishPlan(pl, rel.channel, releases, now)
}

// deriveRefreshFeed re-signs a ledger feed unchanged but for fresh times.
func deriveRefreshFeed(channel schema.UpdateChannel, platform schema.UpdatePlatform, prior *schema.UpdateFeedV1, now time.Time) (plan, error) {
	return finishPlan(plan{platform: platform, prior: prior}, channel, prior.Releases, now)
}

func finishPlan(pl plan, channel schema.UpdateChannel, releases []schema.UpdateFeedReleaseV1, now time.Time) (plan, error) {
	issued, expires, warnings, err := chooseTimes(now, pl.prior)
	if err != nil {
		return pl, err
	}
	pl.warnings = append(pl.warnings, warnings...)
	if releases == nil {
		releases = []schema.UpdateFeedReleaseV1{}
	}
	pl.feed = schema.UpdateFeedV1{
		Type:      schema.UpdateFeedTypeFeed,
		Version:   schema.UpdateFeedVersion,
		Component: schema.UpdateComponentDesktop,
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
// schema.ParseUpdateFeedV1, refusing anything that fails or does not read
// back as the same feed: a signed feed is always one a client can read.
func encodeFeed(feed schema.UpdateFeedV1) ([]byte, error) {
	data, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	back, err := schema.ParseUpdateFeedV1(data)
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
	list := schema.UpdateFeedSignaturesV1{Type: schema.UpdateFeedSignaturesTypeList, Version: schema.UpdateFeedSignaturesVersion}
	for _, k := range keys {
		sig, err := schema.SignUpdateFeed(pl.bytes, k)
		if err != nil {
			return nil, err
		}
		pub, ok := trusted[sig.KeyID]
		raw, derr := hex.DecodeString(sig.Signature)
		if !ok || derr != nil || !ed25519.Verify(pub, schema.UpdateFeedSigningMessage(pl.bytes), raw) {
			return nil, fmt.Errorf("signature by key %s does not verify under the committed key", sig.KeyID)
		}
		list.Signatures = append(list.Signatures, sig)
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := schema.VerifyAndParseUpdateFeedV1(pl.bytes, data, trusted, pl.feed.Channel, pl.platform); err != nil {
		return nil, fmt.Errorf("the signed %s feed does not verify: %w", pl.platform, err)
	}
	return data, nil
}
