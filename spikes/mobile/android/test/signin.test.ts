/// <reference types="node" />
// What the sign-in screen says, for each way a try can fail (#3005).
import test from 'node:test';
import assert from 'node:assert/strict';
import { refusalWords, secondStepWords, serverProblem, signInWords, type Refusal } from '../src/logic/signin';

const https = 'https://chat.example.org';
const http = 'http://chat.example.org';

const addresses: readonly (readonly [string, string | null])[] = [
  ['', signInWords.server_missing],
  ['   ', signInWords.server_missing],
  ['chat.example.org', signInWords.server_malformed],
  ['https://', signInWords.server_malformed],
  ['https://chat example.org', signInWords.server_malformed],
  ['ftp://chat.example.org', signInWords.server_malformed],
  [https, null],
  [` ${https}/ `, null],
  ['HTTPS://chat.example.org:8443', null],
  // The debug build signs in over plain http; the others are told when it fails.
  ['http://10.0.2.2:28080', null],
];
for (const [typed, line] of addresses) {
  test(`the address ${JSON.stringify(typed)} is ${line === null ? 'tried' : 'not tried'}`, () => {
    assert.equal(serverProblem(typed), line);
  });
}

const refusals: readonly { name: string; way: 'password' | 'link'; r: Refusal; server?: string; cleartext?: boolean; line: string }[] = [
  { name: 'a wrong password', way: 'password', r: { failure: 'invalid', status: 401, code: 'auth_failed' }, line: signInWords.wrong_password },
  { name: 'a name no account can have', way: 'password', r: { failure: 'invalid', status: 400, code: 'invalid_request' }, line: signInWords.wrong_password },
  { name: 'a used link', way: 'link', r: { failure: 'invalid', status: 404, code: 'sign_in_link_invalid' }, line: signInWords.link_dead },
  { name: 'a code that is none', way: 'link', r: { failure: 'invalid', status: 400, code: 'invalid_request' }, line: signInWords.link_dead },
  { name: 'a link of another server', way: 'link', r: { failure: 'invalid', code: 'link_other_server' }, line: signInWords.link_other_server },
  { name: 'a broken link', way: 'link', r: { failure: 'invalid', code: 'link_malformed' }, line: signInWords.link_malformed },
  { name: 'too many tries', way: 'password', r: { failure: 'invalid', status: 429, code: 'rate_limited' }, line: signInWords.rate_limited },
  { name: 'a proxy that hides https', way: 'password', r: { failure: 'invalid', status: 403, code: 'https_required' }, line: signInWords.https_required },
  { name: 'a server without sign-in', way: 'password', r: { failure: 'invalid', status: 403, code: 'accounts_require_auth' }, line: signInWords.no_accounts },
  { name: 'a refusal this build does not know', way: 'password', r: { failure: 'invalid', status: 409, code: 'new_code' }, line: signInWords.unexpected },
  { name: 'no answer', way: 'password', r: { failure: 'network' }, line: signInWords.network },
  { name: 'no answer over http, in a build that refuses it', way: 'password', r: { failure: 'network' }, server: http, line: signInWords.server_http },
  { name: 'no answer over http, in the debug build', way: 'password', r: { failure: 'network' }, server: http, cleartext: true, line: signInWords.network },
  { name: 'a page of another site', way: 'password', r: { failure: 'invalid', status: 404 }, line: signInWords.not_conch },
  { name: 'an answer of another shape', way: 'link', r: { failure: 'invalid' }, line: signInWords.not_conch },
  { name: 'a proxy whose server is down', way: 'password', r: { failure: 'invalid', status: 502 }, line: signInWords.unexpected },
];
for (const c of refusals) {
  test(`${c.name} is said in words`, () => {
    assert.equal(refusalWords(c.way, c.r, c.server ?? https, c.cleartext ?? false), c.line);
  });
}

test('an account with a second step is told what works, and is not sent to a link it cannot get', () => {
  const line = secondStepWords('ann');
  assert.match(line, /^The password for ann was right/);
  assert.match(line, /You are not signed in\./);
  assert.doesNotMatch(line, /link|spike/i);
});
