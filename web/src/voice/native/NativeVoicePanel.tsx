// The voice strip of the desktop app (issue #1376, D3-5 of #771): Join, Leave,
// mute, deafen, the roster and Retry, all from the native voice store's
// confirmed state. The helper, not this page, owns the microphone and the talk
// key, so this renders no browser voice engine and asks for no device. A
// command is never optimistic: the strip shows the helper's last report, and
// "muting…" while a command waits for its answer. The destination is the
// channel joined until Leave; browsing never moves it.
//
// Share and watch (issue #1582, D4-05 of #772) are the screen companion's, not
// the helper's: NativeShare draws the control, the indicator, the notes and
// the others' streams and leaves voice alone. Room presence marks live
// sharers in the roster and on the stream tiles (#2555).
//
// How loud each other person is played, and Mute for me, are the browser's own
// settings and controls (issue #3576), given to the helper (useHelperVolumes).
// They are offered only while a helper that can do it runs (version 6); an
// older one plays everyone as they send, and nothing here says otherwise.
import { useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { isArchived } from '../../archived';
import { Glyph } from '../../Icons';
import { RosterInList, useReportVoicePhase, VoiceStrip } from '../../phone';
import { useSidebarRoom, type SidebarRoom } from '../../ChannelList';
import { settingsBridge } from '../../platform/desktop/access';
import type { NativeVoiceView } from '../../platform/desktop/bridge';
import type { NativeVoice, NativeVoiceError } from '../../platform/types';
import type { ChannelV0 } from '../../schema/channel';
import type { VoicePresence } from '../../schema/voice';
import type { Person } from '../../useLiveChannel';
import { useChannelJoin } from '../channelJoin';
import type { Phase } from '../connection';
import { useLiftsOwnMute, useMayModerateIn } from '../../Moderation';
import { occupants, serverMutedIn, serverMutes, sharers } from '../presence';
import { channelNamed, useReadMutes, useRoomMutes, useServerMute } from '../serverMute';
import { nameOf, occupantState, Options, Roster, useOptionsDisclosure, VoiceIconLabel } from '../VoicePanel';
import { VoiceDiagnostics } from '../VoiceDiagnostics';
import { voiceSilence, type Silence } from '../VoiceSilence';
import { useVoiceNames } from '../useVoiceNames';
import { VolumeList } from '../PersonVolume';
import type { VolumesKept } from '../volumes';
import { useHelperVolumes } from './useHelperVolumes';
import { usePresence } from './usePresence';
import { usePresenceState } from '../usePresenceState';
import { useNativeVoice, useServerWords } from './useNativeVoice';
import { lockMutedNote, rejoinKeyWords, talkKeyProblem, updatePendingWords } from './words';
import { VoiceOptions } from './VoiceOptions';
import { NativeStreams, ShareButton, ShareNotes, ShareSoundMute, shareDisabledReason } from './NativeShare';
import type { Companion } from './useCompanion';
import { useShareSound } from './useShareSound';
import { savedBindingWords, TalkKeySetup } from './TalkKeySetup';
import { focusMayMove } from './setupFocus';

const noSpeaking: ReadonlySet<number> = new Set();
const noVolumes: ReadonlyMap<number, number> = new Map();

// How long the duplicate-identity warning waits for a second Join.
export const confirmWithin = 10_000;

export const duplicateWarning = 'This account is already in voice from another client; joining here will disconnect it';

// Why voice cannot start here (supervisor and endpoint refusals), in words.
export const unavailableWords: Readonly<Record<string, string>> = {
  'not-installed': 'The voice helper is not installed.',
  untrusted: 'The voice helper is not trusted, so it was not started.',
  'profile-dir-unsafe': 'The voice runtime directory was refused as unsafe.',
  'not-signed-in': 'Sign in to use voice.',
  // The installed files were replaced under this running app (issue #1600).
  'update-pending': updatePendingWords,
};

const runtimeDirectory = 'The voice runtime directory was refused as unsafe.';

export const folderWritable = "The voice helper is in a folder that other users can change, so it was not started.";

function unavailableWhy(problem: string | undefined, cause?: string): string | null {
  if (problem === undefined || problem === 'unsupported') return null;
  if (problem === 'untrusted' && cause === 'folder-writable') return folderWritable;
  if (Object.prototype.hasOwnProperty.call(unavailableWords, problem)) return unavailableWords[problem] ?? null;
  return problem.startsWith('runtime-dir-') ? runtimeDirectory : null;
}

const errorWords: Readonly<Record<NativeVoiceError, string>> = {
  too_long: 'Voice could not do that.',
  malformed: 'Voice could not do that.',
  unknown_schema: 'Voice could not do that.',
  unknown_kind: 'Voice could not do that.',
  invalid: 'Voice could not do that.',
  id_not_increasing: 'Voice could not do that.',
  not_started: 'Voice is not running.',
  already_started: 'Voice is already running.',
  stopping: 'Voice is leaving; try again in a moment.',
  'not-running': 'Voice is not running.',
  busy: 'Voice is busy; try again in a moment.',
  unsupported: 'Voice is not available here.',
  lost: 'Voice lost touch with the app; try again.',
  locked: 'Your screen is locked. Unlock it to unmute.',
};

// The phase controls the lobby's dock visibility and the strip's dot.
function dockPhase(view: NativeVoiceView, session: boolean): Phase {
  if (!session) return 'idle';
  if (view.status === 'starting') return 'connecting';
  if (view.status === 'running') {
    const phase = view.helper?.phase;
    if (phase === 'connected' || phase === 'reconnecting') return phase;
    return 'connecting';
  }
  // A session draining or offering Retry or Leave keeps its dock.
  return 'unavailable';
}

// A session is on while the helper runs, starts, stops or has just failed or
// been lost and may be retried or left.
function hasSession(view: NativeVoiceView): boolean {
  return view.channel !== null && view.status !== 'idle' && view.status !== 'unavailable' && view.status !== 'ended';
}

export function NativeVoicePanel({
  source,
  signedIn,
  channel,
  viewer,
  viewerName = '',
  people,
  voiceAllowed,
  reachable = true,
  channels,
  volumesKept = 'server',
  onUnauthorized,
  onOpen,
  companion = null,
  soundRoute = false,
}: {
  readonly source: NativeVoice;
  readonly signedIn: boolean;
  readonly channel: string | null;
  readonly viewer: number;
  // The viewer's own name; empty while unknown, when they are "You".
  readonly viewerName?: string;
  readonly people: ReadonlyMap<number, Person>;
  readonly voiceAllowed: boolean;
  readonly reachable?: boolean;
  readonly channels: readonly ChannelV0[];
  // Where the viewer's volumes and mutes are kept (volumes.ts).
  readonly volumesKept?: VolumesKept;
  readonly onUnauthorized: () => void;
  readonly onOpen: (name: string) => void;
  // The screen companion (#1581), or none where the bridge has none: then the
  // strip offers no share and no watch.
  readonly companion?: Companion | null;
  // Whether the client reports a way to share the screen's sound; none does on
  // Linux yet, so the silent-share notes are said.
  readonly soundRoute?: boolean;
}) {
  const { view, words: helperWords, actions } = useNativeVoice(source);
  // The share's sound (issue #1854): main's view of it and the two moments the
  // page owes it; undefined unless main's switch is on.
  const sound = useShareSound(source, companion, view);
  // Main's held integration state says before a press whether capture exists
  // (#3807). Only capture-unsupported locks Share off here: Linux's portal
  // reasons keep their existing grant-and-retry behavior.
  const [captureUnsupported, setCaptureUnsupported] = useState(false);
  useEffect(() => {
    let current = true;
    const integrations = settingsBridge()?.integrations;
    if (integrations === undefined) return;
    void integrations().then(({ rows }) => {
      if (current) setCaptureUnsupported(rows.some((row) => row.id === 'capture' && row.state === 'unavailable' && row.why === 'capture-unsupported'));
    }, () => undefined);
    return () => {
      current = false;
    };
  }, []);
  const session = hasSession(view);
  const phase = dockPhase(view, session);
  useReportVoicePhase(phase);
  const [setup, setSetup] = useState<{ readonly binding: 'talk' | 'mute' } | null>(null);
  const [setupRequest, setSetupRequest] = useState(0);
  const openSetup = (binding: 'talk' | 'mute') => {
    // Keep the current selection and any save when reactivating its launcher.
    setSetup((current) => current?.binding === binding ? current : { binding });
    setSetupRequest((count) => count + 1);
  };
  const closeSetup = useCallback(() => { setSetup(null); }, []);
  const setupOpener = useRef<HTMLButtonElement | 'options' | null>(null);
  const joined = session ? view.channel : null;
  const shown = joined ?? (signedIn ? channel : null);
  const snapshot = usePresence({ channel: shown, joined, voiceAllowed, onUnauthorized });
  const presence = snapshot.kind === 'presence' ? snapshot.presence : null;
  const socketSchema = snapshot.kind === 'presence' ? snapshot.socketSchema : null;
  const named = useVoiceNames({ joined, viewed: channel, presence, people });

  // The companion reads the joined channel's presence for the others' streams
  // and for why its own share ended. Only the socket supplies the schema for
  // its next share.
  const companionClient = companion?.client;
  useEffect(() => {
    if (companionClient !== undefined && joined !== null && presence !== null) companionClient.presence(presence, socketSchema);
  }, [companionClient, joined, presence, socketSchema]);
  // Out of voice, a companion that ended before the leave says nothing more
  // (issue #1992): its notice was about the voice just left.
  useEffect(() => {
    if (companionClient !== undefined && joined === null) companionClient.outOfVoice();
  }, [companionClient, joined]);

  const helper = view.helper;
  const live = helper !== undefined && view.status === 'running' && helper.phase === 'connected';
  // The viewer's volumes, and whether the helper that runs plays people at them.
  const heard = useHelperVolumes(source, signedIn && voiceAllowed ? viewer : null, volumesKept);
  const setsVolumes = helper !== undefined && view.status === 'running' && helper.version >= 6;
  const volumes = setsVolumes ? heard.volumes : noVolumes;
  const onVolume = setsVolumes ? heard.setVolume : null;
  const onMute = setsVolumes ? heard.setMuted : null;
  // The person's last mute and deafen, as the helper confirmed them: what the
  // next Join asks for.
  const last = useRef({ muted: false, deafened: false });
  if (helper !== undefined && helper.phase === 'connected') last.current = { muted: helper.muted, deafened: helper.deafened };

  // Remember the roster join time for the duplicate-device hint (#558).
  // Presence can take a pass to drop this app's connection after a leave.
  const own = useRef<{ readonly channel: string; readonly joinedAt: string } | null>(null);
  const reported = occupants(presence);
  const streams = sharers(presence);
  const liveStreams = new Set(streams.map((s) => s.principal));
  const mine = reported.find((o) => o.principal === viewer);
  // A moderator's mute of the viewer (issue #3609). Presence says it is one, and
  // the helper that the microphone has no permission, so the line and the talk
  // key say what they say in the browser.
  const joinedId = channels.find((c) => c.name === joined)?.id;
  const serverMute = useServerMute({
    room: joined,
    muted: joinedId === undefined || presence?.channel_id === joinedId ? serverMutedIn(presence, viewer) : null,
    closed: live ? helper.blocked.includes('no_publish_grant') : null,
    talking: live && helper.transmitting,
  });
  const serverMuted = serverMute.says === 'muted';
  const words = useServerWords(helperWords, view, view.talkKey?.session, serverMute.says);
  // Their own chip says what the line says, not presence a moment behind it.
  const room = serverMute.says === null ? reported : reported.map((o) => (o.principal === viewer ? { ...o, serverMuted } : o));
  if (session && joined !== null && mine !== undefined && presence !== null) own.current = { channel: joined, joinedAt: mine.joinedAt };

  // Presence has no participant SID. If the first entry arrives after Leave,
  // its join time can still match the interval from Join to local connection.
  const localJoin = useRef<{ readonly channel: string; readonly viewer: number; readonly requestedAt: number; readonly connectedAt: number | null } | null>(null);
  const attempt = localJoin.current;
  if (live && attempt !== null && attempt.channel === joined && attempt.viewer === viewer && attempt.connectedAt === null) {
    localJoin.current = { ...attempt, connectedAt: Date.now() };
  }
  const otherDevice = (occupant: typeof mine) => {
    if (occupant === undefined) return false;
    if (own.current?.channel === shown && own.current.joinedAt === occupant.joinedAt) return false;
    const recent = localJoin.current;
    if (recent === null || recent.channel !== shown || recent.viewer !== viewer || recent.connectedAt === null) return true;
    const joinedAt = Date.parse(occupant.joinedAt);
    return !(joinedAt >= recent.requestedAt && joinedAt <= recent.connectedAt);
  };
  const duplicate = !session && otherDevice(mine);

  const [warned, setWarned] = useState<string | null>(null);
  useEffect(() => {
    if (warned === null) return;
    const timer = window.setTimeout(() => {
      setWarned(null);
    }, confirmWithin);
    return () => {
      window.clearTimeout(timer);
    };
  }, [warned]);
  useEffect(() => {
    setWarned(null);
  }, [channel]);

  // A command waits for its answer: shown as "muting…" until then.
  const [pending, setPending] = useState<'mute' | 'deafen' | null>(null);
  const [rejoining, setRejoining] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const openVoiceView = useContext(VoiceStrip);
  const outsideVoiceView = openVoiceView !== null;
  const hideOptions = outsideVoiceView || view.status === 'unavailable' || view.status === 'stopping' || actions === undefined;
  const { options, setOptions, covered, button: optionButton, panel, onClose, onShrink, sheet, onSheet } = useOptionsDisclosure({ hidden: hideOptions, native: true });
  // The setup root has unmounted. Restore to the visible launcher or toggle
  // only if closing left focus stranded.
  useLayoutEffect(() => {
    if (setup !== null || setupOpener.current === null) return;
    const from = setupOpener.current;
    setupOpener.current = null;
    const opener = from === 'options' ? null : from;
    if (opener?.isConnected && opener.closest('[hidden], [inert]') === null && focusMayMove(null)) opener.focus();
    if (focusMayMove(null)) optionButton.ref.current?.focus();
  }, [setup, optionButton.ref]);
  // The idle dock also offers device choices for the next join. Ending a
  // session closes the current disclosure before those choices can be opened.
  useEffect(() => {
    if (!session) setOptions(false);
  }, [session, setOptions]);
  const [details, setDetails] = useState(false);
  const run = async (what: 'mute' | 'deafen', go: () => Promise<{ readonly ok: boolean; readonly error?: NativeVoiceError }>) => {
    setPending(what);
    setNote(null);
    try {
      const out = await go();
      if (!out.ok) setNote(out.error === undefined ? errorWords.lost : errorWords[out.error]);
    } finally {
      setPending(null);
    }
  };
  const outcome = async (go: () => Promise<{ readonly ok: boolean; readonly error?: NativeVoiceError }>) => {
    setNote(null);
    const out = await go();
    if (!out.ok) setNote(out.error === undefined ? errorWords.lost : errorWords[out.error]);
  };

  const rejoin = actions?.rejoin;
  const pendingKeys = view.keyBindings?.pending ?? [];
  const rejoinNote = session && rejoin !== undefined ? rejoinKeyWords(pendingKeys) : null;
  const rejoinVoice = async () => {
    if (rejoin === undefined || rejoining) return;
    setOptions(false);
    setRejoining(true);
    try {
      await outcome(() => rejoin(view.generation));
    } finally {
      setRejoining(false);
      if (focusMayMove(null)) optionButton.ref.current?.focus();
    }
  };

  const viewed = channels.find((c) => c.name === channel);
  const archived = isArchived(viewed);
  const canStart = signedIn && voiceAllowed && reachable && !session && !archived && view.status !== 'unavailable' && view.status !== 'stopping';
  const joining = useRef(false);
  // Join waits for the saved volumes, so that nobody muted is heard first.
  const [waiting, setWaiting] = useState(false);
  const join = (current: VoicePresence) => {
    if (!canStart || actions === undefined || channel === null || joining.current) return;
    if (!current.available || !current.configured || (viewed !== undefined && current.channel_id !== viewed.id)) return;
    if (otherDevice(occupants(current).find((o) => o.principal === viewer)) && warned !== channel) {
      setWarned(channel);
      return;
    }
    setWarned(null);
    joining.current = true;
    localJoin.current = { channel, viewer, requestedAt: Date.now(), connectedAt: null };
    const start = () => outcome(() => actions.join({ channel, muted: last.current.muted, deafened: last.current.deafened }));
    setWaiting(heard.ready !== null);
    void (heard.ready === null ? start() : heard.ready().then(start)).finally(() => {
      joining.current = false;
      setWaiting(false);
    });
  };
  useChannelJoin(viewed, canStart && actions !== undefined, snapshot, join);

  const available = presence !== null && presence.available && presence.configured;
  const cutOff = presence !== null && !presence.available;

  const why = view.status === 'unavailable' ? unavailableWhy(view.problem, view.cause) : null;
  const unavailable = view.status === 'unavailable';
  const muted = helper?.muted === true;
  const deafened = helper?.deafened === true;
  const transmitting = live && helper.transmitting && !muted && !deafened && !serverMuted;
  // The helper confirms the local microphone state before presence catches
  // up. Other people's transmission comes from room presence.
  const roster = cutOff ? [] : room.map((o) => session && o.principal === viewer ? { ...o, transmitting } : o).sort((a, b) => a.principal - b.principal);
  const canReportPresence = useCallback((channel: string, sid: string) => {
    const current = source.snapshot();
    return current.status === 'running' && current.channel === channel &&
      current.helper?.phase === 'connected' && current.helper.participantSid === sid;
  }, [source]);
  usePresenceState(signedIn && voiceAllowed && live ? joined : null, helper?.participantSid, muted, deafened, canReportPresence, true);
  // The helper's mute or deafen takes precedence over sending in room presence.
  const ownSilence = session ? voiceSilence({ muted, deafened }) ?? null : undefined;
  // The channel list's rows for the room say what the roster's chips do
  // (issue #3365): sending, mute or deafen, someone else's camera, and the
  // viewer's place on another device. Where the list is beside the strip
  // (RosterInList), the strip has no roster and those rows are who is in
  // voice. A row's menu holds the person's volume and Mute for me where the
  // helper can play them so, and for a moderator Mute for everyone and Remove
  // from voice, as in the browser (issue #3609). The room
  // is published again only when what it says changes.
  const inList = useContext(RosterInList);
  const listChannel = presence !== null && presence.available ? presence.channel_id : null;
  const listed = roster.map((o) => ({ principal: o.principal, serverMuted: o.serverMuted === true, camera: o.camera && o.principal !== viewer, ...occupantState(o, viewer, duplicate, ownSilence, noSpeaking) }));
  const mayModerate = useMayModerateIn(shown, channel, channels);
  const liftsOwn = useLiftsOwnMute();
  const listShown = presence !== null && channels.find((c) => c.id === presence.channel_id)?.name === shown;
  const shownId = channels.find((c) => c.name === shown)?.id ?? null;
  useReadMutes(channelNamed(shown, shownId), mayModerate);
  useRoomMutes(listShown ? shownId : null, useMemo(() => serverMutes(presence), [presence]));
  const moderate = mayModerate && listShown ? shown : null;
  const listKey = `${String(listChannel)}|${String(duplicate)}|${moderate ?? ''}|${String(liftsOwn)}|${listed.map((o) => `${String(o.principal)}:${o.silence ?? o.mark ?? ''}${o.serverMuted ? ':moderated' : ''}${o.camera ? ':camera' : ''}`).join(',')}`;
  const buildRoom = (): SidebarRoom | null => {
    if (listChannel === null) return null;
    const marks = new Map<number, 'speaking' | 'sending'>();
    const silences = new Map<number, Silence>();
    const cameras = new Set<number>();
    const moderated = new Set<number>();
    for (const o of listed) {
      if (o.serverMuted) moderated.add(o.principal);
      if (o.silence !== undefined) silences.set(o.principal, o.silence);
      else if (o.mark !== undefined) marks.set(o.principal, o.mark);
      if (o.camera) cameras.add(o.principal);
    }
    return { channel: listChannel, viewer, marks, silences, serverMuted: moderated, cameras, elsewhere: duplicate, volumes, onVolume, onMute, moderate, liftsOwn };
  };
  const [held, setHeld] = useState(() => ({ key: `${String(viewer)}/${listKey}`, volumes, setsVolumes, room: buildRoom() }));
  if (held.key !== `${String(viewer)}/${listKey}` || held.volumes !== volumes || held.setsVolumes !== setsVolumes) setHeld({ key: `${String(viewer)}/${listKey}`, volumes, setsVolumes, room: buildRoom() });
  const listRoom = held.room;
  useSidebarRoom(listRoom);
  // Push-to-talk that cannot work is never silent (issue #2632): from the
  // helper's report, on join and whenever it changes, whatever else the
  // status line says (muted, connecting).
  const talkProblem = session && !(rejoinNote !== null && pendingKeys.includes('talk')) ? talkKeyProblem(helper) : null;
  const offerTalkKey = view.status !== 'unavailable' && source.keyDevices !== undefined && setup === null;
  const dest = channel === null ? null : <span className="dest">in #{channel}</span>;
  const where =
    joined === null ? null : joined === channel ? (
      ` · #${joined}`
    ) : (
      <>
        {' · '}
        <button type="button" className="voice-where" onClick={() => { onOpen(joined); }}>
          #{joined}
        </button>
      </>
    );

  let idle: string | null = null;
  if (!session && !unavailable) {
    if (channel === null) idle = null;
    else if (archived) idle = 'Voice is off. This channel is archived.';
    else if (presence !== null && !presence.configured) idle = 'Voice is not set up on this server';
    else if (snapshot.kind === 'not_allowed') idle = 'Your account does not include voice. Ask whoever invited you.';
    else if (snapshot.kind === 'unreachable') idle = 'Voice status unavailable: the server cannot be reached.';
    else if (snapshot.kind === 'gone') idle = 'Voice status could not be read.';
    else if (presence !== null && !presence.available) idle = 'Voice is unavailable right now; chat still works.';
  }
  const shareReason = companion === null ? null : shareDisabledReason({ joined, shown: channel, live, captureUnsupported });
  const share = companion === null ? null : <ShareButton companion={companion} joined={joined} reason={shareReason} />;
  const canJoin = canStart && channel !== null && available && (viewed === undefined || presence.channel_id === viewed.id);
  const optionsButton = (
    <button type="button" className="quiet voice-icon" aria-label="Voice options" {...optionButton}>
      <Glyph name="options" />
      <VoiceIconLabel label="Voice options" />
    </button>
  );
  const muteLabel = pending === 'mute' ? 'muting…' : deafened ? 'Muted by deafen' : muted ? 'Unmute' : 'Mute';
  const deafenLabel = pending === 'deafen' ? 'deafening…' : deafened ? 'Undeafen' : 'Deafen';
  // The line under the bar, and the Voice options section its link opens. An
  // idle note (voice not set up here, not allowed, unreachable) has no link:
  // Voice options may not be offered then, and nothing there would help.
  const warning: { readonly text: string; readonly action: { readonly label: string; readonly controls: string } | null } | null = offerTalkKey && talkProblem !== null
    ? { text: talkProblem.text, action: { label: 'Talk key options', controls: 'voice-talk-key-options' } }
    : view.mutedByLock === true && muted
      ? { text: lockMutedNote, action: { label: 'Voice options', controls: 'voice-options' } }
      : idle === null
        ? null
        : { text: idle, action: null };
  const warningAction = warning?.action ?? null;
  // The bar's "Talk key options" link asks for the Talk key section itself:
  // once Voice options is drawn (through the Voice view if need be), the
  // section is scrolled into view and its heading takes focus, so a tall panel
  // does not leave the person at the top. The jump is instant, never smooth,
  // which also honours prefers-reduced-motion.
  const wantTalkKey = useRef(false);
  const optionsShown = options && !hideOptions;
  useEffect(() => {
    if (!optionsShown || !wantTalkKey.current) return;
    const heading = panel.current?.querySelector<HTMLElement>('#voice-talk-key-title');
    if (!heading) return;
    wantTalkKey.current = false;
    heading.focus({ preventScroll: true });
    if (typeof heading.scrollIntoView === 'function') heading.scrollIntoView({ block: 'nearest', behavior: 'auto' });
  }, [optionsShown, panel]);
  useEffect(() => {
    if (!options) wantTalkKey.current = false;
  }, [options]);

  return (
    <section aria-label="Voice" className={`voice phase-${phase}${transmitting ? ' sending' : ''}`}>
      <div className="voice-bar" inert={covered}>
        {/* In voice, the roster holds the viewer's place until presence lists them,
            as the browser's does, so the controls under it do not move (#2846).
            A moderator's menu of a person is the Voice view's, as there. */}
        {inList ? null : <Roster channel={shown ?? undefined} channelId={shownId} mayModerate={mayModerate && !outsideVoiceView} reserve={session} roster={roster} people={named} viewer={viewer} viewerName={viewerName} elsewhere={duplicate} ownSilence={ownSilence} speaking={noSpeaking} liveStreams={liveStreams} volumes={volumes} onVolume={onVolume ?? undefined} onMute={onMute ?? undefined} />}
        <div className="voice-row">
          <div className="voice-state">
            <p className="voice-phase">
              {session ? live ? 'Connected' : 'In voice' : 'Not in voice'}
              {where}
            </p>
            <p className="voice-sub" role="status">
              {words.text}
            </p>
          </div>
          <div className="voice-controls">
            {session ? (
              <>
                {words.retry ? (
                  <button type="button" className="primary" onClick={() => { if (actions !== undefined) void outcome(() => actions.retry()); }}>
                    <span className="label">Retry</span>
                  </button>
                ) : null}
                <div className="voice-media-controls">
                  {live ? (
                    <>
                      <button
                        type="button"
                        className="mute voice-icon"
                        aria-label={muteLabel}
                        aria-pressed={muted || deafened}
                        disabled={deafened || pending !== null || actions === undefined}
                        onClick={() => { if (actions !== undefined) void run('mute', () => actions.setMute(!muted)); }}
                      >
                        <Glyph name={muted || deafened ? 'micOff' : 'mic'} />
                        <VoiceIconLabel label={muteLabel} />
                      </button>
                      <button
                        type="button"
                        className="voice-icon"
                        aria-label={deafenLabel}
                        aria-pressed={deafened}
                        disabled={pending !== null || actions === undefined}
                        onClick={() => { if (actions !== undefined) void run('deafen', () => actions.setDeafen(!deafened)); }}
                      >
                        <Glyph name={deafened ? 'headphonesOff' : 'headphones'} />
                        <VoiceIconLabel label={deafenLabel} />
                      </button>
                    </>
                  ) : null}
                  {share}
                  {sound === undefined ? null : <ShareSoundMute sound={sound} />}
                </div>
                <div className="voice-end-controls">
                  {optionsButton}
                  <button type="button" className="danger voice-icon" aria-label="Leave voice" disabled={view.status === 'stopping' || actions === undefined} onClick={() => {
                    setOptions(false);
                    if (actions !== undefined) void outcome(() => actions.leave());
                  }}>
                    <Glyph name="leave" />
                    <VoiceIconLabel label="Leave voice" />
                  </button>
                </div>
              </>
            ) : unavailable ? null : (
              <>
                {share}
                {optionsButton}
                <button type="button" className="primary" onClick={() => { if (presence !== null) join(presence); }} disabled={!canJoin || actions === undefined || waiting}>
                  <Glyph name="headphones" />
                  <span className="btn-text">Join voice {dest}</span>
                </button>
              </>
            )}
          </div>
        </div>
        {/* The line's live region stays mounted, empty while there is no
            problem, so that the first warning is announced (issue #2632). Its
            action opens the matching section, through the Voice view if needed,
            instead of adding setup controls. */}
        <p role="status" className="hint voice-warning talk-key-status">
          {warning === null ? null : <span className="voice-warning-text">{warning.text}</span>}
          {warningAction === null ? null : <>{' '}<button type="button" className="more" aria-controls={warningAction.controls} onClick={() => { wantTalkKey.current = warningAction.controls === 'voice-talk-key-options'; setOptions(true); openVoiceView?.(); }}>{warningAction.label}</button></>}
        </p>
        <div className="voice-key-changes">
          <p role="status" className="hint">{rejoinNote}</p>
          {rejoinNote === null ? null : <button type="button" disabled={rejoining} onClick={() => { void rejoinVoice(); }}>Rejoin</button>}
        </div>
      </div>
      {unavailable || actions === undefined ? null : (
        <Options panel={panel} anchor={optionButton.ref} onClose={onClose} onShrink={onShrink} sheet={sheet} onSheet={onSheet} open={options && !hideOptions}>
          <VoiceOptions
            source={source}
            view={view}
            open={options && !hideOptions}
            panel={panel}
            lockMuted={view.mutedByLock === true && muted}
            idle={idle}
            volumes={onVolume === null || onMute === null ? null : (
              <VolumeList
                others={roster
                  .filter(({ principal }) => principal !== viewer)
                  .map(({ principal }) => ({ principal, name: nameOf(named, principal, viewer), sharing: liveStreams.has(principal) }))}
                volumes={volumes}
                note={heard.note}
                onVolume={onVolume}
                onMute={onMute}
              />
            )}
            diagnostics={joined === null ? null : (
              <VoiceDiagnostics
                key={joined}
                desktop
                client={companionClient}
                shown={optionsShown}
                helper={{ source, generation: view.generation }}
                participants={roster
                  .filter(({ principal }) => principal !== viewer)
                  .map(({ principal }) => ({ principal, name: nameOf(named, principal, viewer) }))}
                sharing={companion?.state.share.kind === 'sharing'}
                watched={streams
                  .filter(({ principal }) => principal !== viewer && companion?.state.watched.has(principal))
                  .map(({ principal }) => ({ principal, name: nameOf(named, principal, viewer) }))}
              />
            )}
            {...(source.keyDevices === undefined ? {} : {
              onKeySetup: (binding: 'talk' | 'mute') => {
                const focused = document.activeElement;
                setupOpener.current = focused instanceof HTMLButtonElement && panel.current?.contains(focused) ? focused : 'options';
                setOptions(false);
                openSetup(binding);
              },
            })}
          />
        </Options>
      )}
      <div className="voice-notes" inert={covered}>
        {why === null ? null : <p role="status" className="hint">{why}</p>}
        {view.detail === undefined ? null : (
          <>
            <button type="button" className="more" aria-expanded={details} onClick={() => { setDetails(!details); }}>
              Details
            </button>
            {details ? <p className="hint voice-detail">{view.detail}</p> : null}
          </>
        )}
        {companion === null || unavailable ? null : <ShareNotes companion={companion} joined={joined} reason={shareReason} soundRoute={soundRoute} sound={sound} />}
        {note === null ? null : <p role="status" className="hint">{note}</p>}
        {!setsVolumes || heard.note === null ? null : <p role="status" className="hint">{heard.note}</p>}
        {!session && warned !== null && warned === channel ? <p role="status" className="hint">{duplicateWarning}</p> : null}
        {!session && !unavailable && channel !== null && presence === null && idle === null ? <p className="hint">Checking whether voice is available.</p> : null}
      </div>
      <div inert={covered}>
        {companion === null || unavailable ? null : <NativeStreams companion={companion} presence={presence} viewer={viewer} people={named} joined={joined} live={live} />}
        {setup !== null ? (
          <TalkKeySetup
            key={setup.binding}
            binding={setup.binding}
            openRequest={setupRequest}
            source={source}
            joined={session}
            onSaved={(label) => {
              const currentView = source.snapshot();
              setNote(currentView.keyBindings?.pending.includes(setup.binding) === true
                ? null : savedBindingWords(setup.binding, label, hasSession(currentView)));
              // An earlier setup can finish after another binding was opened.
              setSetup((current) => current === setup ? null : current);
            }}
            onDetachedSaveError={setNote}
            onClose={closeSetup}
          />
        ) : null}
      </div>
    </section>
  );
}
