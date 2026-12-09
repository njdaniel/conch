package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/njdaniel/conch/pkg/schema"
)

// Channel notification settings (issue #1831): a level per channel and a mute
// that ends on its own, per credential, as the preferences of notifications.go
// are. They are rows of their own, never fields of the preferences, so PUT
// /v1/notifications/preferences, which replaces the whole preference object,
// cannot touch them.
//
// No row means schema.DefaultChannelNotifications. A row is kept only while
// it changes something: a write that leaves a channel at the defaults deletes
// its row, and a mute that has ended is answered as none (the row may stay,
// with its level, until the next write). The rows end with the credential:
// endCredentialNotificationsTx and sweepNotificationPreferencesTx delete them
// with the preferences.
//
// Membership is the handler's to check before a write; a read here returns
// what is stored. The feed and the push sender apply the settings only to
// messages the reader may already see, so a row for a channel the reader has
// left changes nothing.

// ErrChannelNotificationsLimit is returned by PatchChannelNotifications when
// the credential already holds schema.MaxChannelNotificationSettings rows
// that are not the defaults and the write would add one more.
var ErrChannelNotificationsLimit = errors.New("store: channel notification settings limit reached")

// channelNotificationColumns is the select list scanChannelNotifications
// reads, in order.
const channelNotificationColumns = `channel_id, level, muted, muted_until`

func scanChannelNotifications(row interface{ Scan(...any) error }) (schema.ChannelNotificationsV1, error) {
	var c schema.ChannelNotificationsV1
	var level string
	var muted int
	var until sql.NullInt64
	if err := row.Scan(&c.ChannelID, &level, &muted, &until); err != nil {
		return c, err
	}
	c.Level = schema.NotificationLevel(level)
	c.Muted = muted == 1
	if c.Muted && until.Valid {
		end := schema.NewTimestamp(time.UnixMilli(until.Int64))
		c.MutedUntil = &end
	}
	return c, nil
}

// GetChannelNotifications returns the settings credentialID holds for
// channelID as they are at now: the defaults when it holds none, and a mute
// that has ended answered as none.
func (s *Store) GetChannelNotifications(ctx context.Context, credentialID, channelID int64, now time.Time) (schema.ChannelNotificationsV1, error) {
	c, err := channelNotificationsOf(ctx, s.db, credentialID, channelID)
	if err != nil {
		return c, err
	}
	return c.At(now), nil
}

// channelNotificationsOf returns the settings credentialID holds for
// channelID as stored, with a mute's end as written: the caller decides at
// which time to read it. No row is the defaults.
func channelNotificationsOf(ctx context.Context, q execer, credentialID, channelID int64) (schema.ChannelNotificationsV1, error) {
	c, err := scanChannelNotifications(q.QueryRowContext(ctx,
		`SELECT `+channelNotificationColumns+` FROM channel_notification_settings WHERE credential_id = ? AND channel_id = ?`,
		credentialID, channelID))
	if errors.Is(err, sql.ErrNoRows) {
		return schema.DefaultChannelNotifications(channelID), nil
	}
	if err != nil {
		return c, fmt.Errorf("store: read channel notification settings of credential %d: %w", credentialID, err)
	}
	return c, nil
}

// allChannelNotificationsOf returns every row credentialID holds, as stored,
// by channel id. The pending feed reads it once per request and decides each
// message's mute at the time it was posted.
func allChannelNotificationsOf(ctx context.Context, q execer, credentialID int64) (map[int64]schema.ChannelNotificationsV1, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+channelNotificationColumns+` FROM channel_notification_settings WHERE credential_id = ?`, credentialID)
	if err != nil {
		return nil, fmt.Errorf("store: read channel notification settings of credential %d: %w", credentialID, err)
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]schema.ChannelNotificationsV1{}
	for rows.Next() {
		c, err := scanChannelNotifications(rows)
		if err != nil {
			return nil, fmt.Errorf("store: read channel notification settings of credential %d: %w", credentialID, err)
		}
		out[c.ChannelID] = c
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: read channel notification settings of credential %d: %w", credentialID, err)
	}
	return out, nil
}

// ListChannelNotifications returns the settings credentialID holds that are
// not the defaults at now, for the channels principalID is a member of now,
// ascending by channel id, never nil. Membership is liveMembers, as for every
// read, so a channel the principal has left or is banned from is not listed,
// though its row stays until the credential ends.
func (s *Store) ListChannelNotifications(ctx context.Context, credentialID, principalID int64, now time.Time) ([]schema.ChannelNotificationsV1, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.channel_id, s.level, s.muted, s.muted_until FROM channel_notification_settings s
		 JOIN `+liveMembers+` m ON m.channel_id = s.channel_id AND m.principal_id = ?
		 WHERE s.credential_id = ? ORDER BY s.channel_id`, principalID, credentialID)
	if err != nil {
		return nil, fmt.Errorf("store: list channel notification settings of credential %d: %w", credentialID, err)
	}
	defer func() { _ = rows.Close() }()
	out := []schema.ChannelNotificationsV1{}
	for rows.Next() {
		c, err := scanChannelNotifications(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list channel notification settings of credential %d: %w", credentialID, err)
		}
		if !c.IsDefault(now) {
			out = append(out, c.At(now))
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: list channel notification settings of credential %d: %w", credentialID, err)
	}
	return out, nil
}

// PatchChannelNotifications applies req to the settings credentialID holds
// for channelID, at now (the server's clock), and returns them as answered at
// now. Settings that end at the defaults are deleted; any others are written,
// unless the credential already holds schema.MaxChannelNotificationSettings
// other channels' settings that are not the defaults at now, which is
// ErrChannelNotificationsLimit. It writes only for a live credential: one
// revoked meanwhile is ErrNotFound, as PutNotificationPreferences has it.
// The caller has checked that the credential's principal may read the
// channel, and has validated req.
func (s *Store) PatchChannelNotifications(ctx context.Context, credentialID, channelID int64, req schema.PatchChannelNotificationsRequestV1, now time.Time) (schema.ChannelNotificationsV1, error) {
	if err := req.Validate(); err != nil {
		return schema.ChannelNotificationsV1{}, err
	}
	var next schema.ChannelNotificationsV1
	err := s.withImmediateTx(ctx, func(tx execer) error {
		var live int
		switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM credentials WHERE id = ? AND revoked_at IS NULL`, credentialID).Scan(&live); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrNotFound
		case err != nil:
			return fmt.Errorf("store: write channel notification settings of credential %d: %w", credentialID, err)
		}
		current, err := channelNotificationsOf(ctx, tx, credentialID, channelID)
		if err != nil {
			return err
		}
		next = req.Apply(current, now)
		if next.IsDefault(now) {
			if _, err := tx.ExecContext(ctx,
				`DELETE FROM channel_notification_settings WHERE credential_id = ? AND channel_id = ?`, credentialID, channelID); err != nil {
				return fmt.Errorf("store: write channel notification settings of credential %d: %w", credentialID, err)
			}
			return nil
		}
		// Count the other channels' settings that still change something
		// now: a mute that has ended with a default level is not one.
		var held int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM channel_notification_settings
			 WHERE credential_id = ?1 AND channel_id <> ?2
			   AND (level <> 'default' OR (muted = 1 AND (muted_until IS NULL OR muted_until > ?3)))`,
			credentialID, channelID, now.UnixMilli()).Scan(&held); err != nil {
			return fmt.Errorf("store: write channel notification settings of credential %d: %w", credentialID, err)
		}
		if held >= schema.MaxChannelNotificationSettings {
			return ErrChannelNotificationsLimit
		}
		var until sql.NullInt64
		if next.MutedUntil != nil {
			until = sql.NullInt64{Int64: next.MutedUntil.Time().UnixMilli(), Valid: true}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO channel_notification_settings (credential_id, channel_id, level, muted, muted_until, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?)
			 ON CONFLICT (credential_id, channel_id) DO UPDATE SET
			     level = excluded.level, muted = excluded.muted,
			     muted_until = excluded.muted_until, updated_at = excluded.updated_at`,
			credentialID, channelID, string(next.Level), boolInt(next.Muted), until, now.UnixMilli()); err != nil {
			return fmt.Errorf("store: write channel notification settings of credential %d: %w", credentialID, err)
		}
		return nil
	})
	if err != nil {
		return schema.ChannelNotificationsV1{}, err
	}
	return next.At(now), nil
}

// DeleteChannelNotifications returns channelID to the defaults for
// credentialID. It is idempotent: a channel with no settings, or one the
// credential's principal cannot see, is not an error and changes nothing.
func (s *Store) DeleteChannelNotifications(ctx context.Context, credentialID, channelID int64) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM channel_notification_settings WHERE credential_id = ? AND channel_id = ?`, credentialID, channelID); err != nil {
		return fmt.Errorf("store: delete channel notification settings of credential %d: %w", credentialID, err)
	}
	return nil
}

// endCredentialChannelNotificationsTx deletes every channel's settings of
// credentialID, in the caller's transaction. endCredentialNotificationsTx
// calls it, so they end wherever the preferences do.
func endCredentialChannelNotificationsTx(ctx context.Context, tx execer, credentialID int64) error {
	// Before migration 70 there is no table, and so nothing to end (an older
	// migration's Go step revokes through these helpers).
	exists, err := tableExistsTx(ctx, tx, "channel_notification_settings")
	if err != nil || !exists {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_notification_settings WHERE credential_id = ?`, credentialID); err != nil {
		return fmt.Errorf("store: remove channel notification settings of credential %d: %w", credentialID, err)
	}
	return nil
}
