// The tab's one person-stream connection: shared by calls and DMs, ordered per
// connection, and closed with its last subscriber. A fake socket and a fake
// clock stand in for the network.
import { describe, expect, it } from 'vitest';
import type { SocketEvents } from './feed';
import { createPersonHub, type PersonEvent } from './personHub';

const snapshotFrame = JSON.stringify({ schema: 'conch.dm_snapshot.v1', conversations: [], more: false, taken_at: '2026-11-19T10:05:00.000Z', dms_enabled: true });

function harness() {
  const sockets: { events: SocketEvents; closed: boolean }[] = [];
  const timers: { run: () => void; ms: number; live: boolean }[] = [];
  const hub = createPersonHub({
    open: (events) => {
      const socket = { events, closed: false };
      sockets.push(socket);
      return Promise.resolve({ ok: true as const, value: { close: () => { socket.closed = true; } } });
    },
    clock: {
      setTimeout: (run, ms) => { timers.push({ run, ms, live: true }); return timers.length - 1; },
      clearTimeout: (handle) => { const t = timers[handle as number]; if (t) t.live = false; },
    },
  });
  const settle = () => new Promise<void>((resolve) => { queueMicrotask(resolve); });
  const record = () => {
    const seen: PersonEvent[] = [];
    return { seen, receive: (event: PersonEvent) => { seen.push(event); } };
  };
  // Fires the newest live timer that is not the 60 s silence watchdog.
  const fire = () => { const t = timers.filter((x) => x.live && x.ms < 60_000).at(-1); if (t) { t.live = false; t.run(); } };
  return { hub, sockets, settle, record, timers, fire };
}

describe('the person hub', () => {
  it('opens one socket for every subscriber and tells each the same frames in order', async () => {
    const h = harness();
    const a = h.record();
    const b = h.record();
    const leaveA = h.hub.subscribe(a);
    await h.settle();
    h.sockets[0]?.events.onOpen();
    // The second joins a connection that has no frame yet: no second socket.
    const leaveB = h.hub.subscribe(b);
    h.sockets[0]?.events.onFrame(snapshotFrame);
    expect(h.sockets).toHaveLength(1);
    expect(a.seen.map((e) => ('frame' in e ? e.frame.kind : Object.keys(e).find((k) => k !== 'connection')))).toEqual(['connecting', 'open', 'snapshot']);
    expect(b.seen.map((e) => ('frame' in e ? e.frame.kind : Object.keys(e).find((k) => k !== 'connection')))).toEqual(['connecting', 'open', 'snapshot']);
    leaveA();
    expect(h.sockets[0]?.closed).toBe(false);
    leaveB();
    expect(h.sockets[0]?.closed).toBe(true);
  });

  it('lets a subscriber without a need for the snapshot join a connection that carries frames', async () => {
    const h = harness();
    h.hub.subscribe(h.record());
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onFrame(snapshotFrame);
    const late = h.record();
    h.hub.subscribe(late);
    await h.settle();
    expect(h.sockets).toHaveLength(1);
    expect(late.seen.map((e) => Object.keys(e).find((k) => k !== 'connection'))).toEqual(['connecting', 'open']);
  });

  it('reconnects for a subscriber that needs the snapshot and joins after frames', async () => {
    const h = harness();
    const a = h.record();
    const b = h.record();
    h.hub.subscribe(a);
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onFrame(snapshotFrame);
    h.hub.subscribe({ ...b, needsSnapshot: true });
    await h.settle();
    expect(h.sockets).toHaveLength(2);
    expect(h.sockets[0]?.closed).toBe(true);
    h.sockets[1]?.events.onOpen();
    h.sockets[1]?.events.onFrame(snapshotFrame);
    // Each subscriber sees the new connection's number and a snapshot.
    for (const who of [a, b]) {
      const last = who.seen.at(-1);
      expect(last !== undefined && 'frame' in last && last.frame.kind).toBe('snapshot');
      expect(last?.connection).toBe(2);
    }
  });

  it('ignores a frame of a connection it has left, and reports the loss', async () => {
    const h = harness();
    const a = h.record();
    h.hub.subscribe(a);
    await h.settle();
    const old = h.sockets[0];
    old?.events.onOpen();
    old?.events.onClose(1006);
    expect(a.seen.at(-1)).toEqual({ connection: 1, disconnected: true });
    const count = a.seen.length;
    old?.events.onFrame(snapshotFrame);
    expect(a.seen).toHaveLength(count);
  });

  it('reports a policy close as lost access and opens fresh for a later subscriber', async () => {
    const h = harness();
    const a = h.record();
    h.hub.subscribe(a);
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onClose(1008);
    expect(a.seen.at(-1)).toEqual({ connection: 1, accessLost: true });
    h.hub.subscribe(h.record());
    await h.settle();
    expect(h.sockets).toHaveLength(2);
  });

  it('neither opens nor keeps a connection for a passive subscriber, which hears the one others hold', async () => {
    const h = harness();
    const quiet = h.record();
    const leaveQuiet = h.hub.subscribe({ ...quiet, passive: true });
    await h.settle();
    expect(h.sockets).toHaveLength(0);
    const leave = h.hub.subscribe(h.record());
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onFrame(snapshotFrame);
    expect(quiet.seen.map((e) => Object.keys(e).find((k) => k !== 'connection'))).toEqual(['connecting', 'open', 'frame']);
    leave();
    expect(h.sockets[0]?.closed).toBe(true);
    // The next one opens a fresh connection, and the passive one hears it too.
    const leaveNext = h.hub.subscribe(h.record());
    await h.settle();
    expect(h.sockets).toHaveLength(2);
    expect(quiet.seen.at(-1)).toEqual({ connection: 2, connecting: true });
    // Leaving, it closes nothing.
    leaveQuiet();
    expect(h.sockets[1]?.closed).toBe(false);
    leaveNext();
    expect(h.sockets[1]?.closed).toBe(true);
  });

  it('does not ask again for a passive subscriber after access was lost', async () => {
    const h = harness();
    h.hub.subscribe(h.record());
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onClose(1008);
    h.hub.subscribe({ ...h.record(), passive: true });
    await h.settle();
    expect(h.sockets).toHaveLength(1);
  });

  it('caps the reconnect wait at 3 s while a subscriber has an unsettled call, and not otherwise', async () => {
    for (const urgent of [true, false]) {
      const h = harness();
      h.hub.subscribe({ ...h.record(), urgent: () => urgent });
      await h.settle();
      // Fail several attempts so the backoff grows past 3 s.
      for (let i = 0; i < 4; i++) {
        h.sockets[i]?.events.onClose(1006);
        h.fire();
        await h.settle();
      }
      h.sockets[4]?.events.onClose(1006);
      const wait = h.timers.filter((x) => x.live && x.ms < 60_000).at(-1)?.ms;
      expect(wait).toBe(urgent ? 3_000 : 16_000);
    }
  });

  it('treats a slow-subscriber 1008 as a lost socket to reopen, and any other 1008 as lost access', async () => {
    const h = harness();
    const a = h.record();
    h.hub.subscribe(a);
    await h.settle();
    h.sockets[0]?.events.onOpen();
    h.sockets[0]?.events.onClose(1008, 'subscriber too slow');
    expect(a.seen.at(-1)).toEqual({ connection: 1, disconnected: true });
    h.fire();
    await h.settle();
    expect(h.sockets).toHaveLength(2);
    h.sockets[1]?.events.onOpen();
    h.sockets[1]?.events.onClose(1008, 'session ended');
    expect(a.seen.at(-1)).toEqual({ connection: 2, accessLost: true });
  });

  it('replaces a connection of another account: scoped subscribers hear access lost, unscoped ones stay', async () => {
    const h = harness();
    const old = h.record();
    const bare = h.record();
    const next = h.record();
    h.hub.subscribe({ ...old, scope: 'a|1' });
    h.hub.subscribe(bare);
    await h.settle();
    h.hub.subscribe({ ...next, scope: 'a|2' });
    await h.settle();
    expect(old.seen.at(-1)).toEqual({ connection: 1, accessLost: true });
    expect(h.sockets[0]?.closed).toBe(true);
    expect(h.sockets).toHaveLength(2);
    expect(bare.seen.at(-1)).toEqual({ connection: 2, connecting: true });
    expect(next.seen.at(-1)).toEqual({ connection: 2, connecting: true });
  });
});
