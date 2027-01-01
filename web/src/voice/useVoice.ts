// Everything the voice section runs on: the client, the talk key, the
// presence of the channel on screen (its socket, joined or not, which the
// client also reads for the screen share while joined), and the page-level
// releases (blur, hidden, pagehide).
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import * as api from '../api';
import { useBlocksContext } from '../blocks';
import { usePrivateCalls } from '../calls/PrivateCallControls';
import { isArchived } from '../archived';
import { soundAudience, sounds, voiceSounds } from '../sounds';
import { platform } from '../platform';
import type { ChannelV0 } from '../schema/channel';
import type { SocketCloseReason } from '../schema/generated';
import type { VoicePresence } from '../schema/voice';
import { Feed, type FeedStatus } from '../state/feed';
import type { Camera } from './camera';
import { useChannelJoin } from './channelJoin';
import { openAudio, VoiceClient, type Microphone, type ModeStore, type Output, type ProcessingStore, type VoiceState } from './connection';
import { defaultTail, snapTail } from './gate';
import { companionEnv } from './native/companionEnv';
import { defaultTalkKey } from './keys';
import { useTalkKeys } from './talkKeys';
import { onPhoneHide } from './phoneHide';
import { parsePresence } from './presence';
import { usePresenceState } from './usePresenceState';
import { canChooseOutput, newLiveKitRoom } from './sdk';
import { browserFeatures, type ShareFeatures } from './share';
import { personVolumes, type PersonVolumes, type SetMuted, type SetVolume, type VolumesKept } from './volumes';

const realClock = {
  setTimeout: (run: () => void, ms: number) => window.setTimeout(run, ms),
  clearTimeout: (handle: unknown) => {
    window.clearTimeout(handle as number);
  },
};

const keyStore = 'conch.web.voice.key';

export function readKey(): string {
  try {
    return window.sessionStorage.getItem(keyStore) ?? defaultTalkKey;
  } catch {
    return defaultTalkKey;
  }
}

function writeKey(code: string): void {
  try {
    window.sessionStorage.setItem(keyStore, code);
  } catch {
    // The choice lasts until the page is reloaded.
  }
}

// The release delay (issue #965), for as long as the tab lasts, as the talk
// key is: none stored, or one that is not a number of ms, is the default.
const releaseStore = 'conch.web.voice.release';

function readRelease(): number {
  try {
    const kept = window.sessionStorage.getItem(releaseStore);
    return kept === null || !/^\d{1,4}$/.test(kept) ? defaultTail : snapTail(Number(kept));
  } catch {
    return defaultTail;
  }
}

// The voice trace (issue #1041): with this key set in the tab's session
// storage, each step of a press is appended, with the time in ms, to
// window.conchVoiceTrace (the page makes no console call: hygiene.test.ts). Off
// unless a person or a test sets it.
const traceStore = 'conch.web.voice.trace';

function traceSink(): ((line: string) => void) | undefined {
  try {
    if (window.sessionStorage.getItem(traceStore) === null) return undefined;
  } catch {
    return undefined;
  }
  const kept: string[] = [];
  try {
    Object.defineProperty(window, 'conchVoiceTrace', { value: kept, configurable: true });
  } catch {
    return undefined;
  }
  return (line) => {
    kept.push(line);
  };
}

function writeRelease(ms: number): void {
  try {
    window.sessionStorage.setItem(releaseStore, String(ms));
  } catch {
    // The choice lasts until the page is reloaded.
  }
}

// The microphone chosen (issue #658), by device id and by name, for as long
// as the tab lasts: none stored is the system default.
const microphoneStore = 'conch.web.voice.microphone';
const microphoneNameStore = 'conch.web.voice.microphone.name';

export function readMicrophone(): Microphone | null {
  try {
    const id = window.sessionStorage.getItem(microphoneStore);
    if (id === null) return null;
    return { id, label: window.sessionStorage.getItem(microphoneNameStore) ?? '' };
  } catch {
    return null;
  }
}

function writeMicrophone(choice: Microphone | null): void {
  try {
    if (choice === null) {
      window.sessionStorage.removeItem(microphoneStore);
      window.sessionStorage.removeItem(microphoneNameStore);
    } else {
      window.sessionStorage.setItem(microphoneStore, choice.id);
      window.sessionStorage.setItem(microphoneNameStore, choice.label);
    }
  } catch {
    // The choice lasts until the page is reloaded.
  }
}

// The speakers chosen (issue #660), by device id and by name, for as long as
// the tab lasts: none stored is the system default.
const outputStore = 'conch.web.voice.speakers';
const outputNameStore = 'conch.web.voice.speakers.name';

// Who is told of a new choice of speakers: a private call plays on them too
// (issue #3824), and has no voice client of its own.
const outputListeners = new Set<() => void>();

export function watchOutput(listener: () => void): () => void {
  outputListeners.add(listener);
  return () => { outputListeners.delete(listener); };
}

export function readOutput(): Output | null {
  try {
    const id = window.sessionStorage.getItem(outputStore);
    if (id === null) return null;
    return { id, label: window.sessionStorage.getItem(outputNameStore) ?? '' };
  } catch {
    return null;
  }
}

function writeOutput(choice: Output | null): void {
  const before = readOutput();
  try {
    if (choice === null) {
      window.sessionStorage.removeItem(outputStore);
      window.sessionStorage.removeItem(outputNameStore);
    } else {
      window.sessionStorage.setItem(outputStore, choice.id);
      window.sessionStorage.setItem(outputNameStore, choice.label);
    }
  } catch {
    // The choice lasts until the page is reloaded.
  }
  if (readOutput()?.id !== before?.id) for (const listener of [...outputListeners]) listener();
}

// The camera chosen (ADR-015), by device id and by name, for as long as the
// tab lasts: none stored is the browser's own choice. The name is how the
// same camera is found again under a new id, and only if exactly one camera
// carries it (N7).
const cameraStore = 'conch.web.voice.camera';
const cameraNameStore = 'conch.web.voice.camera.name';

function readCamera(): Camera | null {
  try {
    const id = window.sessionStorage.getItem(cameraStore);
    if (id === null) return null;
    return { id, label: window.sessionStorage.getItem(cameraNameStore) ?? '' };
  } catch {
    return null;
  }
}

function writeCamera(choice: Camera | null): void {
  try {
    if (choice === null) {
      window.sessionStorage.removeItem(cameraStore);
      window.sessionStorage.removeItem(cameraNameStore);
    } else {
      window.sessionStorage.setItem(cameraStore, choice.id);
      window.sessionStorage.setItem(cameraNameStore, choice.label);
    }
  } catch {
    // The choice lasts until the page is reloaded.
  }
}

// Every voice client this page made, for leaveVoice.
const clients = new Set<VoiceClient>();
const leaving = new Map<VoiceClient, Promise<void>>();

// Whether this page is in voice now, on any client (Preview as member refuses
// to start, and ends, while it is: issue #1517).
const voiceListeners = new Set<() => void>();
function notifyVoice(): void {
  for (const listener of [...voiceListeners]) listener();
}
function subscribeVoice(listener: () => void): () => void {
  voiceListeners.add(listener);
  return () => {
    voiceListeners.delete(listener);
  };
}
function anyJoined(): boolean {
  return [...clients].some((c) => {
    const phase = c.snapshot().phase;
    return phase !== 'idle' && phase !== 'stopped';
  });
}
export function useInVoice(): boolean {
  return useSyncExternalStore(subscribeVoice, anyJoined);
}

// A client can publish its idle state while the room is still disconnecting.
export function channelVoiceBusy(): boolean {
  return leaving.size > 0 || anyJoined() || nativeVoiceBusy();
}

function nativeVoiceBusy(): boolean {
  const status = platform.nativeVoice?.snapshot().status;
  return status === 'starting' || status === 'running' || status === 'stopping';
}

export async function leaveVoiceForCall(): Promise<void> {
  const native = platform.nativeVoice;
  if (native !== undefined && nativeVoiceBusy()) {
    const left = await native.leave();
    if (!left.ok) throw new Error('Could not leave native channel voice');
  }
  await leaveVoice();
  if (channelVoiceBusy()) throw new Error('Channel voice is still active');
}

function leaveChannelVoice(client: VoiceClient): Promise<void> {
  const pending = leaving.get(client);
  if (pending !== undefined) return pending;
  const left = client.leave().finally(() => { leaving.delete(client); });
  leaving.set(client, left);
  return left;
}

// leaveVoice leaves voice on every client of the page, and resolves once each
// has: the camera stopped and its claim released, naming it, the share
// stopped, the last report sent. Signing out calls it first, while the
// credential still works, so nothing of this person's voice or camera is
// carried into the next identity (ADR-015, design §6.2).
export async function leaveVoice(): Promise<void> {
  await Promise.all([...new Set([...clients, ...leaving.keys()])].map(leaveChannelVoice));
}

// The voice processing chosen for each microphone (issue #659), for as long
// as the tab lasts: a device under its id, and System default under a key of
// its own. A device never set has it on.
const processingStore = 'conch.web.voice.processing';

function processingKey(device: string | null): string {
  return device === null ? `${processingStore}.system` : `${processingStore}.device:${device}`;
}

function readProcessing(device: string | null): boolean {
  try {
    return window.sessionStorage.getItem(processingKey(device)) !== 'off';
  } catch {
    return true;
  }
}

function writeProcessing(device: string | null, on: boolean): void {
  try {
    window.sessionStorage.setItem(processingKey(device), on ? 'on' : 'off');
  } catch {
    // The choice lasts until the page is reloaded.
  }
}

// processingChoices reads and keeps the choices in the tab, and holds them
// in memory too, so that they last until a reload where storage refuses.
function processingChoices(): ProcessingStore {
  const known = new Map<string | null, boolean>();
  return {
    get: (device) => known.get(device) ?? readProcessing(device),
    set: (device, on) => {
      known.set(device, on);
      writeProcessing(device, on);
    },
  };
}

// The microphone mode the person chose (issue #1244), kept in this browser
// through the platform's preferences: a per-viewer convenience. Storage that
// throws or holds anything else reads as no choice, and the client starts in
// open microphone.
function modeChoice(): ModeStore {
  return { get: api.readVoiceMode, set: api.writeVoiceMode };
}

// What is known about the channel's voice, as the strip says it. loading is
// before the first frame; presence is a frame or a read after the socket closes;
// unreachable is the socket lost and not back, so the server cannot be reached;
// not_allowed is a person whose access has no voice; gone is any other close
// the server meant (the channel lost, which the page says elsewhere).
export type Snapshot =
  | { readonly kind: 'loading' }
  | { readonly kind: 'unreachable' }
  | { readonly kind: 'not_allowed' }
  | { readonly kind: 'gone' }
  | { readonly kind: 'presence'; readonly presence: VoicePresence };

// How every voice route refuses a person whose invite did not grant voice
// (schema.ErrorCodeVoiceNotAllowed).
const voiceNotAllowed = 'voice_not_allowed';

// The reason conchd gives when it closes a voice socket (1008) because its
// reader is no longer a member of the channel. The channel is then gone, and
// the read that would say so is a request known to fail (issue #1084).
const noLongerMember = 'no longer a member of this channel';

// The one close whose text is the reason itself (schema.SocketCloseVoiceRemoved,
// issue #1409): a moderator removed this person from voice only. They are still
// a member, so presence is read as after any other 1008; but the voice client
// is stopped, saying so, and not rejoined by itself.
const voiceRemoved: SocketCloseReason = 'voice_removed';
export const removedFromVoice = 'You were removed from voice';

export interface VoiceControl {
  readonly state: VoiceState;
  readonly snapshot: Snapshot;
  // The channel whose presence is shown: the one joined, else the one on screen.
  readonly shown: string | null;
  readonly talkKey: string;
  readonly capturing: boolean;
  readonly secure: boolean;
  // What this browser can share, and with what sound.
  readonly features: ShareFeatures;
  readonly privateAudioBusy?: boolean;
  readonly client: VoiceClient;
  // How loud this page plays each other person (volumes.ts), and what it says
  // while that is not saved. What plays is state.volumes.
  readonly setVolume: SetVolume;
  readonly setMuted: SetMuted;
  readonly volumesNote: string | null;
  readonly setTalkKey: (code: string) => void;
  // Sets the release delay, and keeps it for the tab.
  readonly setReleaseDelay: (ms: number) => void;
  readonly capture: (on: boolean) => void;
  readonly join: (audio?: AudioContext | null) => void;
  // Joins to watch, without the microphone.
  // beside: the person's own voice is in another client, so watch as the
  // viewer (issue #936).
  readonly watchOnly: (beside?: boolean) => void;
  readonly leave: () => void;
}

const noChannels: readonly ChannelV0[] = [];

export function useVoice({
  signedIn,
  channel,
  channels = noChannels,
  voiceAllowed,
  reachable,
  viewer = null,
  volumesKept = 'server',
  onUnauthorized,
}: {
  signedIn: boolean;
  channel: string | null;
  // The person's channels, by id and name as the page holds them now: how a
  // channel renamed while shown or joined (issue #728) is known to be the same
  // channel, so its presence socket stays open and voice stays joined.
  channels?: readonly ChannelV0[];
  // Whether this person may use voice at all: a human whose access includes
  // it. Without it no presence is asked for.
  voiceAllowed: boolean;
  // Whether conchd is reached: the status line's Connected.
  reachable: boolean;
  // Who is signed in, whose volumes these are, and where they are kept.
  viewer?: number | null;
  volumesKept?: VolumesKept;
  onUnauthorized: () => void;
}): VoiceControl {
  const privateCalls = usePrivateCalls();
  const clientRef = useRef<VoiceClient | null>(null);
  const volumesRef = useRef<PersonVolumes | null>(null);
  volumesRef.current ??= personVolumes((all) => clientRef.current?.setVolumes(all));
  const volumes = volumesRef.current;
  if (clientRef.current === null) {
    clientRef.current = new VoiceClient({
      clock: realClock,
      random: Math.random,
      createSession: api.createVoiceSession,
      joinStanding: api.voiceJoinStanding,
      createViewer: api.createVoiceViewer,
      removeViewer: api.removeVoiceViewer,
      // The desktop's screen companion; absent in the browser (issue #1581).
      companion: companionEnv(platform.nativeVoice),
      report: api.reportVoiceTransmit,
      newRoom: newLiveKitRoom,
      volumesReady: () => volumes.ready(),
      claimShare: api.claimVoiceShare,
      stopShare: api.stopVoiceShare,
      claimCamera: api.claimVoiceCamera,
      stopCamera: api.stopVoiceCamera,
      camera: readCamera(),
      microphone: readMicrophone(),
      processing: processingChoices(),
      mode: modeChoice(),
      // The desktop's default is its own (Q-D4-3 on #1578), so there a choice
      // is passed only if one was made.
      shareQuality: platform.nativeVoice?.companion === undefined ? api.readShareQuality() : (api.keptShareQuality() ?? undefined),
      keepShareQuality: api.writeShareQuality,
      outputSelection: canChooseOutput(),
      output: readOutput(),
      gate: { tail: readRelease() },
      trace: traceSink(),
    });
  }
  const client = clientRef.current;
  const state = useSyncExternalStore(client.subscribe, client.snapshot);
  const [talkKey, setKey] = useState(readKey);
  const [capturing, setCapturing] = useState(false);
  const [snapshot, setSnapshot] = useState<Snapshot>({ kind: 'loading' });
  const [features] = useState(browserFeatures);
  // The presence feed of the shown channel, what it last reported and the
  // presence it last gave, for the effects beside the one that owns it.
  // A cached read carries the last socket schema for a later join.
  const feedRef = useRef<Feed | null>(null);
  const feedStatus = useRef<FeedStatus | null>(null);
  const latest = useRef<{ readonly presence: VoicePresence; readonly socketSchema: VoicePresence['schema'] | null } | null>(null);
  const joinedRef = useRef<string | null>(null);
  // Whether the feed is lost and not back: the server out of reach.
  const lost = useRef(false);

  const joined = state.phase !== 'idle' && state.phase !== 'stopped' ? state.channel : null;
  const shown = joined ?? (signedIn ? channel : null);
  // The id of the channel joined, taken at the join, and of the one shown.
  // The presence socket follows the shown channel by id where the list names
  // it, so a rename does not reopen it; by name where it does not.
  const joinedAt = useRef<number | null>(null);
  const idOf = (name: string | null) => (name === null ? null : (channels.find((c) => c.name === name)?.id ?? null));
  const shownId = joined !== null ? joinedAt.current : idOf(shown);
  const shownKey = shownId === null ? shown : `#${String(shownId)}`;
  const reporting = signedIn && voiceAllowed && state.phase === 'connected' && !state.viewer && !state.companion;
  const canReportPresence = useCallback((channel: string, sid: string) => {
    const current = client.snapshot();
    return current.channel === channel && current.participantSid === sid;
  }, [client]);
  usePresenceState(reporting ? joined : null, state.participantSid, state.muted, state.deafened, canReportPresence);
  // The shown channel's name as of this render, for the socket's next attempt.
  const shownName = useRef(shown);
  shownName.current = shown;

  // The channel joined renamed: the client is told, before the page is
  // painted with the old name, and asks conchd by the new one from then on.
  useLayoutEffect(() => {
    if (joined === null) {
      joinedAt.current = null;
      return;
    }
    const id = joinedAt.current;
    const now = id === null ? undefined : channels.find((c) => c.id === id)?.name;
    if (now !== undefined && now !== joined) client.renamed(joined, now);
  }, [joined, channels, client]);

  // The microphone chosen is kept for the tab: the person's choice, the same
  // device found again under a new id, and the client letting go of one that
  // was not there at a join.
  useEffect(() => {
    writeMicrophone(state.microphone);
  }, [state.microphone]);

  // So is the camera: the person's choice, and the same camera found again
  // under a new id.
  useEffect(() => {
    writeCamera(state.cameraChoice);
  }, [state.cameraChoice]);

  // Every client of the page, for leaveVoice.
  useEffect(() => {
    clients.add(client);
    const stop = client.subscribe(notifyVoice);
    notifyVoice();
    return () => {
      stop();
      clients.delete(client);
      notifyVoice();
    };
  }, [client]);

  // So are the speakers: the person's choice, the same output found again
  // under a new id, the one the SDK moved sound to, and the system default
  // after one the browser refused.
  useEffect(() => {
    writeOutput(state.output);
  }, [state.output]);

  // A hidden page on a phone ends the camera as its button does (design §8,
  // O9); on a touch phone it also mutes the open microphone (issue #2877),
  // which a mouse-only narrow desktop window does not. The desktop's hidden
  // page changes nothing. Showing the page again starts nothing and unmutes
  // nothing: only the buttons do.
  useEffect(() => onPhoneHide(() => {
    client.pageHidden();
  }), [client]);
  useEffect(() => onPhoneHide(() => {
    client.muteHidden();
  }, {
    touch: true,
    shown: () => {
      client.pageShown();
    },
  }), [client]);

  // The volumes are the signed-in person's: read once they are known, and
  // dropped, before the page is painted, when they sign out or someone else
  // signs in.
  const account = signedIn && voiceAllowed ? viewer : null;
  const { blocked, loaded: blocksLoaded } = useBlocksContext();
  useLayoutEffect(() => {
    volumes.use(account, volumesKept);
    return () => { volumes.use(null, 'guest'); };
  }, [volumes, account, volumesKept]);
  useLayoutEffect(() => {
    volumes.setBlocked(blocked, blocksLoaded);
  }, [volumes, account, volumesKept, blocked, blocksLoaded]);
  const volumesNote = useSyncExternalStore(volumes.subscribe, volumes.note);

  // Signing out ends voice.
  useEffect(() => {
    if (!signedIn) void leaveChannelVoice(client);
  }, [signedIn, client]);
  useEffect(
    () => () => {
      client.dispose();
    },
    [client],
  );

  // Presence of the shown channel, from its socket, whether or not this page
  // is in voice: the roster of a channel not joined is as live as the one
  // joined. The effect follows the shown channel, not the joining, so joining
  // or leaving in the channel on screen keeps the socket it has.
  useEffect(() => {
    if (shownKey === null) return;
    const named = () => shownName.current ?? shownKey;
    latest.current = null;
    if (!voiceAllowed) {
      // conchd refuses this person's socket before the upgrade, which reaches
      // the page as a close 1006 that the feed would retry for ever: none is
      // opened, and nothing is read.
      setSnapshot({ kind: 'not_allowed' });
      return;
    }
    let live = true;
    lost.current = false;
    setSnapshot({ kind: 'loading' });
    let socketSchema: VoicePresence['schema'] | null = null;
    const show = (presence: VoicePresence, frameSchema: VoicePresence['schema'] | null) => {
      const audience = soundAudience;
      if (joinedRef.current !== null && audience?.allows(presence.channel_id)) {
        voiceSounds(lost.current ? null : (latest.current?.presence ?? null), presence, audience.me, (sound) => { sounds.play(sound); });
      }
      socketSchema = frameSchema ?? socketSchema;
      latest.current = { presence, socketSchema };
      lost.current = false;
      setSnapshot({ kind: 'presence', presence });
      if (joinedRef.current !== null) client.presence(presence, frameSchema);
    };
    const set = (kind: 'not_allowed' | 'gone') => {
      latest.current = null;
      lost.current = false;
      setSnapshot({ kind });
    };
    // Out of reach, a roster from before may name people who have left
    // since, so the strip not in voice shows none. In voice it keeps the last
    // one, as before: the room itself may still be connected, and a share
    // watched is not taken away for a blip of conchd's. Leaving while lost
    // shows the strip as lost (the effect on `joined` below).
    const unreachable = () => {
      lost.current = true;
      client.presenceLost();
      if (joinedRef.current === null) {
        latest.current = null;
        setSnapshot({ kind: 'unreachable' });
      }
    };
    // The reason of the socket's last close.
    let closeReason = '';
    const feed = new Feed({
      channel: named(),
      clock: realClock,
      after: () => 0,
      // The voice socket sends a frame only when presence changes, so the
      // silence watchdog is long: a reconnect is a fresh snapshot.
      silence: 300_000,
      // Each attempt names the channel as it is called then.
      open: (_channel, _after, events) =>
        api.openVoiceSocket(named(), {
          ...events,
          onClose: (code, why) => {
            closeReason = why ?? '';
            events.onClose(code, why);
          },
        }),
      onFrame: (data) => {
        const presence = parsePresence(data);
        if (presence === null || !live) return;
        show(presence, presence.schema);
      },
      onStatus: (status: FeedStatus) => {
        if (!live) return;
        // The first attempt is still loading; a wait, or an attempt after
        // one, is the server out of reach.
        const first = feedStatus.current === null;
        feedStatus.current = status;
        if (status === 'unauthorized') onUnauthorized();
        else if (status === 'waiting' || (status === 'connecting' && !first)) unreachable();
        else if (status === 'denied') settle();
      },
    });
    // A 1008 close says only that the server meant it. One read can tell us
    // whether voice was withdrawn or the channel was lost. A roster or a
    // transient failure sends the feed back through its backoff.
    const settle = () => {
      // Told it by the close itself: the channel is gone, and asking would
      // only be answered 404.
      if (closeReason === noLongerMember) {
        set('gone');
        return;
      }
      // Removed from voice only: out of the room, still a member. The client
      // in this channel stops and says so, instead of taking the room's
      // disconnect for a renewal and asking for the next session.
      if (closeReason === voiceRemoved && joinedRef.current !== null && joinedRef.current === named()) client.removed(removedFromVoice);
      void api.getVoicePresence(named()).then((result) => {
        if (!live) return;
        if (result.ok) {
          // retryLater reports waiting synchronously. Show the read after it
          // so the roster stays visible during the backoff.
          feed.retryLater();
          show(result.value, null);
        } else if (result.failure === 'unauthorized') onUnauthorized();
        else if (result.failure === 'network' || result.status === 429 || (result.status ?? 0) >= 500) feed.retryLater();
        else set(result.code === voiceNotAllowed ? 'not_allowed' : 'gone');
      });
    };
    feedStatus.current = null;
    feedRef.current = feed;
    feed.start();
    return () => {
      live = false;
      feed.stop();
      feedRef.current = null;
      feedStatus.current = null;
    };
  }, [shownKey, voiceAllowed, onUnauthorized, client]);

  // While in voice the client reads presence too, for the screen share. On
  // joining it is given the latest roster and the last socket schema: the
  // socket is not opened again, and says nothing more until something changes.
  // Leaving while the socket is lost leaves a strip that says so, not the
  // roster kept in voice.
  useEffect(() => {
    joinedRef.current = joined;
    if (joined === null && lost.current) {
      latest.current = null;
      setSnapshot({ kind: 'unreachable' });
    } else if (joined !== null && latest.current !== null) {
      const { presence, socketSchema } = latest.current;
      client.presence(presence, socketSchema);
    }
  }, [joined, client]);

  // Back in reach (the status line says Connected): a feed waiting out its
  // backoff, up to 30 s, tries again at once.
  useEffect(() => {
    if (reachable && feedStatus.current === 'waiting') feedRef.current?.start();
  }, [reachable]);

  // Losing focus or visibility shuts the gate at once (issue #965), always:
  // not only while the talk key listens. Hold to talk works while a new key
  // is being chosen, and a transmission it opened must shut on a blur too.
  useEffect(() => {
    const away = () => {
      client.lost();
    };
    const hidden = () => {
      if (document.visibilityState === 'hidden') client.lost();
    };
    window.addEventListener('blur', away);
    window.addEventListener('pagehide', away);
    document.addEventListener('visibilitychange', hidden);
    return () => {
      window.removeEventListener('blur', away);
      window.removeEventListener('pagehide', away);
      document.removeEventListener('visibilitychange', hidden);
    };
  }, [client]);

  // The talk key and the side buttons (shared with private calls). The side
  // buttons are taken over only in a voice session: out of voice they are the
  // browser's Back and Forward, everywhere in Conch.
  const inVoice = joined !== null;
  const press = useCallback(() => { client.press(); }, [client]);
  const release = useCallback(() => { client.release(); }, [client]);
  useTalkKeys({ keyboard: signedIn && !capturing, mouse: signedIn && inVoice && !capturing, talkKey, press, release });

  const setTalkKey = useCallback((code: string) => {
    writeKey(code);
    setKey(code);
    setCapturing(false);
  }, []);
  const setReleaseDelay = useCallback((ms: number) => {
    client.setReleaseDelay(ms);
    writeRelease(client.snapshot().releaseDelay);
  }, [client]);
  // The id of the channel joined is noted first, so the render the join
  // causes already follows it by id.
  const channelsNow = useRef(channels);
  channelsNow.current = channels;
  const note = useCallback((name: string) => {
    if (client.snapshot().phase !== 'idle' && client.snapshot().phase !== 'stopped') return;
    joinedAt.current = channelsNow.current.find((c) => c.name === name)?.id ?? null;
  }, [client]);
  const join = useCallback((audio?: AudioContext | null) => {
    if (channel === null || leaving.has(client) || privateCalls?.audioBusy()) return;
    // The meter's audio context is made in the click (issue #1794). A
    // shortcut waiting for presence supplies the context it already opened.
    const meterAudio = audio === undefined ? openAudio() : audio;
    note(channel);
    client.join(channel, { audio: meterAudio });
  }, [channel, client, note, privateCalls]);
  const joinShortcut = useCallback((_presence: VoicePresence, audio: AudioContext | null) => {
    join(audio);
  }, [join]);
  const viewed = channels.find((candidate) => candidate.name === channel);
  useChannelJoin(viewed, signedIn && voiceAllowed && reachable && window.isSecureContext && joined === null && !isArchived(viewed), snapshot, joinShortcut, openAudio);
  const watchOnly = useCallback((beside = false) => {
    if (channel === null || leaving.has(client) || privateCalls?.audioBusy()) return;
    note(channel);
    client.join(channel, { watchOnly: true, beside });
  }, [channel, client, note, privateCalls]);
  const leave = useCallback(() => {
    void leaveChannelVoice(client);
  }, [client]);

  return {
    state,
    snapshot,
    shown,
    talkKey,
    capturing,
    secure: window.isSecureContext,
    features,
    privateAudioBusy: privateCalls?.audioBusy(),
    client,
    setVolume: volumes.setVolume,
    setMuted: volumes.setMuted,
    volumesNote,
    setTalkKey,
    setReleaseDelay,
    capture: setCapturing,
    join,
    watchOnly,
    leave,
  };
}
