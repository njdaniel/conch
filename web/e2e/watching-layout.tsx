// Browser fixture for P2608, P2683, P2695 and P2864. Draw the real call and player with the
// shipped stylesheet, fixed incoming stats and track state instead of LiveKit.
// With self=1 the call holds the sharer's own tile alone (P2864), its preview
// a canvas's stream in place of a screen capture; layout=desktop-self draws
// that tile in the desktop strip's streams row.
import { useContext, useEffect, useSyncExternalStore } from 'react';
import { createPortal } from 'react-dom';
import { createRoot } from 'react-dom/client';
import { Lobby } from '../src/Lobby';
import { VoicePhase, VoiceStrip } from '../src/phone';
import { StageHost } from '../src/stage';
import { initialChannels } from '../src/state/channels';
import { CallView, type Tile } from '../src/voice/CallView';
import { SelfShareView, ShareView, type SelfShareClient, type ShareViewClient } from '../src/voice/ShareView';
import { StreamPreview } from '../src/voice/StreamPreview';
import { VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';

const params = new URLSearchParams(location.search);
const chat = params.get('layout') === 'chat';
const desktopPreview = params.get('layout') === 'desktop-preview';
const desktopVoice = params.get('layout') === 'desktop-voice';
const voiceShell = params.get('layout') === 'voice-shell';
const company = params.get('company') === '1';
const cameras = params.get('cameras') === '1';
const name = params.get('publisher') ?? 'alice';
const voiceChannel = params.get('voiceChannel') ?? 'voice-room';
const viewed = params.has('voiceChannel') ? 'general' : null;
const principal = 8;
const quality = 'Source · 60 fps';
// With sound=1 the stream has sound, so a page that refuses autoplay shows
// Tap to play sound (P2695).
const streamTracks: VoiceState['streamTracks'] = new Map([[principal, { video: true, audio: params.get('sound') === '1' }]]);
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
// The camera case opens Voice with both the stream and camera viewing held.
if (chat || cameras) client.switchStream(principal);
if (cameras) client.viewVideo(true);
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

const selfShare = params.get('self') === '1';
// A stand-in capture: a canvas drawn once a second, so the preview has frames.
let canvasStream: MediaStream | null = null;
const captured = (): MediaStream => {
  if (canvasStream !== null) return canvasStream;
  const canvas = document.createElement('canvas');
  canvas.width = 1280;
  canvas.height = 720;
  const draw = () => {
    const g = canvas.getContext('2d');
    if (g === null) return;
    g.fillStyle = '#2a6';
    g.fillRect(0, 0, canvas.width, canvas.height);
    g.fillStyle = '#fff';
    g.fillRect(80, 80, 480, 270);
  };
  draw();
  window.setInterval(draw, 1000);
  canvasStream = canvas.captureStream(1);
  return canvasStream;
};
const selfClient: SelfShareClient = {
  attachShareSelf: (el) => { if (el !== null) el.srcObject = captured(); },
  stopShare: () => undefined,
  shareSurface: () => 'monitor',
};

function WatchingCall({ open }: { readonly open: boolean }) {
  const live = useSyncExternalStore(client.subscribe, client.snapshot);
  const state: VoiceState = { ...live, phase: 'connected', channel: voiceChannel, streamTracks };
  const watched = state.watched.has(principal);
  const tiles: Tile[] = selfShare ? [{
    principal: 7,
    name: 'You',
    me: true,
    camera: false,
    kind: 'share',
    render: (_onFocus, compact) => <SelfShareView client={selfClient} quality={quality} compact={compact} />,
  }] : [{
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
  if (open && state.viewing) tiles.push({ principal: 7, name: 'You', me: true, camera: false });
  const people = Number(params.get('people') ?? '0');
  for (let i = 0; i < people; i += 1) tiles.push({ principal: 20 + i, name: `Person ${String(i + 1)}`, me: false, camera: false });
  return <CallView client={client} state={state} tiles={tiles} hidden={0} open={open} viewed={viewed} onOpen={viewed === null ? undefined : noop} />;
}

function WatchingDock() {
  const reportPhase = useContext(VoicePhase);
  const stage = useContext(StageHost);
  const strip = useContext(VoiceStrip);
  useEffect(() => { reportPhase('connected'); }, [reportPhase]);
  return (
    <section className="voice" aria-label="Voice">
      <p>In voice in #{voiceChannel}</p>
      <button type="button">Leave voice</button>
      {stage === null || strip !== null ? null : createPortal(<WatchingCall open />, stage)}
    </section>
  );
}

const noop = () => undefined;

function WatchingLayout() {
  // The desktop strip's own tile (P2864): its streams row, no Stop of its own.
  if (params.get('layout') === 'desktop-self') return (
    <section className="voice" aria-label="Voice">
      <div className="voice-streams"><SelfShareView client={selfClient} quality={quality} stop={false} /></div>
    </section>
  );
  const channels = viewed === null ? initialChannels : {
    channels: [viewed, voiceChannel].map((name, index) => ({ id: index + 1, name, created_at: '2026-01-01T00:00:00Z' })),
    loaded: true,
    selected: viewed,
  };
  // The short phone cases need the real bars and the stage's portal, plus a
  // dock below the stage to exercise the sticky navigation.
  if (voiceShell) return (
    <Lobby origin={location.origin} name="Alice" channels={channels} unread={new Map()} connection="connected"
      conversation={null} panel={null} invites={null} voice={<WatchingDock />}
      onOpen={noop} onRetry={noop} onSignOut={noop} onSignOutEverywhere={noop} signOutProblem={null} />
  );

  const stage = <div className="stage"><WatchingCall open={!chat} /></div>;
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
