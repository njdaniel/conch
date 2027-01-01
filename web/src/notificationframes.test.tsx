// Message frames handled in one tick all reach the notification hook (issue
// #1824), and a burst of them does not take the page down (#3105), against a
// fake conchd (fetch) and a fake WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { sounds } from './sounds';

const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const at = '2026-10-14T10:42:00Z';

const channels = [
  { id: 7, name: 'general', created_at: at },
  { id: 8, name: 'ops', created_at: at },
  { id: 9, name: 'dev', created_at: at },
];

const message = (id: number, body = `m${String(id)}`, author_id = 3) => ({
  schema: 'conch.message.v2',
  id,
  channel_id: 7,
  author_id,
  created_at: at,
  body,
});

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(readonly url: string) {
    FakeSocket.all.push(this);
  }
  close() {
    // Nothing to release.
  }
  open() {
    act(() => {
      this.onopen?.();
    });
  }
  send(data: unknown) {
    act(() => {
      this.onmessage?.({ data: JSON.stringify(data) });
    });
  }
  drop(code: number) {
    act(() => {
      this.onclose?.({ code });
    });
  }
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const state = (channel_id: number, unread: number, last_read_id = 0) => ({
  schema: 'conch.read_state.v1',
  channel_id,
  last_read_id,
  unread,
  ...(last_read_id > 0 ? { updated_at: at } : {}),
});

interface Server {
  events: boolean;
  readDelay: Promise<void> | null;
  history: unknown[];
  // What GET /v1/read-state answers; null is the refusal below.
  read: () => unknown[];
  refusal: { status: number; code: string } | null;
  gets: number;
  // Set to make a mark request fail with no answer at all.
  putsDown: boolean;
  puts: { channel: string; id: number; url: string }[];
}

let server: Server;

function install() {
  server = { events: false, readDelay: null, history: [], read: () => [], refusal: null, gets: 0, putsDown: false, puts: [] };
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      const path = url.pathname;
      // Without voice, so the page opens no voice socket beside the
      // conversation's (issue #585): every socket counted here is its.
      if (path === '/v1/whoami') return Promise.resolve(json({ id: 2, kind: 'human', name: 'ada', role: 'member', voice_allowed: false }));
      if (path === '/v1/channels') return Promise.resolve(json({ channels }));
      if (path === '/v1/notifications/channels') return Promise.resolve(json({ channels: [], limit: 1000 }));
      if (path === '/v1/blocks') return Promise.resolve(json({ blocks: [], limit: 1000 }));
      if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket: ticketValue, expires_at: at }, 201));
      if (server.events && path === '/v1/sessions' && init?.method === 'POST') {
        return Promise.resolve(json({ schema: 'conch.session.v1', id: 100, principal_id: 2, kind: 'human', name: 'ada', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201));
      }
      if (path === '/v1/read-state') {
        server.gets++;
        if (server.refusal !== null) return Promise.resolve(json({ code: server.refusal.code, message: 'no' }, server.refusal.status));
        return (server.readDelay ?? Promise.resolve()).then(() => json({ read_state: server.read() }));
      }
      const put = /^\/v1\/channels\/([^/]+)\/read-state$/.exec(path);
      if (put?.[1] !== undefined && init?.method === 'PUT') {
        const channel = decodeURIComponent(put[1]);
        const id = (JSON.parse(init.body as string) as { last_read_id: number }).last_read_id;
        server.puts.push({ channel, id, url: url.href });
        if (server.putsDown) return Promise.reject(new TypeError('connection refused'));
        if (server.refusal !== null) return Promise.resolve(json({ code: server.refusal.code, message: 'no' }, server.refusal.status));
        return Promise.resolve(json(state(channel === 'general' ? 7 : 8, 0, id)));
      }
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[2] === 'members') return Promise.resolve(json({ members: [{ principal_id: 2, created_at: at, name: 'ada', kind: 'human' }] }));
      if (m?.[2] === 'nets') return Promise.resolve(json({ nets: [] }));
      if (m?.[2] === 'messages') return Promise.resolve(json({ messages: m[1] === 'general' ? [...server.history].reverse() : [] }));
      return Promise.resolve(json({}, 404));
    }),
  );
}

async function openChat() {
  window.sessionStorage.setItem('conch.web.token', secret);
  window.location.hash = '#/c/general';
  render(<App origin={origin} />);
  await screen.findByRole('log', { name: 'Messages' });
  await waitFor(() => {
    expect(FakeSocket.all.some((socket) => socket.url.includes('/v2/ws?'))).toBe(true);
    if (server.events) expect(FakeSocket.all.some((socket) => socket.url.includes('/v1/events/ws?'))).toBe(true);
  });
  for (const socket of FakeSocket.all) socket.open();
  const socket = FakeSocket.all.find((candidate) => candidate.url.includes('/v2/ws?'));
  if (socket === undefined) throw new Error('no message socket');
  await waitFor(() => {
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false);
  });
  return socket;
}


beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  FakeSocket.all = [];
  install();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe('message frames and notifications', () => {
  async function openEvents() {
    server.events = true;
    window.localStorage.setItem(`conch.web.notifications.v1.${origin}.2`, JSON.stringify({ policy: 'all', muted: [], native: false }));
    await openChat();
    fireEvent.click(screen.getByRole('button', { name: /^Settings$/ }));
    await screen.findByRole('heading', { name: 'Blocked people' });
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Settings' })).getByRole('button', { name: 'Close' }));
    await waitFor(() => {
      expect(FakeSocket.all.some((socket) => socket.url.includes('/v1/events/ws?'))).toBe(true);
    });
    const events = FakeSocket.all.find((candidate) => candidate.url.includes('/v1/events/ws?'));
    if (events === undefined) throw new Error('no events socket');
    events.send({ schema: 'conch.session_roster.v1', channel_id: 7, sessions: [] });
    await act(async () => {
      await Promise.resolve();
    });
    // The frames in one tick, before the page can draw any of them.
    return (...frames: readonly unknown[]) => {
      act(() => {
        for (const frame of frames) events.onmessage?.({ data: JSON.stringify(frame) });
      });
    };
  }

  it('gives the notification hook both of two frames handled before a render', async () => {
    const send = await openEvents();
    send(message(2), message(3));
    expect(await screen.findByText('Notifications (2)')).toBeDefined();
  });

  it('plays a sound while Search covers a focused channel and stays quiet while its feed is shown', async () => {
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible');
    vi.spyOn(document, 'hasFocus').mockReturnValue(true);
    const play = vi.spyOn(sounds, 'play').mockImplementation(() => undefined);
    const send = await openEvents();
    const log = screen.getByRole('log', { name: 'Messages' });
    Object.defineProperties(log, { scrollHeight: { value: 1000 }, clientHeight: { value: 300 } });
    log.scrollTop = 300;
    fireEvent.scroll(log);

    send(message(2));
    expect(await screen.findByText('Notifications (1)')).toBeDefined();
    expect(play.mock.calls).toEqual([]);

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Search' }));
      await Promise.resolve();
    });
    send(message(3), message(3));
    expect(play.mock.calls).toEqual([['message']]);

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Close search' }));
      await Promise.resolve();
    });
    log.scrollTop = 700;
    fireEvent.scroll(log);
    send(message(4));
    expect(await screen.findByText('Notifications (3)')).toBeDefined();
    expect(play.mock.calls).toEqual([['message']]);
  });

  // Issue #3105: a synchronous render per frame counts as nested in the last
  // one when an effect sets state, as the alerts here do, and React throws
  // after 50; the page went blank. Every channel's messages come on this socket.
  it('keeps the page through a burst of frames far past the nested update limit', async () => {
    const send = await openEvents();
    send(...Array.from({ length: 200 }, (_, i) => message(i + 2)));
    expect(await screen.findByText('Notifications (10)')).toBeDefined();
    expect(screen.getByRole('log', { name: 'Messages' })).toBeDefined();
    expect(screen.getByRole('button', { name: 'Search' })).toBeDefined();
    // Nothing is stuck: the next message still arrives, as the newest alert.
    send(message(500, 'after the burst'));
    fireEvent.click(screen.getByText('Notifications (10)'));
    expect(screen.getByText(/after the burst/)).toBeDefined();
  });

  it('raises no alert for a message whose read mark is handled with it, and one for a message after the mark', async () => {
    const send = await openEvents();
    send(message(2), state(7, 0, 2), message(3));
    expect(await screen.findByText('Notifications (1)')).toBeDefined();
  });

  it('shows the edited text when the edit is handled with its message', async () => {
    const send = await openEvents();
    send(message(2, 'helo'), { schema: 'conch.message_edited.v1', message: { ...message(2, 'hello'), edited_at: '2026-10-14T10:43:00Z' } });
    fireEvent.click(await screen.findByText('Notifications (1)'));
    expect(screen.getByText(/hello/)).toBeDefined();
    expect(screen.queryByText(/helo/)).toBeNull();
  });

  it('applies the marks of two channels, each to its own messages', async () => {
    const send = await openEvents();
    send({ ...message(2), channel_id: 8 }, state(8, 0, 2), { ...message(3), channel_id: 9 }, state(9, 1, 0));
    expect(await screen.findByText('Notifications (1)')).toBeDefined();
    fireEvent.click(screen.getByText('Notifications (1)'));
    expect(screen.getByText('New message in #dev')).toBeDefined();
  });

  it('applies the edits of two messages, each to its own alert', async () => {
    const send = await openEvents();
    const edit = (id: number, body: string) => ({ schema: 'conch.message_edited.v1', message: { ...message(id, body), edited_at: '2026-10-14T10:43:00Z' } });
    send(message(2, 'first old'), edit(2, 'first new'), message(3, 'second old'), edit(3, 'second new'));
    fireEvent.click(await screen.findByText('Notifications (2)'));
    expect(screen.getByText('first new')).toBeDefined();
    expect(screen.getByText('second new')).toBeDefined();
    expect(screen.queryByText(/old$/)).toBeNull();
  });

  // The mark at 0 with nothing unread is what the server sends for a channel
  // the person can no longer see.
  it('leaves no alert of a channel whose access ended with its message', async () => {
    const send = await openEvents();
    send({ ...message(2), channel_id: 8 }, state(8, 0));
    send(message(3));
    expect(await screen.findByText('Notifications (1)')).toBeDefined();
    fireEvent.click(screen.getByText('Notifications (1)'));
    expect(screen.queryByText('New message in #ops')).toBeNull();
  });

  // Issue #3422: the server sends the marks of a busy moment back to back.
  it.each([
    ['with a message between them', () => [state(8, 2), message(5), state(9, 3)]],
    ['back to back', () => [state(8, 2), state(9, 3)]],
  ])('shows the count of each channel whose mark came in one tick, %s', async (_, frames) => {
    const send = await openEvents();
    send(...frames());
    const list = within(screen.getByRole('navigation', { name: 'Channels' }));
    expect(await list.findByRole('img', { name: '3 unread' })).toBeDefined();
    expect(list.getByRole('img', { name: '2 unread' })).toBeDefined();
  });

  // A batch ends when it is drawn: a mark handed over again with later frames
  // would dismiss the alerts for messages that came after it.
  it('acts on each frame once, not again with the frames of later ticks', async () => {
    const send = await openEvents();
    send(state(8, 0, 2));
    send({ ...message(3), channel_id: 8 });
    send({ ...message(4), channel_id: 8 });
    expect(await screen.findByText('Notifications (2)')).toBeDefined();
  });
});
