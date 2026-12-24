// healthReader (issue #946), and its strict form for the sweep of #2217
// (issue #2217's review, N3): the sweep opens an older build's saved sign-in
// only for a server whose /healthz is the health document, not any 200.
import { afterEach, describe, expect, it, vi } from 'vitest';

import { healthReader } from '../../main/profiles/activation.ts';

const ORIGIN = 'https://chat.example.org';
const HEALTH = { status: 'ok', version: 'v1.0.0', db: 'ok', voice: 'ok' };

// No network: every request is answered here.
function replying(status: number, body: unknown): void {
  vi.stubGlobal('fetch', () => Promise.resolve(new Response(typeof body === 'string' ? body : JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })));
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe('healthReader', () => {
  it.each([
    ['the health document', 200, HEALTH, { kind: 'answered', version: 'v1.0.0' }, { kind: 'answered', version: 'v1.0.0' }],
    ['the download page is advertised', 200, { ...HEALTH, download_page: true }, { kind: 'answered', version: 'v1.0.0' }, { kind: 'answered', version: 'v1.0.0' }],
    ['a 200 that is some other JSON', 200, { hello: 'world' }, { kind: 'answered', version: null }, { kind: 'unreachable' }],
    ['a 200 that is not JSON', 200, '<html>captive portal</html>', { kind: 'answered', version: null }, { kind: 'unreachable' }],
    ['a 200 health document with a field of the wrong type', 200, { ...HEALTH, voice: 'loud' }, { kind: 'answered', version: null }, { kind: 'unreachable' }],
    // The reader casts the body only because the client validated it first
    // (#2594 security review): a wrong-typed download_page and a document
    // with no version must both still be refused.
    ['a download_page that is not a boolean', 200, { ...HEALTH, download_page: 'https://evil.example' }, { kind: 'answered', version: null }, { kind: 'unreachable' }],
    ['a health document with no version', 200, { status: 'ok', db: 'ok', voice: 'ok' }, { kind: 'answered', version: null }, { kind: 'unreachable' }],
    // Issue #3128: operators_as_members comes through only as true; false
    // and absent are the same answer, and a wrong type is no document.
    ['operators sign in as members', 200, { ...HEALTH, operators_as_members: true }, { kind: 'answered', version: 'v1.0.0', operatorsAsMembers: true }, { kind: 'answered', version: 'v1.0.0', operatorsAsMembers: true }],
    ['operators_as_members false', 200, { ...HEALTH, operators_as_members: false }, { kind: 'answered', version: 'v1.0.0' }, { kind: 'answered', version: 'v1.0.0' }],
    ['an operators_as_members that is not a boolean', 200, { ...HEALTH, operators_as_members: 'yes' }, { kind: 'answered', version: null }, { kind: 'unreachable' }],
    ['a 503', 503, HEALTH, { kind: 'unreachable' }, { kind: 'unreachable' }],
  ] as const)('%s: lenient and strict', async (_name, status, body, lenient, strict) => {
    replying(status, body);
    expect(await healthReader()(ORIGIN)).toEqual(lenient);
    expect(await healthReader({ strict: true })(ORIGIN)).toEqual(strict);
  });

  it('no answer at all is unreachable either way', async () => {
    vi.stubGlobal('fetch', () => Promise.reject(new TypeError('fetch failed')));
    expect(await healthReader()(ORIGIN)).toEqual({ kind: 'unreachable' });
    expect(await healthReader({ strict: true })(ORIGIN)).toEqual({ kind: 'unreachable' });
  });
});
