import { createContext, useCallback, useContext, useEffect, useSyncExternalStore } from 'react';
import { fetchAvatar } from './api';
import { AvatarCache } from './avatarCache';

const cache = new AvatarCache((id, sha256, signal) => fetchAvatar(id, sha256, signal));
export const AvatarUnauthorized = createContext<(() => void) | null>(null);

export function clearAvatars(): void {
  cache.revokeAll();
}

const noPicture = { generation: 0, url: null };
const unsubscribe = () => {};

// behind: a small face, which gives way to the pictures beside messages
// (avatarCache.ts).
export function useAvatar(id: number, sha256?: string | null, behind = false): string | null {
  const onUnauthorized = useContext(AvatarUnauthorized);
  const key = id > 0 && sha256 ? `${String(id)}:${sha256}` : null;
  const subscribe = useCallback((listener: () => void) => key === null ? unsubscribe : cache.subscribe(key, listener, behind), [key, behind]);
  const snapshot = useCallback(() => key === null ? noPicture : cache.snapshot(key), [key]);
  const { generation, url } = useSyncExternalStore(subscribe, snapshot);
  // Eviction and retry timers advance this key's generation without a prop change.
  useEffect(() => {
    if (key !== null && sha256) void cache.request(key, id, sha256, onUnauthorized, behind);
  }, [key, id, sha256, generation, onUnauthorized, behind]);
  return url;
}

export function rejectAvatar(id: number, sha256: string, url: string): void {
  cache.broken(`${String(id)}:${sha256}`, url);
}
