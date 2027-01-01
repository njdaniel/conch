// Notifications through UnifiedPush (#2866; docs/design/mobile-notifications
// .md §6.4 to §6.6): the decisions the app's JavaScript makes, as pure
// functions the unit tests run. The background path (the wake, the feed, the
// OS notification) is native, in push/ under the Kotlin package, because it
// runs when JavaScript does not; its own tests are push/core's.
//
// - What turning notifications on can do here: the server must have Web Push
//   on, the phone must have a UnifiedPush distributor (ntfy), and Android must
//   allow notifications (offerFor).
// - The server wakes nobody whose policy is off, and off is its default: on
//   turns it to mentions, and leaves every other preference as it is
//   (enablePreferences).
// - A tap never opens anything by itself. The native side answers what the
//   tapped notification was for, and whose; the app opens it only when that is
//   the account signed in now, and only after asking the server afresh
//   (tapAudience, tapDestination). Never another server or account.
import type { ChannelV0, DMConversationV1, NotificationPreferencesV1, PushConfigV1, PutNotificationPreferencesRequestV1 } from './schema/generated';

// What the OS answered to POST_NOTIFICATIONS (PermissionsAndroid's results).
export type NotificationPermission = 'granted' | 'denied' | 'never_ask_again';

export type PushOffer =
  // The server has no Web Push: nothing reaches the phone while the app is
  // closed (§6.6).
  | { readonly kind: 'server_off' }
  // The server could not be asked.
  | { readonly kind: 'unknown' }
  // No UnifiedPush distributor on the phone.
  | { readonly kind: 'no_distributor' }
  // Android does not let the app post notifications.
  | { readonly kind: 'denied' }
  | { readonly kind: 'ready'; readonly vapid: string };

const VAPID = /^[A-Za-z0-9_-]{87}$/;

// offerFor decides, in this order: the server, the phone's distributor, the
// OS permission. The server first, because with push off on the server
// nothing else matters and no permission should be asked.
export function offerFor(config: PushConfigV1 | null, distributors: number, permission: NotificationPermission | null): PushOffer {
  if (config === null) return { kind: 'unknown' };
  const vapid = config.vapid_public_key;
  if (!config.transports.includes('webpush') || vapid === undefined || !VAPID.test(vapid)) return { kind: 'server_off' };
  if (distributors < 1) return { kind: 'no_distributor' };
  if (permission !== null && permission !== 'granted') return { kind: 'denied' };
  return { kind: 'ready', vapid };
}

// enablePreferences is the PUT that turning notifications on needs, or null
// when the policy is already on. Only the policy changes, and only from off
// to mentions; mutes, preview (off by default: the minimal preview) and
// quiet_when_unreachable are kept as the person set them.
export function enablePreferences(prefs: NotificationPreferencesV1): PutNotificationPreferencesRequestV1 | null {
  if (prefs.policy !== 'off') return null;
  return { policy: 'mentions', muted: [...prefs.muted], preview: prefs.preview, quiet_when_unreachable: prefs.quiet_when_unreachable };
}

// The words of the settings screen. The no-distributor and server-off lines
// are the design's (§6.6); the denied line is the browser's (§6.4).
export const pushWords = {
  explain:
    'Get an alert for mentions, whispers, direct messages and missed calls while Conch is closed. Alerts say where and who, not what was said. ' +
    'While this is on, this phone keeps your sign-in, encrypted with a key Android holds, so it can check for new messages when woken. Signing out removes it.',
  server_off:
    "This server can't reach your phone while the app is closed. Your mention and mute settings still apply when the app is open, and you'll see new messages when you open it.",
  unknown: 'Could not ask the server whether it can send notifications. Try again.',
  no_distributor:
    'Notifications need ntfy, or another UnifiedPush app, installed on this phone. Conch does not use Google services. Install ntfy from F-Droid or Google Play, open it once, then try again. Until then Conch works while it is open.',
  denied: 'Notifications are off for this app in Settings; alerts stay in the app.',
  pending: 'Asking ntfy for a push address…',
  on: 'Notifications are on.',
  off: 'Notifications are off.',
  refused: 'This server refused the push address. Notifications are off.',
  retry: 'Could not reach the server to finish turning notifications on. Open the app again later, or turn them off and on.',
  distributor_unregistered: 'ntfy stopped delivering to Conch. Turn notifications on again.',
  distributor_action_required: 'ntfy needs your attention: open ntfy, then turn notifications on again.',
  distributor_failed: 'ntfy could not register Conch. Try again.',
  preferences: 'Could not save your notification setting on the server. Try again.',
  operator: 'Notifications on this phone are for member sign-ins; operators get approvals through ntfy.',
} as const;

// stateLine turns the native side's state and reason into words.
export function stateLine(state: string, reason: string | null): string {
  if (state === 'on') return pushWords.on;
  if (state === 'pending') return pushWords.pending;
  if (state === 'off' || state === 'signed_out') return pushWords.off;
  if (state === 'denied') return pushWords.denied;
  switch (reason) {
    case 'no_distributor':
      return pushWords.no_distributor;
    case 'distributor_unregistered':
      return pushWords.distributor_unregistered;
    case 'distributor_action_required':
      return pushWords.distributor_action_required;
    case 'retry':
      return pushWords.retry;
    default:
      return reason !== null && reason.startsWith('distributor_') ? pushWords.distributor_failed : pushWords.refused;
  }
}

// ---- taps

// What the native side answers for a tapped notification: whose it is (the
// server and account it was fetched for) and where it points. It came from
// the app's own store under a random token, but it is read as untrusted: a
// malformed one is no tap.
export interface Tap {
  readonly origin: string;
  readonly principalId: number;
  readonly kind: 'channel' | 'direct';
  readonly contextId: number;
  // null for a missed call (#3338), which is no message: its tap is for the
  // conversation.
  readonly messageId: number | null;
}

function id(v: unknown): number | null {
  return typeof v === 'number' && Number.isSafeInteger(v) && v > 0 ? v : null;
}

export function readTap(raw: unknown): Tap | null {
  if (typeof raw !== 'object' || raw === null) return null;
  const r = raw as Record<string, unknown>;
  const principalId = id(r.principalId);
  const contextId = id(r.contextId);
  const messageId = id(r.messageId);
  if (typeof r.origin !== 'string' || r.origin === '' || principalId === null || contextId === null) return null;
  if (r.kind !== 'channel' && r.kind !== 'direct') return null;
  if (messageId === null && (r.kind === 'channel' || (r.messageId !== undefined && r.messageId !== null))) return null;
  return { origin: r.origin, principalId, kind: r.kind, contextId, messageId };
}

function sameOrigin(a: string, b: string): boolean {
  const norm = (s: string): string => s.trim().replace(/\/+$/, '').toLowerCase();
  return norm(a) !== '' && norm(a) === norm(b);
}

export interface Session {
  readonly origin: string;
  readonly principalId: number;
}

// tapAudience: 'mine' when the tap is for the server and account signed in
// now; 'signed_out' when nobody is; 'other' when it is another server's or
// another account's, which is never opened (the notification is discarded).
export type TapAudience = 'mine' | 'signed_out' | 'other';

export function tapAudience(tap: Tap, session: Session | null): TapAudience {
  if (session === null || session.principalId < 1) return 'signed_out';
  return sameOrigin(tap.origin, session.origin) && tap.principalId === session.principalId ? 'mine' : 'other';
}

export type TapDestination =
  // Open this channel: found by id in the server's fresh answer, by the name
  // the server gives now.
  | { readonly kind: 'channel'; readonly channel: ChannelV0 }
  // The channel is gone from the list: "You no longer have access to it."
  | { readonly kind: 'channel_lost' }
  // Open this conversation: a direct message's, or a missed call's (#3338).
  | { readonly kind: 'conversation'; readonly id: number }
  // The server does not show it to this person any more: it says so.
  | { readonly kind: 'conversation_lost' }
  // The person has hidden it since. A message or a ring brings a hidden
  // conversation back, so nothing came after: it says so.
  | { readonly kind: 'conversation_hidden' }
  // The fresh check says the credential is gone, or is another person's:
  // sign in again; the notification is discarded.
  | { readonly kind: 'sign_in' }
  // The server could not be asked: stay where the app is.
  | { readonly kind: 'unreachable' };

// Fresh authorization, asked after the tap: whoami, and then the channel list,
// or the conversation by its id. conversation is null when the server does not
// show it to this person.
export type Fresh =
  | { readonly kind: 'ok'; readonly principalId: number; readonly channels: readonly ChannelV0[] }
  | { readonly kind: 'conversation'; readonly principalId: number; readonly conversation: DMConversationV1 | null }
  | { readonly kind: 'unauthorized' }
  | { readonly kind: 'failed' };

export function tapDestination(tap: Tap, fresh: Fresh): TapDestination {
  if (fresh.kind === 'unauthorized') return { kind: 'sign_in' };
  if (fresh.kind === 'failed') return { kind: 'unreachable' };
  if (fresh.principalId !== tap.principalId) return { kind: 'sign_in' };
  if (fresh.kind === 'conversation') {
    const { conversation } = fresh;
    if (tap.kind !== 'direct' || conversation?.id !== tap.contextId) return { kind: 'conversation_lost' };
    return conversation.state === 'hidden' ? { kind: 'conversation_hidden' } : { kind: 'conversation', id: conversation.id };
  }
  if (tap.kind !== 'channel') return { kind: 'conversation_lost' };
  const channel = fresh.channels.find((c) => c.id === tap.contextId && c.archived_at === undefined);
  return channel === undefined ? { kind: 'channel_lost' } : { kind: 'channel', channel };
}

export const tapWords = {
  channel_lost: 'You no longer have access to that channel.',
  conversation_lost: 'That conversation is no longer available to you.',
  conversation_hidden: 'You have hidden that conversation. It comes back with the next message, or when you open it from New message.',
  unreachable: 'Could not reach the server to open that notification. Try again when you are online.',
} as const;
