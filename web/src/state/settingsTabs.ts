import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { platform } from '../platform';

interface Preference<T> {
  readonly empty: T;
  readonly key: (origin: string, account: number) => string;
  readonly read: (origin: string, account: number) => T;
  readonly write: (origin: string, account: number, value: T) => boolean;
}

// Read storage at edit time. A storage event only refreshes the view, so
// delayed events see the latest value and never cause another write.
export function useStoredPreference<T>(origin: string, account: number, preference: Preference<T>) {
  const key = account === 0 ? null : preference.key(origin, account);
  const [state, setState] = useState(() => ({ key, value: key === null ? preference.empty : preference.read(origin, account) }));
  const current = state.key === key ? state : { key, value: key === null ? preference.empty : preference.read(origin, account) };
  if (current !== state) setState(current);

  const active = useRef<{ key: string; unsaved?: T } | null>(null);
  useLayoutEffect(() => {
    if (key === null) return;
    const scope: { key: string; unsaved?: T } = { key };
    active.current = scope;
    const refresh = () => {
      delete scope.unsaved;
      setState({ key, value: preference.read(origin, account) });
    };
    const stop = platform.credentials.onLastingChange((_raw, changed) => {
      if (changed === key) refresh();
    }, key);
    refresh();
    return () => {
      active.current = null;
      stop();
    };
  }, [key, origin, account, preference]);

  const edit = useCallback((change: (previous: T) => T) => {
    const scope = active.current;
    if (scope === null || scope.key !== key) return;
    const before = scope.unsaved ?? preference.read(origin, account);
    const value = change(before);
    if (value !== before) {
      if (preference.write(origin, account, value)) delete scope.unsaved;
      else scope.unsaved = value;
    }
    setState({ key, value });
  }, [key, origin, account, preference]);

  return [current.value, edit] as const;
}

function signalKey(topic: 'name' | 'channel-notifications', origin: string, account: number) {
  return `conch.web.tab.${topic}.v1.${JSON.stringify([origin, account])}`;
}

// These events are only for open tabs. A new sign-in reads from the server.
export function sendSettingsSignal(topic: 'name' | 'channel-notifications', origin: string, account: number, value: unknown) {
  if (platform.name !== 'browser' || account === 0) return;
  const key = signalKey(topic, origin, account);
  if (platform.credentials.writePreference(key, JSON.stringify(value))) platform.credentials.writePreference(key, null);
}

export function onSettingsSignal(topic: 'name' | 'channel-notifications', origin: string, account: number, accept: (value: unknown) => void) {
  const key = signalKey(topic, origin, account);
  return platform.credentials.onLastingChange((raw, changed) => {
    if (raw === null || changed !== key) return;
    let value: unknown;
    try {
      value = JSON.parse(raw);
    } catch {
      return;
    }
    accept(value);
  }, key);
}
