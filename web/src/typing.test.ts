import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { TypingV1 } from './schema/generated';
import { parseEventFrame } from './agents/frames';
import { platform } from './platform';
import { setTypingOff, TypingBoard, typingBackoff, typingLapse, typingOff, typingResend, TypingSender, typingWords, type TypingAnswer, type TypingClock, type TypingDraft } from './typing';

const clock: TypingClock = {
  now: () => Date.now(),
  setTimeout: (run, ms) => setTimeout(run, ms),
  clearTimeout: (handle) => { clearTimeout(handle as ReturnType<typeof setTimeout>); },
};

beforeEach(() => {
  vi.useFakeTimers({ now: 1_000_000 });
});
afterEach(() => {
  vi.useRealTimers();
  setTypingOff(false);
  window.localStorage.clear();
});

const frame = (principal: number, more: Partial<TypingV1> = {}): TypingV1 => ({ schema: 'conch.typing.v1', channel_id: 7, principal_id: principal, expires_in_ms: 8000, ...more });

describe('the words', () => {
  it.each([
    [[], null],
    [['Ann'], 'Ann is typing…'],
    [['Ann', 'Bo'], 'Ann and Bo are typing…'],
    [['Ann', 'Bo', 'Cy'], 'Ann, Bo and Cy are typing…'],
    [['Ann', 'Bo', 'Cy', 'Dee'], 'Several people are typing…'],
    [[undefined], 'Someone is typing…'],
    [[undefined, undefined], '2 people are typing…'],
    [['Ann', undefined], 'Ann and someone are typing…'],
    [[undefined, 'sam', undefined], 'sam and 2 others are typing…'],
  ] as const)('%j is %s', (names, line) => {
    const words = typingWords(names);
    expect(words === null ? null : words.who + words.tail).toBe(line);
  });
});

describe('the frame', () => {
  it('is read, and skipped when it is not one', () => {
    expect(parseEventFrame(JSON.stringify(frame(3)))).toEqual({ kind: 'typing', typing: frame(3) });
    expect(parseEventFrame(JSON.stringify({ ...frame(3), principal_id: 'x' }))).toBeNull();
    expect(parseEventFrame(JSON.stringify({ ...frame(3), schema: 'conch.typing.v2' }))).toBeNull();
  });
});

describe('TypingBoard', () => {
  it('ends each person by the expiry they were given', () => {
    const board = new TypingBoard(clock);
    const told = vi.fn();
    board.subscribe(told);
    board.receive(frame(3));
    vi.advanceTimersByTime(5000);
    board.receive(frame(4, { expires_in_ms: 6000 }));
    expect(board.typing(7, null)).toEqual([3, 4]);
    vi.advanceTimersByTime(2999);
    expect(board.typing(7, null)).toEqual([3, 4]);
    vi.advanceTimersByTime(1);
    expect(board.typing(7, null)).toEqual([4]);
    vi.advanceTimersByTime(3000);
    expect(board.typing(7, null)).toEqual([]);
    expect(told).toHaveBeenCalledTimes(4);
    expect(vi.getTimerCount()).toBe(0);
  });

  it('keeps someone who goes on typing, without telling anyone again', () => {
    const board = new TypingBoard(clock);
    board.receive(frame(3));
    const list = board.typing(7, null);
    const told = vi.fn();
    board.subscribe(told);
    vi.advanceTimersByTime(4000);
    board.receive(frame(3));
    vi.advanceTimersByTime(7000);
    expect(board.typing(7, null)).toBe(list);
    expect(told).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1000);
    expect(board.typing(7, null)).toEqual([]);
  });

  it.each([
    ['a stopped frame', (board: TypingBoard) => { board.receive(frame(3, { expires_in_ms: 0 })); }],
    ['their message', (board: TypingBoard) => { board.said(7, null, 3); }],
    ['another channel', (board: TypingBoard) => { board.clear(); }],
  ])('%s ends it at once', (_what, end) => {
    const board = new TypingBoard(clock);
    board.receive(frame(3));
    end(board);
    expect(board.typing(7, null)).toEqual([]);
    expect(vi.getTimerCount()).toBe(0);
  });

  it('shows a thread’s in that thread alone, and a channel’s in that channel', () => {
    const board = new TypingBoard(clock);
    board.receive(frame(3, { thread_root_id: 40 }));
    board.receive(frame(4));
    expect(board.typing(7, null)).toEqual([4]);
    expect(board.typing(7, 40)).toEqual([3]);
    expect(board.typing(7, 41)).toEqual([]);
    expect(board.typing(8, null)).toEqual([]);
    board.said(7, null, 3);
    expect(board.typing(7, 40)).toEqual([3]);
    board.said(7, 40, 3);
    expect(board.typing(7, 40)).toEqual([]);
  });
});

describe('TypingSender', () => {
  type Sent = [TypingDraft, 'typing' | 'stopped'];
  function start(answer: () => TypingAnswer | Promise<TypingAnswer> = () => 'ok') {
    const sent: Sent[] = [];
    const server = { unsupported: false };
    const send = async (draft: TypingDraft, stopped: boolean) => {
      sent.push([draft, stopped ? 'stopped' : 'typing']);
      return answer();
    };
    const sender = new TypingSender(clock, send, typingOff, server);
    return { sent, sender, server, send };
  }
  const settle = (ms = 0) => vi.advanceTimersByTimeAsync(ms);
  const wide: TypingDraft = {};
  const net: TypingDraft = { audience: { kind: 'net', net_id: 5 } };

  it('says it at once, then every few seconds while the person writes', async () => {
    const { sent, sender } = start();
    for (let i = 0; i < 20; i++) {
      sender.edited(wide, 'x'.repeat(i + 1));
      await settle(500);
    }
    expect(sent).toEqual([[wide, 'typing'], [wide, 'typing'], [wide, 'typing']]);
    expect(typingResend).toBeGreaterThan(3000);
  });

  it('says nothing more when the person stops writing', async () => {
    const { sent, sender } = start();
    sender.edited(wide, 'a');
    await settle(60_000);
    expect(sent).toHaveLength(1);
    // What was said has lapsed by itself.
    sender.stop();
    await settle(typingLapse);
    expect(sent).toHaveLength(1);
  });

  it.each([
    ['sent or left', (s: TypingSender) => { s.stop(); }],
    ['emptied', (s: TypingSender) => { s.edited(wide, ''); }],
    ['only spaces', (s: TypingSender) => { s.edited(wide, ' \n'); }],
    ['a whisper to nobody yet', (s: TypingSender) => { s.edited({ audience: { kind: 'principals', principal_ids: [] } }, 'a'); }],
  ])('a draft %s is stopped, once', async (_what, end) => {
    const { sent, sender } = start();
    sender.edited(wide, 'a');
    end(sender);
    end(sender);
    await settle();
    expect(sent).toEqual([[wide, 'typing'], [wide, 'stopped']]);
  });

  it('stops for the old audience before it starts for the new one', async () => {
    const { sent, sender } = start();
    sender.edited(wide, 'a');
    await settle();
    sender.edited(net, 'ab');
    await settle();
    expect(sent).toEqual([[wide, 'typing'], [wide, 'stopped'], [net, 'typing']]);
  });

  it('stops a thread’s draft alone when that thread is left', async () => {
    const { sent, sender } = start();
    sender.edited({ threadRootId: 40 }, 'a');
    await settle();
    sender.stop(41);
    await settle();
    expect(sent).toHaveLength(1);
    sender.stop(40);
    await settle();
    expect(sent).toEqual([[{ threadRootId: 40 }, 'typing'], [{ threadRootId: 40 }, 'stopped']]);
  });

  it('does not let a stop overtake a slow start, nor say an old start late', async () => {
    const waiting: (() => void)[] = [];
    const { sent, sender } = start(() => new Promise((done) => { waiting.push(() => { done('ok'); }); }));
    sender.edited(wide, 'a');
    await settle();
    sender.stop();
    sender.edited(net, 'a');
    await settle(typingResend);
    expect(sent).toEqual([[wide, 'typing']]);
    waiting.shift()?.();
    await settle();
    expect(sent).toEqual([[wide, 'typing'], [wide, 'stopped']]);
    waiting.shift()?.();
    await settle();
    expect(sent).toHaveLength(2);
  });

  it('says nothing of a draft that is over before its turn', async () => {
    const waiting: (() => void)[] = [];
    const { sent, sender } = start(() => new Promise((done) => { waiting.push(() => { done('ok'); }); }));
    sender.edited(wide, 'a');
    sender.edited(net, 'a');
    sender.stop();
    for (let i = 0; i < 4; i++) {
      waiting.shift()?.();
      await settle();
    }
    expect(sent).toEqual([[wide, 'typing'], [wide, 'stopped']]);
  });

  it('says nothing in a break, and says it again with the first key after', async () => {
    const { sent, sender } = start();
    sender.edited(wide, 'a');
    await settle();
    sender.connected(false);
    sender.edited(wide, 'ab');
    sender.stop();
    await settle(1_000);
    expect(sent).toEqual([[wide, 'typing']]);
    sender.edited(wide, 'abc');
    sender.connected(true);
    await settle(1_000);
    expect(sent).toEqual([[wide, 'typing']]);
    sender.edited(wide, 'abcd');
    await settle();
    expect(sent).toEqual([[wide, 'typing'], [wide, 'typing']]);
  });

  it('does not stay quiet after a break for a signal that failed in it', async () => {
    let fail: () => void = () => undefined;
    let first = true;
    const { sent, sender } = start(() => {
      if (!first) return 'ok';
      first = false;
      return new Promise((done) => { fail = () => { done('failed'); }; });
    });
    sender.edited(wide, 'a');
    sender.edited(net, 'a');
    sender.connected(false);
    sender.connected(true);
    // It fails only now, as a request without an answer does.
    fail();
    await settle();
    // The draft that waited behind it is not said; that the first is over is.
    expect(sent).toEqual([[wide, 'typing'], [wide, 'stopped']]);
    sender.edited(net, 'ab');
    await settle();
    expect(sent.slice(2)).toEqual([[net, 'typing']]);
  });

  it('asks a server without the route once, in any channel', async () => {
    const { sent, sender, server, send } = start(() => 'unsupported');
    const other = new TypingSender(clock, send, typingOff, server);
    for (let i = 0; i < 100; i++) {
      sender.edited(wide, 'x');
      await settle();
      other.edited(net, 'x');
      await settle(2000);
    }
    sender.stop();
    await settle();
    expect(sent).toHaveLength(1);
  });

  it.each([['refused', () => 'failed' as const], ['thrown', () => Promise.reject(new Error('no'))]])('a signal %s is not tried again for a minute', async (_what, answer) => {
    const { sent, sender } = start(answer);
    for (let i = 0; i < typingBackoff / 1000 - 1; i++) {
      sender.edited(wide, 'x');
      await settle(1000);
    }
    expect(sent).toHaveLength(1);
    await settle(1000);
    sender.edited(wide, 'x');
    await settle();
    expect(sent).toHaveLength(2);
  });

  it('sends nothing with the setting on, from the next key', async () => {
    const { sent, sender } = start();
    setTypingOff(true);
    sender.edited(wide, 'a');
    await settle(typingResend);
    expect(sent).toEqual([]);
    setTypingOff(false);
    sender.edited(wide, 'ab');
    await settle(typingResend);
    expect(sent).toHaveLength(1);
    setTypingOff(true);
    sender.edited(wide, 'abc');
    sender.stop();
    await settle(typingResend);
    expect(sent).toHaveLength(1);
  });
});

describe('the setting', () => {
  it('is kept, and read again at each signal', () => {
    expect(typingOff()).toBe(false);
    // Another tab.
    platform.credentials.writePreference('conch.web.typing.v1', 'off');
    expect(typingOff()).toBe(true);
    setTypingOff(false);
    expect(typingOff()).toBe(false);
  });

  it('holds on this page when the store does not take it', () => {
    vi.spyOn(platform.credentials, 'writePreference').mockImplementation(() => undefined);
    setTypingOff(true);
    expect(typingOff()).toBe(true);
    vi.restoreAllMocks();
  });
});
