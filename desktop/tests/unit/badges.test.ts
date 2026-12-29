// The rail's badges for servers not in force (issue #2727): the reduction,
// the reads, the poller's schedule on a fake clock, and the profiles
// service's rules for who is polled and what the view carries.
import { describe, expect, it, vi } from 'vitest';

import { BadgePoller, countsReader, reduceCounts, type BadgePoll, type BadgeView, type CountsAnswer } from '../../main/profiles/badges.ts';
import type { HealthResult } from '../../main/compat.ts';
import { serverNoticeHooks, serverNoticeOpener, ServerNotices, type NotificationLike, type NotificationOptions } from '../../main/notifications.ts';
import { TeardownHooks } from '../../main/profiles/hooks.ts';
import { ProfilesService, type StoredCheck } from '../../main/profiles/service.ts';
import { ProfileStore } from '../../main/profiles/store.ts';
import type { Account } from '../../main/profiles/switch.ts';
import type { ListApprovalsResponseV1 } from '../../../web/src/schema/approval.ts';
import type { ListDMConversationsResponseV1 } from '../../../web/src/schema/generated.ts';
import type { ListReadStateResponseV1 } from '../../../web/src/schema/readstate.ts';
import { fakeFactory, fakeVault, memoryFiles, ORIGIN_A, ORIGIN_B, type FakeVault, type MemoryFiles } from './profiles-support.ts';

const readState = (...unread: number[]): ListReadStateResponseV1 => ({
  read_state: unread.map((n, i) => ({ schema: 'conch.read_state.v1', channel_id: i + 1, last_read_id: 0, unread: n })),
});

const dms = (...unread: number[]): ListDMConversationsResponseV1 => ({
  conversations: unread.map((n, i) => ({ schema: 'conch.dm_conversation.v1', id: i + 1, participant_ids: [7, 9], peer_id: 9, state: 'open', revision: 1, last_message_id: 1, last_read_id: 0, unread: n })),
});

const approval = (id: number, requester: number) => ({
  id,
  requester_id: requester,
  channel_id: 1,
  title: `secret approval title ${String(id)}`,
  body: 'secret approval body',
  options: [{ id: 'approve', label: 'Approve', kind: 'approve' }, { id: 'reject', label: 'Reject', kind: 'reject' }],
  deadline: '2026-07-14T18:00:00.000Z',
  quorum: 1,
  state: 'pending',
  created_at: '2026-07-14T12:00:00.000Z',
});

const approvals = (list: ReturnType<typeof approval>[], readOnly?: number[]): ListApprovalsResponseV1 =>
  ({ approvals: list, ...(readOnly === undefined ? {} : { read_only: readOnly }) }) as unknown as ListApprovalsResponseV1;

describe('reduceCounts', () => {
  const rows: readonly [string, ListReadStateResponseV1, ListDMConversationsResponseV1, ListApprovalsResponseV1, { unread: boolean; decisions: number }][] = [
    ['nothing anywhere', readState(0, 0), dms(0), approvals([]), { unread: false, decisions: 0 }],
    ['a channel unread', readState(0, 3), dms(), approvals([]), { unread: true, decisions: 0 }],
    ['a DM unread', readState(0), dms(0, 1), approvals([]), { unread: true, decisions: 0 }],
    ['decidable approvals: all open ones', readState(), dms(), approvals([approval(1, 2), approval(2, 3)]), { unread: false, decisions: 2 }],
    ['less read_only (#2689)', readState(), dms(), approvals([approval(1, 2), approval(2, 3)], [2]), { unread: false, decisions: 1 }],
    ['less those the viewer requested (#2689)', readState(), dms(), approvals([approval(1, 7), approval(2, 3)]), { unread: false, decisions: 1 }],
    ['all read_only', readState(1), dms(), approvals([approval(1, 2)], [1]), { unread: true, decisions: 0 }],
  ];
  it.each(rows)('%s', (_name, rs, dm, ap, want) => {
    expect(reduceCounts(rs, dm, ap, 7)).toEqual(want);
  });
});

describe('countsReader', () => {
  type Reply = { status: number; body?: unknown };
  const fetchOf = (replies: Record<string, Reply>, seen: { url: string; auth: string | null }[]): typeof globalThis.fetch =>
    (input: string | URL | Request, init?: RequestInit) => {
      const url = input instanceof Request ? input.url : input.toString();
      seen.push({ url, auth: new Headers(init?.headers).get('authorization') });
      const path = new URL(url).pathname;
      const reply = replies[path] ?? { status: 404 };
      return Promise.resolve(new Response(reply.body === undefined ? null : JSON.stringify(reply.body), { status: reply.status, headers: { 'content-type': 'application/json' } }));
    };

  const ok: Record<string, Reply> = {
    '/v1/read-state': { status: 200, body: readState(0, 2) },
    '/v1/dms': { status: 200, body: dms(0) },
    '/v1/approvals': { status: 200, body: approvals([approval(1, 2), approval(2, 7)]) },
  };

  it('asks the profile’s own origin, with its credential, and gives only the counts', async () => {
    const seen: { url: string; auth: string | null }[] = [];
    const answer = await countsReader({ fetch: fetchOf(ok, seen) })(ORIGIN_A, 'tok-ada', 7);
    expect(answer).toEqual({ kind: 'counts', counts: { unread: true, decisions: 1 } });
    expect(seen.map((s) => s.url).sort()).toEqual([`${ORIGIN_A}/v1/approvals`, `${ORIGIN_A}/v1/dms`, `${ORIGIN_A}/v1/read-state`]);
    expect(seen.every((s) => s.auth === 'Bearer tok-ada')).toBe(true);
    expect(JSON.stringify(answer)).not.toMatch(/secret approval title|tok-ada/);
  });

  it('says unauthorized on a 401 from any of the reads', async () => {
    const answer = await countsReader({ fetch: fetchOf({ ...ok, '/v1/dms': { status: 401 } }, []) })(ORIGIN_A, 'tok-ada', 7);
    expect(answer).toEqual({ kind: 'unauthorized' });
  });

  it('says unreachable when there is no usable answer', async () => {
    const down: typeof globalThis.fetch = () => Promise.reject(new TypeError('fetch failed'));
    expect(await countsReader({ fetch: down })(ORIGIN_A, 'tok', 7)).toEqual({ kind: 'unreachable' });
    expect(await countsReader({ fetch: fetchOf({ ...ok, '/v1/read-state': { status: 503 } }, []) })(ORIGIN_A, 'tok', 7)).toEqual({ kind: 'unreachable' });
    // A document this app does not understand is not an answer either.
    expect(await countsReader({ fetch: fetchOf({ ...ok, '/v1/dms': { status: 200, body: { nope: true } } }, []) })(ORIGIN_A, 'tok', 7)).toEqual({ kind: 'unreachable' });
  });

  it('counts no decisions when the approvals list is refused (403)', async () => {
    const answer = await countsReader({ fetch: fetchOf({ ...ok, '/v1/approvals': { status: 403 } }, []) })(ORIGIN_A, 'tok', 7);
    expect(answer).toEqual({ kind: 'counts', counts: { unread: true, decisions: 0 } });
  });

  it('bounds each request in time', async () => {
    const hang: typeof globalThis.fetch = (_input, init) =>
      new Promise((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => {
          reject(new DOMException('timed out', 'TimeoutError'));
        });
      });
    expect(await countsReader({ fetch: hang, timeoutMs: 20 })(ORIGIN_A, 'tok', 7)).toEqual({ kind: 'unreachable' });
  });
});

// A fake clock: timers run in due order when the test advances it.
function fakeClock() {
  let now = 0;
  let seq = 0;
  const timers = new Map<number, { at: number; fn: () => void }>();
  return {
    now: () => now,
    after: (fn: () => void, ms: number) => {
      const id = ++seq;
      timers.set(id, { at: now + ms, fn });
      return () => {
        timers.delete(id);
      };
    },
    async advance(ms: number): Promise<void> {
      const end = now + ms;
      for (let fired = 0; ; fired++) {
        // A schedule that re-arms at once for ever is a bug, not a test.
        if (fired > 10_000) throw new Error('timers never settle');
        await flush();
        const next = [...timers.entries()].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at || a[0] - b[0])[0];
        if (next === undefined) break;
        timers.delete(next[0]);
        now = Math.max(now, next[1].at);
        next[1].fn();
      }
      now = end;
      await flush();
    },
  };
}

async function flush(): Promise<void> {
  for (let i = 0; i < 10; i++) await Promise.resolve();
}

function poller(options: { targets?: string[]; visible?: boolean; random?: number; answer?: (id: string) => Promise<BadgePoll>; enabled?: boolean } = {}) {
  const clock = fakeClock();
  const polls: { id: string; at: number }[] = [];
  const state = { targets: options.targets ?? ['b'], visible: options.visible ?? true, enabled: options.enabled ?? true, paused: false, random: options.random ?? 0.5 };
  const p = new BadgePoller({
    targets: () => state.targets,
    poll: (id) => {
      polls.push({ id, at: clock.now() });
      return options.answer?.(id) ?? Promise.resolve({ kind: 'counts', counts: { unread: true, decisions: 2 } });
    },
    enabled: () => state.enabled,
    visible: () => state.visible,
    paused: () => state.paused,
    now: clock.now,
    random: () => state.random,
    after: clock.after,
  });
  return { p, clock, polls, state };
}

describe('BadgePoller: cadence', () => {
  it.each([
    ['visible', true, 60_000],
    ['hidden or in the tray', false, 300_000],
  ] as const)('polls every interval while %s', async (_name, visible, every) => {
    const { p, clock, polls } = poller({ visible });
    p.start();
    await clock.advance(0);
    expect(polls.map((x) => x.at)).toEqual([0]);
    await clock.advance(every * 3);
    expect(polls.map((x) => x.at)).toEqual([0, every, every * 2, every * 3]);
  });

  it.each([0, 0.25, 0.5, 0.75, 0.999])('keeps the jitter within ±20%% (random %s)', async (random) => {
    const { p, clock, polls } = poller({ random });
    p.start();
    await clock.advance(10 * 60_000);
    const gaps = polls.slice(1).map((x, i) => x.at - (polls[i]?.at ?? 0));
    expect(gaps.length).toBeGreaterThan(5);
    for (const gap of gaps) {
      expect(gap).toBeGreaterThanOrEqual(48_000);
      expect(gap).toBeLessThanOrEqual(72_000);
    }
  });

  it('has at most two profiles in flight', async () => {
    const pending: (() => void)[] = [];
    const { p, clock, polls } = poller({
      targets: ['a', 'b', 'c', 'd'],
      answer: () =>
        new Promise((resolve) => {
          pending.push(() => {
            resolve({ kind: 'counts', counts: { unread: false, decisions: 0 } });
          });
        }),
    });
    p.start();
    await clock.advance(0);
    expect(polls.map((x) => x.id)).toEqual(['a', 'b']);
    expect(p.inFlight).toBe(2);
    await clock.advance(5_000);
    expect(polls).toHaveLength(2);
    pending.shift()?.();
    await clock.advance(0);
    expect(polls.map((x) => x.id)).toEqual(['a', 'b', 'c']);
    expect(p.inFlight).toBe(2);
  });
});

describe('BadgePoller: pause', () => {
  it.each([
    ['suspend and resume', (p: BadgePoller) => { p.suspend(); }, (p: BadgePoller) => { p.resume(); }],
    ['lock and unlock', (p: BadgePoller) => { p.lock(); }, (p: BadgePoller) => { p.unlock(); }],
  ] as const)('polls nothing between %s, then once at once', async (_name, pause, go) => {
    const { p, clock, polls } = poller();
    p.start();
    await clock.advance(0);
    pause(p);
    await clock.advance(30 * 60_000);
    expect(polls).toHaveLength(1);
    go(p);
    await clock.advance(0);
    expect(polls.map((x) => x.at)).toEqual([0, 30 * 60_000]);
  });

  it('follows the lifecycle rules’ lock and sleep, and polls once when they end', async () => {
    const { p, clock, polls, state } = poller();
    p.start();
    await clock.advance(0);
    state.paused = true;
    await clock.advance(10 * 60_000);
    expect(polls).toHaveLength(1);
    state.paused = false;
    await clock.advance(5_000);
    expect(polls).toHaveLength(2);
    expect(polls[1]?.at).toBeLessThanOrEqual(10 * 60_000 + 5_000);
  });
});

describe('BadgePoller: results', () => {
  it('backs off an unreachable server up to 5 min, and shows it unreachable', async () => {
    const { p, clock, polls } = poller({ answer: () => Promise.resolve({ kind: 'unreachable' }) });
    p.start();
    await clock.advance(30 * 60_000);
    const gaps = polls.slice(1).map((x, i) => x.at - (polls[i]?.at ?? 0));
    expect(gaps.slice(0, 3)).toEqual([120_000, 240_000, 300_000]);
    expect(Math.max(...gaps)).toBe(300_000);
    expect(p.view('b')).toEqual({ counts: null, unreachable: true });
  });

  it('stops polling a profile whose sign-in ended (401) and drops its badge', async () => {
    const { p, clock, polls, state } = poller({ answer: () => Promise.resolve({ kind: 'ended' }) });
    p.start();
    await clock.advance(0);
    state.targets = [];
    await clock.advance(10 * 60_000);
    expect(polls).toHaveLength(1);
    expect(p.view('b')).toBeNull();
  });

  it('turned off, polls nothing and clears every badge at once; on again, polls at once', async () => {
    const { p, clock, polls, state } = poller();
    p.start();
    await clock.advance(0);
    expect(p.view('b')).toEqual({ counts: { unread: true, decisions: 2 }, unreachable: false });
    state.enabled = false;
    p.settingsChanged();
    expect(p.view('b')).toBeNull();
    await clock.advance(30 * 60_000);
    expect(polls).toHaveLength(1);
    state.enabled = true;
    p.settingsChanged();
    await clock.advance(0);
    expect(polls).toHaveLength(2);
  });

  it('drops a poll that a switch to its profile overtook, and its badge at once', async () => {
    let release: (() => void) | null = null;
    const { p, clock, state } = poller({
      answer: () =>
        new Promise((resolve) => {
          release = () => {
            resolve({ kind: 'counts', counts: { unread: true, decisions: 5 } });
          };
        }),
    });
    p.start();
    await clock.advance(0);
    // The profile becomes the one in force while its poll is out.
    p.activated('b');
    state.targets = [];
    (release as (() => void) | null)?.();
    await clock.advance(0);
    expect(p.view('b')).toBeNull();
    expect(p.inFlight).toBe(0);
  });

  it('never polls a profile that is not a target (the one in force is never one)', async () => {
    const { p, clock, polls } = poller({ targets: [] });
    p.start();
    await clock.advance(30 * 60_000);
    expect(polls).toHaveLength(0);
  });
});

// The profiles service's side: who is polled, the gate, the 401 rule and
// the view.
const ADA: Account = { id: 7, name: 'ada', lasting: true, guest: false };
const KEPT_OPERATOR: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'kept' };

async function service(options: { files?: MemoryFiles; vault?: FakeVault; health?: (origin: string) => Promise<HealthResult>; verify?: (origin: string, token: string) => StoredCheck | Promise<StoredCheck>; counts?: (origin: string, token: string) => CountsAnswer | Promise<CountsAnswer>; revoke?: () => Promise<'ended' | 'unconfirmed' | 'unsent'>; activated?: (id: string | null) => void } = {}) {
  const log: string[] = [];
  const files = options.files ?? memoryFiles();
  const store = new ProfileStore(files);
  const vault = options.vault ?? fakeVault();
  const factory = fakeFactory(log);
  const reads: [string, string, number][] = [];
  const verified: [string, string][] = [];
  const views = new Map<string, BadgeView>();
  const activated: (string | null)[] = [];
  const svc = new ProfilesService({
    store,
    vault,
    hooks: new TeardownHooks(),
    createActivation: factory.create,
    probe: () => Promise.resolve('ok'),
    platform: 'linux',
    now: () => 0,
    log: (line) => log.push(line),
    compat: { servers: ['v1.0.0'], override: false },
    desktopVersion: '0.0.0',
    readHealth: (origin) => (options.health ?? (() => Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' })))(origin),
    readSweepHealth: () => Promise.resolve({ kind: 'answered', version: 'v1.0.0' }),
    verifyStored: (origin, token) => {
      verified.push([origin, token]);
      if (options.verify !== undefined) return Promise.resolve(options.verify(origin, token));
      return Promise.resolve({ kind: 'account', account: ADA });
    },
    revokeStored: () => options.revoke?.() ?? Promise.resolve('ended'),
    readCounts: (origin, token, viewer) => {
      reads.push([origin, token, viewer]);
      return Promise.resolve(options.counts?.(origin, token) ?? { kind: 'counts' as const, counts: { unread: true, decisions: 3 } });
    },
    badgeOf: (id) => views.get(id) ?? null,
    onActivated: (id) => {
      activated.push(id);
      views.delete(id ?? '');
      options.activated?.(id);
    },
  });
  await svc.start();
  await svc.swept;
  const add = async (origin: string): Promise<string> => {
    const added = await svc.add(origin);
    if (!added.ok) throw new Error('add failed');
    return added.id;
  };
  // A switch away from an operator's window-only sign-in is the person's
  // confirmed one (issue #2724): it ends that sign-in.
  const switchTo = async (id: string): Promise<void> => {
    expect(await svc.switchTo(id, { endOperatorSignIn: true })).toBe(true);
  };
  const active = () => {
    const last = factory.made.at(-1);
    if (last === undefined) throw new Error('no activation');
    return last;
  };
  return { svc, store, files, vault, reads, verified, views, activated, add, switchTo, active, log };
}

type S = Awaited<ReturnType<typeof service>>;

// Signs in on A as the given account, then makes B the one in force.
async function signInOnAThenLeave(s: S, account: Account, token: string, keep?: 'requested'): Promise<{ a: string; b: string }> {
  const a = await s.add(ORIGIN_A);
  const b = await s.add(ORIGIN_B);
  await s.switchTo(a);
  s.active().held = token;
  await s.svc.signedIn(account, undefined, keep);
  await s.switchTo(b);
  return { a, b };
}

describe('ProfilesService: who is polled (issue #2727)', () => {
  const rows: readonly [string, (s: S) => Promise<string>, Parameters<typeof service>[0], boolean][] = [
    ['a kept member’s sign-in', async (s) => (await signInOnAThenLeave(s, ADA, 'tok-ada')).a, {}, true],
    ['a member’s sign-in held for this run', async (s) => (await signInOnAThenLeave(s, ADA, 'tok-ada')).a, { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) }, true],
    ['a kept operator’s sign-in', async (s) => (await signInOnAThenLeave(s, KEPT_OPERATOR, 'tok-op', 'requested')).a, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR }) }, false],
    ['an operator’s window-only sign-in', async (s) => (await signInOnAThenLeave(s, { id: 1, name: 'op', lasting: false, guest: false }, 'tok-op')).a, {}, false],
    ['a guest’s sign-in', async (s) => (await signInOnAThenLeave(s, { id: 99, name: 'g', lasting: false, guest: true }, 'tok-guest')).a, {}, false],
    ['a profile never signed in', (s) => s.add(ORIGIN_A), {}, false],
    ['a profile signed out', async (s) => {
      const a = await s.add(ORIGIN_A);
      const b = await s.add(ORIGIN_B);
      await s.switchTo(a);
      s.active().held = 'tok-ada';
      await s.svc.signedIn(ADA);
      await s.svc.signOut();
      await s.switchTo(b);
      return a;
    }, {}, false],
  ];
  it.each(rows)('%s', async (_name, arrange, options, polled) => {
    const s = await service(options);
    const id = await arrange(s);
    const whoamiBefore = s.verified.length;
    const vaultBefore = s.vault.calls.length;
    expect(s.svc.badgeTargets().includes(id)).toBe(polled);
    const result = await s.svc.badgePoll(id);
    expect(result.kind).toBe(polled ? 'counts' : 'ineligible');
    expect(s.reads.some(([origin]) => origin === ORIGIN_A)).toBe(polled);
    // A non-member's credential is never asked anything in the background:
    // no vault read, no whoami, no read.
    if (!polled) {
      expect(s.verified.length).toBe(whoamiBefore);
      expect(s.vault.calls.slice(vaultBefore).filter((c) => c.startsWith('get '))).toEqual([]);
    }
  });

  it('never asks anything of a kept operator restored through whoami and then left', async () => {
    let who: Account = KEPT_OPERATOR;
    const s = await service({ verify: () => ({ kind: 'account', account: who }) });
    const { a, b } = await signInOnAThenLeave(s, KEPT_OPERATOR, 'tok-op', 'requested');
    expect(s.vault.secrets.get(a)).toBe('tok-op');
    // Back to A: the kept operator is restored through #verified's whoami.
    await s.switchTo(a);
    expect(s.active().spec.token).toBe('tok-op');
    await s.switchTo(b);
    who = ADA;
    const whoamiBefore = s.verified.length;
    const vaultBefore = s.vault.calls.length;
    expect(s.svc.badgeTargets()).toEqual([]);
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.verified.length).toBe(whoamiBefore);
    expect(s.vault.calls.slice(vaultBefore).filter((c) => c.startsWith('get '))).toEqual([]);
    expect(s.reads).toEqual([]);
  });

  it('asks whoami before every poll, and stops at once when a member is promoted to operator', async () => {
    let who: Account = ADA;
    const s = await service({ verify: () => ({ kind: 'account', account: who }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    const before = s.verified.length;
    expect((await s.svc.badgePoll(a)).kind).toBe('counts');
    expect((await s.svc.badgePoll(a)).kind).toBe('counts');
    expect(s.verified.length).toBe(before + 2);
    expect(s.reads).toHaveLength(2);
    // Promoted at the server; the session it keeps is now an operator's.
    who = { id: 7, name: 'ada', lasting: false, guest: false, operator: 'password' };
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.svc.badgeTargets()).toEqual([]);
    for (let i = 0; i < 3; i++) expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    // No read after the flip, and no further whoami either.
    expect(s.reads).toHaveLength(2);
    expect(s.verified.length).toBe(before + 3);
  });

  // Issue #3128: where /healthz says operators_as_members, an operator's
  // sign-in is a member's, polled as one; on a server that then requires an
  // authenticator, the poll flips it as it flips a promoted member.
  it('polls an operator as a member where the server says operators sign in as members, and stops where it no longer does', async () => {
    const OP: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'password', memberShaped: true };
    let health: HealthResult = { kind: 'answered', version: 'v1.0.0', operatorsAsMembers: true };
    const s = await service({ health: () => Promise.resolve(health), verify: () => ({ kind: 'account', account: OP }) });
    const { a, b } = await signInOnAThenLeave(s, OP, 'tok-op');
    expect(s.vault.secrets.get(a)).toBe('tok-op');
    expect(s.svc.badgeTargets()).toEqual([a]);
    expect((await s.svc.badgePoll(a)).kind).toBe('counts');
    expect(s.reads).toEqual([[ORIGIN_A, 'tok-op', 1]]);
    // In force again, then left: the poll asks the release (and the mode) afresh.
    await s.switchTo(a);
    health = { kind: 'answered', version: 'v1.0.0' };
    await s.switchTo(b);
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.reads).toHaveLength(1);
  });

  // Issue #3128 with #3161's rule: the server's word alone is not enough. An
  // operator's credential without a member's sign-in's shape (a script's,
  // say) is never polled as a member's, and is flipped as an operator's.
  it('never polls an operator credential without a member sign-in shape as a member, even where operators sign in as members', async () => {
    const OP: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'password', memberShaped: true };
    const SCRIPT: Account = { id: 1, name: 'op', lasting: false, guest: false, operator: 'password' };
    let account = OP;
    const s = await service({ health: () => Promise.resolve({ kind: 'answered', version: 'v1.0.0', operatorsAsMembers: true }), verify: () => ({ kind: 'account', account }) });
    const { a } = await signInOnAThenLeave(s, OP, 'tok-op');
    expect(s.svc.badgeTargets()).toEqual([a]);
    account = SCRIPT;
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.reads).toEqual([]);
  });

  it('never polls the profile in force', async () => {
    const s = await service();
    const a = await s.add(ORIGIN_A);
    await s.switchTo(a);
    s.active().held = 'tok-ada';
    await s.svc.signedIn(ADA);
    expect(s.svc.badgeTargets()).toEqual([]);
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.reads).toEqual([]);
  });

  it('checks the release before the first poll only and whoami before every poll, at the profile’s own origin', async () => {
    const health: string[] = [];
    const s = await service({
      health: (origin) => {
        health.push(origin);
        return Promise.resolve({ kind: 'answered', version: 'v1.0.0' });
      },
    });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    const before = s.verified.length;
    const healthBefore = health.length;
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'counts', counts: { unread: true, decisions: 3 } });
    expect(s.verified.slice(before)).toEqual([[ORIGIN_A, 'tok-ada']]);
    await s.svc.badgePoll(a);
    expect(s.verified.slice(before)).toEqual([[ORIGIN_A, 'tok-ada'], [ORIGIN_A, 'tok-ada']]);
    expect(health.slice(healthBefore)).toEqual([ORIGIN_A]);
    expect(s.reads).toEqual([[ORIGIN_A, 'tok-ada', 7], [ORIGIN_A, 'tok-ada', 7]]);
  });

  it('does not poll a server whose release is refused, and sends it no credential', async () => {
    let refuse = false;
    const s = await service({ health: () => Promise.resolve({ kind: 'answered', version: refuse ? 'v9.9.9' : 'v1.0.0' }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    refuse = true;
    const before = s.verified.length;
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.verified.length).toBe(before);
    expect(s.reads).toEqual([]);
    expect(s.svc.badgeTargets()).toEqual([]);
  });

  it('does not poll a sign-in that whoami now says is not a member’s', async () => {
    let who: Account = ADA;
    const s = await service({ verify: () => ({ kind: 'account', account: who }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    who = { id: 7, name: 'ada', lasting: false, guest: false, operator: 'totp' };
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ineligible' });
    expect(s.reads).toEqual([]);
    expect(s.svc.badgeTargets()).toEqual([]);
  });

  it('on a 401 purges the entry, signs the profile out, says Signed out and stops', async () => {
    const s = await service({ counts: () => ({ kind: 'unauthorized' }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'ended' });
    await Promise.resolve();
    expect(s.vault.secrets.has(a)).toBe(false);
    expect(s.svc.view().profiles.find((p) => p.id === a)?.signIn).toBe('ended');
    expect(s.svc.badgeTargets()).toEqual([]);
    // The window in force is another server's: it is told nothing.
    expect(s.svc.view().notice).toBeNull();
    expect(s.log.join('\n')).not.toContain('tok-ada');
  });

  it('keeps the sign-in when the server cannot be reached', async () => {
    const s = await service({ counts: () => ({ kind: 'unreachable' }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    expect(await s.svc.badgePoll(a)).toEqual({ kind: 'unreachable' });
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    expect(s.svc.badgeTargets()).toEqual([a]);
    s.views.set(a, { counts: null, unreachable: true });
    expect(s.svc.view().profiles.find((p) => p.id === a)?.signIn).toBe('unreachable');
  });

  it('drops a poll that a switch to its profile overtook', async () => {
    let release: (answer: CountsAnswer) => void = () => undefined;
    const s = await service({ counts: () => new Promise<CountsAnswer>((resolve) => { release = resolve; }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    const poll = s.svc.badgePoll(a);
    for (let i = 0; i < 20 && s.reads.length === 0; i++) await flush();
    expect(s.reads).toHaveLength(1);
    await s.switchTo(a);
    release({ kind: 'unauthorized' });
    // Not applied: the sign-in in force is not purged by a stale 401.
    expect(await poll).toEqual({ kind: 'ineligible' });
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    expect(s.activated).toContain(a);
  });
});

// The poller over the real service: turning the setting off stops a poll
// already out, before it asks anything more (#3040's review).
describe('the setting off stops a poll in flight', () => {
  function wire(s: S, state: { enabled: boolean }) {
    const clock = fakeClock();
    const p = new BadgePoller({
      targets: () => s.svc.badgeTargets(),
      poll: (id, signal) => s.svc.badgePoll(id, signal),
      enabled: () => state.enabled,
      visible: () => true,
      now: clock.now,
      random: () => 0.5,
      after: clock.after,
    });
    return { p, clock };
  }

  it('asks no vault, whoami or read after the setting goes off while /healthz is pending', async () => {
    let gate: ((r: HealthResult) => void) | null = null;
    const state = { enabled: true, hold: false };
    const s = await service({
      health: () => (state.hold ? new Promise<HealthResult>((resolve) => { gate = resolve; }) : Promise.resolve({ kind: 'answered', version: 'v1.0.0' })),
    });
    await signInOnAThenLeave(s, ADA, 'tok-ada');
    state.hold = true;
    const { p, clock } = wire(s, state);
    p.start();
    await clock.advance(0);
    expect(gate).not.toBeNull();
    const whoamiBefore = s.verified.length;
    const vaultBefore = s.vault.calls.length;
    state.enabled = false;
    p.settingsChanged();
    (gate as ((r: HealthResult) => void) | null)?.({ kind: 'answered', version: 'v1.0.0' });
    await clock.advance(5 * 60_000);
    expect(s.verified.length).toBe(whoamiBefore);
    expect(s.vault.calls.slice(vaultBefore).filter((c) => c.startsWith('get '))).toEqual([]);
    expect(s.reads).toEqual([]);
    expect(p.inFlight).toBe(0);
    p.stop();
  });

  it('a 401 that lands after the setting went off purges nothing', async () => {
    let release: (answer: CountsAnswer) => void = () => undefined;
    const state = { enabled: true };
    const s = await service({ counts: () => new Promise<CountsAnswer>((resolve) => { release = resolve; }) });
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    const { p, clock } = wire(s, state);
    p.start();
    for (let i = 0; i < 20 && s.reads.length === 0; i++) await clock.advance(0);
    expect(s.reads).toHaveLength(1);
    state.enabled = false;
    p.settingsChanged();
    release({ kind: 'unauthorized' });
    await clock.advance(0);
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    expect(s.svc.view().profiles.find((x) => x.id === a)?.signIn).not.toBe('ended');
    p.stop();
  });

  it('turning the setting off and on keeps at most two polls out', async () => {
    const pending: (() => void)[] = [];
    const clock = fakeClock();
    const state = { enabled: true };
    let most = 0;
    const p = new BadgePoller({
      targets: () => ['a', 'b', 'c', 'd'],
      poll: () =>
        new Promise<BadgePoll>((resolve) => {
          pending.push(() => {
            resolve({ kind: 'counts', counts: { unread: false, decisions: 0 } });
          });
        }),
      enabled: () => state.enabled,
      visible: () => true,
      now: clock.now,
      random: () => 0.5,
      after: (fn, ms) =>
        clock.after(() => {
          fn();
          most = Math.max(most, p.inFlight);
        }, ms),
    });
    p.start();
    await clock.advance(0);
    for (let i = 0; i < 3; i++) {
      state.enabled = false;
      p.settingsChanged();
      state.enabled = true;
      p.settingsChanged();
      await clock.advance(0);
    }
    expect(p.inFlight).toBe(2);
    expect(pending).toHaveLength(2);
    expect(most).toBeLessThanOrEqual(2);
    // The aborted ones settle and free their slots for the next.
    for (const done of pending.splice(0)) done();
    await clock.advance(0);
    expect(p.inFlight).toBeLessThanOrEqual(2);
    expect(pending.length).toBeGreaterThan(0);
  });

  it('aborts the reads themselves', async () => {
    const seen: (AbortSignal | null | undefined)[] = [];
    const fetch: typeof globalThis.fetch = (_input, init) => {
      seen.push(init?.signal);
      return new Promise<Response>((_resolve, reject) => {
        init?.signal?.addEventListener('abort', () => {
          reject(new DOMException('aborted', 'AbortError'));
        });
      });
    };
    const controller = new AbortController();
    const answer = countsReader({ fetch })(ORIGIN_A, 'tok', 7, controller.signal);
    await flush();
    expect(seen).toHaveLength(3);
    controller.abort();
    expect(await answer).toEqual({ kind: 'unreachable' });
    // Aborted before it starts: nothing is sent.
    const before = seen.length;
    expect(await countsReader({ fetch })(ORIGIN_A, 'tok', 7, controller.signal)).toEqual({ kind: 'unreachable' });
    expect(seen).toHaveLength(before);
  });
});

describe('ProfilesService: what the view carries (issue #2727)', () => {
  it('gives the renderer exactly { unread, decisions } for an inactive profile, and nothing for the one in force', async () => {
    const s = await service();
    const { a, b } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    s.views.set(a, { counts: { unread: true, decisions: 12, extra: 'secret approval title' } as unknown as { unread: boolean; decisions: number }, unreachable: false });
    s.views.set(b, { counts: { unread: true, decisions: 1 }, unreachable: false });
    const view = s.svc.view();
    const entry = view.profiles.find((p) => p.id === a);
    expect(Object.keys(entry?.badges ?? {}).sort()).toEqual(['decisions', 'unread']);
    expect(entry?.badges).toEqual({ unread: true, decisions: 12 });
    expect(Object.keys(entry ?? {}).sort()).toEqual(['account', 'active', 'badges', 'host', 'id', 'label', 'origin', 'signIn']);
    expect(view.profiles.find((p) => p.id === b)?.badges).toBeUndefined();
    // What crosses the IPC is this view, serialised: no document text, no credential.
    const wire = JSON.stringify(view);
    expect(wire).not.toMatch(/secret approval title|tok-ada/);
  });

  it('clears a profile’s badge at once when it becomes the one in force', async () => {
    const s = await service();
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    s.views.set(a, { counts: { unread: true, decisions: 1 }, unreachable: false });
    expect(s.svc.view().profiles.find((p) => p.id === a)?.badges).toBeDefined();
    await s.switchTo(a);
    expect(s.activated.at(-1)).toBe(a);
    expect(s.svc.view().profiles.find((p) => p.id === a)?.badges).toBeUndefined();
  });
});

// The member marker of issue #3041: profiles.json keeps the kind of the last
// sign-in main verified, so a member's server is badged from app start. The
// first poll still runs the release check and whoami; anything but a member
// flips the marker at once and that credential is never polled again.
describe('ProfilesService: the member marker (issue #3041)', () => {
  const A = 'a'.repeat(32);
  const B = 'b'.repeat(32);
  const KEPT_OPERATOR_ADA: Account = { id: 7, name: 'ada', lasting: false, guest: false, operator: 'kept' };
  // A file as an earlier run left it: A bound to ada with the given marker
  // (none for a file older than the field), B unbound and the one in force.
  const fileWith = (kind: 'member' | 'operator' | null): string => JSON.stringify({
    version: 1,
    profiles: [
      { id: A, label: 'a', origin: ORIGIN_A, principal: { id: 7, name: 'ada' }, ...(kind === null ? {} : { signInKind: kind }) },
      { id: B, label: 'b', origin: ORIGIN_B, principal: null },
    ],
    active: B,
  });
  // The app starting over that file, with A's sign-in kept in the vault.
  async function restarted(kind: 'member' | 'operator' | null, verify?: (origin: string, token: string) => StoredCheck, health?: string[]) {
    const vault = fakeVault();
    vault.secrets.set(A, 'tok-a');
    return service({
      files: memoryFiles(fileWith(kind)),
      vault,
      ...(verify === undefined ? {} : { verify }),
      ...(health === undefined ? {} : {
        health: (origin: string) => {
          health.push(origin);
          return Promise.resolve<HealthResult>({ kind: 'answered', version: 'v1.0.0' });
        },
      }),
    });
  }
  const settle = async (): Promise<void> => {
    for (let i = 0; i < 10; i++) await flush();
  };

  describe('at start, before the profile is opened', () => {
    const rows: readonly [string, 'member' | 'operator' | null, boolean][] = [
      ['marked member: polled', 'member', true],
      ['marked operator: never asked anything', 'operator', false],
      ['unknown (an older file): never asked anything, as in #3040', null, false],
    ];
    it.each(rows)('%s', async (_name, kind, polled) => {
      const health: string[] = [];
      const s = await restarted(kind, undefined, health);
      expect(s.activated).toEqual([B]);
      const whoamiBefore = s.verified.length;
      const vaultBefore = s.vault.calls.length;
      expect(s.svc.badgeTargets()).toEqual(polled ? [A] : []);
      const result = await s.svc.badgePoll(A);
      expect(result.kind).toBe(polled ? 'counts' : 'ineligible');
      if (polled) {
        // The release check and whoami first, at A's own origin.
        expect(health.filter((o) => o === ORIGIN_A)).toEqual([ORIGIN_A]);
        expect(s.verified.slice(whoamiBefore)).toEqual([[ORIGIN_A, 'tok-a']]);
        expect(s.reads).toEqual([[ORIGIN_A, 'tok-a', 7]]);
      } else {
        expect(health.filter((o) => o === ORIGIN_A)).toEqual([]);
        expect(s.verified.length).toBe(whoamiBefore);
        expect(s.vault.calls.slice(vaultBefore).filter((c) => c.startsWith('get '))).toEqual([]);
        expect(s.reads).toEqual([]);
      }
      await settle();
      expect(s.store.signInKind(A)).toBe(kind);
    });
  });

  describe('one gate whoami, then never again with that credential', () => {
    const rows: readonly [string, Account, 'operator' | null][] = [
      ['a member promoted to operator (kept)', KEPT_OPERATOR_ADA, 'operator'],
      ['a member promoted to operator (password)', { id: 7, name: 'ada', lasting: false, guest: false, operator: 'password' }, 'operator'],
      ['a guest', { id: 7, name: 'ada', lasting: false, guest: true }, null],
      ['another account', { id: 8, name: 'bob', lasting: true, guest: false }, null],
    ];
    it.each(rows)('%s', async (_name, who, flipped) => {
      const s = await restarted('member', () => ({ kind: 'account', account: who }));
      const before = s.verified.length;
      expect(await s.svc.badgePoll(A)).toEqual({ kind: 'ineligible' });
      // Flipped at once, in memory and then in profiles.json.
      expect(s.svc.badgeTargets()).toEqual([]);
      await settle();
      expect(s.store.signInKind(A)).toBe(flipped);
      for (let i = 0; i < 3; i++) expect(await s.svc.badgePoll(A)).toEqual({ kind: 'ineligible' });
      expect(s.verified.length).toBe(before + 1);
      expect(s.reads).toEqual([]);
      // The credential is left as it was: its next activation settles it.
      expect(s.vault.secrets.get(A)).toBe('tok-a');
    });

    it('a 401 at the gate purges, clears the marker and stops', async () => {
      const s = await restarted('member', () => ({ kind: 'rejected' }));
      expect(await s.svc.badgePoll(A)).toEqual({ kind: 'ended' });
      await settle();
      expect(s.store.signInKind(A)).toBeNull();
      expect(s.vault.secrets.has(A)).toBe(false);
      expect(s.svc.badgeTargets()).toEqual([]);
      expect(s.reads).toEqual([]);
    });

    it('a marker that cannot be written still stops the polls', async () => {
      const s = await restarted('member', () => ({ kind: 'account', account: KEPT_OPERATOR_ADA }));
      s.files.failWrite = true;
      const before = s.verified.length;
      expect(await s.svc.badgePoll(A)).toEqual({ kind: 'ineligible' });
      await settle();
      expect(s.store.signInKind(A)).toBe('member');
      expect(await s.svc.badgePoll(A)).toEqual({ kind: 'ineligible' });
      expect(s.svc.badgeTargets()).toEqual([]);
      expect(s.verified.length).toBe(before + 1);
      expect(s.reads).toEqual([]);
    });
  });

  // Each arrangement on a fresh run, then the marker the profile is left with.
  const transitions: readonly [string, (s: S) => Promise<string>, Parameters<typeof service>[0], 'member' | 'operator' | null][] = [
    ['set by a member’s sign-in', async (s) => (await signInOnAThenLeave(s, ADA, 'tok-ada')).a, {}, 'member'],
    ['set by a member’s sign-in held for this run', async (s) => (await signInOnAThenLeave(s, ADA, 'tok-ada')).a, { vault: fakeVault({ kind: 'sessionOnly', reason: 'insecure-backend' }) }, 'member'],
    ['set to operator by a kept operator’s sign-in', async (s) => (await signInOnAThenLeave(s, KEPT_OPERATOR_ADA, 'tok-op', 'requested')).a, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR_ADA }) }, 'operator'],
    ['set to operator by a window-only operator sign-in', async (s) => (await signInOnAThenLeave(s, { id: 7, name: 'ada', lasting: false, guest: false, operator: 'password' }, 'tok-op')).a, {}, 'operator'],
    ['flipped to operator by an operator sign-in over a member’s', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      s.active().held = 'tok-op';
      await s.svc.signedIn(KEPT_OPERATOR_ADA, undefined, 'requested');
      return a;
    }, { verify: (_o, t) => ({ kind: 'account', account: t === 'tok-op' ? KEPT_OPERATOR_ADA : ADA }) }, 'operator'],
    ['cleared by sign-out', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      await s.svc.signOut();
      return a;
    }, {}, null],
    ['cleared by revoke-all of the account', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      await s.active().spec.onRevokeAll?.(7);
      return a;
    }, {}, null],
    ['cleared by a 401 at a poll', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.svc.badgePoll(a);
      return a;
    }, { counts: () => ({ kind: 'unauthorized' }) }, null],
    ['cleared by sign-in-ended at a restore', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      return a;
    }, { verify: () => ({ kind: 'rejected' }) }, null],
    ['cleared by another account at a restore', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      return a;
    }, { verify: () => ({ kind: 'account', account: { id: 8, name: 'bob', lasting: true, guest: false } }) }, null],
    ['flipped to operator by a promotion whoami sees at a restore', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.switchTo(a);
      return a;
    }, { verify: () => ({ kind: 'account', account: { id: 7, name: 'ada', lasting: false, guest: false, operator: 'password' } }) }, 'operator'],
    ['flipped to operator by a promotion whoami sees at a poll', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.svc.badgePoll(a);
      return a;
    }, { verify: () => ({ kind: 'account', account: KEPT_OPERATOR_ADA }) }, 'operator'],
    ['kept as member by a passing poll', async (s) => {
      const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
      await s.svc.badgePoll(a);
      return a;
    }, {}, 'member'],
    ['unknown for a guest’s sign-in', async (s) => (await signInOnAThenLeave(s, { id: 99, name: 'g', lasting: false, guest: true }, 'tok-guest')).a, {}, null],
  ];
  it.each(transitions)('%s', async (_name, arrange, options, want) => {
    const s = await service(options);
    const id = await arrange(s);
    await settle();
    expect(s.store.signInKind(id)).toBe(want);
    // Nothing secret: no credential in profiles.json.
    expect(s.files.text ?? '').not.toMatch(/tok-/);
  });

  it('a member marked in one run is badged from the next run’s start', async () => {
    const first = await service();
    const { a } = await signInOnAThenLeave(first, ADA, 'tok-ada');
    await settle();
    const next = await service({ files: memoryFiles(first.files.text ?? ''), vault: first.vault });
    expect(next.svc.badgeTargets()).toEqual([a]);
    expect((await next.svc.badgePoll(a)).kind).toBe('counts');
    expect(next.reads).toEqual([[ORIGIN_A, 'tok-ada', 7]]);
  });
});

// A kept operator's credential is put only after its marker is written, and
// only if nothing overtook the sign-in while it was (#3077's review): a
// sign-out, a removal or keep turned off during a stalled write keeps
// nothing, and a write that fails keeps nothing.
describe('ProfilesService: the operator put waits for its marker (#3077)', () => {
  const OP: Account = { id: 7, name: 'ada', lasting: false, guest: false, operator: 'kept' };
  const drain = async (): Promise<void> => {
    for (let i = 0; i < 30; i++) await new Promise<void>((resolve) => setImmediate(resolve));
  };
  // profiles.json whose writes wait while a gate is shut.
  function stallingFiles() {
    const inner = memoryFiles();
    const state: { gate: Promise<void> | null } = { gate: null };
    const files = Object.create(inner) as MemoryFiles;
    Object.defineProperty(files, 'text', { get: () => inner.text });
    files.read = () => inner.read();
    files.write = async (text: string) => {
      if (state.gate !== null) await state.gate;
      return inner.write(text);
    };
    files.ensureProfileDir = (id) => inner.ensureProfileDir(id);
    files.removeProfileDir = (id) => inner.removeProfileDir(id);
    files.quarantine = () => inner.quarantine();
    let open: () => void = () => undefined;
    return {
      files,
      shut: () => {
        state.gate = new Promise<void>((resolve) => {
          open = resolve;
        });
      },
      open: () => {
        state.gate = null;
        open();
      },
    };
  }
  // A member's sign-in on A (marked member), then the same account's kept
  // operator sign-in in A's window, with the marker write stalled.
  async function operatorSignInStalled() {
    const stall = stallingFiles();
    const s = await service({ files: stall.files, verify: (_o, t) => ({ kind: 'account', account: t === 'tok-op' ? OP : ADA }) });
    const a = await s.add(ORIGIN_A);
    await s.switchTo(a);
    s.active().held = 'tok-ada';
    await s.svc.signedIn(ADA);
    await drain();
    expect(s.store.signInKind(a)).toBe('member');
    stall.shut();
    s.active().held = 'tok-op';
    const window = s.active();
    const signingIn = s.svc.signedIn(OP, undefined, 'requested');
    await drain();
    // Nothing is put while the marker write waits.
    expect(s.vault.secrets.get(a)).toBe('tok-ada');
    return { s, a, stall, signingIn, window };
  }

  const rows: readonly [string, (s: S, a: string) => Promise<unknown> | null, { kept: boolean; windowKeeps: boolean }][] = [
    ['nothing overtakes it: kept', () => null, { kept: true, windowKeeps: true }],
    ['a sign-out during the write: nothing kept', (s) => s.svc.signOut(), { kept: false, windowKeeps: false }],
    ['a removal during the write: nothing kept', (s, a) => s.svc.remove(a), { kept: false, windowKeeps: false }],
    ['keep turned off during the write: nothing kept, the window keeps its sign-in', (s) => s.svc.setKeep(false), { kept: false, windowKeeps: true }],
  ];
  it.each(rows)('%s', async (_name, during, want) => {
    const { s, a, stall, signingIn, window } = await operatorSignInStalled();
    const meanwhile = during(s, a);
    await drain();
    stall.open();
    await meanwhile;
    const result = await signingIn;
    await drain();
    expect(s.vault.secrets.get(a) === 'tok-op').toBe(want.kept);
    if (!want.kept) expect(s.vault.secrets.has(a)).toBe(false);
    expect(window.held === 'tok-op').toBe(want.windowKeeps);
    if (want.kept || want.windowKeeps) expect(result).toBe(true);
  });

  it('a marker write that fails keeps nothing and ends the sign-in as a failed seal', async () => {
    const s = await service({ verify: (_o, t) => ({ kind: 'account', account: t === 'tok-op' ? OP : ADA }) });
    const a = await s.add(ORIGIN_A);
    await s.switchTo(a);
    s.active().held = 'tok-ada';
    await s.svc.signedIn(ADA);
    await drain();
    s.files.failWrite = true;
    s.active().held = 'tok-op';
    const window = s.active();
    const puts = s.vault.calls.filter((c) => c.startsWith('put ')).length;
    const result = await s.svc.signedIn(OP, undefined, 'requested');
    await drain();
    expect(result).toEqual({ keepFailure: 'ended' });
    expect(s.vault.calls.filter((c) => c.startsWith('put ')).length).toBe(puts);
    expect(s.vault.secrets.get(a)).not.toBe('tok-op');
    expect(window.held).toBeNull();
    expect(s.store.signInKind(a)).toBe('member');
  });
});

// A profile badged only by its marker from an earlier run gets at most three
// gate whoami calls a run that settle nothing, and a non-member's answer is
// kept even when its poll was aborted (#3077's review, should-fix 2).
describe('ProfilesService: the marker gate is bounded (#3077)', () => {
  const A = 'a'.repeat(32);
  const B = 'b'.repeat(32);
  const OP: Account = { id: 7, name: 'ada', lasting: false, guest: false, operator: 'kept' };
  const FILE = JSON.stringify({
    version: 1,
    profiles: [
      { id: A, label: 'a', origin: ORIGIN_A, principal: { id: 7, name: 'ada' }, signInKind: 'member' },
      { id: B, label: 'b', origin: ORIGIN_B, principal: null },
    ],
    active: B,
  });
  async function started(verify: (origin: string, token: string) => StoredCheck | Promise<StoredCheck>) {
    const vault = fakeVault();
    vault.secrets.set(A, 'tok-a');
    return service({ files: memoryFiles(FILE), vault, verify });
  }

  const rows: readonly [string, readonly StoredCheck[], number, boolean][] = [
    ['never answered: three whoami, then it waits to be opened', [{ kind: 'unreachable' }], 3, false],
    ['answered member after two misses: polled from then on', [{ kind: 'unreachable' }, { kind: 'unreachable' }, { kind: 'account', account: ADA }], 6, true],
  ];
  it.each(rows)('%s', async (_name, answers, whoami, target) => {
    let n = 0;
    const s = await started(() => answers[Math.min(n++, answers.length - 1)] ?? { kind: 'unreachable' });
    const before = s.verified.length;
    for (let i = 0; i < 6; i++) await s.svc.badgePoll(A);
    expect(s.verified.length - before).toBe(whoami);
    expect(s.svc.badgeTargets()).toEqual(target ? [A] : []);
  });

  const aborted: readonly [string, Account, 'operator' | 'member', boolean][] = [
    ['an operator’s answer is kept: the marker flips and no whoami follows', OP, 'operator', false],
    ['a member’s answer is not taken from an aborted poll', ADA, 'member', true],
  ];
  it.each(aborted)('%s', async (_name, who, marker, askedAgain) => {
    let release: (answer: StoredCheck) => void = () => undefined;
    let gated = true;
    const s = await started(() => (gated ? new Promise<StoredCheck>((resolve) => { release = resolve; }) : { kind: 'account', account: who }));
    const before = s.verified.length;
    const c = new AbortController();
    const first = s.svc.badgePoll(A, c.signal);
    for (let i = 0; i < 20 && s.verified.length === before; i++) await flush();
    expect(s.verified.length).toBe(before + 1);
    c.abort();
    release({ kind: 'account', account: who });
    expect(await first).toEqual({ kind: 'ineligible' });
    for (let i = 0; i < 10; i++) await flush();
    expect(s.store.signInKind(A)).toBe(marker);
    gated = false;
    await s.svc.badgePoll(A);
    expect(s.verified.length).toBe(before + (askedAgain ? 2 : 1));
    expect(s.reads.length).toBe(askedAgain ? 1 : 0);
  });
});

// The rules app.ts gives a notice about another server (issue #3037, review
// of #3080), with the real profiles service: what a click does
// (serverNoticeOpener), and the close when the profile becomes the one in
// force and at quit (serverNoticeHooks).
describe('a notice about another server, in the app (issue #3037)', () => {
  class Shown implements NotificationLike {
    static made: Shown[] = [];
    static isSupported(): boolean {
      return true;
    }
    readonly options: NotificationOptions;
    closed = false;
    constructor(options: NotificationOptions) {
      this.options = options;
      Shown.made.push(this);
    }
    on(): this {
      return this;
    }
    show(): void {
      return undefined;
    }
    close(): void {
      this.closed = true;
    }
  }

  function opener(s: S) {
    const raised: number[] = [];
    const switched = vi.spyOn(s.svc, 'switchTo');
    const open = serverNoticeOpener({ profiles: s.svc, showWindow: () => raised.push(1), log: (line) => s.log.push(line) });
    return { open, raised, switched };
  }

  // A click while a call is live is refused by the service (issue #2726); the
  // person is asked in main's own dialog, never ignored.
  describe('while a call is live', () => {
    const refusal = { refusal: 'in-call', where: '#lounge on home' } as const;
    function fake(confirm: boolean, answer: typeof refusal & { readonly endsOperatorSignIn?: true } = refusal) {
      const calls: unknown[][] = [];
      const asked: string[] = [];
      const raised: number[] = [];
      const profiles = {
        badgeTargets: () => ['p1'],
        switchTo: (id: string, options?: { leaveCall: true }) => {
          calls.push([id, options]);
          return Promise.resolve(options?.leaveCall === true ? true : answer);
        },
      };
      const open = serverNoticeOpener({ profiles, showWindow: () => raised.push(1), log: () => undefined, confirmLeave: (id, where) => { asked.push(`${id} ${where}`); return Promise.resolve(confirm); } });
      return { open, calls, asked, raised };
    }
    const settle = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

    it('asks, and Leave switches with leaveCall', async () => {
      const f = fake(true);
      f.open('p1');
      await settle();
      expect(f.asked).toEqual(['p1 #lounge on home']);
      expect(f.calls).toEqual([['p1', undefined], ['p1', { leaveCall: true }]]);
    });

    it('asks, and Stay switches nothing', async () => {
      const f = fake(false);
      f.open('p1');
      await settle();
      expect(f.asked).toHaveLength(1);
      expect(f.calls).toEqual([['p1', undefined]]);
    });

    // Leaving would end an operator's window-only sign-in as well: a click
    // never offers that (issue #2724).
    it('does not ask where the switch would also end an operator’s sign-in', async () => {
      const f = fake(true, { ...refusal, endsOperatorSignIn: true });
      f.open('p1');
      await settle();
      expect(f.raised).toHaveLength(1);
      expect(f.asked).toEqual([]);
      expect(f.calls).toEqual([['p1', undefined]]);
    });
  });

  it('a click switches to that profile with no options, and raises the window', async () => {
    const s = await service();
    const { a } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    const o = opener(s);
    o.open(a);
    await vi.waitFor(() => {
      expect(s.svc.active?.profileId).toBe(a);
    });
    expect(o.switched.mock.calls).toEqual([[a]]);
    expect(o.raised).toHaveLength(1);
  });

  it('a click does not end an operator’s window-only sign-in in force', async () => {
    const s = await service();
    const { a, b } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    s.active().held = 'tok-op';
    await s.svc.signedIn({ id: 1, name: 'op', lasting: false, guest: false });
    expect(s.svc.windowOnlyOperator()).toBe(true);
    expect(s.svc.badgeTargets()).toContain(a);
    const o = opener(s);
    o.open(a);
    expect(await o.switched.mock.results[0]?.value).toBe('operator-window-only');
    expect(s.svc.active?.profileId).toBe(b);
    expect(s.svc.windowOnlyOperator()).toBe(true);
  });

  it('a click while the profile is being removed, or after, switches nothing and raises nothing', async () => {
    let release: (() => void) | null = null;
    const s = await service({
      revoke: () =>
        new Promise((resolve) => {
          release = () => {
            resolve('ended');
          };
        }),
    });
    const { a, b } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    expect(s.svc.badgeTargets()).toContain(a);
    const o = opener(s);
    const removing = s.svc.remove(a);
    await vi.waitFor(() => {
      expect(release).not.toBeNull();
    });
    // The revocation is out: the profile is still saved.
    expect(s.store.get(a)).toBeDefined();
    o.open(a);
    expect(o.switched).not.toHaveBeenCalled();
    expect(o.raised).toEqual([]);
    (release as (() => void) | null)?.();
    expect(await removing).toBe(true);
    o.open(a);
    expect(o.switched).not.toHaveBeenCalled();
    expect(o.raised).toEqual([]);
    expect(s.svc.active?.profileId).toBe(b);
  });

  it('closes the profile’s notice when it becomes the one in force, and every notice at quit', async () => {
    Shown.made = [];
    let notices: ServerNotices | null = null;
    const poller = { activated: vi.fn(), stop: vi.fn() };
    const hooks = serverNoticeHooks(() => notices, () => poller);
    const s = await service({ activated: hooks.activated });
    const { a, b } = await signInOnAThenLeave(s, ADA, 'tok-ada');
    notices = new ServerNotices({
      Notification: Shown,
      icon: 'icon.png',
      enabled: () => true,
      quiet: () => false,
      label: (id) => s.store.get(id)?.label ?? null,
      current: () => null,
      open: () => undefined,
      now: () => 0,
      after: () => () => undefined,
    });
    notices.arrived(a, { unread: true, decisions: 0 });
    notices.arrived(b, { unread: true, decisions: 0 });
    expect(notices.openCount).toBe(2);
    await s.switchTo(a);
    expect(poller.activated).toHaveBeenLastCalledWith(a);
    expect(Shown.made[0]?.closed).toBe(true);
    expect(Shown.made[1]?.closed).toBe(false);
    hooks.quit();
    expect(poller.stop).toHaveBeenCalledTimes(1);
    expect(Shown.made[1]?.closed).toBe(true);
    expect(notices.openCount).toBe(0);
  });
});
