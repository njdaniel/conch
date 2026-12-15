// The app's notification sequences (#2866), written against small ports so
// the unit tests drive them without React Native: turning notifications on,
// signing out, restoring the kept sign-in at launch, and opening a tap. The
// decisions they apply are logic/push.ts's.
import type { Result } from './client';
import type { ChannelV0, ListChannelsResponse, NotificationPreferencesV1, PushConfigV1, PutNotificationPreferencesRequestV1, WhoAmIResponseV1 } from '../logic/schema/generated';
import { enablePreferences, offerFor, pushWords, tapAudience, tapDestination, type Fresh, type NotificationPermission, type Session, type Tap, type TapDestination } from '../logic/push';

// Only a member's sign-in is ever kept on the phone for notifications (#2866
// security review): an operator gets approvals through ntfy (ADR-000 D7), and
// an operator's bearer is never persisted here. The role always comes from a
// fresh whoami.
export function mayKeep(who: WhoAmIResponseV1): boolean {
  return who.role === 'member';
}

export interface NotificationsApi {
  readonly server: string;
  readonly secret: string | null;
  whoami(): Promise<Result<WhoAmIResponseV1>>;
  pushConfig(): Promise<Result<PushConfigV1>>;
  notificationPreferences(): Promise<Result<NotificationPreferencesV1>>;
  putNotificationPreferences(body: PutNotificationPreferencesRequestV1): Promise<Result<NotificationPreferencesV1>>;
}

export interface NotificationsNative {
  distributors(): Promise<number>;
  enable(origin: string, bearer: string, principalId: number, name: string, role: string, vapid: string, quiet: boolean): Promise<string>;
}

export interface TurnOnResult {
  // The native state to show: 'pending' while ntfy answers, or 'failed'.
  readonly state: 'pending' | 'failed';
  readonly line: string;
}

// turnOn runs the person's "Turn on notifications": who is signed in (a
// member only, from a fresh whoami), the server, the phone's distributor,
// then the OS permission (asked only when the rest can work), then the
// server-side policy, then the native registration.
export async function turnOn(api: NotificationsApi, native: NotificationsNative, ask: () => Promise<NotificationPermission>): Promise<TurnOnResult> {
  const failed = (line: string): TurnOnResult => ({ state: 'failed', line });
  const who = await api.whoami();
  if (!who.ok) return failed(pushWords.unknown);
  if (!mayKeep(who.value)) return failed(pushWords.operator);
  const me = who.value;
  const config = await api.pushConfig();
  const distributors = await native.distributors();
  let offer = offerFor(config.ok ? config.value : null, distributors, null);
  if (offer.kind === 'ready') offer = offerFor(config.ok ? config.value : null, distributors, await ask());
  if (offer.kind !== 'ready') return failed(pushWords[offer.kind]);
  const prefs = await api.notificationPreferences();
  if (!prefs.ok) return failed(pushWords.preferences);
  const put = enablePreferences(prefs.value);
  if (put !== null) {
    const saved = await api.putNotificationPreferences(put);
    if (!saved.ok) return failed(pushWords.preferences);
  }
  const bearer = api.secret;
  if (bearer === null || me.id < 1) return failed(pushWords.refused);
  const answer = await native.enable(api.server, bearer, me.id, me.name, me.role, offer.vapid, prefs.value.quiet_when_unreachable);
  if (answer === 'pending') return { state: 'pending', line: pushWords.pending };
  if (answer === 'refused_role') return failed(pushWords.operator);
  return failed(answer === 'no_distributor' ? pushWords.no_distributor : pushWords.refused);
}

export interface SignOutPorts {
  tearDownMedia(): Promise<void>;
  stopPeople(): void;
  // Deletes the push registration with the still-live credential, then the
  // kept sign-in (push.disable).
  endPush(): Promise<void>;
  // DELETE /v1/credentials/current.
  revoke(): Promise<unknown>;
  // Forgets the bearer in memory.
  forget(): void;
}

// signOutAll: media first (M-K3), then the push registration while the
// credential still works, then the credential itself on the server, and the
// bearer last. A failing step stops none of the rest: a teardown that throws
// still ends the push registration, revokes the credential and forgets it.
export async function signOutAll(p: SignOutPorts): Promise<void> {
  try {
    await p.tearDownMedia();
    p.stopPeople();
  } catch {
    // Media is best effort here; what follows is not.
  } finally {
    try {
      await p.endPush().catch(() => undefined);
      await p.revoke().catch(() => undefined);
    } finally {
      p.forget();
    }
  }
}

// keptIsOther: a sign-in kept from before is for another server or account
// than the one just signed in, so it is ended before this one is used.
export function keptIsOther(kept: { readonly origin: string; readonly principalId: number } | null, origin: string, principalId: number): boolean {
  return kept !== null && (kept.origin !== origin || kept.principalId !== principalId);
}

export type ForegroundAction =
  // Check the registration with the server (push.refresh).
  | 'refresh'
  // The account is no longer a member: end notifications (push.disable).
  | 'disable'
  // No answer, or the credential is dead (that path forgets it): nothing here.
  | 'none';

// foregroundAction reads a fresh whoami when the app comes to the front with
// a kept sign-in.
export function foregroundAction(who: Result<WhoAmIResponseV1>): ForegroundAction {
  if (!who.ok) return 'none';
  return mayKeep(who.value) ? 'refresh' : 'disable';
}

export interface FreshApi {
  whoami(): Promise<Result<WhoAmIResponseV1>>;
  channels(): Promise<Result<ListChannelsResponse>>;
}

function freshFrom(who: Result<WhoAmIResponseV1>, channels: Result<ListChannelsResponse> | null): Fresh {
  if (!who.ok) return who.failure === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'failed' };
  if (channels === null || !channels.ok) return channels !== null && !channels.ok && channels.failure === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'failed' };
  return { kind: 'ok', principalId: who.value.id, channels: channels.value.channels };
}

export type TapOutcome =
  | TapDestination
  // The tap was another server's or account's: discarded, nothing opened.
  | { readonly kind: 'discarded' };

// openTap decides where a tap goes. Nothing is asked of any server unless the
// tap is for the session signed in now; then whoami and the channel list are
// asked afresh, with the session's own credential, and the answer decides.
export async function openTap(tap: Tap, session: Session | null, api: FreshApi): Promise<TapOutcome> {
  const audience = tapAudience(tap, session);
  if (audience === 'other') return { kind: 'discarded' };
  if (audience === 'signed_out') return { kind: 'sign_in' };
  const who = await api.whoami();
  const channels = who.ok ? await api.channels() : null;
  return tapDestination(tap, freshFrom(who, channels));
}

export type Restored =
  | { readonly kind: 'signed_in'; readonly id: number; readonly name: string }
  // The kept credential is dead, or someone else's: it is forgotten.
  | { readonly kind: 'signed_out' }
  // The credential works but is not a member's: notifications end (the
  // registration deleted with it, push.disable) and nothing is restored.
  | { readonly kind: 'not_member' }
  // The server did not answer: the kept sign-in is used as kept.
  | { readonly kind: 'offline'; readonly id: number; readonly name: string };

// restoreCheck reads whoami's answer for a kept sign-in.
export function restoreCheck(kept: { readonly principalId: number; readonly name: string }, who: Result<WhoAmIResponseV1>): Restored {
  if (who.ok) {
    if (who.value.id !== kept.principalId) return { kind: 'signed_out' };
    if (!mayKeep(who.value)) return { kind: 'not_member' };
    return { kind: 'signed_in', id: who.value.id, name: who.value.name };
  }
  return who.failure === 'unauthorized' ? { kind: 'signed_out' } : { kind: 'offline', id: kept.principalId, name: kept.name };
}

export type { ChannelV0 };
