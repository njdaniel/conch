package schema

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestModerationGoldenFixtures(t *testing.T) {
	tests := []struct {
		name string
		file string
		new  func() any
	}{
		{name: "ban", file: "channel-ban-v1.json", new: func() any { return &ChannelBanV1{} }},
		// Written with authentication off: no created_by.
		{name: "ban without creator", file: "channel-ban-v1-no-creator.json", new: func() any { return &ChannelBanV1{} }},
		{name: "ban list", file: "list-channel-bans-response-v1.json", new: func() any { return &ListChannelBansResponseV1{} }},
		{name: "ban list empty", file: "list-channel-bans-response-v1-empty.json", new: func() any { return &ListChannelBansResponseV1{} }},
		{name: "voice mute", file: "channel-voice-mute-v1.json", new: func() any { return &ChannelVoiceMuteV1{} }},
		{name: "voice mute without creator", file: "channel-voice-mute-v1-no-creator.json", new: func() any { return &ChannelVoiceMuteV1{} }},
		{name: "voice mute list", file: "list-channel-voice-mutes-response-v1.json", new: func() any { return &ListChannelVoiceMutesResponseV1{} }},
		{name: "voice mute list, a page with more after it", file: "list-channel-voice-mutes-response-v1-page.json", new: func() any { return &ListChannelVoiceMutesResponseV1{} }},
		{name: "voice mute list empty", file: "list-channel-voice-mutes-response-v1-empty.json", new: func() any { return &ListChannelVoiceMutesResponseV1{} }},
		{name: "voice mute audit row", file: "audit-event-v1-voice-server-muted.json", new: func() any { return &AuditEventV1{} }},
		{name: "voice unmute audit row", file: "audit-event-v1-voice-server-unmuted.json", new: func() any { return &AuditEventV1{} }},
		{name: "author removal", file: "message-v2-removed-author.json", new: func() any { return &MessageV2{} }},
		{name: "author removal frame", file: "message-removed-v1-author.json", new: func() any { return &MessageRemovedV1{} }},
		{name: "removed message", file: "message-v2-removed.json", new: func() any { return &MessageV2{} }},
		// A removed reply keeps its thread and its guest attribution.
		{name: "removed reply", file: "message-v2-removed-reply.json", new: func() any { return &MessageV2{} }},
		{name: "events frame", file: "message-removed-v1.json", new: func() any { return &MessageRemovedV1{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
			assertFixtureValidates(t, tt.file, tt.new)
		})
	}
}

func TestModerationConstants(t *testing.T) {
	// Wire values: a change to either is a breaking change.
	if MessageRemovedSchemaV1 != "conch.message_removed.v1" {
		t.Errorf("MessageRemovedSchemaV1 = %q", MessageRemovedSchemaV1)
	}
	if MessageRemovedBody != "This message was removed by a moderator." {
		t.Errorf("MessageRemovedBody = %q", MessageRemovedBody)
	}
	// The removal route reuses the reactions code; nothing new is defined.
	assertErrorCodes(t, map[string]string{ErrorCodeMessageNotFound: "message_not_found"})
}

func validChannelBan() ChannelBanV1 {
	return ChannelBanV1{
		PrincipalID: 12,
		Name:        "pat",
		CreatedBy:   3,
		CreatedAt:   NewTimestamp(time.Date(2026, 11, 5, 14, 2, 11, 0, time.UTC)),
	}
}

func TestChannelBanV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*ChannelBanV1)
		wantErr string
	}{
		{name: "valid", mutate: func(*ChannelBanV1) {}},
		{name: "valid without creator", mutate: func(b *ChannelBanV1) { b.CreatedBy = 0 }},
		// A manager may ban themselves (§6.1).
		{name: "valid self ban", mutate: func(b *ChannelBanV1) { b.CreatedBy = b.PrincipalID }},
		{name: "valid guest handle as name", mutate: func(b *ChannelBanV1) { b.Name = goodHandle }},
		{name: "valid hidden name", mutate: func(b *ChannelBanV1) { b.Name = "hidden-12" }},

		{name: "zero principal", mutate: func(b *ChannelBanV1) { b.PrincipalID = 0 }, wantErr: "principal_id must be positive, got 0"},
		{name: "negative principal", mutate: func(b *ChannelBanV1) { b.PrincipalID = -1 }, wantErr: "principal_id must be positive, got -1"},
		{name: "empty name", mutate: func(b *ChannelBanV1) { b.Name = "" }, wantErr: "channel ban 12 name is required"},
		{name: "blank name", mutate: func(b *ChannelBanV1) { b.Name = " \t" }, wantErr: "channel ban 12 name is required"},
		{name: "negative creator", mutate: func(b *ChannelBanV1) { b.CreatedBy = -3 }, wantErr: "created_by must not be negative, got -3"},
		{name: "no created_at", mutate: func(b *ChannelBanV1) { b.CreatedAt = Timestamp{} }, wantErr: "channel ban 12 created_at is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := validChannelBan()
			tt.mutate(&b)
			checkErr(t, b.Validate(), tt.wantErr)
		})
	}
}

func TestListChannelBansResponseV1Validate(t *testing.T) {
	second := validChannelBan()
	second.PrincipalID, second.Name, second.CreatedBy = 31, goodHandle, 0
	tests := []struct {
		name    string
		bans    []ChannelBanV1
		wantErr string
	}{
		{name: "empty", bans: []ChannelBanV1{}},
		{name: "one", bans: []ChannelBanV1{validChannelBan()}},
		{name: "ascending", bans: []ChannelBanV1{validChannelBan(), second}},
		{name: "null", bans: nil, wantErr: "must be an array, not null"},
		{name: "descending", bans: []ChannelBanV1{second, validChannelBan()}, wantErr: "ascending principal_id order, without repeats"},
		{name: "repeated", bans: []ChannelBanV1{validChannelBan(), validChannelBan()}, wantErr: "ascending principal_id order, without repeats"},
		{name: "invalid entry", bans: []ChannelBanV1{{PrincipalID: 12, CreatedAt: validChannelBan().CreatedAt}}, wantErr: "name is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErr(t, ListChannelBansResponseV1{Bans: tt.bans}.Validate(), tt.wantErr)
		})
	}
}

func validChannelVoiceMute() ChannelVoiceMuteV1 {
	return ChannelVoiceMuteV1{
		PrincipalID: 12, Name: "pat", CreatedBy: 3,
		CreatedAt: NewTimestamp(time.Date(2026, 12, 29, 10, 2, 0, 0, time.UTC)),
	}
}

func TestChannelVoiceMuteV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*ChannelVoiceMuteV1)
		wantErr string
	}{
		{name: "valid", mutate: func(*ChannelVoiceMuteV1) {}},
		{name: "valid without creator", mutate: func(m *ChannelVoiceMuteV1) { m.CreatedBy = 0 }},
		{name: "valid self mute", mutate: func(m *ChannelVoiceMuteV1) { m.CreatedBy = m.PrincipalID }},
		{name: "valid hidden name", mutate: func(m *ChannelVoiceMuteV1) { m.Name = "hidden-12" }},

		{name: "zero principal", mutate: func(m *ChannelVoiceMuteV1) { m.PrincipalID = 0 }, wantErr: "principal_id must be positive, got 0"},
		{name: "negative principal", mutate: func(m *ChannelVoiceMuteV1) { m.PrincipalID = -1 }, wantErr: "principal_id must be positive, got -1"},
		{name: "empty name", mutate: func(m *ChannelVoiceMuteV1) { m.Name = "" }, wantErr: "channel voice mute 12 name is required"},
		{name: "blank name", mutate: func(m *ChannelVoiceMuteV1) { m.Name = " \t" }, wantErr: "channel voice mute 12 name is required"},
		{name: "negative creator", mutate: func(m *ChannelVoiceMuteV1) { m.CreatedBy = -3 }, wantErr: "created_by must not be negative, got -3"},
		{name: "no created_at", mutate: func(m *ChannelVoiceMuteV1) { m.CreatedAt = Timestamp{} }, wantErr: "channel voice mute 12 created_at is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validChannelVoiceMute()
			tt.mutate(&m)
			checkErr(t, m.Validate(), tt.wantErr)
		})
	}
}

func TestListChannelVoiceMutesResponseV1Validate(t *testing.T) {
	mutes := func(ids ...int64) []ChannelVoiceMuteV1 {
		out := []ChannelVoiceMuteV1{}
		for _, id := range ids {
			m := validChannelVoiceMute()
			m.PrincipalID = id
			out = append(out, m)
		}
		return out
	}
	upTo := func(n int64) []ChannelVoiceMuteV1 {
		var ids []int64
		for id := int64(1); id <= n; id++ {
			ids = append(ids, id)
		}
		return mutes(ids...)
	}
	tests := []struct {
		name    string
		list    ListChannelVoiceMutesResponseV1
		wantErr string
	}{
		{name: "empty", list: ListChannelVoiceMutesResponseV1{Mutes: mutes()}},
		{name: "ascending", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(12, 31)}},
		{name: "a full page with more after it", list: ListChannelVoiceMutesResponseV1{Mutes: upTo(MaxChannelVoiceMutesPage), NextAfter: MaxChannelVoiceMutesPage}},

		{name: "null", list: ListChannelVoiceMutesResponseV1{}, wantErr: "array, not null"},
		{name: "too many", list: ListChannelVoiceMutesResponseV1{Mutes: upTo(MaxChannelVoiceMutesPage + 1)}, wantErr: "at most 200 mutes, got 201"},
		{name: "descending", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(31, 12)}, wantErr: "ascending principal_id order, without repeats"},
		{name: "repeated", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(12, 12)}, wantErr: "ascending principal_id order, without repeats"},
		{name: "invalid entry", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(0)}, wantErr: "principal_id must be positive"},
		{name: "next_after without mutes", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(), NextAfter: 12}, wantErr: "next_after must be the last mute's principal_id"},
		{name: "next_after of another entry", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(12, 31), NextAfter: 12}, wantErr: "next_after must be the last mute's principal_id"},
		{name: "negative next_after", list: ListChannelVoiceMutesResponseV1{Mutes: mutes(12), NextAfter: -1}, wantErr: "next_after must be the last mute's principal_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkErr(t, tt.list.Validate(), tt.wantErr) })
	}
}

func TestVoiceMuteAuditActions(t *testing.T) {
	for file, want := range map[string]string{
		"audit-event-v1-voice-server-muted.json":   AuditActionVoiceServerMuted,
		"audit-event-v1-voice-server-unmuted.json": AuditActionVoiceServerUnmuted,
	} {
		var e AuditEventV1
		readFixture(t, file, &e)
		if e.Action != want {
			t.Errorf("%s: action %q, want %q", file, e.Action, want)
		}
	}
}

func TestListChannelBansEmptyIsArray(t *testing.T) {
	raw, err := json.Marshal(ListChannelBansResponseV1{Bans: []ChannelBanV1{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"bans":[]}` {
		t.Errorf("empty list = %s, want {\"bans\":[]}", raw)
	}
}

// removedMessageV2 is the tombstone of validMessageV2.
func removedMessageV2() MessageV2 {
	m := validMessageV2()
	m.Body, m.Removed = MessageRemovedBody, true
	return m
}

func TestMessageRemovedV1Validate(t *testing.T) {
	tests := []struct {
		name    string
		frame   MessageRemovedV1
		wantErr string
	}{
		{name: "valid", frame: MessageRemovedV1{Schema: MessageRemovedSchemaV1, Message: removedMessageV2()}},
		{name: "valid removed reply with guest author", frame: MessageRemovedV1{Schema: MessageRemovedSchemaV1, Message: func() MessageV2 {
			m := removedMessageV2()
			m.ID, m.ThreadRootID = 5, 4
			m.GuestAuthor = &GuestAttributionV1{Handle: goodHandle, Label: "Pat", Tag: "a7k4"}
			return m
		}()}},
		{name: "wrong schema", frame: MessageRemovedV1{Schema: MessageEditedSchemaV1, Message: removedMessageV2()}, wantErr: "message removed schema must be"},
		{name: "empty schema", frame: MessageRemovedV1{Message: removedMessageV2()}, wantErr: `message removed schema must be "conch.message_removed.v1", got ""`},
		{name: "not removed", frame: MessageRemovedV1{Schema: MessageRemovedSchemaV1, Message: validMessageV2()}, wantErr: "must carry a removed message"},
		{name: "invalid message", frame: MessageRemovedV1{Schema: MessageRemovedSchemaV1, Message: func() MessageV2 { m := removedMessageV2(); m.Body = "gone"; return m }()},
			wantErr: "removed message body must be"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkErr(t, tt.frame.Validate(), tt.wantErr)
		})
	}
}

// removed is additive: a message not removed encodes with no trace of it.
func TestMessageV2RemovedIsOmittedUnlessSet(t *testing.T) {
	raw, err := json.Marshal(validMessageV2())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"removed"`) {
		t.Errorf("a message not removed encodes removed: %s", raw)
	}
	raw, err = json.Marshal(removedMessageV2())
	if err != nil || !strings.HasSuffix(string(raw), `,"removed":true}`) {
		t.Errorf("a removed message encodes %s (%v); want removed last", raw, err)
	}
}

// A v1 reader gets the fixed body and no marker (moderation.md §7.3).
func TestMessageV1FromV2DropsRemoved(t *testing.T) {
	v1, err := MessageV1FromV2(removedMessageV2())
	if err != nil {
		t.Fatal(err)
	}
	if v1.Body != MessageRemovedBody {
		t.Errorf("v1 body = %q, want %q", v1.Body, MessageRemovedBody)
	}
	if v1.Payload != nil {
		t.Errorf("v1 payload = %+v, want none", v1.Payload)
	}
	raw, err := json.Marshal(v1)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"removed"`) {
		t.Errorf("a v1 message carries removed: %s", raw)
	}
	if err := v1.Validate(); err != nil {
		t.Errorf("the v1 form should validate: %v", err)
	}
}
