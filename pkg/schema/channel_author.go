package schema

import (
	"errors"
	"fmt"
	"strings"
)

// A channel's authors (issue #978, docs/design/community-model.md §13.5): a
// message's author stays named in the history of the channel it was posted
// in, for everyone who can read the message, whatever the member directory
// shows. Clients name authors from the channel's member list; this route
// names the ones who have left it, or whom the reader may not otherwise
// know. These are additive REST bodies with no schema-name field, versioned
// by the V1 type suffix.

// MaxChannelAuthorIDs is the most ids one GET
// /v1/channels/{channel}/authors?ids= may ask about.
const MaxChannelAuthorIDs = 100

// ChannelAuthorV1 is one author of GET /v1/channels/{channel}/authors: the
// principal's current name and kind, and nothing more: no role, no join
// date, no channels, no voice, and nothing that says whether the principal
// is still on the server. A hidden author's name is its placeholder
// (HiddenPrincipalNamePrefix and its id), as everywhere.
type ChannelAuthorV1 struct {
	PrincipalID int64         `json:"principal_id"`
	Name        string        `json:"name"`
	Kind        PrincipalKind `json:"kind"`
	// AvatarSHA256 is the content hash of the principal's avatar (issue
	// #974, docs/design/avatars.md), the cache key for GET
	// /v1/principals/{id}/avatar?v=<sha256>. Absent when the principal has
	// none, and from a server that predates avatars; a client then shows its
	// initial. Never derived from the name. An agent never carries one, nor
	// does a hidden author.
	AvatarSHA256 string `json:"avatar_sha256,omitempty"`
}

// Validate reports whether the author is well-formed: a positive
// principal_id, a name, a known kind, and an avatar_sha256, when present,
// that is a SHA-256 in lowercase hex on a human (an agent carries none).
func (a ChannelAuthorV1) Validate() error {
	switch {
	case a.PrincipalID <= 0:
		return fmt.Errorf("schema: author principal_id must be positive, got %d", a.PrincipalID)
	case strings.TrimSpace(a.Name) == "":
		return fmt.Errorf("schema: author %d name is required", a.PrincipalID)
	case a.Kind != PrincipalHuman && a.Kind != PrincipalAgent:
		return errors.New("schema: author kind must be one of: " + strings.Join(Vocabularies["PrincipalKind"], ", "))
	}
	return validateAvatarRef(fmt.Sprintf("author %d", a.PrincipalID), a.Kind, a.AvatarSHA256)
}

// ChannelAuthorsResponseV1 is the body of GET
// /v1/channels/{channel}/authors?ids=<id>,<id>…, behind the channel gate of
// the member list (404 to a non-member; an agent needs messages.read). It
// names each asked id that authored at least one message the caller may
// read in that channel; every other id, known or not, existing or not, is
// absent. Authors is ordered by principal_id and is always a JSON array,
// never null: producers send an empty slice.
type ChannelAuthorsResponseV1 struct {
	Authors []ChannelAuthorV1 `json:"authors"`
}
