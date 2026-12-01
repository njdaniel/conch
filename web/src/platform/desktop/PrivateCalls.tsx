// The signed-in desktop's call controls. All call actions go to main. The
// person feed carries lifecycle documents; media state comes from native voice.
import { useEffect, useState, useSyncExternalStore, type ComponentProps } from 'react';
import type { PrivateCallV1 } from '../../schema/generated';
import { firstDelay, maxDelay, type FeedSocket } from '../../state/feed';
import { parsePersonFrame } from '../../state/personStream';
import { privateCallBridge } from './access';
import type { PrivateCallIntent } from './bridge';
import { nativeVoice } from './voice';
import type { Platform } from '../types';

function mediaPending(call: PrivateCallV1): boolean {
  return call.state === 'accepted' || call.state === 'active';
}

function keepNewer(old: PrivateCallV1 | null, next: PrivateCallV1): PrivateCallV1 {
  return old?.id === next.id && old.revision > next.revision ? old : next;
}

export function DesktopPrivateCalls({ openPerson, selected, conversations }: ComponentProps<NonNullable<Platform['PrivateCalls']>>) {
  const [ready, setReady] = useState(false);
  const [call, setCall] = useState<PrivateCallV1 | null>(null);
  const [dismissedRing, setDismissedRing] = useState<string | null>(null);
  const [pending, setPending] = useState(false);
  const [problem, setProblem] = useState(false);
  const voice = useSyncExternalStore(nativeVoice.subscribe, nativeVoice.snapshot);
  const action = privateCallBridge();

  useEffect(() => {
    if (action === undefined) return;
    let current = true;
    let socket: FeedSocket | undefined;
    let retry: ReturnType<typeof setTimeout> | undefined;
    let delay = firstDelay;

    function reconnect() {
      if (!current) return;
      retry = setTimeout(open, delay);
      delay = Math.min(delay * 2, maxDelay);
    }

    function open() {
      void openPerson({
        onOpen: () => undefined,
        onFrame: (raw) => {
          if (!current) return;
          const person = parsePersonFrame(raw);
          if (person?.kind !== 'call') return;
          const { frame } = person;
          switch (frame.schema) {
            case 'conch.private_call_snapshot.v1':
              delay = firstDelay;
              setReady(true);
              setDismissedRing(null);
              setCall(frame.call ?? null);
              break;
            case 'conch.private_call_ringing.v1':
              setProblem(false);
              setCall((old) => keepNewer(old, frame.call));
              break;
            case 'conch.private_call_state.v1':
              setCall((old) => keepNewer(old, frame.call));
              break;
            case 'conch.private_call_stop_ringing.v1':
              setDismissedRing(frame.call_id);
              break;
          }
        },
        onClose: (code, reason) => {
          if (!current) return;
          setReady(false);
          if (code === 1008 && reason !== 'subscriber too slow') setCall(null);
          else reconnect();
        },
      }).then((result) => {
        if (result.ok) {
          if (current) socket = result.value;
          else result.value.close();
        } else if (result.failure !== 'unauthorized') reconnect();
      });
    }

    open();
    return () => {
      current = false;
      clearTimeout(retry);
      socket?.close();
    };
  }, [action, openPerson]);

  async function act(intent: PrivateCallIntent) {
    if (pending || action === undefined) return;
    setPending(true);
    setProblem(false);
    try {
      const result = await action(intent);
      if (result.ok) {
        setCall((old) => old === call || old?.id === result.call.id ? keepNewer(old, result.call) : old);
      }
      else if (result.problem === 'unavailable') setProblem(true);
    } catch {
      setProblem(true);
    } finally {
      setPending(false);
    }
  }

  const peer = conversations.find((row) => row.id === call?.conversation_id)?.peer_name;
  const helper = call !== null && voice.call === call.id && voice.status === 'running' ? voice.helper : undefined;
  const incoming = call?.role === 'callee' && call.state === 'ringing' && dismissedRing !== call.id;
  const live = call !== null && (call.state === 'ringing' || mediaPending(call));
  const failed = call !== null && voice.call === call.id && (voice.status === 'failed' || voice.status === 'lost' || voice.status === 'ended');
  if (!ready && !live && !problem) return null;

  let status = '';
  if (call !== null) {
    if (incoming) status = peer === undefined ? 'Incoming private call' : `Incoming call from ${peer}`;
    else if (call.state === 'ringing') status = call.role === 'caller' ? 'Ringing…' : '';
    else if (call.state === 'unavailable') status = 'Call unavailable';
    else if (failed) status = 'Call audio disconnected';
    else if (helper?.phase === 'connected') status = peer === undefined ? 'Private call connected' : `In a call with ${peer}`;
    else if (mediaPending(call)) status = call.selected_here ? 'Connecting call audio…' : 'Call active on another device';
    else status = 'Call ended';
  }

  if (status === '' && !problem && !(ready && selected !== null && !live)) return null;

  return (
    <div className="banner destination" aria-label="Private calls">
      {problem ? <p role="status">Call unavailable</p> : status === '' ? null : <p role="status">{status}</p>}
      {ready && !live && selected !== null ? (
        <button type="button" disabled={pending} onClick={() => void act({ action: 'invite', conversation: selected })}>Call</button>
      ) : null}
      {incoming && ready ? (
        <>
          <button type="button" disabled={pending} onClick={() => void act({ action: 'answer', call: call.id })}>Answer</button>
          <button type="button" disabled={pending} onClick={() => void act({ action: 'decline', call: call.id })}>Decline</button>
        </>
      ) : null}
      {live && call.selected_here ? (
        <button type="button" disabled={pending} onClick={() => void act({ action: 'end', call: call.id })}>
          {call.state === 'ringing' ? 'Cancel call' : 'Hang up'}
        </button>
      ) : null}
      {helper !== undefined ? (
        <>
          <button type="button" onClick={() => void nativeVoice.setMute(!helper.muted)}>
            {helper.muted ? 'Unmute' : 'Mute'}
          </button>
          <button type="button" onClick={() => void nativeVoice.setDeafen(!helper.deafened)}>
            {helper.deafened ? 'Undeafen' : 'Deafen'}
          </button>
          <button type="button" onClick={() => void nativeVoice.setTalkMode(helper.talkMode === 'open' ? 'push_to_talk' : 'open')}>
            {helper.talkMode === 'open' ? 'Use push-to-talk' : 'Use open mic'}
          </button>
        </>
      ) : null}
    </div>
  );
}
