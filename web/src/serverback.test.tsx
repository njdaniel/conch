// Issue #3810: what a page does by itself when its server was away for a
// moment and is back. The clock is the test's: nothing here waits.
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { historyLimit, keepPushRegistration } from './api';
import { App } from './App';
import { platform } from './platform';

const origin = window.location.origin;
const secret = 'conch_serverback_token';
const at = '2026-10-14T10:42:00Z';
const member = { id: 2, kind: 'human', name: 'browser-test', role: 'member' };
const channels = ['general', 'ops'].map((name, i) => ({ id: 7 + i, name, created_at: at, visibility: 'public' }));
const message = (id: number, body: string, channel = 7) => ({ schema: 'conch.message.v2', id, channel_id: channel, author_id: 3, created_at: at, body });

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const gone = (): Response => { throw new TypeError('Failed to fetch'); };
const failing = [
  { how: 'gives no answer', answer: gone },
  { how: 'answers 502', answer: () => json({}, 502) },
] as const;

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: unknown }) => void) | null = null;
  onclose: ((e: { code: number }) => void) | null = null;
  constructor(readonly url: string) { FakeSocket.all.push(this); }
  close() { /* the page's own close: nothing to tell */ }
}
const messageSockets = () => FakeSocket.all.filter((s) => new URL(s.url).pathname === '/v2/ws');

// Each kind of read, and how often it was asked. A test replaces one.
type Read = 'whoami' | 'channels' | 'general' | 'ops' | 'older';
let answers: Record<Read, () => Response | Promise<Response>>;
let asked: Record<Read, number>;

function readOf(url: URL): Read | null {
  if (url.pathname === '/v1/whoami') return 'whoami';
  if (url.pathname === '/v1/channels') return 'channels';
  const m = /^\/v2\/channels\/(general|ops)\/messages$/.exec(url.pathname);
  if (m === null) return null;
  return url.searchParams.has('before') ? 'older' : (m[1] as Read);
}

const settle = (ms = 0) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
const status = () => screen.getByRole('status', { name: 'Status' }).textContent;
const tryAgain = () => { fireEvent.click(screen.getByRole('button', { name: 'Try again' })); };

async function openPage() {
  window.sessionStorage.setItem('conch.web.token', secret);
  render(<App origin={origin} />);
  await settle();
}

// live opens the open channel's message socket.
async function live() {
  await settle();
  act(() => { messageSockets().at(-1)?.onopen?.(); });
  await settle();
}

beforeEach(() => {
  vi.useFakeTimers();
  // The longest wait of each try, so that a test can name it.
  vi.spyOn(Math, 'random').mockReturnValue(1);
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.history.replaceState(null, '', window.location.pathname);
  FakeSocket.all = [];
  asked = { whoami: 0, channels: 0, general: 0, ops: 0, older: 0 };
  answers = {
    whoami: () => json(member),
    channels: () => json({ channels }),
    general: () => json({ messages: [message(1, 'in general')] }),
    ops: () => json({ messages: [message(2, 'in ops', 8)] }),
    older: () => json({ messages: [] }),
  };
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal('fetch', (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
    if (url.pathname === '/v1/ws-tickets') return Promise.resolve(json({ ticket: 'a'.repeat(43), expires_at: at }, 201));
    const read = readOf(url);
    if (read === null) return Promise.resolve(json({}, 404));
    asked[read]++;
    return Promise.resolve().then(answers[read]);
  });
});
afterEach(() => {
  cleanup();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('a channel opened while the server is away', () => {
  const openOps = async () => {
    await openPage();
    await live();
    expect(status()).toContain('Connected');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await settle();
  };

  it.each(failing)('loads by itself when the server, which $how, is back', async ({ answer }) => {
    answers.ops = answer;
    await openOps();
    expect(screen.getByText('Cannot load the messages')).toBeTruthy();
    // 1, 2 and 4 s after the try before, as the sockets.
    for (const [wait, tries] of [[1000, 2], [2000, 3]] as const) {
      await settle(wait - 1);
      expect(asked.ops).toBe(tries - 1);
      await settle(1);
      expect(asked.ops).toBe(tries);
    }
    answers.ops = () => json({ messages: [message(2, 'in ops', 8)] });
    await settle(4000);
    expect(screen.getByText('in ops')).toBeTruthy();
    expect(screen.queryByText('Cannot load the messages')).toBeNull();
    await live();
    expect(status()).toContain('Connected');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #ops').disabled).toBe(false);
    expect(screen.queryByText('This conversation may be out of date')).toBeNull();
    // Read, so no longer asked for.
    const reads = asked.ops;
    await settle(20_000);
    expect(asked.ops).toBe(reads);
  });

  it('waits 30 s at most', async () => {
    answers.ops = gone;
    await openOps();
    await settle(1000 + 2000 + 4000 + 8000 + 16_000);
    const tries = asked.ops;
    expect(tries).toBe(6);
    await settle(30_000);
    expect(asked.ops).toBe(tries + 1);
    await settle(30_000);
    expect(asked.ops).toBe(tries + 2);
  });

  it('is asked for at once by Try again, and once', async () => {
    answers.ops = gone;
    await openOps();
    await settle(1000 + 2000);
    expect(asked.ops).toBe(3);
    answers.ops = () => json({ messages: [message(2, 'in ops', 8)] });
    tryAgain();
    await settle();
    expect(asked.ops).toBe(4);
    expect(screen.getByText('in ops')).toBeTruthy();
    // The try that was waiting is gone.
    await settle(10_000);
    expect(asked.ops).toBe(4);
  });

  it('is no longer asked for once another channel is open', async () => {
    answers.ops = gone;
    await openOps();
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await settle(60_000);
    expect(asked.ops).toBe(1);
  });

  it('is no longer asked for once the page is gone', async () => {
    answers.ops = gone;
    await openOps();
    cleanup();
    await settle(60_000);
    expect(asked.ops).toBe(1);
  });

  it('signs out at the first 401, and asks no more', async () => {
    answers.ops = gone;
    await openOps();
    answers.ops = () => json({}, 401);
    await settle(1000);
    expect(screen.getByText('Signed out: the credential is no longer valid')).toBeTruthy();
    const { ops, channels: lists, whoami } = asked;
    await settle(60_000);
    expect(asked).toMatchObject({ ops, channels: lists, whoami });
  });
});

describe('the connection status', () => {
  it('stays Connected when one request for older messages gets no answer', async () => {
    answers.general = () => json({ messages: Array.from({ length: historyLimit }, (_, i) => message(500 - i, `line ${String(500 - i)}`)) });
    answers.older = gone;
    await openPage();
    await live();
    expect(status()).toContain('Connected');
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await settle();
    expect(asked.older).toBe(1);
    expect(status()).toContain('Connected');
  });

  it('says Reconnecting while the channel list is asked for again, and then Connected', async () => {
    answers.channels = gone;
    await openPage();
    expect(status()).toContain('Reconnecting');
    expect(screen.getByText('Cannot reach the server')).toBeTruthy();
    await settle(1000);
    expect(asked.channels).toBe(2);
    answers.channels = () => json({ channels });
    await settle(2000);
    expect(screen.getByText('in general')).toBeTruthy();
    expect(status()).toContain('Connected');
    expect(asked.channels).toBe(3);
  });
});

describe('a page that loads while the server is away', () => {
  const line = 'Cannot reach the server. Trying again…';

  it.each(failing)('keeps the sign-in when the server $how, and goes on when it is back', async ({ answer }) => {
    answers.whoami = answer;
    await openPage();
    expect(screen.getByText(line)).toBeTruthy();
    expect(screen.queryByLabelText('Credential')).toBeNull();
    await settle(1000);
    expect(asked.whoami).toBe(2);
    expect(window.sessionStorage.getItem('conch.web.token')).toBe(secret);
    answers.whoami = () => json(member);
    await settle(2000);
    expect(screen.getByText('in general')).toBeTruthy();
    expect(asked.whoami).toBe(3);
  });

  it('asks at once on Try again, and once', async () => {
    answers.whoami = gone;
    await openPage();
    answers.whoami = () => json(member);
    tryAgain();
    await settle();
    expect(screen.getByText('in general')).toBeTruthy();
    await settle(5000);
    expect(asked.whoami).toBe(2);
  });

  it('signs out at a 401', async () => {
    answers.whoami = gone;
    await openPage();
    answers.whoami = () => json({}, 401);
    await settle(1000);
    expect(screen.getByText('Signed out: the credential is no longer valid')).toBeTruthy();
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
    await settle(60_000);
    expect(asked.whoami).toBe(2);
  });

  it('shows the sign-in form for an answer that makes no sense, as before', async () => {
    answers.whoami = () => json({}, 404);
    await openPage();
    expect(screen.getByText('The server gave an unexpected reply')).toBeTruthy();
    expect(screen.getByLabelText('Credential')).toBeTruthy();
  });

  it('lets the person use another sign-in, and a late answer to the check changes nothing', async () => {
    answers.whoami = gone;
    await openPage();
    let answer: (response: Response) => void = () => undefined;
    answers.whoami = () => new Promise<Response>((resolve) => { answer = resolve; });
    await settle(1000);
    expect(asked.whoami).toBe(2);
    fireEvent.click(screen.getByRole('button', { name: 'Use another sign-in' }));
    expect(screen.getByLabelText('Credential')).toBeTruthy();
    await act(async () => { answer(json(member)); await vi.advanceTimersByTimeAsync(60_000); });
    expect(asked.whoami).toBe(2);
    // The stored sign-in is still guarded: nothing signs in over it (#469).
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: 'conch_someone_else' } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await settle();
    expect(screen.getByRole('button', { name: 'Forget the stored sign-in' })).toBeTruthy();
    expect(window.sessionStorage.getItem('conch.web.token')).toBe(secret);
  });

  // Ending the push registration waits for the browser, and the buttons can be
  // clicked in that time: the check they ended must not take the sign-in away
  // from its place, nor pin it.
  describe('while an operator credential kept to last ends its push registration', () => {
    let ended: () => void;
    const operator = { ...member, role: 'operator' };
    const held = async () => {
      ended = () => undefined;
      vi.spyOn(platform.services, 'push', 'get').mockReturnValue({
        supported: () => false,
        unsubscribe: () => new Promise<void>((resolve) => { ended = resolve; }),
      } as unknown as NonNullable<typeof platform.services.push>);
      keepPushRegistration({ id: 'push-1', account: member.id });
      window.localStorage.setItem('conch.web.token', secret);
      answers.whoami = gone;
      render(<App origin={origin} />);
      await settle();
      answers.whoami = () => json(operator);
      await settle(1000);
      expect(screen.getByText(line)).toBeTruthy();
    };

    it('keeps it guarded on Use another sign-in, and Forget lets go of it', async () => {
      await held();
      fireEvent.click(screen.getByRole('button', { name: 'Use another sign-in' }));
      await act(async () => { ended(); await vi.advanceTimersByTimeAsync(0); });
      expect(window.localStorage.getItem('conch.web.token')).toBe(secret);
      answers.whoami = () => json(member);
      const use = () => {
        fireEvent.change(screen.getByLabelText('Credential'), { target: { value: 'conch_someone_else' } });
        fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
      };
      use();
      await settle();
      expect(window.localStorage.getItem('conch.web.token')).toBe(secret);
      fireEvent.click(screen.getByRole('button', { name: 'Forget the stored sign-in' }));
      await settle();
      expect(window.localStorage.getItem('conch.web.token')).toBeNull();
      use();
      await settle();
      expect(screen.getByRole('navigation', { name: 'Channels' })).toBeTruthy();
    });

    it('reaches the operator warning on Try again', async () => {
      await held();
      const first = ended;
      tryAgain();
      await act(async () => { first(); await vi.advanceTimersByTimeAsync(0); });
      await act(async () => { ended(); await vi.advanceTimersByTimeAsync(0); });
      expect(screen.getByRole('heading', { name: 'This is an operator credential' })).toBeTruthy();
      expect(window.localStorage.getItem('conch.web.token')).toBeNull();
    });
  });
});
