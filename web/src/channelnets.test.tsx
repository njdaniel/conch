// The open channel's nets: a failed read is tried again, and they are read
// again after a reconnect (issue #3599). The requests and the socket are faked
// at the api module, and the clock is Vitest's. No network, no browser.
import { act, cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from 'vitest';
import * as api from './api';
import type { SocketEvents } from './state/feed';
import { useLiveChannel } from './useLiveChannel';

vi.mock('./api', async (importOriginal) => ({
  ...(await importOriginal<typeof api>()),
  listNets: vi.fn(),
  loadMessages: vi.fn(),
  loadChannelNotices: vi.fn(),
  openSocket: vi.fn(),
}));

type Nets = Awaited<ReturnType<typeof api.listNets>>;

const at = '2026-10-14T10:42:00Z';
const meId = 2;
const nets = (name: string, role: 'member' | 'monitor' = 'member'): Nets => ({
  ok: true,
  value: [{ id: 5, channel_id: 7, name, members: [{ principal_id: meId, role }], created_at: at }],
});
const offline: Nets = { ok: false, failure: 'network' };
const serverError: Nets = { ok: false, failure: 'invalid', status: 500 };
const missing: Nets = { ok: false, failure: 'invalid', status: 404, code: api.channelNotFound };
const refused: Nets = { ok: false, failure: 'unauthorized' };

let sockets: SocketEvents[] = [];

// The answers in order; the last one repeats.
function answers(...list: (Nets | Promise<Nets>)[]) {
  let next = 0;
  vi.mocked(api.listNets).mockImplementation(() => Promise.resolve(list[Math.min(next++, list.length - 1)] ?? offline));
}

function held() {
  let answer: (nets: Nets) => void = () => {};
  const promise = new Promise<Nets>((resolve) => {
    answer = resolve;
  });
  return { promise, answer };
}

const asked = () => vi.mocked(api.listNets).mock.calls.length;

// Runs the timers due in the next ms, and whatever the answers set off.
async function pass(ms = 0) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}

const stable = {
  nameOf: (id: number) => (id === 7 ? 'general' : 'ops'),
  me: { id: meId, name: 'ada', kind: 'human' as const },
  members: [],
  getAfter: () => 0,
  getOldest: () => null,
  dispatchChat: () => {},
  dispatchConnection: () => {},
  onLost: () => {},
  onRenamed: () => {},
};

async function open() {
  const onUnauthorized = vi.fn();
  const onMissing = vi.fn();
  const hook = renderHook(
    ({ channelId }) => useLiveChannel({ ...stable, channel: stable.nameOf(channelId), channelId, onUnauthorized, onMissing }),
    { initialProps: { channelId: 7 } },
  );
  await pass();
  return { ...hook, onUnauthorized, onMissing };
}

// The socket drops and the next one opens.
async function reconnect() {
  const count = sockets.length;
  act(() => {
    sockets.at(-1)?.onClose(1006);
  });
  await pass(30_000);
  expect(sockets.length).toBeGreaterThan(count);
  act(() => {
    sockets.at(-1)?.onOpen();
  });
  await pass();
}

async function connect() {
  act(() => {
    sockets.at(-1)?.onOpen();
  });
  await pass();
}

beforeEach(() => {
  vi.useFakeTimers();
  sockets = [];
  vi.mocked(api.loadMessages).mockResolvedValue({ ok: true, value: [] });
  vi.mocked(api.loadChannelNotices).mockResolvedValue({ ok: true, value: [] });
  vi.mocked(api.openSocket).mockImplementation((_channel, _after, events) => {
    sockets.push(events);
    return Promise.resolve({ ok: true, value: { close: () => {} } });
  });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.resetAllMocks();
});

describe("the open channel's nets", () => {
  it('tries a failed read again after 1, 2, 4, 8 and then 15 s until it succeeds', async () => {
    // The longest of each spread wait (issue #3810).
    const random = vi.spyOn(Math, 'random').mockReturnValue(1);
    onTestFinished(() => { random.mockRestore(); });
    answers(offline, serverError, offline, offline, offline, offline, nets('alpha'));
    const { result } = await open();
    let count = 1;
    for (const wait of [1000, 2000, 4000, 8000, 15000, 15000]) {
      await pass(wait - 1);
      expect(asked()).toBe(count);
      expect(result.current.netsFor).toBeNull();
      await pass(1);
      expect(asked()).toBe(++count);
    }
    expect(result.current.nets.get(5)).toBe('alpha');
    expect(result.current.netsFor).toBe(7);
    await pass(60_000);
    expect(asked()).toBe(count);
  });

  it('keeps the names known after a reconnect until the new answer, then has the new name', async () => {
    const second = held();
    answers(nets('alpha'), second.promise);
    const { result } = await open();
    await connect();
    await reconnect();
    expect(asked()).toBe(2);
    expect(result.current.nets.get(5)).toBe('alpha');
    expect(result.current.netsFor).toBe(7);
    second.answer(nets('bravo'));
    await pass();
    expect(result.current.nets.get(5)).toBe('bravo');
  });

  it('keeps the names known while the read after a reconnect fails, and tries it again', async () => {
    answers(nets('alpha'), offline, nets('bravo'));
    const { result } = await open();
    await connect();
    await reconnect();
    expect(result.current.nets.get(5)).toBe('alpha');
    await pass(1000);
    expect(result.current.nets.get(5)).toBe('bravo');
  });

  it('keeps the same Map and Set when nothing changed, and replaces the one that did', async () => {
    answers(nets('alpha'), nets('alpha'), nets('alpha', 'monitor'), { ok: true, value: [] });
    const { result } = await open();
    await connect();
    const before = result.current;
    await reconnect();
    expect(asked()).toBe(2);
    expect(result.current.nets).toBe(before.nets);
    expect(result.current.monitored).toBe(before.monitored);
    await reconnect();
    expect(result.current.nets).toBe(before.nets);
    expect([...result.current.monitored]).toEqual([5]);
    await reconnect();
    expect(result.current.nets.size).toBe(0);
    expect(result.current.monitored.size).toBe(0);
  });

  it('drops an answer from before a reconnect', async () => {
    const first = held();
    answers(nets('alpha'), first.promise, nets('charlie'));
    const { result } = await open();
    await connect();
    await reconnect();
    await reconnect();
    expect(result.current.nets.get(5)).toBe('charlie');
    first.answer(nets('bravo'));
    await pass();
    expect(result.current.nets.get(5)).toBe('charlie');
  });

  it('asks no more for a channel that was left', async () => {
    answers(offline, offline, nets('ops net'));
    const { rerender } = await open();
    await pass(1000);
    expect(asked()).toBe(2);
    rerender({ channelId: 8 });
    await pass(60_000);
    expect(vi.mocked(api.listNets).mock.calls).toEqual([[{ name: 'general', id: 7 }], [{ name: 'general', id: 7 }], [{ name: 'ops', id: 8 }]]);
  });

  it('asks no more once the page has gone', async () => {
    answers(offline);
    const { unmount } = await open();
    await pass(1000);
    expect(asked()).toBe(2);
    unmount();
    await pass(60_000);
    expect(asked()).toBe(2);
  });

  it.each([
    ['nets', nets('alpha')],
    ['a failure', offline],
  ])('drops a late answer with %s for a channel that was left', async (_what, late) => {
    const first = held();
    answers(first.promise, offline, nets('ops net'));
    const { result, rerender } = await open();
    rerender({ channelId: 8 });
    await pass();
    first.answer(late);
    await pass();
    expect(result.current.netsFor).toBeNull();
    expect(result.current.nets.size).toBe(0);
    await pass(60_000);
    expect(vi.mocked(api.listNets).mock.calls).toEqual([[{ name: 'general', id: 7 }], [{ name: 'ops', id: 8 }], [{ name: 'ops', id: 8 }]]);
    expect(result.current.nets.get(5)).toBe('ops net');
  });

  it('signs out on a refused sign-in and asks no more', async () => {
    answers(offline, refused);
    const { onUnauthorized } = await open();
    await pass(1000);
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
    await pass(60_000);
    expect(asked()).toBe(2);
  });

  it('tells the page of a channel not found, and asks again', async () => {
    answers(missing, nets('alpha'));
    const { result, onMissing } = await open();
    expect(onMissing).toHaveBeenCalledWith(7);
    await pass(1000);
    expect(result.current.nets.get(5)).toBe('alpha');
  });
});
