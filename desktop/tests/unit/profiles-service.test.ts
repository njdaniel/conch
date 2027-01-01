import { describe, expect, it, vi } from 'vitest';

import { Client } from '../../main/api/client.ts';
import { Service } from '../../main/api/service.ts';
import { Session } from '../../main/api/session.ts';
import { TeardownHooks } from '../../main/profiles/hooks.ts';
import type { HealthResult } from '../../main/compat.ts';
import { deliverProfilesChanged, keepHelpFor, ProfilesService, type ProbeResult, type StoredCheck } from '../../main/profiles/service.ts';
import { PROFILES_CHANGED, PROFILES_EVENTS } from '../../shared/bridge-names.ts';
import type { KeyState } from '../../main/keystate.ts';
import { ProfileStore } from '../../main/profiles/store.ts';
import type { Account } from '../../main/profiles/switch.ts';
import type { GetResult } from '../../main/vault/vault.ts';
import { fakeFactory, fakeVault, memoryFiles, ORIGIN_A, ORIGIN_B, type FakeActivation, type FakeVault } from './profiles-support.ts';

async function setup(options: { vault?: FakeVault; keyState?: Pick<KeyState, 'onDisk' | 'check' | 'wait' | 'opened'>; probe?: ProbeResult; stepBoundMs?: number; files?: string; vaultBoundMs?: number; verify?: (origin: string, token: string) => StoredCheck | Promise<StoredCheck>; servers?: string[]; desktopVersion?: string; override?: boolean; health?: (origin: string) => Promise<HealthResult>; sweepHealth?: (origin: string) => Promise<HealthResult>; healthBoundMs?: number; revoke?: (origin: string, token: string) => Promise<'ended' | 'unconfirmed' | 'unsent'>; revokeBoundMs?: number; background?: boolean; onNoticeChange?: () => void; onCompatChange?: () => void; onProfilesChange?: () => void; callInForce?: () => { readonly name: string } | null } = {}) {
  const log: string[] = [];
  const files = memoryFiles(options.files);
  const store = new ProfileStore(files);
  const vault = options.vault ?? fakeVault();
  const factory = fakeFactory(log);
  const hooks = new TeardownHooks();
  const revoked: [string, string][] = [];
  const verified: [string, string][] = [];
  const asked: string[] = [];
  let clock = 0;
  const service = new ProfilesService({
    store,
    vault,
    ...(options.keyState === undefined ? {} : { keyState: options.keyState }),
    hooks,
    createActivation: factory.create,
    probe: () => Promise.resolve(options.probe ?? 'ok'),
    platform: 'linux',
    now: () => ++clock,
    log: (line) => log.push(`log: ${line}`),
    ...(options.onNoticeChange === undefined ? {} : { onNoticeChange: options.onNoticeChange }),
    ...(options.onCompatChange === undefined ? {} : { onCompatChange: options.onCompatChange }),
    ...(options.onProfilesChange === undefined ? {} : { onProfilesChange: options.onProfilesChange }),
    ...(options.callInForce === undefined ? {} : { callInForce: options.callInForce }),
    // By default the server says the stored credential is the member the
    // profile is bound to.
    // By default the server says it is a release on the list.
    compat: { servers: options.servers ?? ['v1.0.0'], override: options.override ?? false },
    desktopVersion: options.desktopVersion ?? '0.0.0',
    readHealth: (origin) => {
      asked.push(origin);
      return (options.health ?? (() => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' })))(origin);
    },
    // The sweep's strict question (#2217): by default what health says.
    readSweepHealth: (origin) => {
      asked.push(origin);
      return (options.sweepHealth ?? options.health ?? (() => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' })))(origin);
    },
    verifyStored: (origin, token) => {
      verified.push([origin, token]);
      if (options.verify !== undefined) return Promise.resolve(options.verify(origin, token));
      const bound = store.list().find((p) => p.origin === origin && p.principal !== null)?.principal;
      return Promise.resolve(bound === undefined || bound === null ? { kind: 'rejected' } : { kind: 'account', account: { id: bound.id, name: bound.name, lasting: true, guest: false } });
    },
    revokeStored: (origin, token) => {
      revoked.push([origin, token]);
      return options.revoke === undefined ? Promise.resolve('ended') : options.revoke(origin, token);
    },
    ...(options.stepBoundMs === undefined ? {} : { stepBoundMs: options.stepBoundMs }),
    ...(options.vaultBoundMs === undefined ? {} : { vaultBoundMs: options.vaultBoundMs }),
    ...(options.healthBoundMs === undefined ? {} : { healthBoundMs: options.healthBoundMs }),
    ...(options.revokeBoundMs === undefined ? {} : { revokeBoundMs: options.revokeBoundMs }),
  });
  await service.start();
  // The sweep of #2217 runs in the background; most tests start after it.
  if (options.background !== true) await service.swept;
  const active = (): FakeActivation => {
    const last = factory.made.at(-1);
    if (last === undefined) throw new Error('no activation');
    return last;
  };
  return { service, store, vault, factory, hooks, files, log, active, revoked, verified, asked };
}

const ADA = { id: 7, name: 'ada', lasting: true, guest: false };
const GRACE = { id: 8, name: 'grace', lasting: true, guest: false };
const KEPT_OPERATOR = { id: 1, name: 'op', lasting: false, guest: false, operator: 'kept' } satisfies Account;

function restoredApi(activation: FakeActivation, fetch: typeof globalThis.fetch): Service {
  const { spec } = activation;
  if (spec.profile === null || spec.token === null) throw new Error('expected a restored credential');
  const session = new Session();
  session.setOrigin(spec.profile.origin);
  session.adopt(spec.token);
  return new Service({ client: new Client({ fetch, session }), session, now: Date.now, log: () => undefined,
    ...(spec.onRevokeAll === undefined ? {} : { onRevokeAll: spec.onRevokeAll }),
  });
}

async function addAndSwitch(s: Awaited<ReturnType<typeof setup>>, origin: string): Promise<string> {
  const added = await s.service.add(origin);
  if (!added.ok) throw new Error('add failed');
  expect(await s.service.switchTo(added.id)).toBe(true);
  return added.id;
}

describe('adding profiles', () => {
  it('uses the address rules and asks the address what it is before saving', async () => {
    const s = await setup();
    expect(await s.service.add('http://example.org')).toEqual({ ok: false, refusal: 'scheme' });
    expect(await s.service.add('https://u:p@a.example')).toEqual({ ok: false, refusal: 'userinfo' });
    expect(s.store.list()).toHaveLength(0);
    expect(await s.service.add(ORIGIN_A)).toMatchObject({ ok: true });
    expect(s.store.list()).toHaveLength(1);
    for (const [probe, refusal] of [['certificate', 'certificate'], ['not-conch', 'not-conch'], ['unreachable', 'unreachable']] as const) {
      const t = await setup({ probe });
      expect(await t.service.add(ORIGIN_A)).toEqual({ ok: false, refusal });
      expect(t.store.list()).toHaveLength(0);
    }
  });

  it('shows the host, and the account for a bound profile, in the view', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(await s.service.signedIn(ADA)).toBe(true);
    const view = s.service.view();
    expect(view.active).toBe(id);
    expect(view.profiles).toEqual([{ id, label: 'a.example', host: 'a.example', origin: ORIGIN_A, account: 'ada', active: true, signIn: 'signed-out' }]);
    expect(JSON.stringify(view)).not.toMatch(/token|secret/i);
  });
});

describe('finding profiles by origin (issue #1591)', () => {
  it('lists every profile for a canonical origin, with its account and whether it is active, and none for another', async () => {
    const s = await setup();
    const first = await addAndSwitch(s, ORIGIN_A);
    expect(await s.service.signedIn(ADA)).toBe(true);
    const second = (await s.service.add(ORIGIN_A)) as { ok: true; id: string };
    const other = (await s.service.add(ORIGIN_B)) as { ok: true; id: string };
    expect(s.service.findByOrigin(ORIGIN_A).map(({ id, account, active }) => ({ id, account, active }))).toEqual([
      { id: first, account: 'ada', active: true },
      { id: second.id, account: null, active: false },
    ]);
    expect(s.service.findByOrigin(ORIGIN_B).map((p) => p.id)).toEqual([other.id]);
    expect(s.service.findByOrigin('https://c.example')).toEqual([]);
    // Only the canonical form matches: the caller canonicalises first.
    expect(s.service.findByOrigin('https://A.example')).toEqual([]);
    // The same entries as the view's.
    expect(s.service.findByOrigin(ORIGIN_A)).toEqual(s.service.view().profiles.filter((p) => p.origin === ORIGIN_A));
  });
});

// Issue #2725: the server rail's word for each profile's sign-in, from what
// main holds and vault.has, which never decrypts.
describe('the sign-in state in the view (issue #2725)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  const unsupported = (): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: 'v2.0.0' });
  const noAnswer = (): Promise<HealthResult> => Promise.resolve({ kind: 'unreachable' });
  // Each row: how the profile got where it is, and what the view says of it.
  const rows: readonly (readonly [string, (s: Setup) => Promise<string>, Parameters<typeof setup>[0], string])[] = [
    ['kept: a member signed in with protected storage', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      return id;
    }, {}, 'kept'],
    ['kept: an inactive profile whose entry is in the vault', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      await addAndSwitch(s, ORIGIN_B);
      return id;
    }, {}, 'kept'],
    ['this-run: session-only storage holds it in memory', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      await s.service.setKeep(true);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      await addAndSwitch(s, ORIGIN_B);
      return id;
    }, { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) }, 'this-run'],
    ['window-only: an operator’s sign-in for this window', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-op';
      await s.service.signedIn({ id: 1, name: 'op', lasting: false, guest: false });
      return id;
    }, {}, 'window-only'],
    ['window-only: a guest’s sign-in, kept nowhere', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-guest';
      await s.service.signedIn({ id: 99, name: 'guest', lasting: false, guest: true });
      return id;
    }, {}, 'window-only'],
    ['signed-out: never signed in', (s) => addAndSwitch(s, ORIGIN_A), {}, 'signed-out'],
    ['signed-out: after a sign-out', async (s) => {
      const id = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      await s.service.signOut();
      return id;
    }, {}, 'signed-out'],
    ['signed-out: an entry an older build sealed with the built-in key (v10) is never kept', async (s) => {
      const added = await s.service.add(ORIGIN_A);
      if (!added.ok) throw new Error('add failed');
      s.vault.secrets.set(added.id, 'tok-old');
      s.vault.legacy.set(added.id, 'tok-old');
      return added.id;
    }, {}, 'signed-out'],
    ['unreachable: the active server did not answer', async (s) => addAndSwitch(s, ORIGIN_A), { health: noAnswer }, 'unreachable'],
    ['paused: the active server’s release is not on the list', async (s) => addAndSwitch(s, ORIGIN_A), { health: unsupported }, 'paused'],
  ];

  it.each(rows)('%s', async (_name, arrange, options, want) => {
    const s = await setup(options);
    const id = await arrange(s);
    const calls = s.vault.calls.length;
    const view = await s.service.checkedView();
    expect(view.profiles.find((p) => p.id === id)?.signIn).toBe(want);
    // Asking reads nothing through get, and writes or removes nothing.
    expect(s.vault.calls.slice(calls)).toEqual([]);
    expect(JSON.stringify(view)).not.toMatch(/tok-/);
  });

  it('a kept entry from an earlier run is seen on the first check, for a profile not yet opened', async () => {
    const first = await setup();
    const id = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-ada';
    await first.service.signedIn(ADA);
    await first.service.switchTo(null);
    const before = first.vault.calls.length;
    const s = await setup({ vault: first.vault, files: first.files.text ?? undefined });
    expect(s.service.view().profiles[0]?.signIn).toBe('signed-out');
    expect((await s.service.checkedView()).profiles[0]?.signIn).toBe('kept');
    expect(s.vault.calls.slice(before).filter((c) => c === `get ${id}`)).toHaveLength(0);
  });

  it('a vault that does not answer leaves the last answer, and polls do not pile up', async () => {
    const s = await setup({ vaultBoundMs: 20 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    let asked = 0;
    s.vault.has = () => {
      asked++;
      return new Promise<boolean>(() => undefined);
    };
    const [one, two] = await Promise.all([s.service.checkedView(), s.service.checkedView()]);
    expect(one.profiles.find((p) => p.id === id)?.signIn).toBe('kept');
    expect(two.profiles.find((p) => p.id === id)?.signIn).toBe('kept');
    // One check for the two polls: one question per profile.
    expect(asked).toBe(2);
  });
});

describe('binding', () => {
  it('refuses another principal on a bound profile, forgets and revokes that credential, and keeps the first', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    s.active().held = 'tok-grace';
    expect(await s.service.signedIn(GRACE)).toBe(false);
    expect(s.active().signedOut).toBe(true);
    expect(s.service.view().notice).toBe('account-mismatch');
    expect(s.store.get(id)?.principal?.name).toBe('ada');
    // The first account's credential was not replaced.
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
  });

  it('puts a second account of the same server in a second profile', async () => {
    const s = await setup();
    const one = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const two = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-grace';
    expect(await s.service.signedIn(GRACE)).toBe(true);
    expect(s.vault.secrets.get(one)).toBe('tok-ada');
    expect(s.vault.secrets.get(two)).toBe('tok-grace');
    // Signing in again as ada on the second profile does not make a duplicate.
    s.active().held = 'tok-ada2';
    expect(await s.service.signedIn(ADA)).toBe(false);
    expect(s.vault.secrets.get(two)).toBe('tok-grace');
  });

  it('binds and keeps nothing for a guest, and keeps nothing for an operator’s window sign-in', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-guest';
    expect(await s.service.signedIn({ id: 99, name: 'guest', lasting: false, guest: true })).toBe(true);
    expect(s.store.get(id)?.principal).toBeNull();
    s.active().held = 'tok-op';
    expect(await s.service.signedIn({ id: 1, name: 'op', lasting: false, guest: false })).toBe(true);
    expect(s.store.get(id)?.principal?.name).toBe('op');
    expect(s.vault.secrets.size).toBe(0);
  });
});

describe('credentials and storage', () => {
  it.each([
    ['operator', false, 'operator-window-only'],
    ['member', true, null],
    ['guest', false, null],
  ] as const)('shows the sign-in storage note only for an operator: %s', async (role, lasting, notice) => {
    const onNoticeChange = vi.fn();
    const s = await setup({ onNoticeChange });
    await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-account';
    expect(await s.service.signedIn({ id: 7, name: role, lasting, guest: role === 'guest' })).toBe(true);
    expect(s.service.view().notice).toBe(notice);
    // Polling keeps the same notice, rather than clearing, changing or republishing it.
    onNoticeChange.mockClear();
    expect((await s.service.checkedView()).notice).toBe(notice);
    expect(onNoticeChange).not.toHaveBeenCalled();
    await s.service.signOut();
    expect(s.service.view().notice).toBeNull();
  });

  it('a sign-in that finishes after its window changed leaves the new window’s notice alone', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    const oldWindow = s.active();
    await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-op';
    await s.service.signedIn({ ...ADA, lasting: false, operator: 'totp' });
    expect(s.service.view().notice).toBe('operator-window-only');

    expect(await s.service.signedIn(ADA, undefined, undefined, oldWindow)).toBe(true);
    expect(s.service.view().notice).toBe('operator-window-only');
  });

  it('a member credential replacing a demoted operator’s in the same window clears operator-window-only', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    window.held = 'tok-op';
    expect(await s.service.signedIn({ ...ADA, lasting: false, operator: 'totp' })).toBe(true);
    expect(s.service.view().notice).toBe('operator-window-only');

    window.held = 'tok-member';
    expect(await s.service.signedIn(ADA, 'tok-member', undefined, window)).toBe(true);
    expect(s.service.view().notice).toBeNull();
  });

  it('with protected storage a profile starts signed in from the vault, as after a restart', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
  });

  it('with session-only storage nothing is written, the token is held in memory only, and Retry puts it when storage turns protected', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' });
    const s = await setup({ vault });
    expect(s.service.view().storage).toEqual({ kind: 'session-only', reason: 'insecure-backend' });
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().keep).toBe(false);
    expect(s.service.view().notice).toBeNull();
    expect((await s.service.setKeep(true)).keep).toBe(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(vault.secrets.size).toBe(0);
    // Switching away and back keeps the sign-in of this run, in memory.
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    const getsBefore = vault.calls.filter((c) => c.startsWith('get')).length;
    // Retry while still unprotected changes nothing.
    expect((await s.service.retry()).storage).toEqual({ kind: 'session-only', reason: 'insecure-backend' });
    expect(vault.secrets.size).toBe(0);
    // Storage becomes protected: the in-memory token is put, not read back.
    // The one read is of what the write replaces (issue #2993): nothing.
    vault.classification = { kind: 'protected' };
    expect((await s.service.retry()).storage).toEqual({ kind: 'protected' });
    expect(vault.secrets.get(id)).toBe('tok-ada');
    expect(vault.calls.filter((c) => c.startsWith('get')).length).toBe(getsBefore + 1);
    expect(s.revoked).toEqual([]);
  });

  it('a stored credential that cannot be used is "sign in again" and touches no other profile', async () => {
    const s = await setup();
    const one = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    const two = await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-2';
    await s.service.signedIn(ADA);
    s.vault.unusable.add(one);
    await s.service.switchTo(one);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.view().notice).toBe('sign-in-again');
    expect(s.vault.secrets.get(two)).toBe('tok-2');
    expect(s.vault.calls).not.toContain(`remove ${one}`);
  });

  it('a temporarily unavailable store is a retryable state, shown as such', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'temporarilyUnavailable' }) });
    expect(s.service.view().storage).toEqual({ kind: 'unavailable' });
  });

  it('shows the storage state before any sign-in, including the unsafe data directory', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'unsafe-root' }) });
    expect(s.service.view().storage).toEqual({ kind: 'session-only', reason: 'unsafe-root' });
    expect(s.service.view().active).toBeNull();
  });
});

// Agreeing to leave a call (issue #2726) is not agreeing to end an operator's
// window-only sign-in (issue #2724): each is asked for by itself.
describe('leaving a call for another server from an operator’s window', () => {
  it('is refused as operator-window-only until ending the sign-in is confirmed too', async () => {
    let live: { name: string } | null = null;
    const s = await setup({ callInForce: () => live });
    await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn({ id: 1, name: 'op', lasting: false, guest: false });
    expect(s.service.windowOnlyOperator()).toBe(true);
    const other = await s.service.add(ORIGIN_B);
    if (!other.ok) throw new Error('add failed');
    const window = s.active();
    live = { name: '#lounge' };
    expect(await s.service.switchTo(other.id, { leaveCall: true })).toBe('operator-window-only');
    expect(s.active()).toBe(window);
    expect(window.held).toBe('tok-op');
    expect(s.revoked).toEqual([]);
    expect(await s.service.switchTo(other.id, { leaveCall: true, endOperatorSignIn: true })).toBe(true);
  });
});

describe('sign-out', () => {
  it('runs the media hooks first, forgets the credential, deletes the entry whatever the storage, and starts the profile again without it', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.hooks.media('voice', () => {
      s.log.push('hook:voice');
    });
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    s.log.length = 0;
    expect(await s.service.signOut()).toBe('ended');
    const order = s.log.filter((l) => !l.startsWith('log:'));
    expect(order.slice(0, 5)).toEqual(['hook:voice', '1:sockets', '1:sign-out', '1:requests', '1:renderer']);
    expect(order.at(-1)).toMatch(/^2:open /);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.active().spec.token).toBeNull();
    expect(s.active().profileId).toBe(id);
  });

  it('removes the entry even when the storage is session-only, and clears the memory copy', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'unavailable' });
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok';
    await s.service.signedIn(ADA);
    await s.service.signOut();
    expect(vault.calls).toContain(`remove ${id}`);
    expect(s.active().spec.token).toBeNull();
  });

  it('says so when the server could not confirm the revocation, and still forgets locally', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    s.active().signOut = () => {
      s.active().held = null;
      return Promise.resolve('unsent');
    };
    s.active().held = 'tok';
    await s.service.signedIn(ADA);
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    expect(s.active().spec.token).toBeNull();
  });
});

describe('ending a window that held no credential revokes the saved one (#2279)', () => {
  // A sign-in saved by a first run, then a second run that did not load it.
  async function savedThenNotLoaded(options: Parameters<typeof setup>[0] = {}, classification?: FakeVault['classification']) {
    const first = await setup();
    const id = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-saved';
    await first.service.signedIn(ADA);
    if (classification !== undefined) first.vault.classification = classification;
    const s = await setup({ vault: first.vault, files: first.files.text ?? undefined, ...options });
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    return { s, id };
  }
  const noToken = (lines: readonly string[]): void => {
    for (const line of lines) expect(line).not.toContain('tok-saved');
  };

  it('normal: a window that held the credential ends it itself, and nothing is read or revoked beside it', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const old = s.active();
    const before = s.vault.calls.length;
    expect(await s.service.signOut()).toBe('ended');
    expect(old.signedOut).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.revoked).toEqual([]);
    // The entry is read once before the delete (issue #2993); it holds the
    // window's own credential, so nothing is revoked beside it.
    expect(s.vault.calls.slice(before, before + 2)).toEqual([`get ${id}`, `remove ${id}`]);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('whoami unreachable: the sealed entry is read and revoked before it is deleted', async () => {
    const { s, id } = await savedThenNotLoaded({ verify: () => ({ kind: 'unreachable' }) });
    expect(await s.service.signOut()).toBe('ended');
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().notice).toBeNull();
    noToken(s.log);
  });

  it('whoami unreachable and the revocation cannot be sent: unsent, with the notice, and the entry still goes', async () => {
    const { s, id } = await savedThenNotLoaded({ verify: () => ({ kind: 'unreachable' }), revoke: () => Promise.resolve('unsent') });
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log);
  });

  it('compatibility hold: the saved sign-in is never sent to the server, the outcome is unsent with the notice, and the entry is deleted', async () => {
    const { s, id } = await savedThenNotLoaded({ health: () => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v2.0.0' }) });
    expect(s.service.signInPermitted()).toBe(false);
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    expect(s.revoked).toEqual([]);
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log);
  });

  it('compatibility hold: removing the server sends nothing either, a credential held in memory included, and still removes it', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' });
    let compatible = true;
    const s = await setup({ vault, health: () => Promise.resolve<HealthResult>({ kind: 'answered', version: compatible ? 'v1.0.0' : 'v2.0.0' }) });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-saved';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    compatible = false;
    await s.service.switchTo(id);
    expect(s.active().token()).toBeNull();
    expect(await s.service.remove(id)).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(s.store.get(id)).toBeUndefined();
    noToken(s.log);
  });

  it('a keyring that never answers does not keep the entry: it is deleted at sign-out, and the outcome is unsent', async () => {
    const { s, id } = await savedThenNotLoaded({ vaultBoundMs: 30 }, { kind: 'temporarilyUnavailable' });
    s.vault.get = () => new Promise(() => undefined);
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.vault.calls).toContain(`remove ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual([]);
  });

  it('two sign-outs over a locked keyring: the second does not clear the first\u2019s notice', async () => {
    const { s } = await savedThenNotLoaded({}, { kind: 'temporarilyUnavailable' });
    const first = s.service.signOut();
    const second = s.service.signOut();
    expect(await first).toBe('unsent');
    await second;
    expect(s.service.view().notice).toBe('revocation-unsent');
  });

  it('a get and the purge racing never lose the revocation, however they interleave', async () => {
    for (let i = 0; i < 200; i += 1) {
      const { s } = await savedThenNotLoaded({ verify: () => ({ kind: 'unreachable' }) });
      // Jitter the vault's turns so that the delete is sometimes first in line.
      const turns = i % 5;
      for (let t = 0; t < turns; t += 1) await Promise.resolve();
      expect(await s.service.signOut()).toBe('ended');
      expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    }
  });

  it('a superseded removal of a held credential under a hold sends nothing', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' });
    let compatible = true;
    const s = await setup({ vault, health: () => Promise.resolve<HealthResult>({ kind: 'answered', version: compatible ? 'v1.0.0' : 'v2.0.0' }) });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-saved';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    const b = await s.service.add(ORIGIN_B);
    if (!b.ok) throw new Error('add failed');
    compatible = false;
    await s.service.switchTo(a);
    expect(s.active().token()).toBeNull();
    const removing = s.service.remove(a);
    // The switch to B overtakes the removal.
    const switching = s.service.switchTo(b.id);
    await Promise.all([removing, switching]);
    expect(s.revoked).toEqual([]);
    noToken(s.log);
  });

  it('keyring locked at launch: the entry cannot be read, so nothing is sent, the outcome is unsent, and the notice says so', async () => {
    const { s } = await savedThenNotLoaded({}, { kind: 'temporarilyUnavailable' });
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    expect(s.revoked).toEqual([]);
    noToken(s.log);
  });

  it('nothing was ever saved: nothing is revoked and there is no notice', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    expect(await s.service.signOut()).toBe('ended');
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBeNull();
  });

  it('removing the server revokes the unloaded sealed entry too, then deletes it', async () => {
    const { s, id } = await savedThenNotLoaded({ verify: () => ({ kind: 'unreachable' }) });
    expect(await s.service.remove(id)).toBe(true);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log);
  });
});

describe('sign-out cannot be undone by a vault that will not delete', () => {
  it('reopens without the credential when the entry could not be removed, and removes it when it can', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    // Offline, and the entry cannot be deleted (EBUSY, EPERM).
    s.vault.removeFails = true;
    s.active().signOut = () => {
      s.active().held = null;
      return Promise.resolve('unsent');
    };
    await s.service.signOut();
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    expect(s.active().spec.token).toBeNull();
    // Switching away and back does not find it either, and each try removes again.
    await s.service.switchTo(null);
    s.vault.removeFails = false;
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('a later sign-in is kept again', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    s.vault.removeFails = true;
    await s.service.signOut();
    s.active().held = 'tok-2';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-2');
    s.vault.removeFails = false;
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-2');
  });
});

describe('a vault that hangs', () => {
  it('a delete that never answers does not hold sign-out, nor the reopened profile, and nothing is read from the vault', async () => {
    const s = await setup({ vaultBoundMs: 30 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    s.vault.removeHangs = true;
    // Sign-out reads the entry once before its delete (issue #2993).
    const getsBefore = s.vault.calls.filter((c) => c.startsWith('get')).length + 1;
    expect(await s.service.signOut()).toBe('ended');
    expect(s.active().spec.token).toBeNull();
    expect(s.active().profileId).toBe(id);
    // The reopening consulted the vault for nothing.
    expect(s.vault.calls.filter((c) => c.startsWith('get')).length).toBe(getsBefore);
    // Switching away and back still does not find the credential.
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
  });

  it('a read that never answers is bounded: the profile starts signed out and storage says it did not answer', async () => {
    const s = await setup({ vaultBoundMs: 30 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    // A delete of some other time is still pending in the vault's queue for this id.
    s.vault.removeHangs = true;
    void s.vault.remove(id);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.view().storage).toEqual({ kind: 'unavailable' });
  });

  it('an offline sign-out whose delete also fails still opens signed out, and a later delete that works ends it', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    s.vault.removeFails = true;
    s.active().signOut = () => {
      s.active().held = null;
      return Promise.resolve('unsent');
    };
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.active().spec.token).toBeNull();
    s.vault.removeFails = false;
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
  });
});

describe('Retry never writes back what was deleted meanwhile', () => {
  async function twoHeld() {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) });
    const one = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    const two = await addAndSwitch(s, ORIGIN_B);
    await s.service.setKeep(true);
    s.active().held = 'tok-2';
    await s.service.signedIn(ADA);
    return { s, one, two };
  }

  it('overlapping a sign-out', async () => {
    const { s, one, two } = await twoHeld();
    // two is the active profile. Storage turns protected; the first write waits.
    s.vault.classification = { kind: 'protected' };
    let open: () => void = () => undefined;
    s.vault.putGate = new Promise<void>((r) => {
      open = r;
    });
    const retrying = s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    const out = s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    open();
    await Promise.all([retrying, out]);
    s.vault.putGate = null;
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(one)).toBe('tok-1');
    expect(s.vault.secrets.has(two)).toBe(false);
  });

  it('overlapping a removal', async () => {
    const { s, one, two } = await twoHeld();
    await s.service.switchTo(one);
    s.vault.classification = { kind: 'protected' };
    let open: () => void = () => undefined;
    s.vault.putGate = new Promise<void>((r) => {
      open = r;
    });
    const retrying = s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    const removing = s.service.remove(two);
    await new Promise((r) => setTimeout(r, 10));
    open();
    await Promise.all([retrying, removing]);
    s.vault.putGate = null;
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(two)).toBe(false);
    expect(s.vault.secrets.get(one)).toBe('tok-1');
  });
});

describe('a stored credential is checked before a window holds it', () => {
  async function stored(verify: (o: string, t: string) => StoredCheck) {
    const s = await setup({ verify });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    return { s, id };
  }
  const account = (id: number, over: { lasting?: boolean; guest?: boolean } = {}): StoredCheck => ({ kind: 'account', account: { id, name: 'x', lasting: true, guest: false, ...over } });

  it('adopts it when the server says it is the account the profile is bound to', async () => {
    const { s, id } = await stored(() => account(7));
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
  });

  it.each([
    ['another account', () => account(8)],
    ['an operator’s', () => account(7, { lasting: false })],
    ['a guest’s', () => account(7, { lasting: false, guest: true })],
  ] as const)('refuses %s: not adopted, revoked, deleted, and said why', async (_name, verify) => {
    const { s, id } = await stored(verify);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(s.service.view().notice).toBe('account-mismatch');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.store.get(id)?.principal?.name).toBe('ada');
  });

  it('does not adopt a credential the server no longer accepts, and forgets it', async () => {
    const { s, id } = await stored(() => ({ kind: 'rejected' }));
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    // The server's refusal is said as what it is (#2077): the saved sign-in ended.
    expect(s.service.view().notice).toBe('sign-in-ended');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('keeps the entry when whoami is unreachable and restores it on Check again when it answers', async () => {
    let reachable = false;
    const { s, id } = await stored(() => (reachable ? account(7) : { kind: 'unreachable' }));
    await s.service.switchTo(id);
    const window = s.active();
    expect(window.token()).toBeNull();
    expect(s.service.view().notice).toBe('server-unreachable');
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    expect(s.revoked).toEqual([]);

    reachable = true;
    expect((await s.service.retry()).notice).toBeNull();
    expect(s.active()).toBe(window);
    expect(window.token()).toBe('tok-ada');
  });
});

describe('a sign-out or removal acts on the activation it was asked of', () => {
  async function two() {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-A';
    await s.service.signedIn(ADA);
    const b = await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-B';
    await s.service.signedIn(ADA);
    await s.service.switchTo(a);
    return { s, a, b };
  }

  it('sign-out clicked in A while a switch to B is queued behind a slow hook revokes A, not B', async () => {
    const { s, a, b } = await two();
    let open: () => void = () => undefined;
    const gate = new Promise<void>((r) => {
      open = r;
    });
    s.hooks.media('slow-share', () => gate);
    const switching = s.service.switchTo(b);
    await new Promise((r) => setTimeout(r, 10));
    const out = s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    open();
    await Promise.all([switching, out]);
    const inB = s.factory.made.find((m) => m.profileId === b);
    expect(inB?.signedOut).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-A']]);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.vault.secrets.get(b)).toBe('tok-B');
  });

  it('removing A while a switch to B is queued revokes A’s credential, not B’s', async () => {
    const { s, a, b } = await two();
    let open: () => void = () => undefined;
    const gate = new Promise<void>((r) => {
      open = r;
    });
    s.hooks.media('slow-share', () => gate);
    const switching = s.service.switchTo(b);
    await new Promise((r) => setTimeout(r, 10));
    const removing = s.service.remove(a);
    await new Promise((r) => setTimeout(r, 10));
    open();
    await Promise.all([switching, removing]);
    const inB = s.factory.made.find((m) => m.profileId === b);
    expect(inB?.signedOut).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-A']]);
    expect(s.vault.secrets.has(a)).toBe(false);
  });
});

describe('a pasted credential whose account cannot be checked is not left in force', () => {
  it('forgets it when whoami fails, so it never stays live unbound', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-pasted';
    s.active().account = null;
    expect(await s.service.keptCredential()).toBe(false);
    expect(s.active().held).toBeNull();
    expect(s.active().signedOut).toBe(true);
  });
});

describe('removing a profile', () => {
  it('tells the server the active profile’s credential is over, before deleting it', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const old = s.active();
    expect(await s.service.remove(id)).toBe(true);
    expect(old.signedOut).toBe(true);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('revokes an inactive profile’s stored credential too, bounded, before deleting it', async () => {
    const s = await setup();
    const one = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    expect(await s.service.remove(one)).toBe(true);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-1']]);
    expect(s.vault.secrets.has(one)).toBe(false);
  });

  it('revokes the in-memory credential of an inactive session-only profile', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) });
    const one = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    await s.service.remove(one);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-1']]);
  });

  it('ends it if active, deletes the vault entry and the profile directory, and no other profile’s', async () => {
    const s = await setup();
    const one = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    const two = await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-2';
    await s.service.signedIn(ADA);
    await s.service.switchTo(one);
    expect(await s.service.remove(one)).toBe(true);
    expect(s.vault.secrets.has(one)).toBe(false);
    expect(s.vault.secrets.get(two)).toBe('tok-2');
    expect(s.files.dirs.has(one)).toBe(false);
    expect(s.files.dirs.has(two)).toBe(true);
    expect(s.service.view().active).toBeNull();
    expect(s.store.list().map((p) => p.id)).toEqual([two]);
  });

  it('keeps the profile, so it can be tried again, when the vault entry cannot be deleted', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.vault.removeFails = true;
    expect(await s.service.remove(id)).toBe(false);
    expect(s.store.get(id)).toBeDefined();
    s.vault.removeFails = false;
    expect(await s.service.remove(id)).toBe(true);
  });

  // Issue #3444: removing the active server opens the server list before the
  // removal ends, so a removal that keeps the profile says so in the view,
  // and the window is told when each removal ends, removed or kept.
  it('marks the active server whose removal kept it in the view, and tells the window once the outcome is in it', async () => {
    const told: (string | undefined)[] = [];
    let service: ProfilesService | null = null;
    const s = await setup({ onProfilesChange: () => told.push(service?.view().unremoved) });
    service = s.service;
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().unremoved).toBeUndefined();
    s.vault.removeFails = true;
    expect(await s.service.remove(id)).toBe(false);
    const kept = s.service.view();
    expect(kept.active).toBeNull();
    expect(kept.profiles.map((p) => p.id)).toEqual([id]);
    expect(kept.unremoved).toBe(id);
    // Told once, after the mark was made.
    expect(told).toEqual([id]);
    // The next removal forgets it as it starts, and tells the window again.
    s.vault.removeFails = false;
    expect(await s.service.remove(id)).toBe(true);
    expect(s.service.view().unremoved).toBeUndefined();
    expect(told).toEqual([id, undefined]);
  });

  it('forgets a kept removal when it is tried again, another is removed, or a switch replaces the list', async () => {
    const onProfilesChange = vi.fn();
    const s = await setup({ onProfilesChange });
    const one = await addAndSwitch(s, ORIGIN_A);
    const two = await addAndSwitch(s, ORIGIN_B);
    s.vault.removeFails = true;
    expect(await s.service.remove(one)).toBe(false);
    expect(s.service.view().unremoved).toBe(one);
    // Failing again marks it again.
    expect(await s.service.remove(one)).toBe(false);
    expect(s.service.view().unremoved).toBe(one);
    // A switch replaces the page the line was on, the list's own included.
    expect(await s.service.switchTo(two)).toBe(true);
    expect(s.service.view().unremoved).toBeUndefined();
    expect(await s.service.remove(one)).toBe(false);
    expect(await s.service.switchTo(null)).toBe(true);
    expect(s.service.view().unremoved).toBeUndefined();
    // A removal of another profile ends the line, as the next act did.
    expect(await s.service.remove(one)).toBe(false);
    expect(s.service.view().unremoved).toBe(one);
    s.vault.removeFails = false;
    expect(await s.service.remove(two)).toBe(true);
    expect(s.service.view().unremoved).toBeUndefined();
    // Every removal that ended told the window, and nothing else did.
    expect(onProfilesChange).toHaveBeenCalledTimes(5);
    // A removal of no saved profile ends nothing and tells nothing.
    expect(await s.service.remove('f'.repeat(32))).toBe(false);
    expect(onProfilesChange).toHaveBeenCalledTimes(5);
  });

  it('tells the window when the profiles.json write fails, and marks the profile it kept', async () => {
    const onProfilesChange = vi.fn();
    const s = await setup({ onProfilesChange });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.switchTo(null);
    const remove = vi.spyOn(s.store, 'remove').mockRejectedValueOnce(new Error('disk'));
    expect(await s.service.remove(id)).toBe(false);
    expect(remove).toHaveBeenCalledOnce();
    expect(s.service.view().unremoved).toBe(id);
    expect(onProfilesChange).toHaveBeenCalledOnce();
  });

  it('tells the window when a removal throws, marks the profile it kept, and still throws', async () => {
    const onProfilesChange = vi.fn();
    const s = await setup({ onProfilesChange });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.switchTo(null);
    // A vault whose delete throws as it is called, before any bound or catch.
    const remove = vi.spyOn(s.vault, 'remove').mockImplementationOnce(() => {
      throw new Error('vault');
    });
    await expect(s.service.remove(id)).rejects.toThrow('vault');
    expect(remove).toHaveBeenCalledOnce();
    expect(s.store.get(id)).toBeDefined();
    expect(s.service.view().unremoved).toBe(id);
    expect(onProfilesChange).toHaveBeenCalledOnce();
    // A switch to it is not refused afterwards: the run ended.
    expect(await s.service.switchTo(id)).toBe(true);
  });

  it('keeps a removal’s result when telling the window throws', async () => {
    const s = await setup({
      onProfilesChange: () => {
        throw new Error('window');
      },
    });
    const one = await addAndSwitch(s, ORIGIN_A);
    const two = await addAndSwitch(s, ORIGIN_B);
    s.vault.removeFails = true;
    expect(await s.service.remove(one)).toBe(false);
    expect(s.service.view().unremoved).toBe(one);
    s.vault.removeFails = false;
    expect(await s.service.remove(one)).toBe(true);
    expect(await s.service.remove(two)).toBe(true);
    expect(s.store.list()).toEqual([]);
    expect(s.log.filter((l) => l.includes('could not be told'))).toEqual([
      'log: conch-desktop: the window could not be told that the profiles changed',
      'log: conch-desktop: the window could not be told that the profiles changed',
      'log: conch-desktop: the window could not be told that the profiles changed',
    ]);
  });

  it('forgets a kept removal when a sign-out reopens the page', async () => {
    const s = await setup();
    const one = await addAndSwitch(s, ORIGIN_A);
    await addAndSwitch(s, ORIGIN_B);
    s.vault.removeFails = true;
    expect(await s.service.remove(one)).toBe(false);
    expect(s.service.view().unremoved).toBe(one);
    s.vault.removeFails = false;
    await s.service.signOut();
    expect(s.service.view().unremoved).toBeUndefined();
    expect(s.store.get(one)).toBeDefined();
  });
});

describe('deliverProfilesChanged (issue #3444)', () => {
  const gate = (shows: boolean) => ({ generation: 1, shows: () => shows }) as never;

  it('tells the owned page that the profiles changed, with nothing of them, while its document is committed', () => {
    const send = vi.fn();
    deliverProfilesChanged({ contents: () => ({ send }), gate: () => gate(true) });
    expect(send).toHaveBeenCalledExactlyOnceWith(PROFILES_EVENTS, PROFILES_CHANGED);
    expect(JSON.stringify(send.mock.calls)).toBe(JSON.stringify([['conch:profiles-changed', { type: 'changed' }]]));
  });

  it('tells nobody when there is no window or the document is not committed', () => {
    const send = vi.fn();
    deliverProfilesChanged({ contents: () => null, gate: () => gate(true) });
    deliverProfilesChanged({ contents: () => ({ send }), gate: () => gate(false) });
    expect(send).not.toHaveBeenCalled();
  });
});

describe('start', () => {
  it('opens the profile that was active last time', async () => {
    const first = await setup();
    const id = await addAndSwitch(first, ORIGIN_A);
    const second = await setup({ files: first.files.text ?? '' });
    expect(second.active().profileId).toBe(id);
  });

  it('shows the recovery screen for a corrupt profiles.json and changes nothing', async () => {
    const s = await setup({ files: '{ nope' });
    expect(s.service.view().recovery).toBe(true);
    expect(s.active().profileId).toBeNull();
    expect(s.files.writes).toBe(0);
    expect(await s.service.add(ORIGIN_A)).toMatchObject({ ok: false });
    expect(await s.service.switchTo(null)).toBe(false);
    expect((await s.service.recover()).recovery).toBe(false);
  });
});

describe('server compatibility (issue #946)', () => {
  // A profile signed in once on a supported server, then left; the server's
  // answer to /healthz is whatever `server.health` says when it is switched to.
  async function signedInProfile(options: Parameters<typeof setup>[0] = {}) {
    const server = { health: answers(options.servers?.[0] ?? 'v1.0.0') };
    const s = await setup({ ...options, health: () => server.health() });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    return { s, id, server };
  }
  const answers = (version: string | null): (() => Promise<HealthResult>) => () => Promise.resolve({ kind: 'answered', version });

  it('proceeds on a listed version: the credential is read, checked, and adopted', async () => {
    const { s, id } = await signedInProfile();
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    expect(s.service.view().compat).toEqual({ state: 'supported', server: 'v1.0.0', desktop: '0.0.0', override: false, invalid: null });
    expect(s.asked.at(-1)).toBe(ORIGIN_A);
  });

  it.each([
    ['an unlisted version', answers('v2.0.0'), 'unsupported', 'v2.0.0'],
    ['a development version', answers('v0.0.0-dev'), 'unsupported', 'v0.0.0-dev'],
    ['no version', answers(null), 'unsupported', null],
    ['a malformed version', answers('<b>x</b>'), 'unsupported', null],
    ['no answer', () => Promise.resolve<HealthResult>({ kind: 'unreachable' }), 'unreachable', null],
  ] as const)('refuses automatic sign-in on %s, and asks the vault and the server about the credential nothing', async (_name, health, state, server) => {
    const { s, id, server: fake } = await signedInProfile();
    fake.health = health;
    const gets = s.vault.calls.filter((c) => c.startsWith('get')).length;
    const checks = s.verified.length;
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.vault.calls.filter((c) => c.startsWith('get')).length).toBe(gets);
    expect(s.verified.length).toBe(checks);
    expect(s.service.view().compat).toEqual({ state, server, desktop: '0.0.0', override: false, invalid: null });
    expect(s.service.signInPermitted()).toBe(false);
    // Nothing is forgotten or revoked: the server may be tested later.
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    expect(s.revoked).toEqual([]);
    // No answer is not a refusal: the kept sign-in waits, and says so (#2724).
    expect(s.service.view().notice).toBe(state === 'unreachable' ? 'server-unreachable' : null);
  });

  it('polls an unsupported release every 60 s and restores the saved sign-in in the same window', async () => {
    const desktopVersion = '0.1.0-alpha.32';
    const supported = `v${desktopVersion}`;
    const unsupported = 'v0.1.0-alpha.31';
    const { s, id, server } = await signedInProfile({ servers: [supported], desktopVersion });
    const health = vi.fn(answers(supported))
      .mockImplementationOnce(answers(unsupported))
      .mockImplementationOnce(answers(unsupported));
    server.health = health;
    vi.useFakeTimers();
    try {
      const vaultCalls = s.vault.calls.length;
      await s.service.switchTo(id);
      const window = s.active();
      expect(s.service.view().compat).toMatchObject({ state: 'unsupported', server: unsupported, desktop: desktopVersion });
      expect(window.token()).toBeNull();
      expect(s.service.restoreRetrying).toBe(true);
      expect(vi.getTimerCount()).toBe(1);

      await vi.advanceTimersByTimeAsync(59_999);
      expect(health).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      expect(health).toHaveBeenCalledTimes(2);
      expect(window.token()).toBeNull();
      expect(s.vault.calls.slice(vaultCalls)).not.toContain(`get ${id}`);
      expect(s.verified).toEqual([]);
      expect(vi.getTimerCount()).toBe(1);

      await vi.advanceTimersByTimeAsync(59_999);
      expect(health).toHaveBeenCalledTimes(2);
      await vi.advanceTimersByTimeAsync(1);
      expect(health).toHaveBeenCalledTimes(3);
      expect(s.service.view().compat).toMatchObject({ state: 'supported', server: supported });
      expect(s.active()).toBe(window);
      expect(window.token()).toBe('tok-ada');
      expect(s.verified).toEqual([[ORIGIN_A, 'tok-ada']]);
      expect(s.service.restoreRetrying).toBe(false);
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      await s.service.close();
      vi.useRealTimers();
    }
  });

  it.each(['switch', 'sign-out', 'quit'] as const)('stops polling an unsupported release on %s', async (end) => {
    const { s, id, server } = await signedInProfile();
    const health = vi.fn(answers('v2.0.0'));
    server.health = health;
    vi.useFakeTimers();
    try {
      await s.service.switchTo(id);
      const window = s.active();
      expect(s.service.restoreRetrying).toBe(true);

      if (end === 'switch') await s.service.switchTo(null);
      else if (end === 'sign-out') await s.service.signOut();
      else await s.service.close();
      expect(s.service.restoreRetrying).toBe(false);

      const calls = health.mock.calls.length;
      health.mockImplementation(answers('v1.0.0'));
      await vi.advanceTimersByTimeAsync(120_000);
      expect(health).toHaveBeenCalledTimes(calls);
      expect(window.token()).toBeNull();
    } finally {
      await s.service.close();
      vi.useRealTimers();
    }
  });

  it('does not hand a credential held in memory to an unsupported server either', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' });
    const { s, id, server } = await signedInProfile({ vault });
    server.health = answers('v2.0.0');
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    // The server is listed again: the same run's credential is there, and is
    // checked as ever.
    server.health = answers('v1.0.0');
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
  });

  it('Check again resumes a session-only sign-in when the server is listed again', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'no-keyring' });
    const { s, id, server } = await signedInProfile({ vault });
    server.health = answers('v2.0.0');
    await s.service.switchTo(id);
    const window = s.active();
    expect(window.token()).toBeNull();
    expect(s.service.view().compat.state).toBe('unsupported');

    const calls = vault.calls.length;
    vault.classification = { kind: 'protected' };
    server.health = answers('v1.0.0');
    const view = await s.service.retry();
    expect(view.compat.state).toBe('supported');
    expect(s.active()).toBe(window);
    expect(window.token()).toBe('tok-ada');
    expect(view.keep).toBe(false);
    expect(vault.calls.slice(calls)).toEqual([]);
  });

  it('keeps the signed-out set: a signed-out profile starts signed out on a supported server and is not read on another', async () => {
    const { s, id, server } = await signedInProfile();
    await s.service.switchTo(id);
    s.vault.removeFails = true;
    await s.service.signOut();
    await s.service.switchTo(null);
    server.health = answers('v1.0.0');
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    server.health = answers('v2.0.0');
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
  });

  it('a server that does not answer in time is unreachable, and the switch goes on', async () => {
    const { s, id, server } = await signedInProfile({ healthBoundMs: 20 });
    server.health = () => new Promise<HealthResult>(() => undefined);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.view().compat.state).toBe('unreachable');
  });

  it('a version check that throws is unreachable', async () => {
    const { s, id, server } = await signedInProfile();
    server.health = () => Promise.reject(new Error('boom'));
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.view().compat.state).toBe('unreachable');
  });

  it('says nothing is checked on the server list, and a new switch forgets the old verdict', async () => {
    const { s, id, server } = await signedInProfile();
    server.health = answers('v2.0.0');
    await s.service.switchTo(id);
    expect(s.service.view().compat.state).toBe('unsupported');
    await s.service.switchTo(null);
    expect(s.service.view().compat).toEqual({ state: 'none', server: null, desktop: '0.0.0', override: false, invalid: null });
    expect(s.service.signInPermitted()).toBe(false);
  });

  it('the development override lets an unlisted server sign in, still checks the credential, and says so', async () => {
    const { s, id, server } = await signedInProfile({ override: true });
    server.health = answers('v2.0.0');
    const checks = s.verified.length;
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    expect(s.verified.length).toBe(checks + 1);
    expect(s.service.view().compat).toEqual({ state: 'unlisted', server: 'v2.0.0', desktop: '0.0.0', override: true, invalid: null });
    expect(s.service.signInPermitted()).toBe(true);
    await s.service.switchTo(null);
    expect(s.service.view().compat.override).toBe(true);
  });

  it('the override does not reach a server that did not answer', async () => {
    const { s, id, server } = await signedInProfile({ override: true });
    server.health = () => Promise.resolve<HealthResult>({ kind: 'unreachable' });
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.signInPermitted()).toBe(false);
  });

  it('lets a sign-in through only for a supported server', async () => {
    const { s, id, server } = await signedInProfile();
    await s.service.switchTo(id);
    expect(s.service.signInPermitted()).toBe(true);
    server.health = answers('v2.0.0');
    await s.service.switchTo(id);
    expect(s.service.signInPermitted()).toBe(false);
  });

  it('shows the first answer a required family sent that was not what this app understands, as an incompatibility', async () => {
    const { s, id } = await signedInProfile();
    await s.service.switchTo(id);
    const { onInvalid } = s.active().spec;
    onInvalid('health');
    expect(s.service.view().compat.invalid).toBeNull();
    onInvalid('listChannels');
    onInvalid('whoami');
    expect(s.service.view().compat.invalid).toBe('channels');
    // It is a report, not a sign-out.
    expect(s.active().signedOut).toBe(false);
    await s.service.switchTo(null);
    expect(s.service.view().compat.invalid).toBeNull();
  });

  it('ignores a report from an activation that has been left', async () => {
    const { s, id } = await signedInProfile();
    await s.service.switchTo(id);
    const { onInvalid } = s.active().spec;
    await s.service.switchTo(null);
    onInvalid('whoami');
    expect(s.service.view().compat.invalid).toBeNull();
  });
});

// "Keep me signed in on this computer" (issue #2077), and what a restart finds.
describe('keeping a sign-in across restarts', () => {
  // A second service over the same profiles.json and vault: the app started again.
  async function restart(s: Awaited<ReturnType<typeof setup>>, options: { verify?: (o: string, t: string) => StoredCheck } = {}) {
    return setup({ vault: s.vault, files: s.files.text ?? undefined, ...options });
  }
  const noToken = (lines: readonly string[], token: string): void => {
    for (const line of lines) expect(line).not.toContain(token);
  };

  // A v11-capable process can recover from a transient storage failure.
  // The restart case instead starts with the process stuck on the fallback.
  async function skippedAtStart(
    options: Parameters<typeof setup>[0] = {},
    classification: FakeVault['classification'] = { kind: 'temporarilyUnavailable' },
  ) {
    const initial = await setup();
    const id = await addAndSwitch(initial, ORIGIN_A);
    initial.active().held = 'tok-saved';
    await initial.service.signedIn(ADA);
    initial.vault.classification = classification;
    const s = await setup({ vault: initial.vault, files: initial.files.text ?? undefined, ...options });
    return { s, id };
  }

  it('Check again restores a sign-in skipped at launch without switching profiles or windows', async () => {
    const { s, id } = await skippedAtStart();
    const window = s.active();
    expect(window.token()).toBeNull();
    expect(s.verified).toEqual([]);
    expect(s.service.view().notice).toBe('could-not-verify');
    expect(s.service.traySignInStatus()).toBe('Saved sign-in could not be restored');
    expect(s.service.view().keep).toBe(false);

    s.vault.classification = { kind: 'protected' };
    const view = await s.service.retry();
    expect(s.active()).toBe(window);
    expect(s.factory.made).toHaveLength(1);
    expect(s.verified).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(window.token()).toBe('tok-saved');
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    expect(view.notice).toBeNull();
    expect(s.service.traySignInStatus()).toBeNull();
    noToken([...s.log, JSON.stringify(view)], 'tok-saved');
  });

  it('offers a restart on the first restore with no keyring and leaves the saved sign-in sealed', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    expect(s.service.view()).toMatchObject({ notice: 'restart-for-keyring', keep: false });

    expect(s.service.traySignInStatus()).toBe('Saved sign-in could not be restored');
    expect(s.active().token()).toBeNull();
    expect(s.verified).toEqual([]);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    expect((await s.service.retry()).notice).toBe('restart-for-keyring');

    s.vault.classification = { kind: 'protected' };
    const next = await restart(s);
    expect(next.active().token()).toBe('tok-saved');
    expect(next.service.view().notice).toBeNull();
  });

  // Issue #2990: the keyring was gone when this run started, so the saved
  // sign-in stayed sealed. Sign-ins without keep in that run are not that
  // entry's, and must not delete it.
  const ADA_OPERATOR = { ...ADA, lasting: false, operator: 'kept' } satisfies Account;
  it.each([
    ['no keyring at start', { kind: 'sessionOnly', reason: 'no-keyring' }, 'restart-for-keyring'],
    ['a keyring that did not answer', { kind: 'temporarilyUnavailable' }, 'could-not-verify'],
  ] as const)('a sign-in without keep leaves a saved sign-in this run could not read (%s)', async (_name, classification, notice) => {
    const { s, id } = await skippedAtStart({}, classification);
    expect(s.service.view().notice).toBe(notice);
    const calls = s.vault.calls.length;
    // An operator, window-only: nothing kept, nothing held.
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    expect(s.service.view().notice).toBe('operator-window-only');
    // Then a member, held in memory for this run.
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls.slice(calls)).not.toContain(`remove ${id}`);
    expect(s.vault.calls.slice(calls)).not.toContain(`put ${id}`);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');

    // The next start with protected storage restores it.
    s.vault.classification = { kind: 'protected' };
    const next = await restart(s);
    expect(next.active().token()).toBe('tok-saved');
    expect(next.service.view().notice).toBeNull();
  });

  it.each([
    ['before the sign-in', true],
    ['after the sign-in', false],
  ] as const)('an explicit decline still deletes a saved sign-in this run could not read (turned off %s)', async (_name, first) => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    if (first) await s.service.setKeep(false);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    if (!first) await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls).toContain(`remove ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    // "You'll be asked to sign in next time."
    s.vault.classification = { kind: 'protected' };
    const next = await restart(s);
    expect(next.active().token()).toBeNull();
  });

  it('a read answered after a write does not mark the written entry unread', async () => {
    const { s, id } = await skippedAtStart();
    const window = s.active();
    s.vault.classification = { kind: 'protected' };
    // Check again's read is issued now and answered only after the write below.
    let answer: (got: GetResult) => void = () => undefined;
    let asked = (): void => undefined;
    const reading = new Promise<void>((resolve) => { asked = resolve; });
    // Only that first read is held; later ones (a write reads what it
    // replaces, issue #2993) are answered as usual.
    const get = s.vault.get.bind(s.vault);
    let held = false;
    s.vault.get = (gid) => {
      if (held) return get(gid);
      held = true;
      asked();
      return new Promise<GetResult>((resolve) => { answer = resolve; });
    };
    const retrying = s.service.retry();
    await reading;
    // Meanwhile the person signs in and keeps it: the entry is now this run's.
    await s.service.setKeep(true);
    window.held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-new');
    answer({ kind: 'temporarilyUnavailable' });
    await retrying;
    // An operator's window-only sign-in then replaces it: the entry it
    // replaces was written this run, so it comes out.
    window.held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('a sign-in without keep retries the delete of a sign-out that failed, even for an entry this run could not read', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    s.vault.removeFails = true;
    await s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    s.vault.removeFails = false;
    const calls = s.vault.calls.length;
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls.slice(calls)).toContain(`remove ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  // Issue #2996: signing out of a window that holds its own credential, over
  // a saved sign-in this run could not read. The sign-out deletes the entry
  // (ADR-012's desktop amendment), and one it could not revoke is reported as
  // not sent, never as ended.
  it.each([
    ['no keyring at start', { kind: 'sessionOnly', reason: 'no-keyring' }],
    ['a keyring that did not answer', { kind: 'temporarilyUnavailable' }],
  ] as const)('signing out over a saved sign-in this run could not read reports it unsent (%s)', async (_name, classification) => {
    const { s, id } = await skippedAtStart({}, classification);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    // The window's own credential was ended; the sealed one was not sent anywhere.
    expect(s.active().signedOut).toBe(false);
    expect(s.factory.made.at(-2)?.signedOut).toBe(true);
    expect(s.revoked.map(([, token]) => token)).not.toContain('tok-saved');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.log).toContain('log: conch-desktop: a saved sign-in this run could not read was deleted at sign-out without telling the server');
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-op');
    // Never restored: the next start with protected storage starts signed out.
    s.vault.classification = { kind: 'protected' };
    const next = await restart(s);
    expect(next.active().token()).toBeNull();
    expect(next.revoked).toEqual([]);
  });

  it('signing out over a saved sign-in this run could not read revokes it at its own origin once the keyring answers', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'temporarilyUnavailable' });
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    s.vault.classification = { kind: 'protected' };
    expect(await s.service.signOut()).toBe('ended');
    expect(s.service.view().notice).toBeNull();
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-op');
  });

  // Issue #2996, the explicit decline: turning keeping off with a sign-in
  // deletes a saved sign-in this run could not read (#2990), and ends it as
  // sign-out does.
  it.each([
    ['an operator, turned off after the sign-in', ADA_OPERATOR, false],
    ['a member, turned off after the sign-in', ADA, false],
    ['an operator, turned off before the sign-in', ADA_OPERATOR, true],
    ['a member, turned off before the sign-in', ADA, true],
  ] as const)('turning keeping off over a saved sign-in this run could not read reports it unsent (%s)', async (_name, account, first) => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    if (first) await s.service.setKeep(false);
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(account)).toBe(true);
    if (!first) await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked.map(([, token]) => token)).not.toContain('tok-saved');
    expect(s.service.view().notice).toBe('revocation-unsent');
    expect(s.log).toContain('log: conch-desktop: a saved sign-in this run could not read was deleted when keeping was turned off, without telling the server');
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-new');
  });

  it('turning keeping off over a saved sign-in this run could not read revokes it at its own origin once the keyring answers', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'temporarilyUnavailable' });
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    s.vault.classification = { kind: 'protected' };
    await s.service.setKeep(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().notice).not.toBe('revocation-unsent');
    expect(s.service.view().notice).not.toBe('revocation-unconfirmed');
    noToken(s.log, 'tok-saved');
  });

  it('unticking keep on an empty form leaves a saved sign-in this run could not read', async () => {
    // Deliberate: with no sign-in there is nothing to replace it, and an
    // unreadable credential cannot be revoked, so it waits for a start that
    // can read it.
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    const calls = s.vault.calls.length;
    await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls.slice(calls)).not.toContain(`remove ${id}`);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    expect(s.revoked).toEqual([]);
    s.vault.classification = { kind: 'protected' };
    const next = await restart(s);
    expect(next.active().token()).toBe('tok-saved');
  });

  it('signing out with a sign-in held in memory over a saved sign-in this run could not read reports it unsent', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    // A member's sign-in, held in main's memory for this run; then its
    // window lost it (a 401), so the window holds none.
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    s.active().held = null;
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.service.view().notice).toBe('revocation-unsent');
    // The held one was ended at its server; the sealed one was never sent.
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-member']]);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-member');
  });

  // Under a compatibility hold a saved credential is not decrypted, let alone
  // sent (ADR-012): the entry still comes out, and the person is told.
  async function heldOver() {
    let version = 'v1.0.0';
    const { s, id } = await skippedAtStart({ health: () => Promise.resolve({ kind: 'answered', version }) });
    version = 'v2.0.0';
    // Readable now: only the hold keeps it from being read and revoked.
    s.vault.classification = { kind: 'protected' };
    expect((await s.service.retry()).compat.state).toBe('unsupported');
    s.active().held = 'tok-op';
    return { s, id, calls: s.vault.calls.length };
  }

  it('turning keeping off under a hold reads and sends nothing, and reports the saved sign-in unsent', async () => {
    const { s, id, calls } = await heldOver();
    await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls.slice(calls)).not.toContain(`get ${id}`);
    expect(s.revoked).toEqual([]);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-saved');
  });

  it('signing out under a hold reads and sends nothing of the saved sign-in, and reports it unsent', async () => {
    const { s, id, calls } = await heldOver();
    expect(await s.service.signOut()).toBe('unsent');
    expect(s.vault.calls.slice(calls)).not.toContain(`get ${id}`);
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('revocation-unsent');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log, 'tok-saved');
  });

  it('removing a profile under a hold reads and sends nothing of the saved sign-in beside the window’s', async () => {
    const { s, id, calls } = await heldOver();
    expect(await s.service.remove(id)).toBe(true);
    expect(s.vault.calls.slice(calls)).not.toContain(`get ${id}`);
    expect(s.revoked).toEqual([]);
    noToken(s.log, 'tok-saved');
  });

  it('a revocation the server may not have heard is still reported when the saved sign-in is revoked at sign-out', async () => {
    const { s } = await skippedAtStart({ revoke: () => Promise.resolve('unconfirmed') }, { kind: 'temporarilyUnavailable' });
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    s.vault.classification = { kind: 'protected' };
    expect(await s.service.signOut()).toBe('unconfirmed');
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
  });

  it('still deletes a saved sign-in this run read when an operator then signs in without keep', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'protected' });
    expect(s.active().token()).toBe('tok-saved');
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls).toContain(`remove ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('still deletes a saved sign-in this run read when a member then signs in without keep', async () => {
    // Read, but the server could not be asked, so the window starts signed out.
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'unreachable' }) }, { kind: 'protected' });
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    await s.service.setKeep(false);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls).toContain(`remove ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  // Issue #2993: a saved sign-in this run read and a new sign-in replaced is
  // ended at its own server, not left live until its idle limit.
  it('revokes a read saved sign-in once, at its own server, when an operator replaces it without keep', async () => {
    const initial = await setup();
    const a = await addAndSwitch(initial, ORIGIN_A);
    initial.active().held = 'tok-a';
    await initial.service.signedIn(ADA);
    const b = await addAndSwitch(initial, ORIGIN_B);
    initial.active().held = 'tok-b';
    await initial.service.signedIn(GRACE);
    // The next start reads both: A while it is active, then B on the switch.
    const s = await restart(initial, { verify: (origin) => ({ kind: 'account', account: origin === ORIGIN_A ? ADA : GRACE }) });
    await s.service.switchTo(a);
    expect(s.active().token()).toBe('tok-a');
    await s.service.switchTo(b);
    expect(s.active().token()).toBe('tok-b');
    s.active().held = 'tok-op';
    expect(await s.service.signedIn({ ...GRACE, lasting: false, operator: 'kept' })).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(b)).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_B, 'tok-b']]);
    // The other profile's sign-in is untouched, at its server and in the vault.
    expect(s.vault.secrets.get(a)).toBe('tok-a');
    // Nothing more is revoked by a later unkept choice in the same window.
    await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.revoked).toEqual([[ORIGIN_B, 'tok-b']]);
    noToken(s.log, 'tok-b');
  });

  it('revokes a read saved sign-in once when a member sign-in is held in memory in its place', async () => {
    // Read, but the server could not be asked, so the window starts signed out.
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'unreachable' }) }, { kind: 'protected' });
    expect(s.active().token()).toBeNull();
    await s.service.setKeep(false);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    noToken(s.log, 'tok-saved');
  });

  it('revokes a read saved sign-in once when a kept member sign-in is stored over it', async () => {
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'unreachable' }) }, { kind: 'protected' });
    expect(s.active().token()).toBeNull();
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-member');
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    // Turning keep off afterwards deletes this run's own entry, and does not
    // revoke the sign-in in force.
    await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
  });

  it('never revokes the restored sign-in in force when keep is turned off', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'protected' });
    expect(s.active().token()).toBe('tok-saved');
    await s.service.setKeep(false);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(s.active().token()).toBe('tok-saved');
  });

  it('neither revokes nor deletes a saved sign-in this run could not read', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(ADA_OPERATOR)).toBe(true);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    expect(s.revoked.filter(([, token]) => token === 'tok-saved')).toEqual([]);
  });

  it('deletes but never revokes a saved sign-in this run could not read when keep is turned off', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    await s.service.setKeep(false);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    // This run never had its credential, so nothing is sent anywhere.
    expect(s.revoked).toEqual([]);
  });

  it.each([
    ['fails', () => Promise.reject(new Error('offline')), 'unsent'],
    ['does not answer in time', () => new Promise<never>(() => undefined), 'unconfirmed'],
  ] as const)('completes the sign-in when revoking the replaced sign-in %s', async (_name, revoke, outcome) => {
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'unreachable' }), revoke, revokeBoundMs: 20 }, { kind: 'protected' });
    await s.service.setKeep(false);
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.active().token()).toBe('tok-member');
    await new Promise((r) => setTimeout(r, 60));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(s.log).toContain(outcome === 'unsent'
      ? 'log: conch-desktop: a replaced saved sign-in could not be revoked at its server'
      : 'log: conch-desktop: a replaced saved sign-in was not confirmed ended at its server');
    noToken(s.log, 'tok-saved');
  });

  // Issue #2993's review: nothing is kept in main between a read and a
  // replacement; the entry is read again when it is deleted or written over.
  // A kept sign-in, then an entry that no longer holds the window's
  // credential (a write main lost track of, landing late).
  async function keptThenOther() {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-window';
    await s.service.signedIn(ADA);
    s.vault.secrets.set(id, 'tok-other');
    return { s, id };
  }

  it('sign-out revokes a saved credential other than the window\'s, once, at its own server', async () => {
    const { s, id } = await keptThenOther();
    expect(await s.service.signOut()).toBe('ended');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-other']]);
    expect(s.vault.secrets.has(id)).toBe(false);
    noToken(s.log, 'tok-other');
  });

  it('remove revokes a saved credential other than the window\'s, once, at its own server', async () => {
    const { s, id } = await keptThenOther();
    expect(await s.service.remove(id)).toBe(true);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-other']]);
    noToken(s.log, 'tok-other');
  });

  // Profile A kept tok-a1; a later sign-in tok-a2 could not be written
  // (session-only for now), so it is held. Then B is made active.
  async function heldOverKeptThenB(options: Parameters<typeof setup>[0] = {}) {
    const s = await setup(options);
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a1';
    await s.service.signedIn(ADA);
    s.vault.classification = { kind: 'sessionOnly', reason: 'insecure-backend' };
    s.active().held = 'tok-a2';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(a)).toBe('tok-a1');
    await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-b';
    await s.service.signedIn(GRACE);
    expect(s.revoked).toEqual([]);
    return { s, a };
  }

  it('a write over a profile that is not active revokes what it replaced at that profile\'s server only', async () => {
    const { s, a } = await heldOverKeptThenB();
    s.vault.classification = { kind: 'protected' };
    const asked = s.asked.length;
    await s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(a)).toBe('tok-a2');
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-a1']]);
    // A's server was asked whether it may be told; B's credential never moved.
    expect(s.asked.slice(asked)).toContain(ORIGIN_A);
    expect(s.active().token()).toBe('tok-b');
  });

  it('sends nothing to a server off the allowlist when a write replaces its profile\'s entry', async () => {
    let versionA = 'v1.0.0';
    const health = (origin: string): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: origin === ORIGIN_A ? versionA : 'v1.0.0' });
    const { s, a } = await heldOverKeptThenB({ health });
    versionA = 'v2.0.0';
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(a)).toBe('tok-a2');
    expect(s.revoked).toEqual([]);
    expect(s.log).toContain('log: conch-desktop: a saved sign-in written over was not confirmed ended at its server');
    noToken(s.log, 'tok-a1');
  });

  it('a write never revokes the credential it writes, even when the entry already holds it', async () => {
    const { s, a } = await heldOverKeptThenB();
    // tok-a2's earlier write, reported failed, landed after all.
    s.vault.secrets.set(a, 'tok-a2');
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(a)).toBe('tok-a2');
    expect(s.revoked).toEqual([]);
  });

  it('removing a kept profile revokes nothing beside the window\'s own sign-in', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const window = s.active();
    expect(await s.service.remove(id)).toBe(true);
    expect(window.signedOut).toBe(true);
    expect(s.revoked).toEqual([]);
  });

  it('signing out of a kept sign-in whose entry cannot be read now is ended, not unsent', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    s.vault.classification = { kind: 'temporarilyUnavailable' };
    expect(await s.service.signOut()).toBe('ended');
    await new Promise((r) => setTimeout(r, 10));
    expect(s.service.view().notice).toBeNull();
    expect(s.revoked).toEqual([]);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.log).toContain('log: conch-desktop: a saved sign-in was deleted without being read again');
  });

  it('a write that timed out (it may still land) revokes nothing it might replace', async () => {
    const s = await setup({ vaultBoundMs: 30 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a1';
    await s.service.signedIn(ADA);
    s.vault.putGate = new Promise<void>(() => undefined);
    s.active().held = 'tok-a2';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 60));
    expect(s.vault.secrets.get(id)).toBe('tok-a1');
    expect(s.revoked).toEqual([]);
  });

  it('removing a profile that is not active asks its server first, and sends nothing off the allowlist', async () => {
    let versionA = 'v1.0.0';
    const health = (origin: string): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: origin === ORIGIN_A ? versionA : 'v1.0.0' });
    const { s, a } = await heldOverKeptThenB({ health });
    versionA = 'v2.0.0';
    // The entry is readable again: only A's server decides.
    s.vault.classification = { kind: 'protected' };
    const asked = s.asked.length;
    expect(await s.service.remove(a)).toBe(true);
    // Asked once, for both credentials (issue #3012).
    expect(s.asked.slice(asked).filter((o) => o === ORIGIN_A)).toHaveLength(1);
    // Neither the held credential nor the saved one goes to a server off the
    // allowlist (issue #3012), and the removal is reported unsent.
    expect(s.revoked).toEqual([]);
    expect(s.store.get(a)).toBeUndefined();
    expect(s.log.filter((l) => l.includes('removed profile'))).toEqual([
      'log: conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist',
      'log: conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there',
    ]);
    noToken(s.log, 'tok-a1');
    noToken(s.log, 'tok-a2');
  });

  it('a keep turned off while its write was on its way never revokes the credential it holds', async () => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    let open = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => { open = resolve; });
    s.active().held = 'tok-x';
    const signing = s.service.signedIn(ADA);
    await new Promise((r) => setTimeout(r, 5));
    // The re-read of turning keep off is answered only after the switch below.
    const get = s.vault.get.bind(s.vault);
    let answer = (): void => undefined;
    s.vault.get = (gid) => {
      s.vault.get = get;
      const got = get(gid);
      return new Promise<GetResult>((resolve) => { answer = () => { void got.then(resolve); }; });
    };
    const off = s.service.setKeep(false);
    open();
    expect(await signing).toBe(true);
    await addAndSwitch(s, ORIGIN_B);
    answer();
    await off;
    await new Promise((r) => setTimeout(r, 10));
    expect(s.revoked).toEqual([]);
    // A reopens with the credential it holds, still good at its server.
    await s.service.switchTo(a);
    expect(s.active().token()).toBe('tok-x');
  });

  it('a write that did not store revokes nothing', async () => {
    const { s } = await heldOverKeptThenB();
    // Still session-only: Retry writes nothing, so nothing was replaced.
    await s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.revoked).toEqual([]);
  });

  // The state #3000's review named: an entry read and restored, then
  // unreadable in a later window over which a member signed in without keep.
  async function restoredThenSealed() {
    const { s, id } = await skippedAtStart({}, { kind: 'protected' });
    expect(s.active().token()).toBe('tok-saved');
    await s.service.switchTo(null);
    s.vault.classification = { kind: 'temporarilyUnavailable' };
    await s.service.switchTo(id);
    expect(s.active().token()).toBeNull();
    s.active().held = 'tok-member';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    return { s, id };
  }

  it.each([
    ['turning keep off, keyring still sealed', 'decline', false, [], 'revocation-unsent'],
    ['turning keep off, keyring back', 'decline', true, [[ORIGIN_A, 'tok-saved']], null],
    ['signing out, keyring still sealed', 'sign-out', false, [], 'revocation-unsent'],
    ['signing out, keyring back', 'sign-out', true, [[ORIGIN_A, 'tok-saved']], null],
  ] as const)('a restored then sealed saved sign-in gives one outcome: %s', async (_name, act, back, revoked, notice) => {
    const { s, id } = await restoredThenSealed();
    if (back) s.vault.classification = { kind: 'protected' };
    if (act === 'decline') await s.service.setKeep(false);
    else await s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked).toEqual(revoked);
    expect(s.service.view().notice).toBe(notice);
    // A sign-out after the decline finds nothing left: nothing more is sent,
    // and the outcome is that of the window's own credential.
    if (act === 'decline') {
      expect(await s.service.signOut()).toBe('ended');
      await new Promise((r) => setTimeout(r, 10));
      expect(s.revoked).toEqual(revoked);
    }
    noToken(s.log, 'tok-saved');
  });

  // Issue #3002, case 1: the outcome of a decline's re-read belongs to its
  // profile, even if another was made active while the keyring answered.
  it('turning keeping off over a saved sign-in this run could not read, then switching away, still shows revocation-unsent on that profile', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    // The decline's re-read is answered only after the switch below.
    const get = s.vault.get.bind(s.vault);
    let answer = (): void => undefined;
    s.vault.get = (gid) => {
      s.vault.get = get;
      const got = get(gid);
      return new Promise<GetResult>((resolve) => { answer = () => { void got.then(resolve); }; });
    };
    const off = s.service.setKeep(false);
    await addAndSwitch(s, ORIGIN_B);
    answer();
    await off;
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked.map(([, token]) => token)).not.toContain('tok-saved');
    // B's window says nothing of A's sign-in; A's does when it is back.
    expect(s.service.view().notice).not.toBe('revocation-unsent');
    expect(await s.service.switchTo(id)).toBe(true);
    expect(s.active().token()).toBe('tok-new');
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-new');
  });

  // Issue #3002, case 2: a kept sign-in written over a saved sign-in this run
  // could not read revokes it if it can be read now, and says so otherwise.
  it.each([
    ['still sealed', true, [], 'revocation-unsent'],
    ['readable again', false, [[ORIGIN_A, 'tok-saved']], null],
  ] as const)('a kept sign-in written over a saved sign-in this run could not read (%s)', async (_name, sealed, revoked, notice) => {
    const { s, id } = await skippedAtStart({}, { kind: 'temporarilyUnavailable' });
    s.vault.classification = { kind: 'protected' };
    if (sealed) s.vault.unusable.add(id);
    await s.service.setKeep(true);
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-new');
    expect(s.revoked).toEqual(revoked);
    expect(s.service.view().notice).toBe(notice);
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-new');
  });

  // Issue #3002, case 3: an entry this run read (and did not use: its server
  // did not answer), then could not read again when it is deleted, may hold
  // a sign-in other than the window's. It is reported unsent.
  it.each(['decline', 'sign-out'] as const)('a saved sign-in read earlier but sealed when it is deleted is reported unsent (%s)', async (act) => {
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'unreachable' }) }, { kind: 'protected' });
    expect(s.active().token()).toBeNull();
    s.vault.classification = { kind: 'temporarilyUnavailable' };
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-saved');
    if (act === 'decline') await s.service.setKeep(false);
    else await s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.revoked.map(([, token]) => token)).not.toContain('tok-saved');
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-new');
  });

  // Issue #3002, case 4: the credential a write replaces is kept only a
  // vault bound past the read. A write that lands later has replaced one main
  // no longer has, so it cannot be revoked; the person is told.
  it('a write that times out and lands later shows revocation-unsent for the sign-in it replaced', async () => {
    const s = await setup({ vaultBoundMs: 30 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a1';
    await s.service.signedIn(ADA);
    let open = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => { open = resolve; });
    s.active().held = 'tok-a2';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.service.view().notice).toBe('not-kept');
    await new Promise((r) => setTimeout(r, 80));
    open();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-a2');
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-a1');
    noToken(s.log, 'tok-a2');
  });

  // Issue #3002, case 2 for a kept operator (PR #3020's review): the real
  // vault answers the unreadable entry's read before the slower write, and
  // keeping the operator's sign-in must not then clear the notice.
  it('a kept operator sign-in written over an unreadable entry keeps revocation-unsent when the write answers after the read', async () => {
    const { s, id } = await skippedAtStart({}, { kind: 'temporarilyUnavailable' });
    s.vault.classification = { kind: 'protected' };
    s.vault.unusable.add(id);
    // Check again: storage is protected now, and the entry still cannot be read.
    expect((await s.service.retry()).notice).toBe('sign-in-again');
    let open = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => { open = resolve; });
    s.active().held = 'tok-op';
    const signing = s.service.signedIn(ADA_OPERATOR, undefined, 'requested');
    await new Promise((r) => setTimeout(r, 5));
    expect(s.service.view().notice).not.toBe('revocation-unsent');
    open();
    expect(await signing).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-saved');
    noToken(s.log, 'tok-op');
  });

  // PR #3020's review: Check again writes a held sign-in over a kept one
  // while its server is on hold. Nothing is decrypted or sent. The notice it
  // raises is owed to the profile, so whatever the same retry's recheck then
  // puts in the notice slot, it shows once no other notice is up.
  it.each([
    ['still unsupported', 'unsupported', 'account', 'revocation-unsent'],
    ['supported again, restored', 'lifted', 'account', 'revocation-unsent'],
    ['still unreachable', 'unreachable', 'account', 'server-unreachable'],
    ['supported again, whoami silent', 'lifted', 'unreachable', 'server-unreachable'],
    ['supported again, the sign-in ended', 'lifted', 'rejected', 'sign-in-ended'],
  ] as const)('Check again under a hold writing over a kept sign-in keeps revocation-unsent (%s)', async (_name, recheck, whoami, first) => {
    let health: HealthResult = { kind: 'answered', version: 'v1.0.0' };
    let answer: 'account' | 'unreachable' | 'rejected' = 'account';
    const s = await setup({
      health: () => Promise.resolve(health),
      verify: () => (answer === 'account' ? { kind: 'account', account: ADA } : { kind: answer }),
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a1';
    await s.service.signedIn(ADA);
    s.vault.classification = { kind: 'sessionOnly', reason: 'insecure-backend' };
    s.active().held = 'tok-a2';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(a)).toBe('tok-a1');
    // Back to A under a hold: the held sign-in is not handed to the window.
    health = recheck === 'unreachable' ? { kind: 'unreachable' } : { kind: 'answered', version: 'v2.0.0' };
    await s.service.switchTo(null);
    await s.service.switchTo(a);
    expect(s.active().token()).toBeNull();
    // Check again writes it, still under the hold; its recheck then answers.
    if (recheck === 'lifted') health = { kind: 'answered', version: 'v1.0.0' };
    answer = whoami;
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.get(a) === undefined || s.vault.secrets.get(a) === 'tok-a2').toBe(true);
    expect(s.revoked.map(([, token]) => token)).not.toContain('tok-a1');
    expect(s.service.view().notice).toBe(first);
    // The server answers and confirms the account; A is left and entered again.
    health = { kind: 'answered', version: 'v1.0.0' };
    answer = 'account';
    await s.service.switchTo(null);
    await s.service.switchTo(a);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log, 'tok-a1');
    noToken(s.log, 'tok-a2');
    await s.service.close();
  });

  // Issue #3002, the keep form: main reports an explicit decline in the view,
  // so a form shown again reads it rather than forgetting it.
  it('reports an explicit decline in the view until keeping is turned back on', async () => {
    const { s } = await skippedAtStart({}, { kind: 'sessionOnly', reason: 'no-keyring' });
    expect(s.service.view()).toMatchObject({ notice: 'restart-for-keyring', declined: false });
    expect(await s.service.setKeep(false)).toMatchObject({ keep: false, declined: true });
    expect(s.service.view().declined).toBe(true);
    expect((await s.service.setKeep(true)).declined).toBe(false);
  });

  it('checks compatibility again before reading a skipped sign-in and leaves it sealed on a mismatch', async () => {
    let version = 'v1.0.0';
    const { s, id } = await skippedAtStart({ health: () => Promise.resolve({ kind: 'answered', version }) });
    const calls = s.vault.calls.length;
    version = 'v2.0.0';
    s.vault.classification = { kind: 'protected' };
    const view = await s.service.retry();
    expect(view.compat).toMatchObject({ state: 'unsupported', server: 'v2.0.0' });
    expect(s.vault.calls.slice(calls)).not.toContain(`get ${id}`);
    expect(s.verified).toEqual([]);
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.has(id)).toBe(true);
    expect(s.service.traySignInStatus()).toBe('Sign-in paused for this server version');

    const window = s.active();
    version = 'v1.0.0';
    expect((await s.service.retry()).compat.state).toBe('supported');
    expect(s.active()).toBe(window);
    expect(s.verified).toEqual([[ORIGIN_A, 'tok-saved']]);
    expect(window.token()).toBe('tok-saved');
  });

  it.each([
    { ...ADA, id: 99 },
    { ...ADA, lasting: false },
    { ...ADA, lasting: false, guest: true },
  ])('does not adopt a saved account that is ineligible or mismatched (%j)', async (account) => {
    const { s, id } = await skippedAtStart({ verify: () => ({ kind: 'account', account }) });
    s.vault.classification = { kind: 'protected' };
    expect((await s.service.retry()).notice).toBe('account-mismatch');
    expect(s.active().token()).toBeNull();
    expect(s.vault.calls).toContain(`remove ${id}`);
  });

  it('a late Check again cannot restore a sign-in after sign-out', async () => {
    let started: () => void = () => undefined;
    let finish: (result: StoredCheck) => void = () => undefined;
    const checking = new Promise<void>((resolve) => { started = resolve; });
    const checked = new Promise<StoredCheck>((resolve) => { finish = resolve; });
    const { s, id } = await skippedAtStart({ verify: () => { started(); return checked; } });
    const window = s.active();
    s.vault.classification = { kind: 'protected' };
    const retry = s.service.retry();
    await checking;
    await s.service.signOut();
    finish({ kind: 'account', account: ADA });
    await retry;
    expect(window.token()).toBeNull();
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('does not restore for a document that reloaded during the storage check', async () => {
    const { s } = await skippedAtStart();
    const window = s.active();
    let document = 0;
    window.beginRestore = () => {
      const captured = document;
      return {
        stillSignedOut: () => captured === document,
        apply: (token) => { window.held = token; },
      };
    };
    s.vault.classification = { kind: 'protected' };
    const retry = s.service.retry();
    document++;
    await retry;
    expect(s.verified).toEqual([]);
    expect(window.token()).toBeNull();
    expect(s.service.view().notice).toBe('could-not-verify');
  });

  // Issue #2905: the update notice is derived again when the active server's
  // version changes, so "matches your server" never lags a switch.
  it('tells of every change of the active server’s verdict or version', async () => {
    const seen: (string | null)[] = [];
    const versions: Record<string, string> = { [ORIGIN_A]: 'v1.0.0', [ORIGIN_B]: 'v2.0.0' };
    const s = await setup({
      servers: ['v1.0.0', 'v2.0.0'],
      health: (origin) => Promise.resolve<HealthResult>({ kind: 'answered', version: versions[origin] ?? null }),
      onCompatChange: () => {
        seen.push(s.service.view().compat.server);
      },
    });
    await addAndSwitch(s, ORIGIN_A);
    await addAndSwitch(s, ORIGIN_B);
    // Each switch forgets the old verdict, then learns the new server's.
    expect(seen).toEqual(['v1.0.0', null, 'v2.0.0']);
    expect(s.service.view().compat.server).toBe('v2.0.0');
  });

  it('publishes a failed save with no renderer call and clears the notice after saving on Retry', async () => {
    let changes = 0;
    const s = await setup({ onNoticeChange: () => { changes++; } });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.vault.classification = { kind: 'sessionOnly', reason: 'no-keyring' };
    s.active().held = 'tok-save';
    await s.service.signedIn(ADA);
    expect(changes).toBe(1);
    expect(s.service.view().notice).toBe('not-kept');
    expect(s.service.traySignInStatus()).toBe('Sign-in could not be saved');
    expect(s.vault.secrets.has(id)).toBe(false);
    s.vault.classification = { kind: 'protected' };
    expect((await s.service.retry()).notice).toBeNull();
    expect(s.service.traySignInStatus()).toBeNull();
    expect(changes).toBe(2);
  });

  it('checking storage from the server list does not opt in an unchecked sign-in choice', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'no-keyring' }) });
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().keep).toBe(false);
    s.vault.classification = { kind: 'protected' };
    const view = await s.service.retry();
    expect(view.storage).toEqual({ kind: 'protected' });
    expect(view.keep).toBe(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.service.view().notice).toBeNull();
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.active().token()).toBe('tok-ada');
  });

  it('is on by default: a member’s sign-in goes to the vault, and a restart opens signed in without a password', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().keep).toBe(true);
    // The sign-in form links the Linux guide's section; main names it.
    expect(s.service.view().keepHelp).toBe('https://github.com/njdaniel/conch/blob/main/docs/desktop/linux.md#staying-signed-in');
    s.active().held = 'tok-ada';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    expect(s.log).toContain('log: conch-desktop: a sign-in was kept in the keyring');

    const again = await restart(s);
    expect(again.active().spec.profile?.id).toBe(id);
    expect(again.active().spec.token).toBe('tok-ada');
    expect(again.verified).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(again.log).toContain('log: conch-desktop: a saved sign-in was restored');
    noToken([...s.log, ...again.log], 'tok-ada');
  });

  it('unchecked: nothing is written, the sign-in lasts this run only, an older entry is deleted, and a restart asks again', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.vault.secrets.set(id, 'tok-older');
    expect((await s.service.setKeep(false)).keep).toBe(false);
    s.active().held = 'tok-ada';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    // This run keeps it in memory: a switch away and back is still signed in.
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    // "Don't keep" holds for the profile for this run: its later window
    // shows it, and a sign-out ends it.
    expect(s.service.view().keep).toBe(false);

    const again = await restart(s);
    expect(again.active().spec.token).toBeNull();
    expect(again.log).toContain('log: conch-desktop: no saved sign-in for this server');
  });

  it('names help only where the platform’s guide covers staying signed in', () => {
    expect(keepHelpFor('linux')).toMatch(/^https:\/\/github\.com\/njdaniel\/conch\/blob\/main\/docs\/desktop\/linux\.md#staying-signed-in$/);
    expect(keepHelpFor('win32')).toBeNull();
    expect(keepHelpFor('darwin')).toBeNull();
  });

  it('"don\u2019t keep" survives a switch away and back: a password change there (a rotated credential) is not put either', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    // The new window shows no box; its password change rotates the credential
    // and comes back through signedIn, as replaceCredential does.
    s.active().held = 'tok-ada-rotated';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().keep).toBe(false);
    // A sign-out ends the choice: the next sign-in form starts kept again.
    await s.service.signOut();
    expect(s.service.view().keep).toBe(true);
  });

  it('turned off while the keep\u2019s write is on its way, what it wrote comes out and the sign-in lasts this run', async () => {
    const vault = fakeVault();
    let open: () => void = () => undefined;
    vault.putGate = new Promise<void>((resolve) => {
      open = resolve;
    });
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    const signing = s.service.signedIn(ADA);
    await new Promise((r) => setTimeout(r, 5));
    const turningOff = s.service.setKeep(false);
    open();
    await signing;
    await turningOff;
    await new Promise((r) => setTimeout(r, 10));
    expect(vault.secrets.has(id)).toBe(false);
    expect(s.service.view().keep).toBe(false);
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    expect((await restart(s)).active().spec.token).toBeNull();
  });

  it('turned off again while turning it back on is writing, nothing stays in the vault', async () => {
    const vault = fakeVault();
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await new Promise((r) => setTimeout(r, 10));
    let open: () => void = () => undefined;
    vault.putGate = new Promise<void>((resolve) => {
      open = resolve;
    });
    const on = s.service.setKeep(true);
    await new Promise((r) => setTimeout(r, 5));
    const off = s.service.setKeep(false);
    open();
    await on;
    await off;
    await new Promise((r) => setTimeout(r, 10));
    expect(vault.secrets.has(id)).toBe(false);
    expect(s.service.view().keep).toBe(false);
    // And Retry does not put it later.
    await s.service.retry();
    expect(vault.secrets.has(id)).toBe(false);
  });

  // A write the bound reported failed may still land (review of 59ce6835):
  // with the choice off, it never stays in the vault.
  function lateVault() {
    const vault = fakeVault();
    let land: () => void = () => undefined;
    vault.putGate = new Promise<void>((resolve) => {
      land = resolve;
    });
    return {
      vault,
      land: () => {
        land();
      },
    };
  }
  const later = (ms: number) => new Promise((r) => setTimeout(r, ms));

  it('on, then off while the write is pending past the bound: the write that lands late is deleted', async () => {
    const { vault, land } = lateVault();
    const s = await setup({ vault, vaultBoundMs: 20 });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    vault.putGate = null;
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const late = lateVault();
    vault.putGate = late.vault.putGate;
    const on = s.service.setKeep(true);
    await later(5);
    const off = s.service.setKeep(false);
    await on;
    // The bound has passed: the write was reported failed, and is still on its way.
    late.land();
    land();
    await off;
    await later(10);
    expect(vault.secrets.has(id)).toBe(false);
    expect(s.service.view().keep).toBe(false);
  });

  it('a sign-in whose write lands after the bound, then off: the late write is deleted', async () => {
    const { vault, land } = lateVault();
    const s = await setup({ vault, vaultBoundMs: 20 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.service.view().notice).toBe('not-kept');
    const off = s.service.setKeep(false);
    land();
    await off;
    await later(10);
    expect(vault.secrets.has(id)).toBe(false);
    expect((await restart(s)).active().spec.token).toBeNull();
  });

  it('a sign-out while turning it back on is writing leaves no stale "don\u2019t keep": the next form starts kept', async () => {
    const { vault, land } = lateVault();
    vault.putGate = null;
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const gate = lateVault();
    vault.putGate = gate.vault.putGate;
    const on = s.service.setKeep(true);
    await later(5);
    await s.service.signOut();
    gate.land();
    land();
    await on;
    await later(10);
    expect(s.service.view().keep).toBe(true);
    expect(vault.secrets.has(id)).toBe(false);
  });

  it('keeps only the credential the sign-in put in force: one that replaced it while the binding was written is not kept by this call', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-first';
    const first = s.service.signedIn(ADA);
    // Another credential is put in force before the first call's binding returns.
    s.active().held = 'tok-second';
    expect(await first).toBe(true);
    expect(s.vault.secrets.has(id)).toBe(false);
    // The later sign-in's own call keeps its own credential.
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-second');
  });

  it('a pasted credential is kept only if it is still the one whoami was asked about', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    const active = s.active();
    active.held = 'tok-pasted';
    let answer: (a: typeof ADA) => void = () => undefined;
    active.whoami = () =>
      new Promise((resolve) => {
        answer = resolve;
      });
    const kept = s.service.keptCredential();
    active.held = 'tok-other';
    answer(ADA);
    expect(await kept).toBe(true);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('Retry never puts a sign-in the person chose not to keep', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'no-keyring' });
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    vault.classification = { kind: 'protected' };
    expect((await s.service.retry()).storage).toEqual({ kind: 'protected' });
    expect(vault.secrets.has(id)).toBe(false);
  });

  it('turned back on before the sign-in, it keeps; turned on after an unkept sign-in, it puts it then', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    expect((await s.service.setKeep(true)).keep).toBe(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');

    const t = await setup();
    const other = await addAndSwitch(t, ORIGIN_B);
    await t.service.setKeep(false);
    t.active().held = 'tok-grace';
    await t.service.signedIn(GRACE);
    await new Promise((r) => setTimeout(r, 10));
    expect(t.vault.secrets.has(other)).toBe(false);
    await t.service.setKeep(true);
    expect(t.vault.secrets.get(other)).toBe('tok-grace');
  });

  it('turned off after the sign-in was kept (a racing click), the entry comes out and nothing is copied to memory', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    await s.service.setKeep(false);
    expect(s.vault.secrets.has(id)).toBe(false);
    // The window keeps its own sign-in; the profile starts signed out next time.
    expect(s.active().token()).toBe('tok-ada');
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
  });

  it('turned off in an operator’s window, the operator’s credential is not copied anywhere and does not outlive the window (ADR-012)', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn({ id: 1, name: 'op', lasting: false, guest: false });
    await s.service.setKeep(false);
    await s.service.setKeep(true);
    expect(s.vault.secrets.size).toBe(0);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBeNull();
  });

  it('turned off while a session-only sign-in is held, Retry never puts it later', async () => {
    const vault = fakeVault({ kind: 'sessionOnly', reason: 'no-keyring' });
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.setKeep(false);
    vault.classification = { kind: 'protected' };
    await s.service.retry();
    expect(vault.secrets.has(id)).toBe(false);
  });

  it.each([
    ['no keyring unlocked', { kind: 'sessionOnly', reason: 'no-keyring' }, { kind: 'session-only', reason: 'no-keyring' }, 'no-keyring'],
    ['a keyring that protects nothing', { kind: 'sessionOnly', reason: 'insecure-backend' }, { kind: 'session-only', reason: 'insecure-backend' }, 'insecure-backend'],
    ['a keyring that does not answer', { kind: 'temporarilyUnavailable' }, { kind: 'unavailable' }, 'temporarilyUnavailable'],
  ] as const)('%s: nothing is written even with the choice on, the view and the log say why', async (_name, classification, storage, why) => {
    const vault = fakeVault(classification);
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(vault.secrets.has(id)).toBe(false);
    expect(s.service.view().storage).toEqual(storage);
    expect(s.log).toContain(`log: conch-desktop: a sign-in is kept until the app closes (${why})`);
    expect((await restart(s)).active().spec.token).toBeNull();
  });

  it('an ordinary operator sign-in is never put, whatever the choice, and a restart asks again (ADR-012)', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn({ id: 1, name: 'op', lasting: false, guest: false })).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.vault.secrets.size).toBe(0);
    expect(s.service.view().notice).toBe('operator-window-only');
    expect(s.log).toContain('log: conch-desktop: an operator sign-in is kept for this window only');
    const again = await restart(s);
    expect(again.active().spec.token).toBeNull();
    expect(again.log).toContain('log: conch-desktop: no saved sign-in for this server');
  });

  it('seals an explicitly requested kept operator and verifies it with whoami on relaunch', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.operatorKeepAvailable()).toBe(true);
    expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    expect(s.service.view().notice).toBeNull();

    const again = await restart(s, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR }) });
    expect(again.verified).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(again.active().spec.token).toBe('tok-op');
    expect(again.service.view().notice).toBeNull();
  });

  it('signs out a restored kept operator, revokes the live sign-in and removes its vault entry', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toBe(true);
    const again = await restart(s, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR }) });
    const active = again.active();
    expect(active.token()).toBe('tok-op');
    expect(await again.service.signOut()).toBe('ended');
    expect(active.signedOut).toBe(true);
    expect(again.active().token()).toBeNull();
    expect(await s.vault.get(id)).toEqual({ kind: 'absent' });
  });

  it('reauthenticates with the restored kept operator credential without resealing it', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested');
    const again = await restart(s, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR }) });
    const until = '2099-10-23T12:00:00Z';
    const api = restoredApi(again.active(), (input, init) => {
      expect(input).toBe(`${ORIGIN_A}/v1/reauth`);
      expect(init?.method).toBe('POST');
      expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer tok-op');
      expect(init?.body).toBe(JSON.stringify({ password: 'operator-password', code: '123456' }));
      return Promise.resolve(Response.json({ until }));
    });
    const calls = [...s.vault.calls];
    expect(await api.replaceCredential('reauth', { password: 'operator-password', code: '123456' }))
      .toEqual({ ok: true, who: null, answer: { until } });
    expect(s.vault.calls).toEqual(calls);
    expect(s.vault.secrets.get(id)).toBe('tok-op');
  });

  it.each([
    ['self', KEPT_OPERATOR.id, 200, { revoked: 2 }, false],
    ['self with an unreadable count', KEPT_OPERATOR.id, 200, undefined, false],
    ['another account', ADA.id, 200, { revoked: 2 }, true],
    ['a server refusal', KEPT_OPERATOR.id, 409, { code: 'last_operator', message: 'refused' }, true],
  ] as const)('handles revoke-all for %s without waiting for a relaunch', async (_name, principal, status, body, sealed) => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested');
    const again = await restart(s, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR }) });
    const api = restoredApi(again.active(), (input, init) => {
      expect(input).toBe(`${ORIGIN_A}/v1/principals/${String(principal)}/credentials/revoke-all`);
      expect(new Headers(init?.headers).get('Authorization')).toBe('Bearer tok-op');
      return Promise.resolve(Response.json(body ?? {}, { status }));
    });
    expect(await api.request({ operation: 'revokeAll', params: { principal } })).toEqual({
      kind: 'reply', status, ...(body === undefined ? {} : { body }),
    });
    expect(s.vault.secrets.has(id)).toBe(sealed);
  });

  it.each([
    ['no opt-in', { ...KEPT_OPERATOR, operator: 'totp' }, undefined, 'operator-window-only'],
    ['no authenticator', { ...KEPT_OPERATOR, operator: 'password' }, 'password', 'operator-keep-needs-totp'],
    ['server policy off', { ...KEPT_OPERATOR, operator: 'totp' }, 'requested', 'operator-keep-disabled'],
    ['protection unavailable at submission', { ...KEPT_OPERATOR, operator: 'totp' }, 'unavailable', 'operator-keep-unavailable'],
  ] as const)('keeps the operator window-only with %s', async (_name, account, choice, notice) => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(account, undefined, choice)).toBe(true);
    expect(s.service.view().notice).toBe(notice);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    await s.service.retry();
    expect(s.vault.secrets.size).toBe(0);
    expect(s.active().token()).toBe('tok-op');
  });

  it('revokes the kept operator when protection is lost before sealing', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(await s.service.operatorKeepAvailable()).toBe(true);
    s.vault.classification = { kind: 'temporarilyUnavailable' };
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toEqual({ keepFailure: 'ended' });
    expect(s.active().signedOut).toBe(true);
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().notice).toBeNull();
    expect(await s.service.operatorKeepAvailable()).toBe(false);
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('revokes a kept operator after a seal times out and removes a late write', async () => {
    const vault = fakeVault();
    let finishPut = (): void => undefined;
    vault.putGate = new Promise<void>((resolve) => { finishPut = resolve; });
    const s = await setup({ vault, vaultBoundMs: 10 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toEqual({ keepFailure: 'ended' });
    expect(s.active().signedOut).toBe(true);
    finishPut();
    // The delete follows the write's own answer (issue #3096).
    await new Promise((resolve) => setTimeout(resolve, 10));
    expect(await vault.get(id)).toEqual({ kind: 'absent' });
  });

  it('revokes the failed operator seal after switching to another profile', async () => {
    const vault = fakeVault();
    let failPut = (): void => undefined;
    vault.putGate = new Promise<void>((_resolve, reject) => {
      failPut = () => { reject(new Error('seal failed')); };
    });
    const put = vault.put.bind(vault);
    let started = (): void => undefined;
    const putting = new Promise<void>((resolve) => { started = resolve; });
    vault.put = (id, secret) => {
      started();
      return put(id, secret);
    };
    const s = await setup({ vault });
    const id = await addAndSwitch(s, ORIGIN_A);
    const other = await s.service.add(ORIGIN_B);
    if (!other.ok) throw new Error('add failed');
    s.active().held = 'tok-op';
    const signingIn = s.service.signedIn(KEPT_OPERATOR, undefined, 'requested');
    await putting;
    expect(await s.service.switchTo(other.id)).toBe(true);
    failPut();
    expect(await signingIn).toEqual({ keepFailure: 'ended' });
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(s.active().signedOut).toBe(false);
    expect(await vault.get(id)).toEqual({ kind: 'absent' });
  });

  it.each<[string, StoredCheck]>([
    ['invalid', { kind: 'rejected' }],
    ['no longer kept', { kind: 'account', account: { ...KEPT_OPERATOR, operator: 'totp' } }],
  ])('deletes a saved operator sign-in whoami says is %s', async (_name, answer) => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested');
    const again = await restart(s, { verify: () => answer });
    expect(again.verified).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(again.revoked).toEqual(answer.kind === 'account' ? [[ORIGIN_A, 'tok-op']] : []);
    expect(again.active().spec.token).toBeNull();
    expect(again.service.view().notice).toBe('sign-in-ended');
    await s.vault.get(id);
    expect(s.vault.secrets.has(id)).toBe(false);
  });

  it('revokes the sealed member credential when the account is promoted to operator', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    const again = await restart(s, { verify: () => ({ kind: 'account', account: { ...ADA, lasting: false, operator: 'totp' } }) });
    expect(again.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(again.active().token()).toBeNull();
    expect(await s.vault.get(id)).toEqual({ kind: 'absent' });
  });

  it('leaves an operator credential sealed if whoami cannot be reached', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested');
    const again = await restart(s, { verify: () => ({ kind: 'unreachable' }) });
    expect(again.active().spec.token).toBeNull();
    expect(again.service.view().notice).toBe('server-unreachable');
    expect(again.vault.secrets.get(id)).toBe('tok-op');
  });

  it('a keep the keyring did not take in time says so, and the sign-in lasts this run', async () => {
    const vault = fakeVault();
    vault.putGate = new Promise(() => undefined);
    const s = await setup({ vault, vaultBoundMs: 20 });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.service.view().notice).toBe('not-kept');
    expect(vault.secrets.has(id)).toBe(false);
    expect(s.log).toContain('log: conch-desktop: a sign-in is kept until the app closes (failed)');
  });

  it('a saved sign-in the server ended (revoked, expired, signed out elsewhere) opens the sign-in with a plain notice, and is deleted', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const again = await restart(s, { verify: () => ({ kind: 'rejected' }) });
    expect(again.active().spec.token).toBeNull();
    expect(again.service.view().notice).toBe('sign-in-ended');
    await new Promise((r) => setTimeout(r, 10));
    expect(again.vault.secrets.has(id)).toBe(false);
    expect(again.log).toContain('log: conch-desktop: the server ended a saved sign-in; it was deleted');
    // And the next start does not find it either.
    expect((await restart(again)).active().spec.token).toBeNull();
  });

  it('sign-out deletes the kept sign-in, and a restart asks again', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.signOut();
    await new Promise((r) => setTimeout(r, 10));
    expect(s.vault.secrets.has(id)).toBe(false);
    const again = await restart(s);
    expect(again.active().spec.token).toBeNull();
    expect(again.log).toContain('log: conch-desktop: no saved sign-in for this server');
  });
});

// Issue #3128 (ADR-012 amendment "Operators sign in like members"): where
// /healthz says operators_as_members, an operator's sign-in is kept, restored
// and ended exactly as a member's is. Where it does not (a server that
// requires an operator's authenticator, or one older than the field), today's
// operator rules stand. A kept operator sign-in made under those rules still
// restores after an upgrade, until it expires.
// Issue #3820: on Windows the key that opens a saved sign-in reaches the disk
// some seconds after the app's first start, and a crash before that loses it.
describe('a sign-in saved before its key is on the disk', () => {
  const KEPT = 'log: conch-desktop: a sign-in was kept in the keyring';
  const SAVED = 'log: conch-desktop: a sign-in was saved; the key that opens it is not on the disk yet';

  // The key as the service sees it; end() ends the wait for it.
  function lateKey() {
    let finish: (onDisk: boolean) => void = () => undefined;
    const key = {
      onDisk: false,
      check: () => Promise.resolve(key.onDisk),
      wait: () => new Promise<boolean>((resolve) => { finish = resolve; }),
      opened: () => { key.onDisk = true; },
      end: async (onDisk: boolean) => {
        key.onDisk = onDisk;
        finish(onDisk);
        await Promise.resolve();
      },
    };
    return key;
  }

  async function signedInEarly(options: Parameters<typeof setup>[0] = {}) {
    const keyState = lateKey();
    const onProfilesChange = vi.fn();
    const s = await setup({ keyState, onProfilesChange, ...options });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    // The sign-in ends while the key is still not there: nobody waits for it.
    expect(await s.service.signedIn(ADA)).toBe(true);
    const word = (): string | undefined => s.service.view().profiles.find((p) => p.id === id)?.signIn;
    return { s, id, keyState, onProfilesChange, word };
  }

  it('is not called kept until the key is there, and the page is told then', async () => {
    const { s, id, keyState, onProfilesChange, word } = await signedInEarly();
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    expect(word()).toBe('saving');
    expect((await s.service.checkedView()).profiles[0]?.signIn).toBe('saving');
    expect(s.service.view().notice).toBeNull();
    expect(s.log).toContain(SAVED);
    expect(s.log).not.toContain(KEPT);
    expect(onProfilesChange).not.toHaveBeenCalled();
    await keyState.end(true);
    expect(word()).toBe('kept');
    expect(onProfilesChange).toHaveBeenCalledOnce();
    expect(s.log).toContain(KEPT);
    expect(s.service.view().notice).toBeNull();
    expect(s.log.join('\n')).not.toContain('tok-ada');
  });

  it('a key that does not come is told, and one that comes later takes it back', async () => {
    const { s, keyState, onProfilesChange, word } = await signedInEarly();
    await keyState.end(false);
    expect(word()).toBe('this-run');
    expect(s.service.view().notice).toBe('not-kept');
    expect(s.log).not.toContain(KEPT);
    expect(onProfilesChange).toHaveBeenCalledOnce();
    expect((await s.service.checkedView()).profiles[0]?.signIn).toBe('this-run');
    keyState.onDisk = true;
    const view = await s.service.checkedView();
    expect(view.profiles[0]?.signIn).toBe('kept');
    expect(view.notice).toBeNull();
    expect(s.log).toContain(KEPT);
  });

  it('a sign-out before the key came is not called kept, nor a failure', async () => {
    const { s, keyState, word } = await signedInEarly();
    await s.service.signOut();
    await keyState.end(false);
    expect(word()).toBe('signed-out');
    expect(s.service.view().notice).toBeNull();
    keyState.onDisk = true;
    expect((await s.service.checkedView()).profiles[0]?.signIn).toBe('signed-out');
    expect(s.log).not.toContain(KEPT);
  });

  it('a late key does not hide that an earlier sign-in may still be active', async () => {
    const { s, keyState, word } = await signedInEarly({ revoke: () => Promise.resolve('unsent') });
    // A second sign-in replaces the saved one, whose server is not told.
    s.active().held = 'tok-two';
    await s.service.signedIn(ADA);
    await vi.waitFor(() => { expect(s.service.view().notice).toBe('revocation-unsent'); });
    // The next sign-in clears the notice shown, but the word is still owed.
    await s.service.signedIn(ADA);
    expect(s.service.view().notice).toBe('revocation-unsent');
    await keyState.end(false);
    expect(word()).toBe('this-run');
    expect(s.service.view().notice).toBe('revocation-unsent');
  });

  it('a sign-out whose entry could not be deleted is not called kept, nor a failure', async () => {
    const { s, id, keyState, word } = await signedInEarly();
    s.vault.removeFails = true;
    await s.service.signOut();
    // The entry is still there, and the check finds it.
    expect((await s.service.checkedView()).profiles[0]?.signIn).toBe('signed-out');
    expect(s.vault.secrets.has(id)).toBe(true);
    const notice = s.service.view().notice;
    expect(notice).not.toBe('not-kept');
    await keyState.end(false);
    expect(s.service.view().notice).toBe(notice);
    keyState.onDisk = true;
    await s.service.checkedView();
    expect(word()).toBe('signed-out');
    expect(s.log).not.toContain(KEPT);
  });

  it('a file that does not answer after a late key holds no check up', async () => {
    const { s, keyState } = await signedInEarly({ vaultBoundMs: 20 });
    await keyState.end(false);
    keyState.check = () => new Promise<boolean>(() => undefined);
    const answered = await Promise.race([s.service.checkedView(), new Promise<null>((resolve) => { setTimeout(resolve, 1_000, null); })]);
    expect(answered?.profiles[0]?.signIn).toBe('this-run');
  });

  it('an entry of an earlier run that opens proves the key; one this run wrote does not', async () => {
    const { s, id, keyState } = await signedInEarly();
    await s.service.switchTo(null);
    await s.service.switchTo(id);
    expect(s.active().spec.token).toBe('tok-ada');
    expect(keyState.onDisk).toBe(false);
    const again = lateKey();
    const later = await setup({ keyState: again, vault: s.vault, files: s.files.text ?? undefined });
    expect(later.active().spec.token).toBe('tok-ada');
    expect(again.onDisk).toBe(true);
  });

  it('with the key on the disk already, a sign-in is kept at once', async () => {
    const keyState = lateKey();
    keyState.onDisk = true;
    const s = await setup({ keyState });
    await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.service.view().profiles[0]?.signIn).toBe('kept');
    expect(s.log).toContain(KEPT);
    expect(s.log).not.toContain(SAVED);
  });
});

describe('operators sign in like members where the server says so (issue #3128)', () => {
  const asMembers = (): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: 'v1.0.0', operatorsAsMembers: true });
  const required = (): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: 'v1.0.0' });
  // An operator's own sign-in on such a server: a member's sign-in's shape
  // (switch.ts memberShaped). ipc.ts strips the shape from every other step.
  const operator = (kind: 'password' | 'totp'): Account => ({ id: 1, name: 'op', lasting: false, guest: false, operator: kind, memberShaped: true });
  // The same account without that shape: a script's credential, a pasted
  // one's or one from a step that is not the operator's own sign-in.
  const unshaped = (kind: 'password' | 'totp'): Account => ({ id: 1, name: 'op', lasting: false, guest: false, operator: kind });
  async function restart(s: Awaited<ReturnType<typeof setup>>, health: () => Promise<HealthResult>, account: Account) {
    return setup({ vault: s.vault, files: s.files.text ?? undefined, health, verify: () => ({ kind: 'account', account }) });
  }

  it.each(['password', 'totp'] as const)('an operator (%s) is kept as a member is, restored after a restart, with no operator notice or window-only rule', async (kind) => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    const view = s.service.view();
    expect(view.operatorsAsMembers).toBe(true);
    // The member choice, on by default with protected storage, is theirs.
    expect(view.keep).toBe(true);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator(kind), undefined, 'password')).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    expect(s.service.view().notice).toBeNull();
    expect(s.service.windowOnlyOperator()).toBe(false);
    expect(s.store.get(id)?.signInKind).toBe('member');
    expect(s.log).toContain('log: conch-desktop: a sign-in was kept in the keyring');
    expect(s.log).not.toContain('log: conch-desktop: an operator sign-in is kept for this window only');

    const again = await restart(s, asMembers, operator(kind));
    expect(again.verified).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(again.active().spec.token).toBe('tok-op');
    expect(again.revoked).toEqual([]);
    expect(again.service.view().notice).toBeNull();
    expect(again.log).toContain('log: conch-desktop: a saved sign-in was restored');
    // A switch away needs no confirmation: nothing ends with the window.
    const other = await again.service.add(ORIGIN_B);
    if (!other.ok) throw new Error('add failed');
    expect(await again.service.switchTo(other.id)).toBe(true);
    expect(again.revoked).toEqual([]);
  });

  it('an operator who turns the choice off is kept as a member who did: this run only, nothing written', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator('password'), undefined, 'password')).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.active().token()).toBe('tok-op');
    expect(s.service.windowOnlyOperator()).toBe(false);
    expect(s.log).toContain('log: conch-desktop: a sign-in is kept until the app closes, as chosen');
  });

  it('a keep request from the code step changes nothing there: no operator seal, the member path keeps it', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator('totp'), undefined, 'requested')).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    expect(s.service.view().notice).toBeNull();
    expect(s.store.get(id)?.signInKind).toBe('member');
  });

  it.each([
    ['a server that requires an authenticator', required],
    ['a server that says operators_as_members false', (): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: 'v1.0.0', operatorsAsMembers: false })],
  ] as const)('on %s, today\'s rules: an ordinary operator sign-in stays in its window', async (_name, health) => {
    const s = await setup({ health });
    const id = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().operatorsAsMembers).toBe(false);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator('totp'), undefined, 'password')).toBe(true);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.service.view().notice).toBe('operator-window-only');
    expect(s.service.windowOnlyOperator()).toBe(true);
    expect(s.store.get(id)?.signInKind).toBe('operator');
  });

  it('a server that now requires an authenticator gets today\'s restore: an operator sign-in kept as a member\'s is revoked and deleted', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(operator('password'), undefined, 'password');
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    const again = await restart(s, required, operator('password'));
    expect(again.active().token()).toBeNull();
    expect(again.revoked).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(await s.vault.get(id)).toEqual({ kind: 'absent' });
  });

  it('after an upgrade, a kept operator sign-in made under the old rules still restores on a server where operators sign in as members', async () => {
    const s = await setup({ health: required });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-kept';
    expect(await s.service.operatorKeepAvailable()).toBe(true);
    expect(await s.service.signedIn(KEPT_OPERATOR, undefined, 'requested')).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-kept');
    const again = await restart(s, asMembers, KEPT_OPERATOR);
    expect(again.service.view().operatorsAsMembers).toBe(true);
    expect(again.active().spec.token).toBe('tok-kept');
    expect(again.revoked).toEqual([]);
    expect(again.service.view().notice).toBeNull();
  });

  // Issue #3161's rule, for main: both answers, or nothing reaches the
  // keyring. The server's word without the shape is a script's credential;
  // the shape without the server's word is a server that did not say.
  it.each(['password', 'totp'] as const)('an operator (%s) credential without a member sign-in shape stays in its window where operators sign in as members', async (kind) => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(unshaped(kind), undefined, 'password')).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    // Today's operator notice: window-only, or (no authenticator) that a kept
    // sign-in needs one.
    expect(s.service.view().notice).toBe(kind === 'totp' ? 'operator-window-only' : 'operator-keep-needs-totp');
    expect(s.service.windowOnlyOperator()).toBe(true);
    expect(s.store.get(id)?.signInKind).toBe('operator');
  });

  it('a pasted operator credential never counts, member-shaped on a server where operators sign in as members', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-pasted';
    expect(await s.service.signedIn(operator('password'), 'tok-pasted')).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.store.get(id)?.signInKind).toBe('operator');
  });

  // Security review of #3128: main asks /healthz again before it binds an
  // operator's own sign-in, and a pasted credential may be put in force in
  // that wait. The answer is about the sign-in's own credential (minted,
  // read before the wait), so nothing of it lands on the pasted one.
  it('a pasted credential put in force while /healthz is asked again is not kept with the sign-in\'s answer', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    const minted = s.active().token();
    const madeIn = s.service.active;
    expect(await s.service.operatorsAsMembersNow()).toBe(true);
    // The pasted credential replaces the sign-in during the wait.
    s.active().held = 'tok-pasted';
    expect(await s.service.signedIn(operator('password'), undefined, 'password', madeIn, minted)).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.vault.secrets.has(id)).toBe(false);
    expect(s.store.get(id)?.signInKind).not.toBe('member');
    expect(s.service.windowOnlyOperator()).toBe(false);
  });

  it('the sign-in\'s own credential, still in force after the wait, is kept as before', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator('password'), undefined, 'password', s.service.active, 'tok-op')).toBe(true);
    expect(s.vault.secrets.get(id)).toBe('tok-op');
  });

  it('a member-shaped operator sign-in where the server did not say so is not kept', async () => {
    const s = await setup({ health: required });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    expect(await s.service.signedIn(operator('password'), undefined, 'password')).toBe(true);
    expect(s.vault.calls).not.toContain(`put ${id}`);
    expect(s.service.windowOnlyOperator()).toBe(true);
  });

  it('restore asks again: a stored operator credential that has lost the member shape is revoked and deleted', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(operator('password'), undefined, 'password');
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    const again = await restart(s, asMembers, unshaped('password'));
    expect(again.active().token()).toBeNull();
    expect(again.revoked).toEqual([[ORIGIN_A, 'tok-op']]);
    expect(await s.vault.get(id)).toEqual({ kind: 'absent' });
  });

  it('restore with /healthz unreachable uses nothing and deletes nothing', async () => {
    const s = await setup({ health: asMembers });
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-op';
    await s.service.signedIn(operator('password'), undefined, 'password');
    expect(s.vault.secrets.get(id)).toBe('tok-op');
    const again = await restart(s, () => Promise.resolve({ kind: 'unreachable' }), operator('password'));
    expect(again.active().token()).toBeNull();
    expect(again.verified).toEqual([]);
  });

  it.each([
    ['says operators_as_members', asMembers, true],
    ['does not say it', required, false],
    ['cannot be reached', (): Promise<HealthResult> => Promise.resolve({ kind: 'unreachable' }), false],
    ['fails', (): Promise<HealthResult> => Promise.reject(new Error('down')), false],
  ] as const)('operatorsAsMembersNow asks /healthz afresh: a server that %s answers %s', async (_name, health, want) => {
    let now: () => Promise<HealthResult> = asMembers;
    const s = await setup({ health: () => now() });
    await addAndSwitch(s, ORIGIN_A);
    now = health;
    expect(await s.service.operatorsAsMembersNow()).toBe(want);
  });

  it('operatorsAsMembersNow is no with no profile in force', async () => {
    const s = await setup({ health: asMembers });
    expect(await s.service.operatorsAsMembersNow()).toBe(false);
  });

  it('a server that did not answer /healthz is not taken to say anything: no sign-in, no member rule', async () => {
    const s = await setup({ health: () => Promise.resolve({ kind: 'unreachable' }) });
    await addAndSwitch(s, ORIGIN_A);
    expect(s.service.operatorsAsMembers()).toBe(false);
    expect(s.service.view().operatorsAsMembers).toBe(false);
  });
});

// Issue #2217: at start, whatever any server's health, every vault entry an
// older build sealed with Chromium's built-in key (v10) is ended: revoked at
// its server when the server answers, else deleted unopened with a notice.
describe('the start sweep of sign-ins an older build saved with the built-in key', () => {
  const A = 'a'.repeat(32);
  const B = 'b'.repeat(32);
  const ORPHAN = 'c'.repeat(32);
  const LEGACY = 'tok-legacy-SECRET-canary-2217';
  const answered = (): Promise<HealthResult> => Promise.resolve({ kind: 'answered', version: 'v1.0.0' });
  const unreachable = (): Promise<HealthResult> => Promise.resolve({ kind: 'unreachable' });

  // profiles.json with A on ORIGIN_A and B on ORIGIN_B, both bound to ada.
  function profilesJson(active: string | null): string {
    return JSON.stringify({
      version: 1,
      profiles: [
        { id: A, label: 'a.example', origin: ORIGIN_A, principal: { id: 7, name: 'ada' } },
        { id: B, label: 'b.example', origin: ORIGIN_B, principal: { id: 7, name: 'ada' } },
      ],
      active,
    });
  }

  function legacyVault(entries: Record<string, string>): FakeVault {
    const vault = fakeVault();
    for (const [id, secret] of Object.entries(entries)) vault.legacy.set(id, secret);
    return vault;
  }

  const sweepLines = (log: readonly string[]): string[] => log.filter((l) => l.includes('older build (v10)'));
  const LINE = /^log: conch-desktop: a sign-in saved by an older build \(v10\): (ended|ended-not-deleted|deleted-unreachable|deleted-unconfirmed|deleted-unopened|deleted-no-profile|not-deleted|replaced|late|not-listed|skipped)$/;

  it('when the server answers: the entry is opened only to be revoked as sign-out does, then deleted, and it is never a sign-in', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const s = await setup({ vault, files: profilesJson(A) });
    expect(s.revoked).toEqual([[ORIGIN_A, LEGACY]]);
    expect(vault.legacy.has(A)).toBe(false);
    expect(vault.calls).toContain(`decrypt ${A}`);
    // Not handed to the window, not checked as a sign-in, not read as one.
    expect(s.active().spec.token).toBeNull();
    expect(s.verified).toEqual([]);
    expect(vault.calls).not.toContain(`get ${A}`);
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): ended']);
    // Ended at the server: nothing to tell the person beyond signing in.
    expect(s.service.view().notice).toBeNull();
  });

  it('when the server does not answer: deleted without being opened, and the profile says it could not be ended at the server', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const s = await setup({ vault, files: profilesJson(A), health: unreachable });
    expect(vault.calls).not.toContain(`decrypt ${A}`);
    expect(s.revoked).toEqual([]);
    expect(vault.legacy.has(A)).toBe(false);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): deleted-unreachable']);
  });

  it('a /healthz that never answers is the same, within the health bound', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const s = await setup({ vault, files: profilesJson(A), health: () => new Promise<HealthResult>(() => undefined), healthBoundMs: 20 });
    expect(vault.calls).not.toContain(`decrypt ${A}`);
    expect(s.revoked).toEqual([]);
    expect(vault.legacy.has(A)).toBe(false);
    expect(s.service.view().notice).toBe('legacy-not-ended');
  });

  it('runs for every profile, active or not, and the notice is that profile’s', async () => {
    const vault = legacyVault({ [A]: 'tok-a', [B]: 'tok-b' });
    const s = await setup({ vault, files: profilesJson(A), health: (origin) => (origin === ORIGIN_A ? answered() : unreachable()) });
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-a']]);
    expect(vault.calls).not.toContain(`decrypt ${B}`);
    expect(vault.legacy.size).toBe(0);
    // A was ended at its server: no notice there.
    expect(s.service.view().notice).toBeNull();
    expect(await s.service.switchTo(B)).toBe(true);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(await s.service.switchTo(A)).toBe(true);
    expect(s.service.view().notice).toBeNull();
    expect(sweepLines(s.log).sort()).toEqual([
      'log: conch-desktop: a sign-in saved by an older build (v10): deleted-unreachable',
      'log: conch-desktop: a sign-in saved by an older build (v10): ended',
    ]);
  });

  it('runs whatever the active server’s compatibility verdict, and with no profile active', async () => {
    // The release is not on the list: no automatic sign-in, but the sweep runs.
    const vault = legacyVault({ [A]: LEGACY, [B]: 'tok-b' });
    const s = await setup({ vault, files: profilesJson(null), servers: ['v9.9.9'] });
    expect(s.revoked.sort()).toEqual([[ORIGIN_A, LEGACY], [ORIGIN_B, 'tok-b']]);
    expect(vault.legacy.size).toBe(0);
  });

  it('a revocation the server does not confirm, or an entry that cannot be opened, is deleted with the notice', async () => {
    const vault = legacyVault({ [A]: LEGACY, [B]: 'tok-b' });
    vault.unopenable.add(B);
    const s = await setup({ vault, files: profilesJson(A), revoke: () => Promise.resolve('unconfirmed') });
    expect(s.revoked).toEqual([[ORIGIN_A, LEGACY]]);
    expect(vault.legacy.size).toBe(0);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    await s.service.switchTo(B);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log).sort()).toEqual([
      'log: conch-desktop: a sign-in saved by an older build (v10): deleted-unconfirmed',
      'log: conch-desktop: a sign-in saved by an older build (v10): deleted-unopened',
    ]);
  });

  it('a revocation that never answers is bounded, and counts as unconfirmed', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const s = await setup({ vault, files: profilesJson(A), revoke: () => new Promise(() => undefined), revokeBoundMs: 20 });
    expect(vault.legacy.has(A)).toBe(false);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): deleted-unconfirmed']);
  });

  it('an entry no saved server owns is deleted unopened, and no server is asked', async () => {
    const vault = legacyVault({ [ORPHAN]: LEGACY });
    const s = await setup({ vault, files: profilesJson(null) });
    expect(vault.legacy.size).toBe(0);
    expect(vault.calls).not.toContain(`decrypt ${ORPHAN}`);
    expect(s.asked).toEqual([]);
    expect(s.revoked).toEqual([]);
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): deleted-no-profile']);
  });

  it('keyring-sealed (v11) entries are never touched by the sweep, and restore as before', async () => {
    const vault = legacyVault({ [B]: 'tok-b' });
    vault.secrets.set(A, 'tok-a-v11');
    const s = await setup({ vault, files: profilesJson(A) });
    expect(vault.calls).not.toContain(`end-legacy ${A}`);
    expect(vault.secrets.get(A)).toBe('tok-a-v11');
    expect(s.revoked).toEqual([[ORIGIN_B, 'tok-b']]);
    // A starts signed in from its v11 entry, as before.
    expect(s.active().spec.token).toBe('tok-a-v11');
  });

  it('with nothing to sweep, it searches once and does nothing else', async () => {
    const s = await setup({ files: profilesJson(A) });
    expect(s.vault.calls.filter((c) => c === 'find-legacy')).toHaveLength(1);
    expect(s.vault.calls.filter((c) => c.startsWith('end-legacy'))).toEqual([]);
    expect(sweepLines(s.log)).toEqual([]);
    await s.service.switchTo(B);
    await s.service.switchTo(A);
    expect(s.vault.calls.filter((c) => c === 'find-legacy')).toHaveLength(1);
  });

  it('a vault that cannot be searched opens nothing; a read then deletes the entry unread, and the profile says it was not ended at the server', async () => {
    const failing = legacyVault({ [A]: LEGACY });
    failing.findFails = true;
    const s = await setup({ vault: failing, files: profilesJson(A) });
    expect(s.revoked).toEqual([]);
    expect(failing.calls).not.toContain(`decrypt ${A}`);
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): not-listed']);
    // A's activation read it: #2214's path deleted it unread (issue #2217's
    // review, N2: that is not ended at the server either).
    expect(failing.legacy.has(A)).toBe(false);
    expect(s.active().spec.token).toBeNull();
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(s.log).toContain('log: conch-desktop: a sign-in saved by an older build was deleted unread; sign in again');

    const vault = legacyVault({ [A]: LEGACY });
    const t = await setup({ vault, files: '{ nope' });
    expect(vault.calls).not.toContain('find-legacy');
    expect(vault.legacy.has(A)).toBe(true);
    expect(sweepLines(t.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): skipped']);
  });

  it.each([
    { result: { kind: 'exposed', removed: true }, line: 'a saved sign-in open to group or others: deleted-loose-mode' },
    { result: { kind: 'legacyRemoved' }, line: 'a sign-in saved by an older build was deleted unread; sign in again' },
  ] satisfies { result: GetResult; line: string }[])('records $result.kind for the right profile after its lookup was superseded', async ({ result, line }) => {
    const s = await setup({ files: profilesJson(A) });
    let startGet = (): void => undefined;
    const started = new Promise<void>((resolve) => {
      startGet = resolve;
    });
    let finishCleanup = (): void => undefined;
    const cleanup = new Promise<GetResult>((resolve) => {
      finishCleanup = () => {
        resolve(result);
      };
    });
    const get = s.vault.get.bind(s.vault);
    s.vault.get = (id) => {
      if (id !== B) return get(id);
      startGet();
      return cleanup;
    };

    const opening = s.service.switchTo(B);
    await started;
    const superseding = s.service.switchTo(A);
    finishCleanup();
    await Promise.all([opening, superseding]);
    s.vault.get = get;

    expect(s.service.view().notice).toBeNull();
    expect(s.log).toContain(`log: conch-desktop: ${line}`);
    await s.service.switchTo(B);
    expect(s.service.view().notice).toBe('legacy-not-ended');
  });

  // Issue #2217's review, N2: whenever an entry is not confirmed ended at the
  // server, the profile says so, whatever the delete did.
  it('an entry that was not ended and cannot be deleted says so, and the profile has the notice', async () => {
    for (const health of [unreachable, answered]) {
      const vault = legacyVault({ [A]: LEGACY });
      vault.legacyRemoveFails = true;
      const s = await setup({ vault, files: profilesJson(A), health, revoke: () => Promise.resolve('unconfirmed') });
      expect(s.service.view().notice).toBe('legacy-not-ended');
      expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): not-deleted']);
    }
  });

  it('an entry ended at the server but not deleted needs no notice, even when a read deletes it later', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    vault.legacyRemoveFails = true;
    const s = await setup({ vault, files: profilesJson(A) });
    expect(s.revoked).toEqual([[ORIGIN_A, LEGACY]]);
    expect(s.service.view().notice).toBeNull();
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): ended-not-deleted']);
    vault.legacyRemoveFails = false;
    expect(await s.service.switchTo(B)).toBe(true);
    expect(await s.service.switchTo(A)).toBe(true);
    expect(vault.legacy.has(A)).toBe(false);
    expect(s.service.view().notice).toBe('sign-in-again');
  });

  it('an end that does not finish within its bound puts the notice up', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const endLegacy = vault.endLegacy.bind(vault);
    // A turn that never comes back.
    vault.endLegacy = () => new Promise(() => undefined);
    const s = await setup({ vault, files: profilesJson(A), vaultBoundMs: 5, healthBoundMs: 5, revokeBoundMs: 5 });
    vault.endLegacy = endLegacy;
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): late']);
  });

  it('an entry replaced before its turn puts the notice up: the old sign-in was not ended', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const findLegacy = vault.findLegacy.bind(vault);
    vault.findLegacy = async () => {
      const ids = await findLegacy();
      // Something replaced it between the search and its turn.
      vault.legacy.delete(A);
      return ids;
    };
    const s = await setup({ vault, files: profilesJson(A) });
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): replaced']);
  });

  // Issue #2217's review, N3: the sweep opens an entry only for the health
  // document, not any 200.
  it('opens nothing for a server whose strict health read is not an answer, even if the lenient one is', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    const s = await setup({ vault, files: profilesJson(A), health: answered, sweepHealth: unreachable });
    expect(vault.calls).not.toContain(`decrypt ${A}`);
    expect(s.revoked).toEqual([]);
    expect(vault.legacy.has(A)).toBe(false);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): deleted-unreachable']);
  });

  it('logs no secret, and only fixed lines from its closed vocabulary', async () => {
    const vault = legacyVault({ [A]: LEGACY, [B]: `${LEGACY}-b`, [ORPHAN]: `${LEGACY}-c` });
    const s = await setup({ vault, files: profilesJson(A), health: (origin) => (origin === ORIGIN_A ? answered() : unreachable()) });
    const lines = sweepLines(s.log);
    expect(lines).toHaveLength(3);
    for (const line of lines) expect(line).toMatch(LINE);
    for (const line of s.log) {
      expect(line).not.toContain('SECRET-canary');
      expect(line).not.toContain(A);
    }
    expect(JSON.stringify(s.service.view())).not.toContain('SECRET-canary');
  });

  it('does not hold up start or the window: a server that is slow to answer is swept in the background', async () => {
    let answer = (): void => undefined;
    const slow = new Promise<HealthResult>((resolve) => {
      answer = () => {
        resolve({ kind: 'answered', version: 'v1.0.0' });
      };
    });
    const vault = legacyVault({ [B]: 'tok-b' });
    // The sweep's question to B is the first; B's own window later gets an
    // answer at once.
    let askedB = 0;
    const health = (origin: string): Promise<HealthResult> => (origin === ORIGIN_B && askedB++ === 0 ? slow : answered());
    const s = await setup({ vault, files: profilesJson(A), health, background: true });
    let swept = false;
    void s.service.swept.then(() => {
      swept = true;
    });
    // Start is over and A's window is open, while B's sweep waits.
    expect(s.factory.made).toHaveLength(1);
    expect(s.active().spec.profile?.id).toBe(A);
    await Promise.resolve();
    expect(swept).toBe(false);
    expect(vault.legacy.has(B)).toBe(true);
    // While it waits, B's old entry is not a sign-in.
    expect(await s.service.switchTo(B)).toBe(true);
    expect(s.active().spec.token).toBeNull();
    expect(vault.calls).not.toContain(`get ${B}`);
    answer();
    await s.service.swept;
    expect(s.revoked).toEqual([[ORIGIN_B, 'tok-b']]);
    expect(vault.legacy.has(B)).toBe(false);
  });

  it('a search of the vault that never answers holds the window back no longer than the vault bound', async () => {
    const vault = legacyVault({ [A]: LEGACY });
    vault.findHangs = true;
    const s = await setup({ vault, files: profilesJson(A), vaultBoundMs: 20 });
    expect(s.factory.made).toHaveLength(1);
    expect(sweepLines(s.log)).toEqual(['log: conch-desktop: a sign-in saved by an older build (v10): not-listed']);
  });

  it('the notice ends when the person signs out of that profile or removes it', async () => {
    const vault = legacyVault({ [A]: LEGACY, [B]: 'tok-b' });
    const s = await setup({ vault, files: profilesJson(A), health: unreachable });
    expect(s.service.view().notice).toBe('legacy-not-ended');
    await s.service.signOut();
    // signOut's own notice says what it did; then none is left of the sweep.
    await s.service.switchTo(B);
    await s.service.switchTo(A);
    expect(s.service.view().notice).toBeNull();
    await s.service.switchTo(B);
    expect(s.service.view().notice).toBe('legacy-not-ended');
    expect(await s.service.remove(B)).toBe(true);
    expect(s.service.view().notice).toBeNull();
  });
});

// Issue #3019: a sign-in kept nowhere ends with the app. Quit revokes it at
// its own profile's origin, bounded; a kept one is never revoked.
describe('quit ends a sign-in kept nowhere (issue #3019)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  const quitLines = (s: Setup): string[] => s.log.filter((line) => line.includes('ended at quit'));
  const OPERATOR = { id: 1, name: 'op', lasting: false, guest: false } satisfies Account;
  const hang = (): Promise<'ended' | 'unconfirmed' | 'unsent'> => new Promise(() => undefined);

  const inForce: readonly (readonly [string, Parameters<typeof setup>[0], (s: Setup) => Promise<void>])[] = [
    ['an operator’s sign-in for this window only', {}, async (s) => {
      s.active().held = 'tok-op';
      await s.service.signedIn(OPERATOR);
      expect(s.service.windowOnlyOperator()).toBe(true);
    }],
    ['a member’s sign-in the person chose not to keep', {}, async (s) => {
      await s.service.setKeep(false);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
    }],
    ['a member’s sign-in kept, then kept off', {}, async (s) => {
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      expect(s.vault.secrets.size).toBe(1);
      await s.service.setKeep(false);
      expect(s.vault.secrets.size).toBe(0);
    }],
    ['a member’s sign-in while the keyring is unavailable', { vault: fakeVault({ kind: 'temporarilyUnavailable' }) }, async (s) => {
      await s.service.setKeep(true);
      s.active().held = 'tok-ada';
      await s.service.signedIn(ADA);
      expect(s.service.view().notice).toBe('not-kept');
    }],
  ];

  it.each(inForce)('revokes %s, in force, after the sockets close and before the requests end', async (_name, options, signIn) => {
    const s = await setup(options);
    await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    await signIn(s);
    const before = s.log.length;
    await s.service.close();
    expect(window.signedOut).toBe(true);
    const order = s.log.slice(before).filter((line) => /^\d+:(sockets|sign-out|requests)$/.test(line));
    expect(order).toEqual(['1:sockets', '1:sign-out', '1:requests']);
    expect(quitLines(s)).toEqual(['log: conch-desktop: a sign-in not kept was ended at quit: ended']);
    // Ended by the window's own sign-out, not a second request.
    expect(s.revoked).toEqual([]);
    expect(s.vault.secrets.size).toBe(0);
  });

  it('revokes a sign-in held in memory for a profile not in force, at that profile’s own origin', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) });
    await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    await s.service.setKeep(true);
    s.active().held = 'tok-grace';
    await s.service.signedIn(GRACE);
    await s.service.close();
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(s.active().signedOut).toBe(true);
    expect(quitLines(s)).toHaveLength(2);
  });

  it('never revokes a kept sign-in written this run, in force or held for another profile', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-grace';
    await s.service.signedIn(GRACE);
    await s.service.close();
    expect(s.revoked).toEqual([]);
    expect(s.factory.made.some((a) => a.signedOut)).toBe(false);
    expect(quitLines(s)).toEqual([]);
    expect(s.vault.secrets.size).toBe(2);
  });

  it('never revokes a kept sign-in restored from the vault', async () => {
    const s = await setup();
    const id = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await s.service.close();
    const t = await setup({ vault: s.vault, files: s.files.text ?? undefined });
    expect(t.active().token()).toBe('tok-ada');
    await t.service.close();
    expect(t.revoked).toEqual([]);
    expect(t.active().signedOut).toBe(false);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
  });

  it('never revokes a sign-in whose write has not answered at quit: it may still be kept', async () => {
    const s = await setup();
    await addAndSwitch(s, ORIGIN_A);
    let release = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => {
      release = resolve;
    });
    s.active().held = 'tok-ada';
    const signing = s.service.signedIn(ADA);
    await vi.waitFor(() => {
      expect(s.vault.calls.some((call) => call.startsWith('put '))).toBe(true);
    });
    await s.service.close();
    expect(s.active().signedOut).toBe(false);
    expect(quitLines(s)).toEqual([]);
    release();
    await signing;
  });

  it('an unreachable server holds the quit one revoke bound at most, and the credential is never logged or written', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'temporarilyUnavailable' }), revoke: hang, revokeBoundMs: 50 });
    await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-op';
    await s.service.signedIn(OPERATOR);
    s.active().signOut = hang;
    const started = Date.now();
    await s.service.close();
    // One bound for both, not one each, and never an unbounded wait.
    expect(Date.now() - started).toBeLessThan(1_000);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(quitLines(s)).toEqual([
      'log: conch-desktop: a sign-in not kept was ended at quit: unconfirmed',
      'log: conch-desktop: a sign-in not kept was ended at quit: unconfirmed',
    ]);
    expect(s.log.join('\n')).not.toMatch(/tok-/);
    expect(s.vault.secrets.size).toBe(0);
    expect(s.files.text ?? '').not.toMatch(/tok-/);
  });

  it('a revocation that fails is reported unsent, and leaves nothing behind', async () => {
    const s = await setup({ revoke: () => Promise.reject(new Error('down')) });
    await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    await s.service.close();
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(quitLines(s)).toEqual(['log: conch-desktop: a sign-in not kept was ended at quit: unsent']);
    expect(s.log.join('\n')).not.toMatch(/tok-/);
    expect(s.vault.secrets.size).toBe(0);
    expect(s.files.text ?? '').not.toMatch(/tok-/);
  });

  // PR #3046's security review: a Retry in flight at quit must not keep a
  // credential quit revoked. Nothing ends both kept and revoked.
  const tick = (ms = 10): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));
  // Every credential the vault holds that quit also revoked: by revokeStored,
  // or by the sign-out of a window that held it (windows maps each window to
  // the credential it held before quit).
  const keptAndRevoked = (s: Setup, windows: ReadonlyMap<FakeActivation, string>): string[] =>
    [...s.vault.secrets.values()].filter((t) => s.revoked.some(([, r]) => r === t) || [...windows].some(([w, held]) => w.signedOut && held === t));
  // Two member sign-ins made while storage could not keep them: both held.
  const twoHeld = async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) });
    const one = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-1';
    await s.service.signedIn(ADA);
    const two = await addAndSwitch(s, ORIGIN_B);
    await s.service.setKeep(true);
    s.active().held = 'tok-2';
    await s.service.signedIn(GRACE);
    return { s, one, two };
  };

  it('a Retry waiting on the keyring at quit writes nothing: the held sign-in is revoked, not kept', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'temporarilyUnavailable' }) });
    await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    const window = s.active();
    window.held = 'tok-ada';
    await s.service.signedIn(ADA);
    expect(s.service.view().notice).toBe('not-kept');
    let answer = (): void => undefined;
    const asked = new Promise<void>((resolve) => {
      answer = resolve;
    });
    s.vault.classification = { kind: 'protected' };
    const classify = s.vault.classify.bind(s.vault);
    s.vault.classify = () => asked.then(() => classify());
    let release = (): void => undefined;
    s.hooks.helper('slow', () => new Promise<void>((resolve) => {
      release = resolve;
    }));
    const retrying = s.service.retry();
    await tick();
    const closing = s.service.close();
    await tick();
    answer();
    await tick();
    release();
    await Promise.all([retrying, closing]);
    expect(window.signedOut).toBe(true);
    expect(s.vault.secrets.size).toBe(0);
    expect(keptAndRevoked(s, new Map([[window, 'tok-ada']]))).toEqual([]);
  });

  it('a Retry with a write pending at quit keeps that one and writes no other: the inactive one is revoked', async () => {
    const { s, one, two } = await twoHeld();
    expect(await s.service.switchTo(one)).toBe(true);
    const window = s.active();
    expect(window.token()).toBe('tok-1');
    s.vault.classification = { kind: 'protected' };
    let openPut = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => {
      openPut = resolve;
    });
    let release = (): void => undefined;
    s.hooks.media('slow', () => new Promise<void>((resolve) => {
      release = resolve;
    }));
    const before = s.vault.calls.length;
    const retrying = s.service.retry();
    await tick();
    expect(s.vault.calls.slice(before).filter((call) => call.startsWith('put '))).toEqual([`put ${one}`]);
    const closing = s.service.close();
    await tick();
    openPut();
    s.vault.putGate = null;
    await tick();
    release();
    await Promise.all([retrying, closing]);
    expect(s.vault.secrets.get(one)).toBe('tok-1');
    expect(s.vault.secrets.has(two)).toBe(false);
    expect(window.signedOut).toBe(false);
    expect(s.revoked).toEqual([[ORIGIN_B, 'tok-2']]);
    expect(keptAndRevoked(s, new Map([[window, 'tok-1']]))).toEqual([]);
  });

  it('a Retry with a write pending at quit keeps that one and writes no other: the active one is revoked', async () => {
    const { s, one, two } = await twoHeld();
    const window = s.active();
    expect(window.token()).toBe('tok-2');
    s.vault.classification = { kind: 'protected' };
    let openPut = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => {
      openPut = resolve;
    });
    let release = (): void => undefined;
    s.hooks.helper('slow', () => new Promise<void>((resolve) => {
      release = resolve;
    }));
    const before = s.vault.calls.length;
    const retrying = s.service.retry();
    await tick();
    expect(s.vault.calls.slice(before).filter((call) => call.startsWith('put '))).toEqual([`put ${one}`]);
    const closing = s.service.close();
    await tick();
    openPut();
    s.vault.putGate = null;
    await tick();
    release();
    await Promise.all([retrying, closing]);
    expect(s.vault.secrets.get(one)).toBe('tok-1');
    expect(s.vault.secrets.has(two)).toBe(false);
    expect(window.signedOut).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(keptAndRevoked(s, new Map([[window, 'tok-2']]))).toEqual([]);
  });

  it('a switch in flight at quit: the held sign-in of the profile being left is revoked', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) });
    await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(true);
    s.active().held = 'tok-ada';
    await s.service.signedIn(ADA);
    const added = await s.service.add(ORIGIN_B);
    if (!added.ok) throw new Error('add failed');
    let release = (): void => undefined;
    let runs = 0;
    s.hooks.media('slow', () => {
      runs++;
      return runs === 1 ? new Promise<void>((resolve) => {
        release = resolve;
      }) : Promise.resolve();
    });
    const switching = s.service.switchTo(added.id);
    await tick();
    const closing = s.service.close();
    await tick();
    release();
    await Promise.all([switching, closing]);
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-ada']]);
    expect(quitLines(s)).toEqual(['log: conch-desktop: a sign-in not kept was ended at quit: ended']);
  });

  // PR #3046's security review: a credential pasted under Operators and
  // scripts is someone else's too. Quit never revokes it, whatever its role
  // and whether it is kept; an explicit sign-out still does.
  const pasted: readonly (readonly [string, Parameters<typeof setup>[0], Account, boolean])[] = [
    ['an operator-role credential, kept for this window only', {}, OPERATOR, false],
    ['a member-role credential, kept', {}, ADA, false],
    ['a member-role credential, not kept: the keyring is unavailable', { vault: fakeVault({ kind: 'temporarilyUnavailable' }) }, ADA, false],
    ['a member-role credential, not kept: keeping turned off', {}, ADA, true],
  ];

  it.each(pasted)('never revokes a pasted credential at quit: %s, in force or held for another profile', async (_name, options, account, declined) => {
    for (const leave of [false, true]) {
      const s = await setup(options);
      const id = await addAndSwitch(s, ORIGIN_A);
      if (declined) await s.service.setKeep(false);
      const window = s.active();
      window.held = 'tok-script';
      window.account = account;
      expect(await s.service.keptCredential()).toBe(true);
      if (leave) {
        if (s.service.windowOnlyOperator()) {
          // A confirmed switch ends it, as before: that is the person's act.
          expect(await s.service.switchTo(null, { endOperatorSignIn: true })).toBe(true);
          expect(window.signedOut).toBe(true);
          continue;
        }
        await addAndSwitch(s, ORIGIN_B);
      }
      await s.service.close();
      expect(window.signedOut).toBe(false);
      expect(s.revoked).toEqual([]);
      expect(quitLines(s)).toEqual([]);
      expect(s.store.get(id)).toBeDefined();
    }
  });

  it('an explicit sign-out still revokes a pasted credential', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'temporarilyUnavailable' }) });
    await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    window.held = 'tok-script';
    window.account = ADA;
    expect(await s.service.keptCredential()).toBe(true);
    await s.service.signOut();
    expect(window.signedOut).toBe(true);
  });
});

// Issue #3012: removing a profile asks an inactive profile's server /healthz
// before its held or saved credential is sent there, and what remove did is
// one fixed log line, never "ended" when nothing was sent.
describe('removing a profile reports what was sent (issue #3012)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Health = 'allowlisted' | 'off-allowlist' | 'unreachable' | 'hangs';
  const ENDED = 'log: conch-desktop: the sign-in of a removed profile was ended at its server';
  const UNCONFIRMED = 'log: conch-desktop: the sign-in of a removed profile was not confirmed ended at its server';
  const UNSENT = 'log: conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there';
  const BARRED = 'log: conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist';
  const NONE = 'log: conch-desktop: a removed profile held no sign-in to end';
  const lines = (s: Setup): string[] => s.log.filter((l) => l.includes('removed profile'));
  const noToken = (log: readonly string[], token: string): void => {
    for (const line of log) expect(line).not.toContain(token);
  };

  // A's server answers as health says once A is no longer in force; B's
  // always answers with a release on the list.
  function healthFor(): { readonly set: (h: Health) => void; readonly read: (origin: string) => Promise<HealthResult> } {
    let now: Health = 'allowlisted';
    return {
      set: (h) => { now = h; },
      read: (origin) => {
        if (origin !== ORIGIN_A || now === 'allowlisted') return Promise.resolve({ kind: 'answered', version: 'v1.0.0' });
        if (now === 'off-allowlist') return Promise.resolve({ kind: 'answered', version: 'v2.0.0' });
        if (now === 'unreachable') return Promise.resolve({ kind: 'unreachable' });
        return new Promise<HealthResult>(() => undefined);
      },
    };
  }

  // held: A's sign-in is held in memory only (session-only storage). saved:
  // it is kept in the vault and nothing is held. nothing: A never signed in.
  type Kind = 'held' | 'saved' | 'nothing';
  async function inactiveA(kind: Kind, options: Parameters<typeof setup>[0]) {
    const s = await setup({
      ...options,
      ...(kind === 'held' ? { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) } : {}),
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    if (kind !== 'nothing') {
      s.active().held = 'tok-a';
      await s.service.signedIn(ADA);
    }
    if (kind === 'saved') expect(s.vault.secrets.get(a)).toBe('tok-a');
    await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-b';
    await s.service.signedIn(GRACE);
    expect(s.revoked).toEqual([]);
    return { s, a };
  }

  const cases: readonly (readonly [string, Kind, Health, Parameters<typeof setup>[0], readonly (readonly [string, string])[], readonly string[]])[] = [
    ['held, allowlisted: sent and ended', 'held', 'allowlisted', {}, [[ORIGIN_A, 'tok-a']], [ENDED]],
    ['held, allowlisted, the server did not confirm', 'held', 'allowlisted', { revoke: () => Promise.resolve('unconfirmed') }, [[ORIGIN_A, 'tok-a']], [UNCONFIRMED]],
    ['held, allowlisted, the revoke request rejects', 'held', 'allowlisted', { revoke: () => Promise.reject(new Error('offline')) }, [[ORIGIN_A, 'tok-a']], [UNSENT]],
    ['held, off the allowlist: nothing sent', 'held', 'off-allowlist', {}, [], [BARRED, UNSENT]],
    ['held, /healthz unreachable: nothing sent', 'held', 'unreachable', {}, [], [BARRED, UNSENT]],
    ['held, /healthz past its bound: nothing sent', 'held', 'hangs', { healthBoundMs: 20 }, [], [BARRED, UNSENT]],
    ['held, /healthz past the revoke bound: nothing sent, not unconfirmed', 'held', 'hangs', { healthBoundMs: 60_000, revokeBoundMs: 20 }, [], [UNSENT]],
    ['saved, nothing held, allowlisted: sent and ended', 'saved', 'allowlisted', {}, [[ORIGIN_A, 'tok-a']], [ENDED]],
    ['saved, nothing held, off the allowlist: nothing sent', 'saved', 'off-allowlist', {}, [], [BARRED, UNSENT]],
    ['saved, nothing held, /healthz unreachable: nothing sent', 'saved', 'unreachable', {}, [], [BARRED, UNSENT]],
    ['nothing held or saved: nothing sent, nothing to end', 'nothing', 'off-allowlist', {}, [], [NONE]],
  ];

  it.each(cases)('an inactive profile, %s', async (_name, kind, health, options, revoked, expected) => {
    const h = healthFor();
    const { s, a } = await inactiveA(kind, { ...options, health: h.read });
    h.set(health);
    const asked = s.asked.length;
    expect(await s.service.remove(a)).toBe(true);
    expect(s.revoked).toEqual(revoked);
    expect(lines(s)).toEqual(expected);
    // /healthz is asked once, and only when there is something to send.
    expect(s.asked.slice(asked).filter((o) => o === ORIGIN_A)).toHaveLength(kind === 'nothing' ? 0 : 1);
    expect(s.store.get(a)).toBeUndefined();
    expect(s.vault.secrets.has(a)).toBe(false);
    // The profile in force is untouched, and its notice says nothing of A.
    expect(s.active().token()).toBe('tok-b');
    expect(s.service.view().notice).toBeNull();
    noToken(s.log, 'tok-a');
  });

  it('the active profile: its window ends the sign-in, as before', async () => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a';
    await s.service.signedIn(ADA);
    const window = s.active();
    expect(await s.service.remove(a)).toBe(true);
    expect(window.signedOut).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual([ENDED]);
  });

  it('the active profile under a hold, its window holding nothing: nothing sent, never "ended"', async () => {
    const s = await setup({ health: () => Promise.resolve({ kind: 'answered', version: 'v2.0.0' }) });
    const a = await addAndSwitch(s, ORIGIN_A);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(await s.service.remove(a)).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual([UNSENT]);
  });

  it('the active profile under a hold, a sign-in held in memory and withheld: nothing sent, reported unsent', async () => {
    const h = healthFor();
    const s = await setup({ health: h.read });
    const a = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    s.active().held = 'tok-a';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    h.set('off-allowlist');
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().compat.state).toBe('unsupported');
    expect(s.active().token()).toBeNull();
    expect(await s.service.remove(a)).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual([UNSENT]);
    noToken(s.log, 'tok-a');
  });

  it.each([
    ['unconfirmed', UNCONFIRMED],
    ['unsent', UNSENT],
  ] as const)('the active profile, a sign-in landing before its window is torn down, whose sign-out answers %s: reported so, not "ended"', async (answer, line) => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    vi.spyOn(window, 'signOut').mockImplementation(() => {
      window.held = null;
      window.signedOut = true;
      return Promise.resolve(answer);
    });
    expect(window.token()).toBeNull();
    const removing = s.service.remove(a);
    window.held = 'tok-late';
    expect(await removing).toBe(true);
    expect(window.signedOut).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual([line]);
  });

  // A /healthz answer that comes after the revoke bound (issue #3114, which
  // reverses #3109's drop): reported first as the bound left it; then an
  // allowlisted answer still sends, and a second fixed line says what the
  // send did; one off the allowlist sends nothing. Both for a credential
  // held in memory (the inactive profile) and for a saved entry beside the
  // window's own (the active profile).
  const LATE_ENDED = 'log: conch-desktop: the sign-in of a removed profile was sent once its server answered late: ended';
  it.each<[string, 'held in memory' | 'saved beside the window', 'v1.0.0' | 'v2.0.0', readonly (readonly [string, string])[], readonly string[]]>([
    ['an inactive profile’s sign-in held in memory, the late answer allowlisted', 'held in memory', 'v1.0.0', [[ORIGIN_A, 'tok-a']], [UNSENT, LATE_ENDED]],
    ['an inactive profile’s sign-in held in memory, the late answer off the allowlist', 'held in memory', 'v2.0.0', [], [UNSENT, BARRED]],
    ['the active profile’s saved entry beside its window, the late answer allowlisted', 'saved beside the window', 'v1.0.0', [[ORIGIN_A, 'tok-other']], [UNCONFIRMED, LATE_ENDED]],
    ['the active profile’s saved entry beside its window, the late answer off the allowlist', 'saved beside the window', 'v2.0.0', [], [UNCONFIRMED]],
  ])('%s: reported when remove returns, then sent only if allowlisted', async (_name, shape, version, revoked, expected) => {
    let late = false;
    const s = await setup({
      ...(shape === 'held in memory' ? { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) } : {}),
      healthBoundMs: 1_000,
      revokeBoundMs: 20,
      health: (origin) => origin === ORIGIN_A && late
        ? new Promise<HealthResult>((resolve) => { setTimeout(() => { resolve({ kind: 'answered', version }); }, 80); })
        : Promise.resolve({ kind: 'answered', version: 'v1.0.0' }),
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a';
    await s.service.signedIn(ADA);
    if (shape === 'held in memory') await addAndSwitch(s, ORIGIN_B);
    else s.vault.secrets.set(a, 'tok-other');
    late = true;
    expect(await s.service.remove(a)).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual(expected.slice(0, 1));
    expect(s.store.get(a)).toBeUndefined();
    await new Promise((r) => setTimeout(r, 160));
    expect(s.revoked).toEqual(revoked);
    expect(lines(s)).toEqual(expected);
    noToken(s.log, 'tok-a');
    noToken(s.log, 'tok-other');
  });

  it('the active profile, its window holding nothing and nothing saved: nothing to end', async () => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    expect(await s.service.remove(a)).toBe(true);
    expect(s.revoked).toEqual([]);
    expect(lines(s)).toEqual([NONE]);
  });
});

// Issue #3055: removing the active profile sends nothing through
// revokeStored without a fresh /healthz answer, asked once per remove. The
// window's last verdict may be stale ("supported" from an activation whose
// server has since left the allowlist) or forgotten (null, during the
// teardown of a superseded activation). The window's own sign-out of the
// session it holds is unchanged.
describe('removing the active profile asks its server first (issue #3055)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Health = 'allowlisted' | 'off-allowlist' | 'unreachable';
  type Shape = 'stale verdict' | 'saved beside the window' | 'null verdict';
  const ENDED = 'log: conch-desktop: the sign-in of a removed profile was ended at its server';
  const UNSENT = 'log: conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there';
  const BARRED = 'log: conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist';
  // Read, then not sent (issue #3109): never "could not be read again".
  const WITHHELD = 'log: conch-desktop: a saved sign-in was deleted with its profile without telling the server, as its server was not confirmed on the allowlist';
  const lines = (s: Setup): string[] => s.log.filter((l) => l.includes('removed profile') || l === WITHHELD);
  const noToken = (log: readonly string[], token: string): void => {
    for (const line of log) expect(line).not.toContain(token);
  };

  // A's server answers with a release on the list until set otherwise; while
  // held, its answers wait. B's always answers with a release on the list.
  function healthFor(): { readonly set: (h: Health) => void; readonly hold: () => () => void; readonly read: (origin: string) => Promise<HealthResult> } {
    let now: Health = 'allowlisted';
    let gate: Promise<void> = Promise.resolve();
    const answer = (): HealthResult => {
      if (now === 'allowlisted') return { kind: 'answered', version: 'v1.0.0' };
      if (now === 'off-allowlist') return { kind: 'answered', version: 'v2.0.0' };
      return { kind: 'unreachable' };
    };
    return {
      set: (h) => { now = h; },
      hold: () => {
        let open: () => void = () => undefined;
        gate = new Promise<void>((r) => { open = r; });
        return open;
      },
      read: (origin) => (origin !== ORIGIN_A ? Promise.resolve({ kind: 'answered', version: 'v1.0.0' }) : gate.then(answer)),
    };
  }

  type Arranged = { readonly s: Setup; readonly a: string; readonly window: FakeActivation; readonly asked: number; readonly remove: () => Promise<boolean> };
  const askedOfA = (s: Setup): number => s.asked.filter((o) => o === ORIGIN_A).length;

  // stale verdict: A's sign-in (tok-other) is saved; this run's window on A
  // loaded nothing (whoami unreachable) with the verdict "supported"; then
  // A's server moves.
  async function staleVerdict(health: Health): Promise<Arranged> {
    const h = healthFor();
    const first = await setup();
    const a = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-other';
    await first.service.signedIn(ADA);
    const s = await setup({ vault: first.vault, files: first.files.text ?? undefined, verify: () => ({ kind: 'unreachable' }), health: h.read });
    expect(s.service.view().compat.state).toBe('supported');
    expect(s.active().token()).toBeNull();
    expect(s.vault.secrets.get(a)).toBe('tok-other');
    h.set(health);
    return { s, a, window: s.active(), asked: askedOfA(s), remove: () => s.service.remove(a) };
  }

  // saved beside the window: the window holds tok-a, the entry another
  // sign-in, tok-other; then A's server moves.
  async function besideTheWindow(health: Health): Promise<Arranged> {
    const h = healthFor();
    const s = await setup({ health: h.read });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a';
    await s.service.signedIn(ADA);
    s.vault.secrets.set(a, 'tok-other');
    h.set(health);
    return { s, a, window: s.active(), asked: askedOfA(s), remove: () => s.service.remove(a) };
  }

  // null verdict: a switch to B overtook A's activation before A's /healthz
  // answered, so A's window opened with nothing and the verdict is null.
  // remove(A) is asked while B's switch holds A's teardown at a media hook.
  async function nullVerdict(health: Health): Promise<Arranged> {
    const h = healthFor();
    const s = await setup({ health: h.read });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-other';
    await s.service.signedIn(ADA);
    const b = await s.service.add(ORIGIN_B);
    if (!b.ok) throw new Error('add failed');
    await s.service.switchTo(null);
    expect(s.vault.secrets.get(a)).toBe('tok-other');
    const open = h.hold();
    const toA = s.service.switchTo(a);
    await new Promise((r) => setTimeout(r, 10));
    let release: () => void = () => undefined;
    const gate = new Promise<void>((r) => { release = r; });
    s.hooks.media('slow-share', () => gate);
    const toB = s.service.switchTo(b.id);
    h.set(health);
    open();
    await new Promise((r) => setTimeout(r, 10));
    const window = s.active();
    expect(window.profileId).toBe(a);
    expect(window.token()).toBeNull();
    expect(s.service.view().compat.state).toBe('none');
    return {
      s, a, window, asked: askedOfA(s),
      remove: async () => {
        const removing = s.service.remove(a);
        await new Promise((r) => setTimeout(r, 10));
        release();
        const [removed] = await Promise.all([removing, toA, toB]);
        return removed;
      },
    };
  }

  const arrange: Record<Shape, (health: Health) => Promise<Arranged>> = {
    'stale verdict': staleVerdict,
    'saved beside the window': besideTheWindow,
    'null verdict': nullVerdict,
  };

  const cases: readonly (readonly [Shape, Health, readonly (readonly [string, string])[], readonly string[]])[] = [
    ['stale verdict', 'allowlisted', [[ORIGIN_A, 'tok-other']], [ENDED]],
    ['stale verdict', 'off-allowlist', [], [BARRED, UNSENT]],
    ['stale verdict', 'unreachable', [], [BARRED, UNSENT]],
    ['saved beside the window', 'allowlisted', [[ORIGIN_A, 'tok-other']], [ENDED]],
    ['saved beside the window', 'off-allowlist', [], [WITHHELD, UNSENT]],
    ['saved beside the window', 'unreachable', [], [WITHHELD, UNSENT]],
    ['null verdict', 'allowlisted', [[ORIGIN_A, 'tok-other']], [ENDED]],
    ['null verdict', 'off-allowlist', [], [BARRED, UNSENT]],
    ['null verdict', 'unreachable', [], [BARRED, UNSENT]],
  ];

  it.each(cases)('%s, the server now %s', async (shape, health, revoked, expected) => {
    const { s, a, window, asked, remove } = await arrange[shape](health);
    expect(await remove()).toBe(true);
    expect(s.revoked).toEqual(revoked);
    expect(lines(s)).toEqual(expected);
    // One fresh /healthz answer, asked by this remove.
    expect(askedOfA(s) - asked).toBe(1);
    // The window's own sign-out is unchanged: it ends the session it holds.
    if (shape === 'saved beside the window') expect(window.signedOut).toBe(true);
    expect(s.store.get(a)).toBeUndefined();
    expect(s.vault.secrets.has(a)).toBe(false);
    noToken(s.log, 'tok-other');
    noToken(s.log, 'tok-a');
  });
});

// Issue #3081: a switch to a profile and its removal, in either order. A
// switch asked while the profile's remove() is in flight is refused and
// activates nothing; a remove() asked while a switch to the profile is under
// way ends the window that switch opens, as it ends any active profile's, and
// its credential goes through the usual paths and the /healthz gate, or the
// outcome is reported unsent.
describe('a switch to a profile and its removal, in either order (issue #3081)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Health = 'allowlisted' | 'off-allowlist';
  type Gate = { readonly wait: Promise<void>; readonly open: () => void };
  const ENDED = 'log: conch-desktop: the sign-in of a removed profile was ended at its server';
  const UNSENT = 'log: conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there';
  const BARRED = 'log: conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist';
  const WITHHELD = 'log: conch-desktop: a saved sign-in that could not be read again was deleted with its profile without telling the server';
  const lines = (s: Setup): string[] => s.log.filter((l) => l.includes('removed profile') || l === WITHHELD);
  const tick = (): Promise<void> => new Promise((r) => setTimeout(r, 10));
  const gate = (): Gate => {
    let open: () => void = () => undefined;
    const wait = new Promise<void>((r) => { open = r; });
    return { wait, open };
  };

  type Seen = { readonly switched: boolean | string | { readonly refusal: string }; readonly removed: boolean; readonly opened: readonly FakeActivation[] };
  type Order = (s: Setup, a: string, stalled: Gate) => Promise<Seen>;

  // The switch comes while remove(A) waits on A's server (its /healthz
  // answer and its revocation are stalled): A's entry is still in the vault,
  // and A still in the store.
  const switchDuringRemove: Order = async (s, a, stalled) => {
    const before = s.factory.made.length;
    const removing = s.service.remove(a);
    await tick();
    expect(s.store.get(a)).toBeDefined();
    const switching = s.service.switchTo(a);
    await tick();
    stalled.open();
    const [switched, removed] = await Promise.all([switching, removing]);
    return { switched, removed, opened: s.factory.made.slice(before) };
  };

  // remove(A) comes while the switch to A is held at a media hook, before
  // A's window is opened.
  const removeDuringSwitch: Order = async (s, a, stalled) => {
    stalled.open();
    const before = s.factory.made.length;
    const hook = gate();
    s.hooks.media('slow-share', () => hook.wait);
    const toA = s.service.switchTo(a);
    await tick();
    const removing = s.service.remove(a);
    await tick();
    hook.open();
    const [switched, removed] = await Promise.all([toA, removing]);
    return { switched, removed, opened: s.factory.made.slice(before) };
  };

  type Row = {
    readonly order: Order;
    readonly health: Health;
    // Whether switchTo(A) went ahead: it is refused while A is being removed.
    readonly switched: boolean;
    readonly revoked: readonly (readonly [string, string])[];
    readonly lines: readonly string[];
  };
  const rows: readonly (readonly [string, Row])[] = [
    ['a switch during a pending removal is refused', { order: switchDuringRemove, health: 'allowlisted', switched: false, revoked: [[ORIGIN_A, 'tok-A']], lines: [ENDED] }],
    ['a switch during a pending removal off the allowlist is refused', { order: switchDuringRemove, health: 'off-allowlist', switched: false, revoked: [], lines: [BARRED, UNSENT] }],
    // The window the switch opened held tok-A, which its own sign-out ends.
    ['a removal during a pending switch ends the window it opens', { order: removeDuringSwitch, health: 'allowlisted', switched: true, revoked: [], lines: [ENDED] }],
    // Under a hold the window loads nothing, and the saved sign-in is not
    // decrypted: the outcome is unsent.
    ['a removal during a pending switch off the allowlist ends it and reports unsent', { order: removeDuringSwitch, health: 'off-allowlist', switched: true, revoked: [], lines: [WITHHELD, UNSENT] }],
  ];

  it.each(rows)('%s', async (_name, row) => {
    let health: Health = 'allowlisted';
    let started = false;
    const stalled = gate();
    const s = await setup({
      // From the row's start, A's server answers only once the stall is over.
      health: (origin) => (origin === ORIGIN_A && started ? stalled.wait : Promise.resolve()).then((): HealthResult => (origin === ORIGIN_A && health === 'off-allowlist' ? { kind: 'answered', version: 'v2.0.0' } : { kind: 'answered', version: 'v1.0.0' })),
      revoke: () => stalled.wait.then(() => 'ended' as const),
      revokeBoundMs: 60_000,
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-A';
    await s.service.signedIn(ADA);
    const b = await addAndSwitch(s, ORIGIN_B);
    s.active().held = 'tok-B';
    await s.service.signedIn(ADA);
    const inB = s.active();
    expect(s.vault.secrets.get(a)).toBe('tok-A');
    health = row.health;
    started = true;

    const seen = await row.order(s, a, stalled);
    expect(seen.removed).toBe(true);
    expect(seen.switched).toBe(row.switched);
    // A is gone, and no window of it is in force or holds a credential.
    expect(s.store.get(a)).toBeUndefined();
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.active().profileId).not.toBe(a);
    for (const w of s.factory.made.filter((m) => m.profileId === a)) expect(w.token()).toBeNull();
    if (row.switched) {
      // The window the switch opened was ended, and the server list is shown.
      const opened = seen.opened.filter((m) => m.profileId === a);
      expect(opened).toHaveLength(1);
      expect(opened[0]?.done).toContain('renderer');
      if (row.health === 'allowlisted') expect(opened[0]?.signedOut).toBe(true);
      expect(s.active().profileId).toBeNull();
    } else {
      // Nothing was activated: B is still in force, untouched.
      expect(seen.opened).toEqual([]);
      expect(s.active()).toBe(inB);
      expect(inB.done).toEqual([]);
      expect(inB.token()).toBe('tok-B');
    }
    expect(s.revoked).toEqual(row.revoked);
    expect(lines(s)).toEqual(row.lines);
    expect(s.vault.secrets.get(b)).toBe('tok-B');
    for (const line of s.log) {
      expect(line).not.toContain('tok-A');
      expect(line).not.toContain('tok-B');
    }
  });

  it('a removal that fails keeps the profile, and a switch to it is no longer refused', async () => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-A';
    await s.service.signedIn(ADA);
    await addAndSwitch(s, ORIGIN_B);
    s.vault.removeFails = true;
    expect(await s.service.remove(a)).toBe(false);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.active().profileId).toBe(a);
  });
});

// Issue #3109: what a removal reports, and its fences, after #3055 and #3081.
describe('removing a profile: notices owed, switch-aways and sign-outs (issue #3109)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Revoked = 'ended' | 'unconfirmed' | 'unsent';
  type Gate = { readonly wait: Promise<void>; readonly open: () => void };
  const GUEST = { id: 99, name: 'guest', lasting: false, guest: true } satisfies Account;
  const WINDOW_OPERATOR = { id: 1, name: 'op', lasting: false, guest: false, operator: 'password' } satisfies Account;
  const ENDED = 'log: conch-desktop: the sign-in of a removed profile was ended at its server';
  const UNCONFIRMED = 'log: conch-desktop: the sign-in of a removed profile was not confirmed ended at its server';
  const UNSENT = 'log: conch-desktop: the sign-in of a removed profile was not sent to its server, so it may still be active there';
  const BARRED = 'log: conch-desktop: the sign-in of a removed profile was not sent, as its server was not confirmed on the allowlist';
  const NONE = 'log: conch-desktop: a removed profile held no sign-in to end';
  const lines = (s: Setup): string[] => s.log.filter((l) => l.includes('removed profile'));
  const tick = (): Promise<void> => new Promise((r) => setTimeout(r, 10));
  const gate = (): Gate => {
    let open: () => void = () => undefined;
    const wait = new Promise<void>((r) => { open = r; });
    return { wait, open };
  };
  const answering = (window: FakeActivation, answer: Revoked): void => {
    vi.spyOn(window, 'signOut').mockImplementation(() => {
      window.held = null;
      window.signedOut = true;
      return Promise.resolve(answer);
    });
  };
  const noToken = (s: Setup, ...tokens: string[]): void => {
    const said = [...s.log, JSON.stringify(s.service.view())].join('\n');
    for (const token of tokens) expect(said).not.toContain(token);
  };

  // Each row leaves A owing a revocation notice and holding nothing else to
  // end, then removes A: the outcome reported is never better than the
  // notice that goes with the profile.
  it.each<[string, (s: Setup) => Promise<string>, string]>([
    ['a guest switch-away notice, unsent, owed to A while B is in force', async (s) => {
      const a = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-guest';
      answering(s.active(), 'unsent');
      expect(await s.service.signedIn(GUEST)).toBe(true);
      await addAndSwitch(s, ORIGIN_B);
      return a;
    }, UNSENT],
    ['a guest switch-away notice, unconfirmed, owed to A while B is in force', async (s) => {
      const a = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-guest';
      answering(s.active(), 'unconfirmed');
      expect(await s.service.signedIn(GUEST)).toBe(true);
      await addAndSwitch(s, ORIGIN_B);
      return a;
    }, UNCONFIRMED],
    ['a sign-out notice, unsent, shown while A is in force', async (s) => {
      const a = await addAndSwitch(s, ORIGIN_A);
      s.active().held = 'tok-a';
      expect(await s.service.signedIn(ADA)).toBe(true);
      answering(s.active(), 'unsent');
      expect(await s.service.signOut()).toBe('unsent');
      expect(s.service.view().notice).toBe('revocation-unsent');
      return a;
    }, UNSENT],
  ])('%s: reported with the removal', async (_name, arrange, line) => {
    const s = await setup();
    const a = await arrange(s);
    expect(await s.service.remove(a)).toBe(true);
    expect(s.store.get(a)).toBeUndefined();
    expect(lines(s)).toEqual([line]);
    expect(lines(s)).not.toContain(NONE);
    noToken(s, 'tok-guest', 'tok-a');
  });

  // remove(A) waits behind a switch away from A that ends A's guest or
  // window-only operator sign-in itself: that sign-out counts, and the
  // credential is not sent a second time or reported "may still be active".
  // A member's sign-in held in memory is not ended by the switch: remove
  // still sends it, and only after a fresh /healthz answer (#3111).
  type Kind = 'guest' | 'window-only operator' | 'member held in memory';
  it.each<[string, Kind, 'allowlisted' | 'off-allowlist', Revoked, readonly (readonly [string, string])[], readonly string[], number]>([
    ['a guest’s, the server allowlisted', 'guest', 'allowlisted', 'ended', [], [ENDED], 0],
    ['a guest’s, the server now off the allowlist', 'guest', 'off-allowlist', 'ended', [], [ENDED], 0],
    ['a guest’s whose switch sign-out was not sent, the server allowlisted', 'guest', 'allowlisted', 'unsent', [[ORIGIN_A, 'tok-a']], [ENDED], 1],
    ['a guest’s whose switch sign-out was not sent, the server off the allowlist', 'guest', 'off-allowlist', 'unsent', [], [BARRED, UNSENT], 1],
    ['a window-only operator’s, the server off the allowlist', 'window-only operator', 'off-allowlist', 'ended', [], [ENDED], 0],
    // The superseded remove with a known token (#3111's review, follow-up 2).
    ['a member’s held in memory, the server allowlisted', 'member held in memory', 'allowlisted', 'ended', [[ORIGIN_A, 'tok-a']], [ENDED], 1],
    ['a member’s held in memory, the server off the allowlist', 'member held in memory', 'off-allowlist', 'ended', [], [BARRED, UNSENT], 1],
  ])('a switch away from A, then remove(A) queued behind it: %s', async (_name, kind, health, switchOutcome, revoked, expected, asks) => {
    let now: 'allowlisted' | 'off-allowlist' = 'allowlisted';
    const s = await setup({
      ...(kind === 'member held in memory' ? { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) } : {}),
      health: (origin) => Promise.resolve<HealthResult>({ kind: 'answered', version: origin === ORIGIN_A && now === 'off-allowlist' ? 'v2.0.0' : 'v1.0.0' }),
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    window.held = 'tok-a';
    answering(window, switchOutcome);
    if (kind === 'guest') expect(await s.service.signedIn(GUEST)).toBe(true);
    else if (kind === 'window-only operator') expect(await s.service.signedIn(WINDOW_OPERATOR)).toBe(true);
    else expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.service.windowOnlyOperator()).toBe(kind === 'window-only operator');
    const b = await s.service.add(ORIGIN_B);
    if (!b.ok) throw new Error('add failed');
    const hook = gate();
    s.hooks.media('slow-share', () => hook.wait);
    const toB = s.service.switchTo(b.id, { endOperatorSignIn: true });
    await tick();
    now = health;
    const asked = s.asked.length;
    const removing = s.service.remove(a);
    await tick();
    hook.open();
    const [switched, removed] = await Promise.all([toB, removing]);
    expect(switched).toBe(true);
    expect(removed).toBe(true);
    expect(window.signedOut).toBe(kind !== 'member held in memory');
    expect(s.revoked).toEqual(revoked);
    expect(lines(s)).toEqual(expected);
    expect(s.asked.slice(asked).filter((o) => o === ORIGIN_A)).toHaveLength(asks);
    expect(s.store.get(a)).toBeUndefined();
    noToken(s, 'tok-a');
  });

  // signOut() opens a fresh window on the same profile; remove(A) in either
  // order with it ends with no window of A in force (#3112's review,
  // follow-up 1).
  type Order = (s: Setup, a: string) => Promise<readonly [unknown, boolean]>;
  // remove(A) lands after the sign-out tore the old window down and before
  // it opens the new one (held at a helper hook): no window is current.
  const removeDuringSignOut: Order = async (s, a) => {
    const hook = gate();
    const unhook = s.hooks.helper('slow-helper', () => hook.wait);
    const signingOut = s.service.signOut();
    await tick();
    expect(s.service.active).toBeNull();
    unhook();
    const removing = s.service.remove(a);
    await tick();
    hook.open();
    return Promise.all([signingOut, removing]);
  };
  // signOut() is asked while remove(A) is tearing A's window down.
  const signOutDuringRemove: Order = async (s, a) => {
    const hook = gate();
    const unhook = s.hooks.media('slow-share', () => hook.wait);
    const removing = s.service.remove(a);
    await tick();
    unhook();
    const signingOut = s.service.signOut();
    await tick();
    hook.open();
    const [removed, signedOut] = await Promise.all([removing, signingOut]);
    return [signedOut, removed] as const;
  };
  it.each<[string, Order]>([
    ['remove(A) during signOut()', removeDuringSignOut],
    ['signOut() during remove(A)', signOutDuringRemove],
  ])('%s ends with no window of A in force', async (_name, order) => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a';
    expect(await s.service.signedIn(ADA)).toBe(true);
    const [, removed] = await order(s, a);
    expect(removed).toBe(true);
    expect(s.store.get(a)).toBeUndefined();
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.service.active?.profileId ?? null).toBeNull();
    for (const w of s.factory.made.filter((m) => m.profileId === a)) {
      expect(w.token()).toBeNull();
      expect(w.done).toContain('renderer');
    }
    expect(await s.service.switchTo(a)).toBe(false);
    noToken(s, 'tok-a');
  });
});

// Issue #3114: a sign-out superseded by a switch or a remove (the one ahead
// of it left the window) sends the credential it captured only after a fresh
// /healthz answer from that profile's server, as remove does (issue #3055);
// one off the allowlist gets nothing, and the outcome is unsent, never
// "ended".
describe('a superseded sign-out asks its server first (issue #3114)', () => {
  const BARRED = 'log: conch-desktop: a signed-out sign-in was not sent, as its server was not confirmed on the allowlist';
  type By = 'a switch to B' | 'remove(A)';
  it.each<[By, string, 'v1.0.0' | 'v2.0.0', readonly (readonly [string, string])[], 'ended' | 'unsent', readonly string[]]>([
    ['a switch to B', 'allowlisted', 'v1.0.0', [[ORIGIN_A, 'tok-a']], 'ended', []],
    ['a switch to B', 'now off the allowlist', 'v2.0.0', [], 'unsent', [BARRED]],
    ['remove(A)', 'allowlisted', 'v1.0.0', [[ORIGIN_A, 'tok-a']], 'ended', []],
    ['remove(A)', 'now off the allowlist', 'v2.0.0', [], 'unsent', [BARRED]],
  ])('superseded by %s, A’s server %s', async (by, _name, version, revoked, outcome, lines) => {
    let now: 'v1.0.0' | 'v2.0.0' = 'v1.0.0';
    const s = await setup({ health: (origin) => Promise.resolve<HealthResult>({ kind: 'answered', version: origin === ORIGIN_A ? now : 'v1.0.0' }) });
    const a = await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    window.held = 'tok-a';
    expect(await s.service.signedIn(ADA)).toBe(true);
    const b = await s.service.add(ORIGIN_B);
    if (!b.ok) throw new Error('add failed');
    // The one ahead is held at a media hook; the sign-out asked meanwhile
    // captures A's credential and waits its turn behind it.
    let open: () => void = () => undefined;
    const held = new Promise<void>((r) => { open = r; });
    s.hooks.media('slow-share', () => held);
    const ahead = by === 'a switch to B' ? s.service.switchTo(b.id) : s.service.remove(a);
    await new Promise((r) => setTimeout(r, 10));
    const signingOut = s.service.signOut();
    now = version;
    open();
    const [done, signedOut] = await Promise.all([ahead, signingOut]);
    expect(done).toBe(true);
    // A switch leaves A's kept member sign-in; a remove's own sign-out of the
    // window ends it (that one is the window's, and goes unasked).
    expect(window.signedOut).toBe(by === 'remove(A)');
    expect(signedOut).toBe(outcome);
    expect(s.revoked).toEqual(revoked);
    expect(s.log.filter((l) => l.includes('signed-out sign-in'))).toEqual(lines);
    for (const line of s.log) expect(line).not.toContain('tok-a');
    expect(JSON.stringify(s.service.view())).not.toContain('tok-a');
  });

  // Issue #3116: the /healthz question may outlast the sign-out's revoke
  // bound. A credential not sent by then is reported unsent (owed as
  // revocation-unsent), never unconfirmed; a late answer off the allowlist
  // sends nothing, and a late allowlisted one still sends, with a second
  // fixed line. One sent in time whose revoke does not answer is unconfirmed.
  const LATE = 'log: conch-desktop: a signed-out sign-in was sent once its server answered late: ended';
  it.each<[string, 'slow health' | 'slow revoke', 'v1.0.0' | 'v2.0.0', 'unconfirmed' | 'unsent', readonly (readonly [string, string])[], readonly string[]]>([
    ['a slow /healthz answer off the allowlist', 'slow health', 'v2.0.0', 'unsent', [], [BARRED]],
    ['a slow /healthz answer on the allowlist', 'slow health', 'v1.0.0', 'unsent', [[ORIGIN_A, 'tok-a']], [LATE]],
    ['a prompt allowlisted answer, its revoke unanswered', 'slow revoke', 'v1.0.0', 'unconfirmed', [[ORIGIN_A, 'tok-a']], []],
  ])('%s: the outcome says whether anything was sent', async (_name, slow, version, outcome, revoked, lines) => {
    // The next /healthz question to A's server, once armed, answers late.
    let arm = false;
    const s = await setup({
      healthBoundMs: 1_000,
      revokeBoundMs: 20,
      health: (origin) => {
        if (origin !== ORIGIN_A || !arm) return Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' });
        arm = false;
        if (slow === 'slow revoke') return Promise.resolve<HealthResult>({ kind: 'answered', version });
        return new Promise<HealthResult>((resolve) => { setTimeout(() => { resolve({ kind: 'answered', version }); }, 80); });
      },
      revoke: () => (slow === 'slow revoke' ? new Promise<'ended'>(() => undefined) : Promise.resolve('ended')),
    });
    const a = await addAndSwitch(s, ORIGIN_A);
    const window = s.active();
    window.held = 'tok-a';
    expect(await s.service.signedIn(ADA)).toBe(true);
    const b = await s.service.add(ORIGIN_B);
    if (!b.ok) throw new Error('add failed');
    let open: () => void = () => undefined;
    const held = new Promise<void>((r) => { open = r; });
    s.hooks.media('slow-share', () => held);
    const ahead = s.service.switchTo(b.id);
    await new Promise((r) => setTimeout(r, 10));
    const signingOut = s.service.signOut();
    arm = true;
    open();
    const [done, signedOut] = await Promise.all([ahead, signingOut]);
    expect(done).toBe(true);
    expect(signedOut).toBe(outcome);
    // A, started again by the sign-out, shows it.
    expect(s.active().profileId).toBe(a);
    expect(s.service.view().notice).toBe(outcome === 'unsent' ? 'revocation-unsent' : 'revocation-unconfirmed');
    if (slow === 'slow health') expect(s.revoked).toEqual([]);
    await new Promise((r) => setTimeout(r, 160));
    expect(s.revoked).toEqual(revoked);
    expect(s.log.filter((l) => l.includes('signed-out sign-in'))).toEqual(lines);
    for (const line of s.log) expect(line).not.toContain('tok-a');
    expect(JSON.stringify(s.service.view())).not.toContain('tok-a');
  });
});

// Issue #3033: the vault residuals after #3002, #3012 and #3019.
describe('vault residuals (issue #3033)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  const tick = (ms = 10): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));
  const quitLines = (s: Setup): string[] => s.log.filter((line) => line.includes('ended at quit'));
  const OPERATOR = { id: 1, name: 'op', lasting: false, guest: false } satisfies Account;
  const noToken = (lines: readonly string[], token: string): void => {
    for (const line of lines) expect(line).not.toContain(token);
  };

  // A kept sign-in, then another written over it whose revocation the server
  // does not confirm.
  async function unconfirmedOver(): Promise<{ readonly s: Setup; readonly a: string }> {
    const s = await setup({ revoke: () => Promise.resolve('unconfirmed') });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-a1';
    await s.service.signedIn(ADA);
    s.active().held = 'tok-a2';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await tick();
    expect(s.vault.secrets.get(a)).toBe('tok-a2');
    expect(s.revoked).toEqual([[ORIGIN_A, 'tok-a1']]);
    return { s, a };
  }

  // Item 2: an unconfirmed outcome that is written over is shown, now and
  // whenever the profile is back in force.
  it('a write over a sign-in whose revocation is not confirmed shows revocation-unconfirmed, and owes it', async () => {
    const { s, a } = await unconfirmedOver();
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
    expect(await s.service.switchTo(null)).toBe(true);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.active().token()).toBe('tok-a2');
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
    noToken(s.log, 'tok-a1');
    noToken(s.log, 'tok-a2');
  });

  // Item 3: once the server confirms every sign-in of the profile's account
  // is over (revoke-all of that account), the notice, shown or owed, goes.
  it('an owed revocation notice ends when the server confirms the account’s sign-ins are all ended', async () => {
    const { s, a } = await unconfirmedOver();
    const revokeAll = s.active().spec.onRevokeAll;
    if (revokeAll === undefined) throw new Error('expected revoke-all');
    // Another account's revoke-all (an operator action) says nothing of it.
    await revokeAll(GRACE.id);
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
    await revokeAll(ADA.id);
    expect(s.service.view().notice).toBeNull();
    expect(await s.service.switchTo(null)).toBe(true);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().notice).toBeNull();
  });

  // Item 5: a removal whose delete fails keeps the profile, and the notice it
  // owes with it.
  it('a removal that fails to delete the entry keeps the owed notice', async () => {
    const { s, a } = await unconfirmedOver();
    s.vault.removeFails = true;
    expect(await s.service.remove(a)).toBe(false);
    expect(s.store.get(a)).toBeDefined();
    s.vault.removeFails = false;
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
    // A removal that succeeds drops it with the profile.
    expect(await s.service.remove(a)).toBe(true);
    expect(s.service.view().notice).toBeNull();
  });

  // Item 6: a write the vault refused for want of protection wrote nothing,
  // so a later write under a hold over the same (empty) entry replaced no
  // sign-in, and none is reported.
  it('a write under a hold after one refused for want of protection reports no replaced sign-in', async () => {
    let health: HealthResult = { kind: 'answered', version: 'v1.0.0' };
    const s = await setup({ health: () => Promise.resolve(health) });
    const a = await addAndSwitch(s, ORIGIN_A);
    s.vault.classification = { kind: 'sessionOnly', reason: 'insecure-backend' };
    s.active().held = 'tok-a1';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.service.view().notice).toBe('not-kept');
    expect(s.vault.secrets.has(a)).toBe(false);
    // Back to A under a hold; Check again writes the held sign-in.
    health = { kind: 'answered', version: 'v2.0.0' };
    await s.service.switchTo(null);
    await s.service.switchTo(a);
    expect(s.active().token()).toBeNull();
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    await tick();
    expect(s.vault.secrets.get(a)).toBe('tok-a1');
    expect(s.service.view().notice).not.toBe('revocation-unsent');
    health = { kind: 'answered', version: 'v1.0.0' };
    await s.service.switchTo(null);
    await s.service.switchTo(a);
    expect(s.active().token()).toBe('tok-a1');
    expect(s.service.view().notice).toBeNull();
    expect(s.revoked).toEqual([]);
  });

  // The #3046 follow-up review, 1: quit lands while a pasted operator-role
  // credential's first binding is written. It is not revoked by the left
  // window's end, as quit itself leaves it.
  it('a pasted operator credential whose binding is written at quit is not revoked', async () => {
    const log: string[] = [];
    const files = memoryFiles();
    let gated = false;
    let openWrite = (): void => undefined;
    const gate = new Promise<void>((resolve) => { openWrite = resolve; });
    const write = files.write.bind(files);
    files.write = (text) => (gated ? gate.then(() => write(text)) : write(text));
    const store = new ProfileStore(files);
    const factory = fakeFactory(log);
    const revoked: [string, string][] = [];
    let clock = 0;
    const service = new ProfilesService({
      store, vault: fakeVault(), hooks: new TeardownHooks(),
      createActivation: factory.create,
      probe: () => Promise.resolve('ok'),
      platform: 'linux',
      now: () => ++clock,
      log: (line) => log.push(`log: ${line}`),
      compat: { servers: ['v1.0.0'], override: false },
      desktopVersion: '0.0.0',
      readHealth: () => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' }),
      readSweepHealth: () => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' }),
      verifyStored: () => Promise.resolve({ kind: 'rejected' }),
      revokeStored: (origin, token) => { revoked.push([origin, token]); return Promise.resolve('ended'); },
    });
    await service.start();
    await service.swept;
    const added = await service.add(ORIGIN_A);
    if (!added.ok) throw new Error('add failed');
    expect(await service.switchTo(added.id)).toBe(true);
    const window = factory.made.at(-1);
    if (window === undefined) throw new Error('no activation');
    window.held = 'tok-script';
    window.account = OPERATOR;
    // The profile's first binding is a profiles.json write.
    gated = true;
    const pasting = service.keptCredential();
    await tick();
    const closing = service.close();
    await tick();
    openWrite();
    await Promise.all([pasting, closing]);
    await tick(20);
    expect(window.signedOut).toBe(false);
    expect(revoked).toEqual([]);
    expect(log.filter((line) => line.includes('ended at quit'))).toEqual([]);
  });

  // The #3046 follow-up review, 2: a credential restored from the vault was
  // made by an earlier run. Kept off in this one, it is not revoked at quit,
  // whether it came in pasted or from a sign-in.
  it.each([
    ['pasted in the earlier run', true],
    ['signed in in the earlier run', false],
  ] as const)('a credential restored from the vault and then kept off is not revoked at quit (%s)', async (_name, pasted) => {
    const first = await setup();
    const id = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-kept';
    first.active().account = ADA;
    if (pasted) expect(await first.service.keptCredential()).toBe(true);
    else expect(await first.service.signedIn(ADA)).toBe(true);
    expect(first.vault.secrets.get(id)).toBe('tok-kept');
    await first.service.close();
    const s = await setup({ vault: first.vault, files: first.files.text ?? undefined });
    const window = s.active();
    expect(window.token()).toBe('tok-kept');
    await s.service.setKeep(false);
    expect(s.vault.secrets.has(id)).toBe(false);
    await s.service.close();
    expect(window.signedOut).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(quitLines(s)).toEqual([]);
  });

  // The #3046 follow-up review, also: Keep ticked with its write pending at
  // quit. Quit judged it kept and did not revoke it, so what the write
  // stores stays for the next start rather than being deleted.
  it('Keep ticked with its write pending at quit: the sign-in stays kept and is not revoked', async () => {
    const s = await setup({ vault: fakeVault({ kind: 'temporarilyUnavailable' }) });
    const id = await addAndSwitch(s, ORIGIN_A);
    await s.service.setKeep(false);
    const window = s.active();
    window.held = 'tok-ada';
    await s.service.signedIn(ADA);
    s.vault.classification = { kind: 'protected' };
    let openPut = (): void => undefined;
    s.vault.putGate = new Promise<void>((resolve) => { openPut = resolve; });
    const keeping = s.service.setKeep(true);
    await tick();
    const closing = s.service.close();
    await tick();
    openPut();
    await Promise.all([keeping, closing]);
    await tick();
    expect(window.signedOut).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(s.vault.secrets.get(id)).toBe('tok-ada');
    // The next start restores it.
    const next = await setup({ vault: s.vault, files: s.files.text ?? undefined });
    expect(next.active().token()).toBe('tok-ada');
  });

  // PR #3070's security review, note 1: a sign-in of this run, kept, then
  // read back from the vault after a switch away and back, is still this
  // run's. Kept off, quit revokes it.
  it('a sign-in of this run read back from the vault, then kept off, is revoked at quit', async () => {
    const s = await setup();
    const a = await addAndSwitch(s, ORIGIN_A);
    s.active().held = 'tok-ada';
    expect(await s.service.signedIn(ADA)).toBe(true);
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    await s.service.switchTo(null);
    await s.service.switchTo(a);
    const window = s.active();
    expect(window.token()).toBe('tok-ada');
    await s.service.setKeep(false);
    expect(s.vault.secrets.has(a)).toBe(false);
    await s.service.close();
    expect(window.signedOut).toBe(true);
    expect(quitLines(s)).toEqual(['log: conch-desktop: a sign-in not kept was ended at quit: ended']);
  });

  // PR #3070's security review, note 3: the vault delete succeeds and the
  // profiles.json write then fails, so the profile stays, and so does the
  // notice it owes.
  it('a removal whose profiles.json write fails keeps the owed notice', async () => {
    const { s, a } = await unconfirmedOver();
    await s.service.switchTo(null);
    s.files.failWrite = true;
    expect(await s.service.remove(a)).toBe(false);
    s.files.failWrite = false;
    expect(s.store.get(a)).toBeDefined();
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
  });
});

// Issue #3023 (PR #3020's security review, finding 3, repros E3a and E3b):
// Keep ticked after an unkept sign-in, its write overtaken by a switch. The
// switch is not a decline: an entry this run could not read stays, and a
// readable one is ended at its own origin, or the person is told.
describe('a Keep write overtaken by a switch (issue #3023)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Put = ReturnType<FakeVault['put']>;
  const tick = (ms = 10): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));
  const noToken = (lines: readonly string[]): void => {
    for (const line of lines) for (const token of ['tok-old', 'tok-new']) expect(line).not.toContain(token);
  };

  // An earlier run kept tok-old. This run starts during a keyring outage, so
  // the entry is unread; the person signs in (tok-new), which the storage
  // default does not keep, and the unread entry is left.
  async function unreadEntry(options: Parameters<typeof setup>[0] = {}): Promise<{ readonly s: Setup; readonly a: string }> {
    const first = await setup();
    const a = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-old';
    expect(await first.service.signedIn(ADA)).toBe(true);
    expect(first.vault.secrets.get(a)).toBe('tok-old');
    first.vault.classification = { kind: 'temporarilyUnavailable' };
    const s = await setup({ ...options, vault: first.vault, files: first.files.text ?? undefined });
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await tick();
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    return { s, a };
  }

  // Holds the vault's writes until open is called; answer says what each
  // one does then (write runs the real put).
  function holdWrites(s: Setup, answer: (write: () => Put) => Put): { readonly open: () => void; readonly restore: () => void } {
    const realPut = s.vault.put.bind(s.vault);
    let open = (): void => undefined;
    const gate = new Promise<void>((resolve) => { open = resolve; });
    s.vault.put = (id, secret) => gate.then(() => answer(() => realPut(id, secret)));
    return { open: () => { open(); }, restore: () => { s.vault.put = realPut; } };
  }

  // As the real vault: a write takes the profile's turn when it is asked and
  // holds it until it answers, so every later get, put and remove waits
  // behind it. Only the first write is held, until open; answer says what
  // it does then. removeFirst, if given, answers the first remove instead.
  function holdTurn(s: Setup, answer: (write: () => Put) => Put, removeFirst?: () => ReturnType<FakeVault['remove']>): { readonly open: () => void } {
    const realPut = s.vault.put.bind(s.vault);
    const realGet = s.vault.get.bind(s.vault);
    const realRemove = s.vault.remove.bind(s.vault);
    const tails = new Map<string, Promise<unknown>>();
    const serial = <T>(id: string, op: () => Promise<T>): Promise<T> => {
      const run = (tails.get(id) ?? Promise.resolve()).then(op);
      tails.set(id, run.catch(() => undefined));
      return run;
    };
    let open = (): void => undefined;
    let gate: Promise<void> | null = new Promise<void>((resolve) => { open = resolve; });
    let firstRemove = removeFirst;
    s.vault.put = (id, secret) => serial(id, async () => {
      const held = gate;
      gate = null;
      if (held === null) return realPut(id, secret);
      await held;
      return answer(() => realPut(id, secret));
    });
    s.vault.get = (id) => serial(id, () => realGet(id));
    s.vault.remove = (id) => serial(id, () => {
      const first = firstRemove;
      firstRemove = undefined;
      return first === undefined ? realRemove(id) : first();
    });
    return { open: () => { open(); } };
  }

  // Ticks Keep, and switches away before its write answers.
  async function overtakenKeep(s: Setup, answer: (write: () => Put) => Put): Promise<void> {
    const held = holdWrites(s, answer);
    const keeping = s.service.setKeep(true);
    await tick();
    expect(await s.service.switchTo(null)).toBe(true);
    held.open();
    await keeping;
    await tick(50);
    held.restore();
  }

  // E3a: the write stores nothing, so the entry is still the earlier run's,
  // unread. Nothing deletes it, nothing is sent, and the next start finds it.
  const outages: readonly (readonly [string, () => Put])[] = [
    ['the keyring did not answer', () => Promise.resolve({ kind: 'temporarilyUnavailable' })],
    ['no keyring', () => Promise.resolve({ kind: 'sessionOnly', reason: 'no-keyring' })],
  ];
  it.each(outages)('during an outage (%s), the unread entry stays', async (_name, outage) => {
    const { s, a } = await unreadEntry();
    await overtakenKeep(s, () => outage());
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    expect(s.revoked).toEqual([]);
    noToken(s.log);
    // The sign-in held in memory is still this run's.
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.active().token()).toBe('tok-new');
    // The next start, with the keyring back, restores the earlier sign-in.
    s.vault.classification = { kind: 'protected' };
    const next = await setup({ vault: s.vault, files: s.files.text ?? undefined });
    expect(next.active().token()).toBe('tok-old');
  });

  // E3b: the keyring is back and the entry is readable. A write that stores
  // replaces the earlier run's sign-in, which #put ends at its own origin
  // (or the profile shows revocation-unsent), and the overtaken branch
  // deletes this run's. A write that answers within the bound without
  // storing (the vault's failed leaves the entry intact, as does a rejected
  // one) wrote nothing: the profile stays on #unread and the entry this run
  // never read stays, unsent nothing (issue #3096; before it, failed took the
  // profile off #unread and the entry was read and deleted).
  const outcomes: readonly (readonly [string, Parameters<typeof setup>[0], () => Put, string | null, [string, string][], string | null])[] = [
    ['the write stores: revoked at its own origin', {}, () => Promise.resolve({ kind: 'stored' }), null, [[ORIGIN_A, 'tok-old']], null],
    ['the write stores, the revocation could not be sent: the person is told', { revoke: () => Promise.resolve('unsent') }, () => Promise.resolve({ kind: 'stored' }), null, [[ORIGIN_A, 'tok-old']], 'revocation-unsent'],
    ['the write answers failed: the unread entry stays', {}, () => Promise.resolve({ kind: 'failed' }), 'tok-old', [], null],
    ['the write is rejected: the unread entry stays', {}, () => Promise.reject(new Error('write failed')), 'tok-old', [], null],
  ];
  it.each(outcomes)('with a readable older entry, %s', async (_name, options, answer, entry, revoked, notice) => {
    const { s, a } = await unreadEntry(options);
    s.vault.classification = { kind: 'protected' };
    // A write that stores runs the real put, so the entry holds tok-new.
    await overtakenKeep(s, (write) => answer().then((r) => (r.kind === 'stored' ? write() : r)));
    expect(s.vault.secrets.get(a) ?? null).toBe(entry);
    expect(s.revoked).toEqual(revoked);
    noToken(s.log);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.active().token()).toBe('tok-new');
    expect(s.service.view().notice).toBe(notice);
  });

  // PR #3094's review, should-fix 1: the keep write answers that the
  // keyring is out, and a Check again issued while it was on its way writes
  // the same held sign-in behind it. That later write owns the entry and
  // what the profile keeps: stored, the sign-in is kept and shown so, and
  // the earlier run's sign-in it replaced is ended (#put); refused, it
  // stays held, not declined, and the earlier entry stays.
  const later: readonly (readonly [string, boolean, string, [string, string][], string, boolean])[] = [
    ['stores', true, 'tok-new', [[ORIGIN_A, 'tok-old']], 'kept', false],
    ['is refused too', false, 'tok-old', [], 'this-run', false],
  ];
  it.each(later)('a Check again write behind the overtaken keep write %s', async (_name, keyringBack, entry, revoked, signIn, declined) => {
    const { s, a } = await unreadEntry();
    const held = holdTurn(s, () => Promise.resolve({ kind: 'temporarilyUnavailable' }));
    const keeping = s.service.setKeep(true);
    await tick(5);
    if (keyringBack) s.vault.classification = { kind: 'protected' };
    else s.vault.classify = () => Promise.resolve({ kind: 'protected' });
    const retrying = s.service.retry();
    await tick(5);
    expect(await s.service.switchTo(null)).toBe(true);
    held.open();
    await Promise.all([keeping, retrying]);
    await tick(50);
    expect(s.vault.secrets.get(a)).toBe(entry);
    expect(s.revoked).toEqual(revoked);
    expect(await s.service.switchTo(a)).toBe(true);
    const view = s.service.view();
    expect(view.declined).toBe(declined);
    expect(view.profiles.find((p) => p.id === a)?.signIn).toBe(signIn);
    expect(s.active().token()).toBe('tok-new');
    noToken(s.log);
  });

  // PR #3094's review, ruling 1 (a write cut off at the vault bound) is
  // issue #3096: see 'a cut-off Keep write follows its own answer' below.

  // PR #3094's review, follow-up 5: the decline's own delete fails; the
  // delete that follows the keep write takes the entry out.
  it('ticked then unticked, the decline’s delete failing: the delete after the write takes the entry out', async () => {
    const { s, a } = await unreadEntry();
    const held = holdTurn(s, (write) => write(), () => Promise.resolve({ kind: 'failed' }));
    const keeping = s.service.setKeep(true);
    await tick();
    const off = s.service.setKeep(false);
    await tick();
    held.open();
    await Promise.all([keeping, off]);
    await tick(50);
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log);
  });

  // PR #3094's re-review: the same, with a switch away before the write
  // answers. The switch clears the decline, so the write's answer takes the
  // overtaken branch; the failed delete is not a write, so that branch
  // still reads and deletes behind it, and quit ends this run's sign-in.
  const declinedThenLeft: readonly (readonly [string, boolean])[] = [
    ['the keyring out', false],
    ['the write storing', true],
  ];
  it.each(declinedThenLeft)('ticked, unticked, then a switch, the decline’s delete failing, %s: the entry is deleted and the sign-in ended at quit', async (_name, keyringBack) => {
    const { s, a } = await unreadEntry();
    if (keyringBack) s.vault.classification = { kind: 'protected' };
    const held = holdTurn(s, (write) => write(), () => Promise.resolve({ kind: 'failed' }));
    const keeping = s.service.setKeep(true);
    await tick();
    const off = s.service.setKeep(false);
    await tick();
    expect(await s.service.switchTo(null)).toBe(true);
    held.open();
    await Promise.all([keeping, off]);
    await tick(50);
    expect(s.vault.secrets.has(a)).toBe(false);
    await s.service.close();
    expect(s.revoked).toContainEqual([ORIGIN_A, 'tok-new']);
    noToken(s.log);
  });

  // Unchanged: ticked then unticked while the write is on its way is an
  // explicit decline, which deletes the unread entry and says its
  // revocation was not sent.
  it('ticked then unticked during an outage: the decline deletes the unread entry and reports it', async () => {
    const { s, a } = await unreadEntry();
    const held = holdWrites(s, (write) => write());
    const keeping = s.service.setKeep(true);
    await tick();
    const off = s.service.setKeep(false);
    held.open();
    await Promise.all([keeping, off]);
    await tick(50);
    held.restore();
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.revoked).toEqual([]);
    expect(s.service.view().notice).toBe('revocation-unsent');
    noToken(s.log);
  });
});

// Issue #3096 (PR #3094's security review, ruling 1 and follow-ups 3, 4 and
// 6): a Keep write cut off at the vault bound and overtaken by a switch
// deletes the earlier entry only if its own late answer says it stored;
// #dropUnkept's unawaited branch owes revocation-unconfirmed; quit during
// the overtaken path ends the held sign-in; and the log names the cause.
describe('a cut-off Keep write follows its own answer (issue #3096)', () => {
  type Setup = Awaited<ReturnType<typeof setup>>;
  type Put = ReturnType<FakeVault['put']>;
  const tick = (ms = 10): Promise<void> => new Promise((resolve) => setTimeout(resolve, ms));
  const TOKENS = ['tok-old', 'tok-new', 'tok-op', 'tok-later'];
  // An operator of the account the profile is bound to (ADA).
  const ADA_OPERATOR = { ...ADA, lasting: false, operator: 'kept' } satisfies Account;
  const noToken = (lines: readonly string[]): void => {
    for (const line of lines) for (const token of TOKENS) expect(line).not.toContain(token);
  };

  // An earlier run kept tok-old. This run starts during a keyring outage, so
  // the entry is unread, and signs in as tok-new, held in memory, unkept.
  async function unreadEntry(options: Parameters<typeof setup>[0] = {}): Promise<{ readonly s: Setup; readonly a: string }> {
    const first = await setup();
    const a = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-old';
    expect(await first.service.signedIn(ADA)).toBe(true);
    first.vault.classification = { kind: 'temporarilyUnavailable' };
    const s = await setup({ ...options, vault: first.vault, files: first.files.text ?? undefined });
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await tick();
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    return { s, a };
  }

  // An earlier run kept tok-old; this run could not decrypt it at start (so
  // it is read, not unread) and now can. revoke answers per call, in order.
  async function readEntry(revokes: readonly ('ended' | 'unconfirmed')[]): Promise<{ readonly s: Setup; readonly a: string }> {
    const first = await setup();
    const a = await addAndSwitch(first, ORIGIN_A);
    first.active().held = 'tok-old';
    expect(await first.service.signedIn(ADA)).toBe(true);
    first.vault.unusable.add(a);
    let calls = 0;
    const revoke = (): Promise<'ended' | 'unconfirmed'> => Promise.resolve(revokes[Math.min(calls++, revokes.length - 1)] ?? 'ended');
    const s = await setup({ vault: first.vault, files: first.files.text ?? undefined, revoke });
    expect(s.active().token()).toBeNull();
    s.vault.unusable.delete(a);
    return { s, a };
  }

  // Holds every write until open (not in the profile's turn); answer says
  // what each does then.
  function holdWrites(s: Setup, answer: (write: () => Put) => Put): { readonly open: () => void } {
    const realPut = s.vault.put.bind(s.vault);
    let open = (): void => undefined;
    const gate = new Promise<void>((resolve) => { open = resolve; });
    s.vault.put = (id, secret) => gate.then(() => answer(() => realPut(id, secret)));
    return { open: () => { open(); } };
  }

  // Ticks Keep with the write held past the vault bound (40 ms), switches
  // away, and lets setKeep return: the write was cut off.
  async function cutOff(s: Setup, answer: (write: () => Put) => Put): Promise<{ readonly open: () => void }> {
    const held = holdWrites(s, answer);
    const keeping = s.service.setKeep(true);
    await tick(5);
    expect(await s.service.switchTo(null)).toBe(true);
    await keeping;
    return held;
  }

  // The write's late answer decides. Stored: the entry is this run's and
  // comes out; tok-old, which it replaced after #put's bound, is reported
  // unsent (#3002). Stored nothing: the earlier run's entry stays, nothing
  // is reported, and the next start restores it. Never answered before
  // quit: nothing is deleted or reported. Quit ends this run's sign-in,
  // which main chose not to keep, in every case.
  const late: readonly (readonly [string, boolean, ((write: () => Put) => Put) | null, string | null, string | null, boolean])[] = [
    ['lands later and stores', true, (write) => write(), null, 'revocation-unsent', false],
    ['lands later storing nothing (keyring out)', false, () => Promise.resolve({ kind: 'temporarilyUnavailable' }), 'tok-old', null, true],
    ['lands later failed, keyring back', true, () => Promise.resolve({ kind: 'failed' }), 'tok-old', null, true],
    ['never lands before quit', false, null, 'tok-old', null, false],
  ];
  it.each(late)('a cut-off write that %s', async (_name, keyringBack, answer, entry, notice, restoresOld) => {
    const { s, a } = await unreadEntry({ vaultBoundMs: 40 });
    if (keyringBack) s.vault.classification = { kind: 'protected' };
    const held = await cutOff(s, answer ?? (() => new Promise<never>(() => undefined)));
    // Cut off: nothing has reached the entry yet, and nothing is deleted.
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    if (answer !== null) held.open();
    await tick(150);
    expect(s.vault.secrets.get(a) ?? null).toBe(entry);
    expect(s.revoked).toEqual([]);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.active().token()).toBe('tok-new');
    expect(s.service.view().notice).toBe(notice);
    // tok-new is in the window again: quit signs it out there.
    const window = s.active();
    await s.service.close();
    expect(window.signedOut).toBe(true);
    noToken(s.log);
    if (!restoresOld) return;
    s.vault.classification = { kind: 'protected' };
    const next = await setup({ vault: s.vault, files: s.files.text ?? undefined });
    expect(next.active().token()).toBe('tok-old');
  });

  // An operator's kept sign-in whose seal is cut off at the bound: the
  // credential is ended either way, and the delete follows the seal's own
  // answer. Stored nothing: the earlier run's unread entry stays, and
  // nothing is sent. Stored: the entry comes out, read first, so the seal's
  // own credential (already ended by its window) is revoked once more, at
  // its own origin.
  const operatorSeal: readonly (readonly [string, (write: () => Put) => Put, string | null, [string, string][]])[] = [
    ['lands later storing nothing: the unread entry stays', () => Promise.resolve({ kind: 'temporarilyUnavailable' }), 'tok-old', []],
    ['lands later and stores: the entry comes out', (write) => write(), null, [[ORIGIN_A, 'tok-op']]],
  ];
  it.each(operatorSeal)('an operator seal cut off at the bound that %s', async (_name, answer, entry, revoked) => {
    const { s, a } = await unreadEntry({ vaultBoundMs: 40 });
    // The keyring is back for the classification; the entry is still unread.
    s.vault.classification = { kind: 'protected' };
    await s.service.retry();
    expect(await s.service.operatorKeepAvailable()).toBe(true);
    const held = holdWrites(s, answer);
    s.active().held = 'tok-op';
    const signing = s.service.signedIn(ADA_OPERATOR, undefined, 'requested');
    await tick(80);
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    held.open();
    expect(await signing).toEqual({ keepFailure: 'ended' });
    await tick(150);
    expect(s.vault.secrets.get(a) ?? null).toBe(entry);
    expect(s.revoked).toEqual(revoked);
    noToken(s.log);
  });

  // A later write kept on the profile while the cut-off write (a member's
  // Keep, overtaken by a switch, or an operator's seal) is still out: that
  // later write owns the entry, so the delete that follows the first
  // write's answer is not issued, and what the later one stored stays. Every
  // write is held until both are out; the first stores nothing, the later
  // one stores.
  const laterOwner: readonly (readonly [string, (s: Setup) => Promise<void>, string])[] = [
    ['a member’s overtaken Keep, then Keep ticked again back in its window', async (s) => {
      const id = s.active().spec.profile?.id ?? null;
      const keeping = s.service.setKeep(true);
      await tick(5);
      expect(await s.service.switchTo(null)).toBe(true);
      await keeping;
      expect(await s.service.switchTo(id)).toBe(true);
      expect(s.active().token()).toBe('tok-new');
      await s.service.setKeep(true);
    }, 'tok-new'],
    ['an operator’s seal, then a member’s sign-in with Keep', async (s) => {
      await s.service.retry();
      expect(await s.service.operatorKeepAvailable()).toBe(true);
      s.active().held = 'tok-op';
      expect(await s.service.signedIn(ADA_OPERATOR, undefined, 'requested')).toEqual({ keepFailure: 'ended' });
      await s.service.setKeep(true);
      s.active().held = 'tok-later';
      expect(await s.service.signedIn(ADA)).toBe(true);
    }, 'tok-later'],
    // PR #3118's review: the member's sign-in with Keep comes while the
    // seal is still out, before its result reaches saveOperator, and the
    // window is left before either answers.
    ['an operator’s seal still out, a member’s sign-in with Keep in the same window, then a switch', async (s) => {
      await s.service.retry();
      expect(await s.service.operatorKeepAvailable()).toBe(true);
      s.active().held = 'tok-op';
      const sealing = s.service.signedIn(ADA_OPERATOR, undefined, 'requested');
      await tick(5);
      await s.service.setKeep(true);
      s.active().held = 'tok-later';
      const member = s.service.signedIn(ADA);
      await tick(5);
      expect(await s.service.switchTo(null)).toBe(true);
      await Promise.all([sealing, member]);
    }, 'tok-later'],
  ];
  it.each(laterOwner)('the cut-off write of %s: the later write keeps the entry', async (_name, act, kept) => {
    const { s, a } = await unreadEntry({ vaultBoundMs: 40 });
    s.vault.classification = { kind: 'protected' };
    let writes = 0;
    const held = holdWrites(s, (write) => (writes++ === 0 ? Promise.resolve({ kind: 'failed' }) : write()));
    await act(s);
    held.open();
    await tick(150);
    expect(s.vault.secrets.get(a)).toBe(kept);
    noToken(s.log);
  });

  // Each caller of dropUnkept that does not wait for its report: a revoke
  // of the entry's credential that is not confirmed ended shows
  // revocation-unconfirmed on the profile, as a write-over's does (#3033).
  const callers: readonly (readonly [string, (s: Setup) => Promise<void>])[] = [
    ['keep turned off while the sign-in is in the window (setKeep)', async (s) => {
      const held = holdWrites(s, () => Promise.resolve({ kind: 'failed' }));
      s.active().held = 'tok-new';
      const signing = s.service.signedIn(ADA);
      await tick();
      await s.service.setKeep(false);
      held.open();
      await signing;
    }],
    ['keep turned off while the sign-in is held in memory (setKeep)', async (s) => {
      s.vault.put = () => Promise.resolve({ kind: 'failed' });
      s.active().held = 'tok-new';
      expect(await s.service.signedIn(ADA)).toBe(true);
      await s.service.setKeep(false);
    }],
    ['a sign-in not kept, as declined before it (keepInMemory)', async (s) => {
      await s.service.setKeep(false);
      s.active().held = 'tok-new';
      expect(await s.service.signedIn(ADA)).toBe(true);
    }],
    ['an operator seal that failed (saveOperator)', async (s) => {
      expect(await s.service.operatorKeepAvailable()).toBe(true);
      s.vault.put = () => Promise.resolve({ kind: 'failed' });
      s.active().held = 'tok-op';
      expect(await s.service.signedIn(ADA_OPERATOR, undefined, 'requested')).toEqual({ keepFailure: 'ended' });
    }],
  ];
  it.each(callers)('an unconfirmed revoke of the entry: %s', async (_name, act) => {
    const { s, a } = await readEntry(['unconfirmed']);
    await act(s);
    await tick(50);
    expect(s.revoked).toContainEqual([ORIGIN_A, 'tok-old']);
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.service.view().notice).toBe('revocation-unconfirmed');
    noToken(s.log);
  });

  // The overtaken branch (a switch): the earlier entry survived a decline
  // whose delete failed, and is read again behind the keep write. A revoke
  // not confirmed ended owes revocation-unconfirmed; an entry that cannot be
  // read again is reported unsent, and the log says a switch, not that
  // keeping was turned off.
  const overtaken: readonly (readonly [string, boolean, string, string])[] = [
    ['an unconfirmed revoke', true, 'revocation-unconfirmed', 'log: conch-desktop: a replaced saved sign-in was not confirmed ended at its server'],
    ['an entry that cannot be read again', false, 'revocation-unsent', 'log: conch-desktop: a saved sign-in that could not be read again was deleted when the window was switched before keeping it finished, without telling the server'],
  ];
  it.each(overtaken)('a Keep write overtaken by a switch, with %s', async (_name, keyring, notice, line) => {
    const { s, a } = await readEntry(['ended', 'unconfirmed']);
    s.vault.removeFails = true;
    await s.service.setKeep(false);
    s.active().held = 'tok-new';
    expect(await s.service.signedIn(ADA)).toBe(true);
    await tick();
    expect(s.vault.secrets.get(a)).toBe('tok-old');
    s.vault.removeFails = false;
    if (!keyring) s.vault.classification = { kind: 'temporarilyUnavailable' };
    const held = holdWrites(s, () => Promise.resolve({ kind: keyring ? 'failed' : 'temporarilyUnavailable' }));
    const keeping = s.service.setKeep(true);
    await tick();
    expect(await s.service.switchTo(null)).toBe(true);
    held.open();
    await keeping;
    await tick(50);
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.log).toContain(line);
    expect(s.log.filter((l) => l.includes('when keeping was turned off'))).toEqual([]);
    expect(await s.service.switchTo(a)).toBe(true);
    expect(s.service.view().notice).toBe(notice);
    noToken(s.log);
  });

  // Quit during the overtaken path ends the held sign-in, whose entry main
  // is deleting or will delete once the write answers: never neither.
  const quits: readonly (readonly [string, (s: Setup) => Promise<void>])[] = [
    ['its delete still out', async (s) => {
      s.vault.removeHangs = true;
      const held = holdWrites(s, (write) => write());
      const keeping = s.service.setKeep(true);
      await tick();
      expect(await s.service.switchTo(null)).toBe(true);
      held.open();
      await keeping;
    }],
    ['the cut-off write still out', async (s) => {
      await cutOff(s, (write) => write());
    }],
  ];
  it.each(quits)('quit with %s ends the held sign-in', async (_name, act) => {
    const { s } = await unreadEntry({ vaultBoundMs: 40 });
    s.vault.classification = { kind: 'protected' };
    await act(s);
    await s.service.close();
    expect(s.revoked).toContainEqual([ORIGIN_A, 'tok-new']);
    noToken(s.log);
  });
});
