/// <reference types="node" />
// The person stream's socket on Android (#3332, src/app/socket.ts): React
// Native ignores a close() that comes before the socket is open, so one that
// is given up while it connects must be closed when it opens.
import test from 'node:test';
import assert from 'node:assert/strict';
import { silenceTimeout } from '../src/logic/personStream';
import { socketOpener, type PhoneSocket } from '../src/app/socket';
import { DmServer, me, rest, signedIn, type Setup } from './dmServer';

const grace = 5;

// phone is a WebSocket class that behaves as React Native's on Android.
function phone() {
  const all: AndroidSocket[] = [];
  class AndroidSocket implements PhoneSocket {
    onopen: PhoneSocket['onopen'] = null;
    onmessage: PhoneSocket['onmessage'] = null;
    onclose: PhoneSocket['onclose'] = null;
    // Whether the server has the connection.
    connected = false;

    constructor(readonly url: string) {
      all.push(this);
    }

    // The handshake completes, whatever was asked meanwhile.
    open(): void {
      this.connected = true;
      this.onopen?.(undefined as never);
    }

    close(): void {
      this.connected = false;
    }
  }
  const last = (): AndroidSocket => {
    const socket = all.at(-1);
    assert.ok(socket !== undefined);
    return socket;
  };
  return { AndroidSocket, all, last };
}

async function connecting() {
  const server = new DmServer();
  server.add(12, grace, 'Grace');
  const { AndroidSocket, all, last } = phone();
  const setup = await signedIn(server, undefined, socketOpener(AndroidSocket));
  assert.equal(all.length, 1);
  return { ...setup, all, last };
}

const ends: readonly { name: string; end: (s: Setup) => void; again: boolean }[] = [
  { name: 'the app leaves the front', end: (s) => s.dms.setFront(false), again: false },
  { name: 'the person signs out', end: (s) => s.api.signOut(), again: false },
  { name: 'another server is typed', end: (s) => s.api.setServer('https://other.test'), again: false },
  // The stream gives the silent attempt up and makes another.
  { name: 'the handshake takes longer than the watchdog', end: (s) => s.clock.advance(silenceTimeout), again: true },
];
for (const c of ends) {
  test(`${c.name} while the socket connects: it is closed as soon as it opens, and nothing it says is heard`, async () => {
    const s = await connecting();
    const socket = s.last();
    c.end(s);
    await rest();
    const before = s.dms.state;
    socket.open();
    assert.equal(socket.connected, false);
    socket.onmessage?.({ data: JSON.stringify({ ...s.server.snapshot(), conversations: [] }) });
    socket.onclose?.({ code: 1008, reason: 'credential invalid' });
    await rest();
    assert.equal(s.dms.state, before);
    assert.deepEqual(s.signals, []);
    s.clock.advance(2_000);
    await rest();
    assert.equal(s.all.length, c.again ? 2 : 1);
    if (!c.again) return;
    s.last().open();
    assert.equal(s.last().connected, true);
    assert.equal(s.dms.state.lost, false);
  });
}

test('an open socket is heard, and closed when the app leaves the front', async () => {
  const s = await connecting();
  s.last().open();
  s.last().onmessage?.({ data: JSON.stringify(s.server.snapshot()) });
  const message = s.server.write(12, grace, 'hi');
  assert.notEqual(message.author_id, me);
  s.last().onmessage?.({ data: JSON.stringify(message) });
  await rest();
  assert.equal(s.dms.state.unread, 1);
  assert.equal(s.last().connected, true);
  s.dms.setFront(false);
  assert.equal(s.last().connected, false);
});

test('a socket that is lost is told with its code', () => {
  const { AndroidSocket, last } = phone();
  const closes: unknown[] = [];
  socketOpener(AndroidSocket)('wss://example.test', { onOpen: () => undefined, onFrame: () => undefined, onClose: (code, reason) => closes.push([code, reason]) });
  last().onclose?.({ code: 1001, reason: 'server shutting down' });
  last().onclose?.({});
  assert.deepEqual(closes, [[1001, 'server shutting down'], [1006, undefined]]);
});
