package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// previewLifetime is the preview's expires_at − issued_at. The signed feed's
// times are update-sign's own (design §3.3, "Time fields and the ledger");
// this only makes the preview a valid feed, inside the 45-day maximum.
const previewLifetime = 30 * 24 * time.Hour

// liveFeed is one platform's currently published feed, verified with the
// committed public keys, or its absence.
type liveFeed struct {
	present bool
	feed    updateschema.UpdateFeedV1
	sha256  string
}

// parseFeedBase accepts only an https URL with a host and no credentials,
// query or fragment.
func parseFeedBase(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, fmt.Errorf("--feed-base %q is not a plain https URL", raw)
	}
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u, nil
}

// buildPreviews reads each manifest platform's live feed, refuses a tag not
// newer than its newest entry (or a missing feed without --first), and builds
// the preview feed: the new release first, then the live feed's entries,
// at most UpdateFeedMaxReleases.
func buildPreviews(ctx context.Context, v *verified, base *url.URL, first bool, d deps) error {
	client := *d.http
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	v.live = make(map[updateschema.UpdatePlatform]liveFeed)
	v.previews = make(map[updateschema.UpdatePlatform][]byte)
	v.previewPaths = make(map[updateschema.UpdatePlatform]string)
	v.previewSHA256 = make(map[updateschema.UpdatePlatform]string)
	now := d.now()
	for _, p := range v.manifest.Platforms {
		feedPath, err := updateschema.UpdateFeedPath(v.channel, p.Platform)
		if err != nil {
			return err
		}
		live, err := fetchLiveFeed(ctx, &client, base, feedPath, d.keys, v.channel, p.Platform)
		switch {
		case errors.Is(err, errNoFeed) && !first:
			return fmt.Errorf("no %s %s feed is published yet; run again with --first to start it", v.channel, p.Platform)
		case errors.Is(err, errNoFeed):
		case err != nil:
			return err
		}
		if live.present && len(live.feed.Releases) > 0 {
			if newest := live.feed.Releases[0].Tag; updateschema.CompareUpdateTags(v.tag, newest) <= 0 {
				return fmt.Errorf("tag %s is not newer than %s, the newest in the live %s %s feed", v.tag, newest, v.channel, p.Platform)
			}
		}
		preview, err := previewFeed(v, p, live, now)
		if err != nil {
			return err
		}
		v.live[p.Platform] = live
		v.previews[p.Platform] = preview
		v.previewPaths[p.Platform] = feedPath
		v.previewSHA256[p.Platform] = digest(preview)
	}
	return nil
}

// fetchLiveFeed returns errNoFeed only when the feed itself is 404. Every
// other failure (a redirect, another status, an oversized body, a missing or
// failing signature, a feed signed for another channel or platform) is an
// error.
func fetchLiveFeed(ctx context.Context, client *http.Client, base *url.URL, feedPath string, keys map[string]ed25519.PublicKey, channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform) (liveFeed, error) {
	feedURL := base.JoinPath(feedPath).String()
	feedBytes, err := fetch(ctx, client, feedURL, updateschema.UpdateFeedMaxBytes, true)
	if err != nil {
		return liveFeed{}, err
	}
	sigs, err := fetch(ctx, client, feedURL+".sigs", updateschema.UpdateFeedSignaturesMaxBytes, false)
	if err != nil {
		return liveFeed{}, err
	}
	feed, err := updateschema.VerifyAndParseUpdateFeedV1(feedBytes, sigs, keys, channel, platform)
	if err != nil {
		return liveFeed{}, fmt.Errorf("live feed %s: %w", feedURL, err)
	}
	return liveFeed{present: true, feed: feed, sha256: digest(feedBytes)}, nil
}

func fetch(ctx context.Context, client *http.Client, target string, maxBytes int64, notFoundOK bool) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req) // #nosec G107 -- target is the https --feed-base plus a schema-built feed path.
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", target, err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound && notFoundOK:
		return nil, errNoFeed
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("fetch %s: HTTP %d (redirects are not followed)", target, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", target, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("fetch %s: larger than %d bytes", target, maxBytes)
	}
	return data, nil
}

// previewFeed is the feed update-prepare expects update-sign to produce. It
// is never signed. Its issued_at is the clock (whole seconds, UTC), or one
// second after the live feed's if the clock is not past it, as update-sign's
// ledger rule does; the output is checked with the strict parser clients use.
func previewFeed(v *verified, p updateschema.UpdateManifestPlatformV1, live liveFeed, now time.Time) ([]byte, error) {
	issued := now.UTC().Truncate(time.Second)
	if live.present {
		liveIssued, err := time.Parse(time.RFC3339, live.feed.IssuedAt)
		if err != nil {
			return nil, err
		}
		if !issued.After(liveIssued) {
			issued = liveIssued.Add(time.Second)
		}
	}
	releases := append([]updateschema.UpdateFeedReleaseV1{{
		Tag:                   v.tag,
		AppVersion:            p.AppVersion,
		HelperVersion:         p.HelperVersion,
		DebianVersion:         p.DebianVersion,
		Asset:                 p.Asset,
		SHA256:                p.SHA256,
		Size:                  p.Size,
		Servers:               p.Servers,
		ReleaseEvidenceSHA256: v.evidenceSum,
	}}, live.feed.Releases...)
	if len(releases) > updateschema.UpdateFeedMaxReleases {
		releases = releases[:updateschema.UpdateFeedMaxReleases]
	}
	feed := updateschema.UpdateFeedV1{
		Type:      updateschema.UpdateFeedTypeFeed,
		Version:   updateschema.UpdateFeedVersion,
		Component: updateschema.UpdateComponentDesktop,
		Channel:   v.channel,
		Platform:  p.Platform,
		IssuedAt:  issued.Format(time.RFC3339),
		ExpiresAt: issued.Add(previewLifetime).Format(time.RFC3339),
		Releases:  releases,
	}
	data, err := json.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, err
	}
	data = append(data, '\n')
	if _, err := updateschema.ParseUpdateFeedV1(data); err != nil {
		return nil, fmt.Errorf("preview %s feed: %w", p.Platform, err)
	}
	return data, nil
}
