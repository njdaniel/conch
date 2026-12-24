package schema

import (
	"errors"
	"fmt"
	"regexp"
	"unicode/utf8"
)

// Channel notices (issue #3189, SB3a of epic #2915;
// docs/design/server-chatbots.md §2.5): lines the server itself writes in a
// channel, so every member learns of a change to what the channel's bots
// receive. The four kinds are a profiled bot joining the channel, a change of
// a bot's disclosure, a change of the channel bot policy, and a provider_id
// change that voided a bot's hosted opt-in.
//
// A notice is its own document, not a message. It has no author: no
// principal wrote it, so no member can edit it, remove it, react to it or
// reply to it, and it never reaches a profiled bot, whose frame gate and
// context route read messages only. It is never edited or removed by anyone:
// the store refuses an update and a delete of one. It is read through
//
//	GET /v1/channels/{channel}/notices?after=<id>&limit=<n>  (ListChannelNoticesResponseV1)
//
// and sent live on the channel's events socket (/v1/events/ws) as this
// document, told apart by its schema field. Both are for the channel's live
// members only. A client places a notice in its timeline by CreatedAt, among
// the messages.
//
// The kind vocabulary is open: a client shows a notice of a kind it does not
// know by its Body, which every notice has, so a later kind is an addition,
// never a new version.

// ChannelNoticeSchemaV1 names a channel notice document.
const ChannelNoticeSchemaV1 = "conch.channel_notice.v1"

// MaxChannelNoticeBodyBytes bounds a notice's Body. The server writes it
// from a fixed sentence and a principal name, so this is far above any real
// one.
const MaxChannelNoticeBodyBytes = 1024

// MaxChannelNoticesPage is the most notices one page of
// GET /v1/channels/{channel}/notices holds, and the limit a request that
// names none gets.
const MaxChannelNoticesPage = 200

// ChannelNoticeKind is what a channel notice says. A client shows a kind it
// does not know by the notice's Body rather than refusing the document.
type ChannelNoticeKind string

const (
	// ChannelNoticeBotJoined: a profiled bot became a member of the
	// channel, or an agent already in it was made a profiled bot. BotID and
	// DisclosureVersion (the disclosure members are shown) are set.
	ChannelNoticeBotJoined ChannelNoticeKind = "bot_joined"
	// ChannelNoticeBotDisclosureChanged: a profiled bot in the channel
	// changed what it discloses (persona, model, provider, endpoint,
	// locality or retention). BotID and the new DisclosureVersion are set.
	ChannelNoticeBotDisclosureChanged ChannelNoticeKind = "bot_disclosure_changed"
	// ChannelNoticeBotPolicyChanged: the channel bot policy changed
	// (bot_channel_policy_changed). Bots and AlwaysOn are the policy now;
	// BotID is not set.
	ChannelNoticeBotPolicyChanged ChannelNoticeKind = "bot_policy_changed"
	// ChannelNoticeBotOptInVoided: the channel's hosted opt-in of a bot was
	// voided because the bot's provider_id changed (design §2.5). BotID is
	// set.
	ChannelNoticeBotOptInVoided ChannelNoticeKind = "bot_opt_in_voided"
)

// Valid reports whether k is a kind this build knows.
func (k ChannelNoticeKind) Valid() bool {
	switch k {
	case ChannelNoticeBotJoined, ChannelNoticeBotDisclosureChanged, ChannelNoticeBotPolicyChanged, ChannelNoticeBotOptInVoided:
		return true
	default:
		return false
	}
}

// channelNoticeKindPattern is the form of any kind, known or not: a
// lowercase snake_case token.
var channelNoticeKindPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// ChannelNoticeV1 is one notice in a channel.
//
// BotID, DisclosureVersion, Bots and AlwaysOn are set only for the kinds
// that name them (see each kind). For a kind this build does not know they
// are checked only for their form, and a client shows the Body.
type ChannelNoticeV1 struct {
	// Schema is the document discriminator; always ChannelNoticeSchemaV1.
	Schema string `json:"schema"`
	// ID is the server-assigned notice id. Notice ids are their own
	// sequence: a notice id never names a message.
	ID int64 `json:"id"`
	// ChannelID references the channel the notice is in.
	ChannelID int64 `json:"channel_id"`
	// Kind is what the notice says.
	Kind ChannelNoticeKind `json:"kind"`
	// CreatedAt is when the change it reports committed (UTC, ms).
	CreatedAt Timestamp `json:"created_at"`
	// Body is the rendered, human-readable notice; always present. A client
	// shows it as a line of the channel that no one wrote.
	Body string `json:"body"`
	// BotID is the profiled bot the notice is about.
	BotID int64 `json:"bot_id,omitempty"`
	// DisclosureVersion is the bot's disclosure_version the notice
	// announces (BotProfileV1.DisclosureVersion).
	DisclosureVersion int64 `json:"disclosure_version,omitempty"`
	// Bots is the channel's bot policy after the change.
	Bots ChannelBotsPolicy `json:"bots,omitempty"`
	// AlwaysOn is the channel's always_on after the change. A pointer so
	// that off is sent, not omitted, on a policy notice.
	AlwaysOn *bool `json:"always_on,omitempty"`
}

// Validate reports whether the notice is well-formed: the schema name, a
// positive id and channel_id, a created_at, a body of 1 to
// MaxChannelNoticeBodyBytes bytes of valid UTF-8, a kind of the right form,
// and, for a known kind, exactly the fields that kind names. An unknown kind
// is accepted (forward compatibility); its optional fields need only be of
// the right form.
func (n ChannelNoticeV1) Validate() error {
	if n.Schema != ChannelNoticeSchemaV1 {
		return fmt.Errorf("schema: channel notice schema must be %q, got %q", ChannelNoticeSchemaV1, n.Schema)
	}
	if !validJSONID(n.ID) {
		return errors.New("schema: channel notice id must be a positive id")
	}
	if !validJSONID(n.ChannelID) {
		return errors.New("schema: channel notice channel_id must be a positive id")
	}
	if n.CreatedAt.IsZero() {
		return errors.New("schema: channel notice created_at is required")
	}
	if n.Body == "" {
		return errors.New("schema: channel notice body is required")
	}
	if len(n.Body) > MaxChannelNoticeBodyBytes {
		return fmt.Errorf("schema: channel notice body must be at most %d bytes", MaxChannelNoticeBodyBytes)
	}
	if !utf8.ValidString(n.Body) {
		return errors.New("schema: channel notice body must be valid UTF-8")
	}
	if !channelNoticeKindPattern.MatchString(string(n.Kind)) {
		return fmt.Errorf("schema: channel notice kind %q is not a lowercase snake_case token", n.Kind)
	}
	if n.BotID != 0 && !validJSONID(n.BotID) {
		return errors.New("schema: channel notice bot_id must be omitted or a positive id")
	}
	if n.DisclosureVersion < 0 {
		return errors.New("schema: channel notice disclosure_version must be omitted or positive")
	}
	switch n.Kind {
	case ChannelNoticeBotJoined, ChannelNoticeBotDisclosureChanged:
		if n.BotID == 0 {
			return fmt.Errorf("schema: channel notice of kind %q must name its bot_id", n.Kind)
		}
		if n.DisclosureVersion < 1 {
			return fmt.Errorf("schema: channel notice of kind %q must carry its disclosure_version", n.Kind)
		}
		return n.noPolicy()
	case ChannelNoticeBotOptInVoided:
		if n.BotID == 0 {
			return fmt.Errorf("schema: channel notice of kind %q must name its bot_id", n.Kind)
		}
		if n.DisclosureVersion != 0 {
			return fmt.Errorf("schema: channel notice of kind %q must not carry disclosure_version", n.Kind)
		}
		return n.noPolicy()
	case ChannelNoticeBotPolicyChanged:
		if n.BotID != 0 || n.DisclosureVersion != 0 {
			return fmt.Errorf("schema: channel notice of kind %q names no bot", n.Kind)
		}
		if !n.Bots.Valid() {
			return fmt.Errorf("schema: channel notice of kind %q must carry bots, one of off, self_hosted_only, any", n.Kind)
		}
		if n.AlwaysOn == nil {
			return fmt.Errorf("schema: channel notice of kind %q must carry always_on", n.Kind)
		}
		return nil
	}
	return nil
}

// noPolicy refuses the policy fields on a kind that is not a policy change.
func (n ChannelNoticeV1) noPolicy() error {
	if n.Bots != "" || n.AlwaysOn != nil {
		return fmt.Errorf("schema: channel notice of kind %q must not carry bots or always_on", n.Kind)
	}
	return nil
}

// ListChannelNoticesResponseV1 is one forward page of a channel's notices,
// oldest first: GET /v1/channels/{channel}/notices?after=<id>&limit=<n>.
// NextAfter is the id to pass as the next request's after; zero (omitted)
// means there is no known later page. Producers send an empty slice, not
// nil.
type ListChannelNoticesResponseV1 struct {
	Notices   []ChannelNoticeV1 `json:"notices"`
	NextAfter int64             `json:"next_after,omitempty"`
}

// Validate reports whether the page is well-formed: a list (not null) of at
// most MaxChannelNoticesPage valid notices with strictly increasing ids, and
// a NextAfter, when present, that is the last notice's id.
func (r ListChannelNoticesResponseV1) Validate() error {
	if r.Notices == nil {
		return errors.New("schema: channel notices list must be present")
	}
	if len(r.Notices) > MaxChannelNoticesPage {
		return fmt.Errorf("schema: channel notices page holds at most %d notices", MaxChannelNoticesPage)
	}
	for i, n := range r.Notices {
		if err := n.Validate(); err != nil {
			return err
		}
		if i > 0 && n.ID <= r.Notices[i-1].ID {
			return errors.New("schema: channel notices must be in increasing id order")
		}
	}
	if r.NextAfter < 0 {
		return errors.New("schema: channel notices next_after must be omitted or positive")
	}
	if r.NextAfter != 0 && (len(r.Notices) == 0 || r.NextAfter != r.Notices[len(r.Notices)-1].ID) {
		return errors.New("schema: channel notices next_after must be the last notice's id")
	}
	return nil
}
