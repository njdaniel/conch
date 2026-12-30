// Browser fixture for #2846: the real browser voice panel in the real Lobby,
// with the shipped stylesheet and whatever voice state the test gives it, in
// place of LiveKit. window.showVoice draws a state before it returns, so a
// test can measure every state of the bar one after another.
import { flushSync } from 'react-dom';
import { createRoot } from 'react-dom/client';
import { Lobby } from '../src/Lobby';
import type { VoicePresenceV2 } from '../src/schema/voice';
import { initialChannels } from '../src/state/channels';
import type { Person } from '../src/useLiveChannel';
import { VoicePanel } from '../src/voice/VoicePanel';
import { initialVoice, VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';
import type { VoiceControl } from '../src/voice/useVoice';

declare global {
  interface Window {
    showVoice?: (state: Partial<VoiceState>, viewed: string) => void;
  }
}

const viewer = 7;
const noop = () => undefined;
const noRoom = (): never => { throw new Error('The layout fixture has no LiveKit room'); };
const client = new VoiceClient({
  clock: new FakeClock(), random: () => 0.5,
  createSession: noRoom, report: noRoom, newRoom: noRoom, claimShare: noRoom, stopShare: noRoom,
});
const presence: VoicePresenceV2 = {
  schema: 'conch.voice_presence.v2', channel_id: 1, configured: true, available: true,
  rooms: [{ participants: [{ principal_id: viewer, can_publish: true, transmitting: false, joined_at: '2026-01-01T00:00:00Z' }] }],
};
const people = new Map<number, Person>([[viewer, { name: 'Alice', kind: null }]]);

function draw(state: Partial<VoiceState>, viewed: string) {
  const voice: VoiceControl = {
    state: { ...initialVoice, ...state }, snapshot: { kind: 'presence', presence }, shown: state.channel ?? viewed,
    talkKey: 'Backquote', capturing: false, secure: true, features: { canShare: true, chromium: true, platform: 'linux' }, client,
    setVolume: noop, setMuted: noop, volumesNote: null, setTalkKey: noop, setReleaseDelay: noop, capture: noop,
    join: noop, watchOnly: noop, leave: noop,
  };
  return (
    <Lobby origin={location.origin} name="Alice" channels={initialChannels} unread={new Map()} connection="connected"
      conversation={null} panel={null} invites={null}
      voice={<VoicePanel voice={voice} viewer={viewer} viewerName="Alice" people={people} viewed={viewed} cameraAllowed onOpen={noop} />}
      onOpen={noop} onRetry={noop} onSignOut={noop} onSignOutEverywhere={noop} signOutProblem={null} />
  );
}

const element = document.getElementById('root');
if (element === null) throw new Error('Missing layout fixture root');
const root = createRoot(element);
const show = (state: Partial<VoiceState>, viewed: string) => { flushSync(() => { root.render(draw(state, viewed)); }); };
window.showVoice = show;
show({}, 'general');
