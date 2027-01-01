// The app's notification sequences (#2866), written against small ports so
// the unit tests drive them without React Native: turning notifications on,
// signing out, restoring the kept sign-in at launch, and opening a tap. The
// decisions they apply are logic/push.ts's.
import type { Result } from './client';
import type { BlocksState } from '../logic/blocks';
import type { DmResult } from '../logic/dm';
import type { ChannelV0, DMConversationV1, ListBlocksResponseV1, ListChannelsResponse, NotificationPreferencesV1, PushConfigV1, PutNotificationPreferencesRequestV1, WhoAmIResponseV1 } from '../logic/schema/generated';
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
  listBlocks(): Promise<DmResult<ListBlocksResponseV1>>;
}

// What the native side keeps about the person for when the app is not running
// (#3338, push/core/Told.kt): the preview switch and the blocked people. Absent
// is not known.
export interface Told {
  readonly preview?: boolean;
  readonly blocked?: readonly number[];
}

export interface NotificationsNative {
  distributors(): Promise<number>;
  enable(origin: string, bearer: string, principalId: number, name: string, role: string, vapid: string, quiet: boolean, told: Told): Promise<string>;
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
  let { preview } = prefs.value;
  const put = enablePreferences(prefs.value);
  if (put !== null) {
    const saved = await api.putNotificationPreferences(put);
    if (!saved.ok) return failed(pushWords.preferences);
    preview = saved.value.preview;
  }
  // The last thing asked before the native side is: a block made after this
  // answer is told to it by the Teller, in this order. Without an answer it is
  // not known, and the Teller tells it later.
  const blocks = await api.listBlocks();
  const bearer = api.secret;
  if (bearer === null || me.id < 1) return failed(pushWords.refused);
  const answer = await native.enable(api.server, bearer, me.id, me.name, me.role, offer.vapid, prefs.value.quiet_when_unreachable, {
    preview,
    ...(blocks.ok ? { blocked: blocks.value.blocks.map((b) => b.principal_id) } : {}),
  });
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

export interface TellPorts {
  session(): Session | null;
  // The bearer in use: an answer to an earlier sign-in's question is dropped.
  secret(): string | null;
  preferences(): Promise<Result<NotificationPreferencesV1>>;
  // The native registration's state: 'off' keeps nothing to be told.
  status(): Promise<{ readonly state: string }>;
  tell(origin: string, principalId: number, told: Told): Promise<void>;
}

// Teller keeps the native side's two values as the server has them while the
// app is open (#3338). The native side checks again whose they are.
export class Teller {
  // The list told last, as the block list holds it.
  private told: ReadonlySet<number> | null = null;

  constructor(private readonly ports: TellPorts) {}

  // blocks is called with every change of direct messages, and tells only a
  // list that is new: read at the start, on the server's signal, or changed
  // here.
  blocks(state: Pick<BlocksState, 'loaded' | 'blocked'>): void {
    const session = this.ports.session();
    if (!state.loaded || session === null || state.blocked === this.told) return;
    this.told = state.blocked;
    void this.ports.tell(session.origin, session.principalId, { blocked: [...state.blocked] }).catch(() => {
      this.told = null;
    });
  }

  // preview asks the server for the person's switch and tells it. It is asked
  // when the app starts and when it comes to the front, with notifications on.
  async preview(): Promise<void> {
    const session = this.ports.session();
    const secret = this.ports.secret();
    if (session === null || secret === null || (await this.ports.status()).state === 'off') return;
    const prefs = await this.ports.preferences();
    if (!prefs.ok || this.ports.secret() !== secret) return;
    await this.ports.tell(session.origin, session.principalId, { preview: prefs.value.preview });
  }
}

export interface FreshApi {
  whoami(): Promise<Result<WhoAmIResponseV1>>;
  channels(): Promise<Result<ListChannelsResponse>>;
  getDm(conversation: number): Promise<DmResult<DMConversationV1>>;
}

// fresh asks who this is, and only if it is still the tap's person, where the
// tap goes: the channel list, or the one conversation by its id.
async function fresh(tap: Tap, api: FreshApi): Promise<Fresh> {
  const who = await api.whoami();
  if (!who.ok) return who.failure === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'failed' };
  const principalId = who.value.id;
  if (principalId !== tap.principalId) return { kind: 'ok', principalId, channels: [] };
  if (tap.kind === 'channel') {
    const channels = await api.channels();
    if (!channels.ok) return channels.failure === 'unauthorized' ? { kind: 'unauthorized' } : { kind: 'failed' };
    return { kind: 'ok', principalId, channels: channels.value.channels };
  }
  const conversation = await api.getDm(tap.contextId);
  if (conversation.ok) return { kind: 'conversation', principalId, conversation: conversation.value };
  switch (conversation.failure) {
    case 'unauthorized':
      return { kind: 'unauthorized' };
    case 'network':
    case 'rate_limited':
      return { kind: 'failed' };
    default:
      return { kind: 'conversation', principalId, conversation: null };
  }
}

export type TapOutcome =
  | TapDestination
  // The tap was another server's or account's: discarded, nothing opened.
  | { readonly kind: 'discarded' };

// openTap decides where a tap goes. Nothing is asked of any server unless the
// tap is for the session signed in now; then whoami and the channel list, or the
// conversation, are asked afresh, with the session's own credential, and the
// answer decides.
export async function openTap(tap: Tap, session: Session | null, api: FreshApi): Promise<TapOutcome> {
  const audience = tapAudience(tap, session);
  if (audience === 'other') return { kind: 'discarded' };
  if (audience === 'signed_out') return { kind: 'sign_in' };
  return tapDestination(tap, await fresh(tap, api));
}

export interface TapPorts {
  // The tap that is waiting, once (push.takeTap).
  take(): Promise<Tap | null>;
  session(): Session | null;
  secret(): string | null;
  readonly api: FreshApi;
  open(outcome: TapOutcome): void;
}

// Taps opens notification taps, one destination for each. The last tap wins:
// of two in quick succession only the second's destination is shown, however
// long the first one's answers take. And what was asked with one sign-in is
// never opened in another.
export class Taps {
  private started = false;
  private last = 0;

  constructor(private readonly ports: TapPorts) {}

  // start: the kept sign-in is restored, or there is none. Until then a tap
  // waits, or the one that started the app would find nobody signed in and be
  // dropped.
  start(): Promise<void> {
    this.started = true;
    return this.handle();
  }

  async handle(): Promise<void> {
    if (!this.started) return;
    const tap = await this.ports.take().catch(() => null);
    if (tap === null) return;
    const mine = ++this.last;
    const secret = this.ports.secret();
    const outcome = await openTap(tap, this.ports.session(), this.ports.api);
    if (mine === this.last && this.ports.secret() === secret) this.ports.open(outcome);
  }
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
