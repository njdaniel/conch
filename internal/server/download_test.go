package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDownloadLinksMatchServerRelease(t *testing.T) {
	for _, tc := range []struct {
		version           string
		windows, deb, apk string
	}{
		{"v0.1.0-alpha.28", "Conch-0.1.0-alpha.28-unsigned-preview-setup.exe", "conch-desktop_0.1.0.alpha.28_amd64.deb", "conch-android-v0.1.0-alpha.28.apk"},
		{"v1.2.3", "Conch-1.2.3-unsigned-preview-setup.exe", "conch-desktop_1.2.3_amd64.deb", "conch-android-v1.2.3.apk"},
		{version: ""},
		{version: "dev-01877d5d419e-dirty"},
		{version: "v0.0.0-dev"},
		{version: "v1.2.3-dirty"},
		{version: "v0.1.0-alpha.27-1-g01877d5"},
		{version: "v0.0.0-20261206000000-01877d5d419e"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			page := newDownloadPage(tc.version, "windows", true)
			files := map[string]string{"windows": tc.windows, "linux": tc.deb, "android": tc.apk}
			for _, card := range page.Cards {
				file, downloadable := files[card.Platform]
				if !downloadable {
					continue
				}
				want := "https://github.com/njdaniel/conch/releases"
				if file != "" {
					want += "/download/" + tc.version + "/" + file
				}
				if card.URL != want {
					t.Errorf("%s download URL = %q, want %q", card.Name, card.URL, want)
				}
			}
		})
	}
}

func TestDownloadDeviceOrder(t *testing.T) {
	for _, tc := range []struct{ platform, ua, first string }{
		{"", "Mozilla/5.0 (X11; Linux x86_64)", "linux"},
		{"", "Mozilla/5.0 (Linux; Android 13)", "android"},
		{`"Android"`, "Mozilla/5.0 (X11; Linux x86_64)", "android"},
		{"", "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 Chrome/135.0.0.0 Safari/537.36", "android"},
		{"", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X)", "iphone"},
		{"", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", "mac"},
		{`"Windows"`, "", "windows"},
		{"", "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0)", "browser"},
		{"", "", "browser"},
	} {
		t.Run(tc.first+"/"+tc.platform+tc.ua, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, downloadPagePath, nil)
			req.Header.Set("User-Agent", tc.ua)
			req.Header.Set("Sec-CH-UA-Platform", tc.platform)
			page := newDownloadPage("", downloadDevice(req), true)
			if got := page.Cards[0].Platform; got != tc.first {
				t.Errorf("first card = %q, want %q", got, tc.first)
			}
		})
	}
}

func TestDownloadPageAllowsAPlatformChoice(t *testing.T) {
	srv := newTestServerWithConfig(t, Config{AuthMode: AuthRequired, Version: "v1.2.3"})
	req := httptest.NewRequest(http.MethodGet, downloadPagePath+"?platform=all", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64)")
	req.Header.Set("Sec-CH-UA-Platform", `"Linux"`)
	res := httptest.NewRecorder()
	srv.Handler().ServeHTTP(res, req)
	body := res.Body.String()
	for _, want := range []string{`aria-label="Choose a platform"`, `href="#android-title"`, `href="#linux-title"`, "Download Android APK"} {
		if !strings.Contains(body, want) {
			t.Errorf("platform choice is missing %q", want)
		}
	}
	if strings.Contains(body, `class="current"`) || res.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("manual platform choice must have no preferred card and must not be cached")
	}
}

func TestDownloadPageIsPublic(t *testing.T) {
	for _, tc := range []struct {
		name    string
		browser bool
	}{
		{"with web client", true},
		{"with web client disabled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{AuthMode: AuthRequired}
			if tc.browser {
				cfg.WebFS = webFSFixture()
			}
			srv := newTestServerWithConfig(t, cfg)
			req := httptest.NewRequest(http.MethodGet, downloadPagePath, nil)
			res := httptest.NewRecorder()
			srv.Handler().ServeHTTP(res, req)
			if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "<h1>Get Conch</h1>") {
				t.Fatalf("download page without credentials: HTTP %d, body %s", res.Code, res.Body.String())
			}
			if res.Header().Get("Content-Security-Policy") != webCSP || res.Header().Get("Permissions-Policy") != denyPermissionsPolicy {
				t.Errorf("download page security headers = %v", res.Header())
			}
			if got := strings.Contains(res.Body.String(), `href="/app/"`); got != tc.browser {
				t.Errorf("page links to /app/ = %t, want %t", got, tc.browser)
			}
			style := httptest.NewRecorder()
			srv.Handler().ServeHTTP(style, httptest.NewRequest(http.MethodGet, downloadPagePath+"/style.css", nil))
			if style.Code != http.StatusOK || style.Header().Get("Content-Type") != "text/css; charset=utf-8" || style.Body.Len() == 0 {
				t.Errorf("stylesheet without credentials: HTTP %d, headers %v, length %d", style.Code, style.Header(), style.Body.Len())
			}
		})
	}
}

// The page names the Android app as the phone shows it, and by its old name
// for someone whose installed or offered app is older (#3596).
func TestDownloadAndroidAppName(t *testing.T) {
	for _, tc := range []struct{ name, version string }{
		{"release build", "v1.2.3"},
		{"development build", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const want = "Open Conch (older versions are called Conch Spike), enter this server’s HTTPS address, and sign in."
			for _, card := range newDownloadPage(tc.version, "android", true).Cards {
				if card.Platform == "android" {
					if !slices.Contains(card.Steps, want) {
						t.Errorf("android steps = %q, want one to be %q", card.Steps, want)
					}
					return
				}
			}
			t.Fatal("no android card")
		})
	}
}

// Every card's guide link names a file in this repository, so renaming or
// moving a guide fails here rather than leaving a dead link on the page.
func TestDownloadGuidesExist(t *testing.T) {
	page := newDownloadPage("v1.2.3", "", true)
	prefix := downloadRepo + "/blob/v1.2.3/"
	for _, card := range page.Cards {
		rel, ok := strings.CutPrefix(card.Guide, prefix)
		if !ok {
			t.Errorf("%s: guide %q is not under %q", card.Platform, card.Guide, prefix)
			continue
		}
		info, err := os.Stat(filepath.Join("..", "..", filepath.FromSlash(rel)))
		if err != nil {
			t.Errorf("%s: guide %s: %v", card.Platform, rel, err)
		} else if !info.Mode().IsRegular() {
			t.Errorf("%s: guide %s is not a file", card.Platform, rel)
		}
	}
}
