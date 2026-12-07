package schema

import "fmt"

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
	// An explicit "" means the same as absent: no avatar. A server never
	// sends it (omitempty).
	AvatarSHA256 string `json:"avatar_sha256,omitempty"`
}

// Validate checks the author's avatar_sha256 alone (issue #974): absent or
// "" is no avatar; present, it is a SHA-256 in lowercase hex, and an agent
// author carries none. It adds no rule to the other fields: a blank name or
// a kind this package does not know is not refused here.
func (a ChannelAuthorV1) Validate() error {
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
