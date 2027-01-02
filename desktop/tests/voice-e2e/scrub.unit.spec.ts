// scrub.ts without LiveKit: nothing secret stays in a log that is kept, and
// what explains a failure does (issue #3915). Every secret here is made up.
import { expect, test } from '@playwright/test';

import { livekitLine, scrub, type RoomLabels } from './scrub.ts';

const first = `e2efake-${'a'.repeat(26)}`;
const second = `e2efake-${'b'.repeat(26)}`;
const token = 'eyJmYWtlIjoxfQ.eyJmYWtlIjoyfQ.ZmFrZQ';
const line = (message: string, fields: object) =>
  ['2027-01-01T17:24:54.365Z', 'INFO', 'livekit', 'rtc/room.go:1334', message, JSON.stringify(fields)].join('\t');

test('a LiveKit line keeps who, where and why, and nothing it does not know', () => {
  const rooms: RoomLabels = new Map();
  const joined = livekitLine(line('participant active', {
    room: first, participant: 'p2', roomID: 'RM_fake', connectionType: 'udp', localAddress: '203.0.113.7',
    participantInit: { Grants: { Video: { Room: first } } }, unheardOf: 'fake-secret-value',
  }), rooms);
  expect(joined).toBe('2027-01-01T17:24:54.365Z  INFO  participant active  room=room-1 participant=p2 connectionType=udp');
  // The room that replaced it is told apart from it, and the first stays itself.
  expect(livekitLine(line('closing room', { room: second }), rooms)).toContain('room=room-2');
  expect(livekitLine(line('participant closing', { room: first, reason: 'ROOM_CLOSED' }), rooms)).toContain('room=room-1 reason=ROOM_CLOSED');
});

for (const { name, text } of [
  { name: 'a join token in an error', text: `could not join: ${token}` },
  { name: 'a join token in an address', text: `GET /rtc?access_token=${token}&auto_subscribe=0` },
  { name: 'an opaque token in an address', text: 'GET /rtc?access_token=fake-secret-value' },
  { name: 'a bearer', text: 'Authorization: Bearer fake-secret-value' },
  { name: 'a key', text: `secret: ${'0f'.repeat(32)}` },
  { name: 'a room name', text: `room ${first}, again "${first}"` },
  { name: 'an address', text: 'udp4 host 203.0.113.7:47066 and [2001:db8:1:2:3:4:5:6]:28190 and 2001:db8:1::49' },
]) {
  test(`${name} is taken out of a line of text and of an error`, () => {
    for (const out of [scrub(text, new Map()), livekitLine(line('failed', { error: text }), new Map())]) {
      for (const secret of [token, 'fake-secret-value', '0f0f', 'aaaaaaaa', '203.0.113', '2001:db8']) expect(out).not.toContain(secret);
    }
  });
}

test('a crash is kept as text, and the loopback address too', () => {
  const rooms: RoomLabels = new Map();
  expect(livekitLine('panic: runtime error: index out of range', rooms)).toBe('panic: runtime error: index out of range');
  expect(livekitLine('dial tcp 127.0.0.1:24090: connection refused', rooms)).toBe('dial tcp 127.0.0.1:24090: connection refused');
  expect(livekitLine('2027-01-01T17:24:54Z\tWARN\tlivekit\tx.go:1\tslow\t{not json', rooms)).toBe('2027-01-01T17:24:54Z  WARN  slow  (fields not readable)');
});
