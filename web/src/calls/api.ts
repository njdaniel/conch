import { dmRequest, dmTransport, type DmCall } from '../api';
import { errorV0, type ErrorV0 } from '../schema/error';
import {
  listPrivateCallsResponseV1, privateCallConflictV1, privateCallResponseV1, privateCallSessionV1,
  type InvitePrivateCallRequestV1, type ListPrivateCallsResponseV1, type PrivateCallActionRequestV1,
  type PrivateCallConflictV1, type PrivateCallResponseV1, type PrivateCallSessionV1,
} from '../schema/generated';
import { fromServer } from '../schema/validate';
import { personHub } from '../state/personHub';
import type { PrivateCallFrame } from '../state/personStream';
import type { Microphone } from '../voice/devices';
import type { LineState } from './line';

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

// What a joined browser call lets the page do with its microphone. Every
// switch acts on the one published track: it sends only while it is muted
// neither by the person nor by the page, and, in push to talk, while the key
// is held. The handle holds the microphone's state, so that every control
// drawn for the call (the DM's and the lobby's banner, issue #2869) shows the
// same one. Closing is the abort signal's job too.
export interface PrivateCallMediaHandle {
  // The person's mute. Unmuting also ends the page's own mute.
  setMuted(muted: boolean): void;
  // Push to talk, or the open microphone. A held key is let go.
  setPushToTalk(pushToTalk: boolean): void;
  // Whether the talk key is held; heard only in push to talk.
  setTalking(talking: boolean): void;
  // Captures a microphone again after one was lost (issue #3822): the one
  // chosen, or, where it is not there, the system default. Only the person's
  // own click calls it, and it keeps their mute, the mode and the page's mute.
  openMicrophone(chosen: Microphone | null): Promise<void>;
  close(): Promise<void>;
  // The microphone's state now: the same object until it changes.
  readonly microphone: () => CallMicrophone;
  // The call's line now: up, or whose connection was interrupted.
  readonly line: () => LineState;
  // What to know of the speakers, in words (issue #3824): the ones chosen
  // could not be used, or went away.
  readonly speakers: () => string | null;
  // Calls listener whenever one of these changes; returns the
  // function that stops listening.
  readonly subscribe: (listener: () => void) => () => void;
}

export interface CallMicrophone {
  // The person's mute.
  readonly muted: boolean;
  // The page's own mute: the microphone muted as a phone page was hidden
  // (issue #2869), until the person mutes or unmutes.
  readonly mutedOnHide: boolean;
  readonly pushToTalk: boolean;
  // Why the call has no microphone, in words, or null while it has one.
  // Nothing is sent without one, and nothing captures by itself.
  readonly problem: string | null;
  // What to know of the microphone in use: another than the one chosen.
  readonly note: string | null;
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
  // Nothing went out: report a plain failure, never no-reply, so the caller's
  // no-reply resend can't bind to whoever is signed in by then (#2314 review).
  if (reply.kind === 'unsent') return { kind: 'failed' };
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

// signal.aborted as it is now, which the callbacks above may have changed.
const abortedNow = (signal: AbortSignal): boolean => signal.aborted;

export const privateCallAPI: PrivateCallAPI = {
  subscribe(scope, receive, signal, hasUnsettledCall) {
    // The tab's one person-stream connection, shared with DMs (state/personHub.ts).
    if (signal.aborted) return;
    const leave = personHub.subscribe({
      scope: `${scope.origin}/${String(scope.account)}`,
      needsSnapshot: true,
      ...(hasUnsettledCall === undefined ? {} : { urgent: hasUnsettledCall }),
      receive: (event) => {
        const { connection } = event;
        if ('connecting' in event) receive({ scope, connection, connecting: true });
        else if ('frame' in event) {
          if (event.frame.kind === 'call') receive({ scope, connection, frame: event.frame.frame });
        } else if ('accessLost' in event) receive({ scope, connection, accessLost: true });
        else if ('disconnected' in event) receive({ scope, connection, disconnected: true });
      },
    });
    // An abort during the subscribe's own callbacks has already happened.
    if (abortedNow(signal)) leave();
    else signal.addEventListener('abort', leave, { once: true });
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
