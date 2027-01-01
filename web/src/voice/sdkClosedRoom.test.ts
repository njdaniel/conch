// Runs livekit-client itself, for the one place that reaches into it
// (disconnectForGood in sdk.ts, issue #3858). A new version of the SDK that
// changes what it relies on fails here. The WebSocket and fetch are stubs:
// nothing leaves the test.
import { ConnectionState, Room } from 'livekit-client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { disconnectForGood } from './sdk';

// A LiveKit that does not answer: a socket opens only on command, and the
// SDK's look at why one failed (/rtc/validate) is answered only on command.
class Socket {
  static all: Socket[] = [];
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSING = 2;
  static readonly CLOSED = 3;
  binaryType = '';
  readyState = 0;
  onopen: (() => void) | null = null;
  onclose: ((e: { code: number; reason: string }) => void) | null = null;
  onerror: ((e: unknown) => void) | null = null;
  onmessage: ((e: unknown) => void) | null = null;
  private readonly listeners = new Map<string, ((e: unknown) => void)[]>();
  constructor(readonly url: string) {
    Socket.all.push(this);
  }
  addEventListener(type: string, listener: (e: unknown) => void): void {
    this.listeners.set(type, [...(this.listeners.get(type) ?? []), listener]);
  }
  removeEventListener(): void { /* not used for the outcome */ }
  send(): void { /* nobody listens */ }
  close(): void {
    this.fail();
  }
  fail(): void {
    if (this.readyState === Socket.CLOSED) return;
    this.readyState = Socket.CLOSED;
    const closed = { code: 1006, reason: 'gone' };
    for (const [type, handler] of [['error', this.onerror], ['close', this.onclose]] as const) {
      handler?.(closed);
      for (const listener of this.listeners.get(type) ?? []) listener(closed);
    }
  }
}

// Enough of a peer connection for the SDK to make one.
class Peer {
  addTransceiver(): void { /* not used */ }
  createDataChannel(): object { return { addEventListener: () => undefined }; }
  close(): void { /* not used */ }
  getSenders(): [] { return []; }
  getTransceivers(): [] { return []; }
  addEventListener(): void { /* not used */ }
  removeEventListener(): void { /* not used */ }
}

const settle = () => new Promise((resolve) => setTimeout(resolve, 20));

describe('a room ended while the SDK reconnects', () => {
  let answer: () => void = () => undefined;
  beforeEach(() => {
    Socket.all = [];
    vi.stubGlobal('WebSocket', Socket);
    vi.stubGlobal('fetch', () => new Promise((resolve) => {
      answer = () => { resolve({ status: 200, statusText: 'OK', text: () => Promise.resolve('') }); };
    }));
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  const options = { autoSubscribe: false, e2eeEnabled: false, maxRetries: 0, websocketTimeout: 60_000 };

  // reconnecting is a room as LiveKit's freeze leaves it: one reconnect's
  // socket failed, and the SDK still asks why; the next reconnect waits for it.
  async function reconnecting() {
    const room = new Room({ singlePeerConnection: false });
    const { engine } = room;
    room.state = ConnectionState.Reconnecting;
    const first = engine.join('wss://lk.example', 'tok-abcdef', options, undefined, true).catch(() => 'failed');
    await settle();
    expect(Socket.all).toHaveLength(1);
    Socket.all[0]?.fail();
    await settle();
    await engine.client.close();
    const second = engine.join('wss://lk.example', 'tok-abcdef', options, undefined, true).then(() => 'joined', () => 'failed');
    await settle();
    expect(Socket.all).toHaveLength(1);
    return { room, engine, first, second };
  }

  it('opens no connection for it once LiveKit answers', async () => {
    const { room, engine, second } = await reconnecting();
    await disconnectForGood(room);
    answer();
    expect(await second).toBe('failed');
    await settle();
    expect(Socket.all).toHaveLength(1);
    expect(engine.isClosed).toBe(true);
  });

  // The fault itself, in the SDK. When this fails, a new version has mended
  // it, and disconnectForGood can go.
  it('would open one with the SDK\'s disconnect alone', async () => {
    const { room, engine } = await reconnecting();
    await room.disconnect(true);
    answer();
    await settle();
    expect(Socket.all).toHaveLength(2);
    await engine.client.close();
  });

  // joining is a room that was up and joins again, its client's own answers to
  // a join stubbed: what counts is that the engine, closed, is open again for
  // a late one.
  async function joining() {
    const room = new Room({ singlePeerConnection: false });
    const { engine } = room;
    vi.stubGlobal('RTCPeerConnection', Peer);
    const answer = { subscriberPrimary: true, serverVersion: 'test' } as Awaited<ReturnType<typeof engine.client.join>>;
    let late: () => void = () => undefined;
    vi.spyOn(engine.client, 'join').mockResolvedValueOnce(answer).mockImplementation(() => new Promise((resolve) => {
      late = () => { resolve(answer); };
    }));
    const left = vi.spyOn(engine.client, 'sendLeave').mockResolvedValue(undefined);
    await engine.join('wss://lk.example', 'tok-abcdef', options, undefined, true);
    expect(engine.isClosed).toBe(false);
    room.state = ConnectionState.Reconnecting;
    const join = engine.join('wss://lk.example', 'tok-abcdef', options, undefined, true).catch(() => undefined);
    return { room, engine, left, comesUp: async () => { late(); await join; } };
  }

  it.each([
    ['disconnectForGood closes again', disconnectForGood, true],
    ['the SDK\'s disconnect alone leaves open', (room: Room) => room.disconnect(true), false],
  ] as const)('a join that comes up late is one that %s', async (_what, disconnect, closed) => {
    const { room, engine, left, comesUp } = await joining();
    await disconnect(room);
    expect(engine.isClosed).toBe(true);
    const before = left.mock.calls.length;
    await comesUp();
    await settle();
    expect(engine.isClosed).toBe(closed);
    expect(left.mock.calls.length - before).toBe(closed ? 1 : 0);
  });

  it('a join that comes up during the disconnect is closed too', async () => {
    const { room, engine, comesUp } = await joining();
    // The engine is closed before its client: the join comes up in between.
    const close = vi.spyOn(engine.client, 'close').mockImplementationOnce(comesUp);
    await disconnectForGood(room);
    expect(close).toHaveBeenCalled();
    await settle();
    expect(engine.isClosed).toBe(true);
  });

  // A resume takes the old session up again. The engine stays closed, and only
  // its client is open.
  it.each([
    ['after disconnectForGood is left and closed', disconnectForGood, 'after', true],
    ['during disconnectForGood is left and closed', disconnectForGood, 'during', true],
    ['after the SDK\'s disconnect alone stays', (room: Room) => room.disconnect(true), 'after', false],
  ] as const)('a resume that comes up %s', async (_what, disconnect, when, closed) => {
    const room = new Room({ singlePeerConnection: false, reconnectPolicy: { nextRetryDelayInMs: () => 0 } });
    const { engine } = room;
    const { client } = engine;
    vi.stubGlobal('RTCPeerConnection', Peer);
    let open = true;
    vi.spyOn(client, 'isDisconnected', 'get').mockImplementation(() => !open);
    const close = vi.spyOn(client, 'close').mockImplementation(() => { open = false; return Promise.resolve(); });
    const left = vi.spyOn(client, 'sendLeave').mockResolvedValue(undefined);
    vi.spyOn(client, 'join').mockResolvedValue({ subscriberPrimary: true, serverVersion: 'test' } as Awaited<ReturnType<typeof client.join>>);
    let comesUp: () => void = () => undefined;
    const resume = vi.spyOn(client, 'reconnect').mockImplementation(() => new Promise((resolve) => {
      comesUp = () => { open = true; resolve(undefined); };
    }));
    await engine.join('wss://lk.example', 'tok-abcdef', options, undefined, true);
    const transports = engine.pcManager;
    if (transports === undefined) throw new Error('LiveKit made no transports');
    // Connected, so that the SDK resumes rather than starts over.
    Object.defineProperty(transports, 'currentState', { value: 2 });
    room.state = ConnectionState.Reconnecting;
    client.onClose?.('gone');
    await settle();
    expect(resume).toHaveBeenCalledTimes(1);

    if (when === 'during') close.mockImplementationOnce(() => { open = false; comesUp(); return settle().then(() => undefined); });
    await disconnect(room);
    const before = when === 'after' ? left.mock.calls.length : 1;
    if (when === 'after') comesUp();
    await settle();
    expect(open).toBe(!closed);
    expect(left.mock.calls.length - before).toBe(closed ? 1 : 0);
  });
});
