/// <reference types="node" />
// Pictures in direct messages (#3334): attaching, sending and showing them
// (src/app/dm/session.ts, src/app/dm/pictures.ts), against the stand-in server
// behind the real client. The phone's picker and its small copies are faked.
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { bodyOf, canSend, dmWords, failureOf, maxAttached, maxPicture, nothingAttached, uploadLine, type Attachment, type Composing } from '../src/logic/dm';
import { Diagnostics } from '../src/logic/diagnostics';
import { fileDeadline } from '../src/app/client';
import { keptPictures, type Picked } from '../src/app/dm/pictures';
import type { Conversation } from '../src/app/dm/session';
import { DmServer, me, rest, signedIn, type Setup } from './dmServer';

const grace = 5;
const files = 'POST /v1/dms/12/files';
const messages = 'POST /v1/dms/12/messages';

interface Opened extends Setup {
  readonly c: Conversation;
}

async function opened(server = new DmServer(), note?: (line: string) => void): Promise<Opened> {
  if (server.rows.length === 0) server.add(12, grace, 'Grace');
  const setup = await signedIn(server, note);
  const c = setup.dms.conversation(12);
  await rest();
  return { ...setup, c };
}

async function attach(s: Opened, name = 'cat.jpg'): Promise<void> {
  s.pictures.next = s.pictures.picture(name);
  await s.dms.attach(12);
  await rest();
}

const attached = (c: Conversation): (string | number)[] => c.state.composing.attached.map((a) => a.file ?? `${a.name} on its way`);

function held<T>(): { promise: Promise<T>; resolve: (value: T) => void } {
  let resolve: (value: T) => void = () => undefined;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

// ---- the rules

const one = (more: Partial<Attachment> = {}): Composing => ({ ...nothingAttached, attached: [{ key: 'a', name: 'cat.jpg', ...more }] });
const sendable: [string, string, Composing, boolean][] = [
  ['nothing', '', nothingAttached, false],
  ['only spaces', '  ', nothingAttached, false],
  ['a text', 'hi', nothingAttached, true],
  ['a picture alone', '', one({ file: 1 }), true],
  ['a picture on its way', '', one(), false],
  ['a text while a picture is on its way', 'hi', one(), false],
];
for (const [name, text, composing, want] of sendable) {
  test(`what can be sent: ${name}`, () => {
    assert.equal(canSend(text, composing), want);
  });
}

test('a message without a text gets the names of its files, as in the browser', () => {
  const two: Composing = { ...nothingAttached, attached: [{ key: 'a', name: 'a.jpg', file: 1 }, { key: 'b', name: 'b.png', file: 2 }] };
  assert.equal(bodyOf(' ', two), 'a.jpg, b.png');
  assert.equal(bodyOf('look', two), 'look');
});

test('the most pictures of a message is the number the server allows', () => {
  const go = readFileSync('../../../pkg/schema/file.go', 'utf8');
  assert.equal(maxAttached, Number(/MaxFileAttachments = (\d+)/.exec(go)?.[1]));
});

test('uploads switched off is about the file, not about the sign-in', () => {
  assert.equal(failureOf(403, 'uploads_disabled'), 'refused');
});

// ---- attaching and sending

test('a picture is uploaded first, and the message then names it', async () => {
  const s = await opened();
  await attach(s);
  assert.deepEqual(attached(s.c), [1]);
  assert.equal(s.server.of(messages), 0);
  assert.equal(s.c.send('look at this'), true);
  await rest();
  const [upload, post] = s.server.seen.filter((x) => x.method === 'POST' && x.path.startsWith('/v1/dms/'));
  assert.equal(`${upload?.method} ${upload?.path}`, files);
  assert.equal(upload?.init.headers['Content-Type'], 'image/jpeg');
  assert.equal(upload?.init.headers['X-Conch-Filename'], 'cat.jpg');
  // The server's yes or no comes before the bytes go out.
  assert.equal(upload?.init.headers.Expect, '100-continue');
  assert.deepEqual(JSON.parse(post?.init.body as string), { body: 'look at this', file_ids: [1], client_nonce: 'n-2' });
  assert.deepEqual(s.c.state.messages.map((m) => m.file_ids), [[1]]);
  assert.deepEqual([s.c.state.composing, s.c.state.pending], [nothingAttached, []]);
});

test('nothing is sent while a picture is on its way, and the text stays', async () => {
  const s = await opened();
  const answer = held<{ status: number; body: unknown }>();
  s.server.instead.set(files, () => answer.promise);
  s.dms.setDraft(12, 'look');
  s.pictures.next = s.pictures.picture('cat.jpg');
  void s.dms.attach(12);
  await rest();
  assert.deepEqual(attached(s.c), ['cat.jpg on its way']);
  // The small copy is there before the upload is over.
  assert.equal(s.c.state.composing.attached[0]?.preview?.width, 4);
  assert.equal(s.c.send('look'), false);
  assert.equal(s.server.of(messages), 0);
  // Nor is a second picture chosen meanwhile.
  await s.dms.attach(12);
  assert.equal(s.pictures.picks, 1);
  answer.resolve({ status: 201, body: s.server.attach(12, me, 'cat.jpg', 'image/jpeg', new Blob(['x'])) });
  await rest();
  assert.equal(s.c.send('look'), true);
  assert.equal(s.dms.draft(12), 'look');
});

const refusals: [string, { status: number; body: unknown }, RegExp][] = [
  ['too large', { status: 413, body: { code: 'file_too_large', message: 'a file may be at most 10485760 bytes' } }, /^Not attached: cat\.jpg\. The server said: a file may be at most 10485760 bytes$/],
  ['a type it does not take', { status: 415, body: { code: 'unsupported_media_type', message: 'no such files here' } }, /The server said: no such files here$/],
  ['uploads switched off', { status: 403, body: { code: 'uploads_disabled', message: 'file uploads are disabled on this server' } }, /The server said: file uploads are disabled on this server$/],
  ['the storage limit', { status: 429, body: { code: 'upload_quota_exceeded', message: 'the account has reached its upload storage limit' } }, /The server said: the account has reached/],
  ['direct messages off', { status: 403, body: { code: 'dms_off', message: 'x' } }, /Direct messages are turned off\.$/],
  ['a person who cannot be messaged', { status: 403, body: { code: 'contact_unavailable', message: 'x' } }, /This person can't be messaged right now\.$/],
  ['a server in trouble', { status: 500, body: undefined }, /No answer from the server\.$/],
];
for (const [name, refusal, line] of refusals) {
  test(`a refused upload says why and leaves the draft: ${name}`, async () => {
    const s = await opened();
    await attach(s, 'first.jpg');
    s.dms.setDraft(12, 'look at this');
    s.server.instead.set(files, () => refusal);
    await attach(s);
    assert.match(s.c.state.composing.problem ?? '', line);
    // The text and the picture attached before are still there.
    assert.equal(s.dms.draft(12), 'look at this');
    assert.deepEqual(attached(s.c), [1]);
    assert.notEqual(s.c.state.status, 'gone');
    assert.equal(s.server.of(messages), 0);
    // The next one that works takes the line away.
    s.server.instead.delete(files);
    await attach(s);
    assert.deepEqual([s.c.state.composing.problem, attached(s.c)], [null, [1, 2]]);
  });
}

test('an upload without an answer ends, after longer than a message has', async () => {
  const s = await opened();
  s.server.instead.set(files, () => new Promise(() => undefined));
  s.pictures.next = s.pictures.picture('cat.jpg');
  void s.dms.attach(12);
  await rest();
  s.clock.advance(60_000);
  await rest();
  assert.equal(attached(s.c).length, 1);
  s.clock.advance(fileDeadline);
  await rest();
  assert.deepEqual([attached(s.c), s.c.state.composing.problem], [[], 'Not attached: cat.jpg. No answer from the server.']);
  assert.equal(s.pictures.held.size, 0);
});

const unpicked: [Exclude<Picked['status'], 'picked'>, string | null][] = [
  ['none', null],
  ['too_large', dmWords.too_large],
  ['unreadable', dmWords.unreadable],
  ['no_picker', dmWords.no_picker],
];
for (const [status, problem] of unpicked) {
  test(`the picker answers "${status}": nothing is uploaded`, async () => {
    const s = await opened();
    s.pictures.next = { status };
    await s.dms.attach(12);
    await rest();
    assert.deepEqual([s.c.state.composing.problem, attached(s.c), s.server.of(files)], [problem, [], 0]);
  });
}

test('the line about location data is up beside the first picture, and once', async () => {
  const s = await opened();
  assert.equal(dmWords.location, 'Photos keep their location data when sent.');
  // A picture that could not be attached does not use it up.
  s.server.instead.set(files, () => ({ status: 413, body: { code: 'file_too_large', message: 'x' } }));
  await attach(s);
  assert.equal(s.c.state.composing.location, false);
  s.server.instead.delete(files);
  await attach(s);
  assert.equal(s.c.state.composing.location, true);
  await attach(s, 'second.jpg');
  assert.equal(s.c.state.composing.location, true);
  s.c.send('');
  await rest();
  assert.equal(s.c.state.composing.location, false);
  await attach(s, 'third.jpg');
  assert.equal(s.c.state.composing.location, false);
});

test('a picture taken off again is not sent, and its upload is broken off', async () => {
  const s = await opened();
  let broken = false;
  s.server.instead.set(files, () => {
    s.server.seen.at(-1)?.init.signal?.addEventListener('abort', () => (broken = true));
    return new Promise(() => undefined);
  });
  s.pictures.next = s.pictures.picture('cat.jpg');
  void s.dms.attach(12);
  await rest();
  s.dms.detach(12, s.c.state.composing.attached[0]?.key ?? '');
  await rest();
  assert.deepEqual([broken, attached(s.c), s.c.state.composing.problem], [true, [], null]);
  s.clock.advance(fileDeadline);
  await rest();
  assert.deepEqual([s.c.state.composing, s.pictures.held.size], [nothingAttached, 0]);
});

test('attached pictures wait for the conversation to be opened again, also when they arrive after it was left', async () => {
  const s = await opened();
  const answer = held<{ status: number; body: unknown }>();
  s.server.instead.set(files, () => answer.promise);
  s.pictures.next = s.pictures.picture('cat.jpg');
  void s.dms.attach(12);
  await rest();
  s.c.close();
  answer.resolve({ status: 201, body: s.server.attach(12, me, 'cat.jpg', 'image/jpeg', new Blob(['x'])) });
  await rest();
  const again = s.dms.conversation(12);
  await rest();
  assert.deepEqual(attached(again), [1]);
});

test('trying a message again names the same pictures under the same nonce', async () => {
  const s = await opened();
  await attach(s);
  s.server.instead.set(messages, () => Promise.reject(new Error('offline')));
  s.c.send('look');
  await rest();
  assert.deepEqual([s.c.state.pending[0]?.status, s.c.state.pending[0]?.files], ['unconfirmed', [1]]);
  s.server.instead.delete(messages);
  s.c.retry(s.c.state.pending[0]?.nonce ?? '');
  await rest();
  const sent = s.server.seen.filter((x) => `${x.method} ${x.path}` === messages).map((x) => x.init.body);
  assert.equal(sent.length, 2);
  assert.equal(sent[0], sent[1]);
  assert.deepEqual(s.c.state.messages.map((m) => m.file_ids), [[1]]);
});

// ---- showing

function received(server: DmServer, type = 'image/jpeg', bytes = new Blob(['picture'])): number {
  const file = server.attach(12, grace, 'dog.jpg', type, bytes);
  const m = server.write(12, grace, 'my dog');
  server.change(m, { file_ids: [file.id] });
  return file.id;
}

test('a received picture is fetched when its row is drawn, and its bytes are let go', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const file = received(server);
  const s = await opened(server);
  assert.equal(server.of('GET /v1/dms/12/files/1/content'), 0);
  s.c.showPicture(file);
  await rest();
  const view = s.c.state.pictures.get(file);
  assert.deepEqual(view, { status: 'shown', name: 'dog.jpg', preview: { uri: 'data:image/webp;base64,7', width: 4, height: 3 } });
  assert.equal(s.pictures.released.length, 1);
});

const unshown: [string, string, number, string][] = [
  ['a file that is no picture', 'application/pdf', 5, 'file'],
  ['a picture larger than the app takes into memory', 'image/png', maxPicture + 1, 'unshown'],
];
for (const [name, type, size, want] of unshown) {
  test(`${name} is named and never fetched`, async () => {
    const server = new DmServer();
    server.add(12, grace, 'Grace');
    const file = received(server, type);
    const kept = server.files.get(file);
    if (kept !== undefined) kept.about = { ...kept.about, size };
    const s = await opened(server);
    s.c.showPicture(file);
    await rest();
    assert.deepEqual(s.c.state.pictures.get(file), { status: want, name: 'dog.jpg' });
    assert.equal(server.of(`GET /v1/dms/12/files/${file}/content`), 0);
  });
}

test('a picture the phone cannot draw is named', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const file = received(server);
  const s = await opened(server);
  s.pictures.drawn = false;
  s.c.showPicture(file);
  await rest();
  assert.deepEqual([s.c.state.pictures.get(file), s.pictures.released.length], [{ status: 'unshown', name: 'dog.jpg' }, 1]);
});

test('a picture that did not load is asked for again by the button, and when the app comes back', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const file = received(server);
  const s = await opened(server);
  const content = `GET /v1/dms/12/files/${file}/content`;
  server.instead.set(content, () => Promise.reject(new Error('offline')));
  s.c.showPicture(file);
  await rest();
  assert.equal(s.c.state.pictures.get(file)?.status, 'failed');
  s.c.retryPicture(file);
  await rest();
  assert.deepEqual([s.c.state.pictures.get(file)?.status, server.of(content)], ['failed', 2]);
  server.instead.delete(content);
  s.dms.setFront(false);
  s.dms.setFront(true);
  await rest();
  assert.equal(s.c.state.pictures.get(file)?.status, 'shown');
});

test("a removed message's picture is forgotten, live", async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const file = received(server);
  const s = await opened(server);
  s.c.showPicture(file);
  await rest();
  const m = server.row(12).messages[0];
  assert.ok(m !== undefined);
  server.push(server.remove(m));
  await rest();
  assert.equal(s.c.state.pictures.size, 0);
  assert.equal(s.c.state.messages[0]?.body, 'This message was removed by its author.');
});

test('pictures off the screen are kept up to a number, those on it always', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const count = keptPictures + 5;
  const m = server.write(12, grace, 'many');
  const ids = Array.from({ length: count }, () => server.attach(12, grace, 'p.jpg', 'image/jpeg', new Blob(['p'])).id);
  server.change(m, { file_ids: ids });
  const s = await opened(server);
  const gone = ids.map((id) => s.c.showPicture(id));
  for (let i = 0; i < count; i++) await rest();
  assert.equal(s.c.state.pictures.size, count);
  for (const leave of gone.slice(1)) leave();
  // Drawn at the next change.
  server.push(server.write(12, grace, 'next'));
  await rest();
  assert.equal(s.c.state.pictures.size, keptPictures + 1);
  assert.equal(s.c.state.pictures.get(ids[0] ?? 0)?.status, 'shown');
});

// ---- what may never stay or be written down

test('signing out forgets attached and shown pictures, and breaks off an upload', async () => {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const file = received(server);
  const s = await opened(server);
  s.c.showPicture(file);
  await rest();
  let broken = false;
  server.instead.set(files, () => {
    server.seen.at(-1)?.init.signal?.addEventListener('abort', () => (broken = true));
    return new Promise(() => undefined);
  });
  s.pictures.next = s.pictures.picture('cat.jpg');
  void s.dms.attach(12);
  await rest();
  s.api.signOut();
  await rest();
  assert.deepEqual([broken, s.c.state.pictures.size, s.c.state.composing], [true, 0, nothingAttached]);
  assert.equal(s.pictures.held.size, 0);
  server.instead.clear();
  s.api.restore('http://example.test:1', 'the-next-bearer');
  s.dms.start(me);
  await rest();
  const again = s.dms.conversation(12);
  await rest();
  assert.deepEqual(again.state.composing, nothingAttached);
});

test('a picture chosen after signing out is let go, and not uploaded', async () => {
  const s = await opened();
  const chosen = held<Picked>();
  s.pictures.next = chosen.promise;
  void s.dms.attach(12);
  await rest();
  s.api.signOut();
  s.api.restore('http://example.test:1', 'the-next-bearer');
  s.dms.start(me);
  await rest();
  chosen.resolve(s.pictures.picture('cat.jpg'));
  await rest();
  assert.deepEqual([s.server.of(files), s.pictures.held.size], [0, 0]);
});

const names: [string, string][] = [
  ['Ferien 🐚 & mehr.jpg', 'Ferien 🐚 & mehr.jpg'],
  ['cut off \ud83d.jpg', 'cut off \ufffd.jpg'],
  ['\udc1a.jpg', '\ufffd.jpg'],
];
for (const [name, want] of names) {
  test(`a picture named ${JSON.stringify(name)} is uploaded and its bytes are let go`, async () => {
    const s = await opened();
    await attach(s, name);
    assert.deepEqual([attached(s.c), s.pictures.held.size], [[1], 0]);
    assert.equal(decodeURIComponent(s.server.seen.find((r) => r.init.headers['X-Conch-Filename'] !== undefined)?.init.headers['X-Conch-Filename'] ?? ''), want);
  });
}

test('while a picture is chosen and read the composer says so, and it is asked for once', async () => {
  const s = await opened();
  const chosen = held<Picked>();
  s.pictures.next = chosen.promise;
  void s.dms.attach(12);
  await rest();
  assert.equal(s.c.state.composing.choosing, true);
  await s.dms.attach(12);
  assert.equal(s.pictures.picks, 1);
  // A text can be sent meanwhile.
  assert.equal(s.c.send('one moment'), true);
  await rest();
  assert.equal(s.c.state.composing.choosing, true);
  chosen.resolve({ status: 'unreadable' });
  await rest();
  assert.deepEqual([s.c.state.composing.choosing, s.c.state.composing.problem], [false, dmWords.unreadable]);
});

test('signing out gives up a picture that is still being read, and the next sign-in can choose one', async () => {
  const s = await opened();
  const stuck = held<Picked>();
  s.pictures.next = stuck.promise;
  void s.dms.attach(12);
  await rest();
  s.api.signOut();
  assert.equal(s.pictures.cancelled, 1);
  s.api.restore('http://example.test:1', 'the-next-bearer');
  s.dms.start(me);
  await rest();
  const c = s.dms.conversation(12);
  await rest();
  assert.equal(c.state.composing.choosing, false);
  // The old one answers in the middle of the new one, which goes on.
  const second = held<Picked>();
  s.pictures.next = second.promise;
  void s.dms.attach(12);
  await rest();
  assert.equal(s.pictures.picks, 2);
  stuck.resolve({ status: 'none' });
  await rest();
  assert.equal(c.state.composing.choosing, true);
  void s.dms.attach(12);
  await rest();
  assert.equal(s.pictures.picks, 2);
  second.resolve(s.pictures.picture('cat.jpg'));
  await rest();
  assert.deepEqual([c.state.composing.choosing, attached(c)], [false, [1]]);
  s.dms.end();
  assert.equal(s.pictures.cancelled, 1);
});

test('no file request has the bearer or the name in its address, and the log has neither', async () => {
  const name = 'our holiday.jpg';
  const diagnostics = new Diagnostics(500);
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const s = await opened(server, (line) => {
    diagnostics.add('http', line);
  });
  await attach(s, name);
  s.c.send('');
  await rest();
  s.c.showPicture(1);
  await rest();
  server.instead.set(files, () => ({ status: 413, body: { code: 'file_too_large', message: `${name} is too large` } }));
  await attach(s, name);
  const asked = server.seen.filter((x) => x.path.includes('/files'));
  assert.equal(asked.length, 4);
  for (const { url, init } of asked) {
    assert.match(url, /^http:\/\/example\.test:1\/v1\/dms\/12\/files(\/1(\/content)?)?$/);
    assert.equal(init.headers.Authorization, 'Bearer the-bearer');
    assert.equal(init.headers['Cache-Control'], 'no-store');
  }
  // What the screen gets to draw is the small copy, never an address of the server.
  const view = s.c.state.pictures.get(1);
  assert.ok(view?.status === 'shown' && view.preview.uri.startsWith('data:'));
  for (const line of [diagnostics.export(), s.notes.join('\n')]) for (const secret of [name, encodeURIComponent(name), 'the-bearer', 'data:']) assert.ok(!line.includes(secret), secret);
});

test('the line of a refusal without words of its own is the app’s', () => {
  assert.equal(uploadLine('a.jpg', { ok: false, failure: 'refused' }), 'Not attached: a.jpg. The server refused it.');
});
