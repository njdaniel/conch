import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import * as api from './api';
import { defaultChannelNotifications, mutedAt } from './notificationLevels';
import { channelNotificationsV1, type ChannelNotificationsV1 } from './schema/generated';
import { onSettingsSignal, sendSettingsSignal } from './state/settingsTabs';

export type ChannelSettingsFailure = 'network' | 'unauthorized' | 'refused' | 'limit' | 'rate_limited';

type Settings = ReadonlyMap<number, ChannelNotificationsV1 | 'unknown'>;
type Write = () => Promise<api.InviteResult<ChannelNotificationsV1 | null>>;
type PendingWrite = Promise<ChannelSettingsFailure | null>;

interface Session {
  readonly scope: string;
  readonly writes: Map<number, PendingWrite>;
  reading: Set<number> | null;
  readAfter: number;
}

const empty: Settings = new Map();
const signedOut = { scope: null, loaded: false, values: empty };
const focusInterval = 10_000;
const rateLimitInterval = 60_000;

// A channel's settings as they read at now: a mute that has ended is none.
function settingsAt(settings: ChannelNotificationsV1, now: number): ChannelNotificationsV1 {
  if (mutedAt(settings, now)) return settings;
  return { channel_id: settings.channel_id, level: settings.level, muted: false };
}

function readSignal(value: unknown) {
  if (channelNotificationsV1(value).length !== 0) return null;
  const settings = value as ChannelNotificationsV1;
  return Number.isSafeInteger(settings.channel_id) && settings.channel_id > 0 ? settings : null;
}

export function useChannelNotificationSettings(origin: string, account: number, allowed: boolean) {
  const scope = allowed && account !== 0 ? JSON.stringify([origin, account]) : null;
  const active = useRef<Session | null>(null);
  const [snapshot, setSnapshot] = useState<{ scope: string | null; loaded: boolean; values: Settings }>(signedOut);
  const loaded = snapshot.scope === scope && snapshot.loaded;
  const values = snapshot.scope === scope ? snapshot.values : empty;

  const accept = useCallback((session: Session, settings: ChannelNotificationsV1) => {
    const channel = settings.channel_id;
    session.reading?.add(channel);
    setSnapshot((before) => {
      if (before.scope !== session.scope) return before;
      const next = new Map(before.values);
      if (settings.level === 'default' && !settings.muted && before.loaded) next.delete(channel);
      else next.set(channel, settings);
      return { ...before, values: next };
    });
  }, []);

  useLayoutEffect(() => {
    if (scope === null) {
      setSnapshot(signedOut);
      return;
    }
    setSnapshot({ scope, loaded: false, values: empty });

    const session: Session = { scope, writes: new Map(), reading: null, readAfter: 0 };
    active.current = session;
    const read = async () => {
      if (session.reading !== null || Date.now() < session.readAfter) return;
      const keep = new Set(session.writes.keys());
      session.reading = keep;
      session.readAfter = Date.now() + focusInterval;
      try {
        const result = await api.listChannelNotifications();
        if (active.current !== session) return;
        if (!result.ok) {
          if (result.code === 'rate_limited') {
            const wait = result.retryAfter === undefined ? rateLimitInterval : result.retryAfter * 1000;
            session.readAfter = Date.now() + Math.max(focusInterval, wait);
          }
          return;
        }
        // A full read can replace everything except channels changed while
        // it was in flight, or already being saved when it started.
        setSnapshot((before) => {
          if (before.scope !== scope) return before;
          const next = new Map<number, ChannelNotificationsV1 | 'unknown'>(result.value.channels.map((setting) => [setting.channel_id, setting]));
          for (const channel of keep) {
            const known = before.values.get(channel);
            if (known !== undefined) next.set(channel, known);
            else if (!before.loaded) next.set(channel, 'unknown');
            else next.delete(channel);
          }
          return { scope, loaded: true, values: next };
        });
      } finally {
        session.reading = null;
      }
    };

    const front = () => {
      if (document.visibilityState === 'visible') void read();
    };
    const stop = onSettingsSignal('channel-notifications', origin, account, (value) => {
      const signal = readSignal(value);
      if (signal !== null) accept(session, signal);
    });
    window.addEventListener('focus', front);
    document.addEventListener('visibilitychange', front);
    void read();
    return () => {
      active.current = null;
      window.removeEventListener('focus', front);
      document.removeEventListener('visibilitychange', front);
      stop();
    };
  }, [scope, origin, account, accept]);

  const write = useCallback(async (channel: number, send: Write): PendingWrite => {
    const session = active.current;
    if (session === null || session.scope !== scope) return 'unauthorized';

    const save = async (): PendingWrite => {
      if (active.current !== session) return 'unauthorized';
      const result = await send();
      if (active.current !== session) return 'unauthorized';
      if (!result.ok) {
        if (result.failure === 'network' || result.failure === 'unauthorized') return result.failure;
        if (result.code === 'channel_notifications_limit_reached') return 'limit';
        if (result.code === 'rate_limited') return 'rate_limited';
        return 'refused';
      }
      const settings = result.value ?? defaultChannelNotifications(channel);
      if (settings.channel_id !== channel) return 'refused';
      accept(session, settings);
      sendSettingsSignal('channel-notifications', origin, account, settings);
      return null;
    };

    session.reading?.add(channel);
    const previous = session.writes.get(channel);
    const pending = previous === undefined ? save() : previous.then(save);
    session.writes.set(channel, pending);
    try {
      return await pending;
    } finally {
      if (session.writes.get(channel) === pending) session.writes.delete(channel);
    }
  }, [scope, origin, account, accept]);

  // Keep the raw mute for posts made before it expired. Only the controls
  // need a new paint as the clock passes the end.
  const [, tick] = useState(0);
  const now = Date.now();
  let soonest = Infinity;
  const shown = new Map<number, ChannelNotificationsV1>();
  for (const [id, settings] of values) {
    if (settings === 'unknown') continue;
    const current = settingsAt(settings, now);
    if (current.muted || current.level !== 'default') shown.set(id, current);
    if (current.muted && current.muted_until !== undefined) soonest = Math.min(soonest, Date.parse(current.muted_until));
  }
  useEffect(() => {
    if (!Number.isFinite(soonest)) return;
    const timer = window.setTimeout(() => { tick((n) => n + 1); }, Math.max(0, soonest - Date.now()) + 50);
    return () => { window.clearTimeout(timer); };
  }, [soonest]);

  const settingsOf = useCallback((channel: number): ChannelNotificationsV1 => {
    const known = values.get(channel);
    if (known !== undefined && known !== 'unknown') return known;
    if (known === undefined && (loaded || scope === null)) return defaultChannelNotifications(channel);
    // Until the first good read, an unknown channel might be muted.
    return { channel_id: channel, level: 'off', muted: false };
  }, [loaded, scope, values]);

  return { settingsOf, channelSettings: shown as ReadonlyMap<number, ChannelNotificationsV1>, write };
}
