// Copied from web/src/state/personStream.ts, web/src/state/personHub.ts and
// web/src/state/feed.ts at aef390b9 and adapted for the phone (#3332).
//
// The one connection to GET /v1/events/person/ws, which is scoped to the
// signed-in person: their direct messages and their calls, no channel. The
// browser has one per tab, opened by its first subscriber; the phone has one
// per sign-in, which the app starts and stops (app/dm/session.ts), since it is
// closed whenever the app is not in front.
//
// Input: `open`, which asks for a ticket and opens the socket, a clock, and
// listeners. Output: to every listener, per connection and in order,
// `connecting`, `open`, then the validated frames beginning with the hello and
// the snapshot, and `disconnected` when the socket is lost. `accessLost` ends
// it: the server closed it with 1008, or the ticket was refused as the
// credential's end. Nothing is retried after that until start() is called.
//
// It owns one socket and its timers, and nothing else. It never logs.
import type { Clock } from './clock';
import {
  blocksChangedV1,
  blocksChangedV1Schema,
  dmChangedV1,
  dmChangedV1Schema,
  dmMessageEditedV1,
  dmMessageEditedV1Schema,
  dmMessageRemovedV1,
  dmMessageRemovedV1Schema,
  dmMessageV1,
  dmMessageV1Schema,
  dmSnapshotV1,
  dmSnapshotV1Schema,
  heartbeatV1Schema,
  personStreamHelloV1,
  personStreamHelloV1Schema,
  privateCallRingingV1,
  privateCallRingingV1Schema,
  privateCallSnapshotV1,
  privateCallSnapshotV1Schema,
  privateCallStateV1,
  privateCallStateV1Schema,
  privateCallStopRingingV1,
  privateCallStopRingingV1Schema,
  type DMChangedV1,
  type DMMessageEditedV1,
  type DMMessageRemovedV1,
  type DMMessageV1,
  type DMSnapshotV1,
  type PersonStreamHelloV1,
  type PrivateCallRingingV1,
  type PrivateCallSnapshotV1,
  type PrivateCallStateV1,
  type PrivateCallStopRingingV1,
} from './schema/generated';
import { fromServer, type Validator } from './schema/validate';

export type PrivateCallFrame = PrivateCallRingingV1 | PrivateCallSnapshotV1 | PrivateCallStateV1 | PrivateCallStopRingingV1;

export type PersonFrame =
  | { readonly kind: 'hello'; readonly hello: PersonStreamHelloV1 }
  // It replaces what the app holds: a frame for a conversation at or below
  // that conversation's revision in it is a duplicate to ignore.
  | { readonly kind: 'snapshot'; readonly snapshot: DMSnapshotV1 }
  // A new message, an edit or a removal: the message's current copy.
  | { readonly kind: 'message'; readonly message: DMMessageV1 }
  | { readonly kind: 'changed'; readonly changed: DMChangedV1 }
  | { readonly kind: 'call'; readonly frame: PrivateCallFrame }
  // The person's own block list changed. It does not say how. A server sends it
  // on this stream since #3710: logic/blocks.ts says what the app does with an
  // older one.
  | { readonly kind: 'blocks_changed' };

const callChecks: Readonly<Record<PrivateCallFrame['schema'], Validator<PrivateCallFrame>>> = {
  [privateCallRingingV1Schema]: privateCallRingingV1,
  [privateCallSnapshotV1Schema]: privateCallSnapshotV1,
  [privateCallStateV1Schema]: privateCallStateV1,
  [privateCallStopRingingV1Schema]: privateCallStopRingingV1,
};

// Through fromServer, as the client reads an answer: a field a newer server
// added is dropped and the frame is used (#3798).
function checked<T>(check: Validator<T>, body: object): T | null {
  return fromServer(check)(body).length === 0 ? (body as T) : null;
}

// parsePersonFrame is the one reader of the stream's frames. A frame whose
// schema this app does not know, one that fails its validator, and anything
// that is not JSON is null, so a later server's frames are skipped.
export function parsePersonFrame(data: unknown): PersonFrame | null {
  if (typeof data !== 'string') return null;
  let body: unknown;
  try {
    body = JSON.parse(data);
  } catch {
    return null;
  }
  if (typeof body !== 'object' || body === null) return null;
  const schema: unknown = (body as { schema?: unknown }).schema;
  switch (schema) {
    case personStreamHelloV1Schema: {
      const hello = checked(personStreamHelloV1, body);
      return hello === null ? null : { kind: 'hello', hello };
    }
    case dmSnapshotV1Schema: {
      const snapshot = checked(dmSnapshotV1, body);
      return snapshot === null ? null : { kind: 'snapshot', snapshot };
    }
    case dmMessageV1Schema: {
      const message = checked(dmMessageV1, body);
      return message === null ? null : { kind: 'message', message };
    }
    case dmMessageEditedV1Schema: {
      const edited: DMMessageEditedV1 | null = checked(dmMessageEditedV1, body);
      return edited === null ? null : { kind: 'message', message: edited.message };
    }
    case dmMessageRemovedV1Schema: {
      const removed: DMMessageRemovedV1 | null = checked(dmMessageRemovedV1, body);
      return removed === null ? null : { kind: 'message', message: removed.message };
    }
    case dmChangedV1Schema: {
      const changed = checked(dmChangedV1, body);
      return changed === null ? null : { kind: 'changed', changed };
    }
    case blocksChangedV1Schema:
      return checked(blocksChangedV1, body) === null ? null : { kind: 'blocks_changed' };
    case privateCallRingingV1Schema:
    case privateCallSnapshotV1Schema:
    case privateCallStateV1Schema:
    case privateCallStopRingingV1Schema: {
      const frame = checked(callChecks[schema], body);
      // An unavailable invite is private to the REST caller and never streamed.
      if (frame === null || ('call' in frame && frame.call?.state === 'unavailable')) return null;
      return { kind: 'call', frame };
    }
    default:
      return null;
  }
}

// A close the server meant: a revoked credential, a disabled person.
export const policyClose = 1008;
// The one other use of 1008: a socket that read too slowly. It is a lost
// connection like any other, and the next one brings a fresh snapshot.
const tooSlow = 'subscriber too slow';

// How long a socket may be silent before it is taken for dead. The server
// sends a heartbeat frame every 25 s, so one lost frame is survived.
export const silenceTimeout = 60_000;
export const firstDelay = 1_000;
export const maxDelay = 30_000;

function isHeartbeat(data: unknown): boolean {
  if (typeof data !== 'string' || data.length > 64) return false;
  try {
    return (JSON.parse(data) as { schema?: unknown } | null)?.schema === heartbeatV1Schema;
  } catch {
    return false;
  }
}

export interface SocketEvents {
  readonly onOpen: () => void;
  readonly onFrame: (data: unknown) => void;
  readonly onClose: (code: number, reason?: string) => void;
}

export interface SocketHandle {
  readonly close: () => void;
}

// What opening came to: the socket, a refusal that ends the stream (the
// credential is dead, or may not reach DMs at all), or a failure to retry.
export type OpenResult = { readonly ok: true; readonly value: SocketHandle } | { readonly ok: false; readonly final: boolean };

export type PersonEvent =
  | { readonly type: 'connecting' }
  | { readonly type: 'open' }
  | { readonly type: 'frame'; readonly frame: PersonFrame }
  | { readonly type: 'disconnected' }
  | { readonly type: 'accessLost' };

export type StreamStatus = 'stopped' | 'connecting' | 'open' | 'waiting' | 'ended';

export interface PersonStreamOptions {
  readonly open: (events: SocketEvents) => Promise<OpenResult>;
  readonly clock: Clock;
}

export class PersonStream {
  private readonly options: PersonStreamOptions;
  private readonly listeners = new Set<(event: PersonEvent) => void>();
  private socket: SocketHandle | null = null;
  private timer: unknown = null;
  private watchdog: unknown = null;
  private delay = firstDelay;
  // Each attempt has a number; what an older one says is ignored.
  private attempt = 0;
  private now: StreamStatus = 'stopped';

  constructor(options: PersonStreamOptions) {
    this.options = options;
  }

  get status(): StreamStatus {
    return this.now;
  }

  // Listeners stay across stop and start.
  subscribe(listener: (event: PersonEvent) => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  // start connects at once, dropping any socket or wait in progress.
  start(): void {
    this.delay = firstDelay;
    this.connect();
  }

  // stop ends it and says nothing more.
  stop(): void {
    this.attempt++;
    this.clear();
    this.now = 'stopped';
  }

  private tell(event: PersonEvent): void {
    for (const listener of [...this.listeners]) listener(event);
  }

  private clear(): void {
    if (this.timer !== null) this.options.clock.clearTimeout(this.timer);
    this.timer = null;
    if (this.watchdog !== null) this.options.clock.clearTimeout(this.watchdog);
    this.watchdog = null;
    const { socket } = this;
    this.socket = null;
    socket?.close();
  }

  // arm (re)starts the silence watchdog. It covers the ticket request and the
  // handshake too: a connection that never completes is as lost as a quiet one.
  private arm(mine: number): void {
    if (this.watchdog !== null) this.options.clock.clearTimeout(this.watchdog);
    this.watchdog = this.options.clock.setTimeout(() => {
      this.watchdog = null;
      if (mine === this.attempt) this.wait();
    }, silenceTimeout);
  }

  private connect(): void {
    this.clear();
    const mine = ++this.attempt;
    const live = (): boolean => mine === this.attempt;
    this.now = 'connecting';
    this.arm(mine);
    this.tell({ type: 'connecting' });
    if (!live()) return;
    const events: SocketEvents = {
      onOpen: () => {
        if (!live()) return;
        this.delay = firstDelay;
        this.arm(mine);
        this.now = 'open';
        this.tell({ type: 'open' });
      },
      onFrame: (data) => {
        if (!live()) return;
        this.arm(mine);
        if (isHeartbeat(data)) return;
        const frame = parsePersonFrame(data);
        if (frame !== null) this.tell({ type: 'frame', frame });
      },
      onClose: (code, reason) => {
        if (!live()) return;
        this.socket = null;
        if (code === policyClose && reason !== tooSlow) this.end();
        else this.wait();
      },
    };
    this.options.open(events).then(
      (result) => {
        if (!live()) {
          // Stopped while the ticket was being fetched: leave no socket.
          if (result.ok) result.value.close();
          return;
        }
        if (result.ok) this.socket = result.value;
        else if (result.final) this.end();
        else this.wait();
      },
      () => {
        if (live()) this.wait();
      },
    );
  }

  private end(): void {
    this.attempt++;
    this.clear();
    this.now = 'ended';
    this.tell({ type: 'accessLost' });
  }

  private wait(): void {
    const mine = ++this.attempt;
    this.clear();
    this.now = 'waiting';
    this.timer = this.options.clock.setTimeout(() => {
      this.timer = null;
      this.connect();
    }, this.delay);
    this.delay = Math.min(this.delay * 2, maxDelay);
    if (mine === this.attempt) this.tell({ type: 'disconnected' });
  }
}
