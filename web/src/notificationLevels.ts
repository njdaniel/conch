// The one rule of channel notifications (issue #1831): whether a message
// alerts, given the global policy, the legacy muted list, the channel's own
// settings and the time the message was posted. It is pkg/schema's
// ChannelNotificationAlerts, written again here and held to the same golden
// table, pkg/schema/testdata/rules/notification-levels.json
// (notificationLevels.golden.test.ts), so the browser, the pending feed and
// the push sender decide alike.
//
// A timed mute is decided at the message's post time, by the server's clock:
// the browser passes the message's created_at, never its own clock.
import type { ChannelNotificationsV1, NotificationKind, NotificationLevel, NotificationPolicy } from './schema/generated';

// What a channel with no settings has.
export function defaultChannelNotifications(channel: number): ChannelNotificationsV1 {
  return { channel_id: channel, level: 'default', muted: false };
}

// mutedAt reports whether the settings mute the channel at the instant at
// (milliseconds): muted, with no end or an end still after it. A mute ends at
// muted_until exactly.
export function mutedAt(channel: ChannelNotificationsV1, at: number): boolean {
  if (!channel.muted) return false;
  if (channel.muted_until === undefined) return true;
  return at < Date.parse(channel.muted_until);
}

// channelPolicy is the policy that decides for one channel's message: off
// when the channel is muted (the legacy list or its own mute at that time),
// the channel's level when it is not default, else the global policy.
export function channelPolicy(global: NotificationPolicy, legacyMuted: boolean, channel: ChannelNotificationsV1, at: number): NotificationPolicy {
  if (legacyMuted || mutedAt(channel, at)) return 'off';
  const level: NotificationLevel = channel.level;
  return level === 'default' ? global : level;
}

// policyAlerts is the mention rule under a policy: all, everything; mentions,
// everything but a plain message; off, nothing.
export function policyAlerts(policy: NotificationPolicy, kind: NotificationKind): boolean {
  if (policy === 'all') return true;
  if (policy === 'mentions') return kind !== 'message';
  return false;
}

export function channelAlerts(global: NotificationPolicy, legacyMuted: boolean, channel: ChannelNotificationsV1, at: number, kind: NotificationKind): boolean {
  return policyAlerts(channelPolicy(global, legacyMuted, channel, at), kind);
}
