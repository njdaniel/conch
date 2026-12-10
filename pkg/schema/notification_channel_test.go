package schema

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChannelNotificationsGoldenFixtures(t *testing.T) {
	tests := []struct {
		file string
		new  func() any
	}{
		{"channel-notifications-v1.json", func() any { return new(ChannelNotificationsV1) }},
		{"channel-notifications-v1-default.json", func() any { return new(ChannelNotificationsV1) }},
		{"channel-notifications-v1-indefinite.json", func() any { return new(ChannelNotificationsV1) }},
		{"list-channel-notifications-response-v1.json", func() any { return new(ListChannelNotificationsResponseV1) }},
		{"list-channel-notifications-response-v1-empty.json", func() any { return new(ListChannelNotificationsResponseV1) }},
		{"patch-channel-notifications-request-v1.json", func() any { return new(PatchChannelNotificationsRequestV1) }},
		{"patch-channel-notifications-request-v1-level.json", func() any { return new(PatchChannelNotificationsRequestV1) }},
		{"patch-channel-notifications-request-v1-mute.json", func() any { return new(PatchChannelNotificationsRequestV1) }},
		{"error-channel-notifications-limit-reached.json", func() any { return new(Error) }},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			assertGoldenFixture(t, tt.file, tt.new)
		})
	}
}

// Every fixture is a document the schema accepts.
func TestChannelNotificationsFixturesValidate(t *testing.T) {
	for _, file := range []string{"channel-notifications-v1.json", "channel-notifications-v1-default.json", "channel-notifications-v1-indefinite.json"} {
		var c ChannelNotificationsV1
		decodeFixture(t, file, &c)
		if err := c.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", file, err)
		}
	}
	for _, file := range []string{"list-channel-notifications-response-v1.json", "list-channel-notifications-response-v1-empty.json"} {
		var r ListChannelNotificationsResponseV1
		decodeFixture(t, file, &r)
		if err := r.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", file, err)
		}
		if r.Limit != MaxChannelNotificationSettings {
			t.Errorf("%s: limit = %d, want %d", file, r.Limit, MaxChannelNotificationSettings)
		}
	}
	for _, file := range []string{"patch-channel-notifications-request-v1.json", "patch-channel-notifications-request-v1-level.json", "patch-channel-notifications-request-v1-mute.json"} {
		var r PatchChannelNotificationsRequestV1
		decodeFixture(t, file, &r)
		if err := r.Validate(); err != nil {
			t.Errorf("%s: Validate = %v", file, err)
		}
	}
	var e Error
	decodeFixture(t, "error-channel-notifications-limit-reached.json", &e)
	if e.Code != ErrorCodeChannelNotificationsLimitReached {
		t.Errorf("code = %q, want %q", e.Code, ErrorCodeChannelNotificationsLimitReached)
	}
}

// The preferences object is untouched: its fixtures still decode strictly as
// before, and a channel's settings are not fields of it, so a client that
// knows only policy and muted can never erase them with a PUT.
func TestChannelNotificationsAreNotPreferenceFields(t *testing.T) {
	for _, file := range []string{"notification-preferences-v1.json", "notification-preferences-v1-default.json"} {
		var p NotificationPreferencesV1
		decodeFixture(t, file, &p)
	}
	raw, err := json.Marshal(PutNotificationPreferencesRequestV1{Policy: NotificationPolicyAll, Muted: []int64{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"level", "mute", "channels"} {
		if strings.Contains(string(raw), `"`+field+`"`) {
			t.Errorf("the preferences PUT carries %q", field)
		}
	}
}

func TestChannelNotificationsV1Validate(t *testing.T) {
	end := NewTimestamp(time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC))
	zero := Timestamp{}
	tests := []struct {
		name    string
		c       ChannelNotificationsV1
		wantErr string
	}{
		{"default", DefaultChannelNotifications(3), ""},
		{"timed mute", ChannelNotificationsV1{ChannelID: 3, Level: NotificationLevelAll, Muted: true, MutedUntil: &end}, ""},
		{"no channel", ChannelNotificationsV1{Level: NotificationLevelAll}, "channel_id"},
		{"no level", ChannelNotificationsV1{ChannelID: 3}, "level"},
		{"unknown level", ChannelNotificationsV1{ChannelID: 3, Level: "loud"}, "level"},
		{"an end without a mute", ChannelNotificationsV1{ChannelID: 3, Level: NotificationLevelAll, MutedUntil: &end}, "muted_until"},
		{"a zero end", ChannelNotificationsV1{ChannelID: 3, Level: NotificationLevelAll, Muted: true, MutedUntil: &zero}, "muted_until"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.c.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate = %v, want an error about %q", err, tt.wantErr)
			}
		})
	}
}

func TestPatchChannelNotificationsRequestV1(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ts := func(d time.Duration) *Timestamp { v := NewTimestamp(now.Add(d)); return &v }
	running := ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelMentions, Muted: true, MutedUntil: ts(8 * time.Hour)}
	ended := ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelMentions, Muted: true, MutedUntil: ts(-time.Second)}
	tests := []struct {
		name    string
		req     PatchChannelNotificationsRequestV1
		from    ChannelNotificationsV1
		want    ChannelNotificationsV1
		wantErr string
	}{
		{"empty", PatchChannelNotificationsRequestV1{}, running, running, "level, mute or both"},
		{"unknown level", PatchChannelNotificationsRequestV1{Level: "loud"}, running, running, "level"},
		{"unknown mute", PatchChannelNotificationsRequestV1{Mute: "2h"}, running, running, "mute"},
		{"level keeps a running mute", PatchChannelNotificationsRequestV1{Level: NotificationLevelAll}, running,
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelAll, Muted: true, MutedUntil: ts(8 * time.Hour)}, ""},
		{"level drops an ended mute", PatchChannelNotificationsRequestV1{Level: NotificationLevelAll}, ended,
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelAll}, ""},
		{"mute keeps the level", PatchChannelNotificationsRequestV1{Mute: NotificationMuteOff}, running,
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelMentions}, ""},
		{"a length starts again from now", PatchChannelNotificationsRequestV1{Mute: NotificationMute1h}, running,
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelMentions, Muted: true, MutedUntil: ts(time.Hour)}, ""},
		{"15m", PatchChannelNotificationsRequestV1{Mute: NotificationMute15m}, DefaultChannelNotifications(4),
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelDefault, Muted: true, MutedUntil: ts(15 * time.Minute)}, ""},
		{"3h", PatchChannelNotificationsRequestV1{Mute: NotificationMute3h}, DefaultChannelNotifications(4),
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelDefault, Muted: true, MutedUntil: ts(3 * time.Hour)}, ""},
		{"24h", PatchChannelNotificationsRequestV1{Mute: NotificationMute24h}, DefaultChannelNotifications(4),
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelDefault, Muted: true, MutedUntil: ts(24 * time.Hour)}, ""},
		{"indefinite has no end", PatchChannelNotificationsRequestV1{Mute: NotificationMuteIndefinite}, running,
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelMentions, Muted: true}, ""},
		{"both", PatchChannelNotificationsRequestV1{Level: NotificationLevelOff, Mute: NotificationMute8h}, DefaultChannelNotifications(4),
			ChannelNotificationsV1{ChannelID: 4, Level: NotificationLevelOff, Muted: true, MutedUntil: ts(8 * time.Hour)}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.req.Validate()
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Validate = %v, want an error about %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Validate = %v", err)
			}
			got, _ := json.Marshal(tt.req.Apply(tt.from, now))
			want, _ := json.Marshal(tt.want)
			if !bytes.Equal(got, want) {
				t.Errorf("Apply = %s, want %s", got, want)
			}
		})
	}
}

func TestChannelNotificationsAt(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	end := NewTimestamp(now)
	c := ChannelNotificationsV1{ChannelID: 2, Level: NotificationLevelDefault, Muted: true, MutedUntil: &end}
	if !c.MutedAt(now.Add(-time.Millisecond)) || c.MutedAt(now) {
		t.Errorf("a mute must hold until its end and end at it exactly")
	}
	if got := c.At(now); got.Muted || got.MutedUntil != nil {
		t.Errorf("At(end) = %+v, want an ended mute answered as none", got)
	}
	if !c.IsDefault(now) || c.IsDefault(now.Add(-time.Millisecond)) {
		t.Errorf("IsDefault must follow the mute's end")
	}
}

func TestListChannelNotificationsResponseV1Validate(t *testing.T) {
	ok := ChannelNotificationsV1{ChannelID: 5, Level: NotificationLevelAll}
	tests := []struct {
		name    string
		r       ListChannelNotificationsResponseV1
		wantErr string
	}{
		{"valid", ListChannelNotificationsResponseV1{Channels: []ChannelNotificationsV1{ok}, Limit: 1}, ""},
		{"null", ListChannelNotificationsResponseV1{Limit: 1}, "list"},
		{"no limit", ListChannelNotificationsResponseV1{Channels: []ChannelNotificationsV1{}}, "limit"},
		{"over the limit", ListChannelNotificationsResponseV1{Channels: []ChannelNotificationsV1{ok, {ChannelID: 6, Level: NotificationLevelOff}}, Limit: 1}, "limit"},
		{"defaults listed", ListChannelNotificationsResponseV1{Channels: []ChannelNotificationsV1{DefaultChannelNotifications(5)}, Limit: 2}, "defaults"},
		{"out of order", ListChannelNotificationsResponseV1{Channels: []ChannelNotificationsV1{ok, ok}, Limit: 2}, "ascending"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.r.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate = %v, want an error about %q", err, tt.wantErr)
			}
		})
	}
}

// levelRow is one row of testdata/rules/notification-levels.json.
type levelRow struct {
	Policy      NotificationPolicy `json:"policy"`
	LegacyMuted bool               `json:"legacy_muted"`
	Level       NotificationLevel  `json:"level"`
	Muted       bool               `json:"muted"`
	MutedUntil  *Timestamp         `json:"muted_until,omitempty"`
	At          Timestamp          `json:"at"`
	Kind        NotificationKind   `json:"kind"`
	Want        bool               `json:"want"`
}

// readLevelTable reads the golden table of the channel notification rule.
// The web client's test (web/src/notificationLevels.golden.test.ts) reads the
// same file.
func readLevelTable(t *testing.T) []levelRow {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "rules", "notification-levels.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var rows []levelRow
	if err := dec.Decode(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// TestNotificationLevelsGoldenTable checks ChannelNotificationAlerts against
// every row of the golden table (issue #1831).
func TestNotificationLevelsGoldenTable(t *testing.T) {
	rows := readLevelTable(t)
	for i, row := range rows {
		channel := ChannelNotificationsV1{ChannelID: 1, Level: row.Level, Muted: row.Muted, MutedUntil: row.MutedUntil}
		if err := channel.Validate(); err != nil {
			t.Fatalf("row %d: the channel settings are not valid: %v", i, err)
		}
		if !row.Policy.Valid() || !row.Kind.Valid() || row.At.IsZero() {
			t.Fatalf("row %d: policy, kind or at is not valid", i)
		}
		if got := ChannelNotificationAlerts(row.Policy, row.LegacyMuted, channel, row.At.Time(), row.Kind); got != row.Want {
			t.Errorf("row %d (%+v): ChannelNotificationAlerts = %v, want %v", i, row, got, row.Want)
		}
	}
}

// TestNotificationLevelsGoldenTableCovers fails when the table loses a case
// the rule needs, so a row cannot be dropped to make a disagreement go away:
// every policy, level and kind, each mute state including the one that ends
// exactly at the message, and the legacy list.
func TestNotificationLevelsGoldenTableCovers(t *testing.T) {
	rows := readLevelTable(t)
	type key struct {
		policy NotificationPolicy
		legacy bool
		level  NotificationLevel
		mute   string
		kind   NotificationKind
	}
	seen := map[key]bool{}
	for _, row := range rows {
		mute := "none"
		switch {
		case row.Muted && row.MutedUntil == nil:
			mute = "indefinite"
		case row.Muted && row.MutedUntil.Time().After(row.At.Time()):
			mute = "later"
		case row.Muted && row.MutedUntil.Time().Equal(row.At.Time()):
			mute = "exact"
		case row.Muted:
			mute = "earlier"
		}
		seen[key{row.Policy, row.LegacyMuted, row.Level, mute, row.Kind}] = true
	}
	for _, policy := range []NotificationPolicy{NotificationPolicyOff, NotificationPolicyMentions, NotificationPolicyAll} {
		for _, legacy := range []bool{false, true} {
			for _, level := range []NotificationLevel{NotificationLevelDefault, NotificationLevelOff, NotificationLevelMentions, NotificationLevelAll} {
				for _, mute := range []string{"none", "indefinite", "later", "exact", "earlier"} {
					for _, kind := range []NotificationKind{NotificationKindMessage, NotificationKindMention, NotificationKindWhisper} {
						if !seen[key{policy, legacy, level, mute, kind}] {
							t.Errorf("the table has no row for policy %s, legacy %v, level %s, mute %s, kind %s", policy, legacy, level, mute, kind)
						}
					}
				}
			}
		}
	}
}
