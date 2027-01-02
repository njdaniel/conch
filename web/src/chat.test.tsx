// The chat as the person sees it, against a fake conchd (fetch) and a fake
// WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { platform } from './platform';
import { heldOverText, heldText, pausedText } from './Composer';
import { clock } from './Conversation';
import { maxHeld, pageSize } from './state/messages';
import { dateOf, dateTimeOf } from './time';
import type * as Translation from './translation/MessageTranslation';

// A test that renders a whole held history, or is otherwise slow: about 6 s
// locally and three times that on CI runners (#1940).
const heldHistoryTimeout = 60_000;

// The bound on the app's first boot, under the 5 s test timeout (see openChat).
const bootMs = 4000;
const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const at = '2026-10-14T10:42:00Z';

// Without voice, so the page opens no voice socket beside the conversation's
// (issue #585): every socket and ticket counted here is the conversation's.
const member = { id: 2, kind: 'human', name: 'ada', role: 'member', voice_allowed: false };
const channelList = {
  channels: [
    { id: 7, name: 'general', created_at: at },
    { id: 8, name: 'ops', created_at: at },
  ],
};
const members = {
  members: [
    { principal_id: 2, created_at: at, name: 'ada', kind: 'human' },
    { principal_id: 3, created_at: at, name: 'bot', kind: 'agent' },
    { principal_id: 4, created_at: at, name: '<b>mallory</b>', kind: 'human' },
  ],
};
const nets = {
  nets: [{ id: 5, channel_id: 7, name: '<i>red</i>', members: [], created_at: at }],
};

const message = (id: number, body: string, extra: Record<string, unknown> = {}, channel_id = 7) => ({
  schema: 'conch.message.v2',
  id,
  channel_id,
  author_id: 3,
  created_at: at,
  body,
  ...extra,
});

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  closed = false;
  constructor(readonly url: string) {
    FakeSocket.all.push(this);
  }
  close() {
    this.closed = true;
  }
  open() {
    act(() => {
      this.onopen?.();
    });
  }
  send(data: unknown) {
    act(() => {
      this.onmessage?.({ data: typeof data === 'string' ? data : JSON.stringify(data) });
    });
  }
  drop(code: number) {
    act(() => {
      this.onclose?.({ code });
    });
  }
}

// A message row calls useMessageTranslation once when it is drawn.
const { drawn } = vi.hoisted(() => ({ drawn: [] as number[] }));
vi.mock('./translation/MessageTranslation', async (original) => {
  const real = await original<typeof Translation>();
  return { ...real, useMessageTranslation: (args: Parameters<typeof real.useMessageTranslation>[0]) => {
    drawn.push(args.message.id);
    return real.useMessageTranslation(args);
  } };
});

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

interface Server {
  history: Record<string, unknown[]>;
  posts: { channel: string; body: string; audience?: unknown }[];
  nets: unknown;
  post: (channel: string, body: string) => Response | Promise<Response>;
  whoami: () => Response;
  ticketCalls: number;
  channels: { id: number; name: string; created_at: string }[];
  historyRequests: URL[];
  whoamiCalls: number;
  // firstPage, when set, is how many messages the first history read
  // returns whatever limit it asked for: a test that needs a nearly full
  // channel gets there without one render per page (#459).
  firstPage?: number;
  // netsHeld, when set, holds every nets answer until it resolves.
  netsHeld?: Promise<void>;
  olderHeld?: Promise<void>;
}

let server: Server;
let nextId = 100;

function install() {
  server = {
    history: { general: [], ops: [] },
    posts: [],
    nets,
    post: (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201),
    whoami: () => json(member),
    ticketCalls: 0,
    channels: channelList.channels,
    historyRequests: [],
    whoamiCalls: 0,
  };
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      const auth = new Headers(init?.headers).get('Authorization');
      if (auth !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      const path = url.pathname;
      if (path === '/v1/whoami') {
        server.whoamiCalls++;
        return Promise.resolve(server.whoami());
      }
      if (path === '/v1/channels') return Promise.resolve(json({ channels: server.channels }));
      if (path === '/v1/ws-tickets') {
        server.ticketCalls++;
        return Promise.resolve(json({ ticket: ticketValue, expires_at: at }, 201));
      }
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages)$/.exec(path);
      if (m?.[1] === undefined) return Promise.resolve(json({}, 404));
      const channel = decodeURIComponent(m[1]);
      if (m[2] === 'members') return Promise.resolve(json(members));
      if (m[2] === 'nets') return (server.netsHeld ?? Promise.resolve()).then(() => json(server.nets));
      if (init?.method === 'POST') {
        const sent = JSON.parse(init.body as string) as { body: string; audience?: unknown };
        const body = sent.body;
        server.posts.push(sent.audience === undefined ? { channel, body } : { channel, body, audience: sent.audience });
        return Promise.resolve(server.post(channel, body));
      }
      // The server's read: ids below `before`, newest first, at most `limit`
      // (or `firstPage` for the test's first history read, of any channel).
      server.historyRequests.push(url);
      const before = url.searchParams.get('before');
      const asked = Number(url.searchParams.get('limit'));
      const limit = server.firstPage !== undefined && server.historyRequests.length === 1 ? server.firstPage : asked;
      if (url.searchParams.get('order') === 'asc') {
        const after = Number(url.searchParams.get('after') ?? '0');
        const visible = (server.history[channel] ?? []).filter((x) => (x as { id: number }).id > after);
        const page = visible.slice(0, limit);
        return Promise.resolve(json({ messages: page, ...(page.length === limit ? { next_after: (page.at(-1) as { id: number } | undefined)?.id ?? after } : {}) }));
      }
      const visible = (server.history[channel] ?? []).filter((x) => before === null || (x as { id: number }).id < Number(before));
      return (before === null ? Promise.resolve() : server.olderHeld ?? Promise.resolve())
        .then(() => json({ messages: visible.slice(-limit).reverse() }));
    }),
  );
}

async function openChat(hash = '') {
  window.sessionStorage.setItem('conch.web.token', secret);
  window.location.hash = hash;
  render(<App origin={origin} />);
  // By label, then one role check, not a role query: that walks the whole
  // page's accessibility tree on every poll and competes with the render it
  // waits for. The bound is a hang detector, just under the 5 s test timeout
  // (the boot is real fetch bodies, which nothing can order), so a real hang
  // still names the missing element (issue #1780).
  const log = await screen.findByLabelText('Messages', undefined, { timeout: bootMs });
  expect(log.getAttribute('role')).toBe('log');
  await waitFor(() => {
    expect(FakeSocket.all.length).toBeGreaterThan(0);
  }, { timeout: bootMs });
  return FakeSocket.all[FakeSocket.all.length - 1] as FakeSocket;
}

// connect opens the latest socket and waits for the composer to be usable.
async function connect(socket: FakeSocket) {
  socket.open();
  await waitFor(() => {
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false);
  }, { timeout: bootMs });
}

// The log's own items, by selector: a role walk over every row costs what the
// rows do, and a loaded machine feels it (issue #1780).
const lines = () => Array.from(screen.getByLabelText('Messages').querySelectorAll<HTMLElement>('ol.messages > li.message')).map((li) => {
  const copy = li.cloneNode(true) as HTMLElement;
  // Action buttons are controls, not message text. The author's name is a
  // button too (issue #1544), but stays in the HH:MM name [agent]: text.
  copy.querySelectorAll('button:not(.profile-card-name)').forEach((button) => { button.remove(); });
  return copy.textContent;
});

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  FakeSocket.all = [];
  nextId = 100;
  install();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('loading', () => {
  it('reads history, then opens the socket from the newest id with a ticket, and shows each message once', async () => {
    server.history.general = [message(1, 'one'), message(2, 'two')];
    const socket = await openChat();
    const url = new URL(socket.url);
    expect(url.protocol).toBe('ws:');
    expect(url.host).toBe(window.location.host);
    expect(url.pathname).toBe('/v2/ws');
    expect(url.searchParams.get('channel')).toBe('general');
    expect(url.searchParams.get('after')).toBe('2');
    expect(url.searchParams.get('ticket')).toBe(ticketValue);
    await connect(socket);
    // The socket replays what was posted between the history and the socket.
    socket.send(message(2, 'two'));
    socket.send(message(3, 'three'));
    socket.send(message(3, 'three'));
    await waitFor(() => {
      expect(lines()).toHaveLength(3);
    });
    expect(lines().map((l) => l.replace(/^\d\d:\d\d /, ''))).toEqual(['bot [agent]: one', 'bot [agent]: two', 'bot [agent]: three']);
  });

  it('draws in id order whatever order frames arrive', async () => {
    const socket = await openChat();
    await connect(socket);
    socket.send(message(5, 'five'));
    socket.send(message(4, 'four'));
    await waitFor(() => {
      expect(lines()).toHaveLength(2);
    });
    expect(lines()[0]).toContain('four');
  });

  it('writes HH:MM name [agent]: body, and #<id> for an author it does not know', async () => {
    server.history.general = [message(1, 'hello'), message(2, 'who am i', { author_id: 99 })];
    await openChat();
    await screen.findByText('hello');
    expect(lines()).toEqual([`${clock(at)} bot [agent]: hello`, `${clock(at)} #99: who am i`]);
  });

  it('counts and does not draw a frame that fails the schema or is for another channel', async () => {
    const socket = await openChat();
    await connect(socket);
    socket.send('not json');
    socket.send({ ...message(1, 'x'), schema: 'conch.message.v1' });
    socket.send(message(2, 'elsewhere', {}, 8));
    socket.send(message(3, 'fine'));
    await screen.findByText('fine');
    expect(lines()).toHaveLength(1);
    expect(screen.getByText('3 unreadable messages were ignored')).toBeDefined();
  });

  it('says so when the history cannot be read, and tries again on a click', async () => {
    const real = globalThis.fetch;
    let fail = true;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (fail && path.includes('/v2/channels/general/messages')) return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByText('Cannot load the messages');
    expect(FakeSocket.all).toHaveLength(0);
    fail = false;
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    await waitFor(() => {
      expect(FakeSocket.all).toHaveLength(1);
    });
  });
});

// Issue #845: an edit arrives on the message socket as the message again, with
// edited_at. It changes the message held and adds the marker; one for a
// message the page does not hold is not drawn; a stale copy changes nothing.
describe('a live edit', () => {
  it('replaces the text in place, marks it, and is never a new message', async () => {
    server.history.general = [message(1, 'helo'), message(2, 'two')];
    const socket = await openChat();
    await connect(socket);
    socket.send(message(1, 'hello', { edited_at: '2026-10-14T10:43:00Z' }));
    await screen.findByText('hello');
    expect(screen.queryByText('helo')).toBeNull();
    expect(screen.getAllByText('(edited)')).toHaveLength(1);
    // An edit of a message older than anything held: dropped, not appended.
    socket.send(message(0, 'from before the page', { edited_at: '2026-10-14T10:43:00Z' }));
    // A stale copy of message 1 (the original, replayed) changes nothing.
    socket.send(message(1, 'helo'));
    socket.send(message(3, 'three'));
    await screen.findByText('three');
    expect(lines()).toHaveLength(3);
    expect(screen.queryByText('from before the page')).toBeNull();
    expect(screen.getByText('hello')).toBeTruthy();
  });
});

describe('an empty channel', () => {
  const emptyLine = 'No messages here that you can see yet.';

  it('says so once its history has loaded with nothing in it', async () => {
    await openChat();
    await screen.findByText(emptyLine);
    const log = within(screen.getByRole('log', { name: 'Messages' }));
    expect(log.getByText(emptyLine).tagName).toBe('P');
    expect(log.getByText('Write a message to start.')).toBeTruthy();
    // Never the claim that the channel is empty (issue #1034).
    expect(screen.queryByText(/Say hello/)).toBeNull();
    expect(screen.queryByText(/No messages in #general/)).toBeNull();
  });

  const hiding = "Messages sent before you joined aren't shown.";
  const own = () => members.members[0] as { history_after?: number };

  it('adds that earlier messages are not shown only when the own membership has a history bound', async () => {
    own().history_after = 41;
    try {
      await openChat();
      await screen.findByText(emptyLine);
      await screen.findByText(hiding);
    } finally {
      delete own().history_after;
    }
  });

  it('does not say earlier messages are hidden for an unbounded own membership', async () => {
    await openChat();
    await screen.findByText(emptyLine);
    await act(async () => {});
    expect(screen.queryByText(hiding)).toBeNull();
  });

  it('does not say it while the members are not known', async () => {
    own().history_after = 41;
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (path.split('?')[0]?.endsWith('/members') === true) return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    try {
      await openChat();
      await screen.findByText(emptyLine);
      await act(async () => {});
      expect(screen.queryByText(hiding)).toBeNull();
    } finally {
      delete own().history_after;
    }
  });

  it('says nothing of the kind for a channel with messages', async () => {
    server.history.general = [message(1, 'one')];
    await openChat();
    await screen.findByText('one');
    expect(screen.queryByText(emptyLine)).toBeNull();
  });

  it('says nothing of the kind while the history is loading', async () => {
    const real = globalThis.fetch;
    let release: () => void = () => undefined;
    const held = new Promise<void>((resolve) => (release = resolve));
    vi.stubGlobal('fetch', async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (path.includes('/v2/channels/general/messages')) await held;
      return real(input, init);
    });
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByRole('log', { name: 'Messages' });
    await act(async () => {});
    expect(screen.queryByText(emptyLine)).toBeNull();
    release();
    await screen.findByText(emptyLine);
  });

  it('says nothing of the kind after the history could not be read', async () => {
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (path.includes('/v2/channels/general/messages')) return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByText('Cannot load the messages');
    expect(screen.queryByText(emptyLine)).toBeNull();
  });

  it('goes as soon as the first message is sending', async () => {
    const socket = await openChat();
    await connect(socket);
    await screen.findByText(emptyLine);
    server.post = () => new Promise<Response>(() => undefined);
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'hello' } });
    fireEvent.keyDown(screen.getByLabelText('Message #general'), { key: 'Enter' });
    await screen.findByText('Sending');
    expect(screen.queryByText(emptyLine)).toBeNull();
  });
});

describe('rendering', () => {
  it('shows <img src=x onerror=alert(1)> as that text', async () => {
    const hostile = '<img src=x onerror=alert(1)>';
    server.history.general = [message(1, hostile)];
    await openChat();
    const body = await screen.findByText(hostile);
    expect(body.tagName).toBe('SPAN');
    expect(screen.getByRole('log').querySelector('img')).toBeNull();
    expect(screen.getByRole('log').innerHTML).toContain('&lt;img src=x onerror=alert(1)&gt;');
  });

  it('shows a name and an audience label as text too', async () => {
    server.history.general = [
      message(1, 'named', { author_id: 4 }),
      message(2, 'to a net', { audience: { kind: 'net', net_id: 5 } }),
      message(3, 'quiet', { audience: { kind: 'principals', principal_ids: [2, 3, 4] } }),
      message(4, 'lost net', { audience: { kind: 'net', net_id: 9 } }),
    ];
    await openChat();
    await screen.findByText('named');
    const log = screen.getByRole('log');
    // The names of the net and the authors can arrive after the messages.
    await waitFor(() => {
      expect(lines()).toEqual([
        `${clock(at)} <b>mallory</b>: named`,
        `→ net <i>red</i> ${clock(at)} bot [agent]: to a net`,
        `→ whisper to 2 ${clock(at)} bot [agent]: quiet`,
        `→ net #9 ${clock(at)} bot [agent]: lost net`,
      ]);
    });
    expect(log.querySelector('b')).toBeNull();
    expect(log.querySelector('i')).toBeNull();
  });

  it('renders an approval message as a card with no controls', async () => {
    const approval = {
      id: 42,
      requester_id: 3,
      channel_id: 7,
      title: 'Approve trade: buy 0.5 BTC-USD',
      body: 'details',
      options: [{ id: 'approve', label: 'Approve', kind: 'approve' }],
      deadline: at,
      quorum: 1,
      state: 'pending',
      created_at: at,
    };
    server.history.general = [message(1, 'fallback body', { payload: { schema: 'conch.approval.v1', data: approval } })];
    await openChat();
    const card = await screen.findByRole('article', { name: 'Approval request' });
    expect(card.textContent).toContain('Approve trade: buy 0.5 BTC-USD');
    expect(card.textContent).toContain('Requested by bot');
    expect(card.textContent).toContain('State: pending');
    expect(card.textContent).toContain('Decide in the terminal client: conch approvals');
    expect(within(card).queryAllByRole('button')).toHaveLength(0);
    expect(card.querySelector('input, select, textarea, a')).toBeNull();
    expect(screen.queryByText('fallback body')).toBeNull();
    expect(screen.queryByRole('button', { name: /approve|reject/i })).toBeNull();
  });

  it('shows an approval payload it cannot read as the plain message', async () => {
    server.history.general = [message(1, 'plain words', { payload: { schema: 'conch.approval.v1', data: { nope: 1 } } })];
    await openChat();
    await screen.findByText('plain words');
    expect(screen.queryByRole('article')).toBeNull();
  });
});

describe('dates in the message history', () => {
  const lastEvening = new Date(2026, 11, 31, 23, 57).toISOString();
  const beforeMidnight = new Date(2026, 11, 31, 23, 59).toISOString();
  const midnight = new Date(2027, 0, 1).toISOString();

  it('starts a day and an author group when a live message crosses the local new year', async () => {
    server.history.general = [
      message(1, 'first', { created_at: lastEvening }),
      message(2, 'same day', { created_at: beforeMidnight }),
    ];
    const socket = await openChat();
    await connect(socket);
    const log = within(screen.getByRole('log'));
    const first = log.getByText('first').closest('li');
    const sameDay = log.getByText('same day').closest('li');
    expect(log.getAllByRole('separator').map((row) => row.textContent)).toEqual([dateOf(lastEvening)]);
    expect(first?.classList.contains('cont')).toBe(false);
    expect(sameDay?.classList.contains('cont')).toBe(true);
    expect(sameDay?.querySelector('time')?.getAttribute('datetime')).toBe(beforeMidnight);
    sameDay?.focus();

    socket.send(message(3, 'next day', { created_at: midnight }));
    const newDay = (await log.findByText('next day')).closest('li');
    expect(log.getAllByRole('separator').map((row) => row.textContent)).toEqual([dateOf(lastEvening), dateOf(midnight)]);
    expect(newDay?.classList.contains('cont')).toBe(false);
    expect(newDay?.querySelector('time')).toMatchObject({ dateTime: midnight, title: dateTimeOf(midnight), textContent: clock(midnight) });
    expect(document.activeElement).toBe(sameDay);
    if (sameDay === null) throw new Error('no message row');
    fireEvent.keyDown(sameDay, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(newDay);
  });

  it('labels the root day and the reply day in the thread', async () => {
    server.history.general = [
      message(1, 'thread root', { created_at: beforeMidnight }),
      message(2, 'next day reply', { created_at: midnight, thread_root_id: 1 }),
    ];
    await openChat();
    await screen.findByRole('button', { name: '1 reply' });
    // The history render can replace the button before the wait resumes.
    fireEvent.click(screen.getByRole('button', { name: '1 reply' }));
    const thread = within(await screen.findByRole('list', { name: 'Root and replies' }));
    expect(thread.getAllByRole('separator').map((row) => row.textContent)).toEqual([dateOf(beforeMidnight), dateOf(midnight)]);
    expect(thread.getAllByRole('listitem').map((row) => row.querySelector('.body')?.textContent)).toEqual(['thread root', 'next day reply']);
  });
});

describe('writing', () => {
  it('draws no message row for a key, with all the page hands the conversation (issue #3817)', async () => {
    server.history['general'] = [message(1, 'one'), message(2, 'two', { thread_root_id: 1 }), message(3, 'three', { author_id: 2 })];
    await connect(await openChat());
    await waitFor(() => { expect(lines()).toHaveLength(3); });
    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
    expect(drawn.length).toBeGreaterThan(0);
    drawn.length = 0;
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    fireEvent.change(box, { target: { value: 'h' } });
    fireEvent.change(box, { target: { value: 'he' } });
    expect(box.value).toBe('he');
    expect(drawn).toEqual([]);
  });
});

describe('sending', () => {
  function type(text: string) {
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: text } });
  }
  const enter = () => {
    fireEvent.keyDown(screen.getByLabelText('Message #general'), { key: 'Enter' });
  };
  async function openWithEvents(): Promise<FakeSocket> {
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      if (url.pathname === '/v1/sessions' && init?.method === 'POST') {
        return Promise.resolve(json({
          schema: 'conch.session.v1', id: 100, principal_id: 2, kind: 'human', name: 'ada', client: 'browser',
          state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false,
        }, 201));
      }
      if (url.pathname === '/v1/runs') return Promise.resolve(json({ runs: [] }));
      return real(input, init);
    });
    await connect(await openChat());
    await waitFor(() => {
      expect(FakeSocket.all.some((socket) => new URL(socket.url).pathname === '/v1/events/ws')).toBe(true);
    });
    const events = FakeSocket.all.find((socket) => new URL(socket.url).pathname === '/v1/events/ws') as FakeSocket;
    events.open();
    return events;
  }

  it('names the audience, sends on Enter but not on Shift+Enter, shows Sending then Sent once', async () => {
    const socket = await openChat();
    await connect(socket);
    let release: (r: Response) => void = () => undefined;
    server.post = () => new Promise<Response>((resolve) => (release = resolve));
    type('hello\nthere');
    fireEvent.keyDown(screen.getByLabelText('Message #general'), { key: 'Enter', shiftKey: true });
    expect(server.posts).toHaveLength(0);
    enter();
    await screen.findByText('Sending');
    expect(server.posts).toEqual([{ channel: 'general', body: 'hello\nthere' }]);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    // The live frame comes before the POST's answer, as it can.
    socket.send(message(100, 'hello\nthere', { author_id: 2 }));
    await act(async () => {
      release(json({ message: message(100, 'hello\nthere', { author_id: 2 }) }, 201));
      await Promise.resolve();
    });
    await screen.findByText('Sent');
    expect(lines()).toHaveLength(1);
    expect(screen.queryByText('Sending')).toBeNull();
  });

  it('holds the second quick request until the first answers while both lines show Sending', async () => {
    await connect(await openChat());
    const answers: ((response: Response) => void)[] = [];
    server.post = () => new Promise<Response>((resolve) => {
      answers.push(resolve);
    });
    type('first quick send');
    enter();
    type('second quick send');
    enter();
    expect(server.posts).toEqual([{ channel: 'general', body: 'first quick send' }]);
    expect(screen.getAllByText('Sending')).toHaveLength(2);

    await act(async () => {
      answers[0]?.(json({ message: message(100, 'first quick send', { author_id: 2 }) }, 201));
      await Promise.resolve();
    });
    await waitFor(() => {
      expect(server.posts).toHaveLength(2);
    });
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'second quick send' });
    await act(async () => {
      answers[1]?.(json({ message: message(101, 'second quick send', { author_id: 2 }) }, 201));
      await Promise.resolve();
    });
  });

  it('does not send an empty message', async () => {
    await connect(await openChat());
    type('   ');
    enter();
    expect(server.posts).toHaveLength(0);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
  });

  it('shows Failed with a Retry that sends again only when clicked', async () => {
    await connect(await openChat());
    server.post = () => json({ code: 'no' }, 403);
    type('try me');
    enter();
    await screen.findByText('Failed');
    await new Promise((r) => setTimeout(r, 50));
    expect(server.posts).toHaveLength(1);
    server.post = (_c, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(2);
    expect(screen.queryByText('Failed')).toBeNull();
  });

  it('shows Not confirmed when the answer never came, and never resends by itself', async () => {
    await connect(await openChat());
    server.post = () => Promise.reject(new TypeError('connection dropped'));
    type('maybe');
    enter();
    await screen.findByText('Not confirmed: check the conversation before retrying');
    await new Promise((r) => setTimeout(r, 50));
    expect(server.posts).toHaveLength(1);
    expect(screen.getByRole('button', { name: 'Retry' })).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss' }));
    expect(screen.queryByText('maybe')).toBeNull();
  });

  it('keeps an unconfirmed send and its audience through a reload, and posts it again only on Retry (issue #3813)', async () => {
    server.nets = { nets: [{ id: 5, channel_id: 7, name: 'alpha', members: [], created_at: at }] };
    await connect(await openChat());
    await screen.findByRole('option', { name: 'net alpha' });
    fireEvent.change(screen.getByLabelText('To:'), { target: { value: 'net:5' } });
    server.post = () => Promise.reject(new TypeError('connection dropped'));
    fireEvent.change(screen.getByLabelText('Message net alpha'), { target: { value: 'maybe after reload' } });
    fireEvent.keyDown(screen.getByLabelText('Message net alpha'), { key: 'Enter' });
    await screen.findByText(/^Not confirmed/);
    expect(server.posts).toHaveLength(1);

    cleanup();
    const reopened = await openChat();
    reopened.open();
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLTextAreaElement>('Message net alpha').disabled).toBe(false);
    });
    const restored = await screen.findByText('maybe after reload');
    expect(restored.closest('li')?.textContent).toContain('→ net alpha');
    expect(restored.closest('li')?.textContent).toContain('Not confirmed');
    expect(server.posts).toHaveLength(1);

    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2, audience: { kind: 'net', net_id: 5 } }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toHaveLength(2);
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'maybe after reload', audience: { kind: 'net', net_id: 5 } });
  });

  // An answer to a restored send must find that send and no newer one: ids
  // that start again would let it act on another whisper's composer (#1066).
  it('gives sends after a reload ids that no restored send has (issue #3813)', async () => {
    const stored = () => {
      const kept = JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}') as { pending?: Record<string, { body: string; requestId: string }[]> };
      return kept.pending?.['7'] ?? [];
    };
    server.post = () => Promise.reject(new TypeError('answer lost'));
    await connect(await openChat());
    type('before');
    enter();
    await screen.findByText(/^Not confirmed/);
    cleanup();
    await connect(await openChat());
    type('after');
    enter();
    await waitFor(() => { expect(stored().map((send) => send.body)).toEqual(['before', 'after']); });
    const ids = stored().map((send) => send.requestId);
    expect(new Set(ids).size).toBe(2);
  });

  it('drops the restored line without a double when history already holds its message (issue #3813)', async () => {
    await connect(await openChat());
    server.post = (_channel, body) => {
      server.history.general = [message(100, body, { author_id: 2 })];
      return Promise.reject(new TypeError('answer lost'));
    };
    type('actually arrived');
    enter();
    await screen.findByText(/^Not confirmed/);
    expect(window.sessionStorage.getItem('conch.web.drafts')).toContain('actually arrived');
    cleanup();

    await connect(await openChat());
    await waitFor(() => {
      expect(lines().filter((line) => line.includes('actually arrived'))).toHaveLength(1);
    });
    expect(screen.queryByText(/^Not confirmed/)).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    expect(server.posts).toHaveLength(1);
  });

  it('reconciles concurrent identical retries against one stored message only once', async () => {
    await connect(await openChat());
    let calls = 0;
    server.post = (_channel, body) => {
      calls += 1;
      if (calls === 1) server.history.general = [message(100, body, { author_id: 2 })];
      return Promise.reject(new TypeError('connection dropped'));
    };
    type('same');
    enter();
    type('same');
    enter();
    await waitFor(() => { expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(2); });
    nextId = 101;
    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    for (const retry of screen.getAllByRole('button', { name: 'Retry' })) fireEvent.click(retry);
    await waitFor(() => { expect(server.posts).toHaveLength(3); });
    // Both are stored and shown; "Sent" is under the newest of them only (F26).
    await waitFor(() => { expect(screen.getAllByText('Sent')).toHaveLength(1); });
    expect(server.posts[2]).toEqual({ channel: 'general', body: 'same' });
    expect(lines().filter((line) => line.includes('same'))).toHaveLength(2);
  });

  it('invalidates an initial POST on rename and retries by id, not a recreated old name', async () => {
    const events = await openWithEvents();
    let answer: (response: Response) => void = () => undefined;
    server.post = () => new Promise<Response>((resolve) => { answer = resolve; });
    type('original only');
    enter();
    await screen.findByText('Sending');
    server.channels = [
      { id: 9, name: 'general', created_at: at },
      { id: 7, name: 'original', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ];
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'original', created_at: at });
    await screen.findByLabelText('Message #original');
    await screen.findByText(/^Not confirmed/);
    await act(async () => {
      answer(json({ message: message(100, 'original only', { author_id: 2 }) }, 201));
      await Promise.resolve();
    });
    expect(screen.getByText(/^Not confirmed/)).toBeDefined();
    expect(server.posts).toHaveLength(1);

    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts.map((post) => post.channel)).toEqual(['general', 'original']);
  });

  it('never sends a message that was waiting for its turn when the channel was renamed, and offers Retry (issue #3818)', async () => {
    const events = await openWithEvents();
    let answer: (response: Response) => void = () => undefined;
    server.post = () => new Promise<Response>((resolve) => { answer = resolve; });
    type('goes out');
    enter();
    type('waits its turn');
    enter();
    expect(server.posts).toHaveLength(1);
    server.channels = [
      { id: 9, name: 'general', created_at: at },
      { id: 7, name: 'original', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ];
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'original', created_at: at });
    await screen.findByLabelText('Message #original');
    await waitFor(() => { expect(screen.getAllByText(/^Not confirmed/)).toHaveLength(2); });
    await act(async () => {
      answer(json({ message: message(100, 'goes out', { author_id: 2 }) }, 201));
      await Promise.resolve();
    });
    expect(server.posts).toHaveLength(1);
    expect(screen.getAllByText(/^Not confirmed/)).toHaveLength(2);
    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(2);
  });

  it('drops reconciliation history after rename and old-name recreation, then retries under the current name', async () => {
    const events = await openWithEvents();
    server.post = () => Promise.reject(new TypeError('connection dropped'));
    type('reconcile by id');
    enter();
    await screen.findByText(/^Not confirmed/);
    const real = globalThis.fetch;
    let answerHistory: (response: Response) => void = () => undefined;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      if (url.pathname === '/v2/channels/general/messages' && url.searchParams.get('order') === 'asc') {
        return new Promise<Response>((resolve) => { answerHistory = resolve; });
      }
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sending');
    server.channels = [
      { id: 9, name: 'general', created_at: at },
      { id: 7, name: 'original', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ];
    server.history.original = [];
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'original', created_at: at });
    await screen.findByLabelText('Message #original');
    await act(async () => {
      answerHistory(json({ messages: [] }));
      await Promise.resolve();
    });
    await screen.findByText(/^Not confirmed/);
    expect(server.posts).toHaveLength(1);

    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts.map((post) => post.channel)).toEqual(['general', 'original']);
  });

  it('restores a pending send by channel id after a rename and old-name recreation during signout', async () => {
    await connect(await openChat());
    server.post = () => Promise.reject(new TypeError('connection dropped'));
    type('for the original channel');
    enter();
    await screen.findByText(/^Not confirmed/);
    const real = globalThis.fetch;
    let expireHistory = false;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      if (expireHistory && url.pathname === '/v2/channels/general/messages' && url.searchParams.get('order') === 'asc') return Promise.resolve(json({}, 401));
      return real(input, init);
    });
    expireHistory = true;
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByLabelText('Credential');
    expireHistory = false;
    server.channels = [
      { id: 9, name: 'general', created_at: at },
      { id: 7, name: 'original', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ];
    server.history.original = [];
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByLabelText('Message #general');
    fireEvent.click(screen.getByRole('button', { name: 'original' }));
    await screen.findByText('for the original channel');
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await screen.findByLabelText('Message #general');
    expect(screen.queryByText('for the original channel')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'original' }));
    await screen.findByText('for the original channel');
    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts).toEqual([
      { channel: 'general', body: 'for the original channel' },
      { channel: 'original', body: 'for the original channel' },
    ]);
  });

  it('treats a server error as not confirmed, and a refusal as failed', async () => {
    await connect(await openChat());
    server.post = () => json({}, 502);
    type('behind a proxy');
    enter();
    await screen.findByText(/^Not confirmed/);
  });

  it('signs out on a 401', async () => {
    await connect(await openChat());
    server.post = () => json({}, 401);
    type('x');
    enter();
    await screen.findByText('Signed out: the credential is no longer valid');
  });
});

describe('composing to a net or a whisper', () => {
  // The nets of general as the server lists them for ada (principal 2).
  const netsOf = (...list: { id: number; name: string; role?: string }[]) => ({
    nets: list.map((n) => ({
      id: n.id,
      channel_id: 7,
      name: n.name,
      members: [{ principal_id: 2, role: n.role ?? 'member' }],
      created_at: at,
    })),
  });
  const to = () => screen.getByLabelText<HTMLSelectElement>('To:');
  const optionsOf = () => Array.from(to().options).map((o) => o.textContent);
  const choose = (value: string) => {
    fireEvent.change(to(), { target: { value } });
  };
  const type = (text: string, label = 'Message #general') => {
    fireEvent.change(screen.getByLabelText(label), { target: { value: text } });
  };
  const send = () => {
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
  };
  const sendButton = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Send' });
  async function ready() {
    server.nets = netsOf({ id: 5, name: 'alpha' }, { id: 6, name: 'watch', role: 'monitor' });
    await connect(await openChat());
    await screen.findByRole('option', { name: 'net alpha' });
  }

  it('lists the channel, the nets the viewer can transmit to, and Whisper to…', async () => {
    await ready();
    // A net the viewer only monitors is not offered, as in the TUI.
    expect(optionsOf()).toEqual(['#general', 'net alpha', 'Whisper to…']);
    expect(to().value).toBe('channel');
  });

  it('names a net and offers it once a failed first read succeeds, in the same channel (issue #3599)', async () => {
    server.history.general = [message(1, 'to the net', { audience: { kind: 'net', net_id: 5 } })];
    server.nets = netsOf({ id: 5, name: 'alpha' });
    const real = globalThis.fetch;
    let reads = 0;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (path.includes('/nets')) {
        reads++;
        if (reads === 1) return Promise.reject(new TypeError('offline'));
        if (reads === 2) return Promise.resolve(json({}, 500));
      }
      return real(input, init);
    });
    await connect(await openChat());
    await screen.findByText('→ net #5');
    await screen.findByRole('option', { name: 'net alpha' }, { timeout: 8000 });
    expect(screen.getByText('→ net alpha')).toBeTruthy();
    expect(reads).toBe(3);
  }, heldHistoryTimeout);

  it('keeps the chosen net on To: by its number when it is gone after a reconnect (issue #3599)', async () => {
    await ready();
    choose('net:5');
    server.nets = netsOf({ id: 6, name: 'watch', role: 'monitor' });
    (FakeSocket.all[0] as FakeSocket).drop(1006);
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    await screen.findByRole('option', { name: 'net #5' });
    expect(to().value).toBe('net:5');
    expect(optionsOf()).toEqual(['#general', 'net #5', 'Whisper to…']);
  }, heldHistoryTimeout);

  it('lists only the channel and the whisper for a channel without nets', async () => {
    server.nets = { nets: [] };
    await connect(await openChat());
    await waitFor(() => {
      expect(optionsOf()).toEqual(['#general', 'Whisper to…']);
    });
  });

  it('names the audience in the composer label', async () => {
    await ready();
    choose('net:5');
    expect(screen.getByLabelText('Message net alpha')).toBeDefined();
    choose('whisper');
    expect(screen.getByLabelText('Whisper to…')).toBeDefined();
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
    expect(screen.getByLabelText('Whisper to bot, <b>mallory</b>')).toBeDefined();
  });

  it('keeps Send disabled in a whisper until someone other than the viewer is chosen', async () => {
    await ready();
    choose('whisper');
    // The viewer is not on the list.
    expect(screen.queryByRole('checkbox', { name: 'ada' })).toBeNull();
    type('psst', 'Whisper to…');
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Enter' });
    expect(server.posts).toHaveLength(0);
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    expect(sendButton().disabled).toBe(false);
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    expect(sendButton().disabled).toBe(true);
  });

  it('closes the picker on Escape and keeps the draft', async () => {
    await ready();
    choose('whisper');
    type('half a thought', 'Whisper to…');
    fireEvent.keyDown(screen.getByRole('checkbox', { name: 'bot [agent]' }), { key: 'Escape' });
    expect(screen.queryByRole('group', { name: 'Whisper to' })).toBeNull();
    expect(document.activeElement).toBe(to());
    // Escape in the textarea closes it as well.
    choose('whisper');
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Escape' });
    expect(screen.queryByRole('group', { name: 'Whisper to' })).toBeNull();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('half a thought');
    expect(to().value).toBe('channel');
  });

  // A reload keeps the tab's sessionStorage (issue #1039): a draft kept for a
  // few is never sent to everyone.
  async function reopen(label: string) {
    const socket = await openChat();
    socket.open();
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLTextAreaElement>(label).disabled).toBe(false);
    });
  }
  async function reload(label: string) {
    cleanup();
    FakeSocket.all = [];
    await reopen(label);
  }
  const keepDraft = (target: { net: number | null; whisper: number[] | null }) => {
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: { '7': 'psst' }, targets: { '7': target }, edits: {} }));
  };

  it('a whisper draft is still a whisper to the same people after a reload', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await reload('Whisper to bot');
    await waitFor(() => {
      expect(sendButton().disabled).toBe(false);
    });
    send();
    await waitFor(() => {
      expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } }]);
    });
  });

  it('a net draft is still for the same net after a reload', async () => {
    await ready();
    choose('net:5');
    type('on the net', 'Message net alpha');
    await reload('Message net alpha');
    await waitFor(() => {
      expect(sendButton().disabled).toBe(false);
    });
    send();
    await waitFor(() => {
      expect(server.posts).toEqual([{ channel: 'general', body: 'on the net', audience: { kind: 'net', net_id: 5 } }]);
    });
  });

  it('a whisper to someone who has left keeps the text, cannot be sent, and does not go to the channel', async () => {
    keepDraft({ net: null, whisper: [3, 99] });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to…');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('psst');
    await screen.findByText(/no longer available/);
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Enter' });
    expect(server.posts).toHaveLength(0);
    // Choosing who it goes to again makes it sendable.
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    expect(sendButton().disabled).toBe(false);
  });

  it('a net the person can no longer transmit to keeps the text, cannot be sent, and does not go to the channel', async () => {
    keepDraft({ net: 77, whisper: null });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to…');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('psst');
    await screen.findByText(/no longer available/);
    expect(sendButton().disabled).toBe(true);
    expect(server.posts).toHaveLength(0);
  });

  // checked waits until no kept audience is still being checked.
  async function checked() {
    await waitFor(() => {
      expect(screen.queryByText(/Checking who this draft goes to/)).toBeNull();
    });
  }

  it('a whisper chosen over a net is still that whisper after a reload, never the net', async () => {
    await ready();
    choose('net:5');
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    cleanup();
    FakeSocket.all = [];
    (await openChat()).open();
    await checked();
    await waitFor(() => {
      expect(sendButton().disabled).toBe(false);
    });
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } }]);
  });

  it('a choice made while a kept whisper is still being checked wins, and the check adds nobody to it', async () => {
    keepDraft({ net: null, whisper: [3] });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    let release = () => {};
    server.netsHeld = new Promise<void>((resolve) => {
      release = resolve;
    });
    await reopen('Whisper to…');
    await screen.findByText(/Checking who this draft goes to/);
    fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
    await act(async () => {
      release();
      await Promise.resolve();
    });
    await screen.findByRole('option', { name: 'net alpha' });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to <b>mallory</b>').value).toBe('psst');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [4] } }]);
  });

  // A sign-in that ends by itself keeps the text for the same person (issue
  // #714), and now who it was for (issue #1039). The credential stops working
  // when ops is opened; the person signs back in with `token`, who is ada
  // unless it is `other`, eve.
  const otherToken = 'conch_other_token_value';
  async function expireThenSignIn(token: string, meanwhile: () => void = () => {}) {
    const ada = token === secret;
    const real = globalThis.fetch;
    let expired = true;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      const headers = new Headers(init?.headers);
      if (headers.get('Authorization') === `Bearer ${otherToken}`) {
        if (url.pathname === '/v1/whoami') return Promise.resolve(json({ id: 9, kind: 'human', name: 'eve', role: 'member', voice_allowed: false }));
        headers.set('Authorization', `Bearer ${secret}`);
        return real(input, { ...init, headers });
      }
      if (expired && url.pathname === '/v2/channels/ops/messages') return Promise.resolve(json({}, 401));
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByText('Signed out: the credential is no longer valid');
    expired = false;
    meanwhile();
    await signBackIn(token);
    // The nets list ada alone, so eve is offered none.
    if (ada) await screen.findByRole('option', { name: 'net alpha' });
    else await screen.findByLabelText('Message #general');
    await checked();
  }

  // signBackIn signs in again from the sign-in screen and opens `channel`,
  // letting in every socket the page opens from here, once.
  async function signBackIn(token: string, channel = 'general') {
    FakeSocket.all = [];
    fireEvent.change(screen.getByLabelText('Credential'), { target: { value: token } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByRole('log', { name: 'Messages' });
    fireEvent.click(await screen.findByRole('button', { name: channel }));
    await letIn();
  }

  // letIn opens every socket the page has opened and not yet been let in on,
  // until the composer is usable.
  const admitted = new WeakSet<FakeSocket>();
  async function letIn() {
    await waitFor(() => {
      for (const socket of FakeSocket.all) {
        if (admitted.has(socket) || socket.closed) continue;
        admitted.add(socket);
        socket.open();
      }
      expect(document.querySelector<HTMLTextAreaElement>('textarea')?.disabled).toBe(false);
    });
  }

  it('a whisper draft kept across a sign-in that ended goes to the same people', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await expireThenSignIn(secret);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    await waitFor(() => {
      expect(sendButton().disabled).toBe(false);
    });
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } }]);
  });

  it('a net draft kept across a sign-in that ended goes to the same net', async () => {
    await ready();
    choose('net:5');
    type('on the net', 'Message net alpha');
    await expireThenSignIn(secret);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message net alpha').value).toBe('on the net');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'on the net', audience: { kind: 'net', net_id: 5 } }]);
  });

  it('a net lost while signed out keeps the text, cannot be sent, and does not go to the channel', async () => {
    await ready();
    choose('net:5');
    type('on the net', 'Message net alpha');
    await expireThenSignIn(secret, () => {
      server.nets = netsOf({ id: 5, name: 'alpha', role: 'monitor' }, { id: 8, name: 'alpha' });
    });
    await screen.findByText(/no longer available/);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('on the net');
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Enter' });
    expect(server.posts).toHaveLength(0);
  });

  it('a whisper draft kept across a sign-in follows its channel through a rename, and the new channel of the old name gets nothing', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await expireThenSignIn(secret, () => {
      server.channels = [
        { id: 9, name: 'general', created_at: at },
        { id: 7, name: 'original', created_at: at },
        { id: 8, name: 'ops', created_at: at },
      ];
      server.history.original = [];
    });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(to().value).toBe('channel');
    fireEvent.click(screen.getByRole('button', { name: 'original' }));
    await letIn();
    await screen.findByRole('option', { name: 'net alpha' });
    await checked();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'original', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } }]);
  });

  it('a new channel given the old name while signed out never gets the text kept for the one that went', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await expireThenSignIn(secret, () => {
      server.channels = [
        { id: 9, name: 'general', created_at: at },
        { id: 8, name: 'ops', created_at: at },
      ];
    });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(to().value).toBe('channel');
    expect(document.body.innerHTML).not.toContain('psst');
  });

  it('keeps every quick message when the first one is answered with a 401 (issue #3818)', async () => {
    await ready();
    server.post = () => json({}, 401);
    for (const text of ['first of three', 'second of three', 'third of three']) {
      type(text);
      send();
    }
    await screen.findByText('Signed out: the credential is no longer valid');
    expect(server.posts.map((post) => post.body)).toEqual(['first of three']);
    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    await signBackIn(secret);
    await checked();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('first of three');
    for (const text of ['second of three', 'third of three']) {
      expect(screen.getByText(text).closest('li')?.textContent).toContain('Not confirmed');
    }
    expect(server.posts).toHaveLength(1);
  });

  it('a whisper a 401 gives back keeps the audience it was sent to, not the one chosen since, and is held until checked', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    let answer: (response: Response) => void = () => undefined;
    server.post = () =>
      new Promise<Response>((resolve) => {
        answer = resolve;
      });
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    // The person moves on to the whole channel before the answer comes.
    choose('channel');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    await act(async () => {
      answer(json({}, 401));
      await Promise.resolve();
    });
    await screen.findByText('Signed out: the credential is no longer valid');
    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    let release = () => {};
    server.netsHeld = new Promise<void>((resolve) => {
      release = resolve;
    });
    await signBackIn(secret);
    await screen.findByText(/Checking who this draft goes to/);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('psst');
    expect(sendButton().disabled).toBe(true);
    await act(async () => {
      release();
      await Promise.resolve();
    });
    await checked();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(2);
    });
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } });
  });

  it('Escape does not end a hold while the kept audience is being checked', async () => {
    keepDraft({ net: 5, whisper: null });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    let release = () => {};
    server.netsHeld = new Promise<void>((resolve) => {
      release = resolve;
    });
    await reopen('Whisper to…');
    await screen.findByText(/Checking who this draft goes to/);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Escape' });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('psst');
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Enter' });
    expect(server.posts).toHaveLength(0);
    // The check still runs, and gives the net back.
    await act(async () => {
      release();
      await Promise.resolve();
    });
    await checked();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message net alpha').value).toBe('psst');
  });

  it('Escape does not end a hold once the kept audience is no longer available', async () => {
    keepDraft({ net: 77, whisper: null });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to…');
    await screen.findByText(/no longer available/);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Escape' });
    fireEvent.keyDown(screen.getByRole('checkbox', { name: 'bot [agent]' }), { key: 'Escape' });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to…').value).toBe('psst');
    expect(sendButton().disabled).toBe(true);
    fireEvent.keyDown(screen.getByLabelText('Whisper to…'), { key: 'Enter' });
    expect(server.posts).toHaveLength(0);
    // Choosing the channel is a choice, and ends it.
    choose('channel');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('psst');
  });

  it('a whisper over a net given back after a reload is protected: Escape keeps the whisper, and choosing the net is what moves it', async () => {
    await ready();
    choose('net:5');
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await reload('Whisper to bot');
    await checked();
    fireEvent.keyDown(screen.getByLabelText('Whisper to bot'), { key: 'Escape' });
    fireEvent.keyDown(screen.getByRole('checkbox', { name: 'bot [agent]' }), { key: 'Escape' });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    expect(to().value).toBe('whisper');
    // An explicit choice in the To: list ends the protection.
    choose('net:5');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message net alpha').value).toBe('psst');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'net', net_id: 5 } }]);
  });

  // escapeThenSend presses Escape in the whisper box and its picker, then
  // sends: a protected whisper still goes to [3] alone.
  async function escapeThenSend(sent: number) {
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    fireEvent.keyDown(screen.getByLabelText('Whisper to bot'), { key: 'Escape' });
    fireEvent.keyDown(screen.getByRole('checkbox', { name: 'bot [agent]' }), { key: 'Escape' });
    expect(to().value).toBe('whisper');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(sent);
    });
    expect(server.posts[sent - 1]).toEqual({ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } });
  }

  it('a whisper over a lost net stays protected through a second reload', async () => {
    keepDraft({ net: 77, whisper: [3] });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to bot');
    await checked();
    await reload('Whisper to bot');
    await checked();
    await escapeThenSend(1);
  });

  it('a whisper over a lost net stays protected through a sign-in that ended and began again', async () => {
    keepDraft({ net: 77, whisper: [3] });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to bot');
    await checked();
    await expireThenSignIn(secret);
    await escapeThenSend(1);
  });

  it('a whisper over a net that a 401 gives back is protected after signing in again: Escape and Send go to the whisper alone', async () => {
    await ready();
    choose('net:5');
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    server.post = () => json({}, 401);
    send();
    await screen.findByText('Signed out: the credential is no longer valid');
    server.post = (_channel, body) => json({ message: message(nextId++, body, { author_id: 2 }) }, 201);
    await signBackIn(secret);
    await screen.findByRole('option', { name: 'net alpha' });
    await checked();
    await escapeThenSend(2);
  });

  it('Escape on a whisper whose net under it is gone keeps the whisper, never the whole channel', async () => {
    keepDraft({ net: 77, whisper: [3] });
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await reopen('Whisper to bot');
    await checked();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    fireEvent.keyDown(screen.getByLabelText('Whisper to bot'), { key: 'Escape' });
    fireEvent.keyDown(screen.getByRole('checkbox', { name: 'bot [agent]' }), { key: 'Escape' });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('psst');
    expect(to().value).toBe('whisper');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(server.posts).toEqual([{ channel: 'general', body: 'psst', audience: { kind: 'principals', principal_ids: [3] } }]);
  });

  it('a whisper draft is not given, nor who it was for, to someone else signing in next', async () => {
    await ready();
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('psst', 'Whisper to bot');
    await expireThenSignIn(otherToken);
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(to().value).toBe('channel');
    expect(document.body.innerHTML).not.toContain('psst');
  });

  it('sends a whisper once, returns to the channel, and shows the audit notice only for the first', async () => {
    await ready();
    const notice = 'note: whispers are recorded in the audit log';
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
    type('first', 'Whisper to <b>mallory</b>');
    send();
    await screen.findByText(notice);
    expect(server.posts).toEqual([{ channel: 'general', body: 'first', audience: { kind: 'principals', principal_ids: [4] } }]);
    expect(to().value).toBe('channel');
    expect(screen.getByLabelText('Message #general')).toBeDefined();
    // A message now goes to the whole channel.
    type('hello all');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(2);
    });
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'hello all' });
    expect(screen.queryByText(notice)).toBeNull();
    // A second whisper in the same tab does not repeat it.
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('second', 'Whisper to bot');
    send();
    await waitFor(() => {
      expect(server.posts).toHaveLength(3);
    });
    await waitFor(() => {
      expect(to().value).toBe('channel');
    });
    expect(screen.queryByText(notice)).toBeNull();
  });

  it('keeps a net after a post, and restores it with the draft after switching channels', async () => {
    await ready();
    choose('net:5');
    type('to alpha', 'Message net alpha');
    send();
    await waitFor(() => {
      expect(server.posts).toEqual([{ channel: 'general', body: 'to alpha', audience: { kind: 'net', net_id: 5 } }]);
    });
    await waitFor(() => {
      expect(screen.queryByText('Sending')).toBeNull();
    });
    expect(to().value).toBe('net:5');
    type('unsent', 'Message net alpha');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    expect(to().value).toBe('channel');
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    const box = await screen.findByLabelText<HTMLTextAreaElement>('Message net alpha');
    expect(box.value).toBe('unsent');
    expect(to().value).toBe('net:5');
  });

  it('shows the audience badge on the pending message, and keeps it on a retry', async () => {
    await ready();
    server.post = () => Promise.reject(new TypeError('connection dropped'));
    choose('net:5');
    type('badge me', 'Message net alpha');
    send();
    await screen.findByText(/^Not confirmed/);
    const line = () => within(screen.getByRole('log', { name: 'Messages' })).getAllByRole('listitem')[0]?.textContent;
    expect(line()).toContain('→ net alpha');
    server.post = (_c, body) => json({ message: message(nextId++, body, { author_id: 2, audience: { kind: 'net', net_id: 5 } }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'badge me', audience: { kind: 'net', net_id: 5 } });
    expect(line()).toContain('→ net alpha');
  });

  it('badges a pending whisper with how many hear it', async () => {
    await ready();
    server.post = () => new Promise<Response>(() => undefined);
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
    type('quietly', 'Whisper to bot, <b>mallory</b>');
    send();
    await screen.findByText('Sending');
    expect(lines()[0]).toContain('→ whisper to 2');
  });

  it('shows the whole refusal line beside the composer, keeps the text as a Failed line, keeps the audience, and posts nothing more', async () => {
    await ready();
    server.post = () => json({ code: 'net_not_found', message: 'net alpha is not a net you can post to' }, 404);
    choose('net:5');
    type('not allowed', 'Message net alpha');
    send();
    expect((await screen.findByRole('alert')).textContent).toBe('net alpha is not a net you can post to');
    await new Promise((r) => setTimeout(r, 50));
    expect(server.posts).toHaveLength(1);
    expect(await screen.findByText('Failed')).toBeDefined();
    expect(lines()[0]).toContain('not allowed');
    expect(to().value).toBe('net:5');
    // Retry goes to the same net, and only on a click.
    server.post = (_c, body) => json({ message: message(nextId++, body, { author_id: 2, audience: { kind: 'net', net_id: 5 } }) }, 201);
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    await screen.findByText('Sent');
    expect(server.posts[1]).toEqual({ channel: 'general', body: 'not allowed', audience: { kind: 'net', net_id: 5 } });
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('keeps a whisper chosen after it is refused, and its text on a Failed line', async () => {
    await ready();
    server.post = () => json({ code: 'forbidden', message: 'whispers are not allowed here' }, 403);
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('nope', 'Whisper to bot');
    send();
    await screen.findByText('whispers are not allowed here');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('');
    expect(lines()[0]).toContain('nope');
    expect(screen.queryByText('note: whispers are recorded in the audit log')).toBeNull();
  });

  it('does not let a confirmed whisper end a second one being composed', async () => {
    await ready();
    let release: (r: Response) => void = () => undefined;
    server.post = () => new Promise<Response>((resolve) => (release = resolve));
    choose('whisper');
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    type('first', 'Whisper to bot');
    send();
    await screen.findByText('Sending');
    // While the first is on its way: a different recipient and new text.
    fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
    fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
    type('second', 'Whisper to <b>mallory</b>');
    await act(async () => {
      release(json({ message: message(nextId++, 'first', { author_id: 2, audience: { kind: 'principals', principal_ids: [2, 3] } }) }, 201));
      await Promise.resolve();
    });
    await screen.findByText('Sent');
    expect(to().value).toBe('whisper');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to <b>mallory</b>').value).toBe('second');
  });

  // Issue #1066: the answer to a send ends only the draft that send took,
  // never a newer one to the same people. No answer widens a draft.
  describe('an answer never widens a newer draft (issue #1066)', () => {
    const toBot = { kind: 'principals', principal_ids: [3] };
    const accepted = (body: string, ids: number[]) => json({ message: message(nextId++, body, { author_id: 2, audience: { kind: 'principals', principal_ids: ids } }) }, 201);
    // held answers each POST only when the test says so, in order.
    function held() {
      const answers: ((response: Response) => void)[] = [];
      server.post = () =>
        new Promise<Response>((resolve) => {
          answers.push(resolve);
        });
      return async (index: number, response: Response) => {
        await waitFor(() => {
          expect(answers.length).toBeGreaterThan(index);
        });
        await act(async () => {
          answers[index]?.(response);
          await Promise.resolve();
        });
      };
    }
    const immediately = () => {
      server.post = (_c, body) => accepted(body, [2, 3]);
    };
    function whisperToBot(text: string) {
      choose('whisper');
      fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
      type(text, 'Whisper to bot');
    }

    it('a second whisper to the same person, typed while the first is on its way, goes to that person', async () => {
      await ready();
      const answer = held();
      whisperToBot('a');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      type('b', 'Whisper to bot');
      await answer(0, accepted('a', [2, 3]));
      await screen.findByText('Sent');
      expect(to().value).toBe('whisper');
      expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('b');
      immediately();
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(2);
      });
      expect(server.posts[1]).toEqual({ channel: 'general', body: 'b', audience: toBot });
    });

    it('the same whisper chosen again while the first is on its way keeps its audience', async () => {
      await ready();
      const answer = held();
      whisperToBot('a');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      choose('channel');
      whisperToBot('b');
      await answer(0, accepted('a', [2, 3]));
      await screen.findByText('Sent');
      expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('b');
      immediately();
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(2);
      });
      expect(server.posts[1]).toEqual({ channel: 'general', body: 'b', audience: toBot });
    });

    it('a refused whisper retried after a second one is typed leaves the second its audience', async () => {
      await ready();
      server.post = () => json({ code: 'forbidden', message: 'not now' }, 403);
      whisperToBot('a');
      send();
      await screen.findByText('Failed');
      type('b', 'Whisper to bot');
      immediately();
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
      await screen.findByText('Sent');
      expect(server.posts[1]).toEqual({ channel: 'general', body: 'a', audience: toBot });
      expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('b');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(3);
      });
      expect(server.posts[2]).toEqual({ channel: 'general', body: 'b', audience: toBot });
    });

    it('an unconfirmed whisper whose Retry is answered after a second one is typed leaves the second its audience', async () => {
      await ready();
      server.post = () => Promise.reject(new TypeError('connection dropped'));
      whisperToBot('a');
      send();
      await screen.findByText(/^Not confirmed/);
      const answer = held();
      fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
      await waitFor(() => {
        expect(server.posts).toHaveLength(2);
      });
      type('b', 'Whisper to bot');
      await answer(0, accepted('a', [2, 3]));
      await screen.findByText('Sent');
      expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('b');
      immediately();
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(3);
      });
      expect(server.posts[2]).toEqual({ channel: 'general', body: 'b', audience: toBot });
    });

    it('a whisper confirmed while a different one is composed leaves that one as it is', async () => {
      await ready();
      const answer = held();
      whisperToBot('a');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      fireEvent.click(screen.getByRole('checkbox', { name: 'bot [agent]' }));
      fireEvent.click(screen.getByRole('checkbox', { name: '<b>mallory</b>' }));
      type('b', 'Whisper to <b>mallory</b>');
      await answer(0, accepted('a', [2, 3]));
      await screen.findByText('Sent');
      expect(to().value).toBe('whisper');
      immediately();
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(2);
      });
      expect(server.posts[1]).toEqual({ channel: 'general', body: 'b', audience: { kind: 'principals', principal_ids: [4] } });
    });

    it('a whisper confirmed after a switch to another channel leaves that channel\'s whisper as it is', async () => {
      await ready();
      const answer = held();
      whisperToBot('a');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      fireEvent.click(screen.getByRole('button', { name: 'ops' }));
      await screen.findByLabelText('Message #ops');
      await letIn();
      choose('whisper');
      fireEvent.click(await screen.findByRole('checkbox', { name: 'bot [agent]' }));
      type('b', 'Whisper to bot');
      await answer(0, accepted('a', [2, 3]));
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      expect(to().value).toBe('whisper');
      expect(screen.getByLabelText<HTMLTextAreaElement>('Whisper to bot').value).toBe('b');
      immediately();
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(2);
      });
      expect(server.posts[1]).toEqual({ channel: 'ops', body: 'b', audience: toBot });
    });

    it('a whisper confirmed with nothing typed since still ends, as before', async () => {
      await ready();
      const answer = held();
      whisperToBot('a');
      send();
      await waitFor(() => {
        expect(server.posts).toHaveLength(1);
      });
      await answer(0, accepted('a', [2, 3]));
      await screen.findByText('Sent');
      expect(to().value).toBe('channel');
    });
  });

  it('does not widen a net post to the channel while the nets are not known', async () => {
    server.nets = netsOf({ id: 5, name: 'alpha' });
    await connect(await openChat());
    await screen.findByRole('option', { name: 'net alpha' });
    choose('net:5');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    server.nets = new Promise(() => undefined);
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await screen.findByLabelText('Message net #5');
    expect(to().value).toBe('net:5');
  });
});

describe('drafts', () => {
  it('survive switching channels', async () => {
    await connect(await openChat());
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'half a thought' } });
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #ops').value).toBe('');
    fireEvent.change(screen.getByLabelText('Message #ops'), { target: { value: 'ops note' } });
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    expect((await screen.findByLabelText<HTMLTextAreaElement>('Message #general')).value).toBe('half a thought');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    expect((await screen.findByLabelText<HTMLTextAreaElement>('Message #ops')).value).toBe('ops note');
  });

  // A reload keeps what the tab holds in sessionStorage (issue #1039).
  const reload = async () => {
    cleanup();
    FakeSocket.all = [];
    await connect(await openChat());
  };

  it('survive a reload, and a reload after sending shows an empty box', async () => {
    await connect(await openChat());
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'half a thought' } });
    await reload();
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('half a thought');
    });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => {
      expect(server.posts).toHaveLength(1);
    });
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    await reload();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(window.sessionStorage.getItem('conch.web.drafts')).toBeNull();
  });

  it('are kept under the channel id, never the name, and hold no credential', async () => {
    await connect(await openChat());
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'secretive draft' } });
    const kept = window.sessionStorage.getItem('conch.web.drafts') ?? '';
    expect(JSON.parse(kept)).toEqual({ principal: 2, drafts: { '7': 'secretive draft' }, targets: {}, edits: {} });
    expect(kept).not.toContain(secret);
    expect(kept).not.toContain('general');
  });

  it('survive a reload while the server cannot be reached, and are there when it is back', async () => {
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: { '7': 'kept offline' }, targets: {}, edits: {} }));
    server.whoami = () => {
      throw new TypeError('Failed to fetch');
    };
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByText('Cannot reach the server. Trying again…');
    expect(JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}')).toMatchObject({ drafts: { '7': 'kept offline' } });
    cleanup();
    server.whoami = () => json(member);
    await connect(await openChat());
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('kept offline');
    });
  });

  it('are pruned of channels the person lost while the page was closed', async () => {
    window.sessionStorage.setItem(
      'conch.web.drafts',
      JSON.stringify({ principal: 2, drafts: { '7': 'mine', '99': 'lost channel' }, targets: { '99': { net: 5, whisper: null } }, edits: { '99': { message: 1, text: 'lost edit' } } }),
    );
    await connect(await openChat());
    await waitFor(() => {
      expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('mine');
    });
    expect(JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}')).toEqual({ principal: 2, drafts: { '7': 'mine' }, targets: {}, edits: {} });
  });

  it('leave nothing readable in storage after sign-out', async () => {
    await connect(await openChat());
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'secretive draft' } });
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }));
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    expect(JSON.stringify(Object.entries(window.sessionStorage))).not.toContain('secretive draft');
  });

  it('are not given to another person signing in on the tab', async () => {
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 9, drafts: { '7': 'someone else’s' }, edits: {} }));
    await connect(await openChat());
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').value).toBe('');
    expect(window.sessionStorage.getItem('conch.web.drafts') ?? '').not.toContain('someone else');
  });

  it('work as before when storage is refused', async () => {
    await connect(await openChat());
    const refuse = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
      throw new Error('blocked');
    });
    try {
      fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'still here' } });
      fireEvent.click(screen.getByRole('button', { name: 'ops' }));
      await screen.findByLabelText('Message #ops');
      fireEvent.click(screen.getByRole('button', { name: 'general' }));
      expect((await screen.findByLabelText<HTMLTextAreaElement>('Message #general')).value).toBe('still here');
    } finally {
      refuse.mockRestore();
    }
  });
});

describe('reconnecting', () => {
  // described is the text of what an element's aria-describedby names.
  const described = (el: HTMLElement) =>
    (el.getAttribute('aria-describedby') ?? '')
      .split(' ')
      .filter((id) => id !== '')
      .map((id) => document.getElementById(id)?.textContent ?? '')
      .join(' ');

  it('says sending is paused, and describes the box and the audience with it, only while reconnecting', async () => {
    const first = await openChat();
    // The first load is not a pause.
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    const to = screen.getByLabelText<HTMLSelectElement>('To:');
    expect(screen.queryByText(pausedText)).toBeNull();
    expect(box.hasAttribute('aria-describedby')).toBe(false);
    await connect(first);
    expect(screen.queryByText(pausedText)).toBeNull();
    expect(box.hasAttribute('aria-describedby')).toBe(false);
    expect(box.parentElement?.classList.contains('paused')).toBe(false);
    fireEvent.change(box, { target: { value: 'kept through the gap' } });

    first.drop(1006);
    await screen.findByText(pausedText);
    expect(described(box)).toContain(pausedText);
    expect(described(to)).toContain(pausedText);
    expect(box.parentElement?.classList.contains('paused')).toBe(true);
    // Writing goes on in the same box, with the draft in it (issue #3811);
    // only sending waits.
    expect(box.disabled).toBe(false);
    expect(box.readOnly).toBe(false);
    expect(to.disabled).toBe(false);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
    expect(box.value).toBe('kept through the gap');

    await waitFor(() => {
      expect(FakeSocket.all).toHaveLength(2);
    }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    await waitFor(() => {
      expect(screen.queryByText(pausedText)).toBeNull();
    });
    expect(box.hasAttribute('aria-describedby')).toBe(false);
    expect(box.parentElement?.classList.contains('paused')).toBe(false);
    expect(box.value).toBe('kept through the gap');
  });
  it('sends nothing for Enter in a break, neither then nor by itself after it, and once when asked again (issue #3811)', async () => {
    const first = await openChat();
    await connect(first);
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    box.focus();
    fireEvent.change(box, { target: { value: 'half a' } });
    first.drop(1006);
    await screen.findByText(pausedText);
    expect(document.activeElement).toBe(box);
    fireEvent.change(box, { target: { value: 'half a line' } });
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(screen.getByRole('alert').textContent).toBe(`${heldText} ${pausedText}`);
    expect(box.value).toBe('half a line');

    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    await waitFor(() => { expect(screen.getByRole('alert').textContent).toBe(heldOverText); });
    expect(server.posts).toHaveLength(0);
    expect(box.value).toBe('half a line');
    expect(document.activeElement).toBe(box);

    fireEvent.keyDown(box, { key: 'Enter' });
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
    expect(box.value).toBe('');
    expect(screen.queryByText(heldOverText)).toBeNull();
  });

  it('says Reconnecting, marks the conversation out of date and pauses sending, then recovers with a fresh ticket and after', async () => {
    server.history.general = [message(1, 'one')];
    const first = await openChat();
    await connect(first);
    first.send(message(2, 'two'));
    await screen.findByText('two');
    first.drop(1006);
    await screen.findByText('This conversation may be out of date');
    expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('Reconnecting');
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    fireEvent.change(box, { target: { value: 'waiting' } });
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(true);
    await waitFor(() => {
      expect(FakeSocket.all).toHaveLength(2);
    }, { timeout: 3000 });
    const second = FakeSocket.all[1] as FakeSocket;
    expect(server.ticketCalls).toBe(2);
    expect(new URL(second.url).searchParams.get('after')).toBe('2');
    second.open();
    await waitFor(() => {
      expect(screen.queryByText('This conversation may be out of date')).toBeNull();
    });
    expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('Connected');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Send' }).disabled).toBe(false);
  });

  it('removes the channel and says so on a 1008 when whoami still works', async () => {
    const socket = await openChat();
    await connect(socket);
    server.channels = channelList.channels.filter((c) => c.name !== 'general');
    socket.drop(1008);
    await screen.findByText('You no longer have access to #general');
    expect(screen.queryByRole('button', { name: 'general' })).toBeNull();
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'ops' }).getAttribute('aria-current')).toBe('true');
    });
    await new Promise((r) => setTimeout(r, 1300));
    expect(FakeSocket.all.filter((s) => new URL(s.url).searchParams.get('channel') === 'general')).toHaveLength(1);
  });

  it('does not remove the channel on a 1008 when it is still listed (a reader too slow), and retries after the backoff', async () => {
    const socket = await openChat();
    await connect(socket);
    socket.drop(1008);
    await waitFor(() => {
      expect(FakeSocket.all).toHaveLength(2);
    }, { timeout: 3000 });
    expect(screen.queryByText('You no longer have access to #general')).toBeNull();
    expect(screen.getByRole('button', { name: 'general' })).toBeDefined();
  });

  it('makes one further attempt, not many, when whoami fails after a 1008', async ({ onTestFinished }) => {
    // The longest wait of the spread ones (issue #3810): 1 s, then 2 s.
    const random = vi.spyOn(Math, 'random').mockReturnValue(1);
    onTestFinished(() => { random.mockRestore(); });
    const socket = await openChat();
    await connect(socket);
    server.whoami = () => json({}, 500);
    const before = server.whoamiCalls;
    socket.drop(1008);
    await new Promise((r) => setTimeout(r, 700));
    expect(FakeSocket.all).toHaveLength(1);
    expect(server.whoamiCalls - before).toBe(1);
    await waitFor(() => {
      expect(FakeSocket.all).toHaveLength(2);
    }, { timeout: 3000 });
    // The next wait is 2 s: nothing more arrives in the next second.
    await new Promise((r) => setTimeout(r, 1000));
    expect(FakeSocket.all).toHaveLength(2);
  });

  it('signs out on a 1008 when whoami is refused too', async () => {
    const socket = await openChat();
    await connect(socket);
    server.whoami = () => json({}, 401);
    socket.drop(1008);
    await screen.findByText('Signed out: the credential is no longer valid');
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
  });
});

describe('a long channel', () => {
  const long = () => Array.from({ length: 500 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
  const olderButton = () => screen.queryByRole('button', { name: 'Load older messages' });

  it('opens with one history request for the newest 100, in order, and the socket resumes from the newest id', async () => {
    server.history.general = long();
    const socket = await openChat();
    await screen.findByText('m500');
    expect(server.historyRequests).toHaveLength(1);
    expect(server.historyRequests[0]?.search).toBe('?order=desc&limit=100&channel_id=7');
    expect(lines().map((l) => l.match(/m\d+/)?.[0])).toEqual(Array.from({ length: 100 }, (_, i) => `m${String(401 + i)}`));
    expect(new URL(socket.url).searchParams.get('after')).toBe('500');
  });

  it('Load older asks below the smallest id held and draws the next 100 above, once each', async () => {
    server.history.general = long();
    await openChat();
    await screen.findByText('m500');
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m301');
    expect(server.historyRequests).toHaveLength(2);
    expect(server.historyRequests[1]?.search).toBe('?order=desc&limit=100&before=401&channel_id=7');
    expect(lines().map((l) => l.match(/m\d+/)?.[0])).toEqual(Array.from({ length: 200 }, (_, i) => `m${String(301 + i)}`));
  });

  it('shows a message that arrives on the socket and again in an older page once', async () => {
    server.history.general = long();
    const socket = await openChat();
    await connect(socket);
    await screen.findByText('m500');
    socket.send(message(400, 'm400'));
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m301');
    expect(lines().filter((l) => l.includes('m400'))).toHaveLength(1);
    expect(lines()).toHaveLength(201);
  });

  it('disables the button while a page is on its way', async () => {
    server.history.general = long();
    await openChat();
    await screen.findByText('m500');
    const real = globalThis.fetch;
    let release: (() => void) | undefined;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const gate = new Promise<void>((resolve) => {
        release = resolve;
      });
      return gate.then(() => real(input, init));
    });
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await waitFor(() => {
      expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Load older messages' }).disabled).toBe(true);
    });
    release?.();
    await screen.findByText('m301');
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Load older messages' }).disabled).toBe(false);
  });

  // The newest page is 100 and the older page is 1 row, shorter than 100,
  // which is all the rule needs: 101 rows, not 150 (issue #1780). Every row is a list item
  // with several buttons, and a role query walks them all, so this test's cost
  // is its row count and its role queries; under a loaded machine that cost,
  // against findBy's 1 s, was what failed. The button is found by its text
  // (it is the only element with it), which walks no accessibility tree.
  it('hides the button at the end of history: a page shorter than 100', async () => {
    server.history.general = Array.from({ length: 101 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    await openChat();
    // Two renders of up to 101 rows from real fetch bodies: a hang detector
    // just under the 5 s test timeout, not a measure of the work.
    await screen.findByText('m101', undefined, { timeout: bootMs });
    const older = screen.getByText('Load older messages');
    expect(older.tagName).toBe('BUTTON');
    fireEvent.click(older);
    await screen.findByText('m1', undefined, { timeout: bootMs });
    expect(lines()).toHaveLength(101);
    expect(screen.queryByText('Load older messages')).toBeNull();
  });

  it('hides the button at once when the newest page is short', async () => {
    server.history.general = [message(1, 'one')];
    await openChat();
    await screen.findByText('one');
    expect(olderButton()).toBeNull();
  });

  it('says so when an older page cannot be read, and tries again on a click', async () => {
    server.history.general = long();
    await openChat();
    await screen.findByText('m500');
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (path.includes('before=')) return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('Cannot load older messages');
    expect(lines()).toHaveLength(100);
    vi.stubGlobal('fetch', real);
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m301');
    expect(screen.queryByText('Cannot load older messages')).toBeNull();
  });

  it('does not draw an older page that fails the schema', async () => {
    server.history.general = long();
    await openChat();
    await screen.findByText('m500');
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (path.includes('before=')) return Promise.resolve(json({ messages: [{ id: 'x' }] }));
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('Cannot load older messages');
    expect(lines()).toHaveLength(100);
  });

  it('signs out on a 401 while loading older messages', async () => {
    server.history.general = long();
    await openChat();
    await screen.findByText('m500');
    const real = globalThis.fetch;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      if (path.includes('before=')) return Promise.resolve(json({}, 401));
      return real(input, init);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await waitFor(() => {
      expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
    });
    expect(screen.queryByRole('log', { name: 'Messages' })).toBeNull();
  });

  const grow = (n: number) => Array.from({ length: n }, (_, i) => message(i + 1, `m${String(i + 1)}`));

  // gateOlder holds back every request with before= until release is called.
  function gateOlder() {
    const real = globalThis.fetch;
    let release = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      return path.includes('before=') ? gate.then(() => real(input, init)) : real(input, init);
    });
    return release;
  }

  it('holds only the newest page when a channel is opened again after it grew', async () => {
    server.history.general = grow(500);
    await openChat();
    await screen.findByText('m500');
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByRole('heading', { name: 'ops' });
    server.history.general = grow(800);
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await screen.findByText('m800');
    expect(lines().map((l) => l.match(/m\d+/)?.[0])).toEqual(Array.from({ length: 100 }, (_, i) => `m${String(701 + i)}`));
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m601');
    expect(server.historyRequests.at(-1)?.search).toBe('?order=desc&limit=100&before=701&channel_id=7');
  });

  it('drops an older page that lands after the channel was left and opened again', async () => {
    server.history.general = grow(500);
    await openChat();
    await screen.findByText('m500');
    const release = gateOlder();
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await screen.findByRole('heading', { name: 'ops' });
    server.history.general = grow(800);
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await screen.findByText('m800');
    release();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(lines()).toHaveLength(100);
    expect(screen.queryByText('m301')).toBeNull();
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Load older messages' }).disabled).toBe(false);
  });

  it('drops an older page that lands after a sign-out and a new sign-in', async () => {
    server.history.general = grow(500);
    await openChat();
    await screen.findByText('m500');
    const release = gateOlder();
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    // Signing out is in Settings (issue #536).
    fireEvent.click(screen.getByRole('button', { name: 'Settings' }));
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    // Sign out asks first (issue #493).
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    fireEvent.change(await screen.findByLabelText('Credential'), { target: { value: secret } });
    fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
    await screen.findByText('m500');
    release();
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(lines()).toHaveLength(100);
    expect(screen.queryByText('m301')).toBeNull();
  });

  // Rendering a whole held history (maxHeld messages) takes about 6 s here
  // and three times that on CI's runners, past its old 15 s (#1940).
  // The exact rule (another page only while it fits within maxHeld) is in
  // state/messages.test.ts. This shows what the reader sees at the cap: the
  // channel starts nearly full, so it takes two pages and not nineteen (#459).
  it('stops offering older pages when another would not fit within maxHeld, and says so', async () => {
    server.history.general = Array.from({ length: maxHeld + 100 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    server.firstPage = maxHeld - 2 * pageSize;
    await openChat();
    await screen.findByText(`m${String(maxHeld + 100)}`);
    // Counted, not read: lines() copies every row to drop its buttons, and a
    // role query walks every message's controls, both slow at maxHeld rows
    // in jsdom.
    const rows = () => screen.getByRole('log', { name: 'Messages' }).querySelectorAll('li[data-message-id]').length;
    for (const held of [maxHeld - pageSize, maxHeld]) {
      const older = screen.queryByText('Load older messages', { selector: 'button' });
      if (older === null) throw new Error('no Load older messages button');
      fireEvent.click(older);
      await waitFor(() => {
        expect(rows()).toBe(held);
      });
    }
    expect(olderButton()).toBeNull();
    expect(screen.getByText('older history is not loaded')).toBeDefined();
    expect(screen.getByText(`m${String(maxHeld + 100)}`)).toBeDefined();
    expect(server.historyRequests).toHaveLength(3);
    // About 3.7 s locally; the default 5 s is too close on a busy runner.
  }, heldHistoryTimeout);
});

describe('the address bar', () => {
  it('never holds a ticket or the token', async () => {
    const socket = await openChat();
    await connect(socket);
    expect(socket.url).toContain(ticketValue);
    expect(window.location.href).not.toContain(ticketValue);
    expect(window.location.href).not.toContain(secret);
    expect(window.location.href).not.toContain('ticket');
    expect(window.location.search).toBe('');
    expect(window.location.hash).toBe('#/c/general');
    expect(document.body.innerHTML).not.toContain(ticketValue);
  });
});

describe('scrolling', () => {
  afterEach(() => { vi.restoreAllMocks(); });

  function geometry(el: HTMLElement, state: { height: number; top: number; client: number }) {
    Object.defineProperty(el, 'scrollHeight', { configurable: true, get: () => state.height });
    Object.defineProperty(el, 'clientHeight', { configurable: true, get: () => state.client });
    Object.defineProperty(el, 'scrollTop', { configurable: true, get: () => state.top, set: (v: number) => (state.top = v) });
  }

  // jsdom has no row layout. Supply offsets within the log, including for
  // rows that mount after a live arrival, and move them as the log scrolls.
  function rowPositions(log: HTMLElement, geo: { top: number }, offsets: ReadonlyMap<number, number>, heights: ReadonlyMap<number, number> = new Map()) {
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const id = Number(this.dataset.messageId);
      const offset = this.parentElement?.parentElement === log ? offsets.get(id) : undefined;
      return offset === undefined ? new DOMRect() : new DOMRect(0, offset - geo.top, 200, heights.get(id) ?? 100);
    });
  }

  it('counts loaded messages below the viewport before any live arrivals', async () => {
    server.history.general = [message(1, 'one'), message(3, 'three'), message(7, 'seven'), message(8, 'eight')];
    await openChat();
    await screen.findByText('eight');
    const log = screen.getByRole('log');
    const geo = { height: 490, top: 50, client: 200 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 80], [3, 180], [7, 280], [8, 380]]));
    const latest = () => screen.queryByRole('button', { name: /^Jump to latest/ });

    fireEvent.scroll(log);
    expect(latest()?.textContent).toBe('Jump to latest (2 newer messages)');
    geo.top = 150;
    fireEvent.scroll(log);
    expect(latest()?.textContent).toBe('Jump to latest (1 newer message)');
    geo.top = 200;
    fireEvent.scroll(log);
    expect(latest()?.textContent).toBe('Jump to latest (1 newer message)');
    geo.top = 290;
    fireEvent.scroll(log);
    expect(latest()).toBeNull();
  });

  it.each(['jump', 'scroll', 'write', 'rows are gone'] as const)('hands off the channel cue focus after %s', async (way) => {
    server.history.general = [message(1, 'one'), message(2, 'two')];
    await connect(await openChat());
    const log = screen.getByRole('log');
    const first = (await within(log).findByText('one')).closest('li');
    const newest = (await within(log).findByText('two')).closest('li');
    if (first === null || newest === null) throw new Error('no message rows');
    const geo = { height: 1000, top: 100, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 100], [2, 900]]));
    fireEvent.scroll(log);
    const name = /^Jump to latest/;
    const jump = screen.getByRole('button', { name });
    const composer = screen.getByLabelText('Message #general');
    act(() => { first.focus(); });
    expect(first.tabIndex).toBe(0);
    const focus = vi.spyOn(newest, 'focus');
    const logFocus = vi.spyOn(log, 'focus');
    jump.focus();
    if (way === 'write') composer.focus();
    expect(document.activeElement).toBe(way === 'write' ? composer : jump);

    await act(async () => {
      if (way === 'rows are gone') {
        first.removeAttribute('data-message-id');
        newest.removeAttribute('data-message-id');
      }
      if (way === 'jump') fireEvent.click(jump);
      else {
        geo.top = 700;
        fireEvent.scroll(log);
      }
      await Promise.resolve();
    });

    expect(screen.queryByRole('button', { name })).toBeNull();
    expect(geo.top).toBe(way === 'jump' ? 1000 : 700);
    if (way === 'write') {
      expect(document.activeElement).toBe(composer);
      expect(focus).not.toHaveBeenCalled();
    } else if (way === 'rows are gone') {
      expect(document.activeElement).toBe(log);
      expect(logFocus).toHaveBeenCalledExactlyOnceWith({ preventScroll: true });
    } else {
      expect(document.activeElement).toBe(newest);
      expect(focus).toHaveBeenCalledExactlyOnceWith({ preventScroll: true });
      expect(newest.tabIndex).toBe(0);
      expect(first.tabIndex).toBe(-1);
    }
  });

  it('keeps the reader in place when older history and its day label are drawn above them', async () => {
    const older = new Date(2026, 11, 31, 23, 59).toISOString();
    const newer = new Date(2027, 0, 1).toISOString();
    server.history.general = Array.from({ length: 150 }, (_, i) => message(i + 1, `m${String(i + 1)}`, { created_at: i < 25 ? older : newer }));
    await openChat();
    await screen.findByText('m150');
    expect(lines()).toHaveLength(100);
    const log = screen.getByRole('log');
    // Model each message and day divider as 10px, plus 500px of padding.
    const geo = { top: 0, client: 300 };
    Object.defineProperty(log, 'scrollHeight', { configurable: true, get: () => 500 + 10 * log.querySelectorAll('li').length });
    Object.defineProperty(log, 'clientHeight', { configurable: true, get: () => geo.client });
    Object.defineProperty(log, 'scrollTop', { configurable: true, get: () => geo.top, set: (v: number) => (geo.top = v) });
    fireEvent.scroll(log);
    await waitFor(() => {
      expect(lines()).toHaveLength(150);
    });
    expect(within(log).getAllByRole('separator').map((row) => row.textContent)).toEqual([dateOf(older), dateOf(newer)]);
    // Fifty messages and one date divider were added above the reader.
    expect(geo.top).toBe(510);
  });

  // Issue #3815: after a break the messages are read again as far up as the
  // reader is, which replaces them. 51 to 250 are held, 10 px each, and 101
  // is the first in view, 5 px below its top.
  it.each([
    { name: 'there are new ones', now: (id: number) => id <= 400, first: 101, offset: 5 },
    { name: 'some above are gone', now: (id: number) => id <= 250 && (id > 99 || id < 80), first: 101, offset: 5 },
    { name: 'the first in view is gone', now: (id: number) => id <= 250 && id !== 101, first: 102, offset: 15 },
    { name: 'all in view are gone', now: (id: number) => id <= 250 && (id < 90 || id > 140), first: 141, offset: 5 },
  ])('puts the reader back to the message they read after a break when $name', async ({ now, first, offset }) => {
    const all = Array.from({ length: 400 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    server.history.general = all.slice(0, 250);
    const socket = await openChat();
    await connect(socket);
    await screen.findByText('m250');
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m51');
    const log = screen.getByRole('log');
    const rows = () => Array.from(log.querySelectorAll<HTMLElement>('ol.messages > li[data-message-id]'));
    const geo = { top: 495, client: 30 };
    Object.defineProperty(log, 'scrollHeight', { configurable: true, get: () => 10 * rows().length });
    Object.defineProperty(log, 'clientHeight', { configurable: true, get: () => geo.client });
    Object.defineProperty(log, 'scrollTop', { configurable: true, get: () => geo.top, set: (v: number) => (geo.top = v) });
    vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const index = this.dataset.messageId === undefined ? -1 : rows().indexOf(this);
      return index < 0 ? new DOMRect() : new DOMRect(0, 10 * index - geo.top, 200, 10);
    });
    fireEvent.scroll(log);

    socket.drop(1006);
    server.history.general = all.filter((_, i) => now(i + 1));
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    await waitFor(() => { expect(screen.queryByText('This conversation may be out of date')).toBeNull(); });

    const held = rows().map((row) => Number(row.dataset.messageId));
    expect(held).toEqual(all.map((_, i) => i + 1).filter((id) => id >= (held[0] ?? 0) && now(id)));
    const row = rows().find((each) => each.dataset.messageId === String(first));
    expect(row?.getBoundingClientRect().top).toBe(offset);
  });

  it('sends after a break as soon as the newest messages are read, while older ones still are', async () => {
    server.history.general = Array.from({ length: 250 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    const socket = await openChat();
    await connect(socket);
    await screen.findByText('m250');
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m51');
    const log = screen.getByRole('log');
    const geo = { height: 2000, top: 1000, client: 30 };
    geometry(log, geo);
    rowPositions(log, geo, new Map(Array.from({ length: 200 }, (_, i) => [i + 51, i * 10])));
    fireEvent.scroll(log);
    const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
    fireEvent.change(box, { target: { value: 'meanwhile' } });

    socket.drop(1006);
    await screen.findByText(pausedText);
    server.post = () => json({ message: message(252, 'meanwhile', { author_id: 2 }) }, 201);
    let release = () => {};
    server.olderHeld = new Promise<void>((resolve) => { release = resolve; });
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    const again = FakeSocket.all[1] as FakeSocket;
    again.open();
    await waitFor(() => { expect(screen.queryByText(pausedText)).toBeNull(); });
    expect(screen.getByText('This conversation may be out of date')).toBeTruthy();
    fireEvent.keyDown(box, { key: 'Enter' });
    expect(box.value).toBe('');
    await waitFor(() => { expect(server.posts).toHaveLength(1); });
    again.send(message(251, 'after it'));
    again.send(message(252, 'meanwhile', { author_id: 2 }));
    await screen.findByText('after it');

    server.history.general.push(message(251, 'after it'), message(252, 'meanwhile', { author_id: 2 }));
    await act(async () => { release(); await Promise.resolve(); });
    await waitFor(() => { expect(screen.queryByText('This conversation may be out of date')).toBeNull(); });
    expect(server.posts).toHaveLength(1);
    const bodies = Array.from(log.querySelectorAll('ol.messages > li .body')).map((each) => each.textContent);
    expect(bodies.slice(-3)).toEqual(['m250', 'after it', 'meanwhile']);
    expect(screen.queryByText('Sending')).toBeNull();
  });

  it('stays at the newest message when older history finishes after jumping', async () => {
    server.history.general = Array.from({ length: 101 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    let release = () => {};
    server.olderHeld = new Promise<void>((resolve) => { release = resolve; });
    await openChat();
    await screen.findByText('m101');
    const log = screen.getByRole('log');
    const geo = { height: 1020, top: 200, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map(Array.from({ length: 101 }, (_, i) => [i + 1, (i + 1) * 10])));
    fireEvent.scroll(log);
    const older = screen.getByRole<HTMLButtonElement>('button', { name: 'Load older messages' });
    fireEvent.click(older);
    expect(older.disabled).toBe(true);
    fireEvent.click(screen.getByRole('button', { name: /^Jump to latest/ }));
    expect(geo.top).toBe(1020);

    geo.height = 1030;
    release();
    await screen.findByText('m1');
    expect(geo.top).toBe(1030);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  it('stays at the newest message when an older request fails after jumping', async () => {
    server.history.general = Array.from({ length: 101 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    const fetchHistory = globalThis.fetch;
    let finish = () => {};
    const failed = new Promise<Response>((resolve) => { finish = () => { resolve(json({}, 500)); }; });
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
      return url.includes('before=') ? failed : fetchHistory(input, init);
    });

    await openChat();
    await screen.findByText('m101');
    const log = screen.getByRole('log');
    const geo = { height: 1020, top: 200, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[101, 1000]]));
    fireEvent.scroll(log);
    fireEvent.click(screen.getByText('Load older messages'));
    fireEvent.click(screen.getByRole('button', { name: /^Jump to latest/ }));
    // Only the alert above the list adds height.
    geo.top = geo.height - geo.client;
    geo.height += 30;
    finish();
    await screen.findByText('Cannot load older messages');
    expect(geo.top).toBe(geo.height);
  });

  it('offers Jump to latest instead of moving a reader who has scrolled up', async () => {
    server.history.general = [message(1, 'one')];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 100, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 350], [2, 900]]), new Map([[1, 40]]));
    fireEvent.scroll(log);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
    socket.send(message(2, 'two'));
    const jump = await screen.findByRole('button', { name: 'Jump to latest (1 newer message)' });
    expect(geo.top).toBe(100);
    fireEvent.click(jump);
    expect(geo.top).toBe(1000);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  it('keeps the cue while a long live message is only partly visible', async () => {
    server.history.general = [message(1, 'one')];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 300, top: 0, client: 200 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 80], [2, 300]]), new Map([[2, 600]]));
    fireEvent.scroll(log);
    geo.height = 910;
    socket.send(message(2, 'A long live message'));
    const name = 'Jump to latest (1 newer message)';
    await screen.findByRole('button', { name });

    geo.top = 260;
    fireEvent.scroll(log);
    expect(screen.getByRole('button', { name })).toBeDefined();
    geo.top = 710;
    fireEvent.scroll(log);
    expect(screen.queryByRole('button', { name })).toBeNull();
  });

  it('follows a message sent by a reader who was scrolled up', async () => {
    server.history.general = [message(1, 'earlier message')];
    const socket = await openChat();
    await connect(socket);
    await screen.findByText('earlier message');
    const log = screen.getByRole('log');
    const geo = { height: 2000, top: 300, client: 300 };
    geometry(log, geo);
    fireEvent.scroll(log);

    const composer = screen.getByLabelText('Message #general');
    fireEvent.change(composer, { target: { value: 'sent from above' } });
    fireEvent.keyDown(composer, { key: 'Enter' });
    await within(log).findByText('sent from above');
    expect(geo.top).toBe(geo.height);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  it('follows new messages for a reader at the bottom', async () => {
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    fireEvent.scroll(log);
    geo.height = 1020;
    socket.send(message(1, 'one'));
    await screen.findByText('one');
    expect(geo.top).toBe(1020);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  // A stand-in ResizeObserver (jsdom has none) that keeps what it watches and
  // its callback, so a test can say when the log's size has changed.
  class FakeObserver {
    static all: FakeObserver[] = [];
    watched: Element[] = [];
    disconnected = false;
    constructor(readonly callback: ResizeObserverCallback) {
      FakeObserver.all.push(this);
    }
    observe(el: Element) {
      this.watched.push(el);
    }
    unobserve() {}
    disconnect() {
      this.disconnected = true;
    }
  }
  const watching = (log: HTMLElement) => FakeObserver.all.filter((o) => !o.disconnected && o.watched.includes(log));
  function resized(log: HTMLElement) {
    const observers = watching(log);
    expect(observers).toHaveLength(1);
    act(() => {
      for (const o of observers) o.callback([], o);
    });
  }
  function stubObserver() {
    FakeObserver.all = [];
    vi.stubGlobal('ResizeObserver', FakeObserver);
  }

  it('keeps a reader at the newest message there when the log gets shorter or taller', async () => {
    stubObserver();
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    fireEvent.scroll(log);
    // Something below the log (the whisper picker) takes 100px of it.
    geo.client = 200;
    resized(log);
    expect(geo.top).toBe(1000);
    // And gives it back.
    fireEvent.scroll(log);
    geo.client = 300;
    resized(log);
    expect(geo.top).toBe(1000);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  // Opens the thread of message 1 in the feed, in the row it belongs to.
  // jsdom gives it no height, so the test says how tall it is.
  async function openThread(height: number) {
    fireEvent.click(screen.getByRole('button', { name: '1 reply' }));
    const thread = await screen.findByRole('region', { name: /^Thread around / });
    expect(screen.getByRole('log').contains(thread)).toBe(true);
    Object.defineProperty(thread, 'offsetHeight', { configurable: true, get: () => height });
  }

  // A row grows while the log's own box stays the same (a thread opening
  // under its message): the reader is not moved past the start of what grew,
  // and the cue says the newest is below.
  it('leaves a reader in place when a row grows, and offers Jump to latest', async () => {
    stubObserver();
    server.history.general = [message(1, 'one'), message(2, 'a reply', { thread_root_id: 1 })];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const rows = log.querySelector('ol.messages');
    if (!(rows instanceof HTMLElement)) throw new Error('no message list');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    const heights = new Map([[1, 100]]);
    const offsets = new Map([[1, 800], [2, 900]]);
    rowPositions(log, geo, offsets, heights);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
    await openThread(400);
    geo.height = 1400;
    heights.set(1, 500);
    offsets.set(2, 1300);
    act(() => {
      for (const o of FakeObserver.all.filter((x) => !x.disconnected && x.watched.includes(rows))) o.callback([], o);
    });
    expect(geo.top).toBe(700);
    expect(screen.getByRole('button', { name: 'Jump to latest (1 newer message)' })).toBeDefined();
  });

  // Anything else that makes a row taller (a picture that has loaded, a
  // reaction, a longer edit) keeps a reader who was at the end there, however
  // tall it is (issue #3809). One who reads further up keeps their place.
  it.each([
    { reader: 'at the end', from: 700, grown: 1040, to: 1040 },
    { reader: 'at the end, by a line', from: 700, grown: 1015, to: 1015 },
    { reader: 'at the end, by more than the view', from: 700, grown: 1900, to: 1900 },
    { reader: 'a few pixels above the end', from: 685, grown: 1200, to: 1200 },
    { reader: 'further up', from: 600, grown: 1200, to: 600 },
  ])('follows a row that grows for a reader $reader only', async ({ from, grown, to }) => {
    stubObserver();
    server.history.general = [message(1, 'one')];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    const heights = new Map([[1, 500]]);
    rowPositions(log, geo, new Map([[1, 500]]), heights);
    resized(log);
    geo.top = from;
    fireEvent.scroll(log);
    geo.height = grown;
    heights.set(1, grown - 500);
    resized(log);
    expect(geo.top).toBe(to);
    if (to === from) expect(screen.getByRole('button', { name: /^Jump to latest/ })).toBeDefined();
    else expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  // A log of one message whose rows have a height, for what happens before the
  // observer has run.
  async function oneMessage() {
    stubObserver();
    server.history.general = [message(1, 'one')];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const rows = log.querySelector('ol.messages');
    if (rows === null) throw new Error('no message list');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    Object.defineProperty(rows, 'offsetHeight', { configurable: true, get: () => geo.height });
    const heights = new Map([[1, 500]]);
    rowPositions(log, geo, new Map([[1, 500]]), heights);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);
    const tall = (height: number) => {
      geo.height = height;
      heights.set(1, height - 500);
    };
    return { log, rows, geo, tall };
  }
  const latest = () => screen.queryByRole('button', { name: /^Jump to latest/ });

  // The browser says that the log has scrolled before the observer runs, for
  // the scroll to the last end, when the rows have grown again since.
  it('still follows when a scroll event comes after a row has grown and before the observer', async () => {
    const { log, geo, tall } = await oneMessage();
    tall(1260);
    fireEvent.scroll(log);
    resized(log);
    expect(geo.top).toBe(1260);
    expect(latest()).toBeNull();
    // The reader's own scroll counts, and nothing that grows then pulls them
    // back.
    geo.top = 800;
    fireEvent.scroll(log);
    expect(latest()).not.toBeNull();
    tall(1500);
    resized(log);
    expect(geo.top).toBe(800);
  });

  // A row that is shorter for a moment lets the browser move the scroll up to
  // the end there is then. Anything further up is the reader's own: a screen
  // reader's focus, a word found in the page, the scrollbar.
  it.each([
    { who: 'the browser', shrunk: 860, top: 560, to: 1260 },
    { who: 'the reader, with nothing shorter', shrunk: null, top: 560, to: 560 },
    { who: 'the reader, further than the rows got shorter', shrunk: 860, top: 500, to: 500 },
    { who: 'the reader, whose scroll event is yet to come', shrunk: null, top: 560, to: 560, silent: true },
  ])('tells a scroll before the observer has run apart: $who', async ({ shrunk, top, to, silent }) => {
    const { log, rows, geo, tall } = await oneMessage();
    if (shrunk !== null) {
      tall(shrunk);
      await act(async () => {
        rows.append(document.createComment('a change'));
        await Promise.resolve();
      });
    }
    tall(1260);
    geo.top = top;
    if (silent !== true) fireEvent.scroll(log);
    resized(log);
    expect(geo.top).toBe(to);
    expect(latest() === null).toBe(to === 1260);
  });

  // Firefox tells of the wheel a frame or two before the log moves, and never
  // says when that scroll has ended. A row that grows in between must not take
  // the scroll away (issue #3863). A nudge that stays near the end, or a turn
  // that has not moved the log some frames later (over the picture viewer, or
  // an open menu), keeps the reader at the end.
  it.each([
    { what: 'the wheel turned up', turns: [-120], to: 700 },
    { what: 'the wheel turned up, two frames later', turns: [-120], wait: 2, to: 700 },
    { what: 'small turns that add up', turns: [-10, -10, -10], to: 700 },
    { what: 'the first step of a smooth scroll', turns: [-120], top: 695, to: 695 },
    { what: 'a nudge not yet drawn', turns: [-3], to: 1260 },
    { what: 'a nudge', turns: [-3], top: 697, to: 1260 },
    { what: 'a turn that moves nothing', turns: [-120], wait: 20, to: 1260 },
    { what: 'turns that move nothing', turns: [-120, -120, -120], wait: 20, to: 1260 },
    { what: 'the wheel turned up and down again', turns: [-120, 120], to: 1260 },
    { what: 'the wheel turned down', turns: [120], to: 1260 },
    { what: 'a zoom', turns: [-120], keys: { ctrlKey: true }, to: 1260 },
  ])('after $what, a row that grows leaves the log at $to', async ({ turns, top, wait, keys, to }) => {
    const { log, rows, geo, tall } = await oneMessage();
    for (const deltaY of turns) fireEvent.wheel(rows, { deltaY, ...keys });
    if (top !== undefined) {
      geo.top = top;
      fireEvent.scroll(log);
    }
    await frames(wait ?? 0);
    tall(1260);
    resized(log);
    expect(geo.top).toBe(to);
    expect(latest() === null).toBe(to === 1260);
  });
  const frames = async (count: number) => {
    for (let n = 0; n < count; n++) await new Promise((done) => { requestAnimationFrame(done); });
  };

  // A row that gets shorter for a moment moves the log up too, by more than
  // the wheel would. That is not the turn arriving.
  it('does not take the browser moving the log for the turn of the wheel', async () => {
    const { log, rows, geo, tall } = await oneMessage();
    fireEvent.wheel(rows, { deltaY: -120 });
    tall(700);
    await act(async () => {
      rows.append(document.createComment('a change'));
      await Promise.resolve();
    });
    geo.top = 400;
    fireEvent.scroll(log);
    await frames(2);
    tall(1260);
    resized(log);
    expect(geo.top).toBe(400);
    expect(latest()).not.toBeNull();
  });

  // The row can grow, or a message come, while the page still waits for the
  // log to move. It makes up for it once the turn has come to nothing.
  it.each([
    { what: 'nothing moved', to: 1260 },
    { what: 'the reader moved', top: 580, to: 580 },
  ])('goes to the end after all when a row grew right after the wheel and $what', async ({ top, to }) => {
    const { log, rows, geo, tall } = await oneMessage();
    fireEvent.wheel(rows, { deltaY: -120 });
    tall(1260);
    resized(log);
    expect(geo.top).toBe(700);
    if (top !== undefined) {
      geo.top = top;
      fireEvent.scroll(log);
    }
    await frames(20);
    expect(geo.top).toBe(to);
    fireEvent.scroll(log);
    if (to === 1260) expect(latest()).toBeNull();
    else expect(latest()).not.toBeNull();
  });

  // A taller log (a draft cleared, a larger window) has its end further up, and
  // the browser moves it there. Once it is at its end no scroll event comes.
  it.each([
    { what: 'the log gets taller', grown: 1000, client: 400 },
    { what: 'a row grows and the log gets as much taller', grown: 1260, client: 560 },
  ])('still follows when $what right after a turn that moves nothing', async ({ grown, client }) => {
    const { log, rows, geo, tall } = await oneMessage();
    // As in a browser, no further than the end.
    const end = () => geo.height - geo.client;
    Object.defineProperty(log, 'scrollTop', { configurable: true, get: () => geo.top, set: (to: number) => { geo.top = Math.min(to, end()); } });
    fireEvent.wheel(rows, { deltaY: -120 });
    tall(grown);
    resized(log);
    geo.client = client;
    if (geo.top > end()) {
      geo.top = end();
      fireEvent.scroll(log);
    }
    resized(log);
    await frames(20);
    tall(1500);
    resized(log);
    expect(geo.top).toBe(end());
    expect(latest()).toBeNull();
  });

  // The page's own way to the end counts more than a turn just before it.
  it.each(['sending', 'Jump to latest'])('follows again after %s, right after the wheel', async (way) => {
    const { log, rows, geo, tall } = await oneMessage();
    if (way === 'Jump to latest') {
      geo.top = 300;
      fireEvent.scroll(log);
    }
    fireEvent.wheel(rows, { deltaY: -120 });
    if (way === 'sending') {
      const box = screen.getByRole('textbox', { name: /^Message / });
      fireEvent.change(box, { target: { value: 'mine' } });
      fireEvent.keyDown(box, { key: 'Enter' });
    } else fireEvent.click(screen.getByRole('button', { name: /^Jump to latest/ }));
    // As the browser does: no further than the end, and it says so.
    geo.top = Math.min(geo.top, geo.height - geo.client);
    fireEvent.scroll(log);
    tall(1260);
    resized(log);
    expect(geo.top).toBe(1260);
    expect(latest()).toBeNull();
  });

  // Nobody is moved while they write in the log. A box out of view, or one
  // without the focus, holds nothing.
  it.each([
    { box: 'a reply box with the focus', focused: true, at: 100, to: 700 },
    { box: 'a reply box with the focus out of view', focused: true, at: -200, to: 1260 },
    { box: 'a reply box without the focus', focused: false, at: 100, to: 1260 },
  ])('keeps the page still for $box, as a row grows', async ({ focused, at, to }) => {
    const { log, rows, geo, tall } = await oneMessage();
    const thread = document.createElement('div');
    thread.className = 'thread-view';
    const box = document.createElement('textarea');
    thread.append(box);
    rows.append(thread);
    box.getBoundingClientRect = () => new DOMRect(0, at, 200, 60);
    log.getBoundingClientRect = () => new DOMRect(0, 0, 200, geo.client);
    if (focused) box.focus();
    tall(1260);
    resized(log);
    expect(geo.top).toBe(to);
    thread.remove();
  });

  // What the reader opens in a message is read from its start (a blocked
  // message's Show): the page stays if the end would put the start above it.
  // A click alone does not hold the page when only another message grows.
  it.each([
    { what: 'only the clicked message grows', click: true, first: 260, second: 0, to: 700 },
    { what: 'only another message grows', click: true, first: 0, second: 260, to: 1260 },
    { what: 'both messages grow', click: true, first: 260, second: 260, to: 700 },
    { what: 'the clicked message grows but its start still fits', click: true, first: 60, second: 0, to: 1060 },
    { what: 'a message grows without a click', click: false, first: 260, second: 0, to: 1260 },
  ])('reads from its start what a click opens: $what', async ({ click, first, second, to }) => {
    stubObserver();
    server.history.general = [message(1, 'one'), message(2, 'two')];
    await openChat();
    const body = await screen.findByText('one');
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    const offsets = new Map([[1, 800], [2, 900]]);
    const heights = new Map([[1, 100], [2, 100]]);
    rowPositions(log, geo, offsets, heights);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);
    if (click) fireEvent.click(body);
    heights.set(1, 100 + first);
    heights.set(2, 100 + second);
    offsets.set(2, 900 + first);
    geo.height += first + second;
    resized(log);
    expect(geo.top).toBe(to);
  });

  it('keeps the same rows in view when content above a reader at the end grows', async () => {
    stubObserver();
    server.history.general = [message(1, 'one'), message(2, 'two')];
    await openChat();
    await screen.findByText('two');
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    const positions = new Map([[1, 550], [2, 780]]);
    rowPositions(log, geo, positions);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    geo.height = 1100;
    positions.set(2, 880);
    resized(log);
    expect(geo.top).toBe(800);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  // A thread opening at the bottom makes the log overflow, and a classic
  // scrollbar then takes some of its width: that is not the log resized, so
  // the reader is not moved to the end past the thread's start.
  it('does not follow to the end when only a scrollbar narrows the log', async () => {
    stubObserver();
    server.history.general = [message(1, 'one'), message(2, 'a reply', { thread_root_id: 1 })];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 300, top: 0, client: 300 };
    geometry(log, geo);
    const size = { box: 400, content: 400 };
    Object.defineProperty(log, 'offsetWidth', { configurable: true, get: () => size.box });
    Object.defineProperty(log, 'clientWidth', { configurable: true, get: () => size.content });
    resized(log);
    geo.top = 0;
    fireEvent.scroll(log);
    await openThread(600);
    geo.height = 900;
    size.content = 385;
    resized(log);
    expect(geo.top).toBe(0);
    // A real change of width still keeps a reader at the end there.
    geo.top = 600;
    fireEvent.scroll(log);
    size.box = 300;
    size.content = 285;
    geo.height = 1000;
    resized(log);
    expect(geo.top).toBe(1000);
  });

  // A tall send still pending after the newest message: jumping to the end of
  // the log would leave that message above the view. Its end goes on the
  // bottom edge instead, and stays there when the cue goes and the log grows.
  it('brings the newest message into view when something tall follows it, and keeps it there', async () => {
    stubObserver();
    server.history.general = [message(1, 'one'), message(2, 'two')];
    await openChat();
    await screen.findByText('two');
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 0, client: 200 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 100], [2, 300]]), new Map([[2, 40]]));
    resized(log);
    geo.top = 0;
    fireEvent.scroll(log);
    fireEvent.click(screen.getByRole('button', { name: 'Jump to latest (1 newer message)' }));
    // The end of message 2 (at 340) sits on the bottom edge of the view.
    expect(geo.top).toBe(140);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
    // The cue's row is given back to the log.
    geo.client = 250;
    resized(log);
    expect(geo.top).toBe(140);
    fireEvent.scroll(log);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
  });

  // What Chrome does (issue #585 against #589): the voice strip gets shorter,
  // the log taller, and the browser clamps the scroll; when the log gets
  // shorter again (the whisper picker), scroll anchoring puts the clamped
  // position back, 43px above the bottom, and says so with a scroll event
  // before the observer runs. That scroll is not the reader leaving the end.
  it('keeps a reader at the newest message there when the browser scrolls as the log changes height', async () => {
    stubObserver();
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1014, top: 586, client: 428 };
    geometry(log, geo);
    resized(log);
    fireEvent.scroll(log);
    // Taller: clamped to the new end, before the observer has run.
    geo.client = 503;
    geo.top = 511;
    fireEvent.scroll(log);
    resized(log);
    geo.top = 511;
    // Shorter: the browser's anchoring moves the scroll back to 586.
    geo.client = 385;
    geo.top = 586;
    fireEvent.scroll(log);
    resized(log);
    expect(geo.top).toBe(1014);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
    // The reader's own scrolls still count once the observer has the height.
    geo.top = 300;
    fireEvent.scroll(log);
    geo.client = 503;
    resized(log);
    expect(geo.top).toBe(300);
  });

  it('remembers a browser clamp when the log shrinks before the resize observer runs', async () => {
    stubObserver();
    const socket = await openChat();
    await connect(socket);
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    geo.client = 480;
    geo.top = 520;
    fireEvent.scroll(log);
    geo.client -= 45;
    resized(log);
    expect(geo.top).toBe(1000);

    geo.top = geo.height - geo.client;
    geo.height += 100;
    socket.send(message(1, 'after resizing'));
    await screen.findByText('after resizing');
    expect(geo.top).toBe(1100);
  });

  it('still follows after two resizes clamp the scroll before the observer runs', async () => {
    stubObserver();
    await openChat();
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    geo.client = 310;
    geo.top = 690;
    geo.client = 247;
    fireEvent.scroll(log);
    resized(log);
    await act(async () => {
      await new Promise<void>((resolve) => {
        requestAnimationFrame(() => { resolve(); });
      });
    });
    expect(geo.top).toBe(1000);
  });

  // The rows wrap anew as the log gets another width, and the reader starts
  // to scroll in that very moment: the frame the observer waits tells.
  it('keeps a scroll that starts as a resize wraps the rows', async () => {
    stubObserver();
    server.history.general = [message(1, 'one')];
    await openChat();
    await screen.findByText('one');
    const log = screen.getByRole('log');
    const rows = log.querySelector('ol.messages');
    if (rows === null) throw new Error('no message list');
    const geo = { height: 1000, top: 700, client: 300, width: 320 };
    geometry(log, geo);
    Object.defineProperty(log, 'offsetWidth', { configurable: true, get: () => geo.width });
    Object.defineProperty(rows, 'offsetHeight', { configurable: true, get: () => geo.height });
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    geo.width = 300;
    geo.height = 1100;
    geo.top = 690;
    fireEvent.scroll(log);
    geo.top = 685;
    resized(log);
    geo.top = 600;
    fireEvent.scroll(log);
    await act(async () => {
      await new Promise<void>((resolve) => {
        requestAnimationFrame(() => { resolve(); });
      });
    });
    expect(geo.top).toBe(600);
  });

  it.each([true, false])('keeps a scroll up during a resize (scroll event first: %s)', async (eventFirst) => {
    stubObserver();
    server.history.general = [message(1, 'one')];
    await openChat();
    await screen.findByText('one');
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 900]]), new Map([[1, 40]]));
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    geo.client = 250;
    geo.top = 400;
    if (eventFirst) fireEvent.scroll(log);
    resized(log);
    if (!eventFirst) fireEvent.scroll(log);
    expect(geo.top).toBe(400);
    expect(screen.getByRole('button', { name: 'Jump to latest (1 newer message)' })).toBeDefined();
  });

  it('leaves a reader who has scrolled up where they are when the log changes height', async () => {
    stubObserver();
    server.history.general = [message(1, 'one')];
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 100, client: 300 };
    geometry(log, geo);
    rowPositions(log, geo, new Map([[1, 350], [2, 900]]), new Map([[1, 40]]));
    fireEvent.scroll(log);
    geo.client = 200;
    resized(log);
    expect(geo.top).toBe(100);
    expect(screen.getByRole('button', { name: 'Jump to latest (1 newer message)' })).toBeDefined();
    geo.client = 300;
    resized(log);
    expect(geo.top).toBe(100);
    expect(screen.queryByRole('button', { name: /^Jump to latest/ })).toBeNull();
    // Jump to latest still comes and works as before.
    socket.send(message(2, 'two'));
    const jump = await screen.findByRole('button', { name: 'Jump to latest (1 newer message)' });
    expect(geo.top).toBe(100);
    fireEvent.click(jump);
    expect(geo.top).toBe(1000);
  });

  it('re-pins a reader at the end on width-only changes and leaves a scrolled-up reader in place', async () => {
    stubObserver();
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300, width: 320 };
    geometry(log, geo);
    Object.defineProperty(log, 'offsetWidth', { configurable: true, get: () => geo.width });
    resized(log);
    geo.top = 700;
    fireEvent.scroll(log);

    // The log narrows at the same height. Chrome's scroll anchoring sends a
    // scroll event after the messages re-wrap and before the observer runs.
    geo.width = 305;
    geo.height = 1180;
    geo.top = 720;
    fireEvent.scroll(log);
    resized(log);
    expect(geo.top).toBe(1180);

    // Widening also re-pins. The mock records the scrollTop assignment before
    // the browser's normal clamping.
    geo.width = 320;
    geo.height = 1000;
    geo.top = 700;
    fireEvent.scroll(log);
    resized(log);
    expect(geo.top).toBe(1000);

    geo.top = 200;
    fireEvent.scroll(log);
    geo.width = 305;
    geo.height = 1180;
    resized(log);
    expect(geo.top).toBe(200);
  });

  it('stops watching the log when the conversation goes', async () => {
    stubObserver();
    await openChat();
    const log = screen.getByRole('log');
    expect(watching(log)).toHaveLength(1);
    cleanup();
    expect(FakeObserver.all.every((o) => o.disconnected)).toBe(true);
  });

  it('works without a ResizeObserver, as in jsdom', async () => {
    expect(typeof globalThis.ResizeObserver).toBe('undefined');
    const errors = vi.spyOn(console, 'error');
    const socket = await openChat();
    await connect(socket);
    const log = screen.getByRole('log');
    const geo = { height: 1000, top: 700, client: 300 };
    geometry(log, geo);
    fireEvent.scroll(log);
    geo.client = 200;
    geo.height = 1020;
    socket.send(message(1, 'one'));
    await screen.findByText('one');
    expect(geo.top).toBe(1020);
    expect(errors).not.toHaveBeenCalled();
    errors.mockRestore();
  });

  it('has a Load older messages button for keyboard readers', async () => {
    server.history.general = Array.from({ length: 101 }, (_, i) => message(i + 1, `m${String(i + 1)}`));
    await openChat();
    await screen.findByText('m101');
    expect(screen.queryByText('m1')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Load older messages' }));
    await screen.findByText('m1');
    expect(screen.queryByRole('button', { name: 'Load older messages' })).toBeNull();
  });
});


it('re-reads an older removal on reconnect instead of keeping text below the socket cursor', async () => {
  server.history.general = [message(1, 'secret before disconnect'), message(2, 'newest')];
  const first = await openChat();
  await connect(first);
  await screen.findByText('secret before disconnect');
  first.drop(1006);
  server.history.general = [{ ...message(1, 'This message was removed by a moderator.'), removed: true }, message(2, 'newest')];
  await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
  const second = FakeSocket.all[1] as FakeSocket;
  expect(new URL(second.url).searchParams.get('after')).toBe('2');
  second.open();
  await screen.findByText('This message was removed by a moderator.');
  expect(screen.queryByText('secret before disconnect')).toBeNull();
});

describe('the reconnect refresh', () => {
  const removedText = 'This message was removed by a moderator.';
  const stale = 'This conversation may be out of date';

  it('keeps the channel stale while the refresh fails, retries it, and lets the tombstone win once it works', async () => {
    server.history.general = [message(1, 'secret before disconnect'), message(2, 'newest')];
    const first = await openChat();
    await connect(first);
    await screen.findByText('secret before disconnect');
    const real = globalThis.fetch;
    let fail = true;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (fail && path.includes('/v2/channels/general/messages')) return Promise.resolve(json({}, 500));
      return real(input, init);
    });
    first.drop(1006);
    server.history.general = [{ ...message(1, removedText), removed: true }, message(2, 'newest')];
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    // The refresh failed: the window is not shown as current, and sending stays paused.
    await screen.findByText(pausedText);
    expect(screen.getByText(stale)).toBeTruthy();
    fail = false;
    await screen.findByText(removedText, undefined, { timeout: 5000 });
    expect(screen.queryByText('secret before disconnect')).toBeNull();
    expect(screen.queryByText(stale)).toBeNull();
    expect(screen.queryByText(pausedText)).toBeNull();
  }, heldHistoryTimeout);

  it('keeps a frame the socket delivered while the refresh was in flight', async () => {
    server.history.general = [message(1, 'one'), message(2, 'two')];
    const first = await openChat();
    await connect(first);
    await screen.findByText('two');
    const real = globalThis.fetch;
    let release: (() => void) | null = null;
    const gate = new Promise<void>((resolve) => { release = resolve; });
    let held = false;
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (!held && path.includes('/v2/channels/general/messages')) {
        held = true;
        // The snapshot is taken now: ids 1 and 2 only.
        const snapshot = real(input, init);
        return gate.then(() => snapshot);
      }
      return real(input, init);
    });
    first.drop(1006);
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    const second = FakeSocket.all[1] as FakeSocket;
    second.open();
    await waitFor(() => { expect(held).toBe(true); });
    server.history.general = [message(1, 'one'), message(2, 'two')];
    second.send(message(3, 'three, from the socket'));
    await screen.findByText('three, from the socket');
    (release as (() => void) | null)?.();
    await waitFor(() => { expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false); });
    expect(screen.getByText('three, from the socket')).toBeTruthy();
    expect(screen.getByText('two')).toBeTruthy();
  });

  it('accepts a refresh only from the connection that asked: an earlier reconnect answering late does not make the channel current', async () => {
    server.history.general = [message(1, 'secret before disconnect'), message(2, 'newest')];
    const first = await openChat();
    await connect(first);
    await screen.findByText('secret before disconnect');
    const real = globalThis.fetch;
    const asked: { release: () => void }[] = [];
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (init?.method !== 'POST' && path.includes('/v2/channels/general/messages')) {
        const snapshot = real(input, init);
        return new Promise<Response>((resolve) => { asked.push({ release: () => { resolve(snapshot.then((r) => r)); } }); });
      }
      return real(input, init);
    });
    first.drop(1006);
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    (FakeSocket.all[1] as FakeSocket).open();
    await waitFor(() => { expect(asked).toHaveLength(1); });
    (FakeSocket.all[1] as FakeSocket).drop(1006);
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(3); }, { timeout: 3000 });
    (FakeSocket.all[2] as FakeSocket).open();
    await waitFor(() => { expect(asked).toHaveLength(2); });
    server.history.general = [{ ...message(1, removedText), removed: true }, message(2, 'newest')];
    // The first reconnect answers late, with what it read before the removal.
    await act(async () => { asked[0]?.release(); await Promise.resolve(); await new Promise((r) => setTimeout(r, 50)); });
    expect(screen.getByText(stale)).toBeTruthy();
    expect(screen.getByText(pausedText)).toBeTruthy();
    await act(async () => { asked[1]?.release(); await new Promise((r) => setTimeout(r, 50)); });
    await waitFor(() => { expect(screen.queryByText(pausedText)).toBeNull(); });
    expect(screen.queryByText(stale)).toBeNull();
  }, heldHistoryTimeout);

  it('tries the refresh again under the new name when it was answered not-found because the channel was renamed', async () => {
    server.history.general = [message(1, 'secret before disconnect'), message(2, 'newest')];
    const first = await openChat();
    await connect(first);
    await screen.findByText('secret before disconnect');
    first.drop(1006);
    await waitFor(() => { expect(FakeSocket.all).toHaveLength(2); }, { timeout: 3000 });
    const real = globalThis.fetch;
    // The rename happens before the refresh is answered: the old name is gone.
    server.channels = [
      { id: 7, name: 'renamed', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ];
    server.history.renamed = [{ ...message(1, removedText), removed: true }, message(2, 'newest')];
    vi.stubGlobal('fetch', (input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      if (path.includes('/channels/general/')) return Promise.resolve(json({ code: 'channel_not_found', message: 'channel not found' }, 404));
      return real(input, init);
    });
    (FakeSocket.all[1] as FakeSocket).open();
    await screen.findByText(removedText, undefined, { timeout: 8000 });
    expect(screen.queryByText('secret before disconnect')).toBeNull();
    expect(FakeSocket.all).toHaveLength(2);
    expect(screen.queryByText(stale)).toBeNull();
  }, heldHistoryTimeout);
});

describe('message permalinks', () => {
  afterEach(() => { vi.restoreAllMocks(); });
  it('copies a link using the platform origin and copies the raw body', async () => {
    const copy = vi.spyOn(platform.services, 'copyText').mockResolvedValue();
    server.history.general = [message(1, '**raw** body')];
    await openChat();
    fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy link' }));
    await screen.findByText('Link copied.');
    expect(copy).toHaveBeenLastCalledWith(`${window.location.origin}/app/#/c/general/m/1`);
    fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy text' }));
    await screen.findByText('Text copied.');
    expect(copy).toHaveBeenLastCalledWith('**raw** body');
  });

  it('uses the selected server origin for a desktop clipboard link', async () => {
    vi.spyOn(platform.services, 'origin').mockReturnValue('https://chat.example');
    const copy = vi.spyOn(platform.services, 'copyText').mockResolvedValue();
    server.history.general = [message(1, 'body')];
    await openChat();
    fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy link' }));
    await screen.findByText('Link copied.');
    expect(copy).toHaveBeenCalledWith('https://chat.example/app/#/c/general/m/1');
  });

  it('selects the link for manual copying when the clipboard is refused', async () => {
    vi.spyOn(platform.services, 'copyText').mockRejectedValue(new Error('refused'));
    server.history.general = [message(1, 'body')];
    await openChat();
    fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Copy link' }));
    const field = await screen.findByLabelText<HTMLTextAreaElement>('Copy manually');
    expect(field.value).toBe(`${window.location.origin}/app/#/c/general/m/1`);
    // The field takes focus in an effect after it renders (#1940): wait for
    // it. A later refocus elsewhere would still fail here.
    await waitFor(() => {
      expect(document.activeElement).toBe(field);
      expect(field.selectionEnd).toBe(field.value.length);
      expect(field.selectionStart).toBe(0);
    });
  });

  it('loads older pages and focuses and highlights the linked message', async () => {
    const scroll = vi.fn();
    HTMLElement.prototype.scrollIntoView = scroll;
    server.history.general = Array.from({ length: 110 }, (_, i) => message(i + 1, `message ${String(i + 1)}`));
    await openChat('#/c/general/m/1');
    await waitFor(() => {
      const row = screen.getByLabelText('Messages').querySelector('[data-message-id="1"]');
      expect(row?.classList.contains('message-linked')).toBe(true);
      expect(document.activeElement).toBe(row);
    });
    expect(server.historyRequests.some((url) => url.searchParams.has('before'))).toBe(true);
    expect(scroll).toHaveBeenCalled();
  });

  for (const hash of ['#/c/general/m/9999', '#/c/private/m/1', '#/c/general/m/0', '#/c/general/m/', '#/c/general/m/1/extra']) {
    it(`gives the same unavailable notice for ${hash}`, async () => {
      server.history.general = [message(1, 'visible')];
      await openChat(hash);
      await screen.findByText("This message isn't available");
    });
  }
});
