import { act, cleanup, configure, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { writeNotificationPreferences } from './api';
import { PrivateCalls } from './calls/controller';
import { conversation, fixture, later, snapshot } from './dm/testkit';
import { privateCallActionRequestV1, type PrivateCallResponseV1, type PrivateCallRingingV1, type PrivateCallSnapshotV1, type PrivateCallV1 } from './schema/generated';
import { windowOf } from './fakewindow';
import { SPOILER_FILE_PREFIX } from './schema/file';
import { attachmentNames, forgetFileNames, rememberFileName } from './spoilerFiles';
import * as image from './image';
import type { ChannelMemberV1 } from './schema/channel';
import type { MessageV2 } from './schema/message';
import type { PrincipalAvatarV1, ServerMemberV1 } from './schema/principal';

const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';

const member = { id: 2, kind: 'human', name: 'ada', role: 'member' };
const operator = { id: 1, kind: 'human', name: 'nick', role: 'operator' };
const created_at = '2026-10-14T00:00:00Z';
const channels = {
  channels: [
    { id: 1, name: 'general', created_at },
    { id: 2, name: 'ops', created_at },
    { id: 3, name: 'dev', created_at },
  ],
};

type Handler = (auth: string | null, init?: RequestInit) => Response | Promise<Response>;
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const requestPath = (input: RequestInfo | URL) => typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;

// server stands in for conchd: whoami and channels, each answering by token.
function serve(routes: Record<string, Handler>) {
  const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    const path = requestPath(input);
    const headers = new Headers(init?.headers);
    // A route may leave out the id that goes with a channel's name (#3736).
    const handler = routes[path] ?? routes[path.replace(/[?&]channel_id=\d+$/, '')];
    return Promise.resolve(handler ? handler(headers.get('Authorization'), init) : json({}, 404));
  });
  vi.stubGlobal('fetch', fetchMock);
  return fetchMock;
}

const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const socketTicket = () => json({ ticket: ticketValue, expires_at: created_at }, 201);

// A WebSocket that connects nowhere: the test opens it and sends its frames.
class FakeSocket {
  onopen: (() => void) | null = null;
  onmessage: ((event: { data: unknown }) => void) | null = null;
  onclose: ((event: { code: number }) => void) | null = null;
  constructor(
    readonly url: string,
    private readonly all: FakeSocket[],
  ) {
    all.push(this);
  }
  close() {
    this.all.splice(this.all.indexOf(this), 1);
  }
}

// socketsOf stands in for WebSocket and lists the sockets the page holds open.
function socketsOf(): FakeSocket[] {
  const all: FakeSocket[] = [];
  vi.stubGlobal(
    'WebSocket',
    class extends FakeSocket {
      constructor(url: string) {
        super(url, all);
      }
    },
  );
  return all;
}

const healthz = (version: string): Handler => () => json({ status: 'ok', version, db: 'ok', voice: 'not_configured' });

const asMember: Record<string, Handler> = {
  '/v1/whoami': (a) => (a === `Bearer ${secret}` ? json(member) : json({}, 401)),
  '/v1/channels': (a) => (a === `Bearer ${secret}` ? json(channels) : json({}, 401)),
  '/v1/notifications/channels': (a) => (a === `Bearer ${secret}` ? json({ channels: [], limit: 1000 }) : json({}, 401)),
};

// The roles a person can act on.
const controlRoles = ['button', 'link', 'checkbox', 'radio', 'switch', 'textbox', 'combobox', 'menuitem', 'tab', 'option', 'slider'] as const;

// controlsOutside lists the accessible names, matching name, of every control
// on the page that is not inside region.
function controlsOutside(region: HTMLElement, name: RegExp): string[] {
  return controlRoles.flatMap((role) =>
    screen
      .queryAllByRole(role, { name })
      .filter((el) => !region.contains(el))
      .map((el) => `${role}: ${el.getAttribute('aria-label') ?? el.textContent}`),
  );
}

function signIn(token = secret) {
  const field = screen.getByLabelText('Credential');
  fireEvent.change(field, { target: { value: token } });
  fireEvent.click(screen.getByRole('button', { name: 'Use credential' }));
}

// Each of these tests mounts the whole app and waits on several renders in
// turn; under full-suite load (CI, one core) Testing Library's 1 s default for
// findBy and waitFor is shorter than that chain, though the UI is deterministic.
// Wait on the real condition, with room.
configure({ asyncUtilTimeout: 5000 });

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  window.history.replaceState(null, '', window.location.pathname + window.location.search);
});
afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

describe('profile pictures', () => {
  const first = 'a'.repeat(64);
  const second = 'b'.repeat(64);
  const bytes = new Blob(['picture bytes'], { type: 'image/png' });
  const route = (id: number) => `/v1/principals/${String(id)}/avatar`;
  const version = (id: number, hash: string) => `${route(id)}?v=${hash}`;
  const response = (hash: string) => new Response(bytes, { headers: { ETag: `"${hash}"` } });
  const revoke = vi.fn();

  beforeEach(() => {
    let number = 0;
    revoke.mockClear();
    vi.stubGlobal('URL', class extends URL {
      static override createObjectURL = () => `blob:avatar-${String(++number)}`;
      static override revokeObjectURL = revoke;
    });
    vi.spyOn(image, 'validateImage').mockResolvedValue({ ok: true, value: { format: 'png', width: 256, height: 256 } });
  });

  afterEach(() => { vi.restoreAllMocks(); });

  it('saves, renders one bearer-authenticated read in the header and drawer, removes, and revokes on sign-out', async () => {
    let hash: string | undefined;
    const avatar = { principal_id: member.id, sha256: first, media_type: 'image/png', width: 256, height: 256, size: bytes.size, created_at } satisfies PrincipalAvatarV1;
    const reads: Array<{ readonly auth: string | null; readonly cache: RequestCache | undefined }> = [];
    const writes: Array<{ readonly method: string | undefined; readonly auth: string | null; readonly body: BodyInit | null | undefined }> = [];
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, avatar_sha256: hash }),
      [route(member.id)]: (auth, init) => {
        writes.push({ method: init?.method, auth, body: init?.body });
        if (init?.method === 'PUT') {
          hash = first;
          return json(avatar);
        }
        hash = undefined;
        return new Response(null, { status: 204 });
      },
      [version(member.id, first)]: (auth, init) => {
        reads.push({ auth, cache: init?.cache });
        return response(first);
      },
      '/v1/credentials/current': () => new Response(null, { status: 204 }),
    });
    vi.stubGlobal('createImageBitmap', vi.fn().mockResolvedValue({ width: 256, height: 256, close: vi.fn() }));
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage: vi.fn(), clearRect: vi.fn() } as unknown as CanvasRenderingContext2D);
    vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation((callback) => { callback(bytes); });
    const { container } = render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.change(screen.getByLabelText('Choose picture...'), { target: { files: [new File([bytes], 'picture.png')] } });
    fireEvent.click(await screen.findByRole('button', { name: 'Save picture' }));
    await screen.findByText('Profile picture saved.');
    await waitFor(() => {
      expect(container.querySelector('.user-status .avatar img')?.getAttribute('src')).toBe('blob:avatar-1');
      expect(container.querySelector('.drawer .who .avatar img')?.getAttribute('src')).toBe('blob:avatar-1');
      expect(screen.getByRole('img', { name: 'Current profile picture' }).querySelector('img')?.getAttribute('src')).toBe('blob:avatar-1');
    });
    expect(reads).toEqual([{ auth: `Bearer ${secret}`, cache: 'default' }]);
    expect(writes).toEqual([{ method: 'PUT', auth: `Bearer ${secret}`, body: bytes }]);

    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    expect(writes).toHaveLength(1);
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove picture' }));
    await screen.findByText('Profile picture removed.');
    expect(writes).toEqual([
      { method: 'PUT', auth: `Bearer ${secret}`, body: bytes },
      { method: 'DELETE', auth: `Bearer ${secret}`, body: undefined },
    ]);
    expect(container.querySelector('.user-status .avatar')?.getAttribute('data-initial')).toBe('A');
    expect(container.querySelector('.drawer .who .avatar')?.getAttribute('data-initial')).toBe('A');
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    expect(revoke).toHaveBeenCalledExactlyOnceWith('blob:avatar-1');
  });

  it('updates a message from a members frame and a community row from a directory signal', async () => {
    const sockets = socketsOf();
    const channelMember: ChannelMemberV1 = { principal_id: 6, name: 'Bea', kind: 'human', created_at, avatar_sha256: first };
    const agent: ChannelMemberV1 = { principal_id: 7, name: 'Builder', kind: 'agent', created_at, avatar_sha256: first };
    const directoryMember: ServerMemberV1 = { id: 6, name: 'Bea', kind: 'human', created_at, avatar_sha256: first };
    const message: MessageV2 = { schema: 'conch.message.v2', id: 10, channel_id: 1, author_id: 6, body: 'Hello from Bea', created_at };
    let memberHash: string | undefined = first;
    let hasChannel = true;
    const requests = serve({
      ...asMember,
      '/v1/channels': () => json(hasChannel ? channels : { channels: [] }),
      '/v1/ws-tickets': socketTicket,
      '/v1/sessions': () => json({
        schema: 'conch.session.v1', id: 14, principal_id: member.id, kind: member.kind, name: member.name,
        client: 'browser', state: 'online', status: 'online', started_at: created_at, last_seen_at: created_at, interventions: [], outcome_unknown: false,
      }, 201),
      '/v1/channels/general/members': () => json({ members: [{ ...channelMember, avatar_sha256: memberHash }, agent] }),
      '/v2/channels/general/messages?order=desc&limit=100': () => json({ messages: [message] }),
      '/v1/directory/members?limit=100': () => json({ scope: 'everyone', members: [{ ...directoryMember, avatar_sha256: memberHash }] }),
      [version(6, first)]: () => response(first),
      [version(6, second)]: () => response(second),
      [version(7, first)]: () => response(first),
    });
    const { container } = render(<App origin={origin} />);
    signIn();
    const membersButton = await screen.findByRole('button', { name: 'Members' });
    if (membersButton.getAttribute('aria-expanded') === 'false') fireEvent.click(membersButton);
    fireEvent.click(await screen.findByRole('button', { name: 'Community members' }));
    const messageRow = (await screen.findByText(message.body)).closest('li');
    const messageAvatar = messageRow?.querySelector('.avatar');
    const communityAvatar = () => container.querySelector('.community-member .avatar');
    const picture = (node: Element | null | undefined) => node?.querySelector('img')?.getAttribute('src');
    await waitFor(() => {
      expect(picture(messageAvatar)).toBe('blob:avatar-1');
      expect(picture(communityAvatar())).toBe('blob:avatar-1');
    });
    for (const row of [messageRow, communityAvatar()?.closest('li')]) {
      expect(row).toBeDefined();
      if (!row) throw new Error('No profile row');
      fireEvent.click(within(row as HTMLElement).getByRole('button', { name: 'Bea' }));
      const card = screen.getByRole('dialog', { name: 'Bea' });
      expect(picture(card)).toBe('blob:avatar-1');
      fireEvent.click(within(card).getByRole('button', { name: 'Close' }));
    }
    const socket = await waitFor(() => {
      const event = sockets.find((s) => s.url.includes('/v1/events/ws'));
      if (event === undefined) throw new Error('No events socket');
      return event;
    });
    const update = (next: string | undefined) => {
      memberHash = next;
      act(() => {
        socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.channel_members.v1', channel_id: 1, members: [{ ...channelMember, avatar_sha256: next }, agent] }) });
        socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.directory_changed.v1' }) });
      });
    };
    act(() => {
      socket.onopen?.();
      socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.session_roster.v1', channel_id: 1, sessions: [] }) });
    });
    const peopleAvatar = () => container.querySelector('.ag-person .avatar');
    await waitFor(() => { expect(picture(peopleAvatar())).toBe('blob:avatar-1'); });
    const agentRow = () => container.querySelector('.ag-agent');
    await waitFor(() => { expect(picture(agentRow())).toBe('blob:avatar-2'); });
    fireEvent.click(screen.getByRole('button', { name: 'Builder' }));
    const agentCard = screen.getByRole('dialog', { name: 'Builder' });
    expect(picture(agentCard)).toBe('blob:avatar-2');
    fireEvent.click(within(agentCard).getByRole('button', { name: 'Close' }));
    update(second);
    await waitFor(() => {
      expect(picture(messageAvatar)).toBe('blob:avatar-3');
      expect(picture(communityAvatar())).toBe('blob:avatar-3');
      expect(picture(peopleAvatar())).toBe('blob:avatar-3');
    });
    update(undefined);
    await waitFor(() => {
      expect(messageAvatar?.getAttribute('data-initial')).toBe('B');
      expect(communityAvatar()?.getAttribute('data-initial')).toBe('B');
      expect(peopleAvatar()?.getAttribute('data-initial')).toBe('B');
    });
    expect(requests.mock.calls.filter(([path]) => path === version(6, first) || path === version(6, second))).toHaveLength(2);
    hasChannel = false;
    act(() => { socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.channels_changed.v1' }) }); });
    await waitFor(() => { expect(revoke.mock.calls).toEqual([['blob:avatar-1'], ['blob:avatar-2'], ['blob:avatar-3']]); });
  });

  it('reads whoami on a directory signal only when the own member row has a different avatar', async () => {
    const sockets = socketsOf();
    const own: ChannelMemberV1 = { principal_id: member.id, name: member.name, kind: 'human', created_at, avatar_sha256: first };
    const other: ChannelMemberV1 = { principal_id: 6, name: 'Bea', kind: 'human', created_at, avatar_sha256: second };
    let members = [own];
    let hash: string | undefined = first;
    const who = vi.fn(() => json({ ...member, avatar_sha256: hash }));
    const readMembers = vi.fn(() => json({ members }));
    serve({
      ...asMember,
      '/v1/whoami': who,
      '/v1/ws-tickets': socketTicket,
      '/v1/sessions': () => json({
        schema: 'conch.session.v1', id: 14, principal_id: member.id, kind: member.kind, name: member.name,
        client: 'browser', state: 'online', status: 'online', started_at: created_at, last_seen_at: created_at, interventions: [], outcome_unknown: false,
      }, 201),
      '/v1/channels/general/members': readMembers,
      [version(member.id, first)]: () => response(first),
      [version(member.id, second)]: () => response(second),
    });
    const { container } = render(<App origin={origin} />);
    signIn();
    const avatar = () => container.querySelector('.user-status .avatar');
    await waitFor(() => { expect(avatar()?.querySelector('img')?.src).toBe('blob:avatar-1'); });
    const socket = await waitFor(() => {
      const event = sockets.find((s) => s.url.includes('/v1/events/ws'));
      if (event === undefined) throw new Error('No events socket');
      return event;
    });
    act(() => { socket.onopen?.(); });
    await waitFor(() => { expect(readMembers).toHaveBeenCalled(); });
    const signal = async (rows: ChannelMemberV1[]) => {
      members = rows;
      const reads = readMembers.mock.calls.length;
      act(() => { socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.directory_changed.v1' }) }); });
      await waitFor(() => { expect(readMembers).toHaveBeenCalledTimes(reads + 1); });
      await act(async () => {});
    };
    const whoReads = who.mock.calls.length;
    await signal([own, other]);
    await signal([other]);
    expect(who).toHaveBeenCalledTimes(whoReads);
    hash = second;
    await signal([{ ...own, avatar_sha256: second }, other]);
    await waitFor(() => { expect(avatar()?.querySelector('img')?.src).toBe('blob:avatar-2'); });
    expect(who).toHaveBeenCalledTimes(whoReads + 1);
    hash = undefined;
    const removed = [{ ...own, avatar_sha256: undefined }, other];
    act(() => {
      socket.onmessage?.({ data: JSON.stringify({ schema: 'conch.channel_members.v1', channel_id: 1, members: removed }) });
    });
    readMembers.mockReturnValueOnce(json({}, 503));
    await signal(removed);
    await waitFor(() => { expect(avatar()?.getAttribute('data-initial')).toBe('A'); });
    expect(who).toHaveBeenCalledTimes(whoReads + 2);
  });

  it.each([
    { where: 'on the directory signal, in an open channel', channel: true },
    { where: 'when the page comes to the front, with no channel open', channel: false },
  ])('shows a name changed on another page $where', async ({ channel }) => {
    const sockets = socketsOf();
    let name = member.name;
    const who = vi.fn(() => json({ ...member, name }));
    const readMembers = vi.fn(() => json({ members: [{ principal_id: member.id, name, kind: 'human', created_at }] }));
    serve({
      '/v1/whoami': who,
      '/v1/channels': () => json(channel ? channels : { channels: [] }),
      '/v1/ws-tickets': socketTicket,
      '/v1/sessions': () => json({
        schema: 'conch.session.v1', id: 14, principal_id: member.id, kind: member.kind, name: member.name,
        client: 'browser', state: 'online', status: 'online', started_at: created_at, last_seen_at: created_at, interventions: [], outcome_unknown: false,
      }, 201),
      '/v1/channels/general/members': readMembers,
    });
    const { container } = render(<App origin={origin} />);
    signIn();
    const shown = () => container.querySelector('.user-status')?.textContent;
    await waitFor(() => { expect(shown()).toContain(member.name); });
    const told = () => {
      if (!channel) fireEvent.focus(window);
      else act(() => { sockets.find((s) => s.url.includes('/v1/events/ws'))?.onmessage?.({ data: JSON.stringify({ schema: 'conch.directory_changed.v1' }) }); });
    };
    if (channel) {
      await waitFor(() => { expect(sockets.some((s) => s.url.includes('/v1/events/ws'))).toBe(true); });
      act(() => { sockets.find((s) => s.url.includes('/v1/events/ws'))?.onopen?.(); });
      await waitFor(() => { expect(readMembers).toHaveBeenCalled(); });
    }
    await act(async () => {});
    const reads = who.mock.calls.length;
    name = 'New Name';
    told();
    await waitFor(() => { expect(shown()).toContain('New Name'); });
    expect(who).toHaveBeenCalledTimes(reads + 1);
  });

  it('revokes pictures on a server change and ends the credential after a 401 on removal', async () => {
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, avatar_sha256: first }),
      [version(member.id, first)]: () => response(first),
      [route(member.id)]: () => json({ code: 'unauthorized', message: 'Credential ended' }, 401),
    });
    const { container, rerender } = render(<App origin={origin} />);
    signIn();
    const src = () => container.querySelector('.user-status .avatar img')?.getAttribute('src');
    await waitFor(() => { expect(src()).toBe('blob:avatar-1'); });
    rerender(<App origin="https://other.example" />);
    await waitFor(() => { expect(src()).toBe('blob:avatar-2'); });
    expect(revoke).toHaveBeenCalledExactlyOnceWith('blob:avatar-1');

    fireEvent.click(screen.getByRole('button', { name: 'Settings' }));
    fireEvent.click(screen.getByRole('button', { name: 'Remove picture' }));
    fireEvent.click(screen.getByRole('button', { name: 'Yes, remove picture' }));
    await screen.findByLabelText('Credential');
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
    expect(revoke.mock.calls).toEqual([['blob:avatar-1'], ['blob:avatar-2']]);
  });
});

describe('channel addresses with a DM open', () => {
  const dmName = 'Conversation with Grace';
  const scrollIntoView = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollIntoView');

  afterEach(() => {
    if (scrollIntoView === undefined) Reflect.deleteProperty(HTMLElement.prototype, 'scrollIntoView');
    else Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', scrollIntoView);
  });

  function start(initialHash: string, routes: Record<string, Handler> = {}) {
    window.history.replaceState(null, '', window.location.pathname + window.location.search + initialHash);
    const sockets = socketsOf();
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, capabilities: { dm: true } }),
      '/v1/ws-tickets': socketTicket,
      '/v1/sessions': () => json({
        schema: 'conch.session.v1', id: 14, principal_id: member.id, kind: member.kind, name: member.name,
        client: 'browser', state: 'online', status: 'online', started_at: created_at, last_seen_at: created_at, interventions: [], outcome_unknown: false,
      }, 201),
      '/v1/dms/snapshot': () => json({ ...snapshot(), conversations: [conversation()] }),
      '/v1/dms/12': () => json(conversation()),
      '/v1/dms/12/messages?order=desc&limit=50': () => json({ order: 'desc', messages: [] }),
      ...routes,
    });
    render(<App origin={origin} />);
    signIn();
    return sockets;
  }

  async function openDm() {
    fireEvent.click(await screen.findByRole('button', { name: /^Grace/ }));
    await screen.findByRole('region', { name: dmName });
  }

  async function expectChannel(name: string, hash = `#/c/${name}`) {
    await waitFor(() => {
      const channel = screen.getByRole('region', { name: 'Conversation' });
      expect(within(channel).getByRole('heading', { name })).toBeDefined();
      expect(screen.queryByRole('region', { name: dmName })).toBeNull();
      expect(window.location.hash).toBe(hash);
    });
  }

  function flushHashChanges() {
    // jsdom puts hashchange in the next task after a hash write.
    return act(async () => { await new Promise<void>((resolve) => setTimeout(resolve, 0)); });
  }

  async function openEvents(sockets: FakeSocket[]) {
    const socket = await waitFor(() => {
      const events = sockets.find((candidate) => candidate.url.includes('/v1/events/ws'));
      if (events === undefined) throw new Error('No events socket');
      return events;
    });
    const emit = (doc: unknown) => {
      act(() => { socket.onmessage?.({ data: JSON.stringify(doc) }); });
    };
    act(() => { socket.onopen?.(); });
    emit({ schema: 'conch.session_roster.v1', channel_id: 1, sessions: [] });
    return emit;
  }

  it('keeps the DM open when the channel list arrives late', async () => {
    const pending = later<Response>();
    const list = vi.fn(() => pending.promise);
    start('', { '/v1/channels': list });
    await openDm();
    expect(list).toHaveBeenCalled();
    expect(window.location.hash).toBe('');

    await act(() => {
      pending.resolve(json(channels));
      return Promise.resolve();
    });
    await screen.findByRole('button', { name: 'general' });
    expect(window.location.hash).toBe('#/c/general');
    await flushHashChanges();
    expect(screen.getByRole('region', { name: dmName })).toBeDefined();

    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await expectChannel('general');
  });

  it('keeps the DM open when the channel behind it is renamed', async () => {
    const sockets = start('#/c/general');
    await screen.findByRole('button', { name: 'general' });
    const emit = await openEvents(sockets);
    await openDm();
    const entries = window.history.length;

    emit({ schema: 'conch.channel.v1', channel_id: 1, name: 'lobby', created_at });
    const renamed = await screen.findByRole('button', { name: 'lobby' });
    expect(window.location.hash).toBe('#/c/lobby');
    await flushHashChanges();
    expect(window.history.length).toBe(entries);
    expect(screen.getByRole('region', { name: dmName })).toBeDefined();

    fireEvent.click(renamed);
    await expectChannel('lobby');
  });

  it('closes the DM when a person clicks a channel', async () => {
    start('#/c/general');
    await openDm();

    fireEvent.click(await screen.findByRole('button', { name: 'ops' }));
    await expectChannel('ops');
  });

  it('closes the DM when a person goes Back or Forward', async () => {
    start('#/c/general');
    fireEvent.click(await screen.findByRole('button', { name: 'ops' }));
    await expectChannel('ops');
    await flushHashChanges();
    await openDm();

    window.history.back();
    await expectChannel('general');
    await openDm();

    window.history.forward();
    await expectChannel('ops');
  });

  it.each(['#/c/ops', '#/c/ops/m/42'])('closes the DM when the address changes to %s', async (hash) => {
    Object.defineProperty(HTMLElement.prototype, 'scrollIntoView', { configurable: true, value: vi.fn() });
    const message: MessageV2 = { schema: 'conch.message.v2', id: 42, channel_id: 2, author_id: 6, body: 'Linked message', created_at };
    start('#/c/general', { '/v2/channels/ops/messages?order=desc&limit=100': () => json({ messages: [message] }) });
    await screen.findByRole('button', { name: 'ops' });
    await openDm();

    window.location.hash = hash;
    await expectChannel('ops', hash);
    if (hash.endsWith('/42')) {
      const body = await screen.findByText(message.body);
      await waitFor(() => { expect(body.closest('li')?.classList.contains('message-linked')).toBe(true); });
    }
  });

  it('closes the DM when a person opens a channel notification', async () => {
    writeNotificationPreferences(origin, member.id, { policy: 'all', muted: [], native: false });
    const sockets = start('#/c/general', { '/v1/blocks': () => json({ blocks: [], limit: 1000 }) });
    await screen.findByRole('button', { name: 'ops' });
    const emit = await openEvents(sockets);
    fireEvent.click(screen.getByRole('button', { name: /^Settings$/ }));
    await screen.findByRole('heading', { name: 'Blocked people' });
    fireEvent.click(within(screen.getByRole('dialog', { name: 'Settings' })).getByRole('button', { name: 'Close' }));
    await openDm();
    const message: MessageV2 = { schema: 'conch.message.v2', id: 42, channel_id: 2, author_id: 6, body: 'A new message', created_at };
    emit(message);

    fireEvent.click(await screen.findByRole('button', { name: 'Notifications (1)' }));
    fireEvent.click(screen.getByRole('button', { name: 'New message in #ops A new message' }));
    await expectChannel('ops');
  });
});

describe('DM credential capability', () => {
  const inbox = () => within(screen.getByRole('navigation', { name: 'Direct messages' }));
  const denialNotices = [
    ['forbidden', 'The server denied access to direct messages.'],
    ['own_sign_in_required', 'Use your own password or a device link you made to sign in.'],
  ] as const;
  const refocus = () => act(() => {
    window.dispatchEvent(new Event('focus'));
    return Promise.resolve();
  });

  it.each([{}, { capabilities: { dm: false } }])('explains why it skips DM routes with whoami options %j', async (options) => {
    const sockets = socketsOf();
    const requests = serve({ ...asMember, '/v1/whoami': () => json({ ...member, ...options }), '/v1/ws-tickets': socketTicket });
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'Settings' });
    await refocus();
    expect(requests.mock.calls.filter(([input]) => requestPath(input).startsWith('/v1/dms'))).toEqual([]);
    expect(inbox().getByRole('status').textContent).toBe('Direct messages are unavailable here. The server did not grant DM access to this sign-in.');
    expect(inbox().queryByRole('button', { name: 'DM contact preferences' })).toBeNull();
    expect(sockets.some((socket) => socket.url.includes('/v1/events/person/ws'))).toBe(false);
  });

  it('uses the person stream and real call commands from the signed-in DM view', async () => {
    const sockets = socketsOf();
    const ring = fixture<PrivateCallRingingV1>('private-call-ringing-v1');
    const accepted = fixture<PrivateCallResponseV1>('private-call-response-v1-accepted');
    const nextRing = {
      ...ring,
      call: { ...ring.call, id: 'second-attempt', created_at: '2026-11-19T10:08:00.000Z', ring_deadline: '2026-11-19T10:08:40.000Z' },
    };
    const idle = { ...fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle'), taken_at: ring.call.created_at };
    const nextSnapshot = { ...idle, taken_at: nextRing.call.created_at, call: nextRing.call };
    const ended = { ...fixture<PrivateCallV1>('private-call-v1-ended'), role: 'callee' as const };
    const checkCommand = (init: RequestInit | undefined, revision: number) => {
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : null;
      expect(init?.method).toBe('POST');
      expect(privateCallActionRequestV1(body)).toEqual([]);
      expect(body).toMatchObject({ revision });
    };
    const answer: Handler = (_auth, init) => {
      checkCommand(init, ring.call.revision);
      return json(accepted);
    };
    const hangup: Handler = (_auth, init) => {
      checkCommand(init, accepted.call.revision);
      return json({ call: ended });
    };
    const acceptRequest = vi.fn(answer);
    const hangupRequest = vi.fn(hangup);
    const requests = serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, id: ring.call.callee_id, capabilities: { dm: true } }),
      '/v1/ws-tickets': socketTicket,
      '/v1/dms/snapshot': () => json({ ...snapshot(), conversations: [conversation()] }),
      '/v1/dms/12/calls': () => json({ calls: [] }),
      [`/v1/calls/${ring.call.id}/accept`]: acceptRequest,
      [`/v1/calls/${ring.call.id}/hangup`]: hangupRequest,
    });
    render(<App origin={origin} />);
    signIn();
    const row = await screen.findByRole('button', { name: /^Grace/ });
    const person = await waitFor(() => {
      const socket = sockets.find((candidate) => candidate.url.includes('/v1/events/person/ws'));
      expect(socket).toBeDefined();
      return socket;
    });
    const frame = (doc: unknown) => { act(() => { person?.onmessage?.({ data: JSON.stringify(doc) }); }); };
    fireEvent.click(row);
    act(() => { person?.onopen?.(); });
    const callControl = await screen.findByRole<HTMLButtonElement>('button', { name: 'Call Grace' });
    expect(callControl.disabled).toBe(true);
    fireEvent.click(callControl);
    expect(requests.mock.calls.some(([input, init]) => requestPath(input) === '/v1/dms/12/calls' && init?.method === 'POST')).toBe(false);
    frame(idle);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Call Grace' }).disabled).toBe(false);
    frame(ring);
    const answerControl = await screen.findByRole<HTMLButtonElement>('button', { name: 'Answer' });
    fireEvent.click(answerControl);
    await waitFor(() => { expect(answerControl.disabled).toBe(false); });
    expect(screen.queryByRole('button', { name: 'Hang up' })).toBeNull();
    frame({ schema: 'conch.private_call_state.v1', call: accepted.call });
    const hangupControl = await screen.findByRole<HTMLButtonElement>('button', { name: 'Hang up' });
    fireEvent.click(hangupControl);
    await waitFor(() => { expect(hangupControl.disabled).toBe(false); });
    frame({ schema: 'conch.private_call_state.v1', call: ended });
    expect(await screen.findByText('Call ended')).toBeDefined();
    expect(acceptRequest).toHaveBeenCalledTimes(1);
    expect(hangupRequest).toHaveBeenCalledTimes(1);
    expect(requests.mock.calls.some(([input]) => requestPath(input).endsWith('/session'))).toBe(false);

    frame(nextRing);
    const nextAnswer = await screen.findByRole<HTMLButtonElement>('button', { name: 'Answer' });
    act(() => { person?.onclose?.({ code: 1006 }); });
    expect(nextAnswer.disabled).toBe(false);
    expect(screen.getByRole<HTMLButtonElement>('button', { name: 'Decline' }).disabled).toBe(false);
    expect(screen.getByText('Reconnecting…').getAttribute('role')).toBe('status');
    const reconnected = await waitFor(() => {
      const socket = sockets.find((candidate) => candidate !== person && candidate.url.includes('/v1/events/person/ws'));
      expect(socket).toBeDefined();
      return socket;
    }, { timeout: 2500 });
    expect(screen.getByRole('button', { name: 'Answer' })).toBe(nextAnswer);
    act(() => { reconnected?.onmessage?.({ data: JSON.stringify(nextSnapshot) }); });
    expect(screen.getByRole('button', { name: 'Answer' })).toBe(nextAnswer);
    expect(screen.queryByText('Reconnecting…')).toBeNull();
    expect(requests.mock.calls.some(([input]) => requestPath(input) === '/v1/calls/current')).toBe(false);
    act(() => { reconnected?.onclose?.({ code: 1008 }); });
    expect(screen.queryByRole('button', { name: 'Answer' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Call Grace' })).toBeNull();
  });

  it('keeps an outgoing ring and sends Cancel over HTTP while the person socket is down', async () => {
    const sockets = socketsOf();
    const { call } = fixture<PrivateCallResponseV1>('private-call-response-v1');
    const idle = fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle');
    const cancelled = { ...fixture<PrivateCallV1>('private-call-v1-cancelled'), role: 'caller' as const };
    const cancel = vi.fn<Handler>((_auth, init) => {
      const body: unknown = typeof init?.body === 'string' ? JSON.parse(init.body) : null;
      expect(init?.method).toBe('POST');
      expect(privateCallActionRequestV1(body)).toEqual([]);
      expect(body).toMatchObject({ revision: call.revision });
      return json({ call: cancelled });
    });
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, id: call.caller_id, capabilities: { dm: true } }),
      '/v1/ws-tickets': socketTicket,
      '/v1/dms/snapshot': () => json({ ...snapshot(), conversations: [conversation()] }),
      '/v1/dms/12/calls': () => json({ calls: [] }),
      [`/v1/calls/${call.id}/cancel`]: cancel,
    });
    render(<App origin={origin} />);
    signIn();
    const row = await screen.findByRole('button', { name: /^Grace/ });
    const person = await waitFor(() => {
      const socket = sockets.find((candidate) => candidate.url.includes('/v1/events/person/ws'));
      if (socket === undefined) throw new Error('Waiting for the person socket');
      return socket;
    });
    fireEvent.click(row);
    const dm = within(await screen.findByRole('region', { name: 'Private call controls' }));
    act(() => { person.onmessage?.({ data: JSON.stringify({ ...idle, call }) }); });
    // The ring is applied once the DM view has taken the snapshot; wait for it
    // rather than read the button in the same tick as the socket message.
    const control = await waitFor(() => dm.getByRole<HTMLButtonElement>('button', { name: 'Cancel' }));
    control.focus();
    act(() => { person.onclose?.({ code: 1006 }); });
    expect(dm.getByText('Reconnecting…').getAttribute('role')).toBe('status');
    expect(dm.getByRole('button', { name: 'Cancel' })).toBe(control);
    expect(document.activeElement).toBe(control);
    expect(control.disabled).toBe(false);
    fireEvent.click(control);
    expect(control.disabled).toBe(true);
    await waitFor(() => { expect(control.disabled).toBe(false); });
    expect(cancel).toHaveBeenCalledOnce();
    expect(dm.queryByRole('alert')).toBeNull();
    expect(dm.getByRole('button', { name: 'Cancel' })).toBe(control);
  });

  it('shows one unavailable result for the server call outcome and DM switch refusal', async () => {
    const sockets = socketsOf();
    vi.stubGlobal('crypto', { getRandomValues: globalThis.crypto.getRandomValues.bind(globalThis.crypto) });
    const unavailable = fixture<PrivateCallResponseV1>('private-call-response-v1-unavailable');
    const invite = vi.fn<() => Response>()
      .mockReturnValueOnce(json(unavailable))
      .mockReturnValueOnce(json({ code: 'dms_off', message: 'Direct messages are disabled' }, 403));
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, id: unavailable.call.caller_id, capabilities: { dm: true } }),
      '/v1/ws-tickets': socketTicket,
      '/v1/dms/snapshot': () => json({ ...snapshot(), conversations: [conversation()] }),
      '/v1/dms/12/calls': (_auth, init) => init?.method === 'POST' ? invite() : json({ calls: [] }),
    });
    render(<App origin={origin} />);
    // Flush the mocked sign-in and person-stream setup before opening the DM.
    await act(() => {
      signIn();
      return Promise.resolve();
    });
    const person = sockets.find((candidate) => candidate.url.includes('/v1/events/person/ws'));
    const { onopen, onmessage } = person ?? {};
    if (!onopen || !onmessage) throw new Error('Person socket is not ready');
    await act(() => {
      onopen();
      fireEvent.click(screen.getByRole('button', { name: /^Grace/ }));
      return Promise.resolve();
    });
    const controls = within(screen.getByRole('region', { name: 'Private call controls' }));
    const call = controls.getByRole<HTMLButtonElement>('button', { name: 'Call Grace' });
    const idle = fixture<PrivateCallSnapshotV1>('private-call-snapshot-v1-idle');
    expect(call.disabled).toBe(true);
    act(() => { onmessage({ data: JSON.stringify(idle) }); });
    expect(call.disabled).toBe(false);

    // Keep the real HTTP path, including the refusal's cloned body reads, but
    // await the action and its final render together.
    const inviteAction = vi.spyOn(PrivateCalls.prototype, 'invite');
    try {
      for (const count of [1, 2]) {
        await act(async () => {
          fireEvent.click(call);
          const action = inviteAction.mock.results[count - 1];
          if (action?.type !== 'return') throw new Error('Call click did not start an invite');
          await action.value;
        });
        expect(invite).toHaveBeenCalledTimes(count);
        expect(call.disabled).toBe(false);
        expect(controls.getByRole('status').textContent).toBe('Call unavailable');
        expect(screen.getAllByText('Call unavailable')).toHaveLength(1);
        expect(screen.queryByText(/disabled|complete the call action/i)).toBeNull();
      }
    } finally {
      inviteAction.mockRestore();
    }
  });

  it.each(denialNotices)('hides a conversation when a DM action returns %s', async (code, reason) => {
    const readSnapshot = vi.fn<Handler>(() => json({ ...snapshot(), conversations: [conversation()] }));
    const hide = vi.fn(() => json({ code, message: 'Refused' }, 403));
    serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, capabilities: { dm: true } }),
      '/v1/channels': () => json({ channels: [] }),
      '/v1/dms/snapshot': readSnapshot,
      '/v1/dms/preferences': () => json({ accept: 'everyone' }),
      '/v1/dms/12': () => json(conversation()),
      '/v1/dms/12/messages?order=desc&limit=50': () => json({ order: 'desc', messages: [] }),
      '/v1/dms/12/state': hide,
    });
    render(<App origin={origin} />);
    signIn();
    expect(await screen.findByRole('button', { name: 'DM contact preferences' })).toBeDefined();
    fireEvent.click(inbox().getByRole('button', { name: /^Grace/ }));
    const draft = await screen.findByRole('textbox', { name: 'Message to Grace' });
    fireEvent.change(draft, { target: { value: 'A private draft' } });
    const earlier = later<Response>();
    readSnapshot.mockReturnValueOnce(earlier.promise);
    await refocus();
    expect(readSnapshot).toHaveBeenCalledTimes(2);
    fireEvent.click(await screen.findByRole('button', { name: 'Hide the conversation with Grace' }));
    await screen.findByText(`Direct messages are unavailable here. ${reason}`);
    expect(hide).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole('region', { name: 'Conversation with Grace' })).toBeNull();
    expect(inbox().queryByRole('list', { name: 'Conversations' })).toBeNull();
    expect(inbox().queryByRole('button', { name: 'DM contact preferences' })).toBeNull();
    await act(async () => {
      earlier.resolve(json({ ...snapshot(), conversations: [conversation()] }));
      await earlier.promise;
    });
    expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();
    await refocus();
    if (code === 'forbidden') {
      expect((await screen.findByRole<HTMLTextAreaElement>('textbox', { name: 'Message to Grace' })).value).toBe('A private draft');
      expect(readSnapshot).toHaveBeenCalledTimes(3);
    } else {
      expect(readSnapshot).toHaveBeenCalledTimes(2);
      expect(screen.queryByRole('textbox', { name: 'Message to Grace' })).toBeNull();
    }
    expect(hide).toHaveBeenCalledTimes(1);
    expect(screen.getByRole('button', { name: 'Settings' })).toBeDefined();
  });

  it.each(denialNotices)('explains an initial inbox %s and checks again only for a passing refusal', async (code, reason) => {
    const readSnapshot = vi.fn(() => json({ code, message: 'Refused' }, 403));
    const requests = serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, capabilities: { dm: true } }),
      '/v1/dms/snapshot': readSnapshot,
    });
    const errors = vi.spyOn(console, 'error');
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    try {
      render(<App origin={origin} />);
      signIn();
      await screen.findByText(`Direct messages are unavailable here. ${reason}`);
      expect(readSnapshot).toHaveBeenCalledTimes(1);
      expect(inbox().queryByRole('button', { name: 'DM contact preferences' })).toBeNull();
      await refocus();
      await act(() => vi.advanceTimersByTimeAsync(45_000));
      const paths = requests.mock.calls.map(([input]) => requestPath(input)).filter((path) => path.startsWith('/v1/dms'));
      expect(new Set(paths)).toEqual(new Set(['/v1/dms/snapshot']));
      if (code === 'forbidden') expect(paths.length).toBeGreaterThan(1);
      else expect(paths).toHaveLength(1);
      expect(inbox().getByText(`Direct messages are unavailable here. ${reason}`)).toBeDefined();
      expect(errors).not.toHaveBeenCalled();
    } finally {
      vi.useRealTimers();
      errors.mockRestore();
    }
  });
});

describe('sign-in', () => {
  it('says Conch and names the server it was served from', () => {
    serve(asMember);
    render(<App origin={origin} />);
    expect(screen.getByRole('heading', { level: 1 }).textContent).toBe('Conch');
    expect(screen.getByText(origin)).toBeDefined();
  });

  // Issue #1084: a page with no stored credential has nothing to ask whoami,
  // and a refused one is a request known to fail, which the browser logs as
  // an error. A stored credential is checked, once.
  it('asks nothing of whoami when no credential is stored', async () => {
    const fetchMock = serve({ ...asMember, '/healthz': healthz('v0.1.0-alpha.1') });
    render(<App origin={origin} />);
    expect(screen.getByLabelText('Credential')).toBeDefined();
    await screen.findByText('v0.1.0-alpha.1');
    await new Promise((r) => setTimeout(r, 20));
    expect(fetchMock.mock.calls.filter(([input]) => input === '/v1/whoami')).toEqual([]);
  });

  it('asks whoami once for a stored credential that is refused, and shows the sign-in page', async () => {
    window.localStorage.setItem('conch.web.token', 'conch_revoked_token_value');
    const fetchMock = serve(asMember);
    render(<App origin={origin} />);
    expect(await screen.findByLabelText('Credential')).toBeDefined();
    await new Promise((r) => setTimeout(r, 20));
    expect(fetchMock.mock.calls.filter(([input]) => input === '/v1/whoami')).toHaveLength(1);
  });

  it('shows the server version from /healthz on the sign-in page and in the lobby', async () => {
    serve({ ...asMember, '/healthz': healthz('v0.1.0-alpha.1') });
    render(<App origin={origin} />);
    expect(await screen.findByText('v0.1.0-alpha.1')).toBeDefined();
    signIn();
    // In the lobby, the version is in Settings (issue #536).
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    expect(await screen.findByText('v0.1.0-alpha.1')).toBeDefined();
  });

  it.each([
    ['does not answer', (): Response => { throw new TypeError('Failed to fetch'); }],
    ['answers with something that is not health', (): Response => json({ status: 'ok' })],
  ])('shows no version when /healthz %s, and sign-in still works', async (_case, handler) => {
    const fetchMock = serve({ ...asMember, '/healthz': handler });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    await screen.findByRole('button', { name: 'Sign out' });
    // Both pages have asked by now; the lobby's request has settled once
    // its settings have rendered, with or without a version.
    await waitFor(() => {
      expect(fetchMock.mock.calls.filter(([input]) => input === '/healthz').length).toBeGreaterThanOrEqual(2);
    });
    await new Promise((r) => setTimeout(r, 0));
    expect(screen.queryByText(/Version/)).toBeNull();
  });

  // Issue #713 (design §3.2): a returning member signs in with a name and a
  // password; the credential field stays, as the advanced way in for
  // operators and scripts, and no password manager is offered it.
  it('signs in with a name and a password, and keeps the credential field apart for operators and scripts', () => {
    serve(asMember);
    render(<App origin={origin} />);
    expect(screen.getByLabelText('Name').getAttribute('autocomplete')).toBe('username');
    expect(screen.getByLabelText('Name').getAttribute('name')).toBe('username');
    const password = screen.getByLabelText('Password');
    expect(password.getAttribute('type')).toBe('password');
    expect(password.getAttribute('autocomplete')).toBe('current-password');
    expect(password.getAttribute('name')).toBe('password');
    expect(password.closest('form')?.method).toBe('post');
    const field = screen.getByLabelText('Credential');
    expect(field.getAttribute('type')).toBe('password');
    expect(field.getAttribute('autocomplete')).toBe('off');
    expect(within(screen.getByRole('region', { name: 'Operators and scripts' })).getByText(/Paste the credential an operator issued/)).toBeDefined();
    // The one text field is the name: nothing else asks for a username.
    expect(screen.queryAllByRole('textbox')).toHaveLength(1);
    expect(screen.getByRole('button', { name: 'Sign in' }).closest('section')?.getAttribute('aria-labelledby')).toBe('password-heading');
  });

  it.each([false, true])('clears the submitted password after a refusal or bounded wait (stalled: %s)', async (stalled) => {
    let answer: (response: Response) => void = () => {
      throw new Error('sign-in request did not start');
    };
    const login = new Promise<Response>((resolve) => {
      answer = resolve;
    });
    const fetchMock = serve({ ...asMember, '/v1/login': () => login });
    render(<App origin={origin} />);
    const name = screen.getByLabelText<HTMLInputElement>('Name');
    const password = screen.getByLabelText<HTMLInputElement>('Password');
    fireEvent.change(name, { target: { value: member.name } });
    fireEvent.change(password, { target: { value: 'password-canary' } });
    const form = password.form;
    if (form === null) throw new Error('password input has no form');
    try {
      if (stalled) vi.useFakeTimers();
      fireEvent.submit(form);
      fireEvent.submit(form);
      expect(new FormData(form).get('password')).toBe('password-canary');
      expect(fetchMock.mock.calls.filter(([path]) => path === '/v1/login')).toHaveLength(1);
      if (stalled) {
        vi.advanceTimersByTime(15_000);
        expect(password.value).toBe('');
        expect(within(form).getByRole('button', { name: 'Checking…' })).toBeTruthy();
      }
    } finally {
      if (stalled) vi.useRealTimers();
    }
    answer(json({ code: 'auth_failed', message: 'refused' }, 401));
    expect(await screen.findByText('The name or password is not right.')).toBeTruthy();
    expect(password.value).toBe('');
    expect(name.value).toBe(member.name);
    expect(document.activeElement).toBe(password);
  });

  it('keeps credential focus when a password refusal arrives after opening the operator disclosure', async () => {
    let finishCheck: () => void = () => {
      throw new Error('sign-in request did not start');
    };
    const pending = new Promise<void>((resolve) => {
      finishCheck = resolve;
    });
    serve({ ...asMember, '/v1/login': async () => {
      await pending;
      return json({ code: 'auth_failed', message: 'refused' }, 401);
    } });
    render(<App origin={origin} />);
    const signIn = within(screen.getByRole('region', { name: 'Sign in' }));
    const password = signIn.getByLabelText<HTMLInputElement>('Password');
    const refusal = 'The name or password is not right.';

    fireEvent.change(signIn.getByLabelText('Name'), { target: { value: member.name } });
    fireEvent.change(password, { target: { value: 'wrong-password' } });
    fireEvent.click(signIn.getByRole('button', { name: 'Sign in' }));
    expect(signIn.getByRole('button', { name: 'Checking…' })).toBeTruthy();

    fireEvent.click(screen.getByText('Operator or script?'));
    const credential = screen.getByLabelText('Credential');
    credential.focus();
    expect(document.activeElement).toBe(credential);
    finishCheck();
    await signIn.findByRole('button', { name: 'Sign in' });

    expect(document.activeElement).toBe(credential);
    expect(screen.queryByText(refusal)).toBeNull();
    expect(password.hasAttribute('aria-describedby')).toBe(false);
    expect(password.value).toBe('');

    fireEvent.change(password, { target: { value: 'still-wrong' } });
    fireEvent.click(signIn.getByRole('button', { name: 'Sign in' }));
    expect((await signIn.findByRole('alert')).textContent).toBe(refusal);
    expect(document.activeElement).toBe(password);
  });

  it('shows the retry wait without moving focus when password sign-in is rate-limited after opening the operator disclosure', async () => {
    let answer: (response: Response) => void = () => {
      throw new Error('sign-in request did not start');
    };
    const login = new Promise<Response>((resolve) => {
      answer = resolve;
    });
    serve({ ...asMember, '/v1/login': () => login });
    render(<App origin={origin} />);
    const signIn = within(screen.getByRole('region', { name: 'Sign in' }));
    const password = signIn.getByLabelText<HTMLInputElement>('Password');

    fireEvent.change(signIn.getByLabelText('Name'), { target: { value: member.name } });
    fireEvent.change(password, { target: { value: 'password-canary' } });
    fireEvent.click(signIn.getByRole('button', { name: 'Sign in' }));
    expect(signIn.getByRole('button', { name: 'Checking…' })).toBeTruthy();

    fireEvent.click(screen.getByText('Operator or script?'));
    const credential = screen.getByLabelText('Credential');
    credential.focus();
    expect(document.activeElement).toBe(credential);
    answer(Response.json({ code: 'rate_limited', message: 'slow down' }, { status: 429, headers: { 'Retry-After': '30' } }));
    await signIn.findByRole('button', { name: 'Sign in' });

    const alert = signIn.getByRole('alert');
    expect(alert.textContent).toBe('Too many tries. Try again in 30 seconds.');
    expect(password.getAttribute('aria-describedby')).toBe(alert.id);
    expect(password.value).toBe('');
    expect(document.activeElement).toBe(credential);
  });

  it('signs a member in to the lobby, stores the token to last (issue #439) and keeps it out of the DOM', async () => {
    serve(asMember);
    const { container } = render(<App origin={origin} />);
    signIn();
    await screen.findByRole('navigation', { name: 'Channels' });
    expect(window.localStorage.getItem('conch.web.token')).toBe(secret);
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
    expect(container.innerHTML).not.toContain(secret);
    expect(window.location.href).not.toContain(secret);
  });

  it("is still signed in when the page is opened again, as after closing the browser", async () => {
    serve(asMember);
    const first = render(<App origin={origin} />);
    signIn();
    await screen.findByRole('navigation', { name: 'Channels' });
    first.unmount();
    // A new page: nothing of the first is left but what it stored.
    render(<App origin={origin} />);
    await screen.findByRole('navigation', { name: 'Channels' });
    expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('ada');
  });

  // F24: operator setup is for operators, so the page folds it behind a closed
  // disclosure; a refused credential opens it, so its answer is read where it
  // is typed.
  it('folds the operator and script section behind a closed disclosure, and opening it shows the credential field', () => {
    serve(asMember);
    const { container } = render(<App origin={origin} />);
    const details = container.querySelector('details.operator-signin');
    if (!(details instanceof HTMLDetailsElement)) throw new Error('no disclosure');
    expect(details.querySelector('summary')?.textContent).toBe('Operator or script?');
    expect(details.open).toBe(false);
    // Everything of operators and scripts is inside it, and nothing else is.
    const section = screen.getByRole('region', { name: 'Operators and scripts' });
    expect(details.contains(section)).toBe(true);
    expect(details.contains(screen.getByLabelText('Credential'))).toBe(true);
    expect(details.contains(screen.getByLabelText('Name'))).toBe(false);
    expect(details.contains(screen.getByRole('button', { name: 'Sign in' }))).toBe(false);
    fireEvent.click(details.querySelector('summary') as HTMLElement);
    expect(details.open).toBe(true);
  });

  it('opens the disclosure for a refused credential', async () => {
    serve(asMember);
    const { container } = render(<App origin={origin} />);
    expect((container.querySelector('details.operator-signin') as HTMLDetailsElement).open).toBe(false);
    signIn('wrong-token');
    await screen.findByText('That credential was not accepted');
    expect((container.querySelector('details.operator-signin') as HTMLDetailsElement).open).toBe(true);
  });

  it('keeps the disclosure open while a retried credential is checked', async () => {
    serve(asMember);
    const { container } = render(<App origin={origin} />);
    const details = container.querySelector('details.operator-signin') as HTMLDetailsElement;
    signIn('wrong-token');
    await screen.findByText('That credential was not accepted');
    expect(details.open).toBe(true);
    // The retry clears the notice while it is checked: the fold stays open.
    signIn('wrong-token');
    expect(details.open).toBe(true);
    await screen.findByText('That credential was not accepted');
    expect(details.open).toBe(true);
  });

  it('shows one line for a refused credential, keeps focus in the field and stores nothing', async () => {
    serve(asMember);
    const { container } = render(<App origin={origin} />);
    signIn('wrong-token');
    const alert = await screen.findByText('That credential was not accepted');
    expect(alert.getAttribute('role')).toBe('alert');
    await waitFor(() => {
      expect(document.activeElement).toBe(screen.getByLabelText('Credential'));
    });
    expect(window.sessionStorage.length).toBe(0);
    expect(container.innerHTML).not.toContain('wrong-token');
  });

  it('says so when the server cannot be reached', async () => {
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('failed'))));
    render(<App origin={origin} />);
    signIn();
    await screen.findByText('Cannot reach the server');
    expect(window.sessionStorage.length).toBe(0);
  });

  // Issue #469: a stored sign-in the page could not check (no answer at
  // load) is not overwritten by signing in; the page offers to forget it,
  // revoking it if the server answers, and then signing in works.
  it('will not sign in over a stored sign-in it could not check, and offers to forget it', async () => {
    window.sessionStorage.setItem('conch.web.token', 'conch_stored_operator');
    vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new TypeError('failed'))));
    render(<App origin={origin} />);
    // The page tries by itself (issue #3810); the form is the person's choice.
    fireEvent.click(await screen.findByRole('button', { name: 'Use another sign-in' }));
    await screen.findByText('Cannot reach the server');
    let revoked: string | null = null;
    serve({
      ...asMember,
      '/v1/credentials/current': (a) => {
        revoked = a;
        return new Response(null, { status: 204 });
      },
    });
    signIn();
    await screen.findByText(/holds another sign-in that could not be checked/);
    expect(window.sessionStorage.getItem('conch.web.token')).toBe('conch_stored_operator');
    expect(window.localStorage.length).toBe(0);
    fireEvent.click(screen.getByRole('button', { name: 'Forget the stored sign-in' }));
    await waitFor(() => {
      expect(revoked).toBe('Bearer conch_stored_operator');
    });
    await waitFor(() => {
      expect(window.sessionStorage.length).toBe(0);
    });
    expect(screen.queryByRole('button', { name: 'Forget the stored sign-in' })).toBeNull();
    signIn();
    await screen.findByRole('navigation', { name: 'Channels' });
    expect(window.localStorage.getItem('conch.web.token')).toBe(secret);
  });

  // #485 review: a credential another tab stored after this page loaded is
  // checked as on load, not offered for forgetting. But the page goes on with
  // it only as the person typed here, or once it was asked to (#3931).
  describe('with a sign-in another tab made since this page loaded', () => {
    const key = 'conch.web.token';
    const typedPassword = 'hunter2 but longer';
    const typedCredential = 'conch_someone_else';
    const withPassword = (name: string) => {
      fireEvent.change(screen.getByLabelText('Name'), { target: { value: name } });
      fireEvent.change(screen.getByLabelText('Password'), { target: { value: typedPassword } });
      fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    };
    const question = () => screen.findByRole('heading', { name: 'This browser is signed in as ada' });
    const lobby = () => screen.findByRole('navigation', { name: 'Channels' });
    // open shows the sign-in page, and only then is ada signed in elsewhere.
    const open = (routes = asMember) => {
      const fetched = serve(routes);
      const { container } = render(<App origin={origin} />);
      window.localStorage.setItem(key, secret);
      return { fetched, container };
    };
    // Nothing typed was sent, or is anywhere on the page or in its storage.
    const expectDropped = ({ fetched, container }: ReturnType<typeof open>) => {
      const sent = JSON.stringify(fetched.mock.calls.map(([input, init]) => [requestPath(input), init?.body, new Headers(init?.headers).get('Authorization')]));
      const fields = [...container.querySelectorAll('input')].map(({ value }) => value);
      const stored = [window.localStorage, window.sessionStorage].flatMap((storage) => Array.from({ length: storage.length }, (_, i) => storage.getItem(storage.key(i) ?? '') ?? ''));
      for (const typed of [typedPassword, typedCredential]) {
        for (const place of [sent, container.innerHTML, ...fields, ...stored]) expect(place).not.toContain(typed);
      }
      expect(sent).not.toContain('/v1/login');
      expect(window.localStorage.getItem(key)).toBe(secret);
    };

    it.each(['ada', '  ada '])('goes straight on as the person whose name was typed (%j)', async (name) => {
      const page = open();
      withPassword(name);
      await lobby();
      expectDropped(page);
    });

    it.each([
      { way: 'another name and a password', act: () => { withPassword('bo'); } },
      // An old database can hold both "ada" and "Ada", and the page can't tell.
      { way: 'other capitals', act: () => { withPassword('Ada'); } },
      { way: 'other capitals with spaces around them', act: () => { withPassword('  ADA '); } },
      { way: 'a look-alike name', act: () => { withPassword('\u0430da'); } },
      { way: 'another person’s credential', act: () => { signIn(typedCredential); } },
      { way: 'the same credential, which is not compared', act: () => { signIn(secret); } },
    ])('asks first after $way, and goes on only when told to', async ({ act: press }) => {
      const page = open();
      press();
      const heading = await question();
      // A second Enter must not answer.
      expect(document.activeElement).toBe(heading);
      expect(screen.queryByRole('navigation', { name: 'Channels' })).toBeNull();
      expect(page.fetched.mock.calls.map(([input]) => requestPath(input))).not.toContain('/v1/channels');
      expect(screen.queryByRole('button', { name: 'Forget the stored sign-in' })).toBeNull();
      expectDropped(page);

      fireEvent.click(screen.getByRole('button', { name: 'Go back' }));
      expect(screen.getByLabelText<HTMLInputElement>('Password').value).toBe('');
      expectDropped(page);
      press();
      await question();
      fireEvent.click(screen.getByRole('button', { name: 'Continue as ada' }));
      await lobby();
      expectDropped(page);
    });

    it('asks again when it is someone else’s by the time the person continues', async () => {
      const bo = { id: 3, kind: 'human', name: 'bo', role: 'member' };
      open({ ...asMember, '/v1/whoami': (a) => json(a === 'Bearer conch_bo' ? bo : member) });
      withPassword('cy');
      await question();
      window.localStorage.setItem(key, 'conch_bo');
      fireEvent.click(screen.getByRole('button', { name: 'Continue as ada' }));
      await screen.findByRole('heading', { name: 'This browser is signed in as bo' });
      expect(screen.queryByRole('navigation', { name: 'Channels' })).toBeNull();
    });

    // The other tab signs ada out and bo in between the question and its
    // answer, which is then a 401 for ada's credential.
    const switched = { '/v1/whoami': (a: string | null) => {
      if (a !== `Bearer ${secret}`) return json({ id: 3, kind: 'human', name: 'bo', role: 'member' });
      window.localStorage.setItem(key, 'conch_bo');
      return json({}, 401);
    } };

    it('asks about the one kept now when the other tab switched accounts meanwhile', async () => {
      open({ ...asMember, ...switched });
      withPassword('cy');
      await screen.findByRole('heading', { name: 'This browser is signed in as bo' });
      expect(screen.queryByText(/no longer valid/)).toBeNull();
      expect(window.localStorage.getItem(key)).toBe('conch_bo');
    });

    it('goes straight on then if it is the person whose name was typed', async () => {
      open({ '/v1/channels': () => json(channels), '/v1/notifications/channels': () => json({ channels: [], limit: 1000 }), ...switched });
      withPassword('bo');
      await lobby();
      expect(window.localStorage.getItem(key)).toBe('conch_bo');
    });

    it('keeps asking who it is while the server is away, and still does not go on as someone else', async () => {
      let away = true;
      open({ ...asMember, '/v1/whoami': () => (away ? Promise.reject(new TypeError('failed')) : json(member)) });
      withPassword('bo');
      const again = await screen.findByRole('button', { name: 'Try again' });
      away = false;
      fireEvent.click(again);
      await question();
    });

    it('leaves an operator’s kept credential where it is until the person goes on', async () => {
      open({ ...asMember, '/v1/whoami': () => json({ ...operator, name: 'ada' }) });
      withPassword('bo');
      await question();
      expect(window.localStorage.getItem(key)).toBe(secret);
      fireEvent.click(screen.getByRole('button', { name: 'Continue as ada' }));
      await screen.findByRole('heading', { name: 'This is an operator credential' });
      // The credential held for the warning is the module's: let go of it.
      fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
      await screen.findByLabelText('Credential');
    });

    it('shows the sign-in page when that sign-in no longer works', async () => {
      open({ ...asMember, '/v1/whoami': () => json({}, 401) });
      withPassword('bo');
      await screen.findByText('Signed out: the credential is no longer valid');
      expect(window.localStorage.getItem(key)).toBeNull();
    });
  });

  it('warns before continuing as an operator and stores nothing until told to', async () => {
    serve({ ...asMember, '/v1/whoami': () => json(operator) });
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('heading', { name: 'This is an operator credential' });
    expect(window.sessionStorage.length).toBe(0);
    fireEvent.click(screen.getByRole('button', { name: 'Continue anyway' }));
    await screen.findByRole('navigation', { name: 'Channels' });
    expect(window.sessionStorage.getItem('conch.web.token')).toBe(secret);
  });

  it('signs out from the operator warning without ever storing the credential', async () => {
    serve({ ...asMember, '/v1/whoami': () => json(operator) });
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('heading', { name: 'This is an operator credential' });
    fireEvent.click(screen.getByRole('button', { name: 'Sign out' }));
    await screen.findByLabelText('Credential');
    expect(window.sessionStorage.length).toBe(0);
  });

  it('warns again, and keeps nothing to last, when an operator credential is found in the lasting place', async () => {
    serve({ ...asMember, '/v1/whoami': () => json(operator) });
    window.localStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByRole('heading', { name: 'This is an operator credential' });
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Continue anyway' }));
    await screen.findByRole('navigation', { name: 'Channels' });
    expect(window.sessionStorage.getItem('conch.web.token')).toBe(secret);
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
  });

  it('picks up a stored credential on reload', async () => {
    serve(asMember);
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await screen.findByRole('navigation', { name: 'Channels' });
  });

  it('returns to sign-in with the expiry line when a stored credential no longer works', async () => {
    serve(asMember);
    window.sessionStorage.setItem('conch.web.token', 'old');
    render(<App origin={origin} />);
    await screen.findByText('Signed out: the credential is no longer valid');
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
  });
});

describe('lobby', () => {
  it('lists the channels, opens the first, and shows the status line', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'general' });
    const list = screen.getByRole('navigation', { name: 'Channels' });
    // Two channels and their ⋯, a voice-less one aside, Browse channels. Find a channel (#1492) and Edit groups (#1493) sit beside the navigation, not in it.
    expect(list.querySelectorAll('button')).toHaveLength(7);
    expect(screen.getByRole('button', { name: 'general' }).getAttribute('aria-current')).toBe('true');
    expect(within(screen.getByRole('region', { name: 'Conversation' })).getByRole('heading', { level: 2 }).textContent).toBe('general');
    const status = screen.getByRole('status', { name: 'Status' });
    expect(status.textContent).toContain('ada');
    expect(status.textContent).toContain(origin);
    expect(status.textContent).toContain('Connected');
    // Nothing outside the voice section joins voice or offers to (issue
    // #596, narrowing #536's "nothing outside it mentions voice"): no control
    // anywhere else is named for joining or for voice. Here conchd has no
    // voice route, so it is not joinable, and it joins nothing by itself.
    const voice = screen.getByRole('region', { name: 'Voice' });
    expect(controlsOutside(voice, /join|voice/i)).toEqual([]);
    // The check sees the strip's own (Join voice, Watch only) when the strip
    // is not left out, so the empty list above means something.
    expect(controlsOutside(document.createElement('div'), /join|voice/i).length).toBeGreaterThan(0);
    expect(voice.textContent).toMatch(/^Not in voice/);
    expect(within(voice).getByRole('button', { name: 'Join voice in #general' }).hasAttribute('disabled')).toBe(true);
  });

  it('shows in the list how many are in each channel\'s voice and who, from one socket, and only the strip offers to join (issues #596, #1103)', async () => {
    const sockets = socketsOf();
    // ops's members, read once for the names of the people in its voice
    // (issue #1103); the viewer, ada (2), is named without a read.
    const opsMembers = { members: [member, { principal_id: 5, name: 'eve', kind: 'human', created_at }, { principal_id: 6, name: 'fay', kind: 'human', created_at }].map((p) => ('principal_id' in p ? p : { principal_id: p.id, name: p.name, kind: p.kind, created_at })) };
    const fetchMock = serve({
      ...asMember,
      '/v1/ws-tickets': () => json({ ticket: ticketValue, expires_at: created_at }, 201),
      '/v1/channels/ops/members': () => json(opsMembers),
    });
    render(<App origin={origin} />);
    signIn();
    const voice = await screen.findByRole('region', { name: 'Voice' });
    const occupancy = await waitFor(() => {
      const found = sockets.filter((s) => new URL(s.url).pathname === '/v1/voice/occupancy/ws');
      expect(found).toHaveLength(1);
      return found[0] as FakeSocket;
    });
    // The viewer's, not a channel's: it names none.
    expect(new URL(occupancy.url).searchParams.get('channel')).toBeNull();
    act(() => {
      occupancy.onopen?.();
      occupancy.onmessage?.({
        data: JSON.stringify({
          schema: 'conch.voice_occupancy.v1',
          configured: true,
          available: true,
          channels: [
            { channel_id: 1, in_voice: 1, principal_ids: [2] },
            { channel_id: 2, in_voice: 3, principal_ids: [2, 5, 6] },
            { channel_id: 3, in_voice: 0, principal_ids: [] },
          ],
        }),
      });
    });
    const list = screen.getByRole('navigation', { name: 'Channels' });
    // The marks are text in the list, beside the buttons, which keep their names.
    expect(await within(list).findByRole('img', { name: '3 in voice' })).toBeDefined();
    expect(within(list).getByRole('img', { name: '1 in voice' })).toBeDefined();
    expect(within(list).queryAllByRole('img', { name: /in voice/ })).toHaveLength(2);
    expect(list.textContent).toContain('3');
    expect(screen.getByRole('button', { name: 'ops' }).textContent).toBe('ops');
    // Who is there, by name, nested under each channel (issue #1103): the
    // viewer by their own name, and ops's people once its members have been read.
    const inOps = within(list).getByRole('list', { name: 'In voice in #ops' });
    await waitFor(() => {
      expect(within(inOps).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['ada', 'eve', 'fay']);
    });
    expect(within(within(list).getByRole('list', { name: 'In voice in #general' })).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['ada']);
    expect(within(list).queryByRole('list', { name: 'In voice in #dev' })).toBeNull();
    // One read of ops's members for the names, and none of dev's (nobody
    // there); general's is the page's own, for the channel on screen.
    const membersReads = () => fetchMock.mock.calls.map(([input]) => (typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url)).filter((p) => /^\/v1\/channels\/[^/]+\/members(\?|$)/.test(p));
    expect(membersReads().filter((p) => !p.startsWith('/v1/channels/general/members'))).toEqual(['/v1/channels/ops/members?channel_id=2']);
    // Still nothing outside the strip offers to join, or names voice.
    expect(controlsOutside(voice, /join|voice/i)).toEqual([]);
    // A name opens the channel, and nothing more.
    fireEvent.click(within(inOps).getByRole('button', { name: 'eve' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'ops' }).getAttribute('aria-current')).toBe('true');
    });
    fireEvent.click(screen.getByRole('button', { name: 'general' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'general' }).getAttribute('aria-current')).toBe('true');
    });

    // The strip, not in voice, says where the others are, and opens it.
    expect(voice.querySelector('.voice-elsewhere')?.textContent).toBe('3 in voice in #ops Open #ops');
    fireEvent.click(within(voice).getByRole('button', { name: 'Open #ops' }));
    await waitFor(() => {
      expect(screen.getByRole('button', { name: 'ops' }).getAttribute('aria-current')).toBe('true');
    });
    // Opening is all it did: no voice session was asked for, and the strip
    // still offers Join voice, now for the channel on screen.
    expect(within(voice).getByRole('button', { name: 'Join voice in #ops' })).toBeDefined();
    expect(voice.querySelector('.voice-elsewhere')?.textContent).toBe('1 in voice in #general Open #general');
    const asked = fetchMock.mock.calls.map(([input]) => (typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url));
    expect(asked.filter((p) => p.includes('/voice/session'))).toEqual([]);
    // The one occupancy socket is the page's, whatever channel is open.
    expect(sockets.filter((s) => new URL(s.url).pathname === '/v1/voice/occupancy/ws')).toEqual([occupancy]);
  });

  it('says voice is not set up when the server has no LiveKit, and offers no join', async () => {
    const presence = { schema: 'conch.voice_presence.v2', channel_id: 1, configured: false, available: false, rooms: [] };
    const sockets = socketsOf();
    serve({
      ...asMember,
      '/v1/ws-tickets': () => json({ ticket: ticketValue, expires_at: created_at }, 201),
      // A server older than presence v3 refuses the probe, so the page opens v2.
      '/v1/channels/general/voice?schema=conch.voice_presence.v3': () =>
        json({ code: 'invalid_request', message: 'schema must name a presence document this server serves, given once' }, 400),
    });
    render(<App origin={origin} />);
    signIn();
    const voice = await screen.findByRole('region', { name: 'Voice' });
    // The presence socket says so, as conchd without LiveKit does on connect.
    const socket = await waitFor(() => {
      const found = sockets.find((s) => new URL(s.url).pathname === '/v1/voice/ws');
      expect(found).toBeDefined();
      return found as FakeSocket;
    });
    expect(new URL(socket.url).searchParams.get('channel')).toBe('general');
    act(() => {
      socket.onopen?.();
      socket.onmessage?.({ data: JSON.stringify(presence) });
    });
    await waitFor(() => {
      expect(voice.textContent).toContain('Voice is not set up on this server');
    });
    expect(within(voice).queryByRole('button')).toBeNull();
  });

  it.each([
    ['a person whose access has no voice', { ...member, voice_allowed: false }],
    ['an agent', { id: 9, kind: 'agent', name: 'bot', role: 'member' }],
  ])('asks nothing of voice for %s', async (_who, principal) => {
    const sockets = socketsOf();
    const fetchMock = serve({
      '/v1/whoami': () => json(principal),
      '/v1/channels': () => json(channels),
      '/v1/ws-tickets': () => json({ ticket: ticketValue, expires_at: created_at }, 201),
    });
    render(<App origin={origin} />);
    signIn();
    const voice = await screen.findByRole('region', { name: 'Voice' });
    await waitFor(() => {
      expect(voice.textContent).toContain('Your account does not include voice. Ask whoever invited you.');
    });
    expect(within(voice).queryByRole('button')).toBeNull();
    // No voice route is asked for, by fetch or by socket, then or later.
    await act(async () => {
      await new Promise((r) => setTimeout(r, 50));
    });
    const asked = fetchMock.mock.calls.map(([input]) => (typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url));
    expect(asked.filter((p) => p.includes('/voice'))).toEqual([]);
    expect(sockets.filter((s) => new URL(s.url).pathname.includes('voice'))).toEqual([]);
  });

  it('shows Connecting while the channels load', async () => {
    serve({ ...asMember, '/v1/channels': () => new Promise<Response>(() => undefined) });
    render(<App origin={origin} />);
    signIn();
    await screen.findByText('Loading channels…');
    // The status follows in the effect after the first render; waited for, not raced.
    await waitFor(() => {
      expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('Connecting');
    });
  });

  it('opens the channel named by the hash', async () => {
    serve(asMember);
    window.location.hash = '#/c/ops';
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'general' });
    expect(screen.getByRole('button', { name: 'ops' }).getAttribute('aria-current')).toBe('true');
  });

  it('opens the channel last open in this tab when the hash names none', async () => {
    serve(asMember);
    window.sessionStorage.setItem('conch.web.lastChannel', 'dev');
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'dev' });
    expect(screen.getByRole('button', { name: 'dev' }).getAttribute('aria-current')).toBe('true');
  });

  it('says what to do when there are no channels', async () => {
    serve({ ...asMember, '/v1/channels': () => json({ channels: [] }) });
    render(<App origin={origin} />);
    signIn();
    await screen.findByText('No channels yet');
    expect(screen.getByRole('region', { name: 'Conversation' }).textContent).toBe('');
  });

  it('has a collapsible Members panel, empty for now', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    const toggle = await screen.findByRole('button', { name: 'Members' });
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    fireEvent.click(toggle);
    expect(toggle.getAttribute('aria-expanded')).toBe('false');
    expect(screen.queryByRole('region', { name: 'Members list' })).toBeNull();
  });

  it('moves with the arrow keys and opens with Enter', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    const general = await screen.findByRole('button', { name: 'general' });
    general.focus();
    fireEvent.keyDown(general, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'ops' }));
    fireEvent.keyDown(document.activeElement as Element, { key: 'End' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'dev' }));
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowDown' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'dev' }));
    fireEvent.keyDown(document.activeElement as Element, { key: 'ArrowUp' });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'ops' }));
    // A button's Enter is a click.
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    expect(within(screen.getByRole('region', { name: 'Conversation' })).getByRole('heading', { level: 2 }).textContent).toBe('ops');
    expect(window.location.hash).toBe('#/c/ops');
  });

  it('keeps one channel button in the tab order', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'general' });
    const stops = screen.getAllByRole('button').filter((b) => b.tabIndex === 0 && b.closest('.channel-list') && b.getAttribute('aria-haspopup') === null);
    expect(stops).toHaveLength(1);
  });

  it('gives every button and region an accessible name', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'general' });
    for (const button of screen.getAllByRole('button')) {
      expect(button.textContent.trim()).not.toBe('');
    }
    expect(screen.getByRole('complementary', { name: 'Members panel' })).toBeDefined();
  });

  it('signs out by revoking the credential on the server, and returns to sign-in with it forgotten (issue #439)', async () => {
    const fetchMock = serve({ ...asMember, '/v1/credentials/current': (a) => new Response(null, { status: a === `Bearer ${secret}` ? 204 : 401 }) });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const out = await screen.findByRole('button', { name: 'Sign out' });
    expect(out.getAttribute('aria-describedby')).toBe('signout-note');
    expect(document.getElementById('signout-note')?.textContent).toContain('Sign out ends this sign-in');
    fireEvent.click(out);
    // Sign out asks first (issue #493).
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    const revoke = fetchMock.mock.calls.find(([input]) => input === '/v1/credentials/current');
    expect(revoke?.[1]?.method).toBe('DELETE');
    expect(screen.getByRole('alert').textContent).toBe('');
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
  });

  it('forgets the file names recorded in a session when it ends, so none matches the next one', async () => {
    serve({ ...asMember, '/v1/credentials/current': () => new Response(null, { status: 204 }) });
    forgetFileNames();
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const stored = `${SPOILER_FILE_PREFIX}trip, day 1.png`;
    const sent = { body: stored, payload: { schema: 'conch.file_attachment.v1', data: { file_ids: [1] } } };
    // Named in the session, the whole body is one name; unknown, it splits in two parts for one file.
    rememberFileName(1, stored);
    expect(attachmentNames(sent)).toEqual([stored]);
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await screen.findByLabelText('Credential');
    expect(attachmentNames(sent)).toBeNull();
  });

  // Issue #645: revoking the credential ends its sessions, so a session end
  // sent alongside it can arrive second and be answered 404. Sign out waits
  // for the session's end to be answered before it revokes.
  it('ends its own session, and waits for the answer, before it revokes the credential', async () => {
    const order: string[] = [];
    let answerEnd: () => void = () => undefined;
    const endAnswered = new Promise<void>((resolve) => {
      answerEnd = resolve;
    });
    const fetchMock = vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const path = typeof input === 'string' ? input : input instanceof URL ? input.pathname : input.url;
      const method = init?.method ?? 'GET';
      if (path === '/v1/sessions' && method === 'POST') {
        return Promise.resolve(
          json(
            {
              schema: 'conch.session.v1',
              id: 9,
              principal_id: 2,
              kind: 'human',
              name: 'ada',
              client: 'browser',
              state: 'online',
              status: 'online',
              started_at: created_at,
              last_seen_at: created_at,
              interventions: [],
              outcome_unknown: false,
            },
            201,
          ),
        );
      }
      if (path === '/v1/sessions/9' && method === 'DELETE') {
        order.push('end session');
        return endAnswered.then(() => {
          order.push('session end answered');
          return new Response(null, { status: 204 });
        });
      }
      if (path === '/v1/credentials/current' && method === 'DELETE') {
        order.push('revoke');
        return Promise.resolve(new Response(null, { status: 204 }));
      }
      const handler = asMember[path];
      return Promise.resolve(handler ? handler(new Headers(init?.headers).get('Authorization')) : json({}, 404));
    });
    vi.stubGlobal('fetch', fetchMock);
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    await waitFor(() => {
      expect(fetchMock.mock.calls.some(([input, init]) => input === '/v1/sessions' && init?.method === 'POST')).toBe(true);
    });
    await act(async () => {});
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await waitFor(() => {
      expect(order).toEqual(['end session']);
    });
    // Held: the revoke must not have gone out while the end is unanswered.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 20));
    });
    expect(order).toEqual(['end session']);
    answerEnd();
    await screen.findByLabelText('Credential');
    expect(order).toEqual(['end session', 'session end answered', 'revoke']);
  });

  it('signs out here even when the server cannot be told, and says so', async () => {
    serve({
      ...asMember,
      '/v1/credentials/current': () => {
        throw new TypeError('Failed to fetch');
      },
    });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out' }));
    // Sign out asks first (issue #493).
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out' }));
    await screen.findByText(/^Signed out in this browser, but the server could not be told/);
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
  });

  it('signs out everywhere: every credential revoked, then back to sign-in', async () => {
    const fetchMock = serve({ ...asMember, '/v1/principals/2/credentials/revoke-all': () => json({ revoked: 2 }) });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const signOut = within(screen.getByRole('region', { name: 'Sign out' }));
    const everywhere = signOut.getByRole('button', { name: 'Sign out everywhere' });
    expect(everywhere.classList.contains('danger')).toBe(true);
    expect(signOut.getByRole('button', { name: 'Sign out' }).classList.contains('danger')).toBe(false);
    fireEvent.click(everywhere);
    // Sign out everywhere asks first (issue #493).
    const confirmation = signOut.getByRole('group', { name: /^Sign out on every device/ });
    fireEvent.click(within(confirmation).getByRole('button', { name: 'Yes, sign out everywhere' }));
    await screen.findByText('Signed out everywhere: every sign-in of yours has ended');
    const call = fetchMock.mock.calls.find(([input]) => input === '/v1/principals/2/credentials/revoke-all');
    expect(call?.[1]?.method).toBe('POST');
    expect(window.localStorage.getItem('conch.web.token')).toBeNull();
  });

  it('signs out everywhere: no draft of the person stays readable in the tab (issue #1039)', async () => {
    serve({ ...asMember, '/v1/principals/2/credentials/revoke-all': () => json({ revoked: 2 }) });
    window.sessionStorage.setItem('conch.web.drafts', JSON.stringify({ principal: 2, drafts: { '7': 'a private draft' }, edits: {} }));
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out everywhere' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out everywhere' }));
    await screen.findByText('Signed out everywhere: every sign-in of yours has ended');
    expect(JSON.stringify(Object.entries(window.sessionStorage))).not.toContain('a private draft');
    expect(window.sessionStorage.getItem('conch.web.drafts')).toBeNull();
  });

  it.each([
    ['cannot be reached', (): Response => { throw new TypeError('Failed to fetch'); }, /the server cannot be reached/],
    ['refuses the last operator', () => json({ code: 'last_operator', message: 'no' }, 409), /the only operator who can sign in/],
  ])('stays signed in, and says so, when sign out everywhere %s', async (_case, handler, line) => {
    serve({ ...asMember, '/v1/principals/2/credentials/revoke-all': handler });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Sign out everywhere' }));
    // Sign out everywhere asks first (issue #493).
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, sign out everywhere' }));
    const alert = await screen.findByText(line);
    expect(alert.getAttribute('role')).toBe('alert');
    expect(screen.getByRole('navigation', { name: 'Channels' })).toBeDefined();
    expect(window.localStorage.getItem('conch.web.token')).toBe(secret);
  });

  it('is signed out when another tab signs the shared credential out', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('navigation', { name: 'Channels' });
    // The listener is attached by an effect after the lobby renders; on a
    // busy machine the lobby can be on screen first (#465). Let it attach.
    await act(async () => {});
    // What the browser does in this tab when another one signs out.
    act(() => {
      window.localStorage.removeItem('conch.web.token');
      window.dispatchEvent(new StorageEvent('storage', { key: 'conch.web.token', oldValue: secret, newValue: null, storageArea: window.localStorage }));
    });
    await screen.findByText('Signed out in another tab');
    expect(screen.getByLabelText('Credential')).toBeDefined();
  });

  it('returns to sign-in with the expiry line on a 401 mid-session', async () => {
    let calls = 0;
    serve({
      ...asMember,
      '/v1/channels': () => {
        calls++;
        return json({}, 401);
      },
    });
    render(<App origin={origin} />);
    signIn();
    await screen.findByText('Signed out: the credential is no longer valid');
    expect(calls).toBe(1);
    expect(window.sessionStorage.getItem('conch.web.token')).toBeNull();
  });

  it('shows Reconnecting and offers a retry when the channel list cannot be reached', async () => {
    let up = false;
    serve({
      ...asMember,
      '/v1/channels': (a) => {
        if (!up) throw new TypeError('network');
        return a === `Bearer ${secret}` ? json(channels) : json({}, 401);
      },
    });
    render(<App origin={origin} />);
    signIn();
    await screen.findByRole('button', { name: 'Try again' });
    expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('Reconnecting');
    up = true;
    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
      await Promise.resolve();
    });
    await screen.findByRole('button', { name: 'general' });
    expect(screen.getByRole('status', { name: 'Status' }).textContent).toContain('Connected');
  });

  it.each([
    ['owner', { ...operator, owner: true }, [], 'You are the owner.'],
    ['operator', operator, [], 'You are an operator. Only the owner changes roles or acts on the owner.'],
    ['manager', member, ['general', 'ops'], 'You manage #general and #ops.'],
    ['member', member, [], 'You are a member.'],
    [
      'guest',
      {
        id: 12,
        kind: 'human',
        name: 'guest-a7k4m2q9x3h5t8wz',
        role: 'member',
        identity_class: 'guest',
        guest: {
          state: 'active',
          origin: 'address',
          handle: 'guest-a7k4m2q9x3h5t8wz',
          tag: 'a7k4',
          started_at: created_at,
          expires_at: '2099-10-22T12:00:00.000Z',
          idle_expires_at: '2099-10-21T14:00:00.000Z',
          can_convert: true,
        },
      },
      [],
      'You are a guest; a visit cannot hold any right.',
    ],
  ])('states the caller\'s standing as %s in Your role', async (_standing: string, who: Record<string, unknown>, managed: readonly string[], line: string) => {
    window.sessionStorage.setItem('conch.web.token', secret);
    serve({
      '/v1/whoami': () => json(who),
      '/v1/channels': () => json({ channels: channels.channels.map((channel) => ({ ...channel, manages: managed.includes(channel.name) })) }),
    });
    render(<App origin={origin} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Settings' }));
    const account = screen.getByRole('region', { name: 'Account' });
    expect(within(account).getByRole('heading', { name: 'Your role' })).toBeDefined();
    expect(within(account).getByText(line)).toBeDefined();
  });
});

describe('inviting from a channel', () => {
  const rows = [
    { id: 1, name: 'general', created_at, visibility: 'public', default: true },
    { id: 2, name: 'ops', created_at, visibility: 'public' },
    { id: 3, name: 'dev', created_at, visibility: 'private', manages: true },
    { id: 4, name: 'design', created_at, visibility: 'private' },
  ];
  const memberInvite = {
    id: 7,
    kind: 'member',
    created_by: member.id,
    created_by_name: member.name,
    created_at,
    uses: 0,
    joiners: 0,
    credential_lifetime_seconds: 7776000,
  };
  const scope = "This is a server member invite. New members start in the server's default channels.";

  async function openFrom(name: string) {
    const fetchMock = serve({
      ...asMember,
      '/v1/whoami': () => json({ ...member, may_invite: true }),
      '/v1/channels': () => json({ channels: rows }),
      '/v2/invites': (_auth, init) => init?.method === 'POST'
        ? json({ invite: memberInvite, code: `conch_inv_${'N'.repeat(43)}` }, 201)
        : json({ invites: [] }),
    });
    render(<App origin={origin} />);
    signIn();
    fireEvent.click(await screen.findByRole('button', { name: `Actions for ${name}` }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Invite people' }));
    return { panel: within(screen.getByRole('region', { name: 'Invites' })), fetchMock };
  }

  it.each([
    ['general', '#general is currently a default channel.'],
    ['ops', 'After they join the server, they can find #ops under Browse channels and join it there.'],
    ['dev', 'After they join the server, open #dev and use Add by name in the Members panel.'],
    ['design', 'After they join the server, ask a channel manager or operator to add them to #design.'],
  ])('explains access from #%s and creates a server member link', async (name, step) => {
    const { panel, fetchMock } = await openFrom(name);
    expect(panel.getByText(scope)).toBeDefined();
    expect(panel.getByText(step)).toBeDefined();

    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    await panel.findByRole('button', { name: 'Copy link' });
    expect(panel.getByText(step)).toBeDefined();
    const posts = fetchMock.mock.calls.filter(([path, init]) => path === '/v2/invites' && init?.method === 'POST');
    expect(posts.map(([, init]) => init?.body)).toEqual([JSON.stringify({ kind: 'member' })]);
  });

  // The invite panel is painted over the page, as the Members drawer is below
  // the wide breakpoint: it is hidden while the drawer is up, not closed, so
  // the link just made, which is shown only once, is there when the drawer goes.
  it('keeps the link it just made while the Members drawer is over the page', async () => {
    windowOf(false);
    const { panel } = await openFrom('dev');
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    const link = await panel.findByLabelText<HTMLInputElement>('Invite link');
    const url = link.value;
    expect(url).toContain('conch_inv_');
    fireEvent.click(screen.getByRole('button', { name: 'Members' }));
    const members = screen.getByRole('region', { name: 'Members list' });
    expect(document.getElementById('invites-body')?.hasAttribute('hidden')).toBe(true);
    fireEvent.keyDown(members, { key: 'Escape' });
    expect(document.getElementById('invites-body')?.hasAttribute('hidden')).toBe(false);
    expect(panel.getByLabelText<HTMLInputElement>('Invite link').value).toBe(url);
  });

  it('opens the generic panel after closing a channel invite', async () => {
    const { panel } = await openFrom('dev');
    expect(panel.getByText(scope)).toBeDefined();
    fireEvent.keyDown(panel.getByRole('button', { name: 'Make link' }), { key: 'Escape' });
    fireEvent.click(panel.getByRole('button', { name: 'Invite someone' }));
    expect(panel.queryByText(scope)).toBeNull();
    expect(panel.getByRole('button', { name: 'Make link' })).toBeDefined();
  });
});

// Issue #2910 (ADR-014 O5): opened from a channel, a holder of manage_channels
// who is in it may land the people a link brings in that channel. A channel
// manager or a member is shown the panel as before.
describe('inviting into a channel', () => {
  const rows = [
    { id: 1, name: 'general', created_at, visibility: 'public', default: true },
    { id: 2, name: 'ops', created_at, visibility: 'public' },
    { id: 3, name: 'dev', created_at, visibility: 'private', manages: true },
    { id: 4, name: 'russia', created_at, visibility: 'private' },
  ];
  const holder = { ...operator, may_invite: true, permissions: ['make_member_links', 'manage_members', 'manage_channels'] };
  const linkOf = (by: number) => ({
    id: 7,
    kind: 'member',
    created_by: by,
    created_by_name: 'nick',
    created_at,
    uses: 0,
    joiners: 0,
    credential_lifetime_seconds: 7776000,
  });
  const option = (name: string) => `Also add them to #${name}`;

  async function openFrom(
    who: Record<string, unknown>,
    name: string,
    made: () => Response = () => json({ invite: linkOf(Number(who.id)), code: `conch_inv_${'N'.repeat(43)}` }, 201),
    listed: readonly unknown[] = [],
  ) {
    const fetchMock = serve({
      ...asMember,
      '/v1/whoami': () => json(who),
      '/v1/channels': () => json({ channels: rows }),
      '/v2/invites': (_auth, init) => (init?.method === 'POST' ? made() : json({ invites: listed })),
    });
    render(<App origin={origin} />);
    signIn();
    // A credential is a script's: an operator's is warned of first.
    if (who.role === 'operator') fireEvent.click(await screen.findByRole('button', { name: 'Continue anyway' }));
    fireEvent.click(await screen.findByRole('button', { name: `Actions for ${name}` }));
    fireEvent.click(screen.getByRole('menuitem', { name: 'Invite people' }));
    const panel = within(screen.getByRole('region', { name: 'Invites' }));
    const posts = () =>
      fetchMock.mock.calls
        .filter(([path, init]) => path === '/v2/invites' && init?.method === 'POST')
        .map(([, init]) => (typeof init?.body === 'string' ? (JSON.parse(init.body) as unknown) : undefined));
    return { panel, posts };
  }

  it.each([
    ['russia', true],
    ['dev', true],
    ['ops', false],
    ['general', false],
  ])('offers a holder of manage_channels the option from #%s, on by default only for a private channel', async (name, on) => {
    const { panel } = await openFrom(holder, name);
    expect(panel.getByRole<HTMLInputElement>('checkbox', { name: option(name) }).checked).toBe(on);
  });

  it.each([
    ['a member', { ...member, may_invite: true }, 'russia'],
    ['a channel manager', { ...member, may_invite: true, permissions: ['make_member_links'] }, 'dev'],
    ['an operator without manage_channels', { ...holder, permissions: ['make_member_links', 'manage_members'] }, 'russia'],
  ])('never offers %s the option, and keeps the step after they join', async (_who, who, name) => {
    const { panel, posts } = await openFrom(who, name);
    expect(panel.queryByRole('checkbox', { name: option(name) })).toBeNull();
    expect(panel.getByText("This is a server member invite. New members start in the server's default channels.")).toBeDefined();
    expect(panel.getByText(new RegExp(`^After they join the server, .*#${name}`))).toBeDefined();
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    await panel.findByRole('button', { name: 'Copy link' });
    expect(posts()).toHaveLength(1);
    expect(posts()[0]).not.toHaveProperty('landing_channels');
  });

  it('lands the link in the channel, says so, and asks the operator for a password', async () => {
    const { panel, posts } = await openFrom(holder, 'russia');
    expect(panel.getByText('People who use this link join the server and #russia. They start there instead of in the default channels.')).toBeDefined();
    expect(panel.queryByText(/After they join the server/)).toBeNull();
    expect(panel.getByText('A link that adds people to a channel asks for your password first.')).toBeDefined();
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    await panel.findByRole('button', { name: 'Copy link' });
    expect(posts()).toEqual([{ kind: 'member', max_uses: 5, landing_channels: ['russia'] }]);
  });

  it('makes a plain member link once the option is turned off', async () => {
    const { panel, posts } = await openFrom(holder, 'russia');
    fireEvent.click(panel.getByRole('checkbox', { name: option('russia') }));
    expect(panel.getByText("This is a server member invite. New members start in the server's default channels.")).toBeDefined();
    expect(panel.getByText('After they join the server, open #russia and use Add by name in the Members panel.')).toBeDefined();
    expect(panel.queryByText('A link that adds people to a channel asks for your password first.')).toBeNull();
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    await panel.findByRole('button', { name: 'Copy link' });
    expect(posts()).toEqual([{ kind: 'member', max_uses: 5 }]);
  });

  it('sends a public channel when the option is turned on', async () => {
    const { panel, posts } = await openFrom(holder, 'ops');
    fireEvent.click(panel.getByRole('checkbox', { name: option('ops') }));
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    await panel.findByRole('button', { name: 'Copy link' });
    expect(posts()).toEqual([{ kind: 'member', max_uses: 5, landing_channels: ['ops'] }]);
  });

  it('is not offered from the plain Invite someone button', async () => {
    const { panel } = await openFrom(holder, 'russia');
    fireEvent.keyDown(panel.getByRole('button', { name: 'Make link' }), { key: 'Escape' });
    fireEvent.click(panel.getByRole('button', { name: 'Invite someone' }));
    expect(panel.queryByRole('checkbox', { name: /Also add them to/ })).toBeNull();
  });

  const hostile = '<b>server text</b>';
  it.each([
    ['invite_grant_exceeds_inviter', 403, 'Only someone who may manage channels can make a link that adds people to a channel.'],
    ['channel_not_found', 404, 'One of those channels does not exist any more.'],
    ['channel_archived', 409, 'That channel is archived. Restore it first, or make the link without it.'],
  ])('says a %s refusal in its own words', async (code, status, line) => {
    const { panel } = await openFrom(holder, 'russia', () => json({ code, message: hostile }, status));
    fireEvent.click(panel.getByRole('button', { name: 'Make link' }));
    expect(await panel.findByText(line)).toBeDefined();
    expect(panel.queryByText(hostile)).toBeNull();
  });

  it('lists the channels each link adds people to', async () => {
    const { panel } = await openFrom(holder, 'russia', undefined, [
      { ...linkOf(holder.id), id: 8, landing_channels: [{ id: 4, name: 'russia' }] },
      { ...linkOf(holder.id), id: 9, landing_channels: [{ id: 3, name: 'dev' }], other_channels: 2 },
      { ...linkOf(holder.id), id: 10 },
      { ...linkOf(holder.id), id: 11, legacy: true, channels: [{ id: 2, name: 'ops' }], other_channels: 1 },
      { ...linkOf(holder.id), id: 12, other_channels: 1 },
    ]);
    const list = within(await panel.findByRole('list', { name: 'Your links' }));
    const items = list.getAllByRole('listitem');
    expect(items).toHaveLength(5);
    expect(items[0]?.textContent).toContain('adds them to #russia');
    expect(items[1]?.textContent).toContain('adds them to #dev and 2 other channels');
    expect(items[2]?.textContent).not.toContain('adds them to');
    // A legacy invite's channels are granted beside the defaults, and the
    // count of those the reader may not see is said with them.
    expect(items[3]?.textContent).toContain('also adds them to #ops and 1 other channel');
    expect(items[4]?.textContent).toContain('adds them to 1 other channel');
  });
});

// Issue #590 (F20): arriving in the lobby puts focus on the open channel's
// heading, so the next Tab starts there and not at the top of the page. Only
// arriving does: opening another channel leaves focus where it is.
describe('focus on arriving', () => {
  const heading = (name: string) => within(screen.getByRole('region', { name: 'Conversation' })).getByRole('heading', { level: 2, name });

  it('goes to the heading after signing in from the keyboard, and stays put on a channel switch', async () => {
    serve(asMember);
    render(<App origin={origin} />);
    const field = screen.getByLabelText('Credential');
    field.focus();
    fireEvent.change(field, { target: { value: secret } });
    // Enter in the field submits its form.
    fireEvent.submit(field);
    await waitFor(() => {
      expect(document.activeElement).toBe(heading('general'));
    });
    expect(document.activeElement?.getAttribute('tabindex')).toBe('-1');

    const ops = screen.getByRole('button', { name: 'ops' });
    ops.focus();
    fireEvent.click(ops);
    await screen.findByRole('heading', { level: 2, name: 'ops' });
    await act(async () => {});
    expect(document.activeElement).toBe(ops);
  });

  it('goes to the heading when a stored sign-in is restored on reload', async () => {
    serve(asMember);
    window.sessionStorage.setItem('conch.web.token', secret);
    render(<App origin={origin} />);
    await waitFor(() => {
      expect(document.activeElement).toBe(heading('general'));
    });
  });

  it('is left alone when it is already somewhere on arriving', async () => {
    serve(asMember);
    window.sessionStorage.setItem('conch.web.token', secret);
    const elsewhere = document.createElement('button');
    document.body.append(elsewhere);
    elsewhere.focus();
    render(<App origin={origin} />);
    await screen.findByRole('heading', { level: 2, name: 'general' });
    await act(async () => {});
    expect(document.activeElement).toBe(elsewhere);
    elsewhere.remove();
  });
});
