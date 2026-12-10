package schema

import (
	"errors"
	"fmt"
	"time"
)

// Channel notification settings (issue #1831): a notification level per
// channel and a mute that ends on its own. They sit beside the preferences of
// notification.go and never inside them.
//
//	GET    /v1/notifications/channels               -> ListChannelNotificationsResponseV1
//	GET    /v1/notifications/channels/{channel_id}  -> ChannelNotificationsV1
//	PATCH  /v1/notifications/channels/{channel_id}  -> ChannelNotificationsV1
//	DELETE /v1/notifications/channels/{channel_id}  -> 204 (idempotent)
//
// Like the preferences they belong to one credential, which is one sign-in,
// and no route takes an owner, so no caller can name another's. A channel the
// caller is not a member of is the uniform channel_not_found, for GET and
// PATCH alike; DELETE is 204 for any channel and says nothing.
//
// Why a sub-resource and not new fields on NotificationPreferencesV1: PUT
// /v1/notifications/preferences replaces the whole object, so a client that
// knows only policy and muted would erase any field it did not send. Here the
// settings of each channel have routes of their own, which such a client
// never calls, and the PUT rule stays as documented. The legacy muted list is
// untouched by these routes and they by it: a channel in it is muted however
// its settings here read, and for as long as it stays in the list.
//
// One rule decides, everywhere (ChannelNotificationAlerts): the browser, the
// pending feed and the Web Push sender. Its golden table is
// testdata/rules/notification-levels.json, which a Go test and a TypeScript
// test both read.
//
// These are new types; nothing published changes (additive, no version bump).
// They are REST bodies, versioned by the V1 type suffix, and carry no
// schema-name field.

// MaxChannelNotificationSettings is how many channels' settings one
// credential may hold. A PATCH that would add one more is refused with
// ErrorCodeChannelNotificationsLimitReached; one for a channel that already
// has settings is not an addition. Settings that have returned to the
// defaults (level default, not muted, or a mute that has ended) are not held.
const MaxChannelNotificationSettings = 1000

// ErrorCodeChannelNotificationsLimitReached (HTTP 409): the caller's sign-in
// already holds settings for MaxChannelNotificationSettings channels.
const ErrorCodeChannelNotificationsLimitReached = "channel_notifications_limit_reached"

// NotificationLevel is a channel's own notification level. It is the global
// policy's vocabulary (NotificationPolicy) plus default, which follows the
// global policy. The vocabulary is closed.
type NotificationLevel string

const (
	// NotificationLevelDefault: the channel follows the global policy. It is
	// what a channel with no settings has.
	NotificationLevelDefault NotificationLevel = "default"
	// NotificationLevelOff: nothing from this channel.
	NotificationLevelOff NotificationLevel = "off"
	// NotificationLevelMentions: a mention or a whisper, as the global
	// policy "mentions".
	NotificationLevelMentions NotificationLevel = "mentions"
	// NotificationLevelAll: every message, as the global policy "all".
	NotificationLevelAll NotificationLevel = "all"
)

// Valid reports whether l is a recognized level.
func (l NotificationLevel) Valid() bool {
	switch l {
	case NotificationLevelDefault, NotificationLevelOff, NotificationLevelMentions, NotificationLevelAll:
		return true
	default:
		return false
	}
}

// NotificationMute is what a PATCH does to a channel's mute: lift it, or mute
// for a fixed length from the server's clock at the request, or until it is
// lifted. The lengths are the ones a client offers; the vocabulary is closed.
type NotificationMute string

const (
	// NotificationMuteOff lifts the mute.
	NotificationMuteOff NotificationMute = "off"
	// NotificationMute15m mutes for 15 minutes.
	NotificationMute15m NotificationMute = "15m"
	// NotificationMute1h mutes for one hour.
	NotificationMute1h NotificationMute = "1h"
	// NotificationMute3h mutes for three hours.
	NotificationMute3h NotificationMute = "3h"
	// NotificationMute8h mutes for eight hours.
	NotificationMute8h NotificationMute = "8h"
	// NotificationMute24h mutes for 24 hours.
	NotificationMute24h NotificationMute = "24h"
	// NotificationMuteIndefinite mutes until the mute is lifted.
	NotificationMuteIndefinite NotificationMute = "indefinite"
)

// Valid reports whether m is a recognized mute.
func (m NotificationMute) Valid() bool {
	switch m {
	case NotificationMuteOff, NotificationMute15m, NotificationMute1h, NotificationMute3h,
		NotificationMute8h, NotificationMute24h, NotificationMuteIndefinite:
		return true
	default:
		return false
	}
}

// Duration is how long a timed mute lasts: positive for the five lengths, and
// zero for off and indefinite, which have no end.
func (m NotificationMute) Duration() time.Duration {
	switch m {
	case NotificationMute15m:
		return 15 * time.Minute
	case NotificationMute1h:
		return time.Hour
	case NotificationMute3h:
		return 3 * time.Hour
	case NotificationMute8h:
		return 8 * time.Hour
	case NotificationMute24h:
		return 24 * time.Hour
	default:
		return 0
	}
}

// ChannelNotificationsV1 is one channel's notification settings for the
// calling sign-in: the response to GET and PATCH
// /v1/notifications/channels/{channel_id}, and an entry of the list.
//
// Level is always present; default means the global policy decides. Muted
// says whether this channel is muted by these settings at the time of the
// answer, by the server's clock; MutedUntil is when that mute ends, and is
// absent for a mute with no end and whenever Muted is false. A mute whose end
// has passed is answered as not muted. The legacy muted list of
// NotificationPreferencesV1 is not reflected here.
type ChannelNotificationsV1 struct {
	ChannelID  int64             `json:"channel_id"`
	Level      NotificationLevel `json:"level"`
	Muted      bool              `json:"muted"`
	MutedUntil *Timestamp        `json:"muted_until,omitempty"`
}

// DefaultChannelNotifications is what a channel has before any settings are
// written: level default and not muted.
func DefaultChannelNotifications(channelID int64) ChannelNotificationsV1 {
	return ChannelNotificationsV1{ChannelID: channelID, Level: NotificationLevelDefault}
}

// Validate reports whether the settings are well-formed: a positive channel
// id, a known level, and an end only on a mute.
func (c ChannelNotificationsV1) Validate() error {
	if c.ChannelID <= 0 {
		return errors.New("schema: channel notifications channel_id must be positive")
	}
	if !c.Level.Valid() {
		return errors.New("schema: channel notifications level is not one of default, off, mentions, all")
	}
	if c.MutedUntil != nil && !c.Muted {
		return errors.New("schema: channel notifications muted_until is only for a muted channel")
	}
	if c.MutedUntil != nil && c.MutedUntil.IsZero() {
		return errors.New("schema: channel notifications muted_until must be a time when present")
	}
	return nil
}

// MutedAt reports whether these settings mute the channel at now: muted, with
// no end or with an end still after now. A mute ends at MutedUntil exactly.
func (c ChannelNotificationsV1) MutedAt(now time.Time) bool {
	if !c.Muted {
		return false
	}
	return c.MutedUntil == nil || now.Before(c.MutedUntil.Time())
}

// IsDefault reports whether the settings, at now, change nothing: level
// default and not muted then. Such settings are not stored.
func (c ChannelNotificationsV1) IsDefault(now time.Time) bool {
	return c.Level == NotificationLevelDefault && !c.MutedAt(now)
}

// At returns the settings as answered at now: a mute that has ended is
// answered as not muted, with no end.
func (c ChannelNotificationsV1) At(now time.Time) ChannelNotificationsV1 {
	if !c.MutedAt(now) {
		c.Muted, c.MutedUntil = false, nil
	}
	return c
}

// PatchChannelNotificationsRequestV1 is the body of PATCH
// /v1/notifications/channels/{channel_id}. Each field is optional and one
// left out is kept as it is, so a client may change the level without
// touching a running mute, and the reverse. At least one is required.
//
// Mute sets the mute from the server's clock when the request is handled: a
// length starts again from then, so sending 1h on a channel muted for 8h
// leaves it muted for 1h.
type PatchChannelNotificationsRequestV1 struct {
	Level NotificationLevel `json:"level,omitempty"`
	Mute  NotificationMute  `json:"mute,omitempty"`
}

// Validate reports whether the request is well-formed: at least one field,
// and each that is present known.
func (r PatchChannelNotificationsRequestV1) Validate() error {
	if r.Level == "" && r.Mute == "" {
		return errors.New("schema: channel notifications request must set level, mute or both")
	}
	if r.Level != "" && !r.Level.Valid() {
		// The client's value is not repeated: a refusal is logged and sent
		// back.
		return errors.New("schema: channel notifications level is not one of default, off, mentions, all")
	}
	if r.Mute != "" && !r.Mute.Valid() {
		return errors.New("schema: channel notifications mute is not one of off, 15m, 1h, 3h, 8h, 24h, indefinite")
	}
	return nil
}

// Apply returns current with the request applied at now (the server's
// clock). The caller has validated the request.
func (r PatchChannelNotificationsRequestV1) Apply(current ChannelNotificationsV1, now time.Time) ChannelNotificationsV1 {
	next := current.At(now)
	if r.Level != "" {
		next.Level = r.Level
	}
	switch r.Mute {
	case "":
		// Left out: the mute stays as it is.
	case NotificationMuteOff:
		next.Muted, next.MutedUntil = false, nil
	case NotificationMuteIndefinite:
		next.Muted, next.MutedUntil = true, nil
	default:
		end := NewTimestamp(now.Add(r.Mute.Duration()))
		next.Muted, next.MutedUntil = true, &end
	}
	return next
}

// ListChannelNotificationsResponseV1 is the response to GET
// /v1/notifications/channels: the settings of every channel the caller is a
// member of now that are not the defaults at the time of the answer,
// ascending by channel id, never null, and the most a sign-in may hold.
type ListChannelNotificationsResponseV1 struct {
	Channels []ChannelNotificationsV1 `json:"channels"`
	Limit    int                      `json:"limit"`
}

// Validate reports whether the list is well-formed: present, within Limit,
// each entry valid and not the defaults' answer, and strictly ascending by
// channel id.
func (r ListChannelNotificationsResponseV1) Validate() error {
	if r.Channels == nil {
		return errors.New("schema: channel notifications must be a list, not null or missing")
	}
	if r.Limit <= 0 {
		return errors.New("schema: channel notifications limit must be positive")
	}
	if len(r.Channels) > r.Limit {
		return fmt.Errorf("schema: channel notifications holds %d entries, over its limit %d", len(r.Channels), r.Limit)
	}
	last := int64(0)
	for i, c := range r.Channels {
		if err := c.Validate(); err != nil {
			return fmt.Errorf("schema: channel notifications[%d]: %w", i, err)
		}
		if c.Level == NotificationLevelDefault && !c.Muted {
			return fmt.Errorf("schema: channel notifications[%d] holds only the defaults", i)
		}
		if c.ChannelID <= last {
			return fmt.Errorf("schema: channel notifications[%d] is not in ascending channel_id", i)
		}
		last = c.ChannelID
	}
	return nil
}

// ChannelNotificationPolicy is the policy that decides for one channel's
// message: off when the channel is muted, by the legacy muted list
// (legacyMuted) or by its settings at the time the message was posted (at,
// the server's clock); otherwise the channel's level when it is not default;
// otherwise the global policy.
func ChannelNotificationPolicy(global NotificationPolicy, legacyMuted bool, channel ChannelNotificationsV1, at time.Time) NotificationPolicy {
	if legacyMuted || channel.MutedAt(at) {
		return NotificationPolicyOff
	}
	switch channel.Level {
	case NotificationLevelOff:
		return NotificationPolicyOff
	case NotificationLevelMentions:
		return NotificationPolicyMentions
	case NotificationLevelAll:
		return NotificationPolicyAll
	default:
		return global
	}
}

// NotificationPolicyAlerts is the mention rule under a policy: all admits
// every kind, mentions every kind but a plain message (a mention, a whisper
// to the reader or a direct message), and off, or a policy this code does not
// know, nothing.
func NotificationPolicyAlerts(policy NotificationPolicy, kind NotificationKind) bool {
	switch policy {
	case NotificationPolicyAll:
		return true
	case NotificationPolicyMentions:
		return kind != NotificationKindMessage
	default:
		return false
	}
}

// ChannelNotificationAlerts is the one rule of issue #1831: whether a message
// of this kind, posted at at in a channel, alerts a sign-in with this global
// policy, legacy mute and channel settings. It is ChannelNotificationPolicy
// then NotificationPolicyAlerts. It runs after the audience filter, never
// instead of it: it decides only among messages the reader may already see.
func ChannelNotificationAlerts(global NotificationPolicy, legacyMuted bool, channel ChannelNotificationsV1, at time.Time, kind NotificationKind) bool {
	return NotificationPolicyAlerts(ChannelNotificationPolicy(global, legacyMuted, channel, at), kind)
}
