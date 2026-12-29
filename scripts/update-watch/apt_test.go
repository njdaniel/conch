package main

import (
	"strings"
	"testing"
	"time"
)

func inReleaseFixture(fields string) string {
	return `-----BEGIN PGP SIGNED MESSAGE-----
Hash: SHA256

` + fields + `
-----BEGIN PGP SIGNATURE-----

ZHVtbXk=
-----END PGP SIGNATURE-----
`
}

func TestAPTExpiryEnvelope(t *testing.T) {
	const (
		field     = "Valid-Until: Fri, 01 Jan 2027 10:00:00 UTC"
		malformed = "malformed InRelease cleartext envelope"
	)
	valid := inReleaseFixture(field)
	withoutDate := inReleaseFixture("Acquire-By-Hash: yes")
	wantExpiry := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name    string
		message string
		wantErr string
	}{
		{name: "LF", message: valid},
		{name: "CRLF", message: strings.ReplaceAll(valid, "\n", "\r\n")},
		{name: "no final newline", message: strings.TrimSuffix(valid, "\n")},
		{name: "trailing whitespace", message: valid + " \t\r\n"},
		{name: "no Hash header", message: strings.Replace(valid, "Hash: SHA256\n", "", 1)},
		{name: "multiple Hash headers", message: strings.Replace(valid, "Hash: SHA256\n", "Hash: SHA256\nHash: SHA512\n", 1)},
		{name: "signature armor header", message: strings.Replace(valid, aptSignatureBegin+"\n", aptSignatureBegin+"\nVersion: example\n", 1)},
		{name: "signature armor checksum", message: strings.Replace(valid, "ZHVtbXk=\n", "ZHVtbXk=\n=AAAA\n", 1)},
		{name: "missing message marker", message: strings.TrimPrefix(valid, aptMessageBegin+"\n"), wantErr: malformed},
		{name: "doubled message marker", message: aptMessageBegin + "\n" + valid, wantErr: malformed},
		{name: "message marker suffix", message: strings.Replace(valid, aptMessageBegin, aptMessageBegin+" ", 1), wantErr: malformed},
		{name: "missing signature begin", message: strings.Replace(valid, aptSignatureBegin+"\n", "", 1), wantErr: malformed},
		{name: "doubled signature begin", message: strings.Replace(valid, aptSignatureBegin, aptSignatureBegin+"\n"+aptSignatureBegin, 1), wantErr: malformed},
		{name: "doubled signature end", message: valid + aptSignatureEnd + "\n", wantErr: malformed},
		{name: "unknown cleartext header", message: strings.Replace(valid, "Hash: SHA256", "Version: example", 1), wantErr: malformed},
		{name: "no empty line after cleartext headers", message: strings.Replace(valid, "\n\n", "\n", 1), wantErr: malformed},
		{name: "no empty line after signature begin", message: strings.Replace(valid, aptSignatureBegin+"\n\n", aptSignatureBegin+"\n", 1), wantErr: malformed},
		{name: "text before", message: "prefix\n" + valid, wantErr: malformed},
		{name: "text after", message: valid + "suffix\n", wantErr: malformed},
		{name: "dash-escaped marker", message: inReleaseFixture("- " + aptSignatureBegin + "\n" + field)},
		{name: "dash-escaped field", message: inReleaseFixture("- " + field)},
		{name: "unescaped dash", message: inReleaseFixture("-unescaped\n" + field), wantErr: malformed},
		{name: "cut off in signature", message: strings.TrimSuffix(valid, aptSignatureEnd+"\n"), wantErr: malformed},
		{name: "empty signature body", message: strings.Replace(valid, "ZHVtbXk=\n", "", 1), wantErr: malformed},
		{name: "invalid signature body", message: strings.Replace(valid, "ZHVtbXk=", "invalid!", 1), wantErr: malformed},
		{name: "two messages", message: valid + valid, wantErr: malformed},
		{name: "date after signature", message: withoutDate + field + "\n", wantErr: malformed},
		{name: "date in signature armor header", message: strings.Replace(withoutDate, aptSignatureBegin+"\n", aptSignatureBegin+"\n"+field+"\n", 1), wantErr: "missing InRelease Valid-Until"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseAPTExpiry([]byte(tc.message))
			if tc.wantErr != "" {
				if err == nil || err.Error() != tc.wantErr {
					t.Fatalf("parse error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || !got.Equal(wantExpiry) {
				t.Fatalf("expiry = %v, error = %v, want %v", got, err, wantExpiry)
			}
		})
	}
}
