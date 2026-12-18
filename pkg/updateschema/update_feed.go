package updateschema

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// The signed desktop update feed (ADR-022 Decision 3, docs/design/
// desktop-updates.md §3.2, issue #2972). One feed per component, channel and
// platform, served at UpdateFeedPath, with its signature list
// (UpdateFeedSignaturesV1, update_signature.go) beside it. Clients verify the
// signature over the exact served bytes first, then parse them with
// ParseUpdateFeedV1. Nothing in the feed is trusted until both succeed.
//
// Unlike the rest of pkg/schema, the feed is decoded strictly: an unknown
// field is refused, not ignored (decodeStrictUpdateJSON). A field added later
// is a new version of the feed, served under a new path prefix beside v1
// (design §3.9).

const (
	// UpdateFeedVersion is the version field of every v1 feed.
	UpdateFeedVersion = 1
	// UpdateFeedMaxBytes caps a served feed. The app's fetch stops at the
	// same size (design §3.4 step 1).
	UpdateFeedMaxBytes = 64 * 1024
	// UpdateFeedMaxReleases caps the releases a feed lists, newest first
	// (design §3.2).
	UpdateFeedMaxReleases = 8
	// UpdateFeedMaxServers caps one release's server list (out/compat.json).
	UpdateFeedMaxServers = 64
	// UpdateAssetMaxBytes caps an asset's file name.
	UpdateAssetMaxBytes = 200
)

// UpdateFeedType is the type field of a feed: a feed says what it is, so a
// signature list, a manifest or another signed file is never read as one.
type UpdateFeedType string

// UpdateFeedTypeFeed is the one value of UpdateFeedType.
const UpdateFeedTypeFeed UpdateFeedType = "conch-update-feed"

// Valid reports whether t is "conch-update-feed".
func (t UpdateFeedType) Valid() bool {
	switch t {
	case UpdateFeedTypeFeed:
		return true
	}
	return false
}

// UpdateComponent is what a feed updates. Only the desktop app has a feed;
// the voice helper ships inside it and is never updated on its own (ADR-022
// Decision 7).
type UpdateComponent string

// UpdateComponentDesktop is the Electron desktop app, conch-desktop.
const UpdateComponentDesktop UpdateComponent = "conch-desktop"

// Valid reports whether c is a known component.
func (c UpdateComponent) Valid() bool {
	switch c {
	case UpdateComponentDesktop:
		return true
	}
	return false
}

// UpdateChannel is a release channel (release-engineering decision 24;
// design §3.7). Through phase 3 only alpha has a feed. Nightly never has one,
// so it is not a value here.
type UpdateChannel string

const (
	UpdateChannelAlpha  UpdateChannel = "alpha"
	UpdateChannelBeta   UpdateChannel = "beta"
	UpdateChannelStable UpdateChannel = "stable"
)

// Valid reports whether c is a known channel.
func (c UpdateChannel) Valid() bool {
	switch c {
	case UpdateChannelAlpha, UpdateChannelBeta, UpdateChannelStable:
		return true
	}
	return false
}

// UpdatePlatform is the operating system and architecture a feed's assets
// install on (design §1.1, §3.2).
type UpdatePlatform string

const (
	UpdatePlatformLinuxX64   UpdatePlatform = "linux-x64"
	UpdatePlatformWindowsX64 UpdatePlatform = "windows-x64"
	UpdatePlatformMacOSArm64 UpdatePlatform = "macos-arm64"
)

// Valid reports whether p is a known platform.
func (p UpdatePlatform) Valid() bool {
	switch p {
	case UpdatePlatformLinuxX64, UpdatePlatformWindowsX64, UpdatePlatformMacOSArm64:
		return true
	}
	return false
}

// updatePlatforms is every UpdatePlatform, in the order its constants are
// declared. A manifest lists each at most once, so this bounds its length.
var updatePlatforms = []UpdatePlatform{UpdatePlatformLinuxX64, UpdatePlatformWindowsX64, UpdatePlatformMacOSArm64}

// UpdateFeedV1 is one signed feed: the newest releases of one component on
// one channel and platform. Every field is inside the signed bytes, so a feed
// for another channel, platform or component cannot be passed off as this
// one (design §3.5).
type UpdateFeedV1 struct {
	Type      UpdateFeedType  `json:"type"`
	Version   int             `json:"version"`
	Component UpdateComponent `json:"component"`
	Channel   UpdateChannel   `json:"channel"`
	Platform  UpdatePlatform  `json:"platform"`
	// IssuedAt is when update-sign signed the feed: RFC 3339, UTC, whole
	// seconds ("2026-12-20T10:00:00Z"). It is the feed's monotonic counter;
	// a client refuses one below what it has accepted (design §3.4).
	IssuedAt string `json:"issued_at"`
	// ExpiresAt is after IssuedAt, in the same form. The 45-day maximum
	// lifetime and the 5-minute future skew are the client's policy (#2902),
	// not checked here.
	ExpiresAt string `json:"expires_at"`
	// Releases is newest first, at most UpdateFeedMaxReleases, and may be
	// empty (a feed that offers nothing, as the key ceremony's proof does).
	Releases []UpdateFeedReleaseV1 `json:"releases"`
}

// UpdateFeedReleaseV1 is one release a feed offers.
type UpdateFeedReleaseV1 struct {
	// Tag is the release tag, in the feed channel's grammar (ValidUpdateTag).
	Tag string `json:"tag"`
	// AppVersion is Tag without its "v": the version the app reports and the
	// installer embeds (design §3.4 step 7).
	AppVersion string `json:"app_version"`
	// HelperVersion is the bundled voice helper's version, the same grammar.
	HelperVersion string `json:"helper_version"`
	// DebianVersion is the .deb's version, present on linux-x64 only and
	// absent elsewhere: AppVersion with its first "-" as "~"
	// (scripts/desktop-version.sh).
	DebianVersion string `json:"debian_version,omitempty"`
	// Asset is the release asset's file name only, never a path or URL. The
	// app downloads https://github.com/njdaniel/conch/releases/download/<tag>/<asset>.
	Asset string `json:"asset"`
	// SHA256 is the asset's digest, 64 lowercase hex digits.
	SHA256 string `json:"sha256"`
	// Size is the asset's size in bytes, from 1 to UpdateMaxSafeInteger.
	Size int64 `json:"size"`
	// Servers is the build's generated out/compat.json list: the server
	// release tags it signs in to (design §3.6).
	Servers []string `json:"servers"`
	// ReleaseEvidenceSHA256 is the SHA-256 of the release's
	// release-evidence.json, 64 lowercase hex digits.
	ReleaseEvidenceSHA256 string `json:"release_evidence_sha256"`
}

var (
	updateSHA256   = regexp.MustCompile(`^[a-f0-9]{64}$`)
	updateAsset    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	updateTagCore  = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)`)
	updateAlphaPre = regexp.MustCompile(`^-alpha\.(0|[1-9][0-9]*)$`)
	updateBetaPre  = regexp.MustCompile(`^-(beta|rc)\.(0|[1-9][0-9]*)$`)
)

// ValidUpdateTag reports whether tag is a release tag that may be offered on
// channel (design §3.7): a published release tag (ValidReleaseEvidenceTag,
// the grammar of desktop/main/update-notice.ts and scripts/desktop-version.sh)
// whose pre-release part is exactly alpha.N on alpha, beta.N or rc.N on beta,
// and absent on stable. Any other channel has no tags.
func ValidUpdateTag(channel UpdateChannel, tag string) bool {
	if !ValidReleaseEvidenceTag(tag) {
		return false
	}
	pre := tag[len(updateTagCore.FindString(tag)):]
	switch channel {
	case UpdateChannelAlpha:
		return updateAlphaPre.MatchString(pre)
	case UpdateChannelBeta:
		return updateBetaPre.MatchString(pre)
	case UpdateChannelStable:
		return pre == ""
	}
	return false
}

// UpdateFeedPath is where a feed is served, relative to the compiled-in update
// base: v1/desktop/<channel>/<platform>.json (design §3.2). Its signature list
// is the same path with ".sigs" appended.
func UpdateFeedPath(channel UpdateChannel, platform UpdatePlatform) (string, error) {
	if !channel.Valid() || !platform.Valid() {
		return "", errors.New("unknown update channel or platform")
	}
	return "v1/desktop/" + string(channel) + "/" + string(platform) + ".json", nil
}

// VerifyAndParseUpdateFeedV1 is how a client reads a feed: it verifies the
// exact bytes against the signature list and the trusted keys
// (VerifyUpdateFeed), then parses them strictly (ParseUpdateFeedV1), then
// refuses a feed for another component, channel or platform than the one
// requested. Without the last step a validly signed beta feed, or a Windows
// one, served at the alpha Linux path would be read as if it belonged there
// (design §3.5). Clients use this, or its TypeScript mirror (#2902).
func VerifyAndParseUpdateFeedV1(feedBytes, sigsBytes []byte, keys map[string]ed25519.PublicKey, channel UpdateChannel, platform UpdatePlatform) (UpdateFeedV1, error) {
	if !channel.Valid() || !platform.Valid() {
		return UpdateFeedV1{}, errors.New("update feed: unknown requested channel or platform")
	}
	if err := VerifyUpdateFeed(feedBytes, sigsBytes, keys); err != nil {
		return UpdateFeedV1{}, err
	}
	feed, err := ParseUpdateFeedV1(feedBytes)
	if err != nil {
		return UpdateFeedV1{}, err
	}
	if feed.Component != UpdateComponentDesktop || feed.Channel != channel || feed.Platform != platform {
		return UpdateFeedV1{}, fmt.Errorf("update feed: signed for %s %s %s, not the requested %s %s %s",
			feed.Component, feed.Channel, feed.Platform, UpdateComponentDesktop, channel, platform)
	}
	return feed, nil
}

// ParseUpdateFeedV1 strictly decodes and validates a feed's exact bytes. A
// client calls it only through VerifyAndParseUpdateFeedV1; update-sign calls
// it on the exact bytes it is about to sign.
func ParseUpdateFeedV1(data []byte) (UpdateFeedV1, error) {
	var feed UpdateFeedV1
	if err := decodeStrictUpdateJSON(data, UpdateFeedMaxBytes, "update feed", &feed); err != nil {
		return UpdateFeedV1{}, err
	}
	if err := feed.Validate(); err != nil {
		return UpdateFeedV1{}, err
	}
	return feed, nil
}

// Validate checks every rule a feed's fields must meet on their own and
// together. Policy that depends on the reader (the app's channel and platform,
// its clock, the stored issued_at, the 45-day maximum lifetime) is the
// client's (#2902).
func (f UpdateFeedV1) Validate() error {
	if f.Type != UpdateFeedTypeFeed || f.Version != UpdateFeedVersion {
		return errors.New("update feed: wrong type or version")
	}
	if !f.Component.Valid() || !f.Channel.Valid() || !f.Platform.Valid() {
		return errors.New("update feed: unknown component, channel or platform")
	}
	issued, ok := parseUpdateTime(f.IssuedAt)
	if !ok {
		return errors.New("update feed: issued_at is not an RFC 3339 UTC time in whole seconds")
	}
	expires, ok := parseUpdateTime(f.ExpiresAt)
	if !ok {
		return errors.New("update feed: expires_at is not an RFC 3339 UTC time in whole seconds")
	}
	if !expires.After(issued) {
		return errors.New("update feed: expires_at is not after issued_at")
	}
	if f.Releases == nil {
		return errors.New("update feed: releases is missing")
	}
	if len(f.Releases) > UpdateFeedMaxReleases {
		return fmt.Errorf("update feed: more than %d releases", UpdateFeedMaxReleases)
	}
	for i, r := range f.Releases {
		if err := r.validate(f.Channel, f.Platform); err != nil {
			return fmt.Errorf("update feed: release %d: %w", i, err)
		}
		if i > 0 && CompareUpdateTags(f.Releases[i-1].Tag, r.Tag) <= 0 {
			return fmt.Errorf("update feed: release %d is not older than the one before it (releases are strictly newest first)", i)
		}
	}
	return nil
}

func (r UpdateFeedReleaseV1) validate(channel UpdateChannel, platform UpdatePlatform) error {
	if !ValidUpdateTag(channel, r.Tag) {
		return fmt.Errorf("tag %q is not a %s release tag", r.Tag, channel)
	}
	return validateUpdateAssetEntry(r.Tag, platform, updateAssetEntry{
		appVersion: r.AppVersion, helperVersion: r.HelperVersion, debianVersion: r.DebianVersion,
		asset: r.Asset, sha256: r.SHA256, size: r.Size, servers: r.Servers,
		releaseEvidenceSHA256: r.ReleaseEvidenceSHA256, hasReleaseEvidence: true,
	})
}

// updateAssetEntry is the part a feed release and a manifest platform share.
type updateAssetEntry struct {
	appVersion, helperVersion, debianVersion string
	asset, sha256                            string
	size                                     int64
	servers                                  []string
	releaseEvidenceSHA256                    string
	hasReleaseEvidence                       bool
}

func validateUpdateAssetEntry(tag string, platform UpdatePlatform, e updateAssetEntry) error {
	if e.appVersion != strings.TrimPrefix(tag, "v") {
		return errors.New("app_version is not the tag without its v")
	}
	if !ValidReleaseEvidenceTag("v" + e.helperVersion) {
		return errors.New("helper_version is not a release version")
	}
	if platform == UpdatePlatformLinuxX64 {
		if e.debianVersion != UpdateDebianVersion(e.appVersion) {
			return errors.New("debian_version is not the Debian form of app_version")
		}
	} else if e.debianVersion != "" {
		return errors.New("debian_version is only for linux-x64")
	}
	if !ValidUpdateAsset(platform, e.asset) {
		return errors.New("asset is not a plain file name with the platform's extension")
	}
	if !updateSHA256.MatchString(e.sha256) {
		return errors.New("sha256 is not 64 lowercase hex digits")
	}
	if e.size < 1 || e.size > UpdateMaxSafeInteger {
		return errors.New("size is not from 1 to 2^53-1")
	}
	if e.hasReleaseEvidence && !updateSHA256.MatchString(e.releaseEvidenceSHA256) {
		return errors.New("release_evidence_sha256 is not 64 lowercase hex digits")
	}
	if len(e.servers) == 0 || len(e.servers) > UpdateFeedMaxServers {
		return fmt.Errorf("servers must list from 1 to %d tags", UpdateFeedMaxServers)
	}
	seen := make(map[string]bool, len(e.servers))
	for _, s := range e.servers {
		if !ValidReleaseEvidenceTag(s) || seen[s] {
			return fmt.Errorf("server %q is not a release tag, or is listed twice", s)
		}
		seen[s] = true
	}
	return nil
}

// updateAssetExtension is the one file extension each platform's update
// asset has: the per-user NSIS installer on Windows and the .deb on Linux
// (design §1.1), and on macOS the zip that design §6.3 puts beside the DMG
// for the updater.
var updateAssetExtension = map[UpdatePlatform]string{
	UpdatePlatformWindowsX64: ".exe",
	UpdatePlatformLinuxX64:   ".deb",
	UpdatePlatformMacOSArm64: ".zip",
}

// updateWindowsReserved matches a Windows reserved device name as a file's
// base name (the part before its first "."), in any letter case: CON, PRN,
// AUX, NUL, COM0 to COM9 and LPT0 to LPT9 (Microsoft's naming rules list the
// 0 forms too). Windows opens the device, not a file, for CON, CON.exe and
// con.tar.gz alike.
var updateWindowsReserved = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)

// ValidUpdateAsset reports whether name is a release asset's file name for
// platform: a letter or digit, then letters, digits, ".", "_" and "-", at
// most UpdateAssetMaxBytes long, with no "..", not ending in ".", not a
// Windows reserved device name, and ending in the platform's extension
// (.exe on windows-x64, .deb on linux-x64, .zip on macos-arm64). It can never
// be a path or a URL.
func ValidUpdateAsset(platform UpdatePlatform, name string) bool {
	ext, ok := updateAssetExtension[platform]
	return ok && len(name) <= UpdateAssetMaxBytes && updateAsset.MatchString(name) &&
		!strings.Contains(name, "..") && !strings.HasSuffix(name, ".") &&
		!updateWindowsReserved.MatchString(name) &&
		len(name) > len(ext) && strings.HasSuffix(name, ext)
}

// UpdateDebianVersion is the Debian spelling of an app version, as
// scripts/desktop-version.sh writes it: the first "-" becomes "~", so a
// pre-release sorts before its release under dpkg, and any later "-" becomes
// ".". (The tag grammar allows no later "-"; the rule is kept whole.)
func UpdateDebianVersion(appVersion string) string {
	base, pre, ok := strings.Cut(appVersion, "-")
	if !ok {
		return appVersion
	}
	return base + "~" + strings.ReplaceAll(pre, "-", ".")
}

// CompareUpdateTags orders two release tags by SemVer 2.0.0 precedence: -1 if
// a is older than b, 0 if equal, 1 if newer. Both must be valid release tags
// (ValidReleaseEvidenceTag); an invalid one sorts below every valid one.
func CompareUpdateTags(a, b string) int {
	va, vb := ValidReleaseEvidenceTag(a), ValidReleaseEvidenceTag(b)
	switch {
	case !va && !vb:
		return 0
	case !va:
		return -1
	case !vb:
		return 1
	}
	coreA, preA, hasA := strings.Cut(strings.TrimPrefix(a, "v"), "-")
	coreB, preB, hasB := strings.Cut(strings.TrimPrefix(b, "v"), "-")
	partsA, partsB := strings.Split(coreA, "."), strings.Split(coreB, ".")
	for i := range 3 {
		if c := compareNumeric(partsA[i], partsB[i]); c != 0 {
			return c
		}
	}
	switch {
	case !hasA && !hasB:
		return 0
	case !hasA:
		return 1 // a release is newer than its pre-releases
	case !hasB:
		return -1
	}
	idsA, idsB := strings.Split(preA, "."), strings.Split(preB, ".")
	for i := 0; i < len(idsA) && i < len(idsB); i++ {
		x, y := idsA[i], idsB[i]
		nx, ny := isNumericIdent(x), isNumericIdent(y)
		var c int
		switch {
		case nx && ny:
			c = compareNumeric(x, y)
		case nx:
			c = -1 // numeric identifiers sort below alphanumeric ones
		case ny:
			c = 1
		default:
			c = strings.Compare(x, y)
		}
		if c != 0 {
			return c
		}
	}
	switch {
	case len(idsA) < len(idsB):
		return -1
	case len(idsA) > len(idsB):
		return 1
	}
	return 0
}

func isNumericIdent(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// compareNumeric compares two decimal digit strings without leading zeros,
// of any length.
func compareNumeric(a, b string) int {
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

// parseUpdateTime reads an RFC 3339 time in UTC, in whole seconds, written
// exactly as Go writes it ("2026-12-20T10:00:00Z"): one spelling per instant,
// so equal times are equal bytes.
func parseUpdateTime(value string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil || t.UTC().Format(time.RFC3339) != value {
		return time.Time{}, false
	}
	return t, true
}
