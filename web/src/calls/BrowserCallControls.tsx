// The browser's microphone controls in a joined private call: Mute and the
// push-to-talk choice and key, the same ones channel voice has. Input: the
// joined call's handle. Output: the handle's switches, set from this
// person's choices. No camera and no screen share: v1 calls are voice only.
//
// On a touch phone the handle mutes the microphone itself when the page is
// hidden (sdk.ts connectPrivateCall, issue #2869); these controls show that
// mute and say why, and only the person's Unmute ends it.
import { useCallback, useEffect, useState, useSyncExternalStore } from 'react';
import { readVoiceMode, writeVoiceMode } from '../api';
import { hiddenMuteNote, onTouchPhone } from '../voice/phoneHide';
import { useTalkKeys } from '../voice/talkKeys';
import { readKey, readMicrophone } from '../voice/useVoice';
import type { PrivateCallMediaHandle } from './api';

// How a browser call starts: the saved microphone, and live unless the
// person's saved mode is push-to-talk (nothing is sent until the key is held).
export function browserCallStart(): { readonly microphone: string | null; readonly transmit: boolean } {
  return { microphone: readMicrophone()?.id ?? null, transmit: readVoiceMode() !== 'ptt' };
}

const noHiddenMute = () => () => undefined;

// What a touch phone's call says before any hide (issue #2869).
export const keepPageOpenNote = 'Keep this page open: your microphone mutes if your screen locks or you switch apps, and the call may drop.';

export function BrowserCallControls({ handle }: { readonly call: string; readonly handle?: PrivateCallMediaHandle }) {
  // The person's mute. The page's own (hiddenMute) is the handle's, read here.
  const [muted, setMuted] = useState(false);
  const [ptt, setPtt] = useState(() => readVoiceMode() === 'ptt');
  const [held, setHeld] = useState(false);
  const [talkKey] = useState(readKey);
  const [phone] = useState(onTouchPhone);
  const hiddenMute = handle?.hiddenMute;
  const mutedOnHide = useSyncExternalStore(hiddenMute?.subscribe ?? noHiddenMute, () => hiddenMute?.muted() ?? false);
  // A handle that comes later gets the person's mute. Only a mute is
  // applied here: an unmute is the click's alone, so that nothing rendered
  // undoes the page's own mute.
  useEffect(() => { if (muted) handle?.setMuted(true); }, [handle, muted]);
  useEffect(() => { handle?.setTransmitting(!ptt || held); }, [handle, ptt, held]);
  const press = useCallback(() => { setHeld(true); }, []);
  const release = useCallback(() => { setHeld(false); }, []);
  useTalkKeys({ keyboard: ptt, mouse: ptt, talkKey, press, release });
  // Losing focus or the page being hidden lets go of a held key, as it does
  // in channel voice.
  useEffect(() => {
    const hidden = () => { if (document.visibilityState === 'hidden') release(); };
    window.addEventListener('blur', release);
    document.addEventListener('visibilitychange', hidden);
    return () => {
      window.removeEventListener('blur', release);
      document.removeEventListener('visibilitychange', hidden);
    };
  }, [release]);
  if (handle === undefined) return null;
  const silent = muted || mutedOnHide;
  return <>
    <button type="button" aria-pressed={silent} onClick={() => { setMuted(!silent); handle.setMuted(!silent); }}>{silent ? 'Unmute' : 'Mute'}</button>
    <button type="button" onClick={() => { writeVoiceMode(ptt ? 'open' : 'ptt'); setHeld(false); setPtt(!ptt); }}>
      {ptt ? 'Use open mic' : 'Use push-to-talk'}
    </button>
    {mutedOnHide ? <p role="status" className="hint call-mic-note">{hiddenMuteNote}</p>
      : phone && hiddenMute !== undefined ? <p className="hint call-mic-note">{keepPageOpenNote}</p> : null}
  </>;
}
