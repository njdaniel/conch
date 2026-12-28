import { useState, useSyncExternalStore } from 'react';
import type { NativeVoiceView } from './platform/desktop/bridge';
import type { NativeVoice } from './platform/types';
import './voice-keep-alive.css';

export type VoiceForRecovery = Pick<NativeVoice, 'snapshot' | 'subscribe' | 'leave'>;

const noVoice = () => null;
const subscribeToNothing = () => () => undefined;
function activeVoiceLine(status: NativeVoiceView['status'] | undefined): string | undefined {
  switch (status) {
    case 'starting': return 'Voice is starting.';
    case 'running': return 'You’re still in voice.';
    case 'stopping': return 'Leaving voice…';
    default: return undefined;
  }
}

export function VoiceKeepAliveBar({ voice, onLeft }: { readonly voice?: VoiceForRecovery; readonly onLeft?: () => void }) {
  const view = useSyncExternalStore(voice?.subscribe ?? subscribeToNothing, voice?.snapshot ?? noVoice);
  const [leaveState, setLeaveState] = useState<'idle' | 'leaving' | 'failed'>('idle');

  const line = activeVoiceLine(view?.status);
  if (voice === undefined || line === undefined) return null;
  const leave = async () => {
    if (leaveState === 'leaving') return;
    setLeaveState('leaving');
    const result = await voice.leave().catch(() => null);
    const left = result?.ok === true && activeVoiceLine(result.view.status) === undefined;
    setLeaveState(left ? 'idle' : 'failed');
    if (left) onLeft?.();
  };

  return (
    <div className="voice-keep-alive">
      <p role="status">{line}</p>
      <button type="button" aria-disabled={leaveState === 'leaving'} onClick={() => { void leave(); }}>
        {leaveState === 'leaving' ? 'Leaving voice…' : 'Leave voice'}
      </button>
      {leaveState === 'failed' ? <p className="notice" role="alert">Could not leave voice. Try again or quit Conch.</p> : null}
    </div>
  );
}
