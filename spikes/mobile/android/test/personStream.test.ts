/// <reference types="node" />
// The per-person stream (#3332): the ticket, the frames, losing the socket and
// what ends it.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { ApiClient } from '../src/app/client';
import { firstDelay, maxDelay, parsePersonFrame, PersonStream, silenceTimeout, type OpenResult, type PersonEvent, type SocketEvents } from '../src/logic/personStream';
import { FakeClock, settle } from './fakes';

const fixture = (name: string): string => readFileSync(`../../../pkg/schema/testdata/${name}.json`, 'utf8');

const frames: readonly [string, string | null][] = [
  ['person-stream-hello-v1', 'hello'],
  ['dm-snapshot-v1', 'snapshot'],
  ['dm-message-v1', 'message'],
  ['dm-message-edited-v1', 'message'],
  ['dm-message-removed-v1', 'message'],
  ['dm-changed-v1', 'changed'],
  ['blocks-changed-v1', 'blocks_changed'],
  ['private-call-ringing-v1', 'call'],
  // Known schemas that are not this stream's.
  ['error-dms-off', null],
];
for (const [name, kind] of frames) {
  test(`the server's own ${name} is read as ${kind ?? 'nothing'}`, () => {
    assert.equal(parsePersonFrame(fixture(name))?.kind ?? null, kind);
  });
}

for (const bad of ['', 'not json', 'null', '7', '{"schema":"conch.later.v9"}', '{"schema":"conch.dm_message.v1","id":"x"}', undefined]) {
  test(`${String(bad)} is skipped, not thrown`, () => {
    assert.equal(parsePersonFrame(bad), null);
  });
}

function stream(open?: () => Promise<OpenResult>) {
  const clock = new FakeClock();
  const sockets: { events: SocketEvents; closed: boolean }[] = [];
  const heard: string[] = [];
  const s = new PersonStream({
    clock,
    open: (events) => {
      if (open !== undefined) return open();
      const socket = { events, closed: false };
      sockets.push(socket);
      return Promise.resolve({ ok: true, value: { close: () => (socket.closed = true) } });
    },
  });
  s.subscribe((e: PersonEvent) => heard.push(e.type === 'frame' ? e.frame.kind : e.type));
  const socket = (): { events: SocketEvents; closed: boolean } => {
    const last = sockets.at(-1);
    assert.ok(last !== undefined);
    return last;
  };
  return { s, clock, sockets, heard, socket };
}

test('a connection says connecting, open, then its frames', async () => {
  const { s, heard, socket } = stream();
  s.start();
  await settle();
  socket().events.onOpen();
  socket().events.onFrame(fixture('person-stream-hello-v1'));
  socket().events.onFrame('{"schema":"conch.heartbeat.v1"}');
  socket().events.onFrame(fixture('dm-message-v1'));
  assert.deepEqual(heard, ['connecting', 'open', 'hello', 'message']);
});

test('a lost socket is opened again, later each time, and from the start once it held', async () => {
  const { s, clock, sockets, socket } = stream();
  s.start();
  await settle();
  const waits: number[] = [];
  for (let i = 0; i < 7; i++) {
    socket().events.onClose(1006);
    const had = sockets.length;
    const from = clock.now;
    while (sockets.length === had) clock.advance(100);
    waits.push(clock.now - from);
    await settle();
  }
  assert.deepEqual(waits, [1_000, 2_000, 4_000, 8_000, 16_000, maxDelay, maxDelay]);
  socket().events.onOpen();
  socket().events.onClose(1001);
  const had = sockets.length;
  clock.advance(firstDelay);
  assert.equal(sockets.length, had + 1);
});

const closes: readonly { code: number; reason?: string; ends: boolean }[] = [
  { code: 1008, reason: 'credential invalid', ends: true },
  { code: 1008, ends: true },
  // Read too slowly: a lost connection, not a dead credential.
  { code: 1008, reason: 'subscriber too slow', ends: false },
  { code: 1001, reason: 'server shutting down', ends: false },
  { code: 1006, ends: false },
  { code: 1011, ends: false },
];
for (const c of closes) {
  test(`a close with ${c.code} ${c.reason ?? '(no reason)'} ${c.ends ? 'ends the stream' : 'is tried again'}`, async () => {
    const { s, clock, sockets, heard, socket } = stream();
    s.start();
    await settle();
    socket().events.onOpen();
    socket().events.onClose(c.code, c.reason);
    assert.equal(heard.at(-1), c.ends ? 'accessLost' : 'disconnected');
    clock.advance(10 * maxDelay);
    assert.equal(sockets.length > 1, !c.ends);
    assert.equal(s.status === 'ended', c.ends);
  });
}

test('a refused ticket ends the stream; no answer does not', async () => {
  for (const final of [true, false]) {
    let asked = 0;
    const { s, clock, heard } = stream(() => {
      asked++;
      return Promise.resolve({ ok: false, final });
    });
    s.start();
    await settle();
    assert.equal(heard.at(-1), final ? 'accessLost' : 'disconnected');
    clock.advance(firstDelay);
    await settle();
    assert.equal(asked, final ? 1 : 2);
  }
});

test('a silent socket is taken for lost; any frame, a heartbeat too, keeps it', async () => {
  const { s, clock, heard, socket } = stream();
  s.start();
  await settle();
  socket().events.onOpen();
  for (let i = 0; i < 4; i++) {
    clock.advance(silenceTimeout - 1);
    socket().events.onFrame('{"schema":"conch.heartbeat.v1"}');
  }
  assert.equal(s.status, 'open');
  const old = socket();
  clock.advance(silenceTimeout);
  assert.equal(heard.at(-1), 'disconnected');
  assert.equal(old.closed, true);
});

test('stop closes the socket, and nothing the old one says is heard', async () => {
  const { s, clock, sockets, heard, socket } = stream();
  s.start();
  await settle();
  socket().events.onOpen();
  const old = socket();
  s.stop();
  assert.equal(old.closed, true);
  const before = heard.length;
  old.events.onFrame(fixture('dm-message-v1'));
  old.events.onClose(1008, 'credential invalid');
  clock.advance(10 * maxDelay);
  assert.equal(heard.length, before);
  assert.equal(sockets.length, 1);
  assert.equal(clock.pending, 0);
});

test('stop while the ticket is on its way leaves no socket open', async () => {
  let closed = false;
  const late = Promise.withResolvers<OpenResult>();
  const { s } = stream(() => late.promise);
  s.start();
  s.stop();
  late.resolve({ ok: true, value: { close: () => (closed = true) } });
  await settle();
  assert.equal(closed, true);
});

// ---- the ticket, through the real client

function ticketClient(status: number) {
  const sent: { url: string; headers: Record<string, string> }[] = [];
  const urls: string[] = [];
  const signals: string[] = [];
  const notes: string[] = [];
  let events: SocketEvents | null = null;
  const api = new ApiClient({
    fetch: (url, init) => {
      sent.push({ url, headers: init.headers });
      const body = status === 200 ? { ticket: 'conch_wst_once', expires_at: '2026-10-13T12:00:30.000Z' } : { code: 'unauthenticated', message: 'no' };
      return Promise.resolve({ status, json: () => Promise.resolve(body) });
    },
    onSignal: (s) => signals.push(s),
    note: (line) => notes.push(line),
    socket: (url, e) => {
      urls.push(url);
      events = e;
      return { close: () => undefined };
    },
  });
  api.restore('https://example.test', 'the-bearer');
  return { api, sent, urls, signals, notes, events: () => events };
}

const deaf: SocketEvents = { onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined };

test("the socket's address carries the ticket only; the bearer is in the ticket request's header", async () => {
  const { api, sent, urls } = ticketClient(200);
  assert.equal((await api.openPersonSocket(deaf)).ok, true);
  assert.deepEqual(urls, ['wss://example.test/v1/events/person/ws?ticket=conch_wst_once']);
  assert.deepEqual(sent.map((s) => s.url), ['https://example.test/v1/ws-tickets']);
  assert.equal(sent[0]?.headers.Authorization, 'Bearer the-bearer');
});

test("a ticket's 401 signs out and ends the stream; a 503 does neither", async () => {
  const dead = ticketClient(401);
  assert.deepEqual(await dead.api.openPersonSocket(deaf), { ok: false, final: true });
  assert.deepEqual(dead.signals, ['ticket_401']);
  assert.equal(dead.api.signedIn, false);
  const down = ticketClient(503);
  assert.deepEqual(await down.api.openPersonSocket(deaf), { ok: false, final: false });
  assert.deepEqual(down.signals, []);
  assert.deepEqual([...dead.urls, ...down.urls], []);
});

test("a close is noted by its code: its reason can hold the server's address", async () => {
  const { api, notes, events } = ticketClient(200);
  await api.openPersonSocket(deaf);
  events()?.onClose(1006, 'failed to connect to wss://example.test/v1/events/person/ws?ticket=conch_wst_once');
  assert.deepEqual(notes, ['wsTicket: 200', 'personSocket: closed 1006']);
});
