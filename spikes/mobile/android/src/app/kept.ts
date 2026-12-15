// The kept sign-in module's JavaScript side (KeptSignInModule.kt, #2857), as
// the KeptPort of logic/kept.ts. Every answer is read by shape: anything the
// module did not mean is the safe side (not available, still sealed).
import { NativeModules } from 'react-native';
import type { KeepAvailability, KeepRefusal, KeptOpen, KeptPort, KeptSeal } from '../logic/kept';

interface Raw {
  availability(): Promise<unknown>;
  stored(): Promise<boolean>;
  seal(origin: string, principal: number, bearer: string): Promise<string>;
  restore(): Promise<unknown>;
  unlock(): Promise<unknown>;
  forget(): Promise<void>;
}

const raw = NativeModules.ConchKeptSignIn as (Raw & object) | undefined;

const refusals: readonly string[] = ['not_release_build', 'no_screen_lock', 'no_strong_authentication', 'no_hardware_key', 'keystore_unavailable', 'insecure_origin'];

function text(value: unknown): string {
  return typeof value === 'string' ? value : '';
}

function opened(value: unknown): KeptOpen {
  const v = (value ?? {}) as Record<string, unknown>;
  switch (v.state) {
    case 'none':
      return { state: 'none' };
    case 'ok':
      return { state: 'ok' };
    case 'ended':
      return { state: 'ended', reason: text(v.reason) };
    case 'opened':
      if (typeof v.origin === 'string' && typeof v.principal === 'number' && typeof v.bearer === 'string') {
        return { state: 'opened', origin: v.origin, principal: v.principal, bearer: v.bearer };
      }
      return { state: 'retry', reason: 'bridge' };
    default:
      return { state: 'retry', reason: text(v.reason) === '' ? 'bridge' : text(v.reason), detail: text(v.detail) };
  }
}

export const keptPort: KeptPort = {
  async availability(): Promise<KeepAvailability> {
    if (raw === undefined) return { available: false, reason: 'keystore_unavailable' };
    const v = ((await raw.availability()) ?? {}) as Record<string, unknown>;
    if (v.available === true) return { available: true, reason: '' };
    const reason = text(v.reason);
    return { available: false, reason: refusals.includes(reason) ? (reason as KeepRefusal) : 'keystore_unavailable' };
  },
  async stored() {
    if (raw === undefined) return false;
    return (await raw.stored()) === true;
  },
  async seal(origin, principal, bearer): Promise<KeptSeal> {
    if (raw === undefined) return { ok: false, code: 'refused', reason: 'keystore_unavailable' };
    try {
      await raw.seal(origin, principal, bearer);
      return { ok: true };
    } catch (e: unknown) {
      // React Native's rejection carries the module's code and, as its
      // message, a fixed reason or a class name; nothing else is read.
      const err = (e ?? {}) as { code?: unknown; message?: unknown };
      const code = err.code === 'refused' || err.code === 'cancelled' ? err.code : 'failed';
      return { ok: false, code, reason: text(err.message).replace(/[^\w]/g, '').slice(0, 64) };
    }
  },
  async restore() {
    if (raw === undefined) return { state: 'none' };
    return opened(await raw.restore());
  },
  async unlock() {
    if (raw === undefined) return { state: 'retry', reason: 'bridge' };
    return opened(await raw.unlock());
  },
  async forget() {
    if (raw === undefined) return;
    await raw.forget();
  },
};
