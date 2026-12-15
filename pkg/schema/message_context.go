package schema

import (
	"errors"
	"fmt"
	"strconv"
)

// MessageContextSchemaV1 names the answer of the profiled-bot context route
// (issue #2924, docs/design/server-chatbots.md §2.2(4)):
//
//	GET /v2/channels/{c}/messages/{trigger_id}/context?limit=N&revision=R
const MessageContextSchemaV1 = "conch.message_context.v1"

// MessageContextV1 is what a profiled bot may read to answer one trigger:
// the trigger itself, the context messages the store chose for it (visible
// to both the bot and the trigger's author, within the profile's
// context_messages and context_max_age_seconds), and the name and kind of
// every author among them. It is bot-only; people read history directly.
//
// Authors is keyed by the author's id in decimal and holds exactly the
// authors of the trigger and the messages: no one else's name is sent. An
// author every one of whose messages here (trigger included) carries
// guest_author attribution is projected as a guest (MessageContextAuthorV1):
// a converted guest's current account name is never sent for them.
type MessageContextV1 struct {
	// Schema is the document discriminator; always MessageContextSchemaV1.
	Schema  string    `json:"schema"`
	Trigger MessageV2 `json:"trigger"`
	// Messages is the context, ascending by id, without the trigger. Always
	// a JSON array; producers send an empty slice, never null.
	Messages []MessageV2                       `json:"messages"`
	Authors  map[string]MessageContextAuthorV1 `json:"authors"`
}

// MessageContextAuthorV1 is one author of a MessageContextV1: id, name and
// kind, and nothing more. A bot's prompt labels each message with them
// (design §2.3).
//
// Guest attribution (MessageV2.GuestAuthor, ADR-009 §4.4) outlives the
// visit: after a guest converts, AuthorID resolves to the member's permanent
// account, but every message posted during the visit is still shown as the
// guest's. The entry is therefore one of two projections:
//
//   - Guest-only author: every message by this id in the document (trigger
//     included) carries guest_author. Then Guest is true, Kind is human, and
//     Name is the guest handle on those messages (GuestAttributionV1.Handle,
//     the same on all of them), never the account's current name. A label is
//     per message: the worker reads it from each message's guest_author.
//   - Any other author: Guest is false (omitted) and Name is the principal's
//     current name. If some of this author's messages here carry
//     guest_author and some don't, the current name is already shown by the
//     latter; the worker still labels each guest-attributed message from its
//     own guest_author, never from this entry.
//
// Validate checks both projections against the messages, but cannot know a
// principal's current name, so the server rule (SB3, the context route) is:
// build each entry from the messages first, and look up the principal's
// current name only for an author with at least one message here that
// carries no guest_author.
type MessageContextAuthorV1 struct {
	ID   int64         `json:"id"`
	Name string        `json:"name"`
	Kind PrincipalKind `json:"kind"`
	// Guest is true for a guest-only author, as above; omitted otherwise.
	Guest bool `json:"guest,omitempty"`
}

// Validate reports whether the context is well-formed: a valid trigger; at
// most MaxBotContextMessages valid messages of the trigger's channel, in
// ascending id order, none of them the trigger; and an author entry for
// exactly the authors those messages name, each under its own id, with a
// guest-only author projected as a guest (MessageContextAuthorV1).
func (c MessageContextV1) Validate() error {
	if c.Schema != MessageContextSchemaV1 {
		return fmt.Errorf("schema: message context schema must be %q, got %q", MessageContextSchemaV1, c.Schema)
	}
	if err := c.Trigger.Validate(); err != nil {
		return fmt.Errorf("trigger: %w", err)
	}
	if c.Messages == nil {
		return errors.New("schema: message context messages must be an array")
	}
	if len(c.Messages) > MaxBotContextMessages {
		return fmt.Errorf("schema: message context holds at most %d messages", MaxBotContextMessages)
	}
	authors := map[int64]*contextAuthorSeen{}
	see := func(m MessageV2) error {
		s := authors[m.AuthorID]
		if s == nil {
			s = &contextAuthorSeen{}
			authors[m.AuthorID] = s
		}
		if m.GuestAuthor == nil {
			s.plain = true
			return nil
		}
		if s.handle != "" && s.handle != m.GuestAuthor.Handle {
			return fmt.Errorf("schema: message context author %d posted under two guest handles", m.AuthorID)
		}
		s.handle = m.GuestAuthor.Handle
		return nil
	}
	if err := see(c.Trigger); err != nil {
		return err
	}
	var last int64
	for i, m := range c.Messages {
		if err := m.Validate(); err != nil {
			return fmt.Errorf("messages[%d]: %w", i, err)
		}
		if m.ChannelID != c.Trigger.ChannelID {
			return fmt.Errorf("schema: message context messages[%d] is in another channel than the trigger", i)
		}
		if m.ID == c.Trigger.ID {
			return fmt.Errorf("schema: message context messages[%d] is the trigger", i)
		}
		if m.ID <= last {
			return errors.New("schema: message context messages must be in ascending id order, each once")
		}
		last = m.ID
		if err := see(m); err != nil {
			return err
		}
	}
	if len(c.Authors) != len(authors) {
		return errors.New("schema: message context authors must name exactly the authors of its messages")
	}
	for key, a := range c.Authors {
		if !validJSONID(a.ID) || key != strconv.FormatInt(a.ID, 10) {
			return fmt.Errorf("schema: message context author %q is not keyed by its own id", key)
		}
		s := authors[a.ID]
		if s == nil {
			return fmt.Errorf("schema: message context author %d wrote none of its messages", a.ID)
		}
		if err := a.Validate(); err != nil {
			return err
		}
		guestOnly := !s.plain
		switch {
		case guestOnly && !a.Guest:
			return fmt.Errorf("schema: message context author %d appears only through guest-attributed messages and must be projected as a guest", a.ID)
		case !guestOnly && a.Guest:
			return fmt.Errorf("schema: message context author %d has messages without guest attribution and is not a guest entry", a.ID)
		case guestOnly && (a.Name != s.handle || a.Kind != PrincipalHuman):
			return fmt.Errorf("schema: message context guest author %d must be named by its guest handle, kind human", a.ID)
		}
	}
	return nil
}

// contextAuthorSeen is what MessageContextV1.Validate learns about one
// author from the messages: whether any carries no guest attribution, and
// the guest handle the others carry.
type contextAuthorSeen struct {
	plain  bool
	handle string
}

// Validate reports whether the author entry is well-formed: a positive id, a
// name, and a known kind.
func (a MessageContextAuthorV1) Validate() error {
	if !validJSONID(a.ID) {
		return errors.New("schema: message context author id must be a positive id")
	}
	if a.Name == "" {
		return fmt.Errorf("schema: message context author %d has no name", a.ID)
	}
	switch a.Kind {
	case PrincipalHuman, PrincipalAgent:
		return nil
	default:
		return fmt.Errorf("schema: message context author %d kind %q is not one of human, agent", a.ID, a.Kind)
	}
}
