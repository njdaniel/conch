// A small stand-in for the server's direct message routes (#3332), behind the
// real ApiClient: conversations with revisions, history, changes, blocks, the
// ticket and the per-person socket. The tests write with write/edit/remove, as
// the other person would.
import type { Fetch, HttpInit } from '../src/app/client';
import { ApiClient, type ClientOptions } from '../src/app/client';
import type { Picked, PicturePort } from '../src/app/dm/pictures';
import { DmSession } from '../src/app/dm/session';
import type { SocketEvents } from '../src/logic/personStream';
import type { DMConversationV1, DMFileV1, DMMessageV1 } from '../src/logic/schema/generated';
import { FakeClock, settle } from './fakes';

export const me = 3;
export const at = (n: number): string => new Date(Date.UTC(2026, 10, 19, 10, 0, n)).toISOString();

interface Row {
  id: number;
  peer: number;
  name: string;
  state: DMConversationV1['state'];
  revision: number;
  read: number;
  messages: DMMessageV1[];
}

export interface Seen {
  readonly method: string;
  readonly path: string;
  readonly url: string;
  readonly init: HttpInit;
}

export interface FakeSocket {
  readonly url: string;
  readonly events: SocketEvents;
  closed: boolean;
}

// What the phone's side does (#3334): pick answers what the test put there,
// and what was handed out and let go again is counted.
export class FakePictures implements PicturePort {
  next: Picked | Promise<Picked> = { status: 'none' };
  picks = 0;
  cancelled = 0;
  drawn = true;
  readonly held = new Set<Blob>();

  picture(name: string, bytes = 'bytes'): Picked {
    const blob = new Blob([bytes]);
    return { status: 'picked', name, type: 'image/jpeg', bytes: blob };
  }

  async pick(): Promise<Picked> {
    this.picks++;
    const picked = await this.next;
    if (picked.status === 'picked') this.held.add(picked.bytes);
    return picked;
  }

  cancel(): void {
    this.cancelled++;
  }

  preview(bytes: Blob): Promise<{ uri: string; width: number; height: number } | null> {
    return Promise.resolve(this.drawn ? { uri: `data:image/webp;base64,${bytes.size}`, width: 4, height: 3 } : null);
  }

  released: Blob[] = [];
  release(bytes: Blob): void {
    this.held.delete(bytes);
    this.released.push(bytes);
  }
}

export class DmServer {
  readonly rows: Row[] = [];
  readonly seen: Seen[] = [];
  readonly sockets: FakeSocket[] = [];
  readonly blocked = new Set<number>();
  // Who can message this person (#3336).
  contact = 'everyone';
  members: Record<string, object[]> = { general: [] };
  enabled = true;
  more = false;
  // What a request answers instead, by "METHOD /path"; a promise holds it back.
  readonly instead = new Map<string, () => { status: number; body: unknown } | Promise<{ status: number; body: unknown }>>();
  // Whether it has the search route (#3335), and how many hits a page holds.
  searches = true;
  hits = 3;
  // The files of all conversations, by id, and what each holds.
  readonly files = new Map<number, { about: DMFileV1; bytes: Blob }>();
  private nextMessage = 100;
  private time = 0;

  add(id: number, peer: number, name: string, state: DMConversationV1['state'] = 'open'): Row {
    const row: Row = { id, peer, name, state, revision: 0, read: 0, messages: [] };
    this.rows.push(row);
    return row;
  }

  row(id: number): Row {
    const row = this.rows.find((r) => r.id === id);
    if (row === undefined) throw new Error('no such conversation in the fake server');
    return row;
  }

  write(id: number, author: number, body: string, nonce?: string): DMMessageV1 {
    const row = this.row(id);
    const message: DMMessageV1 = {
      schema: 'conch.dm_message.v1',
      id: this.nextMessage++,
      conversation_id: id,
      author_id: author,
      created_at: at(this.time++),
      revision: ++row.revision,
      body,
      ...(nonce === undefined ? {} : { client_nonce: nonce }),
    };
    row.messages.push(message);
    if (author === me) row.read = message.id;
    return message;
  }

  change(message: DMMessageV1, next: Partial<DMMessageV1>): DMMessageV1 {
    const row = this.row(message.conversation_id);
    const changed = { ...message, ...next, revision: ++row.revision };
    row.messages = row.messages.map((m) => (m.id === message.id ? changed : m));
    return changed;
  }

  // attach stores a file, as an upload does.
  attach(conversation: number, uploader: number, name: string, type: string, bytes: Blob): DMFileV1 {
    const about: DMFileV1 = {
      schema: 'conch.dm_file.v1',
      id: this.files.size + 1,
      conversation_id: conversation,
      uploader_id: uploader,
      filename: name,
      media_type: type,
      size: bytes.size,
      sha256: 'a'.repeat(64),
      created_at: at(0),
    };
    this.files.set(about.id, { about, bytes });
    return about;
  }

  // remove is the author's removal, as the server keeps it.
  remove(message: DMMessageV1): DMMessageV1 {
    for (const file of message.file_ids ?? []) this.files.delete(file);
    const { file_ids: _files, edited_at: _edited, ...rest } = message;
    const row = this.row(message.conversation_id);
    const removed: DMMessageV1 = { ...rest, body: 'This message was removed by its author.', removed: true, revision: ++row.revision };
    row.messages = row.messages.map((m) => (m.id === message.id ? removed : m));
    return removed;
  }

  conversation(row: Row): DMConversationV1 {
    const last = row.messages.at(-1);
    return {
      schema: 'conch.dm_conversation.v1',
      id: row.id,
      participant_ids: [me, row.peer].sort((a, b) => a - b),
      peer_id: row.peer,
      peer_name: row.name,
      state: row.state,
      revision: row.revision,
      last_message_id: last?.id ?? 0,
      ...(last === undefined ? {} : { last_message_at: last.created_at }),
      last_read_id: row.read,
      unread: row.messages.filter((m) => m.author_id !== me && m.id > row.read && m.removed !== true).length,
    };
  }

  snapshot(): object {
    const listed = this.rows.filter((r) => r.state !== 'hidden').map((r) => this.conversation(r));
    return { schema: 'conch.dm_snapshot.v1', conversations: this.more ? listed.slice(0, 1) : listed, more: this.more, taken_at: at(0), dms_enabled: this.enabled };
  }

  readonly fetch: Fetch = async (url, init) => {
    const u = new URL(url);
    this.seen.push({ method: init.method, path: u.pathname, url, init });
    const other = this.instead.get(`${init.method} ${u.pathname}`);
    const { status, body } = other === undefined ? this.answer(init.method, u, init) : await other();
    return {
      status,
      json: () => (body === undefined || body instanceof Blob ? Promise.reject(new Error('no document')) : Promise.resolve(body)),
      blob: () => (body instanceof Blob ? Promise.resolve(body) : Promise.reject(new Error('no bytes'))),
    };
  };

  private answer(method: string, u: URL, init: HttpInit): { status: number; body: unknown } {
    const ok = (body: unknown): { status: number; body: unknown } => ({ status: 200, body });
    const sent = typeof init.body === 'string' ? (JSON.parse(init.body) as Record<string, unknown>) : {};
    const path = u.pathname;
    if (path === '/v1/dms/snapshot') return ok(this.snapshot());
    if (path === '/v1/blocks') return ok({ blocks: [...this.blocked].map((principal_id) => ({ principal_id, name: 'x', kind: 'human', created_at: at(0) })), limit: 1000 });
    const named = /^\/v1\/blocks\/(\d+)$/.exec(path);
    if (named !== null) {
      const id = Number(named[1]);
      if (method === 'DELETE') this.blocked.delete(id);
      else this.blocked.add(id);
      return method === 'DELETE' ? { status: 204, body: undefined } : ok({ principal_id: id, name: 'x', kind: 'human', created_at: at(0) });
    }
    if (path === '/v1/dms/preferences') {
      if (method === 'PUT') this.contact = String(sent.accept);
      return ok({ accept: this.contact });
    }
    if (path === '/v1/ws-tickets') return ok({ ticket: `conch_wst_${this.sockets.length}`, expires_at: at(30) });
    if (path === '/v1/whoami') return ok({ id: me, kind: 'human', name: 'Ada', role: 'member' });
    if (path === '/v1/channels') return ok({ channels: Object.keys(this.members).map((name, i) => ({ id: i + 1, name, created_at: at(0) })) });
    const members = /^\/v1\/channels\/([^/]+)\/members$/.exec(path)?.[1];
    if (members !== undefined) return ok({ members: this.members[members] });
    if (path === '/v1/dms' && method === 'GET') {
      const of = this.rows.filter((r) => r.state === u.searchParams.get('state'));
      const from = Number(u.searchParams.get('cursor') ?? 0);
      return ok({ conversations: of.slice(from, from + 1).map((r) => this.conversation(r)), ...(from + 1 < of.length ? { next_cursor: String(from + 1) } : {}) });
    }
    if (path === '/v1/dms') {
      const row = this.rows.find((r) => r.peer === sent.peer_id) ?? this.add(50, Number(sent.peer_id), 'Someone');
      row.state = 'open';
      return ok({ conversation: this.conversation(row) });
    }
    const m = /^\/v1\/dms\/(\d+)(?:\/(.+))?$/.exec(path);
    const row = this.rows.find((r) => r.id === Number(m?.[1]));
    if (m === null || row === undefined) return { status: 404, body: { code: 'dm_not_found', message: 'conversation not found' } };
    const gone = { status: 404, body: { code: 'message_not_found', message: 'message not found' } };
    const change = /^messages\/(\d+)$/.exec(m[2] ?? '');
    if (change !== null) {
      const message = row.messages.find((x) => x.id === Number(change[1]) && x.author_id === me && x.removed !== true);
      if (message === undefined) return gone;
      if (method === 'DELETE') {
        this.remove(message);
        return { status: 204, body: undefined };
      }
      return ok({ message: this.change(message, { body: String(sent.body), edited_at: at(this.time++) }) });
    }
    if (method === 'POST' && m[2] === 'files') {
      const name = decodeURIComponent(init.headers['X-Conch-Filename'] ?? '');
      return { status: 201, body: this.attach(row.id, me, name, init.headers['Content-Type'] ?? '', init.body as Blob) };
    }
    const wanted = /^files\/(\d+)(\/content)?$/.exec(m[2] ?? '');
    if (wanted !== null) {
      const file = this.files.get(Number(wanted[1]));
      if (file === undefined || file.about.conversation_id !== row.id) return { status: 404, body: { code: 'dm_not_found', message: 'conversation not found' } };
      return ok(wanted[2] === undefined ? file.about : file.bytes);
    }
    switch (`${method} ${m[2] ?? ''}`) {
      case 'PUT state':
        row.state = sent.state as Row['state'];
        return ok(this.conversation(row));
      case 'GET ':
        return ok(this.conversation(row));
      case 'GET messages': {
        const before = Number(u.searchParams.get('before') ?? Infinity);
        const all = row.messages.filter((x) => x.id < before).reverse();
        const page = all.slice(0, 3);
        return ok({ order: 'desc', messages: page, ...(all.length > 3 ? { next_before: page.at(-1)?.id } : {}) });
      }
      case 'GET search': {
        if (!this.searches) return { status: 404, body: undefined };
        const words = (u.searchParams.get('q') ?? '').toLowerCase().split(/\s+/).filter((w) => w !== '');
        if (words.length === 0) return { status: 400, body: { code: 'invalid_request', message: 'q is required' } };
        const before = Number(u.searchParams.get('before') ?? Infinity);
        const all = row.messages.filter((x) => x.id < before && x.removed !== true && words.every((w) => x.body.toLowerCase().split(/\W+/).includes(w))).reverse();
        const page = all.slice(0, this.hits);
        return ok({ messages: page, ...(all.length > this.hits ? { next_before: page.at(-1)?.id } : {}) });
      }
      case 'GET changes': {
        const after = Number(u.searchParams.get('after'));
        const all = row.messages.filter((x) => x.revision > after).sort((a, b) => a.revision - b.revision);
        const page = all.slice(0, 2);
        return ok({ messages: page, ...(all.length > 2 ? { next_after: page.at(-1)?.revision } : {}) });
      }
      case 'PUT read-state':
        row.read = Math.max(row.read, Number(sent.last_read_id));
        return ok({ schema: 'conch.dm_read_state.v1', conversation_id: row.id, last_read_id: row.read, unread: this.conversation(row).unread });
      case 'POST messages': {
        const nonce = String(sent.client_nonce);
        const message = row.messages.find((x) => x.client_nonce === nonce) ?? this.write(row.id, me, String(sent.body), nonce);
        const files = sent.file_ids as number[] | undefined;
        if (files === undefined || message.file_ids !== undefined) return ok({ message });
        const whole = { ...message, file_ids: files };
        row.messages = row.messages.map((x) => (x.id === message.id ? whole : x));
        return ok({ message: whole });
      }
      default:
        throw new Error('the fake server has no such route');
    }
  }

  // of counts the requests made of a route.
  of(route: string): number {
    return this.seen.filter((s) => `${s.method} ${s.path}` === route).length;
  }

  get socket(): FakeSocket {
    const socket = this.sockets.at(-1);
    if (socket === undefined) throw new Error('no socket');
    return socket;
  }

  push(frame: object): void {
    this.socket.events.onFrame(JSON.stringify(frame));
  }

  // accept opens the newest socket as the server does: the hello, then the inbox.
  async accept(): Promise<void> {
    this.socket.events.onOpen();
    this.push({ schema: 'conch.person_stream_hello.v1', instance_id: '0f1e2d3c4b5a69788796a5b4c3d2e1f0' });
    this.push(this.snapshot());
    await settle();
    await settle();
  }
}

export interface Answer {
  readonly status: number;
  readonly body: unknown;
}

// held keeps a route's answer back until the test gives it (#3336).
export function held(server: DmServer, route: string): (answer: Answer) => void {
  let give: (answer: Answer) => void = () => undefined;
  const answer = new Promise<Answer>((resolve) => {
    give = resolve;
  });
  server.instead.set(route, () => answer);
  return give;
}

export interface Setup {
  readonly server: DmServer;
  readonly api: ApiClient;
  readonly dms: DmSession;
  readonly pictures: FakePictures;
  readonly clock: FakeClock;
  readonly signals: string[];
  readonly notes: string[];
}

export async function rest(): Promise<void> {
  for (let i = 0; i < 12; i++) await settle();
}

// signedIn is a phone signed in as principal 3, in front, with the stream open.
// Given a socket of the test's own, the test opens it and sends its frames.
export async function signedIn(server: DmServer, note: (line: string) => void = () => undefined, socket?: ClientOptions['socket']): Promise<Setup> {
  const clock = new FakeClock();
  const signals: string[] = [];
  const notes: string[] = [];
  const api: ApiClient = new ApiClient({
    fetch: server.fetch,
    clock,
    onSignal: (s) => signals.push(s),
    onForgotten: () => {
      dms.end();
    },
    note: (line) => {
      notes.push(line);
      note(line);
    },
    socket:
      socket ??
      ((url, events) => {
        const fake: FakeSocket = { url, events, closed: false };
        server.sockets.push(fake);
        return {
          close: () => {
            fake.closed = true;
          },
        };
      }),
  });
  let nonce = 0;
  const pictures = new FakePictures();
  const dms: DmSession = new DmSession({ api, clock, nonce: () => `n-${++nonce}`, now: () => new Date(at(0)), pictures });
  api.restore('http://example.test:1', 'the-bearer');
  dms.setFront(true);
  dms.start(me);
  await rest();
  if (server.sockets.length > 0) await server.accept();
  await rest();
  return { server, api, dms, pictures, clock, signals, notes };
}
