/// <reference types="node" />
// The person's own settings for direct messages (#3336): who can message them
// (src/logic/dmSettings.ts) and hiding a conversation (src/app/dm/session.ts),
// against the stand-in server.
import test from 'node:test';
import assert from 'node:assert/strict';
import { contactExplanation, contactPolicies } from '../src/logic/dmSettings';
import { DmServer, held, me, rest, signedIn, type Setup } from './dmServer';

const grace = 5;
const path = '/v1/dms/preferences';
const failed = { status: 500, body: { code: 'internal', message: 'internal error' } };
const contact = (s: Setup): Setup['dms']['contact']['state'] => s.dms.contact.state;

async function open(accept = 'everyone'): Promise<Setup & { close: () => void }> {
  const server = new DmServer();
  server.contact = accept;
  const s = await signedIn(server);
  const close = s.dms.contact.shown();
  await rest();
  return { ...s, close };
}

for (const { value } of contactPolicies) {
  test(`who can message you: the server's ${value} is shown, and saving it makes it the server's`, async () => {
    assert.equal(contact(await open(value)).accept, value);
    const s = await open(value === 'everyone' ? 'nobody' : 'everyone');
    await s.dms.contact.save(value);
    assert.deepEqual([contact(s), s.server.contact], [{ accept: value, loading: false, saving: null, problem: null }, value]);
    const sent = s.server.seen.find((r) => r.method === 'PUT' && r.path === path);
    assert.deepEqual(JSON.parse(sent?.init.body as string), { accept: value });
  });
}

test('nothing is shown as chosen until the server has answered', async () => {
  const s = await signedIn(new DmServer());
  const give = held(s.server, `GET ${path}`);
  s.dms.contact.shown();
  assert.deepEqual([contact(s).accept, contact(s).loading], [null, true]);
  await s.dms.contact.save('nobody');
  assert.equal(s.server.of(`PUT ${path}`), 0);
  give(failed);
  await rest();
  assert.deepEqual([contact(s).accept, contact(s).loading, contact(s).problem], [null, false, 'Could not load who can message you.']);
  s.server.instead.clear();
  await s.dms.contact.load();
  assert.deepEqual([contact(s).accept, contact(s).problem], ['everyone', null]);
});

test('while it saves the old value stays the one shown, and pressing again asks nothing', async () => {
  const s = await open();
  const give = held(s.server, `PUT ${path}`);
  const done = s.dms.contact.save('nobody');
  await s.dms.contact.save('nobody');
  await s.dms.contact.save('shared_channel');
  assert.deepEqual([contact(s).accept, contact(s).saving, s.server.of(`PUT ${path}`)], ['everyone', 'nobody', 1]);
  give({ status: 200, body: { accept: 'nobody' } });
  await done;
  assert.deepEqual([contact(s).accept, contact(s).saving], ['nobody', null]);
  await s.dms.contact.save('nobody');
  assert.equal(s.server.of(`PUT ${path}`), 1);
});

const refusals: readonly [number, string, RegExp][] = [
  [400, 'invalid_request', /was not changed\. The server refused it\./],
  [403, 'forbidden', /was not changed\. This sign-in cannot change it\./],
  [429, 'rate_limited', /was not changed\. You changed this many times/],
];
for (const [status, code, line] of refusals) {
  test(`a refused save goes back to the server's value and says why: ${code}`, async () => {
    const s = await open('shared_channel');
    s.server.instead.set(`PUT ${path}`, () => ({ status, body: { code, message: 'x' } }));
    await s.dms.contact.save('nobody');
    assert.deepEqual([contact(s).accept, contact(s).saving], ['shared_channel', null]);
    assert.match(contact(s).problem ?? '', line);
  });
}

const unanswered: readonly { name: string; reached: boolean; readable: boolean; accept: string | null; problem: RegExp | null }[] = [
  { name: 'it was saved', reached: true, readable: true, accept: 'nobody', problem: null },
  { name: 'it was not saved', reached: false, readable: true, accept: 'everyone', problem: /No answer.*was not changed/ },
  { name: 'nobody can say', reached: true, readable: false, accept: null, problem: /may or may not/ },
];
for (const c of unanswered) {
  test(`a save without an answer shows what the server has: ${c.name}`, async () => {
    const s = await open();
    s.server.instead.set(`PUT ${path}`, () => {
      if (c.reached) s.server.contact = 'nobody';
      return failed;
    });
    if (!c.readable) s.server.instead.set(`GET ${path}`, () => failed);
    await s.dms.contact.save('nobody');
    assert.deepEqual([contact(s).accept, contact(s).saving], [c.accept, null]);
    if (c.problem === null) assert.equal(contact(s).problem, null);
    else assert.match(contact(s).problem ?? '', c.problem);
  });
}

test('leaving while it saves: the save goes on, and a failure is still there to be shown', async () => {
  const s = await open();
  const give = held(s.server, `PUT ${path}`);
  const done = s.dms.contact.save('nobody');
  s.close();
  // Opened again meanwhile: the save is still the one shown.
  const close = s.dms.contact.shown();
  assert.deepEqual([contact(s).accept, contact(s).saving], ['everyone', 'nobody']);
  close();
  give({ status: 400, body: { code: 'invalid_request', message: 'x' } });
  await done;
  assert.match(contact(s).problem ?? '', /was not changed/);
  const again = s.dms.contact.shown();
  await rest();
  assert.deepEqual([contact(s).accept, contact(s).problem === null], ['everyone', false]);
  again();
  assert.equal(contact(s).problem, null);
});

test('a value changed on another device is read when the settings open and when the app comes back', async () => {
  const s = await open();
  s.server.contact = 'nobody';
  s.dms.setFront(false);
  s.dms.setFront(true);
  await rest();
  assert.equal(contact(s).accept, 'nobody');
  s.close();
  const reads = s.server.of(`GET ${path}`);
  s.dms.setFront(false);
  s.dms.setFront(true);
  await rest();
  assert.equal(s.server.of(`GET ${path}`), reads);
});

test('a read that a save overtook does not bring the old value back', async () => {
  const s = await open();
  const old = held(s.server, `GET ${path}`);
  const reading = s.dms.contact.load();
  await rest();
  s.server.instead.clear();
  await s.dms.contact.load();
  await s.dms.contact.save('nobody');
  old({ status: 200, body: { accept: 'everyone' } });
  await reading;
  assert.equal(contact(s).accept, 'nobody');
});

test('signing out forgets the preference, and a late answer brings nothing back', async () => {
  const s = await open();
  const give = held(s.server, `PUT ${path}`);
  const done = s.dms.contact.save('nobody');
  s.dms.end();
  give({ status: 200, body: { accept: 'nobody' } });
  await done;
  assert.deepEqual(contact(s), { accept: null, loading: false, saving: null, problem: null });
});

test('the words of the setting give no reason to the person left out', () => {
  assert.match(contactExplanation, /told only that you can’t be messaged right now/);
});

// ---- hiding a conversation

const state = 'PUT /v1/dms/12/state';
const inbox = (s: Setup): number[] => s.dms.state.conversations.map((c) => c.id).sort();
async function listed(): Promise<Setup> {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  server.add(13, 6, 'Margaret');
  server.write(12, grace, 'hello');
  return signedIn(server);
}

test('a hidden conversation leaves the inbox, and the next message brings it back', async () => {
  const s = await listed();
  const give = held(s.server, state);
  const done = s.dms.hide(12);
  await s.dms.hide(12);
  assert.deepEqual([inbox(s), [...s.dms.hidden.hiding], s.server.of(state)], [[12, 13], [12], 1]);
  s.server.row(12).state = 'hidden';
  give({ status: 200, body: s.server.conversation(s.server.row(12)) });
  await done;
  assert.deepEqual([inbox(s), s.dms.hidden.hiding.size], [[13], 0]);
  await rest();
  assert.deepEqual(inbox(s), [13]);
  assert.deepEqual(JSON.parse(s.server.seen.find((r) => r.path === '/v1/dms/12/state')?.init.body as string), { state: 'hidden' });
  // The server opens it again with the message.
  s.server.row(12).state = 'open';
  s.server.push({ ...s.server.write(12, grace, 'are you there?') });
  await rest();
  assert.deepEqual([inbox(s), s.dms.state.unread], [[12, 13], 2]);
});

test('a message that arrives while the conversation is being hidden keeps it in the inbox', async () => {
  const s = await listed();
  const give = held(s.server, state);
  const done = s.dms.hide(12);
  const answer = { ...s.server.conversation(s.server.row(12)), state: 'hidden' };
  s.server.push({ ...s.server.write(12, grace, 'one more thing') });
  await rest();
  give({ status: 200, body: answer });
  await done;
  assert.deepEqual(inbox(s), [12, 13]);
  await rest();
  assert.deepEqual([inbox(s), s.dms.state.unread], [[12, 13], 2]);
});

test('an inbox read from before does not bring a hidden conversation back', async () => {
  const s = await listed();
  const old = held(s.server, 'GET /v1/dms/snapshot');
  const before = s.server.snapshot();
  void s.dms.refresh();
  await rest();
  await s.dms.hide(12);
  s.server.instead.clear();
  old({ status: 200, body: before });
  for (let i = 0; i < 60; i++) {
    await Promise.resolve();
    assert.deepEqual(inbox(s), [13]);
  }
});

const unhidden: readonly { name: string; answer: { status: number; body: unknown }; reached: boolean; line: RegExp | null }[] = [
  { name: 'refused', answer: { status: 400, body: { code: 'invalid_request', message: 'x' } }, reached: false, line: /with Grace was not hidden/ },
  { name: 'no answer, not hidden', answer: failed, reached: false, line: /No answer from the server.*may not be hidden/ },
  { name: 'no answer, hidden all the same', answer: failed, reached: true, line: null },
];
for (const c of unhidden) {
  test(`hiding that fails shows the server's list: ${c.name}`, async () => {
    const s = await listed();
    s.server.instead.set(state, () => {
      if (c.reached) s.server.row(12).state = 'hidden';
      return c.answer;
    });
    await s.dms.hide(12);
    await rest();
    assert.deepEqual([inbox(s), s.dms.hidden.hiding.size], [c.reached ? [13] : [12, 13], 0]);
    if (c.line === null) assert.equal(s.dms.hidden.problem, null);
    else assert.match(s.dms.hidden.problem?.line ?? '', c.line);
    s.dms.hideSeen();
    assert.equal(s.dms.hidden.problem, null);
  });
}

test('a hide answered after signing out changes nothing for who signs in next', async () => {
  const s = await listed();
  const give = held(s.server, state);
  const done = s.dms.hide(12);
  s.dms.end();
  s.dms.start(me);
  await rest();
  give({ status: 200, body: { ...s.server.conversation(s.server.row(12)), state: 'hidden' } });
  await done;
  assert.deepEqual([inbox(s), s.dms.hidden.hiding.size], [[12, 13], 0]);
});

test('settings, blocks and hiding leave no name, person or conversation in the log', async () => {
  const server = new DmServer();
  server.add(4711, 815, 'Grace-Hopper');
  const s = await signedIn(server);
  s.dms.contact.shown();
  await s.dms.contact.save('nobody');
  await s.dms.blocks.set({ id: 815, name: 'Grace-Hopper' }, true);
  await s.dms.blocks.set({ id: 815, name: 'Grace-Hopper' }, false);
  await s.dms.hide(4711);
  await rest();
  assert.ok(s.notes.length > 0);
  assert.doesNotMatch(s.notes.join('\n'), /Grace|815|4711|the-bearer/);
  for (const r of s.server.seen) assert.doesNotMatch(r.url, /the-bearer/);
});
