// The kept operator sign-in (#2857; ADR-012, the phone amendment): the native
// module's sealed record (KeptPort) and the API client, put together. No React
// Native here, so the unit tests drive it with a fake port and fetch.
//
// - keep seals a sign-in the server just marked kept. If it cannot be sealed,
//   the sign-in is ended on the server and in memory: a kept credential is
//   never left alive that this phone does not hold (the desktop's rule).
// - restore, at a cold start, opens the record behind the prompt and checks it
//   with GET /v1/whoami against the bound origin (item 6): confirmed is used;
//   definitively rejected is deleted (after a best-effort revoke when the
//   server still accepts the bearer); anything else stays sealed and unused,
//   and the bearer read for the check is dropped.
// - unlock is the gate on a return (item 5).
// - signOut, a removed lock and an invalidated key revoke on the server
//   best-effort while the bearer can still be read, then delete the record and
//   the key (item 7).
//
// The bearer and the origin go to hold (the diagnostics' redactor) the moment
// they are read, and no line written here carries either.
import { endedLine, keepableOrigin, keepText, refusalLine, restoreVerdict, retryLine, type KeepAvailability, type KeptPort } from '../logic/kept';
import type { ApiClient } from './client';

export type RestoreOutcome =
  | { readonly kind: 'none' }
  | { readonly kind: 'restored'; readonly principal: number; readonly name: string }
  | { readonly kind: 'ended'; readonly line: string }
  | { readonly kind: 'retry'; readonly line: string };

export type UnlockOutcome = { readonly kind: 'ok' } | { readonly kind: 'retry'; readonly line: string } | { readonly kind: 'ended'; readonly line: string };

export type KeepOutcome = { readonly ok: true } | { readonly ok: false; readonly line: string };

export interface KeptDeps {
  readonly port: KeptPort;
  readonly client: ApiClient;
  // A line for the diagnostics: never a bearer, an origin or a reason's detail
  // beyond a fixed code.
  readonly note: (message: string) => void;
  // Registers values the diagnostics must never show.
  readonly hold: (...secrets: string[]) => void;
}

export class KeptSignIn {
  private readonly deps: KeptDeps;
  private kept = false;

  constructor(deps: KeptDeps) {
    this.deps = deps;
  }

  // Whether the current sign-in is a kept one, sealed on this phone.
  get active(): boolean {
    return this.kept;
  }

  // availability: the native gate, and the origin rule (https only).
  async availability(origin: string): Promise<KeepAvailability> {
    if (!keepableOrigin(origin)) return { available: false, reason: 'insecure_origin' };
    try {
      return await this.deps.port.availability();
    } catch {
      return { available: false, reason: 'keystore_unavailable' };
    }
  }

  refusal(reason: string): string {
    return refusalLine(reason);
  }

  // Whether a sealed record is on the phone (no prompt).
  async stored(): Promise<boolean> {
    try {
      return await this.deps.port.stored();
    } catch {
      return false;
    }
  }

  // keep seals the sign-in the client now holds, which the server marked kept.
  // On any failure the sign-in is revoked best-effort and forgotten.
  async keep(origin: string, principal: number, bearer: string): Promise<KeepOutcome> {
    const { port, client, note, hold } = this.deps;
    hold(bearer, origin, origin.replace(/^https?:\/\//, ''));
    const sealed = await port.seal(origin, principal, bearer).catch(() => ({ ok: false as const, code: 'failed' as const, reason: 'bridge' }));
    if (sealed.ok) {
      this.kept = true;
      note('kept: sealed');
      return { ok: true };
    }
    note(`kept: not sealed (${sealed.code} ${sealed.reason})`);
    await client.revokeCurrent();
    client.signOut();
    return { ok: false, line: keepText.sealFailed };
  }

  // restore opens the record at a cold start and checks it (item 6).
  async restore(): Promise<RestoreOutcome> {
    const { port, client, note, hold } = this.deps;
    const opened = await port.restore().catch(() => ({ state: 'retry' as const, reason: 'bridge' }));
    switch (opened.state) {
      case 'none':
      case 'ok':
        return { kind: 'none' };
      case 'ended':
        note(`kept: removed (${opened.reason})`);
        this.kept = false;
        return { kind: 'ended', line: endedLine(opened.reason) };
      case 'retry':
        note(`kept: still sealed (${opened.reason})`);
        return { kind: 'retry', line: retryLine(opened.reason) };
      case 'opened':
        break;
    }
    const { origin, principal, bearer } = opened;
    hold(bearer, origin, origin.replace(/^https?:\/\//, ''));
    const answer = await client.checkKept(origin, bearer);
    const verdict = restoreVerdict(answer, principal);
    if (verdict === 'confirmed' && answer.ok) {
      client.adoptKept(origin, bearer);
      this.kept = true;
      note('kept: restored');
      return { kind: 'restored', principal, name: answer.value.name };
    }
    if (verdict === 'rejected') {
      // A 401 is already dead. Another principal, or a sign-in the server does
      // not call kept, is still alive there: end it before deleting it.
      const status = answer.ok ? 'class' : String(answer.status ?? '');
      if (answer.ok) await client.revokeCurrent({ origin, bearer });
      await port.forget().catch(() => undefined);
      this.kept = false;
      note(`kept: rejected (${status}), removed`);
      return { kind: 'ended', line: endedLine('rejected') };
    }
    note(`kept: still sealed (${answer.ok ? 'answer' : `${answer.failure} ${String(answer.status ?? 'no status')}`})`);
    return { kind: 'retry', line: retryLine('unreachable') };
  }

  // unlock is the gate's prompt on a return (item 5). An ended answer (the
  // lock removed, the key invalidated) revokes the bearer the client still
  // holds, best-effort; the caller then tears media down and signs out.
  async unlock(): Promise<UnlockOutcome> {
    const { port, client, note } = this.deps;
    const opened = await port.unlock().catch(() => ({ state: 'retry' as const, reason: 'bridge' }));
    switch (opened.state) {
      case 'ok':
      case 'opened':
        note('kept: unlocked');
        return { kind: 'ok' };
      case 'retry':
        note(`kept: still locked (${opened.reason})`);
        return { kind: 'retry', line: retryLine(opened.reason) };
      case 'none':
      case 'ended': {
        const reason = opened.state === 'none' ? 'missing' : opened.reason;
        note(`kept: removed (${reason})`);
        await client.revokeCurrent();
        await port.forget().catch(() => undefined);
        this.kept = false;
        return { kind: 'ended', line: endedLine(reason) };
      }
    }
  }

  // signOut ends a kept sign-in: the server first, while the bearer can be
  // read, then the record and the key. The caller has torn media down and
  // forgets the bearer after.
  async signOut(): Promise<void> {
    if (!this.kept) return;
    const { port, client, note } = this.deps;
    const told = await client.revokeCurrent();
    await port.forget().catch(() => undefined);
    this.kept = false;
    note(`kept: signed out (${told ? 'revoked' : 'not revoked'}), removed`);
  }

  // refused: the server refused the kept sign-in (a 401): it is dead there, so
  // only the record and the key are deleted.
  async refused(): Promise<void> {
    if (!this.kept) return;
    await this.deps.port.forget().catch(() => undefined);
    this.kept = false;
    this.deps.note('kept: refused by the server, removed');
  }

  // discard deletes a record that is still sealed (the person chose to forget
  // it from the restore screen). The bearer was never read, so the server's
  // copy is not told; it idles out.
  async discard(): Promise<void> {
    await this.deps.port.forget().catch(() => undefined);
    this.kept = false;
    this.deps.note('kept: forgotten without opening');
  }
}
