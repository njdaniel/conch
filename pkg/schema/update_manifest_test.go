package schema

import (
	"strings"
	"testing"
)

func TestUpdateManifestGolden(t *testing.T) {
	assertGoldenFixture(t, "update-manifest-v1.json", func() any { return new(UpdateManifestV1) })
	if _, err := ParseUpdateManifestV1(readUpdateFixture(t, "update-manifest-v1.json")); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateManifestRefusals(t *testing.T) {
	golden := string(readUpdateFixture(t, "update-manifest-v1.json"))
	for _, tc := range []struct{ name, old, replacement string }{
		// Shape.
		{"unknown top-level key", `"platforms": [`, `"run_id": 1, "platforms": [`},
		{"unknown platform key", `"platform": "windows-x64",`, `"platform": "windows-x64", "signed": false,`},
		{"key in another case", `"tag":`, `"TAG":`},
		{"duplicate key", `"tag": "v0.1.0-alpha.33",`, `"tag": "v0.1.0-alpha.32", "tag": "v0.1.0-alpha.33",`},
		{"null value", `"tag": "v0.1.0-alpha.33"`, `"tag": null`},
		{"string for integer", `"size": 130412345`, `"size": "130412345"`},
		{"integer of 2^53", `"size": 130412345`, `"size": 9007199254740992`},
		{"fractional integer", `"size": 130412345`, `"size": 130412345.5`},
		{"missing key", `"helper_version": "0.1.0-alpha.33",
      "servers"`, `"servers"`},

		// Values.
		{"another type", `"conch-update-manifest"`, `"conch-update-feed"`},
		{"version 2", `"version": 1`, `"version": 2`},
		{"a tag that is not a tag", `"tag": "v0.1.0-alpha.33"`, `"tag": "alpha.33"`},
		{"an unknown platform", `"platform": "windows-x64"`, `"platform": "windows-arm64"`},
		{"a platform twice", `"platform": "windows-x64"`, `"platform": "linux-x64"`},
		{"app_version not the tag", `"app_version": "0.1.0-alpha.33",
      "helper_version": "0.1.0-alpha.33",
      "servers"`, `"app_version": "0.1.0-alpha.32",
      "helper_version": "0.1.0-alpha.33",
      "servers"`},
		{"debian_version on Windows", `"helper_version": "0.1.0-alpha.33",
      "servers"`, `"helper_version": "0.1.0-alpha.33",
      "debian_version": "0.1.0~alpha.33",
      "servers"`},
		{"no debian_version on Linux", `"debian_version": "0.1.0~alpha.33",`, ``},
		{"an asset path", `"asset": "Conch-0.1.0-alpha.33-setup.exe"`, `"asset": "../Conch-0.1.0-alpha.33-setup.exe"`},
		{"a Linux asset that is not a .deb", `"asset": "conch-desktop_0.1.0.alpha.33_amd64.deb"`, `"asset": "conch-desktop_0.1.0.alpha.33_amd64.AppImage"`},
		{"a Windows reserved asset name", `"asset": "Conch-0.1.0-alpha.33-setup.exe"`, `"asset": "NUL.exe"`},
		{"an asset URL", `"asset": "Conch-0.1.0-alpha.33-setup.exe"`, `"asset": "https://example.com/x.exe"`},
		{"an uppercase sha256", `"sha256": "a3a4`, `"sha256": "A3A4`},
		{"a zero size", `"size": 130412345`, `"size": 0`},
		{"no servers", `"servers": [
        "v0.1.0-alpha.31",
        "v0.1.0-alpha.32",
        "v0.1.0-alpha.33"
      ]
    }
  ]`, `"servers": []
    }
  ]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(golden, tc.old, tc.replacement, 1)
			if mutated == golden {
				t.Fatal("fixture mutation did not apply")
			}
			if _, err := ParseUpdateManifestV1([]byte(mutated)); err == nil {
				t.Fatal("refused manifest was accepted")
			}
		})
	}
	for _, tc := range []struct {
		name string
		data string
	}{
		{"empty", ""},
		{"over the size cap", golden + strings.Repeat(" ", UpdateManifestMaxBytes)},
		{"trailing value", golden + "[]"},
		{"no platforms", `{"type":"conch-update-manifest","version":1,"tag":"v0.1.0","platforms":[]}`},
		{"null platforms", `{"type":"conch-update-manifest","version":1,"tag":"v0.1.0","platforms":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseUpdateManifestV1([]byte(tc.data)); err == nil {
				t.Fatal("refused manifest was accepted")
			}
		})
	}
}
