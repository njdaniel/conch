package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/updateschema"
)

const (
	linuxFeed   = "v1/desktop/alpha/linux-x64.json"
	windowsFeed = "v1/desktop/alpha/windows-x64.json"
)

var fixtureNow = time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

type fixture struct {
	dir     string
	key     ed25519.PrivateKey
	trusted map[string]ed25519.PublicKey
	bundle  map[string][]byte
	live    map[string][]byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	pub, key := generateKey(t)
	f := &fixture{
		dir: t.TempDir(), key: key,
		trusted: map[string]ed25519.PublicKey{updateschema.UpdateKeyID(pub): pub},
		bundle:  make(map[string][]byte), live: make(map[string][]byte),
	}
	f.writeFeed(t, linuxFeed, updateschema.UpdatePlatformLinuxX64)
	f.writeFeed(t, windowsFeed, updateschema.UpdatePlatformWindowsX64)
	for _, name := range []string{linuxFeed, windowsFeed} {
		f.setLive(t, name, bytes.ReplaceAll(f.bundle[name], []byte("2026-12-18"), []byte("2026-12-17")))
	}
	return f
}

func generateKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return pub, key
}

func (f *fixture) writeFeed(t *testing.T, name string, platform updateschema.UpdatePlatform) {
	t.Helper()
	data, err := os.ReadFile("testdata/feed.json")
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.ReplaceAll(data, []byte("linux-x64"), []byte(platform))
	f.setBundle(t, name, data, f.key)
}

func sign(t *testing.T, data []byte, key ed25519.PrivateKey) []byte {
	t.Helper()
	sig, err := updateschema.SignUpdateFeed(data, key)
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
	return sigs
}

func (f *fixture) setLive(t *testing.T, name string, data []byte) {
	t.Helper()
	f.live[name], f.live[name+signatureSuffix] = data, sign(t, data, f.key)
}

func (f *fixture) setBundle(t *testing.T, name string, data []byte, key ed25519.PrivateKey) {
	t.Helper()
	f.put(t, name, data)
	f.put(t, name+signatureSuffix, sign(t, data, key))
}

func (f *fixture) put(t *testing.T, name string, data []byte) {
	t.Helper()
	file := filepath.Join(f.dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil { // #nosec G703 -- fixture is confined to t.TempDir.
		t.Fatal(err)
	}
	f.bundle[name] = data
}

func (f *fixture) remove(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(f.dir, name)); err != nil {
		t.Fatal(err)
	}
	delete(f.bundle, name)
}

func TestPublishRefusesBeforeStaging(t *testing.T) {
	tests := []struct {
		name, want string
		change     func(*testing.T, *fixture)
	}{
		{"missing signature", "missing signature", func(t *testing.T, f *fixture) {
			f.remove(t, linuxFeed+signatureSuffix)
		}},
		{"orphan signature", "no feed", func(t *testing.T, f *fixture) {
			f.remove(t, linuxFeed)
		}},
		{"unknown key", "no signature by a trusted update key", func(t *testing.T, f *fixture) {
			_, other := generateKey(t)
			f.setBundle(t, linuxFeed, f.bundle[linuxFeed], other)
		}},
		{"tampered feed", "no signature by a trusted update key verifies", func(t *testing.T, f *fixture) {
			f.put(t, linuxFeed, append(slices.Clone(f.bundle[linuxFeed]), '\n'))
		}},
		{"strict decode", "unknown, missing, null or mistyped fields", func(t *testing.T, f *fixture) {
			data := bytes.Replace(f.bundle[linuxFeed], []byte(`"version": 1`), []byte(`"version": 1, "extra": true`), 1)
			f.setBundle(t, linuxFeed, data, f.key)
		}},
		{"wrong platform", "requested", func(t *testing.T, f *fixture) {
			f.setBundle(t, linuxFeed, f.bundle[windowsFeed], f.key)
		}},
		{"expired", "expired", func(t *testing.T, f *fixture) {
			data := bytes.Replace(f.live[linuxFeed], []byte("2027-01-17"), []byte("2026-12-18"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
		}},
		{"future bundle feed", "issued_at is more than 5 minutes ahead", func(t *testing.T, f *fixture) {
			data := bytes.Replace(f.bundle[linuxFeed], []byte("2026-12-18T12:00:00Z"), []byte("2026-12-18T12:05:01Z"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
		}},
		{"overlong bundle feed", "lifetime exceeds 45 days", func(t *testing.T, f *fixture) {
			data := bytes.Replace(f.bundle[linuxFeed], []byte("2027-01-17T12:00:00Z"), []byte("2027-02-01T12:00:01Z"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
		}},
		{"older than live", "older than the live feed", func(t *testing.T, f *fixture) {
			data := bytes.Replace(f.bundle[linuxFeed], []byte("2026-12-18"), []byte("2026-12-16"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
		}},
		{"same time different bytes", "differ at the same issued_at", func(t *testing.T, f *fixture) {
			f.setLive(t, linuxFeed, append(slices.Clone(f.bundle[linuxFeed]), '\n'))
		}},
		{"future live feed", "live feed issued_at is more than 5 minutes in the future", func(t *testing.T, f *fixture) {
			// Sign a live feed dated past the 5-minute skew, then restore the
			// bundle so only the live check can refuse.
			original := slices.Clone(f.bundle[linuxFeed])
			data := bytes.Replace(original, []byte("2026-12-18T12:00:00Z"), []byte("2026-12-18T12:05:01Z"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
			f.setLive(t, linuxFeed, data)
			f.setBundle(t, linuxFeed, original, f.key)
		}},
		{"live feed within the clock skew", "bundle issued_at is older than the live feed", func(t *testing.T, f *fixture) {
			// A live feed up to 5 minutes ahead is accepted as the baseline.
			original := slices.Clone(f.bundle[linuxFeed])
			data := bytes.Replace(original, []byte("2026-12-18T12:00:00Z"), []byte("2026-12-18T12:04:00Z"), 1)
			f.setBundle(t, linuxFeed, data, f.key)
			f.setLive(t, linuxFeed, data)
			f.setBundle(t, linuxFeed, original, f.key)
		}},
		{"invalid live signature", "invalid live feed", func(_ *testing.T, f *fixture) {
			f.live[linuxFeed+signatureSuffix] = f.bundle[linuxFeed+signatureSuffix]
		}},
		{"incomplete live feed", "incomplete", func(_ *testing.T, f *fixture) {
			delete(f.live, linuxFeed+signatureSuffix)
		}},
		{"orphan live signature", "incomplete", func(_ *testing.T, f *fixture) {
			delete(f.live, linuxFeed)
		}},
		{"canonical deployment without a live baseline", "live feed presence disagree", func(_ *testing.T, f *fixture) {
			clear(f.live)
		}},
		{"partial replacement of site", "live feed is missing", func(t *testing.T, f *fixture) {
			f.remove(t, windowsFeed)
			f.remove(t, windowsFeed+signatureSuffix)
		}},
		{"unknown file", "outside the signed feed layout", func(t *testing.T, f *fixture) {
			f.put(t, "BUNDLE", []byte("unexpected"))
		}},
		{"caller supplied Pages config", "outside the signed feed layout", func(t *testing.T, f *fixture) {
			f.put(t, "_redirects", []byte("unexpected"))
		}},
		{"HTML", "HTML is forbidden", func(t *testing.T, f *fixture) {
			f.put(t, "index.HTML", []byte("<html></html>"))
		}},
		{"oversized", "25 MiB", func(t *testing.T, f *fixture) {
			if err := os.Truncate(filepath.Join(f.dir, linuxFeed), pagesFileLimit+1); err != nil {
				t.Fatal(err)
			}
		}},
		{"signature over schema size limit", "exceeds 4096 bytes", func(t *testing.T, f *fixture) {
			f.put(t, linuxFeed+signatureSuffix, make([]byte, updateschema.UpdateFeedSignaturesMaxBytes+1))
		}},
		{"symlinked file", "symlink", func(t *testing.T, f *fixture) {
			f.remove(t, linuxFeed)
			if err := os.Symlink("windows-x64.json", filepath.Join(f.dir, linuxFeed)); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlinked directory", "symlink", func(t *testing.T, f *fixture) {
			if err := os.Symlink("alpha", filepath.Join(f.dir, "v1/desktop/beta")); err != nil {
				t.Fatal(err)
			}
		}},
		{"symlinked root", "symlink", func(t *testing.T, f *fixture) {
			link := filepath.Join(t.TempDir(), "bundle")
			if err := os.Symlink(f.dir, link); err != nil {
				t.Fatal(err)
			}
			f.dir = link
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t)
			tt.change(t, f)
			fake := newFakePages(t, f, "")
			err := publish(t.Context(), fake.client, fake.url, f.dir, f.trusted, clock, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("publish error = %v, want %q", err, tt.want)
			}
			if calls := fake.apiCalls(); len(calls) > 0 && !slices.Equal(calls, []string{"project"}) {
				t.Errorf("staging or deployment after a refusal, API sequence = %v", calls)
			}
		})
	}
}

func clock() time.Time { return fixtureNow }

func TestPublishSuccess(t *testing.T) {
	for _, mode := range []string{"normal", "first", "cached", "expired live", "identical timestamp", "async"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t)
			previous := previousID
			calls := []string{"project", "upload-token", "check-missing", "upload", "upsert-hashes", "project", "create"}
			switch mode {
			case "first":
				clear(f.live)
				previous = "none"
			case "cached":
				calls = slices.Delete(calls, 3, 4)
			case "expired live":
				data := bytes.Replace(f.live[linuxFeed], []byte("2027-01-17"), []byte("2026-12-18"), 1)
				f.setLive(t, linuxFeed, data)
			case "identical timestamp":
				f.setLive(t, linuxFeed, f.bundle[linuxFeed])
			case "async":
				calls = append(calls, "status")
			}
			fake := newFakePages(t, f, mode)
			var out bytes.Buffer
			if err := publish(t.Context(), fake.client, fake.url, f.dir, f.trusted, clock, &out); err != nil {
				t.Fatal(err)
			}
			if got := fake.apiCalls(); !slices.Equal(got, calls) {
				t.Errorf("API calls = %v, want %v", got, calls)
			}
			for _, want := range []string{"Previous deployment (audit only): " + previous, "Created deployment: " + newID,
				linuxFeed + " issued_at=2026-12-18T12:00:00Z", windowsFeed + " issued_at=2026-12-18T12:00:00Z"} {
				if !strings.Contains(out.String(), want+"\n") {
					t.Errorf("output missing %q", want)
				}
			}
			fake.mu.Lock()
			defer fake.mu.Unlock()
			confirmed := slices.Clone(fake.confirmed)
			slices.Sort(confirmed)
			if !slices.Equal(confirmed, []string{linuxFeed, linuxFeed + signatureSuffix, windowsFeed, windowsFeed + signatureSuffix}) {
				t.Errorf("confirmed paths = %v", confirmed)
			}
		})
	}
}

func TestPublishFailure(t *testing.T) {
	tests := []struct {
		mode, want string
		created    bool
	}{
		{"changed production", "changed during", false},
		{"partial upload", "asset upload incomplete", false},
		{"stale bytes", "live bytes differ", true},
		{"missing headers", "lacks application/json or nosniff", true},
		{"failed deployment", "did not finish successfully", true},
		{"invalid create response", "Deployment state is unknown. Check the live feeds. Re-running with the same bundle is safe", true},
		{"API error", "Pages API returned HTTP 400", false},
		{"API error envelope", "Pages API reported failure", false},
		{"API redirect", "Pages API returned HTTP 307", false},
		{"host redirect", "update host returned HTTP 307", false},
		{"live feeds without canonical deployment", "live feed presence disagree", false},
	}
	for _, tt := range tests {
		t.Run(tt.mode, func(t *testing.T) {
			f := newFixture(t)
			fake := newFakePages(t, f, tt.mode)
			var out bytes.Buffer
			err := publish(t.Context(), fake.client, fake.url, f.dir, f.trusted, clock, &out)
			if err == nil {
				t.Fatal("publish unexpectedly succeeded")
			}
			for _, value := range []string{err.Error(), out.String()} {
				if strings.Contains(value, deploySentinel) || strings.Contains(value, uploadSentinel) {
					t.Fatal("publish exposed a credential")
				}
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("publish error = %v, want %q", err, tt.want)
			}
			if got := slices.Contains(fake.apiCalls(), "create"); got != tt.created {
				t.Errorf("deployment request = %t, want %t", got, tt.created)
			}
			if strings.Contains(out.String(), "issued_at=") {
				t.Error("reported a feed as confirmed after failure")
			}
		})
	}
}

func TestTokenSourcesAndArguments(t *testing.T) {
	t.Setenv("CLOUDFLARE_API_TOKEN", deploySentinel)
	file := filepath.Join(t.TempDir(), "credential-file")
	if err := os.WriteFile(file, []byte(uploadSentinel+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, file, want string }{
		{"environment", "", deploySentinel},
		{"file path takes precedence", file, uploadSentinel},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := loadToken(tt.file)
			if err != nil || got != tt.want {
				t.Fatal("did not load the expected credential")
			}
		})
	}
	for _, args := range [][]string{{"--token", deploySentinel, "bundle"}, {"bundle", deploySentinel}} {
		var out bytes.Buffer
		err := run(t.Context(), args, &out)
		if err == nil || !strings.HasPrefix(err.Error(), "usage:") {
			t.Fatal("credential argument did not get a usage error")
		}
		if strings.Contains(err.Error(), deploySentinel) || strings.Contains(out.String(), deploySentinel) {
			t.Fatal("usage output exposed a credential")
		}
	}
}

func TestPagesAssetKeyIncludesExtension(t *testing.T) {
	f := newFixture(t)
	fake := newFakePages(t, f, "")
	manifest := make(map[string]string)
	assets := make(map[string]uploadAsset)
	var headers strings.Builder
	data := []byte("same bytes")
	addAsset(manifest, assets, &headers, linuxFeed, data)
	addAsset(manifest, assets, &headers, linuxFeed+signatureSuffix, data)
	for _, key := range manifest {
		if _, err := hex.DecodeString(key); err != nil || len(key) != 32 || strings.ToLower(key) != key {
			t.Error("invalid asset key")
		}
	}
	if len(assets) != 2 {
		t.Error("identical bytes with different extensions share an asset key")
	}
	if len(fake.apiCalls()) != 0 {
		t.Error("asset construction made an API request")
	}
}
