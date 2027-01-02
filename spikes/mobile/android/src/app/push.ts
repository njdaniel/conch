// The push module's JavaScript side (push/ConchPushModule.kt, #2866): turning
// notifications on and off, the sign-in kept while they are on, and the tap
// that opened the app. The decisions are in logic/push.ts; this file is the
// wiring. POST_NOTIFICATIONS is asked here, when the person turns
// notifications on, never at launch or sign-in (§6.4).
import { NativeEventEmitter, NativeModules, PermissionsAndroid } from 'react-native';
import type { Told } from './notifications';
import { readTap, type NotificationPermission, type Tap } from '../logic/push';

interface Raw {
  distributors(): Promise<number>;
  notificationsAllowed(): Promise<boolean>;
  status(): Promise<{ state: string; reason: string | null }>;
  enable(origin: string, bearer: string, principalId: number, name: string, role: string, vapid: string, quiet: boolean, told: Told): Promise<string>;
  tell(origin: string, principalId: number, told: Told): Promise<null>;
  disable(): Promise<null>;
  reconcile(origin: string, principalId: number, channelIds: number[]): Promise<null>;
  forget(): Promise<null>;
  refresh(): Promise<null>;
  storedSession(): Promise<{ origin: string; bearer: string; principalId: number; name: string } | null>;
  takeTap(): Promise<unknown>;
}

const raw = NativeModules.ConchPush as Raw & object;

export interface StoredSession {
  readonly origin: string;
  readonly bearer: string;
  readonly principalId: number;
  readonly name: string;
}

export const push = {
  distributors: (): Promise<number> => raw.distributors(),
  allowed: (): Promise<boolean> => raw.notificationsAllowed(),
  status: (): Promise<{ state: string; reason: string | null }> => raw.status(),
  // role is from a fresh whoami; the native side keeps only a member's.
  enable: (origin: string, bearer: string, principalId: number, name: string, role: string, vapid: string, quiet: boolean, told: Told): Promise<string> =>
    raw.enable(origin, bearer, principalId, name, role, vapid, quiet, told),
  // What the app has learned about the person, for a wake with the app not
  // running (#3338): kept for the session's own profile only, and nothing
  // without one.
  tell: async (origin: string, principalId: number, told: Told): Promise<void> => {
    await raw.tell(origin, principalId, told);
  },
  // At open, after a fresh channel list: withdraw the shown notifications of
  // channels no longer in it (the session's own only).
  reconcile: async (origin: string, principalId: number, channelIds: readonly number[]): Promise<void> => {
    await raw.reconcile(origin, principalId, [...channelIds]);
  },
  // Deletes the server's registration with the credential, then everything
  // kept: notifications off, and the first step of sign-out.
  disable: async (): Promise<void> => {
    await raw.disable();
  },
  // The credential is already dead (a 401): local state only.
  forget: async (): Promise<void> => {
    await raw.forget();
  },
  refresh: async (): Promise<void> => {
    await raw.refresh();
  },
  async storedSession(): Promise<StoredSession | null> {
    const s = await raw.storedSession();
    if (s === null || typeof s.origin !== 'string' || typeof s.bearer !== 'string' || !Number.isSafeInteger(s.principalId)) return null;
    return { origin: s.origin, bearer: s.bearer, principalId: s.principalId, name: typeof s.name === 'string' ? s.name : '' };
  },
  async takeTap(): Promise<Tap | null> {
    return readTap(await raw.takeTap());
  },
};

// askPermission asks POST_NOTIFICATIONS, at the person's own action.
export async function askPermission(): Promise<NotificationPermission> {
  const answer = await PermissionsAndroid.request(PermissionsAndroid.PERMISSIONS.POST_NOTIFICATIONS);
  if (answer === PermissionsAndroid.RESULTS.GRANTED) return 'granted';
  return answer === PermissionsAndroid.RESULTS.NEVER_ASK_AGAIN ? 'never_ask_again' : 'denied';
}

export type PushEvent = { readonly type: 'state'; readonly state: string; readonly reason: string | null } | { readonly type: 'tap' };

// onPushEvent subscribes to the module's events; it returns the way to stop.
export function onPushEvent(listener: (event: PushEvent) => void): () => void {
  const emitter = new NativeEventEmitter(NativeModules.ConchPush);
  const subscription = emitter.addListener('ConchPushEvent', (e: unknown) => {
    const event = e as { type?: unknown; state?: unknown; reason?: unknown } | null;
    if (event?.type === 'tap') listener({ type: 'tap' });
    else if (event?.type === 'state' && typeof event.state === 'string') {
      listener({ type: 'state', state: event.state, reason: typeof event.reason === 'string' ? event.reason : null });
    }
  });
  return () => {
    subscription.remove();
  };
}
