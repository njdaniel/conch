// The browser's microphone controls in a joined private call: Mute and the
// push-to-talk choice and key, the same ones channel voice has. Input: the
// joined call's handle. Output: the handle's switches, set from this
// person's choices. No camera and no screen share: v1 calls are voice only.
//
// The handle holds the microphone's state (the person's mute, the mode, and
// on a touch phone the page's own mute when it is hidden: sdk.ts
// connectPrivateCall, issue #2869); these controls show it and say why, and
// only the person's Unmute ends the page's mute.
import { useCallback, useEffect, useRef, useState, useSyncExternalStore } from 'react';
import { readVoiceMode, writeVoiceMode } from '../api';
import type { PrivateCallStart } from '../voice/sdk';
import { hiddenMuteNote, onTouchPhone } from '../voice/phoneHide';
import { useTalkKeys } from '../voice/talkKeys';
import { readKey, readMicrophone, readOutput, watchOutput } from '../voice/useVoice';
import type { CallMicrophone, PrivateCallMediaHandle } from './api';
import type { LineState } from './line';

// How a browser call starts: the saved microphone, and live unless the
// person's saved mode is push-to-talk (nothing is sent until the key is held).
// The speakers are the ones chosen for voice, also when that changes later.
export function browserCallStart(): PrivateCallStart {
  return { speakers: { chosen: readOutput, watch: watchOutput }, microphone: readMicrophone(), transmit: readVoiceMode() !== 'ptt' };
}

// What the controls show before a handle: nothing is drawn then.
const noMicrophone: CallMicrophone = { muted: false, mutedOnHide: false, pushToTalk: false, problem: null, note: null };
const noSubscribe = () => () => undefined;
const readNoMicrophone = () => noMicrophone;
const readNoSpeakers = () => null;
const readNoLine = (): LineState => 'up';

// What a touch phone's call says before any hide (issue #2869).
export const keepPageOpenNote = 'Keep this page open: your microphone mutes if your screen locks or you switch apps, and the call may drop.';

export function BrowserCallControls({ handle }: { readonly call: string; readonly handle?: PrivateCallMediaHandle }) {
  // The microphone's state is the handle's, never this component's: the
  // call's controls can be drawn twice at once (a phone's lobby keeps the
  // DM's beside the banner's), or drawn again later, and must agree.
  const mic = useSyncExternalStore(handle?.subscribe ?? noSubscribe, handle?.microphone ?? readNoMicrophone);
  const speakers = useSyncExternalStore(handle?.subscribe ?? noSubscribe, handle?.speakers ?? readNoSpeakers);
  const [talkKey] = useState(readKey);
  const [phone] = useState(onTouchPhone);
  const press = useCallback(() => { handle?.setTalking(true); }, [handle]);
  const release = useCallback(() => { handle?.setTalking(false); }, [handle]);
  useTalkKeys({ keyboard: mic.pushToTalk, mouse: mic.pushToTalk, talkKey, press, release });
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
  const mute = useRef<HTMLButtonElement>(null);
  if (handle === undefined) return null;
  const silent = mic.muted || mic.mutedOnHide;
  // The button goes once it has worked: the focus it had goes to Mute, unless
  // the person moved it meanwhile, and is not lost to the page.
  const openMicrophone = async (button: HTMLButtonElement) => {
    const focused = document.activeElement === button;
    await handle.openMicrophone(readMicrophone());
    const now = document.activeElement;
    if (focused && handle.microphone().problem === null && (now === button || now === null || now === document.body)) mute.current?.focus();
  };
  return <>
    <button ref={mute} type="button" aria-pressed={silent} onClick={() => { handle.setMuted(!silent); }}>{silent ? 'Unmute' : 'Mute'}</button>
    <button type="button" onClick={() => { writeVoiceMode(mic.pushToTalk ? 'open' : 'ptt'); handle.setPushToTalk(!mic.pushToTalk); }}>
      {mic.pushToTalk ? 'Use open mic' : 'Use push-to-talk'}
    </button>
    {mic.mutedOnHide ? <p role="status" className="hint call-mic-note">{hiddenMuteNote}</p>
      : phone ? <p className="hint call-mic-note">{keepPageOpenNote}</p> : null}
    {speakers === null ? null : <p className="hint call-mic-note">{speakers}</p>}
    {mic.problem === null ? mic.note === null ? null : <p className="hint call-mic-note">{mic.note}</p> : <>
      <p className="call-mic-note">{mic.problem}</p>
      <button type="button" onClick={(event) => { void openMicrophone(event.currentTarget); }}>Use a microphone</button>
    </>}
  </>;
}

// What a call says while its line is interrupted, by whose it is.
const lineNotes: Record<LineState, string> = {
  up: '',
  own: 'Your connection was interrupted. Reconnecting…',
  peer: "The other person's connection was interrupted. Waiting for them to come back…",
};

// useLineNote is those words. A call whose audio ended with the line, and
// which may be over, keeps this page's (checking).
function useLineNote(checking: boolean, handle: PrivateCallMediaHandle | undefined): string {
  const line = useSyncExternalStore(handle?.subscribe ?? noSubscribe, handle?.line ?? readNoLine);
  return lineNotes[checking ? 'own' : line];
}

// CallLineNote is a call's line in sight. Its words are spoken by CallSpeech.
// reconnecting is the person stream, which carries no sound: it is told only
// where the line has no words of its own.
export function CallLineNote({ checking, reconnecting, handle }: {
  readonly checking: boolean;
  readonly reconnecting: boolean;
  readonly handle?: PrivateCallMediaHandle;
}) {
  const note = useLineNote(checking, handle);
  const stream = reconnecting && note === '';
  return <>
    {note === '' ? null : <p>{note}</p>}
    <p className={stream ? undefined : 'vh'} role="status">{stream ? 'Reconnecting…' : ''}</p>
  </>;
}

// What the app says of calls to a screen reader: text, or, with none, what a
// joined call has to say. A call's controls can be drawn twice at once, so
// their own words are plain text and are spoken from here, which the app draws
// once (PrivateCallBanner) and keeps mounted.
export function CallSpeech({ text, checking, handle }: {
  readonly text: string;
  readonly checking: boolean;
  readonly handle?: PrivateCallMediaHandle;
}) {
  const mic = useSyncExternalStore(handle?.subscribe ?? noSubscribe, handle?.microphone ?? readNoMicrophone);
  const speakers = useSyncExternalStore(handle?.subscribe ?? noSubscribe, handle?.speakers ?? readNoSpeakers);
  const line = useLineNote(checking, handle);
  return <p className="vh" role="status">{[text, line, mic.problem, speakers, mic.note].find((said) => said !== '' && said !== null) ?? ''}</p>;
}
