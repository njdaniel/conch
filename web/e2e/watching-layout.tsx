// Browser fixture for P2608. Draw the call and the player as shipped, with
// fixed incoming stats and track state in place of a LiveKit connection.
import { createRoot } from 'react-dom/client';
import { CallView, type Tile } from '../src/voice/CallView';
import { ShareView, type ShareViewClient } from '../src/voice/ShareView';
import { initialVoice, VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';

const params = new URLSearchParams(location.search);
const chat = params.get('layout') === 'chat';
const name = params.get('publisher') ?? 'alice';
const principal = 8;
const state: VoiceState = {
  ...initialVoice,
  phase: 'connected',
  channel: 'voice-room',
  watched: new Set([principal]),
  focusedShare: principal,
  streamTracks: new Map([[principal, { video: true, audio: false }]]),
};
const noRoom = (): never => { throw new Error('The layout fixture has no LiveKit room'); };
const client = new VoiceClient({
  clock: new FakeClock(),
  random: () => 0.5,
  createSession: noRoom,
  report: noRoom,
  newRoom: noRoom,
  claimShare: noRoom,
  stopShare: noRoom,
});
const playerClient: ShareViewClient = {
  attachStream: () => undefined,
  watchStream: () => undefined,
  readShareStats: () => Promise.resolve({ width: 3840, height: 2160, fps: 59 }),
};
const tiles: Tile[] = [{
  principal,
  name,
  me: false,
  camera: false,
  kind: 'share',
  watched: true,
  render: (onFocus, compact) => <ShareView client={playerClient} state={state} principal={principal} name={name} audio quality="Source · 60 fps" onFocus={onFocus} compact={compact} watching />,
}];
if (params.get('layout') === 'multiple') {
  tiles.push({
    principal: 9, name: 'Carol', me: false, camera: false, kind: 'share',
    render: () => <section className="share-view stream-tile"><p className="share-title">Carol · LIVE</p><button type="button">Watch</button></section>,
  });
}

const root = document.getElementById('root');
if (root === null) throw new Error('Missing layout fixture root');
createRoot(root).render(
  <div className={`lobby phone ${chat ? 'view-chat' : 'view-voice'}`}>
    <div className="areas"><div className="centre">
      <div className="stage"><CallView client={client} state={state} tiles={tiles} hidden={0} open={!chat} /></div>
      <div className="conversation" />
    </div></div>
  </div>,
);
