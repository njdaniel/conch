package schema

import (
	"errors"
	"fmt"
)

// update-manifest.json (design §6.1, issue #2972): release.yml's attest job
// writes it with jq from the exact attested file set, lists it in
// checksums.txt and attests it with the rest (#2973). It is not signed and no
// client reads it. update-prepare and update-sign parse it only after its
// SHA-256 matches checksums.txt, and update-sign derives the signed feeds'
// versions and server lists from it (the derivation invariant, design §3.3).
//
// It is decoded as strictly as the feed (decodeStrictUpdateJSON): jq and Go
// must agree on every byte, and the golden fixture
// testdata/update-manifest-v1.json is the shape both are tested against.

const (
	// UpdateManifestVersion is the version field of a v1 manifest.
	UpdateManifestVersion = 1
	// UpdateManifestMaxBytes caps a manifest.
	UpdateManifestMaxBytes = 64 * 1024
)

// UpdateManifestType is the type field of a manifest.
type UpdateManifestType string

// UpdateManifestTypeManifest is the one value of UpdateManifestType.
const UpdateManifestTypeManifest UpdateManifestType = "conch-update-manifest"

// Valid reports whether t is "conch-update-manifest".
func (t UpdateManifestType) Valid() bool {
	switch t {
	case UpdateManifestTypeManifest:
		return true
	}
	return false
}

// UpdateManifestV1 is one release's desktop update facts, per platform.
type UpdateManifestV1 struct {
	Type    UpdateManifestType `json:"type"`
	Version int                `json:"version"`
	// Tag is the release tag (ValidReleaseEvidenceTag). Which channel it may
	// be signed into is update-sign's check (ValidUpdateTag).
	Tag string `json:"tag"`
	// Platforms has one entry per desktop platform the release built, each
	// platform at most once.
	Platforms []UpdateManifestPlatformV1 `json:"platforms"`
}

// UpdateManifestPlatformV1 is one platform's desktop asset. Its fields mean
// what the same names mean in UpdateFeedReleaseV1.
type UpdateManifestPlatformV1 struct {
	Platform      UpdatePlatform `json:"platform"`
	Asset         string         `json:"asset"`
	SHA256        string         `json:"sha256"`
	Size          int64          `json:"size"`
	AppVersion    string         `json:"app_version"`
	HelperVersion string         `json:"helper_version"`
	// DebianVersion is present on linux-x64 only.
	DebianVersion string `json:"debian_version,omitempty"`
	// Servers is the build's generated out/compat.json server list.
	Servers []string `json:"servers"`
}

// ParseUpdateManifestV1 strictly decodes and validates a manifest. The caller
// checks its SHA-256 against checksums.txt first.
func ParseUpdateManifestV1(data []byte) (UpdateManifestV1, error) {
	var m UpdateManifestV1
	if err := decodeStrictUpdateJSON(data, UpdateManifestMaxBytes, "update manifest", &m); err != nil {
		return UpdateManifestV1{}, err
	}
	if err := m.Validate(); err != nil {
		return UpdateManifestV1{}, err
	}
	return m, nil
}

// Validate checks the manifest's fields on their own and together.
func (m UpdateManifestV1) Validate() error {
	if m.Type != UpdateManifestTypeManifest || m.Version != UpdateManifestVersion {
		return errors.New("update manifest: wrong type or version")
	}
	if !ValidReleaseEvidenceTag(m.Tag) {
		return errors.New("update manifest: tag is not a release tag")
	}
	if len(m.Platforms) == 0 || len(m.Platforms) > len(Vocabularies["UpdatePlatform"]) {
		return errors.New("update manifest: must list from one platform to one of each")
	}
	seen := make(map[UpdatePlatform]bool, len(m.Platforms))
	for i, p := range m.Platforms {
		if !p.Platform.Valid() || seen[p.Platform] {
			return fmt.Errorf("update manifest: platform %d is unknown or listed twice", i)
		}
		seen[p.Platform] = true
		if err := validateUpdateAssetEntry(m.Tag, p.Platform, updateAssetEntry{
			appVersion: p.AppVersion, helperVersion: p.HelperVersion, debianVersion: p.DebianVersion,
			asset: p.Asset, sha256: p.SHA256, size: p.Size, servers: p.Servers,
		}); err != nil {
			return fmt.Errorf("update manifest: %s: %w", p.Platform, err)
		}
	}
	return nil
}
