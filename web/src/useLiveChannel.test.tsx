import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import * as api from './api';
import type { ChannelMemberV1 } from './schema/channel';
import type { MessageV2 } from './schema/message';
import type { SocketEvents } from './state/feed';
import { chatFor, chatReducer, initialChat, lastId, oldestId, ordered, type ChatAction } from './state/messages';
import { useLiveChannel } from './useLiveChannel';

const member: ChannelMemberV1 = { principal_id: 7, name: 'Ada', kind: 'human', created_at: '2026-12-07T12:00:00Z' };
const noop = () => {};

it('uses each replacement member row for the picture, including the viewer and a removed hash', () => {
  const initialProps: { members: readonly ChannelMemberV1[] } = { members: [{ ...member, avatar_sha256: 'first' }, { ...member, principal_id: 8, name: 'Bea' }] };
  const { result, rerender, unmount } = renderHook(({ members }: { members: readonly ChannelMemberV1[] }) => useLiveChannel({
    channel: null, channelId: null, nameOf: () => null,
    me: { id: 7, name: 'New Ada', kind: 'human' }, members,
    getAfter: () => 0, getOldest: () => null, dispatchChat: noop, dispatchConnection: noop,
    onUnauthorized: noop, onLost: noop, onRenamed: noop, onMissing: noop,
  }), { initialProps });
  expect(result.current.people.get(7)).toMatchObject({ name: 'New Ada', avatar: 'first' });
  expect(result.current.people.get(8)?.avatar).toBeNull();
  rerender({ members: [{ ...member, avatar_sha256: 'second' }, { ...member, principal_id: 8, name: 'Bea', avatar_sha256: 'another' }] });
  expect(result.current.people.get(7)?.avatar).toBe('second');
  expect(result.current.people.get(8)?.avatar).toBe('another');
  rerender({ members: [member] });
  expect(result.current.people.get(7)?.avatar).toBeNull();
  expect(result.current.people.has(8)).toBe(false);
  unmount();
});

// Issue #3815: what is read again after a break, and what the page holds then.
// The server is a list of messages behind a fake api, the reducer is the real
// one, and `reading` stands for the conversation on the page.
describe('the messages after a break', () => {
  const author = 3;
  const text = (id: number, extra: Partial<MessageV2> = {}): MessageV2 => ({
    schema: 'conch.message.v2', id, channel_id: 7, author_id: author, body: `m${String(id)}`, created_at: '2026-12-07T12:00:00Z', ...extra,
  });
  const upTo = (n: number) => Array.from({ length: n }, (_, i) => text(i + 1));

  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  async function open(loaded: number) {
    const world = {
      server: upTo(loaded),
      state: initialChat,
      // What each history read asked for: the id it is below, or the newest.
      asked: [] as (number | 'newest')[],
      // Holds the answers, as they were when asked for, until let go.
      held: null as (() => void)[] | null,
      failures: 0,
      sockets: [] as SocketEvents[],
      // Where the reader is: null at the newest message.
      from: null as number | null,
      view: null as number | null,
    };
    const ids = () => ordered(chatFor(world.state, 'general')).map((m) => m.id);
    const body = (id: number) => chatFor(world.state, 'general').byId.get(id)?.body;
    vi.spyOn(api, 'listNets').mockResolvedValue({ ok: true, value: [] });
    vi.spyOn(api, 'loadChannelNotices').mockResolvedValue({ ok: true, value: [] });
    vi.spyOn(api, 'openSocket').mockImplementation((_channel, _after, events) => {
      world.sockets.push(events);
      return Promise.resolve({ ok: true, value: { close: noop } });
    });
    vi.spyOn(api, 'loadMessages').mockImplementation(async (_channel, before) => {
      world.asked.push(before ?? 'newest');
      if (world.failures > 0) {
        world.failures--;
        return { ok: false, failure: 'network' };
      }
      const value = world.server.filter((m) => before === undefined || m.id < before).slice(-api.historyLimit);
      const waiting = world.held;
      if (waiting !== null) await new Promise<void>((resolve) => waiting.push(resolve));
      return { ok: true, value };
    });
    const dispatchChat = (action: ChatAction) => { world.state = chatReducer(world.state, action); };
    const nameOf = () => 'general';
    const me = { id: 7, name: 'Ada', kind: 'human' } as const;
    const members: readonly ChannelMemberV1[] = [];
    const getAfter = () => lastId(chatFor(world.state, 'general'));
    const getOldest = () => oldestId(chatFor(world.state, 'general'));
    const { result, unmount } = renderHook(() => useLiveChannel({
      channel: 'general', channelId: 7, nameOf, me, members, getAfter, getOldest, dispatchChat, dispatchConnection: noop,
      onUnauthorized: noop, onLost: noop, onRenamed: noop, onMissing: noop,
    }));
    result.current.reading.current = { wants: () => ({ from: world.from, view: world.view }), note: noop };
    const settle = (ms = 0) => act(() => vi.advanceTimersByTimeAsync(ms));
    const socket = () => world.sockets[world.sockets.length - 1] as SocketEvents;
    await settle();
    act(() => { socket().onOpen(); });
    for (let held = 100; held < loaded; held += 100) {
      act(() => { result.current.loadOlder(); });
      await settle();
    }
    expect(ids()).toHaveLength(loaded);
    return {
      world, ids, body, settle, result, unmount, socket, dispatch: dispatchChat,
      frame: (message: MessageV2) => { act(() => { socket().onFrame(JSON.stringify(message)); }); },
      // The connection breaks; what happens meanwhile; it is back.
      back: async (meanwhile: () => void = noop) => {
        act(() => { socket().onClose(1006); });
        meanwhile();
        world.asked = [];
        await settle(1000);
        act(() => { socket().onOpen(); });
        await settle();
      },
      // Lets the answers go, all or one of them.
      release: async (which?: number) => {
        const go = which === undefined ? world.held?.splice(0) : world.held?.splice(which, 1);
        go?.forEach((each) => { each(); });
        await settle();
      },
    };
  }

  // The reader's place (from: one view above it, view: the newest on screen)
  // and how often the server is asked.
  it.each([
    { name: 'at the newest of 100', loaded: 100, from: null, view: null, reads: 1, first: 1 },
    { name: 'at the newest of 300', loaded: 300, from: null, view: null, reads: 1, first: 201 },
    { name: 'at the newest of 2000', loaded: 2000, from: null, view: null, reads: 1, first: 1901 },
    { name: 'within the newest 100 of 300', loaded: 300, from: 220, view: null, reads: 1, first: 201 },
    { name: '150 up of 300', loaded: 300, from: 140, view: 160, reads: 3, first: 61 },
    { name: 'at the top of 300', loaded: 300, from: 1, view: 12, reads: 4, first: 1 },
    { name: 'at the top of 2000', loaded: 2000, from: 1, view: 12, reads: 21, first: 1 },
  ])('asks $reads times for a reader $name, and misses nothing', async ({ loaded, from, view, reads, first }) => {
    const page = await open(loaded);
    Object.assign(page.world, { from, view });
    await page.back();
    expect(page.world.asked).toHaveLength(reads);
    expect(page.ids()).toEqual(Array.from({ length: loaded - first + 1 }, (_, i) => first + i));
    expect(page.result.current.status).toBe('open');
    expect(page.result.current.rereading).toBe(false);
  });

  it('joins what was read to more than 100 new messages, with the edits and removals of the break', async () => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30 });
    await page.back(() => {
      page.world.server = upTo(450).filter((m) => m.id !== 20).map((m) => {
        if (m.id === 15 || m.id === 150 || m.id === 350) return { ...m, body: 'edited', edited_at: '2026-12-07T12:01:00Z' };
        return m.id === 25 || m.id === 160 || m.id === 260 ? { ...m, body: 'gone', removed: true } : m;
      });
    });
    // 20 is one the reader may no longer see: it is not there at all.
    expect(page.ids()).toEqual(upTo(450).map((m) => m.id).filter((id) => id !== 20));
    expect([15, 150, 350].map(page.body)).toEqual(['edited', 'edited', 'edited']);
    expect([25, 160, 260].map(page.body)).toEqual(['gone', 'gone', 'gone']);
  });

  it.each([
    { name: 'the newest page comes first', order: [0, 0], gone: [299, 20], status: ['open', 'open'] },
    { name: 'the page on screen comes first', order: [1, 0], gone: [20, 299], status: ['reconnecting', 'open'] },
  ])('asks for the newest and what the reader looks at side by side, then for one page at a time, and puts each part right as it comes: $name', async ({ order, gone, status }) => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30, held: [] });
    await page.back(() => { page.world.server = upTo(300).filter((m) => m.id !== 20 && m.id !== 150 && m.id !== 299); });
    expect(page.world.asked).toEqual(['newest', 31]);
    // Not read again yet: what was there stays, and the page says so.
    expect(page.ids()).toHaveLength(300);
    expect(page.result.current.status).toBe('reconnecting');
    for (const i of [0, 1]) {
      await page.release(order[i]);
      expect(page.ids()).toEqual(upTo(300).map((m) => m.id).filter((id) => !gone.slice(0, i + 1).includes(id)));
      // The newest page is what sending needs. The rest may be out of date.
      expect(page.result.current.status).toBe(status[i]);
      expect(page.result.current.rereading).toBe(status[i] === 'open');
    }
    expect(page.world.asked).toEqual(['newest', 31, 200]);
    await page.release();
    expect(page.ids()).toEqual(upTo(300).map((m) => m.id).filter((id) => id !== 20 && id !== 150 && id !== 299));
    expect(page.result.current.rereading).toBe(true);
    await page.release();
    expect(page.world.asked).toEqual(['newest', 31, 200, 99]);
    expect(page.result.current.rereading).toBe(false);
  });

  it.each([
    { name: 'the newest page comes first', order: [0, 0] },
    { name: 'the page on screen comes first', order: [1, 0] },
  ])('asks for nothing twice when the two pages meet: $name', async ({ order }) => {
    const page = await open(300);
    Object.assign(page.world, { from: 120, view: 210, held: [] });
    await page.back();
    for (const which of order) await page.release(which);
    await page.release();
    expect(page.world.asked).toEqual(['newest', 211]);
    expect(page.ids()[0]).toBe(111);
  });

  it('keeps a message sent while older ones are read again, once and in its place, and takes no earlier one for it', async () => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30, held: [] });
    // The same words were sent from another device during the break.
    await page.back(() => { page.world.server = [...upTo(450), text(451, { author_id: 7, body: 'hello' })]; });
    await page.release(0);
    const send = { channel: 'general', localId: 1, requestId: 'one' } as const;
    const chat = () => chatFor(page.world.state, 'general');
    page.dispatch({ type: 'sending', channel: 'general', channelId: 7, authorId: 7, body: 'hello', at: 0, requestId: 'one' });
    page.frame(text(451, { author_id: 7, body: 'hello' }));
    expect(chat().pending).toHaveLength(1);
    const mine = text(453, { author_id: 7, body: 'hello' });
    page.world.server = [...page.world.server, text(452), mine];
    page.dispatch({ type: 'sent', ...send, message: mine });
    page.frame(text(452));
    page.frame(mine);
    for (let i = 0; i < 6; i++) await page.release();
    expect(page.result.current.rereading).toBe(false);
    expect(chat().pending).toHaveLength(0);
    expect(page.ids()).toEqual(upTo(453).map((m) => m.id));
  });

  it.each([
    { name: 'the newest', left: (m: MessageV2) => m.id < 280, ids: 279 },
    { name: 'the oldest', left: (m: MessageV2) => m.id > 200, ids: 100 },
    { name: 'all', left: () => false, ids: 0 },
  ])('keeps nothing of $name messages when the reader may no longer see them', async ({ left, ids }) => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30 });
    await page.back(() => { page.world.server = upTo(300).filter(left); });
    expect(page.ids()).toEqual(upTo(300).filter(left).map((m) => m.id));
    expect(page.ids()).toHaveLength(ids);
  });

  it('keeps what the socket brings while the pages are read, and its later copies', async () => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30, held: [] });
    await page.back();
    await page.release();
    page.frame(text(301));
    page.frame(text(290, { body: 'edited', edited_at: '2026-12-07T12:01:00Z' }));
    page.frame(text(15, { body: 'gone', removed: true }));
    for (let i = 0; i < 3; i++) await page.release();
    expect(page.result.current.status).toBe('open');
    expect(page.ids()).toEqual(upTo(301).map((m) => m.id));
    expect([290, 15].map(page.body)).toEqual(['edited', 'gone']);
  });

  it('asks again only for the page that failed', async () => {
    const page = await open(300);
    Object.assign(page.world, { from: 110, view: 130, held: [] });
    await page.back();
    page.world.failures = 1;
    await page.release();
    expect(page.world.asked).toEqual(['newest', 131, 201]);
    expect(page.result.current.rereading).toBe(true);
    await page.settle(1000);
    await page.release();
    expect(page.world.asked).toEqual(['newest', 131, 201, 201]);
    expect(page.ids()[0]).toBe(31);
    expect(page.result.current.rereading).toBe(false);
  });

  it('goes as far up as the reader has gone meanwhile, and no further than they still need', async () => {
    const page = await open(300);
    Object.assign(page.world, { from: 110, view: 130, held: [] });
    await page.back();
    page.world.from = 5;
    for (let i = 0; i < 4; i++) await page.release();
    expect(page.world.asked).toEqual(['newest', 131, 201, 31]);
    expect(page.ids()).toHaveLength(300);

    await page.back();
    page.world.from = null;
    await page.release();
    expect(page.world.asked).toEqual(['newest', 131]);
    expect(page.ids()[0]).toBe(201);
  });

  it.each([
    { name: 'the connection breaks again', end: (page: Awaited<ReturnType<typeof open>>) => { act(() => { page.socket().onClose(1006); }); } },
    { name: 'the channel is left', end: (page: Awaited<ReturnType<typeof open>>) => { page.unmount(); } },
  ])('asks for nothing more once $name', async ({ end }) => {
    const page = await open(300);
    Object.assign(page.world, { from: 10, view: 30, held: [] });
    await page.back();
    end(page);
    page.world.server = [];
    await page.release();
    await page.settle(20_000);
    expect(page.world.asked.filter((id) => id !== 'newest')).toEqual([31]);
    expect(page.ids()).toHaveLength(300);
  });

  it('drops an older page asked for before, which would leave a gap', async () => {
    const page = await open(400);
    await page.back(() => { page.world.server = upTo(500); });
    // The newest 100 are held. An older page is on its way when it breaks.
    page.world.held = [];
    act(() => { page.result.current.loadOlder(); });
    const older = page.world.held.splice(0);
    page.world.held = null;
    await page.back(() => { page.world.server = upTo(700); });
    older.forEach((go) => { go(); });
    await page.settle();
    expect(page.ids()).toEqual(Array.from({ length: 100 }, (_, i) => 601 + i));
    expect(chatFor(page.world.state, 'general').older).toBe('idle');
  });
});
