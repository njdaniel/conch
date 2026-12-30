package server

import (
	_ "embed"
	"html/template"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/njdaniel/conch/internal/buildinfo"
)

const (
	downloadPagePath = "/get-conch"
	downloadRepo     = "https://github.com/njdaniel/conch"
	downloadReleases = downloadRepo + "/releases"
)

//go:embed download.html
var downloadHTML string

//go:embed download.css
var downloadCSS string

var downloadTemplate = template.Must(template.New("download").Parse(downloadHTML))

// Match the tag grammar used by scripts/desktop-version.sh. Development
// stamps from git describe, Go pseudo-versions and v0.0.0-dev have no assets.
var downloadTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$`)

type downloadCard struct {
	Platform, Name, Detail string
	Action, URL            string
	Guide                  string
	Steps                  []string
}

type downloadPage struct {
	Tag, Device string
	AppURL      string
	Cards       []downloadCard
}

func newDownloadPage(version, device string, browserAvailable bool) downloadPage {
	page := downloadPage{Device: device}
	guideRef := "main"
	windows, linux, android := downloadReleases, downloadReleases, downloadReleases
	windowsAction, linuxAction, androidAction := "Find Windows releases", "Find Linux releases", "Find Android releases"
	// make build uses git describe --dirty. An exact stable tag with a dirty
	// worktree would otherwise look like a prerelease named "dirty".
	if version != buildinfo.Unknown && !strings.HasSuffix(version, "-dirty") && downloadTag.MatchString(version) {
		page.Tag = version
		guideRef = version
		assets := downloadReleases + "/download/" + version + "/"
		appVersion := strings.TrimPrefix(version, "v")
		// release.yml replaces the Debian package version's tilde with a dot
		// for the asset name, while keeping the tilde inside the package.
		debAssetVersion := strings.Replace(appVersion, "-", ".", 1)
		windows = assets + "Conch-" + appVersion + "-unsigned-preview-setup.exe"
		linux = assets + "conch-desktop_" + debAssetVersion + "_amd64.deb"
		android = assets + "conch-android-" + version + ".apk"
		windowsAction, linuxAction, androidAction = "Download Windows installer", "Download .deb", "Download Android APK"
	}
	if browserAvailable {
		page.AppURL = "/app/"
	}
	guide := downloadRepo + "/blob/" + guideRef + "/"
	page.Cards = []downloadCard{
		{
			Platform: "windows", Name: "Windows", Detail: "64-bit · Unsigned preview",
			Action: windowsAction, URL: windows, Guide: guide + "docs/desktop/windows.md",
			Steps: []string{
				"Download the installer and verify it using the guide.",
				"Open the installer. If SmartScreen warns you about the unsigned preview, choose More info, then Run anyway for the verified file.",
				"Follow the prompts, then open Conch from Start and sign in to this server.",
			},
		},
		{
			Platform: "linux", Name: "Linux", Detail: "Ubuntu 24.04 or Pop!_OS 24.04 · 64-bit .deb preview",
			Action: linuxAction, URL: linux, Guide: guide + "docs/desktop/linux.md",
			Steps: []string{
				"Download the .deb and verify it using the guide.",
				"In a terminal, run sudo apt install with ./ followed by the downloaded filename.",
				"Open Conch from your app menu, enter this server’s address, and sign in.",
			},
		},
		{
			Platform: "android", Name: "Android", Detail: "Android 12+ · Signed preview",
			Action: androidAction, URL: android, Guide: guide + "docs/mobile/android-install.md",
			Steps: []string{
				"Download the APK and open it on your phone.",
				"If prompted, allow installs from your browser or Files. Play Protect may offer to scan the APK.",
				"Install the app, then turn off the install permission you enabled.",
				"Open Conch (older versions are called Conch Spike), enter this server’s HTTPS address, and sign in.",
			},
		},
		{
			Platform: "mac", Name: "Mac", Detail: "Apple silicon · macOS 15+ · Unsigned preview",
			Guide: guide + "docs/desktop/macos.md",
			Steps: []string{
				"Use the guide to find a CI preview. Releases currently ship without a Mac installer.",
				"Unzip the artifact, open the .dmg, and drag Conch into Applications.",
				"If macOS blocks the preview, confirm its source, then choose Open Anyway in System Settings → Privacy & Security.",
				"Open Conch and sign in to a server compatible with that preview.",
			},
		},
		{
			Platform: "iphone", Name: "iPhone", Detail: "Native app coming soon",
			Action: "Use Conch in Safari", URL: page.AppURL, Guide: guide + "docs/alpha-tester-guide.md",
			Steps: []string{
				"Open this server’s Conch web client in Safari.",
				"Sign in or open the invite sent by your server’s operator.",
				"For quick access, use Safari’s Share menu to add Conch to your Home Screen.",
			},
		},
		{
			Platform: "browser", Name: "Browser", Detail: "No install needed",
			Action: "Open Conch in your browser", URL: page.AppURL, Guide: guide + "docs/alpha-tester-guide.md",
			Steps: []string{
				"Open the web client for this server.",
				"Sign in with your Conch account or use an invite.",
				"Bookmark the sign-in page to return later.",
			},
		},
	}
	// Move the visitor's platform to the front in DOM and keyboard order.
	for i, card := range page.Cards {
		if card.Platform == device {
			copy(page.Cards[1:i+1], page.Cards[:i])
			page.Cards[0] = card
			break
		}
	}
	return page
}

func downloadDevice(r *http.Request) string {
	if r.URL.Query().Get("platform") == "all" {
		return ""
	}
	ua := strings.ToLower(r.UserAgent())
	platform := strings.ToLower(strings.Trim(r.Header.Get("Sec-CH-UA-Platform"), `"`))
	switch {
	case platform == "android" || strings.Contains(ua, "android"):
		return "android"
	case platform == "ios" || strings.Contains(ua, "iphone") || strings.Contains(ua, "ipad") || strings.Contains(ua, "ipod"):
		return "iphone"
	case platform == "windows" || strings.Contains(ua, "windows"):
		return "windows"
	case platform == "macos" || strings.Contains(ua, "macintosh") || strings.Contains(ua, "mac os x"):
		return "mac"
	case platform == "linux" || strings.Contains(ua, "linux"):
		return "linux"
	default:
		return "browser"
	}
}

func downloadHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Security-Policy", webCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

func (s *Server) handleDownloadPage(w http.ResponseWriter, r *http.Request) {
	downloadHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "User-Agent, Sec-CH-UA-Platform")
	page := newDownloadPage(s.cfg.Version, downloadDevice(r), s.cfg.WebDir != "" || s.cfg.WebFS != nil)
	// The template is checked at startup. The remaining errors are writes
	// to a connection that has closed.
	_ = downloadTemplate.Execute(w, page)
}

func handleDownloadCSS(w http.ResponseWriter, r *http.Request) {
	downloadHeaders(w)
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeContent(w, r, "download.css", time.Time{}, strings.NewReader(downloadCSS))
}
