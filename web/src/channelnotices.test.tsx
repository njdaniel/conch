// Channel notices (issue #3189) in the conversation: a line the server wrote,
// drawn as a quiet system line between the messages, with no author and no
// actions; read with the history and taken live from the events socket. A
// stand-in conchd and a fake WebSocket; no network.
import { act, cleanup, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { Conversation } from './Conversation';
import type { ChannelNoticeV1 } from './schema/generated';
import type { MessageV2 } from './schema/message';
import type { ChannelChat } from './state/messages';
import type { Person } from './useLiveChannel';

const t1 = '2026-12-20T10:00:00.000Z';
const t2 = '2026-12-20T10:05:00.000Z';
const t3 = '2026-12-20T10:10:00.000Z';
const t4 = '2026-12-20T10:15:00.000Z';

const by = (id: number, at: string, body = `message ${String(id)}`): MessageV2 => ({ schema: 'conch.message.v2', id, channel_id: 7, author_id: 2, created_at: at, body });
const notice = (id: number, at: string, extra: Partial<ChannelNoticeV1> = {}): ChannelNoticeV1 => ({
  schema: 'conch.channel_notice.v1',
  id,
  channel_id: 7,
  kind: 'bot_joined',
  created_at: at,
  body: `notice ${String(id)}`,
  ...extra,
});
const people = new Map<number, Person>([[2, { name: 'ada', kind: 'human' }]]);

function chat(messages: readonly MessageV2[], notices: readonly ChannelNoticeV1[], exhausted = true): ChannelChat {
  return {
    byId: new Map(messages.map((m) => [m.id, m])),
    pending: [],
    sentIds: new Set(),
    history: 'ready',
    older: 'idle',
    exhausted,
    trimmed: false,
    dropped: 0,
    nextLocalId: 1,
    edits: new Map(),
    final: new Set(),
    channelNotices: new Map(notices.map((n) => [n.id, n])),
  };
}

function view(held: ChannelChat) {
  return (
    <Conversation
      channel="general"
      chat={held}
      live="open"
      people={people}
      nets={new Map()}
      viewer={2}
      draft=""
      target={{ net: null, whisper: null, refusal: null, note: null }}
      monitored={new Set()}
      onDraft={() => undefined}
      onTarget={() => undefined}
      onSend={() => undefined}
      onReplySend={() => undefined}
      onRetrySend={() => undefined}
      onDismissSend={() => undefined}
      onLoadOlder={() => undefined}
      onReload={() => undefined}
      onBottom={() => undefined}
    />
  );
}

const logRows = () =>
  [...document.querySelectorAll('.log > .messages > li')]
    .filter((li) => li.getAttribute('role') !== 'presentation')
    .map((li) => (li.classList.contains('channel-notice-row') ? `notice: ${li.querySelector('.channel-notice-body')?.textContent ?? ''}` : (li.querySelector('.body')?.textContent ?? '')));

describe('a channel notice in the conversation', () => {
  beforeEach(() => {
    HTMLElement.prototype.scrollIntoView = vi.fn();
    vi.stubGlobal('fetch', vi.fn(() => Promise.resolve(new Response('{}', { status: 404 }))));
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('is a system line with its body and time, and no author, picture or action', () => {
    render(view(chat([by(1, t1)], [notice(1, t2, { body: 'Helper bot joined this channel. It can read messages here.' })])));
    const line = screen.getByRole('note', { name: 'Channel notice' });
    expect(line.textContent).toContain('Helper bot joined this channel. It can read messages here.');
    expect(line.querySelector('time')?.getAttribute('dateTime')).toBe(t2);
    const row = line.closest('li');
    if (row === null) throw new Error('no row');
    expect(row.dataset.messageId).toBeUndefined();
    expect(row.querySelector('.author, .avatar, .msg-head')).toBeNull();
    expect(within(row).queryAllByRole('button')).toEqual([]);
    expect(row.querySelector('[tabindex]')).toBeNull();
    expect(row.classList.contains('message')).toBe(false);
  });

  it('renders the body of a kind this client does not know, as text', () => {
    render(view(chat([], [notice(3, t1, { kind: 'something_later', body: '<b>not bold</b> & plain' })])));
    const line = screen.getByRole('note', { name: 'Channel notice' });
    expect(line.textContent).toContain('<b>not bold</b> & plain');
    expect(line.querySelector('b')).toBeNull();
  });

  it('is drawn between the messages by time, after a message of the same instant', () => {
    render(view(chat([by(1, t1), by(2, t3)], [notice(1, t2), notice(2, t3)])));
    expect(logRows()).toEqual(['message 1', 'notice: notice 1', 'message 2', 'notice: notice 2']);
  });

  it('waits for older history before showing a notice older than the oldest message loaded', () => {
    render(view(chat([by(5, t3), by(6, t4)], [notice(1, t1), notice(2, t3)], false)));
    expect(logRows()).toEqual(['message 5', 'notice: notice 2', 'message 6']);
  });

  it('breaks a run of one author’s messages, so the message after it is not drawn as a continuation', () => {
    const a = '2026-12-20T10:00:00.000Z';
    const between = '2026-12-20T10:00:10.000Z';
    const b = '2026-12-20T10:00:20.000Z';
    render(view(chat([by(1, a), by(2, b)], [])));
    expect(document.querySelectorAll('.messages > li.message.cont').length).toBe(1);
    cleanup();
    render(view(chat([by(1, a), by(2, b)], [notice(1, between)])));
    expect(document.querySelectorAll('.messages > li.message.cont').length).toBe(0);
  });
});

// The whole page: the notices read with the history and the live frames of
// the events socket.
const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const key = 'conch.web.token';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number; reason: string }) => void) | null = null;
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
  send(doc: unknown) {
    act(() => {
      this.onmessage?.({ data: JSON.stringify(doc) });
    });
  }
  get path() {
    return new URL(this.url).pathname;
  }
}

const sockets = (path: string) => FakeSocket.all.filter((s) => s.path === path);
let noticesAnswer: (after: string | null) => Response;
let noticeReads: string[];

function install() {
  FakeSocket.all = [];
  noticeReads = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      const path = url.pathname;
      const method = init?.method ?? 'GET';
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      if (path === '/v1/whoami') return Promise.resolve(json({ id: 2, kind: 'human', name: 'ada', role: 'member' }));
      if (path === '/v1/channels') return Promise.resolve(json({ channels: [{ id: 7, name: 'general', created_at: t1, visibility: 'public' }] }));
      if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket: ticketValue, expires_at: t1 }, 201));
      if (path === '/v1/read-state') return Promise.resolve(json({ read_state: [] }));
      if (path === '/v1/runs') return Promise.resolve(json({ runs: [] }));
      if (path === '/v1/sessions' && method === 'POST') {
        return Promise.resolve(
          json({ schema: 'conch.session.v1', id: 100, principal_id: 2, kind: 'human', name: 'ada', client: 'browser', state: 'online', status: 'online', started_at: t1, last_seen_at: t1, interventions: [], outcome_unknown: false }, 201),
        );
      }
      if (path === '/v1/channels/general/notices') {
        noticeReads.push(url.searchParams.get('after') ?? '');
        return Promise.resolve(noticesAnswer(url.searchParams.get('after')));
      }
      const m = /^\/v[12]\/channels\/general\/(members|nets|messages|read-state)$/.exec(path);
      switch (m?.[1]) {
        case 'members':
          return Promise.resolve(json({ members: [{ principal_id: 2, created_at: t1, name: 'ada', kind: 'human' }] }));
        case 'nets':
          return Promise.resolve(json({ nets: [] }));
        case 'read-state':
          return Promise.resolve(json({ schema: 'conch.read_state.v1', channel_id: 7, last_read_id: 2, unread: 0, updated_at: t1 }));
        case 'messages':
          return Promise.resolve(json({ messages: [by(2, t3, 'two'), by(1, t1, 'one')] }));
        default:
          return Promise.resolve(json({}, 404));
      }
    }),
  );
}

async function open(): Promise<FakeSocket> {
  window.location.hash = '#/c/general';
  render(<App origin={origin} />);
  await screen.findByRole('log', { name: 'Messages' });
  await waitFor(() => {
    expect(sockets('/v2/ws').length).toBe(1);
    expect(sockets('/v1/events/ws').length).toBe(1);
  });
  const events = sockets('/v1/events/ws')[0] as FakeSocket;
  (sockets('/v2/ws')[0] as FakeSocket).open();
  events.open();
  await act(() => new Promise((r) => setTimeout(r, 0)));
  return events;
}

const notes = () => screen.queryAllByRole('note', { name: 'Channel notice' }).map((n) => n.querySelector('.channel-notice-body')?.textContent);

describe('the channel’s notices on the page', () => {
  beforeEach(() => {
    window.sessionStorage.clear();
    window.localStorage.clear();
    window.location.hash = '';
    window.sessionStorage.setItem(key, secret);
    HTMLElement.prototype.scrollIntoView = vi.fn();
    noticesAnswer = () => json({ notices: [] });
    install();
  });
  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
  });

  it('reads them with the history, page by page, and draws them between the messages', async () => {
    noticesAnswer = (after) =>
      after === '0' ? json({ notices: [notice(1, t2, { body: 'first' })], next_after: 1 }) : json({ notices: [notice(2, t4, { body: 'second' })] });
    await open();
    await waitFor(() => {
      expect(notes()).toEqual(['first', 'second']);
    });
    expect(noticeReads).toEqual(['0', '1']);
    expect(screen.getByText('one')).toBeTruthy();
    expect(screen.getByText('two')).toBeTruthy();
  });

  it('shows the messages as they are when the notices cannot be read', async () => {
    noticesAnswer = () => json({ code: 'internal', message: 'no' }, 500);
    await open();
    await waitFor(() => {
      expect(noticeReads.length).toBe(1);
    });
    expect(screen.getByText('one')).toBeTruthy();
    expect(screen.getByText('two')).toBeTruthy();
    expect(notes()).toEqual([]);
    expect(screen.queryByText('Cannot load the messages')).toBeNull();
  });

  it('adds a live notice of this channel, ignores one of another channel, and shows a repeated id once', async () => {
    const events = await open();
    events.send(notice(5, t4, { body: 'a bot joined' }));
    await waitFor(() => {
      expect(notes()).toEqual(['a bot joined']);
    });
    events.send(notice(6, t4, { channel_id: 8, body: 'not this channel' }));
    events.send(notice(5, t4, { body: 'a bot joined' }));
    await act(() => new Promise((r) => setTimeout(r, 0)));
    expect(notes()).toEqual(['a bot joined']);
    expect(screen.queryByText('not this channel')).toBeNull();
  });
});
