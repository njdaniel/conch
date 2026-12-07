// Browser fixture for P2608. Draw the call and the player as shipped, with
// fixed incoming stats and track state in place of a LiveKit connection.
import { useSyncExternalStore } from 'react';
import { createRoot } from 'react-dom/client';
import { CallView, type Tile } from '../src/voice/CallView';
import { ShareView, type ShareViewClient } from '../src/voice/ShareView';
import { VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';

const params = new URLSearchParams(location.search);
const chat = params.get('layout') === 'chat';
const name = params.get('publisher') ?? 'alice';
const principal = 8;
const streamTracks: VoiceState['streamTracks'] = new Map([[principal, { video: true, audio: false }]]);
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
client.switchStream(principal);
const playerClient: ShareViewClient = {
  attachStream: () => undefined,
  watchStream: () => undefined,
  readShareStats: () => Promise.resolve({ width: 3840, height: 2160, fps: 59 }),
};

function WatchingLayout() {
  // Back to grid changes the client's focus while the incoming track stays.
  const live = useSyncExternalStore(client.subscribe, client.snapshot);
  const state: VoiceState = { ...live, phase: 'connected', channel: 'voice-room', streamTracks };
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
    for (const [other, publisher] of [[9, 'Carol'], [10, 'Bea']] as const) {
      tiles.push({
        principal: other, name: publisher, me: false, camera: false, kind: 'share',
        render: () => <section className="share-view stream-tile"><p className="share-title">{publisher} · LIVE</p><button type="button">Watch</button></section>,
      });
    }
  }
  return (
    <div className={`lobby phone ${chat ? 'view-chat' : 'view-voice'}`}>
      <div className="areas"><div className="centre">
        <div className="stage"><CallView client={client} state={state} tiles={tiles} hidden={0} open={!chat} /></div>
        <div className="conversation" />
      </div></div>
    </div>
  );
}

const root = document.getElementById('root');
if (root === null) throw new Error('Missing layout fixture root');
createRoot(root).render(<WatchingLayout />);
