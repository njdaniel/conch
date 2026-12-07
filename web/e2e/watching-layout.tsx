// Browser fixture for P2608. Draw the call and the player as shipped, with
// fixed incoming stats and track state in place of a LiveKit connection.
import { useSyncExternalStore } from 'react';
import { createRoot } from 'react-dom/client';
import { platform } from '../src/platform';
import { CallView, type Tile } from '../src/voice/CallView';
import { ShareView, type ShareViewClient } from '../src/voice/ShareView';
import { StreamPreview } from '../src/voice/StreamPreview';
import { VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';

const params = new URLSearchParams(location.search);
const chat = params.get('layout') === 'chat';
const name = params.get('publisher') ?? 'alice';
const principal = 8;
const quality = 'Source · 60 fps';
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
// Chat shows a stream that was already watched in Voice.
if (chat) client.switchStream(principal);
let reads = 0;
const playerClient: ShareViewClient = {
  attachStream: () => undefined,
  watchStream: () => undefined,
  readShareStats: () => {
    reads += 1;
    return Promise.resolve({
      width: 3840,
      height: 2160,
      fps: 59,
      bytes: reads * 125_000,
      timestamp: reads * 1000,
      packetsReceived: reads * 1000,
      packetsLost: reads * 10,
    });
  },
};

function WatchingLayout() {
  // Watch subscribes and focuses the stream. Back to grid clears that focus
  // while the incoming track stays.
  const live = useSyncExternalStore(client.subscribe, client.snapshot);
  const state: VoiceState = { ...live, phase: 'connected', channel: 'voice-room', streamTracks };
  const watched = state.watched.has(principal);
  const tiles: Tile[] = [{
    principal,
    name,
    me: false,
    camera: false,
    kind: 'share',
    watched,
    render: (onFocus, compact) => watched ? (
      <ShareView client={playerClient} state={state} principal={principal} name={name} audio quality={quality} onFocus={onFocus} compact={compact} watching />
    ) : (
      <StreamPreview client={client} principal={principal} name={name} quality={quality} preview={false} compact={compact} onWatch={() => { client.switchStream(principal); }} />
    ),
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
// The desktop-layout case uses the browser build with native voice's defining
// capability: its diagnostics cannot replace the header's received stats.
if (params.get('client') === 'desktop') Object.defineProperty(platform.services, 'browserVoice', { value: false });
createRoot(root).render(<WatchingLayout />);
