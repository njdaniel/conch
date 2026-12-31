// The one per-person stream connection of a signed-in tab (issue #2253). Calls
// (calls/api.ts) and DMs (dm/api.ts) both ride GET /v1/events/person/ws, and a
// tab holds a single socket for them: the first subscriber opens it, the last
// one to leave closes it. The socket is opened through api.ts openPersonSocket,
// which is the desktop shell's socket adapter there, so nothing here knows
// which platform it runs on.
//
// Input: subscribers, each with a receive callback. Output: per connection, in
// stream order, a `connecting` event, an `open` event, then the validated
// frames (state/personStream.ts) beginning with the snapshot, and `disconnected`
// when the socket is lost; `accessLost` when the server meant the close or the
// ticket was refused. A frame from an older connection is never delivered: the
// Feed ignores events of an attempt it has moved on from.
//
// A subscriber that joins a connection already carrying frames has missed its
// snapshot and the frames since. One that cannot do without them (needsSnapshot:
// calls, which start from the snapshot) makes the hub reconnect, which gives
// every subscriber a fresh snapshot. One that reads its start from the REST
// API and checks frames against it by revision (DMs) is only told the state of
// the connection, so opening a conversation never costs a reconnect.
import { openPersonSocket, type ApiResult } from '../api';
import { Feed, maxDelay, type Clock, type FeedSocket, type FeedStatus, type SocketEvents } from './feed';
import { parsePersonFrame, type PersonFrame } from './personStream';

export type PersonEvent = { readonly connection: number } & (
  | { readonly connecting: true }
  | { readonly open: true }
  | { readonly frame: PersonFrame }
  | { readonly accessLost: true }
  | { readonly disconnected: true }
);

export interface PersonSubscriber {
  readonly receive: (event: PersonEvent) => void;
  // The account this subscriber belongs to. A subscriber for another account
  // than the connection's replaces it; one without a scope joins any.
  readonly scope?: string;
  readonly needsSnapshot?: boolean;
  // Hears the connection others hold, and neither opens nor keeps one: for a
  // subscriber that also learns what it needs in another way (blocks.tsx).
  readonly passive?: boolean;
  // True while the subscriber needs a snapshot quickly (a call is unsettled),
  // which shortens the reconnect wait.
  readonly urgent?: () => boolean;
}

export interface PersonHub {
  subscribe: (subscriber: PersonSubscriber) => () => void;
}

export interface PersonHubOptions {
  readonly open: (events: SocketEvents) => Promise<ApiResult<FeedSocket>>;
  readonly clock: Clock;
}

type Phase = FeedStatus | 'idle';

export function createPersonHub(options: PersonHubOptions): PersonHub {
  const subscribers = new Set<PersonSubscriber>();
  let connection = 0;
  let phase: Phase = 'idle';
  let seen = false;
  let scope: string | undefined;

  const held = () => [...subscribers].some((s) => s.passive !== true);

  const tell = (event: PersonEvent, only?: PersonSubscriber) => {
    for (const subscriber of only === undefined ? [...subscribers] : [only]) {
      if (subscribers.has(subscriber)) subscriber.receive(event);
    }
  };

  const feed = new Feed({
    channel: '',
    after: () => 0,
    open: (_channel, _after, events) => options.open({
      ...events,
      onClose: (code, reason) => {
        // A full server queue also uses 1008. Reopen it to get a snapshot.
        events.onClose(reason === 'subscriber too slow' ? 1013 : code, reason);
      },
    }),
    clock: options.clock,
    // An unsettled call needs a fresh snapshot quickly, even across repeated
    // failures, so the client can recover within the join deadline.
    reconnectDelayLimit: () => [...subscribers].some((s) => s.urgent?.() === true) ? 3_000 : maxDelay,
    onFrame: (raw) => {
      const frame = parsePersonFrame(raw);
      if (frame === null) return;
      seen = true;
      tell({ connection, frame });
    },
    onStatus: (status) => {
      phase = status;
      // Feed scopes all callbacks to the current socket attempt and
      // reconnects after the heartbeat watchdog detects silence.
      if (status === 'connecting') {
        seen = false;
        tell({ connection: ++connection, connecting: true });
      }
      if (status === 'open') tell({ connection, open: true });
      if (status === 'denied' || status === 'unauthorized') tell({ connection, accessLost: true });
      if (status === 'waiting') tell({ connection, disconnected: true });
    },
  });

  return {
    subscribe(subscriber) {
      const other = scope !== undefined && subscriber.scope !== undefined && scope !== subscriber.scope;
      if (other) {
        // Another account: what belonged to the old one is told it lost its
        // access. A subscriber with no scope stays and gets the new connection.
        for (const old of [...subscribers]) {
          if (old.scope === undefined) continue;
          subscribers.delete(old);
          old.receive({ connection, accessLost: true });
        }
        feed.stop();
        phase = 'idle';
        seen = false;
      }
      if (subscriber.scope !== undefined) scope = subscriber.scope;
      subscribers.add(subscriber);
      const idle = phase === 'idle' || phase === 'denied' || phase === 'unauthorized';
      if (idle) {
        if (subscriber.passive !== true) feed.start();
      } else if (phase === 'waiting') {
        tell({ connection, disconnected: true }, subscriber);
      } else if (seen && subscriber.needsSnapshot === true) {
        // It missed this connection's snapshot: reconnect for a fresh one.
        feed.start();
      } else {
        // Joining mid-connection: told how it stands, then frames as they come.
        tell({ connection, connecting: true }, subscriber);
        if (phase === 'open') tell({ connection, open: true }, subscriber);
      }
      return () => {
        if (!subscribers.delete(subscriber) || held()) return;
        feed.stop();
        phase = 'idle';
        seen = false;
        scope = undefined;
      };
    },
  };
}

// The tab's hub.
export const personHub: PersonHub = createPersonHub({
  // Looked up per attempt, so the platform's adapter is whatever api.ts holds then.
  open: (events) => openPersonSocket(events),
  clock: {
    setTimeout: (run, ms) => window.setTimeout(run, ms),
    clearTimeout: (handle) => { window.clearTimeout(handle as number); },
  },
});
