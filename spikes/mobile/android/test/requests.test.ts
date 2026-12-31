/// <reference types="node" />
import test from 'node:test';
import assert from 'node:assert/strict';
import { afterAuthSignal, type AuthSignal } from '../src/logic/auth';
import { authorization, build, claimCameraRequest, requests, stopCameraRequest, type RequestName } from '../src/logic/requests';

const names = Object.keys(requests) as RequestName[];

test('the request list has no companion, viewer, share or screen route (M-S5)', () => {
  for (const name of names) {
    const path = requests[name].path;
    assert.doesNotMatch(path, /companion|viewer|share|screen/, `${name}: ${path}`);
  }
});

test('no request carries participant=, and no route accepts it', () => {
  for (const name of names) assert.ok(!requests[name].query.includes('participant'), name);
  assert.throws(() => build('claimCamera', { channel: 'general' }, { participant: 'p7.screen' }), /not allowed/);
  assert.throws(() => build('stopCamera', { channel: 'general' }, { participant: 'p7' }), /not allowed/);
});

const cameraCases: readonly { name: string; built: ReturnType<typeof claimCameraRequest>; method: string; url: string }[] = [
  { name: 'claim', built: claimCameraRequest('general'), method: 'POST', url: '/v1/channels/general/voice/camera' },
  { name: 'named continue', built: claimCameraRequest('general', '2026-11-05T10:00:00Z'), method: 'POST', url: '/v1/channels/general/voice/camera?started_at=2026-11-05T10%3A00%3A00Z' },
  { name: 'release', built: stopCameraRequest('general', '2026-11-05T10:00:00Z'), method: 'DELETE', url: '/v1/channels/general/voice/camera?started_at=2026-11-05T10%3A00%3A00Z' },
];

for (const c of cameraCases) {
  test(`camera request: ${c.name}`, () => {
    assert.equal(c.built.method, c.method);
    assert.equal(c.built.url, c.url);
    assert.doesNotMatch(c.built.url, /participant/);
  });
}

test('a path parameter is escaped and must be given', () => {
  assert.equal(build('voiceSession', { channel: 'a/b c' }).url, '/v1/channels/a%2Fb%20c/voice/session');
  assert.throws(() => build('voiceSession'), /missing path parameter/);
});

test('the bearer is only ever a header: no request URL can hold it', () => {
  assert.deepEqual(authorization('tok-abc'), { Authorization: 'Bearer tok-abc' });
  for (const name of names) {
    assert.ok(!requests[name].query.some((k) => /^(token|bearer|access_token|authorization)$/i.test(k)), name);
  }
});

test('sockets take the single-use ticket and nothing else in the query', () => {
  for (const name of names) {
    const r = requests[name];
    if (r.socket) assert.deepEqual(r.query, ['ticket'], name);
  }
  assert.equal(requests.wsTicket.method, 'POST');
  assert.equal(requests.wsTicket.path, '/v1/ws-tickets');
});

const signals: readonly { signal: AuthSignal; steps: readonly string[] }[] = [
  { signal: 'whoami_401', steps: ['tear_down_media', 'show_signed_out'] },
  { signal: 'ticket_401', steps: ['tear_down_media', 'show_signed_out'] },
  { signal: 'socket_closed_1008', steps: ['revalidate'] },
];

for (const c of signals) {
  test(`auth: ${c.signal} -> ${c.steps.join(', ')}`, () => {
    assert.deepEqual(afterAuthSignal(c.signal), c.steps);
  });
}

// Direct messages, blocks and calls (#3332): every route of the issue, by its
// method and address.
const directRoutes: readonly [RequestName, string][] = [
  ['openDm', 'POST /v1/dms'],
  ['listDms', 'GET /v1/dms'],
  ['dmSnapshot', 'GET /v1/dms/snapshot'],
  ['dmPreferences', 'GET /v1/dms/preferences'],
  ['putDmPreferences', 'PUT /v1/dms/preferences'],
  ['getDm', 'GET /v1/dms/{conversation}'],
  ['setDmState', 'PUT /v1/dms/{conversation}/state'],
  ['listDmChanges', 'GET /v1/dms/{conversation}/changes'],
  ['markDmRead', 'PUT /v1/dms/{conversation}/read-state'],
  ['listDmMessages', 'GET /v1/dms/{conversation}/messages'],
  ['postDmMessage', 'POST /v1/dms/{conversation}/messages'],
  ['editDmMessage', 'PATCH /v1/dms/{conversation}/messages/{message}'],
  ['removeDmMessage', 'DELETE /v1/dms/{conversation}/messages/{message}'],
  ['uploadDmFile', 'POST /v1/dms/{conversation}/files'],
  ['dmFile', 'GET /v1/dms/{conversation}/files/{file}'],
  ['dmFileContent', 'GET /v1/dms/{conversation}/files/{file}/content'],
  ['searchDmMessages', 'GET /v1/dms/{conversation}/search'],
  ['listBlocks', 'GET /v1/blocks'],
  ['putBlock', 'PUT /v1/blocks/{principal_id}'],
  ['deleteBlock', 'DELETE /v1/blocks/{principal_id}'],
  ['invitePrivateCall', 'POST /v1/dms/{conversation}/calls'],
  ['listPrivateCalls', 'GET /v1/dms/{conversation}/calls'],
  ['currentPrivateCall', 'GET /v1/calls/current'],
  ['acceptPrivateCall', 'POST /v1/calls/{call}/accept'],
  ['declinePrivateCall', 'POST /v1/calls/{call}/decline'],
  ['cancelPrivateCall', 'POST /v1/calls/{call}/cancel'],
  ['hangupPrivateCall', 'POST /v1/calls/{call}/hangup'],
  ['privateCallSession', 'POST /v1/calls/{call}/session'],
  ['personSocket', 'GET /v1/events/person/ws'],
];

test('every direct message, block and call route is in the list, and no other', () => {
  for (const [name, route] of directRoutes) assert.equal(`${requests[name].method} ${requests[name].path}`, route);
  const listed = names.filter((n) => /^\/v1\/(dms|blocks|calls|events)\b/.test(requests[n].path));
  assert.deepEqual([...listed].sort(), directRoutes.map(([n]) => n).sort());
});

test("the operator's switch, /v1/dms/settings, is not in the list and cannot be built", () => {
  for (const name of names) assert.doesNotMatch(requests[name].path, /settings/, name);
  // A conversation is a number, so the one route shaped like it cannot stand in.
  assert.ok(!names.some((n) => n.toLowerCase().includes('settings')));
});

test('the person stream takes a ticket and nothing else', () => {
  assert.equal(build('personSocket', {}, { ticket: 't' }).url, '/v1/events/person/ws?ticket=t');
  assert.throws(() => build('personSocket', {}, { token: 't' }), /not allowed/);
});
