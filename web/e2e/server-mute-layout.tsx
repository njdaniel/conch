// Browser fixture for P3609: the real browser voice panel, call and channel
// list in the real Lobby, with the shipped stylesheet and whatever call and
// presence the test gives, in place of LiveKit. The viewer is Alice, who may
// remove people from voice. window.showMutes draws a state before it returns.
import { flushSync } from 'react-dom';
import { createRoot } from 'react-dom/client';
import { Lobby } from '../src/Lobby';
import { ModerationScope } from '../src/Moderation';
import type { ChannelV0 } from '../src/schema/channel';
import type { VoicePresenceV3 } from '../src/schema/voice';
import type { Person } from '../src/useLiveChannel';
import { VoicePanel } from '../src/voice/VoicePanel';
import { initialVoice, VoiceClient, type VoiceState } from '../src/voice/connection';
import { FakeClock } from '../src/voice/fakes';
import type { VoiceControl } from '../src/voice/useVoice';

export interface MuteScene {
  readonly state?: Partial<VoiceState>;
  // Whom a moderator muted, who muted themselves, and who is sending.
  readonly moderated?: readonly number[];
  readonly muted?: readonly number[];
  readonly sending?: readonly number[];
}

declare global {
  interface Window {
    showMutes?: (scene: MuteScene) => void;
  }
}

const viewer = 7;
const noop = () => undefined;
const noRoom = (): never => { throw new Error('The layout fixture has no LiveKit room'); };
const client = new VoiceClient({
  clock: new FakeClock(), random: () => 0.5,
  createSession: noRoom, report: noRoom, newRoom: noRoom, claimShare: noRoom, stopShare: noRoom,
});
const at = '2026-01-01T00:00:00Z';
const channel: ChannelV0 = { id: 1, name: 'voice-room', created_at: at, manages: true };
const people = new Map<number, Person>([
  [viewer, { name: 'Alice', kind: null }],
  [8, { name: 'Bo', kind: null }],
  [9, { name: 'Alexandria Montgomery-Worthington of the Broadcasts', kind: null }],
  [10, { name: 'release-robot', kind: 'agent' }],
]);
const ids = [...people.keys()];

function draw({ state, moderated = [], muted = [], sending = [] }: MuteScene) {
  const presence: VoicePresenceV3 = {
    schema: 'conch.voice_presence.v3', channel_id: 1, configured: true, available: true,
    rooms: [{ participants: ids.map((id) => ({
      principal_id: id, can_publish: true, transmitting: sending.includes(id), joined_at: at,
      ...(moderated.includes(id) ? { server_muted: true } : {}), ...(muted.includes(id) ? { muted: true } : {}),
    })) }],
  };
  const voice: VoiceControl = {
    state: { ...initialVoice, mode: 'ptt', phase: 'connected', channel: channel.name, viewing: true, ...state }, snapshot: { kind: 'presence', presence }, shown: channel.name,
    talkKey: 'Backquote', capturing: false, secure: true, features: { canShare: true, chromium: true, platform: 'linux' }, client,
    setVolume: noop, setMuted: noop, volumesNote: null, setTalkKey: noop, setReleaseDelay: noop, capture: noop,
    join: noop, watchOnly: noop, leave: noop,
  };
  return (
    <ModerationScope who={{ id: viewer, kind: 'human', name: 'Alice', role: 'operator', owner: true, permissions: [] }} members={[]} guest={false}>
      <Lobby origin={location.origin} name="Alice" me={viewer} channels={{ channels: [channel], loaded: true, selected: channel.name }} unread={new Map()} connection="connected"
        occupancy={new Map([[1, { count: ids.length, people: ids, sharing: [] }]])} voiceNames={new Map([...people].map(([id, p]) => [id, p.name]))}
        conversation={<section className="conversation" aria-label="Conversation"><p>The channel's messages.</p></section>} panel={null} invites={null}
        voice={<VoicePanel voice={voice} viewer={viewer} viewerName="Alice" people={people} viewed={channel.name} channels={[channel]} cameraAllowed onOpen={noop} />}
        onOpen={noop} onRetry={noop} onSignOut={noop} onSignOutEverywhere={noop} signOutProblem={null} />
    </ModerationScope>
  );
}

const element = document.getElementById('root');
if (element === null) throw new Error('Missing layout fixture root');
const root = createRoot(element);
const show = (scene: MuteScene) => { flushSync(() => { root.render(draw(scene)); }); };
window.showMutes = show;
show({});
