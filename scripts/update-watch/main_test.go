package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
	"golang.org/x/crypto/openpgp/clearsign" //nolint:staticcheck // Emit test-only APT metadata.
	"golang.org/x/crypto/openpgp/packet"    //nolint:staticcheck // Generate the fixture's OpenPGP signature at runtime.
)

const (
	linuxPath   = "/v1/desktop/alpha/linux-x64.json"
	windowsPath = "/v1/desktop/alpha/windows-x64.json"
	suitePath   = "/apt/dists/alpha/InRelease"
)

type response struct {
	status int
	body   []byte
}

func TestWatch(t *testing.T) {
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	aptKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	windows := signedFeed(t, key, updateschema.UpdatePlatformWindowsX64, now.Add(30*day))

	for _, tc := range []struct {
		name           string
		remaining      time.Duration
		edit           func(*testing.T, map[string]response)
		alert          bool
		want           string
		maxReportBytes int
	}{
		{name: "30 days", remaining: 30 * day, want: "OK, 30 days left"},
		{name: "just over 21 days", remaining: 21*day + time.Second, want: "OK, 22 days left"},
		{name: "21 days", remaining: 21 * day, alert: true, want: "ALERT expiring, 21 days left"},
		{name: "21st day after cron offset", remaining: 20*day + time.Hour, alert: true, want: "ALERT expiring, 21 days left"},
		{name: "20 days", remaining: 20 * day, alert: true, want: "ALERT expiring, 20 days left"},
		{name: "20th day after a skipped run", remaining: 19*day + time.Hour, alert: true, want: "ALERT expiring, 20 days left"},
		{name: "19 days", remaining: 19 * day, want: "OK, 19 days left"},
		{name: "just over 10 days", remaining: 10*day + time.Second, want: "OK, 11 days left"},
		{name: "10 days", remaining: 10 * day, alert: true, want: "ALERT expiring, 10 days left"},
		{name: "one second left", remaining: time.Second, alert: true, want: "ALERT expiring, 1 day left"},
		{name: "expires now", alert: true, want: "ALERT expired, 0 days left"},
		{name: "already expired", remaining: -day, alert: true, want: "ALERT expired, -1 day left"},
		{name: "bad signature", remaining: 30 * day, alert: true, want: "no signature by a trusted update key verifies", edit: func(_ *testing.T, paths map[string]response) {
			paths[linuxPath+".sigs"] = windows[1]
		}},
		{name: "wrong platform despite good signature", remaining: 30 * day, alert: true, want: "requested conch-desktop alpha linux-x64", edit: func(_ *testing.T, paths map[string]response) {
			paths[linuxPath], paths[linuxPath+".sigs"] = windows[0], windows[1]
		}},
		{name: "missing feed", remaining: 30 * day, alert: true, want: `linux-x64.json: ALERT "HTTP 404"`, edit: func(_ *testing.T, paths map[string]response) {
			delete(paths, linuxPath)
		}},
		{name: "missing signature list", remaining: 30 * day, alert: true, want: "signature list: HTTP 404", edit: func(_ *testing.T, paths map[string]response) {
			delete(paths, linuxPath+".sigs")
		}},
		{name: "network failure", remaining: 30 * day, alert: true, want: "EOF", edit: func(_ *testing.T, paths map[string]response) {
			paths[linuxPath] = response{status: -1}
		}},
		{name: "redirect is a fetch failure", remaining: 30 * day, alert: true, want: "HTTP 302", edit: func(_ *testing.T, paths map[string]response) {
			paths[linuxPath] = response{status: http.StatusFound}
		}},
		{name: "oversized feed", remaining: 30 * day, alert: true, want: "response exceeds", edit: func(_ *testing.T, paths map[string]response) {
			paths[linuxPath] = response{status: http.StatusOK, body: make([]byte, updateschema.UpdateFeedMaxBytes+1)}
		}},
		{name: "no APT suite yet", remaining: 30 * day, want: "InRelease: no suite yet"},
		{name: "APT at 21 days in UTC", remaining: 30 * day, alert: true, want: "InRelease: ALERT expiring, 21 days left", edit: func(t *testing.T, paths map[string]response) {
			date := now.Add(21 * day).Format(time.RFC1123)
			paths[suitePath] = signedRelease(t, aptKey, "Valid-Until: "+date)
		}},
		{name: "APT at 10 days with numeric zone", remaining: 30 * day, alert: true, want: "InRelease: ALERT expiring, 10 days left", edit: func(t *testing.T, paths map[string]response) {
			date := now.Add(10 * day).In(time.FixedZone("UTC-05", -5*60*60)).Format(time.RFC1123Z)
			paths[suitePath] = signedRelease(t, aptKey, "Valid-Until: "+date)
		}},
		{name: "APT expired", remaining: 30 * day, alert: true, want: "InRelease: ALERT expired", edit: func(t *testing.T, paths map[string]response) {
			paths[suitePath] = signedRelease(t, aptKey, "Valid-Until: "+now.Add(-time.Hour).Format(http.TimeFormat))
		}},
		{name: "APT server error", remaining: 30 * day, alert: true, want: `InRelease: ALERT "HTTP 503"`, edit: func(_ *testing.T, paths map[string]response) {
			paths[suitePath] = response{status: http.StatusServiceUnavailable}
		}},
		{name: "APT malformed date", remaining: 30 * day, alert: true, want: "malformed InRelease Valid-Until", edit: func(t *testing.T, paths map[string]response) {
			paths[suitePath] = signedRelease(t, aptKey, "Valid-Until: tomorrow")
		}},
		{name: "APT oversized malformed date", remaining: 30 * day, alert: true, want: ` [truncated]"`, maxReportBytes: 800, edit: func(t *testing.T, paths map[string]response) {
			paths[suitePath] = signedRelease(t, aptKey, "Valid-Until: "+strings.Repeat("x", aptReleaseMaxBytes-1024))
		}},
		{name: "APT missing date", remaining: 30 * day, alert: true, want: "missing InRelease Valid-Until", edit: func(t *testing.T, paths map[string]response) {
			paths[suitePath] = signedRelease(t, aptKey, "Acquire-By-Hash: yes")
		}},
		{name: "APT duplicate date", remaining: 30 * day, alert: true, want: "duplicate InRelease Valid-Until", edit: func(t *testing.T, paths map[string]response) {
			field := "Valid-Until: " + now.Add(30*day).Format(time.RFC1123)
			paths[suitePath] = signedRelease(t, aptKey, field+"\n"+field)
		}},
		{name: "APT response without cleartext envelope", remaining: 30 * day, alert: true, want: "malformed InRelease cleartext envelope", edit: func(_ *testing.T, paths map[string]response) {
			paths[suitePath] = response{status: http.StatusOK, body: []byte("Valid-Until: Fri, 01 Jan 2027 10:00:00 UTC\n")}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linux := signedFeed(t, key, updateschema.UpdatePlatformLinuxX64, now.Add(tc.remaining))
			paths := map[string]response{
				linuxPath: linux[0], linuxPath + ".sigs": linux[1],
				windowsPath: windows[0], windowsPath + ".sigs": windows[1],
			}
			if tc.edit != nil {
				tc.edit(t, paths)
			}
			host := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
					t.Errorf("expected credential-free GET for %s", req.URL.Path)
				}
				res, ok := paths[req.URL.Path]
				if !ok {
					out.WriteHeader(http.StatusNotFound)
					return
				}
				switch res.status {
				case -1:
					panic(http.ErrAbortHandler)
				case http.StatusFound:
					out.Header().Set("Location", windowsPath)
				}
				out.WriteHeader(res.status)
				_, _ = out.Write(res.body)
			}))
			defer host.Close()

			w := watch{client: watchClient(), origin: host.URL, keys: map[string]ed25519.PublicKey{updateschema.UpdateKeyID(pub): pub}}
			got, alert := w.check(t.Context(), now)
			if alert != tc.alert {
				t.Errorf("alert = %t, want %t", alert, tc.alert)
			}
			if tc.maxReportBytes > 0 && len(got) > tc.maxReportBytes {
				t.Fatalf("report is %d bytes, want at most %d", len(got), tc.maxReportBytes)
			}
			if !strings.Contains(got, tc.want) {
				t.Errorf("report missing %q:\n%s", tc.want, got)
			}
			if strings.Count(got, "\n") != 3 || !strings.Contains(got, "windows-x64.json: OK, 30 days left") {
				t.Errorf("expected one line per feed and suite:\n%s", got)
			}
		})
	}
}

func signedFeed(t *testing.T, key ed25519.PrivateKey, platform updateschema.UpdatePlatform, expires time.Time) [2]response {
	t.Helper()
	feed, err := json.Marshal(updateschema.UpdateFeedV1{
		Type: updateschema.UpdateFeedTypeFeed, Version: updateschema.UpdateFeedVersion, Component: updateschema.UpdateComponentDesktop,
		Channel: updateschema.UpdateChannelAlpha, Platform: platform, Releases: []updateschema.UpdateFeedReleaseV1{},
		IssuedAt: expires.Add(-30 * day).Format(time.RFC3339), ExpiresAt: expires.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	sig, err := updateschema.SignUpdateFeed(feed, key)
	if err != nil {
		t.Fatal(err)
	}
	sigs, err := json.Marshal(updateschema.UpdateFeedSignaturesV1{
		Type: updateschema.UpdateFeedSignaturesTypeList, Version: updateschema.UpdateFeedSignaturesVersion,
		Signatures: []updateschema.UpdateFeedSignatureV1{sig},
	})
	if err != nil {
		t.Fatal(err)
	}
	return [2]response{{status: http.StatusOK, body: feed}, {status: http.StatusOK, body: sigs}}
}

func signedRelease(t *testing.T, key *rsa.PrivateKey, fields string) response {
	t.Helper()
	var buf bytes.Buffer
	cleartext, err := clearsign.Encode(&buf, packet.NewRSAPrivateKey(time.Unix(0, 0), key), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(cleartext, "Origin: Conch\nSuite: alpha\n%s\n", fields); err != nil {
		t.Fatal(err)
	}
	if err := cleartext.Close(); err != nil {
		t.Fatal(err)
	}
	return response{status: http.StatusOK, body: buf.Bytes()}
}
