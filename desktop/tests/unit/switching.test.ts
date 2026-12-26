// Switching servers never asks for a sign-in again when one is kept (issue
// #2724): the switch matrix over the sign-in kinds, the background restore
// for a server that did not answer, and the confirmation (then revocation)
// before a switch ends an operator's window-only sign-in.
import { afterEach, describe, expect, it, vi } from 'vitest';

import type { HealthResult } from '../../main/compat.ts';
import { Invites } from '../../main/invites.ts';
import { TeardownHooks } from '../../main/profiles/hooks.ts';
import { ProfilesService, RESTORE_BACKOFF_MS, type StoredCheck } from '../../main/profiles/service.ts';
import { ProfileStore } from '../../main/profiles/store.ts';
import type { Account } from '../../main/profiles/switch.ts';
import type { Classification } from '../../main/vault/vault.ts';
import { fakeFactory, fakeVault, memoryFiles, ORIGIN_A, ORIGIN_B, type FakeActivation } from './profiles-support.ts';

type Revoked = 'ended' | 'unconfirmed' | 'unsent';

// What each server says: whether /healthz and whoami answer, and who a
// credential is. Tests change it between switches.
interface Server {
  health: 'up' | 'down' | 'unsupported' | (() => Promise<HealthResult>);
  whoami: 'up' | 'down' | 'rejected' | (() => Promise<StoredCheck>);
  account: Account | null;
}

const MEMBER: Account = { id: 7, name: 'ada', lasting: true, guest: false };
const KEPT_OPERATOR: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'kept' };
const WINDOW_OPERATOR: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'password' };
const GUEST: Account = { id: 99, name: 'guest', lasting: false, guest: true };

// Short enough for real timers; the schedule itself is checked with fake ones.
const FAST = [5, 5, 5, 5];

async function setup(options: { classification?: Classification; backoff?: readonly number[]; revokeBoundMs?: number } = {}) {
  const log: string[] = [];
  const files = memoryFiles();
  const store = new ProfileStore(files);
  const vault = fakeVault(options.classification ?? { kind: 'protected' });
  const factory = fakeFactory(log);
  const hooks = new TeardownHooks();
  const servers = new Map<string, Server>();
  const server = (origin: string): Server => {
    let s = servers.get(origin);
    if (s === undefined) {
      s = { health: 'up', whoami: 'up', account: null };
      servers.set(origin, s);
    }
    return s;
  };
  const revoked: [string, string][] = [];
  const verified: string[] = [];
  const service = new ProfilesService({
    store,
    vault,
    hooks,
    createActivation: factory.create,
    probe: () => Promise.resolve('ok'),
    platform: 'linux',
    now: () => 0,
    log: (line) => log.push(`log: ${line}`),
    compat: { servers: ['v1.0.0'], override: false },
    desktopVersion: '0.0.0',
    readHealth: (origin) => {
      const h = server(origin).health;
      if (typeof h === 'function') return h();
      if (h === 'down') return Promise.resolve({ kind: 'unreachable' });
      return Promise.resolve({ kind: 'answered', version: h === 'up' ? 'v1.0.0' : 'v9.9.9' });
    },
    readSweepHealth: () => Promise.resolve({ kind: 'unreachable' }),
    verifyStored: (origin) => {
      verified.push(origin);
      const s = server(origin);
      if (typeof s.whoami === 'function') return s.whoami();
      if (s.whoami === 'down') return Promise.resolve({ kind: 'unreachable' });
      if (s.whoami === 'rejected' || s.account === null) return Promise.resolve({ kind: 'rejected' });
      return Promise.resolve({ kind: 'account', account: s.account });
    },
    revokeStored: (origin, token) => {
      revoked.push([origin, token]);
      return Promise.resolve('ended');
    },
    restoreBackoffMs: options.backoff ?? FAST,
    ...(options.revokeBoundMs === undefined ? {} : { revokeBoundMs: options.revokeBoundMs }),
  });
  await service.start();
  await service.swept;
  const active = (): FakeActivation => {
    const last = factory.made.at(-1);
    if (last === undefined) throw new Error('no activation');
    return last;
  };
  const add = async (origin: string): Promise<string> => {
    const added = await service.add(origin);
    if (!added.ok) throw new Error('add failed');
    return added.id;
  };
  return { service, store, files, vault, factory, hooks, log, server, revoked, verified, active, add };
}

type Setup = Awaited<ReturnType<typeof setup>>;

const settle = (ms = 40): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));

// No credential is ever in a log line, a view or a notice.
function noSecret(s: Setup, ...tokens: string[]): void {
  const said = [...s.log, JSON.stringify(s.service.view()), s.service.traySignInStatus() ?? ''].join('\n');
  for (const token of tokens) expect(said).not.toContain(token);
}

afterEach(() => {
  vi.useRealTimers();
});

describe('the switch matrix: A→B→A by sign-in kind', () => {
  // kind, how A signs in, whether the switch away asks first, and whether A
  // starts signed in again with no sign-in.
  type Kind = 'member kept' | 'member held (no protected storage)' | 'member unkept (Keep unticked)' | 'operator kept' | 'operator window-only' | 'guest';
  const rows: readonly (readonly [Kind, boolean, boolean])[] = [
    ['member kept', false, true],
    ['member held (no protected storage)', false, true],
    ['member unkept (Keep unticked)', false, true],
    ['operator kept', false, true],
    ['operator window-only', true, false],
    ['guest', false, false],
  ];

  async function signIn(s: Setup, kind: Kind, a: string): Promise<void> {
    await s.service.switchTo(a);
    s.active().held = 'tok-a';
    switch (kind) {
      case 'member kept':
      case 'member held (no protected storage)':
        s.server(ORIGIN_A).account = MEMBER;
        expect(await s.service.signedIn(MEMBER)).toBe(true);
        return;
      case 'member unkept (Keep unticked)':
        s.server(ORIGIN_A).account = MEMBER;
        await s.service.setKeep(false);
        expect(await s.service.signedIn(MEMBER)).toBe(true);
        return;
      case 'operator kept':
        s.server(ORIGIN_A).account = KEPT_OPERATOR;
        expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toBe(true);
        return;
      case 'operator window-only':
        s.server(ORIGIN_A).account = WINDOW_OPERATOR;
        expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
        return;
      case 'guest':
        expect(await s.service.signedIn(GUEST)).toBe(true);
        return;
    }
  }

  it.each(rows)('%s: asks first %s, signed in again with no sign-in %s', async (kind, asks, restored) => {
    const s = await setup(kind === 'member held (no protected storage)' ? { classification: { kind: 'sessionOnly', reason: 'insecure-backend' } } : {});
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await signIn(s, kind, a);
    const first = s.active();

    if (asks) {
      expect(await s.service.switchTo(b)).toBe('operator-window-only');
      // Nothing was switched, ended or revoked.
      expect(s.active()).toBe(first);
      expect(first.token()).toBe('tok-a');
      expect(s.revoked).toEqual([]);
      expect(await s.service.switchTo(b, { endOperatorSignIn: true })).toBe(true);
    } else {
      expect(await s.service.switchTo(b)).toBe(true);
    }
    expect(s.active().profileId).toBe(b);
    expect(await s.service.switchTo(a)).toBe(true);
    const again = s.active();
    expect(again).not.toBe(first);
    expect(again.spec.token).toBe(restored ? 'tok-a' : null);
    // Never a sign-in prompt's notice for a kept sign-in.
    if (restored) expect(s.service.view().notice).toBeNull();
    noSecret(s, 'tok-a');
  });
});

describe('leaving an operator’s window-only sign-in', () => {
  async function operator(options: Parameters<typeof setup>[0] = {}) {
    const s = await setup(options);
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
    expect(s.service.view().notice).toBe('operator-window-only');
    expect(s.service.windowOnlyOperator()).toBe(true);
    return { s, a, b };
  }

  it('is refused without the confirmation, to another server and to the server list alike', async () => {
    const { s, b } = await operator();
    const made = s.factory.made.length;
    expect(await s.service.switchTo(b)).toBe('operator-window-only');
    expect(await s.service.switchTo(null)).toBe('operator-window-only');
    expect(s.factory.made).toHaveLength(made);
    expect(s.active().done).toEqual([]);
    expect(s.active().signedOut).toBe(false);
  });

  it('with it, ends the sign-in after the sockets close and before the requests are aborted, and logs one fixed line', async () => {
    const { s, b } = await operator();
    const n = String(s.factory.made.length - 1);
    expect(await s.service.switchTo(b, { endOperatorSignIn: true })).toBe(true);
    const order = s.log.filter((line) => line.startsWith(`${n}:`) && !line.includes(":open"));
    expect(order).toEqual([`${n}:sockets`, `${n}:sign-out`, `${n}:requests`, `${n}:renderer`]);
    expect(s.log).toContain('log: conch-desktop: a window-only operator sign-in was ended by a switch: ended');
    expect(s.service.windowOnlyOperator()).toBe(false);
    noSecret(s, 'tok-op');
  });

  it.each<[string, () => Promise<Revoked>, Revoked]>([
    ['unconfirmed', () => Promise.resolve('unconfirmed'), 'unconfirmed'],
    ['unsent', () => Promise.resolve('unsent'), 'unsent'],
    ['never answered (bounded)', () => new Promise<Revoked>(() => undefined), 'unconfirmed'],
  ])('a revocation %s still switches, and says so in one fixed line', async (_name, signOut, said) => {
    const { s, b } = await operator({ revokeBoundMs: 20 });
    s.active().signOut = signOut;
    expect(await s.service.switchTo(b, { endOperatorSignIn: true })).toBe(true);
    expect(s.active().profileId).toBe(b);
    expect(s.log.filter((line) => line.includes('ended by a switch'))).toEqual([`log: conch-desktop: a window-only operator sign-in was ended by a switch: ${said}`]);
  });

  // Security review of #2724 (S1): a switch asked while the operator's
  // sign-in was still being recorded. The decision is made at teardown.
  it('a switch asked while the sign-in is still being recorded still ends it at the server', async () => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const window = s.active();
    window.held = 'tok-op';
    s.hooks.media('voice', () => settle(10));
    const recording = s.service.signedIn(WINDOW_OPERATOR);
    expect(await s.service.switchTo(b)).toBe(true);
    await recording;
    expect(window.signedOut).toBe(true);
    expect(s.log).toContain('log: conch-desktop: a window-only operator sign-in was ended by a switch: ended');
    expect(s.active().profileId).toBe(b);
  });

  it('a sign-in recorded only after its window was left is revoked, not left live', async () => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const window = s.active();
    window.held = 'tok-op';
    // The binding is written slowly; the switch finishes first.
    let release = (): void => undefined;
    const slow = new Promise<void>((resolve) => {
      release = resolve;
    });
    const files = s.files;
    const write = (text: string): Promise<void> => files.write(text);
    const original = Object.getOwnPropertyDescriptor(files, 'write');
    let first = true;
    Object.defineProperty(files, 'write', {
      configurable: true,
      value: async (text: string): Promise<void> => {
        if (!first) return write(text);
        first = false;
        if (original !== undefined) Object.defineProperty(files, 'write', original);
        await slow;
        return write(text);
      },
    });
    const recording = s.service.signedIn(WINDOW_OPERATOR);
    const switching = s.service.switchTo(b);
    await vi.waitFor(() => {
      expect(s.active().profileId).toBe(b);
    });
    expect(window.signedOut).toBe(false);
    release();
    expect(await recording).toBe(true);
    expect(await switching).toBe(true);
    await vi.waitFor(() => {
      expect(s.revoked).toEqual([[ORIGIN_A, 'tok-op']]);
    });
    noSecret(s, 'tok-op');
  });

  it('a member’s sign-in recorded after its window was left is not revoked', async () => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-a';
    const recording = s.service.signedIn(MEMBER);
    await s.service.switchTo(b);
    await recording;
    await settle();
    expect(s.revoked).toEqual([]);
  });

  it('is never held across the switch (ADR-012): coming back starts signed out and reads nothing kept', async () => {
    const { s, a, b } = await operator();
    await s.service.switchTo(b, { endOperatorSignIn: true });
    await s.service.switchTo(a);
    expect(s.active().spec.token).toBeNull();
    expect(s.vault.secrets.size).toBe(0);
  });

  it('asks nothing once that sign-in has gone from the window (signed out, or a 401)', async () => {
    const { s, b } = await operator();
    s.active().held = null;
    expect(await s.service.switchTo(b)).toBe(true);
  });

  it('asks nothing after a sign-out, which ends it anyway', async () => {
    const { s, b } = await operator();
    await s.service.signOut();
    expect(s.service.windowOnlyOperator()).toBe(false);
    expect(await s.service.switchTo(b)).toBe(true);
  });

  it('an invite that would switch is refused with the handle kept, and opens once confirmed', async () => {
    const { s, b } = await operator();
    let now = 10_000;
    const invites = new Invites({ profiles: s.service, voiceRunning: () => false, now: () => now, log: () => undefined });
    const checked = invites.check(`${ORIGIN_B}/app/#/invite/abcdefgh`);
    if (!checked.ok) throw new Error('refused');
    now += 5_000;
    const made = s.factory.made.length;
    expect(await invites.accept(checked.handle, { profile: b })).toEqual({ ok: false, refusal: 'operator-window-only' });
    expect(s.factory.made).toHaveLength(made);
    expect(s.active().token()).toBe('tok-op');
    // The handle was kept: the confirmed choice uses it.
    expect(await invites.accept(checked.handle, { profile: b }, { endOperatorSignIn: true })).toEqual({ ok: true, switched: true });
    expect(s.active().profileId).toBe(b);
    expect(s.log).toContain('log: conch-desktop: a window-only operator sign-in was ended by a switch: ended');
    expect(invites.take()).toBe('abcdefgh');
  });

  it('an invite for a new server entry is refused before anything is added', async () => {
    const { s } = await operator();
    let now = 10_000;
    const invites = new Invites({ profiles: s.service, voiceRunning: () => false, now: () => now, log: () => undefined });
    const checked = invites.check('https://c.example/app/#/invite/abcdefgh');
    if (!checked.ok) throw new Error('refused');
    now += 5_000;
    const count = s.store.list().length;
    expect(await invites.accept(checked.handle, { add: true })).toEqual({ ok: false, refusal: 'operator-window-only' });
    expect(s.store.list()).toHaveLength(count);
  });

  it('an invite for the profile in force needs no confirmation: nothing switches', async () => {
    const { s, a } = await operator();
    let now = 10_000;
    const invites = new Invites({ profiles: s.service, voiceRunning: () => false, now: () => now, log: () => undefined });
    const checked = invites.check(`${ORIGIN_A}/app/#/invite/abcdefgh`);
    if (!checked.ok) throw new Error('refused');
    now += 5_000;
    expect(await invites.accept(checked.handle, { profile: a })).toEqual({ ok: true, switched: false });
    expect(s.active().token()).toBe('tok-op');
  });
});

// Issue #3047: a guest's sign-in is kept nowhere, so a switch away from it
// ends it at its own origin, as sign-out and quit do. A member's or
// operator's kept sign-in, one held in memory and a pasted credential are
// never ended by a switch, and a server that does not answer holds the
// switch no longer than the revoke bound.
describe('leaving a guest’s sign-in (issue #3047)', () => {
  const guestLines = (s: Setup): string[] => s.log.filter((line) => line.includes('guest sign-in was ended by a switch'));

  it.each<[string, (s: Setup, b: string) => Promise<boolean | string | { readonly refusal: string }>]>([
    ['to another server', (s, b) => s.service.switchTo(b)],
    ['to the server list', (s) => s.service.switchTo(null)],
  ])('a switch %s ends it at its own origin, after the sockets close and before the requests are aborted', async (_name, leave) => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const window = s.active();
    window.held = 'tok-guest';
    expect(await s.service.signedIn(GUEST)).toBe(true);
    const n = String(s.factory.made.length - 1);
    // Never asks first: there is nothing to keep.
    expect(await leave(s, b)).toBe(true);
    expect(window.signedOut).toBe(true);
    const order = s.log.filter((line) => line.startsWith(`${n}:`) && !line.includes(':open'));
    expect(order).toEqual([`${n}:sockets`, `${n}:sign-out`, `${n}:requests`, `${n}:renderer`]);
    expect(guestLines(s)).toEqual(['log: conch-desktop: a guest sign-in was ended by a switch: ended']);
    // Through the window's own sign-out, at its own origin: not a second request.
    expect(s.revoked).toEqual([]);
    noSecret(s, 'tok-guest');
  });

  // Each row leaves profile A signed in some other way and B as a guest, then
  // switches A→B→the server list: A's sign-in is never ended, B's always is.
  it.each<[string, Parameters<typeof setup>[0], (s: Setup) => Promise<void>]>([
    ['a member’s kept sign-in', {}, async (s) => {
      s.server(ORIGIN_A).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
      expect(s.vault.secrets.size).toBe(1);
    }],
    ['a member’s sign-in held in memory (no protected storage)', { classification: { kind: 'sessionOnly', reason: 'insecure-backend' } }, async (s) => {
      s.server(ORIGIN_A).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    }],
    ['a member’s sign-in after a guest’s in the same window', {}, async (s) => {
      expect(await s.service.signedIn(GUEST)).toBe(true);
      s.server(ORIGIN_A).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    }],
    ['an operator’s kept sign-in', {}, async (s) => {
      s.server(ORIGIN_A).account = KEPT_OPERATOR;
      expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toBe(true);
    }],
    ['a pasted guest credential (Operators and scripts)', {}, async (s) => {
      s.active().account = GUEST;
      expect(await s.service.keptCredential()).toBe(true);
    }],
  ])('never ends %s; the guest’s on the next profile it does', async (_name, options, signIn) => {
    const s = await setup(options);
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const first = s.active();
    first.held = 'tok-a';
    await signIn(s);
    expect(await s.service.switchTo(b)).toBe(true);
    expect(first.signedOut).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(guestLines(s)).toEqual([]);
    const second = s.active();
    second.held = 'tok-guest';
    expect(await s.service.signedIn(GUEST)).toBe(true);
    expect(await s.service.switchTo(null)).toBe(true);
    expect(second.signedOut).toBe(true);
    expect(first.signedOut).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(guestLines(s)).toEqual(['log: conch-desktop: a guest sign-in was ended by a switch: ended']);
    noSecret(s, 'tok-a', 'tok-guest');
  });

  // The race in ipc.ts's bound() (PR #3108's security review): a guest's
  // sign-in on profile A is recorded only once B is in force, so signedIn
  // sees B's window and B's credential. The checks at the switch (and, for a
  // pasted credential, at signedIn as well) keep B's credential from being
  // taken for the guest's: leaving B never revokes it.
  it.each<[string, Parameters<typeof setup>[0], (s: Setup) => Promise<void>]>([
    // Caught by the switch's #mayHoldNow check.
    ['a member’s sign-in kept in the vault this run', {}, async (s) => {
      s.server(ORIGIN_B).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
      expect(s.vault.secrets.size).toBe(1);
    }],
    // Caught by the switch's #held check.
    ['a member’s sign-in held in memory (no protected storage)', { classification: { kind: 'sessionOnly', reason: 'insecure-backend' } }, async (s) => {
      s.server(ORIGIN_B).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
      expect(s.vault.secrets.size).toBe(0);
    }],
    // #notMinted, checked both at signedIn and at the switch.
    ['a pasted operator credential, for this window only', {}, async (s) => {
      s.active().account = WINDOW_OPERATOR;
      expect(await s.service.keptCredential()).toBe(true);
    }],
    ['a pasted member credential, kept', {}, async (s) => {
      s.active().account = MEMBER;
      expect(await s.service.keptCredential()).toBe(true);
      expect(s.vault.secrets.size).toBe(1);
    }],
  ])('a guest’s sign-in recorded while B holds %s never revokes B’s on the switch away', async (_name, options, signIn) => {
    const s = await setup(options);
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    expect(await s.service.switchTo(b)).toBe(true);
    const window = s.active();
    window.held = 'tok-b';
    await signIn(s);
    // The guest's sign-in on A lands now, with B in force.
    expect(await s.service.signedIn(GUEST)).toBe(true);
    expect(await s.service.switchTo(a, { endOperatorSignIn: true })).toBe(true);
    expect(s.active().profileId).toBe(a);
    expect(window.signedOut).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(guestLines(s)).toEqual([]);
    noSecret(s, 'tok-b');
  });

  // The race closed at its source (issue #3109): bound() passes the window the
  // sign-in was made in, so an account that arrives once B is in force
  // changes nothing of B's: not its records (#guest, #windowOnly), its
  // binding or its notice. B's window-only operator still asks first, and the
  // switch away logs the class it really ended. A's own credential, which the
  // switch away from A forgot unrevoked, is the one that sign-in minted: it
  // is ended at A's origin (issue #3114), and nothing of B's is sent.
  const operatorLine = 'log: conch-desktop: a window-only operator sign-in was ended by a switch: ended';
  const guestLine = 'log: conch-desktop: a guest sign-in was ended by a switch: ended';
  it.each<[string, Account, (s: Setup) => Promise<void>, { readonly asks: boolean; readonly ended: boolean; readonly lines: readonly string[] }]>([
    ['a window-only operator’s; a guest’s account arrives', GUEST, async (s) => {
      s.server(ORIGIN_B).account = WINDOW_OPERATOR;
      expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
    }, { asks: true, ended: true, lines: [operatorLine] }],
    ['a window-only operator’s; a member’s account arrives', MEMBER, async (s) => {
      s.server(ORIGIN_B).account = WINDOW_OPERATOR;
      expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
    }, { asks: true, ended: true, lines: [operatorLine] }],
    ['a guest’s; a member’s account arrives', MEMBER, async (s) => {
      expect(await s.service.signedIn(GUEST)).toBe(true);
    }, { asks: false, ended: true, lines: [guestLine] }],
    ['a member’s kept sign-in; a guest’s account arrives', GUEST, async (s) => {
      s.server(ORIGIN_B).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    }, { asks: false, ended: false, lines: [] }],
  ])('B holds %s from A’s window: B is untouched', async (_name, arriving, signIn, expected) => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const left = s.active();
    left.held = 'tok-a';
    expect(await s.service.switchTo(b)).toBe(true);
    const window = s.active();
    window.held = 'tok-b';
    await signIn(s);
    const bound = s.store.get(b)?.principal ?? null;
    const notice = s.service.view().notice;
    // A's sign-in completes now, with B in force.
    expect(await s.service.signedIn(arriving, undefined, undefined, left)).toBe(true);
    expect(s.store.get(b)?.principal ?? null).toEqual(bound);
    expect(s.service.view().notice).toBe(notice);
    expect(s.service.windowOnlyOperator()).toBe(expected.asks);
    if (expected.asks) {
      expect(await s.service.switchTo(a)).toBe('operator-window-only');
      expect(s.active()).toBe(window);
      expect(window.token()).toBe('tok-b');
    }
    expect(await s.service.switchTo(a, { endOperatorSignIn: true })).toBe(true);
    expect(window.signedOut).toBe(expected.ended);
    expect(s.log.filter((line) => line.includes('was ended by a switch'))).toEqual(expected.lines);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-a']]);
    noSecret(s, 'tok-a', 'tok-b');
  });

  // The same race through keptCredential: a pasted credential's whoami
  // answers only once B holds a window-only operator's sign-in.
  it.each<[string, Account]>([
    ['guest', GUEST],
    ['member', MEMBER],
  ])('a pasted credential, a %s’s, whose whoami answers once B is in force changes nothing of B’s', async (_name, arriving) => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const left = s.active();
    left.held = 'tok-pasted';
    let answer: (account: Account) => void = () => undefined;
    left.whoami = () => new Promise<Account | null>((resolve) => { answer = resolve; });
    const keeping = s.service.keptCredential();
    expect(await s.service.switchTo(b)).toBe(true);
    const window = s.active();
    window.held = 'tok-b';
    s.server(ORIGIN_B).account = WINDOW_OPERATOR;
    expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
    const bound = s.store.get(b)?.principal ?? null;
    answer(arriving);
    await keeping;
    expect(s.store.get(b)?.principal ?? null).toEqual(bound);
    expect(s.service.windowOnlyOperator()).toBe(true);
    expect(await s.service.switchTo(a)).toBe('operator-window-only');
    expect(window.token()).toBe('tok-b');
    // A pasted credential is never this run's to end (issue #3114).
    expect(s.revoked).toEqual([]);
    noSecret(s, 'tok-pasted', 'tok-b');
  });

  // The microtask gap (issue #3114): api/service.ts's stale check passed,
  // and a switch tore A's window down (forgetting its credential, unrevoked)
  // before signedIn ran. Whether A's window is still the one in force (its
  // teardown held at the renderer step) or B's has opened, a credential that
  // sign-in minted is ended at A's origin; one kept, held in memory or
  // pasted never is. Nothing of B's is touched.
  type Gap = 'B in force' | 'A torn down, still current';
  type Made = 'a minted guest' | 'a minted member' | 'a pasted member' | 'a member kept in the vault' | 'a member held in memory' | 'a pasted guest in force';
  it.each<[Made, Gap, readonly (readonly [string, string])[]]>([
    ['a minted guest', 'B in force', [[ORIGIN_A, 'tok-a']]],
    ['a minted guest', 'A torn down, still current', [[ORIGIN_A, 'tok-a']]],
    ['a minted member', 'B in force', [[ORIGIN_A, 'tok-a']]],
    ['a pasted member', 'B in force', []],
    ['a pasted member', 'A torn down, still current', []],
    ['a member kept in the vault', 'B in force', []],
    ['a member held in memory', 'B in force', []],
    // A pasted guest's credential, kept nowhere and left live by the switch,
    // is still not this run's to end.
    ['a pasted guest in force', 'B in force', []],
  ])('%s whose account arrives after the switch away from A (%s)', async (made, gap, revoked) => {
    const s = await setup(made === 'a member held in memory' ? { classification: { kind: 'sessionOnly', reason: 'insecure-backend' } } : {});
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const left = s.active();
    left.held = 'tok-a';
    // What A's window held before the sign-in whose answer is in the gap.
    if (made === 'a member kept in the vault' || made === 'a member held in memory') {
      s.server(ORIGIN_A).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    }
    if (made === 'a pasted guest in force') {
      left.account = GUEST;
      expect(await s.service.keptCredential()).toBe(true);
    }
    let release: () => void = () => undefined;
    const destroyed = new Promise<void>((r) => { release = r; });
    if (gap === 'A torn down, still current') vi.spyOn(left, 'destroy').mockImplementation(() => destroyed);
    else release();
    const switching = s.service.switchTo(b);
    await vi.waitFor(() => {
      expect(left.done).toContain('requests');
    });
    expect(left.token()).toBeNull();
    expect(s.service.active === left).toBe(gap === 'A torn down, still current');
    const arriving = made === 'a minted guest' || made === 'a pasted guest in force' ? GUEST : MEMBER;
    // A pasted credential's call names the credential whoami was asked about.
    const expected = made === 'a pasted member' ? 'tok-a' : undefined;
    expect(await s.service.signedIn(arriving, expected, undefined, left)).toBe(true);
    release();
    expect(await switching).toBe(true);
    await settle();
    expect(s.revoked).toEqual(revoked);
    expect(s.active().profileId).toBe(b);
    expect(s.active().signedOut).toBe(false);
    noSecret(s, 'tok-a');
  });

  it.each<[string, () => Promise<Revoked>, Revoked]>([
    ['never answers (unreachable)', () => new Promise<Revoked>(() => undefined), 'unconfirmed'],
    ['is not confirmed', () => Promise.resolve('unconfirmed'), 'unconfirmed'],
    ['could not be sent', () => Promise.resolve('unsent'), 'unsent'],
  ])('a server that %s still lets the switch finish within the bound, and the person is told on return', async (_name, signOut, said) => {
    const bound = 50;
    const s = await setup({ revokeBoundMs: bound });
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    const window = s.active();
    window.held = 'tok-guest';
    expect(await s.service.signedIn(GUEST)).toBe(true);
    window.signOut = () => {
      window.held = null;
      window.signedOut = true;
      return signOut();
    };
    const started = Date.now();
    expect(await s.service.switchTo(b)).toBe(true);
    expect(Date.now() - started).toBeLessThan(bound + 500);
    expect(window.signedOut).toBe(true);
    expect(s.active().profileId).toBe(b);
    expect(guestLines(s)).toEqual([`log: conch-desktop: a guest sign-in was ended by a switch: ${said}`]);
    // Owed to the profile left, shown when it is next in force.
    expect(s.service.view().notice).toBeNull();
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().notice).toBe(said === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
    noSecret(s, 'tok-guest');
  });
});

describe('restoring a kept sign-in when the server did not answer at the switch', () => {
  // A kept member on A, then a switch to B, so that A's next activation reads
  // the vault.
  async function kept(options: Parameters<typeof setup>[0] = {}) {
    const s = await setup(options);
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-a';
    s.server(ORIGIN_A).account = MEMBER;
    await s.service.signedIn(MEMBER);
    await s.service.switchTo(b);
    return { s, a, b };
  }

  it.each(['whoami', '/healthz'] as const)('%s did not answer, then does: restored in the same window with no click', async (which) => {
    const { s, a } = await kept();
    if (which === 'whoami') s.server(ORIGIN_A).whoami = 'down';
    else s.server(ORIGIN_A).health = 'down';
    await s.service.switchTo(a);
    const window = s.active();
    expect(window.token()).toBeNull();
    expect(s.service.view().notice).toBe('server-unreachable');
    expect(s.service.traySignInStatus()).not.toMatch(/sign in again/i);
    expect(s.service.restoreRetrying).toBe(true);
    // Still down at the first try: it keeps trying.
    await settle();
    expect(window.token()).toBeNull();
    expect(s.service.restoreRetrying).toBe(true);

    s.server(ORIGIN_A).whoami = 'up';
    s.server(ORIGIN_A).health = 'up';
    await vi.waitFor(() => {
      expect(window.token()).toBe('tok-a');
    });
    expect(s.active()).toBe(window);
    expect(s.service.view().notice).toBeNull();
    expect(s.service.view().compat.state).toBe('supported');
    expect(s.service.restoreRetrying).toBe(false);
    expect(s.vault.secrets.get(a)).toBe('tok-a');
    noSecret(s, 'tok-a');
  });

  it('a held (this run only) sign-in is restored the same way once /healthz answers', async () => {
    const s = await setup({ classification: { kind: 'sessionOnly', reason: 'insecure-backend' } });
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-held';
    await s.service.signedIn(MEMBER);
    await s.service.switchTo(b);
    s.server(ORIGIN_A).health = 'down';
    await s.service.switchTo(a);
    const window = s.active();
    expect(s.service.view().notice).toBe('server-unreachable');
    s.server(ORIGIN_A).health = 'up';
    await vi.waitFor(() => {
      expect(window.token()).toBe('tok-held');
    });
  });

  it('a switch during the backoff stops it: nothing is applied to the profile that was left', async () => {
    const { s, a, b } = await kept({ backoff: [30, 30] });
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const left = s.active();
    const asked = s.verified.length;
    await s.service.switchTo(b);
    expect(s.service.restoreRetrying).toBe(false);
    s.server(ORIGIN_A).whoami = 'up';
    await settle(100);
    expect(s.verified.length).toBe(asked);
    expect(left.held).toBeNull();
    expect(s.active().profileId).toBe(b);
  });

  it('a try still in flight when the person switches lands nowhere (the generation fence)', async () => {
    const { s, a, b } = await kept();
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const left = s.active();
    let answer: (check: StoredCheck) => void = () => undefined;
    s.server(ORIGIN_A).whoami = () => new Promise<StoredCheck>((resolve) => {
      answer = resolve;
    });
    const asked = s.verified.length;
    await vi.waitFor(() => {
      expect(s.verified.length).toBe(asked + 1);
    });
    await s.service.switchTo(b);
    const now = s.active();
    answer({ kind: 'account', account: MEMBER });
    await settle();
    expect(left.held).toBeNull();
    expect(now.held).toBeNull();
    expect(now.profileId).toBe(b);
    expect(s.service.view().notice).toBeNull();
  });

  it.each<[string, Partial<Server>, string]>([
    ['a 401 (the sign-in ended)', { whoami: 'rejected' }, 'sign-in-ended'],
    ['another account', { account: { ...MEMBER, id: 8 } }, 'account-mismatch'],
  ])('does not retry %s: today’s notice, and nothing more is asked', async (_name, answer, notice) => {
    const { s, a } = await kept();
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    Object.assign(s.server(ORIGIN_A), { whoami: 'up' }, answer);
    await vi.waitFor(() => {
      expect(s.service.view().notice).toBe(notice);
    });
    expect(s.service.restoreRetrying).toBe(false);
    const asked = s.verified.length;
    await settle();
    expect(s.verified.length).toBe(asked);
    expect(s.active().token()).toBeNull();
  });

  it('does not retry a 401 and starts polling an unsupported release', async () => {
    const { s, a } = await kept();
    s.server(ORIGIN_A).whoami = 'rejected';
    await s.service.switchTo(a);
    expect(s.service.restoreRetrying).toBe(false);
    expect(s.service.view().notice).not.toBe('server-unreachable');

    const { s: waiting, a: waitingId } = await kept({ backoff: RESTORE_BACKOFF_MS });
    vi.useFakeTimers();
    waiting.server(ORIGIN_A).health = 'unsupported';
    await waiting.service.switchTo(waitingId);
    expect(waiting.service.view().compat.state).toBe('unsupported');
    expect(waiting.service.view().notice).toBeNull();
    expect(waiting.active().token()).toBeNull();
    expect(waiting.verified).toEqual([]);
    expect(waiting.service.restoreRetrying).toBe(true);
    expect(vi.getTimerCount()).toBe(1);
    await waiting.service.close();
  });

  it('polls every 60 s when a server comes back unsupported and restores once it is supported', async () => {
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    const health = vi.fn<() => Promise<HealthResult>>()
      .mockResolvedValueOnce({ kind: 'unreachable' })
      .mockResolvedValue({ kind: 'answered', version: 'v9.9.9' });
    s.server(ORIGIN_A).health = health;
    vi.useFakeTimers();
    await s.service.switchTo(a);
    const window = s.active();
    expect(s.service.view().notice).toBe('server-unreachable');

    await vi.advanceTimersByTimeAsync(5_000);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(s.service.view().notice).toBeNull();
    expect(s.service.restoreRetrying).toBe(true);
    expect(health).toHaveBeenCalledTimes(2);

    await vi.advanceTimersByTimeAsync(59_999);
    expect(health).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(health).toHaveBeenCalledTimes(3);
    expect(window.token()).toBeNull();
    expect(s.verified).toEqual([]);
    expect(s.service.restoreRetrying).toBe(true);

    health.mockResolvedValue({ kind: 'answered', version: 'v1.0.0' });
    await vi.advanceTimersByTimeAsync(59_999);
    expect(health).toHaveBeenCalledTimes(3);
    await vi.advanceTimersByTimeAsync(1);
    expect(s.active()).toBe(window);
    expect(window.token()).toBe('tok-a');
    expect(s.service.view().compat.state).toBe('supported');
    expect(s.verified).toEqual([ORIGIN_A]);
    expect(s.service.restoreRetrying).toBe(false);
    await s.service.close();
  });

  it('sends the saved sign-in to whoami only on supported ticks while whoami is silent', async () => {
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    const health = vi.fn<() => Promise<HealthResult>>()
      .mockResolvedValueOnce({ kind: 'answered', version: 'v1.0.0' })
      .mockResolvedValue({ kind: 'answered', version: 'v9.9.9' });
    s.server(ORIGIN_A).health = health;
    s.server(ORIGIN_A).whoami = 'down';
    vi.useFakeTimers();
    await s.service.switchTo(a);
    const window = s.active();
    expect(s.service.view()).toMatchObject({ compat: { state: 'supported' }, notice: 'server-unreachable' });
    expect(s.verified).toEqual([ORIGIN_A]);

    await vi.advanceTimersByTimeAsync(5_000);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(s.verified).toEqual([ORIGIN_A]);

    await vi.advanceTimersByTimeAsync(59_999);
    expect(health).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(health).toHaveBeenCalledTimes(3);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(s.verified).toEqual([ORIGIN_A]);
    expect(s.revoked).toEqual([]);
    expect(window.token()).toBeNull();

    health.mockResolvedValue({ kind: 'answered', version: 'v1.0.0' });
    await vi.advanceTimersByTimeAsync(60_000);
    expect(health).toHaveBeenCalledTimes(4);
    expect(s.service.view()).toMatchObject({ compat: { state: 'supported' }, notice: 'server-unreachable' });
    expect(s.verified).toEqual([ORIGIN_A, ORIGIN_A]);
    expect(window.token()).toBeNull();
    expect(s.vault.secrets.get(a)).toBe('tok-a');
    expect(s.service.restoreRetrying).toBe(true);
    await s.service.close();
  });

  it('leaves a saved sign-in unread when the first vault read is from the compatibility poll', async () => {
    const s = await setup({ classification: { kind: 'sessionOnly', reason: 'no-keyring' }, backoff: RESTORE_BACKOFF_MS });
    const a = await s.add(ORIGIN_A);
    // The bound profile and vault entry are from a run with a working keyring.
    expect(await s.store.bind(a, { id: MEMBER.id, name: MEMBER.name })).toMatchObject({ ok: true });
    s.vault.secrets.set(a, 'tok-saved');
    const server = s.server(ORIGIN_A);
    server.health = 'unsupported';
    vi.useFakeTimers();
    await s.service.switchTo(a);
    const window = s.active();
    expect(s.service.view()).toMatchObject({ compat: { state: 'unsupported' }, notice: null });
    expect(s.vault.calls).not.toContain(`get ${a}`);

    server.health = 'up';
    await vi.advanceTimersByTimeAsync(59_999);
    expect(s.vault.calls).not.toContain(`get ${a}`);
    await vi.advanceTimersByTimeAsync(1);
    expect(s.vault.calls.filter((call) => call === `get ${a}`)).toHaveLength(1);
    expect(s.service.view()).toMatchObject({ compat: { state: 'supported' }, notice: 'restart-for-keyring', keep: false });
    expect(s.active()).toBe(window);
    expect(window.token()).toBeNull();
    expect(s.verified).toEqual([]);
    expect(s.service.restoreRetrying).toBe(false);

    // Leave Keep at its storage default. An explicit opt-out deletes the entry.
    const calls = s.vault.calls.length;
    window.held = 'tok-member';
    expect(await s.service.signedIn(MEMBER)).toBe(true);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.vault.calls.slice(calls)).not.toContain(`remove ${a}`);
    expect(s.vault.calls.slice(calls)).not.toContain(`put ${a}`);
    expect(s.vault.secrets.get(a)).toBe('tok-saved');
    expect(s.revoked).toEqual([]);
    await s.service.close();
  });

  it('keeps the next 60 s poll due after Check again still finds an unsupported release', async () => {
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    const health = vi.fn<() => Promise<HealthResult>>()
      .mockResolvedValue({ kind: 'answered', version: 'v9.9.9' });
    s.server(ORIGIN_A).health = health;
    vi.useFakeTimers();
    await s.service.switchTo(a);
    expect(s.service.view().compat.state).toBe('unsupported');

    await vi.advanceTimersByTimeAsync(30_000);
    expect(health).toHaveBeenCalledTimes(1);
    expect((await s.service.retry()).compat.state).toBe('unsupported');
    expect(health).toHaveBeenCalledTimes(2);
    expect(vi.getTimerCount()).toBe(1);

    await vi.advanceTimersByTimeAsync(29_999);
    expect(health).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(health).toHaveBeenCalledTimes(3);
    await s.service.close();
  });

  it('replaces the 5 s retry with a 60 s poll when Check again finds an unsupported release', async () => {
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    const health = vi.fn<() => Promise<HealthResult>>()
      .mockResolvedValueOnce({ kind: 'unreachable' })
      .mockResolvedValue({ kind: 'answered', version: 'v9.9.9' });
    s.server(ORIGIN_A).health = health;
    vi.useFakeTimers();
    await s.service.switchTo(a);
    expect(s.service.view().notice).toBe('server-unreachable');
    expect(vi.getTimerCount()).toBe(1);

    await vi.advanceTimersByTimeAsync(1_000);
    expect(health).toHaveBeenCalledTimes(1);
    expect((await s.service.retry()).compat.state).toBe('unsupported');
    expect(health).toHaveBeenCalledTimes(2);
    expect(vi.getTimerCount()).toBe(1);

    await vi.advanceTimersByTimeAsync(59_999);
    expect(health).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect(health).toHaveBeenCalledTimes(3);
    await s.service.close();
  });

  it('keeps one poll after Check again during a tick and clears it on profile removal', async () => {
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    const unsupported = { kind: 'answered', version: 'v9.9.9' } as const;
    let answer: (result: HealthResult) => void = () => undefined;
    const pending = new Promise<HealthResult>((resolve) => { answer = resolve; });
    const health = vi.fn<() => Promise<HealthResult>>()
      .mockResolvedValueOnce(unsupported)
      .mockReturnValueOnce(pending)
      .mockResolvedValue(unsupported);
    s.server(ORIGIN_A).health = health;
    vi.useFakeTimers();
    await s.service.switchTo(a);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(vi.getTimerCount()).toBe(1);

    await vi.advanceTimersByTimeAsync(60_000);
    expect(health).toHaveBeenCalledTimes(2);
    expect((await s.service.retry()).compat.state).toBe('unsupported');
    expect(health).toHaveBeenCalledTimes(2);
    // While /healthz is pending, its timeout is the only timer.
    expect(vi.getTimerCount()).toBe(1);

    answer(unsupported);
    await vi.advanceTimersByTimeAsync(0);
    expect(s.service.restoreRetrying).toBe(true);
    expect(vi.getTimerCount()).toBe(1);

    expect(await s.service.remove(a)).toBe(true);
    expect(s.store.get(a)).toBeUndefined();
    expect(s.service.restoreRetrying).toBe(false);
    expect(vi.getTimerCount()).toBe(0);
    await vi.advanceTimersByTimeAsync(60_000);
    expect(health).toHaveBeenCalledTimes(2);
    // Pin the compatibility hold on removal (ADR-012): nothing is decrypted or sent to a server off the allowlist.
    expect(s.verified).toEqual([]);
    expect(s.revoked).toEqual([]);
    await s.service.close();
  });

  it('stops on sign-out and on quit', async () => {
    for (const end of ['sign-out', 'quit'] as const) {
      const { s, a } = await kept({ backoff: [30, 30] });
      s.server(ORIGIN_A).whoami = 'down';
      await s.service.switchTo(a);
      expect(s.service.restoreRetrying).toBe(true);
      if (end === 'sign-out') await s.service.signOut();
      else await s.service.close();
      expect(s.service.restoreRetrying).toBe(false);
      const asked = s.verified.length;
      s.server(ORIGIN_A).whoami = 'up';
      await settle(100);
      expect(s.verified.length).toBe(asked);
    }
  });

  it('Check again still works while it waits', async () => {
    const { s, a } = await kept({ backoff: [60_000] });
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const window = s.active();
    s.server(ORIGIN_A).whoami = 'up';
    expect((await s.service.retry()).notice).toBeNull();
    expect(window.token()).toBe('tok-a');
    await s.service.close();
  });

  it('says nothing is kept, and does not retry, for a profile whose sign-in was a window-only operator’s', async () => {
    const s = await setup();
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-op';
    await s.service.signedIn(WINDOW_OPERATOR);
    await s.service.switchTo(b, { endOperatorSignIn: true });
    s.server(ORIGIN_A).health = 'down';
    await s.service.switchTo(a);
    expect(s.service.view().notice).toBeNull();
    expect(s.service.restoreRetrying).toBe(false);
  });

  // Security review of #2724 (S3): the real restore target ends the document
  // when it applies, even with no credential; the retry must outlive that.
  it('whoami silent, then /healthz silent too: it keeps trying through the reload, and restores once both answer', async () => {
    const { s, a } = await kept({ backoff: [10, 10, 10, 10] });
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const window = s.active();
    s.server(ORIGIN_A).health = 'down';
    await vi.waitFor(() => {
      expect(window.document).toBeGreaterThan(0);
    });
    await settle(50);
    expect(s.service.restoreRetrying).toBe(true);
    expect(s.service.view().notice).toBe('server-unreachable');
    s.server(ORIGIN_A).health = 'up';
    s.server(ORIGIN_A).whoami = 'up';
    await vi.waitFor(() => {
      expect(window.token()).toBe('tok-a');
    });
    expect(s.service.view().notice).toBeNull();
    expect(s.service.restoreRetrying).toBe(false);
  });

  it('a document that has not committed yet is not an answer: it tries again once it has', async () => {
    const { s, a } = await kept({ backoff: [10, 10, 10, 10] });
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const window = s.active();
    window.committed = false;
    s.server(ORIGIN_A).whoami = 'up';
    await settle(60);
    expect(window.token()).toBeNull();
    expect(s.service.restoreRetrying).toBe(true);
    window.committed = true;
    await vi.waitFor(() => {
      expect(window.token()).toBe('tok-a');
    });
  });

  it('if it ends without an answer, the notice stops promising it', async () => {
    const { s, a } = await kept({ backoff: [10, 10] });
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    s.active().beginRestore = () => null;
    await vi.waitFor(() => {
      expect(s.service.restoreRetrying).toBe(false);
    });
    expect(s.service.view().notice).toBeNull();
  });

  it('waits 5 s, 15 s, 30 s, then every 60 s', async () => {
    expect(RESTORE_BACKOFF_MS).toEqual([5_000, 15_000, 30_000, 60_000]);
    const { s, a } = await kept({ backoff: RESTORE_BACKOFF_MS });
    vi.useFakeTimers();
    s.server(ORIGIN_A).whoami = 'down';
    await s.service.switchTo(a);
    const tries = (): number => s.verified.filter((o) => o === ORIGIN_A).length;
    const start = tries();
    const steps: [number, number][] = [[4_999, 0], [1, 1], [14_999, 1], [1, 2], [29_999, 2], [1, 3], [59_999, 3], [1, 4], [60_000, 5], [60_000, 6]];
    for (const [ms, expected] of steps) {
      await vi.advanceTimersByTimeAsync(ms);
      expect(tries() - start).toBe(expected);
    }
    await s.service.close();
  });
});

// Issue #3116: the switch a remove() or a superseded sign-out queues tears
// down whatever window is in force when its turn comes, which may be
// another profile's (B): a switch queued ahead of it opened B, and B signed
// in meanwhile. B's window is left as any switch leaves it (endLeft): a
// guest's sign-in is ended, and so is a window-only operator's; a member's
// kept or held sign-in and a pasted credential never are.
describe('another profile’s window torn down by a remove or a superseded sign-out (issue #3116)', () => {
  const operatorLine = 'log: conch-desktop: a window-only operator sign-in was ended by a switch: ended';
  const guestLine = 'log: conch-desktop: a guest sign-in was ended by a switch: ended';
  type By = 'remove(A)' | 'a superseded sign-out of A';
  type Holds = 'a guest’s' | 'a window-only operator’s' | 'a member’s kept' | 'a member’s held in memory' | 'a pasted guest’s';
  const signIn: Record<Holds, (s: Setup) => Promise<void>> = {
    'a guest’s': async (s) => {
      expect(await s.service.signedIn(GUEST)).toBe(true);
    },
    'a window-only operator’s': async (s) => {
      s.server(ORIGIN_B).account = WINDOW_OPERATOR;
      expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
      expect(s.service.windowOnlyOperator()).toBe(true);
    },
    'a member’s kept': async (s) => {
      s.server(ORIGIN_B).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    },
    'a member’s held in memory': async (s) => {
      s.server(ORIGIN_B).account = MEMBER;
      expect(await s.service.signedIn(MEMBER)).toBe(true);
    },
    'a pasted guest’s': async (s) => {
      s.active().account = GUEST;
      expect(await s.service.keptCredential()).toBe(true);
    },
  };
  it.each<[By, Holds, { readonly ended: boolean; readonly lines: readonly string[] }]>([
    ['remove(A)', 'a guest’s', { ended: true, lines: [guestLine] }],
    ['remove(A)', 'a window-only operator’s', { ended: true, lines: [operatorLine] }],
    ['remove(A)', 'a member’s kept', { ended: false, lines: [] }],
    ['remove(A)', 'a member’s held in memory', { ended: false, lines: [] }],
    ['remove(A)', 'a pasted guest’s', { ended: false, lines: [] }],
    ['a superseded sign-out of A', 'a guest’s', { ended: true, lines: [guestLine] }],
    ['a superseded sign-out of A', 'a window-only operator’s', { ended: true, lines: [operatorLine] }],
    ['a superseded sign-out of A', 'a member’s kept', { ended: false, lines: [] }],
    ['a superseded sign-out of A', 'a member’s held in memory', { ended: false, lines: [] }],
    ['a superseded sign-out of A', 'a pasted guest’s', { ended: false, lines: [] }],
  ])('%s, B holding %s sign-in', async (by, holds, expected) => {
    const s = await setup(holds === 'a member’s held in memory' ? { classification: { kind: 'sessionOnly', reason: 'insecure-backend' } } : {});
    const a = await s.add(ORIGIN_A);
    const b = await s.add(ORIGIN_B);
    await s.service.switchTo(a);
    s.active().held = 'tok-a';
    s.server(ORIGIN_A).account = MEMBER;
    expect(await s.service.signedIn(MEMBER)).toBe(true);
    // Each switch from here waits at a media hook until it is let go.
    const gates: (() => void)[] = [];
    s.hooks.media('slow-share', () => new Promise<void>((resolve) => { gates.push(resolve); }));
    // The switch to B is queued first; the remove's or sign-out's behind it,
    // asked while A is still the window in force.
    const switching = s.service.switchTo(b);
    const behind = by === 'remove(A)' ? s.service.remove(a) : s.service.signOut();
    await vi.waitFor(() => {
      expect(gates).toHaveLength(1);
    });
    gates[0]?.();
    expect(await switching).toBe(true);
    await vi.waitFor(() => {
      expect(gates).toHaveLength(2);
    });
    // B signs in before the queued teardown reaches its window.
    const window = s.active();
    expect(window.profileId).toBe(b);
    window.held = 'tok-b';
    await signIn[holds](s);
    gates[1]?.();
    await behind;
    await settle();
    expect(window.signedOut).toBe(expected.ended);
    expect(s.log.filter((line) => line.includes('was ended by a switch'))).toEqual(expected.lines);
    // Nothing of B's goes through revokeStored: one ended goes through B's
    // own window's sign-out, at B's origin.
    expect(s.revoked.filter(([, token]) => token === 'tok-b')).toEqual([]);
    expect(s.service.windowOnlyOperator()).toBe(false);
    noSecret(s, 'tok-a', 'tok-b');
  });
});
