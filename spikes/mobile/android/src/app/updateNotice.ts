// Input: the APK's version and preferences from Android, the app clock, and
// the diagnostics sink. Output: an update notice store. Owns the React Native
// bindings for the dedicated release fetch, preference storage and browser.
import { Linking, NativeModules } from 'react-native';
import type { Clock } from '../logic/clock';
import { UpdateNotice, type Fetch } from '../logic/updateNotice';

interface NativeUpdates {
  readonly running: string;
  readonly enabled: boolean;
  readonly dismissed: string | null;
  fetchReleases(id: number, maxBytes: number, timeoutMs: number): Promise<string>;
  cancelFetch(id: number): void;
  savePreferences(enabled: boolean, dismissed: string | null): Promise<void>;
}

function utf8Bytes(text: string): number {
  let bytes = 0;
  for (const character of text) {
    if (character.length === 2) bytes += 4;
    else if (character.charCodeAt(0) < 0x80) bytes += 1;
    else if (character.charCodeAt(0) < 0x800) bytes += 2;
    else bytes += 3;
  }
  return bytes;
}

export function createUpdateNotice(clock: Clock, log: (message: string) => void): UpdateNotice {
  const native = NativeModules.ConchUpdates as NativeUpdates | undefined;
  let requestId = 0;

  const fetch: Fetch = async (signal, maxBytes, timeoutMs) => {
    if (native === undefined || signal.aborted) return null;
    const id = ++requestId;
    const cancel = () => native.cancelFetch(id);
    signal.addEventListener('abort', cancel);
    try {
      const text = await native.fetchReleases(id, maxBytes, timeoutMs);
      return { text, bytes: utf8Bytes(text) };
    } finally {
      signal.removeEventListener('abort', cancel);
    }
  };

  return new UpdateNotice({
    running: native?.running ?? '',
    clock,
    now: Date.now,
    fetch,
    open: (url) => Linking.openURL(url),
    save: ({ enabled, dismissed }) => {
      void native?.savePreferences(enabled, dismissed).catch(() => log('update-notice: could not save update preferences'));
    },
    log,
  }, { enabled: native?.enabled ?? true, dismissed: native?.dismissed ?? null });
}
