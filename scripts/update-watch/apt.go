package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/openpgp/clearsign" //nolint:staticcheck // Decode only extracts the cleartext envelope for the expiry check.
)

const aptReleaseMaxBytes = 1024 * 1024

func (w watch) aptExpiry(ctx context.Context, path string) (time.Time, error) {
	data, err := w.fetch(ctx, path, aptReleaseMaxBytes)
	if err != nil {
		return time.Time{}, err
	}
	return parseAPTExpiry(data)
}

// parseAPTExpiry reads the Release fields inside the OpenPGP cleartext
// envelope. The APT client's installed keyring owns signature verification.
func parseAPTExpiry(data []byte) (time.Time, error) {
	block, rest := clearsign.Decode(data)
	if !bytes.HasPrefix(data, []byte("-----BEGIN PGP SIGNED MESSAGE-----")) ||
		block == nil || len(bytes.TrimSpace(rest)) != 0 {
		return time.Time{}, errors.New("malformed InRelease cleartext envelope")
	}
	var expires time.Time
	for line := range strings.SplitSeq(string(block.Plaintext), "\n") {
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(name, "Valid-Until") {
			continue
		}
		if !expires.IsZero() {
			return time.Time{}, errors.New("duplicate InRelease Valid-Until")
		}
		value = strings.TrimSpace(value)
		if strings.HasSuffix(value, " UTC") || strings.HasSuffix(value, " GMT") {
			value = value[:len(value)-3] + "+0000"
		}
		parsed, err := time.Parse("Mon, 2 Jan 2006 15:04:05 -0700", value)
		if err != nil {
			return time.Time{}, fmt.Errorf("malformed InRelease Valid-Until: %w", err)
		}
		expires = parsed
	}
	if expires.IsZero() {
		return time.Time{}, errors.New("missing InRelease Valid-Until")
	}
	return expires, nil
}
