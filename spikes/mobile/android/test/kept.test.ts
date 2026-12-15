/// <reference types="node" />
// The kept operator sign-in (#2857; ADR-012, phone amendment): the rules in
// logic/kept.ts and the flow in app/keptSignIn.ts, with a fake native module
// and a fake server. The native seal-and-open code has its own module test
// (android/app/src/test, run by Gradle's keptSignInTest).
import test from 'node:test';
import assert from 'node:assert/strict';
import { ApiClient, type Fetch, type HttpInit } from '../src/app/client';
import { KeptSignIn } from '../src/app/keptSignIn';
import { Diagnostics } from '../src/logic/diagnostics';
import {
  KeptGate,
  endedLine,
  keepableOrigin,
  keptAwayLimitMs,
  refusalLine,
  restoreVerdict,
  retryLine,
  type KeepAvailability,
  type KeptOpen,
  type KeptPort,
  type KeptSeal,
  type WhoAmIAnswer,
} from '../src/logic/kept';
import type { WhoAmIResponseV1 } from '../src/logic/schema/generated';

const ORIGIN = 'https://conch.example.org';
const BEARER = 'kept-secret-bearer-0123456789abcdef';

function whoami(id: number, kept: boolean | undefined): WhoAmIResponseV1 {
  return {
    id,
    kind: 'human',
    name: 'nick',
    role: 'operator',
    auth: { scope: 'full', password_set: true, totp_enrolled: true, setup_complete: true, ...(kept === undefined ? {} : { kept }) },
  };
}

// ---- the rules

test('keepableOrigin: https with a host and optional port only (item 4)', () => {
  for (const o of ['https://conch.example.org', 'https://10.0.0.2:8443', 'HTTPS://Conch.Example.org', 'https://[::1]:443']) assert.ok(keepableOrigin(o), o);
  for (const o of ['http://conch.example.org', 'https://conch.example.org/', 'https://conch.example.org/app', 'https://user@conch.example.org', 'https://', '', 'conch.example.org', 'https://a.example.org?x=1', 'https://a b']) {
    assert.ok(!keepableOrigin(o), o);
  }
});

const verdicts: readonly { name: string; answer: WhoAmIAnswer; want: string }[] = [
  { name: 'the bound principal, kept', answer: { ok: true, value: whoami(7, true) }, want: 'confirmed' },
  { name: '401', answer: { ok: false, failure: 'unauthorized', status: 401 }, want: 'rejected' },
  { name: 'another principal, kept', answer: { ok: true, value: whoami(8, true) }, want: 'rejected' },
  { name: 'the bound principal, kept false', answer: { ok: true, value: whoami(7, false) }, want: 'rejected' },
  { name: 'the bound principal, kept absent', answer: { ok: true, value: whoami(7, undefined) }, want: 'rejected' },
  { name: 'no answer', answer: { ok: false, failure: 'network' }, want: 'retry' },
  { name: '500', answer: { ok: false, failure: 'invalid', status: 500 }, want: 'retry' },
  { name: '503', answer: { ok: false, failure: 'invalid', status: 503 }, want: 'retry' },
  { name: '403', answer: { ok: false, failure: 'invalid', status: 403 }, want: 'retry' },
  { name: '429', answer: { ok: false, failure: 'invalid', status: 429 }, want: 'retry' },
  { name: 'a 200 of the wrong shape', answer: { ok: false, failure: 'invalid' }, want: 'retry' },
];

for (const v of verdicts) {
  test(`restoreVerdict: ${v.name} -> ${v.want} (item 6)`, () => {
    assert.equal(restoreVerdict(v.answer, 7), v.want);
  });
}

test('KeptGate: a return after a screen lock or 5 minutes away needs the prompt (item 5)', () => {
  const gate = new KeptGate();
  gate.left(0);
  assert.equal(gate.returned(keptAwayLimitMs - 1), false, 'just under 5 minutes');
  gate.left(1000);
  assert.equal(gate.returned(1000 + keptAwayLimitMs), true, '5 minutes exactly');
  gate.left(0);
  gate.screenLocked();
  assert.equal(gate.returned(10), true, 'a lock, however short');
  assert.equal(gate.returned(20), false, 'counted afresh after a return');
  // The lock can come before the app leaves (the screen turned off in front).
  gate.screenLocked();
  gate.left(30);
  assert.equal(gate.returned(40), true);
  // A second leave keeps the first time.
  gate.left(0);
  gate.left(keptAwayLimitMs - 10);
  assert.equal(gate.returned(keptAwayLimitMs), true);
  gate.left(0);
  gate.screenLocked();
  gate.reset();
  assert.equal(gate.returned(keptAwayLimitMs * 2), false, 'reset forgets');
});

test('every refusal, ended and retry reason has its own words, and none names a secret', () => {
  const refusals = ['not_release_build', 'no_screen_lock', 'no_strong_authentication', 'no_hardware_key', 'keystore_unavailable', 'insecure_origin'];
  assert.equal(new Set(refusals.map(refusalLine)).size, refusals.length);
  for (const r of refusals) assert.match(refusalLine(r), /only while the app is open/);
  const ended = ['rejected', 'lock_removed', 'key_invalidated', 'unreadable'];
  assert.equal(new Set(ended.map(endedLine)).size, ended.length);
  assert.match(endedLine('lock_removed'), /7 days/);
  const retry = ['unreachable', 'cancelled', 'locked_out', 'keystore'];
  assert.equal(new Set(retry.map(retryLine)).size, retry.length);
});

// ---- the flow

interface Call {
  url: string;
  init: HttpInit;
}

class FakePort implements KeptPort {
  calls: string[] = [];
  avail: KeepAvailability = { available: true, reason: '' };
  sealAnswer: KeptSeal = { ok: true };
  openAnswer: KeptOpen = { state: 'none' };
  unlockAnswer: KeptOpen = { state: 'ok' };
  sealed: { origin: string; principal: number; bearer: string } | null = null;

  availability(): Promise<KeepAvailability> {
    this.calls.push('availability');
    return Promise.resolve(this.avail);
  }
  stored(): Promise<boolean> {
    this.calls.push('stored');
    return Promise.resolve(this.sealed !== null);
  }
  seal(origin: string, principal: number, bearer: string): Promise<KeptSeal> {
    this.calls.push('seal');
    if (this.sealAnswer.ok) this.sealed = { origin, principal, bearer };
    return Promise.resolve(this.sealAnswer);
  }
  restore(): Promise<KeptOpen> {
    this.calls.push('restore');
    return Promise.resolve(this.openAnswer);
  }
  unlock(): Promise<KeptOpen> {
    this.calls.push('unlock');
    return Promise.resolve(this.unlockAnswer);
  }
  forget(): Promise<void> {
    this.calls.push('forget');
    this.sealed = null;
    return Promise.resolve();
  }
}

function setup(answer: (c: Call) => { status: number; body: unknown } | 'throw') {
  const calls: Call[] = [];
  const signals: string[] = [];
  const fetch: Fetch = (url, init) => {
    calls.push({ url, init });
    const a = answer({ url, init });
    if (a === 'throw') return Promise.reject(new Error('offline'));
    return Promise.resolve({ status: a.status, json: () => Promise.resolve(a.body) });
  };
  const diagnostics = new Diagnostics(200);
  const client = new ApiClient({
    fetch,
    onSignal: (s) => signals.push(s),
    note: (m) => {
      diagnostics.add('http', m);
    },
  });
  const port = new FakePort();
  const kept = new KeptSignIn({
    port,
    client,
    note: (m) => {
      diagnostics.add('kept', m);
    },
    hold: (...s) => {
      diagnostics.hold(...s);
    },
  });
  // What a careless line would carry, logged the way the app logs; the export
  // must still hide it.
  return { calls, signals, client, port, kept, diagnostics };
}

const route = (c: Call): string => `${c.init.method} ${new URL(c.url).pathname}`;

function noSecrets(diagnostics: Diagnostics): void {
  diagnostics.add('test', `a line that names ${BEARER} and ${ORIGIN}`);
  const out = diagnostics.export();
  assert.ok(!out.includes(BEARER), 'the bearer is not in the diagnostics');
  assert.ok(!out.includes('conch.example.org'), 'the server is not in the diagnostics');
}

test('the code step sends keep only when asked, as the android client', async () => {
  const { calls, client } = setup(() => ({ status: 401, body: { code: 'auth_failed', message: 'no' } }));
  client.setServer(ORIGIN);
  await client.loginTotp('ch', '123456', true);
  await client.loginTotp('ch', '123456', false);
  assert.deepEqual(calls.map((c) => [route(c), c.init.body]), [
    ['POST /v1/login/totp', JSON.stringify({ challenge: 'ch', code: '123456', client: 'android', keep: true })],
    ['POST /v1/login/totp', JSON.stringify({ challenge: 'ch', code: '123456' })],
  ]);
});

test('availability: an http:// server is refused before the native gate is asked', async () => {
  const { kept, port } = setup(() => ({ status: 200, body: {} }));
  assert.deepEqual(await kept.availability('http://conch.example.org'), { available: false, reason: 'insecure_origin' });
  assert.deepEqual(port.calls, []);
  port.avail = { available: false, reason: 'not_release_build' };
  assert.deepEqual(await kept.availability(ORIGIN), { available: false, reason: 'not_release_build' });
});

test('keep: a sealed sign-in is active; one that cannot be sealed is revoked and forgotten', async () => {
  const { kept, port, client, calls, diagnostics } = setup(() => ({ status: 204, body: null }));
  client.adoptKept(ORIGIN, BEARER);
  assert.deepEqual(await kept.keep(ORIGIN, 7, BEARER), { ok: true });
  assert.ok(kept.active);
  assert.deepEqual(port.sealed, { origin: ORIGIN, principal: 7, bearer: BEARER });
  assert.equal(calls.length, 0);

  const second = setup(() => ({ status: 204, body: null }));
  second.client.adoptKept(ORIGIN, BEARER);
  second.port.sealAnswer = { ok: false, code: 'cancelled', reason: 'cancelled' };
  const out = await second.kept.keep(ORIGIN, 7, BEARER);
  assert.equal(out.ok, false);
  assert.ok(!second.kept.active);
  assert.ok(!second.client.signedIn, 'the bearer is forgotten');
  assert.deepEqual(second.calls.map(route), ['DELETE /v1/credentials/current']);
  assert.equal(second.calls[0]?.init.headers.Authorization, `Bearer ${BEARER}`);
  noSecrets(diagnostics);
  noSecrets(second.diagnostics);
});

test('restore confirmed: the bound principal with the kept class is used (item 6)', async () => {
  const { kept, port, client, calls, signals, diagnostics } = setup(() => ({ status: 200, body: whoami(7, true) }));
  port.openAnswer = { state: 'opened', origin: ORIGIN, principal: 7, bearer: BEARER };
  const out = await kept.restore();
  assert.deepEqual(out, { kind: 'restored', principal: 7, name: 'nick' });
  assert.ok(kept.active);
  assert.ok(client.signedIn);
  assert.equal(client.server, ORIGIN);
  assert.deepEqual(calls.map((c) => [c.url, c.init.headers.Authorization]), [[`${ORIGIN}/v1/whoami`, `Bearer ${BEARER}`]]);
  assert.deepEqual(signals, []);
  assert.ok(!port.calls.includes('forget'));
  noSecrets(diagnostics);
});

const rejected: readonly { name: string; status: number; body: unknown; revoke: boolean }[] = [
  { name: '401', status: 401, body: { code: 'unauthorized', message: 'no' }, revoke: false },
  { name: 'another principal', status: 200, body: whoami(8, true), revoke: true },
  { name: 'not kept', status: 200, body: whoami(7, false), revoke: true },
];

for (const r of rejected) {
  test(`restore rejected (${r.name}): deleted, ${r.revoke ? 'after a revoke' : 'with nothing to revoke'}, never used (item 6, 7)`, async () => {
    const { kept, port, client, calls, signals, diagnostics } = setup((c) => (c.init.method === 'DELETE' ? { status: 204, body: null } : { status: r.status, body: r.body }));
    port.openAnswer = { state: 'opened', origin: ORIGIN, principal: 7, bearer: BEARER };
    port.sealed = { origin: ORIGIN, principal: 7, bearer: BEARER };
    const out = await kept.restore();
    assert.equal(out.kind, 'ended');
    assert.ok(!kept.active);
    assert.ok(!client.signedIn, 'not used');
    assert.equal(port.sealed, null, 'the record and key are deleted');
    assert.deepEqual(calls.map(route), r.revoke ? ['GET /v1/whoami', 'DELETE /v1/credentials/current'] : ['GET /v1/whoami']);
    // The revoke happens before the delete.
    assert.deepEqual(port.calls, ['restore', 'forget']);
    assert.deepEqual(signals, [], 'a restore check never raises the current sign-in signal');
    noSecrets(diagnostics);
  });
}

const retried: readonly { name: string; answer: (c: Call) => { status: number; body: unknown } | 'throw' }[] = [
  { name: 'no answer', answer: () => 'throw' },
  { name: '500', answer: () => ({ status: 500, body: {} }) },
  { name: '503', answer: () => ({ status: 503, body: { code: 'unavailable', message: 'x' } }) },
  { name: 'a 200 of the wrong shape', answer: () => ({ status: 200, body: { nope: true } }) },
];

for (const r of retried) {
  test(`restore with ${r.name}: kept sealed, unused, and tried again (item 6)`, async () => {
    const { kept, port, client, calls, diagnostics } = setup(r.answer);
    port.openAnswer = { state: 'opened', origin: ORIGIN, principal: 7, bearer: BEARER };
    port.sealed = { origin: ORIGIN, principal: 7, bearer: BEARER };
    const out = await kept.restore();
    assert.equal(out.kind, 'retry');
    assert.ok(!kept.active);
    assert.ok(!client.signedIn, 'not used');
    assert.notEqual(port.sealed, null, 'still sealed');
    assert.ok(!port.calls.includes('forget'));
    assert.deepEqual(calls.map(route), ['GET /v1/whoami']);
    // Retry asks the native module again (another prompt).
    port.openAnswer = { state: 'retry', reason: 'cancelled' };
    assert.equal((await kept.restore()).kind, 'retry');
    assert.deepEqual(port.calls, ['restore', 'restore']);
    noSecrets(diagnostics);
  });
}

test('restore: the native module ending or not opening the record', async () => {
  const { kept, port, calls } = setup(() => ({ status: 200, body: whoami(7, true) }));
  port.openAnswer = { state: 'none' };
  assert.deepEqual(await kept.restore(), { kind: 'none' });
  port.openAnswer = { state: 'ended', reason: 'lock_removed' };
  assert.deepEqual(await kept.restore(), { kind: 'ended', line: endedLine('lock_removed') });
  port.openAnswer = { state: 'ended', reason: 'key_invalidated' };
  assert.deepEqual(await kept.restore(), { kind: 'ended', line: endedLine('key_invalidated') });
  for (const reason of ['cancelled', 'locked_out', 'keystore', 'busy']) {
    port.openAnswer = { state: 'retry', reason };
    assert.deepEqual(await kept.restore(), { kind: 'retry', line: retryLine(reason) });
  }
  assert.equal(calls.length, 0, 'nothing is sent without an opened record');
});

test('sign-out of a kept sign-in revokes on the server first, then deletes the record and key (item 7)', async () => {
  const order: string[] = [];
  const { kept, port, client, calls } = setup(() => {
    order.push('revoke');
    return { status: 204, body: null };
  });
  const forget = port.forget.bind(port);
  port.forget = () => {
    order.push('forget');
    return forget();
  };
  client.adoptKept(ORIGIN, BEARER);
  await kept.keep(ORIGIN, 7, BEARER);
  await kept.signOut();
  assert.deepEqual(order, ['revoke', 'forget']);
  assert.equal(calls[0]?.init.headers.Authorization, `Bearer ${BEARER}`);
  assert.equal(port.sealed, null);
  assert.ok(!kept.active);
});

test('sign-out deletes the record even when the server cannot be told', async () => {
  const { kept, port, client } = setup(() => 'throw');
  client.adoptKept(ORIGIN, BEARER);
  await kept.keep(ORIGIN, 7, BEARER);
  await kept.signOut();
  assert.equal(port.sealed, null);
  assert.ok(!kept.active);
});

for (const reason of ['lock_removed', 'key_invalidated']) {
  test(`unlock on a return: ${reason} revokes the bearer still in memory, then deletes (item 7)`, async () => {
    const { kept, port, client, calls } = setup(() => ({ status: 204, body: null }));
    client.adoptKept(ORIGIN, BEARER);
    await kept.keep(ORIGIN, 7, BEARER);
    port.unlockAnswer = { state: 'ended', reason };
    const out = await kept.unlock();
    assert.deepEqual(out, { kind: 'ended', line: endedLine(reason) });
    assert.deepEqual(calls.map(route), ['DELETE /v1/credentials/current']);
    assert.ok(port.calls.indexOf('forget') > port.calls.indexOf('unlock'));
    assert.ok(!kept.active);
  });
}

test('unlock: ok lets the app in; a closed prompt keeps it locked and the sign-in kept', async () => {
  const { kept, port, client, calls } = setup(() => ({ status: 204, body: null }));
  client.adoptKept(ORIGIN, BEARER);
  await kept.keep(ORIGIN, 7, BEARER);
  assert.deepEqual(await kept.unlock(), { kind: 'ok' });
  port.unlockAnswer = { state: 'retry', reason: 'cancelled' };
  assert.deepEqual(await kept.unlock(), { kind: 'retry', line: retryLine('cancelled') });
  assert.ok(kept.active);
  assert.equal(calls.length, 0);
  assert.notEqual(port.sealed, null);
});

test('a 401 on a kept sign-in deletes the record without telling the server again', async () => {
  const { kept, port, client, calls } = setup(() => ({ status: 401, body: {} }));
  client.adoptKept(ORIGIN, BEARER);
  await kept.keep(ORIGIN, 7, BEARER);
  await kept.refused();
  assert.equal(port.sealed, null);
  assert.equal(calls.length, 0);
  assert.ok(!kept.active);
});

test('signOut and refused do nothing for an ordinary sign-in', async () => {
  const { kept, port, client, calls } = setup(() => ({ status: 204, body: null }));
  client.adoptKept(ORIGIN, BEARER);
  await kept.signOut();
  await kept.refused();
  assert.deepEqual(port.calls, []);
  assert.equal(calls.length, 0);
});
