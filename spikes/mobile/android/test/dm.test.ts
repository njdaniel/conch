/// <reference types="node" />
// Direct messages (#3332): the rules (src/logic/dm.ts, src/logic/blocks.ts)
// and the session that applies them (src/app/dm/session.ts), against a small
// stand-in for the server behind the real client.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { BlockList, blocksRetry, withoutBlocked } from '../src/logic/blocks';
import { Diagnostics } from '../src/logic/diagnostics';
import { advance, canRetry, dmWords, failureOf, matching, merge, mergeRow, mergeRows, openLine, ordered, peerName, pendingLine, peopleOf, settle as settleSends, whenOf, type DmFailure, type Pending } from '../src/logic/dm';
import type { DMConversationV1, DMMessageV1 } from '../src/logic/schema/generated';
import { Teller } from '../src/app/notifications';
import { blocksEvery, pollEvery, retryAfter, type Conversation } from '../src/app/dm/session';
import { firstDelay } from '../src/logic/personStream';
import { DmServer, held, me, rest, signedIn, type Setup } from './dmServer';
import { FakeClock, settle } from './fakes';

const grace = 5;
const message = (id: number, revision: number, more: Partial<DMMessageV1> = {}): DMMessageV1 => ({
  schema: 'conch.dm_message.v1',
  id,
  conversation_id: 12,
  author_id: grace,
  created_at: `2026-11-19T10:00:${String(id).padStart(2, '0')}.000Z`,
  revision,
  body: `m${id}`,
  ...more,
});
const row = (id: number, more: Partial<DMConversationV1> = {}): DMConversationV1 => ({
  schema: 'conch.dm_conversation.v1',
  id,
  participant_ids: [me, grace],
  peer_id: grace,
  peer_name: 'Grace',
  state: 'open',
  revision: 4,
  last_message_id: 4,
  last_message_at: '2026-11-19T10:00:04.000Z',
  last_read_id: 4,
  unread: 0,
  ...more,
});
const bodies = (c: Conversation): string[] => c.state.messages.map((m) => (m.removed === true ? '(removed)' : m.body));

// ---- the rules

test('messages are held once by id and shown in order, whatever order they come in', () => {
  const held = merge(merge(new Map(), [message(3, 3), message(1, 1)]), [message(2, 2), message(3, 3)]);
  assert.deepEqual(ordered(held).map((m) => m.id), [1, 2, 3]);
});

test('merge answers the same map when nothing changed', () => {
  const held = merge(new Map(), [message(1, 5)]);
  assert.equal(merge(held, [message(1, 5), message(1, 4, { body: 'older' })]), held);
});

test('an edit replaces, an older copy does not, and a removal is final', () => {
  let held = merge(new Map(), [message(1, 1)]);
  held = merge(held, [message(1, 2, { body: 'edited' })]);
  held = merge(held, [message(1, 1)]);
  assert.equal(held.get(1)?.body, 'edited');
  held = merge(held, [message(1, 3, { body: '', removed: true })]);
  held = merge(held, [message(1, 9, { body: 'back again' })]);
  assert.equal(held.get(1)?.removed, true);
});

test("a send is settled by the stored copy with its nonce, and by no other's", () => {
  const a: Pending = { nonce: 'a', at: '', body: 'x', status: 'sending' };
  const b: Pending = { ...a, nonce: 'b' };
  assert.deepEqual(settleSends([a, b], [message(1, 1, { client_nonce: 'a' })]), [b]);
  const both = [a, b];
  assert.equal(settleSends(both, [message(1, 1)]), both);
});

test('the inbox is newest first, with hidden conversations absent', () => {
  const rows = mergeRows([], [
    row(1, { last_message_at: '2026-11-19T10:00:01.000Z' }),
    row(2, { state: 'hidden' }),
    row(3, { last_message_at: '2026-11-19T10:00:09.000Z' }),
    row(4, { last_message_at: undefined, last_message_id: 0 }),
  ]);
  assert.deepEqual(rows.map((r) => r.id), [3, 1, 4]);
});

const advances: readonly { name: string; message: DMMessageV1; unread: number | null }[] = [
  { name: "the other person's next message", message: message(5, 5), unread: 1 },
  { name: 'one already counted', message: message(4, 4), unread: null },
  { name: 'one past a gap', message: message(6, 6), unread: null },
  { name: "one's own", message: message(5, 5, { author_id: me }), unread: null },
  { name: 'an edit', message: message(4, 5, { edited_at: '2026-11-19T10:01:00.000Z' }), unread: null },
  { name: 'a removal', message: message(4, 5, { removed: true, body: '' }), unread: null },
  { name: 'one in a conversation not held', message: message(5, 5, { conversation_id: 99 }), unread: null },
];
for (const c of advances) {
  test(`the unread count takes ${c.name} ${c.unread === null ? 'from the server only' : 'by itself'}`, () => {
    assert.equal(advance([row(12)], c.message)?.[0]?.unread ?? null, c.unread);
  });
}

test('a row read here is not made unread again by an older copy', () => {
  const held = row(12, { last_read_id: 6, unread: 0, revision: 6 });
  const merged = mergeRow(held, row(12, { last_read_id: 4, unread: 2, revision: 6 }));
  assert.deepEqual([merged.last_read_id, merged.unread], [6, 0]);
});

const refusals: readonly [number, string | undefined, DmFailure][] = [
  [401, undefined, 'unauthorized'],
  [403, 'contact_unavailable', 'unavailable'],
  [403, 'dms_off', 'dms_off'],
  [403, 'own_sign_in_required', 'own_sign_in_required'],
  [403, 'forbidden', 'forbidden'],
  [404, 'dm_not_found', 'not_found'],
  [404, undefined, 'unsupported'],
  [405, undefined, 'unsupported'],
  [429, 'rate_limited', 'rate_limited'],
  [400, 'invalid_request', 'refused'],
  [500, 'internal', 'network'],
];
for (const [status, code, failure] of refusals) {
  test(`${status} ${code ?? '(no code)'} is ${failure}`, () => {
    assert.equal(failureOf(status, code), failure);
  });
}

test("contact_unavailable is the server's own line and says no reason", () => {
  const server = (JSON.parse(readFileSync('../../../pkg/schema/testdata/error-contact-unavailable.json', 'utf8')) as { message: string }).message;
  assert.equal(dmWords.unavailable.toLowerCase(), `${server}.`);
  const send: Pending = { nonce: 'a', at: '', body: 'x', status: 'failed', failure: 'unavailable' };
  assert.equal(openLine('unavailable'), dmWords.unavailable);
  assert.equal(pendingLine(send), `Not sent. ${dmWords.unavailable}`);
  assert.doesNotMatch(pendingLine(send), /block|prefer|setting/i);
});

test('a send can be tried again unless the server refused the text itself', () => {
  const send = (status: Pending['status'], failure?: DmFailure): Pending => ({ nonce: 'a', at: '', body: 'x', status, ...(failure === undefined ? {} : { failure }) });
  assert.deepEqual(
    [send('unconfirmed'), send('failed', 'unavailable'), send('failed', 'dms_off'), send('failed', 'rate_limited'), send('failed', 'refused'), send('sending')].map(canRetry),
    [true, true, true, true, false, false],
  );
});

test('"New message" offers people only: no viewer, agent, guest or nameless member', () => {
  const at = '2026-11-19T10:00:00.000Z';
  const guest = { by: 1, expires_at: at } as never;
  const people = peopleOf(
    [
      [
        { principal_id: me, name: 'Ada', kind: 'human', created_at: at },
        { principal_id: grace, name: 'Grace', kind: 'human', created_at: at },
        { principal_id: 7, name: 'builder', kind: 'agent', created_at: at },
        { principal_id: 8, name: 'Visitor', kind: 'human', guest, created_at: at },
        { principal_id: 9, created_at: at },
      ],
      [
        { principal_id: grace, name: 'Grace', kind: 'human', created_at: at },
        { principal_id: 6, name: 'Alan', kind: 'human', created_at: at },
      ],
    ],
    me,
  );
  assert.deepEqual(people, [{ id: 6, name: 'Alan' }, { id: grace, name: 'Grace' }]);
  assert.deepEqual(matching(people, ' gR').map((p) => p.id), [grace]);
});

test('a peer without a name is a former member, and a time says its day unless today', () => {
  assert.equal(peerName(row(1, { peer_name: undefined })), 'Former member');
  const now = new Date(2026, 10, 19, 12, 0);
  assert.equal(whenOf(new Date(2026, 10, 19, 9, 5).toISOString(), now), '09:05');
  assert.match(whenOf(new Date(2026, 10, 18, 9, 5).toISOString(), now), /18.*, 09:05/);
});

// ---- the block list

test('the block filter leaves out who is blocked and nobody else', () => {
  assert.deepEqual(withoutBlocked(new Set([2]), [1, 2, 3], (n) => n), [1, 3]);
});

test('the block list: loading, failing, trying again, clearing', async () => {
  const clock = new FakeClock();
  let ok = false;
  let live = true;
  let reads = 0;
  const list = new BlockList(
    () => {
      reads++;
      return Promise.resolve(ok ? { ok: true, value: { blocks: [{ principal_id: grace, name: 'G', kind: 'human', created_at: '' }], limit: 9 } } : { ok: false });
    },
    clock,
    () => undefined,
    () => live,
    { block: () => Promise.reject(new Error('not asked')), unblock: () => Promise.reject(new Error('not asked')) },
  );
  await list.refresh();
  assert.deepEqual([list.state.loaded, list.state.failed], [false, true]);
  ok = true;
  clock.advance(blocksRetry);
  await settle();
  assert.deepEqual([...list.state.blocked], [grace]);
  // What is held stays when a later read fails, and out of front none is tried.
  ok = false;
  live = false;
  await list.refresh();
  assert.deepEqual([[...list.state.blocked], list.state.failed, clock.pending], [[grace], true, 0]);
  const before = reads;
  list.clear();
  assert.deepEqual([list.state.loaded, list.state.blocked.size, reads], [false, 0, before]);
});

// ---- the session: the inbox

async function withGrace(messages = 0): Promise<Setup & { conversation: () => Promise<Conversation> }> {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  for (let i = 1; i <= messages; i++) server.write(12, grace, `m${i}`);
  const setup = await signedIn(server);
  return {
    ...setup,
    conversation: async () => {
      const c = setup.dms.conversation(12);
      await rest();
      return c;
    },
  };
}

test('the inbox shows the newest first, unread counts and no hidden conversation', async () => {
  const server = new DmServer();
  server.add(1, 5, 'Grace');
  server.add(2, 6, 'Alan');
  server.add(3, 7, 'Hidden', 'hidden');
  server.write(1, 5, 'first');
  server.write(2, 6, 'second');
  server.write(2, 6, 'third');
  const { dms } = await signedIn(server);
  assert.deepEqual(dms.state.conversations.map((c) => [c.peer_name, c.unread]), [['Alan', 2], ['Grace', 1]]);
  assert.equal(dms.state.unread, 3);
});

test('an inbox past the snapshot is read page by page', async () => {
  const server = new DmServer();
  for (let i = 1; i <= 4; i++) server.add(i, 10 + i, `P${i}`, i === 4 ? 'archived' : 'open');
  server.more = true;
  const { dms } = await signedIn(server);
  assert.deepEqual(dms.state.conversations.map((c) => c.id).sort(), [1, 2, 3, 4]);
});

test('until the block list is read the inbox is loading, then says when it cannot be read', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  server.instead.set('GET /v1/blocks', () => ({ status: 503, body: {} }));
  const { dms, clock } = await signedIn(server);
  assert.deepEqual([dms.state.status, dms.state.conversations.length], ['failed', 0]);
  server.instead.clear();
  clock.advance(blocksRetry);
  await rest();
  assert.deepEqual([dms.state.status, dms.state.conversations.length], ['ready', 1]);
});

test('a failed inbox says so and is read again', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  server.instead.set('GET /v1/dms/snapshot', () => ({ status: 503, body: {} }));
  const { dms, clock } = await signedIn(server);
  assert.equal(dms.state.status, 'failed');
  assert.equal(server.sockets.length, 0);
  server.instead.clear();
  clock.advance(retryAfter);
  await rest();
  assert.equal(dms.state.status, 'ready');
  assert.equal(server.sockets.length, 1);
});

// ---- the session: a conversation

test('a conversation shows its newest page, then older ones, each message once', async () => {
  const { conversation, server } = await withGrace(7);
  const c = await conversation();
  assert.deepEqual([bodies(c), c.state.hasOlder], [['m5', 'm6', 'm7'], true]);
  await c.loadOlder();
  await c.loadOlder();
  assert.deepEqual([bodies(c), c.state.hasOlder], [['m1', 'm2', 'm3', 'm4', 'm5', 'm6', 'm7'], false]);
  const asked = server.seen.length;
  await c.loadOlder();
  assert.equal(server.seen.length, asked);
});

test('older messages that cannot be loaded say so and can be asked again', async () => {
  const { conversation, server } = await withGrace(5);
  const c = await conversation();
  server.instead.set('GET /v1/dms/12/messages', () => ({ status: 503, body: {} }));
  await c.loadOlder();
  assert.deepEqual([c.state.olderFailed, c.state.hasOlder], [true, true]);
  server.instead.clear();
  await c.loadOlder();
  assert.deepEqual([c.state.olderFailed, bodies(c).length], [false, 5]);
});

test('a message, an edit and a removal from the other side appear live, without asking', async () => {
  const { conversation, server, dms } = await withGrace(1);
  const c = await conversation();
  const asked = server.of('GET /v1/dms/12/messages');
  const sent = server.write(12, grace, 'live');
  server.push(sent);
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'live']);
  const edited = server.change(sent, { body: 'live, edited', edited_at: '2026-11-19T10:05:00.000Z' });
  server.push({ schema: 'conch.dm_message_edited.v1', message: edited });
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'live, edited']);
  server.push({ schema: 'conch.dm_message_removed.v1', message: server.change(edited, { body: '', removed: true }) });
  // The same frames again add nothing and bring nothing back.
  server.push(sent);
  await rest();
  assert.deepEqual(bodies(c), ['m1', '(removed)']);
  assert.equal(server.of('GET /v1/dms/12/messages'), asked);
  assert.equal(dms.state.conversations[0]?.id, 12);
});

test('after the background, the conversation and the inbox catch up: no gap, no duplicate', async () => {
  const { conversation, server, dms } = await withGrace(2);
  const c = await conversation();
  const socket = server.socket;
  dms.setFront(false);
  assert.equal(socket.closed, true);
  const first = server.write(12, grace, 'away 1');
  for (let i = 2; i <= 6; i++) server.write(12, grace, `away ${i}`);
  server.change(first, { body: 'away 1, edited', edited_at: '2026-11-19T10:05:00.000Z' });
  server.add(13, 6, 'Alan');
  server.write(13, 6, 'hello');
  const asked = server.seen.length;
  await rest();
  assert.equal(server.seen.length, asked, 'nothing is asked in the background');
  dms.setFront(true);
  await rest();
  await server.accept();
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'm2', 'away 1, edited', 'away 2', 'away 3', 'away 4', 'away 5', 'away 6']);
  assert.deepEqual(dms.state.conversations.map((r) => [r.peer_name, r.unread]), [['Alan', 1], ['Grace', 0]]);
});

test('a live message past a gap makes the conversation ask for what it missed', async () => {
  const { conversation, server } = await withGrace(1);
  const c = await conversation();
  server.write(12, grace, 'missed');
  server.push(server.write(12, grace, 'seen'));
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'missed', 'seen']);
});

test('a lost connection is said, everything is asked for meanwhile, and the line goes when it is back', async () => {
  const { conversation, server, dms, clock } = await withGrace(1);
  const c = await conversation();
  assert.equal(dms.state.lost, false);
  server.instead.set('POST /v1/ws-tickets', () => ({ status: 503, body: {} }));
  server.socket.events.onClose(1006);
  assert.equal(dms.state.lost, true);
  server.write(12, grace, 'meanwhile');
  clock.advance(pollEvery);
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'meanwhile']);
  server.instead.clear();
  for (let i = 0; i < 40 && server.sockets.length === 1; i++) {
    clock.advance(1_000);
    await rest();
  }
  await server.accept();
  assert.equal(dms.state.lost, false);
});

test('a server restored from a backup makes the conversation read afresh', async () => {
  const { conversation, server, dms, clock } = await withGrace(3);
  const c = await conversation();
  server.instead.set('GET /v1/dms/12/changes', () => ({ status: 400, body: { code: 'invalid_request', message: 'after is past' } }));
  server.row(12).messages.pop();
  dms.setFront(false);
  dms.setFront(true);
  await rest();
  clock.advance(retryAfter);
  await rest();
  assert.deepEqual(bodies(c), ['m1', 'm2']);
});

// ---- read marks

test('messages are marked read only while the conversation is shown and the app is in front', async () => {
  const { conversation, server, dms } = await withGrace(1);
  const marks = (): number => server.of('PUT /v1/dms/12/read-state');
  server.push(server.write(12, grace, 'not opened'));
  await rest();
  assert.equal(marks(), 0);
  assert.equal(dms.state.unread, 2);
  const c = await conversation();
  assert.equal(marks(), 1);
  assert.equal(dms.state.unread, 0);
  // In the background nothing is marked, and coming back marks what is shown.
  dms.setFront(false);
  server.write(12, grace, 'away');
  await rest();
  assert.equal(marks(), 1);
  dms.setFront(true);
  await rest();
  assert.equal(marks(), 2);
  // An answer that was on its way when the app left the front marks nothing.
  await server.accept();
  const late = Promise.withResolvers<{ status: number; body: unknown }>();
  server.instead.set('GET /v1/dms/12/changes', () => late.promise);
  server.write(12, grace, 'gap');
  server.push(server.write(12, grace, 'seen late'));
  await rest();
  const before = marks();
  dms.setFront(false);
  server.instead.clear();
  server.write(12, grace, 'newer');
  late.resolve({ status: 200, body: { messages: server.row(12).messages.slice(-3) } });
  await rest();
  assert.equal(marks(), before);
  dms.setFront(true);
  await rest();
  assert.equal(marks(), before + 1);
  c.close();
  await server.accept();
  server.push(server.write(12, grace, 'closed'));
  await rest();
  assert.equal(marks(), before + 1);
  assert.equal(dms.state.unread, 1);
});

test('a read mark that got no answer is sent again', async () => {
  const { conversation, server, clock } = await withGrace(1);
  server.instead.set('PUT /v1/dms/12/read-state', () => ({ status: 503, body: {} }));
  await conversation();
  server.instead.clear();
  clock.advance(retryAfter);
  await rest();
  assert.equal(server.row(12).read, server.row(12).messages[0]?.id);
});

// ---- sending

test('a send posts once, shows the stored message once, and moves the conversation up', async () => {
  const { conversation, server, dms } = await withGrace(1);
  const c = await conversation();
  assert.equal(c.send('hello'), true);
  assert.deepEqual(c.state.pending.map((p) => [p.body, p.status]), [['hello', 'sending']]);
  await rest();
  // The author's own copy comes on the stream too.
  server.push(server.row(12).messages.at(-1) ?? {});
  await rest();
  assert.deepEqual([bodies(c), c.state.pending], [['m1', 'hello'], []]);
  assert.equal(server.of('POST /v1/dms/12/messages'), 1);
  assert.equal(dms.state.conversations[0]?.last_message_id, server.row(12).messages.at(-1)?.id);
});

test('blank text is not sent', async () => {
  const { conversation } = await withGrace(1);
  const c = await conversation();
  assert.equal(c.send(' \n'), false);
  assert.deepEqual(c.state.pending, []);
});

test('a send without an answer says so after the deadline, and trying again stores it once', async () => {
  const { conversation, server, clock } = await withGrace(0);
  const c = await conversation();
  // Stored, but the answer never comes.
  server.instead.set('POST /v1/dms/12/messages', () => {
    server.write(12, me, 'once', 'n-1');
    return new Promise(() => undefined);
  });
  c.send('once');
  await rest();
  assert.equal(c.state.pending[0]?.status, 'sending');
  clock.advance(10_000);
  await rest();
  assert.equal(c.state.pending[0]?.status, 'unconfirmed');
  server.instead.clear();
  c.retry('n-1');
  await rest();
  assert.deepEqual([bodies(c), c.state.pending], [['once'], []]);
  assert.equal(server.row(12).messages.length, 1);
  const nonces = server.seen.filter((s) => s.method === 'POST' && s.path.endsWith('/messages')).map((s) => (JSON.parse(String(s.init.body)) as { client_nonce: string }).client_nonce);
  assert.deepEqual(nonces, ['n-1', 'n-1']);
});

test('contact_unavailable keeps the text, gives the one line, and never tries by itself', async () => {
  const { conversation, server, clock } = await withGrace(1);
  const c = await conversation();
  server.instead.set('POST /v1/dms/12/messages', () => ({ status: 403, body: { code: 'contact_unavailable', message: "this person can't be messaged right now" } }));
  c.send('hello?');
  await rest();
  const [send] = c.state.pending;
  assert.ok(send !== undefined);
  assert.equal(pendingLine(send), `Not sent. ${dmWords.unavailable}`);
  clock.advance(60_000);
  await rest();
  assert.equal(server.of('POST /v1/dms/12/messages'), 1);
  assert.equal(c.state.status, 'ready');
  c.discard(send.nonce);
  assert.deepEqual(c.state.pending, []);
});

test('an unsent message and a draft are still there when the conversation is opened again', async () => {
  const { conversation, server, dms } = await withGrace(1);
  const c = await conversation();
  const answer = Promise.withResolvers<{ status: number; body: unknown }>();
  server.instead.set('POST /v1/dms/12/messages', () => answer.promise);
  c.send('slow');
  dms.setDraft(12, 'half a tho');
  c.close();
  const again = await conversation();
  assert.deepEqual([again.state.pending.map((p) => p.body), dms.draft(12)], [['slow'], 'half a tho']);
  const stored = server.write(12, me, 'slow', 'n-1');
  answer.resolve({ status: 200, body: { message: stored } });
  await rest();
  assert.deepEqual([bodies(again), again.state.pending], [['m1', 'slow'], []]);
});

test('with direct messages off the composer closes, and comes back when they are on', async () => {
  const { conversation, server, dms, clock } = await withGrace(1);
  const c = await conversation();
  server.enabled = false;
  await dms.refresh();
  assert.deepEqual([c.state.closed, c.state.canWrite], ['off', false]);
  server.enabled = true;
  clock.advance(pollEvery);
  await rest();
  assert.equal(c.state.canWrite, true);
});

// ---- blocks

test("a blocked person's conversation is not in the inbox, and its composer is closed", async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  server.write(12, grace, 'hi');
  server.blocked.add(grace);
  const { dms } = await signedIn(server);
  assert.deepEqual([dms.state.status, dms.state.conversations, dms.state.unread], ['ready', [], 0]);
  const c = dms.conversation(12);
  await rest();
  assert.deepEqual([c.state.closed, c.state.canWrite, c.send('x')], ['blocked', false, false]);
});

test('a server without the block signal: a block made in the browser applies within a minute while a direct message screen is up, and only then is it asked for', async () => {
  const { conversation, server, dms, clock } = await withGrace(1);
  const reads = (): number => server.of('GET /v1/blocks');
  const before = reads();
  clock.advance(5 * blocksEvery);
  await rest();
  assert.equal(reads(), before);
  const gone = dms.screenShown();
  const c = await conversation();
  server.blocked.add(grace);
  clock.advance(blocksEvery);
  await rest();
  assert.deepEqual([dms.state.conversations.length, c.state.closed], [0, 'blocked']);
  server.blocked.clear();
  clock.advance(blocksEvery);
  await rest();
  assert.deepEqual([dms.state.conversations.length, c.state.closed], [1, null]);
  // Still so after the app was away.
  dms.setFront(false);
  dms.setFront(true);
  await rest();
  server.blocked.add(grace);
  clock.advance(blocksEvery);
  await rest();
  assert.deepEqual([dms.state.conversations.length, c.state.closed], [0, 'blocked']);
  gone();
  clock.advance(blocksEvery);
  const after = reads();
  clock.advance(5 * blocksEvery);
  await rest();
  assert.equal(reads(), after);
});

test('a server that sends the block signal on the stream is heard at once', async () => {
  const { server, dms } = await withGrace(1);
  server.blocked.add(grace);
  const before = server.of('GET /v1/blocks');
  server.push({ schema: 'conch.blocks_changed.v1' });
  await rest();
  assert.deepEqual([dms.state.conversations.length, server.of('GET /v1/blocks') - before], [0, 1]);
});

test('block signals that come during a read lead to one more read after it, not one each', async () => {
  const { server } = await withGrace(1);
  const before = server.of('GET /v1/blocks');
  const give = held(server, 'GET /v1/blocks');
  for (let i = 0; i < 4; i++) server.push({ schema: 'conch.blocks_changed.v1' });
  await rest();
  assert.equal(server.of('GET /v1/blocks') - before, 1);
  server.instead.clear();
  give({ status: 200, body: { blocks: [], limit: 1000 } });
  await rest();
  assert.equal(server.of('GET /v1/blocks') - before, 2);
});

test('who is blocked comes from the list alone, whatever a block signal carries', async () => {
  const { server, dms } = await withGrace(1);
  server.push({ schema: 'conch.blocks_changed.v1', principal_id: grace, blocks: [{ principal_id: grace }] });
  await rest();
  assert.deepEqual([dms.state.conversations.length, dms.blocks.state.list], [1, []]);
});

test('the block list is read when the stream opens, since a change before that is not sent again', async () => {
  const { server, dms, clock } = await withGrace(1);
  server.socket.events.onClose(1006, '');
  server.blocked.add(grace);
  await rest();
  assert.equal(dms.state.conversations.length, 1);
  clock.advance(firstDelay);
  await rest();
  const before = server.of('GET /v1/blocks');
  server.socket.events.onOpen();
  await rest();
  assert.deepEqual([dms.state.conversations.length, server.of('GET /v1/blocks') - before], [0, 1]);
});

test('with a direct message screen up the block list is read once a minute, not more often', async () => {
  const { server, dms, clock } = await withGrace(1);
  dms.screenShown();
  await rest();
  const before = server.of('GET /v1/blocks');
  for (let s = 0; s < 55; s += 5) {
    clock.advance(5_000);
    server.push({ schema: 'conch.heartbeat.v1' });
    await rest();
  }
  assert.equal(server.of('GET /v1/blocks') - before, 0);
  clock.advance(5_000);
  await rest();
  assert.equal(server.of('GET /v1/blocks') - before, 1);
});

// ---- people

test('"New message" gathers people from the channels and opens the conversation', async () => {
  const server = new DmServer();
  const at = '2026-11-19T10:00:00.000Z';
  server.members = {
    general: [{ principal_id: me, name: 'Ada', kind: 'human', created_at: at }, { principal_id: grace, name: 'Grace', kind: 'human', created_at: at }],
    robots: [{ principal_id: 9, name: 'builder', kind: 'agent', created_at: at }],
  };
  const { dms } = await signedIn(server);
  assert.deepEqual(await dms.people(), { people: [{ id: grace, name: 'Grace' }], incomplete: false });
  server.instead.set('GET /v1/channels/robots/members', () => ({ status: 503, body: {} }));
  assert.equal((await dms.people())?.incomplete, true);
  server.instead.set('GET /v1/channels/general/members', () => ({ status: 503, body: {} }));
  assert.equal(await dms.people(), null);
  const opened = await dms.openWith(grace);
  assert.ok(opened.ok);
  assert.deepEqual(dms.state.conversations.map((c) => c.id), [opened.value.id]);
  assert.deepEqual(server.seen.filter((s) => s.method === 'POST' && s.path === '/v1/dms').map((s) => s.init.body), [JSON.stringify({ peer_id: grace })]);
});

// ---- endings

test("the DM guard's refusal is final for the sign-in: no socket, and nothing asked again", async () => {
  const server = new DmServer();
  server.instead.set('GET /v1/dms/snapshot', () => ({ status: 403, body: { code: 'own_sign_in_required', message: 'direct messages need your own sign-in' } }));
  const { dms, api, clock } = await signedIn(server);
  assert.equal(dms.state.status, 'own_sign_in_required');
  assert.equal(server.sockets.length, 0);
  const asked = server.seen.length;
  dms.screenShown();
  dms.tryAgain();
  dms.setFront(false);
  dms.setFront(true);
  clock.advance(10 * 60_000);
  await rest();
  assert.deepEqual(await api.dmSnapshot(), { ok: false, failure: 'own_sign_in_required' });
  assert.deepEqual(await api.openPersonSocket({ onOpen: () => undefined, onFrame: () => undefined, onClose: () => undefined }), { ok: false, final: true });
  assert.equal(server.seen.length, asked);
  // Another sign-in is asked afresh.
  server.instead.clear();
  api.signOut();
  api.restore('http://example.test:1', 'my-own-bearer');
  dms.start(me);
  await rest();
  assert.equal(dms.state.status, 'ready');
});

test('the guard refusing later, on a send, ends direct messages for the sign-in too', async () => {
  const { conversation, server, dms, clock } = await withGrace(1);
  const c = await conversation();
  server.instead.set('POST /v1/dms/12/messages', () => ({ status: 403, body: { code: 'own_sign_in_required', message: 'direct messages need your own sign-in' } }));
  c.send('x');
  await rest();
  assert.deepEqual([dms.state.status, c.state.status, server.socket.closed], ['own_sign_in_required', 'gone', true]);
  const asked = server.seen.length;
  clock.advance(10 * 60_000);
  await rest();
  assert.equal(server.seen.length, asked);
});

// Another person's sign-in, made while one is held.
const signIn = {
  principal: { id: grace, kind: 'human', name: 'Grace', created_at: '2026-11-19T10:00:00.000Z' },
  credential: { id: 2, principal_id: grace, label: 'phone', created_at: '2026-11-19T10:00:00.000Z' },
  token: 'grace-bearer',
};
const ways: readonly { name: string; end: (s: Setup) => Promise<void> | void; signals: string[] }[] = [
  { name: 'sign-out', end: (s) => s.api.signOut(), signals: [] },
  {
    name: 'a 401',
    end: async (s) => {
      s.server.instead.set('GET /v1/whoami', () => ({ status: 401, body: {} }));
      await s.api.whoami();
    },
    signals: ['whoami_401'],
  },
  {
    name: 'a revoked credential (the stream closed with 1008)',
    end: async (s) => {
      s.server.instead.set('GET /v1/whoami', () => ({ status: 401, body: {} }));
      s.server.socket.closed = true;
      s.server.socket.events.onClose(1008, 'credential invalid');
      await rest();
    },
    signals: ['whoami_401'],
  },
  {
    name: 'a password sign-in over the one held',
    end: async (s) => {
      s.server.instead.set('POST /v1/login', () => ({ status: 200, body: { next: 'signed_in', ...signIn } }));
      assert.equal((await s.api.login('Grace', 'pw')).ok, true);
    },
    signals: [],
  },
  {
    name: 'a sign-in link over the one held',
    end: async (s) => {
      s.server.instead.set('POST /v1/sign-in-links/redeem', () => ({ status: 200, body: signIn }));
      assert.equal((await s.api.redeemSignInLink('conch_sil_x')).ok, true);
    },
    signals: [],
  },
  { name: 'another server', end: (s) => s.api.setServer('https://other.test'), signals: [] },
];
for (const way of ways) {
  test(`${way.name} forgets everything, and a late answer brings nothing back`, async () => {
    const setup = await withGrace(3);
    const { dms, server, clock } = setup;
    const c = await setup.conversation();
    dms.setDraft(12, 'draft');
    const late = Promise.withResolvers<{ status: number; body: unknown }>();
    server.instead.set('GET /v1/dms/12/messages', () => late.promise);
    server.instead.set('GET /v1/dms/snapshot', () => late.promise);
    server.instead.set('POST /v1/dms/12/messages', () => late.promise);
    void c.loadOlder();
    void dms.refresh();
    c.send('never seen');
    const socket = server.socket;
    await way.end(setup);
    late.resolve({ status: 200, body: server.snapshot() });
    await rest();
    assert.deepEqual([dms.state.conversations, dms.state.status, dms.draft(12), dms.blocks.state.loaded], [[], 'loading', '', false]);
    assert.deepEqual([c.state.messages, c.state.pending, c.state.conversation], [[], [], null]);
    assert.equal(socket.closed, true);
    assert.deepEqual(setup.signals, way.signals);
    const asked = server.seen.length;
    clock.advance(10 * 60_000);
    await rest();
    assert.equal(server.seen.length, asked);
    assert.equal(clock.pending, 0);
    // The next sign-in finds nothing of the last one, not even an unsent message.
    server.instead.clear();
    setup.api.restore('http://example.test:1', 'the-next-bearer');
    dms.start(me);
    await rest();
    const again = dms.conversation(12);
    await rest();
    assert.deepEqual([again.state.pending, again.state.status, dms.draft(12)], [[], 'ready', '']);
  });
}

test('a stream the server closed with 1008 is tried again, slowly, when the credential still works', async () => {
  const { server, dms, clock } = await withGrace(1);
  server.socket.events.onClose(1008, 'credential invalid');
  await rest();
  assert.equal(dms.state.lost, true);
  clock.advance(29_000);
  await rest();
  assert.equal(server.sockets.length, 1);
  clock.advance(1_000);
  await rest();
  assert.equal(server.sockets.length, 2);
});

// ---- editing and removing one's own messages (#3334)

// One message of each side, the viewer's own first.
async function withBoth(): Promise<Setup & { c: Conversation; mine: DMMessageV1; theirs: DMMessageV1 }> {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const mine = server.write(12, me, 'helo');
  const theirs = server.write(12, grace, 'hi');
  const setup = await signedIn(server);
  const c = setup.dms.conversation(12);
  await rest();
  return { ...setup, c, mine, theirs };
}

test('an edit is saved, drawn once, and marked', async () => {
  const { c, mine, server } = await withBoth();
  c.begin('edit', mine.id);
  assert.deepEqual([c.state.change?.kind, c.state.change?.text], ['edit', 'helo']);
  // Nothing changed yet, or nothing left: there is nothing to save.
  await c.confirm();
  c.type('  ');
  await c.confirm();
  assert.equal(server.of(`PATCH /v1/dms/12/messages/${mine.id}`), 0);
  c.type('hello');
  await c.confirm();
  await rest();
  assert.deepEqual([bodies(c), c.state.messages[0]?.edited_at !== undefined, c.state.change], [['hello', 'hi'], true, null]);
});

test('a removal is asked first, and shows the server\'s tombstone', async () => {
  const { c, mine, server } = await withBoth();
  const route = `DELETE /v1/dms/12/messages/${mine.id}`;
  c.begin('remove', mine.id);
  assert.deepEqual([c.state.change?.kind, server.of(route)], ['remove', 0]);
  c.stop();
  assert.deepEqual([c.state.change, bodies(c)], [null, ['helo', 'hi']]);
  c.begin('remove', mine.id);
  await c.confirm();
  await rest();
  assert.equal(server.of(route), 1);
  assert.deepEqual([bodies(c), c.state.messages[0]?.body, c.state.change], [['(removed)', 'hi'], 'This message was removed by its author.', null]);
});

test('only one\'s own message that still stands can be changed', async () => {
  const { c, mine, theirs, server } = await withBoth();
  for (const kind of ['edit', 'remove'] as const) {
    c.begin(kind, theirs.id);
    assert.equal(c.state.change, null);
  }
  server.push(server.remove(mine));
  await rest();
  c.begin('edit', mine.id);
  assert.equal(c.state.change, null);
});

const kept: [string, 'edit' | 'remove', { status: number; body: unknown }, string][] = [
  ['too late to edit', 'edit', { status: 409, body: { code: 'message_edit_window_closed', message: 'this message is more than an hour old and can no longer be edited' } }, 'Not changed. The server said: this message is more than an hour old and can no longer be edited'],
  ['refused', 'edit', { status: 403, body: { code: 'forbidden', message: 'only the author can change a direct message' } }, 'Not changed. The server said: only the author can change a direct message'],
  ['no answer to an edit', 'edit', { status: 500, body: undefined }, 'Not changed. No answer from the server.'],
  ['no answer to a removal', 'remove', { status: 500, body: undefined }, 'Not removed. No answer from the server.'],
];
for (const [name, kind, answer, line] of kept) {
  test(`a change that failed says so and keeps what was typed: ${name}`, async () => {
    const { c, mine, server } = await withBoth();
    server.instead.set(`${kind === 'edit' ? 'PATCH' : 'DELETE'} /v1/dms/12/messages/${mine.id}`, () => answer);
    c.begin(kind, mine.id);
    if (kind === 'edit') c.type('hello');
    await c.confirm();
    await rest();
    assert.deepEqual([c.state.status, c.state.change?.problem, c.state.change?.busy], ['ready', line, false]);
    assert.equal(c.state.change?.text, kind === 'edit' ? 'hello' : 'helo');
    server.instead.clear();
    await c.confirm();
    await rest();
    assert.deepEqual([c.state.change, bodies(c)[0]], [null, kind === 'edit' ? 'hello' : '(removed)']);
  });
}

test('a message removed on another device leaves what was typed to copy, and the conversation open', async () => {
  const { c, mine, server } = await withBoth();
  c.begin('edit', mine.id);
  c.type('hello');
  // The phone was not told: the server refuses the edit, and the phone asks.
  server.remove(mine);
  await c.confirm();
  await rest();
  assert.deepEqual([c.state.status, bodies(c), c.state.change?.text, c.state.change?.away], ['ready', ['(removed)', 'hi'], 'hello', 'removed']);
  // It cannot be saved any more, only discarded.
  const asked = server.of(`PATCH /v1/dms/12/messages/${mine.id}`);
  await c.confirm();
  assert.equal(server.of(`PATCH /v1/dms/12/messages/${mine.id}`), asked);
  c.stop();
  assert.equal(c.state.change, null);
});

// What became of the message while an edit of it was open or waiting. Each is
// tried with the conversation left and opened again, and with it on the screen.
const meanwhile: [string, (s: Awaited<ReturnType<typeof withBoth>>) => DMMessageV1, object][] = [
  ['changed elsewhere', ({ server, mine }) => server.change(mine, { body: 'from the laptop' }), { text: 'hello', was: 'from the laptop', changed: true, away: null }],
  ['the same text in a newer revision', ({ server, mine }) => server.change(mine, {}), { text: 'hello', was: 'helo', changed: false, away: null }],
  ['removed', ({ server, mine }) => server.remove(mine), { text: 'hello', was: 'helo', changed: false, away: 'removed' }],
];
for (const [name, act, want] of meanwhile) {
  for (const left of [true, false]) {
    test(`an edit never replaces a newer text without a word: ${name}, ${left ? 'while it was waiting' : 'while it was open'}`, async () => {
      const setup = await withBoth();
      const { dms, mine, server } = setup;
      server.add(15, 9, 'Linus');
      setup.c.begin('edit', mine.id);
      setup.c.type('hello');
      if (left) dms.conversation(15);
      const now = act(setup);
      if (!left) server.push(now);
      const c = left ? dms.conversation(12) : setup.c;
      await rest();
      const { text, was, changed, away } = c.state.change ?? {};
      assert.deepEqual({ text, was, changed, away }, want);
      assert.equal(server.of(`PATCH /v1/dms/12/messages/${mine.id}`), 0);
      // Once it was shown, a save replaces it; what is removed stays removed.
      await c.confirm();
      await rest();
      assert.equal(bodies(c)[0], now.removed === true ? '(removed)' : 'hello');
    });
  }
}

test('an edit with nothing typed follows the message', async () => {
  const { c, mine, server } = await withBoth();
  c.begin('edit', mine.id);
  server.push(server.change(mine, { body: 'from the laptop' }));
  await rest();
  assert.deepEqual([c.state.change?.text, c.state.change?.was, c.state.change?.changed], ['from the laptop', 'from the laptop', false]);
});

test('a save whose answer was lost is seen to have got through, and is no newer text to the one who wrote it', async () => {
  for (const more of [false, true]) {
    const { c, mine, server } = await withBoth();
    server.instead.set(`PATCH /v1/dms/12/messages/${mine.id}`, () => ({ status: 500, body: undefined }));
    c.begin('edit', mine.id);
    c.type('hello');
    await c.confirm();
    assert.equal(c.state.change?.problem, 'Not changed. No answer from the server.');
    if (more) c.type('hello there');
    server.push(server.change(mine, { body: 'hello' }));
    await rest();
    assert.deepEqual([c.state.change?.text, c.state.change?.changed], more ? ['hello there', false] : [undefined, undefined]);
  }
});

test('with direct messages off an edit ends, and one\'s own message can still be removed', async () => {
  const { c, dms, mine, server } = await withBoth();
  c.begin('edit', mine.id);
  server.enabled = false;
  await dms.refresh();
  await rest();
  assert.equal(c.state.change, null);
  c.begin('edit', mine.id);
  assert.equal(c.state.change, null);
  c.begin('remove', mine.id);
  await c.confirm();
  await rest();
  assert.deepEqual(bodies(c), ['(removed)', 'hi']);
});

for (const away of [false, true]) {
  test(`the other person's edit and removal show ${away ? 'after a stay in the background' : 'live'}`, async () => {
    const { c, dms, theirs, server } = await withBoth();
    const second = server.write(12, grace, 'oops');
    server.push(second);
    await rest();
    if (away) dms.setFront(false);
    const edited = server.change(theirs, { body: 'hi there', edited_at: '2026-11-19T11:00:00.000Z' });
    const removed = server.remove(second);
    if (away) dms.setFront(true);
    else {
      const asked = server.of('GET /v1/dms/12/changes');
      server.push(edited);
      server.push(removed);
      assert.deepEqual([bodies(c), server.of('GET /v1/dms/12/changes')], [['helo', 'hi there', '(removed)'], asked + 1]);
    }
    await rest();
    assert.deepEqual(bodies(c), ['helo', 'hi there', '(removed)']);
  });
}

// ---- led away by a notification (#3338)

test('an unsent text and an open edit wait for their conversation when a notification leads to another', async () => {
  const { c, dms, mine, server } = await withBoth();
  server.add(15, 9, 'Linus');
  dms.setDraft(12, 'half a sent');
  c.begin('edit', mine.id);
  c.type('hello, wor');
  assert.equal(dms.show(15), false);
  const other = dms.conversation(15);
  await rest();
  assert.deepEqual([other.state.status, other.state.change, dms.draft(15)], ['ready', null, '']);
  const back = dms.conversation(12);
  await rest();
  assert.deepEqual([dms.draft(12), back.state.change?.text, back.state.change?.was, back.state.change?.kind], ['half a sent', 'hello, wor', 'helo', 'edit']);
  await back.confirm();
  await rest();
  assert.deepEqual([bodies(back), back.state.change], [['hello, wor', 'hi'], null]);
  // Saved, it is not there again.
  const again = dms.conversation(12);
  await rest();
  assert.equal(again.state.change, null);
});

test('an edit that was being saved when its conversation was left is done, or still there', async () => {
  for (const saved of [true, false]) {
    const { c, dms, mine, server } = await withBoth();
    server.add(15, 9, 'Linus');
    c.begin('edit', mine.id);
    c.type('hello');
    const answer = held(server, `PATCH /v1/dms/12/messages/${mine.id}`);
    void c.confirm();
    dms.conversation(15);
    if (saved) server.change(mine, { body: 'hello', edited_at: '2026-11-19T11:00:00.000Z' });
    answer({ status: saved ? 200 : 500, body: undefined });
    await rest();
    const back = dms.conversation(12);
    await rest();
    assert.deepEqual([back.state.change?.text, back.state.change?.busy], saved ? [undefined, undefined] : ['hello', false]);
  }
});

test('an edit known to be saved does not come back, whatever became of its message', async () => {
  const later: [string, (s: Awaited<ReturnType<typeof withBoth>>) => void][] = [
    ['changed on another device', ({ server, mine }) => { server.change(mine, { body: 'from the laptop' }); }],
    ['no longer on the first page', ({ server }) => { for (const n of [1, 2, 3, 4]) server.write(12, grace, `more ${n}`); }],
  ];
  for (const [name, act] of later) {
    for (const reopened of [false, true]) {
      const setup = await withBoth();
      const { c, dms, mine, server } = setup;
      server.add(15, 9, 'Linus');
      c.begin('edit', mine.id);
      c.type('hello');
      const answer = held(server, `PATCH /v1/dms/12/messages/${mine.id}`);
      void c.confirm();
      dms.conversation(15);
      const saved = server.change(mine, { body: 'hello' });
      act(setup);
      // The answer can come before the conversation is opened again, or after.
      let back = reopened ? dms.conversation(12) : null;
      await rest();
      if (reopened) assert.equal(back?.state.change?.text, 'hello', name);
      answer({ status: 200, body: { message: saved } });
      await rest();
      back ??= dms.conversation(12);
      await rest();
      assert.deepEqual([back.state.status, back.state.change], ['ready', null], `${name}, ${String(reopened)}`);
    }
  }
});

test('an edit whose message is not loaded keeps its text, and goes on once the message is', async () => {
  const { c, dms, mine, server } = await withBoth();
  server.add(15, 9, 'Linus');
  c.begin('edit', mine.id);
  c.type('hello');
  dms.conversation(15);
  for (const n of [1, 2, 3, 4]) server.write(12, grace, `more ${n}`);
  const back = dms.conversation(12);
  await rest();
  assert.deepEqual([back.state.change?.text, back.state.change?.away], ['hello', 'unloaded']);
  await back.confirm();
  assert.equal(server.of(`PATCH /v1/dms/12/messages/${mine.id}`), 0);
  await back.loadOlder();
  assert.deepEqual([back.state.change?.text, back.state.change?.away], ['hello', null]);
  await back.confirm();
  await rest();
  assert.deepEqual([bodies(back)[0], back.state.change], ['hello', null]);
});

test('an edit waits also when its conversation is left while it is read again, or could not be', async () => {
  for (const status of ['loading', 'failed'] as const) {
    const { c, dms, mine, server } = await withBoth();
    server.add(15, 9, 'Linus');
    c.begin('edit', mine.id);
    c.type('hello');
    const answer = held(server, 'GET /v1/dms/12');
    c.reload();
    if (status === 'failed') answer({ status: 500, body: undefined });
    await rest();
    assert.equal(c.state.status, status);
    dms.conversation(15);
    // Opened, and left again before it was read: it still waits.
    dms.conversation(12);
    dms.conversation(15);
    server.instead.clear();
    const back = dms.conversation(12);
    await rest();
    assert.deepEqual([back.state.status, back.state.change?.text], ['ready', 'hello'], status);
  }
});

const notKept: [string, (s: Awaited<ReturnType<typeof withBoth>>) => Promise<void> | void][] = [
  ['nothing typed', () => undefined],
  ['it was cancelled', ({ c }) => { c.type('x'); c.stop(); }],
  ['it was a removal', ({ c, mine }) => { c.stop(); c.begin('remove', mine.id); }],
  ['nothing typed, and the message was removed meanwhile', ({ mine, server, dms }) => { dms.conversation(15); server.remove(mine); }],
  ['signed out meanwhile', async ({ c, dms }) => { c.type('x'); dms.conversation(15); dms.end(); dms.start(me); await rest(); }],
];
for (const [name, act] of notKept) {
  test(`an edit does not wait: ${name}`, async () => {
    const setup = await withBoth();
    setup.server.add(15, 9, 'Linus');
    setup.c.begin('edit', setup.mine.id);
    await act(setup);
    setup.dms.conversation(15);
    await rest();
    const back = setup.dms.conversation(12);
    await rest();
    assert.deepEqual([back.state.status, back.state.change], ['ready', null]);
  });
}

test('a notification of the conversation that is open leaves it as it is, and puts it before its search', async () => {
  const { c, dms, mine, server } = await withBoth();
  c.begin('edit', mine.id);
  c.type('hello');
  dms.openSearch();
  const asked = server.of('GET /v1/dms/12');
  assert.equal(dms.show(12), true);
  assert.deepEqual([c.state.search.open, c.state.change?.text, server.of('GET /v1/dms/12')], [false, 'hello', asked]);
  // One the server no longer showed has to be made anew.
  server.instead.set('GET /v1/dms/12/changes', () => ({ status: 404, body: { code: 'dm_not_found', message: 'x' } }));
  dms.setFront(false);
  dms.setFront(true);
  await rest();
  assert.deepEqual([c.state.status, dms.show(12)], ['gone', false]);
});

test('the push path is told of each change of the block list: read, made here, made elsewhere', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const { dms, api } = await signedIn(server);
  const told: unknown[] = [];
  const teller = new Teller({
    session: () => ({ origin: api.server, principalId: dms.me }),
    secret: () => api.secret,
    preferences: () => api.notificationPreferences(),
    status: () => Promise.resolve({ state: 'on' }),
    tell: (_origin, _principal, what) => {
      told.push(what.blocked);
      return Promise.resolve();
    },
  });
  dms.subscribe(() => {
    teller.blocks(dms.blocks.state);
  });
  await dms.blocks.refresh();
  await dms.blocks.set({ id: grace, name: 'Grace' }, true);
  await rest();
  assert.deepEqual([told[0], told.at(-1)], [[], [grace]]);
  server.blocked.clear();
  server.blocked.add(9);
  server.push({ schema: 'conch.blocks_changed.v1' });
  await rest();
  assert.deepEqual(told.at(-1), [9]);
});

// ---- what may never be written down

test('a whole direct message session leaves no text, name, person or conversation in the log', async () => {
  const text = 'the cake is hidden';
  const name = 'Grace Hopper';
  const [person, conversation] = [90417, 80532];
  const diagnostics = new Diagnostics(500);
  const server = new DmServer();
  server.add(conversation, person, name);
  server.write(conversation, person, text);
  const { dms, notes, clock } = await signedIn(server, (line) => {
    diagnostics.add('http', line);
  });
  const c = dms.conversation(conversation);
  await rest();
  c.send(`${text}, I said`);
  await rest();
  server.instead.set(`POST /v1/dms/${conversation}/messages`, () => ({ status: 403, body: { code: 'contact_unavailable', message: text } }));
  c.send(text);
  server.push({ schema: 'conch.dm_message.v1', id: 'broken', conversation_id: conversation, body: text });
  server.instead.set(`GET /v1/dms/${conversation}/changes`, () => Promise.reject(new Error(`${text} ${name} ${person} ${conversation}`)));
  server.socket.events.onClose(1006, `${conversation} ${name}`);
  clock.advance(pollEvery);
  await rest();
  await dms.openWith(person);
  const out = diagnostics.export();
  assert.ok(notes.length > 8);
  // Before the redaction as well as after it: nothing is given to the log.
  for (const line of [out, notes.join('\n')]) for (const value of [text, name, String(person), String(conversation)]) assert.ok(!line.includes(value), `${value} in ${line}`);
  assert.match(out, /http: postDmMessage: 403/);
});

test('every request has the bearer in its header, not in its address, and says no-store', async () => {
  const { conversation, server } = await withGrace(2);
  const c = await conversation();
  c.send('x');
  await rest();
  assert.ok(server.seen.length > 6);
  for (const { url, init } of server.seen) {
    assert.ok(!url.includes('the-bearer'), url);
    assert.equal(init.headers.Authorization, 'Bearer the-bearer');
    assert.equal(init.headers['Cache-Control'], 'no-store', url);
  }
  for (const { url } of server.sockets) assert.match(url, /^ws:\/\/example\.test:1\/v1\/events\/person\/ws\?ticket=conch_wst_\d+$/);
});
