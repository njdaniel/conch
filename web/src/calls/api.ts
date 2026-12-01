import { dmRequest, dmTransport, openPersonSocket, type DmCall } from '../api';
import { withRequestDeadline } from '../requestDeadline';
import { errorV0, type ErrorV0 } from '../schema/error';
import {
  listPrivateCallsResponseV1, privateCallConflictV1, privateCallResponseV1, privateCallSnapshotV1,
  type InvitePrivateCallRequestV1, type ListPrivateCallsResponseV1, type PrivateCallActionRequestV1,
  type PrivateCallConflictV1, type PrivateCallResponseV1, type PrivateCallSessionV1, type PrivateCallSnapshotV1,
} from '../schema/generated';
import { fromServer } from '../schema/validate';
import { Feed } from '../state/feed';
import { parsePersonFrame, type PrivateCallFrame } from '../state/personStream';

export interface CallScope {
  readonly origin: string;
  readonly account: number;
}

export type CallAction = 'accept' | 'decline' | 'cancel' | 'hangup';

export type CallEvent = { readonly scope: CallScope } & (
  | { readonly frame: PrivateCallFrame; readonly sampledAt?: number }
  | { readonly accessLost: true }
  | { readonly disconnected: true }
);

export type CallReply =
  | { readonly kind: 'ok'; readonly value: PrivateCallResponseV1 }
  | { readonly kind: 'conflict'; readonly value: PrivateCallConflictV1 }
  | { readonly kind: 'unavailable' }
  | { readonly kind: 'access-lost' }
  | { readonly kind: 'no-reply' }
  | { readonly kind: 'failed' };

export interface PrivateCallAPI {
  // Each subscription delivers validated frames in stream order, with a
  // snapshot on reconnect. Stamp snapshots with the controller's delivery
  // sequence at socket open or recovery GET send. Access loss ends the binding.
  subscribe(scope: CallScope, receive: (event: CallEvent) => void, signal: AbortSignal, deliverySequence?: () => number): void;
  // An idle snapshot omits call. A null response means access was lost.
  current(scope: CallScope, signal: AbortSignal): Promise<PrivateCallSnapshotV1 | null>;
  invite(scope: CallScope, conversation: number, request: InvitePrivateCallRequestV1, signal: AbortSignal): Promise<CallReply>;
  action(scope: CallScope, call: string, action: CallAction, request: PrivateCallActionRequestV1, signal: AbortSignal): Promise<CallReply>;
  history(scope: CallScope, conversation: number, signal: AbortSignal): Promise<ListPrivateCallsResponseV1 | null>;
  session?(scope: CallScope, call: string, signal: AbortSignal): Promise<PrivateCallSessionV1>;
}

export interface PrivateCallMedia {
  // Called only after an explicit Join and a final check of the grant against
  // the current attempt. The adapter observes the signal before starting
  // capture. On abort it stops local capture and playback immediately and
  // tears down the connection, including during startup.
  connect(scope: CallScope, grant: PrivateCallSessionV1, signal: AbortSignal): Promise<void>;
}

const { call } = dmRequest;
const commands = {
  accept: 'acceptPrivateCall',
  decline: 'declinePrivateCall',
  cancel: 'cancelPrivateCall',
  hangup: 'hangupPrivateCall',
} as const;

// The server returns an unavailable attempt for peer eligibility. Its own-DM
// switch and caller-side refusals must use the same status in the call UI.
const unavailable = new Set(['dms_off', 'dm_not_found', 'contact_unavailable', 'call_in_progress', 'voice_not_allowed']);

async function send(request: DmCall, body: InvitePrivateCallRequestV1 | PrivateCallActionRequestV1, signal: AbortSignal): Promise<CallReply> {
  const reply = await dmTransport.write(request, body, signal);
  if (reply.kind === 'unauthorized') return { kind: 'access-lost' };
  if (reply.kind === 'none') return { kind: 'no-reply' };
  const { res } = reply;
  const doc: unknown = await res.json().catch(() => null);
  if (res.ok && fromServer(privateCallResponseV1)(doc).length === 0) {
    return { kind: 'ok', value: doc as PrivateCallResponseV1 };
  }
  if (res.status === 409 && fromServer(privateCallConflictV1)(doc).length === 0) {
    const conflict = doc as PrivateCallConflictV1;
    if (conflict.code === 'call_state_changed') return { kind: 'conflict', value: conflict };
  }
  if (!res.ok && fromServer(errorV0)(doc).length === 0) {
    const { code } = doc as ErrorV0;
    if (code === 'own_sign_in_required') return { kind: 'access-lost' };
    if (request.op === 'invitePrivateCall' && unavailable.has(code)) return { kind: 'unavailable' };
  }
  return { kind: 'failed' };
}

async function readCurrent(_scope: CallScope, signal: AbortSignal): Promise<PrivateCallSnapshotV1 | null> {
  const result = await dmTransport.read(call('currentPrivateCall'), privateCallSnapshotV1, signal);
  if (result.ok) return result.value;
  if (result.failure === 'unauthorized' || result.code === 'own_sign_in_required') return null;
  throw new Error('Current call is unavailable');
}

export const privateCallAPI: PrivateCallAPI = {
  subscribe(scope, receive, signal, deliverySequence) {
    let recovery: AbortController | undefined;
    let socketOpenedAt: number | undefined;
    const feed = new Feed({
      channel: '',
      after: () => 0,
      open: (_channel, _after, events) => openPersonSocket({
        ...events,
        onClose: (code, reason) => {
          // A full server queue also uses 1008. Reopen it to get a snapshot.
          events.onClose(reason === 'subscriber too slow' ? 1013 : code, reason);
        },
      }),
      clock: {
        setTimeout: (run, ms) => window.setTimeout(run, ms),
        clearTimeout: (handle) => { window.clearTimeout(handle as number); },
      },
      onFrame: (raw) => {
        const parsed = parsePersonFrame(raw);
        if (parsed?.kind === 'call') {
          const { frame } = parsed;
          receive({ scope, frame, sampledAt: frame.schema === 'conch.private_call_snapshot.v1' ? socketOpenedAt : undefined });
        }
      },
      onStatus: (status) => {
        recovery?.abort();
        socketOpenedAt = status === 'open' ? deliverySequence?.() : undefined;
        if (status === 'denied' || status === 'unauthorized') receive({ scope, accessLost: true });
        if (status !== 'waiting') return;
        receive({ scope, disconnected: true });
        // While the socket retries, ask the server for current state. An open
        // stream replaces this recovery read with its own reconnect snapshot.
        const read = new AbortController();
        recovery = read;
        const sampledAt = deliverySequence?.();
        void withRequestDeadline(
          (signal) => readCurrent(scope, signal), undefined, read.signal,
        ).then((frame) => {
          if (read.signal.aborted || frame === undefined) return;
          if (frame === null) receive({ scope, accessLost: true });
          else receive({ scope, frame, sampledAt });
        }).catch(() => {
          // The socket will retry and supply its own snapshot.
        });
      },
    });
    signal.addEventListener('abort', () => {
      recovery?.abort();
      feed.stop();
    }, { once: true });
    if (!signal.aborted) feed.start();
  },
  current: readCurrent,
  invite: (_scope, conversation, request, signal) => send(call('invitePrivateCall', { conversation }), request, signal),
  action: (_scope, id, action, request, signal) => send(call(commands[action], { call: id }), request, signal),
  async history(_scope, conversation, signal) {
    const result = await dmTransport.read(call('listPrivateCalls', { conversation }), listPrivateCallsResponseV1, signal);
    if (result.ok) return result.value;
    if (result.failure === 'unauthorized' || result.code === 'own_sign_in_required') return null;
    throw new Error('Call history is unavailable');
  },
};
