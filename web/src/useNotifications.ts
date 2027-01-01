import { isCollapsedFor } from './blocks';
import { sounds, setSoundAudience } from './sounds';
import { messagePreview } from './spoilerFiles';
import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import * as api from './api';
import type { NotificationPolicy } from './api';
import { platform } from './platform';
import type { NativeNotification } from './platform/types';
import type { ChannelV0 } from './schema/channel';
import type { MessageV2 } from './schema/message';
import type { ReadStateV1 } from './schema/readstate';
import { noFrames, type Frame } from './useFrames';
import { isLater } from './state/messages';
import { useDmNotificationEvents } from './useDmNotificationEvents';
import { missedCallAlertId, missedCallTitle, useMissedCalls } from './missedCalls';
import type { DmApi } from './dm/api';
import { peerName } from './dm/model';
import { channelAlerts, channelPolicy, defaultChannelNotifications, mutedAt } from './notificationLevels';
import type { ChannelNotificationsV1, NotificationLevel, NotificationMute } from './schema/generated';

export type { NotificationPolicy } from './api';
export type BrowserPermission = 'default' | 'denied' | 'granted' | 'unsupported';

interface ChannelAlert {
  readonly id: string;
  readonly message: MessageV2;
  readonly channel: string;
  readonly mention: boolean;
}

interface DmSession {
  readonly api: DmApi;
}

interface DirectAlert {
  readonly session: DmSession;
  readonly id: string;
  readonly conversation: number;
  // The message announced; a missed call has none.
  readonly messageId?: number;
  readonly author: number;
  readonly title: string;
  readonly body: string;
}

// A missed call (issue #2240): a direct alert for the conversation, from
// the server's pending feed, named by its attempt. author is the caller.
interface MissedCallAlert extends DirectAlert {
  readonly call: string;
}

export type NotificationAlert = ChannelAlert | DirectAlert | MissedCallAlert;

type Preferences = api.NotificationPreferences;

interface Account {
  readonly id: number;
  readonly name: string;
}

const initial: Preferences = { policy: 'off', muted: [], mutedDms: [], native: false };

export function mentions(body: string, name: string): boolean {
  if (name === '') return false;
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  return new RegExp(`(?:^|[\\s.,!?;:'"()[\\]{}<>])@${escaped}(?=$|[\\s.,!?;:'"()[\\]{}<>])`, 'iu').test(body);
}

function snippet(body: string): string {
  const text = body.replace(/\s+/g, ' ').trim();
  return text.length <= 160 ? text : `${text.slice(0, 159)}…`;
}

function supported(): boolean {
  return platform.services.notifications.supported();
}

function permission(): BrowserPermission {
  return platform.services.notifications.permission();
}

const noBlocks: ReadonlySet<number> = new Set();
const noChannelSettings: ReadonlyMap<number, ChannelNotificationsV1> = new Map();

// A channel's settings as they read at now: a mute that has ended is none.
function settingsAt(settings: ChannelNotificationsV1, now: number): ChannelNotificationsV1 {
  if (mutedAt(settings, now)) return settings;
  return { channel_id: settings.channel_id, level: settings.level, muted: false };
}

// What a failed channel settings write says (issue #1831).
export type ChannelSettingsFailure = 'network' | 'unauthorized' | 'refused' | 'limit' | 'rate_limited';
const noDmMutes: readonly number[] = [];
const noMissedCalls: ReadonlyMap<number, string> = new Map();
const dmAlertId = (conversation: number, message: number) => `dm:${String(conversation)}:${String(message)}`;

export function useNotifications({
  signedIn,
  origin,
  principal,
  channels,
  loaded,
  eventsLive,
  frames,
  openChannel = null,
  onOpen,
  blocked = noBlocks,
  channelSettingsAllowed = true,
  dmApi = null,
  openDm = null,
  onOpenDm,
}: {
  readonly dmApi?: DmApi | null;
  readonly openDm?: number | null;
  readonly onOpenDm?: (conversation: number) => void;
  readonly openChannel?: number | null;
  readonly signedIn: boolean;
  readonly origin: string;
  readonly principal: Account | null;
  readonly channels: readonly ChannelV0[];
  readonly loaded: boolean;
  readonly eventsLive: boolean;
  // The account's messages, edits and read marks since the last batch. An edit
  // (issue #845, conch.message_edited.v1) updates the text of an alert already
  // shown, in place, and never notifies, counts or matches a mention.
  readonly frames: readonly Frame[];
  readonly onOpen: (channel: string) => void;
  // The people this person blocks (issue #1832): their messages and mentions
  // raise no alert, unless they carry a decision (isBlockExempt).
  readonly blocked?: ReadonlySet<number>;
  // Whether this sign-in may hold channel settings (issue #1831): a person
  // with a full credential; the server refuses a guest and an agent.
  readonly channelSettingsAllowed?: boolean;
}) {
  const account = principal?.id ?? 0;
  const dmScope = JSON.stringify([origin, account]);
  const dmSession = useRef<DmSession | null>(null);
  const openDmRequest = useRef(0);
  const activeDmApi = signedIn ? dmApi : null;
  useLayoutEffect(() => {
    dmSession.current = activeDmApi === null ? null : { api: activeDmApi };
    return () => { dmSession.current = null; };
  }, [activeDmApi, dmScope]);
  const latestOpenDm = useRef(onOpenDm);
  latestOpenDm.current = onOpenDm;
  useEffect(() => {
    const unlock = (event: Event) => { if (event.isTrusted) sounds.unlock(); };
    document.addEventListener('pointerdown', unlock);
    document.addEventListener('keydown', unlock);
    document.addEventListener('touchend', unlock);
    return () => {
      document.removeEventListener('pointerdown', unlock);
      document.removeEventListener('keydown', unlock);
      document.removeEventListener('touchend', unlock);
    };
  }, []);

  const [preferences, setPreferences] = useState<Preferences>(initial);
  const mutedDms = preferences.mutedDms ?? noDmMutes;
  // Each channel's own level and mute (issue #1831), held by the server for
  // this sign-in and read from it; a channel with none is not in the map.
  const [channelSettings, setChannelSettings] = useState<ReadonlyMap<number, ChannelNotificationsV1>>(noChannelSettings);
  // Bumped when the soonest mute ends, so what is shown follows the clock.
  const [, setMuteTick] = useState(0);
  const settingsOf = useCallback((channel: number) => channelSettings.get(channel) ?? defaultChannelNotifications(channel), [channelSettings]);
  useEffect(() => {
    setSoundAudience({ me: account, allows: (channel) => signedIn && eventsLive && account !== 0 &&
      channelPolicy(preferences.policy, preferences.muted.includes(channel), settingsOf(channel), Date.now()) !== 'off' && channels.some((c) => c.id === channel) });
    return () => { setSoundAudience(null); };
  }, [account, signedIn, eventsLive, preferences, channels, settingsOf]);
  // The missed-call entries the feed gave this sign-in, by conversation, until
  // a read mark ends them (issue #2881). Every entry counts, an alert shown or
  // not: the server holds it either way.
  const [missedCalls, setMissedCalls] = useState(noMissedCalls);
  const missedCallRead = useCallback((conversation: number, entry: string) => {
    setMissedCalls((previous) => {
      if (previous.get(conversation) !== entry) return previous;
      const next = new Map(previous);
      next.delete(conversation);
      return next;
    });
  }, []);
  const [alerts, setAlerts] = useState<readonly NotificationAlert[]>([]);
  const latestAlerts = useRef(alerts);
  const updateAlerts = useCallback((next: readonly NotificationAlert[]) => {
    latestAlerts.current = next;
    setAlerts(next);
  }, []);
  const [browserPermission, setBrowserPermission] = useState<BrowserPermission>(permission);
  const natives = useRef(new Map<string, NativeNotification>());
  const consumed = useRef(noFrames);
  const removed = useRef(new Set<number>());
  const delivered = useRef(new Set<string>());
  const lastSeen = useRef(new Map<number, number>());
  const initialized = useRef(new Set<number>());
  // Channels whose last reconciliation read ran to the end: only for these may
  // a live message move the cursor, or it would skip a gap a failed, capped or
  // discarded read left behind it.
  const caughtUp = useRef(new Set<number>());
  const accessEpoch = useRef(new Map<number, number>());
  const requests = useRef(new Map<number, object>());
  const previousLive = useRef(false);
  const pendingReconnect = useRef(false);
  const latestOpen = useRef(onOpen);
  latestOpen.current = onOpen;
  // The channels as of the latest render, so a click on a notification shown
  // earlier resolves the channel by id to its name now, not to the name it
  // had when the notification was shown (issue #1620).
  const latestChannels = useRef(channels);
  latestChannels.current = channels;
  const skipWrite = useRef(true);

  const close = useCallback((id: string) => {
    natives.current.get(id)?.close();
    natives.current.delete(id);
  }, []);
  const clear = useCallback(() => {
    openDmRequest.current++;
    for (const notification of natives.current.values()) notification.close();
    natives.current.clear();
    updateAlerts([]);
  }, [updateAlerts]);

  const dismissWhere = useCallback((matches: (alert: NotificationAlert) => boolean) => {
    const previous = latestAlerts.current;
    if (!previous.some(matches)) return;
    for (const alert of previous) if (matches(alert)) close(alert.id);
    updateAlerts(previous.filter((alert) => !matches(alert)));
  }, [close, updateAlerts]);

  const clearDms = useCallback(() => {
    openDmRequest.current++;
    dismissWhere((alert) => 'conversation' in alert);
  }, [dismissWhere]);

  // The DM stream's own reset drops the message alerts it re-derives after a
  // reconnect, and keeps the missed calls, which come from the feed once.
  const clearDmMessages = useCallback(() => {
    openDmRequest.current++;
    dismissWhere((alert) => 'conversation' in alert && !('call' in alert));
  }, [dismissWhere]);

  useEffect(() => {
    if (activeDmApi === null) {
      setMissedCalls(noMissedCalls);
      clearDms();
    }
  }, [activeDmApi, clearDms]);

  useEffect(() => () => {
    for (const notification of natives.current.values()) notification.close();
    natives.current.clear();
  }, []);

  useEffect(() => {
    skipWrite.current = true;
    removed.current.clear();
    delivered.current.clear();
    lastSeen.current.clear();
    initialized.current.clear();
    caughtUp.current.clear();
    accessEpoch.current.clear();
    requests.current.clear();
    previousLive.current = false;
    pendingReconnect.current = false;
    setPreferences(api.readNotificationPreferences(origin, account));
    setChannelSettings(noChannelSettings);
    setBrowserPermission(permission());
    setMissedCalls(noMissedCalls);
    clear();
  }, [origin, account, clear]);

  // The channel settings come from the server, for this sign-in. A failed
  // read leaves the defaults: nothing is louder than the global policy says
  // except by a setting the server confirmed.
  useEffect(() => {
    if (!signedIn || account === 0 || !channelSettingsAllowed) return;
    let cancelled = false;
    void api.listChannelNotifications().then((result) => {
      if (cancelled || !result.ok) return;
      setChannelSettings(new Map(result.value.channels.map((c) => [c.channel_id, c])));
    });
    return () => { cancelled = true; };
  }, [signedIn, origin, account, channelSettingsAllowed]);

  // At the soonest mute's end, drop the mute, so the muted mark goes on time.
  useEffect(() => {
    const now = Date.now();
    let soonest = Infinity;
    for (const settings of channelSettings.values()) {
      if (settings.muted_until !== undefined && mutedAt(settings, now)) soonest = Math.min(soonest, Date.parse(settings.muted_until));
    }
    if (!Number.isFinite(soonest)) return;
    // setTimeout holds at most about 24.8 days; a mute is at most a day.
    const timer = window.setTimeout(() => {
      setChannelSettings((previous) => {
        const at = Date.now();
        const next = new Map<number, ChannelNotificationsV1>();
        for (const [id, settings] of previous) {
          const current = settingsAt(settings, at);
          if (current.level !== 'default' || current.muted) next.set(id, current);
        }
        return next;
      });
      setMuteTick((n) => n + 1);
    }, Math.max(0, soonest - now) + 50);
    return () => { window.clearTimeout(timer); };
  }, [channelSettings]);

  useEffect(() => {
    if (skipWrite.current) {
      skipWrite.current = false;
      return;
    }
    if (account !== 0) api.writeNotificationPreferences(origin, account, preferences);
  }, [origin, account, preferences]);

  useEffect(() => {
    // Missed removals are not replayed below the cursor. Drop these copies
    // before backfill rather than retain stale bodies from the disconnected feed.
    if (!signedIn) clear();
    else if (!eventsLive) dismissWhere((alert) => 'message' in alert);
  }, [signedIn, eventsLive, clear, dismissWhere]);

  useEffect(() => {
    if (!loaded) return;
    const visible = new Set(channels.map((channel) => channel.id));
    dismissWhere((alert) => 'message' in alert && !visible.has(alert.message.channel_id));
  }, [loaded, channels, dismissWhere]);

  const navigate = useCallback((alert: NotificationAlert) => {
    const attempt = ++openDmRequest.current;
    if ('conversation' in alert) {
      const session = dmSession.current;
      if (session === null || session !== alert.session) return;
      // A click only carries a conversation id. Check access under the
      // current credential before opening it, including after sign-out.
      void session.api.get(alert.conversation).then((result) => {
        if (result.ok && result.value.id === alert.conversation && dmSession.current === session && openDmRequest.current === attempt) {
          latestOpenDm.current?.(alert.conversation);
        }
      });
    } else {
      const channel = latestChannels.current.find((candidate) => candidate.id === alert.message.channel_id);
      if (channel !== undefined) latestOpen.current(channel.name);
    }
  }, []);

  const dismiss = useCallback((id: string) => {
    close(id);
    const previous = latestAlerts.current;
    if (previous.some((candidate) => candidate.id === id)) updateAlerts(previous.filter((candidate) => candidate.id !== id));
  }, [close, updateAlerts]);

  const openAlert = useCallback((id: string) => {
    const alert = latestAlerts.current.find((candidate) => candidate.id === id);
    if (alert === undefined) return;
    dismiss(id);
    navigate(alert);
  }, [dismiss, navigate]);

  const showAlert = useCallback((alert: NotificationAlert, title: string, body: string, channel: string) => {
    const { id } = alert;
    const next = [...latestAlerts.current.filter((candidate) => candidate.id !== id), alert];
    for (const evicted of next.slice(0, Math.max(0, next.length - 10))) close(evicted.id);
    updateAlerts(next.slice(-10));
    const granted = 'conversation' in alert ? permission() === 'granted' : browserPermission === 'granted';
    if (preferences.native && granted && document.visibilityState === 'hidden' && supported()) {
      const notification = platform.services.notifications.show(title, body, id, channel);
      natives.current.set(id, notification);
      // Ignore a late click after the notification has closed. The channel
      // name passed to show() is for the desktop bridge. Navigation resolves
      // the id anew.
      notification.onclick = () => {
        if (natives.current.get(id) !== notification) return;
        window.focus();
        dismiss(id);
        navigate(alert);
      };
    }
  }, [browserPermission, close, dismiss, navigate, preferences.native, updateAlerts]);

  // The inbox keeps its normal lifecycle when message alerts are off.
  useDmNotificationEvents(preferences.policy === 'off' ? null : activeDmApi, dmScope, {
    clear: clearDmMessages,
    remove: (conversation, message) => { dismiss(dmAlertId(conversation, message)); },
    // As readTo does for a channel: what has been read is announced no more.
    read: (conversation, lastRead) => {
      dismissWhere((alert) => 'conversation' in alert && alert.conversation === conversation && alert.messageId !== undefined && alert.messageId <= lastRead);
    },
    receive: (message, conversation, preview, live) => {
      const session = dmSession.current;
      if (session === null || preferences.policy === 'off' || message.author_id !== conversation.peer_id ||
          blocked.has(message.author_id) || mutedDms.includes(conversation.id)) return;
      if (openDm === conversation.id && document.visibilityState === 'visible' && document.hasFocus()) return;
      const id = dmAlertId(conversation.id, message.id);
      const title = `New direct message from ${peerName(conversation)}`;
      // Keep native and in-app previews generic unless the credential opted
      // in. Attachment text can contain a spoiler, so leave it in the DM.
      const body = preview && (message.file_ids?.length ?? 0) === 0 && !message.body.includes('||') ? snippet(message.body) : '';
      if (live) sounds.play('message');
      showAlert({ id, session, conversation: conversation.id, messageId: message.id, author: message.author_id, title, body },
        title.slice(0, 128), body, 'direct-messages');
    },
  });

  // Missed calls (issue #2240) come from the server's pending feed, which
  // gives them to the callee's own sign-in only. They follow a DM's switches:
  // the policy, the conversation's mute and a block.
  useMissedCalls({
    enabled: activeDmApi !== null && preferences.policy !== 'off' && account !== 0,
    scope: `${origin}/${String(account)}`,
    clear: () => {
      setMissedCalls(noMissedCalls);
      dismissWhere((alert) => 'call' in alert);
    },
    // A ring missed live comes from the call frame, whatever the server's
    // copy of the policy, and names no caller: the conversation is read for
    // the name the DMs show (a failed read leaves "Missed call").
    receive: (entries, live) => {
      const session = dmSession.current;
      if (session === null) return;
      setMissedCalls((previous) => {
        const next = new Map(previous);
        for (const entry of entries) next.set(entry.conversation_id, missedCallAlertId(entry));
        return next;
      });
      for (const entry of entries) {
        if (blocked.has(entry.caller_id) || mutedDms.includes(entry.conversation_id)) continue;
        const show = (named: typeof entry) => {
          if (dmSession.current !== session) return;
          const title = missedCallTitle(named);
          showAlert({ id: missedCallAlertId(named), session, conversation: named.conversation_id, author: named.caller_id, call: named.call_id, title, body: '' },
            title.slice(0, 128), '', 'direct-messages');
        };
        if (!live || entry.caller_name !== undefined) {
          show(entry);
          continue;
        }
        void session.api.get(entry.conversation_id).then((result) => {
          show(result.ok && result.value.id === entry.conversation_id && result.value.peer_id === entry.caller_id
            ? { ...entry, caller_name: peerName(result.value) } : entry);
        });
      }
    },
  });

  useEffect(() => {
    dismissWhere((alert) => 'conversation' in alert && (blocked.has(alert.author) || mutedDms.includes(alert.conversation)));
  }, [blocked, mutedDms, dismissWhere]);

  // Whether a message would be announced now, and as what. Separate from the
  // announcing so a backfill can pick the newest few of those that qualify.
  const eligible = useCallback((message: MessageV2) => {
    if (message.removed === true || removed.current.has(message.id)) return null;
    if (!signedIn || !eventsLive || principal === null || message.author_id === principal.id) return null;
    if (isCollapsedFor(blocked, message)) return null;
    const channel = channels.find((candidate) => candidate.id === message.channel_id);
    if (channel === undefined) return null;
    const mention = mentions(message.body, principal.name);
    // The one rule (issue #1831): mutes, then the channel's level or the
    // global policy, then mentions. A timed mute is judged at the post time,
    // the server's clock, as the feed and the push sender judge it.
    const posted = Date.parse(message.created_at);
    if (!channelAlerts(preferences.policy, preferences.muted.includes(message.channel_id), settingsOf(message.channel_id),
      Number.isNaN(posted) ? Date.now() : posted, mention ? 'mention' : 'message')) return null;
    const id = `${origin}:${String(account)}:${String(message.id)}`;
    if (delivered.current.has(id)) return null;
    return { channel, mention, id };
  }, [signedIn, eventsLive, principal, preferences, channels, origin, account, blocked, settingsOf]);

  const deliver = useCallback((message: MessageV2, live: boolean) => {
    const found = eligible(message);
    if (found === null) return;
    const { channel, mention, id } = found;
    delivered.current.add(id);
    // Reconciliation keeps alerts, but missed history never starts audio.
    if (live && (openChannel !== channel.id || document.visibilityState !== 'visible' || !document.hasFocus())) sounds.play('message');
    const alert = { id, message, channel: channel.name, mention };
    const title = mention ? `Mention in #${channel.name}` : `New message in #${channel.name}`;
    showAlert(alert, title, snippet(messagePreview(message)), channel.name);
  }, [eligible, openChannel, showAlert]);
  // A read mark: with nothing left unread, the channel's alerts go, and a
  // reconciliation read asked for before it announces nothing.
  const readTo = useCallback((state: ReadStateV1) => {
    if (state.unread !== 0) return;
    accessEpoch.current.set(state.channel_id, (accessEpoch.current.get(state.channel_id) ?? 0) + 1);
    dismissWhere((alert) => 'message' in alert && alert.message.channel_id === state.channel_id);
  }, [dismissWhere]);
  const edit = useCallback((message: MessageV2) => {
    if (message.removed === true) removed.current.add(message.id);
    const previous = latestAlerts.current;
    if (message.removed === true) for (const alert of previous) if ('message' in alert && alert.message.id === message.id) close(alert.id);
    // The alert of this message, under the client rule: an older copy never
    // replaces a newer one.
    const stale = (alert: NotificationAlert): alert is ChannelAlert =>
      'message' in alert && alert.message !== message && alert.message.id === message.id && alert.message.channel_id === message.channel_id && isLater(message, alert.message);
    if (previous.some(stale)) updateAlerts(previous.map((alert) => (stale(alert) ? { ...alert, message } : alert)));
  }, [close, updateAlerts]);

  // In the order in which they arrived: a mark dismisses the alerts of the
  // messages before it and not of those after, an edit finds its alert.
  useEffect(() => {
    if (consumed.current === frames) return;
    consumed.current = frames;
    for (const frame of frames) {
      if (frame.kind === 'readState') readTo(frame.state);
      else if (frame.kind === 'edited') edit(frame.message);
      else {
        const { message } = frame;
        // A message that arrived live is one the next backfill need not fetch
        // again: without this the cursor stays where the first read left it, and
        // a reconnect after a long session re-walks the whole session (and, past
        // the page cap, delivers nothing). Only while the feed has been live since
        // the last reconciliation and none is under way: a message that arrives
        // in the render the socket returns in must not hide the gap behind it.
        if (eventsLive && previousLive.current && caughtUp.current.has(message.channel_id) && !requests.current.has(message.channel_id)) {
          lastSeen.current.set(message.channel_id, Math.max(lastSeen.current.get(message.channel_id) ?? 0, message.id));
        }
        deliver(message, true);
      }
    }
  }, [frames, readTo, edit, deliver, eventsLive]);

  useEffect(() => api.watchRemovals((message) => {
    removed.current.add(message.id);
    close(`${origin}:${String(account)}:${String(message.id)}`);
    const previous = latestAlerts.current;
    if (previous.some((alert) => 'message' in alert && alert.message.id === message.id)) {
      updateAlerts(previous.map((alert) => 'message' in alert && alert.message.id === message.id ? { ...alert, message } : alert));
    }
  }), [origin, account, close, updateAlerts]);

  const latestDeliver = useRef(deliver);
  latestDeliver.current = deliver;
  const latestEligible = useRef(eligible);
  latestEligible.current = eligible;

  useEffect(() => {
    const liveChanged = previousLive.current !== eventsLive;
    previousLive.current = eventsLive;
    if (liveChanged) {
      caughtUp.current.clear();
      if (eventsLive) pendingReconnect.current = true;
    }
    if (!signedIn || !eventsLive || !loaded || account === 0) return;
    // Remember a reconnect until channels are ready to reconcile. Updating
    // previousLive above still keeps live messages from skipping an unread gap.
    const reconnect = pendingReconnect.current;
    pendingReconnect.current = false;
    let cancelled = false;
    void Promise.all(channels.map(async (channel) => {
      const first = !initialized.current.has(channel.id);
      const pending = requests.current.has(channel.id);
      if (!reconnect && !first && !pending) return;
      const after = lastSeen.current.get(channel.id) ?? 0;
      const epoch = accessEpoch.current.get(channel.id) ?? 0;
      const request = {};
      requests.current.set(channel.id, request);
      caughtUp.current.delete(channel.id);
      try {
        const result = await api.loadMessagesAscending({ name: channel.name, id: channel.id }, after);
        // A first read must be whole: it is the baseline nothing earlier than
        // it is announced against. A later one that hit the page cap is still
        // a contiguous run from the cursor: deliver it and move the cursor to
        // its end, and the next reconciliation continues from there, rather
        // than announce nothing at all (and never advance) in a busy channel.
        if (!result.ok || (first && !result.complete) || cancelled || requests.current.get(channel.id) !== request || epoch !== (accessEpoch.current.get(channel.id) ?? 0)) return;
        initialized.current.add(channel.id);
        if (result.complete) caughtUp.current.add(channel.id);
        // The cursor moves over every message; only the newest ten of those
        // that would be announced are, which is all the page keeps anyway, so
        // a long backlog does not raise one native notification apiece.
        const announce: MessageV2[] = [];
        for (const message of result.value) {
          lastSeen.current.set(channel.id, Math.max(lastSeen.current.get(channel.id) ?? 0, message.id));
          if (!first && latestEligible.current(message) !== null) announce.push(message);
        }
        for (const message of announce.slice(-10)) latestDeliver.current(message, false);
      } finally {
        if (requests.current.get(channel.id) === request) requests.current.delete(channel.id);
      }
    }));
    return () => {
      cancelled = true;
    };
  }, [signedIn, eventsLive, loaded, account, channels]);

  const setPolicy = useCallback((policy: NotificationPolicy) => {
    setPreferences((previous) => ({ ...previous, policy }));
    if (policy === 'off') clear();
  }, [clear]);

  const toggleMute = useCallback((channel: number) => {
    setPreferences((previous) => {
      const muted = previous.muted.includes(channel) ? previous.muted.filter((id) => id !== channel) : [...previous.muted, channel];
      return { ...previous, muted };
    });
    dismissWhere((alert) => 'message' in alert && alert.message.channel_id === channel);
  }, [dismissWhere]);

  // writeChannelSettings sends a channel's settings to the server and keeps
  // the answer. It reports what failed, or null.
  const writeChannelSettings = useCallback(async (channel: number, send: () => Promise<api.InviteResult<ChannelNotificationsV1 | null>>): Promise<ChannelSettingsFailure | null> => {
    const result = await send();
    if (!result.ok) {
      if (result.failure === 'network' || result.failure === 'unauthorized') return result.failure;
      if (result.code === 'channel_notifications_limit_reached') return 'limit';
      if (result.code === 'rate_limited') return 'rate_limited';
      return 'refused';
    }
    const settings = result.value;
    setChannelSettings((previous) => {
      const next = new Map(previous);
      if (settings === null || (settings.level === 'default' && !settings.muted)) next.delete(channel);
      else next.set(channel, settings);
      return next;
    });
    if (settings !== null && channelPolicy(preferences.policy, preferences.muted.includes(channel), settings, Date.now()) === 'off') {
      dismissWhere((alert) => 'message' in alert && alert.message.channel_id === channel);
    }
    return null;
  }, [preferences, dismissWhere]);

  const setChannelLevel = useCallback((channel: number, level: NotificationLevel) =>
    writeChannelSettings(channel, () => api.patchChannelNotifications(channel, { level })), [writeChannelSettings]);
  const muteChannel = useCallback((channel: number, mute: NotificationMute) =>
    writeChannelSettings(channel, () => api.patchChannelNotifications(channel, { mute })), [writeChannelSettings]);
  const clearChannelSettings = useCallback((channel: number) =>
    writeChannelSettings(channel, () => api.clearChannelNotifications(channel)), [writeChannelSettings]);

  const toggleDmMute = useCallback((conversation: number) => {
    setPreferences((previous) => {
      const muted = previous.mutedDms ?? noDmMutes;
      return { ...previous, mutedDms: muted.includes(conversation) ? muted.filter((id) => id !== conversation) : [...muted, conversation] };
    });
  }, []);

  const enableNative = useCallback(async () => {
    if (!supported()) {
      setBrowserPermission('unsupported');
      return;
    }
    const answer = await platform.services.notifications.request();
    setBrowserPermission(answer);
    setPreferences((previous) => ({ ...previous, native: answer === 'granted' }));
    if (answer !== 'granted') for (const notification of natives.current.values()) notification.close();
    if (answer !== 'granted') natives.current.clear();
  }, []);

  return {
    alerts,
    policy: preferences.policy,
    muted: new Set(preferences.muted),
    // Each channel's own settings as they read now (issue #1831).
    channelSettings: new Map([...channelSettings].map(([id, settings]) => [id, settingsAt(settings, Date.now())])) as ReadonlyMap<number, ChannelNotificationsV1>,
    setChannelLevel,
    muteChannel,
    clearChannelSettings,
    mutedDms: new Set(mutedDms),
    native: preferences.native,
    browserPermission,
    browserSupported: supported(),
    setPolicy,
    toggleMute,
    toggleDmMute,
    enableNative,
    openAlert,
    clearAlerts: clear,
    missedCalls,
    missedCallRead,
  };
}
