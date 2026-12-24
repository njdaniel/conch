package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestChannelNoticeGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "bot joined", file: "channel-notice-v1-bot-joined.json", new: func() any { return &ChannelNoticeV1{} }},
		{name: "bot disclosure changed", file: "channel-notice-v1-bot-disclosure-changed.json", new: func() any { return &ChannelNoticeV1{} }},
		{name: "bot policy changed", file: "channel-notice-v1-bot-policy-changed.json", new: func() any { return &ChannelNoticeV1{} }},
		{name: "bot opt-in voided", file: "channel-notice-v1-bot-opt-in-voided.json", new: func() any { return &ChannelNoticeV1{} }},
		{name: "a kind this build does not know", file: "channel-notice-v1-unknown-kind.json", new: func() any { return &ChannelNoticeV1{} }},
		{name: "list", file: "list-channel-notices-response-v1.json", new: func() any { return &ListChannelNoticesResponseV1{} }},
		{name: "list, empty", file: "list-channel-notices-response-v1-empty.json", new: func() any { return &ListChannelNoticesResponseV1{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			assertFixtureValidates(t, tt.file, tt.new)
		})
	}
}

func TestChannelNoticeWireNames(t *testing.T) {
	// Schema names, kinds and bounds are wire values: a change is a breaking
	// change.
	for got, want := range map[string]string{
		ChannelNoticeSchemaV1:                     "conch.channel_notice.v1",
		string(ChannelNoticeBotJoined):            "bot_joined",
		string(ChannelNoticeBotDisclosureChanged): "bot_disclosure_changed",
		string(ChannelNoticeBotPolicyChanged):     "bot_policy_changed",
		string(ChannelNoticeBotOptInVoided):       "bot_opt_in_voided",
	} {
		if got != want {
			t.Errorf("wire name = %q, want %q", got, want)
		}
	}
	if MaxChannelNoticeBodyBytes != 1024 || MaxChannelNoticesPage != 200 {
		t.Errorf("bounds = %d, %d, want 1024, 200", MaxChannelNoticeBodyBytes, MaxChannelNoticesPage)
	}
}

// validChannelNotice is a well-formed notice of kind; each case below changes
// one thing.
func validChannelNotice(kind ChannelNoticeKind) ChannelNoticeV1 {
	n := ChannelNoticeV1{
		Schema:    ChannelNoticeSchemaV1,
		ID:        41,
		ChannelID: 7,
		Kind:      kind,
		CreatedAt: NewTimestamp(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)),
		Body:      "a line no one wrote",
	}
	switch kind {
	case ChannelNoticeBotJoined, ChannelNoticeBotDisclosureChanged:
		n.BotID, n.DisclosureVersion = 13, 2
	case ChannelNoticeBotOptInVoided:
		n.BotID = 13
	case ChannelNoticeBotPolicyChanged:
		off := false
		n.Bots, n.AlwaysOn = ChannelBotsAny, &off
	}
	return n
}

func TestChannelNoticeValidate(t *testing.T) {
	on := true
	tests := []struct {
		name    string
		kind    ChannelNoticeKind
		mutate  func(*ChannelNoticeV1)
		wantErr string
	}{
		{name: "bot joined", kind: ChannelNoticeBotJoined},
		{name: "bot disclosure changed", kind: ChannelNoticeBotDisclosureChanged},
		{name: "bot opt-in voided", kind: ChannelNoticeBotOptInVoided},
		{name: "bot policy changed", kind: ChannelNoticeBotPolicyChanged},
		{name: "policy changed, always on", kind: ChannelNoticeBotPolicyChanged, mutate: func(n *ChannelNoticeV1) { n.AlwaysOn = &on }},

		{name: "wrong schema", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Schema = "conch.channel_notice.v2" }, wantErr: "schema must be"},
		{name: "no id", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.ID = 0 }, wantErr: "id must be"},
		{name: "id past JSON's integers", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.ID = 1 << 53 }, wantErr: "id must be"},
		{name: "no channel", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.ChannelID = 0 }, wantErr: "channel_id"},
		{name: "no time", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.CreatedAt = Timestamp{} }, wantErr: "created_at"},
		{name: "no body", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Body = "" }, wantErr: "body is required"},
		{name: "body too long", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Body = strings.Repeat("a", MaxChannelNoticeBodyBytes+1) }, wantErr: "at most"},
		{name: "body at the bound", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Body = strings.Repeat("a", MaxChannelNoticeBodyBytes) }},
		{name: "body not UTF-8", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Body = "\xff" }, wantErr: "UTF-8"},
		{name: "no kind", kind: "", wantErr: "snake_case"},
		{name: "kind with capitals", kind: "Bot_Joined", wantErr: "snake_case"},
		{name: "kind with a space", kind: "bot joined", wantErr: "snake_case"},
		{name: "kind too long", kind: ChannelNoticeKind("k" + strings.Repeat("a", 64)), wantErr: "snake_case"},
		{name: "negative bot", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.BotID = -1 }, wantErr: "bot_id"},
		{name: "negative disclosure version", kind: ChannelNoticeBotOptInVoided, mutate: func(n *ChannelNoticeV1) { n.DisclosureVersion = -1 }, wantErr: "disclosure_version"},

		{name: "joined without bot", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.BotID = 0 }, wantErr: "bot_id"},
		{name: "joined without disclosure version", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.DisclosureVersion = 0 }, wantErr: "disclosure_version"},
		{name: "joined with a policy", kind: ChannelNoticeBotJoined, mutate: func(n *ChannelNoticeV1) { n.Bots = ChannelBotsAny }, wantErr: "must not carry bots"},
		{name: "disclosure without bot", kind: ChannelNoticeBotDisclosureChanged, mutate: func(n *ChannelNoticeV1) { n.BotID = 0 }, wantErr: "bot_id"},
		{name: "disclosure with always_on", kind: ChannelNoticeBotDisclosureChanged, mutate: func(n *ChannelNoticeV1) { n.AlwaysOn = &on }, wantErr: "must not carry bots"},
		{name: "voided without bot", kind: ChannelNoticeBotOptInVoided, mutate: func(n *ChannelNoticeV1) { n.BotID = 0 }, wantErr: "bot_id"},
		{name: "voided with disclosure version", kind: ChannelNoticeBotOptInVoided, mutate: func(n *ChannelNoticeV1) { n.DisclosureVersion = 3 }, wantErr: "disclosure_version"},
		{name: "voided with a policy", kind: ChannelNoticeBotOptInVoided, mutate: func(n *ChannelNoticeV1) { n.Bots = ChannelBotsOff }, wantErr: "must not carry bots"},
		{name: "policy naming a bot", kind: ChannelNoticeBotPolicyChanged, mutate: func(n *ChannelNoticeV1) { n.BotID = 13 }, wantErr: "names no bot"},
		{name: "policy without bots", kind: ChannelNoticeBotPolicyChanged, mutate: func(n *ChannelNoticeV1) { n.Bots = "" }, wantErr: "must carry bots"},
		{name: "policy with an unknown bots value", kind: ChannelNoticeBotPolicyChanged, mutate: func(n *ChannelNoticeV1) { n.Bots = "some" }, wantErr: "must carry bots"},
		{name: "policy without always_on", kind: ChannelNoticeBotPolicyChanged, mutate: func(n *ChannelNoticeV1) { n.AlwaysOn = nil }, wantErr: "always_on"},

		// Unknown-kind tolerance: a later kind validates on its common
		// rules, whatever optional fields it carries, so an older reader
		// shows its body.
		{name: "unknown kind, bare", kind: "bot_renamed"},
		{name: "unknown kind with every optional field", kind: "bot_renamed", mutate: func(n *ChannelNoticeV1) {
			n.BotID, n.DisclosureVersion, n.Bots, n.AlwaysOn = 13, 4, "a_later_policy", &on
		}},
		{name: "unknown kind still needs a body", kind: "bot_renamed", mutate: func(n *ChannelNoticeV1) { n.Body = "" }, wantErr: "body is required"},
		{name: "unknown kind still needs a positive bot_id", kind: "bot_renamed", mutate: func(n *ChannelNoticeV1) { n.BotID = -2 }, wantErr: "bot_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := validChannelNotice(tt.kind)
			if tt.mutate != nil {
				tt.mutate(&n)
			}
			assertValidateErr(t, n.Validate(), tt.wantErr)
		})
	}
}

func TestChannelNoticeKindKnown(t *testing.T) {
	for _, k := range []ChannelNoticeKind{ChannelNoticeBotJoined, ChannelNoticeBotDisclosureChanged, ChannelNoticeBotPolicyChanged, ChannelNoticeBotOptInVoided} {
		if !k.Valid() {
			t.Errorf("%q.Valid() = false", k)
		}
	}
	for _, k := range []ChannelNoticeKind{"", "bot_renamed", "BOT_JOINED"} {
		if k.Valid() {
			t.Errorf("%q.Valid() = true", k)
		}
	}
}

// TestChannelNoticeUnknownKindRoundTrip decodes a notice of a kind this build
// does not know, with a field it does not know either, as a reader that
// tolerates unknown fields does: it validates, and its body survives.
func TestChannelNoticeUnknownKindRoundTrip(t *testing.T) {
	raw := `{"schema":"conch.channel_notice.v1","id":9,"channel_id":7,"kind":"bot_renamed","created_at":"2026-12-22T10:00:00.000Z","body":"helper is now scribe.","bot_id":13,"old_name":"helper"}`
	var n ChannelNoticeV1
	if err := json.Unmarshal([]byte(raw), &n); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := n.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for an unknown kind", err)
	}
	if n.Kind.Valid() || n.Body != "helper is now scribe." || n.BotID != 13 {
		t.Errorf("decoded %+v", n)
	}
}

func TestListChannelNoticesResponseValidate(t *testing.T) {
	a, b := validChannelNotice(ChannelNoticeBotJoined), validChannelNotice(ChannelNoticeBotPolicyChanged)
	b.ID = 42
	bad := a
	bad.Body = ""
	tests := []struct {
		name    string
		resp    ListChannelNoticesResponseV1
		wantErr string
	}{
		{name: "empty", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{}}},
		{name: "two", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{a, b}}},
		{name: "two, more after", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{a, b}, NextAfter: 42}},
		{name: "null list", resp: ListChannelNoticesResponseV1{}, wantErr: "must be present"},
		{name: "out of order", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{b, a}}, wantErr: "increasing"},
		{name: "twice", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{a, a}}, wantErr: "increasing"},
		{name: "an invalid notice", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{bad}}, wantErr: "body"},
		{name: "next_after not the last", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{a, b}, NextAfter: 41}, wantErr: "last notice"},
		{name: "next_after on an empty page", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{}, NextAfter: 3}, wantErr: "last notice"},
		{name: "negative next_after", resp: ListChannelNoticesResponseV1{Notices: []ChannelNoticeV1{a}, NextAfter: -1}, wantErr: "next_after"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertValidateErr(t, tt.resp.Validate(), tt.wantErr)
		})
	}
	many := ListChannelNoticesResponseV1{Notices: make([]ChannelNoticeV1, MaxChannelNoticesPage+1)}
	for i := range many.Notices {
		many.Notices[i] = validChannelNotice(ChannelNoticeBotOptInVoided)
		many.Notices[i].ID = int64(i + 1)
	}
	assertValidateErr(t, many.Validate(), "at most")
}
