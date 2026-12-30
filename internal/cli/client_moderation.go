package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/njdaniel/conch/pkg/schema"
)

func moderationTarget(channel string, id int64) (string, error) {
	if channel == "" || id <= 0 {
		return "", errors.New("cli: moderation needs a channel and a positive id")
	}
	return strconv.FormatInt(id, 10), nil
}

// KickVoiceParticipant removes a principal from the channel's current voice
// rooms. It does not change membership and the principal may rejoin.
func (c *Client) KickVoiceParticipant(ctx context.Context, channel string, principalID int64) error {
	id, err := moderationTarget(channel, principalID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v1", "channels", channel, "voice", "participants", id)
	return c.roundTrip(ctx, "remove voice participant", http.MethodDelete, endpoint, nil, nil)
}

// MuteInVoice mutes a principal's microphone in the channel's voice for
// everyone (docs/design/moderation.md §12). Repeating it is not an error. It
// is not the caller's own playback preference (SetVoicePreferences).
func (c *Client) MuteInVoice(ctx context.Context, channel string, principalID int64) error {
	id, err := moderationTarget(channel, principalID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v1", "channels", channel, "voice", "participants", id, "mute")
	return c.roundTrip(ctx, "mute in voice", http.MethodPut, endpoint, nil, &noContent{})
}

// UnmuteInVoice lifts a moderator's mute. Repeating it is not an error.
func (c *Client) UnmuteInVoice(ctx context.Context, channel string, principalID int64) error {
	id, err := moderationTarget(channel, principalID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v1", "channels", channel, "voice", "participants", id, "mute")
	return c.roundTrip(ctx, "unmute in voice", http.MethodDelete, endpoint, nil, &noContent{})
}

// ListChannelVoiceMutes returns one page of the channel's moderator mutes in
// principal id order: the first when after is 0, else the one after that id.
// A document that fails its own Validate is an error and is never shown.
func (c *Client) ListChannelVoiceMutes(ctx context.Context, channel string, after int64) (schema.ListChannelVoiceMutesResponseV1, error) {
	if channel == "" {
		return schema.ListChannelVoiceMutesResponseV1{}, errors.New("cli: voice mute channel must not be empty")
	}
	endpoint := c.resolve("v1", "channels", channel, "voice", "mutes")
	if after > 0 {
		query := endpoint.Query()
		query.Set("after", strconv.FormatInt(after, 10))
		endpoint.RawQuery = query.Encode()
	}
	var doc channelVoiceMutesDoc
	if err := c.roundTrip(ctx, "list voice mutes", http.MethodGet, endpoint, nil, &doc); err != nil {
		return schema.ListChannelVoiceMutesResponseV1{}, err
	}
	result := doc.ListChannelVoiceMutesResponseV1
	if err := result.Validate(); err != nil {
		return schema.ListChannelVoiceMutesResponseV1{}, fmt.Errorf("cli: invalid voice mute list: %w", err)
	}
	return result, nil
}

// ListChannelBans returns the channel's principal-id-ordered bans.
func (c *Client) ListChannelBans(ctx context.Context, channel string) (schema.ListChannelBansResponseV1, error) {
	if channel == "" {
		return schema.ListChannelBansResponseV1{}, errors.New("cli: ban channel must not be empty")
	}
	endpoint := c.resolve("v1", "channels", channel, "bans")
	var doc channelBansDoc
	if err := c.roundTrip(ctx, "list channel bans", http.MethodGet, endpoint, nil, &doc); err != nil {
		return schema.ListChannelBansResponseV1{}, err
	}
	result := doc.ListChannelBansResponseV1
	if err := result.Validate(); err != nil {
		return schema.ListChannelBansResponseV1{}, fmt.Errorf("cli: invalid channel ban list: %w", err)
	}
	return result, nil
}

// BanChannelMember bans a principal from a channel and removes its membership.
func (c *Client) BanChannelMember(ctx context.Context, channel string, principalID int64) error {
	id, err := moderationTarget(channel, principalID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v1", "channels", channel, "bans", id)
	return c.roundTrip(ctx, "ban channel member", http.MethodPut, endpoint, nil, nil)
}

// UnbanChannelMember lifts a channel ban without restoring membership.
func (c *Client) UnbanChannelMember(ctx context.Context, channel string, principalID int64) error {
	id, err := moderationTarget(channel, principalID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v1", "channels", channel, "bans", id)
	return c.roundTrip(ctx, "unban channel member", http.MethodDelete, endpoint, nil, nil)
}

// RemoveMessage replaces a visible message with a permanent tombstone.
func (c *Client) RemoveMessage(ctx context.Context, channel string, messageID int64) error {
	id, err := moderationTarget(channel, messageID)
	if err != nil {
		return err
	}
	endpoint := c.resolve("v2", "channels", channel, "messages", id)
	return c.roundTrip(ctx, "remove message", http.MethodDelete, endpoint, nil, nil)
}

// RemoveOwnMessage soft-removes the caller's own message through the author route.
func (c *Client) RemoveOwnMessage(ctx context.Context, channel string, messageID int64) error {
	id, err := moderationTarget(channel, messageID)
	if err != nil {
		return err
	}
	return c.roundTrip(ctx, "remove own message", http.MethodDelete, c.resolve("v2", "channels", channel, "messages", id, "own"), nil, nil)
}
