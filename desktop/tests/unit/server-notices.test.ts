// Notices about the servers not in force (issue #3037): the edge the badge
// poll reports (badgeEdge, BadgePoller's arrived and forgotten), and the OS
// notifications made from it (ServerNotices): edges only, the rate and
// coalescing, the settings, do-not-disturb, what a notice says and where its
// click goes.
import { describe, expect, it } from 'vitest';

import { BadgePoller, badgeEdge, type BadgeCounts, type BadgeEdge, type BadgePoll } from '../../main/profiles/badges.ts';
import { Lifecycle } from '../../main/lifecycle.ts';
import { WindowsLifecycle, type WindowsPowerEvent } from '../../main/lifecycle-windows.ts';
import { lifecycleNoticeHooks, SERVER_NOTICE_GAP_MS, ServerNotices, serverNoticeBody, type NotificationLike, type NotificationOptions } from '../../main/notifications.ts';

describe('badgeEdge', () => {
  const c = (unread: boolean, decisions: number): BadgeCounts => ({ unread, decisions });
  const rows: readonly [string, BadgeCounts | null, BadgeCounts, BadgeEdge | null][] = [
    ['the first answer is the baseline, whatever it says', null, c(true, 3), null],
    ['nothing unread to unread', c(false, 0), c(true, 0), { unread: true, decisions: 0 }],
    ['still unread is not new', c(true, 0), c(true, 0), null],
    ['unread to read is not new', c(true, 0), c(false, 0), null],
    ['decisions rise', c(false, 1), c(false, 3), { unread: false, decisions: 3 }],
    ['decisions fall', c(false, 3), c(false, 1), null],
    ['decisions stay', c(true, 2), c(true, 2), null],
    ['both at once', c(false, 0), c(true, 1), { unread: true, decisions: 1 }],
  ];
  it.each(rows)('%s', (_name, before, after, want) => {
    expect(badgeEdge(before, after)).toEqual(want);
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
    pending: () => timers.size,
    async advance(ms: number): Promise<void> {
      const end = now + ms;
      for (let fired = 0; ; fired++) {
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

describe('BadgePoller: what is new (issue #3037)', () => {
  function rig(answers: BadgePoll[]) {
    const clock = fakeClock();
    const arrived: { id: string; edge: BadgeEdge }[] = [];
    const forgotten: string[] = [];
    const state = { targets: ['b'], enabled: true };
    let i = 0;
    const p = new BadgePoller({
      targets: () => state.targets,
      poll: () => Promise.resolve(answers[Math.min(i++, answers.length - 1)] ?? { kind: 'unreachable' }),
      enabled: () => state.enabled,
      visible: () => true,
      now: clock.now,
      random: () => 0.5,
      after: clock.after,
      arrived: (id, edge) => arrived.push({ id, edge }),
      forgotten: (id) => forgotten.push(id),
    });
    return { p, clock, arrived, forgotten, state };
  }
  const counts = (unread: boolean, decisions: number): BadgePoll => ({ kind: 'counts', counts: { unread, decisions } });

  it('says nothing at the first answer, then reports each edge once', async () => {
    const r = rig([counts(true, 1), counts(true, 1), counts(false, 0), counts(true, 0), counts(true, 2)]);
    r.p.start();
    await r.clock.advance(0);
    expect(r.arrived).toEqual([]);
    await r.clock.advance(60_000);
    expect(r.arrived).toEqual([]);
    await r.clock.advance(60_000);
    await r.clock.advance(60_000);
    expect(r.arrived).toEqual([{ id: 'b', edge: { unread: true, decisions: 0 } }]);
    await r.clock.advance(60_000);
    expect(r.arrived.at(-1)).toEqual({ id: 'b', edge: { unread: false, decisions: 2 } });
    expect(r.arrived).toHaveLength(2);
  });

  it('keeps the last answer across an unreachable poll, so a blip does not notify again', async () => {
    const r = rig([counts(true, 0), { kind: 'unreachable' }, counts(true, 0)]);
    r.p.start();
    await r.clock.advance(10 * 60_000);
    expect(r.arrived).toEqual([]);
  });

  it('forgets a profile that is dropped, made active, or when the setting goes off', async () => {
    const r = rig([counts(false, 0)]);
    r.p.start();
    await r.clock.advance(0);
    r.p.activated('b');
    expect(r.forgotten).toEqual(['b']);
    await r.clock.advance(60_000);
    r.state.targets = [];
    await r.clock.advance(60_000);
    expect(r.forgotten).toEqual(['b', 'b']);
    r.state.targets = ['b'];
    await r.clock.advance(120_000);
    r.state.enabled = false;
    r.p.settingsChanged();
    expect(r.forgotten).toEqual(['b', 'b', 'b']);
  });

  it('after a switch away, the first answer is a new baseline', async () => {
    const r = rig([counts(false, 0), counts(true, 0)]);
    r.p.start();
    await r.clock.advance(0);
    r.p.activated('b');
    // Left again: the first answer (unread) was seen in the window in force.
    await r.clock.advance(5 * 60_000);
    expect(r.arrived).toEqual([]);
  });
});

class FakeNotification implements NotificationLike {
  static supported = true;
  static made: FakeNotification[] = [];
  static isSupported(): boolean {
    return FakeNotification.supported;
  }
  readonly options: NotificationOptions;
  readonly listeners = new Map<string, () => void>();
  shown = false;
  closed = false;
  constructor(options: NotificationOptions) {
    this.options = options;
    FakeNotification.made.push(this);
  }
  on(event: 'click' | 'close', listener: () => void): this {
    this.listeners.set(event, listener);
    return this;
  }
  show(): void {
    this.shown = true;
  }
  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.listeners.get('close')?.();
  }
  click(): void {
    this.listeners.get('click')?.();
  }
}

function notices(over: { labels?: Record<string, string>; current?: Record<string, BadgeCounts>; redacted?: boolean } = {}) {
  FakeNotification.made = [];
  FakeNotification.supported = true;
  const clock = fakeClock();
  const opened: string[] = [];
  const state = { enabled: true, quiet: false, labels: over.labels ?? { a: 'Home', b: 'Work' }, current: over.current ?? { a: { unread: true, decisions: 2 }, b: { unread: true, decisions: 2 } } };
  const n = new ServerNotices({
    Notification: FakeNotification,
    icon: '/app/favicon-32.png',
    enabled: () => state.enabled,
    quiet: () => state.quiet,
    label: (id) => state.labels[id] ?? null,
    current: (id) => state.current[id] ?? null,
    open: (id) => opened.push(id),
    now: clock.now,
    after: clock.after,
    ...(over.redacted === undefined ? {} : { redacted: over.redacted }),
  });
  const shown = () => FakeNotification.made.filter((x) => x.shown);
  return { n, clock, opened, state, shown };
}

describe('ServerNotices: when a notice is shown', () => {
  const NEW: BadgeEdge = { unread: true, decisions: 0 };
  const rows: readonly [string, { enabled?: boolean; quiet?: boolean; supported?: boolean; label?: boolean; edge?: BadgeEdge }, number][] = [
    ['an edge, everything on', {}, 1],
    ['no edge at all', { edge: { unread: false, decisions: 0 } }, 0],
    ['the setting off (either of the two)', { enabled: false }, 0],
    ['do-not-disturb, a locked screen or sleep', { quiet: true }, 0],
    ['notifications not supported here', { supported: false }, 0],
    ['the profile is no longer saved', { label: false }, 0],
  ];
  it.each(rows)('%s', (_name, o, want) => {
    const r = notices();
    r.state.enabled = o.enabled ?? true;
    r.state.quiet = o.quiet ?? false;
    FakeNotification.supported = o.supported ?? true;
    if (o.label === false) r.state.labels = {};
    r.n.arrived('b', o.edge ?? NEW);
    expect(r.shown()).toHaveLength(want);
  });

  it('says only the server’s name and the fixed words', () => {
    const r = notices({ labels: { b: 'Work <b>chat</b> & co' } });
    r.n.arrived('b', { unread: true, decisions: 3 });
    const [one] = r.shown();
    expect(one?.options).toEqual({ title: 'Work ‹b›chat‹/b› ＆ co', body: 'New messages · 3 decisions waiting', icon: '/app/favicon-32.png' });
    expect(Object.keys(one?.options ?? {}).sort()).toEqual(['body', 'icon', 'title']);
  });

  it.each([
    [{ unread: true, decisions: 0 }, 'New messages'],
    [{ unread: false, decisions: 1 }, '1 decision waiting'],
    [{ unread: false, decisions: 4 }, '4 decisions waiting'],
    [{ unread: true, decisions: 2 }, 'New messages · 2 decisions waiting'],
  ])('words for %j', (edge, words) => {
    expect(serverNoticeBody(edge)).toBe(words);
  });
});

describe('ServerNotices: rate and coalescing', () => {
  it('shows at most one per profile per cadence, and coalesces the rest into one after it', async () => {
    const r = notices({ current: { b: { unread: true, decisions: 4 } } });
    r.n.arrived('b', { unread: true, decisions: 0 });
    await r.clock.advance(10_000);
    r.n.arrived('b', { unread: false, decisions: 2 });
    await r.clock.advance(10_000);
    r.n.arrived('b', { unread: false, decisions: 4 });
    expect(r.shown()).toHaveLength(1);
    await r.clock.advance(SERVER_NOTICE_GAP_MS - 20_000);
    expect(r.shown()).toHaveLength(2);
    // The held ones, merged, say what is true now, and replaced the first.
    expect(r.shown()[1]?.options.body).toBe('4 decisions waiting');
    expect(r.shown()[0]?.closed).toBe(true);
    expect(r.n.openCount).toBe(1);
  });

  it('a held notice says nothing once the server was read meanwhile', async () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: false, decisions: 1 });
    r.state.current = { b: { unread: false, decisions: 0 } };
    await r.clock.advance(SERVER_NOTICE_GAP_MS);
    expect(r.shown()).toHaveLength(1);
  });

  it('each profile has its own rate', () => {
    const r = notices();
    r.n.arrived('a', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: true, decisions: 0 });
    expect(r.shown().map((x) => x.options.title)).toEqual(['Home', 'Work']);
  });

  it('a held notice is dropped when the setting goes off, the profile is forgotten or notices go quiet', async () => {
    for (const stop of ['setting', 'forget', 'quiet'] as const) {
      const r = notices();
      r.n.arrived('b', { unread: true, decisions: 0 });
      r.n.arrived('b', { unread: false, decisions: 1 });
      if (stop === 'setting') {
        r.state.enabled = false;
        r.n.settingsChanged();
      } else if (stop === 'forget') r.n.forget('b');
      else r.state.quiet = true;
      await r.clock.advance(SERVER_NOTICE_GAP_MS);
      expect(r.shown()).toHaveLength(1);
      if (stop !== 'quiet') expect(r.shown()[0]?.closed).toBe(true);
    }
  });
});

describe('ServerNotices: a click', () => {
  it('routes to the profile the notice is about, once, and closes it', () => {
    const r = notices();
    r.n.arrived('a', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: false, decisions: 1 });
    const [home, work] = r.shown();
    work?.click();
    expect(r.opened).toEqual(['b']);
    expect(work?.closed).toBe(true);
    work?.click();
    home?.click();
    expect(r.opened).toEqual(['b', 'a']);
  });

  it('routes nowhere from a notice that was replaced or forgotten', async () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 0 });
    const first = r.shown()[0];
    await r.clock.advance(SERVER_NOTICE_GAP_MS);
    r.n.arrived('b', { unread: false, decisions: 1 });
    first?.click();
    expect(r.opened).toEqual([]);
    const second = r.shown()[1];
    r.n.forget('b');
    second?.click();
    expect(r.opened).toEqual([]);
  });

  it('closeAll closes every notice (lock, quit)', () => {
    const r = notices();
    r.n.arrived('a', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.n.closeAll();
    expect(r.shown().every((x) => x.closed)).toBe(true);
    expect(r.n.openCount).toBe(0);
  });
});

// What crosses: nothing. The notices have no window or web contents to send
// to (ServerNoticesDeps has none), and the profiles view the renderer gets is
// pinned in badges.test.ts ("what the view carries"): id, label, host,
// origin, account, active, signIn, and badges of exactly { unread, decisions }.
describe('ServerNotices: what reaches a renderer', () => {
  it('a notice and its click send nothing but the profile id to main’s own switch', () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 1 });
    r.shown()[0]?.click();
    expect(r.opened).toEqual(['b']);
    expect(JSON.stringify(r.shown()[0]?.options)).not.toMatch(/token|origin|http/i);
  });
});

describe('ServerNotices: held notices and the poll (review of #3080)', () => {
  it('closeAll drops a held notice too', async () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: false, decisions: 1 });
    // The person dismissed the first: only the held one is left.
    r.shown()[0]?.close();
    expect(r.n.openCount).toBe(0);
    r.n.closeAll();
    await r.clock.advance(SERVER_NOTICE_GAP_MS);
    expect(r.shown()).toHaveLength(1);
  });

  it('a held notice is not shown when the setting is off by the time the gap ends, even untold', async () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.n.arrived('b', { unread: false, decisions: 1 });
    r.state.enabled = false;
    await r.clock.advance(SERVER_NOTICE_GAP_MS);
    expect(r.shown()).toHaveLength(1);
  });

  it.each([
    ['ended', { kind: 'ended' }],
    ['ineligible', { kind: 'ineligible' }],
  ] as const)('the poller forgets a profile whose poll answers %s, which closes its notice', async (_name, answer) => {
    const clock = fakeClock();
    const forgotten: string[] = [];
    const p = new BadgePoller({
      targets: () => ['b'],
      poll: () => Promise.resolve(answer),
      enabled: () => true,
      visible: () => true,
      now: clock.now,
      random: () => 0.5,
      after: clock.after,
      forgotten: (id) => forgotten.push(id),
    });
    p.start();
    await clock.advance(0);
    expect(forgotten).toEqual(['b']);
  });
});

// The lock, through the real lifecycle rules wired as app.ts wires them
// (lifecycleNoticeHooks): Linux reports it through logind or the idle poll,
// Windows through powerMonitor and its read at start and resume; macOS has
// only powerMonitor's own event.
describe('ServerNotices: the lock (review of #3080)', () => {
  function locked() {
    const r = notices();
    const messages: boolean[] = [];
    const hooks = lifecycleNoticeHooks({ setLocked: (l: boolean) => messages.push(l) }, () => r.n);
    const rules = new Lifecycle({
      voice: { state: () => ({ status: 'idle' }), setMute: () => Promise.resolve({ ok: true }), leave: () => Promise.resolve(), setLockMuted: () => undefined },
      companion: { end: () => Promise.resolve() },
      notifications: hooks.notifications,
      lockChanged: hooks.lockChanged,
      log: () => undefined,
    });
    return { ...r, rules, messages };
  }

  it('on Linux, a logind lock closes the notice and holds new ones until unlock', async () => {
    const r = locked();
    r.rules.observe('available');
    r.n.arrived('b', { unread: true, decisions: 0 });
    expect(r.shown()[0]?.options.title).toBe('Work');
    await r.rules.lockSignal('logind', true);
    expect(r.shown()[0]?.closed).toBe(true);
    expect(r.n.openCount).toBe(0);
    r.n.arrived('a', { unread: true, decisions: 0 });
    expect(r.shown()).toHaveLength(1);
    await r.rules.lockSignal('logind', false);
    r.n.arrived('a', { unread: true, decisions: 0 });
    expect(r.shown()).toHaveLength(2);
    // The message notifications are told as before.
    expect(r.messages).toEqual([true, false, true, false]);
  });

  it('the idle poll’s lock closes it too', async () => {
    const r = locked();
    r.rules.observe('available');
    r.n.arrived('b', { unread: true, decisions: 0 });
    await r.rules.lockSignal('idle', true);
    expect(r.n.openCount).toBe(0);
  });

  it('lost lock observation closes every notice, and later ones are titled Conch, not the server', () => {
    const r = locked();
    r.rules.observe('available');
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.rules.observe('unavailable');
    expect(r.shown()[0]?.closed).toBe(true);
    r.n.arrived('a', { unread: true, decisions: 0 });
    expect(r.shown()[1]?.options).toEqual({ title: 'Conch', body: 'New messages', icon: '/app/favicon-32.png' });
    // A click on it still routes to its profile.
    r.shown()[1]?.click();
    expect(r.opened).toEqual(['a']);
  });

  it('at start-up, before the lock is observed, a notice is titled Conch (issue #3095)', () => {
    // As app.ts makes it: the rules exist first and have already told the
    // message notifications; the notices start from the rules' state.
    const rules = new Lifecycle({
      voice: { state: () => ({ status: 'idle' }), setMute: () => Promise.resolve({ ok: true }), leave: () => Promise.resolve(), setLockMuted: () => undefined },
      companion: { end: () => Promise.resolve() },
      notifications: { setLocked: () => undefined },
      log: () => undefined,
    });
    const r = notices({ redacted: rules.locked || rules.lockObservation === 'unavailable' });
    r.n.arrived('b', { unread: true, decisions: 0 });
    expect(r.shown()[0]?.options).toEqual({ title: 'Conch', body: 'New messages', icon: '/app/favicon-32.png' });
  });

  it('on Windows, a lock read at resume with no event closes the notice', () => {
    const r = locked();
    const listeners = new Map<WindowsPowerEvent, () => void>();
    let idle = 'active';
    const watcher = new WindowsLifecycle({
      rules: r.rules,
      powerMonitor: {
        on: (event: WindowsPowerEvent, listener: () => void) => listeners.set(event, listener),
        removeListener: () => undefined,
        getSystemIdleState: () => idle,
      },
    });
    watcher.start();
    r.n.arrived('b', { unread: true, decisions: 0 });
    expect(r.n.openCount).toBe(1);
    idle = 'locked';
    listeners.get('resume')?.();
    expect(r.n.openCount).toBe(0);
  });

  it('on macOS, powerMonitor’s own lock closes and holds until its unlock', () => {
    const r = notices();
    r.n.arrived('b', { unread: true, decisions: 0 });
    r.n.setScreenLocked('powerMonitor', true);
    expect(r.n.openCount).toBe(0);
    r.n.arrived('a', { unread: true, decisions: 0 });
    expect(r.shown()).toHaveLength(1);
    r.n.setScreenLocked('powerMonitor', false);
    r.n.arrived('a', { unread: true, decisions: 0 });
    expect(r.shown()).toHaveLength(2);
  });
});
