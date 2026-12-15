// The kept operator sign-in's rules (#2857; ADR-012, the phone amendment):
// the words the form shows, which origin may keep one, what a restore's
// whoami answer means, and when a return to the app needs the prompt. No
// React Native, no storage: the native side (KeptSignInModule.kt) seals and
// opens; app/keptSignIn.ts puts the two together.
import type { WhoAmIResponseV1 } from './schema/generated';

// Why keeping is not offered: KeptSignInGate.Refusal's codes, and the origin
// rule, which only this side knows before signing in.
export type KeepRefusal =
  | 'not_release_build'
  | 'no_screen_lock'
  | 'no_strong_authentication'
  | 'no_hardware_key'
  | 'keystore_unavailable'
  | 'insecure_origin';

export interface KeepAvailability {
  readonly available: boolean;
  // Empty when available. A code this side does not know is shown as
  // keystore_unavailable's line.
  readonly reason: KeepRefusal | '';
}

// What the native module answers when it opens the record (restore at a cold
// start, unlock on a return).
export type KeptOpen =
  | { readonly state: 'none' }
  | { readonly state: 'opened'; readonly origin: string; readonly principal: number; readonly bearer: string }
  | { readonly state: 'ok' }
  | { readonly state: 'ended'; readonly reason: string }
  | { readonly state: 'retry'; readonly reason: string; readonly detail?: string };

// What sealing answers: sealed, or why not. Nothing is left on the phone after
// a refusal.
export type KeptSeal = { readonly ok: true } | { readonly ok: false; readonly code: 'refused' | 'cancelled' | 'failed'; readonly reason: string };

// The native module, as the app uses it (app/kept.ts wraps it; tests fake it).
export interface KeptPort {
  availability(): Promise<KeepAvailability>;
  stored(): Promise<boolean>;
  seal(origin: string, principal: number, bearer: string): Promise<KeptSeal>;
  restore(): Promise<KeptOpen>;
  unlock(): Promise<KeptOpen>;
  forget(): Promise<void>;
}

// keepableOrigin: https, a host and an optional port, nothing after it (item
// 4). The same rule as KeptSignInRecord.keepableOrigin.
export function keepableOrigin(origin: string): boolean {
  return /^https:\/\/[a-z0-9.\-[\]:]+$/i.test(origin);
}

// The form's words. The choice starts off; with it off the sign-in lasts only
// while the app is open.
export const keepText = {
  label: 'Keep me signed in on this phone',
  checking: 'Checking whether this phone can keep your sign-in…',
  on: 'Your sign-in will be sealed on this phone with its hardware keystore. Conch asks for your fingerprint, face or screen lock when it starts, after the screen locks and after 5 minutes away. It ends after 7 days unused or 14 days at most.',
  off: 'This sign-in will last only while the app is open, and you’ll be asked to sign in next time.',
  operatorOnly: 'An operator can stay signed in on this phone after entering the authenticator code.',
  notKeptByServer: 'This server does not keep operator sign-ins, so this one lasts only while the app is open.',
  sealFailed:
    'Conch couldn’t keep this sign-in on this phone and ended it. Sign in again. To continue without keeping it, leave “Keep me signed in on this phone” off.',
};

// refusalLine says why keeping is not offered, and that the sign-in stays in
// memory.
export function refusalLine(reason: string): string {
  const memory = 'so your sign-in will last only while the app is open';
  switch (reason) {
    case 'not_release_build':
      return `This build of Conch is not the signed release, ${memory}.`;
    case 'no_screen_lock':
      return `This phone has no screen lock, ${memory}. Set a PIN, pattern or password to keep it.`;
    case 'no_strong_authentication':
      return `This phone can’t confirm it’s you with a strong fingerprint or face unlock or its screen lock, ${memory}.`;
    case 'no_hardware_key':
      return `This phone has no hardware-backed keystore, ${memory}.`;
    case 'insecure_origin':
      return `Only a sign-in to an https:// server can be kept, ${memory}.`;
    default:
      return `This phone’s keystore is not available, ${memory}.`;
  }
}

// What the person reads when a kept sign-in was removed from the phone. The
// server's copy can be ended only while the app can read it; once the record
// cannot be opened, it idles out within 7 days.
export function endedLine(reason: string): string {
  const listed = 'Until it ends within 7 days, it stays listed in Your sign-ins, where another sign-in can end it now.';
  switch (reason) {
    case 'rejected':
      return 'Your kept sign-in has ended: it was signed out elsewhere, revoked or expired. Sign in again.';
    case 'lock_removed':
      return `Your kept sign-in was removed because this phone’s screen lock was turned off. Sign in again. ${listed}`;
    case 'key_invalidated':
      return `Your kept sign-in can no longer be opened on this phone (its key was reset, for example after a fingerprint was added or the screen lock changed), so it was removed. Sign in again. ${listed}`;
    case 'signed_out':
      return 'Signed out. The kept sign-in was removed from this phone.';
    default:
      return `Your kept sign-in could not be read, so it was removed. Sign in again. ${listed}`;
  }
}

// What the person reads when a kept sign-in stays sealed and unused for now.
export function retryLine(reason: string): string {
  switch (reason) {
    case 'unreachable':
      return 'Conch couldn’t check your kept sign-in with the server. It stays sealed on this phone. Try again when the server can be reached.';
    case 'cancelled':
      return 'Your kept sign-in is locked. Unlock it to continue.';
    case 'locked_out':
      return 'Too many tries. Wait a little, then try again; the phone may ask for its PIN, pattern or password.';
    default:
      return 'Conch couldn’t open your kept sign-in just now. It stays sealed on this phone. Try again.';
  }
}

// The whoami answer as restore sees it: the client's Result, by shape.
export type WhoAmIAnswer =
  | { readonly ok: true; readonly value: WhoAmIResponseV1 }
  | { readonly ok: false; readonly failure: string; readonly status?: number };

export type RestoreVerdict = 'confirmed' | 'rejected' | 'retry';

// restoreVerdict (item 6): confirmed only for the bound principal with the
// kept class; definitively rejected for a 401, another principal or a
// sign-in that is not kept; anything else (no answer, a 5xx, a 403, an answer
// of the wrong shape) keeps the record sealed and unused.
export function restoreVerdict(answer: WhoAmIAnswer, principal: number): RestoreVerdict {
  if (!answer.ok) return answer.status === 401 ? 'rejected' : 'retry';
  if (answer.value.id !== principal) return 'rejected';
  return answer.value.auth?.kept === true ? 'confirmed' : 'rejected';
}

// How long the app may be away before a return asks for the prompt (item 5).
export const keptAwayLimitMs = 5 * 60_000;

// KeptGate is the app-level gate in front of the UI while a kept sign-in is
// in use (item 5): a return to the foreground after the screen was locked, or
// after keptAwayLimitMs or more away, needs the prompt. Voice is not part of
// it: the gate hides screens, and nothing in the background is asked.
export class KeptGate {
  private awaySince: number | null = null;
  private lockedSince = false;

  // The app left the foreground. A second leave keeps the first time.
  left(now: number): void {
    this.awaySince ??= now;
  }

  // The screen was locked (the native "lock" event), wherever the app was.
  screenLocked(): void {
    this.lockedSince = true;
  }

  // The app is in front again: whether the prompt must run first. Either way
  // the gate starts counting afresh.
  returned(now: number): boolean {
    const away = this.awaySince;
    const need = this.lockedSince || (away !== null && now - away >= keptAwayLimitMs);
    this.awaySince = null;
    this.lockedSince = false;
    return need;
  }

  // A kept sign-in began or ended: nothing that happened before counts.
  reset(): void {
    this.awaySince = null;
    this.lockedSince = false;
  }
}
