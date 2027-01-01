// The DM adapter on the per-person stream (issue #2253): frames reach the
// listener as they arrive, a drop reports a loss and the next snapshot a
// resync, polling runs only while the stream is not connected, and DMs and
// calls share one socket.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { SocketEvents } from '../state/feed';
import { privateCallAPI } from '../calls/api';
import { dmApi, type DmFrame } from './api';
import { fixture, peerMessage, snapshot } from './testkit';

const sockets: { events: SocketEvents; closed: boolean }[] = [];
vi.mock('../api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api')>();
  return {
    ...actual,
    openPersonSocket: (events: SocketEvents) => {
      const socket = { events, closed: false };
      sockets.push(socket);
      return Promise.resolve({ ok: true as const, value: { close: () => { socket.closed = true; } } });
    },
  };
});

beforeEach(() => {
  vi.useFakeTimers();
  sockets.length = 0;
  Object.defineProperty(document, 'visibilityState', { value: 'visible', configurable: true });
});
// A test that fails before its own stop() must not leave a subscriber on the
// tab's one hub for the next test.
const stops: (() => void)[] = [];
const live = (listener: Parameters<typeof dmApi.live>[0]) => {
  const stop = dmApi.live(listener);
  stops.push(stop);
  return stop;
};
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
  vi.useRealTimers();
});

const flush = () => vi.advanceTimersByTimeAsync(0);
const send = (index: number, doc: object) => { sockets[index]?.events.onFrame(JSON.stringify(doc)); };

describe('dmApi.live on the person stream', () => {
  it('delivers the snapshot, then message, edit, removal and changed frames in order', async () => {
    const seen: DmFrame[] = [];
    const stop = live((frame) => { seen.push(frame); });
    await flush();
    sockets[0]?.events.onOpen();
    const message = peerMessage();
    send(0, snapshot());
    send(0, message);
    send(0, { schema: 'conch.dm_message_edited.v1', message: { ...message, revision: 2, body: 'edited', edited_at: '2026-11-19T09:02:00.000Z' } });
    send(0, { schema: 'conch.dm_message_removed.v1', message: { ...message, revision: 3, body: 'removed', removed: true } });
    send(0, { schema: 'conch.dm_changed.v1', conversation_id: 12, kind: 'read' });
    expect(seen.map((f) => f.type)).toEqual(['snapshot', 'message', 'edited', 'removed', 'changed']);
    stop();
  });

  it('reports the settings signal without content, and ignores a frame it does not know', async () => {
    const seen: DmFrame[] = [];
    const stop = live((frame) => { seen.push(frame); });
    await flush();
    sockets[0]?.events.onOpen();
    send(0, snapshot());
    send(0, { ...fixture<object>('dm-settings-changed-v1'), dms_enabled: false });
    send(0, { schema: 'conch.dm_settings_changed.v2' });
    expect(seen.slice(1)).toEqual([{ type: 'settings' }]);
    stop();
  });

  it('polls only while the stream is disconnected, and a reconnect resyncs from its snapshot', async () => {
    const seen: DmFrame[] = [];
    const stop = live((frame) => { seen.push(frame); });
    await flush();
    // Not connected yet: the fallback runs.
    await vi.advanceTimersByTimeAsync(15_000);
    expect(seen.filter((f) => f.type === 'poll')).toHaveLength(1);
    sockets[0]?.events.onOpen();
    send(0, snapshot());
    await vi.advanceTimersByTimeAsync(45_000);
    expect(seen.filter((f) => f.type === 'poll')).toHaveLength(1);
    // The socket drops: a loss is reported and polling resumes.
    sockets[0]?.events.onClose(1006);
    expect(seen.at(-1)).toEqual({ type: 'lost' });
    await vi.advanceTimersByTimeAsync(15_000);
    expect(seen.filter((f) => f.type === 'poll').length).toBeGreaterThan(1);
    const polls = seen.filter((f) => f.type === 'poll').length;
    // The reconnect's snapshot stops the polling and carries the resync.
    await vi.advanceTimersByTimeAsync(1_000);
    sockets[1]?.events.onOpen();
    send(1, snapshot());
    expect(seen.at(-1)?.type).toBe('snapshot');
    await vi.advanceTimersByTimeAsync(45_000);
    expect(seen.filter((f) => f.type === 'poll')).toHaveLength(polls);
    stop();
  });

  it('does not poll while hidden, and stops with the last subscription', async () => {
    const seen: DmFrame[] = [];
    const stop = live((frame) => { seen.push(frame); });
    await flush();
    Object.defineProperty(document, 'visibilityState', { value: 'hidden', configurable: true });
    await vi.advanceTimersByTimeAsync(30_000);
    expect(seen).toEqual([]);
    stop();
    expect(sockets[0]?.closed).toBe(true);
  });

  it('shares one socket with the call subscription', async () => {
    const stopDm = live(() => undefined);
    const binding = new AbortController();
    privateCallAPI.subscribe({ origin: 'https://a.example', account: 3 }, () => undefined, binding.signal);
    await flush();
    expect(sockets).toHaveLength(1);
    binding.abort();
    expect(sockets[0]?.closed).toBe(false);
    stopDm();
    expect(sockets[0]?.closed).toBe(true);
  });
});
