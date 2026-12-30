package livekit

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// MaxNameBytes is the longest participant name LiveKit lets in, in bytes: its
// limit.max_participant_name_length, which is 256 unless its configuration
// says otherwise. A longer one is refused when the holder connects, with HTTP
// 400 (measured on 1.14.1: 256 bytes admitted, 257 refused; issue #3244).
const MaxNameBytes = 256

// JoinParams describes one join token. The caller supplies the identity: this
// package knows nothing about principals.
type JoinParams struct {
	// Identity becomes the token's "sub" and the participant identity.
	Identity string
	// Room is the one room the token admits its holder to.
	Room string
	// CanPublish allows publishing the microphone source alone, for both
	// channel voice and private calls. Without it the holder can only listen.
	CanPublish bool
	// NoSubscribe withholds receiving from a standard join grant: an agent
	// that may talk in a channel and not listen to it (Permissions V2 B4,
	// issue #3242). False is a person's grant, exactly as it was before the
	// field. A companion says whether it receives in Companion, so the two
	// are not combined.
	NoSubscribe bool
	// Companion, when set, replaces the person's grant (a microphone, and
	// receiving) with a companion's or a viewer's (issue #933). Nil uses
	// the person's standard join grant.
	// CanPublish must be left false when Companion is set: the two are not
	// combined, and a caller that sets both gets an error rather than a
	// guess about which was meant.
	Companion *CompanionJoin
	// Metadata is set by conchd for channel voice connections.
	Metadata string
	// Name, when set, becomes the token's "name": the participant name
	// LiveKit shows the room API and every other participant. It may be at
	// most MaxNameBytes long. Attributes, when set, become its "attributes".
	// Both mark an agent's connection (Permissions V2 B4,
	// docs/design/permissions-v2/03-design.md §5.2; issue #3244) and are
	// unset for a person.
	//
	// Every join token, whatever it sets, forbids its holder to change its own
	// name, metadata and attributes (canUpdateOwnMetadata false; measured in
	// issue #3239).
	Name       string
	Attributes map[string]string
	// Lifetime sets "exp". LiveKit checks a token only when a connection
	// starts, and it allows 60 seconds of leeway (measured on 1.13.7: accepted
	// 55 s past exp, refused at 65 s), so a token can start a connection for
	// Lifetime plus about a minute.
	Lifetime time.Duration
	// BackdateNotBefore moves "nbf" into the past. LiveKit's 60 seconds of
	// leeway applies to "nbf" too, so this is only needed for a clock more
	// than a minute behind ours; zero is the normal value.
	BackdateNotBefore time.Duration
}

// CompanionJoin is the grant of a participant that is not a person's own
// connection: the screen companion, which publishes a screen and nothing else,
// or the viewer, which publishes nothing. Neither is ever granted a
// microphone, share audio or data, whatever the caller sets: there is no field
// for them.
type CompanionJoin struct {
	// CanSubscribe is whether the participant may receive the room's tracks.
	CanSubscribe bool
	// PublishScreen lets the participant publish the screen-share source and
	// no other. False is a viewer: canPublish is false and the source list is
	// an empty array.
	PublishScreen bool
}

// joinGrant is LiveKit's "video" grant for a participant. LiveKit treats an
// absent canPublish/canSubscribe/canPublishData as true, so these are never
// omitted: a false must be written out. canUpdateOwnMetadata is written out
// too, and is false on every token: nothing sets it, and conchd does not rely
// on LiveKit's default.
type joinGrant struct {
	RoomJoin             bool     `json:"roomJoin"`
	Room                 string   `json:"room"`
	CanSubscribe         bool     `json:"canSubscribe"`
	CanPublish           bool     `json:"canPublish"`
	CanPublishData       bool     `json:"canPublishData"`
	CanPublishSources    []string `json:"canPublishSources"`
	CanUpdateOwnMetadata bool     `json:"canUpdateOwnMetadata"`
}

// adminGrant is the "video" grant for a room-API call. Each call sets only
// what it needs; everything else stays off. The three participant permissions
// are always written as false: LiveKit treats an absent one as true, and
// although a token without roomJoin cannot join a room (measured on 1.13.7),
// an admin token should not rely on that alone.
type adminGrant struct {
	RoomCreate     bool   `json:"roomCreate,omitempty"`
	RoomList       bool   `json:"roomList,omitempty"`
	RoomAdmin      bool   `json:"roomAdmin,omitempty"`
	Room           string `json:"room,omitempty"`
	CanPublish     bool   `json:"canPublish"`
	CanSubscribe   bool   `json:"canSubscribe"`
	CanPublishData bool   `json:"canPublishData"`
}

type claims struct {
	Issuer  string `json:"iss"`
	Subject string `json:"sub,omitempty"`
	// ID ("jti") is random and set on join tokens only. It makes every
	// issued token distinct: "nbf" and "exp" have one-second resolution, so
	// without it two tokens for one identity and room signed in the same
	// second would be the same string.
	ID        string `json:"jti,omitempty"`
	NotBefore int64  `json:"nbf"`
	Expires   int64  `json:"exp"`
	Video     any    `json:"video"`
	Metadata  string `json:"metadata,omitempty"`
	// Name and Attributes come after every older claim, and are omitted when
	// empty, so a token that sets neither is byte for byte what it was before
	// they existed (pinned by TestJoinTokenWithoutMarks).
	Name       string            `json:"name,omitempty"`
	Attributes map[string]string `json:"attributes,omitempty"`
}

// PresenceOwner is a room-scoped marker for the credential that obtained a
// channel voice grant. LiveKit exposes metadata to participants, so the
// marker is opaque and does not disclose the database credential ID.
func (c *Client) PresenceOwner(room, identity string, credentialID int64) string {
	mac := hmac.New(sha256.New, []byte(c.cfg.APISecret.reveal()))
	mac.Write([]byte("conch.voice.presence-owner\x00" + room + "\x00" + identity + "\x00" + strconv.FormatInt(credentialID, 10)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// JoinToken signs a join token for p with the config's key pair. The token is
// a credential: callers hand it to the client and must not log it.
func (c *Client) JoinToken(p JoinParams) (string, error) {
	if p.Identity == "" || p.Room == "" {
		return "", errors.New("livekit: join token needs an identity and a room")
	}
	if p.Lifetime <= 0 {
		return "", errors.New("livekit: join token lifetime must be positive")
	}
	if p.BackdateNotBefore < 0 {
		return "", errors.New("livekit: join token backdate must not be negative")
	}
	if p.Companion != nil && p.CanPublish {
		return "", errors.New("livekit: a companion join token takes its publish rights from Companion alone")
	}
	if p.Companion != nil && p.NoSubscribe {
		return "", errors.New("livekit: a companion join token says whether it receives in Companion alone")
	}
	if _, empty := p.Attributes[""]; empty {
		return "", errors.New("livekit: join token attributes need non-empty keys")
	}
	if len(p.Name) > MaxNameBytes {
		return "", errors.New("livekit: join token name is longer than LiveKit admits")
	}
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", errors.New("livekit: generate token id")
	}
	grant := joinGrant{
		RoomJoin:          true,
		Room:              p.Room,
		CanSubscribe:      !p.NoSubscribe,
		CanPublish:        p.CanPublish,
		CanPublishData:    false,
		CanPublishSources: []string{"microphone"},
		// CanUpdateOwnMetadata stays false for everybody.
	}
	if co := p.Companion; co != nil {
		grant.CanSubscribe = co.CanSubscribe
		grant.CanPublish = co.PublishScreen
		// Never nil: an empty list is written as [], and a viewer's
		// canPublish false is what withholds.
		grant.CanPublishSources = []string{}
		if co.PublishScreen {
			grant.CanPublishSources = []string{"screen_share"}
		}
	}
	now := c.now()
	return c.sign(claims{
		Issuer:     c.cfg.APIKey,
		Subject:    p.Identity,
		ID:         base64.RawURLEncoding.EncodeToString(id[:]),
		NotBefore:  now.Add(-p.BackdateNotBefore).Unix(),
		Expires:    now.Add(p.Lifetime).Unix(),
		Video:      grant,
		Metadata:   p.Metadata,
		Name:       p.Name,
		Attributes: p.Attributes,
	})
}

// adminTokenLife is how long a room-API token lives. A fresh one is signed
// per call, so this only has to outlast the call.
const adminTokenLife = time.Minute

// adminToken signs a one-minute token carrying only grant.
func (c *Client) adminToken(grant adminGrant) (string, error) {
	now := c.now()
	return c.sign(claims{
		Issuer:    c.cfg.APIKey,
		NotBefore: now.Add(-adminBackdate).Unix(),
		Expires:   now.Add(adminTokenLife).Unix(),
		Video:     grant,
	})
}

// adminBackdate tolerates a LiveKit clock behind ours, on top of the 60
// seconds of leeway LiveKit already allows.
const adminBackdate = 30 * time.Second

var jwtHeader = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

func (c *Client) sign(cl claims) (string, error) {
	body, err := json.Marshal(cl)
	if err != nil {
		return "", errors.New("livekit: encode token claims")
	}
	signing := jwtHeader + "." + base64.RawURLEncoding.EncodeToString(body)
	mac := hmac.New(sha256.New, []byte(c.cfg.APISecret.reveal()))
	mac.Write([]byte(signing))
	return signing + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
