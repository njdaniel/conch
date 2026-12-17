package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

func publish(ctx context.Context, pages *pagesClient, host, dir string, keys map[string]ed25519.PublicKey, now func() time.Time, out io.Writer) error {
	feeds, err := readBundle(dir, keys, now())
	if err != nil {
		return err
	}
	previous, err := pages.production(ctx)
	if err != nil {
		return err
	}
	if err := verifyLiveTree(ctx, &pages.http, host, feeds, keys, previous.previous != "", now); err != nil {
		return err
	}
	manifest, headers, err := pages.stageAssets(ctx, feeds)
	if err != nil {
		return err
	}
	current, err := pages.production(ctx)
	if err != nil {
		return err
	}
	if current != previous {
		return errors.New("production deployment or branch changed during verification and upload")
	}
	stamp := now()
	for _, name := range feedPaths() {
		if feed, ok := feeds[name]; ok && !stamp.Before(feed.expiresAt) {
			return fmt.Errorf("%s: feed expired before deployment", name)
		}
	}

	previousID := previous.previous
	if previousID == "" {
		previousID = "none"
	}
	if err := report(out, pages, "Previous deployment (audit only): %s\n", previousID); err != nil {
		return err
	}
	created, err := pages.create(ctx, current.branch, manifest, headers)
	if err != nil {
		return fmt.Errorf("%w. Deployment state is unknown. Check the live feeds. Re-running with the same bundle is safe", err)
	}
	if err := report(out, pages, "Created deployment: %s\n", created.ID); err != nil {
		return err
	}
	if err := pages.wait(ctx, created); err != nil {
		return err
	}
	if err := confirm(ctx, &pages.http, host, feeds); err != nil {
		return fmt.Errorf("deployment created, live confirmation failed: %w", err)
	}
	for _, name := range feedPaths() {
		if feed, ok := feeds[name]; ok {
			if err := report(out, pages, "%s issued_at=%s\n", name, feed.issuedAt); err != nil {
				return err
			}
		}
	}
	return nil
}

func report(out io.Writer, pages *pagesClient, format string, args ...any) error {
	_, err := io.WriteString(out, pages.redact(fmt.Sprintf(format, args...)))
	return err
}

func verifyLiveTree(ctx context.Context, client *http.Client, host string, feeds map[string]signedFeed, keys map[string]ed25519.PublicKey, hasPrevious bool, now func() time.Time) error {
	// A deployment replaces the entire site. Check the absent paths too so
	// publishing a partial bundle cannot erase the live timestamp baseline.
	haveLiveFeed := false
	for _, name := range feedPaths() {
		live, sigs, err := fetchPair(ctx, client, host, name)
		if err != nil {
			return err
		}
		if !live.found && !sigs.found {
			continue
		}
		if !live.found || !sigs.found {
			return fmt.Errorf("%s: live feed and signature list are incomplete", name)
		}
		channel, platform, err := feedLocation(name)
		if err != nil {
			return err
		}
		verified, err := updateschema.VerifyAndParseUpdateFeedV1(live.data, sigs.data, keys, channel, platform)
		if err != nil {
			return fmt.Errorf("%s: invalid live feed: %w", name, err)
		}
		// The canonical UTC timestamps sort chronologically.
		if verified.IssuedAt > now().Add(maxFeedFutureSkew).UTC().Format(time.RFC3339) {
			return fmt.Errorf("%s: live feed issued_at is more than %d minutes in the future", name, maxFeedFutureSkew/time.Minute)
		}
		haveLiveFeed = true
		candidate, ok := feeds[name]
		if !ok {
			return fmt.Errorf("%s: live feed is missing from the bundle", name)
		}
		// An expired live feed still provides the baseline for its replacement.
		if candidate.issuedAt < verified.IssuedAt {
			return fmt.Errorf("%s: bundle issued_at is older than the live feed", name)
		}
		if candidate.issuedAt == verified.IssuedAt && !bytes.Equal(candidate.data, live.data) {
			return fmt.Errorf("%s: bundle and live feed differ at the same issued_at", name)
		}
	}
	if haveLiveFeed != hasPrevious {
		return errors.New("canonical Pages deployment and live feed presence disagree")
	}
	return nil
}

func confirm(ctx context.Context, client *http.Client, host string, feeds map[string]signedFeed) error {
	for _, name := range feedPaths() {
		feed, ok := feeds[name]
		if !ok {
			continue
		}
		live, sigs, err := fetchPair(ctx, client, host, name)
		if err != nil {
			return err
		}
		if !live.found || !sigs.found || !bytes.Equal(live.data, feed.data) || !bytes.Equal(sigs.data, feed.sigs) {
			return fmt.Errorf("%s: live bytes differ from the bundle", name)
		}
		if live.contentType != jsonContentType || !live.noSniff {
			return fmt.Errorf("%s: live feed lacks application/json or nosniff", name)
		}
	}
	return nil
}

type hostedFile struct {
	found       bool
	data        []byte
	contentType string
	noSniff     bool
}

func fetchPair(ctx context.Context, client *http.Client, host, name string) (hostedFile, hostedFile, error) {
	feed, err := fetchFile(ctx, client, host, name, updateschema.UpdateFeedMaxBytes)
	if err != nil {
		return hostedFile{}, hostedFile{}, err
	}
	sigs, err := fetchFile(ctx, client, host, name+signatureSuffix, updateschema.UpdateFeedSignaturesMaxBytes)
	return feed, sigs, err
}

func fetchFile(ctx context.Context, client *http.Client, host, name string, limit int) (hostedFile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, host+"/"+name, nil)
	if err != nil || req.URL.Scheme != "https" {
		return hostedFile{}, errors.New("could not build HTTPS update host request")
	}
	req.Header.Set("Cache-Control", "no-cache")
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return hostedFile{}, fmt.Errorf("%s: HTTPS update host request failed", name)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusNotFound:
		return hostedFile{}, nil
	case http.StatusOK:
		data, err := readBounded(resp.Body, limit)
		if err != nil {
			return hostedFile{}, fmt.Errorf("%s: could not read bounded update host response", name)
		}
		contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		return hostedFile{
			found: true, data: data, contentType: contentType,
			noSniff: strings.EqualFold(resp.Header.Get("X-Content-Type-Options"), "nosniff"),
		}, nil
	default:
		return hostedFile{}, fmt.Errorf("%s: update host returned HTTP %d", name, resp.StatusCode)
	}
}
