import { dmRequest, dmTransport, openPersonSocket, type DmCall } from '../api';
import { errorV0, type ErrorV0 } from '../schema/error';
import {
  listPrivateCallsResponseV1, privateCallConflictV1, privateCallResponseV1, privateCallSessionV1,
  type InvitePrivateCallRequestV1, type ListPrivateCallsResponseV1, type PrivateCallActionRequestV1,
  type PrivateCallConflictV1, type PrivateCallResponseV1, type PrivateCallSessionV1,
} from '../schema/generated';
import { fromServer } from '../schema/validate';
import { Feed, maxDelay } from '../state/feed';
import { parsePersonFrame, type PrivateCallFrame } from '../state/personStream';

export interface CallScope {
  readonly origin: string;
  readonly account: number;
}

export type CallAction = 'accept' | 'decline' | 'cancel' | 'hangup';

export type CallEvent = { readonly scope: CallScope; readonly connection: number } & (
  | { readonly connecting: true }
  | { readonly frame: PrivateCallFrame }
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
  // Each connection delivers validated frames in stream order, beginning
  // with its snapshot. Access loss on the stream ends the binding.
  subscribe(scope: CallScope, receive: (event: CallEvent) => void, signal: AbortSignal, hasUnsettledCall?: () => boolean): void;
  invite(scope: CallScope, conversation: number, request: InvitePrivateCallRequestV1, signal: AbortSignal): Promise<CallReply>;
  action(scope: CallScope, call: string, action: CallAction, request: PrivateCallActionRequestV1, signal: AbortSignal): Promise<CallReply>;
  history(scope: CallScope, conversation: number, signal: AbortSignal): Promise<ListPrivateCallsResponseV1 | null>;
  session?(scope: CallScope, call: string, signal: AbortSignal): Promise<PrivateCallSessionV1>;
}

// What a joined browser call lets the page do with its microphone. Both
// switches act on the one published track: it sends only while it is neither
// muted nor held back by push-to-talk. Closing is the abort signal's job too.
export interface PrivateCallMediaHandle {
  setMuted(muted: boolean): void;
  setTransmitting(transmitting: boolean): void;
  close(): Promise<void>;
}

export interface PrivateCallMedia {
  // Called only after an explicit Join and a final check of the grant against
  // the current attempt. The adapter observes the signal before starting
  // capture. On abort it stops local capture and playback immediately and
  // tears down the connection, including during startup. On room disconnect
  // it stops media and tells the controller to release the local reservation.
  connect(scope: CallScope, grant: PrivateCallSessionV1, signal: AbortSignal, onDisconnected: () => void): Promise<PrivateCallMediaHandle | undefined>;
}

export type NativeCallTarget =
  | { readonly conversation: number }
  | { readonly call: string; readonly answer: boolean; readonly leaveChannel: boolean };

export interface NativePrivateCallMedia {
  // Reserve the click before the asynchronous call action. Main checks its
  // own person feed when the controller later supplies the selected call ID.
  // Aborting releases the reservation and stops any audio it started.
  arm(target: NativeCallTarget, permit: string, signal: AbortSignal): Promise<(call: string) => Promise<void>>;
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

export const privateCallAPI: PrivateCallAPI = {
  subscribe(scope, receive, signal, hasUnsettledCall) {
    let connection = 0;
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
      // An unsettled call needs a fresh snapshot quickly, even across repeated
      // failures, so the client can recover within the join deadline.
      reconnectDelayLimit: () => hasUnsettledCall?.() === true ? 3_000 : maxDelay,
      onFrame: (raw) => {
        const parsed = parsePersonFrame(raw);
        if (parsed?.kind === 'call') receive({ scope, connection, frame: parsed.frame });
      },
      onStatus: (status) => {
        // Feed scopes all callbacks to the current socket attempt and
        // reconnects after the heartbeat watchdog detects silence.
        if (status === 'connecting') receive({ scope, connection: ++connection, connecting: true });
        if (status === 'denied' || status === 'unauthorized') receive({ scope, connection, accessLost: true });
        if (status === 'waiting') receive({ scope, connection, disconnected: true });
      },
    });
    signal.addEventListener('abort', () => { feed.stop(); }, { once: true });
    if (!signal.aborted) feed.start();
  },
  invite: (_scope, conversation, request, signal) => send(call('invitePrivateCall', { conversation }), request, signal),
  action: (_scope, id, action, request, signal) => send(call(commands[action], { call: id }), request, signal),
  async history(_scope, conversation, signal) {
    const result = await dmTransport.read(call('listPrivateCalls', { conversation }), listPrivateCallsResponseV1, signal);
    if (result.ok) return result.value;
    if (result.failure === 'unauthorized' || result.code === 'own_sign_in_required') return null;
    throw new Error('Call history is unavailable');
  },
  async session(_scope, id, signal) {
    const reply = await dmTransport.write(call('privateCallSession', { call: id }), undefined, signal);
    if (reply.kind !== 'reply' || !reply.res.ok) throw new Error('Call audio is unavailable');
    const grant: unknown = await reply.res.json();
    if (fromServer(privateCallSessionV1)(grant).length !== 0) throw new Error('Invalid call session');
    return grant as PrivateCallSessionV1;
  },
};
