package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	aptReleaseMaxBytes = 1024 * 1024
	aptMessageBegin    = "-----BEGIN PGP SIGNED MESSAGE-----"
	aptSignatureBegin  = "-----BEGIN PGP SIGNATURE-----"
	aptSignatureEnd    = "-----END PGP SIGNATURE-----"
)

func (w watch) aptExpiry(ctx context.Context, path string) (time.Time, error) {
	data, err := w.fetch(ctx, path, aptReleaseMaxBytes)
	if err != nil {
		return time.Time{}, err
	}
	return parseAPTExpiry(data)
}

// parseAPTExpiry reads the Release fields inside the OpenPGP cleartext
// envelope. The APT client verifies the signature using its installed keyring.
// The update watcher only reads the cleartext fields.
func parseAPTExpiry(data []byte) (time.Time, error) {
	plaintext, ok := inReleaseCleartext(string(data))
	if !ok {
		return time.Time{}, errors.New("malformed InRelease cleartext envelope")
	}
	var expires time.Time
	for line := range strings.SplitSeq(plaintext, "\n") {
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

// inReleaseCleartext reads one cleartext envelope as described in RFC 9580, section 7.
func inReleaseCleartext(data string) (string, bool) {
	line, rest := cutInReleaseLine(data)
	if line != aptMessageBegin {
		return "", false
	}
	for {
		line, rest = cutInReleaseLine(rest)
		if line == "" {
			break
		}
		value, ok := strings.CutPrefix(line, "Hash: ")
		if !ok || strings.TrimSpace(value) == "" || strings.ContainsFunc(value, func(r rune) bool {
			return r < ' ' || r > '~'
		}) {
			return "", false
		}
	}

	var plaintext strings.Builder
	for rest != "" {
		line, rest = cutInReleaseLine(rest)
		if line == aptSignatureBegin {
			return plaintext.String(), validInReleaseSignatureArmor(rest)
		}
		if strings.HasPrefix(line, "-") {
			unescaped, ok := strings.CutPrefix(line, "- ")
			if !ok {
				return "", false
			}
			line = unescaped
		}
		plaintext.WriteString(strings.TrimRight(line, " \t"))
		plaintext.WriteByte('\n')
	}
	return "", false
}

func validInReleaseSignatureArmor(rest string) bool {
	for {
		var line string
		line, rest = cutInReleaseLine(rest)
		if strings.TrimSpace(line) == "" {
			break
		}
		key, value, ok := strings.Cut(line, ": ")
		if !ok || key == "" || strings.TrimSpace(value) == "" || strings.ContainsFunc(key, func(r rune) bool {
			return r <= ' ' || r > '~' || r == ':'
		}) {
			return false
		}
	}
	body, tail, ok := strings.Cut(rest, "\n"+aptSignatureEnd)
	if !ok || strings.TrimSpace(tail) != "" {
		return false
	}
	body = strings.TrimSuffix(body, "\r")
	lastLine := body[strings.LastIndexByte(body, '\n')+1:]
	if strings.HasPrefix(lastLine, "=") {
		// The optional checksum occupies one line. Only its encoding matters here.
		if len(lastLine) != 5 {
			return false
		}
		if _, err := base64.RawStdEncoding.DecodeString(lastLine[1:]); err != nil {
			return false
		}
		body = body[:len(body)-len(lastLine)]
	}
	decoded, err := base64.StdEncoding.DecodeString(body)
	return err == nil && len(decoded) > 0
}

func cutInReleaseLine(data string) (line, rest string) {
	line, rest, newline := strings.Cut(data, "\n")
	if newline {
		line = strings.TrimSuffix(line, "\r")
	}
	return line, rest
}
