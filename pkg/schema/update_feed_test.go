package schema

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var updateFeedFixtures = []string{"update-feed-v1.json", "update-feed-v1-linux.json", "update-feed-v1-empty.json"}

func readUpdateFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name)) // #nosec G304 -- fixed fixture names
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestUpdateFeedGolden(t *testing.T) {
	for _, name := range updateFeedFixtures {
		t.Run(name, func(t *testing.T) {
			assertGoldenFixture(t, name, func() any { return new(UpdateFeedV1) })
			if _, err := ParseUpdateFeedV1(readUpdateFixture(t, name)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Every refusal the strict decoder owns: the shape, not the values. Each is a
// one-place edit of the signed Windows fixture.
func TestUpdateFeedStrictDecoding(t *testing.T) {
	golden := string(readUpdateFixture(t, "update-feed-v1.json"))
	for _, tc := range []struct{ name, old, replacement string }{
		{"unknown top-level key", `"releases": [`, `"mirror": "https://example.com/", "releases": [`},
		{"unknown release key", `"asset": "Conch-0.1.0-alpha.33-setup.exe",`, `"asset": "Conch-0.1.0-alpha.33-setup.exe", "url": "https://example.com/x.exe",`},
		{"key in another case", `"channel":`, `"Channel":`},
		{"duplicate top-level key", `"channel": "alpha",`, `"channel": "beta", "channel": "alpha",`},
		{"duplicate release key", `"size": 130412345,`, `"size": 1, "size": 130412345,`},
		{"duplicate key by escape", `"channel": "alpha",`, `"channel": "beta", "channel": "alpha",`},
		{"missing key", `"issued_at": "2026-12-20T10:00:00Z",`, ``},
		{"missing release key", "],\n      \"release_evidence_sha256\": \"e2e5ecf7fec1c8d3dadda4afb6b9808b92959c676e7178434a4d545f2629303b\"", "]"},
		{"null value", `"channel": "alpha"`, `"channel": null`},
		{"null list", `"servers": [
        "v0.1.0-alpha.31",
        "v0.1.0-alpha.32"
      ]`, `"servers": null`},
		{"empty debian_version on windows", `"asset": "Conch-0.1.0-alpha.33-setup.exe",`, `"debian_version": "", "asset": "Conch-0.1.0-alpha.33-setup.exe",`},
		{"string for integer", `"size": 130412345`, `"size": "130412345"`},
		{"boolean for integer", `"version": 1`, `"version": true`},
		{"string for list", `"servers": [
        "v0.1.0-alpha.31",
        "v0.1.0-alpha.32"
      ]`, `"servers": "v0.1.0-alpha.31"`},
		{"object for list", `"servers": [
        "v0.1.0-alpha.31",
        "v0.1.0-alpha.32"
      ]`, `"servers": {"a": "v0.1.0-alpha.31"}`},
		{"number for string", `"tag": "v0.1.0-alpha.33"`, `"tag": 33`},
		{"fractional integer", `"size": 130412345`, `"size": 130412345.0`},
		{"exponent integer", `"size": 130412345`, `"size": 1.30412345e8`},
		{"negative zero", `"version": 1`, `"version": -0`},
		{"integer of 2^53", `"size": 130412345`, `"size": 9007199254740992`},
		{"integer above int64", `"size": 130412345`, `"size": 99999999999999999999`},
		{"integer below -(2^53-1)", `"version": 1`, `"version": -9007199254740992`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(golden, tc.old, tc.replacement, 1)
			if mutated == golden {
				t.Fatal("fixture mutation did not apply")
			}
			if _, err := ParseUpdateFeedV1([]byte(mutated)); err == nil {
				t.Fatal("refused shape was accepted")
			}
		})
	}
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"empty", nil},
		{"over the size cap", append([]byte(golden), make([]byte, UpdateFeedMaxBytes)...)},
		{"over the size cap by whitespace", []byte(golden + strings.Repeat(" ", UpdateFeedMaxBytes-len(golden)+1))},
		{"trailing value", []byte(golden + "{}")},
		{"two documents", []byte(golden + golden)},
		{"not an object", []byte(`[` + golden + `]`)},
		{"a string", []byte(`"conch-update-feed"`)},
		{"truncated", []byte(golden[:len(golden)/2])},
		{"not UTF-8", []byte(strings.Replace(golden, "windows-x64", "windows-x64\xff", 1))},
		{"nested too deeply", []byte(strings.Replace(golden, `"releases": [`, `"x": [[[[[[[[[[]]]]]]]]]], "releases": [`, 1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseUpdateFeedV1(tc.data); err == nil {
				t.Fatal("refused document was accepted")
			}
		})
	}
	t.Run("whitespace and key order are immaterial", func(t *testing.T) {
		reordered := strings.Replace(golden, `"type": "conch-update-feed",
  "version": 1,`, `"version": 1,   "type": "conch-update-feed",`, 1)
		if reordered == golden {
			t.Fatal("fixture mutation did not apply")
		}
		if _, err := ParseUpdateFeedV1([]byte(reordered)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestUpdateFeedValidate(t *testing.T) {
	windows, err := ParseUpdateFeedV1(readUpdateFixture(t, "update-feed-v1.json"))
	if err != nil {
		t.Fatal(err)
	}
	linux, err := ParseUpdateFeedV1(readUpdateFixture(t, "update-feed-v1-linux.json"))
	if err != nil {
		t.Fatal(err)
	}
	// clone copies the feed deeply enough that a case's edit stays its own.
	clone := func(f UpdateFeedV1) UpdateFeedV1 {
		out := f
		out.Releases = make([]UpdateFeedReleaseV1, len(f.Releases))
		for i, r := range f.Releases {
			r.Servers = append([]string(nil), r.Servers...)
			out.Releases[i] = r
		}
		return out
	}
	// retag gives release i a tag and the versions that go with it, so a
	// case tests the tag alone.
	retag := func(f *UpdateFeedV1, i int, tag string) {
		f.Releases[i].Tag = tag
		f.Releases[i].AppVersion = strings.TrimPrefix(tag, "v")
		f.Releases[i].HelperVersion = strings.TrimPrefix(tag, "v")
		if f.Platform == UpdatePlatformLinuxX64 {
			f.Releases[i].DebianVersion = UpdateDebianVersion(f.Releases[i].AppVersion)
		}
	}
	release := func(n int) UpdateFeedReleaseV1 {
		r := windows.Releases[1]
		r.Tag = "v0.1.0-alpha." + strconv.Itoa(n)
		r.AppVersion, r.HelperVersion = r.Tag[1:], r.Tag[1:]
		r.Servers = []string{r.Tag}
		return r
	}

	accepted := []struct {
		name string
		base UpdateFeedV1
		edit func(*UpdateFeedV1)
	}{
		{"the fixture", windows, func(*UpdateFeedV1) {}},
		{"the Linux fixture", linux, func(*UpdateFeedV1) {}},
		{"no releases", windows, func(f *UpdateFeedV1) { f.Releases = []UpdateFeedReleaseV1{} }},
		{"the release cap", windows, func(f *UpdateFeedV1) {
			f.Releases = nil
			for n := 40; n > 40-UpdateFeedMaxReleases; n-- {
				f.Releases = append(f.Releases, release(n))
			}
		}},
		{"the largest safe size", windows, func(f *UpdateFeedV1) { f.Releases[0].Size = UpdateMaxSafeInteger }},
		{"a one-second lifetime", windows, func(f *UpdateFeedV1) { f.ExpiresAt = "2026-12-20T10:00:01Z" }},
		{"a beta feed", windows, func(f *UpdateFeedV1) {
			f.Channel = UpdateChannelBeta
			retag(f, 0, "v0.2.0-rc.1")
			retag(f, 1, "v0.2.0-beta.3")
		}},
		{"a stable feed", windows, func(f *UpdateFeedV1) {
			f.Channel = UpdateChannelStable
			retag(f, 0, "v1.0.10")
			retag(f, 1, "v1.0.9")
		}},
		{"a macOS feed", windows, func(f *UpdateFeedV1) {
			f.Platform = UpdatePlatformMacOSArm64
			f.Releases[0].Asset = "Conch-0.1.0-alpha.33-arm64.zip"
			f.Releases[1].Asset = "Conch-0.1.0-alpha.32-arm64.zip"
		}},
		{"a name that only starts like a device", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "CONsole-setup.exe" }},
		{"a helper version of its own", windows, func(f *UpdateFeedV1) { f.Releases[0].HelperVersion = "0.2.0" }},
		{"the longest asset name", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = strings.Repeat("a", UpdateAssetMaxBytes-4) + ".exe" }},
		{"the server cap", windows, func(f *UpdateFeedV1) {
			f.Releases[0].Servers = nil
			for n := range UpdateFeedMaxServers {
				f.Releases[0].Servers = append(f.Releases[0].Servers, "v0.0."+strconv.Itoa(n))
			}
		}},
	}
	for _, tc := range accepted {
		t.Run("accepts/"+tc.name, func(t *testing.T) {
			f := clone(tc.base)
			tc.edit(&f)
			if err := f.Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}

	refused := []struct {
		name string
		base UpdateFeedV1
		edit func(*UpdateFeedV1)
	}{
		// The envelope.
		{"another type", windows, func(f *UpdateFeedV1) { f.Type = "conch-update-manifest" }},
		{"an empty type", windows, func(f *UpdateFeedV1) { f.Type = "" }},
		{"version 2", windows, func(f *UpdateFeedV1) { f.Version = 2 }},
		{"version 0", windows, func(f *UpdateFeedV1) { f.Version = 0 }},
		{"another component", windows, func(f *UpdateFeedV1) { f.Component = "conch-voice" }},
		{"the nightly channel", windows, func(f *UpdateFeedV1) { f.Channel = "nightly" }},
		{"an unknown platform", windows, func(f *UpdateFeedV1) { f.Platform = "windows-arm64" }},

		// Times.
		{"expires_at equal to issued_at", windows, func(f *UpdateFeedV1) { f.ExpiresAt = f.IssuedAt }},
		{"expires_at before issued_at", windows, func(f *UpdateFeedV1) { f.ExpiresAt = "2026-12-19T10:00:00Z" }},
		{"an offset instead of Z", windows, func(f *UpdateFeedV1) { f.IssuedAt = "2026-12-20T10:00:00+00:00" }},
		{"a non-UTC offset", windows, func(f *UpdateFeedV1) { f.IssuedAt = "2026-12-20T11:00:00+01:00" }},
		{"fractional seconds", windows, func(f *UpdateFeedV1) { f.IssuedAt = "2026-12-20T10:00:00.5Z" }},
		{"a lowercase z", windows, func(f *UpdateFeedV1) { f.ExpiresAt = "2027-01-19T10:00:00z" }},
		{"a date only", windows, func(f *UpdateFeedV1) { f.ExpiresAt = "2027-01-19" }},
		{"an empty issued_at", windows, func(f *UpdateFeedV1) { f.IssuedAt = "" }},

		// The release list.
		{"no release list", windows, func(f *UpdateFeedV1) { f.Releases = nil }},
		{"more than the release cap", windows, func(f *UpdateFeedV1) {
			f.Releases = nil
			for n := 40; n >= 40-UpdateFeedMaxReleases; n-- {
				f.Releases = append(f.Releases, release(n))
			}
		}},
		{"oldest first", windows, func(f *UpdateFeedV1) { f.Releases[0], f.Releases[1] = f.Releases[1], f.Releases[0] }},
		{"the same tag twice", windows, func(f *UpdateFeedV1) { f.Releases[1] = f.Releases[0] }},
		{"newest first by text but not by version", windows, func(f *UpdateFeedV1) {
			retag(f, 0, "v0.1.0-alpha.9")
			retag(f, 1, "v0.1.0-alpha.10")
		}},

		// Tags and the channel grammar.
		{"a beta tag in an alpha feed", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.2.0-beta.1") }},
		{"an rc tag in an alpha feed", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.2.0-rc.1") }},
		{"a stable tag in an alpha feed", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.2.0") }},
		{"an alpha tag in a beta feed", windows, func(f *UpdateFeedV1) { f.Channel = UpdateChannelBeta }},
		{"an alpha tag in a stable feed", windows, func(f *UpdateFeedV1) { f.Channel = UpdateChannelStable }},
		{"a nightly tag", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.2.0-nightly.20261220") }},
		{"a tag without v", windows, func(f *UpdateFeedV1) { f.Releases[0].Tag = "0.1.0-alpha.33" }},
		{"a leading zero", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.1.0-alpha.033") }},
		{"build metadata", windows, func(f *UpdateFeedV1) { retag(f, 0, "v0.1.0-alpha.33+abc") }},
		{"a component tag", windows, func(f *UpdateFeedV1) { f.Releases[0].Tag = "conch-desktop/v0.1.0-alpha.33" }},

		// Versions.
		{"app_version not the tag", windows, func(f *UpdateFeedV1) { f.Releases[0].AppVersion = "0.1.0-alpha.34" }},
		{"app_version with its v", windows, func(f *UpdateFeedV1) { f.Releases[0].AppVersion = "v0.1.0-alpha.33" }},
		{"helper_version not a version", windows, func(f *UpdateFeedV1) { f.Releases[0].HelperVersion = "latest" }},
		{"an empty helper_version", windows, func(f *UpdateFeedV1) { f.Releases[0].HelperVersion = "" }},
		{"debian_version on Windows", windows, func(f *UpdateFeedV1) { f.Releases[0].DebianVersion = "0.1.0~alpha.33" }},
		{"no debian_version on Linux", linux, func(f *UpdateFeedV1) { f.Releases[0].DebianVersion = "" }},
		{"the wrong debian_version", linux, func(f *UpdateFeedV1) { f.Releases[0].DebianVersion = "0.1.0~alpha.32" }},
		{"debian_version with a shell character", linux, func(f *UpdateFeedV1) { f.Releases[0].DebianVersion = "0.1.0~alpha.33;rm" }},

		// The asset name.
		{"an asset with a slash", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "a/Conch-setup.exe" }},
		{"an asset with a backslash", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = `a\Conch-setup.exe` }},
		{"an asset that climbs", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "../Conch-setup.exe" }},
		{"an asset of two dots", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = ".." }},
		{"an asset with two dots inside", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch..exe" }},
		{"an asset that is a URL", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "https://example.com/Conch-setup.exe" }},
		{"an asset with a query", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-setup.exe?x=1" }},
		{"an asset with a percent escape", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch%2Fsetup.exe" }},
		{"a hidden asset", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = ".Conch-setup.exe" }},
		{"an asset with a space", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch setup.exe" }},
		{"a non-ASCII asset", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Cönch-setup.exe" }},
		{"an empty asset", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "" }},
		{"an asset over the cap", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = strings.Repeat("a", UpdateAssetMaxBytes-3) + ".exe" }},
		{"an asset ending in a dot", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-setup.exe." }},
		{"an asset that is only the extension", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "exe" }},
		{"a .deb on Windows", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "conch-desktop_0.1.0.alpha.33_amd64.deb" }},
		{"an .exe on Linux", linux, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-0.1.0-alpha.33-setup.exe" }},
		{"a .dmg on macOS", windows, func(f *UpdateFeedV1) {
			f.Platform = UpdatePlatformMacOSArm64
			f.Releases[0].Asset = "Conch-0.1.0-alpha.33-arm64.dmg"
			f.Releases[1].Asset = "Conch-0.1.0-alpha.32-arm64.zip"
		}},
		{"an .msi on Windows", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-setup.msi" }},
		{"an uppercase extension", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-setup.EXE" }},
		{"an extension hidden before another", windows, func(f *UpdateFeedV1) { f.Releases[0].Asset = "Conch-setup.exe.zip" }},

		// Digests and sizes.
		{"an uppercase sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].SHA256 = strings.ToUpper(f.Releases[0].SHA256) }},
		{"a short sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].SHA256 = f.Releases[0].SHA256[:63] }},
		{"a long sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].SHA256 += "0" }},
		{"a sha256 that is not hex", windows, func(f *UpdateFeedV1) { f.Releases[0].SHA256 = strings.Repeat("g", 64) }},
		{"a prefixed sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].SHA256 = "sha256:" + f.Releases[0].SHA256[:57] }},
		{"no release_evidence_sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].ReleaseEvidenceSHA256 = "" }},
		{"a bad release_evidence_sha256", windows, func(f *UpdateFeedV1) { f.Releases[0].ReleaseEvidenceSHA256 = strings.Repeat("A", 64) }},
		{"a zero size", windows, func(f *UpdateFeedV1) { f.Releases[0].Size = 0 }},
		{"a negative size", windows, func(f *UpdateFeedV1) { f.Releases[0].Size = -1 }},
		{"a size of 2^53", windows, func(f *UpdateFeedV1) { f.Releases[0].Size = UpdateMaxSafeInteger + 1 }},

		// Servers.
		{"no servers", windows, func(f *UpdateFeedV1) { f.Releases[0].Servers = []string{} }},
		{"a nil server list", windows, func(f *UpdateFeedV1) { f.Releases[0].Servers = nil }},
		{"a server listed twice", windows, func(f *UpdateFeedV1) {
			f.Releases[0].Servers = []string{"v0.1.0-alpha.31", "v0.1.0-alpha.31"}
		}},
		{"a server that is not a tag", windows, func(f *UpdateFeedV1) { f.Releases[0].Servers = []string{"alpha.31"} }},
		{"a server URL", windows, func(f *UpdateFeedV1) { f.Releases[0].Servers = []string{"https://example.com"} }},
		{"more than the server cap", windows, func(f *UpdateFeedV1) {
			f.Releases[0].Servers = nil
			for n := range UpdateFeedMaxServers + 1 {
				f.Releases[0].Servers = append(f.Releases[0].Servers, "v0.0."+strconv.Itoa(n))
			}
		}},
	}
	for _, tc := range refused {
		t.Run("refuses/"+tc.name, func(t *testing.T) {
			f := clone(tc.base)
			tc.edit(&f)
			if err := f.Validate(); err == nil {
				t.Fatal("refused feed was accepted")
			}
		})
	}
}

func TestValidUpdateTag(t *testing.T) {
	for _, tc := range []struct {
		channel UpdateChannel
		tag     string
		want    bool
	}{
		{UpdateChannelAlpha, "v0.1.0-alpha.32", true},
		{UpdateChannelAlpha, "v0.1.0-alpha.0", true},
		{UpdateChannelAlpha, "v10.20.30-alpha.400", true},
		{UpdateChannelAlpha, "v0.1.0-alpha", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.01", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.1.2", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.x", false},
		{UpdateChannelAlpha, "v0.1.0-Alpha.1", false},
		{UpdateChannelAlpha, "v0.1.0-alpha-1", false},
		{UpdateChannelAlpha, "v0.1.0-alphas.1", false},
		{UpdateChannelAlpha, "v0.1.0-beta.1", false},
		{UpdateChannelAlpha, "v0.1.0", false},
		{UpdateChannelAlpha, "v01.1.0-alpha.1", false},
		{UpdateChannelAlpha, "0.1.0-alpha.1", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.1+build", false},
		{UpdateChannelAlpha, "v0.1.0-alpha.1\n", false},
		{UpdateChannelAlpha, " v0.1.0-alpha.1", false},
		{UpdateChannelBeta, "v0.1.0-beta.1", true},
		{UpdateChannelBeta, "v0.1.0-rc.2", true},
		{UpdateChannelBeta, "v0.1.0-alpha.1", false},
		{UpdateChannelBeta, "v0.1.0-beta", false},
		{UpdateChannelBeta, "v0.1.0-rc.02", false},
		{UpdateChannelBeta, "v0.1.0", false},
		{UpdateChannelStable, "v1.0.0", true},
		{UpdateChannelStable, "v0.1.0", true},
		{UpdateChannelStable, "v1.0.0-rc.1", false},
		{UpdateChannelStable, "v1.0", false},
		{"nightly", "v0.1.0-nightly.1", false},
		{"nightly", "v0.1.0", false},
		{"", "v0.1.0", false},
	} {
		if got := ValidUpdateTag(tc.channel, tc.tag); got != tc.want {
			t.Errorf("ValidUpdateTag(%q, %q) = %v, want %v", tc.channel, tc.tag, got, tc.want)
		}
	}
}

// ValidUpdateTag narrows the one published tag grammar; it must never accept
// a tag that grammar refuses. The grammar is written three times: Go's
// release evidence, the desktop's update notice and scripts/desktop-version.sh.
// This compiles the desktop's literal and checks the two agree.
func TestUpdateTagGrammarAgreesWithDesktop(t *testing.T) {
	source := string(readRepoFile(t, "desktop/main/update-notice.ts"))
	m := regexp.MustCompile(`(?m)^const TAG = /(.+)/u;$`).FindStringSubmatch(source)
	if m == nil {
		t.Fatal("desktop/main/update-notice.ts no longer declares `const TAG = /…/u;`; update this test with it")
	}
	desktop := regexp.MustCompile(m[1])
	corpus := []string{
		"v0.1.0-alpha.32", "v0.1.0-alpha.0", "v1.0.0", "v0.1.0-beta.1", "v0.1.0-rc.1", "v1.2.3-x.y.z",
		"v0.1.0-alpha", "v0.1.0-alpha.01", "v0.1.0-al-pha.1", "v01.0.0", "v1.0", "1.0.0", "v1.0.0+b",
		"v1.0.0-", "v1.0.0-alpha..1", "", "v", "v1.0.0-alpha.1 ", "conch-desktop/v1.0.0",
	}
	for _, tag := range corpus {
		if got, want := desktop.MatchString(tag), ValidReleaseEvidenceTag(tag); got != want {
			t.Errorf("tag %q: desktop TAG says %v, ValidReleaseEvidenceTag says %v", tag, got, want)
		}
		for _, ch := range Vocabularies["UpdateChannel"] {
			if ValidUpdateTag(UpdateChannel(ch), tag) && !desktop.MatchString(tag) {
				t.Errorf("ValidUpdateTag(%q, %q) accepts a tag the desktop refuses", ch, tag)
			}
		}
	}
}

func readRepoFile(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel))) // #nosec G304 -- fixed repository paths
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestCompareUpdateTags(t *testing.T) {
	// Each is older than the next (SemVer 2.0.0 §11's own example, in tags).
	ordered := []string{
		"v0.1.0-alpha.9", "v0.1.0-alpha.10", "v0.1.0-beta.1", "v0.1.0-rc.1", "v0.1.0",
		"v1.0.0-alpha", "v1.0.0-alpha.1", "v1.0.0-alpha.beta", "v1.0.0-beta", "v1.0.0-beta.2",
		"v1.0.0-beta.11", "v1.0.0-rc.1", "v1.0.0", "v1.0.1", "v1.1.0", "v2.0.0", "v10.0.0",
	}
	for i, a := range ordered {
		for j, b := range ordered {
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if got := CompareUpdateTags(a, b); got != want {
				t.Errorf("CompareUpdateTags(%q, %q) = %d, want %d", a, b, got, want)
			}
		}
	}
	if CompareUpdateTags("not-a-tag", "v0.0.0") != -1 || CompareUpdateTags("v0.0.0", "") != 1 || CompareUpdateTags("x", "y") != 0 {
		t.Error("an invalid tag must sort below every valid one")
	}
}

func TestUpdateFeedPath(t *testing.T) {
	got, err := UpdateFeedPath(UpdateChannelAlpha, UpdatePlatformLinuxX64)
	if err != nil || got != "v1/desktop/alpha/linux-x64.json" {
		t.Fatalf("UpdateFeedPath = %q, %v", got, err)
	}
	for _, tc := range []struct {
		channel  UpdateChannel
		platform UpdatePlatform
	}{
		{"nightly", UpdatePlatformLinuxX64}, {"../alpha", UpdatePlatformLinuxX64},
		{UpdateChannelAlpha, "linux-x64/../../x"}, {UpdateChannelAlpha, ""},
	} {
		if p, err := UpdateFeedPath(tc.channel, tc.platform); err == nil {
			t.Errorf("UpdateFeedPath(%q, %q) = %q, want an error", tc.channel, tc.platform, p)
		}
	}
}

func TestUpdateDebianVersion(t *testing.T) {
	for in, want := range map[string]string{
		"0.1.0-alpha.32": "0.1.0~alpha.32",
		"0.1.0":          "0.1.0",
		"1.0.0-rc.1":     "1.0.0~rc.1",
		"1.0.0-a-b":      "1.0.0~a.b",
	} {
		if got := UpdateDebianVersion(in); got != want {
			t.Errorf("UpdateDebianVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

// Every Windows reserved device name is refused as an asset, in any case,
// bare (with the platform extension appended it has a "." after the name)
// and with a further extension.
func TestValidUpdateAssetWindowsReservedNames(t *testing.T) {
	names := []string{"CON", "PRN", "AUX", "NUL"}
	for n := 0; n <= 9; n++ {
		names = append(names, "COM"+strconv.Itoa(n), "LPT"+strconv.Itoa(n))
	}
	for _, name := range names {
		for _, spelling := range []string{name, strings.ToLower(name), strings.ToUpper(name[:1]) + strings.ToLower(name[1:])} {
			for _, asset := range []string{spelling + ".exe", spelling + ".tar.exe"} {
				if ValidUpdateAsset(UpdatePlatformWindowsX64, asset) {
					t.Errorf("ValidUpdateAsset(windows-x64, %q) = true", asset)
				}
			}
			if ValidUpdateAsset(UpdatePlatformLinuxX64, spelling+".deb") || ValidUpdateAsset(UpdatePlatformMacOSArm64, spelling+".zip") {
				t.Errorf("%s accepted as an asset on another platform", spelling)
			}
		}
	}
	for _, ok := range []string{"CONch.exe", "nullsoft.exe", "COM10.exe", "LPT10.exe", "auxiliary-setup.exe", "my-con.exe"} {
		if !ValidUpdateAsset(UpdatePlatformWindowsX64, ok) {
			t.Errorf("ValidUpdateAsset(windows-x64, %q) = false, want true", ok)
		}
	}
	if ValidUpdateAsset("", "Conch-setup.exe") || ValidUpdateAsset("windows-arm64", "Conch-setup.exe") {
		t.Error("an asset was accepted for an unknown platform")
	}
}
