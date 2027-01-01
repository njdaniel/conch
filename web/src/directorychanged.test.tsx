// The community follows the server (issue #993, community-model §13.6):
// conch.directory_changed.v1 carries nothing, and the page reads the directory
// again and replaces what it holds, against a fake conchd (fetch) and a fake
// WebSocket. No network, no browser.
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from './App';
import { parseEventFrame } from './agents/frames';
import * as image from './image';
import { clearAvatars } from './useAvatar';
import { directoryCoalesce } from './useDirectoryChanged';

const origin = 'http://127.0.0.1:8080';
const secret = 'conch_secret_token_value';
const ticketValue = 'conch_wst_TICKETTICKETTICKETTICKETTICKETTICKETTICKET';
const at = '2026-10-14T10:42:00Z';
const frame = { schema: 'conch.directory_changed.v1' };
const general = { id: 7, name: 'general', created_at: at };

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
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status });
const person = (id: number, name: string) => ({ id, kind: 'human', name, role: 'member', created_at: at });
const member = (id: number, name: string) => ({ principal_id: id, created_at: at, name, kind: 'human' });
const agent = { id: 4, kind: 'agent', name: 'builder', created_at: at };
const manifest = {
  manifest: {
    schema: 'conch.agent_manifest.v1',
    principal_id: 4,
    display_name: 'builder',
    tier: 'A',
    permissions: ['manage_members'],
    created_at: at,
    updated_at: at,
  },
};

interface Server {
  directory: unknown[];
  directoryGets: number;
  manifestGranted: boolean;
  manifestGets: number;
  members: unknown[];
  scope: 'everyone' | 'shared_channels';
  channels: { readonly id: number; readonly name: string; readonly created_at: string }[];
  operator: boolean;
  voice: boolean;
}
let server: Server;

function install() {
  server = {
    directory: [person(2, 'ada'), person(3, 'bob'), person(4, 'cyd')],
    directoryGets: 0,
    manifestGranted: false,
    manifestGets: 0,
    members: [member(2, 'ada'), member(3, 'bob'), member(4, 'cyd')],
    scope: 'everyone',
    channels: [general],
    operator: false,
    voice: false,
  };
  vi.stubGlobal('WebSocket', FakeSocket);
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, origin);
      if (new Headers(init?.headers).get('Authorization') !== `Bearer ${secret}`) return Promise.resolve(json({}, 401));
      const path = url.pathname;
      if (path === '/v1/whoami') return Promise.resolve(json({ id: 2, kind: 'human', name: 'ada', role: server.operator ? 'operator' : 'member', ...(server.operator ? { permissions: ['manage_members'] } : {}), voice_allowed: server.voice }));
      if (path === '/v1/channels') return Promise.resolve(json({ channels: server.channels }));
      if (path === '/v1/directory/members') {
        server.directoryGets++;
        return Promise.resolve(json({ members: server.directory, scope: server.scope }));
      }
      if (path === '/v1/principals/4/manifest') {
        server.manifestGets++;
        return Promise.resolve(server.manifestGranted ? json(manifest) : json({}, 404));
      }
      if (path === '/v1/ws-tickets') return Promise.resolve(json({ ticket: ticketValue, expires_at: at }, 201));
      if (path === '/v1/sessions' && init?.method === 'POST') {
        return Promise.resolve(json({ schema: 'conch.session.v1', id: 100, principal_id: 2, kind: 'human', name: 'ada', client: 'browser', state: 'online', status: 'online', started_at: at, last_seen_at: at, interventions: [], outcome_unknown: false }, 201));
      }
      if (/^\/v1\/principals\/\d+\/avatar$/.test(path)) return Promise.resolve(new Response('picture', { headers: { ETag: `"${url.searchParams.get('v') ?? ''}"` } }));
      if (path === '/v1/read-state') return Promise.resolve(json({ read_state: [] }));
      const m = /^\/v[12]\/channels\/([^/]+)\/(members|nets|messages|read-state)$/.exec(path);
      if (m?.[2] === 'members') return Promise.resolve(json({ members: server.members }));
      if (m?.[2] === 'nets') return Promise.resolve(json({ nets: [] }));
      if (m?.[2] === 'messages') return Promise.resolve(json({ messages: [] }));
      return Promise.resolve(json({}, 404));
    }),
  );
}

const eventsSockets = () => FakeSocket.all.filter((s) => s.url.includes('/v1/events/ws?'));

async function openChat(): Promise<FakeSocket> {
  window.sessionStorage.setItem('conch.web.token', secret);
  window.location.hash = '#/c/general';
  render(<App origin={origin} />);
  await screen.findByRole('log', { name: 'Messages' });
  await waitFor(() => {
    expect(eventsSockets().length).toBeGreaterThan(0);
  });
  for (const socket of FakeSocket.all) socket.open();
  await waitFor(() => {
    expect(screen.getByLabelText<HTMLTextAreaElement>('Message #general').disabled).toBe(false);
  });
  fireEvent.click(await screen.findByRole('button', { name: 'Community members' }));
  await screen.findByRole('list', { name: 'People' });
  const events = eventsSockets()[0];
  if (events === undefined) throw new Error('no events socket');
  return events;
}

const names = () => within(screen.getByRole('list', { name: 'People' })).getAllByRole('listitem').map((li) => li.querySelector('.community-name')?.textContent);

// What typing "@" in the composer offers, the box left empty after.
function mentionOffers(): string[] {
  const box = screen.getByLabelText<HTMLTextAreaElement>('Message #general');
  fireEvent.change(box, { target: { value: '@', selectionStart: 1 } });
  const list = screen.queryByRole('listbox', { name: 'Mention suggestions' });
  const offered = list === null ? [] : within(list).getAllByRole('option').map((o) => o.textContent);
  fireEvent.change(box, { target: { value: '' } });
  return offered;
}

beforeEach(() => {
  window.sessionStorage.clear();
  window.localStorage.clear();
  FakeSocket.all = [];
  install();
});
afterEach(() => {
  cleanup();
  clearAvatars();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe('the directory_changed frame', () => {
  it('is parsed on its schema alone, and a field it does not know is tolerated', () => {
    expect(parseEventFrame(JSON.stringify(frame))).toEqual({ kind: 'directoryChanged' });
    expect(parseEventFrame(JSON.stringify({ ...frame, later: 1 }))).toEqual({ kind: 'directoryChanged' });
    expect(parseEventFrame(JSON.stringify({ schema: 'conch.directory_changed.v2' }))).toBeNull();
  });
});

describe('the community follows the server', () => {
  it('replaces the panel and the mention candidates on the frame: a rename shows, a hidden person goes', async () => {
    const events = await openChat();
    expect(names()).toEqual(['ada', 'bob', 'cyd']);
    expect(mentionOffers()).toEqual(['@bob', '@cyd']);
    const reads = server.directoryGets;
    server.directory = [person(2, 'ada'), person(3, 'robert')];
    server.members = [member(2, 'ada'), member(3, 'robert')];
    events.send(frame);
    await waitFor(() => {
      expect(names()).toEqual(['ada', 'robert']);
    });
    expect(server.directoryGets).toBe(reads + 1);
    expect(screen.queryByText('bob')).toBeNull();
    expect(screen.queryByText('cyd')).toBeNull();
    await waitFor(() => {
      expect(mentionOffers()).toEqual(['@robert']);
    });
  });

  it('adds and removes the Operator mark on a community row, and drops a disabled agent with its mark, from the frame alone', async () => {
    const events = await openChat();
    // The page reads the directory behind a coalescing timer
    // (directoryCoalesce); the test advances that timer itself, so none of the
    // four frames below waits on the wall clock.
    vi.useFakeTimers({ shouldAdvanceTime: true, toFake: ['setTimeout', 'clearTimeout'] });
    const frameRead = async () => {
      events.send(frame);
      await act(async () => {
        await vi.advanceTimersByTimeAsync(directoryCoalesce);
      });
    };
    const row = (name: string): HTMLElement | undefined =>
      Array.from(screen.getByRole('list', { name: 'People' }).querySelectorAll<HTMLElement>('li.community-member')).find((li) => li.querySelector('.community-name')?.textContent === name);
    const marks = (name: string) => Array.from(row(name)?.querySelectorAll('[data-identity]') ?? []).map((m) => m.getAttribute('data-identity'));
    const bot = { id: 5, kind: 'agent', name: 'bot', created_at: at };
    server.directory = [person(2, 'ada'), person(3, 'bob'), person(4, 'cyd'), bot];
    await frameRead();
    await waitFor(() => {
      expect(marks('bot')).toEqual(['agent']);
    });
    const held = row('bob');
    expect(marks('bob')).toEqual([]);

    server.directory = [person(2, 'ada'), { ...person(3, 'bob'), role: 'operator' }, person(4, 'cyd'), bot];
    await frameRead();
    await waitFor(() => {
      expect(marks('bob')).toEqual(['operator']);
    });
    expect(row('bob')).toBe(held);

    server.directory = [person(2, 'ada'), person(3, 'bob'), person(4, 'cyd'), bot];
    await frameRead();
    await waitFor(() => {
      expect(marks('bob')).toEqual([]);
    });

    server.directory = [person(2, 'ada'), person(3, 'bob'), person(4, 'cyd')];
    await frameRead();
    await waitFor(() => {
      expect(row('bot')).toBeUndefined();
    });
    expect(document.querySelectorAll('[data-identity="agent"]')).toHaveLength(0);
  });

  it('drops a person from the panel and from mention candidates when the member turns the directory off (shared_channels)', async () => {
    const events = await openChat();
    const line = 'You see the people you share a channel with';
    expect(screen.queryByText(line)).toBeNull();
    expect(names()).toEqual(['ada', 'bob', 'cyd']);
    expect(mentionOffers()).toEqual(['@bob', '@cyd']);
    server.scope = 'shared_channels';
    server.directory = [person(2, 'ada'), person(3, 'bob')];
    server.members = [member(2, 'ada'), member(3, 'bob')];
    events.send(frame);
    await screen.findByText(line);
    expect(names()).toEqual(['ada', 'bob']);
    expect(screen.queryByText('cyd')).toBeNull();
    await waitFor(() => {
      expect(mentionOffers()).toEqual(['@bob']);
    });
    // And back: the line goes with the scope.
    server.scope = 'everyone';
    server.directory = [person(2, 'ada'), person(3, 'bob'), person(4, 'cyd')];
    server.members = [member(2, 'ada'), member(3, 'bob'), member(4, 'cyd')];
    events.send(frame);
    await waitFor(() => {
      expect(screen.queryByText(line)).toBeNull();
    });
    expect(names()).toEqual(['ada', 'bob', 'cyd']);
  });

  it('reads once for frames that land close together', async () => {
    const events = await openChat();
    const reads = server.directoryGets;
    server.directory = [person(2, 'ada')];
    events.send(frame);
    events.send(frame);
    events.send(frame);
    await waitFor(() => {
      expect(names()).toEqual(['ada']);
    });
    await new Promise((resolve) => setTimeout(resolve, directoryCoalesce + 100));
    expect(server.directoryGets).toBe(reads + 1);
  });

  it('keeps the fallback: the directory is read again when the permissions change, with no frame', async () => {
    const events = await openChat();
    const reads = server.directoryGets;
    events.send({ schema: 'conch.permissions_changed.v1' });
    await waitFor(() => {
      expect(server.directoryGets).toBeGreaterThan(reads);
    });
  });

  // The signal goes to the socket of the channel that was open. Sent while
  // another one is opened, it reaches no one here and is not sent again (#3841).
  it('has the new picture of somebody in voice after a channel is opened, with no frame', async () => {
    vi.spyOn(image, 'validateImage').mockResolvedValue({ ok: true, value: { format: 'png', width: 4, height: 4 } });
    vi.stubGlobal('URL', class extends URL {
      static override createObjectURL = () => 'blob:picture';
      static override revokeObjectURL = () => undefined;
    });
    server.voice = true;
    server.channels = [general, { id: 8, name: 'ops', created_at: at }];
    server.members = [member(2, 'ada')];
    await openChat();
    const occupancy = await waitFor(() => {
      const found = FakeSocket.all.find((s) => s.url.includes('/v1/voice/occupancy/ws'));
      if (found === undefined) throw new Error('no occupancy socket');
      return found;
    });
    occupancy.open();
    occupancy.send({ schema: 'conch.voice_occupancy.v1', configured: true, available: true, channels: [{ channel_id: 7, in_voice: 1, principal_ids: [3] }] });
    // Their picture has an empty alt: it is found by its element.
    const picture = () => screen.getByRole('list', { name: 'In voice in #general' }).querySelector('.avatar img');
    await screen.findByRole('list', { name: 'In voice in #general' });
    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
    expect(picture()).toBeNull();

    server.directory = [person(2, 'ada'), { ...person(3, 'bob'), avatar_sha256: 'a'.repeat(64) }, person(4, 'cyd')];
    const before = FakeSocket.all.length;
    fireEvent.click(screen.getByRole('button', { name: 'ops' }));
    await waitFor(() => {
      expect(FakeSocket.all.slice(before).some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const socket of FakeSocket.all.slice(before)) socket.open();
    await waitFor(() => {
      expect(picture()?.getAttribute('src')).toBe('blob:picture');
    });
  });

  const openChannel = async (name: string) => {
    const before = FakeSocket.all.length;
    fireEvent.click(screen.getByRole('button', { name }));
    await waitFor(() => {
      expect(FakeSocket.all.slice(before).some((s) => s.url.includes('/v1/events/ws?'))).toBe(true);
    });
    for (const socket of FakeSocket.all.slice(before)) socket.open();
  };

  // A manifest 404 stops the card until a post-change directory answer lists
  // the agent. Opening a channel supplies that answer even when the signal was lost (#3843).
  it('reads a refused manifest again after another channel is opened, with no frame', async () => {
    server.operator = true;
    server.channels = [general, { id: 8, name: 'ops', created_at: at }];
    server.directory = [person(2, 'ada'), agent];
    await openChat();
    await waitFor(() => {
      expect(server.manifestGets).toBeGreaterThan(0);
    });
    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
    expect(screen.queryByRole('group', { name: 'AI administrator builder' })).toBeNull();
    const manifests = server.manifestGets;
    const directories = server.directoryGets;

    server.manifestGranted = true;
    await openChannel('ops');
    await waitFor(() => {
      expect(server.directoryGets).toBeGreaterThan(directories);
    });
    expect(await screen.findByRole('group', { name: 'AI administrator builder' })).toBeTruthy();
    expect(server.manifestGets).toBe(manifests + 1);
  });

  it('tries an agent whose card stays hidden at most once for each channel opened', async () => {
    server.operator = true;
    server.channels = [general, { id: 8, name: 'ops', created_at: at }, { id: 9, name: 'random', created_at: at }, { id: 10, name: 'dev', created_at: at }];
    server.directory = [person(2, 'ada'), agent];
    await openChat();
    await waitFor(() => {
      expect(server.manifestGets).toBeGreaterThan(0);
    });
    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
    expect(screen.queryByRole('group', { name: 'AI administrator builder' })).toBeNull();
    const stopped = server.manifestGets;

    await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
    expect(server.manifestGets).toBe(stopped);
    for (const [index, name] of ['ops', 'random', 'dev'].entries()) {
      const directories = server.directoryGets;
      await openChannel(name);
      await waitFor(() => {
        expect(server.directoryGets).toBeGreaterThan(directories);
        expect(server.manifestGets).toBe(stopped + index + 1);
      });
      await act(async () => { await new Promise((resolve) => { setTimeout(resolve, 50); }); });
      expect(server.manifestGets).toBe(stopped + index + 1);
    }
    expect(screen.queryByRole('group', { name: 'AI administrator builder' })).toBeNull();
  });

  it('no longer reads on a tab coming back, and has no Refresh button', async () => {
    await openChat();
    const reads = server.directoryGets;
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'));
      await Promise.resolve();
    });
    expect(server.directoryGets).toBe(reads);
    expect(screen.queryByRole('button', { name: 'Refresh' })).toBeNull();
  });
});
