// Browser fixture for P2608, P2683 and P2695. Draw the real call and player with the
// shipped stylesheet, fixed incoming stats and track state instead of LiveKit.
import { useSyncExternalStore } from 'react';
import { createRoot } from 'react-dom/client';
import { CallView, type Tile } from '../src/voice/CallView';
import { ShareView, type ShareViewClient } from '../src/voice/ShareView';
import { StreamPreview } from '../src/voice/StreamPreview';
import { VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';

const params = new URLSearchParams(location.search);
const chat = params.get('layout') === 'chat';
const desktopPreview = params.get('layout') === 'desktop-preview';
const desktopVoice = params.get('layout') === 'desktop-voice';
const company = params.get('company') === '1';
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
// The constrained player test measures the picture before the first poll returns.
const samplesReady = desktopVoice ? new Promise<void>((resolve) => {
  window.addEventListener('layout-stats-ready', () => { resolve(); }, { once: true });
}) : Promise.resolve();
let reads = 0;
const playerClient: ShareViewClient = {
  attachStream: () => undefined,
  watchStream: () => undefined,
  readShareStats: async () => {
    await samplesReady;
    reads += 1;
    return {
      width: 3840,
      height: 2160,
      fps: 59,
      bytes: reads * 125_000,
      timestamp: reads * 1000,
      packetsReceived: reads * 1000,
      packetsLost: reads * 10,
    };
  },
};

function WatchingLayout() {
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
      <StreamPreview client={client} principal={principal} name={name} quality={quality} preview={desktopPreview} compact={compact} onWatch={() => { client.switchStream(principal); }} />
    ),
  }];
  if (company) {
    for (const [other, publisher] of [[9, 'Bea'], [10, 'Carol']] as const) tiles.push({
      principal: other,
      name: publisher,
      me: false,
      camera: false,
      kind: 'share',
      render: (_onFocus, compact) => <StreamPreview client={client} principal={other} name={publisher} quality={quality} preview={false} compact={compact} onWatch={() => { client.switchStream(other); }} />,
    });
  }
  const people = Number(params.get('people') ?? '0');
  for (let i = 0; i < people; i += 1) tiles.push({ principal: 20 + i, name: `Person ${String(i + 1)}`, me: false, camera: false });
  const stage = <div className="stage"><CallView client={client} state={state} tiles={tiles} hidden={0} open={!chat} /></div>;
  if (desktopPreview || desktopVoice) return (
    <div className={`lobby ${desktopPreview ? 'desktop-preview-fixture' : 'desktop-voice-fixture'}`}>
      <header className="topbar">Conch</header>
      <div className="areas">
        <div className="channels" />
        <main className="centre">
          {stage}
          <section className="conversation" aria-label="Conversation">
            <div className="conversation-body">
              <header className="conv-head"><h2>voice-room</h2></header>
              <div className="log-wrap">
                <div className="log" role="log" aria-label="Messages">
                  <p>The first channel message.</p>
                </div>
              </div>
              <div className="composer"><textarea aria-label="Message #voice-room" /></div>
            </div>
          </section>
        </main>
        <div className="panel" />
      </div>
    </div>
  );
  return (
    <div className={`lobby phone ${chat ? 'view-chat' : 'view-voice'}`}>
      <div className="areas"><div className="centre">
        {stage}
        <div className="conversation" />
      </div></div>
    </div>
  );
}

const root = document.getElementById('root');
if (root === null) throw new Error('Missing layout fixture root');
createRoot(root).render(<WatchingLayout />);
