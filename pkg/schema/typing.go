package schema

import (
	"errors"
	"fmt"
)

// Typing indicators (issue #1829). While someone writes a message, those who
// could read it are told that they are writing, and nobody else is told
// anything.
//
//	POST /v2/channels/{channel}/typing  TypingRequestV1 -> 204
//
// The request names the audience the composer would post with, or the thread,
// exactly as PostMessageRequestV2 does, and is refused exactly as that post
// would be. An accepted signal always answers 204 with no body: the answer
// never says whether anyone was told, or whether the signal was one too many
// and was dropped.
//
// Each reader in the audience whose events socket is open on the channel gets
// one TypingV1. People and agents send and receive alike, and a frame does not
// say which its writer is. Nothing is stored, and neither document carries any
// text, nor how much of it there is.
//
// These are new types; nothing published changes (additive, no version bump).
// TypingV1 is an events document and carries its schema name. The request is
// a REST body, versioned by the V1 type suffix.

// TypingSchemaV1 is the versioned name identifying the v1 typing frame on the
// events socket.
const TypingSchemaV1 = "conch.typing.v1"

// MaxTypingExpiresInMS bounds how long one typing frame may be shown for. The
// server sends a few seconds; the bound keeps a faulty frame from leaving
// someone "typing" on someone's screen.
const MaxTypingExpiresInMS = 60_000

// ErrorCodeTypingRequiresAuth (HTTP 400): a typing signal names nobody but
// its verified sender, so a server with authentication off takes none.
const ErrorCodeTypingRequiresAuth = "typing_requires_auth"

// TypingRequestV1 is the body of POST /v2/channels/{channel}/typing.
type TypingRequestV1 struct {
	// Audience is the audience the composer would post with; absent for a
	// message to the whole channel.
	Audience *Audience `json:"audience,omitempty"`
	// ThreadRootID is the message the composer would reply to. A reply takes
	// its root's audience, so it cannot be combined with Audience.
	ThreadRootID int64 `json:"thread_root_id,omitempty"`
	// Stopped says the sender is no longer writing: the message was sent, the
	// box was emptied or the channel was left. It ends what an earlier signal
	// to the same audience showed.
	Stopped bool `json:"stopped,omitempty"`
}

// Validate reports whether the request is structurally well-formed.
func (r TypingRequestV1) Validate() error {
	if r.ThreadRootID < 0 {
		return fmt.Errorf("schema: thread_root_id must be positive, got %d", r.ThreadRootID)
	}
	if r.Audience == nil {
		return nil
	}
	if r.ThreadRootID != 0 {
		return errors.New("schema: a reply takes its root's audience; thread_root_id and audience cannot be combined")
	}
	return r.Audience.Validate()
}

// TypingV1 tells one reader in the audience that PrincipalID is writing, or
// has stopped. It does not say to whom: a client that received it is in the
// audience.
type TypingV1 struct {
	// Schema is the document discriminator; always TypingSchemaV1.
	Schema    string `json:"schema"`
	ChannelID int64  `json:"channel_id"`
	// PrincipalID is who is writing, never the reader.
	PrincipalID int64 `json:"principal_id"`
	// ThreadRootID is set when the reply is to a thread. A client shows it in
	// that thread's view only.
	ThreadRootID int64 `json:"thread_root_id,omitempty"`
	// ExpiresInMS is how long, from its arrival, the client may show this
	// without another frame. 0 means they stopped. A duration and not
	// a time, so a reader's clock does not matter.
	ExpiresInMS int64 `json:"expires_in_ms"`
}

// Validate reports whether the frame is a well-formed v1 typing frame.
func (t TypingV1) Validate() error {
	switch {
	case t.Schema != TypingSchemaV1:
		return fmt.Errorf("schema: typing schema must be %q, got %q", TypingSchemaV1, t.Schema)
	case t.ChannelID <= 0:
		return fmt.Errorf("schema: typing channel_id must be positive, got %d", t.ChannelID)
	case t.PrincipalID <= 0:
		return fmt.Errorf("schema: typing principal_id must be positive, got %d", t.PrincipalID)
	case t.ThreadRootID < 0:
		return fmt.Errorf("schema: typing thread_root_id must be positive, got %d", t.ThreadRootID)
	case t.ExpiresInMS < 0 || t.ExpiresInMS > MaxTypingExpiresInMS:
		return fmt.Errorf("schema: typing expires_in_ms must be 0 to %d, got %d", MaxTypingExpiresInMS, t.ExpiresInMS)
	}
	return nil
}
