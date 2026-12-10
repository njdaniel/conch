package schema

import "time"

// MessageV0 is the v0 wire representation of a persisted message. V0 carries
// only its rendered body; typed payloads are introduced by a later version.
type MessageV0 struct {
	ID        int64     `json:"id"`
	ChannelID int64     `json:"channel_id"`
	AuthorID  int64     `json:"author_id"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// PostMessageRequest is the request body for posting a v0 message.
type PostMessageRequest struct {
	AuthorID int64  `json:"author_id"`
	Body     string `json:"body"`
}

// PostMessageResponse is the response body after a message is persisted.
type PostMessageResponse struct {
	Message MessageV0 `json:"message"`
}

// ListMessagesResponse is one forward page of messages. NextAfter is the
// message ID to pass as the next request's after parameter; zero means there
// is no known subsequent page.
type ListMessagesResponse struct {
	Messages  []MessageV0 `json:"messages"`
	NextAfter int64       `json:"next_after,omitempty"`
}

// Error is the structured error body returned by REST endpoints, and the body
// of an MCP tool error.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// RetryAfterSeconds is how long to wait before the same call can succeed,
	// in whole seconds. It is set only on an error that waiting cures (today
	// ErrorCodeRateLimited) and omitted otherwise. Over REST it equals the
	// Retry-After header; an MCP tool error has no headers, so this is where
	// an agent reads the delay (issue #228).
	RetryAfterSeconds int `json:"retry_after_seconds,omitempty"`
	// Permission names the permission a refusal was decided on (ADR-014,
	// docs/design/admin-roles.md §7.4): set on 403 permission_denied, and
	// on the older codes that answer the same question (forbidden for a
	// member on an operator route, voice_not_allowed, invite_not_allowed).
	// Omitted on every other error. A client chooses its words from it,
	// not from Message, and shows a value it does not know by its name.
	// An MCP tool error carries it only when a permission_denied passes
	// through from a route the admin door dispatched (issue #1326,
	// docs/design/ai-administrators.md §3.6), since an AI administrator
	// can hold one; an agent's own refusals never carry it.
	Permission Permission `json:"permission,omitempty"`
	// CurrentRevision is the last accepted revision of the caller's voice
	// connection. It is set only on a voice_presence_state_stale error.
	CurrentRevision int64 `json:"current_revision,omitempty"`
}
