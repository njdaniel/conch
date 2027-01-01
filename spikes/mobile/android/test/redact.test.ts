/// <reference types="node" />
import test from 'node:test';
import assert from 'node:assert/strict';
import { Diagnostics, scrub } from '../src/logic/diagnostics';

const bearer = 'conch_live_9f8e7d6c5b4a39281716';
const address = 'conch.example.net';
const device = '3f9a2b7c1d4e5f60';
const jwt = 'eyJhbGciOiJIUzI1NiJ9.eyJyb29tIjoiZ2VuZXJhbCJ9.c2lnbmF0dXJl';

const lines: readonly { name: string; text: string; leaks: readonly string[] }[] = [
  { name: 'bearer header', text: `fetch failed: Authorization: Bearer ${bearer}`, leaks: [bearer] },
  { name: 'server url', text: `GET https://${address}/v1/whoami 401`, leaks: [address] },
  { name: 'ticket in a socket url', text: 'connecting wss://10.0.2.2:7777/v1/voice/ws?ticket=abcDEF123456', leaks: ['abcDEF123456', '10.0.2.2'] },
  { name: 'bare ipv4 and port', text: 'connect 192.168.1.20:7880 refused', leaks: ['192.168.1.20'] },
  { name: 'ipv6', text: 'peer 2001:db8:85a3::8a2e:370:7334 gone', leaks: ['2001:db8:85a3'] },
  { name: 'compressed ipv6', text: 'peer 2001:db8::1 gone', leaks: ['2001:db8'] },
  { name: 'compressed ipv6, short', text: 'route 2600:1700::abcd up', leaks: ['2600:1700', 'abcd'] },
  { name: 'link-local ipv6', text: 'iface fe80::1c2a:3b4c:5d6e:7f80 up', leaks: ['fe80', '1c2a'] },
  { name: 'bracketed ipv6 with a port', text: 'connect [2001:db8::1]:7880', leaks: ['2001:db8'] },
  { name: 'livekit host and port', text: 'connecting livekit.example.me:7880', leaks: ['livekit.example.me'] },
  { name: 'a host under co.uk', text: 'GET conch.example.co.uk failed', leaks: ['conch.example.co.uk'] },
  { name: 'android id', text: `device ${device} started`, leaks: [device] },
  { name: 'uuid', text: 'install 123e4567-e89b-12d3-a456-426614174000', leaks: ['123e4567'] },
  { name: 'mac', text: 'bt 00:1A:2B:3C:4D:5E', leaks: ['00:1A:2B'] },
  { name: 'signed join token', text: `token ${jwt}`, leaks: [jwt] },
];

for (const c of lines) {
  test(`diagnostics export holds no ${c.name}`, () => {
    const d = new Diagnostics();
    d.hold(bearer, address, device);
    d.add('warn', c.text, { detail: c.text });
    const out = d.export();
    for (const leak of c.leaks) assert.ok(!out.includes(leak), `${leak} leaked: ${out}`);
    assert.match(out, /\[redacted\]/);
  });
}

test('registered secrets are hidden in whatever shape they appear', () => {
  const d = new Diagnostics();
  d.hold(bearer, address, device);
  d.add('info', `odd:${bearer}:${address}:${device}`);
  const out = d.export();
  for (const s of [bearer, address, device]) assert.ok(!out.includes(s));
});

test('diagnostics redact the LiveKit negotiation warning from the emulator smoke run', () => {
  // The message and context from 15-diagnostics-end.png on 2026-11-18,
  // with the identifiers replaced by values of the same shape.
  const message = 'negotiation disconnected';
  const context = {
    room: 'conch-ax2bcdefghjkmnpqrstuvwxyza',
    roomID: 'RM_A1b2C3d4E5f6',
    participant: 'p2',
    participantID: 'PA_B2c3D4e5F6g7',
  };
  const d = new Diagnostics();
  d.add('warn', message, context);
  const redacted = '{"room":"[redacted]","roomID":"[redacted]","participant":"[redacted]","participantID":"[redacted]"}';
  assert.equal(d.export(), `warn: ${message} ${redacted}`);
  assert.equal(scrub(`warn: ${message} ${JSON.stringify(context)}`), `warn: ${message} ${redacted}`);
});

test('diagnostics hide opaque room and participant context and keep unrelated fields', () => {
  const d = new Diagnostics();
  d.add('warn', 'rtc disconnected', { nested: { roomName: 'arbitrary name', roomSid: 42, participantIdentity: 'arbitrary identity', status: 503 } });
  assert.equal(d.export(), 'warn: rtc disconnected {"nested":{"roomName":"[redacted]","roomSid":"[redacted]","participantIdentity":"[redacted]","status":503}}');
});

void test('diagnostics hide identifiers at the starts of lines in nested SDK context', () => {
  const d = new Diagnostics();
  d.add('warn', 'negotiation disconnected', {
    error: { details: ['remote description\nPA_A1b2C3d4E5f6\r\nRM_B2c3D4e5F6g7\np42.screen\nlab-2-abcdefghijklmnopqrstuvwxyz'] },
    status: 503,
  });
  assert.equal(d.export(), 'warn: negotiation disconnected ' + JSON.stringify({
    error: { details: ['remote description\n[redacted]\r\n[redacted]\n[redacted]\n[redacted]'] },
    status: 503,
  }));
});

test('scrub hides configurable room names and suffixed identities in warning text', () => {
  assert.equal(scrub('room lab-2-abcdefghijklmnopqrstuvwxyz closed for p42.screen and p1.view'), 'room [redacted] closed for [redacted] and [redacted]');
});

test('ordinary text survives', () => {
  assert.equal(scrub('gate open at 1200 ms'), 'gate open at 1200 ms');
});

test('the ring is bounded', () => {
  const d = new Diagnostics(3);
  for (let i = 0; i < 10; i++) d.add('info', `line ${i}`);
  assert.equal(d.export().split('\n').length, 3);
});

test('a held bare host and host:port are hidden, as a LiveKit grant registers them', () => {
  const d = new Diagnostics();
  d.hold('mybox:7880', 'mybox');
  d.add('warn', 'room connect to mybox:7880 failed; mybox unreachable');
  const out = d.export();
  assert.ok(!out.includes('mybox'), out);
});

test('scrub leaves ordinary log lines readable', () => {
  assert.equal(scrub('lifecycle: app active'), 'lifecycle: app active');
  assert.equal(scrub('http: voicePresence: 200'), 'http: voicePresence: 200');
});

// Direct messages (#3332): the four things no log may hold, and the words of a
// search (#3335), each through the path a log line takes.
const forbidden = { body: 'the cake is hidden', peer_name: 'Grace Hopper', principal_id: 90417, conversation_id: 80532, q: 'the cake', query: 'the cake' } as const;

for (const [key, value] of Object.entries(forbidden)) {
  test(`diagnostics hide a direct message's ${key} given as context, at any depth`, () => {
    const d = new Diagnostics();
    d.add('warn', 'request failed', { [key]: value, nested: [{ [key]: value }], status: 503 });
    assert.equal(d.export(), `warn: request failed {"${key}":"[redacted]","nested":[{"${key}":"[redacted]"}],"status":503}`);
  });
}

const directLines: readonly { name: string; text: string; out: string }[] = [
  { name: 'a conversation in a path', text: 'GET /v1/dms/80532/messages?before=7 500', out: 'GET /v1/dms/[redacted]?before=7 500' },
  { name: 'the words of a search in a path', text: 'GET /v1/dms/80532/search?q=the%20cake&before=7 500', out: 'GET /v1/dms/[redacted]?q=[redacted]&before=7 500' },
  { name: 'a principal in a path', text: 'PUT /v1/blocks/90417', out: 'PUT /v1/blocks/[redacted]' },
  { name: 'a call in a path', text: 'POST /v1/calls/c4Kq9ZxT2mWb7LpR1vNs3A/accept', out: 'POST /v1/calls/[redacted]' },
  { name: 'ids in words', text: 'conversation 80532 with peer_id=90417', out: 'conversation [redacted] with peer_id=[redacted]' },
  { name: 'a whole frame', text: '"conversation_id": 80532', out: '"conversation_id": [redacted]' },
];

for (const c of directLines) {
  test(`diagnostics hide ${c.name}`, () => {
    const d = new Diagnostics();
    d.add('info', c.text);
    assert.equal(d.export(), `info: ${c.out}`);
  });
}
