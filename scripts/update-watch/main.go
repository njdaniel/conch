// Command update-watch reads public desktop update feeds, their signatures,
// and APT InRelease metadata over HTTPS. It prints one status per feed or
// suite and exits 1 if any needs attention. It owns the expiry alert cadence.
package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/njdaniel/conch/internal/updatekeys"
	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	updateOrigin  = "https://updates.conchvoice.com"
	requestLimit  = 15 * time.Second
	day           = 24 * time.Hour
	maxErrorBytes = 512
)

var errNotFound = errors.New("HTTP 404")

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "update-watch: %s\n", boundedError(err))
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: update-watch")
	}
	keys, err := updatekeys.Load()
	if err != nil {
		return err
	}
	w := watch{client: watchClient(), origin: updateOrigin, keys: keys}
	report, alert := w.check(ctx, time.Now())
	if _, err := io.WriteString(out, report); err != nil {
		return err
	}
	if alert {
		return errors.New("update metadata needs attention")
	}
	return nil
}

type watch struct {
	client *http.Client
	origin string
	keys   map[string]ed25519.PublicKey
}

func watchClient() *http.Client {
	return &http.Client{
		Timeout: requestLimit,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// check reports all configured targets even when an earlier target alerts.
func (w watch) check(ctx context.Context, now time.Time) (string, bool) {
	// Alpha is the only published channel in this phase. The release
	// manifest covers Linux and Windows. Add macOS when its feed ships.
	const channel = updateschema.UpdateChannelAlpha
	var out strings.Builder
	alert := false
	for _, platform := range []updateschema.UpdatePlatform{updateschema.UpdatePlatformLinuxX64, updateschema.UpdatePlatformWindowsX64} {
		path, err := updateschema.UpdateFeedPath(channel, platform)
		if err != nil {
			_, _ = fmt.Fprintf(&out, "%s/%s: ALERT %q\n", channel, platform, boundedError(err))
			alert = true
			continue
		}
		expires, err := w.feedExpiry(ctx, path, channel, platform)
		if reportExpiry(&out, path, now, expires, err) {
			alert = true
		}
	}
	aptPath := "apt/dists/" + string(channel) + "/InRelease"
	expires, err := w.aptExpiry(ctx, aptPath)
	if errors.Is(err, errNotFound) {
		// The alpha suite becomes a required target when #2897 publishes it.
		_, _ = fmt.Fprintf(&out, "%s: no suite yet (HTTP 404)\n", aptPath)
	} else if reportExpiry(&out, aptPath, now, expires, err) {
		alert = true
	}
	return out.String(), alert
}

func (w watch) feedExpiry(ctx context.Context, path string, channel updateschema.UpdateChannel, platform updateschema.UpdatePlatform) (time.Time, error) {
	feed, err := w.fetch(ctx, path, updateschema.UpdateFeedMaxBytes)
	if err != nil {
		return time.Time{}, err
	}
	sigs, err := w.fetch(ctx, path+".sigs", updateschema.UpdateFeedSignaturesMaxBytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("signature list: %w", err)
	}
	verified, err := updateschema.VerifyAndParseUpdateFeedV1(feed, sigs, w.keys, channel, platform)
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339, verified.ExpiresAt)
}

func (w watch) fetch(ctx context.Context, path string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, w.origin+"/"+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, errNotFound
	default:
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, nil
}

func reportExpiry(out *strings.Builder, path string, now, expires time.Time, err error) bool {
	if err != nil {
		// Quote untrusted diagnostics so each target occupies one log line.
		_, _ = fmt.Fprintf(out, "%s: ALERT %q\n", path, boundedError(err))
		return true
	}
	remaining := expires.Sub(now)
	// Round up to whole days and give the early warning on two days in case a run is skipped.
	days := int(math.Ceil(remaining.Hours() / day.Hours()))
	status := "OK"
	switch {
	case remaining <= 0:
		status = "ALERT expired"
	case days == 21 || days == 20 || days <= 10:
		status = "ALERT expiring"
	}
	unit := "days"
	if days == 1 || days == -1 {
		unit = "day"
	}
	_, _ = fmt.Fprintf(out, "%s: %s, %d %s left (expires %s)\n", path, status, days, unit, expires.UTC().Format(time.RFC3339))
	return status != "OK"
}

func boundedError(err error) string {
	const marker = " [truncated]"
	message := err.Error()
	if len(message) <= maxErrorBytes {
		return message
	}
	end := maxErrorBytes - len(marker)
	for end > 0 && !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end] + marker
}
