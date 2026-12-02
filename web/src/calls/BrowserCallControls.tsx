// The browser's microphone controls in a joined private call: Mute and the
// push-to-talk choice and key, the same ones channel voice has. Input: the
// joined call's handle. Output: the handle's switches, set from this
// person's choices. No camera and no screen share: v1 calls are voice only.
import { useCallback, useEffect, useState } from 'react';
import { readVoiceMode, writeVoiceMode } from '../api';
import { useTalkKeys } from '../voice/talkKeys';
import { readKey, readMicrophone } from '../voice/useVoice';
import type { PrivateCallMediaHandle } from './api';

// How a browser call starts: the saved microphone, and live unless the
// person's saved mode is push-to-talk (nothing is sent until the key is held).
export function browserCallStart(): { readonly microphone: string | null; readonly transmit: boolean } {
  return { microphone: readMicrophone()?.id ?? null, transmit: readVoiceMode() !== 'ptt' };
}

export function BrowserCallControls({ handle }: { readonly call: string; readonly handle?: PrivateCallMediaHandle }) {
  const [muted, setMuted] = useState(false);
  const [ptt, setPtt] = useState(() => readVoiceMode() === 'ptt');
  const [held, setHeld] = useState(false);
  const [talkKey] = useState(readKey);
  useEffect(() => { handle?.setMuted(muted); }, [handle, muted]);
  useEffect(() => { handle?.setTransmitting(!ptt || held); }, [handle, ptt, held]);
  const press = useCallback(() => { setHeld(true); }, []);
  const release = useCallback(() => { setHeld(false); }, []);
  useTalkKeys({ keyboard: ptt, mouse: ptt, talkKey, press, release });
  // Losing focus lets go of a held key, as it does in channel voice.
  useEffect(() => {
    window.addEventListener('blur', release);
    return () => { window.removeEventListener('blur', release); };
  }, [release]);
  if (handle === undefined) return null;
  return <>
    <button type="button" aria-pressed={muted} onClick={() => { setMuted(!muted); }}>{muted ? 'Unmute' : 'Mute'}</button>
    <button type="button" onClick={() => { writeVoiceMode(ptt ? 'open' : 'ptt'); setHeld(false); setPtt(!ptt); }}>
      {ptt ? 'Use open mic' : 'Use push-to-talk'}
    </button>
  </>;
}
