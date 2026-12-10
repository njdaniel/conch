package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

func patchChannel(t *testing.T, s *Store, credentialID, channelID int64, req schema.PatchChannelNotificationsRequestV1, now time.Time) schema.ChannelNotificationsV1 {
	t.Helper()
	got, err := s.PatchChannelNotifications(context.Background(), credentialID, channelID, req, now)
	if err != nil {
		t.Fatalf("PatchChannelNotifications: %v", err)
	}
	return got
}

func channelSettingsRows(t *testing.T, s *Store, credentialID int64) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM channel_notification_settings WHERE credential_id = ?", credentialID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func wire(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

func TestChannelNotificationSettings(t *testing.T) {
	f := newFeedFixture(t)
	ctx := context.Background()
	now := notificationsT0
	ch := f.ch.ID

	t.Run("a channel with none has the defaults", func(t *testing.T) {
		got, err := f.s.GetChannelNotifications(ctx, f.cred, ch, now)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"channel_id":` + fmt.Sprint(ch) + `,"level":"default","muted":false}`; wire(got) != want {
			t.Errorf("got %s, want %s", wire(got), want)
		}
	})

	t.Run("level and mute are kept apart", func(t *testing.T) {
		patchChannel(t, f.s, f.cred, ch, schema.PatchChannelNotificationsRequestV1{Mute: schema.NotificationMute1h}, now)
		got := patchChannel(t, f.s, f.cred, ch, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelMentions}, now.Add(time.Minute))
		end := schema.NewTimestamp(now.Add(time.Hour))
		want := schema.ChannelNotificationsV1{ChannelID: ch, Level: schema.NotificationLevelMentions, Muted: true, MutedUntil: &end}
		if wire(got) != wire(want) {
			t.Errorf("got %s, want %s: a level change must keep the running mute", wire(got), wire(want))
		}
	})

	t.Run("the mute ends by the clock", func(t *testing.T) {
		before, err := f.s.GetChannelNotifications(ctx, f.cred, ch, now.Add(time.Hour-time.Millisecond))
		if err != nil {
			t.Fatal(err)
		}
		after, err := f.s.GetChannelNotifications(ctx, f.cred, ch, now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if !before.Muted || after.Muted || after.MutedUntil != nil || after.Level != schema.NotificationLevelMentions {
			t.Errorf("before the end %s, at it %s", wire(before), wire(after))
		}
	})

	t.Run("the list holds what is not the defaults, for channels the principal is in", func(t *testing.T) {
		if _, err := f.s.AddChannelMember(ctx, "system", f.other.ID, f.dave.ID, 0); err != nil {
			t.Fatal(err)
		}
		patchChannel(t, f.s, f.cred, f.other.ID, schema.PatchChannelNotificationsRequestV1{Mute: schema.NotificationMute15m}, now)
		list, err := f.s.ListChannelNotifications(ctx, f.cred, f.dave.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		resp := schema.ListChannelNotificationsResponseV1{Channels: list, Limit: schema.MaxChannelNotificationSettings}
		if err := resp.Validate(); err != nil {
			t.Fatal(err)
		}
		if len(list) != 2 || list[0].ChannelID != min(ch, f.other.ID) {
			t.Fatalf("list = %s, want both channels ascending", wire(list))
		}
		// Past the 15 minutes the other channel is at the defaults and is
		// not listed.
		list, err = f.s.ListChannelNotifications(ctx, f.cred, f.dave.ID, now.Add(20*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ChannelID != ch {
			t.Errorf("list after the mute ended = %s", wire(list))
		}
		// Having left a channel, it is not listed, though nothing was cleared.
		if _, err := f.s.RemoveChannelMember(ctx, "system", ch, f.dave.ID); err != nil {
			t.Fatal(err)
		}
		list, err = f.s.ListChannelNotifications(ctx, f.cred, f.dave.ID, now.Add(20*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Errorf("list after leaving = %s, want none", wire(list))
		}
		if _, err := f.s.AddChannelMember(ctx, "system", ch, f.dave.ID, 0); err != nil {
			t.Fatal(err)
		}
	})

	// The list reads membership as GET and PATCH do (liveMembers): a
	// membership row that outlived a ban grants nothing.
	t.Run("a channel the person is banned from is not listed", func(t *testing.T) {
		later := now.Add(20 * time.Minute)
		if _, err := f.s.db.Exec("INSERT INTO channel_bans (channel_id, principal_id, created_by, created_at) VALUES (?, ?, NULL, 1)", ch, f.dave.ID); err != nil {
			t.Fatal(err)
		}
		member, err := f.s.IsChannelMember(ctx, ch, f.dave.ID)
		if err != nil || member {
			t.Fatalf("IsChannelMember while banned = %v, %v; want false", member, err)
		}
		list, err := f.s.ListChannelNotifications(ctx, f.cred, f.dave.ID, later)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Errorf("list while banned = %s, want none", wire(list))
		}
		if _, err := f.s.db.Exec("DELETE FROM channel_bans WHERE channel_id = ? AND principal_id = ?", ch, f.dave.ID); err != nil {
			t.Fatal(err)
		}
		list, err = f.s.ListChannelNotifications(ctx, f.cred, f.dave.ID, later)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 1 || list[0].ChannelID != ch {
			t.Errorf("list with the ban lifted = %s, want the channel again", wire(list))
		}
	})

	t.Run("another credential of the same person holds its own", func(t *testing.T) {
		desk := credentialOf(t, f.s, f.dave, "desk")
		list, err := f.s.ListChannelNotifications(ctx, desk, f.dave.ID, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 0 {
			t.Errorf("the desk sees the phone's settings: %s", wire(list))
		}
	})

	t.Run("back to the defaults deletes the row", func(t *testing.T) {
		got := patchChannel(t, f.s, f.cred, ch, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelDefault, Mute: schema.NotificationMuteOff}, now)
		if !got.IsDefault(now) {
			t.Errorf("got %s", wire(got))
		}
		var n int
		if err := f.s.db.QueryRow("SELECT COUNT(*) FROM channel_notification_settings WHERE credential_id = ? AND channel_id = ?", f.cred, ch).Scan(&n); err != nil || n != 0 {
			t.Errorf("%d rows (%v), want 0", n, err)
		}
	})

	t.Run("delete is idempotent", func(t *testing.T) {
		patchChannel(t, f.s, f.cred, ch, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll}, now)
		for range 2 {
			if err := f.s.DeleteChannelNotifications(ctx, f.cred, ch); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.s.DeleteChannelNotifications(ctx, f.cred, 987654); err != nil {
			t.Fatal(err)
		}
		got, err := f.s.GetChannelNotifications(ctx, f.cred, ch, now)
		if err != nil || !got.IsDefault(now) {
			t.Errorf("after delete %s (%v)", wire(got), err)
		}
	})

	t.Run("a revoked credential writes nothing", func(t *testing.T) {
		gone := credentialOf(t, f.s, f.dave, "gone")
		if err := f.s.RevokeCredential(ctx, "system", gone); err != nil {
			t.Fatal(err)
		}
		if _, err := f.s.PatchChannelNotifications(ctx, gone, ch, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll}, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("err = %v, want ErrNotFound", err)
		}
		if n := channelSettingsRows(t, f.s, gone); n != 0 {
			t.Errorf("%d rows for a revoked credential", n)
		}
	})

	t.Run("an invalid request is refused", func(t *testing.T) {
		if _, err := f.s.PatchChannelNotifications(ctx, f.cred, ch, schema.PatchChannelNotificationsRequestV1{}, now); err == nil {
			t.Error("an empty request was accepted")
		}
	})
}

// The limit counts the other channels whose settings still change something:
// a mute that has ended with the default level does not count, and a write
// to a channel that already has settings is not an addition.
func TestChannelNotificationSettingsLimit(t *testing.T) {
	f := newFeedFixture(t)
	ctx := context.Background()
	now := notificationsT0
	// Rows written directly: channel ids need no channel for the count, but
	// the table references channels, so the foreign key is switched off for
	// the fill.
	conn, err := f.s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		t.Fatal(err)
	}
	for i := range schema.MaxChannelNotificationSettings {
		if _, err := conn.ExecContext(ctx,
			`INSERT INTO channel_notification_settings (credential_id, channel_id, level, muted, muted_until, updated_at) VALUES (?, ?, 'all', 0, NULL, 0)`,
			f.cred, 100000+i); err != nil {
			t.Fatal(err)
		}
	}
	// One ended mute, which does not count.
	if _, err := conn.ExecContext(ctx,
		`INSERT INTO channel_notification_settings (credential_id, channel_id, level, muted, muted_until, updated_at) VALUES (?, 99999, 'default', 1, ?, 0)`,
		f.cred, now.Add(-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PatchChannelNotifications(ctx, f.cred, f.ch.ID, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll}, now); !errors.Is(err, ErrChannelNotificationsLimit) {
		t.Fatalf("one over the limit: err = %v, want ErrChannelNotificationsLimit", err)
	}
	// Returning to the defaults is never refused.
	if _, err := f.s.PatchChannelNotifications(ctx, f.cred, f.ch.ID, schema.PatchChannelNotificationsRequestV1{Mute: schema.NotificationMuteOff}, now); err != nil {
		t.Fatalf("a write that ends at the defaults: %v", err)
	}
	// Freeing one makes room.
	if err := f.s.DeleteChannelNotifications(ctx, f.cred, 100000); err != nil {
		t.Fatal(err)
	}
	patchChannel(t, f.s, f.cred, f.ch.ID, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll}, now)
	// And a write to a channel that has settings is not an addition.
	patchChannel(t, f.s, f.cred, f.ch.ID, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelOff}, now)
}

// The settings end with the credential, wherever the preferences do.
func TestChannelNotificationSettingsEndWithTheCredential(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		do   func(t *testing.T, f *feedFixture) error
	}{
		{"sign out", func(t *testing.T, f *feedFixture) error {
			return f.s.RevokeOwnCredential(ctx, "principal:test", f.cred)
		}},
		{"operator revoke", func(t *testing.T, f *feedFixture) error { return f.s.RevokeCredential(ctx, "system", f.cred) }},
		{"revoke all", func(t *testing.T, f *feedFixture) error {
			_, err := f.s.RevokeAllCredentials(ctx, "principal:test", f.dave.ID)
			return err
		}},
		{"restore", func(t *testing.T, f *feedFixture) error {
			_, err := f.s.InvalidateRestored(ctx, time.Now())
			return err
		}},
		{"the sweep, for a generation-dead credential", func(t *testing.T, f *feedFixture) error {
			if _, err := f.s.db.Exec("UPDATE principals SET auth_generation = auth_generation + 1 WHERE id = ?", f.dave.ID); err != nil {
				return err
			}
			_, err := f.s.SweepSessions(ctx, time.Now(), time.Minute, time.Hour)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newFeedFixture(t)
			patchChannel(t, f.s, f.cred, f.ch.ID, schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll, Mute: schema.NotificationMuteIndefinite}, notificationsT0)
			if err := tt.do(t, f); err != nil {
				t.Fatal(err)
			}
			if n := channelSettingsRows(t, f.s, f.cred); n != 0 {
				t.Errorf("%d rows remain", n)
			}
		})
	}
}

// setPostedAt moves a message's post time, which is what a timed mute is
// decided against. The store stamps a post with the wall clock and a trigger
// keeps it, so this test database drops the trigger first.
func (f *feedFixture) setPostedAt(t *testing.T, id int64, at time.Time) {
	t.Helper()
	if _, err := f.s.db.Exec("DROP TRIGGER IF EXISTS messages_only_body_changes"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec("UPDATE messages SET created_at = ? WHERE id = ?", at.UnixMilli(), id); err != nil {
		t.Fatal(err)
	}
}

// The feed applies the one rule (issue #1831): the channel's level over the
// global policy, mutes over both, and a timed mute decided at each message's
// post time.
func TestPendingNotificationsChannelLevels(t *testing.T) {
	f := newFeedFixture(t)
	ctx := context.Background()
	if _, err := f.s.AddChannelMember(ctx, "system", f.other.ID, f.dave.ID, 0); err != nil {
		t.Fatal(err)
	}
	t0 := notificationsT0
	m := map[string]int64{}
	m["plain"] = f.post(t, f.ch.ID, f.frank, "hello there")
	m["mention"] = f.post(t, f.ch.ID, f.frank, "ping @dave")
	m["whisper"] = f.whisper(t, f.erin, "psst", f.dave)
	m["hiddenWhisper"] = f.whisper(t, f.erin, "psst @dave", f.frank)
	m["otherPlain"] = f.post(t, f.other.ID, f.frank, "elsewhere")
	m["otherMention"] = f.post(t, f.other.ID, f.frank, "elsewhere @dave")
	for i, name := range []string{"plain", "mention", "whisper", "hiddenWhisper", "otherPlain", "otherMention"} {
		f.setPostedAt(t, m[name], t0.Add(time.Duration(i)*time.Minute))
	}
	// Two more in the other channel, an hour on.
	m["laterPlain"] = f.post(t, f.other.ID, f.frank, "later")
	f.setPostedAt(t, m["laterPlain"], t0.Add(2*time.Hour))
	k := func(name string, kind schema.NotificationKind) string { return fmt.Sprintf("%d:%s", m[name], kind) }
	level := func(l schema.NotificationLevel) schema.PatchChannelNotificationsRequestV1 {
		return schema.PatchChannelNotificationsRequestV1{Level: l, Mute: schema.NotificationMuteOff}
	}

	tests := []struct {
		name   string
		policy schema.NotificationPolicy
		muted  []int64
		ch     schema.PatchChannelNotificationsRequestV1 // f.ch's settings
		other  schema.PatchChannelNotificationsRequestV1 // f.other's settings
		at     time.Time                                 // when the settings are written
		want   []string
	}{
		{"global off, a channel on all", schema.NotificationPolicyOff, nil,
			level(schema.NotificationLevelDefault), level(schema.NotificationLevelAll), t0,
			[]string{k("otherPlain", "message"), k("otherMention", "mention"), k("laterPlain", "message")}},
		{"global off, a channel on mentions", schema.NotificationPolicyOff, nil,
			level(schema.NotificationLevelMentions), level(schema.NotificationLevelDefault), t0,
			[]string{k("mention", "mention"), k("whisper", "whisper")}},
		{"global all, a channel off", schema.NotificationPolicyAll, nil,
			level(schema.NotificationLevelOff), level(schema.NotificationLevelDefault), t0,
			[]string{k("otherPlain", "message"), k("otherMention", "mention"), k("laterPlain", "message")}},
		{"global all, a channel on mentions", schema.NotificationPolicyAll, nil,
			level(schema.NotificationLevelMentions), level(schema.NotificationLevelDefault), t0,
			[]string{k("mention", "mention"), k("whisper", "whisper"), k("otherPlain", "message"), k("otherMention", "mention"), k("laterPlain", "message")}},
		{"the legacy list wins over a level of all", schema.NotificationPolicyAll, []int64{f.other.ID},
			level(schema.NotificationLevelDefault), level(schema.NotificationLevelAll), t0,
			[]string{k("plain", "message"), k("mention", "mention"), k("whisper", "whisper")}},
		{"an indefinite mute wins over a level of all", schema.NotificationPolicyAll, nil,
			level(schema.NotificationLevelDefault), schema.PatchChannelNotificationsRequestV1{Level: schema.NotificationLevelAll, Mute: schema.NotificationMuteIndefinite}, t0,
			[]string{k("plain", "message"), k("mention", "mention"), k("whisper", "whisper")}},
		{"a timed mute hides what was posted while it ran, not what came after", schema.NotificationPolicyAll, nil,
			level(schema.NotificationLevelDefault), schema.PatchChannelNotificationsRequestV1{Mute: schema.NotificationMute1h}, t0,
			[]string{k("plain", "message"), k("mention", "mention"), k("whisper", "whisper"), k("laterPlain", "message")}},
		{"a timed mute that ended before the posts hides nothing", schema.NotificationPolicyAll, nil,
			level(schema.NotificationLevelDefault), schema.PatchChannelNotificationsRequestV1{Mute: schema.NotificationMute15m}, t0.Add(-time.Hour),
			[]string{k("plain", "message"), k("mention", "mention"), k("whisper", "whisper"), k("otherPlain", "message"), k("otherMention", "mention"), k("laterPlain", "message")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.policy(t, tt.policy, false, tt.muted...)
			patchChannel(t, f.s, f.cred, f.ch.ID, tt.ch, tt.at)
			patchChannel(t, f.s, f.cred, f.other.ID, tt.other, tt.at)
			if got := idKinds(f.feed(t, 0)); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("v1 feed = %v\nwant      %v", got, tt.want)
			}
			page, _, err := f.s.ListPendingNotificationsV2(ctx, f.reader, f.cred, PendingNotificationPosition{At: math.MinInt64}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, s := range page.Summaries {
				got = append(got, fmt.Sprintf("%d:%s", s.MessageID, s.Kind))
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("v2 feed = %v\nwant      %v", got, tt.want)
			}
		})
	}

	t.Run("an old-shape PUT after a new-shape PATCH keeps the channel settings", func(t *testing.T) {
		patchChannel(t, f.s, f.cred, f.other.ID, level(schema.NotificationLevelAll), t0)
		patchChannel(t, f.s, f.cred, f.ch.ID, level(schema.NotificationLevelOff), t0)
		// A client that knows only policy and muted saves its preferences.
		f.policy(t, schema.NotificationPolicyMentions, false)
		got, err := f.s.GetChannelNotifications(ctx, f.cred, f.other.ID, t0)
		if err != nil || got.Level != schema.NotificationLevelAll {
			t.Errorf("after the PUT %s (%v), want level all kept", wire(got), err)
		}
		want := []string{k("otherPlain", "message"), k("otherMention", "mention"), k("laterPlain", "message")}
		if got := idKinds(f.feed(t, 0)); !reflect.DeepEqual(got, want) {
			t.Errorf("feed = %v\nwant   %v", got, want)
		}
	})
}
