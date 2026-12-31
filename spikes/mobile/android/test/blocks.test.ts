/// <reference types="node" />
// Blocking and unblocking (#3336): the changes to the block list
// (src/logic/blocks.ts) through the session, against the stand-in server.
import test from 'node:test';
import assert from 'node:assert/strict';
import { blockExplanation, blockLine } from '../src/logic/blocks';
import { dmWords, type DmRefusal } from '../src/logic/dm';
import { DmServer, held, me, rest, signedIn, type Answer, type Setup } from './dmServer';

const grace = { id: 5, name: 'Grace' };
const other = { id: 6, name: 'Margaret' };
const put = 'PUT /v1/blocks/5';
const remove = 'DELETE /v1/blocks/5';
const list = 'GET /v1/blocks';

const failed: Answer = { status: 500, body: { code: 'internal', message: 'internal error' } };

async function two(): Promise<Setup> {
  const server = new DmServer();
  server.add(12, grace.id, grace.name);
  server.add(13, other.id, other.name);
  server.write(12, grace.id, 'hello');
  return signedIn(server);
}
const inbox = (s: Setup): number[] => s.dms.state.conversations.map((c) => c.id).sort();
const entry = { principal_id: grace.id, name: grace.name, kind: 'human', created_at: '2026-11-19T10:00:00.000Z' };

test('a blocked person leaves the inbox with the server’s answer, and unblocking brings them back', async () => {
  const s = await two();
  const give = held(s.server, put);
  const done = s.dms.blocks.set(grace, true);
  // Asked, not yet answered: the server has no block, and none is shown.
  assert.deepEqual([inbox(s), s.dms.blocks.state.changing.get(grace.id), s.dms.blocks.state.blocked.has(grace.id)], [[12, 13], true, false]);
  s.server.blocked.add(grace.id);
  give({ status: 200, body: entry });
  await done;
  // At once, before the list is read again.
  assert.deepEqual([inbox(s), s.dms.state.unread, s.dms.blocks.state.changing.size], [[13], 0, 0]);
  assert.deepEqual(s.dms.blocks.state.list.map((b) => b.name), ['Grace']);
  s.server.instead.clear();
  await rest();
  await s.dms.blocks.set(grace, false);
  await rest();
  assert.deepEqual([inbox(s), s.server.blocked.size, s.dms.blocks.state.list.length, s.dms.state.unread], [[12, 13], 0, 0, 1]);
});

test('a block holds after the app starts again, since it is the server’s list', async () => {
  const s = await two();
  await s.dms.blocks.set(grace, true);
  const again = await signedIn(s.server);
  assert.deepEqual(inbox(again), [13]);
});

test('pressing twice asks once, and another person can be blocked meanwhile', async () => {
  const s = await two();
  const give = held(s.server, put);
  const first = s.dms.blocks.set(grace, true);
  await s.dms.blocks.set(grace, true);
  await s.dms.blocks.set(grace, false);
  await s.dms.blocks.set(other, true);
  assert.deepEqual([s.server.of(put), s.server.of(remove), inbox(s)], [1, 0, [12]]);
  s.server.blocked.add(grace.id);
  give({ status: 200, body: entry });
  await first;
  await rest();
  assert.deepEqual(inbox(s), []);
});

const refused: readonly { name: string; answer: Answer; line: RegExp }[] = [
  { name: 'a full list', answer: { status: 409, body: { code: 'block_limit_reached', message: 'x' } }, line: /Grace was not blocked\. Your block list is full/ },
  { name: 'too many changes', answer: { status: 429, body: { code: 'rate_limited', message: 'x' } }, line: /Grace was not blocked\. You changed your block list many times/ },
  { name: 'nobody the server knows', answer: { status: 404, body: { code: 'principal_not_found', message: 'x' } }, line: /Grace was not blocked\. The server cannot find/ },
  { name: 'another refusal', answer: { status: 400, body: { code: 'invalid_request', message: 'x' } }, line: /Grace was not blocked\. The server refused it/ },
];
for (const c of refused) {
  test(`a refused block shows why and changes nothing: ${c.name}`, async () => {
    const s = await two();
    s.server.instead.set(put, () => c.answer);
    await s.dms.blocks.set(grace, true);
    await rest();
    assert.match(s.dms.blocks.state.problem?.line ?? '', c.line);
    assert.deepEqual([inbox(s), s.dms.blocks.state.blocked.size, s.dms.blocks.state.changing.size], [[12, 13], 0, 0]);
  });
}

for (const reached of [true, false]) {
  test(`a block without an answer: the list is read, and ${reached ? 'the block the server has is shown' : 'none is shown'}`, async () => {
    const s = await two();
    s.server.instead.set(put, () => {
      if (reached) s.server.blocked.add(grace.id);
      return failed;
    });
    await s.dms.blocks.set(grace, true);
    await rest();
    assert.deepEqual([inbox(s), s.dms.blocks.state.blocked.has(grace.id)], [reached ? [13] : [12, 13], reached]);
    if (reached) assert.equal(s.dms.blocks.state.problem, null);
    else assert.match(s.dms.blocks.state.problem?.line ?? '', /No answer from the server, so Grace may not be blocked/);
  });
}

test('an unblock without an answer leaves the person blocked until the server says otherwise', async () => {
  const s = await two();
  await s.dms.blocks.set(grace, true);
  s.server.instead.set(remove, () => failed);
  s.server.instead.set(list, () => failed);
  await s.dms.blocks.set(grace, false);
  await rest();
  assert.deepEqual([inbox(s), s.dms.blocks.state.failed], [[13], true]);
  assert.match(s.dms.blocks.state.problem?.line ?? '', /may not be unblocked/);
});

test('a list read before the block does not undo it on the screen', async () => {
  const s = await two();
  const old = held(s.server, list);
  void s.dms.blocks.refresh();
  await rest();
  await s.dms.blocks.set(grace, true);
  assert.deepEqual(inbox(s), [13]);
  s.server.instead.clear();
  old({ status: 200, body: { blocks: [], limit: 1000 } });
  for (let i = 0; i < 40; i++) {
    await Promise.resolve();
    assert.deepEqual(inbox(s), [13]);
  }
  await rest();
  assert.deepEqual(inbox(s), [13]);
});

test('why a block failed is kept until a screen has shown it, and a later try clears it', async () => {
  const s = await two();
  s.server.instead.set(put, () => ({ status: 400, body: { code: 'invalid_request', message: 'x' } }));
  await s.dms.blocks.set(grace, true);
  await rest();
  assert.notEqual(s.dms.blocks.state.problem, null);
  s.dms.blocks.seen();
  assert.equal(s.dms.blocks.state.problem, null);
  await s.dms.blocks.set(grace, true);
  s.server.instead.clear();
  await s.dms.blocks.set(grace, true);
  assert.deepEqual([s.dms.blocks.state.problem, inbox(s)], [null, [13]]);
});

test('the block signal while a block is on its way is harmless', async () => {
  const s = await two();
  const give = held(s.server, put);
  const done = s.dms.blocks.set(grace, true);
  s.server.blocked.add(grace.id);
  s.server.push({ schema: 'conch.blocks_changed.v1' });
  await rest();
  assert.deepEqual(inbox(s), [13]);
  give({ status: 200, body: entry });
  await done;
  await rest();
  assert.deepEqual([inbox(s), s.dms.blocks.state.list.length, s.dms.blocks.state.changing.size], [[13], 1, 0]);
});

test('a block answered after signing out changes nothing for who signs in next', async () => {
  const s = await two();
  const give = held(s.server, put);
  const done = s.dms.blocks.set(grace, true);
  s.dms.end();
  s.dms.start(me);
  await rest();
  give({ status: 403, body: { code: 'own_sign_in_required', message: 'x' } });
  await done;
  await rest();
  assert.deepEqual([s.dms.state.status, s.dms.blocks.state.changing.size, s.dms.blocks.state.problem], ['ready', 0, null]);
});

test('the guard refusing a block ends direct messages for the sign-in', async () => {
  const s = await two();
  s.server.instead.set(put, () => ({ status: 403, body: { code: 'own_sign_in_required', message: 'x' } }));
  await s.dms.blocks.set(grace, true);
  await rest();
  assert.equal(s.dms.state.status, 'own_sign_in_required');
});

test('what a block does is said without a reason to the other person', () => {
  const said = blockExplanation.join(' ');
  assert.match(said, /They are not told/);
  const answer = (failure: DmRefusal['failure']): DmRefusal => ({ ok: false, failure });
  assert.match(blockLine('Grace', false, answer('refused')), /^Grace was not unblocked\./);
  // The one line for "unavailable" is the server's, and stays as it was.
  assert.doesNotMatch(dmWords.unavailable, /block/i);
  assert.match(dmWords.blocked, /Blocked people/);
});
