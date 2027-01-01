// Renaming a channel in the browser (issue #728), against a stand-in conchd
// that keeps a channel list, answers every name-addressed route by the names
// it holds now (an old name is channel_not_found, as on the server), and
// records each request; and a fake WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';

const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const key = 'conch.web.token';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const at = '2026-10-21T00:00:00Z';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });

type Json = Record<string, unknown>;
type Call = { readonly method: string; readonly path: string; readonly body: unknown };
type Channel = { id: number; name: string; created_at: string; manages?: boolean };
type Who = { id: number; kind: string; name: string; role: string; permissions?: string[] };

const operator: Who = { id: 1, kind: 'human', name: 'nick', role: 'operator' };
const member: Who = { id: 2, kind: 'human', name: 'ada', role: 'member' };

const message = (id: number, body: string, channel_id = 7, author_id = 3): Json => ({
  schema: 'conch.message.v2',
  id,
  channel_id,
  author_id,
  created_at: at,
  body,
});

class FakeSocket {
  static all: FakeSocket[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number; reason: string }) => void) | null = null;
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
  send(doc: unknown) {
    act(() => {
      this.onmessage?.({ data: JSON.stringify(doc) });
    });
  }
  get path() {
    return new URL(this.url).pathname;
  }
  // refuse is a socket the server did not open: a browser says only 1006.
  refuse() {
    act(() => {
      this.onclose?.({ code: 1006, reason: '' });
    });
  }
  get meant() {
    return new URL(this.url).searchParams.get('channel_id');
  }
  get channel() {
    return new URL(this.url).searchParams.get('channel');
  }
}

const sockets = (path: string) => FakeSocket.all.filter((s) => s.path === path);
const chatSockets = () => sockets('/v2/ws');
const eventSockets = () => sockets('/v1/events/ws');

interface Server {
  me: Who;
  channels: Channel[];
  calls: Call[];
  // What PUT /v1/channels/{id}/name answers; by default the server's rule:
  // the name changed when `from` is the channel's name now.
  rename: (id: number, body: { name: string; from: string }) => Promise<Response>;
  // A post answers this, when set, instead of the message.
  postAnswer: (() => Promise<Response>) | null;
  // What POST /v1/channels answers.
  created: Channel | null;
  // A conchd older than channel_id (issue #3736) does not read it.
  readsChannelId: boolean;
  // A channel that the list has and no route by name answers for.
  unreadable: number | null;
  nextId: number;
}

let server: Server;

const byName = (name: string) => server.channels.find((c) => c.name === name);
const notFound = () => Promise.resolve(json({ code: 'channel_not_found', message: 'channel not found' }, 404));

// applyRename is what conchd does with a rename it accepts.
function applyRename(id: number, body: { name: string; from: string }): Promise<Response> {
  const channel = server.channels.find((c) => c.id === id);
  if (channel === undefined) return notFound();
  if (channel.name !== body.name && channel.name !== body.from) {
    return Promise.resolve(json({ code: 'channel_name_stale', message: 'channel was renamed' }, 409));
  }
  channel.name = body.name;
  return Promise.resolve(json({ channel: { ...channel } }));
}

function install(me: Who = operator) {
  server = {
    me,
    channels: [
      { id: 7, name: 'general', created_at: at },
      { id: 8, name: 'ops', created_at: at },
    ],
    calls: [],
    rename: applyRename,
    postAnswer: null,
    created: null,
    readsChannelId: true,
    unreadable: null,
    nextId: 10,
  };
  FakeSocket.all = [];
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      const path = url.pathname;
      const method = init?.method ?? 'GET';
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined;
      server.calls.push({ method, path: `${path}${url.search}`, body });
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      if (path === '/v1/whoami') return Promise.resolve(json(server.me));
      if (path === '/v1/channels' && method === 'POST') return Promise.resolve(json({ channel: server.created }, 201));
      if (path === '/v1/channels') return Promise.resolve(json({ channels: server.channels.map((c) => ({ ...c })) }));
      if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket: ticketValue, expires_at: at }, 201));
      if (path === '/v1/read-state') return Promise.resolve(json({ read_state: [] }));
      if (path === '/v1/sessions' && method === 'POST') {
        return Promise.resolve(
          json(
            {
              schema: 'conch.session.v1',
              id: 100,
              principal_id: server.me.id,
              kind: 'human',
              name: server.me.name,
              client: 'browser',
              state: 'online',
              status: 'online',
              started_at: at,
              last_seen_at: at,
              interventions: [],
              outcome_unknown: false,
            },
            201,
          ),
        );
      }
      if (path === '/v1/runs') return Promise.resolve(json({ runs: [] }));
      const renaming = /^\/v1\/channels\/(\d+)\/name$/.exec(path);
      if (renaming?.[1] !== undefined && method === 'PUT') return server.rename(Number(renaming[1]), body as { name: string; from: string });
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages|read-state)$/.exec(path);
      if (m?.[1] !== undefined) {
        const channel = byName(decodeURIComponent(m[1]));
        if (channel === undefined || channel.id === server.unreadable) return notFound();
        const meant = url.searchParams.get('channel_id');
        if (server.readsChannelId && meant !== null && meant !== String(channel.id)) {
          return Promise.resolve(json({ code: 'channel_mismatch', message: 'the channel name now resolves to another channel' }, 409));
        }
        switch (m[2]) {
          case 'members':
            return Promise.resolve(json({ members: [{ principal_id: server.me.id, created_at: at, name: server.me.name, kind: 'human', manages: channel.manages }] }));
          case 'nets':
            return Promise.resolve(json({ nets: [] }));
          case 'read-state': {
            const id = (body as { last_read_id: number }).last_read_id;
            return Promise.resolve(json({ schema: 'conch.read_state.v1', channel_id: channel.id, last_read_id: id, unread: 0, updated_at: at }));
          }
          default:
            if (method === 'POST') {
              if (server.postAnswer !== null) return server.postAnswer();
              const text = (body as { body: string }).body;
              return Promise.resolve(json({ message: message(server.nextId++, text, channel.id, server.me.id) }, 201));
            }
            return Promise.resolve(json({ messages: channel.id === 7 ? [message(2, 'two'), message(1, 'one')] : [] }));
        }
      }
      return Promise.resolve(json({}, 404));
    }),
  );
}

const nav = () => screen.getByRole('navigation', { name: 'Channels' });
const field = () => within(screen.getByRole('form', { name: 'Rename channel' })).getByLabelText<HTMLInputElement>('New name');
const renames = () => server.calls.filter((c) => c.method === 'PUT' && /^\/v1\/channels\/\d+\/name$/.test(c.path));
const historyReads = () => server.calls.filter((c) => c.method === 'GET' && c.path.startsWith('/v2/channels/') && c.path.includes('/messages'));

// open signs in on #general, opens the chat and events sockets, and lets the
// page settle; it hands back the chat socket and the events socket.
async function open(): Promise<{ chat: FakeSocket; events: FakeSocket }> {
  window.location.hash = '#/c/general';
  render(<App origin={origin} />);
  await screen.findByRole('log', { name: 'Messages' });
  await waitFor(() => {
    expect(chatSockets().length).toBe(1);
    expect(eventSockets().length).toBe(1);
  });
  const chat = chatSockets()[0] as FakeSocket;
  const events = eventSockets()[0] as FakeSocket;
  chat.open();
  events.open();
  await waitFor(() => {
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false);
  });
  // Landing put the channel in the address; jsdom tells the page of it a
  // task later, which must not arrive after a rename.
  await act(() => new Promise((r) => setTimeout(r, 0)));
  return { chat, events };
}

// openForm opens the rename form of the open channel.
function openForm(name: string): HTMLElement {
  fireEvent.click(within(nav()).getByRole('button', { name: `Actions for ${name}` }));
  fireEvent.click(screen.getByRole('menuitem', { name: 'Rename channel…' }));
  return screen.getByRole('form', { name: 'Rename channel' });
}

function type(name: string) {
  fireEvent.change(field(), { target: { value: name } });
}

// movedTo checks that the page shows the channel by its new name, as the open
// one, in the list, the heading, the composer, the address and the tab's memory.
async function movedTo(name: string, old: string) {
  const button = await within(nav()).findByRole('button', { name });
  expect(button.getAttribute('aria-current')).toBe('true');
  expect(within(nav()).queryByRole('button', { name: old })).toBeNull();
  expect(within(screen.getByRole('region', { name: 'Conversation' })).getByRole('heading', { level: 2 }).textContent).toContain(name);
  expect(screen.getByLabelText(`Message #${name}`)).toBeDefined();
  // The address and the tab's memory are written by an effect after the
  // render that shows the new name, which may not have run yet (issue #804).
  await waitFor(() => {
    expect(window.location.hash).toBe(`#/c/${name}`);
    expect(window.sessionStorage.getItem('conch.web.lastChannel')).toBe(name);
  });
}

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.location.hash = '';
  window.sessionStorage.setItem(key, secret);
  install();
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('the rename control', () => {
  it('is offered to an operator, for the open channel', async () => {
    await open();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Actions for general' }));
    expect(within(screen.getByRole('menu')).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Rename channel…', 'Set topic', 'Leave channel', 'Make private', 'Make default channel', 'Archive channel…', 'Notifications…', 'Favorite']);
    // Nothing is shown under the list any more: the form is reached by the menu only.
    expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    expect(within(nav()).queryByRole('button', { name: /^Rename #/ })).toBeNull();
  });

  // Issue #1698: the controls follow manage_channels, not the operator role.
  describe.each([
    ['an operator with manage_channels off who does not manage the channel', ['manage_members'], false, false],
    ['an operator with manage_channels off who manages the channel', ['manage_members'], true, true],
    ['an operator with manage_channels on', ['manage_channels'], false, true],
  ])('%s', (_name, permissions, manages, offered) => {
    it(offered ? 'is offered Rename channel… and Set topic' : 'is offered neither Rename channel… nor Set topic', async () => {
      install({ ...operator, permissions });
      if (manages) (server.channels[0] as Channel).manages = true;
      await open();
      fireEvent.click(within(nav()).getByRole('button', { name: 'Actions for general' }));
      const items = within(screen.getByRole('menu')).getAllByRole('menuitem').map((i) => i.textContent);
      expect(items.includes('Rename channel…')).toBe(offered);
      expect(items.includes('Set topic')).toBe(offered);
    });
  });

  it('is offered to this channel\'s manager, who can rename it', async () => {
    window.sessionStorage.clear();
    window.localStorage.setItem(key, secret);
    install(member);
    (server.channels[0] as Channel).manages = true;
    await open();
    const form = openForm('general');
    fireEvent.change(field(), { target: { value: 'managed-room' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Rename channel' }));
    await waitFor(() => {
      expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    });
    expect(renames()).toEqual([{ method: 'PUT', path: '/v1/channels/7/name', body: { name: 'managed-room', from: 'general' } }]);
    await movedTo('managed-room', 'general');
  });

  it('keeps the draft typed in the channel, in the box and in the tab, under the same id (issue #1039)', async () => {
    await open();
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'half a thought' } });
    const form = openForm('general');
    fireEvent.change(field(), { target: { value: 'renamed-room' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Rename channel' }));
    await movedTo('renamed-room', 'general');
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #renamed-room').value).toBe('half a thought');
    await waitFor(() => {
      expect(JSON.parse(window.sessionStorage.getItem('conch.web.drafts') ?? '{}')).toMatchObject({ drafts: { '7': 'half a thought' } });
    });
  });

  it('is not offered to a member, whose menu still offers Leave', async () => {
    window.sessionStorage.clear();
    window.localStorage.setItem(key, secret);
    install(member);
    await open();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Actions for general' }));
    expect(within(screen.getByRole('menu')).getAllByRole('menuitem').map((item) => item.textContent)).toEqual(['Leave channel', 'Notifications…', 'Favorite']);
    expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    expect(renames()).toEqual([]);
  });

  it('is offered to a manager on the channel they manage only', async () => {
    window.sessionStorage.clear();
    window.localStorage.setItem(key, secret);
    install(member);
    (server.channels[1] as Channel).manages = true;
    await open();
    fireEvent.click(within(nav()).getByRole('button', { name: 'Actions for general' }));
    expect(within(screen.getByRole('menu')).getAllByRole('menuitem').map((item) => item.textContent)).toEqual(['Leave channel', 'Notifications…', 'Favorite']);
    fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
    expect(within(nav()).getByRole('button', { name: 'Actions for ops' })).toBeDefined();
  });

  it('renames the row\'s channel, not the open one, and leaves the open one open', async () => {
    await open();
    openForm('ops');
    expect(field().value).toBe('ops');
    expect(within(nav().querySelectorAll('li')[1] as HTMLElement).getByRole('form', { name: 'Rename channel' })).toBeDefined();
    type('workshop');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await waitFor(() => {
      expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    });
    expect(renames()).toEqual([{ method: 'PUT', path: '/v1/channels/8/name', body: { name: 'workshop', from: 'ops' } }]);
    expect(within(nav()).getByRole('button', { name: 'workshop' })).toBeDefined();
    expect(within(nav()).getByRole('button', { name: 'general' }).getAttribute('aria-current')).toBe('true');
    expect(document.activeElement).toBe(within(nav()).getByRole('button', { name: 'Actions for workshop' }));
  });

  it('closes on Escape, or Cancel, and returns focus to the row\'s ⋯ without renaming', async () => {
    await open();
    openForm('general');
    fireEvent.keyDown(field(), { key: 'Escape' });
    expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    const more = within(nav()).getByRole('button', { name: 'Actions for general' });
    expect(document.activeElement).toBe(more);
    openForm('general');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Cancel' }));
    expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    expect(document.activeElement).toBe(more);
    expect(renames()).toEqual([]);
  });
});

describe('an operator renames the open channel', () => {
  it.each([
    ['Konigsberg ', 'Konigsberg'],
    ['  Königsberg  ', 'Königsberg'],
  ])('sends %j as %j, without the space at either end', async (typed, sent) => {
    await open();
    openForm('general');
    type(typed);
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await waitFor(() => {
      expect(renames()).toHaveLength(1);
    });
    expect(renames()).toEqual([{ method: 'PUT', path: '/v1/channels/7/name', body: { name: sent, from: 'general' } }]);
  });

  it('sends one PUT by id with the name the list shows, and the page moves without reloading or reopening anything', async () => {
    const { chat, events } = await open();
    const socketsBefore = FakeSocket.all.length;
    const readsBefore = historyReads().length;
    // Something typed and not sent goes with the channel.
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'half a thought' } });

    openForm('general');
    expect(field().value).toBe('general');
    type('lounge');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await waitFor(() => {
      expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    });

    expect(renames()).toEqual([{ method: 'PUT', path: '/v1/channels/7/name', body: { name: 'lounge', from: 'general' } }]);
    await movedTo('lounge', 'general');
    expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    expect(document.activeElement).toBe(within(nav()).getByRole('button', { name: 'Actions for lounge' }));
    // Nothing reloaded, no socket reopened, the history still on screen.
    await act(async () => {});
    expect(historyReads()).toHaveLength(readsBefore);
    expect(FakeSocket.all).toHaveLength(socketsBefore);
    expect(chat.closed || events.closed).toBe(false);
    expect(within(screen.getByRole('log', { name: 'Messages' })).getByText('two')).toBeDefined();
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #lounge').value).toBe('half a thought');

    // The socket's next message lands in the renamed channel; the next post
    // goes to the new name.
    chat.send(message(3, 'three'));
    await within(screen.getByRole('log', { name: 'Messages' })).findByText('three');
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => {
      expect(server.calls.filter((c) => c.method === 'POST' && c.path.includes('/messages')).map((c) => c.path)).toEqual(['/v2/channels/lounge/messages?channel_id=7']);
    });
    // Nothing after the rename names the old name.
    const after = server.calls.slice(server.calls.indexOf(renames()[0] as Call));
    expect(after.filter((c) => c.path.includes('general'))).toEqual([]);
  });

  it.each([
    [
      'a name the server will not take, with its rule',
      () => Promise.resolve(json({ code: 'invalid_request', message: 'schema: channel name must not begin or end with whitespace' }, 400)),
      'Channel name must not begin or end with whitespace.',
    ],
    [
      'a name already taken',
      () => Promise.resolve(json({ code: 'channel_exists', message: 'taken' }, 409)),
      'That name is taken',
    ],
  ])('says so for %s, keeps the name as typed and renames nothing', async (_case, answer, line) => {
    server.rename = answer;
    await open();
    openForm('general');
    type(' lounge');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    const said = await within(nav()).findByText(line);
    expect(said.getAttribute('role')).toBe('status');
    expect(said.textContent).not.toContain('perhaps one you are not in');
    expect(screen.getByRole('form', { name: 'Rename channel' }).hidden).toBe(false);
    expect(field().value).toBe(' lounge');
    expect(within(nav()).getByRole('button', { name: 'general' }).getAttribute('aria-current')).toBe('true');
    expect(window.location.hash).toBe('#/c/general');
    expect(renames()).toHaveLength(1);
    // The same name may be sent again as it stands.
    expect(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }).hasAttribute('disabled')).toBe(false);
  });

  it('#3938 reads the rename back by id and keeps the typed name after a lost answer', async () => {
    server.rename = async (id, body) => {
      await applyRename(id, body);
      throw new TypeError('cut');
    };
    await open();
    openForm('general');
    type(' lounge');
    const reads = () => server.calls.filter((call) => call.method === 'GET' && call.path === '/v1/channels').length;
    const before = reads();
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await within(nav()).findByText('No answer from the server. This page cannot tell whether the channel was renamed.');
    await movedTo('lounge', 'general');
    expect(field().value).toBe(' lounge');
    expect(reads()).toBe(before + 1);
    expect(renames()).toHaveLength(1);
  });

  it('renamed by someone else meanwhile: says what it is called now, moves the page there and keeps the name typed', async () => {
    await open();
    // Another operator renamed it after this page read the list.
    const general = server.channels[0] as Channel;
    general.name = 'town-square';
    openForm('general');
    type('lounge');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await within(nav()).findByText('The channel was renamed to #town-square meanwhile; look again.');
    expect(renames()).toEqual([{ method: 'PUT', path: '/v1/channels/7/name', body: { name: 'lounge', from: 'general' } }]);
    await movedTo('town-square', 'general');
    expect(screen.getByRole('form', { name: 'Rename channel' }).hidden).toBe(false);
    expect(field().value).toBe('lounge');
    // Sent again, it now names what the channel is called.
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await waitFor(() => {
      expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    });
    expect(renames()[1]?.body).toEqual({ name: 'lounge', from: 'town-square' });
    await movedTo('lounge', 'town-square');
  });

  it('sends one request however often it is submitted while waiting for the answer', async () => {
    let answer: (res: Response) => void = () => undefined;
    server.rename = () => new Promise<Response>((resolve) => (answer = resolve));
    await open();
    const form = openForm('general');
    type('lounge');
    // Twice in one tick, before a render could disable anything, then again.
    act(() => {
      fireEvent.submit(form);
      fireEvent.submit(form);
    });
    fireEvent.click(within(form).getByRole('button', { name: 'Rename channel' }));
    fireEvent.submit(form);
    await waitFor(() => {
      expect(renames()).toHaveLength(1);
    });
    expect(within(form).getByRole('button', { name: 'Rename channel' }).hasAttribute('disabled')).toBe(true);
    (server.channels[0] as Channel).name = 'lounge';
    answer(json({ channel: { id: 7, name: 'lounge', created_at: at } }));
    await waitFor(() => {
      expect(screen.queryByRole('form', { name: 'Rename channel' })).toBeNull();
    });
    expect(renames()).toHaveLength(1);
  });

  it('sends nothing for a blank name, or for the name it already has', async () => {
    await open();
    const form = openForm('general');
    type('   ');
    expect(within(form).getByRole('button', { name: 'Rename channel' }).hasAttribute('disabled')).toBe(true);
    fireEvent.submit(form);
    type('general');
    fireEvent.submit(form);
    await within(nav()).findByText('That is already the channel’s name.');
    expect(renames()).toEqual([]);
  });

  it('returns to sign-in on a 401', async () => {
    server.rename = () => Promise.resolve(json({}, 401));
    await open();
    openForm('general');
    type('lounge');
    fireEvent.click(within(screen.getByRole('form', { name: 'Rename channel' })).getByRole('button', { name: 'Rename channel' }));
    await screen.findByText('Signed out: the credential is no longer valid');
  });
});

describe('a rename made elsewhere', () => {
  it('arrives on the events socket and moves the page, without reloading or reopening anything', async () => {
    const { chat, events } = await open();
    const socketsBefore = FakeSocket.all.length;
    const readsBefore = historyReads().length;
    (server.channels[0] as Channel).name = 'lounge';
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'lounge', created_at: at });
    await movedTo('lounge', 'general');
    await act(async () => {});
    expect(historyReads()).toHaveLength(readsBefore);
    expect(FakeSocket.all).toHaveLength(socketsBefore);
    expect(chat.closed || events.closed).toBe(false);
    expect(renames()).toEqual([]);
  });

  it('a frame that makes the channel private puts the lock on its row, and one that makes it public takes it off (issue #1183)', async () => {
    const { events } = await open();
    const described = () => {
      const ids = (within(nav()).getByRole('button', { name: 'general' }).getAttribute('aria-describedby') ?? '').split(' ');
      return ids.map((id) => document.getElementById(id)?.textContent ?? '').join(' ');
    };
    expect(described()).not.toContain('private channel');
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'general', created_at: at, visibility: 'private' });
    await waitFor(() => {
      expect(described()).toContain('private channel');
    });
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'general', created_at: at, visibility: 'public' });
    await waitFor(() => {
      expect(described()).not.toContain('private channel');
    });
  });

  it('a channel document for another channel, or one that does not validate, changes nothing', async () => {
    const { events } = await open();
    events.send({ schema: 'conch.channel.v1', channel_id: 8, name: 'ops-room', created_at: at });
    events.send({ schema: 'conch.channel.v1', channel_id: 7, created_at: at });
    await act(async () => {});
    expect(within(nav()).getAllByRole('listitem').map((li) => li.querySelector('li > button')?.textContent)).toEqual(['general', 'ops']);
    expect(window.location.hash).toBe('#/c/general');
  });

  it('missed by the page: a call answered channel_not_found reads the list again and finds the channel by id under its new name', async () => {
    await open();
    (server.channels[0] as Channel).name = 'lounge';
    const listsBefore = server.calls.filter((c) => c.path === '/v1/channels').length;
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await movedTo('lounge', 'general');
    expect(server.calls.filter((c) => c.path === '/v1/channels').length).toBe(listsBefore + 1);
    // The send that was refused stays, to be sent again; Retry goes to the new name.
    const log = screen.getByRole('log', { name: 'Messages' });
    fireEvent.click(await within(log).findByRole('button', { name: 'Retry' }));
    await within(log).findByText('hello');
    await waitFor(() => {
      expect(server.calls.filter((c) => c.method === 'POST' && c.path.includes('/messages')).map((c) => c.path)).toEqual([
        '/v2/channels/general/messages?channel_id=7',
        '/v2/channels/lounge/messages?channel_id=7',
      ]);
    });
  });

  it('missed by the page, and the channel no longer listed: it is lost, as before', async () => {
    await open();
    server.channels = server.channels.filter((c) => c.id !== 7);
    fireEvent.change(screen.getByLabelText('Message #general'), { target: { value: 'hello' } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await screen.findByText('You no longer have access to #general');
    expect(await within(nav()).findByRole('button', { name: 'ops' })).toBeDefined();
    expect(within(nav()).queryByRole('button', { name: 'general' })).toBeNull();
  });
});

describe('a reload after a rename', () => {
  it('lands on the new name; a tab opened on the old name lands on the fallback channel', async () => {
    (server.channels[0] as Channel).name = 'lounge';
    window.location.hash = '#/c/lounge';
    const first = render(<App origin={origin} />);
    expect((await within(await screen.findByRole('navigation', { name: 'Channels' })).findByRole('button', { name: 'lounge' })).getAttribute('aria-current')).toBe('true');
    first.unmount();

    window.sessionStorage.removeItem('conch.web.lastChannel');
    window.location.hash = '#/c/general';
    render(<App origin={origin} />);
    // #general is gone by that name: the page lands where it lands for a
    // hash that names nothing it can see, the first channel.
    expect((await within(await screen.findByRole('navigation', { name: 'Channels' })).findByRole('button', { name: 'lounge' })).getAttribute('aria-current')).toBe('true');
    await waitFor(() => {
      expect(window.location.hash).toBe('#/c/lounge');
    });
  });
});

describe('a rename whose old name another channel took (issue #3736)', () => {
  // #general is now #lounge, and a new channel is called #general.
  const take = () => {
    (server.channels[0] as Channel).name = 'lounge';
    server.channels.push({ id: 9, name: 'general', created_at: at });
  };
  const posts = () => server.calls.filter((c) => c.method === 'POST' && c.path.includes('/messages')).map((c) => c.path);
  const lists = () => server.calls.filter((c) => c.path === '/v1/channels').length;
  const say = (channel: string, text: string) => {
    fireEvent.change(screen.getByLabelText(`Message #${channel}`), { target: { value: text } });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
  };
  const log = () => within(screen.getByRole('log', { name: 'Messages' }));

  it('refuses the message, keeps its text, shows the new name, and sends it there only at the next press', async () => {
    await open();
    take();
    say('general', 'for the first');
    await screen.findByText("This channel's name changed. Your message was not sent; press Retry to send it.");
    await movedTo('lounge', 'general');
    expect(log().getByText('for the first')).toBeDefined();
    // It stays there: nothing is sent by the page itself.
    await act(() => new Promise((r) => setTimeout(r, 1200)));
    expect(posts()).toEqual(['/v2/channels/general/messages?channel_id=7']);
    fireEvent.click(log().getByRole('button', { name: 'Retry' }));
    await waitFor(() => {
      expect(posts()).toEqual(['/v2/channels/general/messages?channel_id=7', '/v2/channels/lounge/messages?channel_id=7']);
    });
    await waitFor(() => {
      expect(log().queryByRole('button', { name: 'Retry' })).toBeNull();
    });
    expect(log().getByText('for the first')).toBeDefined();
  });

  it('says so for an answer that comes after the page learned the new name, and the press sends it once', async () => {
    const { events } = await open();
    let answer: () => void = () => undefined;
    server.postAnswer = () => new Promise((resolve) => {
      answer = () => { resolve(json({ code: 'channel_mismatch', message: 'x' }, 409)); };
    });
    say('general', 'for the first');
    await waitFor(() => { expect(posts()).toHaveLength(1); });
    // The server has refused it; the answer is still on its way.
    take();
    events.send({ schema: 'conch.channel.v1', channel_id: 7, name: 'lounge', created_at: at });
    await movedTo('lounge', 'general');
    answer();
    server.postAnswer = null;
    fireEvent.click(await log().findByRole('button', { name: 'Retry' }));
    await waitFor(() => {
      expect(posts()).toEqual(['/v2/channels/general/messages?channel_id=7', '/v2/channels/lounge/messages?channel_id=7']);
    });
  });

  it.each(['the message socket', 'the events socket', 'both sockets'])('%s refused: reads the list and opens them by the new name', async (which) => {
    window.location.hash = '#/c/general';
    render(<App origin={origin} />);
    await screen.findByRole('log', { name: 'Messages' });
    await waitFor(() => {
      expect(chatSockets()).toHaveLength(1);
      expect(eventSockets()).toHaveLength(1);
    });
    const [chat, events] = [chatSockets()[0] as FakeSocket, eventSockets()[0] as FakeSocket];
    expect([chat.meant, events.meant]).toEqual(['7', '7']);
    if (which === 'the events socket') chat.open();
    if (which === 'the message socket') events.open();
    take();
    const before = lists();
    if (which !== 'the events socket') chat.refuse();
    if (which !== 'the message socket') events.refuse();
    await movedTo('lounge', 'general');
    // Calls that find out together share one read.
    expect(lists()).toBe(before + 1);
    if (which !== 'the events socket') {
      await waitFor(() => { expect(chatSockets()).toHaveLength(2); }, { timeout: 3000 });
      expect([chatSockets()[1]?.channel, chatSockets()[1]?.meant]).toEqual(['lounge', '7']);
    }
    if (which !== 'the message socket') {
      await waitFor(() => { expect(eventSockets()).toHaveLength(2); }, { timeout: 3000 });
      expect([eventSockets()[1]?.channel, eventSockets()[1]?.meant]).toEqual(['lounge', '7']);
    }
  });

  it('a history read that finds the name taken reads the list, then the right channel, by itself', async () => {
    await open();
    fireEvent.click(within(nav()).getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    take();
    fireEvent.click(within(nav()).getByRole('button', { name: 'general' }));
    await movedTo('lounge', 'general');
    await waitFor(() => {
      expect(historyReads().at(-1)?.path).toBe('/v2/channels/lounge/messages?order=desc&limit=100&channel_id=7');
    }, { timeout: 3000 });
    expect(await log().findByText('two')).toBeDefined();
    expect(chatSockets().at(-1)?.channel).toBe('lounge');
  });

  it('a history that stays refused is said to have failed, after a few tries', async () => {
    await open();
    fireEvent.click(within(nav()).getByRole('button', { name: 'ops' }));
    await screen.findByLabelText('Message #ops');
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    try {
      // The list still shows it under a name that answers for no channel.
      server.unreadable = 7;
      const before = historyReads().length;
      fireEvent.click(within(nav()).getByRole('button', { name: 'general' }));
      for (const wait of [0, 1000, 2000, 4000, 15000, 15000]) await act(() => vi.advanceTimersByTimeAsync(wait));
      expect(historyReads()).toHaveLength(before + 4);
      expect(screen.getByRole('button', { name: 'Try again' })).toBeDefined();
    } finally {
      vi.useRealTimers();
    }
  });

  it('a server that does not know the id answers by the name, as before', async () => {
    server.readsChannelId = false;
    await open();
    say('general', 'hello');
    await log().findByText('hello');
    expect(posts()).toEqual(['/v2/channels/general/messages?channel_id=7']);
    await waitFor(() => { expect(log().queryByRole('button', { name: 'Retry' })).toBeNull(); });
  });
});

// What the page keeps by name (the open channel, its draft, its messages) stays
// with its channel when channels of the page pass their names on (issue #3736),
// by the mechanism of #3723: all the renamed channels move at once.
describe('channels of the page that pass their names on (issue #3736)', () => {
  const make = (names: Readonly<Record<number, string>>): Channel[] =>
    Object.entries(names).map(([id, name]) => ({ id: Number(id), name, created_at: at }));
  const box = (name: string) => screen.getByLabelText<HTMLTextAreaElement>(`Message #${name}`);
  const go = async (name: string) => {
    fireEvent.click(within(nav()).getByRole('button', { name }));
    await screen.findByLabelText(`Message #${name}`);
  };
  const said = (id: number) => `for channel ${String(id)}`;

  // openWith signs in with these channels, writes a draft in each, and leaves
  // the one with this id open, its sockets too.
  async function openWith(before: Readonly<Record<number, string>>, id: number) {
    server.channels = make(before);
    window.location.hash = `#/c/${before[id] ?? ''}`;
    render(<App origin={origin} />);
    await screen.findByRole('log', { name: 'Messages' });
    for (const channel of [...server.channels].sort((a) => (a.id === id ? 1 : -1))) {
      await go(channel.name);
      fireEvent.change(box(channel.name), { target: { value: said(channel.id) } });
    }
    await waitFor(() => {
      expect([chatSockets().at(-1)?.meant, eventSockets().at(-1)?.meant]).toEqual([String(id), String(id)]);
    });
    (chatSockets().at(-1) as FakeSocket).open();
    (eventSockets().at(-1) as FakeSocket).open();
    await act(() => new Promise((r) => setTimeout(r, 0)));
  }

  const events = () => eventSockets().at(-1) as FakeSocket;
  const frame = (channel: Channel) => {
    events().send({ schema: 'conch.channel.v1', channel_id: channel.id, name: channel.name, created_at: at });
  };
  // How the page hears: the list read again, which has every new name at once,
  // or a frame for each renamed channel, whichever comes first.
  const told: Readonly<Record<string, (renamed: Channel[]) => void>> = {
    'one list': () => { events().send({ schema: 'conch.channels_changed.v1' }); },
    'frames in order': (renamed) => { renamed.forEach(frame); },
    'frames in the other order': (renamed) => { [...renamed].reverse().forEach(frame); },
  };

  const cases: readonly { what: string; before: Record<number, string>; after: Record<number, string>; open: number }[] = [
    { what: 'the open one takes a name', before: { 6: 'side', 7: 'general' }, after: { 6: 'general', 7: 'lounge' }, open: 6 },
    { what: 'the open one gives its name away', before: { 6: 'side', 7: 'general' }, after: { 6: 'general', 7: 'lounge' }, open: 7 },
    { what: 'a swap', before: { 6: 'side', 7: 'general' }, after: { 6: 'general', 7: 'side' }, open: 6 },
    { what: 'a chain of three', before: { 6: 'side', 7: 'general', 8: 'ops' }, after: { 6: 'lounge', 7: 'side', 8: 'general' }, open: 8 },
    { what: 'three in a ring', before: { 6: 'side', 7: 'general', 8: 'ops' }, after: { 6: 'ops', 7: 'side', 8: 'general' }, open: 7 },
    { what: 'a name goes to a channel that was not in the list', before: { 6: 'side', 7: 'general' }, after: { 6: 'side', 7: 'lounge', 9: 'general' }, open: 7 },
    { what: 'a name goes on from a channel that is gone', before: { 6: 'side', 7: 'general' }, after: { 6: 'general' }, open: 6 },
  ];
  it.each(cases.flatMap((c) => Object.keys(told).map((how) => ({ ...c, how }))))('$what, by $how: each keeps what was written in it, and the open one is sent to itself', async ({ before, after, open: id, how }) => {
    await openWith(before, id);
    server.channels = make(after);
    told[how]?.(server.channels.filter((c) => c.id in before && before[c.id] !== c.name));
    const mine = after[id] ?? '';
    await waitFor(() => {
      expect(within(nav()).getByRole('button', { name: mine }).getAttribute('aria-current')).toBe('true');
      expect(box(mine).value).toBe(said(id));
      expect(window.location.hash).toBe(`#/c/${mine}`);
    });
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => {
      expect(server.calls.filter((c) => c.method === 'POST' && c.path.includes('/messages')).map((c) => [c.path, c.body])).toEqual([
        [`/v2/channels/${mine}/messages?channel_id=${String(id)}`, { body: said(id) }],
      ]);
    });
    for (const channel of server.channels.filter((c) => c.id !== id && within(nav()).queryByRole('button', { name: c.name }) !== null)) {
      await go(channel.name);
      expect(box(channel.name).value).toBe(channel.id in before ? said(channel.id) : '');
    }
  });

  it('a channel the person makes, under a name that one of theirs still has here, starts empty', async () => {
    await openWith({ 6: 'side', 7: 'general' }, 7);
    server.channels = make({ 6: 'side', 7: 'lounge', 9: 'general' });
    server.created = { id: 9, name: 'general', created_at: at };
    fireEvent.click(within(nav()).getByRole('button', { name: 'New channel' }));
    const form = screen.getByRole('form', { name: 'New channel' });
    fireEvent.change(within(form).getByLabelText('Channel name'), { target: { value: 'general' } });
    fireEvent.click(within(form).getByRole('button', { name: 'Create channel' }));
    await within(nav()).findByRole('button', { name: 'lounge' });
    await waitFor(() => {
      expect(within(nav()).getByRole('button', { name: 'general' }).getAttribute('aria-current')).toBe('true');
    });
    expect(box('general').value).toBe('');
    await go('lounge');
    expect(box('lounge').value).toBe(said(7));
  });
});
