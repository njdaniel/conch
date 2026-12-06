package schema

import (
	"errors"
	"fmt"
)

// Avatars (issue #974, docs/design/avatars.md). A principal may carry one
// square PNG; the four documents that name a principal to a viewer
// (ServerMemberV1, ChannelMemberV1, ChannelAuthorV1, WhoAmIResponseV1) carry
// its content hash as avatar_sha256, and GET /v1/principals/{id}/avatar
// serves the bytes behind the same visibility rule as the name. Agents have
// none in v1 (avatars.md §7 O7): an agent row carrying avatar_sha256 is
// invalid. Every change is additive (O8): no version bump.

const (
	// MaxAvatarUploadBytes bounds the body of PUT
	// /v1/principals/{id}/avatar. It is independent of the server's upload
	// limit for attachments (avatars.md §7 O5).
	MaxAvatarUploadBytes = 2 << 20
	// MaxAvatarSourceAxis and MaxAvatarSourcePixels bound the declared
	// dimensions of an upload, checked before any pixel is decoded.
	MaxAvatarSourceAxis   = 4096
	MaxAvatarSourcePixels = 12_000_000
	// AvatarSize is the longest side of a stored avatar: the server crops to
	// a square and downscales to at most this, never up (avatars.md §7 O2).
	AvatarSize = 256
	// AvatarMediaType is the only media type a v1 server stores and serves.
	// PrincipalAvatarV1 declares the type on the wire so that another one
	// later is additive.
	AvatarMediaType = "image/png"
)

const (
	// ErrorCodeAvatarInvalid: the upload is not a PNG or JPEG, or is too
	// large to decode (HTTP 400).
	ErrorCodeAvatarInvalid = "avatar_invalid"
	// ErrorCodeAvatarNotFound: the principal has no avatar, or none the
	// caller may see (HTTP 404).
	ErrorCodeAvatarNotFound = "avatar_not_found"
	// ErrorCodeAvatarBusy: every decoder slot is taken; Retry-After is set
	// (HTTP 503).
	ErrorCodeAvatarBusy = "avatar_busy"
	// ErrorCodeAgentsNoAvatar: an agent asked to set an avatar; agents keep
	// their initial in v1 (docs/design/avatars.md §3.2, O7). A 403.
	ErrorCodeAgentsNoAvatar = "agents_no_avatar"
)

// PrincipalAvatarV1 describes a stored avatar: the body of a successful PUT
// /v1/principals/{id}/avatar. SHA256 is the hash of the stored bytes (the
// re-encoded image, not the upload), the value the naming documents carry as
// avatar_sha256 and the cache key a client uses. It is an additive REST body
// with no schema-name field, versioned by its V1 suffix.
type PrincipalAvatarV1 struct {
	PrincipalID int64     `json:"principal_id"`
	SHA256      string    `json:"sha256"`
	MediaType   string    `json:"media_type"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	Size        int64     `json:"size"`
	CreatedAt   Timestamp `json:"created_at"`
}

// Validate reports whether the avatar is well-formed: a positive principal
// id, a lowercase hex SHA-256, a bare type/subtype media type, each side in
// [1, AvatarSize], a positive size and a created_at.
func (a PrincipalAvatarV1) Validate() error {
	switch {
	case a.PrincipalID <= 0:
		return fmt.Errorf("schema: avatar principal_id must be positive, got %d", a.PrincipalID)
	case !ValidSHA256Hex(a.SHA256):
		return errors.New("schema: avatar sha256 must be 64 lowercase hexadecimal characters")
	case ValidateMediaType(a.MediaType) != nil:
		return errors.New("schema: avatar media_type must be a bare type/subtype in lower case")
	case a.Width < 1 || a.Width > AvatarSize:
		return fmt.Errorf("schema: avatar width must be 1 to %d, got %d", AvatarSize, a.Width)
	case a.Height < 1 || a.Height > AvatarSize:
		return fmt.Errorf("schema: avatar height must be 1 to %d, got %d", AvatarSize, a.Height)
	case a.Size <= 0:
		return fmt.Errorf("schema: avatar size must be positive, got %d", a.Size)
	case a.CreatedAt.IsZero():
		return errors.New("schema: avatar created_at is required")
	}
	return nil
}

// validateAvatarRef checks the avatar_sha256 of a document naming a
// principal of the given kind: absent is always fine, and an explicit ""
// decodes to the same value and is read the same way, as no avatar (a
// server never sends it: the field is omitempty); present, it must be a
// lowercase hex SHA-256, and an agent never carries one (avatars.md §7 O7).
// what names the row in the error, e.g. "members[2]".
func validateAvatarRef(what string, kind PrincipalKind, sha string) error {
	if sha == "" {
		return nil
	}
	if kind == PrincipalAgent {
		return fmt.Errorf("schema: %s is an agent and must not carry avatar_sha256", what)
	}
	if !ValidSHA256Hex(sha) {
		return fmt.Errorf("schema: %s avatar_sha256 must be 64 lowercase hexadecimal characters", what)
	}
	return nil
}
