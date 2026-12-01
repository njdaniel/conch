// The tab's one person-stream connection: shared by calls and DMs, ordered per
// connection, and closed with its last subscriber. A fake socket and a fake
// clock stand in for the network.
import { describe, expect, it } from 'vitest';
import type { SocketEvents } from './feed';
import { createPersonHub, type PersonEvent } from './personHub';

const snapshotFrame = JSON.stringify({ schema: 'conch.dm_snapshot.v1', conversations: [], more: false, taken_at: '2026-11-19T10:05:00.000Z', dms_enabled: true });

function harness() {
  const sockets: { events: SocketEvents; closed: boolean }[] = [];
  const timers = new Map<number, () => void>();
  let next = 0;
  const hub = createPersonHub({
    open: (events) => {
      const socket = { events, closed: false };
      sockets.push(socket);
      return Promise.resolve({ ok: true as const, value: { close: () => { socket.closed = true; } } });
    },
    clock: {
      setTimeout: (run) => { timers.set(++next, run); return next; },
      clearTimeout: (handle) => { timers.delete(handle as number); },
    },
  });
  const settle = () => new Promise<void>((resolve) => { queueMicrotask(resolve); });
  const record = () => {
    const seen: PersonEvent[] = [];
    return { seen, receive: (event: PersonEvent) => { seen.push(event); } };
  };
  // Fires the shortest wait: the reconnect delay, not the silence watchdog.
  return { hub, sockets, settle, record, timers };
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
});
