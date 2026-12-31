/// <reference types="node" />
// Search within one conversation (#3335): the rules (src/logic/dmSearch.ts)
// and the session's part, against the stand-in server.
import test from 'node:test';
import assert from 'node:assert/strict';
import { canSearch, foundLine, hasSearch, noSearch, queryOf, searchLine, tooLong, type SearchState } from '../src/logic/dmSearch';
import type { DmFailure } from '../src/logic/dm';
import { Diagnostics } from '../src/logic/diagnostics';
import { pollEvery, type Conversation } from '../src/app/dm/session';
import { DmServer, held, me, rest, signedIn, type Answer, type Setup } from './dmServer';

const grace = 5;
const route = 'GET /v1/dms/12/search';
const nothing: Answer = { status: 404, body: undefined };
const gone: Answer = { status: 404, body: { code: 'dm_not_found', message: 'conversation not found' } };
const down: Answer = { status: 500, body: { code: 'internal', message: 'internal error' } };

type Open = Setup & { c: Conversation };

// A conversation longer than what the phone loads at first (three messages):
// ids 100 to 109, the even ones with "tea" in them.
function long(): DmServer {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  server.add(13, 6, 'Margaret');
  for (let i = 0; i < 10; i++) server.write(12, i % 4 === 0 ? me : grace, i % 2 === 0 ? `tea number ${i}` : `coffee ${i}`);
  server.write(13, 6, 'tea elsewhere');
  return server;
}

async function opened(server = long(), note?: (line: string) => void): Promise<Open> {
  const s = await signedIn(server, note);
  const c = s.dms.conversation(12);
  await rest();
  return { ...s, c };
}

const search = (s: Open): SearchState => s.c.state.search;
const ids = (s: Open): number[] => search(s).hits.map((h) => h.message.id);
// The questions with words in them, by their query.
const asked = (s: Setup): string[] => s.server.seen.filter((x) => x.path.endsWith('/search')).map((x) => new URL(x.url).search).filter((q) => !q.startsWith('?q=&'));

// ---- the words

test('what is typed becomes the query: trimmed, and never half a letter', () => {
  assert.equal(queryOf('  tea  time '), 'tea  time');
  assert.equal(encodeURIComponent(queryOf('tea \ud83d')), 'tea%20%EF%BF%BD');
  assert.equal(queryOf('🍵'), '🍵');
});

const lengths: readonly [string, string, boolean, boolean][] = [
  ['nothing', '', false, false],
  ['spaces', '   ', false, false],
  ['a word', 'tea', false, true],
  ['256 bytes', 'a'.repeat(256), false, true],
  ['257 bytes', 'a'.repeat(257), true, false],
  ['128 two-byte letters', 'é'.repeat(128), false, true],
  ['129 two-byte letters', 'é'.repeat(129), true, false],
  ['86 three-byte letters', '茶'.repeat(86), true, false],
  ['64 four-byte letters', '🍵'.repeat(64), false, true],
  ['65 four-byte letters', '🍵'.repeat(65), true, false],
];
for (const [name, typed, long, can] of lengths) {
  test(`${name}: ${can ? 'can' : 'cannot'} be searched for`, () => {
    assert.deepEqual([tooLong(typed), canSearch(typed)], [long, can]);
  });
}

const lines: readonly [string, Partial<SearchState> & { n?: number }, string | null][] = [
  ['before the first search', {}, null],
  ['while asking', { query: 'tea', busy: 'first' }, 'Searching…'],
  ['no hit', { query: 'tea' }, 'Nothing found for “tea”.'],
  ['a failure is not "nothing found"', { query: 'tea', problem: 'x' }, null],
  ['one hit', { query: 'tea', n: 1 }, '1 message found.'],
  ['all hits', { query: 'tea', n: 3 }, '3 messages found, the newest first.'],
  ['a page', { query: 'tea', n: 3, hasMore: true, busy: 'more' }, '3 messages found so far, the newest first.'],
];
for (const [name, { n = 0, ...state }, line] of lines) {
  test(`the line above the hits, ${name}`, () => {
    const message = { schema: 'conch.dm_message.v1', id: 1, conversation_id: 12, author_id: 5, created_at: '', revision: 1, body: '' } as const;
    assert.equal(foundLine({ ...noSearch, ...state, hits: Array.from({ length: n }, () => ({ message, loaded: false })) }), line);
  });
}

// ---- whether the server has it

const verdicts: readonly [DmFailure, boolean | null][] = [
  ['unsupported', false],
  ['refused', true],
  ['not_found', true],
  ['dms_off', true],
  ['network', null],
  ['rate_limited', null],
  ['unauthorized', null],
  ['own_sign_in_required', null],
];
for (const [failure, has] of verdicts) {
  test(`an answer "${failure}" says ${has === null ? 'nothing about' : has ? 'there is' : 'there is no'} search`, () => {
    assert.equal(hasSearch({ ok: false, failure }), has);
  });
}

const probes: readonly [string, Answer | null, boolean][] = [
  ['the refusal of a question without words', null, true],
  ['200', { status: 200, body: { messages: [] } }, true],
  ['404 without a reason', nothing, false],
  ['404 about this conversation', gone, true],
  ['405', { status: 405, body: undefined }, false],
];
for (const [name, answer, can] of probes) {
  test(`the probe, answered by ${name}: ${can ? 'search is offered' : 'no search, and nothing is said'}`, async () => {
    const server = long();
    if (answer !== null) server.instead.set(route, () => answer);
    const s = await opened(server);
    assert.equal(s.dms.canSearch, can);
    assert.equal(server.of(route), 1);
    assert.equal(new URL(server.seen.find((x) => x.path.endsWith('/search'))?.url ?? '').searchParams.get('q'), '');
    // Whatever it said, the conversation is as it was.
    assert.deepEqual([s.c.state.status, s.c.state.messages.length, search(s).problem, s.dms.state.status], ['ready', 3, null, 'ready']);
  });
}

test('it is asked once per sign-in, not at every opening', async () => {
  const s = await opened();
  s.c.close();
  s.dms.conversation(13);
  await rest();
  s.dms.setFront(false);
  s.dms.setFront(true);
  await rest();
  assert.deepEqual([s.server.of(route), s.server.of('GET /v1/dms/13/search'), s.dms.canSearch], [1, 0, true]);
  // Another sign-in, another server perhaps: it is not known any more.
  s.dms.start(me);
  assert.equal(s.dms.canSearch, false);
  await rest();
  s.dms.conversation(13);
  await rest();
  assert.deepEqual([s.server.of('GET /v1/dms/13/search'), s.dms.canSearch], [1, true]);
});

test('without an answer it is asked again later, and then offered', async () => {
  const server = long();
  server.instead.set(route, () => down);
  const s = await opened(server);
  assert.deepEqual([s.dms.canSearch, server.of(route)], [false, 1]);
  server.instead.clear();
  await s.clock.advance(pollEvery);
  await rest();
  assert.deepEqual([s.dms.canSearch, server.of(route)], [true, 2]);
});

test('an answer that comes after signing out says nothing about the next sign-in', async () => {
  const server = long();
  const give = held(server, route);
  const s = await opened(server);
  s.dms.end();
  give({ status: 200, body: { messages: [] } });
  await rest();
  assert.equal(s.dms.canSearch, false);
});

// ---- searching

test('it finds the messages of this conversation with every word, newest first, page by page and none twice', async () => {
  const s = await opened();
  s.dms.openSearch();
  await s.c.search.run(' Tea ');
  assert.deepEqual([ids(s), search(s).hasMore, search(s).query], [[108, 106, 104], true, 'Tea']);
  await s.c.search.more();
  assert.deepEqual([ids(s), search(s).hasMore], [[108, 106, 104, 102, 100], false]);
  assert.deepEqual(asked(s), ['?q=Tea&limit=50', '?q=Tea&before=104&limit=50']);
  // There is no more to ask for.
  await s.c.search.more();
  assert.equal(asked(s).length, 2);
  await s.c.search.run('6 tea');
  assert.deepEqual([ids(s), search(s).hasMore], [[106], false]);
  await s.c.search.run('milk');
  assert.deepEqual([ids(s), foundLine(search(s))], [[], 'Nothing found for “milk”.']);
});

test('pages that overlap give each message once, and a page that leads nowhere ends it', async () => {
  const s = await opened();
  const page = (from: number[], next: number): Answer => ({ status: 200, body: { messages: from.map((id) => s.server.row(12).messages.find((m) => m.id === id)), next_before: next } });
  s.server.instead.set(route, () => page([108, 106], 106));
  await s.c.search.run('tea');
  s.server.instead.set(route, () => page([106, 104], 106));
  await s.c.search.more();
  assert.deepEqual([ids(s), search(s).hasMore], [[108, 106, 104], false]);
});

test('a message of another conversation is never shown, whatever the server says', async () => {
  const s = await opened();
  s.server.instead.set(route, () => ({ status: 200, body: { messages: [s.server.row(13).messages[0], s.server.row(12).messages[8]] } }));
  await s.c.search.run('tea');
  assert.deepEqual(ids(s), [108]);
});

test('nothing is asked without words, with too many, or twice at once', async () => {
  const s = await opened();
  await s.c.search.run('  ');
  await s.c.search.run('a'.repeat(300));
  assert.deepEqual([asked(s), search(s).query], [[], null]);
  await s.c.search.run('tea');
  const give = held(s.server, route);
  const more = s.c.search.more();
  await s.c.search.more();
  assert.equal(search(s).busy, 'more');
  give({ status: 200, body: { messages: [] } });
  await more;
  assert.deepEqual([asked(s).length, search(s).busy], [2, null]);
});

test('a new search takes the old hits away at once, and an old answer is dropped', async () => {
  const s = await opened();
  await s.c.search.run('tea');
  const first = held(s.server, route);
  const old = s.c.search.run('coffee');
  assert.deepEqual([ids(s), search(s).busy, search(s).hasMore], [[], 'first', false]);
  s.server.instead.clear();
  await s.c.search.run('6');
  first({ status: 200, body: { messages: [s.server.row(12).messages[1]], next_before: 101 } });
  await old;
  assert.deepEqual([ids(s), search(s).query, search(s).busy, search(s).hasMore], [[106], '6', null, false]);
});

const failures: readonly [string, Answer, string][] = [
  ['no answer', down, 'Search failed. No answer from the server.'],
  ['too fast', { status: 429, body: { code: 'rate_limited' } }, 'Search failed. Wait a moment, then try again.'],
  ['too fast, in the server’s words', { status: 429, body: { code: 'rate_limited', message: 'slow down' } }, 'Search failed. The server said: slow down'],
  ['refused', { status: 400, body: { code: 'invalid_request', message: 'q must be at most 256 bytes' } }, 'Search failed. The server said: q must be at most 256 bytes'],
];
for (const [name, answer, line] of failures) {
  test(`a page that fails (${name}) is said, keeps the hits, and can be asked for again`, async () => {
    const s = await opened();
    await s.c.search.run('tea');
    s.server.instead.set(route, () => answer);
    await s.c.search.more();
    assert.deepEqual([search(s).problem, ids(s), search(s).hasMore, search(s).busy], [line, [108, 106, 104], true, null]);
    s.server.instead.clear();
    await s.c.search.more();
    assert.deepEqual([search(s).problem, ids(s).length], [null, 5]);
    assert.equal(s.dms.canSearch, true);
  });
}

test('a server that lost the route says so once and is not asked by a button again', async () => {
  const s = await opened();
  s.dms.openSearch();
  s.server.searches = false;
  await s.c.search.run('tea');
  assert.deepEqual([search(s).problem, search(s).open, s.dms.canSearch], ['This server cannot search a conversation.', true, false]);
  assert.deepEqual([s.c.state.status, s.dms.state.status], ['ready', 'ready']);
  assert.equal(searchLine({ ok: false, failure: 'unsupported' }), 'This server cannot search a conversation.');
});

// ---- what changes while it is open

test('a hit is the conversation’s own copy: an edit shows, a removed message goes', async () => {
  const s = await opened();
  await s.c.search.run('tea');
  await s.c.search.more();
  const [oldest, , , , newest] = s.server.row(12).messages.filter((m) => m.id % 2 === 0);
  assert.ok(oldest !== undefined && newest !== undefined);
  s.server.push({ schema: 'conch.dm_message_edited.v1', message: s.server.change(newest, { body: 'cocoa', edited_at: '2026-11-19T11:00:00.000Z' }) });
  await rest();
  assert.equal(search(s).hits[0]?.message.body, 'cocoa');
  // One the transcript never loaded, too.
  s.server.push({ schema: 'conch.dm_message_removed.v1', message: s.server.remove(oldest) });
  await rest();
  assert.deepEqual(ids(s), [108, 106, 104, 102]);
  // And an answer from before the removal does not bring it back.
  s.server.instead.set(route, () => ({ status: 200, body: { messages: [oldest] } }));
  await s.c.search.run('tea');
  assert.deepEqual(ids(s), []);
});

test('someone who is blocked while it is open: the hits stay readable, as the messages do', async () => {
  const s = await opened();
  s.dms.openSearch();
  await s.c.search.run('tea');
  await s.dms.blocks.set({ id: grace, name: 'Grace' }, true);
  await rest();
  assert.deepEqual([s.c.state.closed, s.c.state.messages.length, search(s).open, ids(s)], ['blocked', 3, true, [108, 106, 104]]);
  await s.c.search.more();
  assert.equal(ids(s).length, 5);
});

test('a conversation that ends while it is searched closes the search and says so', async () => {
  const s = await opened();
  s.dms.openSearch();
  await s.c.search.run('tea');
  s.server.instead.set(route, () => gone);
  await s.c.search.more();
  assert.deepEqual([s.c.state.status, search(s), s.dms.canSearch], ['gone', noSearch, true]);
  assert.equal(s.dms.closeSearch(), false);
});

test('a sign-in the server refuses direct messages ends with its search', async () => {
  const s = await opened();
  s.dms.openSearch();
  s.server.instead.set(route, () => ({ status: 403, body: { code: 'own_sign_in_required', message: 'no' } }));
  await s.c.search.run('tea');
  assert.deepEqual([s.dms.state.status, s.c.state.status, search(s)], ['own_sign_in_required', 'gone', noSearch]);
});

// ---- the screen

test('messages that arrive behind the search are not read until it is closed', async () => {
  const s = await opened();
  s.dms.openSearch();
  const message = s.server.write(12, grace, 'more tea');
  s.server.push(message);
  await rest();
  assert.deepEqual([s.c.state.messages.at(-1)?.id, s.server.row(12).read < message.id], [message.id, true]);
  assert.equal(s.dms.closeSearch(), true);
  await rest();
  assert.equal(s.server.row(12).read, message.id);
});

test('a hit the transcript holds can be gone to; an older one stays in the list', async () => {
  const s = await opened();
  s.dms.openSearch();
  await s.c.search.run('tea');
  assert.deepEqual(search(s).hits.map((h) => [h.message.id, h.loaded]), [[108, true], [106, false], [104, false]]);
  s.c.search.show(104);
  assert.deepEqual([search(s).open, search(s).target], [true, null]);
  s.c.search.show(108);
  const { target } = search(s);
  assert.deepEqual([search(s).open, target], [false, { id: 108 }]);
  // The hits are there for the next look; the same one can be gone to again.
  s.dms.openSearch();
  assert.deepEqual([ids(s), search(s).target], [[108, 106, 104], null]);
  s.c.search.show(108);
  assert.notEqual(search(s).target, target);
  // Older messages loaded meanwhile can be gone to as well.
  await s.c.loadOlder();
  assert.deepEqual(search(s).hits.map((h) => h.loaded), [true, true, true]);
});

const endings: readonly [string, (s: Open) => void][] = [
  ['closing the conversation', (s) => { s.c.close(); }],
  ['opening another one', (s) => { s.dms.conversation(13); }],
  ['signing out', (s) => { s.api.signOut(); }],
];
for (const [name, end] of endings) {
  test(`${name} forgets the words and the hits, and drops an answer on its way`, async () => {
    const s = await opened();
    s.dms.openSearch();
    await s.c.search.run('tea');
    const give = held(s.server, route);
    const more = s.c.search.more();
    end(s);
    assert.deepEqual([search(s), s.c.search.view()], [noSearch, noSearch]);
    give({ status: 200, body: { messages: [s.server.row(12).messages[2]] } });
    await more;
    await rest();
    assert.deepEqual([search(s), s.c.search.view()], [noSearch, noSearch]);
  });
}

test('the words are in the query and nowhere else: not in the log, nor the diagnostics', async () => {
  const words = 'surprise party';
  const diagnostics = new Diagnostics(500);
  const s = await opened(long(), (line) => {
    diagnostics.add('http', line);
  });
  await s.c.search.run(words);
  s.server.instead.set(route, () => ({ status: 400, body: { code: 'invalid_request', message: `cannot search for ${words}` } }));
  await s.c.search.run(words);
  const sent = s.server.seen.filter((x) => x.url.includes('surprise'));
  assert.equal(sent.length, 2);
  for (const { url, init } of sent) {
    assert.equal(url, 'http://example.test:1/v1/dms/12/search?q=surprise%20party&limit=50');
    assert.equal(init.headers.Authorization, 'Bearer the-bearer');
    assert.equal(init.headers['Cache-Control'], 'no-store');
  }
  assert.match(s.notes.join('\n'), /searchDmMessages: 400/);
  for (const line of [diagnostics.export(), s.notes.join('\n')]) for (const secret of ['surprise', 'party', 'the-bearer', '/dms/12']) assert.ok(!line.includes(secret), secret);
});
