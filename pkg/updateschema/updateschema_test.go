package updateschema

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// This package exists so the offline signer links no network package (issue
// #3032). Its golden and behaviour tests live in pkg/schema, beside the
// fixtures, and run through pkg/schema's re-exports.

// TestNoNetworkImports fails if this package's whole import graph, as go list
// -deps gives it, holds net, net/http or crypto/tls, or any conch package.
func TestNoNetworkImports(t *testing.T) {
	data, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	deps := strings.Fields(string(data))
	if len(deps) == 0 || deps[len(deps)-1] != "github.com/njdaniel/conch/pkg/updateschema" {
		t.Fatalf("unexpected go list output %q", deps)
	}
	for _, dep := range deps {
		switch {
		case dep == "net", dep == "net/http", dep == "crypto/tls":
			t.Errorf("pkg/updateschema links %s", dep)
		case strings.HasPrefix(dep, "github.com/njdaniel/conch/") && dep != "github.com/njdaniel/conch/pkg/updateschema":
			t.Errorf("pkg/updateschema imports %s; it must stand alone", dep)
		}
	}
}

// updatePlatforms bounds a manifest's platform count, so it must hold every
// platform exactly once.
func TestUpdatePlatforms(t *testing.T) {
	seen := map[UpdatePlatform]bool{}
	for _, p := range updatePlatforms {
		if !p.Valid() || seen[p] {
			t.Errorf("updatePlatforms holds %q, which is unknown or listed twice", p)
		}
		seen[p] = true
	}
	for p := range updateAssetExtension {
		if !slices.Contains(updatePlatforms, p) {
			t.Errorf("platform %q has an asset extension and is not in updatePlatforms", p)
		}
	}
	if len(updatePlatforms) != len(updateAssetExtension) {
		t.Errorf("%d platforms, %d asset extensions", len(updatePlatforms), len(updateAssetExtension))
	}
}
