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
import { isLater } from './state/messages';
import { useDmNotificationEvents } from './useDmNotificationEvents';
import type { DmApi } from './dm/api';
import { peerName } from './dm/model';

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
  readonly author: number;
  readonly title: string;
  readonly body: string;
}

export type NotificationAlert = ChannelAlert | DirectAlert;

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
const noDmMutes: readonly number[] = [];
const dmAlertId = (conversation: number, message: number) => `dm:${String(conversation)}:${String(message)}`;

export function useNotifications({
  signedIn,
  origin,
  principal,
  channels,
  loaded,
  eventsLive,
  event,
  editEvent = null,
  openChannel = null,
  readStateEvent,
  onOpen,
  blocked = noBlocks,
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
  readonly event: MessageV2 | null;
  // A message edited (issue #845, conch.message_edited.v1). It updates the
  // text of an alert already shown, in place, and never notifies, counts or
  // matches a mention: an edit is not a new message.
  readonly editEvent?: MessageV2 | null;
  readonly readStateEvent: ReadStateV1 | null;
  readonly onOpen: (channel: string) => void;
  // The people this person blocks (issue #1832): their messages and mentions
  // raise no alert, unless they carry a decision (isBlockExempt).
  readonly blocked?: ReadonlySet<number>;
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
  useEffect(() => {
    setSoundAudience({ me: account, allows: (channel) => signedIn && eventsLive && account !== 0 && preferences.policy !== 'off' && !preferences.muted.includes(channel) && channels.some((c) => c.id === channel) });
    return () => { setSoundAudience(null); };
  }, [account, signedIn, eventsLive, preferences, channels]);
  const [alerts, setAlerts] = useState<readonly NotificationAlert[]>([]);
  const latestAlerts = useRef(alerts);
  const updateAlerts = useCallback((next: readonly NotificationAlert[]) => {
    latestAlerts.current = next;
    setAlerts(next);
  }, []);
  const [browserPermission, setBrowserPermission] = useState<BrowserPermission>(permission);
  const natives = useRef(new Map<string, NativeNotification>());
  const consumed = useRef<MessageV2 | null>(null);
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

  useEffect(() => {
    if (activeDmApi === null) clearDms();
  }, [activeDmApi, clearDms]);

  useEffect(() => () => {
    for (const notification of natives.current.values()) notification.close();
    natives.current.clear();
  }, []);

  useEffect(() => {
    skipWrite.current = true;
    consumed.current = null;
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
    setBrowserPermission(permission());
    clear();
  }, [origin, account, clear]);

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

  useEffect(() => {
    if (readStateEvent === null || readStateEvent.unread !== 0) return;
    accessEpoch.current.set(readStateEvent.channel_id, (accessEpoch.current.get(readStateEvent.channel_id) ?? 0) + 1);
    dismissWhere((alert) => 'message' in alert && alert.message.channel_id === readStateEvent.channel_id);
  }, [readStateEvent, dismissWhere]);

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
    clear: clearDms,
    remove: (conversation, message) => { dismiss(dmAlertId(conversation, message)); },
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
      showAlert({ id, session, conversation: conversation.id, author: message.author_id, title, body },
        title.slice(0, 128), body, 'direct-messages');
    },
  });

  useEffect(() => {
    dismissWhere((alert) => 'conversation' in alert && (blocked.has(alert.author) || mutedDms.includes(alert.conversation)));
  }, [blocked, mutedDms, dismissWhere]);

  // Whether a message would be announced now, and as what. Separate from the
  // announcing so a backfill can pick the newest few of those that qualify.
  const eligible = useCallback((message: MessageV2) => {
    if (message.removed === true || removed.current.has(message.id)) return null;
    if (!signedIn || !eventsLive || principal === null || preferences.policy === 'off' || preferences.muted.includes(message.channel_id) || message.author_id === principal.id) return null;
    if (isCollapsedFor(blocked, message)) return null;
    const channel = channels.find((candidate) => candidate.id === message.channel_id);
    if (channel === undefined) return null;
    const mention = mentions(message.body, principal.name);
    if (preferences.policy === 'mentions' && !mention) return null;
    const id = `${origin}:${String(account)}:${String(message.id)}`;
    if (delivered.current.has(id)) return null;
    return { channel, mention, id };
  }, [signedIn, eventsLive, principal, preferences, channels, origin, account, blocked]);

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
  useEffect(() => {
    if (editEvent === null) return;
    if (editEvent.removed === true) removed.current.add(editEvent.id);
    if (consumed.current?.id === editEvent.id && editEvent.removed === true) consumed.current = null;
    const previous = latestAlerts.current;
    if (editEvent.removed === true) for (const alert of previous) if ('message' in alert && alert.message.id === editEvent.id) close(alert.id);
    // The alert of this message, under the client rule: an older copy never
    // replaces a newer one.
    const stale = (alert: NotificationAlert): alert is ChannelAlert =>
      'message' in alert && alert.message !== editEvent && alert.message.id === editEvent.id && alert.message.channel_id === editEvent.channel_id && isLater(editEvent, alert.message);
    if (previous.some(stale)) updateAlerts(previous.map((alert) => (stale(alert) ? { ...alert, message: editEvent } : alert)));
  }, [editEvent, close, updateAlerts]);

  useEffect(() => api.watchRemovals((message) => {
    removed.current.add(message.id);
    if (consumed.current?.id === message.id) consumed.current = null;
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
    if (event === null || consumed.current === event) return;
    consumed.current = event;
    // A message that arrived live is one the next backfill need not fetch
    // again: without this the cursor stays where the first read left it, and
    // a reconnect after a long session re-walks the whole session (and, past
    // the page cap, delivers nothing). Only while the feed has been live since
    // the last reconciliation and none is under way: a message that arrives
    // in the render the socket returns in must not hide the gap behind it.
    if (eventsLive && previousLive.current && caughtUp.current.has(event.channel_id) && !requests.current.has(event.channel_id)) {
      lastSeen.current.set(event.channel_id, Math.max(lastSeen.current.get(event.channel_id) ?? 0, event.id));
    }
    deliver(event, true);
  }, [event, deliver, eventsLive]);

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
        const result = await api.loadMessagesAscending(channel.name, after);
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
  };
}
