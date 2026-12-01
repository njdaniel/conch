// Call state and signaling live in the shared controller. Main owns the
// helper and checks its own feed before a reserved gesture starts audio.
import { useSyncExternalStore } from 'react';
import type { PrivateCallOptions } from '../../calls/PrivateCallControls';
import type { NativePrivateCallMedia } from '../../calls/api';
import { privateCallBridge } from './access';
import { nativeVoice } from './voice';

const media: NativePrivateCallMedia = {
  async arm(target, permit, signal) {
    const ipc = privateCallBridge();
    if (ipc === undefined) throw new Error('Call audio is unavailable');
    signal.throwIfAborted();
    // Main allows stop without a gesture or rate limit because it only
    // releases this document's permit and stops the media it started.
    signal.addEventListener('abort', () => { void ipc({ action: 'stop', permit }).catch(() => undefined); }, { once: true });
    const armed = await ipc('call' in target
      ? { action: target.answer ? 'arm-answer' : 'arm-join', permit, call: target.call, leaveChannel: target.leaveChannel }
      : { action: 'arm-invite', permit, conversation: target.conversation });
    if (!armed.ok) throw new Error('Call audio could not be prepared');
    return async (call) => {
      signal.throwIfAborted();
      if (!(await ipc({ action: 'start', permit, call })).ok) throw new Error('Call audio could not start');
    };
  },
};

function MediaControls({ call }: { readonly call: string }) {
  const voice = useSyncExternalStore(nativeVoice.subscribe, nativeVoice.snapshot);
  const helper = voice.call === call && voice.status === 'running' ? voice.helper : undefined;
  if (helper?.phase !== 'connected') return null;

  return <>
    <button type="button" onClick={() => void nativeVoice.setMute(!helper.muted)}>{helper.muted ? 'Unmute' : 'Mute'}</button>
    <button type="button" onClick={() => void nativeVoice.setDeafen(!helper.deafened)}>{helper.deafened ? 'Undeafen' : 'Deafen'}</button>
    <button type="button" onClick={() => void nativeVoice.setTalkMode(helper.talkMode === 'open' ? 'push_to_talk' : 'open')}>
      {helper.talkMode === 'open' ? 'Use push-to-talk' : 'Use open mic'}
    </button>
  </>;
}

export const privateCallMedia = { media, MediaControls } satisfies Pick<PrivateCallOptions, 'media' | 'MediaControls'>;
