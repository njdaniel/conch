/// <reference types="node" />
// A socket closed while it connects (#3711, src/app/keptClose.ts), over a class
// that does what React Native's does on Android: the native side knows a socket
// only once it is open, so a close() before that does nothing there.
import test from 'node:test';
import assert from 'node:assert/strict';
import { keepingClose, type NativeSocket } from '../src/app/keptClose';

const sockets: AndroidSocket[] = [];

class AndroidSocket extends EventTarget {
  static readonly OPEN = 1;
  readyState = 0;
  // What the server sees: let in, and with which close code the socket went.
  connected = false;
  readonly closes: unknown[] = [];

  constructor(
    readonly url: string,
    readonly protocols?: string | string[] | null,
  ) {
    super();
    sockets.push(this);
  }

  close(code?: number, reason?: string): void {
    if (this.readyState >= 2) return;
    this.readyState = 2;
    if (!this.connected) return;
    this.connected = false;
    this.closes.push([code, reason]);
  }

  open(): void {
    this.connected = true;
    this.readyState = 1;
    this.dispatchEvent(new Event('open'));
  }

  ended(...types: string[]): void {
    this.connected = false;
    this.readyState = 3;
    for (const type of types) this.dispatchEvent(new Event(type));
  }
}

function connect(): { socket: NativeSocket; native: AndroidSocket; heard: string[] } {
  const socket = new (keepingClose(AndroidSocket))('wss://voice.test/rtc', []);
  const native = sockets.at(-1);
  assert.ok(native !== undefined);
  const heard: string[] = [];
  for (const type of ['open', 'message', 'error', 'close']) native.addEventListener(type, () => heard.push(type));
  return { socket, native, heard };
}

const message = () => new Event('message');

test('a socket closed while it connects is closed as soon as it opens, with the same code, and hears no message', () => {
  const { socket, native, heard } = connect();
  socket.close(1000, 'left');
  native.open();
  assert.equal(native.connected, false);
  assert.deepEqual(native.closes, [[1000, 'left']]);
  // Sent by the server before it saw the close.
  native.dispatchEvent(message());
  native.ended('close');
  assert.deepEqual(heard, ['open', 'close']);
});

test('a handshake that fails after the close is told as before', () => {
  const { socket, native, heard } = connect();
  socket.close();
  native.ended('error', 'close');
  assert.deepEqual([heard, native.closes], [['error', 'close'], []]);
});

test('any other socket is as it was, also beside one that was closed early', () => {
  const early = connect();
  const { socket, native, heard } = connect();
  early.socket.close();
  early.native.open();
  native.open();
  native.dispatchEvent(message());
  assert.equal(native.connected, true);
  socket.close(3000, 'done');
  socket.close();
  // A message on its way when an open socket is closed is still told.
  native.dispatchEvent(message());
  native.ended('close');
  assert.deepEqual(heard, ['open', 'message', 'message', 'close']);
  assert.deepEqual(native.closes, [[3000, 'done']]);
  assert.deepEqual([native.url, native.protocols], ['wss://voice.test/rtc', []]);
});

test('the constants of the class are still there', () => {
  assert.equal((keepingClose(AndroidSocket) as unknown as typeof AndroidSocket).OPEN, 1);
});
