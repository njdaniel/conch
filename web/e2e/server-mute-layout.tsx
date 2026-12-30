// Browser fixture for P3609: the real browser voice panel, call, channel list
// and composer in the real Lobby, with the shipped stylesheet and whatever call and
// presence the test gives, in place of LiveKit. The viewer is Alice, who may
// remove people from voice. window.showMutes draws a state before it returns.
import { flushSync } from 'react-dom';
import { createRoot } from 'react-dom/client';
import * as api from '../src/api';
import { Composer } from '../src/Composer';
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

// The parts of an open channel that a phone's strip and its lines are beside.
const conversation = (
  <section className="conversation" aria-label="Conversation">
    <div className="conversation-body">
      <header className="conv-head"><h2>{channel.name}</h2></header>
      <div className="conversation-feed">
        <div className="log-wrap">
          <div className="log" role="log" aria-label="Messages">
            {['The first message, long enough to wrap over two or more lines on a phone.', 'The second message.', 'The last message.'].map((text) => <p key={text}>{text}</p>)}
          </div>
        </div>
        <Composer channel={channel.name} target={{ net: null, whisper: null, refusal: null, note: null }} nets={new Map()} monitored={new Set()} people={people} viewer={viewer} draft="" enabled paused={false}
          onDraft={noop} onTarget={noop} onSend={noop} atBottom={noop} />
      </div>
    </div>
  </section>
);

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
    <ModerationScope who={{ id: viewer, kind: 'human', name: 'Alice', role: 'operator', owner: true, permissions: [] }} members={[{ principal_id: viewer, created_at: at, manages: true }]} guest={false}>
      <Lobby origin={location.origin} name="Alice" me={viewer} channels={{ channels: [channel], loaded: true, selected: channel.name }} unread={new Map()} connection="connected"
        occupancy={new Map([[1, { count: ids.length, people: ids, sharing: [] }]])} voiceNames={new Map([...people].map(([id, p]) => [id, p.name]))}
        conversation={conversation} panel={null} invites={null}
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
// The list of who is muted is read as a signed-in page reads it: the test
// answers for the server.
void api.signIn('conch_layout_fixture');
