package schema

import (
	"crypto/ed25519"

	"github.com/njdaniel/conch/pkg/updateschema"
)

// The signed desktop update shapes and the release evidence records live in
// pkg/updateschema (issue #3032), whose import graph has no network package,
// so the offline signer scripts/update-sign can use them without linking
// net, net/http or crypto/tls. This file re-exports every exported name there
// under the same name: the types are aliases, so they are the same types,
// encode the same bytes and generate the same TypeScript. Anything that may
// link the network keeps importing pkg/schema; the update tools import
// pkg/updateschema.
//
// A name added to pkg/updateschema is added here too
// (TestUpdateSchemaReexports fails until it is).

// The update feed (pkg/updateschema/update_feed.go).
const (
	UpdateFeedVersion     = updateschema.UpdateFeedVersion
	UpdateFeedMaxBytes    = updateschema.UpdateFeedMaxBytes
	UpdateFeedMaxReleases = updateschema.UpdateFeedMaxReleases
	UpdateFeedMaxServers  = updateschema.UpdateFeedMaxServers
	UpdateAssetMaxBytes   = updateschema.UpdateAssetMaxBytes

	UpdateFeedTypeFeed       = updateschema.UpdateFeedTypeFeed
	UpdateComponentDesktop   = updateschema.UpdateComponentDesktop
	UpdateChannelAlpha       = updateschema.UpdateChannelAlpha
	UpdateChannelBeta        = updateschema.UpdateChannelBeta
	UpdateChannelStable      = updateschema.UpdateChannelStable
	UpdatePlatformLinuxX64   = updateschema.UpdatePlatformLinuxX64
	UpdatePlatformWindowsX64 = updateschema.UpdatePlatformWindowsX64
	UpdatePlatformMacOSArm64 = updateschema.UpdatePlatformMacOSArm64
)

type (
	UpdateFeedType      = updateschema.UpdateFeedType
	UpdateComponent     = updateschema.UpdateComponent
	UpdateChannel       = updateschema.UpdateChannel
	UpdatePlatform      = updateschema.UpdatePlatform
	UpdateFeedV1        = updateschema.UpdateFeedV1
	UpdateFeedReleaseV1 = updateschema.UpdateFeedReleaseV1
)

// ValidUpdateTag is updateschema.ValidUpdateTag.
func ValidUpdateTag(channel UpdateChannel, tag string) bool {
	return updateschema.ValidUpdateTag(channel, tag)
}

// UpdateFeedPath is updateschema.UpdateFeedPath.
func UpdateFeedPath(channel UpdateChannel, platform UpdatePlatform) (string, error) {
	return updateschema.UpdateFeedPath(channel, platform)
}

// VerifyAndParseUpdateFeedV1 is updateschema.VerifyAndParseUpdateFeedV1.
func VerifyAndParseUpdateFeedV1(feedBytes, sigsBytes []byte, keys map[string]ed25519.PublicKey, channel UpdateChannel, platform UpdatePlatform) (UpdateFeedV1, error) {
	return updateschema.VerifyAndParseUpdateFeedV1(feedBytes, sigsBytes, keys, channel, platform)
}

// ParseUpdateFeedV1 is updateschema.ParseUpdateFeedV1.
func ParseUpdateFeedV1(data []byte) (UpdateFeedV1, error) {
	return updateschema.ParseUpdateFeedV1(data)
}

// ValidUpdateAsset is updateschema.ValidUpdateAsset.
func ValidUpdateAsset(platform UpdatePlatform, name string) bool {
	return updateschema.ValidUpdateAsset(platform, name)
}

// UpdateDebianVersion is updateschema.UpdateDebianVersion.
func UpdateDebianVersion(appVersion string) string {
	return updateschema.UpdateDebianVersion(appVersion)
}

// CompareUpdateTags is updateschema.CompareUpdateTags.
func CompareUpdateTags(a, b string) int {
	return updateschema.CompareUpdateTags(a, b)
}

// The feed's signature list (pkg/updateschema/update_signature.go).
const (
	UpdateFeedSigningDomain      = updateschema.UpdateFeedSigningDomain
	UpdateFeedSignaturesVersion  = updateschema.UpdateFeedSignaturesVersion
	UpdateFeedSignaturesMaxBytes = updateschema.UpdateFeedSignaturesMaxBytes
	UpdateFeedMaxSignatures      = updateschema.UpdateFeedMaxSignatures
	UpdateKeyIDBytes             = updateschema.UpdateKeyIDBytes

	UpdateFeedSignaturesTypeList = updateschema.UpdateFeedSignaturesTypeList
)

type (
	UpdateFeedSignaturesType = updateschema.UpdateFeedSignaturesType
	UpdateFeedSignaturesV1   = updateschema.UpdateFeedSignaturesV1
	UpdateFeedSignatureV1    = updateschema.UpdateFeedSignatureV1
)

// UpdateKeyID is updateschema.UpdateKeyID.
func UpdateKeyID(key ed25519.PublicKey) string {
	return updateschema.UpdateKeyID(key)
}

// UpdateFeedSigningMessage is updateschema.UpdateFeedSigningMessage.
func UpdateFeedSigningMessage(feedBytes []byte) []byte {
	return updateschema.UpdateFeedSigningMessage(feedBytes)
}

// SignUpdateFeed is updateschema.SignUpdateFeed.
func SignUpdateFeed(feedBytes []byte, key ed25519.PrivateKey) (UpdateFeedSignatureV1, error) {
	return updateschema.SignUpdateFeed(feedBytes, key)
}

// ParseUpdateFeedSignaturesV1 is updateschema.ParseUpdateFeedSignaturesV1.
func ParseUpdateFeedSignaturesV1(data []byte) (UpdateFeedSignaturesV1, error) {
	return updateschema.ParseUpdateFeedSignaturesV1(data)
}

// VerifyUpdateFeed is updateschema.VerifyUpdateFeed.
func VerifyUpdateFeed(feedBytes, sigsBytes []byte, keys map[string]ed25519.PublicKey) error {
	return updateschema.VerifyUpdateFeed(feedBytes, sigsBytes, keys)
}

// The trusted key list (pkg/updateschema/update_keys.go).
const (
	UpdateKeysVersion  = updateschema.UpdateKeysVersion
	UpdateKeysMaxBytes = updateschema.UpdateKeysMaxBytes
	UpdateKeysMax      = updateschema.UpdateKeysMax
	UpdateKeysTypeList = updateschema.UpdateKeysTypeList
)

type (
	UpdateKeysType = updateschema.UpdateKeysType
	UpdateKeysV1   = updateschema.UpdateKeysV1
	UpdateKeyV1    = updateschema.UpdateKeyV1
)

// ParseUpdateKeysV1 is updateschema.ParseUpdateKeysV1.
func ParseUpdateKeysV1(data []byte) (map[string]ed25519.PublicKey, error) {
	return updateschema.ParseUpdateKeysV1(data)
}

// UpdateKeyHasSmallOrder is updateschema.UpdateKeyHasSmallOrder.
func UpdateKeyHasSmallOrder(key ed25519.PublicKey) bool {
	return updateschema.UpdateKeyHasSmallOrder(key)
}

// The release manifest (pkg/updateschema/update_manifest.go).
const (
	UpdateManifestVersion      = updateschema.UpdateManifestVersion
	UpdateManifestMaxBytes     = updateschema.UpdateManifestMaxBytes
	UpdateManifestTypeManifest = updateschema.UpdateManifestTypeManifest
)

type (
	UpdateManifestType       = updateschema.UpdateManifestType
	UpdateManifestV1         = updateschema.UpdateManifestV1
	UpdateManifestPlatformV1 = updateschema.UpdateManifestPlatformV1
)

// ParseUpdateManifestV1 is updateschema.ParseUpdateManifestV1.
func ParseUpdateManifestV1(data []byte) (UpdateManifestV1, error) {
	return updateschema.ParseUpdateManifestV1(data)
}

// Strict decoding (pkg/updateschema/update_strict.go).
const UpdateMaxSafeInteger = updateschema.UpdateMaxSafeInteger

// The release evidence records (pkg/updateschema/release_evidence.go).
const (
	ReleaseEvidenceMaxBytes = updateschema.ReleaseEvidenceMaxBytes
	ReleaseEvidenceType     = updateschema.ReleaseEvidenceType
	ReleaseEvidenceVersion  = updateschema.ReleaseEvidenceVersion
)

type (
	ReleaseEvidenceV1           = updateschema.ReleaseEvidenceV1
	ReleaseEvidenceBaseV1       = updateschema.ReleaseEvidenceBaseV1
	ReleaseEvidenceCIV1         = updateschema.ReleaseEvidenceCIV1
	ReleaseEvidenceJobV1        = updateschema.ReleaseEvidenceJobV1
	ReleaseEvidenceMatrixV1     = updateschema.ReleaseEvidenceMatrixV1
	ReleaseEvidenceSmokeV1      = updateschema.ReleaseEvidenceSmokeV1
	ReleaseEvidenceMigrationV1  = updateschema.ReleaseEvidenceMigrationV1
	ReleaseEvidenceDeploymentV1 = updateschema.ReleaseEvidenceDeploymentV1
	ReleaseEvidenceInstanceV1   = updateschema.ReleaseEvidenceInstanceV1
	ReleaseEvidenceBaselineV1   = updateschema.ReleaseEvidenceBaselineV1
)

// ValidReleaseEvidenceTag is updateschema.ValidReleaseEvidenceTag.
func ValidReleaseEvidenceTag(tag string) bool {
	return updateschema.ValidReleaseEvidenceTag(tag)
}

// ReleaseEvidenceGateNames is updateschema.ReleaseEvidenceGateNames.
func ReleaseEvidenceGateNames() []string {
	return updateschema.ReleaseEvidenceGateNames()
}

// ParseReleaseEvidenceV1 is updateschema.ParseReleaseEvidenceV1.
func ParseReleaseEvidenceV1(data []byte) (ReleaseEvidenceV1, error) {
	return updateschema.ParseReleaseEvidenceV1(data)
}
