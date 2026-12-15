package schema

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// Version 2 of the pending feed's summary (issue #2016, DRAFT pending
// ADR-017, #2038). A direct message cannot be a NotificationSummaryV1: v1
// requires a positive channel_id and a channel_name, and a DM has neither.
// Bending v1 to carry one (a zero channel id, a conversation id in its
// place) would have an older phone open a channel that does not exist, or
// the wrong one. So v2 names where the message was said with an explicit
// MessageContext, and a v1 client is never sent a DM.
//
// v1 is unchanged and stays served: GET /v1/notifications/pending answers
// ListPendingNotificationsResponseV1 and never holds a DM; GET
// /v2/notifications/pending answers ListPendingNotificationsResponseV2 with
// both. The two share the request, the candidate bound and the More rule of
// v1 (notification.go), but not the cursor: v2's is opaque and moves on every
// examined candidate (see ListPendingNotificationsResponseV2), because DM
// message ids are an id space of their own and no number orders them against
// channel message ids.
//
// This is a new version of a published family and needs Nick's sign-off.
//
// Missed calls (issue #2240, ADR-017 design §4.1). A ring that times out
// leaves the callee a missed-call entry: MissedCallNotificationV1, in the
// optional MissedCalls list of the v2 page. It is an addition, not a new
// version. A missed call is not a message: it has no message id, so it
// cannot be a NotificationSummaryV2 without bending one (a client of v2
// checks message_id and the context kind, a union's tag, strictly, and would
// refuse the whole page). A list of its own, omitted when empty, is a key
// that a client built before it does not declare: Go's decoder ignores it,
// the browser's validators drop it (fromServer), and every summary of the
// page reads as before. Such a client never shows the missed call, which it
// can still find in the conversation's call history.

// NotificationSummarySchemaV2 is the schema name of a v2 feed summary.
const NotificationSummarySchemaV2 = "conch.notification_summary.v2"

// MessageContextKind is where a message was said: a channel, or a direct
// conversation. The vocabulary is closed and is a union's tag.
type MessageContextKind string

const (
	// MessageContextChannel: a channel, named by channel_id and
	// channel_name.
	MessageContextChannel MessageContextKind = "channel"
	// MessageContextDirect: a direct conversation, named by
	// conversation_id.
	MessageContextDirect MessageContextKind = "direct"
)

// Valid reports whether k is a recognized context kind.
func (k MessageContextKind) Valid() bool {
	switch k {
	case MessageContextChannel, MessageContextDirect:
		return true
	default:
		return false
	}
}

// MessageContext says where a message was said, so that a channel id and a
// conversation id are never mistaken for each other:
//
//	{"kind": "channel", "channel_id": 7, "channel_name": "ops"}
//	{"kind": "direct", "conversation_id": 12}
//
// Exactly the fields of its kind are set.
type MessageContext struct {
	Kind           MessageContextKind `json:"kind"`
	ChannelID      int64              `json:"channel_id,omitempty"`
	ChannelName    string             `json:"channel_name,omitempty"`
	ConversationID int64              `json:"conversation_id,omitempty"`
}

// Validate reports whether the context has a known kind and exactly that
// kind's fields.
func (c MessageContext) Validate() error {
	switch c.Kind {
	case MessageContextChannel:
		if c.ChannelID <= 0 {
			return errors.New("schema: message context channel_id must be positive")
		}
		if c.ChannelName == "" {
			return errors.New("schema: message context channel_name must not be empty")
		}
		if c.ConversationID != 0 {
			return errors.New("schema: message context of kind channel must not carry conversation_id")
		}
	case MessageContextDirect:
		if !validDMConversationID(c.ConversationID) {
			return errors.New("schema: message context conversation_id must be a positive safe integer")
		}
		if c.ChannelID != 0 || c.ChannelName != "" {
			return errors.New("schema: message context of kind direct must not carry a channel")
		}
	default:
		return errors.New("schema: message context kind is not one of channel, direct")
	}
	return nil
}

// NotificationSummaryV2 is one message of the v2 pending feed: a
// NotificationSummaryV1 with the channel replaced by Context. Every other
// field means what it means in v1, by v1's rules (the author name's
// predicate, the preview switch, the spoiler rule and the cut).
//
// Kind is NotificationKindDirect exactly when Context is direct, and one of
// v1's three kinds exactly when it is a channel. Under the policy
// "mentions" a DM to the reader notifies, as a whisper does; under "off",
// nothing does.
type NotificationSummaryV2 struct {
	Schema     string           `json:"schema"`
	Context    MessageContext   `json:"context"`
	MessageID  int64            `json:"message_id"`
	PostedAt   Timestamp        `json:"posted_at"`
	Kind       NotificationKind `json:"kind"`
	AuthorID   int64            `json:"author_id"`
	AuthorName string           `json:"author_name,omitempty"`
	Text       string           `json:"text,omitempty"`
}

// Validate reports whether the summary is well-formed: v1's rules, a valid
// context, and a kind that agrees with it.
func (s NotificationSummaryV2) Validate() error {
	if s.Schema != NotificationSummarySchemaV2 {
		return fmt.Errorf("schema: notification summary schema must be %q, got %q", NotificationSummarySchemaV2, s.Schema)
	}
	if err := s.Context.Validate(); err != nil {
		return fmt.Errorf("schema: notification summary: %w", err)
	}
	if s.MessageID <= 0 {
		return errors.New("schema: notification summary message_id must be positive")
	}
	if s.PostedAt.IsZero() {
		return errors.New("schema: notification summary posted_at must be set")
	}
	if !s.Kind.Valid() {
		return fmt.Errorf("schema: notification summary kind %q is not one of message, mention, whisper, direct", s.Kind)
	}
	if (s.Kind == NotificationKindDirect) != (s.Context.Kind == MessageContextDirect) {
		return errors.New("schema: notification summary kind direct must go with, and only with, a direct context")
	}
	if s.AuthorID <= 0 {
		return errors.New("schema: notification summary author_id must be positive")
	}
	if utf8.RuneCountInString(s.Text) > MaxNotificationTextChars {
		return fmt.Errorf("schema: notification summary text must be at most %d characters", MaxNotificationTextChars)
	}
	return nil
}

// ListPendingNotificationsResponseV2 is the answer to GET
// /v2/notifications/pending?after=<cursor>: ListPendingNotificationsResponseV1
// with v2 summaries, by the same rules except the cursor and the two below.
//
// A DM is a candidate only for a credential that a live DM frame would be
// delivered to now (the delivery rule in dm.go's header, design §3.2): the
// credential is a person's own sign-in, and not an act-as credential or an
// agent's; and the person is one of the conversation's pair and enabled. A
// personal block between the pair is deliberately not part of the test: as
// for live frames (#2238), a DM that the person can still read through
// /changes stays a candidate, so a pending summary never vanishes only under
// a block and the feed cannot tell the person they were blocked. v1's guard
// (a human holding a credential) is not enough, because it admits an
// operator-issued act-as
// credential, which ADR-017 Decision 7 bars from every DM route; a feed that
// reused it would hand that credential a conversation id, an author and a
// preview of a DM it may not read. For any credential that fails the test,
// DMs are not candidates: never examined, never counted, never a summary, a
// cursor position or a More, so the feed is exactly what it would be with no
// DMs on the server (and the credential still gets its channel summaries).
// The test is made per candidate at request time, so access that ends stops
// the next page. The server's and the person's own DM switches do not apply:
// they refuse new contact, not reading what was already said to the reader.
//
// The cursor is opaque, a string, not v1's message id: channel message ids
// and DM message ids are separate id spaces (DMMessageV1), so no one number
// orders a channel message against a DM. The client passes Cursor back as
// ?after= and never reads it; an empty ?after= starts from the oldest
// pending summary. Summaries are in the order the server delivers them,
// oldest first by posted_at, and a (context, message_id) pair appears once.
// A cursor the server did not issue, or longer than MaxDMCursorBytes, is
// invalid_request.
//
// Progress. A bounded scan can examine candidates and select none: a long
// run of channel messages the reader muted, or whose notification policy
// refuses them, with a pending DM beyond the bound. So the cursor is the
// position of the last eligible candidate examined for this answer, whether
// or not it became a summary, never behind the last summary and never behind
// ?after=. An empty page therefore carries a cursor whenever the scan
// examined anything past ?after=, and More is true only when a further
// request starts strictly past ?after= (CheckProgress): a client never
// rescans the same rows, and never needs to handle More with an unchanged
// cursor. A page that has summaries always has a cursor, so a client always
// holds its resume position. Only when nothing at all was examined (no
// candidate past ?after=) is the cursor ?after= itself, or empty at the
// start, and then More is false. Like v1's, the cursor is never a function
// of messages the reader may not see.
//
// Missed calls (issue #2240). MissedCalls holds the reader's missed-call
// entries that the same walk reached, omitted when there are none. They take
// part in the cursor and the bound as summaries do: an entry is one examined
// candidate, ordered by its missed_at among the summaries' posted_at (at an
// equal time, after them), and a page holds at most
// MaxPendingNotificationsPage summaries and entries together. So an attempt
// appears once in a walk; a client keeps its (call_id, revision) to drop a
// repeat after a fresh walk.
type ListPendingNotificationsResponseV2 struct {
	Summaries   []NotificationSummaryV2    `json:"summaries"`
	MissedCalls []MissedCallNotificationV1 `json:"missed_calls,omitempty"`
	Cursor      string                     `json:"cursor,omitempty"`
	More        bool                       `json:"more"`
}

// Validate reports whether the page is well-formed: a list, not null, of at
// most MaxPendingNotificationsPage valid summaries, no one twice and none
// earlier than the one before, a cursor of URL-safe characters, present
// whenever there are summaries or there is more.
func (r ListPendingNotificationsResponseV2) Validate() error {
	if r.Summaries == nil {
		return errors.New("schema: pending notifications summaries must be a list, not null")
	}
	if len(r.Summaries)+len(r.MissedCalls) > MaxPendingNotificationsPage {
		return fmt.Errorf("schema: pending notifications summaries and missed calls must be at most %d together", MaxPendingNotificationsPage)
	}
	type key struct {
		kind MessageContextKind
		ctx  int64
		msg  int64
	}
	seen := make(map[key]struct{}, len(r.Summaries))
	for i, s := range r.Summaries {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("schema: pending notifications summaries[%d]: %w", i, err)
		}
		ctx := s.Context.ChannelID
		if s.Context.Kind == MessageContextDirect {
			ctx = s.Context.ConversationID
		}
		k := key{s.Context.Kind, ctx, s.MessageID}
		if _, dup := seen[k]; dup {
			return fmt.Errorf("schema: pending notifications summaries[%d] is listed twice", i)
		}
		seen[k] = struct{}{}
		if i > 0 && s.PostedAt.Time().Before(r.Summaries[i-1].PostedAt.Time()) {
			return fmt.Errorf("schema: pending notifications summaries[%d] is earlier than the one before", i)
		}
	}
	calls := make(map[string]struct{}, len(r.MissedCalls))
	for i, c := range r.MissedCalls {
		if err := c.Validate(); err != nil {
			return fmt.Errorf("schema: pending notifications missed_calls[%d]: %w", i, err)
		}
		if _, dup := calls[c.CallID]; dup {
			return fmt.Errorf("schema: pending notifications missed_calls[%d] is listed twice", i)
		}
		calls[c.CallID] = struct{}{}
		if i > 0 && c.MissedAt.Time().Before(r.MissedCalls[i-1].MissedAt.Time()) {
			return fmt.Errorf("schema: pending notifications missed_calls[%d] is earlier than the one before", i)
		}
	}
	if r.Cursor != "" && !validDMToken(r.Cursor, MaxDMCursorBytes) {
		return fmt.Errorf("schema: pending notifications cursor must be 1 to %d URL-safe characters", MaxDMCursorBytes)
	}
	if len(r.Summaries)+len(r.MissedCalls) > 0 && r.Cursor == "" {
		return errors.New("schema: pending notifications cursor is required when there are summaries or missed calls")
	}
	if r.More && r.Cursor == "" {
		return errors.New("schema: pending notifications cursor is required when more is true")
	}
	return nil
}

// CheckProgress reports whether the page, answering a request whose ?after=
// was after, lets a client make progress: when More is true the cursor must
// differ from after, so asking again cannot rescan the same rows. A client
// treats a violation as a server fault and does not loop on it.
func (r ListPendingNotificationsResponseV2) CheckProgress(after string) error {
	if r.More && r.Cursor == after {
		return errors.New("schema: pending notifications more is true but the cursor did not advance past after")
	}
	return nil
}

// MissedCallNotificationSchemaV1 is the schema name of a missed-call entry.
const MissedCallNotificationSchemaV1 = "conch.missed_call_notification.v1"

// MissedCallPendingSeconds is how long a missed call stays in the callee's
// pending feed after it was missed: a day, the default lifetime of a push
// wake. Past it the call is in the conversation's call history only.
const MissedCallPendingSeconds = 86400

// MissedCallNotificationV1 is one missed call in the pending feed (issue
// #2240): a ring to the reader that was not answered before its deadline
// (PrivateCallStateMissed). It is the callee's alone: the caller, any other
// person and an act-as credential never get one, as the call history shows a
// missed attempt to its callee only. Declined, cancelled, answered and
// revoked attempts leave none.
//
// It names the attempt and the revision at which it was missed, so that a
// client can drop a repeat; the conversation, to open on a tap; and who
// called. It carries nothing else of the call: no endpoint, room, reason or
// deadline. CallerName is the name the conversation gives its peer to the
// reader (DMConversationV1's peer name), omitted when that gives none.
//
//	{"schema": "conch.missed_call_notification.v1", "call_id": "...",
//	 "revision": 2, "conversation_id": 12, "caller_id": 5,
//	 "caller_name": "Grace", "missed_at": "2026-12-14T09:00:40.000Z"}
//
// An entry is in the feed while it was missed less than
// MissedCallPendingSeconds ago and the reader has not marked the
// conversation read since; the cursor keeps one walk from giving it twice.
// The feed's rules for DMs decide who may read it at all: a person's own
// sign-in, under a notification policy other than "off".
type MissedCallNotificationV1 struct {
	Schema         string    `json:"schema"`
	CallID         string    `json:"call_id"`
	Revision       int64     `json:"revision"`
	ConversationID int64     `json:"conversation_id"`
	CallerID       int64     `json:"caller_id"`
	CallerName     string    `json:"caller_name,omitempty"`
	MissedAt       Timestamp `json:"missed_at"`
}

// Validate reports whether the entry is well-formed: its schema, an attempt
// id of the private call's shape, a revision past the ring (a missed attempt
// has made at least one transition), a positive safe conversation id, a
// positive caller and a time.
func (n MissedCallNotificationV1) Validate() error {
	if n.Schema != MissedCallNotificationSchemaV1 {
		return fmt.Errorf("schema: missed call notification schema must be %q, got %q", MissedCallNotificationSchemaV1, n.Schema)
	}
	if !validDMToken(n.CallID, MaxPrivateCallIDBytes) || len(n.CallID) < MinPrivateCallIDBytes {
		return fmt.Errorf("schema: missed call notification call_id must be %d to %d URL-safe characters", MinPrivateCallIDBytes, MaxPrivateCallIDBytes)
	}
	if n.Revision < 2 {
		return errors.New("schema: missed call notification revision must be at least 2: a missed attempt rang first")
	}
	if !validDMConversationID(n.ConversationID) {
		return errors.New("schema: missed call notification conversation_id must be a positive safe integer")
	}
	if n.CallerID <= 0 {
		return errors.New("schema: missed call notification caller_id must be positive")
	}
	if n.MissedAt.IsZero() {
		return errors.New("schema: missed call notification missed_at must be set")
	}
	return nil
}
