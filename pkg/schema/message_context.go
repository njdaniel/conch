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
// authors of the trigger and the messages: no one else's name is sent.
type MessageContextV1 struct {
	// Schema is the document discriminator; always MessageContextSchemaV1.
	Schema  string    `json:"schema"`
	Trigger MessageV2 `json:"trigger"`
	// Messages is the context, ascending by id, without the trigger. Always
	// a JSON array; producers send an empty slice, never null.
	Messages []MessageV2                       `json:"messages"`
	Authors  map[string]MessageContextAuthorV1 `json:"authors"`
}

// MessageContextAuthorV1 is one author of a MessageContextV1: id, current
// name and kind, and nothing more. A bot's prompt labels each message with
// them (design §2.3).
type MessageContextAuthorV1 struct {
	ID   int64         `json:"id"`
	Name string        `json:"name"`
	Kind PrincipalKind `json:"kind"`
}

// Validate reports whether the context is well-formed: a valid trigger; at
// most MaxBotContextMessages valid messages of the trigger's channel, in
// ascending id order, none of them the trigger; and an author entry for
// exactly the authors those messages name, each under its own id.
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
	authors := map[int64]bool{c.Trigger.AuthorID: true}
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
		authors[m.AuthorID] = true
	}
	if len(c.Authors) != len(authors) {
		return errors.New("schema: message context authors must name exactly the authors of its messages")
	}
	for key, a := range c.Authors {
		if !validJSONID(a.ID) || key != strconv.FormatInt(a.ID, 10) {
			return fmt.Errorf("schema: message context author %q is not keyed by its own id", key)
		}
		if !authors[a.ID] {
			return fmt.Errorf("schema: message context author %d wrote none of its messages", a.ID)
		}
		if err := a.Validate(); err != nil {
			return err
		}
	}
	return nil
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
