/// <reference types="node" />
import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { ApiClient, callNow, requestDeadline, signInCode, signInTarget, type Fetch, type HttpInit } from '../src/app/client';
import type { DmResult } from '../src/logic/dm';
import { developmentLine, developmentNotice, developmentState } from '../src/logic/development';
import { cameraTiles } from '../src/app/camera/tiles';
import { PeopleSession } from '../src/app/peopleSession';
import { FakeClock, settle } from './fakes';

interface Call {
  url: string;
  init: HttpInit;
}

type Answer = { status: number; body: unknown };

function client(answer: (c: Call) => Answer | Promise<Answer>) {
  const calls: Call[] = [];
  const signals: string[] = [];
  const fetch: Fetch = async (url, init) => {
    const c = { url, init };
    calls.push(c);
    const a = await answer(c);
    return { status: a.status, json: () => Promise.resolve(a.body) };
  };
  const api = new ApiClient({ fetch, onSignal: (s, steps) => signals.push(`${s}: ${steps.join(', ')}`) });
  api.setServer('http://example.test:1/');
  return { api, calls, signals };
}

const principal = { id: 7, kind: 'human', name: 'sam', created_at: '2026-11-05T10:00:00Z' };
const credential = { id: 1, principal_id: 7, label: 'phone', created_at: '2026-11-05T10:00:00Z' };

function sessionAnswer(id: number): Answer {
  return { status: 200, body: {
    schema: 'conch.session.v1', id, principal_id: principal.id, name: principal.name, kind: principal.kind,
    client: 'android', state: 'online', status: 'online', started_at: principal.created_at,
    last_seen_at: principal.created_at, interventions: [], outcome_unknown: false,
  } };
}

test('the Android People session registers, heartbeats, recovers a missing session and ends on sign-out', async () => {
  let id = 0;
  let missing = false;
  const { api, calls } = client(({ url, init }) => {
    if (url.endsWith('/v1/login')) return { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } };
    if (init.method === 'DELETE') return { status: 204, body: null };
    if (url.endsWith('/heartbeat') && missing) return { status: 404, body: {} };
    if (url.endsWith('/v1/sessions')) id++;
    return sessionAnswer(id);
  });
  await api.login('sam', 'pw');
  const clock = new FakeClock();
  const session = new PeopleSession(api, clock);
  session.start();
  await settle();
  clock.advance(15_000);
  await settle();
  missing = true;
  session.refresh();
  await settle();
  clock.advance(15_000);
  await settle();
  session.stop();
  api.signOut();
  clock.advance(30_000);
  assert.deepEqual(calls.slice(1).map(({ url, init }) => [init.method, new URL(url).pathname, init.headers.Authorization]), [
    ['POST', '/v1/sessions', 'Bearer b'],
    ['POST', '/v1/sessions/1/heartbeat', 'Bearer b'],
    ['POST', '/v1/sessions/1/heartbeat', 'Bearer b'],
    ['POST', '/v1/sessions', 'Bearer b'],
    ['DELETE', '/v1/sessions/2', 'Bearer b'],
  ]);
  assert.deepEqual(calls[1]?.init.body, JSON.stringify({ client: 'android' }));
});

void test('sign-out ends a session whose registration reply arrives during a new sign-in', async () => {
  const late = Promise.withResolvers<Answer>();
  const { api, calls } = client(({ url, init }) => {
    const oldServer = new URL(url).hostname === 'example.test';
    if (url.endsWith('/v1/login')) {
      return { status: 200, body: { next: 'signed_in', principal, credential, token: oldServer ? 'old' : 'new' } };
    }
    if (init.method === 'DELETE') return { status: 204, body: null };
    return oldServer ? late.promise : sessionAnswer(2);
  });
  await api.login('sam', 'pw');
  const clock = new FakeClock();
  const session = new PeopleSession(api, clock);
  session.start();
  session.stop();
  api.signOut();
  api.setServer('https://other.test');
  await api.login('sam', 'pw');
  session.start();
  await settle();

  assert.equal(calls[1]?.init.signal?.aborted ?? false, false);
  late.resolve(sessionAnswer(1));
  await settle();
  clock.advance(15_000);
  await settle();
  assert.deepEqual(calls.slice(4).map(({ url, init }) => [init.method, url, init.headers.Authorization]), [
    ['DELETE', 'http://example.test:1/v1/sessions/1', 'Bearer old'],
    ['POST', 'https://other.test/v1/sessions/2/heartbeat', 'Bearer new'],
  ]);
});

void test('a stalled heartbeat expires and the next heartbeat runs even before the first settles', async () => {
  const stalled = Promise.withResolvers<Answer>();
  let heartbeats = 0;
  const { api, calls } = client(({ url }) => {
    if (url.endsWith('/v1/login')) return { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } };
    if (url.endsWith('/heartbeat') && ++heartbeats === 1) return stalled.promise;
    return sessionAnswer(1);
  });
  await api.login('sam', 'pw');
  const clock = new FakeClock();
  const session = new PeopleSession(api, clock);
  session.start();
  await settle();
  clock.advance(15_000);
  const firstSignal = calls.at(2)?.init.signal;
  assert.ok(firstSignal);
  assert.equal(firstSignal.aborted, false);
  clock.advance(5_000);
  assert.equal(firstSignal.aborted, true);
  clock.advance(15_000);
  assert.equal(heartbeats, 2);
  await settle();

  stalled.resolve({ status: 404, body: {} });
  await settle();
  session.refresh();
  assert.equal(heartbeats, 3);
  assert.ok(calls.slice(2).every(({ url }) => url.endsWith('/v1/sessions/1/heartbeat')));
});

void test('the camera grid keeps a remote tile with a generic label when the member list returns 503', async () => {
  const { api } = client(({ url }) => url.endsWith('/v1/login')
    ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } }
    : { status: 503, body: {} });
  await api.login('sam', 'pw');
  const members = await api.members('general');
  assert.ok(!members.ok && members.status === 503);

  // The voice view passes an empty names map until it gets a member list.
  const tracks = new Map([[principal.id, 'local track'], [42, 'remote track']]);
  assert.deepEqual(cameraTiles(tracks, principal.id, new Map()), [
    { id: 42, track: 'remote track', name: 'Unknown person' },
  ]);
  assert.deepEqual(cameraTiles(tracks, principal.id, new Map([[42, 'Lee']])), [
    { id: 42, track: 'remote track', name: 'Lee' },
  ]);
});

test('login keeps the bearer in memory and never puts it in a URL', async () => {
  const { api, calls } = client((c) =>
    c.url.endsWith('/v1/login')
      ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'secret-bearer-1' } }
      : { status: 200, body: { id: 7, kind: 'human', name: 'sam', role: 'member' } },
  );
  const result = await api.login('sam', 'pw');
  assert.equal(api.signedIn, result.ok && result.value.next === 'signed_in');
  const me = await api.whoami();
  assert.ok(me.ok);
  assert.equal(calls[0]?.init.headers['Authorization'], undefined, 'login sends no bearer');
  assert.equal(calls[1]?.init.headers['Authorization'], 'Bearer secret-bearer-1');
  for (const c of calls) {
    assert.doesNotMatch(c.url, /secret-bearer-1/);
    assert.doesNotMatch(c.url, /participant|companion/);
  }
  assert.equal(calls[0]?.url, 'http://example.test:1/v1/login', 'trailing slash trimmed');
});

test('a 401 on an authenticated call forgets the bearer and signals teardown before signed out', async () => {
  const { api, signals } = client((c) =>
    c.url.endsWith('/v1/login')
      ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } }
      : { status: 401, body: { code: 'unauthorized', message: 'no' } },
  );
  await api.login('sam', 'pw');
  const r = await api.whoami();
  assert.deepEqual(r.ok, false);
  assert.equal(api.signedIn, false);
  assert.deepEqual(signals, ['whoami_401: tear_down_media, show_signed_out']);
});

test('a wrong password is a refusal, not a signal', async () => {
  const { api, signals } = client(() => ({ status: 401, body: { code: 'auth_failed', message: 'no' } }));
  const r = await api.login('sam', 'bad');
  assert.ok(!r.ok && r.code === 'auth_failed');
  assert.deepEqual(signals, []);
});

test('a sign-in link is redeemed by its code; a whole link is accepted', async () => {
  assert.equal(signInCode('http://x.test/app/#/signin/abc%20d'), 'abc d');
  assert.equal(signInCode('  abc  '), 'abc');
  const { api, calls } = client(() => ({ status: 200, body: { principal, credential, token: 'tok' } }));
  const r = await api.redeemSignInLink('http://example.test:1/app/#/signin/code9');
  assert.ok(r.ok);
  assert.equal(calls[0]?.init.body, JSON.stringify({ code: 'code9' }));
  assert.equal(api.signedIn, true);
});

test('a link made for another server is refused with no request; a bad escape does not throw', async () => {
  const { api, calls } = client(() => ({ status: 200, body: { principal, credential, token: 'tok' } }));
  const other = await api.redeemSignInLink('http://elsewhere.test/app/#/signin/code9');
  assert.ok(!other.ok && other.code === 'link_other_server');
  const bad = await api.redeemSignInLink('http://example.test:1/app/#/signin/100%');
  assert.ok(!bad.ok && bad.code === 'link_malformed');
  assert.equal(calls.length, 0, 'nothing was sent to either');
  assert.equal(api.signedIn, false);
  assert.deepEqual(signInTarget('HTTP://Example.test:1/app/#/signin/ok', 'http://example.test:1'), { ok: true, code: 'ok' }, 'the origin is compared without case');
  assert.deepEqual(signInTarget(' barecode ', 'http://example.test:1'), { ok: true, code: 'barecode' });
  assert.equal(signInCode('#/signin/100%'), '100%', 'signInCode never throws');
});

test('changing the server forgets the bearer; the same server keeps it', async () => {
  const { api } = client(() => ({ status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } }));
  await api.login('sam', 'pw');
  assert.equal(api.signedIn, true);
  api.setServer('http://example.test:1');
  assert.equal(api.signedIn, true, 'the same origin, spelt differently, is the same server');
  api.setServer('http://other.test:1');
  assert.equal(api.signedIn, false);
  assert.equal(api.secret, null);
});

test('transmit reports map statuses as the browser does', async () => {
  const statuses: [number, string][] = [[204, 'ok'], [409, 'no_session'], [429, 'rate_limited'], [503, 'failed']];
  for (const [status, want] of statuses) {
    const { api } = client((c) =>
      c.url.endsWith('/v1/login')
        ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } }
        : { status, body: {} },
    );
    await api.login('sam', 'pw');
    assert.equal(await api.reportTransmit('general', 'started', new AbortController().signal), want, String(status));
  }
});

// Version 3 of the voice presence is the only one that says who a moderator
// muted (#3610). What each server answers to the question for it: one that
// knows no versions ignores it (up to alpha.16), one that knows others refuses
// it (alpha.17 to 21).
function presenceServer(kind: 'v3' | 'ignores' | 'refuses' | 'gone') {
  const person = { principal_id: 7, can_publish: true, transmitting: false, joined_at: '2026-12-30T10:00:00Z', camera: true };
  const frame = (version: number, p: object) => ({ schema: `conch.voice_presence.v${version}`, channel_id: 1, configured: true, available: true, rooms: [{ participants: [p] }] });
  const asked: string[] = [];
  const { api } = client((c) => {
    if (c.url.endsWith('/v1/login')) return { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } };
    asked.push(c.url.replace('http://example.test:1', ''));
    const v3 = c.url.includes('schema=');
    if (kind === 'gone') return { status: 400, body: { code: 'invalid_request', message: 'no' } };
    if (kind === 'v3' && v3) return { status: 200, body: frame(3, { ...person, server_muted: true }) };
    if (kind === 'refuses' && v3) return { status: 400, body: { code: 'invalid_request', message: 'schema must name a presence document this server serves, given once' } };
    return { status: 200, body: frame(1, person) };
  });
  return { api, asked };
}
const v3Url = '/v1/channels/general/voice?schema=conch.voice_presence.v3';
const v1Url = '/v1/channels/general/voice';

test('presence asks for version 3, which says who a moderator muted', async () => {
  const { api, asked } = presenceServer('v3');
  await api.login('sam', 'pw');
  const got = await api.presence('general');
  assert.ok(got.ok && got.value.schema === 'conch.voice_presence.v3');
  assert.equal(got.value.rooms[0]?.participants[0]?.server_muted, true);
  assert.deepEqual(asked, [v3Url]);
});

test('presence from an older server: its version 1 is read, with one request more in all, or none', async () => {
  for (const [kind, want] of [['ignores', [v3Url, v3Url, v3Url]], ['refuses', [v3Url, v1Url, v1Url, v1Url]]] as const) {
    const { api, asked } = presenceServer(kind);
    await api.login('sam', 'pw');
    for (let i = 0; i < 3; i++) {
      const got = await api.presence('general');
      assert.ok(got.ok && got.value.schema === 'conch.voice_presence.v1', kind);
    }
    assert.deepEqual(asked, want, kind);
    // A server chosen again may have been upgraded since.
    api.setServer('http://example.test:1');
    await api.presence('general');
    assert.equal(asked[want.length], v3Url, kind);
  }
});

test('presence: a server that refuses every version is not remembered as an old one', async () => {
  const { api, asked } = presenceServer('gone');
  await api.login('sam', 'pw');
  assert.equal((await api.presence('general')).ok, false);
  assert.equal((await api.presence('general')).ok, false);
  assert.deepEqual(asked, [v3Url, v1Url, v3Url, v1Url]);
});

test('an unauthenticated call is refused without a request', async () => {
  const { api, calls } = client(() => ({ status: 200, body: {} }));
  const r = await api.channels();
  assert.ok(!r.ok && r.failure === 'unauthorized');
  assert.equal(calls.length, 0);
});

test('the camera claim is a POST naming nothing, or the claim it continues; the release names the claim and nothing else', async () => {
  const { api, calls } = client((c) =>
    c.url.includes('/v1/login') ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } } : c.init.method === 'DELETE' ? { status: 204, body: null } : { status: 200, body: { principal_id: 7, started_at: '2026-11-05T10:00:00Z' } },
  );
  await api.login('sam', 'pw');
  const first = await api.claimCamera('general');
  assert.ok(first.ok);
  await api.claimCamera('general', '2026-11-05T10:00:00Z');
  const released = await api.releaseCamera('general', '2026-11-05T10:00:00Z');
  assert.ok(released.ok);
  assert.deepEqual(calls.slice(1).map((c) => `${c.init.method} ${c.url}`), [
    'POST http://example.test:1/v1/channels/general/voice/camera',
    'POST http://example.test:1/v1/channels/general/voice/camera?started_at=2026-11-05T10%3A00%3A00Z',
    'DELETE http://example.test:1/v1/channels/general/voice/camera?started_at=2026-11-05T10%3A00%3A00Z',
  ]);
});

test('a refused camera claim carries its code; a bad body is invalid; a 401 signals teardown', async () => {
  let status = 409;
  let body: unknown = { code: 'voice_camera_full', message: 'full' };
  const { api, signals } = client((c) => (c.url.includes('/v1/login') ? { status: 200, body: { next: 'signed_in', principal, credential, token: 'b' } } : { status, body }));
  await api.login('sam', 'pw');
  const full = await api.claimCamera('general');
  assert.deepEqual(full.ok ? null : full.code, 'voice_camera_full');
  status = 200;
  body = { nonsense: true };
  const bad = await api.claimCamera('general');
  assert.deepEqual(bad.ok ? null : bad.failure, 'invalid');
  status = 401;
  body = {};
  await api.claimCamera('general');
  assert.equal(signals.length, 1);
});

test('development marking: http:// sign-in marks each screen, https:// marks none (M-R1)', () => {
  const screens = ['channels', 'voice', 'diagnostics'] as const;
  const cases: { origin: string; development: boolean }[] = [
    { origin: 'http://192.168.1.20:8080/', development: true },
    { origin: ' HTTP://nas.local:8080', development: true },
    { origin: 'http:/192.168.1.20:8080', development: true },
    { origin: 'http:192.168.1.20', development: true },
    { origin: '192.168.1.20:8080', development: false },
    { origin: 'https://chat.example.test', development: false },
    { origin: 'HTTPS://chat.example.test/', development: false },
    { origin: '', development: false },
  ];
  for (const c of cases) {
    const { api } = client(() => ({ status: 200, body: {} }));
    api.setServer(c.origin);
    assert.equal(api.development, c.development, c.origin);
    for (const screen of screens) {
      const want = !c.development ? null : screen === 'diagnostics' ? developmentState : developmentLine;
      assert.equal(developmentNotice(api.server, screen), want, `${c.origin} ${screen}`);
    }
  }
  assert.match(developmentLine, /development server/i);
  assert.match(developmentLine, /not encrypted/);
  assert.equal(developmentState, 'server development');
});

// ---- direct messages, blocks and calls (#3332), against the server's own
// golden documents (pkg/schema/testdata)

const fixture = (name: string): unknown => JSON.parse(readFileSync(`../../../pkg/schema/testdata/${name}.json`, 'utf8'));
const callId = 'c4Kq9ZxT2mWb7LpR1vNs3A';
const action = { action_id: 'a1', revision: 1 };

const directCases: readonly { name: string; answer: string | null; run: (api: ApiClient) => Promise<DmResult<unknown>>; sent: string; body?: unknown }[] = [
  { name: 'dmSnapshot', answer: 'dm-snapshot-v1', run: (a) => a.dmSnapshot(), sent: 'GET /v1/dms/snapshot' },
  { name: 'listDms', answer: 'list-dm-conversations-response-v1', run: (a) => a.listDms('archived', 'c1'), sent: 'GET /v1/dms?state=archived&cursor=c1' },
  { name: 'openDm', answer: 'open-dm-response-v1', run: (a) => a.openDm(5), sent: 'POST /v1/dms', body: { peer_id: 5 } },
  { name: 'getDm', answer: 'dm-conversation-v1', run: (a) => a.getDm(12), sent: 'GET /v1/dms/12' },
  { name: 'setDmState', answer: 'dm-conversation-v1', run: (a) => a.setDmState(12, 'hidden'), sent: 'PUT /v1/dms/12/state', body: { state: 'hidden' } },
  { name: 'listDmMessages', answer: 'list-dm-messages-response-v1', run: (a) => a.listDmMessages(12, 40), sent: 'GET /v1/dms/12/messages?order=desc&before=40&limit=50' },
  { name: 'listDmChanges', answer: 'list-dm-changes-response-v1', run: (a) => a.listDmChanges(12, 7), sent: 'GET /v1/dms/12/changes?after=7' },
  { name: 'postDmMessage', answer: 'post-dm-message-response-v1', run: (a) => a.postDmMessage(12, { body: 'x', client_nonce: 'n' }), sent: 'POST /v1/dms/12/messages', body: { body: 'x', client_nonce: 'n' } },
  { name: 'editDmMessage', answer: 'edit-dm-message-response-v1', run: (a) => a.editDmMessage(12, 9, 'y'), sent: 'PATCH /v1/dms/12/messages/9', body: { body: 'y' } },
  { name: 'removeDmMessage', answer: null, run: (a) => a.removeDmMessage(12, 9), sent: 'DELETE /v1/dms/12/messages/9' },
  { name: 'markDmRead', answer: 'dm-read-state-v1', run: (a) => a.markDmRead(12, 9), sent: 'PUT /v1/dms/12/read-state', body: { last_read_id: 9 } },
  { name: 'searchDmMessages', answer: 'search-dm-messages-response-v1', run: (a) => a.searchDmMessages(12, 'a b'), sent: 'GET /v1/dms/12/search?q=a%20b&limit=50' },
  { name: 'dmFile', answer: 'dm-file-v1', run: (a) => a.dmFile(12, 41), sent: 'GET /v1/dms/12/files/41' },
  { name: 'dmPreferences', answer: 'dm-preferences-v1', run: (a) => a.dmPreferences(), sent: 'GET /v1/dms/preferences' },
  { name: 'listBlocks', answer: 'list-blocks-response-v1', run: (a) => a.listBlocks(), sent: 'GET /v1/blocks' },
  { name: 'putBlock', answer: 'block-v1', run: (a) => a.putBlock(5), sent: 'PUT /v1/blocks/5' },
  { name: 'deleteBlock', answer: null, run: (a) => a.deleteBlock(5), sent: 'DELETE /v1/blocks/5' },
  { name: 'invitePrivateCall', answer: 'private-call-response-v1', run: (a) => a.invitePrivateCall(12, { action_id: 'a1' }), sent: 'POST /v1/dms/12/calls', body: { action_id: 'a1' } },
  { name: 'listPrivateCalls', answer: 'list-private-calls-response-v1', run: (a) => a.listPrivateCalls(12, 'c1'), sent: 'GET /v1/dms/12/calls?cursor=c1' },
  { name: 'currentPrivateCall', answer: 'private-call-snapshot-v1', run: (a) => a.currentPrivateCall(), sent: 'GET /v1/calls/current' },
  { name: 'acceptPrivateCall', answer: 'private-call-response-v1-accepted', run: (a) => a.acceptPrivateCall(callId, action), sent: `POST /v1/calls/${callId}/accept`, body: action },
  { name: 'declinePrivateCall', answer: 'private-call-response-v1', run: (a) => a.declinePrivateCall(callId, action), sent: `POST /v1/calls/${callId}/decline`, body: action },
  { name: 'cancelPrivateCall', answer: 'private-call-response-v1', run: (a) => a.cancelPrivateCall(callId, action), sent: `POST /v1/calls/${callId}/cancel`, body: action },
  { name: 'hangupPrivateCall', answer: 'private-call-response-v1', run: (a) => a.hangupPrivateCall(callId, action), sent: `POST /v1/calls/${callId}/hangup`, body: action },
  { name: 'privateCallSession', answer: 'private-call-session-v1', run: (a) => a.privateCallSession(callId), sent: `POST /v1/calls/${callId}/session` },
];

for (const c of directCases) {
  void test(`${c.name} sends its request and checks the answer`, async () => {
    let body: unknown = c.answer === null ? null : fixture(c.answer);
    const { api, calls } = client(() => ({ status: c.answer === null ? 204 : 200, body }));
    api.restore('http://example.test:1', 'b');
    assert.equal((await c.run(api)).ok, true);
    assert.equal(`${calls[0]?.init.method} ${calls[0]?.url}`, c.sent.replace(' ', ' http://example.test:1'));
    assert.equal(calls[0]?.init.body, c.body === undefined ? undefined : JSON.stringify(c.body));
    if (c.answer === null) return;
    // Another document, half of one, and no document: none of them is taken.
    for (const wrong of [{ id: 1 }, [], null, 'text', { ...(body as object), ...Object.fromEntries(Object.keys(body as object).map((k) => [k, { odd: 1 }])) }]) {
      body = wrong;
      assert.deepEqual(await c.run(api), { ok: false, failure: 'network' });
    }
  });
}

void test('putDmPreferences sends the choice and checks the answer', async () => {
  const preferences = fixture('dm-preferences-v1') as Parameters<ApiClient['putDmPreferences']>[0];
  const { api, calls } = client(() => ({ status: 200, body: preferences }));
  api.restore('http://example.test:1', 'b');
  assert.deepEqual(await api.putDmPreferences(preferences), { ok: true, value: preferences });
  assert.equal(calls[0]?.init.body, JSON.stringify(preferences));
});

void test("a file goes up as its bytes, named in a header and not in the address, and comes down as the server's bytes", async () => {
  const bytes = new Blob(['pdf']);
  const calls: Call[] = [];
  const api = new ApiClient({
    fetch: (url, init) => {
      calls.push({ url, init });
      return Promise.resolve({ status: 200, json: () => Promise.resolve(fixture('dm-file-v1')), blob: () => Promise.resolve(bytes) });
    },
    onSignal: () => undefined,
  });
  api.restore('http://example.test:1', 'b');
  assert.equal((await api.uploadDmFile(12, 'pläne 1.pdf', 'application/pdf', bytes)).ok, true);
  assert.equal(calls[0]?.url, 'http://example.test:1/v1/dms/12/files');
  assert.equal(calls[0]?.init.body, bytes);
  assert.equal(calls[0]?.init.headers['Content-Type'], 'application/pdf');
  assert.equal(calls[0]?.init.headers['X-Conch-Filename'], 'pl%C3%A4ne%201.pdf');
  assert.deepEqual(await api.dmFileContent(12, 41), { ok: true, value: bytes });
});

void test('a call that changed meanwhile is told as it is now', async () => {
  const { api } = client(() => ({ status: 409, body: fixture('private-call-conflict-v1') }));
  api.restore('http://example.test:1', 'b');
  const r = await api.acceptPrivateCall(callId, action);
  assert.ok(!r.ok);
  assert.deepEqual([r.failure, r.code, callNow(r)?.state], ['refused', 'call_state_changed', 'accepted']);
});

void test("the DM guard's refusal is its own kind, holds for that bearer only, and leaves the other routes alone", async () => {
  const { api, calls } = client(({ url }) => (url.endsWith('/v1/channels') ? { status: 200, body: { channels: [] } } : { status: 403, body: fixture('error-own-sign-in-required') }));
  api.restore('http://example.test:1', 'made-by-another');
  const first = await api.dmSnapshot();
  assert.equal(!first.ok && first.failure, 'own_sign_in_required');
  for (const c of directCases) assert.equal((await c.run(api)).ok, false, c.name);
  assert.equal(calls.length, 1);
  assert.equal((await api.channels()).ok, true);
  api.signOut();
  api.restore('http://example.test:1', 'my-own');
  await api.dmSnapshot();
  assert.equal(calls.length, 3);
});

void test('a direct message request without an answer ends at its deadline, and is stopped', async () => {
  const clock = new FakeClock();
  let abort: AbortSignal | undefined;
  const api = new ApiClient({
    fetch: (_, init) => {
      abort = init.signal;
      return new Promise(() => undefined);
    },
    onSignal: () => undefined,
    clock,
  });
  api.restore('http://example.test:1', 'b');
  const asked = api.dmSnapshot();
  clock.advance(requestDeadline);
  assert.deepEqual(await asked, { ok: false, failure: 'network' });
  assert.equal(abort?.aborted, true);
  assert.equal(clock.pending, 0);
});

// Of the two requests a join waits for (#3712).
for (const ask of ['presence', 'voiceSession'] as const) {
  void test(`${ask} without an answer ends at its deadline, and is stopped`, async () => {
    for (const part of ['the answer', 'its body'] as const) {
      const clock = new FakeClock();
      let abort: AbortSignal | undefined;
      const api = new ApiClient({
        fetch: (_, init) => {
          abort = init.signal;
          return part === 'the answer' ? new Promise(() => undefined) : Promise.resolve({ ok: true, status: 200, json: () => new Promise(() => undefined) });
        },
        onSignal: () => undefined,
        clock,
      });
      api.restore('http://example.test:1', 'b');
      const asked = api[ask]('general');
      await settle();
      clock.advance(requestDeadline);
      assert.deepEqual(await asked, { ok: false, failure: 'network' }, part);
      assert.equal(abort?.aborted, true);
      assert.equal(clock.pending, 0);
    }
  });
}

void test('a 401 on a direct message route signs out, like any other', async () => {
  const { api, signals } = client(() => ({ status: 401, body: {} }));
  api.restore('http://example.test:1', 'b');
  assert.deepEqual(await api.dmSnapshot(), { ok: false, failure: 'unauthorized' });
  assert.deepEqual(signals, ['whoami_401: tear_down_media, show_signed_out']);
  assert.equal(api.signedIn, false);
});
